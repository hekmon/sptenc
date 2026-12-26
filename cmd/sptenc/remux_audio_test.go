package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestAudioLines holds the lines naming the audio streams of the original the remux converts and those
// it leaves out, in the singular and the plural.
func TestAudioLines(t *testing.T) {
	lpcm := &ffmpeg.FFProbeBinaryStream{Index: 1, CodecName: "pcm_bluray", CodecType: "audio", Tags: map[string]string{"language": "eng"}}
	float := &ffmpeg.FFProbeBinaryStream{Index: 2, CodecName: "pcm_f32be", CodecType: "audio", Tags: map[string]string{"title": "Mix"}}
	ac4 := &ffmpeg.FFProbeBinaryStream{Index: 3, CodecName: "ac4", CodecType: "audio"}
	smv := &ffmpeg.FFProbeBinaryStream{Index: 5, CodecName: "smv", CodecType: "audio"}
	unknown := &ffmpeg.FFProbeBinaryStream{Index: 4, CodecType: "audio", CodecTagString: "zzzz"}
	for _, tc := range []struct{ got, want string }{
		{audioConvertedLine([]ffmpeg.RemuxAudioConversion{{Stream: lpcm, Encoder: "flac"}}),
			"\tConverted without loss, Matroska not holding its codec: the original file's audio stream 1 (pcm_bluray, eng) to flac"},
		{audioConvertedLine([]ffmpeg.RemuxAudioConversion{{Stream: lpcm, Encoder: "flac"}, {Stream: float, Encoder: "pcm_f32le"}}),
			"\tConverted without loss, Matroska not holding their codecs: the original file's audio streams 1 (pcm_bluray, eng) to flac, 2 (pcm_f32be, Mix) to pcm_f32le"},
		{audioConvertedLine([]ffmpeg.RemuxAudioConversion{{Stream: lpcm, Encoder: "flac"}, {Stream: smv, Encoder: "flac"}}), // smv is lossy
			"\tConverted, Matroska not holding their codecs: the original file's audio streams 1 (pcm_bluray, eng) to flac, 5 (smv) to flac"},
		{audioRefusedLine([]*ffmpeg.FFProbeBinaryStream{ac4}, false),
			"WARNING: left out of the output, Matroska not holding its codec and ffmpeg not decoding it: the original file's audio stream 3 (ac4)"},
		{audioRefusedLine([]*ffmpeg.FFProbeBinaryStream{ac4, unknown}, true),
			"WARNING: to be left out of the output, Matroska not holding their codecs and ffmpeg not decoding them: the original file's audio streams 3 (ac4), 4 (zzzz)"},
		{audioSilentLine([]*ffmpeg.FFProbeBinaryStream{ac4}),
			"\tLeft out of the output, holding no sound: the original file's audio stream 3 (ac4)"},
		{audioUnreadLine([]*ffmpeg.FFProbeBinaryStream{lpcm, ac4}),
			"WARNING: left out of the output, their packets not found, the search for them having failed: the original file's audio streams 1 (pcm_bluray, eng), 3 (ac4)"},
	} {
		if tc.got != tc.want {
			t.Errorf("\n got %q\nwant %q", tc.got, tc.want)
		}
	}
}

// TestAllAudioTracksPCM holds which audio is taken for PCM, a Blu-ray's and a DVD's among it.
func TestAllAudioTracksPCM(t *testing.T) {
	for _, tc := range []struct {
		codecs string
		want   bool
	}{
		{"", false}, {"pcm_s16le pcm_s24le", true}, {"pcm_bluray", true}, {"pcm_dvd pcm_s16le", true}, {"pcm_bluray ac3", false}, {"pcm_f32be", false},
	} {
		stats := ffmpeg.FFProbeStats{Streams: []*ffmpeg.FFProbeBinaryStream{{CodecType: "video", CodecName: "h264"}}}
		for _, codec := range strings.Fields(tc.codecs) {
			stats.Streams = append(stats.Streams, &ffmpeg.FFProbeBinaryStream{CodecType: "audio", CodecName: ffmpeg.CodecName(codec)})
		}
		if got := AllAudioTracksPCM(stats); got != tc.want {
			t.Errorf("%q: got %t, want %t", tc.codecs, got, tc.want)
		}
	}
}

// audioSource writes a file of the clip given, its video coded as a disc's or a broadcast's
// (MPEG-2), with the audio streams the options describe, and returns its path.
func audioSource(t *testing.T, clip, name string, options ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	args := append([]string{"-loglevel", "error", "-nostdin", "-y", "-i", clip}, options...)
	args = append(args, "-c:v", "mpeg2video", "-q:v", "2", "-bf", "2", "-max_interleave_delta", "0", path)
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Fatalf("failed to create the source: %s\n%s", err, output)
	}
	return path
}

// blurayAudio describes the audio of a Blu-ray for audioSource: LPCM of 24 bits, and AC-3.
var blurayAudio = []string{"-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:amplitude=0.4:seed=1:duration=1",
	"-map", "0", "-map", "1", "-map", "1", "-c:a:0", "pcm_bluray", "-filter:a:0", "aformat=sample_fmts=s32:channel_layouts=5.1(side)",
	"-c:a:1", "ac3", "-metadata:s:a:0", "language=eng"}

// blurayLine is the line the remux prints of the LPCM of blurayAudio.
const blurayLine = "\tConverted without loss, Matroska not holding its codec: the original file's audio stream 1 (pcm_bluray, eng) to flac\n"

// audioSamples returns the MD5 of the samples of an audio stream of a file.
func audioSamples(t *testing.T, path, stream string) string {
	t.Helper()
	sum, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", stream,
		"-c:a", "pcm_s32le", "-f", "md5", "-").Output()
	if err != nil {
		t.Fatalf("failed to decode the stream %s of %s: %s", stream, path, err)
	}
	return string(sum)
}

// TestEncodeConvertsBlurayAudio runs encode for real (libx265, scratch cache and temporary directories)
// on an M2TS source holding the LPCM of a Blu-ray and AC-3: it completes, the LPCM as FLAC, the
// source's samples, the AC-3 copied, and the run says so on one line. With the LPCM copied, the run
// paid its whole search and failed at the remux ("No wav codec tag found for codec pcm_bluray", exit
// status 234).
func TestEncodeConvertsBlurayAudio(t *testing.T) {
	encodeTools(t)
	source := audioSource(t, cutsClip(t, 24, map[int]byte{12: 255}), "source.m2ts", blurayAudio...)
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, source, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if strings.Count(log, blurayLine) != 1 || strings.Contains(log, "left out") {
		t.Errorf("expected the line %q once and nothing left out in:\n%s", blurayLine, log)
	}
	if got, want := fileStreams(t, output), []string{"hevc,video", "flac,audio", "ac3,audio"}; !slices.Equal(got, want) {
		t.Fatalf("want the output's streams %v, got %v", want, got)
	}
	if audioSamples(t, output, "0:1") != audioSamples(t, source, "0:1") {
		t.Error("the FLAC of the output does not hold the samples of the source")
	}
}

// TestEncodePreSplitAudioOfTheOriginal runs encode for real (libx265) on a pre-split directory whose
// original file is a MOV file holding big-endian floats and a track of a codec ffmpeg does not decode
// (AC-4, by its sample entry): the floats come out as little-endian ones, the other track is left out,
// said before the search and at the remux.
func TestEncodePreSplitAudioOfTheOriginal(t *testing.T) {
	encodeTools(t)
	clip := cutsClip(t, 24, nil)
	segments := filepath.Join(t.TempDir(), "segments")
	if err := os.Mkdir(segments, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(clip, filepath.Join(segments, "seg_0.mkv")); err != nil {
		t.Fatal(err)
	}
	original := audioSource(t, filepath.Join(segments, "seg_0.mkv"), "original.mov", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1",
		"-map", "0", "-map", "1", "-map", "1", "-c:a:0", "pcm_f32be", "-c:a:1", "pcm_s16le")
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte("sowt")) != 1 {
		t.Fatal("the sample entry of the second track is not named once: the case is not made")
	}
	if err = os.WriteFile(original, bytes.Replace(data, []byte("sowt"), []byte("ac-4"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+originalFileFlagName, original,
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, segments, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	const rest = "left out of the output, Matroska not holding its codec and ffmpeg not decoding it: the original file's audio stream 2 (ac4"
	planned, done := strings.Index(log, "WARNING: to be "+rest), strings.Index(log, "WARNING: "+rest)
	if search := strings.Index(log, "Finding optimal QP"); planned < 0 || search < planned || done < search {
		t.Errorf("expected the track left out said before the search (at %d, the search at %d) and at the remux (at %d) in:\n%s", planned, search, done, log)
	}
	if line := "\tConverted without loss, Matroska not holding its codec: the original file's audio stream 1 (pcm_f32be) to pcm_f32le\n"; strings.Count(log, line) != 1 {
		t.Errorf("expected the line %q once in:\n%s", line, log)
	}
	if got, want := fileStreams(t, output), []string{"hevc,video", "pcm_f32le,audio"}; !slices.Equal(got, want) {
		t.Fatalf("want the output's streams %v, got %v", want, got)
	}
}

// TestWarnAudioRefusedSaysItReads: an MPEG-TS file whose second audio track starts 12 s in is said read
// whole before the search, and nothing is said to be left out; one with nothing to look for says nothing.
func TestWarnAudioRefusedSaysItReads(t *testing.T) {
	clip := cutsClip(t, 24, nil)
	audio := []string{"-stream_loop", "14", "-i", clip, "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=14"}
	for name, tc := range map[string]struct {
		at, want string
	}{"late.ts": {"12", wholeFileReadLine + "\n"}, "start.ts": {"0", ""}} {
		source := audioSource(t, clip, name, slices.Concat(audio, []string{"-itsoffset", tc.at, "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1",
			"-map", "1", "-map", "2", "-map", "3", "-c:a:0", "mp2", "-c:a:1", "ac3"})...)
		stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: source})
		if err != nil {
			t.Fatal(err)
		}
		var said bytes.Buffer
		if err = warnAudioRefused(t.Context(), &said, source, stats, false); err != nil || said.String() != tc.want {
			t.Errorf("%s: said %q (%v), want %q", name, said.String(), err, tc.want)
		}
	}
}

// TestRemuxAudio runs the remux command for real onto originals holding the LPCM of a Blu-ray, alone
// and asked to FLAC, and an audio track starting 12 s in: the LPCM comes out as FLAC, said converted
// when the command was not asked for it, and the late track is in the output, the file said read whole.
func TestRemuxAudio(t *testing.T) {
	clip := cutsClip(t, 24, nil)
	bluray := audioSource(t, clip, "bluray.m2ts", blurayAudio...)
	lpcm := audioSource(t, clip, "lpcm.m2ts", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1", "-map", "0", "-map", "1", "-c:a", "pcm_bluray", "-ac", "2")
	late := audioSource(t, clip, "late.ts", "-stream_loop", "14", "-i", clip, "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=14",
		"-itsoffset", "12", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1", "-map", "1", "-map", "2", "-map", "3", "-c:a:0", "mp2", "-c:a:1", "ac3")
	for _, tc := range []struct {
		name, original string
		flags          []string
		streams        []string
		line           string // printed once, "" for no line of the audio at all
	}{
		{"LPCM and AC-3", bluray, nil, []string{"ffv1,video", "flac,audio", "ac3,audio"}, blurayLine},
		{"LPCM asked to FLAC", lpcm, []string{"--" + encodeToFLACFlagName}, []string{"ffv1,video", "flac,audio"}, ""},
		{"a track starting late", late, nil, []string{"ffv1,video", "mp2,audio", "ac3,audio"}, wholeFileReadLine + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output.mkv")
			log, err := runSptenc(t, nil, slices.Concat([]string{"remux"}, tc.flags, []string{tc.original, clip, output})...)
			if err != nil {
				t.Fatalf("remux: %s\n%s", err, log)
			}
			if tc.line != "" && strings.Count(log, tc.line) != 1 || tc.line == "" && (strings.Contains(log, "audio") || strings.Contains(log, "WARNING")) {
				t.Errorf("expected the line %q once, nothing of the audio when empty, in:\n%s", tc.line, log)
			}
			if got := fileStreams(t, output); !slices.Equal(got, tc.streams) {
				t.Fatalf("want the output's streams %v, got %v", tc.streams, got)
			}
		})
	}
}
