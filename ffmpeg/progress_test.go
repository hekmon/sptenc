package ffmpeg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestStderrReadToItsEnd: a call whose ffmpeg fails by itself returns its exit status, without a
// RuntimeError as with one, and a RuntimeError is given every line whole. The stand-in prints a text
// then a line of 1 MiB, more than a bufio.Scanner takes (64 KiB) and than a pipe holds: a reader
// stopping before the end leaves it writing to a closed pipe, which kills it by SIGPIPE ("signal:
// broken pipe"). The first line ends as ffmpeg's lines do on Windows.
func TestStderrReadToItsEnd(t *testing.T) {
	long := strings.Repeat("x", 1<<20)
	rest := filepath.Join(t.TempDir(), "rest")
	if err := os.WriteFile(rest, []byte(long+"\nlast"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		callback bool
	}{
		{"without RuntimeError", false},
		{"with RuntimeError", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			useFakeFFmpeg(t, fakeFFmpegFail, rest)
			t.Setenv(fakeFFmpegStderrEnv, "boom\r\n")
			config := ConcatConfig{ConcatListPath: ConcatListPath(filepath.Join(dir, "list.ffconcat")),
				OutputPath: filepath.Join(dir, "output.mkv"), VideoOnly: true}
			var lines []string
			if tc.callback {
				config.RuntimeError = func(err error) {
					// the stand-in writes nothing on its standard output: the progress reader's error
					if !strings.HasPrefix(err.Error(), "error reading ffmpeg progress") {
						lines = append(lines, err.Error())
					}
				}
			}
			err := Concat(context.Background(), config)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 234 {
				t.Errorf("want the failure of ffmpeg, exit status 234, got %v", err)
			}
			if tc.callback && !slices.Equal(lines, []string{"boom", long, "last"}) {
				lengths := make([]int, len(lines))
				for i, line := range lines {
					lengths[i] = len(line)
				}
				t.Errorf("want the three lines of ffmpeg, of 4, %d and 4 bytes, got %d of %v bytes", len(long), len(lines), lengths)
			}
		})
	}
}
