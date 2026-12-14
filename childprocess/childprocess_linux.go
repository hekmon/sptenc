package childprocess

import (
	"os/exec"
	"syscall"
)

// configure asks the kernel to send SIGKILL to the process of cmd when the thread starting it
// dies, which it does with its process (see the package comment for the threads).
func configure(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// setUpProcess has nothing to do on Linux: every start carries its own configuration.
func setUpProcess() error { return nil }
