package main

import "testing"

// TestCompressionLine holds the line encode prints of the size of its output against its source's:
// a reduction and the bytes saved for a smaller output or one of the same size, the growth and the
// bytes added for a larger one, where the difference, negative, printed as a reduction came out as
// "-5% reduction, 2.00 EiB saved".
func TestCompressionLine(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		original, final int64
		fromSegments    bool
		want            string
	}{
		{100 * mib, 95 * mib, false, "\tCompression: 100.00 MiB -> 95.00 MiB (5% reduction, 5.00 MiB saved)"},
		{100 * mib, 105 * mib, false, "\tCompression: 100.00 MiB -> 105.00 MiB (5% larger, 5.00 MiB more)"},
		{100 * mib, 100 * mib, false, "\tCompression: 100.00 MiB -> 100.00 MiB (0% reduction, 0.00 B saved)"},
		{100 * mib, 95 * mib, true,
			"\tCompression (source video from segments vs final remux incl. audio/subtitles): 100.00 MiB -> 95.00 MiB (5% reduction, 5.00 MiB saved)"},
		{100 * mib, 105 * mib, true,
			"\tCompression (source video from segments vs final remux incl. audio/subtitles): 100.00 MiB -> 105.00 MiB (5% larger, 5.00 MiB more)"},
	} {
		if got := compressionLine(tc.original, tc.final, tc.fromSegments); got != tc.want {
			t.Errorf("%d -> %d (segments %v):\n got %q\nwant %q", tc.original, tc.final, tc.fromSegments, got, tc.want)
		}
	}
}
