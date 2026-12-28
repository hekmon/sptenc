package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// longLineFailure makes FFMPEGBinary a stand-in writing output on its standard output, then before,
// an error line of 1 MiB and after on its standard error, and exiting with status 3. It returns the
// long line. See TestStderrReadToItsEnd for the length.
func longLineFailure(t *testing.T, output []byte, before, after string) (long string) {
	t.Helper()
	long = "[error] " + strings.Repeat("x", 1<<20)
	dir := t.TempDir()
	written, rest := filepath.Join(dir, "output"), filepath.Join(dir, "rest")
	if err := os.WriteFile(written, output, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rest, []byte(long+"\n"+after), 0o644); err != nil {
		t.Fatal(err)
	}
	useFakeFFmpeg(t, fakeFFmpegOutputFail, written)
	t.Setenv(fakeFFmpegStderrEnv, before)
	t.Setenv(fakeFFmpegStderrFileEnv, rest)
	return
}

// wantLongLineFailure checks the error of a call given the stand-in of longLineFailure, and the
// error lines it gave.
func wantLongLineFailure(t *testing.T, err error, lines, want []string) {
	t.Helper()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Errorf("want the failure of ffmpeg, exit status 3, got %v", err)
	}
	if !slices.Equal(lines, want) {
		lengths := make([]int, len(lines))
		for i, line := range lines {
			lengths[i] = len(line)
		}
		t.Errorf("want %d lines, the long one whole, got %d of %v bytes", len(want), len(lines), lengths)
	}
}

// TestCountFramesLongLine: a count whose ffmpeg prints a line of 1 MiB returns its exit status,
// gives that line whole and reads what follows it: the frame before the line and the one after it
// are both counted. The last line has no line break.
func TestCountFramesLongLine(t *testing.T) {
	const frame = "[Parsed_metadata_2 @ 0x1] [info] frame:%d pts:%d pts_time:0\n"
	long := longLineFailure(t, []byte("frame=2\nprogress=end\n"), fmt.Sprintf(frame, 0, 0),
		fmt.Sprintf(frame, 1, 42000)+"[error] last")
	var lines []string
	frames, err := CountFrames(context.Background(), CountFramesConfig{Path: "clip.mkv", Timestamps: true,
		RuntimeError: func(err error) { lines = append(lines, err.Error()) }})
	wantLongLineFailure(t, err, lines, []string{long, "[error] last"})
	if frames.Nb != 2 || !slices.Equal(frames.PTS, []time.Duration{0, 42 * time.Millisecond}) {
		t.Errorf("want 2 frames, at 0 and 42 ms, got %d at %v", frames.Nb, frames.PTS)
	}
}

// TestFeedFramesLongLine: the same for the frames given to the scene detection, whose frames are all
// written.
func TestFeedFramesLongLine(t *testing.T) {
	// three frames of 2x2 pictures in rgb24
	pictures := bytes.Repeat([]byte{1, 2, 3}, 3*2*2)
	long := longLineFailure(t, pictures, "[error] first\r\n", "[error] last")
	var (
		lines []string
		fed   bytes.Buffer
	)
	frames, err := FeedFrames(context.Background(), FeedFramesConfig{Path: "clip.mkv", Width: 2, Height: 2, Output: &fed,
		RuntimeError: func(err error) { lines = append(lines, err.Error()) }})
	wantLongLineFailure(t, err, lines, []string{"[error] first", long, "[error] last"})
	if frames != 3 || !bytes.Equal(fed.Bytes(), pictures) {
		t.Errorf("want the 3 frames of ffmpeg, got %d frames and %d bytes", frames, fed.Len())
	}
}
