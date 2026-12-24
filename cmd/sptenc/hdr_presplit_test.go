package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/metadata"
)

// testHDRMasteringOther and testHDRLightLevelOther are a mastering display and a light level other
// than testHDR10Mastering and testHDR10LightLevel: a maximum luminance of 4000 cd/m² instead of 1000,
// a MaxCLL of 4000 instead of 1000.
const (
	testHDRMasteringOther  = "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(40000000,50)"
	testHDRLightLevelOther = "4000,400"
)

// testPQSegment makes a segment of 12 frames of 64x64 (testsrc2, FFV1 10-bit 4:2:0 in Matroska)
// declaring BT.2020's primaries and matrix, the limited range and the transfer given, with the
// mastering display and the light level given in its container (ffmpeg's -mastering_display and
// -content_light input options, none when empty), and checks that its stream declares the transfer
// and each of them given.
func testPQSegment(t *testing.T, ctx context.Context, dir, name, transfer, mastering, lightLevel string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	path := filepath.Join(dir, name)
	args := []string{"-loglevel", "error", "-nostdin", "-y"}
	if mastering != "" {
		args = append(args, "-mastering_display:v:0", mastering)
	}
	if lightLevel != "" {
		args = append(args, "-content_light:v:0", lightLevel)
	}
	args = append(args, "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1", path)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	video := stats.VideoTrack()
	if video == nil || video.ColorTransfer != transfer {
		t.Fatalf("%s does not declare the %s transfer: %+v", name, transfer, video)
	}
	data, err := ffmpeg.ReadHDRSideData(video.SideDataList)
	if err != nil || data.MasteringDisplay.None() != (mastering == "") || data.LightLevel.None() != (lightLevel == "") {
		t.Fatalf("%s does not declare the mastering display %q and the light level %q in its stream: %+v (%v)",
			name, mastering, lightLevel, data, err)
	}
	return path
}

// testX265PQSegment makes a segment of testPQSegment's kind encoded with libx265, the mastering
// display given in its SEI alone (master-display, which makes libx265 write a light level of 0 and
// 0 beside it): its stream declares none. It skips the test when ffmpeg has no libx265.
func testX265PQSegment(t *testing.T, ctx context.Context, dir, name, mastering string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error:master-display="+mastering, path).CombinedOutput()
	if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
		t.Skipf("ffmpeg has no libx265:\n%s", output)
	}
	if err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	if video := stats.VideoTrack(); video == nil || len(video.SideDataList) != 0 {
		t.Fatalf("%s: want a stream declaring no side data, got %+v", name, video)
	}
	return path
}

// testHDR10PlusClip makes a clip of libx265 given HDR10+ dynamic metadata (dhdr10-info, see
// testHDR10PlusChildJSON), PQ with BT.2020's primaries and matrix, of the size and duration given at
// 24 fps, and checks that its first frame carries HDR10+. It skips the test when ffmpeg has no
// libx265, or a libx265 that does not know dhdr10-info.
func testHDR10PlusClip(t *testing.T, ctx context.Context, dir, name, size, duration string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	// ffmpeg runs in the directory of the JSON file, named relatively: x265-params separates its
	// options with ':', which an absolute path on Windows holds
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "hdr10plus.json"), []byte(testHDR10PlusChildJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	cmd := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size="+size+":rate=24:duration="+duration+",setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error:hdr10=1:dhdr10-info=hdr10plus.json", path)
	cmd.Dir = work
	output, err := cmd.CombinedOutput()
	if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) || bytes.Contains(output, []byte("Unknown option: dhdr10-info.")) {
		t.Skipf("ffmpeg can not write HDR10+ with libx265:\n%s", output)
	}
	if err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	frame, err := ffmpeg.FirstFrameSideData(ctx, ffmpeg.FirstFrameSideDataConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to read the first frame of %s: %s", name, err)
	}
	if data, err := ffmpeg.ReadHDRSideData(frame.SideDataList); err != nil || !data.HDR10Plus {
		t.Fatalf("%s: want its first frame carrying HDR10+, got %+v (%v)", name, frame.SideDataList, err)
	}
	return path
}

// testHDR10PlusChildJSON is the dynamic metadata testHDR10PlusClip gives libx265: one scene, in the
// JSON layout x265 reads (that of the ffmpeg package's tests).
const testHDR10PlusChildJSON = `{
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

// testHDRSideData reads a literal side data list (see ffmpeg.ReadHDRSideData), each entry as ffprobe
// prints it.
func testHDRSideData(t *testing.T, entries ...string) ffmpeg.HDRSideData {
	t.Helper()
	stream := hdrTestStream(t, fmt.Sprintf(`{"side_data_list": [%s]}`, strings.Join(entries, ", ")))
	data, err := ffmpeg.ReadHDRSideData(stream.SideDataList)
	if err != nil {
		t.Fatalf("read %v: %s", entries, err)
	}
	return data
}

// TestSegmentHDRDifference holds the comparison of the HDR metadata of two PQ segments of a
// directory on literal side data: values alike, a light level of 0 and 0 against none and a Dolby
// Vision RPU against a configuration record (both Dolby Vision) accepted in both orders; another
// mastering display, another light level, one declared against none in both orders, Dolby Vision
// and HDR10+ carried by one alone in both orders, refused naming both segments, what each declares
// and the property; a segment differing in the mastering display and the light level refused on the
// mastering display.
func TestSegmentHDRDifference(t *testing.T) {
	const name, firstName = "seg_02.mkv", "seg_01.mkv"
	var (
		mastering      = testHDRSideData(t, hdrTestMastering)
		masteringOther = testHDRSideData(t, strings.Replace(hdrTestMastering, `"max_luminance": "1000/1"`, `"max_luminance": "4000/1"`, 1))
		light          = testHDRSideData(t, hdrTestMastering, hdrTestLightLevel)
		light0         = testHDRSideData(t, hdrTestMastering, hdrTestLightLevel0)
		lightOther     = testHDRSideData(t, hdrTestMastering, `{"side_data_type": "Content light level metadata", "max_content": 4000, "max_average": 400}`)
		bothOther      = testHDRSideData(t, strings.Replace(hdrTestMastering, `"max_luminance": "1000/1"`, `"max_luminance": "4000/1"`, 1),
			`{"side_data_type": "Content light level metadata", "max_content": 4000, "max_average": 400}`)
		record = testHDRSideData(t, fmt.Sprintf(hdrTestDVRecord, 7, 6))
		rpu    = ffmpeg.HDRSideData{DolbyVisionRPU: true}
		plus   = ffmpeg.HDRSideData{HDR10Plus: true}
	)
	for _, tc := range []struct {
		name          string
		segment, with ffmpeg.HDRSideData
		refusal       string // empty: accepted in both orders
	}{
		{name: "alike", segment: light, with: light},
		{name: "none", segment: ffmpeg.HDRSideData{}, with: ffmpeg.HDRSideData{}},
		{name: "a light level of 0 and 0 against none", segment: light0, with: mastering},
		{name: "a Dolby Vision RPU against a configuration record", segment: rpu, with: record},
		{name: "another mastering display", segment: masteringOther, with: mastering,
			refusal: "segment seg_02.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where seg_01.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the segments of a directory must all declare the same mastering display"},
		{name: "a mastering display against none", segment: ffmpeg.HDRSideData{}, with: mastering,
			refusal: "segment seg_02.mkv declares no mastering display where seg_01.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the segments of a directory must all declare the same mastering display"},
		{name: "another light level", segment: lightOther, with: light,
			refusal: "segment seg_02.mkv declares the content light level MaxCLL 4000, MaxFALL 400 cd/m² where seg_01.mkv declares the content light level MaxCLL 1000, MaxFALL 400 cd/m²: the segments of a directory must all declare the same content light level"},
		{name: "a light level against 0 and 0", segment: light, with: light0,
			refusal: "segment seg_02.mkv declares the content light level MaxCLL 1000, MaxFALL 400 cd/m² where seg_01.mkv declares no content light level: the segments of a directory must all declare the same content light level"},
		{name: "Dolby Vision against none", segment: record, with: ffmpeg.HDRSideData{},
			refusal: "segment seg_02.mkv carries Dolby Vision dynamic metadata where seg_01.mkv carries no Dolby Vision dynamic metadata: the segments of a directory must all carry the same dynamic metadata"},
		{name: "a Dolby Vision RPU against none", segment: rpu, with: ffmpeg.HDRSideData{},
			refusal: "segment seg_02.mkv carries Dolby Vision dynamic metadata where seg_01.mkv carries no Dolby Vision dynamic metadata: the segments of a directory must all carry the same dynamic metadata"},
		{name: "HDR10+ against none", segment: plus, with: ffmpeg.HDRSideData{},
			refusal: "segment seg_02.mkv carries HDR10+ dynamic metadata where seg_01.mkv carries no HDR10+ dynamic metadata: the segments of a directory must all carry the same dynamic metadata"},
		{name: "the mastering display and the light level", segment: bothOther, with: light,
			refusal: "must all declare the same mastering display"},
	} {
		err := segmentHDRDifference(name, firstName, tc.segment, tc.with)
		reversed := segmentHDRDifference(name, firstName, tc.with, tc.segment)
		if tc.refusal == "" {
			if err != nil || reversed != nil {
				t.Errorf("%s: want accepted in both orders, got %v and %v", tc.name, err, reversed)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
		if reversed == nil {
			t.Errorf("%s, the other order: want refused, got accepted", tc.name)
		}
	}
}

// TestProbePreSplitSegmentsHDRMetadata probes real directories of PQ segments: segments declaring
// the same mastering display and light level accepted; another mastering display, a segment
// declaring none among segments declaring one, and another light level each refused, in both
// orders, naming the property; a segment differing in its transfer and its mastering display refused
// on its transfer, the comparison sitting after it; two libx265 segments holding other mastering
// displays in their SEI alone, which their streams do not declare, refused, the comparison reading
// their first frames; SDR segments declaring other mastering displays accepted, the comparison
// being made for PQ segments alone; and a segment whose first frame does not decode refused, its HDR
// metadata not read.
func TestProbePreSplitSegmentsHDRMetadata(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pq := func(name, mastering, lightLevel string) string {
		return testPQSegment(t, ctx, dir, name, "smpte2084", mastering, lightLevel)
	}
	var (
		reference = pq("reference.mkv", testHDR10Mastering, testHDR10LightLevel)
		alike     = pq("alike.mkv", testHDR10Mastering, testHDR10LightLevel)
		mastering = pq("mastering.mkv", testHDRMasteringOther, testHDR10LightLevel)
		none      = pq("none.mkv", "", testHDR10LightLevel)
		light     = pq("light.mkv", testHDR10Mastering, testHDRLightLevelOther)
		hlg       = testPQSegment(t, ctx, dir, "hlg.mkv", "arib-std-b67", testHDRMasteringOther, testHDR10LightLevel)
		sdr       = testPQSegment(t, ctx, dir, "sdr.mkv", "bt709", testHDR10Mastering, testHDR10LightLevel)
		sdrOther  = testPQSegment(t, ctx, dir, "sdr_other.mkv", "bt709", testHDRMasteringOther, testHDRLightLevelOther)
	)
	for _, tc := range []struct {
		name     string
		segments []string
		refusal  string // empty: accepted
	}{
		{name: "alike", segments: []string{reference, alike, alike}},
		{name: "another mastering display", segments: []string{reference, mastering},
			refusal: "segment mastering.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where reference.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the segments of a directory must all declare the same mastering display"},
		{name: "another mastering display first", segments: []string{mastering, reference},
			refusal: "segment reference.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005) where mastering.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005): the segments of a directory must all declare the same mastering display"},
		{name: "none among declared", segments: []string{reference, alike, none},
			refusal: "segment none.mkv declares no mastering display where reference.mkv declares the mastering display"},
		{name: "declared among none", segments: []string{none, reference},
			refusal: "segment reference.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005) where none.mkv declares no mastering display"},
		{name: "another light level", segments: []string{reference, light},
			refusal: "segment light.mkv declares the content light level MaxCLL 4000, MaxFALL 400 cd/m² where reference.mkv declares the content light level MaxCLL 1000, MaxFALL 400 cd/m²: the segments of a directory must all declare the same content light level"},
		{name: "another light level first", segments: []string{light, reference},
			refusal: "must all declare the same content light level"},
		{name: "another transfer and another mastering display", segments: []string{reference, hlg},
			refusal: "segment hlg.mkv declares the arib-std-b67 transfer where reference.mkv declares the smpte2084 transfer: the segments of a directory must all declare the same transfer"},
		{name: "SDR segments of other mastering displays", segments: []string{sdr, sdrOther}},
	} {
		_, _, err := probePreSplitSegments(ctx, tc.segments, false)
		switch {
		case tc.refusal == "" && err != nil:
			t.Errorf("%s: want accepted, got %s", tc.name, err)
		case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
	// a segment whose first frame does not decode, its bytes from 40 past its first cluster to 300
	// before its end zeroed: its stream probes as the others', and its HDR metadata can not be read
	data, err := os.ReadFile(alike)
	if err != nil {
		t.Fatal(err)
	}
	cluster := bytes.Index(data, []byte{0x1F, 0x43, 0xB6, 0x75}) // the ID of a Matroska cluster
	if cluster < 0 || cluster+40 >= len(data)-300 {
		t.Fatalf("no cluster to damage in %s (%d bytes, cluster at %d)", alike, len(data), cluster)
	}
	clear(data[cluster+40 : len(data)-300])
	damaged := filepath.Join(dir, "damaged.mkv")
	if err = os.WriteFile(damaged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	const unread = "failed to read the HDR metadata of the first frame of segment damaged.mkv: "
	if _, _, err = probePreSplitSegments(ctx, []string{reference, damaged}, false); err == nil || !strings.HasPrefix(err.Error(), unread) {
		t.Errorf("a segment whose first frame does not decode: want %q, got %v", unread, err)
	}
	t.Run("SEI alone", func(t *testing.T) {
		first := testX265PQSegment(t, ctx, dir, "sei_1000.mkv", testHDR10Mastering)
		other := testX265PQSegment(t, ctx, dir, "sei_4000.mkv", testHDRMasteringOther)
		if _, _, err := probePreSplitSegments(ctx, []string{first, first}, false); err != nil {
			t.Errorf("alike: want accepted, got %s", err)
		}
		const refusal = "segment sei_4000.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where sei_1000.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"
		if _, _, err := probePreSplitSegments(ctx, []string{first, other}, false); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("want %q, got %v", refusal, err)
		}
	})
}

// TestConcatHDRMetadata holds what concat compares of the HDR metadata of its files. On literal
// stream reports of PQ files: values alike, a light level of 0 and 0 against none, and two
// configuration records of other profiles accepted in both orders; another mastering display, one
// against none, another light level, a configuration record against none refused in both orders,
// naming the property; a file differing in its transfer and its mastering display refused on its
// transfer; side data that can not be read refused; SDR files declaring other mastering displays
// accepted. And the command run for real (--debug): two PQ FFV1 files of other mastering displays
// and light levels in their containers refused, no output written, no temporary directory left nor
// said left, and no first frame read; two libx265 files holding other mastering displays in their
// SEI alone merged, the SEI travelling with the packets: its frames carry both.
func TestConcatHDRMetadata(t *testing.T) {
	stream := func(transfer string, sideData ...string) *ffmpeg.FFProbeBinaryStream {
		return hdrTestStream(t, fmt.Sprintf(`{"index": 0, "codec_type": "video", "codec_name": "ffv1", "width": 64, "height": 64, "pix_fmt": "yuv420p10le", "color_range": "tv", "color_space": "bt2020nc", "color_primaries": "bt2020", "color_transfer": %q, "r_frame_rate": "24/1", "side_data_list": [%s]}`,
			transfer, strings.Join(sideData, ", ")))
	}
	masteringOther := strings.Replace(hdrTestMastering, `"max_luminance": "1000/1"`, `"max_luminance": "4000/1"`, 1)
	lightOther := `{"side_data_type": "Content light level metadata", "max_content": 4000, "max_average": 400}`
	for _, tc := range []struct {
		name        string
		video, with *ffmpeg.FFProbeBinaryStream
		refusal     string // empty: accepted in both orders
	}{
		{name: "alike", video: stream("smpte2084", hdrTestMastering, hdrTestLightLevel), with: stream("smpte2084", hdrTestMastering, hdrTestLightLevel)},
		{name: "a light level of 0 and 0 against none", video: stream("smpte2084", hdrTestMastering, hdrTestLightLevel0),
			with: stream("smpte2084", hdrTestMastering)},
		{name: "configuration records of other profiles", video: stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 7, 6)),
			with: stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 1))},
		{name: "SDR files of other mastering displays", video: stream("bt709", hdrTestMastering), with: stream("bt709", masteringOther)},
		{name: "another mastering display", video: stream("smpte2084", masteringOther), with: stream("smpte2084", hdrTestMastering),
			refusal: "b.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where a.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the files of a directory must all declare the same mastering display"},
		{name: "a mastering display against none", video: stream("smpte2084"), with: stream("smpte2084", hdrTestMastering),
			refusal: "b.mkv declares no mastering display where a.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the files of a directory must all declare the same mastering display"},
		{name: "another light level", video: stream("smpte2084", lightOther), with: stream("smpte2084", hdrTestLightLevel),
			refusal: "b.mkv declares the content light level MaxCLL 4000, MaxFALL 400 cd/m² where a.mkv declares the content light level MaxCLL 1000, MaxFALL 400 cd/m²: the files of a directory must all declare the same content light level"},
		{name: "a configuration record against none", video: stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 7, 6)), with: stream("smpte2084"),
			refusal: "b.mkv declares a Dolby Vision configuration record where a.mkv declares no Dolby Vision configuration record: the files of a directory must all declare one, or none"},
		{name: "another transfer and another mastering display", video: stream("arib-std-b67", masteringOther), with: stream("smpte2084", hdrTestMastering),
			refusal: "b.mkv declares the arib-std-b67 transfer where a.mkv declares the smpte2084 transfer: the files of a directory must all declare the same transfer"},
		{name: "side data that can not be read", video: stream("smpte2084", `{"side_data_type": "Mastering display metadata", "red_x": "abc"}`),
			with:    stream("smpte2084", hdrTestMastering),
			refusal: "can not compare the HDR metadata of b.mkv with a.mkv's: Mastering display metadata: "},
	} {
		err := concatSameDeclarations("b.mkv", "a.mkv", tc.video, tc.with)
		reversed := concatSameDeclarations("b.mkv", "a.mkv", tc.with, tc.video)
		if tc.refusal == "" {
			if err != nil || reversed != nil {
				t.Errorf("%s: want accepted in both orders, got %v and %v", tc.name, err, reversed)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
		if reversed == nil {
			t.Errorf("%s, the other order: want refused, got accepted", tc.name)
		}
	}

	t.Run("run", func(t *testing.T) {
		ctx := context.Background()
		concat := func(t *testing.T, dir string) (log, work string, err error) {
			t.Helper()
			work = t.TempDir()
			log, err = runSptenc(t, nil, "--"+debugFlagName, "concat", "--"+tmpDirFlagName, work, dir, filepath.Join(work, "output.mkv"))
			if strings.Contains(log, "Read the first keyframe's side data") {
				t.Errorf("want no frame read, got\n%s", log)
			}
			return
		}
		dir := t.TempDir()
		testPQSegment(t, ctx, dir, "seg_01.mkv", "smpte2084", testHDR10Mastering, testHDR10LightLevel)
		testPQSegment(t, ctx, dir, "seg_02.mkv", "smpte2084", testHDRMasteringOther, testHDRLightLevelOther)
		log, work, err := concat(t, dir)
		const refusal = "seg_02.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where seg_01.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005): the files of a directory must all declare the same mastering display"
		if err == nil || !strings.Contains(log, refusal) {
			t.Errorf("containers of other values: want %q, got %v\n%s", refusal, err, log)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
			t.Error("containers of other values: want no output")
		}
		if left, _ := filepath.Glob(filepath.Join(work, "sptenc-*")); len(left) != 0 || strings.Contains(log, "Temporary directory left for inspection") {
			t.Errorf("containers of other values: want no temporary directory left nor said left, got %v\n%s", left, log)
		}

		dir = t.TempDir()
		testX265PQSegment(t, ctx, dir, "seg_01.mkv", testHDR10Mastering)
		testX265PQSegment(t, ctx, dir, "seg_02.mkv", testHDRMasteringOther)
		if log, work, err = concat(t, dir); err != nil {
			t.Fatalf("SEI alone: want merged, got %s\n%s", err, log)
		}
		output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-loglevel", "error", "-select_streams", "V:0",
			"-show_entries", "frame_side_data=max_luminance", "-of", "csv=p=0", filepath.Join(work, "output.mkv")).Output()
		if err != nil {
			t.Fatalf("SEI alone: failed to read the frames of the output: %s", err)
		}
		counts := map[string]int{}
		for line := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
			counts[strings.Trim(line, ",")]++
		}
		if want := map[string]int{"10000000/10000": 12, "40000000/10000": 12}; fmt.Sprint(counts) != fmt.Sprint(want) {
			t.Errorf("SEI alone: want the frames of the output carrying %v, got %v", want, counts)
		}
	})
}

// TestOriginalDynamicMetadata holds what encode of a directory of PQ segments says and tags of the
// dynamic metadata of its original file, on literal side data: Dolby Vision (a configuration record,
// an RPU alone) and HDR10+ named in a warning under the original's name and tagged dropped, nothing
// for an original carrying neither, and the segments' and the original's kinds tagged together. And
// readOriginalDynamicMetadata on literal stream reports over a real PQ clip: a configuration record
// read from the stream, side data that can not be read a warning and nothing read, an original
// whose video is a cover alone not read.
func TestOriginalDynamicMetadata(t *testing.T) {
	const what = "the original file o.mkv"
	record := &ffmpeg.DolbyVisionRecord{Profile: 7, BLCompatibilityID: 6}
	for _, tc := range []struct {
		name               string
		segments, original ffmpeg.HDRSideData
		warning            string
		dropped            []string
	}{
		{name: "HDR10"},
		{name: "a configuration record", original: ffmpeg.HDRSideData{DolbyVision: record},
			warning: "WARNING: the original file o.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments",
			dropped: []string{metadata.DynamicMetadataDolbyVision}},
		{name: "an RPU alone", original: ffmpeg.HDRSideData{DolbyVisionRPU: true},
			warning: "WARNING: the original file o.mkv carries Dolby Vision (an RPU, no configuration record) dynamic metadata",
			dropped: []string{metadata.DynamicMetadataDolbyVision}},
		{name: "HDR10+", original: ffmpeg.HDRSideData{HDR10Plus: true},
			warning: "WARNING: the original file o.mkv carries HDR10+ dynamic metadata",
			dropped: []string{metadata.DynamicMetadataHDR10Plus}},
		{name: "HDR10+ in the segments, Dolby Vision in the original", segments: ffmpeg.HDRSideData{HDR10Plus: true},
			original: ffmpeg.HDRSideData{DolbyVision: record},
			warning:  "WARNING: the original file o.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata",
			dropped:  []string{metadata.DynamicMetadataDolbyVision, metadata.DynamicMetadataHDR10Plus}},
	} {
		source := hdrSource{pq: true, sideData: tc.segments, original: tc.original}
		if got := source.originalDynamicMetadataWarning(what); !strings.HasPrefix(got, tc.warning) || (tc.warning == "") != (got == "") {
			t.Errorf("%s: want the warning %q, got %q", tc.name, tc.warning, got)
		}
		if got := source.metadataHDR(true); got == nil || !slices.Equal(got.DynamicMetadataDropped, tc.dropped) {
			t.Errorf("%s: want %q tagged dropped, got %+v", tc.name, tc.dropped, got)
		}
	}

	clip := testClipTransfer(t, context.Background(), t.TempDir(), "pq.mkv", "smpte2084")
	stats := func(streams ...string) ffmpeg.FFProbeStats {
		var stats ffmpeg.FFProbeStats
		for _, stream := range streams {
			stats.Streams = append(stats.Streams, hdrTestStream(t, stream))
		}
		return stats
	}
	var w bytes.Buffer
	data, err := readOriginalDynamicMetadata(context.Background(), &w, clip, stats(fmt.Sprintf(
		`{"index": 0, "codec_type": "video", "color_transfer": "smpte2084", "side_data_list": [%s]}`, fmt.Sprintf(hdrTestDVRecord, 7, 6))), false)
	if err != nil || data.DolbyVision == nil || data.DolbyVision.Profile != 7 || w.Len() != 0 {
		t.Errorf("a configuration record: want it read and nothing said, got %+v (%v) and %q", data, err, w.String())
	}
	w.Reset()
	data, err = readOriginalDynamicMetadata(context.Background(), &w, clip, stats(
		`{"index": 0, "codec_type": "video", "side_data_list": [{"side_data_type": "DOVI configuration record", "dv_profile": 7}]}`), false)
	if err != nil || data.DolbyVision != nil ||
		!strings.HasPrefix(w.String(), "WARNING: the HDR metadata of the original file pq.mkv can not be read, whether it carries Dolby Vision or HDR10+ dynamic metadata is unknown: ") {
		t.Errorf("a record that can not be read: want a warning and nothing read, got %+v (%v) and %q", data, err, w.String())
	}
	w.Reset()
	data, err = readOriginalDynamicMetadata(context.Background(), &w, filepath.Join(t.TempDir(), "missing.mkv"), stats(
		`{"index": 0, "codec_type": "video", "disposition": {"attached_pic": 1}}`), false)
	if err != nil || data != (ffmpeg.HDRSideData{}) || w.Len() != 0 {
		t.Errorf("a cover alone: want nothing read nor said, got %+v (%v) and %q", data, err, w.String())
	}
}

// TestEncodePreSplitOriginalDynamicMetadata runs encode for real (libx265, --debug, scratch cache
// and temporary directories) on directories of three segments of 12 frames with an original file
// of their 36 frames carrying HDR10+ (libx265 given dhdr10-info). With segments declaring PQ, where
// libvmaf runs the HDR models, the run warns once that the original carries HDR10+, under its name,
// and tags it dropped. With segments declaring BT.709's transfer, nothing is said of it, nothing is
// tagged and no first frame is read, the original included.
func TestEncodePreSplitOriginalDynamicMetadata(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testHDR10PlusClip(t, ctx, t.TempDir(), "original.mkv", "320x192", "1.5")
	const warning = "WARNING: the original file original.mkv carries HDR10+ dynamic metadata, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments"
	run := func(t *testing.T, transfer string) (log string, tags map[string]string) {
		t.Helper()
		dir, work := t.TempDir(), t.TempDir()
		for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
			testClipTransfer(t, ctx, dir, name, transfer)
		}
		log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
		if err != nil {
			t.Fatalf("%s: want the directory encoded, got %s\n%s", transfer, err, log)
		}
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(work, "output.mkv")})
		if err != nil {
			t.Fatalf("%s: failed to probe the output: %s", transfer, err)
		}
		video := stats.VideoTrack()
		if video == nil {
			t.Fatalf("%s: no video stream in the output", transfer)
		}
		return log, video.Tags
	}
	t.Run("PQ", func(t *testing.T) {
		if !hdrModelsRun(t) {
			t.Skip("the libvmaf of ffmpeg has no HDR model")
		}
		log, tags := run(t, "smpte2084")
		if strings.Count(log, warning) != 1 {
			t.Errorf("want %q once, got\n%s", warning, log)
		}
		if got := tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; got != metadata.DynamicMetadataHDR10Plus {
			t.Errorf("want SPTENC_HDR_DYNAMIC_METADATA_DROPPED=%s, got %q", metadata.DynamicMetadataHDR10Plus, got)
		}
		read := false
		for line := range strings.SplitSeq(log, "\n") {
			read = read || strings.Contains(line, "Read the first keyframe's side data") && strings.Contains(line, original)
		}
		if !read {
			t.Errorf("want the original's first frame read, got\n%s", log)
		}
	})
	t.Run("SDR", func(t *testing.T) {
		log, tags := run(t, "bt709")
		if strings.Contains(log, "HDR10+") || strings.Contains(log, "Read the first keyframe's side data") {
			t.Errorf("want nothing said of HDR10+ and no first frame read, got\n%s", log)
		}
		if got, found := tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; found {
			t.Errorf("want nothing tagged dropped, got %q", got)
		}
	})
}

// TestMasterDynamicMetadataWarning holds the warning of master and split on literal stream reports:
// over a real PQ clip, a Dolby Vision configuration record named with its profile and compatibility,
// side data that can not be read said so, and a stream carrying no dynamic metadata, whose first
// frame carries none either, saying nothing; a stream declaring another transfer than PQ, a Dolby
// Vision record of an HLG base layer included, not read at all, its path naming no file.
func TestMasterDynamicMetadataWarning(t *testing.T) {
	ctx := context.Background()
	clip := testClipTransfer(t, ctx, t.TempDir(), "pq.mkv", "smpte2084")
	missing := filepath.Join(t.TempDir(), "missing.mkv")
	stream := func(transfer string, sideData ...string) *ffmpeg.FFProbeBinaryStream {
		return hdrTestStream(t, fmt.Sprintf(`{"index": 0, "codec_type": "video", "color_transfer": %q, "side_data_list": [%s]}`,
			transfer, strings.Join(sideData, ", ")))
	}
	for _, tc := range []struct {
		name    string
		path    string
		video   *ffmpeg.FFProbeBinaryStream
		warning string
	}{
		{name: "Dolby Vision", path: clip, video: stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 7, 6)),
			warning: "WARNING: pq.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata, which the master does not carry"},
		{name: "a record that can not be read", path: clip,
			video:   stream("smpte2084", `{"side_data_type": "DOVI configuration record", "dv_profile": 7}`),
			warning: "WARNING: the HDR metadata of pq.mkv can not be read, whether it carries Dolby Vision or HDR10+ dynamic metadata, which the master does not carry, is unknown: its stream: DOVI configuration record: no "},
		{name: "HDR10", path: clip, video: stream("smpte2084", hdrTestMastering, hdrTestLightLevel)},
		{name: "SDR", path: missing, video: stream("bt709", fmt.Sprintf(hdrTestDVRecord, 8, 2))},
		{name: "HLG", path: missing, video: stream("arib-std-b67", fmt.Sprintf(hdrTestDVRecord, 8, 4))},
		{name: "no transfer", path: missing, video: stream("")},
	} {
		warning, err := masterDynamicMetadataWarning(ctx, tc.path, tc.video, "the master", false)
		if err != nil || !strings.HasPrefix(warning, tc.warning) || (warning == "") != (tc.warning == "") {
			t.Errorf("%s: want %q, got %q (%v)", tc.name, tc.warning, warning, err)
		}
	}
}

// TestMasterAndSplitSayWhatTheyDrop runs master and split for real (--debug, the network replaced by
// brightnessScorer in split's child) on a PQ clip carrying HDR10+ (libx265 given dhdr10-info):
// master and split writing its segments warn once that their master does not carry it, and split
// --list-scenes, which writes nothing, says nothing of it nor reads a first frame. On a PQ clip
// carrying none, master reads its first frame and says nothing; on an SDR clip, master and split
// read no first frame.
func TestMasterAndSplitSayWhatTheyDrop(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	hdr10plus := testHDR10PlusClip(t, ctx, dir, "hdr10plus.mkv", "64x64", "0.5")
	pq := testClipTransfer(t, ctx, dir, "pq.mkv", "smpte2084")
	sdr := testClipTransfer(t, ctx, dir, "sdr.mkv", "bt709")
	const read = "Read the first keyframe's side data"
	run := func(t *testing.T, args ...string) string {
		t.Helper()
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append([]string{"--" + debugFlagName}, args...)...)
		if err != nil {
			t.Fatalf("%v: %s\n%s", args, err, log)
		}
		return log
	}
	log := run(t, "master", hdr10plus, filepath.Join(t.TempDir(), "master.mkv"))
	if want := "WARNING: hdr10plus.mkv carries HDR10+ dynamic metadata, which the master does not carry\n"; strings.Count(log, want) != 1 {
		t.Errorf("master: want %q once, got\n%s", want, log)
	}
	log = run(t, "split", hdr10plus, t.TempDir())
	if want := "WARNING: hdr10plus.mkv carries HDR10+ dynamic metadata, which the master its segments are cut from does not carry\n"; strings.Count(log, want) != 1 {
		t.Errorf("split: want %q once, got\n%s", want, log)
	}
	log = run(t, "split", "--"+listScenesFlagName, hdr10plus)
	if strings.Contains(log, "HDR10+") || strings.Contains(log, read) {
		t.Errorf("split --%s: want nothing said of HDR10+ and no first frame read, got\n%s", listScenesFlagName, log)
	}
	log = run(t, "master", pq, filepath.Join(t.TempDir(), "master.mkv"))
	if !strings.Contains(log, read) || strings.Contains(log, "WARNING") {
		t.Errorf("master of a PQ clip carrying no dynamic metadata: want its first frame read and no warning, got\n%s", log)
	}
	for _, args := range [][]string{{"master", sdr, filepath.Join(t.TempDir(), "master.mkv")}, {"split", sdr, t.TempDir()}} {
		if log := run(t, args...); strings.Contains(log, read) {
			t.Errorf("%s of an SDR clip: want no first frame read, got\n%s", args[0], log)
		}
	}
}

// TestDynamicMetadataReadsCancel cancels the read of the first frame of a PQ file while the fake
// ffprobe holds it (see cancelWhileHeld), for the original file of a directory and for the source of
// master and split: each returns the cancellation, not the warning of side data that can not be
// read.
func TestDynamicMetadataReadsCancel(t *testing.T) {
	pq := hdrTestStream(t, `{"index": 0, "codec_type": "video", "color_transfer": "smpte2084"}`)
	path := filepath.Join(t.TempDir(), "pq.mkv")
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		var w bytes.Buffer
		if _, err := readOriginalDynamicMetadata(ctx, &w, path, ffmpeg.FFProbeStats{Streams: []*ffmpeg.FFProbeBinaryStream{pq}}, false); err == nil || w.Len() != 0 {
			t.Errorf("the original file: want the cancellation and nothing said, got %v and %q", err, w.String())
		}
	})
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		if warning, err := masterDynamicMetadataWarning(ctx, path, pq, "the master", false); err == nil || warning != "" {
			t.Errorf("the source of master: want the cancellation and no warning, got %v and %q", err, warning)
		}
	})
}
