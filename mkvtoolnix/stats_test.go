package mkvtoolnix

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// TestGenerateMKVStatsSaysWhy runs the statistics for real on a file that is not Matroska: the
// error holds mkvpropedit's own line, which it writes on its standard output among its progress.
// The progress reader kept the percentages alone, and the error was "error during mkvpropedit
// execution: exit status 2" and nothing else.
func TestGenerateMKVStatsSaysWhy(t *testing.T) {
	if _, err := exec.LookPath(MKVPropEdit); err != nil {
		t.Skipf("%s not found: %s", MKVPropEdit, err)
	}
	file := filepath.Join(t.TempDir(), "garbage.mkv")
	if err := os.WriteFile(file, []byte("not a Matroska file"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := GenerateMKVStats(context.Background(), GenerateMKVStatsConfig{Path: file})
	if err == nil {
		t.Fatal("expected the statistics of a file that is not Matroska to fail")
	}
	if want := "is not a Matroska file or it could not be found"; !strings.Contains(err.Error(), "Error:") || !strings.Contains(err.Error(), want) {
		t.Errorf("expected mkvpropedit's error line (%q) in the error, got %q", want, err)
	}
}

// TestMKVPropStatsProgress reads an output of mkvpropedit as it writes it (its progress separated
// by carriage returns) with a line that is not one: the percentages are reported, every other
// line kept, in order, and a last line without its line break kept too.
func TestMKVPropStatsProgress(t *testing.T) {
	output := "The file is being analyzed.\nProgress: 0%\rProgress: 50%\rProgress: 100%\nThe changes are written to the file.\n" +
		"Warning: something to say.\nDone."
	var percents []int
	said := &outputTail{max: outputTailSize}
	mkvPropStatsProgress(io.NopCloser(strings.NewReader(output)), said, func(percent int) { percents = append(percents, percent) }, nil)
	if want := []int{0, 50, 100}; !slices.Equal(percents, want) {
		t.Errorf("reported %v, want %v", percents, want)
	}
	if got, want := said.lines(), "\nThe file is being analyzed.\n\nThe changes are written to the file.\nWarning: something to say.\nDone."; got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
}

// TestOutputTail holds the bound of what is kept: the last outputTailSize bytes, and nothing said
// of blanks.
func TestOutputTail(t *testing.T) {
	tail := &outputTail{max: outputTailSize}
	if got := tail.lines(); got != "" {
		t.Errorf("nothing written: got %q", got)
	}
	_, _ = tail.Write([]byte(" \n\t\n"))
	if got := tail.lines(); got != "" {
		t.Errorf("blanks written: got %q", got)
	}
	_, _ = tail.Write([]byte(strings.Repeat("a", outputTailSize) + "end"))
	if got := tail.lines(); len(got) != 1+outputTailSize || !strings.HasSuffix(got, "aend") {
		t.Errorf("expected the last %d bytes, got %d ending with %q", outputTailSize, len(got)-1, got[max(0, len(got)-8):])
	}
}
