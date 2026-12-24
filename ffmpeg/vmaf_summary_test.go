package ffmpeg

import (
	"strings"
	"testing"
)

// TestSummaryHarmonicMeanWithinItsScore holds the harmonic means of a summary within the minimum and
// the maximum of their score (see pooledHarmonicMean): libvmaf writes the harmonic mean of frames all
// at 100 as 100.0000000000000142, which the summary printed as 100.00000000000001, and which the
// output's tags read from it. A harmonic mean inside its score's range is kept as it is, one past its
// minimum by a rounding error held there, and the statistics the search gates on are left as libvmaf
// wrote them.
func TestSummaryHarmonicMeanWithinItsScore(t *testing.T) {
	const pastHundred = 100.0000000000000142 // as libvmaf wrote it for a file scored against itself
	if pastHundred <= 100 {
		t.Fatalf("want the harmonic mean of the report above 100 as a float64, got %v", pastHundred)
	}
	for _, tc := range []struct {
		name                     string
		fidelity, original       VMAFPooledMetric
		wantFidelity, wantOrigin float64
	}{
		{
			name:         "every frame at 100",
			fidelity:     VMAFPooledMetric{Min: 100, Max: 100, Mean: 100, HarmonicMean: pastHundred},
			original:     VMAFPooledMetric{Min: 100, Max: 100, Mean: 100, HarmonicMean: pastHundred},
			wantFidelity: 100, wantOrigin: 100,
		},
		{
			name:         "within the range",
			fidelity:     VMAFPooledMetric{Min: 90, Max: 97, Mean: 94, HarmonicMean: 93.5},
			original:     VMAFPooledMetric{Min: 88, Max: 96, Mean: 92, HarmonicMean: 91.25},
			wantFidelity: 93.5, wantOrigin: 91.25,
		},
		{
			name:         "below the minimum by a rounding error",
			fidelity:     VMAFPooledMetric{Min: 90, Max: 90, Mean: 90, HarmonicMean: 89.99999999999999},
			original:     VMAFPooledMetric{Min: 85, Max: 85, Mean: 85, HarmonicMean: 84.99999999999999},
			wantFidelity: 90, wantOrigin: 85,
		},
	} {
		report := VMAFReport{
			Frames:      []VMAFFrameMetrics{{Fidelity: tc.fidelity.Min, Original: tc.original.Min}, {Fidelity: tc.fidelity.Max, Original: tc.original.Max}},
			Pooled:      VMAFPooledMetrics{Fidelity: tc.fidelity, Original: tc.original},
			HasFidelity: true,
			HasOriginal: true,
		}
		for _, gated := range []VMAFScore{VMAFScoreFidelity, VMAFScoreOriginal} {
			wantGated, wantOther, pooled := tc.wantFidelity, tc.wantOrigin, tc.fidelity
			if gated == VMAFScoreOriginal {
				wantGated, wantOther, pooled = tc.wantOrigin, tc.wantFidelity, tc.original
			}
			summary, err := report.Summary(gated, true)
			if err != nil {
				t.Fatalf("%s, %s gated: %s", tc.name, gated, err)
			}
			if summary.Stats.HarmonicMean != wantGated || summary.OtherHarmonicMean != wantOther {
				t.Errorf("%s, %s gated: want harmonic means %v and %v, got %v and %v", tc.name, gated,
					wantGated, wantOther, summary.Stats.HarmonicMean, summary.OtherHarmonicMean)
			}
			if printed := summary.String(); strings.Contains(printed, "100.0000") {
				t.Errorf("%s, %s gated: want no score printed past 100 in:\n%s", tc.name, gated, printed)
			}
			// the search's statistics: libvmaf's own value
			if stats, err := report.Stats(gated); err != nil || stats.HarmonicMean != pooled.HarmonicMean {
				t.Errorf("%s, %s gated: want the statistics of the search to hold %v, got %v (%v)", tc.name, gated,
					pooled.HarmonicMean, stats.HarmonicMean, err)
			}
		}
		// a model without CAMBI: its single score, the summary's
		single := report
		single.HasOriginal = false
		if summary, err := single.Summary(VMAFScoreFidelity, false); err != nil || summary.Stats.HarmonicMean != tc.wantFidelity {
			t.Errorf("%s, a model without CAMBI: want the harmonic mean %v, got %v (%v)", tc.name, tc.wantFidelity,
				summary.Stats.HarmonicMean, err)
		}
	}
}
