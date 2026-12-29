package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestEncodePreSplitPixelFormat runs encode for real on a pre-split directory whose second segment
// holds another pixel format than the first: 8 bits among 10, the mix whose final VMAF scored
// 2.516169 of fidelity against 93.456614 for one format, and 4:4:4 among 4:2:0, the mix that
// completed soundly and would have given every segment a master. Both fail at once with the error
// naming the segment and both formats, and the temporary directory holds neither a master nor an
// encode.
func TestEncodePreSplitPixelFormat(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
	segment := func(dir, name, pixFmt string) {
		testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=320x192:rate=24:duration=0.5",
			"-pix_fmt", pixFmt, "-c:v", "ffv1")
	}
	for _, tc := range []struct {
		odd     string
		refusal string
	}{
		{"yuv420p", "segment seg_02.mkv holds yuv420p pictures where seg_01.mkv holds yuv420p10le ones"},
		{"yuv444p10le", "segment seg_02.mkv holds yuv444p10le pictures where seg_01.mkv holds yuv420p10le ones"},
	} {
		dir, work := t.TempDir(), t.TempDir()
		segment(dir, "seg_01.mkv", "yuv420p10le")
		segment(dir, "seg_02.mkv", tc.odd)
		segment(dir, "seg_03.mkv", "yuv420p10le")
		log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
		if err == nil {
			t.Fatalf("%s: expected the directory refused, the run completed\n%s", tc.odd, log)
		}
		if !strings.Contains(log, tc.refusal) {
			t.Errorf("%s: expected %q in:\n%s", tc.odd, tc.refusal, log)
		}
		if written, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "seg_*")); len(written) > 0 {
			t.Errorf("%s: expected no master nor encode, found %v", tc.odd, written)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
			t.Errorf("%s: expected no output", tc.odd)
		}
	}
}

// TestEncodePreSplitRefusesHDR runs encode for real (libx265, --debug, scratch cache and temporary
// directories) on pre-split directories of three segments, with an original file declaring BT.709's
// transfer. Segments declaring HLG's are refused naming the first segment, which stands for every
// other one, and its transfer, before the frames of the segments are counted, any master or encode
// is written or the stats cache is opened, the temporary directory of the run gone with nothing said
// of it, and no output. Segments declaring the PQ transfer and BT.2020's primaries and matrix are
// encoded with the HDR model of their height where libvmaf runs the HDR models, the end check of the
// HDR metadata reading the output's bitstream and saying nothing, and refused with what those
// need before their frames are counted otherwise (see hdrModels). Segments declaring BT.709's
// transfer with an original file declaring PQ complete as any SDR directory: the original file is
// not what is encoded.
func TestEncodePreSplitRefusesHDR(t *testing.T) {
	encodeTools(t)
	hdr := hdrModels(t)
	ctx := context.Background()
	run := func(dir, original string) (log, work string, err error) {
		t.Helper()
		work = t.TempDir()
		if err = os.Mkdir(filepath.Join(work, "tmp"), 0o755); err != nil {
			t.Fatal(err)
		}
		log, err = runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, filepath.Join(work, "tmp"), "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
		return
	}
	refused := func(name, log, work string, err error, refusal string) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: expected the directory refused, the run completed\n%s", name, log)
			return
		}
		if !strings.Contains(log, refusal) {
			t.Errorf("%s: expected %q in:\n%s", name, refusal, log)
		}
		for _, later := range []string{"Counting the frames", "Finding optimal QP", "Using stats cache"} {
			if strings.Contains(log, later) {
				t.Errorf("%s: %q printed, the refusal should have stopped the run before\n%s", name, later, log)
			}
		}
		if dirs, globErr := filepath.Glob(filepath.Join(work, "tmp", "sptenc-*")); globErr != nil || len(dirs) != 0 {
			t.Errorf("%s: nothing was written, expected no temporary directory left, got %v (%v)", name, dirs, globErr)
		}
		if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
			t.Errorf("%s: nothing was written, expected no %q in:\n%s", name, left, log)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
			t.Errorf("%s: expected no output", name)
		}
	}
	segments := func(transfer string) string {
		dir := t.TempDir()
		for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
			testClipTransfer(t, ctx, dir, name, transfer)
		}
		return dir
	}
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
	// the segments declaring HLG
	dir := segments("arib-std-b67")
	log, work, err := run(dir, original)
	refused("HLG", log, work, err, "segment seg_01.mkv, and with it every segment of "+filepath.Base(dir)+
		", declares the arib-std-b67 transfer (HLG): libvmaf refuses HLG pictures for the HDR VMAF models, so sptenc has no model to gate them")
	// the segments declaring PQ
	dir = segments("smpte2084")
	log, work, err = run(dir, original)
	if !hdr.runs {
		refused("PQ without the HDR models", log, work, err,
			"the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: "+hdr.refusal)
	} else {
		if err != nil {
			t.Fatalf("PQ: expected the directory encoded, got %s\n%s", err, log)
		}
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(work, "output.mkv")})
		if err != nil {
			t.Fatalf("PQ: failed to probe the output: %s", err)
		}
		if video := stats.VideoTrack(); video == nil || video.Tags["SPTENC_VMAF_MODEL"] != string(ffmpeg.VMAFModelHDRFHD) ||
			video.ColorTransfer != "smpte2084" {
			t.Errorf("PQ: expected the output declaring PQ and tagged with %s, got %+v", ffmpeg.VMAFModelHDRFHD, video)
		}
		// the end check of the HDR metadata read the output's bitstream, against the first
		// segment's, and found nothing to say
		for _, read := range []string{"Copy the first packet, for its colours and chroma location, to a raw stream", "List the keyframes",
			"Read every keyframe's mastering display and light level"} {
			if !strings.Contains(log, read) {
				t.Errorf("PQ: expected the output's bitstream read by the end check (%q), got\n%s", read, log)
			}
		}
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, "WARNING: output") || strings.Contains(line, "HDR metadata") {
				t.Errorf("PQ: expected nothing said of the output's metadata, got %q", line)
			}
		}
	}
	// the original file declaring PQ, the segments BT.709's transfer: not refused
	pqOriginal := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv",
		"testsrc2=size=320x192:rate=24:duration=1.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	log, work, err = run(segments("bt709"), pqOriginal)
	if err != nil {
		t.Fatalf("segments declaring BT.709's transfer with an original file declaring PQ: want the run completed, got %s\n%s", err, log)
	}
	if strings.Contains(log, "hdr_vmaf") || strings.Contains(log, "(PQ)") || strings.Contains(log, "(HLG)") {
		t.Errorf("segments declaring BT.709's transfer: want nothing said of HDR, got\n%s", log)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr != nil {
		t.Errorf("segments declaring BT.709's transfer: want the output written (%v)", statErr)
	}
}

// TestEncodePreSplitDeclaresTheSegmentsColors runs encode for real (libx265, scratch cache and
// temporary directories) on a pre-split directory of three segments declaring BT.709's primaries,
// transfer and matrix, with an original file of their 36 frames declaring BT.2020's primaries and
// PQ's transfer, as an upscaler's segments of another original would: the output holds the
// segments' pictures and must declare their primaries and transfer, with no warning of its colors.
// It declared the original's, PQ over BT.709 pictures, the end of the run warning that its
// transfer did not match the first segment's.
func TestEncodePreSplitDeclaresTheSegmentsColors(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
		testSegmentDeclaring(t, ctx, dir, name,
			"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv",
			"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	}
	original := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv",
		"testsrc2=size=320x192:rate=24:duration=1.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	for path, want := range map[string][2]string{
		filepath.Join(dir, "seg_01.mkv"): {"bt709", "bt709"},
		original:                         {"bt2020", "smpte2084"},
	} {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatalf("failed to probe %s: %s", path, err)
		}
		if video := stats.VideoTrack(); video == nil || [2]string{video.ColorPrimaries, video.ColorTransfer} != want {
			t.Fatalf("%s: want primaries and transfer %v, got %+v", filepath.Base(path), want, video)
		}
	}
	log, work, err := runPreSplit(t, original, dir)
	if err != nil {
		t.Fatalf("want the run completed, got %s\n%s", err, log)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(work, "output.mkv")})
	if err != nil {
		t.Fatalf("failed to probe the output: %s\n%s", err, log)
	}
	video := stats.VideoTrack()
	if video == nil {
		t.Fatalf("the output holds no video stream\n%s", log)
	}
	if got, want := [4]string{video.ColorPrimaries, video.ColorTransfer, video.ColorSpace, video.ColorRange},
		[4]string{"bt709", "bt709", "bt709", "tv"}; got != want {
		t.Errorf("want the output declaring the segments' primaries, transfer, matrix and range %v, got %v", want, got)
	}
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "WARNING: output color") || strings.HasPrefix(line, "WARNING: could not probe the encoded video") {
			t.Errorf("want no warning of the output's colors, got %q", line)
		}
	}
}

// TestEncodePreSplitSaysTheOriginalColors runs encode for real (libx265, scratch cache and
// temporary directories) on a pre-split directory of three segments declaring neither primaries nor
// a transfer, with an original file of their 36 frames declaring BT.2020's primaries and PQ's
// transfer: the remux declares the original's for want of the segments', with its matrix, and the
// run says so, one line each, naming the value and where it comes from; not of the range, which
// the segments declare. It completed without a word on an output declaring PQ.
func TestEncodePreSplitSaysTheOriginalColors(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
		testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=320x192:rate=24:duration=0.5", "-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	}
	original := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv",
		"testsrc2=size=320x192:rate=24:duration=1.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(dir, "seg_01.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	if video := stats.VideoTrack(); video == nil || video.ColorPrimaries != "" || video.ColorTransfer != "" {
		t.Fatalf("seg_01.mkv: want neither primaries nor a transfer declared, got %+v", video)
	}
	log, work, err := runPreSplit(t, original, dir)
	if err != nil {
		t.Fatalf("want the run completed, got %s\n%s", err, log)
	}
	if stats, err = ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(work, "output.mkv")}); err != nil {
		t.Fatalf("failed to probe the output: %s\n%s", err, log)
	}
	if video := stats.VideoTrack(); video == nil || [2]string{video.ColorPrimaries, video.ColorTransfer} != [2]string{"bt2020", "smpte2084"} {
		t.Errorf("want the output declaring the original's primaries and transfer, got %+v", video)
	}
	var got []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "WARNING: output color") {
			got = append(got, line)
		}
	}
	if want := []string{
		"WARNING: output colorspace (bt2020nc) is the original file's: the encoded video declares none",
		"WARNING: output color_trc (smpte2084) is the original file's: the encoded video declares none",
		"WARNING: output color_primaries (bt2020) is the original file's: the encoded video declares none",
	}; !slices.Equal(got, want) {
		t.Errorf("want the lines %q, got %q\n%s", want, got, log)
	}
}

// TestEncodePreSplitVideoStreamIndex runs encode for real on a pre-split directory whose second
// segment holds its audio first, its video therefore at another index than the first segment's: the
// run fails at once with the error naming both segments and both indexes, nothing was encoded and
// no output was written, where it paid the whole search, wrote the merge of the segments that is
// the reference of the final VMAF with the odd segment's audio in its video track, and failed on a
// frame count that named nothing. Nothing having been written, the temporary directory of the run
// is gone and nothing says it was left for inspection.
func TestEncodePreSplitVideoStreamIndex(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
	dir, work := t.TempDir(), t.TempDir()
	const source = "testsrc2=size=320x192:rate=24:duration=0.5"
	_, videoFirstIndex := testSegmentWithAudio(t, ctx, dir, "seg_01.mkv", source, "yuv420p", false)
	_, audioFirstIndex := testSegmentWithAudio(t, ctx, dir, "seg_02.mkv", source, "yuv420p", true)
	testSegmentWithAudio(t, ctx, dir, "seg_03.mkv", source, "yuv420p", false)
	if videoFirstIndex != 0 || audioFirstIndex != 1 {
		t.Fatalf("the video streams of the segments sit at index %d and %d, want 0 and 1", videoFirstIndex, audioFirstIndex)
	}
	log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
	if err == nil {
		t.Fatalf("expected the directory refused, the run completed\n%s", log)
	}
	if want := "segment seg_02.mkv holds its video as stream 1 where seg_01.mkv holds its video as stream 0: the segments of a directory must all hold their video at the same index, the concat demuxer matching the streams of its files by index"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if written, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "*")); len(written) > 0 {
		t.Errorf("expected nothing written in the temporary directory of the run, found %v", written)
	}
	if dirs, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(dirs) != 0 {
		t.Errorf("nothing was written, expected no temporary directory left, got %v (%v)", dirs, globErr)
	}
	if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
		t.Errorf("nothing was written, expected no %q in:\n%s", left, log)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// TestEncodePreSplitFrameRate runs encode for real on a pre-split directory whose second segment is
// at another frame rate than the first: the run fails at once with the error naming the segment and
// both rates, and nothing was encoded, where the search refused such a directory only after the
// first segment had been encoded three times.
func TestEncodePreSplitFrameRate(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
	dir, work := t.TempDir(), t.TempDir()
	for _, segment := range []struct{ name, rate string }{{"seg_01.mkv", "24/1"}, {"seg_02.mkv", "25/1"}, {"seg_03.mkv", "24/1"}} {
		testSegmentDeclaring(t, ctx, dir, segment.name, "testsrc2=size=320x192:rate="+segment.rate+":duration=0.5",
			"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	}
	log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
	if err == nil {
		t.Fatalf("expected the directory refused, the run completed\n%s", log)
	}
	if want := "segment seg_02.mkv is at 25/1 fps where seg_01.mkv is at 24/1 fps"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if written, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "seg_*")); len(written) > 0 {
		t.Errorf("expected no master nor encode, found %v", written)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// TestEncodePreSplitChromaLocation runs encode for real on a pre-split directory whose second segment
// is subsampled at another chroma location than the two others, and declares it: the run fails at
// once with the error naming the segment and both locations, and nothing was encoded, where such a
// directory completed with status 0 into an output declaring the first segment's location for the
// odd segment's pictures too.
func TestEncodePreSplitChromaLocation(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
	dir, work := t.TempDir(), t.TempDir()
	source := "testsrc2=size=320x192:rate=24:duration=0.5"
	testSegmentSited(t, ctx, dir, "seg_01.mkv", source, "yuv420p", "left")
	testSegmentSited(t, ctx, dir, "seg_02.mkv", source, "yuv420p", "center")
	testSegmentSited(t, ctx, dir, "seg_03.mkv", source, "yuv420p", "left")
	log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
	if err == nil {
		t.Fatalf("expected the directory refused, the run completed\n%s", log)
	}
	if want := "segment seg_02.mkv declares the center chroma location where seg_01.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if written, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "seg_*")); len(written) > 0 {
		t.Errorf("expected no master nor encode, found %v", written)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// TestEncodePreSplitPictureSize runs encode for real on a pre-split directory whose second segment
// has another picture size than the first: the run fails at once with the error naming the
// segment and both sizes, and nothing was encoded (the temporary directory holds no encoded
// segment). A directory of one size is the control: it gets past that check, and the run does not
// stop on it. Its original holds the 36 frames of its three segments of 12, so that the comparison
// of their frames with the original's warns of nothing on the control.
func TestEncodePreSplitPictureSize(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	run := func(dir string) (string, string, error) {
		work := t.TempDir()
		log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
		return log, work, err
	}
	same := t.TempDir()
	for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
		testSegmentSized(t, ctx, same, name, 320, 192)
	}
	if log, _, err := run(same); err != nil || strings.Contains(log, "picture size") {
		t.Errorf("a directory of one size: expected the encode to complete, got %v\n%s", err, log)
	} else if warnings := frameCheckWarnings(log); len(warnings) > 0 {
		t.Errorf("a directory of one size: expected no warning of the comparison with the original, got %q", warnings)
	}
	mixed := t.TempDir()
	testSegmentSized(t, ctx, mixed, "seg_01.mkv", 320, 192)
	testSegmentSized(t, ctx, mixed, "seg_02.mkv", 320, 176)
	testSegmentSized(t, ctx, mixed, "seg_03.mkv", 320, 192)
	log, work, err := run(mixed)
	if err == nil {
		t.Fatalf("expected the directory refused, the run completed\n%s", log)
	}
	if want := "segment seg_02.mkv holds 320x176 pictures where seg_01.mkv holds 320x192 ones"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	encoded, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "*qp*"))
	if len(encoded) > 0 {
		t.Errorf("expected no encode, found %v", encoded)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// The frames of a pre-split directory against the original file. The original is 1.5 s of
// testsrc2 at 24 fps, 36 frames, and the segments are cut from it by frame ranges [A, B), the end
// excluded as the trim filter excludes it: [0, 12), [12, 24) and [24, 36) hold its 36 frames, [13, 24)
// in place of the second leaves its frame 12 out.
const originalFramesSource = "testsrc2=size=320x192:rate=24:duration=1.5"

var (
	everyFrame       = [][2]int{{0, 12}, {12, 24}, {24, 36}}
	oneFrameMissing  = [][2]int{{0, 12}, {13, 24}, {24, 36}}
	frameCheckPrefix = []string{ // the warnings of the comparison, before the search and in the output
		"WARNING: the segments ", "WARNING: the output ", "WARNING: the original file", "WARNING: the frame rate of the original file",
		"WARNING: could not count the frames", "WARNING: segment ",
	}
)

// testOriginalFile makes an original file of the lavfi source given, FFV1 in the pixel format given.
func testOriginalFile(t *testing.T, ctx context.Context, source, pixFmt string) string {
	t.Helper()
	return testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv", source, "-pix_fmt", pixFmt, "-c:v", "ffv1")
}

// testCutSegments cuts the frame ranges given out of original into a new directory, FFV1 in the
// pixel format of original, named seg_01.mkv and on, and returns that directory.
func testCutSegments(t *testing.T, ctx context.Context, original string, ranges [][2]int) string {
	t.Helper()
	dir := t.TempDir()
	for i, r := range ranges {
		name := fmt.Sprintf("seg_%02d.mkv", i+1)
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", original,
			"-vf", fmt.Sprintf("trim=start_frame=%d:end_frame=%d,setpts=PTS-STARTPTS", r[0], r[1]), "-c:v", "ffv1",
			filepath.Join(dir, name)).CombinedOutput(); err != nil {
			t.Fatalf("failed to cut %s: %s\n%s", name, err, output)
		}
	}
	return dir
}

// runPreSplit runs encode for real on the directory dir with original as --original-file (libx265,
// --debug, scratch cache and temporary directories), extra flags before the arguments, and returns
// its log and the directory its temporary directory and its output (output.mkv) are in.
func runPreSplit(t *testing.T, original, dir string, extra ...string) (log, work string, err error) {
	t.Helper()
	work = t.TempDir()
	args := append([]string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
		"--" + tmpDirFlagName, work, "--" + originalFileFlagName, original}, extra...)
	log, err = runSptenc(t, nil, append(args, dir, filepath.Join(work, "output.mkv"))...)
	return
}

// frameCheckWarnings returns the warnings of the comparison with the original file in log.
func frameCheckWarnings(log string) (warnings []string) {
	for line := range strings.SplitSeq(log, "\n") {
		for _, prefix := range frameCheckPrefix {
			if strings.HasPrefix(line, prefix) {
				warnings = append(warnings, line)
				break
			}
		}
	}
	return
}

// countLines returns the "Count frames with" lines of --debug naming path.
func countLines(log, path string) (lines []string) {
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "DEBUG: Count frames with: ") && strings.Contains(line, path) {
			lines = append(lines, line)
		}
	}
	return
}

// requireInLog fails the test unless want is in log, before the first occurrence of mark when mark
// is there, or after it when after is true.
func requireInLog(t *testing.T, log, want, mark string, after bool) {
	t.Helper()
	at := strings.Index(log, want)
	if at < 0 {
		t.Errorf("expected %q in:\n%s", want, log)
		return
	}
	markAt := strings.Index(log, mark)
	if markAt < 0 {
		t.Errorf("expected %q in:\n%s", mark, log)
		return
	}
	if after && at < markAt {
		t.Errorf("expected %q after %q in:\n%s", want, mark, log)
	} else if !after && at > markAt {
		t.Errorf("expected %q before %q in:\n%s", want, mark, log)
	}
}

const (
	searchStartLine = "Finding optimal QP for each segment..."
	remuxedLine     = "Remuxed to final file"
)

// TestEncodePreSplitVideoToolboxNot10Bit runs encode for real with hevc_videotoolbox on pre-split
// directories of two segments of 12 frames that VideoToolbox decodes and that are not 10-bit: 8-bit
// H.264, 8-bit HEVC and 12-bit HEVC (see ffmpeg.HEVCVideoToolboxEncodeQP, whose filters fail such an
// input when they take its frames for hardware ones), and of 10-bit gray ones, in HEVC and in FFV1, and
// 10-bit ones with an alpha channel, in FFV1, which the encoder does not take as they are. Each run must complete, its output holding the
// 24 frames of the original file, a frame apart. Skipped without hevc_videotoolbox, and a case
// without the encoder of its segments.
func TestEncodePreSplitVideoToolboxNot10Bit(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	encoders, err := ffmpeg.GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	if !encoders.Has(string(ffmpeg.HEVCEncoderVideoToolbox)) {
		t.Skipf("ffmpeg has no %s encoder", ffmpeg.HEVCEncoderVideoToolbox)
	}
	for _, tc := range []struct {
		name, encoder, pixFmt string
	}{
		{"8-bit H.264", "libx264", "yuv420p"},
		{"8-bit HEVC", "libx265", "yuv420p"},
		{"12-bit HEVC", "libx265", "yuv420p12le"},
		{"10-bit gray HEVC", "libx265", "gray10le"},
		{"10-bit gray FFV1", "ffv1", "gray10le"},
		{"10-bit 4:2:0 FFV1 with alpha", "ffv1", "yuva420p10le"},
		{"10-bit 4:2:2 FFV1 with alpha", "ffv1", "yuva422p10le"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !encoders.Has(tc.encoder) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			const source = "testsrc2=size=320x192:rate=24:duration=1"
			original := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv", source, "-pix_fmt", tc.pixFmt, "-c:v", "ffv1")
			dir := t.TempDir()
			for name, frames := range map[string]string{"seg_01.mkv": "0:end_frame=12", "seg_02.mkv": "12:end_frame=24"} {
				testSegmentDeclaring(t, ctx, dir, name, source+",trim=start_frame="+frames+",setpts=PTS-STARTPTS",
					"-pix_fmt", tc.pixFmt, "-c:v", tc.encoder)
			}
			work := t.TempDir()
			log, err := runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderVideoToolbox),
				"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
				"--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, dir, filepath.Join(work, "output.mkv"))
			if err != nil {
				t.Fatalf("expected the run to complete, got %v\n%s", err, log)
			}
			want := make([]string, 24)
			for i := range want {
				want[i] = fmt.Sprintf("%.3f", float64(i)/24)
			}
			output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries",
				"frame=pts_time", "-of", "csv=p=0", filepath.Join(work, "output.mkv")).Output()
			if err != nil {
				t.Fatalf("failed to decode the output: %s", err)
			}
			var got []string
			for _, field := range strings.Fields(string(output)) {
				seconds, err := strconv.ParseFloat(strings.TrimSuffix(field, ","), 64)
				if err != nil {
					t.Fatalf("unreadable time %q", field)
				}
				got = append(got, fmt.Sprintf("%.3f", seconds))
			}
			if !slices.Equal(got, want) {
				t.Errorf("the output shows %d frames at %v, want 24 at %v", len(got), got, want)
			}
		})
	}
}

// TestEncodePreSplitOriginalFramesMissing runs encode for real on segments missing one frame of the
// original file: the run warns before the search, with both counts and the offset of the audio at
// the end of the output, warns again once the output is written that the output holds the segments'
// frames and not the original's, and completes. The original and the output are each counted once.
func TestEncodePreSplitOriginalFramesMissing(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	log, work, err := runPreSplit(t, original, testCutSegments(t, ctx, original, oneFrameMissing))
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	output := filepath.Join(work, "output.mkv")
	if _, statErr := os.Stat(output); statErr != nil {
		t.Errorf("expected the output written: %v", statErr)
	}
	requireInLog(t, log, "WARNING: the segments hold 35 frames where the original file holds 36: 1 frame fewer.", searchStartLine, false)
	requireInLog(t, log, "will be 41.7 ms late against the pictures at the end of the output", searchStartLine, false)
	requireInLog(t, log, "WARNING: the output holds 35 frames where the original file holds 36: 1 frame fewer, the difference found in the segments before the search.", remuxedLine, true)
	if lines := countLines(log, original); len(lines) != 1 {
		t.Errorf("expected the original counted once, got %d count lines naming it:\n%s", len(lines), log)
	}
	if lines := countLines(log, output); len(lines) != 1 {
		t.Errorf("expected the output counted once, got %d count lines naming it:\n%s", len(lines), log)
	}
	if strings.Index(log, "DEBUG: Count frames with: ") > strings.Index(log, searchStartLine) {
		t.Errorf("expected the original counted before the search:\n%s", log)
	}
}

// TestEncodePreSplitOriginalFramesMatching runs encode for real on segments holding every frame of the
// original file: no warning of the comparison, the agreement said before the search and in the output.
func TestEncodePreSplitOriginalFramesMatching(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	log, _, err := runPreSplit(t, original, testCutSegments(t, ctx, original, everyFrame))
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	if warnings := frameCheckWarnings(log); len(warnings) > 0 {
		t.Errorf("expected no warning of the comparison, got %q", warnings)
	}
	requireInLog(t, log, "\tThe segments hold the 36 frames of the original file.", searchStartLine, false)
	requireInLog(t, log, "\tThe output holds the 36 frames of the original file.", remuxedLine, true)
}

// TestEncodePreSplitOriginalFramesOtherRate runs encode for real with an original file at 30 fps,
// 45 frames, and segments at 24 fps cut from a copy at 24 fps: every frame of the copy lasts what the
// original lasts, no warning; one frame missing is 41.7 ms short, warned before the search and in
// the output, the durations compared and the rates as declared.
func TestEncodePreSplitOriginalFramesOtherRate(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	copy24 := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	original := testOriginalFile(t, ctx, "testsrc2=size=320x192:rate=30:duration=1.5", "yuv420p")
	log, _, err := runPreSplit(t, original, testCutSegments(t, ctx, copy24, everyFrame))
	if err != nil {
		t.Fatalf("every frame: expected the run to complete, got %v\n%s", err, log)
	}
	if warnings := frameCheckWarnings(log); len(warnings) > 0 {
		t.Errorf("every frame: expected no warning of the comparison, got %q", warnings)
	}
	requireInLog(t, log, "\tThe segments last what the video of the original file lasts: 1.500 s (36 frames at 24/1 fps) against 1.500 s (45 frames at 30/1 fps).", searchStartLine, false)
	requireInLog(t, log, "\tThe output lasts what the video of the original file lasts: 1.500 s (36 frames at 24/1 fps) against 1.500 s (45 frames at 30/1 fps).", remuxedLine, true)
	log, _, err = runPreSplit(t, original, testCutSegments(t, ctx, copy24, oneFrameMissing))
	if err != nil {
		t.Fatalf("one frame missing: expected the run to complete, got %v\n%s", err, log)
	}
	requireInLog(t, log, "WARNING: the segments last 1.458 s (35 frames at 24/1 fps) where the video of the original file lasts 1.500 s (45 frames at 30/1 fps): 41.7 ms shorter.", searchStartLine, false)
	requireInLog(t, log, "will be 41.7 ms late against the pictures at the end of the output", searchStartLine, false)
	requireInLog(t, log, "WARNING: the output lasts 1.458 s (35 frames at 24/1 fps) where the video of the original file lasts 1.500 s (45 frames at 30/1 fps): 41.7 ms shorter, the difference found in the segments before the search.", remuxedLine, true)
}

// TestEncodePreSplitOriginalFramesCoverArt runs encode for real with an audio original carrying its
// cover art, a PNG attached to a Matroska file, which ffmpeg exposes as a video stream of one frame:
// it is not taken for the original's video, which would be one frame against 1.5 s of segments, and
// the run completes without a warning of the comparison, the output compared with the segments alone.
func TestEncodePreSplitOriginalFramesCoverArt(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	work := t.TempDir()
	cover := filepath.Join(work, "cover.png")
	original := filepath.Join(work, "original.mka")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=c=red:size=16x16", "-frames:v", "1", cover},
		{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1.5", "-c:a", "flac", "-attach", cover,
			"-metadata:s:t", "mimetype=image/png", "-metadata:s:t", "filename=cover.png", original},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: original})
	if err != nil {
		t.Fatal(err)
	}
	if video := stats.VideoTrack(); video == nil || video.Disposition.AttachedPic != 1 {
		t.Fatalf("expected the cover exposed as an attached picture, got %+v", video)
	}
	copy24 := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	log, _, err := runPreSplit(t, original, testCutSegments(t, ctx, copy24, everyFrame))
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	if warnings := frameCheckWarnings(log); len(warnings) > 0 {
		t.Errorf("expected no warning of the comparison, got %q", warnings)
	}
	requireInLog(t, log, "\tThe original file holds no video stream but an attached picture: its frames are not compared with the segments'.", searchStartLine, false)
	requireInLog(t, log, "\tThe output holds the 36 frames of the segments.", remuxedLine, true)
}

// TestEncodePreSplitOriginalFramesMasters runs encode for real on 4:4:4 segments, which get masters
// before the search, one frame missing: the warning comes before the masters are written, and the
// segments are counted in software, as their masters are decoded. No hardware decoder is given here,
// so that the run would give one to the count where it decodes in software is held by reading.
func TestEncodePreSplitOriginalFramesMasters(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv444p10le")
	dir := testCutSegments(t, ctx, original, oneFrameMissing)
	log, _, err := runPreSplit(t, original, dir)
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	requireInLog(t, log, "WARNING: the segments hold 35 frames where the original file holds 36: 1 frame fewer.", "Writing the 4:2:0 masters", false)
	requireInLog(t, log, "WARNING: the output holds 35 frames where the original file holds 36: 1 frame fewer, the difference found in the segments before the search.", remuxedLine, true)
	lines := countLines(log, dir)
	if len(lines) != 3 {
		t.Errorf("expected the 3 segments counted once each, got %d count lines naming them:\n%s", len(lines), log)
	}
	for _, line := range lines {
		if strings.Contains(line, "-hwaccel") {
			t.Errorf("expected the segments counted in software, got %s", line)
		}
	}
}

// TestEncodePreSplitOriginalUnreadable runs encode for real with an original file ffprobe can not
// read, 4096 zero bytes: the run is refused at once naming it, with --skip-original-frame-check too
// (the remux reads that file for the audio and subtitles of the output), nothing is written, the
// temporary directory of the run is gone and nothing says it was left for inspection. The original's
// probe failing was ignored, and the run paid the whole search to fail at the remux.
func TestEncodePreSplitOriginalUnreadable(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := filepath.Join(t.TempDir(), "original.mkv")
	if err := os.WriteFile(original, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	copy24 := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	dir := testCutSegments(t, ctx, copy24, everyFrame)
	for _, extra := range [][]string{nil, {"--" + skipOriginalFrameCheckFlagName}} {
		log, work, err := runPreSplit(t, original, dir, extra...)
		if err == nil {
			t.Fatalf("%v: expected the run refused, it completed\n%s", extra, log)
		}
		// the path as the program writes it, quoted where a shell would need it: every Windows path
		// (its backslashes), and a temporary directory holding a space or a ~
		if want := "the original file " + shellescape.Quote(original) + " can not be read: "; !strings.Contains(log, want) {
			t.Errorf("%v: expected %q in:\n%s", extra, want, log)
		}
		if dirs, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(dirs) != 0 {
			t.Errorf("%v: nothing was written, expected no temporary directory left, got %v (%v)", extra, dirs, globErr)
		}
		if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
			t.Errorf("%v: nothing was written, expected no %q in:\n%s", extra, left, log)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
			t.Errorf("%v: expected no output", extra)
		}
	}
}

// TestEncodePreSplitSegmentUncounted runs encode for real on a directory whose second segment probes
// but does not decode, its frames zeroed: the count of the segments fails naming it, before any master
// and before the search, nothing is written, the temporary directory of the run is gone and nothing
// says it was left for inspection.
func TestEncodePreSplitSegmentUncounted(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	dir := testCutSegments(t, ctx, original, everyFrame)
	damaged := filepath.Join(dir, "seg_02.mkv")
	data, err := os.ReadFile(damaged)
	if err != nil {
		t.Fatal(err)
	}
	cluster := bytes.Index(data, []byte{0x1F, 0x43, 0xB6, 0x75}) // the ID of a Matroska cluster
	if cluster < 0 || cluster+40 >= len(data)-300 {
		t.Fatalf("no cluster to damage in %s (%d bytes, cluster at %d)", damaged, len(data), cluster)
	}
	clear(data[cluster+40 : len(data)-300])
	if err = os.WriteFile(damaged, data, 0o644); err != nil {
		t.Fatal(err)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: damaged})
	if video := stats.VideoTrack(); err != nil || video == nil || video.CodecName != "ffv1" || video.RFrameRate != "24/1" {
		t.Fatalf("the damaged segment must still probe: %v, %+v", err, video)
	}
	if _, err = ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: damaged}); err == nil {
		t.Fatal("the damaged segment must fail to decode, it decoded")
	}
	log, work, err := runPreSplit(t, original, dir)
	if err == nil {
		t.Fatalf("expected the run to fail, it completed\n%s", log)
	}
	if want := "failed to count the frames of segment seg_02.mkv: "; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	for _, later := range []string{"Writing the 4:2:0", searchStartLine} {
		if strings.Contains(log, later) {
			t.Errorf("expected the run to stop before %q:\n%s", later, log)
		}
	}
	if dirs, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(dirs) != 0 {
		t.Errorf("nothing was written, expected no temporary directory left, got %v (%v)", dirs, globErr)
	}
	if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
		t.Errorf("nothing was written, expected no %q in:\n%s", left, log)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// TestEncodePreSplitOriginalVariableRate runs encode for real with an original file whose frame rate
// varies, 1 s at 24 fps then 1 s at 30 fps joined by stream copy into Matroska, which declares 24/1:
// its 54 frames last 2 s where segments holding them at 24 fps last 2.25 s, so an agreeing count would
// say nothing of the sync. The variable rate is warned about before the search, the frames are not
// compared with it, and the output is compared with the segments alone.
func TestEncodePreSplitOriginalVariableRate(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	parts := t.TempDir()
	p24 := testSegmentDeclaring(t, ctx, parts, "p24.mkv", "testsrc2=size=320x192:rate=24:duration=1", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	p30 := testSegmentDeclaring(t, ctx, parts, "p30.mkv", "testsrc2=size=320x192:rate=30:duration=1", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	list := filepath.Join(parts, "list.txt")
	if err := os.WriteFile(list, []byte("file '"+filepath.ToSlash(p24)+"'\nfile '"+filepath.ToSlash(p30)+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(t.TempDir(), "original.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "concat", "-safe", "0", "-i", list, "-c", "copy", original).CombinedOutput(); err != nil {
		t.Fatalf("failed to join the original: %s\n%s", err, output)
	}
	dir := t.TempDir()
	for _, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
		testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=320x192:rate=24:duration=0.75", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	}
	log, _, err := runPreSplit(t, original, dir)
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	requireInLog(t, log, "WARNING: the frame rate of the original file varies (its frames last from ", searchStartLine, false)
	for _, unwanted := range []string{"The segments hold", "WARNING: the segments ", "WARNING: the output "} {
		if strings.Contains(log, unwanted) {
			t.Errorf("expected no %q in:\n%s", unwanted, log)
		}
	}
	requireInLog(t, log, "\tThe output holds the 54 frames of the segments.", remuxedLine, true)
}

// TestEncodePreSplitSkipOriginalFrameCheck runs encode for real with --skip-original-frame-check on
// segments missing one frame of the original file: the run completes and nothing of the comparison is
// counted nor printed, neither the original nor the output being counted. Given a single file,
// encode refuses the flag, as it refuses --original-file.
func TestEncodePreSplitSkipOriginalFrameCheck(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	log, work, err := runPreSplit(t, original, testCutSegments(t, ctx, original, oneFrameMissing), "--"+skipOriginalFrameCheckFlagName)
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	for _, unwanted := range []string{"Counting the frames of the original file", "The original file holds", "The first video stream of the original file",
		"Counting the frames of the segments", "The segments hold", "The segments last", "Counting the frames of the output",
		"The output holds", "The output lasts", "Against the original file"} {
		if strings.Contains(log, unwanted) {
			t.Errorf("expected no %q in:\n%s", unwanted, log)
		}
	}
	if warnings := frameCheckWarnings(log); len(warnings) > 0 {
		t.Errorf("expected no warning of the comparison, got %q", warnings)
	}
	for _, path := range []string{original, filepath.Join(work, "output.mkv")} {
		if lines := countLines(log, path); len(lines) > 0 {
			t.Errorf("expected %s not counted, got %q", path, lines)
		}
	}
	single := t.TempDir()
	log, err = runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(single, "cache"), "--"+tmpDirFlagName, single,
		"--"+skipOriginalFrameCheckFlagName, original, filepath.Join(single, "output.mkv"))
	if err == nil {
		t.Fatalf("a single file: expected the flag refused, the run completed\n%s", log)
	}
	if want := "--skip-original-frame-check can not be used when input path is a single file"; !strings.Contains(log, want) {
		t.Errorf("a single file: expected %q in:\n%s", want, log)
	}
}
