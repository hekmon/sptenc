package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/transnetv2"

	"github.com/urfave/cli/v3"
	"golang.org/x/sys/cpu"
)

// sptencMainEnv makes the test binary run sptenc itself (main), on the arguments given after its
// name: a command run in a process of its own, as a user runs it. The commands are values of the
// package whose flags remember having been set, so a command can only be run once in the process
// of the tests.
const sptencMainEnv = "SPTENC_TEST_RUN_MAIN"

// sptencBeforeEnv makes the test binary run sptenc on the arguments given after its name, as
// sptencMainEnv does, the action of the command its value names replaced by one printing
// beforeOnlyPassed: the start-up of that command (its flags, sptenc's and its own Before) run for
// real in a process of its own, without the work of the command.
const sptencBeforeEnv = "SPTENC_TEST_RUN_BEFORE"

// beforeOnlyPassed is what the action printed under sptencBeforeEnv prints.
const beforeOnlyPassed = "start-up passed, action not run"

// sptencBrightnessScorerEnv makes the scene detection of sptenc, run under sptencMainEnv, score
// each frame by its brightness (brightnessScorer) instead of running the network: the cuts of a
// clip made of flat bright frames among dark ones then fall where the test put them.
const sptencBrightnessScorerEnv = "SPTENC_TEST_BRIGHTNESS_SCORER"

// sptencBlockingScorerEnv makes the child process of a detection (probabilitiesCommand) score
// with a scorer that never returns from its first window: the child then neither ends nor writes,
// and only a kill ends it.
const sptencBlockingScorerEnv = "SPTENC_TEST_BLOCKING_SCORER"

// sptencChildFaultEnv makes the child process of a detection misbehave, as its value says:
//   - childFaultExit3: on its first window, it writes childFaultLine to its standard error and
//     ends with status 3;
//   - childFaultExit0: on its first window, it ends with status 0;
//   - childFaultExtraBytes: it writes 3 bytes more to its standard output, before the end mark;
//   - childFaultOneShort: it holds back the last probability it writes before the end mark;
//   - childFaultWrongMark: it writes back other bytes than the end mark it read, each inverted;
//   - childFaultWrongMarkByte followed by an index from 0 to endMarkSize-1: it writes back the end
//     mark it read with the byte at that index inverted, the others as read;
//   - childFaultShowMark: it writes to its standard error, in hexadecimal, the last endMarkSize
//     bytes of its standard output, on a line starting with childShowMarkPrefix, and nothing else
//     changes;
//   - childFaultAllThenExit0: it reads childFaultAllFrames frames, writes one probability (0) per
//     frame and ends with status 0, without reading the rest of its input nor writing an end mark.
//
// childFaultExtraBytes, childFaultOneShort, childFaultWrongMark, childFaultWrongMarkByte and
// childFaultShowMark score as
// sptencBrightnessScorerEnv says, the network otherwise.
const sptencChildFaultEnv = "SPTENC_TEST_CHILD_FAULT"

const (
	childFaultExit3      = "exit-3"
	childFaultExit0      = "exit-0"
	childFaultExtraBytes = "extra-bytes"
	childFaultOneShort   = "one-short"
	childFaultWrongMark  = "wrong-mark"
	// childFaultWrongMarkByte is followed by the index of the byte inverted.
	childFaultWrongMarkByte = "wrong-mark-byte-"
	childFaultShowMark      = "show-mark"
	// childShowMarkPrefix starts the line of childFaultShowMark.
	childShowMarkPrefix    = "end mark written back: "
	childFaultAllThenExit0 = "all-then-exit-0"
	// childFaultAllFrames is the number of frames the child of childFaultAllThenExit0 reads.
	childFaultAllFrames = 75
	// childFaultLine is what the child of childFaultExit3 writes to its standard error.
	childFaultLine = "the child of the test fails on purpose"
)

// sleepForever is a scorer that never returns. It sleeps, not waits on a channel: with every
// goroutine of the process waiting, the runtime would end it as a deadlock.
func sleepForever([]byte) []float32 {
	time.Sleep(math.MaxInt64)
	return nil
}

// runChild runs main as the child process of a detection, the test binary started by
// runNetworkInChild with probabilitiesCommandName as its first argument: the markers of the scorer
// and of the faults applied, never the tests. It does not return.
func runChild() {
	if os.Getenv(sptencBrightnessScorerEnv) != "" {
		sceneScorer = brightnessScorer
	}
	if os.Getenv(sptencBlockingScorerEnv) != "" {
		sceneScorer = sleepForever
	}
	var heldBack chan struct{}
	stdout := os.Stdout
	// rewrite, when set, is applied to everything the child writes to its standard output, at its end
	var rewrite func(data []byte) []byte
	switch os.Getenv(sptencChildFaultEnv) {
	case childFaultExit3:
		sceneScorer = func([]byte) []float32 {
			fmt.Fprintln(os.Stderr, childFaultLine)
			os.Exit(3)
			return nil
		}
	case childFaultExit0:
		sceneScorer = func([]byte) []float32 {
			os.Exit(0)
			return nil
		}
	case childFaultAllThenExit0:
		if _, err := io.ReadFull(os.Stdin, make([]byte, childFaultAllFrames*transnetv2.FrameSize)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		_, _ = os.Stdout.Write(make([]byte, 4*childFaultAllFrames))
		os.Exit(0)
	case childFaultExtraBytes:
		rewrite = func(data []byte) []byte {
			at := max(0, len(data)-endMarkSize)
			return append(append(data[:at:at], 1, 2, 3), data[at:]...)
		}
	case childFaultOneShort:
		rewrite = func(data []byte) []byte {
			at := max(0, len(data)-endMarkSize)
			return append(data[:max(0, at-4):max(0, at-4)], data[at:]...)
		}
	case childFaultWrongMark:
		rewrite = func(data []byte) []byte {
			for i := max(0, len(data)-endMarkSize); i < len(data); i++ {
				data[i] = ^data[i]
			}
			return data
		}
	case childFaultShowMark:
		rewrite = func(data []byte) []byte {
			fmt.Fprintf(os.Stderr, "%s%x\n", childShowMarkPrefix, data[max(0, len(data)-endMarkSize):])
			return data
		}
	}
	if at, found := strings.CutPrefix(os.Getenv(sptencChildFaultEnv), childFaultWrongMarkByte); found {
		i, err := strconv.Atoi(at)
		if err != nil || i < 0 || i >= endMarkSize {
			fmt.Fprintf(os.Stderr, "no byte %q in an end mark of %d bytes\n", at, endMarkSize)
			os.Exit(2)
		}
		rewrite = func(data []byte) []byte {
			if len(data) >= endMarkSize {
				data[len(data)-endMarkSize+i] = ^data[len(data)-endMarkSize+i]
			}
			return data
		}
	}
	if rewrite != nil {
		// the child writes into a pipe, copied to the real standard output once rewritten
		r, w, err := os.Pipe()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Stdout = w
		heldBack = make(chan struct{})
		go func() {
			defer close(heldBack)
			data, _ := io.ReadAll(r)
			_, _ = stdout.Write(rewrite(data))
		}()
	}
	main() // returns once the command succeeded, exits otherwise
	if rewrite != nil {
		os.Stdout.Close()
		<-heldBack
	}
	os.Exit(0)
}

// sptencHoldThreadsEnv makes the test binary hold the number of threads its value gives: each a
// goroutine locked to its own operating system thread. It writes threadsReadyLine to its standard
// output, then waits for its standard input to end, which is when it ends (holdThreads): a child
// that has started all its threads and starts no more, which tells its test it is ready by a
// line. A goroutine blocked in a read is no deadlock for the runtime, which ends a process whose
// goroutines all sleep.
const sptencHoldThreadsEnv = "SPTENC_TEST_HOLD_THREADS"

// threadsReadyLine is the line the child holding its threads writes once they all run.
const threadsReadyLine = "threads started"

// holdThreads runs the child described at sptencHoldThreadsEnv, count threads. It does not return.
func holdThreads(value string) {
	count, err := strconv.Atoi(value)
	if err != nil || count < 1 {
		fmt.Fprintf(os.Stderr, "%s: not a thread count: %q\n", sptencHoldThreadsEnv, value)
		os.Exit(2)
	}
	started := make(chan struct{})
	for range count {
		go func() {
			runtime.LockOSThread()
			started <- struct{}{}
			select {}
		}()
	}
	for range count {
		<-started
	}
	fmt.Println(threadsReadyLine)
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// fakeFFmpegHoldEnv makes the test binary a fake ffmpeg (holdAsFakeFFmpeg) that writes an empty file
// at the path its value names, then waits to be killed: started as ffmpeg.FFMPEGBinary, it is an
// ffmpeg known to have started and to hold its count until the run is cancelled, on Unix and on
// Windows alike (TestCountOriginalFramesCancel). Its standard input is not a pipe (ffmpeg.CountFrames
// gives it none), so nothing it reads can end it.
const fakeFFmpegHoldEnv = "SPTENC_TEST_FAKE_FFMPEG_HOLD"

// holdAsFakeFFmpeg runs the fake ffmpeg of fakeFFmpegHoldEnv, mark the file it writes. It does not
// return. It sleeps rather than blocking forever on nothing: Go's runtime ends a program whose
// goroutines are all blocked with no timer pending.
func holdAsFakeFFmpeg(mark string) {
	if err := os.WriteFile(mark, nil, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// fakeFFmpegCountFailsEnv makes the test binary a fake ffmpeg that fails the runs holding one
// argument (failingFFmpeg). Its value is that argument, then the path of the real ffmpeg, which
// makes every other run, on two lines.
const fakeFFmpegCountFailsEnv = "SPTENC_TEST_FAKE_FFMPEG_COUNT_FAILS"

// fakeFFmpegCountLine is the line the fake of fakeFFmpegCountFailsEnv prints, at the error level,
// before it fails.
const fakeFFmpegCountLine = "[error] the stand-in fails this count"

// failingFFmpeg runs the fake ffmpeg of fakeFFmpegCountFailsEnv, whose value is spec. It does not
// return.
func failingFFmpeg(spec string) {
	argument, real, _ := strings.Cut(spec, "\n")
	if slices.Contains(os.Args[1:], argument) {
		fmt.Fprintln(os.Stderr, fakeFFmpegCountLine)
		os.Exit(3)
	}
	cmd := childprocess.Command(real, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

// TestMain runs, by the first argument or the environment of the test binary, the child process
// of a detection (runChild), a fake ffmpeg holding still (fakeFFmpegHoldEnv), a fake ffmpeg
// renaming VMAF models or a fake ffprobe beside it (fakeFFmpegAliasesEnv, a copy of the test binary
// started under the name of either, the variable alone not enough: the test binary run as sptenc
// inherits it), a fake ffmpeg encoding with hevc_d3d12va (fakeD3D12VAEnv, for the runs not given
// --ffmpeg-path, for the same reason), the child
// holding its threads (sptencHoldThreadsEnv), sptenc itself (sptencMainEnv), the start-up of a
// command (sptencBeforeEnv), the parent of a process acting as sptenc (sptencParentEnv), or the
// tests. The child comes first, whatever the environment: a detection run by a test starts the test
// binary itself (os.Executable), which must run the child command and never the tests, again and
// again.
//
// Before the start-up of a command, the parent and the tests, it sets the process up as main does
// (childprocess.SetUpProcess: on Windows, the job ending every process it starts when it ends), so
// that a test binary ending without notice, or by its own timeout, takes the processes it started
// acting as sptenc with it. Not before sptenc itself, the child, the fake ffmpeg and the threads:
// sptenc runs main, which sets itself up, and a set-up here would hide the one main makes from the
// test of it (TestChildrenEndWithSptenc); the child runs main too, which sets up nothing for it,
// sptenc's job holding it already (setsUpProcess); the fake ffmpeg holding still starts no
// process, and the ones of fakeFFmpegAliasesEnv and fakeD3D12VAEnv start the real program through childprocess, all in the job
// of the tests or of the sptenc that start them already, as ffmpeg is in sptenc's.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == probabilitiesCommandName {
		runChild()
	}
	if mark := os.Getenv(fakeFFmpegHoldEnv); mark != "" {
		holdAsFakeFFmpeg(mark)
	}
	if spec := os.Getenv(fakeFFmpegAliasesEnv); spec != "" {
		if _, real := aliasedProgram(spec); real != "" {
			runFFmpegWithAliases(spec, real)
		}
	}
	if spec := os.Getenv(fakeFFmpegCountFailsEnv); spec != "" {
		failingFFmpeg(spec)
	}
	if spec := os.Getenv(fakeD3D12VAEnv); spec != "" && !slices.Contains(os.Args[1:], "--"+ffmpegPathFlagName) {
		d3d12vaFFmpeg(spec)
	}
	if spec := os.Getenv(fakeTrialEnv); spec != "" && !slices.Contains(os.Args[1:], "--"+ffmpegPathFlagName) {
		trialFFmpeg(spec)
	}
	if value := os.Getenv(sptencHoldThreadsEnv); value != "" {
		holdThreads(value)
	}
	if os.Getenv(sptencMainEnv) != "" {
		if os.Getenv(sptencBrightnessScorerEnv) != "" {
			sceneScorer = brightnessScorer
		}
		main()
		os.Exit(0)
	}
	if err := childprocess.SetUpProcess(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to make the processes the tests start end with them: %v\n", err)
	}
	if name := os.Getenv(sptencBeforeEnv); name != "" {
		os.Exit(runBeforeOnly(name))
	}
	if output := os.Getenv(sptencParentEnv); output != "" {
		actAsParent(output)
	}
	os.Exit(m.Run())
}

// sptencParentEnv makes the test binary the parent of a process acting as sptenc (actAsParent),
// that process's output written to the file its value names: a test binary that starts sptenc as
// the tests do, for the test of what becomes of that process and of its children when it is
// killed without notice (TestTestsOwnSptencEndsWithTheTestBinary).
const sptencParentEnv = "SPTENC_TEST_ACT_AS_PARENT"

// actAsParent runs the parent of sptencParentEnv: set up by TestMain as the tests are, it starts
// sptenc on the arguments of the process through sptencCommand, the helper of the tests, that
// process's standard output and error written to the file output, writes the PID of that process
// on a line of its own standard output, then waits for its standard input to end, when it kills
// that process and exits. Killed without notice, it does nothing more. It does not return.
func actAsParent(output string) {
	os.Unsetenv(sptencParentEnv) // the process started acts as sptenc, not as a parent again
	file, err := os.Create(output)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cmd := sptencCommand(context.Background(), nil, os.Args[1:]...)
	cmd.Stdout, cmd.Stderr = file, file
	if err = cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Println(cmd.Process.Pid)
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	os.Exit(0)
}

// runBeforeOnly runs sptenc on the arguments of the process, the action of the command named
// replaced by one printing beforeOnlyPassed, and returns the exit status.
func runBeforeOnly(name string) int {
	root := rootCommand()
	found := false
	for _, command := range root.Commands {
		if command.Name == name {
			command.Action = func(ctx context.Context, cmd *cli.Command) error {
				fmt.Println(beforeOnlyPassed)
				return nil
			}
			found = true
		}
	}
	if !found {
		fmt.Fprintf(os.Stderr, "no command %q\n", name)
		return 2
	}
	if err := root.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL ERROR: %v\n", err)
		return 1
	}
	return 0
}

// TestVersion: --version prints the version of sptenc, then TransNetV2's notice (its licence, its
// copyright and the SHA-256 of the weights embedded), then which code computes the network (the NEON
// kernel on arm64 in the build with the kernels; on amd64 the AVX512 kernel when the CPU has
// AVX512F, the AVX kernel when it has AVX without AVX512F, the Go code otherwise), then where
// the licence texts are.
func TestVersion(t *testing.T) {
	var out bytes.Buffer
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = &out, &out
	if err := cmd.Run(t.Context(), []string{"sptenc", "--version"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], " version ") {
		t.Errorf("first line: not sptenc's version: %s", lines[0])
	}
	for _, want := range []string{"TransNetV2", "MIT", "Tomáš Souček", "2020",
		"bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("second line: %q missing: %s", want, lines[1])
		}
	}
	if want := kernelSentence(transnetv2.Kernel()); lines[2] != want {
		t.Errorf("third line: expected %q, got %q", want, lines[2])
	}
	if want := "TransNetV2 runs on its NEON assembly kernel"; runtime.GOARCH == "arm64" && kernelsBuild && lines[2] != want {
		t.Errorf("third line, on arm64 with the kernels: expected %q, got %q", want, lines[2])
	}
	if runtime.GOARCH == "amd64" && kernelsBuild {
		want := "TransNetV2 runs on its Go code, not accelerated: this CPU has no AVX"
		switch {
		case cpu.X86.HasAVX512F:
			want = "TransNetV2 runs on its AVX512 assembly kernel"
		case cpu.X86.HasAVX:
			want = "TransNetV2 runs on its AVX assembly kernel"
		}
		if lines[2] != want {
			t.Errorf("third line, on amd64 with the kernels, AVX %t, AVX512F %t: expected %q, got %q",
				cpu.X86.HasAVX, cpu.X86.HasAVX512F, want, lines[2])
		}
	}
	if !strings.Contains(lines[3], "--license") {
		t.Errorf("fourth line: --license missing: %s", lines[3])
	}
}

// TestReportRunEnd: what main prints once Run returned, and its exit status. No error, and the
// licences printed, are status 0 and print nothing, a cancelled context or not: the licences are
// checked first. An error with the context not cancelled is a FATAL ERROR line, --debug or not.
// An error with the context cancelled is the Interrupted line with the cancel's cause, the error
// below it prefixed DEBUG with --debug alone. Every failure is status 1.
func TestReportRunEnd(t *testing.T) {
	const killed = "failed to encode segments: failed to produce QP 26: error during ffmpeg execution: signal: killed"
	failure := errors.New(killed)
	live := context.Background()
	cancelled, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("interrupt signal received"))
	for _, c := range []struct {
		name       string
		ctx        context.Context
		err        error
		debug      bool
		wantStatus int
		want       string
	}{
		{"no error", live, nil, false, 0, ""},
		{"no error, cancelled", cancelled, nil, true, 0, ""},
		{"licences printed", live, errLicensesPrinted, true, 0, ""},
		{"licences printed, cancelled", cancelled, errLicensesPrinted, true, 0, ""},
		{"licences printed, wrapped, cancelled", cancelled, fmt.Errorf("before: %w", errLicensesPrinted), false, 0, ""},
		{"failure", live, failure, false, 1, "FATAL ERROR: " + killed + "\n"},
		{"failure, debug", live, failure, true, 1, "FATAL ERROR: " + killed + "\n"},
		{"cancelled", cancelled, failure, false, 1, "Interrupted: interrupt signal received\n"},
		{"cancelled, debug", cancelled, failure, true, 1, "Interrupted: interrupt signal received\nDEBUG: " + killed + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			if status := reportRunEnd(c.ctx, &out, c.err, c.debug); status != c.wantStatus {
				t.Errorf("expected status %d, got %d", c.wantStatus, status)
			}
			if out.String() != c.want {
				t.Errorf("expected %q, got %q", c.want, out.String())
			}
		})
	}
}

// TestSetsUpProcess: main sets the process up for every run but the child process of a detection,
// started as runNetworkInChild starts it (its command first, then the identity).
func TestSetsUpProcess(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"sptenc"}, true},
		{[]string{"sptenc", "encode", "in.mkv", "out.mkv"}, true},
		{[]string{"sptenc", "--debug", "split", "--list-scenes", "in.mkv"}, true},
		{[]string{"sptenc", probabilitiesCommandName, processIdentity()}, false},
	} {
		if got := setsUpProcess(c.args); got != c.want {
			t.Errorf("setsUpProcess(%q): expected %t, got %t", c.args, c.want, got)
		}
	}
}

// TestKernelSentence: the two forms of the sentence telling which code computes TransNetV2.
func TestKernelSentence(t *testing.T) {
	for _, c := range []struct{ name, reason, want string }{
		{"NEON", "", "TransNetV2 runs on its NEON assembly kernel"},
		{"AVX", "", "TransNetV2 runs on its AVX assembly kernel"},
		{"AVX512", "", "TransNetV2 runs on its AVX512 assembly kernel"},
		{"", "this CPU has no AVX", "TransNetV2 runs on its Go code, not accelerated: this CPU has no AVX"},
		{"", "no assembly kernel for riscv64 in this build",
			"TransNetV2 runs on its Go code, not accelerated: no assembly kernel for riscv64 in this build"},
	} {
		if got := kernelSentence(c.name, c.reason); got != c.want {
			t.Errorf("kernelSentence(%q, %q): expected %q, got %q", c.name, c.reason, c.want, got)
		}
	}
}

// TestLicense: --license prints sptenc's LICENSE file, then TransNetV2's licence file committed next
// to its weights, each byte for byte, and stops the run with errLicensesPrinted, which main ends on
// with status 0.
func TestLicense(t *testing.T) {
	var out bytes.Buffer
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = &out, &out
	if err := cmd.Run(t.Context(), []string{"sptenc", "--license"}); !errors.Is(err, errLicensesPrinted) {
		t.Fatalf("expected the run stopped by errLicensesPrinted, got %v", err)
	}
	var texts []string
	for _, path := range []string{"../../LICENSE", "../../transnetv2/transnetv2.LICENSE"} {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(text))
	}
	first := strings.Index(out.String(), texts[0])
	second := strings.LastIndex(out.String(), texts[1])
	if first < 0 || second < 0 || second < first+len(texts[0]) {
		t.Errorf("expected sptenc's LICENSE then TransNetV2's, byte for byte, got:\n%s", out.String())
	}
	if strings.Contains(out.String(), "NAME:") {
		t.Errorf("the help printed with the licences:\n%s", out.String())
	}
}

// TestLicenseRunsNoCommand runs sptenc for real, in a process of its own, with --license alone then
// followed by a command, as --version followed by a command prints the version and runs none: both
// end with status 0 and print the licences alone, byte for byte the same, no line of the command.
func TestLicenseRunsNoCommand(t *testing.T) {
	var licences bytes.Buffer
	if err := printLicenses(&licences); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--license"}, {"--license", "check"}} {
		output, err := runSptenc(t, nil, args...)
		if err != nil {
			t.Errorf("%v: expected status 0, got %v:\n%s", args, err, output)
		}
		if output != licences.String() {
			t.Errorf("%v: expected the licences alone, byte for byte, got:\n%s", args, output)
		}
		if strings.Contains(output, "Third-Party Tools Check") {
			t.Errorf("%v: check ran:\n%s", args, output)
		}
	}
}
