package ffmpeg

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveHWDecoder(t *testing.T) {
	devices := HWDecoderConfig{NVDevice: 1, VAAPIDevice: "/dev/dri/renderD129", D3D12Device: 2}
	requested := func(nvdec, vaapi, d3d12, videotoolbox bool) HWDecoderConfig {
		dec := devices
		dec.NVDec, dec.VAAPIDec, dec.D3D12Dec, dec.VideoToolboxDec = nvdec, vaapi, d3d12, videotoolbox
		return dec
	}
	for name, tc := range map[string]struct {
		encoder   Encoder
		requested HWDecoderConfig
		expected  string // Name of the resolved decoder
		fails     bool
	}{
		"CPU encoder, nothing requested":       {HEVCEncoderLibx265, devices, "software", false},
		"CPU encoder, NVDEC requested":         {HEVCEncoderLibx265, requested(true, false, false, false), "NVDEC", false},
		"CPU encoder, VideoToolbox requested":  {AV1EncoderSVTAV1, requested(false, false, false, true), "VideoToolbox", false},
		"GPU encoder decodes with its own GPU": {HEVCEncoderNVEnc, devices, "NVDEC", false},
		"GPU encoder, same decoder requested":  {AV1EncoderVAAPI, requested(false, true, false, false), "VA-API", false},
		"GPU encoder, other decoder requested": {HEVCEncoderNVEnc, requested(false, true, false, false), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			dec, err := ResolveHWDecoder(tc.encoder, tc.requested)
			if tc.fails {
				if err == nil {
					t.Fatalf("expected an error, got %s", dec.Name())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if dec.Name() != tc.expected {
				t.Errorf("expected %s, got %s", tc.expected, dec.Name())
			}
			// devices always come from the flags
			if dec.NVDevice != devices.NVDevice || dec.VAAPIDevice != devices.VAAPIDevice || dec.D3D12Device != devices.D3D12Device {
				t.Errorf("devices lost: %+v", dec)
			}
		})
	}
}

// Codecs whose decoded frames depend on the inverse DCT of the decoder are left to the CPU,
// whatever the hardware decoder supports (see IsNVDecCompatible).
func TestHWDecodersLeaveInexactCodecsToTheCPU(t *testing.T) {
	for name, decodes := range map[string]func(CodecName) bool{
		"NVDEC":        IsNVDecCompatible,
		"VA-API":       IsVAAPIDecCompatible,
		"D3D12VA":      IsD3D12DecCompatible,
		"VideoToolbox": IsVideoToolboxDecCompatible,
	} {
		for _, codec := range []CodecName{CodecVideoMPEG1, CodecVideoMPEG2, CodecVideoMPEG4, CodecVideoMJPEG} {
			if decodes(codec) {
				t.Errorf("%s must not decode %s: its decoded frames depend on the inverse DCT of the decoder", name, codec)
			}
		}
		for _, codec := range []CodecName{CodecVideoAVC, CodecVideoHEVC} {
			if !decodes(codec) {
				t.Errorf("%s must decode %s", name, codec)
			}
		}
	}
	// with a hardware decoder requested, an MPEG-2 source falls back to software decode
	requested := HWDecoderConfig{NVDec: true, NVDevice: 1}
	if dec := requested.compatibleWith(t.Context(), "does-not-exist.mkv", CodecVideoMPEG2, nil, nil); dec.Enabled() || dec.NVDevice != 1 {
		t.Errorf("an MPEG-2 file must fall back to software decode, devices kept: got %+v", dec)
	}
}

// With the codec known and settling the decoder alone, no file is probed: the path does not even need to
// exist. H.264 is not settled by its codec: one whose parameter sets can not be read is decoded in
// software, and the failure is said (see decoding).
func TestHWDecoderConfig_CompatibleWithKnownCodec(t *testing.T) {
	requested := HWDecoderConfig{NVDec: true, NVDevice: 1, VAAPIDevice: "/dev/dri/renderD129"}
	if dec := requested.compatibleWith(t.Context(), "does-not-exist.mkv", CodecVideoVP8, nil, nil); dec != requested {
		t.Errorf("a VP8 file must keep NVDEC: got %+v", dec)
	}
	said := 0
	if dec := requested.compatibleWith(t.Context(), "does-not-exist.mkv", CodecVideoAVC, nil, func(error) { said++ }); dec.Enabled() || said != 1 {
		t.Errorf("an H.264 file that can not be read must fall back to software decode and say so once: got %+v, said %d times", dec, said)
	}
	dec := requested.compatibleWith(t.Context(), "does-not-exist.mkv", CodecName("ffv1"), nil, nil)
	if dec.Enabled() {
		t.Errorf("a FFV1 file must fall back to software decode: got %+v", dec)
	}
	if dec.NVDevice != 1 || dec.VAAPIDevice != "/dev/dri/renderD129" {
		t.Errorf("devices lost: %+v", dec)
	}
	// Nothing requested: nothing to check, whatever the codec
	if dec := (HWDecoderConfig{NVDevice: 1}).compatibleWith(t.Context(), "does-not-exist.mkv", "", nil, nil); dec.Enabled() || dec.NVDevice != 1 {
		t.Errorf("unexpected change without any decoder requested: %+v", dec)
	}
}

// decoderClips are files whose pictures decide whether a GPU decodes them (see decoding), each with the
// decoders kept, of NVDEC, VA-API, D3D12VA and VideoToolbox.
var decoderClips = []struct {
	name, file, pixFmt string
	encode             []string
	kept               string
}{
	{"H.264", "h264.mkv", "yuv420p", []string{"-c:v", "libx264"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"H.264 in MPEG-TS", "h264.ts", "yuv420p", []string{"-c:v", "libx264"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"H.264 without a chroma format in its headers", "main.mkv", "yuv420p", []string{"-c:v", "libx264", "-profile:v", "main"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"10-bit H.264", "h264_10.mkv", "yuv420p10le", []string{"-c:v", "libx264"}, "NVDEC D3D12VA VideoToolbox"},
	{"4:2:2 H.264", "h264_422.mkv", "yuv422p", []string{"-c:v", "libx264"}, "NVDEC D3D12VA VideoToolbox"},
	{"lossless H.264", "h264_lossless.mkv", "yuv420p", []string{"-c:v", "libx264", "-qp", "0"}, "NVDEC D3D12VA VideoToolbox"},
	{"H.264 of 4096x2304", "h264_2304.mkv", "yuv420p", []string{"-c:v", "libx264", "-preset", "ultrafast", "-vf", "scale=4096:2304"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"H.264 of 4096x4096", "h264_4096.mkv", "yuv420p", []string{"-c:v", "libx264", "-preset", "ultrafast", "-vf", "scale=4096:4096"}, "NVDEC D3D12VA VideoToolbox"},
	{"H.264 wider than 4096", "h264_wide.ts", "yuv420p", []string{"-c:v", "libx264", "-preset", "ultrafast", "-vf", "scale=4098:2160"}, "NVDEC D3D12VA VideoToolbox"},
	{"H.264 without chroma", "h264_gray.mkv", "gray", []string{"-c:v", "libx264"}, ""},
	{"H.264 without chroma in MP4", "h264_gray.mp4", "gray", []string{"-c:v", "libx264"}, ""},
	{"H.264 without chroma in MPEG-TS", "h264_gray.ts", "gray", []string{"-c:v", "libx264"}, ""},
	{"10-bit H.264 without chroma", "h264_gray10.mkv", "gray10le", []string{"-c:v", "libx264"}, ""},
	{"HEVC", "hevc.mkv", "yuv420p", []string{"-c:v", "libx265"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"12-bit HEVC", "hevc_12.mkv", "yuv420p12le", []string{"-c:v", "libx265"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"all-intra HEVC", "hevc_intra.mkv", "yuv420p", []string{"-c:v", "libx265", "-x265-params", "keyint=1"}, "NVDEC D3D12VA VideoToolbox"},
	{"10-bit all-intra HEVC", "hevc_intra10.mkv", "yuv420p10le", []string{"-c:v", "libx265", "-x265-params", "keyint=1"}, "NVDEC D3D12VA VideoToolbox"},
	{"full range HEVC", "hevc_full.mkv", "yuv420p", []string{"-c:v", "libx265", "-vf", "scale=out_range=pc", "-color_range", "pc"}, "NVDEC VA-API D3D12VA VideoToolbox"},
	{"full range all-intra HEVC", "hevc_intra_full.mkv", "yuv420p", []string{"-c:v", "libx265", "-vf", "scale=out_range=pc", "-color_range", "pc", "-x265-params", "keyint=1"}, "NVDEC D3D12VA VideoToolbox"},
	{"gray HEVC", "hevc_gray.mkv", "gray", []string{"-c:v", "libx265"}, "VideoToolbox"},
	{"10-bit gray HEVC", "hevc_gray10.mkv", "gray10le", []string{"-c:v", "libx265"}, "VideoToolbox"},
	{"AV1", "av1.mkv", "yuv420p", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, "NVDEC VA-API D3D12VA"},
	{"10-bit AV1", "av1_10.mkv", "yuv420p10le", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, "NVDEC VA-API D3D12VA"},
	{"AV1 with film grain", "av1_grain.mkv", "yuv420p", []string{"-c:v", "libaom-av1", "-cpu-used", "8", "-denoise-noise-level", "30"}, "NVDEC D3D12VA"},
	{"AV1 with film grain in MP4", "av1_grain.mp4", "yuv420p", []string{"-c:v", "libaom-av1", "-cpu-used", "8", "-denoise-noise-level", "30"}, "NVDEC D3D12VA"},
	{"AV1 with film grain in IVF", "av1_grain.ivf", "yuv420p", []string{"-c:v", "libaom-av1", "-cpu-used", "8", "-denoise-noise-level", "30"}, "NVDEC D3D12VA"},
	{"AV1 in IVF", "av1.ivf", "yuv420p", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, "NVDEC VA-API D3D12VA"},
	{"10-bit AV1 of libsvtav1 with film grain", "av1_svt_grain.mkv", "yuv420p10le", []string{"-c:v", "libsvtav1", "-preset", "10", "-svtav1-params", "film-grain=20"}, "NVDEC D3D12VA"},
	{"AV1 without a sequence header in its container", "av1_rav1e.mkv", "yuv420p", []string{"-c:v", "librav1e", "-speed", "10"}, "NVDEC D3D12VA"},
	{"10-bit AV1 of libsvtav1", "av1_svt.mkv", "yuv420p10le", []string{"-c:v", "libsvtav1", "-preset", "10"}, "NVDEC VA-API D3D12VA"},
	{"12-bit AV1", "av1_12.mkv", "yuv420p12le", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, ""},
	{"4:2:2 AV1", "av1_422.mkv", "yuv422p", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, ""},
	{"4:4:4 AV1", "av1_444.mkv", "yuv444p", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, ""},
	{"monochrome AV1", "av1_gray.mkv", "gray", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, "NVDEC"},
	{"10-bit monochrome AV1", "av1_gray10.mkv", "gray10le", []string{"-c:v", "libaom-av1", "-cpu-used", "8"}, "NVDEC"},
	{"VP9", "vp9.mkv", "yuv420p", []string{"-c:v", "libvpx-vp9", "-cpu-used", "8"}, "NVDEC VA-API D3D12VA"},
	{"4:2:2 VP9", "vp9_422.mkv", "yuv422p", []string{"-c:v", "libvpx-vp9", "-cpu-used", "8"}, "D3D12VA"},
}

// TestDecoderKeptByThePictures checks, on files made for real, which decoders are kept, the codec known
// by the caller or not: H.264 without chroma, which a GPU decodes to wrong pictures without an error and
// ffprobe calls 4:2:0, in every container, the film grain of AV1, which VA-API draws another way, and what ffmpeg
// fails on or decodes in software by itself. No GPU is needed. Skipped without ffmpeg or ffprobe, and a case without the encoder of its clip.
func TestDecoderKeptByThePictures(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "ffv1")
	for _, tc := range decoderClips {
		t.Run(tc.name, func(t *testing.T) {
			hevcColorsEncoders(t, ctx, Encoder(tc.encode[1]))
			path := filepath.Join(t.TempDir(), tc.file)
			hevcColorsFFmpeg(t, ctx, append(append([]string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "2", "-pix_fmt", tc.pixFmt}, tc.encode...), path)...)
			for _, codec := range []CodecName{"", probeVideo(t, ctx, path).CodecName} {
				var kept []string
				for _, requested := range []HWDecoderConfig{{NVDec: true}, {VAAPIDec: true}, {D3D12Dec: true}, {VideoToolboxDec: true}} {
					if dec := requested.compatibleWith(ctx, path, codec, nil, func(err error) { t.Errorf("said: %s", err) }); dec.Enabled() {
						kept = append(kept, dec.Name())
					}
				}
				if got := strings.Join(kept, " "); got != tc.kept {
					t.Errorf("the codec known as %q: want the decoders %q, got %q", codec, tc.kept, got)
				}
			}
		})
	}
}

// TestH264HeadersWithoutParameterSets checks an MP4 file whose avcC record counts no parameter set, its
// packets holding them (libx264's repeat-headers), which ffmpeg decodes right: decoded in software, since
// nothing says that its pictures hold chroma, without an error, a debug line saying why. Skipped without
// ffmpeg, ffprobe or libx264.
func TestH264HeadersWithoutParameterSets(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "libx264")
	path := filepath.Join(t.TempDir(), "in_packets.mp4")
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "12", "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-x264-params", "repeat-headers=1", path)
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	record := bytes.Index(file, []byte("avcC")) + 4
	if record < 4 || file[record+5] != 0xe1 {
		t.Fatalf("no avcC record of one sequence parameter set in the clip")
	}
	file[record+5] = 0xe0 // it now counts none
	if err = os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	var debugs []string
	config := CountFramesConfig{Path: path, HWDecoderConfig: HWDecoderConfig{NVDec: true},
		Debug: func(msg string) { debugs = append(debugs, msg) }, RuntimeError: func(err error) { t.Errorf("an error said: %s", err) }}
	counted, err := CountFrames(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if counted.Nb != 12 {
		t.Errorf("%d frames counted, want 12", counted.Nb)
	}
	if log := strings.Join(debugs, "\n"); strings.Contains(log, "-hwaccel ") || strings.Count(log, "do not tell whether its H.264 pictures hold chroma") != 1 {
		t.Errorf("want the file decoded in software and one line saying why, got\n%s", log)
	}
}

// TestH264WithoutChromaIsDecodedInSoftware asks every function of the package that chooses a decoder for
// NVDEC, on an H.264 file without chroma then on a 4:2:0 one, and reads their command lines: only the
// second is given to it. ffmpeg is then a path that does not exist, the command being given before it
// starts, so no GPU is needed. (FFV1VideoMaster is told its decoder by its caller, through
// CompatibleWith.)
func TestH264WithoutChromaIsDecodedInSoftware(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, AV1EncoderLibaom, "libx264")
	dir := t.TempDir()
	clip := func(name, pixFmt string) string {
		path := filepath.Join(dir, name)
		hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "2", "-pix_fmt", pixFmt, "-c:v", "libx264", path)
		return path
	}
	gray, yuv, output := clip("gray.mkv", "gray"), clip("yuv.mkv", "yuv420p"), filepath.Join(dir, "encode.mkv")
	ffmpegBinary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
	FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
	nvdec := HWDecoderConfig{NVDec: true}
	format, err := RawFormatOf("yuv420p")
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(ctx context.Context, path string, debug func(string)){
		"CountFrames": func(ctx context.Context, path string, debug func(string)) {
			CountFrames(ctx, CountFramesConfig{Path: path, HWDecoderConfig: nvdec, Debug: debug})
		},
		"CountFrames, the codec known": func(ctx context.Context, path string, debug func(string)) {
			CountFrames(ctx, CountFramesConfig{Path: path, Codec: CodecVideoAVC, HWDecoderConfig: nvdec, Debug: debug})
		},
		"FeedFrames": func(ctx context.Context, path string, debug func(string)) {
			FeedFrames(ctx, FeedFramesConfig{Path: path, Width: 48, Height: 27, Output: io.Discard, NVDec: true, Debug: debug})
		},
		"FeedRawFrames": func(ctx context.Context, path string, debug func(string)) {
			FeedRawFrames(ctx, FeedRawFramesConfig{Path: path, Width: 320, Height: 192, Format: format, Output: io.Discard, NVDec: true, Debug: debug})
		},
		"VMAFCompute, the reference": func(ctx context.Context, path string, debug func(string)) {
			VMAFCompute(ctx, VMAFComputeConfig{ReferencePath: path, DistortedPath: filepath.Join(dir, "none.mkv"), ReportPath: filepath.Join(dir, "report.json"),
				Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true}, InputFrameRate: "24", NbFrames: 2, HWDecoderConfig: nvdec, Debug: debug})
		},
		"VMAFCompute, the distorted video": func(ctx context.Context, path string, debug func(string)) {
			VMAFCompute(ctx, VMAFComputeConfig{DistortedPath: path, ReferencePath: filepath.Join(dir, "none.mkv"), ReportPath: filepath.Join(dir, "report.json"),
				Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true}, InputFrameRate: "24", NbFrames: 2, HWDecoderConfig: nvdec, Debug: debug})
		},
		"HEVCNVEncEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: path, Quantization: 30, Output: output, Debug: debug})
		},
		"AV1NVEncEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: path, Quantization: 100, Output: output, Debug: debug})
		},
		"HEVCVAAPIEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: path, Quantization: 30, Output: output, Debug: debug})
		},
		"AV1VAAPIEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: path, Quantization: 100, Output: output, Debug: debug})
		},
		"HEVCD3D12VAEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: path, Quantization: 30, Output: output, Debug: debug})
		},
		"HEVCVideoToolboxEncodeQP": func(ctx context.Context, path string, debug func(string)) {
			HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: path, Quantization: 50, Output: output, Debug: debug})
		},
	} {
		for path, want := range map[string]bool{gray: false, yuv: true} {
			var commands []string
			run(ctx, path, func(msg string) {
				if strings.Contains(msg, "no-ffmpeg") {
					commands = append(commands, msg)
				}
			})
			if len(commands) != 1 {
				t.Errorf("%s, %s: want one command line of ffmpeg, got %q", name, filepath.Base(path), commands)
				continue
			}
			if got := strings.Contains(commands[0], "-hwaccel "); got != want {
				t.Errorf("%s, %s: want the file given to the GPU: %t, got %t in\n%s", name, filepath.Base(path), want, got, commands[0])
			}
		}
	}
}
