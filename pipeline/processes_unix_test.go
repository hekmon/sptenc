//go:build !windows

// The halves of the process helpers on Unix, through pgrep and ps.

package pipeline

import (
	"os/exec"
	"strings"
	"testing"
)

// testProcess is a process the test found, by its PID as pgrep prints it.
type testProcess = string

// needsProcessTools skips the test without pgrep and ps.
func needsProcessTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"pgrep", "ps"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
}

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
