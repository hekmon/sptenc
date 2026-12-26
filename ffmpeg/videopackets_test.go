package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCountVideoPackets reads the clip of testCutClip, which starts on a keyframe, and its cut, which
// starts on packets that decode to no frame, 2 of them presented before the start of its video:
// the counts -count_packets gives, the packets before the start, the keyframe flag of the first,
// and the largest gap between two pictures, a frame within the millisecond its timestamps can be
// rounded to.
func TestCountVideoPackets(t *testing.T) {
	ctx := context.Background()
	clip, cut := testCutClip(t, ctx, t.TempDir())
	for _, tc := range []struct {
		path string
		want VideoPacketCount
	}{
		{clip, VideoPacketCount{Packets: 144, BeforeStart: 0, FirstIsKeyframe: true}},
		{cut, VideoPacketCount{Packets: 132, BeforeStart: 2, FirstIsKeyframe: false, BeforeKeyframe: 12}},
	} {
		got, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: tc.path})
		if err != nil {
			t.Fatalf("%s: %s", tc.path, err)
		}
		// its pictures a frame apart, 41.708 ms, on the millisecond or on a finer clock as the
		// Matroska muxer chose it
		if frame := 1001 * time.Second / 24000; !got.LargestGapKnown || got.LargestGap < frame-time.Millisecond || got.LargestGap > frame+time.Millisecond {
			t.Errorf("%s: got %+v, want its largest gap within a millisecond of a frame", tc.path, got)
		}
		got.LargestGapKnown, got.LargestGap, got.SmallestGap = false, 0, 0
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.path, got, tc.want)
		}
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.path, CountPackets: true})
		if err != nil {
			t.Fatal(err)
		}
		if video := stats.VideoTrackSkippingCovers(); video == nil || video.NbReadPackets != got.Packets {
			t.Errorf("%s: -count_packets counts another number of video packets than %d: %+v", tc.path, got.Packets, video)
		}
	}
}

// TestParseVideoPacketCount reads literal reports: a packet without a timestamp counted, as one
// without a timestamp and never before the start, and from the first keyframe on where it comes
// after it (seen failing with every packet without a timestamp counted so), a packet flagged as
// discarded counted (seen failing with none counted), the flag of the first packet alone, a report
// without a packet refused, and the start of the video: the one ffprobe gives where it is the first
// presented packet's or not its file's, decode timestamps listed or not; the first presented packet's
// where ffprobe gives none, or gives the start of its file, rescaled to the video's time base, that is
// not that packet's (seen failing with the start ffprobe gives kept whenever it gives one, and with the
// file's start left to a report listing decode timestamps); a packet flagged as discarded not taken for
// the first presented one (seen failing with it taken); the start the mov demuxer gives kept, the
// file's or not.
func TestParseVideoPacketCount(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		want         VideoPacketCount
		err          string
	}{
		{"before the start", `{"packets":[{"pts":157,"flags":"___"},{"pts":75,"flags":"___"},{"pts":116,"dts":75,"flags":"___"},{"pts":574,"dts":116,"flags":"K__"}],"streams":[{"start_pts":157}]}`,
			VideoPacketCount{Packets: 4, BeforeStart: 2, BeforeKeyframe: 3}, ""},
		{"keyframe first", `{"packets":[{"pts":0,"dts":0,"flags":"K__"},{"pts":42,"dts":42,"flags":"___"}],"streams":[{"start_pts":0}]}`,
			VideoPacketCount{Packets: 2, FirstIsKeyframe: true}, ""},
		{"no timestamp", `{"packets":[{"pts":10,"flags":"K__"},{"flags":"___"},{"pts":5,"dts":5,"flags":"___"}],"streams":[{"start_pts":10}]}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, NoTimestamp: 1, NoTimestampFromKeyframe: 1, FirstIsKeyframe: true}, ""},
		// packets without a timestamp before the first keyframe and after it: those after it alone
		// counted from the keyframe on, and none in a stream holding no keyframe
		{"no timestamp around the keyframe", `{"packets":[{"flags":"___"},{"pts":20,"flags":"K__"},{"flags":"___"},{"pts":10,"flags":"___"}],"streams":[{"start_pts":20}]}`,
			VideoPacketCount{Packets: 4, BeforeStart: 1, NoTimestamp: 2, NoTimestampFromKeyframe: 1, BeforeKeyframe: 1}, ""},
		{"no timestamp, no keyframe", `{"packets":[{"flags":"___"},{"pts":20,"flags":"___"},{"flags":"___"}],"streams":[{"start_pts":20}]}`,
			VideoPacketCount{Packets: 3, NoTimestamp: 2, BeforeKeyframe: 3}, ""},
		// the start of the file given to a short video with no decode timestamp listed: the first
		// packet's that has a presentation timestamp, and a packet presented before it is before it
		{"the file's start, no decode timestamp", `{"packets":[{"flags":"___"},{"pts":108442,"flags":"K__"},{"pts":104271,"flags":"___"}],"streams":[{"start_pts":103544,"time_base":"1/100000"}],"format":{"start_time":"1.035440"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, NoTimestamp: 1, BeforeKeyframe: 1, StartFromPackets: true, Start: 108442, TimeBase: "1/100000"}, ""},
		// the same with decode timestamps listed, as H.264 without B-frames has them: the video before
		// the start of its file
		{"the file's start, decode timestamps", `{"packets":[{"pts":102422,"dts":102422,"flags":"K__"},{"pts":106593,"dts":106593,"flags":"___"}],"streams":[{"start_pts":106812,"time_base":"1/100000"}],"format":{"start_time":"1.068120"}}`,
			VideoPacketCount{Packets: 2, FirstIsKeyframe: true, StartFromPackets: true, Start: 102422, TimeBase: "1/100000"}, ""},
		// the file's start rescaled to the video's time base, rounded to the nearest tick
		{"the file's start rounded", `{"packets":[{"pts":1084,"flags":"K__"}],"streams":[{"start_pts":1035,"time_base":"1/1000"}],"format":{"start_time":"1.035440"}}`,
			VideoPacketCount{Packets: 1, FirstIsKeyframe: true, StartFromPackets: true, Start: 1084, TimeBase: "1/1000"}, ""},
		// a start that is the first packet's is the video's own, whatever the file's
		{"the first packet's", `{"packets":[{"pts":108442,"flags":"K__"},{"pts":104271,"flags":"___"},{"pts":112613,"dts":104271,"flags":"___"}],"streams":[{"start_pts":108442,"time_base":"1/100000"}],"format":{"start_time":"1.035440"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, FirstIsKeyframe: true}, ""},
		// a start the demuxer set that is not the file's: kept
		{"not the file's start", `{"packets":[{"pts":-45880,"flags":"KD_"},{"pts":-33367,"flags":"_D_"},{"pts":4170,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/100000"}],"format":{"start_time":"-0.100000"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 2, Discarded: 2, FirstIsKeyframe: true}, ""},
		// packets an MP4 edit list hides are discarded: the first presented one is the next, here at
		// the start ffprobe gives, which is kept
		{"discarded packets", `{"packets":[{"pts":-45880,"flags":"KD_"},{"pts":-33367,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":-8342,"flags":"_D_"}],"streams":[{"start_pts":0,"time_base":"1/100000"}],"format":{"start_time":"0.000000"}}`,
			VideoPacketCount{Packets: 4, BeforeStart: 3, Discarded: 3, FirstIsKeyframe: true}, ""},
		// the mov demuxer's start, the start of its edit list and of its file, its first presented
		// packet in decode order a P picture presented after a B picture presented at 0, as an MP4
		// cut by an input seek holds them: kept, the packets before 0 alone before the start; read
		// by the Matroska demuxer, the start of the same report is that packet's (seen failing with
		// the start of the mov demuxer taken from the packets: 3 before a start of 416)
		{"the mov demuxer's start, the file's", `{"packets":[{"pts":-1584,"flags":"KD_"},{"pts":416,"flags":"___"},{"pts":-912,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":1760,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 5, BeforeStart: 2, Discarded: 2, FirstIsKeyframe: true, FirstShownKnown: true, FirstShown: 26 * time.Millisecond}, ""},
		{"the Matroska demuxer's start, the file's", `{"packets":[{"pts":-1584,"flags":"KD_"},{"pts":416,"flags":"___"},{"pts":-912,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":1760,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"matroska,webm"}}`,
			VideoPacketCount{Packets: 5, BeforeStart: 3, Discarded: 2, FirstIsKeyframe: true, StartFromPackets: true, Start: 416, TimeBase: "1/16000"}, ""},
		// a mov demuxer giving no start: the first presented packet's all the same
		{"the mov demuxer, no start", `{"packets":[{"pts":10,"flags":"K__"},{"pts":5,"flags":"___"}],"streams":[{"time_base":"1/1000"}],"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, BeforeStart: 1, FirstIsKeyframe: true, StartFromPackets: true, Start: 10, TimeBase: "1/1000",
				FirstShownKnown: true, FirstShown: 5 * time.Millisecond}, ""},
		// how long the mov demuxer shows the first picture: the second presented packet's
		// presentation timestamp less the first's, the discarded packets and a packet without a
		// timestamp left out, as an MP4 cut by an input seek 0.4 s into H.264 at 24000/1001 holds
		// them, its edit list starting inside the picture it shows at 0
		{"the mov demuxer, a picture shortened", `{"packets":[{"pts":-6400,"flags":"KD_"},{"pts":-4400,"flags":"_D_"},{"pts":-1056,"flags":"_D_"},{"flags":"___"},{"pts":944,"flags":"___"},{"pts":0,"flags":"___"},{"pts":272,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 7, BeforeStart: 3, NoTimestamp: 1, NoTimestampFromKeyframe: 1, Discarded: 3, FirstIsKeyframe: true, FirstShownKnown: true, FirstShown: 17 * time.Millisecond}, ""},
		// not known with one presented packet, nor with a time base that can not be read, nor for a
		// file another demuxer reads
		{"the mov demuxer, one picture", `{"packets":[{"pts":-6400,"flags":"KD_"},{"pts":0,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, BeforeStart: 1, Discarded: 1, FirstIsKeyframe: true}, ""},
		{"the mov demuxer, no time base", `{"packets":[{"pts":0,"flags":"K__"},{"pts":272,"flags":"___"}],"streams":[{"start_pts":0}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, FirstIsKeyframe: true}, ""},
		// packets an edit list ending before the media hides after the last presented picture
		// counted, the packet it hides before the first one not
		{"the mov demuxer, packets hidden at the end", `{"packets":[{"pts":-1328,"flags":"KD_"},{"pts":0,"flags":"___"},{"pts":672,"flags":"___"},{"pts":1344,"flags":"_D_"},{"pts":2016,"flags":"_D_"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 5, BeforeStart: 1, FirstIsKeyframe: true, FirstShownKnown: true, FirstShown: 42 * time.Millisecond, Discarded: 3, DiscardedAfterEnd: 2}, ""},
		{"the Matroska demuxer, a picture shortened", `{"packets":[{"pts":0,"flags":"K__"},{"pts":17,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/1000"}],"format":{"start_time":"0.000000","format_name":"matroska,webm"}}`,
			VideoPacketCount{Packets: 2, FirstIsKeyframe: true}, ""},
		// no start given: the first presented packet's, the first that has a timestamp when every
		// packet is discarded
		{"no start", `{"packets":[{"pts":10,"flags":"K__"},{"pts":5,"flags":"___"}],"streams":[{"time_base":"1/1000"}],"format":{}}`,
			VideoPacketCount{Packets: 2, BeforeStart: 1, FirstIsKeyframe: true, StartFromPackets: true, Start: 10, TimeBase: "1/1000"}, ""},
		{"no start, every packet discarded", `{"packets":[{"pts":10,"flags":"KD_"},{"pts":5,"flags":"_D_"}],"streams":[{"time_base":"1/1000"}]}`,
			VideoPacketCount{Packets: 2, BeforeStart: 1, Discarded: 2, FirstIsKeyframe: true, StartFromPackets: true, Start: 10, TimeBase: "1/1000"}, ""},
		// a start that can not be compared with the file's is kept
		{"no file start", `{"packets":[{"pts":10,"flags":"K__"}],"streams":[{"start_pts":12,"time_base":"1/1000"}]}`,
			VideoPacketCount{Packets: 1, BeforeStart: 1, FirstIsKeyframe: true}, ""},
		{"no packet", `{"packets":[],"streams":[{"start_pts":0}]}`, VideoPacketCount{}, "lists no packet"},
		{"no report", `not json`, VideoPacketCount{}, "error parsing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := parseVideoPacketCount([]byte(tc.report))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("want an error holding %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestVideoStartInFileFromPackets holds the gap of a video whose start is its first packet's on
// literal values: that start less the file's, negative where the video starts before its file, and
// from 0 where ffprobe gives the file no start, as the concat demuxer places such a file (seen
// failing with a file without a start left unknown).
func TestVideoStartInFileFromPackets(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fileStart string
		count     VideoPacketCount
		want      time.Duration
		known     bool
	}{
		{"after", "1.035440", VideoPacketCount{StartFromPackets: true, Start: 108442, TimeBase: "1/100000"}, 48980 * time.Microsecond, true},
		{"before", "1.068120", VideoPacketCount{StartFromPackets: true, Start: 102422, TimeBase: "1/100000"}, -43900 * time.Microsecond, true},
		{"no file start", "", VideoPacketCount{StartFromPackets: true, Start: 1084, TimeBase: "1/1000"}, 1084 * time.Millisecond, true},
		{"N/A", "N/A", VideoPacketCount{StartFromPackets: true, Start: 1084, TimeBase: "1/1000"}, 1084 * time.Millisecond, true},
		{"no time base", "0.000000", VideoPacketCount{StartFromPackets: true, Start: 1084}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gap, known := tc.count.VideoStartInFile(&FFProbeStats{Format: &FFProbeFormat{StartTime: tc.fileStart}})
			if gap != tc.want || known != tc.known {
				t.Errorf("got %s (known: %t), want %s (known: %t)", gap, known, tc.want, tc.known)
			}
		})
	}
}

// testShortSegments cuts 6 s of 320x180 H.264 at 24000/1001 with the B-frames given and its AAC
// audio with ffmpeg's segment muxer into segments of 24, short, then 48 and 48 frames, each starting
// on a keyframe, and returns the paths of the segments; with videoAlone, the video alone, without
// audio and without -reset_timestamps.
func testShortSegments(t *testing.T, ctx context.Context, dir string, short, bFrames int, videoAlone bool) []string {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	source := filepath.Join(dir, "source.mkv")
	keyframes := fmt.Sprintf("expr:eq(n,24)+eq(n,%d)+eq(n,%d)+eq(n,%d)", 24+short, 72+short, 120+short)
	segments := fmt.Sprintf("24,%d,%d,%d", 24+short, 72+short, 120+short)
	video := []string{"-c:v", "libx264", "-bf", fmt.Sprint(bFrames), "-g", "48", "-x264-params", "scenecut=0", "-force_key_frames", keyframes}
	encode := slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", "6", "-map", "0:v", "-map", "1:a"}, video, []string{"-c:a", "aac", source})
	cut := []string{"-i", source, "-map", "0:v", "-map", "0:a", "-c", "copy", "-f", "segment", "-segment_frames", segments,
		filepath.Join(dir, "seg_%02d.mkv")}
	if videoAlone {
		encode = slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6"}, video, []string{source})
		cut = []string{"-i", source, "-map", "0:v", "-c", "copy", "-f", "segment", "-segment_frames", segments,
			filepath.Join(dir, "seg_%02d.mkv")}
	}
	for _, args := range [][]string{encode, cut} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx264'")) {
				t.Skipf("ffmpeg has no libx264:\n%s", output)
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "seg_*.mkv"))
	if err != nil || len(files) != 5 {
		t.Fatalf("expected 5 segments, got %v (%v)", files, err)
	}
	return files
}

// TestCountVideoPacketsShortVideo reads the second segment of testShortSegments, whose video starts
// 48.98 ms after its file: holding 1 to 3 packets, ffprobe gives its video the start of its file and
// lists no decode timestamp, and the start is taken from its first packet; holding 4, ffprobe gives
// its first packet's start itself. Either way the gap is 48.98 ms (seen failing with the start
// ffprobe gives kept: a gap of 0).
func TestCountVideoPacketsShortVideo(t *testing.T) {
	ctx := context.Background()
	for _, short := range []int{1, 2, 3, 4} {
		t.Run(fmt.Sprintf("%d packets", short), func(t *testing.T) {
			second := testShortSegments(t, ctx, t.TempDir(), short, 2, false)[1]
			count, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if count.Packets != short || count.BeforeStart != 0 || !count.FirstIsKeyframe {
				t.Errorf("got %+v, want %d packets starting on a keyframe, none before the start", count, short)
			}
			if fromPackets := short <= 3; count.StartFromPackets != fromPackets {
				t.Errorf("start taken from the packets: %t, want %t (%+v)", count.StartFromPackets, fromPackets, count)
			}
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if gap, known := count.VideoStartInFile(&stats); !known || gap != 48980*time.Microsecond {
				t.Errorf("the video starts %s after its file (known: %t), want 48.98ms", gap, known)
			}
		})
	}
}

// TestCountVideoPacketsShortVideoWithoutBFrames reads the second segment of testShortSegments made
// from H.264 without B-frames: holding 1 to 7 packets, ffprobe gives its video the start of its file,
// the start of its AAC audio, 1.068120 s, where its first packet is presented 43.9 ms before it, and
// lists decode timestamps for 1 to 6 of them: the gap is -43.9 ms, no packet before the start (seen
// failing with the start taken from the packets only where no decode timestamp is listed: a gap of 0
// and every packet before the start, for 1 to 6). Holding 8, ffprobe gives the video its first
// packet's start, which is then the start of the file too: a gap of 0.
func TestCountVideoPacketsShortVideoWithoutBFrames(t *testing.T) {
	ctx := context.Background()
	for _, short := range []int{1, 2, 3, 6, 7, 8} {
		t.Run(fmt.Sprintf("%d packets", short), func(t *testing.T) {
			second := testShortSegments(t, ctx, t.TempDir(), short, 0, false)[1]
			count, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if fromPackets := short <= 7; fromPackets {
				if gap, known := stats.VideoStartInFile(); !known || gap != 0 {
					t.Fatalf("ffprobe was meant to give the video the start of its file, got a gap of %s (known: %t): the case is not made", gap, known)
				}
			}
			if count.Packets != short || count.BeforeStart != 0 || !count.FirstIsKeyframe {
				t.Errorf("got %+v, want %d packets starting on a keyframe, none before the start", count, short)
			}
			want := -43900 * time.Microsecond
			if short == 8 {
				want = 0
			}
			if gap, known := count.VideoStartInFile(&stats); !known || gap != want {
				t.Errorf("the video starts %s after its file (known: %t), want %s (%+v)", gap, known, want, count)
			}
		})
	}
}

// TestCountVideoPacketsVideoAloneWithoutStart reads the second segment of testShortSegments holding
// its video alone, cut without -reset_timestamps: H.264 with two B-frames holding 1 or 2 packets, and
// without B-frames holding 1, 2 or 6, gets no start from ffprobe, nor does its file; its video starts
// at its first packet's timestamp after the 0 the concat demuxer takes for the start of such a file,
// 1.084 s with two B-frames, 1.001 s without (seen failing with a video without a start left without
// one).
func TestCountVideoPacketsVideoAloneWithoutStart(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		bFrames, short int
		want           time.Duration
	}{
		{2, 1, 1084 * time.Millisecond}, {2, 2, 1084 * time.Millisecond},
		{0, 1, 1001 * time.Millisecond}, {0, 2, 1001 * time.Millisecond}, {0, 6, 1001 * time.Millisecond},
	} {
		t.Run(fmt.Sprintf("%d B-frames, %d packets", tc.bFrames, tc.short), func(t *testing.T) {
			second := testShortSegments(t, ctx, t.TempDir(), tc.short, tc.bFrames, true)[1]
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if _, known := stats.VideoStartInFile(); known || len(stats.Streams) != 1 {
				t.Fatalf("the segment was meant to hold its video alone and no start: %d streams, a start known: %t: the case is not made", len(stats.Streams), known)
			}
			count, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if gap, known := count.VideoStartInFile(&stats); !known || gap != tc.want || count.Packets != tc.short {
				t.Errorf("the video starts %s after its file (known: %t), want %s; %+v", gap, known, tc.want, count)
			}
		})
	}
}

// TestCountVideoPacketsMP4SeekCut reads an MP4 cut by an input seek (ffmpeg -ss 1.1 -i clip -c copy)
// from 6 s of 320x180 H.264 at 24000/1001 with two B-frames (b-pyramid off, a keyframe every 24
// frames): the mov demuxer starts its video at 0, the start of its edit list and of its file, where
// its first presented packet in decode order is a P picture presented 26 ms after a B picture
// presented at 0. Its start is the demuxer's, a gap of 0, the 2 packets the edit list hides before
// it, both flagged discarded (seen failing with the start taken from that packet: a gap of 26 ms and
// 3 packets before it).
func TestCountVideoPacketsMP4SeekCut(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	clip, cut := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "cut.mp4")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6", "-c:v", "libx264", "-g", "24", "-keyint_min", "24",
			"-sc_threshold", "0", "-bf", "2", "-x264-params", "b-pyramid=0", clip},
		{"-ss", "1.1", "-i", clip, "-c", "copy", cut},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx264'")) {
				t.Skipf("ffmpeg has no libx264:\n%s", output)
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	// the case: the first packet in decode order that is not discarded is presented after another
	// one that is not discarded either
	output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "packet=pts,flags",
		"-of", "csv=p=0", cut).Output()
	if err != nil {
		t.Fatal(err)
	}
	var presented []int64
	for _, line := range strings.Fields(string(output)) {
		var pts int64
		var flags string
		if _, err := fmt.Sscanf(strings.Replace(line, ",", " ", 1), "%d %s", &pts, &flags); err != nil {
			t.Fatalf("packet %q: %s", line, err)
		}
		if !strings.Contains(flags, "D") {
			presented = append(presented, pts)
		}
	}
	if len(presented) == 0 || slices.Min(presented) >= presented[0] {
		t.Fatalf("the first presented packet in decode order was meant to come after another presented packet: %v: the case is not made", presented[:min(len(presented), 4)])
	}
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if gap, known := stats.VideoStartInFile(); !known || gap != 0 {
		t.Fatalf("the mov demuxer was meant to start the video at the start of its file, got a gap of %s (known: %t): the case is not made", gap, known)
	}
	count, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if count.StartFromPackets || count.BeforeStart != 2 || count.Discarded != 2 || count.Packets != 120 {
		t.Errorf("got %+v, want 120 packets, 2 before the start the demuxer gives, both flagged discarded", count)
	}
	// its edit list starts 16 ms into the picture it shows at 0, and shows the next one 26 ms after
	// it
	if !count.FirstShownKnown || count.FirstShown != 26*time.Millisecond {
		t.Errorf("got %+v, want its first picture shown for 26 ms", count)
	}
	if !count.FirstShortenedKnown || count.FirstShortened != 16*time.Millisecond {
		t.Errorf("got %+v, want 16 ms taken off its first picture", count)
	}
	// its pictures a frame apart, the first taken 16 ms before it is shown: 667 or 672 ticks of
	// 1/16000
	if !count.LargestGapKnown || count.LargestGap != 42*time.Millisecond {
		t.Errorf("got %+v, want its largest gap 42 ms", count)
	}
	if gap, known := count.VideoStartInFile(&stats); !known || gap != 0 {
		t.Errorf("the video starts %s after its file (known: %t), want 0", gap, known)
	}
}

// TestCountVideoPacketsRoundedMP4 reads an MP4 file whose timestamps were rounded to the millisecond
// before it was written: 6 s of 320x180 H.264 at 24000/1001 with two B-frames and a keyframe every
// 25 frames, written to Matroska with its video alone, at 1/1000, then cut into MP4 by the segment
// muxer, its second segment starting on frame 25, at 1043 ms, the next frame at 1084 ms. Its first
// picture is shown 41 ms, its next picture's timestamp 41 ms after it, and its edit list takes
// nothing off it: FirstShortened 0, where a frame less the time it is shown is 0.708 ms.
func TestCountVideoPacketsRoundedMP4(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	clip, remuxed := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "seg_1.mp4")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6", "-c:v", "libx264", "-g", "25", "-keyint_min", "25",
			"-sc_threshold", "0", "-bf", "2", "-x264-params", "b-pyramid=0", clip},
		{"-i", clip, "-c", "copy", "-f", "segment", "-segment_time", "1", "-reset_timestamps", "1", filepath.Join(dir, "seg_%d.mp4")},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx264'")) {
				t.Skipf("ffmpeg has no libx264:\n%s", output)
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "stream=time_base",
		"-of", "csv=p=0", clip).Output()
	if err != nil {
		t.Fatal(err)
	}
	if tb := strings.TrimSpace(string(output)); tb != "1/1000" {
		t.Skipf("ffmpeg wrote the Matroska clip at %s, not at the millisecond: the case is not made", tb)
	}
	count, err := CountVideoPackets(ctx, CountVideoPacketsConfig{Path: remuxed})
	if err != nil {
		t.Fatal(err)
	}
	if !count.FirstShownKnown || count.FirstShown != 41*time.Millisecond {
		t.Fatalf("got %+v, want its first picture shown 41 ms: the case is not made", count)
	}
	if !count.FirstShortenedKnown || count.FirstShortened != 0 {
		t.Errorf("got %+v, want nothing taken off its first picture", count)
	}
	if !count.LargestGapKnown || count.LargestGap != 42*time.Millisecond {
		t.Errorf("got %+v, want its largest gap 42 ms", count)
	}
}

// TestFirstShortened holds firstShortened on literal listings: the packets of an MP4 cut by an input
// seek 0.4 s into H.264 at 24000/1001 (1/16000), listed with its edit list and with it ignored, every
// packet but the first presented one moved by 7072 ticks, the first presented shown at 0 where that
// time puts it at -400: 400 ticks; packets the listing without the edit list holds alone ignored; no
// packet shortened: 0; no packet presented: 0; and the errors, the first presented packet not paired,
// no other packet paired, two times, the edits of an edit list of several, a SeveralEditsError
// holding both (seen failing with them given as an error of another type).
func TestFirstShortened(t *testing.T) {
	pts := func(v int64) *int64 { return &v }
	packet := func(p int64, flags, pos string) reportedPacket {
		return reportedPacket{PTS: pts(p), Flags: flags, Pos: pos}
	}
	edited := []reportedPacket{packet(-6400, "KD_", "48"), packet(-4400, "_D_", "4490"), packet(-1056, "_D_", "10754"),
		packet(944, "___", "14319"), packet(0, "___", "15881"), packet(272, "___", "16693")}
	raw := []reportedPacket{packet(672, "K__", "48"), packet(2672, "___", "4490"), packet(6016, "___", "10754"),
		packet(8016, "___", "14319"), packet(6672, "___", "15881"), packet(7344, "___", "16693")}
	for _, tc := range []struct {
		name        string
		edited, raw []reportedPacket
		want        int64
		err         string
	}{
		{"a picture shortened", edited, raw, 400, ""},
		{"packets listed without the edit list alone", edited, append([]reportedPacket{packet(-1000, "K__", "8"), packet(-328, "___", "20")}, raw...), 400, ""},
		{"nothing taken", []reportedPacket{packet(0, "K__", "1"), packet(667, "___", "2"), packet(1334, "___", "3")},
			[]reportedPacket{packet(1000, "K__", "1"), packet(1667, "___", "2"), packet(2334, "___", "3")}, 0, ""},
		{"no packet presented", []reportedPacket{packet(-10, "KD_", "1"), packet(-5, "_D_", "2")}, nil, 0, ""},
		{"the first presented packet not paired", edited, raw[:4], 0, "does not list the first presented video packet"},
		{"no other packet paired", edited, raw[4:5], 0, "lists no video packet but the first presented one"},
		{"two times", edited, append(append([]reportedPacket{}, raw[:5]...), packet(7345, "___", "16693")), 0, "holds several edits, moving its packets by different times (7072 and 7073 ticks)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := firstShortened(tc.edited, tc.raw)
			if several, ok := errors.AsType[*SeveralEditsError](err); ok != (tc.name == "two times") {
				t.Errorf("want a SeveralEditsError for two times alone, got %v", err)
			} else if ok && several.Shifts != [2]int64{7072, 7073} {
				t.Errorf("got the times %v, want 7072 and 7073 ticks", several.Shifts)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("want an error holding %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %d ticks, want %d", got, tc.want)
			}
		})
	}
}

// TestPictureGaps holds pictureGaps on literal listings: a picture missing between two (a Matroska
// file cut by -t 0.05 from H.264 with two B-frames: 0, 42 and 125 ms), pictures a frame apart, the
// first presented picture of a file the mov demuxer reads taken where the edit list took it from (the
// cut of TestFirstShortened, 400 ticks: its gaps 656 and 672 ticks, 41 and 42 ms, where read where it
// is shown they are 272 and 1056), and not for a file another demuxer reads; the leading pictures of
// an open-GOP HEVC CRA picture an MP4 cut by an input seek holds one tick of 1/16000 apart, hidden by
// its edit list (-6159 to -6157), the smallest gap one tick (the packets between -1488 and 0 not
// listed here, the largest gap is theirs); not known with fewer than two
// timestamps, nor with a time base that can not be read.
func TestPictureGaps(t *testing.T) {
	pts := func(v int64) *int64 { return &v }
	packet := func(p int64, flags string) reportedPacket { return reportedPacket{PTS: pts(p), Flags: flags} }
	cut := []reportedPacket{packet(-6400, "KD_"), packet(-1056, "_D_"), packet(-1728, "_D_"), packet(944, "___"), packet(0, "___"), packet(272, "___")}
	leading := []reportedPacket{packet(-4832, "KD_"), packet(-6159, "_D_"), packet(-6158, "_D_"), packet(-6157, "_D_"), packet(-5504, "_D_"),
		packet(-1488, "_D_"), packet(-2832, "_D_"), packet(-4160, "_D_"), packet(0, "___"), packet(656, "___")}
	for _, tc := range []struct {
		name              string
		listing           packetListing
		shortened         int64
		smallest, largest time.Duration
		known             bool
	}{
		{"a picture missing", packetListing{packets: []reportedPacket{packet(0, "K__"), packet(125, "___"), packet(42, "___")}, timeBase: "1/1000"}, 0, 42 * time.Millisecond, 83 * time.Millisecond, true},
		{"a frame apart", packetListing{packets: []reportedPacket{packet(0, "K__"), packet(125, "___"), packet(42, "___"), packet(83, "___")}, timeBase: "1/1000"}, 0, 41 * time.Millisecond, 42 * time.Millisecond, true},
		// the keyframe at -6400 left out, the packets between it and -1728 not being listed here
		{"the first picture where the edit list took it from", packetListing{packets: cut[1:], timeBase: "1/16000", mov: true}, 400, 41 * time.Millisecond, 42 * time.Millisecond, true},
		{"the first picture where it is shown", packetListing{packets: cut[1:], timeBase: "1/16000", mov: true}, 0, 17 * time.Millisecond, 66 * time.Millisecond, true},
		{"another demuxer", packetListing{packets: cut[1:], timeBase: "1/16000"}, 400, 17 * time.Millisecond, 66 * time.Millisecond, true},
		{"leading pictures one tick apart", packetListing{packets: leading, timeBase: "1/16000", mov: true}, 0, 62500 * time.Nanosecond, 1488 * time.Millisecond / 16, true},
		{"one timestamp", packetListing{packets: []reportedPacket{packet(0, "K__"), {Flags: "___"}}, timeBase: "1/1000"}, 0, 0, 0, false},
		{"no time base", packetListing{packets: []reportedPacket{packet(0, "K__"), packet(42, "___")}}, 0, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smallest, largest, known := pictureGaps(tc.listing, tc.shortened)
			if smallest != tc.smallest || largest != tc.largest || known != tc.known {
				t.Errorf("got %s and %s (known: %t), want %s and %s (known: %t)", smallest, largest, known, tc.smallest, tc.largest, tc.known)
			}
		})
	}
}

// TestDiscardedAfterEnd holds discardedAfterEnd on literal listings: the packets an edit list ending
// before the media hides after the last presented picture counted, those it hides before the first
// presented one not, nor a packet without a timestamp; none when nothing is hidden or nothing is
// presented.
func TestDiscardedAfterEnd(t *testing.T) {
	pts := func(v int64) *int64 { return &v }
	packet := func(p int64, flags string) reportedPacket { return reportedPacket{PTS: pts(p), Flags: flags} }
	for _, tc := range []struct {
		name    string
		packets []reportedPacket
		want    int
	}{
		{"hidden at the end", []reportedPacket{packet(0, "K__"), packet(125, "___"), packet(42, "___"), packet(83, "___"),
			packet(250, "_D_"), packet(167, "_D_"), packet(208, "_D_"), {Flags: "_D_"}}, 3},
		{"hidden at the start", []reportedPacket{packet(-83, "KD_"), packet(-42, "_D_"), packet(0, "___"), packet(42, "___")}, 0},
		{"both", []reportedPacket{packet(-42, "KD_"), packet(0, "___"), packet(42, "___"), packet(83, "_D_")}, 1},
		{"a hidden picture among the shown ones", []reportedPacket{packet(0, "K__"), packet(42, "_D_"), packet(83, "___")}, 0},
		{"nothing hidden", []reportedPacket{packet(0, "K__"), packet(42, "___")}, 0},
		{"nothing presented", []reportedPacket{packet(0, "KD_"), packet(42, "_D_")}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := discardedAfterEnd(tc.packets); got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
		})
	}
}

// TestSeveralEditsErrorTimes holds the times a SeveralEditsError gives: in seconds where its time base
// can be read, in ticks otherwise.
func TestSeveralEditsErrorTimes(t *testing.T) {
	for _, tc := range []struct {
		err  SeveralEditsError
		want string
	}{
		{SeveralEditsError{Shifts: [2]int64{672, -47376}, TimeBase: "1/16000"}, "0.042000 and -2.961000 s"},
		{SeveralEditsError{Shifts: [2]int64{672, -47376}}, "672 and -47376 ticks"},
		{SeveralEditsError{Shifts: [2]int64{672, -47376}, TimeBase: "N/A"}, "672 and -47376 ticks"},
	} {
		if got := tc.err.Times(); got != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.err, got, tc.want)
		}
		if !strings.Contains(tc.err.Error(), "holds several edits") || !strings.Contains(tc.err.Error(), tc.want) {
			t.Errorf("%+v: got %q", tc.err, tc.err.Error())
		}
	}
}
