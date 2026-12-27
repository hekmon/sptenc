package ffmpeg

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"math/big"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCountVideoPackets reads the clip of testCutClip, which starts on a keyframe, and its cut, which
// starts on packets that decode to no frame, 2 of them presented before the start of its video:
// the counts -count_packets gives, the packets before the start, the keyframe flag of the first,
// and the timestamps, a frame apart in presentation order to the millisecond they can be rounded to.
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
		times := testPacketTimes(t, got)
		if len(times) != tc.want.Packets {
			t.Errorf("%s: %d timestamps, want %d", tc.path, len(times), tc.want.Packets)
		}
		for k := 1; k < len(times); k++ {
			if off := times[k] - times[k-1] - 1001*time.Second/24000; off.Abs() > time.Millisecond {
				t.Errorf("%s: pictures %d and %d %s apart, want a frame within a millisecond", tc.path, k, k+1, times[k]-times[k-1])
				break
			}
		}
		got.Timestamps, got.TimeBase = nil, ""
		if !reflect.DeepEqual(got, tc.want) {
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

// testPacketTimes returns the presentation timestamps of a count in time, in presentation order.
func testPacketTimes(t *testing.T, count VideoPacketCount) (times []time.Duration) {
	t.Helper()
	tick, ok := new(big.Rat).SetString(count.TimeBase)
	if !ok {
		t.Fatalf("time base %q", count.TimeBase)
	}
	for _, timestamp := range count.Timestamps {
		seconds, _ := new(big.Rat).Mul(tick, big.NewRat(timestamp, 1)).Float64()
		times = append(times, time.Duration(math.Round(seconds*1e6))*time.Microsecond)
	}
	slices.Sort(times)
	return
}

// TestParseVideoPacketCount reads literal reports: a packet without a timestamp counted, as one
// without a timestamp and never before the start, and from the first keyframe on where it comes
// after it (seen failing with every packet without a timestamp counted so), a packet flagged as
// discarded counted (seen failing with none counted), the flag of the first packet alone, a report
// without a packet refused, the timestamps in decode order in the video's time base, and the packets
// before the start of the video: the first presented packet's, whatever start ffprobe gives (a short
// video is given its file's), a packet flagged as discarded not taken for it (seen failing with it
// taken); the start the mov demuxer gives where it reads the file.
func TestParseVideoPacketCount(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		want         VideoPacketCount
		err          string
	}{
		{"before the start", `{"packets":[{"pts":157,"flags":"___"},{"pts":75,"flags":"___"},{"pts":116,"dts":75,"flags":"___"},{"pts":574,"dts":116,"flags":"K__"}],"streams":[{"start_pts":157}]}`,
			VideoPacketCount{Packets: 4, BeforeStart: 2, BeforeKeyframe: 3, Timestamps: []int64{157, 75, 116, 574}}, ""},
		{"keyframe first", `{"packets":[{"pts":0,"dts":0,"flags":"K__"},{"pts":42,"dts":42,"flags":"___"}],"streams":[{"start_pts":0}]}`,
			VideoPacketCount{Packets: 2, FirstIsKeyframe: true, Timestamps: []int64{0, 42}}, ""},
		{"no timestamp", `{"packets":[{"pts":10,"flags":"K__"},{"flags":"___"},{"pts":5,"dts":5,"flags":"___"}],"streams":[{"start_pts":10}]}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, NoTimestamp: 1, NoTimestampFromKeyframe: 1, FirstIsKeyframe: true, Timestamps: []int64{10, 5}}, ""},
		// packets without a timestamp before the first keyframe and after it: those after it alone
		// counted from the keyframe on, and none in a stream holding no keyframe
		{"no timestamp around the keyframe", `{"packets":[{"flags":"___"},{"pts":20,"flags":"K__"},{"flags":"___"},{"pts":10,"flags":"___"}],"streams":[{"start_pts":20}]}`,
			VideoPacketCount{Packets: 4, BeforeStart: 1, NoTimestamp: 2, NoTimestampFromKeyframe: 1, BeforeKeyframe: 1, Timestamps: []int64{20, 10}}, ""},
		{"no timestamp, no keyframe", `{"packets":[{"flags":"___"},{"pts":20,"flags":"___"},{"flags":"___"}],"streams":[{"start_pts":20}]}`,
			VideoPacketCount{Packets: 3, NoTimestamp: 2, BeforeKeyframe: 3, Timestamps: []int64{20}}, ""},
		// the start of the file given to a short video: the first packet's that has a presentation
		// timestamp, and a packet presented before it is before it
		{"the file's start, no decode timestamp", `{"packets":[{"flags":"___"},{"pts":108442,"flags":"K__"},{"pts":104271,"flags":"___"}],"streams":[{"start_pts":103544,"time_base":"1/100000"}],"format":{"start_time":"1.035440"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, NoTimestamp: 1, BeforeKeyframe: 1, Timestamps: []int64{108442, 104271}, TimeBase: "1/100000"}, ""},
		// the video before the start of its file, as H.264 without B-frames cut with its audio
		{"the file's start, decode timestamps", `{"packets":[{"pts":102422,"dts":102422,"flags":"K__"},{"pts":106593,"dts":106593,"flags":"___"}],"streams":[{"start_pts":106812,"time_base":"1/100000"}],"format":{"start_time":"1.068120"}}`,
			VideoPacketCount{Packets: 2, FirstIsKeyframe: true, Timestamps: []int64{102422, 106593}, TimeBase: "1/100000"}, ""},
		{"the first packet's", `{"packets":[{"pts":108442,"flags":"K__"},{"pts":104271,"flags":"___"},{"pts":112613,"dts":104271,"flags":"___"}],"streams":[{"start_pts":108442,"time_base":"1/100000"}],"format":{"start_time":"1.035440"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 1, FirstIsKeyframe: true, Timestamps: []int64{108442, 104271, 112613}, TimeBase: "1/100000"}, ""},
		{"packets hidden before the start", `{"packets":[{"pts":-45880,"flags":"KD_"},{"pts":-33367,"flags":"_D_"},{"pts":4170,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/100000"}],"format":{"start_time":"-0.100000"}}`,
			VideoPacketCount{Packets: 3, BeforeStart: 2, Discarded: 2, FirstIsKeyframe: true, Timestamps: []int64{-45880, -33367, 4170}, TimeBase: "1/100000"}, ""},
		// a discarded packet after the first presented one, presented before it
		{"discarded packets", `{"packets":[{"pts":-45880,"flags":"KD_"},{"pts":-33367,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":-8342,"flags":"_D_"}],"streams":[{"start_pts":0,"time_base":"1/100000"}],"format":{"start_time":"0.000000"}}`,
			VideoPacketCount{Packets: 4, BeforeStart: 3, Discarded: 3, FirstIsKeyframe: true, Timestamps: []int64{-45880, -33367, 0, -8342}, TimeBase: "1/100000"}, ""},
		// the mov demuxer's start, the start of its edit list and of its file, its first presented
		// packet in decode order a P picture presented after a B picture presented at 0, as an MP4
		// cut by an input seek holds them: the packets before 0 alone before the start; read by the
		// Matroska demuxer, the start of the same report is that packet's (seen failing with the start
		// of the mov demuxer taken from the packets: 3 before a start of 416)
		{"the mov demuxer's start, the file's", `{"packets":[{"pts":-1584,"flags":"KD_"},{"pts":416,"flags":"___"},{"pts":-912,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":1760,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 5, BeforeStart: 2, Discarded: 2, FirstIsKeyframe: true, Timestamps: []int64{-1584, 416, -912, 0, 1760}, TimeBase: "1/16000"}, ""},
		{"the Matroska demuxer's start, the file's", `{"packets":[{"pts":-1584,"flags":"KD_"},{"pts":416,"flags":"___"},{"pts":-912,"flags":"_D_"},{"pts":0,"flags":"___"},{"pts":1760,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"matroska,webm"}}`,
			VideoPacketCount{Packets: 5, BeforeStart: 3, Discarded: 2, FirstIsKeyframe: true, Timestamps: []int64{-1584, 416, -912, 0, 1760}, TimeBase: "1/16000"}, ""},
		// a mov demuxer giving no start: the first presented packet's all the same
		{"the mov demuxer, no start", `{"packets":[{"pts":10,"flags":"K__"},{"pts":5,"flags":"___"}],"streams":[{"time_base":"1/1000"}],"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, BeforeStart: 1, FirstIsKeyframe: true, Timestamps: []int64{10, 5}, TimeBase: "1/1000"}, ""},
		// an MP4 cut by an input seek 0.4 s into H.264 at 24000/1001, its edit list starting inside
		// the picture it shows at 0, a packet without a timestamp among them
		{"the mov demuxer, a picture shortened", `{"packets":[{"pts":-6400,"flags":"KD_"},{"pts":-4400,"flags":"_D_"},{"pts":-1056,"flags":"_D_"},{"flags":"___"},{"pts":944,"flags":"___"},{"pts":0,"flags":"___"},{"pts":272,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 7, BeforeStart: 3, NoTimestamp: 1, NoTimestampFromKeyframe: 1, Discarded: 3, FirstIsKeyframe: true, Timestamps: []int64{-6400, -4400, -1056, 944, 0, 272}, TimeBase: "1/16000"}, ""},
		{"the mov demuxer, one picture", `{"packets":[{"pts":-6400,"flags":"KD_"},{"pts":0,"flags":"___"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, BeforeStart: 1, Discarded: 1, FirstIsKeyframe: true, Timestamps: []int64{-6400, 0}, TimeBase: "1/16000"}, ""},
		{"the mov demuxer, no time base", `{"packets":[{"pts":0,"flags":"K__"},{"pts":272,"flags":"___"}],"streams":[{"start_pts":0}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 2, FirstIsKeyframe: true, Timestamps: []int64{0, 272}}, ""},
		// packets an edit list ending before the media hides after the last presented picture
		// counted, the packet it hides before the first one not
		{"the mov demuxer, packets hidden at the end", `{"packets":[{"pts":-1328,"flags":"KD_"},{"pts":0,"flags":"___"},{"pts":672,"flags":"___"},{"pts":1344,"flags":"_D_"},{"pts":2016,"flags":"_D_"}],"streams":[{"start_pts":0,"time_base":"1/16000"}],"format":{"start_time":"0.000000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`,
			VideoPacketCount{MovDemuxer: true, Packets: 5, BeforeStart: 1, FirstIsKeyframe: true, Discarded: 3, DiscardedAfterEnd: 2, Timestamps: []int64{-1328, 0, 672, 1344, 2016}, TimeBase: "1/16000"}, ""},
		// no start given: the first presented packet's, the first that has a timestamp when every
		// packet is discarded
		{"no start", `{"packets":[{"pts":10,"flags":"K__"},{"pts":5,"flags":"___"}],"streams":[{"time_base":"1/1000"}],"format":{}}`,
			VideoPacketCount{Packets: 2, BeforeStart: 1, FirstIsKeyframe: true, Timestamps: []int64{10, 5}, TimeBase: "1/1000"}, ""},
		{"no start, every packet discarded", `{"packets":[{"pts":10,"flags":"KD_"},{"pts":5,"flags":"_D_"}],"streams":[{"time_base":"1/1000"}]}`,
			VideoPacketCount{Packets: 2, BeforeStart: 1, Discarded: 2, FirstIsKeyframe: true, Timestamps: []int64{10, 5}, TimeBase: "1/1000"}, ""},
		// a start ffprobe gives that is not the first presented packet's is not read, but the mov demuxer's
		{"another start", `{"packets":[{"pts":10,"flags":"K__"}],"streams":[{"start_pts":12,"time_base":"1/1000"}]}`,
			VideoPacketCount{Packets: 1, FirstIsKeyframe: true, Timestamps: []int64{10}, TimeBase: "1/1000"}, ""},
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
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// testFileStart returns the start ffprobe gives a file.
func testFileStart(t *testing.T, stats FFProbeStats) time.Duration {
	t.Helper()
	seconds, err := strconv.ParseFloat(stats.Format.StartTime, 64)
	if err != nil {
		t.Fatal(err)
	}
	return time.Duration(math.Round(seconds*1e6)) * time.Microsecond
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
// 49 ms after its file: holding 1 to 3 packets, ffprobe gives its video the start of its file, and
// holding 4 its first packet's. Either way its first timestamp is that packet's, 49 ms after the
// file, and none of its packets comes before its start.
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
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: second})
			if err != nil {
				t.Fatal(err)
			}
			if gap, known := stats.VideoStartInFile(); !known || (gap == 0) != (short <= 3) {
				t.Fatalf("ffprobe was meant to give the video the start of its file up to 3 packets, got a gap of %s (known: %t): the case is not made", gap, known)
			}
			if gap := testPacketTimes(t, count)[0] - testFileStart(t, stats); (gap - 49*time.Millisecond).Abs() > 100*time.Microsecond {
				t.Errorf("the video starts %s after its file, want 49ms", gap)
			}
		})
	}
}

// TestCountVideoPacketsShortVideoWithoutBFrames reads the second segment of testShortSegments made
// from H.264 without B-frames: holding 1 to 7 packets, ffprobe gives its video the start of its file,
// the start of its AAC audio, 1.068120 s, where its first packet is presented 44 ms before it, and
// lists decode timestamps for 1 to 6 of them: no packet is before the start (seen failing with the
// start taken from the packets only where no decode timestamp is listed: every packet before the
// start, for 1 to 6), the first timestamp 44 ms before the file's start. Holding 8, ffprobe gives the
// video its first packet's start, which is then the start of the file too.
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
			want := -44 * time.Millisecond
			if short == 8 {
				want = 0
			}
			if gap := testPacketTimes(t, count)[0] - testFileStart(t, stats); (gap - want).Abs() > 100*time.Microsecond {
				t.Errorf("the video starts %s after its file, want %s (%+v)", gap, want, count)
			}
		})
	}
}

// TestCountVideoPacketsVideoAloneWithoutStart reads the second segment of testShortSegments holding
// its video alone, cut without -reset_timestamps: H.264 with two B-frames holding 1 or 2 packets, and
// without B-frames holding 1, 2 or 6, gets no start from ffprobe, nor does its file; its first
// timestamp is its first packet's, 1.084 s with two B-frames, 1.001 s without, and none of its packets
// comes before its start.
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
			if first := testPacketTimes(t, count)[0]; first != tc.want || count.Packets != tc.short || count.BeforeStart != 0 {
				t.Errorf("the video starts at %s, want %s; %+v", first, tc.want, count)
			}
		})
	}
}

// TestCountVideoPacketsMP4SeekCut reads an MP4 cut by an input seek (ffmpeg -ss 1.07 -i clip -c copy)
// from 6 s of 320x180 H.264 at 24000/1001 with two B-frames (b-pyramid off, a keyframe every 24
// frames): the mov demuxer starts its video at 0, the start of its edit list and of its file, where
// its first presented packet in decode order is a P picture presented after a B picture presented at
// 0. Its start is the demuxer's, the packets the edit list hides before it all flagged discarded (seen
// failing with the start taken from that packet: one more before it). Its timestamps are a frame
// apart but for the picture shown at 0, the one the edit list starts 28 ms into, the next 14 ms after
// it, with ffmpeg's master build of 2026-12; the mov demuxer of 9.0.2 hides that picture and shows the
// next one at 0.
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
		{"-ss", "1.07", "-i", clip, "-c", "copy", cut},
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
	if count.BeforeStart == 0 || count.BeforeStart != count.Discarded || count.Packets != 120 || count.TimeBase != "1/16000" {
		t.Errorf("got %+v, want 120 packets, those before the start the demuxer gives flagged discarded and no other", count)
	}
	times := testPacketTimes(t, count)
	shown := slices.Index(times, 0)
	if shown != count.BeforeStart {
		t.Fatalf("a picture was meant to be shown at 0 after %d hidden ones: %v", count.BeforeStart, times[:4])
	}
	if next := times[shown+1]; next != 14*time.Millisecond && next != 42*time.Millisecond {
		t.Errorf("the picture after the one shown at 0 comes %s after it, want 14 or 42 ms", next)
	}
	for k := range times {
		if off := times[k] - times[shown+1] - time.Duration(k-shown-1)*1001*time.Second/24000; k != shown && off.Abs() > time.Millisecond {
			t.Errorf("picture %d at %s is %s off its place from the one after the picture shown at 0", k, times[k], off)
		}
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

// TestSeveralEdits holds severalEdits on literal listings: the packets of an MP4 cut by an input seek
// 0.4 s into H.264 at 24000/1001 (1/16000), listed with its edit list and with it ignored, every
// packet but the first presented one moved by 7072 ticks, that one by 6672: one edit; packets the
// listing without the edit list holds alone ignored; no packet presented and no packet paired: one edit;
// another packet moved by 7073 ticks: several, both times in seconds, in ticks where the time base can
// not be read.
func TestSeveralEdits(t *testing.T) {
	pts := func(v int64) *int64 { return &v }
	packet := func(p int64, flags, pos string) reportedPacket {
		return reportedPacket{PTS: pts(p), Flags: flags, Pos: pos}
	}
	edited := []reportedPacket{packet(-6400, "KD_", "48"), packet(-4400, "_D_", "4490"), packet(-1056, "_D_", "10754"),
		packet(944, "___", "14319"), packet(0, "___", "15881"), packet(272, "___", "16693"), {Flags: "___", Pos: "17000"}}
	raw := []reportedPacket{packet(672, "K__", "48"), packet(2672, "___", "4490"), packet(6016, "___", "10754"),
		packet(8016, "___", "14319"), packet(6672, "___", "15881"), packet(7344, "___", "16693")}
	twice := append(slices.Clone(raw[:5]), packet(7345, "___", "16693"))
	for _, tc := range []struct {
		name        string
		edited, raw []reportedPacket
		timeBase    string
		err         string
	}{
		{"one edit", edited, raw, "1/16000", ""},
		{"packets listed without the edit list alone", edited, append([]reportedPacket{packet(-1000, "K__", "8"), packet(-328, "___", "20")}, raw...), "1/16000", ""},
		{"no packet presented", []reportedPacket{packet(-10, "KD_", "1"), packet(-5, "_D_", "2")}, raw, "1/16000", ""},
		{"no packet paired", edited, nil, "1/16000", ""},
		{"two times", edited, twice, "1/16000", "holds several edits, moving its packets by different times (0.442000 s and 0.442063 s)"},
		{"two times, no time base", edited, twice, "N/A", "moving its packets by different times (7072 ticks and 7073 ticks)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := severalEdits(packetListing{packets: tc.edited, timeBase: tc.timeBase, mov: true}, tc.raw)
			switch {
			case tc.err == "" && err != nil:
				t.Errorf("want one edit, got %s", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("want an error holding %q, got %v", tc.err, err)
			}
		})
	}
}
