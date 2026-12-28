package mkvtoolnix

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestAddAttachmentsRefusals holds what AddAttachments refuses before anything is started: no
// file, a file that is not Matroska, no directory for the option file, and an attachment lacking
// its file, its name or its MIME type; no attachment at all is nothing to do.
func TestAddAttachmentsRefusals(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	complete := Attachment{Path: "cover", Name: "cover.png", MIMEType: "image/png"}
	for _, tc := range []struct {
		name   string
		config AddAttachmentsConfig
		fails  bool
	}{
		{"no file", AddAttachmentsConfig{OptionsDir: dir, Attachments: []Attachment{complete}}, true},
		{"not Matroska", AddAttachmentsConfig{Path: "out.mp4", OptionsDir: dir, Attachments: []Attachment{complete}}, true},
		{"no directory", AddAttachmentsConfig{Path: "out.mkv", Attachments: []Attachment{complete}}, true},
		{"no attachment file", AddAttachmentsConfig{Path: "out.mkv", OptionsDir: dir, Attachments: []Attachment{{Name: "cover.png", MIMEType: "image/png"}}}, true},
		{"no name", AddAttachmentsConfig{Path: "out.mkv", OptionsDir: dir, Attachments: []Attachment{{Path: "cover", MIMEType: "image/png"}}}, true},
		{"no MIME type", AddAttachmentsConfig{Path: "out.mkv", OptionsDir: dir, Attachments: []Attachment{{Path: "cover", Name: "cover.png"}}}, true},
		{"no attachment", AddAttachmentsConfig{Path: "out.mkv", OptionsDir: dir}, false},
	} {
		err := AddAttachments(ctx, tc.config)
		if (err != nil) != tc.fails {
			t.Errorf("%s: got error %v, want one: %t", tc.name, err, tc.fails)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("expected nothing written in the directory of the option file, got %v (%v)", entries, err)
	}
}

// TestAddAttachments attaches for real a PNG image to a Matroska file under a name and a
// description each starting with '@', the name holding a space, an accented letter and quotes, and
// a JPEG image without a description, and the PNG image again declared image/jpeg, under a name
// and a description holding spaces at their ends: each comes out as written, its bytes those of
// its image. On macOS the accented letter comes out decomposed (see AddAttachments): the name is
// expected there in those bytes. mkvpropedit would declare the third image/png otherwise, its MIME
// type guessed from its content when none is given.
// Given on mkvpropedit's command line, an argument starting with '@' is read as the name of an
// option file ("The file 'x' could not be opened for reading", exit status 2). A file mkvpropedit
// can not edit fails with its output in the error, which names the file whatever its language.
func TestAddAttachments(t *testing.T) {
	for _, bin := range []string{MKVPropEdit, ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "file.mkv")
	png, jpeg := filepath.Join(dir, "a.png"), filepath.Join(dir, "b.jpg")
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-t", "0.5", "-c:v", "ffv1", file},
		{"-f", "lavfi", "-i", "color=red:size=64x64", "-frames:v", "1", png},
		{"-f", "lavfi", "-i", "testsrc=size=48x48", "-frames:v", "1", jpeg},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	attachments := []Attachment{
		{Path: png, Name: `@front é "1".png`, MIMEType: "image/png", Description: "@front"},
		{Path: jpeg, Name: "back.jpg", MIMEType: "image/jpeg"},
		{Path: png, Name: " odd.jpg ", MIMEType: "image/jpeg", Description: "  PNG declared a JPEG  "},
	}
	if err := AddAttachments(ctx, AddAttachmentsConfig{Path: file, Attachments: attachments, OptionsDir: dir}); err != nil {
		t.Fatalf("AddAttachments: %s", err)
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-print_format", "json", "-show_streams", file).Output()
	if err != nil {
		t.Fatalf("ffprobe: %s", err)
	}
	var probe struct {
		Streams []struct {
			Index       int               `json:"index"`
			Disposition map[string]int    `json:"disposition"`
			Tags        map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if err = json.Unmarshal(output, &probe); err != nil {
		t.Fatal(err)
	}
	var attached int
	for _, stream := range probe.Streams {
		if stream.Disposition["attached_pic"] == 0 {
			continue
		}
		if attached >= len(attachments) {
			t.Fatalf("more attached pictures than attachments: %s", output)
		}
		want := attachments[attached]
		attached++
		if runtime.GOOS == "darwin" {
			// é, U+00E9, as e and the combining acute accent U+0301
			want.Name = strings.ReplaceAll(want.Name, "\u00e9", "e\u0301")
		}
		if stream.Tags["filename"] != want.Name || stream.Tags["mimetype"] != want.MIMEType || stream.Tags["title"] != want.Description {
			t.Errorf("attachment %d declares %v, want %+v", attached, stream.Tags, want)
		}
		got, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", file,
			"-map", "0:"+strconv.Itoa(stream.Index), "-c", "copy", "-f", "image2pipe", "-").Output()
		if err != nil {
			t.Fatalf("extract attachment %d: %s", attached, err)
		}
		wantBytes, err := os.ReadFile(want.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, wantBytes) {
			t.Errorf("attachment %d holds %d bytes that are not the %d of %s", attached, len(got), len(wantBytes), filepath.Base(want.Path))
		}
	}
	if attached != len(attachments) {
		t.Errorf("expected %d attached pictures, got %d", len(attachments), attached)
	}
	// a file mkvpropedit can not edit: its output in the error
	notMatroska := filepath.Join(dir, "garbage.mkv")
	if err = os.WriteFile(notMatroska, []byte("not a Matroska file"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = AddAttachments(ctx, AddAttachmentsConfig{Path: notMatroska, Attachments: attachments[1:], OptionsDir: dir})
	if err == nil || !strings.Contains(err.Error(), notMatroska) {
		t.Errorf("expected mkvpropedit's error on a file that is not Matroska, got %v", err)
	}
}

// TestAddAttachmentsPathsStartingWithAt attaches for real an image to a Matroska file, the file,
// the image and the directory of the option file each given as a relative path starting with '@':
// the image is attached (see AddAttachments), the paths inside the option file read as they are
// written.
func TestAddAttachmentsPathsStartingWithAt(t *testing.T) {
	for _, bin := range []string{MKVPropEdit, ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	t.Chdir(t.TempDir())
	if err := os.Mkdir("@options", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24", "-t", "0.5", "-c:v", "ffv1", "@file.mkv"},
		{"-f", "lavfi", "-i", "color=red:size=16x16", "-frames:v", "1", "@cover.png"},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
		}
	}
	if err := AddAttachments(ctx, AddAttachmentsConfig{Path: "@file.mkv", OptionsDir: "@options",
		Attachments: []Attachment{{Path: "@cover.png", Name: "cover.png", MIMEType: "image/png"}}}); err != nil {
		t.Fatalf("AddAttachments: %s", err)
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-show_entries", "stream_tags=filename",
		"-of", "csv=p=0", "@file.mkv").Output()
	if err != nil {
		t.Fatalf("ffprobe: %s", err)
	}
	if got := strings.Fields(string(output)); len(got) != 1 || got[0] != "cover.png" {
		t.Errorf("expected cover.png attached, got %q", got)
	}
}
