package ffmpeg

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestNVEncKeepsHDRStaticMetadata encodes with sptenc's arguments (HEVCNVEncEncodeQP, told the
// input is PQ, as encode tells it of a PQ source: the function then decides the lookahead) PQ clips
// declaring a mastering display and a light level, and requires every keyframe of each encode to
// carry the clip's values in its own bitstream (KeyframesHDRSideData): FFV1 clips, as sptenc's
// masters are, of 1, 2, 12, 28, 29 and 40 frames and of 251, whose last frame is a keyframe
// (NVENC's default interval of 250 frames, which sptenc keeps), and HEVC clips decoded by NVDEC, as
// the segments of a pre-split directory can be, of 1, 12 and 28 frames. With a lookahead of 32
// frames the keyframes hevc_nvenc encoded once the end of the stream was signalled carried a
// mastering display and a light level of zeros: every one of a clip of 28 frames or fewer, and the
// one on the last frame of the longer clip; the lengths here sit on both sides of that edge, and the
// test fails on exactly those when the function gives a PQ input the lookahead. Skipped
// without ffmpeg, ffprobe, FFV1 or hevc_nvenc, and when hevc_nvenc does not encode on this machine;
// the HEVC clips without libx265.
func TestNVEncKeepsHDRStaticMetadata(t *testing.T) {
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
	hdrClipNeeds(t, encoders, "ffv1", string(HEVCEncoderNVEnc))
	dir := t.TempDir()
	clip := func(frames int, codec ...string) string {
		path := filepath.Join(dir, fmt.Sprintf("clip_%s_%03d.mkv", codec[1], frames))
		hdrClipFFmpeg(t, ctx, append([]string{"-mastering_display:v:0", "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)",
			"-content_light:v:0", "1000,400", "-f", "lavfi", "-i",
			"testsrc2=size=320x192:rate=24,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
			"-frames:v", fmt.Sprint(frames)}, append(codec, path)...)...)
		return path
	}
	ffv1 := []string{"-c:v", "ffv1"}
	// the clip's values, as ffmpeg reads them from the container (the stream's side data, which
	// ffmpeg gives each decoded frame)
	first := clip(1, ffv1...)
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: first})
	if err != nil {
		t.Fatal(err)
	}
	declared, err := ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
	if err != nil || declared.MasteringDisplay.None() || declared.LightLevel.None() {
		t.Fatalf("the clip declares %+v (%v), want a mastering display and a light level", declared, err)
	}
	want := HDRSideData{MasteringDisplay: declared.MasteringDisplay, LightLevel: declared.LightLevel}
	encode := func(name, input string, keyframes int) {
		t.Helper()
		output := filepath.Join(dir, "encode_"+filepath.Base(input))
		if err := HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, PQ: true, Preset: NVEncPresetP7, Quantization: 30, Output: output}); err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		read, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: output, Codec: CodecVideoHEVC})
		if err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		if len(read) != keyframes {
			t.Errorf("%s: %d keyframes, want %d", name, len(read), keyframes)
		}
		data := make([]HDRSideData, len(read))
		wanted := make([]HDRSideData, len(read))
		for k, keyframe := range read {
			data[k], wanted[k] = keyframe.Data, want
		}
		checkKeyframes(t, name, data, wanted)
	}
	// an FFV1 input, as sptenc's masters are, given to the encoder by hwupload
	if err := HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: first, PQ: true, Preset: NVEncPresetP7, Quantization: 30,
		Output: filepath.Join(dir, "probe.mkv")}); err != nil {
		t.Skipf("%s does not encode on this machine: %s", HEVCEncoderNVEnc, err)
	}
	for _, tc := range []struct {
		frames, keyframes int
	}{{1, 1}, {2, 1}, {12, 1}, {28, 1}, {29, 1}, {40, 1}, {251, 2}} {
		input := first
		if tc.frames != 1 {
			input = clip(tc.frames, ffv1...)
		}
		encode(fmt.Sprintf("FFV1, %d frames", tc.frames), input, tc.keyframes)
	}
	// an HEVC input, as the segments of a pre-split directory can be, decoded by NVDEC: its
	// mastering display and light level are its SEI messages, which libx265 writes from the side data
	// ffmpeg gives it
	if !encoders.Has(string(HEVCEncoderLibx265)) {
		t.Skipf("ffmpeg has no %s encoder", HEVCEncoderLibx265)
	}
	for _, frames := range []int{1, 12, 28} {
		encode(fmt.Sprintf("HEVC, %d frames", frames), clip(frames, "-c:v", "libx265", "-x265-params", "log-level=error"), 1)
	}
}
