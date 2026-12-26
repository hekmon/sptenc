package ffmpeg

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// waitReader waits for cmd, whose output was read with the outcome read, after ending it with stop
// (the cancellation of its context) when that is an error: nobody reads its output anymore. It
// returns the error to report, one at most: readErr, the read error, when cmd was killed for it or
// had ended with status 0, waitErr, what cmd.Wait returned, when cmd failed by itself.
//
// # WHY THE STATUS OF THE PROCESS, NOT THE ERROR OF WAIT
//
// A cmd that wrote its whole output and ended with status 0 before the reader stopped on it is still
// there to be killed until Wait reaps it: the kill succeeds, and os/exec then makes Wait return the
// context's error in place of nil. Taken for a failure of ffmpeg, that error hid the read error: a
// refusal read "error during ffmpeg execution: context canceled", in 14 runs of 400 of concat, 32 at
// once. An ffmpeg that failed by itself keeps its status, whenever it is killed. The cancellation of
// the caller's own context is the caller's to tell, before these errors.
func waitReader(cmd *exec.Cmd, stop func(), read error) (readErr, waitErr error) {
	if read != nil {
		stop()
	}
	waitErr = cmd.Wait()
	if state := cmd.ProcessState; read != nil && state != nil && (state.Success() || endedByKill(state)) {
		return read, nil
	}
	return nil, waitErr
}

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
