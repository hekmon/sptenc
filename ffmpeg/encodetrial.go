package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hekmon/sptenc/childprocess"
)

const (
	// EncodeTrialTimeout is how long EncodeTrial leaves each of its encodes, unless told otherwise. The longest
	// trial measured, libx265 at 7680x4320 on one processor of a machine, takes 7.3 s, its pictures included.
	EncodeTrialTimeout = time.Minute

	// A picture coded alone, and one predicted from it: an encoder meets its size at the first, and gives it back
	// with the second behind it, whatever it holds back meanwhile (a lookahead, B-frames), the end of the
	// input flushing it.
	encodeTrialFrames = 2
)

// probeWaits is what EncodeTrial and HEVCD3D12VABFramesProbe wait before each try after a failure that may not last:
// three tries over 20 s. A session of NVENC or the memory of a GPU is free again as soon as the encode holding it
// ends, and another sptenc holds one for the encode of a segment at a time; the second wait is for the longer ones.
// The tests shorten it.
var probeWaits = []time.Duration{5 * time.Second, 15 * time.Second}

// EncodeTrialConfig holds the parameters of EncodeTrial.
type EncodeTrialConfig struct {
	Encoder Encoder // named in the errors
	// Width, Height and FrameRate (ffprobe's r_frame_rate) are those of the encodes to come: what an encoder
	// takes depends on each. An empty FrameRate is 24.
	Width, Height int
	FrameRate     string
	// Encode encodes input, a Matroska file holding FFV1 alone, into output, with every argument of the encodes to
	// come, at the priority of this process (the OwnPriority of the encoder functions).
	Encode func(ctx context.Context, input, output string, debug func(msg string), runtimeError func(err error)) error
	// Dir is a directory the trial writes its files in, removed before it returns; empty, the temporary
	// directory of the system.
	Dir     string
	Timeout time.Duration                            // of each encode, EncodeTrialTimeout when 0
	Waiting func(failure string, wait time.Duration) // Optional: called before each wait, with the first line of the failure
	Debug   func(msg string)                         // Optional debug logger: the command lines, and what a failed encode ended on
}

// EncodeTrialAnswer is what EncodeTrial says of an encoder it does not refuse.
type EncodeTrialAnswer struct {
	// TimedOut tells that an encode did not end within the timeout: whether the encoder takes the pictures is
	// not known.
	TimedOut bool
	// FirstFailure is what the first encode failed on, when a later one passed or timed out; empty otherwise.
	FirstFailure string
}

// EncodeTrialCause is a cause EncodeTrial reads in what ffmpeg says of a failure.
type EncodeTrialCause int

const (
	// EncodeTrialCauseUnknown is any failure whose words are not known: nothing is said of its cause.
	EncodeTrialCauseUnknown EncodeTrialCause = iota
	// EncodeTrialCauseSVTAV1Preset is a size SVT-AV1 does not encode at its slower presets.
	EncodeTrialCauseSVTAV1Preset
	// EncodeTrialCauseTooLarge is a size above the largest one of the encoder, whatever its settings.
	EncodeTrialCauseTooLarge
	// EncodeTrialCauseTooSmall is a size below the smallest one of the encoder.
	EncodeTrialCauseTooSmall
	// EncodeTrialCauseFrameRate is a frame rate above the highest one of SVT-AV1.
	EncodeTrialCauseFrameRate
	// EncodeTrialCauseNoNVIDIAGPU is a machine without CUDA, NVIDIA's driver bringing it, or where it sees no GPU.
	EncodeTrialCauseNoNVIDIAGPU
	// EncodeTrialCauseNVIDIAGPUIndex is an index CUDA has no GPU for.
	EncodeTrialCauseNVIDIAGPUIndex
	// EncodeTrialCauseNoVAAPIDevice is a render node VA-API opens no GPU at.
	EncodeTrialCauseNoVAAPIDevice
	// EncodeTrialCauseVAAPISize is a size outside those the driver of a VA-API GPU says it takes, which ffmpeg gives.
	EncodeTrialCauseVAAPISize
	// EncodeTrialCauseNVENCFeatures is something the encode asks for and the NVIDIA GPU does not have, its size
	// among others: ffmpeg does not say which.
	EncodeTrialCauseNVENCFeatures
	// EncodeTrialCauseNVENCSessions is an NVIDIA GPU giving no session, as when it runs as many encodes as its driver
	// allows.
	EncodeTrialCauseNVENCSessions
	// EncodeTrialCauseOtherSize is an encode holding pictures of another size than its input's.
	EncodeTrialCauseOtherSize
)

// passes tells whether the cause may be gone a moment later: EncodeTrial tries again then. The others are what the
// encoder, the GPU or the options are.
func (c EncodeTrialCause) passes() bool {
	return c == EncodeTrialCauseUnknown || c == EncodeTrialCauseNVENCSessions
}

// encodeTrialCauses are the words each cause is read by, all of them written by an encode that failed so
// (ffmpeg's master build of 2026-12, N-130592, SVT-AV1 4.3.0, an RTX 5090, a UHD Graphics 770), but the last, which is
// EncodeTrial's.
//
// ffmpeg names the feature a GPU lacks ("Width 8194 exceeds 8192") as a warning alone: the encodes print errors, and
// those of a trial are those of a segment.
var encodeTrialCauses = []struct {
	words string
	cause EncodeTrialCause
}{
	{"8k+ resolution support is limited to", EncodeTrialCauseSVTAV1Preset},
	{"Source Width must be less than or equal to", EncodeTrialCauseTooLarge},
	{"Source Height must be less than or equal to", EncodeTrialCauseTooLarge},
	{"Frame dimensions are less than the minimum supported value", EncodeTrialCauseTooSmall},
	{"The maximum allowed frame rate is", EncodeTrialCauseFrameRate},
	{"Could not dynamically load CUDA", EncodeTrialCauseNoNVIDIAGPU},
	{"CUDA_ERROR_NO_DEVICE", EncodeTrialCauseNoNVIDIAGPU},
	{"CUDA_ERROR_INVALID_DEVICE", EncodeTrialCauseNVIDIAGPUIndex},
	{"No VA display found for device", EncodeTrialCauseNoVAAPIDevice},
	{"Hardware does not support encoding at size", EncodeTrialCauseVAAPISize},
	{"OpenEncodeSessionEx failed: incompatible client key", EncodeTrialCauseNVENCSessions},
	{"Provided device doesn't support required NVENC features", EncodeTrialCauseNVENCFeatures},
	{encodeTrialOtherSize, EncodeTrialCauseOtherSize},
}

// encodeTrialCause reads the cause of a failure in its words.
func encodeTrialCause(words string) EncodeTrialCause {
	for _, known := range encodeTrialCauses {
		if strings.Contains(words, known.words) {
			return known.cause
		}
	}
	return EncodeTrialCauseUnknown
}

// encodeTrialOtherSize starts the failure of an encode of another size.
const encodeTrialOtherSize = "its encode holds pictures of "

// EncodeTrialError is the refusal of EncodeTrial: every encode it made failed.
type EncodeTrialError struct {
	Encoder       Encoder
	Width, Height int
	Tries         int    // the encodes made: one where the cause is not one that passes
	Words         string // what the last failed on: the lines ffmpeg printed, if it printed any
	Cause         EncodeTrialCause
}

func (e *EncodeTrialError) Error() string {
	times := ""
	if e.Tries > 1 {
		times = fmt.Sprintf(" %d times", e.Tries)
	}
	return fmt.Sprintf("%s failed%s on %d black pictures of %dx%d:\n%s", e.Encoder, times, encodeTrialFrames, e.Width, e.Height, e.Words)
}

// EncodeTrial tells whether an encoder works on this machine on pictures of a size and a frame rate, by encoding two
// black ones as a segment is. A failure is an *EncodeTrialError, with ffmpeg's own words: at once where they tell a
// cause that lasts, after two more tries, 5 s then 15 s later, otherwise. An encode of another size than its input's
// has failed. A context done meanwhile, during a wait too, is returned as its error at once, never taken for an
// answer. Pictures that can not be made are an error wrapping ErrProbePictures, which says nothing of the
// encoder. HEVCD3D12VABFramesProbe is the one of hevc_d3d12va.
//
// # WHY
//
// The first encode of a segment would tell, once the scenes are detected and the master written: hours for a
// film. ffmpeg starts every one of these encoders whatever the size, and fails at the first picture:
// libsvtav1 on 7680x4320 at the preset sptenc uses, NVENC above 8192 pixels a side, any NVIDIA encoder
// without a usable GPU.
//
// # WHY NOT A TABLE OF LIMITS
//
// They follow the encoder's version, its preset, the GPU and its driver, and a table would be wrong the day one
// changes. The encode itself answers, for what no table would hold too: a driver missing, an ffmpeg built
// without what the arguments ask.
//
// # WHY OTHER TRIES, AND AFTER A WAIT
//
// An encode also fails for what does not last, as an NVIDIA GPU whose sessions other encodes all hold, or whose memory
// another program fills, and the answer refuses a run that would have worked: its first segment comes once the scenes
// of a file are detected and its master written. A failure takes a fraction of a second: a second try at
// once meets the same lack. Every failure not known to last is waited for, the words of those that pass not
// being all known.
//
// # WHY A TIMEOUT REFUSES NOTHING
//
// A slow machine, or a busy one, encodes all the same: the time an encode takes says nothing of the pictures. It is
// said, the run goes on, and there is no second try, which would be as long. The timeout is there for a
// driver that hangs, which would hold a run that has said nothing yet. HEVCD3D12VABFramesProbe counts one as a
// failure: it has another encode to turn to.
//
// # WHY AT THE PRIORITY OF THIS PROCESS
//
// At the level of the long runs (ProcessPriority), an encode waits for as long as other programs take every
// processor (see HEVCD3D12VABFramesProbe).
//
// # LIMITS
//
// The pictures are black, 10-bit 4:2:0 and declare no colours: what an encode does with the format of a source, its
// light level, its mastering display or a hardware decoder is not tried. Nor is the memory a whole segment takes, nor
// what several encodes at a time do. The number of frames is not read back: every encode of a segment is counted.
func EncodeTrial(ctx context.Context, config EncodeTrialConfig) (answer EncodeTrialAnswer, err error) {
	if config.Timeout == 0 {
		config.Timeout = EncodeTrialTimeout
	}
	if config.FrameRate == "" {
		config.FrameRate = "24"
	}
	dir, err := os.MkdirTemp(config.Dir, "encode-trial-*")
	if err != nil {
		return answer, fmt.Errorf("failed to create the directory of the %s trial: %w", config.Encoder, err)
	}
	defer os.RemoveAll(dir)
	clip, err := makeProbeClip(ctx, dir, string(config.Encoder)+" trial", config.Width, config.Height, config.FrameRate, encodeTrialFrames, config.Debug)
	if err != nil {
		return answer, err
	}
	output := filepath.Join(dir, "encode.mkv")
	try := func() error {
		if failure := probeEncode(ctx, config.Timeout, func(ctx context.Context, runtimeError func(error)) error {
			return config.Encode(ctx, clip, output, config.Debug, runtimeError)
		}); failure != nil {
			return failure
		}
		// ffprobe reads the size in the encode itself, not only in the container, which is told the input's
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output, Debug: config.Debug})
		if err != nil {
			return fmt.Errorf("its encode can not be read: %w", err)
		}
		video := stats.VideoTrackSkippingCovers()
		if video == nil {
			return errors.New("its encode holds no video")
		}
		if video.Width != config.Width || video.Height != config.Height {
			return fmt.Errorf("%s%dx%d", encodeTrialOtherSize, video.Width, video.Height)
		}
		return nil
	}
	for tries := 1; ; tries++ {
		failure := try()
		switch {
		case ctx.Err() != nil:
			return EncodeTrialAnswer{}, ctx.Err()
		case failure == nil:
			return answer, nil
		}
		if config.Debug != nil {
			config.Debug(fmt.Sprintf("The %s trial failed: %s", config.Encoder, failure))
		}
		if errors.Is(failure, errProbeTimeout) {
			answer.TimedOut = true
			return answer, nil
		}
		words := failure.Error()
		cause := encodeTrialCause(words)
		if !cause.passes() || tries > len(probeWaits) {
			return EncodeTrialAnswer{}, &EncodeTrialError{Encoder: config.Encoder, Width: config.Width, Height: config.Height,
				Tries: tries, Words: words, Cause: cause}
		}
		if answer.FirstFailure == "" {
			answer.FirstFailure = probeFailureLine(failure)
		}
		if err = probeWait(ctx, probeWaits[tries-1], failure, config.Waiting); err != nil {
			return EncodeTrialAnswer{}, err
		}
	}
}

/*
 * What the probes of the encoders share
 */

// errProbeTimeout is wrapped by the failure of an encode of a probe stopped at its timeout.
var errProbeTimeout = errors.New("its encode did not end within")

// ErrProbePictures is wrapped by the error of EncodeTrial and of HEVCD3D12VABFramesProbe when they could not make the
// pictures they encode: the encoder was not tried.
var ErrProbePictures = errors.New("failed to make the pictures")

// probeWait waits before a probe tries again, once it has told waiting what failed and for how long. A context done
// ends the wait, and its error is returned.
func probeWait(ctx context.Context, wait time.Duration, failure error, waiting func(failure string, wait time.Duration)) error {
	if waiting != nil {
		waiting(probeFailureLine(failure), wait)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// makeProbeClip writes in dir the input of a probe's encodes, the only file it leaves there: frames black
// pictures in 10-bit 4:2:0, FFV1 in Matroska as the segments of a master are. what names the probe in the errors.
func makeProbeClip(ctx context.Context, dir, what string, width, height int, frameRate string, frames int, debug func(msg string)) (clip string, err error) {
	clip = filepath.Join(dir, "clip.mkv")
	args := []string{
		"-y", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("color=black:size=%dx%d:rate=%s", width, height, frameRate),
		"-frames:v", strconv.Itoa(frames),
		"-map", "0:V:0",
		"-c:v", "ffv1", "-pix_fmt", "yuv420p10le",
		clip,
	}
	if debug != nil {
		debug(fmt.Sprintf("Make the pictures of the %s with: %s", what, getPrintableCMDLine(FFMPEGBinary, args)))
	}
	output, err := childprocess.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("%w of the %s: %w\n%s\n%s", ErrProbePictures, what, err,
			strings.TrimSpace(string(output)), getPrintableCMDLine(FFMPEGBinary, args))
	}
	return clip, nil
}

// probeEncode runs an encode of a probe within a timeout and returns what it failed on: the end of the time it had
// (errProbeTimeout), the lines ffmpeg printed, or its error without them.
func probeEncode(ctx context.Context, timeout time.Duration, encode func(ctx context.Context, runtimeError func(error)) error) (failure error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var (
		access sync.Mutex // the lines come from two readers
		lines  []string
	)
	err := encode(ctx, func(err error) {
		access.Lock()
		defer access.Unlock()
		// what an ffmpeg that failed or was killed leaves of its progress says nothing, nor does SVT-AV1's banner
		if line := strings.TrimSpace(err.Error()); line != "" && !strings.HasPrefix(line, "error reading ffmpeg progress") &&
			!strings.HasPrefix(line, "Svt[info]") {
			lines = append(lines, line)
		}
	})
	if err == nil {
		return nil
	}
	access.Lock()
	defer access.Unlock()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w %s", errProbeTimeout, timeout)
	case len(lines) > 0:
		return errors.New(strings.Join(lines, "\n"))
	default:
		line, _, _ := strings.Cut(err.Error(), "\n")
		return errors.New(line)
	}
}

// probeFailureLine returns the first line of what a probe failed on, without what ffmpeg puts before its
// words ("[hevc_d3d12va @ 0000014d02b28a80] "), which means nothing outside its log, nor a final full stop.
func probeFailureLine(failure error) string {
	line, _, _ := strings.Cut(failure.Error(), "\n")
	for strings.HasPrefix(line, "[") {
		_, words, found := strings.Cut(line, "] ")
		if !found {
			break
		}
		line = words
	}
	return strings.TrimSuffix(line, ".")
}
