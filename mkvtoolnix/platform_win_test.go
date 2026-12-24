//go:build windows

package mkvtoolnix

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLookMKVPropEdit: mkvpropedit when the PATH holds it; otherwise the installer's when that file
// exists, mkvpropedit when it does not; an mkvpropedit.exe in the current directory never taken,
// alone or beside another one in the PATH, which os/exec refuses to run then (exec.ErrDot).
func TestLookMKVPropEdit(t *testing.T) {
	_, err := os.Stat(InstallerMKVPropEdit)
	withoutPath := "mkvpropedit"
	if err == nil {
		withoutPath = InstallerMKVPropEdit
	}
	inPath, empty, current, elsewhere := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{inPath, current} {
		if err := os.WriteFile(filepath.Join(dir, "mkvpropedit.exe"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		dir, path, want string
	}{
		{elsewhere, inPath, "mkvpropedit"},
		{elsewhere, empty, withoutPath},
		{current, empty, withoutPath},
		{current, inPath, withoutPath},
	} {
		chdir(t, c.dir)
		t.Setenv("PATH", c.path)
		if got := lookMKVPropEdit(); got != c.want {
			t.Errorf("in %q with the PATH %q: %q, want %q", c.dir, c.path, got, c.want)
		}
	}
	t.Logf("%s exists: %t", InstallerMKVPropEdit, withoutPath == InstallerMKVPropEdit)
}

// chdir makes dir the working directory of the test, and the one it was again by its path at the
// end. t.Chdir goes back through a handle on the directory, which on Windows failed for a test
// binary started in a \\wsl.localhost share (chdir .: the path is not found), panicking and
// leaving the process in a temporary directory the test could then not remove.
func chdir(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			panic("going back to " + previous + ": " + err.Error())
		}
	})
}
