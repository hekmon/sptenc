//go:build windows

package mkvtoolnix

import (
	"os"
	"os/exec"
)

var (
	// MKVPropEdit is the path to the mkvpropedit executable: mkvpropedit looked up in the PATH, or
	// InstallerMKVPropEdit when the PATH holds none and that file exists, chosen once, when the
	// package is initialised. A path given in its place is run as it is, with no fallback.
	MKVPropEdit = lookMKVPropEdit()
)

// InstallerMKVPropEdit is where the installer of MKVToolNix puts mkvpropedit on Windows, a directory
// it does not add to the PATH: on a machine holding MKVToolNix 100.0 there, neither the user's nor
// the machine's PATH named it, so a PATH lookup alone would miss the usual install.
const InstallerMKVPropEdit = `C:\Program Files\MKVToolNix\mkvpropedit.exe`

// lookMKVPropEdit returns mkvpropedit when the PATH holds it, otherwise InstallerMKVPropEdit when
// that file exists, otherwise mkvpropedit again, so that running it fails on the PATH lookup and
// says so. An mkvpropedit.exe in the current directory alone is not taken: os/exec refuses it
// (exec.ErrDot), and the installer's comes next.
func lookMKVPropEdit() string {
	const name = "mkvpropedit"
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	if info, err := os.Stat(InstallerMKVPropEdit); err == nil && !info.IsDir() {
		return InstallerMKVPropEdit
	}
	return name
}

// InstallerDir is the directory of InstallerMKVPropEdit, where the installer puts mkvmerge and
// mkvextract beside it (see MKVMerge).
const InstallerDir = `C:\Program Files\MKVToolNix`

// executableSuffix is what the file name of a program ends with on Windows.
const executableSuffix = ".exe"
