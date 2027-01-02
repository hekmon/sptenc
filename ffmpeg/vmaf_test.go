package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestAdaptVMAFPath(t *testing.T) {
	for _, tc := range []struct {
		path, expected string
	}{
		{`/tmp/sptenc-123/seg_000000_qp026.mkv_vmaf.json`, `/tmp/sptenc-123/seg_000000_qp026.mkv_vmaf.json`},
		{`/tmp/with space/a=b/r.json`, `/tmp/with space/a=b/r.json`},
		{`/tmp/it's/r.json`, `/tmp/it\\\'s/r.json`},
		{`/tmp/a,b;c[d]/r.json`, `/tmp/a\,b\;c\[d\]/r.json`},
		{`/tmp/a:b/r.json`, `/tmp/a\\:b/r.json`},
		{`C:\Users\O'Brien\AppData\Local\Temp\r.json`, `C\\:\\\\Users\\\\O\\\'Brien\\\\AppData\\\\Local\\\\Temp\\\\r.json`},
	} {
		if got := adaptVMAFPath(tc.path); got != tc.expected {
			t.Errorf("path %q: expected %q, got %q", tc.path, tc.expected, got)
		}
	}
}

func TestVMAFModel(t *testing.T) {
	// the 8 v1 models libvmaf 3.2.0 builds in: 2 selected, 6 described for a run forcing one
	if n := len(VMAFModels) + len(VMAFForcedModels); n != 8 {
		t.Errorf("expected the 8 v1 models of libvmaf, got %d", n)
	}
	for _, model := range append(append([]VMAFModel{}, VMAFModels...), VMAFForcedModels...) {
		if !model.Valid() {
			t.Errorf("%s should be valid", model)
		}
		if model.Description() == "" {
			t.Errorf("%s has no description", model)
		}
	}
	// the v0 models are described, and told apart
	for _, model := range VMAFV0Models {
		if !model.Valid() || model.Description() == "" || !model.IsV0() {
			t.Errorf("%s should be a valid, described v0 model", model)
		}
	}
	if VMAFModelFHD.IsV0() {
		t.Errorf("%s is not a v0 model", VMAFModelFHD)
	}
	// the 8 HDR models of libvmaf's master, apart from the SDR ones: 2 selected, 6 described for
	// a run forcing one, each told HDR and none of the others
	if n := len(VMAFHDRModels) + len(VMAFHDRForcedModels); n != 8 {
		t.Errorf("expected the 8 HDR models of libvmaf, got %d", n)
	}
	for _, model := range append(append([]VMAFModel{}, VMAFHDRModels...), VMAFHDRForcedModels...) {
		if !model.Valid() || !model.IsHDR() || model.IsV0() {
			t.Errorf("%s should be a valid HDR model, not a v0 one", model)
		}
		if description := model.Description(); !strings.HasPrefix(description, "HDR (PQ), ") {
			t.Errorf("%s should be described as an HDR model, got %q", model, description)
		}
	}
	for _, model := range append(append(append([]VMAFModel{}, VMAFModels...), VMAFForcedModels...), VMAFV0Models...) {
		if model.IsHDR() {
			t.Errorf("%s is not an HDR model", model)
		}
		if strings.Contains(model.Description(), "HDR") {
			t.Errorf("%s is not an HDR model, described %q", model, model.Description())
		}
	}
	// the scale of the HDR model at 3 picture heights of a 2160p display is said, as the SDR one's
	for _, model := range []VMAFModel{VMAFModelHDRUHDFar, VMAFModelHDRUHDFarHFR} {
		if !strings.Contains(model.Description(), "scored up to 110") {
			t.Errorf("%s scores up to 110, described %q", model, model.Description())
		}
	}
	// a model sptenc does not know is not HDR by its name: only libvmaf can tell
	if model := VMAFModel("hdr_vmaf_v1.1.9_3d0h"); model.IsHDR() || model.Description() != "" {
		t.Errorf("%s is unknown to sptenc: neither HDR nor described", model)
	}
	// any name libvmaf may know is valid, a future model included: whether libvmaf knows it
	// is for the probe to tell
	future := VMAFModel("vmaf_v1.0.17_3d0h")
	if !future.Valid() {
		t.Errorf("%q should be valid", future)
	}
	if description := future.Description(); description != "" {
		t.Errorf("%q should not be described, got %q", future, description)
	}
	// what the filter graph would read as options or filters is not a name
	for _, name := range []string{"", "vmaf_v1.0.16_3d0h:log_path=/tmp/x", "a=b", "a,b", "a;b", "a b", "a'b", "a[b]", "../a"} {
		if VMAFModel(name).Valid() {
			t.Errorf("%q should not be a valid model name", name)
		}
	}
}

func TestSelectVMAFModel(t *testing.T) {
	tests := []struct {
		height int
		pq     bool
		want   VMAFModel
	}{
		{480, false, VMAFModelFHD},
		{720, false, VMAFModelFHD},
		{1080, false, VMAFModelFHD},
		{1440, false, VMAFModelFHD},
		{2159, false, VMAFModelFHD},
		{2160, false, VMAFModelUHD},
		{4320, false, VMAFModelUHD},
		{480, true, VMAFModelHDRFHD},
		{720, true, VMAFModelHDRFHD},
		{1080, true, VMAFModelHDRFHD},
		{1440, true, VMAFModelHDRFHD},
		{2159, true, VMAFModelHDRFHD},
		{2160, true, VMAFModelHDRUHD},
		{4320, true, VMAFModelHDRUHD},
	}
	for _, tt := range tests {
		if got := SelectVMAFModel(tt.height, tt.pq); got != tt.want {
			t.Errorf("SelectVMAFModel(%d, %t): want %s, got %s", tt.height, tt.pq, tt.want, got)
		}
		if tt.want.IsHDR() != tt.pq {
			t.Errorf("SelectVMAFModel(%d, %t) gave %s, of the other family", tt.height, tt.pq, tt.want)
		}
		if mismatch := tt.want.ResolutionMismatch(tt.height); mismatch != "" {
			t.Errorf("%s on %dp should not mismatch: %s", tt.want, tt.height, mismatch)
		}
	}
	if mismatch := VMAFModelUHD.ResolutionMismatch(1080); mismatch == "" {
		t.Error("the 4K model on a 1080p source should be a mismatch")
	}
	if mismatch := VMAFModelFHD.ResolutionMismatch(2160); mismatch == "" {
		t.Error("the 1080p model on a 2160p source should be a mismatch")
	}
	// A forced model is compared by the display it predicts only: its viewing distance and
	// frame rate are the user's choice
	for _, tt := range []struct {
		model    VMAFModel
		height   int
		mismatch bool
	}{
		{VMAFModelPhone, 1080, false},
		{VMAFModelFHDHFR, 1080, false},
		{VMAFModelPhoneHFR, 720, false},
		{VMAFModelUHDFar, 2160, false},
		{VMAFModelUHDHFR, 2160, false},
		{VMAFModelUHDFarHFR, 2160, false},
		{VMAFModelPhone, 2160, true},
		{VMAFModelFHDHFR, 2160, true},
		{VMAFModelUHDFar, 1080, true},
		{VMAFModelUHDHFR, 1440, true},
		{VMAFModelV0FHD, 1080, false},
		{VMAFModelV0UHDNEG, 2160, false},
		{VMAFModelV0UHD, 1080, true},
		{VMAFModel("vmaf_v1.0.17_3d0h"), 2160, false}, // unknown to sptenc: nothing to compare
		{VMAFModelHDRPhone, 1080, false},
		{VMAFModelHDRFHDHFR, 1080, false},
		{VMAFModelHDRPhoneHFR, 720, false},
		{VMAFModelHDRUHDFar, 2160, false},
		{VMAFModelHDRUHDHFR, 2160, false},
		{VMAFModelHDRUHDFarHFR, 2160, false},
		{VMAFModelHDRPhone, 2160, true},
		{VMAFModelHDRFHDHFR, 2160, true},
		{VMAFModelHDRUHDFar, 1080, true},
		{VMAFModelHDRUHDHFR, 1440, true},
		{VMAFModel("hdr_vmaf_v1.1.9_3d0h"), 2160, false}, // unknown to sptenc: nothing to compare
	} {
		if mismatch := tt.model.ResolutionMismatch(tt.height); (mismatch != "") != tt.mismatch {
			t.Errorf("%s on %dp: expected a mismatch %t, got %q", tt.model, tt.height, tt.mismatch, mismatch)
		}
	}
	// Across the two families the display is what is compared, and the model a mismatch names is
	// the one of the forced model's own family: whether the family is the source's is not a
	// question of resolution
	for _, tt := range []struct {
		model    VMAFModel
		height   int
		expected VMAFModel // the model the mismatch names, empty for none
	}{
		{VMAFModelHDRFHD, 1080, ""},
		{VMAFModelHDRUHD, 2160, ""},
		{VMAFModelHDRUHD, 1080, VMAFModelHDRFHD},
		{VMAFModelHDRFHD, 2160, VMAFModelHDRUHD},
		{VMAFModelHDRUHDFar, 720, VMAFModelHDRFHD},
		{VMAFModelHDRPhone, 4320, VMAFModelHDRUHD},
		{VMAFModelUHD, 1080, VMAFModelFHD},
		{VMAFModelFHD, 2160, VMAFModelUHD},
	} {
		mismatch := tt.model.ResolutionMismatch(tt.height)
		if tt.expected == "" {
			if mismatch != "" {
				t.Errorf("%s on %dp should not mismatch: %s", tt.model, tt.height, mismatch)
			}
			continue
		}
		want := fmt.Sprintf("%s (%s) is made for another display than this %dp source, %s is the model of this resolution",
			tt.model, tt.model.Description(), tt.height, tt.expected)
		if mismatch != want {
			t.Errorf("%s on %dp: expected %q, got %q", tt.model, tt.height, want, mismatch)
		}
	}
}

// TestVMAFModelDisplayHeight checks the display each model sptenc knows predicts, as its file in
// libvmaf declares it (adm_ref_display_height), and none for a model it does not know.
func TestVMAFModelDisplayHeight(t *testing.T) {
	for _, tt := range []struct {
		model  VMAFModel
		height int
	}{
		{VMAFModelFHD, 1080},
		{VMAFModelUHD, 2160},
		{VMAFModelPhone, 1080},
		{VMAFModelUHDFar, 2160},
		{VMAFModelFHDHFR, 1080},
		{VMAFModelUHDHFR, 2160},
		{VMAFModelPhoneHFR, 1080},
		{VMAFModelUHDFarHFR, 2160},
		{VMAFModelV0FHD, 1080},
		{VMAFModelV0FHDNEG, 1080},
		{VMAFModelV0UHD, 2160},
		{VMAFModelV0UHDNEG, 2160},
		{VMAFModelHDRFHD, 1080},
		{VMAFModelHDRUHD, 2160},
		{VMAFModelHDRPhone, 1080},
		{VMAFModelHDRUHDFar, 2160},
		{VMAFModelHDRFHDHFR, 1080},
		{VMAFModelHDRUHDHFR, 2160},
		{VMAFModelHDRPhoneHFR, 1080},
		{VMAFModelHDRUHDFarHFR, 2160},
		{VMAFModel("vmaf_v1.0.17_3d0h"), 0},
		{VMAFModel("hdr_vmaf_v1.1.9_3d0h"), 0},
	} {
		if got := tt.model.displayHeight(); got != tt.height {
			t.Errorf("%s: expected a display of %d lines, got %d", tt.model, tt.height, got)
		}
	}
}

// TestVMAFPassFilter checks the filter and the report keys of every kind of pass.
func TestVMAFPassFilter(t *testing.T) {
	const (
		report  = `C:\tmp\seg_000001.mkv_vmaf.json`
		tail    = `:log_fmt=json:log_path=C\\:\\\\tmp\\\\seg_000001.mkv_vmaf.json:n_threads=8`
		banding = `:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06`
	)
	for _, tc := range []struct {
		name               string
		pass               vmafPass
		filter             string
		fidelity, original string
	}{
		{
			// the filter of sptenc v0.1.0, whether the model feeds on CAMBI or not
			name:     "original",
			pass:     vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}},
			filter:   `libvmaf=model=version=vmaf_v1.0.16_3d0h` + tail,
			original: "vmaf",
		},
		{
			name:     "original, model without CAMBI",
			pass:     vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Original: true}},
			filter:   `libvmaf=model=version=vmaf_v0.6.1` + tail,
			fidelity: "vmaf", original: "vmaf",
		},
		{
			name:     "fidelity",
			pass:     vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
			filter:   `libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0` + tail,
			fidelity: "vmaf",
		},
		{
			// no clip handed to a model without CAMBI: its score is both
			name:     "fidelity, model without CAMBI",
			pass:     vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Fidelity: true}},
			filter:   `libvmaf=model=version=vmaf_v0.6.1` + tail,
			fidelity: "vmaf", original: "vmaf",
		},
		{
			name: "both scores",
			pass: vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}},
			filter: `libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0\\:name=fidelity|version=vmaf_v1.0.16_3d0h\\:name=original` +
				tail,
			fidelity: "fidelity", original: "original",
		},
		{
			name:     "both scores, model without CAMBI",
			pass:     vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Fidelity: true, Original: true}},
			filter:   `libvmaf=model=version=vmaf_v0.6.1` + tail,
			fidelity: "vmaf", original: "vmaf",
		},
		{
			name:   "banding only",
			pass:   vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}},
			filter: `libvmaf=model=` + banding + tail,
		},
		{
			name:     "fidelity and banding",
			pass:     vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Banding: true}},
			filter:   `libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0` + banding + tail,
			fidelity: "vmaf",
		},
		{
			name: "both scores and banding",
			pass: vmafPass{model: VMAFModelUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true, Banding: true}},
			filter: `libvmaf=model=version=vmaf_v1.0.16_1d5h_2160\\:cambi.cambi_max_val=0\\:name=fidelity|version=vmaf_v1.0.16_1d5h_2160\\:name=original` +
				banding + tail,
			fidelity: "fidelity", original: "original",
		},
	} {
		if err := tc.pass.validate(); err != nil {
			t.Errorf("%s: %s", tc.name, err)
		}
		if got := tc.pass.filter(report, 8); got != tc.filter {
			t.Errorf("%s: want filter\n%s\ngot\n%s", tc.name, tc.filter, got)
		}
		if fidelity, original := tc.pass.scoreKeys(); fidelity != tc.fidelity || original != tc.original {
			t.Errorf("%s: want score keys %q and %q, got %q and %q", tc.name, tc.fidelity, tc.original, fidelity, original)
		}
	}
	// a pass measuring nothing, or loading a model that is not one, is refused; a banding pass
	// loads no model, whatever its name
	for _, pass := range []vmafPass{
		{model: VMAFModelFHD, modelCAMBI: true},
		{model: "a:b", measures: VMAFMeasures{Fidelity: true}},
	} {
		if err := pass.validate(); err == nil {
			t.Errorf("%+v should be refused", pass)
		}
	}
	if err := (vmafPass{model: "a:b", measures: VMAFMeasures{Banding: true}}).validate(); err != nil {
		t.Errorf("a banding pass loads no model: %s", err)
	}
}

// v1ReportSample is a libvmaf 3.2.0 report with the vmaf_v1.0.16_3d0h model, trimmed to 3
// frames and to the metrics of interest plus a few others: the feature keys are templated
// from the model options.
const v1ReportSample = `{
  "version": "3.2.0",
  "fps": 10.65,
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_hrs_1080_cmxv_17_vlt_0.06": 5.187107, "speed_chroma_uv_mxv_45_nnf_0.1_snn_0.19_wvm_5": 0.393491, "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": 0.983214, "integer_motion3_mmxv_18": 0.043983, "vmaf": 91.829956}},
    {"frameNum": 1, "metrics": {"cambi_hrs_1080_cmxv_17_vlt_0.06": 4.698233, "speed_chroma_uv_mxv_45_nnf_0.1_snn_0.19_wvm_5": 0.293687, "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": 0.982643, "integer_motion3_mmxv_18": 0.043716, "vmaf": 92.099416}},
    {"frameNum": 2, "metrics": {"cambi_hrs_1080_cmxv_17_vlt_0.06": 3.997413, "speed_chroma_uv_mxv_45_nnf_0.1_snn_0.19_wvm_5": 0.308325, "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": 0.982696, "integer_motion3_mmxv_18": 0.043456, "vmaf": 92.58156}}
  ],
  "pooled_metrics": {
    "cambi_hrs_1080_cmxv_17_vlt_0.06": {"min": 3.342183, "max": 5.187107, "mean": 4.254301, "harmonic_mean": 4.210},
    "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": {"min": 0.98, "max": 0.99, "mean": 0.985, "harmonic_mean": 0.985},
    "vmaf": {"min": 91.829956, "max": 92.58156, "mean": 92.170311, "harmonic_mean": 92.169343}
  },
  "aggregate_metrics": {}
}`

func decodeSample(t *testing.T, sample string, pass vmafPass) VMAFReport {
	t.Helper()
	report, err := decodeVMAFReport(strings.NewReader(sample), pass)
	if err != nil {
		t.Fatalf("failed to decode the report: %s", err)
	}
	return report
}

func TestVMAFReport_Original(t *testing.T) {
	report := decodeSample(t, v1ReportSample, vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}})
	if report.Version != "3.2.0" || report.FPS != 10.65 {
		t.Errorf("version and fps: want 3.2.0 and 10.65, got %q and %v", report.Version, report.FPS)
	}
	if len(report.Frames) != 3 {
		t.Fatalf("frames: want 3, got %d", len(report.Frames))
	}
	if !report.HasOriginal || report.HasFidelity || report.HasBanding {
		t.Errorf("unexpected content: %+v", report)
	}
	if got := report.Frames[0].Original; got != 91.829956 {
		t.Errorf("frame 0 score: want 91.829956, got %v", got)
	}
	if got := report.Pooled.Original.HarmonicMean; got != 92.169343 {
		t.Errorf("pooled vmaf hmean: want 92.169343, got %v", got)
	}
	// the model's CAMBI, for VMAFCAMBIProbe
	const key = "cambi_hrs_1080_cmxv_17_vlt_0.06"
	if !slices.Equal(report.modelCAMBIKeys, []string{key}) || report.pooledCAMBIMax[key] != 5.187107 {
		t.Errorf("expected the model's CAMBI key %s at 5.187107, got %v and %v", key, report.modelCAMBIKeys, report.pooledCAMBIMax)
	}
	stats, err := report.Stats(VMAFScoreOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Version != "3.2.0" || stats.Minimum != 91.829956 || stats.Maximum != 92.58156 ||
		stats.Mean != 92.170311 || stats.HarmonicMean != 92.169343 {
		t.Errorf("unexpected pooled stats: %+v", stats)
	}
	if stats.Median != 92.099416 || stats.Percentile1 != 91.829956 {
		t.Errorf("median and p1: want 92.099416 and 91.829956, got %v and %v", stats.Median, stats.Percentile1)
	}
	// the statistics of a score, and nothing else: the model's CAMBI is no banding measure
	if rendered := stats.String(); !strings.Contains(rendered, "92.169343") || strings.Contains(rendered, "CAMBI") {
		t.Errorf("rendered stats should hold the score alone:\n%s", rendered)
	}
	// the frames keep their order: the percentiles are computed on a copy
	if report.Frames[0].Original != 91.829956 || report.Frames[2].Original != 92.58156 {
		t.Errorf("frames reordered: %+v", report.Frames)
	}
	// a score the pass did not compute is not read as zero
	if _, err := report.Stats(VMAFScoreFidelity); err == nil {
		t.Error("the report holds no fidelity score")
	}
}

// bothBandingReportSample is the report of a pass with both scores and the banding feature
// (vmaf_v1.0.16_3d0h clipped and as is, libvmaf f85a8536), 8-bit-like steps against the dark
// gradient of BENCHMARKS.md, trimmed to 2 frames and a few other metrics. cambi_full_reference
// sorts first among the CAMBI keys: a pick by prefix takes it for the model's CAMBI.
const bothBandingReportSample = `{
  "version": "f85a8536",
  "fps": 3.2,
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_hrs_1080_cmxv_0_vlt_0.06": 0.000000, "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": 0.986517, "cambi_hrs_1080_cmxv_17_vlt_0.06": 17.000000, "cambi_hrs_1080_vlt_0.06": 22.484294, "cambi_source": 6.653077, "cambi_full_reference": 15.831217, "integer_motion3_mmxv_18": 0.000000, "fidelity": 95.187485, "original": 84.518463}},
    {"frameNum": 1, "metrics": {"cambi_hrs_1080_cmxv_0_vlt_0.06": 0.000000, "integer_adm3_csf_2_dlmw_0.7_egl_1_min_0.5_nw_0.02": 0.986517, "cambi_hrs_1080_cmxv_17_vlt_0.06": 17.000000, "cambi_hrs_1080_vlt_0.06": 22.484294, "cambi_source": 6.653077, "cambi_full_reference": 15.831217, "integer_motion3_mmxv_18": 0.000000, "fidelity": 95.187485, "original": 84.518463}}
  ],
  "pooled_metrics": {
    "cambi_hrs_1080_cmxv_0_vlt_0.06": {"min": 0.000000, "max": 0.000000, "mean": 0.000000, "harmonic_mean": 0.000000},
    "cambi_hrs_1080_cmxv_17_vlt_0.06": {"min": 17.000000, "max": 17.000000, "mean": 17.000000, "harmonic_mean": 17.000000},
    "cambi_hrs_1080_vlt_0.06": {"min": 22.484294, "max": 22.484294, "mean": 22.484294, "harmonic_mean": 22.484294},
    "cambi_source": {"min": 6.653077, "max": 6.653077, "mean": 6.653077, "harmonic_mean": 6.653077},
    "cambi_full_reference": {"min": 15.831217, "max": 15.831217, "mean": 15.831217, "harmonic_mean": 15.831217},
    "fidelity": {"min": 95.187485, "max": 95.187485, "mean": 95.187485, "harmonic_mean": 95.187485},
    "original": {"min": 84.518463, "max": 84.518463, "mean": 84.518463, "harmonic_mean": 84.518463}
  },
  "aggregate_metrics": {}
}`

func TestVMAFReport_BothScoresAndBanding(t *testing.T) {
	report := decodeSample(t, bothBandingReportSample, vmafPass{model: VMAFModelFHD, modelCAMBI: true,
		measures: VMAFMeasures{Fidelity: true, Original: true, Banding: true}})
	if !report.HasFidelity || !report.HasOriginal || !report.HasBanding {
		t.Errorf("unexpected content: %+v", report)
	}
	frame := report.Frames[1]
	if frame.Fidelity != 95.187485 || frame.Original != 84.518463 {
		t.Errorf("frame 1 scores: want 95.187485 and 84.518463, got %v and %v", frame.Fidelity, frame.Original)
	}
	if want := (VMAFBanding{Encode: 22.484294, Source: 6.653077, Added: 15.831217}); frame.Banding != want {
		t.Errorf("frame 1 banding: want %+v, got %+v", want, frame.Banding)
	}
	if report.Pooled.Banding.Added.Mean != 15.831217 || report.Pooled.Banding.Source.Mean != 6.653077 ||
		report.Pooled.Banding.Encode.Max != 22.484294 {
		t.Errorf("unexpected pooled banding: %+v", report.Pooled.Banding)
	}
	// two models, two CAMBI keys of theirs: the banding feature's keys are never taken for one
	if want := []string{"cambi_hrs_1080_cmxv_0_vlt_0.06", "cambi_hrs_1080_cmxv_17_vlt_0.06"}; !slices.Equal(report.modelCAMBIKeys, want) {
		t.Errorf("model CAMBI keys: want %v, got %v", want, report.modelCAMBIKeys)
	}
	fidelity, err := report.Stats(VMAFScoreFidelity)
	if err != nil {
		t.Fatal(err)
	}
	original, err := report.Stats(VMAFScoreOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if fidelity.HarmonicMean != 95.187485 || original.HarmonicMean != 84.518463 || fidelity.Median != 95.187485 {
		t.Errorf("unexpected stats: fidelity %+v, original %+v", fidelity, original)
	}
	// the summary of the score gated: its statistics, the other score, the banding
	for _, tc := range []struct {
		gated, other VMAFScore
		hmean        float64
		title, line  string
	}{
		{VMAFScoreFidelity, VMAFScoreOriginal, 84.518463, "Fidelity:\n", "Original score: harmonic mean 84.518463\n"},
		{VMAFScoreOriginal, VMAFScoreFidelity, 95.187485, "Original score:\n", "Fidelity: harmonic mean 95.187485\n"},
	} {
		summary, err := report.Summary(tc.gated, true)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Score != tc.gated || summary.OtherScore != tc.other || summary.OtherHarmonicMean != tc.hmean ||
			!summary.HasBanding || summary.Banding != (VMAFBandingSummary{AddedMean: 15.831217, AddedMax: 15.831217, SourceMean: 6.653077, EncodeMean: 22.484294}) {
			t.Errorf("unexpected summary of %s: %+v", tc.gated, summary)
		}
		rendered := summary.String()
		if !strings.HasPrefix(rendered, tc.title) || !strings.Contains(rendered, tc.line) ||
			!strings.Contains(rendered, "Banding on CAMBI's scale (0 = no banding, ~5 = slightly annoying): the reference rates 6.653077 on average over the frames, the distorted video 22.484294.\n"+
				"Banding added, frame by frame how much higher the distorted video rates than the reference: +15.831217 on average over the frames, +15.831217 on the worst frame.\n") {
			t.Errorf("unexpected rendering of %s:\n%s", tc.gated, rendered)
		}
	}
	// the same report read for the fidelity and banding pass would miss its "vmaf" key
	if _, err := decodeVMAFReport(strings.NewReader(bothBandingReportSample), vmafPass{model: VMAFModelFHD, modelCAMBI: true,
		measures: VMAFMeasures{Fidelity: true, Banding: true}}); err == nil || !strings.Contains(err.Error(), `"vmaf"`) {
		t.Errorf("a missing score key should be an error naming it, got %v", err)
	}
}

// fidelityBandingReportSample is the report of a fidelity and banding pass: the model's clipped
// CAMBI is the only CAMBI key that is not the banding feature's.
const fidelityBandingReportSample = `{
  "version": "f85a8536",
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_full_reference": 15.831217, "cambi_hrs_1080_cmxv_0_vlt_0.06": 0.0, "cambi_hrs_1080_vlt_0.06": 22.484294, "cambi_source": 6.653077, "vmaf": 95.187485}}
  ],
  "pooled_metrics": {
    "cambi_full_reference": {"min": 15.831217, "max": 15.831217, "mean": 15.831217, "harmonic_mean": 15.831217},
    "cambi_hrs_1080_cmxv_0_vlt_0.06": {"min": 0, "max": 0, "mean": 0, "harmonic_mean": 0},
    "cambi_hrs_1080_vlt_0.06": {"min": 22.484294, "max": 22.484294, "mean": 22.484294, "harmonic_mean": 22.484294},
    "cambi_source": {"min": 6.653077, "max": 6.653077, "mean": 6.653077, "harmonic_mean": 6.653077},
    "vmaf": {"min": 95.187485, "max": 95.187485, "mean": 95.187485, "harmonic_mean": 95.187485}
  }
}`

func TestVMAFReport_FidelityAndBanding(t *testing.T) {
	report := decodeSample(t, fidelityBandingReportSample, vmafPass{model: VMAFModelFHD, modelCAMBI: true,
		measures: VMAFMeasures{Fidelity: true, Banding: true}})
	frame := report.Frames[0]
	if frame.Fidelity != 95.187485 || frame.Banding.Added != 15.831217 {
		t.Errorf("unexpected frame: %+v", frame)
	}
	// the model's CAMBI is its own key, not the first "cambi" one
	const key = "cambi_hrs_1080_cmxv_0_vlt_0.06"
	if !slices.Equal(report.modelCAMBIKeys, []string{key}) || report.pooledCAMBIMax[key] != 0 {
		t.Errorf("expected the model's clipped CAMBI key %s at 0, got %v and %v", key, report.modelCAMBIKeys, report.pooledCAMBIMax)
	}
}

// bandingReportSample is the report of a banding pass: no model, no score.
const bandingReportSample = `{
  "version": "f85a8536",
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_hrs_1080_vlt_0.06": 22.484294, "cambi_source": 6.653077, "cambi_full_reference": 15.831217}},
    {"frameNum": 1, "metrics": {"cambi_hrs_1080_vlt_0.06": 2.5, "cambi_source": 3.0, "cambi_full_reference": 0.0}}
  ],
  "pooled_metrics": {
    "cambi_hrs_1080_vlt_0.06": {"min": 2.5, "max": 22.484294, "mean": 12.492147, "harmonic_mean": 5.0},
    "cambi_source": {"min": 3.0, "max": 6.653077, "mean": 4.8265385, "harmonic_mean": 4.5},
    "cambi_full_reference": {"min": 0.0, "max": 15.831217, "mean": 7.9156085, "harmonic_mean": 1.9}
  }
}`

func TestVMAFReport_Banding(t *testing.T) {
	report := decodeSample(t, bandingReportSample, vmafPass{measures: VMAFMeasures{Banding: true}})
	if report.HasFidelity || report.HasOriginal || !report.HasBanding || len(report.modelCAMBIKeys) != 0 {
		t.Errorf("unexpected content: %+v", report)
	}
	// the distorted picture adds nothing where it is less banded than the reference
	if want := (VMAFBanding{Encode: 2.5, Source: 3, Added: 0}); report.Frames[1].Banding != want {
		t.Errorf("frame 1: want %+v, got %+v", want, report.Frames[1].Banding)
	}
	if report.Pooled.Banding.Added.Mean != 7.9156085 || report.Pooled.Banding.Added.Max != 15.831217 {
		t.Errorf("unexpected pooled added banding: %+v", report.Pooled.Banding.Added)
	}
	if _, err := report.Stats(VMAFScoreFidelity); err == nil {
		t.Error("a banding pass holds no score")
	}
}

// v0BandingReportSample is the report of a v0 model with the banding feature: the model has no
// CAMBI of its own, and its single score is both scores.
const v0BandingReportSample = `{
  "version": "f85a8536",
  "frames": [
    {"frameNum": 0, "metrics": {"integer_adm2": 1.008422, "integer_vif_scale0": 0.999998, "cambi_hrs_1080_vlt_0.06": 22.484294, "cambi_source": 6.653077, "cambi_full_reference": 15.831217, "integer_motion2": 0.0, "vmaf": 99.264425}}
  ],
  "pooled_metrics": {
    "cambi_hrs_1080_vlt_0.06": {"min": 22.484294, "max": 22.484294, "mean": 22.484294, "harmonic_mean": 22.484294},
    "cambi_source": {"min": 6.653077, "max": 6.653077, "mean": 6.653077, "harmonic_mean": 6.653077},
    "cambi_full_reference": {"min": 15.831217, "max": 15.831217, "mean": 15.831217, "harmonic_mean": 15.831217},
    "vmaf": {"min": 99.264425, "max": 99.264425, "mean": 99.264425, "harmonic_mean": 99.264425}
  }
}`

func TestVMAFReport_ModelWithoutCAMBI(t *testing.T) {
	report := decodeSample(t, v0BandingReportSample, vmafPass{model: VMAFModelV0FHD,
		measures: VMAFMeasures{Fidelity: true, Banding: true}})
	if !report.HasFidelity || !report.HasOriginal || len(report.modelCAMBIKeys) != 0 {
		t.Errorf("unexpected content: %+v", report)
	}
	fidelity, err := report.Stats(VMAFScoreFidelity)
	if err != nil {
		t.Fatal(err)
	}
	original, err := report.Stats(VMAFScoreOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if fidelity != original || fidelity.Mean != 99.264425 {
		t.Errorf("both scores are the model's single one: fidelity %+v, original %+v", fidelity, original)
	}
	// its summary names no score, the banding of the banding feature is there
	summary, err := report.Summary(VMAFScoreFidelity, false)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Score != "" || summary.OtherScore != "" || !summary.HasBanding || summary.Banding.AddedMean != 15.831217 {
		t.Errorf("unexpected summary: %+v", summary)
	}
	if rendered := summary.String(); strings.Contains(rendered, "Fidelity") || strings.Contains(rendered, "Original") ||
		!strings.Contains(rendered, "Banding added") {
		t.Errorf("unexpected rendering:\n%s", rendered)
	}
	// without the banding feature, the summary of a model without CAMBI is its table alone, as
	// sptenc v0.1.0 printed it
	alone := decodeSample(t, `{"frames": [{"frameNum": 0, "metrics": {"vmaf": 99.264425}}], "pooled_metrics": {"vmaf": {"min": 99.264425, "max": 99.264425, "mean": 99.264425, "harmonic_mean": 99.264425}}}`,
		vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Fidelity: true}})
	if summary, err := alone.Summary(VMAFScoreFidelity, false); err != nil || summary.String() != summary.Stats.String() {
		t.Errorf("expected the table alone, got %v:\n%s", err, summary)
	}
}

// TestVMAFReport_Incomplete checks that what a pass asks for and a report lacks stops the read:
// libvmaf leaves it out while ffmpeg succeeds.
func TestVMAFReport_Incomplete(t *testing.T) {
	for _, tc := range []struct {
		name, sample, missing string
		pass                  vmafPass
	}{
		{
			// the banding feature taken for the model's CAMBI (see bandingFeature)
			name:    "banding feature merged",
			sample:  v1ReportSample,
			pass:    vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true, Banding: true}},
			missing: bandingEncodeKey,
		},
		{
			// the pooled metrics lack the key, the frames have it
			name: "pooled banding missing",
			sample: `{"frames": [{"frameNum": 0, "metrics": {"cambi_hrs_1080_vlt_0.06": 1, "cambi_source": 1, "cambi_full_reference": 0}}],
				"pooled_metrics": {"cambi_hrs_1080_vlt_0.06": {"min": 1}, "cambi_source": {"min": 1}}}`,
			pass:    vmafPass{measures: VMAFMeasures{Banding: true}},
			missing: bandingAddedKey,
		},
		{
			// what libvmaf wrote for a banding pass on pictures CAMBI does not measure
			name:    "no frame",
			sample:  `{"version": "f85a8536", "frames": [], "pooled_metrics": {}, "aggregate_metrics": {}}`,
			pass:    vmafPass{measures: VMAFMeasures{Banding: true}},
			missing: "no frame",
		},
		{
			name:    "no pooled metrics",
			sample:  `{"frames": [{"frameNum": 0, "metrics": {"vmaf": 90}}]}`,
			pass:    vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Original: true}},
			missing: "no pooled metrics",
		},
		{
			name:    "no score",
			sample:  `{"frames": [{"frameNum": 0, "metrics": {"cambi_hrs_1080": 1.0}}], "pooled_metrics": {}}`,
			pass:    vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}},
			missing: `"vmaf"`,
		},
		{
			name:    "not a report",
			sample:  `[]`,
			pass:    vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}},
			missing: "expected",
		},
	} {
		_, err := decodeVMAFReport(strings.NewReader(tc.sample), tc.pass)
		if err == nil || !strings.Contains(err.Error(), tc.missing) {
			t.Errorf("%s: want an error about %s, got %v", tc.name, tc.missing, err)
		}
	}
}

// TestCAMBIWindow holds the window rule to answers computed by hand from libvmaf v3.2.1's cambi.c
// (see cambiWindow): the two sides of the boundary at a height of 160 and at a width of 180, the
// height and the width too small, the speed-up on and off, and 4973x417, which fits only when the
// window is halved before it is made odd.
func TestCAMBIWindow(t *testing.T) {
	for _, tc := range []struct {
		width, height                 int
		window, lastWidth, lastHeight int
		fits                          bool
	}{
		{1864, 160, 21, 117, 10, true}, // half the window (10) equal to the last height
		{1870, 160, 21, 117, 10, true},
		{1871, 160, 23, 117, 10, false}, // half the window 11, the last height 10
		{1872, 160, 23, 117, 10, false},
		{1920, 160, 23, 120, 10, false},
		{1920, 144, 23, 120, 9, false},
		{3840, 180, 43, 240, 12, false},
		{7680, 270, 43, 240, 9, false},  // 2,073,600 samples: the speed-up is on
		{160, 1900, 23, 10, 119, false}, // the width direction
		{180, 2219, 25, 12, 139, true},  // half the window (12) equal to the last width
		{180, 2220, 27, 12, 139, false}, // half the window 13, the last width 12
		{216, 160, 5, 14, 10, true},
		{1919, 1080, 33, 120, 68, true}, // 2,072,520 samples: the speed-up is off
		{1920, 1080, 17, 60, 34, true},  // the speed-up on
		{3840, 2160, 33, 120, 68, true},
		{7680, 4320, 65, 240, 135, true},
		{4973, 417, 29, 156, 14, true}, // halved (58 to 29) then odd; odd first would give 59, then 30
	} {
		window, lastWidth, lastHeight, fits := cambiWindow(tc.width, tc.height)
		if window != tc.window || lastWidth != tc.lastWidth || lastHeight != tc.lastHeight || fits != tc.fits {
			t.Errorf("%dx%d: want a window of %d, %dx%d at the last scale, fits %t; got %d, %dx%d, %t",
				tc.width, tc.height, tc.window, tc.lastWidth, tc.lastHeight, tc.fits, window, lastWidth, lastHeight, fits)
		}
		err := cambiWindowError(tc.width, tc.height)
		if (err == nil) != tc.fits {
			t.Errorf("%dx%d: the window fits %t, got the error %v", tc.width, tc.height, tc.fits, err)
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrVMAFCAMBIWindow) {
			t.Errorf("%dx%d: the error does not wrap ErrVMAFCAMBIWindow: %v", tc.width, tc.height, err)
		}
		for _, figure := range []string{fmt.Sprintf("%dx%d", tc.width, tc.height), fmt.Sprintf("of %d pixels", tc.window),
			fmt.Sprintf("%dx%d picture of its last scale", tc.lastWidth, tc.lastHeight)} {
			if !strings.Contains(err.Error(), figure) {
				t.Errorf("%dx%d: %q missing from the error: %v", tc.width, tc.height, figure, err)
			}
		}
	}
}

// probeOutcome is what TestVMAFProbeSize expects of a probe.
type probeOutcome int

const (
	probeScores     probeOutcome = iota // a report holding every metric of the pass
	probeLibVMAF                        // libvmaf's own refusal: an error wrapping neither sentinel
	probeWindow                         // ErrVMAFCAMBIWindow
	probeSpEEDSmall                     // ErrVMAFPicturesTooSmall
	probeNotWindow                      // anything but ErrVMAFCAMBIWindow
)

// TestVMAFProbeSize runs the real thing: the smallest picture libvmaf scores depends on the model
// and on the pass, which is why the probe takes the size of the source and the passes of the run
// (see VMAFProbeConfig). Every size failing has a named cause: libvmaf's own refusal (CAMBI under
// 216 pixels on both sides), the probe's refusal of a pass computing CAMBI on pictures its window
// does not fit (before ffmpeg is started), or libvmaf's line saying the pictures are too small for
// SpEED, the v1 models' chroma feature. The last two are refused by sptenc because what libvmaf
// 3.2.1 does there depends on its build: at 1920x160 it crashed on linux/amd64 and wrote a complete
// report in most runs on darwin/arm64. The figures are libvmaf 3.2.1's: a libvmaf scoring smaller
// pictures turns the cases of its own refusals into successes, and the MANUAL figures need the same
// update; one correcting its two defects leaves sptenc's refusals in place until they are removed.
func TestVMAFProbeSize(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	var (
		original        = VMAFMeasures{Original: true}
		fidelity        = VMAFMeasures{Fidelity: true}
		banding         = VMAFMeasures{Banding: true}
		originalBanding = VMAFMeasures{Original: true, Banding: true}
	)
	for _, tc := range []struct {
		model         VMAFModel
		modelCAMBI    bool
		measures      VMAFMeasures
		width, height int
		want          probeOutcome
	}{
		{VMAFModelFHD, true, original, 320, 180, probeScores},
		{VMAFModelFHD, true, original, 16, 16, probeLibVMAF},
		// wide enough for CAMBI's window not to fit the height at this height, in every pass
		// computing CAMBI; 1864 fits
		{VMAFModelFHD, true, original, 1920, 160, probeWindow},
		{VMAFModelFHD, true, fidelity, 1920, 160, probeWindow},
		{VMAFModelFHD, true, banding, 1920, 160, probeWindow},
		{VMAFModelV0FHD, false, originalBanding, 1920, 160, probeWindow},
		// no CAMBI computed: not refused by the window, whatever libvmaf's v0 features do there
		{VMAFModelV0FHD, false, original, 1920, 160, probeNotWindow},
		{VMAFModelFHD, true, original, 1864, 160, probeScores},
		{VMAFModelFHD, true, original, 1872, 160, probeWindow},
		{VMAFModelFHD, true, original, 160, 1900, probeWindow}, // the width direction
		// SpEED is too small there too: the window is refused first, ffmpeg not started
		{VMAFModelFHD, true, original, 1920, 144, probeWindow},
		{VMAFModelPhone, true, original, 640, 360, probeScores},
		{VMAFModelPhone, true, original, 320, 180, probeSpEEDSmall}, // scored by VMAFModelFHD above
		{VMAFModelUHDFar, true, original, 640, 360, probeScores},
		{VMAFModelUHDFar, true, original, 512, 288, probeSpEEDSmall},
		// CAMBI measures nothing when both sides are under 216 pixels: the fidelity pass writes
		// no report, the banding pass reports nothing
		{VMAFModelFHD, true, fidelity, 216, 160, probeScores},
		{VMAFModelFHD, true, fidelity, 215, 160, probeLibVMAF},
		{VMAFModelFHD, true, banding, 160, 216, probeScores},
		{VMAFModelFHD, true, banding, 160, 215, probeLibVMAF},
		// a v0 model scores such pictures, the banding feature beside it does not
		{VMAFModelV0FHD, false, original, 215, 160, probeScores},
		{VMAFModelV0FHD, false, originalBanding, 215, 160, probeLibVMAF},
		{VMAFModelV0FHD, false, originalBanding, 216, 160, probeScores},
	} {
		_, err := VMAFProbe(ctx, VMAFProbeConfig{Model: tc.model, ModelCAMBI: tc.modelCAMBI, Measures: tc.measures,
			Width: tc.width, Height: tc.height, ReportDir: dir})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, tc.model, err)
		}
		window, tooSmall := errors.Is(err, ErrVMAFCAMBIWindow), errors.Is(err, ErrVMAFPicturesTooSmall)
		var ok bool
		switch tc.want {
		case probeScores:
			ok = err == nil
		case probeLibVMAF:
			ok = err != nil && !window && !tooSmall
		case probeWindow:
			ok = window && !tooSmall
		case probeSpEEDSmall:
			ok = tooSmall && !window
		case probeNotWindow:
			ok = !window
			if ok && err != nil {
				t.Logf("%s %+v at %dx%d: not refused by the window, refused by libvmaf: %v", tc.model, tc.measures, tc.width, tc.height, err)
			}
		}
		if !ok {
			t.Errorf("%s %+v at %dx%d: expected outcome %d, got %v", tc.model, tc.measures, tc.width, tc.height, tc.want, err)
		}
	}
	// no probe report left behind, crashes included
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Errorf("probe reports left behind: %v", entries)
	}
	// the window is refused without starting ffmpeg: with an ffmpeg that does not exist, the
	// sentinel comes back, where a size the window fits fails to start it
	binary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = binary }) // after useFakeFFmpeg's, cleanups running last first
	FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	probe := func(width, height int) error {
		_, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelFHD, ModelCAMBI: true, Measures: original,
			Width: width, Height: height, ReportDir: dir})
		return err
	}
	if err := probe(1920, 160); !errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Errorf("1920x160 without ffmpeg: want ErrVMAFCAMBIWindow, got %v", err)
	}
	if err := probe(1864, 160); err == nil || errors.Is(err, ErrVMAFCAMBIWindow) || !strings.Contains(err.Error(), "no-ffmpeg") {
		t.Errorf("1864x160 without ffmpeg: want the failure to start it, got %v", err)
	}
	// nor started at all, rather than started and its outcome replaced: an ffmpeg standing in for
	// the real one (the test binary, fakeFFmpegMark) leaves a mark when it runs and fails, absent
	// after 1920x160, there after 1864x160
	mark := filepath.Join(t.TempDir(), "started")
	useFakeFFmpeg(t, fakeFFmpegMark, mark)
	if err := probe(1920, 160); !errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Errorf("1920x160 with a stand-in ffmpeg: want ErrVMAFCAMBIWindow, got %v", err)
	}
	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("1920x160: ffmpeg was started (%v)", err)
	}
	if err := probe(1864, 160); err == nil || errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Errorf("1864x160 with a stand-in ffmpeg failing: want its failure, got %v", err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("1864x160: the stand-in ffmpeg left no mark, so its absence proves nothing (%v)", err)
	}
}

// speedTooSmallOutput is the error output of a real probe (vmaf_v1.0.16_5d0h at 320x180, ffmpeg 9.1
// with libvmaf 3.2.1 on darwin/arm64), which then died of SIGBUS: libvmaf's line, without a newline.
const speedTooSmallOutput = "libvmaf ERROR SpEED: image too small, operating width or height is 0"

// TestVMAFTooSmallLine holds the detection of libvmaf's line to error outputs: one of a probe that
// crashed after it, one of a probe refused by CAMBI without it (vmaf_v1.0.16_3d0h at 16x16, same
// build), and one built from the real line among other lines, as a run ending successfully would
// print it. A fake ffmpeg then prints the line, writes a complete report and exits successfully:
// the probe fails all the same, and succeeds without the line (the fake is the test binary,
// fakeFFmpegReport).
func TestVMAFTooSmallLine(t *testing.T) {
	const speedLine = "libvmaf ERROR SpEED: image too small, operating width or height is 0"
	for _, tc := range []struct {
		name, output, line string
	}{
		{"crashed after the line", speedTooSmallOutput, speedLine},
		{"refused by CAMBI", "libvmaf ERROR vmaf_predict_score_at_index(): no feature 'cambi_hrs_1080_cmxv_17_vlt_0.06' at index 0\n" +
			"[Parsed_libvmaf_2 @ 0x74c9400d80] problem getting pooled vmaf score.", ""},
		{"successful run", "[Parsed_libvmaf_2 @ 0x74c9400d80] some other line\n" + speedLine + "\n[out#0/null @ 0x74c9400e00] another one\n", speedLine},
	} {
		if got := vmafTooSmallLine(tc.output); got != tc.line {
			t.Errorf("%s: want %q, got %q", tc.name, tc.line, got)
		}
	}
	dir := t.TempDir()
	report := filepath.Join(dir, "complete.json")
	if err := os.WriteFile(report, []byte(`{"version": "3.2.0", "frames": [`+
		`{"frameNum": 0, "metrics": {"vmaf": 100.0}}, {"frameNum": 1, "metrics": {"vmaf": 100.0}}], `+
		`"pooled_metrics": {"vmaf": {"min": 100.0, "max": 100.0, "mean": 100.0, "harmonic_mean": 100.0}}, "aggregate_metrics": {}}`), 0644); err != nil {
		t.Fatal(err)
	}
	useFakeFFmpeg(t, fakeFFmpegReport, report)
	reports := t.TempDir()
	probe := func() error {
		_, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: VMAFModelPhone, ModelCAMBI: true,
			Measures: VMAFMeasures{Original: true}, Width: 320, Height: 180, ReportDir: reports})
		return err
	}
	t.Setenv(fakeFFmpegStderrEnv, "")
	if err := probe(); err != nil {
		t.Fatalf("the fake ffmpeg's report should pass the probe without the line: %v", err)
	}
	t.Setenv(fakeFFmpegStderrEnv, speedLine)
	err := probe()
	if !errors.Is(err, ErrVMAFPicturesTooSmall) || errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Fatalf("want ErrVMAFPicturesTooSmall from a successful run printing the line, got %v", err)
	}
	if !strings.Contains(err.Error(), speedLine) || !strings.Contains(err.Error(), string(VMAFModelPhone)) {
		t.Errorf("the error should quote libvmaf's line and name the model: %v", err)
	}
}

// TestVMAFProbe runs the real thing: it needs an ffmpeg with libvmaf 3.2.0 or newer in the
// PATH, and is skipped otherwise.
func TestVMAFProbe(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	for _, model := range append(append(append([]VMAFModel{}, VMAFModels...), VMAFForcedModels...), VMAFV0Models...) {
		version, err := VMAFProbe(ctx, VMAFProbeConfig{Model: model, Measures: VMAFMeasures{Original: true}, ReportDir: dir})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, model, err)
		}
		if err != nil {
			t.Fatalf("probe with %s failed: %s", model, err)
		}
		if version == "" {
			t.Errorf("probe with %s returned no libvmaf version", model)
		}
	}
	// every pass a run can use, on a model feeding on CAMBI and on one without
	for _, tc := range []struct {
		model      VMAFModel
		modelCAMBI bool
	}{
		{VMAFModelFHD, true},
		{VMAFModelV0FHD, false},
	} {
		for _, measures := range []VMAFMeasures{
			{Fidelity: true},
			{Fidelity: true, Original: true},
			{Banding: true},
			{Fidelity: true, Banding: true},
			{Original: true, Banding: true},
			{Fidelity: true, Original: true, Banding: true},
		} {
			if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: tc.model, ModelCAMBI: tc.modelCAMBI, Measures: measures, ReportDir: dir}); err != nil {
				t.Errorf("probe of %s %+v failed: %s", tc.model, measures, err)
			}
		}
	}
	// a name libvmaf does not know is told apart from any other failure
	if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: "vmaf_v9.9.9_unknown", Measures: VMAFMeasures{Original: true}, ReportDir: dir}); !errors.Is(err, ErrVMAFModelUnavailable) {
		t.Errorf("an unknown model should be reported unavailable, got %v", err)
	}
	// and a name that is not one never reaches ffmpeg, nor a pass measuring nothing
	for _, config := range []VMAFProbeConfig{
		{Model: "a:b", Measures: VMAFMeasures{Original: true}, ReportDir: dir},
		{Model: VMAFModelFHD, ReportDir: dir},
	} {
		if _, err := VMAFProbe(ctx, config); err == nil {
			t.Errorf("%+v should be refused", config)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Errorf("probe reports left behind: %v", entries)
	}
}

// TestVMAFCAMBIProbe runs the real thing: every v1 model feeds on CAMBI and takes the clip, no v0
// model feeds on it (libvmaf ignores the clip on them, see cambiClipParam).
func TestVMAFCAMBIProbe(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	for _, tc := range []struct {
		models     []VMAFModel
		modelCAMBI bool
	}{
		{append(append([]VMAFModel{}, VMAFModels...), VMAFForcedModels...), true},
		{VMAFV0Models, false},
	} {
		for _, model := range tc.models {
			modelCAMBI, err := VMAFCAMBIProbe(ctx, VMAFCAMBIProbeConfig{Model: model, ReportDir: dir})
			if errors.Is(err, ErrVMAFModelUnavailable) {
				t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, model, err)
			}
			if err != nil {
				t.Fatalf("CAMBI probe of %s failed: %s", model, err)
			}
			if modelCAMBI != tc.modelCAMBI {
				t.Errorf("%s: expected to feed on CAMBI %t, got %t", model, tc.modelCAMBI, modelCAMBI)
			}
		}
	}
	if _, err := VMAFCAMBIProbe(ctx, VMAFCAMBIProbeConfig{Model: "vmaf_v9.9.9_unknown", ReportDir: dir}); !errors.Is(err, ErrVMAFModelUnavailable) {
		t.Errorf("an unknown model should be reported unavailable, got %v", err)
	}
	if _, err := VMAFCAMBIProbe(ctx, VMAFCAMBIProbeConfig{Model: "a:b", ReportDir: dir}); err == nil {
		t.Error("an invalid model name should be refused")
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Errorf("probe reports left behind: %v", entries)
	}
}

// TestVMAFCompute runs the real thing on the 8-bit-like steps of the dark gradient of
// BENCHMARKS.md (Synthetic clips): the figures of its table, which a libvmaf scoring otherwise
// changes along with that table.
func TestVMAFCompute(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, luma string) string {
		path := filepath.Join(dir, name)
		out, err := exec.Command(FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"color=black:s=1920x1080:r=24:d=0.5,format=yuv420p10le,geq=lum='"+luma+"':cb=512:cr=512",
			"-c:v", "ffv1", path).CombinedOutput()
		if err != nil {
			t.Fatalf("failed to generate %s: %s\n%s", name, err, out)
		}
		return path
	}
	gradient := clip("gradient.mkv", "64+floor(X/12)")
	steps := clip("steps.mkv", "64+4*floor(X/48)")
	compute := func(model VMAFModel, modelCAMBI bool, measures VMAFMeasures) VMAFReport {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath:  gradient,
			DistortedPath:  steps,
			InputFrameRate: "24",
			NbFrames:       12,
			ReportPath:     filepath.Join(dir, "report.json"),
			Model:          model,
			ModelCAMBI:     modelCAMBI,
			Measures:       measures,
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, model, err)
		}
		if err != nil {
			t.Fatalf("VMAF of %s %+v failed: %s", model, measures, err)
		}
		if len(report.Frames) != 12 {
			t.Fatalf("expected 12 frames, got %d", len(report.Frames))
		}
		return report
	}
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	// v1: fidelity passes at 95 where the original score falls to 84.52, CAMBI rating the steps
	// 22.48 against 6.65 for the gradient
	report := compute(VMAFModelFHD, true, VMAFMeasures{Fidelity: true, Original: true, Banding: true})
	if got := round(report.Pooled.Fidelity.HarmonicMean); got != 95.19 {
		t.Errorf("fidelity: want 95.19, got %v", got)
	}
	if got := round(report.Pooled.Original.HarmonicMean); got != 84.52 {
		t.Errorf("original score: want 84.52, got %v", got)
	}
	if got := (VMAFBanding{Encode: round(report.Pooled.Banding.Encode.Mean), Source: round(report.Pooled.Banding.Source.Mean),
		Added: round(report.Pooled.Banding.Added.Mean)}); got != (VMAFBanding{Encode: 22.48, Source: 6.65, Added: 15.83}) {
		t.Errorf("banding: want 22.48, 6.65 and 15.83 added, got %+v", got)
	}
	// the same scores in passes of their own
	if fidelity := compute(VMAFModelFHD, true, VMAFMeasures{Fidelity: true}); fidelity.Pooled.Fidelity != report.Pooled.Fidelity {
		t.Errorf("fidelity alone: want %+v, got %+v", report.Pooled.Fidelity, fidelity.Pooled.Fidelity)
	}
	if banding := compute(VMAFModelFHD, true, VMAFMeasures{Banding: true}); banding.Pooled.Banding != report.Pooled.Banding {
		t.Errorf("banding alone: want %+v, got %+v", report.Pooled.Banding, banding.Pooled.Banding)
	}
	// v0 sees the steps as an enhancement: 99.26, one score for both
	v0 := compute(VMAFModelV0FHD, false, VMAFMeasures{Fidelity: true, Original: true})
	if got := round(v0.Pooled.Fidelity.HarmonicMean); got != 99.26 || v0.Pooled.Original != v0.Pooled.Fidelity {
		t.Errorf("v0: want 99.26 for both scores, got %+v and %+v", v0.Pooled.Fidelity, v0.Pooled.Original)
	}
}

// TestVMAFComputeCAMBIWindow runs the real thing on two files of 1920x160 pictures, which CAMBI's
// window does not fit (see cambiWindow): a pass computing CAMBI is refused before libvmaf runs, no
// report written, where a v0 model's score alone, computing none, is not refused by the window.
// Either input is held to the window: with one of 1864x160, which it fits, the other is refused
// all the same, named in the error, where ffmpeg would refuse inputs of different sizes itself. So is
// one of 1920x200, which it fits, that its container crops to 1920x160 (left out without mkvpropedit).
func TestVMAFComputeCAMBIWindow(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, size string) string {
		path := filepath.Join(dir, name)
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"testsrc2=size="+size+":rate=24", "-frames:v", "2", "-pix_fmt", "yuv420p", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to generate %s: %s\n%s", name, err, output)
		}
		return path
	}
	wideReference, wideDistorted := clip("reference.mkv", "1920x160"), clip("distorted.mkv", "1920x160")
	fitting := clip("fitting.mkv", "1864x160")
	reportPath := filepath.Join(dir, "report.json")
	reference, distorted := wideReference, wideDistorted
	compute := func(model VMAFModel, modelCAMBI bool, measures VMAFMeasures) error {
		_, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath:  reference,
			DistortedPath:  distorted,
			InputFrameRate: "24",
			NbFrames:       2,
			ReportPath:     reportPath,
			Model:          model,
			ModelCAMBI:     modelCAMBI,
			Measures:       measures,
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, model, err)
		}
		return err
	}
	for _, tc := range []struct {
		model      VMAFModel
		modelCAMBI bool
		measures   VMAFMeasures
	}{
		{VMAFModelFHD, true, VMAFMeasures{Fidelity: true}},
		{VMAFModelFHD, true, VMAFMeasures{Fidelity: true, Original: true, Banding: true}},
		{VMAFModelV0FHD, false, VMAFMeasures{Fidelity: true, Banding: true}},
	} {
		if err := compute(tc.model, tc.modelCAMBI, tc.measures); !errors.Is(err, ErrVMAFCAMBIWindow) {
			t.Errorf("%s %+v: want ErrVMAFCAMBIWindow, got %v", tc.model, tc.measures, err)
		}
		if _, err := os.Stat(reportPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s %+v: a report was written (%v)", tc.model, tc.measures, err)
		}
	}
	if err := compute(VMAFModelV0FHD, false, VMAFMeasures{Fidelity: true}); errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Errorf("%s alone computes no CAMBI and should not be refused by the window: %v", VMAFModelV0FHD, err)
	} else if err != nil {
		t.Logf("%s alone at 1920x160: not refused by the window, refused by libvmaf: %v", VMAFModelV0FHD, err)
	}
	os.Remove(reportPath)
	// one input of each size: the one the window does not fit is refused, whichever it is
	type inputs struct{ name, reference, distorted string }
	refused := []inputs{{"the reference", wideReference, fitting}, {"the distorted video", fitting, wideDistorted}}
	if _, err := exec.LookPath("mkvpropedit"); err == nil {
		cropped := clip("cropped.mkv", "1920x200")
		if output, err := exec.CommandContext(ctx, "mkvpropedit", cropped, "--edit", "track:v1", "--set", "pixel-crop-bottom=40").CombinedOutput(); err != nil {
			t.Fatalf("mkvpropedit: %s\n%s", err, output)
		}
		refused = append(refused, inputs{"the distorted video", fitting, cropped})
	}
	for _, tc := range refused {
		reference, distorted = tc.reference, tc.distorted
		err := compute(VMAFModelFHD, true, VMAFMeasures{Fidelity: true})
		if !errors.Is(err, ErrVMAFCAMBIWindow) || !strings.HasPrefix(err.Error(), tc.name+": ") {
			t.Errorf("%s of 1920x160, the other input of 1864x160: want ErrVMAFCAMBIWindow naming it, got %v", tc.name, err)
		}
		if _, err := os.Stat(reportPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s of 1920x160: a report was written (%v)", tc.name, err)
		}
	}
}

// TestVMAFComputeHardwareDecoded scores an encode decoded by NVDEC, and by VA-API, as it scores it decoded in
// software, frame by frame: the pictures of a hardware decoder are handed back in the pixel format of
// a software decode (see softwarePixelFormat). The reference is full range 4:4:4, the case where the
// hardware decoded encode was converted into its format, not the reference into the encode's. Skipped
// without libx265, and each decoder where there is none.
func TestVMAFComputeHardwareDecoded(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	reference := filepath.Join(dir, "reference.mkv")
	encode := filepath.Join(dir, "encode.mkv")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24:duration=0.5", "-vf", "format=yuv444p10le,setparams=range=pc",
			"-color_range", "pc", "-c:v", "ffv1", reference},
		{"-i", reference, "-vf", "scale=out_range=tv,format=yuv420p10le", "-c:v", "libx265", "-qp", "32",
			"-x265-params", "log-level=error", encode},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("can not make the clips (libx265 needed): %s\n%s", err, output)
		}
	}
	compute := func(t *testing.T, dec HWDecoderConfig) []float64 {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath:   reference,
			DistortedPath:   encode,
			InputFrameRate:  "24",
			NbFrames:        12,
			ReportPath:      filepath.Join(dir, "report.json"),
			Model:           VMAFModelFHD,
			ModelCAMBI:      true,
			Measures:        VMAFMeasures{Fidelity: true},
			HWDecoderConfig: dec,
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		if err != nil {
			t.Fatalf("VMAF (%s): %s", dec.Name(), err)
		}
		scores := make([]float64, len(report.Frames))
		for i, frame := range report.Frames {
			scores[i] = frame.Fidelity
		}
		return scores
	}
	for _, tc := range []struct {
		dec  HWDecoderConfig
		args []string // ffmpeg's, which fail without the decoder
	}{
		{HWDecoderConfig{NVDec: true}, []string{"-hwaccel", "cuda", "-hwaccel_output_format", "cuda"}},
		{HWDecoderConfig{VAAPIDec: true, VAAPIDevice: VAAPIDefaultDevice}, []string{"-hwaccel", "vaapi", "-hwaccel_device", VAAPIDefaultDevice, "-hwaccel_output_format", "vaapi"}},
	} {
		t.Run(tc.dec.Name(), func(t *testing.T) {
			args := append(append([]string{"-loglevel", "error", "-nostdin"}, tc.args...), "-i", encode, "-f", "null", "-")
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput(); err != nil {
				t.Skipf("%s does not decode the encode here: %s\n%s", tc.dec.Name(), err, output)
			}
			if software, hardware := compute(t, HWDecoderConfig{}), compute(t, tc.dec); !slices.Equal(hardware, software) {
				t.Errorf("decoded by %s, the encode scores\n%v\ndecoded in software\n%v", tc.dec.Name(), hardware, software)
			}
		})
	}
}

// TestVMAFComputeNoAudio scores for real a video against a reference holding audio that can not
// be decoded (every byte of its AC-3 packets damaged): VMAF reads the videos, and the pass used to
// fail on the audio ffmpeg added to its null output by itself, the audio decoder giving up.
func TestVMAFComputeNoAudio(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	video := filepath.Join(dir, "video.mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=0.5", "-pix_fmt", "yuv420p10le", "-c:v", "ffv1", video)
	reference := filepath.Join(dir, "reference.mkv")
	run("-i", video, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5", "-map", "0:v", "-map", "1:a",
		"-c:v", "copy", "-c:a", "ac3", "-bsf:a", "noise=amount=1", reference)
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: reference}); err != nil || stats.AudioTrack() == nil {
		t.Fatalf("the reference was expected with an audio stream (%v)", err)
	}
	report, err := VMAFCompute(ctx, VMAFComputeConfig{
		ReferencePath:  reference,
		DistortedPath:  video,
		InputFrameRate: "24",
		NbFrames:       12,
		ReportPath:     filepath.Join(dir, "report.json"),
		Model:          VMAFModelFHD,
		ModelCAMBI:     true,
		Measures:       VMAFMeasures{Fidelity: true},
	})
	if errors.Is(err, ErrVMAFModelUnavailable) {
		t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
	}
	if err != nil {
		t.Fatalf("VMAF against a reference whose audio can not be decoded: %s", err)
	}
	if len(report.Frames) != 12 {
		t.Fatalf("expected 12 frames, got %d", len(report.Frames))
	}
	for i, frame := range report.Frames {
		if frame.Fidelity != 100 {
			t.Errorf("frame %d scores %v against itself, want 100", i, frame.Fidelity)
		}
	}
}

// TestVMAFComputeNbFrames scores for real clips of 38 and 30 frames: the report must hold the number
// of frames it is told (see WHY THE NUMBER OF FRAMES IS CHECKED in VMAFCompute). Inputs of different
// lengths give a report of the longer one's, which fails against the count of the shorter one. A
// missing count is refused before ffmpeg runs.
func TestVMAFComputeNbFrames(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(frames int) string {
		path := filepath.Join(dir, fmt.Sprintf("clip_%d.mkv", frames))
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"testsrc2=size=320x240:rate=24", "-frames:v", strconv.Itoa(frames), "-pix_fmt", "yuv420p", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to generate %d frames: %s\n%s", frames, err, output)
		}
		return path
	}
	long, short := clip(38), clip(30)
	reportPath := filepath.Join(dir, "report.json")
	compute := func(reference, distorted string, nbFrames int) (VMAFReport, error) {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath:  reference,
			DistortedPath:  distorted,
			InputFrameRate: "24",
			NbFrames:       nbFrames,
			ReportPath:     reportPath,
			Model:          VMAFModelFHD,
			ModelCAMBI:     true,
			Measures:       VMAFMeasures{Fidelity: true},
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		return report, err
	}
	// the right count
	if report, err := compute(long, long, 38); err != nil {
		t.Fatalf("38 frames against themselves: %s", err)
	} else if len(report.Frames) != 38 || report.Pooled.Fidelity.Min != 100 {
		t.Errorf("38 frames against themselves: want 100 on 38 frames, got %+v on %d frames", report.Pooled.Fidelity, len(report.Frames))
	}
	// a wrong count, and inputs of different lengths, either being the reference
	for _, tc := range []struct {
		name                 string
		reference, distorted string
		nbFrames             int
		want                 string
	}{
		{"38 frames told 37", long, long, 37, "the VMAF report holds 38 frames instead of 37"},
		{"38 frames told 39", long, long, 39, "the VMAF report holds 38 frames instead of 39"},
		{"38 frames against 30", long, short, 30, "the VMAF report holds 38 frames instead of 30"},
		{"30 frames against 38", short, long, 30, "the VMAF report holds 38 frames instead of 30"},
	} {
		if report, err := compute(tc.reference, tc.distorted, tc.nbFrames); err == nil {
			t.Errorf("%s: expected an error, got %d frames", tc.name, len(report.Frames))
		} else if err.Error() != tc.want {
			t.Errorf("%s: expected %q, got %q", tc.name, tc.want, err)
		} else if report.Frames != nil || report.Pooled != (VMAFPooledMetrics{}) {
			t.Errorf("%s: scores returned with the error: %+v", tc.name, report.Pooled)
		}
	}
	// no count: refused before ffmpeg runs, no report written
	if err := os.Remove(reportPath); err != nil {
		t.Fatal(err)
	}
	for _, nbFrames := range []int{0, -1} {
		want := fmt.Sprintf("the number of frames the VMAF report must hold must be set (got %d)", nbFrames)
		if _, err := compute(long, long, nbFrames); err == nil || err.Error() != want {
			t.Errorf("%d frames: expected %q, got %v", nbFrames, want, err)
		}
		if _, err := os.Stat(reportPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%d frames: ffmpeg ran, a report was written (%v)", nbFrames, err)
		}
	}
}

// A frame of another picture size, pixel format, range or matrix than the first one fails the pass,
// a matrix appearing where the first frame declares none does not, nor a switch between BT.601's
// two labels (see vmafFrameChange). Lines of ffmpeg n9.0.1's report, and an unreadable one, not
// captured from a real ffmpeg.
func TestVMAFFrameChange(t *testing.T) {
	for name, tc := range map[string]struct {
		line, want string
	}{
		"matrix appearing":     {"[graph 0 input from stream 1:0 @ 0x7c0901bb40] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", ""},
		"matrix changing":      {"[graph 0 input from stream 1:0 @ 0x789d02fb40] filter context - w: 320 h: 240 fmt: 0 csp: smpte170m range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", "the reference changes its matrix (smpte170m to bt709)"},
		"BT.601's two labels":  {"[graph 0 input from stream 1:0 @ 0x76015cc000] filter context - w: 320 h: 240 fmt: 0 csp: smpte170m range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt470bg range: tv alpha: unspecified pts_time: 0.583333", ""},
		"matrix disappearing":  {"[graph 0 input from stream 1:0 @ 0x78e31e8180] filter context - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: unknown range: tv alpha: unspecified pts_time: 0.583333", "the reference changes its matrix (bt709 to unknown)"},
		"range":                {"[graph 0 input from stream 1:0 @ 0x7c2d023b40] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: unknown range: pc alpha: unspecified pts_time: 0.583333", "the reference changes its range (tv to pc)"},
		"pixel format":         {"[graph 0 input from stream 1:0 @ 0x769501bb40] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 62 csp: unknown range: unknown alpha: unspecified pts_time: 0.583333", "the reference changes its pixel format (0 to 62"},
		"size, distorted side": {"[graph 0 input from stream 0:0 @ 0x767d023cc0] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 352 h: 288 fmt: 0 csp: unknown range: unknown alpha: unspecified pts_time: 0.583333", "the distorted video changes its picture size (320x240 to 352x288)"},
		"unreadable":           {"[graph 0 input from stream 1:0 @ 0x1] filter context - 320x240, incoming frame - 352x288", "can not tell what changes mid-stream in the reference"},
	} {
		t.Run(name, func(t *testing.T) {
			err := vmafFrameChange(tc.line)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("expected no error, got %s", err)
			case tc.want != "" && err == nil:
				t.Errorf("expected an error with %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Errorf("expected an error with %q, got %s", tc.want, err)
			}
		})
	}
}

// TestVMAFComputePropertiesChange scores for real an MPEG-2 source whose second part declares a
// colour description the first one does not, which made ffmpeg rebuild the filter graph (see WHY ONE
// FILTER GRAPH FOR EVERY FRAME in VMAFCompute): the report holds every frame, scored as its master
// scores, and as the source without the change scores as the distorted video. 24 of its 38 frames
// were scored before. A change of matrix, picture size or pixel format fails the pass, on either
// side. With libx264: a change of range fails it too, and with VideoToolbox, an H.264 source whose
// colour description appears is scored as its master scores.
func TestVMAFComputePropertiesChange(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) error {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("ffmpeg %v: %s\n%s", args, err, output)
		}
		return nil
	}
	// A source in two parts, frames 0 to 13 and 14 to 37, encoded from the same pictures whatever
	// their properties: a colour description is written into the bitstream alone (a metadata
	// bitstream filter), and the pictures are YUV before any of them (testsrc is RGB, converted
	// with the matrix the output declares).
	twoParts := func(name string, codec []string, secondFilter, firstBSF, secondBSF string) (string, error) {
		path := filepath.Join(dir, name+".ts")
		var parts []string
		for i, part := range []struct{ source, filter, bsf string }{
			{"testsrc2=size=320x240:rate=24", "format=yuv420p", firstBSF},
			{"testsrc=size=320x240:rate=24", "format=yuv420p," + secondFilter, secondBSF},
		} {
			parts = append(parts, filepath.Join(dir, fmt.Sprintf("%s_%d.ts", name, i)))
			args := append([]string{"-f", "lavfi", "-i", part.source, "-frames:v", strconv.Itoa(14 + 10*i), "-vf", part.filter + ",setsar=1"}, codec...)
			if part.bsf != "" {
				args = append(args, "-bsf:v", part.bsf)
			}
			if err := run(append(args, parts[i])...); err != nil {
				return "", err
			}
		}
		return path, run("-i", "concat:"+strings.Join(parts, "|"), "-map", "0:v:0", "-c", "copy", path)
	}
	compute := func(reference, distorted string, dec HWDecoderConfig) (VMAFReport, error) {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath:   reference,
			DistortedPath:   distorted,
			InputFrameRate:  "24",
			NbFrames:        38,
			ReportPath:      filepath.Join(dir, "report.json"),
			Model:           VMAFModelFHD,
			ModelCAMBI:      true,
			Measures:        VMAFMeasures{Fidelity: true, Banding: true},
			HWDecoderConfig: dec,
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		return report, err
	}
	mustCompute := func(what, reference, distorted string, dec HWDecoderConfig) []VMAFFrameMetrics {
		t.Helper()
		report, err := compute(reference, distorted, dec)
		if err != nil {
			t.Fatalf("%s: %s", what, err)
		}
		if len(report.Frames) != 38 {
			t.Fatalf("%s: expected 38 frames, got %d", what, len(report.Frames))
		}
		return report.Frames
	}
	// The source against an encode of its master, as the final VMAF of encode scores it, and as
	// the distorted video against the same encode, as the vmaf command can.
	accepted := func(name, source, plain string, codec []string, dec HWDecoderConfig) {
		t.Helper()
		master := filepath.Join(dir, name+"_master.mkv")
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master}); err != nil {
			t.Fatalf("%s: master: %s", name, err)
		}
		encode := filepath.Join(dir, name+"_encode.mkv")
		if err := run(append(append([]string{"-i", master}, codec...), "-pix_fmt", "yuv420p", encode)...); err != nil {
			t.Fatal(err)
		}
		if got, want := mustCompute(name+", the source as the reference", source, encode, dec),
			mustCompute(name+", the master as the reference", master, encode, HWDecoderConfig{}); !slices.Equal(got, want) {
			t.Errorf("%s: against the source, the encode scores\n%+v\nagainst its master\n%+v", name, got, want)
		}
		if got, want := mustCompute(name+", the source as the distorted video", encode, source, dec),
			mustCompute(name+", the source without the change as the distorted video", encode, plain, dec); !slices.Equal(got, want) {
			t.Errorf("%s: as the distorted video, the source scores\n%+v\nwithout the change\n%+v", name, got, want)
		}
	}
	refused := func(name, source, plain, want string) {
		t.Helper()
		for _, side := range []struct{ name, reference, distorted, input string }{
			{"reference", source, plain, "the reference"},
			{"distorted video", plain, source, "the distorted video"},
		} {
			if report, err := compute(side.reference, side.distorted, HWDecoderConfig{}); err == nil {
				t.Errorf("%s change in the %s: expected an error, got %d frames", name, side.name, len(report.Frames))
			} else if !strings.Contains(err.Error(), side.input+" changes its "+want) {
				t.Errorf("%s change in the %s: expected %q in the error, got %s", name, side.name, side.input+" changes its "+want, err)
			}
		}
	}
	mpeg2 := []string{"-c:v", "mpeg2video", "-q:v", "2", "-g", "12", "-bf", "0"}
	const (
		mpeg2BT709 = "mpeg2_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1"
		mpeg2BT601 = "mpeg2_metadata=colour_primaries=6:transfer_characteristics=6:matrix_coefficients=6"
	)
	plain, err := twoParts("plain", mpeg2, "null", "", "")
	if err != nil {
		t.Fatal(err)
	}
	appear, err := twoParts("appear", mpeg2, "null", "", mpeg2BT709)
	if err != nil {
		t.Fatal(err)
	}
	accepted("colour description appearing", appear, plain, mpeg2, HWDecoderConfig{})
	for name, tc := range map[string]struct{ secondFilter, firstBSF, secondBSF, want string }{
		"matrix":       {"null", mpeg2BT601, mpeg2BT709, "matrix (smpte170m to bt709) mid-stream"},
		"picture size": {"scale=352:288", "", "", "picture size (320x240 to 352x288) mid-stream"},
		"pixel format": {"format=yuv422p", "", "", "pixel format"},
	} {
		source, err := twoParts(strings.ReplaceAll(name, " ", "_"), mpeg2, tc.secondFilter, tc.firstBSF, tc.secondBSF)
		if err != nil {
			t.Fatal(err)
		}
		refused(name, source, plain, tc.want)
	}
	// H.264: MPEG-2 has no range to declare, and VideoToolbox does not decode it
	x264 := []string{"-c:v", "libx264", "-qp", "10", "-g", "12", "-bf", "0"}
	h264Plain, err := twoParts("h264_plain", x264, "null", "", "")
	if err != nil {
		t.Skipf("can not make the H.264 clips (libx264 needed): %s", err)
	}
	h264FullRange, err := twoParts("h264_full_range", x264, "null", "", "h264_metadata=video_full_range_flag=1")
	if err != nil {
		t.Fatal(err)
	}
	refused("range", h264FullRange, h264Plain, "range (tv to pc) mid-stream")
	h264Appear, err := twoParts("h264_appear", x264, "null", "",
		"h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1:video_full_range_flag=0")
	if err != nil {
		t.Fatal(err)
	}
	if err = run("-hwaccel", "videotoolbox", "-hwaccel_output_format", "videotoolbox_vld", "-i", h264Appear, "-f", "null", "-"); err != nil {
		t.Skipf("VideoToolbox does not decode the H.264 clip here: %s", err)
	}
	// VideoToolbox's pictures are repacked (see softwarePixelFormat), which converted those after
	// the change when they were not relabelled first
	accepted("colour description appearing, H.264 decoded by VideoToolbox", h264Appear, h264Plain, x264, HWDecoderConfig{VideoToolboxDec: true})
}

// TestVMAFComputeReportPathEscaping scores for real, in a directory whose path holds every character
// FFREPORT's file value treats specially (: \ ' %, % template sequences) and a space, a source whose
// picture size changes mid-stream: the refusal can only come from ffmpeg's report, written where
// VMAFCompute reads it. Wrongly escaped, ffmpeg writes it under another name or not at all, the
// file read stays empty and the change goes through. On Windows every absolute path holds : and \,
// and a file name can hold neither (: is refused, \ separates): there the directory's name holds
// the others, and its path the two.
func TestVMAFComputeReportPathEscaping(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	clips := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	// frames 0 to 13 at 320x240, 14 to 37 at 352x288 (see TestVMAFComputePropertiesChange)
	twoParts := func(name, secondFilter string) string {
		var parts []string
		for i, part := range []struct{ source, filter string }{
			{"testsrc2=size=320x240:rate=24", "format=yuv420p"},
			{"testsrc=size=320x240:rate=24", "format=yuv420p," + secondFilter},
		} {
			parts = append(parts, filepath.Join(clips, fmt.Sprintf("%s_%d.ts", name, i)))
			run("-f", "lavfi", "-i", part.source, "-frames:v", strconv.Itoa(14+10*i), "-vf", part.filter+",setsar=1",
				"-c:v", "mpeg2video", "-q:v", "2", "-g", "12", "-bf", "0", parts[i])
		}
		path := filepath.Join(clips, name+".ts")
		run("-i", "concat:"+strings.Join(parts, "|"), "-map", "0:v:0", "-c", "copy", path)
		return path
	}
	plain := twoParts("plain", "null")
	resized := twoParts("resized", "scale=352:288")
	parent := t.TempDir()
	name := `a:b\c'd%e f%p%t%%g`
	if runtime.GOOS == "windows" {
		name = `c'd%e f%p%t%%g`
	}
	dir := filepath.Join(parent, name)
	if !strings.Contains(dir, ":") || !strings.Contains(dir, `\`) {
		t.Fatalf("the report directory %q does not hold both : and \\", dir)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	list := func(path string) []string {
		t.Helper()
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		return names
	}
	parentBefore, workDirBefore := list(parent), list(workDir)
	report, err := VMAFCompute(ctx, VMAFComputeConfig{
		ReferencePath:  resized,
		DistortedPath:  plain,
		InputFrameRate: "24",
		NbFrames:       38,
		ReportPath:     filepath.Join(dir, "report.json"),
		Model:          VMAFModelFHD,
		ModelCAMBI:     true,
		Measures:       VMAFMeasures{Fidelity: true},
	})
	if errors.Is(err, ErrVMAFModelUnavailable) {
		t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
	}
	const want = "the reference changes its picture size (320x240 to 352x288) mid-stream"
	if err == nil {
		t.Errorf("expected an error, got %d frames: ffmpeg's report was not read from %q", len(report.Frames), dir)
	} else if !strings.Contains(err.Error(), want) {
		t.Errorf("expected %q in the error, got %s", want, err)
	}
	for _, name := range list(dir) {
		if matched, _ := filepath.Match(vmafFramesLogFileMask, name); matched {
			t.Errorf("frames log left behind: %s", name)
		}
	}
	if after := list(parent); !slices.Equal(after, parentBefore) {
		t.Errorf("the parent directory held %q before the pass, %q after", parentBefore, after)
	}
	if after := list(workDir); !slices.Equal(after, workDirBefore) {
		t.Errorf("the working directory held %q before the pass, %q after", workDirBefore, after)
	}
}
