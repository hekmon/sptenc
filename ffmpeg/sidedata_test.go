package ffmpeg

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/mkvtoolnix"
)

// rat returns the rational of text, failing the test when it is none.
func rat(t *testing.T, text string) *big.Rat {
	t.Helper()
	value, ok := new(big.Rat).SetString(text)
	if !ok {
		t.Fatalf("%q is not a rational", text)
	}
	return value
}

// masteringDisplay builds a mastering display from the rationals ffprobe prints: the eight
// chromaticities (red, green, blue, white point, each x then y) and the two luminances (minimum,
// maximum), either group nil when the display declares none.
func masteringDisplay(t *testing.T, chromaticities []string, luminances []string) *MasteringDisplay {
	t.Helper()
	var display MasteringDisplay
	if chromaticities != nil {
		display.HasPrimaries = true
		for i, to := range []**big.Rat{&display.Red.X, &display.Red.Y, &display.Green.X, &display.Green.Y,
			&display.Blue.X, &display.Blue.Y, &display.WhitePoint.X, &display.WhitePoint.Y} {
			*to = rat(t, chromaticities[i])
		}
	}
	if luminances != nil {
		display.HasLuminance = true
		display.MinLuminance, display.MaxLuminance = rat(t, luminances[0]), rat(t, luminances[1])
	}
	return &display
}

// The display the clips of these tests are given, G(13250,34500) B(7500,3000) R(34000,16000)
// WP(15635,16450) L(10000000,50) in the units of the HEVC SEI, as ffmpeg's own side data reads it
// and as an HEVC SEI holds it.
var (
	testDisplayReduced   = []string{"17/25", "8/25", "53/200", "69/100", "3/20", "3/50", "3127/10000", "329/1000"}
	testLuminanceReduced = []string{"1/200", "1000/1"}
	testDisplaySEI       = []string{"34000/50000", "16000/50000", "13250/50000", "34500/50000", "7500/50000", "3000/50000", "15635/50000", "16450/50000"}
	testLuminanceSEI     = []string{"50/10000", "10000000/10000"}
)

// sameMasteringDisplay reports whether two displays are the same values exactly, nil only equal to
// nil.
func sameMasteringDisplay(a, b *MasteringDisplay) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.HasPrimaries != b.HasPrimaries || a.HasLuminance != b.HasLuminance {
		return false
	}
	same := func(x, y *big.Rat) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return x.Cmp(y) == 0
	}
	for _, pair := range [][2]*big.Rat{{a.Red.X, b.Red.X}, {a.Red.Y, b.Red.Y}, {a.Green.X, b.Green.X}, {a.Green.Y, b.Green.Y},
		{a.Blue.X, b.Blue.X}, {a.Blue.Y, b.Blue.Y}, {a.WhitePoint.X, b.WhitePoint.X}, {a.WhitePoint.Y, b.WhitePoint.Y},
		{a.MinLuminance, b.MinLuminance}, {a.MaxLuminance, b.MaxLuminance}} {
		if !same(pair[0], pair[1]) {
			return false
		}
	}
	return true
}

// checkHDRSideData fails the test unless got holds exactly what want holds, the rationals of the
// mastering display compared exactly.
func checkHDRSideData(t *testing.T, name string, got, want HDRSideData) {
	t.Helper()
	if !sameMasteringDisplay(got.MasteringDisplay, want.MasteringDisplay) {
		t.Errorf("%s: mastering display %s, want %s", name, got.MasteringDisplay, want.MasteringDisplay)
	}
	if (got.LightLevel == nil) != (want.LightLevel == nil) || (got.LightLevel != nil && *got.LightLevel != *want.LightLevel) {
		t.Errorf("%s: light level %s, want %s", name, got.LightLevel, want.LightLevel)
	}
	if (got.DolbyVision == nil) != (want.DolbyVision == nil) || (got.DolbyVision != nil && *got.DolbyVision != *want.DolbyVision) {
		t.Errorf("%s: Dolby Vision record %+v, want %+v", name, got.DolbyVision, want.DolbyVision)
	}
	if got.DolbyVisionRPU != want.DolbyVisionRPU {
		t.Errorf("%s: Dolby Vision RPU %t, want %t", name, got.DolbyVisionRPU, want.DolbyVisionRPU)
	}
	if got.HDR10Plus != want.HDR10Plus {
		t.Errorf("%s: HDR10+ %t, want %t", name, got.HDR10Plus, want.HDR10Plus)
	}
}

// streamSideData decodes a literal stream report of ffprobe and reads the HDR side data of its
// first stream.
func streamSideData(t *testing.T, report string) (HDRSideData, error) {
	t.Helper()
	var stats FFProbeStats
	if err := json.Unmarshal([]byte(report), &stats); err != nil {
		t.Fatalf("decode the stream report: %s", err)
	}
	if len(stats.Streams) == 0 {
		t.Fatal("no stream in the report")
	}
	return ReadHDRSideData(stats.Streams[0].SideDataList)
}

// frameSideData decodes a literal frame report of ffprobe and reads the HDR side data of its first
// frame.
func frameSideData(t *testing.T, report string) (HDRSideData, error) {
	t.Helper()
	var frames struct {
		Frames []FFProbeFrame `json:"frames"`
	}
	if err := json.Unmarshal([]byte(report), &frames); err != nil {
		t.Fatalf("decode the frame report: %s", err)
	}
	if len(frames.Frames) == 0 {
		t.Fatal("no frame in the report")
	}
	return ReadHDRSideData(frames.Frames[0].SideDataList)
}

// The literal reports below hold the keys ffprobe printed, in ffmpeg 9.0.2 and its master build of
// 2026-12 (N-130592) alike, for an FFV1 clip given a mastering display and a light level as input
// options, a libx265 encode given them as SEI, a libx265 encode given HDR10+ (dhdr10-info; its
// distribution cut to two of its nine pairs, printed as repeated keys), and the first frame and
// stream of a UHD Blu-ray remux carrying Dolby Vision profile 7 (its frame's Dolby Vision metadata
// cut to a few of its keys and lists), whose values are written for the test: the keys are the
// remux's, the numbers of its frame (the mastering display, the light level, the Dolby Vision
// metadata) made up. The profile 5 record, the record of minor version 1 without
// a base layer and the HDR10+ entry of a stream were written for the test, no file carrying them
// having been probed: their keys are the profile 7 record's, and the name the two builds hold.
const (
	reportStreamStatic = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400},
			{"side_data_type": "Mastering display metadata", "red_x": "17/25", "red_y": "8/25", "green_x": "53/200",
			 "green_y": "69/100", "blue_x": "3/20", "blue_y": "3/50", "white_point_x": "3127/10000",
			 "white_point_y": "329/1000", "min_luminance": "1/200", "max_luminance": "1000/1"}]}]}`
	reportFrameSEI = `{"frames": [{"stream_index": 0, "color_range": "tv", "color_space": "bt2020nc",
		"color_primaries": "bt2020", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "H.26[45] User Data Unregistered SEI message"},
			{"side_data_type": "Mastering display metadata", "red_x": "34000/50000", "red_y": "16000/50000",
			 "green_x": "13250/50000", "green_y": "34500/50000", "blue_x": "7500/50000", "blue_y": "3000/50000",
			 "white_point_x": "15635/50000", "white_point_y": "16450/50000", "min_luminance": "50/10000",
			 "max_luminance": "10000000/10000"},
			{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400}]}]}`
	reportStreamDVProfile7 = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0,
			 "dv_profile": 7, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 1, "bl_present_flag": 1,
			 "dv_bl_signal_compatibility_id": 6, "dv_md_compression": "none"},
			{"side_data_type": "HEVC enhancement-layer decoder configuration"}]}]}`
	reportFrameDVProfile7 = `{"frames": [{"stream_index": 0, "color_range": "tv", "color_space": "bt2020nc",
		"color_primaries": "bt2020", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "Mastering display metadata", "red_x": "32000/50000", "red_y": "16500/50000",
			 "green_x": "14000/50000", "green_y": "35000/50000", "blue_x": "7600/50000", "blue_y": "2900/50000",
			 "white_point_x": "15635/50000", "white_point_y": "16450/50000", "min_luminance": "20/10000",
			 "max_luminance": "6000000/10000"},
			{"side_data_type": "Content light level metadata", "max_content": 1200, "max_average": 300},
			{"side_data_type": "Dolby Vision RPU Data"},
			{"side_data_type": "Dolby Vision Metadata", "rpu_type": 2, "rpu_format": 18, "vdr_rpu_profile": 1,
			 "components": [{"pieces": [{"mapping_idc": 0, "poly_order": 1, "poly_coef": [0, 8388608]}],
			 "vdr_in_max": 8388608}], "ycc_to_rgb_matrix": "8192/8192 0/8192 12000/8192",
			 "source_min_pq": 20, "source_max_pq": 2900, "source_diagonal": 30}]}]}`
	reportStreamDVProfile5 = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0,
			 "dv_profile": 5, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 1,
			 "dv_bl_signal_compatibility_id": 0, "dv_md_compression": "none"}]}]}`
	reportStreamDVMinor1NoBL = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 1,
			 "dv_profile": 8, "dv_level": 9, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 0,
			 "dv_bl_signal_compatibility_id": 1, "dv_md_compression": "none"}]}]}`
	reportFrameHDR10Plus = `{"frames": [{"stream_index": 0, "key_frame": 1, "color_range": "tv",
		"color_space": "bt2020nc", "color_primaries": "bt2020", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "H.26[45] User Data Unregistered SEI message"},
			{"side_data_type": "Content light level metadata", "max_content": 0, "max_average": 0},
			{"side_data_type": "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "application version": 1,
			 "num_windows": 1, "targeted_system_display_maximum_luminance": "400/1",
			 "maxscl": "4000/100000", "maxscl": "4000/100000", "maxscl": "4000/100000",
			 "average_maxrgb": "1000/100000", "num_distribution_maxrgb_percentiles": 9,
			 "distribution_maxrgb_percentage": 1, "distribution_maxrgb_percentile": "0/100000",
			 "distribution_maxrgb_percentage": 5, "distribution_maxrgb_percentile": "100/100000",
			 "fraction_bright_pixels": "0/1000", "knee_point_x": "0/4095", "knee_point_y": "0/4095",
			 "num_bezier_curve_anchors": 9, "bezier_curve_anchors": "102/1023", "bezier_curve_anchors": "205/1023"}]}]}`
	reportStreamHDR10Plus = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [{"side_data_type": "HDR10+ Dynamic Metadata (SMPTE 2094-40)"}]}]}`
)

// TestReadHDRSideData reads the HDR side data of literal ffprobe reports: a stream's mastering
// display and light level, the same declaration on a frame as an HEVC SEI holds it, the Dolby
// Vision records of profile 7 compatibility 6, of profile 5 compatibility 0 and of minor version 1
// without a base layer, a Dolby Vision RPU beside a frame's static metadata and under each of its
// names alone, HDR10+ under each of its names, a display declaring its luminances alone, its
// chromaticities alone and nothing (None, the reading of an SEI of zeros), and an entry of a type
// sptenc does not know holding keys of the mastering display and of the light level as other JSON
// types, ignored.
func TestReadHDRSideData(t *testing.T) {
	for _, tc := range []struct {
		name   string
		read   func(*testing.T, string) (HDRSideData, error)
		report string
		want   HDRSideData
	}{
		{"static metadata of a stream", streamSideData, reportStreamStatic, HDRSideData{
			MasteringDisplay: masteringDisplay(t, testDisplayReduced, testLuminanceReduced),
			LightLevel:       &LightLevel{MaxContent: 1000, MaxAverage: 400},
		}},
		{"static metadata of a frame, as SEI", frameSideData, reportFrameSEI, HDRSideData{
			MasteringDisplay: masteringDisplay(t, testDisplaySEI, testLuminanceSEI),
			LightLevel:       &LightLevel{MaxContent: 1000, MaxAverage: 400},
		}},
		{"Dolby Vision profile 7 compatibility 6", streamSideData, reportStreamDVProfile7, HDRSideData{
			DolbyVision: &DolbyVisionRecord{VersionMajor: 1, Profile: 7, Level: 6, RPUPresent: true, ELPresent: true, BLPresent: true, BLCompatibilityID: 6},
		}},
		{"Dolby Vision profile 5 compatibility 0", streamSideData, reportStreamDVProfile5, HDRSideData{
			DolbyVision: &DolbyVisionRecord{VersionMajor: 1, Profile: 5, Level: 6, RPUPresent: true, BLPresent: true, BLCompatibilityID: 0},
		}},
		{"Dolby Vision of minor version 1 without a base layer", streamSideData, reportStreamDVMinor1NoBL, HDRSideData{
			DolbyVision: &DolbyVisionRecord{VersionMajor: 1, VersionMinor: 1, Profile: 8, Level: 9, RPUPresent: true, BLCompatibilityID: 1},
		}},
		{"a frame carrying a Dolby Vision RPU", frameSideData, reportFrameDVProfile7, HDRSideData{
			MasteringDisplay: masteringDisplay(t,
				[]string{"32000/50000", "16500/50000", "14000/50000", "35000/50000", "7600/50000", "2900/50000", "15635/50000", "16450/50000"},
				[]string{"20/10000", "6000000/10000"}),
			LightLevel:     &LightLevel{MaxContent: 1200, MaxAverage: 300},
			DolbyVisionRPU: true,
		}},
		{"a Dolby Vision RPU as its bytes alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Dolby Vision RPU Data"}]}]}`,
			HDRSideData{DolbyVisionRPU: true}},
		{"a Dolby Vision RPU as its metadata alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Dolby Vision Metadata", "rpu_type": 2}]}]}`,
			HDRSideData{DolbyVisionRPU: true}},
		{"HDR10+ on a frame", frameSideData, reportFrameHDR10Plus, HDRSideData{LightLevel: &LightLevel{}, HDR10Plus: true}},
		{"HDR10+ on a stream", streamSideData, reportStreamHDR10Plus, HDRSideData{HDR10Plus: true}},
		{"luminances alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Mastering display metadata",
			"min_luminance": "1/200", "max_luminance": "1000/1"}]}]}`, HDRSideData{
			MasteringDisplay: masteringDisplay(t, nil, testLuminanceReduced),
		}},
		{"chromaticities alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Mastering display metadata",
			"red_x": "17/25", "red_y": "8/25", "green_x": "53/200", "green_y": "69/100", "blue_x": "3/20", "blue_y": "3/50",
			"white_point_x": "3127/10000", "white_point_y": "329/1000"}]}]}`, HDRSideData{
			MasteringDisplay: masteringDisplay(t, testDisplayReduced, nil),
		}},
		{"a mastering display of no value", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Mastering display metadata"}]}]}`,
			HDRSideData{MasteringDisplay: masteringDisplay(t, nil, nil)}},
		{"a type sptenc does not know", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Some future metadata",
			"red_x": 3, "max_luminance": [1, 2], "max_content": "high", "dv_profile": "eight"}]}]}`, HDRSideData{}},
	} {
		got, err := tc.read(t, tc.report)
		if err != nil {
			t.Errorf("%s: %s", tc.name, err)
			continue
		}
		checkHDRSideData(t, tc.name, got, tc.want)
		if got.MasteringDisplay != nil && got.MasteringDisplay.None() != (!got.MasteringDisplay.HasPrimaries && !got.MasteringDisplay.HasLuminance) {
			t.Errorf("%s: None gave %t for %s", tc.name, got.MasteringDisplay.None(), got.MasteringDisplay)
		}
	}
	if empty := masteringDisplay(t, nil, nil); !empty.None() {
		t.Error("a mastering display of no value: None gave false")
	}
	if declared := masteringDisplay(t, nil, testLuminanceSEI); declared.None() {
		t.Error("a mastering display of luminances: None gave true")
	}
}

// TestReadHDRSideDataRefusals holds the entries of an HDR kind ReadHDRSideData can not read, each
// refused naming its kind and what is wrong: a chromaticity given without the others of its group,
// a value that is not a rational, a rational of denominator 0, a light level missing a value, a
// Dolby Vision configuration record missing its compatibility id, which would otherwise read as 0
// (profile 5's), and an entry of each kind printing its keys as another JSON type, in a frame's
// list and in a stream's: the report decodes all the same, as the probe of every command does.
// Each error is an *HDRSideDataError whose Kind is the entry's side_data_type, read with errors.As,
// so that an unreadable Dolby Vision configuration record is told from a malformed mastering
// display; a light level and a mastering display in one list are refused on the first.
func TestReadHDRSideDataRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string
		want  []string
	}{
		{"a malformed light level before a mastering display", `{"side_data_type": "Content light level metadata", "max_content": 1000},
			{"side_data_type": "Mastering display metadata", "red_x": "17/25"}`,
			[]string{"Content light level metadata", "max_content and max_average must both be given"}},
		{"a chromaticity alone", `{"side_data_type": "Mastering display metadata", "red_x": "17/25"}`,
			[]string{"Mastering display metadata", "red_x given without red_y"}},
		{"a luminance alone", `{"side_data_type": "Mastering display metadata", "max_luminance": "1000/1"}`,
			[]string{"Mastering display metadata", "max_luminance given without min_luminance"}},
		{"not a rational", `{"side_data_type": "Mastering display metadata", "min_luminance": "abc", "max_luminance": "1000/1"}`,
			[]string{"Mastering display metadata", `min_luminance is "abc", not a rational`}},
		{"a denominator of 0", `{"side_data_type": "Mastering display metadata", "min_luminance": "0/0", "max_luminance": "1000/1"}`,
			[]string{"Mastering display metadata", `min_luminance is "0/0", not a rational`}},
		{"a light level missing a value", `{"side_data_type": "Content light level metadata", "max_content": 1000}`,
			[]string{"Content light level metadata", "max_content and max_average must both be given"}},
		{"a record missing its compatibility", `{"side_data_type": "DOVI configuration record", "dv_version_major": 1,
			"dv_version_minor": 0, "dv_profile": 8, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 1}`,
			[]string{"DOVI configuration record", "no dv_bl_signal_compatibility_id"}},
		{"a chromaticity printed as a number", `{"side_data_type": "Mastering display metadata", "red_x": 0.68}`,
			[]string{"Mastering display metadata", "cannot unmarshal number"}},
		{"a light level printed as strings", `{"side_data_type": "Content light level metadata", "max_content": "1000", "max_average": "400"}`,
			[]string{"Content light level metadata", "cannot unmarshal string"}},
		{"a record printed as strings", `{"side_data_type": "DOVI configuration record", "dv_profile": "7"}`,
			[]string{"DOVI configuration record", "cannot unmarshal string"}},
	} {
		// frameSideData and streamSideData fail the test when the report does not decode: an entry
		// of an HDR kind sptenc can not read fails its reading alone, not the probe.
		for place, read := range map[string]func(*testing.T, string) (HDRSideData, error){
			"a frame": frameSideData, "a stream": streamSideData,
		} {
			report := `{"frames": [{"side_data_list": [` + tc.entry + `]}]}`
			if place == "a stream" {
				report = `{"streams": [{"index": 0, "codec_type": "video", "side_data_list": [` + tc.entry + `]}]}`
			}
			got, err := read(t, report)
			if err == nil {
				t.Errorf("%s, on %s: read as %+v, want a refusal", tc.name, place, got)
				continue
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s, on %s: %q does not hold %q", tc.name, place, err, want)
				}
			}
			var kindError *HDRSideDataError
			if !errors.As(err, &kindError) {
				t.Errorf("%s, on %s: %q is no *HDRSideDataError", tc.name, place, err)
			} else if kindError.Kind != tc.want[0] {
				t.Errorf("%s, on %s: the error's kind is %q, want %q", tc.name, place, kindError.Kind, tc.want[0])
			}
		}
	}
}

// TestFrameThenStream holds the kind by kind reading of a file's HDR side data: a stream holding the
// Dolby Vision record and its frame the mastering display and the light level (the reading of a
// Dolby Vision profile 7 UHD Blu-ray remux) gives all three; where the frame and the stream declare
// different values, the frame's win, as ffmpeg carries them into the encodes; a mastering display of
// no value or a light level of 0 and 0 on the frame gives way to the stream's; the record comes from
// the stream alone; the RPU and HDR10+ come from wherever they are.
func TestFrameThenStream(t *testing.T) {
	read := func(read func(*testing.T, string) (HDRSideData, error), report string) HDRSideData {
		data, err := read(t, report)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	dvStream := read(streamSideData, reportStreamDVProfile7)
	dvFrame := read(frameSideData, reportFrameDVProfile7)
	checkHDRSideData(t, "the record in the stream, the static metadata on the frame", FrameThenStream(dvFrame, dvStream), HDRSideData{
		MasteringDisplay: dvFrame.MasteringDisplay,
		LightLevel:       &LightLevel{MaxContent: 1200, MaxAverage: 300},
		DolbyVision:      dvStream.DolbyVision,
		DolbyVisionRPU:   true,
	})
	static := read(streamSideData, reportStreamStatic)
	checkHDRSideData(t, "the frame's static metadata over the stream's", FrameThenStream(dvFrame, static), HDRSideData{
		MasteringDisplay: dvFrame.MasteringDisplay,
		LightLevel:       dvFrame.LightLevel,
		DolbyVisionRPU:   true,
	})
	checkHDRSideData(t, "the stream's static metadata where the frame holds none", FrameThenStream(HDRSideData{}, static), HDRSideData{
		MasteringDisplay: static.MasteringDisplay,
		LightLevel:       static.LightLevel,
	})
	zero := HDRSideData{MasteringDisplay: masteringDisplay(t, nil, nil), LightLevel: &LightLevel{}}
	checkHDRSideData(t, "a mastering display of no value and a light level of 0 and 0 on the frame", FrameThenStream(zero, static), HDRSideData{
		MasteringDisplay: static.MasteringDisplay,
		LightLevel:       static.LightLevel,
	})
	checkHDRSideData(t, "a record on the frame", FrameThenStream(dvStream, HDRSideData{}), HDRSideData{})
	checkHDRSideData(t, "HDR10+ in the stream", FrameThenStream(HDRSideData{}, read(streamSideData, reportStreamHDR10Plus)), HDRSideData{HDR10Plus: true})
	checkHDRSideData(t, "HDR10+ on the frame, its light level of 0 and 0 declaring none", FrameThenStream(read(frameSideData, reportFrameHDR10Plus), HDRSideData{}),
		HDRSideData{HDR10Plus: true})
	checkHDRSideData(t, "an RPU in the stream", FrameThenStream(HDRSideData{}, HDRSideData{DolbyVisionRPU: true}), HDRSideData{DolbyVisionRPU: true})
	checkHDRSideData(t, "nothing", FrameThenStream(HDRSideData{}, HDRSideData{}), HDRSideData{})
}

// TestMasteringDisplayEqual holds the numeric comparison of two mastering displays: 17/25 against
// 34000/50000, the same value as ffmpeg's side data and an HEVC SEI read it; the values a Matroska
// file holds as 32-bit floats (mkvpropedit) and the AV1 metadata OBU (libsvtav1) against the same,
// a maximum luminance the OBU rounded to 1/256 cd/m² included;
// one unit of the SEI apart on a chromaticity and on the minimum luminance, and one cd/m² apart on
// the maximum, different; a display declaring its luminances alone against one declaring both
// different; nil equal to nil alone.
func TestMasteringDisplayEqual(t *testing.T) {
	reduced := masteringDisplay(t, testDisplayReduced, testLuminanceReduced)
	with := func(values []string, i int, value string) []string {
		changed := append([]string(nil), values...)
		changed[i] = value
		return changed
	}
	for _, tc := range []struct {
		name  string
		other *MasteringDisplay
		equal bool
	}{
		{"17/25 against 34000/50000", masteringDisplay(t, testDisplaySEI, testLuminanceSEI), true},
		{"32-bit floats of a Matroska file", masteringDisplay(t,
			[]string{"11408507/16777216", "5368709/16777216", "2222981/8388608", "11576279/16777216",
				"5033165/33554432", "16106127/268435456", "10492471/33554432", "689963/2097152"},
			[]string{"5368709/1073741824", "1000/1"}), true},
		{"the AV1 metadata OBU", masteringDisplay(t,
			[]string{"44564/65536", "20972/65536", "17367/65536", "45220/65536", "9830/65536", "3932/65536", "20493/65536", "21561/65536"},
			[]string{"82/16384", "256000/256"}), true},
		{"a chromaticity one unit apart", masteringDisplay(t, with(testDisplaySEI, 0, "34001/50000"), testLuminanceSEI), false},
		{"a white point one unit apart", masteringDisplay(t, with(testDisplaySEI, 7, "16449/50000"), testLuminanceSEI), false},
		{"a minimum luminance one unit apart", masteringDisplay(t, testDisplaySEI, with(testLuminanceSEI, 0, "49/10000")), false},
		{"a maximum luminance one cd/m² apart", masteringDisplay(t, testDisplaySEI, with(testLuminanceSEI, 1, "1001/1")), false},
		{"the luminances alone", masteringDisplay(t, nil, testLuminanceSEI), false},
		{"the chromaticities alone", masteringDisplay(t, testDisplaySEI, nil), false},
		{"none", nil, false},
	} {
		if got := reduced.Equal(tc.other); got != tc.equal {
			t.Errorf("%s: Equal gave %t, want %t", tc.name, got, tc.equal)
		}
		if got := tc.other.Equal(reduced); got != tc.equal {
			t.Errorf("%s, the other way: Equal gave %t, want %t", tc.name, got, tc.equal)
		}
	}
	// libsvtav1 given a maximum luminance of 4000.0001 cd/m² (L(40000001,50)) wrote 1024000/256, the
	// 4000 the AV1 metadata OBU holds, where libx265 kept 40000001/10000.
	fractional := masteringDisplay(t, testDisplayReduced, []string{"1/200", "40000001/10000"})
	if av1 := masteringDisplay(t, testDisplayReduced, []string{"82/16384", "1024000/256"}); !fractional.Equal(av1) || !av1.Equal(fractional) {
		t.Errorf("a maximum luminance of 4000.0001 against the 4000 of the AV1 metadata OBU: different, want equal")
	}
	var none *MasteringDisplay
	if !none.Equal(nil) {
		t.Error("none against none: Equal gave false, want true")
	}
	empty := masteringDisplay(t, nil, nil)
	for name, tc := range map[string]struct {
		a, b  *MasteringDisplay
		equal bool
	}{
		"no value against none":      {empty, nil, true},
		"no value against no value":  {empty, masteringDisplay(t, nil, nil), true},
		"no value against a display": {empty, reduced, false},
	} {
		if got := tc.a.Equal(tc.b); got != tc.equal {
			t.Errorf("%s: Equal gave %t, want %t", name, got, tc.equal)
		}
		if got := tc.b.Equal(tc.a); got != tc.equal {
			t.Errorf("%s, the other way: Equal gave %t, want %t", name, got, tc.equal)
		}
	}
	if got := empty.String(); got != "none" {
		t.Errorf("String of a display of no value gave %q, want none", got)
	}
	if got, want := reduced.String(), "R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"; got != want {
		t.Errorf("String gave %q, want %q", got, want)
	}
	if got := none.String(); got != "none" {
		t.Errorf("String of none gave %q, want none", got)
	}
}

// TestLightLevelEqual holds the comparison of two light levels: 0 and 0 against none equal, as is
// none against none and 0 and 0 against itself; a light level against none, or against another
// value, different.
func TestLightLevelEqual(t *testing.T) {
	declared := &LightLevel{MaxContent: 1000, MaxAverage: 400}
	for _, tc := range []struct {
		name  string
		a, b  *LightLevel
		equal bool
	}{
		{"0 and 0 against none", &LightLevel{}, nil, true},
		{"none against none", nil, nil, true},
		{"0 and 0 against 0 and 0", &LightLevel{}, &LightLevel{}, true},
		{"the same values", declared, &LightLevel{MaxContent: 1000, MaxAverage: 400}, true},
		{"a light level against none", declared, nil, false},
		{"a light level against 0 and 0", declared, &LightLevel{}, false},
		{"another MaxFALL", declared, &LightLevel{MaxContent: 1000, MaxAverage: 401}, false},
		{"a MaxCLL alone", &LightLevel{MaxContent: 1000}, nil, false},
	} {
		if got := tc.a.Equal(tc.b); got != tc.equal {
			t.Errorf("%s: Equal gave %t, want %t", tc.name, got, tc.equal)
		}
		if got := tc.b.Equal(tc.a); got != tc.equal {
			t.Errorf("%s, the other way: Equal gave %t, want %t", tc.name, got, tc.equal)
		}
	}
}

// TestBitstreamSideDataCodecs refuses a codec without a raw elementary stream sptenc reads, before
// anything starts.
func TestBitstreamSideDataCodecs(t *testing.T) {
	_, err := BitstreamSideData(context.Background(), BitstreamSideDataConfig{Path: "unused.mkv", Codec: "ffv1", TempDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), `no raw elementary stream for the codec "ffv1"`) {
		t.Errorf("an FFV1 file: %v, want the refusal of its codec", err)
	}
}

// hdrClipFFmpeg runs ffmpeg with args, failing the test when it fails: the encoders a case needs
// are checked before it runs (hdrClipNeeds), so a failure here is the command's own, a misspelled
// option among them.
func hdrClipFFmpeg(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %s: %s\n%s", strings.Join(args, " "), err, output)
	}
}

// hdrClipNeeds skips the test when ffmpeg lacks one of the encoders named, the one reason a case of
// TestHDRSideDataClips does not run.
func hdrClipNeeds(t *testing.T, encoders EncodersInfo, names ...string) {
	t.Helper()
	for _, name := range names {
		if !encoders.Has(name) {
			t.Skipf("ffmpeg has no %s encoder", name)
		}
	}
}

// hdrClipReading is what readHDRClip reads of a file: the side data of its video stream, of its
// first keyframe and of its bitstream, and the two frames read.
type hdrClipReading struct {
	stream, frame, bitstream HDRSideData
	frameRead, bitstreamRead FFProbeFrame
}

// readHDRClip reads the HDR side data of the file at path: of its video stream past the covers, of
// its first keyframe (which must be of that stream and a keyframe), and, codec given, of its
// bitstream, the directory BitstreamSideData is given checked empty once it returned.
func readHDRClip(t *testing.T, ctx context.Context, path string, codec CodecName) (r hdrClipReading) {
	t.Helper()
	name := filepath.Base(path)
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("probe %s: %s", name, err)
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		t.Fatalf("%s: no video stream", name)
	}
	if r.stream, err = ReadHDRSideData(video.SideDataList); err != nil {
		t.Fatalf("%s, its stream: %s", name, err)
	}
	if r.frameRead, err = FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: path}); err != nil {
		t.Fatalf("%s, its first frame: %s", name, err)
	}
	if r.frameRead.StreamIndex != video.Index {
		t.Errorf("%s: the first frame read is of stream %d, its video is stream %d", name, r.frameRead.StreamIndex, video.Index)
	}
	if r.frameRead.KeyFrame != 1 {
		t.Errorf("%s: the first frame read is no keyframe", name)
	}
	if r.frame, err = ReadHDRSideData(r.frameRead.SideDataList); err != nil {
		t.Fatalf("%s, its first frame: %s", name, err)
	}
	if codec == "" {
		return
	}
	temp := t.TempDir()
	if r.bitstreamRead, err = BitstreamSideData(ctx, BitstreamSideDataConfig{Path: path, Codec: codec, TempDir: temp}); err != nil {
		t.Fatalf("%s, its bitstream: %s", name, err)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("%s, its bitstream: %d files left in the temporary directory (%v)", name, len(left), err)
	}
	if r.bitstream, err = ReadHDRSideData(r.bitstreamRead.SideDataList); err != nil {
		t.Fatalf("%s, its bitstream: %s", name, err)
	}
	return
}

// testHDR10PlusJSON is the dynamic metadata given to libx265 (dhdr10-info): one scene of 12
// frames, in the JSON layout x265 reads.
const testHDR10PlusJSON = `{
  "JSONInfo": {"HDR10plusProfile": "B", "Version": "1.0"},
  "SceneInfo": [{
    "BezierCurveData": {"Anchors": [102, 205, 307, 410, 512, 614, 717, 819, 922], "KneePointX": 0, "KneePointY": 0},
    "LuminanceParameters": {
      "AverageRGB": 1000,
      "LuminanceDistributions": {"DistributionIndex": [1, 5, 10, 25, 50, 75, 90, 95, 99], "DistributionValues": [0, 100, 200, 300, 400, 500, 600, 700, 800]},
      "MaxScl": [4000, 4000, 4000]
    },
    "NumberOfWindows": 1, "TargetedSystemDisplayMaximumLuminance": 400,
    "SceneFrameIndex": 0, "SceneId": 0, "SequenceFrameIndex": 0
  }],
  "SceneInfoSummary": {"SceneFirstFrameIndex": [0], "SceneFrameNumbers": [12]},
  "ToolInfo": {"Tool": "test", "Version": "1.0"}
}
`

// TestHDRSideDataClips reads, for real, the HDR side data of clips made at test time, a PQ
// testsrc2 of 12 frames at 320x192 given a mastering display and a light level, one subtest per
// case:
//   - container: FFV1 in Matroska given them as input options (-mastering_display, -content_light):
//     both in its stream's side data and on its first frame, as ffmpeg's side data reads them
//     (17/25). An audio file gives no keyframe.
//   - SEI: libx265 given them as SEI (hdr10, master-display, max-cll), in Matroska: none in its
//     stream's side data, both on its first frame and in its bitstream, as the SEI holds them
//     (34000/50000), equal to the container case's by the numeric comparison, the bitstream
//     declaring the PQ triple; and that video in an MP4 file whose cover ffprobe lists first, and
//     in a Matroska file whose audio starts 0.3 s before it: the first frame and the bitstream read
//     are its video's.
//   - container alone: libx265 without SEI, given both in its Matroska colour by mkvpropedit: both
//     in its stream's side data and on its first decoded frame (ffmpeg's decoding gives a frame the
//     container's values where its bitstream holds none), none in its bitstream, which still
//     declares the PQ triple.
//   - disagreement: the SEI clip given other values by mkvpropedit (BT.2020's primaries, 4000 and
//     0.0001 cd/m², 2000 and 300): its stream holds mkvpropedit's, its first frame the SEI's, and
//     FrameThenStream gives the SEI's; a libx265 encode of it, given nothing, declares the SEI's in
//     its container and in its bitstream, which is why the frame's values come first.
//   - mid-GOP: the SEI clip encoded with a keyframe every 24 frames, 48 frames, its first packet
//     dropped by a stream copy: its first packet is no keyframe, its first 30 packets give its
//     keyframe alone, and the first frame read is that keyframe, holding the SEI, as the bitstream
//     read is.
//   - AV1: libsvtav1 encoding the container case: its bitstream's display, as the AV1 metadata OBU
//     holds it (44564/65536), equal to the container case's.
//   - HDR10+: libx265 given dynamic metadata (dhdr10-info): its first frame and FrameThenStream
//     carry HDR10+.
//
// Skipped without ffmpeg and ffprobe; a case skips without an encoder it needs, checked before it
// runs, the container alone and the disagreement cases without mkvpropedit, the HDR10+ case when
// ffmpeg's libx265 says it does not know dhdr10-info; any other failure of the commands making the
// clips fails the test.
func TestHDRSideDataClips(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	const (
		masterDisplay = "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)"
		source        = "testsrc2=size=320x192:rate=24:duration=0.5"
		pq            = "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le"
		seiParams     = "log-level=error:hdr10=1:master-display=" + masterDisplay + ":max-cll=1000,400"
	)
	wantDisplay := masteringDisplay(t, testDisplayReduced, testLuminanceReduced)
	wantLight := &LightLevel{MaxContent: 1000, MaxAverage: 400}
	sei := masteringDisplay(t, testDisplaySEI, testLuminanceSEI)
	wantSEI := HDRSideData{MasteringDisplay: sei, LightLevel: wantLight}
	pqTriple := func(t *testing.T, name string, frame FFProbeFrame) {
		t.Helper()
		if frame.ColorRange != "tv" || frame.ColorPrimaries != "bt2020" || frame.ColorTransfer != "smpte2084" || frame.ColorSpace != "bt2020nc" {
			t.Errorf("%s: declares %s, %s, %s, %s, want tv, bt2020, smpte2084, bt2020nc", name,
				frame.ColorRange, frame.ColorPrimaries, frame.ColorTransfer, frame.ColorSpace)
		}
	}
	makeContainer := func(t *testing.T) string {
		t.Helper()
		clip := filepath.Join(t.TempDir(), "container.mkv")
		hdrClipFFmpeg(t, ctx, "-mastering_display:v:0", masterDisplay, "-content_light:v:0", "1000,400",
			"-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "ffv1", clip)
		return clip
	}
	makeSEI := func(t *testing.T, extra string) string {
		t.Helper()
		clip := filepath.Join(t.TempDir(), "sei.mkv")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "libx265", "-x265-params", seiParams+extra, clip)
		return clip
	}
	mkvpropedit := func(t *testing.T, clip string, sets ...string) {
		t.Helper()
		args := []string{clip, "--edit", "track:v1"}
		for _, set := range sets {
			args = append(args, "--set", set)
		}
		if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVPropEdit, args...).CombinedOutput(); err != nil {
			t.Fatalf("mkvpropedit: %s\n%s", err, output)
		}
	}
	needMKVPropEdit := func(t *testing.T) {
		t.Helper()
		if _, err := exec.LookPath(mkvtoolnix.MKVPropEdit); err != nil {
			t.Skipf("%s not found: %s", mkvtoolnix.MKVPropEdit, err)
		}
	}

	t.Run("container", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "ffv1", "flac")
		a := readHDRClip(t, ctx, makeContainer(t), "")
		checkHDRSideData(t, "its stream", a.stream, HDRSideData{MasteringDisplay: wantDisplay, LightLevel: wantLight})
		checkHDRSideData(t, "its first frame", a.frame, HDRSideData{MasteringDisplay: wantDisplay, LightLevel: wantLight})
		pqTriple(t, "its first frame", a.frameRead)
		audio := filepath.Join(t.TempDir(), "audio.mka")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", "sine=duration=0.5", "-c:a", "flac", audio)
		if frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: audio}); err == nil || !strings.Contains(err.Error(), "gave no keyframe") {
			t.Errorf("an audio file: %+v and %v, want no keyframe", frame, err)
		}
	})

	t.Run("SEI", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "ffv1", "libx265", "png", "flac")
		clip := makeSEI(t, "")
		b := readHDRClip(t, ctx, clip, CodecVideoHEVC)
		checkHDRSideData(t, "its stream", b.stream, HDRSideData{})
		checkHDRSideData(t, "its first frame", b.frame, wantSEI)
		checkHDRSideData(t, "its bitstream", b.bitstream, wantSEI)
		pqTriple(t, "its bitstream", b.bitstreamRead)
		a := readHDRClip(t, ctx, makeContainer(t), "")
		if !b.bitstream.MasteringDisplay.Equal(a.stream.MasteringDisplay) {
			t.Errorf("the SEI %s and the container %s: different, want equal", b.bitstream.MasteringDisplay, a.stream.MasteringDisplay)
		}
		dir := t.TempDir()
		cover := filepath.Join(dir, "cover.png")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", cover)
		coverLast := filepath.Join(dir, "coverlast.mp4")
		withCoverMP4(t, ctx, clip, cover, coverLast)
		coverFirst := filepath.Join(dir, "coverfirst.mp4")
		coverFirstMP4(t, ctx, coverLast, coverFirst)
		late := filepath.Join(dir, "late.mkv")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", "sine=duration=1", "-itsoffset", "0.3", "-i", clip,
			"-map", "0:a", "-map", "1:v", "-c:a", "flac", "-c:v", "copy", late)
		for name, path := range map[string]string{"behind its cover": coverFirst, "after its audio": late} {
			r := readHDRClip(t, ctx, path, CodecVideoHEVC)
			checkHDRSideData(t, name+", its first frame", r.frame, wantSEI)
			checkHDRSideData(t, name+", its bitstream", r.bitstream, wantSEI)
		}
	})

	t.Run("container alone", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "libx265")
		needMKVPropEdit(t)
		clip := filepath.Join(t.TempDir(), "alone.mkv")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "libx265", "-x265-params", "log-level=error", clip)
		mkvpropedit(t, clip, "max-content-light=1000", "max-frame-light=400",
			"chromaticity-coordinates-red-x=0.68", "chromaticity-coordinates-red-y=0.32",
			"chromaticity-coordinates-green-x=0.265", "chromaticity-coordinates-green-y=0.69",
			"chromaticity-coordinates-blue-x=0.15", "chromaticity-coordinates-blue-y=0.06",
			"white-coordinates-x=0.3127", "white-coordinates-y=0.329",
			"max-luminance=1000", "min-luminance=0.005")
		c := readHDRClip(t, ctx, clip, CodecVideoHEVC)
		for name, data := range map[string]HDRSideData{"its stream": c.stream, "its first frame": c.frame} {
			if !data.MasteringDisplay.Equal(wantDisplay) || !data.LightLevel.Equal(wantLight) {
				t.Errorf("%s: %s and %s, want %s and %s", name, data.MasteringDisplay, data.LightLevel, wantDisplay, wantLight)
			}
		}
		checkHDRSideData(t, "its bitstream", c.bitstream, HDRSideData{})
		pqTriple(t, "its bitstream", c.bitstreamRead)
	})

	t.Run("disagreement", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "libx265")
		needMKVPropEdit(t)
		clip := makeSEI(t, "")
		mkvpropedit(t, clip, "max-content-light=2000", "max-frame-light=300",
			"chromaticity-coordinates-red-x=0.708", "chromaticity-coordinates-red-y=0.292",
			"chromaticity-coordinates-green-x=0.17", "chromaticity-coordinates-green-y=0.797",
			"chromaticity-coordinates-blue-x=0.131", "chromaticity-coordinates-blue-y=0.046",
			"white-coordinates-x=0.3127", "white-coordinates-y=0.329",
			"max-luminance=4000", "min-luminance=0.0001")
		other := masteringDisplay(t, []string{"708/1000", "292/1000", "170/1000", "797/1000", "131/1000", "46/1000", "3127/10000", "329/1000"},
			[]string{"1/10000", "4000/1"})
		otherLight := &LightLevel{MaxContent: 2000, MaxAverage: 300}
		d := readHDRClip(t, ctx, clip, CodecVideoHEVC)
		if !d.stream.MasteringDisplay.Equal(other) || !d.stream.LightLevel.Equal(otherLight) {
			t.Errorf("its stream: %s and %s, want mkvpropedit's %s and %s", d.stream.MasteringDisplay, d.stream.LightLevel, other, otherLight)
		}
		checkHDRSideData(t, "its first frame", d.frame, wantSEI)
		checkHDRSideData(t, "its bitstream", d.bitstream, wantSEI)
		file := FrameThenStream(d.frame, d.stream)
		checkHDRSideData(t, "FrameThenStream", file, wantSEI)
		encode := filepath.Join(t.TempDir(), "encode.mkv")
		hdrClipFFmpeg(t, ctx, "-i", clip, "-map", "0:V:0", "-c:v", "libx265", "-x265-params", "log-level=error", encode)
		e := readHDRClip(t, ctx, encode, CodecVideoHEVC)
		for name, data := range map[string]HDRSideData{"the encode's stream": e.stream, "the encode's bitstream": e.bitstream} {
			if !data.MasteringDisplay.Equal(file.MasteringDisplay) || !data.LightLevel.Equal(file.LightLevel) {
				t.Errorf("%s: %s and %s, want FrameThenStream's %s and %s", name, data.MasteringDisplay, data.LightLevel,
					file.MasteringDisplay, file.LightLevel)
			}
		}
	})

	t.Run("mid-GOP", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "libx265")
		dir := t.TempDir()
		whole := filepath.Join(dir, "whole.mkv")
		hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=2", "-vf", pq, "-c:v", "libx265",
			"-x265-params", seiParams+":keyint=24:min-keyint=24", whole)
		cut := filepath.Join(dir, "cut.mkv")
		hdrClipFFmpeg(t, ctx, "-i", whole, "-map", "0:V:0", "-c", "copy", "-bsf:v", `noise=drop=lt(n\,1)`, cut)
		flags, err := exec.CommandContext(ctx, FFProbeBinary, "-loglevel", "error", "-select_streams", "V:0",
			"-read_intervals", "%+#1", "-show_entries", "packet=flags", "-of", "csv=p=0", cut).CombinedOutput()
		if err != nil {
			t.Fatalf("ffprobe the first packet: %s\n%s", err, flags)
		}
		if text := strings.TrimSpace(string(flags)); text == "" || strings.Contains(text, "K") {
			t.Fatalf("the first packet of the cut clip: flags %q, want one packet and no keyframe", text)
		}
		// The 30 first packets hold the keyframe 23 packets on and 6 frames after it, which a decoder
		// reading every frame gives too.
		keyframes, err := firstKeyframes(ctx, FirstFrameSideDataConfig{Path: cut}, 30)
		if err != nil {
			t.Fatalf("the keyframes of its first 30 packets: %s", err)
		}
		if len(keyframes) != 1 || keyframes[0].KeyFrame != 1 {
			t.Errorf("its first 30 packets gave %d frames, want its keyframe alone", len(keyframes))
		}
		r := readHDRClip(t, ctx, cut, CodecVideoHEVC)
		checkHDRSideData(t, "its first frame", r.frame, wantSEI)
		checkHDRSideData(t, "its bitstream", r.bitstream, wantSEI)
		pqTriple(t, "its first frame", r.frameRead)
	})

	t.Run("AV1", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "ffv1", "libsvtav1")
		clip := filepath.Join(t.TempDir(), "av1.mkv")
		hdrClipFFmpeg(t, ctx, "-i", makeContainer(t), "-map", "0:V:0", "-c:v", "libsvtav1", "-preset", "12", "-qp", "40",
			"-svtav1-params", "enable-hdr=1", clip)
		av1 := readHDRClip(t, ctx, clip, CodecVideoAV1)
		if av1.bitstream.MasteringDisplay == nil || av1.bitstream.MasteringDisplay.Red.X == nil ||
			av1.bitstream.MasteringDisplay.Red.X.Cmp(rat(t, "44564/65536")) != 0 {
			t.Errorf("the AV1 bitstream: %s, want a red x of 44564/65536", av1.bitstream.MasteringDisplay)
		}
		if !av1.bitstream.MasteringDisplay.Equal(wantDisplay) || !av1.bitstream.LightLevel.Equal(wantLight) {
			t.Errorf("the AV1 bitstream: %s and %s, want %s and %s", av1.bitstream.MasteringDisplay, av1.bitstream.LightLevel, wantDisplay, wantLight)
		}
		pqTriple(t, "the AV1 bitstream", av1.bitstreamRead)
	})

	t.Run("HDR10+", func(t *testing.T) {
		hdrClipNeeds(t, encoders, "libx265")
		// ffmpeg runs in the directory of the JSON file, named relatively: x265-params separates its
		// options with ':', which an absolute path on Windows holds.
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "hdr10plus.json"), []byte(testHDR10PlusJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "warning", "-nostdin", "-y", "-f", "lavfi", "-i", source,
			"-vf", pq, "-c:v", "libx265", "-x265-params", "log-level=error:hdr10=1:dhdr10-info=hdr10plus.json", "hdr10plus.mkv")
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if strings.Contains(string(output), "Unknown option: dhdr10-info.") {
			t.Skipf("ffmpeg's libx265 does not know dhdr10-info:\n%s", output)
		}
		if err != nil {
			t.Fatalf("ffmpeg: %s\n%s", err, output)
		}
		r := readHDRClip(t, ctx, filepath.Join(dir, "hdr10plus.mkv"), "")
		if !r.frame.HDR10Plus {
			t.Errorf("its first frame: no HDR10+ in %+v", r.frameRead.SideDataList)
		}
		if !FrameThenStream(r.frame, r.stream).HDR10Plus {
			t.Error("FrameThenStream: no HDR10+")
		}
	})
}
