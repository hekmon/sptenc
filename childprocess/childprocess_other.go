//go:build !linux && !windows

package childprocess

import "os/exec"

// configure sets nothing: only Linux and Windows end the children of a process killed without
// notice (see the package comment).
func configure(cmd *exec.Cmd) {}

// setUpProcess has nothing to do here.
func setUpProcess() error { return nil }
