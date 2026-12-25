package ffmpeg

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// rawPipeSize is the buffer size asked for the pipe raw frames come through: the fastest of the
// sizes measured (see WHY A LARGER PIPE in FeedRawFrames).
const rawPipeSize = 256 << 10

// rawFramesPipe sets up the standard output of cmd as the pipe its raw frames come through, and
// returns its reading end and what to call once cmd started, or failed to: the pipe is made with
// CreatePipe asking for rawPipeSize (see WHY A LARGER PIPE in FeedRawFrames), where exec.Cmd's
// StdoutPipe (os.Pipe) asks for the system's default; its writing end is given to cmd as a file,
// which os/exec hands to the child as its standard output, and started closes the copy this
// process holds, so that the reading end ends when ffmpeg does. Neither end is inheritable: os/exec
// duplicates the writing end for the child alone. The pipe made is a debug line (rawPipeLine); a
// failure of CreatePipe is one too, and the frames then go through exec.Cmd's own pipe. The reading end is the caller's to close once cmd was
// waited for (os/exec does not close a file it was given).
func rawFramesPipe(cmd *exec.Cmd, debug func(string)) (r io.ReadCloser, started func(), err error) {
	var read, write syscall.Handle
	if pipeErr := syscall.CreatePipe(&read, &write, nil, rawPipeSize); pipeErr != nil {
		if debug != nil {
			debug(fmt.Sprintf("Failed to make a pipe of %d bytes for the raw frames: %s", rawPipeSize, pipeErr))
		}
		if r, err = cmd.StdoutPipe(); err != nil {
			return
		}
		return r, func() {}, nil
	}
	reader, writer := os.NewFile(uintptr(read), "|0"), os.NewFile(uintptr(write), "|1")
	cmd.Stdout = writer
	if debug != nil {
		debug(fmt.Sprintf(rawPipeLine, rawPipeSize))
	}
	return reader, func() { writer.Close() }, nil
}
