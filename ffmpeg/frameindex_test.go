package ffmpeg

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// frameIndexClip writes 48 frames of testsrc2 at rate with the encoder options given, joined in a
// file of the container name ends with to an audio starting at 0, FLAC, or AAC for an MPEG-TS file
// (which writes FLAC as a data stream, its video then starting the file), the video starting
// offset seconds after it (-itsoffset: the video's timestamps are the shifted frames as the
// container rounds them).
func frameIndexClip(t *testing.T, ctx context.Context, dir, name, rate, offset string, video ...string) string {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	frames := filepath.Join(dir, name+"_video.mkv")
	run(append(append([]string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=" + rate, "-frames:v", "48"}, video...), frames)...)
	audio := filepath.Join(dir, name+"_audio.mka")
	codec := "flac"
	if strings.HasSuffix(name, ".ts") {
		codec = "aac"
	}
	run("-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "2.1", "-c:a", codec, audio)
	path := filepath.Join(dir, name)
	run("-itsoffset", offset, "-i", frames, "-i", audio, "-map", "0:v", "-map", "1:a", "-c", "copy", path)
	return path
}

// videoTimes returns the presentation times of the video packets of a file, in seconds, sorted.
func videoTimes(t *testing.T, path string) (times []float64) {
	t.Helper()
	output, err := exec.Command(FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries",
		"packet=pts_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %s", path, err)
	}
	for _, line := range strings.Fields(string(output)) {
		time, err := strconv.ParseFloat(strings.TrimSuffix(line, ","), 64)
		if err != nil {
			t.Fatalf("%s: unreadable time %q", path, line)
		}
		times = append(times, time)
	}
	slices.Sort(times)
	return
}

// videoAfterAudio returns how long after the first audio stream of path its first video stream
// starts, in seconds (ffprobe's start_time of each).
func videoAfterAudio(t *testing.T, path string) float64 {
	t.Helper()
	start := func(stream string) float64 {
		output, err := exec.Command(FFProbeBinary, "-v", "error", "-select_streams", stream, "-show_entries",
			"stream=start_time", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		// ffprobe 9.0.2 lists the stream again under the program of an MPEG-TS file
		fields := strings.Fields(string(output))
		if len(fields) == 0 {
			t.Fatalf("%s: no start time of its %s stream", path, stream)
		}
		time, err := strconv.ParseFloat(strings.TrimSuffix(fields[0], ","), 64)
		if err != nil {
			t.Fatalf("%s: no start time of its %s stream (%q)", path, stream, output)
		}
		return time
	}
	return start("V:0") - start("a:0")
}

// checkOnGrid fails unless the video of path holds frames frames, each one frame after the previous
// at rate (frames per second), within the millisecond a Matroska file rounds them to.
func checkOnGrid(t *testing.T, path string, frames int, rate float64) {
	t.Helper()
	times := videoTimes(t, path)
	if len(times) != frames {
		t.Fatalf("%s: %d video packets, want %d", filepath.Base(path), len(times), frames)
	}
	var off []string
	for i := 1; i < len(times); i++ {
		if d := times[i] - times[i-1]; math.Abs(d-1/rate) > 0.001+1e-9 {
			off = append(off, fmt.Sprintf("%.3f→%.3f", times[i-1], times[i]))
		}
	}
	if len(off) > 0 {
		t.Errorf("%s: %d of %d frames are not a frame after the previous one (within 1 ms): %v",
			filepath.Base(path), len(off), len(times)-1, off[:min(6, len(off))])
	}
}

// TestFrameIndexTimestamps checks that the master and the encoders number the frames of their
// input by their index (see frameIndexTimestamps).
//
// Off the grid: a video starting 20.83 ms, half a frame, after its audio in Matroska, its frames at
// 21, 63, 104, 146 ms... Numbered by their timestamps, a third of them shared a tick with their
// neighbour in the master (42, 83, 83, 167, 208, 208...), with ffmpeg 9.0.2 and its master build of
// 2026-12 alike, and the encoders did the same on such an input. Each of the master file, the master
// cut into its segments and the encode of every encoder of the list that runs on this machine (an
// FFV1 input, and an HEVC one, which hevc_nvenc and av1_nvenc decode with NVDEC) must hold its
// frames one frame apart.
//
// On the grid: the master must be the one it was, packet for packet: the master's arguments without
// the filter, on Matroska files whose video starts with its audio and 123 ms after it, an MPEG-TS
// file whose video starts 21.3 ms (0.51 frame) after its AAC audio, MPEG-2 video, and MP4 files at
// 24000/1001 and 60000/1001, MPEG-4 part 2, all three holding B-frames. Each source must start its
// video as late after its audio as it was made to. The video of the MPEG-TS file reaches the filter
// at 0 all the same: ffmpeg moves the start of an input whose format allows timestamp
// discontinuities to that of the streams it maps (its verbose log: "Correcting start time of Input
// #0 by 21333 us" for this one, with 9.0.2 and the master build of 2026-12), the video alone here; it is the Matroska file
// whose video starts 123 ms after its audio that brings a first timestamp other than 0 to it.
func TestFrameIndexTimestamps(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	t.Run("off the grid", func(t *testing.T) {
		dir := t.TempDir()
		source := frameIndexClip(t, ctx, dir, "off.mkv", "24", "0.0208333", "-c:v", "ffv1")
		if times := videoTimes(t, source); len(times) != 48 || math.Abs(times[0]-0.021) > 1e-9 || math.Abs(times[2]-0.104) > 1e-9 {
			t.Fatalf("expected the source's frames at 0.021, 0.063, 0.104 s..., got %v", times[:min(3, len(times))])
		}
		master := filepath.Join(dir, "master.mkv")
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master}); err != nil {
			t.Fatalf("master: %s", err)
		}
		checkOnGrid(t, master, 48, 24)
		segments := filepath.Join(dir, "segments")
		if err := os.Mkdir(segments, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, SegmentsDir: segments,
			ScenesFrames: []int{17, 30}}); err != nil {
			t.Fatalf("master cut into its segments: %s", err)
		}
		for i, frames := range []int{17, 13, 18} {
			checkOnGrid(t, filepath.Join(segments, fmt.Sprintf(SegmentOutputFormat, i)), frames, 24)
		}
		var hevc string // an HEVC input, which hevc_nvenc and av1_nvenc decode with NVDEC
		if encoders.Has(string(HEVCEncoderLibx265)) {
			hevc = frameIndexClip(t, ctx, dir, "off_hevc.mkv", "24", "0.0208333",
				"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=error:bframes=2")
		}
		for _, tc := range []struct {
			encoder string
			encode  func(input, output string, fromZero bool) error
		}{
			{string(HEVCEncoderLibx265), func(input, output string, fromZero bool) error {
				return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Output: output,
					Preset: Libx265PresetUltrafast, Quantization: 30, FromZero: fromZero})
			}},
			{string(AV1EncoderSVTAV1), func(input, output string, fromZero bool) error {
				return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, Output: output, Preset: 12, Quantization: 40,
					FromZero: fromZero})
			}},
			{string(HEVCEncoderNVEnc), func(input, output string, fromZero bool) error {
				return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Output: output, Quantization: 30,
					FromZero: fromZero})
			}},
			{string(AV1EncoderNVEnc), func(input, output string, fromZero bool) error {
				return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Quantization: 40,
					FromZero: fromZero})
			}},
		} {
			t.Run(tc.encoder, func(t *testing.T) {
				if !encoders.Has(tc.encoder) {
					t.Skipf("%s not available", tc.encoder)
				}
				// whether the machine encodes with it, asked of ffmpeg alone: an error of the
				// function tested fails the test
				if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin",
					"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "1", "-c:v", tc.encoder,
					"-f", "null", "-").CombinedOutput(); err != nil {
					t.Skipf("%s does not encode on this machine: %s\n%s", tc.encoder, err, output)
				}
				for _, input := range []string{source, hevc} {
					if input == "" {
						continue
					}
					// the first frame, at 21 ms, rounds to the tick of 42 ms; from zero, it is at 0
					for _, start := range []struct {
						fromZero bool
						first    float64
					}{{false, 0.042}, {true, 0}} {
						output := filepath.Join(dir, fmt.Sprintf("%s_%t_%s", tc.encoder, start.fromZero, filepath.Base(input)))
						if err := tc.encode(input, output, start.fromZero); err != nil {
							t.Fatalf("%s: %s", tc.encoder, err)
						}
						checkOnGrid(t, output, 48, 24)
						if first := videoTimes(t, output)[0]; math.Abs(first-start.first) > 1e-9 {
							t.Errorf("%s: the first frame at %.3f s, want %.3f s (FromZero %t)", filepath.Base(output), first, start.first, start.fromZero)
						}
					}
				}
			})
		}
	})
	t.Run("on the grid", func(t *testing.T) {
		dir := t.TempDir()
		mpeg4 := []string{"-c:v", "mpeg4", "-bf", "2", "-q:v", "5"}
		for _, tc := range []struct {
			source string
			rate   float64
			gap    float64 // how long after its audio the video starts, in seconds
		}{
			{frameIndexClip(t, ctx, dir, "start.mkv", "24", "0", "-c:v", "ffv1"), 24, 0},
			{frameIndexClip(t, ctx, dir, "gap.mkv", "24", "0.123", "-c:v", "ffv1"), 24, 0.123},
			// the video 21.3 ms after its audio, the priming of the AAC encoder (1024 samples at
			// 48 kHz): 0.51 frame
			{frameIndexClip(t, ctx, dir, "gap.ts", "24", "0", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "5"), 24, 1024.0 / 48000},
			{frameIndexClip(t, ctx, dir, "ntsc.mp4", "24000/1001", "0", mpeg4...), 24000.0 / 1001, 0},
			{frameIndexClip(t, ctx, dir, "ntsc60.mp4", "60000/1001", "0", mpeg4...), 60000.0 / 1001, 0},
		} {
			source := tc.source
			t.Run(filepath.Base(source), func(t *testing.T) {
				if gap := videoAfterAudio(t, source); math.Abs(gap-tc.gap) > 0.001+1e-9 {
					t.Fatalf("the video starts %.4f s after the audio, want %.4f s", gap, tc.gap)
				}
				master := filepath.Join(dir, "master_"+filepath.Base(source)+".mkv")
				if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master}); err != nil {
					t.Fatalf("master: %s", err)
				}
				// the master's arguments before frameIndexTimestamps
				reference := filepath.Join(dir, "reference_"+filepath.Base(source)+".mkv")
				if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-y", "-i", source,
					"-map", "0:V:0", "-c:v", "ffv1", "-g", "1", "-pix_fmt", masterPixelFormat, "-fps_mode", "passthrough",
					reference).CombinedOutput(); err != nil {
					t.Fatalf("reference master: %s\n%s", err, output)
				}
				if got, want := probePackets(t, master), probePackets(t, reference); !slices.Equal(got, want) {
					t.Errorf("the master differs from the one numbered by the timestamps:\n got %d packets, first %v\nwant %d packets, first %v",
						len(got), got[:min(3, len(got))], len(want), want[:min(3, len(want))])
				}
				checkOnGrid(t, master, 48, tc.rate)
			})
		}
	})
}
