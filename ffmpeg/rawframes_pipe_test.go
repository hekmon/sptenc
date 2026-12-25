//go:build linux || windows

package ffmpeg

import (
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestFeedRawFramesPipe requires FeedRawFrames to read its frames through the pipe of
// rawFramesPipe, of rawPipeSize bytes on Linux and Windows, as its debug line says: the frames of a
// 4K picture are paced by it (see WHY A LARGER PIPE in FeedRawFrames). Built on Linux and Windows
// alone, elsewhere no size being asked for; skipped on Linux where the pipe could not be grown, and
// without ffmpeg.
func TestFeedRawFramesPipe(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	format, err := RawFormatOf("yuv420p")
	if err != nil {
		t.Fatal(err)
	}
	clip, _ := rawTestClip(t, t.TempDir(), "pipe", format, 32, 18, 2)
	var said []string
	if _, err = FeedRawFrames(t.Context(), FeedRawFramesConfig{Path: clip, Format: format, Width: 32, Height: 18, Output: io.Discard,
		Debug: func(s string) { said = append(said, s) }}); err != nil {
		t.Fatal(err)
	}
	for _, line := range said {
		if strings.HasPrefix(line, "Failed to grow the pipe") {
			t.Skipf("the pipe could not be grown here: %s", line)
		}
	}
	if want := fmt.Sprintf(rawPipeLine, rawPipeSize); !slices.Contains(said, want) {
		t.Errorf("want the debug line %q, got %q", want, said)
	}
}
