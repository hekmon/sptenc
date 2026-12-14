package childprocess

import (
	"reflect"
	"syscall"
	"testing"
)

// TestCommandsAskForTheKill: both constructors ask the kernel for SIGKILL on the death of the
// thread starting the command, and set nothing else of SysProcAttr.
func TestCommandsAskForTheKill(t *testing.T) {
	want := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	for name, got := range map[string]*syscall.SysProcAttr{
		"Command":        Command("ffmpeg", "-version").SysProcAttr,
		"CommandContext": CommandContext(t.Context(), "ffmpeg", "-version").SysProcAttr,
	} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: SysProcAttr %+v, expected Pdeathsig SIGKILL alone", name, got)
		}
	}
}
