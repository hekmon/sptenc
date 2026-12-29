package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

// CountFramesConfig holds the configuration for CountFrames.
type CountFramesConfig struct {
	// Input
	Path  string
	Codec CodecName // of the video stream, when the caller knows it already (saves a probe where it settles the decoder)
	// Hardware decode: decoders incompatible with the input codec are ignored (software decode)
	HWDecoderConfig
	// Timestamps keeps the presentation timestamp of every frame decoded (ReadFrames.PTS), as the
	// file holds them (-copyts, see FrameTimestamp), the progress then counted from the start of
	// the file (ProgressStats.Time with the file's start time added)
	Timestamps bool
	// CopiedIntoMatroska counts the frames of the video stream-copied into Matroska first: a first
	// ffmpeg copies it (-map 0:V:0 -c copy -f matroska) into a pipe the counting ffmpeg reads, so
	// that what is decoded is what a stream-copy merge of the file into Matroska holds of it (see
	// WHY A COUNT OF THE STREAM COPY). Timestamps can not be asked for with it: they would be those
	// of the copy. Nor can Frames: the count would stop reading once it has them, and the copy,
	// still writing into the pipe, would fail on it.
	CopiedIntoMatroska bool
	// Frames, when above 0, stops the decode once that many frames are decoded (-frames:v): the
	// count is then at most Frames, and the durations and timestamps those of the frames decoded.
	// FirstFrameTime reads the first frame so.
	Frames int
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // non fatal errors
	FFMPEGStatsReport func(stats ProgressStats)
}

// ReadFrames is what can only be known by decoding a whole video stream: its exact number of
// frames and how long they last, see CountFrames.
type ReadFrames struct {
	Nb int // exact number of frames
	// Time between two consecutive frames, see FFProbeBinaryStream.IsConstantFrameRate
	NbDurations      int // number of durations measured
	ShortestDuration time.Duration
	LongestDuration  time.Duration
	TotalDuration    time.Duration // the durations measured added up, see FFProbeBinaryStream.FrameRateDrift
	// With CountFramesConfig.Timestamps: the presentation timestamp of every frame decoded that has
	// one, in the order the decoder output them, and how many had none
	PTS          []time.Duration
	NbWithoutPTS int
}

// CountFrames decodes the first video stream of the file that is not a cover (0:V:0, see
// FFProbeStats.VideoTrackSkippingCovers) entirely to count its frames exactly
// and to measure how long each of them lasts. The count is the number of frames ffmpeg reports
// in its last progress block, the durations come from the timestamps of the decoded frames.
//
// # WHY FFMPEG AND NOT FFPROBE
//
// ffprobe -count_frames does the same job, but decodes in software only. ffmpeg decodes with
// the same hardware decoders the rest of the pipeline uses, which leaves the CPU to the encodes
// and the VMAF computations running at the same time (see QPSearchConfig.NbConcurrentSegments).
// The metadata of the streams is not read here anymore: GetStreamsInfos does it, in a fraction
// of a second, and callers need it before counting anyway (the duration for the progress).
//
// # WHY A COUNT OF 0 IS AN ERROR
//
// No caller can do anything with a video stream without frames, and this is how a file ffmpeg
// can not read properly looks like. Every reason for it can not be known in advance: better to
// stop here, before any encoding, whatever the reason is.
//
// # WHY A COUNT OF THE STREAM COPY
//
// A file decoded as it is and the same file stream-copied into Matroska can decode to different
// frames, and a stream-copy merge holds the second. The mov demuxer flags the packets an MP4 edit
// list hides as discarded (AV_PKT_FLAG_DISCARD, libavformat/mov.c of 9.0.2), the decoder drops
// their frames (libavcodec/decode.c), and Matroska keeps no such flag, so its decoder gives them:
// an MP4 cut by an input seek (ffmpeg -ss 0.4 -i clip -c copy) from closed-GOP H.264 decodes to 17
// frames, and to 26 stream-copied into Matroska. The mov demuxer's -ignore_editlist 1 gives those
// packets too, but it also reads the samples such a cut can hold before the keyframe its edit list
// starts from, which no demuxer reading the edit list gives, a stream copy included: an MP4 cut so
// on the CRA picture of open-GOP HEVC (-ss 1.001 into 4 s of libx265) lists 74 packets, 96 with its
// edit list ignored, and decodes to 72 frames as it is, to 72 stream-copied into Matroska, to 72
// merged by ffmpeg's concat demuxer into Matroska, the very pictures each time, and to 96 with its
// edit list ignored. On 17 MP4 cuts of closed-GOP H.264, open-GOP H.264 and open-GOP HEVC by input
// seeks at 0.2 to 1.2 s (ffmpeg's master build of 2026-12, N-130592), the stream copy into Matroska
// decoded to the count and the pictures (MD5 of the decoded frames) of the merge of the file alone
// by the concat demuxer, a stream copy into Matroska as ffmpeg.Concat writes it. The copy is piped
// into the count, so that nothing is written.
func CountFrames(ctx context.Context, config CountFramesConfig) (frames ReadFrames, err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	if config.CopiedIntoMatroska && config.Timestamps {
		err = errors.New("the timestamps of the frames can not be read from a stream copy into Matroska")
		return
	}
	if config.CopiedIntoMatroska && config.Frames > 0 {
		err = errors.New("a count stopped after some frames can not read a stream copy into Matroska: the copy would fail writing the rest")
		return
	}
	// Ignore the hardware decoders incompatible with the input codec
	config.HWDecoderConfig = config.HWDecoderConfig.compatibleWith(ctx, config.Path, config.Codec, config.Debug, config.RuntimeError)
	// Apply defaults
	if config.NVDevice == 0 {
		config.NVDevice = CUDADefaultDevice
	}
	if config.VAAPIDevice == "" {
		config.VAAPIDevice = VAAPIDefaultDevice
	}
	if config.D3D12Device == 0 {
		config.D3D12Device = D3D12VADefaultDevice
	}
	// Prepare arguments
	args := []string{
		"-hide_banner",
		// the frames timestamps are printed by a filter at the info level: errors are told apart
		// by the level prefix, see countFramesLogs
		"-loglevel", "level+info",
		"-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	// Hardware decode paths
	if config.NVDec {
		args = append(args, "-hwaccel", "cuda")
		if config.NVDevice >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(config.NVDevice))
		}
	} else if config.VAAPIDec {
		args = append(args, "-hwaccel", "vaapi")
		if config.VAAPIDevice != "" {
			args = append(args, "-vaapi_device", config.VAAPIDevice)
		}
	} else if config.D3D12Dec {
		args = append(args, "-hwaccel", "d3d12va")
		if config.D3D12Device >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(config.D3D12Device))
		}
	} else if config.VideoToolboxDec {
		args = append(args, "-hwaccel", "videotoolbox")
	}
	if config.Timestamps {
		// the timestamps of the file, not brought to 0 by its start time (see FrameTimestamp)
		args = append(args, "-copyts")
	}
	if config.Frames > 0 {
		// A stream cut between two keyframes starts on packets that decode to nothing: read for its
		// first frame alone, they are most of what is decoded, and ffmpeg, which wrote that frame,
		// then ends with status 69 (its error rate over two thirds).
		args = append(args, "-max_error_rate", "1")
	}
	input := config.Path
	if config.CopiedIntoMatroska {
		// the stream copy of copyArgs, read from the standard input
		input = "pipe:0"
		args = append(args, "-f", "matroska")
	}
	args = append(args,
		"-i", input,
		"-map", "0:V:0", // only the first video stream that is not a cover is decoded
		"-vf", strings.Join([]string{
			// express the timestamps in microseconds whatever the container time base: the
			// metadata filter prints them as integers of its input time base (pts_time is
			// printed with 6 significant digits only, useless after a few minutes)
			"settb=AVTB",
			// the metadata filter only prints frames holding some metadata: give one to each
			"metadata=mode=add:key=" + countFramesMetadataKey + ":value=1",
			"metadata=mode=print:key=" + countFramesMetadataKey,
		}, ","),
		"-fps_mode", "passthrough", // no frame duplicated or dropped: every decoded frame is counted
	)
	if config.Frames > 0 {
		args = append(args, "-frames:v", strconv.Itoa(config.Frames))
	}
	args = append(args,
		// The null muxer still receives every frame, with its timestamp rescaled to one tick
		// per frame (1/frame rate). If it floods stderr with "non monotonically increasing
		// dts X >= X", the file's timestamps lie half a frame off the frame grid: two
		// consecutive frames round to the same tick. The count itself is right (nothing is
		// dropped). A file that drifted there is not: this is how the concat drift was found,
		// see GenerateConcatList in concat.go. A file whose frames sit half a frame off the
		// grid from its start, at a constant rate, is sound and floods it all the same: the
		// encodes number such frames by their index (see frameIndexTimestamps).
		"-f", "null", "-",
	)
	var copyArgs []string
	if config.CopiedIntoMatroska {
		copyArgs = []string{
			"-hide_banner", "-loglevel", "error", "-nostdin",
			"-i", config.Path,
			"-map", "0:V:0", "-c", "copy", "-f", "matroska", "pipe:1",
		}
	}
	// Prepare command
	if config.Debug != nil {
		action := "Count frames"
		switch {
		case config.Frames == 1:
			action = "Read the first frame"
		case config.Frames > 1:
			action = fmt.Sprintf("Read the first %d frames", config.Frames)
		}
		cmdLine := getPrintableCMDLine(FFMPEGBinary, args)
		if copyArgs != nil {
			action += " of the stream copy into Matroska"
			cmdLine = getPrintableCMDLine(FFMPEGBinary, copyArgs) + " | " + cmdLine
		}
		config.Debug(fmt.Sprintf("%s with: %s", action, cmdLine))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var (
		copied       *streamCopy
		countStarted bool
	)
	if copyArgs != nil {
		if copied, err = startStreamCopy(ctx, cmd, copyArgs, config.RuntimeError); err != nil {
			return
		}
		defer func() {
			if !countStarted {
				copied.abort()
			}
		}()
	}
	// Prepare output handling: stdout for progress, stderr for the frames timestamps
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stderr pipe: %w", err)
		return
	}
	// Start program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	countStarted = true
	if copied != nil {
		copied.countStarted()
	}
	// Start monitoring goroutines (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		// the last progress block is the final state: its frame is the count
		standardProgress(stdoutPipe, func(stats ProgressStats) {
			frames.Nb = stats.CurrentFrame
			if config.FFMPEGStatsReport != nil {
				config.FFMPEGStatsReport(stats)
			}
		}, config.RuntimeError)
		close(progressDone)
	}()
	logsDone := make(chan struct{})
	go func() {
		var timestamps *[]time.Duration
		if config.Timestamps {
			timestamps = &frames.PTS
		}
		frames.NbDurations, frames.ShortestDuration, frames.LongestDuration, frames.TotalDuration, frames.NbWithoutPTS =
			countFramesLogs(stderrPipe, timestamps, config.RuntimeError)
		close(logsDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	<-progressDone
	<-logsDone
	err = cmd.Wait()
	var copyErr error
	if copied != nil {
		copyErr = copied.wait()
	}
	switch {
	case err != nil && copyErr != nil:
		// the count failed, and the copy writing to it with it, or the count read what a failed copy
		// wrote: both are told
		err = fmt.Errorf("error during %s execution: %w\n%s\n%w", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args), copyErr)
		return
	case err != nil:
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	case copyErr != nil:
		// the count read the stream the copy wrote before it failed: not the file's
		err = copyErr
		return
	}
	if frames.Nb <= 0 {
		err = fmt.Errorf("%s did not count any frame in the video stream: the file can not be read properly\n%s",
			FFMPEGBinary, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	return
}

// streamCopy is the ffmpeg copying the video of a file into Matroska for CountFrames, its output the
// standard input of the counting ffmpeg (see CountFramesConfig.CopiedIntoMatroska).
type streamCopy struct {
	cmd    *exec.Cmd
	args   []string
	stderr bytes.Buffer
	reader *os.File // the reading end of the pipe, held until the count has started
}

// startStreamCopy starts the ffmpeg of copyArgs writing into a pipe that count, not started yet,
// reads as its standard input, at ProcessPriority as every long run of the package.
func startStreamCopy(ctx context.Context, count *exec.Cmd, copyArgs []string, runtimeError func(error)) (copied *streamCopy, err error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		err = fmt.Errorf("error creating the pipe of the stream copy: %w", err)
		return
	}
	copied = &streamCopy{cmd: childprocess.CommandContext(ctx, FFMPEGBinary, copyArgs...), args: copyArgs, reader: reader}
	copied.cmd.Stdout = writer
	copied.cmd.Stderr = &copied.stderr
	err = copied.cmd.Start()
	// the copy holds its own end now: the count sees the end of the stream once the copy closes it
	writer.Close()
	if err != nil {
		reader.Close()
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, copyArgs))
		return nil, err
	}
	count.Stdin = reader
	if err := processpriority.Set(copied.cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	return copied, nil
}

// countStarted closes the reading end of the pipe the count started with holds its own of.
func (copied *streamCopy) countStarted() {
	copied.reader.Close()
}

// abort ends a copy whose count did not start, and waits for it.
func (copied *streamCopy) abort() {
	copied.reader.Close()
	_ = copied.cmd.Process.Kill()
	_ = copied.cmd.Wait()
}

// wait waits for the copy to end, and returns its failure with what it wrote on its standard error.
func (copied *streamCopy) wait() error {
	if err := copied.cmd.Wait(); err != nil {
		return fmt.Errorf("error during the stream copy of %s into Matroska: %w\n%s%s", FFMPEGBinary, err, copied.stderr.String(),
			getPrintableCMDLine(FFMPEGBinary, copied.args))
	}
	return nil
}

const (
	countFramesMetadataKey = "sptenc"
	metadataPTSKey         = "pts:"
)

// countFramesLogs measures how long frames last out of the ffmpeg logs. Each decoded frame is
// printed by the metadata filter as two lines, the first one being the useful one:
//
//	[Parsed_metadata_2 @ 0x79954061c0] [info] frame:47   pts:1960000 pts_time:1.96
//	[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
//
// The time of a frame is its pts, in microseconds (see the settb filter in CountFrames). Frames
// come out of the decoder in presentation order: the shortest and the longest time between two
// consecutive frames are what IsConstantFrameRate relies on, and their sum (total) what
// FrameRateDrift does. A frame without a time (NOPTS, some formats do not provide it) breaks the
// chain: the next duration measured is the one between the two frames following it. When
// timestamps is not nil, the time of every frame is appended to it, and the frames without one
// counted (withoutPTS).
//
// The rest of the logs is the usual ffmpeg chatter at the info level, ignored, except for the
// lines flagged as errors by the level prefix ffmpeg was asked for: these are reported, as the
// standard error output of the other ffmpeg commands (run at the error level) is. A line without a
// level continues the message before it and is reported with it when that message is an error (see
// ffmpegLineLevels): it was dropped as chatter.
func countFramesLogs(ffmpegOutput io.ReadCloser, timestamps *[]time.Duration, runtimeError func(error)) (
	nbDurations int, shortest, longest, total time.Duration, withoutPTS int) {
	defer ffmpegOutput.Close()
	// not a bufio.Scanner: see stderrForwarder
	reader := bufio.NewReader(ffmpegOutput)
	var (
		readErr           error
		previousTime      time.Duration
		previousTimeKnown bool
	)
	levels := ffmpegLineLevels{}
	for readErr == nil {
		var line string
		if line, readErr = reader.ReadString('\n'); line == "" {
			continue
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		level := levels.of(line)
		switch {
		case strings.Contains(line, metadataMarker) && strings.Contains(line, metadataFrameKey):
			frameTime, known, parseErr := parseMetadataPTS(line)
			if parseErr != nil {
				if runtimeError != nil {
					runtimeError(fmt.Errorf("error while parsing frame timestamp: %w", parseErr))
				}
				known = false
			}
			if !known {
				previousTimeKnown = false
				withoutPTS++
				continue
			}
			if timestamps != nil {
				*timestamps = append(*timestamps, frameTime)
			}
			if previousTimeKnown {
				duration := frameTime - previousTime
				if nbDurations == 0 || duration < shortest {
					shortest = duration
				}
				if nbDurations == 0 || duration > longest {
					longest = duration
				}
				total += duration
				nbDurations++
			}
			previousTime, previousTimeKnown = frameTime, true
		case level == "error", level == "fatal", level == "panic":
			if runtimeError != nil {
				runtimeError(errors.New(line))
			}
		}
	}
	if readErr != io.EOF && runtimeError != nil {
		runtimeError(fmt.Errorf("error reading ffmpeg stderr: %w", readErr))
	}
	return
}

// parseMetadataPTS extracts the timestamp of the frame from a line printed by the metadata
// filter (see countFramesLogs), in microseconds. known is false when the frame has no
// timestamp (NOPTS).
func parseMetadataPTS(line string) (frameTime time.Duration, known bool, err error) {
	_, after, found := strings.Cut(line, metadataFrameKey)
	if !found {
		err = fmt.Errorf("line missing the frame index: %s", line)
		return
	}
	for _, field := range strings.Fields(after) {
		value, isPTS := strings.CutPrefix(field, metadataPTSKey)
		if !isPTS {
			continue
		}
		if value == "NOPTS" {
			return
		}
		microseconds, parseErr := strconv.ParseInt(value, 10, 64)
		if parseErr != nil {
			err = fmt.Errorf("error parsing frame timestamp %q: %w", value, parseErr)
			return
		}
		return time.Duration(microseconds) * time.Microsecond, true, nil
	}
	err = fmt.Errorf("line missing the frame timestamp: %s", line)
	return
}

// FrameTimestamp gives the time CountFrames gives (with CountFramesConfig.Timestamps) the frame a
// packet whose presentation timestamp is pts decodes to, in a stream of time base timeBase
// ("1/1000"): pts rescaled to microseconds rounded to the nearest, halves away from zero, as
// libavutil's av_rescale_q, which the settb filter applies.
//
// # WHY -COPYTS
//
// Without it ffmpeg brings the timestamps of a file to its start, by a rule that is not the file's
// start time alone: an MPEG-TS file whose ffprobe start time was 1.4 s, its video's first
// timestamp 1.589 s, had its first frame decoded at 0 (ffmpeg's master build of 2026-12,
// N-130592). With -copyts the frames of that file, of a Matroska file at 1/100000 and of an MP4
// file at 1/12800 came out at their packets' timestamps rescaled so; the packets an MP4 edit list
// starts before its first frame decode to no frame either way.
func FrameTimestamp(pts int64, timeBase string) (time.Duration, error) {
	num, den, found := strings.Cut(timeBase, "/")
	if !found {
		return 0, fmt.Errorf("time base %q is no fraction", timeBase)
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("time base %q: invalid numerator", timeBase)
	}
	d, err := strconv.ParseInt(den, 10, 64)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("time base %q: invalid denominator", timeBase)
	}
	product := new(big.Int).Mul(big.NewInt(pts), big.NewInt(n))
	product.Mul(product, big.NewInt(1_000_000))
	negative := product.Sign() < 0
	product.Abs(product)
	product.Add(product, big.NewInt(d/2))
	product.Quo(product, big.NewInt(d))
	if negative {
		product.Neg(product)
	}
	if !product.IsInt64() {
		return 0, fmt.Errorf("timestamp %d in %s is out of range", pts, timeBase)
	}
	return time.Duration(product.Int64()) * time.Microsecond, nil
}

// FirstFrameTime decodes the first video stream of the file that is not a cover (0:V:0) until its
// first frame, and returns the presentation time of that frame as the file holds it, to the
// microsecond (-copyts, see FrameTimestamp), and whether it is known. config is CountFrames' own,
// its Timestamps and Frames set here: the frame counter's reading of the timestamps, stopped after
// one frame. The filters may see a frame or two more than the one written before ffmpeg stops (the
// metadata filter printed the first two frames of the clips measured): the first is the one read,
// and a frame without a timestamp among them leaves the time unknown, the frames without one not
// being told apart from the others by their place.
//
// # WHY THE FIRST FRAME DECODED, NOT THE FIRST PACKET
//
// A stream copy cut between two keyframes leaves a stream starting on packets that decode to no
// frame: ffprobe gives the start of the stream from the first of them, where the first picture
// comes with the first keyframe (see RemuxVideoOffset, WHY FROM THE FIRST FRAME DECODED). The
// decoder gives its frames in presentation order, so the first one it gives is the earliest of the
// stream: the first picture of the master, and of every encode made from it.
//
// # WHY ONE FRAME
//
// The decode stops on the first frame: it reads the packets up to the first keyframe, those before
// it decoding to nothing, and the few the decoder needs to give that frame, not the stream.
func FirstFrameTime(ctx context.Context, config CountFramesConfig) (pts time.Duration, known bool, err error) {
	config.Timestamps = true
	config.Frames = 1
	frames, err := CountFrames(ctx, config)
	if err != nil {
		return
	}
	if len(frames.PTS) == 0 || frames.NbWithoutPTS > 0 {
		return 0, false, nil
	}
	return frames.PTS[0], true, nil
}
