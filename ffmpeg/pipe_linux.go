package ffmpeg

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// rawPipeSize is the size asked for the pipe raw frames come through: Linux's default maximum for
// an unprivileged process (/proc/sys/fs/pipe-max-size).
const rawPipeSize = 1 << 20

// rawFramesPipe sets up the standard output of cmd as the pipe its raw frames come through, and
// returns its reading end and what to call once cmd started, or failed to (nothing on Linux): the
// pipe of exec.Cmd's StdoutPipe, grown to rawPipeSize with fcntl's F_SETPIPE_SZ (see WHY A LARGER
// PIPE in FeedRawFrames), which a debug line says (rawPipeLine). A refusal (a lower pipe-max-size)
// is a debug line too: the frames go through the pipe as it is.
//
// The descriptor is reached through SyscallConn's Control, not Fd, which would make the file
// blocking and take it out of Go's poller.
func rawFramesPipe(cmd *exec.Cmd, debug func(string)) (r io.ReadCloser, started func(), err error) {
	if r, err = cmd.StdoutPipe(); err != nil {
		return
	}
	started = func() {}
	say := func(err error) {
		if debug != nil {
			debug(fmt.Sprintf("Failed to grow the pipe of the raw frames to %d bytes: %s", rawPipeSize, err))
		}
	}
	file, ok := r.(*os.File)
	if !ok {
		say(fmt.Errorf("%T is no file", r))
		return
	}
	conn, connErr := file.SyscallConn()
	if connErr != nil {
		say(connErr)
		return
	}
	var fcntlErr syscall.Errno
	if connErr = conn.Control(func(fd uintptr) {
		_, _, fcntlErr = syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETPIPE_SZ, rawPipeSize)
	}); connErr != nil {
		say(connErr)
		return
	}
	if fcntlErr != 0 {
		say(fcntlErr)
		return
	}
	if debug != nil {
		debug(fmt.Sprintf(rawPipeLine, rawPipeSize))
	}
	return
}
