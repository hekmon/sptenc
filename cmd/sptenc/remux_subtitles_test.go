package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestSubtitlesLines holds the lines naming the subtitle streams of the original the remux converts
// to SubRip and those it leaves out: each by its index, its codec, its language (but und) and its
// title, whatever the case of the keys, in the singular and the plural.
func TestSubtitlesLines(t *testing.T) {
	movText := &ffmpeg.FFProbeBinaryStream{Index: 2, CodecName: "mov_text", CodecType: "subtitle",
		Tags: map[string]string{"language": "eng", "handler_name": "SubtitleHandler"}}
	captions := &ffmpeg.FFProbeBinaryStream{Index: 4, CodecName: "eia_608", CodecType: "subtitle",
		Tags: map[string]string{"LANGUAGE": "und", "TITLE": "CC1"}}
	ttml := &ffmpeg.FFProbeBinaryStream{Index: 3, CodecName: "ttml", CodecType: "subtitle", Tags: map[string]string{"language": "fra"}}
	unknown := &ffmpeg.FFProbeBinaryStream{Index: 5, CodecType: "subtitle", CodecTagString: "wvtt"}
	for _, tc := range []struct {
		got, want string
	}{
		{subtitlesToSubRipLine([]*ffmpeg.FFProbeBinaryStream{movText}),
			"\tConverted to SubRip, Matroska not holding its codec: the original file's subtitle stream 2 (mov_text, eng)"},
		{subtitlesToSubRipLine([]*ffmpeg.FFProbeBinaryStream{movText, captions}),
			"\tConverted to SubRip, Matroska not holding their codecs: the original file's subtitle streams 2 (mov_text, eng), 4 (eia_608, CC1)"},
		{subtitlesLeftOutLine([]*ffmpeg.FFProbeBinaryStream{ttml}),
			"\tLeft out of the output, Matroska not holding its codec and no conversion keeping its text: the original file's subtitle stream 3 (ttml, fra)"},
		{subtitlesLeftOutLine([]*ffmpeg.FFProbeBinaryStream{ttml, unknown}),
			"\tLeft out of the output, Matroska not holding their codecs and no conversion keeping their text: the original file's subtitle streams 3 (ttml, fra), 5 (wvtt)"},
	} {
		if tc.got != tc.want {
			t.Errorf("\n got %q\nwant %q", tc.got, tc.want)
		}
	}
}

// movTextCues are the cues of the mov_text stream of movTextSource, as SubRip: a cue on two lines
// and accented letters among them, the times on the millisecond.
const movTextCues = "1\n00:00:00,125 --> 00:00:00,375\nFirst cue\n\n" +
	"2\n00:00:00,500 --> 00:00:00,875\nSecond cue\non two lines, accentuée\n\n"

// movTextSource writes an MP4 file of the clip given, as a phone or a web download gives one: MPEG-4
// video, AAC audio, and a mov_text subtitle stream of movTextCues declaring English, which ffmpeg's
// Matroska muxer refuses.
func movTextSource(t *testing.T, clip string) string {
	t.Helper()
	dir := t.TempDir()
	srt := filepath.Join(dir, "cues.srt")
	if err := os.WriteFile(srt, []byte(movTextCues), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "source.mp4")
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", clip, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1", "-i", srt,
		"-map", "0:v", "-map", "1:a", "-map", "2:s", "-c:v", "mpeg4", "-q:v", "2", "-c:a", "aac", "-c:s", "mov_text",
		"-metadata:s:s:0", "language=eng", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to create the source: %s\n%s", err, output)
	}
	if got := fileStreams(t, path); !slices.Equal(got, []string{"mpeg4,video", "aac,audio", "mov_text,subtitle"}) {
		t.Fatalf("expected MPEG-4, AAC and mov_text in the source, got %v", got)
	}
	return path
}

// movTextLine is the line the remux prints of the source's mov_text stream.
const movTextLine = "\tConverted to SubRip, Matroska not holding its codec: the original file's subtitle stream 2 (mov_text, eng)\n"

// outputCues returns the cues of the first subtitle stream of the file, as SubRip, and its language.
func outputCues(t *testing.T, path string) (cues, language string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path,
		"-map", "0:s:0", "-c", "copy", "-f", "srt", "-").Output()
	if err != nil {
		t.Fatalf("failed to read the subtitles of %s: %s", path, err)
	}
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	for _, stream := range stats.Streams {
		if stream.CodecType == "subtitle" {
			return string(output), stream.Tags["language"]
		}
	}
	return string(output), ""
}

// TestEncodeConvertsMovText runs encode for real (libx265, scratch cache and temporary directories)
// on an MP4 source holding a mov_text subtitle stream: it completes, its output holding the encoded
// video, the source's audio and the subtitles as SubRip, with the source's cues to the millisecond
// and its language, and the run says so on one line. With the stream copied, the run paid its whole
// search and failed at the remux ("Subtitle codec mov_text (94213) is not supported.", exit status
// 218).
func TestEncodeConvertsMovText(t *testing.T) {
	encodeTools(t)
	source := movTextSource(t, cutsClip(t, 24, map[int]byte{12: 255}))
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, source, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if strings.Count(log, movTextLine) != 1 {
		t.Errorf("expected the line %q once in:\n%s", movTextLine, log)
	}
	if got, want := fileStreams(t, output), []string{"hevc,video", "aac,audio", "subrip,subtitle"}; !slices.Equal(got, want) {
		t.Fatalf("want the output's streams %v, got %v", want, got)
	}
	if cues, language := outputCues(t, output); cues != movTextCues || language != "eng" {
		t.Errorf("the output's subtitles hold\n%q (language %q)\nwant\n%q (language \"eng\")", cues, language, movTextCues)
	}
}

// TestRemuxConvertsMovText runs the remux command for real onto an MP4 original holding a mov_text
// subtitle stream: it completes, its output holding the new video, the original's audio and the
// subtitles as SubRip, with the original's cues to the millisecond and its language, and it says so
// on one line. With the stream copied, the command failed on ffmpeg's exit status 218.
func TestRemuxConvertsMovText(t *testing.T) {
	encodeTools(t)
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	original := movTextSource(t, clip)
	output := filepath.Join(t.TempDir(), "output.mkv")
	log, err := runSptenc(t, nil, "remux", original, clip, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	if strings.Count(log, movTextLine) != 1 {
		t.Errorf("expected the line %q once in:\n%s", movTextLine, log)
	}
	if got, want := fileStreams(t, output), []string{"ffv1,video", "aac,audio", "subrip,subtitle"}; !slices.Equal(got, want) {
		t.Fatalf("want the output's streams %v, got %v", want, got)
	}
	if cues, language := outputCues(t, output); cues != movTextCues || language != "eng" {
		t.Errorf("the output's subtitles hold\n%q (language %q)\nwant\n%q (language \"eng\")", cues, language, movTextCues)
	}
}

// TestRemuxTracksInTmpDir runs the remux command and encode (libx265) for real on an MP4 source holding
// a mov_text subtitle stream, with --debug: its tracks are read first, once, into a directory made
// under --tmp-dir, in the working directory of the run for encode, which is not left there even though
// --debug keeps that one; and the remux waits for no stream without a limit.
func TestRemuxTracksInTmpDir(t *testing.T) {
	encodeTools(t)
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	source := movTextSource(t, clip)
	for _, command := range []string{"remux", "encode"} {
		t.Run(command, func(t *testing.T) {
			work, temporary := t.TempDir(), t.TempDir()
			args := []string{"--" + debugFlagName, command, "--" + tmpDirFlagName, temporary}
			if command == "remux" {
				args = append(args, source, clip)
			} else {
				args = append(args, "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+statsCacheDirFlagName, filepath.Join(work, "cache"),
					"--"+cacheProfileFlagName, "test", source)
			}
			log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, filepath.Join(work, "output.mkv"))...)
			if err != nil {
				t.Fatalf("%s: %s\n%s", command, err, log)
			}
			var read, remux []string
			for line := range strings.Lines(log) {
				if strings.HasPrefix(line, "DEBUG: Read the tracks of the original apart with: ") {
					read = append(read, line)
				}
				if strings.HasPrefix(line, "DEBUG: Remux with: ") {
					remux = append(remux, line)
				}
			}
			if len(read) != 1 || !strings.Contains(read[0], " "+temporary+string(filepath.Separator)) || !strings.Contains(read[0], "sptenc-remux-") {
				t.Errorf("want the tracks read once into a directory of %s, got %q", temporary, read)
			}
			if len(remux) != 1 || strings.Contains(remux[0], "-max_interleave_delta") {
				t.Errorf("want one remux, without -max_interleave_delta, got %q", remux)
			}
			err = filepath.WalkDir(temporary, func(path string, _ os.DirEntry, err error) error {
				if strings.HasPrefix(filepath.Base(path), "sptenc-remux-") {
					t.Errorf("%s is left", path)
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}
