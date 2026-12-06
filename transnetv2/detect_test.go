package transnetv2

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"io"
	"math"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// testFrame writes into frame (FrameSize bytes) the frame of index i of a test source: its index
// in the first 4 bytes, then a pattern of its own, so that every frame differs from every other.
func testFrame(frame []byte, i int) {
	binary.LittleEndian.PutUint32(frame, uint32(i))
	for j := 4; j < len(frame); j++ {
		frame[j] = byte(i*7 + j*13)
	}
}

// testFrames returns the n frames of a test source.
func testFrames(n int) []byte {
	frames := make([]byte, n*FrameSize)
	for i := range n {
		testFrame(frames[i*FrameSize:(i+1)*FrameSize], i)
	}
	return frames
}

// hashScorer is a scorer whose output at each position of the window depends on every frame of
// the window, on their order, and on the position: a hash of the whole window mixed with the
// position, as a float32 in [0, 1). A frame read at a wrong offset, a window more or less, a
// clamp to another frame or a probability kept from another position changes the outputs kept.
func hashScorer(window []byte) []float32 {
	h := fnv.New64a()
	_, _ = h.Write(window)
	base := h.Sum64()
	out := make([]float32, Window)
	for j := range out {
		x := base ^ uint64(j+1)*0x9e3779b97f4a7c15
		x ^= x >> 31
		x *= 0xbf58476d1ce4e5b9
		x ^= x >> 29
		out[j] = float32(x>>40) / (1 << 24) // 24 bits: exact in a float32
	}
	return out
}

// directWindows is the windowing rule computed directly on every frame at once: ceil(n/50)
// windows, window k reading frames 50k-25 to 50k+74 clamped to the first and last frames, its
// positions 25 to 74 kept as the probabilities of frames 50k to 50k+49, those past n dropped.
func directWindows(frames []byte, score Scorer) []float32 {
	n := len(frames) / FrameSize
	var out []float32
	for k := 0; k < (n+49)/50; k++ {
		window := make([]byte, 0, Window*FrameSize)
		for i := range 100 {
			src := min(max(50*k-25+i, 0), n-1)
			window = append(window, frames[src*FrameSize:(src+1)*FrameSize]...)
		}
		out = append(out, score(window)[25:75]...)
	}
	return out[:n]
}

// feedOf returns a feed writing frames in writes of chunk bytes (the last one shorter).
func feedOf(frames []byte, chunk int) Feed {
	return func(ctx context.Context, w io.Writer) (int, error) {
		for start := 0; start < len(frames); start += chunk {
			if _, err := w.Write(frames[start:min(start+chunk, len(frames))]); err != nil {
				return start / FrameSize, err
			}
		}
		return len(frames) / FrameSize, nil
	}
}

// TestWindowing: for every length from 1 to 250 frames and for 1,000, the probabilities of Detect,
// streaming, are those of the windowing rule computed directly, both with hashScorer. The frames
// are written one frame per write, or in writes of 1,000 bytes cutting frames anywhere.
func TestWindowing(t *testing.T) {
	lengths := []int{1000}
	for n := 1; n <= 250; n++ {
		lengths = append(lengths, n)
	}
	for _, n := range lengths {
		frames := testFrames(n)
		want := directWindows(frames, hashScorer)
		for _, chunk := range []int{FrameSize, 1000} {
			got, err := Detect(t.Context(), DetectConfig{Feed: feedOf(frames, chunk), Scorer: hashScorer})
			if err != nil {
				t.Fatalf("%d frames in writes of %d bytes: %s", n, chunk, err)
			}
			if len(got) != n {
				t.Fatalf("%d frames in writes of %d bytes: %d probabilities", n, chunk, len(got))
			}
			for i := range want {
				if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
					t.Fatalf("%d frames in writes of %d bytes, frame %d: %v, the rule gives %v", n, chunk, i, got[i], want[i])
				}
			}
		}
	}
}

// TestBoundedMemory feeds 10,000 frames: the frames received whose probability has not been
// delivered (by the progress report) never exceed 150, and the live heap after the 10,000 frames
// exceeds the one after 1,000 by less than 8 MiB, where holding every frame would add 35 MiB.
func TestBoundedMemory(t *testing.T) {
	const n = 10000
	delivered, maxPending := 0, 0
	var heapAt1000, heapAtEnd uint64
	liveHeap := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	feed := func(ctx context.Context, w io.Writer) (int, error) {
		frame := make([]byte, FrameSize)
		for i := range n {
			testFrame(frame, i)
			if _, err := w.Write(frame); err != nil {
				return i, err
			}
			maxPending = max(maxPending, i+1-delivered)
			switch i + 1 {
			case 1000:
				heapAt1000 = liveHeap()
			case n:
				heapAtEnd = liveHeap()
			}
		}
		return n, nil
	}
	probabilities, err := Detect(t.Context(), DetectConfig{Feed: feed, Scorer: hashScorer,
		ProgressReport: func(p int) { delivered = p }})
	if err != nil {
		t.Fatal(err)
	}
	if len(probabilities) != n || delivered != n {
		t.Fatalf("%d probabilities, %d delivered, for %d frames", len(probabilities), delivered, n)
	}
	if maxPending > 150 {
		t.Errorf("up to %d frames pending, more than 150", maxPending)
	}
	growth := int64(heapAtEnd) - int64(heapAt1000)
	if growth >= 8<<20 {
		t.Errorf("the live heap grew by %d bytes from frame 1,000 to frame %d, 8 MiB or more", growth, n)
	}
	t.Logf("at most %d frames pending; live heap %d bytes after 1,000 frames, %d after %d", maxPending, heapAt1000, heapAtEnd, n)
}

// TestDetectFailures: each failure of the feed, of the scorer or of the context ends the detection
// with its cause.
func TestDetectFailures(t *testing.T) {
	frames := testFrames(120)
	errFeed := errors.New("the decoder is gone")
	for _, tc := range []struct {
		name   string
		config DetectConfig
		want   string
		is     error
	}{
		{"no feed", DetectConfig{Scorer: hashScorer}, "the frames feed cannot be nil", nil},
		{"feed failure", DetectConfig{Scorer: hashScorer, Feed: func(ctx context.Context, w io.Writer) (int, error) {
			_, _ = w.Write(frames[:10*FrameSize])
			return 10, errFeed
		}}, "frames feed failed after 10 frames", errFeed},
		{"count lie", DetectConfig{Scorer: hashScorer, Feed: func(ctx context.Context, w io.Writer) (int, error) {
			_, _ = w.Write(frames[:10*FrameSize])
			return 11, nil
		}}, "the frames feed reports 11 frames but wrote 38880 bytes", nil},
		{"partial frame", DetectConfig{Scorer: hashScorer, Feed: func(ctx context.Context, w io.Writer) (int, error) {
			_, _ = w.Write(frames[:10*FrameSize+5])
			return 10, nil
		}}, "the frames feed reports 10 frames but wrote 38885 bytes", nil},
		{"scorer short", DetectConfig{Scorer: func([]byte) []float32 { return make([]float32, 99) }, Feed: feedOf(frames, FrameSize)},
			"the scorer returned 99 probabilities for a window of 100 frames", nil},
	} {
		probabilities, err := Detect(t.Context(), tc.config)
		if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.is != nil && !errors.Is(err, tc.is)) {
			t.Errorf("%s: expected an error containing %q, got %v", tc.name, tc.want, err)
		}
		if probabilities != nil {
			t.Errorf("%s: probabilities returned with the error", tc.name)
		}
	}
}

// TestDetectCancel: a context cancelled while a window runs ends the detection with the context's
// error once that window is done, and no other window runs, during the feed nor after it.
func TestDetectCancel(t *testing.T) {
	// 420 frames: windows 1 to 7 run during the feed, windows 8 and 9 after it
	frames := testFrames(420)
	for _, cancelAt := range []int{1, 8} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		scorer := func(window []byte) []float32 {
			calls++
			if calls == cancelAt {
				cancel()
			}
			return hashScorer(window)
		}
		_, err := Detect(ctx, DetectConfig{Feed: feedOf(frames, FrameSize), Scorer: scorer})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled in window %d: expected the cancellation, got %v", cancelAt, err)
		}
		if calls != cancelAt {
			t.Errorf("cancelled in window %d: the scorer was called %d times", cancelAt, calls)
		}
		cancel()
	}
}

// goroutineID returns the number of the goroutine calling it, from the header of its stack.
func goroutineID() string {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf), "goroutine "), " ")
	return id
}

// TestNewProbabilities: for every length from 1 to 250 frames and for 1,000, written one frame per
// write or in writes of 1,000 bytes, with hashScorer, NewProbabilities is given each window's
// probabilities, never none, before the progress report of that window and on its goroutine (the
// count reported is at each call the number of probabilities given so far), and what it was
// given, in order, is bit for bit what Detect returns. It is not called once Detect returned.
func TestNewProbabilities(t *testing.T) {
	lengths := []int{1000}
	for n := 1; n <= 250; n++ {
		lengths = append(lengths, n)
	}
	for _, n := range lengths {
		frames := testFrames(n)
		for _, chunk := range []int{FrameSize, 1000} {
			var given []float32
			var calls, reports int
			returned := false
			lastGoroutine := ""
			config := DetectConfig{Feed: feedOf(frames, chunk), Scorer: hashScorer,
				NewProbabilities: func(probabilities []float32) {
					calls++
					if returned {
						t.Errorf("%d frames in writes of %d bytes: NewProbabilities called after Detect returned", n, chunk)
					}
					if len(probabilities) == 0 {
						t.Errorf("%d frames in writes of %d bytes: NewProbabilities given no probability", n, chunk)
					}
					given = append(given, probabilities...)
					lastGoroutine = goroutineID()
				},
				ProgressReport: func(count int) {
					reports++
					if count != len(given) || reports != calls {
						t.Errorf("%d frames in writes of %d bytes: report %d gives %d probabilities, %d given in %d calls",
							n, chunk, reports, count, len(given), calls)
					}
					if id := goroutineID(); id != lastGoroutine {
						t.Errorf("%d frames in writes of %d bytes: reported on goroutine %s, the probabilities given on %s",
							n, chunk, id, lastGoroutine)
					}
				}}
			got, err := Detect(t.Context(), config)
			returned = true
			if err != nil {
				t.Fatalf("%d frames in writes of %d bytes: %s", n, chunk, err)
			}
			if len(given) != len(got) || calls != (n+49)/50 {
				t.Fatalf("%d frames in writes of %d bytes: %d probabilities given in %d calls, %d returned", n, chunk, len(given), calls, len(got))
			}
			for i := range got {
				if math.Float32bits(given[i]) != math.Float32bits(got[i]) {
					t.Fatalf("%d frames in writes of %d bytes, frame %d: %v given, %v returned", n, chunk, i, given[i], got[i])
				}
			}
		}
	}
}

// TestDetectThreads: under a GOMAXPROCS of 2, a detection of 100 frames with the network and
// Threads at 3, 0 and 1 leaves the network with 3, 2 and 1 scratch buffers, and every call of
// parallel in its last forward pass given that bound; Threads at -1 and MaxThreads+1 is refused,
// with the network and with a scorer, the feed not called, the error naming Threads and its value.
func TestDetectThreads(t *testing.T) {
	frames := testFrames(100)
	withGOMAXPROCS(2, func() struct{} {
		for _, tc := range []struct{ threads, workers int }{{3, 3}, {0, 2}, {1, 1}} {
			var net *network
			probabilities, err := detect(t.Context(), DetectConfig{Feed: feedOf(frames, FrameSize), Threads: tc.threads},
				func(built *network) { net = built })
			if err != nil {
				t.Fatalf("Threads %d: %s", tc.threads, err)
			}
			if len(probabilities) != 100 || net == nil {
				t.Fatalf("Threads %d: %d probabilities, network seen: %t", tc.threads, len(probabilities), net != nil)
			}
			if len(net.scratch) != tc.workers {
				t.Errorf("Threads %d under GOMAXPROCS 2: %d scratch buffers, %d expected", tc.threads, len(net.scratch), tc.workers)
			}
			if len(net.bounds) == 0 {
				t.Errorf("Threads %d: no call of parallel recorded", tc.threads)
			}
			for i, bound := range net.bounds {
				if bound != tc.workers {
					t.Errorf("Threads %d under GOMAXPROCS 2: call %d of parallel given the bound %d, %d expected", tc.threads, i, bound, tc.workers)
				}
			}
			if t.Failed() {
				// a bound above the scratch buffers of a later case would panic on a goroutine of
				// parallel, ending the process before these errors are printed
				t.FailNow()
			}
		}
		return struct{}{}
	})
	for _, threads := range []int{-1, MaxThreads + 1} {
		for _, scorer := range []Scorer{nil, hashScorer} {
			fed := false
			feed := func(ctx context.Context, w io.Writer) (int, error) {
				fed = true
				return feedOf(frames, FrameSize)(ctx, w)
			}
			built := false
			probabilities, err := detect(t.Context(), DetectConfig{Feed: feed, Scorer: scorer, Threads: threads},
				func(*network) { built = true })
			if err == nil || !strings.Contains(err.Error(), "Threads") || !strings.Contains(err.Error(), strconv.Itoa(threads)) {
				t.Errorf("Threads %d, scorer given: %t: expected an error naming Threads and %d, got %v", threads, scorer != nil, threads, err)
			}
			if probabilities != nil || fed || built {
				t.Errorf("Threads %d, scorer given: %t: probabilities returned: %t, feed called: %t, network built: %t",
					threads, scorer != nil, probabilities != nil, fed, built)
			}
		}
	}
}
