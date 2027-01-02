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

// TestEncodeChromaLocation checks the location an encode is given to declare, for each kind of pixel
// format and what its input declares.
func TestEncodeChromaLocation(t *testing.T) {
	for _, tc := range []struct {
		pixFmt, location, want string
	}{
		{"yuv420p", "topleft", "topleft"},
		{"yuv420p10le", "left", "left"},
		{"yuv420p10le", "center", "center"},
		{"yuvj420p", "bottom", "bottom"},
		{"yuva420p", "top", "top"},
		{"yuv420p10le", "unspecified", ""},
		{"yuv420p10le", "", ""},
		{"yuv420p10le", "somewhere", ""},
		// pictures an encode converts itself: the location declared is not that of the pictures encoded
		{"yuv422p10le", "topleft", ""},
		{"yuv444p10le", "left", ""},
		{"gbrp16le", "left", ""},
		{"", "left", ""},
	} {
		if got := EncodeChromaLocation(&FFProbeBinaryStream{PixFmt: tc.pixFmt, ChromaLocation: tc.location}); got != tc.want {
			t.Errorf("%s declaring %q: want %q, got %q", tc.pixFmt, tc.location, tc.want, got)
		}
	}
	if got := EncodeChromaLocation(nil); got != "" {
		t.Errorf("no stream: want nothing, got %q", got)
	}
}

// TestChromaLocationFilters checks the bitstream filter written for each location, for HEVC and for AV1,
// and which location AV1 declares for each.
func TestChromaLocationFilters(t *testing.T) {
	for location, want := range map[string][3]string{ // AV1ChromaLocation, hevcChromaLocationBSF, av1ChromaLocationBSF
		"left":        {"left", "hevc_metadata=chroma_sample_loc_type=0", "av1_metadata=chroma_sample_position=vertical"},
		"center":      {"unspecified", "hevc_metadata=chroma_sample_loc_type=1", "av1_metadata=chroma_sample_position=unknown"},
		"topleft":     {"topleft", "hevc_metadata=chroma_sample_loc_type=2", "av1_metadata=chroma_sample_position=colocated"},
		"top":         {"unspecified", "hevc_metadata=chroma_sample_loc_type=3", "av1_metadata=chroma_sample_position=unknown"},
		"bottomleft":  {"unspecified", "hevc_metadata=chroma_sample_loc_type=4", "av1_metadata=chroma_sample_position=unknown"},
		"bottom":      {"unspecified", "hevc_metadata=chroma_sample_loc_type=5", "av1_metadata=chroma_sample_position=unknown"},
		"":            {"", "", ""},
		"unspecified": {"unspecified", "", ""},
	} {
		got := [3]string{AV1ChromaLocation(location), hevcChromaLocationBSF(location), av1ChromaLocationBSF(location)}
		if got != want {
			t.Errorf("%q: want %q, got %q", location, want, got)
		}
	}
}

// chromaClip writes an FFV1 clip of testsrc2 in pixFmt declaring the chroma location given ("" for
// none), its pictures the same whatever the location declared: the label is set after the
// conversion to pixFmt.
func chromaClip(t *testing.T, ctx context.Context, path, size, pixFmt, location string, frames int) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	filters := "testsrc2=size=" + size + ":rate=24000/1001,format=" + pixFmt
	if location != "" {
		filters += ",setparams=chroma_location=" + location
	}
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", filters, "-frames:v", fmt.Sprint(frames), "-c:v", "ffv1", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", path, err, output)
	}
	if got := probeVideo(t, ctx, path).ChromaLocation; got != location {
		t.Fatalf("%s declares the %q chroma location, want %q", path, got, location)
	}
}

// TestFFV1VideoMasterChromaLocation checks that the master of a 4:2:0 source declares the source's
// chroma location and holds the pictures of the conversion of -pix_fmt alone. ffmpeg 9.0.2 wrote
// the master of an 8-bit source declaring none (the conversion to 10 bits dropped it), so that
// libx265 wrote none into its encodes, read as left whatever the source's location. A 4:2:2 source
// is not labelled: its master holds and declares what that conversion gives (see masterChromaLocation).
func TestFFV1VideoMasterChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, tc := range []struct {
		pixFmt, location, want string
	}{
		{"yuv420p", "topleft", "topleft"},
		{"yuv420p", "center", "center"},
		{"yuv420p", "left", "left"},
		{"yuv420p", "", ""},
		{"yuv420p10le", "topleft", "topleft"},
		{"yuv422p10le", "topleft", "the conversion's"},
	} {
		name := tc.pixFmt + "_" + tc.location
		source := filepath.Join(dir, "source_"+name+".mkv")
		chromaClip(t, ctx, source, "320x192", tc.pixFmt, tc.location, 6)
		master := filepath.Join(dir, "master_"+name+".mkv")
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master}); err != nil {
			t.Fatalf("master of %s: %s", name, err)
		}
		converted := filepath.Join(dir, "converted_"+name+".mkv")
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", source,
			"-pix_fmt", "yuv420p10le", "-c:v", "ffv1", converted).CombinedOutput(); err != nil {
			t.Fatalf("failed to convert %s: %s\n%s", name, err, output)
		}
		if framesHash(t, ctx, master) != framesHash(t, ctx, converted) {
			t.Errorf("the master of %s does not hold the pictures of the -pix_fmt conversion", name)
		}
		want := tc.want
		if want == "the conversion's" {
			want = probeVideo(t, ctx, converted).ChromaLocation
		}
		if got := probeVideo(t, ctx, master).ChromaLocation; got != want {
			t.Errorf("the master of %s declares the %q chroma location, want %q", name, got, want)
		}
	}
}

// TestEncodersDeclareChromaLocation encodes, with each encoder function of the CPU, NVENC and VA-API
// encoders, FFV1 clips as sptenc's masters are, 10-bit 4:2:0 declaring the topleft, center and left
// chroma locations, and requires the bitstream of each encode to declare the clip's location, AV1
// unknown for center (see AV1ChromaLocation). hevc_nvenc wrote none (read as left) and av1_nvenc
// unknown, whatever their input; hevc_vaapi none with ffmpeg 9.0.2. Each encoder skipped where ffmpeg
// has none, and one of a GPU when it does not encode on this machine.
func TestEncodersDeclareChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clips := map[string]string{}
	for _, location := range []string{"topleft", "center", "left"} {
		clips[location] = filepath.Join(dir, "clip_"+location+".mkv")
		chromaClip(t, ctx, clips[location], "320x192", "yuv420p10le", location, 12)
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	for _, tc := range []struct {
		encoder Encoder
		codec   CodecName
		encode  func(input, output string) error
	}{
		{HEVCEncoderLibx265, CodecVideoHEVC, func(input, output string) error {
			return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Preset: Libx265PresetMedium, Quantization: 30, Output: output})
		}},
		{AV1EncoderSVTAV1, CodecVideoAV1, func(input, output string) error {
			return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, Preset: 8, Quantization: 30, Output: output})
		}},
		{HEVCEncoderNVEnc, CodecVideoHEVC, func(input, output string) error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7, Quantization: 30, Output: output})
		}},
		{AV1EncoderNVEnc, CodecVideoAV1, func(input, output string) error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7, Quantization: 30, Output: output})
		}},
		{HEVCEncoderVAAPI, CodecVideoHEVC, func(input, output string) error {
			return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Quantization: 30, Output: output})
		}},
		{AV1EncoderVAAPI, CodecVideoAV1, func(input, output string) error {
			return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, Quantization: 30, Output: output})
		}},
	} {
		t.Run(string(tc.encoder), func(t *testing.T) {
			if !encoders.Has(string(tc.encoder)) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			for _, location := range []string{"topleft", "center", "left"} {
				output := filepath.Join(dir, string(tc.encoder)+"_"+location+".mkv")
				if err := tc.encode(clips[location], output); err != nil {
					if tc.encoder != HEVCEncoderLibx265 && tc.encoder != AV1EncoderSVTAV1 {
						encodeFailed(t, tc.encoder, fmt.Errorf("%s: %w", location, err))
					}
					t.Fatalf("%s: %s", location, err)
				}
				frame, err := BitstreamSideData(ctx, BitstreamSideDataConfig{Path: output, Codec: tc.codec, TempDir: dir})
				if err != nil {
					t.Fatalf("%s: %s", location, err)
				}
				want := location
				if tc.codec == CodecVideoAV1 {
					want = AV1ChromaLocation(location)
				}
				got := frame.ChromaLocation
				if got == "" { // ffprobe leaves an unspecified location out
					got = ChromaLocationUnspecified
				}
				if got != want {
					t.Errorf("the encode of a clip declaring %s declares the %q chroma location in its bitstream, want %q",
						location, got, want)
				}
			}
		})
	}
}

// TestVMAFComputeSameChromaLocation checks that VMAF compares pictures, not the places their chroma
// is declared at: a 640x360 clip declaring topleft against the same pictures declaring left scores
// 100 on every frame, either input the reference. ffmpeg's master build of 2026-12 (N-130592)
// resampled the chroma of one input into the other's location before libvmaf (see
// vmafSameChromaLocation); 9.0.2 does not, and passes this test without the relabel.
func TestVMAFComputeSameChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	topleft := filepath.Join(dir, "topleft.mkv")
	left := filepath.Join(dir, "left.mkv")
	chromaClip(t, ctx, topleft, "640x360", "yuv420p10le", "topleft", 12)
	chromaClip(t, ctx, left, "640x360", "yuv420p10le", "left", 12)
	if framesHash(t, ctx, topleft) != framesHash(t, ctx, left) {
		t.Fatal("the two clips do not hold the same pictures")
	}
	for _, pair := range [][2]string{{topleft, left}, {left, topleft}} {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: pair[0], DistortedPath: pair[1], InputFrameRate: "24000/1001", NbFrames: 12,
			ReportPath: filepath.Join(dir, "report.json"),
			Model:      VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Frames) != 12 || report.Pooled.Fidelity.Min != 100 {
			t.Errorf("%s against %s: want 100 on 12 frames, got %+v on %d frames",
				filepath.Base(pair[1]), filepath.Base(pair[0]), report.Pooled.Fidelity, len(report.Frames))
		}
	}
}

// TestHEVCNVEncChromaLocationScore encodes with hevc_nvenc, at sptenc's arguments, a 640x360 clip
// subsampled at topleft, as the master of a topleft source is, and requires the encode to score
// against the clip, frame by frame, what its pictures score: those of the encode decoded and
// declared topleft, the clip's location. The encode declared no location, read as left, and ffmpeg's
// master build of 2026-12 (N-130592) resampled one input's chroma into the other's location before
// libvmaf: on 48 frames the encode scored a harmonic mean of 94.32 where its pictures score 95.38.
// It fails only once both the bitstream filter of HEVCNVEncEncodeQP and vmafSameChromaLocation are
// removed, each alone making the two passes compare the same pictures under the same locations.
// Skipped without hevc_nvenc, and when it does not encode on this machine.
func TestHEVCNVEncChromaLocationScore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	chromaClip(t, ctx, clip, "640x360", "yuv420p10le", "topleft", 24)
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	if !encoders.Has(string(HEVCEncoderNVEnc)) {
		t.Skipf("ffmpeg has no %s encoder", HEVCEncoderNVEnc)
	}
	encode := filepath.Join(dir, "encode.mkv")
	if err := HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: clip, Preset: NVEncPresetP7, Quantization: 30, Output: encode}); err != nil {
		encodeFailed(t, HEVCEncoderNVEnc, err)
	}
	pictures := filepath.Join(dir, "pictures.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", encode,
		"-vf", "setparams=chroma_location=topleft", "-c:v", "ffv1", pictures).CombinedOutput(); err != nil {
		t.Fatalf("failed to decode the encode: %s\n%s", err, output)
	}
	if framesHash(t, ctx, pictures) != framesHash(t, ctx, encode) {
		t.Fatal("the decoded copy does not hold the pictures of the encode")
	}
	scores := map[string][]float64{}
	for _, distorted := range []string{encode, pictures} {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: clip, DistortedPath: distorted, InputFrameRate: "24000/1001", NbFrames: 24,
			ReportPath: filepath.Join(dir, filepath.Base(distorted)+"_vmaf.json"),
			Model:      VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range report.Frames {
			scores[distorted] = append(scores[distorted], frame.Fidelity)
		}
	}
	if !slices.Equal(scores[encode], scores[pictures]) {
		t.Errorf("the encode scored %v, its pictures %v", scores[encode], scores[pictures])
	}
}

// TestVMAFComputeSubsampleChromaLocation scores an RGB clip, and its 4:4:4 conversion, against the
// same pictures converted to 4:2:0 with the chroma sited in the center and declaring it: subsampled
// on the left, the default, the reference scores below 100 on a frame, both inputs being relabelled
// with the same location before libvmaf (see vmafSameChromaLocation); subsampled at the location the
// distorted video declares (VMAFComputeConfig.SubsampleChromaLocation), 100 on every frame. A
// location ffmpeg does not name is refused before ffmpeg runs.
func TestVMAFComputeSubsampleChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	write := func(name string, args ...string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append(append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...),
			"-c:v", "ffv1", path)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to write %s: %s\n%s", name, err, output)
		}
		return path
	}
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	rgb := write("rgb.mkv", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24", "-frames:v", "12",
		"-vf", "format=gbrp10le,setparams=color_primaries=bt709:color_trc=bt709")
	full := write("yuv444.mkv", "-i", rgb, "-vf", "scale=out_color_matrix=bt709:out_range=tv,format=yuv444p10le",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
	center := write("center.mkv", "-i", rgb, "-vf", "scale=out_color_matrix=bt709:out_range=tv:out_chroma_loc=center,format=yuv420p10le",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
	if got := probeVideo(t, ctx, center).ChromaLocation; got != "center" {
		t.Fatalf("the distorted video declares the %q chroma location, want center", got)
	}
	score := func(reference string, rgbToYUV YUVMatrix, location string) (VMAFPooledMetric, int, error) {
		t.Helper()
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: reference, ReferenceRGBToYUV: rgbToYUV, DistortedPath: center, SubsampleChromaLocation: location,
			InputFrameRate: "24", NbFrames: 12, ReportPath: filepath.Join(dir, "report.json"),
			Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		return report.Pooled.Fidelity, len(report.Frames), err
	}
	for _, reference := range []struct {
		name     string
		path     string
		rgbToYUV YUVMatrix
	}{{"RGB", rgb, YUVMatrixBT709}, {"4:4:4", full, ""}} {
		left, _, err := score(reference.path, reference.rgbToYUV, "")
		if err != nil {
			t.Fatal(err)
		}
		if left.Min >= 100 {
			t.Errorf("%s reference subsampled on the left: want a frame below 100, got %+v", reference.name, left)
		}
		sited, frames, err := score(reference.path, reference.rgbToYUV, "center")
		if err != nil {
			t.Fatal(err)
		}
		if frames != 12 || sited.Min != 100 {
			t.Errorf("%s reference subsampled in the center: want 100 on 12 frames, got %+v on %d frames", reference.name, sited, frames)
		}
	}
	if _, _, err := score(rgb, YUVMatrixBT709, "middle"); err == nil || !strings.Contains(err.Error(), `invalid chroma location "middle"`) {
		t.Errorf("want the location middle refused, got %v", err)
	}
}

// TestVMAFCompute422ReferenceSitedAsItsEncode scores the libx265 encode of a 640x360 clip,
// 4:2:2 declaring the topleft chroma location, against the clip, which the pass converts to the
// encode's 4:2:0 in its graph (see VMAFCompute), and against the clip converted beforehand by
// ffmpeg's -pix_fmt as the encode was: the two must score the same on every frame. The relabel of
// the chroma location must come after that conversion (see vmafSameChromaLocation): moved to the
// start of each input's chain, ffmpeg's master build of 2026-12 (N-130592) converted the clip
// from an unspecified location, and the harmonic mean against it fell from 97.015266 to 96.054881,
// where the clip converted beforehand still scores 97.015266. ffmpeg 9.0.2, whose conversion of
// 4:2:2 does not read the location, scores 96.967926 against both, either way. Skipped without
// libx265.
func TestVMAFCompute422ReferenceSitedAsItsEncode(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	chromaClip(t, ctx, clip, "640x360", "yuv422p10le", "topleft", 12)
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	if !encoders.Has(string(HEVCEncoderLibx265)) {
		t.Skipf("ffmpeg has no %s encoder", HEVCEncoderLibx265)
	}
	encode := filepath.Join(dir, "encode.mkv")
	if err = HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: clip, Preset: Libx265PresetMedium, Quantization: 30, Output: encode}); err != nil {
		t.Fatal(err)
	}
	converted := filepath.Join(dir, "converted.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip,
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1", converted).CombinedOutput(); err != nil {
		t.Fatalf("failed to convert the clip: %s\n%s", err, output)
	}
	scores := map[string][]float64{}
	for _, reference := range []string{clip, converted} {
		report, err := VMAFCompute(ctx, VMAFComputeConfig{
			ReferencePath: reference, DistortedPath: encode, InputFrameRate: "24000/1001", NbFrames: 12,
			ReportPath: filepath.Join(dir, filepath.Base(reference)+"_vmaf.json"),
			Model:      VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
		})
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range report.Frames {
			scores[reference] = append(scores[reference], frame.Fidelity)
		}
		t.Logf("against %s: %+v", filepath.Base(reference), report.Pooled.Fidelity)
	}
	if !slices.Equal(scores[clip], scores[converted]) {
		t.Errorf("against the 4:2:2 clip the encode scored %v, against the clip converted as it was %v", scores[clip], scores[converted])
	}
}
