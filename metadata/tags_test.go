package metadata

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// tagsOf reads the tags out of the ffmpeg metadata flags.
func tagsOf(t *testing.T, flags ffmpeg.FFMEGTags) map[string]string {
	t.Helper()
	tags := make(map[string]string, len(flags)/2)
	for i := 0; i+1 < len(flags); i += 2 {
		if flags[i] != "-metadata:s:v:0" {
			t.Fatalf("unexpected flag %q", flags[i])
		}
		key, value, _ := strings.Cut(flags[i+1], "=")
		tags[key] = value
	}
	return tags
}

// TestGenerateTags holds the tags of an SDR encode of a pre-split directory, for each score gated and
// each state of the CAMBI gate: fidelity or the model's original score, the other one's harmonic mean
// beside it, a model without CAMBI with the gate off (exactly the tags of v0.1.0) and with it on, and
// the counts left out when they are zero.
func TestGenerateTags(t *testing.T) {
	vmafChecker, err := core.NewVMAFChecker(core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue,
		core.VMAFOffValue, core.VMAFOffValue, 93, core.VMAFOffValue)
	if err != nil {
		t.Fatal(err)
	}
	meanGate, _ := core.NewCAMBIChecker(1, core.CAMBIOffValue)
	bothGates, _ := core.NewCAMBIChecker(1, 2.5)
	stats := ffmpeg.VMAFStats{Minimum: 88, Percentile1: 89, Percentile5: 90, Percentile10: 91, Percentile25: 92,
		Median: 94, HarmonicMean: 93.5, Mean: 93.6, Maximum: 99}
	banding := ffmpeg.VMAFBandingSummary{AddedMean: 0.25, AddedMax: 3.5, SourceMean: 6.5, EncodeMean: 6.75}
	// two segments: the first lowered by the CAMBI gate, the second a best effort of it and of VMAF
	results := core.QPSearchResults{QPs: []int{20, 0}, VMAFSearchQPs: []int{22, 0}, GlobalWeightedQP: 10,
		NbBestEfforts: 1, NbCAMBIBestEfforts: 1}
	// the tags of sptenc v0.1.0
	v010 := []string{"sptenc_url", "sptenc_version", "vendor_id", "sptenc_segments_count", "sptenc_encoder",
		"sptenc_encoder_preset", "sptenc_stats_min_qp", "sptenc_stats_max_qp", "sptenc_stats_weighted_qp",
		"sptenc_vmaf_model", "sptenc_vmaf_conf_hmean", "sptenc_best_effort_segments",
		"sptenc_vmaf_result_min", "sptenc_vmaf_result_p1", "sptenc_vmaf_result_p5", "sptenc_vmaf_result_p10",
		"sptenc_vmaf_result_p25", "sptenc_vmaf_result_median", "sptenc_vmaf_result_hmean", "sptenc_vmaf_result_mean",
		"sptenc_vmaf_result_max"}
	cambiResults := map[string]string{
		"sptenc_cambi_result_added_mean":    "0.25",
		"sptenc_cambi_result_added_max":     "3.5",
		"sptenc_cambi_result_source_mean":   "6.5",
		"sptenc_cambi_result_encode_mean":   "6.75",
		"sptenc_cambi_lowered_segments":     "1",
		"sptenc_cambi_best_effort_segments": "1",
	}
	for _, tc := range []struct {
		name    string
		cambi   core.CAMBIChecker
		summary ffmpeg.VMAFSummary
		model   ffmpeg.VMAFModel
		extra   map[string]string // the tags beyond v0.1.0's, with their value
	}{
		{
			name:  "fidelity and the CAMBI gate",
			cambi: meanGate,
			summary: ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: stats,
				OtherScore: ffmpeg.VMAFScoreOriginal, OtherHarmonicMean: 91.25, HasBanding: true, Banding: banding},
			model: ffmpeg.VMAFModelFHD,
			extra: merge(map[string]string{
				"sptenc_vmaf_score":                 "fidelity",
				"sptenc_vmaf_original_result_hmean": "91.25",
				"sptenc_cambi_conf_mean":            "1",
			}, cambiResults),
		},
		{
			name:  "original score and both CAMBI thresholds",
			cambi: bothGates,
			summary: ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreOriginal, Stats: stats,
				OtherScore: ffmpeg.VMAFScoreFidelity, OtherHarmonicMean: 95.5, HasBanding: true, Banding: banding},
			model: ffmpeg.VMAFModelFHD,
			extra: merge(map[string]string{
				"sptenc_vmaf_score":                 "original",
				"sptenc_vmaf_fidelity_result_hmean": "95.5",
				"sptenc_cambi_conf_mean":            "1",
				"sptenc_cambi_conf_max":             "2.5",
			}, cambiResults),
		},
		{
			// a model without CAMBI and the gate off: the tags of v0.1.0, nothing else
			name:    "v0, no gate",
			summary: ffmpeg.VMAFSummary{Stats: stats},
			model:   ffmpeg.VMAFModelV0FHD,
		},
		{
			// the gate turned on by a threshold: the CAMBI tags, still no score named
			name:    "v0 and the CAMBI gate",
			cambi:   meanGate,
			summary: ffmpeg.VMAFSummary{Stats: stats, HasBanding: true, Banding: banding},
			model:   ffmpeg.VMAFModelV0FHD,
			extra:   merge(map[string]string{"sptenc_cambi_conf_mean": "1"}, cambiResults),
		},
	} {
		// no scene cuts: a pre-split directory, see TestGenerateTagsSceneCuts
		tags := tagsOf(t, GenerateTags(vmafChecker, tc.cambi, ffmpeg.HEVCEncoderNVEnc, results, tc.summary, tc.model, 2, nil, nil))
		want := append(slices.Clone(v010), slices.Collect(maps.Keys(tc.extra))...)
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(tags)); !slices.Equal(got, want) {
			t.Errorf("%s: want the tags\n%v\ngot\n%v", tc.name, want, got)
		}
		for key, value := range tc.extra {
			if tags[key] != value {
				t.Errorf("%s: %s: want %q, got %q", tc.name, key, value, tags[key])
			}
		}
		if tags["sptenc_vmaf_result_hmean"] != "93.5" || tags["sptenc_vmaf_model"] != string(tc.model) {
			t.Errorf("%s: unexpected results: %v", tc.name, tags)
		}
	}
	// counts of zero are left out
	results.NbBestEfforts, results.NbCAMBIBestEfforts, results.VMAFSearchQPs = 0, 0, results.QPs
	tags := tagsOf(t, GenerateTags(vmafChecker, meanGate, ffmpeg.HEVCEncoderNVEnc, results,
		ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: stats, HasBanding: true, Banding: banding}, ffmpeg.VMAFModelFHD, 2, nil, nil))
	for _, key := range []string{"sptenc_best_effort_segments", "sptenc_cambi_lowered_segments", "sptenc_cambi_best_effort_segments"} {
		if _, found := tags[key]; found {
			t.Errorf("%s should be left out at zero", key)
		}
	}
}

// TestGenerateTagsSceneCuts checks the scene tags: written with the cuts of a detection (encode on
// a file), none for a pre-split directory, the other tags the same either way. They are the
// detector, TransNetV2, the threshold the scenes were detected with and the SHA-256 of its
// weights; no output records a minimum segment length (sptenc_scene_min_segment_length, written
// while sptenc merged the scenes shorter than one) nor a detector version
// (sptenc_scene_detector_version, written by the time TransNetV2 ran in a helper of its own).
func TestGenerateTagsSceneCuts(t *testing.T) {
	vmafChecker, err := core.NewVMAFChecker(core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue,
		core.VMAFOffValue, core.VMAFOffValue, 93, core.VMAFOffValue)
	if err != nil {
		t.Fatal(err)
	}
	cambi, _ := core.NewCAMBIChecker(1, core.CAMBIOffValue)
	results := core.QPSearchResults{QPs: []int{20, 22}, VMAFSearchQPs: []int{20, 22}, GlobalWeightedQP: 21}
	summary := ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: ffmpeg.VMAFStats{HarmonicMean: 93.5}}
	sceneKeys := []string{"sptenc_scene_detector", "sptenc_scene_threshold", "sptenc_scene_min_segment_length",
		"sptenc_scene_detector_version", "sptenc_scene_detector_model_sha256"}
	const weightsSHA256 = "bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf" // transnetv2.safetensors
	preSplit := tagsOf(t, GenerateTags(vmafChecker, cambi, ffmpeg.HEVCEncoderLibx265, results, summary, ffmpeg.VMAFModelFHD, 2, nil, nil))
	for _, key := range sceneKeys {
		if _, found := preSplit[key]; found {
			t.Errorf("pre-split directory: %s should be left out", key)
		}
	}
	for _, tc := range []struct {
		name     string
		cuts     SceneCuts
		expected map[string]string
	}{
		{
			name: "the default threshold",
			cuts: SceneCuts{Threshold: 0.3},
			expected: map[string]string{"sptenc_scene_detector": "transnetv2", "sptenc_scene_threshold": "0.3",
				"sptenc_scene_detector_model_sha256": weightsSHA256},
		},
		{
			name: "a score of 4 decimals",
			cuts: SceneCuts{Threshold: 0.6123},
			expected: map[string]string{"sptenc_scene_detector": "transnetv2", "sptenc_scene_threshold": "0.6123",
				"sptenc_scene_detector_model_sha256": weightsSHA256},
		},
		{
			name: "the top of the range",
			cuts: SceneCuts{Threshold: 1},
			expected: map[string]string{"sptenc_scene_detector": "transnetv2", "sptenc_scene_threshold": "1",
				"sptenc_scene_detector_model_sha256": weightsSHA256},
		},
	} {
		tags := tagsOf(t, GenerateTags(vmafChecker, cambi, ffmpeg.HEVCEncoderLibx265, results, summary, ffmpeg.VMAFModelFHD, 2, &tc.cuts, nil))
		for key, value := range tc.expected {
			if tags[key] != value {
				t.Errorf("%s: %s: want %q, got %q", tc.name, key, value, tags[key])
			}
		}
		for _, key := range sceneKeys {
			if _, expected := tc.expected[key]; !expected {
				if value, found := tags[key]; found {
					t.Errorf("%s: %s should be left out, got %q", tc.name, key, value)
				}
			}
		}
		// the scene tags on top of the others, nothing else changed
		for _, key := range sceneKeys {
			delete(tags, key)
		}
		if !maps.Equal(tags, preSplit) {
			t.Errorf("%s: the other tags differ from a pre-split directory's:\n%v\n%v", tc.name, tags, preSplit)
		}
	}
}

func merge(a, b map[string]string) map[string]string {
	merged := maps.Clone(a)
	maps.Copy(merged, b)
	return merged
}

// TestGenerateTagsSDRGolden pins every flag an SDR encode writes, in its order: a v1 model gating
// fidelity with the CAMBI gate on a file, and a v0 model without it on a pre-split directory. The
// tags of an HDR encode come on top of these (see TestGenerateTagsHDR), an SDR one writing none.
func TestGenerateTagsSDRGolden(t *testing.T) {
	vmafChecker, err := core.NewVMAFChecker(core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue,
		core.VMAFOffValue, core.VMAFOffValue, 93, core.VMAFOffValue)
	if err != nil {
		t.Fatal(err)
	}
	meanGate, _ := core.NewCAMBIChecker(1, core.CAMBIOffValue)
	stats := ffmpeg.VMAFStats{Minimum: 88, Percentile1: 89, Percentile5: 90, Percentile10: 91, Percentile25: 92,
		Median: 94, HarmonicMean: 93.5, Mean: 93.6, Maximum: 99}
	banding := ffmpeg.VMAFBandingSummary{AddedMean: 0.25, AddedMax: 3.5, SourceMean: 6.5, EncodeMean: 6.75}
	results := core.QPSearchResults{QPs: []int{20, 0}, VMAFSearchQPs: []int{22, 0}, GlobalWeightedQP: 10,
		NbBestEfforts: 1, NbCAMBIBestEfforts: 1}
	module, version := signature()
	head := []string{"sptenc_url=" + module, "sptenc_version=" + version, "vendor_id=", "sptenc_segments_count=2"}
	results9 := []string{"sptenc_vmaf_result_min=88", "sptenc_vmaf_result_p1=89", "sptenc_vmaf_result_p5=90",
		"sptenc_vmaf_result_p10=91", "sptenc_vmaf_result_p25=92", "sptenc_vmaf_result_median=94",
		"sptenc_vmaf_result_hmean=93.5", "sptenc_vmaf_result_mean=93.6", "sptenc_vmaf_result_max=99"}
	for _, tc := range []struct {
		name    string
		cambi   core.CAMBIChecker
		summary ffmpeg.VMAFSummary
		model   ffmpeg.VMAFModel
		cuts    *SceneCuts
		want    []string
	}{
		{
			name:  "v1, fidelity and the CAMBI gate, a file",
			cambi: meanGate,
			summary: ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: stats,
				OtherScore: ffmpeg.VMAFScoreOriginal, OtherHarmonicMean: 91.25, HasBanding: true, Banding: banding},
			model: ffmpeg.VMAFModelFHD,
			cuts:  &SceneCuts{Threshold: 0.3},
			want: slices.Concat(head, []string{
				"sptenc_scene_detector=transnetv2", "sptenc_scene_threshold=0.3",
				"sptenc_scene_detector_model_sha256=bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf",
				"sptenc_encoder=libx265", "sptenc_encoder_preset=slow",
				"sptenc_stats_min_qp=0", "sptenc_stats_max_qp=20", "sptenc_stats_weighted_qp=10",
				"sptenc_vmaf_model=vmaf_v1.0.16_3d0h", "sptenc_vmaf_score=fidelity", "sptenc_vmaf_conf_hmean=93",
				"sptenc_best_effort_segments=1",
			}, results9, []string{
				"sptenc_vmaf_original_result_hmean=91.25",
				"sptenc_cambi_conf_mean=1",
				"sptenc_cambi_result_added_mean=0.25", "sptenc_cambi_result_added_max=3.5",
				"sptenc_cambi_result_source_mean=6.5", "sptenc_cambi_result_encode_mean=6.75",
				"sptenc_cambi_lowered_segments=1", "sptenc_cambi_best_effort_segments=1",
			}),
		},
		{
			name:    "v0, no gate, a pre-split directory",
			summary: ffmpeg.VMAFSummary{Stats: stats},
			model:   ffmpeg.VMAFModelV0FHD,
			want: slices.Concat(head, []string{
				"sptenc_encoder=libx265", "sptenc_encoder_preset=slow",
				"sptenc_stats_min_qp=0", "sptenc_stats_max_qp=20", "sptenc_stats_weighted_qp=10",
				"sptenc_vmaf_model=vmaf_v0.6.1", "sptenc_vmaf_conf_hmean=93", "sptenc_best_effort_segments=1",
			}, results9),
		},
	} {
		flags := GenerateTags(vmafChecker, tc.cambi, ffmpeg.HEVCEncoderLibx265, results, tc.summary, tc.model, 2, tc.cuts, nil)
		var want ffmpeg.FFMEGTags
		for _, tag := range tc.want {
			want = append(want, "-metadata:s:v:0", tag)
		}
		if !slices.Equal(flags, want) {
			t.Errorf("%s: want the flags\n%q\ngot\n%q", tc.name, want, flags)
		}
	}
}

// TestGenerateTagsHDR holds the tags of an HDR encode: the tags an SDR encode with the same results
// writes, the HDR model named in sptenc_vmaf_model, and on top of them, each at its place,
// sptenc_cambi_eotf=pq among the CAMBI tags when the gate is on (none with it off, the banding not
// measured) and sptenc_hdr_dynamic_metadata_dropped after the encoder when the source carried Dolby
// Vision or HDR10+, then sptenc_hdr_dolby_vision and sptenc_hdr_hdr10plus when the output keeps them,
// and sptenc_hdr_content_light_level when the light level was measured on the source.
func TestGenerateTagsHDR(t *testing.T) {
	vmafChecker, err := core.NewVMAFChecker(core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue, core.VMAFOffValue,
		core.VMAFOffValue, core.VMAFOffValue, 93, core.VMAFOffValue)
	if err != nil {
		t.Fatal(err)
	}
	meanGate, _ := core.NewCAMBIChecker(1, core.CAMBIOffValue)
	bothGates, _ := core.NewCAMBIChecker(1, 2.5)
	stats := ffmpeg.VMAFStats{Minimum: 88, Percentile1: 89, Percentile5: 90, Percentile10: 91, Percentile25: 92,
		Median: 94, HarmonicMean: 93.5, Mean: 93.6, Maximum: 99}
	banding := ffmpeg.VMAFBandingSummary{AddedMean: 0.25, AddedMax: 3.5, SourceMean: 0.5, EncodeMean: 0.75}
	withBanding := ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: stats,
		OtherScore: ffmpeg.VMAFScoreOriginal, OtherHarmonicMean: 91.25, HasBanding: true, Banding: banding}
	withoutBanding := ffmpeg.VMAFSummary{Score: ffmpeg.VMAFScoreFidelity, Stats: stats,
		OtherScore: ffmpeg.VMAFScoreOriginal, OtherHarmonicMean: 91.25}
	results := core.QPSearchResults{QPs: []int{20, 18}, VMAFSearchQPs: []int{22, 18}, GlobalWeightedQP: 19}
	cuts := &SceneCuts{Threshold: 0.3}
	const (
		eotf    = "sptenc_cambi_eotf=pq"
		dropped = "sptenc_hdr_dynamic_metadata_dropped="
		kept    = "sptenc_hdr_dolby_vision="
		// a value of sptenc_hdr_dolby_vision as encode writes it
		dolbyVision = "profile 8.1 from source profile 7 MEL, RPUs converted by mode 2, dovi_tool 2.3.5, mkvmerge v82.0"
		plus        = "sptenc_hdr_hdr10plus="
		// a value of sptenc_hdr_hdr10plus as encode writes it
		hdr10Plus = "from the source, hdr10plus_tool 1.7.2, the metadata of 2 packets showing no frame left out"
		light     = "sptenc_hdr_content_light_level="
		// a value of sptenc_hdr_content_light_level as encode writes it
		measured = "measured: maxRGB, PQ, whole picture, bilinear chroma at the declared siting"
	)
	for _, tc := range []struct {
		name    string
		cambi   core.CAMBIChecker
		summary ffmpeg.VMAFSummary
		model   ffmpeg.VMAFModel
		hdr     *HDR
		after   map[string][]string // the tags written after the tag holding the key, for each key
	}{
		{
			name: "PQ, the CAMBI gate on", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true},
			after: map[string][]string{"sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, both CAMBI thresholds", cambi: bothGates, summary: withBanding, model: ffmpeg.VMAFModelHDRUHD,
			hdr:   &HDR{BandingPQ: true},
			after: map[string][]string{"sptenc_cambi_conf_max=": {eotf}},
		},
		{
			// both CAMBI thresholds at -1: no banding measured, no CAMBI tag
			name: "PQ, the CAMBI gate off", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr: &HDR{BandingPQ: true},
		},
		{
			name: "PQ, Dolby Vision", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataDolbyVision}},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "Dolby Vision"}, "sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, HDR10+, the CAMBI gate off", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataHDR10Plus}},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "HDR10+"}},
		},
		{
			name: "PQ, Dolby Vision and HDR10+", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataDolbyVision, DynamicMetadataHDR10Plus}},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "Dolby Vision, HDR10+"}, "sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, Dolby Vision kept", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DolbyVision: dolbyVision},
			after: map[string][]string{"sptenc_encoder_preset=": {kept + dolbyVision}, "sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, Dolby Vision kept and HDR10+ dropped", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataHDR10Plus}, DolbyVision: dolbyVision},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "HDR10+", kept + dolbyVision}},
		},
		{
			name: "PQ, HDR10+ kept", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, HDR10Plus: hdr10Plus},
			after: map[string][]string{"sptenc_encoder_preset=": {plus + hdr10Plus}, "sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, HDR10+ kept and Dolby Vision dropped", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataDolbyVision}, HDR10Plus: hdr10Plus},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "Dolby Vision", plus + hdr10Plus}},
		},
		{
			name: "PQ, the light level measured", cambi: meanGate, summary: withBanding, model: ffmpeg.VMAFModelHDRUHD,
			hdr:   &HDR{BandingPQ: true, ContentLightLevel: measured},
			after: map[string][]string{"sptenc_encoder_preset=": {light + measured}, "sptenc_cambi_conf_mean=": {eotf}},
		},
		{
			name: "PQ, every HDR tag", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr: &HDR{BandingPQ: true, DynamicMetadataDropped: []string{DynamicMetadataHDR10Plus}, DolbyVision: dolbyVision,
				ContentLightLevel: measured},
			after: map[string][]string{"sptenc_encoder_preset=": {dropped + "HDR10+", kept + dolbyVision, light + measured}},
		},
		{
			name: "PQ, both kept and the light level measured", summary: withoutBanding, model: ffmpeg.VMAFModelHDRFHD,
			hdr:   &HDR{BandingPQ: true, DolbyVision: dolbyVision, HDR10Plus: hdr10Plus, ContentLightLevel: measured},
			after: map[string][]string{"sptenc_encoder_preset=": {kept + dolbyVision, plus + hdr10Plus, light + measured}},
		},
	} {
		// the tags of the same results without HDR, then the HDR tags inserted where they go
		sdr := GenerateTags(vmafChecker, tc.cambi, ffmpeg.HEVCEncoderLibx265, results, tc.summary, tc.model, 2, cuts, nil)
		var want ffmpeg.FFMEGTags
		for i := 0; i+1 < len(sdr); i += 2 {
			want = append(want, sdr[i], sdr[i+1])
			for key, tags := range tc.after {
				if strings.HasPrefix(sdr[i+1], key) {
					for _, tag := range tags {
						want = append(want, "-metadata:s:v:0", tag)
					}
				}
			}
		}
		added := 0
		for _, tags := range tc.after {
			added += len(tags)
		}
		if len(want) != len(sdr)+2*added {
			t.Fatalf("%s: a tag the HDR tags follow is missing from %q", tc.name, sdr)
		}
		got := GenerateTags(vmafChecker, tc.cambi, ffmpeg.HEVCEncoderLibx265, results, tc.summary, tc.model, 2, cuts, tc.hdr)
		if !slices.Equal(got, want) {
			t.Errorf("%s: want the flags\n%q\ngot\n%q", tc.name, want, got)
		}
		if tags := tagsOf(t, got); tags["sptenc_vmaf_model"] != string(tc.model) {
			t.Errorf("%s: want sptenc_vmaf_model=%s, got %q", tc.name, tc.model, tags["sptenc_vmaf_model"])
		}
	}
}
