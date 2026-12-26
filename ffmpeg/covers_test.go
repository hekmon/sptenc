package ffmpeg

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestFileCovers holds what FileCovers reads of a file's covers on literal probes: the video
// streams holding the attached_pic disposition alone, in their order; what a Matroska attachment
// declares (its filename, mimetype and title tags, whatever their case); and for an MP4 cover,
// which declares nothing, a name and a MIME type made from its codec, cover.png then cover_2.jpg;
// an unknown codec declaring no MIME type gets none, and its name no extension; values holding
// spaces at their ends are read as they are, a file declaring them so.
func TestFileCovers(t *testing.T) {
	video := &FFProbeBinaryStream{Index: 0, CodecType: "video", CodecName: "hevc"}
	audio := &FFProbeBinaryStream{Index: 1, CodecType: "audio", CodecName: "flac"}
	font := &FFProbeBinaryStream{Index: 2, CodecType: "attachment", Tags: map[string]string{"filename": "font.ttf", "mimetype": "font/ttf"}}
	attached := FFProbeBinaryStreamDisposition{AttachedPic: 1}
	mkvPNG := &FFProbeBinaryStream{Index: 3, CodecType: "video", CodecName: "png", Disposition: attached,
		Tags: map[string]string{"filename": "front.png", "mimetype": "image/png", "title": "Front cover"}}
	mkvJPEG := &FFProbeBinaryStream{Index: 4, CodecType: "video", CodecName: "mjpeg", Disposition: attached,
		Tags: map[string]string{"FILENAME": "back.jpg", "MIMETYPE": "image/jpeg"}}
	mp4PNG := &FFProbeBinaryStream{Index: 0, CodecType: "video", CodecName: "png", Disposition: attached}
	mp4JPEG := &FFProbeBinaryStream{Index: 3, CodecType: "video", CodecName: "mjpeg", Disposition: attached}
	mp4BMP := &FFProbeBinaryStream{Index: 4, CodecType: "video", CodecName: "bmp", Disposition: attached}
	unknown := &FFProbeBinaryStream{Index: 5, CodecType: "video", CodecName: "qoi", Disposition: attached}
	spaced := &FFProbeBinaryStream{Index: 6, CodecType: "video", CodecName: "png", Disposition: attached,
		Tags: map[string]string{"filename": " spaced.png ", "mimetype": "image/png", "title": "  Spaced  "}}
	for _, tc := range []struct {
		name    string
		streams []*FFProbeBinaryStream
		want    []Cover
	}{
		{"no cover", []*FFProbeBinaryStream{video, audio, font}, nil},
		{"Matroska", []*FFProbeBinaryStream{video, audio, font, mkvPNG, mkvJPEG}, []Cover{
			{StreamIndex: 3, Name: "front.png", MIMEType: "image/png", Description: "Front cover"},
			{StreamIndex: 4, Name: "back.jpg", MIMEType: "image/jpeg"},
		}},
		{"MP4, a cover listed first", []*FFProbeBinaryStream{mp4PNG, video, audio, mp4JPEG, mp4BMP}, []Cover{
			{StreamIndex: 0, Name: "cover.png", MIMEType: "image/png"},
			{StreamIndex: 3, Name: "cover_2.jpg", MIMEType: "image/jpeg"},
			{StreamIndex: 4, Name: "cover_3.bmp", MIMEType: "image/bmp"},
		}},
		{"an unknown codec", []*FFProbeBinaryStream{video, unknown}, []Cover{
			{StreamIndex: 5, Name: "cover"},
		}},
		{"spaces at the ends", []*FFProbeBinaryStream{video, spaced}, []Cover{
			{StreamIndex: 6, Name: " spaced.png ", MIMEType: "image/png", Description: "  Spaced  "},
		}},
	} {
		if got := FileCovers(&FFProbeStats{Streams: tc.streams}); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// coverImages writes a PNG and a JPEG image into dir.
func coverImages(t *testing.T, ctx context.Context, dir string) (png, jpeg string) {
	t.Helper()
	png, jpeg = filepath.Join(dir, "front.png"), filepath.Join(dir, "back.jpg")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", png},
		{"-f", "lavfi", "-i", "testsrc=size=48x48", "-frames:v", "1", jpeg},
	} {
		if output, err := exec.CommandContext(ctx, FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	return
}

// TestExtractCover extracts for real, one at a time, the covers of a Matroska file, a PNG and a JPEG
// image attached to it, and of MP4 files holding the same images in their covr atom, listed after
// the video and before it: each cover's bytes are the image's, byte for byte, and FileCovers reads
// what the Matroska file declares of each. A PNG attached to a Matroska file as image/jpeg, beside a
// PNG declared image/png, is extracted too, its bytes the PNG's: ffmpeg reads it as an mjpeg cover
// whose size it can not read, which the rawvideo muxer refused to write.
func TestExtractCover(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	base, _, _, _ := remuxCoverFiles(t, ctx, dir)
	png, jpeg := coverImages(t, ctx, dir)
	matroska := filepath.Join(dir, "covers.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", base, "-map", "0", "-c", "copy",
		"-attach", png, "-metadata:s:t:0", "mimetype=image/png", "-metadata:s:t:0", "filename=front.png", "-metadata:s:t:0", "title=Front cover",
		"-attach", jpeg, "-metadata:s:t:1", "mimetype=image/jpeg", "-metadata:s:t:1", "filename=back.jpg", matroska).CombinedOutput(); err != nil {
		t.Fatalf("covers into %s: %s\n%s", matroska, err, output)
	}
	declaredOtherwise := filepath.Join(dir, "declaredotherwise.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", base, "-map", "0", "-c", "copy",
		"-attach", png, "-metadata:s:t:0", "mimetype=image/png", "-metadata:s:t:0", "filename=front.png",
		"-attach", png, "-metadata:s:t:1", "mimetype=image/jpeg", "-metadata:s:t:1", "filename=odd.jpg", declaredOtherwise).CombinedOutput(); err != nil {
		t.Fatalf("covers into %s: %s\n%s", declaredOtherwise, err, output)
	}
	mp4Last := filepath.Join(dir, "coverslast.mp4")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", base, "-i", png, "-i", jpeg,
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-disposition:v:1", "attached_pic", "-disposition:v:2", "attached_pic",
		mp4Last).CombinedOutput(); err != nil {
		t.Fatalf("covers into %s: %s\n%s", mp4Last, err, output)
	}
	mp4First := filepath.Join(dir, "coversfirst.mp4")
	coverFirstMP4(t, ctx, mp4Last, mp4First)
	pngBytes, err := os.ReadFile(png)
	if err != nil {
		t.Fatal(err)
	}
	jpegBytes, err := os.ReadFile(jpeg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file  string
		names []string
		mimes []string
		descr []string
		bytes [][]byte
	}{
		{matroska, []string{"front.png", "back.jpg"}, []string{"image/png", "image/jpeg"}, []string{"Front cover", ""}, [][]byte{pngBytes, jpegBytes}},
		{declaredOtherwise, []string{"front.png", "odd.jpg"}, []string{"image/png", "image/jpeg"}, []string{"", ""}, [][]byte{pngBytes, pngBytes}},
		{mp4Last, []string{"cover.png", "cover_2.jpg"}, []string{"image/png", "image/jpeg"}, []string{"", ""}, [][]byte{pngBytes, jpegBytes}},
		{mp4First, []string{"cover.png", "cover_2.jpg"}, []string{"image/png", "image/jpeg"}, []string{"", ""}, [][]byte{pngBytes, jpegBytes}},
	} {
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.file})
		if err != nil {
			t.Fatalf("probe %s: %s", tc.file, err)
		}
		covers := FileCovers(&stats)
		if len(covers) != 2 {
			t.Fatalf("%s: expected 2 covers, got %+v", filepath.Base(tc.file), covers)
		}
		out := t.TempDir()
		for i, want := range tc.bytes {
			var command string
			cover, err := ExtractCover(ctx, ExtractCoverConfig{File: tc.file, Cover: covers[i], Dir: out, Debug: func(msg string) { command = msg }})
			if !strings.Contains(command, " -sseof -1 -i ") {
				t.Errorf("%s: want the file read from its last second alone, got: %s", tc.file, command)
			}
			if err != nil {
				t.Errorf("%s: cover %d: %s", filepath.Base(tc.file), i, err)
				continue
			}
			if cover.Name != tc.names[i] || cover.MIMEType != tc.mimes[i] || cover.Description != tc.descr[i] {
				t.Errorf("%s: cover %d read as %+v, want %s, %s and %q", filepath.Base(tc.file), i, cover, tc.names[i], tc.mimes[i], tc.descr[i])
			}
			if filepath.Dir(cover.Path) != out {
				t.Errorf("%s: cover %d written to %s, not into %s", filepath.Base(tc.file), i, cover.Path, out)
			}
			got, err := os.ReadFile(cover.Path)
			if err != nil {
				t.Fatalf("%s: %s", filepath.Base(tc.file), err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s: cover %d holds %d bytes that are not the %d of its image", filepath.Base(tc.file), i, len(got), len(want))
			}
		}
	}
}
