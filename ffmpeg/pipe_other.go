//go:build !linux && !windows

package ffmpeg

import (
	"io"
	"os/exec"
)

// rawFramesPipe sets up the standard output of cmd as the pipe its raw frames come through, and
// returns its reading end and what to call once cmd started (nothing here): exec.Cmd's StdoutPipe
// as it is, no size being asked for outside Linux and Windows (F_SETPIPE_SZ is Linux's).
//
// On darwin/arm64 (an M4 Max) that pipe carries about 195 frames a second of 3840x2160 in 10-bit
// 4:2:0, more than the decoders gave on the HEVC clip measured (135 in software, 150 with
// VideoToolbox): its 480 frames, decoded in software in 3.6 s, took 0.3 to 0.5 s more through it
// (BENCHMARKS.md, Measured content light levels). The other platforms were not measured. See WHY A
// LARGER PIPE in FeedRawFrames.
func rawFramesPipe(cmd *exec.Cmd, debug func(string)) (r io.ReadCloser, started func(), err error) {
	if r, err = cmd.StdoutPipe(); err != nil {
		return
	}
	return r, func() {}, nil
}
