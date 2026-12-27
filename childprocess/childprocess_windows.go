package childprocess

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// configure starts the process of cmd without a console window (CREATE_NO_WINDOW), keeping any
// creation flag cmd already has. Its end with the process starting it needs nothing per start: the
// job of setUpProcess covers every process created after it, by inheritance.
//
// WHY: every program the module starts is a console program (ffmpeg, ffprobe, mkvpropedit,
// mkvmerge, mkvextract, dovi_tool, hdr10plus_tool, and sptenc itself as the TransNetV2 process).
// Started by a process that has no console, a GUI program importing these packages (built with
// -H=windowsgui), each one got a console of its own, shown as a window for as long as it ran: a
// Windows Terminal window for every ffmpeg.CountFrames (closing it killed ffmpeg, as the program
// that reported the windows saw it; not measured here). CREATE_NO_WINDOW gives it a console without
// a window. Nothing a child does needs one: its standard output and error are pipes or buffers, and
// its standard input the NUL device, which os/exec opens when Stdin is nil, or a pipe (the
// TransNetV2 process, the extraction of hdr10plus_tool, an ffmpeg counting what another one
// writes). A handle of the starting process's console given as a child's output is no longer one:
// what the child writes there shows nowhere (measured with ffmpeg -version), so a caller wanting a
// child's output on its console gives it a writer that is not an *os.File, which os/exec copies
// through a pipe (cmd/concurrency-check's run).
//
// WHAT IT CHANGES FROM A CONSOLE: the children no longer share the console of the process starting
// them, so a Ctrl+C or a Ctrl+Break typed there, or that console closed, reaches that process
// alone, not its children. sptenc ends them itself: the signal cancels its context
// (signal.NotifyContext in main), which kills every child started with it, the TransNetV2 process
// included (its runner kills it on the cancel), and the job of setUpProcess kills whatever is left
// when sptenc ends. A process that sets up no job (setUpProcess failing, or another program
// importing these packages) relies on its contexts alone.
func configure(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// job is the handle of the job setUpProcess placed the process in. It is never closed: the system
// closes it when the process ends, and that close, the last one, kills every process of the job.
var job windows.Handle

// setUpProcess creates a job object killing its processes when its last handle closes, and places
// the process in it. A process already in a job (a terminal's, a service manager's) gets this one
// nested in it, which Windows allows from Windows 8 for a job with no UI limits. The handle is
// not inheritable (no security attributes): no child holds the job open.
func setUpProcess() error {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("creating a job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err = windows.SetInformationJobObject(handle, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(handle)
		return fmt.Errorf("setting the job object to kill its processes when it closes: %w", err)
	}
	if err = windows.AssignProcessToJobObject(handle, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(handle)
		return fmt.Errorf("placing the process in its job object: %w", err)
	}
	job = handle
	return nil
}
