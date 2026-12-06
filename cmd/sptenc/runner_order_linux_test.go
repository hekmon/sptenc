package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/transnetv2"

	"golang.org/x/sys/unix"
)

// waitExitedNotReaped blocks until the process pid has ended, without reaping it (waitid with
// WNOWAIT): cmd.Wait still reaps it afterwards, and until then the runner has not learned of the
// end.
func waitExitedNotReaped(t *testing.T, pid int) {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, unix.EINTR) {
			continue // a signal interrupted the wait, not the child's end
		}
		if err != nil {
			t.Errorf("waitid: %s", err)
		}
		return
	}
}

// TestRunnerCauseOrder: the cause the runner returns is the same whichever of its goroutines learns
// first that the child ended. Each case runs in two orders, forced by the runner's test hooks and
// the feed, never by a sleep:
//   - "held": the goroutine waiting for the child is held before it waits until the runner has
//     written the end mark or asked for the kill; for a child ending by itself, the feed returns
//     only once the child has ended (seen without reaping it), so the runner decides on a child it
//     believes alive;
//   - "learned first": that goroutine is not held, and the runner closes the child's input only
//     once it has learned of the child's end; for a child ending by itself, the feed returns only
//     once the runner stopped it, on that end.
//
// The cases:
//   - (a) the child ends with status 3 and a line on its standard error on its first window, the
//     feed failing by itself: the child's failure, its status and its line;
//   - (b) the child ends with status 0 on its first window, having read every frame and written no
//     probability, the feed returning without error: the child stopped early;
//   - (c) the child ends with status 0 having written one probability per frame, without the end
//     mark, the feed returning without error: the child stopped early;
//   - (d) as (b), the feed failing by itself: the child stopped early, not the feed's failure;
//   - (e) as (c), the feed returning what its context says: stopped by the runner when it learned
//     first, without error when held (the runner can not stop a feed while it has not learned of
//     the end: (c)'s order): the child stopped early;
//   - (f) a sound child writing back other bytes than the end mark, every byte inverted, then
//     each byte alone in turn: the child stopped early (the child can end only once its input is
//     closed: both orders give the one order there is);
//   - (g) a sound child while the feed fails by itself: the feed's failure, the child ended by the
//     kill, never by its own failure on an input without the end mark.
//
// In each, no probabilities, the child gone and waited for, and no goroutine left.
func TestRunnerCauseOrder(t *testing.T) {
	needsProcessTools(t)
	killChildrenOnFailure(t)
	executable := testExecutable(t)
	errOwn := errors.New("the feed failed by itself")
	stoppedEarly := "the TransNetV2 process ended before the end of the frames"
	notOwn := func(err error) bool { return !errors.Is(err, errOwn) }
	type orderCase struct {
		name  string
		fault string
		// frames is the number of frames the feed writes; endsByItself says the child ends before
		// its input is closed, by itself; killed that the runner kills it
		frames       int
		endsByItself bool
		killed       bool
		feedErr      func(ctx context.Context) error
		want         string
		check        func(err error) bool
	}
	cases := []orderCase{
		// 76 frames: the child holds back the last 16 bytes read, so its first window, which needs 75
		// frames, runs once some bytes of the 76th have come
		{name: "a status 3, feed failing", fault: childFaultExit3, frames: 76, endsByItself: true,
			feedErr: func(context.Context) error { return errOwn },
			want:    "the TransNetV2 process failed",
			check: func(err error) bool {
				var exitErr *exec.ExitError
				return errors.As(err, &exitErr) && exitErr.ExitCode() == 3 && strings.Contains(err.Error(), childFaultLine)
			}},
		{name: "b status 0 early, no probability", fault: childFaultExit0, frames: 76, endsByItself: true,
			feedErr: func(context.Context) error { return nil }, want: stoppedEarly},
		{name: "c status 0 early, one probability per frame", fault: childFaultAllThenExit0, frames: childFaultAllFrames, endsByItself: true,
			feedErr: func(context.Context) error { return nil }, want: stoppedEarly},
		{name: "d status 0 early, feed failing", fault: childFaultExit0, frames: 76, endsByItself: true,
			feedErr: func(context.Context) error { return errOwn }, want: stoppedEarly, check: notOwn},
		{name: "e status 0 early, feed stopped", fault: childFaultAllThenExit0, frames: childFaultAllFrames, endsByItself: true,
			feedErr: context.Cause, want: stoppedEarly},
		{name: "f another end mark", fault: childFaultWrongMark, frames: 101,
			feedErr: func(context.Context) error { return nil }, want: stoppedEarly},
		{name: "g sound child, feed failing", frames: 101, killed: true,
			feedErr: func(context.Context) error { return errOwn }, want: "frames feed failed after 101 frames",
			check: func(err error) bool {
				return errors.Is(err, errOwn) && !strings.Contains(err.Error(), "the TransNetV2 process failed")
			}},
	}
	// A comparison of the end mark leaving out any of its bytes takes an answer differing there
	for i := range endMarkSize {
		cases = append(cases, orderCase{name: fmt.Sprintf("f another end mark, byte %d", i), fault: childFaultWrongMarkByte + strconv.Itoa(i),
			frames: 101, feedErr: func(context.Context) error { return nil }, want: stoppedEarly})
	}
	for _, c := range cases {
		frames := testFrames(c.frames)
		for _, held := range []bool{true, false} {
			order := "learned first"
			if held {
				order = "held"
			}
			t.Run(c.name+"/"+order, func(t *testing.T) {
				t.Setenv(sptencBrightnessScorerEnv, "1")
				t.Setenv(sptencChildFaultEnv, c.fault)
				defer func() { testHookBeforeWait, testHookBeforeClose = nil, nil }()
				before := takeGoroutines()
				childEnded := make(chan struct{})
				release := make(chan struct{})
				var feedCtx context.Context
				if held {
					testHookBeforeWait = func(pid int) {
						waitExitedNotReaped(t, pid)
						close(childEnded)
						<-release
					}
					testHookBeforeClose = func() {
						if feedCtx.Err() != nil {
							t.Error("the runner learned of the child's end before closing its input")
						}
						close(release)
					}
				} else {
					testHookBeforeClose = func() {
						if c.endsByItself || c.killed {
							<-feedCtx.Done() // stopped by the goroutine waiting for the child, once it ended
						}
					}
				}
				feed := func(ctx context.Context, w io.Writer) (int, error) {
					feedCtx = ctx
					if _, err := w.Write(frames); err != nil {
						t.Errorf("a write of the frames failed: %s", err)
						return 0, err
					}
					if c.endsByItself {
						if held {
							<-childEnded
						} else {
							<-ctx.Done()
						}
					}
					return c.frames, c.feedErr(ctx)
				}
				probabilities, err := runNetworkInChild(t.Context(), executable, func(err error) { t.Errorf("runtime error: %s", err) }, nil,
					transnetv2.DetectConfig{Feed: feed})
				if err == nil || probabilities != nil {
					t.Fatalf("expected a failure without probabilities, got %d probabilities and %v", len(probabilities), err)
				}
				if !strings.Contains(err.Error(), c.want) || (c.check != nil && !c.check(err)) {
					t.Errorf("expected %q, got %v", c.want, err)
				}
				nothingLeft(t, fmt.Sprintf("%s, %s", c.name, order), before)
			})
		}
	}
}
