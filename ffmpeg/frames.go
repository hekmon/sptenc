package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

// FeedFramesConfig holds the configuration for FeedFrames.
type FeedFramesConfig struct {
	// Input
	Path string
	// Output: every frame scaled to Width x Height, in RGB24 (fixed: 3 bytes per pixel, R then G
	// then B, rows top to bottom, no padding), written to Output one whole frame per Write
	Width  int
	Height int
	Output io.Writer
	// Hardware decode (caller decides based on codec compatibility, the decoders incompatible with
	// the input codec are ignored: software decode)
	NVDec           bool   // use NVDEC for hardware-accelerated decoding
	NVDevice        int    // NVIDIA GPU index, see CUDADefaultDevice
	VAAPIDec        bool   // use VA-API for hardware-accelerated decoding
	VAAPIDevice     string // DRM render node, see VAAPIDefaultDevice
	D3D12Dec        bool   // use D3D12VA for hardware-accelerated decoding
	D3D12Device     int    // Direct3D 12 adapter index, see D3D12VADefaultDevice
	VideoToolboxDec bool   // use VideoToolbox for hardware-accelerated decoding
	// GrayRange is the range of a gray video when the caller has read it (see ReadGrayRange), which
	// decides how its pictures are read: see WHY LIMITED RANGE GRAY IS CONVERTED FIRST. Empty, it is
	// read here when the video is gray.
	GrayRange GrayRange
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors
	// FramesReport is given the number of whole frames written to Output so far, at most once per
	// StatsPeriod, and the total once ffmpeg is done: see WHY THE BYTES AND NOT FFMPEG'S COUNTER
	FramesReport func(frames int)
}

// FeedFrames decodes the first video stream of a file and writes its frames to config.Output,
// scaled to config.Width x config.Height in RGB24: the input of the scene detection (TransNetV2,
// see pipeline.DetectScenesTransNetV2). It returns the number of frames written. On error, it is the number
// written before it, which do not make the video and must not be used as such.
//
// It fails when ffmpeg does, when the bytes do not make a whole number of frames, when a frame
// changes its picture size, pixel format, range or matrix mid-stream (pictureChange, see WHY A
// CHANGE OF PICTURE SIZE, PIXEL FORMAT, RANGE OR MATRIX IS REFUSED), and when Output returns an
// error, which
// is then the cause of the returned one (errors.Is). Each of these, and the cancellation of ctx,
// kills ffmpeg at once, and it is waited for before FeedFrames returns. A Write that never returns
// blocks FeedFrames with it: Output must give up by itself when its reader is gone.
//
// # WHY THE FIRST VIDEO STREAM ALONE
//
// The command names the stream it reads (-map 0:V:0, the first video stream that is not a cover:
// see FFProbeStats.VideoTrackSkippingCovers): the one the master is made of (see FFV1VideoMaster),
// and nothing else. Without a -map, ffmpeg picks the streams of an output by itself:
//   - The video it ranks first, which is not always the first one: in a file whose second video
//     stream is flagged as the default one, the frames fed were that stream's, and the cuts found
//     its own (the -map removed, a test clip: the cut of the second video instead of the two of
//     the first).
//   - An audio stream decoded beside the frames fails the detection of a source whose audio can not
//     be decoded (every packet of its AC-3 damaged), the audio decoder giving up and ffmpeg with it
//     (the audio mapped and decoded, a test clip): split and encode would stop at their first step,
//     on a stream they only ever copy. ffmpeg's scdet filter, the detector sptenc had before, did
//     fail there: its null output took an audio stream, until it was given -map 0:v:0 too.
//
// 0:v:0 read a cover listed before the video as the video (an MP4 file holding its udta box before
// its trak boxes): 0:V:0 leaves the attached pictures out.
//
// # WHY -fps_mode passthrough
//
// The rawvideo muxer is not a container: without passthrough, ffmpeg fills the timeline of the
// output at a constant rate, duplicating frames where timestamps leave a hole, and the frame N
// written is not the frame N of the master. Measured with ffmpeg 9.0.1 on H.264 clips of 240 frames
// at 24 fps: an MP4 whose video starts 0.5 s after its audio gave 252 frames (the first one written
// 13 times), a Matroska file missing 12 frames in its middle (228 frames, timestamps left as they
// were) gave 240. With passthrough, each frame is written once: 240 and 228, the counts of
// CountFrames and ffprobe -count_frames.
//
// # WHY THE FRAMES ARE NUMBERED BY THEIR INDEX
//
// The rawvideo muxer writes no timestamp, but ffmpeg rescales each frame's timestamp to the time
// base of the encoder, one tick per frame, and checks it on the way: where the frames lie half a
// frame off the grid, two of them land on one tick and ffmpeg logs an error per shared tick, every
// frame written all the same (42 for 144 frames at 24000/1001 of an FFV1 Matroska file whose video
// starts 20.7 ms after its audio, 6 for a Matroska file of 24 frames at 24 fps then 30 at 30 fps),
// errors that reached RuntimeError on runs that went right. The feed uses the frames and their
// order alone, so it numbers them by their index, as the master does (frameIndexTimestamps), the
// pictures untouched. On FFV1, MPEG-4 part 2 (with B-frames, in AVI; in MP4 starting 0.5 s after
// its audio; in Matroska with a hole of 12 frames), MPEG-2 PS, H.264 (with B-frames in MPEG-TS and
// as a raw stream; in Matroska, also decoded by NVDEC) and those two files, FeedFrames and
// FeedRawFrames wrote the same bytes and the same number of frames with the numbering as without
// it, and logged no error (the raw H.264 stream aside, whose probe for NVDEC fails, which falls
// back to software decoding with one line either way), with ffmpeg's master build of 2026-12
// (N-130592). -fps_mode passthrough stays: numbered from the first frame's tick, the MP4 file
// starting 0.5 s after its audio still gave 252 frames without it, 240 with it.
//
// # WHY NO RELABELLING
//
// The frames reach the scaler with their own colour description: the conversion to RGB is the one
// each frame declares, its matrix and its range (an RGB frame is not converted at all),
// which is what the pictures look like and what the detector was validated on. Relabelled, the
// bytes of a tagged source change: on the 72 first frames of a 1280x720 BT.709 H.264 clip, 268,803
// bytes of 279,936, up to 34 codes off.
//
// # WHY LIMITED RANGE GRAY IS CONVERTED FIRST
//
// swscale reads every gray picture as a full range one, whatever it declares, so gray in limited range
// (see ReadGrayRange) would be fed with its black gray and its white dull. A GPU hands the same pictures
// over as limited range YUV (nv12, from monochrome AV1), read as they are: the frames fed, and with them
// the cuts, depended on the decoder. On a dim clip a cut scored 0.35 decoded by NVDEC and was missed
// (under 0.3) in software. Such pictures go through limitedGrayToYUVFilter first: the frames are those of
// the same film in 4:2:0, from any decoder, what a player shows, and what the master and the VMAF passes
// hold. Any other video gets no filter.
//
// # WHY FFMPEG'S DEFAULT CONVERSION TO RGB
//
// The frames are converted to RGB and scaled by ffmpeg's default scaler, its default flags
// included: the bytes of TransNetV2's own frame extraction (ffmpeg -i FILE -f rawvideo -pix_fmt
// rgb24 -s 48x27 pipe:), the one the detector was validated on. The two wrote the same bytes on
// seven clips: grey ramps of every limited range luma code in 8-bit 4:2:0, 4:2:2 and 4:4:4, flat
// colours and testsrc2 (ffmpeg n9.0.2 on linux/amd64, decoded in software). The conversion is not
// the exact one, round((Y-16)*255/219) for a grey: 1 to 2 codes darker on 219 of the 220 luma
// values of the 4:2:0 and 4:2:2 ramps (235 as 253), a replay of libswscale's limited range tables
// giving those two ramps' bytes, and exact on the 4:4:4 ramp. The scaler flag full_chroma_int gave
// the exact ramps. The feed keeps the default: another conversion would feed the network other
// bytes than the extraction it was validated on, and the detection would have to be measured
// again. The commands, the clips and the tables: BENCHMARKS.md, TransNetV2's input frames.
//
// # WHY ONE FILTER GRAPH FOR EVERY FRAME
//
// -reinit_filter 0 does not change the bytes: on H.264 clips of 38 frames whose second part (from
// frame 14) declares a colour description, a full range, another matrix, another picture size or
// another pixel format, the bytes with and without it are those of each part fed on its own. What
// it changes is the log: with the graph kept, ffmpeg logs at the warning level the first frame of
// each change, against the properties of the graph's first frame, in the form pictureChange reads;
// with the graph rebuilt, it logs nothing at that level, and a change could not be refused (see WHY
// A CHANGE OF PICTURE SIZE, PIXEL FORMAT, RANGE OR MATRIX IS REFUSED).
//
// # WHY A CHANGE OF PICTURE SIZE, PIXEL FORMAT, RANGE OR MATRIX IS REFUSED
//
// The frames after such a change are fed as each part on its own would be (see WHY ONE FILTER
// GRAPH FOR EVERY FRAME): the detection itself could go on. The rest of the run could not. The
// master converts the frames after the change into the properties of the first one, and the final
// VMAF of encode refuses a source whose picture size, pixel format or range changes (a missing range
// read as limited), or whose matrix changes where the first frame declares one: see WHY A CHANGE OF
// SIZE, PIXEL FORMAT, RANGE OR MATRIX IS AN ERROR in VMAFCompute for the measurements. That refusal
// comes after every segment has been encoded, hours later; detection is the first pass over the
// source, so it refuses it with the same rule (pictureChange), before anything is encoded.
//
// BT.601's two labels, smpte170m and bt470bg, name the same coefficients, and a source switching
// between them is plausible on DVDs: MPEG-2, 8-bit and 10-bit H.264 clips switching from one to
// the other, mastered by FFV1VideoMaster, gave a master holding the pictures of each part decoded
// on its own, on every frame (MPEG-2 from smpte170m to bt470bg, H.264 either way), and the final
// VMAF, its refusal bypassed, scored the source as its master on every frame (either way), decoded
// in software and (8-bit H.264) by VideoToolbox. Such a switch is accepted, as VMAFCompute accepts
// it.
//
// # WHY THE BYTES AND NOT FFMPEG'S COUNTER
//
// ffmpeg's -progress is written to its standard output or a file, and the standard output carries
// the frames: progress on another descriptor would need os/exec's ExtraFiles, which Windows does
// not support. The bytes read are the frames anyway, and only whole frames are counted: what the
// progress reports has been written to Output.
//
// # WHY THE WARNING LEVEL
//
// The change lines are warnings, so ffmpeg runs at -loglevel level+warning, each line prefixed with
// its level (see feedFramesLogs). Measured with ffmpeg 9.0.1, software and VideoToolbox decoding:
// H.264 MP4 (video starting with or after its audio), Matroska and TS, MPEG-2 TS and PS, HEVC 10
// bits BT.2020, H.264 4:4:4, FFV1 RGB, PNG and ProRes print nothing at that level. Full range
// sources decoded in software (H.264 full range, MJPEG) print one warning of the scaler,
// "deprecated pixel format used, make sure you did set range correctly", and their bytes are still
// those of the extraction the detector was validated on. A change prints two warnings, the line
// pictureChange reads and "Changing video frame properties on the fly is not supported by all
// filters". The warnings other than the change lines go to Debug, so that a normal run stays
// silent; errors go to RuntimeError as stderrForwarder does, and a line without a level goes where
// the line before it went, being the rest of its message (see ffmpegLineLevels), to RuntimeError
// when no line came before it.
//
// # WHY FFMPEG IS KILLED
//
// When the writing stops (Output failed, a change was refused, ctx was cancelled), ffmpeg must not
// be left behind: when the reader of its standard output stops reading, it blocks on its next
// write, forever. Closing the pipe instead makes it exit with status 224, but only after logging
// seven errors (Broken pipe), which would reach RuntimeError for a failure already returned.
// Killed, it logs nothing, and FeedFrames waits for it as for a normal end.
//
// # WHY CTX ITSELF IS CHECKED AFTER EACH WRITE
//
// ffmpeg is killed through a context derived from ctx, which the loop checks before reading each
// frame. A cancellation of ctx closes ctx's Done before it reaches the contexts derived from it:
// for the standard library's contexts a moment later, on the goroutine cancelling; for a context
// type with an AfterFunc method, whenever that method runs the function it was given. In between,
// a Write that returned on ctx's Done (a reader giving up when its caller cancels) was followed by
// more frames, the derived context still live: with that order forced by a context type of the
// test's own (TestFeedFramesStop), every frame of the clip was written. Once ctx's Done is closed
// its Err is not nil (the context.Context contract), so checking ctx after each Write makes such a
// Write the last. The derived context is then cancelled here, with ctx's cause, so that ffmpeg is
// killed and waited for at once, not whenever the cancellation reaches it.
func FeedFrames(ctx context.Context, config FeedFramesConfig) (frames int, err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	if config.Width <= 0 || config.Height <= 0 {
		err = fmt.Errorf("invalid frame size %dx%d", config.Width, config.Height)
		return
	}
	if config.Output == nil {
		err = errors.New("output writer cannot be nil")
		return
	}
	filters := ""
	if config.GrayRange == "" {
		var limited bool
		if limited, err = isLimitedGray(ctx, config.Path, probeVideoStream(ctx, config.Path), "", config.Debug); err != nil {
			return
		}
		if limited {
			config.GrayRange = GrayRangeLimited
		}
	}
	if config.GrayRange == GrayRangeLimited {
		filters = "," + limitedGrayToYUVFilter // see WHY LIMITED RANGE GRAY IS CONVERTED FIRST
	}
	return feed(ctx, feedConfig{
		path:            config.Path,
		output:          config.Output,
		filters:         filters,
		frameSize:       config.Width * config.Height * 3,
		outputArgs:      []string{"-pix_fmt", "rgb24", "-s", strconv.Itoa(config.Width) + "x" + strconv.Itoa(config.Height)},
		nvDec:           config.NVDec,
		nvDevice:        config.NVDevice,
		vaapiDec:        config.VAAPIDec,
		vaapiDevice:     config.VAAPIDevice,
		d3d12Dec:        config.D3D12Dec,
		d3d12Device:     config.D3D12Device,
		videoToolboxDec: config.VideoToolboxDec,
		changeReasons:   masterPictureChangeReasons,
		debug:           config.Debug,
		runtimeError:    config.RuntimeError,
		framesReport:    config.FramesReport,
	})
}

// feedConfig is what FeedFrames and FeedRawFrames hand feed: the frames of the first video stream
// of path, in the format outputArgs asks for (the rawvideo muxer's options), of frameSize bytes
// each, written to output; rawPipe asks for a larger pipe (see rawFramesPipe).
type feedConfig struct {
	path            string
	output          io.Writer
	filters         string // after the numbering of the frames, a comma first; empty for none
	frameSize       int
	outputArgs      []string
	rawPipe         bool
	nvDec           bool
	nvDevice        int
	vaapiDec        bool
	vaapiDevice     string
	d3d12Dec        bool
	d3d12Device     int
	videoToolboxDec bool
	codec           CodecName            // of the video stream, when the caller knows it already (saves a probe where it settles the decoder)
	changeReasons   pictureChangeReasons // why a change mid-stream is refused (see pictureChange)
	debug           func(msg string)
	runtimeError    func(err error)
	framesReport    func(frames int)
}

// feed runs the ffmpeg of FeedFrames and FeedRawFrames: see FeedFrames for every choice it makes.
func feed(ctx context.Context, config feedConfig) (frames int, err error) {
	// Ignore the hardware decoders incompatible with the input codec
	dec := HWDecoderConfig{NVDec: config.nvDec, VAAPIDec: config.vaapiDec, D3D12Dec: config.d3d12Dec, VideoToolboxDec: config.videoToolboxDec}.
		compatibleWith(ctx, config.path, config.codec, config.debug, config.runtimeError)
	config.nvDec, config.vaapiDec, config.d3d12Dec, config.videoToolboxDec = dec.NVDec, dec.VAAPIDec, dec.D3D12Dec, dec.VideoToolboxDec
	// Apply defaults
	if config.nvDevice == 0 {
		config.nvDevice = CUDADefaultDevice
	}
	if config.vaapiDevice == "" {
		config.vaapiDevice = VAAPIDefaultDevice
	}
	if config.d3d12Device == 0 {
		config.d3d12Device = D3D12VADefaultDevice
	}
	// Prepare command
	args := []string{
		"-hide_banner",
		"-nostats",
		"-loglevel", "level+warning", // the change lines are warnings: see WHY THE WARNING LEVEL
	}
	// Hardware decode paths
	if config.nvDec {
		args = append(args, "-hwaccel", "cuda")
		if config.nvDevice >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(config.nvDevice))
		}
	} else if config.vaapiDec {
		args = append(args, "-hwaccel", "vaapi")
		if config.vaapiDevice != "" {
			args = append(args, "-vaapi_device", config.vaapiDevice)
		}
	} else if config.d3d12Dec {
		args = append(args, "-hwaccel", "d3d12va")
		if config.d3d12Device >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(config.d3d12Device))
		}
	} else if config.videoToolboxDec {
		args = append(args, "-hwaccel", "videotoolbox")
	}
	args = append(args,
		"-reinit_filter", "0", // the changes must be logged: see WHY ONE FILTER GRAPH FOR EVERY FRAME
		"-i", config.path,
		"-map", "0:V:0", // the video the master is made of, and nothing else: see WHY THE FIRST VIDEO STREAM ALONE
		"-vf", frameIndexTimestamps+config.filters, // the frames numbered by their index: see WHY THE FRAMES ARE NUMBERED BY THEIR INDEX
		"-fps_mode", "passthrough", // each frame written once: see WHY -fps_mode passthrough
		// the frames are converted as they declare: see WHY NO RELABELLING
		"-f", "rawvideo",
	)
	args = append(args, config.outputArgs...)
	args = append(args, "pipe:1")
	if config.debug != nil {
		config.debug(fmt.Sprintf("Feed frames with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	// ffmpeg is killed when ctx is done, and when the call stops it for a cause of its own: see WHY
	// FFMPEG IS KILLED
	cmdCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	cmd := childprocess.CommandContext(cmdCtx, FFMPEGBinary, args...)
	// Prepare output handling: stdout for the frames, stderr for the changes and the errors
	var (
		stdoutPipe io.ReadCloser
		started    = func() {}
	)
	if config.rawPipe {
		stdoutPipe, started, err = rawFramesPipe(cmd, config.debug)
	} else {
		stdoutPipe, err = cmd.StdoutPipe()
	}
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	defer stdoutPipe.Close() // a pipe of rawFramesPipe is not closed by Wait
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		started()
		err = fmt.Errorf("error setting up stderr pipe: %w", err)
		return
	}
	// Start program
	err = cmd.Start()
	started()
	if err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	// Start monitoring goroutine (after cmd.Start to avoid goroutine leak on error)
	logsDone := make(chan struct{})
	var changeErr error
	go func() {
		defer close(logsDone)
		if changeErr = feedFramesLogs(stderrPipe, config.changeReasons, config.debug, config.runtimeError); changeErr != nil {
			stop(changeErr) // the source is refused: no need to decode the rest of it
		}
	}()
	if prioErr := processpriority.Set(cmd.Process.Pid, ProcessPriority); prioErr != nil && config.runtimeError != nil {
		config.runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, prioErr))
	}
	// Read the frames
	frames, partial, reported, readErr, writeErr := readFrames(ctx, cmdCtx, stop, stdoutPipe, config.frameSize,
		config.output, config.framesReport)
	<-logsDone
	runErr := cmd.Wait()
	// Interpret
	switch cause := context.Cause(cmdCtx); {
	case writeErr != nil:
		err = fmt.Errorf("error writing frame %d: %w", frames, writeErr)
	case changeErr != nil:
		err = changeErr
	case cause != nil:
		err = fmt.Errorf("frames feed of %s interrupted after %d frames: %w", config.path, frames, cause)
	case runErr != nil:
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, runErr, getPrintableCMDLine(FFMPEGBinary, args))
	case readErr != io.EOF && readErr != io.ErrUnexpectedEOF:
		err = fmt.Errorf("error reading the frames from %s: %w", FFMPEGBinary, readErr)
	case partial != 0:
		err = fmt.Errorf("%s output does not make whole frames: %d frames of %d bytes, then %d bytes",
			FFMPEGBinary, frames, config.frameSize, partial)
	default:
		if config.framesReport != nil && reported != frames {
			config.framesReport(frames)
		}
	}
	return
}

// feedFramesLogs reads the logs of FeedFrames' ffmpeg (-loglevel level+warning) and returns the
// first change of the frames properties pictureChange refuses, for reasons, after reading every line. The other
// warnings go to debug, the errors and the lines without a level to runtimeError: see WHY THE
// WARNING LEVEL in FeedFrames. A line without a level is the continuation of the line before it,
// and goes where that line went (see ffmpegLineLevels); a first line without one goes to
// runtimeError.
func feedFramesLogs(ffmpegOutput io.ReadCloser, reasons pictureChangeReasons, debug func(string), runtimeError func(error)) (err error) {
	defer ffmpegOutput.Close()
	// not a bufio.Scanner: see stderrForwarder
	reader := bufio.NewReader(ffmpegOutput)
	levels := ffmpegLineLevels{}
	var readErr error
	for readErr == nil {
		var line string
		if line, readErr = reader.ReadString('\n'); line == "" {
			continue
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		level := levels.of(line)
		switch {
		case strings.Contains(line, graphPropertiesMarker) && strings.Contains(line, framePropertiesMarker):
			if changeErr := pictureChange(line, reasons); changeErr != nil && err == nil {
				err = changeErr
			}
		case level == "warning":
			if debug != nil {
				debug(line)
			}
		default:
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

// ffmpegLineLevels gives the lines ffmpeg logged with -loglevel level+... their level, one line
// after the other.
//
// # WHY A LINE WITHOUT A LEVEL TAKES THE LEVEL OF THE LINE BEFORE IT
//
// ffmpeg prints the context and the level at the start of a message, and a message holding a line
// break prints its next lines without them: libavformat warns of an attachment of a codec it does
// not know (a font declared font/ttf in a Matroska file) on two lines, ffmpeg 9.0.2 and the master
// build of 2026-12 (N-130592) alike,
//
//	[in#0/matroska,webm @ 0x55a4a4a30dc0] [warning] Could not find codec parameters for stream 1 (Attachment: none): unknown codec
//	Consider increasing the value for the 'analyzeduration' (0) and 'probesize' (5000000) options
//
// and the second line, read as a line without a level, was printed as an error by every detection
// of such a source (encode, split). A line without a level is the rest of the message before it.
// A first line without one has no message before it: its level stays empty.
type ffmpegLineLevels struct {
	previous string
}

// of returns the level of line: its own, or the level of the line before it when it has none.
func (levels *ffmpegLineLevels) of(line string) string {
	if level := ffmpegLogLevel(line); level != "" {
		levels.previous = level
	}
	return levels.previous
}

// ffmpegLogLevel returns the level of a line ffmpeg logged with -loglevel level+..., empty when it
// has none (see ffmpegLineLevels for the lines continuing a message). The level comes after the context, when there is one:
//
//	[swscaler @ 0x75f2ad4000] [warning] deprecated pixel format used, make sure you did set range correctly
//	[error] Unrecognized option 'hwaccel videotoolbox'.
func ffmpegLogLevel(line string) string {
	if strings.HasPrefix(line, "[") {
		if context, rest, found := strings.Cut(line, "] "); found && strings.Contains(context, " @ ") {
			line = rest
		}
	}
	if !strings.HasPrefix(line, "[") {
		return ""
	}
	level, _, found := strings.Cut(line[1:], "] ")
	if !found || strings.ContainsAny(level, " []") {
		return ""
	}
	return level
}
