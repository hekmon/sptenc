package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"

	"al.essio.dev/pkg/shellescape"
	"github.com/urfave/cli/v3"
)

// grayBars is a clip of five flat bars, 64 samples wide each, of the 8-bit luma codes 16, 70, 124, 178
// and 235: its black, its white and three grays when it is in limited range.
const grayBars = "color=c=black:size=320x192:rate=24:duration=0.5,format=gray," +
	"geq=lum='if(lt(X,64),16,if(lt(X,128),70,if(lt(X,192),124,if(lt(X,256),178,235))))'"

// grayBarsLimited are the codes of the bars in the 10-bit limited range video they must be converted to,
// grayBarsFull those they are converted to when they are full range pictures.
var (
	grayBarsLimited = []float64{64, 280, 496, 712, 940}
	grayBarsFull    = []float64{119, 304, 489, 674, 869}
)

// grayBarsClip writes grayBars in FFV1, declaring the range given ("" for none) and the setparams options
// given.
func grayBarsClip(t *testing.T, ctx context.Context, dir, name, colorRange string, params ...string) string {
	t.Helper()
	return grayBarsClipIn(t, ctx, dir, name, "ffv1", colorRange, params...)
}

// grayBarsClipIn is grayBarsClip in the codec given: a decoder that gives its frames a range of its own, as
// PNG's (full) and MagicYUV's (limited) do, makes them contradict the one given, the container's.
func grayBarsClipIn(t *testing.T, ctx context.Context, dir, name, codec, colorRange string, params ...string) string {
	t.Helper()
	if colorRange == "" {
		colorRange = "unknown"
	}
	made := testSegmentDeclaring(t, ctx, t.TempDir(), "made.mkv", grayBars+","+strings.Join(append([]string{"setparams=range=tv"}, params...), ":"), "-c:v", codec)
	path := filepath.Join(dir, name)
	// the rate is given for AVI, where a copy from Matroska declares 1000 fps without it
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", made, "-c", "copy",
		"-r", "24", "-color_range", colorRange, path).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", path, err, output)
	}
	return path
}

// checkGrayBars checks the mean luma of the middle of each bar on every frame of a 10-bit 4:2:0 video,
// within the tolerance given, and its chroma, neutral within a code.
func checkGrayBars(t *testing.T, ctx context.Context, path string, frames int, want []float64, tolerance float64) {
	t.Helper()
	raw, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0", "-f", "rawvideo", "pipe:1").Output()
	if err != nil {
		t.Fatalf("failed to decode %s: %s", path, err)
	}
	const luma, frame = 320 * 192, 320 * 192 * 3 / 2
	if len(raw) != 2*frame*frames {
		t.Fatalf("%s decodes to %d bytes, want %d 10-bit 4:2:0 frames", path, len(raw), frames)
	}
	at := func(i int) float64 { return float64(binary.LittleEndian.Uint16(raw[2*i:])) }
	for n := range frames {
		got := make([]float64, len(want))
		for bar := range want {
			for y := 16; y < 176; y++ {
				for x := bar*64 + 16; x < bar*64+48; x++ {
					got[bar] += at(n*frame+y*320+x) / (160 * 32)
				}
			}
			if difference := got[bar] - want[bar]; difference > tolerance || difference < -tolerance {
				t.Errorf("%s, frame %d: the bars are at %.1f, want %v within %v", filepath.Base(path), n, got, want, tolerance)
				return
			}
		}
		for i := n*frame + luma; i < (n+1)*frame; i++ {
			if at(i) < 511 || at(i) > 513 {
				t.Errorf("%s, frame %d: a chroma sample at %v, want 512", filepath.Base(path), n, at(i))
				return
			}
		}
	}
}

// logWarnings returns the warnings of a log starting with the words given.
func logWarnings(log, start string) (warnings []string) {
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "WARNING: "+start) {
			warnings = append(warnings, line)
		}
	}
	return
}

// firstFrameReads counts the lines of a log (--debug) reading the first frame of the file at path, which
// the log quotes where a shell would want it: every path of Windows, for its backslashes.
func firstFrameReads(log, path string) (reads int) {
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "DEBUG: Read the first keyframe's ") && strings.HasSuffix(line, " "+shellescape.Quote(path)) {
			reads++
		}
	}
	return
}

// detectionReadsLimitedGray tells whether the scene detection of a log (--debug) read its frames through
// the filter of limited range gray (see ffmpeg.FeedFrames).
func detectionReadsLimitedGray(t *testing.T, log string) bool {
	t.Helper()
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, "DEBUG: Feed frames with: ") {
			return strings.Contains(line, "setparams=range=pc,scale=out_range=pc")
		}
	}
	t.Fatalf("no command feeding the scene detection in\n%s", log)
	return false
}

// TestEncodeLimitedGray runs encode for real on limited range gray pictures, a file and a pre-split
// directory of two segments, with libx265 and with hevc_videotoolbox (skipped without it): the bars of
// the output are the source's, brought to 10 bits, where ffmpeg, converting them as full range ones,
// writes the black at 119 and the white at 869. The check of the output warns of nothing, but of the
// matrix, which no conversion of gray pictures keeps, when the source declares one. The first frame of
// each file is read once, however many QPs are tried, and the levels it told reach the scene detection.
func TestEncodeLimitedGray(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	encoders, err := ffmpeg.GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderVideoToolbox} {
		for _, matrix := range []string{"", "bt709"} {
			for _, directory := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, matrix %q, directory %t", encoder, matrix, directory), func(t *testing.T) {
					if !encoders.Has(string(encoder)) {
						t.Skipf("ffmpeg has no %s encoder", encoder)
					}
					var params, warnings []string
					if matrix != "" {
						params = append(params, "colorspace="+matrix)
						if directory {
							warnings = append(warnings, "WARNING: output colorspace (bt709) is the original file's: the encoded video declares none")
						}
						warnings = append(warnings, "WARNING: output colorspace in its bitstream (none) does not match the source (bt709)")
					}
					work, dir, frames := t.TempDir(), t.TempDir(), 12
					source := grayBarsClip(t, ctx, t.TempDir(), "source.mkv", "tv", params...)
					inputs := []string{source}
					args := []string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(encoder), "--" + statsCacheDirFlagName, filepath.Join(work, "cache"),
						"--" + cacheProfileFlagName, "test", "--" + tmpDirFlagName, work}
					if directory {
						inputs = []string{grayBarsClip(t, ctx, dir, "seg_01.mkv", "tv", params...), grayBarsClip(t, ctx, dir, "seg_02.mkv", "tv", params...)}
						frames = 24
						args = append(args, "--"+originalFileFlagName, source, "--"+skipOriginalFrameCheckFlagName, dir)
					} else {
						args = append(args, source)
					}
					output := filepath.Join(work, "output.mkv")
					log, err := runSptenc(t, nil, append(args, output)...)
					if err != nil {
						t.Fatalf("expected the run to complete, got %v\n%s", err, log)
					}
					checkGrayBars(t, ctx, output, frames, grayBarsLimited, 10)
					if got := logWarnings(log, "output "); !slices.Equal(got, warnings) {
						t.Errorf("want the warnings %q, got %q", warnings, got)
					}
					if !directory && !detectionReadsLimitedGray(t, log) {
						t.Errorf("the scene detection read the pictures as full range ones:\n%s", log)
					}
					for _, input := range inputs {
						if reads := firstFrameReads(log, input); reads != 1 {
							t.Errorf("the first frame of %s was read %d times, want once", filepath.Base(input), reads)
						}
					}
				})
			}
		}
	}
}

// TestEncodePreSplitFullGray runs encode for real on a pre-split directory of full range gray segments:
// they are given to the encoder as they are, no master being written, and come out converted to limited
// range by ffmpeg. Their track says limited and their pictures full, the case where the first frame is
// read: it is once for each, before the search, though the passes scoring them, several for each, take them
// as their reference.
func TestEncodePreSplitFullGray(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	segments := []string{grayBarsClipIn(t, ctx, dir, "seg_01.mkv", "png", "tv"), grayBarsClipIn(t, ctx, dir, "seg_02.mkv", "png", "tv")}
	log, work, err := runPreSplit(t, segments[0], dir, "--"+skipOriginalFrameCheckFlagName)
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	if strings.Contains(log, "Writing the 4:2:0 master") {
		t.Errorf("masters were written for full range segments:\n%s", log)
	}
	checkGrayBars(t, ctx, filepath.Join(work, "output.mkv"), 24, grayBarsFull, 10)
	for _, segment := range segments {
		if passes := strings.Count(log, "-i "+shellescape.Quote(segment)+" -filter_complex"); passes < 2 {
			t.Errorf("%s was the reference of %d passes, want several for the count of its reads to tell something", filepath.Base(segment), passes)
		}
		if reads := firstFrameReads(log, segment); reads != 1 {
			t.Errorf("the first frame of %s was read %d times, want once", filepath.Base(segment), reads)
		}
	}
}

// TestEncodeMagicYUVGray runs encode for real on gray pictures in MagicYUV whose frames say limited range
// where their container says full or nothing, as ffmpeg writes full range ones (see ffmpeg.ReadGrayRange): a
// file in Matroska and in AVI, and a directory of each kind. They are full range pictures, and come out as
// such, no master written for the segments and no warning of the check of the output.
func TestEncodeMagicYUVGray(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, file, colorRange string
		directory              bool
	}{{"Matroska", "gray.mkv", "pc", false}, {"AVI", "gray.avi", "", false}, {"directory, full", "seg_%02d.mkv", "pc", true}, {"directory, none", "seg_%02d.mkv", "", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir, work := t.TempDir(), t.TempDir()
			frames, args := 12, []string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--" + statsCacheDirFlagName, filepath.Join(work, "cache"),
				"--" + cacheProfileFlagName, "test", "--" + tmpDirFlagName, work}
			if tc.directory {
				frames = 24
				first := grayBarsClipIn(t, ctx, dir, fmt.Sprintf(tc.file, 1), "magicyuv", tc.colorRange)
				grayBarsClipIn(t, ctx, dir, fmt.Sprintf(tc.file, 2), "magicyuv", tc.colorRange)
				args = append(args, "--"+originalFileFlagName, first, "--"+skipOriginalFrameCheckFlagName, dir)
			} else {
				args = append(args, grayBarsClipIn(t, ctx, dir, tc.file, "magicyuv", tc.colorRange))
			}
			output := filepath.Join(work, "output.mkv")
			log, err := runSptenc(t, nil, append(args, output)...)
			if err != nil {
				t.Fatalf("expected the run to complete, got %v\n%s", err, log)
			}
			checkGrayBars(t, ctx, output, frames, grayBarsFull, 10)
			if strings.Contains(log, "Writing the 4:2:0 master") {
				t.Errorf("masters were written for full range segments:\n%s", log)
			}
			if got := logWarnings(log, "output "); len(got) > 0 {
				t.Errorf("want no warning of the output, got %q", got)
			}
			if !tc.directory && detectionReadsLimitedGray(t, log) {
				t.Errorf("the scene detection read the pictures as limited range ones:\n%s", log)
			}
		})
	}
}

// TestConcatGrayRange runs concat for real on gray files of the same samples: of which one declares the
// limited range and another none, or full, they are refused in either order, nothing written, both files
// named with how to declare the range; and so are files whose tracks both say limited, the pictures of one
// saying full. A frame that can not be read, of the first file or of another, is an error naming its file.
// Files of one range are merged. The first frame of a file declaring the limited range is read once,
// whatever the number of files, and none of the others.
func TestConcatGrayRange(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	limited, none, full := grayBarsClip(t, ctx, dir, "limited.mkv", "tv"), grayBarsClip(t, ctx, dir, "none.mkv", ""), grayBarsClip(t, ctx, dir, "full.mkv", "pc")
	pngFull, pngMislabelled := grayBarsClipIn(t, ctx, dir, "png_full.mkv", "png", "pc"), grayBarsClipIn(t, ctx, dir, "png_mislabelled.mkv", "png", "tv")
	// at another rate, which the command must not give the file declaring none: the ranges are compared first
	limited25 := testSegmentDeclaring(t, ctx, dir, "limited25.mkv", strings.Replace(grayBars, "rate=24", "rate=25", 1)+",setparams=range=tv", "-c:v", "ffv1")
	const same = ": the files of a directory must all declare the same color range"
	how := ", a gray file declaring none being read as full range (pc). Declare the range of its pictures in the file declaring none, limited or full: mkvpropedit in.mkv --edit track:v1 --set color-range=1 (2 for full) in Matroska, ffmpeg -i in.mp4 -map 0:V -map \"0:a?\" -c copy -r 24/1 -color_range tv out.mkv (pc for full) from another container" + mkvPropEditPlace()
	for _, tc := range []struct {
		files   []string
		refusal string
	}{
		{[]string{limited, limited, none}, "seg_03.mkv declares no color range where seg_01.mkv declares the tv color range" + same + how},
		{[]string{none, none, limited}, "seg_03.mkv declares the tv color range where seg_01.mkv declares no color range" + same + how},
		{[]string{limited25, none}, "seg_02.mkv declares no color range where seg_01.mkv declares the tv color range" + same + how},
		{[]string{none, limited25}, "seg_02.mkv declares the tv color range where seg_01.mkv declares no color range" + same + how},
		{[]string{full, none}, "seg_02.mkv declares no color range where seg_01.mkv declares the pc color range" + same + how},
		{[]string{limited, full}, "seg_02.mkv declares the pc color range where seg_01.mkv declares the tv color range" + same},
		{[]string{pngFull, pngMislabelled}, "seg_02.mkv declares the tv color range where seg_01.mkv declares the pc color range" + same},
	} {
		concatRefused(t, concatDir(t, tc.files...), tc.refusal)
	}
	stream := &ffmpeg.FFProbeBinaryStream{PixFmt: "gray", ColorRange: "tv", RFrameRate: "24/1"}
	for _, tc := range []struct{ first, second, want string }{ // the ranges of the frames, "" for a failed read
		{"tv", "pc", "b.mkv declares the pc color range where a.mkv declares the tv color range" + same},
		{"tv", "", "failed to read the color range of the gray pictures of b.mkv: no frame"},
		{"", "tv", "failed to read the color range of the gray pictures of a.mkv: no frame"},
	} {
		err := concatSameDeclarations(ctx, "b.mkv", "a.mkv", stream, stream, func(_ context.Context, path string) (ffmpeg.FFProbeFrame, error) {
			colorRange := tc.second
			if path == "a.mkv" {
				colorRange = tc.first
			}
			if colorRange == "" {
				return ffmpeg.FFProbeFrame{}, errors.New("no frame")
			}
			return ffmpeg.FFProbeFrame{ColorRange: colorRange}, nil
		})
		if err == nil || err.Error() != tc.want {
			t.Errorf("tracks both saying limited: want %q, got %v", tc.want, err)
		}
	}
	for _, tc := range []struct {
		name  string
		files []string
		reads int
	}{{"limited", []string{limited, limited, limited}, 1}, {"none", []string{none, none}, 0}, {"full", []string{full, full}, 0}} {
		input := concatDir(t, tc.files...)
		output, log, err := concatRun(t, input)
		if err != nil {
			t.Errorf("%s: expected the files merged, got %v\n%s", tc.name, err, log)
			continue
		}
		if packets := len(concatVideoPTS(t, ctx, output)); packets != 12*len(tc.files) {
			t.Errorf("%s: the merge holds %d packets, want %d", tc.name, packets, 12*len(tc.files))
		}
		for i := range tc.files {
			if reads := firstFrameReads(log, filepath.Join(input, fmt.Sprintf("seg_%02d.mkv", i+1))); reads != tc.reads {
				t.Errorf("%s: the first frame of file %d was read %d times, want %d", tc.name, i+1, reads, tc.reads)
			}
		}
	}
}

// TestMasterAndSplitLimitedGray runs master and split for real on a limited range gray file: the bars of
// what they write are the source's, exactly.
func TestMasterAndSplitLimitedGray(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := grayBarsClip(t, ctx, dir, "source.mkv", "tv")
	master, segments := filepath.Join(dir, "master.mkv"), filepath.Join(dir, "segments")
	for _, args := range [][]string{{"master", source, master}, {"split", source, segments}} {
		if log, err := runSptenc(t, nil, args...); err != nil {
			t.Fatalf("%s: %s\n%s", args[0], err, log)
		}
	}
	checkGrayBars(t, ctx, master, 12, grayBarsLimited, 0.001)
	checkGrayBars(t, ctx, filepath.Join(segments, fmt.Sprintf(ffmpeg.SegmentOutputFormat, 0)), 12, grayBarsLimited, 0.001)
}

// TestProbePreSplitSegmentsGrayRange: a directory of gray segments of which some declare the limited
// range and others none is refused in either order, the first ones being converted as what they are and
// the others read as full range, as is one mixing any two ranges. The refusal names one of each and how
// to declare the range, which makes the directory accepted, in Matroska and from MP4. Segments read alike whose
// tracks declare two ranges are refused in either order too: their pictures can declare two as well, which
// the final VMAF refuses once the search is done. A segment whose first frame can not be read is an error
// naming it.
func TestProbePreSplitSegmentsGrayRange(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	limited, limitedAgain := grayBarsClip(t, ctx, dir, "seg_01.mkv", "tv"), grayBarsClip(t, ctx, dir, "seg_02.mkv", "tv")
	none, noneAgain := grayBarsClip(t, ctx, dir, "seg_03.mkv", ""), grayBarsClip(t, ctx, dir, "seg_04.mp4", "")
	full := grayBarsClip(t, ctx, dir, "seg_05.mkv", "pc")
	// at another rate, which the command must not give the file declaring none: the ranges are compared first
	limited25 := testSegmentDeclaring(t, ctx, dir, "seg_07.mkv", strings.Replace(grayBars, "rate=24", "rate=25", 1)+",setparams=range=tv", "-c:v", "ffv1")
	const same = ": the segments of a directory must all declare the same color range"
	how := ", a gray segment declaring none being read as full range (pc). Declare the range of its pictures in the file declaring none, limited or full: mkvpropedit in.mkv --edit track:v1 --set color-range=1 (2 for full) in Matroska, ffmpeg -i in.mp4 -map 0:V -map \"0:a?\" -c copy -r 24/1 -color_range tv out.mkv (pc for full) from another container" + mkvPropEditPlace()
	for _, tc := range []struct {
		segments []string
		refusal  string
	}{
		{[]string{limited, limitedAgain, none}, "segment seg_03.mkv declares no color range where seg_01.mkv declares the tv color range" + same + how},
		{[]string{none, noneAgain, limited}, "segment seg_01.mkv declares the tv color range where seg_03.mkv declares no color range" + same + how},
		{[]string{limited25, none}, "segment seg_03.mkv declares no color range where seg_07.mkv declares the tv color range" + same + how},
		{[]string{none, limited25}, "segment seg_07.mkv declares the tv color range where seg_03.mkv declares no color range" + same + how},
		{[]string{full, none}, "segment seg_03.mkv declares no color range where seg_05.mkv declares the pc color range" + same + how},
		{[]string{full, limited}, "segment seg_01.mkv declares the tv color range where seg_05.mkv declares the pc color range" + same},
	} {
		if _, _, err := probeSegments(ctx, tc.segments); err == nil || err.Error() != tc.refusal {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
	for _, tc := range []struct {
		segments  []string
		converted bool
	}{{[]string{limited, limitedAgain}, true}, {[]string{none, noneAgain}, false}, {[]string{full, full}, false}} {
		if _, converted, err := probeSegments(ctx, tc.segments); err != nil || converted != tc.converted {
			t.Errorf("%v: want converted %t, got %t (%v)", tc.segments, tc.converted, converted, err)
		}
	}
	// full range for sptenc, the track or the pictures of each saying so: opposite labels, and PNG, whose
	// frames always say full (the last range given to setparams is the pictures')
	for _, codec := range []string{"libx265", "libaom-av1", "png"} {
		t.Run("tracks of two ranges, "+codec, func(t *testing.T) {
			if codec == "libaom-av1" {
				if encoders, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-hide_banner", "-encoders").Output(); err != nil || !strings.Contains(string(encoders), codec) {
					t.Skipf("no %s in this ffmpeg (%v)", codec, err)
				}
			}
			dir := t.TempDir()
			trackFull, trackLimited := grayBarsClipIn(t, ctx, dir, "full.mkv", codec, "pc", "range=tv"), grayBarsClipIn(t, ctx, dir, "limited.mkv", codec, "tv", "range=pc")
			for _, tc := range []struct{ first, second, refusal string }{
				{trackFull, trackLimited, "segment limited.mkv declares the tv color range where full.mkv declares the pc color range" + same},
				{trackLimited, trackFull, "segment full.mkv declares the pc color range where limited.mkv declares the tv color range" + same},
			} {
				if _, _, err := probeSegments(ctx, []string{tc.first, tc.second}); err == nil || err.Error() != tc.refusal {
					t.Errorf("want %q, got %v", tc.refusal, err)
				}
			}
		})
	}
	// a segment without its one keyframe
	whole, headless := grayBarsClipIn(t, ctx, dir, "whole.mkv", "libx265", "tv"), filepath.Join(dir, "headless.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", whole, "-c", "copy", "-copyinkf",
		"-bsf:v", "noise=drop=eq(n\\,0)", headless).CombinedOutput(); err != nil {
		t.Fatalf("the clip without its keyframe: %s\n%s", err, output)
	}
	if _, _, err := probeSegments(ctx, []string{whole, headless}); err == nil || !strings.HasPrefix(err.Error(), "failed to read the color range of the gray pictures of "+headless+": ") {
		t.Errorf("a first frame that can not be read: want an error naming the segment, got %v", err)
	}
	// a range declared the ways the refusal gives
	copied := filepath.Join(dir, "seg_06.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", noneAgain, "-map", "0:V", "-map", "0:a?", "-c", "copy",
		"-r", "24/1", "-color_range", "tv", copied).CombinedOutput(); err != nil {
		t.Fatalf("the copy: %s\n%s", err, output)
	}
	if _, converted, err := probeSegments(ctx, []string{limited, copied}); err != nil || !converted {
		t.Errorf("the range declared by a copy: want the directory accepted and converted, got %t (%v)", converted, err)
	}
	if _, err := exec.LookPath(mkvtoolnix.MKVPropEdit); err != nil {
		t.Skipf("%s not found: %s", mkvtoolnix.MKVPropEdit, err)
	}
	if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVPropEdit, none, "--edit", "track:v1", "--set", "color-range=1").CombinedOutput(); err != nil {
		t.Fatalf("mkvpropedit: %s\n%s", err, output)
	}
	if _, converted, err := probeSegments(ctx, []string{limited, none}); err != nil || !converted {
		t.Errorf("the range declared by mkvpropedit: want the directory accepted and converted, got %t (%v)", converted, err)
	}
}

// TestMKVPropEditPlace holds what follows the command that declares a range: nothing where mkvpropedit is
// looked up in the PATH, its path where sptenc runs it from one, as on Windows, where its installer adds
// nothing to the PATH.
func TestMKVPropEditPlace(t *testing.T) {
	saved := mkvtoolnix.MKVPropEdit
	t.Cleanup(func() { mkvtoolnix.MKVPropEdit = saved })
	installed := filepath.Join(t.TempDir(), "MKVToolNix", "mkvpropedit.exe")
	for program, want := range map[string]string{"mkvpropedit": "", installed: " (mkvpropedit is " + installed + ")"} {
		mkvtoolnix.MKVPropEdit = program
		advice := declareGrayRange(&ffmpeg.FFProbeBinaryStream{RFrameRate: "24/1"})
		if !strings.HasSuffix(advice, "from another container"+want) {
			t.Errorf("%s: want the advice ended by %q, got %q", program, want, advice)
		}
	}
}

// TestGrayRangeDeclaredByACopy: a limited range file in Matroska and MP4 files declaring none, cut from a copy
// of Matroska, their times rounded to the millisecond, at 24000/1001. concat and a pre-split directory refuse
// them with the same command, run as printed on each MP4 file: the copies are taken by both, merged with every
// frame on its time. With no rate in the command they declared their average one, 25000/1043, and were
// refused for it.
func TestGrayRangeDeclaredByACopy(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("sh not found: %s", err)
	}
	ctx := t.Context()
	dir, segments := t.TempDir(), t.TempDir()
	whole, copied, limited := filepath.Join(dir, "whole.mkv"), filepath.Join(dir, "whole.mp4"), filepath.Join(segments, "seg_0.mkv")
	concatCutEncode(t, ctx, "ffv1", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=24000/1001", "-frames:v", "150", "-c:v", "ffv1", "-g", "1", "-pix_fmt", "gray",
		"-color_range", "unknown", whole)
	concatCutEncode(t, ctx, "copy", "-i", whole, "-c", "copy", copied)
	concatCutEncode(t, ctx, "copy", "-i", whole, "-frames:v", "50", "-c", "copy", "-color_range", "tv", limited)
	concatCutEncode(t, ctx, "copy", "-i", copied, "-c", "copy", "-f", "segment", "-segment_frames", "50,100", "-reset_timestamps", "1", filepath.Join(segments, "seg_%d.cut.mp4"))
	// the first piece is the limited file's
	if err := os.Remove(filepath.Join(segments, "seg_0.cut.mp4")); err != nil {
		t.Fatal(err)
	}
	names := []string{limited, filepath.Join(segments, "seg_1.cut.mp4"), filepath.Join(segments, "seg_2.cut.mp4")}
	_, log, err := concatRun(t, segments)
	if err == nil {
		t.Fatalf("expected the files refused\n%s", log)
	}
	_, _, refusal := probeSegments(ctx, names)
	if refusal == nil {
		t.Fatal("expected the segments refused")
	}
	printed := regexp.MustCompile(`in Matroska, (ffmpeg -i in\.mp4 .* out\.mkv) \(pc for full\)`)
	command, ofSegments := printed.FindStringSubmatch(log), printed.FindStringSubmatch(refusal.Error())
	if command == nil || ofSegments == nil || command[1] != ofSegments[1] {
		t.Fatalf("want one command in both refusals, got %q and %q in\n%s\n%s", command, ofSegments, log, refusal)
	}
	for i, name := range names[1:] {
		work := t.TempDir()
		if err := os.Rename(name, filepath.Join(work, "in.mp4")); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, shell, "-c", command[1])
		cmd.Dir = work
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s\n%s", command[1], err, output)
		}
		names[i+1] = filepath.Join(segments, fmt.Sprintf("seg_%d.mkv", i+1))
		if err := os.Rename(filepath.Join(work, "out.mkv"), names[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, converted, err := probeSegments(ctx, names); err != nil || !converted {
		t.Errorf("want the segments accepted and converted, got %t (%v)", converted, err)
	}
	outputPath, log, err := concatRun(t, segments)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, whole))
}

// TestPlanVMAFColorsGray holds the plan of the vmaf command for gray files: two of which one declares
// the limited range and the other none are warned of in either order, with how to declare it, with an SDR
// model as with an HDR one, at the frame rate of the one declaring none, where two read in the same range are not; and the matrix of a gray reference
// is converted from limited range whatever it declares, what its pictures are in by then.
func TestPlanVMAFColorsGray(t *testing.T) {
	stream := func(pixFmt, matrix, colorRange string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{PixFmt: pixFmt, ColorSpace: matrix, ColorRange: colorRange, ColorPrimaries: "bt709", ColorTransfer: "bt709"}
	}
	const (
		how    = ". Declare the range of its pictures in the file declaring none"
		filter = "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=bt709:trc=bt709"
	)
	gray, yuv := stream("gray", "bt709", "tv"), stream("yuv420p", "bt709", "tv")
	// the frame rate of the file declaring none, up to Matroska's rounding of the other's
	none := *gray
	gray.RFrameRate, none.RFrameRate = "19001/317", "60000/1001"
	for _, tc := range []struct {
		name                 string
		reference, distorted *ffmpeg.FFProbeBinaryStream
		gray                 grayRanges
		sdr, hdr             string // the warning of the ranges, with each model: "" for none
		filter               string
	}{
		{name: "limited against none", reference: gray, distorted: &none, gray: grayRanges{ffmpeg.GrayRangeLimited, ffmpeg.GrayRangeUndeclared},
			sdr: "the reference declares limited range (tv), the distorted video declares no range, which ffmpeg reads as full range for gray pictures: ",
			hdr: "the reference declares the tv color range, the distorted video no color range, which ffmpeg reads as full range for gray pictures: "},
		{name: "none against limited", reference: &none, distorted: gray, gray: grayRanges{ffmpeg.GrayRangeUndeclared, ffmpeg.GrayRangeLimited},
			sdr: "the reference declares no range, which ffmpeg reads as full range for gray pictures, the distorted video declares limited range (tv): ",
			hdr: "the reference declares no color range, which ffmpeg reads as full range for gray pictures, the distorted video the tv color range: "},
		{name: "both limited", reference: gray, distorted: gray, gray: grayRanges{ffmpeg.GrayRangeLimited, ffmpeg.GrayRangeLimited}},
		{name: "none against full", reference: gray, distorted: gray, gray: grayRanges{ffmpeg.GrayRangeUndeclared, ffmpeg.GrayRangeFull}},
		{name: "limited pictures in a track saying full", reference: stream("gray", "bt709", "pc"), distorted: yuv, gray: grayRanges{reference: ffmpeg.GrayRangeLimited}},
		{name: "limited, another matrix", reference: gray, distorted: stream("yuv420p", "smpte170m", "tv"), gray: grayRanges{reference: ffmpeg.GrayRangeLimited}, filter: filter},
		{name: "full, another matrix", reference: stream("gray", "bt709", "pc"), distorted: stream("yuv420p", "smpte170m", "tv"), gray: grayRanges{reference: ffmpeg.GrayRangeFull}, filter: filter,
			sdr: "the reference declares full range (pc), the distorted video declares limited range (tv): ",
			hdr: "the reference declares the pc color range, the distorted video the tv color range: "},
	} {
		for _, hdrModel := range []bool{false, true} {
			name, want, model, wantFilter := tc.name, tc.sdr, ffmpeg.VMAFModelFHD, tc.filter
			if hdrModel {
				name, want, model, wantFilter = tc.name+", HDR model", tc.hdr, ffmpeg.VMAFModelHDRFHD, ""
			}
			var plan vmafColors
			cmd := &cli.Command{Name: "test", Flags: []cli.Flag{rgbMatrixFlag("")}, Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				plan, err = planVMAFColors(cmd, io.Discard, tc.reference, tc.distorted, model, hdrModel, false, tc.gray)
				return
			}}
			if err := cmd.Run(context.Background(), []string{"test"}); err != nil {
				t.Errorf("%s: %s", name, err)
				continue
			}
			var ranges []string
			for _, warning := range plan.warnings {
				if strings.Contains(warning, " range") {
					ranges = append(ranges, warning)
				}
			}
			switch undeclared := tc.gray.reference == ffmpeg.GrayRangeUndeclared || tc.gray.distorted == ffmpeg.GrayRangeUndeclared; {
			case want == "" && len(ranges) > 0:
				t.Errorf("%s: want no warning of the ranges, got %q", name, ranges)
			case want != "" && (len(ranges) != 1 || !strings.HasPrefix(ranges[0], want) || strings.Contains(ranges[0], how) != undeclared || strings.Contains(ranges[0], " -r 60000/1001 -color_range tv ") != undeclared):
				t.Errorf("%s: want one warning %q, with how to declare the range %t, got %q", name, want, undeclared, ranges)
			}
			if plan.referenceColorFilter != wantFilter {
				t.Errorf("%s: want the colour filter %q, got %q", name, wantFilter, plan.referenceColorFilter)
			}
			if plan.gray != tc.gray {
				t.Errorf("%s: want the ranges %+v kept for the pass, got %+v", name, tc.gray, plan.gray)
			}
		}
	}
}

// TestVMAFGrayRanges runs vmaf for real on two gray files of the same samples, one declaring the limited
// range and the other none, in either order: it warns and scores them, below 100, the two being read in
// different ranges. Two limited ones score 100, with no warning. The first frame of a limited one is read once.
func TestVMAFGrayRanges(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	limited, again, none := grayBarsClip(t, ctx, dir, "limited.mkv", "tv"), grayBarsClip(t, ctx, dir, "again.mkv", "tv"), grayBarsClip(t, ctx, dir, "none.mkv", "")
	for _, tc := range []struct {
		reference, distorted string
		warned               bool
	}{{limited, none, true}, {none, limited, true}, {limited, again, false}} {
		log, err := runSptenc(t, nil, "--"+debugFlagName, "vmaf", "--"+tmpDirFlagName, t.TempDir(), tc.reference, tc.distorted)
		name := filepath.Base(tc.reference) + " against " + filepath.Base(tc.distorted)
		if err != nil {
			t.Fatalf("%s: expected the run to complete, got %v\n%s", name, err, log)
		}
		warnings := logWarnings(log, "")
		if tc.warned != (len(warnings) == 1 && strings.Contains(warnings[0], "declares no range, which ffmpeg reads as full range for gray pictures")) || !tc.warned && len(warnings) > 0 {
			t.Errorf("%s: want the warning of the ranges %t, got %q", name, tc.warned, warnings)
		}
		if identical := strings.Contains(log, "Original score: harmonic mean 100\n"); identical == tc.warned {
			t.Errorf("%s: want pictures scored as identical %t, got\n%s", name, !tc.warned, log)
		}
		for _, path := range []string{tc.reference, tc.distorted} {
			want := 1
			if path == none {
				want = 0
			}
			if reads := firstFrameReads(log, path); reads != want {
				t.Errorf("%s: the first frame of %s was read %d times, want %d", name, filepath.Base(path), reads, want)
			}
		}
	}
}
