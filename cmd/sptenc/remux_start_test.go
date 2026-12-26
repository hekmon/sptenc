package main

import (
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// startTimes returns the times ffprobe gives the pictures of the video of a file (stream V:0, entry
// frame=best_effort_timestamp_time) or the packets of another stream (packet=pts_time), in seconds,
// sorted.
func startTimes(t *testing.T, path, stream, entry string) (times []float64) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFProbeBinary, "-v", "quiet", "-select_streams", stream, "-show_entries", entry, "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %s", path, err)
	}
	for line := range strings.Lines(string(output)) {
		value, _, _ := strings.Cut(strings.TrimSpace(line), ",") // a picture's line can hold its side data after its time
		if seconds, err := strconv.ParseFloat(value, 64); err == nil {
			times = append(times, seconds)
		}
	}
	slices.Sort(times)
	return
}

// TestEncodeMPEGTSVideoFirst runs encode for real (libx265) on an MPEG-TS source whose audio starts
// half a second after its video, and on a pre-split directory of its pictures given that file as
// --original-file: every frame of the output is within a millisecond of where the source shows it
// against its audio. ffmpeg, given the original without its video, counted it from its audio, and
// both outputs had their video 494.667 ms late, the run ending with status 0.
func TestEncodeMPEGTSVideoFirst(t *testing.T) {
	encodeTools(t)
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	source := filepath.Join(dir, "source.ts")
	run("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24000/1001", "-itsoffset", "0.5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "2", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "4", "-c:a", "ac3", source)
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: source})
	if err != nil {
		t.Fatal(err)
	}
	if gap, known := stats.StreamStartInFile(stats.AudioTrack()); !known || gap.Seconds() < 0.4 {
		t.Fatalf("the audio was meant to start half a second after the video, got %s (known: %t): the case is not made", gap, known)
	}
	check := func(t *testing.T, output, log string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("encode: %s\n%s", err, log)
		}
		const frames, packets = "frame=best_effort_timestamp_time", "packet=pts_time"
		shown, got := startTimes(t, source, "V:0", frames), startTimes(t, output, "V:0", frames)
		was, is := startTimes(t, source, "a:0", packets), startTimes(t, output, "a:0", packets)
		if len(shown) == 0 || len(got) != len(shown) || len(was) == 0 || len(is) != len(was) {
			t.Fatalf("%d frames and %d audio packets in the output, %d and %d in the source", len(got), len(is), len(shown), len(was))
		}
		var largest float64
		for k := range shown {
			if off := (got[k] - is[0]) - (shown[k] - was[0]); math.Abs(off) > math.Abs(largest) {
				largest = off
			}
		}
		if math.Abs(largest) > 0.001+2e-6 { // the four times are each rounded to a microsecond
			t.Errorf("a frame comes %.3f ms from where the source shows it against its audio", 1000*largest)
		}
	}
	t.Run("file", func(t *testing.T) {
		work := t.TempDir()
		output := filepath.Join(work, "output.mkv")
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, work, source, output)
		check(t, output, log, err)
	})
	t.Run("pre-split directory", func(t *testing.T) {
		segments := t.TempDir()
		run("-i", source, "-map", "0:v", "-c:v", "ffv1", "-pix_fmt", "yuv420p", "-f", "segment", "-segment_frames", "24", "-reset_timestamps", "1",
			filepath.Join(segments, "seg_%02d.mkv"))
		log, work, err := runPreSplit(t, source, segments)
		check(t, filepath.Join(work, "output.mkv"), log, err)
	})
}
