package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/pipeline"
	"github.com/hekmon/sptenc/transnetv2"

	"github.com/hekmon/processpriority"
)

// childrenOfTest returns the PIDs of the processes whose parent is the test process, those ended
// and not waited for (zombies) included: pgrep lists them by their parent.
func childrenOfTest(t *testing.T) []string {
	t.Helper()
	output, err := exec.Command("pgrep", "-P", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil // none
		}
		t.Fatalf("pgrep: %s", err)
	}
	return strings.Fields(string(output))
}

// needsProcessTools skips the test without pgrep and ps.
func needsProcessTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"pgrep", "ps"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
}

// sptencGoroutines returns the stacks of the goroutines, the caller's aside, running code of sptenc
// or started by it, by their header ("goroutine N").
func sptencGoroutines() map[string]string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	stacks := make(map[string]string)
	for i, stack := range strings.Split(string(buf), "\n\n") {
		if i == 0 {
			continue // the caller, listed first
		}
		if strings.Contains(stack, "github.com/hekmon/sptenc/") {
			header, _, _ := strings.Cut(stack, " [")
			stacks[header] = stack
		}
	}
	return stacks
}

// goroutinesBefore is what nothingLeft compares with: the number of goroutines and those of sptenc.
type goroutinesBefore struct {
	count  int
	sptenc map[string]string
}

func takeGoroutines() goroutinesBefore {
	return goroutinesBefore{runtime.NumGoroutine(), sptencGoroutines()}
}

// nothingLeft fails the test when, within 1 second (polled), there are more goroutines than
// before or a goroutine of sptenc that was not there before, or when the test process has a child
// left, even ended and not waited for.
func nothingLeft(t *testing.T, name string, before goroutinesBefore) {
	t.Helper()
	left := func() (stacks []string) {
		for header, stack := range sptencGoroutines() {
			if _, there := before.sptenc[header]; !there {
				stacks = append(stacks, stack)
			}
		}
		return
	}
	for deadline := time.Now().Add(time.Second); (runtime.NumGoroutine() > before.count || len(left()) > 0) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before.count {
		t.Errorf("%s: %d goroutines left, %d before", name, n, before.count)
	}
	if stacks := left(); len(stacks) > 0 {
		t.Errorf("%s: %d goroutines of sptenc left:\n%s", name, len(stacks), strings.Join(stacks, "\n\n"))
	}
	if children := childrenOfTest(t); len(children) > 0 {
		t.Errorf("%s: processes left, child of the test: %v", name, children)
	}
}

// killChildrenOnFailure kills, once the test ended failed, the processes left as children of the
// test: a child of a run that did not return would otherwise outlive the test binary.
func killChildrenOnFailure(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, pid := range childrenOfTest(t) {
			if n, err := strconv.Atoi(pid); err == nil {
				if process, err := os.FindProcess(n); err == nil {
					_ = process.Kill()
				}
			}
		}
	})
}

// framesFeed returns a feed writing frames one per write, counting in fed the frames each write
// accepted, and calling before, when not nil, with the index of each frame before writing it.
func framesFeed(frames []byte, fed *atomic.Int64, before func(i int)) transnetv2.Feed {
	return func(ctx context.Context, w io.Writer) (int, error) {
		n := len(frames) / transnetv2.FrameSize
		for i := range n {
			if before != nil {
				before(i)
			}
			if _, err := w.Write(frames[i*transnetv2.FrameSize : (i+1)*transnetv2.FrameSize]); err != nil {
				return i, err
			}
			fed.Add(1)
		}
		return n, nil
	}
}

// testExecutable returns the test binary, the child the runner starts in the tests.
func testExecutable(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable
}

// TestRunnerReturnsTheProbabilities runs the network in the child for real, the test binary
// standing for sptenc and brightnessScorer for the network: the probabilities are bit for bit
// those transnetv2.Detect returns in this process with the same scorer, the feed is called once,
// the progress is reported by one goroutine at a time, never decreasing, ending at the number of
// frames, never after the return, and at 20,000 frames some is reported before the feed writes
// its last frame (the probabilities are read as they come: 80,000 bytes do not fit a pipe of
// 65,536). The child is gone and waited for, and no goroutine is left.
func TestRunnerReturnsTheProbabilities(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	t.Setenv(sptencBrightnessScorerEnv, "1")
	executable := testExecutable(t)
	for _, n := range []int{1, 50, 101, 1000, 20000} {
		frames := testFrames(n)
		want, err := inProcessProbabilities(t, frames, brightnessScorer)
		if err != nil {
			t.Fatal(err)
		}
		before := takeGoroutines()
		var feedCalls, reporting atomic.Int32
		var last atomic.Int64
		var returned atomic.Bool
		lastAtFeedEnd := int64(-1)
		var fed atomic.Int64
		feed := framesFeed(frames, &fed, func(i int) {
			if i == n-1 {
				lastAtFeedEnd = last.Load()
			}
		})
		config := transnetv2.DetectConfig{
			Feed: func(ctx context.Context, w io.Writer) (int, error) {
				feedCalls.Add(1)
				return feed(ctx, w)
			},
			ProgressReport: func(count int) {
				if reporting.Add(1) != 1 {
					t.Errorf("%d frames: progress reported by two goroutines at once", n)
				}
				if returned.Load() {
					t.Errorf("%d frames: progress reported after the return", n)
				}
				if previous := last.Swap(int64(count)); int64(count) < previous {
					t.Errorf("%d frames: progress reported at %d after %d", n, count, previous)
				}
				reporting.Add(-1)
			},
		}
		got, err := runNetworkInChild(t.Context(), executable, func(err error) { t.Errorf("runtime error: %s", err) }, nil, config)
		returned.Store(true)
		if err != nil {
			t.Fatalf("%d frames: %s", n, err)
		}
		if len(got) != len(want) {
			t.Fatalf("%d frames: %d probabilities, %d in this process", n, len(got), len(want))
		}
		for i := range want {
			if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
				t.Fatalf("%d frames, frame %d: %v, %v in this process", n, i, got[i], want[i])
			}
		}
		if c := feedCalls.Load(); c != 1 {
			t.Errorf("%d frames: the feed was called %d times", n, c)
		}
		if l := last.Load(); l != int64(n) {
			t.Errorf("%d frames: the last progress reported is %d", n, l)
		}
		if n == 20000 && lastAtFeedEnd <= 0 {
			t.Errorf("%d frames: no progress reported before the feed wrote its last frame (%d)", n, lastAtFeedEnd)
		}
		nothingLeft(t, fmt.Sprintf("%d frames", n), before)
	}
}

// TestRunnerEndMark: the runner writes an end mark of endMarkSize bytes after the last frame, the
// child of the test writing back the last endMarkSize bytes of its input after its probabilities
// (and showing them on its standard error, given to debug): two runs of 101 frames return the
// probabilities of transnetv2.Detect in this process, the last progress reported is the number of
// frames (the end mark is neither taken as probabilities nor reported), and each run wrote another
// end mark, drawn for it. The child is gone and waited for, and no goroutine is left.
func TestRunnerEndMark(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	t.Setenv(sptencBrightnessScorerEnv, "1")
	t.Setenv(sptencChildFaultEnv, childFaultShowMark)
	const n = 101
	frames := testFrames(n)
	want, err := inProcessProbabilities(t, frames, brightnessScorer)
	if err != nil {
		t.Fatal(err)
	}
	var marks []string
	for run := range 2 {
		before := takeGoroutines()
		var fed atomic.Int64
		var last atomic.Int64
		var shown []string
		debug := func(msg string) {
			if _, mark, found := strings.Cut(msg, childShowMarkPrefix); found {
				shown = append(shown, mark)
			}
		}
		got, err := runNetworkInChild(t.Context(), testExecutable(t), func(err error) { t.Errorf("runtime error: %s", err) }, debug,
			transnetv2.DetectConfig{Feed: framesFeed(frames, &fed, nil), ProgressReport: func(count int) { last.Store(int64(count)) }})
		if err != nil {
			t.Fatalf("run %d: %s", run, err)
		}
		if len(got) != len(want) {
			t.Fatalf("run %d: %d probabilities, %d in this process", run, len(got), len(want))
		}
		for i := range want {
			if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
				t.Fatalf("run %d, frame %d: %v, %v in this process", run, i, got[i], want[i])
			}
		}
		if l := last.Load(); l != n {
			t.Errorf("run %d: the last progress reported is %d, %d frames", run, l, n)
		}
		if len(shown) != 1 || len(shown[0]) != 2*endMarkSize {
			t.Fatalf("run %d: expected one end mark of %d bytes shown by the child, got %q", run, endMarkSize, shown)
		}
		marks = append(marks, shown[0])
		nothingLeft(t, fmt.Sprintf("run %d", run), before)
	}
	if marks[0] == marks[1] {
		t.Errorf("both runs wrote the end mark %s", marks[0])
	}
}

// TestRunnerCancelKillsTheChild: with a child whose scorer never returns from its first window,
// the feed goes on: at least 75 frames read by the child for its window and the queue of the relay
// full of frames are accepted. The child runs at the idle level, as ffmpeg and mkvpropedit are
// asked to. Then a cancel ends the run at once, the window never returning: the error is the
// cancellation, the feed has returned, the child is gone and waited for, and no goroutine is left.
func TestRunnerCancelKillsTheChild(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	if ffmpeg.ProcessPriority != processpriority.Idle || mkvtoolnix.ProcessPriority != processpriority.Idle {
		t.Errorf("ffmpeg and mkvpropedit are asked for %v and %v, not the idle level", ffmpeg.ProcessPriority, mkvtoolnix.ProcessPriority)
	}
	t.Setenv(sptencBlockingScorerEnv, "1")
	before := takeGoroutines()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var fed atomic.Int64
	var feedReturned atomic.Bool
	feed := framesFeed(testFrames(5000), &fed, nil)
	done := make(chan error, 1)
	go func() {
		_, err := runNetworkInChild(ctx, testExecutable(t), func(err error) { t.Errorf("runtime error: %s", err) }, nil,
			transnetv2.DetectConfig{Feed: func(ctx context.Context, w io.Writer) (int, error) {
				defer feedReturned.Store(true)
				return feed(ctx, w)
			}})
		done <- err
	}()
	// 75 frames read by the child for its first window, and the 269 whole frames of a queue of 1 MiB
	const want = 75 + (1<<20)/transnetv2.FrameSize
	for deadline := time.Now().Add(30 * time.Second); fed.Load() < want; {
		select {
		case err := <-done:
			t.Fatalf("the run ended with %d frames accepted: %v", fed.Load(), err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d frames accepted within 30 s, %d expected", fed.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if feedReturned.Load() {
		t.Error("the feed returned while the child was scoring its first window")
	}
	children := childrenOfTest(t)
	if len(children) != 1 {
		t.Fatalf("expected the child alone as a child of the test, got %v", children)
	}
	pid, err := strconv.Atoi(children[0])
	if err != nil {
		t.Fatal(err)
	}
	if priority, raw, err := processpriority.Get(pid); err != nil || priority != processpriority.Idle {
		t.Errorf("the child runs at %v (%d), not the idle level (%v)", priority, raw, err)
	}
	cancel()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not return within 10 s of the cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected the cancellation, got %v", err)
	}
	if !feedReturned.Load() {
		t.Error("the run returned before the feed")
	}
	if output, err := exec.Command("ps", "-o", "stat=", "-p", children[0]).Output(); err == nil {
		t.Errorf("the child %s is still there (state %s)", children[0], strings.TrimSpace(string(output)))
	}
	nothingLeft(t, "cancel", before)
}

// TestDetectScenesCancelKillsTheChild cancels a detection of liveDetectScenes' kind for real,
// pipeline.DetectScenesTransNetV2 given the runner, ffmpeg decoding a clip and the child scoring
// its first window for ever, once the feed reported frames: it ends with the cancellation within
// 10 seconds, ffmpeg and the child gone and waited for, no goroutine left. Skipped without ffmpeg,
// pgrep or ps.
func TestDetectScenesCancelKillsTheChild(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc=size=64x36:rate=24:duration=100", "-pix_fmt", "yuv420p", "-c:v", "ffv1", clip).CombinedOutput(); err != nil {
		t.Fatalf("can not make the clip: %s\n%s", err, output)
	}
	// every frame written reported: the report is then sure to come before the feed is held back
	period := ffmpeg.StatsPeriod
	ffmpeg.StatsPeriod = 0
	t.Cleanup(func() { ffmpeg.StatsPeriod = period })
	t.Setenv(sptencBlockingScorerEnv, "1")
	before := takeGoroutines()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reported := make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		_, err := pipeline.DetectScenesTransNetV2(ctx, pipeline.TransNetV2ScenesConfig{Path: clip, Threshold: 0.5, FrameRate: "24",
			RunNetwork:      childNetworkRunner(testExecutable(t), func(err error) { t.Errorf("runtime error: %s", err) }, nil),
			RuntimeError:    func(err error) { t.Errorf("runtime error: %s", err) },
			FramesFedReport: func(int) { once.Do(func() { close(reported) }) }})
		done <- err
	}()
	select {
	case <-reported:
	case err := <-done:
		t.Fatalf("the detection ended before any frame was reported: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("no frame reported within 30 s")
	}
	output, err := exec.Command("pgrep", "-f", clip).Output()
	if err != nil {
		t.Fatalf("no ffmpeg process found once frames were reported: %s", err)
	}
	pids := append(strings.Fields(string(output)), childrenOfTest(t)...)
	cancel()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the detection did not return within 10 s of the cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected the cancellation, got %v", err)
	}
	for _, pid := range pids {
		if output, err := exec.Command("ps", "-o", "stat=", "-p", pid).Output(); err == nil {
			t.Errorf("the process %s is still there (state %s)", pid, strings.TrimSpace(string(output)))
		}
	}
	nothingLeft(t, "cancel", before)
}

// TestRunnerFailures: the runner fails safe in each case below, with the cause expected: no
// probabilities, the child gone and waited for, no goroutine left, the feed called or not.
func TestRunnerFailures(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	executable := testExecutable(t)
	errFeed := errors.New("the decoder is gone")
	errOwn := errors.New("the feed failed by itself")
	frames := testFrames(1000)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		name       string
		env        []string
		ctx        context.Context
		executable string
		config     func(feed transnetv2.Feed) transnetv2.DetectConfig
		feed       transnetv2.Feed
		check      func(err error) bool
		want       string
		fed        bool
	}{
		{name: "status 3", env: []string{sptencChildFaultEnv + "=" + childFaultExit3}, fed: true,
			check: func(err error) bool {
				var exitErr *exec.ExitError
				return errors.As(err, &exitErr) && exitErr.ExitCode() == 3 && strings.Contains(err.Error(), childFaultLine)
			}, want: childFaultLine},
		{name: "status 0 early", env: []string{sptencChildFaultEnv + "=" + childFaultExit0}, fed: true,
			want: "the TransNetV2 process ended before the end of the frames"},
		{name: "3 bytes too many", env: []string{sptencChildFaultEnv + "=" + childFaultExtraBytes, sptencBrightnessScorerEnv + "=1"}, fed: true,
			want: "the TransNetV2 process wrote 1000 probabilities and 3 bytes more for 1000 frames fed"},
		{name: "one probability short", env: []string{sptencChildFaultEnv + "=" + childFaultOneShort, sptencBrightnessScorerEnv + "=1"}, fed: true,
			want: "the TransNetV2 process wrote 999 probabilities and 0 bytes more for 1000 frames fed"},
		{name: "feed failure", env: []string{sptencBrightnessScorerEnv + "=1"}, fed: true,
			feed: func(ctx context.Context, w io.Writer) (int, error) {
				if _, err := w.Write(frames[:120*transnetv2.FrameSize]); err != nil {
					return 0, err
				}
				return 120, errFeed
			},
			check: func(err error) bool { return errors.Is(err, errFeed) }, want: "frames feed failed after 120 frames"},
		{name: "status 0 early, then the feed failing by itself", env: []string{sptencChildFaultEnv + "=" + childFaultExit0}, fed: true,
			feed: func(ctx context.Context, w io.Writer) (int, error) {
				for i := 0; ; i++ {
					if _, err := w.Write(frames[(i%1000)*transnetv2.FrameSize : (i%1000+1)*transnetv2.FrameSize]); err != nil {
						return i, errOwn
					}
				}
			},
			check: func(err error) bool { return !errors.Is(err, errOwn) },
			want:  "the TransNetV2 process ended before the end of the frames"},
		{name: "context done before the call", env: []string{sptencBrightnessScorerEnv + "=1"}, ctx: cancelled,
			check: func(err error) bool { return errors.Is(err, context.Canceled) }, want: "interrupted"},
		{name: "a scorer given", config: func(feed transnetv2.Feed) transnetv2.DetectConfig {
			return transnetv2.DetectConfig{Feed: feed, Scorer: brightnessScorer}
		}, want: "it takes no scorer"},
		{name: "NewProbabilities given", config: func(feed transnetv2.Feed) transnetv2.DetectConfig {
			return transnetv2.DetectConfig{Feed: feed, NewProbabilities: func([]float32) {}}
		}, want: "it takes no NewProbabilities"},
		{name: "no executable", executable: filepath.Join(t.TempDir(), "no-sptenc"),
			want: "no-sptenc"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, variable := range c.env {
				name, value, _ := strings.Cut(variable, "=")
				t.Setenv(name, value)
			}
			before := takeGoroutines()
			var fed atomic.Int64
			var feedCalled atomic.Bool
			feed := c.feed
			if feed == nil {
				feed = framesFeed(frames, &fed, nil)
			}
			counted := func(ctx context.Context, w io.Writer) (int, error) {
				feedCalled.Store(true)
				return feed(ctx, w)
			}
			config := transnetv2.DetectConfig{Feed: counted}
			if c.config != nil {
				config = c.config(counted)
			}
			ctx := c.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			path := executable
			if c.executable != "" {
				path = c.executable
			}
			probabilities, err := runNetworkInChild(ctx, path, func(err error) { t.Errorf("runtime error: %s", err) }, nil, config)
			if err == nil || probabilities != nil {
				t.Fatalf("expected a failure without probabilities, got %d probabilities and %v", len(probabilities), err)
			}
			if !strings.Contains(err.Error(), c.want) || (c.check != nil && !c.check(err)) {
				t.Errorf("expected %q, got %v", c.want, err)
			}
			if c.executable != "" && !strings.Contains(err.Error(), c.executable) {
				t.Errorf("expected the path %s in the error, got %v", c.executable, err)
			}
			if feedCalled.Load() != c.fed {
				t.Errorf("the feed called: %t, expected %t", feedCalled.Load(), c.fed)
			}
			nothingLeft(t, c.name, before)
		})
	}
}

// TestSplitFailsWithItsChild: split --list-scenes run for real, its child ending with status 3 and a
// line on its standard error: split fails, the line in its error, and prints no scene.
func TestSplitFailsWithItsChild(t *testing.T) {
	clip := cutsClip(t, 24, map[int]byte{11: 255})
	log, err := runSptenc(t, []string{sptencChildFaultEnv + "=" + childFaultExit3}, "split", "--"+listScenesFlagName, clip)
	if err == nil {
		t.Fatalf("split succeeded with a failing child:\n%s", log)
	}
	if !strings.Contains(log, "exit status 3") || !strings.Contains(log, childFaultLine) {
		t.Errorf("expected the status and the line of the child in the error:\n%s", log)
	}
	for _, scenes := range []string{"Detected ", "Frame", "No scene boundaries"} {
		if strings.Contains(log, scenes) {
			t.Errorf("scenes printed (%q):\n%s", scenes, log)
		}
	}
}
