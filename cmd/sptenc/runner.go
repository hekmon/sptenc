package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/hekmon/sptenc/transnetv2"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/processpriority"
)

// childStderrTail is the most bytes of the child's standard error kept, its last ones: what a
// failure of the child reports.
const childStderrTail = 8192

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
// It fails with no probability, the child gone and waited for, and with the first cause that
// holds, in this order:
//  1. ctx is done (the child is killed at once: nothing it holds is worth waiting for, its window
//     in progress included);
//  2. the child ended by itself, without being killed, with a status other than 0 or by a signal:
//     the error holds its status and the end of its standard error (childStderrTail);
//  3. config.Feed failed while the child had not ended by itself: the error wraps the feed's, and
//     the child is killed;
//  4. the child ended with status 0 before the feed returned or before every byte of the frames
//     reached it;
//  5. its standard output is not one float32 per frame config.Feed reports.
//
// When executable can not be started, config.Feed is not called. Whenever the child ended with
// status 0, even if the call then fails for another reason, the lines of its standard error are
// given to debug.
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
// Linux the level belongs to each thread and the call sets the child's first thread: the threads
// it starts afterwards inherit it, those it had already started keep theirs (man 2 setpriority).
// A failed call is given to runtimeError, and the detection goes on.
//
// # WHY THE CHILD IS KILLED ON A CANCEL
//
// The child holds nothing worth saving: waiting for its window would only make the user wait.
// The kill is recorded, so that a child ending by itself (its status, its standard error) is told
// apart from a child this function ended.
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
	cmd := exec.Command(executable, args...)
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
	// The end of the child: whether it ended by itself is whether it ended before its kill was asked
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
	// The probabilities, read as they come
	read := make(chan struct{})
	var readErr error
	var trailing int
	go func() {
		defer close(read)
		defer stdoutRead.Close()
		buf := make([]byte, 4096)
		var pending []byte
		for {
			n, err := stdoutRead.Read(buf)
			data := append(pending, buf[:n]...)
			whole := len(data) / 4 * 4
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
				trailing = len(pending)
				return
			}
		}
	}()
	// The frames
	r := newRelay(relayCtx, stdinWrite)
	frames, feedErr := config.Feed(feedCtx, r)
	// the relay gave up or was stopped: the child stopped reading or ended (or ctx is done)
	childGone := r.failure() != nil || relayCtx.Err() != nil
	if feedErr != nil && !childGone {
		kill()
	}
	closeErr := r.Close()
	<-exited
	<-read
	<-watched
	mu.Lock()
	byItself := !killed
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
	case byItself && (state == nil || !state.Success()):
		return nil, fmt.Errorf("the TransNetV2 process failed: %w\n%s", waitErr, stderr.lastLines())
	case !byItself:
		return nil, fmt.Errorf("frames feed failed after %d %s: %w", frames, framesNoun, feedErr)
	case feedErr != nil || childGone || closeErr != nil:
		return nil, fmt.Errorf("the TransNetV2 process ended before the end of the frames (%d %s fed)", frames, framesNoun)
	case readErr != nil:
		return nil, fmt.Errorf("reading the probabilities of the TransNetV2 process: %w", readErr)
	case trailing != 0 || len(probabilities) != frames:
		return nil, fmt.Errorf("the TransNetV2 process wrote %d %s and %d %s more for %d %s fed",
			len(probabilities), probabilitiesNoun, trailing, bytesNoun, frames, framesNoun)
	}
	return probabilities, nil
}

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
