package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/transnetv2"
)

// brightnessScorer stands for the network: the probability it gives each frame of a window is
// the frame's brightness, the mean of its bytes over 255. It is derived from the frame received,
// so that a test can tell which frame of the source each probability belongs to.
func brightnessScorer(window []byte) []float32 {
	out := make([]float32, transnetv2.Window)
	for j := range out {
		frame := window[j*transnetv2.FrameSize : (j+1)*transnetv2.FrameSize]
		sum := 0
		for _, b := range frame {
			sum += int(b)
		}
		out[j] = float32(float64(sum) / float64(len(frame)) / 255)
	}
	return out
}

// inProcess runs the network as transnetv2.Detect runs it in this process, scorer standing for
// it: what DetectScenesTransNetV2 is given to run the network with, in the tests of the feed, the
// cuts and the threshold.
func inProcess(scorer transnetv2.Scorer) func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
	return func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
		config.Scorer = scorer
		return transnetv2.Detect(ctx, config)
	}
}

// markersClip writes an FFV1 clip of n grey frames at 24 fps, 64x36: dark ones (a pattern of
// each scene, under 50 of 255, far below the floor once fed) and, at the indexes of markers, a
// flat frame of the level given. A marker is the last frame of its shot, as TransNetV2 scores it:
// the cut is on the frame after it.
func markersClip(t *testing.T, n int, markers map[int]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "markers.mkv")
	encodeMarkers(t, path, 64, 36, n, markers, "-c:v", "ffv1", "-pix_fmt", "yuv420p")
	return path
}

// markersFrames returns the frames of markersClip at the size given, in grey, one byte a pixel.
func markersFrames(width, height, n int, markers map[int]byte) []byte {
	var raw bytes.Buffer
	scene := 0
	for i := range n {
		level, marker := markers[i]
		for y := range height {
			for x := range width {
				if marker {
					raw.WriteByte(level)
				} else {
					raw.WriteByte(byte((x*3 + y*5 + scene*17) % 50))
				}
			}
		}
		if marker {
			scene++
		}
	}
	return raw.Bytes()
}

// encodeMarkers writes the frames of markersFrames to path at 24 fps, with the output arguments
// given (codec, pixel format, colour description), skipping the test without ffmpeg and failing
// it when ffmpeg fails.
func encodeMarkers(t *testing.T, path string, width, height, n int, markers map[int]byte, outputArgs ...string) {
	t.Helper()
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	args := []string{"-loglevel", "error", "-nostdin", "-y",
		"-f", "rawvideo", "-pix_fmt", "gray", "-s", fmt.Sprintf("%dx%d", width, height), "-r", "24", "-i", "pipe:0"}
	cmd := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, append(append(args, outputArgs...), path)...)
	cmd.Stdin = bytes.NewReader(markersFrames(width, height, n, markers))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", path, err, output)
	}
}

func scenesFramesOf(scenes []ffmpeg.Scene) []int {
	frames := make([]int, len(scenes))
	for i, scene := range scenes {
		frames[i] = scene.Frame
	}
	return frames
}

// TestDetectScenesTransNetV2 runs the real ffmpeg feed into the windows of the detection on a clip
// whose cuts are known, the network replaced by brightnessScorer: it derives each probability
// from the frame it receives, so the cuts coming out on the frame after each marker prove that
// frame N of the source is frame N of the cut list, through windows of 100 frames every 50. The
// threshold keeps the scenes whose score reaches it, and each reported score, handed back as a
// threshold, gives the same scenes again.
func TestDetectScenesTransNetV2(t *testing.T) {
	const n = 180
	path := markersClip(t, n, map[int]byte{23: 255, 61: 150, 100: 200, 151: 120})
	var fed, scored atomic.Int64
	detect := func(threshold float64) []ffmpeg.Scene {
		t.Helper()
		scenes, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{
			Path:                path,
			Threshold:           threshold,
			FrameRate:           "24",
			RunNetwork:          inProcess(brightnessScorer),
			RuntimeError:        func(err error) { t.Errorf("unexpected runtime error: %s", err) },
			FramesFedReport:     func(frames int) { fed.Store(int64(frames)) },
			ProbabilitiesReport: func(probabilities int) { scored.Store(int64(probabilities)) },
		})
		if err != nil {
			t.Fatalf("threshold %v: %s", threshold, err)
		}
		return scenes
	}
	all := detect(transnetv2.ProbabilityFloor)
	if frames := scenesFramesOf(all); !slices.Equal(frames, []int{24, 62, 101, 152}) {
		t.Fatalf("expected the cuts at frames [24 62 101 152], got %v (%+v)", frames, all)
	}
	if fed.Load() != n || scored.Load() != n {
		t.Errorf("expected the last reports to be %d frames fed and %d scored, got %d and %d", n, n, fed.Load(), scored.Load())
	}
	for _, scene := range all {
		start, err := core.FramesDuration(scene.Frame, "24")
		if err != nil {
			t.Fatal(err)
		}
		if scene.Start != start {
			t.Errorf("frame %d: expected the start %v, got %v", scene.Frame, start, scene.Start)
		}
		if rounded := math.Round(scene.Score*1e4) / 1e4; scene.Score != rounded || scene.Score < transnetv2.ProbabilityFloor || scene.Score > 1 {
			t.Errorf("frame %d: score %v is not a probability rounded to 4 decimals", scene.Frame, scene.Score)
		}
	}
	// the brighter the marker, the higher the score
	if !(all[0].Score > all[2].Score && all[2].Score > all[1].Score && all[1].Score > all[3].Score) {
		t.Errorf("scores out of the markers' order: %+v", all)
	}
	// filtered by score: the 150 marker's score keeps it and the brighter ones
	if frames := scenesFramesOf(detect(all[1].Score)); !slices.Equal(frames, []int{24, 62, 101}) {
		t.Errorf("at the score of frame 62, expected the cuts [24 62 101], got %v", frames)
	}
	if frames := scenesFramesOf(detect(all[1].Score + 0.0001)); !slices.Equal(frames, []int{24, 101}) {
		t.Errorf("just above the score of frame 62, expected the cuts [24 101], got %v", frames)
	}
	// detecting again with the threshold reported for a scene, its score as printed, gives the same
	// scenes
	for _, scene := range all {
		printed, err := strconv.ParseFloat(FormatSceneThreshold(scene.Score), 64)
		if err != nil {
			t.Fatal(err)
		}
		var want []ffmpeg.Scene
		for _, other := range all {
			if other.Score >= scene.Score {
				want = append(want, other)
			}
		}
		if got := detect(printed); !slices.Equal(got, want) {
			t.Errorf("threshold %v reported for frame %d: expected %+v, got %+v", printed, scene.Frame, want, got)
		}
	}
}

// TestDetectScenesTransNetV2NeedsRunNetwork: without RunNetwork, the detection fails naming the
// field before ffmpeg is started: the feed, which reports its command line to Debug before it
// starts ffmpeg, never ran (nothing reported, on any callback), and nothing ran the network in
// this process instead.
func TestDetectScenesTransNetV2NeedsRunNetwork(t *testing.T) {
	var reported []string
	scenes, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{
		Path: filepath.Join(t.TempDir(), "clip.mkv"), Threshold: 0.5, FrameRate: "24",
		Debug:               func(msg string) { reported = append(reported, "debug: "+msg) },
		RuntimeError:        func(err error) { reported = append(reported, "runtime error: "+err.Error()) },
		FramesFedReport:     func(frames int) { reported = append(reported, fmt.Sprintf("%d frames fed", frames)) },
		ProbabilitiesReport: func(n int) { reported = append(reported, fmt.Sprintf("%d probabilities", n)) },
	})
	if err == nil || !strings.Contains(err.Error(), "RunNetwork") {
		t.Errorf("expected an error naming RunNetwork, got %v (scenes %+v)", err, scenes)
	}
	if len(reported) > 0 {
		t.Errorf("the detection went on without RunNetwork:\n%s", strings.Join(reported, "\n"))
	}
}

// TestDetectScenesTransNetV2Failures: a feed failure and a refused mid-stream change fail the
// detection with their cause, and the inputs are checked.
func TestDetectScenesTransNetV2Failures(t *testing.T) {
	t.Run("feed failure", func(t *testing.T) {
		if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
			t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
		}
		path := filepath.Join(t.TempDir(), "notavideo.mkv")
		if err := os.WriteFile(path, []byte("not a video"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{Path: path, Threshold: 0.5, FrameRate: "24",
			RunNetwork: inProcess(brightnessScorer)})
		if err == nil || !strings.Contains(err.Error(), "frames feed failed after 0 frames") ||
			!strings.Contains(err.Error(), "error during "+ffmpeg.FFMPEGBinary+" execution") {
			t.Errorf("expected ffmpeg's failure, got %v", err)
		}
	})
	t.Run("picture size change", func(t *testing.T) {
		if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
			t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
		}
		dir := t.TempDir()
		var parts []string
		for i, size := range []string{"320x240", "160x120"} {
			part := filepath.Join(dir, "part"+strconv.Itoa(i)+".ts")
			if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
				"-f", "lavfi", "-i", "testsrc=size="+size+":rate=24:duration=1", "-vf", "format=yuv420p,setsar=1",
				"-c:v", "mpeg2video", "-q:v", "2", "-g", "12", "-bf", "0", part).CombinedOutput(); err != nil {
				t.Fatalf("failed to make %s: %s\n%s", part, err, output)
			}
			parts = append(parts, part)
		}
		path := filepath.Join(dir, "sizechange.ts")
		if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
			"-i", "concat:"+strings.Join(parts, "|"), "-map", "0:v:0", "-c", "copy", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", path, err, output)
		}
		scenes, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{Path: path, Threshold: 0.5, FrameRate: "24",
			RunNetwork: inProcess(brightnessScorer)})
		if err == nil {
			t.Errorf("expected an error, got the scenes %+v", scenes)
		} else if !strings.Contains(err.Error(), "changes its picture size or pixel format mid-stream (320x240 to 160x120)") {
			t.Errorf("expected the change reported, got %s", err)
		}
	})
	t.Run("inputs", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			config TransNetV2ScenesConfig
			want   string
		}{
			{"no path", TransNetV2ScenesConfig{Threshold: 0.5, FrameRate: "24"}, "input path cannot be empty"},
			{"under the floor", TransNetV2ScenesConfig{Path: "x.mkv", Threshold: 0.2, FrameRate: "24"}, "must be between 0.3 and 1"},
			{"above 1", TransNetV2ScenesConfig{Path: "x.mkv", Threshold: 1.5, FrameRate: "24"}, "must be between 0.3 and 1"},
			{"NaN", TransNetV2ScenesConfig{Path: "x.mkv", Threshold: math.NaN(), FrameRate: "24"}, "must be between 0.3 and 1"},
			{"no frame rate", TransNetV2ScenesConfig{Path: "x.mkv", Threshold: 0.5}, "invalid frame rate"},
		} {
			if _, err := DetectScenesTransNetV2(t.Context(), tc.config); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: expected an error containing %q, got %v", tc.name, tc.want, err)
			}
		}
	})
}

// sptencGoroutines returns the stacks of the goroutines running code of sptenc or started by it,
// by their header ("goroutine 42"), the caller's excepted.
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

// TestDetectScenesTransNetV2Cancel cancels for real the detection of a clip while a window is
// being scored (the scorer blocked until released): the detection waits for that window, then
// ends with the context's error, the scorer is not called again, ffmpeg is reaped (ps does not
// know its PID anymore, not even as a zombie) and no goroutine is left: neither more goroutines
// than before the clip was made (taken after it, the count held a goroutine of its ffmpeg run
// still ending, which hid one left by the detection), nor any goroutine running code of sptenc or
// started by it that was not there before. Skipped without pgrep and ps.
func TestDetectScenesTransNetV2Cancel(t *testing.T) {
	for _, bin := range []string{"pgrep", "ps"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	goroutines := runtime.NumGoroutine()
	sptencBefore := sptencGoroutines()
	path := markersClip(t, 400, map[int]byte{23: 255, 161: 200, 301: 220})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	scorer := func(window []byte) []float32 {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return brightnessScorer(window)
	}
	done := make(chan error, 1)
	go func() {
		_, err := DetectScenesTransNetV2(ctx, TransNetV2ScenesConfig{Path: path, Threshold: 0.5, FrameRate: "24", RunNetwork: inProcess(scorer),
			RuntimeError: func(err error) { t.Errorf("unexpected runtime error: %s", err) }})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the detection ended before its first window: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("no window scored within 20 s")
	}
	output, err := exec.Command("pgrep", "-f", path).Output()
	if err != nil {
		t.Fatalf("no ffmpeg process found while the first window was scored: %s", err)
	}
	pids := strings.Fields(string(output))
	cancel()
	// the window in progress is awaited: nothing returns while it is scored
	select {
	case err := <-done:
		t.Fatalf("the detection returned while its window was still scored: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the detection did not return within 20 s of the release")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected the cancellation, got %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the scorer was called %d times, once expected", n)
	}
	for _, pid := range pids {
		if output, err := exec.Command("ps", "-o", "stat=", "-p", pid).Output(); err == nil {
			t.Errorf("the ffmpeg process %s is still there (state %s)", pid, strings.TrimSpace(string(output)))
		}
	}
	left := func() (stacks []string) {
		for header, stack := range sptencGoroutines() {
			if _, before := sptencBefore[header]; !before {
				stacks = append(stacks, stack)
			}
		}
		return
	}
	for deadline := time.Now().Add(time.Second); (runtime.NumGoroutine() > goroutines || len(left()) > 0) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > goroutines {
		t.Errorf("%d goroutines left after the detection, %d before", n, goroutines)
	}
	if stacks := left(); len(stacks) > 0 {
		t.Errorf("%d goroutines of sptenc left after the detection:\n%s", len(stacks), strings.Join(stacks, "\n\n"))
	}
}

// TestTransNetV2ReusableThreshold_RoundingBoundaries: a score is its own reusable threshold, on
// scores sitting on rounding boundaries. Each cut is one frame of the probability given between
// frames at 0; for every scene, its score, printed as the reuse line of a scene list prints it and
// read back as the user pastes it, keeps it and gives exactly the scenes scoring as much or more.
func TestTransNetV2ReusableThreshold_RoundingBoundaries(t *testing.T) {
	var values []float32
	for _, v := range []float32{0.70005, 0.7, 0.69995, 0.30005, 0.3, 0.50015, 0.50025, 0.99995, 1} {
		// the value, and the float32 just under and just over it
		values = append(values, math.Nextafter32(v, 0), v, math.Nextafter32(v, 2))
	}
	var probabilities []float32
	for _, v := range values {
		if v > 1 {
			v = 1
		}
		probabilities = append(probabilities, 0, v)
	}
	probabilities = append(probabilities, 0)
	all, err := transnetv2Scenes(probabilities, transnetv2.ProbabilityFloor, "24000/1001")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 20 {
		t.Fatalf("expected most of the %d values to make a cut, got %d: %+v", len(values), len(all), all)
	}
	for _, scene := range all {
		printed, err := strconv.ParseFloat(FormatSceneThreshold(scene.Score), 64)
		if err != nil {
			t.Fatal(err)
		}
		got, err := transnetv2Scenes(probabilities, printed, "24000/1001")
		if err != nil {
			t.Fatal(err)
		}
		var want []ffmpeg.Scene
		for _, other := range all {
			if other.Score >= scene.Score {
				want = append(want, other)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("frame %d, score %v, threshold %v: expected %v, got %v", scene.Frame, scene.Score, printed,
				scenesFramesOf(want), scenesFramesOf(got))
		}
		if !slices.Contains(scenesFramesOf(got), scene.Frame) {
			t.Errorf("frame %d: lost by its own threshold %v", scene.Frame, printed)
		}
	}
}

// runFFmpeg runs ffmpeg on the arguments given, failing the test when it fails.
func runFFmpeg(t *testing.T, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary,
		append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
}

// detectBrightness detects the scenes of path at the floor, the network replaced by
// brightnessScorer, and returns the frames of the cuts.
func detectBrightness(t *testing.T, path string) ([]int, error) {
	t.Helper()
	scenes, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{Path: path, Threshold: transnetv2.ProbabilityFloor,
		FrameRate: "24", RunNetwork: inProcess(brightnessScorer), RuntimeError: func(err error) { t.Errorf("unexpected runtime error: %s", err) }})
	return scenesFramesOf(scenes), err
}

// TestDetectScenesTransNetV2FirstVideoAlone: the detection reads the first video stream, the one
// the master is made of, when a second video stream is flagged as the default one, which ffmpeg
// picks by itself when told nothing (see ffmpeg.FeedFrames, WHY THE FIRST VIDEO STREAM ALONE). The
// second video has its cut elsewhere: detected alone, it gives its own.
func TestDetectScenesTransNetV2FirstVideoAlone(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.mkv")
	encodeMarkers(t, first, 64, 36, 90, map[int]byte{23: 255, 61: 200}, "-c:v", "ffv1", "-pix_fmt", "yuv420p")
	second := filepath.Join(dir, "second.mkv")
	encodeMarkers(t, second, 128, 72, 90, map[int]byte{40: 255}, "-c:v", "ffv1", "-pix_fmt", "yuv420p")
	twoVideos := filepath.Join(dir, "twovideos.mkv")
	runFFmpeg(t, "-i", first, "-i", second, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3.75",
		"-map", "0:v:0", "-map", "1:v:0", "-map", "2:a:0", "-c:v", "copy", "-c:a", "ac3",
		"-disposition:v:0", "0", "-disposition:v:1", "default", twoVideos)
	if frames, err := detectBrightness(t, twoVideos); err != nil || !slices.Equal(frames, []int{24, 62}) {
		t.Errorf("expected the cuts of the first video, [24 62], got %v (%v)", frames, err)
	}
	if frames, err := detectBrightness(t, second); err != nil || !slices.Equal(frames, []int{41}) {
		t.Fatalf("the second video was expected to cut at [41] alone, got %v (%v)", frames, err)
	}
}

// TestDetectScenesTransNetV2UndecodableAudio: a source whose audio can not be decoded (every byte
// of its AC-3 packets damaged, which ffmpeg fails to decode on its own) has its scenes detected as
// the same video without audio: the audio is not decoded (see ffmpeg.FeedFrames, WHY THE FIRST
// VIDEO STREAM ALONE).
func TestDetectScenesTransNetV2UndecodableAudio(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mkv")
	encodeMarkers(t, video, 64, 36, 90, map[int]byte{23: 255, 61: 200}, "-c:v", "ffv1", "-pix_fmt", "yuv420p")
	withAudio := filepath.Join(dir, "withaudio.mkv")
	runFFmpeg(t, "-i", video, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3.75",
		"-map", "0:v:0", "-map", "1:a:0", "-c:v", "copy", "-c:a", "ac3", withAudio)
	damaged := filepath.Join(dir, "damaged.mkv")
	runFFmpeg(t, "-i", withAudio, "-map", "0", "-c", "copy", "-bsf:a", "noise=amount=1", damaged)
	// the audio of the clip can not be decoded indeed
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin",
		"-i", damaged, "-map", "0:a:0", "-f", "null", "-").CombinedOutput(); err == nil {
		t.Fatalf("the damaged audio was expected to fail its decoding, ffmpeg succeeded:\n%s", output)
	}
	if frames, err := detectBrightness(t, damaged); err != nil || !slices.Equal(frames, []int{24, 62}) {
		t.Errorf("expected the cuts [24 62], got %v (%v)", frames, err)
	}
}

// TestDetectScenesTransNetV2ColourDescriptionAppearing: an MPEG-2 stream whose second part (from
// frame 14) declares BT.709 where the first declares nothing, as on DVDs, has its cuts numbered
// from the first frame: 7 and 14 in the first part, 26 in the second.
func TestDetectScenesTransNetV2ColourDescriptionAppearing(t *testing.T) {
	dir := t.TempDir()
	mpeg2 := []string{"-c:v", "mpeg2video", "-q:v", "2", "-g", "12", "-bf", "0", "-pix_fmt", "yuv420p"}
	first := filepath.Join(dir, "first.ts")
	encodeMarkers(t, first, 64, 48, 14, map[int]byte{6: 255, 13: 255}, mpeg2...)
	second := filepath.Join(dir, "second.ts")
	encodeMarkers(t, second, 64, 48, 24, map[int]byte{11: 255}, append(mpeg2,
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv")...)
	source := filepath.Join(dir, "colourchange.ts")
	runFFmpeg(t, "-i", "concat:"+first+"|"+second, "-map", "0:v:0", "-c", "copy", source)
	if frames, err := detectBrightness(t, source); err != nil || !slices.Equal(frames, []int{7, 14, 26}) {
		t.Errorf("expected the cuts [7 14 26], got %v (%v)", frames, err)
	}
}

// TestDetectScenesTransNetV2RangeMatrixChange: with libx264, H.264 sources in two parts (frames 0
// to 13 with a cut at 14, then 10 frames), their colour description written into the bitstream
// alone: a range or a matrix changing mid-stream fails the detection, which the final VMAF would
// refuse after every segment is encoded (see ffmpeg.FeedFrames), and a switch between BT.601's two
// labels, the same coefficients, does not. Skipped without libx264.
func TestDetectScenesTransNetV2RangeMatrixChange(t *testing.T) {
	dir := t.TempDir()
	twoParts := func(name, firstBSF, secondBSF string) string {
		t.Helper()
		var parts []string
		for i, part := range []struct {
			n       int
			markers map[int]byte
			bsf     string
		}{{14, map[int]byte{13: 255}, firstBSF}, {10, nil, secondBSF}} {
			raw := filepath.Join(dir, name+"_"+strconv.Itoa(i)+"_raw.mkv")
			encodeMarkers(t, raw, 64, 48, part.n, part.markers, "-c:v", "ffv1", "-pix_fmt", "yuv420p")
			parts = append(parts, filepath.Join(dir, name+"_"+strconv.Itoa(i)+".ts"))
			args := []string{"-loglevel", "error", "-nostdin", "-y", "-i", raw, "-c:v", "libx264", "-qp", "10", "-g", "12", "-bf", "0"}
			if part.bsf != "" {
				args = append(args, "-bsf:v", part.bsf)
			}
			if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, append(args, parts[i])...).CombinedOutput(); err != nil {
				t.Skipf("can not make the H.264 clips (libx264 needed): %s\n%s", err, output)
			}
		}
		path := filepath.Join(dir, name+".ts")
		runFFmpeg(t, "-i", "concat:"+strings.Join(parts, "|"), "-map", "0:v:0", "-c", "copy", path)
		return path
	}
	const (
		h264BT601   = "h264_metadata=colour_primaries=6:transfer_characteristics=6:matrix_coefficients=6"
		h264BT470BG = "h264_metadata=colour_primaries=5:transfer_characteristics=6:matrix_coefficients=5"
		h264BT709   = "h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1"
	)
	for _, tc := range []struct{ name, firstBSF, secondBSF, want string }{
		{"range change", "", "h264_metadata=video_full_range_flag=1", "changes its range (tv to pc) mid-stream"},
		{"matrix change", h264BT601, h264BT709, "changes its matrix (smpte170m to bt709) mid-stream"},
		{"BT.601's two labels", h264BT601, h264BT470BG, ""},
		{"BT.601's two labels, the other way", h264BT470BG, h264BT601, ""},
	} {
		source := twoParts(strings.NewReplacer(" ", "_", "'", "", ",", "").Replace(tc.name), tc.firstBSF, tc.secondBSF)
		frames, err := detectBrightness(t, source)
		switch {
		case tc.want == "" && (err != nil || !slices.Equal(frames, []int{14})):
			t.Errorf("%s: expected the cut at 14 alone, got %v (%v)", tc.name, frames, err)
		case tc.want != "" && err == nil:
			t.Errorf("%s: expected an error, got the cuts %v", tc.name, frames)
		case tc.want != "" && !strings.Contains(err.Error(), tc.want):
			t.Errorf("%s: expected %q in the error, got %s", tc.name, tc.want, err)
		}
	}
}

// TestDetectScenesTransNetV2RGB: the frames of an RGB source reach the network as the source holds
// them, converted to nothing (the conversion to RGB is the one each frame declares, see
// ffmpeg.FeedFrames, WHY NO RELABELLING): the frames of a lossless RGB clip at the network's size,
// received by a scorer recording its windows, are the clip's own bytes, every one of them, in
// order. Converted to YUV and back on the way, they would not be (the clip is made of random
// pixels).
func TestDetectScenesTransNetV2RGB(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	const n = 120
	source := make([]byte, n*transnetv2.FrameSize)
	state := uint32(1)
	for i := range source {
		state = state*1664525 + 1013904223
		source[i] = byte(state >> 24)
	}
	path := filepath.Join(t.TempDir(), "rgb.mkv")
	cmd := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "rawvideo", "-pix_fmt", "rgb24", "-s", fmt.Sprintf("%dx%d", transnetv2.FrameWidth, transnetv2.FrameHeight),
		"-r", "24", "-i", "pipe:0", "-c:v", "ffv1", "-pix_fmt", "gbrp",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "rgb", path)
	cmd.Stdin = bytes.NewReader(source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to make the clip: %s\n%s", err, output)
	}
	fed := make([]byte, 0, len(source))
	recorder := func(window []byte) []float32 {
		// the frames a window keeps the probabilities of: positions 25 to 74 (transnetv2.Detect)
		fed = append(fed, window[25*transnetv2.FrameSize:75*transnetv2.FrameSize]...)
		return make([]float32, transnetv2.Window)
	}
	if _, err := DetectScenesTransNetV2(t.Context(), TransNetV2ScenesConfig{Path: path, Threshold: transnetv2.ProbabilityFloor,
		FrameRate: "24", RunNetwork: inProcess(recorder)}); err != nil {
		t.Fatal(err)
	}
	if len(fed) < len(source) {
		t.Fatalf("%d bytes of frames received, %d expected", len(fed), len(source))
	}
	if fed = fed[:len(source)]; !bytes.Equal(fed, source) {
		differ := 0
		for i := range source {
			if fed[i] != source[i] {
				differ++
			}
		}
		t.Errorf("the frames received are not the source's: %d bytes of %d differ", differ, len(source))
	}
}
