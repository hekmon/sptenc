package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// TestSegmentCandidatesRender follows the live line of a segment through its search, with marks
// in place of the terminal styles: ~struck~ for a failed QP, _underlined_ for a passed one, *bold*
// for the QP of the VMAF search.
func TestSegmentCandidatesRender(t *testing.T) {
	failed := func(s string) string { return "~" + s + "~" }
	passed := func(s string) string { return "_" + s + "_" }
	vmafQP := func(s string) string { return "*" + s + "*" }
	var candidates segmentCandidates
	candidates.reset()
	expect := func(step, want string) {
		t.Helper()
		if got := candidates.render(failed, passed, vmafQP); got != want {
			t.Errorf("%s: want %q, got %q", step, want, got)
		}
	}
	expect("counting the frames", "")
	search := func(qp int, pass bool, encoding string) {
		t.Helper()
		candidates.search = append(candidates.search, liveCandidate{qp: qp})
		expect("encoding", encoding) // being measured: plain
		markCandidate(candidates.search, qp, pass)
	}
	search(26, false, "26")
	search(13, true, "~26~ 13")
	search(14, false, "~26~ _13_ 14")
	expect("the VMAF search", "~26~ _13_ ~14~")
	// the CAMBI stage measures the banding of the QP found
	candidates.vmafQP = 13
	expect("the banding of the QP found", "~26~ *_13_* ~14~ · CAMBI")
	candidates.walk = append(candidates.walk, liveCandidate{qp: 12})
	expect("the walk", "~26~ *_13_* ~14~ · CAMBI 12")
	markCandidate(candidates.walk, 12, false)
	candidates.walk = append(candidates.walk, liveCandidate{qp: 11})
	markCandidate(candidates.walk, 11, true)
	expect("the walk done", "~26~ *_13_* ~14~ · CAMBI ~12~ _11_")
	// a VMAF best effort failed, and is the QP found all the same
	candidates.reset()
	candidates.search = append(candidates.search, liveCandidate{qp: 0, done: true})
	candidates.vmafQP = 0
	expect("a VMAF best effort", "*~0~* · CAMBI")
	// the next segment starts from nothing
	candidates.reset()
	expect("reset", "")
}

// TestSegmentDoneLine: the line of a finished segment, its nouns after their counts. The other counts
// the commands print follow theirs without a test.
func TestSegmentDoneLine(t *testing.T) {
	for _, tc := range []struct {
		segment     core.SegmentResult
		concurrency int
		want        string
	}{
		{core.SegmentResult{QP: 13, VMAFQP: 13, Frames: 575, Attempts: 3}, 1,
			"\tSegment 5: QP 13 selected for this segment of 575 frames (3 attempts)"},
		// the walk is told when it moved the QP
		{core.SegmentResult{QP: 11, VMAFQP: 13, Frames: 575, Attempts: 5, CAMBIWalk: []int{12, 11}}, 1,
			"\tSegment 5: QP 11 selected for this segment of 575 frames (5 attempts), lowered from QP 13 by the CAMBI gate (walk: 12 11)"},
		// a CAMBI best effort keeping the QP of the VMAF search: the warning tells, not this line
		{core.SegmentResult{QP: 13, VMAFQP: 13, Frames: 575, Attempts: 16, CAMBIWalk: []int{12, 11, 10}}, 3,
			"\tSegment 5: QP 13 selected for this segment of 575 frames (16 attempts) [worker #2]"},
		// a segment of one frame, found in one attempt: each noun follows its own count
		{core.SegmentResult{QP: 30, VMAFQP: 30, Frames: 1, Attempts: 1}, 1,
			"\tSegment 5: QP 30 selected for this segment of 1 frame (1 attempt)"},
		{core.SegmentResult{QP: 30, VMAFQP: 30, Frames: 1, Attempts: 3}, 1,
			"\tSegment 5: QP 30 selected for this segment of 1 frame (3 attempts)"},
	} {
		if got := segmentDoneLine(4, tc.segment, 2, tc.concurrency); got != tc.want {
			t.Errorf("want %q, got %q", tc.want, got)
		}
	}
}

// TestFormatSpeed feeds the speeds as ffmpeg wrote them in its progress: three significant digits,
// trailing zeros dropped (2x, 24x), an exponent from 1000x.
func TestFormatSpeed(t *testing.T) {
	for _, tc := range []struct {
		speed float64
		want  string
	}{
		{0.853, "0.853"},
		{1.62, "1.62"},
		{2, "2.00"},
		{24, "24.0"},
		{24.1, "24.1"},
		{382, "382"},
		{1.25e+04, "12500"},
	} {
		if got := formatSpeed(tc.speed); got != tc.want {
			t.Errorf("%v: want %q, got %q", tc.speed, tc.want, got)
		}
	}
}

// TestWarnLeftOut tells once, as a warning, what every encode of a source goes without, whichever worker and however
// core wraps it, whatever the files its cause names, another value apart; nothing once the run is cancelled; and leaves any other error to Error.
func TestWarnLeftOut(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	search := LiveQPSearch{Context: ctx, Concurrency: 2}
	var out bytes.Buffer
	left := func(what string, encode int) error {
		return fmt.Errorf("the %s %w: rename encode%d.mkv: denied", what, ffmpeg.ErrHDRStaticLeftOut, encode)
	}
	for encode := range 3 {
		if !search.warnLeftOut(&out, left("mastering display", encode)) {
			t.Error("want it told")
		}
	}
	search.warnLeftOut(&out, left("content light level", 3))
	if search.warnLeftOut(&out, errors.New("a failure")) {
		t.Error("another error: want it left to Error")
	}
	cancel()
	search.warnLeftOut(&out, left("rest", 4))
	if want := "WARNING: the mastering display left out of the encode's stream: rename encode0.mkv: denied\n" +
		"WARNING: the content light level left out of the encode's stream: rename encode3.mkv: denied\n"; out.String() != want {
		t.Errorf("want\n%s, got\n%s", want, out.String())
	}
}
