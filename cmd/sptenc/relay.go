package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	// relayCapacity is the number of bytes the queue of a relay holds: the child scoring the
	// frames scores them by windows of 100 frames (388,800 bytes), advancing by 50, and a queue of
	// at least one window lets ffmpeg go on decoding for a whole window whatever the two speeds
	// are (ffmpeg faster, the queue is full when the child comes back for frames; slower, it is
	// empty and its size does not matter). 1 MiB, a round number of bytes, is 269 whole frames,
	// 2.69 windows: more would only hold more frames.
	relayCapacity = 1 << 20
	// relayChunk is the most bytes a relay hands its destination per Write.
	relayChunk = 1 << 16
)

// errRelayClosed is the error of a relay's Write or Close once it was closed.
var errRelayClosed = errors.New("the relay of the frames is closed")

// relay is an io.WriteCloser over a destination, the standard input of the child process scoring
// the frames (see runNetworkInChild): a queue of relayCapacity bytes, emptied into the destination
// by a goroutine of its own, in writes of relayChunk bytes at most. It knows bytes only, no frame
// nor window: where the frames start and which window they make is the child's business.
//
// A Write returns once its bytes are in the queue, copied (the caller may reuse its buffer at
// once), and blocks while they do not fit: the feed, and ffmpeg behind it, are held back by the
// child taking the frames, never by a window being scored while bytes still fit. The bytes written
// and not delivered yet are at most relayCapacity in the queue and relayChunk handed to the
// destination.
//
// It gives up when the destination's Write fails or ctx is done: every Write blocked on it then
// returns an error wrapping the destination's error or ctx's cause, and so does every later one.
// Close delivers what is left, then closes the destination and ends the goroutine.
type relay struct {
	ctx  context.Context
	dest io.WriteCloser
	// queue is a ring of relayCapacity bytes: length bytes from start
	mu     sync.Mutex
	queue  []byte
	start  int
	length int
	closed bool
	err    error
	// dataReady and spaceReady wake the goroutine and the writers (capacity 1), gaveUp is closed
	// when the relay gives up, finished when its goroutine ends
	dataReady  chan struct{}
	spaceReady chan struct{}
	gaveUp     chan struct{}
	finished   chan struct{}
}

// newRelay returns a relay emptying its queue into dest until ctx is done, its goroutine started.
func newRelay(ctx context.Context, dest io.WriteCloser) *relay {
	r := &relay{
		ctx:        ctx,
		dest:       dest,
		queue:      make([]byte, relayCapacity),
		dataReady:  make(chan struct{}, 1),
		spaceReady: make(chan struct{}, 1),
		gaveUp:     make(chan struct{}),
		finished:   make(chan struct{}),
	}
	go r.deliver()
	return r
}

// notify wakes the goroutine waiting on ch, if any, or the next one to wait on it.
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Write puts the bytes of p in the queue, waiting for room while they do not fit. It fails once
// the relay was closed or gave up, the bytes put in the queue before then counted in n.
func (r *relay) Write(p []byte) (n int, err error) {
	for {
		r.mu.Lock()
		switch {
		case r.closed:
			r.mu.Unlock()
			return n, errRelayClosed
		case r.err != nil:
			err = r.err
			r.mu.Unlock()
			return n, err
		case r.ctx.Err() != nil:
			err = r.giveUpLocked(context.Cause(r.ctx))
			r.mu.Unlock()
			return n, err
		}
		pushed := r.pushLocked(p[n:])
		n += pushed
		r.mu.Unlock()
		if pushed > 0 {
			notify(r.dataReady)
		}
		if n == len(p) {
			return n, nil
		}
		select {
		case <-r.spaceReady:
		case <-r.gaveUp:
		case <-r.ctx.Done():
		}
	}
}

// pushLocked copies into the queue as many bytes of p as fit, and returns their number.
func (r *relay) pushLocked(p []byte) (pushed int) {
	for len(p) > 0 && r.length < len(r.queue) {
		end := (r.start + r.length) % len(r.queue)
		room := len(r.queue) - r.length
		if end+room > len(r.queue) {
			room = len(r.queue) - end
		}
		copied := copy(r.queue[end:end+room], p)
		r.length += copied
		pushed += copied
		p = p[copied:]
	}
	return
}

// popLocked moves the first bytes of the queue into chunk, as many as it holds, and returns
// their number.
func (r *relay) popLocked(chunk []byte) (popped int) {
	for popped < len(chunk) && r.length > 0 {
		run := min(r.length, len(r.queue)-r.start, len(chunk)-popped)
		copy(chunk[popped:popped+run], r.queue[r.start:r.start+run])
		r.start = (r.start + run) % len(r.queue)
		r.length -= run
		popped += run
	}
	return
}

// giveUp makes the relay give up for cause, if it has not already, and returns its error.
func (r *relay) giveUp(cause error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.giveUpLocked(cause)
}

func (r *relay) giveUpLocked(cause error) error {
	if r.err == nil {
		r.err = fmt.Errorf("relaying the frames to the TransNetV2 process: %w", cause)
		close(r.gaveUp)
	}
	return r.err
}

// failure returns the error the relay gave up with, nil while it has not.
func (r *relay) failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// deliver empties the queue into the destination until it is closed and empty, or the relay
// gives up.
func (r *relay) deliver() {
	defer close(r.finished)
	chunk := make([]byte, relayChunk)
	for {
		r.mu.Lock()
		for r.length == 0 && !r.closed && r.err == nil {
			r.mu.Unlock()
			select {
			case <-r.dataReady:
			case <-r.gaveUp:
			case <-r.ctx.Done():
				r.giveUp(context.Cause(r.ctx))
			}
			r.mu.Lock()
		}
		if r.err != nil || r.length == 0 { // gave up, or closed with every byte delivered
			r.mu.Unlock()
			return
		}
		popped := r.popLocked(chunk)
		r.mu.Unlock()
		notify(r.spaceReady)
		if _, err := r.dest.Write(chunk[:popped]); err != nil {
			r.giveUp(err)
			return
		}
	}
}

// Close is the end of the bytes: it returns once every byte written has been delivered, or the
// relay has given up, and closes the destination in both cases, once, then waits for the
// goroutine to end (closing the destination ends a Write of it blocked when the relay gave up).
// It returns nil only when every byte was delivered and the destination closed without error.
func (r *relay) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errRelayClosed
	}
	r.closed = true
	r.mu.Unlock()
	notify(r.dataReady)
	select {
	case <-r.finished:
	case <-r.gaveUp:
	case <-r.ctx.Done():
		r.giveUp(context.Cause(r.ctx))
	}
	closeErr := r.dest.Close()
	<-r.finished
	if err := r.failure(); err != nil {
		return err
	}
	if closeErr != nil {
		return fmt.Errorf("closing the input of the TransNetV2 process: %w", closeErr)
	}
	return nil
}
