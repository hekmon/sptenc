package ffmpeg

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// TestRawFramesPipeSize holds the pipe of the raw frames at rawPipeSize on Linux, where a pipe is
// 64 KiB by default (see WHY A LARGER PIPE in FeedRawFrames), unless pipe-max-size is lower.
func TestRawFramesPipeSize(t *testing.T) {
	cmd := exec.Command("ffmpeg")
	var refused, said string
	r, started, err := rawFramesPipe(cmd, func(s string) {
		if strings.HasPrefix(s, "Failed") {
			refused = s
		} else {
			said = s
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	started()
	if refused != "" {
		t.Skipf("the pipe could not be grown here: %s", refused)
	}
	file, ok := r.(*os.File)
	if !ok {
		t.Fatalf("want a file, got %T", r)
	}
	conn, err := file.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var size uintptr
	var errno syscall.Errno
	if err = conn.Control(func(fd uintptr) {
		size, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, 1032 /* F_GETPIPE_SZ */, 0)
	}); err != nil || errno != 0 {
		t.Fatal(err, errno)
	}
	if size != rawPipeSize {
		t.Errorf("want a pipe of %d bytes, got %d", rawPipeSize, size)
	}
	if want := fmt.Sprintf(rawPipeLine, rawPipeSize); said != want {
		t.Errorf("want the debug line %q, got %q", want, said)
	}
}
