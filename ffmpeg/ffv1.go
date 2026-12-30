package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

// masterPixelFormat is the pixel format of the master, and of every encode: 10-bit 4:2:0.
const masterPixelFormat = "yuv420p10le"

// frameIndexTimestamps is the first filter of every encode of decoded frames, the master's and
// each encoder function's (frameIndexTimestampsFromZero where its config's FromZero is set): it
// gives frame N the time of the frame the first one rounds to plus N frames at FRAME_RATE (the
// rate of the frames in the filter graph, which the encoder's time base is made of), in the time
// base of the filter (TB), rounded to its tick. The encoder then rescales
// each timestamp to its own time base, one tick per frame, and gets the index of the frame back.
// The pictures are left as they are. Where the frame rate is not a number, the timestamps are left
// as they are too (a guard: no input made for this reached it). A first frame without a timestamp
// would not be: it would keep none, and every frame after it would come a frame late, setpts taking
// STARTPTS from the first frame that has one (a filter graph giving the first of frames at 21, 63,
// 104 ms... none put the others at 125, 167, 208 ms..., with 9.0.2 and the master build of 2026-12
// alike). ffmpeg gave the first decoded frame a timestamp on every input tried, among them raw
// MPEG-2 and H.264 streams and an AVI file of MPEG-4 part 2 with B-frames, whose first packets have
// none. frameIndexTimestampsFromZero, counting from N alone, numbers such frames from 0.
//
// # WHY THE INDEX OF THE FRAME, NOT ITS TIMESTAMP
//
// An encode run with -fps_mode passthrough and no -enc_time_base gives its encoder the time base
// 1/frame rate (fftools' default for video) and rescales the timestamp of each frame into it on its
// own, to the nearest tick. Where the frames lie on the frame grid, that is their index. Where they
// lie half a frame off it, their container having rounded them to the millisecond, some round down
// and some up: two frames on one tick and none on the next. Measured with ffmpeg 9.0.2 and its
// master build of 2026-12 (N-130592) alike, on 48 frames of testsrc2 at 24 fps in FFV1 joined in
// Matroska to a FLAC audio, the video 20.83 ms after it (-itsoffset 0.0208333: frames at 21, 63, 104,
// 146 ms...): the master held 16 timestamps shared by two frames (42, 83, 83, 167, 208, 208...); the
// segment muxer wrote the second of each pair 1 ms later (83, 84), and the encodes of those segments,
// rounding them again, put them back on one tick. encode of a 96-frame source of that kind, cut in
// three, completed with status 0 and an output holding 32 timestamps shared by two frames, frames of
// 0, 42 and 83 ms, the frame counts all right. libx265, libsvtav1, hevc_nvenc and av1_nvenc did the
// same given such an input directly (31 of 47 frames not a frame after the previous one, NVDEC
// decoding an HEVC one), which is what the segments of a pre-split directory are when they hold no
// master. Such a stream has a constant frame rate, its frames lasting 41 and 42 ms as those of a
// stream on the grid do, and ffmpeg's segment muxer makes one: -reset_timestamps 1 on a Matroska file
// holding HEVC and FLAC audio at 44.1 kHz put the video 146 ms after the audio with the master build
// (3.504 frames, 48 shared timestamps of 144 in its master), 147 ms with 9.0.2 (none).
//
// The index is what the rest of the pipeline counts in: the master is cut by frame counts, the
// concat states each segment's duration from its frame count and snaps to the frame grid, VMAF
// pairs the frames by their order, and the remux puts the video where the original's starts against
// its audio (see RemuxVideoOffset). The first frame keeps the tick it rounded to, so a stream on the
// grid gets the timestamps it got before: the master the same packets on Matroska, MPEG-TS and MP4
// sources (TestFrameIndexTimestamps), and encode the same output, packet for packet, on sources
// starting with their audio and 123 ms after it, with AAC audio, at 24000/1001 and 60000/1001, RGB
// and 4:4:4, and on a pre-split directory cut by the segment muxer with AAC audio, with both builds.
// A variable frame rate is refused before the master (see FFProbeBinaryStream.IsConstantFrameRate).
//
// Rejected: -enc_time_base demux, which keeps the timestamps of the input, off the grid, in the
// master and the encodes, and changes the time base of every encoder for every source; -r as an
// input option, which numbers the frames from 0 too, the master included, and needs the rate in
// every command.
const frameIndexTimestamps = "setpts='if(isnan(FRAME_RATE*STARTPTS),PTS," +
	"round((round(STARTPTS*TB*FRAME_RATE)+N)/(FRAME_RATE*TB)))'"

// frameIndexTimestampsFromZero numbers the frames as frameIndexTimestamps does, but from 0: frame N
// gets the time of N frames at FRAME_RATE, whatever the time of the first one, so the encode starts
// at 0. Where the frame rate is not a number, the timestamps are left as they are. The encoder
// functions use it when their config's FromZero is set, which sptenc's pipeline does for every
// encode (see pipeline.EncoderAdapter).
//
// # WHY FROM ZERO IN THE PIPELINE
//
// The merge of the encodes places each file where the previous one ends, by the file's start: the
// concat demuxer takes the start ffprobe gives as format start_time off each file's timestamps, and
// 0 where it gives none. An HEVC encode of a single frame holds no decoding timestamp in Matroska,
// and ffprobe gives it no start: libx265 given a segment of one frame starting one frame after its
// FLAC audio wrote that frame at 0.042 s, its decoding timestamp and the file's start N/A (libsvtav1
// wrote both at 0.042 s). Placed as starting at 0, that frame lands a frame late, on the next
// segment's first one: encode of a pre-split directory of segments of 1, 22, 1 and 24 frames, each
// video one frame or half a frame after its audio, completed with status 0 and an output holding 2
// timestamps shared by two frames and 46 of its 48 frames a frame from the original's, with libx265
// and hevc_nvenc, with the master build of 2026-12 (N-130592) and with 9.0.2. Numbered from 0, every
// encode starts at 0 and the merge places each one where its segment starts, the output on the
// original's timestamps (TestEncodePreSplitOneFrameSegments).
//
// The segments sptenc cuts start at 0 already (the segment muxer resets each one's timestamps), and
// so do their encodes either way; the segments of a pre-split directory may start later, which the
// merge took off each encode by its start where ffprobe gives one. The outputs of encode did not
// change, packet for packet, in 142 runs with libx265, libsvtav1, hevc_nvenc and av1_nvenc and both
// builds: Matroska, MP4 and MPEG-TS sources at 23.976, 25, 29.97 and 59.94 fps, a video 123 ms after
// its audio, RGB, 4:4:4 and PQ sources (PQ with the master build alone, 9.0.2 running no HDR
// model), a pre-split directory cut by the segment muxer, its videos 41 to 83 ms after their
// files, and one of segments of 1, 22, 1 and 24 frames starting with their video.
//
// Rejected: numbering every encode of the public encoder functions from 0, which changes what they
// write for every caller (an encode kept the start of its input, rounded to a frame, before the
// frames were numbered by their index). Not tried: placing each encode in the merge by the first
// timestamp of its video (one more probe per segment, and inpoint lines in the concat list, which
// the concat demuxer seeks to), a change of the merge for a start the encodes need not have.
const frameIndexTimestampsFromZero = "setpts='if(isnan(FRAME_RATE),PTS,round(N/(FRAME_RATE*TB)))'"

// encodeTimestamps returns the filter numbering the frames of an encode by their index: from 0 when
// fromZero is set (frameIndexTimestampsFromZero), from the tick the first one rounds to otherwise
// (frameIndexTimestamps).
func encodeTimestamps(fromZero bool) string {
	if fromZero {
		return frameIndexTimestampsFromZero
	}
	return frameIndexTimestamps
}

// FFV1VideoMasterConfig holds the configuration for FFV1VideoMaster().
type FFV1VideoMasterConfig struct {
	// Input
	InputFilePath string
	// RGBToYUV is the matrix an RGB input is converted with (see YUVMatrix), empty for a YUV one.
	RGBToYUV YUVMatrix
	// GrayRange is the range of a gray input when the caller has read it (see ReadGrayRange): empty, it
	// is read here.
	GrayRange GrayRange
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
	// master's own conversions (RGBToYUV, FullChromaToMasterFilter, LimitedGrayToMasterFilter), at
	// their size (RawWidth x RawHeight, see FFProbeBinaryStream.DecodedSize), in RawFormat (see
	// RawFormatOf), one whole frame per Write: a second output of the same ffmpeg, the frames decoded once for both
	// (see WHY THE RAW FRAMES IN THE MASTER'S FFMPEG). StatsReport is then given the frames written
	// to RawFrames (CurrentFrame alone), not ffmpeg's progress.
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
// chroma of a full chroma YUV input subsampled with the left siting (see FullChromaToMasterFilter), and
// the luma of a limited range gray one kept as it is (see LimitedGrayToMasterFilter).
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
	filters := []string{frameIndexTimestamps} // every frame once on the frame grid: see frameIndexTimestamps
	var chromaLocation string                 // see masterChromaLocation
	if config.RGBToYUV != "" {
		filters = append(filters, RGBToYUVFilter(config.RGBToYUV))
	} else if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.InputFilePath}); err == nil && stats.VideoTrackSkippingCovers() != nil {
		video := stats.VideoTrackSkippingCovers()
		limitedGray, err := isLimitedGray(ctx, config.InputFilePath, video, config.GrayRange, config.Debug)
		if err != nil {
			return err
		}
		switch {
		case IsFullChromaYUV(video.PixFmt):
			filters = append(filters, FullChromaToMasterFilter)
		case limitedGray:
			filters = append(filters, LimitedGrayToMasterFilter)
		default:
			chromaLocation = EncodeChromaLocation(video)
		}
	}
	args = append(args, "-vf", strings.Join(filters, ","))
	args = append(args,
		"-c:v", "ffv1", // encoded as ffv1
		"-g", "1", // with every frame self contained
		"-pix_fmt", masterPixelFormat, // in 10bits output
	)
	if chromaLocation != "" {
		args = append(args, masterChromaLocation, chromaLocation)
	}
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp frameIndexTimestamps gave it
	)
	if config.SegmentsDir != "" {
		args = append(args, segmentsOutputArgs(config.ScenesFrames, config.SegmentsDir)...)
	} else {
		args = append(args, config.OutputFilePath)
	}
	if config.RawFrames != nil {
		args = append(args,
			"-map", "0:V:0", // the same video, as decoded: the filter above is the master's output's alone
			// numbered by their index as the master's frames are, the pictures untouched: the rawvideo
			// muxer writes no timestamp, but ffmpeg checks them on its way, and a source whose frames
			// sit half a frame off the grid printed one error line per shared tick (42 for 144 frames
			// at 24000/1001 of a Matroska file whose video starts 20.7 ms after its audio, every frame
			// written all the same: see frameIndexTimestamps)
			"-vf", frameIndexTimestamps,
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

// masterChromaLocation is the output option the master of a 4:2:0 YUV source declares its chroma
// location with: the source's (see EncodeChromaLocation, which gives it; nothing is declared for a
// source declaring none). An RGB, full chroma or limited range gray source has its chroma on the
// left by its filter, which declares it (see RGBToYUVFilter, FullChromaToMasterFilter and
// LimitedGrayToMasterFilter); any other source is converted to 4:2:0 by -pix_fmt, which sites and
// declares its chroma as the build does (see WHY 4:2:0 INPUTS ALONE in EncodeChromaLocation).
//
// # WHY
//
// ffmpeg 9.0.2's conversion of an 8-bit 4:2:0 source to the 10 bits of the master drops its
// location: the master of an 8-bit H.264 clip declaring topleft declared none, its pictures the same,
// and so did the master of a clip declaring left; its encodes then decoded as left, HEVC's default,
// pictures sited topleft read half a chroma sample off. ffmpeg's master build of 2026-12 (N-130592)
// keeps it, and so did 9.0.2 on a 10-bit source, which it does not convert. With the option, the
// masters of the three clips declared their source's location with both builds, their pictures the
// same MD5 as without it, the same with both builds (640x360 testsrc2 subsampled at each location).
// A filter would do too (scale=out_chroma_loc= before format=, or setparams=chroma_location= after
// it, both run: the same pictures and declarations), the option needs no filter graph of its own.
//
// # EDGE CASES
//
//   - A 4:2:2 source is left out on purpose: given -chroma_sample_location, ffmpeg 9.0.2 declared the
//     source's topleft on pictures it had sited as it sites a 4:2:2 source declaring left (the same
//     MD5), where the master build sited them topleft.
const masterChromaLocation = "-chroma_sample_location"
