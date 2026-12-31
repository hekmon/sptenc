package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// headersSourceA and headersSourceB are the pictures of the two files of a merge, 24 frames each,
// different so that a frame of one is none of the other's.
const (
	headersSourceA = "testsrc2=size=320x192:rate=24/1:duration=1"
	headersSourceB = "mandelbrot=size=320x192:rate=24/1:end_scale=0.05,trim=duration=1"
)

// headersClip encodes a source into a file of dir named name with the encoder and the options given,
// skipping the test where ffmpeg has no such encoder.
func headersClip(t *testing.T, ctx context.Context, dir, name, source, encoder string, options ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	args := append([]string{"-f", "lavfi", "-i", source, "-c:v", encoder}, options...)
	if !slices.Contains(options, "-pix_fmt") {
		args = append(args, "-pix_fmt", "yuv420p")
	}
	concatCutEncode(t, ctx, encoder, append(args, path)...)
	return path
}

// frameSums returns the MD5 sum of each frame the video of a file decodes to, in order, read with the
// input options given.
func frameSums(t *testing.T, ctx context.Context, path string, options ...string) (sums []string) {
	t.Helper()
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, slices.Concat([]string{"-v", "error"}, options, []string{"-i", path, "-map", "0:V:0",
		"-fps_mode", "passthrough", "-f", "framemd5", "-"})...).Output()
	if err != nil {
		t.Fatalf("failed to decode %s: %s", path, err)
	}
	for line := range strings.Lines(string(output)) {
		if !strings.HasPrefix(line, "#") {
			sums = append(sums, strings.TrimSpace(line[strings.LastIndex(line, ",")+1:]))
		}
	}
	return
}

// x265Headers are libx265's parameters of the tests, the ones given added.
func x265Headers(params string) []string {
	return []string{"-x265-params", "log-level=error:keyint=12:" + params}
}

// twoByteLengths rewrites an MP4 HEVC file so that the lengths of the NAL units of its packets take 2
// bytes instead of 4, the bytes saved going to the last one of each packet, after its data.
func twoByteLengths(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "packet=size,pos", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(list)) {
		var size, pos int
		if _, err := fmt.Sscanf(line, "%d,%d", &size, &pos); err != nil {
			t.Fatalf("%q: %s", line, err)
		}
		packet := data[pos : pos+size]
		var units [][]byte
		for rest := packet; len(rest) > 0; {
			length := int(binary.BigEndian.Uint32(rest))
			units, rest = append(units, slices.Clone(rest[4:4+length])), rest[4+length:]
		}
		last := len(units) - 1
		units[last] = append(units[last], make([]byte, 2*len(units))...)
		var rewritten []byte
		for _, unit := range units {
			rewritten = append(binary.BigEndian.AppendUint16(rewritten, uint16(len(unit))), unit...)
		}
		copy(packet, rewritten)
	}
	record := bytes.Index(data, []byte("hvcC")) + 4
	data[record+21] = data[record+21]&^3 | 1 // lengthSizeMinusOne
	rewritten := strings.TrimSuffix(path, ".mp4") + "_2bytes.mp4"
	if err := os.WriteFile(rewritten, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := len(frameSums(t, ctx, rewritten)); got != 24 {
		t.Fatalf("the rewritten file decodes alone to %d frames of 24", got)
	}
	return rewritten
}

// rewriteKeyframes writes a copy of an MP4 H.264 or HEVC file whose keyframes hold what rewrite makes
// of their NAL units (see rewritePackets).
func rewriteKeyframes(t *testing.T, ctx context.Context, path, name string, rewrite func(units [][]byte) [][]byte) string {
	t.Helper()
	return rewritePackets(t, ctx, path, name, 2, func(_ int, keyframe bool, units [][]byte) [][]byte {
		if keyframe {
			units = rewrite(units)
		}
		return units
	})
}

// rewritePackets writes a copy of an MP4 H.264 or HEVC file, which must hold as many keyframes as
// keyframes is, whose packets hold what rewrite makes of their NAL units, their headers of 1 or 2 bytes
// first, given the rank of the packet and whether it is a keyframe. They must take as many bytes as
// they had: every other byte of the file, the parameter sets of its container included, stays as it
// is.
func rewritePackets(t *testing.T, ctx context.Context, path, name string, keyframes int, rewrite func(packet int, keyframe bool, units [][]byte) [][]byte) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "packet=size,pos,flags", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	read, found := 0, 0
	for line := range strings.Lines(string(list)) {
		var size, pos int
		var flags string
		if _, err := fmt.Sscanf(line, "%d,%d,%s", &size, &pos, &flags); err != nil {
			t.Fatalf("%q: %s", line, err)
		}
		keyframe := strings.Contains(flags, "K")
		if keyframe {
			found++
		}
		var units [][]byte
		for rest := data[pos : pos+size]; len(rest) > 0; {
			length := int(binary.BigEndian.Uint32(rest))
			units, rest = append(units, slices.Clone(rest[4:4+length])), rest[4+length:]
		}
		var rewritten []byte
		for _, unit := range rewrite(read, keyframe, units) {
			rewritten = append(binary.BigEndian.AppendUint32(rewritten, uint32(len(unit))), unit...)
		}
		if copy(data[pos:pos+size], rewritten) != len(rewritten) || len(rewritten) != size {
			t.Fatalf("a packet of %d bytes rewritten in %d", size, len(rewritten))
		}
		read++
	}
	if found != keyframes {
		t.Fatalf("expected %d keyframes in %s, got %d", keyframes, path, found)
	}
	rewritten := filepath.Join(filepath.Dir(path), name)
	if err := os.WriteFile(rewritten, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return rewritten
}

// firstSetsAlone writes a copy of an MP4 H.264 file whose first keyframe alone keeps its parameter
// sets, those of the others turned into filler data.
func firstSetsAlone(t *testing.T, ctx context.Context, path, name string, keyframes int) string {
	t.Helper()
	return rewritePackets(t, ctx, path, name, keyframes, func(packet int, _ bool, units [][]byte) [][]byte {
		for _, unit := range units {
			if packet > 0 && isH264Set(unit) {
				unit[0] = h264NALUnitFiller
			}
		}
		return units
	})
}

// h264NALUnitFiller is the H.264 NAL unit type of filler data.
const h264NALUnitFiller = 12

// isH264Set tells whether an H.264 NAL unit is a parameter set.
func isH264Set(unit []byte) bool { return unit[0]&0x1f == 7 || unit[0]&0x1f == 8 }

// remuxedByMKVMerge remuxes a file with mkvmerge, skipping the test without it.
func remuxedByMKVMerge(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	if _, err := exec.LookPath(mkvtoolnix.MKVMerge()); err != nil {
		t.Skipf("%s not available", mkvtoolnix.MKVMerge())
	}
	remuxed := strings.TrimSuffix(path, filepath.Ext(path)) + "_remuxed.mkv"
	if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVMerge(), "-o", remuxed, path).CombinedOutput(); err != nil {
		t.Fatalf("failed to remux %s: %s\n%s", path, err, output)
	}
	return remuxed
}

// hevcScenes makes a file of 24 frames as encode writes one with hevc_videotoolbox: two scenes of 12
// frames merged by concat, each encoded at a QP and with a PPS of its own its keyframe carries, the
// container holding the first scene's alone. libx265 writes the same sets at every QP, the PPS
// changing here with the offset of the chroma's.
func hevcScenes(t *testing.T, ctx context.Context, dir, name, source string, qps ...int) string {
	t.Helper()
	var scenes []string
	for i, qp := range qps {
		scenes = append(scenes, headersClip(t, ctx, dir, fmt.Sprintf("%d_%s", i, name), strings.Replace(source, "duration=1", "duration=0.5", 1), "libx265",
			x265Headers(fmt.Sprintf("repeat-headers=1:qp=%d:cbqpoffs=%d", qp, qp-30))...))
	}
	merged, log, err := concatRun(t, concatDir(t, scenes...))
	if err != nil {
		t.Fatalf("failed to merge the scenes: %s\n%s", err, log)
	}
	path := filepath.Join(dir, name)
	if err := os.Rename(merged, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestConcatCodecHeaders runs concat for real on two files (three in one case) that declare the same
// video and were encoded with other settings of one encoder.
//
// Refused before anything is written, where the merge ended with status 0 and wrong pictures, the
// output keeping the first file's codec headers (each seen completing with the comparison removed):
// FFV1 with other slices and another coder, HEVC with another coding tree, HEVC whose first file
// alone repeats its parameter sets in its keyframes, and three HEVC files whose second alone does,
// the third one, with the first one's headers, being decoded with the second one's; MPEG-4 Part 2 at
// 60000/1001 and 19001/317 fps, one frame rate up to Matroska's rounding, in one time base, whose
// headers hold the resolution of the time increments its pictures are coded with; H.264 whose second
// file starts on a keyframe that is not an IDR picture; H.264 of open GOPs at two CRF, right from its
// start and wrong after a seek (seen completing with the first keyframe of each file read alone);
// HEVC giving the lengths of its NAL units on 4 then 2 bytes; and files whose keyframes carry sets of
// their own that do not decode them: HEVC giving its PPS before its SPS or its sets after its slices,
// which merged into wrong pictures, without its PPS, or with one that can not be read. So are the
// H.264 files holding an IDR picture without sets that the demuxer writes none before (see
// ffmpeg.CodecHeaders.InEveryKeyframe): decoded from that picture's packet, with the first file's sets,
// the pictures of its GOP are wrong or lost (seen completing with every IDR picture without sets
// taken). Decoding the merge does not always show it. From its start all are right, and `ffmpeg -ss`
// starts these clips on an earlier keyframe: asked for the IDR picture after a first GOP of one
// picture, or for the one after a packet ending with sets, it reads the sets on its way and gives the
// right pictures, where the IDR pictures in a row, with nal-hrd or without, are wrong from the middle
// of their file. And, by the same rule, a first file whose packets start before its first keyframe, the
// last of them ending with sets (seen completing without -copyinkf, which gives those packets to the
// filter): its merge decoded right once, the output holding its headers, and played twice, its 12
// pictures were wrong the second time. Each refusal says what is wrong and what to do, the remux by
// mkvmerge only where it makes a file that merges.
//
// Merged, the frames of the output being those of each file decoded alone, in their order, from its
// start and after a seek to each later keyframe: FFV1 with the same settings; HEVC at another CRF,
// whose headers hold libx265's options (seen refused with every byte compared), and HEVC with another
// coding tree, each file repeating its parameter sets (seen refused without the keyframes read), by
// libx265 or once remuxed by mkvmerge, as the refusal says to, or listing a cover before its video
// (seen refused with the first video stream read, the cover); H.264 of open GOPs at two CRF repeating
// theirs; with other settings, or whose first keyframe alone carries its sets, or whose IDR pictures
// carry their SPS alone (the three seen refused with the packets judged as the file holds them, the
// demuxer writing what they lack); or ending with a unit of one byte (seen refused as a file that can
// not be cut into NAL units); AV1 of two encoders, MPEG-2 with another matrix and ProRes of two profiles (seen
// refused without ffmpeg.CodecHeadersInPackets); and HEVC files of two scenes, each keyframe carrying
// the sets of its scene, which are not its container's in the second one (seen refused with the sets
// compared byte for byte), and HEVC with its sets after its slices once remuxed by mkvmerge.
func TestConcatCodecHeaders(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	openGOP := func(params string) []string {
		return []string{"-x264-params", "open-gop=1:scenecut=0" + params}
	}
	x265 := func(t *testing.T, name, source, params string) string {
		return headersClip(t, ctx, dir, name, source, "libx265", x265Headers(params)...)
	}
	x264 := func(t *testing.T, name, source string, options ...string) string {
		return headersClip(t, ctx, dir, name, source, "libx264", append([]string{"-g", "12"}, options...)...)
	}
	ffv1 := func(t *testing.T, name, source string, options ...string) string {
		return headersClip(t, ctx, dir, name, source, "ffv1", append([]string{"-level", "3"}, options...)...)
	}
	mpeg4 := func(t *testing.T, name, rate string) string {
		return headersClip(t, ctx, dir, name, concatSourceOf(320, 192, rate), "mpeg4", "-q:v", "4", "-video_track_timescale", "1140060000")
	}
	prores := func(t *testing.T, name, source, profile string) string {
		return headersClip(t, ctx, dir, name, source, "prores_ks", "-profile:v", profile, "-pix_fmt", "yuv422p10le")
	}
	// a file repeating its parameter sets, of another coding tree than ctu64r.mp4, its keyframes rewritten
	ctu32Rewritten := func(t *testing.T, name string, rewrite func(units [][]byte) [][]byte) []string {
		return []string{x265(t, "ctu64r.mp4", headersSourceA, "ctu=64:repeat-headers=1"),
			rewriteKeyframes(t, ctx, x265(t, "ctu32r.mp4", headersSourceB, "ctu=32:repeat-headers=1"), name, rewrite)}
	}
	isSet := func(unit []byte) bool { return unit[0]>>1 >= hevcNALUnitVPS && unit[0]>>1 <= hevcNALUnitPPS }
	setsLast := func(units [][]byte) [][]byte {
		return slices.Concat(slices.DeleteFunc(slices.Clone(units), isSet), slices.DeleteFunc(slices.Clone(units), func(unit []byte) bool { return !isSet(unit) }))
	}
	// a file of two GOPs whose keyframes carry no set, the packet before the second one ending with them
	setsBefore := func(t *testing.T, name string) string {
		// a constant bit rate too high for the pictures: the filler data of each packet leave room for sets
		whole := x264(t, "cbr.mp4", headersSourceB, "-bf", "0", "-x264-params", "repeat-headers=1:scenecut=0:nal-hrd=cbr:bitrate=6000:vbv-maxrate=6000:vbv-bufsize=6000:qpmin=26")
		var sets [][]byte
		return rewritePackets(t, ctx, whole, name, 2, func(packet int, keyframe bool, units [][]byte) [][]byte {
			switch {
			case keyframe:
				for _, unit := range units {
					if isH264Set(unit) {
						if packet == 0 {
							sets = append(sets, slices.Clone(unit))
						}
						unit[0] = h264NALUnitFiller
					}
				}
			case packet == 11:
				filler := units[len(units)-1]
				for _, set := range sets {
					filler = filler[4+len(set):]
				}
				filler[0] = h264NALUnitFiller
				units = slices.Concat(units[:len(units)-1], sets, [][]byte{filler})
			}
			return units
		})
	}
	const encodeAgain = "before the slices, their merge decoding a keyframe that does not with the sets of another file, or with none; encode the files again with one encoder and one set of options"
	for _, tc := range []struct {
		name    string
		refusal string // empty where the files are merged
		files   func(t *testing.T) []string
	}{
		{"FFV1, other slices", "seg_02.mkv holds other ffv1 headers than seg_01.mkv (what its container holds of its encoder's settings, apart from its packets): the files of a directory must all hold the same, their merge decoding every packet with the first file's; encode the files again with one encoder and one set of options", func(t *testing.T) []string {
			return []string{ffv1(t, "slices4.mkv", headersSourceA, "-slices", "4"), ffv1(t, "slices16.mkv", headersSourceB, "-slices", "16")}
		}},
		{"FFV1, another coder", "seg_02.mkv holds other ffv1 headers than seg_01.mkv", func(t *testing.T) []string {
			return []string{ffv1(t, "rice.mkv", headersSourceA, "-coder", "rice"), ffv1(t, "range.mkv", headersSourceB, "-coder", "range_def")}
		}},
		{"HEVC, another coding tree", "seg_02.mkv holds other hevc parameter sets than seg_01.mkv (its encoder's settings, which its container holds apart from its packets), and the keyframe of seg_01.mkv at 0.000000 s does not carry its own: the files of a directory must all hold the same, or each carry its own at every keyframe, VPS, SPS then PPS before the slices, their merge decoding a keyframe that does not with the sets of another file, or with none; remux each file with mkvmerge, which writes them before every keyframe that carries none, or encode the files again with one encoder and one set of options",
			func(t *testing.T) []string {
				return []string{x265(t, "ctu64.mkv", headersSourceA, "ctu=64"), x265(t, "ctu32.mkv", headersSourceB, "ctu=32")}
			}},
		{"HEVC, another coding tree, the first file repeating its own", "and the keyframe of seg_02.mkv at 0.000000 s does not carry its own", func(t *testing.T) []string {
			return []string{x265(t, "ctu32_repeated.mkv", headersSourceA, "ctu=32:repeat-headers=1"), x265(t, "ctu64_b.mkv", headersSourceB, "ctu=64")}
		}},
		{"HEVC, the second of three files repeating its own", "and the keyframe of seg_01.mkv at 0.000000 s does not carry its own", func(t *testing.T) []string {
			return []string{x265(t, "ctu64_1.mkv", headersSourceA, "ctu=64"), x265(t, "ctu32_2.mkv", headersSourceB, "ctu=32:repeat-headers=1"),
				x265(t, "ctu64_3.mkv", headersSourceB, "ctu=64")}
		}},
		{"MPEG-4 Part 2, another time increment resolution", "seg_02.mp4 holds other mpeg4 headers than seg_01.mp4", func(t *testing.T) []string {
			return []string{mpeg4(t, "60000.mp4", "60000/1001"), mpeg4(t, "19001.mp4", "19001/317")}
		}},
		{"H.264, a keyframe that is not an IDR picture", "and the keyframe of seg_02.mkv at 0.000000 s, as their merge gives it, does not carry its own", func(t *testing.T) []string {
			intraRefresh := []string{"-bf", "0", "-x264-params", "scenecut=0:intra-refresh=1"}
			whole := x264(t, "refresh.mkv", headersSourceB, append(intraRefresh, "-refs", "4")...)
			cut := filepath.Join(dir, "refresh_cut.mkv")
			concatCutEncode(t, ctx, "", "-ss", "0.5", "-i", whole, "-map", "0:V:0", "-c", "copy", cut)
			return []string{x264(t, "cavlc.mkv", headersSourceA, "-bf", "0", "-coder", "vlc", "-refs", "1"), cut}
		}},
		{"H.264, open GOPs at another CRF", "and the keyframe of seg_01.mkv at 0.500000 s, as their merge gives it, does not carry its own: the files of a directory must all hold the same, or each carry its own at every keyframe, SPS then PPS before the slices, their merge decoding a keyframe that does not with the sets of another file, or with none; encode the files again with one encoder and one set of options, or with an encoder that repeats them at every keyframe (libx264's repeat-headers=1)", func(t *testing.T) []string {
			return []string{x264(t, "open18.mkv", headersSourceA, append(openGOP(""), "-crf", "18")...), x264(t, "open28.mkv", headersSourceB, append(openGOP(""), "-crf", "28")...)}
		}},
		{"HEVC, the lengths of the NAL units on 2 bytes, each file repeating its parameter sets", "seg_02.mp4 gives the lengths of the NAL units of its packets on 2 bytes where seg_01.mp4 gives them on 4", func(t *testing.T) []string {
			return []string{x265(t, "lengths4.mp4", headersSourceA, "repeat-headers=1"),
				twoByteLengths(t, ctx, x265(t, "lengths2.mp4", headersSourceB, "repeat-headers=1"))}
		}},
		{"HEVC, each keyframe giving its PPS before its SPS", "and the keyframe of seg_02.mp4 at 0.000000 s carries SPS 0 after PPS 0, which refers to it: the files of a directory must all hold the same, or each carry its own at every keyframe, VPS, SPS then PPS " + encodeAgain, func(t *testing.T) []string {
			return ctu32Rewritten(t, "pps_first.mp4", func(units [][]byte) [][]byte {
				sps := slices.IndexFunc(units, func(unit []byte) bool { return unit[0]>>1 == hevcNALUnitSPS })
				units[sps], units[sps+1] = units[sps+1], units[sps]
				return units
			})
		}},
		{"HEVC, each keyframe giving its sets after its slices", "and the keyframe of seg_02.mp4 at 0.000000 s carries VPS 0 after its first slice: the files of a directory must all hold the same, or each carry its own at every keyframe, VPS, SPS then PPS before the slices, their merge decoding a keyframe that does not with the sets of another file, or with none; remux each file with mkvmerge", func(t *testing.T) []string {
			return ctu32Rewritten(t, "sets_last.mp4", setsLast)
		}},
		{"HEVC, each keyframe lacking its PPS", "and the keyframe of seg_02.mp4 at 0.000000 s carries parameter sets but not PPS 0, which its container holds: the files of a directory must all hold the same, or each carry its own at every keyframe, VPS, SPS then PPS " + encodeAgain, func(t *testing.T) []string {
			return ctu32Rewritten(t, "no_pps.mp4", func(units [][]byte) [][]byte {
				for _, unit := range units {
					if unit[0]>>1 == hevcNALUnitPPS {
						unit[0] = 38 << 1 // filler data
					}
				}
				return units
			})
		}},
		{"HEVC, a PPS that can not be read", "and the keyframe of seg_02.mp4 at 0.000000 s carries a PPS that can not be read (an id out of range)", func(t *testing.T) []string {
			return ctu32Rewritten(t, "odd_pps.mp4", func(units [][]byte) [][]byte {
				for _, unit := range units {
					if unit[0]>>1 == hevcNALUnitPPS {
						unit[2] = 1 // 7 zeros, then a 1: an id of 127 at least
					}
				}
				return units
			})
		}},
		{"H.264, every picture an IDR one, the first alone carrying its sets", "and the keyframe of seg_02.mp4 at 0.041667 s, as their merge gives it, does not carry its own: the files of a directory must all hold the same, or each carry its own at every keyframe, SPS then PPS " + encodeAgain, func(t *testing.T) []string {
			return []string{x264(t, "refs1.mp4", headersSourceA, "-refs", "1"),
				firstSetsAlone(t, ctx, x264(t, "idr.mp4", headersSourceB, "-g", "1", "-x264-params", "repeat-headers=1"), "idr_first.mp4", 24)}
		}},
		{"H.264, a first GOP of one picture, the first alone carrying its sets", "and the keyframe of seg_02.mp4 at 0.041667 s, as their merge gives it, does not carry its own", func(t *testing.T) []string {
			whole := x264(t, "gop1.mp4", headersSourceB, "-bf", "0", "-refs", "4", "-x264-params", "repeat-headers=1:scenecut=0", "-force_key_frames", "expr:eq(n,0)+eq(n,1)")
			return []string{x264(t, "refs1.mp4", headersSourceA, "-refs", "1"), firstSetsAlone(t, ctx, whole, "gop1_first.mp4", 3)}
		}},
		{"H.264, every picture an IDR one starting with a buffering period", "and the keyframe of seg_02.mkv at 0.042000 s, as their merge gives it, does not carry its own", func(t *testing.T) []string {
			return []string{x264(t, "refs1.mkv", headersSourceA, "-refs", "1"),
				x264(t, "periods.mkv", headersSourceB, "-g", "1", "-x264-params", "nal-hrd=vbr:bitrate=1500:vbv-maxrate=1500:vbv-bufsize=1500")}
		}},
		{"H.264, the sets of the second IDR picture at the end of the packet before it", "and the keyframe of seg_02.mp4 at 0.500000 s, as their merge gives it, does not carry its own", func(t *testing.T) []string {
			return []string{x264(t, "refs1.mp4", headersSourceA, "-refs", "1"), setsBefore(t, "sets_before.mp4")}
		}},
		{"H.264, a first file starting between two keyframes, the packet before the second one ending with sets", "and the keyframe of seg_01.mkv at 0.500000 s, as their merge gives it, does not carry its own", func(t *testing.T) []string {
			cut := filepath.Join(dir, "sets_before_cut.mkv")
			concatCutEncode(t, ctx, "copy", "-i", setsBefore(t, "sets_before_whole.mp4"), "-c", "copy", "-copyinkf", "-bsf:v", `noise=drop=lt(n\,7)`, cut)
			return []string{cut, x264(t, "refs1r.mkv", headersSourceA, "-refs", "1", "-x264-params", "repeat-headers=1")}
		}},

		{"FFV1, the same settings", "", func(t *testing.T) []string {
			return []string{ffv1(t, "same1.mkv", headersSourceA, "-slices", "4"), ffv1(t, "same2.mkv", headersSourceB, "-slices", "4")}
		}},
		{"HEVC, another CRF", "", func(t *testing.T) []string {
			return []string{x265(t, "crf20.mkv", headersSourceA, "crf=20"), x265(t, "crf28.mkv", headersSourceB, "crf=28")}
		}},
		{"HEVC, another coding tree, each repeating its own", "", func(t *testing.T) []string {
			return []string{x265(t, "repeat64.mkv", headersSourceA, "ctu=64:repeat-headers=1"), x265(t, "repeat32.mkv", headersSourceB, "ctu=32:repeat-headers=1")}
		}},
		{"HEVC, another coding tree, each remuxed by mkvmerge", "", func(t *testing.T) []string {
			files := []string{x265(t, "merge64.mkv", headersSourceA, "ctu=64"), x265(t, "merge32.mkv", headersSourceB, "ctu=32")}
			for i, file := range files {
				files[i] = remuxedByMKVMerge(t, ctx, file)
			}
			return files
		}},
		{"HEVC, sets after the slices, remuxed by mkvmerge", "", func(t *testing.T) []string {
			files := ctu32Rewritten(t, "sets_last.mp4", setsLast)
			for i, file := range files {
				files[i] = remuxedByMKVMerge(t, ctx, file)
			}
			return files
		}},
		{"HEVC, scenes at other QPs, each repeating its own", "", func(t *testing.T) []string {
			return []string{hevcScenes(t, ctx, dir, "scenes1.mkv", headersSourceA, 24, 32), hevcScenes(t, ctx, dir, "scenes2.mkv", headersSourceB, 34, 27)}
		}},
		{"HEVC, another coding tree, each repeating its own, their covers listed before their videos", "", func(t *testing.T) (files []string) {
			for i, source := range []string{headersSourceA, headersSourceB} {
				files = append(files, filepath.Join(dir, fmt.Sprintf("cover%d.mp4", i)))
				coverFirstMP4(t, ctx, x265(t, fmt.Sprintf("nocover%d.mp4", i), source, fmt.Sprintf("repeat-headers=1:ctu=%d", 64>>i)), files[i])
			}
			return
		}},
		{"H.264, open GOPs at another CRF, each repeating its own", "", func(t *testing.T) []string {
			return []string{x264(t, "openr18.mkv", headersSourceA, append(openGOP(":repeat-headers=1"), "-crf", "18")...),
				x264(t, "openr28.mkv", headersSourceB, append(openGOP(":repeat-headers=1"), "-crf", "28")...)}
		}},
		{"H.264, other settings", "", func(t *testing.T) []string {
			return []string{x264(t, "h264_a.mkv", headersSourceA, "-coder", "vlc", "-refs", "1"), x264(t, "h264_b.mkv", headersSourceB, "-coder", "ac", "-refs", "4")}
		}},
		{"H.264, GOPs whose first keyframe alone carries its sets", "", func(t *testing.T) []string {
			return []string{x264(t, "refs1.mp4", headersSourceA, "-refs", "1"),
				firstSetsAlone(t, ctx, x264(t, "refs4.mp4", headersSourceB, "-refs", "4", "-x264-params", "repeat-headers=1"), "gops_first.mp4", 2)}
		}},
		{"H.264, each IDR picture carrying its SPS alone", "", func(t *testing.T) []string {
			return []string{x264(t, "refs1.mp4", headersSourceA, "-refs", "1"),
				rewriteKeyframes(t, ctx, x264(t, "refs4.mp4", headersSourceB, "-refs", "4", "-x264-params", "repeat-headers=1"), "sps_alone.mp4", func(units [][]byte) [][]byte {
					for _, unit := range units {
						if unit[0]&0x1f == 8 { // the PPS
							unit[0] = h264NALUnitFiller
						}
					}
					return units
				})}
		}},
		{"H.264, a last keyframe followed by an end of sequence, each repeating its own", "", func(t *testing.T) []string {
			raw := headersClip(t, ctx, dir, "sequence.h264", headersSourceB, "libx264", "-g", "1", "-x264-params", "repeat-headers=1")
			data, err := os.ReadFile(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(raw, append(data, 0, 0, 0, 1, 10), 0o600); err != nil {
				t.Fatal(err)
			}
			sequence := filepath.Join(dir, "sequence.mkv")
			concatCutEncode(t, ctx, "copy", "-framerate", "24", "-i", raw, "-c", "copy", sequence)
			return []string{x264(t, "refs1.mkv", headersSourceA, "-refs", "1"), sequence}
		}},
		{"AV1, another encoder", "", func(t *testing.T) []string {
			return []string{headersClip(t, ctx, dir, "svt.mkv", headersSourceA, "libsvtav1", "-preset", "10"),
				headersClip(t, ctx, dir, "aom.mkv", headersSourceB, "libaom-av1", "-cpu-used", "8", "-crf", "30")}
		}},
		{"MPEG-2, another matrix", "", func(t *testing.T) []string {
			return []string{headersClip(t, ctx, dir, "mpeg2_a.mkv", headersSourceA, "mpeg2video", "-q:v", "4"),
				headersClip(t, ctx, dir, "mpeg2_b.mkv", headersSourceB, "mpeg2video", "-q:v", "4", "-intra_matrix", "8"+strings.Repeat(",20", 63))}
		}},
		{"ProRes, another profile", "", func(t *testing.T) []string {
			return []string{prores(t, "hq.mkv", headersSourceA, "3"), prores(t, "lt.mkv", headersSourceB, "1")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := tc.files(t)
			if tc.refusal != "" {
				concatRefused(t, concatDir(t, files...), tc.refusal)
				return
			}
			output, log, err := concatRun(t, concatDir(t, files...))
			if err != nil {
				t.Fatalf("expected the files merged, got %s\n%s", err, log)
			}
			var want []string
			for _, file := range files {
				want = append(want, frameSums(t, ctx, file)...)
			}
			if got := frameSums(t, ctx, output); len(want) != 48 || !slices.Equal(got, want) {
				t.Errorf("expected the %d frames of the files in their order, got %d frames, not all theirs", len(want), len(got))
			}
			onFrameGrid(t, ctx, output, 48)
			for _, seek := range []int{12, 24, 36} { // the keyframes, 24 frames a second
				if got := frameSums(t, ctx, output, "-ss", strconv.FormatFloat(float64(seek)/24, 'f', -1, 64)); !slices.Equal(got, want[seek:]) {
					t.Errorf("seeking to frame %d: expected the %d frames after it, got %d frames, not all theirs", seek, len(want)-seek, len(got))
				}
			}
		})
	}
}

// onFrameGrid fails the test unless the video of a file holds as many packets as frames is, each a
// frame of 24 a second after the one before it, in presentation order, to Matroska's millisecond.
func onFrameGrid(t *testing.T, ctx context.Context, path string, frames int) {
	t.Helper()
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "packet=pts_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("failed to list the packets of %s: %s", path, err)
	}
	var times []float64
	for line := range strings.Lines(string(list)) {
		seconds, err := strconv.ParseFloat(strings.TrimRight(strings.TrimSpace(line), ","), 64)
		if err != nil {
			t.Fatalf("%q: %s", line, err)
		}
		times = append(times, seconds)
	}
	slices.Sort(times)
	if len(times) != frames {
		t.Errorf("expected %d packets, got %d", frames, len(times))
	}
	for i, seconds := range times {
		if want := times[0] + float64(i)/24; math.Abs(seconds-want) > 0.0011 {
			t.Errorf("expected frame %d at %.3f s, got %.3f s", i, want, seconds)
		}
	}
}

// TestConcatReorderedPictures runs concat for real on files that declare another number of
// reordered pictures (has_b_frames), a file with B-frames after one without above all: Matroska
// holds no decoding timestamps, and the concat demuxer gives those of a file's first packets for
// what the first file declares, too late for the pictures that follow. Every picture of every merge
// must come once, in order and on its time (see concatOnTheGrid): several share one timestamp
// unless the decode timestamps of the merge are put back (see ffmpeg.Concat), and 16 frames back
// are not enough for the VVC files, whose keyframes are decoded before the 23 pictures shown before
// them.
func TestConcatReorderedPictures(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	x264 := func(t *testing.T, name, source string, options ...string) string {
		return headersClip(t, ctx, dir, name, source, "libx264", append([]string{"-g", "24"}, options...)...)
	}
	x265 := func(t *testing.T, name, source, params string) string {
		return headersClip(t, ctx, dir, name, source, "libx265", x265Headers("repeat-headers=1:"+params)...)
	}
	none := func(t *testing.T) string { return x264(t, "none.mkv", headersSourceB, "-bf", "0") }
	one := func(t *testing.T) string {
		return x264(t, "one.mkv", headersSourceB, "-bf", "3", "-x264-params", "b-pyramid=none")
	}
	two := func(t *testing.T) string { return x264(t, "two.mkv", headersSourceA, "-bf", "3") }
	copied := func(t *testing.T, files ...string) []string { // into MP4, which holds the decoding timestamps
		for i, file := range files {
			files[i] = strings.TrimSuffix(file, ".mkv") + ".mp4"
			concatCutEncode(t, ctx, "copy", "-i", file, "-map", "0:V:0", "-c", "copy", files[i])
		}
		return files
	}
	hevc := func(t *testing.T) []string {
		return []string{x265(t, "hevc_none.mkv", headersSourceB, "bframes=0"), x265(t, "hevc_two.mkv", headersSourceA, "bframes=4")}
	}
	mpeg2 := func(t *testing.T, name, source, bFrames string) string {
		return headersClip(t, ctx, dir, name, source, "mpeg2video", "-q:v", "4", "-g", "24", "-bf", bFrames)
	}
	// 3 s of open GOPs, every keyframe but the first one decoded before pictures shown before it
	long := strings.Replace(headersSourceA, "duration=1", "duration=3", 1)
	open := func(t *testing.T) string {
		return x264(t, "open.mkv", long, "-bf", "3", "-x264-params", "open-gop=1:scenecut=0:repeat-headers=1:b-pyramid=none")
	}
	for _, tc := range []struct {
		name  string
		files func(t *testing.T) []string
		whole func(t *testing.T) string // what the files after the first were cut from, whole files otherwise
	}{
		{"H.264, none then two", func(t *testing.T) []string { return []string{none(t), two(t)} }, nil},
		{"H.264, none, none, then two", func(t *testing.T) []string { return []string{none(t), none(t), two(t)} }, nil},
		{"HEVC, none then two", hevc, nil},
		{"H.264, one frame, then two", func(t *testing.T) []string {
			return []string{x264(t, "first.mkv", headersSourceB, "-bf", "0", "-frames:v", "1"), two(t)}
		}, nil},
		{"H.264, none then 16 B-frames of open GOPs", func(t *testing.T) []string {
			return []string{none(t), x264(t, "sixteen.mkv", long, "-bf", "16", "-x264-params", "open-gop=1:scenecut=0:b-adapt=0:repeat-headers=1")}
		}, nil},
		{"H.264, none then the segments of open GOPs", func(t *testing.T) []string {
			files := []string{none(t)}
			concatCutEncode(t, ctx, "copy", "-i", open(t), "-map", "0:v:0", "-c", "copy", "-f", "segment", "-segment_time", "0.9", filepath.Join(dir, "open_%d.mkv"))
			for i := range 3 {
				files = append(files, filepath.Join(dir, fmt.Sprintf("open_%d.mkv", i)))
			}
			return files
		}, open},
		{"MPEG-2, none then two", func(t *testing.T) []string {
			return []string{mpeg2(t, "mpeg2_none.mkv", headersSourceB, "0"), mpeg2(t, "mpeg2_two.mkv", headersSourceA, "2")}
		}, nil},
		{"VVC, 23 pictures before a keyframe", func(t *testing.T) []string {
			var files []string
			for i, source := range []string{headersSourceA, headersSourceB} {
				files = append(files, headersClip(t, ctx, dir, fmt.Sprintf("vvc%d.mkv", i), source, "libvvenc", "-pix_fmt", "yuv420p10le",
					"-preset", "faster", "-qp", "32", "-period", "1", "-bsf:v", "dump_extra=freq=k"))
			}
			return files
		}, nil},
		{"H.264, two then none", func(t *testing.T) []string { return []string{two(t), none(t)} }, nil},
		{"H.264, none then one", func(t *testing.T) []string { return []string{none(t), one(t)} }, nil},
		{"H.264, one then two", func(t *testing.T) []string { return []string{one(t), two(t)} }, nil},
		{"H.264, none then two, copied into MP4", func(t *testing.T) []string { return copied(t, none(t), two(t)) }, nil},
		{"HEVC, none then two, copied into MP4", func(t *testing.T) []string { return copied(t, hevc(t)...) }, nil},
		{"H.264, one set of options", func(t *testing.T) []string {
			return []string{x264(t, "frame.mkv", headersSourceA, "-frames:v", "1"), x264(t, "still.mkv", "color=c=gray:size=320x192:rate=24/1:duration=1"),
				x264(t, "noise.mkv", headersSourceA+",noise=alls=60:allf=t"), two(t)}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := tc.files(t)
			output, log, err := concatRun(t, concatDir(t, files...))
			if err != nil {
				t.Fatalf("expected the files merged, got %s\n%s", err, log)
			}
			if tc.whole != nil {
				files = []string{files[0], tc.whole(t)}
			}
			var pictures []string
			for _, file := range files {
				pictures = append(pictures, frameSums(t, ctx, file)...)
			}
			concatOnTheGrid(t, ctx, output, "24/1", pictures)
		})
	}
}

// TestCodecHeadersRefusalDiffer: what codecHeadersRefusal tells of the files it lets through, which
// has encode decode the merge of the segments in software: nothing of files holding the same
// headers, H.264 or AV1, that they differ of H.264 and HEVC files carrying their own parameter sets,
// HEVC ones whose scenes do not hold the same among them, and of AV1 and MPEG-2 ones, whose keyframes
// carry everything.
func TestCodecHeadersRefusalDiffer(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	clip := func(t *testing.T, name, source, encoder string, options ...string) string {
		return headersClip(t, ctx, dir, name, source, encoder, options...)
	}
	svt := []string{"-preset", "10"}
	for _, tc := range []struct {
		name   string
		codec  ffmpeg.CodecName
		files  func(t *testing.T) []string
		differ bool
	}{
		{"H.264, the same", ffmpeg.CodecVideoAVC, func(t *testing.T) []string {
			return []string{clip(t, "a.mkv", headersSourceA, "libx264"), clip(t, "b.mkv", headersSourceB, "libx264")}
		}, false},
		{"H.264, other reference frames", ffmpeg.CodecVideoAVC, func(t *testing.T) []string {
			return []string{clip(t, "a.mkv", headersSourceA, "libx264"), clip(t, "refs.mkv", headersSourceB, "libx264", "-refs", "8")}
		}, true},
		{"HEVC, scenes at other QPs, each repeating its own", ffmpeg.CodecVideoHEVC, func(t *testing.T) []string {
			return []string{hevcScenes(t, ctx, dir, "scenes_a.mkv", headersSourceA, 24, 32), hevcScenes(t, ctx, dir, "scenes_b.mkv", headersSourceB, 34, 27)}
		}, true},
		{"AV1, the same", ffmpeg.CodecVideoAV1, func(t *testing.T) []string {
			return []string{clip(t, "svt_a.mkv", headersSourceA, "libsvtav1", svt...), clip(t, "svt_b.mkv", headersSourceB, "libsvtav1", svt...)}
		}, false},
		{"AV1, another encoder", ffmpeg.CodecVideoAV1, func(t *testing.T) []string {
			return []string{clip(t, "svt_a.mkv", headersSourceA, "libsvtav1", svt...), clip(t, "aom.mkv", headersSourceB, "libaom-av1", "-cpu-used", "8", "-crf", "30")}
		}, true},
		{"MPEG-2, another matrix", ffmpeg.CodecVideoMPEG2, func(t *testing.T) []string {
			return []string{clip(t, "mpeg2_a.mkv", headersSourceA, "mpeg2video"), clip(t, "mpeg2_b.mkv", headersSourceB, "mpeg2video", "-intra_matrix", "8"+strings.Repeat(",20", 63))}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if differ, err := codecHeadersRefusal(ctx, tc.files(t), tc.codec, "segment", "the merge", false); err != nil || differ != tc.differ {
				t.Errorf("expected the files let through, their headers said to differ: %t, got %t, %v", tc.differ, differ, err)
			}
		})
	}
}

// TestCodecHeadersRefusalCancelled: a run cancelled while the headers are read returns the
// cancellation, not a file whose headers can not be read; a file that is none is said so.
func TestCodecHeadersRefusalCancelled(t *testing.T) {
	missing := []string{filepath.Join(t.TempDir(), "a.mkv"), "b.mkv"}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := codecHeadersRefusal(ctx, missing, "ffv1", "file", "their merge", false); err == nil ||
		!strings.Contains(err.Error(), "failed to read the codec headers of a.mkv") {
		t.Errorf("expected the file that can not be read named, got %v", err)
	}
	cancel()
	if _, err := codecHeadersRefusal(ctx, missing, "ffv1", "file", "their merge", false); !errors.Is(err, context.Canceled) ||
		strings.Contains(err.Error(), "failed to read") {
		t.Errorf("expected the cancellation, got %v", err)
	}
}

// TestEncodePreSplitCodecHeaders runs encode for real (libx265 but in one case, --debug, scratch
// cache and temporary directories) on directories of three segments of 24 frames whose second one
// was encoded with other settings. HEVC with another coding tree is refused before the frames are
// counted and anything is encoded, nothing left, where the run completed with a fidelity harmonic
// mean near 2 computed against a wrong reference and written into the output (seen so with the
// comparison removed). H.264 with other settings completes, the merge of the segments holding their
// pictures, and so do RGB FFV1 segments of another coder, whose masters that merge takes (seen
// refused with the comparison made for every directory): both with a fidelity harmonic mean at the
// gate. H.264 with one reference frame then eight completes with hevc_nvenc too, where it encodes:
// the merge of the segments is decoded in software and said so, the segments and their encodes by
// NVDEC (with NVDEC for the merge, its frame count fails, "No decoder surfaces left").
func TestEncodePreSplitCodecHeaders(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	source := headersClip(t, ctx, t.TempDir(), "source.mkv", "testsrc2=size=320x192:rate=24/1:duration=3", "ffv1")
	x264 := []string{"-crf", "18"}
	rgb := []string{"-level", "3", "-pix_fmt", "gbrp", "-vf", "scale=in_color_matrix=bt709,setparams=color_primaries=bt709:color_trc=bt709"}
	for _, tc := range []struct {
		name    string
		encoder string
		options []string
		odd     []string // the second segment's, added
		refusal string
		nvenc   bool // encoded with hevc_nvenc, the segments decoded by NVDEC, instead of libx265
	}{
		{"HEVC, another coding tree", "libx265", x265Headers("ctu=64"), x265Headers("ctu=32"),
			"segment seg_02.mkv holds other hevc parameter sets than seg_01.mkv", false},
		{"H.264, other settings", "libx264", x264, []string{"-coder", "vlc", "-refs", "1"}, "", false},
		{"H.264, more reference frames, hevc_nvenc", "libx264", []string{"-refs", "1", "-bf", "0"}, []string{"-refs", "8", "-bf", "3"}, "", true},
		{"RGB FFV1, another coder", "ffv1", rgb, []string{"-coder", "range_def"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, work := t.TempDir(), t.TempDir()
			for i, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
				options := append([]string{"-ss", []string{"0", "1", "2"}[i], "-i", source, "-t", "1", "-c:v", tc.encoder}, tc.options...)
				if i == 1 {
					options = append(options, tc.odd...)
				}
				concatCutEncode(t, ctx, tc.encoder, append(options, filepath.Join(dir, name))...)
			}
			encoder := ffmpeg.HEVCEncoderLibx265
			if tc.nvenc {
				encoder = ffmpeg.HEVCEncoderNVEnc
				needsEncoder(t, ctx, encoder, source)
			}
			output := filepath.Join(work, "output.mkv")
			log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(encoder),
				"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+tmpDirFlagName, work, "--"+originalFileFlagName, source, dir, output)
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("expected the encode to complete, got %s\n%s", err, log)
				}
				stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
				if err != nil {
					t.Fatal(err)
				}
				hmean := stats.VideoTrack().Tags["SPTENC_VMAF_RESULT_HMEAN"]
				if !strings.HasPrefix(hmean, "9") {
					t.Errorf("expected a fidelity harmonic mean at the gate of 93, got %q\n%s", hmean, log)
				}
				said := strings.Count(log, "\tThe segments hold different codec headers: their merge, the reference of the final VMAF, will be decoded in software, not with ")
				if !tc.nvenc {
					if said != 0 {
						t.Errorf("expected nothing said of a decoder, the run having none, got\n%s", log)
					}
					return
				}
				if said != 1 {
					t.Errorf("expected the merge said decoded in software once, got it %d times in:\n%s", said, log)
				}
				var segments, merge int // the commands decoding each
				for line := range strings.Lines(log) {
					switch cuda := strings.Count(line, "-hwaccel cuda"); {
					case !strings.Contains(line, "Count frames with:") && !strings.Contains(line, "Compute VMAF with:"):
					case strings.Contains(line, string(filepath.Separator)+"source_segments_merged.mkv"):
						merge++
						want := 0
						if strings.Contains(line, "Compute VMAF with:") { // the merge of the encodes
							want = 1
						}
						if cuda != want {
							t.Errorf("expected the merge of the segments decoded in software, %d inputs by NVDEC, got %d in: %s", want, cuda, line)
						}
					case strings.Contains(line, string(filepath.Separator)+"seg_0"):
						segments++
						if cuda != strings.Count(line, " -i ") {
							t.Errorf("expected the segments and their encodes decoded by NVDEC in: %s", line)
						}
					}
				}
				if merge != 2 || segments < 6 {
					t.Errorf("expected the merge counted and scored, and the segments, got %d and %d commands in:\n%s", merge, segments, log)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected the directory refused, the run completed\n%s", log)
			}
			if !strings.Contains(log, tc.refusal) {
				t.Errorf("expected %q in:\n%s", tc.refusal, log)
			}
			for _, step := range []string{"Counting the frames of the segments", "Encode with", "Finding optimal QP", "Temporary directory left for inspection"} {
				if strings.Contains(log, step) {
					t.Errorf("expected the directory refused before anything was written or encoded, got %q in:\n%s", step, log)
				}
			}
			if left, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(left) != 0 {
				t.Errorf("expected no temporary directory left, got %v (%v)", left, globErr)
			}
			if _, statErr := os.Stat(output); statErr == nil {
				t.Error("expected no output")
			}
		})
	}
}
