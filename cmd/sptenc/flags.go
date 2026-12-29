package main

import (
	"fmt"
	"math"
	"os"
	"runtime"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"

	"github.com/urfave/cli/v3"
)

// Hardware acceleration flag names.
const (
	nvdecFlagName           = "nvdec"
	vaapiDecFlagName        = "vaapi-dec"
	d3d12DecFlagName        = "d3d12va-dec"
	videoToolboxDecFlagName = "videotoolbox-dec"

	nvidiaGPUIndexFlagName    = "nvidia-gpu-index"
	vaapiRendererPathFlagName = "vaapi-renderer-path"
	d3d12vaGPUIndexFlagName   = "d3d12va-gpu-index"

	concurrentSegmentsFlagName = "concurrent-segments"

	hardwareAccelerationCategoryName = "Hardware Acceleration"
)

// hwAccelScope controls which hardware acceleration flags are emitted.
type hwAccelScope int

const (
	hwAccelScopeDecode hwAccelScope = iota // decode-only commands (master, split, vmaf)
	hwAccelScopeEncode                     // encode commands (decode toggles + concurrency)
)

// hardwareAccelFlags returns hardware acceleration flags under a single category. The device
// selectors and the decode toggles are common to every scope: the encoding commands decode
// too, and a CPU encoder does not mean there is no accelerator (see ffmpeg.ResolveHWDecoder).
func hardwareAccelFlags(scope hwAccelScope) (flags []cli.Flag) {
	// the encoding commands decode with the GPU of a hardware encoder by themselves: the decode
	// flags are for a CPU encoder, say so where the user reads them
	var decodeUsageSuffix string
	if scope == hwAccelScopeEncode {
		decodeUsageSuffix = " with a CPU encoder (a hardware encoder decodes on its GPU by itself)"
	}
	flags = []cli.Flag{
		&cli.IntFlag{
			Name:     nvidiaGPUIndexFlagName,
			Usage:    "NVIDIA GPU device index for hardware acceleration",
			Value:    ffmpeg.CUDADefaultDevice,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
		&cli.StringFlag{
			Name:     vaapiRendererPathFlagName,
			Usage:    "DRM render node for VA-API hardware acceleration",
			Value:    ffmpeg.VAAPIDefaultDevice,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
		&cli.IntFlag{
			Name:     d3d12vaGPUIndexFlagName,
			Usage:    "GPU device index for D3D12VA hardware acceleration",
			Value:    ffmpeg.D3D12VADefaultDevice,
			OnlyOnce: true,
			// one Windows does not have is refused by checkD3D12VAGPUIndex
			Validator: validateD3D12VAGPUIndex,
			Category:  hardwareAccelerationCategoryName,
		},
	}
	flags = append(flags,
		&cli.BoolFlag{
			Name:     nvdecFlagName,
			Usage:    "Use NVDEC hardware decoding" + decodeUsageSuffix,
			Value:    false,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
		&cli.BoolFlag{
			Name:     vaapiDecFlagName,
			Usage:    "Use VA-API hardware decoding" + decodeUsageSuffix,
			Value:    false,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
		&cli.BoolFlag{
			Name:     d3d12DecFlagName,
			Usage:    "Use D3D12VA hardware decoding" + decodeUsageSuffix,
			Value:    false,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
		&cli.BoolFlag{
			Name:     videoToolboxDecFlagName,
			Usage:    "Use VideoToolbox hardware decoding" + decodeUsageSuffix,
			Value:    false,
			OnlyOnce: true,
			Category: hardwareAccelerationCategoryName,
		},
	)
	if scope == hwAccelScopeEncode {
		flags = append(flags,
			&cli.IntFlag{
				Name:      concurrentSegmentsFlagName,
				Aliases:   []string{"C"},
				Usage:     "Number of segments to search and encode in parallel",
				Value:     1,
				OnlyOnce:  true,
				Validator: validateConcurrentSegments,
				Category:  hardwareAccelerationCategoryName,
			},
		)
	}
	return
}

// hwDecodeFlags returns the hardware decoder requested with the decode flags, along with the
// devices of the device flags. No decode flag means software decode, more than one is an error.
func hwDecodeFlags(cmd *cli.Command) (dec ffmpeg.HWDecoderConfig, err error) {
	dec = ffmpeg.HWDecoderConfig{
		NVDec:           cmd.Bool(nvdecFlagName),
		NVDevice:        cmd.Int(nvidiaGPUIndexFlagName),
		VAAPIDec:        cmd.Bool(vaapiDecFlagName),
		VAAPIDevice:     cmd.String(vaapiRendererPathFlagName),
		D3D12Dec:        cmd.Bool(d3d12DecFlagName),
		D3D12Device:     cmd.Int(d3d12vaGPUIndexFlagName),
		VideoToolboxDec: cmd.Bool(videoToolboxDecFlagName),
	}
	var nbFlags int
	for _, set := range []bool{dec.NVDec, dec.VAAPIDec, dec.D3D12Dec, dec.VideoToolboxDec} {
		if set {
			nbFlags++
		}
	}
	if nbFlags > 1 {
		err = fmt.Errorf("only one hardware decode flag can be set at a time (--%s, --%s, --%s, --%s)",
			nvdecFlagName, vaapiDecFlagName, d3d12DecFlagName, videoToolboxDecFlagName)
	}
	return
}

// encodeHWDecoder returns the hardware decoder of an encoding run (see ffmpeg.ResolveHWDecoder)
// out of the encoder and the decode flags of the command.
func encodeHWDecoder(cmd *cli.Command, encoder ffmpeg.Encoder) (dec ffmpeg.HWDecoderConfig, err error) {
	requested, err := hwDecodeFlags(cmd)
	if err != nil {
		return
	}
	return ffmpeg.ResolveHWDecoder(encoder, requested)
}

func validateD3D12VAGPUIndex(v int) error {
	if v < 0 {
		return fmt.Errorf("must be 0 (the first GPU) or more")
	}
	return nil
}

func validateConcurrentSegments(v int) error {
	if v < 1 {
		return fmt.Errorf("must be at least 1")
	}
	return nil
}

// thresholdFlagName is the flag of the scene detection threshold (see thresholdFlag).
const thresholdFlagName = "threshold"

// thresholdFlag returns the scene detection threshold flag of the commands detecting scenes: encode
// and split. Its range and its default are pipeline's (see pipeline.SceneThresholdDefault): a value
// out of the range is refused while the flags are parsed, before anything is read. If category is
// non-empty, the flag is grouped under that category in help output.
func thresholdFlag(intro, category string) cli.Flag {
	return &cli.Float64Flag{
		Name:    thresholdFlagName,
		Aliases: []string{"T"},
		Usage: fmt.Sprintf("%s: the score of a cut TransNetV2 finds, a probability from %s to %s; every cut at or above it is a segment boundary, %s keeps every cut it finds",
			intro, pipeline.FormatSceneThreshold(pipeline.SceneThresholdMin), pipeline.FormatSceneThreshold(pipeline.SceneThresholdMax),
			pipeline.FormatSceneThreshold(pipeline.SceneThresholdMin)),
		Value:     pipeline.SceneThresholdDefault,
		OnlyOnce:  true,
		Category:  category,
		Validator: pipeline.ValidateSceneThreshold,
	}
}

// reuseThresholdFlag returns the flag reproducing the scenes of a threshold with encode or split.
func reuseThresholdFlag(threshold float64) string {
	return fmt.Sprintf("--%s %s", thresholdFlagName, pipeline.FormatSceneThreshold(threshold))
}

// rgbMatrixFlagName is the flag forcing the matrix an RGB source is converted to YUV with (see
// sourceYUVMatrix).
const rgbMatrixFlagName = "rgb-matrix"

// rgbMatrixFlag returns the flag forcing the matrix an RGB source is converted to YUV with. The
// commands reading a source include it: master, split, encode, vmaf.
// If category is non-empty, the flag is grouped under that category in help output.
func rgbMatrixFlag(category string) cli.Flag {
	matrices := fmt.Sprintf("%s, %s or %s (BT.601)", ffmpeg.YUVMatrixBT709, ffmpeg.YUVMatrixBT2020NC, ffmpeg.YUVMatrixBT601)
	return &cli.StringFlag{
		Name: rgbMatrixFlagName,
		Usage: fmt.Sprintf("Matrix an RGB source is converted to YUV with: %s. Taken from the primaries the source declares when not set: bt709 ones give %s, bt2020 ones %s (see MANUAL.md, RGB sources)",
			matrices, ffmpeg.YUVMatrixBT709, ffmpeg.YUVMatrixBT2020NC),
		OnlyOnce: true,
		Category: category,
		Validator: func(v string) error {
			if !ffmpeg.YUVMatrix(v).Valid() {
				return fmt.Errorf("must be %s", matrices)
			}
			return nil
		},
	}
}

const (
	statsCacheDirFlagName   = "stats-cache-dir"
	tmpDirFlagName          = "tmp-dir"
	directoriesCategoryName = "Directories"
)

// directoryFlags returns the stats cache and temporary directory flags.
func directoryFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:     statsCacheDirFlagName,
			Aliases:  []string{"s"},
			Usage:    "Directory for QP history cache",
			Value:    getCacheDir(),
			OnlyOnce: true,
			Category: directoriesCategoryName,
		},
		&cli.StringFlag{
			Name:             tmpDirFlagName,
			Aliases:          []string{"t"},
			Usage:            "Directory for temporary working files",
			Value:            os.TempDir(),
			OnlyOnce:         true,
			Validator:        validateTmpDir,
			ValidateDefaults: true,
			Category:         directoriesCategoryName,
		},
	}
}

func validateTmpDir(path string) error {
	// validate tmpDir path for non-ASCII characters (Windows compatibility issue with libvmaf)
	if runtime.GOOS == "windows" && !isASCII(path) {
		return fmt.Errorf("the temporary directory path contains non-ASCII characters which are not compatible with libvmaf on Windows\n"+
			"Please use a path with only ASCII characters (no accents or special characters).\n"+
			"Current path: %s", path)
	}
	return nil
}

const (
	vmafModelFlagName       = "vmaf-model"
	vmafMinFlagName         = "vmaf-min"
	vmafP1FlagName          = "vmaf-p1"
	vmafP5FlagName          = "vmaf-p5"
	vmafP10FlagName         = "vmaf-p10"
	vmafP25FlagName         = "vmaf-p25"
	vmafMedianFlagName      = "vmaf-median"
	vmafHMeanFlagName       = "vmaf-hmean"
	vmafMeanFlagName        = "vmaf-mean"
	vmafProfileCategoryName = "VMAF Profile"
	// The CAMBI gate, on the banding the encoder adds (see core.CAMBIChecker). A mean of 1 is a
	// safety net: no segment of the two real contents of BENCHMARKS.md reached it at the QPs
	// their VMAF search picked (0.80 at most, with hevc_nvenc), and it catches the smooth
	// gradients fidelity passes with bands added. Lower, it would chase CAMBI's own floor:
	// hevc_nvenc adds more than 0.5 to a clean radial gradient at every QP from 0 to 40. The
	// worst frame is for strict limits, off by default.
	cambiMeanFlagName = "cambi-mean"
	cambiMaxFlagName  = "cambi-max"
	cambiMeanDefault  = 1
)

// vmafModelFlag returns the flag forcing the VMAF model. Not set, the model is selected from
// the height of the source and from its transfer (see resolveVMAFModel). The usage names the
// models sptenc selects only, the SDR ones and the HDR ones of a source declaring the PQ transfer:
// any other one libvmaf knows is accepted when forced, not advertised (see ffmpeg.VMAFModel).
func vmafModelFlag(category string) cli.Flag {
	return &cli.StringFlag{
		Name: vmafModelFlagName,
		Usage: fmt.Sprintf("VMAF model to score with. Selected from the source height when not set: %s below 2160 lines, %s from 2160, and for PQ (HDR10) pictures %s below 2160 lines, %s from 2160. Any other model libvmaf knows is accepted (see MANUAL.md, Models, and MANUAL.md, HDR sources)",
			ffmpeg.VMAFModelFHD, ffmpeg.VMAFModelUHD, ffmpeg.VMAFModelHDRFHD, ffmpeg.VMAFModelHDRUHD),
		Value:     "",
		OnlyOnce:  true,
		Category:  category,
		Validator: vmafModelValidator,
	}
}

// vmafOriginalFlagName is the flag gating the model's original score instead of fidelity (see
// setupVMAF).
//
// # WHY THIS NAME
//
// It is there to compare with published VMAF v1 figures, not to encode: the banding the source
// already has counts against every encode (see ffmpeg.VMAFScore). Its name says which score it
// is, the one of the model as libvmaf computes it, and must not make it look like the better
// setting ("official", "full", "complete" would).
const vmafOriginalFlagName = "vmaf-original"

// vmafOriginalFlag returns the flag gating (reporting, for a command that gates nothing) the
// model's original score instead of fidelity.
func vmafOriginalFlag(category string, gate bool) cli.Flag {
	usage := "Report the model's original score, its banding feature (CAMBI) included, instead of fidelity: the banding the reference already has then counts against the distorted video (see MANUAL.md, Fidelity and banding)"
	if gate {
		usage = "Gate the model's original score, its banding feature (CAMBI) included, instead of fidelity, to compare with published VMAF v1 figures: the banding the source already has then counts against every encode (see MANUAL.md, Fidelity and banding)"
	}
	return &cli.BoolFlag{
		Name:     vmafOriginalFlagName,
		Usage:    usage,
		Value:    false,
		OnlyOnce: true,
		Category: category,
	}
}

// vmafModelValidator refuses the names that can not be handed to libvmaf. Whether libvmaf
// knows the model is checked before anything starts (see checkLibVMAF).
func vmafModelValidator(v string) error {
	if v != "" && !ffmpeg.VMAFModel(v).Valid() {
		return fmt.Errorf("invalid VMAF model name %q: letters, digits, '.', '_' and '-' only", v)
	}
	return nil
}

// VMAFFlags returns the VMAF quality metric flags.
func VMAFFlags() []cli.Flag {
	return []cli.Flag{
		vmafModelFlag(vmafProfileCategoryName),
		vmafOriginalFlag(vmafProfileCategoryName, true),
		&cli.Float64Flag{
			Name:      vmafMinFlagName,
			Usage:     "Minimum acceptable VMAF score for the worst frame.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafP1FlagName,
			Usage:     "Minimum acceptable VMAF score for the 1st percentile.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafP5FlagName,
			Usage:     "Minimum acceptable VMAF score for the 5th percentile.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafP10FlagName,
			Usage:     "Minimum acceptable VMAF score for the 10th percentile.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafP25FlagName,
			Usage:     "Minimum acceptable VMAF score for the 25th percentile.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafMedianFlagName,
			Usage:     "Minimum acceptable VMAF score for the median (50th percentile).",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafMeanFlagName,
			Usage:     "Minimum acceptable VMAF score for mean.",
			Value:     core.VMAFOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name:      vmafHMeanFlagName,
			Usage:     "Minimum acceptable VMAF score for harmonic mean.",
			Value:     93,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: vmafValueValidator,
		},
		&cli.Float64Flag{
			Name: cambiMeanFlagName,
			Usage: fmt.Sprintf("Maximum banding the encoder may add to a segment, on average over its frames (CAMBI, 0 = none). %d to disable (see MANUAL.md, Fidelity and banding)",
				core.CAMBIOffValue),
			Value:     cambiMeanDefault,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: cambiValueValidator,
		},
		&cli.Float64Flag{
			Name: cambiMaxFlagName,
			Usage: fmt.Sprintf("Maximum banding the encoder may add to the worst frame of a segment (CAMBI, 0 = none). %d to disable",
				core.CAMBIOffValue),
			Value:     core.CAMBIOffValue,
			OnlyOnce:  true,
			Category:  vmafProfileCategoryName,
			Validator: cambiValueValidator,
		},
	}
}

// vmafValueValidator refuses a VMAF threshold out of the score's range, and NaN, which "nan" in any
// letter case parses to: every comparison with it is false, so the range check lets it through,
// and a gate at NaN passes every segment.
func vmafValueValidator(v float64) error {
	if math.IsNaN(v) {
		return fmt.Errorf("not a number, must be between %d and %d, or %d to disable", core.VMAFMinValue, core.VMAFMaxValue, core.VMAFOffValue)
	}
	if v != core.VMAFOffValue && (v < core.VMAFMinValue || v > core.VMAFMaxValue) {
		return fmt.Errorf("must be between %d and %d, or %d to disable", core.VMAFMinValue, core.VMAFMaxValue, core.VMAFOffValue)
	}
	return nil
}

// cambiValueValidator refuses what core.NewCAMBIChecker refuses, before anything starts.
func cambiValueValidator(v float64) error {
	if _, err := core.NewCAMBIChecker(v, core.CAMBIOffValue); err != nil {
		return fmt.Errorf("must be 0 or more, or %d to disable", core.CAMBIOffValue)
	}
	return nil
}
