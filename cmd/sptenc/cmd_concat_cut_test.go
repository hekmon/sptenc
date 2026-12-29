package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
)

// concatCutEncode runs ffmpeg with the arguments given. When ffmpeg fails and does not have the
// encoder named, the test is skipped; every other failure fails it. A stream copy, named "copy", and a
// command naming no codec, "", ask for no encoder: they never skip.
//
// ffmpeg is asked for its encoders rather than its message read: it reads its options before it looks
// for the encoder, and one that belongs to a missing encoder alone, as libvvenc's -period, is what it
// refuses first ("Unrecognized option"). Skipping on that message would turn a misspelled option into
// a skip.
func concatCutEncode(t testing.TB, ctx context.Context, encoder string, args ...string) {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput()
	if err == nil {
		return
	}
	if encoder != "" && encoder != "copy" {
		encoders, listErr := ffmpeg.GetEncoders(ctx)
		if listErr != nil {
			t.Fatalf("ffmpeg %v: %s\n%s\nand its encoders can not be listed: %s", args, err, output, listErr)
		}
		if !encoders.Has(encoder) {
			t.Skipf("ffmpeg has no %s:\n%s", encoder, output)
		}
	}
	t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
}

// outcomeTB records whether a helper skips or fails the test it is given, and ends the helper's
// goroutine there as testing does.
type outcomeTB struct {
	testing.TB
	skipped, failed bool
}

func (o *outcomeTB) Skipf(string, ...any) {
	o.skipped = true
	runtime.Goexit()
}

func (o *outcomeTB) Fatalf(string, ...any) {
	o.failed = true
	runtime.Goexit()
}

// TestConcatCutEncodeOutcome: of the commands concatCutEncode is given that ffmpeg refuses, the one
// asking for an encoder it does not have is skipped, even refused for an option of that encoder, and
// the others fail: an unknown option given to an encoder it has, a stream copy, and a command naming
// no codec.
func TestConcatCutEncodeOutcome(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	out, missing := filepath.Join(dir, "out.mkv"), filepath.Join(dir, "missing.mkv")
	source := []string{"-f", "lavfi", "-i", "color=size=64x64", "-frames:v", "1"}
	for _, tc := range []struct {
		name    string
		encoder string
		args    []string
		skips   bool
	}{
		{"a missing encoder, with an option of its own", "sptenc_none", slices.Concat(source, []string{"-c:v", "sptenc_none", "-sptenc_option", "1", out}), true},
		{"an encoder ffmpeg has, with an unknown option", "ffv1", slices.Concat(source, []string{"-c:v", "ffv1", "-sptenc_option", "1", out}), false},
		{"a stream copy", "copy", []string{"-i", missing, "-c", "copy", out}, false},
		{"no codec", "", []string{"-i", missing, out}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := &outcomeTB{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				concatCutEncode(got, t.Context(), tc.encoder, tc.args...)
			}()
			<-done
			if got.skipped != tc.skips || got.failed == tc.skips {
				t.Errorf("expected the test skipped: %t, got skipped: %t, failed: %t", tc.skips, got.skipped, got.failed)
			}
		})
	}
}

// concatOnTheGrid checks that frame k of a merge, in presentation order, comes k frames of the rate given
// after 0, rounded once to the output's tick, and that the merge decodes to the pictures given, by the
// MD5 of each in the order they are shown.
func concatOnTheGrid(t *testing.T, ctx context.Context, outputPath, rate string, pictures []string) {
	t.Helper()
	framesPerSecond, ok := new(big.Rat).SetString(rate)
	if !ok {
		t.Fatalf("frame rate %q", rate)
	}
	got, tick := concatVideoTimestamps(t, ctx, outputPath)
	if len(got) != len(pictures) {
		t.Errorf("%d video packets in the output, want %d", len(got), len(pictures))
	}
	for k := range got {
		if want := roundToTick(new(big.Rat).Quo(big.NewRat(int64(k), 1), framesPerSecond), tick); got[k].Cmp(want) != 0 {
			t.Errorf("frame %d at %s s, want %s s", k, got[k].FloatString(6), want.FloatString(6))
			break
		}
	}
	sums := frameSums(t, ctx, outputPath)
	if len(sums) != len(pictures) {
		t.Errorf("the output decodes to %d pictures, want %d", len(sums), len(pictures))
	}
	for k := range min(len(sums), len(pictures)) {
		if sums[k] != pictures[k] {
			t.Errorf("picture %d of the output is not the source's", k)
			break
		}
	}
}

// TestConcatOpenGOPMPEG2 merges the segments of 4 s of MPEG-2 and MPEG-4 Part 2 with two B pictures, cut on
// their keyframes by ffmpeg's segment muxer, their timestamps kept and reset: each segment after the
// first starts on a keyframe whose leading pictures are shown before it, and Matroska stores no decoding
// time. The merge holds the clip, frame for frame. Then, the first file cut before a keyframe, its
// packets before it kept, followed by the clip: the frames from that keyframe on, then the clip. An
// inpoint in the list for each file would put that keyframe and its two leading pictures on one
// timestamp.
func TestConcatOpenGOPMPEG2(t *testing.T) {
	ctx := t.Context()
	for _, codec := range []string{"mpeg2video", "mpeg4"} {
		source := filepath.Join(t.TempDir(), "source.mkv")
		concatCutEncode(t, ctx, codec, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "4",
			"-c:v", codec, "-g", "24", "-bf", "2", source)
		pictures := frameSums(t, ctx, source)
		for _, reset := range []string{"0", "1"} {
			t.Run(codec+" reset_timestamps "+reset, func(t *testing.T) {
				segments := t.TempDir()
				concatCutEncode(t, ctx, codec, "-i", source, "-c", "copy", "-f", "segment", "-segment_time", "1",
					"-reset_timestamps", reset, filepath.Join(segments, "seg_%02d.mkv"))
				outputPath, log, err := concatRun(t, segments)
				if err != nil {
					t.Fatalf("%s\n%s", err, log)
				}
				concatOnTheGrid(t, ctx, outputPath, "24000/1001", pictures)
			})
		}
		t.Run(codec+" cut before a keyframe", func(t *testing.T) {
			cut := filepath.Join(t.TempDir(), "cut.mkv")
			concatCutEncode(t, ctx, codec, "-i", source, "-ss", "0.4", "-map", "0", "-copyinkf", "-c", "copy", cut)
			packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
			if err != nil {
				t.Fatal(err)
			}
			if packets.FirstIsKeyframe {
				t.Fatalf("the cut was meant to start before a keyframe, got %+v: the case is not made", packets)
			}
			outputPath, log, err := concatRun(t, concatDir(t, cut, source))
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			kept := packets.Packets - packets.BeforeKeyframe
			got, tick := concatVideoTimestamps(t, ctx, outputPath)
			if len(got) != kept+len(pictures) {
				t.Fatalf("%d video packets in the output, want %d", len(got), kept+len(pictures))
			}
			for k := range got {
				if want := roundToTick(big.NewRat(int64(k)*1001, 24000), tick); got[k].Cmp(want) != 0 {
					t.Fatalf("frame %d at %s s, want %s s", k, got[k].FloatString(6), want.FloatString(6))
				}
			}
			// the clip's pictures last: the cut's leading pictures decode to nothing, or not to the clip's
			sums := frameSums(t, ctx, outputPath)
			if len(sums) < len(pictures) || !slices.Equal(sums[len(sums)-len(pictures):], pictures) {
				t.Errorf("the output does not end on the %d pictures of the clip", len(pictures))
			}
		})
	}
}

// TestConcatCutFiles runs concat for real on files whose video holds packets presented before their
// start or starts on packets that decode to no frame:
//   - a stream copy of 6 s of H.264 at 24000/1001 (two B-frames, a keyframe every 24 frames) cut at
//     0.4 s with the packets before its first keyframe kept, then the whole clip: every frame of
//     the output on the frame grid, the cut's from its first keyframe on, where the clip came 125
//     ms after the cut's last frame with each file given its packets;
//   - the whole clip then that cut: refused naming the cut, nothing written;
//   - 6 s of open-GOP libx265 cut on its keyframes by ffmpeg's segment muxer, its segments but the
//     first starting on a CRA picture whose leading pictures are presented before it: the output on
//     the source's timestamps, packet for packet, and its pictures, where with each file given its
//     packets one timestamp is carried by three frames and frames last 83 ms.
func TestConcatCutFiles(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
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
			// the packets of the cut before its first keyframe are left out by the stream copy
			pictures := frameSums(t, ctx, clip)
			concatOnTheGrid(t, ctx, outputPath, "24000/1001", append(slices.Clone(pictures[24:]), pictures...))
			// the total printed is the time those frames span, 11.011 s, not the durations of the
			// list, 11.428 s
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
		concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, source))
	})
}

// TestConcatFilesOfDifferentGaps runs concat for real on the segments ffmpeg's segment muxer cuts
// from 6 s of open-GOP H.264 at 24000/1001 with its AAC audio (-map 0:v -map 0:a -c copy -f segment
// -segment_time 1): their videos start from 0 to about 175 ms after their files, which the concat
// demuxer places from their audio, and every file but the first holds leading pictures presented
// before its start. The output must hold the clip's 144 frames, on the frame grid: with each file
// given its packets, the join after the first file is a gap of 90 ms.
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
	concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, source))
}

// TestConcatRefusesPacketsWithoutTimestamp runs concat for real on the segments ffmpeg's segment
// muxer cuts from 6 s of open-GOP H.264 with -reset_timestamps 1: the leading pictures of a segment
// fall before 0, where Matroska gives them no presentation timestamp. Refused before anything is
// written, naming the first such file; the merge failed inside ffmpeg ("Can't write packet with
// unknown timestamp") after writing the files before it.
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
// packets on one timestamp, the demuxer reading them in the first file's time base.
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
	pictures := frameSums(t, ctx, clip)
	concatOnTheGrid(t, ctx, outputPath, "24000/1001", append(slices.Clone(pictures), pictures...))
}

// concatShortSegments cuts 6 s of 320x180 H.264 at 24000/1001 with the B-frames given with ffmpeg's
// segment muxer into segments of 24, then short, then 48 and the rest of the frames, each starting
// on a keyframe, and returns that source and their directory: with their AAC audio, or with videoAlone
// their video alone and without -reset_timestamps.
func concatShortSegments(t *testing.T, ctx context.Context, short, bFrames int, videoAlone bool) (source, segments string) {
	t.Helper()
	source = filepath.Join(t.TempDir(), "source.mkv")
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
	segments = t.TempDir()
	concatCutEncode(t, ctx, "libx264", slices.Concat([]string{"-i", source}, streams, []string{"-c", "copy", "-f", "segment",
		"-segment_frames", fmt.Sprintf("24,%d,%d", 24+short, 72+short), filepath.Join(segments, "seg_%02d.mkv")})...)
	return
}

// TestConcatStartsOnLeadingPictures merges, for H.264 and HEVC of open GOPs, a stream copy cut on a
// keyframe whose leading pictures are kept, then the whole clip: every packet of the output is on
// its frame from 0, the leading pictures too, which Matroska gives no decoding time, and the output
// ends on the clip's pictures. With the decode timestamps not put back, the two pictures HEVC shows
// before the keyframe are raised behind it, H.264's first one comes a millisecond late, and the
// merge is an error.
func TestConcatStartsOnLeadingPictures(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		encoder string
		options []string
	}{
		{"libx264", []string{"-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-bf", "2", "-x264-params", "scenecut=0:open-gop=1"}},
		{"libx265", []string{"-c:v", "libx265", "-x265-params", "keyint=24:min-keyint=24:scenecut=0:open-gop=1:bframes=3:log-level=error"}},
	} {
		t.Run(tc.encoder, func(t *testing.T) {
			dir := t.TempDir()
			clip, cut := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "cut.mkv")
			concatCutEncode(t, ctx, tc.encoder, slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=50", "-t", "2"}, tc.options, []string{clip})...)
			concatCutEncode(t, ctx, tc.encoder, "-i", clip, "-ss", "0.6", "-c", "copy", cut)
			packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
			if err != nil {
				t.Fatal(err)
			}
			if packets.BeforeStart == 0 || !packets.FirstIsKeyframe || packets.NoTimestamp != 0 {
				t.Fatalf("the cut was meant to start on a keyframe shown after others, got %+v: the case is not made", packets)
			}
			outputPath, log, err := concatRun(t, concatDir(t, cut, clip))
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			pictures := frameSums(t, ctx, clip)
			got, tick := concatVideoTimestamps(t, ctx, outputPath)
			if want := packets.Packets + len(pictures); len(got) != want {
				t.Errorf("%d video packets in the output, want %d", len(got), want)
			}
			for k := range got {
				if want := roundToTick(big.NewRat(int64(k), 50), tick); got[k].Cmp(want) != 0 {
					t.Fatalf("frame %d at %s s, want %s s", k, got[k].FloatString(6), want.FloatString(6))
				}
			}
			if sums := frameSums(t, ctx, outputPath); len(sums) < len(pictures) || !slices.Equal(sums[len(sums)-len(pictures):], pictures) {
				t.Errorf("the output does not end on the %d pictures of the clip", len(pictures))
			}
		})
	}
}

// concatAdvised returns the arguments of the two commands the refusal of a file that would come before the
// first one gives, ffmpeg's, its filter in double quotes, and ffprobe's.
func concatAdvised(t *testing.T, log string) (copying, listing string) {
	t.Helper()
	commands := regexp.MustCompile(`ffmpeg (-\S.* -bsf:v "\S+" out\.mkv), where T is the smallest of the times that ffprobe (.* in\.mkv) lists`).FindStringSubmatch(log)
	if commands == nil {
		t.Fatalf("the refusal gives no command:\n%s", log)
	}
	return commands[1], commands[2]
}

// concatEarliest returns the smallest of the times ffprobe listed.
func concatEarliest(times string) string {
	return strings.TrimRight(slices.MinFunc(strings.Fields(times), func(a, b string) int {
		first, _ := strconv.ParseFloat(strings.TrimRight(a, ","), 64)
		second, _ := strconv.ParseFloat(strings.TrimRight(b, ","), 64)
		return cmp.Compare(first, second)
	}), ",")
}

// concatBroughtTo0 checks that concat refuses a directory for the file named, which would come before the
// first one, then runs on each of its files the two commands the refusal gives, as it prints them, the
// double quotes its filter needs in a shell taken off, and leaves the copies in Matroska in place of the files.
// ffmpeg must say nothing: it warns of the decoding times it replaces, and of the pictures it moves.
func concatBroughtTo0(t *testing.T, ctx context.Context, dir, name, refusal string) {
	t.Helper()
	concatRefused(t, dir, "the concat demuxer places "+name+" by the start of its file")
	concatRefused(t, dir, refusal)
	_, log, _ := concatRun(t, dir)
	copying, listing := concatAdvised(t, log)
	files, err := filepath.Glob(filepath.Join(dir, "*.m[kp][v4]"))
	if err != nil {
		t.Fatal(err)
	}
	command := strings.Fields(strings.ReplaceAll(copying, `"`, ""))
	moved := filepath.Join(t.TempDir(), "out.mkv")
	for _, file := range files {
		probe := strings.Fields(listing)
		for i := range probe {
			probe[i] = strings.Replace(probe[i], "in.mkv", file, 1) // once split: a path may hold a space
		}
		times, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, probe...).Output()
		if err != nil {
			t.Fatal(err)
		}
		earliest := concatEarliest(string(times))
		args := slices.Clone(command)
		for i := range args {
			args[i] = strings.NewReplacer("in.mkv", file, "out.mkv", moved, "PTS-T/", "PTS-"+earliest+"/").Replace(args[i])
		}
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-v", "warning", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil || len(output) > 0 {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, output)
		}
		if err = os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(moved, strings.TrimSuffix(file, filepath.Ext(file))+".mkv"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestConcatCopiesOfOpenGOPs: 4 s of H.264 and HEVC of open GOPs, their video alone, cut on every keyframe
// by the segment muxer with their timestamps kept, some keyframes one to three frames apart: files of a
// few frames, which declare no start and are refused for it, and files starting on a keyframe with
// leading pictures. The copies the refusal's command makes of them merge into the clip, frame for frame.
// Seen failing with the copies brought to 0 by STARTPTS, refused for leading pictures without a timestamp.
func TestConcatCopiesOfOpenGOPs(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		encoder, refused string
		options          []string
	}{
		{"libx264", "seg_02.mkv", []string{"-g", "24", "-bf", "3", "-sc_threshold", "0", "-x264-params", "open-gop=1"}},
		{"libx265", "seg_04.mkv", []string{"-x265-params", "log-level=error:keyint=24:bframes=4:open-gop=1:scenecut=0:repeat-headers=1"}},
	} {
		t.Run(tc.encoder, func(t *testing.T) {
			source, segments := filepath.Join(t.TempDir(), "source.mkv"), t.TempDir()
			concatCutEncode(t, ctx, tc.encoder, slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "4",
				"-pix_fmt", "yuv420p", "-c:v", tc.encoder}, tc.options, []string{"-force_key_frames", "expr:eq(n,0)+eq(n,24)+eq(n,25)+eq(n,48)+eq(n,50)+eq(n,72)", source})...)
			concatCutEncode(t, ctx, "copy", "-i", source, "-c", "copy", "-f", "segment", "-segment_time", "0.001", filepath.Join(segments, "seg_%02d.mkv"))
			files, err := filepath.Glob(filepath.Join(segments, "*.mkv"))
			if err != nil {
				t.Fatal(err)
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
				t.Fatalf("%d segments, none with leading pictures: the case is not made", len(files))
			}
			concatBroughtTo0(t, ctx, segments, tc.refused, " ms before the first file")
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, source))
		})
	}
}

// TestConcatCodecsWithoutAMatroskaIdentifier merges the segments of 60 frames of codecs ffmpeg's Matroska
// muxer writes as V_MS/VFW/FOURCC, whose blocks hold the decoding time, and of FFV1, which has an
// identifier: each frame of the source, on its time rounded once to the millisecond, that of the rate
// Matroska declares at 60000/1001. With the lead of the decoding times rounded with the frame, the three
// codecs were refused at every rate but 25, whose 64 frames last whole milliseconds.
func TestConcatCodecsWithoutAMatroskaIdentifier(t *testing.T) {
	ctx := t.Context()
	for _, codec := range []struct{ encoder, pixelFormat string }{{"magicyuv", "yuv420p"}, {"png", "rgb24"}, {"huffyuv", "yuv422p"}, {"ffv1", "yuv420p"}} {
		for _, rate := range []struct{ source, declared string }{{"24", "24"}, {"24000/1001", "24000/1001"}, {"25", "25"},
			{"30000/1001", "30000/1001"}, {"60000/1001", "19001/317"}} {
			t.Run(codec.encoder+" at "+rate.source, func(t *testing.T) {
				source, segments := filepath.Join(t.TempDir(), "source.mkv"), t.TempDir()
				concatCutEncode(t, ctx, codec.encoder, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate="+rate.source, "-frames:v", "60",
					"-c:v", codec.encoder, "-pix_fmt", codec.pixelFormat, source)
				concatCutEncode(t, ctx, "copy", "-i", source, "-c", "copy", "-f", "segment", "-segment_frames", "13,30",
					"-reset_timestamps", "1", filepath.Join(segments, "seg_%02d.mkv"))
				outputPath, log, err := concatRun(t, segments)
				if err != nil {
					t.Fatalf("%s\n%s", err, log)
				}
				concatOnTheGrid(t, ctx, outputPath, rate.declared, frameSums(t, ctx, source))
			})
		}
	}
}

// TestConcatCopiesOfLateVideos runs the refusal's command on files whose second one's video starts 3 s
// after its audio, for codecs Matroska has an identifier for and codecs it has none for, with B-frames
// and without, in Matroska and MP4: the copies merge into the source, frame for frame. Decoding times a
// tick apart gave copies of the MagicYUV and PNG files with their pictures 1 ms apart or at one time,
// refused in their turn.
func TestConcatCopiesOfLateVideos(t *testing.T) {
	ctx := t.Context()
	const rate = "24000/1001"
	for _, tc := range []struct {
		name, encoder, container string
		options                  []string
	}{
		{"MagicYUV", "magicyuv", ".mkv", []string{"-pix_fmt", "yuv420p"}},
		{"PNG", "png", ".mkv", []string{"-pix_fmt", "rgb24"}},
		{"PNG in MP4", "png", ".mp4", []string{"-pix_fmt", "rgb24"}},
		{"FFV1", "ffv1", ".mkv", []string{"-pix_fmt", "yuv420p"}},
		{"H.264 without B-frames", "libx264", ".mkv", []string{"-pix_fmt", "yuv420p", "-bf", "0"}},
		{"H.264 with B-frames", "libx264", ".mkv", []string{"-pix_fmt", "yuv420p", "-bf", "3"}},
		{"H.264 with B-frames in MP4", "libx264", ".mp4", []string{"-pix_fmt", "yuv420p", "-bf", "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, segments := t.TempDir(), t.TempDir()
			source := filepath.Join(dir, "source"+tc.container)
			concatCutEncode(t, ctx, tc.encoder, slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=" + rate, "-frames:v", "72",
				"-c:v", tc.encoder}, tc.options, []string{"-force_key_frames", "expr:eq(n,24)+eq(n,48)", source})...)
			concatCutEncode(t, ctx, "copy", "-i", source, "-c", "copy", "-f", "segment", "-segment_frames", "24,48",
				"-reset_timestamps", "1", filepath.Join(dir, "cut%d"+tc.container))
			for i, late := range []string{"0", "3", "0"} {
				concatCutEncode(t, ctx, "copy", "-itsoffset", late, "-i", filepath.Join(dir, fmt.Sprintf("cut%d%s", i, tc.container)),
					"-f", "lavfi", "-t", "0.5", "-i", "sine=f=440", "-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "flac",
					filepath.Join(segments, fmt.Sprintf("s%d%s", i, tc.container)))
			}
			concatBroughtTo0(t, ctx, segments, "s1"+tc.container, " ms before the first file. Merge copies of the files instead")
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, rate, frameSums(t, ctx, source))
		})
	}
}

// TestConcatCopiesDeclareTheRate runs the refusal's command on the pieces of a clip, the second one's video
// starting some 100 s after its audio, and merges the copies into the clip, frame for frame:
//   - MP4 pieces of a clip copied from Matroska, their times rounded to the millisecond, whose average rates
//     differ from the one they declare. With no rate in the command the copies declared these averages, all
//     12500/417 at 30000/1001, merged at that rate, status 0, their pictures up to 2 ms off, or one each at
//     24 fps, refused.
//   - The same, starting half a frame off the grid. With the rate and no clock for the filter, which then
//     counts in frames, two pictures went to one frame.
//   - 16 B-frames at 1.5 fps, a picture shown 11 s before one decoded ahead of it. With decoding times 10 s
//     before the presentation ones ffmpeg moved pictures.
func TestConcatCopiesDeclareTheRate(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, size, rate, encoder, late string
		frames, each                    int
		rounded                         bool
		options                         []string
	}{
		{"H.264, one average rate", "96x64", "30000/1001", "libx264", "100", 300, 50, true, []string{"-bf", "3"}},
		{"PNG, average rates that differ", "96x64", "24", "png", "100", 300, 50, true, []string{"-pix_fmt", "rgb24"}},
		{"H.264, half a frame off the grid", "96x64", "24", "libx264", "100.021", 96, 48, true, []string{"-bf", "3"}},
		{"16 B-frames at 1.5 fps", "192x128", "3/2", "libx264", "100", 60, 20, false, []string{"-pix_fmt", "yuv420p", "-bf", "16", "-b_strategy", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, segments := t.TempDir(), t.TempDir()
			source := filepath.Join(dir, "source.mp4")
			encoded := source
			if tc.rounded {
				encoded = filepath.Join(dir, "source.mkv")
			}
			concatCutEncode(t, ctx, tc.encoder, slices.Concat([]string{"-f", "lavfi", "-i", "testsrc2=size=" + tc.size + ":rate=" + tc.rate, "-frames:v", strconv.Itoa(tc.frames),
				"-c:v", tc.encoder}, tc.options, []string{"-force_key_frames", fmt.Sprintf("expr:not(mod(n,%d))", tc.each), encoded})...)
			if tc.rounded {
				concatCutEncode(t, ctx, "copy", "-i", encoded, "-c", "copy", source)
			}
			var cuts []string
			for n := tc.each; n < tc.frames; n += tc.each {
				cuts = append(cuts, strconv.Itoa(n))
			}
			concatCutEncode(t, ctx, "copy", "-i", source, "-c", "copy", "-f", "segment", "-segment_frames", strings.Join(cuts, ","),
				"-reset_timestamps", "1", filepath.Join(dir, "cut%d.mp4"))
			for i := range len(cuts) + 1 {
				late := "0"
				if i == 1 {
					late = tc.late
				}
				concatCutEncode(t, ctx, "copy", "-itsoffset", late, "-i", filepath.Join(dir, fmt.Sprintf("cut%d.mp4", i)),
					"-f", "lavfi", "-t", "0.5", "-i", "sine=f=440", "-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "aac",
					filepath.Join(segments, fmt.Sprintf("s%d.mp4", i)))
			}
			concatBroughtTo0(t, ctx, segments, "s1.mp4", " ms before the first file. Merge copies of the files instead")
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, tc.rate, frameSums(t, ctx, source))
		})
	}
}

// TestConcatDeclaresTheRateOfItsFrames merges two short MP4 pieces, 50 and 92 frames, of a clip copied from
// Matroska, their times rounded to the millisecond: the output declares the rate its frames were placed at,
// as the merge of the same pieces in Matroska does, the original file given or not, and vmaf takes it against
// the source. It declared the average rate of the first piece (10000/417, 12500/417 and 25000/417), and vmaf
// refused it.
func TestConcatDeclaresTheRateOfItsFrames(t *testing.T) {
	ctx := t.Context()
	for rate, declared := range map[string]string{"24000/1001": "24000/1001", "30000/1001": "30000/1001", "60000/1001": "19001/317"} {
		t.Run(rate, func(t *testing.T) {
			dir := t.TempDir()
			source, copied := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "source.mp4")
			concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate="+rate, "-frames:v", "142", "-c:v", "libx264", "-pix_fmt", "yuv420p",
				"-bf", "3", "-force_key_frames", "expr:eq(n,50)", source)
			concatCutEncode(t, ctx, "copy", "-i", source, "-c", "copy", copied)
			for _, tc := range []struct {
				name, from, extension string
				args                  []string
			}{
				{"Matroska", source, "mkv", nil},
				{"MP4", copied, "mp4", nil},
				{"MP4, the original given", copied, "mp4", []string{"--" + originalFileFlagName, copied}},
			} {
				pieces := t.TempDir()
				concatCutEncode(t, ctx, "copy", "-i", tc.from, "-c", "copy", "-f", "segment", "-segment_frames", "50", "-reset_timestamps", "1",
					filepath.Join(pieces, "s%d."+tc.extension))
				outputPath, log, err := concatRun(t, pieces, tc.args...)
				if err != nil {
					t.Fatalf("%s: %s\n%s", tc.name, err, log)
				}
				stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: outputPath})
				if err != nil {
					t.Fatal(err)
				}
				if video := stats.VideoTrackSkippingCovers(); video == nil {
					t.Fatalf("%s: no video in the output", tc.name)
				} else if video.RFrameRate != declared || video.AvgFrameRate != declared {
					t.Errorf("%s: want %s declared, got %s, %s on average", tc.name, declared, video.RFrameRate, video.AvgFrameRate)
				}
				if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelFHD,
					Measures: ffmpeg.VMAFMeasures{Fidelity: true}, ReportDir: t.TempDir()}); err != nil {
					t.Skipf("libvmaf can not score with %s: %s", ffmpeg.VMAFModelFHD, err)
				}
				if log, err := runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), source, outputPath); err != nil {
					t.Errorf("%s: want the merge scored against its source, got %s\n%s", tc.name, err, log)
				}
			}
		})
	}
}

// TestConcatAdviceInAShell gives the two commands of the refusal to sh, as printed but for T, in a directory
// holding the file as in.mkv: the copies merge into the clip twice. Without its quotes, sh does not read the
// filter.
func TestConcatAdviceInAShell(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("sh not found: %s", err)
	}
	ctx := t.Context()
	clip, segments, copies := filepath.Join(t.TempDir(), "clip.mkv"), t.TempDir(), t.TempDir()
	concatCutEncode(t, ctx, "magicyuv", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=24", "-frames:v", "24", "-c:v", "magicyuv", "-pix_fmt", "yuv420p", clip)
	for i, late := range []string{"0", "3.021"} {
		concatCutEncode(t, ctx, "copy", "-itsoffset", late, "-i", clip, "-f", "lavfi", "-t", "0.5", "-i", "sine=f=440", "-map", "0:v", "-map", "1:a",
			"-c:v", "copy", "-c:a", "flac", filepath.Join(segments, fmt.Sprintf("s%d.mkv", i)))
	}
	_, log, _ := concatRun(t, segments)
	copying, listing := concatAdvised(t, log)
	run := func(dir, command string) string {
		cmd := exec.CommandContext(ctx, shell, "-c", command)
		cmd.Dir = dir
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %s", command, err)
		}
		return string(output)
	}
	for i := range 2 {
		dir := t.TempDir()
		if err = os.Rename(filepath.Join(segments, fmt.Sprintf("s%d.mkv", i)), filepath.Join(dir, "in.mkv")); err != nil {
			t.Fatal(err)
		}
		earliest := concatEarliest(run(dir, "ffprobe "+listing))
		run(dir, "ffmpeg "+strings.Replace(copying, "-T/", "-"+earliest+"/", 1))
		if err = os.Rename(filepath.Join(dir, "out.mkv"), filepath.Join(copies, fmt.Sprintf("s%d.mkv", i))); err != nil {
			t.Fatal(err)
		}
	}
	outputPath, log, err := concatRun(t, copies)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	pictures := frameSums(t, ctx, clip)
	concatOnTheGrid(t, ctx, outputPath, "24", append(slices.Clone(pictures), pictures...))
}

// TestConcatShortVideo runs concat for real on the segments of concatShortSegments with their AAC
// audio, of 24, then 1 to 6, then 48 and the rest of the frames: ffprobe gives the video of the
// short one the start of its file, where its first packet is presented 49 ms after it with two
// B-frames, 44 ms before it without. The output must hold the source's 144 frames, on the frame
// grid: each file placed from its start and that one, two frames come on one timestamp and a step
// lasts 84 ms.
func TestConcatShortVideo(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ bFrames, short int }{{2, 1}, {2, 2}, {2, 3}, {0, 1}, {0, 2}, {0, 6}} {
		t.Run(fmt.Sprintf("%d B-frames, %d frames", tc.bFrames, tc.short), func(t *testing.T) {
			source, segments := concatShortSegments(t, ctx, tc.short, tc.bFrames, false)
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
			concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, source))
		})
	}
}

// TestConcatVideoAloneWithoutStart runs concat for real on the segments of concatShortSegments
// holding their video alone, cut without -reset_timestamps, whose short one gets no start from
// ffprobe, nor does its file, which the concat demuxer has start at 0, 1.001 s or 1.084 s before
// its first frame: the output must hold the source's 144 frames, on the frame grid. With the gap
// left out, that segment comes 1.043 s late and the 24 first frames of the next one on one
// timestamp. With two B-frames the first segment starts 83 ms after 0 on its clock, and the short
// one would have to start 83 ms before it: refused, and the directory merged right once the
// refusal's command has gone over it.
func TestConcatVideoAloneWithoutStart(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ bFrames, short int }{{0, 1}, {0, 2}, {0, 6}, {2, 1}, {2, 2}, {2, 3}} {
		t.Run(fmt.Sprintf("%d B-frames, %d frames", tc.bFrames, tc.short), func(t *testing.T) {
			source, segments := concatShortSegments(t, ctx, tc.short, tc.bFrames, true)
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(segments, "seg_01.mkv")})
			if err != nil {
				t.Fatal(err)
			}
			if _, known := stats.VideoStartInFile(); known || len(stats.Streams) != 1 {
				t.Fatalf("the second segment was meant to hold its video alone and no start: %d streams, a start known: %t: the case is not made", len(stats.Streams), known)
			}
			if tc.bFrames > 0 {
				concatBroughtTo0(t, ctx, segments, "seg_01.mkv", " ms before the first file. Merge copies of the files instead")
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, source))
		})
	}
}

// TestConcatWhateverTheAudio runs concat for real on the segments the segment muxer cuts from 3 s of
// H.264 at 24000/1001, of 1, 1, 22 and 48 frames, each given an audio of its own starting before or
// after its video: a second file whose audio starts a frame before its video, as fragments of one
// frame cut with their audio have it, 1 ms more, 0.4 s before it, and 0.1 s after it. The output must
// hold the clip's 72 frames, on the frame grid, the same in the four directories: in the second one that
// file is put on the start of the first one, 1 ms late, and in the third it is refused, 358 ms before it,
// and merged once the refusal's command has gone over it.
func TestConcatWhateverTheAudio(t *testing.T) {
	ctx := t.Context()
	const rate = "24000/1001"
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	concatCutEncode(t, ctx, "libx264", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate, "-t", "3",
		"-c:v", "libx264", "-g", "200", "-bf", "2", "-x264-params", "scenecut=0", "-force_key_frames", "expr:eq(n,1)+eq(n,2)+eq(n,24)", clip)
	concatCutEncode(t, ctx, "libx264", "-i", clip, "-c", "copy", "-f", "segment", "-segment_frames", "1,2,24", "-reset_timestamps", "1", filepath.Join(dir, "v%d.mp4"))
	pictures := frameSums(t, ctx, clip)
	for _, tc := range []struct {
		name  string
		video float64 // the second file's video, in seconds after its audio
	}{{"a frame before", 1001. / 24000}, {"a frame and 1 ms before", 1001./24000 + 0.001}, {"0.4 s before", 0.4}, {"0.1 s after", -0.1}} {
		t.Run(tc.name, func(t *testing.T) {
			segments := t.TempDir()
			for i, video := range []float64{0, tc.video, 0.0223, 0} {
				args := []string{"-itsoffset", fmt.Sprintf("%.6f", max(video, 0)), "-i", filepath.Join(dir, fmt.Sprintf("v%d.mp4", i)),
					"-itsoffset", fmt.Sprintf("%.6f", max(-video, 0)), "-f", "lavfi", "-t", []string{"0.04", "0.04", "0.9", "2"}[i], "-i", "sine=f=440",
					"-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "flac", filepath.Join(segments, fmt.Sprintf("s%d.mkv", i))}
				concatCutEncode(t, ctx, "libx264", args...)
			}
			if tc.video == 0.4 {
				concatBroughtTo0(t, ctx, segments, "s1.mkv", "it would have to start 358.292 ms before the first file")
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, rate, pictures)
		})
	}
}

// TestFailedMergeLeftWhereItIsInspected runs the two merges of the commands for real on the
// segments of TestConcatRefusesPacketsWithoutTimestamp, which ffmpeg fails on after writing part of
// its output (exit status 234): the merge of encode, written in its working directory, which is
// left for inspection when the run fails, keeps what ffmpeg wrote; the concat command's, written at
// the user's path, leaves nothing there.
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
	if err = liveConcatDuration(ctx, work, output, files, concatPlacement{durations: durations, frames: 144, total: 6 * time.Second}, "24000/1001", 0, false); err == nil {
		t.Fatal("expected the merge to fail on a packet without a timestamp: the case is not made")
	}
	if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the concat command's merge: want nothing left at the output's path, got %v", statErr)
	}
}

// TestConcatHelpNamesItsRefusals: the help of concat names the refusals made on the timestamps of
// the files' video packets, as it names the others: a file after the first not starting on a
// keyframe, packets without a presentation timestamp, another time base, pictures not a frame apart
// and what makes them so, an MP4 file whose edit list hides packets after its last picture, one whose
// edit list holds several edits; a file that would start before the first one; and other codec headers.
func TestConcatHelpNamesItsRefusals(t *testing.T) {
	help := strings.Join(strings.Fields(concatCommand.Description), " ")
	for _, refusal := range []string{
		"a file after the first whose video does not start on a keyframe",
		"a file holding video packets without a presentation timestamp",
		"the time base its video counts its timestamps in",
		"a file whose pictures do not lie a frame apart",
		"a file missing a picture between two others",
		"a file holding pictures at one time or a tick apart",
		"a file of a variable frame rate",
		"an MP4 file cut with -ss before -i and -c copy within the last millisecond of a picture",
		"an MP4 file whose edit list hides video packets after its last picture",
		"an MP4 file whose edit list holds several edits",
		"a file whose video starts so long after its audio, or after 0, that it would have to start before the first file",
		"a file holding other codec headers than the first one",
	} {
		if !strings.Contains(help, refusal) {
			t.Errorf("the help of concat does not say %q", refusal)
		}
	}
}

// TestConcatMP4SeekCut runs concat for real on 6 s of 320x180 H.264 at 24000/1001 (two B-frames,
// b-pyramid off, a keyframe every 24 frames) remuxed whole to MP4 and on its cut by an input seek
// at 1.1 s (ffmpeg -ss 1.1 -i clip -c copy), in both orders. The mov demuxer starts the cut's video
// at 0, the start of its edit list and of its file, where its first presented packet in decode
// order is a P picture presented 26 ms after a B picture presented at 0. The output must be on the
// frame grid and hold the pictures of both, those the cut's edit list hides included (see
// concatOnTheGrid): with the cut's start taken from that packet the join comes with steps of 26 and
// 57 ms, frames 15.6 ms off.
func TestConcatMP4SeekCut(t *testing.T) {
	ctx := t.Context()
	whole, _, cuts := concatSeekCuts(t, ctx, false, "1.1")
	pictures := frameSums(t, ctx, whole)
	for _, tc := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"whole then cut", []string{whole, cuts[0]}, append(slices.Clone(pictures), pictures[24:]...)},
		{"cut then whole", []string{cuts[0], whole}, append(slices.Clone(pictures[24:]), pictures...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outputPath, log, err := concatRun(t, concatDir(t, tc.files...))
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, "24000/1001", tc.want)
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

// concatShortenedBy returns how much later than its place among its other pictures an MP4 file shows its
// first picture, to the microsecond: what its edit list takes off it. frame is the time of a frame.
func concatShortenedBy(t *testing.T, ctx context.Context, path string, frame time.Duration) time.Duration {
	t.Helper()
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	var tick, shown int64
	if _, err = fmt.Sscanf(count.TimeBase, "1/%d", &tick); err != nil {
		t.Fatalf("time base %q of %s", count.TimeBase, path)
	}
	sorted := slices.Sorted(slices.Values(count.Timestamps))
	if shown = int64(slices.Index(sorted, 0)); shown < 1 {
		t.Fatalf("%s was meant to show a picture at 0 after hidden ones, got %v: the case is not made", path, sorted[:min(len(sorted), 4)])
	}
	before := time.Duration(sorted[shown-1]) * time.Second / time.Duration(tick)
	return -before - frame
}

// TestConcatMP4CutInsideAPicture runs concat for real on the clip of concatSeekCuts remuxed whole to
// MP4 and its cuts inside a picture, first or second, every output on the frame grid and holding the
// pictures of both files:
//   - at 0.4 s, 24.6 ms into the picture it shows at 0, its next picture 17 ms after it, where the merge
//     ended with status 0, frames on one timestamp and steps of 83 ms;
//   - with AAC audio at 1.1 s, 15.58 ms taken off its first picture, with that clip delayed by 0.1 s
//     against its audio, where the merge ended with status 0, frames 15.8 and 16.2 ms off the grid;
//   - at 1.0836 s, 0.4 ms before the end of its first picture: refused naming the cut, first or
//     second, before anything is written, where that merge would put two frames on one timestamp.
//
// The mov demuxer of ffmpeg 9.0.2 hides the picture the edit list starts inside, where the one of its
// master build of 2026-12 shows the rest of it: the next one is then shown whole, and the third cut
// merges right too.
func TestConcatMP4CutInsideAPicture(t *testing.T) {
	ctx := t.Context()
	const frame = 1001 * time.Second / 24000
	whole, _, cuts := concatSeekCuts(t, ctx, false, "0.4")
	// cut from the MP4 file, whose clock tells 0.4 ms where the clip's milliseconds do not
	last := filepath.Join(filepath.Dir(whole), "cut_last.mp4")
	concatCutEncode(t, ctx, "libx264", "-ss", "1.0836", "-i", whole, "-c", "copy", last)
	audioWhole, late, audioCuts := concatSeekCuts(t, ctx, true, "1.1")
	for _, tc := range []struct {
		name       string
		whole, cut string
		pictures   []string      // the whole file's
		first      int           // the cut's first picture among them, hidden or not
		shortened  time.Duration // what the edit list takes off the cut's first shown picture
		refused    bool
	}{
		{"0.4 s", whole, cuts[0], frameSums(t, ctx, whole), 0, 25 * time.Millisecond, false},
		{"another gap", late, audioCuts[0], frameSums(t, ctx, audioWhole), 24, 16 * time.Millisecond, false},
		{"0.4 ms before the next picture", whole, last, frameSums(t, ctx, whole), 24, 41 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortened := concatShortenedBy(t, ctx, tc.cut, frame)
			inside := (shortened - tc.shortened).Abs() < 1500*time.Microsecond
			if !inside && shortened.Abs() > time.Millisecond {
				t.Fatalf("the edit list was meant to take %s or nothing off the first picture, got %s: the case is not made", tc.shortened, shortened)
			}
			if !inside {
				t.Log("this ffmpeg hides the picture the edit list starts inside")
			}
			if inside && tc.refused {
				concatRefused(t, concatDir(t, tc.whole, tc.cut), "the pictures of seg_02.mp4 do not lie a frame apart")
				concatRefused(t, concatDir(t, tc.cut, tc.whole), "the pictures of seg_01.mp4 do not lie a frame apart")
				return
			}
			for _, order := range []struct {
				name  string
				files []string
				want  []string
			}{
				{"cut second", []string{tc.whole, tc.cut}, append(slices.Clone(tc.pictures), tc.pictures[tc.first:]...)},
				{"cut first", []string{tc.cut, tc.whole}, append(slices.Clone(tc.pictures[tc.first:]), tc.pictures...)},
			} {
				outputPath, log, err := concatRun(t, concatDir(t, order.files...))
				if err != nil {
					t.Fatalf("%s: %s\n%s", order.name, err, log)
				}
				concatOnTheGrid(t, ctx, outputPath, "24000/1001", order.want)
			}
		})
	}
}

// TestConcatMP4SegmentsRoundedToTheMillisecond runs concat for real on MP4 segments ffmpeg's segment
// muxer cuts with AAC audio from 6 s of 320x180 H.264 (two B-frames, a keyframe every 25 frames)
// written to Matroska with its video alone, at 1/1000: their timestamps are the millisecond's, so
// their pictures are 41 or 42 ms apart at 24000/1001 and 33 or 34 ms at 30000/1001, and the first
// segment's video starts 23 ms after its file, the others' elsewhere. The merge holds the clip's
// pictures on the frame grid, each within half a millisecond of its exact time, as the clip has them:
// left as the demuxer places the files, the merge of these segments had frames up to 1.5 ms off it.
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
			files, err := filepath.Glob(filepath.Join(segments, "*.mp4"))
			if err != nil || len(files) < 2 {
				t.Fatalf("want segments, got %v (%v)", files, err)
			}
			gaps := map[time.Duration]bool{}
			for _, file := range files {
				stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: file})
				if err != nil {
					t.Fatal(err)
				}
				gap, known := stats.VideoStartInFile()
				gaps[gap] = known
			}
			if len(gaps) < 2 {
				t.Fatalf("the videos of the segments were meant to start at different times of their files, got %v: the case is not made", gaps)
			}
			outputPath, log, err := concatRun(t, segments)
			if err != nil {
				t.Fatalf("%s\n%s", err, log)
			}
			concatOnTheGrid(t, ctx, outputPath, rate, frameSums(t, ctx, clip))
			// the grid is where the clip has its frames
			got, _ := concatVideoTimestamps(t, ctx, outputPath)
			want, _ := concatVideoTimestamps(t, ctx, clip)
			for k := range min(len(got), len(want)) {
				if moved := new(big.Rat).Sub(new(big.Rat).Sub(got[k], got[0]), new(big.Rat).Sub(want[k], want[0])); moved.Sign() != 0 {
					t.Errorf("frame %d comes %s s from the clip's", k, moved.FloatString(6))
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

// TestConcatMP4CutOfOnePicture runs concat for real on the clip of concatCutClip without B-frames
// remuxed whole to MP4 and its cut by an input seek at 0.4 s holding 0.01 s (ffmpeg -ss 0.40 -t 0.01 -i
// clip -c copy), which presents one picture after 9 its edit list hides, that list starting 25 ms into
// it: merged between two copies of the clip, the output must hold the pictures of the three files, the
// 10 of the cut included, on the frame grid, where the merge ended with status 0, two frames on one
// timestamp and a step of 83 ms.
func TestConcatMP4CutOfOnePicture(t *testing.T) {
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
		concatRefused(t, concatDir(t, whole, cut, whole), "the pictures of seg_02.mp4 do not lie a frame apart")
		return
	}
	if count.Packets-count.Discarded != 1 || count.Packets != 10 || count.BeforeStart != 9 {
		t.Fatalf("the cut was meant to present one picture after 9 its edit list hides, got %+v: the case is not made", count)
	}
	outputPath, log, err := concatRun(t, concatDir(t, whole, cut, whole))
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	pictures := frameSums(t, ctx, clip)
	concatOnTheGrid(t, ctx, outputPath, "24000/1001", slices.Concat(pictures, pictures[:10], pictures))
}

// TestConcatRefusesAMissingPicture runs concat for real on files cut by -t from the clip of
// concatCutClip with two B-frames, each keeping a picture presented after one it leaves out, merged
// between two copies of the clip: the clip cut to Matroska by -t 0.05 (pictures at 0, 42 and 125
// ms), and to MP4 by -ss 0.459 -t 0.02 and by -ss 0.40 -t 0.01 (25 ms taken off its first picture,
// the next presented 59 ms after it, by ffmpeg's master build of 2026-12): each refused naming it
// and its two pictures too far apart, where each merge would end with status 0, two frames on one
// timestamp and a step of 83 ms. The first is refused last of its directory and alone too, its gap
// being the output's.
func TestConcatRefusesAMissingPicture(t *testing.T) {
	ctx := t.Context()
	clip, whole := concatCutClip(t, ctx, "2")
	dir := t.TempDir()
	const refusal = "the pictures of seg_%02d%s do not lie a frame apart: at 24000/1001 fps, a frame lasting 41.708 ms, they are up to "
	for _, tc := range []struct {
		name, whole string
		cut         []string
	}{
		{"matroska.mkv", clip, []string{"-t", "0.05", "-i", clip}},
		{"after-the-edit.mp4", whole, []string{"-ss", "0.459", "-t", "0.02", "-i", clip}},
		{"shortened.mp4", whole, []string{"-ss", "0.40", "-t", "0.01", "-i", clip}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cut := filepath.Join(dir, tc.name)
			concatCutEncode(t, ctx, "libx264", append(tc.cut, "-c", "copy", cut)...)
			concatRefused(t, concatDir(t, tc.whole, cut, tc.whole), fmt.Sprintf(refusal, 2, filepath.Ext(tc.name)))
			if tc.whole == clip {
				concatRefused(t, concatDir(t, clip, cut), "its pictures 2 and 3, in the order they are shown, being 83.000 ms apart")
				concatRefused(t, concatDir(t, cut), fmt.Sprintf(refusal, 1, ".mkv"))
			}
		})
	}
}
