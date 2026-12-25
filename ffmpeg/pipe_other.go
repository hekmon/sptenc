//go:build !linux && !windows

package ffmpeg

import (
	"io"
	"os/exec"
)

// rawFramesPipe sets up the standard output of cmd as the pipe its raw frames come through, and
// returns its reading end and what to call once cmd started (nothing here): exec.Cmd's StdoutPipe
// as it is, no size being asked for outside Linux and Windows (F_SETPIPE_SZ is Linux's; the pipe
// throughput of darwin and the other platforms was not measured). See WHY A LARGER PIPE in
// FeedRawFrames.
func rawFramesPipe(cmd *exec.Cmd, debug func(string)) (r io.ReadCloser, started func(), err error) {
	if r, err = cmd.StdoutPipe(); err != nil {
		return
	}
	return r, func() {}, nil
}
