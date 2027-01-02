package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

const (
	// AV1Lossless is the QP value requesting lossless mode, mirroring HEVCLossless for caller-API
	// uniformity. No AV1 encoder in this package has verified bit-exact lossless (libaom -crf 0
	// only produces lossless keyframes): all functions reject it with an explicit error.
	AV1Lossless = -1
)

/*
 * Libaom (AV1)
 * ffmpeg -h encoder=libaom-av1
 * https://ffmpeg.org/ffmpeg-codecs.html#libaom_002dav1
 */

const (
	// AV1EncoderLibaom is the FFmpeg encoder name for libaom-av1 (AV1 software encoding).
	AV1EncoderLibaom Encoder = "libaom-av1"

	// AV1LibaomQPMin is the minimum quality value for libaom-av1, applied via -crf.
	AV1LibaomQPMin = 0
	// AV1LibaomQPMax is the maximum quality value for libaom-av1, applied via -crf.
	AV1LibaomQPMax = 63

	// AV1LibaomCPUUsedMin is the slowest requestable speed setting (best compression).
	// The encoder accepts 0, but 0 is reserved as the "unset" zero value (auto-defaulted
	// to AV1LibaomCPUUsedDefault), so 1 is the lowest actually requestable.
	AV1LibaomCPUUsedMin = 1
	// AV1LibaomCPUUsedMax is the fastest and least efficient speed setting.
	AV1LibaomCPUUsedMax = 8
	// AV1LibaomCPUUsedDefault corresponds to the libx265 "slow" preset, recommended for final encoding.
	AV1LibaomCPUUsedDefault = 2
)

// AV1LibaomEncodeQPConfig holds the configuration for AV1 encoding using libaom.
type AV1LibaomEncodeQPConfig struct {
	// Input
	Input string
	// Output
	CPUUsed      int    // libaom speed/quality tradeoff: 1 (slowest/best) to 8 (fastest/worst). Not thread count.
	Quantization int    // AV1Lossless is rejected: no verified bit-exact AV1 lossless encoder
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

// AV1LibaomEncodeQP encodes a video file to AV1 using the libaom encoder via FFmpeg.
// This is a CPU-based software encoder, too slow for the iterative search of sptenc: the CLI does
// not offer it, each segment being encoded several times there. Its files were not measured against
// the other AV1 encoders.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// An input of an odd width or height loses the last column or row of its chroma (see CheckEncodeSize).
func AV1LibaomEncodeQP(ctx context.Context, config AV1LibaomEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == AV1Lossless {
		return errors.New("libaom-av1 does not support lossless encoding: -crf 0 only produces lossless keyframes, use the HEVC functions for lossless intermediates")
	}
	if config.Quantization < AV1LibaomQPMin || config.Quantization > AV1LibaomQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", AV1LibaomQPMin, AV1LibaomQPMax, config.Quantization)
	}
	if config.CPUUsed == 0 { // zero value: apply default
		config.CPUUsed = AV1LibaomCPUUsedDefault
	}
	if config.CPUUsed < AV1LibaomCPUUsedMin || config.CPUUsed > AV1LibaomCPUUsedMax {
		return fmt.Errorf("cpu-used must be %d-%d, got %d", AV1LibaomCPUUsedMin, AV1LibaomCPUUsedMax, config.CPUUsed)
	}
	// Probe input resolution to drive tiling decisions (required by policy: tiling
	// must be keyed on resolution, not core count).
	probeStats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{
		Path:         config.Input,
		Debug:        config.Debug,
		RuntimeError: config.RuntimeError,
	})
	if err != nil {
		return fmt.Errorf("failed to probe input resolution: %w", err)
	}
	videoStream := probeStats.VideoTrackSkippingCovers()
	if videoStream == nil {
		return errors.New("no video stream found in input")
	}
	width := videoStream.Width
	height := videoStream.Height

	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		"-i", config.Input,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
		"-vf", encodeTimestamps(config.FromZero), // every frame once on the frame grid: see encodeTimestamps
		"-c:v", "libaom-av1",
		"-pix_fmt", "yuv420p10le", // force 10-bit output (AV1 main profile covers 8/10bit, unlike HEVC main10)
		"-cpu-used", strconv.Itoa(config.CPUUsed),
		"-threads", strconv.Itoa(NbThreadsToUse),
		"-row-mt", "1",
	}
	// Auto-tile based on probed resolution. Tiers:
	//   4K-class (>=3840x2160) -> 2x2 tiles
	//   1080p-class (>=1920x1080) -> 2x1 tiles
	//   below -> libaom default (1x1)
	// Axis convention: both width AND height must meet the tier threshold.
	// Guard: libaom EINVAL if frame < 128 px on an axis with tiles enabled.
	if width >= 128 && height >= 128 {
		switch {
		case width >= Width4K && height >= Height4K:
			args = append(args, "-tile-columns", "1", "-tile-rows", "1") // 2x2 tiles
		case width >= WidthFHD && height >= HeightFHD:
			args = append(args, "-tile-columns", "1", "-tile-rows", "0") // 2x1 tiles
		}
	}
	// Larger lookahead improves rate-distortion decisions for archival VOD.
	args = append(args, "-lag-in-frames", "32")
	// // quality
	// libaom has no -qp: -crf N -b:v 0 triggers aom's Q mode (--end-usage=q --cq-level=N),
	// a fixed-qindex mode with no bitrate target, deterministic for the per-scene quality loop.
	args = append(args,
		"-crf", strconv.Itoa(config.Quantization),
		"-b:v", "0",
	)
	// // the chroma location of the pictures, in the bitstream, whatever the encoder writes (see
	// EncodeChromaLocation): what libaom-av1 writes was not read
	if bsf := av1ChromaLocationBSF(EncodeChromaLocation(videoStream)); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	// // end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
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
 * AV1 SVT-AV1
 * CPU encoder, recommended for production.
 * ffmpeg -h encoder=libsvtav1
 * Much faster than libaom at comparable compression: the iteration/production
 * counterpart to libaom's final-encode role.
 */

const (
	// AV1EncoderSVTAV1 is the FFmpeg encoder name for libsvtav1 (AV1 software encoding).
	AV1EncoderSVTAV1 Encoder = "libsvtav1"

	// AV1SVTAV1QPMin is the minimum QP value usable with libsvtav1.
	// 0 is the wrapper's "unset" sentinel: qp is only forwarded when > 0 (libsvtav1.c),
	// so 1 is the lowest actually requestable.
	AV1SVTAV1QPMin = 1
	// AV1SVTAV1QPMax is the maximum QP value for libsvtav1.
	AV1SVTAV1QPMax = 63

	// AV1SVTAV1PresetMin is the slowest requestable preset (best compression).
	// 0 is reserved as the "unset" zero value (auto-defaulted to AV1SVTAV1PresetDefault).
	AV1SVTAV1PresetMin = 1
	// AV1SVTAV1PresetMax is the fastest preset.
	AV1SVTAV1PresetMax = 13
	// AV1SVTAV1PresetDefault is the preset sptenc encodes with: a compromise between compression
	// and the time of a search that encodes every segment several times, as libx265's "slow" is.
	AV1SVTAV1PresetDefault = 3
)

// AV1SVTAV1EncodeQPConfig holds the configuration for AV1 encoding using SVT-AV1.
type AV1SVTAV1EncodeQPConfig struct {
	// Input
	Input string
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), which the decoder gives
	// every frame and the encoder writes in its stream and its container (see ContentLightOption).
	ContentLight *LightLevel
	// NoMastering leaves the mastering display of the input out of the encode, its stream and its
	// container (see noMasteringFilter): for one declared in part, which AV1 has no way to say.
	NoMastering bool
	// Output
	Preset       int    // 1 (slowest, best compression) to 13 (fastest), if unset it will be set automatically to AV1SVTAV1PresetDefault
	Quantization int    // AV1Lossless is rejected: SVT-AV1 has no lossless mode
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

// AV1SVTAV1EncodeQP encodes a video file to AV1 using the SVT-AV1 encoder via FFmpeg.
// This is a CPU-based software encoder, dramatically faster than libaom at comparable
// compression: recommended for production and per-scene quality loop iteration.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
func AV1SVTAV1EncodeQP(ctx context.Context, config AV1SVTAV1EncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == AV1Lossless {
		return errors.New("libsvtav1 does not support lossless encoding, use the HEVC functions for lossless intermediates")
	}
	if config.Quantization < AV1SVTAV1QPMin || config.Quantization > AV1SVTAV1QPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", AV1SVTAV1QPMin, AV1SVTAV1QPMax, config.Quantization)
	}
	if config.Preset == 0 { // zero value: apply default
		config.Preset = AV1SVTAV1PresetDefault
	}
	if config.Preset < AV1SVTAV1PresetMin || config.Preset > AV1SVTAV1PresetMax {
		return fmt.Errorf("preset must be %d-%d, got %d", AV1SVTAV1PresetMin, AV1SVTAV1PresetMax, config.Preset)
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
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
		"-vf", encodeTimestamps(config.FromZero)+noMasteringFilter(config.NoMastering), // every frame once on the frame grid: see encodeTimestamps
		"-c:v", "libsvtav1",
		"-pix_fmt", "yuv420p10le", // force 10-bit output (wrapper only supports yuv420p/yuv420p10le anyway)
		"-preset", strconv.Itoa(config.Preset),
	)
	// // quality
	// -qp in the FFmpeg wrapper is true CQP: rate_control_mode 0 with aq_mode explicitly
	// disabled (libsvtav1.c). The QP asked is the QP applied, deterministic for the
	// per-scene quality loop. (-crf would keep SVT-AV1's default aq-mode 2, "deltaq pred
	// efficiency"; the variance based AQ is mode 1.)
	args = append(args,
		"-qp", strconv.Itoa(config.Quantization),
	)
	// // the chroma location of the pictures, in the bitstream
	// libsvtav1 writes the one of its frames (unknown for those AV1 can not declare), which the
	// filter writes again: the same packets (see EncodeChromaLocation). Frames that lost it on their
	// way to the encoder are declared there all the same.
	if bsf := av1ChromaLocationBSF(probeChromaLocation(ctx, config.Input, config.RuntimeError)); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	// // end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	// The SVT-AV1 library writes its own logs straight to stderr, ignoring ffmpeg's -loglevel:
	// its information banner (about 20 lines) would be reported as errors for every single
	// encode. Unlike libx265 (log-level within -x265-params) there is no encoder parameter for
	// this, only an environment variable read by the library itself.
	// SVT_LOG levels: 0 fatal, 1 error, 2 warning, 3 info (default), 4 debug.
	cmd.Env = append(os.Environ(), "SVT_LOG=1")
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
	// the sequence header of the stream, in the track
	return correctAV1TrackHeader(config.Output, config.RuntimeError)
}

/*
 * AV1 NVEnc
 * ffmpeg -h encoder=av1_nvenc
 * Requires an Ada Lovelace (RTX 40 series) or newer GPU: AV1 has no NVENC before that.
 * Presets, AQ and lookahead constants and device handling are shared with HEVC NVENC (see encoders.go).
 */

const (
	// AV1EncoderNVEnc is the FFmpeg encoder name for NVIDIA NVENC AV1 hardware encoding.
	AV1EncoderNVEnc Encoder = "av1_nvenc"

	// AV1NVEncQPMin is the minimum Quantization Parameter (QP) value usable with av1_nvenc.
	// ffmpeg passes 0 on (nvenc's "unset" sentinel is -1, unlike VAAPI/D3D12VA's 0), but the
	// driver refuses it: with sptenc's arguments, -qp 0 fails to open the encoder ("InitializeEncoder
	// failed: invalid param (8): Lossless Coding mode not supported", exit status 234), where -qp 1
	// encodes, to another picture and size than -qp 2 (RTX 5090, driver 621.47, ffmpeg 9.0.2 and
	// master N-130592). A search reaching the lowest QP of the range (a best effort, a CAMBI walk
	// down to it) failed the run there, so 1 is the lowest QP of the range.
	AV1NVEncQPMin = 1
	// AV1NVEncQPMax is the maximum Quantization Parameter (QP) value for av1_nvenc (AV1 qindex range).
	AV1NVEncQPMax = 255
)

// noMasteringFilter gives what follows the first filter of a chain for the encoder to be given no mastering
// display: ffmpeg's sidedata filter takes it off every frame, and the container then declares none either (read back with
// libsvtav1 and av1_nvenc, ffmpeg 9.0.2 and its master build of 2026-12). Empty where it is kept.
func noMasteringFilter(without bool) string {
	if !without {
		return ""
	}
	return ",sidedata=mode=delete:type=MASTERING_DISPLAY_METADATA"
}

// AV1NVEncEncodeQPConfig holds the configuration for AV1 encoding using NVIDIA NVENC.
type AV1NVEncEncodeQPConfig struct {
	// Input
	Input  string
	Device int // NVIDIA GPU index, see CUDADefaultDevice
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), for its container (see
	// ContentLightOption), and what sptenc writes in its stream.
	ContentLight *LightLevel
	// NoMastering leaves the mastering display of the input out of the encode, as
	// AV1SVTAV1EncodeQPConfig's.
	NoMastering bool
	// Output
	Preset       NVEncEncodingPreset // shared with HEVC NVENC, if unset it will be set automatically to NVEncPresetP4
	Quantization int                 // AV1Lossless is rejected: NVENC AV1 lossless bit-exactness unverified
	Output       string              // .mkv or .webm (Matroska) file: the only ones taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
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

// AV1NVEncEncodeQP encodes a video file to AV1 using the NVIDIA NVENC hardware encoder via FFmpeg.
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// An input of an odd width or height comes out a column or a row larger (see CheckEncodeSize).
//
// An encode of which the driver cuts a packet short is made again without B-frames, and RuntimeError
// told of it. It takes noisy pictures at a low QP: every other encode is made once. The frames of the
// file are not counted: a packet lost without a word of ffmpeg (one cut exactly between two pictures)
// is for the caller to find, with CountFrames.
//
// # WHY WITHOUT B-FRAMES
//
// AV1 puts the pictures a B-frame needs from later on in the packet of that B-frame: up to three
// pictures were seen in one. The driver writes a packet into a buffer of its own, about 25 bits per
// pixel for 10-bit pictures, whatever the packet holds, and cuts there without an error. A picture
// alone fits, the most extreme noise at QP 1 included, by 0.3%, and without B-frames every packet holds
// one: should one be cut all the same, the encode fails. No argument of ffmpeg enlarges the buffer.
// Where the defect is, the versions it was seen with, a command telling whether it is still there and
// what to remove once it is not: ffmpeg/README.md, The packets av1_nvenc cuts short.
//
// # WHY THE LINES OF FFMPEG
//
// ffmpeg finds out as it reads the packet, and may not fail: where the packet goes through a bitstream
// filter first, as that of an input with a known chroma location does, it is left out of the file with
// an error line, and ffmpeg ends with status 0. So the lines decide, whatever the status.
//
// # WHY ONLY THEN
//
// Without B-frames, a file is larger. And not from a QP known in advance: how much a packet holds is
// the content's to say, and the encoder's, which chooses its B-frames.
//
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
func AV1NVEncEncodeQP(ctx context.Context, config AV1NVEncEncodeQPConfig) (err error) {
	// The mastering display and the light level the encode kept is to hold: read and checked before the first one is made
	var static *hdrStatic
	planned := false
	plan := func(video *FFProbeBinaryStream) (err error) {
		if !planned {
			planned = true
			static, err = planHDRStatic(ctx, hdrStaticEncode{Input: config.Input, Video: video, ContentLight: config.ContentLight,
				Output: config.Output, Codec: CodecVideoAV1, NoMastering: config.NoMastering, Debug: config.Debug, RuntimeError: config.RuntimeError})
		}
		return
	}
	// The lines ffmpeg writes from the one telling of a cut packet on are kept until the encode ends:
	// they are no error of the file that replaces it.
	encode := func(noBFrames bool) (held []error, err error) {
		var access sync.Mutex // the output and the errors of ffmpeg are read by a goroutine each
		once := config
		once.RuntimeError = func(err error) {
			access.Lock()
			if len(held) > 0 || av1NVEncPacketCut(err.Error()) {
				held = append(held, err)
				access.Unlock()
				return
			}
			access.Unlock()
			if config.RuntimeError != nil {
				config.RuntimeError(err)
			}
		}
		err = av1NVEncEncodeQP(ctx, once, noBFrames, plan)
		return
	}
	say := func(lines ...error) {
		if config.RuntimeError != nil {
			for _, line := range lines {
				config.RuntimeError(line)
			}
		}
	}
	held, err := encode(false)
	if len(held) == 0 {
		if err == nil {
			err = static.write(ctx) // in every keyframe: DO NOT REMOVE (see planHDRStatic)
		}
		return
	}
	if ctx.Err() != nil {
		say(held...)
		if err == nil { // stopped once ffmpeg had ended, with status 0: the file lacks pictures all the same
			err = ctx.Err()
		}
		return
	}
	if config.Debug != nil {
		for _, line := range held {
			config.Debug(fmt.Sprintf("ffmpeg: %s", line))
		}
	}
	say(fmt.Errorf("the NVIDIA driver cut short a packet of the encode at QP %d, too large for its buffer: encoding again without B-frames",
		config.Quantization))
	held, err = encode(true)
	say(held...)
	if err == nil && len(held) > 0 {
		err = errors.New("a packet is cut short again")
	}
	if err != nil {
		return fmt.Errorf("without B-frames, a packet being cut short with them: %w", err)
	}
	return static.write(ctx) // of this encode too: DO NOT REMOVE (see planHDRStatic)
}

// av1NVEncPacketCut tells whether a line of ffmpeg's errors is that of an AV1 packet shorter than what
// it says it holds. av1_metadata, which reads the packet first, says "Invalid OBU length: 3902404, but
// only 2321831 bytes remaining in fragment.", or, cut in the few bytes before a picture, "Invalid OBU:
// fragment too short" or "Invalid leb128 at obu_size", then "Failed to read temporal unit from packet."
// after any of them. Without it (an input whose chroma location is not known), Matroska's muxer says "Error when reformatting data of a packet from stream 0.", and ffmpeg fails. With
// a version of ffmpeg saying it otherwise no encode is made again, and TestAV1NVEncEncodesNoise fails.
func av1NVEncPacketCut(line string) bool {
	if strings.Contains(line, "av1_metadata") {
		return strings.Contains(line, "Invalid OBU") || strings.Contains(line, "Invalid leb128") ||
			strings.Contains(line, "Failed to read temporal unit from packet")
	}
	return strings.Contains(line, "Error when reformatting data of a packet")
}

// av1NVEncEncodeQP is one encode of AV1NVEncEncodeQP, with the B-frames the encoder chooses or without. plan is given the
// video of the input as ffprobe reads it, nil when it could not, before ffmpeg starts, and its error ends the encode.
func av1NVEncEncodeQP(ctx context.Context, config AV1NVEncEncodeQPConfig, noBFrames bool, plan func(video *FFProbeBinaryStream) error) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == AV1Lossless {
		return errors.New("av1_nvenc does not support lossless encoding: NVENC AV1 lossless bit-exactness is unverified, use the HEVC functions for lossless intermediates")
	}
	if config.Quantization < AV1NVEncQPMin || config.Quantization > AV1NVEncQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", AV1NVEncQPMin, AV1NVEncQPMax, config.Quantization)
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
		"-y",
		"-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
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
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+noMasteringFilter(config.NoMastering)+",scale_cuda=format=p010le") // convert to 10bits if necessary while staying on CUDA device between nvdec and nvenc
	} else if !scaleCUDATakes(pixFmt) {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+noMasteringFilter(config.NoMastering)+",format=p010le,hwupload") // converted on the CPU, what is uploaded being what nvenc takes (see scaleCUDATakes)
	} else {
		args = append(args, "-vf", encodeTimestamps(config.FromZero)+noMasteringFilter(config.NoMastering)+",hwupload,scale_cuda=format=p010le") // perform the 10bits conversion in CUDA for performance (as we are going to use nvenc)
	}
	//// flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	//// nvenc
	args = append(args,
		"-c:v", "av1_nvenc",
		// no -profile: AV1 has a single profile (main) covering 8/10bit
		"-preset", string(preset),
	)
	//// quality
	args = append(args,
		"-tune", "hq",
		"-rc", "constqp",
		"-qp", strconv.Itoa(config.Quantization),
		// Adaptive quantization off, as for HEVC NVENC (see HEVCNVEncEncodeQP): measured on
		// av1_nvenc too, turning it off reached fidelity 93 with 22% less data on the same 20
		// segments.
		"-spatial-aq", strconv.Itoa(nvEncSpatialAQ),
		"-temporal-aq", strconv.Itoa(nvEncTemporalAQ),
	)
	// The lookahead, as for HEVC NVENC (see HEVCNVEncEncodeQP, which gives the reasons and the
	// measurements). Measured on av1_nvenc on two animated excerpts alone: without it their outputs
	// came out 0.3% and 0.4% smaller at the default profile (BENCHMARKS.md, NVENC lookahead).
	args = append(args, "-rc-lookahead", strconv.Itoa(nvEncLookahead))
	// Only for an encode made again (see AV1NVEncEncodeQP, WHY ONLY THEN)
	if noBFrames {
		args = append(args, "-bf", "0")
	}
	// // the chroma location of the pictures, in the bitstream: DO NOT REMOVE
	// av1_nvenc writes chroma_sample_position 0, unknown, whatever its frames declare and with
	// -chroma_sample_location too; its Matroska track declares the frames' location. The filter
	// writes the location of the input into the sequence header, the pictures the same (see
	// EncodeChromaLocation and HEVCNVEncEncodeQP).
	if bsf := av1ChromaLocationBSF(chromaLocation); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	// // end with output
	args = append(args,
		"-fps_mode", "passthrough", // every frame written once, at the timestamp encodeTimestamps gave it
		"-max_interleave_delta", "0",
		config.Output,
	)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Encode with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	// The mastering display and the light level the encode is to hold
	if err = plan(video); err != nil {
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
	return
}

/*
 * AV1 VA-API
 * Linux only, vendor-agnostic (Intel/AMD).
 * ffmpeg -h encoder=av1_vaapi
 * Device handling is shared with HEVC VA-API (see hevc.go).
 * Requires a GPU with an AV1 encoder: Intel DG2 (Arc Alchemist), Meteor Lake and newer, AMD VCN 4.0
 * (RDNA 3) and newer. Intel Tiger Lake to Raptor Lake (Alder Lake-N included), DG1 and AMD VCN 3
 * (RDNA 2) can not encode AV1. Where they decode it, the driver lists VAProfileAV1Profile0 without
 * an encode entrypoint, and ffmpeg fails to open the encoder with "No usable encoding entrypoint
 * found for profile VAProfileAV1Profile0".
 * https://github.com/intel/media-driver#decodingencoding-features
 * https://github.com/GPUOpen-LibrariesAndSDKs/AMF/wiki/GPU%20and%20APU%20HW%20Features%20and%20Support
 */

const (
	// AV1EncoderVAAPI is the FFmpeg encoder name for VA-API AV1 hardware encoding.
	AV1EncoderVAAPI Encoder = "av1_vaapi"

	// AV1VAAPIQPMin is the minimum quality value usable with av1_vaapi.
	// Applied via -global_quality (no -qp exists for av1_vaapi): 0 is silently
	// replaced by the encoder default (25) via the default_quality fallback,
	// so 1 is the lowest value actually requestable.
	AV1VAAPIQPMin = 1
	// AV1VAAPIQPMax is the maximum quality value for av1_vaapi (AV1_MAX_QUANT, clipped by the encoder).
	AV1VAAPIQPMax = 255
)

// AV1VAAPIEncodeQPConfig holds the configuration for AV1 encoding using VA-API.
type AV1VAAPIEncodeQPConfig struct {
	// Input
	Input  string
	Device string // DRM render node, if unset it will be set automatically to VAAPIDefaultDevice
	// ContentLight, when not nil, is the content light level the encode declares, in place of any its
	// input carries: ffmpeg's -content_light input option (9.0 and newer), for its container (see
	// ContentLightOption), and what sptenc writes in its stream.
	ContentLight *LightLevel
	// Output
	Quantization int    // AV1Lossless is rejected: av1_vaapi has no lossless mode
	Output       string // .mkv or .webm (Matroska) file: the only ones taken where there is static HDR metadata to write (see ErrHDRStaticLeftOut)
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

// AV1VAAPIEncodeQP encodes a video file to AV1 using the VA-API hardware encoder via FFmpeg.
// WARNING: currently untested
// A gray input in limited range is encoded as full range pictures, wrongly: give its master (see
// LimitedGrayToMasterFilter, WHO APPLIES IT).
// The mastering display and the light level of an HDR input are written in the file once ffmpeg has made it, which
// limits the output and adds errors: see ErrHDRStaticLeftOut.
func AV1VAAPIEncodeQP(ctx context.Context, config AV1VAAPIEncodeQPConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.Output == "" {
		return errors.New("output file path cannot be empty")
	}
	if config.Quantization == AV1Lossless {
		return errors.New("av1_vaapi does not support lossless encoding, use the HEVC functions for lossless intermediates")
	}
	if config.Quantization < AV1VAAPIQPMin || config.Quantization > AV1VAAPIQPMax {
		return fmt.Errorf("quantization must be %d-%d, got %d", AV1VAAPIQPMin, AV1VAAPIQPMax, config.Quantization)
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
		"-y",
		"-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	// // vaapi decoding ?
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
	// // flux selection
	args = append(args,
		"-map", "0:V:0", // the video alone: see HEVCLibx265EncodeQP
	)
	// // vaapi
	args = append(args,
		"-c:v", "av1_vaapi",
		"-profile:v", "main", // only profile AV1 has; explicit for clarity
	)
	// // quality
	args = append(args,
		"-rc_mode", "CQP",
		// av1_vaapi has no -qp (the 2023 patch adding it was never merged): in CQP mode the
		// qindex comes from rc_quality, fed by -global_quality and clipped to 0-255 by
		// vaapi_encode_av1_configure. Same "QP asked is QP applied" determinism, different knob.
		"-global_quality", strconv.Itoa(config.Quantization),
	)
	// // the chroma location of the pictures, in the bitstream, whatever the encoder writes (see
	// EncodeChromaLocation): what av1_vaapi writes was not read
	if bsf := av1ChromaLocationBSF(chromaLocation); bsf != "" {
		args = append(args, "-bsf:v", bsf)
	}
	// // end with output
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
		Output: config.Output, Codec: CodecVideoAV1, Debug: config.Debug, RuntimeError: config.RuntimeError})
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
 * AV1 D3D12VA
 * Does not exist: FFmpeg's D3D12VA encoders cover HEVC (7.0) and H.264 (8.1) only.
 * Windows AV1 hardware encoding alternatives: av1_qsv (Intel), av1_amf (AMD).
 */
