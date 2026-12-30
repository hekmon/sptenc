package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestContentLightArgs reads the command lines of the encoder functions taking a light level, but
// hevc_videotoolbox's, which reads a frame of its input first, from the debug callback before an ffmpeg that does not exist fails to start: given a light level, -content_light
// and its value once, before the -i; given none, no -content_light and the command line of a call
// leaving the field out; a value out of 0 to 65535 refused before ffmpeg starts.
func TestContentLightArgs(t *testing.T) {
	ffmpegBinary, ffprobeBinary := FFMPEGBinary, FFProbeBinary
	t.Cleanup(func() { FFMPEGBinary, FFProbeBinary = ffmpegBinary, ffprobeBinary })
	dir := t.TempDir()
	FFMPEGBinary, FFProbeBinary = filepath.Join(dir, "no-ffmpeg"), filepath.Join(dir, "no-ffprobe")
	input, output := filepath.Join(dir, "segment.mkv"), filepath.Join(dir, "encode.mkv")
	for _, tc := range []struct {
		name   string
		encode func(light *LightLevel, debug func(string)) error
	}{
		{"libx265", func(light *LightLevel, debug func(string)) error {
			return HEVCLibx265EncodeQP(context.Background(), HEVCLibx265EncodeQPConfig{Input: input, ContentLight: light,
				Preset: Libx265PresetSlow, Quantization: 30, Output: output, Debug: debug})
		}},
		{"hevc_nvenc", func(light *LightLevel, debug func(string)) error {
			return HEVCNVEncEncodeQP(context.Background(), HEVCNVEncEncodeQPConfig{Input: input, ContentLight: light,
				Preset: NVEncPresetP7, Quantization: 30, Output: output, Debug: debug})
		}},
		{"hevc_vaapi", func(light *LightLevel, debug func(string)) error {
			return HEVCVAAPIEncodeQP(context.Background(), HEVCVAAPIEncodeQPConfig{Input: input, ContentLight: light,
				Quantization: 30, Output: output, Debug: debug})
		}},
		{"hevc_d3d12va", func(light *LightLevel, debug func(string)) error {
			return HEVCD3D12VAEncodeQP(context.Background(), HEVCD3D12VAEncodeQPConfig{Input: input, ContentLight: light,
				Quantization: 30, Output: output, Debug: debug})
		}},
		{"av1_nvenc", func(light *LightLevel, debug func(string)) error {
			return AV1NVEncEncodeQP(context.Background(), AV1NVEncEncodeQPConfig{Input: input, ContentLight: light,
				Preset: NVEncPresetP7, Quantization: 100, Output: output, Debug: debug})
		}},
		{"av1_vaapi", func(light *LightLevel, debug func(string)) error {
			return AV1VAAPIEncodeQP(context.Background(), AV1VAAPIEncodeQPConfig{Input: input, ContentLight: light,
				Quantization: 100, Output: output, Debug: debug})
		}},
		{"libsvtav1", func(light *LightLevel, debug func(string)) error {
			return AV1SVTAV1EncodeQP(context.Background(), AV1SVTAV1EncodeQPConfig{Input: input, ContentLight: light,
				Preset: 3, Quantization: 30, Output: output, Debug: debug})
		}},
	} {
		line := func(light *LightLevel) string {
			t.Helper()
			var lines []string
			if err := tc.encode(light, func(msg string) {
				if strings.HasPrefix(msg, "Encode with: ") { // not the reading of the input's first frame
					lines = append(lines, msg)
				}
			}); err == nil {
				t.Errorf("%s: want the start of %s failing, got no error", tc.name, FFMPEGBinary)
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "Encode with: ") {
				t.Fatalf("%s: want one command line, got %q", tc.name, lines)
			}
			return lines[0]
		}
		without := line(nil)
		if strings.Contains(without, "-content_light") {
			t.Errorf("%s: -content_light without a light level:\n%s", tc.name, without)
		}
		with := line(&LightLevel{MaxContent: 3000, MaxAverage: 150})
		if strings.Count(with, "-content_light") != 1 || !strings.Contains(with, " -content_light 3000,150 ") {
			t.Errorf("%s: want -content_light 3000,150 once:\n%s", tc.name, with)
		}
		if strings.Index(with, "-content_light") > strings.Index(with, " -i ") {
			t.Errorf("%s: -content_light after the -i, an output option there:\n%s", tc.name, with)
		}
		if strings.Replace(with, " -content_light 3000,150", "", 1) != without {
			t.Errorf("%s: the command line differs by more than the option:\n%s\n%s", tc.name, without, with)
		}
		for _, light := range []LightLevel{{MaxContent: 65536}, {MaxAverage: -1}} {
			var lines []string
			if err := tc.encode(&light, func(msg string) { lines = append(lines, msg) }); err == nil || len(lines) != 0 {
				t.Errorf("%s, %+v: want a refusal before ffmpeg starts, got %v and %q", tc.name, light, err, lines)
			}
		}
	}
}

// TestContentLightOption encodes, with sptenc's encoder functions given a light level of 3000 and
// 150, PQ clips declaring a mastering display and no light level, one of 1000 and 400 (FFV1), and,
// where ffmpeg has libx265, one of 0 and 0 and one of 1000 and 0 (lossless HEVC: ffmpeg writes no
// light level holding a 0 into Matroska and reads none from it, where libx265's SEI holds it, the
// decoder giving it to every frame): the container of every encode and every keyframe of its
// bitstream declare 3000 and 150, and the clip's mastering display. Clips of 1 and 40 frames, and
// one of 251 frames declaring none, encoded with two keyframes or more; libx265, libsvtav1, and every
// hardware encoder that encodes here (see hdrStaticHardware).
// Skipped without ffmpeg, ffprobe or FFV1, an encoder skipped where ffmpeg does not have it.
func TestContentLightOption(t *testing.T) {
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
	hdrClipNeeds(t, encoders, "ffv1")
	dir := t.TempDir()
	const mastering = "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)"
	const source = "testsrc2=size=320x192:rate=24,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le"
	clip := func(declares string, frames int) string {
		path := filepath.Join(dir, fmt.Sprintf("clip_%s_%03d.mkv", strings.ReplaceAll(declares, ",", "-"), frames))
		if strings.HasSuffix(declares, ",0") {
			// a value 0: libx265's SEI, lossless, the mastering display in it too
			hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", source, "-frames:v", fmt.Sprint(frames), "-c:v", "libx265",
				"-x265-params", "log-level=error:lossless=1:hdr10=1:max-cll="+declares+":master-display="+mastering, path)
			return path
		}
		args := []string{"-mastering_display:v:0", mastering}
		if declares != "" {
			args = append(args, "-content_light:v:0", declares)
		}
		hdrClipFFmpeg(t, ctx, append(args, "-f", "lavfi", "-i", source, "-frames:v", fmt.Sprint(frames), "-c:v", "ffv1", path)...)
		return path
	}
	reference := clip("", 1)
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: reference})
	if err != nil {
		t.Fatal(err)
	}
	declared, err := ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
	if err != nil || declared.MasteringDisplay.None() || !declared.LightLevel.None() {
		t.Fatalf("the clip declares %+v (%v), want a mastering display alone", declared, err)
	}
	light := LightLevel{MaxContent: 3000, MaxAverage: 150}
	want := HDRSideData{MasteringDisplay: declared.MasteringDisplay, LightLevel: &light}
	type encoder struct {
		name   Encoder
		codec  CodecName
		encode func(input, output string) error
	}
	var all []encoder
	if encoders.Has(string(HEVCEncoderLibx265)) {
		all = append(all, encoder{HEVCEncoderLibx265, CodecVideoHEVC, func(input, output string) error {
			return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, ContentLight: &light,
				Preset: Libx265PresetUltrafast, Quantization: 30, Output: output})
		}})
	}
	if encoders.Has(string(AV1EncoderSVTAV1)) {
		all = append(all, encoder{AV1EncoderSVTAV1, CodecVideoAV1, func(input, output string) error {
			return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, ContentLight: &light,
				Preset: 12, Quantization: 30, Output: output})
		}})
	}
	for _, hardware := range hdrStaticHardware(t, encoders) {
		all = append(all, encoder{hardware.name, hardware.codec, func(input, output string) error {
			return hardware.encode(input, output, &light, nil)
		}})
	}
	if len(all) == 0 {
		t.Skip("neither libx265, libsvtav1 nor a hardware encoder encodes here")
	}
	declaring := []string{"", "1000,400"}
	if encoders.Has(string(HEVCEncoderLibx265)) {
		declaring = append(declaring, "0,0", "1000,0")
	} else {
		t.Logf("ffmpeg has no %s: no clip declaring a light level holding a 0", HEVCEncoderLibx265)
	}
	inputs := map[string]string{}
	for _, declares := range declaring {
		for _, frames := range []int{1, 40} {
			path := clip(declares, frames)
			// what the clip's first frame declares, as the encoders' decoder gives it
			frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			data, err := ReadHDRSideData(frame.SideDataList)
			if err != nil {
				t.Fatal(err)
			}
			// the frame's own values: FrameThenStream would read 0 and 0 as none
			if light := data.LightLevel; declares == "" && light != nil ||
				declares != "" && (light == nil || ContentLightOption(*light) != declares) ||
				data.MasteringDisplay.None() {
				t.Fatalf("clip declaring %q, %d frames: its first frame declares %+v and %+v", declares, frames, light, data.MasteringDisplay)
			}
			inputs[fmt.Sprintf("declaring %q, %d frames", declares, frames)] = path
		}
	}
	// two keyframes or more: no encoder function sets a keyframe interval, and libx265's default is
	// 250 frames
	inputs["251 frames"] = clip("", 251)
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range inputs {
			if !yield(name) {
				return
			}
		}
	})
	for _, e := range all {
		for _, name := range names {
			output := filepath.Join(dir, fmt.Sprintf("encode_%s_%s.mkv", e.name, strings.NewReplacer(" ", "_", "\"", "", ",", "").Replace(name)))
			if err := e.encode(inputs[name], output); err != nil {
				t.Fatalf("%s, %s: %s", e.name, name, err)
			}
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatal(err)
			}
			container, err := ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
			if err != nil {
				t.Fatal(err)
			}
			if !container.LightLevel.Equal(&light) || !container.MasteringDisplay.Equal(want.MasteringDisplay) {
				t.Errorf("%s, %s: the container declares %+v, want %+v", e.name, name, container, want)
			}
			read, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: output, Codec: e.codec})
			if err != nil {
				t.Fatalf("%s, %s: %s", e.name, name, err)
			}
			if name == "251 frames" && len(read) < 2 {
				t.Errorf("%s, %s: %d keyframes, want 2 or more", e.name, name, len(read))
			}
			data := make([]HDRSideData, len(read))
			wanted := make([]HDRSideData, len(read))
			for k, keyframe := range read {
				data[k], wanted[k] = keyframe.Data, want
			}
			checkKeyframes(t, fmt.Sprintf("%s, %s", e.name, name), data, wanted)
		}
	}
}

// TestContentLightProbe runs the probe against the ffmpeg of the tests (which takes the option: 9.0
// and newer), and against a stand-in that says it does not know the option.
func TestContentLightProbe(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	if err := ContentLightProbe(context.Background()); err != nil {
		t.Errorf("the ffmpeg of the tests: %s", err)
	}
	// what ffmpeg prints for an option it does not know, exiting with status 8 (the master build of
	// 2026-12 given -content_light2), with this option's name
	useFakeFFmpeg(t, fakeFFmpegFail, "")
	t.Setenv(fakeFFmpegStderrEnv, "Unrecognized option 'content_light'.\nError splitting the argument list: Option not found\n")
	if err := ContentLightProbe(context.Background()); !errors.Is(err, ErrNoContentLightOption) {
		t.Errorf("an ffmpeg without the option: got %v, want %v", err, ErrNoContentLightOption)
	}
}
