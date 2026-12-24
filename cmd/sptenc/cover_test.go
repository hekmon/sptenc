package main

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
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
// picture, the udta box holding the cover moved to the front of the moov box: ffprobe then lists
// the cover before the video. The moov box keeps its size, so no offset into the file changes. It
// fails the test unless ffprobe lists an attached picture first in dst.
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
	data, err := os.ReadFile(coverLast)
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
	var videos []string
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			videos = append(videos, string(stream.CodecName)+" "+stream.ColorRange)
		}
	}
	if len(videos) != 1 || videos[0] != "hevc tv" {
		t.Errorf("expected the output to hold the encoded video alone, limited range, got %q", videos)
	}
}
