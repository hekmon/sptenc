package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

// masterPixelFormat is the pixel format of the master, and of every encode: 10-bit 4:2:0.
const masterPixelFormat = "yuv420p10le"

// FFV1VideoMasterConfig holds the configuration for FFV1VideoMaster().
type FFV1VideoMasterConfig struct {
	// Input
	InputFilePath string
	// RGBToYUV is the matrix an RGB input is converted with (see YUVMatrix), empty for a YUV one.
	RGBToYUV YUVMatrix
	// Hardware decode (caller decides based on encoder choice and codec compatibility)
	NVDec           bool   // use NVDEC for hardware-accelerated decoding
	NVDevice        int    // NVIDIA GPU index, see CUDADefaultDevice
	VAAPIDec        bool   // use VA-API for hardware-accelerated decoding
	VAAPIDevice     string // DRM render node, see VAAPIDefaultDevice
	D3D12Dec        bool   // use D3D12VA for hardware-accelerated decoding
	D3D12Device     int    // Direct3D 12 adapter index, see D3D12VADefaultDevice
	VideoToolboxDec bool   // use VideoToolbox for hardware-accelerated decoding
	// Output: the master file, or the master cut into its segments within SegmentsDir, at
	// ScenesFrames (see SegmentConfig.ScenesFrames): the same segments Segment would cut from
	// the master file. Exactly one of OutputFilePath and SegmentsDir must be set.
	OutputFilePath string
	SegmentsDir    string
	ScenesFrames   []int
	// RawFrames, when not nil, is given the frames of the input as they are decoded, before the
	// master's own conversions (RGBToYUV, FullChromaToMasterFilter), at their size (RawWidth x
	// RawHeight, as ffprobe gives it), in RawFormat (see RawFormatOf), one whole frame per Write: a
	// second output of the same ffmpeg, the frames decoded once for both (see WHY THE RAW FRAMES IN
	// THE MASTER'S FFMPEG). StatsReport is then given the frames written to RawFrames
	// (CurrentFrame alone), not ffmpeg's progress.
	RawFrames io.Writer
	RawFormat RawFormat
	RawWidth  int
	RawHeight int
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors
	StatsReport  func(stats ProgressStats)
}

// FFV1VideoMaster encodes the input video file to FFV1 with intra frames and 10-bit YUV420P,
// into one file or already cut into its segments (SegmentsDir): the segment muxer cuts the
// packets of the encoder exactly as Segment cuts those of the master file, same packets and same
// timestamps (see TestFFV1VideoMasterSegments), only the duration a segment's container declares
// can end 1 ms later. Only the first video stream that is not a cover is kept (0:V:0, see
// FFProbeStats.VideoTrackSkippingCovers); all other streams are dropped.
// Intra frames only is what lets Segment cut at any frame: see Segment for why the source can
// not be cut directly. An RGB input is converted with the matrix of RGBToYUV (see YUVMatrix), the
// chroma of a full chroma YUV input subsampled with the left siting (see FullChromaToMasterFilter).
//
// # WHY THE RAW FRAMES IN THE MASTER'S FFMPEG
//
// The light level of a PQ source is measured on every frame (see RawFrames), and the master decodes
// every frame already: a second output of its ffmpeg decodes nothing more. On 509 frames of a 4K HEVC
// excerpt, the master cut into its segments took 8.71 to 9.09 s, with that second output piped to
// the measure 10.66 to 12.34 s, the measure in a decode of its own 7.34 to 8.20 s (three runs each,
// a loaded machine; BENCHMARKS.md, Measured content light levels): a pass of its own would cost
// more than the second output does.
//
// # WHY THE PROGRESS IS COUNTED FROM THE FRAMES READ
//
// ffmpeg writes its progress to a file or its standard output, and the standard output carries the
// raw frames: another descriptor would need os/exec's ExtraFiles, which Windows does not support
// (see WHY THE BYTES AND NOT FFMPEG'S COUNTER in FeedFrames). The frames read are the frames decoded,
// which the master's encoder follows by its delay.
func FFV1VideoMaster(ctx context.Context, config FFV1VideoMasterConfig) (err error) {
	// Validate inputs
	if config.InputFilePath == "" {
		return errors.New("input path cannot be empty")
	}
	if config.RGBToYUV != "" && !config.RGBToYUV.Valid() {
		return fmt.Errorf("invalid matrix %q to convert RGB to YUV with", config.RGBToYUV)
	}
	if (config.OutputFilePath == "") == (config.SegmentsDir == "") {
		return errors.New("exactly one of the output file path and the segments directory must be set")
	}
	if config.SegmentsDir != "" {
		if err = checkScenesFrames(config.ScenesFrames); err != nil {
			return
		}
	}
	if config.RawFrames != nil {
		if !rawPlanarFormats[config.RawFormat.PixFmt] {
			return fmt.Errorf("invalid raw format %q", config.RawFormat.PixFmt)
		}
		if config.RawWidth <= 0 || config.RawHeight <= 0 {
			return fmt.Errorf("invalid raw frame size %dx%d", config.RawWidth, config.RawHeight)
		}
	}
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
	args := []string{"-y", "-loglevel", "error", "-nostats"}
	if config.RawFrames == nil { // see WHY THE PROGRESS IS COUNTED FROM THE FRAMES READ
		args = append(args, "-progress", "pipe:1", "-stats_period",
			strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64))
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
	args = append(args,
		"-i", config.InputFilePath,
		"-map", "0:V:0", // we only want the video stream
	)
	if config.RGBToYUV != "" {
		args = append(args, "-vf", RGBToYUVFilter(config.RGBToYUV))
	} else if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.InputFilePath}); err == nil &&
		stats.VideoTrackSkippingCovers() != nil && IsFullChromaYUV(stats.VideoTrackSkippingCovers().PixFmt) {
		args = append(args, "-vf", FullChromaToMasterFilter)
	}
	args = append(args,
		"-c:v", "ffv1", // encoded as ffv1
		"-g", "1", // with every frame self contained
		"-pix_fmt", masterPixelFormat, // in 10bits output
		"-fps_mode", "passthrough", // preserve original timestamps
	)
	if config.SegmentsDir != "" {
		args = append(args, segmentsOutputArgs(config.ScenesFrames, config.SegmentsDir)...)
	} else {
		args = append(args, config.OutputFilePath)
	}
	if config.RawFrames != nil {
		args = append(args,
			"-map", "0:V:0", // the same video, as decoded: the filter above is the master's output's alone
			"-fps_mode", "passthrough", // each frame written once (see WHY -fps_mode passthrough in FeedFrames)
			"-f", "rawvideo",
			"-pix_fmt", config.RawFormat.PixFmt, // at its own size and depth, repacked (see RawFormatOf)
			"pipe:1",
		)
	}
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	if config.RawFrames != nil {
		return ffv1VideoMasterRaw(ctx, config, args)
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	// Prepare output handling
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
	// Start progress monitoring (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		standardProgress(stdoutPipe, config.StatsReport, config.RuntimeError)
		close(progressDone)
	}()
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	return
}

// ffv1VideoMasterRaw runs the master's ffmpeg (args) whose standard output carries the raw frames of
// config.RawFrames, read as FeedFrames reads its frames: ffmpeg killed when ctx is done or a Write
// fails, and waited for before it returns.
func ffv1VideoMasterRaw(ctx context.Context, config FFV1VideoMasterConfig, args []string) (err error) {
	cmdCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	cmd := childprocess.CommandContext(cmdCtx, FFMPEGBinary, args...)
	stdoutPipe, started, err := rawFramesPipe(cmd, config.Debug) // see WHY A LARGER PIPE in FeedRawFrames
	if err != nil {
		return fmt.Errorf("error setting up stdout pipe: %w", err)
	}
	defer stdoutPipe.Close() // a pipe of rawFramesPipe is not closed by Wait
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		started()
		return fmt.Errorf("error setting up stderr pipe: %w", err)
	}
	err = cmd.Start()
	started()
	if err != nil {
		return fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
	}
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if prioErr := processpriority.Set(cmd.Process.Pid, ProcessPriority); prioErr != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, prioErr))
	}
	var report func(int)
	if config.StatsReport != nil {
		report = func(frames int) { config.StatsReport(ProgressStats{CurrentFrame: frames}) }
	}
	frames, partial, reported, readErr, writeErr := readFrames(ctx, cmdCtx, stop, stdoutPipe,
		config.RawFormat.FrameSize(config.RawWidth, config.RawHeight), config.RawFrames, report)
	<-stderrDone
	runErr := cmd.Wait()
	switch cause := context.Cause(cmdCtx); {
	case writeErr != nil:
		err = fmt.Errorf("error writing raw frame %d: %w", frames, writeErr)
	case cause != nil:
		err = fmt.Errorf("master of %s interrupted after %d frames: %w", config.InputFilePath, frames, cause)
	case runErr != nil:
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, runErr, getPrintableCMDLine(FFMPEGBinary, args))
	case readErr != io.EOF && readErr != io.ErrUnexpectedEOF:
		err = fmt.Errorf("error reading the raw frames from %s: %w", FFMPEGBinary, readErr)
	case partial != 0:
		err = fmt.Errorf("%s raw output does not make whole frames: %d frames, then %d bytes", FFMPEGBinary, frames, partial)
	default:
		if report != nil && reported != frames {
			report(frames)
		}
	}
	return
}
