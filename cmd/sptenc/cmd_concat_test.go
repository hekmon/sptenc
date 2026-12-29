package main

import (
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestConcatSnapFrameRate runs concat for real on files holding their video and an audio starting at
// another time, or none: the timestamps are snapped to the frame grid whatever the gaps between the
// start of each file and its video's. The output of every directory holds the pictures of its files,
// frame k k frames after 0 rounded once to the millisecond, at the rate the files declare, at the
// original's where it is given, and at 60000/1001 where the files declare Matroska's rounding of it and
// the original is given. The Matroska files hold timestamps in milliseconds from their own start, as
// encodes do, and the second one starts at 500.5 ms: a gap in one file only, or gaps a millisecond
// apart, left the merge unsnapped, its frames up to 1 ms off.
func TestConcatSnapFrameRate(t *testing.T) {
	ctx := t.Context()
	const none = time.Duration(-1) // a file holding its video alone
	ms := time.Millisecond
	for _, tc := range []struct {
		name     string
		rate     string // the source's
		half     int    // the frames of the first file, half a second: the second starts at 500.5 ms
		ext      string
		gaps     []time.Duration // of each file: its video's start after its audio's
		original bool
	}{
		{"no audio", "24000/1001", 12, "mkv", []time.Duration{none, none}, false},
		{"single file", "25", 12, "mkv", []time.Duration{22 * ms}, false},
		{"no gap", "24000/1001", 12, "mkv", []time.Duration{0, 0}, false},
		{"the same gap in every file", "24000/1001", 12, "mkv", []time.Duration{22 * ms, 22 * ms}, false},
		{"a gap in the second file only", "24000/1001", 12, "mkv", []time.Duration{0, 22 * ms}, false},
		{"a gap in the first file only", "24000/1001", 12, "mkv", []time.Duration{22 * ms, 0}, false},
		{"gaps a millisecond apart", "30000/1001", 15, "mkv", []time.Duration{22 * ms, 22 * ms, 23 * ms}, false},
		{"a gap in the second file only, original given", "60000/1001", 30, "mkv", []time.Duration{0, 22 * ms}, true},
		{"the same gap, original given", "60000/1001", 30, "mkv", []time.Duration{22 * ms, 22 * ms}, true},
		{"another gap in every file, MP4", "60000/1001", 30, "mp4", []time.Duration{0, 22 * ms, 7 * ms}, false},
		{"an audio in one file only, MP4", "120000/1001", 60, "mp4", []time.Duration{none, 22 * ms, none}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// the frames of the files: half a second, then 23, then the 19 left
			second, third, end := tc.half, tc.half+23, tc.half+23+19
			source := filepath.Join(dir, "source.mp4")
			concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+tc.rate, "-frames:v", strconv.Itoa(end),
				"-c:v", "libx264", "-g", "100", "-bf", "2", "-x264-params", "scenecut=0", "-force_key_frames", fmt.Sprintf("expr:eq(n,%d)+eq(n,%d)", second, third), source)
			concatCutEncode(t, ctx, "libx264", "-i", source, "-c", "copy", "-f", "segment", "-segment_frames", fmt.Sprintf("%d,%d", second, third), "-reset_timestamps", "1", filepath.Join(dir, "v%d.mp4"))
			segments, frames := t.TempDir(), []int{0, second, third, end}[len(tc.gaps)]
			for i, gap := range tc.gaps {
				video, out := filepath.Join(dir, fmt.Sprintf("v%d.mp4", i)), filepath.Join(segments, fmt.Sprintf("s%d.%s", i, tc.ext))
				if tc.ext == "mkv" {
					// its timestamps in milliseconds from its own start, as sptenc's encodes have them
					encode := filepath.Join(dir, fmt.Sprintf("v%d.mkv", i))
					concatCutEncode(t, ctx, "libx264", "-i", video, "-c", "copy", encode)
					video = encode
				}
				if gap == none {
					concatCutEncode(t, ctx, "libx264", "-i", video, "-c", "copy", out)
					continue
				}
				concatCutEncode(t, ctx, "libx264", "-itsoffset", fmt.Sprintf("%.6f", gap.Seconds()), "-i", video, "-f", "lavfi", "-t", "0.2", "-i", "sine=f=440",
					"-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "flac", out)
			}
			var args []string
			if tc.original {
				args = []string{"--" + originalFileFlagName, source}
			}
			outputPath, log, err := concatRun(t, segments, args...)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, tc.rate, frameSums(t, ctx, source)[:frames])
		})
	}
}

// TestConcatMergeFrameRate holds the rate concatFrameRate merges files at on literal declarations: the
// one they all declare, as declared; where they declare one rate in several roundings, the usual rate
// it is, whichever file comes first, a two-frame MP4 file's rounding included, and the longest file's
// where it is no usual one.
func TestConcatMergeFrameRate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared []string
		frames   []int
		want     string
	}{
		{"one rate", []string{"24000/1001", "24000/1001"}, []int{1, 2}, "24000/1001"},
		{"Matroska's rounding alone", []string{"19001/317", "19001/317"}, []int{1, 2}, "19001/317"},
		{"exact then rounded", []string{"60000/1001", "19001/317"}, []int{1, 2}, "60000/1001"},
		{"rounded then exact", []string{"19001/317", "60000/1001"}, []int{2, 1}, "60000/1001"},
		{"a short file first", []string{"16000/667", "24000/1001"}, []int{2, 72}, "24000/1001"},
		{"near a usual rate", []string{"12001/500", "12000/500"}, []int{30, 2}, "24"},
		{"no usual rate near", []string{"10000/417", "10001/417"}, []int{2, 30}, "10001/417"},
	} {
		if got := concatFrameRate(tc.declared, tc.frames); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestConcatFirstFrame holds where concatFirstFrame puts the first frame of a file on literal
// timestamps, in decode order: the first picture's time where they lie a frame apart; half the
// rounding of the timestamps after it; half as late as an MP4 edit list shows the first picture, the
// others where they are; and the files refused, their pictures a frame less 1.05 ms off their frames
// or more, or half a frame where that is less: a picture missing, one cut in its last millisecond,
// pictures one tick apart, a rate that is not the file's; a time base or a rate that can not be read. And
// how far from there the file can be placed: half of what is left of the bound.
func TestConcatFirstFrame(t *testing.T) {
	const film = "24000/1001"
	// n frames from the tick given, frame ticks long, in presentation order
	every := func(first, frame int64, n int) (timestamps []int64) {
		for k := range int64(n) {
			timestamps = append(timestamps, first+k*frame)
		}
		return
	}
	// the first shown k ticks late, as an MP4 edit list starting inside it shows it
	late := func(timestamps []int64, k int64) []int64 { timestamps[0] += k; return timestamps }
	for _, tc := range []struct {
		name       string
		timestamps []int64
		timeBase   string
		frameRate  string
		want       time.Duration
		err        string
		slack      time.Duration // not compared when 0
	}{
		// (41.708333 - 1.05)/2 ms
		{"exact, decode order", []int64{2002, 5005, 3003, 4004}, "1/24000", film, 83417 * time.Microsecond, "", 20329166 * time.Nanosecond},
		{"one picture", []int64{1084}, "1/1000", film, 1084 * time.Millisecond, "", 0},
		{"before 0", []int64{-1001, 0}, "1/24000", film, -41708 * time.Microsecond, "", 0},
		// 0, 42, 83, 125: 0, 0.292, -0.417 and -0.125 ms off
		{"rounded to the millisecond", []int64{0, 125, 42, 83}, "1/1000", film, -63 * time.Microsecond, "", 0},
		// 24.6 ms into its first picture: 12.3 ms after its place
		{"cut inside the first picture", late(every(0, 1001, 9), 590), "1/24000", film, 12292 * time.Microsecond, "", 8037500 * time.Nanosecond},
		{"just under the bound", late(every(0, 1001, 9), 975), "1/24000", film, 20312*time.Microsecond + 500, "", 0},
		{"at the bound", late(every(0, 1001, 9), 976), "1/24000", film, 0, "they are up to 40.667 ms off the frames they follow each other on, its pictures 1 and 2, in the order they are shown, being 1.042 ms apart", 0},
		{"the bound of a short frame", late(every(0, 1000, 9), 499), "1/1000000", "1000/1", 250 * time.Microsecond, "", 0},
		{"a short frame, at the bound", late(every(0, 1000, 9), 500), "1/1000000", "1000/1", 0, "they are up to 0.500 ms off", 0},
		{"a picture missing", []int64{0, 125, 42}, "1/1000", film, 0, "seg_01.mkv do not lie a frame apart: at 24000/1001 fps, a frame lasting 41.708 ms, they are up to 41.583 ms off the frames they follow each other on, its pictures 2 and 3, in the order they are shown, being 83.000 ms apart", 0},
		// the least a missing picture makes with timestamps rounded to the millisecond
		{"a picture missing, the least", []int64{42, 83, 166}, "1/1000", film, 0, "its pictures 2 and 3", 0},
		{"one tick apart", []int64{0, -2000, -1999, 667}, "1/16000", film, 0, "its pictures 2 and 3, in the order they are shown, being 124.938 ms apart", 0},
		{"another rate", every(0, 1001, 30), "1/24000", "25/1", 0, "the frame rate vary", 0},
		{"no time base", []int64{0}, "", film, 0, "in a time base that can not be read", 0},
		{"no rate", []int64{0}, "1/1000", "0/0", 0, "the frame rate of seg_01.mkv can not be read", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			given := slices.Clone(tc.timestamps)
			got, slack, err := concatFirstFrame("/d/seg_01.mkv", tc.timestamps, tc.timeBase, tc.frameRate)
			if !slices.Equal(given, tc.timestamps) {
				t.Errorf("the timestamps given were changed: %v", tc.timestamps)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("want a refusal holding %q, got %v", tc.err, err)
				}
				return
			}
			if want := tc.want.Round(time.Microsecond); err != nil || got != want {
				t.Errorf("got %s (%v), want %s", got, err, want)
			}
			if tc.slack != 0 && slack != tc.slack {
				t.Errorf("got a slack of %s, want %s", slack, tc.slack)
			}
		})
	}
}

// TestConcatPlaces holds the durations concatPlaces gives on literal files: a first frame put where its
// gap leaves it, the first file's taken into account; a duration below 0; a file that would come before
// the start of the list put there where its pictures allow it, and refused a microsecond further.
func TestConcatPlaces(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name       string
		files      []concatFileVideo
		durations  []time.Duration
		firstFrame time.Duration
		err        string
	}{
		{"no gap", []concatFileVideo{{"a", 25, 0, 0, 19 * ms}, {"b", 5, 0, 0, 19 * ms}},
			[]time.Duration{1000 * ms, 200 * ms}, 0, ""},
		// b's video 60 ms after its start and a's 21 ms after: b starts 39 ms before a ends
		{"audio first", []concatFileVideo{{"a", 25, 0, 21 * ms, 19 * ms}, {"b", 5, 500 * ms, 560 * ms, 19 * ms}, {"c", 1, 0, 21 * ms, 19 * ms}},
			[]time.Duration{961 * ms, 239 * ms, 40 * ms}, 21 * ms, ""},
		{"leading pictures", []concatFileVideo{{"a", 25, 0, 0, 19 * ms}, {"b", 5, 2080 * ms, 2000 * ms, 19 * ms}, {"c", 1, 0, 0, 19 * ms}},
			[]time.Duration{1080 * ms, 120 * ms, 40 * ms}, 0, ""},
		{"below 0", []concatFileVideo{{"a", 2, 0, 0, 19 * ms}, {"b", 1, 0, -40 * ms, 19 * ms}, {"c", 1, 0, 80 * ms, 19 * ms}},
			[]time.Duration{120 * ms, -80 * ms, 40 * ms}, 0, ""},
		{"held at the start", []concatFileVideo{{"a", 1, 0, 0, 19 * ms}, {"b", 2, 0, 59 * ms, 19 * ms}, {"c", 1, 0, 0, 19 * ms}},
			[]time.Duration{0, 120 * ms, 40 * ms}, 0, ""},
		{"before the start", []concatFileVideo{{"a", 1, 0, 0, 19 * ms}, {"/d/b.mkv", 2, 0, 59*ms + time.Microsecond, 19 * ms}},
			nil, 0, "its first frame comes 59.001 ms after it, longer than the frames of the files before it last (40.000 ms): it would have to start 19.001 ms before the first file"},
		{"before the start, the rate of the merge given", []concatFileVideo{{"a", 1, 0, 0, 19 * ms}, {"b", 2, 0, 80 * ms, 19 * ms}},
			nil, 0, " -c copy -r 25/1 -time_base "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			placed, err := concatPlaces(tc.files, "25/1")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("want a refusal holding %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(placed.durations, tc.durations) || placed.firstFrame != tc.firstFrame {
				t.Errorf("got %v from %s, want %v from %s", placed.durations, placed.firstFrame, tc.durations, tc.firstFrame)
			}
		})
	}
}

// TestConcatPlacesRounding: over 20,000 files of one frame at 24000/1001 fps, each with a gap of
// its own, the durations as the list holds them, to the microsecond, put each first frame within a
// microsecond of its exact place (with each duration rounded by itself, the last is 6.7 ms off: the
// third of a microsecond each one loses adds up).
func TestConcatPlacesRounding(t *testing.T) {
	files := make([]concatFileVideo, 20000)
	for i := range files {
		files[i] = concatFileVideo{path: "f", frames: 1, firstFrame: time.Duration(i%7) * 1111 * time.Microsecond, slack: 20 * time.Millisecond}
	}
	placed, err := concatPlaces(files, "24000/1001")
	if err != nil {
		t.Fatal(err)
	}
	var start time.Duration
	for i, file := range files {
		exact := new(big.Rat).SetFrac64(int64(i)*1001*int64(time.Second), 24000)
		at, _ := new(big.Rat).Sub(new(big.Rat).SetInt64(int64(start+file.firstFrame-placed.firstFrame)), exact).Float64()
		if math.Abs(at) > float64(time.Microsecond) {
			t.Fatalf("the first frame of file %d is %.3f µs off its place", i, at/1000)
		}
		start += placed.durations[i].Round(time.Microsecond)
	}
}

// TestConcatFileStart: the start of the file as ffprobe prints it, to the microsecond, 0 for a file
// declaring none, and one that can not be read refused.
func TestConcatFileStart(t *testing.T) {
	for _, tc := range []struct {
		start string
		want  time.Duration
		err   bool
	}{
		{"0.000000", 0, false}, {"-0.021333", -21333 * time.Microsecond, false}, {"1.483333", 1483333 * time.Microsecond, false},
		{"", 0, false}, {"N/A", 0, false}, {"abc", 0, true},
	} {
		got, err := concatFileStart("/d/a.mkv", ffmpeg.FFProbeStats{Format: &ffmpeg.FFProbeFormat{StartTime: tc.start}})
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%q: got %s (%v), want %s", tc.start, got, err, tc.want)
		}
	}
	if got, err := concatFileStart("/d/a.mkv", ffmpeg.FFProbeStats{}); got != 0 || err != nil {
		t.Errorf("no format: got %s (%v)", got, err)
	}
}

// TestConcatMergeError holds what is wrong with the packets of a merge on literal ones: their number, one
// without a timestamp, the first one off its frame, two at one time, and nothing for a merge right to
// its rounding, in decode order, at frames shorter than a millisecond too.
func TestConcatMergeError(t *testing.T) {
	for _, tc := range []struct {
		name       string
		timestamps []int64
		missing    int // packets without a timestamp
		timeBase   string
		rate       string
		frames     int
		want       string
	}{
		{"right", []int64{0, 125, 42, 83}, 0, "1/1000", "24000/1001", 4, ""},
		{"a half rounded up", []int64{0, 17, 33, 50, 67, 83, 100, 117, 133, 150}, 0, "1/1000", "60/1", 10, ""},
		{"halves either way", []int64{0, 13, 25, 37}, 0, "1/1000", "80/1", 4, ""},
		{"a packet fewer", []int64{0, 42}, 0, "1/1000", "24000/1001", 3, "it holds 2 video packets where the files hold 3"},
		{"fewer, the first ones", []int64{42, 83}, 0, "1/1000", "24000/1001", 3, "it holds 2 video packets where the files hold 3, its frame 0 is at 0.042 s, not at 0.000 s"},
		{"onto the next one", []int64{0, 125, 83, 83}, 0, "1/1000", "24000/1001", 4, "its frame 1 is at 0.083 s, not at 0.042 s"},
		{"a millisecond off", []int64{0, 42, 84, 125}, 0, "1/1000", "24000/1001", 4, "its frame 2 is at 0.084 s, not at 0.083 s"},
		{"no timestamp", []int64{0, 42}, 1, "1/1000", "24000/1001", 3, "1 of its video packets have no presentation timestamp"},
		{"one time, frames of 0.5 ms", []int64{0, 1, 1}, 0, "1/1000", "2000/1", 3, "its frames 1 and 2 are both at 0.001 s"},
		{"no time base", []int64{0}, 0, "", "24000/1001", 1, "can not be placed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := concatMergeError(ffmpeg.VideoPacketCount{Packets: len(tc.timestamps) + tc.missing, NoTimestamp: tc.missing,
				Timestamps: tc.timestamps, TimeBase: tc.timeBase}, tc.frames, tc.rate)
			if tc.want == "" {
				if err != nil {
					t.Errorf("want none, got %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want %q, got %v", tc.want, err)
			}
		})
	}
}

// TestConcatReadsTheMergeBack merges for real a file twice: right, its output is kept; the second
// one put a frame late, or a frame more expected than the files hold, it is an error saying what is
// off and the output is removed.
func TestConcatReadsTheMergeBack(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	file, _ := concatYUV420P(t, ctx, dir, "plain.mkv")
	frames := len(concatVideoPTS(t, ctx, file))
	video := concatFileVideo{path: file, frames: frames, slack: 20 * time.Millisecond}
	output := filepath.Join(dir, "output.mkv")
	for _, tc := range []struct {
		name   string
		change func(placed *concatPlacement)
		want   string
	}{
		{"right", func(*concatPlacement) {}, ""},
		{"a frame late", func(placed *concatPlacement) { placed.durations[0] += time.Second / 24 },
			fmt.Sprintf("the merge does not hold the frames of the files, each at its time: its frame %d is at", frames)},
		{"a frame more", func(placed *concatPlacement) { placed.frames++ },
			fmt.Sprintf("it holds %d video packets where the files hold %d", 2*frames, 2*frames+1)},
	} {
		placed, err := concatPlaces([]concatFileVideo{video, video}, "24/1")
		if err != nil {
			t.Fatal(err)
		}
		tc.change(&placed)
		err = liveConcatDuration(ctx, t.TempDir(), output, []string{file, file}, placed, "24/1", 0, false)
		_, statErr := os.Stat(output)
		if tc.want == "" {
			if err != nil || statErr != nil {
				t.Errorf("%s: want the output kept, got %v (%v)", tc.name, err, statErr)
			}
			if err = os.Remove(output); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.want, err)
		}
		if !os.IsNotExist(statErr) {
			t.Errorf("%s: want nothing left at the output's path, got %v", tc.name, statErr)
		}
	}
}

// TestConcatRefusesAVideoWithoutKeyframe runs concat for real on the packets of an H.264 clip before its
// second keyframe, the first left out (-ss after -i, -copyinkf): refused, a stream copy writing none
// of them.
func TestConcatRefusesAVideoWithoutKeyframe(t *testing.T) {
	ctx := t.Context()
	clip, _ := concatCutClip(t, ctx, "0")
	cut := filepath.Join(t.TempDir(), "cut.mkv")
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-ss", "0.2", "-t", "0.4", "-c", "copy", "-copyinkf", cut)
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if count.BeforeKeyframe != count.Packets {
		t.Fatalf("the cut was meant to hold no keyframe, got %+v: the case is not made", count)
	}
	concatRefused(t, concatDir(t, cut), "the video of seg_01.mkv holds no keyframe")
}

func TestMatroskaApproximatedRate(t *testing.T) {
	tests := []struct {
		frameRate string
		usualRate string
		found     bool
	}{
		// what Matroska gives back for 59.94, 119.88 and 47.952 fps
		{"19001/317", "60000/1001", true},
		{"29011/242", "120000/1001", true},
		{"7001/146", "48000/1001", true},
		// usual rates, exact in Matroska: nothing to tell
		{"24000/1001", "", false},
		{"30000/1001", "", false},
		{"25/1", "", false},
		{"60/1", "", false},
		{"31/1", "", false},
		// near no usual rate (23.98 fps: 2e-4 from 23.976, 8e-4 from 24)
		{"10000/417", "", false},
		{"abc", "", false},
		{"0/0", "", false},
	}
	for _, tt := range tests {
		usualRate, found := matroskaApproximatedRate(tt.frameRate)
		if found != tt.found || (found && usualRate != tt.usualRate) {
			t.Errorf("matroskaApproximatedRate(%q) = %q, %t, want %q, %t", tt.frameRate, usualRate, found, tt.usualRate, tt.found)
		}
	}
}
