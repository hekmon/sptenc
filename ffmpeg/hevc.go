package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// With hevc_nvenc, extreme noise comes out damaged without an error: see HEVCNVEncEncodeQP.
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
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), which the decoder gives
	// every frame and the encoder writes in its stream and its container (see ContentLightOption).
	ContentLight *LightLevel
	// Output
	Preset       Libx265EncodingPreset // if unset it will be set automatically to Libx265PresetMedium
	Quantization int
	Output       string // .mkv (Matroska) file recommended: the most permissive container for stream copy
	// FromZero numbers the frames from 0 (frameIndexTimestampsFromZero), not from the tick the
	// first one rounds to (frameIndexTimestamps): the encode starts at 0 wherever its input's video
	// starts. sptenc's pipeline sets it.
	FromZero bool
	// OwnPriority leaves ffmpeg at the priority of this process, for the encodes of a probe (see EncodeTrial).
	OwnPriority bool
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
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
//
// # WHY THE VIDEO ALONE
//
// Every encoder function maps the video of its input and nothing else (-map 0:V:0, the first video
// stream that is not a cover, as every command reading a source: see
// FFProbeStats.VideoTrackSkippingCovers: the segments sptenc cuts hold none, a user's may). Mapping
// every stream and copying the others (-map 0 -c copy) would change nothing for the segments sptenc
// cuts, video only, and breaks the timing of a user's own: the segments of a pre-split directory
// may hold audio, their video starting some time after it. An encoder numbers its frames from the
// timestamp of the first one, counted in frames: with the audio copied beside it, a video starting
// 60 ms after its file is a frame after it in the encode (42 ms at 23.976 fps), and the concat
// places a file by its start, its earliest stream's. A source of 107 frames cut in three by
// ffmpeg's segment muxer with its AAC audio (the videos starting 0, 60 and 55 ms after their files)
// then came out of encode with a frame of 83 ms and 81 of its frames a frame late against the
// original, with libx265, hevc_nvenc, libsvtav1 and av1_nvenc alike; three segments whose second
// one alone has its video 22 ms after its audio, with a timestamp shared by two frames and 51
// frames a frame late. Video only, an encode starts with its video wherever that is, the concat
// places it by its video, and both outputs hold the video timestamps of the original, frame by
// frame. sptenc's pipeline has its encodes start at 0 besides (FromZero): the concat places a file
// by the start ffprobe gives, which an HEVC encode of one frame does not have (see
// frameIndexTimestampsFromZero).
//
// Nothing reads the other streams of an encode: the output takes its audio, subtitles and the rest
// from the original file (see RemuxSwapVideo).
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
	if err = validContentLight(config.ContentLight); err != nil {
		return
	}
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	if config.ContentLight != nil { // the light level declared: see ContentLightOption
		args = append(args, "-content_light", ContentLightOption(*config.ContentLight))
	}
	args = append(args,
		"-i", config.Input,
		"-map", "0:V:0", // the video alone, DO NOT map the other streams back: see WHY THE VIDEO ALONE above
		"-vf", encodeTimestamps(config.FromZero), // every frame once on the frame grid: see encodeTimestamps
		"-c:v", "libx265",
		"-profile:v", "main10",
		"-pix_fmt", "yuv420p10le",
		"-preset", string(config.Preset),
	)
	//// quality
	if config.Quantization == HEVCLossless {
		args = append(args,
			"-x265-params", "lossless=1",
		)
	} else {
		// No aq-mode here, on purpose: x265 turns adaptive quantization and cu-tree off by itself
		// in constant QP mode, whatever is asked: -qp with aq-mode=0 and with aq-mode=3 give the
		// very same stream, bit for bit (they differ with -crf). With -qp, the QP asked is really
		// the QP applied (frame type offsets aside), and an aq-mode parameter in the command line
		// only claims something that does not happen. This is the opposite of NVENC, which keeps
		// its AQ active under constqp (see below).
		args = append(args,
			"-qp", strconv.Itoa(config.Quantization),
			"-x265-params", "log-level=error",
		)
	}
	//// the chroma location of the pictures, in the bitstream
	// libx265 writes the one of its frames, which the filter writes again: the same packets (see
	// EncodeChromaLocation). Frames that lost it on their way to the encoder are declared there all
	// the same: ffmpeg 9.0.2's conversion of an 8-bit input to 10 bits drops it (an 8-bit H.264 clip
	// declaring topleft, encoded with these arguments, chroma_loc_info_present_flag 0, where the
	// master build of 2026-12 wrote topleft).
	if bsf := hevcChromaLocationBSF(probeChromaLocation(ctx, config.Input, config.RuntimeError)); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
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
	if !config.OwnPriority {
		if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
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
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), which the decoder gives
	// every frame and the encoder writes in its container (see ContentLightOption), and what
	// sptenc writes in its stream.
	ContentLight *LightLevel
	// Output
	Preset       NVEncEncodingPreset // if unset it will be set automatically to NVEncPresetP4
	Quantization int
	Output       string // .mkv (Matroska) file: the only one taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
	// FromZero numbers the frames from 0 (frameIndexTimestampsFromZero), not from the tick the
	// first one rounds to (frameIndexTimestamps): the encode starts at 0 wherever its input's video
	// starts. sptenc's pipeline sets it.
	FromZero bool
	// OwnPriority leaves ffmpeg at the priority of this process, for the encodes of a probe (see EncodeTrial).
	OwnPriority bool
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// scaleCUDAFormats are the pixel formats a software decode can give that scale_cuda converts to p010le,
// with ffmpeg's master build of 2026-12 (N-130592) and with 9.0.2, every format they know tried. The
// first takes rgb0, bgr0, rgba and bgra too, which the second refuses: they are left out.
var scaleCUDAFormats = []string{
	"yuv420p", "yuv422p", "yuv444p", "nv12", "nv16",
	"yuv420p10le", "yuv422p10le", "yuv444p10le", "p010le", "p210le",
	"p012le", "p212le", "p016le", "p216le", "yuv444p16le", "yuv444p10msble", "yuv444p12msble",
}

// scaleCUDATakes reports whether the NVENC functions upload the pictures of an input decoded in software,
// of ffprobe's pixel format pixFmt (empty when it is not known), as they are, for scale_cuda to bring
// them to 10 bits on the GPU. It refuses the others ("Unsupported input format", and the encode fails):
// gray, an alpha channel, 12 bits in planes, the full range 8-bit formats of MJPEG (yuvj420p). Those are
// converted to p010le on the CPU, then uploaded.
//
// The formats named are those that pass, not those that do not: one that is not known here is converted,
// where it could fail. ffmpeg 9.0.2 converts most of those refused by itself before the upload, to a
// format of its choice: named, it is the same with every ffmpeg.
func scaleCUDATakes(pixFmt string) bool { return slices.Contains(scaleCUDAFormats, pixFmt) }

// HEVCNVEncEncodeQP encodes a video file to HEVC/H.265 using the NVIDIA NVENC hardware encoder via FFmpeg.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// An input of an odd width or height comes out a column or a row larger (see CheckEncodeSize).
//
// HEVCLossless is not lossless on extreme noise: a picture taking more than about 25 bits per pixel is
// cut short by the driver, as a packet of av1_nvenc is (see AV1NVEncEncodeQP), and nothing tells of it.
// The function returns no error, RuntimeError gets no line, the file holds every picture and decodes
// without an error, but the pictures cut are wrong (samples at 0 or 1023 at random: 15 to 20 dB from the
// input). Counting the frames does not find it: a caller that must be sure compares the decoded pictures
// with the input's, or encodes with HEVCLibx265EncodeQP. Uniform noise fits, and so did every other
// content tried. The same extreme noise fits at QP 0, whose pictures are the largest of any QP: no encode
// of sptenc, which asks for no lossless one, is concerned (BENCHMARKS.md, Packets av1_nvenc cuts short).
//
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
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
	if err = validContentLight(config.ContentLight); err != nil {
		return
	}
	// Auto-detect NVDEC compatibility from input codec
	// The same probe gives the chroma location of the input (see the bitstream filter below)
	nvdec := false
	pixFmt := ""
	chromaLocation := ""
	var video *FFProbeBinaryStream // nil when the probe fails
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video = stats.VideoTrackSkippingCovers(); video != nil {
			nvdec = keepsOnGPU(ctx, HWDecoderConfig{NVDec: true}, config.Input, video, config.Debug, config.RuntimeError)
			pixFmt = video.PixFmt
			chromaLocation = EncodeChromaLocation(video)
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
	if config.ContentLight != nil { // the light level declared: see ContentLightOption
		args = append(args, "-content_light", ContentLightOption(*config.ContentLight))
	}
	args = append(args, "-i", config.Input)
	if nvdec {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",scale_cuda=format=p010le") // convert to 10bits if necessary while staying on CUDA device between nvdec and nvenc
	} else if !scaleCUDATakes(pixFmt) {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",format=p010le,hwupload") // converted on the CPU, what is uploaded being what nvenc takes (see scaleCUDATakes)
	} else {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",hwupload,scale_cuda=format=p010le") // perform the 10bits conversion in CUDA for performance (as we are going to use nvenc)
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
	// The lookahead: -rc-lookahead 32, for every input.
	//
	// With it ffmpeg reports "Lookahead enabled: depth 32, scenecut enabled, B-adapt enabled" at
	// -loglevel verbose, nothing without it, and where it changes the encode the driver turns B
	// frames into P frames. ffmpeg's wrapper codes B frames above the QP given and I frames below it
	// (libavcodec's b_qfactor 1.25, b_qoffset 1.25 and i_qfactor -0.8, which nvenc.c applies under
	// constqp, read in 9.0.2: at -qp 16, I at 13, P at 16, B at 18 and 21), so the encode with the
	// lookahead holds more frames at the QP given. At the same QP it came out the same size or larger
	// (on 214 segments of 215, the other 0.1% smaller) and scored higher (on 161 pairs of the search's
	// passes of 202 on the live action below, 40 equal), and the gate accepted a higher or equal QP
	// for it (on all 403 segments compared). Which of the two is smaller at the gates differed between
	// the two sets measured. At the default profile, without the lookahead the outputs came out 0.3%
	// to 3.0% smaller on five SDR excerpts of three animated sources, scored with the v1 models
	// (av1_nvenc: 0.3% and 0.4% on two of them), and 1.7% to 11.8% larger on four 60 s PQ excerpts of
	// two UHD HDR10 remuxes of live-action films, scored with an HDR model, every segment passing the
	// gates either way (BENCHMARKS.md, NVENC lookahead). The two sets differ in content, in dynamic
	// range and in model: which of the three drives the difference is not isolated, and no
	// live-action SDR source nor animated PQ one was measured. One rule for all: the lookahead cost at
	// most 3.0% on the animation measured, its absence up to 11.8% on the live action.
	//
	// Rejected: -b_qfactor 1 -b_qoffset 0, which would code B frames at the QP given and might keep
	// the live action's gain without the lookahead (not measured). sptenc finds the QP a user would
	// pick for the encoder with its own settings, as with every encoder; it does not retune how the
	// encoder spreads that QP over its frame types.
	//
	// With a lookahead, hevc_nvenc writes a mastering display and a content light level of zeros on
	// every keyframe the driver encodes once the end of the stream is signalled, a defect of ffmpeg's
	// wrapper: sptenc writes the right ones, below (see planHDRStatic). DO NOT give an HDR input a
	// lookahead without it. Rejected: PQ inputs without a lookahead, whose keyframes were all right, at the size above.
	//
	// Lossless (-tune lossless, not used by the search) follows the same rule. It needs no
	// lookahead: without one a 4 s testsrc2 clip encoded with B and P frames, decoded bit-exact, and
	// came out 0.7% smaller than with it.
	args = append(args, "-rc-lookahead", strconv.Itoa(nvEncLookahead))
	//// the chroma location of the pictures, in the bitstream: DO NOT REMOVE
	// hevc_nvenc writes none (chroma_loc_info_present_flag 0), whatever its frames declare and with
	// -chroma_sample_location too: its encodes decode as left, HEVC's default, and their Matroska
	// track declares the frames' location. On a source sited topleft, the VMAF passes of ffmpeg's
	// master build then converted the chroma of one input before libvmaf (see
	// vmafSameChromaLocation) and a player shows the output half a chroma sample off. The filter
	// writes the location of the input into the parameter sets, the pictures the same (see
	// EncodeChromaLocation): in Matroska the SPS of the track's hvcC alone, hevc_nvenc writing no
	// parameter set in-band there (see the parameter sets of HEVCVideoToolboxEncodeQP), so the
	// packets are the same too.
	if bsf := hevcChromaLocationBSF(chromaLocation); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	// The mastering display and the light level the encode is to hold, read and checked before it is made
	static, err := planHDRStatic(ctx, hdrStaticEncode{Input: config.Input, Video: video, ContentLight: config.ContentLight,
		Output: config.Output, Codec: CodecVideoHEVC, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return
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
	if !config.OwnPriority {
		if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	//// the mastering display and the light level, in every keyframe: DO NOT REMOVE (see planHDRStatic)
	return static.write(ctx)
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
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), for its container (see
	// ContentLightOption), and what sptenc writes in its stream.
	ContentLight *LightLevel
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_vaapi and will return an error
	Output       string // .mkv (Matroska) file: the only one taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
	// FromZero numbers the frames from 0 (frameIndexTimestampsFromZero), not from the tick the
	// first one rounds to (frameIndexTimestamps): the encode starts at 0 wherever its input's video
	// starts. sptenc's pipeline sets it.
	FromZero bool
	// OwnPriority leaves ffmpeg at the priority of this process, for the encodes of a probe (see EncodeTrial).
	OwnPriority bool
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// uploadedToVAAPI reports whether the VA-API functions upload the pictures of an input decoded in software, of
// ffprobe's pixel format pixFmt (empty when it is not known), as they are, for scale_vaapi to bring them to 10
// bits on the GPU: 4:2:0 in 8 and 10 bits, which come out the same to the sample. The others are converted to
// p010le on the CPU, then uploaded.
//
// hwupload takes what the driver has a surface for, and ffmpeg converts the rest by itself to the one it finds
// the closest: 8-bit RGB for pictures with an alpha channel, 10-bit RGB for gray ones of 10 bits, on an Intel GPU.
// Nothing fails: scale_vaapi brings them back to YUV, and the encode declares the matrix of RGB, which shows them in
// wrong colors. Which formats have a surface depends on the driver, so that only those every one encoding in 10 bits
// takes are named. Full range pictures in 8 bits (yuvj420p) go through the CPU too: a surface has no such format, and
// ffmpeg, which brings them to yuv420p itself before their upload, gives the same samples.
func uploadedToVAAPI(pixFmt string) bool {
	switch pixFmt {
	case "yuv420p", "nv12", "yuv420p10le", "p010le":
		return true
	}
	return false
}

// HEVCVAAPIEncodeQP encodes a video file to HEVC/H.265 using the VA-API hardware encoder via FFmpeg.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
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
	if err = validContentLight(config.ContentLight); err != nil {
		return
	}
	// Auto-detect VA-API decode compatibility from input codec
	// The same probe gives the chroma location of the input (see the bitstream filter below)
	vaapidec := false
	pixFmt := ""
	chromaLocation := ""
	var video *FFProbeBinaryStream // nil when the probe fails
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video = stats.VideoTrackSkippingCovers(); video != nil {
			vaapidec = keepsOnGPU(ctx, HWDecoderConfig{VAAPIDec: true}, config.Input, video, config.Debug, config.RuntimeError)
			pixFmt = video.PixFmt
			chromaLocation = EncodeChromaLocation(video)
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
	if config.ContentLight != nil { // the light level declared: see ContentLightOption
		args = append(args, "-content_light", ContentLightOption(*config.ContentLight))
	}
	args = append(args, "-i", config.Input)
	if vaapidec {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",scale_vaapi=format=p010le") // convert to 10bits if necessary while staying on the GPU between decode and encode
	} else if !uploadedToVAAPI(pixFmt) {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",format=p010le,hwupload") // converted on the CPU, what is uploaded being what the encoder takes (see uploadedToVAAPI)
	} else {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",hwupload,scale_vaapi=format=p010le") // perform the 10bits conversion on GPU for performance (as we are going to use vaapi encode)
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
	//// the chroma location of the pictures, in the bitstream, whatever the encoder writes (see
	//// EncodeChromaLocation): hevc_vaapi writes none with ffmpeg 9.0.2, and its master of 2026-12 writes it
	if bsf := hevcChromaLocationBSF(chromaLocation); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	// The mastering display and the light level the encode is to hold, read and checked before it is made
	static, err := planHDRStatic(ctx, hdrStaticEncode{Input: config.Input, Video: video, ContentLight: config.ContentLight,
		Output: config.Output, Codec: CodecVideoHEVC, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return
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
	if !config.OwnPriority {
		if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	//// the mastering display and the light level, in every keyframe: DO NOT REMOVE (see planHDRStatic)
	return static.write(ctx)
}

/*
 * HEVC D3D12VA
 * Windows only, Direct3D 12 hardware acceleration.
 * ffmpeg -h encoder=hevc_d3d12va
 * Windows only, vendor-agnostic (Intel/AMD/NVIDIA).
 * Needs ffmpeg 9.1: before it, the encoder gives no parameter sets to the container, and
 * ffmpeg writes no Matroska file of it ("Could not write header", 9.0.1 and 8.0.1).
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

	// hevcD3D12VABFrameCount is the most B-frames in a row HEVCD3D12VAEncodeQP asks for: ffmpeg's default
	// for this encoder.
	hevcD3D12VABFrameCount = 2

	// D3D12VADefaultDevice is the default Direct3D 12 adapter index (first GPU).
	D3D12VADefaultDevice = 0
)

// HEVCD3D12VAEncodeQPConfig holds the configuration for HEVC encoding using D3D12VA.
type HEVCD3D12VAEncodeQPConfig struct {
	// Input
	Input  string
	Device int // Direct3D 12 adapter index, see D3D12VADefaultDevice
	// NoBFrames encodes without B-frames, for a GPU whose driver fails on them, which
	// HEVCD3D12VABFramesProbe tells. The same QP gives other pictures and another size without them.
	NoBFrames bool
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), for its container (see
	// ContentLightOption), and what sptenc writes in its stream.
	ContentLight *LightLevel
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_d3d12va and will return an error
	Output       string // .mkv (Matroska) file: the only one taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
	// FromZero numbers the frames from 0 (frameIndexTimestampsFromZero), not from the tick the
	// first one rounds to (frameIndexTimestamps): the encode starts at 0 wherever its input's video
	// starts. sptenc's pipeline sets it.
	FromZero bool
	// OwnPriority leaves ffmpeg at the priority of this process, for the encodes of a probe (see EncodeTrial).
	OwnPriority bool
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// HEVCD3D12VAEncodeQP encodes a video file to HEVC/H.265 using the D3D12VA hardware encoder via FFmpeg.
// The encoder only accepts hardware frames ("Supported pixel formats: d3d12"): hwupload gives them,
// whichever decoder the pictures come from. 4:2:2 and 4:4:4 chroma subsampling are not supported.
// Ask HEVCD3D12VABFramesProbe first whether the GPU takes B-frames: on an NVIDIA one, every encode with
// them fails.
// Run on an NVIDIA GPU alone (RTX 5090, ffmpeg 9.1), no Intel nor AMD one.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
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
	if err = validContentLight(config.ContentLight); err != nil {
		return
	}
	// Auto-detect D3D12VA decode compatibility and pixel format from input
	// The same probe gives the chroma location of the input (see the bitstream filter below)
	d3d12dec := false
	pixFmt := ""
	chromaLocation := ""
	var video *FFProbeBinaryStream // nil when the probe fails
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video = stats.VideoTrackSkippingCovers(); video != nil {
			d3d12dec = HWDecoderConfig{D3D12Dec: true}.decoding(ctx, config.Input, video, config.Debug, config.RuntimeError).D3D12Dec
			pixFmt = video.PixFmt
			chromaLocation = EncodeChromaLocation(video)
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for D3D12VA decode auto-detection: %w, falling back to software decode", err))
	}
	// Reject chroma formats that D3D12VA does not support
	if strings.Contains(pixFmt, "422") || strings.Contains(pixFmt, "444") {
		return errors.New("d3d12va does not support 4:2:2 or 4:4:4 chroma subsampling")
	}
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
			"-hwaccel_device", "d12", // reuse the named device
		)
	}
	if config.ContentLight != nil { // the light level declared: see ContentLightOption
		args = append(args, "-content_light", ContentLightOption(*config.ContentLight))
	}
	args = append(args, "-i", config.Input)
	//// filter chain: every picture in memory, in 10 bits, then uploaded
	// Without -hwaccel_output_format, ffmpeg brings what the GPU decodes back to memory before the
	// filters, and gives in memory too the pictures its decoder leaves to the CPU (H.264 in 10 bits, HEVC
	// in 12 bits): one chain takes them all. Kept on the GPU instead, the pictures of a decoder
	// fail the encoder where the stream codes them larger than it shows them ("Encode failed", a
	// 1080p file of hevc_nvenc, ffmpeg 9.1 on an RTX 5090), and scale_d3d12, the filter that would convert the
	// 8-bit ones there, changes their colours (a luma PSNR of 29.6 dB against its input, 58.3 dB for this chain).
	args = append(args, "-vf", encodeTimestamps(config.FromZero)+",format=p010le,hwupload")
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// d3d12va
	args = append(args,
		"-c:v", "hevc_d3d12va",
		"-profile:v", "main10",
	)
	//// B-frames, or none: always written out
	// NVIDIA's drivers fail every encode at the first one ffmpeg sends (see HEVCD3D12VABFramesProbe): DO NOT
	// leave them on without having asked the GPU, nor turn them off for all.
	bFrames := hevcD3D12VABFrameCount
	if config.NoBFrames {
		bFrames = 0
	}
	args = append(args,
		"-bf", strconv.Itoa(bFrames),
	)
	//// quality
	args = append(args,
		"-rc_mode", "CQP", // constant QP: the QP asked is the QP applied, deterministic for the per-scene quality loop
		"-qp", strconv.Itoa(config.Quantization),
	)
	//// the chroma location of the pictures, in the bitstream, whatever the encoder writes (see
	//// EncodeChromaLocation): what hevc_d3d12va writes was not read
	if bsf := hevcChromaLocationBSF(chromaLocation); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	// The mastering display and the light level the encode is to hold, read and checked before it is made
	static, err := planHDRStatic(ctx, hdrStaticEncode{Input: config.Input, Video: video, ContentLight: config.ContentLight,
		Output: config.Output, Codec: CodecVideoHEVC, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return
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
	if !config.OwnPriority {
		if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	//// the mastering display and the light level, in every keyframe: DO NOT REMOVE (see planHDRStatic)
	return static.write(ctx)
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
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), for its container (see
	// ContentLightOption), and what sptenc writes in its stream.
	ContentLight *LightLevel
	// Output
	Quantization int    // HEVCLossless is not supported by hevc_videotoolbox and will return an error
	Output       string // .mkv (Matroska) file: the only one taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
	// FromZero numbers the frames from 0 (frameIndexTimestampsFromZero), not from the tick the
	// first one rounds to (frameIndexTimestamps): the encode starts at 0 wherever its input's video
	// starts. sptenc's pipeline sets it.
	FromZero bool
	// OwnPriority leaves ffmpeg at the priority of this process, for the encodes of a probe (see EncodeTrial).
	OwnPriority bool
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // stderr error output, stats output will be send in FFMPEGStatsReport
	FFMPEGStatsReport func(stats ProgressStats)
}

// hevcVideoToolboxTakes reports whether HEVCVideoToolboxEncodeQP gives the frames of its input, of
// ffprobe's pixel format pixFmt (empty when it is not known), to the encoder as they are: the 10-bit YUV
// ones. Any other is converted to p010le first: 8 and 12 bits, and the 10-bit ones the encoder does not
// take, gray and with an alpha channel. ffmpeg, left to choose the format it converts those to, chose an
// 8-bit one, which the main10 profile refuses ("Invalid main10 profile with 8 bit input", ffmpeg 9.1).
//
// The formats named are those that pass, not those that do not: one that is not known here is converted,
// where it could fail. Among the 10-bit formats ffmpeg converts well by itself, that changes y210le alone:
// its 4:2:2 chroma is brought to 4:2:0 before the encoder, where ffmpeg gives it p210le.
func hevcVideoToolboxTakes(pixFmt string) bool {
	return pixFmt == "p010le" || pixFmt == "p210le" || strings.HasPrefix(pixFmt, "yuv4") && strings.Contains(pixFmt, "p10")
}

// HEVCVideoToolboxEncodeQP encodes a video file to HEVC/H.265 using the VideoToolbox hardware encoder via FFmpeg.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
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
	if err = validContentLight(config.ContentLight); err != nil {
		return
	}
	// Auto-detect VideoToolbox decode compatibility and pixel format from input
	// The same probe gives the chroma location of the input (see the bitstream filters below)
	vtdec := false
	pixFmt := ""
	chromaLocation := ""
	var video *FFProbeBinaryStream // nil when the probe fails
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.Input}); err == nil {
		if video = stats.VideoTrackSkippingCovers(); video != nil {
			vtdec = HWDecoderConfig{VideoToolboxDec: true}.decoding(ctx, config.Input, video, config.Debug, config.RuntimeError).VideoToolboxDec
			pixFmt = video.PixFmt
			chromaLocation = EncodeChromaLocation(video)
		}
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe input for VideoToolbox decode auto-detection: %w, falling back to software decode", err))
	}
	// The colours of the frames the encoder is given (see the bitstream filters below). Without them
	// the encode would fail to declare some without a word: an input whose first frame can not be read
	// is an error
	firstFrame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: config.Input, Debug: config.Debug, Reading: "colours"})
	if err != nil {
		return fmt.Errorf("failed to read the colours of the first frame of the input: %w", err)
	}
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
	if config.ContentLight != nil { // the light level declared: see ContentLightOption
		args = append(args, "-content_light", ContentLightOption(*config.ContentLight))
	}
	args = append(args, "-i", config.Input)
	//// filter chain: convert to 10-bit when necessary (scale_vt does not support bit-depth conversion)
	if !hevcVideoToolboxTakes(pixFmt) {
		// Converted on the CPU, whichever decoder gave the frames. Without
		// -hwaccel_output_format, ffmpeg brings what VideoToolbox decodes back to memory before the
		// filters, and the encoder takes frames in memory: a hwdownload has no hardware frame to
		// download and a hwupload no device to upload to (an error each, ffmpeg 9.1).
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+",format=p010le")
	} else {
		// the frames pass straight through, given their timestamps alone
		args = append(args, "-vf", encodeTimestamps(config.FromZero))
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
	// keeps its PPS constant whatever the QP, and so does hevc_nvenc, which is why they do not
	// need it: its encodes in Matroska at QP 20 and QP 40 held the very same extradata
	// (init_qp_minus26 0), and no parameter set in-band (120 frames, 3 keyframes, one SPS in all,
	// the extradata's; written as a raw HEVC stream, it repeats them before every keyframe).
	//
	// The filter declaring the chroma location and the colours of the pictures goes first, into the
	// parameter sets of the extradata that dump_extra then copies: one -bsf:v per stream, the last one
	// given replacing the others, so they are one chain. The chroma location is declared as every
	// encoder function does (see EncodeChromaLocation): hevc_videotoolbox writes none by itself.
	//
	// The colours are declared here, and by no other encoder function, because this encoder is the one
	// measured to lose them. ffmpeg hands it those of its frames, and VideoToolbox refuses some: the
	// bitstream then declares "unspecified" (the bt470m, smpte240m, film and smpte428 primaries, the
	// bt470m, bt470bg, iec61966-2-4 and bt1361e transfers, the fcc matrix) or another name of the same
	// curve or coefficients (bt709 for the smpte170m and bt2020 transfers, smpte170m for the bt470bg
	// matrix), while the Matroska track declares the right ones and nothing is said: ffmpeg only
	// warns, which -loglevel error does not print. A decoder reads the bitstream, and an fcc matrix
	// taken for another shows other colours (BENCHMARKS.md, The colours VideoToolbox writes).
	// libx265, libsvtav1 and libaom-av1 keep them, and what the encoders not measured write is left as
	// it is: the end of encode compares it with what the output must declare (verifyColorMetadata, in
	// cmd/sptenc).
	//
	// They are the colours of the first decoded frame, not those of the input's container: the frames
	// are what the encoder is given, the bitstream's values winning over the container's when the two
	// disagree, and declaring the container's would show the pictures in colours that are not theirs.
	bsfs := "dump_extra"
	metadata := hevcChromaLocationBSF(chromaLocation)
	if colors := hevcColorOptions(firstFrame); colors != "" {
		if metadata == "" {
			metadata = "hevc_metadata=" + colors
		} else {
			metadata += ":" + colors
		}
	}
	if metadata != "" {
		bsfs = metadata + "," + bsfs
	}
	args = append(args,
		"-bsf:v", bsfs,
	)
	//// end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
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
	// The mastering display and the light level the encode is to hold, read and checked before it is made
	static, err := planHDRStatic(ctx, hdrStaticEncode{Input: config.Input, Video: video, ContentLight: config.ContentLight,
		Output: config.Output, Codec: CodecVideoHEVC, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return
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
	if !config.OwnPriority {
		if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	//// the mastering display and the light level, in every keyframe: DO NOT REMOVE (see planHDRStatic)
	return static.write(ctx)
}
