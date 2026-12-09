package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/internal/childprocess"
	"github.com/hekmon/sptenc/mkvtoolnix"

	"github.com/urfave/cli/v3"
)

// TestNewSceneCuts: the cuts of an encode, for its tags, are the threshold of its detection.
func TestNewSceneCuts(t *testing.T) {
	if cuts := newSceneCuts(0.5); cuts.Threshold != 0.5 {
		t.Errorf("unexpected cuts %+v", cuts)
	}
}

// TestNoDetectorPathFlag: --transnetv2-path, the path of the helper TransNetV2 ran in before it
// was built into sptenc, is an unknown flag, for sptenc and for a command.
func TestNoDetectorPathFlag(t *testing.T) {
	for _, args := range [][]string{
		{"sptenc", "--transnetv2-path", "/x", "check"},
		{"sptenc", "split", "--transnetv2-path", "/x", "input.mkv"},
	} {
		cmd := rootCommand()
		cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
		err := cmd.Run(t.Context(), args)
		if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -transnetv2-path") {
			t.Errorf("%q: expected the flag refused, got %v", args, err)
		}
	}
}

// pathWithFFmpegOnly sets PATH, for the test, to a directory holding ffmpeg and ffprobe alone (a
// link to each), and skips the test without them. It returns the directory.
func pathWithFFmpegOnly(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not found: %s", tool, err)
		}
		if err = os.Symlink(path, filepath.Join(dir, filepath.Base(tool))); err != nil {
			t.Skipf("can not link %s: %s", tool, err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

// TestDetectionNeedsNoExecutable runs split --list-scenes for real, the network included, with
// nothing in the PATH but ffmpeg and ffprobe: the detection looks up no executable of its own in
// the PATH (the child running the network is sptenc's own executable, found by os.Executable), and
// neither does the start-up check of split (its Before, its Action replaced), where TransNetV2 used
// to need its helper. Then the start-up of encode, given a file, the other command detecting
// scenes, run for real in a process of its own (sptencBeforeEnv), mkvpropedit added to the PATH as
// it needs it.
func TestDetectionNeedsNoExecutable(t *testing.T) {
	if ffmpeg.FFMPEGBinary != "ffmpeg" || ffmpeg.FFProbeBinary != "ffprobe" || mkvtoolnix.MKVPropEdit != "mkvpropedit" {
		t.Skip("ffmpeg, ffprobe and mkvpropedit are not looked up in the PATH on this platform")
	}
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc=size=96x54:rate=24:duration=2", "-pix_fmt", "yuv420p", "-c:v", "ffv1", clip).CombinedOutput(); err != nil {
		t.Skipf("can not make the clip: %s\n%s", err, output)
	}
	// What the start-up of encode needs besides the executables, checked while the PATH is whole:
	// without it, its part of the test is skipped
	const encoder = ffmpeg.HEVCEncoderLibx265
	startUpMissing := ""
	mkvpropedit, err := exec.LookPath(mkvtoolnix.MKVPropEdit)
	if err != nil {
		startUpMissing = fmt.Sprintf("%s not found: %s", mkvtoolnix.MKVPropEdit, err)
	} else if encoders, err := ffmpeg.GetEncoders(t.Context()); err != nil || !encoders.Has(string(encoder)) {
		startUpMissing = fmt.Sprintf("%s not available (%v)", encoder, err)
	} else if _, err = ffmpeg.VMAFProbe(t.Context(), ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelFHD,
		Measures: ffmpeg.VMAFMeasures{Original: true}, ReportDir: t.TempDir()}); err != nil {
		startUpMissing = fmt.Sprintf("libvmaf can not score with %s: %s", ffmpeg.VMAFModelFHD, err)
	}
	dir := pathWithFFmpegOnly(t)
	split := childprocess.CommandContext(t.Context(), os.Args[0], "split", "--list-scenes", clip)
	split.Env = append(os.Environ(), sptencMainEnv+"=1") // PATH as set above
	if output, err := split.CombinedOutput(); err != nil || !strings.Contains(string(output), "Detecting scenes with threshold at 0.3") {
		t.Errorf("split --list-scenes: %v\n%s", err, output)
	}
	commands := []struct {
		name   string
		flags  func() []cli.Flag
		before cli.BeforeFunc
		args   []string
	}{
		{"split", func() []cli.Flag {
			return []cli.Flag{thresholdFlag("Scene detection threshold", ""), &cli.BoolFlag{Name: listScenesFlagName}}
		}, splitCommand.Before, []string{"--" + listScenesFlagName, clip}},
	}
	for _, command := range commands {
		acted := false
		cmd := &cli.Command{
			Name:      command.name,
			Flags:     command.flags(),
			Arguments: []cli.Argument{&cli.StringArg{Name: "inputfile"}},
			Writer:    io.Discard,
			ErrWriter: io.Discard,
			Before:    command.before,
			Action: func(ctx context.Context, cmd *cli.Command) error {
				acted = true
				return nil
			},
		}
		err := cmd.Run(t.Context(), append([]string{command.name}, command.args...))
		if err != nil || !acted {
			t.Errorf("%s: the action ran %t, error %v", command.name, acted, err)
		}
	}
	if startUpMissing != "" {
		t.Skipf("encode not checked: %s", startUpMissing)
	}
	if err = os.Symlink(mkvpropedit, filepath.Join(dir, filepath.Base(mkvpropedit))); err != nil {
		t.Skipf("encode not checked: can not link %s: %s", mkvpropedit, err)
	}
	work := t.TempDir()
	for _, command := range []string{"encode"} {
		args := []string{command, "--" + encoderFlagName, string(encoder),
			"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + tmpDirFlagName, work,
			clip, filepath.Join(work, command+".mkv")}
		run := childprocess.CommandContext(t.Context(), os.Args[0], args...)
		run.Env = append(os.Environ(), sptencBeforeEnv+"="+command) // PATH as set above
		if output, err := run.CombinedOutput(); err != nil || !strings.Contains(string(output), beforeOnlyPassed) {
			t.Errorf("%s, its start-up: %v\n%s", command, err, output)
		}
	}
}

// TestCheckListsNoDetector runs check for real: it lists no scene detector helper, TransNetV2
// being built into sptenc. Its tables are printed whatever tools are there.
func TestCheckListsNoDetector(t *testing.T) {
	description := strings.ToLower(checkCommand.Description)
	if strings.Contains(description, "transnetv2") || strings.Contains(description, "helper") {
		t.Errorf("check's description names a detector or a helper:\n%s", checkCommand.Description)
	}
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	var out bytes.Buffer
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(&out, r)
		close(copied)
	}()
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
	_ = cmd.Run(t.Context(), []string{"sptenc", "check"}) // fails without the tools, after its tables
	os.Stdout = stdout
	_ = w.Close()
	<-copied
	if !strings.Contains(out.String(), "ffprobe") {
		t.Fatalf("check printed no table:\n%s", out.String())
	}
	for _, word := range []string{"transnetv2", "helper", "detector"} {
		if strings.Contains(strings.ToLower(out.String()), word) {
			t.Errorf("check printed %q:\n%s", word, out.String())
		}
	}
}

// TestEncodeNeedsNoOtherExecutable runs encode for real and whole, with libx265, on a clip of a
// size libvmaf scores, with nothing in the PATH but ffmpeg, ffprobe and mkvpropedit, its scenes
// detected by the network in its child process: the detection, the master, the search, the merge,
// the final VMAF, the remux and the tags look up no other executable (the child running the
// network is sptenc's own executable, found by os.Executable). The run ends with status 0, prints
// the line counting the scenes detected and writes its output. The command can not stop after its
// detection: the whole encode is what runs. Skipped without mkvpropedit, libx265 or libvmaf.
func TestEncodeNeedsNoOtherExecutable(t *testing.T) {
	if ffmpeg.FFMPEGBinary != "ffmpeg" || ffmpeg.FFProbeBinary != "ffprobe" || mkvtoolnix.MKVPropEdit != "mkvpropedit" {
		t.Skip("ffmpeg, ffprobe and mkvpropedit are not looked up in the PATH on this platform")
	}
	clip := cutsClip(t, 48, map[int]byte{20: 255})
	encodeTools(t) // while the PATH is whole
	mkvpropedit, err := exec.LookPath(mkvtoolnix.MKVPropEdit)
	if err != nil {
		t.Skipf("%s not found: %s", mkvtoolnix.MKVPropEdit, err)
	}
	dir := pathWithFFmpegOnly(t)
	if err = os.Symlink(mkvpropedit, filepath.Join(dir, filepath.Base(mkvpropedit))); err != nil {
		t.Skipf("can not link %s: %s", mkvpropedit, err)
	}
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+tmpDirFlagName, work, clip, output) // PATH as set above
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if !regexp.MustCompile(`(?m)^\tDetected [0-9]+ scenes? in `).MatchString(log) {
		t.Errorf("encode: no line counting the scenes detected:\n%s", log)
	}
	if info, err := os.Stat(output); err != nil || info.Size() == 0 {
		t.Errorf("encode: no output written (%v):\n%s", err, log)
	}
}
