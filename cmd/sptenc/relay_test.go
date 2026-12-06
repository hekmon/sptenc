package main

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hekmon/sptenc/transnetv2"
)

// blockedDestination is the destination of a relay whose Writes block until released (release),
// or fail with failWith once it is closed, then take every byte. It records what it received and
// how often it was closed; handed is closed when a Write is first called.
type blockedDestination struct {
	release  chan struct{}
	fail     chan struct{}
	failWith error
	closing  chan struct{}
	handed   chan struct{}
	once     sync.Once
	mu       sync.Mutex
	received []byte
	closes   int
	// handedLen is the length of the first chunk handed
	handedLen atomic.Int64
}

func newBlockedDestination() *blockedDestination {
	return &blockedDestination{release: make(chan struct{}), fail: make(chan struct{}),
		closing: make(chan struct{}), handed: make(chan struct{})}
}

func (d *blockedDestination) Write(p []byte) (int, error) {
	d.once.Do(func() {
		d.handedLen.Store(int64(len(p)))
		close(d.handed)
	})
	if len(p) > relayChunk {
		return 0, errors.New("more than relayChunk bytes handed at once")
	}
	select {
	case <-d.release:
	case <-d.fail:
		return 0, d.failWith
	case <-d.closing:
		return 0, errors.New("closed while a write was blocked")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.received = append(d.received, p...)
	return len(p), nil
}

func (d *blockedDestination) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closes++
	if d.closes == 1 {
		close(d.closing)
	}
	return nil
}

// writeFrames writes frames of transnetv2.FrameSize bytes to r from one buffer, refilled with the
// next frame before each write, until total bytes or an error, counting the bytes accepted (of
// writes that returned nil) in accepted. It returns the first error.
func writeFrames(r *relay, total int, accepted *atomic.Int64) error {
	frame := make([]byte, transnetv2.FrameSize)
	for written := 0; written < total; written += len(frame) {
		frame = frame[:min(transnetv2.FrameSize, total-written)]
		fillFrame(frame, written)
		if _, err := r.Write(frame); err != nil {
			return err
		}
		accepted.Add(int64(len(frame)))
	}
	return nil
}

// fillFrame fills frame with the bytes of the stream starting at offset: every byte of the stream
// is a function of its offset, so that a byte lost, doubled or moved is seen.
func fillFrame(frame []byte, offset int) {
	for i := range frame {
		x := offset + i
		frame[i] = byte(x ^ x>>8 ^ x>>16)
	}
}

// TestRelayBound: a relay whose destination blocks accepts, from a writer refilling one buffer
// between its writes, at most relayCapacity + relayChunk bytes more than were delivered (none),
// and at least relayCapacity less one write: then the writer blocks. Once the destination takes
// bytes again, it receives every byte accepted, in order, bit for bit; Close returns nil once they
// all are delivered and closes the destination once.
func TestRelayBound(t *testing.T) {
	const total = 2 << 20
	dest := newBlockedDestination()
	r := newRelay(t.Context(), dest)
	var accepted atomic.Int64
	written := make(chan error, 1)
	go func() { written <- writeFrames(r, total, &accepted) }()
	deadline := time.After(10 * time.Second)
	select {
	case <-dest.handed:
	case <-deadline:
		t.Fatal("no chunk handed to the destination within 10 s")
	}
	// blocked: the count stays the same for 300 ms
	for last := int64(-1); ; {
		select {
		case err := <-written:
			t.Fatalf("the writer wrote its %d bytes, %d accepted, without being held back: %v", total, accepted.Load(), err)
		case <-deadline:
			t.Fatalf("the writer was not held back within 10 s: %d bytes accepted", accepted.Load())
		case <-time.After(300 * time.Millisecond):
		}
		if n := accepted.Load(); n != last {
			last = n
			continue
		}
		break
	}
	if n := accepted.Load(); n > relayCapacity+relayChunk || n < relayCapacity-transnetv2.FrameSize {
		t.Errorf("%d bytes accepted with none delivered, expected from %d to %d", n, relayCapacity-transnetv2.FrameSize, relayCapacity+relayChunk)
	}
	close(dest.release)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if dest.closes != 1 {
		t.Errorf("the destination was closed %d times", dest.closes)
	}
	want := make([]byte, total)
	fillFrame(want, 0)
	if !bytes.Equal(dest.received, want) {
		t.Errorf("the destination received %d bytes, not the %d written in order", len(dest.received), total)
	}
	if _, err := r.Write([]byte{0}); !errors.Is(err, errRelayClosed) {
		t.Errorf("a Write after Close: expected it refused, got %v", err)
	}
}

// TestRelayGivesUp: when the destination fails, or the relay's context is done, a writer blocked
// on the full queue returns an error wrapping that cause, so does a later write, and Close returns
// it too, the destination closed once. The writer is known to be held back without a clock: the
// bytes accepted less the chunk handed to the destination are in the queue, and once the room
// left there is under one write, the write in progress can not end unless the relay gives up.
func TestRelayGivesUp(t *testing.T) {
	errDest := errors.New("the child is gone")
	errCancel := errors.New("the detection is cancelled")
	for _, c := range []struct {
		name  string
		cause error
	}{{"destination failure", errDest}, {"context done", errCancel}} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			dest := newBlockedDestination()
			dest.failWith = errDest
			r := newRelay(ctx, dest)
			var accepted atomic.Int64
			written := make(chan error, 1)
			go func() { written <- writeFrames(r, 2<<20, &accepted) }()
			// the queue full: the write in progress can not end without the relay giving up
			deadline := time.After(10 * time.Second)
			select {
			case <-dest.handed:
			case <-deadline:
				t.Fatal("no chunk handed to the destination within 10 s")
			}
			for accepted.Load()-dest.handedLen.Load() <= relayCapacity-transnetv2.FrameSize {
				select {
				case err := <-written:
					t.Fatalf("the writer ended before the queue was full: %v", err)
				case <-deadline:
					t.Fatalf("the queue was not full within 10 s: %d bytes accepted", accepted.Load())
				case <-time.After(time.Millisecond):
				}
			}
			if c.cause == errDest {
				close(dest.fail)
			} else {
				cancel(errCancel)
			}
			select {
			case err := <-written:
				if !errors.Is(err, c.cause) {
					t.Errorf("the blocked writer: expected %v, got %v", c.cause, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the blocked writer did not return within 10 s")
			}
			if _, err := r.Write(make([]byte, 10)); !errors.Is(err, c.cause) {
				t.Errorf("a later write: expected %v, got %v", c.cause, err)
			}
			if err := r.Close(); !errors.Is(err, c.cause) {
				t.Errorf("Close: expected %v, got %v", c.cause, err)
			}
			if dest.closes != 1 {
				t.Errorf("the destination was closed %d times", dest.closes)
			}
		})
	}
}
