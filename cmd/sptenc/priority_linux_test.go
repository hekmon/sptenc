//go:build linux

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/processpriority"
)

// threadNiceValues returns the nice value of every thread of the process pid, read from
// /proc/<pid>/task/<tid>/stat: its 19th field, the fields counted after the last ")" that ends the
// command name (which may itself hold spaces and parentheses).
func threadNiceValues(t *testing.T, pid int) map[int]int {
	t.Helper()
	dir := fmt.Sprintf("/proc/%d/task", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	values := make(map[int]int, len(entries))
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil {
			t.Fatalf("unexpected entry %q in %s", entry.Name(), dir)
		}
		stat, err := os.ReadFile(fmt.Sprintf("%s/%d/stat", dir, tid))
		if err != nil {
			t.Fatal(err)
		}
		rest := string(stat[strings.LastIndexByte(string(stat), ')')+1:])
		fields := strings.Fields(rest) // fields[0] is field 3 of the file
		if len(fields) < 17 {
			t.Fatalf("thread %d: stat holds %d fields after its command name: %q", tid, len(fields), stat)
		}
		if values[tid], err = strconv.Atoi(fields[16]); err != nil {
			t.Fatalf("thread %d: nice value %q: %s", tid, fields[16], err)
		}
	}
	return values
}

// TestPriorityLowersEveryThread: the call sptenc makes on each child (processpriority.Set at the
// idle level, on its PID) leaves every thread of the child at the idle level on Linux, where the
// nice value belongs to each thread, the threads it had started before the call included. The child
// is the test binary holding 4 threads of its own beside its runtime's, all started and no more to
// start once it has written its ready line (sptencHoldThreadsEnv), blocked on its standard input,
// which the test closes to end it once every reading is done: several of its threads are shown
// at nice 0 before the call, then all of them at 19. A call lowering the first thread alone, as
// the library's v1.0.0 did, leaves the others at 0.
//
// The test is skipped when its own process is not at nice 0. It holds the child still, so it says
// nothing of a thread created while the call runs, and no test reads the threads of ffmpeg and
// mkvpropedit, which are lowered by the same call.
func TestPriorityLowersEveryThread(t *testing.T) {
	if own := threadNiceValues(t, os.Getpid())[os.Getpid()]; own != 0 {
		t.Skipf("the test runs at nice %d: threads started at nice 0 can not be had", own)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), sptencHoldThreadsEnv+"=4")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	t.Cleanup(func() {
		if !ended {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != threadsReadyLine {
		t.Fatalf("the child did not report its threads started: %q, %v", line, err)
	}
	pid := cmd.Process.Pid

	before := threadNiceValues(t, pid)
	atZero := 0
	for _, nice := range before {
		if nice == 0 {
			atZero++
		}
	}
	if atZero < 5 {
		t.Fatalf("before the call, %d threads at nice 0, at least 5 expected: %v", atZero, before)
	}

	if err = processpriority.Set(pid, processpriority.Idle); err != nil {
		t.Fatal(err)
	}

	after := threadNiceValues(t, pid)
	// A thread the runtime of the child started during the call (as its threads park) may have been
	// created at the very moment its creator was set: the library documents that it can keep the
	// previous level. What is held is the level of the threads listed before the call.
	for tid := range before {
		nice, found := after[tid]
		switch {
		case !found:
			t.Errorf("thread %d of the child, listed before the call, ended during it", tid)
		case nice != 19:
			t.Errorf("thread %d of the child, listed before the call, at nice %d after it, 19 expected (all threads: %v)", tid, nice, after)
		}
	}
	for tid, nice := range after {
		if _, listedBefore := before[tid]; !listedBefore && nice != 19 {
			t.Logf("thread %d of the child was born during the call and is at nice %d: the library documents that case", tid, nice)
		}
	}

	// The child ends when its standard input does, and not before: it must still have been there
	// for every reading above.
	if err = stdin.Close(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, reader)
	ended = true
	if err = cmd.Wait(); err != nil {
		t.Errorf("the child did not stay until its standard input was closed: %v\n%s", err, stderr.String())
	}
}
