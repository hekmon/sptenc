package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/lightlevel"
)

// testClipPQCodes makes a PQ clip of 320x192 (12 frames at 24 fps unless duration says otherwise,
// FFV1 10-bit 4:2:0, BT.2020's primaries and matrix, the limited range) whose luma codes are those
// of the geq expression lum and whose chroma is neutral (512), so that its light level is known
// from its codes: 940 is a R'G'B' of 1, 10000 cd/m², and 64 a R'G'B' of 0. options are input
// options of ffmpeg, before the lavfi source (-content_light, -mastering_display), and encoder the
// options of its encode, FFV1 when nil.
func testClipPQCodes(t *testing.T, ctx context.Context, dir, name, lum, duration string, encoder []string, options ...string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if duration == "" {
		duration = "0.5"
	}
	path := filepath.Join(dir, name)
	args := append([]string{"-loglevel", "error", "-nostdin", "-y"}, options...)
	args = append(args, "-f", "lavfi", "-i",
		"color=c=black:size=320x192:rate=24:duration="+duration+",format=yuv420p10le,geq=lum='"+lum+"':cb=512:cr=512,"+
			"setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le")
	if encoder == nil {
		encoder = []string{"-c:v", "ffv1"}
	}
	args = append(append(args, encoder...), path)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	return path
}

// testUniformLightLevel is the light level the measure gives a picture whose every luma code is y
// and whose chroma is neutral, under the configuration of testClipPQCodes: computed by the measure
// itself on a picture of 2x2, the value of a uniform picture not depending on its size.
func testUniformLightLevel(t *testing.T, y uint16) lightlevel.Result {
	t.Helper()
	measure, err := lightlevel.New(lightlevel.Config{Width: 2, Height: 2, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1,
		Matrix: lightlevel.MatrixBT2020NC, Siting: lightlevel.SitingLeft})
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 0, 12)
	for _, code := range []uint16{y, y, y, y, 512, 512} {
		frame = binary.LittleEndian.AppendUint16(frame, code)
	}
	if _, err = measure.Write(frame); err != nil {
		t.Fatal(err)
	}
	return measure.Result()
}

// testRunEncodeHDR runs encode for real (libx265, --debug, the network replaced by
// brightnessScorer, scratch cache and temporary directories) on source, with the arguments given
// before it, and returns its log and the output's path.
func testRunEncodeHDR(t *testing.T, source string, args ...string) (log, output string, err error) {
	t.Helper()
	work := t.TempDir()
	if err = os.Mkdir(filepath.Join(work, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	output = filepath.Join(work, "output.mkv")
	args = append([]string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
		"--" + tmpDirFlagName, filepath.Join(work, "tmp")}, args...)
	log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, source, output)...)
	return
}

// The tags of a light level measured on 4:2:0 pictures (see lightLevelPlan.tag): at the siting the
// source declares, and on the left where it declares none (the FFV1 clips of testClipPQCodes, where
// libx265 declares the left).
const (
	testLightTagDeclared = "measured: maxRGB, PQ, whole picture, bilinear chroma at the declared siting"
	testLightTagAssumed  = "measured: maxRGB, PQ, whole picture, bilinear chroma at the left siting, assumed as none is declared"
)

// testCheckMeasuredOutput checks the output of an encode whose light level was measured as want:
// declared in its container and on its first keyframe, the command line of every encode of a segment
// declaring it, and that of the encoder's trial, made before the measure and once, declaring none,
// the end check reading every keyframe and saying nothing, and the tag naming the method as tag.
func testCheckMeasuredOutput(t *testing.T, ctx context.Context, name, log, output string, want ffmpeg.LightLevel, tag string) {
	t.Helper()
	got := testFileHDRSideData(t, ctx, output)
	if got.LightLevel == nil || *got.LightLevel != want {
		t.Errorf("%s: want the output declaring the measured light level %s, got %s", name, &want, got.LightLevel)
	}
	option := fmt.Sprintf(" -content_light %d,%d ", want.MaxContent, want.MaxAverage)
	var encodes, trials int
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, " -c:v libx265") {
			if strings.Contains(line, "encode-trial-") {
				if trials++; strings.Contains(line, " -content_light ") {
					t.Errorf("%s: want the trial of the encoder declaring no light level: %s", name, line)
				}
				continue
			}
			encodes++
			if !strings.Contains(line, option) {
				t.Errorf("%s: want every encode declaring %q: %s", name, option, line)
			}
		}
	}
	if encodes == 0 || trials != 1 {
		t.Errorf("%s: want the encodes' command lines in the log, and one of a trial, got %d and %d in\n%s", name, encodes, trials, log)
	}
	for _, read := range []string{"List the keyframes", "Read every keyframe's mastering display and light level"} {
		if !strings.Contains(log, read) {
			t.Errorf("%s: want the output's keyframes read by the end check (%q), got\n%s", name, read, log)
		}
	}
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "WARNING: output") {
			t.Errorf("%s: want nothing said of the output's metadata, got %q", name, line)
		}
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
	if err != nil {
		t.Fatalf("%s: failed to probe the output: %s", name, err)
	}
	if video := stats.VideoTrack(); video == nil || video.Tags["SPTENC_HDR_CONTENT_LIGHT_LEVEL"] != tag {
		t.Errorf("%s: want SPTENC_HDR_CONTENT_LIGHT_LEVEL=%q, got %+v", name, tag, video)
	}
}

// TestEncodeMeasuresTheLightLevel runs encode for real (libx265) on PQ clips whose top half is
// white (luma 940, 10000 cd/m²) and bottom half black (64): their light level is MaxCLL 10000 and
// MaxFALL 5000. A clip declaring none, one whose frames declare 0 and 0 (libx265's SEI), and one declaring a pair holding a 0
// with a mastering display of 1000 cd/m² are measured by the master's ffmpeg, the measure said and
// declared on the output, its container, its keyframes and every encode, and tagged; the pair
// holding a 0 is said replaced whole, and the MaxCLL above the mastering display's maximum said.
// A clip declaring a pair of two values above 0 keeps it: nothing measured, said, declared by an
// option, nor tagged. Skipped where ffmpeg can not run the HDR models (see hdrModels).
func TestEncodeMeasuresTheLightLevel(t *testing.T) {
	encodeTools(t)
	needsHDRModels(t)
	ctx := context.Background()
	clips := t.TempDir()
	const halfWhite = "if(lt(Y,H/2),940,64)"
	measured := ffmpeg.LightLevel{MaxContent: 10000, MaxAverage: 5000}
	for _, tc := range []struct {
		name, file string
		options    []string
		encoder    []string
		zeroFrame  bool               // its first frame declares 0 and 0
		declares   *ffmpeg.LightLevel // what the clip must read as declaring
		tag        string             // the tag of the output, FFV1 declaring no chroma siting
		lines      []string
	}{
		{name: "none", file: "none.mkv", tag: testLightTagAssumed,
			lines: []string{"Measuring the content light level of the source none.mkv, which declares no content light level\n"}},
		{name: "0 and 0", file: "zero.mkv", zeroFrame: true, tag: testLightTagDeclared,
			// ffmpeg writes no light level of 0 and 0 into Matroska, and reads none from it: libx265's
			// own SEI does, losslessly here, so that the clip keeps its codes. Its frames declaring 0
			// and 0 and its stream nothing, it is read as declaring none (see ffmpeg.FrameThenStream).
			encoder: []string{"-c:v", "libx265", "-x265-params", "log-level=error:lossless=1:hdr10=1"},
			lines:   []string{"Measuring the content light level of the source zero.mkv, which declares no content light level\n"}},
		{name: "a pair holding a 0", file: "half.mkv", declares: &ffmpeg.LightLevel{MaxContent: 1000}, tag: testLightTagDeclared,
			// ffmpeg reads no light level holding a 0 from Matroska: libx265's SEI holds it
			encoder: []string{"-c:v", "libx265", "-x265-params", "log-level=error:lossless=1:hdr10=1:max-cll=1000,0:" +
				"master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)"},
			lines: []string{"Measuring the content light level of the source half.mkv, which declares a content light level of MaxCLL 1000 and MaxFALL 0, one of them 0: both values are measured, and replace the declared ones",
				"The measured MaxCLL is above the maximum luminance of the mastering display the source half.mkv declares (1000.0000 cd/m²): declared as measured"}},
	} {
		clip := testClipPQCodes(t, ctx, clips, tc.file, halfWhite, "", tc.encoder, tc.options...)
		if declares := testFileHDRSideData(t, ctx, clip).LightLevel; (declares == nil) != (tc.declares == nil) ||
			(declares != nil && *declares != *tc.declares) {
			t.Fatalf("%s: want the clip declaring %v, got %v", tc.name, tc.declares, declares)
		}
		if tc.zeroFrame {
			frame, err := ffmpeg.FirstFrameSideData(ctx, ffmpeg.FirstFrameSideDataConfig{Path: clip})
			if err != nil {
				t.Fatal(err)
			}
			if data, err := ffmpeg.ReadHDRSideData(frame.SideDataList); err != nil || data.LightLevel == nil || *data.LightLevel != (ffmpeg.LightLevel{}) {
				t.Fatalf("%s: want the clip's first frame declaring 0 and 0, got %+v (%v)", tc.name, data.LightLevel, err)
			}
		}
		log, output, err := testRunEncodeHDR(t, clip)
		if err != nil {
			t.Fatalf("%s: want the clip encoded, got %s\n%s", tc.name, err, log)
		}
		for _, want := range append(tc.lines, "\tMeasured MaxCLL 10000, MaxFALL 5000 cd/m² over 12 frames in ",
			"its ffmpeg measuring the light level") {
			if !strings.Contains(log, want) {
				t.Errorf("%s: want %q in:\n%s", tc.name, want, log)
			}
		}
		testCheckMeasuredOutput(t, ctx, tc.name, log, output, measured, tc.tag)
	}
	// a declared pair, kept
	clip := testClipPQCodes(t, ctx, clips, "declared.mkv", halfWhite, "", nil, "-content_light:v:0", "1000,400")
	log, output, err := testRunEncodeHDR(t, clip)
	if err != nil {
		t.Fatalf("a declared pair: want the clip encoded, got %s\n%s", err, log)
	}
	for _, not := range []string{"Measuring the content light level", "Measured MaxCLL", "-content_light"} {
		if strings.Contains(log, not) {
			t.Errorf("a declared pair: want no %q in:\n%s", not, log)
		}
	}
	if got := testFileHDRSideData(t, ctx, output).LightLevel; got == nil || *got != (ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}) {
		t.Errorf("a declared pair: want the output keeping it, got %s", got)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
	if err != nil {
		t.Fatalf("a declared pair: failed to probe the output: %s", err)
	}
	if tag, found := stats.VideoTrack().Tags["SPTENC_HDR_CONTENT_LIGHT_LEVEL"]; found {
		t.Errorf("a declared pair: want no SPTENC_HDR_CONTENT_LIGHT_LEVEL, got %q", tag)
	}
}

// TestEncodePreSplitMeasuresTheLightLevel runs encode for real (libx265) on a pre-split directory
// of three PQ segments declaring no light level: the first a white quarter (MaxCLL 10000, MaxFALL
// 2500), the second a uniform luma of 820 (its MaxFALL above 2500), the third black. The light
// level of their frames together is the largest of each value, from two segments: measured
// segment by segment, said, declared on the output and tagged. With --skip-original-frame-check the
// original file is not counted, and the segments are measured all the same.
func TestEncodePreSplitMeasuresTheLightLevel(t *testing.T) {
	encodeTools(t)
	needsHDRModels(t)
	ctx := context.Background()
	dir := t.TempDir()
	testClipPQCodes(t, ctx, dir, "seg_01.mkv", "if(lt(X,W/2)*lt(Y,H/2),940,64)", "", nil)
	testClipPQCodes(t, ctx, dir, "seg_02.mkv", "820", "", nil)
	testClipPQCodes(t, ctx, dir, "seg_03.mkv", "64", "", nil)
	original := testClipPQCodes(t, ctx, t.TempDir(), "original.mkv", "64", "1.5", nil)
	grey := testUniformLightLevel(t, 820)
	if grey.MaxFALL <= 2500 || grey.MaxCLL >= 10000 {
		t.Fatalf("the uniform segment measures %+v: want its MaxFALL above 2500 and its MaxCLL under 10000", grey)
	}
	want := ffmpeg.LightLevel{MaxContent: 10000, MaxAverage: grey.MaxFALL}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "compared with the original file"},
		{name: "--skip-original-frame-check", args: []string{"--" + skipOriginalFrameCheckFlagName}},
	} {
		log, output, err := testRunEncodeHDR(t, dir, append([]string{"--" + originalFileFlagName, original}, tc.args...)...)
		if err != nil {
			t.Fatalf("%s: want the directory encoded, got %s\n%s", tc.name, err, log)
		}
		for _, line := range []string{
			"Measuring the content light level of segment seg_01.mkv, and with it every segment of " + filepath.Base(dir) + ", which declares no content light level",
			fmt.Sprintf("\tMeasured MaxCLL 10000, MaxFALL %d cd/m² over 36 frames in ", grey.MaxFALL),
		} {
			if !strings.Contains(log, line) {
				t.Errorf("%s: want %q in:\n%s", tc.name, line, log)
			}
		}
		var counted bool
		for line := range strings.SplitSeq(log, "\n") {
			counted = counted || (strings.Contains(line, "Count frames with") && strings.Contains(line, original))
		}
		if skipped := len(tc.args) > 0; skipped == counted {
			t.Errorf("%s: want the original file counted %t, got %t\n%s", tc.name, !skipped, counted, log)
		}
		testCheckMeasuredOutput(t, ctx, tc.name, log, output, want, testLightTagAssumed)
	}
}

// TestMeasureSegmentsSitings measures, as encode measures the segments of a pre-split directory,
// two segments of the same pictures, the red difference of their chroma alternating from column to
// column, the first declaring its chroma in the center and the second on the left: each segment is
// read at the siting it declares, so the light level is the larger of the two, the second's, where
// the first segment's siting read for both gives the first's. On the left a luma column lies on a
// chroma sample and takes its whole red, in the center it lies between two and takes three quarters
// of it; the first and last chroma columns hold no red, so that the center's edges, which repeat
// them, take none either (17 chroma columns). The two sitings are checked to give different light
// levels on these pictures, and the tag says the sitings declared. Skipped without ffmpeg and
// ffprobe.
func TestMeasureSegmentsSitings(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := t.Context()
	dir := t.TempDir()
	const frames = 3
	segment := func(name, location string) string {
		path := filepath.Join(dir, name)
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"color=c=black:size=34x16:rate=24,format=yuv420p10le,geq=lum=300:cb=512:cr='if(mod(X\\,2)\\,900\\,512)',"+
				"setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
			"-frames:v", strconv.Itoa(frames), "-c:v", "ffv1", "-chroma_sample_location", location, path).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", name, err, output)
		}
		return path
	}
	segments := []string{segment("seg_01.mkv", "center"), segment("seg_02.mkv", "left")}
	stats, err := getStreamsInfos(ctx, segments[0], false)
	if err != nil {
		t.Fatal(err)
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil || video.ChromaLocation != "center" {
		t.Fatalf("the first segment declares its chroma %+v, want center", video)
	}
	plan, err := planLightLevel("the segment seg_01.mkv", video, ffmpeg.HDRSideData{})
	if err != nil || !plan.measure || plan.config.Siting != lightlevel.SitingCenter {
		t.Fatalf("want a measure at the center, got %+v (%v)", plan, err)
	}
	// each siting on the frames of the segments, which are the same pictures
	at := func(siting lightlevel.Siting) lightlevel.Result {
		config := plan.config
		config.Siting = siting
		measure, err := lightlevel.New(config)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ffmpeg.FeedRawFrames(ctx, ffmpeg.FeedRawFramesConfig{Path: segments[1], Format: plan.format,
			Width: config.Width, Height: config.Height, Output: measure}); err != nil {
			t.Fatal(err)
		}
		return measure.Result()
	}
	center, left := at(lightlevel.SitingCenter), at(lightlevel.SitingLeft)
	if left.MaxCLL <= center.MaxCLL {
		t.Fatalf("the pictures give MaxCLL %d on the left and %d in the center: they do not tell the sitings apart", left.MaxCLL, center.MaxCLL)
	}
	durations := []time.Duration{125 * time.Millisecond, 125 * time.Millisecond}
	counted, err := liveMeasureSegmentsLightLevel(ctx, &plan, segments, durations, false, false, ffmpeg.HWDecoderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	want := lightlevel.Union(center, left)
	want.Frames = 2 * frames
	if counted != 2*frames || plan.result == nil || *plan.result != want {
		t.Errorf("want %+v over %d frames, got %+v over %d", want, 2*frames, plan.result, counted)
	}
	if got := plan.tag(); got != testLightTagDeclared {
		t.Errorf("want the tag %q, got %q", testLightTagDeclared, got)
	}
}

// TestMasterRefusesAMeasureOfOtherFrames makes the master of a PQ clip of 12 frames declaring no
// light level, its frames written to a measure told they are half their height: the measure reads
// 24 frames from the bytes of 12, and the master refuses a light level measured on other frames
// than the source holds, where without that check the light level of those 24 halves would be
// declared on the output. Skipped without ffmpeg and ffprobe.
func TestMasterRefusesAMeasureOfOtherFrames(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := testClipPQCodes(t, ctx, dir, "source.mkv", "500", "0.5", nil)
	stats, err := getStreamsInfos(ctx, source, false)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planLightLevel("the source", stats.VideoTrackSkippingCovers(), ffmpeg.HDRSideData{})
	if err != nil || !plan.measure {
		t.Fatalf("want a measure, got %+v (%v)", plan, err)
	}
	plan.config.Height /= 2
	segments := filepath.Join(dir, "segments")
	if err = os.Mkdir(segments, 0o755); err != nil {
		t.Fatal(err)
	}
	frames, _, err := createMasterSegments(ctx, source, segments, nil, false, ffmpeg.HWDecoderConfig{}, "", "", "", false, &plan)
	const want = "the content light level was measured on 24 frames where the source holds 12"
	if err == nil || err.Error() != want {
		t.Fatalf("want the error %q, got %v (%d frames, %+v)", want, err, frames, plan.result)
	}
	if plan.result != nil {
		t.Errorf("the measure of other frames was kept: %+v", *plan.result)
	}
}

// TestEncodeRefusesAnFFmpegWithoutContentLight runs encode on a PQ source declaring no light level,
// a file and a pre-split directory, with an ffmpeg refusing -content_light as ffmpeg 8 does (a
// shell script running the ffmpeg of the tests otherwise): the run is refused on that option before
// the detection and before the light level is measured, where without the check it measured the
// light level, after the detection for a file, and failed at its first encode. A shell script stands
// for ffmpeg, so the test runs on Unix alone.
func TestEncodeRefusesAnFFmpegWithoutContentLight(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for ffmpeg is a shell script")
	}
	encodeTools(t)
	ctx := t.Context()
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	refusing := filepath.Join(t.TempDir(), "ffmpeg")
	if err = os.WriteFile(refusing, []byte("#!/bin/sh\n"+
		"for arg; do [ \"$arg\" = -content_light ] && { echo \"Unrecognized option 'content_light'.\" >&2; "+
		"echo 'Error splitting the argument list: Option not found' >&2; exit 8; }; done\n"+
		"exec "+shellQuote(real)+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := testClipPQCodes(t, ctx, t.TempDir(), "source.mkv", "500", "0.5", nil)
	dir := t.TempDir()
	testClipPQCodes(t, ctx, dir, "seg_01.mkv", "500", "0.25", nil)
	testClipPQCodes(t, ctx, dir, "seg_02.mkv", "600", "0.25", nil)
	original := testClipPQCodes(t, ctx, t.TempDir(), "original.mkv", "500", "0.5", nil)
	for _, tc := range []struct {
		name, source string
		args         []string
	}{
		{name: "a file", source: file},
		{name: "a pre-split directory", source: dir, args: []string{"--" + originalFileFlagName, original}},
	} {
		log, output, err := testRunEncodeHDR(t, tc.source, append([]string{"--" + ffmpegPathFlagName, refusing}, tc.args...)...)
		const want = "is declared on the output with ffmpeg's -content_light option: " +
			"this ffmpeg has no -content_light option (ffmpeg 9.0 and newer)"
		if err == nil || !strings.Contains(log, want) {
			t.Errorf("%s: want the run refused with %q, got %v:\n%s", tc.name, want, err, log)
		}
		for _, step := range []string{"Detecting scenes", "Measuring the content light level"} {
			if strings.Contains(log, step) {
				t.Errorf("%s: %q printed before the refusal:\n%s", tc.name, step, log)
			}
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Errorf("%s: the output exists (%v)", tc.name, err)
		}
	}
}
