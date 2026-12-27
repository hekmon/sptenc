package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/liveterm/v2"
	"github.com/urfave/cli/v3"
)

// coverFiles are the files of the tests of the original's covers: two images, a font, and a
// Matroska original holding them beside its video and audio (withCovers) or holding the font alone
// (withoutCovers), with newVideo, the original's video alone.
type coverFiles struct {
	png, jpeg, font          string
	withCovers, withoutCover string
	newVideo                 string
}

// makeCoverFiles writes coverFiles into dir. The original's video is the first video stream of the
// ffmpeg input input, written with the output options codec; its audio is 1 s of FLAC. The PNG cover declares a name, a MIME type and a description,
// the JPEG cover a name and a MIME type, the font a name and a MIME type.
func makeCoverFiles(t *testing.T, ctx context.Context, dir string, input, codec []string) (files coverFiles) {
	t.Helper()
	files = coverFiles{
		png:          filepath.Join(dir, "front.png"),
		jpeg:         filepath.Join(dir, "back.jpg"),
		font:         filepath.Join(dir, "font.ttf"),
		withCovers:   filepath.Join(dir, "withcovers.mkv"),
		withoutCover: filepath.Join(dir, "withoutcover.mkv"),
		newVideo:     filepath.Join(dir, "newvideo.mkv"),
	}
	if err := os.WriteFile(files.font, []byte("a font file of the test"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "base.mkv")
	font := []string{"-attach", files.font, "-metadata:s:t:0", "mimetype=font/ttf", "-metadata:s:t:0", "filename=font.ttf"}
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", files.png},
		{"-f", "lavfi", "-i", "testsrc=size=48x48", "-frames:v", "1", files.jpeg},
		append(append(append(slices.Clone(input), "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1",
			"-map", "0:v:0", "-map", "1:a:0", "-c:a", "flac"), codec...), base),
		append(append([]string{"-i", base, "-map", "0", "-c", "copy"}, font...), files.withoutCover),
		append(append([]string{"-i", base, "-map", "0", "-c", "copy"}, font...),
			"-attach", files.png, "-metadata:s:t:1", "mimetype=image/png", "-metadata:s:t:1", "filename=front.png",
			"-metadata:s:t:1", "title=Front cover",
			"-attach", files.jpeg, "-metadata:s:t:2", "mimetype=image/jpeg", "-metadata:s:t:2", "filename=back.jpg",
			files.withCovers),
		{"-i", base, "-map", "0:v:0", "-c", "copy", files.newVideo},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: files.withCovers})
	if err != nil {
		t.Fatal(err)
	}
	if covers := ffmpeg.FileCovers(&stats); len(covers) != 2 {
		t.Fatalf("expected two covers in %s, got %+v", files.withCovers, covers)
	}
	return
}

// testsrcInput and mpeg4Codec make the video of the originals of the remux tests: 1 s of
// testsrc2 at 23.976 fps in mpeg4 holding B-frames, a video whose decoding and presentation
// timestamps differ.
var (
	testsrcInput = []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001:duration=1"}
	mpeg4Codec   = []string{"-c:v", "mpeg4", "-bf", "2", "-q:v", "5"}
)

// fileAttachment is an attachment of a Matroska file, or a cover of any file, as ffmpeg reads it.
type fileAttachment struct {
	Cover                       bool
	Name, MIMEType, Description string
	Bytes                       []byte
}

// fileAttachments returns the attachments and covers of path, in the order ffprobe lists them, with
// their bytes: a cover's by a stream copy of its packet into the image2pipe muxer (the rawvideo
// muxer refuses a cover whose size ffmpeg can not read), an attachment's by -dump_attachment.
func fileAttachments(t *testing.T, ctx context.Context, path string) (attachments []fileAttachment) {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	for _, stream := range stats.Streams {
		cover := stream.CodecType == "video" && stream.Disposition.AttachedPic == 1
		if !cover && stream.CodecType != "attachment" {
			continue
		}
		var data []byte
		if cover {
			if data, err = exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path,
				"-map", "0:"+strconv.Itoa(stream.Index), "-c", "copy", "-f", "image2pipe", "-").Output(); err != nil {
				t.Fatalf("failed to extract stream %d of %s: %s", stream.Index, path, err)
			}
		} else {
			dumped := filepath.Join(t.TempDir(), "attachment")
			if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
				"-dump_attachment:"+strconv.Itoa(stream.Index), dumped, "-i", path, "-f", "null", "-").CombinedOutput(); err != nil {
				// ffmpeg ends with an error once the attachment is dumped, the file holding no stream
				// it can write to a null output when it holds attachments alone: not the case here
				t.Fatalf("failed to dump stream %d of %s: %s\n%s", stream.Index, path, err, output)
			}
			if data, err = os.ReadFile(dumped); err != nil {
				t.Fatalf("stream %d of %s not dumped: %s", stream.Index, path, err)
			}
		}
		attachments = append(attachments, fileAttachment{
			Cover:       cover,
			Name:        stream.Tags["filename"],
			MIMEType:    stream.Tags["mimetype"],
			Description: stream.Tags["title"],
			Bytes:       data,
		})
	}
	return
}

// packetsInSeconds returns the timestamps in seconds and the size of every packet of the streams of
// path that ffprobe's stream specifier selects.
func packetsInSeconds(t *testing.T, path, streams string) string {
	t.Helper()
	return strings.Join(probeLines(t, path, "-select_streams", streams, "-show_entries", "packet=pts_time,dts_time,size",
		"-of", "csv=p=0"), "\n")
}

// readFile returns the bytes of path.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// matroskaCovers is what the output of a remux or an encode of makeCoverFiles' withCovers holds:
// the font the remux copies, then the two covers attached again, as the original declares them.
func (files coverFiles) matroskaCovers(t *testing.T) []fileAttachment {
	t.Helper()
	return []fileAttachment{
		{Name: "font.ttf", MIMEType: "font/ttf", Bytes: readFile(t, files.font)},
		{Cover: true, Name: "front.png", MIMEType: "image/png", Description: "Front cover", Bytes: readFile(t, files.png)},
		{Cover: true, Name: "back.jpg", MIMEType: "image/jpeg", Bytes: readFile(t, files.jpeg)},
	}
}

// emptyDir fails the test unless dir holds nothing.
func emptyDir(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("expected %s empty, got %v (%v)", dir, entries, err)
	}
}

// keptDir fails the test unless tmp holds one directory, the temporary directory of a run, which
// the run's log says it left for inspection and which holds the files named want, and nothing
// else. It returns that directory.
func keptDir(t *testing.T, tmp, log string, want ...string) string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(tmp, "sptenc-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("expected the temporary directory of the run kept in %s, got %v (%v)\n%s", tmp, dirs, err, log)
	}
	if line := "Temporary directory left for inspection: " + shellescape.Quote(dirs[0]); !strings.Contains(log, line) {
		t.Errorf("expected %q in:\n%s", line, log)
	}
	entries, err := os.ReadDir(dirs[0])
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, want) {
		t.Errorf("expected %v in the temporary directory, got %v", want, names)
	}
	return dirs[0]
}

// removedDir fails the test unless tmp holds nothing and the run's log says nothing of a temporary
// directory left.
func removedDir(t *testing.T, tmp, log string) {
	t.Helper()
	emptyDir(t, tmp)
	if strings.Contains(log, "Temporary directory left for inspection") {
		t.Errorf("expected no temporary directory said left in:\n%s", log)
	}
}

// TestRemuxAddsTheOriginalCovers runs the remux command for real with a Matroska original holding a
// PNG cover (a name, a MIME type and a description), a JPEG cover (a name and a MIME type) and a
// font: the output holds the font, then both covers as attachments again, each declaring what the
// original declares, their bytes the images', and its video and audio packets are those of the
// remux of the same original without the covers, in seconds. The covers are extracted into a
// temporary directory of --tmp-dir, removed at the end, and kept with --debug, the log saying so,
// holding the covers and the option file of mkvpropedit; nothing is created for the original
// without a cover. The remux leaves them out (ffmpeg writes a cover of a stream copy into Matroska
// as a video track, which moves every stream): before they were attached again, the output held
// the font alone.
func TestRemuxAddsTheOriginalCovers(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	files := makeCoverFiles(t, ctx, t.TempDir(), testsrcInput, mpeg4Codec)
	remux := func(original string, extra ...string) (output, tmp, log string) {
		t.Helper()
		output = filepath.Join(t.TempDir(), "output.mkv")
		tmp = t.TempDir()
		log, err := runSptenc(t, nil, append(extra, "remux", "--"+tmpDirFlagName, tmp, original, files.newVideo, output)...)
		if err != nil {
			t.Fatalf("remux of %s: %s\n%s", filepath.Base(original), err, log)
		}
		return
	}
	for _, debug := range []bool{false, true} {
		var extra []string
		if debug {
			extra = []string{"--" + debugFlagName}
		}
		withCovers, tmp, log := remux(files.withCovers, extra...)
		if want := "Added the original file's 2 covers to the output: front.png, back.jpg"; !strings.Contains(log, want) {
			t.Errorf("expected %q in:\n%s", want, log)
		}
		if got, want := fileAttachments(t, ctx, withCovers), files.matroskaCovers(t); !reflect.DeepEqual(got, want) {
			t.Errorf("the output's attachments:\n%+v\nwant:\n%+v", got, want)
		}
		if debug {
			keptDir(t, tmp, log, "attachments.json", "cover_3", "cover_4")
		} else {
			removedDir(t, tmp, log)
		}
		withoutCover, tmp, log := remux(files.withoutCover, extra...)
		removedDir(t, tmp, log)
		for _, streams := range []string{"V", "a"} {
			if got, want := packetsInSeconds(t, withCovers, streams), packetsInSeconds(t, withoutCover, streams); got != want {
				t.Errorf("the %s packets of the output differ from those of the original without its covers:\n%s\nwant:\n%s", streams, got, want)
			}
		}
	}
}

// TestRemuxWithoutCoverRunsNoMKVPropEdit runs the remux command for real with a Matroska original
// holding a font and no cover, mkvpropedit given as a path that does not exist: the run completes,
// starts nothing to extract or attach a cover, and its output is the one ffmpeg.RemuxSwapVideo
// writes, stream for stream and packet for packet, its font kept. The same original holding covers
// is refused before anything is written, naming them: mkvpropedit attaches them.
func TestRemuxWithoutCoverRunsNoMKVPropEdit(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	files := makeCoverFiles(t, ctx, t.TempDir(), testsrcInput, mpeg4Codec)
	missing := filepath.Join(t.TempDir(), "no-mkvpropedit")
	output := filepath.Join(t.TempDir(), "output.mkv")
	tmp := t.TempDir()
	log, err := runSptenc(t, nil, "--"+debugFlagName, "--"+mkvpropeditPathFlagName, missing,
		"remux", "--"+tmpDirFlagName, tmp, files.withoutCover, files.newVideo, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	for _, unwanted := range []string{"Extract the covers", "Add attachments", "the original file's cover"} {
		if strings.Contains(log, unwanted) {
			t.Errorf("expected nothing about the covers, got %q in:\n%s", unwanted, log)
		}
	}
	emptyDir(t, tmp)
	reference := filepath.Join(t.TempDir(), "reference.mkv")
	if err = ffmpeg.RemuxSwapVideo(ctx, ffmpeg.RemuxSwapVideoConfig{OriginalFile: files.withoutCover, NewVideoFile: files.newVideo,
		OutputFilePath: reference}); err != nil {
		t.Fatalf("RemuxSwapVideo: %s", err)
	}
	for _, entries := range []string{
		"stream=index,codec_type,codec_name,start_time:stream_disposition=attached_pic:stream_tags=filename,mimetype",
		"packet=stream_index,pts_time,dts_time,size",
	} {
		if got, want := probeLines(t, output, "-show_entries", entries, "-of", "compact=p=0"),
			probeLines(t, reference, "-show_entries", entries, "-of", "compact=p=0"); !reflect.DeepEqual(got, want) {
			t.Errorf("the output differs from RemuxSwapVideo's in %s:\n%s\nwant:\n%s", entries, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	if got, want := fileAttachments(t, ctx, output), files.matroskaCovers(t)[:1]; !reflect.DeepEqual(got, want) {
		t.Errorf("the output's attachments:\n%+v\nwant the font alone:\n%+v", got, want)
	}
	refused := filepath.Join(t.TempDir(), "refused.mkv")
	log, err = runSptenc(t, nil, "--"+mkvpropeditPathFlagName, missing, "remux", files.withCovers, files.newVideo, refused)
	if err == nil {
		t.Fatalf("expected the original holding covers refused without mkvpropedit, the run completed\n%s", log)
	}
	if want := "the original file holds attached pictures (2 covers), which are added to the output with mkvpropedit: mkvpropedit check failed"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	if _, err = os.Stat(refused); err == nil {
		t.Errorf("expected no output for the run refused")
	}
}

// TestRemuxMP4OriginalCovers runs the remux command for real with an MP4 original holding a PNG and
// a JPEG image in its covr atom, listed after its video and before it: the output holds them as
// attachments, named cover.png and cover_2.jpg after their format and of the MIME type of their
// format, the MP4 file declaring neither, their bytes the images', and its video and audio packets
// are those of the remux of the same original without its covers, in seconds.
func TestRemuxMP4OriginalCovers(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	files := makeCoverFiles(t, ctx, dir, testsrcInput, mpeg4Codec)
	plain := filepath.Join(dir, "plain.mp4")
	coversLast := filepath.Join(dir, "coverslast.mp4")
	coversFirst := filepath.Join(dir, "coversfirst.mp4")
	for _, args := range [][]string{
		{"-i", files.withoutCover, "-map", "0:V", "-map", "0:a", "-c", "copy", plain},
		{"-i", plain, "-i", files.png, "-i", files.jpeg, "-map", "0", "-map", "1", "-map", "2", "-c", "copy",
			"-disposition:v:1", "attached_pic", "-disposition:v:2", "attached_pic", coversLast},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %s\n%s", args[len(args)-1], err, output)
		}
	}
	udtaFirstMP4(t, ctx, coversLast, coversFirst)
	remux := func(original string) (output, log string) {
		t.Helper()
		output = filepath.Join(t.TempDir(), "output.mkv")
		tmp := t.TempDir()
		log, err := runSptenc(t, nil, "remux", "--"+tmpDirFlagName, tmp, original, files.newVideo, output)
		if err != nil {
			t.Fatalf("remux of %s: %s\n%s", filepath.Base(original), err, log)
		}
		removedDir(t, tmp, log)
		return
	}
	reference, _ := remux(plain)
	want := []fileAttachment{
		{Cover: true, Name: "cover.png", MIMEType: "image/png", Bytes: readFile(t, files.png)},
		{Cover: true, Name: "cover_2.jpg", MIMEType: "image/jpeg", Bytes: readFile(t, files.jpeg)},
	}
	for _, original := range []string{coversLast, coversFirst} {
		output, log := remux(original)
		if line := "Added the original file's 2 covers to the output: cover.png, cover_2.jpg"; !strings.Contains(log, line) {
			t.Errorf("%s: expected %q in:\n%s", filepath.Base(original), line, log)
		}
		if got := fileAttachments(t, ctx, output); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the output's attachments:\n%+v\nwant:\n%+v", filepath.Base(original), got, want)
		}
		for _, streams := range []string{"V", "a"} {
			if got, want := packetsInSeconds(t, output, streams), packetsInSeconds(t, reference, streams); got != want {
				t.Errorf("%s: the %s packets of the output differ from those of the original without its covers:\n%s\nwant:\n%s",
					filepath.Base(original), streams, got, want)
			}
		}
	}
}

// TestRemuxCoverNotAddedIsAWarning runs the remux command for real with a Matroska original holding
// two covers and an mkvpropedit that answers its version and fails every other call: the run
// completes with a warning naming both covers and mkvpropedit's error, its output written without
// them, its temporary directory kept and said so, holding the covers extracted and the option file
// given to mkvpropedit. A shell script stands for mkvpropedit, so the test runs on Unix alone.
func TestRemuxCoverNotAddedIsAWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for mkvpropedit is a shell script")
	}
	encodeTools(t)
	ctx := t.Context()
	files := makeCoverFiles(t, ctx, t.TempDir(), testsrcInput, mpeg4Codec)
	failing := filepath.Join(t.TempDir(), "mkvpropedit")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\n"+
		"if [ \"$1\" = --version ]; then echo \"mkvpropedit v82.0 ('stand-in') 64-bit\"; exit 0; fi\n"+
		"echo 'Error: refused by the stand-in'\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "output.mkv")
	tmp := t.TempDir()
	log, err := runSptenc(t, nil, "--"+mkvpropeditPathFlagName, failing,
		"remux", "--"+tmpDirFlagName, tmp, files.withCovers, files.newVideo, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	for _, want := range []string{
		"WARNING: the original file's covers front.png, back.jpg were not added to the output: failed to attach them:",
		"Error: refused by the stand-in",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("expected %q in:\n%s", want, log)
		}
	}
	if strings.Contains(log, "Added the original file's") {
		t.Errorf("expected no line saying the covers were added:\n%s", log)
	}
	if got, want := fileAttachments(t, ctx, output), files.matroskaCovers(t)[:1]; !reflect.DeepEqual(got, want) {
		t.Errorf("the output's attachments:\n%+v\nwant the font alone:\n%+v", got, want)
	}
	keptDir(t, tmp, log, "attachments.json", "cover_3", "cover_4")
}

// TestRemuxCoverNotExtracted runs the remux command for real with a Matroska original holding two
// covers and an ffmpeg that fails to extract the first one (stream 3), running the real ffmpeg for
// everything else: the second cover is attached, the warning names the first one alone, the run
// completes, and its temporary directory is kept and said so. A shell script stands for ffmpeg, so
// the test runs on Unix alone.
func TestRemuxCoverNotExtracted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for ffmpeg is a shell script")
	}
	encodeTools(t)
	ctx := t.Context()
	files := makeCoverFiles(t, ctx, t.TempDir(), testsrcInput, mpeg4Codec)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	failing := filepath.Join(t.TempDir(), "ffmpeg")
	if err = os.WriteFile(failing, []byte("#!/bin/sh\n"+
		"case \"$*\" in *'-map 0:3 -c copy -f image2pipe'*) echo 'refused by the stand-in' >&2; exit 1;; esac\n"+
		"exec "+shellQuote(real)+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "output.mkv")
	tmp := t.TempDir()
	log, err := runSptenc(t, nil, "--"+ffmpegPathFlagName, failing,
		"remux", "--"+tmpDirFlagName, tmp, files.withCovers, files.newVideo, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	for _, want := range []string{
		"WARNING: the original file's cover front.png was not added to the output: failed to extract it:",
		"refused by the stand-in",
		"Added the original file's cover back.jpg to the output",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("expected %q in:\n%s", want, log)
		}
	}
	if strings.Contains(log, "back.jpg was not added") || strings.Contains(log, "covers front.png") {
		t.Errorf("expected the warning to name the cover left out alone:\n%s", log)
	}
	covers := files.matroskaCovers(t)
	if got, want := fileAttachments(t, ctx, output), []fileAttachment{covers[0], covers[2]}; !reflect.DeepEqual(got, want) {
		t.Errorf("the output's attachments:\n%+v\nwant the font and the JPEG cover:\n%+v", got, want)
	}
	keptDir(t, tmp, log, "attachments.json", "cover_4")
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TestRemuxCoverDeclaredOtherwise runs the remux command for real with a Matroska original holding a
// PNG cover declared image/png and the same PNG declared image/jpeg, under a name and a description
// holding spaces at their ends, its temporary directory given in a directory whose name holds
// accented letters: both covers are attached, their bytes the PNG's, each declaring what the
// original declares, spaces included; mkvpropedit would declare the second image/png, guessing from
// its content. ffmpeg reads the second as an mjpeg cover whose size it can not read, which the
// rawvideo muxer refused to extract, and that refusal used to leave both covers out.
func TestRemuxCoverDeclaredOtherwise(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	files := makeCoverFiles(t, ctx, dir, testsrcInput, mpeg4Codec)
	original := filepath.Join(dir, "declaredotherwise.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", files.withoutCover, "-map", "0", "-c", "copy",
		"-attach", files.png, "-metadata:s:t:1", "mimetype=image/png", "-metadata:s:t:1", "filename=front.png",
		"-attach", files.png, "-metadata:s:t:2", "mimetype=image/jpeg", "-metadata:s:t:2", "filename= odd.jpg ",
		"-metadata:s:t:2", "title=  A PNG declared a JPEG  ", original).CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", original, err, output)
	}
	tmp := filepath.Join(t.TempDir(), "Jérôme")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "output.mkv")
	log, err := runSptenc(t, nil, "remux", "--"+tmpDirFlagName, tmp, original, files.newVideo, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	if want := "Added the original file's 2 covers to the output: front.png, ' odd.jpg '"; !strings.Contains(log, want) {
		t.Errorf("expected %q in:\n%s", want, log)
	}
	png := readFile(t, files.png)
	want := []fileAttachment{
		{Name: "font.ttf", MIMEType: "font/ttf", Bytes: readFile(t, files.font)},
		{Cover: true, Name: "front.png", MIMEType: "image/png", Bytes: png},
		{Cover: true, Name: " odd.jpg ", MIMEType: "image/jpeg", Description: "  A PNG declared a JPEG  ", Bytes: png},
	}
	if got := fileAttachments(t, ctx, output); !reflect.DeepEqual(got, want) {
		t.Errorf("the output's attachments:\n%+v\nwant:\n%+v", got, want)
	}
	removedDir(t, tmp, log)
}

// TestRemuxTmpDirTakesAnyPath: remux's --tmp-dir takes any path, holding accented letters included,
// on every platform. The validator of the commands running libvmaf refuses such paths on Windows,
// where libvmaf can not open them; remux runs no libvmaf, and ffmpeg and mkvpropedit open such
// paths (run on Linux, TestRemuxCoverDeclaredOtherwise). That validator refuses nothing elsewhere,
// so calling it here would pass on Linux whatever it holds: the flag must have no validator.
func TestRemuxTmpDirTakesAnyPath(t *testing.T) {
	for _, flag := range remuxCommand.Flags {
		if !slices.Contains(flag.Names(), tmpDirFlagName) {
			continue
		}
		stringFlag, ok := flag.(*cli.StringFlag)
		if !ok {
			t.Fatalf("--%s is a %T", tmpDirFlagName, flag)
		}
		if stringFlag.Validator != nil {
			t.Errorf("remux's --%s has a validator, which may refuse a path such as %s", tmpDirFlagName, `C:\Temp\Jérôme`)
		}
		return
	}
	t.Fatalf("remux has no --%s", tmpDirFlagName)
}

// TestRemuxTmpDirMissing runs the remux command for real with a Matroska original holding two
// covers, then one holding one, and a --tmp-dir that does not exist, then one that is a file: each
// run is refused before anything is written, naming the covers as the refusal of a missing
// mkvpropedit does (one cover, or the number of them), the flag, the path once and the cause, no
// output written. The same --tmp-dir given with an original holding no cover is not used, and the
// run completes. The directory was only found missing once the output was written: the covers were
// left out with a warning, status 0.
func TestRemuxTmpDirMissing(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	files := makeCoverFiles(t, ctx, dir, testsrcInput, mpeg4Codec)
	oneCover := filepath.Join(dir, "onecover.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", files.withoutCover, "-map", "0", "-c", "copy",
		"-attach", files.png, "-metadata:s:t:1", "mimetype=image/png", "-metadata:s:t:1", "filename=front.png",
		oneCover).CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", oneCover, err, output)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	missingErr := syscall.Errno(0) // the system's words, in its language on Windows
	if _, err := os.Stat(missing); !errors.As(err, &missingErr) {
		t.Fatalf("%s: want a system error, got %v", missing, err)
	}
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, original := range []struct {
		path, covers string
	}{
		{files.withCovers, "attached pictures (2 covers), which are copied into a temporary directory of --" + tmpDirFlagName + " before they are"},
		{oneCover, "an attached picture (a cover), which is copied into a temporary directory of --" + tmpDirFlagName + " before it is"},
	} {
		for _, tmp := range []struct {
			path, cause string
		}{
			{missing, missingErr.Error()},
			{file, "not a directory"},
		} {
			output := filepath.Join(t.TempDir(), "output.mkv")
			log, err := runSptenc(t, nil, "remux", "--"+tmpDirFlagName, tmp.path, original.path, files.newVideo, output)
			if err == nil {
				t.Errorf("expected the run refused with --%s %s, it completed:\n%s", tmpDirFlagName, tmp.path, log)
			}
			if want := "the original file holds " + original.covers + " added to the output, and " + shellescape.Quote(tmp.path) + " can not be used: " + tmp.cause + "\n"; !strings.Contains(log, want) {
				t.Errorf("expected %q in:\n%s", want, log)
			}
			if n := strings.Count(log, tmp.path); n != 1 {
				t.Errorf("expected %s said once, got %d times:\n%s", tmp.path, n, log)
			}
			if strings.Contains(log, "Remuxing") {
				t.Errorf("expected nothing started:\n%s", log)
			}
			if _, err := os.Stat(output); err == nil {
				t.Errorf("expected no output with --%s %s", tmpDirFlagName, tmp.path)
			}
		}
	}
	output := filepath.Join(t.TempDir(), "output.mkv")
	if log, err := runSptenc(t, nil, "remux", "--"+tmpDirFlagName, missing, files.withoutCover, files.newVideo, output); err != nil {
		t.Errorf("remux of an original without a cover, --%s %s: %s\n%s", tmpDirFlagName, missing, err, log)
	}
}

// TestRemuxOriginalCoversUnknownMIMEType calls remuxOriginalCovers on the probe of an original
// holding one cover whose MIME type is declared nowhere, a codec FileCovers knows no type of, with a
// --tmp-dir that does not exist, then one that does: the one line printed is the warning naming the
// cover and its MIME type, nothing is made in the directory, and no error is returned. Such a cover
// is attached to nothing, so the Before of remux checks --tmp-dir only for the others; a directory
// made for it anyway turned the missing --tmp-dir into the warning, in place of the MIME type. The
// probe is literal: ffmpeg gives a cover a MIME type from the tags or the codecs FileCovers reads
// (see coverCodecs), and no file written for the tests holds such a cover; nothing of the original
// or the output is read for it.
func TestRemuxOriginalCoversUnknownMIMEType(t *testing.T) {
	original := &ffmpeg.FFProbeStats{Streams: []*ffmpeg.FFProbeBinaryStream{
		{Index: 0, CodecType: "video", CodecName: "hevc"},
		{Index: 1, CodecType: "video", CodecName: "qoi", Disposition: ffmpeg.FFProbeBinaryStreamDisposition{AttachedPic: 1}},
	}}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	existing := t.TempDir()
	for _, tmp := range []string{missing, existing} {
		var out bytes.Buffer
		previous := liveterm.Output
		liveterm.Output = &out
		err := remuxOriginalCovers(t.Context(), original, filepath.Join(missing, "original.mkv"),
			filepath.Join(missing, "output.mkv"), tmp, false)
		liveterm.Output = previous
		if err != nil {
			t.Errorf("--%s %s: %s", tmpDirFlagName, tmp, err)
		}
		if got, want := out.String(), "WARNING: the original file's cover cover (stream 1) was not added to the output: its MIME type is declared nowhere\n"; got != want {
			t.Errorf("--%s %s: printed %q, want %q", tmpDirFlagName, tmp, got, want)
		}
	}
	emptyDir(t, existing)
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected %s not made, got %v", missing, err)
	}
}

// TestRemuxCoversCancelled runs the remux command for real with a Matroska original holding two
// covers, and interrupts sptenc while the first cover is extracted, then, in a second run, while
// they are attached, and in a third while the remux writes the output: a stand-in for ffmpeg that,
// asked to extract that cover, writes a byte where the cover goes and waits, and runs the real
// ffmpeg otherwise, or for mkvpropedit that answers its version and otherwise waits, or for ffmpeg
// that, asked to write the output, writes a byte there and waits, and runs the real ffmpeg
// otherwise. Each run ends with a status other than 0, says it was interrupted, warns of no cover,
// a cover not added because the run was interrupted being no warning, and leaves no output file:
// the remux had written it, without the covers, or ffmpeg was killed while writing it. Its
// temporary directory is removed and nothing says it was left, the run having been stopped by a
// signal: it held the partial cover when interrupted during the extraction (a killed ffmpeg leaves
// the file it opened), and the option file of mkvpropedit and the covers extracted when interrupted
// during the attachment, so that the removal of an empty directory does not stand for the rule. The
// stand-ins are shell scripts and the signal is SIGINT, so the test runs on Unix alone.
func TestRemuxCoversCancelled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts, and the test sends SIGINT")
	}
	encodeTools(t)
	ctx := t.Context()
	files := makeCoverFiles(t, ctx, t.TempDir(), testsrcInput, mpeg4Codec)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, flag, script string
	}{
		{"extraction", ffmpegPathFlagName, "case \"$*\" in *'-map 0:3 -c copy -f image2pipe'*)\n" +
			"eval \"last=\\${$#}\"; printf x > \"$last\"; : > STARTED; exec sleep 30;; esac\n" +
			"exec " + shellQuote(real) + " \"$@\"\n"},
		{"attachment", mkvpropeditPathFlagName, "if [ \"$1\" = --version ]; then echo \"mkvpropedit v82.0 ('stand-in') 64-bit\"; exit 0; fi\n" +
			": > STARTED\nexec sleep 30\n"},
		{"remux", ffmpegPathFlagName, "case \"$*\" in *OUTPUT*) printf x > OUTPUT; : > STARTED; exec sleep 30;; esac\n" +
			"exec " + shellQuote(real) + " \"$@\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			output := filepath.Join(t.TempDir(), "output.mkv")
			standIn := filepath.Join(t.TempDir(), "stand-in")
			script := strings.ReplaceAll(strings.ReplaceAll(tc.script, "STARTED", shellQuote(started)), "OUTPUT", shellQuote(output))
			if err := os.WriteFile(standIn, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
				t.Fatal(err)
			}
			tmp := t.TempDir()
			cmd := sptencCommand(ctx, nil, "--"+tc.flag, standIn,
				"remux", "--"+tmpDirFlagName, tmp, files.withCovers, files.newVideo, output)
			log := interruptOnceStarted(t, cmd, started, 30*time.Second)
			for _, unwanted := range []string{"WARNING: the original file's cover", "Added the original file's"} {
				if strings.Contains(log, unwanted) {
					t.Errorf("expected no %q in:\n%s", unwanted, log)
				}
			}
			noOutput(t, output, log)
			removedDir(t, tmp, log)
		})
	}
}

// interruptOnceStarted starts cmd, a run of sptenc, sends it SIGINT once the file started exists
// (a stand-in made it), waits for it and returns what it printed. It fails the test unless the run
// fails and says it was interrupted, and when started does not appear within wait.
func interruptOnceStarted(t *testing.T, cmd *exec.Cmd, started string, wait time.Duration) string {
	t.Helper()
	var log strings.Builder
	cmd.Stdout = &log
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(wait)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("the stand-in never started:\n%s", log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Errorf("expected the interrupted run to fail:\n%s", log.String())
	}
	if want := "Interrupted: "; !strings.Contains(log.String(), want) {
		t.Errorf("expected %q in:\n%s", want, log.String())
	}
	return log.String()
}

// noOutput fails the test unless output does not exist.
func noOutput(t *testing.T, output, log string) {
	t.Helper()
	if _, err := os.Stat(output); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected no output left by the interrupted run, got %v:\n%s", err, log)
	}
}

// TestEncodeInterruptedAfterTheRemux runs encode for real with libx265, the network replaced by
// brightnessScorer, and interrupts sptenc once its remux has started writing the output: during the
// remux, on a source without covers, an ffmpeg that writes a byte into the output and then waits
// standing for the real one there (a killed ffmpeg leaves the file it opened), and, with an
// mkvpropedit that answers its version and otherwise waits, once the remux has written the output:
// while the covers of a source holding two are attached, then, on the same source without them,
// while the statistics tags are written. Each run ends with a status other than 0, says it was
// interrupted, and leaves no output file, cut short or lacking the covers or the statistics tags;
// its temporary directory is removed and nothing says it was left. A fourth run, given an
// mkvpropedit that answers its version and fails every other call, is not interrupted: it fails at
// the statistics tags, with status 1, and keeps its output, the removal being for an interrupted run
// alone. The stand-ins are shell scripts and the signal is SIGINT, so the test runs on Unix alone.
func TestEncodeInterruptedAfterTheRemux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts, and the test sends SIGINT")
	}
	encodeTools(t)
	ctx := t.Context()
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	files := makeCoverFiles(t, ctx, t.TempDir(), []string{"-i", clip}, []string{"-c:v", "copy"})
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	version := "if [ \"$1\" = --version ]; then echo \"mkvpropedit v82.0 ('stand-in') 64-bit\"; exit 0; fi\n"
	for _, tc := range []struct {
		name, flag, source, script string
		interrupted                bool
	}{
		{"remux", ffmpegPathFlagName, files.withoutCover, "case \"$*\" in *OUTPUT*) printf x > OUTPUT; : > STARTED; exec sleep 30;; esac\n" +
			"exec " + shellQuote(real) + " \"$@\"\n", true},
		{"covers", mkvpropeditPathFlagName, files.withCovers, version + ": > STARTED\nexec sleep 30\n", true},
		{"statistics", mkvpropeditPathFlagName, files.withoutCover, version + ": > STARTED\nexec sleep 30\n", true},
		{"failure", mkvpropeditPathFlagName, files.withoutCover, version + "echo 'Error: refused by the stand-in'\nexit 2\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			work := t.TempDir()
			tmp := t.TempDir()
			output := filepath.Join(work, "output.mkv")
			standIn := filepath.Join(t.TempDir(), "stand-in")
			script := strings.ReplaceAll(strings.ReplaceAll(tc.script, "STARTED", shellQuote(started)), "OUTPUT", shellQuote(output))
			if err := os.WriteFile(standIn, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := sptencCommand(ctx, []string{sptencBrightnessScorerEnv + "=1"}, "--"+tc.flag, standIn,
				"encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
				"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
				"--"+tmpDirFlagName, tmp, tc.source, output)
			if !tc.interrupted {
				log, err := cmd.CombinedOutput()
				if err == nil {
					t.Fatalf("expected the run to fail at the statistics tags:\n%s", log)
				}
				for _, want := range []string{"FATAL ERROR: failed to regenerate MKV statistics tags", "Remuxed to final file"} {
					if !strings.Contains(string(log), want) {
						t.Errorf("expected %q in:\n%s", want, log)
					}
				}
				if _, err := os.Stat(output); err != nil {
					t.Errorf("expected the output of a run failing on its own kept: %s\n%s", err, log)
				}
				return
			}
			log := interruptOnceStarted(t, cmd, started, 5*time.Minute)
			// the step interrupted: the remux comes before the covers, and the covers before the
			// statistics tags
			if remuxed := strings.Contains(log, "Remuxed to final file"); remuxed != (tc.name != "remux") {
				t.Errorf("expected the run interrupted at its %s, got:\n%s", tc.name, log)
			}
			if statistics := strings.Contains(log, "Regenerating MKV statistics tags"); statistics != (tc.name == "statistics") {
				t.Errorf("expected the run interrupted at its %s, got:\n%s", tc.name, log)
			}
			noOutput(t, output, log)
			removedDir(t, tmp, log)
		})
	}
}

// TestEncodeAddsTheOriginalCovers runs encode for real with libx265, the network replaced by
// brightnessScorer, on a Matroska source holding a PNG and a JPEG cover and a font, and on the same
// source holding the font alone: the output of the first holds the font then both covers, each
// declaring what the source declares, their bytes the images'; its video and audio packets, in
// seconds, and the statistics tags of its tracks are those of the second's, which holds the font
// alone, nothing extracted nor attached for it.
//
// The covers are added before the statistics tags are written. Added after them, the tags came out
// the same but for the date they were written at (mkvextract's tags compared, mkvpropedit v82.0).
func TestEncodeAddsTheOriginalCovers(t *testing.T) {
	encodeTools(t)
	ctx := t.Context()
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	files := makeCoverFiles(t, ctx, t.TempDir(), []string{"-i", clip}, []string{"-c:v", "copy"})
	withCovers, withCoversDir := encodeClip(t, files.withCovers)
	withoutCover, withoutCoverDir := encodeClip(t, files.withoutCover)
	// the covers extracted and the option file of mkvpropedit, in the working directory --debug keeps,
	// for the source with its covers alone (streams 3 and 4, after its video, its audio and its font)
	for dir, want := range map[string][]string{
		withCoversDir:   {"attachments.json", "cover_3", "cover_4"},
		withoutCoverDir: nil,
	} {
		got, err := filepath.Glob(filepath.Join(dir, "*"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, path := range got {
			if name := filepath.Base(path); name == "attachments.json" || strings.HasPrefix(name, "cover_") {
				names = append(names, name)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("expected %v in the working directory of the encode, got %v", want, names)
		}
	}
	if got, want := fileAttachments(t, ctx, withoutCover), files.matroskaCovers(t)[:1]; !reflect.DeepEqual(got, want) {
		t.Errorf("the attachments of the output of the source without its covers:\n%+v\nwant the font alone:\n%+v", got, want)
	}
	if got, want := fileAttachments(t, ctx, withCovers), files.matroskaCovers(t); !reflect.DeepEqual(got, want) {
		t.Errorf("the output's attachments:\n%+v\nwant:\n%+v", got, want)
	}
	for _, streams := range []string{"V", "a"} {
		if got, want := packetsInSeconds(t, withCovers, streams), packetsInSeconds(t, withoutCover, streams); got != want {
			t.Errorf("the %s packets of the output differ from those of the source without its covers:\n%s\nwant:\n%s", streams, got, want)
		}
	}
	statistics := func(path string) []string {
		t.Helper()
		var lines []string
		for _, streams := range []string{"V", "a"} {
			lines = append(lines, probeLines(t, path, "-select_streams", streams, "-show_entries",
				"stream_tags=NUMBER_OF_FRAMES,NUMBER_OF_BYTES,BPS,DURATION,_STATISTICS_TAGS", "-of", "compact=p=0")...)
		}
		if len(lines) == 0 || !strings.Contains(strings.Join(lines, " "), "NUMBER_OF_BYTES") {
			t.Fatalf("no statistics tags in %s: %v", path, lines)
		}
		return lines
	}
	if got, want := statistics(withCovers), statistics(withoutCover); !reflect.DeepEqual(got, want) {
		t.Errorf("the statistics tags of the output:\n%v\nwant those of the source without its covers:\n%v", got, want)
	}
}
