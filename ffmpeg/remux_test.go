package ffmpeg

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The range declared for the output must be the new video's whenever it declares one, the
// original's being only a fallback (see RemuxColorRange).
func TestRemuxColorRange(t *testing.T) {
	stream := func(colorRange string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{CodecType: "video", ColorRange: colorRange}
	}
	tests := []struct {
		name          string
		originalVideo *FFProbeBinaryStream
		newVideo      *FFProbeBinaryStream
		want          string
	}{
		// the master converts full range sources to limited range
		{"full range original, limited range new video", stream("pc"), stream("tv"), "tv"},
		{"limited range original and new video", stream("tv"), stream("tv"), "tv"},
		// the remux command is given any new video
		{"limited range original, full range new video", stream("tv"), stream("pc"), "pc"},
		{"original declaring no range", stream(""), stream("tv"), "tv"},
		{"original not probed", nil, stream("tv"), "tv"},
		// fallbacks on the original's range
		{"new video declaring no range", stream("pc"), stream(""), "pc"},
		{"new video declaring an unknown range", stream("pc"), stream("unknown"), "pc"},
		{"new video not probed", stream("pc"), nil, "pc"},
		{"no range anywhere", stream(""), stream(""), ""},
		{"nothing probed", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RemuxColorRange(tt.originalVideo, tt.newVideo); got != tt.want {
				t.Errorf("RemuxColorRange() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The matrix declared for the output must be the new video's whenever it declares one, the
// original's being only a fallback for a new video holding the same kind of pictures (see
// RemuxColorSpace).
func TestRemuxColorSpace(t *testing.T) {
	stream := func(pixFmt, matrix string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{CodecType: "video", PixFmt: pixFmt, ColorSpace: matrix}
	}
	rgb, yuv := "gbrp16le", "yuv420p10le"
	tests := []struct {
		name          string
		originalVideo *FFProbeBinaryStream
		newVideo      *FFProbeBinaryStream
		want          string
	}{
		// the master of an RGB source is converted with a matrix it declares
		{"RGB original, YUV new video", stream(rgb, "gbr"), stream(yuv, "bt709"), "bt709"},
		{"RGB original, matrix forced", stream(rgb, "gbr"), stream(yuv, "bt2020nc"), "bt2020nc"},
		// a YUV source keeps its matrix down to the new video
		{"YUV original and new video", stream(yuv, "bt709"), stream(yuv, "bt709"), "bt709"},
		{"original declaring no matrix", stream(yuv, ""), stream(yuv, "bt709"), "bt709"},
		{"original not probed", nil, stream(yuv, "bt709"), "bt709"},
		// the remux command is given any new video
		{"RGB original and new video", stream(rgb, "gbr"), stream(rgb, "gbr"), "gbr"},
		{"YUV original, RGB new video", stream(yuv, "bt709"), stream(rgb, "gbr"), "gbr"},
		// fallbacks on the original's matrix, for the same kind of pictures only
		{"new video declaring no matrix", stream(yuv, "bt709"), stream(yuv, ""), "bt709"},
		{"new video declaring an unknown matrix", stream(yuv, "smpte170m"), stream(yuv, "unknown"), "smpte170m"},
		{"new video declaring a reserved matrix", stream(yuv, "bt709"), stream(yuv, "reserved"), "bt709"},
		{"new video not probed", stream(yuv, "bt709"), nil, "bt709"},
		{"RGB original, RGB new video declaring no matrix", stream(rgb, "gbr"), stream(rgb, ""), "gbr"},
		{"RGB original, YUV new video declaring no matrix", stream(rgb, "gbr"), stream(yuv, ""), ""},
		{"RGB original declaring a YUV matrix", stream(rgb, "bt709"), stream(yuv, ""), ""},
		{"RGB original, new video not probed", stream(rgb, "gbr"), nil, ""},
		{"YUV original, RGB new video declaring no matrix", stream(yuv, "bt709"), stream(rgb, ""), ""},
		{"original declaring a reserved matrix", stream(yuv, "reserved"), stream(yuv, ""), ""},
		{"no matrix anywhere", stream(yuv, ""), stream(yuv, ""), ""},
		{"nothing probed", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RemuxColorSpace(tt.originalVideo, tt.newVideo); got != tt.want {
				t.Errorf("RemuxColorSpace() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := colorSpaceOptionValue("gbr"); got != "rgb" {
		t.Errorf("the identity must be handed to ffmpeg as rgb, got %q", got)
	}
}

// The transfer declared for the output must be the new video's whenever it declares one, the
// original's being only a fallback, for RGB and YUV pictures alike (see RemuxColorTransfer).
func TestRemuxColorTransfer(t *testing.T) {
	stream := func(pixFmt, transfer string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{CodecType: "video", PixFmt: pixFmt, ColorTransfer: transfer}
	}
	rgb, yuv := "gbrp16le", "yuv420p10le"
	tests := []struct {
		name          string
		originalVideo *FFProbeBinaryStream
		newVideo      *FFProbeBinaryStream
		want          string
	}{
		// a new video made from the original declares the original's transfer
		{"same transfer", stream(yuv, "bt709"), stream(yuv, "bt709"), "bt709"},
		{"RGB original, its YUV master", stream(rgb, "bt709"), stream(yuv, "bt709"), "bt709"},
		// segments an upscaler converted, and the remux command given any new video
		{"PQ original, BT.709 new video", stream(yuv, "smpte2084"), stream(yuv, "bt709"), "bt709"},
		{"BT.709 original, PQ new video", stream(yuv, "bt709"), stream(yuv, "smpte2084"), "smpte2084"},
		{"original declaring no transfer", stream(yuv, ""), stream(yuv, "bt709"), "bt709"},
		{"original declaring an unknown transfer", stream(yuv, "unknown"), stream(yuv, "bt709"), "bt709"},
		{"original not probed", nil, stream(yuv, "bt709"), "bt709"},
		// fallbacks on the original's transfer, whatever the kind of pictures
		{"new video declaring no transfer", stream(yuv, "smpte170m"), stream(yuv, ""), "smpte170m"},
		{"new video declaring an unknown transfer", stream(yuv, "smpte170m"), stream(yuv, "unknown"), "smpte170m"},
		{"new video declaring a reserved transfer", stream(yuv, "smpte170m"), stream(yuv, "reserved"), "smpte170m"},
		{"new video not probed", stream(yuv, "smpte170m"), nil, "smpte170m"},
		{"RGB original, YUV new video declaring no transfer", stream(rgb, "bt709"), stream(yuv, ""), "bt709"},
		{"YUV original, RGB new video declaring no transfer", stream(yuv, "bt709"), stream(rgb, ""), "bt709"},
		// nothing declared: ffmpeg's option refuses "reserved"
		{"original declaring a reserved transfer", stream(yuv, "reserved"), stream(yuv, ""), ""},
		{"original declaring an unknown transfer, new video none", stream(yuv, "unknown"), stream(yuv, ""), ""},
		{"no transfer anywhere", stream(yuv, ""), stream(yuv, ""), ""},
		{"nothing probed", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RemuxColorTransfer(tt.originalVideo, tt.newVideo); got != tt.want {
				t.Errorf("RemuxColorTransfer() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The primaries declared for the output must be the new video's whenever it declares them, the
// original's being only a fallback, for RGB and YUV pictures alike (see RemuxColorPrimaries).
func TestRemuxColorPrimaries(t *testing.T) {
	stream := func(pixFmt, primaries string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{CodecType: "video", PixFmt: pixFmt, ColorPrimaries: primaries}
	}
	rgb, yuv := "gbrp16le", "yuv420p10le"
	tests := []struct {
		name          string
		originalVideo *FFProbeBinaryStream
		newVideo      *FFProbeBinaryStream
		want          string
	}{
		// a new video made from the original declares the original's primaries
		{"same primaries", stream(yuv, "bt709"), stream(yuv, "bt709"), "bt709"},
		{"RGB original, its YUV master", stream(rgb, "bt709"), stream(yuv, "bt709"), "bt709"},
		// segments an upscaler converted, and the remux command given any new video
		{"SD original, BT.709 new video", stream(yuv, "smpte170m"), stream(yuv, "bt709"), "bt709"},
		{"BT.709 original, BT.2020 new video", stream(yuv, "bt709"), stream(yuv, "bt2020"), "bt2020"},
		{"original declaring no primaries", stream(yuv, ""), stream(yuv, "bt709"), "bt709"},
		{"original declaring unknown primaries", stream(yuv, "unknown"), stream(yuv, "bt709"), "bt709"},
		{"original not probed", nil, stream(yuv, "bt709"), "bt709"},
		// fallbacks on the original's primaries, whatever the kind of pictures
		{"new video declaring no primaries", stream(yuv, "smpte170m"), stream(yuv, ""), "smpte170m"},
		{"new video declaring unknown primaries", stream(yuv, "smpte170m"), stream(yuv, "unknown"), "smpte170m"},
		{"new video declaring reserved primaries", stream(yuv, "smpte170m"), stream(yuv, "reserved"), "smpte170m"},
		{"new video not probed", stream(yuv, "smpte170m"), nil, "smpte170m"},
		{"RGB original, YUV new video declaring no primaries", stream(rgb, "bt709"), stream(yuv, ""), "bt709"},
		{"YUV original, RGB new video declaring no primaries", stream(yuv, "bt709"), stream(rgb, ""), "bt709"},
		// nothing declared: ffmpeg's option refuses "reserved"
		{"original declaring reserved primaries", stream(yuv, "reserved"), stream(yuv, ""), ""},
		{"original declaring unknown primaries, new video none", stream(yuv, "unknown"), stream(yuv, ""), ""},
		{"no primaries anywhere", stream(yuv, ""), stream(yuv, ""), ""},
		{"nothing probed", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RemuxColorPrimaries(tt.originalVideo, tt.newVideo); got != tt.want {
				t.Errorf("RemuxColorPrimaries() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRemuxSwapVideoTransferPrimaries remuxes for real onto an original declaring PQ's transfer and
// BT.2020's primaries a new video declaring BT.709's, as the BT.709 segments of an upscaler would
// with such an original: the output must declare the new video's, where it declared the
// original's. A new video declaring neither gets the original's. OriginalColor is told of each
// value taken from the original, the range and the matrix included, and of nothing else: not of
// what a new video declares itself, nor of the matrix of an RGB original, which a YUV new video
// does not take.
func TestRemuxSwapVideoTransferPrimaries(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, filters string, options ...string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		args := []string{"-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=0.25"}
		if filters != "" {
			args = append(args, "-vf", filters)
		}
		args = append(append(args, options...), path)
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", name, err, output)
		}
		return path
	}
	ffv1 := []string{"-pix_fmt", "yuv420p10le", "-c:v", "ffv1"}
	original := clip("original.mkv", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv", ffv1...)
	rgbOriginal := clip("rgb.mkv", "format=gbrp10le,setparams=range=pc:colorspace=gbr:color_primaries=bt709:color_trc=bt709", "-c:v", "ffv1")
	bt709 := clip("bt709.mkv", "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv", ffv1...)
	undeclared := clip("undeclared.mkv", "", ffv1...)                          // FFV1 declares its range, tv
	noRange := clip("norange.mp4", "", "-pix_fmt", "yuv420p", "-c:v", "mpeg4") // mpeg4 in MP4 declares nothing
	for path, want := range map[string][4]string{                              // range, matrix, primaries, transfer
		original:    {"tv", "bt2020nc", "bt2020", "smpte2084"},
		rgbOriginal: {"pc", "gbr", "bt709", "bt709"},
		bt709:       {"tv", "bt709", "bt709", "bt709"},
		undeclared:  {"tv", "", "", ""},
		noRange:     {"", "", "", ""},
	} {
		video := probeVideo(t, ctx, path)
		if got := [4]string{video.ColorRange, video.ColorSpace, video.ColorPrimaries, video.ColorTransfer}; got != want {
			t.Fatalf("%s: want range, matrix, primaries and transfer %v, got %v", filepath.Base(path), want, got)
		}
	}
	for _, tc := range []struct {
		name, original, newVideo string
		want                     [2]string // primaries, transfer
		fromOriginal             []string  // what OriginalColor is told, property=value
	}{
		{"a new video declaring its own", original, bt709, [2]string{"bt709", "bt709"}, nil},
		{"a new video declaring its range alone", original, undeclared, [2]string{"bt2020", "smpte2084"},
			[]string{"colorspace=bt2020nc", "color_trc=smpte2084", "color_primaries=bt2020"}},
		{"a new video declaring nothing", original, noRange, [2]string{"bt2020", "smpte2084"},
			[]string{"color_range=tv", "colorspace=bt2020nc", "color_trc=smpte2084", "color_primaries=bt2020"}},
		{"an RGB original, a YUV new video declaring its range alone", rgbOriginal, undeclared, [2]string{"bt709", "bt709"},
			[]string{"color_trc=bt709", "color_primaries=bt709"}},
	} {
		output := filepath.Join(dir, "output.mkv")
		var told []string
		if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: tc.original, NewVideoFile: tc.newVideo, OutputFilePath: output,
			OriginalColor: func(property, value string) { told = append(told, property+"="+value) }}); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		video := probeVideo(t, ctx, output)
		if got := [2]string{video.ColorPrimaries, video.ColorTransfer}; got != tc.want {
			t.Errorf("%s: want primaries and transfer %v, got %v", tc.name, tc.want, got)
		}
		if !slices.Equal(told, tc.fromOriginal) {
			t.Errorf("%s: want OriginalColor told %q, got %q", tc.name, tc.fromOriginal, told)
		}
	}
}

// TestRemuxSwapVideoRGBOriginal remuxes for real onto an RGB original, which declares the identity
// matrix: its master converted to YUV comes out with the matrix it declares, an RGB video with the
// identity. Both failed before, ffmpeg refusing the identity under the name ffprobe gives it.
func TestRemuxSwapVideoRGBOriginal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	original := rgbSource(t, ctx, dir)
	master := filepath.Join(dir, "master.mkv")
	if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: original, RGBToYUV: YUVMatrixBT709, OutputFilePath: master}); err != nil {
		t.Fatalf("master: %s", err)
	}
	for _, tc := range []struct {
		name, newVideo string
		want           [4]string // matrix, range, primaries, transfer
	}{
		{"its master", master, [4]string{"bt709", "tv", "bt709", "bt709"}},
		{"an RGB video", original, [4]string{"gbr", "pc", "bt709", "bt709"}},
	} {
		output := filepath.Join(dir, "output.mkv")
		if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: tc.newVideo, OutputFilePath: output}); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		video := probeVideo(t, ctx, output)
		if got := [4]string{video.ColorSpace, video.ColorRange, video.ColorPrimaries, video.ColorTransfer}; got != tc.want {
			t.Errorf("%s: want matrix, range, primaries and transfer %v, got %v", tc.name, tc.want, got)
		}
	}
}

// The delay given to the new video file must be the gap between the start of the original's video
// and the start of its file, less the same gap in the new video file (see RemuxVideoOffset).
func TestRemuxVideoOffset(t *testing.T) {
	// a probed file: where it starts, where its video does, then its other streams
	file := func(fileStart, videoStart string, others ...string) FFProbeStats {
		stats := FFProbeStats{
			Format:  &FFProbeFormat{StartTime: fileStart},
			Streams: []*FFProbeBinaryStream{{CodecType: "video", StartTime: videoStart}},
		}
		for _, start := range others {
			stats.Streams = append(stats.Streams, &FFProbeBinaryStream{CodecType: "audio", StartTime: start})
		}
		return stats
	}
	merged := file("0.000000", "0.000000") // the merged encodes: video only, from 0
	tests := []struct {
		name     string
		original FFProbeStats
		newVideo FFProbeStats
		want     time.Duration
	}{
		{"video starting with its file", file("0.000000", "0.000000", "0.000000"), merged, 0},
		{"video starting after its audio", file("0.000000", "0.123000", "0.000000"), merged, 123 * time.Millisecond},
		{"the same file moved whole", file("0.500000", "0.623000", "0.500000"), merged, 123 * time.Millisecond},
		{"audio starting after its video", file("0.000000", "0.000000", "0.123000"), merged, 0},
		{"file starting before 0", file("-0.021000", "0.000000", "-0.021000"), merged, 21 * time.Millisecond},
		{"start on a fraction of a millisecond", file("0.000000", "0.125125", "0.000000"), merged, 125125 * time.Microsecond},
		{"video only original", file("0.123000", "0.123000"), merged, 0},
		// the remux command is given any new video
		{"new video starting with its file, not at 0", file("0.000000", "0.123000", "0.000000"), file("0.125000", "0.125000"), 123 * time.Millisecond},
		{"new video holding the gap already", file("0.000000", "0.123000", "0.000000"), file("0.000000", "0.123000", "0.000000"), 0},
		{"new video holding a larger gap", file("0.000000", "0.000000", "0.000000"), file("0.000000", "0.500000", "0.000000"), -500 * time.Millisecond},
		// nothing to compare: no delay
		{"original video without a start", file("0.000000", "N/A", "0.000000"), merged, 0},
		{"original file without a start", file("N/A", "0.123000"), merged, 0},
		{"original without a video stream", FFProbeStats{Format: &FFProbeFormat{StartTime: "0.000000"}}, merged, 0},
		{"original without a format", FFProbeStats{Streams: file("", "0.123000").Streams}, merged, 0},
		{"new video without a start", file("0.000000", "0.123000", "0.000000"), file("N/A", "N/A"), 0},
		{"nothing probed", FFProbeStats{}, FFProbeStats{}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RemuxVideoOffset(tt.original, tt.newVideo); got != tt.want {
				t.Errorf("RemuxVideoOffset() = %s, want %s", got, tt.want)
			}
		})
	}
}

// TestRemuxSwapVideoOffset remuxes for real onto originals whose video and audio do not start
// together: every stream of the output must have the timestamps it has in the original, once the
// original is brought to 0 as ffmpeg brings any input file, the video included. It came out at 0
// whatever the original before, 123 ms early against the audio in the first two cases.
func TestRemuxSwapVideoOffset(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	// the timestamps of the packets of a stream, in Matroska's milliseconds, sorted
	timestamps := func(path, stream string) (pts []int64) {
		t.Helper()
		output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", stream,
			"-show_entries", "packet=pts", "-of", "csv=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		for _, line := range strings.Fields(string(output)) {
			value, err := strconv.ParseInt(strings.TrimRight(line, ","), 10, 64)
			if err != nil {
				t.Fatalf("timestamp %q of %s: %s", line, path, err)
			}
			pts = append(pts, value)
		}
		slices.Sort(pts)
		return
	}
	moved := func(pts []int64, by int64) []int64 {
		out := make([]int64, len(pts))
		for i := range pts {
			out[i] = pts[i] + by
		}
		return out
	}
	// 60 frames at 23.976 fps with B-frames, and AC-3 audio
	base := filepath.Join(dir, "base.mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "2.5", "-c:v", "mpeg4", "-bf", "2", "-q:v", "5", "-c:a", "ac3", base)
	// the new video: the same frames, video only, from 0, as the merged encodes are
	newVideo := filepath.Join(dir, "newvideo.mkv")
	run("-i", base, "-map", "0:v:0", "-c", "copy", newVideo)
	videoLate := filepath.Join(dir, "videolate.mkv")
	run("-itsoffset", "0.123", "-i", base, "-i", base, "-map", "0:v:0", "-map", "1:a:0", "-c", "copy", videoLate)
	movedWhole := filepath.Join(dir, "movedwhole.mkv")
	run("-itsoffset", "0.5", "-i", videoLate, "-map", "0", "-c", "copy", movedWhole)
	audioLate := filepath.Join(dir, "audiolate.mkv")
	run("-i", base, "-itsoffset", "0.123", "-i", base, "-map", "0:v:0", "-map", "1:a:0", "-c", "copy", audioLate)
	// a master starts with its file, not at 0: it holds the gap rounded to a frame
	master := filepath.Join(dir, "master.mkv")
	if err := FFV1VideoMaster(ctx, FFV1VideoMasterConfig{InputFilePath: videoLate, OutputFilePath: master}); err != nil {
		t.Fatalf("master: %s", err)
	}
	if video := probeVideo(t, ctx, master); video.StartTime != "0.125000" {
		t.Fatalf("the master of a video starting at 0.123 s is expected to start at 0.125 s, got %s", video.StartTime)
	}
	// an output of the remux, given back as the new video: it holds the gap already
	previous := filepath.Join(dir, "previous.mkv")
	if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: videoLate, NewVideoFile: newVideo, OutputFilePath: previous}); err != nil {
		t.Fatalf("previous output: %s", err)
	}
	for _, tc := range []struct {
		name, original, newVideo string
		videoStart, fileStart    string // of the original
		fileStartMS              int64
	}{
		{"video with its audio", base, newVideo, "0.000000", "0.000000", 0},
		{"video after its audio", videoLate, newVideo, "0.123000", "0.000000", 0},
		{"video after its audio, file moved whole", movedWhole, newVideo, "0.623000", "0.500000", 500},
		{"audio after its video", audioLate, newVideo, "0.000000", "0.000000", 0},
		{"video after its audio, the master as new video", videoLate, master, "0.123000", "0.000000", 0},
		{"video after its audio, a previous output as new video", videoLate, previous, "0.123000", "0.000000", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.original})
			if err != nil {
				t.Fatalf("probe: %s", err)
			}
			if got := [2]string{stats.VideoTrack().StartTime, stats.Format.StartTime}; got != [2]string{tc.videoStart, tc.fileStart} {
				t.Fatalf("the original was expected with its video at %s s and its file at %s s, got %v", tc.videoStart, tc.fileStart, got)
			}
			output := filepath.Join(t.TempDir(), "output.mkv")
			if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: tc.original, NewVideoFile: tc.newVideo, OutputFilePath: output}); err != nil {
				t.Fatalf("remux: %s", err)
			}
			wantAudio := moved(timestamps(tc.original, "a:0"), -tc.fileStartMS)
			if got := timestamps(output, "a:0"); !slices.Equal(got, wantAudio) {
				t.Errorf("audio: %d packets from %d ms, want %d from %d ms", len(got), got[0], len(wantAudio), wantAudio[0])
			}
			wantVideo := moved(timestamps(tc.original, "v:0"), -tc.fileStartMS)
			got := timestamps(output, "v:0")
			if tc.newVideo == master {
				// the frames of the master are numbered from its own start: 1 ms after the original's
				// on some of them (see RemuxVideoOffset), each lasting what it does in the master
				masterPTS := timestamps(master, "v:0")
				wantVideo = moved(masterPTS, wantVideo[0]-masterPTS[0])
			}
			if !slices.Equal(got, wantVideo) {
				differing := 0
				for i := range min(len(got), len(wantVideo)) {
					if got[i] != wantVideo[i] {
						differing++
					}
				}
				t.Errorf("video: %d packets from %d ms, want %d from %d ms, %d timestamps differ",
					len(got), got[0], len(wantVideo), wantVideo[0], differing)
			}
		})
	}
}

// TestRemuxSwapVideoLeavesOutDataStreams remuxes for real onto originals holding a data stream,
// which ffmpeg's Matroska muxer refuses: the timecode track (tmcd) ffmpeg writes into a MOV and an
// MP4 file given a timecode, and a data stream of raw bytes in an MPEG-TS file. Each remux
// completes, its output holding the new video and the original's audio and nothing else,
// DataStreamsLeftOut told the original's data stream and nothing more; an original holding none
// does not call it. With the data streams copied, the three failed ("Only audio, video, and
// subtitles are supported for Matroska.", and for the MPEG-TS file a tag incompatible with the
// output codec), each leaving an output ffprobe can not read.
func TestRemuxSwapVideoLeavesOutDataStreams(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name string, args ...string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		args = append(append([]string{"-loglevel", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=0.5",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5"}, args...), path)
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", name, err, output)
		}
		return path
	}
	newVideo := clip("new.mkv", "-map", "0:v", "-c:v", "ffv1")
	bytesFile := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(bytesFile, []byte(strings.Repeat("sptenc data stream ", 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		original string
		leftOut  []string // index:codec tag of each stream DataStreamsLeftOut is told
	}{
		{"MOV with a timecode track",
			clip("tc.mov", "-c:v", "mpeg4", "-c:a", "pcm_s16le", "-timecode", "01:00:00:00"), []string{"2:tmcd"}},
		{"MP4 with a timecode track",
			clip("tc.mp4", "-c:v", "mpeg4", "-c:a", "aac", "-timecode", "01:00:00:00"), []string{"2:tmcd"}},
		// the tag of a stream of an MPEG-TS file is its stream type, 6 for private data
		{"MPEG-TS with a data stream",
			clip("data.ts", "-f", "data", "-i", bytesFile, "-map", "0:v", "-map", "1:a", "-map", "2:d",
				"-c:v", "mpeg2video", "-c:a", "mp2", "-c:d", "copy"), []string{"2:[6][0][0][0]"}},
		{"MP4 without a data stream", clip("plain.mp4", "-c:v", "mpeg4", "-c:a", "aac"), nil},
	} {
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.original})
		if err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		var data []string
		for _, stream := range stats.Streams {
			if stream.CodecType == "data" {
				data = append(data, strconv.Itoa(stream.Index)+":"+stream.CodecTagString)
			}
		}
		if !slices.Equal(data, tc.leftOut) {
			t.Fatalf("%s: expected the data streams %v in the original, got %v", tc.name, tc.leftOut, data)
		}
		output := filepath.Join(t.TempDir(), "output.mkv")
		var told []string
		if err = RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: tc.original, NewVideoFile: newVideo, OutputFilePath: output,
			DataStreamsLeftOut: func(streams []*FFProbeBinaryStream) {
				for _, stream := range streams {
					told = append(told, strconv.Itoa(stream.Index)+":"+stream.CodecTagString)
				}
			}}); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		if !slices.Equal(told, tc.leftOut) {
			t.Errorf("%s: want DataStreamsLeftOut told %v, got %v", tc.name, tc.leftOut, told)
		}
		outputStats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatalf("%s: the output can not be read: %s", tc.name, err)
		}
		var kinds []string
		for _, stream := range outputStats.Streams {
			kinds = append(kinds, stream.CodecType+":"+string(stream.CodecName))
		}
		if want := []string{"video:ffv1", "audio:" + string(stats.Streams[1].CodecName)}; !slices.Equal(kinds, want) {
			t.Errorf("%s: want the output's streams %v, got %v", tc.name, want, kinds)
		}
	}
}

// TestRemuxSwapVideoRemovesWhatItLeft: a remux whose ffmpeg fails removes the output it left, which
// is no output (the remux refused by the Matroska muxer for a timecode track left a header of 291
// or 292 bytes, which ffprobe reads as "End of file"), and returns ffmpeg's failure. The stand-in
// ffmpeg writes such a file and exits with that status; the probes of files that do not exist fail
// first, which the remux goes on from.
func TestRemuxSwapVideoRemovesWhatItLeft(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "output.mkv")
	useFakeFFmpeg(t, fakeFFmpegPartial, "")
	err := RemuxSwapVideo(context.Background(), RemuxSwapVideoConfig{OriginalFile: filepath.Join(dir, "original.mov"),
		NewVideoFile: filepath.Join(dir, "new.mkv"), OutputFilePath: output})
	if err == nil || !strings.Contains(err.Error(), "exit status 234") {
		t.Errorf("want the failure of ffmpeg, exit status 234, got %v", err)
	}
	if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("want the output ffmpeg left removed, got %v", statErr)
	}
}

// TestRemuxSubtitleArgs holds the subtitle options of the remux on literal probes: a copied stream
// keeps -c:s copy, a converted one gets -c:s:<n> srt after it, <n> counting the subtitle streams of
// the output, which are the original's in their order without those left out, and a stream left out
// gets -map -0:<index>, whatever sits between them (audio, data). An original that could not be
// probed copies every subtitle, as before.
func TestRemuxSubtitleArgs(t *testing.T) {
	subtitle := func(index int, codec CodecName) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{Index: index, CodecName: codec, CodecType: "subtitle"}
	}
	indexes := func(streams []*FFProbeBinaryStream) (got []int) {
		for _, stream := range streams {
			got = append(got, stream.Index)
		}
		return
	}
	for _, tc := range []struct {
		name              string
		streams           []*FFProbeBinaryStream
		maps, codecs      []string
		toSubRip, leftOut []int
	}{
		{"not probed", nil, nil, []string{"-c:s", "copy"}, nil, nil},
		{"copied alone", []*FFProbeBinaryStream{
			{Index: 0, CodecName: "h264", CodecType: "video"}, {Index: 1, CodecName: "aac", CodecType: "audio"},
			subtitle(2, "subrip"), subtitle(3, "ass"), subtitle(4, "hdmv_pgs_subtitle"), subtitle(5, "webvtt"),
		}, nil, []string{"-c:s", "copy"}, nil, nil},
		{"copied and converted", []*FFProbeBinaryStream{
			{Index: 0, CodecName: "h264", CodecType: "video"}, subtitle(1, "subrip"), {Index: 2, CodecName: "aac", CodecType: "audio"},
			subtitle(3, "mov_text"), subtitle(4, "dvd_subtitle"), subtitle(5, "eia_608"),
		}, nil, []string{"-c:s", "copy", "-c:s:1", "srt", "-c:s:3", "srt"}, []int{3, 5}, nil},
		{"copied, converted and left out", []*FFProbeBinaryStream{
			{Index: 0, CodecName: "mpeg2video", CodecType: "video"}, subtitle(1, "dvb_teletext"), subtitle(2, "dvb_subtitle"),
			{Index: 3, CodecType: "data", CodecTagString: "tmcd"}, subtitle(4, "ttml"), subtitle(5, "mov_text"),
			{Index: 6, CodecType: "subtitle"}, subtitle(7, "ass"), subtitle(8, "mov_text"),
		}, []string{"-map", "-0:1", "-map", "-0:4", "-map", "-0:6"}, []string{"-c:s", "copy", "-c:s:1", "srt", "-c:s:3", "srt"},
			[]int{5, 8}, []int{1, 4, 6}},
	} {
		maps, codecs, toSubRip, leftOut := remuxSubtitleArgs(tc.streams)
		if !slices.Equal(maps, tc.maps) || !slices.Equal(codecs, tc.codecs) {
			t.Errorf("%s: want the maps %q and the codecs %q, got %q and %q", tc.name, tc.maps, tc.codecs, maps, codecs)
		}
		if got := indexes(toSubRip); !slices.Equal(got, tc.toSubRip) {
			t.Errorf("%s: want the streams %v converted, got %v", tc.name, tc.toSubRip, got)
		}
		if got := indexes(leftOut); !slices.Equal(got, tc.leftOut) {
			t.Errorf("%s: want the streams %v left out, got %v", tc.name, tc.leftOut, got)
		}
	}
}

// TestRemuxSwapVideoSubtitles remuxes for real onto originals holding subtitles ffmpeg's Matroska
// muxer refuses: an MP4 file holding two mov_text streams around a TTML one (stpp), and a MOV file
// holding closed captions (c608, eia_608, read from an SCC file). Each remux completes, the mov_text
// streams and the closed captions converted to SubRip with the cues of the original, their
// language and title kept (the original's: "eng" on the first mov_text stream, "Second" as the title
// of the second one, which the MP4 muxer of ffmpeg 9.0.2 does not write), the TTML stream, which ffmpeg can not decode, left out, and the
// callbacks told those streams and no others. With the subtitles copied, both failed ("Subtitle
// codec mov_text (94213) is not supported.", exit status 218).
func TestRemuxSwapVideoSubtitles(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	const cues = "1\n00:00:00,250 --> 00:00:00,875\nFirst cue\n\n" +
		"2\n00:00:01,125 --> 00:00:01,750\nSecond cue\non two lines, accentuée\n\n"
	srt := filepath.Join(dir, "cues.srt")
	scc := filepath.Join(dir, "captions.scc")
	// a pop-on caption, HELLO, displayed at 1 s and erased at 1.495 s (SCC timecodes at 29.97 fps),
	// then a command erasing nothing: the MOV muxer drops the last packet of the track, which has no
	// duration, and the caption would have no end in the file
	if err := os.WriteFile(srt, []byte(cues), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scc, []byte("Scenarist_SCC V1.0\n\n00:00:01:00\t94ae 94ae 9420 9420 9470 9470 c845 4c4c 4f80 942f 942f\n\n"+
		"00:00:01:15\t942c 942c\n\n00:00:01:20\t942c 942c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	av := []string{"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=2"}
	newVideo := filepath.Join(dir, "new.mkv")
	run(append(av[:4:4], "-c:v", "ffv1", newVideo)...)
	movText := filepath.Join(dir, "subtitles.mp4")
	run(append(append([]string{}, av...), "-i", srt, "-i", srt, "-i", srt, "-map", "0", "-map", "1", "-map", "2", "-map", "3", "-map", "4",
		"-c:v", "mpeg4", "-c:a", "aac", "-c:s:0", "mov_text", "-c:s:1", "ttml", "-c:s:2", "mov_text",
		"-metadata:s:s:0", "language=eng", "-metadata:s:s:2", "title=Second", movText)...)
	captions := filepath.Join(dir, "captions.mov")
	run(append(append([]string{}, av...), "-i", scc, "-map", "0", "-map", "1", "-map", "2",
		"-c:v", "mpeg4", "-c:a", "pcm_s16le", "-c:s", "copy", captions)...)
	for _, tc := range []struct {
		name              string
		original          string
		toSubRip, leftOut []string // index:codec of the streams each callback is told
		want              []string // the cues of each subtitle stream of the output, as SubRip
	}{
		{"MP4 holding mov_text and TTML", movText, []string{"2:mov_text", "4:mov_text"}, []string{"3:ttml"},
			[]string{cues, cues}},
		{"MOV holding closed captions", captions, []string{"2:eia_608"}, nil,
			[]string{"1\n00:00:01,000 --> 00:00:01,495\n<font face=\"Monospace\">{\\an7}HELLO</font>\n\n"}},
	} {
		// the language and title of each subtitle stream converted, as the original holds them (the
		// MP4 muxer of ffmpeg 9.0.2 writes no title), an undetermined language (und, which MP4
		// declares for a stream given none) as none, which is what Matroska declares then
		languageTitle := func(stream *FFProbeBinaryStream) string {
			language := stream.Tags["language"]
			if language == "und" {
				language = ""
			}
			return language + "," + stream.Tags["title"]
		}
		originalStats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.original})
		if err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		var wantTags []string
		for _, stream := range originalStats.Streams {
			if slices.Contains(tc.toSubRip, strconv.Itoa(stream.Index)+":"+string(stream.CodecName)) {
				wantTags = append(wantTags, languageTitle(stream))
			}
		}
		if tc.original == movText && (len(wantTags) != 2 || wantTags[0] != "eng,") {
			t.Fatalf("%s: expected the language eng on the first mov_text stream of the original, got %q", tc.name, wantTags)
		}
		output := filepath.Join(t.TempDir(), "output.mkv")
		var toSubRip, leftOut []string
		told := func(into *[]string) func([]*FFProbeBinaryStream) {
			return func(streams []*FFProbeBinaryStream) {
				for _, stream := range streams {
					*into = append(*into, strconv.Itoa(stream.Index)+":"+string(stream.CodecName))
				}
			}
		}
		if err = RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: tc.original, NewVideoFile: newVideo, OutputFilePath: output,
			SubtitlesToSubRip: told(&toSubRip), SubtitlesLeftOut: told(&leftOut)}); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		if !slices.Equal(toSubRip, tc.toSubRip) || !slices.Equal(leftOut, tc.leftOut) {
			t.Errorf("%s: want SubtitlesToSubRip told %v and SubtitlesLeftOut %v, got %v and %v", tc.name, tc.toSubRip, tc.leftOut, toSubRip, leftOut)
		}
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatalf("%s: the output can not be read: %s", tc.name, err)
		}
		var kinds, tags []string
		for _, stream := range stats.Streams {
			kinds = append(kinds, stream.CodecType+":"+string(stream.CodecName))
			if stream.CodecType == "subtitle" {
				tags = append(tags, languageTitle(stream))
			}
		}
		want := []string{"video:ffv1", "audio:" + map[string]string{movText: "aac", captions: "pcm_s16le"}[tc.original]}
		for range tc.want {
			want = append(want, "subtitle:subrip")
		}
		if !slices.Equal(kinds, want) {
			t.Errorf("%s: want the output's streams %v, got %v", tc.name, want, kinds)
		}
		if !slices.Equal(tags, wantTags) {
			t.Errorf("%s: want the language and title of the subtitles %q, got %q", tc.name, wantTags, tags)
		}
		for i, wantCues := range tc.want {
			got, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", output,
				"-map", "0:s:"+strconv.Itoa(i), "-c", "copy", "-f", "srt", "-").Output()
			if err != nil {
				t.Fatalf("%s: failed to read the subtitle stream %d of the output: %s", tc.name, i, err)
			}
			if string(got) != wantCues {
				t.Errorf("%s: the subtitle stream %d of the output holds\n%q\nwant\n%q", tc.name, i, got, wantCues)
			}
		}
	}
}
