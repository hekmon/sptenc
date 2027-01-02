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

// uploadClip is an input of the functions uploading pictures to a GPU, NVENC's and VA-API's, its codec, its
// pixel format and how each reads it.
type uploadClip struct {
	name, encoder, pixFmt string
	args                  []string // of its encoder
	nvenc, vaapi          uploadPath
}

// uploadPath is how a function brings the pictures of an input to its encoder.
type uploadPath int

const (
	converted uploadPath = iota // decoded in software, converted to p010le, uploaded
	uploaded                    // decoded in software and uploaded as they are, converted on the GPU
	onGPU                       // decoded and converted on the GPU
)

// uploadClips are the kinds of input told apart: decoded by the GPU, decoded in software in a format it takes,
// and in one it does not. Those made every encode of a directory of them fail with NVENC; with VA-API, ffmpeg
// converted them to RGB by itself, and the encode declared its matrix. Given to VA-API's decoder, 10-bit, 4:2:2,
// 4:4:4 and lossless H.264, all-intra HEVC and 4:2:2 VP9 made every encode fail too. AV1 with a film grain is not given
// to that decoder, which draws another one.
var uploadClips = []uploadClip{
	{"8-bit H.264", "libx264", "yuv420p", nil, onGPU, onGPU},
	{"10-bit H.264", "libx264", "yuv420p10le", nil, onGPU, uploaded},
	{"4:2:2 H.264", "libx264", "yuv422p", nil, onGPU, converted},
	{"lossless H.264", "libx264", "yuv420p", []string{"-qp", "0"}, onGPU, uploaded},
	{"H.264 without chroma", "libx264", "gray", nil, converted, converted},          // described as yuvj420p
	{"10-bit H.264 without chroma", "libx264", "gray10le", nil, uploaded, uploaded}, // described as yuv420p10le
	{"10-bit HEVC", "libx265", "yuv420p10le", nil, onGPU, onGPU},
	{"10-bit all-intra HEVC", "libx265", "yuv420p10le", []string{"-x265-params", "keyint=1"}, onGPU, uploaded},
	{"full range all-intra HEVC", "libx265", "yuv420p", []string{"-vf", "scale=out_range=pc", "-color_range", "pc", "-x265-params", "keyint=1"}, onGPU, converted}, // described as yuvj420p
	{"12-bit HEVC", "libx265", "yuv420p12le", nil, onGPU, onGPU},
	{"gray HEVC", "libx265", "gray", nil, converted, converted},
	{"10-bit gray HEVC", "libx265", "gray10le", nil, converted, converted},
	{"AV1", "libaom-av1", "yuv420p", []string{"-cpu-used", "8", "-crf", "1"}, onGPU, onGPU},
	{"AV1 with film grain", "libaom-av1", "yuv420p", []string{"-cpu-used", "8", "-crf", "1", "-denoise-noise-level", "30"}, onGPU, uploaded},
	{"monochrome AV1", "libaom-av1", "gray", []string{"-cpu-used", "8", "-crf", "1"}, onGPU, converted},
	{"10-bit monochrome AV1", "libaom-av1", "gray10le", []string{"-cpu-used", "8", "-crf", "1"}, onGPU, converted},
	{"4:2:2 AV1", "libaom-av1", "yuv422p", []string{"-cpu-used", "8", "-crf", "1"}, uploaded, converted},
	{"4:2:2 VP9", "libvpx-vp9", "yuv422p", []string{"-lossless", "1"}, uploaded, converted},
	{"MJPEG", "mjpeg", "yuvj420p", []string{"-q:v", "2"}, converted, converted},
	{"8-bit FFV1", "ffv1", "yuv420p", nil, uploaded, uploaded},
	{"10-bit FFV1", "ffv1", "yuv420p10le", nil, uploaded, uploaded},
	{"8-bit 4:2:2 FFV1", "ffv1", "yuv422p", nil, uploaded, converted},
	{"10-bit 4:2:2 FFV1", "ffv1", "yuv422p10le", nil, uploaded, converted},
	{"10-bit 4:4:4 FFV1", "ffv1", "yuv444p10le", nil, uploaded, converted},
	{"12-bit FFV1", "ffv1", "yuv420p12le", nil, converted, converted},
	{"12-bit 4:2:2 FFV1", "ffv1", "yuv422p12le", nil, converted, converted},
	{"gray FFV1", "ffv1", "gray", nil, converted, converted},
	{"10-bit gray FFV1", "ffv1", "gray10le", nil, converted, converted},
	{"12-bit gray FFV1", "ffv1", "gray12le", nil, converted, converted},
	{"gray FFV1 with alpha", "ffv1", "ya8", nil, converted, converted},
	{"FFV1 with alpha", "ffv1", "yuva420p", nil, converted, converted},
	{"10-bit FFV1 with alpha", "ffv1", "yuva420p10le", nil, converted, converted},
	{"10-bit 4:2:2 FFV1 with alpha", "ffv1", "yuva422p10le", nil, converted, converted},
}

// make writes frames frames of 320x192 of the clip in dir.
func (c uploadClip) make(t *testing.T, ctx context.Context, dir string, frames string) (path string) {
	t.Helper()
	path = filepath.Join(dir, "input.mkv")
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", frames, "-pix_fmt", c.pixFmt, "-c:v", c.encoder}
	hevcColorsFFmpeg(t, ctx, append(append(args, c.args...), path)...)
	return
}

// uploadFunction is a function uploading pictures to a GPU, encoding at a QP high enough in quality for the
// encode to be compared with its input.
type uploadFunction struct {
	encoder Encoder
	vaapi   bool
	encode  func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error
}

// path gives how the function reads a clip.
func (f uploadFunction) path(clip uploadClip) uploadPath {
	if f.vaapi {
		return clip.vaapi
	}
	return clip.nvenc
}

var uploadFunctions = []uploadFunction{
	{HEVCEncoderNVEnc, false, func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
		return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP1, Quantization: 4, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
	}},
	{AV1EncoderNVEnc, false, func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
		return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP1, Quantization: 10, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
	}},
	{HEVCEncoderVAAPI, true, func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
		return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Device: VAAPIDefaultDevice, Quantization: 4, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
	}},
	{AV1EncoderVAAPI, true, func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
		return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, Device: VAAPIDefaultDevice, Quantization: 10, Output: output, FromZero: true, Debug: debug, RuntimeError: runtimeError})
	}},
}

// TestUploadFilterChain holds the decoder and the filters of the NVENC and VA-API functions for each kind of
// input, read from the command line their Debug callback gives: the decoder and the scaler of the GPU alone,
// the upload and that scaler for a format it takes, the conversion then the upload for any other. The clips
// are made and probed for real, then ffmpeg is a path that does not exist (the command line is given
// before it starts): the test needs no GPU. Skipped without ffmpeg or ffprobe, and a case without the
// encoder of its clip.
func TestUploadFilterChain(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, "ffv1")
	for _, clip := range uploadClips {
		t.Run(clip.name, func(t *testing.T) {
			hevcColorsEncoders(t, ctx, Encoder(clip.encoder))
			dir := t.TempDir()
			input := clip.make(t, ctx, dir, "2")
			ffmpegBinary := FFMPEGBinary
			t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
			FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
			for _, function := range uploadFunctions {
				scaler, decoder := "scale_cuda", "-hwaccel cuda -hwaccel_output_format cuda"
				if function.vaapi {
					scaler, decoder = "scale_vaapi", "-hwaccel_output_format vaapi"
				}
				path := function.path(clip)
				want := ",format=p010le,hwupload"
				switch path {
				case onGPU:
					want = "," + scaler + "=format=p010le"
				case uploaded:
					want = ",hwupload," + scaler + "=format=p010le"
				}
				want = shellescape.QuoteCommand([]string{"-vf", encodeTimestamps(true) + want, "-map"})
				var command string
				if err := function.encode(ctx, input, filepath.Join(dir, "encode.mkv"), func(msg string) {
					if strings.HasPrefix(msg, "Encode with: ") {
						command = msg
					}
				}, nil); err == nil {
					t.Errorf("%s: want the start of %s failing, got no error", function.encoder, FFMPEGBinary)
				}
				if !strings.Contains(command, want) {
					t.Errorf("%s: want %s in\n%s", function.encoder, want, command)
				}
				if got := strings.Contains(command, decoder); got != (path == onGPU) {
					t.Errorf("%s: want the input decoded by the GPU: %t, got %t in\n%s", function.encoder, path == onGPU, got, command)
				}
			}
		})
	}
}

// TestUploadEncodesEveryFormat encodes 12 frames of each kind of input with the NVENC and VA-API functions, and
// compares the decoded pictures with the input's, decoded in software and converted by ffmpeg to the
// format and the range the encode declares: the mean difference must stay under 3 codes of 1023 for the
// luma and 4 for the chroma, which two filters bring to 4:2:0 differently (up to 1.6 and 3.0 seen with NVENC).
// Levels read in the wrong range are more than 30 away, the pictures NVDEC gives for H.264 without chroma more
// than 200. Gray decoded in software comes out in limited range, everything else in its input's. None declares
// the matrix of RGB. A chain giving scale_cuda every format fails the kinds it refuses, one uploading every
// format to VA-API gives RGB ones, and the film grain VA-API draws on AV1 is 7 away. Skipped without ffmpeg or
// ffprobe, and where the encoder does not run.
func TestUploadEncodesEveryFormat(t *testing.T) {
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
	for _, function := range uploadFunctions {
		t.Run(string(function.encoder), func(t *testing.T) {
			hdrClipNeeds(t, encoders, "ffv1", string(function.encoder))
			if err := plainEncode(t, function.encoder); err != nil {
				t.Skipf("%s does not encode on this machine: %s", function.encoder, err)
			}
			for _, clip := range uploadClips {
				t.Run(clip.name, func(t *testing.T) {
					hevcColorsEncoders(t, ctx, Encoder(clip.encoder))
					dir := t.TempDir()
					input, output := clip.make(t, ctx, dir, "12"), filepath.Join(dir, "encode.mkv")
					if err := function.encode(ctx, input, output, nil, func(err error) { t.Errorf("ffmpeg said: %s", err) }); err != nil {
						t.Fatal(err)
					}
					in, out := probeVideo(t, ctx, input), probeVideo(t, ctx, output)
					wantRange := in.ColorRange
					if IsGray(in.PixFmt) && function.path(clip) != onGPU {
						wantRange = "tv"
					}
					if out.PixFmt != "yuv420p10le" || out.ColorRange != wantRange {
						t.Fatalf("the encode holds %s pictures declaring %q, want yuv420p10le and %q", out.PixFmt, out.ColorRange, wantRange)
					}
					if out.ColorSpace == "gbr" {
						t.Errorf("the encode declares the matrix of RGB")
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

// TestHEVCVAAPIEncodesLargeH264 encodes H.264 pictures past what VA-API is given: 4096x4096, which the driver of an
// Intel GPU decoded to other pictures without an error, the encode black, and wider than the 4096 that driver takes,
// whose every encode failed. Both pictures, brought to 320x180, must differ by less than 2 codes of 255 on average.
// Skipped without ffmpeg, ffprobe or libx264, and where hevc_vaapi does not run.
func TestHEVCVAAPIEncodesLargeH264(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "ffv1", "libx264", HEVCEncoderVAAPI)
	if err := plainEncode(t, HEVCEncoderVAAPI); err != nil {
		t.Skipf("%s does not encode on this machine: %s", HEVCEncoderVAAPI, err)
	}
	luma := func(path string) []byte {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
			"-fps_mode", "passthrough", "-vf", "scale=320:180,format=gray", "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatalf("failed to decode %s: %s", path, err)
		}
		return output
	}
	for _, size := range []string{"4096x4096", "4352x2176"} {
		t.Run(size, func(t *testing.T) {
			dir := t.TempDir()
			input, output := filepath.Join(dir, "input.mkv"), filepath.Join(dir, "encode.mkv")
			hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=24", "-frames:v", "3", "-pix_fmt", "yuv420p",
				"-c:v", "libx264", "-preset", "ultrafast", "-qp", "10", input)
			if err := HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Device: VAAPIDefaultDevice, Quantization: 10, Output: output,
				FromZero: true, RuntimeError: func(err error) { t.Errorf("ffmpeg said: %s", err) }}); err != nil {
				t.Fatal(err)
			}
			want, got := luma(input), luma(output)
			if len(want) != 3*320*180 || len(got) != len(want) {
				t.Fatalf("%d samples decoded from the input, %d from its encode, want %d", len(want), len(got), 3*320*180)
			}
			difference := 0
			for i, code := range got {
				difference += max(int(code), int(want[i])) - min(int(code), int(want[i]))
			}
			if mean := float64(difference) / float64(len(got)); mean >= 2 {
				t.Errorf("the encode differs from its input by %.1f codes of 255 on average, want under 2", mean)
			}
		})
	}
}
