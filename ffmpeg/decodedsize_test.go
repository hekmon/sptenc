package ffmpeg

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestChromaShifts holds ChromaShifts against the pixel formats of the ffprobe it runs (-show_pixel_formats): the
// log2_chroma_w and log2_chroma_h of a YUV format (three components or more, neither RGB nor a palette, those of
// the frames on a GPU left out), 0 and 0 for any other.
func TestChromaShifts(t *testing.T) {
	output, err := exec.CommandContext(t.Context(), FFProbeBinary, "-v", "error", "-show_pixel_formats", "-of", "json").Output()
	if err != nil {
		t.Skipf("%s does not list its pixel formats: %s", FFProbeBinary, err)
	}
	var list struct {
		PixelFormats []struct {
			Name        string         `json:"name"`
			Components  int            `json:"nb_components"`
			Log2ChromaW int            `json:"log2_chroma_w"`
			Log2ChromaH int            `json:"log2_chroma_h"`
			Flags       map[string]int `json:"flags"`
		} `json:"pixel_formats"`
	}
	if err = json.Unmarshal(output, &list); err != nil || len(list.PixelFormats) == 0 {
		t.Fatalf("failed to read the pixel formats (%d): %v", len(list.PixelFormats), err)
	}
	for _, format := range list.PixelFormats {
		if format.Flags["hwaccel"] == 1 {
			continue
		}
		var want [2]int
		if format.Flags["rgb"] == 0 && format.Flags["palette"] == 0 && format.Components >= 3 {
			want = [2]int{format.Log2ChromaW, format.Log2ChromaH}
		}
		if x, y := ChromaShifts(format.Name); [2]int{x, y} != want {
			t.Errorf("ChromaShifts(%q) = %d, %d, want %v", format.Name, x, y, want)
		}
	}
}

// TestOrientation gives a clip every display matrix ffmpeg writes from a rotation and flips, and holds Orientation, given
// what ffprobe prints of it, against what ffmpeg decodes: the pictures of the clip through the filters it names. ffmpeg
// takes an angle to the degree, and one degree for none. DecodedSize swaps the sides where they are.
func TestOrientation(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "ffv1")
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=24", "-frames:v", "1", "-c:v", "ffv1", "-pix_fmt", "yuv420p", clip)
	pictures := func(args ...string) string {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-v", "error", "-nostdin"}, append(args, "-f", "framemd5", "-")...)...).Output()
		if err != nil {
			t.Fatalf("ffmpeg %v: %s", args, err)
		}
		return string(output)
	}
	seen := map[Orientation]bool{}
	for _, angle := range []string{"0", "1", "-1", "2", "45", "89.4", "89.6", "90", "90.4", "180", "180.4", "-90", "300"} {
		for _, flips := range [][]string{nil, {"-display_hflip"}, {"-display_vflip"}, {"-display_hflip", "-display_vflip"}} {
			turned := filepath.Join(dir, "turned.mkv")
			hevcColorsFFmpeg(t, ctx, append(append([]string{"-display_rotation", angle}, flips...), "-i", clip, "-c", "copy", turned)...)
			video := probeVideo(t, ctx, turned)
			orientation := video.Orientation()
			seen[orientation] = true
			filters := "null"
			if orientation != OrientationNone {
				filters = string(orientation)
			}
			if degrees, found := strings.CutPrefix(filters, orientationRotate); found {
				filters = orientationRotate + degrees + "*PI/180"
			}
			if pictures("-i", turned) != pictures("-i", clip, "-vf", filters) {
				t.Errorf("rotation %s %v: Orientation gives %q, and ffmpeg other pictures", angle, flips, orientation)
			}
			want := [2]int{64, 48}
			if orientation.SwapsSides() {
				want = [2]int{48, 64}
			}
			if width, height := video.DecodedSize(); [2]int{width, height} != want {
				t.Errorf("rotation %s %v: want pictures of %v, got %dx%d", angle, flips, want, width, height)
			}
		}
	}
	for _, orientation := range []Orientation{OrientationNone, OrientationHFlip, OrientationVFlip, OrientationHalfTurn, OrientationClockwise,
		OrientationCounterclockwise, OrientationClockwiseFlip, OrientationCounterclockwiseFlip, "rotate=45"} {
		if !seen[orientation] {
			t.Errorf("%q was not met", orientation)
		}
	}
	// the scale and the translation count for nothing: a phone's MP4 moves the turned picture back into its place
	for _, matrix := range []FFProbeDisplayMatrix{{0, 65536, 0, -65536, 0, 0, 0, 0, 1 << 30}, {0, 131072, 0, -65536, 0, 0, 1080 << 16, 0, 1 << 30}} {
		if got := matrix.orientation(); got != OrientationClockwise {
			t.Errorf("%v: want %q, got %q", matrix, OrientationClockwise, got)
		}
	}
	for text, readable := range map[string]bool{"\n00000000: 1 0 0\n00000001: 0 1 0\n00000002: 0 0 1\n": true, "\n00000000: 1 0 0\n": false,
		"\n00000000: 1 0 0 1 0 0 1 0 0 1\n": false, "\n00000000: 1 0 0\n00000001: 0 x 0\n00000002: 0 0 1\n": false, "": false} {
		if _, err := parseDisplayMatrix(text); (err == nil) != readable {
			t.Errorf("%q: want it read: %t, got %v", text, readable, err)
		}
	}
}

// TestDecodedSize gives Matroska files the crops of a container, and holds DecodedSize against the size ffmpeg
// decodes each to, in the subsamplings of a source: an odd size made even, an even one made odd in 4:4:4, a crop
// taken by whole chroma samples in 4:2:0 and 4:2:2, one turned once cropped. AppliedCropping gives the pictures of ffmpeg's
// crop filter. Width and Height are those before the crop. Then an H.264
// file, which NVDEC decodes, is encoded by the NVENC encoders at the size its crop leaves: with the pictures
// left on the GPU, the encode has the size before it. Skipped without mkvpropedit.
func TestDecodedSize(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, "ffv1")
	if _, err := exec.LookPath("mkvpropedit"); err != nil {
		t.Skipf("mkvpropedit not found: %s", err)
	}
	crop := func(t *testing.T, path string, crop FFProbeCropping) {
		args := []string{path, "--edit", "track:v1"}
		for name, value := range map[string]int{"left": crop.Left, "right": crop.Right, "top": crop.Top, "bottom": crop.Bottom} {
			args = append(args, "--set", fmt.Sprintf("pixel-crop-%s=%d", name, value))
		}
		if output, err := exec.CommandContext(ctx, "mkvpropedit", args...).CombinedOutput(); err != nil {
			t.Fatalf("mkvpropedit %v: %s\n%s", args, err, output)
		}
	}
	for _, tc := range []struct {
		width, height int
		pixFmt        string
		crop          FFProbeCropping
		want          [2]int
	}{
		{321, 181, "yuv420p10le", FFProbeCropping{}, [2]int{321, 181}},
		{321, 181, "yuv420p10le", FFProbeCropping{Right: 1, Bottom: 1}, [2]int{320, 180}},
		{321, 181, "yuv420p", FFProbeCropping{Right: 1}, [2]int{320, 180}},
		{322, 182, "yuv420p", FFProbeCropping{Right: 1, Bottom: 1}, [2]int{320, 180}},
		{322, 182, "yuv420p", FFProbeCropping{Left: 2, Top: 1, Bottom: 1}, [2]int{320, 180}},
		{322, 182, "yuv422p10le", FFProbeCropping{Right: 1, Bottom: 1}, [2]int{320, 181}},
		{322, 182, "yuv444p", FFProbeCropping{Right: 1, Bottom: 1}, [2]int{321, 181}},
		{322, 182, "bgr0", FFProbeCropping{Left: 1, Bottom: 1}, [2]int{321, 181}},
		{322, 182, "gray", FFProbeCropping{Left: 1, Bottom: 1}, [2]int{321, 181}},
		{322, 182, "yuv420p", FFProbeCropping{Left: 3, Right: 1, Top: 5}, [2]int{318, 176}},
	} {
		t.Run(fmt.Sprintf("%dx%d %s %+v", tc.width, tc.height, tc.pixFmt, tc.crop), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "clip.mkv")
			hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=24,format=yuv444p,scale=%[1]d:%[2]d", tc.width, tc.height),
				"-frames:v", "2", "-c:v", "ffv1", "-pix_fmt", tc.pixFmt, path)
			pictures := func(args ...string) string {
				output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-v", "error", "-nostdin", "-i", path}, append(args, "-f", "framemd5", "-")...)...).Output()
				if err != nil {
					t.Fatalf("ffmpeg %v: %s", args, err)
				}
				return string(output)
			}
			crop(t, path, tc.crop)
			video := probeVideo(t, ctx, path)
			cropped := pictures()
			crop(t, path, FFProbeCropping{})
			applied := video.AppliedCropping()
			if byFilter := pictures("-vf", fmt.Sprintf("crop=%d:%d:%d:%d:exact=1", tc.want[0], tc.want[1], applied.Left, applied.Top)); byFilter != cropped {
				t.Errorf("AppliedCropping: %+v gives other pictures than ffmpeg", applied)
			}
			crop(t, path, tc.crop)
			if video.PixFmt != tc.pixFmt || video.Width != tc.width || video.Height != tc.height {
				t.Fatalf("want a %s clip of %dx%d, got %s, %dx%d", tc.pixFmt, tc.width, tc.height, video.PixFmt, video.Width, video.Height)
			}
			if width, height := video.DecodedSize(); [2]int{width, height} != tc.want {
				t.Errorf("DecodedSize: want %v, got %dx%d", tc.want, width, height)
			}
			// what ffmpeg decodes it to, written uncompressed
			decoded := filepath.Join(filepath.Dir(path), "decoded.mkv")
			hevcColorsFFmpeg(t, ctx, "-i", path, "-c:v", "ffv1", "-pix_fmt", "yuv444p", decoded)
			if got := probeVideo(t, ctx, decoded); [2]int{got.Width, got.Height} != tc.want {
				t.Errorf("ffmpeg: want %v, got %dx%d", tc.want, got.Width, got.Height)
			}
			// turned once cropped
			turned := filepath.Join(filepath.Dir(path), "turned.mkv")
			hevcColorsFFmpeg(t, ctx, "-display_rotation", "90", "-i", path, "-c", "copy", turned)
			hevcColorsFFmpeg(t, ctx, "-i", turned, "-c:v", "ffv1", "-pix_fmt", "yuv444p", decoded)
			got := probeVideo(t, ctx, decoded)
			if width, height := probeVideo(t, ctx, turned).DecodedSize(); width != tc.want[1] || height != tc.want[0] || got.Width != width || got.Height != height {
				t.Errorf("turned: want %dx%d, got %dx%d and %dx%d by ffmpeg", tc.want[1], tc.want[0], width, height, got.Width, got.Height)
			}
		})
	}
	for encoder, encode := range map[Encoder]func(input, output string) error{
		HEVCEncoderNVEnc: func(input, output string) error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Output: output, Quantization: 20, FromZero: true})
		},
		AV1EncoderNVEnc: func(input, output string) error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Quantization: 80, FromZero: true})
		},
		HEVCEncoderVAAPI: func(input, output string) error {
			return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 20, FromZero: true})
		},
		AV1EncoderVAAPI: func(input, output string) error {
			return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 80, FromZero: true})
		},
	} {
		t.Run(string(encoder), func(t *testing.T) {
			hevcColorsEncoders(t, ctx, encoder, "libx264")
			input, output := filepath.Join(t.TempDir(), "clip.mkv"), filepath.Join(t.TempDir(), "encode.mkv")
			hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "color=gray:size=322x182:rate=24", "-frames:v", "4",
				"-c:v", "libx264", "-pix_fmt", "yuv420p", input)
			if err := encode(input, output); err != nil {
				encodeFailed(t, encoder, err)
			}
			crop(t, input, FFProbeCropping{Right: 2, Bottom: 2})
			if err := encode(input, output); err != nil {
				t.Fatal(err)
			}
			if video := probeVideo(t, ctx, output); video.Width != 320 || video.Height != 180 {
				t.Errorf("want the encode at 320x180, the size the crop leaves, got %dx%d", video.Width, video.Height)
			}
			// turned by its container: left on the GPU as it is coded, turned in memory once it is cropped too
			for size, cropping := range map[[2]int]FFProbeCropping{{322, 182}: {}, {180, 320}: {Right: 2, Bottom: 2}} {
				crop(t, input, cropping)
				turned := filepath.Join(filepath.Dir(input), "turned.mkv")
				hevcColorsFFmpeg(t, ctx, "-display_rotation", "90", "-i", input, "-c", "copy", turned)
				if err := encode(turned, output); err != nil {
					t.Fatal(err)
				}
				video := probeVideo(t, ctx, output)
				if width, height := EncodeInputSize(ctx, encoder, turned, probeVideo(t, ctx, turned), nil); [2]int{width, height} != size || video.Width != width || video.Height != height {
					t.Errorf("turned, crop %+v: want %v, got %dx%d from EncodeInputSize and an encode of %dx%d", cropping, size, width, height, video.Width, video.Height)
				}
			}
		})
	}
}

// TestEncodeInputSize: segments turned by their container are coded turned, but by the encoders of a GPU whose decoder
// takes them, which code them as they are, unless a crop brings them to memory. TestDecodedSize holds it against NVENC.
func TestEncodeInputSize(t *testing.T) {
	matrix := FFProbeBinaryDataType{SideDataType: SideDataDisplayMatrix, DisplayMatrix: FFProbeDisplayMatrix{0, 65536, 0, -65536, 0, 0, 0, 0, 1 << 30}}
	cropping := FFProbeBinaryDataType{SideDataType: SideDataCropping, Cropping: FFProbeCropping{Bottom: 8}}
	for _, tc := range []struct {
		codec    CodecName
		data     []FFProbeBinaryDataType
		gpu, cpu [2]int
	}{
		{CodecVideoHEVC, nil, [2]int{320, 192}, [2]int{320, 192}},
		{CodecVideoHEVC, []FFProbeBinaryDataType{cropping}, [2]int{320, 184}, [2]int{320, 184}},
		{CodecVideoHEVC, []FFProbeBinaryDataType{matrix}, [2]int{320, 192}, [2]int{192, 320}},
		{CodecVideoHEVC, []FFProbeBinaryDataType{matrix, cropping}, [2]int{184, 320}, [2]int{184, 320}},
		{"ffv1", []FFProbeBinaryDataType{matrix}, [2]int{192, 320}, [2]int{192, 320}},
	} {
		for encoder, gpu := range map[Encoder]bool{HEVCEncoderNVEnc: true, AV1EncoderNVEnc: true, HEVCEncoderVAAPI: true, AV1EncoderVAAPI: true,
			HEVCEncoderLibx265: false, HEVCEncoderD3D12VA: false, HEVCEncoderVideoToolbox: false, AV1EncoderLibaom: false, AV1EncoderSVTAV1: false} {
			want := tc.cpu
			if gpu {
				want = tc.gpu
			}
			video := &FFProbeBinaryStream{CodecName: tc.codec, PixFmt: "yuv420p10le", Width: 320, Height: 192, SideDataList: tc.data}
			if width, height := EncodeInputSize(t.Context(), encoder, "segment.mkv", video, nil); [2]int{width, height} != want {
				t.Errorf("%s, %s %+v: want %v, got %dx%d", encoder, tc.codec, tc.data, want, width, height)
			}
		}
	}
}
