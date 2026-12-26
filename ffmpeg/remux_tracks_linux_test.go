package ffmpeg

import (
	"os"
	"syscall"
)

func init() {
	peakMemory = func(process *os.ProcessState) int64 { return process.SysUsage().(*syscall.Rusage).Maxrss }
}
