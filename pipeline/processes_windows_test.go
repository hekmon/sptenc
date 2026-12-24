//go:build windows

// The halves of the process helpers on windows, which has neither pgrep nor ps: the children of
// the test listed from a Toolhelp32 snapshot, a process found gone by OpenProcess, through the
// standard library.

package pipeline

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/hekmon/sptenc/ffmpeg"
)

// Access rights and errors of the Windows API that package syscall does not name.
const (
	processQueryLimitedInformation               = 0x1000
	errorInvalidParameter          syscall.Errno = 87
)

// testProcess is a process the test found: its PID, and its creation time, which tells it from a
// later process given the same PID once it is gone (Windows hands out PIDs again).
type testProcess struct {
	id      uint32
	created uint64
}

func (p testProcess) String() string { return strconv.FormatUint(uint64(p.id), 10) }

// processID returns the PID of p.
func processID(p testProcess) (int, error) { return int(p.id), nil }

// processCreated returns the creation time of the process of h, in 100 ns units.
func processCreated(h syscall.Handle) (uint64, error) {
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	return uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime), nil
}

// openProcess opens the process id, gone when no process has that id: OpenProcess fails with
// ERROR_INVALID_PARAMETER once a process has ended and no handle holds it anymore. A process that
// ended while a handle still holds it (the handle of an os.Process not waited for: Wait closes it)
// is opened, the counterpart of a zombie. The caller closes the handle.
func openProcess(id uint32) (h syscall.Handle, gone bool, err error) {
	h, err = syscall.OpenProcess(processQueryLimitedInformation|syscall.SYNCHRONIZE, false, id)
	if errors.Is(err, errorInvalidParameter) {
		return 0, true, nil
	}
	return h, false, err
}

// processChildren returns the processes of a Toolhelp32 snapshot whose parent is the test process
// and which were created after it (a process whose parent ended before the test process was given
// its PID names that PID as its parent too), those whose executable is named named alone when it
// is not empty (case ignored). A snapshot lists a process while it runs: one that ended while a
// handle still holds it is not listed (measured on Windows 10.0.26300), which processLeft sees.
//
// A process listed is opened for its creation time alone, with PROCESS_QUERY_LIMITED_INFORMATION,
// and one the test is denied even that is left out: it is not the test's. A process gets the
// default DACL of its creator's token, which grants the creator's user every access to it, and the
// creator's integrity level: a child of the test is opened (measured on Windows 10.0.26300, the
// DACL of a child started with and without CREATE_NO_WINDOW reading D:(A;;0x1fffff;;;<the test's
// user>)…, at medium integrity as the test). Another process can deny it, and be listed
// all the same when it was created before the test: the csrss.exe and winlogon.exe of a session
// named as their parent a PID no process held, a process given that PID saw both listed as its
// children, and both refused it PROCESS_QUERY_LIMITED_INFORMATION (measured): a listing failing on
// a denial failed there.
// What it gives up: a child that changed its own DACL after its start, to deny the test, would be
// left out too, so a check that nothing is left would miss it. Whether ffmpeg, ffprobe or
// mkvpropedit ever change their own DACL was not checked.
func processChildren(named string) ([]testProcess, error) {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return nil, err
	}
	selfCreated, err := processCreated(self)
	if err != nil {
		return nil, fmt.Errorf("the creation time of the test process: %w", err)
	}
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("a snapshot of the processes: %w", err)
	}
	defer syscall.CloseHandle(snapshot)
	parent := uint32(os.Getpid())
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var children []testProcess
	for err = syscall.Process32First(snapshot, &entry); err == nil; err = syscall.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID != parent || (named != "" && !strings.EqualFold(syscall.UTF16ToString(entry.ExeFile[:]), named)) {
			continue
		}
		h, err := syscall.OpenProcess(processQueryLimitedInformation, false, entry.ProcessID)
		if errors.Is(err, errorInvalidParameter) {
			continue // ended and released since the snapshot
		}
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			continue // denied: not the test's (see above)
		}
		if err != nil {
			return nil, fmt.Errorf("opening the process %d: %w", entry.ProcessID, err)
		}
		created, err := processCreated(h)
		syscall.CloseHandle(h)
		if err != nil {
			return nil, fmt.Errorf("the creation time of the process %d: %w", entry.ProcessID, err)
		}
		if created >= selfCreated {
			children = append(children, testProcess{entry.ProcessID, created})
		}
	}
	if !errors.Is(err, syscall.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("reading the snapshot of the processes: %w", err)
	}
	return children, nil
}

// childrenOfTest returns the processes whose parent is the test process (processChildren), running:
// a child that ended and was not waited for is not listed, processLeft sees it from its PID.
func childrenOfTest(t *testing.T) []testProcess {
	t.Helper()
	children, err := processChildren("")
	if err != nil {
		t.Fatal(err)
	}
	return children
}

// processLeft reports whether p is still there and its state: running, or ended and not waited for,
// a handle of the test process still holding it (os/exec's, which Wait closes). It is gone when no
// process has its PID, when the process of that PID was created at another time, or when it ended
// and no handle of the test process refers to it: another program may hold one, which is no
// zombie of the test's (on the machine the helpers were measured on, a program other than the
// test held the handle of a child waited for up to about 1 s after Wait, which program was not
// established). Any other failure to open it, or to list the handles of the test process, fails the
// test. Every handle it opens is closed before it returns.
func processLeft(t *testing.T, p testProcess) (state string, left bool) {
	t.Helper()
	h, gone, err := openProcess(p.id)
	if gone {
		return "", false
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
		return "", false // another process, given the PID once p was gone
	}
	event, err := syscall.WaitForSingleObject(h, 0)
	if err != nil {
		t.Fatalf("the state of the process %s: %s", p, err)
	}
	if event == syscall.WAIT_TIMEOUT {
		return "running", true
	}
	var code uint32
	if err = syscall.GetExitCodeProcess(h, &code); err != nil {
		t.Fatalf("the exit code of the process %s: %s", p, err)
	}
	held, err := handlesOfTestOn(h, p.id)
	if err != nil {
		t.Fatalf("the handles of the test process on the process %s: %s", p, err)
	}
	if held == 0 {
		return "", false
	}
	return fmt.Sprintf("ended with status %d, not waited for", code), true
}

// The functions of ntdll.dll and kernel32.dll listing the handles of a process, which package
// syscall does not export, and their values.
var (
	ntQueryInformationProcess = syscall.NewLazyDLL("ntdll.dll").NewProc("NtQueryInformationProcess")
	getProcessID              = syscall.NewLazyDLL("kernel32.dll").NewProc("GetProcessId")
)

const (
	// processHandleInformation is the class of NtQueryInformationProcess listing the handles of a
	// process (PROCESS_HANDLE_SNAPSHOT_INFORMATION), from Windows 8: not among the classes its
	// documentation lists.
	processHandleInformation = 51
	statusInfoLengthMismatch = 0xC0000004
)

// processHandleEntry is a PROCESS_HANDLE_TABLE_ENTRY_INFO.
type processHandleEntry struct {
	handle           uintptr
	handleCount      uintptr
	pointerCount     uintptr
	grantedAccess    uint32
	objectTypeIndex  uint32
	handleAttributes uint32
	reserved         uint32
}

// handlesOfTestOn returns how many handles of the test process, own (a handle the caller opened
// on it, to tell the type of a process handle) aside, refer to the process id: the handles are
// listed by NtQueryInformationProcess, and GetProcessId gives the process of each handle of the
// type of own. Either failing is an error, never a count.
func handlesOfTestOn(own syscall.Handle, id uint32) (int, error) {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, err
	}
	buf := make([]byte, 1<<16)
	for {
		var length uint32
		status, _, _ := ntQueryInformationProcess.Call(uintptr(self), processHandleInformation,
			uintptr(unsafe.Pointer(unsafe.SliceData(buf))), uintptr(len(buf)), uintptr(unsafe.Pointer(&length)))
		if status == statusInfoLengthMismatch {
			buf = make([]byte, max(2*len(buf), int(length)))
			continue
		}
		if status != 0 {
			return 0, fmt.Errorf("NtQueryInformationProcess: status %#x", status)
		}
		break
	}
	// PROCESS_HANDLE_SNAPSHOT_INFORMATION: the number of handles, a reserved word, the entries
	header := unsafe.Sizeof(uintptr(0))
	n := *(*uintptr)(unsafe.Pointer(unsafe.SliceData(buf)))
	if size := 2*header + n*unsafe.Sizeof(processHandleEntry{}); size > uintptr(len(buf)) {
		return 0, fmt.Errorf("NtQueryInformationProcess: %d handles do not fit its %d bytes", n, len(buf))
	}
	entries := unsafe.Slice((*processHandleEntry)(unsafe.Pointer(&buf[2*header])), n)
	processType, found := uint32(0), false
	for _, entry := range entries {
		if entry.handle == uintptr(own) {
			processType, found = entry.objectTypeIndex, true
		}
	}
	if !found {
		return 0, fmt.Errorf("the handle %#x is not among the %d handles of the test process", own, n)
	}
	held := 0
	for _, entry := range entries {
		if entry.handle == uintptr(own) || entry.objectTypeIndex != processType {
			continue
		}
		pid, _, err := getProcessID.Call(entry.handle)
		if pid == 0 {
			return 0, fmt.Errorf("GetProcessId of the handle %#x: %w", entry.handle, err)
		}
		if uint32(pid) == id {
			held++
		}
	}
	return held, nil
}

// needsProcessTools skips nothing on windows: the children are listed, and their end checked,
// through the standard library.
func needsProcessTools(t *testing.T) {}

// ffmpegReading returns the ffmpeg the test started: on windows, whose processes carry no command
// line the standard library reads, the child of the test whose executable is named as
// ffmpeg.FFMPEGBinary's, path aside, with the .exe a bare name runs (ffmpeg, looked up in the PATH, runs
// ffmpeg.exe). The tests calling it start one ffmpeg at a time, the ffmpeg making their clip waited
// for before: more than one is an error, and so is none.
func ffmpegReading(path string) ([]testProcess, error) {
	name := filepath.Base(ffmpeg.FFMPEGBinary)
	if filepath.Ext(name) == "" {
		name += ".exe"
	}
	found, err := processChildren(name)
	switch {
	case err != nil:
		return nil, err
	case len(found) == 0:
		return nil, fmt.Errorf("no child of the test named %s", name)
	case len(found) > 1:
		return nil, fmt.Errorf("%d children of the test named %s, one expected: %v", len(found), name, found)
	}
	return found, nil
}

// processHelpersChildEnv makes TestProcessHelpersOnARealChild, in the test binary it starts, the
// child: it reads its standard input to its end, then exits with status 0.
const processHelpersChildEnv = "SPTENC_TEST_PROCESS_HELPERS_CHILD"

// TestProcessHelpersOnARealChild establishes the facts of the helpers above on a real child, the
// test binary started again and waiting on its standard input: no child before it; the listing
// holds it alone while it runs, and it is not gone; once it has exited, its handle still held by
// os/exec (not waited for), it is not gone either, a handle of the test process still on it, nor
// listed; once waited for, it is gone, the test process holding no handle on it, whatever another
// program holds.
func TestProcessHelpersOnARealChild(t *testing.T) {
	if os.Getenv(processHelpersChildEnv) != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	if children := childrenOfTest(t); len(children) != 0 {
		t.Fatalf("children of the test before it started one: %v", children)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestProcessHelpersOnARealChild$")
	cmd.Env = append(os.Environ(), processHelpersChildEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	children := childrenOfTest(t)
	if len(children) != 1 || children[0].id != uint32(cmd.Process.Pid) {
		t.Fatalf("the children of the test while its child %d runs: %v", cmd.Process.Pid, children)
	}
	child := children[0]
	if state, left := processLeft(t, child); !left || state != "running" {
		t.Errorf("the running child: left %t, state %q", left, state)
	}
	// its end, waited for on a handle of this test closed right after, os/exec's still held
	if err = stdin.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, child.id)
	if err != nil {
		t.Fatal(err)
	}
	event, err := syscall.WaitForSingleObject(h, 30000)
	syscall.CloseHandle(h)
	if err != nil || event != syscall.WAIT_OBJECT_0 {
		t.Fatalf("the child did not end within 30 s of its input closed: event %d, %v", event, err)
	}
	if state, left := processLeft(t, child); !left || state != "ended with status 0, not waited for" {
		t.Errorf("the child ended and not waited for: left %t, state %q", left, state)
	}
	if h, err = syscall.OpenProcess(processQueryLimitedInformation, false, child.id); err != nil {
		t.Fatal(err)
	}
	held, err := handlesOfTestOn(h, child.id)
	syscall.CloseHandle(h)
	if err != nil || held != 1 {
		t.Errorf("the handles of the test process on its child ended and not waited for: %d, %v (os/exec's alone expected)", held, err)
	}
	if children := childrenOfTest(t); len(children) != 0 {
		t.Logf("the child ended and not waited for is listed: %v", children)
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}
	if state, left := processLeft(t, child); left {
		t.Errorf("the child waited for is still there (state %s)", state)
	}
	if children := childrenOfTest(t); len(children) != 0 {
		t.Errorf("children of the test once its child was waited for: %v", children)
	}
}
