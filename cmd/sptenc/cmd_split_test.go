package main

import (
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
	// no boundary: no threshold to give
	out.Reset()
	printScenesList(&out, nil, 10*time.Second)
	if strings.Contains(out.String(), "Reuse") {
		t.Errorf("expected no reuse line without a boundary, got:\n%s", out.String())
	}
}
