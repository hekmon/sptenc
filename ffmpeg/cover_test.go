package ffmpeg

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// mp4Boxes returns the offset and size of each box of data, read as a sequence of ISO BMFF boxes.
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

// coverFirstMP4 writes to dst the MP4 file src, ffmpeg's cover in its udta box, with that box moved
// to the front of its moov box: ffprobe then lists the cover before the video. The moov box keeps
// its size, so no offset into the file changes. It fails the test unless ffprobe lists an attached
// picture first in dst.
func coverFirstMP4(t *testing.T, ctx context.Context, src, dst string) {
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
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: dst})
	if err != nil {
		t.Fatalf("probe %s: %s", dst, err)
	}
	if first := stats.VideoTrack(); first == nil || first.Disposition.AttachedPic != 1 {
		t.Fatalf("expected an attached picture listed first in %s, got %+v", dst, first)
	}
}

// TestVideoTrackSkippingCovers holds which stream is the video of a file on literal probes: the
// first video stream that is not an attached picture, wherever the covers are, and none for a file
// of covers alone; VideoTrack still gives the first video stream, a cover included.
func TestVideoTrackSkippingCovers(t *testing.T) {
	cover := &FFProbeBinaryStream{CodecType: "video", CodecName: "png", Disposition: FFProbeBinaryStreamDisposition{AttachedPic: 1}}
	video := &FFProbeBinaryStream{CodecType: "video", CodecName: "hevc"}
	second := &FFProbeBinaryStream{CodecType: "video", CodecName: "h264"}
	audio := &FFProbeBinaryStream{CodecType: "audio", CodecName: "flac"}
	for _, tc := range []struct {
		name          string
		streams       []*FFProbeBinaryStream
		want, inOrder *FFProbeBinaryStream
	}{
		{"no stream", nil, nil, nil},
		{"audio alone", []*FFProbeBinaryStream{audio}, nil, nil},
		{"a cover alone", []*FFProbeBinaryStream{audio, cover}, nil, cover},
		{"the video then its cover", []*FFProbeBinaryStream{video, audio, cover}, video, video},
		{"the cover then the video", []*FFProbeBinaryStream{cover, audio, video}, video, cover},
		{"the cover then two videos", []*FFProbeBinaryStream{cover, second, video}, second, cover},
	} {
		stats := FFProbeStats{Streams: tc.streams}
		if got := stats.VideoTrackSkippingCovers(); got != tc.want {
			t.Errorf("%s: VideoTrackSkippingCovers gave %+v, want %+v", tc.name, got, tc.want)
		}
		if got := stats.VideoTrack(); got != tc.inOrder {
			t.Errorf("%s: VideoTrack gave %+v, want %+v", tc.name, got, tc.inOrder)
		}
	}
}

// TestVideoStartInFileSkipsCovers holds the gap VideoStartInFile gives, the one the concat command
// requires every file to share before it snaps (concatSnapFrameRate): its video's, past a cover
// listed first. On literal probes, a video 123 ms after a file whose cover and audio start at 0,
// the cover listed first and last, and no gap known for a file of covers alone; for real, an MP4
// file whose video starts 123 ms after its audio, its cover listed first, against the same file
// with its cover listed last. Read from the first video stream, the gap was the cover's, 0, in
// every file whose cover starts with it, so that concatSnapFrameRate could see no difference
// between the videos of such files (read in its code, not run).
func TestVideoStartInFileSkipsCovers(t *testing.T) {
	cover := &FFProbeBinaryStream{CodecType: "video", CodecName: "png", StartTime: "0.000000", Disposition: FFProbeBinaryStreamDisposition{AttachedPic: 1}}
	video := &FFProbeBinaryStream{CodecType: "video", CodecName: "mpeg4", StartTime: "0.123000"}
	audio := &FFProbeBinaryStream{CodecType: "audio", CodecName: "ac3", StartTime: "0.000000"}
	format := &FFProbeFormat{StartTime: "0.000000"}
	for _, tc := range []struct {
		name    string
		streams []*FFProbeBinaryStream
		gap     time.Duration
		known   bool
	}{
		{"the cover first", []*FFProbeBinaryStream{cover, video, audio}, 123 * time.Millisecond, true},
		{"the cover last", []*FFProbeBinaryStream{video, audio, cover}, 123 * time.Millisecond, true},
		{"a cover alone", []*FFProbeBinaryStream{cover, audio}, 0, false},
	} {
		stats := FFProbeStats{Streams: tc.streams, Format: format}
		if gap, known := stats.VideoStartInFile(); gap != tc.gap || known != tc.known {
			t.Errorf("%s: VideoStartInFile gave %s and %t, want %s and %t", tc.name, gap, known, tc.gap, tc.known)
		}
	}
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, _, videoLate, coverImage := remuxCoverFiles(t, ctx, dir)
	coverLast := filepath.Join(dir, "coverlast.mp4")
	withCoverMP4(t, ctx, videoLate, coverImage, coverLast)
	coverFirst := filepath.Join(dir, "coverfirst.mp4")
	coverFirstMP4(t, ctx, coverLast, coverFirst)
	gaps := make(map[string]time.Duration)
	for _, path := range []string{coverLast, coverFirst} {
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatalf("probe %s: %s", path, err)
		}
		gap, known := stats.VideoStartInFile()
		if !known {
			t.Fatalf("%s: no gap known for its video", filepath.Base(path))
		}
		gaps[path] = gap
	}
	if gaps[coverLast] < 122*time.Millisecond || gaps[coverLast] > 124*time.Millisecond {
		t.Fatalf("the file with its cover last: its video %s after its start, want about 123 ms", gaps[coverLast])
	}
	if gaps[coverFirst] != gaps[coverLast] {
		t.Errorf("the file with its cover first: its video %s after its start, want %s as with its cover last", gaps[coverFirst], gaps[coverLast])
	}
}

// remuxCoverFiles makes, in dir, the files of the tests of a remux whose files carry covers: base,
// 60 frames at 23.976 fps with B-frames and AC-3 audio; newVideo, its video alone, from 0, as the
// merged encodes are; videoLate, base with its video 123 ms after its audio; cover, a PNG image.
func remuxCoverFiles(t *testing.T, ctx context.Context, dir string) (base, newVideo, videoLate, cover string) {
	t.Helper()
	base = filepath.Join(dir, "base.mkv")
	newVideo = filepath.Join(dir, "newvideo.mkv")
	videoLate = filepath.Join(dir, "videolate.mkv")
	cover = filepath.Join(dir, "cover.png")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "2.5", "-c:v", "mpeg4", "-bf", "2", "-q:v", "5", "-c:a", "ac3", base},
		{"-i", base, "-map", "0:v:0", "-c", "copy", newVideo},
		{"-itsoffset", "0.123", "-i", base, "-i", base, "-map", "0:v:0", "-map", "1:a:0", "-c", "copy", videoLate},
		{"-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", cover},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	return
}

// withCoverMP4 writes to dst, an MP4 file, the streams of src and cover as its attached picture,
// listed after them.
func withCoverMP4(t *testing.T, ctx context.Context, src, cover, dst string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", src, "-i", cover,
		"-map", "0", "-map", "1", "-c", "copy", "-disposition:v:1", "attached_pic", dst).CombinedOutput(); err != nil {
		t.Fatalf("cover into %s: %s\n%s", dst, err, output)
	}
}

// remuxedFile describes the output of a remux for comparisons: each stream's type, codec, colour
// declarations and start, then every packet's stream, timestamps and size.
func remuxedFile(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	var description []string
	for _, entries := range []string{
		"stream=index,codec_type,codec_name,color_range,color_space,color_transfer,color_primaries,start_time:stream_disposition=attached_pic",
		"packet=stream_index,pts,dts,size",
	} {
		output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-show_entries", entries, "-of", "compact=p=0", path).Output()
		if err != nil {
			t.Fatalf("ffprobe %s: %s", path, err)
		}
		description = append(description, string(output))
	}
	return strings.Join(description, "")
}

// TestRemuxSwapVideoCoverFirst remuxes for real with files whose cover ffmpeg lists before their
// video (an MP4 file holding its udta box before its trak boxes) and with the same files whose
// cover comes after: the outputs must be the same, stream for stream and packet for packet. The
// remux read the first video stream of each file, the cover there: given such a new video, it
// declared the cover's range and matrix (pc, gbr) on the video it copied, and given such an
// original, whose video starts 123 ms after its audio, it computed no delay, the video coming out
// 123 ms early.
func TestRemuxSwapVideoCoverFirst(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, newVideo, videoLate, cover := remuxCoverFiles(t, ctx, dir)
	newCoverLast := filepath.Join(dir, "newcoverlast.mp4")
	withCoverMP4(t, ctx, newVideo, cover, newCoverLast)
	newCoverFirst := filepath.Join(dir, "newcoverfirst.mp4")
	coverFirstMP4(t, ctx, newCoverLast, newCoverFirst)
	originalCoverLast := filepath.Join(dir, "originalcoverlast.mp4")
	withCoverMP4(t, ctx, videoLate, cover, originalCoverLast)
	originalCoverFirst := filepath.Join(dir, "originalcoverfirst.mp4")
	coverFirstMP4(t, ctx, originalCoverLast, originalCoverFirst)
	remux := func(original, newVideo string) (output string) {
		t.Helper()
		output = filepath.Join(t.TempDir(), "output.mkv")
		if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: output}); err != nil {
			t.Fatalf("remux of %s and %s: %s", filepath.Base(original), filepath.Base(newVideo), err)
		}
		return output
	}
	for _, tc := range []struct {
		name                      string
		original, newVideo        string
		coverFirst, coverFirstNew string
	}{
		{"the new video's cover listed first", videoLate, newCoverLast, videoLate, newCoverFirst},
		{"the original's cover listed first", originalCoverLast, newVideo, originalCoverFirst, newVideo},
	} {
		reference := remux(tc.original, tc.newVideo)
		// the reference itself: the new video alone, 123 ms after the audio as in the original
		if video := probeVideo(t, ctx, reference); video.StartTime != "0.123000" || video.Disposition.AttachedPic != 0 {
			t.Fatalf("%s: the reference output was expected with its video at 0.123 s, got %+v", tc.name, video)
		}
		want := remuxedFile(t, ctx, reference)
		if got := remuxedFile(t, ctx, remux(tc.coverFirst, tc.coverFirstNew)); got != want {
			t.Errorf("%s: the output differs from the one of the cover listed last\ngot:\n%s\nwant:\n%s", tc.name, firstLines(got, 4), firstLines(want, 4))
		}
	}
}

// firstLines returns the first n lines of text.
func firstLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	return strings.Join(lines[:min(n, len(lines))], "\n")
}

// TestRemuxSwapVideoKeepsEveryVideo remuxes for real a new video file holding two video streams
// and a cover: the output must hold both video streams, in their order, and not the cover. The
// remux maps the video streams of the new file that are not attached pictures (1:V), not its first
// alone (1:v:0), which would drop the second one.
func TestRemuxSwapVideoKeepsEveryVideo(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	base, newVideo, _, cover := remuxCoverFiles(t, ctx, dir)
	twoVideos := filepath.Join(dir, "twovideos.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", newVideo,
		"-f", "lavfi", "-i", "testsrc=size=160x90:rate=24000/1001", "-map", "0:v:0", "-map", "1:v:0", "-t", "2.5",
		"-c:v:0", "copy", "-c:v:1", "ffv1", "-attach", cover, "-metadata:s:t", "mimetype=image/png", twoVideos).CombinedOutput(); err != nil {
		t.Fatalf("two videos: %s\n%s", err, output)
	}
	output := filepath.Join(dir, "output.mkv")
	if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: base, NewVideoFile: twoVideos, OutputFilePath: output}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
	if err != nil {
		t.Fatalf("probe: %s", err)
	}
	var videos []string
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			videos = append(videos, string(stream.CodecName))
		}
	}
	if want := []string{"mpeg4", "ffv1"}; !slices.Equal(videos, want) {
		t.Errorf("the output holds the video streams %v, want %v", videos, want)
	}
}
