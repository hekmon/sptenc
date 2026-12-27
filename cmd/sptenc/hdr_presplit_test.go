package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/metadata"

	"al.essio.dev/pkg/shellescape"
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
	return testPQSegmentAt(t, ctx, dir, name, transfer, mastering, lightLevel, "24")
}

// testPQSegmentAt is testPQSegment at the frame rate given, as lavfi's rate option reads it.
func testPQSegmentAt(t *testing.T, ctx context.Context, dir, name, transfer, mastering, lightLevel, rate string) string {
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
		"testsrc2=size=64x64:rate="+rate+":duration=0.5,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv",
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
// 0 beside it; none when empty): its stream declares none. It skips the test when ffmpeg has no
// libx265.
func testX265PQSegment(t *testing.T, ctx context.Context, dir, name, mastering string) string {
	t.Helper()
	params := "log-level=error"
	if mastering != "" {
		params += ":master-display=" + mastering
	}
	path := testX265PQSegmentWith(t, ctx, dir, name, nil, params)
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	if video := stats.VideoTrack(); video == nil || len(video.SideDataList) != 0 {
		t.Fatalf("%s: want a stream declaring no side data, got %+v", name, video)
	}
	return path
}

// testX265PQSegmentWith makes a segment of testPQSegment's kind encoded with libx265 in Matroska,
// given the input options and the x265-params given. It skips the test when ffmpeg has no libx265.
func testX265PQSegmentWith(t *testing.T, ctx context.Context, dir, name string, inputOptions []string, x265Params string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	path := filepath.Join(dir, name)
	args := append([]string{"-loglevel", "error", "-nostdin", "-y"}, inputOptions...)
	args = append(args, "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", x265Params, path)
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, args...).CombinedOutput()
	if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
		t.Skipf("ffmpeg has no libx265:\n%s", output)
	}
	if err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	return path
}

// testDVSegment makes a segment of testX265PQSegment's kind declaring no mastering display, whose
// stream declares a Dolby Vision configuration record of the profile and the base layer
// compatibility given (see insertDolbyVisionRecord), copied from MP4 into Matroska, and checks that
// its stream declares that record. Its frames carry no RPU and its pictures are HDR10 ones whatever
// the record says: sptenc reads the record. It skips the test when ffmpeg has no libx265.
func testDVSegment(t *testing.T, ctx context.Context, dir, name string, profile, compatibility int) string {
	t.Helper()
	work := t.TempDir()
	base := testX265PQSegmentWith(t, ctx, work, "base.mp4", nil, "log-level=error")
	// hvc1: the sample entry insertDolbyVisionRecord writes the record into
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", base,
		"-c", "copy", "-tag:v", "hvc1", filepath.Join(work, "hvc1.mp4")).CombinedOutput(); err != nil {
		t.Fatalf("failed to copy %s: %s\n%s", name, err, output)
	}
	data, err := os.ReadFile(filepath.Join(work, "hvc1.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if data, err = insertDolbyVisionRecord(data, profile, compatibility); err != nil {
		t.Fatalf("%s: %s", name, err)
	}
	if err = os.WriteFile(filepath.Join(work, "dv.mp4"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", filepath.Join(work, "dv.mp4"),
		"-c", "copy", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to copy %s into Matroska: %s\n%s", name, err, output)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	video := stats.VideoTrack()
	if video == nil {
		t.Fatalf("%s holds no video stream", name)
	}
	hdr, err := ffmpeg.ReadHDRSideData(video.SideDataList)
	if err != nil || hdr.DolbyVision == nil || hdr.DolbyVision.Profile != profile || hdr.DolbyVision.BLCompatibilityID != compatibility {
		t.Fatalf("%s: want a stream declaring a Dolby Vision record of profile %d, compatibility %d, got %+v (%v)",
			name, profile, compatibility, hdr.DolbyVision, err)
	}
	return path
}

// insertDolbyVisionRecord writes a Dolby Vision configuration record of the profile and the base
// layer compatibility given (level 6, an RPU and a base layer present, no enhancement layer) into
// the hvc1 sample entry of an MP4 file holding one track, as a dvcC box (dvvC above profile 7, as
// the Dolby Vision ISOBMFF specification names them), and grows the boxes holding it. The file must
// hold its moov box after its mdat box: the chunk offsets are left as they are.
func insertDolbyVisionRecord(data []byte, profile, compatibility int) ([]byte, error) {
	// the top-level boxes: moov after mdat
	mdat, moov := -1, -1
	for i := 0; i+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[i:]))
		if size < 8 || i+size > len(data) {
			return nil, fmt.Errorf("a box of %d bytes at %d", size, i)
		}
		switch string(data[i+4 : i+8]) {
		case "mdat":
			mdat = i
		case "moov":
			moov = i
		}
		i += size
	}
	if mdat < 0 || moov < mdat {
		return nil, fmt.Errorf("want a moov box after the mdat box, got moov at %d and mdat at %d", moov, mdat)
	}
	// the boxes holding the sample entry, each with the size of what comes before its children
	var parents []int
	start, end := 0, len(data)
	for _, box := range []struct {
		kind   string
		header int
	}{{"moov", 8}, {"trak", 8}, {"mdia", 8}, {"minf", 8}, {"stbl", 8}, {"stsd", 16}, {"hvc1", 8 + 78}} {
		found := false
		for i := start; i+8 <= end; {
			size := int(binary.BigEndian.Uint32(data[i:]))
			if size < 8 || i+size > end {
				return nil, fmt.Errorf("a box of %d bytes at %d", size, i)
			}
			if string(data[i+4:i+8]) == box.kind {
				parents, start, end, found = append(parents, i), i+box.header, i+size, true
				break
			}
			i += size
		}
		if !found {
			return nil, fmt.Errorf("no %s box", box.kind)
		}
	}
	record := make([]byte, 24)
	record[0] = 1 // dv_version_major
	binary.BigEndian.PutUint16(record[2:], uint16(profile<<9|6<<3|1<<2|1))
	record[4] = byte(compatibility << 4)
	kind := "dvcC"
	if profile > 7 {
		kind = "dvvC"
	}
	box := binary.BigEndian.AppendUint32(nil, uint32(8+len(record)))
	box = append(append(box, kind...), record...)
	patched := slices.Concat(data[:end], box, data[end:])
	for _, offset := range parents {
		binary.BigEndian.PutUint32(patched[offset:], binary.BigEndian.Uint32(patched[offset:])+uint32(len(box)))
	}
	return patched, nil
}

// testHDR10PlusClip makes a clip of libx265 given HDR10+ dynamic metadata (dhdr10-info, see
// testHDR10PlusChildJSON), PQ with BT.2020's primaries and matrix, of the size and duration given at
// 24 fps, and checks that its first frame carries HDR10+. It skips the test when ffmpeg has no
// libx265, or a libx265 that does not know dhdr10-info.
func testHDR10PlusClip(t *testing.T, ctx context.Context, dir, name, size, duration string) string {
	t.Helper()
	return testHDR10PlusClipTimed(t, ctx, dir, name, size, duration, "")
}

// testHDR10PlusClipTimed is testHDR10PlusClip with the timestamps of its frames given by the setpts
// expression given (none when empty), kept by the encode (-fps_mode passthrough).
func testHDR10PlusClipTimed(t *testing.T, ctx context.Context, dir, name, size, duration, setpts string) string {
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
	source := "testsrc2=size=" + size + ":rate=24:duration=" + duration
	if setpts != "" {
		source += ",setpts=" + setpts
	}
	cmd := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		source+",setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv", "-fps_mode", "passthrough",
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
// metadata not read. A segment differing in its mastering display and its frame rate is refused on
// its mastering display, the comparison sitting before the frame rate's. Segments declaring Dolby
// Vision configuration records (see testDVSegment): the same profile and compatibility accepted,
// another compatibility refused, a base layer of compatibility 0 refused on a later segment and on
// the first, and a record against none refused.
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
		_, _, err := probeSegments(ctx, tc.segments)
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
	if _, _, err = probeSegments(ctx, []string{reference, damaged}); err == nil || !strings.HasPrefix(err.Error(), unread) {
		t.Errorf("a segment whose first frame does not decode: want %q, got %v", unread, err)
	}
	t.Run("SEI alone", func(t *testing.T) {
		first := testX265PQSegment(t, ctx, dir, "sei_1000.mkv", testHDR10Mastering)
		other := testX265PQSegment(t, ctx, dir, "sei_4000.mkv", testHDRMasteringOther)
		if _, _, err := probeSegments(ctx, []string{first, first}); err != nil {
			t.Errorf("alike: want accepted, got %s", err)
		}
		const refusal = "segment sei_4000.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where sei_1000.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"
		if _, _, err := probeSegments(ctx, []string{first, other}); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("want %q, got %v", refusal, err)
		}
	})
	// the HDR metadata are compared before the frame rate: a segment differing in both is refused
	// on its mastering display
	t.Run("before the frame rate", func(t *testing.T) {
		at25 := testPQSegmentAt(t, ctx, dir, "mastering_25.mkv", "smpte2084", testHDRMasteringOther, testHDR10LightLevel, "25")
		const refusal = "segment mastering_25.mkv declares the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005) where reference.mkv declares the mastering display"
		if _, _, err := probeSegments(ctx, []string{reference, at25}); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("want %q, got %v", refusal, err)
		}
	})
	// Dolby Vision configuration records compared on their profile and compatibility, and a base
	// layer of compatibility 0 refused on any segment, the first one included
	t.Run("Dolby Vision", func(t *testing.T) {
		var (
			dv81      = testDVSegment(t, ctx, dir, "dv81.mkv", 8, 1)
			dv81Again = testDVSegment(t, ctx, dir, "dv81_again.mkv", 8, 1)
			dv86      = testDVSegment(t, ctx, dir, "dv86.mkv", 8, 6)
			dv50      = testDVSegment(t, ctx, dir, "dv50.mkv", 5, 0)
			plain     = testX265PQSegment(t, ctx, dir, "plain.mkv", "")
		)
		for _, tc := range []struct {
			name     string
			segments []string
			refusal  string // empty: accepted
		}{
			{name: "the same profile and compatibility", segments: []string{dv81, dv81Again}},
			{name: "another compatibility", segments: []string{dv81, dv86},
				refusal: "segment dv86.mkv carries Dolby Vision (profile 8, compatibility 6) where dv81.mkv carries Dolby Vision (profile 8, compatibility 1): the segments of a directory must all carry the same Dolby Vision profile and compatibility"},
			{name: "a base layer of compatibility 0 after the first segment", segments: []string{dv81, dv81Again, dv50},
				refusal: "segment dv50.mkv carries Dolby Vision profile 5 with a base layer of compatibility 0 (IPT-PQ-c2), no HDR10 picture: sptenc encodes the base layer of Dolby Vision only where it is an HDR10 one"},
			{name: "a base layer of compatibility 0 first", segments: []string{dv50, dv81},
				refusal: "segment dv50.mkv carries Dolby Vision profile 5 with a base layer of compatibility 0 (IPT-PQ-c2), no HDR10 picture"},
			{name: "a record against none", segments: []string{dv81, plain},
				refusal: "segment plain.mkv carries no Dolby Vision dynamic metadata where dv81.mkv carries Dolby Vision dynamic metadata"},
		} {
			_, _, err := probeSegments(ctx, tc.segments)
			switch {
			case tc.refusal == "" && err != nil:
				t.Errorf("%s: want accepted, got %s", tc.name, err)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
				t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
			}
		}
	})
}

// TestConcatHDRMetadata holds what concat compares of the HDR metadata of its files, what each
// decodes with: its first frame's mastering display and light level, its stream's filling in, and
// the Dolby Vision configuration record of its stream. On literal reports of PQ files, their first
// frames given by the test: values alike, a light level of 0 and 0 against none, a mastering display
// on the first frame alone against the same in the stream and on the first frame, and two records
// of the same profile and compatibility accepted in both orders; another mastering display (in the
// stream and on the first frame, on the first frame alone, on the first frame against another in
// the stream), one against none, another light level, a record against none and records of another
// profile or compatibility refused in both orders, naming the property, what each file holds and
// where; a file differing in its transfer and its mastering display refused on its transfer, and
// one differing in its mastering display and its frame rate on its mastering display; side data of
// the stream or of the first frame that can not be read, and a first frame that can not be read,
// refused naming the file; SDR files declaring other mastering displays accepted, no first frame
// read. And the command run for real (--debug): two PQ FFV1 files of other mastering displays and
// light levels in their containers, two libx265 files holding other mastering displays in their SEI
// alone, and a libx265 file holding one in its SEI alone then one holding none, each refused with no
// output written and no temporary directory left nor said left; a libx265 file declaring a
// mastering display in its stream then two holding the same in their SEI alone merged, every frame
// of the output decoding with it and the first frame of each file read once; two files declaring
// records of another compatibility refused; SDR files merged with no first frame read.
func TestConcatHDRMetadata(t *testing.T) {
	report := func(transfer, rate string, sideData ...string) *ffmpeg.FFProbeBinaryStream {
		return hdrTestStream(t, fmt.Sprintf(`{"index": 0, "codec_type": "video", "codec_name": "ffv1", "width": 64, "height": 64, "pix_fmt": "yuv420p10le", "color_range": "tv", "color_space": "bt2020nc", "color_primaries": "bt2020", "color_transfer": %q, "r_frame_rate": %q, "side_data_list": [%s]}`,
			transfer, rate, strings.Join(sideData, ", ")))
	}
	stream := func(transfer string, sideData ...string) *ffmpeg.FFProbeBinaryStream {
		return report(transfer, "24/1", sideData...)
	}
	// a file: its stream report, and the side data its first frame carries
	type file struct {
		video *ffmpeg.FFProbeBinaryStream
		frame []string
	}
	masteringOther := strings.Replace(hdrTestMastering, `"max_luminance": "1000/1"`, `"max_luminance": "4000/1"`, 1)
	lightOther := `{"side_data_type": "Content light level metadata", "max_content": 4000, "max_average": 400}`
	const (
		md1000 = "the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"
		md4000 = "the mastering display R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(4000,0.005)"
	)
	for _, tc := range []struct {
		name    string
		b, a    file // b.mkv compared with a.mkv, the first file
		refusal string
		sdr     bool // no first frame may be read
	}{
		{name: "alike", b: file{stream("smpte2084", hdrTestMastering, hdrTestLightLevel), []string{hdrTestMastering, hdrTestLightLevel}},
			a: file{stream("smpte2084", hdrTestMastering, hdrTestLightLevel), []string{hdrTestMastering, hdrTestLightLevel}}},
		{name: "a light level of 0 and 0 against none", b: file{stream("smpte2084", hdrTestMastering, hdrTestLightLevel0), nil},
			a: file{stream("smpte2084", hdrTestMastering), nil}},
		{name: "a mastering display on the first frame alone against the same in the stream", b: file{stream("smpte2084"), []string{hdrTestMastering}},
			a: file{stream("smpte2084", hdrTestMastering), []string{hdrTestMastering}}},
		{name: "records of the same profile and compatibility", b: file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 1)), nil},
			a: file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 1)), nil}},
		{name: "SDR files of other mastering displays", b: file{stream("bt709", hdrTestMastering), nil}, a: file{stream("bt709", masteringOther), nil}, sdr: true},
		{name: "another mastering display", b: file{stream("smpte2084", masteringOther), []string{masteringOther}},
			a:       file{stream("smpte2084", hdrTestMastering), []string{hdrTestMastering}},
			refusal: "b.mkv holds " + md4000 + " (on its first frame and in its stream) where a.mkv holds " + md1000 + " (on its first frame and in its stream): the files of a directory must all decode with the same mastering display"},
		{name: "another mastering display on the first frame alone", b: file{stream("smpte2084"), []string{masteringOther}},
			a:       file{stream("smpte2084"), []string{hdrTestMastering}},
			refusal: "b.mkv holds " + md4000 + " (on its first frame, its stream declaring none) where a.mkv holds " + md1000 + " (on its first frame, its stream declaring none)"},
		{name: "a mastering display on the first frame against another in the stream", b: file{stream("smpte2084", hdrTestMastering), []string{masteringOther}},
			a:       file{stream("smpte2084", hdrTestMastering), []string{hdrTestMastering}},
			refusal: "b.mkv holds " + md4000 + " (on its first frame, its stream declaring another) where a.mkv holds " + md1000 + " (on its first frame and in its stream)"},
		{name: "a mastering display against none", b: file{stream("smpte2084"), nil}, a: file{stream("smpte2084", hdrTestMastering), []string{hdrTestMastering}},
			refusal: "b.mkv holds no mastering display (neither on its first frame nor in its stream) where a.mkv holds " + md1000 + " (on its first frame and in its stream)"},
		{name: "a mastering display in the stream alone against none", b: file{stream("smpte2084"), nil}, a: file{stream("smpte2084", hdrTestMastering), nil},
			refusal: "where a.mkv holds " + md1000 + " (in its stream, its first frame holding none)"},
		{name: "another light level", b: file{stream("smpte2084", lightOther), []string{lightOther}}, a: file{stream("smpte2084", hdrTestLightLevel), []string{hdrTestLightLevel}},
			refusal: "b.mkv holds the content light level MaxCLL 4000, MaxFALL 400 cd/m² (on its first frame and in its stream) where a.mkv holds the content light level MaxCLL 1000, MaxFALL 400 cd/m² (on its first frame and in its stream): the files of a directory must all decode with the same content light level"},
		{name: "a record against none", b: file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 7, 6)), nil}, a: file{stream("smpte2084"), nil},
			refusal: "b.mkv declares a Dolby Vision configuration record of profile 7, compatibility 6 where a.mkv declares no Dolby Vision configuration record: the files of a directory must all declare the same Dolby Vision profile and compatibility, or no record"},
		{name: "records of another profile", b: file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 7, 6)), nil},
			a:       file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 1)), nil},
			refusal: "b.mkv declares a Dolby Vision configuration record of profile 7, compatibility 6 where a.mkv declares a Dolby Vision configuration record of profile 8, compatibility 1"},
		{name: "records of another compatibility", b: file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 6)), nil},
			a:       file{stream("smpte2084", fmt.Sprintf(hdrTestDVRecord, 8, 1)), nil},
			refusal: "b.mkv declares a Dolby Vision configuration record of profile 8, compatibility 6 where a.mkv declares a Dolby Vision configuration record of profile 8, compatibility 1"},
		{name: "another transfer and another mastering display", b: file{stream("arib-std-b67", masteringOther), nil}, a: file{stream("smpte2084", hdrTestMastering), nil},
			refusal: "b.mkv declares the arib-std-b67 transfer where a.mkv declares the smpte2084 transfer: the files of a directory must all declare the same transfer", sdr: true},
		{name: "another mastering display and another frame rate", b: file{report("smpte2084", "25/1", masteringOther), nil},
			a:       file{stream("smpte2084", hdrTestMastering), nil},
			refusal: "b.mkv holds " + md4000 + " (in its stream, its first frame holding none) where a.mkv holds " + md1000},
		{name: "side data of the stream that can not be read", b: file{stream("smpte2084", `{"side_data_type": "Mastering display metadata", "red_x": "abc"}`), nil},
			a:       file{stream("smpte2084", hdrTestMastering), nil},
			refusal: "can not read the HDR metadata of b.mkv, which is compared with the other files': its stream: Mastering display metadata: "},
		{name: "side data of the first frame that can not be read", b: file{stream("smpte2084"), []string{`{"side_data_type": "Mastering display metadata", "red_x": "abc"}`}},
			a:       file{stream("smpte2084"), nil},
			refusal: "can not read the HDR metadata of b.mkv, which is compared with the other files': its first frame: Mastering display metadata: "},
		{name: "a first frame that can not be read", b: file{stream("smpte2084"), []string{"unreadable"}}, a: file{stream("smpte2084"), nil},
			refusal: "can not read the HDR metadata of b.mkv, which is compared with the other files': no first frame"},
	} {
		compare := func(b, a file) (read []string, err error) {
			frames := map[string]file{"b.mkv": b, "a.mkv": a}
			err = concatSameDeclarations(t.Context(), "b.mkv", "a.mkv", b.video, a.video, func(_ context.Context, path string) (ffmpeg.FFProbeFrame, error) {
				read = append(read, path)
				if slices.Equal(frames[path].frame, []string{"unreadable"}) {
					return ffmpeg.FFProbeFrame{}, errors.New("no first frame")
				}
				return ffmpeg.FFProbeFrame{SideDataList: hdrTestStream(t, fmt.Sprintf(`{"side_data_list": [%s]}`, strings.Join(frames[path].frame, ", "))).SideDataList}, nil
			})
			return
		}
		read, err := compare(tc.b, tc.a)
		readReversed, reversed := compare(tc.a, tc.b)
		if tc.sdr && len(read)+len(readReversed) != 0 {
			t.Errorf("%s: want no first frame read, got %v and %v", tc.name, read, readReversed)
		}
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
		const read = "Read the first keyframe's side data"
		concat := func(t *testing.T, dir string) (log, work string, err error) {
			t.Helper()
			work = t.TempDir()
			log, err = runSptenc(t, nil, "--"+debugFlagName, "concat", "--"+tmpDirFlagName, work, dir, filepath.Join(work, "output.mkv"))
			return
		}
		refused := func(t *testing.T, what, dir, refusal string) {
			t.Helper()
			log, work, err := concat(t, dir)
			if err == nil || !strings.Contains(log, refusal) {
				t.Errorf("%s: want %q, got %v\n%s", what, refusal, err, log)
			}
			if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
				t.Errorf("%s: want no output", what)
			}
			if left, _ := filepath.Glob(filepath.Join(work, "sptenc-*")); len(left) != 0 || strings.Contains(log, "Temporary directory left for inspection") {
				t.Errorf("%s: want no temporary directory left nor said left, got %v\n%s", what, left, log)
			}
		}
		// the mastering displays each frame of the output decodes with, and how many frames each
		frames := func(t *testing.T, path string) map[string]int {
			t.Helper()
			output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-loglevel", "error", "-select_streams", "V:0",
				"-show_entries", "frame_side_data=max_luminance", "-of", "csv=p=0", path).Output()
			if err != nil {
				t.Fatalf("failed to read the frames of %s: %s", path, err)
			}
			counts := map[string]int{}
			for line := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
				counts[strings.Trim(line, ",\r")]++ // ffprobe ends its lines with CRLF on Windows
			}
			return counts
		}

		dir := t.TempDir()
		testPQSegment(t, ctx, dir, "seg_01.mkv", "smpte2084", testHDR10Mastering, testHDR10LightLevel)
		testPQSegment(t, ctx, dir, "seg_02.mkv", "smpte2084", testHDRMasteringOther, testHDRLightLevelOther)
		refused(t, "containers of other values", dir, "seg_02.mkv holds "+md4000+" (on its first frame and in its stream) where seg_01.mkv holds "+md1000+" (on its first frame and in its stream): the files of a directory must all decode with the same mastering display")

		dir = t.TempDir()
		testX265PQSegment(t, ctx, dir, "seg_01.mkv", testHDR10Mastering)
		testX265PQSegment(t, ctx, dir, "seg_02.mkv", testHDRMasteringOther)
		refused(t, "SEI of other values", dir, "seg_02.mkv holds "+md4000+" (on its first frame, its stream declaring none) where seg_01.mkv holds "+md1000+" (on its first frame, its stream declaring none)")

		dir = t.TempDir()
		testX265PQSegment(t, ctx, dir, "seg_01.mkv", testHDR10Mastering)
		testX265PQSegment(t, ctx, dir, "seg_02.mkv", "")
		refused(t, "SEI then none", dir, "seg_02.mkv holds no mastering display (neither on its first frame nor in its stream) where seg_01.mkv holds "+md1000+" (on its first frame, its stream declaring none)")

		dir = t.TempDir()
		testDVSegment(t, ctx, dir, "seg_01.mkv", 8, 1)
		testDVSegment(t, ctx, dir, "seg_02.mkv", 8, 6)
		refused(t, "records of another compatibility", dir, "seg_02.mkv declares a Dolby Vision configuration record of profile 8, compatibility 6 where seg_01.mkv declares a Dolby Vision configuration record of profile 8, compatibility 1")

		// declared in the stream, then in the SEI alone: every frame decodes with it, as it does in
		// its file alone
		dir = t.TempDir()
		first := testX265PQSegmentWith(t, ctx, dir, "seg_01.mkv", []string{"-mastering_display:v:0", testHDR10Mastering}, "log-level=error")
		testX265PQSegment(t, ctx, dir, "seg_02.mkv", testHDR10Mastering)
		testX265PQSegment(t, ctx, dir, "seg_03.mkv", testHDR10Mastering)
		log, work, err := concat(t, dir)
		if err != nil {
			t.Fatalf("declared, then in the SEI alone: want merged, got %s\n%s", err, log)
		}
		if got, want := frames(t, filepath.Join(work, "output.mkv")), map[string]int{"10000000/10000": 36}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("declared, then in the SEI alone: want the frames of the output carrying %v, got %v", want, got)
		}
		for _, name := range []string{first, filepath.Join(dir, "seg_02.mkv"), filepath.Join(dir, "seg_03.mkv")} {
			lines := 0
			for line := range strings.SplitSeq(log, "\n") {
				if strings.Contains(line, read) && strings.HasSuffix(line, " "+shellescape.Quote(name)) {
					lines++
				}
			}
			if lines != 1 {
				t.Errorf("declared, then in the SEI alone: want the first frame of %s read once, got %d\n%s", name, lines, log)
			}
		}

		dir = t.TempDir()
		testPQSegment(t, ctx, dir, "seg_01.mkv", "bt709", testHDR10Mastering, testHDR10LightLevel)
		testPQSegment(t, ctx, dir, "seg_02.mkv", "bt709", testHDRMasteringOther, testHDRLightLevelOther)
		if log, _, err = concat(t, dir); err != nil || strings.Contains(log, read) {
			t.Errorf("SDR: want merged with no first frame read, got %v\n%s", err, log)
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
	recordEL := &ffmpeg.DolbyVisionRecord{Profile: 7, ELPresent: true, BLCompatibilityID: 6}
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
		{name: "a configuration record declaring an enhancement layer", original: ffmpeg.HDRSideData{DolbyVision: recordEL},
			warning: "WARNING: the original file o.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata and a Dolby Vision enhancement layer, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments",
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
// and tags it dropped, the first frame of each segment read once. With segments declaring BT.709's transfer, nothing is said of it, nothing is
// tagged and no first frame is read, the original included.
func TestEncodePreSplitOriginalDynamicMetadata(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testHDR10PlusClip(t, ctx, t.TempDir(), "original.mkv", "320x192", "1.5")
	const warning = "WARNING: the original file original.mkv carries HDR10+ dynamic metadata, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments"
	run := func(t *testing.T, transfer string) (log, dir string, tags map[string]string) {
		t.Helper()
		var work string
		dir, work = t.TempDir(), t.TempDir()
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
		return log, dir, video.Tags
	}
	t.Run("PQ", func(t *testing.T) {
		needsHDRModels(t)
		log, dir, tags := run(t, "smpte2084")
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
		// the first segment's, read for the comparison of the segments and for the run, read once
		for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
			lines := 0
			for line := range strings.SplitSeq(log, "\n") {
				if strings.Contains(line, "Read the first keyframe's side data") && strings.HasSuffix(line, " "+filepath.Join(dir, name)) {
					lines++
				}
			}
			if lines != 1 {
				t.Errorf("want the first frame of %s read once, got %d\n%s", name, lines, log)
			}
		}
	})
	t.Run("SDR", func(t *testing.T) {
		log, _, tags := run(t, "bt709")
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
			warning: "WARNING: pq.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata and a Dolby Vision enhancement layer, which the master does not carry"},
		{name: "Dolby Vision without an enhancement layer", path: clip, video: stream("smpte2084", fmt.Sprintf(hdrTestDVRecordNoEL, 8, 1)),
			warning: "WARNING: pq.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which the master does not carry"},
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
// master and split writing its segments warn once that their master does not carry it, once the
// frames are counted, so that a clip whose count refuses it (a variable frame rate) is refused with
// nothing said of HDR10+; and split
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
	// a source the count of its frames refuses, frames of 1/24 s then of 1/12 s in a Matroska file
	// declaring 24 fps: refused, nothing said of what a master it never writes would drop
	vfr := testHDR10PlusClipTimed(t, ctx, dir, "vfr.mkv", "64x64", "0.5", "'if(lt(N,6),N/24,0.25+(N-6)/12)/TB'")
	for _, args := range [][]string{{"master", vfr, filepath.Join(t.TempDir(), "master.mkv")}, {"split", vfr, t.TempDir()}} {
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append([]string{"--" + debugFlagName}, args...)...)
		if err == nil || !strings.Contains(log, "variable frame rate (VFR) content is not supported") || strings.Contains(log, "HDR10+") {
			t.Errorf("%s of a variable frame rate clip carrying HDR10+: want refused for its frame rate and nothing said of HDR10+, got %v\n%s", args[0], err, log)
		}
	}
}

// TestDynamicMetadataReadsCancel cancels the read of the first frame of a PQ file while the fake
// ffprobe holds it (see cancelWhileHeld), for the original file of a directory and for the source of
// master and split: each returns the cancellation, not the warning of side data that can not be
// read. And for a segment of a directory and a file of concat, compared with the others: each
// returns the cancellation, not the refusal of a file whose metadata can not be read.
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
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		if _, err := segmentHDRMetadata(ctx, path, pq, firstFrameSideData(path, false)); err == nil || strings.Contains(err.Error(), "failed to read the HDR metadata") {
			t.Errorf("a segment of a directory: want the cancellation, got %v", err)
		}
	})
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		if err := concatSameDeclarations(ctx, path, path, pq, pq, concatFirstFrames(false)); err == nil || strings.Contains(err.Error(), "can not read the HDR metadata") {
			t.Errorf("a file of concat: want the cancellation, got %v", err)
		}
	})
}
