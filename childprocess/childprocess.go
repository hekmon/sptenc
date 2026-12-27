// Package childprocess builds the *exec.Cmd of every process sptenc starts, and sets up once per
// program what makes those processes end when the program starting them ends without notice:
// killed with SIGKILL on Linux, terminated by TerminateProcess on Windows (what Stop-Process -Force
// and Task Manager's End task do), none of its code running after.
//
// It is public so that a program importing sptenc's packages (ffmpeg, mkvtoolnix) gets what sptenc
// gets: those packages start every process through Command and CommandContext, which is all a
// program needs on Linux, and on Windows the program calls SetUpProcess first in its main, as
// sptenc does, instead of copying that code: the job object below is set up once per program, which
// no package it imports can do for it. What this package exports and what it does on each platform
// is therefore relied on outside this module too.
//
// # USE
//
//	func main() {
//		if err := childprocess.SetUpProcess(); err != nil {
//			fmt.Fprintf(os.Stderr, "the processes started will not end with this one: %v\n", err)
//		}
//		// ... everything else, the first process started included
//	}
//
// A program starting processes of its own starts them with Command or CommandContext, never with
// os/exec directly, and leaves the SysProcAttr of the command it gets as it is: replacing it drops
// the configuration below. Inside this module every main calls SetUpProcess so (but in sptenc's
// TransNetV2 process, which starts none and is in the job already), and so does the TestMain of
// cmd/sptenc, whose tests start sptenc.
//
// # WHAT EACH PLATFORM GETS
//
//   - Linux: Command and CommandContext ask the kernel to send SIGKILL to the process started when
//     the thread that started it dies (SysProcAttr.Pdeathsig), which it does when the program ends,
//     however it ends: the kernel's own mechanism, nothing of the program has to run. SetUpProcess
//     does nothing. A process started otherwise than through Command or CommandContext outlives
//     the program.
//   - Windows: SetUpProcess places the whole program in a job object that kills every process of
//     the job when its last handle closes (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE). The program holds
//     that handle alone and gives it to no child, so the job closes when the program ends, however
//     it ends. Every process the program creates after the call is in the job by inheritance,
//     os/exec asking for no breakaway: through this package or not, ffmpeg or any other program,
//     and their own children. All of them end with the program, a process it meant to outlive it
//     included; a process created before the call is not in the job. Command and CommandContext
//     start the process without a console window (CREATE_NO_WINDOW), see configure in
//     childprocess_windows.go: a console program started by a program without a console, a GUI
//     program, otherwise opens a window for as long as it runs. The children then share no console
//     with the program: a Ctrl+C typed in the program's console reaches the program alone, and
//     what a child writes to a handle of that console shows nowhere (give it a writer that is not
//     an *os.File, which os/exec copies through a pipe). Each child gets a console without a
//     window, a conhost.exe of its own, about 7 ms more per start (ffmpeg -version, medians of 40
//     runs each way).
//   - Elsewhere (darwin included): nothing, on both counts. The children of a program killed
//     without notice outlive it there.
//
// A cancelled context still kills the process of CommandContext on every platform, as
// exec.CommandContext's does: what this package adds is the end of a program none of whose code
// runs any more.
//
// # THE THREADS (LINUX)
//
// The signal follows the thread that started the process, not the program. Go's runtime ends a
// thread while the program lives when a goroutine locked to it (runtime.LockOSThread) exits, and a
// process started from that goroutine is then killed while the program runs (3 runs of 3 of a
// program written to see it). The job of Windows does not depend on threads. A program must not
// lock a goroutine to its thread on a path that starts a process; no non-test code of this module
// locks one (TestNoDirectStart).
//
// # WHY
//
// A process a Go program starts outlives it by default. An ffmpeg sptenc started went on encoding
// once sptenc was killed: measured on Linux, an ffmpeg writing its progress to a pipe nobody reads
// any more keeps running (ffmpeg ignores SIGPIPE, and its progress is written whether the write
// succeeds or not), and on Windows a sptenc started by a test binary that had timed out went on
// with its ffmpeg and wrote its output after. A cancel kills a program's children through its
// contexts, but a kill without notice runs none of its code.
//
// That every start of this module goes through the package can be checked by reading the sources
// (TestNoDirectStart), where a call made on each *exec.Cmd before its start is control flow no
// reading follows.
//
// # REJECTED
//
//   - A watcher, goroutine or process: it dies with the program.
//   - A process group killed on exit: it needs the program's code to run, which SIGKILL prevents.
//   - PR_SET_CHILD_SUBREAPER: it reparents the orphans and kills none.
//
// # LIMITS
//
//   - Linux: Pdeathsig is cleared on fork and when executing a set-user-ID, set-group-ID or
//     file-capability binary (man 2 prctl): a program in the PATH that is such a binary, or a
//     launcher forking the real program, leaves the real program running (not run). A child's own
//     children are not covered on Linux: ffprobe, mkvpropedit and sptenc's TransNetV2 process start
//     none; what ffmpeg, mkvmerge, mkvextract, dovi_tool and hdr10plus_tool do was not read.
//   - Linux: a dependency locking a thread on a path that starts a child has that child killed
//     while the program runs: TestNoDirectStart reads this module, not its dependencies. In the
//     packages this module's Linux build depends on, Go's runtime alone locks a thread, on
//     goroutines that start no process.
//   - Linux: where the process inheriting the orphans does not reap them, a killed child stays a
//     zombie.
//   - Windows: when the job can not be set up (a job of the caller forbidding it; never seen),
//     SetUpProcess returns the error, and the children of that run outlive it. A process given a
//     handle on the job would keep it open past the program's end; this package gives none away. A
//     process created with a breakaway flag escapes the job; no start of this module asks for one.
//   - Windows: run with the program already in a job of its caller, its own nested in it, and with
//     a Ctrl+C sent by another program. A key pressed in a terminal and a console closed were not
//     run: on the latter Windows ends the program, and its job with it (read, not run).
package childprocess

import (
	"context"
	"os/exec"
)

// Command returns exec.Command(name, arg...), configured to end with the program starting it
// where the platform does it per start (Linux: SIGKILL when the starting thread dies), and on
// Windows to open no console window; nothing is set elsewhere (see the package comment). The
// command's SysProcAttr holds that configuration: leave it as it is.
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

// SetUpProcess makes the processes the program starts afterwards end when it ends, where the
// platform needs that done once per program: on Windows it places the whole program in a job object
// killing every process of the job when the program ends, every process the program starts
// afterwards included, whether through this package or not. Elsewhere it does nothing and returns
// nil. Call it once, first thing in main, before any process is started: a process started before
// it is not in the job. A failure leaves the run without that guarantee, the program going on
// otherwise; printing it is the caller's choice.
func SetUpProcess() error {
	return setUpProcess()
}
