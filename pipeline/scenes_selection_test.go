package pipeline

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/transnetv2"
)

// The two ways scenes are selected (see core.SelectScenes, WHO CALLS IT) must give the same
// scenes. A search selects them with core.SelectScenes on the list detected at its minimum
// threshold (core.GetCandidates) and reports the reusable threshold of each candidate; encode and
// split detect at the threshold they are given, then merge with FilterShortScenes. For every
// candidate, at every minimum segment length, the second way at the reported threshold, as printed
// and pasted back, must cut at the very frames of the first.

// selectionPathsMinDurations are the minimum segment lengths both paths are compared at: none,
// and lengths merging some of the short segments of the clips below, not all.
var selectionPathsMinDurations = []time.Duration{0, time.Second, 1500 * time.Millisecond, 2 * time.Second}

// checkSelectionPaths compares both paths on the scenes all, detected at minThreshold, with detect
// running the detection of encode and split at a threshold.
func checkSelectionPaths(t *testing.T, d SceneDetector, all []ffmpeg.Scene, minThreshold float64, frameRate string,
	total time.Duration, detect func(threshold float64) []ffmpeg.Scene) {
	t.Helper()
	merged := false
	for _, minDuration := range selectionPathsMinDurations {
		candidates, err := core.GetCandidates(ToCoreScenes(all), 100, frameRate, total, minDuration)
		if err != nil {
			t.Fatal(err)
		}
		if len(candidates) < 2 {
			t.Fatalf("min %v: expected several candidates, got %+v", minDuration, candidates)
		}
		if len(candidates[0].Scenes) < len(all) {
			merged = true
		}
		for _, candidate := range candidates {
			reusable := d.ReusableThreshold(candidate.Threshold, minThreshold)
			printed, err := strconv.ParseFloat(d.FormatThreshold(reusable), 64)
			if err != nil {
				t.Fatal(err)
			}
			encode, err := FilterShortScenes(detect(printed), frameRate, total, minDuration)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := scenesFramesOf(encode), scenesFramesOf(FromCoreScenes(candidate.Scenes)); !slices.Equal(got, want) {
				t.Errorf("min %v, candidate %v, threshold %v: the search cuts at %v, encode at %v",
					minDuration, candidate.Threshold, printed, want, got)
			}
		}
	}
	if !merged {
		t.Errorf("no minimum segment length merged anything: the clip does not test the merge")
	}
}

// TestSelectionPaths_Scdet: both paths with the real ffmpeg, whose detection compares the
// threshold with the unrounded score sptenc never sees.
func TestSelectionPaths_Scdet(t *testing.T) {
	const n, minThreshold = 180, 1
	path := markersClip(t, n, map[int]byte{23: 255, 40: 180, 61: 150, 100: 200, 112: 140, 151: 120, 160: 90})
	total, err := core.FramesDuration(n, "24")
	if err != nil {
		t.Fatal(err)
	}
	detections := make(map[float64][]ffmpeg.Scene)
	detect := func(threshold float64) []ffmpeg.Scene {
		t.Helper()
		if scenes, done := detections[threshold]; done {
			return scenes
		}
		scenes, err := ffmpeg.ScenesDetection(t.Context(), ffmpeg.ScenesDetectionConfig{Path: path, Threshold: threshold})
		if err != nil {
			t.Fatal(err)
		}
		detections[threshold] = scenes
		return scenes
	}
	all := detect(minThreshold)
	if len(all) < 5 {
		t.Fatalf("expected a scene change on most markers, got %+v", all)
	}
	checkSelectionPaths(t, SceneDetectorScdet, all, minThreshold, "24", total, detect)
}

// TestSelectionPaths_TransNetV2: both paths on probabilities sitting on rounding boundaries, with
// the threshold filtering of the detection (transnetv2Scenes). TransNetV2 compares the threshold
// with the score it reports, so core.SelectScenes with any threshold is the encode path too.
func TestSelectionPaths_TransNetV2(t *testing.T) {
	// one frame of each value between frames at 0, the cut on the frame after it, at irregular
	// spacings making segments of 9 to 60 frames
	values := []float32{0.70005, 0.69995, 0.9, 0.30005, 0.50015, 0.50025, 0.99995, 0.45}
	spacings := []int{30, 12, 45, 9, 27, 60, 18, 33}
	var probabilities []float32
	for i, v := range values {
		probabilities = append(probabilities, make([]float32, spacings[i])...)
		probabilities = append(probabilities, v)
	}
	probabilities = append(probabilities, make([]float32, 40)...)
	const frameRate = "24000/1001"
	total, err := core.FramesDuration(len(probabilities), frameRate)
	if err != nil {
		t.Fatal(err)
	}
	detect := func(threshold float64) []ffmpeg.Scene {
		t.Helper()
		scenes, err := transnetv2Scenes(probabilities, threshold, frameRate)
		if err != nil {
			t.Fatal(err)
		}
		return scenes
	}
	all := detect(transnetv2.ProbabilityFloor)
	if len(all) != len(values) {
		t.Fatalf("expected a cut after each of the %d values, got %+v", len(values), all)
	}
	checkSelectionPaths(t, SceneDetectorTransNetV2, all, transnetv2.ProbabilityFloor, frameRate, total, detect)
	// any threshold, a score or not
	for _, minDuration := range selectionPathsMinDurations {
		for _, threshold := range []float64{0.3, 0.45, 0.5, 0.5002, 0.5003, 0.7, 0.75, 1} {
			selected, err := core.SelectScenes(ToCoreScenes(all), threshold, frameRate, total, minDuration)
			if err != nil {
				t.Fatal(err)
			}
			encode, err := FilterShortScenes(detect(threshold), frameRate, total, minDuration)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := scenesFramesOf(encode), scenesFramesOf(FromCoreScenes(selected)); !slices.Equal(got, want) {
				t.Errorf("min %v, threshold %v: SelectScenes cuts at %v, encode at %v", minDuration, threshold, want, got)
			}
		}
	}
}
