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

// TestGenerateMKVStatsProgress runs the statistics for real on a Matroska file named take 50%.mkv:
// the progress mkvpropedit writes is reported, from 0 to 100, and no runtime error is.
func TestGenerateMKVStatsProgress(t *testing.T) {
	for _, bin := range []string{MKVPropEdit, ffmpeg.FFMPEGBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "take 50%.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-t", "0.5", "-c:v", "ffv1", file).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	var percents []int
	var runtimeErrors []error
	if err := GenerateMKVStats(ctx, GenerateMKVStatsConfig{Path: file,
		ProgressReport: func(percent int) { percents = append(percents, percent) },
		RuntimeError:   func(err error) { runtimeErrors = append(runtimeErrors, err) }}); err != nil {
		t.Fatalf("GenerateMKVStats: %s", err)
	}
	if len(percents) < 2 || percents[0] != 0 || percents[len(percents)-1] != 100 {
		t.Errorf("expected progress from 0 to 100, got %v", percents)
	}
	if len(runtimeErrors) != 0 {
		t.Errorf("expected no runtime error, got %v", runtimeErrors)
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

// TestGenerateMKVStatsSaysWhy runs the statistics for real on a file that is not Matroska, named
// garbage.mkv then take 50%.mkv: the error holds mkvpropedit's own line, whole, which it writes on
// its standard output among its progress, and no progress is reported. The progress reader kept
// the percentages alone, and the error was "error during mkvpropedit execution: exit status 2" and
// nothing else; then, for the second name, the line was cut at its '%', its start reported as
// progress at 50.
func TestGenerateMKVStatsSaysWhy(t *testing.T) {
	if _, err := exec.LookPath(MKVPropEdit); err != nil {
		t.Skipf("%s not found: %s", MKVPropEdit, err)
	}
	for _, name := range []string{"garbage.mkv", "take 50%.mkv"} {
		file := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(file, []byte("not a Matroska file"), 0o644); err != nil {
			t.Fatal(err)
		}
		var percents []int
		err := GenerateMKVStats(context.Background(), GenerateMKVStatsConfig{Path: file,
			ProgressReport: func(percent int) { percents = append(percents, percent) }})
		if err == nil {
			t.Fatalf("%s: expected the statistics of a file that is not Matroska to fail", name)
		}
		// mkvpropedit speaks the language of the session: its line is told by the file it names and by
		// the words around it (Error: The file '…' is not a Matroska file or it could not be found)
		_, line, _ := strings.Cut(err.Error(), "\n")
		if before, after, named := strings.Cut(line, file); !named || !strings.Contains(before, ":") || !strings.Contains(after, "Matroska") {
			t.Errorf("%s: expected mkvpropedit's error line, whole, in the error, got %q", name, err)
		}
		if len(percents) != 0 {
			t.Errorf("%s: reported progress %v from an error line", name, percents)
		}
	}
}

// TestMKVPropStatsProgress reads outputs of mkvpropedit as it writes them (its progress separated
// by carriage returns, as v82.0 writes it) with lines that are not progress: the percentages are
// reported, every other line kept, in order, and a last line without its line break kept too. A
// '%' in a line that is not progress, a file name holding "50%" in an error line, is text of that
// line: nothing reported, the line kept whole, and so is a '%' after a second colon. A translated
// label is read as progress, as in the whole output of v100.0 on a French Windows.
func TestMKVPropStatsProgress(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		percents     []int
		said         string
	}{
		{"progress and lines",
			"The file is being analyzed.\nProgress: 0%\rProgress: 50%\rProgress: 100%\nThe changes are written to the file.\n" +
				"Warning: something to say.\nDone.",
			[]int{0, 50, 100},
			"\nThe file is being analyzed.\n\nThe changes are written to the file.\nWarning: something to say.\nDone."},
		{"a '%' in an error line",
			"Error: The file 'take 50%.mkv' is not a Matroska file or it could not be found.\n",
			nil,
			"\nError: The file 'take 50%.mkv' is not a Matroska file or it could not be found."},
		{"a '%' in a line of text, then progress",
			"Analyzing 'a: 12%.mkv'.\nProgress: 7%\rProgress: 100%\nDone.\n",
			[]int{7, 100},
			"\nAnalyzing 'a: 12%.mkv'.\n\nDone."},
		{"a '%' after two colons",
			"Warning: disk: 95%\nDone.\n",
			nil,
			"\nWarning: disk: 95%\nDone."},
		{"a translated label",
			"Progression : 24%\rProgression : 100%\n",
			[]int{24, 100},
			""},
		{"v100.0 on a French Windows",
			"Le fichier est en cours d'analyse.\r\nLe fichier est lu afin de créer des statistiques de piste.\r\n" +
				"Progression : 0%\rProgression : 98%\rProgression : 100%\r\n" +
				"Les modifications ont été écrites dans le fichier.\r\nEffectué.\r\n",
			[]int{0, 98, 100},
			"\nLe fichier est en cours d'analyse.\r\nLe fichier est lu afin de créer des statistiques de piste.\r\n\r\n" +
				"Les modifications ont été écrites dans le fichier.\r\nEffectué."},
	} {
		var percents []int
		said := &outputTail{max: outputTailSize}
		mkvPropStatsProgress(io.NopCloser(strings.NewReader(tc.output)), said, func(percent int) { percents = append(percents, percent) }, nil)
		if !slices.Equal(percents, tc.percents) {
			t.Errorf("%s: reported %v, want %v", tc.name, percents, tc.percents)
		}
		if got := said.lines(); got != tc.said {
			t.Errorf("%s: kept %q, want %q", tc.name, got, tc.said)
		}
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
