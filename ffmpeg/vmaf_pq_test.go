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

// The passes of a PQ computation: the banding read with the PQ transfer, never beside a model.

// TestVMAFPassPQ checks what a PQ pass asks libvmaf for: the banding feature with the PQ transfer and
// its own report key, a model never loaded beside it (validate), and the split of a pass asking both
// into the scores then the banding.
func TestVMAFPassPQ(t *testing.T) {
	var (
		fidelity        = VMAFMeasures{Fidelity: true}
		banding         = VMAFMeasures{Banding: true}
		fidelityBanding = VMAFMeasures{Fidelity: true, Banding: true}
		originalBanding = VMAFMeasures{Original: true, Banding: true}
		bothBanding     = VMAFMeasures{Fidelity: true, Original: true, Banding: true}
	)
	// a PQ pass loading a model and measuring the banding is refused, whichever model and score
	for _, pass := range []vmafPass{
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, pq: true},
		{model: VMAFModelHDRUHD, modelCAMBI: true, measures: originalBanding, pq: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: bothBanding, pq: true},
		{model: VMAFModelV0FHD, measures: originalBanding, pq: true}, // a model without CAMBI, loaded as is
	} {
		err := pass.validate()
		if err == nil || !strings.Contains(err.Error(), "pass of its own") || !strings.Contains(err.Error(), string(pass.model)) {
			t.Errorf("%+v: want the refusal of a model beside the banding of a PQ pass, got %v", pass, err)
		}
	}
	// accepted: the banding alone, the scores alone, and both in an SDR pass
	for _, pass := range []vmafPass{
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, pq: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, pq: true},
		{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}, pq: true},
		{model: VMAFModelFHD, modelCAMBI: true, measures: fidelityBanding},
	} {
		if err := pass.validate(); err != nil {
			t.Errorf("%+v: %s", pass, err)
		}
	}
	// the report key of the encode's CAMBI follows the transfer the feature reads
	if key := (vmafPass{measures: banding, pq: true}).bandingEncodeKey(); key != "cambi_ceot_pq_hrs_1080_vlt_0.06" {
		t.Errorf("PQ banding key: got %q", key)
	}
	if key := (vmafPass{measures: banding}).bandingEncodeKey(); key != "cambi_hrs_1080_vlt_0.06" {
		t.Errorf("SDR banding key: got %q", key)
	}
	// the split of a PQ computation
	for _, tc := range []struct {
		name   string
		pass   vmafPass
		passes []vmafPass
	}{
		{
			name: "fidelity and banding",
			pass: vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelityBanding, pq: true},
			passes: []vmafPass{
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, pq: true},
				{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, pq: true},
			},
		},
		{
			name: "both scores and banding",
			pass: vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: bothBanding, pq: true},
			passes: []vmafPass{
				{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}, pq: true},
				{model: VMAFModelHDRUHD, modelCAMBI: true, measures: banding, pq: true},
			},
		},
		{
			name:   "fidelity alone",
			pass:   vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, pq: true},
			passes: []vmafPass{{model: VMAFModelHDRFHD, modelCAMBI: true, measures: fidelity, pq: true}},
		},
		{
			name:   "banding alone",
			pass:   vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, pq: true},
			passes: []vmafPass{{model: VMAFModelHDRFHD, modelCAMBI: true, measures: banding, pq: true}},
		},
	} {
		passes := tc.pass.splitPQ()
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
	scoresPass := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, pq: true}
	bandingPass := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, pq: true}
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
	if path := vmafBandingPQReportPath("/tmp/seg_000001.mkv_vmaf.json"); path != "/tmp/seg_000001.mkv_vmaf_banding_pq.json" {
		t.Errorf("unexpected banding report path %q", path)
	}
}

// TestVMAFColors checks the colours a PQ pass declares: setparams in its order, a name that can not
// be handed to setparams refused, the three properties an HDR model needs required, and the range
// of a probe's pictures limited when none is given.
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
}

// TestVMAFPQRelabel checks the relabel of each input of a PQ computation: the source's colours, the
// limited range declared on an input declaring none unless a range is forced or a filter of the
// input declares its own.
func TestVMAFPQRelabel(t *testing.T) {
	triple := VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	for _, tc := range []struct {
		name    string
		relabel VMAFColors
		video   *FFProbeBinaryStream
		input   vmafInput
		want    VMAFColors
	}{
		{"declaring no range", triple, &FFProbeBinaryStream{}, vmafInput{}, VMAFHDRProbeColors},
		{"declaring unknown", triple, &FFProbeBinaryStream{ColorRange: "unknown"}, vmafInput{}, VMAFHDRProbeColors},
		{"declaring limited", triple, &FFProbeBinaryStream{ColorRange: "tv"}, vmafInput{}, triple},
		{"declaring full", triple, &FFProbeBinaryStream{ColorRange: "pc"}, vmafInput{}, triple},
		{"not probed", triple, nil, vmafInput{}, triple},
		{"range forced", VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
			&FFProbeBinaryStream{}, vmafInput{}, VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		{"RGB converted", triple, &FFProbeBinaryStream{}, vmafInput{rgbToYUV: YUVMatrixBT2020NC}, triple},
		{"colours converted", triple, &FFProbeBinaryStream{}, vmafInput{color: "colorspace=all=bt2020"}, triple},
		{"chroma subsampled", triple, &FFProbeBinaryStream{}, vmafInput{chroma: "scale=out_chroma_loc=left"}, triple},
		{"repacked", triple, &FFProbeBinaryStream{}, vmafInput{repack: "format=pix_fmts=yuv420p10le"}, VMAFHDRProbeColors},
	} {
		if got := vmafPQRelabel(tc.relabel, tc.video, tc.input); got != tc.want {
			t.Errorf("%s: want %+v, got %+v", tc.name, tc.want, got)
		}
	}
}

// TestVMAFCAMBIWindowAtDisplaySize checks the window of CAMBI on the pictures an HDR model scales to
// its display, where its CAMBI computes: the boundaries computed from cambiWindow, a 160-line picture
// fitting natively up to 1870 samples wide.
func TestVMAFCAMBIWindowAtDisplaySize(t *testing.T) {
	fhd := vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, pq: true}
	uhd := vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}, pq: true}
	for _, tc := range []struct {
		name                        string
		pass                        vmafPass
		width, height               int
		displayWidth, displayHeight int // the pictures the model computes on, 0 when the error is the native one
		fits                        bool
	}{
		{"1080-line display, fits", fhd, 1740, 160, 0, 0, true},
		{"1080-line display, refused", fhd, 1741, 160, 11752, 1080, false},
		{"1080-line display, portrait", fhd, 160, 1741, 1080, 11752, false},
		{"2160-line display, fits", uhd, 1720, 160, 0, 0, true},
		{"2160-line display, refused", uhd, 1721, 160, 23234, 2160, false},
		{"natively refused first", fhd, 1920, 160, 0, 0, false},
		{"a 1080p source", fhd, 1920, 1080, 0, 0, true},
		{"a 320x192 clip", uhd, 320, 192, 0, 0, true},
		// not checked at display size: an SDR model, the banding alone (no model loaded), a model
		// not known to feed on CAMBI, and a model sptenc does not know
		{"SDR model", vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}}, 1741, 160, 0, 0, true},
		{"banding alone", vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, pq: true}, 1741, 160, 0, 0, true},
		{"model without CAMBI", vmafPass{model: VMAFModelHDRFHD, measures: VMAFMeasures{Original: true}, pq: true}, 1741, 160, 0, 0, true},
		{"unknown model", vmafPass{model: "hdr_vmaf_v9", modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, pq: true}, 1741, 160, 0, 0, true},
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
			fmt.Sprintf("%d-line display", tc.pass.model.displayHeight()), string(tc.pass.model)} {
			if !strings.Contains(err.Error(), figure) {
				t.Errorf("%s: %q missing from the error: %v", tc.name, figure, err)
			}
		}
	}
	// the boundaries hold whichever way libvmaf rounds the long side
	for _, tc := range []struct {
		width, height int
		fits          bool
	}{{11745, 1080, true}, {11751, 1080, false}, {11752, 1080, false}, {23220, 2160, true}, {23233, 2160, false}, {23234, 2160, false}} {
		if _, _, _, fits := cambiWindow(tc.width, tc.height); fits != tc.fits {
			t.Errorf("%dx%d: want fits %t", tc.width, tc.height, tc.fits)
		}
	}
	if w, h := vmafDisplaySize(320, 192, 2160); w != 3600 || h != 2160 {
		t.Errorf("320x192 to a 2160-line display: got %dx%d", w, h)
	}
}

// Lines of ffmpeg's master build of 2026-12 (N-130592) and of 9.0.2, written by the probe of
// hdr_vmaf_v1.1.8_3d0h on testsrc2 pictures of 320x192, given to fakeFFmpegFail.
const (
	hdrUnavailableOutput = "[Parsed_libvmaf_3 @ 0x5e8e7c01b600] could not load libvmaf model with version: hdr_vmaf_v1.1.8_3d0h\n" +
		"[AVFilterGraph @ 0x5e8e7c01a540] Error initializing filters\nError : Invalid argument\n"
	hdrUntaggedOutput = "libvmaf ERROR the model requires source colorimetry, but the reference picture has unspecified: range primaries trc matrix. " +
		"Set --color_range_ref, --color_primaries_ref, --color_trc_ref and --color_matrix_ref (--color_*_dist for the distorted input) on the CLI, or VmafPicture.color in the library.\n" +
		"[Parsed_libvmaf_2 @ 0x794dfc003840] problem during vmaf_read_pictures.\n" +
		"[fc#0 @ 0x5a49643abbc0] Error while filtering: Invalid argument\n"
	hdrPrimariesOutput = "libvmaf ERROR the model requires source colorimetry, but the reference picture has unspecified: primaries. " +
		"Set --color_range_ref, --color_primaries_ref, --color_trc_ref and --color_matrix_ref (--color_*_dist for the distorted input) on the CLI, or VmafPicture.color in the library.\n" +
		"[Parsed_libvmaf_3 @ 0x7252dc003f00] problem during vmaf_read_pictures.\n"
	// read in libvmaf's master (picture.c), not run
	hdrWithoutZimgOutput = "libvmaf ERROR libvmaf was built without zimg support (configure with -Denable_zimg=true)\n" +
		"[Parsed_libvmaf_3 @ 0x7252dc003f00] problem during vmaf_read_pictures.\n"
	hdrOtherOutput = "[Parsed_libvmaf_3 @ 0x7252dc003f00] problem during vmaf_read_pictures.\n" +
		"[fc#0 @ 0x5af5218e5b40] Error while filtering: Invalid argument\n"
)

// TestVMAFHDRModelError checks what a failed probe of an HDR model is said to be, from ffmpeg's
// error output (a fake ffmpeg printing the lines of the real ones and exiting with their status):
// the model unknown to libvmaf, the colours not passed to libvmaf, a value libvmaf does not take,
// libvmaf built without zimg, and anything else, by its last line.
func TestVMAFHDRModelError(t *testing.T) {
	smpte431 := VMAFColors{Range: "tv", Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}
	for _, tc := range []struct {
		name     string
		output   string
		colors   VMAFColors
		sentinel error
		sentence string
	}{
		{"model unknown", hdrUnavailableOutput, VMAFHDRProbeColors, ErrVMAFModelUnavailable,
			"this ffmpeg's libvmaf has no HDR model (hdr_vmaf_v1.1.8_3d0h): HDR sources need an ffmpeg built from its master after 2026-10-27, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR sources work with this ffmpeg"},
		{"colours not passed", hdrUntaggedOutput, VMAFHDRProbeColors, ErrVMAFColorimetry,
			"this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf: HDR sources need an ffmpeg built from its master after 2026-10-27, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR sources work with this ffmpeg"},
		{"primaries not taken", hdrPrimariesOutput, smpte431, ErrVMAFColorimetry,
			"libvmaf does not take this source's primaries (smpte431), which the HDR model hdr_vmaf_v1.1.8_3d0h converts its pictures from"},
		{"without zimg", hdrWithoutZimgOutput, VMAFHDRProbeColors, ErrVMAFWithoutZimg,
			"this ffmpeg's libvmaf was built without zimg, which the HDR models need"},
		{"anything else", hdrOtherOutput, VMAFHDRProbeColors, nil,
			"libvmaf can not run the HDR model hdr_vmaf_v1.1.8_3d0h: [fc#0 @ 0x5af5218e5b40] Error while filtering: Invalid argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFFmpeg(t, fakeFFmpegFail, "")
			t.Setenv(fakeFFmpegStderrEnv, tc.output)
			_, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
				Width: 320, Height: 192, PQ: true, Colors: tc.colors, ReportDir: t.TempDir()})
			if err == nil {
				t.Fatal("the probe should fail")
			}
			for _, sentinel := range []error{ErrVMAFModelUnavailable, ErrVMAFColorimetry, ErrVMAFWithoutZimg} {
				if errors.Is(err, sentinel) != (sentinel == tc.sentinel) {
					t.Errorf("errors.Is(%v): want %t, got %v", sentinel, sentinel == tc.sentinel, err)
				}
			}
			explained := VMAFHDRModelError(VMAFModelHDRFHD, tc.colors.probeTags(), err)
			if explained.Error() != tc.sentence {
				t.Errorf("want\n%s\ngot\n%s", tc.sentence, explained)
			}
			if !errors.Is(explained, err) {
				t.Errorf("the explanation does not wrap the probe's error: %v", explained)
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

// TestVMAFComputePQPasses checks the two passes of a PQ computation asked for a score and the
// banding, through a fake ffmpeg: the scores with the model then the banding alone, read with the
// PQ transfer, each input relabelled with the source's colours, the second report written apart, the
// two merged, and the progress of each pass reported from its first frame.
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
		PQ: true, Relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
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
	relabel := "setparams=colorspace=unknown,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc[distorted]"
	for i, want := range []string{
		`libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=` + adaptVMAFPath(reportPath) + ":",
		`libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=pq:log_fmt=json:log_path=` +
			adaptVMAFPath(vmafBandingPQReportPath(reportPath)) + ":",
	} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], relabel) || !strings.Contains(lines[i], strings.Replace(relabel, "distorted", "reference", 1)) {
			t.Errorf("pass %d: want %s and the relabel of both inputs, got\n%s", i+1, want, lines[i])
		}
	}
	for _, path := range []string{reportPath, vmafBandingPQReportPath(reportPath)} {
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
		PQ: true, Relabel: VMAFHDRProbeColors,
		Debug: func(msg string) { commands = append(commands, msg) },
	}); err != nil || len(commands) != 1 {
		t.Errorf("the scores alone: want one pass, got %d (%v)", len(commands), err)
	}
	if _, err := VMAFCompute(context.Background(), VMAFComputeConfig{
		ReferencePath: filepath.Join(dir, "reference.mkv"), DistortedPath: filepath.Join(dir, "distorted.mkv"),
		InputFrameRate: "24", NbFrames: fakePassesFrames, ReportPath: reportPath,
		Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		PQ: true, Relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084"},
	}); err == nil || !strings.Contains(err.Error(), "relabel") {
		t.Errorf("a relabel without a matrix: want a refusal, got %v", err)
	}
}

/*
 * Against the real ffmpeg
 */

// hdrTools skips the test when ffmpeg or ffprobe is missing, or when ffmpeg can not run the HDR
// models: no tagged release of libvmaf holds them, and no release branch of ffmpeg read, up to 9.1,
// passes the colours of the frames to libvmaf (see VMAFHDRModelError).
func hdrTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if _, err := VMAFProbe(context.Background(), VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
		Width: 320, Height: 192, PQ: true, Colors: VMAFHDRProbeColors, ReportDir: t.TempDir()}); err != nil {
		t.Skipf("%s can not run the HDR models: %s", FFMPEGBinary, VMAFHDRModelError(VMAFModelHDRFHD, VMAFHDRProbeColors, err))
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
	hdrTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	clip := filepath.Join(dir, "pq.mkv")
	pqClip(t, ctx, clip, "", "bt2020")
	var commands []string
	reportPath := filepath.Join(dir, "pq_vmaf.json")
	report, err := VMAFCompute(ctx, VMAFComputeConfig{
		ReferencePath: clip, DistortedPath: clip, InputFrameRate: "24", NbFrames: 6, ReportPath: reportPath,
		Model: VMAFModelHDRUHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true, Banding: true},
		PQ: true, Relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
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
	if _, err := os.Stat(vmafBandingPQReportPath(reportPath)); err != nil {
		t.Errorf("the report of the banding pass is missing: %s", err)
	}
}

// TestVMAFComputePQRelabel checks that a PQ computation scores the pictures, not their labels: an
// encode declaring BT.709's primaries over the pictures of a PQ source scores, relabelled with the
// source's colours, as the same encode declaring the source's primaries, frame by frame, where
// libvmaf converts each picture from what it declares.
func TestVMAFComputePQRelabel(t *testing.T) {
	hdrTools(t)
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
			PQ: true, Relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"},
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

// TestVMAFProbePQ runs the probes of an HDR model for real on pictures declaring colours: the
// primaries libvmaf takes scored, smpte431 refused for what it is, and both HDR models found to feed
// on CAMBI and to take its clip.
func TestVMAFProbePQ(t *testing.T) {
	hdrTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, primaries := range []string{"bt2020", "bt709", "smpte432"} {
		colors := VMAFColors{Primaries: primaries, Transfer: "smpte2084", Matrix: "bt2020nc"}
		if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
			Width: 320, Height: 192, PQ: true, Colors: colors, ReportDir: dir}); err != nil {
			t.Errorf("primaries %s: %s", primaries, err)
		}
	}
	smpte431 := VMAFColors{Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}
	_, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
		Width: 320, Height: 192, PQ: true, Colors: smpte431, ReportDir: dir})
	if !errors.Is(err, ErrVMAFColorimetry) {
		t.Fatalf("primaries smpte431: want ErrVMAFColorimetry, got %v", err)
	}
	if want := "libvmaf does not take this source's primaries (smpte431), which the HDR model hdr_vmaf_v1.1.8_3d0h converts its pictures from"; VMAFHDRModelError(VMAFModelHDRFHD, smpte431.probeTags(), err).Error() != want {
		t.Errorf("want\n%s\ngot\n%s", want, VMAFHDRModelError(VMAFModelHDRFHD, smpte431.probeTags(), err))
	}
	// declaring nothing, as the probes of SDR models do
	if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, Measures: VMAFMeasures{Original: true},
		Width: 320, Height: 192, ReportDir: dir}); !errors.Is(err, ErrVMAFColorimetry) {
		t.Errorf("pictures declaring no colours: want ErrVMAFColorimetry, got %v", err)
	}
	for _, model := range VMAFHDRModels {
		modelCAMBI, err := VMAFCAMBIProbe(ctx, VMAFCAMBIProbeConfig{Model: model, PQ: true, Colors: VMAFHDRProbeColors, ReportDir: dir})
		if err != nil || !modelCAMBI {
			t.Errorf("%s should feed on CAMBI and take its clip: %t, %v", model, modelCAMBI, err)
		}
	}
	// the banding probe of a PQ run, which loads no model
	if _, err := VMAFProbe(ctx, VMAFProbeConfig{Model: VMAFModelHDRFHD, ModelCAMBI: true, Measures: VMAFMeasures{Banding: true},
		Width: 320, Height: 192, PQ: true, Colors: VMAFHDRProbeColors, ReportDir: dir}); err != nil {
		t.Errorf("the PQ banding probe: %s", err)
	}
}
