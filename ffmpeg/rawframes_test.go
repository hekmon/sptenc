package ffmpeg

import (
	"bytes"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRawFormatOf holds the planar format of a few decoded formats on literal names, and the
// refusals.
func TestRawFormatOf(t *testing.T) {
	for pixFmt, want := range map[string]RawFormat{
		"yuv420p10le":    {PixFmt: "yuv420p10le", BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1},
		"yuv420p10be":    {PixFmt: "yuv420p10le", BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1},
		"yuv422p12le":    {PixFmt: "yuv422p12le", BitDepth: 12, ChromaShiftX: 1},
		"yuva444p12le":   {PixFmt: "yuv444p12le", BitDepth: 12},
		"yuv440p":        {PixFmt: "yuv440p", BitDepth: 8, ChromaShiftY: 1},
		"yuvj420p":       {PixFmt: "yuvj420p", BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1, FullRange: true},
		"yuv444p10msble": {PixFmt: "yuv444p10le", BitDepth: 10},
		"p010le":         {PixFmt: "yuv420p10le", BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1},
		"p016le":         {PixFmt: "yuv420p16le", BitDepth: 16, ChromaShiftX: 1, ChromaShiftY: 1},
		"y210le":         {PixFmt: "yuv422p10le", BitDepth: 10, ChromaShiftX: 1},
		"gbrp":           {PixFmt: "gbrp", BitDepth: 8, RGB: true},
		"gbrap":          {PixFmt: "gbrp", BitDepth: 8, RGB: true},
		"yuv444p12msbbe": {PixFmt: "yuv444p12le", BitDepth: 12},
		"rgb48le":        {PixFmt: "gbrp16le", BitDepth: 16, RGB: true},
		"x2rgb10le":      {PixFmt: "gbrp10le", BitDepth: 10, RGB: true},
	} {
		got, err := RawFormatOf(pixFmt)
		if err != nil || got != want {
			t.Errorf("%s: got %+v (%v), want %+v", pixFmt, got, err, want)
		}
	}
	for _, pixFmt := range []string{"gbrpf32le", "gbrapf16le", "rgbaf32le", "grayf32le"} {
		if _, err := RawFormatOf(pixFmt); !errors.Is(err, ErrFloatPixelFormat) {
			t.Errorf("%s: got %v, want %v", pixFmt, err, ErrFloatPixelFormat)
		}
	}
	for _, pixFmt := range []string{"gray10le", "yuv411p", "yuv410p", "yuvj411p", "pal8", "rgb565le", "xyz12le",
		"bayer_rggb16le", "yuv440p9le", "gbrap32le", "yuvj420p10le", "", "cuda", "gbrap12le", "gbrp10msbbe", "y210be"} {
		if format, err := RawFormatOf(pixFmt); err == nil || errors.Is(err, ErrFloatPixelFormat) {
			t.Errorf("%s: got %+v (%v), want a refusal", pixFmt, format, err)
		}
	}
	if size := (RawFormat{PixFmt: "yuv420p10le", BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1}).FrameSize(5, 3); size != (15+2*3*2)*2 {
		t.Errorf("a 5x3 4:2:0 10-bit frame: %d bytes", size)
	}
}

// rawTestRun runs ffmpeg, failing the test when it fails.
func rawTestRun(t *testing.T, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %s: %s\n%s", strings.Join(args, " "), err, output)
	}
}

// rawTestFrames returns frames of random samples in format, every sample within its bit depth.
func rawTestFrames(format RawFormat, width, height, frames int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 1))
	size := format.FrameSize(width, height) * frames
	b := make([]byte, size)
	if format.BitDepth == 8 {
		for i := range b {
			b[i] = byte(rng.IntN(256))
		}
		return b
	}
	for i := 0; i < size; i += 2 {
		v := rng.IntN(1 << format.BitDepth)
		b[i], b[i+1] = byte(v), byte(v>>8)
	}
	return b
}

// TestRawFormatsExist requires every format RawFormatOf returns to be one ffmpeg has.
func TestRawFormatsExist(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-hide_banner", "-pix_fmts").Output()
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, line := range strings.Split(string(output), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 {
			known[fields[1]] = true
		}
	}
	for format := range rawPlanarFormats {
		if !known[format] {
			t.Errorf("ffmpeg has no pixel format %s", format)
		}
	}
	for format, planar := range rawFormatsOther {
		if !known[format] {
			t.Errorf("ffmpeg has no pixel format %s", format)
		}
		if !rawPlanarFormats[planar] {
			t.Errorf("%s is written as %s, which is not among the planar formats", format, planar)
		}
	}
}

// rawTestPack writes frames of random samples in a decoded format by its layout, and returns them
// with the same samples in the planar format RawFormatOf gives for it: what ffmpeg must turn the
// first into. Alpha samples are random too, the planar format having none.
func rawTestPack(layout rawTestLayout, format RawFormat, width, height, frames int, seed uint64) (decoded, planar []byte) {
	rng := rand.New(rand.NewPCG(seed, 2))
	dims := func(c int) (w, h int) {
		if c == 1 || c == 2 {
			return (width + 1<<layout.log2ChromaW - 1) >> layout.log2ChromaW, (height + 1<<layout.log2ChromaH - 1) >> layout.log2ChromaH
		}
		return width, height
	}
	planes := 0
	for _, comp := range layout.components {
		planes = max(planes, comp.plane+1)
	}
	lineSizes, planeHeights, planeOffsets := make([]int, planes), make([]int, planes), make([]int, planes+1)
	for c, comp := range layout.components {
		w, h := dims(c)
		bytes := comp.step
		if layout.bitstream {
			bytes = comp.step / 8
		}
		lineSizes[comp.plane] = max(lineSizes[comp.plane], bytes*w)
		planeHeights[comp.plane] = max(planeHeights[comp.plane], h)
	}
	for p := range planes {
		planeOffsets[p+1] = planeOffsets[p] + lineSizes[p]*planeHeights[p]
	}
	frameSize := planeOffsets[planes]
	decoded = make([]byte, frameSize*frames)
	sample := 1
	if format.BitDepth > 8 {
		sample = 2
	}
	planarSize := format.FrameSize(width, height)
	planar = make([]byte, planarSize*frames)
	// the planes of the planar format: Y, Cb, Cr, or G, B, R
	planarOrder := []int{0, 1, 2}
	if format.RGB {
		planarOrder = []int{1, 2, 0}
	}
	planarOffset := func(c int) int {
		offset := 0
		for _, other := range planarOrder {
			if other == c {
				return offset
			}
			w, h := dims(other)
			if format.RGB {
				w, h = width, height
			}
			offset += w * h * sample
		}
		panic("no such component")
	}
	for f := range frames {
		frame := decoded[f*frameSize:]
		for c, comp := range layout.components {
			w, h := dims(c)
			for y := range h {
				for x := range w {
					v := uint64(rng.IntN(1 << comp.depth))
					if c < 3 {
						at := planarSize*f + planarOffset(c) + (y*w+x)*sample
						planar[at] = byte(v)
						if sample == 2 {
							planar[at+1] = byte(v >> 8)
						}
					}
					var at, size int
					if layout.bitstream {
						at, size = planeOffsets[comp.plane]+y*lineSizes[comp.plane]+x*comp.step/8, 4
						v <<= comp.offset
					} else {
						at = planeOffsets[comp.plane] + y*lineSizes[comp.plane] + x*comp.step + comp.offset
						v <<= comp.shift
						switch {
						case comp.shift+comp.depth <= 8:
							size = 1
							if layout.bigEndian {
								at++
							}
						case comp.shift+comp.depth <= 16:
							size = 2
						default:
							size = 4
						}
					}
					for i := range size {
						shift := 8 * i
						if layout.bigEndian {
							shift = 8 * (size - 1 - i)
						}
						frame[at+i] |= byte(v >> shift)
					}
				}
			}
		}
	}
	return decoded, planar
}

// rawTestUnread are the big-endian packed formats ffmpeg converts into no other format (ffmpeg
// 9.0.2 and its master build of 2026-12: "Impossible to convert between the formats"), which no
// decoder hands either, with the planar format of their samples: RawFormatOf refuses them.
var rawTestUnread = map[string]string{
	"y210be": "yuv422p10le", "y212be": "yuv422p12le", "y216be": "yuv422p16le", "xv30be": "yuv444p10le",
	"v30xbe": "yuv444p10le", "x2rgb10be": "gbrp10le", "x2bgr10be": "gbrp10le",
}

// TestRawFormatsDirect writes frames of random samples in every decoded format of rawTestLayouts,
// by its layout, and requires ffmpeg's rawvideo to write them in the planar format RawFormatOf gives
// for it with the very samples: the conversion of each format RawFormatOf takes changes no sample.
// The formats it refuses, at the very bit depth they hold, are those whose conversion was seen to
// change samples (rawFormatsInexact), and the test requires their refusal, as of the formats ffmpeg
// can not read (rawTestUnread). Every format of
// rawFormatsOther has a layout here. Run on odd sizes so that a subsampled chroma has a last
// sample of its own. Skipped without ffmpeg.
func TestRawFormatsDirect(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	for decoded := range rawFormatsOther {
		if _, found := rawTestLayouts[decoded]; !found {
			t.Errorf("%s has no layout among the tests'", decoded)
		}
	}
	dir := t.TempDir()
	const width, height = 67, 35
	for _, decoded := range slices.Sorted(maps.Keys(rawTestLayouts)) {
		layout := rawTestLayouts[decoded]
		format, err := RawFormatOf(decoded)
		if rawFormatsInexact[decoded] {
			if err == nil {
				t.Errorf("%s: written as %s, where its conversion changes samples", decoded, format.PixFmt)
			}
			continue
		}
		if planar, unread := rawTestUnread[decoded]; unread {
			if err == nil {
				t.Errorf("%s: written as %s, which ffmpeg does not convert it into", decoded, format.PixFmt)
			}
			if exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "rawvideo", "-pix_fmt", decoded,
				"-s", "16x16", "-i", os.DevNull, "-f", "rawvideo", "-pix_fmt", planar, "-y", os.DevNull).Run() == nil {
				t.Errorf("%s: ffmpeg converts it into %s, which RawFormatOf could take", decoded, planar)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %s", decoded, err)
			continue
		}
		for c, comp := range layout.components[:3] {
			if comp.depth != format.BitDepth {
				t.Errorf("%s: component %d of %d bits written at %d", decoded, c, comp.depth, format.BitDepth)
			}
		}
		if !format.RGB && (layout.log2ChromaW != format.ChromaShiftX || layout.log2ChromaH != format.ChromaShiftY) {
			t.Errorf("%s: chroma subsampled %d, %d written as %d, %d", decoded, layout.log2ChromaW, layout.log2ChromaH,
				format.ChromaShiftX, format.ChromaShiftY)
		}
		in, out := filepath.Join(dir, "in.raw"), filepath.Join(dir, "out.raw")
		raw, want := rawTestPack(layout, format, width, height, 2, uint64(len(decoded)))
		if err = os.WriteFile(in, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "rawvideo",
			"-pix_fmt", decoded, "-s", fmt.Sprintf("%dx%d", width, height), "-i", in, "-f", "rawvideo", "-pix_fmt", format.PixFmt, out).CombinedOutput()
		if err != nil {
			t.Errorf("%s to %s: %s: %s", decoded, format.PixFmt, err, rawTestFirstLine(output))
			continue
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			differ := 0
			for i := range min(len(got), len(want)) {
				if got[i] != want[i] {
					differ++
				}
			}
			t.Errorf("%s to %s: %d bytes of %d differ (%d bytes written)", decoded, format.PixFmt, differ, len(want), len(got))
		}
	}
	// a hardware decoder hands a stream of 10 or 12 bits a frame of 16-bit words holding its samples
	// in their top bits: NVDEC 12-bit 4:2:0 as p016le, 4:4:4 above 8 bits as yuv444p16le (ffmpeg
	// 9.0.2), written at the stream's own depth
	for _, hardware := range []struct{ decoded, layout, planar string }{
		{"p016le", "p012le", "yuv420p12le"}, {"p216le", "p212le", "yuv422p12le"}, {"p416le", "p412le", "yuv444p12le"},
		{"yuv444p16le", "yuv444p10msble", "yuv444p10le"}, {"yuv444p16le", "yuv444p12msble", "yuv444p12le"},
	} {
		format, err := RawFormatOf(hardware.planar)
		if err != nil {
			t.Fatal(err)
		}
		in, out := filepath.Join(dir, "in.raw"), filepath.Join(dir, "out.raw")
		raw, want := rawTestPack(rawTestLayouts[hardware.layout], format, width, height, 2, 3)
		if err = os.WriteFile(in, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "rawvideo",
			"-pix_fmt", hardware.decoded, "-s", fmt.Sprintf("%dx%d", width, height), "-i", in, "-f", "rawvideo", "-pix_fmt", format.PixFmt, out).CombinedOutput()
		if err != nil {
			t.Errorf("%s to %s: %s: %s", hardware.decoded, format.PixFmt, err, rawTestFirstLine(output))
			continue
		}
		if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s holding %s's samples to %s: not the samples (%v)", hardware.decoded, hardware.layout, format.PixFmt, err)
		}
	}
}

// rawTestClip writes frames of random samples in format (FFV1, the lossless codec of the masters)
// and returns its path and the raw frames.
func rawTestClip(t *testing.T, dir, name string, format RawFormat, width, height, frames int, extra ...string) (string, []byte) {
	t.Helper()
	raw := rawTestFrames(format, width, height, frames, uint64(len(name)))
	in := filepath.Join(dir, name+".raw")
	if err := os.WriteFile(in, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".mkv")
	rawTestRun(t, append(append([]string{"-f", "rawvideo", "-pix_fmt", format.PixFmt, "-s", fmt.Sprintf("%dx%d", width, height),
		"-r", "24", "-i", in}, extra...), "-c:v", "ffv1", path)...)
	return path, raw
}

// rawTestWriter records the frames written to it, checking every Write is one whole frame.
type rawTestWriter struct {
	t         *testing.T
	frameSize int
	frames    bytes.Buffer
	writes    int
}

func (w *rawTestWriter) Write(p []byte) (int, error) {
	w.writes++
	if len(p) != w.frameSize {
		w.t.Errorf("write %d: %d bytes instead of a frame of %d", w.writes, len(p), w.frameSize)
	}
	return w.frames.Write(p)
}

// rawTestFormats are the formats of the clips of FeedRawFrames and of the master's raw frames.
var rawTestFormats = []string{"yuv420p10le", "yuv422p12le", "yuv444p16le", "yuv420p", "gbrp12le", "gbrp"}

// TestFeedRawFrames feeds clips of random samples in several formats, at an odd size, and requires
// the bytes of the frames the clip was made of, one whole frame per Write, the count returned and
// reported; the frames of a clip off the frame grid, with no error line; and a picture size change
// mid-stream refused as FeedFrames refuses it. Skipped without ffmpeg.
func TestFeedRawFrames(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	dir := t.TempDir()
	const width, height, frames = 99, 37, 5
	for _, pixFmt := range rawTestFormats {
		format, err := RawFormatOf(pixFmt)
		if err != nil {
			t.Fatal(err)
		}
		clip, raw := rawTestClip(t, dir, pixFmt, format, width, height, frames)
		w := &rawTestWriter{t: t, frameSize: format.FrameSize(width, height)}
		var reported []int
		n, err := FeedRawFrames(t.Context(), FeedRawFramesConfig{Path: clip, Format: format, Width: width, Height: height, Output: w,
			RuntimeError: func(err error) { t.Errorf("%s: runtime error: %s", pixFmt, err) },
			FramesReport: func(frames int) { reported = append(reported, frames) }})
		if err != nil {
			t.Fatalf("%s: %s", pixFmt, err)
		}
		if n != frames || w.writes != frames || len(reported) == 0 || reported[len(reported)-1] != frames {
			t.Errorf("%s: %d frames returned, %d written, reported %v, want %d", pixFmt, n, w.writes, reported, frames)
		}
		if !bytes.Equal(w.frames.Bytes(), raw) {
			t.Errorf("%s: the frames fed are not the clip's", pixFmt)
		}
	}
	// frames half a frame off the grid: a clip's video 20.83 ms after a FLAC audio in Matroska, its
	// frames at 21, 63, 104 ms..., a third of them on the tick of their neighbour at 1/24 s; the
	// clip's frames, every one once, and no error line (logged per shared tick without the frames
	// numbered by their index)
	offGridFormat, err := RawFormatOf("yuv420p10le")
	if err != nil {
		t.Fatal(err)
	}
	const offGridFrames = 24
	offGridClip, offGridRaw := rawTestClip(t, dir, "offgridclip", offGridFormat, width, height, offGridFrames)
	offGridAudio := filepath.Join(dir, "offgrid_audio.mka")
	rawTestRun(t, "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "1.2", "-c:a", "flac", offGridAudio)
	offGrid := filepath.Join(dir, "offgrid.mkv")
	rawTestRun(t, "-itsoffset", "0.0208333", "-i", offGridClip, "-i", offGridAudio, "-map", "0:v", "-map", "1:a", "-c", "copy", offGrid)
	offGridWriter := &rawTestWriter{t: t, frameSize: offGridFormat.FrameSize(width, height)}
	n, err := FeedRawFrames(t.Context(), FeedRawFramesConfig{Path: offGrid, Format: offGridFormat, Width: width, Height: height,
		Output: offGridWriter, RuntimeError: func(err error) { t.Errorf("frames off the grid: runtime error: %s", err) }})
	if err != nil {
		t.Fatalf("frames off the grid: %s", err)
	}
	if n != offGridFrames || offGridWriter.writes != offGridFrames || !bytes.Equal(offGridWriter.frames.Bytes(), offGridRaw) {
		t.Errorf("frames off the grid: %d frames returned, %d written, want %d, the clip's: %t",
			n, offGridWriter.writes, offGridFrames, bytes.Equal(offGridWriter.frames.Bytes(), offGridRaw))
	}
	// a picture size change: two MPEG-TS parts joined by the concat protocol, which keeps the
	// sequence header of each (FFV1 parts joined by the concat demuxer keep the first part's
	// extradata, and the second part does not decode as 48x32)
	var parts []string
	for _, size := range []string{"64x32", "48x32"} {
		part := filepath.Join(dir, "part"+size+".ts")
		rawTestRun(t, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=24:duration=0.125", "-c:v", "mpeg2video", "-pix_fmt", "yuv420p", part)
		parts = append(parts, part)
	}
	format, _ := RawFormatOf("yuv420p")
	_, err = FeedRawFrames(t.Context(), FeedRawFramesConfig{Path: "concat:" + strings.Join(parts, "|"), Format: format, Width: 64, Height: 32,
		Output: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "changes its picture size or pixel format mid-stream (64x32 to 48x32): "+measurePictureChangeReasons.pictures) ||
		strings.Contains(err.Error(), "master") {
		t.Errorf("a picture size change: want it refused for the measure's reason, not the master's, got %v", err)
	}
}

// TestFFV1VideoMasterRawFrames writes the master of clips of random samples cut into segments, with
// the raw frames asked for: the frames written are the clip's, as decoded (an RGB clip converted to
// YUV for the master, a 4:4:4 one subsampled, the raw frames neither), and the segments are those
// of the same master written without the raw frames, packet for packet (framemd5); the progress
// counts the frames read. Skipped without ffmpeg.
func TestFFV1VideoMasterRawFrames(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	dir := t.TempDir()
	const width, height, frames = 96, 54, 12
	for _, pixFmt := range []string{"yuv420p10le", "yuv444p12le", "gbrp12le"} {
		format, err := RawFormatOf(pixFmt)
		if err != nil {
			t.Fatal(err)
		}
		// declared by setparams: an output option -colorspace has ffmpeg convert the pictures into
		// the matrix it names, from the one it assumes of raw frames, where setparams only declares
		params := "setparams=color_primaries=bt2020:color_trc=smpte2084"
		if !format.RGB {
			params += ":colorspace=bt2020nc"
		}
		extra := []string{"-vf", params}
		clip, raw := rawTestClip(t, dir, "master_"+pixFmt, format, width, height, frames, extra...)
		var rgbToYUV YUVMatrix
		if format.RGB {
			rgbToYUV = YUVMatrixBT2020NC
		}
		master := func(name string, w io.Writer) (reported []int) {
			t.Helper()
			segments := filepath.Join(dir, name)
			if err := os.Mkdir(segments, 0o755); err != nil {
				t.Fatal(err)
			}
			config := FFV1VideoMasterConfig{InputFilePath: clip, RGBToYUV: rgbToYUV, SegmentsDir: segments, ScenesFrames: []int{5, 9},
				RuntimeError: func(err error) { t.Errorf("%s: runtime error: %s", name, err) },
				StatsReport:  func(stats ProgressStats) { reported = append(reported, stats.CurrentFrame) }}
			if w != nil {
				config.RawFrames, config.RawFormat, config.RawWidth, config.RawHeight = w, format, width, height
			}
			if err := FFV1VideoMaster(t.Context(), config); err != nil {
				t.Fatalf("%s: %s", name, err)
			}
			return
		}
		w := &rawTestWriter{t: t, frameSize: format.FrameSize(width, height)}
		reported := master(pixFmt+"_raw", w)
		master(pixFmt+"_plain", nil)
		if !bytes.Equal(w.frames.Bytes(), raw) || w.writes != frames {
			t.Errorf("%s: %d frames written, the clip's: %t", pixFmt, w.writes, bytes.Equal(w.frames.Bytes(), raw))
		}
		if len(reported) == 0 || reported[len(reported)-1] != frames || !slices.IsSorted(reported) {
			t.Errorf("%s: progress reported %v, want up to %d", pixFmt, reported, frames)
		}
		for i := range 3 {
			name := fmt.Sprintf(SegmentOutputFormat, i)
			a, b := rawTestFrameMD5(t, filepath.Join(dir, pixFmt+"_raw", name)), rawTestFrameMD5(t, filepath.Join(dir, pixFmt+"_plain", name))
			if a != b {
				t.Errorf("%s, %s: the segments differ with the raw frames asked for", pixFmt, name)
			}
		}
	}
}

// TestFFV1VideoMasterRawFramesStreams writes the master of three sources whose raw frames depend on
// the options of the raw output itself: a clip missing 3 frames in its middle, whose raw frames
// must be the clip's 9 others, each once (without -fps_mode passthrough on that output, ffmpeg
// fills the hole at the clip's rate), an MP4 file listing its cover before its video, whose raw
// frames must be its video's (with -map 0:v:0, the cover's), and a clip whose frames sit half a
// frame off the grid, whose raw frames must be the clip's with no error said (without
// frameIndexTimestamps on that output, the rawvideo muxer's "non monotonically increasing dts" line
// per shared tick, 4 for its 12 frames). Skipped without ffmpeg and ffprobe.
func TestFFV1VideoMasterRawFramesStreams(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	master := func(name, input string, format RawFormat, width, height int) *rawTestWriter {
		t.Helper()
		w := &rawTestWriter{t: t, frameSize: format.FrameSize(width, height)}
		config := FFV1VideoMasterConfig{InputFilePath: input, OutputFilePath: filepath.Join(dir, name+"_master.mkv"),
			RawFrames: w, RawFormat: format, RawWidth: width, RawHeight: height,
			RuntimeError: func(err error) { t.Errorf("%s: runtime error: %s", name, err) }}
		if err := FFV1VideoMaster(t.Context(), config); err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		return w
	}
	// a hole of 3 frames: the clip's frames 0 to 3 and 7 to 11, timestamps kept
	format, err := RawFormatOf("yuv420p10le")
	if err != nil {
		t.Fatal(err)
	}
	const width, height, frames = 64, 36, 12
	clip, raw := rawTestClip(t, dir, "full", format, width, height, frames)
	hole := filepath.Join(dir, "hole.mkv")
	rawTestRun(t, "-i", clip, "-vf", "select='not(between(n,4,6))'", "-fps_mode", "passthrough", "-c:v", "ffv1", hole)
	size := format.FrameSize(width, height)
	want := append(slices.Clone(raw[:4*size]), raw[7*size:]...)
	if w := master("hole", hole, format, width, height); w.writes != frames-3 || !bytes.Equal(w.frames.Bytes(), want) {
		t.Errorf("a clip missing 3 frames: %d frames written, want %d, the clip's: %t", w.writes, frames-3, bytes.Equal(w.frames.Bytes(), want))
	}
	// a cover listed first: the video's frames, as FeedRawFrames gives those of the file without it
	ctx := t.Context()
	video := filepath.Join(dir, "video.mkv")
	cover := filepath.Join(dir, "cover.png")
	rawTestRun(t, "-f", "lavfi", "-i", "testsrc2=size=96x54:rate=24", "-frames:v", "10", "-c:v", "mpeg4", "-q:v", "5", video)
	rawTestRun(t, "-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", cover)
	coverLast := filepath.Join(dir, "coverlast.mp4")
	withCoverMP4(t, ctx, video, cover, coverLast)
	coverFirst := filepath.Join(dir, "coverfirst.mp4")
	coverFirstMP4(t, ctx, coverLast, coverFirst)
	yuv, err := RawFormatOf("yuv420p")
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	if _, err := FeedRawFrames(ctx, FeedRawFramesConfig{Path: video, Format: yuv, Width: 96, Height: 54, Output: &plain}); err != nil {
		t.Fatal(err)
	}
	if w := master("coverfirst", coverFirst, yuv, 96, 54); w.writes != 10 || !bytes.Equal(w.frames.Bytes(), plain.Bytes()) {
		t.Errorf("a cover listed first: %d frames written, want 10, the video's: %t", w.writes, bytes.Equal(w.frames.Bytes(), plain.Bytes()))
	}
	// frames half a frame off the grid: the video of the clip 20.83 ms after a FLAC audio in
	// Matroska, its frames at 21, 63, 104 ms..., a third of them on the tick of their neighbour at
	// 1/24 s; every frame written once, and no error line (master's RuntimeError fails the test)
	audio := filepath.Join(dir, "offgrid_audio.mka")
	rawTestRun(t, "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "0.6", "-c:a", "flac", audio)
	offGrid := filepath.Join(dir, "offgrid.mkv")
	rawTestRun(t, "-itsoffset", "0.0208333", "-i", clip, "-i", audio, "-map", "0:v", "-map", "1:a", "-c", "copy", offGrid)
	if w := master("offgrid", offGrid, format, width, height); w.writes != frames || !bytes.Equal(w.frames.Bytes(), raw) {
		t.Errorf("frames off the grid: %d frames written, want %d, the clip's: %t", w.writes, frames, bytes.Equal(w.frames.Bytes(), raw))
	}
}

// rawTestFrameMD5 is ffmpeg's framemd5 of a file's packets, its header lines aside.
func rawTestFrameMD5(t *testing.T, path string) string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0", "-c", "copy",
		"-f", "framemd5", "-").Output()
	if err != nil {
		t.Fatalf("framemd5 of %s: %s", path, err)
	}
	var lines []string
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return fmt.Sprintf("%x", md5.Sum([]byte(strings.Join(lines, "\n"))))
}

// TestRawFramesStop stops FeedRawFrames and the master's raw frames for real on a long clip: the
// writer failing on its third frame, and the context cancelled on it. Each call returns promptly
// with its cause, nothing is written after it, the ffmpeg process is gone and no goroutine of this
// module is left. Skipped on Unix without pgrep and ps.
func TestRawFramesStop(t *testing.T) {
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	needsProcessTools(t)
	errWriter := errors.New("the reader is gone")
	format, _ := RawFormatOf("yuv420p10le")
	for _, master := range []bool{false, true} {
		for _, cancelled := range []bool{false, true} {
			name := fmt.Sprintf("master %t, cancelled %t", master, cancelled)
			t.Run(name, func(t *testing.T) {
				goroutines := runtime.NumGoroutine()
				moduleBefore := feedFramesModuleGoroutines()
				dir := t.TempDir()
				clip := filepath.Join(dir, "long-"+strconv.FormatInt(time.Now().UnixNano(), 36)+".mkv")
				rawTestRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=100", "-c:v", "mpeg4", "-q:v", "10", clip)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var found []testProcess
				var findErr error
				w := &feedFramesStoppingWriter{at: 3, stop: func() error {
					found, findErr = ffmpegReading(clip)
					if cancelled {
						cancel()
						return nil
					}
					return errWriter
				}}
				var err error
				var frames int
				start := time.Now()
				if master {
					err = FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: clip, OutputFilePath: filepath.Join(dir, "master.mkv"),
						RawFrames: w, RawFormat: format, RawWidth: 320, RawHeight: 240})
				} else {
					frames, err = FeedRawFrames(ctx, FeedRawFramesConfig{Path: clip, Format: format, Width: 320, Height: 240, Output: w})
				}
				if time.Since(start) > 5*time.Second {
					t.Errorf("took %s to return", time.Since(start))
				}
				want := errWriter
				if cancelled {
					want = context.Canceled
				}
				if !errors.Is(err, want) || w.writes != 3 || (!master && frames != 2+btoi(cancelled)) {
					t.Errorf("got %v after %d writes (%d frames), want %v after 3", err, w.writes, frames, want)
				}
				if findErr != nil {
					t.Fatalf("no ffmpeg process found while it was feeding the frames: %s", findErr)
				}
				if state, left := processLeft(t, found[0]); left {
					t.Errorf("the ffmpeg process %s is still there (state %s)", found[0], state)
				}
				left := func() (stacks []string) {
					for header, stack := range feedFramesModuleGoroutines() {
						if _, before := moduleBefore[header]; !before {
							stacks = append(stacks, stack)
						}
					}
					return
				}
				for deadline := time.Now().Add(time.Second); (runtime.NumGoroutine() > goroutines || len(left()) > 0) && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
				if stacks := left(); len(stacks) > 0 {
					t.Errorf("%d goroutines of this module left:\n%s", len(stacks), strings.Join(stacks, "\n\n"))
				}
			})
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// rawTestFirstLine is the first line of ffmpeg's output, its error.
func rawTestFirstLine(output []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	return line
}
