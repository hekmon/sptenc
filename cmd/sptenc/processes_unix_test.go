//go:build !windows

// The halves of the process helpers on Unix, through pgrep and ps.

package main

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// testProcess is a process the test found, by its PID as pgrep prints it.
type testProcess = string

// childrenOfTest returns the PIDs of the processes whose parent is the test process, those ended
// and not waited for (zombies) included: pgrep lists them by their parent.
func childrenOfTest(t *testing.T) []string {
	t.Helper()
	output, err := exec.Command("pgrep", "-P", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil // none
		}
		t.Fatalf("pgrep: %s", err)
	}
	return strings.Fields(string(output))
}

// childrenLeft returns the children of the test still there: pgrep lists the zombies too.
func childrenLeft(t *testing.T) []string {
	t.Helper()
	return childrenOfTest(t)
}

// needsProcessTools skips the test without pgrep and ps.
func needsProcessTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"pgrep", "ps"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
}

// killChildrenOnFailure kills, once the test ended failed, the processes left as children of the
// test: a child of a run that did not return would otherwise outlive the test binary.
func killChildrenOnFailure(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, pid := range childrenOfTest(t) {
			if n, err := strconv.Atoi(pid); err == nil {
				if process, err := os.FindProcess(n); err == nil {
					_ = process.Kill()
				}
			}
		}
	})
}

// processID returns the PID of p.
func processID(p testProcess) (int, error) { return strconv.Atoi(p) }

// processLeft reports whether p is still there, running or a zombie, and its state: ps knows its
// PID.
func processLeft(t *testing.T, p testProcess) (state string, left bool) {
	t.Helper()
	output, err := exec.Command("ps", "-o", "stat=", "-p", p).Output()
	return strings.TrimSpace(string(output)), err == nil
}

// ffmpegReading returns the PIDs of the processes whose command line holds path, ffmpeg reading
// it, through pgrep.
func ffmpegReading(path string) ([]testProcess, error) {
	output, err := exec.Command("pgrep", "-f", path).Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(output)), nil
}
