package ffmpeg

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// graySamples returns the samples of one picture holding every code of a gray pixel format (bits, with
// alpha or not, big endian or not), 256 samples a line and 16 lines at least, the alpha changing along
// it, and the code of each sample.
func graySamples(bits int, alpha, bigEndian bool) (raw []byte, codes []int, height int) {
	height = max(16, 1<<bits/256)
	var order binary.AppendByteOrder = binary.LittleEndian
	if bigEndian {
		order = binary.BigEndian
	}
	add := func(sample int) {
		if bits == 8 {
			raw = append(raw, byte(sample))
		} else {
			raw = order.AppendUint16(raw, uint16(sample))
		}
	}
	for i := range 256 * height {
		code := i % (1 << bits)
		codes = append(codes, code)
		add(code)
		if alpha {
			add(i * 7 % (1 << bits))
		}
	}
	return
}

// grayDecode decodes a video to 10-bit 4:2:0 as raw samples and returns its luma and its chroma. The
// video must be in that format: nothing converts it here.
func grayDecode(t *testing.T, ctx context.Context, path string) (luma, chroma []int) {
	t.Helper()
	video := probeVideo(t, ctx, path)
	if video.PixFmt != "yuv420p10le" || video.ColorRange != "tv" {
		t.Fatalf("%s holds %s pictures declaring the range %q, want yuv420p10le and tv", path, video.PixFmt, video.ColorRange)
	}
	raw, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0", "-f", "rawvideo", "pipe:1").Output()
	if err != nil {
		t.Fatalf("failed to decode %s: %s", path, err)
	}
	size := video.Width * video.Height
	for i := 0; i+1 < len(raw); i += 2 {
		if sample := int(binary.LittleEndian.Uint16(raw[i:])); i/2%(size*3/2) < size {
			luma = append(luma, sample)
		} else {
			chroma = append(chroma, sample)
		}
	}
	return
}

// checkGrayLevels checks that a video holds the codes given, of the bit depth given, brought to 10 bits:
// exactly up to 10 bits, within a code above, every chroma sample neutral.
func checkGrayLevels(t *testing.T, ctx context.Context, name, path string, codes []int, bits int) {
	t.Helper()
	luma, chroma := grayDecode(t, ctx, path)
	if len(luma) != len(codes) {
		t.Fatalf("%s: %d luma samples, want %d", name, len(luma), len(codes))
	}
	tolerance := 0.0
	if bits > 10 {
		tolerance = 1
	}
	var wrong int
	for i, code := range codes {
		if want := float64(code) * math.Pow(2, float64(10-bits)); math.Abs(float64(luma[i])-want) > tolerance {
			if wrong++; wrong == 1 {
				t.Errorf("%s: the code %d of %d bits came out at %d, want %.2f", name, code, bits, luma[i], want)
			}
		}
	}
	if wrong > 1 {
		t.Errorf("%s: %d samples of %d are wrong", name, wrong, len(codes))
	}
	for _, sample := range chroma {
		if sample != 512 {
			t.Errorf("%s: a chroma sample at %d, want 512", name, sample)
			break
		}
	}
}

func grayTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
}

// grayClip writes a clip of frames copies of the picture of graySamples, in the range given ("" for
// none), its samples as they are. extra goes before the output.
func grayClip(t *testing.T, ctx context.Context, path, pixFmt, colorRange string, bits int, alpha, bigEndian bool, frames int, extra ...string) (codes []int) {
	t.Helper()
	raw, picture, height := graySamples(bits, alpha, bigEndian)
	if pixFmt == "nv12" || strings.HasPrefix(pixFmt, "p010") { // as a GPU hands gray back: neutral chroma
		neutral := []byte{128}
		if pixFmt != "nv12" {
			for i := range len(raw) / 2 { // the 10 bits of p010 are the high ones of its 16
				binary.LittleEndian.PutUint16(raw[2*i:], binary.LittleEndian.Uint16(raw[2*i:])<<6)
			}
			neutral = binary.LittleEndian.AppendUint16(nil, 512<<6)
		}
		for range 256 * height / 2 {
			raw = append(raw, neutral...)
		}
	}
	var samples []byte
	for range frames {
		samples, codes = append(samples, raw...), append(codes, picture...)
	}
	rawPath := path + ".raw"
	if err := os.WriteFile(rawPath, samples, 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-loglevel", "error", "-nostdin", "-y", "-f", "rawvideo", "-pixel_format", pixFmt,
		"-video_size", fmt.Sprintf("256x%d", height), "-framerate", "24"}
	if colorRange != "" {
		args = append(args, "-color_range", colorRange)
	}
	args = append(append(args, "-i", rawPath), extra...)
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, append(args, path)...).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", path, err, output)
	}
	return
}

// TestLimitedGrayFilterEveryCode gives the filter every code of every gray pixel format, with alpha or
// not, in both byte orders, and of the two formats a GPU hands gray pictures back in: each must come out
// as it is, brought to 10 bits, with a neutral chroma and the limited range declared. Without a filter,
// ffmpeg stretches the levels (0 comes out at 64), and with one conversion straight to 10 bits, 8-bit
// codes come out up to 3 too high.
func TestLimitedGrayFilterEveryCode(t *testing.T) {
	grayTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	type format struct {
		pixFmt           string
		bits             int
		alpha, bigEndian bool
	}
	formats := []format{{"gray", 8, false, false}, {"ya8", 8, true, false}, {"ya16le", 16, true, false}, {"ya16be", 16, true, true},
		{"nv12", 8, false, false}, {"p010le", 10, false, false}}
	for _, bits := range []int{9, 10, 12, 14, 16} {
		formats = append(formats, format{fmt.Sprintf("gray%dle", bits), bits, false, false}, format{fmt.Sprintf("gray%dbe", bits), bits, false, true})
	}
	for _, f := range formats {
		path := filepath.Join(dir, f.pixFmt+".mkv")
		codes := grayClip(t, ctx, path, f.pixFmt, "tv", f.bits, f.alpha, f.bigEndian, 1, "-vf", LimitedGrayToMasterFilter, "-c:v", "ffv1")
		checkGrayLevels(t, ctx, f.pixFmt, path, codes, f.bits)
	}
}

// TestIsGray holds the pixel formats the range of a gray source is read for.
func TestIsGray(t *testing.T) {
	for pixFmt, want := range map[string]bool{
		"gray": true, "gray9le": true, "gray9be": true, "gray10le": true, "gray12be": true, "gray14le": true, "gray16le": true, "gray16be": true,
		"ya8": true, "ya16le": true, "ya16be": true,
		"monob": false, "monow": false, "grayf16le": false, "grayf32le": false, "gray32le": false, "yaf16le": false, "yaf32be": false,
		"yuv420p": false, "yuva420p": false, "nv12": false, "gbrp": false, "pal8": false, "": false,
	} {
		if got := IsGray(pixFmt); got != want {
			t.Errorf("%q: want %t, got %t", pixFmt, want, got)
		}
	}
}

// TestReadGrayRange: a gray video is in limited range when its stream and its first frame both declare it,
// in full range when one of them declares that one, and declares none otherwise; the frame is read where the
// stream declares the limited range, the case it decides, and for no other video. A read that fails is an
// error naming the file, and one ended by a cancellation that cancellation, the error of the read being the
// one of a killed process.
func TestReadGrayRange(t *testing.T) {
	frame := func(colorRange string, err error, reads *int) func(context.Context) (FFProbeFrame, error) {
		return func(context.Context) (FFProbeFrame, error) {
			*reads++
			return FFProbeFrame{ColorRange: colorRange}, err
		}
	}
	for _, tc := range []struct {
		pixFmt, stream, frame string
		want                  GrayRange
		reads                 int
	}{
		{"gray", "tv", "tv", GrayRangeLimited, 1}, {"gray10le", "tv", "pc", GrayRangeFull, 1}, {"ya8", "tv", "", GrayRangeUndeclared, 1},
		{"gray", "pc", "tv", GrayRangeFull, 0}, {"gray", "pc", "pc", GrayRangeFull, 0},
		{"gray", "", "tv", GrayRangeUndeclared, 0}, {"gray16le", "unknown", "tv", GrayRangeUndeclared, 0}, {"gray", "", "", GrayRangeUndeclared, 0},
		{"yuv420p", "tv", "tv", "", 0}, {"monob", "tv", "tv", "", 0}, {"gbrp", "pc", "pc", "", 0},
	} {
		var reads int
		if got, err := ReadGrayRange(context.Background(), "a.mkv", &FFProbeBinaryStream{PixFmt: tc.pixFmt, ColorRange: tc.stream}, frame(tc.frame, nil, &reads)); err != nil || got != tc.want || reads != tc.reads {
			t.Errorf("%s declaring %q, its frame %q: want %q in %d reads, got %q in %d (%v)", tc.pixFmt, tc.stream, tc.frame, tc.want, tc.reads, got, reads, err)
		}
	}
	var reads int
	limited := &FFProbeBinaryStream{PixFmt: "gray", ColorRange: "tv"}
	failure := errors.New("signal: killed")
	if got, err := ReadGrayRange(context.Background(), "a.mkv", limited, frame("", failure, &reads)); got != "" || !errors.Is(err, failure) || !strings.Contains(err.Error(), "a.mkv") {
		t.Errorf("a failed read: want its error naming the file, got %q and %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := ReadGrayRange(ctx, "a.mkv", limited, frame("", failure, &reads)); got != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled read: want the cancellation, got %q and %v", got, err)
	}
}

// grayMislabelled writes a lossless 10-bit gray HEVC clip whose pictures declare a range and whose
// Matroska track declares another, and returns its codes.
func grayMislabelled(t *testing.T, ctx context.Context, path, pictures, track string, frames int) (codes []int) {
	t.Helper()
	encoded := strings.TrimSuffix(path, ".mkv") + "_encoded.mkv"
	codes = grayClip(t, ctx, encoded, "gray10le", pictures, 10, false, false, frames, "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "lossless=1:log-level=none")
	hevcColorsFFmpeg(t, ctx, "-i", encoded, "-c", "copy", "-color_range", track, path)
	frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if stream := probeVideo(t, ctx, path); stream.ColorRange != track || frame.ColorRange != pictures || stream.PixFmt != "gray10le" {
		t.Fatalf("%s: want gray10le pictures declaring %s in a track declaring %s, got %s, %s and %s", path, pictures, track, stream.PixFmt, frame.ColorRange, stream.ColorRange)
	}
	return
}

// TestFFV1VideoMasterLimitedGray writes the master of limited range gray files, whole and cut into
// segments: the levels of the source, not the stretched ones ffmpeg makes of them, a neutral chroma sited
// on the left, in limited range. Where the track and the pictures declare two ranges, either way, the
// pictures are read as full range ones, as ffmpeg reads them. The first frame is read once, and not at all
// when the caller gives the range or the track declares another than the limited one.
func TestFFV1VideoMasterLimitedGray(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, HEVCEncoderLibx265)
	dir := t.TempDir()
	const frames = 4
	path := func(name string) string { return filepath.Join(dir, name) }
	master := func(name, source string, known GrayRange, reads int) string {
		t.Helper()
		output := path("master_" + name + ".mkv")
		var got int
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, GrayRange: known, OutputFilePath: output, Debug: func(msg string) {
			if strings.HasPrefix(msg, "Read the first keyframe's ") {
				got++
			}
		}}); err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		if got != reads {
			t.Errorf("%s: the first frame was read %d times, want %d", name, got, reads)
		}
		return output
	}
	for _, tc := range []struct {
		pixFmt string
		bits   int
	}{{"gray", 8}, {"gray10le", 10}, {"gray16le", 16}, {"ya8", 8}} {
		source := path(tc.pixFmt + ".mkv")
		codes := grayClip(t, ctx, source, tc.pixFmt, "tv", tc.bits, tc.pixFmt == "ya8", false, frames, "-c:v", "ffv1")
		whole := master(tc.pixFmt, source, "", 1)
		checkGrayLevels(t, ctx, tc.pixFmt, whole, codes, tc.bits)
		if location := probeVideo(t, ctx, whole).ChromaLocation; location != "left" {
			t.Errorf("%s: the master declares the %q chroma location, want left", tc.pixFmt, location)
		}
		checkGrayLevels(t, ctx, tc.pixFmt+", its range given", master(tc.pixFmt+"_given", source, GrayRangeLimited, 0), codes, tc.bits)
		// cut into segments of 1 and 3 frames
		segments := path("segments_" + tc.pixFmt)
		if err := os.Mkdir(segments, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, SegmentsDir: segments, ScenesFrames: []int{1}}); err != nil {
			t.Fatalf("%s, cut: %s", tc.pixFmt, err)
		}
		picture := len(codes) / frames
		checkGrayLevels(t, ctx, tc.pixFmt+", first segment", filepath.Join(segments, fmt.Sprintf(SegmentOutputFormat, 0)), codes[:picture], tc.bits)
		checkGrayLevels(t, ctx, tc.pixFmt+", second segment", filepath.Join(segments, fmt.Sprintf(SegmentOutputFormat, 1)), codes[picture:], tc.bits)
	}
	for _, tc := range []struct {
		pictures, track string
		reads           int
	}{{"tv", "pc", 0}, {"pc", "tv", 1}} {
		name := tc.pictures + "_in_" + tc.track
		codes := grayMislabelled(t, ctx, path(name+".mkv"), tc.pictures, tc.track, frames)
		checkGrayStretched(t, ctx, name, master(name, path(name+".mkv"), "", tc.reads), codes, 10)
	}
}

// checkGrayStretched checks that a video holds the codes given, of the bit depth given, read as full range
// ones and brought to the 10-bit limited range, within 3 codes: what ffmpeg makes of any gray picture.
func checkGrayStretched(t *testing.T, ctx context.Context, name, path string, codes []int, bits int) {
	t.Helper()
	luma, _ := grayDecode(t, ctx, path)
	if len(luma) != len(codes) {
		t.Fatalf("%s: %d luma samples, want %d", name, len(luma), len(codes))
	}
	for i, code := range codes {
		if want := 64 + float64(code)*876/float64(int(1)<<bits-1); math.Abs(float64(luma[i])-want) > 3 {
			t.Errorf("%s: the code %d came out at %d, want %.1f", name, code, luma[i], want)
			return
		}
	}
}

// TestMagicYUVGray: the gray pictures ffmpeg writes in MagicYUV are full range ones, in a track saying so in
// Matroska and nothing in AVI, and its decoder gives them as limited range ones (see ReadGrayRange, WHY THE
// STREAM AND THE FRAME). Their master and their scores are those of full range pictures, as ffmpeg converts
// them by itself, without a read of a frame.
func TestMagicYUVGray(t *testing.T) {
	grayTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	const frames = 4
	path := func(name string) string { return filepath.Join(dir, name) }
	for _, tc := range []struct{ name, track string }{{"gray.mkv", "pc"}, {"gray.avi", ""}} {
		source, converted := path(tc.name), path(tc.name+"_converted.mkv")
		codes := grayClip(t, ctx, source, "gray", "pc", 8, false, false, frames, "-c:v", "magicyuv")
		frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: source})
		if err != nil {
			t.Fatal(err)
		}
		if video := probeVideo(t, ctx, source); video.PixFmt != "gray" || strings.TrimSuffix(video.ColorRange, "unknown") != tc.track || frame.ColorRange != "tv" {
			t.Fatalf("%s: want gray pictures declaring tv in a track declaring %q, got %s, %q and %q", tc.name, tc.track, video.PixFmt, frame.ColorRange, video.ColorRange)
		}
		debug := func(msg string) {
			if strings.HasPrefix(msg, "Read the first keyframe's ") {
				t.Errorf("%s: a frame was read: %s", tc.name, msg)
			}
		}
		master := path(tc.name + "_master.mkv")
		if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: master, Debug: debug}); err != nil {
			t.Fatal(err)
		}
		checkGrayStretched(t, ctx, tc.name, master, codes, 8)
		// scored on pictures of a size libvmaf takes
		hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", fmt.Sprint(frames), "-pix_fmt", "gray", "-c:v", "magicyuv", source)
		hevcColorsFFmpeg(t, ctx, "-i", source, "-pix_fmt", "yuv420p10le", "-c:v", "ffv1", converted)
		for _, inputs := range [][2]string{{source, converted}, {converted, source}} {
			report, err := VMAFCompute(ctx, VMAFComputeConfig{ReferencePath: inputs[0], DistortedPath: inputs[1], InputFrameRate: "24", NbFrames: frames,
				ReportPath: path("report.json"), Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true}, Debug: debug})
			if errors.Is(err, ErrVMAFModelUnavailable) {
				t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
			}
			if err != nil || report.Pooled.Fidelity.Min != 100 {
				t.Errorf("%s against %s: want 100, got %+v (%v)", filepath.Base(inputs[1]), filepath.Base(inputs[0]), report.Pooled.Fidelity, err)
			}
		}
	}
}

// TestFFV1VideoMasterGrayRangeUnread: a gray source whose first frame can not be read has no master, the
// error naming it, and a cancellation during the read is returned as one.
func TestFFV1VideoMasterGrayRangeUnread(t *testing.T) {
	grayTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "gray.mkv")
	grayClip(t, ctx, source, "gray", "tv", 8, false, false, 1, "-c:v", "ffv1")
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	err := FFV1VideoMaster(cancelled, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: filepath.Join(dir, "master.mkv"), Debug: func(msg string) {
		if strings.HasPrefix(msg, "Read the first keyframe's ") {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled during the read of the frame: want the cancellation, got %v", err)
	}
	ffprobe := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = ffprobe })
	err = FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: source, OutputFilePath: filepath.Join(dir, "master.mkv"), Debug: func(msg string) {
		if strings.HasPrefix(msg, "Read the first keyframe's ") { // said before ffprobe is started
			FFProbeBinary = filepath.Join(dir, "no-ffprobe")
		}
	}})
	if err == nil || !strings.Contains(err.Error(), source) || !strings.Contains(err.Error(), "failed to read the color range of the gray pictures of ") {
		t.Errorf("a frame that can not be read: want an error naming the file, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "master.mkv")); statErr == nil {
		t.Error("a master was written all the same")
	}
}

// TestVMAFComputeGrayRangeUnread: a gray input whose first frame can not be read, the reference or the
// distorted video, is not scored, the error naming it, and a cancellation during the read is returned as
// one. No pass is started.
func TestVMAFComputeGrayRangeUnread(t *testing.T) {
	grayTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	gray, yuv := filepath.Join(dir, "gray.mkv"), filepath.Join(dir, "yuv.mkv")
	grayClip(t, ctx, gray, "gray", "tv", 8, false, false, 2, "-c:v", "ffv1")
	hevcColorsFFmpeg(t, ctx, "-i", gray, "-pix_fmt", "yuv420p10le", "-c:v", "ffv1", yuv)
	ffprobe := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = ffprobe })
	for _, inputs := range [][2]string{{gray, yuv}, {yuv, gray}} {
		for _, cancelled := range []bool{false, true} {
			FFProbeBinary = ffprobe
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			_, err := VMAFCompute(run, VMAFComputeConfig{ReferencePath: inputs[0], DistortedPath: inputs[1], InputFrameRate: "24", NbFrames: 2,
				ReportPath: filepath.Join(dir, "report.json"), Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true},
				Debug: func(msg string) {
					switch read := strings.HasPrefix(msg, "Read the first keyframe's "); { // said before ffprobe is started
					case read && cancelled:
						cancel()
					case read:
						FFProbeBinary = filepath.Join(dir, "no-ffprobe")
					case strings.HasPrefix(msg, "Compute VMAF with: "):
						t.Errorf("a pass was started: %s", msg)
					}
				}})
			name := filepath.Base(inputs[1]) + " against " + filepath.Base(inputs[0])
			if cancelled && !errors.Is(err, context.Canceled) {
				t.Errorf("%s, cancelled during the read of the frame: want the cancellation, got %v", name, err)
			}
			if !cancelled && (err == nil || !strings.Contains(err.Error(), "failed to read the color range of the gray pictures of "+gray)) {
				t.Errorf("%s, a frame that can not be read: want an error naming the file, got %v", name, err)
			}
		}
	}
}

// grayFilterCase is a kind of source, and the filters its master and a VMAF pass with it as the
// reference must have, written out.
type grayFilterCase struct {
	name, pixFmt, colorRange string // the range "" for none
	matrix                   YUVMatrix
	master, reference        string
}

// TestFiltersOfEveryKindOfSource writes out the filters of the master and of the reference of a VMAF
// pass for each kind of source: that of limited range gray pictures is given to them alone, and gray
// ones in full range or declaring none, black and white, RGB, 4:4:4 and other sources keep theirs.
// ffmpeg is a path that does not exist when the commands are built: they are given before it starts.
func TestFiltersOfEveryKindOfSource(t *testing.T) {
	grayTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	const (
		limited = "setparams=range=pc,scale=out_range=pc,format=yuv420p|yuv420p9le|yuv420p10le|yuv420p12le|yuv420p14le|yuv420p16le,setparams=range=tv,scale=out_chroma_loc=left,format=yuv420p10le"
		toYUV   = "scale=out_color_matrix=bt709:out_range=tv:out_chroma_loc=left,format=yuv420p10le"
	)
	cases := []grayFilterCase{
		{"limited gray", "gray", "tv", "", limited, limited},
		{"limited 10-bit gray", "gray10le", "tv", "", limited, limited},
		{"limited gray with alpha", "ya8", "tv", "", limited, limited},
		{"full range gray", "gray", "pc", "", "", "format=yuv420p10le"},
		{"full range 10-bit gray", "gray10le", "pc", "", "", "format=yuv420p10le"},
		{"gray declaring no range", "gray", "", "", "", "format=yuv420p10le"},
		{"black and white", "monob", "tv", "", "", "format=yuv420p10le"},
		{"RGB", "gbrp10le", "pc", YUVMatrixBT709, toYUV, toYUV},
		{"4:4:4", "yuv444p", "tv", "", "scale=out_chroma_loc=left", "scale=out_chroma_loc=left:out_range=tv,format=yuv420p10le"},
		{"4:2:2", "yuv422p", "tv", "", "", "format=yuv420p10le"},
		{"4:2:0", "yuv420p", "tv", "", "", ""},
		{"full range 4:2:0", "yuv420p", "pc", "", "", ""},
		{"4:2:0 with alpha", "yuva420p", "tv", "", "", ""},
	}
	encode := filepath.Join(dir, "encode.mkv")
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=24", "-frames:v", "2", "-pix_fmt", "yuv420p10le", "-c:v", "ffv1", encode)
	paths := make([]string, len(cases))
	for i, tc := range cases {
		paths[i] = filepath.Join(dir, fmt.Sprintf("%02d.mkv", i))
		codec := "ffv1"
		if tc.pixFmt == "monob" { // FFV1 has none
			codec = "png"
		}
		made := filepath.Join(dir, "made.mkv")
		hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=24", "-frames:v", "2", "-vf", "format="+tc.pixFmt, "-c:v", codec, made)
		hevcColorsFFmpeg(t, ctx, "-i", made, "-c", "copy", "-color_range", map[string]string{"": "unknown", "tv": "tv", "pc": "pc"}[tc.colorRange], paths[i])
		if video := probeVideo(t, ctx, paths[i]); video.PixFmt != tc.pixFmt || tc.pixFmt != "monob" && strings.TrimSuffix(video.ColorRange, "unknown") != tc.colorRange {
			t.Fatalf("%s: made as %s declaring %q", tc.name, video.PixFmt, video.ColorRange)
		}
	}
	ffmpegBinary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
	FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
	command := func(prefix string, run func(debug func(string)) error) (command string) {
		if err := run(func(msg string) {
			if strings.HasPrefix(msg, prefix) {
				command = msg
			}
		}); err == nil {
			t.Errorf("want the start of %s failing, got no error", FFMPEGBinary)
		}
		return
	}
	const same = "setparams=colorspace=unknown"
	for i, tc := range cases {
		filters := frameIndexTimestamps
		if tc.master != "" {
			filters += "," + tc.master
		}
		if got, want := command("Encode with: ", func(debug func(string)) error {
			return FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: paths[i], RGBToYUV: tc.matrix, OutputFilePath: encode, Debug: debug})
		}), shellescape.QuoteCommand([]string{"-vf", filters, "-c:v"}); !strings.Contains(got, want) {
			t.Errorf("%s: want the master written with %s, got\n%s", tc.name, want, got)
		}
		for _, distorted := range []bool{false, true} {
			config := VMAFComputeConfig{ReferencePath: paths[i], ReferenceRGBToYUV: tc.matrix, DistortedPath: encode, InputFrameRate: "24", NbFrames: 2,
				ReportPath: filepath.Join(dir, "report.json"), Model: VMAFModelFHD, ModelCAMBI: true, Measures: VMAFMeasures{Fidelity: true}}
			filters, input, label := tc.reference, "[1:V:0]", "[reference]"
			if distorted { // the encode is in a format of its own: the reference is brought to it, not the distorted video
				config.ReferencePath, config.ReferenceRGBToYUV, config.DistortedPath, config.DistortedRGBToYUV = encode, "", paths[i], tc.matrix
				input, label = "[0:V:0]", "[distorted]"
				if filters != limited && filters != toYUV {
					filters = ""
				}
			}
			want := input + "setpts=PTS-STARTPTS," + same + ","
			if filters != "" {
				want += filters + ","
			}
			want += same + ":chroma_location=unspecified" + label
			if got := command("Compute VMAF with: ", func(debug func(string)) error {
				config.Debug = debug
				_, err := VMAFCompute(ctx, config)
				return err
			}); !strings.Contains(got, want) {
				t.Errorf("%s: want the VMAF input %s, got\n%s", tc.name, want, got)
			}
		}
	}
}

// TestVMAFComputeLimitedGray scores a limited range gray clip against its own pictures in 10-bit 4:2:0,
// as the reference and as the distorted video: 100 on every frame, where ffmpeg, left to convert it, has
// one side stretched. The same with VideoToolbox asked for, which hands an HEVC gray clip back in
// whatever format it has, and with the matrix of the reference converted: its colour filter comes after
// the conversion. The first frame of the gray file is read once, and not when its range is given, as a
// search scoring the same segment many times gives it.
func TestVMAFComputeLimitedGray(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, HEVCEncoderLibx265)
	dir := t.TempDir()
	const frames = 4
	path := func(name string) string { return filepath.Join(dir, name) }
	const pictures = "testsrc2=size=320x192:rate=24,format=yuv420p,setparams=range=tv,extractplanes=y"
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", pictures, "-frames:v", fmt.Sprint(frames), "-c:v", "ffv1", path("gray.mkv"))
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", pictures, "-frames:v", fmt.Sprint(frames), "-c:v", "libx265", "-preset", "ultrafast",
		"-x265-params", "lossless=1:log-level=none", path("gray_hevc.mkv"))
	// the right conversion made without the filter: the luma plane of the 4:2:0 pictures, a neutral chroma
	hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,format=yuv420p,setparams=range=tv,lutyuv=u=128:v=128,format=yuv420p10le",
		"-frames:v", fmt.Sprint(frames), "-c:v", "ffv1", path("yuv.mkv"))
	for _, name := range []string{"gray.mkv", "gray_hevc.mkv"} {
		if video := probeVideo(t, ctx, path(name)); video.PixFmt != "gray" || video.ColorRange != "tv" {
			t.Fatalf("%s holds %s pictures declaring %q, want gray and tv", name, video.PixFmt, video.ColorRange)
		}
	}
	matrix, err := ColorConversionFilter(Colors{"bt709", "tv", "bt709", "bt709"}, Colors{"smpte170m", "tv", "bt709", "bt709"})
	if err != nil {
		t.Fatal(err)
	}
	hwaccels, err := exec.CommandContext(ctx, FFMPEGBinary, "-hide_banner", "-hwaccels").Output()
	if err != nil {
		t.Fatal(err)
	}
	videoToolbox := slices.Contains(strings.Fields(string(hwaccels)), "videotoolbox")
	for _, tc := range []struct {
		name, reference, distorted string
		config                     VMAFComputeConfig
		reads                      int
	}{
		{"gray reference", "gray.mkv", "yuv.mkv", VMAFComputeConfig{}, 1},
		{"gray distorted video", "yuv.mkv", "gray.mkv", VMAFComputeConfig{}, 1},
		{"both gray", "gray.mkv", "gray_hevc.mkv", VMAFComputeConfig{}, 2},
		{"gray reference, its range given", "gray.mkv", "yuv.mkv", VMAFComputeConfig{ReferenceGrayRange: GrayRangeLimited}, 0},
		{"gray distorted video, its range given", "yuv.mkv", "gray.mkv", VMAFComputeConfig{DistortedGrayRange: GrayRangeLimited}, 0},
		{"gray reference, its matrix converted", "gray.mkv", "yuv.mkv", VMAFComputeConfig{ReferenceColorFilter: matrix}, 1},
		{"gray HEVC reference, VideoToolbox", "gray_hevc.mkv", "yuv.mkv", VMAFComputeConfig{HWDecoderConfig: HWDecoderConfig{VideoToolboxDec: true}}, 1},
		{"gray HEVC distorted video, VideoToolbox", "yuv.mkv", "gray_hevc.mkv", VMAFComputeConfig{HWDecoderConfig: HWDecoderConfig{VideoToolboxDec: true}}, 1},
	} {
		if tc.config.VideoToolboxDec && !videoToolbox {
			continue
		}
		var reads int
		config := tc.config
		config.ReferencePath, config.DistortedPath, config.InputFrameRate, config.NbFrames = path(tc.reference), path(tc.distorted), "24", frames
		config.ReportPath, config.Model, config.ModelCAMBI, config.Measures = path("report.json"), VMAFModelFHD, true, VMAFMeasures{Fidelity: true}
		config.Debug = func(msg string) {
			if strings.HasPrefix(msg, "Read the first keyframe's ") {
				reads++
			}
		}
		report, err := VMAFCompute(ctx, config)
		if errors.Is(err, ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", FFMPEGBinary, VMAFModelFHD, err)
		}
		if err != nil {
			t.Errorf("%s: %s", tc.name, err)
			continue
		}
		if len(report.Frames) != frames || report.Pooled.Fidelity.Min != 100 {
			t.Errorf("%s: want 100 on %d frames, got %+v on %d", tc.name, frames, report.Pooled.Fidelity, len(report.Frames))
		}
		if reads != tc.reads {
			t.Errorf("%s: %d first frames read, want %d", tc.name, reads, tc.reads)
		}
	}
	if !videoToolbox {
		t.Skip("the cases decoded by VideoToolbox: this ffmpeg has none")
	}
}
