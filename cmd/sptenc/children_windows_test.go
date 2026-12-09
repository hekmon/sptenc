// The process helpers of the tests of the children of a sptenc killed without notice, on windows:
// the processes from a Toolhelp32 snapshot, a process told from a later one given its PID by its
// creation time (processes_windows_test.go).

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ownProcess is a process found in a snapshot, with its creation time and its executable's name.
type ownProcess = namedProcess

func (p namedProcess) String() string {
	if p.name == "" {
		return p.testProcess.String()
	}
	return fmt.Sprintf("%d (%s)", p.id, p.name)
}

// is reports whether p runs the executable of that path, by its name, case ignored, .exe added
// when the path has none (ffmpeg.FFMPEGBinary is ffmpeg, its process ffmpeg.exe).
func (p namedProcess) is(executable string) bool {
	base := filepath.Base(executable)
	return strings.EqualFold(p.name, base) || strings.EqualFold(p.name, base+".exe")
}

// ownProcessOf returns the process pid, which must be there.
func ownProcessOf(t *testing.T, pid int) ownProcess {
	t.Helper()
	h, gone, err := openProcess(uint32(pid))
	if gone || err != nil {
		t.Fatalf("the process %d: gone %t, %v", pid, gone, err)
	}
	defer syscall.CloseHandle(h)
	created, err := processCreated(h)
	if err != nil {
		t.Fatalf("the creation time of the process %d: %s", pid, err)
	}
	return ownProcess{testProcess: testProcess{uint32(pid), created}}
}

// childrenOf returns the running processes whose parent is parent and which were created after it.
func childrenOf(t *testing.T, parent ownProcess) []ownProcess {
	t.Helper()
	children, err := childrenOfProcess(parent.testProcess, "")
	if err != nil {
		t.Fatal(err)
	}
	return children
}

// processGone reports whether p is gone: OpenProcess on its PID fails with
// ERROR_INVALID_PARAMETER (no process of that PID, nor any handle holding one that ended), or the
// process it opens was created at another time than p. Any other failure to open it fails the
// test. Otherwise its state is returned: running, or ended while a handle still holds it.
func processGone(t *testing.T, p ownProcess) (gone bool, state string) {
	t.Helper()
	h, gone, err := openProcess(p.id)
	if gone {
		return true, ""
	}
	if err != nil {
		t.Fatalf("opening the process %s: %s", p, err)
	}
	defer syscall.CloseHandle(h)
	created, err := processCreated(h)
	if err != nil {
		t.Fatalf("the creation time of the process %s: %s", p, err)
	}
	if created != p.created {
		return true, ""
	}
	event, err := syscall.WaitForSingleObject(h, 0)
	if err != nil {
		t.Fatalf("the state of the process %s: %s", p, err)
	}
	if event == syscall.WAIT_TIMEOUT {
		return false, "running"
	}
	var code uint32
	if err = syscall.GetExitCodeProcess(h, &code); err != nil {
		t.Fatalf("the exit code of the process %s: %s", p, err)
	}
	return false, fmt.Sprintf("ended with status %d, a handle still holding it", code)
}

// killIfSame terminates p while its PID is still p's (killIfStill).
func killIfSame(t *testing.T, p ownProcess) {
	t.Helper()
	if _, err := killIfStill(p.testProcess); err != nil {
		t.Logf("killing the process %s left: %s", p, err)
	}
}
