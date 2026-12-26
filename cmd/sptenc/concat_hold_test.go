package main

import (
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// TestConcatHeldDurations holds concatHeldDurations on literal durations: a file placed below 0 by
// the rounding of its timestamps placed at 0 and the next one where it was, one placed further below
// left there for concatPlacementRefusal to refuse, on clocks of 10 µs and of a millisecond, where no
// more than half a millisecond is held back; the durations as given where no sum is below 0, and
// where the gaps are not known.
func TestConcatHeldDurations(t *testing.T) {
	us := time.Microsecond
	// video and audio both starting with the file but for the gap, on the clock given
	file := func(tick string, gap time.Duration) ffmpeg.FFProbeStats {
		return ffmpeg.FFProbeStats{
			Format: &ffmpeg.FFProbeFormat{StartTime: "0.000000"},
			Streams: []*ffmpeg.FFProbeBinaryStream{
				{CodecType: "video", TimeBase: tick, StartTime: fmt.Sprintf("%.6f", gap.Seconds())},
				{CodecType: "audio", TimeBase: tick, StartTime: "0.000000"},
			},
		}
	}
	const fine, coarse = "1/100000", "1/1000"
	for _, tc := range []struct {
		name       string
		tick       string
		frames     []time.Duration // each file's
		gaps, want []time.Duration
	}{
		{"nothing below 0", fine, []time.Duration{41708 * us, time.Second}, []time.Duration{0, 41700 * us},
			[]time.Duration{8 * us, time.Second + 41700*us}},
		{"2 µs below, clocks of 10 µs", fine, []time.Duration{41708 * us, time.Second, time.Second}, []time.Duration{0, 41710 * us, 0},
			[]time.Duration{0, time.Second + 41708*us, time.Second}},
		// 5 µs for each of the four starts, 0.5 for each printed and for the duration: 22.5 µs
		{"22 µs below, clocks of 10 µs", fine, []time.Duration{41708 * us, time.Second}, []time.Duration{0, 41730 * us},
			[]time.Duration{0, time.Second + 41708*us}},
		{"23 µs below, clocks of 10 µs", fine, []time.Duration{41708 * us, time.Second}, []time.Duration{0, 41731 * us},
			[]time.Duration{-23 * us, time.Second + 41731*us}},
		{"292 µs below, clocks of a millisecond", coarse, []time.Duration{41708 * us, time.Second}, []time.Duration{0, 42000 * us},
			[]time.Duration{0, time.Second + 41708*us}},
		{"500 µs below, clocks of a millisecond", coarse, []time.Duration{41500 * us, time.Second}, []time.Duration{0, 42000 * us},
			[]time.Duration{0, time.Second + 41500*us}},
		{"501 µs below, clocks of a millisecond", coarse, []time.Duration{41499 * us, time.Second}, []time.Duration{0, 42000 * us},
			[]time.Duration{-501 * us, time.Second + 42000*us}},
		{"two files below", fine, []time.Duration{41708 * us, 41708 * us, time.Second}, []time.Duration{0, 41710 * us, 83420 * us},
			[]time.Duration{0, 0, time.Second + 83416*us}},
		{"the whole list below", fine, []time.Duration{41708 * us}, []time.Duration{-41710 * us}, []time.Duration{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats, given := make([]ffmpeg.FFProbeStats, len(tc.frames)), slices.Clone(tc.frames)
			for i := range given {
				stats[i] = file(tc.tick, tc.gaps[i])
				given[i] += tc.gaps[i]
				if i+1 < len(given) {
					given[i] -= tc.gaps[i+1]
				}
			}
			if got := concatHeldDurations(stats, given, tc.gaps); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			if got := concatHeldDurations(stats, given, nil); !slices.Equal(got, given) {
				t.Errorf("gaps not known: got %v, want the durations given, %v", got, given)
			}
		})
	}
}

// TestConcatStartsOneFrameLate runs concat for real on a file of one frame followed by one whose video
// starts one frame after its audio, so on the very start of the first file, as the fragments ffmpeg's
// segment muxer cuts with their audio after a first frame alone: written to Matroska, that start is
// 41.71 ms on a clock of 10 µs and 42 ms on one of a millisecond, for a frame of 41.708 ms. Every
// frame of the merge must be within a millisecond of the source's, where the second file was refused
// for a place 2 µs, or 292 µs, before the first file's (seen failing so). The same video starting a
// millisecond later is refused.
func TestConcatStartsOneFrameLate(t *testing.T) {
	ctx := t.Context()
	const rate = "24000/1001"
	frame, err := core.FramesDuration(1, rate)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate, "-t", "2",
		"-c:v", "libx264", "-g", "200", "-bf", "0", "-x264-params", "scenecut=0", "-force_key_frames", "expr:eq(n,1)", clip)
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", "-f", "segment", "-segment_frames", "1", "-reset_timestamps", "1", filepath.Join(dir, "v%d.mp4"))
	files := func(late time.Duration) string {
		segments := t.TempDir()
		for i, offset := range []time.Duration{0, late} {
			concatCutEncode(t, ctx, "libx264", "-itsoffset", fmt.Sprintf("%.6f", offset.Seconds()), "-i", filepath.Join(dir, fmt.Sprintf("v%d.mp4", i)),
				"-f", "lavfi", "-t", []string{"0.04", "1.9"}[i], "-i", "sine=f=440", "-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "flac",
				filepath.Join(segments, fmt.Sprintf("s%d.mkv", i)))
		}
		return segments
	}

	segments := files(frame)
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(segments, "s1.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	if gap, known := stats.VideoStartInFile(); !known || gap <= frame.Round(time.Microsecond) {
		t.Fatalf("the second video was meant to start more than a frame after its file by the rounding of its clock, got %s (known: %t): the case is not made", gap, known)
	}
	outputPath, log, err := concatRun(t, segments)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	got, _ := concatVideoTimestamps(t, ctx, outputPath)
	if len(got) != 48 {
		t.Fatalf("%d video packets in the output, want 48", len(got))
	}
	for k := range got {
		want := new(big.Rat).Mul(big.NewRat(int64(k), 1), big.NewRat(1001, 24000))
		if off := new(big.Rat).Sub(got[k], want); new(big.Rat).Abs(off).Cmp(big.NewRat(1, 1000)) > 0 {
			t.Errorf("frame %d comes %s s from the source's", k, off.FloatString(6))
		}
	}

	concatRefused(t, files(frame+time.Millisecond), "the concat demuxer can not place s1.mkv")
}
