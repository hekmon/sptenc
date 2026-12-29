package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// The size TransNetV2 reads its frames at.
const (
	feedFramesTestWidth  = 48
	feedFramesTestHeight = 27
	feedFramesTestSize   = feedFramesTestWidth * feedFramesTestHeight * 3
)

// feedFramesTestTools skips the test without ffmpeg and returns a function running it, failing the
// test when it fails.
func feedFramesTestTools(t *testing.T) func(args ...string) {
	t.Helper()
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	return func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
}

// feedFramesWriter records what FeedFrames writes, checking every Write is one whole frame.
type feedFramesWriter struct {
	t      *testing.T
	frames bytes.Buffer
	writes int
}

func (w *feedFramesWriter) Write(p []byte) (int, error) {
	w.writes++
	if len(p) != feedFramesTestSize {
		w.t.Errorf("write %d: %d bytes instead of a frame of %d", w.writes, len(p), feedFramesTestSize)
	}
	return w.frames.Write(p)
}

// feedFramesBytes feeds the frames of path, failing the test on an error or a runtime error.
func feedFramesBytes(t *testing.T, path string, videoToolbox bool) (frames int, raw []byte) {
	t.Helper()
	w := &feedFramesWriter{t: t}
	frames, err := FeedFrames(t.Context(), FeedFramesConfig{
		Path: path, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: w,
		VideoToolboxDec: videoToolbox,
		RuntimeError:    func(err error) { t.Errorf("%s: unexpected runtime error: %s", filepath.Base(path), err) },
	})
	if err != nil {
		t.Fatalf("%s: %s", filepath.Base(path), err)
	}
	if w.frames.Len() != frames*feedFramesTestSize {
		t.Errorf("%s: %d frames returned, %d bytes written", filepath.Base(path), frames, w.frames.Len())
	}
	return frames, w.frames.Bytes()
}

// TestFeedFramesFontAttachment feeds for real the frames of a Matroska file holding a font declared
// font/ttf, an attachment of a codec ffmpeg does not know, which it warns of on two lines, the
// second one without a level: no runtime error, both lines given to debug. The second line was
// printed as an error by every detection of such a source.
func TestFeedFramesFontAttachment(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	dir := t.TempDir()
	font := filepath.Join(dir, "font.ttf")
	if err := os.WriteFile(font, []byte("a font file of the test"), 0o644); err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(dir, "font.mkv")
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-t", "0.5", "-c:v", "ffv1",
		"-attach", font, "-metadata:s:t:0", "mimetype=font/ttf", "-metadata:s:t:0", "filename=font.ttf", clip).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	var debugs []string
	frames, err := FeedFrames(t.Context(), FeedFramesConfig{
		Path: clip, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: io.Discard,
		Debug:        func(msg string) { debugs = append(debugs, msg) },
		RuntimeError: func(err error) { t.Errorf("unexpected runtime error: %s", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if frames != 12 {
		t.Errorf("expected 12 frames, got %d", frames)
	}
	if joined := strings.Join(debugs, "\n"); !strings.Contains(joined, "Could not find codec parameters") ||
		!strings.Contains(joined, "\nConsider increasing the value for the 'analyzeduration'") {
		t.Errorf("expected both lines of the warning given to debug, got:\n%s", joined)
	}
}

// TestFeedFramesCount feeds for real the frames of files whose timestamps do not fill the timeline
// at a constant rate: an MP4 whose video starts 0.5 s after its audio, and a Matroska file missing
// 12 frames in its middle. The frames written are those CountFrames counts (240 and 228), each of
// them one whole frame. Without -fps_mode passthrough, ffmpeg wrote 252 and 240 (see WHY
// -fps_mode passthrough in FeedFrames).
func TestFeedFramesCount(t *testing.T) {
	run := feedFramesTestTools(t)
	dir := t.TempDir()
	delayed := filepath.Join(dir, "delayed.mp4")
	run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=10", "-f", "lavfi", "-i", "sine=duration=10.5",
		"-filter_complex", "[0:v]setpts=PTS+0.5/TB[v]", "-map", "[v]", "-map", "1:a", "-c:v", "mpeg4", "-q:v", "5", "-c:a", "aac", delayed)
	hole := filepath.Join(dir, "hole.mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=10", "-vf", "select='not(between(n,100,111))'",
		"-fps_mode", "passthrough", "-c:v", "mpeg4", "-q:v", "5", hole)
	for _, tc := range []struct {
		path string
		want int
	}{{delayed, 240}, {hole, 228}} {
		counted, err := CountFrames(t.Context(), CountFramesConfig{Path: tc.path})
		if err != nil {
			t.Fatalf("%s: counting the frames: %s", filepath.Base(tc.path), err)
		}
		if counted.Nb != tc.want {
			t.Fatalf("%s: the clip was expected with %d frames, CountFrames counts %d", filepath.Base(tc.path), tc.want, counted.Nb)
		}
		if frames, _ := feedFramesBytes(t, tc.path, false); frames != counted.Nb {
			t.Errorf("%s: %d frames written, CountFrames counts %d", filepath.Base(tc.path), frames, counted.Nb)
		}
	}
}

// TestFeedFramesOffGrid feeds for real the frames of a clip whose video starts 20.83 ms after a
// FLAC audio in Matroska, its frames at 21, 63, 104 ms..., a third of them on the tick of their
// neighbour at 1/24 s: the frames of the clip itself, every one once, and no error line
// (feedFramesBytes fails the test on a runtime error). Without the frames numbered by their index,
// ffmpeg logged an error per shared tick (see WHY THE FRAMES ARE NUMBERED BY THEIR INDEX in
// FeedFrames).
func TestFeedFramesOffGrid(t *testing.T) {
	run := feedFramesTestTools(t)
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24", "-frames:v", "48", "-c:v", "ffv1", clip)
	audio := filepath.Join(dir, "audio.mka")
	run("-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "2.2", "-c:a", "flac", audio)
	offGrid := filepath.Join(dir, "offgrid.mkv")
	run("-itsoffset", "0.0208333", "-i", clip, "-i", audio, "-map", "0:v", "-map", "1:a", "-c", "copy", offGrid)
	wantFrames, want := feedFramesBytes(t, clip, false)
	if wantFrames != 48 {
		t.Fatalf("the clip: %d frames written instead of 48", wantFrames)
	}
	if frames, raw := feedFramesBytes(t, offGrid, false); frames != wantFrames || !bytes.Equal(raw, want) {
		t.Errorf("frames off the grid: %d frames written, want %d, the clip's: %t", frames, wantFrames, bytes.Equal(raw, want))
	}
}

// TestFeedFramesPixels feeds for real a clip of flat colours changing at known frames (red 0 to 6,
// green 7 to 13, blue 14 to 25, grey 26 to 37), 4:2:0 limited range declared with BT.709's matrix:
// every pixel of frame N is the colour of frame N of the source, within 4 codes. The test writes
// the stored codes itself, the BT.709 limited range codes of each colour rounded (Y, U, V: red 63,
// 102, 240; green 173, 42, 26; blue 32, 240, 118; grey 126, 128, 128), and checks that the clip
// decodes to them: made by ffmpeg's conversion from RGB, the clip stored red as 62, 102 or 103,
// 239, which the feed wrote as 250, 5 codes off. Measured with ffmpeg n9.0.2 on
// linux/amd64: 2 codes at most (red 253, green 254, blue 253, grey 126: see WHY FFMPEG'S DEFAULT
// CONVERSION TO RGB in FeedFrames). The same codes in a file declaring no matrix are converted
// with BT.601's (see WHY NO RELABELLING in FeedFrames): red came out (231, 0, 1), green (18, 255,
// 8).
func TestFeedFramesPixels(t *testing.T) {
	run := feedFramesTestTools(t)
	dir := t.TempDir()
	colours := []struct {
		name    string
		frames  int
		r, g, b int
	}{{"0xFF0000", 7, 255, 0, 0}, {"0x00FF00", 7, 0, 255, 0}, {"0x0000FF", 12, 0, 0, 255}, {"0x808080", 12, 128, 128, 128}}
	const width, height = 320, 240
	var planes bytes.Buffer
	for _, colour := range colours {
		y, u, v := feedFramesBT709(colour.r, colour.g, colour.b)
		for range colour.frames {
			planes.Write(bytes.Repeat([]byte{y}, width*height))
			planes.Write(bytes.Repeat([]byte{u}, width*height/4))
			planes.Write(bytes.Repeat([]byte{v}, width*height/4))
		}
	}
	yuv := filepath.Join(dir, "colours.yuv")
	if err := os.WriteFile(yuv, planes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// the range and the matrix are set on the frames: unlabelled, ffmpeg converted the codes into
	// those the file declares (red stored as 58, 105, 229)
	clip := filepath.Join(dir, "colours.mkv")
	run("-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", strconv.Itoa(width)+"x"+strconv.Itoa(height), "-framerate", "24", "-i", yuv,
		"-vf", "setparams=range=tv:colorspace=bt709", "-c:v", "ffv1",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv", clip)
	stored, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", clip,
		"-map", "0:v:0", "-f", "rawvideo", "-pix_fmt", "yuv420p", "pipe:1").Output()
	if err != nil {
		t.Fatalf("decoding the clip to its stored codes: %s", err)
	}
	if !bytes.Equal(stored, planes.Bytes()) {
		t.Fatalf("the clip does not decode to the codes written (%d bytes decoded, %d written)", len(stored), planes.Len())
	}
	frames, raw := feedFramesBytes(t, clip, false)
	if frames != 38 {
		t.Fatalf("%d frames written instead of 38", frames)
	}
	const tolerance = 4
	frame := 0
	for _, colour := range colours {
		for range colour.frames {
			worst := 0
			pixels := raw[frame*feedFramesTestSize : (frame+1)*feedFramesTestSize]
			for p := 0; p < len(pixels); p += 3 {
				for c, want := range []int{colour.r, colour.g, colour.b} {
					worst = max(worst, feedFramesAbs(int(pixels[p+c])-want))
				}
			}
			if worst > tolerance {
				t.Errorf("frame %d: expected %s within %d codes, a component is %d codes off (first pixel %v)",
					frame, colour.name, tolerance, worst, pixels[:3])
			}
			frame++
		}
	}
}

// feedFramesBT709 returns the BT.709 limited range codes of an 8-bit RGB colour, rounded:
// Y = 16 + 219*Y', U = 128 + 224*(B'-Y')/1.8556, V = 128 + 224*(R'-Y')/1.5748, where
// Y' = 0.2126*R' + 0.7152*G' + 0.0722*B' and R', G', B' are the components over 255.
func feedFramesBT709(r, g, b int) (y, u, v byte) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	luma := 0.2126*rf + 0.7152*gf + 0.0722*bf
	return byte(math.Round(16 + 219*luma)), byte(math.Round(128 + 224*(bf-luma)/1.8556)), byte(math.Round(128 + 224*(rf-luma)/1.5748))
}

func feedFramesAbs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// TestFeedFramesPropertiesChange feeds for real H.264 clips whose second part (frames 14 to 37)
// declares other properties than the first: a colour description appearing is accepted, the bytes
// those of each part fed on its own; a range, a matrix, a picture size and a pixel format changing
// fail with pictureChange's errors, which stop the scene detection before anything is encoded.
// Skipped without libx264.
func TestFeedFramesPropertiesChange(t *testing.T) {
	run := feedFramesTestTools(t)
	dir := t.TempDir()
	x264 := []string{"-c:v", "libx264", "-qp", "10", "-g", "12", "-bf", "0"}
	twoParts := func(name, firstBSF, secondBSF, secondFilter string) (path string, parts []string) {
		for i, part := range []struct{ source, filter, bsf string }{
			{"testsrc2=size=320x240:rate=24", "format=yuv420p,setsar=1", firstBSF},
			{"testsrc=size=320x240:rate=24", secondFilter, secondBSF},
		} {
			parts = append(parts, filepath.Join(dir, name+"_"+strconv.Itoa(i)+".ts"))
			args := append([]string{"-f", "lavfi", "-i", part.source, "-frames:v", strconv.Itoa(14 + 10*i), "-vf", part.filter}, x264...)
			if part.bsf != "" {
				args = append(args, "-bsf:v", part.bsf)
			}
			if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, append(append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...), parts[i])...).CombinedOutput(); err != nil {
				t.Skipf("can not make the H.264 clips (libx264 needed): %s\n%s", err, output)
			}
		}
		path = filepath.Join(dir, name+".ts")
		run("-i", "concat:"+strings.Join(parts, "|"), "-map", "0:v:0", "-c", "copy", path)
		return
	}
	const (
		h264BT601 = "h264_metadata=colour_primaries=6:transfer_characteristics=6:matrix_coefficients=6"
		h264BT709 = "h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1"
		sameKind  = "format=yuv420p,setsar=1"
	)
	// accepted, and fed as each part is
	source, parts := twoParts("colour_description", "", h264BT709, sameKind)
	frames, raw := feedFramesBytes(t, source, false)
	var each []byte
	for _, part := range parts {
		_, partRaw := feedFramesBytes(t, part, false)
		each = append(each, partRaw...)
	}
	if frames != 38 || !bytes.Equal(raw, each) {
		t.Errorf("colour description appearing: %d frames, the same bytes as each part fed on its own: %t", frames, bytes.Equal(raw, each))
	}
	// refused
	for _, tc := range []struct{ name, firstBSF, secondBSF, secondFilter, want string }{
		{"range", "", "h264_metadata=video_full_range_flag=1", sameKind, "changes its range (tv to pc) mid-stream"},
		{"matrix", h264BT601, h264BT709, sameKind, "changes its matrix (smpte170m to bt709) mid-stream"},
		{"size", "", "", "format=yuv420p,scale=352:288,setsar=1", "changes its picture size or pixel format mid-stream (320x240 to 352x288)"},
		{"pixel format", "", "", "format=yuv422p,setsar=1", "changes its picture size or pixel format mid-stream"},
	} {
		source, _ := twoParts(strings.ReplaceAll(tc.name, " ", "_"), tc.firstBSF, tc.secondBSF, tc.secondFilter)
		frames, err := FeedFrames(t.Context(), FeedFramesConfig{Path: source, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: io.Discard})
		if err == nil {
			t.Errorf("%s change: expected an error, got %d frames", tc.name, frames)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s change: expected %q in the error, got %s", tc.name, tc.want, err)
		}
	}
}

// feedFramesLongClip makes a clip of 2400 frames, far more than the pipes between ffmpeg and
// FeedFrames hold: an ffmpeg left behind with nobody reading would block.
func feedFramesLongClip(t *testing.T, run func(args ...string)) string {
	t.Helper()
	clip := filepath.Join(t.TempDir(), "long-"+strconv.FormatInt(time.Now().UnixNano(), 36)+".mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=100", "-c:v", "mpeg4", "-q:v", "10", clip)
	return clip
}

// feedFramesStoppingWriter calls stop on its write number at (from 1) and returns what it returns.
type feedFramesStoppingWriter struct {
	at, writes int
	stop       func() error
}

func (w *feedFramesStoppingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.at {
		if err := w.stop(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// feedFramesHeldContext is a context whose cancellation reaches the contexts derived from it only
// when the test releases it: context.WithCancelCause registers a derived context through its
// AfterFunc method, which holds the function instead of running it. Its Done is closed, and its
// Err and cause set, by cancel; the derived contexts are cancelled by release. It embeds a context
// of context.WithCancelCause, whose Err it gives and whose cause context.Cause finds through Value;
// its Done is its own, closed after that context is cancelled, so that context.WithCancelCause
// does not register a derived context with the embedded one but through AfterFunc.
type feedFramesHeldContext struct {
	context.Context
	cancelCause context.CancelCauseFunc
	done        chan struct{}
	mu          sync.Mutex
	held        []func()
}

func newFeedFramesHeldContext() *feedFramesHeldContext {
	inner, cancelCause := context.WithCancelCause(context.Background())
	return &feedFramesHeldContext{Context: inner, cancelCause: cancelCause, done: make(chan struct{})}
}

func (c *feedFramesHeldContext) Done() <-chan struct{} { return c.done }

// cancel closes Done, Err and the cause (context.Canceled when nil) set first as the
// context.Context contract requires, and runs none of the functions held.
func (c *feedFramesHeldContext) cancel(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Context.Err() == nil {
		c.cancelCause(cause)
		close(c.done)
	}
}

func (c *feedFramesHeldContext) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := len(c.held)
	c.held = append(c.held, f)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		held := c.held[i] != nil
		c.held[i] = nil
		return held
	}
}

// release runs the functions held and not stopped, which cancel the derived contexts.
func (c *feedFramesHeldContext) release() {
	c.mu.Lock()
	held := c.held
	c.held = make([]func(), len(held))
	c.mu.Unlock()
	for _, f := range held {
		if f != nil {
			f()
		}
	}
}

// feedFramesModuleGoroutines returns the stacks of the goroutines running code of this module or
// started by it, by their header ("goroutine 42"), the caller's excepted.
func feedFramesModuleGoroutines() map[string]string {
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

// TestFeedFramesStop stops for real the feed of a long clip: the writer failing on its fifth frame,
// the context cancelled on the third one, the context cancelled while the writer stalls (the reader
// of a child process which stopped reading), and the context cancelled on the third frame with its
// cancellation held from the context FeedFrames derives from it (a context type with an AfterFunc
// method, feedFramesHeldContext, released only once FeedFrames has returned): the order in which a
// Write returns on the caller's Done before the derived context is cancelled, which the standard
// library's contexts give only now and then. Held so, the context is also cancelled with a cause of
// its own, which the error must wrap, and on the last frame of a clip of 3, after which the next
// read finds the end of the stream: a check of the caller's context made before each Write instead
// of after it let that call end without an error. Each call returns promptly with its cause (the
// writer's error, context.Canceled, the caller's own cause), nothing is written after it, the
// ffmpeg process is gone (reaped, processLeft: ps does not know it anymore, not even as a zombie,
// and on windows no process has its PID, or it has ended and the test holds no handle on it; the
// clip of 3 frames may be written whole and its
// ffmpeg gone before the last Write looks for it, which is then not checked) and no goroutine is
// left: neither more goroutines than before the clip was made (taken after it, the count held a
// goroutine of its ffmpeg run still ending, which hid one left by FeedFrames), nor any goroutine
// running code of this module or started by it that was not there before. Skipped on Unix without
// pgrep and ps.
func TestFeedFramesStop(t *testing.T) {
	run := feedFramesTestTools(t)
	needsProcessTools(t)
	errWriter := errors.New("the reader is gone")
	standard := func(parent context.Context) (context.Context, func(), func()) {
		ctx, cancel := context.WithCancel(parent)
		return ctx, cancel, cancel
	}
	ownCause := errors.New("the caller's own cause")
	held := func(cause error) func(context.Context) (context.Context, func(), func()) {
		return func(context.Context) (context.Context, func(), func()) {
			ctx := newFeedFramesHeldContext()
			cancel := func() { ctx.cancel(cause) }
			return ctx, cancel, func() { cancel(); ctx.release() }
		}
	}
	cancelInWrite := func(ctx context.Context, cancel func()) error {
		cancel()
		<-ctx.Done()
		return nil
	}
	for _, tc := range []struct {
		name        string
		clipFrames  int // 0 for the long clip
		context     func(parent context.Context) (ctx context.Context, cancel, cleanup func())
		at          int
		stop        func(ctx context.Context, cancel func()) error
		wantErr     error
		wantWritten int
	}{
		{"writer error", 0, standard, 5, func(context.Context, func()) error { return errWriter }, errWriter, 4},
		{"context cancelled", 0, standard, 3, func(_ context.Context, cancel func()) error { cancel(); return nil }, context.Canceled, 3},
		{"context cancelled while the writer stalls", 0, standard, 3, func(ctx context.Context, cancel func()) error {
			time.AfterFunc(300*time.Millisecond, cancel)
			<-ctx.Done()
			return nil
		}, context.Canceled, 3},
		{"context cancelled, its derived context not yet", 0, held(nil), 3, cancelInWrite, context.Canceled, 3},
		{"context cancelled with its own cause, its derived context not yet", 0, held(ownCause), 3, cancelInWrite, ownCause, 3},
		{"context cancelled on the last frame, its derived context not yet", 3, held(nil), 3, cancelInWrite, context.Canceled, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goroutines := runtime.NumGoroutine()
			moduleBefore := feedFramesModuleGoroutines()
			var clip string
			if tc.clipFrames == 0 {
				clip = feedFramesLongClip(t, run)
			} else {
				clip = filepath.Join(t.TempDir(), "short-"+strconv.FormatInt(time.Now().UnixNano(), 36)+".mkv")
				run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24", "-frames:v", strconv.Itoa(tc.clipFrames), "-c:v", "ffv1", clip)
			}
			ctx, cancel, cleanup := tc.context(t.Context())
			defer cleanup()
			// the ffmpeg reading the clip, looked for while it feeds the frames
			var found []testProcess
			var findErr error
			w := &feedFramesStoppingWriter{at: tc.at}
			w.stop = func() error {
				found, findErr = ffmpegReading(clip)
				return tc.stop(ctx, cancel)
			}
			type result struct {
				frames int
				err    error
			}
			done := make(chan result, 1)
			start := time.Now()
			go func() {
				frames, err := FeedFrames(ctx, FeedFramesConfig{Path: clip, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: w,
					RuntimeError: func(err error) { t.Errorf("unexpected runtime error: %s", err) }})
				done <- result{frames, err}
			}()
			var res result
			select {
			case res = <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("FeedFrames did not return within 20 s")
			}
			elapsed := time.Since(start)
			if !errors.Is(res.err, tc.wantErr) {
				t.Errorf("expected the error to be %v, got %v", tc.wantErr, res.err)
			}
			if res.frames != tc.wantWritten || w.writes != tc.at {
				t.Errorf("expected %d frames written and %d writes, got %d and %d", tc.wantWritten, tc.at, res.frames, w.writes)
			}
			if elapsed > 3*time.Second {
				t.Errorf("FeedFrames took %v to return", elapsed)
			}
			if findErr != nil && tc.clipFrames == 0 {
				t.Fatalf("no ffmpeg process found while it was feeding the frames: %s", findErr)
			}
			if findErr == nil {
				if state, left := processLeft(t, found[0]); left {
					t.Errorf("the ffmpeg process %s is still there (state %s)", found[0], state)
				}
			}
			left := func() (stacks []string) {
				for header, stack := range feedFramesModuleGoroutines() {
					if _, before := moduleBefore[header]; !before {
						stacks = append(stacks, stack)
					}
				}
				return
			}
			for deadline := time.Now().Add(time.Second); (runtime.NumGoroutine() > goroutines || len(left()) > 0) && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if n := runtime.NumGoroutine(); n > goroutines {
				t.Errorf("%d goroutines left after FeedFrames, %d before", n, goroutines)
			}
			if stacks := left(); len(stacks) > 0 {
				t.Errorf("%d goroutines of this module left after FeedFrames:\n%s", len(stacks), strings.Join(stacks, "\n\n"))
			}
		})
	}
}

// TestFeedFramesReport feeds for real a long clip: the frames reported only go up, end at the
// number of frames returned, and come at most once per StatsPeriod (plus the final one).
func TestFeedFramesReport(t *testing.T) {
	run := feedFramesTestTools(t)
	clip := feedFramesLongClip(t, run)
	var reports []int
	start := time.Now()
	frames, err := FeedFrames(t.Context(), FeedFramesConfig{Path: clip, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: io.Discard,
		FramesReport: func(frames int) { reports = append(reports, frames) }})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if frames != 2400 {
		t.Errorf("%d frames written instead of 2400", frames)
	}
	if len(reports) == 0 || reports[len(reports)-1] != frames {
		t.Fatalf("the reports %v do not end at %d", reports, frames)
	}
	for i := 1; i < len(reports); i++ {
		if reports[i] <= reports[i-1] {
			t.Errorf("report %d goes from %d to %d", i, reports[i-1], reports[i])
		}
	}
	if limit := int(elapsed/StatsPeriod) + 2; len(reports) > limit {
		t.Errorf("%d reports in %v, more than one per %v (%d at most)", len(reports), elapsed, StatsPeriod, limit)
	}
}

// TestFeedFramesLimitedGray feeds for real gray pictures in limited range, 8 and 10 bits, FFV1 and HEVC:
// their frames are, byte for byte, those of the same pictures in 4:2:0 with a neutral chroma, whether
// the caller gives their range or not. Read as ffmpeg reads them, as full range ones, their black came
// out dark gray, and the scene detection saw another film than the one a GPU decodes. Monochrome AV1
// gives the same frames decoded by NVDEC, where there is one. Gray in full range, or declaring no range,
// and 4:2:0 get no filter.
func TestFeedFramesLimitedGray(t *testing.T) {
	run := feedFramesTestTools(t)
	hevcColorsEncoders(t, t.Context(), HEVCEncoderLibx265)
	dir := t.TempDir()
	clip := func(name, pixFmt, filter string, encode ...string) string {
		path := filepath.Join(dir, name+".mkv")
		run(append(append([]string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "6", "-vf", "format=" + pixFmt + ",setparams=range=tv," + filter}, encode...), path)...)
		return path
	}
	feed := func(path string, gray GrayRange, nvdec bool) (raw []byte, command string) {
		t.Helper()
		w := &feedFramesWriter{t: t}
		if _, err := FeedFrames(t.Context(), FeedFramesConfig{Path: path, Width: feedFramesTestWidth, Height: feedFramesTestHeight, Output: w,
			GrayRange: gray, NVDec: nvdec, Debug: func(msg string) {
				if strings.HasPrefix(msg, "Feed frames with: ") {
					command = msg
				}
			}}); err != nil {
			t.Fatalf("%s: %s", filepath.Base(path), err)
		}
		return w.frames.Bytes(), command
	}
	ffv1, lossless := []string{"-c:v", "ffv1"}, []string{"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "lossless=1:log-level=none"}
	neutral, neutral10 := "lutyuv=u=128:v=128", "lutyuv=u=512:v=512"
	yuv, yuv10 := clip("yuv", "yuv420p", neutral, ffv1...), clip("yuv10", "yuv420p10le", neutral10, ffv1...)
	for _, tc := range []struct {
		name, gray, yuv string
	}{
		{"8-bit FFV1", clip("gray", "yuv420p", "extractplanes=y", ffv1...), yuv},
		{"10-bit FFV1", clip("gray10", "yuv420p10le", "extractplanes=y", ffv1...), yuv10},
		{"8-bit HEVC", clip("gray_hevc", "yuv420p", "extractplanes=y", lossless...), yuv},
	} {
		if video := probeVideo(t, t.Context(), tc.gray); !IsGray(video.PixFmt) || video.ColorRange != "tv" {
			t.Fatalf("%s: the clip holds %s pictures declaring %q, want gray and tv", tc.name, video.PixFmt, video.ColorRange)
		}
		want, _ := feed(tc.yuv, "", false)
		for _, known := range []GrayRange{"", GrayRangeLimited} {
			if got, _ := feed(tc.gray, known, false); len(want) != 6*feedFramesTestSize || !bytes.Equal(got, want) {
				t.Errorf("%s, its range given as %q: the frames are not those of the same pictures in 4:2:0", tc.name, known)
			}
		}
	}
	full, undeclared := filepath.Join(dir, "full.mkv"), filepath.Join(dir, "undeclared.nut")
	run("-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,format=gray", "-frames:v", "2", "-c:v", "ffv1", full)
	run("-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,format=gray", "-frames:v", "2", "-c:v", "ffv1", undeclared)
	for _, path := range []string{yuv, full, undeclared} {
		if _, command := feed(path, "", false); !strings.Contains(command, shellescape.QuoteCommand([]string{"-vf", frameIndexTimestamps, "-fps_mode"})) {
			t.Errorf("%s: want the numbering of the frames as the only filter, got\n%s", filepath.Base(path), command)
		}
	}
	t.Run("NVDEC", func(t *testing.T) {
		hevcColorsEncoders(t, t.Context(), AV1EncoderLibaom)
		for _, pixFmt := range []string{"yuv420p", "yuv420p10le"} {
			mono := clip("mono_"+pixFmt, pixFmt, "extractplanes=y", "-c:v", "libaom-av1", "-cpu-used", "8", "-crf", "10")
			if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-hwaccel", "cuda",
				"-hwaccel_output_format", "cuda", "-i", mono, "-f", "null", "-").CombinedOutput(); err != nil {
				t.Skipf("NVDEC does not decode the clip here: %s\n%s", err, output)
			}
			want, _ := feed(mono, "", false)
			got, command := feed(mono, "", true)
			if !strings.Contains(command, "-hwaccel cuda") {
				t.Fatalf("the clip was not given to NVDEC:\n%s", command)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s: NVDEC's frames are not those of the software decode", pixFmt)
			}
		}
	})
}

// TestFeedFramesVideoToolbox feeds for real an 8-bit H.264 clip decoded by VideoToolbox: the bytes
// are those of a software decode. Skipped without VideoToolbox (checked by decoding the clip to
// VideoToolbox surfaces, which does not fall back to software) or libx264.
func TestFeedFramesVideoToolbox(t *testing.T) {
	feedFramesTestTools(t)
	if runtime.GOOS != "darwin" {
		t.Skip("VideoToolbox is macOS only")
	}
	clip := filepath.Join(t.TempDir(), "h264.mkv")
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24:duration=2", "-vf", "format=yuv420p",
		"-c:v", "libx264", "-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", clip).CombinedOutput(); err != nil {
		t.Skipf("can not make the H.264 clip (libx264 needed): %s\n%s", err, output)
	}
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin",
		"-hwaccel", "videotoolbox", "-hwaccel_output_format", "videotoolbox_vld", "-i", clip, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Skipf("VideoToolbox does not decode the clip here: %s\n%s", err, output)
	}
	softwareFrames, software := feedFramesBytes(t, clip, false)
	hardwareFrames, hardware := feedFramesBytes(t, clip, true)
	if softwareFrames != 48 || hardwareFrames != softwareFrames || !bytes.Equal(hardware, software) {
		t.Errorf("decoded by VideoToolbox, %d frames, the bytes of the software decode (%d frames): %t",
			hardwareFrames, softwareFrames, bytes.Equal(hardware, software))
	}
}

// Lines of ffmpeg n9.0.1 at -loglevel level+warning: the changes pictureChange refuses fail the
// feed, the other warnings go to debug, the errors to runtimeError. A line without a level goes
// where the line before it went: after a warning to debug (the second line of libavformat's warning
// on an attachment of a codec it does not know, ffmpeg 9.0.2), after an error to runtimeError, and
// first to runtimeError.
func TestFeedFramesLogs(t *testing.T) {
	const (
		accepted = "[graph -1 input from stream 0:0 @ 0x7a97025bc0] [warning] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333"
		refused  = "[graph -1 input from stream 0:0 @ 0x7763031bc0] [warning] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 352 h: 288 fmt: 0 csp: unknown range: unknown alpha: unspecified pts_time: 0.583333"
		onTheFly = "[graph -1 input from stream 0:0 @ 0x7a97025bc0] [warning] Changing video frame properties on the fly is not supported by all filters."
		scaler   = "[swscaler @ 0x75f2ad4000] [warning] deprecated pixel format used, make sure you did set range correctly"
		decoder  = "[mpeg2video @ 0x74d8c51500] [error] Failed setup for format videotoolbox_vld: hwaccel initialisation returned error."
		noCtx    = "[error] Unrecognized option 'hwaccel videotoolbox'."
		noLevel  = "some library writing to stderr"
		unknown  = "[in#0/matroska,webm @ 0x64b1662cbf00] [warning] Could not find codec parameters for stream 1 (Attachment: none): unknown codec"
		consider = "Consider increasing the value for the 'analyzeduration' (0) and 'probesize' (5000000) options"
	)
	for name, tc := range map[string]struct {
		lines            []string
		wantErr          bool
		debugs, runtimes int
	}{
		"change accepted": {[]string{onTheFly, accepted}, false, 1, 0},
		"change refused":  {[]string{onTheFly, refused, accepted}, true, 1, 0},
		"warnings":        {[]string{scaler}, false, 1, 0},
		"errors":          {[]string{decoder, noCtx, noLevel}, false, 0, 3},
		"no level first":  {[]string{noLevel, scaler}, false, 1, 1},
		"a warning on two lines, then an error on two lines": {[]string{unknown, consider, decoder, consider}, false, 2, 2},
		"a warning on two lines after a change":              {[]string{onTheFly, accepted, unknown, consider}, false, 3, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var debugs, runtimes int
			err := feedFramesLogs(io.NopCloser(strings.NewReader(strings.Join(tc.lines, "\n")+"\n")),
				masterPictureChangeReasons, func(string) { debugs++ }, func(error) { runtimes++ })
			if (err != nil) != tc.wantErr {
				t.Errorf("expected an error: %t, got %v", tc.wantErr, err)
			}
			if debugs != tc.debugs || runtimes != tc.runtimes {
				t.Errorf("expected %d debug and %d runtime error lines, got %d and %d", tc.debugs, tc.runtimes, debugs, runtimes)
			}
		})
	}
}
