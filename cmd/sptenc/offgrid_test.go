package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// offGridFFmpeg runs ffmpeg with the arguments given, failing the test on an error.
func offGridFFmpeg(t *testing.T, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary,
		append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
}

// offGridJoin writes into path the video of video joined to a FLAC audio of seconds starting at 0,
// the video starting offset seconds after it (-itsoffset: its timestamps are the shifted frames as
// Matroska rounds them, to the millisecond).
func offGridJoin(t *testing.T, video, path, offset string, seconds float64) {
	t.Helper()
	audio := path + ".audio.mka"
	offGridFFmpeg(t, "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", strconv.FormatFloat(seconds, 'f', -1, 64),
		"-c:a", "flac", audio)
	offGridFFmpeg(t, "-itsoffset", offset, "-i", video, "-i", audio, "-map", "0:v", "-map", "1:a", "-c", "copy", path)
}

// videoPacketTimes returns the presentation times of the video packets of a file, in seconds,
// sorted.
func videoPacketTimes(t *testing.T, path string) (times []float64) {
	t.Helper()
	for _, line := range probeLines(t, path, "-select_streams", "V:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0") {
		time, err := strconv.ParseFloat(line, 64)
		if err != nil {
			t.Fatalf("%s: unreadable time %q", path, line)
		}
		times = append(times, time)
	}
	slices.Sort(times)
	return
}

// checkSourceTimes fails unless the video of output holds the frames of source's, each within a
// millisecond of the source's (the times are in seconds: the two files need not share a time base).
func checkSourceTimes(t *testing.T, source, output string) {
	t.Helper()
	want, got := videoPacketTimes(t, source), videoPacketTimes(t, output)
	if len(got) != len(want) {
		t.Fatalf("the output holds %d video packets, the source %d", len(got), len(want))
	}
	var off []string
	for i := range want {
		if math.Abs(got[i]-want[i]) > 0.001+1e-9 {
			off = append(off, fmt.Sprintf("frame %d at %.5f s, the source's at %.5f s", i, got[i], want[i]))
		}
	}
	if len(off) > 0 {
		t.Errorf("%d of %d frames of the output are more than 1 ms from the source's: %v", len(off), len(want), off[:min(6, len(off))])
	}
}

// TestEncodeOffGridSource runs encode for real with libx265, the network replaced by
// brightnessScorer, on a source whose video starts half a frame (20.83 ms at 24 fps) after its
// audio in Matroska, its frames at 21, 63, 104, 146 ms..., given as a file and as a pre-split
// directory of three segments each holding such a video and its audio. Numbered by their timestamps
// at the frame rate, a third of those frames shared a tick with a neighbour in the master and in
// the encodes, the output holding 32 timestamps shared by two frames, status 0. Every frame of the
// output must be within a millisecond of the source's (see ffmpeg.frameIndexTimestamps).
func TestEncodeOffGridSource(t *testing.T) {
	clip := cutsClip(t, 48, map[int]byte{15: 255, 31: 230})
	encodeTools(t)
	dir := t.TempDir()
	t.Run("file", func(t *testing.T) {
		source := filepath.Join(dir, "off.mkv")
		offGridJoin(t, clip, source, "0.0208333", 2.1)
		if times := videoPacketTimes(t, source); len(times) != 48 || math.Abs(times[1]-0.063) > 1e-9 {
			t.Fatalf("expected the source's frames at 0.021, 0.063 s..., got %v", times[:min(2, len(times))])
		}
		output, workingDir := encodeClip(t, source)
		if got := segmentsFrames(t, workingDir); !slices.Equal(got, []int{16, 16, 16}) {
			t.Fatalf("expected segments of [16 16 16] frames, got %v", got)
		}
		checkSourceTimes(t, source, output)
	})
	t.Run("pre-split directory", func(t *testing.T) {
		segments := filepath.Join(dir, "segments")
		if err := os.Mkdir(segments, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, frames := range [][2]int{{0, 16}, {16, 32}, {32, 48}} {
			video := filepath.Join(dir, fmt.Sprintf("video_%d.mkv", i))
			offGridFFmpeg(t, "-i", clip, "-vf", fmt.Sprintf("trim=start_frame=%d:end_frame=%d,setpts=PTS-STARTPTS", frames[0], frames[1]),
				"-c:v", "ffv1", video)
			offGridJoin(t, video, filepath.Join(segments, fmt.Sprintf("seg_%d.mkv", i)), "0.0208333", 0.7)
		}
		// the original: the clip with its audio, the video starting with it
		original := filepath.Join(dir, "original.mkv")
		offGridJoin(t, clip, original, "0", 2.1)
		output, _ := encodeClip(t, segments, "--"+originalFileFlagName, original)
		checkSourceTimes(t, original, output)
	})
}

// TestEncodePreSplitOneFrameSegments runs encode for real on pre-split directories of segments of
// 1, 22, 1 and 24 frames, each holding its video and a FLAC audio, the video starting one frame
// (41.67 ms at 24 fps) or half a frame (20.83 ms) after it, with libx265 and hevc_nvenc. An encode
// of one frame numbered from the tick its frame rounds to held that frame at 42 ms with no decoding
// timestamp, and the concat demuxer, given no start for that file, placed it 42 ms late: the output
// held 2 timestamps shared by two frames and 46 of its 48 frames a frame from the original's, status
// 0. Every frame of the output must be within a millisecond of the original's (see
// pipeline.EncoderAdapter, which has the encodes numbered from 0).
func TestEncodePreSplitOneFrameSegments(t *testing.T) {
	clip := cutsClip(t, 48, nil)
	encodeTools(t)
	dir := t.TempDir()
	original := filepath.Join(dir, "original.mkv")
	offGridJoin(t, clip, original, "0", 2.1)
	videos := make([]string, 4)
	for i, frames := range [][2]int{{0, 1}, {1, 23}, {23, 24}, {24, 48}} {
		videos[i] = filepath.Join(dir, fmt.Sprintf("video_%d.mkv", i))
		offGridFFmpeg(t, "-i", clip, "-vf", fmt.Sprintf("trim=start_frame=%d:end_frame=%d,setpts=PTS-STARTPTS", frames[0], frames[1]),
			"-c:v", "ffv1", videos[i])
	}
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc} {
		t.Run(string(encoder), func(t *testing.T) {
			// whether the machine encodes with it, asked of ffmpeg alone and not of the code tested
			if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin",
				"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "1", "-c:v", string(encoder),
				"-f", "null", "-").CombinedOutput(); err != nil {
				t.Skipf("%s does not encode on this machine: %s\n%s", encoder, err, output)
			}
			for _, start := range []struct{ name, offset string }{{"one frame", "0.0416667"}, {"half a frame", "0.0208333"}} {
				t.Run(start.name, func(t *testing.T) {
					work := t.TempDir()
					segments := filepath.Join(work, "segments")
					if err := os.Mkdir(segments, 0o755); err != nil {
						t.Fatal(err)
					}
					for i, video := range videos {
						offGridJoin(t, video, filepath.Join(segments, fmt.Sprintf("seg_%d.mkv", i)), start.offset, 1.1)
					}
					output := filepath.Join(work, "output.mkv")
					log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "--"+debugFlagName, "encode",
						"--"+encoderFlagName, string(encoder), "--"+statsCacheDirFlagName, filepath.Join(work, "cache"),
						"--"+cacheProfileFlagName, "test", "--"+tmpDirFlagName, work, "--"+originalFileFlagName, original,
						segments, output)
					if err != nil {
						t.Fatalf("encode: %s\n%s", err, log)
					}
					checkSourceTimes(t, original, output)
				})
			}
		})
	}
}
