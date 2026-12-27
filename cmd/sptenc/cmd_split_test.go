package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
)

// The scene list prints the scores with the 4 decimals they are rounded to, and under it the flag
// keeping the first listed boundary and the stronger ones: --threshold and that boundary's score,
// nothing else.
func TestPrintScenesList(t *testing.T) {
	var out strings.Builder
	printScenesList(&out, []ffmpeg.Scene{
		{Frame: 144, Start: 6 * time.Second, Score: 0.6123},
		{Frame: 180, Start: 7500 * time.Millisecond, Score: 1},
	}, 10*time.Second)
	for _, want := range []string{
		"│ 0.6123 │", "│ 1.0000 │",
		"Reuse a scene with encode or split: --threshold 0.6123 keeps scene 2 and the stronger ones (the score itself: the threshold is compared with the score as printed)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("expected %q in:\n%s", want, out.String())
		}
	}
	for _, removed := range []string{"--detector", "--min-segment-length", "--min-threshold", "--max-threshold"} {
		if strings.Contains(out.String(), removed) {
			t.Errorf("the scene list names %s:\n%s", removed, out.String())
		}
	}
	// the count line: a single boundary is a boundary, two scenes are scenes
	out.Reset()
	printScenesList(&out, []ffmpeg.Scene{{Frame: 144, Start: 6 * time.Second, Score: 0.6123}}, 10*time.Second)
	if want := "2 scenes, 1 boundary\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q in:\n%s", want, out.String())
	}
	out.Reset()
	printScenesList(&out, []ffmpeg.Scene{{Frame: 144, Start: 6 * time.Second, Score: 0.6123}, {Frame: 180, Start: 7500 * time.Millisecond, Score: 1}}, 10*time.Second)
	if want := "3 scenes, 2 boundaries\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q in:\n%s", want, out.String())
	}
	// no boundary: no threshold to give
	out.Reset()
	printScenesList(&out, nil, 10*time.Second)
	if strings.Contains(out.String(), "Reuse") {
		t.Errorf("expected no reuse line without a boundary, got:\n%s", out.String())
	}
}

// printSceneStats on what a clip of scenes of known lengths gives: a single scene has no spread
// (its deviation is 0, not the not a number the sample deviation of one value is), the scenes
// of two lengths or more are summarised as they always were (the text of the block, written
// before the change, is compared whole), and no duration of the block is negative.
func TestPrintSceneStats(t *testing.T) {
	s := time.Second
	at := func(starts ...time.Duration) (scenes []ffmpeg.Scene) {
		for _, start := range starts {
			scenes = append(scenes, ffmpeg.Scene{Start: start})
		}
		return
	}
	track := &ffmpeg.FFProbeBinaryStream{RFrameRate: "24/1"}
	for _, tc := range []struct {
		name     string
		scenes   []ffmpeg.Scene
		duration time.Duration
		track    *ffmpeg.FFProbeBinaryStream
		want     string
	}{
		{"one scene", nil, 4 * s, nil,
			"\nScene length statistics (n=1):\n    Mean: 4s, Std dev: 0s\n    Range: 4s–4s\n"},
		{"one scene, rounded to the millisecond", nil, 4*s + 400*time.Microsecond, track,
			"\nScene length statistics (n=1):\n    Mean: 4s, Std dev: 0s\n    Range: 4s–4s (shortest: 96 frames)\n"},
		{"two scenes", at(2 * s), 4 * s, nil,
			"\nScene length statistics (n=2):\n    Mean: 2s, Std dev: 0s\n    Range: 2s–2s\n"},
		{"four scenes", at(2*s, 4*s, 5*s), 6 * s, nil,
			"\nScene length statistics (n=4):\n    Mean: 1.5s, Std dev: 577ms\n    Range: 1s–2s\n"},
		{"two scenes, frames", at(2 * s), 4 * s, track,
			"\nScene length statistics (n=2):\n    Mean: 2s, Std dev: 0s\n    Range: 2s–2s (shortest: 48 frames)\n"},
		{"four scenes, frames", at(2*s, 4*s, 5*s), 6 * s, track,
			"\nScene length statistics (n=4):\n    Mean: 1.5s, Std dev: 577ms\n    Range: 1s–2s (shortest: 24 frames)\n"},
	} {
		var out strings.Builder
		printSceneStats(&out, tc.scenes, tc.duration, tc.track)
		if out.String() != tc.want {
			t.Errorf("%s: expected\n%q\ngot\n%q", tc.name, tc.want, out.String())
		}
		if strings.Contains(out.String(), "-") {
			t.Errorf("%s: expected no negative duration, got:\n%s", tc.name, out.String())
		}
	}
}

// The line of the short scenes counts the scenes strictly shorter than 0.5 s and than 1 s, and its
// labels say so: a scene of exactly 0.5 s is not in the first count, one of exactly 1 s in neither.
func TestPrintSceneStatsShortScenes(t *testing.T) {
	ms := time.Millisecond
	var out strings.Builder
	// lengths 0.5 s, 1 s, 0.4 s, 0.9 s and 3 s
	printSceneStats(&out, []ffmpeg.Scene{{Start: 500 * ms}, {Start: 1500 * ms}, {Start: 1900 * ms}, {Start: 2800 * ms}}, 5800*ms, nil)
	if want := "    Short scenes: 1 < 0.5s, 3 < 1s\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q, got:\n%s", want, out.String())
	}
	// exactly 0.5 s is not under 0.5 s, exactly 1 s is not under 1 s
	out.Reset()
	printSceneStats(&out, []ffmpeg.Scene{{Start: 500 * ms}}, 4*time.Second, nil)
	if want := "    Short scenes: 0 < 0.5s, 1 < 1s\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q, got:\n%s", want, out.String())
	}
	out.Reset()
	printSceneStats(&out, []ffmpeg.Scene{{Start: time.Second}}, 4*time.Second, nil)
	if strings.Contains(out.String(), "Short scenes") || strings.Contains(out.String(), "≤") {
		t.Errorf("expected no short scene counted at exactly 1 s, got:\n%s", out.String())
	}
	if strings.Contains(out.String(), "-") {
		t.Errorf("expected no negative duration, got:\n%s", out.String())
	}
}

// A shortest scene of one frame is written in the singular.
func TestPrintSceneStatsOneFrame(t *testing.T) {
	var out strings.Builder
	printSceneStats(&out, []ffmpeg.Scene{{Start: time.Second / 24}}, time.Second, &ffmpeg.FFProbeBinaryStream{RFrameRate: "24/1"})
	if want := "(shortest: 1 frame)\n"; !strings.Contains(out.String(), want) || strings.Contains(out.String(), "1 frames") {
		t.Errorf("expected %q, got:\n%s", want, out.String())
	}
}

// split run for real on a clip of a single scene counts it in the singular, and its statistics give
// the deviation of one value as 0 (the clip is 1 s long, 24 frames at 24 fps).
func TestSplitOneScene(t *testing.T) {
	clip := cutsClip(t, 24, nil)
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", "--"+listScenesFlagName, clip)
	if err != nil {
		t.Fatalf("split: %s\n%s", err, log)
	}
	if !strings.Contains(log, "\tDetected 1 scene in ") || strings.Contains(log, "1 scenes") {
		t.Errorf("expected one scene counted in the singular, got:\n%s", log)
	}
	if !strings.Contains(log, "Scene length statistics (n=1):\n    Mean: 1s, Std dev: 0s\n") {
		t.Errorf("expected a mean of 1s and a deviation of 0s, got:\n%s", log)
	}
}

// split run for real on a clip of three scenes of 1 s beside a subtitle ending 40 s after the
// video: the last scene ends with the video, in the list and in the statistics, not with the file.
// A clip of one scene beside the same subtitle lasts what its video does.
func TestSplitLastSceneEndsWithTheVideo(t *testing.T) {
	subtitles := filepath.Join(t.TempDir(), "late.srt")
	if err := os.WriteFile(subtitles, []byte("1\n00:00:01,000 --> 00:00:43,000\nlate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := func(frames int, markers map[int]byte) string {
		t.Helper()
		clip := cutsClip(t, frames, markers)
		late := filepath.Join(t.TempDir(), "late.mkv")
		if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", clip,
			"-i", subtitles, "-map", "0", "-map", "1", "-c", "copy", late).CombinedOutput(); err != nil {
			t.Fatalf("failed to make the clip: %s\n%s", err, output)
		}
		if stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: late}); err != nil || stats.Format.Duration < 40*time.Second {
			t.Fatalf("want a file ending with its subtitle, got %s (%v)", stats.Format.Duration, err)
		}
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", "--"+listScenesFlagName, late)
		if err != nil {
			t.Fatalf("split: %s\n%s", err, log)
		}
		return log
	}
	log := list(72, map[int]byte{23: 255, 47: 255})
	if want := "Scene length statistics (n=3):\n    Mean: 1s, Std dev: 0s\n    Range: 1s–1s (shortest: 24 frames)\n"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if !regexp.MustCompile(`│ 3 │ +48 │ +2s │ +1s │`).MatchString(log) {
		t.Errorf("expected the last scene to last 1s, got:\n%s", log)
	}
	log = list(24, nil)
	for _, want := range []string{"Scene length statistics (n=1):\n    Mean: 1s, Std dev: 0s\n", "1 scene, duration 1s\n"} {
		if !strings.Contains(log, want) {
			t.Errorf("expected %q in:\n%s", want, log)
		}
	}
}

// TestVideoLength checks what the bars of an encode count to once the frames are counted: the length
// of the video, not of the longest stream of its file, and that length where the rate of the video, or
// its frames, are not known.
func TestVideoLength(t *testing.T) {
	const declared = 43125 * time.Millisecond // a subtitle ending long after the video
	for _, tc := range []struct {
		frames int
		rate   string
		want   time.Duration
	}{
		{96, "24000/1001", 4004 * time.Millisecond},
		{1, "25/1", 40 * time.Millisecond},
		{0, "25/1", declared},
		{96, "0/0", declared},
	} {
		if got := videoLength(tc.frames, tc.rate, declared); got != tc.want {
			t.Errorf("%d frames at %s: want %s, got %s", tc.frames, tc.rate, tc.want, got)
		}
	}
}
