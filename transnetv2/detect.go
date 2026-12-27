package transnetv2

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// The windows of TransNetV2's own inference rule (soCzech/TransNetV2, inference/transnetv2.py,
// predict_frames): windows of Window frames every windowStep, each keeping the probabilities of its
// frames windowPad to windowPad+windowStep-1. See Detect.
const (
	windowStep = 50
	windowPad  = 25
)

// Feed writes the frames of a source to frames, in order, each FrameSize bytes of RGB24 at
// FrameWidth x FrameHeight, and returns the number of frames written (a thin wrapper of
// ffmpeg.FeedFrames, or of the standard input of sptenc's child process running the network). It
// must stop when ctx is done, and give up when a write fails.
type Feed func(ctx context.Context, frames io.Writer) (int, error)

// Scorer computes the probabilities of one window: window holds Window frames of FrameSize bytes,
// in order, and it returns Window probabilities, the one of each frame of the window in its
// context. The network with the embedded weights is the scorer of sptenc; tests give their own.
type Scorer func(window []byte) []float32

// DetectConfig holds the configuration for Detect.
type DetectConfig struct {
	// Input: the frames of the source
	Feed Feed
	// Scorer computes the probabilities of each window: nil for the network with the embedded
	// weights, the only scorer outside tests.
	Scorer Scorer
	// ProgressReport is given the number of probabilities computed so far, after each window, on
	// the goroutine writing the frames (the feed's) or, for the last windows, Detect's own, never
	// after Detect returned.
	ProgressReport func(probabilities int)
	// NewProbabilities, when not nil, is given the probabilities each window adds, never none, as
	// soon as the window is computed: on the goroutine and before the call of ProgressReport of the
	// same window, never after Detect returned. Given in order, they make the probabilities Detect
	// returns when it succeeds, bit for bit; when it fails, it has been given those of the windows
	// computed. The slice is Detect's: the callee must neither keep it nor change it. It lets a
	// program pass the probabilities on while the frames still come, where Detect returns them all
	// at its end.
	NewProbabilities func(probabilities []float32)
	// Threads is the number of goroutines the network computes on, from 0 to MaxThreads: every
	// forward pass shares its work among that many at most, each with its own scratch buffers. 0
	// is the process's GOMAXPROCS, read at every forward pass (runtime.GOMAXPROCS(0)). It has no
	// effect when Scorer is set. The bits of the probabilities do not depend on it: each output is
	// computed whole by one goroutine, in a fixed order.
	//
	// The package does not look at the machine to choose it: the right number depends on what else
	// runs while the network computes, which only the calling program knows. Measured on an AMD
	// Ryzen 9 9950X3D (16 cores, 32 logical CPUs) under WSL2 (BENCHMARKS.md, TransNetV2's threads):
	// alone, the network ran about 10% faster on every logical CPU than on one thread per physical
	// core; with ffmpeg decoding the frames beside it, as a feed does, the whole detection ran
	// about 21% faster on one thread per physical core than on every logical CPU, the second
	// logical CPU of each core being worth more to the decoder than to the network. On an Apple M4
	// Max, whose cores have one logical CPU each, one thread per core was the fastest of the counts
	// measured, the frames decoded beside it. So: one thread per physical core when something else
	// needs the CPU while the network computes, which is the case of a feed decoding the frames,
	// and 0 otherwise.
	//
	// The function Physical of the package github.com/hekmon/sptenc/transnetv2/cores counts the
	// physical cores of the machine, never more than the logical CPUs the process may use (a process
	// held to both logical CPUs of a few cores gets one per logical CPU); sptenc's child process
	// gives that count here, unless the user set GOMAXPROCS.
	Threads int
}

// MaxThreads is the largest DetectConfig.Threads: each goroutine of a forward pass holds scratch
// buffers of its own, about 0.5 MB (computed from the sizes of the network, not measured), which
// bounds what a caller can make the network allocate.
const MaxThreads = 1024

// Detect runs TransNetV2 on the frames of config.Feed and returns one probability per frame, in
// order: each frame's probability of being the last frame of a shot, which Cuts turns into cuts.
//
// The network runs on windows of Window frames as TransNetV2's own inference does (predict_frames
// in inference/transnetv2.py of soCzech/TransNetV2), the rule behind every measurement of
// BENCHMARKS.md: for a source of n frames, ceil(n/50) windows run; window k (from 0) reads frames
// 50k-25 to 50k+74, an index below 0 replaced by frame 0 and one above n-1 by frame n-1; the
// network's outputs at positions 25 to 74 are the probabilities of frames 50k to 50k+49, those of
// frames at or past n dropped. Each window runs alone, so the bits of a probability do not depend
// on how the windows are grouped.
//
// The windows run as the frames come, inside the writes of the feed (see WHY THE WINDOWS RUN AS
// THE FRAMES COME), the last ones once the feed is done. The probabilities of each window are
// given to config.NewProbabilities as soon as it is computed, when it is set: a program can then
// pass them on while the frames still come, as sptenc's child process writes them to sptenc.
// It fails:
//   - when config.Threads is below 0 or above MaxThreads, before the network is built and the feed
//     called, whatever config.Scorer is;
//   - when ctx is done: the window in progress, if any, is awaited, no other one runs, and the
//     error is the cancellation (errors.Is ctx's cause: context.Canceled or
//     context.DeadlineExceeded for a context cancelled without a cause of its own, that cause
//     alone, and neither of the two, for one cancelled with a cause);
//   - when the feed fails: the error wraps the feed's;
//   - when the feed did not write the number of frames it reports, in whole frames;
//   - when the scorer does not return one probability per frame of its window.
//
// # WHY THE WINDOWS RUN AS THE FRAMES COME
//
// Window k can run once frame 50k+74 has come, and the frames before 50(k+1)-25 are then read by
// no later window: only the frames of the next window are kept, 100 at most, and at most 75 frames
// wait for their probability. Reading every frame first would hold the whole source, 672 MB for a
// 2-hour film at 24 fps (172,800 frames of 3,888 bytes). Running a window inside the write that
// brings its last frame holds the feed while it runs: a feed decoding the frames itself waits
// instead of decoding frames nothing reads yet. sptenc does not hold ffmpeg so: its feed writes to
// the standard input of the child process running Detect, through a queue of its own (see the
// relay of cmd/sptenc), which takes ffmpeg's frames while a window is scored.
func Detect(ctx context.Context, config DetectConfig) (probabilities []float32, err error) {
	return detect(ctx, config, nil)
}

// detect is Detect, built given the network it builds when config.Scorer is nil, if built is not
// nil, before any frame is fed: the tests read from it what its forward passes did.
func detect(ctx context.Context, config DetectConfig, built func(*network)) (probabilities []float32, err error) {
	if config.Feed == nil {
		return nil, errors.New("the frames feed cannot be nil")
	}
	if config.Threads < 0 || config.Threads > MaxThreads {
		return nil, fmt.Errorf("DetectConfig.Threads is %d, not from 0 to %d", config.Threads, MaxThreads)
	}
	score := config.Scorer
	if score == nil {
		net, netErr := newNetwork(weights)
		if netErr != nil {
			return nil, fmt.Errorf("loading the embedded TransNetV2 weights: %w", netErr)
		}
		net.threads = config.Threads
		if built != nil {
			built(net)
		}
		score = net.forward
	}
	w := &windower{
		ctx:    ctx,
		score:  score,
		report: config.ProgressReport,
		added:  config.NewProbabilities,
		held:   make([]byte, 0, Window*FrameSize),
		window: make([]byte, Window*FrameSize),
	}
	frames, feedErr := config.Feed(ctx, w)
	if feedErr == nil && w.err == nil && ctx.Err() == nil &&
		len(w.partial) == 0 && w.received == frames {
		err = w.finish()
	}
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("TransNetV2 detection interrupted after %d frames fed: %w", frames, context.Cause(ctx))
	case w.err != nil:
		return nil, w.err
	case feedErr != nil:
		return nil, fmt.Errorf("frames feed failed after %d frames: %w", frames, feedErr)
	case len(w.partial) != 0 || w.received != frames:
		return nil, fmt.Errorf("the frames feed reports %d frames but wrote %d bytes (%d frames of %d bytes)",
			frames, int64(w.received)*FrameSize+int64(len(w.partial)), frames, FrameSize)
	case err != nil:
		return nil, err
	}
	return w.probabilities, nil
}

// windower is the writer handed to the feed: it gathers the frames written, runs each window as
// soon as its last frame has come, and keeps only the frames later windows read (see Detect).
type windower struct {
	ctx    context.Context
	score  Scorer
	report func(probabilities int)
	added  func(probabilities []float32)
	// partial holds the bytes of a frame not complete yet, when a write ends inside one
	partial []byte
	// held holds the frames from first on, the first frame the next window reads (received - first
	// frames)
	held     []byte
	first    int
	received int
	// windows is the number of windows run, window the frames of the next one
	windows       int
	window        []byte
	probabilities []float32
	// err is the first error of a window, after which every write fails
	err error
}

// Write takes the next bytes of the frames, any number of them, and runs the windows whose last
// frame they bring. It fails once ctx is done.
func (w *windower) Write(p []byte) (n int, err error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.ctx.Err() != nil {
		return 0, context.Cause(w.ctx)
	}
	n = len(p)
	for len(p) > 0 {
		if len(w.partial) > 0 || len(p) < FrameSize {
			take := min(FrameSize-len(w.partial), len(p))
			w.partial = append(w.partial, p[:take]...)
			p = p[take:]
			if len(w.partial) < FrameSize {
				break
			}
			err = w.push(w.partial)
			w.partial = w.partial[:0]
		} else {
			err = w.push(p[:FrameSize])
			p = p[FrameSize:]
		}
		if err != nil {
			return n - len(p), err
		}
	}
	return n, nil
}

// push takes one more frame, and runs the next window when that frame is its last one: window k
// reads up to frame 50k+74.
func (w *windower) push(frame []byte) error {
	w.held = append(w.held, frame...)
	w.received++
	if w.received == windowStep*w.windows+Window-windowPad {
		return w.run()
	}
	return nil
}

// finish runs the windows left once every frame has come: ceil(n/50) windows in all, the last
// ones reading copies of the last frame past it.
func (w *windower) finish() error {
	for w.windows*windowStep < w.received {
		if err := w.run(); err != nil {
			return err
		}
	}
	return nil
}

// run runs the next window on the frames held, keeps its probabilities of the frames received,
// and drops the frames no later window reads. It runs nothing once ctx is done.
func (w *windower) run() error {
	if w.ctx.Err() != nil {
		w.err = context.Cause(w.ctx)
		return w.err
	}
	k := w.windows
	start := windowStep*k - windowPad
	for i := range Window {
		index := min(max(start+i, 0), w.received-1) - w.first
		copy(w.window[i*FrameSize:(i+1)*FrameSize], w.held[index*FrameSize:(index+1)*FrameSize])
	}
	scored := w.score(w.window)
	if len(scored) != Window {
		w.err = fmt.Errorf("the scorer returned %d probabilities for a window of %d frames", len(scored), Window)
		return w.err
	}
	kept := min(windowStep, w.received-windowStep*k)
	before := len(w.probabilities)
	w.probabilities = append(w.probabilities, scored[windowPad:windowPad+kept]...)
	w.windows++
	if keepFrom := min(windowStep*w.windows-windowPad, w.received); keepFrom > w.first {
		drop := keepFrom - w.first
		w.held = w.held[:copy(w.held, w.held[drop*FrameSize:])]
		w.first = keepFrom
	}
	if w.added != nil {
		// capped: an append of the callee can not write into the probabilities of later windows
		w.added(w.probabilities[before:len(w.probabilities):len(w.probabilities)])
	}
	if w.report != nil {
		w.report(len(w.probabilities))
	}
	return nil
}
