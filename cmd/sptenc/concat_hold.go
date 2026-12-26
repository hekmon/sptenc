package main

import (
	"math/big"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
)

// concatHeldDurations returns the durations the concat list gives its files, those given (computed
// from their frames and their gaps, see concatVideoGaps) but where they would place a file before
// the start of the first one by no more than the rounding of the timestamps they come from: that
// file is placed on that start, and the next ones where they were. A file placed further before is left
// as it is, for concatPlacementRefusal to refuse.
//
// # WHY A SUM CAN BE BELOW 0 BY ROUNDING ALONE
//
// A file whose video starts exactly as long after its file as the frames before it last is placed at
// 0, and each of the times that place is computed from is rounded: the two starts of the first file
// (its video's and its own) and the two of the file placed, each to its stream's clock then to the
// microsecond ffprobe prints, and each duration of the files before it, to the microsecond. The
// fragments ffmpeg's segment muxer cuts with their audio from a stream whose first one is 1 frame long
// lead there: 41.710 ms on a clock of 10 µs, the 41.708 ms of the frame before it, 2 µs below 0, was
// refused where the demuxer takes 0. The bound is the sum of those halves of ticks and of
// microseconds, read from the time bases of the streams the times come from: 20 µs and the
// microseconds on the clock of 10 µs.
//
// # WHY NO MORE THAN HALF A TICK OF THE OUTPUT
//
// The sum is where the video of the file comes right after the frames before it, so holding it at 0
// brings that file's frames late by what is held back. On a clock of a millisecond the halves of
// ticks add up to 2 ms: the output, a Matroska file holding video alone, counts in milliseconds
// (concatOutputTick) and rounds each frame by up to half of one, which is as much as is held back.
//
// # WHY THE NEXT FILE IS NOT MOVED
//
// Each sum is held for itself: a file held 2 µs late takes them off its own duration, and the next one
// is placed where it was, the rounding of one file not adding to another's.
func concatHeldDurations(stats []ffmpeg.FFProbeStats, durations, gaps []time.Duration) (held []time.Duration) {
	if gaps == nil {
		return durations
	}
	held = make([]time.Duration, len(durations))
	var placed, placedHeld time.Duration // where the next file is placed, with the durations given and with those returned
	for i := range durations {
		placed += durations[i].Round(time.Microsecond)
		next := placed
		if next < 0 {
			rounding := concatGapRounding(stats[0]) + time.Duration(i+1)*time.Microsecond/2
			if i+1 < len(stats) {
				rounding += concatGapRounding(stats[i+1])
			}
			if -next <= min(rounding, concatOutputTick/2) {
				next = 0
			}
		}
		held[i], placedHeld = next-placedHeld, next
	}
	return
}

// concatOutputTick is the clock of the merge: Matroska's, its video alone (see ffmpeg.Concat).
const concatOutputTick = time.Millisecond

// concatGapRounding is how far from the exact one the gap of a file's video can be read (see
// concatVideoGaps): half a tick of the video's time base and half a tick of that of the stream its file
// starts with, the coarsest of those starting with it, and the half microsecond each of the two is
// printed to. A time base that can not be read counts for nothing.
func concatGapRounding(stats ffmpeg.FFProbeStats) time.Duration {
	halfTick := func(stream *ffmpeg.FFProbeBinaryStream) time.Duration {
		tick, ok := new(big.Rat).SetString(stream.TimeBase)
		if !ok || tick.Sign() <= 0 {
			return 0
		}
		half, _ := tick.Mul(tick, big.NewRat(int64(time.Second), 2)).Float64()
		return time.Duration(half)
	}
	var video, start time.Duration
	if stream := stats.VideoTrackSkippingCovers(); stream != nil {
		video = halfTick(stream)
	}
	for _, stream := range stats.Streams {
		if gap, known := stats.StreamStartInFile(stream); known && gap.Abs() <= time.Microsecond {
			start = max(start, halfTick(stream))
		}
	}
	return video + start + time.Microsecond
}
