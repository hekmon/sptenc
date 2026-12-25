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
// file of the container name ends with to a FLAC audio starting at 0, the video starting offset
// seconds after it (-itsoffset: the video's timestamps are the shifted frames as the container
// rounds them).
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
	run("-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "2.1", "-c:a", "flac", audio)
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
// file whose video starts after its audio, MPEG-2 video, and MP4 files at 24000/1001 and 60000/1001,
// MPEG-4 part 2, all three holding B-frames.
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
			encode  func(input, output string) error
		}{
			{string(HEVCEncoderLibx265), func(input, output string) error {
				return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Output: output,
					Preset: Libx265PresetUltrafast, Quantization: 30})
			}},
			{string(AV1EncoderSVTAV1), func(input, output string) error {
				return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, Output: output, Preset: 12, Quantization: 40})
			}},
			{string(HEVCEncoderNVEnc), func(input, output string) error {
				return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Output: output, Quantization: 30})
			}},
			{string(AV1EncoderNVEnc), func(input, output string) error {
				return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Quantization: 40})
			}},
		} {
			t.Run(tc.encoder, func(t *testing.T) {
				if !encoders.Has(tc.encoder) {
					t.Skipf("%s not available", tc.encoder)
				}
				for _, input := range []string{source, hevc} {
					if input == "" {
						continue
					}
					output := filepath.Join(dir, tc.encoder+"_"+filepath.Base(input))
					if err := tc.encode(input, output); err != nil {
						if strings.Contains(tc.encoder, "nvenc") {
							t.Skipf("%s does not encode on this machine: %s", tc.encoder, err)
						}
						t.Fatalf("%s: %s", tc.encoder, err)
					}
					checkOnGrid(t, output, 48, 24)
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
		}{
			{frameIndexClip(t, ctx, dir, "start.mkv", "24", "0", "-c:v", "ffv1"), 24},
			{frameIndexClip(t, ctx, dir, "gap.mkv", "24", "0.123", "-c:v", "ffv1"), 24},
			{frameIndexClip(t, ctx, dir, "gap.ts", "24", "0.0213", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "5"), 24},
			{frameIndexClip(t, ctx, dir, "ntsc.mp4", "24000/1001", "0", mpeg4...), 24000.0 / 1001},
			{frameIndexClip(t, ctx, dir, "ntsc60.mp4", "60000/1001", "0", mpeg4...), 60000.0 / 1001},
		} {
			source := tc.source
			t.Run(filepath.Base(source), func(t *testing.T) {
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
