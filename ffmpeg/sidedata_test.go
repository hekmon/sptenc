package ffmpeg

import (
	"context"
	"encoding/json"
	"math/big"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
// options, a libx265 encode given them as SEI, and the first frame and stream of a UHD Blu-ray
// remux carrying Dolby Vision profile 7 (its frame's Dolby Vision metadata cut to a few of its keys
// and lists). The profile 5 record and the HDR10+ entries were written for the test, no file
// carrying them having been probed: their keys are the profile 7 record's and the names the two
// builds hold.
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
			{"side_data_type": "Mastering display metadata", "red_x": "35400/50000", "red_y": "14600/50000",
			 "green_x": "8500/50000", "green_y": "39850/50000", "blue_x": "6550/50000", "blue_y": "2300/50000",
			 "white_point_x": "15635/50000", "white_point_y": "16450/50000", "min_luminance": "1/10000",
			 "max_luminance": "10000000/10000"},
			{"side_data_type": "Content light level metadata", "max_content": 996, "max_average": 249},
			{"side_data_type": "Dolby Vision RPU Data"},
			{"side_data_type": "Dolby Vision Metadata", "rpu_type": 2, "rpu_format": 18, "vdr_rpu_profile": 1,
			 "components": [{"pieces": [{"mapping_idc": 0, "poly_order": 1, "poly_coef": [0, 8388608]}],
			 "vdr_in_max": 8388608}], "ycc_to_rgb_matrix": "9574/8192 0/8192 13802/8192",
			 "source_min_pq": 7, "source_max_pq": 3079, "source_diagonal": 42}]}]}`
	reportStreamDVProfile5 = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0,
			 "dv_profile": 5, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 1,
			 "dv_bl_signal_compatibility_id": 0, "dv_md_compression": "none"}]}]}`
	reportFrameHDR10Plus = `{"frames": [{"stream_index": 0, "color_transfer": "smpte2084",
		"side_data_list": [
			{"side_data_type": "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "application_version": 1,
			 "num_windows": 1, "targeted_system_display_maximum_luminance": "400/1", "maxscl": ["0/100000"]}]}]}`
	reportStreamHDR10Plus = `{"streams": [{"index": 0, "codec_type": "video", "color_transfer": "smpte2084",
		"side_data_list": [{"side_data_type": "HDR10+ Dynamic Metadata (SMPTE 2094-40)"}]}]}`
)

// TestReadHDRSideData reads the HDR side data of literal ffprobe reports: a stream's mastering
// display and light level, the same declaration on a frame as an HEVC SEI holds it, the Dolby
// Vision records of profile 7 compatibility 6 and of profile 5 compatibility 0, a Dolby Vision RPU
// beside a frame's static metadata and under each of its names alone, HDR10+ under each of its
// names, a display declaring its
// luminances alone, and an entry of a type sptenc does not know holding keys of the mastering
// display and of the light level as other JSON types, ignored.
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
		{"a frame carrying a Dolby Vision RPU", frameSideData, reportFrameDVProfile7, HDRSideData{
			MasteringDisplay: masteringDisplay(t,
				[]string{"35400/50000", "14600/50000", "8500/50000", "39850/50000", "6550/50000", "2300/50000", "15635/50000", "16450/50000"},
				[]string{"1/10000", "10000000/10000"}),
			LightLevel:     &LightLevel{MaxContent: 996, MaxAverage: 249},
			DolbyVisionRPU: true,
		}},
		{"a Dolby Vision RPU as its bytes alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Dolby Vision RPU Data"}]}]}`,
			HDRSideData{DolbyVisionRPU: true}},
		{"a Dolby Vision RPU as its metadata alone", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Dolby Vision Metadata", "rpu_type": 2}]}]}`,
			HDRSideData{DolbyVisionRPU: true}},
		{"HDR10+ on a frame", frameSideData, reportFrameHDR10Plus, HDRSideData{HDR10Plus: true}},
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
		{"a type sptenc does not know", frameSideData, `{"frames": [{"side_data_list": [{"side_data_type": "Some future metadata",
			"red_x": 3, "max_luminance": [1, 2], "max_content": "high", "dv_profile": "eight"}]}]}`, HDRSideData{}},
	} {
		got, err := tc.read(t, tc.report)
		if err != nil {
			t.Errorf("%s: %s", tc.name, err)
			continue
		}
		checkHDRSideData(t, tc.name, got, tc.want)
	}
}

// TestReadHDRSideDataRefusals holds the entries of an HDR kind ReadHDRSideData can not read, each
// refused naming its kind and what is wrong: a chromaticity given without the others of its group,
// a value that is not a rational, a rational of denominator 0, a light level missing a value, a
// Dolby Vision configuration record missing its compatibility id, which would otherwise read as 0
// (profile 5's), and an entry of each kind printing its keys as another JSON type, in a frame's
// list and in a stream's: the report decodes all the same, as the probe of every command does.
func TestReadHDRSideDataRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string
		want  []string
	}{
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
		}
	}
}

// TestStreamThenFrame holds the kind by kind reading of a file's HDR side data: a stream holding the
// Dolby Vision record and its frame the mastering display and the light level (the reading of a
// Dolby Vision profile 7 UHD Blu-ray remux) gives all three; a stream holding a mastering display
// keeps it over the frame's; a light level of 0 and 0 in the stream gives way to the frame's; the
// RPU and HDR10+ come from wherever they are.
func TestStreamThenFrame(t *testing.T) {
	read := func(read func(*testing.T, string) (HDRSideData, error), report string) HDRSideData {
		data, err := read(t, report)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	dvStream := read(streamSideData, reportStreamDVProfile7)
	dvFrame := read(frameSideData, reportFrameDVProfile7)
	checkHDRSideData(t, "the record in the stream, the static metadata on the frame", StreamThenFrame(dvStream, dvFrame), HDRSideData{
		MasteringDisplay: dvFrame.MasteringDisplay,
		LightLevel:       &LightLevel{MaxContent: 996, MaxAverage: 249},
		DolbyVision:      dvStream.DolbyVision,
		DolbyVisionRPU:   true,
	})
	static := read(streamSideData, reportStreamStatic)
	checkHDRSideData(t, "the stream's static metadata over the frame's", StreamThenFrame(static, dvFrame), HDRSideData{
		MasteringDisplay: static.MasteringDisplay,
		LightLevel:       static.LightLevel,
		DolbyVisionRPU:   true,
	})
	zero := HDRSideData{MasteringDisplay: static.MasteringDisplay, LightLevel: &LightLevel{}}
	checkHDRSideData(t, "a light level of 0 and 0 in the stream", StreamThenFrame(zero, dvFrame), HDRSideData{
		MasteringDisplay: static.MasteringDisplay,
		LightLevel:       dvFrame.LightLevel,
		DolbyVisionRPU:   true,
	})
	checkHDRSideData(t, "HDR10+ in the stream", StreamThenFrame(read(streamSideData, reportStreamHDR10Plus), HDRSideData{}), HDRSideData{HDR10Plus: true})
	checkHDRSideData(t, "HDR10+ on the frame", StreamThenFrame(HDRSideData{}, read(frameSideData, reportFrameHDR10Plus)), HDRSideData{HDR10Plus: true})
	checkHDRSideData(t, "nothing", StreamThenFrame(HDRSideData{}, HDRSideData{}), HDRSideData{})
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

// hdrClipFFmpeg runs ffmpeg with args for a test clip, skipping the test when it fails, what the
// clip needs (named by needs) being missing from this ffmpeg.
func hdrClipFFmpeg(t *testing.T, ctx context.Context, needs string, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Skipf("can not make the clips (%s needed): %s\n%s", needs, err, output)
	}
}

// TestHDRSideDataClips reads, for real, the HDR side data of clips made at test time, a PQ
// testsrc2 of 12 frames at 320x192 given a mastering display and a light level:
//   - (a) FFV1 in Matroska given them as input options (-mastering_display, -content_light): both
//     in its stream's side data and on its first frame, as ffmpeg's side data reads them (17/25).
//   - (b) libx265 given them as SEI (hdr10, master-display, max-cll), in Matroska: none in its
//     stream's side data, both on its first frame and in its bitstream, as the SEI holds them
//     (34000/50000), equal to (a)'s by the numeric comparison, the bitstream declaring the PQ triple.
//   - (c) libx265 without SEI, given both in its Matroska colour by mkvpropedit: both in its
//     stream's side data and on its first decoded frame (the Matroska demuxer giving the frames the
//     container's), none in its bitstream, which still declares the PQ triple.
//   - (b)'s video in an MP4 file whose cover ffprobe lists first, and in a Matroska file whose audio
//     starts 0.3 s before it: the first frame and the bitstream read are its video's.
//   - libsvtav1 encoding (a): its bitstream's display, as the AV1 metadata OBU holds it (44564/65536),
//     equal to (a)'s.
//
// An audio file gives no frame. Skipped without ffmpeg and ffprobe; (b) and the cases built on it
// without libx265, (c) without mkvpropedit, the AV1 case without libsvtav1.
func TestHDRSideDataClips(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	const (
		masterDisplay = "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)"
		source        = "testsrc2=size=320x192:rate=24:duration=0.5"
		pq            = "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le"
	)
	wantDisplay := masteringDisplay(t, testDisplayReduced, testLuminanceReduced)
	wantLight := &LightLevel{MaxContent: 1000, MaxAverage: 400}
	pqTriple := func(name string, frame FFProbeFrame) {
		t.Helper()
		if frame.ColorRange != "tv" || frame.ColorPrimaries != "bt2020" || frame.ColorTransfer != "smpte2084" || frame.ColorSpace != "bt2020nc" {
			t.Errorf("%s: declares %s, %s, %s, %s, want tv, bt2020, smpte2084, bt2020nc", name,
				frame.ColorRange, frame.ColorPrimaries, frame.ColorTransfer, frame.ColorSpace)
		}
	}
	type reading struct {
		stream, frame, bitstream HDRSideData
		frameRead, bitstreamRead FFProbeFrame
	}
	readFile := func(path string, codec CodecName) (r reading) {
		t.Helper()
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatalf("probe %s: %s", filepath.Base(path), err)
		}
		video := stats.VideoTrackSkippingCovers()
		if video == nil {
			t.Fatalf("%s: no video stream", filepath.Base(path))
		}
		if r.stream, err = ReadHDRSideData(video.SideDataList); err != nil {
			t.Fatalf("%s, its stream: %s", filepath.Base(path), err)
		}
		if r.frameRead, err = FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: path}); err != nil {
			t.Fatalf("%s, its first frame: %s", filepath.Base(path), err)
		}
		if r.frameRead.StreamIndex != video.Index {
			t.Errorf("%s: the first frame read is of stream %d, its video is stream %d", filepath.Base(path), r.frameRead.StreamIndex, video.Index)
		}
		if r.frame, err = ReadHDRSideData(r.frameRead.SideDataList); err != nil {
			t.Fatalf("%s, its first frame: %s", filepath.Base(path), err)
		}
		if codec == "" {
			return
		}
		if r.bitstreamRead, err = BitstreamSideData(ctx, BitstreamSideDataConfig{Path: path, Codec: codec, TempDir: dir}); err != nil {
			t.Fatalf("%s, its bitstream: %s", filepath.Base(path), err)
		}
		if r.bitstream, err = ReadHDRSideData(r.bitstreamRead.SideDataList); err != nil {
			t.Fatalf("%s, its bitstream: %s", filepath.Base(path), err)
		}
		return
	}

	// (a) container metadata, from ffmpeg's input options
	clipA := filepath.Join(dir, "a.mkv")
	hdrClipFFmpeg(t, ctx, "ffv1, lavfi", "-mastering_display:v:0", masterDisplay, "-content_light:v:0", "1000,400",
		"-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "ffv1", clipA)
	a := readFile(clipA, "")
	checkHDRSideData(t, "(a), its stream", a.stream, HDRSideData{MasteringDisplay: wantDisplay, LightLevel: wantLight})
	checkHDRSideData(t, "(a), its first frame", a.frame, HDRSideData{MasteringDisplay: wantDisplay, LightLevel: wantLight})
	pqTriple("(a), its first frame", a.frameRead)
	audio := filepath.Join(dir, "audio.mka")
	hdrClipFFmpeg(t, ctx, "flac", "-f", "lavfi", "-i", "sine=duration=0.5", "-c:a", "flac", audio)
	if frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: audio}); err == nil || !strings.Contains(err.Error(), "gave no frame") {
		t.Errorf("an audio file: %+v and %v, want no frame", frame, err)
	}

	// (b) bitstream metadata, from libx265's SEI
	clipB := filepath.Join(dir, "b.mkv")
	hdrClipFFmpeg(t, ctx, "libx265", "-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "libx265",
		"-x265-params", "log-level=error:hdr10=1:master-display="+masterDisplay+":max-cll=1000,400", clipB)
	b := readFile(clipB, CodecVideoHEVC)
	checkHDRSideData(t, "(b), its stream", b.stream, HDRSideData{})
	sei := masteringDisplay(t, testDisplaySEI, testLuminanceSEI)
	checkHDRSideData(t, "(b), its first frame", b.frame, HDRSideData{MasteringDisplay: sei, LightLevel: wantLight})
	checkHDRSideData(t, "(b), its bitstream", b.bitstream, HDRSideData{MasteringDisplay: sei, LightLevel: wantLight})
	pqTriple("(b), its bitstream", b.bitstreamRead)
	if !b.bitstream.MasteringDisplay.Equal(a.stream.MasteringDisplay) {
		t.Errorf("(b)'s SEI %s and (a)'s container %s: different, want equal", b.bitstream.MasteringDisplay, a.stream.MasteringDisplay)
	}

	// (b)'s video in an MP4 file whose cover is listed first, and after an audio stream starting
	// before it
	cover := filepath.Join(dir, "cover.png")
	hdrClipFFmpeg(t, ctx, "png", "-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", cover)
	coverLast := filepath.Join(dir, "coverlast.mp4")
	withCoverMP4(t, ctx, clipB, cover, coverLast)
	coverFirst := filepath.Join(dir, "coverfirst.mp4")
	coverFirstMP4(t, ctx, coverLast, coverFirst)
	late := filepath.Join(dir, "late.mkv")
	hdrClipFFmpeg(t, ctx, "flac", "-f", "lavfi", "-i", "sine=duration=1", "-itsoffset", "0.3", "-i", clipB,
		"-map", "0:a", "-map", "1:v", "-c:a", "flac", "-c:v", "copy", late)
	for name, path := range map[string]string{"(b) behind its cover": coverFirst, "(b) after its audio": late} {
		r := readFile(path, CodecVideoHEVC)
		checkHDRSideData(t, name+", its first frame", r.frame, HDRSideData{MasteringDisplay: sei, LightLevel: wantLight})
		checkHDRSideData(t, name+", its bitstream", r.bitstream, HDRSideData{MasteringDisplay: sei, LightLevel: wantLight})
	}

	// (c) container metadata alone, from mkvpropedit
	if _, err := exec.LookPath("mkvpropedit"); err != nil {
		t.Logf("(c) not run: mkvpropedit not found: %s", err)
	} else {
		clipC := filepath.Join(dir, "c.mkv")
		hdrClipFFmpeg(t, ctx, "libx265", "-f", "lavfi", "-i", source, "-vf", pq, "-c:v", "libx265", "-x265-params", "log-level=error", clipC)
		if output, err := exec.CommandContext(ctx, "mkvpropedit", clipC, "--edit", "track:v1",
			"--set", "max-content-light=1000", "--set", "max-frame-light=400",
			"--set", "chromaticity-coordinates-red-x=0.68", "--set", "chromaticity-coordinates-red-y=0.32",
			"--set", "chromaticity-coordinates-green-x=0.265", "--set", "chromaticity-coordinates-green-y=0.69",
			"--set", "chromaticity-coordinates-blue-x=0.15", "--set", "chromaticity-coordinates-blue-y=0.06",
			"--set", "white-coordinates-x=0.3127", "--set", "white-coordinates-y=0.329",
			"--set", "max-luminance=1000", "--set", "min-luminance=0.005").CombinedOutput(); err != nil {
			t.Fatalf("mkvpropedit: %s\n%s", err, output)
		}
		c := readFile(clipC, CodecVideoHEVC)
		for name, data := range map[string]HDRSideData{"(c), its stream": c.stream, "(c), its first frame": c.frame} {
			if !data.MasteringDisplay.Equal(wantDisplay) || !data.LightLevel.Equal(wantLight) {
				t.Errorf("%s: %s and %s, want %s and %s", name, data.MasteringDisplay, data.LightLevel, wantDisplay, wantLight)
			}
		}
		checkHDRSideData(t, "(c), its bitstream", c.bitstream, HDRSideData{})
		pqTriple("(c), its bitstream", c.bitstreamRead)
	}

	// libsvtav1: the AV1 metadata OBU
	clipAV1 := filepath.Join(dir, "av1.mkv")
	hdrClipFFmpeg(t, ctx, "libsvtav1", "-i", clipA, "-map", "0:V:0", "-c:v", "libsvtav1", "-preset", "12", "-qp", "40",
		"-svtav1-params", "enable-hdr=1", clipAV1)
	av1 := readFile(clipAV1, CodecVideoAV1)
	if av1.bitstream.MasteringDisplay == nil || av1.bitstream.MasteringDisplay.Red.X.Cmp(rat(t, "44564/65536")) != 0 {
		t.Errorf("the AV1 bitstream: %s, want a red x of 44564/65536", av1.bitstream.MasteringDisplay)
	}
	if !av1.bitstream.MasteringDisplay.Equal(wantDisplay) || !av1.bitstream.LightLevel.Equal(wantLight) {
		t.Errorf("the AV1 bitstream: %s and %s, want %s and %s", av1.bitstream.MasteringDisplay, av1.bitstream.LightLevel, wantDisplay, wantLight)
	}
	pqTriple("the AV1 bitstream", av1.bitstreamRead)
}
