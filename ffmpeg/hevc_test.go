package ffmpeg

import (
	"context"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// TestHEVCVideoToolboxEncodeQPOneAtATime checks that the hevc_videotoolbox encodes of the process
// never overlap (see HEVCVideoToolboxEncodeQP), through an ffmpeg that fails when another one runs
// (the test binary, fakeFFmpegLock).
func TestHEVCVideoToolboxEncodeQPOneAtATime(t *testing.T) {
	dir := t.TempDir()
	running := filepath.Join(dir, "running")
	useFakeFFmpeg(t, fakeFFmpegLock, running)
	ffprobeBinary := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = ffprobeBinary })
	FFProbeBinary = FFMPEGBinary // the encodes read the first frame of their input, which does not exist
	// The fake does fail one of two runs at once
	first, second := exec.Command(FFMPEGBinary), exec.Command(FFMPEGBinary)
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	firstErr, secondErr := first.Wait(), second.Wait()
	if (firstErr == nil) == (secondErr == nil) {
		t.Fatalf("the fake ffmpeg should fail exactly one of two runs at once, got %v and %v", firstErr, secondErr)
	}
	// Encodes started together run one after the other
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = HEVCVideoToolboxEncodeQP(context.Background(), HEVCVideoToolboxEncodeQPConfig{
				// the input is only probed, by the fake
				Input:        filepath.Join(dir, "segment.mkv"),
				Output:       filepath.Join(dir, fmt.Sprintf("encode_%d.mkv", i)),
				Quantization: 39,
				RuntimeError: func(error) {},
			})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("encode %d ran at the same time as another one: %v", i, err)
		}
	}
}

// TestHEVCVideoToolboxEncodeQPNot10Bit encodes, for real, the inputs VideoToolbox decodes that are
// not 10-bit: 8-bit H.264, 8-bit HEVC and 12-bit HEVC, 24 frames each. The frames ffmpeg hands the
// filters are in memory whichever decoder gave them (see HEVCVideoToolboxEncodeQP), and a chain
// taking them for hardware frames fails every one of the three. And 10-bit gray, in HEVC and in
// FFV1, and 10-bit YUV with an alpha channel, in FFV1, which ffmpeg converts to 8 bits when the chain
// names no format, failing the encode. Each
// encode must hold its input's frames at its input's times, in 10 bits, the gray ones with the luma
// of their input within the loss of an encode and a neutral chroma. Skipped without
// hevc_videotoolbox, and a case without the encoder of its clip.
func TestHEVCVideoToolboxEncodeQPNot10Bit(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	if !encoders.Has(string(HEVCEncoderVideoToolbox)) {
		t.Skipf("ffmpeg has no %s encoder", HEVCEncoderVideoToolbox)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, encoder, pixFmt string
	}{
		{"8-bit H.264", "libx264", "yuv420p"},
		{"8-bit HEVC", "libx265", "yuv420p"},
		{"12-bit HEVC", "libx265", "yuv420p12le"},
		{"10-bit gray HEVC", "libx265", "gray10le"},
		{"10-bit gray FFV1", "ffv1", "gray10le"},
		{"10-bit 4:2:0 FFV1 with alpha", "ffv1", "yuva420p10le"},
		{"10-bit 4:2:2 FFV1 with alpha", "ffv1", "yuva422p10le"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !encoders.Has(tc.encoder) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			input := filepath.Join(dir, tc.encoder+"_"+tc.pixFmt+".mkv")
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
				"testsrc2=size=320x192:rate=24", "-frames:v", "24", "-pix_fmt", tc.pixFmt, "-c:v", tc.encoder, input).CombinedOutput(); err != nil {
				t.Fatalf("failed to write %s: %s\n%s", input, err, output)
			}
			if got := probeVideo(t, ctx, input); got.PixFmt != tc.pixFmt || IsVideoToolboxDecCompatible(got.CodecName) != (tc.encoder != "ffv1") {
				t.Fatalf("the input holds %s %s pictures, want %s ones, of a codec given to VideoToolbox unless FFV1", got.CodecName, got.PixFmt, tc.pixFmt)
			}
			encode := filepath.Join(dir, "encode_"+filepath.Base(input))
			if err := HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, Quantization: 50, Output: encode, FromZero: true,
				RuntimeError: func(err error) { t.Errorf("ffmpeg said: %s", err) }}); err != nil {
				t.Fatal(err)
			}
			if want, got := videoTimes(t, input), videoTimes(t, encode); len(want) != 24 || !slices.Equal(got, want) {
				t.Errorf("the encode holds %d frames at %v, its input %d at %v", len(got), got, len(want), want)
			}
			if got := probeVideo(t, ctx, encode).PixFmt; got != "yuv420p10le" {
				t.Errorf("the encode holds %s pictures, want yuv420p10le", got)
			}
			if tc.pixFmt == "gray10le" {
				checkGrayEncode(t, ctx, input, encode)
			}
		})
	}
}

// TestHEVCVideoToolboxTakes checks which frames the encoder is given as they are: the 10-bit YUV ones, and
// no other, a format that is not known among them.
func TestHEVCVideoToolboxTakes(t *testing.T) {
	for pixFmt, want := range map[string]bool{
		"p010le": true, "p210le": true, "yuv420p10le": true, "yuv420p10be": true, "yuv422p10le": true, "yuv440p10le": true, "yuv444p10le": true,
		"": false, "nv12": false, "yuv420p": false, "yuv410p": false, "yuv420p12le": false, "yuv420p9le": false, "gray10le": false, "gbrp10le": false,
		"yuva420p10le": false, "yuva422p10le": false, "yuva444p10le": false, "gbrap10le": false, "y210le": false, "new10le": false,
	} {
		if got := hevcVideoToolboxTakes(pixFmt); got != want {
			t.Errorf("%q: want %t, got %t", pixFmt, want, got)
		}
	}
}

// checkGrayEncode compares the pictures of encode, 10-bit in limited range, with those of its input,
// 10-bit gray in full range, brought to the limited range: the mean absolute difference of their luma
// must stay under 8 codes of 1023, the loss of an encode, where levels left in full range are more than
// 30 away, and every chroma sample of the encode must be 512, no colour, within 1.
func checkGrayEncode(t *testing.T, ctx context.Context, input, encode string) {
	t.Helper()
	decode := func(path, format string) (codes []uint16) {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
			"-fps_mode", "passthrough", "-pix_fmt", format, "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatalf("failed to decode %s: %s", path, err)
		}
		for i := 0; i+1 < len(output); i += 2 {
			codes = append(codes, binary.LittleEndian.Uint16(output[i:]))
		}
		return
	}
	if in, out := probeVideo(t, ctx, input).ColorRange, probeVideo(t, ctx, encode).ColorRange; in != "pc" || out != "tv" {
		t.Fatalf("want a full range input and a limited range encode, got %q and %q", in, out)
	}
	const luma, frame = 320 * 192, 320 * 192 * 3 / 2
	want, got := decode(input, "gray10le"), decode(encode, "yuv420p10le")
	if len(want) == 0 || len(got)/frame != len(want)/luma {
		t.Fatalf("%d samples decoded from the input, %d from its encode", len(want), len(got))
	}
	var difference, coloured int
	for i, code := range got {
		if at := i % frame; at < luma {
			limited := 64 + (int(want[i/frame*luma+at])*876+511)/1023
			difference += max(int(code), limited) - min(int(code), limited)
		} else if code < 511 || code > 513 {
			coloured++
		}
	}
	mean := float64(difference) / float64(len(want))
	if mean >= 8 {
		t.Errorf("the luma of the encode differs from its input's by %.2f codes of 1023 on average, want under 8", mean)
	}
	if coloured > 0 {
		t.Errorf("%d chroma samples of the encode of gray pictures hold a colour", coloured)
	}
}

// TestHEVCVideoToolboxFilterChain holds the filters of HEVCVideoToolboxEncodeQP for the kinds of
// input it tells apart, read from the command line its Debug callback gives: the timestamps alone
// for a 10-bit input, decoded by VideoToolbox (HEVC) or not (FFV1), and the conversion to p010le
// after them for any other, a gray one of 10 bits included. The clips are made and probed for real, then ffmpeg is a path that does
// not exist (the command line is given before it starts): the test needs no VideoToolbox. Skipped
// without ffmpeg or ffprobe, and a case without the encoder of its clip.
func TestHEVCVideoToolboxFilterChain(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	timestamps := encodeTimestamps(true)
	for _, tc := range []struct {
		encoder, pixFmt string
		hardware        bool
		want            string
	}{
		{"libx264", "yuv420p", true, timestamps + ",format=p010le"},
		{"libx265", "yuv420p", true, timestamps + ",format=p010le"},
		{"libx265", "yuv420p12le", true, timestamps + ",format=p010le"},
		{"libx265", "yuv420p10le", true, timestamps},
		{"ffv1", "yuv420p", false, timestamps + ",format=p010le"},
		{"ffv1", "yuv420p10le", false, timestamps},
		{"ffv1", "yuv422p10le", false, timestamps},
		{"libx265", "gray10le", true, timestamps + ",format=p010le"},
		{"ffv1", "gray10le", false, timestamps + ",format=p010le"},
		{"ffv1", "yuv440p10le", false, timestamps},
		{"ffv1", "yuv444p10le", false, timestamps},
		{"ffv1", "yuva420p10le", false, timestamps + ",format=p010le"},
		{"ffv1", "yuva422p10le", false, timestamps + ",format=p010le"},
	} {
		t.Run(tc.encoder+" "+tc.pixFmt, func(t *testing.T) {
			if !encoders.Has(tc.encoder) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			dir := t.TempDir()
			input := filepath.Join(dir, "input.mkv")
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
				"testsrc2=size=320x192:rate=24", "-frames:v", "2", "-pix_fmt", tc.pixFmt, "-c:v", tc.encoder, input).CombinedOutput(); err != nil {
				t.Fatalf("failed to write %s: %s\n%s", input, err, output)
			}
			ffmpegBinary := FFMPEGBinary
			t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
			FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
			var command string
			if err := HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, Quantization: 50, FromZero: true,
				Output: filepath.Join(dir, "encode.mkv"), Debug: func(msg string) {
					if strings.HasPrefix(msg, "Encode with: ") {
						command = msg
					}
				}}); err == nil {
				t.Errorf("want the start of %s failing, got no error", FFMPEGBinary)
			}
			if want := shellescape.QuoteCommand([]string{"-vf", tc.want, "-map"}); !strings.Contains(command, want) {
				t.Errorf("want %s in\n%s", want, command)
			}
			if got := strings.Contains(command, "-hwaccel"); got != tc.hardware {
				t.Errorf("want the input decoded by VideoToolbox: %t, got %t in\n%s", tc.hardware, got, command)
			}
		})
	}
}

// TestHEVCD3D12VACommand reads the command line of HEVCD3D12VAEncodeQP, given to its Debug callback before
// an ffmpeg that does not exist fails to start, for an input the GPU decodes and one it does not: the
// frames in memory (no -hwaccel_output_format), in 10 bits whatever they are, then uploaded, and the number
// of B-frames written out, 2 or none, whichever is asked. An input that can not be probed is taken for one the CPU decodes. The test needs no GPU.
// Skipped without ffmpeg or ffprobe, and a case without the encoder of its clip.
func TestHEVCD3D12VACommand(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	filters := shellescape.QuoteCommand([]string{"-vf", encodeTimestamps(true) + ",format=p010le,hwupload", "-map"})
	for _, tc := range []struct {
		encoder, pixFmt string
		hardware        bool
	}{
		{"libx264", "yuv420p", true},
		{"libx265", "yuv420p10le", true},
		{"ffv1", "yuv420p10le", false},
		{"ffv1", "gray10le", false},
	} {
		t.Run(tc.encoder+" "+tc.pixFmt, func(t *testing.T) {
			if !encoders.Has(tc.encoder) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			dir := t.TempDir()
			input := filepath.Join(dir, "input.mkv")
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
				"testsrc2=size=320x192:rate=24", "-frames:v", "2", "-pix_fmt", tc.pixFmt, "-c:v", tc.encoder, input).CombinedOutput(); err != nil {
				t.Fatalf("failed to write %s: %s\n%s", input, err, output)
			}
			ffmpegBinary := FFMPEGBinary
			t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
			FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
			for _, noBFrames := range []bool{false, true} {
				var command string
				if err := HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: input, NoBFrames: noBFrames, Quantization: 27, FromZero: true,
					Output: filepath.Join(dir, "encode.mkv"), Debug: func(msg string) { command = msg }}); err == nil {
					t.Errorf("want the start of %s failing, got no error", FFMPEGBinary)
				}
				bFrames := " -bf 2 "
				if noBFrames {
					bFrames = " -bf 0 "
				}
				for _, want := range []string{filters, bFrames} {
					if !strings.Contains(command, want) {
						t.Errorf("want %s in\n%s", want, command)
					}
				}
				if strings.Contains(command, "-hwaccel_output_format") {
					t.Errorf("want the frames decoded brought back to memory in\n%s", command)
				}
				if got := strings.Contains(command, " -hwaccel d3d12va "); got != tc.hardware {
					t.Errorf("want the input decoded by the GPU: %t, got %t in\n%s", tc.hardware, got, command)
				}
			}
		})
	}
}

// TestHEVCD3D12VAEncodeQP encodes, for real, 24 frames of each kind of input: decoded by the GPU or by
// the CPU, in 8, 10 and 12 bits, gray, with an alpha channel, and coded larger than shown (the pictures of
// 320x180 of libx264 are coded on 192 lines), which the encoder refuses when they stay on the GPU. The
// probe says whether they go with B-frames, and is right: a wrong answer fails every encode on an NVIDIA
// GPU. Each encode must hold its input's frames at its input's times, in 10 bits, the gray ones with the
// luma of their input within the loss of an encode and a neutral chroma. Skipped where the encoder does
// not work (d3d12vaBFramesHere).
func TestHEVCD3D12VAEncodeQP(t *testing.T) {
	ctx := context.Background()
	noBFrames := d3d12vaBFramesHere(t)
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, encoder, pixFmt, size string
	}{
		{"8-bit H.264", "libx264", "yuv420p", "320x192"},
		{"8-bit H.264 coded larger than shown", "libx264", "yuv420p", "320x180"},
		{"10-bit H.264", "libx264", "yuv420p10le", "320x180"},
		{"8-bit HEVC", "libx265", "yuv420p", "320x180"},
		{"10-bit HEVC", "libx265", "yuv420p10le", "320x180"},
		{"10-bit HEVC coded larger than shown", "hevc_nvenc", "p010le", "320x180"},
		{"12-bit HEVC", "libx265", "yuv420p12le", "320x192"},
		{"10-bit FFV1", "ffv1", "yuv420p10le", "320x180"},
		{"10-bit FFV1 with alpha", "ffv1", "yuva420p10le", "320x192"},
		{"10-bit gray HEVC", "libx265", "gray10le", "320x192"},
		{"10-bit gray FFV1", "ffv1", "gray10le", "320x192"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !encoders.Has(tc.encoder) {
				t.Skipf("ffmpeg has no %s encoder", tc.encoder)
			}
			input := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".mkv")
			if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
				"testsrc2=size="+tc.size+":rate=24", "-frames:v", "24", "-pix_fmt", tc.pixFmt, "-c:v", tc.encoder, input).CombinedOutput(); err != nil {
				if tc.encoder == string(HEVCEncoderNVEnc) {
					t.Skipf("%s does not encode on this machine: %s\n%s", tc.encoder, err, output)
				}
				t.Fatalf("failed to write %s: %s\n%s", input, err, output)
			}
			encode := filepath.Join(dir, "encode_"+filepath.Base(input))
			if err := HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: input, NoBFrames: noBFrames, Quantization: 20, Output: encode, FromZero: true,
				RuntimeError: func(err error) { t.Errorf("ffmpeg said: %s", err) }}); err != nil {
				t.Fatal(err)
			}
			if want, got := videoTimes(t, input), videoTimes(t, encode); len(want) != 24 || !slices.Equal(got, want) {
				t.Errorf("the encode holds %d frames at %v, its input %d at %v", len(got), got, len(want), want)
			}
			if got := probeVideo(t, ctx, encode).PixFmt; got != "yuv420p10le" {
				t.Errorf("the encode holds %s pictures, want yuv420p10le", got)
			}
			if tc.pixFmt == "gray10le" {
				checkGrayEncode(t, ctx, input, encode)
			}
		})
	}
}

// TestNVEncLookahead checks the command lines of the NVENC encode functions, read from their Debug
// callback (see HEVCNVEncEncodeQP): -rc-lookahead 32 with hevc_nvenc, at a QP and in lossless, and with
// av1_nvenc, for an input that can not be probed, an SDR one and a PQ one alike: what a lookahead does to
// the HDR metadata of hevc_nvenc is mended in the file (see planHDRStatic). ffmpeg is a path that does
// not exist, the command line being given before it starts, so the test needs no GPU. The two clips are
// left out without ffmpeg or ffprobe.
func TestNVEncLookahead(t *testing.T) {
	dir := t.TempDir()
	inputs := map[string]string{"no probe": filepath.Join(dir, "missing.mkv")}
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Logf("no clip: %s", err)
	} else if _, err := exec.LookPath(FFProbeBinary); err != nil {
		t.Logf("no clip: %s", err)
	} else {
		for _, transfer := range []string{"smpte2084", "bt709"} {
			path := filepath.Join(dir, transfer+".mkv")
			hdrClipFFmpeg(t, t.Context(), "-f", "lavfi", "-i",
				"testsrc2=size=64x64:rate=24,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv,format=yuv420p10le",
				"-frames:v", "2", "-c:v", "ffv1", path)
			stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			if video := stats.VideoTrackSkippingCovers(); video == nil || video.ColorTransfer != transfer {
				t.Fatalf("%s declares %+v, want the transfer %s", path, video, transfer)
			}
			inputs[transfer] = path
		}
	}
	ffmpegBinary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
	FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
	output := filepath.Join(dir, "encode.mkv")
	for _, tc := range []struct {
		name   string
		encode func(input string, debug func(string)) error
	}{
		{"hevc_nvenc, QP 30", func(input string, debug func(string)) error {
			return HEVCNVEncEncodeQP(t.Context(), HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7,
				Quantization: 30, Output: output, Debug: debug})
		}},
		{"hevc_nvenc, lossless", func(input string, debug func(string)) error {
			return HEVCNVEncEncodeQP(t.Context(), HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7,
				Quantization: HEVCLossless, Output: output, Debug: debug})
		}},
		{"av1_nvenc, QP 100", func(input string, debug func(string)) error {
			return AV1NVEncEncodeQP(t.Context(), AV1NVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7,
				Quantization: 100, Output: output, Debug: debug})
		}},
	} {
		for name, input := range inputs {
			name = tc.name + ", " + name
			var lines []string
			if err := tc.encode(input, func(msg string) {
				if strings.HasPrefix(msg, "Encode with: ") { // not the reading of the input's first frame
					lines = append(lines, msg)
				}
			}); err == nil {
				t.Errorf("%s: want the start of %s failing, got no error", name, FFMPEGBinary)
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "Encode with: ") {
				t.Fatalf("%s: want one command line, got %q", name, lines)
			}
			if depths := lookaheadDepths(lines[0]); !slices.Equal(depths, []string{"32"}) {
				t.Errorf("%s: want -rc-lookahead 32 once, got %q in\n%s", name, depths, lines[0])
			}
		}
	}
}

// lookaheadDepths returns the value given after each -rc-lookahead argument of a command line, as
// getPrintableCMDLine prints it (the arguments of the NVENC tests holding no space).
func lookaheadDepths(line string) (depths []string) {
	args := strings.Fields(line)
	for i, arg := range args {
		if arg == "-rc-lookahead" {
			if i+1 < len(args) {
				depths = append(depths, args[i+1])
			} else {
				depths = append(depths, "")
			}
		}
	}
	return
}
