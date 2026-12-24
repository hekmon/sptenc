package mkvtoolnix

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestGenerateMKVStatsPathStartingWithAt writes the statistics tags for real into a Matroska file
// given by a relative path starting with '@', the test's working directory holding it: they are
// written. mkvpropedit reads any argument starting with '@' as the name of an option file, and
// given the path as it is it failed ("The file 'file.mkv' could not be opened for reading", exit
// status 2).
func TestGenerateMKVStatsPathStartingWithAt(t *testing.T) {
	for _, bin := range []string{MKVPropEdit, ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	t.Chdir(t.TempDir())
	const file = "@file.mkv"
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-t", "0.5", "-c:v", "ffv1", file).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	if err := GenerateMKVStats(ctx, GenerateMKVStatsConfig{Path: file}); err != nil {
		t.Fatalf("GenerateMKVStats: %s", err)
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-show_entries", "stream_tags=NUMBER_OF_FRAMES",
		"-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatalf("ffprobe: %s", err)
	}
	if got := strings.TrimSpace(string(output)); got != "12" {
		t.Errorf("expected the statistics tags to count 12 frames, got %q", got)
	}
}

// TestStatsPathArgument holds the argument GenerateMKVStats gives mkvpropedit for a path: a
// relative path starting with '@' prefixed with the current directory, any other path as it is.
func TestStatsPathArgument(t *testing.T) {
	sep := "." + string(filepath.Separator)
	for _, tc := range []struct{ path, want string }{
		{"file.mkv", "file.mkv"},
		{"@file.mkv", sep + "@file.mkv"},
		{"@dir/file.mkv", sep + "@dir/file.mkv"},
		{"dir/@file.mkv", "dir/@file.mkv"},
		{"/tmp/@file.mkv", "/tmp/@file.mkv"},
	} {
		if got := pathArgument(tc.path); got != tc.want {
			t.Errorf("pathArgument(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
