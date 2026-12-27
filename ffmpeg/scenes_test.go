package ffmpeg

import (
	"strings"
	"testing"
)

// TestPictureChange: a frame of another picture size, pixel format or range than the graph's is
// refused, and so is one of another matrix where the graph's first frame declares one; a colour
// description appearing is not, nor a switch between BT.601's two labels. Lines of ffmpeg n9.0.1,
// decoded in software (fmt: 0) and by VideoToolbox (fmt: 23), and two lines not captured from a
// real ffmpeg: one without the colour description, which can not rule a change out, and an
// unreadable one.
func TestPictureChange(t *testing.T) {
	for name, tc := range map[string]struct {
		line    string
		wantErr string
	}{
		"colour description":                 {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", ""},
		"colour description, VideoToolbox":   {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 23 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 23 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", ""},
		"BT.601's two labels":                {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: smpte170m range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt470bg range: tv alpha: unspecified pts_time: 0.583333", ""},
		"BT.601's two labels, the other way": {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 23 csp: bt470bg range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 23 csp: smpte170m range: tv alpha: unspecified pts_time: 0.583333", ""},
		"size":                               {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 160 h: 120 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", "picture size or pixel format mid-stream (320x240 to 160x120)"},
		"pixel format":                       {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 64 csp: unknown range: unknown alpha: unspecified pts_time: 0.583333", "picture size or pixel format mid-stream"},
		"range":                              {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: unknown range: pc alpha: unspecified pts_time: 0.583333", "range (tv to pc)"},
		"range, VideoToolbox":                {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 23 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 23 csp: unknown range: pc alpha: unspecified pts_time: 0.583333", "range (tv to pc)"},
		"matrix":                             {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: smpte170m range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", "matrix (smpte170m to bt709)"},
		"matrix, VideoToolbox":               {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 23 csp: smpte170m range: tv alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 23 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333", "matrix (smpte170m to bt709)"},
		"no colour description":              {"[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0, incoming frame - w: 320 h: 240 fmt: 0 pts_time: 0.583333", "can not tell what changes"},
		"unreadable":                         {"[graph -1 input from stream 0:0 @ 0x1] filter context - 320x240, incoming frame - 352x288", "can not tell what changes"},
	} {
		t.Run(name, func(t *testing.T) {
			err := pictureChange(tc.line, masterPictureChangeReasons)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("expected no error, got %s", err)
			case tc.wantErr != "" && err == nil:
				t.Error("expected an error, got none")
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Errorf("expected %q in the error, got %s", tc.wantErr, err)
			}
		})
	}
}

// TestPictureChangeReasons: the reason of a refusal is the caller's, the master's for FeedFrames and
// the measure's for FeedRawFrames, for a change of picture size and for one of range.
func TestPictureChangeReasons(t *testing.T) {
	const (
		size       = "[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 160 h: 120 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333"
		colorRange = "[graph -1 input from stream 0:0 @ 0x1] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 320 h: 240 fmt: 0 csp: unknown range: pc alpha: unspecified pts_time: 0.583333"
	)
	for _, tc := range []struct {
		name    string
		line    string
		reasons pictureChangeReasons
		want    string
	}{
		{"size, master", size, masterPictureChangeReasons, "mid-stream (320x240 to 160x120): " + masterPictureChangeReasons.pictures + ": "},
		{"range, master", colorRange, masterPictureChangeReasons, "range (tv to pc) mid-stream: " + masterPictureChangeReasons.colours + ": "},
		{"size, measure", size, measurePictureChangeReasons, "mid-stream (320x240 to 160x120): " + measurePictureChangeReasons.pictures + ": "},
		{"range, measure", colorRange, measurePictureChangeReasons, "range (tv to pc) mid-stream: " + measurePictureChangeReasons.colours + ": "},
	} {
		if err := pictureChange(tc.line, tc.reasons); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q in the error, got %v", tc.name, tc.want, err)
		}
	}
	if err := pictureChange(size, measurePictureChangeReasons); err != nil && strings.Contains(err.Error(), "master") {
		t.Errorf("the measure's refusal names the master: %s", err)
	}
}

// TestSegment_InvalidFrames checks that Segment refuses frames to cut at that do not increase.
func TestSegment_InvalidFrames(t *testing.T) {
	for name, frames := range map[string][]int{
		"missing frame index": {0},
		"not increasing":      {97, 97},
		"decreasing":          {194, 97},
	} {
		t.Run(name, func(t *testing.T) {
			err := Segment(t.Context(), SegmentConfig{Input: "in.mkv", OutputDir: t.TempDir(), ScenesFrames: frames})
			if err == nil || !strings.Contains(err.Error(), "strictly increasing") {
				t.Errorf("expected a frames validation error, got %v", err)
			}
		})
	}
}
