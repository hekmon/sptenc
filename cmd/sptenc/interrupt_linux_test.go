// What sptenc prints when a signal stops it. On Linux alone: Process.Signal(os.Interrupt) does
// not exist on Windows, and the processes are listed from /proc (children_linux_test.go).

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/ffmpeg"
)

// interruptClip writes a clip of 20 s, 640x360 at 25 fps, dark and noisy, and returns its path:
// dark so that brightnessScorer finds no cut in it (one segment), noisy so that libx265 takes long
// to encode it (11 s with sptenc's arguments at QP 26 on a Ryzen 9 9950X3D under WSL2), mpeg4 so
// that no external encoder is needed to make it.
func interruptClip(t *testing.T) string {
	t.Helper()
	clip := filepath.Join(t.TempDir(), "dark-noise.mkv")
	cmd := childprocess.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "color=c=0x202020:s=640x360:r=25:d=20,noise=alls=20:allf=t",
		"-c:v", "mpeg4", "-q:v", "8", clip)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("making the clip: %v\n%s", err, output)
	}
	return clip
}

// encodesWithLibx265 reports whether p is an ffmpeg encoding with libx265, read from its command
// line (/proc/<pid>/cmdline): the encodes of the search, where the other ffmpeg processes of an
// encode (the master, the counts of frames, the detection's feed, the VMAF passes) give no libx265.
func encodesWithLibx265(p ownProcess) bool {
	if !p.is(ffmpeg.FFMPEGBinary) {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(p.pid) + "/cmdline")
	if err != nil {
		return false // gone meanwhile
	}
	return slices.Contains(strings.Split(string(data), "\x00"), "libx265")
}

// waitForEncode waits, for 3 minutes at most, until a child of the process acting as sptenc
// encoding with libx265 has been listed for childHold, the same process all along. It fails the
// test once that process is gone.
func waitForEncode(t *testing.T, acting ownProcess, stdout, stderr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var seen ownProcess
	var since time.Time
	for time.Now().Before(deadline) {
		if gone, _ := processGone(t, acting); gone {
			out, _ := os.ReadFile(stdout)
			errOut, _ := os.ReadFile(stderr)
			t.Fatalf("sptenc ended before its libx265 encode ran:\n%s\n%s", out, errOut)
		}
		children := childrenOf(t, acting)
		i := slices.IndexFunc(children, encodesWithLibx265)
		switch {
		case i < 0:
			since = time.Time{}
		case since.IsZero() || children[i] != seen:
			seen, since = children[i], time.Now()
		case time.Since(since) >= childHold:
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, _ := os.ReadFile(stdout)
	t.Fatalf("no libx265 encode for %s within 3 minutes; the output of sptenc:\n%s", childHold, out)
}

// TestInterruptedEncodeSaysSo runs encode with libx265 for real in a process of its own
// (sptencMainEnv), the scenes found by brightnessScorer, sends it SIGINT once the ffmpeg of its
// first encode has run for childHold, and requires status 1, standard error starting with
// "Interrupted: interrupt signal received", and neither standard output nor standard error holding
// "FATAL ERROR" or an "ERROR:" line: the run was stopped by the user, and the progress pipe of the
// ffmpeg the cancel killed ending without its last block is the cancel's doing, not an error.
// Without --debug that line is the whole of standard error, and the working directory is removed;
// with --debug the error of the run follows on a line starting with "DEBUG: ". The ffmpeg is picked
// by its command line: an ffmpeg signalled during the master or a count would not exercise the
// progress pipe of the encodes, reported through the search's callback.
//
// It fails with main printing "FATAL ERROR: " whatever the context, and with the runtime error
// callbacks printing after the cancel ("ERROR: error reading ffmpeg progress: unexpected end").
//
// No output file may be left. One signal is sent, SIGINT, during one step, the first libx265 encode.
// The test is skipped without mkvpropedit, libx265 or libvmaf.
func TestInterruptedEncodeSaysSo(t *testing.T) {
	encodeTools(t)
	clip := interruptClip(t)
	for _, debug := range []bool{false, true} {
		name := "without --debug"
		if debug {
			name = "with --debug"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			work := filepath.Join(dir, "tmp")
			if err := os.Mkdir(work, 0o755); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "output.mkv")
			args := []string{"encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
				"--" + statsCacheDirFlagName, filepath.Join(dir, "cache"), "--" + cacheProfileFlagName, "test",
				"--" + tmpDirFlagName, work, clip, output}
			if debug {
				args = append([]string{"--" + debugFlagName}, args...)
			}
			stdout, stderr := filepath.Join(dir, "stdout"), filepath.Join(dir, "stderr")
			outFile, err := os.Create(stdout)
			if err != nil {
				t.Fatal(err)
			}
			defer outFile.Close()
			errFile, err := os.Create(stderr)
			if err != nil {
				t.Fatal(err)
			}
			defer errFile.Close()
			cmd := sptencCommand(t.Context(), []string{sptencBrightnessScorerEnv + "=1"}, args...)
			cmd.Stdout, cmd.Stderr = outFile, errFile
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
			waitForEncode(t, ownProcessOf(t, cmd.Process.Pid), stdout, stderr)
			if err = cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			err = cmd.Wait()
			waited = true
			out, readErr := os.ReadFile(stdout)
			if readErr != nil {
				t.Fatal(readErr)
			}
			errOut, readErr := os.ReadFile(stderr)
			if readErr != nil {
				t.Fatal(readErr)
			}
			defer func() {
				if t.Failed() {
					t.Logf("standard output:\n%s\nstandard error:\n%s", out, errOut)
				}
			}()
			if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 1 {
				t.Errorf("expected status 1, got %v", err)
			}
			const interrupted = "Interrupted: interrupt signal received\n"
			switch {
			case !debug && string(errOut) != interrupted:
				t.Errorf("expected %q alone on standard error", interrupted)
			case debug && !bytes.HasPrefix(errOut, []byte(interrupted+"DEBUG: failed to encode segments: ")):
				t.Errorf("expected %q, then the error of the run prefixed DEBUG, on standard error", interrupted)
			}
			for stream, text := range map[string][]byte{"standard output": out, "standard error": errOut} {
				if bytes.Contains(text, []byte("FATAL ERROR")) {
					t.Errorf("%s holds FATAL ERROR", stream)
				}
				for line := range strings.Lines(string(text)) {
					if strings.Contains(line, "ERROR:") {
						t.Errorf("%s holds an ERROR: line: %q", stream, line)
					}
				}
			}
			if _, statErr := os.Stat(output); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected no output, got %v", statErr)
			}
			if !debug {
				if entries, readErr := os.ReadDir(work); readErr != nil || len(entries) != 0 {
					t.Errorf("expected the working directory removed from %s, got %v (%v)", work, entries, readErr)
				}
			}
		})
	}
}
