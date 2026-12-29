package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestAlphaPixelFormats holds the formats said to have an alpha channel against those ffmpeg gives the
// flag to, pal8 alone being left out: a format a newer ffmpeg adds fails it.
func TestAlphaPixelFormats(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFProbeBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFProbeBinary, err)
	}
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFProbeBinary, "-v", "error", "-show_pixel_formats", "-of", "json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var formats struct {
		PixelFormats []struct {
			Name  string `json:"name"`
			Flags struct {
				Alpha int `json:"alpha"`
			} `json:"flags"`
		} `json:"pixel_formats"`
	}
	if err = json.Unmarshal(output, &formats); err != nil {
		t.Fatal(err)
	}
	var withAlpha int
	for _, format := range formats.PixelFormats {
		want := format.Flags.Alpha == 1 && format.Name != "pal8"
		if want {
			withAlpha++
		}
		if got := hasAlpha(&ffmpeg.FFProbeBinaryStream{PixFmt: format.Name}); got != want {
			t.Errorf("%s: want an alpha channel: %t, got %t", format.Name, want, got)
		}
	}
	if withAlpha == 0 {
		t.Errorf("no format with an alpha channel among the %d of ffprobe", len(formats.PixelFormats))
	}
}

// TestHasAlphaTag: the alpha of a VP8 or VP9 stream is told by its tag, whose case is the container's,
// and only when it is 1.
func TestHasAlphaTag(t *testing.T) {
	for _, tc := range []struct {
		tags map[string]string
		want bool
	}{
		{nil, false},
		{map[string]string{"alpha_mode": "1"}, true},
		{map[string]string{"ALPHA_MODE": "1"}, true},
		{map[string]string{"alpha_mode": "0"}, false},
		{map[string]string{"title": "1"}, false},
	} {
		if got := hasAlpha(&ffmpeg.FFProbeBinaryStream{PixFmt: "yuv420p", Tags: tc.tags}); got != tc.want {
			t.Errorf("%v: want an alpha channel: %t, got %t", tc.tags, tc.want, got)
		}
	}
}

// TestAlphaWarning runs encode, master and split for real on sources with an alpha channel and without:
// each says once that the transparency is not kept, before its first long step, for a file, for the first
// segment of a directory and for a VP9 file, whose pixel format does not tell its alpha. Nothing is said
// of a source without alpha, nor of its cover when that one has some, nor by split where it writes no
// master: a list of the scenes, and a master given, which is cut as it is.
func TestAlphaWarning(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	const clip = "testsrc2=size=320x192:rate=25:duration=0.4"
	alpha := testSegmentDeclaring(t, ctx, dir, "alpha.mkv", clip, "-pix_fmt", "yuva420p", "-c:v", "ffv1")
	opaque := testSegmentDeclaring(t, ctx, dir, "opaque.mkv", clip, "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	segments := filepath.Join(dir, "alpha segments")
	if err := os.Mkdir(segments, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seg_01.mkv", "seg_02.mkv"} {
		testSegmentDeclaring(t, ctx, segments, name, clip, "-pix_fmt", "yuva420p", "-c:v", "ffv1")
	}
	// a cover with an alpha channel, listed before a video without
	cover := testSegmentDeclaring(t, ctx, dir, "cover.png", "color=c=red@0.5:size=16x16,format=rgba", "-frames:v", "1")
	coverLast, covered := filepath.Join(dir, "coverlast.mp4"), filepath.Join(dir, "covered.mp4")
	video := testSegmentDeclaring(t, ctx, dir, "video.mp4", clip, "-pix_fmt", "yuv420p", "-c:v", "libx265", "-x265-params", "log-level=error")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", video, "-i", cover,
		"-map", "0", "-map", "1", "-c", "copy", "-disposition:v:1", "attached_pic", coverLast).CombinedOutput(); err != nil {
		t.Fatalf("failed to add the cover: %s\n%s", err, output)
	}
	udtaFirstMP4(t, ctx, coverLast, covered)
	if stats, err := getStreamsInfos(ctx, covered, false); err != nil || !hasAlpha(stats.Streams[0]) {
		t.Fatalf("want a cover with an alpha channel first, got %+v (%v)", stats.Streams, err)
	}
	vp9 := ""
	if encoders, err := ffmpeg.GetEncoders(ctx); err == nil && encoders.Has("libvpx-vp9") {
		vp9 = testSegmentDeclaring(t, ctx, dir, "alpha.webm", clip, "-pix_fmt", "yuva420p", "-c:v", "libvpx-vp9")
	}
	encode := func(extra ...string) func(string) []string {
		return func(input string) []string {
			work := t.TempDir()
			args := []string{"encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--" + statsCacheDirFlagName, filepath.Join(work, "cache"),
				"--" + cacheProfileFlagName, "test", "--" + tmpDirFlagName, work}
			return append(append(args, extra...), input, filepath.Join(work, "output.mkv"))
		}
	}
	master := func(input string) []string {
		return []string{"master", input, filepath.Join(t.TempDir(), "master.mkv")}
	}
	split := func(extra ...string) func(string) []string {
		return func(input string) []string { return append(append([]string{"split"}, extra...), input, t.TempDir()) }
	}
	const says, kept = "WARNING: the video of ", " has an alpha channel: any transparency it holds is not kept"
	for _, tc := range []struct {
		name  string
		args  func(string) []string
		input string
		want  string // the line, empty for none
		step  string // the first long step
	}{
		{"encode", encode(), alpha, says + "the source alpha.mkv" + kept, "Detecting scenes"},
		{"encode, directory", encode("--"+originalFileFlagName, opaque), segments, says + "the first segment, seg_01.mkv," + kept, "Counting the frames"},
		{"encode, VP9", encode(), vp9, says + "the source alpha.webm" + kept, "Detecting scenes"},
		{"encode, no alpha", encode(), opaque, "", ""},
		{"encode, cover with alpha", encode(), covered, "", ""},
		{"master", master, alpha, says + "the source alpha.mkv" + kept, "Counting the exact number of frames"},
		{"master, VP9", master, vp9, says + "the source alpha.webm" + kept, "Counting the exact number of frames"},
		{"master, no alpha", master, opaque, "", ""},
		{"master, cover with alpha", master, covered, "", ""},
		{"split", split(), alpha, says + "the source alpha.mkv" + kept, "Detecting scenes"},
		{"split, no alpha", split(), opaque, "", ""},
		{"split, a master given", split("--" + masterFlagName), alpha, "", ""},
		{"split, list", func(input string) []string { return []string{"split", "--" + listScenesFlagName, input} }, alpha, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.input == "" {
				t.Skip("ffmpeg has no libvpx-vp9 encoder")
			}
			log, err := runSptenc(t, nil, tc.args(tc.input)...)
			if err != nil {
				t.Fatalf("expected the run to complete, got %v\n%s", err, log)
			}
			lines := strings.Split(log, "\n")
			var got []string
			for _, line := range lines {
				if strings.Contains(line, "alpha channel") || strings.Contains(line, "transparency") {
					got = append(got, line)
				}
			}
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("want nothing said of an alpha channel, got %q", got)
				}
				return
			}
			if !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("want one line %q, got %q", tc.want, got)
			}
			said := slices.Index(lines, tc.want)
			step := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, tc.step) })
			if step < 0 || said > step {
				t.Errorf("the line is number %d, want it before the first long step, %q, number %d", said, tc.step, step)
			}
		})
	}
}
