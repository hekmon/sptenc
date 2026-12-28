package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestOutputChromaLocation holds where the chroma location the output of encode must declare comes
// from: the left for pictures sptenc subsampled itself, a 4:2:0 source's own, nothing for a source
// declaring none or no source, and for a source of another subsampling the location its first input
// declares, probed (a 4:2:0 master), nothing when that input is not 4:2:0 either (4:2:2 segments).
func TestOutputChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	master := testSegmentDeclaring(t, ctx, dir, "master.mkv",
		"testsrc2=size=64x64:rate=24:duration=0.25,format=yuv420p10le,setparams=chroma_location=topleft", "-c:v", "ffv1")
	segment422 := testSegmentDeclaring(t, ctx, dir, "segment422.mkv",
		"testsrc2=size=64x64:rate=24:duration=0.25,format=yuv422p10le,setparams=chroma_location=topleft", "-c:v", "ffv1")
	for _, tc := range []struct {
		name       string
		source     *ffmpeg.FFProbeBinaryStream
		converted  bool
		firstInput string
		want       chromaExpectation
	}{
		{"RGB or full chroma source", &ffmpeg.FFProbeBinaryStream{PixFmt: "gbrp16le"}, true, master, chromaExpectation{"left", "master"}},
		{"4:2:0 source", &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv420p", ChromaLocation: "center"}, false, master, chromaExpectation{"center", "source"}},
		{"4:2:0 source declaring none", &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv420p"}, false, master, chromaExpectation{"", "source"}},
		{"4:2:2 source, its 4:2:0 master", &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv422p10le", ChromaLocation: "left"}, false, master, chromaExpectation{"topleft", "master"}},
		{"4:2:2 segments", &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv422p10le", ChromaLocation: "topleft"}, false, segment422, chromaExpectation{"", "master"}},
		{"no source", nil, false, master, chromaExpectation{}},
	} {
		if got := outputChromaLocation(ctx, tc.source, tc.converted, tc.firstInput, false); got.location != tc.want.location ||
			(got.location != "" && got.origin != tc.want.origin) {
			t.Errorf("%s: want %+v, got %+v", tc.name, tc.want, got)
		}
	}
}

// TestVerifyChromaLocation checks the comparison of the chroma location an output declares, in its
// container and in its bitstream, with the one its pictures are sited at, on libx265 encodes ffmpeg
// writes: an encode declaring topleft in both places warns of nothing against topleft and of both
// places against left, naming where the location expected comes from; a copy of it whose bitstream
// declares left, its container topleft, warns of its bitstream alone against topleft. Without a
// location expected, the container and the bitstream are compared with each other: that copy warns
// of their disagreement, the encode of nothing, and neither does an FFV1 file, which has no
// bitstream sptenc reads.
func TestVerifyChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	encode := testSegmentDeclaring(t, ctx, dir, "encode.mkv",
		"testsrc2=size=64x64:rate=24:duration=0.25,format=yuv420p10le,setparams=chroma_location=topleft",
		"-c:v", "libx265", "-x265-params", "log-level=error")
	ffv1 := testSegmentDeclaring(t, ctx, dir, "ffv1.mkv",
		"testsrc2=size=64x64:rate=24:duration=0.25,format=yuv420p10le,setparams=chroma_location=topleft", "-c:v", "ffv1")
	bitstreamLeft := filepath.Join(dir, "bitstream_left.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", encode,
		"-c", "copy", "-bsf:v", "hevc_metadata=chroma_sample_loc_type=0", bitstreamLeft).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", bitstreamLeft, err, output)
	}
	for _, tc := range []struct {
		name     string
		output   string
		chroma   chromaExpectation
		warnings []string
	}{
		{"both places declaring the pictures' location", encode, chromaExpectation{"topleft", "source"}, nil},
		{"both places declaring another location", encode, chromaExpectation{"left", "master"}, []string{
			"WARNING: output chroma_location (topleft) does not match the master (left)",
			"WARNING: the output's bitstream declares the topleft chroma location, where its pictures are sited at the master's (left)",
		}},
		{"the bitstream declaring another location", bitstreamLeft, chromaExpectation{"topleft", "source"}, []string{
			"WARNING: the output's bitstream declares the left chroma location, where its pictures are sited at the source's (topleft)",
		}},
		{"no location expected, the two places disagreeing", bitstreamLeft, chromaExpectation{}, []string{
			"WARNING: the output's bitstream declares the left chroma location, its container the topleft one: ffmpeg's decoder reads the bitstream's",
		}},
		{"no location expected, the two places agreeing", encode, chromaExpectation{}, nil},
		{"no location expected, no bitstream read", ffv1, chromaExpectation{}, nil},
	} {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: tc.output})
		if err != nil {
			t.Fatal(err)
		}
		video := stats.VideoTrackSkippingCovers()
		var bitstream *ffmpeg.FFProbeFrame
		if video.CodecName == ffmpeg.CodecVideoHEVC {
			frame, err := ffmpeg.BitstreamSideData(ctx, ffmpeg.BitstreamSideDataConfig{Path: tc.output, Codec: video.CodecName, TempDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			bitstream = &frame
		}
		var out bytes.Buffer
		verifyChromaLocation(&out, video, bitstream, nil, tc.chroma)
		var got []string
		for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
			if line != "" {
				got = append(got, line)
			}
		}
		if !slices.Equal(got, tc.warnings) {
			t.Errorf("%s: want the warnings %q, got %q", tc.name, tc.warnings, got)
		}
	}
}

// TestEncodeDeclaresTheSourceChromaLocation runs encode with libx265 on an 8-bit 4:2:0 source
// declaring the topleft chroma location, and requires its output to declare it in its container and
// in its bitstream, without a warning of its chroma location. With ffmpeg 9.0.2 the master of such
// a source declared none (its conversion to 10 bits dropped it), libx265 then wrote none, and the
// output read as left.
func TestEncodeDeclaresTheSourceChromaLocation(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	work := t.TempDir()
	source := testSegmentDeclaring(t, ctx, t.TempDir(), "source.mkv",
		"testsrc2=size=320x192:rate=24:duration=0.5,format=yuv420p,setparams=chroma_location=topleft", "-c:v", "ffv1")
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, source, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
	if err != nil {
		t.Fatal(err)
	}
	if got := stats.VideoTrackSkippingCovers().ChromaLocation; got != "topleft" {
		t.Errorf("the output declares the %q chroma location, want topleft", got)
	}
	frame, err := ffmpeg.BitstreamSideData(ctx, ffmpeg.BitstreamSideDataConfig{Path: output, Codec: ffmpeg.CodecVideoHEVC, TempDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if frame.ChromaLocation != "topleft" {
		t.Errorf("the output's bitstream declares the %q chroma location, want topleft", frame.ChromaLocation)
	}
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "chroma") && strings.HasPrefix(line, "WARNING") {
			t.Errorf("want no warning of the output's chroma location, got %q", line)
		}
	}
}

// TestEncodePreSplit422NVEncChromaLocation runs encode with hevc_nvenc on a pre-split directory of
// FFV1 4:2:2 segments declaring topleft. hevc_nvenc converts them to 4:2:0 itself and gets no
// bitstream filter, its input not being 4:2:0 (see ffmpeg.EncodeChromaLocation): the output's track
// declares topleft and its bitstream none, read as left, and where sptenc does not know where the
// pictures are sited the end check compares the two (see verifyChromaLocation): the run must warn
// of their disagreement, once. It said nothing before that comparison. Skipped without hevc_nvenc
// and where it does not encode.
func TestEncodePreSplit422NVEncChromaLocation(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	source := "testsrc2=size=320x192:rate=24:duration=%s,format=yuv422p10le,setparams=chroma_location=topleft"
	testSegmentDeclaring(t, ctx, dir, "seg_01.mkv", fmt.Sprintf(source, "0.5"), "-c:v", "ffv1")
	testSegmentDeclaring(t, ctx, dir, "seg_02.mkv", fmt.Sprintf(source, "0.5"), "-c:v", "ffv1")
	original := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv", fmt.Sprintf(source, "1"), "-c:v", "ffv1")
	probe := filepath.Join(t.TempDir(), "probe.mkv")
	if err := ffmpeg.HEVCNVEncEncodeQP(ctx, ffmpeg.HEVCNVEncEncodeQPConfig{Input: filepath.Join(dir, "seg_01.mkv"),
		Preset: ffmpeg.NVEncPresetP7, Quantization: 30, Output: probe}); err != nil {
		t.Skipf("%s does not encode on this machine: %s", ffmpeg.HEVCEncoderNVEnc, err)
	}
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderNVEnc),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	const want = "WARNING: the output's bitstream declares the left chroma location, its container the topleft one: ffmpeg's decoder reads the bitstream's"
	var got int
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "chroma") && strings.HasPrefix(line, "WARNING") {
			if line != want {
				t.Errorf("unexpected warning %q", line)
			}
			got++
		}
	}
	if got != 1 {
		t.Errorf("want the warning %q once, got it %d times:\n%s", want, got, log)
	}
}

// TestSubsampleChromaLocation holds where vmaf sites the chroma of an input it subsamples itself:
// at the location the other file declares when that file is 4:2:0 and declares one, an RGB or full
// chroma reference against the distorted video, an RGB distorted video against the reference, and
// nowhere else (the left, encode's), with the words its line says.
func TestSubsampleChromaLocation(t *testing.T) {
	stream := func(pixFmt, location string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{PixFmt: pixFmt, ChromaLocation: location}
	}
	for _, tc := range []struct {
		name                 string
		reference, distorted *ffmpeg.FFProbeBinaryStream
		location, siting     string
	}{
		{"RGB reference", stream("gbrp10le", ""), stream("yuv420p10le", "center"), "center", "the center chroma siting the distorted video declares"},
		{"full chroma reference", stream("yuv444p10le", "left"), stream("yuv420p", "topleft"), "topleft", "the topleft chroma siting the distorted video declares"},
		{"RGB distorted video", stream("yuv420p10le", "topleft"), stream("gbrp16le", ""), "topleft", "the topleft chroma siting the reference declares"},
		{"the other file declaring none", stream("gbrp10le", ""), stream("yuv420p10le", ""), "", ""},
		{"the other file declaring unspecified", stream("gbrp10le", ""), stream("yuv420p10le", "unspecified"), "", ""},
		{"the other file 4:2:2", stream("gbrp10le", ""), stream("yuv422p10le", "topleft"), "", ""},
		{"two RGB files", stream("gbrp10le", ""), stream("gbrp16le", ""), "", ""},
		{"two 4:2:0 files", stream("yuv420p10le", "topleft"), stream("yuv420p10le", "left"), "", ""},
		{"a full chroma distorted video", stream("yuv420p10le", "topleft"), stream("yuv444p10le", ""), "", ""},
	} {
		if location, siting := subsampleChromaLocation(tc.reference, tc.distorted); location != tc.location || siting != tc.siting {
			t.Errorf("%s: want %q and %q, got %q and %q", tc.name, tc.location, tc.siting, location, siting)
		}
	}
}

// TestVMAFSubsamplesAtTheOtherFilesLocation runs vmaf on an RGB clip, and on its 4:4:4 conversion,
// as the reference, against the same pictures converted to 4:2:0 with the chroma sited in the
// center and declaring it: the reference is subsampled at that location, said on its line, and
// scores 100 on every frame. Subsampled on the left as encode's master is, both inputs relabelled
// with the same location before libvmaf, it scored a minimum of 99.60289 (RGB) and 99.598703
// (4:4:4) with ffmpeg's master build.
func TestVMAFSubsamplesAtTheOtherFilesLocation(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	rgb := testSegmentDeclaring(t, ctx, dir, "rgb.mkv", "testsrc2=size=640x360:rate=24:duration=0.5,format=gbrp10le,setparams=color_primaries=bt709:color_trc=bt709",
		"-c:v", "ffv1")
	convert := func(name, filter string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", rgb, "-vf", filter,
			"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to write %s: %s\n%s", name, err, output)
		}
		return path
	}
	full := convert("yuv444.mkv", "scale=out_color_matrix=bt709:out_range=tv,format=yuv444p10le")
	center := convert("center.mkv", "scale=out_color_matrix=bt709:out_range=tv:out_chroma_loc=center,format=yuv420p10le")
	for _, tc := range []struct{ name, reference, line string }{
		{"RGB", rgb, "RGB reference (gbrp10le): converted to YUV with the bt709 matrix declared by the distorted video, in limited range with the center chroma siting the distorted video declares"},
		{"4:4:4", full, "Full chroma reference (yuv444p10le): subsampled to 4:2:0 with the center chroma siting the distorted video declares"},
	} {
		log, err := runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), tc.reference, center)
		if err != nil {
			t.Fatalf("%s: vmaf: %s\n%s", tc.name, err, log)
		}
		if !strings.Contains(log, tc.line) {
			t.Errorf("%s: want the line %q in:\n%s", tc.name, tc.line, log)
		}
		_, figures, found := strings.Cut(log, "\nFidelity:\n")
		if !found {
			t.Fatalf("%s: no report in:\n%s", tc.name, log)
		}
		rows := strings.Split(figures, "\n")
		if len(rows) < 3 {
			t.Fatalf("%s: no figures in:\n%s", tc.name, log)
		}
		if minimum := strings.TrimSpace(strings.Split(rows[2], "│")[0]); minimum != "100" {
			t.Errorf("%s: want a minimum of 100, got %s:\n%s", tc.name, minimum, log)
		}
	}
}
