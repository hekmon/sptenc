package main

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// concatSource is the lavfi source the files of these tests are made of: half a second of 64x64
// testsrc2 at 24 fps, the picture size and the frame rate being the source's.
const concatSource = "testsrc2=size=64x64:rate=24/1:duration=0.5"

// sameDeclarations is concatSameDeclarations given files that declare no PQ transfer: a file whose
// first frame is read fails the test, an SDR file being compared on what its stream declares alone.
func sameDeclarations(t *testing.T, path, firstPath string, video, first *ffmpeg.FFProbeBinaryStream) error {
	t.Helper()
	return concatSameDeclarations(t.Context(), path, firstPath, video, first, func(_ context.Context, read string) (ffmpeg.FFProbeFrame, error) {
		t.Errorf("the first frame of %s was read, comparing files that declare no PQ transfer", read)
		return ffmpeg.FFProbeFrame{}, fmt.Errorf("the first frame of %s was read", read)
	})
}

// concatSourceOf is concatSource of another picture size and frame rate.
func concatSourceOf(width, height int, rate string) string {
	return "testsrc2=size=" + strconv.Itoa(width) + "x" + strconv.Itoa(height) + ":rate=" + rate + ":duration=0.5"
}

// concatFile makes a file of concatSource in dir, written with the ffmpeg output options given, and
// returns its path and the first video stream of its probe: every case asserts what its files
// declare before it relies on it (see testSegmentDeclaring for which properties stick). MP4 files
// merged to test another property are written in the time base of the files they are merged with
// (-video_track_timescale), a different one being refused.
func concatFile(t *testing.T, ctx context.Context, dir, name string, options ...string) (string, *ffmpeg.FFProbeBinaryStream) {
	t.Helper()
	return concatFileOf(t, ctx, dir, name, concatSource, options...)
}

// concatFileOf is concatFile with the lavfi source given, for a file at another frame rate or of
// another picture size.
func concatFileOf(t *testing.T, ctx context.Context, dir, name, source string, options ...string) (string, *ffmpeg.FFProbeBinaryStream) {
	t.Helper()
	path := testSegmentDeclaring(t, ctx, dir, name, source, options...)
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	video := stats.VideoTrack()
	if video == nil {
		t.Fatalf("%s holds no video stream", name)
	}
	return path, video
}

// concatYUV420P makes the plain file of these tests, FFV1 YUV 4:2:0 of concatSource: the tv range,
// no matrix, primaries or transfer, progressive, 24 fps, 64x64.
func concatYUV420P(t *testing.T, ctx context.Context, dir, name string, options ...string) (string, *ffmpeg.FFProbeBinaryStream) {
	t.Helper()
	return concatFile(t, ctx, dir, name, append(options, "-pix_fmt", "yuv420p", "-c:v", "ffv1")...)
}

// concatDir copies the files given into a directory of its own, under the names the listing sorts in
// the order they were given (seg_01, seg_02 and so on, each keeping its extension), and returns it:
// the first file of that directory is the first file given.
func concatDir(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("failed to read %s: %s", file, err)
		}
		name := filepath.Join(dir, fmt.Sprintf("seg_%02d%s", i+1, filepath.Ext(file)))
		if err = os.WriteFile(name, data, 0o644); err != nil {
			t.Fatalf("failed to write %s: %s", name, err)
		}
	}
	return dir
}

// concatRun runs the concat command for real on dir, into an output file and a temporary directory
// of its own, and returns the output path, the log of the run and its error.
func concatRun(t *testing.T, dir string, args ...string) (outputPath, log string, err error) {
	t.Helper()
	work := t.TempDir()
	outputPath = filepath.Join(work, "output.mkv")
	run := append([]string{"--" + debugFlagName, "concat", "--" + tmpDirFlagName, work}, args...)
	log, err = runSptenc(t, nil, append(run, dir, outputPath)...)
	return
}

// concatRefused checks that a run of the concat command on dir was refused with the error given,
// that it wrote no output file, and that it left nothing behind: every refusal of the files happens
// before anything is written, so the temporary directory of the run is gone and nothing says it was
// left for inspection.
func concatRefused(t *testing.T, dir, refusal string, args ...string) {
	t.Helper()
	outputPath, log, err := concatRun(t, dir, args...)
	if err == nil {
		t.Errorf("%q: expected the files refused, the run completed\n%s", refusal, log)
		return
	}
	if !strings.Contains(log, refusal) {
		t.Errorf("expected %q in:\n%s", refusal, log)
	}
	if _, statErr := os.Stat(outputPath); statErr == nil {
		t.Errorf("%q: expected no output file", refusal)
	}
	if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
		t.Errorf("%q: nothing was written, expected no %q in:\n%s", refusal, left, log)
	}
	entries, readErr := os.ReadDir(filepath.Dir(outputPath))
	if readErr != nil {
		t.Fatalf("%q: failed to read the working directory of the run: %s", refusal, readErr)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("%q: nothing was written, expected nothing left in the working directory of the run, got %s",
			refusal, strings.Join(names, ", "))
	}
}

// concatVideoPTS returns the presentation timestamps of the video packets of a file, sorted.
func concatVideoPTS(t *testing.T, ctx context.Context, path string) []string {
	t.Helper()
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "packet=pts_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("failed to read the video packets of %s: %s", path, err)
	}
	pts := strings.Fields(string(output))
	slices.Sort(pts)
	return pts
}

// concatVideoTimestamps returns the presentation timestamps of the video packets of a file in
// seconds, sorted, and the tick of the video's time base. Read as rationals from the integers of
// the file: ffmpeg's Matroska muxer writes 1/1000 up to 9.0.2, and its master build of 2026-12
// (N-130592) 1/100000 for a file holding audio, 1/1000 still for the video alone, so the times of
// two files compare only once their time bases are taken into account.
func concatVideoTimestamps(t *testing.T, ctx context.Context, path string) (pts []*big.Rat, tick *big.Rat) {
	t.Helper()
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=time_base", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("failed to read the time base of %s: %s", path, err)
	}
	timeBase := strings.TrimRight(strings.TrimSpace(string(output)), ",")
	tick, ok := new(big.Rat).SetString(timeBase)
	if !ok || tick.Sign() <= 0 || strings.Contains(timeBase, "\n") {
		t.Fatalf("time base %q of the video of %s", timeBase, path)
	}
	output, err = exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "packet=pts", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("failed to read the video packets of %s: %s", path, err)
	}
	for _, line := range strings.Fields(string(output)) {
		value, err := strconv.ParseInt(strings.TrimRight(line, ","), 10, 64)
		if err != nil {
			t.Fatalf("timestamp %q of %s: %s", line, path, err)
		}
		pts = append(pts, new(big.Rat).Mul(big.NewRat(value, 1), tick))
	}
	slices.SortFunc(pts, (*big.Rat).Cmp)
	return pts, tick
}

// roundToTick returns a time in seconds rounded to a multiple of tick, halves away from zero, as
// ffmpeg's rescaling of a timestamp to a coarser time base rounds.
func roundToTick(seconds, tick *big.Rat) *big.Rat {
	ticks := new(big.Rat).Quo(seconds, tick)
	twice := new(big.Int).Mul(ticks.Num(), big.NewInt(2))
	twiceDen := new(big.Int).Mul(ticks.Denom(), big.NewInt(2))
	rounded := new(big.Int)
	if ticks.Sign() >= 0 {
		rounded.Div(new(big.Int).Add(twice, ticks.Denom()), twiceDen)
	} else {
		rounded.Div(new(big.Int).Add(new(big.Int).Neg(twice), ticks.Denom()), twiceDen)
		rounded.Neg(rounded)
	}
	return new(big.Rat).Mul(new(big.Rat).SetInt(rounded), tick)
}

// TestConcatNoVideoStream runs concat for real on a directory holding a file with no video stream:
// it is refused wherever it sits, in second position as in first, naming the file, and nothing is
// written.
func TestConcatNoVideoStream(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	video, _ := concatYUV420P(t, ctx, dir, "video.mkv")
	audio := testSegmentDeclaring(t, ctx, dir, "audio.mkv", "sine=frequency=440:duration=0.5", "-c:a", "flac")
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: audio})
	if err != nil {
		t.Fatal(err)
	}
	if stats.VideoTrack() != nil {
		t.Fatalf("%s was expected to hold no video stream", audio)
	}
	concatRefused(t, concatDir(t, video, audio, video), "no video stream found in seg_02.mkv")
	concatRefused(t, concatDir(t, audio, video, video), "no video stream found in seg_01.mkv")
}

// TestConcatVideoCodec compares real files of two video codecs: a file holding another codec than
// the first one is refused, naming both files and both codecs. The comparison is off when the first
// file declares no codec, and a later file declaring none where the first declares one is refused,
// the refusal saying that it declares none: no file written here probes without a codec, so those
// two cases are made of probe reports.
func TestConcatVideoCodec(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	ffv1Path, ffv1 := concatYUV420P(t, ctx, dir, "seg_01.mkv")
	mpeg4Path, mpeg4 := concatFile(t, ctx, dir, "seg_02.mkv", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
	if ffv1.CodecName != "ffv1" || mpeg4.CodecName != "mpeg4" {
		t.Fatalf("the files declare %q and %q, want ffv1 and mpeg4", ffv1.CodecName, mpeg4.CodecName)
	}
	if err := sameDeclarations(t, mpeg4Path, mpeg4Path, mpeg4, mpeg4); err != nil {
		t.Errorf("two files of one codec: %s", err)
	}
	refusal := "seg_02.mkv holds mpeg4 video where seg_01.mkv holds ffv1 video: the files of a directory must all hold the same video codec"
	if err := sameDeclarations(t, mpeg4Path, ffv1Path, mpeg4, ffv1); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
	declaring := func(codec ffmpeg.CodecName) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{CodecName: codec, Width: 64, Height: 64, PixFmt: "yuv420p",
			ColorRange: "tv", RFrameRate: "24/1"}
	}
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring("mpeg4"), declaring("")); err != nil {
		t.Errorf("the first file declaring no codec: %s", err)
	}
	refusal = "b.mkv holds no video codec where a.mkv holds ffv1 video"
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring(""), declaring("ffv1")); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
}

// TestConcatPictureSize compares real files of several picture sizes: a file of another height or
// another width than the first one is refused, naming both files and both sizes. The comparison is
// off when the first file declares no size, and a later file declaring none is refused, those two
// cases made of probe reports as no file written here probes without a size.
func TestConcatPictureSize(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	sized := func(name string, width, height int) (string, *ffmpeg.FFProbeBinaryStream) {
		path, video := concatFileOf(t, ctx, dir, name, concatSourceOf(width, height, "24/1"),
			"-pix_fmt", "yuv420p", "-c:v", "ffv1")
		if video.Width != width || video.Height != height {
			t.Fatalf("%s declares %dx%d, want %dx%d", name, video.Width, video.Height, width, height)
		}
		return path, video
	}
	squarePath, square := sized("seg_01.mkv", 64, 64)
	shorterPath, shorter := sized("seg_02.mkv", 64, 48)
	narrowerPath, narrower := sized("seg_03.mkv", 48, 64)
	if err := sameDeclarations(t, squarePath, squarePath, square, square); err != nil {
		t.Errorf("two files of one size: %s", err)
	}
	for _, tc := range []struct {
		path    string
		video   *ffmpeg.FFProbeBinaryStream
		refusal string
	}{
		{shorterPath, shorter, "seg_02.mkv holds 64x48 pictures where seg_01.mkv holds 64x64 pictures: the files of a directory must all have the same picture size"},
		{narrowerPath, narrower, "seg_03.mkv holds 48x64 pictures where seg_01.mkv holds 64x64 pictures: the files of a directory must all have the same picture size"},
	} {
		if err := sameDeclarations(t, tc.path, squarePath, tc.video, square); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
	declaring := func(width, height int) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{CodecName: "ffv1", Width: width, Height: height, PixFmt: "yuv420p",
			ColorRange: "tv", RFrameRate: "24/1"}
	}
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring(64, 64), declaring(0, 0)); err != nil {
		t.Errorf("the first file declaring no picture size: %s", err)
	}
	refusal := "b.mkv holds no picture size where a.mkv holds 64x64 pictures"
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring(0, 64), declaring(64, 64)); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
}

// TestConcatPixelFormat compares real files of several pixel formats: one rule on the whole format,
// so another bit depth, another chroma subsampling and RGB pictures among YUV ones are all refused,
// naming both files and both formats. The comparison is off when the first file declares no format,
// and a later file declaring none is refused, those two cases made of probe reports.
func TestConcatPixelFormat(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	format := func(name, pixFmt string) (string, *ffmpeg.FFProbeBinaryStream) {
		path, video := concatFile(t, ctx, dir, name, "-pix_fmt", pixFmt, "-c:v", "ffv1")
		if video.PixFmt != pixFmt {
			t.Fatalf("%s declares %s, want %s", name, video.PixFmt, pixFmt)
		}
		return path, video
	}
	tenBitPath, tenBit := format("seg_01.mkv", "yuv420p10le")
	eightBitPath, eightBit := format("seg_02.mkv", "yuv420p")
	fullChromaPath, fullChroma := format("seg_03.mkv", "yuv444p10le")
	rgbPath, rgb := format("seg_04.mkv", "gbrp10le")
	if err := sameDeclarations(t, tenBitPath, tenBitPath, tenBit, tenBit); err != nil {
		t.Errorf("two files of one pixel format: %s", err)
	}
	for _, tc := range []struct {
		path    string
		video   *ffmpeg.FFProbeBinaryStream
		refusal string
	}{
		{eightBitPath, eightBit, "seg_02.mkv holds yuv420p pictures where seg_01.mkv holds yuv420p10le pictures: the files of a directory must all hold the same pixel format"},
		{fullChromaPath, fullChroma, "seg_03.mkv holds yuv444p10le pictures where seg_01.mkv holds yuv420p10le pictures: the files of a directory must all hold the same pixel format"},
		{rgbPath, rgb, "seg_04.mkv holds gbrp10le pictures where seg_01.mkv holds yuv420p10le pictures: the files of a directory must all hold the same pixel format"},
	} {
		if err := sameDeclarations(t, tc.path, tenBitPath, tc.video, tenBit); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
	declaring := func(pixFmt string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{CodecName: "ffv1", Width: 64, Height: 64, PixFmt: pixFmt,
			ColorRange: "tv", RFrameRate: "24/1"}
	}
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring("yuv420p"), declaring("")); err != nil {
		t.Errorf("the first file declaring no pixel format: %s", err)
	}
	refusal := "b.mkv holds no pixel format where a.mkv holds yuv420p pictures"
	if err := sameDeclarations(t, "b.mkv", "a.mkv", declaring(""), declaring("yuv420p")); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
}

// TestConcatColorRange compares real files of two color ranges: a file declaring another range than
// the first one is refused, the refusal naming the range each file declares and not the range it is
// read in, and saying that a file declaring none is read as limited only where one of the two is in
// that case. A missing range is the limited one (rangeOrLimited), so a file declaring none and a
// file declaring tv are accepted: FFV1 in Matroska always declares a range, mpeg4 in MP4 declares
// none and mpeg4 in Matroska declares tv.
func TestConcatColorRange(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	limitedPath, limited := concatYUV420P(t, ctx, dir, "seg_01.mkv")
	fullPath, full := concatYUV420P(t, ctx, dir, "seg_02.mkv", "-color_range", "pc")
	// the MP4 file counts its timestamps in Matroska's 1/1000, which the concat requires of files
	// merged together (see concatSameDeclarations, WHY THE TIME BASE IS COMPARED)
	noRangePath, noRange := concatFile(t, ctx, dir, "seg_03.mp4", "-pix_fmt", "yuv420p", "-c:v", "mpeg4", "-video_track_timescale", "1000")
	fullMPEG4Path, fullMPEG4 := concatFile(t, ctx, dir, "seg_04.mkv", "-color_range", "pc", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
	limitedMPEG4Path, limitedMPEG4 := concatFile(t, ctx, dir, "seg_05.mkv", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
	if limited.ColorRange != "tv" || full.ColorRange != "pc" || noRange.ColorRange != "" ||
		fullMPEG4.ColorRange != "pc" || limitedMPEG4.ColorRange != "tv" {
		t.Fatalf("the files declare %q, %q, %q, %q and %q, want tv, pc, none, pc and tv",
			limited.ColorRange, full.ColorRange, noRange.ColorRange, fullMPEG4.ColorRange, limitedMPEG4.ColorRange)
	}
	for _, files := range [][2]string{{noRangePath, limitedMPEG4Path}, {limitedMPEG4Path, noRangePath}} {
		video, first := noRange, limitedMPEG4
		if files[0] == limitedMPEG4Path {
			video, first = limitedMPEG4, noRange
		}
		if err := sameDeclarations(t, files[0], files[1], video, first); err != nil {
			t.Errorf("%s against %s: %s", filepath.Base(files[0]), filepath.Base(files[1]), err)
		}
	}
	for _, tc := range []struct {
		path, firstPath string
		video, first    *ffmpeg.FFProbeBinaryStream
		refusal, absent string
	}{
		{fullPath, limitedPath, full, limited, "seg_02.mkv declares the pc color range where seg_01.mkv declares the tv color range: the files of a directory must all declare the same color range", "declaring none"},
		{fullMPEG4Path, noRangePath, fullMPEG4, noRange, "seg_04.mkv declares the pc color range where seg_03.mp4 declares no color range: the files of a directory must all declare the same color range, a file declaring none being read as limited (tv)", ""},
		{noRangePath, fullMPEG4Path, noRange, fullMPEG4, "seg_03.mp4 declares no color range where seg_04.mkv declares the pc color range: the files of a directory must all declare the same color range, a file declaring none being read as limited (tv)", ""},
	} {
		err := sameDeclarations(t, tc.path, tc.firstPath, tc.video, tc.first)
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
			continue
		}
		if tc.absent != "" && strings.Contains(err.Error(), tc.absent) {
			t.Errorf("%q: must not say %q", err, tc.absent)
		}
	}
}

// TestConcatColorDescription compares real files of several matrices, primaries and transfers: a
// file declaring another one than the first is refused, naming which of the three differs, both
// files and both values, where labels the rest of the code reads as one value are accepted
// (smpte170m against bt470bg, the reserved value against a file declaring nothing). "Not declared"
// is a value of its own: a file declaring a matrix against one declaring none is refused, in both
// orders.
func TestConcatColorDescription(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	plainPath, plain := concatYUV420P(t, ctx, dir, "seg_01.mkv")
	bt709Path, bt709 := concatYUV420P(t, ctx, dir, "seg_02.mkv", "-colorspace", "bt709")
	smpte170mPath, smpte170m := concatYUV420P(t, ctx, dir, "seg_03.mkv", "-colorspace", "smpte170m")
	bt470bgPath, bt470bg := concatYUV420P(t, ctx, dir, "seg_04.mkv", "-colorspace", "bt470bg")
	primariesPath, primaries := concatYUV420P(t, ctx, dir, "seg_05.mkv", "-vf", "setparams=color_primaries=smpte170m")
	transferPath, transfer := concatYUV420P(t, ctx, dir, "seg_06.mkv", "-vf", "setparams=color_trc=smpte170m")
	// mpeg2video and libsvtav1 keep the reserved primaries and transfer the setparams filter gives
	// them: reserved means "not declared" as unknown does. ffprobe 9.0.2 prints the reserved value
	// for both codecs; the ffprobe of ffmpeg's master build of 2026-12 (N-130592) prints it for the
	// AV1 file and prints neither property for the MPEG-2 one, reading its value as not declared.
	// The AV1 pair compares the reserved value on every build, the MPEG-2 one wherever ffprobe
	// prints it (the AV1 pair in a subtest of its own, skipped without libsvtav1).
	reservedPath, reserved := concatFile(t, ctx, dir, "seg_07.mkv", "-vf", "setparams=color_primaries=3:color_trc=3",
		"-pix_fmt", "yuv420p", "-c:v", "mpeg2video")
	undeclaredPath, undeclared := concatFile(t, ctx, dir, "seg_08.mkv", "-pix_fmt", "yuv420p", "-c:v", "mpeg2video")
	if plain.ColorSpace != "" || plain.ColorPrimaries != "" || plain.ColorTransfer != "" {
		t.Fatalf("seg_01.mkv declares the %q matrix, %q primaries and the %q transfer, want none of the three",
			plain.ColorSpace, plain.ColorPrimaries, plain.ColorTransfer)
	}
	if bt709.ColorSpace != "bt709" || smpte170m.ColorSpace != "smpte170m" || bt470bg.ColorSpace != "bt470bg" {
		t.Fatalf("the matrices declared are %q, %q and %q, want bt709, smpte170m and bt470bg",
			bt709.ColorSpace, smpte170m.ColorSpace, bt470bg.ColorSpace)
	}
	if primaries.ColorPrimaries != "smpte170m" || transfer.ColorTransfer != "smpte170m" {
		t.Fatalf("the primaries and the transfer declared are %q and %q, want smpte170m and smpte170m",
			primaries.ColorPrimaries, transfer.ColorTransfer)
	}
	switch [2]string{reserved.ColorPrimaries, reserved.ColorTransfer} {
	case [2]string{"reserved", "reserved"}:
	case [2]string{"", ""}:
		t.Logf("seg_07.mkv declares neither primaries nor a transfer to this ffprobe, which reads their reserved value as not declared: the reserved value is compared on the AV1 files alone, where libsvtav1 is there")
	default:
		t.Fatalf("seg_07.mkv declares %q primaries and the %q transfer, want the reserved value for both, or neither",
			reserved.ColorPrimaries, reserved.ColorTransfer)
	}
	if undeclared.ColorPrimaries != "" || undeclared.ColorTransfer != "" {
		t.Fatalf("seg_08.mkv declares %q primaries and the %q transfer, want neither",
			undeclared.ColorPrimaries, undeclared.ColorTransfer)
	}
	type file struct {
		path  string
		video *ffmpeg.FFProbeBinaryStream
	}
	for _, pair := range [][2]file{
		{{smpte170mPath, smpte170m}, {bt470bgPath, bt470bg}},
		{{bt470bgPath, bt470bg}, {smpte170mPath, smpte170m}},
		{{reservedPath, reserved}, {undeclaredPath, undeclared}},
		{{undeclaredPath, undeclared}, {reservedPath, reserved}},
	} {
		if err := sameDeclarations(t, pair[0].path, pair[1].path, pair[0].video, pair[1].video); err != nil {
			t.Errorf("%s against %s: %s", filepath.Base(pair[0].path), filepath.Base(pair[1].path), err)
		}
	}
	t.Run("AV1, reserved against not declared", func(t *testing.T) {
		if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has("libsvtav1") {
			t.Skipf("libsvtav1 not available (%v)", err)
		}
		reservedAV1Path, reservedAV1 := concatFile(t, ctx, dir, "seg_09.mkv", "-vf", "setparams=color_primaries=3:color_trc=3",
			"-pix_fmt", "yuv420p", "-c:v", "libsvtav1")
		undeclaredAV1Path, undeclaredAV1 := concatFile(t, ctx, dir, "seg_10.mkv", "-pix_fmt", "yuv420p", "-c:v", "libsvtav1")
		if reservedAV1.ColorPrimaries != "reserved" || reservedAV1.ColorTransfer != "reserved" {
			t.Fatalf("seg_09.mkv declares %q primaries and the %q transfer, want the reserved value for both",
				reservedAV1.ColorPrimaries, reservedAV1.ColorTransfer)
		}
		if undeclaredAV1.ColorPrimaries != "" || undeclaredAV1.ColorTransfer != "" {
			t.Fatalf("seg_10.mkv declares %q primaries and the %q transfer, want neither",
				undeclaredAV1.ColorPrimaries, undeclaredAV1.ColorTransfer)
		}
		for _, pair := range [][2]file{
			{{reservedAV1Path, reservedAV1}, {undeclaredAV1Path, undeclaredAV1}},
			{{undeclaredAV1Path, undeclaredAV1}, {reservedAV1Path, reservedAV1}},
		} {
			if err := sameDeclarations(t, pair[0].path, pair[1].path, pair[0].video, pair[1].video); err != nil {
				t.Errorf("%s against %s: %s", filepath.Base(pair[0].path), filepath.Base(pair[1].path), err)
			}
		}
	})
	for _, tc := range []struct {
		path, firstPath string
		video, first    *ffmpeg.FFProbeBinaryStream
		refusal         string
	}{
		{bt709Path, plainPath, bt709, plain, "seg_02.mkv declares the bt709 matrix where seg_01.mkv declares no matrix: the files of a directory must all declare the same matrix"},
		{plainPath, bt709Path, plain, bt709, "seg_01.mkv declares no matrix where seg_02.mkv declares the bt709 matrix: the files of a directory must all declare the same matrix"},
		{smpte170mPath, bt709Path, smpte170m, bt709, "seg_03.mkv declares the smpte170m matrix where seg_02.mkv declares the bt709 matrix: the files of a directory must all declare the same matrix"},
		{primariesPath, plainPath, primaries, plain, "seg_05.mkv declares smpte170m primaries where seg_01.mkv declares no primaries: the files of a directory must all declare the same primaries"},
		{transferPath, plainPath, transfer, plain, "seg_06.mkv declares the smpte170m transfer where seg_01.mkv declares no transfer: the files of a directory must all declare the same transfer"},
	} {
		if err := sameDeclarations(t, tc.path, tc.firstPath, tc.video, tc.first); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
}

// TestConcatChromaLocation compares real files whose chroma is subsampled at several chroma
// locations, each declaring its own: a 4:2:0 file declaring another one than the first is refused,
// naming both files and both locations, in both orders, a file declaring none against one declaring
// left included ("not declared" is a value of its own), and the command run for real on such a
// directory refuses it before writing anything. The pictures of the 4:2:0 files at left, center and
// topleft differ, so each refusal is of a chroma placed elsewhere, not of a label. The comparison
// runs along the axes the pixel format subsamples alone: 4:2:2 left and topleft, and 4:4:0 left and
// center, are the same pictures and are accepted, the command run for real merging the 4:2:2 pair,
// where 4:2:2 left and center, and 4:4:0 left and topleft, differ and are refused. It sits after the
// transfer and before the frame rate. Files whose chroma is not subsampled are not compared: 4:4:4
// files labelled left and center are accepted, and so are RGB ones labelled left and center (by
// setparams after the conversion, a label both builds write: ffmpeg's master build of 2026-12 and
// 9.0.2). A location ffprobe names unspecified reads as none declared.
func TestConcatChromaLocation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	sitedAs := func(name, source, pixFmt, location string) (string, *ffmpeg.FFProbeBinaryStream) {
		path := testSegmentSited(t, ctx, dir, name, source, pixFmt, location)
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatalf("failed to probe %s: %s", name, err)
		}
		return path, stats.VideoTrack()
	}
	sited := func(name, source, location string) (string, *ffmpeg.FFProbeBinaryStream) {
		return sitedAs(name, source, "yuv420p", location)
	}
	leftPath, left := sited("seg_01.mkv", concatSource, "left")
	centerPath, center := sited("seg_02.mkv", concatSource, "center")
	topLeftPath, topLeft := sited("seg_03.mkv", concatSource, "topleft")
	nonePath, none := concatYUV420P(t, ctx, dir, "seg_04.mkv")
	transferPath, transfer := sited("seg_05.mkv", concatSource+",setparams=color_trc=smpte170m", "center")
	at25Path, at25 := sited("seg_06.mkv", concatSourceOf(64, 64, "25"), "center")
	labelled := func(name, pixFmt, location string) (string, *ffmpeg.FFProbeBinaryStream) {
		return concatFile(t, ctx, dir, name, "-vf", "format="+pixFmt+",setparams=chroma_location="+location, "-c:v", "ffv1")
	}
	fullLeftPath, fullLeft := labelled("seg_07.mkv", "yuv444p10le", "left")
	fullCenterPath, fullCenter := labelled("seg_08.mkv", "yuv444p10le", "center")
	rgbLeftPath, rgbLeft := labelled("seg_09.mkv", "gbrp10le", "left")
	rgbCenterPath, rgbCenter := labelled("seg_10.mkv", "gbrp10le", "center")
	left422Path, left422 := sitedAs("seg_11.mkv", concatSource, "yuv422p10le", "left")
	topLeft422Path, topLeft422 := sitedAs("seg_12.mkv", concatSource, "yuv422p10le", "topleft")
	center422Path, center422 := sitedAs("seg_13.mkv", concatSource, "yuv422p10le", "center")
	left440Path, left440 := sitedAs("seg_14.mkv", concatSource, "yuv440p", "left")
	center440Path, center440 := sitedAs("seg_15.mkv", concatSource, "yuv440p", "center")
	topLeft440Path, topLeft440 := sitedAs("seg_16.mkv", concatSource, "yuv440p", "topleft")
	samePictures(t, ctx, []string{leftPath}, []string{centerPath}, []string{topLeftPath})
	samePictures(t, ctx, []string{left422Path, topLeft422Path}, []string{center422Path})
	samePictures(t, ctx, []string{left440Path, center440Path}, []string{topLeft440Path})
	if declaredChromaLocation(none) != "" {
		t.Fatalf("seg_04.mkv declares the %q chroma location, want none", none.ChromaLocation)
	}
	if fullLeft.ChromaLocation != "left" || fullCenter.ChromaLocation != "center" {
		t.Fatalf("the 4:4:4 files declare the %q and %q chroma locations, want left and center", fullLeft.ChromaLocation, fullCenter.ChromaLocation)
	}
	type file struct {
		path  string
		video *ffmpeg.FFProbeBinaryStream
	}
	accepted := [][2]file{{{leftPath, left}, {leftPath, left}}, {{fullCenterPath, fullCenter}, {fullLeftPath, fullLeft}},
		{{fullLeftPath, fullLeft}, {fullCenterPath, fullCenter}},
		{{topLeft422Path, topLeft422}, {left422Path, left422}}, {{left422Path, left422}, {topLeft422Path, topLeft422}},
		{{center440Path, center440}, {left440Path, left440}}, {{left440Path, left440}, {center440Path, center440}}}
	if declaredChromaLocation(rgbLeft) != declaredChromaLocation(rgbCenter) {
		accepted = append(accepted, [2]file{{rgbCenterPath, rgbCenter}, {rgbLeftPath, rgbLeft}})
	} else {
		t.Logf("the RGB files declare the same chroma location to this ffmpeg (%q): their pair tells nothing", rgbLeft.ChromaLocation)
	}
	unspecified := *none
	unspecified.ChromaLocation = "unspecified"
	accepted = append(accepted, [2]file{{nonePath, &unspecified}, {nonePath, none}}, [2]file{{nonePath, none}, {nonePath, &unspecified}})
	for _, pair := range accepted {
		if err := sameDeclarations(t, pair[0].path, pair[1].path, pair[0].video, pair[1].video); err != nil {
			t.Errorf("%s against %s: %s", filepath.Base(pair[0].path), filepath.Base(pair[1].path), err)
		}
	}
	for _, tc := range []struct {
		path, firstPath string
		video, first    *ffmpeg.FFProbeBinaryStream
		refusal         string
	}{
		{centerPath, leftPath, center, left, "seg_02.mkv declares the center chroma location where seg_01.mkv declares the left chroma location: the files of a directory must all declare the same chroma location"},
		{leftPath, centerPath, left, center, "seg_01.mkv declares the left chroma location where seg_02.mkv declares the center chroma location: the files of a directory must all declare the same chroma location"},
		{topLeftPath, leftPath, topLeft, left, "seg_03.mkv declares the topleft chroma location where seg_01.mkv declares the left chroma location: the files of a directory must all declare the same chroma location"},
		{nonePath, leftPath, none, left, "seg_04.mkv declares no chroma location where seg_01.mkv declares the left chroma location: the files of a directory must all declare the same chroma location"},
		{leftPath, nonePath, left, none, "seg_01.mkv declares the left chroma location where seg_04.mkv declares no chroma location: the files of a directory must all declare the same chroma location"},
		{center422Path, left422Path, center422, left422, "seg_13.mkv declares the center chroma location where seg_11.mkv declares the left chroma location: the files of a directory must all declare the same chroma location"},
		{topLeft440Path, left440Path, topLeft440, left440, "seg_16.mkv declares the topleft chroma location where seg_14.mkv declares the left chroma location: the files of a directory must all declare the same chroma location"},
		// after the transfer, before the frame rate
		{transferPath, leftPath, transfer, left, "seg_05.mkv declares the smpte170m transfer where seg_01.mkv declares no transfer"},
		{at25Path, leftPath, at25, left, "seg_06.mkv declares the center chroma location where seg_01.mkv declares the left chroma location"},
	} {
		if err := sameDeclarations(t, tc.path, tc.firstPath, tc.video, tc.first); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
	concatRefused(t, concatDir(t, leftPath, centerPath, leftPath),
		"seg_02.mkv declares the center chroma location where seg_01.mkv declares the left chroma location: the files of a directory must all declare the same chroma location")
	if outputPath, log, err := concatRun(t, concatDir(t, left422Path, topLeft422Path)); err != nil {
		t.Errorf("4:2:2 files at left and topleft: %s\n%s", err, log)
	} else if _, statErr := os.Stat(outputPath); statErr != nil {
		t.Errorf("4:2:2 files at left and topleft: no output file: %s", statErr)
	}
}

// TestConcatFrameRate compares the frame rates of real files: a file at another rate than the first
// one is refused, naming both files and both rates, where two rates the same up to Matroska's
// rounding are accepted (core.SameFrameRate) and a rate that can not be read is refused. The
// comparison holds whether or not the original file is given: the command, run for real with an
// original file both files are at up to that rounding, still refuses two files that are not at each
// other's rate.
//
// It also checks the comparison against the original file itself, on real files at two rates that
// are one rate against the faster of the two and two rates against the slower: the original is the
// reference of that comparison, so a run is decided by the original's rate and not by the file's.
func TestConcatFrameRate(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	at24Path, at24 := concatYUV420P(t, ctx, dir, "seg_01.mkv")
	at25Path, at25 := concatFileOf(t, ctx, dir, "seg_02.mkv", concatSourceOf(64, 64, "25/1"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	// Matroska writes 60000/1001 as 19001/317, so the two declarations only differ in a container
	// that keeps the exact one, MP4 here, both counting their timestamps in one time base, which
	// the concat requires (see concatSameDeclarations, WHY THE TIME BASE IS COMPARED), and in
	// which both rates give whole frame durations: 1/1140060000, 60000 × 19001
	exactPath, exact := concatFileOf(t, ctx, dir, "seg_03.mp4", concatSourceOf(64, 64, "60000/1001"),
		"-pix_fmt", "yuv420p", "-c:v", "mpeg4", "-video_track_timescale", "1140060000")
	roundedPath, rounded := concatFileOf(t, ctx, dir, "seg_04.mp4", concatSourceOf(64, 64, "19001/317"),
		"-pix_fmt", "yuv420p", "-c:v", "mpeg4", "-video_track_timescale", "1140060000")
	if at24.RFrameRate != "24/1" || at25.RFrameRate != "25/1" || exact.RFrameRate != "60000/1001" || rounded.RFrameRate != "19001/317" {
		t.Fatalf("the files declare %q, %q, %q and %q, want 24/1, 25/1, 60000/1001 and 19001/317",
			at24.RFrameRate, at25.RFrameRate, exact.RFrameRate, rounded.RFrameRate)
	}
	if err := sameDeclarations(t, roundedPath, exactPath, rounded, exact); err != nil {
		t.Errorf("Matroska's approximation against the exact rate: %s", err)
	}
	refusal := "seg_02.mkv is at 25/1 fps where seg_01.mkv is at 24/1 fps: the files of a directory must all be at the same frame rate"
	if err := sameDeclarations(t, at25Path, at24Path, at25, at24); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
	// a rate that can not be read, which no file written here declares
	unreadable := &ffmpeg.FFProbeBinaryStream{CodecName: "ffv1", Width: 64, Height: 64, PixFmt: "yuv420p",
		ColorRange: "tv", RFrameRate: "0/0"}
	refusal = "can not compare the frame rate of b.mkv with a.mkv's"
	if err := sameDeclarations(t, "b.mkv", "a.mkv", unreadable, at24); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
	// The tolerance of core.SameFrameRate is relative to its second argument, so a pair whose
	// relative difference sits just above it is one rate measured against the larger value and two
	// rates measured against the smaller one: 24 fps against 24.00240012 fps, 1.00005e-4 apart.
	// The first file's rate is the reference, so such a file is accepted among files at the larger
	// rate and refused among files at the smaller one. No file written here declares such a rate.
	straddling := func(rate string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{CodecName: "ffv1", Width: 64, Height: 64, PixFmt: "yuv420p",
			ColorRange: "tv", RFrameRate: rate}
	}
	const (
		slower = "24/1"
		faster = "2400240012/100000000"
	)
	if err := sameDeclarations(t, "b.mkv", "a.mkv", straddling(slower), straddling(faster)); err != nil {
		t.Errorf("%s among files at %s: %s", slower, faster, err)
	}
	refusal = "b.mkv is at " + faster + " fps where a.mkv is at " + slower + " fps: the files of a directory must all be at the same frame rate"
	if err := sameDeclarations(t, "b.mkv", "a.mkv", straddling(faster), straddling(slower)); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
	// Two rates 8.3e-5 away from 24 fps, on either side: each is the original file's rate up to the
	// tolerance of core.SameFrameRate (1e-4, relative), while the two are 1.7e-4 apart. The check
	// against the original passes for both, and they are still refused against each other.
	original, _ := concatYUV420P(t, ctx, dir, "original.mkv")
	above, aboveVideo := concatFileOf(t, ctx, dir, "above.mkv", concatSourceOf(64, 64, "12001/500"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	below, belowVideo := concatFileOf(t, ctx, dir, "below.mkv", concatSourceOf(64, 64, "11999/500"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	if aboveVideo.RFrameRate != "12001/500" || belowVideo.RFrameRate != "11999/500" {
		t.Fatalf("the files declare %q and %q, want 12001/500 and 11999/500", aboveVideo.RFrameRate, belowVideo.RFrameRate)
	}
	concatRefused(t, concatDir(t, above, below),
		"seg_02.mkv is at 11999/500 fps where seg_01.mkv is at 12001/500 fps: the files of a directory must all be at the same frame rate",
		"--"+originalFileFlagName, original)
	// The comparison against the original file is made with the original's rate second, where
	// the tolerance of core.SameFrameRate sits: the original is what every file is compared
	// against. 19.999 fps and 20.001 fps are 0.002 fps apart, which is 1.00005e-4 of the slower
	// rate and 9.9995e-5 of the faster one, so they are two rates against the slower and one rate
	// against the faster. Files at the faster rate are therefore refused against an original at
	// the slower one, and files at the slower rate accepted against an original at the faster:
	// reading the tolerance off the file instead of the original reverses both runs.
	slowerOriginal, slowerVideo := concatFileOf(t, ctx, dir, "original19999.mkv", concatSourceOf(64, 64, "19999/1000"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	fasterPath, fasterVideo := concatFileOf(t, ctx, dir, "at20001.mkv", concatSourceOf(64, 64, "20001/1000"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	if slowerVideo.RFrameRate != "19999/1000" || fasterVideo.RFrameRate != "20001/1000" {
		t.Fatalf("the files declare %q and %q, want 19999/1000 and 20001/1000",
			slowerVideo.RFrameRate, fasterVideo.RFrameRate)
	}
	concatRefused(t, concatDir(t, fasterPath, fasterPath),
		"seg_01.mkv declares a frame rate of 20001/1000, not the original file's 19999/1000",
		"--"+originalFileFlagName, slowerOriginal)
	if _, log, runErr := concatRun(t, concatDir(t, slowerOriginal, slowerOriginal),
		"--"+originalFileFlagName, fasterPath); runErr != nil {
		t.Errorf("files at 19999/1000 fps with an original at 20001/1000 fps: %s\n%s", runErr, log)
	}
}

// TestConcatInterlaced runs concat for real on a directory holding an interlaced file: it is refused
// wherever it sits, in second position as in first, naming the file and its field order, and nothing
// is written.
func TestConcatInterlaced(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	progressive, progressiveVideo := concatYUV420P(t, ctx, dir, "progressive.mkv")
	interlaced, interlacedVideo := concatFile(t, ctx, dir, "interlaced.mkv", "-vf", "setparams=field_mode=tff",
		"-flags", "+ilme+ildct", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	if progressiveVideo.FieldOrder != "progressive" || interlacedVideo.FieldOrder != "tb" {
		t.Fatalf("the files declare the %q and %q field orders, want progressive and tb",
			progressiveVideo.FieldOrder, interlacedVideo.FieldOrder)
	}
	refusal := "interlaced content is not supported (field order: tb)"
	concatRefused(t, concatDir(t, progressive, interlaced, progressive), "seg_02.mkv: "+refusal)
	concatRefused(t, concatDir(t, interlaced, progressive, progressive), "seg_01.mkv: "+refusal)
}

// TestConcatRefusalOrder checks that one condition decides a refusal, the first that holds in the
// order of the chain: a file with no video stream before anything else, the frame rate against the
// original file before the comparisons with the first file, those in the order index of the video
// stream, codec, picture size, pixel format, crop, rotation, color range, matrix, primaries, transfer, chroma
// location, HDR metadata of PQ files, frame rate, time base, and the frame rate between the files
// before the scan type. The ends of the chain are checked by running the command, the comparisons
// between them on probe reports, each declaring another value than the first file from the step
// named on. The original file before the index of the video stream is checked on a file breaking
// both, which only a run reaches: the index is compared by concatSameDeclarations, called after
// that check.
//
// The last condition of the chain, a duration that can not be computed, is not reached here: it
// takes a frame rate core.FramesDuration can not read, which is this chain's own refusal for every
// file but the first one, and no file ffmpeg wrote for these tests declares such a rate.
func TestConcatRefusalOrder(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	plainPath, _ := concatYUV420P(t, ctx, dir, "plain.mkv")
	audio := testSegmentDeclaring(t, ctx, dir, "audio.mkv", "sine=frequency=440:duration=0.5", "-c:a", "flac")
	// another codec and another frame rate than the first file: the frame rate against the original
	// file is the refusal
	at25MPEG4Path, _ := concatFileOf(t, ctx, dir, "at25mpeg4.mkv", concatSourceOf(64, 64, "25/1"),
		"-pix_fmt", "yuv420p", "-c:v", "mpeg4")
	// another frame rate than the first file, and interlaced: the frame rate is the refusal
	interlacedAt25Path, _ := concatFileOf(t, ctx, dir, "interlacedat25.mkv", concatSourceOf(64, 64, "25/1"),
		"-vf", "setparams=field_mode=tff", "-flags", "+ilme+ildct", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	// a file with no video stream, with an original file the files do not agree with: the file
	// without a video stream is the refusal, and its rate is never read
	at25OriginalPath, _ := concatFileOf(t, ctx, dir, "original25.mkv", concatSourceOf(64, 64, "25/1"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	concatRefused(t, concatDir(t, audio, plainPath), "no video stream found in seg_01.mkv",
		"--"+originalFileFlagName, at25OriginalPath)
	// another frame rate than the original file, and its video at another index than the first
	// file's: the frame rate against the original file is the refusal, its index never compared
	audioFirstAt25Path, audioFirstAt25 := concatFileOf(t, ctx, dir, "audiofirstat25.mkv", concatSourceOf(64, 64, "25/1"),
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5",
		"-map", "1:a", "-map", "0:v", "-pix_fmt", "yuv420p", "-c:v", "ffv1", "-c:a", "flac")
	if audioFirstAt25.Index != 1 || audioFirstAt25.RFrameRate != "25/1" {
		t.Fatalf("the video of audiofirstat25.mkv sits at index %d and declares %q, want index 1 and 25/1",
			audioFirstAt25.Index, audioFirstAt25.RFrameRate)
	}
	concatRefused(t, concatDir(t, plainPath, at25MPEG4Path), "seg_02.mkv declares a frame rate of 25/1, not the original file's 24/1",
		"--"+originalFileFlagName, plainPath)
	concatRefused(t, concatDir(t, plainPath, audioFirstAt25Path), "seg_02.mkv declares a frame rate of 25/1, not the original file's 24/1",
		"--"+originalFileFlagName, plainPath)
	concatRefused(t, concatDir(t, plainPath, interlacedAt25Path),
		"seg_02.mkv is at 25/1 fps where seg_01.mkv is at 24/1 fps")
	// the comparisons with the first file, in their order
	first := &ffmpeg.FFProbeBinaryStream{CodecName: "ffv1", Width: 64, Height: 64, PixFmt: "yuv420p",
		ColorRange: "tv", RFrameRate: "24/1"}
	// a file declaring another value than the first from the step given on, so that every step
	// after the one expected holds as well
	breaking := func(step int) *ffmpeg.FFProbeBinaryStream {
		video := &ffmpeg.FFProbeBinaryStream{CodecName: "mpeg4", Width: 48, Height: 48, PixFmt: "yuv422p",
			ColorRange: "pc", ColorSpace: "bt709", ColorPrimaries: "smpte170m", ColorTransfer: "smpte170m",
			RFrameRate: "25/1", SideDataList: []ffmpeg.FFProbeBinaryDataType{
				{SideDataType: ffmpeg.SideDataDisplayMatrix, DisplayMatrix: ffmpeg.FFProbeDisplayMatrix{-1, 0, 0, 0, -1, 0, 0, 0, 1}},
				{SideDataType: ffmpeg.SideDataCropping, Cropping: ffmpeg.FFProbeCropping{Left: 2}}}}
		if step > 1 {
			video.CodecName = first.CodecName
		}
		if step > 2 {
			video.Width, video.Height = first.Width, first.Height
		}
		if step > 3 {
			video.PixFmt = first.PixFmt
		}
		if step > 4 {
			video.SideDataList = video.SideDataList[:1]
		}
		if step > 5 {
			video.SideDataList = nil
		}
		if step > 6 {
			video.ColorRange = first.ColorRange
		}
		if step > 7 {
			video.ColorSpace = first.ColorSpace
		}
		if step > 8 {
			video.ColorPrimaries = first.ColorPrimaries
		}
		if step > 9 {
			video.ColorTransfer = first.ColorTransfer
		}
		return video
	}
	// the index of the video stream comes before everything that stream declares: a file whose
	// video sits elsewhere and declares another codec, size, format, colors and rate than the
	// first file is refused on the index
	elsewhere := breaking(1)
	elsewhere.Index = first.Index + 1
	if err := sameDeclarations(t, "b.mkv", "a.mkv", elsewhere, first); err == nil ||
		!strings.Contains(err.Error(), "must all hold their video at the same index") {
		t.Errorf("want the index of the video stream refused first, got %v", err)
	}
	for step, refusal := range []string{
		"the same video codec", "the same picture size", "the same pixel format", "the same crop", "the same rotation", "the same color range",
		"the same matrix", "the same primaries", "the same transfer", "the same frame rate",
	} {
		err := sameDeclarations(t, "b.mkv", "a.mkv", breaking(step+1), first)
		if err == nil {
			t.Errorf("step %d: the file was expected to be refused", step+1)
			continue
		}
		if !strings.Contains(err.Error(), refusal) {
			t.Errorf("step %d: want %q, got %q", step+1, refusal, err)
		}
	}
}

// TestConcatCompletesAndKeepsItsReport runs concat for real on files that agree: the run completes,
// the output holds every frame of the files, on the frame grid, and carries no metadata tag of sptenc.
// It also checks the arguments the command refuses before it reads anything, and files declaring one
// rate in two roundings, 60000/1001 and Matroska's approximation of it, merged at the first in both
// orders.
func TestConcatCompletesAndKeepsItsReport(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	plain, _ := concatYUV420P(t, ctx, dir, "plain.mkv")
	outputPath, log, err := concatRun(t, concatDir(t, plain, plain, plain))
	if err != nil {
		t.Fatalf("three files that agree: %s\n%s", err, log)
	}
	pictures := frameSums(t, ctx, plain)
	concatOnTheGrid(t, ctx, outputPath, "24/1", slices.Concat(pictures, pictures, pictures))
	// the run was given --debug, so its temporary directory is kept with what it holds, the
	// concat list the merge was given: a directory something was written into is left as it is,
	// and the run says where it is
	if left := "Temporary directory left for inspection"; !strings.Contains(log, left) {
		t.Errorf("expected %q in:\n%s", left, log)
	}
	kept := 0
	work, readErr := os.ReadDir(filepath.Dir(outputPath))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range work {
		if !entry.IsDir() {
			continue
		}
		inside, insideErr := os.ReadDir(filepath.Join(filepath.Dir(outputPath), entry.Name()))
		if insideErr != nil {
			t.Fatal(insideErr)
		}
		kept += len(inside)
	}
	if kept == 0 {
		t.Error("expected the temporary directory of the run kept with the concat list in it")
	}
	tags, tagsErr := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-show_entries", "format_tags",
		"-of", "default=noprint_wrappers=1", outputPath).Output()
	if tagsErr != nil {
		t.Fatalf("failed to read the tags of the output: %s", tagsErr)
	}
	if strings.Contains(string(tags), "sptenc") {
		t.Errorf("the output carries tags of sptenc:\n%s", tags)
	}
	// the arguments: one argument alone, a file as the input directory, an output that is not a
	// Matroska file
	for _, tc := range []struct {
		args    []string
		refusal string
	}{
		{[]string{"concat", dir}, "exactly two arguments are required"},
		{[]string{"concat", plain, filepath.Join(t.TempDir(), "output.mkv")}, "input path must be a directory"},
		{[]string{"concat", dir, filepath.Join(t.TempDir(), "output.mp4")}, "output file must have a .mkv extension"},
	} {
		log, err := runSptenc(t, nil, tc.args...)
		if err == nil || !strings.Contains(log, tc.refusal) {
			t.Errorf("%v: want %q, got %v\n%s", tc.args, tc.refusal, err, log)
		}
	}
	// one time base for both, as the concat requires (see TestConcatFrameRate): at their default
	// ones, 1/60000 and 1/19001, the merge put 30 of its 60 packets on 0.484 s. FFV1, whose codec
	// headers hold no rate: the MPEG-4 Part 2 files of those rates hold other ones, and their merge
	// can lose frames (see TestConcatCodecHeaders)
	exact, _ := concatFileOf(t, ctx, dir, "exact.mp4", concatSourceOf(64, 64, "60000/1001"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1", "-video_track_timescale", "1140060000")
	rounded, _ := concatFileOf(t, ctx, dir, "rounded.mp4", concatSourceOf(64, 64, "19001/317"),
		"-pix_fmt", "yuv420p", "-c:v", "ffv1", "-video_track_timescale", "1140060000")
	for _, files := range [][]string{{exact, rounded}, {rounded, exact}} {
		merged, log, err := concatRun(t, concatDir(t, files...))
		if err != nil {
			t.Fatalf("the Matroska approximation and the exact rate: %s\n%s", err, log)
		}
		if want := "frames at 60000/1001 fps"; !strings.Contains(log, want) {
			t.Errorf("expected %q in:\n%s", want, log)
		}
		concatOnTheGrid(t, ctx, merged, "60000/1001", append(frameSums(t, ctx, files[0]), frameSums(t, ctx, files[1])...))
	}
}

// TestConcatWritesTheVideoAlone runs concat for real on fragments carrying audio, cut from one
// source by ffmpeg's segment muxer: the output holds exactly one stream, a video one, and its video
// timestamps are the source's, frame by frame, rounded to the output's time base where it is the
// coarser: the master build of ffmpeg of 2026-12 (N-130592) writes the source and the fragments,
// which hold audio, at 1/100000, and the output, video alone, at 1/1000; 9.0.2 writes all three at
// 1/1000, where the rounding leaves the source's timestamps as they are.
func TestConcatWritesTheVideoAlone(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// the segment muxer cuts a stream copy on its keyframes, one every 12 frames with ffmpeg's FFV1
	// encoder by default: no frame is lost
	source := testSegmentDeclaring(t, ctx, dir, "source.mkv", "testsrc2=size=64x64:rate=24000/1001",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "2", "-c:v", "ffv1", "-c:a", "flac")
	fragments := filepath.Join(dir, "fragments")
	if err := os.Mkdir(fragments, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", source, "-c", "copy", "-f", "segment", "-segment_time", "0.7", "-reset_timestamps", "1",
		filepath.Join(fragments, "seg_%03d.mkv")).CombinedOutput(); err != nil {
		t.Fatalf("failed to cut %s: %s\n%s", source, err, output)
	}
	paths, err := getSegmentsFromDir(fragments)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) < 2 {
		t.Fatalf("%d fragments, want at least 2", len(paths))
	}
	for _, path := range paths {
		stats, probeErr := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if probeErr != nil {
			t.Fatal(probeErr)
		}
		if stats.AudioTrack() == nil {
			t.Fatalf("%s was expected to carry audio", filepath.Base(path))
		}
	}
	outputPath, log, err := concatRun(t, fragments)
	if err != nil {
		t.Fatalf("fragments carrying audio: %s\n%s", err, log)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: outputPath})
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Streams) != 1 || stats.VideoTrack() == nil {
		kinds := make([]string, 0, len(stats.Streams))
		for _, stream := range stats.Streams {
			kinds = append(kinds, stream.CodecType)
		}
		t.Fatalf("the output holds %d streams (%s), want its video alone", len(stats.Streams), strings.Join(kinds, ", "))
	}
	got, outputTick := concatVideoTimestamps(t, ctx, outputPath)
	sourcePTS, sourceTick := concatVideoTimestamps(t, ctx, source)
	want := sourcePTS
	if outputTick.Cmp(sourceTick) > 0 {
		want = make([]*big.Rat, len(sourcePTS))
		for i, pts := range sourcePTS {
			want[i] = roundToTick(pts, outputTick)
		}
	}
	if !slices.EqualFunc(got, want, func(a, b *big.Rat) bool { return a.Cmp(b) == 0 }) {
		t.Errorf("the video timestamps of the output are not the source's: %d frames against %d", len(got), len(want))
		for i := range min(len(got), len(want)) {
			if got[i].Cmp(want[i]) != 0 {
				t.Errorf("frame %d at %s s in the output, at %s s in the source (time bases %s and %s)",
					i, got[i].FloatString(6), sourcePTS[i].FloatString(6), outputTick, sourceTick)
				break
			}
		}
	}
}

// TestConcatAACFragmentsOnTheSourceGrid runs concat for real, with --original-file, on fragments
// whose video is cut from a source and given an AAC audio of its own: the output's video frames,
// each from the first one, are the source's from its first one, rounded to the output's time base.
// AAC puts its first packet before the video (21.33 ms with ffmpeg's master build of 2026-12,
// N-130592, at 1/100000; 21 ms at 1/1000 with 9.0.2), and the concat demuxer starts the output
// there. Snapped in the fragments' 1/100000 and rounded after to the millisecond of the output,
// video alone, frame 2 came 84 ms after the first where the source has it 83 ms after (master
// build): the grid of the output started a third of a millisecond off its own first frame, which
// the remux, bringing the video to its own start, turns into frames up to 0.83 ms off the source.
func TestConcatAACFragmentsOnTheSourceGrid(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// FFV1 with every frame a keyframe (-g 1; its default puts one every 12 frames), so the segment
	// muxer cuts at the frames asked and no frame is lost
	source := testSegmentDeclaring(t, ctx, dir, "source.mkv", "testsrc2=size=64x64:rate=24000/1001",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "2", "-c:v", "ffv1", "-g", "1", "-c:a", "flac")
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	videos := filepath.Join(dir, "videos")
	fragments := filepath.Join(dir, "fragments")
	for _, path := range []string{videos, fragments} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run("-i", source, "-map", "0:v:0", "-c", "copy", "-f", "segment", "-segment_frames", "7,19,20,45", "-reset_timestamps", "1",
		filepath.Join(videos, "seg_%03d.mkv"))
	paths, err := getSegmentsFromDir(videos)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 5 {
		t.Fatalf("%d fragments, want 5", len(paths))
	}
	for _, path := range paths {
		run("-i", path, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-map", "0:v", "-map", "1:a",
			"-c:v", "copy", "-c:a", "aac", "-shortest", filepath.Join(fragments, filepath.Base(path)))
	}
	outputPath, log, err := concatRun(t, fragments, "--original-file", source)
	if err != nil {
		t.Fatalf("fragments carrying AAC audio: %s\n%s", err, log)
	}
	got, outputTick := concatVideoTimestamps(t, ctx, outputPath)
	sourcePTS, sourceTick := concatVideoTimestamps(t, ctx, source)
	if len(got) != len(sourcePTS) {
		t.Fatalf("%d frames in the output, %d in the source", len(got), len(sourcePTS))
	}
	for i := range got {
		fromFirst := new(big.Rat).Sub(got[i], got[0])
		want := roundToTick(new(big.Rat).Sub(sourcePTS[i], sourcePTS[0]), outputTick)
		if fromFirst.Cmp(want) != 0 {
			t.Errorf("frame %d at %s s after the first in the output, %s s in the source (time bases %s and %s)",
				i, fromFirst.FloatString(6), want.FloatString(6), outputTick, sourceTick)
			break
		}
	}
}

// TestConcatSaysItWritesTheVideoAlone runs concat for real on files carrying audio, on files
// holding a second video stream and on files holding their video alone: a stream that will not be
// copied, whatever its kind, has the run say once that the video alone is written and where the
// audio is to come from, and files holding their video alone have it say nothing of it.
func TestConcatSaysItWritesTheVideoAlone(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	videoOnly, _ := concatYUV420P(t, ctx, dir, "videoonly.mkv")
	withAudio := testSegmentDeclaring(t, ctx, dir, "withaudio.mkv", concatSource,
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-shortest",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1", "-c:a", "flac")
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: withAudio})
	if err != nil {
		t.Fatal(err)
	}
	if stats.AudioTrack() == nil {
		t.Fatalf("%s was expected to carry audio", withAudio)
	}
	// a second video stream is written no more than the audio is
	twoVideos := testSegmentDeclaring(t, ctx, dir, "twovideos.mkv", concatSource,
		"-f", "lavfi", "-i", concatSource, "-map", "0:v", "-map", "1:v",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	if stats, err = ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: twoVideos}); err != nil {
		t.Fatal(err)
	}
	videos := 0
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			videos++
		}
	}
	if videos != 2 || len(stats.Streams) != 2 {
		t.Fatalf("%s holds %d streams, %d of them video, want two video streams",
			twoVideos, len(stats.Streams), videos)
	}
	line := "The video of the files is written, nothing else"
	for _, tc := range []struct {
		what string
		file string
	}{
		{"files carrying audio", withAudio},
		{"files holding a second video stream", twoVideos},
	} {
		_, log, runErr := concatRun(t, concatDir(t, tc.file, tc.file))
		if runErr != nil {
			t.Fatalf("%s: %s\n%s", tc.what, runErr, log)
		}
		if times := strings.Count(log, line); times != 1 {
			t.Errorf("%s: %q printed %d times, want once:\n%s", tc.what, line, times, log)
		}
		if !strings.Contains(log, remuxCommand.Name+" command") {
			t.Errorf("%s: expected the line to name the %s command in:\n%s", tc.what, remuxCommand.Name, log)
		}
	}
	_, log, err := concatRun(t, concatDir(t, videoOnly, videoOnly))
	if err != nil {
		t.Fatalf("files holding their video alone: %s\n%s", err, log)
	}
	if strings.Contains(log, line) {
		t.Errorf("files holding their video alone: expected nothing said of the other streams in:\n%s", log)
	}
}

// TestConcatVideoStreamIndex runs concat for real on a directory holding a file whose video stream
// is not where the first file's is: it is refused, naming both files and both indexes, and nothing
// is written. A directory whose files all hold their audio first is not refused: their indexes line
// up, which is all this compares.
func TestConcatVideoStreamIndex(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// the audio comes from a second lavfi input, mapped before or after the video
	withAudio := func(name string, maps ...string) (string, *ffmpeg.FFProbeBinaryStream) {
		options := append([]string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5"}, maps...)
		return concatFile(t, ctx, dir, name, append(options, "-pix_fmt", "yuv420p", "-c:v", "ffv1", "-c:a", "flac")...)
	}
	videoFirst, videoFirstStream := withAudio("videofirst.mkv", "-map", "0:v", "-map", "1:a")
	audioFirst, audioFirstStream := withAudio("audiofirst.mkv", "-map", "1:a", "-map", "0:v")
	if videoFirstStream.Index != 0 || audioFirstStream.Index != 1 {
		t.Fatalf("the video streams of the files are at index %d and %d, want 0 and 1",
			videoFirstStream.Index, audioFirstStream.Index)
	}
	concatRefused(t, concatDir(t, videoFirst, audioFirst),
		"seg_02.mkv holds its video as stream 1 where seg_01.mkv holds its video as stream 0: the files of a directory must all hold their video at the same index")
	concatRefused(t, concatDir(t, audioFirst, videoFirst),
		"seg_02.mkv holds its video as stream 0 where seg_01.mkv holds its video as stream 1: the files of a directory must all hold their video at the same index")
	if _, log, err := concatRun(t, concatDir(t, audioFirst, audioFirst)); err != nil {
		t.Errorf("files all holding their audio first: %s\n%s", err, log)
	}
}
