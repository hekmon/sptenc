package childprocess

import (
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// consoleWindowMarker is the variable of the environment that makes the test binary, started again
// by TestChildHasNoConsoleWindow, act instead of running the tests: as "start", a process without a
// console starting the binary again through Command, as "report", that child printing the window
// of its console.
const consoleWindowMarker = "SPTENC_TEST_CONSOLE_WINDOW"

// getConsoleWindow is kernel32's GetConsoleWindow, which golang.org/x/sys/windows does not wrap.
var getConsoleWindow = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow")

// consoleWindow returns the window of the console of the process, 0 when it has none.
func consoleWindow() uintptr {
	window, _, _ := getConsoleWindow.Call()
	return window
}

func TestMain(m *testing.M) {
	switch os.Getenv(consoleWindowMarker) {
	case "start":
		cmd := Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), consoleWindowMarker+"=report")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "report":
		fmt.Printf("%#x\n", consoleWindow())
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestCommandsOpenNoWindow: both constructors give the command CREATE_NO_WINDOW, and set nothing
// else of SysProcAttr.
func TestCommandsOpenNoWindow(t *testing.T) {
	want := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	for name, got := range map[string]*syscall.SysProcAttr{
		"Command":        Command("ffmpeg", "-version").SysProcAttr,
		"CommandContext": CommandContext(t.Context(), "ffmpeg", "-version").SysProcAttr,
	} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: SysProcAttr %+v, expected CreationFlags CREATE_NO_WINDOW alone", name, got)
		}
	}
}

// TestConfigureKeepsWhatIsSet: configure adds CREATE_NO_WINDOW to the creation flags a command has
// already, and leaves the rest of its SysProcAttr as it is.
func TestConfigureKeepsWhatIsSet(t *testing.T) {
	cmd := exec.Command("ffmpeg", "-version")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
	configure(cmd)
	want := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW, HideWindow: true}
	if !reflect.DeepEqual(cmd.SysProcAttr, want) {
		t.Errorf("SysProcAttr %+v, expected %+v", cmd.SysProcAttr, want)
	}
}

// TestChildHasNoConsoleWindow starts the test binary again as a process without a console
// (DETACHED_PROCESS), as a GUI program is, which starts it once more through Command, and reads the
// window of that last process's console: none. Without CREATE_NO_WINDOW a console program started by
// a process without a console gets a console of its own, with a window: the window the child then
// reports. Started from the test process itself, which may have a console without a window, the
// child would share it and report none with the flag or without: hence the start without a console.
func TestChildHasNoConsoleWindow(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	cmd.Env = append(os.Environ(), consoleWindowMarker+"=start")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("running the process without a console: %v", err)
	}
	if got := strings.TrimSpace(string(output)); got != "0x0" {
		t.Errorf("the console window of the child of a process without a console is %s, expected none (0x0)", got)
	}
}
