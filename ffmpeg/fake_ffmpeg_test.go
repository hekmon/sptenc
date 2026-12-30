package ffmpeg

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/processpriority"
)

// The fakes of ffmpeg are the test binary started again, as FFMPEGBinary, with fakeFFmpegEnv naming
// the fake and fakeFFmpegPathEnv the file it works on: a script would not run on windows. TestMain
// runs the fake before the tests, which then never run in that process.
const (
	fakeFFmpegEnv       = "SPTENC_TEST_FAKE_FFMPEG"
	fakeFFmpegPathEnv   = "SPTENC_TEST_FAKE_FFMPEG_PATH"
	fakeFFmpegStderrEnv = "SPTENC_TEST_FAKE_FFMPEG_STDERR"
	fakeFFmpegPeaksEnv  = "SPTENC_TEST_FAKE_FFMPEG_PEAKS"
	// fakeFFmpegStderrFileEnv names a file fakeFFmpegOutputFail writes on its standard error after
	// the text of fakeFFmpegStderrEnv, for a text longer than a variable of the environment can be.
	fakeFFmpegStderrFileEnv = "SPTENC_TEST_FAKE_FFMPEG_STDERR_FILE"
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
	// there (another fake holding it), holds it 0.3 s, then removes it. Given ffprobe's arguments
	// (-print_format), it reports one keyframe declaring no colour, without that directory, and exits
	// with status 0.
	fakeFFmpegLock = "lock"
	// fakeFFmpegPartial writes 292 bytes to the last of its arguments, the output of the command
	// it stands in for, and exits with status 234: what ffmpeg left when the Matroska muxer refused
	// a stream of the remux.
	fakeFFmpegPartial = "partial"
	// fakeFFmpegFail prints the text of fakeFFmpegStderrEnv on its standard error, then the content
	// of the file at the path given when there is one, for a text longer than a variable of the
	// environment can be, and exits with status 234, ffmpeg's status when libvmaf refuses a model
	// or the colours of its pictures.
	fakeFFmpegFail = "fail"
	// fakeFFmpegPasses runs a VMAF pass in the directory given: it appends the filter graph of its
	// arguments (-filter_complex) as a line to fakePassesGraphs there, copies fakePassesBanding there
	// to the log_path of the libvmaf filter when the graph loads no model, fakePassesScores
	// otherwise, writes on its standard output the progress of fakePassesFrames frames, numbered
	// from 1, as -progress does, and exits with status 0.
	fakeFFmpegPasses = "passes"
	// fakeFFmpegPriority waits, 5 s at most, for its process to be at ProcessPriority, then prints
	// the priority it is at (processpriority.ProcessPriority.String) on its standard output and
	// exits with status 0.
	fakeFFmpegPriority = "priority"
	// fakeFFmpegOutput copies the file at the path given to its standard output, prints the text of
	// fakeFFmpegStderrEnv on its standard error and exits with status 0: a run whose output is read
	// from its standard output, or its standard error, given what it wrote.
	fakeFFmpegOutput = "output"
	// fakeFFmpegOutputHold copies the file at the path given to its standard output, then sleeps
	// until it is killed, 60 s at most, and exits with status 0: an ffmpeg still running when its
	// reader stops on an error of its own and kills it.
	fakeFFmpegOutputHold = "output-hold"
	// fakeFFmpegOutputFail copies the file at the path given to its standard output, prints the
	// text of fakeFFmpegStderrEnv on its standard error, then the content of the file of
	// fakeFFmpegStderrFileEnv when one is named, and exits with status 3: an ffmpeg failing by
	// itself, its output cut short.
	fakeFFmpegOutputFail = "output-fail"
	// fakeFFprobeNoPacketFlags stands in for ffprobe (useFakeFFprobe): it runs the ffprobe at the
	// path given with its arguments, its standard streams and its exit status, but when its
	// arguments ask for the first packet of a stream (packet=pts_time,pos,flags), where it prints the text of
	// fakeFFmpegStderrEnv on its standard error and exits with status 3: an ffprobe failing to
	// list the first packet of a stream it probed.
	fakeFFprobeNoPacketFlags = "ffprobe-no-packet-flags"
	// fakeFFmpegCopyFails runs the ffmpeg at the path given with its arguments, its standard streams
	// and its exit status, but when its arguments copy a stream into Matroska on its standard output
	// (the stream copy of CountFramesConfig.CopiedIntoMatroska), where it prints the text of fakeFFmpegStderrEnv
	// on its standard error and exits with status 3 once that ffmpeg has ended with status 0: a copy
	// failing after it wrote its whole stream, which the count read to its end.
	fakeFFmpegCopyFails = "copy-fails"
	// fakeFFmpegPeak runs the ffmpeg at the path given with its arguments, its standard streams and its
	// exit status, and adds a line to the file of fakeFFmpegPeaksEnv: its largest resident memory, in kB
	// (peakMemory).
	fakeFFmpegPeak = "peak"
	// fakeFFmpegTracksFail does the same without that line, but when its arguments are those of the read
	// of the tracks of an original before its remux (their packet of silence), where it exits with
	// status 3.
	fakeFFmpegTracksFail = "tracks-fail"
	// fakeFFmpegMuxerKilled does the same, but when its arguments write Matroska to the null device (the
	// check of the audio of an original before its remux), where it kills itself.
	fakeFFmpegMuxerKilled = "muxer-killed"
	// fakeFFprobeNoWhole stands in for ffprobe (useFakeFFprobe): it does the same, but when its
	// arguments are those of a probe of the whole file, where it exits with status 3.
	fakeFFprobeNoWhole = "ffprobe-no-whole"
	// fakeFFprobeNoCount does the same when they ask for the packets to be counted.
	fakeFFprobeNoCount = "ffprobe-no-count"
	// fakeFFprobePriority stands in for ffprobe: it waits as fakeFFmpegPriority does, and prints the
	// level its process is at as the name of the format of a report.
	fakeFFprobePriority = "ffprobe-priority"
	// fakeFFmpegD3D12VA stands in for the ffmpeg and the ffprobe of the hevc_d3d12va probe (runFakeD3D12VA).
	fakeFFmpegD3D12VA = "d3d12va"
	// fakeFFmpegTrial stands in for the ffmpeg and the ffprobe of EncodeTrial (runFakeTrial).
	fakeFFmpegTrial = "trial"
)

// The files of fakeFFmpegPasses in its directory, and the frames it reports.
const (
	fakePassesGraphs  = "graphs.log"
	fakePassesScores  = "scores.json"
	fakePassesBanding = "banding.json"
	fakePassesFrames  = 3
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
	case fakeFFmpegD3D12VA:
		return runFakeD3D12VA(path, args)
	case fakeFFmpegTrial:
		return runFakeTrial(path, args)
	case fakeFFmpegMark:
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 1
	case fakeFFmpegReport:
		var logPath string
		for _, arg := range args {
			if found := fakeVMAFLogPath(arg); found != "" {
				logPath = found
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
	case fakeFFmpegFail:
		fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
		if path != "" {
			text, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			_, _ = os.Stderr.Write(text)
		}
		return 234
	case fakeFFmpegPasses:
		var graph string
		for i, arg := range args {
			if arg == "-filter_complex" && i+1 < len(args) {
				graph = args[i+1]
			}
		}
		report := fakePassesScores
		if strings.Contains(graph, "libvmaf=model=:") {
			report = fakePassesBanding
		}
		logPath := fakeVMAFLogPath(graph)
		graphs, err := os.OpenFile(filepath.Join(path, fakePassesGraphs), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = fmt.Fprintln(graphs, graph)
			if closeErr := graphs.Close(); err == nil {
				err = closeErr
			}
		}
		var content []byte
		if err == nil {
			content, err = os.ReadFile(filepath.Join(path, report))
		}
		if err == nil {
			err = os.WriteFile(logPath, content, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 9
		}
		for frame := 1; frame <= fakePassesFrames; frame++ {
			state := "continue"
			if frame == fakePassesFrames {
				state = "end"
			}
			fmt.Printf("frame=%d\nprogress=%s\n", frame, state)
		}
		return 0
	case fakeFFmpegLock:
		if slices.Contains(args, "-print_format") {
			fmt.Print(`{"frames": [{"key_frame": 1}]}`)
			return 0
		}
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
	case fakeFFmpegOutput, fakeFFmpegOutputHold, fakeFFmpegOutputFail:
		output, err := os.ReadFile(path)
		if err == nil {
			_, err = os.Stdout.Write(output)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		switch fake {
		case fakeFFmpegOutput:
			fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
		case fakeFFmpegOutputHold:
			time.Sleep(60 * time.Second)
		case fakeFFmpegOutputFail:
			fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
			if file := os.Getenv(fakeFFmpegStderrFileEnv); file != "" {
				text, err := os.ReadFile(file)
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 2
				}
				_, _ = os.Stderr.Write(text)
			}
			return 3
		}
		return 0
	case fakeFFprobeNoPacketFlags:
		if slices.Contains(args, "packet=pts_time,pos,flags") {
			fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
			return 3
		}
		cmd := exec.Command(path, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode()
			}
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case fakeFFmpegCopyFails:
		cmd := exec.Command(path, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode()
			}
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if slices.Contains(args, "copy") && slices.Contains(args, "matroska") && slices.Contains(args, "pipe:1") {
			fmt.Fprint(os.Stderr, os.Getenv(fakeFFmpegStderrEnv))
			return 3
		}
		return 0
	case fakeFFmpegPeak, fakeFFmpegTracksFail, fakeFFmpegMuxerKilled, fakeFFprobeNoWhole, fakeFFprobeNoCount:
		switch {
		case fake == fakeFFmpegTracksFail && slices.Contains(args, "anullsrc=r=8000:cl=mono:d=0.01"),
			fake == fakeFFprobeNoWhole && slices.Contains(args, "1T"),
			fake == fakeFFprobeNoCount && slices.Contains(args, "-count_packets"):
			return 3
		case fake == fakeFFmpegMuxerKilled && slices.Contains(args, "matroska") && slices.Contains(args, os.DevNull):
			if self, err := os.FindProcess(os.Getpid()); err == nil && self.Kill() == nil {
				time.Sleep(time.Minute)
			}
			return 2
		}
		cmd := exec.Command(path, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		err := cmd.Run()
		if cmd.ProcessState == nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if fake == fakeFFmpegPeak {
			peaks, err := os.OpenFile(os.Getenv(fakeFFmpegPeaksEnv), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err == nil {
				_, err = fmt.Fprintln(peaks, peakMemory(cmd.ProcessState))
				err = errors.Join(err, peaks.Close())
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
		return cmd.ProcessState.ExitCode()
	case fakeFFmpegPriority, fakeFFprobePriority:
		var priority processpriority.ProcessPriority
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var err error
			if priority, _, err = processpriority.Get(os.Getpid()); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			if priority == ProcessPriority || time.Now().After(deadline) {
				break
			}
		}
		if fake == fakeFFprobePriority {
			fmt.Printf(`{"format": {"format_name": %q, "duration": "1", "size": "1", "bit_rate": "1"}}`, priority.String())
			return 0
		}
		fmt.Print(priority.String())
		return 0
	}
	fmt.Fprintf(os.Stderr, "no fake ffmpeg named %q\n", fake)
	return 2
}

// fakeVMAFLogPath returns the log_path of the libvmaf filter of an argument, unescaped, empty when
// the argument holds none.
func fakeVMAFLogPath(arg string) string {
	if _, after, found := strings.Cut(arg, "log_path="); found {
		if i := strings.LastIndex(after, ":n_threads="); i >= 0 {
			return vmafPathUnescaper.Replace(after[:i])
		}
	}
	return ""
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

// useFakeFrames makes FFProbeBinary a fake whose every run writes the JSON given, for the rest of the test: frames, for
// an input that is no file and of which nothing is known but them, ffprobe telling no stream.
func useFakeFrames(t *testing.T, json string) {
	t.Helper()
	frames := filepath.Join(t.TempDir(), "frames.json")
	if err := os.WriteFile(frames, []byte(json), 0o644); err != nil {
		t.Fatal(err)
	}
	ffmpegBinary, ffprobeBinary := FFMPEGBinary, FFProbeBinary
	useFakeFFmpeg(t, fakeFFmpegOutput, frames)
	FFMPEGBinary, FFProbeBinary = ffmpegBinary, FFMPEGBinary
	t.Cleanup(func() { FFProbeBinary = ffprobeBinary })
}

// useFakeFFprobe makes FFProbeBinary the fake named, for the rest of the test, given the path of
// the real ffprobe, looked up in the PATH as FFProbeBinary is; the test is skipped without one.
func useFakeFFprobe(t *testing.T, fake string) {
	t.Helper()
	real, err := exec.LookPath(FFProbeBinary)
	if err != nil {
		t.Skipf("%s not found: %s", FFProbeBinary, err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = binary })
	FFProbeBinary = executable
	t.Setenv(fakeFFmpegEnv, fake)
	t.Setenv(fakeFFmpegPathEnv, real)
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
