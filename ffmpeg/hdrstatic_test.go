package ffmpeg

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hdrStaticHardwareEncoder is a hardware encoder of the machine of the test: encode runs its function with sptenc's
// arguments, on input, declaring light when it is not nil.
type hdrStaticHardwareEncoder struct {
	name   Encoder
	codec  CodecName
	encode func(input, output string, light *LightLevel, debug func(string)) error
}

// hdrStaticHardware gives the hardware encoders that encode on this machine, each tried on a clip that declares no
// static metadata: every one planHDRStatic is there for, so that a machine with another GPU runs the tests on its own.
// The others are logged with what they say, and one that encodes on the machine but not with sptenc's arguments fails
// the test (see plainEncode). hevc_d3d12va gets the B-frames its GPU takes, as in a run.
func hdrStaticHardware(t *testing.T, encoders EncodersInfo) (hardware []hdrStaticHardwareEncoder) {
	t.Helper()
	ctx := t.Context()
	var noBFrames bool
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	hdrClipFFmpeg(t, ctx, "-f", "lavfi", "-i", "color=gray:size=320x192:rate=24,format=yuv420p10le", "-frames:v", "2", "-c:v", "ffv1", clip)
	for _, encoder := range []hdrStaticHardwareEncoder{
		{HEVCEncoderNVEnc, CodecVideoHEVC, func(input, output string, light *LightLevel, debug func(string)) error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, ContentLight: light, Preset: NVEncPresetP7,
				Quantization: 30, Output: output, FromZero: true, Debug: debug})
		}},
		{HEVCEncoderVAAPI, CodecVideoHEVC, func(input, output string, light *LightLevel, debug func(string)) error {
			return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, ContentLight: light, Quantization: 30, Output: output,
				FromZero: true, Debug: debug})
		}},
		{HEVCEncoderD3D12VA, CodecVideoHEVC, func(input, output string, light *LightLevel, debug func(string)) error {
			return HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: input, ContentLight: light, NoBFrames: noBFrames,
				Quantization: 30, Output: output, FromZero: true, Debug: debug})
		}},
		{HEVCEncoderVideoToolbox, CodecVideoHEVC, func(input, output string, light *LightLevel, debug func(string)) error {
			return HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, ContentLight: light, Quantization: 50,
				Output: output, FromZero: true, Debug: debug})
		}},
		{AV1EncoderNVEnc, CodecVideoAV1, func(input, output string, light *LightLevel, debug func(string)) error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, ContentLight: light, Preset: NVEncPresetP7,
				Quantization: 100, Output: output, FromZero: true, Debug: debug})
		}},
		{AV1EncoderVAAPI, CodecVideoAV1, func(input, output string, light *LightLevel, debug func(string)) error {
			return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, ContentLight: light, Quantization: 100, Output: output,
				FromZero: true, Debug: debug})
		}},
	} {
		if !encoders.Has(string(encoder.name)) {
			t.Logf("ffmpeg has no %s", encoder.name)
			continue
		}
		output := filepath.Join(dir, "encode.mkv")
		if encoder.name == HEVCEncoderD3D12VA {
			answer, err := HEVCD3D12VABFramesProbe(ctx, HEVCD3D12VABFramesProbeConfig{Width: 320, Height: 192, Dir: dir})
			if err != nil {
				t.Logf("%s does not encode on this machine: %s", encoder.name, err)
				continue
			}
			noBFrames = answer.Off
		}
		if err := encoder.encode(clip, output, nil, nil); err != nil {
			if missing := plainEncode(t, encoder.name); missing != nil {
				t.Logf("%s does not encode on this machine: %s (%s)", encoder.name, err, missing)
			} else {
				t.Errorf("%s encodes on this machine, and not with sptenc's arguments: %s", encoder.name, err)
			}
			continue
		}
		hardware = append(hardware, encoder)
	}
	return
}

// hdrStaticClip makes a PQ clip of frames declaring a mastering display and a light level, in the codec whose
// arguments are given.
func hdrStaticClip(t *testing.T, path string, frames int, codec ...string) string {
	t.Helper()
	hdrClipFFmpeg(t, t.Context(), append([]string{"-mastering_display:v:0", "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)",
		"-content_light:v:0", "1000,400", "-f", "lavfi", "-i",
		"testsrc2=size=320x192:rate=24,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv:chroma_location=topleft,format=yuv420p10le",
		"-frames:v", fmt.Sprint(frames)}, append(codec, path)...)...)
	return path
}

// hdrStaticPackets gives the packets of a file as ffprobe lists them, their times and flags, then the checksum of
// every picture they decode to.
func hdrStaticPackets(t *testing.T, path string) (packets, pictures string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), FFProbeBinary, "-loglevel", "error", "-select_streams", "V:0",
		"-show_entries", "packet=pts,dts,duration,flags", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
		"-fps_mode", "passthrough", "-f", "framemd5", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(output), string(decoded)
}

// hdrStaticCaptions names the clip of hdrStaticCaptionsClip.
const hdrStaticCaptions = "HEVC, captions"

// hdrStaticCaptionsClip makes in dir a clip as hdrStaticClip's, in HEVC, each picture holding its own captions, as an
// SEI message of CEA-708 (ATSC A/53) before its first slice: no filter nor encoder of ffmpeg makes some.
func hdrStaticCaptionsClip(t *testing.T, dir string, frames int) string {
	t.Helper()
	raw, path := filepath.Join(dir, "captions.hevc"), filepath.Join(dir, "captions.mkv")
	hdrStaticClip(t, raw, frames, "-c:v", "libx265", "-x265-params", "log-level=error:bframes=0")
	stream, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	var with []byte
	pictures := 0
	for _, unit := range bytes.Split(stream, []byte{0, 0, 1})[1:] {
		unit = bytes.TrimRight(unit, "\x00")              // of the next start code, on 4 bytes
		if hevcUnitType(unit) < 32 && unit[2]&0x80 != 0 { // the first slice of a picture
			captions := []byte{0xb5, 0, 0x31, 'G', 'A', '9', '4', 3, 0x42, 0xff, 0xfc, 0x41 + byte(pictures), 0x42, 0xfd, 0x50, 0x51, 0xff}
			with = append(append(append(with, 0, 0, 0, 1, hevcNALUnitPrefixSEI<<1, 1, 4, byte(len(captions))), captions...), 0x80)
			pictures++
		}
		with = append(append(with, 0, 0, 0, 1), unit...)
	}
	if pictures != frames {
		t.Fatalf("%d pictures in the stream, want %d", pictures, frames)
	}
	if err = os.WriteFile(raw, with, 0o644); err != nil {
		t.Fatal(err)
	}
	hdrClipFFmpeg(t, t.Context(), "-framerate", "24", "-f", "hevc", "-i", raw, "-c", "copy", path)
	if got := strings.Count(hdrStaticReadCaptions(t, path), "\n"); got != frames {
		t.Fatalf("captions on %d pictures of the clip, want %d", got, frames)
	}
	return path
}

// hdrStaticReadCaptions gives the captions a file decodes to, one line for each picture holding some, in their order.
func hdrStaticReadCaptions(t *testing.T, path string) (captions string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "movie="+filepath.Base(path)+"[out+subcc]",
		"-map", "0:1", "-c", "copy", "-f", "framemd5", "-")
	cmd.Dir = filepath.Dir(path) // the path would need the escapes of a filter
	list, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(list)) {
		if !strings.HasPrefix(line, "#") { // stream, times, size, checksum
			captions += line[strings.LastIndexByte(line, ',')+1:]
		}
	}
	return
}

// TestHardwareEncodersKeepHDRStaticMetadata encodes PQ clips declaring a mastering display and a light level with
// sptenc's arguments and each hardware encoder of the machine (hdrStaticHardware), and requires every keyframe of each
// encode to carry the clip's values in its own bitstream (KeyframesHDRSideData), its container to declare them, and
// the packets and the pictures to be those the encoder wrote. FFV1 clips, as sptenc's masters are, of 1 to 300
// frames, on both sides of the last 28 frames hevc_nvenc writes zeros in and of the 250 frames between two keyframes;
// and HEVC clips the GPU may decode, as the segments of a pre-split directory can be. The caller gives no value: they
// are read from the clip.
//
// An encoder that passes here may be added to hdrStaticEncoders, in cmd/sptenc.
//
// The encodes are read before sptenc writes in them too. Where every keyframe holds the right values already, the
// encoder needs nothing any more with this ffmpeg and this driver: a part of the test named for it is skipped,
// saying so. It fails for none. Nor for an encoder whose function no longer writes them: its keyframes are read
// as those of the others, and that part says that nothing was written.
//
// One of the HEVC clips holds captions, one on each picture: those the encoder writes are still there after sptenc's
// writing. The NVENC encoders write them; hevc_d3d12va and hevc_videotoolbox write none (seen with ffmpeg 9.1).
//
// Skipped without ffmpeg, ffprobe, FFV1 or any hardware encoder that encodes here; the HEVC clips without libx265.
func TestHardwareEncodersKeepHDRStaticMetadata(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(t.Context())
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	hdrClipNeeds(t, encoders, "ffv1")
	hardware := hdrStaticHardware(t, encoders)
	if len(hardware) == 0 {
		t.Skip("no hardware encoder encodes on this machine")
	}
	dir := t.TempDir()
	type input struct {
		name, path        string
		frames, keyframes int
	}
	var inputs []input
	for _, frames := range []int{1, 2, 12, 28, 29, 40, 251, 300} {
		name := fmt.Sprintf("FFV1, %d frames", frames)
		inputs = append(inputs, input{name, hdrStaticClip(t, filepath.Join(dir, fmt.Sprintf("ffv1_%d.mkv", frames)), frames, "-c:v", "ffv1"), frames, 1 + (frames-1)/250})
	}
	if encoders.Has(string(HEVCEncoderLibx265)) {
		for _, frames := range []int{1, 12, 28} {
			name := fmt.Sprintf("HEVC, %d frames", frames)
			inputs = append(inputs, input{name, hdrStaticClip(t, filepath.Join(dir, fmt.Sprintf("hevc_%d.mkv", frames)), frames,
				"-c:v", "libx265", "-x265-params", "log-level=error"), frames, 1})
		}
		inputs = append(inputs, input{hdrStaticCaptions, hdrStaticCaptionsClip(t, dir, 12), 12, 1})
	} else {
		t.Logf("ffmpeg has no %s: no HEVC clip", HEVCEncoderLibx265)
	}
	declares := func(path string) HDRSideData { // in its container
		stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		data, err := ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	want := declares(inputs[0].path)
	if want.MasteringDisplay.None() || want.LightLevel.None() {
		t.Fatalf("the clip declares %+v, want a mastering display and a light level", want)
	}
	for _, encoder := range hardware {
		t.Run(string(encoder.name), func(t *testing.T) {
			// the encode as ffmpeg made it, set aside before anything is written in it
			writer, before := writeHDRStatic, filepath.Join(t.TempDir(), "before.mkv")
			t.Cleanup(func() { writeHDRStatic = writer })
			writeHDRStatic = func(ctx context.Context, path string, codec CodecName, data HDRSideData) (int, error) {
				content, err := os.ReadFile(path)
				if err == nil {
					err = os.WriteFile(before, content, 0o644)
				}
				if err != nil {
					return 0, err
				}
				return writer(ctx, path, codec, data)
			}
			byItself, written := 0, 0
			for _, input := range inputs {
				os.Remove(before)
				output := filepath.Join(t.TempDir(), "encode.mkv")
				if err := encoder.encode(input.path, output, nil, nil); err != nil {
					t.Fatalf("%s: %s", input.name, err)
				}
				read := func(path string) (data []HDRSideData) {
					keyframes, err := KeyframesHDRSideData(t.Context(), KeyframesHDRSideDataConfig{Path: path, Codec: encoder.codec})
					if err != nil {
						t.Fatalf("%s: %s", input.name, err)
					}
					for _, keyframe := range keyframes {
						data = append(data, keyframe.Data)
					}
					return
				}
				keyframes := read(output)
				// the interval between two keyframes is NVENC's here, and may be shorter with another encoder
				if len(keyframes) < input.keyframes || strings.HasSuffix(string(encoder.name), "_nvenc") && len(keyframes) != input.keyframes {
					t.Errorf("%s: %d keyframes, want %d", input.name, len(keyframes), input.keyframes)
				}
				right := HDRSideData{MasteringDisplay: want.MasteringDisplay, LightLevel: want.LightLevel}
				checkKeyframes(t, input.name, keyframes, slices.Repeat([]HDRSideData{right}, len(keyframes)))
				if container := declares(output); !container.MasteringDisplay.Equal(want.MasteringDisplay) || !container.LightLevel.Equal(want.LightLevel) {
					t.Errorf("%s: the container declares %+v, want %+v", input.name, container, want)
				}
				if input.name == hdrStaticCaptions {
					captions := hdrStaticReadCaptions(t, output)
					// AV1: those of a picture shown later than it is sent are in the stream, and ffmpeg gives them to none
					if whole := captions == hdrStaticReadCaptions(t, input.path); encoder.name == HEVCEncoderNVEnc && !whole || encoder.name == AV1EncoderNVEnc && captions == "" {
						t.Errorf("%s: want the captions of the clip, got\n%s", input.name, captions)
					} else if captions == "" {
						t.Logf("%s: %s writes none", input.name, encoder.name)
					}
				}
				if _, err := os.Stat(before); errors.Is(err, os.ErrNotExist) {
					continue // nothing written: nothing to compare with
				}
				written++
				packets, pictures := hdrStaticPackets(t, output)
				wasPackets, wasPictures := hdrStaticPackets(t, before)
				if packets != wasPackets || strings.Count(packets, "\n") != input.frames {
					t.Errorf("%s: %d packets, want the encoder's %d for %d frames, with their times and flags:\n%s\n%s", input.name,
						strings.Count(packets, "\n"), strings.Count(wasPackets, "\n"), input.frames, packets, wasPackets)
				}
				if input.name == hdrStaticCaptions && hdrStaticReadCaptions(t, output) != hdrStaticReadCaptions(t, before) {
					t.Errorf("%s: want the captions of the encoder, got others", input.name)
				}
				if pictures != wasPictures {
					t.Errorf("%s: want the pictures of the encoder, got others", input.name)
				}
				if !slices.ContainsFunc(read(before), func(data HDRSideData) bool {
					return !data.MasteringDisplay.Equal(want.MasteringDisplay) || !data.LightLevel.Equal(want.LightLevel)
				}) {
					byItself++
				}
			}
			t.Run("the encoder alone", func(t *testing.T) {
				if written == 0 {
					t.Skipf("sptenc no longer writes the mastering display and the light level in the files of %s, and its keyframes were read as they are", encoder.name)
				}
				if byItself == written {
					t.Skipf("%s writes the right mastering display and light level by itself, in every keyframe of every clip, with this ffmpeg and this driver: "+
						"what sptenc writes in its files is of no use here (ffmpeg/README.md, The static metadata of the hardware encoders, says what to remove "+
						"once it is so everywhere)", encoder.name)
				}
				t.Logf("%s alone is right on %d clips of %d: what sptenc writes in its files is still needed", encoder.name, byItself, written)
			})
		})
	}
}

// TestHDRStaticKeepsGoodStreams writes, in the encodes of two encoders that write the static metadata of their input
// themselves, the values they hold already: every packet keeps its bytes. hevc_nvenc is run without a lookahead, which
// is what makes it write them right. Skipped without ffmpeg, ffprobe or FFV1, and an encoder that does not encode here.
func TestHDRStaticKeepsGoodStreams(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(t.Context())
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	hdrClipNeeds(t, encoders, "ffv1")
	input := hdrStaticClip(t, filepath.Join(t.TempDir(), "input.mkv"), 40, "-c:v", "ffv1")
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: input})
	if err != nil {
		t.Fatal(err)
	}
	data, err := ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		codec CodecName
		args  []string
	}{
		{CodecVideoAV1, []string{"-c:v", "libsvtav1", "-preset", "12", "-qp", "30", "-g", "16"}},
		{CodecVideoHEVC, []string{"-c:v", "hevc_nvenc", "-pix_fmt", "p010le", "-rc", "constqp", "-qp", "30", "-g", "16"}},
	} {
		t.Run(tc.args[1], func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "encode.mkv")
			if said, err := exec.CommandContext(t.Context(), FFMPEGBinary, append(append([]string{"-loglevel", "error", "-nostdin", "-i", input}, tc.args...), output)...).CombinedOutput(); err != nil {
				t.Skipf("%s does not encode here: %s\n%s", tc.args[1], err, said)
			}
			packets := func() string {
				list, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", output, "-c", "copy", "-f", "framemd5", "-").Output()
				if err != nil {
					t.Fatal(err)
				}
				return string(list)
			}
			was := packets()
			keyframes, err := writeHDRStaticMetadata(t.Context(), output, tc.codec, data)
			if err != nil {
				t.Fatal(err)
			}
			if keyframes < 3 {
				t.Errorf("want 3 keyframes or more, got %d", keyframes)
			}
			if is := packets(); is != was {
				t.Errorf("want the packets\n%s\ngot\n%s", was, is)
			}
		})
	}
}

// TestPlanHDRStatic reads what an encode is to hold: the values of the input's first frame, a light level given in place
// of the input's, nothing for an input declaring nothing nor for an SDR one, whose frames are not read; a frame
// read all the same when the first probe failed. What can not be written is an error for a PQ and an HLG input; for
// any other it is left out, RuntimeError told of it, and the other of the two kept. With NoMastering, a mastering
// display in part is no matter, and one declared whole is not written either. Skipped without
// ffmpeg, ffprobe, FFV1 or mkvpropedit, which alone declares a mastering display in part.
func TestPlanHDRStatic(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary, "mkvpropedit"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	declaring := hdrStaticClip(t, filepath.Join(dir, "declaring.mkv"), 1, "-c:v", "ffv1")
	clip := func(name, transfer string, args ...string) string {
		path := filepath.Join(dir, name+".mkv")
		hdrClipFFmpeg(t, t.Context(), append(args, "-f", "lavfi", "-i",
			"color=gray:size=64x64,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv,format=yuv420p10le",
			"-frames:v", "1", "-c:v", "ffv1", path)...)
		return path
	}
	light := []string{"-content_light:v:0", "7,3"}
	part := func(path string) string { // the luminances of a mastering display, without its primaries
		if output, err := exec.CommandContext(t.Context(), "mkvpropedit", path, "--edit", "track:v1", "-s", "max-luminance=1000", "-s", "min-luminance=0.0001").CombinedOutput(); err != nil {
			t.Fatalf("%s\n%s", err, output)
		}
		return path
	}
	pq, hlg, sdr := clip("pq", "smpte2084"), clip("hlg", "arib-std-b67"), clip("sdr", "bt709")
	hlgDeclaring, sdrDeclaring := clip("hlg_light", "arib-std-b67", light...), clip("sdr_light", "bt709", light...)
	pqPart, hlgPart, sdrPart := part(clip("pq_part", "smpte2084", light...)), part(clip("hlg_part", "arib-std-b67", light...)), part(clip("sdr_part", "bt709", light...))
	sdrPartAlone := part(clip("sdr_part_alone", "bt709"))
	given, small, large := &LightLevel{MaxContent: 3000, MaxAverage: 150}, &LightLevel{MaxContent: 7, MaxAverage: 3}, &LightLevel{MaxContent: 1000, MaxAverage: 400}
	const inPart, container = "in part", "not a Matroska file, the only container"
	for _, tc := range []struct {
		name, input string
		light       *LightLevel
		codec       CodecName // AV1 when empty
		output      string    // encode.mkv when empty
		unprobed    bool
		noMastering bool
		display     bool // whether a mastering display is to be written
		want        *LightLevel
		nothing     bool   // whether nothing is to be written
		unread      bool   // whether no frame is read
		says        string // what the error says, or RuntimeError for an input that is neither PQ nor HLG
		fails       bool
	}{
		{name: "PQ declaring both", input: declaring, display: true, want: large},
		{name: "a light level given", input: declaring, light: given, display: true, want: given},
		{name: "a light level given, none declared", input: pq, light: given, want: given},
		{name: "PQ declaring nothing", input: pq, nothing: true},
		{name: "HLG declaring nothing", input: hlg, nothing: true},
		{name: "HLG", input: hlgDeclaring, want: small},
		{name: "SDR", input: sdr, nothing: true, unread: true},
		{name: "SDR declaring a light level", input: sdrDeclaring, want: small},
		{name: "SDR, a light level given", input: sdr, light: given, want: given},
		{name: "no probe", input: declaring, unprobed: true, display: true, want: large},
		{name: "WebM", input: declaring, output: "encode.webm", display: true, want: large},

		{name: "PQ, in part, HEVC", input: pqPart, codec: CodecVideoHEVC, display: true, want: small},
		{name: "PQ, in part", input: pqPart, fails: true, says: inPart},
		{name: "PQ, in part, NoMastering", input: pqPart, noMastering: true, want: small},
		{name: "PQ declaring both, NoMastering", input: declaring, noMastering: true, want: large},
		{name: "PQ, in part, no probe", input: pqPart, unprobed: true, fails: true, says: inPart},
		{name: "HLG, in part", input: hlgPart, fails: true, says: inPart},
		{name: "SDR, in part, HEVC", input: sdrPart, codec: CodecVideoHEVC, display: true, want: small},
		{name: "SDR, in part", input: sdrPart, want: small, says: inPart},
		{name: "SDR, in part, no probe", input: sdrPart, unprobed: true, want: small, says: inPart},
		{name: "SDR, in part, nothing else", input: sdrPartAlone, says: inPart},
		{name: "PQ, MP4", input: declaring, output: "encode.mp4", fails: true, says: container},
		{name: "PQ declaring nothing, MP4", input: pq, output: "encode.mp4", nothing: true},
		{name: "SDR, MP4", input: sdrDeclaring, output: "encode.mp4", nothing: true, says: container},
		{name: "no file", input: filepath.Join(dir, "missing.mkv"), unprobed: true, fails: true, says: "failed to read"},
	} {
		var said []error
		read := false
		encode := hdrStaticEncode{Input: tc.input, ContentLight: tc.light, Output: filepath.Join(dir, cmp.Or(tc.output, "encode.mkv")), Codec: cmp.Or(tc.codec, CodecVideoAV1), NoMastering: tc.noMastering,
			Debug:        func(msg string) { read = read || strings.HasPrefix(msg, "Read the first keyframe") },
			RuntimeError: func(err error) { said = append(said, err) }}
		if !tc.unprobed {
			encode.Video = hdrStaticVideo(t, tc.input)
		}
		static, err := planHDRStatic(t.Context(), encode)
		if (err != nil) != tc.fails || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: want an error %t, saying %q, got %v", tc.name, tc.fails, tc.says, err)
		}
		if leftOut := tc.says != "" && !tc.fails; leftOut != (len(said) == 1) || leftOut && (!errors.Is(said[0], ErrHDRStaticLeftOut) || !strings.Contains(said[0].Error(), tc.says)) {
			t.Errorf("%s: want RuntimeError told of %q: %t, got %v", tc.name, tc.says, leftOut, said)
		}
		if tc.fails {
			continue
		}
		if (static == nil) != tc.nothing {
			t.Errorf("%s: want nothing to write: %t, got %+v", tc.name, tc.nothing, static)
		}
		if static != nil && (static.data.MasteringDisplay.None() == tc.display || !static.data.LightLevel.Equal(tc.want)) {
			t.Errorf("%s: want a mastering display %t and the light level %s, got %s and %s", tc.name, tc.display, tc.want, static.data.MasteringDisplay, static.data.LightLevel)
		}
		if read == tc.unread {
			t.Errorf("%s: want a frame read: %t", tc.name, !tc.unread)
		}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if static, err := planHDRStatic(cancelled, hdrStaticEncode{Input: sdrPart, Video: hdrStaticVideo(t, sdrPart), Output: "encode.mkv", Codec: CodecVideoAV1}); err == nil {
		t.Errorf("want the cancellation for an SDR input too, got %+v", static)
	}
}

// hdrStaticVideo gives the video of a file as ffprobe reads it.
func hdrStaticVideo(t *testing.T, path string) *FFProbeBinaryStream {
	t.Helper()
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return stats.VideoTrackSkippingCovers()
}

// TestPlanHDRStaticValues reads side data no file of ffmpeg declares, given by a stand-in for ffprobe: a value that
// is no number, one out of its field, a light level above its own. A PQ input fails on each; for an SDR one the other
// value is written, and a Dolby Vision record no one can read is no concern of either.
func TestPlanHDRStaticValues(t *testing.T) {
	const (
		light   = `{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400}`
		display = `{"side_data_type": "Mastering display metadata", "red_x": "%s", "red_y": "8/25", "green_x": "53/200", "green_y": "69/100",
			"blue_x": "3/20", "blue_y": "3/50", "white_point_x": "3127/10000", "white_point_y": "329/1000", "min_luminance": "1/200", "max_luminance": "%s"}`
	)
	good := fmt.Sprintf(display, "17/25", "1000/1")
	for _, tc := range []struct {
		name, entries  string
		light, display bool   // what is written for an SDR input
		says           string // empty: nothing wrong
	}{
		{"right", light + "," + good, true, true, ""},
		{"no number", light + "," + fmt.Sprintf(display, "nan", "1000/1"), true, false, "red_x"},
		{"a chromaticity of 2", light + "," + fmt.Sprintf(display, "2/1", "1000/1"), true, false, "out of the range"},
		{"no luminance fits", light + "," + fmt.Sprintf(display, "17/25", "8589934592/1"), true, false, "out of the range"},
		{"a light level of 65536", strings.Replace(light, "1000", "65536", 1) + "," + good, false, true, "invalid content light level"},
		{"a Dolby Vision record no one can read", `{"side_data_type": "DOVI configuration record", "dv_profile": "x"},` + light + "," + good, true, true, ""},
	} {
		for transfer, hdr := range map[string]bool{"smpte2084": true, "bt709": false} {
			useFakeFrames(t, `{"frames": [{"key_frame": 1, "color_transfer": "`+transfer+`", "side_data_list": [`+tc.entries+`]}]}`)
			var said []string
			static, err := planHDRStatic(t.Context(), hdrStaticEncode{Input: "input.mkv", Output: "encode.mkv", Codec: CodecVideoHEVC,
				RuntimeError: func(err error) { said = append(said, err.Error()) }})
			if hdr && tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Errorf("%s, %s: want an error saying %q, got %v", tc.name, transfer, tc.says, err)
				}
				continue
			}
			if err != nil || static == nil {
				t.Errorf("%s, %s: want something to write, got %v (%v)", tc.name, transfer, static, err)
				continue
			}
			if (static.data.LightLevel != nil) != tc.light || static.data.MasteringDisplay.None() == tc.display {
				t.Errorf("%s, %s: want a light level %t and a mastering display %t, got %+v", tc.name, transfer, tc.light, tc.display, static.data)
			}
			if tc.says == "" && len(said) != 0 || tc.says != "" && (len(said) != 1 || !strings.Contains(said[0], tc.says)) {
				t.Errorf("%s, %s: want %q said, got %q", tc.name, transfer, tc.says, said)
			}
		}
	}
}

// TestPlanHDRStaticGivenLight: a light level given takes the place of one no field can hold, which is then no matter.
func TestPlanHDRStaticGivenLight(t *testing.T) {
	useFakeFrames(t, `{"frames": [{"key_frame": 1, "color_transfer": "smpte2084", "side_data_list": [
		{"side_data_type": "Content light level metadata", "max_content": 65536, "max_average": 400}]}]}`)
	given := &LightLevel{MaxContent: 3000, MaxAverage: 150}
	if static, err := planHDRStatic(t.Context(), hdrStaticEncode{Input: "input.mkv", ContentLight: given, Output: "encode.mkv", Codec: CodecVideoHEVC}); err != nil || !static.data.LightLevel.Equal(given) {
		t.Errorf("want the light level given, got %+v (%v)", static, err)
	}
}

// TestHDRStaticWrite ends an encode whose metadata can not be written: removed for a PQ input, kept as it was for
// any other, RuntimeError told of it; a cancellation is returned for both.
func TestHDRStaticWrite(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	file := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}),
		mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, av1TestPicture)))) // a keyframe without its sequence header
	for _, tc := range []struct {
		name  string
		hdr   bool
		ctx   context.Context
		fails bool
	}{
		{"PQ", true, t.Context(), true},
		{"SDR", false, t.Context(), false},
		{"PQ, cancelled", true, cancelled, true},
		{"SDR, cancelled", false, cancelled, true},
	} {
		output := filepath.Join(t.TempDir(), "encode.mkv")
		if err := os.WriteFile(output, file, 0o644); err != nil {
			t.Fatal(err)
		}
		var said []error
		static := &hdrStatic{hdrStaticEncode: hdrStaticEncode{Output: output, Codec: CodecVideoAV1, RuntimeError: func(err error) { said = append(said, err) }},
			data: hdrTestStatic(), hdr: tc.hdr}
		err := static.write(tc.ctx)
		if (err != nil) != tc.fails || tc.ctx == cancelled && !errors.Is(err, context.Canceled) {
			t.Errorf("%s: want an error: %t, got %v", tc.name, tc.fails, err)
		}
		if tc.fails == (len(said) == 1) || !tc.fails && !errors.Is(said[0], ErrHDRStaticLeftOut) {
			t.Errorf("%s: want RuntimeError told: %t, got %v", tc.name, !tc.fails, said)
		}
		if got, err := os.ReadFile(output); tc.fails != errors.Is(err, os.ErrNotExist) || !tc.fails && !bytes.Equal(got, file) {
			t.Errorf("%s: want the encode removed: %t, got %v", tc.name, tc.fails, err)
		}
	}
	if err := (*hdrStatic)(nil).write(cancelled); err != nil {
		t.Errorf("nothing to write: want no error, got %v", err)
	}
}

// TestAV1NVEncDisplayInPart encodes with av1_nvenc an SDR clip declaring a light level and its mastering display in
// part, as mkvpropedit can: the encode is made, once, holds the light level on its keyframe and no mastering display,
// and RuntimeError is told of it. The same clip in PQ, and a PQ one to an MP4 file, are refused before ffmpeg encodes;
// one to a WebM file, which ffmpeg writes with the same muxer, is encoded.
// Skipped without ffmpeg, ffprobe, mkvpropedit or av1_nvenc.
func TestAV1NVEncDisplayInPart(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "ffv1", AV1EncoderNVEnc)
	if _, err := exec.LookPath("mkvpropedit"); err != nil {
		t.Skipf("mkvpropedit not found: %s", err)
	}
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=320x192:duration=0.1",
		"-c:v", string(AV1EncoderNVEnc), "-f", "null", "-").CombinedOutput(); err != nil {
		t.Skipf("av1_nvenc does not encode on this machine: %s\n%s", err, output)
	}
	for _, tc := range []struct {
		transfer, output string
		part             bool // whether the input declares a mastering display, in part
		refused          bool
	}{
		{"bt709", "encode.mkv", true, false},
		{"smpte2084", "encode.mkv", true, true},
		{"smpte2084", "encode.mp4", false, true},
		{"smpte2084", "encode.webm", false, false},
	} {
		name := fmt.Sprintf("%s, %s", tc.transfer, tc.output)
		dir := t.TempDir()
		input, output := filepath.Join(dir, "input.mkv"), filepath.Join(dir, tc.output)
		hdrClipFFmpeg(t, ctx, "-content_light:v:0", "7,3", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,setparams=color_primaries=bt709:color_trc="+tc.transfer+
			":colorspace=bt709:range=tv,format=yuv420p10le", "-frames:v", "12", "-c:v", "ffv1", input)
		if tc.part {
			if said, err := exec.CommandContext(ctx, "mkvpropedit", input, "--edit", "track:v1", "-s", "max-luminance=1000", "-s", "min-luminance=0.0001").CombinedOutput(); err != nil {
				t.Fatalf("%s\n%s", err, said)
			}
		}
		var said []error
		encodes, frames := 0, 0
		err := AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Preset: NVEncPresetP7, Quantization: 100, FromZero: true,
			Debug: func(msg string) {
				if strings.HasPrefix(msg, "Encode with: ") {
					encodes++
				}
			}, RuntimeError: func(err error) { said = append(said, err) }, FFMPEGStatsReport: func(stats ProgressStats) { frames = stats.CurrentFrame }})
		if tc.refused {
			if err == nil || frames != 0 {
				t.Errorf("%s: want it refused before it is encoded, got %d frames encoded and %v", name, frames, err)
			}
			continue
		}
		if err != nil || encodes != 1 || frames != 12 {
			t.Fatalf("%s: want one encode of 12 frames, got %d of %d (%v)", name, encodes, frames, err)
		}
		if tc.part != (len(said) == 1) || tc.part && !errors.Is(said[0], ErrHDRStaticLeftOut) {
			t.Errorf("%s: want the mastering display told left out: %t, got %v", name, tc.part, said)
		}
		keyframes, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: output, Codec: CodecVideoAV1})
		if err != nil || len(keyframes) != 1 {
			t.Fatalf("%s: want one keyframe, got %v (%v)", name, keyframes, err)
		}
		checkKeyframes(t, name, []HDRSideData{keyframes[0].Data}, []HDRSideData{{LightLevel: &LightLevel{MaxContent: 7, MaxAverage: 3}}})
	}
}
