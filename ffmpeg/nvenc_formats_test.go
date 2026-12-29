package ffmpeg

import (
	"context"
	"encoding/binary"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// nvencClip is an input of the NVENC functions, its codec, its pixel format as ffprobe gives it and how
// the functions read it.
type nvencClip struct {
	name, encoder, pixFmt string
	args                  []string // of its encoder
	nvdec                 bool     // decoded by NVDEC
	uploaded              bool     // decoded in software and uploaded as it is
}

// nvencClips are the kinds of input told apart: decoded by NVDEC, decoded in software in a format
// scale_cuda takes, and in one it refuses, which made every encode of a directory of them fail.
var nvencClips = []nvencClip{
	{"8-bit H.264", "libx264", "yuv420p", nil, true, false},
	{"H.264 without chroma", "libx264", "gray", nil, false, false},           // described as yuvj420p
	{"10-bit H.264 without chroma", "libx264", "gray10le", nil, false, true}, // described as yuv420p10le
	{"10-bit HEVC", "libx265", "yuv420p10le", nil, true, false},
	{"12-bit HEVC", "libx265", "yuv420p12le", nil, true, false},
	{"gray HEVC", "libx265", "gray", nil, false, false},
	{"10-bit gray HEVC", "libx265", "gray10le", nil, false, false},
	{"monochrome AV1", "libaom-av1", "gray", []string{"-cpu-used", "8", "-crf", "1"}, true, false},
	{"10-bit monochrome AV1", "libaom-av1", "gray10le", []string{"-cpu-used", "8", "-crf", "1"}, true, false},
	{"4:2:2 AV1", "libaom-av1", "yuv422p", []string{"-cpu-used", "8", "-crf", "1"}, false, true},
	{"4:2:2 VP9", "libvpx-vp9", "yuv422p", []string{"-lossless", "1"}, false, true},
	{"MJPEG", "mjpeg", "yuvj420p", []string{"-q:v", "2"}, false, false},
	{"8-bit FFV1", "ffv1", "yuv420p", nil, false, true},
	{"10-bit FFV1", "ffv1", "yuv420p10le", nil, false, true},
	{"8-bit 4:2:2 FFV1", "ffv1", "yuv422p", nil, false, true},
	{"10-bit 4:2:2 FFV1", "ffv1", "yuv422p10le", nil, false, true},
	{"10-bit 4:4:4 FFV1", "ffv1", "yuv444p10le", nil, false, true},
	{"12-bit FFV1", "ffv1", "yuv420p12le", nil, false, false},
	{"12-bit 4:2:2 FFV1", "ffv1", "yuv422p12le", nil, false, false},
	{"gray FFV1", "ffv1", "gray", nil, false, false},
	{"10-bit gray FFV1", "ffv1", "gray10le", nil, false, false},
	{"12-bit gray FFV1", "ffv1", "gray12le", nil, false, false},
	{"gray FFV1 with alpha", "ffv1", "ya8", nil, false, false},
	{"FFV1 with alpha", "ffv1", "yuva420p", nil, false, false},
	{"10-bit FFV1 with alpha", "ffv1", "yuva420p10le", nil, false, false},
	{"10-bit 4:2:2 FFV1 with alpha", "ffv1", "yuva422p10le", nil, false, false},
}

// make writes frames frames of 320x192 of the clip in dir.
func (c nvencClip) make(t *testing.T, ctx context.Context, dir string, frames string) (path string) {
	t.Helper()
	path = filepath.Join(dir, "input.mkv")
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", frames, "-pix_fmt", c.pixFmt, "-c:v", c.encoder}
	hevcColorsFFmpeg(t, ctx, append(append(args, c.args...), path)...)
	return
}

// nvencFunctions are the two encodes at a QP, high enough in quality for the encode to be compared with
// its input.
func nvencFunctions(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) map[Encoder]func() error {
	return map[Encoder]func() error{
		HEVCEncoderNVEnc: func() error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP1, Quantization: 4, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
		},
		AV1EncoderNVEnc: func() error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP1, Quantization: 10, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
		},
	}
}

// TestNVEncFilterChain holds the decoder and the filters of the two NVENC functions for each kind of
// input, read from the command line their Debug callback gives: NVDEC and scale_cuda alone, the upload
// and scale_cuda for a format scale_cuda takes, the conversion then the upload for any other. The clips
// are made and probed for real, then ffmpeg is a path that does not exist (the command line is given
// before it starts): the test needs no GPU. Skipped without ffmpeg or ffprobe, and a case without the
// encoder of its clip.
func TestNVEncFilterChain(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, "ffv1")
	for _, clip := range nvencClips {
		t.Run(clip.name, func(t *testing.T) {
			hevcColorsEncoders(t, ctx, Encoder(clip.encoder))
			dir := t.TempDir()
			input := clip.make(t, ctx, dir, "2")
			ffmpegBinary := FFMPEGBinary
			t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
			FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
			want := ",format=p010le,hwupload"
			switch {
			case clip.nvdec:
				want = ",scale_cuda=format=p010le"
			case clip.uploaded:
				want = ",hwupload,scale_cuda=format=p010le"
			}
			want = shellescape.QuoteCommand([]string{"-vf", encodeTimestamps(true) + want, "-map"})
			var command string
			for name, encode := range nvencFunctions(ctx, input, filepath.Join(dir, "encode.mkv"), func(msg string) {
				if strings.HasPrefix(msg, "Encode with: ") {
					command = msg
				}
			}, nil) {
				command = ""
				if err := encode(); err == nil {
					t.Errorf("%s: want the start of %s failing, got no error", name, FFMPEGBinary)
				}
				if !strings.Contains(command, want) {
					t.Errorf("%s: want %s in\n%s", name, want, command)
				}
				if got := strings.Contains(command, "-hwaccel cuda -hwaccel_output_format cuda"); got != clip.nvdec {
					t.Errorf("%s: want the input decoded by NVDEC: %t, got %t in\n%s", name, clip.nvdec, got, command)
				}
			}
		})
	}
}

// TestNVEncEncodesEveryFormat encodes 12 frames of each kind of input with the two NVENC functions, and
// compares the decoded pictures with the input's, decoded in software and converted by ffmpeg to the
// format and the range the encode declares: the mean difference must stay under 3 codes of 1023 for the
// luma and 4 for the chroma, which two filters bring to 4:2:0 differently (up to 1.6 and 3.0 seen). Levels
// read in the wrong range are more than 30 away, the pictures NVDEC gives for H.264 without chroma more
// than 200. Gray decoded in software comes out in limited range, everything else in its input's. A
// chain giving scale_cuda every format fails the kinds it refuses. Skipped without ffmpeg or ffprobe,
// and where the encoder does not run.
func TestNVEncEncodesEveryFormat(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, "ffv1")
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	const frames, luma, frame = 12, 320 * 192, 320 * 192 * 3 / 2
	decode := func(path, filter string) (codes []uint16) {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
			"-fps_mode", "passthrough", "-vf", filter, "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatalf("failed to decode %s: %s", path, err)
		}
		for i := 0; i+1 < len(output); i += 2 {
			codes = append(codes, binary.LittleEndian.Uint16(output[i:]))
		}
		return
	}
	for _, encoder := range []Encoder{HEVCEncoderNVEnc, AV1EncoderNVEnc} {
		t.Run(string(encoder), func(t *testing.T) {
			hdrClipNeeds(t, encoders, "ffv1", string(encoder))
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=320x192:duration=0.1",
				"-c:v", string(encoder), "-f", "null", "-").CombinedOutput(); err != nil {
				t.Skipf("%s does not encode on this machine: %s\n%s", encoder, err, output)
			}
			for _, clip := range nvencClips {
				t.Run(clip.name, func(t *testing.T) {
					hevcColorsEncoders(t, ctx, Encoder(clip.encoder))
					dir := t.TempDir()
					input, output := clip.make(t, ctx, dir, "12"), filepath.Join(dir, "encode.mkv")
					if err := nvencFunctions(ctx, input, output, nil, func(err error) { t.Errorf("ffmpeg said: %s", err) })[encoder](); err != nil {
						t.Fatal(err)
					}
					in, out := probeVideo(t, ctx, input), probeVideo(t, ctx, output)
					wantRange := in.ColorRange
					if IsGray(in.PixFmt) && !clip.nvdec {
						wantRange = "tv"
					}
					if out.PixFmt != "yuv420p10le" || out.ColorRange != wantRange {
						t.Fatalf("the encode holds %s pictures declaring %q, want yuv420p10le and %q", out.PixFmt, out.ColorRange, wantRange)
					}
					if want, got := videoTimes(t, input), videoTimes(t, output); len(want) != frames || !slices.Equal(got, want) {
						t.Errorf("the encode holds %d frames at %v, its input %d at %v", len(got), got, len(want), want)
					}
					want, got := decode(input, "scale=out_range="+wantRange+",format=yuv420p10le"), decode(output, "format=yuv420p10le")
					if len(want) != frames*frame || len(got) != len(want) {
						t.Fatalf("%d samples decoded from the input, %d from its encode, want %d", len(want), len(got), frames*frame)
					}
					var lumaDifference, chromaDifference int
					for i, code := range got {
						difference := max(int(code), int(want[i])) - min(int(code), int(want[i]))
						if i%frame < luma {
							lumaDifference += difference
						} else {
							chromaDifference += difference
						}
					}
					lumaMean, chromaMean := float64(lumaDifference)/(frames*luma), float64(chromaDifference)/(frames*(frame-luma))
					t.Logf("mean difference: luma %.2f, chroma %.2f", lumaMean, chromaMean)
					if lumaMean >= 3 || chromaMean >= 4 {
						t.Errorf("the encode differs from its input by %.2f codes of 1023 in luma and %.2f in chroma on average, want under 3 and 4", lumaMean, chromaMean)
					}
				})
			}
		})
	}
}
