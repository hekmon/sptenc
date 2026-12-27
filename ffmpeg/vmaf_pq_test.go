package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The passes of PQ pictures: the banding read with the PQ transfer, never measured beside an HDR model.

// TestVMAFPassPQ checks what the two settings of a pass of PQ pictures ask libvmaf for, apart from
// each other: the banding feature reading with the PQ transfer and its own report key (bandingPQ),
// whatever the model; and an HDR model (hdrModel) never loaded beside the banding (validate), a pass
// asking both split into the scores then the banding, whatever transfer the banding reads with.
func TestVMAFPassPQ(t *testing.T) {
	var (
		fidelity        = VMAFMeasures{Fidelity: true}
		banding         = VMAFMeasures{Banding: true}
		fidelityBanding = VMAFMeasures{Fidelity: true, Banding: true}
		originalBanding = VMAFMeasures{Original: true, Banding: true}
		bothBanding     = VMAFMeasures{Fidelity: true, Original: true, Banding: true}
	)
	// a pass loading an HDR model and measuring the banding is refused, whichever model, score and
	// transfer the banding reads with
	for _, pass := range []vmafPass{
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, hdrModel: true, bandingPQ: true},
		{model: VMAFModelHDRUHD, modelCAMBI: true, measures: originalBanding, hdrModel: true, bandingPQ: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: bothBanding, hdrModel: true, bandingPQ: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, hdrModel: true},
		{model: VMAFModelV0FHD, measures: originalBanding, hdrModel: true, bandingPQ: true}, // a model without CAMBI, loaded as is
	} {
		err := pass.validate()
		if err == nil || !strings.Contains(err.Error(), "pass of its own") || !strings.Contains(err.Error(), string(pass.model)) {
			t.Errorf("%+v: want the refusal of an HDR model beside the banding, got %v", pass, err)
		}
	}
	// accepted: the banding alone, the scores alone, and both beside a model that converts nothing,
	// the banding read with the PQ transfer or not
	for _, pass := range []vmafPass{
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, hdrModel: true, bandingPQ: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, hdrModel: true, bandingPQ: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}, hdrModel: true, bandingPQ: true},
		{model: VMAFModelFHD, modelCAMBI: true, measures: fidelityBanding},
		{model: VMAFModelFHD, modelCAMBI: true, measures: fidelityBanding, bandingPQ: true},
	} {
		if err := pass.validate(); err != nil {
			t.Errorf("%+v: %s", pass, err)
		}
	}
	// the report key of the encode's CAMBI follows the transfer the feature reads
	// alone, not the model
	if key := (vmafPass{measures: banding, bandingPQ: true}).bandingEncodeKey(); key != "cambi_ceot_pq_hrs_1080_vlt_0.06" {
		t.Errorf("PQ banding key: got %q", key)
	}
	if key := (vmafPass{measures: banding}).bandingEncodeKey(); key != "cambi_hrs_1080_vlt_0.06" {
		t.Errorf("SDR banding key: got %q", key)
	}
	if key := (vmafPass{model: VMAFModelHDRFHD, measures: banding, hdrModel: true}).bandingEncodeKey(); key != "cambi_hrs_1080_vlt_0.06" {
		t.Errorf("banding key beside an HDR model, read with BT.1886's transfer: got %q", key)
	}
	// the split of a computation, on the HDR model alone
	for _, tc := range []struct {
		name   string
		pass   vmafPass
		passes []vmafPass
	}{
		{
			name: "fidelity and banding",
			pass: vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, hdrModel: true, bandingPQ: true},
			passes: []vmafPass{
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, hdrModel: true, bandingPQ: true},
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, hdrModel: true, bandingPQ: true},
			},
		},
		{
			name: "both scores and banding",
			pass: vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: bothBanding, hdrModel: true, bandingPQ: true},
			passes: []vmafPass{
				{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}, hdrModel: true, bandingPQ: true},
				{model: VMAFModelHDRUHD, modelCAMBI: true, measures: banding, hdrModel: true, bandingPQ: true},
			},
		},
		{
			name:   "fidelity alone",
			pass:   vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, hdrModel: true, bandingPQ: true},
			passes: []vmafPass{{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, hdrModel: true, bandingPQ: true}},
		},
		{
			name:   "banding alone",
			pass:   vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, hdrModel: true, bandingPQ: true},
			passes: []vmafPass{{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, hdrModel: true, bandingPQ: true}},
		},
		{
			name: "an HDR model, the banding read with BT.1886's transfer",
			pass: vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, hdrModel: true},
			passes: []vmafPass{
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, hdrModel: true},
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, hdrModel: true},
			},
		},
		{
			name:   "an SDR model, the banding read with the PQ transfer",
			pass:   vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: fidelityBanding, bandingPQ: true},
			passes: []vmafPass{{model: VMAFModelFHD, modelCAMBI: true, measures: fidelityBanding, bandingPQ: true}},
		},
	} {
		passes := tc.pass.split()
		if !slices.Equal(passes, tc.passes) {
			t.Errorf("%s: want passes %+v, got %+v", tc.name, tc.passes, passes)
		}
		for _, pass := range passes {
			if err := pass.validate(); err != nil {
				t.Errorf("%s: a pass of the split is refused: %s", tc.name, err)
			}
		}
	}
}

// pqScoresReportSample is the report of the scores pass of a PQ computation, three frames: the
// fidelity of an HDR model, whose own CAMBI reads the pictures with the PQ transfer.
const pqScoresReportSample = `{
  "version": "3.2.1",
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_ceot_pq_hrs_1080_cmxv_0_vlt_0.06": 0, "vmaf": 97.5}},
    {"frameNum": 1, "metrics": {"cambi_ceot_pq_hrs_1080_cmxv_0_vlt_0.06": 0, "vmaf": 96.25}},
    {"frameNum": 2, "metrics": {"cambi_ceot_pq_hrs_1080_cmxv_0_vlt_0.06": 0, "vmaf": 95.0}}
  ],
  "pooled_metrics": {
    "cambi_ceot_pq_hrs_1080_cmxv_0_vlt_0.06": {"min": 0, "max": 0, "mean": 0, "harmonic_mean": 0},
    "vmaf": {"min": 95.0, "max": 97.5, "mean": 96.25, "harmonic_mean": 96.2}
  }
}`

// pqBandingReportSample is the report of the banding pass of a PQ computation, three frames.
const pqBandingReportSample = `{
  "version": "3.2.1",
  "frames": [
    {"frameNum": 0, "metrics": {"cambi_ceot_pq_hrs_1080_vlt_0.06": 0.5, "cambi_source": 0.25, "cambi_full_reference": 0.25}},
    {"frameNum": 1, "metrics": {"cambi_ceot_pq_hrs_1080_vlt_0.06": 1.0, "cambi_source": 0.5, "cambi_full_reference": 0.5}},
    {"frameNum": 2, "metrics": {"cambi_ceot_pq_hrs_1080_vlt_0.06": 0.0, "cambi_source": 0.5, "cambi_full_reference": 0.0}}
  ],
  "pooled_metrics": {
    "cambi_ceot_pq_hrs_1080_vlt_0.06": {"min": 0, "max": 1.0, "mean": 0.5, "harmonic_mean": 0.1},
    "cambi_source": {"min": 0.25, "max": 0.5, "mean": 0.4166667, "harmonic_mean": 0.375},
    "cambi_full_reference": {"min": 0, "max": 0.5, "mean": 0.25, "harmonic_mean": 0.05}
  }
}`

// TestVMAFReportPQ checks the reading of the reports of a PQ computation: the banding on the key of
// the PQ transfer (the SDR key missing from them), the model's CAMBI told apart from the banding
// feature, and the merge of the two reports frame by frame, two reports of different lengths, or a
// banding report holding no banding, refused.
func TestVMAFReportPQ(t *testing.T) {
	scoresPass := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true, bandingPQ: true}
	bandingPass := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, hdrModel: true, bandingPQ: true}
	scores := decodeSample(t, pqScoresReportSample, scoresPass)
	banding := decodeSample(t, pqBandingReportSample, bandingPass)
	if !banding.HasBanding || banding.Frames[1].Banding != (VMAFBanding{Encode: 1, Source: 0.5, Added: 0.5}) ||
		banding.Pooled.Banding.Encode.Max != 1 || banding.Pooled.Banding.Added.Mean != 0.25 {
		t.Errorf("unexpected banding: %+v", banding)
	}
	// the feature's key is no CAMBI of a model, the model's own is
	if len(banding.modelCAMBIKeys) != 0 {
		t.Errorf("the PQ banding feature taken for a model's CAMBI: %v", banding.modelCAMBIKeys)
	}
	if want := []string{"cambi_ceot_pq_hrs_1080_cmxv_0_vlt_0.06"}; !slices.Equal(scores.modelCAMBIKeys, want) {
		t.Errorf("want the model's CAMBI keys %v, got %v", want, scores.modelCAMBIKeys)
	}
	// an SDR pass looks for the SDR key, which the report of a PQ one does not hold
	if _, err := decodeVMAFReport(strings.NewReader(pqBandingReportSample), vmafPass{measures: VMAFMeasures{Banding: true}}); err == nil ||
		!strings.Contains(err.Error(), bandingEncodeKey) {
		t.Errorf("want the SDR key missing, got %v", err)
	}
	merged, err := mergeVMAFReports(scores, banding)
	if err != nil {
		t.Fatal(err)
	}
	if !merged.HasFidelity || merged.HasOriginal || !merged.HasBanding || len(merged.Frames) != 3 {
		t.Fatalf("unexpected merged report: %+v", merged)
	}
	for i, frame := range merged.Frames {
		if frame.Fidelity != scores.Frames[i].Fidelity || frame.Banding != banding.Frames[i].Banding {
			t.Errorf("frame %d: want fidelity %v and banding %+v, got %+v", i, scores.Frames[i].Fidelity, banding.Frames[i].Banding, frame)
		}
	}
	if merged.Pooled.Fidelity != scores.Pooled.Fidelity || merged.Pooled.Banding != banding.Pooled.Banding {
		t.Errorf("unexpected pooled metrics: %+v", merged.Pooled)
	}
	if !slices.Equal(merged.modelCAMBIKeys, scores.modelCAMBIKeys) {
		t.Errorf("the merge lost the model's CAMBI keys: %v", merged.modelCAMBIKeys)
	}
	// the merge does not write into the report of the scores
	if scores.HasBanding || scores.Frames[1].Banding != (VMAFBanding{}) {
		t.Errorf("the merge changed the report of the scores: %+v", scores)
	}
	if summary, err := merged.Summary(VMAFScoreFidelity, true); err != nil || !summary.HasBanding || summary.Banding.AddedMax != 0.5 {
		t.Errorf("unexpected summary of the merge: %+v, %v", summary, err)
	}
	// a frame missing from either report
	short := banding
	short.Frames = banding.Frames[:2]
	if _, err := mergeVMAFReports(scores, short); err == nil || !strings.Contains(err.Error(), "3 frames") {
		t.Errorf("a banding report missing a frame: want a refusal, got %v", err)
	}
	short = scores
	short.Frames = scores.Frames[1:]
	if _, err := mergeVMAFReports(short, banding); err == nil || !strings.Contains(err.Error(), "2 frames") {
		t.Errorf("a scores report missing a frame: want a refusal, got %v", err)
	}
	// the report of the scores given as the banding
	if _, err := mergeVMAFReports(scores, scores); err == nil {
		t.Error("a banding report holding no banding should be refused")
	}
	if path := vmafHDRBandingReportPath("/tmp/seg_000001.mkv_vmaf.json"); path != "/tmp/seg_000001.mkv_vmaf_hdr_banding.json" {
		t.Errorf("unexpected banding report path %q", path)
	}
}

// TestVMAFColors checks the colours pictures are declared in for libvmaf: setparams in its order, a
// name that can not be handed to setparams refused, the three properties an HDR model needs
// required, the range of a probe's pictures limited when none is given, and a relabel declaring no
// range.
func TestVMAFColors(t *testing.T) {
	if got := VMAFHDRProbeColors.setparams(); got != "setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc" {
		t.Errorf("unexpected setparams %q", got)
	}
	if got := (VMAFColors{Transfer: "arib-std-b67"}).setparams(); got != "setparams=color_trc=arib-std-b67" {
		t.Errorf("unexpected setparams %q", got)
	}
	if got := (VMAFColors{}).setparams(); got != "" {
		t.Errorf("colours declaring nothing: unexpected setparams %q", got)
	}
	for _, colors := range []VMAFColors{
		{Primaries: "bt2020", Transfer: "smpte2084"},
		{Primaries: "bt2020", Matrix: "bt2020nc"},
		{Transfer: "smpte2084", Matrix: "bt2020nc"},
		{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc:x=1"},
		{Range: "tv,null", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
	} {
		if err := colors.complete("relabel"); err == nil {
			t.Errorf("%+v should be refused", colors)
		}
	}
	if err := (VMAFColors{Primaries: "smpte432", Transfer: "smpte2084", Matrix: "bt709"}).complete("relabel"); err != nil {
		t.Error(err)
	}
	if got := (VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}).probeTags(); got != VMAFHDRProbeColors {
		t.Errorf("want a probe declaring the limited range, got %+v", got)
	}
	if got := (VMAFColors{Range: "pc"}).probeTags(); got.Range != "pc" {
		t.Errorf("the range given should stay, got %+v", got)
	}
	relabel := VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	if got := relabel.colors(); got != (VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}) {
		t.Errorf("unexpected colours of a relabel: %+v", got)
	}
	if got := relabel.colors().setparams(); got != "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc" {
		t.Errorf("a relabel declares no range: unexpected setparams %q", got)
	}
}

// TestVMAFRelabel checks the relabel of each input of a computation: the source's primaries,
// transfer and matrix, each input keeping the range it declares, the limited range declared on an
// input declaring none unless a filter of the input declares its own.
func TestVMAFRelabel(t *testing.T) {
	relabel := VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	triple := relabel.colors()
	for _, tc := range []struct {
		name  string
		video *FFProbeBinaryStream
		input vmafInput
		want  VMAFColors
	}{
		{"declaring no range", &FFProbeBinaryStream{}, vmafInput{}, VMAFHDRProbeColors},
		{"declaring unknown", &FFProbeBinaryStream{ColorRange: "unknown"}, vmafInput{}, VMAFHDRProbeColors},
		{"declaring limited", &FFProbeBinaryStream{ColorRange: "tv"}, vmafInput{}, triple},
		{"declaring full", &FFProbeBinaryStream{ColorRange: "pc"}, vmafInput{}, triple},
		{"not probed", nil, vmafInput{}, triple},
		{"RGB converted", &FFProbeBinaryStream{}, vmafInput{rgbToYUV: YUVMatrixBT2020NC}, triple},
		{"colours converted", &FFProbeBinaryStream{}, vmafInput{color: "colorspace=all=bt2020"}, triple},
		{"chroma subsampled", &FFProbeBinaryStream{}, vmafInput{chroma: "scale=out_chroma_loc=left"}, triple},
		{"repacked", &FFProbeBinaryStream{}, vmafInput{repack: "format=pix_fmts=yuv420p10le"}, VMAFHDRProbeColors},
	} {
		if got := vmafRelabel(relabel, tc.video, tc.input); got != tc.want {
			t.Errorf("%s: want %+v, got %+v", tc.name, tc.want, got)
		}
	}
}

// TestVMAFCAMBIWindowAtDisplaySize checks the window of CAMBI on the pictures an HDR model scales to
// its display, where its CAMBI computes: the boundaries computed from cambiWindow, a 160-line picture
// fitting natively up to 1870 samples wide, the long side scaled rounded down and up, and a model
// sptenc does not know checked for both displays.
func TestVMAFCAMBIWindowAtDisplaySize(t *testing.T) {
	fhd := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true, bandingPQ: true}
	uhd := vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}, hdrModel: true, bandingPQ: true}
	unknown := vmafPass{model: "hdr_vmaf_v9", modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true}
	for _, tc := range []struct {
		name                        string
		pass                        vmafPass
		width, height               int
		displayWidth, displayHeight int // the pictures the model computes on, 0 when the error is the native one
		display                     int // the display of the error
		fits                        bool
	}{
		{"1080-line display, fits", fhd, 1740, 160, 0, 0, 0, true},
		{"1080-line display, refused", fhd, 1741, 160, 11751, 1080, 1080, false},
		{"1080-line display, portrait", fhd, 160, 1741, 1080, 11751, 1080, false},
		// 11750.4 samples: fits rounded down, not rounded up
		{"1080-line display, refused rounded up", fhd, 2448, 225, 11751, 1080, 1080, false},
		// 11750.6 samples: fits rounded down, not rounded to the nearest
		{"1080-line display, refused rounded to the nearest", fhd, 2361, 217, 11751, 1080, 1080, false},
		{"2160-line display, fits", uhd, 1720, 160, 0, 0, 0, true},
		{"2160-line display, refused", uhd, 1721, 160, 23233, 2160, 2160, false},
		{"natively refused first", fhd, 1920, 160, 0, 0, 0, false},
		{"a 1080p source", fhd, 1920, 1080, 0, 0, 0, true},
		{"a 320x192 clip", uhd, 320, 192, 0, 0, 0, true},
		// a model sptenc does not know: refused where the stricter of the two displays refuses
		{"unknown model, fits both displays", unknown, 1720, 160, 0, 0, 0, true},
		{"unknown model, refused at 2160 lines", unknown, 1721, 160, 23233, 2160, 2160, false},
		{"unknown model, refused at 1080 lines first", unknown, 1741, 160, 11751, 1080, 1080, false},
		// not checked at display size: an SDR model, the banding alone (no model loaded), a model
		// not known to feed on CAMBI, and a model not taken for an HDR one
		{"SDR model", vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 1741, 160, 0, 0, 0, true},
		{"banding alone", vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, hdrModel: true, bandingPQ: true}, 1741, 160, 0, 0, 0, true},
		{"model without CAMBI", vmafPass{model: VMAFModelHDRFHD, measures: VMAFMeasures{Original: true}, hdrModel: true, bandingPQ: true}, 1741, 160, 0, 0, 0, true},
		{"unknown model not taken for an HDR one", vmafPass{model: "hdr_vmaf_v9", modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 1741, 160, 0, 0, 0, true},
	} {
		err := tc.pass.cambiWindowErrors(tc.width, tc.height)
		if (err == nil) != tc.fits {
			t.Errorf("%s: fits %t, got %v", tc.name, tc.fits, err)
			continue
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrVMAFCAMBIWindow) {
			t.Errorf("%s: the error does not wrap ErrVMAFCAMBIWindow: %v", tc.name, err)
		}
		if tc.displayWidth == 0 {
			if strings.Contains(err.Error(), "display") {
				t.Errorf("%s: want the native refusal, got %v", tc.name, err)
			}
			continue
		}
		for _, figure := range []string{fmt.Sprintf("%dx%d pictures to %dx%d", tc.width, tc.height, tc.displayWidth, tc.displayHeight),
			fmt.Sprintf("%d-line display", tc.display), string(tc.pass.model)} {
			if !strings.Contains(err.Error(), figure) {
				t.Errorf("%s: %q missing from the error: %v", tc.name, figure, err)
			}
		}
		if known := tc.pass.model.displayHeight() != 0; known == strings.Contains(err.Error(), "does not know") {
			t.Errorf("%s: the error should say whether sptenc knows the model's display: %v", tc.name, err)
		}
	}
	// the boundaries, whichever way libvmaf rounds the long side
	for _, tc := range []struct {
		width, height int
		fits          bool
	}{{11750, 1080, true}, {11751, 1080, false}, {23224, 2160, true}, {23225, 2160, false}} {
		if _, _, _, fits := cambiWindow(tc.width, tc.height); fits != tc.fits {
			t.Errorf("%dx%d: want fits %t", tc.width, tc.height, tc.fits)
		}
	}
	// through VMAFProbe, before ffmpeg starts (one that does not exist): a model sptenc does not know,
	// told to be an HDR one, refused at 1721x160 with libvmaf's reason, which applies before CAMBI's
	// window could (see TestVMAFDisplayLimit)
	binary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = binary })
	FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	_, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: "hdr_vmaf_v9", ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		HDRModel: true, Width: 1721, Height: 160, Colors: VMAFHDRProbeColors, ReportDir: t.TempDir()})
	if !errors.Is(err, ErrVMAFDisplayLimit) || errors.Is(err, ErrVMAFCAMBIWindow) || !strings.Contains(err.Error(), "for a 1080-line display, over its limit of 4320") {
		t.Errorf("an HDR model sptenc does not know, at 1721x160: want libvmaf's limit at the 1080-line display, got %v", err)
	}
	// the sizes scaled to a display: one when whole, rounded down then up otherwise
	for _, tc := range []struct {
		width, height, display int
		sizes                  [][2]int
	}{
		{320, 192, 2160, [][2]int{{3600, 2160}}},
		{2448, 225, 1080, [][2]int{{11750, 1080}, {11751, 1080}}},
		{2361, 217, 1080, [][2]int{{11750, 1080}, {11751, 1080}}},
		{217, 2361, 1080, [][2]int{{1080, 11750}, {1080, 11751}}},
		{1741, 160, 1080, [][2]int{{11751, 1080}, {11752, 1080}}},
	} {
		if got := vmafDisplaySizes(tc.width, tc.height, tc.display); !slices.Equal(got, tc.sizes) {
			t.Errorf("%dx%d to a %d-line display: want %v, got %v", tc.width, tc.height, tc.display, tc.sizes, got)
		}
	}
}

// TestVMAFDisplayLimit checks libvmaf's refusal to scale pictures to the display of an HDR model past
// four display heights: the long side libvmaf printed on every size run (see vmafDisplayLimit), and
// the refusal of a pass loading an HDR model, which gives libvmaf's reason rather than CAMBI's window
// where both would refuse, before ffmpeg starts.
func TestVMAFDisplayLimit(t *testing.T) {
	// the long sides libvmaf printed (ffmpeg's master build of 2026-12, N-130592, libvmaf 159f2da),
	// and the sizes it scored, whose long side is computed
	for _, tc := range []struct {
		width, height, display, long int
	}{
		{1760, 160, 1080, 11880}, {1700, 160, 1080, 11476}, {1741, 160, 1080, 11746}, {700, 160, 1080, 4726},
		{642, 160, 1080, 4334}, {654, 160, 1080, 4414}, {645, 161, 1080, 4348}, {1000, 216, 1080, 5000},
		{4802, 1200, 1080, 4322}, {1200, 4802, 1080, 4322}, {9604, 2400, 1080, 4322},
		{642, 160, 2160, 8668}, {1700, 160, 2160, 22950}, {1000, 216, 2160, 10000}, {9602, 2400, 2160, 8642},
		// scored
		{640, 160, 1080, 4320}, {641, 160, 1080, 4320}, {4801, 1200, 1080, 4320}, {9602, 2400, 1080, 4320},
		{641, 160, 2160, 8640}, {576, 240, 2160, 5184},
	} {
		long, limit := vmafDisplayLimit(tc.width, tc.height, tc.display)
		if long != tc.long || limit != 4*tc.display {
			t.Errorf("%dx%d at %d lines: want a long side of %d and a limit of %d, got %d and %d", tc.width, tc.height, tc.display,
				tc.long, 4*tc.display, long, limit)
		}
	}
	fhd := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true, bandingPQ: true}
	uhd := vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}, hdrModel: true, bandingPQ: true}
	unknown := vmafPass{model: "hdr_vmaf_v9", modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true}
	for _, tc := range []struct {
		name          string
		pass          vmafPass
		width, height int
		want          string // in libvmaf's refusal, empty for none
		window        bool   // CAMBI's window refuses the pictures
	}{
		// CAMBI's window refuses them at the display, libvmaf before it
		{"1080-line display, the window's size", fhd, 1760, 160, "a long side of 11880 for the 1080-line display of the HDR model hdr_vmaf_v1.1.8_3d0h, over its limit of 4320", false},
		{"2160-line display, the window's size", uhd, 1721, 160, "a long side of 23220 for the 2160-line display of the HDR model hdr_vmaf_v1.1.8_1d5h_2160, over its limit of 8640", false},
		// CAMBI's window refuses them as they are, libvmaf before it
		{"natively refused by the window", fhd, 1920, 160, "a long side of 12960 for the 1080-line display", false},
		// CAMBI's window fits them, libvmaf refuses them
		{"1080-line display, the window fits", fhd, 1000, 216, "a long side of 5000 for the 1080-line display", false},
		{"2160-line display, the window fits", uhd, 1000, 216, "a long side of 10000 for the 2160-line display", false},
		{"portrait", fhd, 216, 1000, "a long side of 5000", false},
		{"unknown model", unknown, 1721, 160, "the HDR model hdr_vmaf_v9, whose display sptenc does not know, can not score 1721x160 pictures at any display of an HDR model: " +
			"libvmaf would scale them to a long side of 11610 for a 1080-line display, over its limit of 4320", false},
		// libvmaf takes them
		{"1080-line display, at the limit", fhd, 641, 160, "", false},
		{"2160-line display, at the limit", uhd, 641, 160, "", false},
		{"a 320x192 clip", uhd, 320, 192, "", false},
		{"2160-line display, refused", uhd, 9602, 2400, "a long side of 8642", false},
		// a model sptenc does not know is refused where every display refuses, the 1080-line one
		// taking 9602x2400
		{"unknown model, taken at one display", unknown, 9602, 2400, "", false},
		// no HDR model loaded: the SDR model, the banding alone, a model not taken for an HDR one;
		// what CAMBI's window says of them is the window's
		{"SDR model", vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 1920, 160, "", true},
		{"SDR model, taken", vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 700, 216, "", false},
		{"banding alone", vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, hdrModel: true, bandingPQ: true}, 1760, 160, "", false},
		{"unknown model not taken for an HDR one", vmafPass{model: "hdr_vmaf_v9", modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 1760, 160, "", false},
	} {
		err := tc.pass.pictureSizeErrors(tc.width, tc.height)
		switch {
		case tc.want != "":
			if !errors.Is(err, ErrVMAFDisplayLimit) || errors.Is(err, ErrVMAFCAMBIWindow) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %dx%d: want libvmaf's limit, %q, got %v", tc.name, tc.width, tc.height, tc.want, err)
			}
		case tc.window:
			if !errors.Is(err, ErrVMAFCAMBIWindow) || errors.Is(err, ErrVMAFDisplayLimit) {
				t.Errorf("%s, %dx%d: want CAMBI's window, got %v", tc.name, tc.width, tc.height, err)
			}
		case err != nil:
			t.Errorf("%s, %dx%d: want no refusal, got %v", tc.name, tc.width, tc.height, err)
		}
	}
	// through VMAFProbe and VMAFCompute, before ffmpeg starts (one that does not exist)
	binary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = binary })
	FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	_, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		Width: 1760, Height: 160, Colors: VMAFHDRProbeColors, ReportDir: t.TempDir()})
	if !errors.Is(err, ErrVMAFDisplayLimit) || errors.Is(err, ErrVMAFCAMBIWindow) {
		t.Errorf("VMAFProbe of 1760x160 with %s: want libvmaf's limit, got %v", VMAFModelHDRFHD, err)
	}
}

// TestVMAFDisplayLimitAgainstLibvmaf runs libvmaf on pictures of sizes around its limit, each probe
// going past sptenc's own refusal (runVMAFProbe): libvmaf scores the sizes vmafDisplayLimit takes and
// refuses the others, the refusal read from its line (ErrVMAFDisplayLimit) holding the long side
// vmafDisplayLimit computes. Skipped without an ffmpeg running the HDR models.
func TestVMAFDisplayLimitAgainstLibvmaf(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, model := range VMAFHDRModels {
		pass := vmafPass{model: model, modelCAMBI: true, measures: VMAFMeasures{Original: true}, hdrModel: true}
		for _, size := range [][2]int{{640, 160}, {641, 160}, {642, 160}, {645, 161}, {700, 160}, {1000, 216}, {576, 240}, {1760, 160}} {
			long, limit := vmafDisplayLimit(size[0], size[1], model.displayHeight())
			_, err := runVMAFProbe(ctx, vmafProbePictures(size[0], size[1]), pass, VMAFHDRProbeColors, dir, nil)
			switch {
			case long <= limit && err != nil:
				t.Errorf("%s, %dx%d: a long side of %d, want it scored, got %v", model, size[0], size[1], long, err)
			case long > limit && (!errors.Is(err, ErrVMAFDisplayLimit) || !strings.Contains(err.Error(), fmt.Sprintf("long side of %d, over the limit of %d", long, limit))):
				t.Errorf("%s, %dx%d: a long side of %d, want libvmaf's refusal saying so, got %v", model, size[0], size[1], long, err)
			}
		}
	}
}

// The whole error outputs of ffmpeg's master build of 2026-12 (N-130592) and of 9.0.2, written by the
// probe of hdr_vmaf_v1.1.8_3d0h on testsrc2 pictures of 1920x1080, given to fakeFFmpegFail, but
// where said otherwise.
const (
	// 9.0.2, whose libvmaf has no HDR model
	hdrUnavailableOutput = "[Parsed_libvmaf_3 @ 0x634015426540] could not load libvmaf model with version: hdr_vmaf_v1.1.8_3d0h\n" +
		"[AVFilterGraph @ 0x634015424b40] Error initializing filters\n" +
		"Error : Invalid argument\n"
	// the master build, pictures declaring no colours
	hdrUntaggedOutput = "libvmaf ERROR the model requires source colorimetry, but the reference picture has unspecified: range primaries trc matrix. " +
		"Set --color_range_ref, --color_primaries_ref, --color_trc_ref and --color_matrix_ref (--color_*_dist for the distorted input) on the CLI, or VmafPicture.color in the library.\n" +
		"[Parsed_libvmaf_2 @ 0x713aa0003840] problem during vmaf_read_pictures.\n" +
		"[fc#0 @ 0x5f0861affc40] Error while filtering: Invalid argument\n" +
		"libvmaf ERROR vmaf_predict_score_at_index(): no feature 'cambi_ceot_pq_hrs_1080_cmxv_17_vlt_0.06' at index 0\n" +
		"[Parsed_libvmaf_2 @ 0x713aa0003840] problem getting pooled vmaf score.\n" +
		"[fc#0 @ 0x5f0861affc40] Task finished with error: Invalid argument\n" +
		"[vost#0:0/wrapped_avframe @ 0x5f0861b09b00] [enc:wrapped_avframe @ 0x5f0861b09f00] Could not open encoder before EOF\n" +
		"[vost#0:0/wrapped_avframe @ 0x5f0861b09b00] Task finished with error: Invalid argument\n" +
		"[fc#0 @ 0x5f0861affc40] Terminating thread with error: Invalid argument\n" +
		"[vost#0:0/wrapped_avframe @ 0x5f0861b09b00] Terminating thread with error: Invalid argument\n" +
		"[out#0/null @ 0x5f0861b09740] Nothing was written into output file, because at least one of its streams received no packets.\n"
	// the master build, pictures declaring the smpte431 primaries
	hdrPrimariesOutput = "libvmaf ERROR the model requires source colorimetry, but the reference picture has unspecified: primaries. " +
		"Set --color_range_ref, --color_primaries_ref, --color_trc_ref and --color_matrix_ref (--color_*_dist for the distorted input) on the CLI, or VmafPicture.color in the library.\n" +
		"[Parsed_libvmaf_3 @ 0x769604003f40] problem during vmaf_read_pictures.\n" +
		"[fc#0 @ 0x592f707b0b80] Error while filtering: Invalid argument\n" +
		"libvmaf ERROR vmaf_predict_score_at_index(): no feature 'cambi_ceot_pq_hrs_1080_cmxv_17_vlt_0.06' at index 0\n" +
		"[Parsed_libvmaf_3 @ 0x769604003f40] problem getting pooled vmaf score.\n" +
		"[fc#0 @ 0x592f707b0b80] Task finished with error: Invalid argument\n" +
		"[fc#0 @ 0x592f707b0b80] Terminating thread with error: Invalid argument\n" +
		"[vost#0:0/wrapped_avframe @ 0x592f707bb000] [enc:wrapped_avframe @ 0x592f707bb440] Could not open encoder before EOF\n" +
		"[vost#0:0/wrapped_avframe @ 0x592f707bb000] Task finished with error: Invalid argument\n" +
		"[vost#0:0/wrapped_avframe @ 0x592f707bb000] Terminating thread with error: Invalid argument\n" +
		"[out#0/null @ 0x592f707b1cc0] Nothing was written into output file, because at least one of its streams received no packets.\n"
	// libvmaf's line read in its master (picture.c), not run: the rest is the master build's output
	// of the pictures declaring no colours
	hdrWithoutZimgOutput = "libvmaf ERROR libvmaf was built without zimg support (configure with -Denable_zimg=true)\n" +
		"[Parsed_libvmaf_2 @ 0x713aa0003840] problem during vmaf_read_pictures.\n" +
		"[fc#0 @ 0x5f0861affc40] Error while filtering: Invalid argument\n" +
		"[out#0/null @ 0x5f0861b09740] Nothing was written into output file, because at least one of its streams received no packets.\n"
	// the master build, a model option libvmaf refuses (cambi.cambi_max_val=foo): no line of
	// libvmaf's
	hdrOptionOutput = "[Parsed_libvmaf_3 @ 0x56e1c7c3c8c0] problem during vmaf_use_features_from_model\n" +
		"[AVFilterGraph @ 0x56e1c7c3b580] Error initializing filters\n" +
		"Error : Invalid argument\n"
	// written for the test: a line of libvmaf's that is none of the above, before the master build's
	// lines of a failed pass
	hdrOtherOutput = "[Parsed_libvmaf_2 @ 0x713aa0003840] problem during vmaf_read_pictures.\n" +
		"libvmaf ERROR an error of libvmaf's\n" +
		"[fc#0 @ 0x5f0861affc40] Error while filtering: Invalid argument\n" +
		"libvmaf ERROR vmaf_predict_score_at_index(): no feature 'cambi_ceot_pq_hrs_1080_cmxv_17_vlt_0.06' at index 0\n" +
		"[out#0/null @ 0x5f0861b09740] Nothing was written into output file, because at least one of its streams received no packets.\n"
)

// TestVMAFHDRModelError checks what a failed probe of an HDR model is said to be, from ffmpeg's
// error output (a fake ffmpeg printing the whole outputs of the real ones and exiting with their
// status): the model unknown to libvmaf, the colours not passed to libvmaf, a value libvmaf does not
// take, libvmaf built without zimg, and anything else, by libvmaf's first error line, or ffmpeg's
// first line when libvmaf printed none. The sentence names no model: the caller does. Said of the
// pictures of a file the vmaf command compares (VMAFHDRFileError), the values refused are the ones
// that file declares, and what the HDR models need is said of HDR and SDR files, where
// VMAFHDRModelError says it of sources; the other sentences are the same.
func TestVMAFHDRModelError(t *testing.T) {
	smpte431 := VMAFColors{Range: "tv", Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}
	for _, tc := range []struct {
		name     string
		output   string
		colors   VMAFColors
		sentinel error
		sentence string
		file     string // said by VMAFHDRFileError of the distorted video, when it says other than sentence
	}{
		{"model unknown", hdrUnavailableOutput, VMAFHDRProbeColors, ErrVMAFModelUnavailable,
			"this ffmpeg's libvmaf has no HDR model: HDR sources need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR sources work with this ffmpeg",
			"this ffmpeg's libvmaf has no HDR model: HDR files need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR files work with this ffmpeg"},
		{"colours not passed", hdrUntaggedOutput, VMAFHDRProbeColors, ErrVMAFColorimetry,
			"this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf: HDR sources need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR sources work with this ffmpeg",
			"this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf: HDR files need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR files work with this ffmpeg"},
		{"primaries not taken", hdrPrimariesOutput, smpte431, ErrVMAFColorimetry,
			"libvmaf does not take this source's primaries (smpte431), which the HDR model converts its pictures from",
			"libvmaf does not take the primaries (smpte431) the distorted video declares, which the HDR model converts its pictures from"},
		{"without zimg", hdrWithoutZimgOutput, VMAFHDRProbeColors, ErrVMAFWithoutZimg,
			"this ffmpeg's libvmaf was built without zimg, which the HDR models need", ""},
		{"a model option refused", hdrOptionOutput, VMAFHDRProbeColors, nil,
			"libvmaf can not run the HDR model: [Parsed_libvmaf_3 @ 0x56e1c7c3c8c0] problem during vmaf_use_features_from_model", ""},
		{"anything else", hdrOtherOutput, VMAFHDRProbeColors, nil,
			"libvmaf can not run the HDR model: libvmaf ERROR an error of libvmaf's", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFFmpeg(t, fakeFFmpegFail, "")
			t.Setenv(fakeFFmpegStderrEnv, tc.output)
			_, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
				Width: 320, Height: 192, Colors: tc.colors, ReportDir: t.TempDir()})
			if err == nil {
				t.Fatal("the probe should fail")
			}
			for _, sentinel := range []error{ErrVMAFModelUnavailable, ErrVMAFColorimetry, ErrVMAFWithoutZimg} {
				if errors.Is(err, sentinel) != (sentinel == tc.sentinel) {
					t.Errorf("errors.Is(%v): want %t, got %v", sentinel, sentinel == tc.sentinel, err)
				}
			}
			explained := VMAFHDRModelError(tc.colors.probeTags(), err)
			if explained.Error() != tc.sentence {
				t.Errorf("want\n%s\ngot\n%s", tc.sentence, explained)
			}
			if !errors.Is(explained, err) {
				t.Errorf("the explanation does not wrap the probe's error: %v", explained)
			}
			file := tc.file
			if file == "" {
				file = tc.sentence
			}
			if explained := VMAFHDRFileError("the distorted video", tc.colors.probeTags(), err); explained.Error() != file || !errors.Is(explained, err) {
				t.Errorf("said of a file: want\n%s\ngot\n%s, wrapping the probe's error: %t", file, explained, errors.Is(explained, err))
			}
		})
	}
	// what libvmaf names of the colours
	refusal := vmafColorimetryRefusal(hdrUntaggedOutput)
	if refusal == nil || refusal.Picture != "reference" || !slices.Equal(refusal.Unspecified, []string{"range", "primaries", "trc", "matrix"}) {
		t.Errorf("unexpected refusal %+v", refusal)
	}
	if refusal := vmafColorimetryRefusal(hdrPrimariesOutput); refusal == nil || !slices.Equal(refusal.Unspecified, []string{"primaries"}) {
		t.Errorf("unexpected refusal %+v", refusal)
	}
	if refusal := vmafColorimetryRefusal(hdrOtherOutput); refusal != nil {
		t.Errorf("no refusal of the colours in %q, got %+v", hdrOtherOutput, refusal)
	}
}

// TestVMAFComputePQPasses checks the passes of a computation asked for a score and the banding,
// through a fake ffmpeg: with an HDR model, the scores with the model then the banding alone, read
// with the PQ transfer, each input relabelled with the source's colours, the second report written
// apart, the two merged, and the progress of each pass reported from its first frame; with an HDR
// model and the banding read with BT.1886's transfer, the same two passes, the banding without the PQ
// transfer; with an SDR model and the banding read with the PQ transfer, one pass, its matrix
// relabelled unspecified.
func TestVMAFComputePQPasses(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{fakePassesScores: pqScoresReportSample, fakePassesBanding: pqBandingReportSample} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	useFakeFFmpeg(t, fakeFFmpegPasses, dir)
	var frames []int
	var commands []string
	reportPath := filepath.Join(dir, "seg_000001.mkv_vmaf.json")
	report, err := VMAFCompute(context.Background(), VMAFComputeConfig{
		// files that do not exist: nothing is probed of them, the fake reads nothing
		ReferencePath: filepath.Join(dir, "reference.mkv"), DistortedPath: filepath.Join(dir, "distorted.mkv"),
		InputFrameRate: "24", NbFrames: fakePassesFrames, ReportPath: reportPath,
		Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true, Banding: true},
		HDRModel: true, BandingPQ: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
		Debug:             func(msg string) { commands = append(commands, msg) },
		FFMPEGStatsReport: func(stats ProgressStats) { frames = append(frames, stats.CurrentFrame) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{1, 2, 3, 1, 2, 3}; !slices.Equal(frames, want) {
		t.Errorf("want the progress %v, got %v", want, frames)
	}
	if len(commands) != 2 {
		t.Fatalf("want two passes, got %d:\n%s", len(commands), strings.Join(commands, "\n"))
	}
	graphs, err := os.ReadFile(filepath.Join(dir, fakePassesGraphs))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(graphs)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want two filter graphs, got:\n%s", graphs)
	}
	relabel := "setparams=colorspace=unknown,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[distorted]"
	for i, want := range []string{
		`libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=` + adaptVMAFPath(reportPath) + ":",
		`libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=pq:log_fmt=json:log_path=` +
			adaptVMAFPath(vmafHDRBandingReportPath(reportPath)) + ":",
	} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], relabel) || !strings.Contains(lines[i], strings.Replace(relabel, "distorted", "reference", 1)) {
			t.Errorf("pass %d: want %s and the relabel of both inputs, got\n%s", i+1, want, lines[i])
		}
	}
	for _, path := range []string{reportPath, vmafHDRBandingReportPath(reportPath)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("a report is missing: %s", err)
		}
	}
	if !report.HasFidelity || !report.HasBanding || len(report.Frames) != 3 ||
		report.Frames[1].Fidelity != 96.25 || report.Frames[1].Banding != (VMAFBanding{Encode: 1, Source: 0.5, Added: 0.5}) ||
		report.Pooled.Banding.Added.Max != 0.5 {
		t.Errorf("unexpected report: %+v", report)
	}
	// a computation of the scores alone is one pass; the relabel is required
	commands, frames = nil, nil
	if err := os.Remove(filepath.Join(dir, fakePassesGraphs)); err != nil {
		t.Fatal(err)
	}
	if _, err := VMAFCompute(context.Background(), VMAFComputeConfig{
		ReferencePath: filepath.Join(dir, "reference.mkv"), DistortedPath: filepath.Join(dir, "distorted.mkv"),
		InputFrameRate: "24", NbFrames: fakePassesFrames, ReportPath: reportPath,
		Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		HDRModel: true, BandingPQ: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
		Debug: func(msg string) { commands = append(commands, msg) },
	}); err != nil || len(commands) != 1 {
		t.Errorf("the scores alone: want one pass, got %d (%v)", len(commands), err)
	}
	if _, err := VMAFCompute(context.Background(), VMAFComputeConfig{
		ReferencePath: filepath.Join(dir, "reference.mkv"), DistortedPath: filepath.Join(dir, "distorted.mkv"),
		InputFrameRate: "24", NbFrames: fakePassesFrames, ReportPath: reportPath,
		Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		HDRModel: true, BandingPQ: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084"},
	}); err == nil || !strings.Contains(err.Error(), "relabel") {
		t.Errorf("a relabel without a matrix: want a refusal, got %v", err)
	}
	// each setting apart: an HDR model with the banding read with BT.1886's transfer, then an SDR
	// model with the banding read with the PQ transfer
	for _, tc := range []struct {
		name     string
		config   VMAFComputeConfig
		graphs   []string
		absent   string
		relabels bool
	}{
		{
			name: "an HDR model, the banding read with BT.1886's transfer",
			config: VMAFComputeConfig{Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true, Banding: true},
				HDRModel: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
			graphs: []string{
				`libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=` + adaptVMAFPath(reportPath) + ":",
				`libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=` +
					adaptVMAFPath(vmafHDRBandingReportPath(reportPath)) + ":",
			},
			absent:   "cambi_eotf",
			relabels: true,
		},
		{
			name: "an SDR model, the banding read with the PQ transfer",
			config: VMAFComputeConfig{Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true, Banding: true},
				BandingPQ: true},
			graphs: []string{
				`libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=pq:log_fmt=json:log_path=` +
					adaptVMAFPath(reportPath) + ":",
			},
			absent: "color_primaries",
		},
	} {
		if err := os.Remove(filepath.Join(dir, fakePassesGraphs)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		config := tc.config
		config.ReferencePath, config.DistortedPath = filepath.Join(dir, "reference.mkv"), filepath.Join(dir, "distorted.mkv")
		config.InputFrameRate, config.NbFrames, config.ReportPath = "24", fakePassesFrames, reportPath
		// the reports of the fake hold the PQ key of the banding, and the scores alone: the second
		// pass of the first case is read on the key of BT.1886's transfer, the one pass of the second
		// on the banding, so both fail once their graphs are written
		if _, err := VMAFCompute(context.Background(), config); err == nil || !strings.Contains(err.Error(), "cambi_hrs_1080_vlt_0.06") &&
			len(tc.graphs) == 2 {
			t.Errorf("%s: want the report read on the key of BT.1886's transfer, got %v", tc.name, err)
		}
		graphs, err := os.ReadFile(filepath.Join(dir, fakePassesGraphs))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(graphs)), "\n")
		if len(lines) != len(tc.graphs) {
			t.Errorf("%s: want %d passes, got:\n%s", tc.name, len(tc.graphs), graphs)
			continue
		}
		for i, want := range tc.graphs {
			if !strings.Contains(lines[i], want) || strings.Contains(lines[i], tc.absent) ||
				strings.Contains(lines[i], relabel) != tc.relabels {
				t.Errorf("%s, pass %d: want %s, without %s, relabelled %t, got\n%s", tc.name, i+1, want, tc.absent, tc.relabels, lines[i])
			}
		}
	}
}

/*
 * Against the real ffmpeg
 */

// hdrBuild is what the ffmpeg of the tests does with the HDR models: it runs them, or it can not and
// sptenc must say why (refusal, the start of its sentence, and cause, the error it wraps).
type hdrBuild struct {
	runs    bool
	refusal string
	cause   error
}

// hdrModels tells which build the ffmpeg of the tests is, skipping the test when ffmpeg or ffprobe is
// missing: one running the HDR models, one whose libvmaf has none (9.0.2, as every tagged release of
// libvmaf), or one whose libvmaf filter does not pass the frames' colours to a libvmaf having them
// (gyan.dev's 9.1). Any other answer fails the test.
//
// The command is the test's own, two synthetic frames declared HDR10 right before libvmaf, and none of
// sptenc's code builds it: sptenc losing the colours of its passes fails the tests on a build that runs
// the models, and is not taken for a build that does not.
func hdrModels(t *testing.T) hdrBuild {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-nostdin", "-nostats", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24",
		"-frames:v", "2", "-filter_complex", "format=yuv420p10le,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,"+
			"split[distorted][reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h", "-f", "null", "-").CombinedOutput()
	switch {
	case err == nil && strings.Contains(string(output), "VMAF score: "):
		return hdrBuild{runs: true}
	case err != nil && strings.Contains(string(output), "could not load libvmaf model with version: hdr_vmaf_v1.1.8_3d0h"):
		return hdrBuild{refusal: "this ffmpeg's libvmaf has no HDR model", cause: ErrVMAFModelUnavailable}
	case err != nil && strings.Contains(string(output), "has unspecified: range primaries trc matrix"):
		return hdrBuild{refusal: "this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf", cause: ErrVMAFColorimetry}
	}
	t.Fatalf("%s neither runs an HDR model nor refuses it in a way known here (%v):\n%s", FFMPEGBinary, err, output)
	return hdrBuild{}
}

// needsHDRModels skips the test where ffmpeg can not run the HDR models (see hdrModels), saying why.
func needsHDRModels(t *testing.T) {
	t.Helper()
	if build := hdrModels(t); !build.runs {
		t.Skipf("no score of an HDR model: %s", build.refusal)
	}
}

// TestVMAFProbeHDRModels checks that sptenc's probe of an HDR model gives the answer of the ffmpeg it
// runs: every HDR model sptenc selects scores pictures declaring PQ's colours where the build runs
// them, and is refused elsewhere, with the reason fitting the build.
func TestVMAFProbeHDRModels(t *testing.T) {
	build := hdrModels(t)
	for _, model := range VMAFHDRModels {
		_, err := VMAFProbe(t.Context(), VMAFProbeConfig{Model: model, Measures: VMAFMeasures{Original: true},
			Width: 320, Height: 192, Colors: VMAFHDRProbeColors, ReportDir: t.TempDir()})
		switch {
		case build.runs && err != nil:
			t.Errorf("%s: ffmpeg runs the HDR models, want it scored, got %v", model, VMAFHDRModelError(VMAFHDRProbeColors, err))
		case !build.runs && (!errors.Is(err, build.cause) || !strings.HasPrefix(VMAFHDRModelError(VMAFHDRProbeColors, err).Error(), build.refusal+": ")):
			t.Errorf("%s: want it refused saying %q, got %v", model, build.refusal, err)
		}
	}
}

// pqClip writes a clip of 6 frames of 320x192, FFV1 10 bits, declaring BT.2020's primaries and
// matrix, the PQ transfer and the limited range, through filters (testsrc2 then the filters
// given, empty for none) and declaring primaries over the pictures.
func pqClip(t *testing.T, ctx context.Context, path, filters, primaries string) {
	t.Helper()
	graph := "format=yuv420p10le"
	if filters != "" {
		graph += "," + filters
	}
	graph += ",setparams=range=tv:color_primaries=" + primaries + ":color_trc=smpte2084:colorspace=bt2020nc"
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=0.25", "-vf", graph, "-c:v", "ffv1", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", path, err, output)
	}
	if video := probeVideo(t, ctx, path); video.ColorPrimaries != primaries || video.ColorTransfer != "smpte2084" ||
		video.ColorSpace != "bt2020nc" || video.ColorRange != "tv" {
		t.Fatalf("%s does not declare its colours: %+v", path, video)
	}
}

// TestVMAFComputePQ runs the two passes of a PQ computation for real: a PQ clip against itself with
// hdr_vmaf_v1.1.8_1d5h_2160 scores 100 on every frame, and its banding, read with the PQ transfer in
// a pass of its own, adds nothing, the three banding keys read from that pass's report.
func TestVMAFComputePQ(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	clip := filepath.Join(dir, "pq.mkv")
	pqClip(t, ctx, clip, "", "bt2020")
	var commands []string
	reportPath := filepath.Join(dir, "pq_vmaf.json")
	report, err := VMAFCompute(ctx, VMAFComputeConfig{
		ReferencePath: clip, DistortedPath: clip, InputFrameRate: "24", NbFrames: 6, ReportPath: reportPath,
		Model: VMAFModelHDRUHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true, Banding: true},
		HDRModel: true, BandingPQ: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
		Debug: func(msg string) { commands = append(commands, msg) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || strings.Contains(commands[0], "cambi_eotf") || !strings.Contains(commands[1], "libvmaf=model=:feature=") ||
		!strings.Contains(commands[1], "cambi_eotf=pq") {
		t.Errorf("want the scores then the banding alone, got:\n%s", strings.Join(commands, "\n"))
	}
	if !report.HasFidelity || !report.HasBanding || len(report.Frames) != 6 {
		t.Fatalf("unexpected report: %+v", report)
	}
	for i, frame := range report.Frames {
		if frame.Fidelity != 100 || frame.Banding.Added != 0 || frame.Banding.Encode != frame.Banding.Source {
			t.Errorf("frame %d: want 100 and no banding added, got %+v", i, frame)
		}
	}
	if _, err := os.Stat(vmafHDRBandingReportPath(reportPath)); err != nil {
		t.Errorf("the report of the banding pass is missing: %s", err)
	}
}

// TestVMAFComputePQRelabel checks that a PQ computation scores the pictures, not their labels: an
// encode declaring BT.709's primaries over the pictures of a PQ source scores, relabelled with the
// source's colours, as the same encode declaring the source's primaries, frame by frame, where
// libvmaf converts each picture from what it declares.
func TestVMAFComputePQRelabel(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mkv")
	pqClip(t, ctx, source, "", "bt2020")
	scores := map[string][]float64{}
	for _, primaries := range []string{"bt2020", "bt709"} {
		encode := filepath.Join(dir, "encode_"+primaries+".mkv")
		pqClip(t, ctx, encode, "gblur=sigma=0.3", primaries)
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: source, DistortedPath: encode, InputFrameRate: "24", NbFrames: 6,
			ReportPath: filepath.Join(dir, primaries+"_vmaf.json"),
			Model:      VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
			HDRModel: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range report.Frames {
			scores[primaries] = append(scores[primaries], frame.Fidelity)
		}
	}
	if !slices.Equal(scores["bt2020"], scores["bt709"]) {
		t.Errorf("the labels changed the scores: %v declaring the source's primaries, %v declaring BT.709's", scores["bt2020"], scores["bt709"])
	}
	// a blur the model sees, not one that takes every frame to 0 (gblur sigma 1.5 did)
	if slices.Max(scores["bt2020"]) >= 100 || slices.Min(scores["bt2020"]) < 50 {
		t.Errorf("the blurred encode should score between 50 and 100: %v", scores["bt2020"])
	}
}

// TestVMAFComputePQFullRangeMaster checks that each input of a computation is read in its own range:
// a full range PQ source against its master, which is limited range (see FFV1VideoMaster), scores 100
// on every frame with hdr_vmaf_v1.1.8_3d0h, the two relabelled with the source's primaries, transfer
// and matrix alone, as the final VMAF of an encode scores its encodes against the source.
func TestVMAFComputePQFullRangeMaster(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=0.25",
		"-vf", "scale=out_range=pc:out_color_matrix=bt2020nc,format=yuv420p10le,setparams=range=pc:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc",
		"-color_range", "pc", "-c:v", "ffv1", source).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", source, err, output)
	}
	if video := probeVideo(t, ctx, source); video.ColorRange != "pc" || video.ColorTransfer != "smpte2084" {
		t.Fatalf("the source does not declare the full range and PQ: %+v", video)
	}
	master := filepath.Join(dir, "master.mkv")
	if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master}); err != nil {
		t.Fatal(err)
	}
	if video := probeVideo(t, ctx, master); video.ColorRange != "tv" {
		t.Fatalf("the master should be limited range: %+v", video)
	}
	report, err := VMAFCompute(ctx, VMAFComputeConfig{
		ReferencePath: source, DistortedPath: master, InputFrameRate: "24", NbFrames: 6,
		ReportPath: filepath.Join(dir, "master_vmaf.json"),
		Model:      VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		HDRModel: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Frames) != 6 {
		t.Fatalf("want 6 frames, got %d", len(report.Frames))
	}
	for i, frame := range report.Frames {
		if frame.Fidelity != 100 {
			t.Errorf("frame %d: want 100, got %v", i, frame.Fidelity)
		}
	}
}

// TestVMAFComputePQDistortedRelabel checks that the distorted video of a computation declares its own
// relabel when given one (see VMAFComputeConfig.DistortedRelabel): a PQ clip against the very same
// pictures declaring the smpte432 primaries scores 100 on every frame with hdr_vmaf_v1.1.8_3d0h, both
// relabelled with the source's colours, and below 100 on every frame with the distorted video
// relabelled with its own primaries, libvmaf converting each from what it declares; a relabel of the
// distorted video declaring no matrix is refused before ffmpeg starts.
func TestVMAFComputePQDistortedRelabel(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	source, labelled := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "smpte432.mkv")
	pqClip(t, ctx, source, "", "bt2020")
	pqClip(t, ctx, labelled, "", "smpte432")
	compute := func(name string, distorted VMAFRelabel) (VMAFReport, error) {
		return VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: source, DistortedPath: labelled, InputFrameRate: "24", NbFrames: 6,
			ReportPath: filepath.Join(dir, name+"_vmaf.json"),
			Model:      VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
			HDRModel: true, Relabel: VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
			DistortedRelabel: distorted,
		})
	}
	same, err := compute("same", VMAFRelabel{})
	if err != nil {
		t.Fatal(err)
	}
	own, err := compute("own", VMAFRelabel{Primaries: "smpte432", Transfer: "smpte2084", Matrix: "bt2020nc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(same.Frames) != 6 || len(own.Frames) != 6 {
		t.Fatalf("want 6 frames, got %d and %d", len(same.Frames), len(own.Frames))
	}
	for i := range same.Frames {
		if same.Frames[i].Fidelity != 100 || own.Frames[i].Fidelity >= 100 {
			t.Errorf("frame %d: want 100 under the source's colours and below under its own, got %v and %v", i,
				same.Frames[i].Fidelity, own.Frames[i].Fidelity)
		}
	}
	binary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = binary })
	FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	if _, err := compute("incomplete", VMAFRelabel{Primaries: "smpte432", Transfer: "smpte2084"}); err == nil ||
		!strings.Contains(err.Error(), "the relabel of the distorted video of a pass loading an HDR model must declare") {
		t.Errorf("want the relabel of the distorted video declaring no matrix refused before ffmpeg starts, got %v", err)
	}
}

// TestVMAFProbePQ runs the probes of an HDR model for real on pictures declaring colours: the
// primaries libvmaf takes scored, smpte431 refused for what it is, and both HDR models found to feed
// on CAMBI and to take its clip.
func TestVMAFProbePQ(t *testing.T) {
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, primaries := range []string{"bt2020", "bt709", "smpte432"} {
		colors := VMAFColors{Primaries: primaries, Transfer: "smpte2084", Matrix: "bt2020nc"}
		if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
			Width: 320, Height: 192, Colors: colors, ReportDir: dir}); err != nil {
			t.Errorf("primaries %s: %s", primaries, err)
		}
	}
	smpte431 := VMAFColors{Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}
	_, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
		Width: 320, Height: 192, Colors: smpte431, ReportDir: dir})
	if !errors.Is(err, ErrVMAFColorimetry) {
		t.Fatalf("primaries smpte431: want ErrVMAFColorimetry, got %v", err)
	}
	if want := "libvmaf does not take this source's primaries (smpte431), which the HDR model converts its pictures from"; VMAFHDRModelError(smpte431.probeTags(), err).Error() != want {
		t.Errorf("want\n%s\ngot\n%s", want, VMAFHDRModelError(smpte431.probeTags(), err))
	}
	// declaring nothing, as the probes of SDR models do
	if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
		Width: 320, Height: 192, ReportDir: dir}); !errors.Is(err, ErrVMAFColorimetry) {
		t.Errorf("pictures declaring no colours: want ErrVMAFColorimetry, got %v", err)
	}
	for _, model := range VMAFHDRModels {
		modelCAMBI, err := VMAFCAMBIProbe(ctx, VMAFCAMBIProbeConfig{Model: model, Colors: VMAFHDRProbeColors, ReportDir: dir})
		if err != nil || !modelCAMBI {
			t.Errorf("%s should feed on CAMBI and take its clip: %t, %v", model, modelCAMBI, err)
		}
	}
	// the banding probe of a PQ run, which loads no model
	if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Banding: true},
		Width: 320, Height: 192, Colors: VMAFHDRProbeColors, ReportDir: dir}); err != nil {
		t.Errorf("the PQ banding probe: %s", err)
	}
}
