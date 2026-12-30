package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestEncodeOddSizes runs encode for real on a source of 321x181, a file and a directory of segments. With
// libx265, which can not encode it, both are refused before the scenes are detected or the segments read,
// naming the source, the encoder that keeps its size and the size to crop it to, and nothing is left. Without
// that refusal, the first encode tells, once the master is written. With libsvtav1, both complete, the output
// of the size of the source.
func TestEncodeOddSizes(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	dir, segments := t.TempDir(), t.TempDir()
	clip := func(dir, name, frames string) string {
		// drawn in 4:4:4: testsrc2 makes an odd size even in 4:2:0
		return testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=321x181:rate=24,format=yuv444p,format=yuv420p", "-frames:v", frames, "-c:v", "ffv1")
	}
	source := clip(dir, "source.mkv", "24")
	clip(segments, "seg_0.mkv", "12")
	clip(segments, "seg_1.mkv", "12")
	encoders, err := ffmpeg.GetEncoders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, named string
		args        []string
	}{
		{"file", "the source source.mkv", []string{source}},
		{"directory", "segment seg_0.mkv", []string{"--" + originalFileFlagName, source, segments}},
	} {
		run := func(t *testing.T, encoder ffmpeg.Encoder) (log, output, tmp string, err error) {
			work := t.TempDir()
			output, tmp = filepath.Join(work, "output.mkv"), filepath.Join(work, "tmp")
			if err := os.Mkdir(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"encode", "--" + encoderFlagName, string(encoder), "--" + statsCacheDirFlagName, filepath.Join(work, "cache"),
				"--" + tmpDirFlagName, tmp}, tc.args...)
			log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, output)...)
			return
		}
		t.Run(tc.name+" refused", func(t *testing.T) {
			log, output, tmp, err := run(t, ffmpeg.HEVCEncoderLibx265)
			if err == nil {
				t.Fatalf("want the encode refused, it passed:\n%s", log)
			}
			for _, want := range []string{tc.named + " has an odd width or height: ", "libx265 can not encode 321x181 pictures as they are: ",
				"Encode it with libsvtav1, which keeps its size, or crop it to 320x180 first"} {
				if !strings.Contains(log, want) {
					t.Errorf("want %q in:\n%s", want, log)
				}
			}
			for _, late := range []string{"Detecting scenes", "Calculating total duration", "Finding optimal QP"} {
				if strings.Contains(log, late) {
					t.Errorf("want the refusal before %q:\n%s", late, log)
				}
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Errorf("want no output, got %v", err)
			}
			if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
				t.Errorf("want nothing left in the temporary directory, got %v (%v)", left, err)
			}
		})
		t.Run(tc.name+" encoded", func(t *testing.T) {
			if !encoders.Has(string(ffmpeg.AV1EncoderSVTAV1)) {
				t.Skipf("%s not available", ffmpeg.AV1EncoderSVTAV1)
			}
			log, output, _, err := run(t, ffmpeg.AV1EncoderSVTAV1)
			if err != nil {
				t.Fatalf("encode: %s\n%s", err, log)
			}
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatal(err)
			}
			if video := stats.VideoTrackSkippingCovers(); video == nil || video.Width != 321 || video.Height != 181 {
				t.Errorf("want a 321x181 output, got %+v", video)
			}
		})
	}
}

// TestCheckEncoderSizeCropped: the size looked at is the one the pictures are decoded to, once the crop of their
// container is off. An odd source cropped to an even size is taken by every encoder, and an even one cropped to an odd
// size, which 4:4:4 pictures can be, is refused where an odd one is, by that size.
func TestCheckEncoderSizeCropped(t *testing.T) {
	video := func(width, height int, pixFmt string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{Width: width, Height: height, PixFmt: pixFmt,
			SideDataList: []ffmpeg.FFProbeBinaryDataType{{SideDataType: ffmpeg.SideDataCropping, Cropping: ffmpeg.FFProbeCropping{Right: 1, Bottom: 1}}}}
	}
	for _, tc := range []struct {
		name    string
		video   *ffmpeg.FFProbeBinaryStream
		refusal string
	}{
		{"odd made even", video(321, 181, "yuv420p10le"), ""},
		{"even kept even", video(322, 182, "yuv420p"), ""},
		{"even made odd", video(322, 182, "yuv444p10le"), "can not encode 321x181 pictures as they are: HEVC has no odd size in 4:2:0\n" +
			"Encode it with libsvtav1, which keeps its size, or crop it to 320x180 first"},
	} {
		if err := checkEncoderSize(ffmpeg.HEVCEncoderLibx265, tc.video, "it"); (err != nil) != (tc.refusal != "") || err != nil && !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want the refusal %q, got %v", tc.name, tc.refusal, err)
		}
	}
}
