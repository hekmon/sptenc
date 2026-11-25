package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
)

// The scene list prints each detector's scores at the resolution it reports them, and under it
// the flags keeping the first listed boundary and the stronger ones: its reusable threshold, never
// below the threshold the scenes were detected with.
func TestPrintScenesList(t *testing.T) {
	scenes := []ffmpeg.Scene{
		{Frame: 144, Start: 6 * time.Second, Score: 18.271},
		{Frame: 180, Start: 7500 * time.Millisecond, Score: 7.398},
	}
	for _, tc := range []struct {
		name      string
		detector  pipeline.SceneDetector
		scenes    []ffmpeg.Scene
		threshold float64
		want      []string
	}{
		{"scdet", pipeline.SceneDetectorScdet, scenes, 1, []string{
			"│ 18.271 │", "│  7.398 │",
			"Reuse a scene with encode or split, with the same --min-segment-length: --detector scdet --min-threshold 18.2705 keeps scene 2 and the stronger ones (half a 0.001 step under the score: scdet compares the threshold with the unrounded score)\n",
		}},
		// a first score printed under the threshold it was detected with: the threshold itself
		{"scdet at the detection threshold", pipeline.SceneDetectorScdet, scenes[1:], 7.3984, []string{
			"│ 7.398 │",
			"--detector scdet --min-threshold 7.3984 keeps scene 2",
		}},
		{"transnetv2", pipeline.SceneDetectorTransNetV2, []ffmpeg.Scene{
			{Frame: 144, Start: 6 * time.Second, Score: 0.6123},
			{Frame: 180, Start: 7500 * time.Millisecond, Score: 1},
		}, 0.5, []string{
			"│ 0.6123 │", "│ 1.0000 │",
			"Reuse a scene with encode or split, with the same --min-segment-length: --detector transnetv2 --min-threshold 0.6123 keeps scene 2 and the stronger ones (the score itself: transnetv2 compares the threshold with the score as printed)\n",
		}},
	} {
		var out strings.Builder
		printScenesList(&out, tc.detector, tc.threshold, tc.scenes, 10*time.Second)
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: expected %q in:\n%s", tc.name, want, out.String())
			}
		}
	}
	// no boundary: no threshold to give
	var out strings.Builder
	printScenesList(&out, pipeline.SceneDetectorScdet, 10, nil, 10*time.Second)
	if strings.Contains(out.String(), "Reuse") {
		t.Errorf("expected no reuse line without a boundary, got:\n%s", out.String())
	}
}
