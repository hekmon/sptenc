package ffmpeg

import (
	"bytes"
	"context"
	"fmt"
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

// testCutClip makes, in dir, 6 s of 320x180 testsrc2 at 23.976 fps in H.264 (a keyframe every 24
// frames, two B-frames) with AAC audio in Matroska, then its stream copy cut at 0.4 s with the
// packets before the first keyframe kept (-copyinkf), as a stream copy cut between two keyframes
// leaves them: its video starts on packets that decode to no frame. It returns the clip and the
// cut, skipping the test without ffmpeg, ffprobe or libx264.
func testCutClip(t *testing.T, ctx context.Context, dir string) (clip, cut string) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	clip, cut = filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "cut.mkv")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "6", "-c:v", "libx264", "-g", "24", "-keyint_min", "24", "-sc_threshold", "0", "-bf", "2", "-c:a", "aac", clip},
		{"-i", clip, "-ss", "0.4", "-map", "0", "-c", "copy", "-copyinkf", cut},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx264'")) {
				t.Skipf("ffmpeg has no libx264:\n%s", output)
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	return clip, cut
}

// TestFirstFrameTime reads the first frame of the clip of testCutClip, which starts on a keyframe,
// and of its cut: the clip's at the start of its video, the cut's on its first keyframe, 0.601 s,
// where ffprobe starts its video at its first packet, 0.184 s, a packet that decodes to no frame.
func TestFirstFrameTime(t *testing.T) {
	ctx := context.Background()
	clip, cut := testCutClip(t, ctx, t.TempDir())
	for _, tc := range []struct {
		path        string
		start, want time.Duration
	}{
		{clip, 0, 0},
		{cut, 183920 * time.Microsecond, 601 * time.Millisecond},
	} {
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.path})
		if err != nil {
			t.Fatal(err)
		}
		// On the clock of the file: 10 µs with ffmpeg's master build of 2026-12, the millisecond with 9.0.2.
		if start, err := strconv.ParseFloat(stats.VideoTrack().StartTime, 64); err != nil || math.Abs(start-tc.start.Seconds()) > 0.0005 {
			t.Fatalf("%s: want its video to start at %s, got %s", filepath.Base(tc.path), tc.start, stats.VideoTrack().StartTime)
		}
		var commands []string
		pts, known, err := FirstFrameTime(ctx, CountFramesConfig{Path: tc.path, Debug: func(msg string) { commands = append(commands, msg) }})
		if err != nil || !known || pts != tc.want {
			t.Errorf("%s: want its first frame at %s, got %s (%t, %v)", filepath.Base(tc.path), tc.want, pts, known, err)
		}
		if len(commands) != 1 || !strings.HasPrefix(commands[0], "Read the first frame with: ") || !strings.Contains(commands[0], " -frames:v 1 ") {
			t.Errorf("%s: want one command reading one frame, got %q", filepath.Base(tc.path), commands)
		}
	}
}

// TestStreamFirstFrameInFile holds the gap of a stream's first frame on literal probes: the time of
// the frame read, less the start of the file, where it was read; the start of the stream otherwise.
func TestStreamFirstFrameInFile(t *testing.T) {
	stats := func(fileStart, videoStart string, frame time.Duration, read bool) (FFProbeStats, *FFProbeBinaryStream) {
		video := &FFProbeBinaryStream{CodecType: "video", StartTime: videoStart}
		video.SetFirstFrameTime(frame, read)
		return FFProbeStats{Format: &FFProbeFormat{StartTime: fileStart}, Streams: []*FFProbeBinaryStream{video}}, video
	}
	for _, tc := range []struct {
		name                  string
		fileStart, videoStart string
		frame                 time.Duration
		read                  bool
		want                  time.Duration
		known                 bool
	}{
		{"first frame read", "0.026660", "0.183920", 601 * time.Millisecond, true, 574340 * time.Microsecond, true},
		{"first frame read, the file not starting at 0", "1.400000", "1.578589", 1995678 * time.Microsecond, true, 595678 * time.Microsecond, true},
		{"first frame not read", "0.026660", "0.183920", 0, false, 157260 * time.Microsecond, true},
		{"first frame read, the file without a start", "N/A", "0.183920", 601 * time.Millisecond, true, 0, false},
		{"first frame not read, the video without a start", "0.000000", "N/A", 0, false, 0, false},
		{"first frame read, the video without a start", "0.000000", "N/A", 601 * time.Millisecond, true, 601 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe, video := stats(tc.fileStart, tc.videoStart, tc.frame, tc.read)
			if gap, known := probe.StreamFirstFrameInFile(video); gap != tc.want || known != tc.known {
				t.Errorf("want %s (%t), got %s (%t)", tc.want, tc.known, gap, known)
			}
		})
	}
	if _, known := (&FFProbeStats{}).StreamFirstFrameInFile(nil); known {
		t.Error("no stream: want nothing known")
	}
}

// TestRemuxSwapVideoCutBeforeKeyframe remuxes for real onto the cut of testCutClip, in Matroska and
// in MPEG-TS, whose video starts on packets that decode to no frame: the frames of the output's
// video, decoded, are those of the original's, the start of the file taken off as the remux does,
// within the precision of the files' clocks, and its audio packets the original's. The new video
// holds the original's frames from 0, as the merged encodes do, or is the original's video copied
// with fewer of those packets, the remux command being given any file. Delayed from the first packet
// of each video, as RemuxVideoOffset was until then, the frames of the output came up to 417.54 ms
// early with the first new video (417.543 ms in MPEG-TS), and up to 125.21 ms early with the second
// (125.466 ms in MPEG-TS).
func TestRemuxSwapVideoCutBeforeKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, cutMKV := testCutClip(t, ctx, dir)
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	cutTS := filepath.Join(dir, "cut.ts")
	run("-i", cutMKV, "-map", "0", "-c", "copy", "-copyinkf", cutTS)
	// the time base of a stream, as a fraction of a second
	tick := func(path, stream string) *big.Rat {
		t.Helper()
		output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", stream,
			"-show_entries", "stream=time_base", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		timeBase, ok := new(big.Rat).SetString(strings.TrimRight(strings.TrimSpace(string(output)), ","))
		if !ok || timeBase.Sign() <= 0 {
			t.Fatalf("time base %q of %s", output, path)
		}
		return timeBase
	}
	// the presentation timestamps of the audio packets, in seconds, sorted
	audio := func(path string) []*big.Rat {
		t.Helper()
		timeBase := tick(path, "a:0")
		output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "a:0",
			"-show_entries", "packet=pts", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		var pts []*big.Rat
		for _, line := range strings.Fields(string(output)) {
			value, err := strconv.ParseInt(strings.TrimRight(line, ","), 10, 64)
			if err != nil {
				t.Fatalf("timestamp %q of %s: %s", line, path, err)
			}
			pts = append(pts, new(big.Rat).Mul(big.NewRat(value, 1), timeBase))
		}
		slices.SortFunc(pts, (*big.Rat).Cmp)
		return pts
	}
	// the presentation times of the frames decoded, as the file holds them, in seconds
	frames := func(path string) []*big.Rat {
		t.Helper()
		read, err := CountFrames(ctx, CountFramesConfig{Path: path, Timestamps: true})
		if err != nil {
			t.Fatalf("frames of %s: %s", path, err)
		}
		if read.NbWithoutPTS != 0 {
			t.Fatalf("%s: %d frames without a timestamp", path, read.NbWithoutPTS)
		}
		times := make([]*big.Rat, len(read.PTS))
		for i, pts := range read.PTS {
			times[i] = big.NewRat(pts.Microseconds(), 1_000_000)
		}
		return times
	}
	milliseconds := func(seconds *big.Rat) string {
		return new(big.Rat).Mul(seconds, big.NewRat(1000, 1)).FloatString(3)
	}
	for _, container := range []struct{ name, cut string }{{"Matroska", cutMKV}, {"MPEG-TS", cutTS}} {
		// the original's frames, from 0: video alone, as the merged encodes are
		fromZero := filepath.Join(dir, "fromzero_"+filepath.Base(container.cut)+".mkv")
		run("-i", container.cut, "-map", "0:V:0", "-vf", "setpts=PTS-STARTPTS", "-c:v", "ffv1", fromZero)
		// the original's video, copied without its first 3 packets: it starts on packets that
		// decode to no frame too, fewer of them
		fewer := filepath.Join(dir, "fewer_"+filepath.Base(container.cut)+".mkv")
		run("-i", container.cut, "-map", "0:V:0", "-c", "copy", "-copyinkf", "-bsf:v", `noise=drop=lt(n\,3)`, fewer)
		for _, newVideo := range []struct{ name, path string }{{"frames from 0", fromZero}, {"fewer packets before the keyframe", fewer}} {
			t.Run(container.name+", "+newVideo.name, func(t *testing.T) {
				stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: container.cut})
				if err != nil {
					t.Fatal(err)
				}
				fileStart, ok := new(big.Rat).SetString(stats.Format.StartTime)
				if !ok {
					t.Fatalf("file start %q", stats.Format.StartTime)
				}
				back := new(big.Rat).Neg(fileStart)
				output := filepath.Join(t.TempDir(), "output.mkv")
				if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: container.cut, NewVideoFile: newVideo.path, OutputFilePath: output}); err != nil {
					t.Fatalf("remux: %s", err)
				}
				// the audio: the packets a plain stream copy of the original's audio writes, which
				// ffmpeg brings to 0 by the start of the file as the remux does
				reference := filepath.Join(t.TempDir(), "audio.mkv")
				run("-i", container.cut, "-map", "0:a:0", "-c", "copy", reference)
				if want, got := audio(reference), audio(output); !slices.EqualFunc(got, want, func(a, b *big.Rat) bool { return a.Cmp(b) == 0 }) {
					t.Errorf("audio: %d packets from %s ms, want the %d of a stream copy, from %s ms", len(got), milliseconds(got[0]), len(want), milliseconds(want[0]))
				}
				// The video: the original's frames, moved by the start of its file. The frames
				// are those of the new video, whose timestamps are rounded to its tick (the
				// millisecond, Matroska's for video alone), each of them and its first one, which
				// the delay places: a whole tick at most between two; the delay is added in
				// microseconds and the sum rounded to the output's tick, and the decoded times are
				// rounded to the microsecond.
				tolerance := new(big.Rat).Add(tick(newVideo.path, "v:0"), new(big.Rat).Quo(tick(output, "v:0"), big.NewRat(2, 1)))
				tolerance.Add(tolerance, big.NewRat(1, 1_000_000))
				want, got := frames(container.cut), frames(output)
				if len(got) != len(want) {
					t.Fatalf("video: want %d frames, got %d", len(want), len(got))
				}
				var beyond int
				largest := new(big.Rat)
				for i := range got {
					distance := new(big.Rat).Sub(got[i], new(big.Rat).Add(want[i], back))
					distance.Abs(distance)
					if distance.Cmp(tolerance) > 0 {
						beyond++
					}
					if distance.Cmp(largest) > 0 {
						largest = distance
					}
				}
				if beyond > 0 {
					t.Errorf("video: first frame at %s ms, want %s ms; %d of %d frames further than %s ms from the original's, by %s ms at most",
						milliseconds(got[0]), milliseconds(new(big.Rat).Add(want[0], back)), beyond, len(got), milliseconds(tolerance), milliseconds(largest))
				}
			})
		}
	}
}

// TestFirstFrameTimeWithoutTimestamp: a frame without a timestamp among the frames the filters see
// leaves the time of the first frame unknown, whether it comes first or second: an ffmpeg standing
// in (fakeFFmpegOutput) prints the metadata filter's lines of two frames and the progress of two.
// Two frames with a timestamp give the first one's, the fake read as the frame counter reads ffmpeg.
func TestFirstFrameTimeWithoutTimestamp(t *testing.T) {
	const frame = "[Parsed_metadata_2 @ 0x1] [info] frame:%d    pts:%s pts_time:%s\n[Parsed_metadata_2 @ 0x1] [info] sptenc=1\n"
	timed := func(n int, microseconds int) string {
		return fmt.Sprintf(frame, n, strconv.Itoa(microseconds), strconv.FormatFloat(float64(microseconds)/1e6, 'f', -1, 64))
	}
	untimed := func(n int) string { return fmt.Sprintf(frame, n, "NOPTS", "NOPTS") }
	for _, tc := range []struct {
		name  string
		lines string
		known bool
	}{
		{"both timed", timed(0, 41708) + timed(1, 83417), true},
		{"the first without a timestamp", untimed(0) + timed(1, 83417), false},
		{"the second without a timestamp", timed(0, 41708) + untimed(1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			progress := filepath.Join(t.TempDir(), "progress")
			if err := os.WriteFile(progress, []byte("frame=2\nprogress=end\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			useFakeFFmpeg(t, fakeFFmpegOutput, progress)
			t.Setenv(fakeFFmpegStderrEnv, tc.lines)
			pts, known, err := FirstFrameTime(context.Background(), CountFramesConfig{Path: "clip.mkv"})
			if err != nil {
				t.Fatal(err)
			}
			if known != tc.known || (known && pts != 41708*time.Microsecond) {
				t.Errorf("want the first frame known %t (at 41.708 ms), got %t at %s", tc.known, known, pts)
			}
		})
	}
}

// TestRemuxSwapVideoFirstFrameUnread: a new video whose first frame can not be read (the clip of
// testCutClip copied without its keyframes, decoding to no frame) is remuxed placed from its first
// packet, and the run is told why on its runtime errors, once, naming the new video file.
func TestRemuxSwapVideoFirstFrameUnread(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip, _ := testCutClip(t, ctx, dir)
	noKey := filepath.Join(dir, "nokey.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip,
		"-map", "0:V:0", "-c", "copy", "-copyinkf", "-bsf:v", "noise=drop=key", noKey).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	var said []string
	output := filepath.Join(dir, "output.mkv")
	if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: clip, NewVideoFile: noKey, OutputFilePath: output,
		RuntimeError: func(err error) {
			if strings.Contains(err.Error(), "failed to read the first frame") {
				said = append(said, err.Error())
			}
		}}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	if len(said) != 1 || !strings.HasPrefix(said[0], "failed to read the first frame of the new video file, its video placed from its first packet: ") {
		t.Errorf("want one line saying the new video's first frame was not read, got %q", said)
	}
}

// TestVideoStartsOnKeyframe holds the flag of the first video packet on what a stream copy leaves:
// the clip of testCutClip starts on a keyframe and its cut does not; a libx265 stream with open GOPs
// copied from its second keyframe, a CRA picture followed by leading pictures presented before it,
// which a decoder starting there drops, starts on a keyframe, its first frame where ffprobe starts
// its video; and the same stream cut at 0.4 s with the packets before its next keyframe does not.
// The libx265 cases are skipped without libx265.
func TestVideoStartsOnKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip, cut := testCutClip(t, ctx, dir)
	starts := func(path string) bool {
		t.Helper()
		var commands []string
		onKeyframe, err := VideoStartsOnKeyframe(ctx, VideoStartsOnKeyframeConfig{Path: path, Debug: func(msg string) { commands = append(commands, msg) }})
		if err != nil {
			t.Fatalf("%s: %s", filepath.Base(path), err)
		}
		if len(commands) != 1 || !strings.HasPrefix(commands[0], "Read the first video packet with: ") || !strings.Contains(commands[0], " -read_intervals ") || !strings.Contains(commands[0], "%+#1") {
			t.Errorf("%s: want one command reading one packet, got %q", filepath.Base(path), commands)
		}
		return onKeyframe
	}
	if !starts(clip) {
		t.Error("the clip: want it starting on a keyframe")
	}
	if starts(cut) {
		t.Error("its cut between two keyframes: want it not starting on a keyframe")
	}
	t.Run("open GOP", func(t *testing.T) {
		hevc, cra, hevcCut := filepath.Join(dir, "hevc.mkv"), filepath.Join(dir, "cra.mkv"), filepath.Join(dir, "hevccut.mkv")
		for _, args := range [][]string{
			{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "6", "-c:v", "libx265",
				"-x265-params", "log-level=error:keyint=24:min-keyint=24:scenecut=0:open-gop=1", hevc},
			// the first 21 packets in decode order, the first GOP's: the copy starts on the CRA
			// picture of the second GOP, its leading pictures after it
			{"-i", hevc, "-map", "0:V:0", "-c", "copy", "-copyinkf", "-bsf:v", `noise=drop=lt(n\,21)`, cra},
			{"-i", hevc, "-ss", "0.4", "-map", "0:V:0", "-c", "copy", "-copyinkf", hevcCut},
		} {
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
				if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
					t.Skipf("ffmpeg has no libx265:\n%s", output)
				}
				t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
			}
		}
		packets, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0",
			"-show_entries", "packet=pts,flags", "-of", "csv=p=0", "-read_intervals", "%+#2", cra).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", cra, err)
		}
		var pts []int64
		for _, line := range strings.Fields(string(packets)) {
			value, err := strconv.ParseInt(strings.Split(line, ",")[0], 10, 64)
			if err != nil {
				t.Fatalf("packet %q of the CRA copy: %s", line, err)
			}
			pts = append(pts, value)
		}
		if len(pts) != 2 || pts[1] >= pts[0] {
			t.Fatalf("the CRA copy: want its second packet presented before its first, a leading picture, got %q", packets)
		}
		if !starts(cra) {
			t.Error("the CRA copy: want it starting on a keyframe")
		}
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: cra})
		if err != nil {
			t.Fatal(err)
		}
		first, known, err := FirstFrameTime(ctx, CountFramesConfig{Path: cra})
		if err != nil || !known {
			t.Fatalf("the CRA copy: first frame not read (%t, %v)", known, err)
		}
		if got, want := stats.VideoTrackSkippingCovers().StartTime, strconv.FormatFloat(first.Seconds(), 'f', 6, 64); got != want {
			t.Errorf("the CRA copy: want its video to start at its first frame, %s s, got %s s", want, got)
		}
		if starts(hevcCut) {
			t.Error("the libx265 cut between two keyframes: want it not starting on a keyframe")
		}
	})
}

// TestRemuxSwapVideoAVIBFrames remuxes onto an AVI original holding H.264 with two B-frames from a
// keyframe, and PCM audio: AVI records no presentation timestamp, so ffmpeg gives its first frame a
// time guessed from the reordering, 83.417 ms at 23.976 fps, where its video starts with its audio
// at 0, its first packet. The video of the output starts with its audio, as before the first frame
// was read; delayed from that guess, it started 83 ms late.
func TestRemuxSwapVideoAVIBFrames(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	original, newVideo, output := filepath.Join(dir, "original.avi"), filepath.Join(dir, "new.mkv"), filepath.Join(dir, "output.mkv")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "2", "-c:v", "libx264", "-bf", "2", "-c:a", "pcm_s16le", original},
		// its frames from 0, video alone, as the merged encodes are
		{"-i", original, "-map", "0:V:0", "-c:v", "ffv1", newVideo},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx264'")) {
				t.Skipf("ffmpeg has no libx264:\n%s", output)
			}
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	// the case: ffmpeg placing the first frame later than the first packet (83.417 ms with the
	// master build of 2026-12 and 9.0.2), which a read of the first frame would delay the video by
	if first, known, err := FirstFrameTime(ctx, CountFramesConfig{Path: original}); err != nil || !known || first <= time.Millisecond {
		t.Fatalf("the AVI original: want ffmpeg to place its first frame after its first packet, at 0, got %s (%t, %v)", first, known, err)
	}
	if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: output}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
	if err != nil {
		t.Fatal(err)
	}
	var video, audio float64
	for _, stream := range []struct {
		name  string
		value string
		into  *float64
	}{{"video", stats.VideoTrackSkippingCovers().StartTime, &video}, {"audio", stats.AudioTrack().StartTime, &audio}} {
		if *stream.into, err = strconv.ParseFloat(stream.value, 64); err != nil {
			t.Fatalf("the output's %s start %q: %s", stream.name, stream.value, err)
		}
	}
	if gap := (video - audio) * 1000; gap < -0.5 || gap > 0.5 {
		t.Errorf("want the output's video to start with its audio, as the original's does, got it %.3f ms after", gap)
	}
}

// TestVideoStartsOnKeyframeReadsTheVideo: the packet read is the first of the file's video, the
// first video stream that is not a cover (V:0), whatever the file lists before it. The cut of
// testCutClip, which does not start on a keyframe, with its audio listed first in Matroska, and in
// MP4 with a cover listed first (its udta box moved before its trak boxes): an audio packet and the
// cover's are flagged as keyframes, so reading the file's first stream, or its first video stream
// (v:0), would take either for the video.
func TestVideoStartsOnKeyframeReadsTheVideo(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, cut := testCutClip(t, ctx, dir)
	audioFirst, cutMP4, cover := filepath.Join(dir, "audiofirst.mkv"), filepath.Join(dir, "cut.mp4"), filepath.Join(dir, "cover.png")
	coverLast, coverFirst := filepath.Join(dir, "coverlast.mp4"), filepath.Join(dir, "coverfirst.mp4")
	for _, args := range [][]string{
		{"-i", cut, "-map", "0:a", "-map", "0:V", "-c", "copy", "-copyinkf", audioFirst},
		{"-i", cut, "-map", "0:V", "-map", "0:a", "-c", "copy", "-copyinkf", cutMP4},
		{"-f", "lavfi", "-i", "color=c=red:size=16x16", "-frames:v", "1", cover},
		// -copyinkf: a stream copy otherwise drops the packets before the first keyframe
		{"-i", cutMP4, "-i", cover, "-map", "0", "-map", "1", "-c", "copy", "-copyinkf", "-disposition:v:1", "attached_pic", coverLast},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	coverFirstMP4(t, ctx, coverLast, coverFirst)
	for _, tc := range []struct{ name, path, firstStream string }{
		{"audio listed first", audioFirst, "audio"},
		{"a cover listed first", coverFirst, "video"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.path})
			if err != nil {
				t.Fatal(err)
			}
			if first := stats.Streams[0]; first.CodecType != tc.firstStream || first == stats.VideoTrackSkippingCovers() {
				t.Fatalf("want a %s stream listed before the video, got %+v", tc.firstStream, first)
			}
			onKeyframe, err := VideoStartsOnKeyframe(ctx, VideoStartsOnKeyframeConfig{Path: tc.path})
			if err != nil {
				t.Fatal(err)
			}
			if onKeyframe {
				t.Error("want the video not starting on a keyframe, as the cut's does not")
			}
		})
	}
}

// TestRemuxSwapVideoKeyframeUnread: when the first video packet of the files can not be read (an
// ffprobe standing in, fakeFFprobeNoPacketFlags, failing on that call alone), the remux places each
// video from the start its probe gives and says so on its runtime errors, once per file, naming the file.
func TestRemuxSwapVideoKeyframeUnread(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip, cut := testCutClip(t, ctx, dir)
	useFakeFFprobe(t, fakeFFprobeNoPacketFlags)
	t.Setenv(fakeFFmpegStderrEnv, "no packet listed\n")
	var said []string
	output := filepath.Join(dir, "output.mkv")
	if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: cut, NewVideoFile: clip, OutputFilePath: output,
		RuntimeError: func(err error) { said = append(said, err.Error()) }}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	want := []string{
		"failed to read the first video packet of the original file, its video placed from the start its probe gives: ",
		"failed to read the first video packet of the new video file, its video placed from the start its probe gives: ",
	}
	if len(said) != len(want) {
		t.Fatalf("want %d runtime errors, got %q", len(want), said)
	}
	for i := range want {
		if !strings.HasPrefix(said[i], want[i]) || !strings.Contains(said[i], "no packet listed") {
			t.Errorf("runtime error %d: want %q and ffprobe's error, got %q", i+1, want[i], said[i])
		}
	}
}

// TestFirstFrameTimeMostlyUndecodable: the first frame of an MPEG-TS file whose video starts 12 s
// after its audio, on packets that decode to no frame: ffmpeg's probe not reaching that video, the
// parameter sets come with its first keyframe and every packet before it is a decoding error, more
// than the share of errors ffmpeg ends with status 69 over.
func TestFirstFrameTimeMostlyUndecodable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip, cut := testCutClip(t, ctx, dir)
	late := filepath.Join(dir, "late.ts")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-stream_loop", "3", "-i", clip,
		"-itsoffset", "12", "-i", cut, "-map", "1:v", "-map", "0:a", "-c", "copy", "-copyinkf", "-max_interleave_delta", "0", late).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	pts, known, err := FirstFrameTime(ctx, CountFramesConfig{Path: late})
	if err != nil || !known || pts < 12*time.Second {
		t.Errorf("want the time of its first keyframe, got %s (%t, %v)", pts, known, err)
	}
}
