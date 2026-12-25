//go:build !windows

package mkvtoolnix

var (
	// MKVPropEdit is the path to the mkvpropedit executable: looked up in the PATH.
	MKVPropEdit = "mkvpropedit"
)

// InstallerMKVPropEdit is where the installer of MKVToolNix puts mkvpropedit when it adds nothing to
// the PATH, looked at when the PATH holds no mkvpropedit: on Windows alone, empty elsewhere.
const InstallerMKVPropEdit = ""

// InstallerDir is the directory the installer of MKVToolNix installs into without adding it to the
// PATH (see InstallerMKVPropEdit): on Windows alone, empty elsewhere.
const InstallerDir = ""

// executableSuffix is what the file name of a program ends with: nothing outside Windows.
const executableSuffix = ""
