//go:build linux || windows

// What becomes of the processes sptenc starts when sptenc ends without notice: killed with SIGKILL
// on Linux, terminated by TerminateProcess on Windows, none of its code running after. Linux and
// Windows alone end them (childprocess): darwin's outlive it, and is not tested.

package main

import (
	"bufio"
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

// childrenEndTimeout is how long after its parent ended a child may take to be gone.
const childrenEndTimeout = 5 * time.Second

// childHold is how long the long-running child must have run before its parent is ended: past the
// line announcing it, the TransNetV2 process is then inside the window the blocking scorer holds it
// in (its first window needs 100 frames, which ffmpeg decodes in a fraction of a second), and the
// ffmpeg of the master is encoding.
const childHold = 2 * time.Second

// longClip writes a clip of 30 minutes, 1280x720 at 25 fps, plain grey, and returns its path: 10 s
// encoded with libx264, then looped 180 times by a stream copy, which costs no encode (0.4 s in
// all on a Ryzen 9 9950X3D under WSL2, where sptenc then counted its frames in 3 s and wrote its
// FFV1 master in 44 s). At 25 fps every timestamp is a whole millisecond, so the loops leave no
// frame of another duration for sptenc's variable frame rate check. The test is skipped without
// ffmpeg, ffprobe or libx264.
func longClip(t *testing.T) string {
	t.Helper()
	for _, binary := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s not found: %s", binary, err)
		}
	}
	if encoders, err := ffmpeg.GetEncoders(t.Context()); err != nil || !encoders.Has("libx264") {
		t.Skipf("libx264 not available (%v)", err)
	}
	dir := t.TempDir()
	short, long := filepath.Join(dir, "short.mkv"), filepath.Join(dir, "long.mkv")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=c=gray:s=1280x720:r=25:d=10",
			"-c:v", "libx264", "-preset", "ultrafast", "-crf", "51", "-g", "250", short},
		{"-stream_loop", "179", "-i", short, "-c", "copy", long},
	} {
		cmd := childprocess.CommandContext(t.Context(), ffmpeg.FFMPEGBinary,
			append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("making the long clip: %v\n%s", err, output)
		}
	}
	return long
}

// waitForChild waits, for 3 minutes at most, until the file output of the process acting as sptenc
// holds line and a child of that process running executable has been listed for childHold, and
// returns every child of that process listed then. It fails the test once that process is gone.
func waitForChild(t *testing.T, acting ownProcess, output, line, executable string) []ownProcess {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	var seen ownProcess
	var since time.Time
	for time.Now().Before(deadline) {
		if gone, _ := processGone(t, acting); gone {
			text, _ := os.ReadFile(output)
			t.Fatalf("the process acting as sptenc ended before its child ran:\n%s", text)
		}
		text, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(text), line) {
			children := childrenOf(t, acting)
			i := slices.IndexFunc(children, func(p ownProcess) bool { return p.is(executable) })
			switch {
			case i < 0:
				since = time.Time{}
			case since.IsZero() || children[i] != seen:
				seen, since = children[i], time.Now()
			case time.Since(since) >= childHold:
				return children
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	text, _ := os.ReadFile(output)
	t.Fatalf("no child running %s for %s after %q within 3 minutes; the output of sptenc:\n%s",
		executable, childHold, line, text)
	return nil
}

// requireGone requires every process of watched gone within childrenEndTimeout of now, the moment
// their parent was seen ended, and kills those that are not, while their PID is still theirs.
func requireGone(t *testing.T, watched []ownProcess, output string) {
	t.Helper()
	deadline := time.Now().Add(childrenEndTimeout)
	left := watched
	for {
		var still []ownProcess
		for _, p := range left {
			if gone, _ := processGone(t, p); !gone {
				still = append(still, p)
			}
		}
		left = still
		if len(left) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, p := range left {
		_, state := processGone(t, p)
		t.Errorf("the process %s is still there %s after its parent ended without notice (%s)", p, childrenEndTimeout, state)
		killIfSame(t, p)
	}
	if len(left) > 0 {
		text, _ := os.ReadFile(output)
		t.Logf("watched: %v; the output of sptenc:\n%s", watched, text)
	}
}

// TestChildrenEndWithSptenc runs sptenc for real in a process of its own (sptencMainEnv, through
// main), a command whose child would run for 30 seconds or more, ends that process without notice
// (SIGKILL on Linux, TerminateProcess on Windows) and requires every child it had then gone within
// 5 seconds: on Linux each start asks for SIGKILL on the death of its parent, on Windows main
// places sptenc in a job killing its processes when it ends (childprocess). Two children:
//   - the ffmpeg encoding the FFV1 master of a clip of 30 minutes (master), writing to a file: an
//     ffmpeg whose parent is killed goes on encoding, its progress written to a pipe nobody reads;
//   - the TransNetV2 process of a detection (split --list-scenes), held inside its first window by
//     the blocking scorer: without it, the process ends by itself once its input ends.
//
// Each fails on its own: on Linux without the configuration of its start (cmd.SysProcAttr set to
// nil after childprocess built the command), on Windows without the set-up in main.
//
// The end of the ffmpeg feeding the detection proves nothing: its pipe is broken, and it ends by
// itself either way. The other starts, those of encode among them, are not killed over here:
// childprocess's TestNoDirectStart requires each to go through the package, and its
// TestCommandsAskForTheKill the package to configure them.
func TestChildrenEndWithSptenc(t *testing.T) {
	clip := longClip(t)
	for _, c := range []struct {
		name       string
		env        []string
		args       func(dir string) []string
		line       string
		executable string
	}{
		{"the ffmpeg encoding a master", nil,
			func(dir string) []string { return []string{"master", clip, filepath.Join(dir, "master.mkv")} },
			"Creating a ffv1 lossless intra frames master...", ffmpeg.FFMPEGBinary},
		{"the TransNetV2 process held in a window", []string{sptencBlockingScorerEnv + "=1"},
			func(dir string) []string { return []string{"split", "--list-scenes", clip} },
			"Detecting scenes with threshold at", mustExecutable(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			output := filepath.Join(dir, "sptenc.log")
			file, err := os.Create(output)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			cmd := sptencCommand(t.Context(), c.env, c.args(dir)...)
			cmd.Stdout, cmd.Stderr = file, file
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
			acting := ownProcessOf(t, cmd.Process.Pid)
			children := waitForChild(t, acting, output, c.line, c.executable)
			t.Logf("sptenc %s, its children: %v", acting, children)
			if err = cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			waited = true
			requireGone(t, children, output)
		})
	}
}

// TestTestsOwnSptencEndsWithTheTestBinary starts the test binary as the parent of a process acting
// as sptenc (sptencParentEnv), which starts it as the tests do (sptencCommand) on the FFV1 master
// of a clip of 30 minutes, ends that parent without notice once the ffmpeg of the master runs, and
// requires the process acting as sptenc and every child it had then gone within 5 seconds: a test
// binary ending by its own timeout leaves no sptenc encoding behind it. On Linux the start of
// sptencCommand asks for SIGKILL on the death of its parent, on Windows TestMain places the test
// binary in a job killing its processes when it ends, the parent's jobs nesting those of the
// processes it started. It fails on Linux with sptencCommand building its command with os/exec
// directly, and on Windows without the set-up of TestMain.
func TestTestsOwnSptencEndsWithTheTestBinary(t *testing.T) {
	clip := longClip(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "sptenc.log")
	parent := childprocess.CommandContext(t.Context(), os.Args[0], "master", clip, filepath.Join(dir, "master.mkv"))
	parent.Env = append(os.Environ(), sptencParentEnv+"="+output)
	stdin, err := parent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = parent.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatalf("the parent wrote no PID: %v", scanner.Err())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(scanner.Text()))
	if err != nil {
		t.Fatalf("the parent wrote %q, not a PID", scanner.Text())
	}
	acting := ownProcessOf(t, pid)
	children := waitForChild(t, acting, output, "Creating a ffv1 lossless intra frames master...", ffmpeg.FFMPEGBinary)
	t.Logf("parent %d, sptenc %s, its children: %v", parent.Process.Pid, acting, children)
	if err = parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	waited = true
	requireGone(t, append([]ownProcess{acting}, children...), output)
}
