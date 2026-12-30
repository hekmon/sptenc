package main

import (
	"math/big"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/lightlevel"
)

// TestPlanLightLevel holds what planLightLevel decides of a PQ source, on literal streams: a pair
// whose two values are above 0 kept, anything else measured, and the configuration of the measure
// taken from the stream (its bit depth, chroma subsampling, range, matrix and siting).
func TestPlanLightLevel(t *testing.T) {
	stream := func(pixFmt, matrix, location, colorRange string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{CodecType: "video", PixFmt: pixFmt, Width: 320, Height: 192,
			ColorSpace: matrix, ChromaLocation: location, ColorRange: colorRange,
			ColorTransfer: "smpte2084", ColorPrimaries: "bt2020"}
	}
	cropped := stream("yuv420p10le", "bt2020nc", "", "tv")
	cropped.SideDataList = []ffmpeg.FFProbeBinaryDataType{{SideDataType: ffmpeg.SideDataCropping, Cropping: ffmpeg.FFProbeCropping{Left: 1, Bottom: 2}}}
	turned := stream("yuv420p10le", "bt2020nc", "", "tv")
	turned.SideDataList = []ffmpeg.FFProbeBinaryDataType{{SideDataType: ffmpeg.SideDataDisplayMatrix, DisplayMatrix: ffmpeg.FFProbeDisplayMatrix{0, 65536, 0, -65536, 0, 0, 0, 0, 1 << 30}}}
	for _, tc := range []struct {
		name    string
		stream  *ffmpeg.FFProbeBinaryStream
		light   *ffmpeg.LightLevel
		measure bool
		config  lightlevel.Config
		assumed bool // no siting declared, the left one read
		refusal string
	}{
		{name: "a declared pair kept", stream: stream("yuv420p10le", "bt2020nc", "", "tv"), light: &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}},
		{name: "a declared pair on float pictures kept", stream: stream("gbrpf32le", "", "", "pc"), light: &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}},
		{name: "none", stream: stream("yuv420p10le", "bt2020nc", "", "tv"), measure: true, assumed: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "cropped by its container", stream: cropped, measure: true, assumed: true, // 1 column and 2 rows, by whole chroma samples
			config: lightlevel.Config{Width: 318, Height: 190, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "turned by its container", stream: turned, measure: true, assumed: true,
			config: lightlevel.Config{Width: 192, Height: 320, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "0 and 0", stream: stream("yuv420p10le", "bt2020nc", "topleft", "tv"), light: &ffmpeg.LightLevel{}, measure: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingTopLeft}},
		{name: "a pair holding a 0", stream: stream("yuv422p12le", "bt709", "center", "pc"), light: &ffmpeg.LightLevel{MaxContent: 1000}, measure: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 12, ChromaShiftX: 1, FullRange: true, Matrix: lightlevel.MatrixBT709, Siting: lightlevel.SitingCenter}},
		{name: "unspecified", stream: stream("yuv420p10le", "bt2020nc", "unspecified", "tv"), measure: true, assumed: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "left declared", stream: stream("yuv420p10le", "bt2020nc", "left", "tv"), measure: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "full chroma", stream: stream("yuv444p10le", "bt2020nc", "", "tv"), measure: true, assumed: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 10, Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft}},
		{name: "R'G'B'", stream: stream("gbrp12le", "gbr", "", "pc"), measure: true,
			config: lightlevel.Config{Width: 320, Height: 192, BitDepth: 12, RGB: true, FullRange: true}},
		{name: "float pictures", stream: stream("gbrpf32le", "", "", "pc"), measure: true, refusal: "float"},
		{name: "a conversion that changes samples", stream: stream("gbrap12le", "", "", "pc"), measure: true, refusal: "changes them"},
		{name: "an unknown matrix", stream: stream("yuv420p10le", "bt2020c", "", "tv"), measure: true, refusal: "its matrix bt2020c is none of"},
		{name: "an unknown siting", stream: stream("yuv420p10le", "bt2020nc", "elsewhere", "tv"), measure: true, refusal: `its chroma location "elsewhere" is none the measure knows`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := planLightLevel("the source x.mkv", tc.stream, ffmpeg.HDRSideData{LightLevel: tc.light})
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) ||
					!strings.Contains(err.Error(), "the source x.mkv declares") {
					t.Fatalf("want a refusal holding %q, got %v", tc.refusal, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.measure != tc.measure {
				t.Fatalf("want measured %v, got %v", tc.measure, plan.measure)
			}
			if tc.measure && plan.config != tc.config {
				t.Errorf("want the configuration %+v, got %+v", tc.config, plan.config)
			}
			if !tc.measure || tc.config.RGB {
				return
			}
			if plan.sitingAssumed != tc.assumed || plan.sitingDeclared == tc.assumed {
				t.Errorf("want the siting assumed %t, got assumed %t and declared %t", tc.assumed, plan.sitingAssumed, plan.sitingDeclared)
			}
		})
	}
}

// TestLightLevelPlanOutcome holds what a plan declares, expects, names and tags, and the lines it
// prints, for each outcome of a measure.
func TestLightLevelPlanOutcome(t *testing.T) {
	yuv := lightlevel.Config{ChromaShiftX: 1, ChromaShiftY: 1}
	mastering := &ffmpeg.MasteringDisplay{HasLuminance: true, MaxLuminance: big.NewRat(1000, 1), MinLuminance: big.NewRat(1, 10000)}
	for _, tc := range []struct {
		name     string
		plan     lightLevelPlan
		declare  *ffmpeg.LightLevel // contentLight
		expected *ffmpeg.LightLevel
		ref      string
		tag      string
		lines    []string // each a substring of its line
	}{
		{name: "declared and kept",
			plan:     lightLevelPlan{declared: &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}},
			expected: &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}, ref: "the source"},
		{name: "measured over none",
			plan:    lightLevelPlan{measure: true, config: yuv, sitingDeclared: true, result: &lightlevel.Result{Frames: 24, MaxCLL: 812, MaxFALL: 97}},
			declare: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97}, expected: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97},
			ref: "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, bilinear chroma at the declared siting",
			lines: []string{"Measured MaxCLL 812, MaxFALL 97 cd/m² over 24 frames in 0s: declared on the output"}},
		{name: "measured at a siting assumed",
			plan:    lightLevelPlan{measure: true, config: yuv, sitingAssumed: true, result: &lightlevel.Result{Frames: 24, MaxCLL: 812, MaxFALL: 97}},
			declare: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97}, expected: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97},
			ref: "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, bilinear chroma at the left siting, assumed as none is declared",
			lines: []string{"Measured MaxCLL 812, MaxFALL 97 cd/m² over 24 frames in 0s: declared on the output"}},
		{name: "measured on segments declaring a siting and segments declaring none",
			plan: lightLevelPlan{measure: true, config: yuv, sitingDeclared: true, sitingAssumed: true,
				result: &lightlevel.Result{Frames: 24, MaxCLL: 812, MaxFALL: 97}},
			declare: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97}, expected: &ffmpeg.LightLevel{MaxContent: 812, MaxAverage: 97},
			ref: "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, bilinear chroma at the declared siting, the left one assumed where none is declared",
			lines: []string{"Measured MaxCLL 812, MaxFALL 97 cd/m² over 24 frames in 0s: declared on the output"}},
		{name: "measured, clamped and above the mastering display",
			plan: lightLevelPlan{measure: true, what: "the source x.mkv", mastering: mastering,
				result: &lightlevel.Result{Frames: 1, MaxCLL: 10000, MaxFALL: 10000, Clamped: true}},
			declare: &ffmpeg.LightLevel{MaxContent: 10000, MaxAverage: 10000}, expected: &ffmpeg.LightLevel{MaxContent: 10000, MaxAverage: 10000},
			ref: "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, full chroma",
			lines: []string{"over 1 frame in 0s: declared on the output (MaxCLL reached by pixels whose R', G' or B' came out above 1",
				"above the maximum luminance of the mastering display the source x.mkv declares (1000.0000 cd/m²): declared as measured"}},
		{name: "measured on R'G'B'",
			plan:    lightLevelPlan{measure: true, config: lightlevel.Config{RGB: true}, result: &lightlevel.Result{Frames: 2, MaxCLL: 5, MaxFALL: 1}},
			declare: &ffmpeg.LightLevel{MaxContent: 5, MaxAverage: 1}, expected: &ffmpeg.LightLevel{MaxContent: 5, MaxAverage: 1},
			ref: "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, R'G'B' samples",
			lines: []string{"Measured MaxCLL 5, MaxFALL 1 cd/m² over 2 frames"}},
		{name: "measured 0 and 0 over none",
			plan: lightLevelPlan{measure: true, config: yuv, sitingDeclared: true, result: &lightlevel.Result{Frames: 3}},
			ref:  "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, bilinear chroma at the declared siting; no pixel above 0 cd/m², none declared",
			lines: []string{"Measured no pixel above 0 cd/m² over 3 frames in 0s: no light level declared on the output"}},
		{name: "measured 0 and 0 over a pair holding a 0",
			plan:    lightLevelPlan{measure: true, config: yuv, sitingAssumed: true, declared: &ffmpeg.LightLevel{MaxContent: 1000}, result: &lightlevel.Result{Frames: 3}},
			declare: &ffmpeg.LightLevel{},
			ref:     "the value measured on the source", tag: "measured: maxRGB, PQ, whole picture, bilinear chroma at the left siting, assumed as none is declared; no pixel above 0 cd/m², none declared",
			lines: []string{"Measured no pixel above 0 cd/m²"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.plan.contentLight(); !sameLightLevel(got, tc.declare) {
				t.Errorf("want declared %v, got %v", tc.declare, got)
			}
			if got := tc.plan.expected(tc.plan.declared); !sameLightLevel(got, tc.expected) {
				t.Errorf("want expected %v, got %v", tc.expected, got)
			}
			if got := tc.plan.reference(); got != tc.ref {
				t.Errorf("want the reference %q, got %q", tc.ref, got)
			}
			if got := tc.plan.tag(); got != tc.tag {
				t.Errorf("want the tag %q, got %q", tc.tag, got)
			}
			if tc.plan.result == nil {
				return
			}
			lines := tc.plan.resultLines()
			if len(lines) != len(tc.lines) {
				t.Fatalf("want %d lines, got %q", len(tc.lines), lines)
			}
			for i, want := range tc.lines {
				if !strings.Contains(lines[i], want) {
					t.Errorf("line %d: want %q in %q", i, want, lines[i])
				}
			}
		})
	}
}

// sameLightLevel compares two light levels exactly, nil and 0 and 0 told apart: what an encode is
// given decides between declaring nothing and declaring 0 and 0.
func sameLightLevel(a, b *ffmpeg.LightLevel) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// TestLightLevelStartLine holds the line announcing a measure: what the source declares, and that a
// pair holding a 0 is replaced whole.
func TestLightLevelStartLine(t *testing.T) {
	for _, tc := range []struct {
		declared *ffmpeg.LightLevel
		want     string
	}{
		{nil, "Measuring the content light level of the source x.mkv, which declares no content light level"},
		{&ffmpeg.LightLevel{}, "Measuring the content light level of the source x.mkv, which declares a content light level of 0 and 0, what an encoder writes for one it was not given"},
		{&ffmpeg.LightLevel{MaxAverage: 400}, "Measuring the content light level of the source x.mkv, which declares a content light level of MaxCLL 0 and MaxFALL 400, one of them 0: both values are measured, and replace the declared ones"},
	} {
		plan := lightLevelPlan{measure: true, what: "the source x.mkv", declared: tc.declared}
		if got := plan.startLine(); got != tc.want {
			t.Errorf("want %q, got %q", tc.want, got)
		}
	}
}
