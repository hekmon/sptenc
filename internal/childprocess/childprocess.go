// Package childprocess builds every *exec.Cmd sptenc starts, and sets up once per process what
// makes those processes end when the process starting them ends without notice: killed with
// SIGKILL on Linux, terminated by TerminateProcess on Windows (what Stop-Process -Force and Task
// Manager's End task do), none of its code running after.
//
// # WHY THIS EXISTS
//
// A process a Go program starts outlives it by default. An ffmpeg sptenc started went on encoding
// once sptenc was killed: measured on Linux, an ffmpeg writing its progress to a pipe nobody reads
// any more keeps running (ffmpeg ignores SIGPIPE, and its progress is written whether the write
// succeeds or not), and on Windows a sptenc started by a test binary that had timed out went on
// with its ffmpeg and wrote its output after. A cancel already kills sptenc's children (the
// context of every start), but a kill without notice runs none of sptenc's code.
//
// # HOW
//
//   - Linux: every start asks the kernel for SIGKILL on the death of the thread that started it
//     (SysProcAttr.Pdeathsig, set by Command and CommandContext). The kernel's own mechanism: no
//     watcher, nothing of sptenc's has to run. The signal follows the thread, not the process: Go's
//     runtime ends a thread while the process lives only when a goroutine locked to it
//     (runtime.LockOSThread) exits, which no non-test code of the module does (TestNoDirectStart).
//   - Windows: SetUpProcess places the process in a job object that kills every process of the job
//     when its last handle closes (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE). The process holds that
//     handle alone and gives it to no child, so the job closes when it ends, however it ends; the
//     processes it creates afterwards are in the job by inheritance, os/exec asking for no
//     breakaway. Nothing to set per start for that; every start is given CREATE_NO_WINDOW, for
//     another reason: a console program started by a process without a console (a GUI program
//     importing these packages) otherwise opens a console window for as long as it runs (see
//     configure in childprocess_windows.go).
//   - Elsewhere (darwin included): nothing. The children of a process killed without notice
//     outlive it there.
//
// # WHY ONE PACKAGE FOR EVERY START
//
// That every start of the module goes through it can be checked by reading the sources
// (TestNoDirectStart), where a call made on each *exec.Cmd before its start is control flow no
// reading follows.
//
// # REJECTED
//
//   - A watcher, goroutine or process: it dies with sptenc.
//   - A process group killed on exit: it needs sptenc's code to run, which SIGKILL prevents.
//   - PR_SET_CHILD_SUBREAPER: it reparents the orphans and kills none.
//
// # LIMITS
//
//   - Linux: Pdeathsig is cleared on fork and when executing a set-user-ID, set-group-ID or
//     file-capability binary (man 2 prctl): an ffmpeg in the PATH that is such a binary, or a
//     launcher forking the real program, leaves the real program running (not run). A child's own
//     children are not covered on Linux.
//   - Linux: a dependency locking a thread on a path that starts a child would have that child
//     killed while sptenc runs: TestNoDirectStart reads the module, not its dependencies.
//   - Windows: when the job can not be set up (a job of the caller forbidding it), SetUpProcess
//     returns the error, and the children of that run outlive it.
package childprocess

import (
	"context"
	"os/exec"
)

// Command returns exec.Command(name, arg...), configured to end with the process starting it
// where the platform does it per start, and on Windows to open no console window (see the package
// comment).
func Command(name string, arg ...string) *exec.Cmd {
	cmd := exec.Command(name, arg...)
	configure(cmd)
	return cmd
}

// CommandContext returns exec.CommandContext(ctx, name, arg...), configured as Command configures
// its command. The context's cancellation kills the process as exec.CommandContext's does.
func CommandContext(ctx context.Context, name string, arg ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, arg...)
	configure(cmd)
	return cmd
}

// SetUpProcess makes the processes this process starts afterwards end when it ends, where the
// platform needs that done once per process: on Windows it places the process in a job object
// killing every process of the job when it ends. Elsewhere it does nothing and returns nil. It is
// called first thing in main, before any process is started; a failure leaves the run without
// that guarantee and is the caller's to print.
func SetUpProcess() error {
	return setUpProcess()
}
