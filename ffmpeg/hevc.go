package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

const (
	// HEVCLossless is a special QP value accepted by HEVC encode configs to request lossless mode.
	// Rejected by encoders that do not support it (hevc_vaapi).
	HEVCLossless = -1
)

/*
 * Libx265
 * ffmpeg -h encoder=libx265
 * https://x265.readthedocs.io/en/latest/cli.html
 */

// Libx265EncodingPreset represents the encoding preset for the libx265 HEVC encoder.
// Each preset trades encoding speed for compression efficiency.
type Libx265EncodingPreset string

const (
	// HEVCEncoderLibx265 is the FFmpeg encoder name for libx265 (HEVC software encoding).
	HEVCEncoderLibx265 Encoder = "libx265"

	// Libx265PresetUltrafast is the fastest preset with the lowest compression efficiency.
	Libx265PresetUltrafast Libx265EncodingPreset = "ultrafast"
	// Libx265PresetSuperfast offers very fast encoding at the cost of file size.
	Libx265PresetSuperfast Libx265EncodingPreset = "superfast"
	// Libx265PresetVeryfast provides fast encoding with moderate compression.
	Libx265PresetVeryfast Libx265EncodingPreset = "veryfast"
	// Libx265PresetFaster is faster than the default with slightly reduced compression.
	Libx265PresetFaster Libx265EncodingPreset = "faster"
	// Libx265PresetFast balances speed and compression better than faster presets.
	Libx265PresetFast Libx265EncodingPreset = "fast"
	// Libx265PresetMedium is the default preset balancing speed and compression.
	Libx265PresetMedium Libx265EncodingPreset = "medium"
	// Libx265PresetSlow is recommended for final encode, offering better compression at the cost of speed.
	Libx265PresetSlow Libx265EncodingPreset = "slow"
	// Libx265PresetSlower provides significantly better compression than slow.
	Libx265PresetSlower Libx265EncodingPreset = "slower"
	// Libx265PresetVeryslow offers very high compression efficiency but is very slow.
	Libx265PresetVeryslow Libx265EncodingPreset = "veryslow"
	// Libx265PresetPlacebo is the slowest preset with marginal gains over veryslow.
	Libx265PresetPlacebo Libx265EncodingPreset = "placebo"

	// HEVCLibx265QPMin is the minimum Quantization Parameter (QP) value for HEVC encoders.
	HEVCLibx265QPMin = 0
	// HEVCLibx265QPMax is the maximum Quantization Parameter (QP) value for HEVC encoders.
	HEVCLibx265QPMax = 51
)

// HEVCLibx265EncodeQPConfig holds the configuration for HEVC encoding using libx265.
type HEVCLibx265EncodeQPConfig struct {
	// Input
	Input string
	// Output
	Preset       Libx265EncodingPreset // if unset it will be set automatically to Libx265PresetMedium
	Quantization int
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCLibx265EncodeQP encodes a video file to HEVC/H.265 using the libx265 encoder via FFmpeg.
// This is a CPU-based software encoder, slower than the GPU encoders. How much smaller its files
// are at the same VMAF depends on the GPU encoder and on the content: 3% smaller than hevc_nvenc,
// 17% smaller than hevc_vaapi and 23% smaller than hevc_videotoolbox on the one content measured
// (see MANUAL.md, Encoders).
//
// # WHY THE VIDEO ALONE
//
// Every encoder function maps the video of its input and nothing else (-map 0:V:0, the first video
// stream that is not a cover, as every command reading a source: see
// FFProbeStats.VideoTrackSkippingCovers: the segments sptenc cuts hold none, a user's may). They used
// to map every stream and copy the others (-map 0 -c copy), which changed nothing for the
// segments sptenc cuts, video only, and broke the timing of a user's own: the segments of a
// pre-split directory may hold audio, their video starting some time after it. An encoder
// numbers its frames from the timestamp of the first one, counted in frames: with the audio
// copied beside it, a video starting 60 ms after its file is a frame after it in the encode
// (42 ms at 23.976 fps), and the concat places a file by its start, its earliest stream's. A
// source of 107 frames cut in three by ffmpeg's segment muxer with its AAC audio (the videos
// starting 0, 60 and 55 ms after their files) came out of encode with a frame of 83 ms and 81
// of its frames a frame late against the original, with libx265, hevc_nvenc, libsvtav1 and
// av1_nvenc alike; three segments whose second one alone has its video 22 ms after its audio,
// with a timestamp shared by two frames and 51 frames a frame late. Video only, an encode
// starts with its video wherever that is, the concat places it by its video, and both outputs
// hold the video timestamps of the original, frame by frame.
//
// Nothing reads the other streams of an encode: the output takes its audio, subtitles and the
// rest from the original file (see RemuxSwapVideo). The encodes of sptenc's own segments did
// not change: an encode and a batchsearch gave the same output as before, packet for packet.
func HEVCLibx265EncodeQP(ctx context.Context, config HEVCLibx265EncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if (config.Quantization < HEVCLibx265QPMin || config.Quantization > HEVCLibx265QPMax) && config.Quantization != HEVCLossless {
		return fmt.Errorf("quantization must be %d-%d or %d for lossless, got %d",
			HEVCLibx265QPMin, HEVCLibx265QPMax, HEVCLossless, config.Quantization,
		)
	}
	switch config.Preset {
	case Libx265PresetUltrafast, Libx265PresetSuperfast, Libx265PresetVeryfast,
		Libx265PresetFaster, Libx265PresetFast, Libx265PresetMedium,
		Libx265PresetSlow, Libx265PresetSlower, Libx265PresetVeryslow, Libx265PresetPlacebo:
		// valid, continue
	case "":
		config.Preset = Libx265PresetMedium
	default:
		return fmt.Errorf("invalid preset: %q", config.Preset)
	}
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		"-i", config.Input,
		"-map", "0:V:0", // the video alone, DO NOT map the other streams back: see WHY THE VIDEO ALONE above
		"-c:v", "libx265",
		"-profile:v", "main10",
		"-pix_fmt", "yuv420p10le",
		"-preset", string(config.Preset),
	}
	//// quality
	if config.Quantization == HEVCLossless {
		args = append(args,
			"-x265-params", "lossless=1",
		)
	} else {
		// No aq-mode here, on purpose: it used to be set to 3 (auto-variance with a bias to dark
		// scenes), x265 turns adaptive quantization and cu-tree off by itself in constant QP mode,
		// whatever is asked: -qp with aq-mode=0 and with aq-mode=3 give the very same stream, bit
		// for bit (they differ with -crf). With -qp, the QP asked is really the QP applied
		// (frame type offsets aside), and an aq-mode parameter in the command line only claims
		// something that does not happen. This is the opposite of NVENC, which keeps its AQ active
		// under constqp (see below).
		args = append(args,
			"-qp", strconv.Itoa(config.Quantization),
			"-x265-params", "log-level=error",
		)
	}
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // preserve original timestamps, prevent frame drop/duplicate
		"-max_interleave_delta", "0", // disable interleave buffering limit to avoid issues with large lossless packets
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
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
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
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

/*
 * HEVC NVEnc
 * ffmpeg -h encoder=hevc_nvenc
 */

const (
	// HEVCEncoderNVEnc is the FFmpeg encoder name for NVIDIA NVENC HEVC hardware encoding.
	HEVCEncoderNVEnc Encoder = "hevc_nvenc"

	// HEVCNVEncQPMin is the minimum Quantization Parameter (QP) value for HEVC encoders.
	HEVCNVEncQPMin = 0
	// HEVCNVEncQPMax is the maximum Quantization Parameter (QP) value for HEVC encoders.
	HEVCNVEncQPMax = 51
)

// HEVCNVEncEncodeQPConfig holds the configuration for HEVC encoding using NVIDIA NVENC.
type HEVCNVEncEncodeQPConfig struct {
	// Input
	Input  string
	Device int // NVIDIA GPU index, see CUDADefaultDevice
	// Output
	Preset       NVEncEncodingPreset // if unset it will be set automatically to NVEncPresetP4
	Quantization int
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCNVEncEncodeQP encodes a video file to HEVC/H.265 using the NVIDIA NVENC hardware encoder via FFmpeg.
func HEVCNVEncEncodeQP(ctx context.Context, config HEVCNVEncEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if (config.Quantization < HEVCNVEncQPMin || config.Quantization > HEVCNVEncQPMax) && config.Quantization != HEVCLossless {
		return fmt.Errorf("quantization must be %d-%d or %d for lossless, got %d",
			HEVCNVEncQPMin, HEVCNVEncQPMax, HEVCLossless, config.Quantization,
		)
	}
	// Preset validation and default
	preset := config.Preset
	switch preset {
	case NVEncPresetP1, NVEncPresetP2, NVEncPresetP3, NVEncPresetP4,
		NVEncPresetP5, NVEncPresetP6, NVEncPresetP7:
		// valid, continue
	case "":
		preset = NVEncPresetP4
	default:
		return fmt.Errorf("invalid preset: %q", preset)
	}
	// Auto-detect NVDEC compatibility from input codec
	nvdec := false
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video := stats.VideoTrackSkippingCovers(); video != nil {
			nvdec = IsNVDecCompatible(video.CodecName)
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for NVDEC auto-detection: %w, falling back to software decode", err))
	}
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		"-init_hw_device", fmt.Sprintf("cuda=nv:%d", config.Device),
		"-filter_hw_device", "nv",
	}
	//// nvdec ?
	if nvdec {
		args = append(args,
			"-hwaccel", "cuda",
			"-hwaccel_output_format", "cuda",
			"-hwaccel_device", "nv",
		)
	}
	args = append(args, "-i", config.Input)
	if nvdec {
		args = append(args, "-vf", "scale_cuda=format=p010le") // convert to 10bits if necessary while staying on CUDA device between nvdec and nvenc
	} else {
		args = append(args, "-vf", "hwupload,scale_cuda=format=p010le") // perform the 10bits conversion in CUDA for performance (as we are going to use nvenc)
	}
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// nvenc
	args = append(args,
		"-c:v", "hevc_nvenc",
		"-profile:v", "main10",
		"-preset", string(preset),
	)
	//// quality
	if config.Quantization == HEVCLossless {
		args = append(args,
			"-tune", "lossless",
		)
	} else {
		args = append(args,
			"-tune", "hq",
			"-rc", "constqp",
			"-qp", strconv.Itoa(config.Quantization),
			// Adaptive quantization off, passed explicitly. NVENC honors it under constqp,
			// despite NVIDIA documenting constqp as "the entire frame is encoded using QP
			// specified in constQP": the encoder is deterministic (same command, same stream)
			// and toggling -spatial-aq or -temporal-aq changes the stream, -qp being then a
			// base the driver lowers in flat and static areas. Those bits follow NVIDIA's
			// model of what the eye sees ("the required bit redistribution results in PSNR
			// drop in most of the cases", its programming guide), which the VMAF gate does
			// not reward: on 20 real segments, AQ on made 1.57 times the data at the same QP
			// (median) for one more point of fidelity, and turning it off reached fidelity 93
			// with 22% less data, on every one of them. On the two whole contents measured at
			// the default, the outputs came out 12% and 30% smaller, with more banding added,
			// under the CAMBI gate (BENCHMARKS.md, NVENC adaptive quantization): AQ holds
			// banding down on every segment at a cost in size on every segment, where the CAMBI
			// gate measures it on each one and lowers the QP only where it passes its threshold.
			// The search decides where quality goes, against the metrics gated, as it does with
			// libx265 and libsvtav1, whose adaptive quantization constant QP turns off.
			"-spatial-aq", strconv.Itoa(nvEncSpatialAQ),
			"-temporal-aq", strconv.Itoa(nvEncTemporalAQ),
		)
	}
	// No -rc-lookahead, on purpose: ffmpeg then reports no lookahead at -loglevel verbose, where
	// with one it reports "Lookahead enabled: depth 32, scenecut enabled, B-adapt enabled"; the
	// segments sptenc detects are shots already. With that lookahead (sptenc's until 2026-12-24)
	// the driver turned B frames into P frames: at the same QP, the size without it over the size with
	// it came to 1.000 or less, to three decimals, on 200 segments of 201 (1.001 on the other), and
	// the gate accepted a higher or equal QP on every one of 273, so the size at the gates is what
	// tells. At the default profile, on five excerpts of three animated sources, the outputs came out
	// 0.3% to 3.0% smaller without it, every segment passing either way, the CAMBI gate lowering as
	// many segments (the same ones where which was recorded), the final fidelity within 0.3
	// (BENCHMARKS.md, NVENC lookahead; no live-action SDR content measured). And with a lookahead,
	// every keyframe encoded during the end-of-stream flush carried a mastering display and a light
	// level SEI of zeros (with 32 frames, the first keyframe of a segment of 28 frames or fewer);
	// without one none did (BENCHMARKS.md, NVENC lookahead, HDR static metadata with a lookahead;
	// TestNVEncKeepsHDRStaticMetadata, which encode's acceptance of hevc_nvenc for a PQ source
	// declaring them rests on). ffmpeg's nvenc wrapper hands the driver that metadata through pointers
	// to locals of its frame submission, zeroed in the end-of-stream call, which the driver reads late
	// (inferred from the values observed: the driver is closed). Lossless (-tune lossless) needs none
	// either: without it a 4 s testsrc2 clip encoded with B and P frames, decoded bit-exact, and came
	// out 0.7% smaller.
	//
	// Not reported upstream. To retest once ffmpeg changes: in libavcodec/nvenc.c (master of
	// 2026-12), nvenc_send_frame declares its mastering display and content light level structures
	// as locals and stores their addresses in the picture parameters handed to nvEncEncodePicture;
	// a version keeping them alive until the driver has encoded the picture (allocated with the
	// frame, or copied into the encoder's context) would fix it. Check: encode a PQ clip of 12
	// frames declaring both (libx265's master-display and max-cll, decoded and given to hevc_nvenc
	// with sptenc's arguments) with -rc-lookahead 32, and read the side data of its first frame
	// (ffprobe -show_frames -read_intervals %+#1): zeros, the defect is there; the clip's values,
	// it is gone (TestNVEncKeepsHDRStaticMetadata, run with the lookahead put back, makes the
	// same check). Even then, bringing the lookahead back needs the size at the gates measured
	// again: the HDR defect is the second reason, the sizes above the first.
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // preserve original timestamps, prevent frame drop/duplicate
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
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
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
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

/*
 * HEVC VA-API
 * Linux only, vendor-agnostic (Intel/AMD).
 * ffmpeg -h encoder=hevc_vaapi
 * https://ffmpeg.org/ffmpeg-codecs.html#VAAPI-encoders
 */

const (
	// HEVCEncoderVAAPI is the FFmpeg encoder name for VA-API HEVC hardware encoding.
	HEVCEncoderVAAPI Encoder = "hevc_vaapi"

	// HEVCVAAPIQPMin is the minimum QP value usable with hevc_vaapi.
	// 0 is FFmpeg's "unset" sentinel: explicit_qp is only set when qp > 0
	// (vaapi_encode_h265.c), so 0 cannot actually be requested.
	HEVCVAAPIQPMin = 1
	// HEVCVAAPIQPMax is the maximum Quantization Parameter (QP) value for HEVC encoders.
	HEVCVAAPIQPMax = 52

	// VAAPIDefaultDevice is the default DRM render node (first GPU)
	VAAPIDefaultDevice = "/dev/dri/renderD128"
)

// HEVCVAAPIEncodeQPConfig holds the configuration for HEVC encoding using VA-API.
type HEVCVAAPIEncodeQPConfig struct {
	// Input
	Input  string
	Device string // DRM render node, if unset it will be set automatically to VAAPIDefaultDevice
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_vaapi and will return an error
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCVAAPIEncodeQP encodes a video file to HEVC/H.265 using the VA-API hardware encoder via FFmpeg.
func HEVCVAAPIEncodeQP(ctx context.Context, config HEVCVAAPIEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == HEVCLossless {
		// VA-API HEVC has no lossless mode; qp 0 is not even guaranteed to be honored by drivers
		return errors.New("hevc_vaapi does not support lossless encoding")
	}
	if config.Quantization < HEVCVAAPIQPMin || config.Quantization > HEVCVAAPIQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", HEVCVAAPIQPMin, HEVCVAAPIQPMax, config.Quantization)
	}
	if config.Device == "" {
		config.Device = VAAPIDefaultDevice
	}
	// Auto-detect VA-API decode compatibility from input codec
	vaapidec := false
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video := stats.VideoTrackSkippingCovers(); video != nil {
			vaapidec = IsVAAPIDecCompatible(video.CodecName)
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for VA-API decode auto-detection: %w, falling back to software decode", err))
	}
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	//// vaapi decoding ?
	if vaapidec {
		args = append(args,
			"-hwaccel", "vaapi",
			"-hwaccel_output_format", "vaapi",
			"-hwaccel_device", config.Device,
		)
	} else {
		args = append(args,
			"-init_hw_device", "vaapi=va:"+config.Device,
			"-filter_hw_device", "va",
		)
	}
	args = append(args, "-i", config.Input)
	if vaapidec {
		args = append(args, "-vf", "scale_vaapi=format=p010le") // convert to 10bits if necessary while staying on the GPU between decode and encode
	} else {
		args = append(args, "-vf", "hwupload,scale_vaapi=format=p010le") // perform the 10bits conversion on GPU for performance (as we are going to use vaapi encode)
	}
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// vaapi
	args = append(args,
		"-c:v", "hevc_vaapi",
		"-profile:v", "main10",
	)
	//// quality
	args = append(args,
		"-rc_mode", "CQP", // constant QP: the QP asked is the QP applied, deterministic for the per-scene quality loop
		"-qp", strconv.Itoa(config.Quantization),
	)
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // preserve original timestamps, prevent frame drop/duplicate
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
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
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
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

/*
 * HEVC D3D12VA
 * Windows only, Direct3D 12 hardware acceleration.
 * ffmpeg -h encoder=hevc_d3d12va
 * Windows only, vendor-agnostic (Intel/AMD/NVIDIA).
 * No GPU scaling filter exists for D3D12 (scale_d3d12 does not exist in FFmpeg),
 * so 8-bit sources require a CPU round-trip (hwdownload,format=p010le,hwupload).
 */

const (
	// HEVCEncoderD3D12VA is the FFmpeg encoder name for D3D12VA HEVC hardware encoding.
	HEVCEncoderD3D12VA Encoder = "hevc_d3d12va"

	// HEVCD3D12VAQPMin is the minimum QP value usable with hevc_d3d12va.
	// 0 is FFmpeg's "unset" sentinel (same explicit_qp semantics as VAAPI),
	// so 1 is the lowest value actually requestable.
	HEVCD3D12VAQPMin = 1
	// HEVCD3D12VAQPMax is the maximum QP value accepted by hevc_d3d12va.
	HEVCD3D12VAQPMax = 52

	// D3D12VADefaultDevice is the default Direct3D 12 adapter index (first GPU).
	D3D12VADefaultDevice = 0
)

// HEVCD3D12VAEncodeQPConfig holds the configuration for HEVC encoding using D3D12VA.
type HEVCD3D12VAEncodeQPConfig struct {
	// Input
	Input  string
	Device int // Direct3D 12 adapter index, see D3D12VADefaultDevice
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_d3d12va and will return an error
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCD3D12VAEncodeQP encodes a video file to HEVC/H.265 using the D3D12VA hardware encoder via FFmpeg.
// The encoder only accepts hardware frames ("Supported pixel formats: d3d12"), so hwupload is
// mandatory on the software decode path. 4:2:2 and 4:4:4 chroma subsampling are not supported.
// WARNING: currently untested
func HEVCD3D12VAEncodeQP(ctx context.Context, config HEVCD3D12VAEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == HEVCLossless {
		// D3D12VA HEVC has no lossless mode
		return errors.New("hevc_d3d12va does not support lossless encoding")
	}
	if config.Quantization < HEVCD3D12VAQPMin || config.Quantization > HEVCD3D12VAQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", HEVCD3D12VAQPMin, HEVCD3D12VAQPMax, config.Quantization)
	}
	// Auto-detect D3D12VA decode compatibility and pixel format from input
	d3d12dec := false
	pixFmt := ""
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video := stats.VideoTrackSkippingCovers(); video != nil {
			d3d12dec = IsD3D12DecCompatible(video.CodecName)
			pixFmt = video.PixFmt
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for D3D12VA decode auto-detection: %w, falling back to software decode", err))
	}
	// Reject chroma formats that D3D12VA does not support
	if strings.Contains(pixFmt, "422") || strings.Contains(pixFmt, "444") {
		return errors.New("d3d12va does not support 4:2:2 or 4:4:4 chroma subsampling")
	}
	is10Bit := strings.Contains(pixFmt, "p10") || strings.Contains(pixFmt, "10le")
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		// named device shared by decoder, filters and encoder: same GPU guaranteed
		"-init_hw_device", "d3d12va=d12:" + strconv.Itoa(config.Device),
		"-filter_hw_device", "d12",
	}
	//// d3d12 decoding ?
	if d3d12dec {
		args = append(args,
			"-hwaccel", "d3d12va",
			"-hwaccel_output_format", "d3d12",
			"-hwaccel_device", "d12", // reuse the named device
		)
	}
	args = append(args, "-i", config.Input)
	//// filter chain: stay on GPU or convert to p010le when necessary
	if d3d12dec {
		if !is10Bit {
			// 8-bit source: round-trip through CPU for 10-bit conversion (no scale_d3d12 filter exists)
			args = append(args, "-vf", "hwdownload,format=p010le,hwupload")
		}
		// 10-bit source: d3d12 frames pass straight through, no filter needed
	} else {
		if is10Bit {
			args = append(args, "-vf", "hwupload") // 10-bit software frames → d3d12
		} else {
			args = append(args, "-vf", "format=p010le,hwupload") // 8-bit → 10-bit conversion, then upload
		}
	}
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// d3d12va
	args = append(args,
		"-c:v", "hevc_d3d12va",
		"-profile:v", "main10",
	)
	//// quality
	args = append(args,
		"-rc_mode", "CQP", // constant QP: the QP asked is the QP applied, deterministic for the per-scene quality loop
		"-qp", strconv.Itoa(config.Quantization),
	)
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // preserve original timestamps, prevent frame drop/duplicate
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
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
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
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

/*
 * HEVC VideoToolbox
 * macOS only, Apple Silicon recommended for constant quality (-q:v).
 * ffmpeg -h encoder=hevc_videotoolbox
 */

const (
	// HEVCEncoderVideoToolbox is the FFmpeg encoder name for VideoToolbox HEVC hardware encoding.
	HEVCEncoderVideoToolbox Encoder = "hevc_videotoolbox"

	// HEVCVideoToolboxQPMin is the minimum QP value usable with hevc_videotoolbox.
	// VideoToolbox uses -q:v with a 1-100 scale where 100 is best quality.
	// sptenc internally inverts this so lower QP = higher quality (1 -> 100).
	HEVCVideoToolboxQPMin = 1
	// HEVCVideoToolboxQPMax is the maximum QP value usable with hevc_videotoolbox.
	// Internal QP 100 maps to VideoToolbox quality 1 (worst).
	HEVCVideoToolboxQPMax = 100
)

// videoToolboxEncodes lets one hevc_videotoolbox encode run at a time in the process (see
// HEVCVideoToolboxEncodeQP).
var videoToolboxEncodes sync.Mutex

// HEVCVideoToolboxEncodeQPConfig holds the configuration for HEVC encoding using VideoToolbox.
type HEVCVideoToolboxEncodeQPConfig struct {
	// Input
	Input string
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_videotoolbox and will return an error
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCVideoToolboxEncodeQP encodes a video file to HEVC/H.265 using the VideoToolbox hardware encoder via FFmpeg.
func HEVCVideoToolboxEncodeQP(ctx context.Context, config HEVCVideoToolboxEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == HEVCLossless {
		// VideoToolbox HEVC has no lossless mode
		return errors.New("hevc_videotoolbox does not support lossless encoding")
	}
	if config.Quantization < HEVCVideoToolboxQPMin || config.Quantization > HEVCVideoToolboxQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", HEVCVideoToolboxQPMin, HEVCVideoToolboxQPMax, config.Quantization)
	}
	// Invert QP to VideoToolbox quality scale: internal QP 1 (best) -> 100, QP 100 (worst) -> 1
	quality := 101 - config.Quantization
	// Auto-detect VideoToolbox decode compatibility and pixel format from input
	vtdec := false
	pixFmt := ""
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video := stats.VideoTrackSkippingCovers(); video != nil {
			vtdec = IsVideoToolboxDecCompatible(video.CodecName)
			pixFmt = video.PixFmt
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for VideoToolbox decode auto-detection: %w, falling back to software decode", err))
	}
	is10Bit := strings.Contains(pixFmt, "p10") || strings.Contains(pixFmt, "10le")
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	//// videotoolbox decoding ?
	if vtdec {
		args = append(args,
			"-hwaccel", "videotoolbox",
		)
	}
	args = append(args, "-i", config.Input)
	//// filter chain: convert to 10-bit when necessary (scale_vt does not support bit-depth conversion)
	if !is10Bit {
		if vtdec {
			// 8-bit hw decode: round-trip through CPU for 10-bit conversion
			args = append(args, "-vf", "hwdownload,format=p010le,hwupload")
		} else {
			// 8-bit software decode: convert to 10-bit software frames
			args = append(args, "-vf", "format=p010le")
		}
	}
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// videotoolbox
	args = append(args,
		"-c:v", "hevc_videotoolbox",
		"-profile:v", "main10",
	)
	//// quality
	args = append(args,
		"-q:v", strconv.Itoa(quality),
	)
	//// keyframe interval: DO NOT REMOVE
	// Without -g, hevc_videotoolbox puts a keyframe every 12 frames: 12 is libavcodec's generic
	// default for every encoder, which the wrappers of libx265 and NVENC replace with their
	// library's own choice and the VideoToolbox wrapper does not, passing it on as
	// kVTCompressionPropertyKey_MaxKeyFrameInterval (FFmpeg n9.0.2, videotoolboxenc.c). -g 0
	// would leave that property unset, to VideoToolbox's own default ("the video encoder should
	// choose where to place all key frames", Apple's header): on a segment of the episode of
	// BENCHMARKS.md (270 frames, M4 Max, ffmpeg 9.0.1), it placed one every 30 frames. 250 is
	// libx265's default maximum, and libx265 and NVENC, left to their defaults, put their
	// keyframes on the same frames of that segment (0 and 250; with the B-frames allowed below,
	// VideoToolbox puts its second one at 248: -g sets a maximum, and it keeps its keyframes 248
	// frames apart on the whole episode). At the quality the search keeps (fidelity harmonic mean
	// 93), the segment took 4.07 MB every 12 frames, 2.34 MB every 30 and 0.91 MB with 250, which
	// passed at -q:v 60 where the other two needed 62. On the whole episode (-C 2), -g 250 made
	// the video 17% smaller than every 12 frames, smaller on 147 of the 159 segments compared, 3
	// to 7 times on the end credits and that segment. Passed explicitly, not left to the wrapper:
	// a change of its default in FFmpeg would change sptenc's outputs, and the QPs its cache
	// learned, without notice.
	args = append(args,
		"-g", "250",
	)
	//// frame reordering (B-frames)
	// Without -bf, hevc_videotoolbox encodes I and P frames only: libavcodec's generic default is
	// -bf 0, which the VideoToolbox wrapper turns into kVTCompressionPropertyKey_AllowFrameReordering
	// set to false (FFmpeg n9.0.2, videotoolboxenc.c), against VideoToolbox's own default ("True by
	// default", Apple's header). The wrapper reads -bf as allowed or not, not as a number of
	// B-frames: -bf 1 and -bf 4 gave the same encode. On the episode of BENCHMARKS.md (M4 Max,
	// ffmpeg 9.0.1, with -g 250), VideoToolbox made 74% of the frames B-frames and the video came
	// out 17% smaller at the default gates, smaller on 155 of its 163 segments, the QP the search
	// kept moving on 19 of them only (10 up, 9 down).
	args = append(args,
		"-bf", "1",
	)
	//// parameter sets in-band, before every keyframe: DO NOT REMOVE
	// hevc_videotoolbox writes the quality into the PPS (init_qp_minus26) and emits the
	// VPS/SPS/PPS only once, in the container extradata. When segments encoded at different
	// qualities are concatenated (stream copy), only the extradata of the first one survives:
	// every following segment is then decoded against a PPS that is not its own. VideoToolbox
	// refuses the first foreign frame and never recovers (decode error rate exceeded), the
	// software decoder silently outputs garbage (PSNR ~8 dB against the segment alone). The
	// concat demuxer only re-inserts headers for H.264, so the segments must carry their own:
	// dump_extra copies the extradata before each keyframe, ~90 bytes per keyframe. libx265
	// keeps its PPS constant whatever the QP and NVENC repeats its headers on every IDR by
	// itself, which is why they do not need it.
	args = append(args,
		"-bsf:v", "dump_extra",
	)
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // preserve original timestamps, prevent frame drop/duplicate
		"-max_interleave_delta", "0",
		config.Output,
	)
	//// one encode at a time: DO NOT REMOVE
	// Two hevc_videotoolbox encodes running at the same time change each other's output, although
	// nothing is shared between the two ffmpeg processes but the media engine of the chip. On a
	// segment of the episode of BENCHMARKS.md (M4 Max, ffmpeg 9.0.1), 10 encodes run alone gave the
	// same stream (the same size, the same pictures, 2 keyframes); of 20 encodes run two at a time,
	// 17 came out with one or two keyframes more, from 9 to 24% larger, and -prio_speed 0 changed
	// nothing (16 of 20). VideoToolbox's hardware decoding does not disturb an encode: 20 encodes
	// run while a decode loop or a VMAF pass decoded through it were all the lone one. So the
	// encodes wait for each other, while everything else a worker does (counting frames, VMAF,
	// decoding through VideoToolbox) stays concurrent: -C 1 would make the output the same too,
	// but by giving up that concurrency as well. On the whole episode, the search with the lock
	// gave the same output at -C 2 and -C 1, segment by segment, and took 13% longer at -C 1;
	// without the lock, 71 of its 163 segments came out different at -C 2, with 81 keyframes more
	// and another QP on 6 of them. The lock covers the encodes of this process only: two sptenc
	// processes encoding with VideoToolbox at the same time still disturb each other.
	// cmd/concurrency-check repeats the test on any machine, on a synthetic clip or a given file,
	// and says whether the encodes still need to be kept apart (BENCHMARKS.md, Two encodes at
	// once, for its results).
	videoToolboxEncodes.Lock()
	defer videoToolboxEncodes.Unlock()
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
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
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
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
