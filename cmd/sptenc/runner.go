package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/transnetv2"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/processpriority"
)

// childStderrTail is the most bytes of the child's standard error kept, its last ones: what a
// failure of the child reports.
const childStderrTail = 8192

// endMarkSize is the size of the end mark written to the child after the last frame, which the
// child writes back after its last probability (see runNetworkInChild).
const endMarkSize = 16

// errChildEnded is the cause given to the feed and to the relay when the child ends.
var errChildEnded = errors.New("the TransNetV2 process ended")

// childNetworkRunner returns the function running TransNetV2's network in a child process of
// sptenc, executable (see runNetworkInChild), with runtimeError given the failure of the priority
// call and debug the child's command line and standard error: what pipeline.DetectScenesTransNetV2
// is given to run the network with (its RunNetwork).
func childNetworkRunner(executable string, runtimeError func(err error), debug func(msg string)) func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
	return func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
		return runNetworkInChild(ctx, executable, runtimeError, debug, config)
	}
}

// runNetworkInChild runs TransNetV2's network on the frames of config.Feed in a child process,
// executable run as probabilitiesCommand with the identity of this process, at the idle priority,
// and returns what transnetv2.Detect returns for those frames with the network: the child runs it
// (childProbabilities). It calls config.Feed once, with a relay to the child's standard input as
// its writer, and reads the probabilities from the child's standard output while the feed runs,
// giving their count to config.ProgressReport, on the goroutine reading them, one call at a time,
// never after it returned. config.Scorer and config.NewProbabilities must be nil: the network is
// the child's, and nothing runs it in this process.
//
// The child's standard input is the frames' bytes, then an end mark of endMarkSize bytes drawn at
// random for this call, then the end of the input; its standard output is 4 bytes per probability,
// then that end mark written back. The end mark is written only when config.Feed returned without
// error. The last endMarkSize bytes the child writes are never taken as probabilities nor reported.
// It returns the probabilities and no error only when the child ended with status 0 and wrote
// exactly one float32 per frame config.Feed reports followed by this call's end mark.
//
// It fails with no probability, the child gone and waited for, and with the first cause that
// holds, in this order, read from the child's end as the operating system reports it, the feed's
// result and the bytes the child wrote:
//  1. ctx is done (the child is killed at once: nothing it holds is worth waiting for, its window
//     in progress included);
//  2. the child failed by itself: it ended with a status other than 0 or by a signal, and not by
//     the kill this function asked for (see endedByKill): the error holds its status and the end
//     of its standard error (childStderrTail);
//  3. the child stopped early: it ended with status 0, its standard output was read to its end and
//     does not end with this call's end mark (never written, the feed having failed; not received;
//     or not written back), whatever config.Feed returned;
//  4. config.Feed failed: the error wraps the feed's, and the child was killed if it had not ended;
//  5. its standard output could not be read to its end: the error wraps the read's;
//  6. the bytes before the end mark are not one float32 per frame config.Feed reports.
//
// The kill is asked for only when ctx is done or config.Feed failed. When executable can not be
// started, config.Feed is not called. Whenever the child ended with status 0, even if the call
// then fails for another reason, the lines of its standard error are given to debug.
//
// # WHY A CHILD PROCESS
//
// The network takes every core for the whole detection: in sptenc's process it ran at sptenc's
// own priority, ffmpeg's below it, and held ffmpeg back while a window was scored. In a child it
// runs at a priority of its own, the idle level, as ffmpeg does, sptenc's display stays reactive,
// and ffmpeg goes on decoding while a window is scored, the relay taking its frames. The child is
// sptenc's own executable: nothing to ship or find, and the identity check (probabilitiesCommand)
// refuses a child of another version or other weights.
//
// # WHY AN END MARK
//
// A child that ends before the end of the frames has not scored them all: the last windows run
// only once the input has ended. Whether it ended before or after the last frame can not be
// learned from its end, which this process learns after the fact, on a goroutine of its own: the
// cause returned then depended on which goroutine ran first, and a child that had written one
// probability per frame read before ending with status 0 had them returned without error. The end
// mark turns that order into data: a child can only write back bytes it has read, and it is written
// after the last frame, so a child answering it had read every frame and ended after them. It is
// drawn at random for each call so that no child can write it without having read it.
//
// Rejected: asking the operating system, right before the input is closed, whether the child has
// ended. It takes code of its own on each platform, outside os/exec, and leaves an instant between
// the question and the close.
//
// # WHY THE KILL COMES BEFORE THE CLOSE
//
// When config.Feed failed, the child's input ends without the end mark, on which a sound child
// fails by itself (childProbabilities). The kill is asked for before the input is closed, so that
// a sound child is ended by the kill, not by its own failure on an input cut short: the cause is
// then the feed's, whatever the child would have done with the end of its input.
//
// # WHERE THE FRAMES WAIT
//
// In the child, the frames transnetv2.Detect holds for its next window and one read of its input
// (childProbabilities); in this process, the relay's queue (relayCapacity) and the chunk handed to
// the child's input (relayChunk); in between, the two pipes, ffmpeg's output and the child's
// input, whose sizes are the operating system's. The relay knows bytes only: the child alone
// tells frames and windows apart, and the count of frames is checked once, at the end, against
// what the feed reports.
//
// # THE PRIORITY
//
// The child is asked for the idle level once started, before any frame is written, as ffmpeg and
// mkvpropedit are (ffmpeg.ProcessPriority, mkvtoolnix.ProcessPriority), by the same call. On
// Linux the level belongs to each thread (man 2 setpriority) and the call, from the library's
// v1.1.0, sets the child's first thread then every thread listed for the process, whether or not
// the child had started them; the library's own limits are in
// README.md, The detection's child process.
// A failed call is given to runtimeError, and the detection goes on.
//
// # WHY THE CHILD IS KILLED ON A CANCEL
//
// The child holds nothing worth saving: waiting for its window would only make the user wait.
//
// # LIMITS
//
// On Windows a kill ends the child with exit status 1, the status sptenc's child ends with on
// every failure of its own: there, a child that failed by itself once the kill was asked for is
// taken as killed, and the cause is the feed's failure or the cancellation. A child ended by a
// kill signal that is not this function's (the system's memory killer) once the kill was asked
// for is taken as killed too. Whether the kill is asked for, and how soon the feed is stopped when
// the child is gone, still depend on when the goroutine waiting for the child learns of its end:
// the cause returned does not, but in those two cases. The end mark shows that the child read
// every frame and ended after them, not that its numbers are right. That a sound child whose kill
// was asked for before its input was closed is ended by the kill rests on the operating system:
// it was run in both orders on Linux alone (TestRunnerCauseOrder, built on Linux only), and on
// darwin/arm64 and windows/amd64 in the order a run takes only (the feed failure case of
// TestRunnerFailures).
func runNetworkInChild(ctx context.Context, executable string, runtimeError func(err error), debug func(msg string),
	config transnetv2.DetectConfig) (probabilities []float32, err error) {
	switch {
	case config.Scorer != nil:
		return nil, errors.New("the TransNetV2 process runs the network itself: it takes no scorer")
	case config.NewProbabilities != nil:
		return nil, errors.New("the TransNetV2 process gives the probabilities at the end: it takes no NewProbabilities")
	case config.Feed == nil:
		return nil, errors.New("the frames feed cannot be nil")
	case ctx.Err() != nil:
		return nil, fmt.Errorf("TransNetV2 detection interrupted after 0 frames fed: %w", context.Cause(ctx))
	}
	// The pipes are made here, not by os/exec, so that the child's end can be waited for (cmd.Wait)
	// while its standard output is still read, which os/exec's own pipes forbid
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("creating the input pipe of the TransNetV2 process: %w", err)
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		stdinRead.Close()
		stdinWrite.Close()
		return nil, fmt.Errorf("creating the output pipe of the TransNetV2 process: %w", err)
	}
	args := []string{probabilitiesCommandName, processIdentity()}
	cmd := childprocess.Command(executable, args...)
	stderr := &tailWriter{max: childStderrTail}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinRead, stdoutWrite, stderr
	if debug != nil {
		debug(fmt.Sprintf("Run TransNetV2 with: %s %s", shellescape.Quote(executable), shellescape.QuoteCommand(args)))
	}
	startErr := cmd.Start()
	stdinRead.Close()
	stdoutWrite.Close()
	if startErr != nil {
		stdinWrite.Close()
		stdoutRead.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("TransNetV2 detection interrupted after 0 frames fed: %w", context.Cause(ctx))
		}
		return nil, fmt.Errorf("error starting the TransNetV2 process %s: %w", shellescape.Quote(executable), startErr)
	}
	if prioErr := processpriority.Set(cmd.Process.Pid, processpriority.Idle); prioErr != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower sptenc process priority: %w", prioErr))
	}
	// The end mark of this call, written after the last frame and read back last
	mark := make([]byte, endMarkSize)
	_, _ = rand.Read(mark) // crypto/rand.Read returns no error: it crashes the program rather than return one
	// The end of the child, learned by the goroutine waiting for it: the relay and the feed stop
	// when it comes
	relayCtx, stopRelay := context.WithCancelCause(ctx)
	defer stopRelay(nil)
	feedCtx, stopFeed := context.WithCancelCause(ctx)
	defer stopFeed(nil)
	var mu sync.Mutex
	ended, killed := false, false
	kill := func() {
		mu.Lock()
		defer mu.Unlock()
		if !ended && !killed {
			killed = true
			_ = cmd.Process.Kill()
		}
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		defer close(exited)
		if testHookBeforeWait != nil {
			testHookBeforeWait(cmd.Process.Pid)
		}
		waitErr = cmd.Wait()
		mu.Lock()
		ended = true
		mu.Unlock()
		// what still writes to the child gives up: a feed blocked on the relay, or on ffmpeg
		stopRelay(errChildEnded)
		stopFeed(errChildEnded)
	}()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
			kill()
		case <-exited:
		}
	}()
	// The probabilities, read as they come but for the last endMarkSize bytes read, which are the
	// end mark once the output has ended
	read := make(chan struct{})
	var readErr error
	var trailing int
	marked := false
	go func() {
		defer close(read)
		defer stdoutRead.Close()
		buf := make([]byte, 4096)
		var pending []byte
		for {
			n, err := stdoutRead.Read(buf)
			data := append(pending, buf[:n]...)
			whole := max(0, len(data)-endMarkSize) / 4 * 4
			for i := 0; i < whole; i += 4 {
				probabilities = append(probabilities, math.Float32frombits(binary.LittleEndian.Uint32(data[i:])))
			}
			pending = append(pending[:0:0], data[whole:]...)
			if whole > 0 && config.ProgressReport != nil {
				config.ProgressReport(len(probabilities))
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr = err
				}
				if len(pending) >= endMarkSize {
					marked = bytes.Equal(pending[len(pending)-endMarkSize:], mark)
					trailing = len(pending) - endMarkSize
				}
				return
			}
		}
	}()
	// The frames, then the end mark, or the kill when the feed failed
	r := newRelay(relayCtx, stdinWrite)
	frames, feedErr := config.Feed(feedCtx, r)
	if feedErr != nil {
		kill()
	} else {
		// a failed write is the child gone or ctx done: the child's end and output tell which
		_, _ = r.Write(mark)
	}
	if testHookBeforeClose != nil {
		testHookBeforeClose()
	}
	_ = r.Close() // a failure is the child gone or ctx done, which its end and output tell
	<-exited
	<-read
	<-watched
	mu.Lock()
	byKill := killed && cmd.ProcessState != nil && endedByKill(cmd.ProcessState)
	mu.Unlock()
	state := cmd.ProcessState
	if debug != nil && state != nil && state.Success() {
		for line := range strings.Lines(stderr.text()) {
			debug("TransNetV2 process: " + strings.TrimRight(line, "\r\n"))
		}
	}
	framesNoun, probabilitiesNoun, bytesNoun := "frames", "probabilities", "bytes"
	if frames == 1 {
		framesNoun = "frame"
	}
	if len(probabilities) == 1 {
		probabilitiesNoun = "probability"
	}
	if trailing == 1 {
		bytesNoun = "byte"
	}
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("TransNetV2 detection interrupted after %d %s fed: %w", frames, framesNoun, context.Cause(ctx))
	case !byKill && (state == nil || !state.Success()):
		return nil, fmt.Errorf("the TransNetV2 process failed: %w\n%s", waitErr, stderr.lastLines())
	case state.Success() && readErr == nil && !marked:
		return nil, fmt.Errorf("the TransNetV2 process ended before the end of the frames (%d %s fed)", frames, framesNoun)
	case feedErr != nil:
		return nil, fmt.Errorf("frames feed failed after %d %s: %w", frames, framesNoun, feedErr)
	case readErr != nil:
		return nil, fmt.Errorf("reading the probabilities of the TransNetV2 process: %w", readErr)
	case trailing != 0 || len(probabilities) != frames:
		return nil, fmt.Errorf("the TransNetV2 process wrote %d %s and %d %s more for %d %s fed",
			len(probabilities), probabilitiesNoun, trailing, bytesNoun, frames, framesNoun)
	}
	return probabilities, nil
}

// endedByKill reports whether state is the end a kill gives the child: on Unix the signal
// os.Process.Kill sends; on Windows exit status 1, the code os.Process.Kill gives TerminateProcess,
// which no status tells from a child ending with 1 by itself.
func endedByKill(state *os.ProcessState) bool {
	if runtime.GOOS == "windows" {
		return state.ExitCode() == 1
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// Hooks of the tests forcing the order of the runner's goroutines, nil otherwise:
// testHookBeforeWait runs on the goroutine waiting for the child, before it waits; testHookBeforeClose
// runs once the runner has written the end mark or asked for the kill, before it closes the child's
// input.
var (
	testHookBeforeWait  func(pid int)
	testHookBeforeClose func()
)

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu   sync.Mutex
	max  int
	tail []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tail = append(w.tail, p...)
	if extra := len(w.tail) - w.max; extra > 0 {
		w.tail = append(w.tail[:0], w.tail[extra:]...)
	}
	return len(p), nil
}

// lastLines returns the bytes kept without their final line break, or says there are none.
func (w *tailWriter) lastLines() string {
	if text := strings.TrimRight(w.text(), "\r\n"); text != "" {
		return text
	}
	return "(nothing on its standard error)"
}

// text returns the bytes kept.
func (w *tailWriter) text() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.tail)
}
