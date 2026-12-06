package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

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
