package pipeline

import (
	"math"
	"strings"
	"testing"
)

// TestSceneThreshold: a threshold is a probability from the floor of the cuts, 0.3, to 1, bounds
// included, 0.3 by default; a threshold prints with every decimal it has, a score with the 4 it is
// rounded to, so that two scores a ten-thousandth apart print apart. The name tagged for the detector
// is pinned too: tools reading the tags of an output tell the scale of its threshold by it.
func TestSceneThreshold(t *testing.T) {
	if SceneThresholdMin != 0.3 || SceneThresholdMax != 1 || SceneThresholdDefault != 0.3 {
		t.Errorf("expected the range 0.3-1 and the default 0.3, got %v-%v and %v", SceneThresholdMin, SceneThresholdMax, SceneThresholdDefault)
	}
	for threshold, valid := range map[float64]bool{0.3: true, 0.3001: true, 0.5: true, 1: true, 0.2999: false, 1.0001: false, 0: false, 10: false} {
		err := ValidateSceneThreshold(threshold)
		if (err == nil) != valid {
			t.Errorf("threshold %v: expected valid %t, got %v", threshold, valid, err)
		}
		if err != nil && !strings.Contains(err.Error(), "must be between 0.3 and 1") {
			t.Errorf("threshold %v: expected the range in the error, got %s", threshold, err)
		}
	}
	// Not probabilities: NaN fails every comparison, so a check made of two "out of range"
	// comparisons would let it through, and the detection would then keep every cut
	for _, threshold := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := ValidateSceneThreshold(threshold); err == nil || !strings.Contains(err.Error(), "must be between 0.3 and 1") {
			t.Errorf("threshold %v: expected the range in the error, got %v", threshold, err)
		}
	}
	for _, tc := range []struct {
		value            float64
		threshold, score string
	}{
		{0.7, "0.7", "0.7000"},
		{0.3, "0.3", "0.3000"},
		{0.3001, "0.3001", "0.3001"},
		{0.6123, "0.6123", "0.6123"},
		{0.6124, "0.6124", "0.6124"},
		{1, "1", "1.0000"},
	} {
		if got := FormatSceneThreshold(tc.value); got != tc.threshold {
			t.Errorf("threshold %v: expected %q, got %q", tc.value, tc.threshold, got)
		}
		if got := FormatSceneScore(tc.value); got != tc.score {
			t.Errorf("score %v: expected %q, got %q", tc.value, tc.score, got)
		}
	}
	if SceneDetectorName != "transnetv2" {
		t.Errorf("expected the detector named transnetv2, got %q", SceneDetectorName)
	}
}
