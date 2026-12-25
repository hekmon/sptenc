package ffmpeg

import (
	"os"
	"runtime"
	"syscall"
)

// endedByKill reports whether state is the end the kill of a CommandContext gives a process: on
// Unix the signal SIGKILL, on Windows exit status 1, the status TerminateProcess is given there
// (os/exec_windows.go), which is cmd/sptenc's endedByKill too.
//
// # WHY
//
// A reader of an ffmpeg's output that stops reading on an error of its own kills that ffmpeg, which
// may be blocked writing to the pipe nobody reads anymore: its end is then the kill, "signal:
// killed", which says nothing of why the reading stopped. The read error is the one to report then.
// But a read error can also follow an ffmpeg that failed by itself (its output cut short, then
// ended): the kill then lands on a process that has ended, which keeps its own status, and that
// failure, its standard error with it, is the one to report.
//
// # LIMITS
//
// On Windows an ffmpeg failing by itself with status 1 once the reader asked for the kill is taken
// as killed, and its read error reported; on Unix, a process killed with SIGKILL by another than
// sptenc (the system's memory killer) once the kill was asked for too.
func endedByKill(state *os.ProcessState) bool {
	if state == nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return state.ExitCode() == 1
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
