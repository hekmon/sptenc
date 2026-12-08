package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// TestEncodePreSplitPictureSize runs encode for real on a pre-split directory whose second segment
// has another picture size than the first: the run fails at once with the error naming the
// segment and both sizes, and nothing was encoded (the temporary directory holds no encoded
// segment). A directory of one size is the control: it gets past that check, and the run does not
// stop on it.
func TestEncodePreSplitPictureSize(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	original := testSegmentSized(t, ctx, t.TempDir(), "original.mkv", 320, 192)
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
