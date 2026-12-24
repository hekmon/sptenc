package ffmpeg

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fakes of ffmpeg are the test binary started again, as FFMPEGBinary, with fakeFFmpegEnv naming
// the fake and fakeFFmpegPathEnv the file it works on: a script would not run on windows. TestMain
// runs the fake before the tests, which then never run in that process.
const (
	fakeFFmpegEnv       = "SPTENC_TEST_FAKE_FFMPEG"
	fakeFFmpegPathEnv   = "SPTENC_TEST_FAKE_FFMPEG_PATH"
	fakeFFmpegStderrEnv = "SPTENC_TEST_FAKE_FFMPEG_STDERR"
)

// The fakes, the values of fakeFFmpegEnv.
const (
	// fakeFFmpegMark leaves an empty file at the path given and exits with status 1.
	fakeFFmpegMark = "mark"
	// fakeFFmpegReport copies the report at the path given to the log_path of the libvmaf filter
	// of its arguments, unescaped, prints the text of fakeFFmpegStderrEnv on its standard error and
	// exits with status 0.
	fakeFFmpegReport = "report"
	// fakeFFmpegLock makes the directory of the path given or exits with status 3 when it is
	// there (another fake holding it), holds it 0.3 s, then removes it.
	fakeFFmpegLock = "lock"
	// fakeFFmpegPartial writes 292 bytes to the last of its arguments, the output of the command
	// it stands in for, and exits with status 234: what ffmpeg left when the Matroska muxer refused
	// a stream of the remux.
	fakeFFmpegPartial = "partial"
)

func TestMain(m *testing.M) {
	if fake := os.Getenv(fakeFFmpegEnv); fake != "" {
		os.Exit(runFakeFFmpeg(fake, os.Getenv(fakeFFmpegPathEnv), os.Args[1:]))
	}
	os.Exit(m.Run())
}

// vmafPathUnescaper undoes vmafPathEscaper: every escape starts with a backslash, which a path
// escaped holds nowhere else, the longest of each first.
var vmafPathUnescaper = strings.NewReplacer(
	`\\\\`, `\`,
	`\\\'`, `'`,
	`\\:`, `:`,
	`\[`, `[`,
	`\]`, `]`,
	`\,`, `,`,
	`\;`, `;`,
)

// runFakeFFmpeg runs the fake named, path its file and args the arguments it was started with,
// and returns its exit status.
func runFakeFFmpeg(fake, path string, args []string) int {
	switch fake {
	case fakeFFmpegMark:
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 1
	case fakeFFmpegReport:
		var logPath string
		for _, arg := range args {
			if _, after, found := strings.Cut(arg, "log_path="); found {
				if i := strings.LastIndex(after, ":n_threads="); i >= 0 {
					logPath = vmafPathUnescaper.Replace(after[:i])
				}
			}
		}
		report, err := os.ReadFile(path)
		if err == nil {
			err = os.WriteFile(logPath, report, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 9
		}
		fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
		return 0
	case fakeFFmpegLock:
		// a directory is made by one call, which fails while another fake holds it
		if err := os.Mkdir(path, 0o755); err != nil {
			return 3
		}
		time.Sleep(300 * time.Millisecond)
		if err := os.Remove(path); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case fakeFFmpegPartial:
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "no output given")
			return 2
		}
		if err := os.WriteFile(args[len(args)-1], make([]byte, 292), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 234
	}
	fmt.Fprintf(os.Stderr, "no fake ffmpeg named %q\n", fake)
	return 2
}

// useFakeFFmpeg makes FFMPEGBinary the fake named, working on path, for the rest of the test.
func useFakeFFmpeg(t *testing.T, fake, path string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = binary })
	FFMPEGBinary = executable
	t.Setenv(fakeFFmpegEnv, fake)
	t.Setenv(fakeFFmpegPathEnv, path)
}

// TestFakeFFmpegRunsNoTest: the test binary started with fakeFFmpegEnv runs the fake it names and
// exits with its status, running no test, whatever else its environment and its arguments hold
// (here a variable of no meaning to it, and the flags that would run a test verbosely: one that
// starts no process, so that a binary running its tests after the fake does not start itself again);
// started with it empty, it runs the tests.
func TestFakeFFmpegRunsNoTest(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(t.TempDir(), "started")
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestAdaptVMAFPath$", "-test.v")
	cmd.Env = append(os.Environ(), fakeFFmpegEnv+"="+fakeFFmpegMark, fakeFFmpegPathEnv+"="+mark, "SPTENC_TEST_UNRELATED=1")
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Errorf("the fake should exit with status 1, got %v", err)
	}
	if strings.Contains(string(output), "=== RUN") {
		t.Errorf("tests ran in the fake:\n%s", output)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("the fake left no mark: %v", err)
	}
	// without the marker, the tests run (one of them, which starts no process)
	cmd = exec.CommandContext(t.Context(), executable, "-test.run=^TestAdaptVMAFPath$", "-test.v")
	cmd.Env = append(os.Environ(), fakeFFmpegEnv+"=", "SPTENC_TEST_UNRELATED=1")
	output, err = cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestAdaptVMAFPath ") {
		t.Errorf("without the marker the tests should run: %v\n%s", err, output)
	}
}
