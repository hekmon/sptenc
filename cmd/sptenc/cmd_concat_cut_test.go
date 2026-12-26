package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// TestConcatFilesFrames holds the frames concatFilesFrames gives each file on literal counts: the
// packets of a file less those presented before its start, plus those of the next file; the packets
// alone where no file holds such a packet, as the command counted them before.
func TestConcatFilesFrames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		packets []ffmpeg.VideoPacketCount
		want    []int
	}{
		{"none", nil, []int{}},
		{"one file", []ffmpeg.VideoPacketCount{{Packets: 12}}, []int{12}},
		{"no packet before a start", []ffmpeg.VideoPacketCount{{Packets: 12}, {Packets: 7}, {Packets: 1}}, []int{12, 7, 1}},
		// the cut of TestConcatCutFiles first, then the whole clip
		{"cut first", []ffmpeg.VideoPacketCount{{Packets: 132, BeforeStart: 2}, {Packets: 144}}, []int{130, 144}},
		// the segments of an open-GOP HEVC stream cut on its keyframes by the segment muxer
		{"leading pictures", []ffmpeg.VideoPacketCount{
			{Packets: 21}, {Packets: 25, BeforeStart: 3}, {Packets: 23, BeforeStart: 2},
			{Packets: 25, BeforeStart: 3}, {Packets: 25, BeforeStart: 2}, {Packets: 25, BeforeStart: 1},
		}, []int{24, 24, 24, 24, 24, 24}},
		{"last file", []ffmpeg.VideoPacketCount{{Packets: 10}, {Packets: 10, BeforeStart: 4}}, []int{14, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := concatFilesFrames(tc.packets); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// concatCutEncode runs ffmpeg with the arguments given, skipping the test when the encoder it names
// is missing.
func concatCutEncode(t *testing.T, ctx context.Context, encoder string, args ...string) {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput()
	if bytes.Contains(output, []byte("Unknown encoder '"+encoder+"'")) {
		t.Skipf("ffmpeg has no %s:\n%s", encoder, output)
	}
	if err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
}

// concatFrameGaps returns the gaps between the consecutive presentation timestamps of the video
// packets of a file that are not one frame of the given duration, to the tick of the file.
func concatFrameGaps(t *testing.T, ctx context.Context, path string, frame *big.Rat) (gaps []string) {
	t.Helper()
	pts, tick := concatVideoTimestamps(t, ctx, path)
	for i := 1; i < len(pts); i++ {
		gap := new(big.Rat).Sub(pts[i], pts[i-1])
		// one frame, the snap rounding each timestamp once to the tick: within a tick of it
		if new(big.Rat).Abs(new(big.Rat).Sub(gap, frame)).Cmp(tick) > 0 {
			gaps = append(gaps, pts[i-1].FloatString(3)+" s to "+pts[i].FloatString(3)+" s")
		}
	}
	return
}

// TestConcatCutFiles runs concat for real on files whose video holds packets presented before their
// start or starts on packets that decode to no frame:
//   - a stream copy of 6 s of H.264 at 24000/1001 (two B-frames, a keyframe every 24 frames) cut at
//     0.4 s with the packets before its first keyframe kept, then the whole clip: every frame of
//     the output one frame after the one before it, 264 packets, where the clip came 125 ms after
//     the cut's last frame with each file given its packets (seen failing so);
//   - the whole clip then that cut: refused naming the cut, nothing written;
//   - 6 s of open-GOP libx265 cut on its keyframes by ffmpeg's segment muxer, its segments but the
//     first starting on a CRA picture whose leading pictures are presented before it: the output on
//     the source's timestamps, packet for packet, where with each file given its packets one
//     timestamp was carried by three frames and frames lasted 83 ms (seen failing so).
func TestConcatCutFiles(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	frame := big.NewRat(1001, 24000)
	t.Run("cut", func(t *testing.T) {
		clip, cut := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "cut.mkv")
		concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
			"-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-sc_threshold", "0", "-bf", "2", clip)
		concatCutEncode(t, ctx, "libx264", "-i", clip, "-ss", "0.4", "-map", "0:V:0", "-c", "copy", "-copyinkf", cut)
		packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
		if err != nil {
			t.Fatal(err)
		}
		if packets.FirstIsKeyframe || packets.BeforeStart == 0 {
			t.Fatalf("the cut was meant to start on a packet that is not a keyframe and to hold packets presented before its start, got %+v", packets)
		}
		t.Run("first", func(t *testing.T) {
			outputPath, log, err := concatRun(t, concatDir(t, cut, clip))
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			if gaps := concatFrameGaps(t, ctx, outputPath, frame); len(gaps) != 0 {
				t.Errorf("frames not one after the other: %v", gaps)
			}
			// the packets of the cut before its first keyframe are left out by the stream copy
			if got, want := len(concatVideoPTS(t, ctx, outputPath)), 120+144; got != want {
				t.Errorf("%d video packets in the output, want %d", got, want)
			}
			// the total printed is the time those frames span, 11.011 s, not the durations of the
			// list, 11.428 s (seen failing so)
			if total := "with a total duration of 11.011s"; !strings.Contains(log, total) {
				t.Errorf("expected %q in:\n%s", total, log)
			}
		})
		t.Run("after another file", func(t *testing.T) {
			concatRefused(t, concatDir(t, clip, cut), "seg_02.mkv does not start its video on a keyframe")
		})
	})
	t.Run("leading pictures", func(t *testing.T) {
		source := filepath.Join(dir, "open.mkv")
		concatCutEncode(t, ctx, "libx265", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
			"-c:v", "libx265", "-x265-params", "keyint=24:min-keyint=24:scenecut=0:open-gop=1:log-level=error", source)
		segments := t.TempDir()
		concatCutEncode(t, ctx, "libx265", "-i", source, "-map", "0:V:0", "-c", "copy", "-f", "segment", "-segment_time", "1",
			filepath.Join(segments, "seg_%02d.mkv"))
		files, err := filepath.Glob(filepath.Join(segments, "seg_*.mkv"))
		if err != nil || len(files) < 3 {
			t.Fatalf("expected at least 3 segments, got %v (%v)", files, err)
		}
		var leading int
		for _, file := range files {
			packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: file})
			if err != nil {
				t.Fatal(err)
			}
			leading += packets.BeforeStart
		}
		if leading == 0 {
			t.Fatal("no segment holds a packet presented before its start: the case is not made")
		}
		outputPath, log, err := concatRun(t, segments)
		if err != nil {
			t.Fatalf("%s\n%s", err, log)
		}
		got, want := concatVideoPTS(t, ctx, outputPath), concatVideoPTS(t, ctx, source)
		if !slices.Equal(got, want) {
			t.Errorf("the output's video timestamps are not the source's:\n got %v\nwant %v", got, want)
		}
	})
}

// TestConcatOutputFrames holds the frames concatOutputFrames gives each file on literal counts: its
// packets, the first file's less those before its first keyframe, whatever is presented before a
// start.
func TestConcatOutputFrames(t *testing.T) {
	packets := []ffmpeg.VideoPacketCount{{Packets: 132, BeforeStart: 2, BeforeKeyframe: 12}, {Packets: 144, BeforeStart: 11}, {Packets: 3, BeforeStart: 1}}
	for i, want := range []int{120, 144, 3} {
		if got := concatOutputFrames(packets, i); got != want {
			t.Errorf("file %d: got %d frames, want %d", i, got, want)
		}
	}
}

// TestConcatVideoGaps holds the gaps concatVideoGaps reads on literal probes: the video's start less
// its file's, a cover listed first aside; none at all when one file does not tell where its video
// starts.
func TestConcatVideoGaps(t *testing.T) {
	file := func(fileStart, videoStart string) ffmpeg.FFProbeStats {
		return ffmpeg.FFProbeStats{
			Streams: []*ffmpeg.FFProbeBinaryStream{
				{CodecType: "video", CodecName: "png", StartTime: "0.000000", Disposition: ffmpeg.FFProbeBinaryStreamDisposition{AttachedPic: 1}},
				{CodecType: "audio", CodecName: "aac", StartTime: fileStart},
				{CodecType: "video", CodecName: "h264", StartTime: videoStart},
			},
			Format: &ffmpeg.FFProbeFormat{StartTime: fileStart},
		}
	}
	read := make([]ffmpeg.VideoPacketCount, 3)
	if got, want := concatVideoGaps([]ffmpeg.FFProbeStats{file("0.000000", "0.000000"), file("1.000000", "1.165000"), file("2.002000", "2.100000")}, read),
		[]time.Duration{0, 165 * time.Millisecond, 98 * time.Millisecond}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := concatVideoGaps([]ffmpeg.FFProbeStats{file("0.000000", "0.000000"), file("N/A", "1.165000")}, read[:2]); got != nil {
		t.Errorf("a file not telling its start: got %v, want none", got)
	}
	// a video ffprobe gave the start of its file: its first packet's, 108442 at 1/100000, 48.98 ms
	// after the file's start, and 1/16000 rounded to the microsecond once
	fromPackets := []ffmpeg.VideoPacketCount{{}, {StartFromPackets: true, Start: 108442, TimeBase: "1/100000"},
		{StartFromPackets: true, Start: 32001, TimeBase: "1/16000"}}
	if got, want := concatVideoGaps([]ffmpeg.FFProbeStats{file("0.000000", "0.000000"), file("1.035440", "1.035440"), file("2.000000", "2.000000")}, fromPackets),
		[]time.Duration{0, 48980 * time.Microsecond, 63 * time.Microsecond}; !slices.Equal(got, want) {
		t.Errorf("a video given its file's start: got %v, want %v", got, want)
	}
}

// TestConcatFilesOfDifferentGaps runs concat for real on the segments ffmpeg's segment muxer cuts
// from 6 s of open-GOP H.264 at 24000/1001 with its AAC audio (-map 0:v -map 0:a -c copy -f segment
// -segment_time 1): their videos start from 0 to about 175 ms after their files, which the concat
// demuxer places from their audio, and every file but the first holds leading pictures presented
// before its start. Every frame of the output must come one frame after the one before it, 144 of
// them: with each file given its packets, the join after the first file was a gap of 90 ms, and with
// the leading pictures counted in the file before but not the gaps, the join after the second one
// a gap of 114 ms too (seen failing so).
func TestConcatFilesOfDifferentGaps(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := filepath.Join(dir, "open.mkv")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=f=440",
		"-t", "6", "-c:v", "libx264", "-g", "24", "-bf", "2", "-x264-params", "scenecut=0:open-gop=1", "-c:a", "aac", source)
	segments := t.TempDir()
	concatCutEncode(t, ctx, "libx264", "-i", source, "-map", "0:v", "-map", "0:a", "-c", "copy", "-f", "segment", "-segment_time", "1",
		filepath.Join(segments, "seg_%02d.mkv"))
	files, err := filepath.Glob(filepath.Join(segments, "seg_*.mkv"))
	if err != nil || len(files) < 3 {
		t.Fatalf("expected at least 3 segments, got %v (%v)", files, err)
	}
	gaps := map[time.Duration]bool{}
	var leading int
	for _, file := range files {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: file})
		if err != nil {
			t.Fatal(err)
		}
		gap, known := stats.VideoStartInFile()
		if !known {
			t.Fatalf("%s does not tell where its video starts", file)
		}
		gaps[gap] = true
		packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: file})
		if err != nil {
			t.Fatal(err)
		}
		leading += packets.BeforeStart
	}
	if len(gaps) < 2 || leading == 0 {
		t.Fatalf("the segments were meant to start their videos at different gaps after their files (got %v) and to hold leading pictures (got %d): the case is not made", gaps, leading)
	}
	outputPath, log, err := concatRun(t, segments)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	if gaps := concatFrameGaps(t, ctx, outputPath, big.NewRat(1001, 24000)); len(gaps) != 0 {
		t.Errorf("frames not one after the other: %v", gaps)
	}
	if got := len(concatVideoPTS(t, ctx, outputPath)); got != 144 {
		t.Errorf("%d video packets in the output, want 144", got)
	}
}

// TestConcatRefusesPacketsWithoutTimestamp runs concat for real on the segments ffmpeg's segment
// muxer cuts from 6 s of open-GOP H.264 with -reset_timestamps 1: the leading pictures of a segment
// fall before 0, where Matroska gives them no presentation timestamp. Refused before anything is
// written, naming the first such file; the merge failed inside ffmpeg ("Can't write packet with
// unknown timestamp") after writing the files before it (seen failing so).
func TestConcatRefusesPacketsWithoutTimestamp(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := filepath.Join(dir, "open.mkv")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
		"-c:v", "libx264", "-g", "24", "-bf", "2", "-x264-params", "scenecut=0:open-gop=1", source)
	segments := t.TempDir()
	concatCutEncode(t, ctx, "libx264", "-i", source, "-map", "0:v", "-c", "copy", "-f", "segment", "-segment_time", "1",
		"-reset_timestamps", "1", filepath.Join(segments, "seg_%02d.mkv"))
	files, err := filepath.Glob(filepath.Join(segments, "seg_*.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	first := ""
	for _, file := range files {
		packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: file})
		if err != nil {
			t.Fatal(err)
		}
		if packets.NoTimestamp > 0 {
			first = fmt.Sprintf("%d of the %d video packets of %s ha", packets.NoTimestamp, packets.Packets, filepath.Base(file))
			break
		}
	}
	if first == "" {
		t.Fatal("no segment holds a packet without a presentation timestamp: the case is not made")
	}
	concatRefused(t, segments, first)
}

// TestConcatRefusesAnotherTimeBase runs concat for real on two MP4 copies of one H.264 clip, the
// first counting its video's timestamps at 1/100000 (-video_track_timescale) and the second at
// ffmpeg's default of 1/16000: refused naming both, where the merge wrote the second file's 144
// packets on one timestamp, the demuxer reading them in the first file's time base (seen failing
// so).
func TestConcatRefusesAnotherTimeBase(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "2",
		"-c:v", "libx264", "-g", "24", "-bf", "2", clip)
	fine, coarse := filepath.Join(dir, "fine.mp4"), filepath.Join(dir, "coarse.mp4")
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", "-video_track_timescale", "100000", fine)
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", coarse)
	concatRefused(t, concatDir(t, fine, coarse),
		"seg_02.mp4 counts the timestamps of its video in a time base of 1/16000 where seg_01.mp4 counts them in a time base of 1/100000")
	// the same time base twice merges
	outputPath, log, err := concatRun(t, concatDir(t, fine, fine))
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	if gaps := concatFrameGaps(t, ctx, outputPath, big.NewRat(1001, 24000)); len(gaps) != 0 {
		t.Errorf("frames not one after the other: %v", gaps)
	}
}

// concatShortSegments cuts 6 s of 320x180 H.264 at 24000/1001 with the B-frames given with ffmpeg's
// segment muxer into segments of 24, then short, then 48 and the rest of the frames, each starting
// on a keyframe, and returns their directory: with their AAC audio, or with videoAlone their video
// alone and without -reset_timestamps.
func concatShortSegments(t *testing.T, ctx context.Context, short, bFrames int, videoAlone bool) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source.mkv")
	keyframes := fmt.Sprintf("expr:eq(n,24)+eq(n,%d)+eq(n,%d)", 24+short, 72+short)
	video := []string{"-c:v", "libx264", "-bf", fmt.Sprint(bFrames), "-g", "48", "-x264-params", "scenecut=0", "-force_key_frames", keyframes}
	encode := slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=f=440",
		"-t", "6", "-map", "0:v", "-map", "1:a"}, video, []string{"-c:a", "aac", source})
	streams := []string{"-map", "0:v", "-map", "0:a"}
	if videoAlone {
		encode = slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6"}, video, []string{source})
		streams = []string{"-map", "0:v"}
	}
	concatCutEncode(t, ctx, "libx264", encode...)
	segments := t.TempDir()
	concatCutEncode(t, ctx, "libx264", slices.Concat([]string{"-i", source}, streams, []string{"-c", "copy", "-f", "segment",
		"-segment_frames", fmt.Sprintf("24,%d,%d", 24+short, 72+short), filepath.Join(segments, "seg_%02d.mkv")})...)
	return segments
}

// TestConcatShortVideo runs concat for real on the segments of concatShortSegments with their AAC
// audio, of 24, then 1 to 6, then 48 and the rest of the frames: ffprobe gives the video of the
// short one the start of its file, where its first packet is presented 48.98 ms after it with two
// B-frames (and no decode timestamp listed), 43.9 ms before it without B-frames (decode timestamps
// listed). Every frame of the output must come one frame after the one before it, 144 of them: with
// the start ffprobe gives, the directory of the 1-frame segment with two B-frames was refused for a
// video starting after the file before it ended, that of the 2-frame one merged with a join 49 ms off,
// and without B-frames, with the start taken from the packets only where no decode timestamp is
// listed, those of 2 and 6 frames with a step of 84 ms and two frames on one timestamp (seen failing
// so); the 1-frame one without B-frames is given a negative duration, which was refused (seen failing
// so).
func TestConcatShortVideo(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ bFrames, short int }{{2, 1}, {2, 2}, {2, 3}, {0, 1}, {0, 2}, {0, 6}} {
		t.Run(fmt.Sprintf("%d B-frames, %d frames", tc.bFrames, tc.short), func(t *testing.T) {
			segments := concatShortSegments(t, ctx, tc.short, tc.bFrames, false)
			second := filepath.Join(segments, "seg_01.mkv")
			packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if gap, known := stats.VideoStartInFile(); packets.Packets != tc.short || !known || gap != 0 {
				t.Fatalf("the second segment was meant to hold %d packets, its video given the start of its file by ffprobe, got %d packets and a gap of %s (known: %t): the case is not made",
					tc.short, packets.Packets, gap, known)
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			if gaps := concatFrameGaps(t, ctx, outputPath, big.NewRat(1001, 24000)); len(gaps) != 0 {
				t.Errorf("frames not one after the other: %v", gaps)
			}
			if got := len(concatVideoPTS(t, ctx, outputPath)); got != 144 {
				t.Errorf("%d video packets in the output, want 144", got)
			}
		})
	}
}

// TestConcatVideoAloneWithoutStart runs concat for real on the segments of concatShortSegments holding
// their video alone, cut without -reset_timestamps, whose short one gets no start from ffprobe, nor
// does its file, which the concat demuxer places from 0:
//   - without B-frames, the first segment starting at 0, segments of 1, 2 and 6 frames: every frame of
//     the output one frame after the one before it, 144 of them, where the gaps of every file were
//     left unknown, the short segment came 1.043 s late and the 24 first frames of the third on the
//     timestamp of its last frame (seen failing so);
//   - with two B-frames, the first segment starting 83 ms after 0: refused naming the short segment,
//     whose file would have to be placed before the first one's, where it merged with frames 42 ms
//     off and two frames on one timestamp (seen failing so).
func TestConcatVideoAloneWithoutStart(t *testing.T) {
	ctx := t.Context()
	for _, short := range []int{1, 2, 6} {
		t.Run(fmt.Sprintf("no B-frames, %d frames", short), func(t *testing.T) {
			segments := concatShortSegments(t, ctx, short, 0, true)
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(segments, "seg_01.mkv")})
			if err != nil {
				t.Fatal(err)
			}
			if _, known := stats.VideoStartInFile(); known || len(stats.Streams) != 1 {
				t.Fatalf("the second segment was meant to hold its video alone and no start: %d streams, a start known: %t: the case is not made", len(stats.Streams), known)
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			if gaps := concatFrameGaps(t, ctx, outputPath, big.NewRat(1001, 24000)); len(gaps) != 0 {
				t.Errorf("frames not one after the other: %v", gaps)
			}
			if got := len(concatVideoPTS(t, ctx, outputPath)); got != 144 {
				t.Errorf("%d video packets in the output, want 144", got)
			}
		})
	}
	t.Run("two B-frames, 1 frame", func(t *testing.T) {
		segments := concatShortSegments(t, ctx, 1, 2, true)
		concatRefused(t, segments, "the concat demuxer can not place seg_01.mkv: its video starts 1.084000 s after the start of its file (its file declares no start, which the concat demuxer takes for 0), and must start 1.001000 s after the start of the first file to follow the frames before it, so its file would start 0.083000 s before the first file's")
	})
}

// TestConcatNegativeDuration runs concat for real on the segments of concatShortSegments with two
// B-frames and their AAC audio, of 24, 1, 48 and the rest of the frames, the 1-frame one remuxed with
// its audio 0.1 s later: its video starts 51.02 ms before the start of its file, the next one's
// 44.25 ms after its own, so the 1-frame file is given a negative duration, the sum of the durations
// staying above 0, which the concat demuxer takes. Every frame of the output must come one frame
// after the one before it, 144 of them, where every negative duration was refused (seen failing so).
func TestConcatNegativeDuration(t *testing.T) {
	ctx := t.Context()
	segments := concatShortSegments(t, ctx, 1, 2, false)
	second := filepath.Join(segments, "seg_01.mkv")
	late := filepath.Join(t.TempDir(), "late.mkv")
	concatCutEncode(t, ctx, "libx264", "-i", second, "-itsoffset", "0.1", "-i", second, "-map", "0:v", "-map", "1:a", "-c", "copy", late)
	if err := os.Rename(late, second); err != nil {
		t.Fatal(err)
	}
	outputPath, log, err := concatRun(t, segments)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	if !regexp.MustCompile(`seg_01\.mkv'? 1 video packet .* its file's start, -[0-9.]+m?s \(`).MatchString(log) {
		t.Errorf("the 1-frame file was meant to be given a negative duration: the case is not made\n%s", log)
	}
	if gaps := concatFrameGaps(t, ctx, outputPath, big.NewRat(1001, 24000)); len(gaps) != 0 {
		t.Errorf("frames not one after the other: %v", gaps)
	}
	if got := len(concatVideoPTS(t, ctx, outputPath)); got != 144 {
		t.Errorf("%d video packets in the output, want 144", got)
	}
}

// TestConcatPlacementRefusal holds concatPlacementRefusal on literal durations: sums at or above 0
// taken, negative durations included; a sum below 0 refused naming the next file, with the lengths it
// prints never negative, and saying when that file declares no start; a whole list below 0 refused
// naming the last file (seen failing with every negative duration refused).
func TestConcatPlacementRefusal(t *testing.T) {
	paths := []string{"/d/a.mkv", "/d/b.mkv", "/d/c.mkv"}
	stats := []ffmpeg.FFProbeStats{{Format: &ffmpeg.FFProbeFormat{StartTime: "0.083000"}}, {Format: &ffmpeg.FFProbeFormat{}},
		{Format: &ffmpeg.FFProbeFormat{StartTime: "1.126000"}}}
	ms := time.Millisecond
	for _, tc := range []struct {
		name            string
		durations, gaps []time.Duration
		refusal         string
	}{
		{"positive", []time.Duration{1001 * ms, 42 * ms, 2 * time.Second}, []time.Duration{0, 0, 0}, ""},
		{"back to 0", []time.Duration{1001 * ms, -1001 * ms, 2 * time.Second}, []time.Duration{0, 0, 0}, ""},
		{"negative, the sum above 0", []time.Duration{1052 * ms, -54 * ms, 2 * time.Second}, []time.Duration{0, -51 * ms, 44 * ms}, ""},
		{"first below 0", []time.Duration{-83 * ms, 1126 * ms, 2 * time.Second}, []time.Duration{0, 1084 * ms, 0},
			"the concat demuxer can not place b.mkv: its video starts 1.084000 s after the start of its file (its file declares no start, which the concat demuxer takes for 0), and must start 1.001000 s after the start of the first file to follow the frames before it, so its file would start 0.083000 s before the first file's, and the demuxer places no file there"},
		{"later below 0", []time.Duration{1001 * ms, -1002 * ms, 2 * time.Second}, []time.Duration{0, 0, 500 * ms},
			"the concat demuxer can not place c.mkv: its video starts 0.500000 s after the start of its file, and must start 0.499000 s after the start of the first file to follow the frames before it, so its file would start 0.001000 s before the first file's"},
		{"before its file", []time.Duration{-10 * ms, 1 * ms, 1 * ms}, []time.Duration{-50 * ms, -60 * ms, 0},
			"its video starts 0.060000 s before the start of its file (its file declares no start, which the concat demuxer takes for 0), and must start 0.070000 s before the start of the first file"},
		{"no gaps", []time.Duration{-10 * ms, 1 * ms, 1 * ms}, nil, "the concat demuxer can not place b.mkv, so its file would start 0.010000 s before the first file's"},
		{"whole list", []time.Duration{1 * ms, 1 * ms, -3 * ms}, []time.Duration{0, 0, 0},
			"the durations of the files add up to 0.001000 s before the start of the first file, which the concat demuxer refuses: the video of c.mkv ends before that start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := concatPlacementRefusal(paths, stats, tc.durations, tc.gaps)
			if tc.refusal == "" {
				if err != nil {
					t.Errorf("want no refusal, got %s", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("want a refusal holding %q, got %v", tc.refusal, err)
			}
			if err != nil && regexp.MustCompile(`-[0-9]`).MatchString(err.Error()) {
				t.Errorf("a negative length printed: %s", err)
			}
		})
	}
}

// TestFailedMergeLeftWhereItIsInspected runs the two merges of the commands for real on the
// segments of TestConcatRefusesPacketsWithoutTimestamp, which ffmpeg fails on after writing part of
// its output (exit status 234): the merge of encode, written in its working directory, which is
// left for inspection when the run fails, keeps what ffmpeg wrote; the concat command's, written at
// the user's path, leaves nothing there (seen failing with liveConcat removing it).
func TestFailedMergeLeftWhereItIsInspected(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := filepath.Join(dir, "open.mkv")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
		"-c:v", "libx264", "-g", "24", "-bf", "2", "-x264-params", "scenecut=0:open-gop=1", source)
	segments := t.TempDir()
	concatCutEncode(t, ctx, "libx264", "-i", source, "-map", "0:v", "-c", "copy", "-f", "segment", "-segment_time", "1",
		"-reset_timestamps", "1", filepath.Join(segments, "seg_%02d.mkv"))
	files, err := filepath.Glob(filepath.Join(segments, "seg_*.mkv"))
	if err != nil || len(files) < 2 {
		t.Fatalf("expected segments, got %v (%v)", files, err)
	}
	durations := make([]time.Duration, len(files))
	for i := range durations {
		durations[i] = time.Second
	}
	work := t.TempDir()
	merged := filepath.Join(work, "source_segments_merged.mkv")
	if err = liveConcat(ctx, work, merged, files, durations, "", true, 0, 144, false); err == nil {
		t.Fatal("expected the merge to fail on a packet without a timestamp: the case is not made")
	}
	if info, statErr := os.Stat(merged); statErr != nil || info.Size() == 0 {
		t.Errorf("encode's merge: want what ffmpeg wrote kept in the working directory, got %v", statErr)
	}
	output := filepath.Join(t.TempDir(), "output.mkv")
	if err = liveConcatDuration(ctx, work, output, files, durations, "", 0, 6*time.Second, false); err == nil {
		t.Fatal("expected the merge to fail on a packet without a timestamp: the case is not made")
	}
	if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the concat command's merge: want nothing left at the output's path, got %v", statErr)
	}
}

// TestConcatHelpNamesItsRefusals: the help of concat names the refusals made on the timestamps of
// the files' video packets, as it names the others: a file after the first not starting on a
// keyframe, packets without a presentation timestamp, another time base, a file the demuxer would
// have to place before the start of the first one, a picture missing, an MP4 file presenting two
// pictures less than half a frame apart, one whose edit list hides packets after its last picture,
// one whose edit list holds several edits, an MP4 file whose edit list starts inside its first
// picture; other codec headers; and more reordered pictures than the first file.
func TestConcatHelpNamesItsRefusals(t *testing.T) {
	help := strings.Join(strings.Fields(concatCommand.Description), " ")
	for _, refusal := range []string{
		"a file after the first whose video does not start on a keyframe",
		"a file holding video packets without a presentation timestamp",
		"the time base its video counts its timestamps in",
		"the concat demuxer would have to place that file before the start of the first one",
		"a file leaving a frame and a half or more between two of its pictures",
		"an MP4 file presenting two of its pictures less than half a frame apart",
		"an MP4 file whose edit list hides video packets after its last picture",
		"an MP4 file whose edit list holds several edits",
		"an MP4 file whose edit list starts inside its first picture",
		"a file holding other codec headers than the first one",
		"a Matroska file declaring two reordered pictures more than the first one",
	} {
		if !strings.Contains(help, refusal) {
			t.Errorf("the help of concat does not say %q", refusal)
		}
	}
}

// TestConcatMP4SeekCut runs concat for real on 6 s of 320x180 H.264 at 24000/1001 (two B-frames,
// b-pyramid off, a keyframe every 24 frames) remuxed whole to MP4 and on its cut by an input seek at
// 1.1 s (ffmpeg -ss 1.1 -i clip -c copy), in both orders. The mov demuxer starts the cut's video at 0,
// the start of its edit list and of its file, where its first presented packet in decode order is a
// P picture presented 26 ms after a B picture presented at 0. Frame k of the output must come
// k·1001/24000 s after its first, as the clip's frames come one frame apart, rounded once to the
// output's tick, 264 of them (the 2 packets the edit list hides decoded too), the timestamps snapped: with the
// cut's start taken from that packet, the gaps of the two files differed, the snap was refused and the
// join came with steps of 26 and 57 ms, frames 15.6 ms off (seen failing so).
func TestConcatMP4SeekCut(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	clip, whole, cut := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "whole.mp4"), filepath.Join(dir, "cut.mp4")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
		"-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-sc_threshold", "0", "-bf", "2", "-x264-params", "b-pyramid=0", clip)
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", whole)
	concatCutEncode(t, ctx, "libx264", "-ss", "1.1", "-i", clip, "-c", "copy", cut)
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if gap, known := stats.VideoStartInFile(); !known || gap != 0 {
		t.Fatalf("the mov demuxer was meant to start the cut's video at the start of its file, got a gap of %s (known: %t): the case is not made", gap, known)
	}
	clipPTS, _ := concatVideoTimestamps(t, ctx, clip)
	frame := big.NewRat(1001, 24000)
	for i := 1; i < len(clipPTS); i++ {
		// the clip's own frames, each one frame after the one before, to its millisecond
		if step := new(big.Rat).Sub(clipPTS[i], clipPTS[i-1]); new(big.Rat).Abs(new(big.Rat).Sub(step, frame)).Cmp(big.NewRat(1, 1000)) > 0 {
			t.Fatalf("the clip's frames were meant to be one frame apart: %s s then %s s", clipPTS[i-1].FloatString(3), clipPTS[i].FloatString(3))
		}
	}
	for _, tc := range []struct {
		name  string
		files []string
	}{{"whole then cut", []string{whole, cut}}, {"cut then whole", []string{cut, whole}}} {
		t.Run(tc.name, func(t *testing.T) {
			outputPath, log, err := concatRun(t, concatDir(t, tc.files...))
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			if strings.Contains(log, "not snapped") {
				t.Errorf("the timestamps were meant to be snapped:\n%s", log)
			}
			got, tick := concatVideoTimestamps(t, ctx, outputPath)
			if len(got) != 264 {
				t.Fatalf("%d video packets in the output, want 264", len(got))
			}
			for k := range got {
				fromFirst := new(big.Rat).Sub(got[k], got[0])
				want := roundToTick(new(big.Rat).Mul(big.NewRat(int64(k), 1), frame), tick)
				if fromFirst.Cmp(want) != 0 {
					t.Errorf("frame %d at %s s after the first, want %s s", k, fromFirst.FloatString(6), want.FloatString(6))
					break
				}
			}
		})
	}
}

// TestConcatEditListRefusal holds concatEditListRefusal on literal values, files merged at
// 24000/1001, a frame of 41.708 ms: snapped, a file whose second picture comes no more than half a
// frame and a millisecond after its first refused naming it and both times, one coming later taken,
// and a file presenting one picture refused where its edit list took half a frame less a millisecond
// off it or more, taken where it took less; not snapped, a file whose edit list took more than 0.21 ms
// off its first picture refused with why the timestamps are not snapped, one it took that much or
// less off taken, a file whose first picture is shown 41 ms, its timestamps rounded to the
// millisecond, its edit list taking nothing off it, taken (seen failing with the time the first
// picture is shown compared with a frame, as it was); a file whose first picture's time is not known
// (another demuxer than the mov one) never refused.
func TestConcatEditListRefusal(t *testing.T) {
	paths := []string{"/d/seg_01.mp4", "/d/seg_02.mp4"}
	rates := []string{"24000/1001", "24000/1001"}
	file := func(shown, shortened time.Duration) ffmpeg.VideoPacketCount {
		return ffmpeg.VideoPacketCount{Packets: 10, FirstIsKeyframe: true, FirstShownKnown: true, FirstShown: shown,
			FirstShortenedKnown: true, FirstShortened: shortened}
	}
	shown := func(d time.Duration) ffmpeg.VideoPacketCount { return file(d, 41708*time.Microsecond-d) }
	onePicture := func(shortened time.Duration) ffmpeg.VideoPacketCount {
		return ffmpeg.VideoPacketCount{Packets: 10, FirstIsKeyframe: true, FirstShortenedKnown: true, FirstShortened: shortened}
	}
	whole := file(41708*time.Microsecond, 0)
	for _, tc := range []struct {
		name          string
		second        ffmpeg.VideoPacketCount
		whyNotSnapped string
		err           string
	}{
		{"snapped, 17 ms", shown(17 * time.Millisecond), "",
			"seg_02.mp4 shows its first picture for 17.000 ms only, its second coming that long after it where a frame lasts 41.708 ms"},
		{"snapped, half a frame and a millisecond", shown(21854 * time.Microsecond), "", "seg_02.mp4 shows its first picture for 21.854 ms only"},
		{"snapped, just over", shown(21855 * time.Microsecond), "", ""},
		{"snapped, 26 ms", shown(26 * time.Millisecond), "", ""},
		{"snapped, a whole frame", whole, "", ""},
		{"snapped, one picture, 25 ms taken", onePicture(25 * time.Millisecond), "",
			"seg_02.mp4 shows its one picture 25.000 ms after its place among the pictures its edit list hides, where a frame lasts 41.708 ms"},
		{"snapped, one picture, half a frame less a millisecond taken", onePicture(19854 * time.Microsecond), "", "seg_02.mp4 shows its one picture 19.854 ms after"},
		{"snapped, one picture, just under", onePicture(19853 * time.Microsecond), "", ""},
		{"snapped, one picture, nothing taken", onePicture(0), "", ""},
		{"not known", ffmpeg.VideoPacketCount{Packets: 10, FirstIsKeyframe: true}, "", ""},
		{"not known, not snapped", ffmpeg.VideoPacketCount{Packets: 10, FirstIsKeyframe: true}, "the gaps differ", ""},
		{"not snapped, 15.708 ms taken", shown(26 * time.Millisecond), "the gaps differ",
			"seg_02.mp4 shows its first picture 15.708 ms after its place among its other pictures, where a frame lasts 41.708 ms"},
		{"not snapped, 0.211 ms taken", file(41497*time.Microsecond, 211*time.Microsecond), "the gaps differ",
			"not snapped to a frame grid (the gaps differ): that picture and the files placed after it would come 0.211 ms off"},
		{"not snapped, 0.21 ms taken", file(41498*time.Microsecond, 210*time.Microsecond), "the gaps differ", ""},
		{"not snapped, 0.211 ms early", file(41919*time.Microsecond, -211*time.Microsecond), "the gaps differ", "would come 0.211 ms off"},
		{"not snapped, shown 41 ms, nothing taken", file(41*time.Millisecond, 0), "the gaps differ", ""},
		{"not snapped, one picture, 25 ms taken", onePicture(25 * time.Millisecond), "the gaps differ", "seg_02.mp4 shows its first picture 25.000 ms after"},
		{"not snapped, a whole frame", whole, "the gaps differ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := concatEditListRefusal(paths, []ffmpeg.VideoPacketCount{whole, tc.second}, rates, tc.whyNotSnapped)
			switch {
			case tc.err == "" && err != nil:
				t.Errorf("want no refusal, got %s", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("want a refusal holding %q, got %v", tc.err, err)
			}
		})
	}
}

// TestConcatGapRefusal holds concatGapRefusal on literal values, a frame of 41.708 ms: a gap of a
// frame and a half refused naming the file and both times, one just under taken, and the gaps of a
// file whose timestamps are rounded to the millisecond, 42 ms, taken; before another file the
// refusal says its pictures would come on that file's frames, as the last or only file that the
// output would hold the gap (seen failing with the last file worded as one before another).
func TestConcatGapRefusal(t *testing.T) {
	frame := 41708 * time.Microsecond
	for _, tc := range []struct {
		name string
		gap  time.Duration
		last bool
		err  string
	}{
		{"a picture missing", 83 * time.Millisecond, false, "seg_02.mkv leaves 83.000 ms between two of its pictures next to each other where a frame lasts 41.708 ms"},
		{"before another file", 83 * time.Millisecond, false, "so its pictures after that gap would come on the frames of the file placed after it"},
		{"the last file", 83 * time.Millisecond, true, "so the output would hold that gap, a frame missing under the constant frame rate it declares"},
		{"a frame and a half", 62562 * time.Microsecond, false, "leaves 62.562 ms"},
		{"just under", 62561 * time.Microsecond, false, ""},
		{"just under, last", 62561 * time.Microsecond, true, ""},
		{"rounded to the millisecond", 42 * time.Millisecond, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := concatGapRefusal("/d/seg_02.mkv", tc.gap, frame, tc.last)
			switch {
			case tc.err == "" && err != nil:
				t.Errorf("want no refusal, got %s", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("want a refusal holding %q, got %v", tc.err, err)
			}
		})
	}
}

// concatSeekCuts encodes 6 s of 320x180 H.264 at 24000/1001 (two B-frames, b-pyramid off, a
// keyframe every 24 frames), with AAC audio when audio is set, and returns it remuxed whole to MP4,
// that MP4 with its video delayed by 0.1 s against its audio when audio is set (empty otherwise), and
// the MP4 files cut from it by an input seek (ffmpeg -ss X -i clip -c copy) at each time given.
func concatSeekCuts(t *testing.T, ctx context.Context, audio bool, at ...string) (whole, late string, cuts []string) {
	t.Helper()
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	encode := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6"}
	if audio {
		encode = append(encode, "-f", "lavfi", "-i", "sine=f=440", "-t", "6", "-map", "0:v", "-map", "1:a", "-c:a", "aac")
	}
	encode = append(encode, "-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-sc_threshold", "0", "-bf", "2", "-x264-params", "b-pyramid=0", clip)
	concatCutEncode(t, ctx, "libx264", encode...)
	whole = filepath.Join(dir, "whole.mp4")
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", whole)
	if audio {
		late = filepath.Join(dir, "late.mp4")
		concatCutEncode(t, ctx, "libx264", "-itsoffset", "0.1", "-i", clip, "-i", clip, "-map", "0:v", "-map", "1:a", "-c", "copy", late)
	}
	for _, x := range at {
		cut := filepath.Join(dir, "cut_"+x+".mp4")
		concatCutEncode(t, ctx, "libx264", "-ss", x, "-i", clip, "-c", "copy", cut)
		cuts = append(cuts, cut)
	}
	return
}

// TestConcatRefusesMP4CutInsideAPicture runs concat for real on the clip of concatSeekCuts remuxed
// whole to MP4 and its cut at 0.4 s, whose edit list starts 24.6 ms into the picture it shows at 0,
// its next picture 17 ms after it: refused naming the cut, first or second, before anything is
// written, where the merge ended with status 0, frames on one timestamp and steps of 83 ms. And, not
// snapped, the cut with AAC audio at 1.1 s, its edit list taking 15.58 ms off its first picture,
// with that clip delayed by 0.1 s against its audio: refused saying why the timestamps are not snapped, where the
// merge ended with status 0, frames 15.8 and 16.2 ms off the frame grid. Seen failing with the
// refusal removed, its first merge completing; each of the four merged so ended with status 0.
func TestConcatRefusesMP4CutInsideAPicture(t *testing.T) {
	ctx := t.Context()
	whole, _, cuts := concatSeekCuts(t, ctx, false, "0.4")
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cuts[0]})
	if err != nil {
		t.Fatal(err)
	}
	if count.FirstShownKnown && count.FirstShown == 42*time.Millisecond && count.FirstShortenedKnown && count.FirstShortened == 0 {
		// The mov demuxer of ffmpeg 9.0.2 hides the picture the edit list starts inside, where the one of
		// its master build of 2026-12 shows the rest of it: the next one is then shown whole, and the
		// merges are right.
		for _, dir := range []string{concatDir(t, whole, cuts[0]), concatDir(t, cuts[0], whole)} {
			output, log, err := concatRun(t, dir)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			pts, _ := concatVideoTimestamps(t, ctx, output)
			if len(pts) != 288 {
				t.Errorf("%d video packets in the merge, want the 288 of both files", len(pts))
			}
			for k := 1; k < len(pts); k++ {
				if step := new(big.Rat).Sub(pts[k], pts[k-1]); step.Cmp(big.NewRat(41, 1000)) < 0 || step.Cmp(big.NewRat(42, 1000)) > 0 {
					t.Errorf("frame %d comes %s s after the one before it, want 41 or 42 ms", k, step.FloatString(6))
				}
			}
		}
		return
	}
	if !count.FirstShownKnown || count.FirstShown != 17*time.Millisecond {
		t.Fatalf("the cut was meant to show its first picture for 17 ms, got %+v: the case is not made", count)
	}
	concatRefused(t, concatDir(t, whole, cuts[0]), "seg_02.mp4 shows its first picture for 17.000 ms only")
	concatRefused(t, concatDir(t, cuts[0], whole), "seg_01.mp4 shows its first picture for 17.000 ms only")
	_, late, cutsA := concatSeekCuts(t, ctx, true, "1.1")
	concatRefused(t, concatDir(t, late, cutsA[0]), "seg_02.mp4 shows its first picture 15.580 ms after its place among its other pictures, where a frame lasts 41.708 ms")
	concatRefused(t, concatDir(t, cutsA[0], late), "seg_01.mp4 shows its first picture 15.580 ms after its place among its other pictures, where a frame lasts 41.708 ms")
}

// TestConcatMP4SegmentsRoundedToTheMillisecond runs concat for real on MP4 segments ffmpeg's segment
// muxer cuts with AAC audio from 6 s of 320x180 H.264 (two B-frames, a keyframe every 25 frames)
// written to Matroska with its video alone, at 1/1000: their timestamps are the millisecond's, so
// their first picture is shown 41 or 42 ms at 24000/1001 and 33 or 34 ms at 30000/1001, their edit
// lists taking nothing off it, and the first segment's video starts 23 ms after its file, so the
// timestamps are not snapped. The merge holds the clip's frames on the clip's timestamps, moved by one
// time: refusing a segment showing its first picture less than a frame by more than 0.21 ms refused
// the second segment at 24000/1001 and the first at 30000/1001 (seen failing so).
func TestConcatMP4SegmentsRoundedToTheMillisecond(t *testing.T) {
	ctx := t.Context()
	for _, rate := range []string{"24000/1001", "30000/1001"} {
		t.Run(rate, func(t *testing.T) {
			dir := t.TempDir()
			clip, segments := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "segments")
			concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate, "-t", "6",
				"-c:v", "libx264", "-g", "25", "-keyint_min", "25", "-sc_threshold", "0", "-bf", "2", clip)
			if err := os.Mkdir(segments, 0o755); err != nil {
				t.Fatal(err)
			}
			concatCutEncode(t, ctx, "libx264", "-i", clip, "-f", "lavfi", "-t", "6", "-i", "sine=f=440", "-map", "0:v", "-map", "1:a",
				"-c:v", "copy", "-c:a", "aac", "-f", "segment", "-segment_time", "1", "-reset_timestamps", "1", filepath.Join(segments, "s%02d.mp4"))
			frame, err := core.FramesDuration(1, rate)
			if err != nil {
				t.Fatal(err)
			}
			files, err := filepath.Glob(filepath.Join(segments, "*.mp4"))
			if err != nil || len(files) < 2 {
				t.Fatalf("want segments, got %v (%v)", files, err)
			}
			short := false
			for _, file := range files {
				count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: file})
				if err != nil {
					t.Fatal(err)
				}
				if !count.FirstShortenedKnown || count.FirstShortened != 0 {
					t.Errorf("%s: got %+v, want nothing taken off its first picture", filepath.Base(file), count)
				}
				short = short || (count.FirstShownKnown && frame-count.FirstShown > concatEditListUnsnappedTolerance)
			}
			if !short {
				t.Fatalf("a segment was meant to show its first picture less than a frame by more than %s: the case is not made", concatEditListUnsnappedTolerance)
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			if !strings.Contains(log, "not snapped") {
				t.Fatalf("the timestamps were meant not to be snapped: the case is not made\n%s", log)
			}
			got, _ := concatVideoTimestamps(t, ctx, outputPath)
			want, _ := concatVideoTimestamps(t, ctx, clip)
			if len(got) != len(want) {
				t.Fatalf("%d video packets in the output, want the clip's %d", len(got), len(want))
			}
			offset := new(big.Rat).Sub(got[0], want[0])
			for k := range got {
				if moved := new(big.Rat).Sub(got[k], want[k]); new(big.Rat).Abs(new(big.Rat).Sub(moved, offset)).Cmp(big.NewRat(1, 1000)) > 0 {
					t.Errorf("frame %d moved %s s from the clip's where the first is moved %s s", k, moved.FloatString(6), offset.FloatString(6))
					break
				}
			}
		})
	}
}

// concatCutClip encodes 6 s of 320x180 H.264 at 24000/1001 into Matroska, a keyframe every 24
// frames, with the given number of B-frames (b-pyramid off), and returns it and the same remuxed to
// MP4.
func concatCutClip(t *testing.T, ctx context.Context, bFrames string) (clip, whole string) {
	t.Helper()
	dir := t.TempDir()
	clip, whole = filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "whole.mp4")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6",
		"-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-sc_threshold", "0", "-bf", bFrames, "-x264-params", "b-pyramid=0", clip)
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", whole)
	return
}

// TestConcatRefusesACutOfOnePicture runs concat for real on the clip of concatCutClip without
// B-frames remuxed whole to MP4 and its cut by an input seek at 0.4 s holding 0.01 s (ffmpeg -ss 0.40
// -t 0.01 -i clip -c copy), which presents one picture, its edit list starting 25 ms into it and
// hiding the 9 packets before it: merged between two copies of the clip, refused naming it, where the
// merge ended with status 0, two frames on one timestamp and a step of 83 ms (the time its first
// picture is shown is not known without a second picture, and it was not refused: seen failing so).
func TestConcatRefusesACutOfOnePicture(t *testing.T) {
	ctx := t.Context()
	clip, whole := concatCutClip(t, ctx, "0")
	cut := filepath.Join(t.TempDir(), "cut.mp4")
	concatCutEncode(t, ctx, "libx264", "-ss", "0.40", "-t", "0.01", "-i", clip, "-c", "copy", cut)
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if count.Packets == 10 && count.Discarded == 10 {
		// The mov demuxer of ffmpeg 9.0.2 hides that picture too, the edit list starting inside it, and
		// gives the ten hidden ones one timestamp: refused for it.
		concatRefused(t, concatDir(t, whole, cut, whole), "seg_02.mp4 presents two of its pictures 0.000 ms apart")
		return
	}
	if count.FirstShownKnown || count.Packets != 10 || count.BeforeStart != 9 || !count.FirstShortenedKnown || count.FirstShortened != 25*time.Millisecond {
		t.Fatalf("the cut was meant to present one picture, 25 ms taken off it, after 9 packets its edit list hides, got %+v: the case is not made", count)
	}
	concatRefused(t, concatDir(t, whole, cut, whole), "seg_02.mp4 shows its one picture 25.000 ms after its place among the pictures its edit list hides")
}

// TestConcatRefusesAMissingPicture runs concat for real on files cut by -t from the clip of
// concatCutClip with two B-frames, each keeping a picture presented after one it leaves out, merged
// between two copies of the clip: the clip cut to Matroska by -t 0.05 (pictures at 0, 42 and 125 ms),
// and to MP4 by -ss 0.459 -t 0.02 (its edit list taking nothing off its first picture, the next
// presented 125 ms after it) and by -ss 0.40 -t 0.01 (25 ms taken off its first picture, the next
// presented 59 ms after it): each refused naming it and its gap, where each merge ended with status 0,
// two frames on one timestamp and a step of 83 ms (seen failing with the refusal removed).
func TestConcatRefusesAMissingPicture(t *testing.T) {
	ctx := t.Context()
	clip, whole := concatCutClip(t, ctx, "2")
	dir := t.TempDir()
	for _, tc := range []struct {
		name, whole string
		cut         []string
		gap         string
	}{
		{"matroska.mkv", clip, []string{"-t", "0.05", "-i", clip}, "83.000"},
		{"after-the-edit.mp4", whole, []string{"-ss", "0.459", "-t", "0.02", "-i", clip}, "125.000"},
		{"shortened.mp4", whole, []string{"-ss", "0.40", "-t", "0.01", "-i", clip}, "84.000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cut := filepath.Join(dir, tc.name)
			concatCutEncode(t, ctx, "libx264", append(tc.cut, "-c", "copy", cut)...)
			concatRefused(t, concatDir(t, tc.whole, cut, tc.whole),
				"seg_02"+filepath.Ext(tc.name)+" leaves "+tc.gap+" ms between two of its pictures next to each other where a frame lasts 41.708 ms, a picture missing between them")
		})
	}
}
