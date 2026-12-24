package ffmpeg

// The executables are looked up in the PATH on every platform, Windows included, where os/exec adds
// the .exe. A bare name is never run from the current directory: os/exec refuses an executable it
// finds there (exec.ErrDot), so an ffmpeg kept beside the files it reads, outside the PATH, is given
// by its path (.\ffmpeg.exe on Windows).
var (
	// FFProbeBinary is the path to the ffprobe executable.
	FFProbeBinary = "ffprobe"
	// FFMPEGBinary is the path to the ffmpeg executable.
	FFMPEGBinary = "ffmpeg"
)
