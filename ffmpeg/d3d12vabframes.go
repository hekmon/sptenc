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
	// HEVCD3D12VAProbeTimeout is how long HEVCD3D12VABFramesProbe leaves each of its encodes, unless
	// told otherwise: 3840x2160 takes 0.6 s on an RTX 5090, the start of ffmpeg and of the driver included, and
	// took 11 s with twice as many busy threads as the machine has processors.
	HEVCD3D12VAProbeTimeout = 30 * time.Second

	// The pictures of the probe when it is given no size: one the GPUs encode without padding (multiples of
	// 64), above the smallest one an RTX 5090 takes (between 144 and 160 wide).
	hevcD3D12VAProbeWidth  = 640
	hevcD3D12VAProbeHeight = 384
	// Enough frames for B-frames, the first ones being sent with the fourth frame.
	hevcD3D12VAProbeFrames = 8

	// matroskaHeaderMarker is what ffmpeg says of an encoder giving the container no parameter sets:
	// hevc_d3d12va before ffmpeg 9.1.
	matroskaHeaderMarker = "Could not write header"
	// hevcD3D12VADriverMarker is what ffmpeg says of a B-frame that loses an NVIDIA GPU, after the failure
	// of an upload it was making meanwhile, if any: often at 3840x2160 and above.
	hevcD3D12VADriverMarker = "Encode failed: Unknown error occurred"
)

// HEVCD3D12VABFramesProbeConfig holds the parameters of HEVCD3D12VABFramesProbe.
type HEVCD3D12VABFramesProbeConfig struct {
	Device int // Direct3D 12 adapter index of the encodes to come, see D3D12VADefaultDevice
	// Width and Height are the size of the pictures of the encodes to come, 640x384 when either is 0: what a
	// GPU takes can depend on it.
	Width, Height int
	// Dir is a directory the probe writes its files in, removed before it returns; empty, the temporary
	// directory of the system.
	Dir     string
	Timeout time.Duration    // of each encode, HEVCD3D12VAProbeTimeout when 0
	Debug   func(msg string) // Optional debug logger: the command lines, and what each encode ended on
}

// HEVCD3D12VABFrames is the answer of HEVCD3D12VABFramesProbe.
type HEVCD3D12VABFrames struct {
	// Off tells that the encodes must go without B-frames (see HEVCD3D12VAEncodeQPConfig.NoBFrames).
	Off bool
	// Cause is, on one line, what ended the last encode with B-frames, when Off: the words of NVIDIADriver if
	// ffmpeg had them, the first thing it said otherwise, without the name and the address of the part of it
	// that spoke.
	Cause string
	// NVIDIADriver tells that Cause is what ffmpeg says where an NVIDIA driver fails on a B-frame (see
	// HEVCD3D12VABFramesProbe). It is read from ffmpeg's words, not from the GPU.
	NVIDIADriver bool
}

// HEVCD3D12VABFramesProbe tells whether hevc_d3d12va encodes with B-frames on a GPU, by encoding: a few
// black frames with them; if that fails, the same without; and if this one passes, the first again, B-frames
// being off once they failed twice. An encode that does not end within the timeout is stopped and has
// failed. When the encode without B-frames fails too, the encoder does not work there, and the error says
// so, with ffmpeg's own. A context done during the probe is returned as its error, never taken for an
// answer.
//
// # WHY A PROBE
//
// NVIDIA's drivers lose the GPU at the first B-frame ffmpeg sends: ffmpeg gives with every picture a
// place for its reconstruction, and those drivers fail on one that is not a reference, as the last
// B-frames of each group are (https://code.ffmpeg.org/FFmpeg/FFmpeg/issues/25216, where B-frames are
// said to work on an Intel and an AMD GPU). A list of vendors would be wrong the day a driver or an
// ffmpeg changes, and unknown is what the other GPUs are: the encode itself answers.
//
// # WHY THE ENCODE OF A SEGMENT
//
// The probe calls HEVCD3D12VAEncodeQP on a file, so that what it tries is what a segment gets: every
// argument, 10-bit pictures uploaded, their size, Matroska. An ffmpeg that can not write this encoder's
// Matroska is told by it too, before a master is made.
//
// # WHY A SECOND TRY WITH B-FRAMES
//
// The whole run follows the answer, and an encode also fails for what does not last: the memory of a GPU
// another program fills, a machine too busy for the timeout. The second try comes last, so that an encoder
// that does not work costs two encodes, not three.
//
// # WHY AT SPTENC'S OWN PRIORITY
//
// At the level of the long runs (ProcessPriority), the encode waits for as long as other programs take every
// processor: 38 s on Windows for 40 s of 64 busy threads on 32 processors. It would be taken for a driver that
// hangs, whatever the timeout.
//
// # LIMITS
//
// A failure that lasts for both tries and spares the encode between them turns the B-frames off as well:
// it costs size, and is said. An encode stopped at the timeout is waited for: a driver that would not let
// its process end would hold the probe.
func HEVCD3D12VABFramesProbe(ctx context.Context, config HEVCD3D12VABFramesProbeConfig) (answer HEVCD3D12VABFrames, err error) {
	if config.Timeout == 0 {
		config.Timeout = HEVCD3D12VAProbeTimeout
	}
	if config.Width == 0 || config.Height == 0 {
		config.Width, config.Height = hevcD3D12VAProbeWidth, hevcD3D12VAProbeHeight
	}
	dir, err := os.MkdirTemp(config.Dir, "d3d12va-probe-*")
	if err != nil {
		return answer, fmt.Errorf("failed to create the directory of the %s probe: %w", HEVCEncoderD3D12VA, err)
	}
	defer os.RemoveAll(dir)
	clip := filepath.Join(dir, "clip.mkv")
	args := []string{
		"-y", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("color=black:size=%dx%d:rate=24", config.Width, config.Height),
		"-frames:v", strconv.Itoa(hevcD3D12VAProbeFrames),
		"-map", "0:V:0",
		"-c:v", "ffv1", "-pix_fmt", "yuv420p10le",
		clip,
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Make the pictures of the %s probe with: %s", HEVCEncoderD3D12VA, getPrintableCMDLine(FFMPEGBinary, args)))
	}
	output, err := childprocess.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput()
	if ctx.Err() != nil {
		return answer, ctx.Err()
	}
	if err != nil {
		return answer, fmt.Errorf("failed to make the pictures of the %s probe: %w\n%s\n%s", HEVCEncoderD3D12VA, err,
			strings.TrimSpace(string(output)), getPrintableCMDLine(FFMPEGBinary, args))
	}
	if hevcD3D12VAProbeEncode(ctx, config, clip, false) == nil {
		return answer, nil
	}
	// A context done stops the next encodes at their start, and is told from a failure after them
	if failure := hevcD3D12VAProbeEncode(ctx, config, clip, true); failure != nil {
		if ctx.Err() != nil {
			return answer, ctx.Err()
		}
		meaning := "with B-frames and without"
		if strings.Contains(failure.Error(), matroskaHeaderMarker) {
			meaning = "this ffmpeg can not write its encodes into Matroska, it takes ffmpeg 9.1 or newer"
		}
		return answer, fmt.Errorf("%s failed on the GPU of index %d, on %dx%d pictures: %s\n%w",
			HEVCEncoderD3D12VA, config.Device, config.Width, config.Height, meaning, failure)
	}
	failure := hevcD3D12VAProbeEncode(ctx, config, clip, false)
	if failure == nil {
		return answer, nil
	}
	if ctx.Err() != nil {
		return answer, ctx.Err()
	}
	if strings.Contains(failure.Error(), hevcD3D12VADriverMarker) {
		return HEVCD3D12VABFrames{Off: true, Cause: hevcD3D12VADriverMarker, NVIDIADriver: true}, nil
	}
	return HEVCD3D12VABFrames{Off: true, Cause: probeFailureLine(failure)}, nil
}

// hevcD3D12VAProbeEncode encodes the clip of a probe as a segment, within the timeout, and returns what it
// failed on: what ffmpeg printed, or the end of the time it had.
func hevcD3D12VAProbeEncode(ctx context.Context, config HEVCD3D12VABFramesProbeConfig, clip string, noBFrames bool) (failure error) {
	ctx, cancel := context.WithTimeout(ctx, config.Timeout)
	defer cancel()
	var (
		access sync.Mutex // the lines come from two readers
		lines  []string
	)
	err := HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{
		Input:        clip,
		Device:       config.Device,
		NoBFrames:    noBFrames,
		Quantization: (HEVCD3D12VAQPMin + HEVCD3D12VAQPMax) / 2,
		Output:       filepath.Join(filepath.Dir(clip), fmt.Sprintf("encode_no_b_frames_%t.mkv", noBFrames)),
		FromZero:     true,
		ownPriority:  true,
		Debug:        config.Debug,
		RuntimeError: func(err error) {
			access.Lock()
			defer access.Unlock()
			// what an ffmpeg that failed or was killed leaves of its progress says nothing
			if line := strings.TrimSpace(err.Error()); line != "" && !strings.HasPrefix(line, "error reading ffmpeg progress") {
				lines = append(lines, line)
			}
		},
	})
	if err == nil {
		return nil
	}
	access.Lock()
	defer access.Unlock()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		failure = fmt.Errorf("its encode did not end within %s", config.Timeout)
	case len(lines) > 0:
		failure = errors.New(strings.Join(lines, "\n"))
	default:
		line, _, _ := strings.Cut(err.Error(), "\n")
		failure = errors.New(line)
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("The %s probe failed (without B-frames: %t): %s\n%s", HEVCEncoderD3D12VA, noBFrames, failure, err))
	}
	return failure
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
