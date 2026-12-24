package main

import (
	"context"
	"encoding/binary"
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
)

// mp4Boxes returns the offset and size of each box of data, read as a sequence of ISO BMFF boxes
// (the same as ffmpeg/cover_test.go's: the helpers of a package's tests are not importable).
func mp4Boxes(t *testing.T, data []byte) (boxes [][2]int) {
	t.Helper()
	for offset := 0; offset < len(data); {
		if offset+8 > len(data) {
			t.Fatalf("truncated box at %d", offset)
		}
		size := int(binary.BigEndian.Uint32(data[offset:]))
		switch size {
		case 0: // to the end of its parent
			size = len(data) - offset
		case 1: // a 64-bit size after the type
			if offset+16 > len(data) {
				t.Fatalf("truncated box at %d", offset)
			}
			size = int(binary.BigEndian.Uint64(data[offset+8:]))
		}
		if size < 8 || offset+size > len(data) {
			t.Fatalf("box of %d bytes at %d in %d bytes", size, offset, len(data))
		}
		boxes = append(boxes, [2]int{offset, size})
		offset += size
	}
	return
}

// coverFirstMP4 writes to dst, an MP4 file, the streams of src and a PNG cover as its attached
// picture, the cover listed before the video (see udtaFirstMP4).
func coverFirstMP4(t *testing.T, ctx context.Context, src, dst string) {
	t.Helper()
	dir := t.TempDir()
	cover, coverLast := filepath.Join(dir, "cover.png"), filepath.Join(dir, "coverlast.mp4")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=c=red:size=16x16", "-frames:v", "1", cover},
		{"-i", src, "-i", cover, "-map", "0", "-map", "1", "-c", "copy", "-disposition:v:1", "attached_pic", coverLast},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	udtaFirstMP4(t, ctx, coverLast, dst)
}

// udtaFirstMP4 writes to dst the MP4 file src, its covers in its udta box, with that box moved to
// the front of its moov box: ffprobe then lists its covers before its video. The moov box keeps its
// size, so no offset into the file changes. It fails the test unless ffprobe lists an attached
// picture first in dst.
func udtaFirstMP4(t *testing.T, ctx context.Context, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, box := range mp4Boxes(t, data) {
		if string(data[box[0]+4:box[0]+8]) != "moov" {
			continue
		}
		body := data[box[0]+8 : box[0]+box[1]]
		var udta, others []byte
		for _, child := range mp4Boxes(t, body) {
			if bytes := body[child[0] : child[0]+child[1]]; string(bytes[4:8]) == "udta" {
				udta = append(udta, bytes...)
			} else {
				others = append(others, bytes...)
			}
		}
		copy(body, append(udta, others...))
	}
	if err = os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: dst})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", dst, err)
	}
	if first := stats.VideoTrack(); first == nil || first.Disposition.AttachedPic != 1 {
		t.Fatalf("expected an attached picture listed first in %s, got %+v", dst, first)
	}
}

// TestRemuxRefusesACoverAlone runs the remux command for real with a new video file holding audio
// and a cover and no video: it is refused before anything is written, naming the cover. The remux
// maps the video streams that are not attached pictures, and such a file failed inside ffmpeg,
// after the probes, on a message naming neither (Failed to set value '1:V' for option 'map').
func TestRemuxRefusesACoverAlone(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.png")
	coverAlone := filepath.Join(dir, "coveralone.mka")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=c=red:size=16x16", "-frames:v", "1", cover},
		{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5", "-c:a", "flac", "-attach", cover,
			"-metadata:s:t", "mimetype=image/png", "-metadata:s:t", "filename=cover.png", coverAlone},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	output := filepath.Join(t.TempDir(), "output.mkv")
	log, err := runSptenc(t, nil, "remux", original, coverAlone, output)
	if err == nil {
		t.Fatalf("expected the new video file refused, the run completed\n%s", log)
	}
	if want := "new video file has no video stream but an attached picture (a cover)"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
		t.Errorf("expected no output file, got %v", statErr)
	}
}

// TestConcatOriginalCoverFirst runs the concat command for real with --original-file an MP4 file
// whose cover ffprobe lists before its video: the files are compared with the video's frame rate,
// 24 fps, and merged. With the first video stream, the cover's 90000/1 was read as the original's
// rate and every file was refused for it.
func TestConcatOriginalCoverFirst(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	source := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	original := filepath.Join(t.TempDir(), "original.mp4")
	coverFirstMP4(t, ctx, source, original)
	outputPath, log, err := concatRun(t, testCutSegments(t, ctx, source, everyFrame), "--"+originalFileFlagName, original)
	if err != nil {
		t.Fatalf("expected the files merged, got %v\n%s", err, log)
	}
	if _, statErr := os.Stat(outputPath); statErr != nil {
		t.Errorf("expected the output written: %s", statErr)
	}
}

// TestEncodePreSplitOriginalCoverFirst runs encode for real on a pre-split directory whose
// --original-file is an MP4 file listing its cover before its video: the original's frame rate is
// its video's, the segments' own, so nothing says the two differ, and the output holds the
// encoded video alone, its colours the encode's. With the first video stream, the cover's
// 90000/1 was read as the original's rate (--debug: "the original file is at 90000/1 fps, the
// segments at 24/1 fps").
func TestEncodePreSplitOriginalCoverFirst(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	source := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	original := filepath.Join(t.TempDir(), "original.mp4")
	coverFirstMP4(t, ctx, source, original)
	log, work, err := runPreSplit(t, original, testCutSegments(t, ctx, source, everyFrame))
	if err != nil {
		t.Fatalf("expected the run to complete, got %v\n%s", err, log)
	}
	if strings.Contains(log, "the original file is at") {
		t.Errorf("expected the original's frame rate taken as the segments', got:\n%s", log)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: filepath.Join(work, "output.mkv")})
	if err != nil {
		t.Fatalf("failed to probe the output: %s", err)
	}
	var videos, covers []string
	for _, stream := range stats.Streams {
		if stream.CodecType != "video" {
			continue
		}
		if stream.Disposition.AttachedPic == 0 {
			videos = append(videos, string(stream.CodecName)+" "+stream.ColorRange)
		} else {
			covers = append(covers, string(stream.CodecName)+" "+stream.Tags["filename"]+" "+stream.Tags["mimetype"])
		}
	}
	if len(videos) != 1 || videos[0] != "hevc tv" {
		t.Errorf("expected the output to hold the encoded video alone, limited range, got %q", videos)
	}
	// the original's cover, attached again after the remux (see addOriginalCovers)
	if len(covers) != 1 || covers[0] != "png cover.png image/png" {
		t.Errorf("expected the original's cover attached to the output, got %q", covers)
	}
}

// coverFirstSource returns the clip of cutsClip given, its cuts known to brightnessScorer, as an MP4
// file holding its video alone (plain) and as the same file with a cover listed before its video
// (coverFirst, see coverFirstMP4): the video ffmpeg's 0:v:0 maps in coverFirst is the cover.
func coverFirstSource(t *testing.T, ctx context.Context, clip string) (plain, coverFirst string) {
	t.Helper()
	dir := t.TempDir()
	plain, coverFirst = filepath.Join(dir, "plain.mp4"), filepath.Join(dir, "coverfirst.mp4")
	// encoded again, losslessly, at the rate cutsClip writes: copied from Matroska's millisecond
	// timestamps, the MP4 file declares an average rate of 40000/1667, which sptenc refuses
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip,
		"-map", "0:v:0", "-c:v", "ffv1", "-r", "24", plain).CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", plain, err, output)
	}
	coverFirstMP4(t, ctx, plain, coverFirst)
	return
}

// videoPackets returns the timestamps, size and flags of every packet of the first video stream of
// path that is not a cover, with the number of such video streams and of every video stream.
func videoPackets(t *testing.T, path string) (packets string, videos, covers int) {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			if stream.Disposition.AttachedPic == 0 {
				videos++
			} else {
				covers++
			}
		}
	}
	return strings.Join(probeLines(t, path, "-select_streams", "V:0", "-show_entries", "packet=pts,dts,duration,size,flags",
		"-of", "compact=p=0"), "\n"), videos, covers
}

// TestSourceCoverFirstSplit runs split --list-scenes and master for real on a source whose cover
// ffmpeg lists before its video, the network replaced by brightnessScorer: both read its video, as
// they read the same file without the cover, the scenes listed and the master's packets the same.
// With the first video stream probed and mapped (0:v:0), every command refused such a source as of
// a variable frame rate, the cover declaring 90000/1 fps and no average.
func TestSourceCoverFirstSplit(t *testing.T) {
	const n = 40
	clip := cutsClip(t, n, map[int]byte{12: 255, 27: 200})
	plain, coverFirst := coverFirstSource(t, t.Context(), clip)
	scenes := func(source string) string {
		t.Helper()
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", "--"+listScenesFlagName, source)
		if err != nil {
			t.Fatalf("split --%s %s: %s\n%s", listScenesFlagName, filepath.Base(source), err, log)
		}
		var list []string
		for line := range strings.SplitSeq(log, "\n") {
			if strings.HasPrefix(line, "│") || strings.Contains(line, " boundar") {
				list = append(list, line)
			}
		}
		return strings.Join(list, "\n")
	}
	want := scenes(plain)
	if !strings.Contains(want, "3 scenes, 2 boundaries") {
		t.Fatalf("expected 3 scenes in the source without its cover, got:\n%s", want)
	}
	if got := scenes(coverFirst); got != want {
		t.Errorf("the scenes of the source with its cover first:\n%s\nwant those of the source without it:\n%s", got, want)
	}
	master := func(source string) string {
		t.Helper()
		output := filepath.Join(t.TempDir(), "master.mkv")
		if log, err := runSptenc(t, nil, "master", source, output); err != nil {
			t.Fatalf("master %s: %s\n%s", filepath.Base(source), err, log)
		}
		packets, videos, covers := videoPackets(t, output)
		if videos != 1 || covers != 0 {
			t.Fatalf("expected the master of %s to hold one video stream and no cover, got %d and %d", filepath.Base(source), videos, covers)
		}
		return packets
	}
	if got, want := master(coverFirst), master(plain); got != want {
		t.Errorf("the master of the source with its cover first differs from the one without it")
	}
}

// TestSourceCoverFirstEncode runs encode for real with libx265 on a source whose cover ffmpeg lists
// before its video, the network replaced by brightnessScorer: the output holds the source's video,
// its frames on the source's video timestamps to the millisecond, and its packets are those of the
// encode of the same file without the cover; the cover is attached to it again
// (addOriginalCovers). With 0:v:0, encode refused it as of a variable frame rate.
func TestSourceCoverFirstEncode(t *testing.T) {
	const n = 40
	clip := cutsClip(t, n, map[int]byte{12: 255, 27: 200})
	encodeTools(t)
	plain, coverFirst := coverFirstSource(t, t.Context(), clip)
	output, _ := encodeClip(t, coverFirst)
	got, videos, covers := videoPackets(t, output)
	// the source's video, and its cover attached again after the remux (see addOriginalCovers)
	if videos != 1 || covers != 1 {
		t.Fatalf("expected the output to hold one video stream and the source's cover, got %d and %d", videos, covers)
	}
	// to the millisecond: the output is Matroska, the source an MP4 file holding exact timestamps
	milliseconds := func(path string) []int64 {
		t.Helper()
		var values []int64
		for _, line := range probeLines(t, path, "-select_streams", "V:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0") {
			seconds, err := strconv.ParseFloat(line, 64)
			if err != nil {
				t.Fatalf("unreadable timestamp %q in %s", line, path)
			}
			values = append(values, int64(math.Round(seconds*1000)))
		}
		slices.Sort(values)
		return values
	}
	if gotTimestamps, wantTimestamps := milliseconds(output), milliseconds(plain); len(wantTimestamps) != n || !slices.Equal(gotTimestamps, wantTimestamps) {
		t.Errorf("expected the %d video timestamps of the source, in ms, got:\n%v\nwant:\n%v", n, gotTimestamps, wantTimestamps)
	}
	plainOutput, _ := encodeClip(t, plain)
	if want, _, _ := videoPackets(t, plainOutput); got != want {
		t.Errorf("the video of the encode of the source with its cover first differs from the one without it")
	}
}

// TestSourceCoverFirstVMAF runs vmaf for real with a file whose cover ffmpeg lists before its
// video as the reference, then as the distorted file: the report is figure for figure the one of
// the same file without the cover. With 0:v:0, vmaf refused it as of a variable frame rate, the one
// frame of the cover counted.
func TestSourceCoverFirstVMAF(t *testing.T) {
	clip := cutsClip(t, 40, map[int]byte{12: 255, 27: 200})
	encodeTools(t)
	ctx := t.Context()
	plain, coverFirst := coverFirstSource(t, ctx, clip)
	lossy := filepath.Join(t.TempDir(), "lossy.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip,
		"-c:v", "mpeg4", "-q:v", "8", lossy).CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", lossy, err, output)
	}
	report := func(reference, distorted string) string {
		t.Helper()
		log, err := runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), reference, distorted)
		if err != nil {
			t.Fatalf("vmaf %s %s: %s\n%s", filepath.Base(reference), filepath.Base(distorted), err, log)
		}
		_, figures, found := strings.Cut(log, "\nFidelity:\n")
		if !found {
			t.Fatalf("no report in:\n%s", log)
		}
		figures, _, _ = strings.Cut(figures, "\nComplete VMAF computation took")
		return figures
	}
	for _, tc := range []struct {
		name                 string
		reference, distorted string
		plainReference       string
		plainDistorted       string
	}{
		{"the reference", coverFirst, lossy, plain, lossy},
		{"the distorted file", lossy, coverFirst, lossy, plain},
	} {
		want := report(tc.plainReference, tc.plainDistorted)
		if got := report(tc.reference, tc.distorted); got != want {
			t.Errorf("%s with its cover first: the report\n%s\nwant the one without it:\n%s", tc.name, got, want)
		}
	}
}

// coverFirstSegments returns the three segments in dir, seg_01.mkv to seg_03.mkv (one per range of
// everyFrame, as testCutSegments writes them), as MP4 files holding their video alone, in plainDir, and as the same files with a cover listed before
// their video, in coverFirstDir (see coverFirstMP4).
func coverFirstSegments(t *testing.T, ctx context.Context, dir string) (plainDir, coverFirstDir string) {
	t.Helper()
	plainDir, coverFirstDir = t.TempDir(), t.TempDir()
	for i := range everyFrame {
		name := fmt.Sprintf("seg_%02d", i+1)
		plain, coverFirst := filepath.Join(plainDir, name+".mp4"), filepath.Join(coverFirstDir, name+".mp4")
		// encoded again, losslessly, at their rate: copied from Matroska's millisecond timestamps,
		// segments of 12 frames declared an average rate of 12000/499 with ffmpeg 9.0.2, which sptenc
		// refuses (24/1 with its master build of 2026-12)
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
			"-i", filepath.Join(dir, name+".mkv"), "-map", "0:v:0", "-c:v", "ffv1", "-r", "24", plain).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", plain, err, output)
		}
		coverFirstMP4(t, ctx, plain, coverFirst)
	}
	return
}

// TestConcatCoverFirst runs the concat command for real on files whose cover ffmpeg lists before
// their video: the output holds their video, packet for packet the merge of the same files without
// the cover. The concat demuxer does not carry the attached_pic disposition over to its output, and
// mapping its first video stream wrote the covers alone as the video, with status 0.
func TestConcatCoverFirst(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	source := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	segments := testCutSegments(t, ctx, source, everyFrame)
	plainDir, coverFirstDir := coverFirstSegments(t, ctx, segments)
	merge := func(dir string) string {
		t.Helper()
		outputPath, log, err := concatRun(t, dir)
		if err != nil {
			t.Fatalf("concat of %s: %s\n%s", dir, err, log)
		}
		packets, videos, covers := videoPackets(t, outputPath)
		if videos != 1 || covers != 0 {
			t.Fatalf("expected the merge to hold one video stream and no cover, got %d and %d", videos, covers)
		}
		return packets
	}
	want := merge(plainDir)
	if frames := strings.Count(want, "\n") + 1; frames != 36 {
		t.Fatalf("expected 36 frames in the merge of the files without their cover, got %d", frames)
	}
	if got := merge(coverFirstDir); got != want {
		t.Errorf("the merge of the files with their cover first (%d packets) differs from the one without it (%d packets)",
			strings.Count(got, "\n")+1, strings.Count(want, "\n")+1)
	}
}

// TestEncodePreSplitSegmentsCoverFirst runs encode for real on a pre-split directory whose
// segments list their cover before their video: their video is encoded and merged as the reference
// of the final VMAF, the output packet for packet the one of the same segments without the cover.
// With 0:v:0 the directory was refused as of RGB pictures, the cover's.
func TestEncodePreSplitSegmentsCoverFirst(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	source := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	segments := testCutSegments(t, ctx, source, everyFrame)
	plainDir, coverFirstDir := coverFirstSegments(t, ctx, segments)
	run := func(dir string) (packets, fidelity string) {
		t.Helper()
		log, work, err := runPreSplit(t, source, dir)
		if err != nil {
			t.Fatalf("encode of %s: %s\n%s", dir, err, log)
		}
		packets, videos, covers := videoPackets(t, filepath.Join(work, "output.mkv"))
		if videos != 1 || covers != 0 {
			t.Fatalf("expected the output to hold one video stream and no cover, got %d and %d", videos, covers)
		}
		_, fidelity, _ = strings.Cut(log, "\nFidelity:\n")
		fidelity, _, _ = strings.Cut(fidelity, "\nOriginal score")
		return packets, fidelity
	}
	wantPackets, wantFidelity := run(plainDir)
	gotPackets, gotFidelity := run(coverFirstDir)
	if gotPackets != wantPackets {
		t.Errorf("the video of the output of the segments with their cover first differs from the one without it")
	}
	if gotFidelity != wantFidelity || wantFidelity == "" {
		t.Errorf("the final VMAF of the segments with their cover first:\n%s\nwant the one without it:\n%s", gotFidelity, wantFidelity)
	}
}

// TestEncodePreSplitSegmentsCoverFirstPictureSize runs encode for real on a pre-split directory
// whose segments list the same cover before their video, the second segment's video 320x176 among
// 320x192 ones: the directory is refused, naming the sizes of the videos, before anything is
// encoded. The chain comparing the segments probed their first video stream until 2026-12-24, so
// it compared the covers, which agree, and the run completed with status 0, the final VMAF of its
// output a harmonic mean of 2.19.
func TestEncodePreSplitSegmentsCoverFirstPictureSize(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	mixed := t.TempDir()
	testSegmentSized(t, ctx, mixed, "seg_01.mkv", 320, 192)
	testSegmentSized(t, ctx, mixed, "seg_02.mkv", 320, 176)
	testSegmentSized(t, ctx, mixed, "seg_03.mkv", 320, 192)
	_, coverFirstDir := coverFirstSegments(t, ctx, mixed)
	original := testOriginalFile(t, ctx, originalFramesSource, "yuv420p")
	log, work, err := runPreSplit(t, original, coverFirstDir)
	if err == nil {
		t.Fatalf("expected the directory refused, the run completed\n%s", log)
	}
	if want := "segment seg_02.mp4 holds 320x176 pictures where seg_01.mp4 holds 320x192 ones"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if encoded, _ := filepath.Glob(filepath.Join(work, "sptenc-*", "*qp*")); len(encoded) > 0 {
		t.Errorf("expected no encode, found %v", encoded)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
		t.Error("expected no output")
	}
}

// TestCheckSourceVideoSkipsCovers holds the video stream checkSourceVideo gives on literal probes:
// the first one that is not a cover, wherever the covers are listed, and the refusal of a file
// holding covers alone naming them, one cover in the singular and two in the plural. With the first video stream, a cover listed first was refused
// as of a variable frame rate (it declares 90000/1 fps and no average, 0/0).
func TestCheckSourceVideoSkipsCovers(t *testing.T) {
	cover := &ffmpeg.FFProbeBinaryStream{CodecType: "video", CodecName: "png", RFrameRate: "90000/1", AvgFrameRate: "0/0"}
	cover.Disposition.AttachedPic = 1
	video := &ffmpeg.FFProbeBinaryStream{CodecType: "video", CodecName: "h264", RFrameRate: "24000/1001", AvgFrameRate: "24000/1001"}
	audio := &ffmpeg.FFProbeBinaryStream{CodecType: "audio", CodecName: "aac"}
	for _, tc := range []struct {
		name    string
		streams []*ffmpeg.FFProbeBinaryStream
		want    *ffmpeg.FFProbeBinaryStream
		err     string
	}{
		{"the cover first", []*ffmpeg.FFProbeBinaryStream{cover, video, audio}, video, ""},
		{"the cover last", []*ffmpeg.FFProbeBinaryStream{video, audio, cover}, video, ""},
		{"a cover alone", []*ffmpeg.FFProbeBinaryStream{audio, cover}, nil, "no video stream found in source, only an attached picture (a cover)"},
		{"two covers alone", []*ffmpeg.FFProbeBinaryStream{cover, audio, cover}, nil, "no video stream found in source, only attached pictures (2 covers)"},
		{"no video stream", []*ffmpeg.FFProbeBinaryStream{audio}, nil, "no video stream found in source"},
	} {
		got, err := checkSourceVideo(ffmpeg.FFProbeStats{Streams: tc.streams})
		var message string
		if err != nil {
			message = err.Error()
		}
		if got != tc.want || message != tc.err {
			t.Errorf("%s: got %+v and %q, want %+v and %q", tc.name, got, message, tc.want, tc.err)
		}
	}
}
