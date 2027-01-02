package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// TestHEVCColorOptions holds the options of hevc_metadata written for each value ffprobe gives a
// colour property of a frame, with the number ITU-T H.273 gives it, each property apart: a property
// the frame declares none of, or a value no number can be given for ("unknown", "reserved", the
// identity, ffmpeg's vgamut and vlog), is left out, and so are the range and the matrix of the
// pictures ffmpeg converts to limited range, RGB, gray and the like (see hevcColorOptions).
func TestHEVCColorOptions(t *testing.T) {
	for option, values := range map[string]map[string]int{
		"video_full_range_flag": {"tv": 0, "pc": 1, "unknown": -1, "": -1},
		"colour_primaries": {"bt709": 1, "bt470m": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "film": 8, "bt2020": 9,
			"smpte428": 10, "smpte431": 11, "smpte432": 12, "ebu3213": 22, "unknown": -1, "reserved": -1, "vgamut": -1, "": -1},
		"transfer_characteristics": {"bt709": 1, "bt470m": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "linear": 8,
			"log100": 9, "log316": 10, "iec61966-2-4": 11, "bt1361e": 12, "iec61966-2-1": 13, "bt2020-10": 14, "bt2020-12": 15,
			"smpte2084": 16, "smpte428": 17, "arib-std-b67": 18, "unknown": -1, "reserved": -1, "vlog": -1, "": -1},
		"matrix_coefficients": {"bt709": 1, "fcc": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "ycgco": 8, "bt2020nc": 9,
			"bt2020c": 10, "smpte2085": 11, "chroma-derived-nc": 12, "chroma-derived-c": 13, "ictcp": 14, "ipt-c2": 15,
			"ycgco-re": 16, "ycgco-ro": 17, "gbr": -1, "unknown": -1, "reserved": -1, "": -1},
	} {
		for value, number := range values {
			frame := FFProbeFrame{PixFmt: "yuv420p10le"}
			switch option {
			case "video_full_range_flag":
				frame.ColorRange = value
			case "colour_primaries":
				frame.ColorPrimaries = value
			case "transfer_characteristics":
				frame.ColorTransfer = value
			case "matrix_coefficients":
				frame.ColorSpace = value
			}
			want := ""
			if number >= 0 {
				want = option + "=" + strconv.Itoa(number)
			}
			if got := hevcColorOptions(frame); got != want {
				t.Errorf("%s, %q: want %q, got %q", option, value, want, got)
			}
		}
	}
	for pixFmt, want := range map[string]string{
		"yuv420p":     "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
		"yuvj444p":    "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
		"yuyv422":     "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
		"yuva420p":    "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
		"p010le":      "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
		"gbrp10le":    "colour_primaries=4:transfer_characteristics=5",
		"bgr0":        "colour_primaries=4:transfer_characteristics=5",
		"pal8":        "colour_primaries=4:transfer_characteristics=5",
		"gray":        "colour_primaries=4:transfer_characteristics=5",
		"gray10le":    "colour_primaries=4:transfer_characteristics=5",
		"ya8":         "colour_primaries=4:transfer_characteristics=5",
		"monob":       "colour_primaries=4:transfer_characteristics=5",
		"xyz12le":     "colour_primaries=4:transfer_characteristics=5",
		"grayf32le":   "colour_primaries=4:transfer_characteristics=5",
		"yuv420p12le": "video_full_range_flag=1:colour_primaries=4:transfer_characteristics=5:matrix_coefficients=1",
	} {
		frame := FFProbeFrame{PixFmt: pixFmt, ColorRange: "pc", ColorPrimaries: "bt470m", ColorTransfer: "bt470bg", ColorSpace: "bt709"}
		if got := hevcColorOptions(frame); got != want {
			t.Errorf("%s: want %q, got %q", pixFmt, want, got)
		}
	}
}

// TestHEVCColorOptionsReadBack writes every value of the tables of hevcColorOptions, by the options
// it gives, into the headers of a libx265 encode, and requires ffprobe to read each back under its
// name: a number of another value would declare it without an error. Skipped without libx265.
func TestHEVCColorOptionsReadBack(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, HEVCEncoderLibx265)
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=24", "-frames:v", "1", "-pix_fmt", "yuv420p10le",
		"-c:v", "libx265", "-x265-params", "log-level=error", clip)
	primaries, transfers, matrices := slices.Sorted(maps.Keys(h273Primaries)), slices.Sorted(maps.Keys(h273Transfers)), slices.Sorted(maps.Keys(h273Matrices))
	// a value of each property at a time, the shorter tables gone through again
	for i := range max(len(primaries), len(transfers), len(matrices)) {
		want := FFProbeFrame{PixFmt: "yuv420p10le", ColorRange: []string{"tv", "pc"}[i%2], ColorPrimaries: primaries[i%len(primaries)],
			ColorTransfer: transfers[i%len(transfers)], ColorSpace: matrices[i%len(matrices)]}
		labelled := filepath.Join(dir, fmt.Sprintf("labelled_%d.mkv", i))
		hevcColorsFFmpeg(t, ctx, "-i", clip, "-c", "copy", "-bsf:v", "hevc_metadata="+hevcColorOptions(want), labelled)
		got, err := BitstreamSideData(ctx, BitstreamSideDataConfig{Path: labelled, Codec: CodecVideoHEVC, TempDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if [4]string{got.ColorRange, got.ColorPrimaries, got.ColorTransfer, got.ColorSpace} !=
			[4]string{want.ColorRange, want.ColorPrimaries, want.ColorTransfer, want.ColorSpace} {
			t.Errorf("want %+v read back, got %+v", want, got)
		}
	}
}

// hevcColorsEncoders skips the test without ffmpeg, ffprobe or one of the encoders named.
func hevcColorsEncoders(t *testing.T, ctx context.Context, named ...Encoder) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	for _, encoder := range named {
		if !encoders.Has(string(encoder)) {
			t.Skipf("ffmpeg has no %s encoder", encoder)
		}
	}
}

// plainEncode encodes two 10-bit pictures, as every encode of sptenc, with the encoder and none of sptenc's arguments,
// and gives why it could not, nil when it did: what tells an encoder the machine does not have from arguments the
// encoder refuses. The VA-API ones, which take pictures on their device alone, are given them there. Never nil for those
// it says nothing of: hevc_d3d12va, whose device such a command does not open, and hevc_videotoolbox without Apple
// silicon, where ffmpeg refuses it the constant quality sptenc sets (-q:v).
func plainEncode(t *testing.T, encoder Encoder) error {
	t.Helper()
	args, pictures := []string{"-loglevel", "error", "-nostdin"}, "testsrc2=size=320x192:rate=24,format=yuv420p10le"
	switch {
	case encoder == HEVCEncoderVAAPI, encoder == AV1EncoderVAAPI:
		args = append(args, "-init_hw_device", "vaapi=va:"+VAAPIDefaultDevice, "-filter_hw_device", "va", "-f", "lavfi", "-i", pictures, "-vf", "format=p010le,hwupload")
	case encoder == HEVCEncoderD3D12VA:
		return errors.New("not tried without sptenc's arguments: it needs a device")
	case encoder == HEVCEncoderVideoToolbox && runtime.GOARCH != "arm64":
		return errors.New("no constant quality without Apple silicon")
	default:
		args = append(args, "-f", "lavfi", "-i", pictures)
	}
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, append(args, "-frames:v", "2", "-c:v", string(encoder), "-f", "null", "-")...).CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, output)
	}
	return nil
}

// encodeFailed ends a test whose encode with sptenc's arguments failed with err: skipped when the encoder does not
// encode on this machine, failed when it does (see plainEncode).
func encodeFailed(t *testing.T, encoder Encoder, err error) {
	t.Helper()
	if missing := plainEncode(t, encoder); missing != nil {
		t.Skipf("%s does not encode on this machine: %s (%s)", encoder, err, missing)
	}
	t.Fatalf("%s encodes on this machine, and not with sptenc's arguments: %s", encoder, err)
}

// hevcColorsFFmpeg runs ffmpeg and fails the test when it fails.
func hevcColorsFFmpeg(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
}

// hevcColorsDisagreeing writes a libx265 clip of frames frames whose container declares BT.709 in
// limited range and whose bitstream declares bt470bg in full range: the headers of the encode are
// rewritten by a stream copy, which keeps the colours of the track.
func hevcColorsDisagreeing(t *testing.T, ctx context.Context, dir string, frames int) string {
	t.Helper()
	hevcColorsEncoders(t, ctx, HEVCEncoderLibx265)
	encode, path := filepath.Join(dir, "bt709.mkv"), filepath.Join(dir, "disagreeing.mkv")
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i",
		"testsrc2=size=320x192:rate=24,setparams=range=tv:color_primaries=bt709:color_trc=bt709:colorspace=bt709",
		"-frames:v", strconv.Itoa(frames), "-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error", encode)
	hevcColorsFFmpeg(t, ctx, "-i", encode, "-c", "copy", "-bsf:v",
		"hevc_metadata=video_full_range_flag=1:colour_primaries=5:transfer_characteristics=5:matrix_coefficients=5", path)
	if got := probeVideo(t, ctx, path); got.ColorRange != "tv" || got.ColorSpace != "bt709" || got.ColorTransfer != "bt709" || got.ColorPrimaries != "bt709" {
		t.Fatalf("the container declares %s/%s/%s/%s, want tv and bt709", got.ColorRange, got.ColorPrimaries, got.ColorTransfer, got.ColorSpace)
	}
	return path
}

// TestHEVCVideoToolboxColorsCommand holds the bitstream filters of HEVCVideoToolboxEncodeQP, read
// from the command line its Debug callback gives: one -bsf:v, whose hevc_metadata declares the
// chroma location and the colours of the first decoded frame, before dump_extra. A clip whose
// container says otherwise than its frames gives the frames' colours. ffmpeg is then a path that
// does not exist (the command line is given before it starts): the test needs no VideoToolbox.
// Skipped without ffmpeg or ffprobe, and the case of the disagreeing clip without libx265.
func TestHEVCVideoToolboxColorsCommand(t *testing.T) {
	ctx := context.Background()
	ffv1 := func(source string) func(*testing.T, string) string {
		return func(t *testing.T, dir string) string {
			path := filepath.Join(dir, "input.mkv")
			hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,"+source, "-frames:v", "2", "-c:v", "ffv1", path)
			return path
		}
	}
	for name, tc := range map[string]struct {
		input func(*testing.T, string) string
		want  string
	}{
		"bt470m, fcc": {ffv1("format=yuv420p10le,setparams=range=tv:color_primaries=bt470m:color_trc=bt470m:colorspace=fcc:chroma_location=topleft"),
			"hevc_metadata=chroma_sample_loc_type=2:video_full_range_flag=0:colour_primaries=4:transfer_characteristics=4:matrix_coefficients=4,dump_extra"},
		"4:2:2, no chroma location": {ffv1("format=yuv422p10le,setparams=range=tv:color_primaries=bt470bg:color_trc=bt470bg:colorspace=bt470bg"),
			"hevc_metadata=video_full_range_flag=0:colour_primaries=5:transfer_characteristics=5:matrix_coefficients=5,dump_extra"},
		"the transfer undeclared": {ffv1("format=yuv420p10le,setparams=range=tv:color_primaries=bt470bg:colorspace=bt470bg:chroma_location=left"),
			"hevc_metadata=chroma_sample_loc_type=0:video_full_range_flag=0:colour_primaries=5:matrix_coefficients=5,dump_extra"},
		"RGB": {ffv1("format=gbrp10le,setparams=color_primaries=bt709:color_trc=iec61966-2-1"),
			"hevc_metadata=colour_primaries=1:transfer_characteristics=13,dump_extra"},
		"frames saying otherwise than their container": {func(t *testing.T, dir string) string { return hevcColorsDisagreeing(t, ctx, dir, 2) },
			"hevc_metadata=chroma_sample_loc_type=0:video_full_range_flag=1:colour_primaries=5:transfer_characteristics=5:matrix_coefficients=5,dump_extra"},
	} {
		t.Run(name, func(t *testing.T) {
			hevcColorsEncoders(t, ctx)
			dir := t.TempDir()
			input := tc.input(t, dir)
			ffmpegBinary := FFMPEGBinary
			t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
			FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
			command, err := hevcColorsEncode(ctx, input, filepath.Join(dir, "encode.mkv"))
			if err == nil {
				t.Errorf("want the start of %s failing, got no error", FFMPEGBinary)
			}
			if want := shellescape.QuoteCommand([]string{"-bsf:v", tc.want, "-fps_mode"}); !strings.Contains(command, want) || strings.Count(command, "-bsf:v") != 1 {
				t.Errorf("want %s once in\n%s", want, command)
			}
		})
	}
}

// hevcColorsEncode runs HEVCVideoToolboxEncodeQP as the pipeline does and returns the command line
// of its encode, "" when it gave none.
func hevcColorsEncode(ctx context.Context, input, output string) (command string, err error) {
	err = HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, Quantization: 50, FromZero: true, Output: output,
		Debug: func(msg string) {
			if strings.HasPrefix(msg, "Encode with: ") {
				command = msg
			}
		}})
	return
}

// TestHEVCVideoToolboxUnreadableInput: an input whose first frame can not be read, here for want of
// an ffprobe, is an error naming it, returned before ffmpeg is started: an encode going on without
// the colours would leave out those VideoToolbox drops, with nothing said.
func TestHEVCVideoToolboxUnreadableInput(t *testing.T) {
	ffmpegBinary, ffprobeBinary := FFMPEGBinary, FFProbeBinary
	t.Cleanup(func() { FFMPEGBinary, FFProbeBinary = ffmpegBinary, ffprobeBinary })
	dir := t.TempDir()
	FFMPEGBinary, FFProbeBinary = filepath.Join(dir, "no-ffmpeg"), filepath.Join(dir, "no-ffprobe")
	command, err := hevcColorsEncode(context.Background(), filepath.Join(dir, "segment.mkv"), filepath.Join(dir, "encode.mkv"))
	if err == nil || !strings.Contains(err.Error(), "failed to read the colours of the first frame of the input") {
		t.Errorf("want the read of the first frame failing, got %v", err)
	}
	if command != "" {
		t.Errorf("want no encode, got %s", command)
	}
}

// hevcSPSColors is what a sequence parameter set declares: range, primaries, transfer, matrix and
// chroma location, by their numbers, -1 when it holds no such field.
type hevcSPSColors [5]int

var hevcTraceField = regexp.MustCompile(`^\d+\s+(\S+)\s.*= (-?\d+)$`)

// hevcParameterSets reads the headers of an HEVC file with trace_headers: what every sequence
// parameter set declares, the container's and each packet's, and how many keyframes it holds. The
// test fails when a keyframe does not start with its VPS, SPS and PPS.
func hevcParameterSets(t *testing.T, ctx context.Context, path string) (sets []hevcSPSColors, keyframes int) {
	t.Helper()
	output, err := exec.CommandContext(ctx, FFMPEGBinary, "-hide_banner", "-nostdin", "-i", path, "-map", "0:V:0", "-c", "copy",
		"-bsf:v", "trace_headers", "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("read the headers of %s: %s\n%s", path, err, output)
	}
	var units [][]string // the units of each keyframe, in their order
	inKeyframe, inSPS := false, false
	for line := range strings.SplitSeq(string(output), "\n") {
		_, line, found := strings.Cut(line, "] ")
		if !found || !strings.Contains(line, " ") {
			continue
		}
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Packet:"):
			if inKeyframe = strings.Contains(line, "key frame"); inKeyframe {
				units = append(units, nil)
			}
			inSPS = false
		case strings.HasPrefix(line, "Extradata"):
			inKeyframe, inSPS = false, false
		case line[0] < '0' || line[0] > '9':
			if inSPS = line == "Sequence Parameter Set"; inSPS {
				sets = append(sets, hevcSPSColors{-1, -1, -1, -1, -1})
			}
			if inKeyframe {
				units[len(units)-1] = append(units[len(units)-1], line)
			}
		case inSPS:
			if field := hevcTraceField.FindStringSubmatch(line); field != nil {
				if i := slices.Index([]string{"video_full_range_flag", "colour_primaries", "transfer_characteristics",
					"matrix_coefficients", "chroma_sample_loc_type_top_field"}, field[1]); i >= 0 {
					sets[len(sets)-1][i], _ = strconv.Atoi(field[2])
				}
			}
		}
	}
	for i, keyframe := range units {
		if len(keyframe) < 4 || !slices.Equal(keyframe[:3], []string{"Video Parameter Set", "Sequence Parameter Set", "Picture Parameter Set"}) {
			t.Errorf("%s: keyframe %d does not start with its VPS, SPS and PPS: %q", filepath.Base(path), i+1, keyframe)
		}
	}
	return sets, len(units)
}

// TestHEVCVideoToolboxDeclaresTheColors encodes with hevc_videotoolbox clips of 300 frames, two
// keyframes, and requires every sequence parameter set of the encode, the container's and each
// keyframe's, to declare the colours of the first decoded frame of the clip. By itself VideoToolbox
// wrote unspecified for the bt470bg transfer, and for the three colours of the bt470m and fcc clip,
// under a Matroska track declaring them. A clip whose container says otherwise than its frames has
// the frames' declared; a property the clip does not declare is left as VideoToolbox writes it, 2,
// unspecified; and RGB and gray clips, declaring the full range, are declared in the limited range
// ffmpeg converts them to. The track declares what the frames do, the parameter sets come before
// every keyframe, and the pictures are those of the same stream declaring none of the colours.
// Skipped without hevc_videotoolbox.
func TestHEVCVideoToolboxDeclaresTheColors(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, HEVCEncoderVideoToolbox)
	ffv1 := func(source string) func(*testing.T, string) string {
		return func(t *testing.T, dir string) string {
			path := filepath.Join(dir, "input.mkv")
			hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,"+source, "-frames:v", "300", "-c:v", "ffv1", path)
			return path
		}
	}
	for _, tc := range []struct {
		name  string
		input func(*testing.T, string) string
		sets  hevcSPSColors
		track [4]string // range, primaries, transfer, matrix
	}{
		{"bt470bg", ffv1("format=yuv420p10le,setparams=range=tv:color_primaries=bt470bg:color_trc=bt470bg:colorspace=bt470bg:chroma_location=left"),
			hevcSPSColors{0, 5, 5, 5, 0}, [4]string{"tv", "bt470bg", "bt470bg", "bt470bg"}},
		{"bt470m, fcc", ffv1("format=yuv420p10le,setparams=range=tv:color_primaries=bt470m:color_trc=bt470m:colorspace=fcc:chroma_location=topleft"),
			hevcSPSColors{0, 4, 4, 4, 2}, [4]string{"tv", "bt470m", "bt470m", "fcc"}},
		{"the transfer undeclared", ffv1("format=yuv420p10le,setparams=range=tv:color_primaries=bt470bg:colorspace=bt470bg:chroma_location=left"),
			hevcSPSColors{0, 5, 2, 5, 0}, [4]string{"tv", "bt470bg", "", "bt470bg"}},
		{"frames saying otherwise than their container", func(t *testing.T, dir string) string { return hevcColorsDisagreeing(t, ctx, dir, 300) },
			hevcSPSColors{1, 5, 5, 5, 0}, [4]string{"pc", "bt470bg", "bt470bg", "bt470bg"}},
		{"RGB", ffv1("format=gbrp10le,setparams=range=pc:color_primaries=bt709:color_trc=iec61966-2-1"),
			hevcSPSColors{0, 1, 13, 2, -1}, [4]string{"tv", "bt709", "iec61966-2-1", ""}},
		{"gray", ffv1("format=gray,setparams=range=pc:color_primaries=bt470bg:color_trc=bt470bg"),
			hevcSPSColors{0, 5, 5, 2, -1}, [4]string{"tv", "bt470bg", "bt470bg", ""}},
		{"10-bit gray", ffv1("format=gray10le,setparams=range=pc:color_primaries=bt470bg:color_trc=bt470bg"),
			hevcSPSColors{0, 5, 5, 2, -1}, [4]string{"tv", "bt470bg", "bt470bg", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			encode := filepath.Join(dir, "encode.mkv")
			if _, err := hevcColorsEncode(ctx, tc.input(t, dir), encode); err != nil {
				t.Fatal(err)
			}
			sets, keyframes := hevcParameterSets(t, ctx, encode)
			if keyframes < 2 || len(sets) != keyframes+1 {
				t.Errorf("want at least 2 keyframes and one sequence parameter set for each and the container, got %d and %d", keyframes, len(sets))
			}
			for i, set := range sets {
				if set != tc.sets {
					t.Errorf("sequence parameter set %d of %d: want range, primaries, transfer, matrix and chroma location %v, got %v", i+1, len(sets), tc.sets, set)
				}
			}
			video := probeVideo(t, ctx, encode)
			if got := [4]string{video.ColorRange, video.ColorPrimaries, video.ColorTransfer, video.ColorSpace}; got != tc.track {
				t.Errorf("want the track declaring %q, got %q", tc.track, got)
			}
			undeclared := filepath.Join(dir, "undeclared.mkv")
			hevcColorsFFmpeg(t, ctx, "-i", encode, "-c", "copy", "-bsf:v",
				"hevc_metadata=colour_primaries=2:transfer_characteristics=2:matrix_coefficients=2", undeclared)
			if framesHash(t, ctx, encode) != framesHash(t, ctx, undeclared) {
				t.Error("the pictures are not those of the stream declaring none of the colours")
			}
		})
	}
}
