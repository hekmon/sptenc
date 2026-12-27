// Package metadata builds the tags sptenc writes into an output: which encoder, model and thresholds
// made it, how its segments were cut, the QPs kept, the VMAF and the banding of the whole file, and
// what became of the HDR of its source.
//
// GenerateTags returns them as the -metadata flags of the ffmpeg command writing the output, all on
// its video stream: they go in ffmpeg.RemuxSwapVideoConfig. It computes nothing, it assembles what
// core and ffmpeg found.
//
// It is a package apart so that every program making files with sptenc's packages, a command line or a
// graphical one, tags them alike. MANUAL.md, Metadata tags, lists the tags.
package metadata

import (
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
	"github.com/hekmon/sptenc/transnetv2"
)

const (
	sptencURLTagKey           = "sptenc_url"
	sptencVersionTagKey       = "sptenc_version"
	sptencEncoderTagKey       = "sptenc_encoder"
	sptencEncoderPresetTagKey = "sptenc_encoder_preset"
	sptencSegmentsCountTagKey = "sptenc_segments_count"
	// Scene cuts
	sptencSceneDetectorTagKey  = "sptenc_scene_detector"
	sptencSceneThresholdTagKey = "sptenc_scene_threshold"
	// the weights of TransNetV2 (see SceneCuts)
	sptencSceneDetectorModelSHA256TagKey = "sptenc_scene_detector_model_sha256"
	// Encoding QP stats
	sptencStatsMinQP      = "sptenc_stats_min_qp"
	sptencStatsMaxQP      = "sptenc_stats_max_qp"
	sptencStatsWeightedQP = "sptenc_stats_weighted_qp"
	// VMAF Infos
	sptencVMAFModelTagKey = "sptenc_vmaf_model"
	sptencVMAFScoreTagKey = "sptenc_vmaf_score"
	// VMAF Conf
	sptencVMAFConfMinAltTagKey = "sptenc_vmaf_conf_min_alt"
	sptencVMAFConfMinTagKey    = "sptenc_vmaf_conf_min"
	sptencVMAFConfP1TagKey     = "sptenc_vmaf_conf_p1"
	sptencVMAFConfP5TagKey     = "sptenc_vmaf_conf_p5"
	sptencVMAFConfP10TagKey    = "sptenc_vmaf_conf_p10"
	sptencVMAFConfP25TagKey    = "sptenc_vmaf_conf_p25"
	sptencVMAFConfMedianTagKey = "sptenc_vmaf_conf_median"
	sptencVMAFConfHMeanTagKey  = "sptenc_vmaf_conf_hmean"
	sptencVMAFConfMeanTagKey   = "sptenc_vmaf_conf_mean"
	// VMAF Results
	sptencVMAFResultMinTagKey    = "sptenc_vmaf_result_min"
	sptencVMAFResultP1TagKey     = "sptenc_vmaf_result_p1"
	sptencVMAFResultP5TagKey     = "sptenc_vmaf_result_p5"
	sptencVMAFResultP10TagKey    = "sptenc_vmaf_result_p10"
	sptencVMAFResultP25TagKey    = "sptenc_vmaf_result_p25"
	sptencVMAFResultMedianTagKey = "sptenc_vmaf_result_median"
	sptencVMAFResultHMeanTagKey  = "sptenc_vmaf_result_hmean"
	sptencVMAFResultMeanTagKey   = "sptenc_vmaf_result_mean"
	sptencVMAFResultMaxTagKey    = "sptenc_vmaf_result_max"
	// the harmonic mean of the score not gated: sptenc_vmaf_original_result_hmean when fidelity was,
	// sptenc_vmaf_fidelity_result_hmean when the original score was
	sptencVMAFOtherResultHMeanTagKeyFormat = "sptenc_vmaf_%s_result_hmean"
	sptencBestEffortTagKey                 = "sptenc_best_effort_segments"
	// CAMBI Conf
	sptencCAMBIConfMeanTagKey = "sptenc_cambi_conf_mean"
	sptencCAMBIConfMaxTagKey  = "sptenc_cambi_conf_max"
	// CAMBI Results
	sptencCAMBIResultAddedMeanTagKey  = "sptenc_cambi_result_added_mean"
	sptencCAMBIResultAddedMaxTagKey   = "sptenc_cambi_result_added_max"
	sptencCAMBIResultSourceMeanTagKey = "sptenc_cambi_result_source_mean"
	sptencCAMBIResultEncodeMeanTagKey = "sptenc_cambi_result_encode_mean"
	sptencCAMBILoweredTagKey          = "sptenc_cambi_lowered_segments"
	sptencCAMBIBestEffortTagKey       = "sptenc_cambi_best_effort_segments"
	// the transfer the banding was read with, for an HDR source (see HDR.BandingPQ)
	sptencCAMBIEOTFTagKey = "sptenc_cambi_eotf"
	// HDR: the dynamic metadata of the source the output does not carry, and the Dolby Vision it
	// carries (see HDR)
	sptencHDRDynamicMetadataDroppedTagKey = "sptenc_hdr_dynamic_metadata_dropped"
	sptencHDRDolbyVisionTagKey            = "sptenc_hdr_dolby_vision"
	sptencHDRHDR10PlusTagKey              = "sptenc_hdr_hdr10plus"
	// how the content light level declared on the output was measured (see HDR.ContentLightLevel)
	sptencHDRContentLightLevelTagKey = "sptenc_hdr_content_light_level"
)

// The dynamic metadata an HDR source can carry and an output of sptenc does not, as
// sptenc_hdr_dynamic_metadata_dropped names them (see HDR.DynamicMetadataDropped).
const (
	DynamicMetadataDolbyVision = "Dolby Vision"
	DynamicMetadataHDR10Plus   = "HDR10+"
)

// HDR tells what an encode of an HDR source (PQ) did with what is HDR in it, nil for an SDR source,
// whose tags stay those an SDR encode always wrote.
//
// BandingPQ tells the banding of the run was read with the PQ transfer (CAMBI's cambi_eotf=pq, see
// ffmpeg.VMAFComputeConfig.BandingPQ): sptenc_cambi_eotf=pq is written with the CAMBI tags, when
// the CAMBI gate is on, and only then. The CAMBI tags hold values on the scale of that transfer,
// which read with the transfer of SDR pictures (BT.1886, CAMBI's default) are not the same numbers
// for the same pictures: CAMBI rated the master of a 2 s excerpt of a 2160p PQ upscale 2.1919 with
// its default transfer and 0.0682 with PQ's (see BENCHMARKS.md, An HDR source through the SDR
// models). A run with the CAMBI gate off measures no banding and writes no CAMBI tag, so nothing
// to say which transfer it was read with.
//
// DynamicMetadataDropped names the dynamic metadata of the source the output does not carry
// (DynamicMetadataDolbyVision, DynamicMetadataHDR10Plus, in that order), the ones encode warned
// about: written as sptenc_hdr_dynamic_metadata_dropped, joined by ", ", nothing when it is empty.
// The output is HDR10, the base layer of the source and its static metadata, and a file holding it
// does not say it lost them otherwise. Neither is named there when the output carries it.
//
// DolbyVision describes the Dolby Vision the output carries, written as sptenc_hdr_dolby_vision,
// nothing when it is empty: the profile written (8.1), the source's, how its RPUs were converted and
// the versions of dovi_tool and mkvmerge, which the RPUs' bytes and the configuration record depend
// on.
//
// HDR10Plus describes the HDR10+ the output carries, written as sptenc_hdr_hdr10plus, nothing when it
// is empty: the source's metadata ("from the source"), the version of hdr10plus_tool, which wrote
// them into the stream, and the number of the source's packets showing no frame whose metadata were
// left out, when there are some.
//
// ContentLightLevel says how the content light level the output declares was measured on the
// source, written as sptenc_hdr_content_light_level, nothing when it is empty: the light level the
// source declared, kept, is no measure of sptenc's. It names the method ("measured: maxRGB, PQ,
// whole picture, bilinear chroma at the declared siting"), the values being in the container and the
// bitstream of the output, where a player reads them: a value is not repeated in a tag that could
// disagree with them.
type HDR struct {
	BandingPQ              bool
	DynamicMetadataDropped []string
	DolbyVision            string
	HDR10Plus              string
	ContentLightLevel      string
}

// SceneCuts tells how the segments of an encode were cut, when sptenc detected its scenes (encode
// on a file): the threshold the scenes were detected with, which reproduces the cuts with encode
// -T, every cut at or above it being a segment boundary.
//
// The detector is recorded with it (sptenc_scene_detector, TransNetV2), the outputs of earlier
// versions of sptenc naming ffmpeg's scdet there, on another scale. TransNetV2 scores with its
// weights: other weights can score the same frames otherwise, and the threshold would not
// reproduce the cuts. So the SHA-256 of the weights embedded in this sptenc
// (transnetv2.WeightsSHA256) is recorded too. The version of sptenc, recorded in every output,
// tells the rest.
type SceneCuts struct {
	Threshold float64
}

// GenerateTags builds the ffmpeg metadata flags documenting an encode. They are all set on the
// video stream: container level metadata (the title in particular) belongs to the user and is
// passed through from the source untouched.
//
// The scene tags are written when sptenc detected the scenes (cuts not nil): a pre-split directory
// gets none, nothing was detected. The VMAF results are the ones of the score the thresholds gated,
// named in sptenc_vmaf_score, and the harmonic mean of the other one, when the model feeds on
// CAMBI: a model without it has a single score, which names neither. The CAMBI tags are written
// when the CAMBI gate is on. A model without CAMBI and the gate off gets the tags of sptenc v0.1.0
// plus the scene tags, and exactly those of v0.1.0 on a pre-split directory (see MANUAL.md,
// Metadata tags).
//
// The scene tags are the detector, the threshold and the SHA-256 of TransNetV2's weights (see
// SceneCuts).
//
// The HDR tags are written for an HDR source (hdr not nil, see HDR): the dynamic metadata the output
// does not carry, and the transfer the banding was read with among the CAMBI tags. The VMAF model,
// an HDR one, is in sptenc_vmaf_model as any model is.
func GenerateTags(vc core.VMAFChecker, cambi core.CAMBIChecker, encoder ffmpeg.Encoder, statsQP core.QPSearchResults,
	vmaf ffmpeg.VMAFSummary, model ffmpeg.VMAFModel, segmentsCount int, cuts *SceneCuts, hdr *HDR) (flags ffmpeg.FFMEGTags) {
	flags = make(ffmpeg.FFMEGTags, 0, 86)
	// Global
	module, version := signature()
	flags = append(flags,
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencURLTagKey, module),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVersionTagKey, version),
		"-metadata:s:v:0", "vendor_id=", // prevent ffmpeg from inserting VENDOR_ID : [0][0][0][0]
	)
	// Encoding
	flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencSegmentsCountTagKey, segmentsCount))
	if cuts != nil {
		flags = append(flags,
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencSceneDetectorTagKey, pipeline.SceneDetectorName),
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencSceneThresholdTagKey, pipeline.FormatSceneThreshold(cuts.Threshold)),
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencSceneDetectorModelSHA256TagKey, transnetv2.WeightsSHA256),
		)
	}
	flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencEncoderTagKey, encoder))
	// Preset: must list every encoder the pipeline runs with a preset (see pipeline.EncoderAdapter),
	// with the very value it uses. VAAPI, D3D12VA and VideoToolbox encoders have no preset.
	switch encoder {
	case ffmpeg.HEVCEncoderLibx265:
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencEncoderPresetTagKey, ffmpeg.Libx265PresetSlow))
	case ffmpeg.HEVCEncoderNVEnc, ffmpeg.AV1EncoderNVEnc:
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencEncoderPresetTagKey, ffmpeg.NVEncPresetP7))
	case ffmpeg.AV1EncoderSVTAV1:
		// SVT-AV1 presets are numbers, from 1 (slowest, best compression) to 13 (fastest)
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencEncoderPresetTagKey, ffmpeg.AV1SVTAV1PresetDefault))
	}
	// HDR
	if hdr != nil && len(hdr.DynamicMetadataDropped) > 0 {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencHDRDynamicMetadataDroppedTagKey,
			strings.Join(hdr.DynamicMetadataDropped, ", ")))
	}
	if hdr != nil && hdr.DolbyVision != "" {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencHDRDolbyVisionTagKey, hdr.DolbyVision))
	}
	if hdr != nil && hdr.HDR10Plus != "" {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencHDRHDR10PlusTagKey, hdr.HDR10Plus))
	}
	if hdr != nil && hdr.ContentLightLevel != "" {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencHDRContentLightLevelTagKey, hdr.ContentLightLevel))
	}
	// QP Stats
	minQP, maxQP := statsQP.GetMinMaxQPs()
	flags = append(flags,
		"-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencStatsMinQP, minQP),
		"-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencStatsMaxQP, maxQP),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencStatsWeightedQP, strconv.FormatFloat(statsQP.GlobalWeightedQP, 'f', -1, 64)),
	)
	// VMAF
	flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFModelTagKey, model))
	if vmaf.Score != "" {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFScoreTagKey, vmaf.Score))
	}
	//// VMAF conf
	thresholdTags := map[string]string{
		"min":    sptencVMAFConfMinTagKey,
		"p1":     sptencVMAFConfP1TagKey,
		"p5":     sptencVMAFConfP5TagKey,
		"p10":    sptencVMAFConfP10TagKey,
		"p25":    sptencVMAFConfP25TagKey,
		"median": sptencVMAFConfMedianTagKey,
		"hmean":  sptencVMAFConfHMeanTagKey,
		"mean":   sptencVMAFConfMeanTagKey,
	}
	for name, value := range vc.Thresholds() {
		if tagKey, ok := thresholdTags[name]; ok {
			flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", tagKey, strconv.FormatFloat(value, 'f', -1, 64)))
		}
	}
	//// Best effort
	if statsQP.NbBestEfforts > 0 {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencBestEffortTagKey, statsQP.NbBestEfforts))
	}
	//// VMAF results
	flags = append(flags,
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultMinTagKey, strconv.FormatFloat(vmaf.Stats.Minimum, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultP1TagKey, strconv.FormatFloat(vmaf.Stats.Percentile1, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultP5TagKey, strconv.FormatFloat(vmaf.Stats.Percentile5, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultP10TagKey, strconv.FormatFloat(vmaf.Stats.Percentile10, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultP25TagKey, strconv.FormatFloat(vmaf.Stats.Percentile25, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultMedianTagKey, strconv.FormatFloat(vmaf.Stats.Median, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultHMeanTagKey, strconv.FormatFloat(vmaf.Stats.HarmonicMean, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultMeanTagKey, strconv.FormatFloat(vmaf.Stats.Mean, 'f', -1, 64)),
		"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencVMAFResultMaxTagKey, strconv.FormatFloat(vmaf.Stats.Maximum, 'f', -1, 64)),
	)
	if vmaf.OtherScore != "" {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", fmt.Sprintf(sptencVMAFOtherResultHMeanTagKeyFormat, vmaf.OtherScore),
			strconv.FormatFloat(vmaf.OtherHarmonicMean, 'f', -1, 64)))
	}
	// CAMBI
	if !cambi.Enabled() {
		return
	}
	//// CAMBI conf
	cambiThresholds := cambi.Thresholds()
	if mean, ok := cambiThresholds["mean"]; ok {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIConfMeanTagKey, strconv.FormatFloat(mean, 'f', -1, 64)))
	}
	if max, ok := cambiThresholds["max"]; ok {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIConfMaxTagKey, strconv.FormatFloat(max, 'f', -1, 64)))
	}
	if hdr != nil && hdr.BandingPQ {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=pq", sptencCAMBIEOTFTagKey))
	}
	//// CAMBI results: the final pass measures the banding with the gate on (see vmaf.HasBanding)
	if vmaf.HasBanding {
		flags = append(flags,
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIResultAddedMeanTagKey, strconv.FormatFloat(vmaf.Banding.AddedMean, 'f', -1, 64)),
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIResultAddedMaxTagKey, strconv.FormatFloat(vmaf.Banding.AddedMax, 'f', -1, 64)),
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIResultSourceMeanTagKey, strconv.FormatFloat(vmaf.Banding.SourceMean, 'f', -1, 64)),
			"-metadata:s:v:0", fmt.Sprintf("%s=%s", sptencCAMBIResultEncodeMeanTagKey, strconv.FormatFloat(vmaf.Banding.EncodeMean, 'f', -1, 64)),
		)
	}
	if lowered := statsQP.NbCAMBILowered(); lowered > 0 {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencCAMBILoweredTagKey, lowered))
	}
	if statsQP.NbCAMBIBestEfforts > 0 {
		flags = append(flags, "-metadata:s:v:0", fmt.Sprintf("%s=%d", sptencCAMBIBestEffortTagKey, statsQP.NbCAMBIBestEfforts))
	}
	return
}

func signature() (module, version string) {
	infos, ok := debug.ReadBuildInfo()
	if !ok {
		return "<unknown>", "<unknown>"
	}
	return infos.Main.Path, infos.Main.Version
}
