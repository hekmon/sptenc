package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeStandIn writes a shell script running script, its STARTED and OUTPUT replaced by the paths
// started and output quoted, and returns its path, named name.
func writeStandIn(t *testing.T, name, script, started, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	script = strings.ReplaceAll(strings.ReplaceAll(script, "STARTED", shellQuote(started)), "OUTPUT", shellQuote(output))
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// interruptOnceStarted starts cmd, a run of sptenc, sends it SIGINT once the file started exists
// (a stand-in made it), waits for it and returns what it printed. It fails the test unless the run
// fails and says it was interrupted, and when started does not appear within wait.
func interruptOnceStarted(t *testing.T, cmd *exec.Cmd, started string, wait time.Duration) string {
	t.Helper()
	var log strings.Builder
	cmd.Stdout = &log
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(wait)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("the stand-in never started:\n%s", log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Errorf("expected the interrupted run to fail:\n%s", log.String())
	}
	if want := "Interrupted: "; !strings.Contains(log.String(), want) {
		t.Errorf("expected %q in:\n%s", want, log.String())
	}
	return log.String()
}

// noOutput fails the test unless output does not exist.
func noOutput(t *testing.T, output, log string) {
	t.Helper()
	if _, err := os.Stat(output); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected no output left by the interrupted run, got %v:\n%s", err, log)
	}
}

// emptyTmpDir fails the test unless tmp, the --tmp-dir of a run, holds nothing and the run's log
// says nothing of a temporary directory left.
func emptyTmpDir(t *testing.T, tmp, log string) {
	t.Helper()
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Errorf("expected %s empty, got %v (%v)", tmp, entries, err)
	}
	if strings.Contains(log, "Temporary directory left for inspection") {
		t.Errorf("expected no temporary directory said left in:\n%s", log)
	}
}

// TestEncodeInterruptedAfterTheRemux runs encode for real with libx265, the network replaced by
// brightnessScorer, and interrupts sptenc once its remux has started writing the output: during the
// remux, an ffmpeg that writes a byte into the output and then waits standing for the real one there
// (a killed ffmpeg leaves the file it opened), and during the statistics tags, an mkvpropedit that
// answers its version and otherwise waits. Each run ends with a status other than 0, says it was
// interrupted, and leaves no output file, which would be cut short or lack its statistics tags; its
// temporary directory is removed and nothing says it was left. A third run, given an mkvpropedit
// that answers its version and fails every other call, is not interrupted: it fails at the
// statistics tags, with status 1, and keeps its output, the removal being for an interrupted run
// alone. The stand-ins are shell scripts and the signal is SIGINT, so the test runs on Unix alone.
func TestEncodeInterruptedAfterTheRemux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts, and the test sends SIGINT")
	}
	encodeTools(t)
	ctx := t.Context()
	clip := cutsClip(t, 24, nil)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	version := "if [ \"$1\" = --version ]; then echo \"mkvpropedit v82.0 ('stand-in') 64-bit\"; exit 0; fi\n"
	for _, tc := range []struct {
		name, flag, bin, script string
		interrupted             bool
	}{
		{"remux", ffmpegPathFlagName, ffmpeg.FFMPEGBinary, "case \"$*\" in *OUTPUT*) printf x > OUTPUT; : > STARTED; exec sleep 30;; esac\n" +
			"exec " + shellQuote(real) + " \"$@\"\n", true},
		{"statistics", mkvpropeditPathFlagName, mkvtoolnix.MKVPropEdit, version + ": > STARTED\nexec sleep 30\n", true},
		{"failure", mkvpropeditPathFlagName, mkvtoolnix.MKVPropEdit, version + "echo 'Error: refused by the stand-in'\nexit 2\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			tmp := t.TempDir()
			started := filepath.Join(work, "started")
			output := filepath.Join(work, "output.mkv")
			standIn := writeStandIn(t, filepath.Base(tc.bin), tc.script, started, output)
			cmd := sptencCommand(ctx, []string{sptencBrightnessScorerEnv + "=1"}, "--"+tc.flag, standIn,
				"encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
				"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
				"--"+tmpDirFlagName, tmp, clip, output)
			if !tc.interrupted {
				log, err := cmd.CombinedOutput()
				if err == nil {
					t.Fatalf("expected the run to fail at the statistics tags:\n%s", log)
				}
				for _, want := range []string{"FATAL ERROR: failed to regenerate MKV statistics tags", "Remuxed to final file"} {
					if !strings.Contains(string(log), want) {
						t.Errorf("expected %q in:\n%s", want, log)
					}
				}
				if _, err := os.Stat(output); err != nil {
					t.Errorf("expected the output of a run failing on its own kept: %s\n%s", err, log)
				}
				return
			}
			log := interruptOnceStarted(t, cmd, started, 5*time.Minute)
			// the step interrupted: the remux comes before the statistics tags
			if remuxed := strings.Contains(log, "Remuxed to final file"); remuxed != (tc.name == "statistics") {
				t.Errorf("expected the run interrupted at its %s, got:\n%s", tc.name, log)
			}
			noOutput(t, output, log)
			emptyTmpDir(t, tmp, log)
		})
	}
}

// TestRemuxInterrupted runs the remux command with an ffmpeg that writes a byte into the output and
// then waits, standing for the real one there (a killed ffmpeg leaves the file it opened), and
// interrupts sptenc once it waits: the run ends with a status other than 0, says it was
// interrupted, and leaves no output file. The stand-in is a shell script and the signal is SIGINT,
// so the test runs on Unix alone.
func TestRemuxInterrupted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script, and the test sends SIGINT")
	}
	original := cutsClip(t, 24, nil)
	newVideo := cutsClip(t, 24, nil)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	started := filepath.Join(work, "started")
	output := filepath.Join(work, "output.mkv")
	standIn := writeStandIn(t, "ffmpeg", "case \"$*\" in *OUTPUT*) printf x > OUTPUT; : > STARTED; exec sleep 30;; esac\n"+
		"exec "+shellQuote(real)+" \"$@\"\n", started, output)
	cmd := sptencCommand(t.Context(), nil, "--"+ffmpegPathFlagName, standIn, "remux", original, newVideo, output)
	log := interruptOnceStarted(t, cmd, started, 30*time.Second)
	noOutput(t, output, log)
}
