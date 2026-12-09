package childprocess

import (
	"fmt"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// configure has nothing to set on Windows: the job of setUpProcess covers every process created
// after it, by inheritance.
func configure(cmd *exec.Cmd) {}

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
