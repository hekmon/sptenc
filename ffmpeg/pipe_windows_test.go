package ffmpeg

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

// TestRawFramesPipeSize holds the pipe of the raw frames at rawPipeSize on Windows, where os.Pipe
// takes the system's default (see WHY A LARGER PIPE in FeedRawFrames): its writing end is cmd's
// standard output, and started closes the copy this process holds.
func TestRawFramesPipeSize(t *testing.T) {
	cmd := exec.Command("ffmpeg")
	var said []string
	r, started, err := rawFramesPipe(cmd, func(s string) { said = append(said, s) })
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	writer, ok := cmd.Stdout.(*os.File)
	if !ok {
		t.Fatalf("want the writing end given to the command as a file, got %T", cmd.Stdout)
	}
	var flags, outSize, inSize, instances uint32
	if err = windows.GetNamedPipeInfo(windows.Handle(writer.Fd()), &flags, &outSize, &inSize, &instances); err != nil {
		t.Fatal(err)
	}
	if outSize < rawPipeSize && inSize < rawPipeSize {
		t.Errorf("want a pipe of %d bytes, got buffers of %d and %d", rawPipeSize, outSize, inSize)
	}
	started()
	if _, err = writer.Write([]byte{0}); err == nil {
		t.Error("want the writing end closed once started")
	}
	if want := fmt.Sprintf(rawPipeLine, rawPipeSize); !slices.Equal(said, []string{want}) {
		t.Errorf("want the debug line %q alone, got %q", want, said)
	}
}
