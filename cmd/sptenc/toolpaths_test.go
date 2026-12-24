package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// TestToolsLookedUpInThePath: ffmpeg and ffprobe are bare names, looked up in the PATH, on every
// platform; the help shows where mkvpropedit is looked for: its name elsewhere, the PATH then the
// installer's directory on Windows, never the one place found on the machine printing the help.
func TestToolsLookedUpInThePath(t *testing.T) {
	if ffmpeg.FFMPEGBinary != "ffmpeg" || ffmpeg.FFProbeBinary != "ffprobe" {
		t.Errorf("ffmpeg %q and ffprobe %q, want ffmpeg and ffprobe", ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary)
	}
	var help bytes.Buffer
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = &help, &help
	if err := cmd.Run(t.Context(), []string{"sptenc", "--help"}); err != nil {
		t.Fatal(err)
	}
	want := `(default: "mkvpropedit")`
	if runtime.GOOS == "windows" {
		want = `(default: mkvpropedit in the PATH, else C:\Program Files\MKVToolNix\mkvpropedit.exe)`
		if mkvtoolnix.MKVPropEdit != "mkvpropedit" && mkvtoolnix.MKVPropEdit != mkvtoolnix.InstallerMKVPropEdit {
			t.Errorf("mkvpropedit %q, want mkvpropedit or %q", mkvtoolnix.MKVPropEdit, mkvtoolnix.InstallerMKVPropEdit)
		}
	} else if mkvtoolnix.MKVPropEdit != "mkvpropedit" || mkvtoolnix.InstallerMKVPropEdit != "" {
		t.Errorf("mkvpropedit %q, its installer's %q, want mkvpropedit and none", mkvtoolnix.MKVPropEdit, mkvtoolnix.InstallerMKVPropEdit)
	}
	for line := range strings.SplitSeq(help.String(), "\n") {
		if strings.Contains(line, "--"+mkvpropeditPathFlagName) {
			if !strings.Contains(line, want) {
				t.Errorf("help line %q, want it holding %q", line, want)
			}
			return
		}
	}
	t.Errorf("no --%s in the help:\n%s", mkvpropeditPathFlagName, help.String())
}

// TestCurrentDirectoryHint: the version check of a tool os/exec finds in the current directory
// alone, and refuses to run (exec.ErrDot), says what to do, run for real through checkFFMPEG (the
// file found is not started: os/exec refuses it first); any other error, and none, are left as
// they are.
func TestCurrentDirectoryHint(t *testing.T) {
	dir := t.TempDir()
	name, path := "ffmpeg", "./ffmpeg"
	if runtime.GOOS == "windows" {
		name, path = "ffmpeg.exe", `.\ffmpeg.exe`
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	// os/exec looks in the current directory before the PATH on Windows, and through a relative
	// entry of the PATH elsewhere
	t.Setenv("PATH", ".")
	if runtime.GOOS == "windows" {
		t.Setenv("PATH", t.TempDir())
	}
	saved := ffmpeg.FFMPEGBinary
	ffmpeg.FFMPEGBinary = "ffmpeg"
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = saved })
	err := checkFFMPEG(t.Context())
	if !errors.Is(err, exec.ErrDot) {
		t.Fatalf("checkFFMPEG: %v, want an error wrapping exec.ErrDot", err)
	}
	hint := "ffmpeg is looked up in the PATH and never run from the current directory: to run this one, give its path (--ffmpeg-path " + path +
		"); to run the PATH's, run sptenc from another directory"
	if !strings.HasSuffix(err.Error(), "\n"+hint) {
		t.Errorf("checkFFMPEG: %q, want it ending with %q", err, hint)
	}
	other := errors.New("exec: \"ffprobe\": executable file not found in $PATH")
	if got := withCurrentDirectoryHint(other, "ffprobe", ffprobePathFlagName); got != other {
		t.Errorf("withCurrentDirectoryHint changed %q into %q", other, got)
	}
	if got := withCurrentDirectoryHint(nil, "ffprobe", ffprobePathFlagName); got != nil {
		t.Errorf("withCurrentDirectoryHint(nil) = %v", got)
	}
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
