package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"hash/fnv"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/transnetv2"
	"github.com/hekmon/sptenc/transnetv2/cores"
)

// windowHashScorer stands for the network where the bits matter: its output at each position of
// the window is a hash of the whole window mixed with the position, so a frame read at a wrong
// offset, a window more or less, or a probability of another position changes what is kept.
func windowHashScorer(window []byte) []float32 {
	h := fnv.New64a()
	_, _ = h.Write(window)
	base := h.Sum64()
	out := make([]float32, transnetv2.Window)
	for j := range out {
		x := base ^ uint64(j+1)*0x9e3779b97f4a7c15
		x ^= x >> 31
		x *= 0xbf58476d1ce4e5b9
		x ^= x >> 29
		out[j] = float32(x>>40) / (1 << 24) // 24 bits: exact in a float32
	}
	return out
}

// testFrames returns n frames of a test source, each different from every other, and of a
// brightness of its own (brightnessScorer gives each frame another probability).
func testFrames(n int) []byte {
	frames := make([]byte, n*transnetv2.FrameSize)
	for i := range n {
		frame := frames[i*transnetv2.FrameSize : (i+1)*transnetv2.FrameSize]
		binary.LittleEndian.PutUint32(frame, uint32(i))
		for j := 4; j < len(frame); j++ {
			frame[j] = byte(i*7 + j*13)
		}
		frame[4] = byte(i % 251) // the brightness varies with the frame
	}
	return frames
}

// inProcessProbabilities returns what transnetv2.Detect returns in this process for frames,
// written whole, with scorer.
func inProcessProbabilities(t *testing.T, frames []byte, scorer transnetv2.Scorer) ([]float32, error) {
	t.Helper()
	return transnetv2.Detect(t.Context(), transnetv2.DetectConfig{Scorer: scorer,
		Feed: func(ctx context.Context, w io.Writer) (int, error) {
			if len(frames) > 0 {
				if _, err := w.Write(frames); err != nil {
					return 0, err
				}
			}
			return len(frames) / transnetv2.FrameSize, nil
		}})
}

// probabilityStream returns the bytes of the probability stream of probabilities: each float32 as
// its 4 bytes of IEEE 754 in little-endian order.
func probabilityStream(probabilities []float32) []byte {
	var stream []byte
	for _, p := range probabilities {
		stream = binary.LittleEndian.AppendUint32(stream, math.Float32bits(p))
	}
	return stream
}

// testEndMark stands for the end mark runNetworkInChild draws: the child loop takes the last
// endMarkSize bytes of its input as the end mark whatever they are.
var testEndMark = []byte("the end, 16 byte")

// withMark returns frames followed by testEndMark, in a slice of its own.
func withMark(frames []byte) []byte {
	return append(append([]byte(nil), frames...), testEndMark...)
}

// readSizes are the reads the input of the child loop is given in: 1 byte, 1,000 bytes, and as
// many as the loop asks for.
var readSizes = []struct {
	name   string
	reader func(data []byte) io.Reader
}{
	{"1 byte", func(data []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(data)) }},
	{"1,000 bytes", func(data []byte) io.Reader { return &chunkReader{data: data, size: 1000} }},
	{"whole", func(data []byte) io.Reader { return bytes.NewReader(data) }},
}

// chunkReader gives its data in reads of size bytes at most.
type chunkReader struct {
	data []byte
	size int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), r.size)], r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestChildProbabilities: for inputs of 1 to 1,000 frames around the windows' boundaries followed
// by an end mark, given in reads of 1 byte, of 1,000 bytes or whole, the child loop writes exactly
// the probability stream of what transnetv2.Detect returns in this process for those frames with
// the same scorer, then the end mark, and returns nil.
func TestChildProbabilities(t *testing.T) {
	for _, n := range []int{1, 2, 49, 50, 51, 99, 100, 101, 150, 250, 1000} {
		frames := testFrames(n)
		want, err := inProcessProbabilities(t, frames, windowHashScorer)
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range readSizes {
			var out bytes.Buffer
			if err := childProbabilities(t.Context(), size.reader(withMark(frames)), &out, io.Discard, windowHashScorer, 0); err != nil {
				t.Fatalf("%d frames in reads of %s: %s", n, size.name, err)
			}
			if !bytes.Equal(out.Bytes(), withMark(probabilityStream(want))) {
				t.Errorf("%d frames in reads of %s: %d bytes written, not bit for bit the %d of the probabilities in this process and the end mark",
					n, size.name, out.Len(), 4*len(want)+endMarkSize)
			}
		}
	}
}

// TestChildWritesEachWindow: when the scorer is called for window k, the probabilities of every
// window before it have been written (the writer's Write returned for them).
func TestChildWritesEachWindow(t *testing.T) {
	const n = 1000
	frames := testFrames(n)
	want, err := inProcessProbabilities(t, frames, windowHashScorer)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	calls := 0
	scorer := func(window []byte) []float32 {
		if before := probabilityStream(want[:min(50*calls, n)]); !bytes.Equal(out.Bytes(), before) {
			t.Errorf("window %d scored with %d bytes written, the %d of the windows before it expected", calls, out.Len(), len(before))
		}
		calls++
		return windowHashScorer(window)
	}
	if err := childProbabilities(t.Context(), bytes.NewReader(withMark(frames)), &out, io.Discard, scorer, 0); err != nil {
		t.Fatal(err)
	}
	if calls != (n+49)/50 {
		t.Errorf("%d windows scored, %d expected", calls, (n+49)/50)
	}
}

// failingWriter fails every Write with err.
type failingWriter struct{ err error }

func (w failingWriter) Write(p []byte) (int, error) { return 0, w.err }

// TestChildFailures: the child loop fails on what transnetv2.Detect fails on, and on a failed
// write, scoring no window after the one in progress.
func TestChildFailures(t *testing.T) {
	t.Run("partial frame", func(t *testing.T) {
		frames := testFrames(120)
		err := childProbabilities(t.Context(), bytes.NewReader(withMark(append(frames, 1, 2, 3, 4, 5))), io.Discard, io.Discard, windowHashScorer, 0)
		if want := "wrote 466565 bytes"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("expected an error naming the bytes (%q), got %v", want, err)
		}
	})
	frames := testFrames(1000)
	t.Run("failed write", func(t *testing.T) {
		errWrite := errors.New("the parent is gone")
		for _, size := range readSizes {
			calls := 0
			scorer := func(window []byte) []float32 {
				calls++
				return windowHashScorer(window)
			}
			err := childProbabilities(t.Context(), size.reader(withMark(frames)), failingWriter{errWrite}, io.Discard, scorer, 0)
			if !errors.Is(err, errWrite) {
				t.Errorf("reads of %s: expected the writer's error, got %v", size.name, err)
			}
			if calls != 1 {
				t.Errorf("reads of %s: the scorer was called %d times, once expected", size.name, calls)
			}
		}
	})
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		scorer := func(window []byte) []float32 {
			calls++
			cancel()
			return windowHashScorer(window)
		}
		err := childProbabilities(ctx, bytes.NewReader(withMark(frames)), io.Discard, io.Discard, scorer, 0)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected the cancellation, got %v", err)
		}
		if calls != 1 {
			t.Errorf("the scorer was called %d times, once expected", calls)
		}
	})
	t.Run("no frame", func(t *testing.T) {
		want, wantErr := inProcessProbabilities(t, nil, windowHashScorer)
		var out bytes.Buffer
		err := childProbabilities(t.Context(), bytes.NewReader(withMark(nil)), &out, io.Discard, windowHashScorer, 0)
		if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
			t.Errorf("expected %v, as in this process, got %v", wantErr, err)
		}
		wantOut := probabilityStream(want)
		if wantErr == nil {
			wantOut = withMark(wantOut) // the end mark only after a success
		}
		if !bytes.Equal(out.Bytes(), wantOut) {
			t.Errorf("%d bytes written, %d expected from this process", out.Len(), len(wantOut))
		}
	})
}

// roomWriter accepts room bytes, then fails every Write with err.
type roomWriter struct {
	bytes.Buffer
	room int
	err  error
}

func (w *roomWriter) Write(p []byte) (int, error) {
	if w.Len()+len(p) > w.room {
		return 0, w.err
	}
	return w.Buffer.Write(p)
}

// TestChildEndMark: the child loop takes the last endMarkSize bytes of its input as the end mark,
// whatever they are, and writes them back once, last, after every probability: 16 random bytes
// after 130 frames, given in reads of 1 byte, of 1,000 bytes or whole (the mark then split across
// reads, or not), come back after the probabilities of Detect in this process for the frames
// alone. It fails, writing no end mark, on an input of fewer than endMarkSize bytes (0, 1 and 15:
// nothing written), on frames without an end mark (the bytes before the last 16 are not whole
// frames: at most the probabilities of the windows scored before the end, whole float32 values),
// when Detect fails (Threads -1, refused before any frame; a cancel during the first window: its
// probabilities alone), and when the end mark can not be written, the error wrapping the writer's.
func TestChildEndMark(t *testing.T) {
	frames := testFrames(130)
	want, err := inProcessProbabilities(t, frames, windowHashScorer)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("any bytes written back last", func(t *testing.T) {
		mark := make([]byte, endMarkSize)
		_, _ = rand.Read(mark)
		input := append(append([]byte(nil), frames...), mark...)
		for _, size := range readSizes {
			var out bytes.Buffer
			if err := childProbabilities(t.Context(), size.reader(input), &out, io.Discard, windowHashScorer, 0); err != nil {
				t.Fatalf("reads of %s: %s", size.name, err)
			}
			if wantOut := append(probabilityStream(want), mark...); !bytes.Equal(out.Bytes(), wantOut) {
				t.Errorf("reads of %s: %d bytes written, not the %d of the probabilities then the end mark", size.name, out.Len(), len(wantOut))
			}
		}
	})
	t.Run("short of an end mark", func(t *testing.T) {
		for _, n := range []int{0, 1, endMarkSize - 1} {
			var out bytes.Buffer
			err := childProbabilities(t.Context(), bytes.NewReader(testEndMark[:n]), &out, io.Discard, windowHashScorer, 0)
			if want := "without the 16 bytes of its end mark"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%d bytes: expected %q, got %v", n, want, err)
			}
			if out.Len() != 0 {
				t.Errorf("%d bytes: %d bytes written", n, out.Len())
			}
		}
	})
	t.Run("frames without an end mark", func(t *testing.T) {
		for _, size := range readSizes {
			var out bytes.Buffer
			err := childProbabilities(t.Context(), size.reader(frames), &out, io.Discard, windowHashScorer, 0)
			if err == nil {
				t.Errorf("reads of %s: no error", size.name)
			}
			if out.Len()%4 != 0 || !bytes.HasPrefix(probabilityStream(want), out.Bytes()) {
				t.Errorf("reads of %s: %d bytes written, not probabilities of Detect alone", size.name, out.Len())
			}
		}
	})
	t.Run("Detect failing", func(t *testing.T) {
		var out bytes.Buffer
		if err := childProbabilities(t.Context(), bytes.NewReader(withMark(frames)), &out, io.Discard, windowHashScorer, -1); err == nil {
			t.Error("Threads -1: no error")
		}
		if out.Len() != 0 {
			t.Errorf("Threads -1: %d bytes written", out.Len())
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		out.Reset()
		scorer := func(window []byte) []float32 {
			cancel()
			return windowHashScorer(window)
		}
		if err := childProbabilities(ctx, bytes.NewReader(withMark(frames)), &out, io.Discard, scorer, 0); !errors.Is(err, context.Canceled) {
			t.Errorf("cancel: expected the cancellation, got %v", err)
		}
		if !bytes.Equal(out.Bytes(), probabilityStream(want[:50])) {
			t.Errorf("cancel: %d bytes written, not the %d of the first window alone", out.Len(), 4*50)
		}
	})
	t.Run("end mark not written", func(t *testing.T) {
		errWrite := errors.New("the parent is gone")
		out := &roomWriter{room: 4 * len(want), err: errWrite}
		err := childProbabilities(t.Context(), bytes.NewReader(withMark(frames)), out, io.Discard, windowHashScorer, 0)
		if !errors.Is(err, errWrite) || !strings.Contains(err.Error(), "writing the end mark") {
			t.Errorf("expected the writer's error on the end mark, got %v", err)
		}
	})
}

// withoutMarkers returns the environment of the test without any variable of the markers of the
// test binary (SPTENC_TEST_…).
func withoutMarkers() (env []string) {
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "SPTENC_TEST_") {
			env = append(env, variable)
		}
	}
	return
}

// runChildCommand runs the test binary as the child command, with args after the command's name,
// env as its environment, its standard input a pipe kept open until it ended, and returns its
// standard output, its standard error and the error of its run. It fails the test when the child
// does not end within 30 seconds by itself.
func runChildCommand(t *testing.T, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := childprocess.CommandContext(ctx, executable, append([]string{probabilitiesCommandName}, args...)...)
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	stdin, pipeErr := cmd.StdinPipe()
	if pipeErr != nil {
		t.Fatal(pipeErr)
	}
	defer stdin.Close()
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%v: did not end within 30 s, its standard input open", args)
	}
	return outBuf.String(), errBuf.String(), err
}

// TestChildRefusesAnotherIdentity: run for real with a wrong identity, none, or two arguments, the
// child command fails at once (its standard input still open, nothing read), writes nothing to its
// standard output, and says on its standard error that the executable is not the one that
// started the detection.
func TestChildRefusesAnotherIdentity(t *testing.T) {
	for _, args := range [][]string{{"another version|another SHA-256"}, {}, {processIdentity(), processIdentity()}} {
		stdout, stderr, err := runChildCommand(t, os.Environ(), args...)
		if exitErr := (*exec.ExitError)(nil); !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
			t.Errorf("%q: expected a status other than 0, got %v", args, err)
		}
		if stdout != "" {
			t.Errorf("%q: %d bytes on the standard output", args, len(stdout))
		}
		if !strings.Contains(stderr, "the sptenc executable is not the one that started the detection") {
			t.Errorf("%q: the refusal is missing from the standard error:\n%s", args, stderr)
		}
	}
}

// TestChildRunsTheCommandNotTheTests: the test binary run as the child command, without any marker
// in its environment, runs the command (it refuses a wrong identity) and not its tests: none of
// their output.
func TestChildRunsTheCommandNotTheTests(t *testing.T) {
	stdout, stderr, err := runChildCommand(t, withoutMarkers(), "another version|another SHA-256")
	if err == nil || !strings.Contains(stderr, "the sptenc executable is not the one that started the detection") {
		t.Errorf("expected the refusal of the command, got %v:\n%s%s", err, stdout, stderr)
	}
	for _, testOutput := range []string{"PASS", "FAIL", "=== RUN", "--- ", "testing: "} {
		if strings.Contains(stdout+stderr, testOutput) {
			t.Errorf("the tests ran (%q in the output):\n%s%s", testOutput, stdout, stderr)
		}
	}
}

// TestChildGivesTheNetworksBits: the child command run for real, as runNetworkInChild starts it,
// the network included, given the frames of the committed fixture of transnetv2, writes the
// probability stream of what transnetv2.Detect returns for them in this process with the network,
// bit for bit, then the end mark written after the frames, and nothing else, and ends with status 0.
func TestChildGivesTheNetworksBits(t *testing.T) {
	fixture, err := os.ReadFile("../../transnetv2/testdata/fixture.rgb")
	if err != nil {
		t.Fatal(err)
	}
	want, err := inProcessProbabilities(t, fixture, nil)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := childprocess.CommandContext(t.Context(), executable, probabilitiesCommandName, processIdentity())
	cmd.Env = withoutMarkers()
	cmd.Stdin = bytes.NewReader(withMark(fixture))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s\n%s", err, stderr.String())
	}
	if !bytes.Equal(stdout, withMark(probabilityStream(want))) {
		t.Errorf("%d bytes on the standard output, not the %d of the network's probabilities in this process and the end mark",
			len(stdout), 4*len(want)+endMarkSize)
	}
}

// TestNetworkThreads: the child gives the network 0, its GOMAXPROCS, when GOMAXPROCS is set as Go's
// runtime takes it or when the physical cores could not be counted, and the physical cores
// otherwise, lowered to transnetv2.MaxThreads.
func TestNetworkThreads(t *testing.T) {
	errCount := errors.New("no /sys")
	for _, tc := range []struct {
		gomaxprocs string
		physical   int
		err        error
		want       int
	}{
		{"", 16, nil, 16},
		{"16", 16, nil, 0},
		{"+4", 16, nil, 0},
		{"0", 16, nil, 16},
		{"-2", 16, nil, 16},
		{"abc", 16, nil, 16},
		{" 4", 16, nil, 16},
		{"4 ", 16, nil, 16},
		{"99999999999", 16, nil, 16},
		{"", 0, errCount, 0},
		{"", transnetv2.MaxThreads + 1, nil, transnetv2.MaxThreads},
		{"", transnetv2.MaxThreads, nil, transnetv2.MaxThreads},
		{"", 1, nil, 1},
	} {
		if got := networkThreads(tc.gomaxprocs, tc.physical, tc.err); got != tc.want {
			t.Errorf("GOMAXPROCS %q, physical cores %d, error %v: %d threads, %d expected", tc.gomaxprocs, tc.physical, tc.err, got, tc.want)
		}
	}
}

// TestChildGivesItsThreads: the child loop gives Detect the threads it is given: -1, with a scorer,
// is refused by Detect, naming Threads and the value, and nothing is written.
func TestChildGivesItsThreads(t *testing.T) {
	var out bytes.Buffer
	err := childProbabilities(t.Context(), bytes.NewReader(testFrames(100)), &out, io.Discard, windowHashScorer, -1)
	if err == nil || !strings.Contains(err.Error(), "Threads") || !strings.Contains(err.Error(), strconv.Itoa(-1)) {
		t.Errorf("expected Detect's refusal of Threads -1, got %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("%d bytes written", out.Len())
	}
}

// firstReadReader records, at its first Read, what its diagnostics buffer holds.
type firstReadReader struct {
	io.Reader
	diagnostics *bytes.Buffer
	read        bool
	seen        string
}

func (r *firstReadReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		r.seen = r.diagnostics.String()
	}
	return r.Reader.Read(p)
}

// TestChildSaysItsThreads: the child loop writes one line to its diagnostics, before its first
// read of the frames: the threads it is given, "thread" in the singular for 1, and its process's
// GOMAXPROCS when given 0. A failed write of the line does not stop it: the probabilities are
// still returned, and the writer given the probabilities holds nothing else.
func TestChildSaysItsThreads(t *testing.T) {
	t.Run("lines", func(t *testing.T) {
		for _, tc := range []struct {
			threads, gomaxprocs int
			want                string
		}{
			{3, 0, "TransNetV2 computes on 3 threads\n"},
			{1, 0, "TransNetV2 computes on 1 thread\n"},
			{0, 3, "TransNetV2 computes on 3 threads\n"},
			{0, 1, "TransNetV2 computes on 1 thread\n"},
		} {
			if tc.gomaxprocs > 0 {
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(tc.gomaxprocs))
			}
			for _, frames := range [][]byte{nil, testFrames(130)} {
				var diagnostics, out bytes.Buffer
				reader := &firstReadReader{Reader: bytes.NewReader(withMark(frames)), diagnostics: &diagnostics}
				if err := childProbabilities(t.Context(), reader, &out, &diagnostics, windowHashScorer, tc.threads); err != nil {
					t.Fatal(err)
				}
				if diagnostics.String() != tc.want {
					t.Errorf("threads %d, GOMAXPROCS %d, %d bytes of frames: diagnostics %q, expected %q", tc.threads, tc.gomaxprocs, len(frames), diagnostics.String(), tc.want)
				}
				if reader.seen != tc.want {
					t.Errorf("threads %d, %d bytes of frames: %q written when the frames were first read, expected %q", tc.threads, len(frames), reader.seen, tc.want)
				}
				if len(out.Bytes()) != 4*len(frames)/transnetv2.FrameSize+endMarkSize {
					t.Errorf("%d bytes of probabilities for %d bytes of frames", out.Len(), len(frames))
				}
			}
		}
	})
	t.Run("a failed write", func(t *testing.T) {
		frames := testFrames(130)
		var out bytes.Buffer
		if err := childProbabilities(t.Context(), bytes.NewReader(withMark(frames)), &out, failingWriter{errors.New("no stderr")}, windowHashScorer, 3); err != nil {
			t.Fatal(err)
		}
		want, err := inProcessProbabilities(t, frames, windowHashScorer)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Bytes(), withMark(probabilityStream(want))) {
			t.Errorf("%d bytes of probabilities and end mark, not the %d of Detect's and the mark", out.Len(), 4*len(want)+endMarkSize)
		}
	})
}

// TestChildCommandSaysItsThreads: the child command run for real, its standard input an end mark
// alone (no frame) and closed, writes on its standard error the line of the threads it gave the network exactly once,
// among any other lines (where the cores can not be counted it writes another one): the
// GOMAXPROCS of its environment when set, to 1,000 (a command ignoring the variable gives the
// physical cores of the machine lowered to the child's GOMAXPROCS, which the runtime still sets
// from the variable: the smaller of the two, which differs from 1,000 unless the machine has 1,000
// physical cores or more, whatever CPUs this process is held to; where the cores can not be
// counted, the command gives its GOMAXPROCS either way and this case tells nothing apart),
// otherwise the physical cores cores.Physical counts here, lowered to transnetv2.MaxThreads.
// Where that count is the child's GOMAXPROCS too, the second case passes whether the command uses
// the count or not.
func TestChildCommandSaysItsThreads(t *testing.T) {
	run := func(t *testing.T, env []string, want string) {
		t.Helper()
		cmd := childprocess.CommandContext(t.Context(), mustExecutable(t), probabilitiesCommandName, processIdentity())
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(testEndMark)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v\n%s", err, stderr.String())
		}
		got := 0
		for line := range strings.Lines(stderr.String()) {
			if line == want {
				got++
			}
		}
		if got != 1 {
			t.Errorf("%d lines %q on the standard error, expected one:\n%s", got, strings.TrimSuffix(want, "\n"), stderr.String())
		}
	}
	withoutGOMAXPROCS := func() (env []string) {
		for _, variable := range withoutMarkers() {
			if !strings.HasPrefix(variable, "GOMAXPROCS=") {
				env = append(env, variable)
			}
		}
		return
	}
	t.Run("GOMAXPROCS set", func(t *testing.T) {
		run(t, append(withoutGOMAXPROCS(), "GOMAXPROCS=1000"), "TransNetV2 computes on 1000 threads\n")
	})
	t.Run("GOMAXPROCS not set", func(t *testing.T) {
		// The reference is computed here, so this process must be at the runtime's default.
		if _, set := os.LookupEnv("GOMAXPROCS"); set {
			t.Skip("GOMAXPROCS is set in the environment of the test")
		}
		if cpu := flag.Lookup("test.cpu"); cpu != nil && cpu.Value.String() != "" {
			t.Skip("-cpu is set: the test's GOMAXPROCS is not the runtime's default")
		}
		physical, err := cores.Physical()
		if err != nil {
			t.Skipf("the physical cores can not be counted here: %v", err)
		}
		count := min(physical, transnetv2.MaxThreads)
		unit := "threads"
		if count == 1 {
			unit = "thread"
		}
		want := "TransNetV2 computes on " + strconv.Itoa(count) + " " + unit + "\n"
		run(t, withoutGOMAXPROCS(), want)
	})
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable
}
