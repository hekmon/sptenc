package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGenerateConcatList(t *testing.T) {
	tmpDir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get the current directory: %v", err)
	}
	absFile := filepath.Join(tmpDir, `we'ird`, "seg_000001.mkv")

	listPath, err := GenerateConcatList(tmpDir, []string{
		filepath.Join("relative", "seg_000000.mkv"),
		absFile,
	}, nil)
	if err != nil {
		t.Fatalf("GenerateConcatList failed: %v", err)
	}
	content, err := os.ReadFile(string(listPath))
	if err != nil {
		t.Fatalf("failed to read the generated list: %v", err)
	}

	expected := concatScriptHeader + "\n" +
		// relative paths must be made absolute: ffmpeg resolves them against the list directory
		"file '" + filepath.Join(cwd, "relative", "seg_000000.mkv") + "'\n" +
		// quotes must be escaped the ffmpeg way
		"file '" + strings.ReplaceAll(absFile, `'`, `'\''`) + "'\n"
	if string(content) != expected {
		t.Errorf("unexpected concat list:\n%s\nexpected:\n%s", content, expected)
	}
}

func TestGenerateConcatList_NoFiles(t *testing.T) {
	if _, err := GenerateConcatList(t.TempDir(), nil, nil); err == nil {
		t.Error("expected an error with no files")
	}
}

func TestGenerateConcatList_Durations(t *testing.T) {
	tmpDir := t.TempDir()
	files := []string{
		filepath.Join(tmpDir, "seg_000000.mkv"),
		filepath.Join(tmpDir, "seg_000001.mkv"),
	}
	// 60 and 886 frames at 24000/1001 fps, rounded to the microsecond
	listPath, err := GenerateConcatList(tmpDir, files, []time.Duration{
		2502500 * time.Microsecond,
		36953583 * time.Microsecond,
	})
	if err != nil {
		t.Fatalf("GenerateConcatList failed: %v", err)
	}
	content, err := os.ReadFile(string(listPath))
	if err != nil {
		t.Fatalf("failed to read the generated list: %v", err)
	}
	expected := concatScriptHeader + "\n" +
		"file '" + files[0] + "'\n" +
		"duration 2.502500\n" +
		"file '" + files[1] + "'\n" +
		"duration 36.953583\n"
	if string(content) != expected {
		t.Errorf("unexpected concat list:\n%s\nexpected:\n%s", content, expected)
	}
}

func TestGenerateConcatList_DurationsMismatch(t *testing.T) {
	tmpDir := t.TempDir()
	files := []string{filepath.Join(tmpDir, "a.mkv"), filepath.Join(tmpDir, "b.mkv")}
	if _, err := GenerateConcatList(tmpDir, files, []time.Duration{time.Second}); err == nil {
		t.Error("expected an error with fewer durations than files")
	}
}

// TestGenerateConcatListNegativeDurations: a negative duration is written as long as the sum of the
// durations up to it, as written to the microsecond, stays at or above 0, the concat demuxer's rule;
// a list one of whose sums is below 0, the first duration's or the last's included, is refused.
func TestGenerateConcatListNegativeDurations(t *testing.T) {
	tmpDir := t.TempDir()
	files := []string{filepath.Join(tmpDir, "a.mkv"), filepath.Join(tmpDir, "b.mkv"), filepath.Join(tmpDir, "c.mkv")}
	for _, tc := range []struct {
		name      string
		durations []time.Duration
		written   string
	}{
		{"back to 0", []time.Duration{time.Second, -time.Second, time.Second}, "duration -1.000000\n"},
		{"rounded to 0", []time.Duration{time.Second, -1000000400 * time.Nanosecond, time.Second}, "duration -1.000000\n"},
		{"below 0", []time.Duration{time.Second, -1000001 * time.Microsecond, time.Second}, ""},
		{"first", []time.Duration{-time.Microsecond, time.Second, time.Second}, ""},
		{"last", []time.Duration{time.Second, time.Second, -2000001 * time.Microsecond}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listPath, err := GenerateConcatList(tmpDir, files, tc.durations)
			if tc.written == "" {
				if err == nil || !strings.Contains(err.Error(), "which the concat demuxer refuses") {
					t.Errorf("want the list refused, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(string(listPath))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(content), tc.written) {
				t.Errorf("want %q in:\n%s", tc.written, content)
			}
		})
	}
}

func TestFrameGridSnap(t *testing.T) {
	first := -62700 * time.Microsecond
	tests := []struct {
		frameRate  string
		firstFrame *time.Duration
		expected   string
	}{
		{"24000/1001", nil, "setts=pts='if(eq(PTS,NOPTS),NOPTS,STARTPTS+round(round((PTS-STARTPTS)*TB*24000/1001)*1001/TB/24000))'" +
			":dts='if(eq(DTS,NOPTS),NOPTS,STARTPTS+round(round((DTS-STARTPTS)*TB*24000/1001)*1001/TB/24000))'"},
		{"25", nil, "setts=pts='if(eq(PTS,NOPTS),NOPTS,STARTPTS+round(round((PTS-STARTPTS)*TB*25/1)*1/TB/25))'" +
			":dts='if(eq(DTS,NOPTS),NOPTS,STARTPTS+round(round((DTS-STARTPTS)*TB*25/1)*1/TB/25))'"},
		// 59.94 fps as the Matroska demuxer reads it
		{"19001/317", nil, "setts=pts='if(eq(PTS,NOPTS),NOPTS,STARTPTS+round(round((PTS-STARTPTS)*TB*19001/317)*317/TB/19001))'" +
			":dts='if(eq(DTS,NOPTS),NOPTS,STARTPTS+round(round((DTS-STARTPTS)*TB*19001/317)*317/TB/19001))'"},
		// the first frame given, before the start of the first file
		{"24000/1001", &first, "setts=pts='if(eq(PTS,NOPTS),NOPTS,round(round((PTS*TB-(-62700)/1000000)*24000/1001)*1001/TB/24000))'" +
			":dts='if(eq(DTS,NOPTS),NOPTS,round(round((DTS*TB-(-62700)/1000000)*24000/1001)*1001/TB/24000)-round(64*1001/TB/24000))'"},
	}
	for _, tt := range tests {
		bsf, err := frameGridSnap(tt.frameRate, tt.firstFrame)
		if err != nil {
			t.Errorf("frameGridSnap(%q, %v) failed: %v", tt.frameRate, tt.firstFrame, err)
			continue
		}
		if bsf != tt.expected {
			t.Errorf("frameGridSnap(%q, %v) = %s\nexpected %s", tt.frameRate, tt.firstFrame, bsf, tt.expected)
		}
	}
}

func TestFrameGridSnap_InvalidFrameRate(t *testing.T) {
	for _, frameRate := range []string{"", "23.976", "0/1", "24000/0", "-24000/1001", "24000/-1001", "24000/1001/1", "abc"} {
		for _, firstFrame := range []*time.Duration{nil, new(time.Duration)} {
			if _, err := frameGridSnap(frameRate, firstFrame); err == nil {
				t.Errorf("expected an error with frame rate %q", frameRate)
			}
		}
	}
}

// TestConcatArgs holds where the snap computes: on the millisecond of the output (-time_base:v
// before the filter) for the video alone written to Matroska, in the time base of the files
// otherwise, and nothing of it without a frame rate; and which stream the video alone is (see
// ConcatConfig.VideoStreamIndex): the first video stream (0:v:0) for an index of 0, the zero value
// a caller setting VideoOnly alone leaves, the stream of the index above 0, a negative index
// refused. The frame rate is stated (-r:v) beside that millisecond where the first frame is given alone.
func TestConcatArgs(t *testing.T) {
	snap, err := frameGridSnap("24000/1001", nil)
	if err != nil {
		t.Fatal(err)
	}
	firstFrame := 21333 * time.Microsecond
	snapFromFirst, err := frameGridSnap("24000/1001", &firstFrame)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		videoOnly   bool
		videoStream int
		outputPath  string
		frameRate   string
		want        []string // the arguments after "-c copy"
		wantMap     string   // the stream mapped, none for every stream
	}{
		{"video alone, Matroska", true, 0, "out.mkv", "24000/1001", []string{"-time_base:v", "1/1000", "-bsf:v", snap, "out.mkv"}, "0:v:0"},
		{"every stream, Matroska", false, 0, "out.mkv", "24000/1001", []string{"-bsf:v", snap, "out.mkv"}, ""},
		{"video alone, MP4", true, 0, "out.mp4", "24000/1001", []string{"-bsf:v", snap, "out.mp4"}, "0:v:0"},
		{"video alone, Matroska, no frame rate", true, 0, "out.mkv", "", []string{"out.mkv"}, "0:v:0"},
		{"video alone, after a cover", true, 1, "out.mkv", "", []string{"out.mkv"}, "0:1"},
		{"every stream, an index given", false, 2, "out.mkv", "", []string{"out.mkv"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := concatArgs(ConcatConfig{ConcatListPath: "list.txt", OutputPath: tc.outputPath, VideoOnly: tc.videoOnly,
				VideoStreamIndex: tc.videoStream, FrameRate: tc.frameRate})
			if err != nil {
				t.Fatal(err)
			}
			copyAt := slices.Index(args, "copy")
			if copyAt < 1 || args[copyAt-1] != "-c" {
				t.Fatalf("no -c copy in %q", args)
			}
			if got := args[copyAt+1:]; !slices.Equal(got, tc.want) {
				t.Errorf("arguments after -c copy: %q, want %q", got, tc.want)
			}
			var mapped []string
			for i, arg := range args {
				if arg == "-map" && i+1 < len(args) {
					mapped = append(mapped, args[i+1])
				}
			}
			if want := []string{tc.wantMap}; tc.wantMap == "" && len(mapped) != 0 || tc.wantMap != "" && !slices.Equal(mapped, want) {
				t.Errorf("-map %q in %q, want %q", mapped, args, tc.wantMap)
			}
		})
	}
	if _, err := concatArgs(ConcatConfig{ConcatListPath: "list.txt", OutputPath: "out.mkv", VideoOnly: true, VideoStreamIndex: -1}); err == nil {
		t.Error("expected a negative video stream index refused")
	}
	// a caller setting VideoOnly alone, the index left out: the first video stream, not stream 0
	// (the audio of files holding it first)
	args, err := concatArgs(ConcatConfig{ConcatListPath: "list.txt", OutputPath: "out.mkv", VideoOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		"-i", "list.txt", "-map", "0:v:0", "-c", "copy", "out.mkv"}
	if !slices.Equal(args, want) {
		t.Errorf("the index left out: %q, want %q", args, want)
	}
	// the first frame given: the timestamps kept (-copyts, before the input), the grid from there
	args, err = concatArgs(ConcatConfig{ConcatListPath: "list.txt", OutputPath: "out.mkv", VideoOnly: true, FrameRate: "24000/1001", FirstFrame: &firstFrame})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64), "-copyts",
		"-i", "list.txt", "-map", "0:v:0", "-c", "copy", "-time_base:v", "1/1000", "-r:v", "24000/1001", "-bsf:v", snapFromFirst, "out.mkv"}
	if !slices.Equal(args, want) {
		t.Errorf("the first frame given: %q, want %q", args, want)
	}
	// into MP4, no clock is stated for the filter: no rate either, which would be its clock
	args, err = concatArgs(ConcatConfig{ConcatListPath: "list.txt", OutputPath: "out.mp4", VideoOnly: true, FrameRate: "24000/1001", FirstFrame: &firstFrame})
	if err != nil {
		t.Fatal(err)
	}
	if want = []string{"-c", "copy", "-bsf:v", snapFromFirst, "out.mp4"}; !slices.Equal(args[len(args)-len(want):], want) {
		t.Errorf("the first frame given, MP4: %q, want it to end with %q", args, want)
	}
}

// TestConcatRateMovesNoPacket runs the arguments Concat builds with the first frame given on two MP4 files whose
// times were rounded to the millisecond, as they are and without the frame rate they state: the same packets,
// by their times, duration, flags, size and content, and the rate of the frames declared by the first alone.
// H.264 with B-frames, and PNG, whose blocks hold the decode timestamps. Stated without the time base beside
// it, the rate would be the clock of the snap, and frames would come at one time.
func TestConcatRateMovesNoPacket(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := t.Context()
	run := func(t *testing.T, bin string, args ...string) string {
		t.Helper()
		output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %q: %s\n%s", bin, args, err, output)
		}
		return string(output)
	}
	for _, tc := range []struct {
		encoder string
		options []string
	}{{"libx264", []string{"-pix_fmt", "yuv420p", "-bf", "3"}}, {"png", []string{"-pix_fmt", "rgb24"}}} {
		for rate, declared := range map[string]string{"24000/1001": "24000/1001", "30000/1001": "30000/1001", "60000/1001": "19001/317"} {
			t.Run(tc.encoder+" "+rate, func(t *testing.T) {
				encoders, err := GetEncoders(ctx)
				if err != nil || !encoders.Has(tc.encoder) {
					t.Skipf("%s not available (%v)", tc.encoder, err)
				}
				dir := t.TempDir()
				var files []string
				var durations []time.Duration
				num, den, err := frameRateFraction(rate)
				if err != nil {
					t.Fatal(err)
				}
				for i, frames := range []int64{97, 45} {
					encoded, path := filepath.Join(dir, fmt.Sprintf("seg_%d.mkv", i)), filepath.Join(dir, fmt.Sprintf("seg_%d.mp4", i))
					run(t, FFMPEGBinary, slices.Concat([]string{"-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "testsrc2=size=96x64:rate=" + rate,
						"-frames:v", strconv.FormatInt(frames, 10), "-c:v", tc.encoder}, tc.options, []string{encoded})...)
					run(t, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", encoded, "-c", "copy", path)
					files, durations = append(files, path), append(durations, time.Duration(frames*den*int64(time.Second)/num))
				}
				list, err := GenerateConcatList(dir, files, durations)
				if err != nil {
					t.Fatal(err)
				}
				outputs := [2]string{filepath.Join(dir, "with.mkv"), filepath.Join(dir, "without.mkv")}
				var packets, rates [2]string
				for i, output := range outputs {
					args, err := concatArgs(ConcatConfig{ConcatListPath: list, ConcatUnsafe: true, OutputPath: output, VideoOnly: true,
						FrameRate: rate, FirstFrame: new(time.Duration)})
					if err != nil {
						t.Fatal(err)
					}
					stated := slices.Index(args, "-r:v")
					if stated < 0 {
						t.Fatalf("no -r:v in %q", args)
					}
					if i == 1 {
						args = slices.Delete(args, stated, stated+2)
					}
					run(t, FFMPEGBinary, args...)
					packets[i] = run(t, FFProbeBinary, "-v", "error", "-show_packets", "-show_data_hash", "md5", "-show_entries",
						"packet=pts,dts,duration,flags,size,data_hash", "-of", "csv=p=0", output)
					rates[i] = strings.TrimSpace(run(t, FFProbeBinary, "-v", "error", "-show_entries", "stream=r_frame_rate", "-of", "csv=p=0", output))
				}
				if lines := strings.Count(packets[0], "\n"); lines != 142 {
					t.Errorf("%d packets, want 142", lines)
				}
				if packets[0] != packets[1] {
					t.Errorf("the packets are not those of the merge stating no rate:\n%s\nwithout it:\n%s", packets[0], packets[1])
				}
				if rates[0] != declared || rates[1] == declared {
					t.Errorf("want %s declared with the rate stated and another without it, got %s and %s", declared, rates[0], rates[1])
				}
			})
		}
	}
}

// TestConcatSnapKeepsMissingTimestamps runs the arguments Concat builds for the video alone in
// Matroska, a filter in front of the snap taking the presentation timestamp off every packet: the
// timestamps must reach the snap still missing, which it keeps, and the muxer refuse them, as it
// refuses a file whose packets have none. Segments holding AAC audio, at 1/100000 with ffmpeg's
// master build of 2026-12 (N-130592): rescaled to the millisecond by setts itself (its prescale
// option), a missing timestamp came out as a number and the output was written, exit status 0.
func TestConcatSnapKeepsMissingTimestamps(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	var files []string
	var durations []time.Duration
	for i := range 2 {
		path := filepath.Join(dir, fmt.Sprintf("seg_%d.mkv", i))
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "1.08", "-c:v", "mpeg4", "-bf", "2", "-q:v", "5", "-c:a", "aac", path).CombinedOutput(); err != nil {
			t.Fatalf("segment: %s\n%s", err, output)
		}
		files = append(files, path)
		durations = append(durations, 1084083*time.Microsecond) // 26 frames
	}
	list, err := GenerateConcatList(dir, files, durations)
	if err != nil {
		t.Fatalf("list: %s", err)
	}
	for _, missing := range []bool{false, true} {
		args, err := concatArgs(ConcatConfig{ConcatListPath: list, ConcatUnsafe: true, OutputPath: filepath.Join(dir, fmt.Sprintf("output_%t.mkv", missing)),
			VideoOnly: true, FrameRate: "24000/1001"})
		if err != nil {
			t.Fatal(err)
		}
		if missing {
			bsf := slices.Index(args, "-bsf:v") + 1
			if bsf == 0 {
				t.Fatalf("no -bsf:v in %q", args)
			}
			args[bsf] = "setts=pts=NOPTS," + args[bsf]
		}
		output, err := exec.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput()
		switch {
		case !missing && err != nil:
			t.Fatalf("the merge failed: %s\n%s", err, output)
		case missing && err == nil:
			t.Errorf("packets without a presentation timestamp written")
		case missing && !strings.Contains(string(output), "unknown timestamp"):
			t.Errorf("packets without a presentation timestamp refused with: %s\n%s", err, output)
		}
	}
}

// TestFrameGridSnap_Exact replays the expression written by frameGridSnap (pinned by
// TestFrameGridSnap) with the double precision operations of ffmpeg's evaluator, in the order
// it parses them (* and / from left to right), in the two time bases ffmpeg's Matroska muxer
// writes: 1/1000, and 1/100000, which its master build of 2026-12 (N-130592) chooses for a file
// holding audio. Every timestamp up to 1.5 ms away from the exact time of its frame (two
// roundings move it by 1 ms at most) must land on that time rounded once, halves away from zero:
// at the start of a file, negative decode timestamps included, and after 1, 10, 24 and 100 hours.
// The frames are counted from the first video timestamp, wherever it is: 0, as in the segments
// of sptenc, 21 and 22 ms (half a frame at 23.976 fps, where a grid counted from 0 breaks), and
// further.
//
// At 1/1000 the halves come out away from zero. At 1/100000 the expression divides by TB, which
// is not exact in double precision, and a time falling exactly half a tick between two ticks can
// come out on the tick toward zero: 37537.5 ticks, frame 9 at 23.976 fps, gives 37537. That is the
// one difference allowed there, a tick of 10 µs, and only on such a half. Concat has the filter
// compute at 1/100000 only for an output keeping the other streams of files at that clock: the
// video alone written to Matroska is handed to it at 1/1000 (see concatArgs), its start rounded to
// the millisecond (21 ms for AAC's 21.33), its frames less than a millisecond from their exact
// time from there, inside the 1.5 ms replayed.
func TestFrameGridSnap_Exact(t *testing.T) {
	for _, units := range []int64{1000, 100000} { // ticks per second
		tb := 1 / float64(units) // TB, av_q2d(1/units)
		halves := 0              // halves come out toward zero
		for _, rate := range []struct{ num, den int64 }{
			{24000, 1001}, {30000, 1001}, {60000, 1001}, {120000, 1001},
			{19001, 317}, // 59.94 fps as read from Matroska
			{24, 1}, {25, 1}, {30, 1}, {50, 1}, {60, 1}, {120, 1},
		} {
			num, den := float64(rate.num), float64(rate.den)
			for _, startMS := range []int64{0, 21, 22, 125, 500, 3600000} { // STARTPTS, in ms
				start := startMS * units / 1000
				for _, hours := range []int64{0, 1, 10, 24, 100} {
					first := hours*3600*rate.num/rate.den - 3
					for frame := first; frame < first+3000; frame++ {
						// the exact time of the frame, from the first one, is exact/rate.num ticks
						exact := frame * rate.den * units
						expected := start + divRoundHalfAway(exact, rate.num)
						half := (2*exact)%(2*rate.num) == rate.num || (2*exact)%(2*rate.num) == -rate.num
						towardZero := expected - 1
						if exact < 0 {
							towardZero = expected + 1
						}
						// the ticks around the exact time, and those 1.5 ms away
						edge := 3 * units / 2000
						for _, away := range []int64{-edge, -edge + 1, -2, -1, 0, 1, 2, edge - 1, edge} {
							timestamp := expected + away
							if 2*abs64((timestamp-start)*rate.num-exact)*1000 > 3*rate.num*units {
								continue // more than 1.5 ms away
							}
							index := math.Round((float64(timestamp) - float64(start)) * tb * num / den)
							got := int64(float64(start) + math.Round(index*den/tb/num))
							if got == expected {
								continue
							}
							if units != 1000 && half && got == towardZero {
								halves++
								continue
							}
							t.Fatalf("1/%d, %d/%d fps from %d ms, frame %d: tick %d snapped to %d, expected %d",
								units, rate.num, rate.den, startMS, frame, timestamp, got, expected)
						}
					}
				}
			}
		}
		t.Logf("1/%d: %d timestamps snapped to the tick toward zero of a half", units, halves)
	}
}

// TestFrameGridSnapFirstFrame_Exact replays, as TestFrameGridSnap_Exact does, the expression counted from
// a first frame given, on the millisecond, on timestamps as far from their frame as the concat command
// lets them be: half of a frame less 1.05 ms, or half of half a frame where that is more, 4 µs for the
// times of the list and the first frame's written to the microsecond, then rounded to the millisecond. Each lands on the time of its frame
// rounded once.
func TestFrameGridSnapFirstFrame_Exact(t *testing.T) {
	const tb = 1 / float64(1000)
	for _, rate := range []struct{ num, den int64 }{
		{24000, 1001}, {24, 1}, {25, 1}, {30000, 1001}, {50, 1}, {60000, 1001}, {19001, 317}, {120000, 1001}, {120, 1}, {240, 1},
	} {
		num, den := float64(rate.num), float64(rate.den)
		frameTime := 1000 * den / num // in ms
		furthest := max(frameTime-1.05, frameTime/2)/2 + 0.004
		for _, hours := range []int64{0, 1, 24} {
			first := hours * 3600 * rate.num / rate.den
			for frame := first; frame < first+2000; frame++ {
				expected := divRoundHalfAway(frame*rate.den*1000, rate.num)
				for _, away := range []float64{-furthest, 0, furthest} {
					for _, firstFrame := range []float64{-83417, 0, 21333} { // in µs
						pts := math.Round(float64(frame)*frameTime + away + firstFrame/1000)
						got := math.Round(math.Round((pts*tb-firstFrame/1000000)*num/den) * den / tb / num)
						if int64(got) != expected {
							t.Fatalf("%d/%d fps, frame %d, %.3f ms away, the first at %.0f µs: %d ms, want %d", rate.num, rate.den, frame, away, firstFrame, int64(got), expected)
						}
					}
				}
			}
		}
	}
}

// divRoundHalfAway returns a/b rounded to the nearest integer, halves away from zero (b > 0).
func divRoundHalfAway(a, b int64) int64 {
	if a < 0 {
		return -((-2*a + b) / (2 * b))
	}
	return (2*a + b) / (2 * b)
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// TestConcatSnap merges for real segments whose video does not land at 0 in the output, with the
// snap, as the encode pipeline and the concat command do. Three segments of 26, 51 and 30 frames
// at 23.976 fps, with B-frames. The output must hold every frame once, on one grid counted from
// its first frame (frames of 41 to 42 ms, no timestamp shared, decode timestamps increasing),
// and its video where the segments have it against their audio. Counted from 0, the grid gave
// timestamps shared by two frames with AAC audio in Matroska, and moved the video against its
// audio by 20 ms in the other two cases (see frameGridSnap). The video only cases are the merges
// of the encode pipeline: its encodes, which start with their video wherever it starts, and the
// reference of the final VMAF of a pre-split directory, the video of its segments alone.
func TestConcatSnap(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	// The pts and dts of the packets of a stream, in file order, in seconds, and the tick of the
	// stream's time base. Read as rationals from the integers of the file: the master build of
	// ffmpeg of 2026-12 (N-130592) writes a Matroska file holding audio at 1/100000, where 9.0.2
	// and that build write 1/1000 for the video alone, and a float read of 0.5005 s gives 500 ms.
	packets := func(path, stream string) (pts, dts []*big.Rat, tick *big.Rat) {
		t.Helper()
		output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", stream,
			"-show_entries", "stream=time_base", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		timeBase := strings.TrimRight(strings.TrimSpace(string(output)), ",")
		tick, ok := new(big.Rat).SetString(timeBase)
		if !ok || tick.Sign() <= 0 || strings.Contains(timeBase, "\n") {
			t.Fatalf("time base %q of %s in %s", timeBase, stream, path)
		}
		output, err = exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", stream,
			"-show_entries", "packet=pts,dts", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		for _, line := range strings.Fields(string(output)) {
			fields := strings.Split(line, ",")
			if len(fields) < 2 {
				t.Fatalf("packet %q of %s: no pts and dts", line, path)
			}
			values := make([]*big.Rat, 2)
			for i := range values {
				value, err := strconv.ParseInt(fields[i], 10, 64)
				if err != nil {
					t.Fatalf("packet %q of %s: %s", line, path, err)
				}
				values[i] = new(big.Rat).Mul(big.NewRat(value, 1), tick)
			}
			pts, dts = append(pts, values[0]), append(dts, values[1])
		}
		return pts, dts, tick
	}
	// a time in seconds rounded to the given tick, halves away from zero, as ffmpeg's rescaling
	// rounds; with towardZero, a time exactly half a tick between two ticks goes to the one toward
	// zero instead
	roundTo := func(seconds, tick *big.Rat, towardZero bool) *big.Rat {
		ticks := new(big.Rat).Quo(seconds, tick)
		twice := new(big.Int).Mul(ticks.Num(), big.NewInt(2))
		twiceDen := new(big.Int).Mul(ticks.Denom(), big.NewInt(2))
		isHalf := new(big.Int).Mod(twice, twiceDen).Cmp(ticks.Denom()) == 0
		rounded := new(big.Int)
		if ticks.Sign() >= 0 {
			// floor((2n + d) / 2d)
			rounded.Div(new(big.Int).Add(twice, ticks.Denom()), twiceDen)
			if isHalf && towardZero {
				rounded.Sub(rounded, big.NewInt(1))
			}
		} else {
			// -floor((-2n + d) / 2d)
			rounded.Div(new(big.Int).Add(new(big.Int).Neg(twice), ticks.Denom()), twiceDen)
			rounded.Neg(rounded)
			if isHalf && towardZero {
				rounded.Add(rounded, big.NewInt(1))
			}
		}
		return new(big.Rat).Mul(new(big.Rat).SetInt(rounded), tick)
	}
	milliseconds := func(seconds *big.Rat) int64 {
		return new(big.Rat).Mul(roundTo(seconds, big.NewRat(1, 1000), false), big.NewRat(1000, 1)).Num().Int64()
	}
	asMilliseconds := func(seconds *big.Rat) string {
		return new(big.Rat).Mul(seconds, big.NewRat(1000, 1)).FloatString(3)
	}
	// how long after the first audio packet the first video frame comes, in seconds
	videoAfterAudio := func(path string) *big.Rat {
		t.Helper()
		videoPTS, _, _ := packets(path, "v:0")
		audioPTS, _, _ := packets(path, "a:0")
		return new(big.Rat).Sub(slices.MinFunc(videoPTS, (*big.Rat).Cmp), slices.MinFunc(audioPTS, (*big.Rat).Cmp))
	}
	segmentsFrames := []int{26, 51, 30}
	segmentsLengths := []string{"1.08", "2.12", "1.25"} // what -t cuts those frames with
	durations := make([]time.Duration, len(segmentsFrames))
	totalFrames := 0
	for i, frames := range segmentsFrames {
		durations[i] = time.Duration(math.Round(float64(frames)*1001/24000*1e6)) * time.Microsecond
		totalFrames += frames
	}
	// a set of segments: video alone (audio ""), or with an audio stream
	segments := func(dir, container, audio string) (paths []string) {
		t.Helper()
		for i, length := range segmentsLengths {
			path := filepath.Join(dir, fmt.Sprintf("seg_%d_%s.%s", i, audio, container))
			args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001"}
			if audio != "" {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-c:a", audio)
			}
			run(append(args, "-t", length, "-c:v", "mpeg4", "-bf", "2", "-q:v", "5", path)...)
			paths = append(paths, path)
		}
		return
	}
	dir := t.TempDir()
	videoOnly := segments(dir, "mkv", "")
	flac := segments(dir, "mkv", "flac")
	aac := segments(dir, "mkv", "aac")
	aacMP4 := segments(dir, "mp4", "aac")
	// the FLAC segments with their video 22 ms after their audio
	var videoLate []string
	for i, path := range flac {
		late := filepath.Join(dir, fmt.Sprintf("seg_%d_late.mkv", i))
		run("-itsoffset", "0.022", "-i", path, "-i", path, "-map", "0:v", "-map", "1:a", "-c", "copy", late)
		videoLate = append(videoLate, late)
	}
	// a video only file starting 83 ms after 0, as the encode of a segment whose video starts
	// after its audio does: the encoders number the frames from the timestamp of the first one
	videoOnlyLate := filepath.Join(dir, "seg_1_videoonly_late.mkv")
	run("-itsoffset", "0.083", "-i", videoOnly[1], "-c", "copy", videoOnlyLate)
	if video := probeVideo(t, ctx, videoOnlyLate); video.StartTime != "0.083000" {
		t.Fatalf("the video only file was expected to start at 0.083 s, got %s", video.StartTime)
	}
	for _, tc := range []struct {
		name      string
		files     []string
		videoOnly bool  // ConcatConfig.VideoOnly
		firstPTS  int64 // of the video, in ms
		wholeGrid bool  // every frame at the first one plus its time rounded to the millisecond
	}{
		// the first frame at 0: what sptenc's own segments give, and what the grid counted from 0 gave
		{"video only", videoOnly, false, 0, true},
		{"FLAC audio", flac, false, 0, true},
		// the first audio packet 21 ms before 0: ffmpeg brings the whole input 21 ms later
		{"AAC audio in Matroska", aac, false, 21, true},
		// MP4 holds the timestamps exact: the frames are at 21.333 ms plus their time, rounded once
		{"AAC audio in MP4", aacMP4, false, 21, false},
		{"video 22 ms after its audio", videoLate, false, 22, true},
		// the same video gap in every file, 0, whatever their audio starts with
		{"AAC and FLAC audio mixed", []string{aac[0], flac[1], aac[2]}, false, 21, true},
		{"FLAC and AAC audio mixed", []string{flac[0], aac[1], flac[2]}, false, 0, true},
		// a video only file starts with its video, wherever that is: no gap
		{"video only, a file not starting at 0", []string{videoOnly[0], videoOnlyLate, videoOnly[2]}, false, 0, true},
		// the video alone kept: the audio still sets where the output starts
		{"AAC audio, video only output", aac, true, 21, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			list, err := GenerateConcatList(out, tc.files, durations)
			if err != nil {
				t.Fatalf("list: %s", err)
			}
			output := filepath.Join(out, "output.mkv")
			if err := Concat(ctx, ConcatConfig{ConcatListPath: list, ConcatUnsafe: true, OutputPath: output,
				VideoOnly: tc.videoOnly, FrameRate: "24000/1001"}); err != nil {
				t.Fatalf("concat: %s", err)
			}
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatalf("probe: %s", err)
			}
			if tc.videoOnly && (len(stats.Streams) != 1 || stats.VideoTrack() == nil) {
				t.Errorf("%d streams in the output, want its video alone", len(stats.Streams))
			}
			pts, dts, outputTick := packets(output, "v:0")
			if len(pts) != totalFrames {
				t.Fatalf("%d video packets, want %d", len(pts), totalFrames)
			}
			for i := 1; i < len(dts); i++ {
				if dts[i].Cmp(dts[i-1]) <= 0 {
					t.Errorf("decode timestamp of packet %d (%s ms) not after the previous one (%s ms)", i, asMilliseconds(dts[i]), asMilliseconds(dts[i-1]))
					break
				}
			}
			slices.SortFunc(pts, (*big.Rat).Cmp)
			if got := milliseconds(pts[0]); got != tc.firstPTS {
				t.Errorf("first frame at %d ms, want %d ms", got, tc.firstPTS)
			}
			for i := 1; i < len(pts); i++ {
				frame := new(big.Rat).Sub(pts[i], pts[i-1])
				if frame.Cmp(big.NewRat(41, 1000)) < 0 || frame.Cmp(big.NewRat(42, 1000)) > 0 {
					t.Errorf("frame %d lasts %s ms (from %s ms), want 41 to 42 ms", i-1, asMilliseconds(frame), asMilliseconds(pts[i-1]))
					break
				}
			}
			if tc.wholeGrid && tc.videoOnly {
				// The video alone in Matroska: the snap computes on the output's millisecond, from
				// the first frame of the output, so each frame is that first frame plus its own time
				// from there rounded once, halves away from zero, wherever the demuxer put the first
				// video timestamp (21.33 ms in 1/100000, the first audio packet of segments muxed with
				// AAC by ffmpeg's master build of 2026-12, N-130592, 21 ms in 1/1000 with 9.0.2).
				for i := range pts {
					want := new(big.Rat).Add(pts[0], roundTo(big.NewRat(int64(i)*1001, 24000), outputTick, false))
					if pts[i].Cmp(want) != 0 {
						t.Errorf("frame %d at %s ms, want %s ms", i, asMilliseconds(pts[i]), asMilliseconds(want))
						break
					}
				}
			} else if tc.wholeGrid {
				// The grid starts where the demuxer puts the first video timestamp: the gap between
				// the first file's video and its start, exact in that file's time base. The snap
				// computes in that time base, and the muxer rounds its result to the output's: each
				// frame is the exact time of its frame rounded to the first, then to the second,
				// halves away from zero. Halves as frameGridSnap computes them: away from zero at
				// 1/1000, either way at any other time base (see TestFrameGridSnap_Exact).
				firstVideo, _, inputTick := packets(tc.files[0], "v:0")
				fileStart := slices.MinFunc(firstVideo, (*big.Rat).Cmp)
				firstStats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.files[0]})
				if err != nil {
					t.Fatalf("probe %s: %s", tc.files[0], err)
				}
				if firstStats.AudioTrack() != nil {
					audio, _, _ := packets(tc.files[0], "a:0")
					fileStart = slices.MinFunc(append([]*big.Rat{fileStart}, audio...), (*big.Rat).Cmp)
				}
				origin := new(big.Rat).Sub(slices.MinFunc(firstVideo, (*big.Rat).Cmp), fileStart)
				halvesEitherWay := inputTick.Cmp(big.NewRat(1, 1000)) != 0
				for i := range pts {
					exact := new(big.Rat).Add(origin, big.NewRat(int64(i)*1001, 24000))
					want := roundTo(roundTo(exact, inputTick, false), outputTick, false)
					other := roundTo(roundTo(exact, inputTick, halvesEitherWay), outputTick, false)
					if pts[i].Cmp(want) != 0 && pts[i].Cmp(other) != 0 {
						t.Errorf("frame %d at %s ms, want %s ms", i, asMilliseconds(pts[i]), asMilliseconds(want))
						break
					}
				}
			}
			if stats.AudioTrack() == nil {
				return
			}
			// within Matroska's millisecond of the segments' own
			got, want := videoAfterAudio(output), videoAfterAudio(tc.files[0])
			if difference := new(big.Rat).Sub(got, want); new(big.Rat).Abs(difference).Cmp(big.NewRat(1, 1000)) >= 0 {
				t.Errorf("the video comes %s ms after the audio, %s ms in the segments", asMilliseconds(got), asMilliseconds(want))
			}
		})
	}
}

// TestConcatRemovesWhatItLeft: a merge whose ffmpeg fails removes the output it left, which is no
// output (a merge refused by the Matroska muxer on a packet without a timestamp left 596 bytes), and
// returns ffmpeg's failure. The stand-in ffmpeg writes such a file and exits with status 234.
func TestConcatRemovesWhatItLeft(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "output.mkv")
	useFakeFFmpeg(t, fakeFFmpegPartial, "")
	err := Concat(context.Background(), ConcatConfig{ConcatListPath: ConcatListPath(filepath.Join(dir, "list.ffconcat")),
		OutputPath: output, VideoOnly: true})
	if err == nil || !strings.Contains(err.Error(), "exit status 234") {
		t.Errorf("want the failure of ffmpeg, exit status 234, got %v", err)
	}
	if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("want the output ffmpeg left removed, got %v", statErr)
	}
}

// TestConcatKeepsWhatIsNotItsOwn: a merge whose ffmpeg fails leaves a file that was at its output's
// path before it started, ffmpeg failing before writing (the stand-in exits with status 234 writing
// nothing) or writing over it (292 bytes), and with KeepFailedOutput what its ffmpeg wrote.
func TestConcatKeepsWhatIsNotItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name, fake string
		before     bool
		keep       bool
		wantSize   int64
	}{
		{"there before, ffmpeg writing nothing", fakeFFmpegFail, true, false, 5},
		{"there before, ffmpeg writing over it", fakeFFmpegPartial, true, false, 292},
		{"kept", fakeFFmpegPartial, false, true, 292},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			output := filepath.Join(dir, "output.mkv")
			if tc.before {
				if err := os.WriteFile(output, []byte("mine\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			useFakeFFmpeg(t, tc.fake, "")
			err := Concat(context.Background(), ConcatConfig{ConcatListPath: ConcatListPath(filepath.Join(dir, "list.ffconcat")),
				OutputPath: output, VideoOnly: true, KeepFailedOutput: tc.keep})
			if err == nil || !strings.Contains(err.Error(), "exit status 234") {
				t.Errorf("want the failure of ffmpeg, exit status 234, got %v", err)
			}
			info, statErr := os.Stat(output)
			if statErr != nil {
				t.Fatalf("want the file at the output's path kept, got %v", statErr)
			}
			if info.Size() != tc.wantSize {
				t.Errorf("the file at the output's path holds %d bytes, want %d", info.Size(), tc.wantSize)
			}
		})
	}
}
