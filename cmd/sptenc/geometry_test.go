package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// testDeclaring copies a Matroska file under another name, declaring the crop given (left, right, top, bottom) and turned
// by the options of ffmpeg given (-display_rotation, -display_hflip...).
func testDeclaring(t *testing.T, path, name string, crop [4]int, turn ...string) string {
	t.Helper()
	copied := filepath.Join(filepath.Dir(path), name)
	args := append(append([]string{"-loglevel", "error", "-nostdin", "-y"}, turn...), "-i", path, "-map", "0", "-c", "copy", copied)
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
	if crop != ([4]int{}) {
		args = []string{copied, "--edit", "track:v1"}
		for i, side := range []string{"left", "right", "top", "bottom"} {
			args = append(args, "--set", fmt.Sprintf("pixel-crop-%s=%d", side, crop[i]))
		}
		if output, err := exec.CommandContext(t.Context(), mkvtoolnix.MKVPropEdit, args...).CombinedOutput(); err != nil {
			t.Fatalf("mkvpropedit %v: %s\n%s", args, err, output)
		}
	}
	return copied
}

// testVideo returns the video of a file as ffprobe describes it.
func testVideo(t *testing.T, path string) *ffmpeg.FFProbeBinaryStream {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return stats.VideoTrackSkippingCovers()
}

// TestFilesDeclaringAnotherGeometry gives a directory two files of the same pictures declaring another crop or another
// rotation, as segments and as files of concat: refused, both files and what they declare named, whichever comes first,
// two crops leaving the same size among them. Merged, they took the first one's: pictures of two sizes in one output, or
// shown upside down, with status 0. Crops that leave the same pictures are taken, one column on the left or on the right
// of 4:2:0 ones, and so are files that all declare the same.
func TestFilesDeclaringAnotherGeometry(t *testing.T) {
	encodeTools(t)
	plain := testSegmentDeclaring(t, t.Context(), t.TempDir(), "plain.mkv", "testsrc2=size=322x196:rate=24:duration=0.5", "-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	cropped := testDeclaring(t, plain, "cropped.mkv", [4]int{2, 0, 0, 4})
	for _, tc := range []struct {
		name, first, second string
		refusal             string // of the second against the first, the names of the files left out; none when they are taken
	}{
		{"cropped", plain, cropped, "declares a crop (left 2, bottom 4) where %s declares no crop: the %s of a directory must all declare the same crop"},
		{"cropped first", cropped, plain, "declares no crop where %s declares a crop (left 2, bottom 4): the %s of a directory must all declare the same crop"},
		{"cropped elsewhere, to the same size", cropped, testDeclaring(t, plain, "elsewhere.mkv", [4]int{0, 2, 4, 0}),
			"declares a crop (right 2, top 4) where %s declares a crop (left 2, bottom 4): the %s of a directory must all declare the same crop"},
		{"upside down", plain, testDeclaring(t, plain, "turned.mkv", [4]int{}, "-display_rotation", "180"),
			"declares a rotation of 180 degrees where %s declares no rotation: the %s of a directory must all declare the same rotation"},
		{"turned the other way", testDeclaring(t, plain, "clockwise.mkv", [4]int{}, "-display_rotation", "-90"), testDeclaring(t, plain, "counterclockwise.mkv", [4]int{}, "-display_rotation", "90"),
			"declares a rotation of 90 degrees counterclockwise where %s declares a rotation of 90 degrees clockwise: the %s of a directory must all declare the same rotation"},
		{"the same pictures", testDeclaring(t, plain, "left.mkv", [4]int{1, 0, 0, 0}), testDeclaring(t, plain, "right.mkv", [4]int{0, 1, 0, 0}), ""},
		{"alike", cropped, cropped, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := concatDir(t, tc.first, tc.second)
			segments := []string{filepath.Join(dir, "seg_01.mkv"), filepath.Join(dir, "seg_02.mkv")}
			_, _, err := probeSegments(t.Context(), segments)
			if tc.refusal == "" {
				if err != nil {
					t.Errorf("want the segments taken, got %v", err)
				}
				output, log, err := concatRun(t, dir)
				if err != nil {
					t.Fatalf("want the files taken, got %v\n%s", err, log)
				}
				if got, want := testVideo(t, output), testVideo(t, tc.first); got.AppliedCropping() != want.AppliedCropping() {
					t.Errorf("want the crop of the files, %+v, in the output, got %+v", want.AppliedCropping(), got.AppliedCropping())
				}
				return
			}
			if want := "segment seg_02.mkv " + fmt.Sprintf(tc.refusal, "seg_01.mkv", "segments"); err == nil || err.Error() != want {
				t.Errorf("want %q, got %v", want, err)
			}
			concatRefused(t, dir, "seg_02.mkv "+fmt.Sprintf(tc.refusal, "seg_01.mkv", "files"))
		})
	}
}

// TestOriginalGeometryWarning: a crop or a rotation the original declares and the segments do not, or the reverse, is said
// where the segments hold the pictures of the original as they are coded; it is not for those decoded from it, whose
// pictures have it already, nor for segments of another size.
func TestOriginalGeometryWarning(t *testing.T) {
	type stream = ffmpeg.FFProbeBinaryStream
	turned := func(matrix ffmpeg.FFProbeDisplayMatrix) ffmpeg.FFProbeBinaryDataType {
		return ffmpeg.FFProbeBinaryDataType{SideDataType: ffmpeg.SideDataDisplayMatrix, DisplayMatrix: matrix}
	}
	quarter, half := turned(ffmpeg.FFProbeDisplayMatrix{0, 1, 0, -1, 0, 0, 0, 0, 1}), turned(ffmpeg.FFProbeDisplayMatrix{-1, 0, 0, 0, -1, 0, 0, 0, 1})
	bars := ffmpeg.FFProbeBinaryDataType{SideDataType: ffmpeg.SideDataCropping, Cropping: ffmpeg.FFProbeCropping{Top: 140, Bottom: 140}}
	video := func(codec ffmpeg.CodecName, width, height int, data ...ffmpeg.FFProbeBinaryDataType) *stream {
		return &stream{CodecName: codec, Width: width, Height: height, PixFmt: "yuv420p", SideDataList: data}
	}
	const unless = "unless it was applied"
	for _, tc := range []struct {
		name              string
		original, segment *stream
		says              []string // nothing when empty
	}{
		{"alike", video("h264", 1920, 1080, bars, quarter), video("h264", 1920, 1080, bars, quarter), nil},
		{"none", video("h264", 1920, 1080), video("ffv1", 1920, 1080), nil},
		{"no original video", nil, video("ffv1", 1920, 1080, bars), nil},
		{"crop lost", video("h264", 1920, 1080, bars), video("h264", 1920, 1080), []string{"the original file declares a crop (top 140, bottom 140), the segments no crop"}},
		{"crop lost, decoded", video("h264", 1920, 1080, bars), video("ffv1", 1920, 1080), []string{"the segments no crop"}},
		{"crop applied", video("h264", 1920, 1080, bars), video("ffv1", 1920, 800), nil},
		{"cropped segments", video("h264", 1920, 1080), video("h264", 1920, 1080, bars), []string{"the original file declares no crop, the segments a crop (top 140, bottom 140)"}},
		{"turn lost", video("h264", 1920, 1080, quarter), video("h264", 1920, 1080), []string{"a rotation of 90 degrees clockwise, the segments no rotation"}},
		{"turn applied", video("h264", 1920, 1080, quarter), video("ffv1", 1080, 1920), nil},
		{"half turn lost or applied", video("h264", 1920, 1080, half), video("h264", 1920, 1080), []string{"a rotation of 180 degrees, the segments no rotation", unless}},
		{"half turn applied", video("h264", 1920, 1080, half), video("ffv1", 1920, 1080), nil},
		{"turned segments", video("h264", 1920, 1080), video("ffv1", 1920, 1080, half), []string{"no rotation, the segments a rotation of 180 degrees"}},
		{"another version", video("h264", 1920, 1080, bars), video("h264", 3840, 2160), nil},
	} {
		got := originalGeometryWarning(tc.original, tc.segment)
		if (got == "") != (len(tc.says) == 0) || got != "" && strings.Contains(got, unless) != (len(tc.says) == 2) {
			t.Errorf("%s: got %q", tc.name, got)
		}
		for _, says := range tc.says {
			if !strings.HasPrefix(got, "WARNING: ") || !strings.Contains(got, says) {
				t.Errorf("%s: want %q, got %q", tc.name, says, got)
			}
		}
	}
}

// TestSplitMastersWithTheirOriginal splits an H.264 source its container crops, turns or both, and encodes the masters with
// it as their original: they are taken without a warning, and the output has the pictures the source shows. The segments
// of a stream copy that lost the declaration are taken with a warning, their pictures those of the output.
func TestSplitMastersWithTheirOriginal(t *testing.T) {
	encodeTools(t)
	encoders, err := ffmpeg.GetEncoders(t.Context())
	if err != nil || !encoders.Has("libx264") {
		t.Skipf("libx264 not available (%v)", err)
	}
	plain := testSegmentDeclaring(t, t.Context(), t.TempDir(), "plain.mkv", "testsrc2=size=336x208:rate=24:duration=1", "-pix_fmt", "yuv420p", "-c:v", "libx264")
	encode := func(t *testing.T, original, segments string) (video *ffmpeg.FFProbeBinaryStream, log string) {
		work := t.TempDir()
		output := filepath.Join(work, "output.mkv")
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+tmpDirFlagName, work, "--"+originalFileFlagName, original, segments, output)
		if err != nil {
			t.Fatalf("encode: %s\n%s", err, log)
		}
		return testVideo(t, output), log
	}
	const warning = "WARNING: the original file declares"
	for _, tc := range []struct {
		name          string
		crop          [4]int
		turn          []string
		width, height int
	}{
		{"cropped", [4]int{8, 8, 8, 8}, nil, 320, 192},
		{"turned", [4]int{}, []string{"-display_rotation", "90"}, 208, 336},
		{"upside down", [4]int{}, []string{"-display_rotation", "180"}, 336, 208},
		{"cropped and turned", [4]int{8, 8, 8, 8}, []string{"-display_rotation", "90"}, 192, 320},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original, masters := testDeclaring(t, plain, "original.mkv", tc.crop, tc.turn...), filepath.Join(t.TempDir(), "masters")
			if log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", original, masters); err != nil {
				t.Fatalf("split: %s\n%s", err, log)
			}
			video, log := encode(t, original, masters)
			if video.Width != tc.width || video.Height != tc.height || video.Orientation() != ffmpeg.OrientationNone {
				t.Errorf("want an output of %dx%d, got %dx%d with %s", tc.width, tc.height, video.Width, video.Height, video.Orientation())
			}
			if strings.Contains(log, warning) {
				t.Errorf("want no warning of the original, got\n%s", log)
			}
		})
	}
	t.Run("declaration lost", func(t *testing.T) {
		original, segments := testDeclaring(t, plain, "original.mkv", [4]int{8, 8, 8, 8}), t.TempDir()
		data, err := os.ReadFile(plain)
		if err == nil {
			err = os.WriteFile(filepath.Join(segments, "seg_01.mkv"), data, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		video, log := encode(t, original, segments)
		said := strings.Index(log, warning+" a crop (left 8, right 8, top 8, bottom 8), the segments no crop")
		if said < 0 || strings.Index(log, "Counting the frames of the original file") < said {
			t.Errorf("want the crop of the original said before the frames are counted, got\n%s", log)
		}
		if video.Width != 336 || video.Height != 208 {
			t.Errorf("want the pictures of the segments, 336x208, got %dx%d", video.Width, video.Height)
		}
	})
}
