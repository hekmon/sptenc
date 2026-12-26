package ffmpeg

import (
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Real (shortened) ffmpeg 9.0.1 logs of a CountFrames run on a 24 fps Matroska file: the usual
// chatter at the info level, then two lines per frame printed by the metadata filter. Times are
// rounded to the millisecond by the container: 41 or 42 ms apart. One frame has no timestamp,
// one line is an error to report. Two messages of two lines, whose second line has no level, as
// ffmpeg prints a message holding a line break: a warning of ffmpeg 9.0.2 (an attachment of a codec
// it does not know), and an error written for the test.
const countFramesSampleLogs = `[info] ffmpeg stats and -progress period set to 0.1.
[info] Input #0, matroska,webm, from 'clip.mkv':
[info]   Duration: 00:00:02.02, start: 0.000000, bitrate: 177 kb/s
[info]   Stream #0:0: Video: h264 (High), yuv420p(progressive), 160x90 [SAR 1:1 DAR 16:9], 23.98 fps, 23.98 tbr, 1k tbn (default)
[info] Stream mapping:
[info]   Stream #0:0 -> #0:0 (h264 (native) -> wrapped_avframe (native))
[info] Output #0, null, to 'pipe:':
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:0    pts:0       pts_time:0
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:1    pts:42000   pts_time:0.042
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:2    pts:83000   pts_time:0.083
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[h264 @ 0x7995406000] [error] concealing 6 DC, 6 AC, 6 MV errors in P frame
[in#0/matroska,webm @ 0x7995404100] [warning] Could not find codec parameters for stream 1 (Attachment: none): unknown codec
Consider increasing the value for the 'analyzeduration' (0) and 'probesize' (5000000) options
[h264 @ 0x7995406000] [error] a message of two lines,
whose second line has no level
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:3    pts:125000  pts_time:0.125
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:4    pts:NOPTS   pts_time:NOPTS
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:5    pts:208000  pts_time:0.208
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[Parsed_metadata_2 @ 0x79954061c0] [info] frame:6    pts:250000  pts_time:0.25
[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1
[out#0/null @ 0x7995404300] [info] video:20KiB audio:0KiB subtitle:0KiB other streams:0KiB global headers:0KiB muxing overhead: unknown
[info] frame=    7 fps=0.0 q=-0.0 Lsize=N/A time=00:00:00.25 bitrate=N/A speed= 433x elapsed=0:00:00.00
`

func TestCountFramesLogs(t *testing.T) {
	var reported []error
	nbDurations, shortest, longest, _, _ := countFramesLogs(io.NopCloser(strings.NewReader(countFramesSampleLogs)), nil, func(err error) {
		reported = append(reported, err)
	})
	// Frame durations: 42, 41, 42 then 42 ms. The frame without a time breaks the chain: the
	// 83 ms between the frames around it are not a duration.
	if nbDurations != 4 || shortest != 41*time.Millisecond || longest != 42*time.Millisecond {
		t.Errorf("unexpected frame durations: %d measured, from %v to %v", nbDurations, shortest, longest)
	}
	stream := &FFProbeBinaryStream{RFrameRate: "24000/1001", AvgFrameRate: "24000/1001"}
	stream.SetReadFrames(ReadFrames{Nb: 7, NbDurations: nbDurations, ShortestDuration: shortest, LongestDuration: longest})
	if stream.NbReadFrames != 7 || !stream.IsConstantFrameRate() {
		t.Errorf("a 24 fps Matroska stream must be seen as a constant frame rate one: %+v", stream)
	}
	// Only the error lines are reported, the second line of the error with them; the info
	// chatter and the warning, its second line included, are not
	if len(reported) != 3 || !strings.Contains(reported[0].Error(), "concealing 6 DC") ||
		!strings.Contains(reported[1].Error(), "a message of two lines") || reported[2].Error() != "whose second line has no level" {
		t.Errorf("expected the error lines to be reported alone, got %v", reported)
	}
	// The times of the frames, kept when asked, the frame without one counted apart
	var timestamps []time.Duration
	if _, _, _, _, without := countFramesLogs(io.NopCloser(strings.NewReader(countFramesSampleLogs)), &timestamps, nil); without != 1 ||
		len(timestamps) != 6 || timestamps[3] != 125*time.Millisecond || timestamps[4] != 208*time.Millisecond {
		t.Errorf("want 6 frame times, 125 ms then 208 ms around the frame without one, and 1 without, got %v and %d", timestamps, without)
	}
	// No callback must not be an issue
	if nb, _, _, _, _ := countFramesLogs(io.NopCloser(strings.NewReader(countFramesSampleLogs)), nil, nil); nb != 4 {
		t.Errorf("expected 4 durations without callback, got %d", nb)
	}
}

func TestParseMetadataPTS(t *testing.T) {
	for name, tc := range map[string]struct {
		line     string
		expected time.Duration
		known    bool
		fails    bool
	}{
		"microseconds": {"[Parsed_metadata_2 @ 0x79954061c0] [info] frame:47   pts:1960000 pts_time:1.96", 1960 * time.Millisecond, true, false},
		"zero":         {"[Parsed_metadata_2 @ 0x79954061c0] [info] frame:0    pts:0       pts_time:0", 0, true, false},
		"no timestamp": {"[Parsed_metadata_2 @ 0x79954061c0] [info] frame:4    pts:NOPTS   pts_time:NOPTS", 0, false, false},
		"no pts field": {"[Parsed_metadata_2 @ 0x79954061c0] [info] frame:4    pts_time:0.125", 0, false, true},
		"garbage":      {"[Parsed_metadata_2 @ 0x79954061c0] [info] frame:4    pts:abc pts_time:0.125", 0, false, true},
		"not a frame":  {"[Parsed_metadata_2 @ 0x79954061c0] [info] sptenc=1", 0, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			frameTime, known, err := parseMetadataPTS(tc.line)
			if tc.fails {
				if err == nil {
					t.Error("expected an error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if known != tc.known || frameTime != tc.expected {
				t.Errorf("expected %v (known %t), got %v (known %t)", tc.expected, tc.known, frameTime, known)
			}
		})
	}
}

// The last progress block (progress=end) carries the final state: it must be reported.
func TestStandardProgress_ReportsEnd(t *testing.T) {
	const output = "frame=10\nfps=0.00\nout_time_us=100000\nspeed=1x\nprogress=continue\n" +
		"frame=48\nfps=0.00\nout_time_us=2002000\nspeed=433x\nprogress=end\n"
	var frames []int
	standardProgress(io.NopCloser(strings.NewReader(output)), func(stats ProgressStats) {
		frames = append(frames, stats.CurrentFrame)
	}, func(err error) {
		if !errors.Is(err, io.EOF) {
			t.Errorf("unexpected runtime error: %v", err)
		}
	})
	if len(frames) != 2 || frames[0] != 10 || frames[1] != 48 {
		t.Errorf("expected frames [10 48], got %v", frames)
	}
}

// A caller not interested in the non fatal errors must not crash the parser, whatever ffmpeg
// prints (a malformed line, an end without a progress=end block).
func TestStandardProgress_NilRuntimeError(t *testing.T) {
	const output = "garbage\nframe=abc\nprogress=continue\nframe=5\n"
	var frames []int
	standardProgress(io.NopCloser(strings.NewReader(output)), func(stats ProgressStats) {
		frames = append(frames, stats.CurrentFrame)
	}, nil)
	if len(frames) != 1 || frames[0] != 0 {
		t.Errorf("expected one report of frame 0, got %v", frames)
	}
}

// TestFrameTimestamp holds FrameTimestamp on the time bases met: Matroska's, MP4's, MPEG-TS's (the
// first frames of files written for the purpose, decoded by ffmpeg -copyts with settb=AVTB: a
// packet at 143010 in 1/90000 decoded at 1589000 µs, one at 538 in 1/12800 at 42031 µs), halves
// rounded away from zero on both sides of 0, and what it refuses.
func TestFrameTimestamp(t *testing.T) {
	for _, tc := range []struct {
		pts      int64
		timeBase string
		want     time.Duration
	}{
		{18900, "1/100000", 189 * time.Millisecond},
		{42, "1/1000", 42 * time.Millisecond},
		{143010, "1/90000", 1589 * time.Millisecond},
		{538, "1/12800", 42031 * time.Microsecond},
		{1, "1/2000000", time.Microsecond},   // 0.5 µs, up
		{-1, "1/2000000", -time.Microsecond}, // −0.5 µs, down
		{1, "1/3000000", 0},
		{-6400, "1/12800", -500 * time.Millisecond},
		{1001, "24000/1", 1001 * 24000 * time.Second},
	} {
		got, err := FrameTimestamp(tc.pts, tc.timeBase)
		if err != nil || got != tc.want {
			t.Errorf("FrameTimestamp(%d, %s): want %v, got %v (%v)", tc.pts, tc.timeBase, tc.want, got, err)
		}
	}
	for _, timeBase := range []string{"", "1000", "0/1", "1/0", "a/1", "1/-1"} {
		if _, err := FrameTimestamp(1, timeBase); err == nil {
			t.Errorf("FrameTimestamp(1, %q): want an error", timeBase)
		}
	}
	if _, err := FrameTimestamp(1<<62, "1/1"); err == nil {
		t.Error("want an error for a time out of range")
	}
}

// TestCountFramesTimestamps counts with their timestamps the frames of files whose video does not
// start at 0 (an MPEG-TS file, whose muxer starts it at 1.4 s, and an MP4 file whose video an edit
// list moves 0.5 s later) and of a Matroska file at 1/100000 (its audio beside it): each frame at
// the time FrameTimestamp gives the presentation timestamp of a frame ffprobe decodes, the times
// sptenc matches the packets' with (see FrameTimestamp, WHY -COPYTS).
func TestCountFramesTimestamps(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skip("ffmpeg not found")
	}
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	if said, err := exec.Command(FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=24",
		"-f", "lavfi", "-i", "sine", "-t", "1", "-c:v", "libx264", "-bf", "2", "-c:a", "aac", clip).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg could not write the clip (libx264, aac): %s\n%s", err, said)
	}
	for _, tc := range []struct{ name, extension string }{{"MPEG-TS", "ts"}, {"MP4 edit list", "mp4"}, {"Matroska", "mkv"}} {
		path := filepath.Join(dir, "clip."+tc.extension)
		args := []string{"-loglevel", "error", "-nostdin", "-y", "-i", clip, "-map", "0", "-c", "copy", path}
		if tc.extension == "mp4" {
			args = append([]string{"-itsoffset", "0.5"}, args...)
		}
		if tc.extension == "mkv" {
			path = clip
		} else if said, err := exec.Command(FFMPEGBinary, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s\n%s", tc.name, err, said)
		}
		probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		timeBase := probe.VideoTrackSkippingCovers().TimeBase
		listed, err := exec.Command(FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "frame=pts", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var want []time.Duration
		for field := range strings.FieldsSeq(string(listed)) {
			// ffprobe 9.0.2 ends the line with a comma, its master build of 2026-12 does not
			field, _, _ = strings.Cut(field, ",")
			pts, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				t.Fatalf("%s: ffprobe listed a frame at %q", tc.name, field)
			}
			at, err := FrameTimestamp(pts, timeBase)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, at)
		}
		frames, err := CountFrames(t.Context(), CountFramesConfig{Path: path, Timestamps: true})
		if err != nil {
			t.Fatal(err)
		}
		got := slices.Clone(frames.PTS)
		slices.Sort(got)
		slices.Sort(want)
		if len(want) != 24 || frames.Nb != 24 || frames.NbWithoutPTS != 0 || !slices.Equal(got, want) || want[0] == 0 && tc.extension != "mkv" {
			t.Errorf("%s (%s): want the 24 frames ffprobe decodes, from %v, at their timestamps, got %d frames (%d without a timestamp) at %v, ffprobe's %v",
				tc.name, timeBase, firstOr(want), frames.Nb, frames.NbWithoutPTS, got, want)
		}
	}
}

func firstOr(times []time.Duration) time.Duration {
	if len(times) == 0 {
		return 0
	}
	return times[0]
}

// TestCountFramesCopiedIntoMatroska counts the frames of MP4 cuts by an input seek as they decode
// stream-copied into Matroska, as a stream-copy merge holds them. From 3 s of 320x192 H.264 at
// 24000/1001 with two B-frames and a keyframe every 24 frames, cut by -ss 0.4 -t 0.6, whose edit list
// hides the packets from its keyframe at 0 to 0.4 s: decoded as it is, those packets give no frame,
// the decoder dropping the packets flagged discarded; copied, every packet gives one, as in the cut
// stream-copied into a Matroska file (seen failing with the copy left out). From 3 s of open-GOP
// HEVC cut by -ss 1.001 on the CRA picture of frame 24, whose edit list hides the two leading
// pictures of that picture and whose sample table also holds the 24 samples before it: copied, the
// cut decodes to the frames it decodes to as it is, where with its edit list ignored (the mov
// demuxer's -ignore_editlist 1) it gives those samples too (seen failing with the copy in place of
// -ignore_editlist 1). A Matroska file copied decodes to what it decodes to as it is. A file the copy
// can not read is an error naming the copy, and so is a copy failing once the count has read its
// whole stream (an ffmpeg standing in for it; seen failing with the failure of the copy not
// returned), and the timestamps are refused with the copy.
func TestCountFramesCopiedIntoMatroska(t *testing.T) {
	ctx := t.Context()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	clip, cut, copied := filepath.Join(dir, "clip.mp4"), filepath.Join(dir, "cut.mp4"), filepath.Join(dir, "cut.mkv")
	open, cra := filepath.Join(dir, "open.mkv"), filepath.Join(dir, "cra.mp4")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24000/1001:duration=3", "-c:v", "libx264", "-g", "24", "-bf", "2",
			"-x264-params", "scenecut=0", clip},
		{"-ss", "0.4", "-i", clip, "-map", "0:v", "-c", "copy", "-t", "0.6", cut},
		{"-i", cut, "-map", "0:v", "-c", "copy", copied},
		{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24000/1001:duration=3", "-c:v", "libx265",
			"-x265-params", "keyint=24:min-keyint=24:scenecut=0:bframes=3:log-level=error:open-gop=1", open},
		{"-ss", "1.001", "-i", open, "-map", "0:v", "-c", "copy", cra},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			for _, encoder := range []string{"libx264", "libx265"} {
				if strings.Contains(string(output), "Unknown encoder '"+encoder+"'") {
					t.Skipf("ffmpeg has no %s:\n%s", encoder, output)
				}
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}

	// the H.264 cut: its hidden packets decoded once copied
	packets, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if packets.Discarded == 0 || !packets.FirstIsKeyframe {
		t.Fatalf("the cut was meant to start on a keyframe and hide packets behind its edit list, got %+v: the case is not made", packets)
	}
	alone, err := CountFrames(ctx, CountFramesConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if alone.Nb != packets.Packets-packets.Discarded {
		t.Errorf("decoded as it is, the cut gives %d frames, want %d: one per packet not flagged discarded (%+v)", alone.Nb, packets.Packets-packets.Discarded, packets)
	}
	var debug []string
	copiedCount, err := CountFrames(ctx, CountFramesConfig{Path: cut, CopiedIntoMatroska: true, Debug: func(msg string) { debug = append(debug, msg) }})
	if err != nil {
		t.Fatal(err)
	}
	if copiedCount.Nb != packets.Packets {
		t.Errorf("stream-copied into Matroska, the cut gives %d frames, want one per packet, %d", copiedCount.Nb, packets.Packets)
	}
	if len(debug) != 1 || !strings.Contains(debug[0], " -c copy -f matroska pipe:1 | ") || !strings.Contains(debug[0], " -i pipe:0 ") {
		t.Errorf("expected one debug line giving the copy piped into the count, got %q", debug)
	}
	matroska, err := CountFrames(ctx, CountFramesConfig{Path: copied})
	if err != nil {
		t.Fatal(err)
	}
	if matroska.Nb != copiedCount.Nb {
		t.Errorf("its stream copy into a Matroska file gives %d frames, copied into the count %d", matroska.Nb, copiedCount.Nb)
	}

	// the HEVC cut on a CRA picture: the samples before that picture never given
	packets, err = CountVideoPackets(ctx, CountVideoPacketsConfig{Path: cra})
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-ignore_editlist", "1", "-select_streams", "V:0",
		"-count_packets", "-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", cra).Output()
	if err != nil {
		t.Fatalf("%s: %s", FFProbeBinary, err)
	}
	raw, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}
	if packets.Discarded == 0 || !packets.FirstIsKeyframe || raw <= packets.Packets {
		t.Fatalf("the CRA cut was meant to start on a keyframe, hide packets behind its edit list and hold samples before them, got %+v and %d packets with the edit list ignored: the case is not made", packets, raw)
	}
	alone, err = CountFrames(ctx, CountFramesConfig{Path: cra})
	if err != nil {
		t.Fatal(err)
	}
	if copiedCount, err = CountFrames(ctx, CountFramesConfig{Path: cra, CopiedIntoMatroska: true}); err != nil {
		t.Fatal(err)
	}
	if copiedCount.Nb != alone.Nb || alone.Nb != packets.Packets-packets.Discarded {
		t.Errorf("the CRA cut gives %d frames as it is and %d stream-copied into Matroska, want both %d, the packets it lists less those hidden (%+v)",
			alone.Nb, copiedCount.Nb, packets.Packets-packets.Discarded, packets)
	}

	// a Matroska file, which has no edit list
	if alone, err = CountFrames(ctx, CountFramesConfig{Path: open}); err != nil {
		t.Fatal(err)
	}
	if copiedCount, err = CountFrames(ctx, CountFramesConfig{Path: open, CopiedIntoMatroska: true}); err != nil {
		t.Fatal(err)
	}
	if copiedCount.Nb != alone.Nb {
		t.Errorf("a Matroska file gives %d frames as it is and %d stream-copied into Matroska", alone.Nb, copiedCount.Nb)
	}

	// failures
	if _, err = CountFrames(ctx, CountFramesConfig{Path: filepath.Join(dir, "missing.mp4"), CopiedIntoMatroska: true}); err == nil ||
		!strings.Contains(err.Error(), "stream copy") {
		t.Errorf("expected a file the copy can not read refused naming the copy, got %v", err)
	}
	if _, err = CountFrames(ctx, CountFramesConfig{Path: cut, CopiedIntoMatroska: true, Timestamps: true}); err == nil {
		t.Error("expected the timestamps refused with the stream copy")
	}
	if _, err = CountFrames(ctx, CountFramesConfig{Path: cut, CopiedIntoMatroska: true, Frames: 1}); err == nil ||
		!strings.Contains(err.Error(), "stopped after some frames") {
		t.Errorf("expected a count stopped after some frames refused with the stream copy, got %v", err)
	}
	// a copy failing once it wrote its stream, the count succeeding on what it read
	real, err := exec.LookPath(FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	useFakeFFmpeg(t, fakeFFmpegCopyFails, real)
	t.Setenv(fakeFFmpegStderrEnv, "the copy failed\n")
	if _, err = CountFrames(ctx, CountFramesConfig{Path: cut}); err != nil {
		t.Fatalf("the fake should run ffmpeg as it is outside the copy, got %s", err)
	}
	if _, err = CountFrames(ctx, CountFramesConfig{Path: cut, CopiedIntoMatroska: true}); err == nil ||
		!strings.Contains(err.Error(), "the copy failed") || !strings.Contains(err.Error(), "stream copy") {
		t.Errorf("expected the failure of the copy returned with what it wrote, got %v", err)
	}
}
