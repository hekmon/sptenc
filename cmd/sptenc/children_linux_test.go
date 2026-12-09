// The process helpers of the tests of the children of a sptenc killed without notice, on linux:
// the processes read from /proc, a process told from a later one given its PID by its start time.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// ownProcess is a process found in /proc: its PID, its start time (field 22 of /proc/<pid>/stat,
// in clock ticks since boot), which tells it from a later process given the same PID, and its
// name (the comm field, the executable's name cut to 15 bytes).
type ownProcess struct {
	pid   int
	start string
	name  string
}

func (p ownProcess) String() string { return fmt.Sprintf("%d (%s)", p.pid, p.name) }

// is reports whether p runs the executable of that path, by its name (cut as the comm field is).
func (p ownProcess) is(executable string) bool {
	base := filepath.Base(executable)
	return p.name == base || (len(p.name) == 15 && strings.HasPrefix(base, p.name))
}

// procStat is what the tests read of /proc/<pid>/stat.
type procStat struct {
	name, state, start string
	parent             int
}

// readProcStat reads /proc/<pid>/stat, found false when there is no such process.
func readProcStat(pid int) (stat procStat, found bool, err error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return stat, false, nil
	}
	if err != nil {
		return stat, false, err
	}
	// the name is between parentheses and may hold any byte: the fields follow the last one
	open, close := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if open < 0 || close < open {
		return stat, false, fmt.Errorf("unreadable /proc/%d/stat: %q", pid, data)
	}
	fields := strings.Fields(string(data[close+1:]))
	if len(fields) < 20 { // fields[0] is field 3, the state; fields[19] field 22, the start time
		return stat, false, fmt.Errorf("unreadable /proc/%d/stat: %q", pid, data)
	}
	stat.name, stat.state, stat.start = string(data[open+1:close]), fields[0], fields[19]
	if stat.parent, err = strconv.Atoi(fields[1]); err != nil {
		return stat, false, fmt.Errorf("unreadable /proc/%d/stat: %q", pid, data)
	}
	return stat, true, nil
}

// ownProcessOf returns the process pid, which must be there.
func ownProcessOf(t *testing.T, pid int) ownProcess {
	t.Helper()
	stat, found, err := readProcStat(pid)
	if err != nil || !found {
		t.Fatalf("the process %d: found %t, %v", pid, found, err)
	}
	return ownProcess{pid, stat.start, stat.name}
}

// childrenOf returns the processes whose parent is parent, those ended and not waited for
// included.
func childrenOf(t *testing.T, parent ownProcess) []ownProcess {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var children []ownProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, found, err := readProcStat(pid)
		if err != nil {
			t.Fatal(err)
		}
		if found && stat.parent == parent.pid {
			children = append(children, ownProcess{pid, stat.start, stat.name})
		}
	}
	return children
}

// processGone reports whether p is gone: /proc/<pid> absent, or present with another start time
// (another process given the PID), or present with the same start time in state Z (killed, and
// waiting for whoever inherited it to reap it). Otherwise its state is returned.
func processGone(t *testing.T, p ownProcess) (gone bool, state string) {
	t.Helper()
	stat, found, err := readProcStat(p.pid)
	if err != nil {
		t.Fatal(err)
	}
	if !found || stat.start != p.start || stat.state == "Z" {
		return true, ""
	}
	return false, "state " + stat.state
}

// killIfSame kills p with SIGKILL while its PID is still p's, and gone it is left alone.
func killIfSame(t *testing.T, p ownProcess) {
	t.Helper()
	if gone, _ := processGone(t, p); !gone {
		if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Logf("killing the process %s left: %s", p, err)
		}
	}
}
