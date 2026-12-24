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

// TestDataStreamsLeftOutLine holds the line naming the data streams of the original the remux
// leaves out: each by its index, its codec, the tag of its codec where ffprobe names none (a
// timecode track), and its handler name, whatever the case of the key.
func TestDataStreamsLeftOutLine(t *testing.T) {
	timecode := &ffmpeg.FFProbeBinaryStream{Index: 2, CodecName: "unknown", CodecType: "data", CodecTagString: "tmcd",
		Tags: map[string]string{"handler_name": "TimeCodeHandler"}}
	for _, tc := range []struct {
		streams []*ffmpeg.FFProbeBinaryStream
		want    string
	}{
		{[]*ffmpeg.FFProbeBinaryStream{timecode},
			"\tLeft out of the output, Matroska holding no data streams: the original file's data stream 2 (tmcd, TimeCodeHandler)"},
		{[]*ffmpeg.FFProbeBinaryStream{
			{Index: 1, CodecName: "bin_data", CodecType: "data", CodecTagString: "[6][0][0][0]"},
			{Index: 3, CodecType: "data", CodecTagString: "gpmd", Tags: map[string]string{"HANDLER_NAME": "GoPro MET"}},
			{Index: 4, CodecType: "data", CodecTagString: "[0][0][0][0]"},
		}, "\tLeft out of the output, Matroska holding no data streams: the original file's data streams 1 (bin_data), 3 (gpmd, GoPro MET), 4"},
	} {
		if got := dataStreamsLeftOutLine(tc.streams); got != tc.want {
			t.Errorf("\n got %q\nwant %q", got, tc.want)
		}
	}
}

// timecodeSource writes a MOV file of the clip given, as a ProRes master is: ProRes video, PCM
// audio, and the timecode track (tmcd) ffmpeg writes into a MOV file given a timecode, its third
// stream, which ffmpeg's Matroska muxer refuses.
func timecodeSource(t *testing.T, clip string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.mov")
	if output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", clip, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1",
		"-map", "0:v", "-map", "1:a", "-c:v", "prores_ks", "-c:a", "pcm_s16le", "-timecode", "01:00:00:00", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to create the source: %s\n%s", err, output)
	}
	// ffprobe names no codec for a timecode track: its tag tells it, which timecodeLine names
	if got := fileStreams(t, path); !slices.Equal(got, []string{"prores,video", "pcm_s16le,audio", ",data"}) {
		t.Fatalf("expected ProRes, PCM and a timecode track in the source, got %v", got)
	}
	return path
}

// timecodeLine is the line the remux prints of the source's timecode track.
const timecodeLine = "\tLeft out of the output, Matroska holding no data streams: the original file's data stream 2 (tmcd, TimeCodeHandler)\n"

// fileStreams returns the codec name and type of each stream of the file, as sptenc reads them:
// ffprobe 9.0.2 also lists the timecode track of a MOV file in a stream group, which its csv
// output prints among the streams.
func fileStreams(t *testing.T, path string) []string {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	var streams []string
	for _, stream := range stats.Streams {
		streams = append(streams, string(stream.CodecName)+","+stream.CodecType)
	}
	return streams
}

// TestEncodeLeavesOutDataStreams runs encode for real (libx265, scratch cache and temporary
// directories) on a MOV source holding a timecode track: it completes, its output holding the
// encoded video and the source's audio (PCM, encoded to FLAC) and no data stream, and the run says
// on one line that the timecode track was left out. With the track copied, the run paid its whole
// search and failed at the remux on ffmpeg's exit status 234, leaving an output ffprobe could not
// read, which refused the next run on the same output.
func TestEncodeLeavesOutDataStreams(t *testing.T) {
	encodeTools(t)
	source := timecodeSource(t, cutsClip(t, 24, map[int]byte{12: 255}))
	work := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, source, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if strings.Count(log, timecodeLine) != 1 {
		t.Errorf("expected the line %q once in:\n%s", timecodeLine, log)
	}
	if got, want := fileStreams(t, output), []string{"hevc,video", "flac,audio"}; !slices.Equal(got, want) {
		t.Errorf("want the output's streams %v, got %v", want, got)
	}
}

// TestRemuxLeavesOutDataStreams runs the remux command for real onto a MOV original holding a
// timecode track: it completes, its output holding the new video and the original's audio and no
// data stream, and it says on one line that the timecode track was left out. With the track
// copied, the command failed on ffmpeg's exit status 234 and left an output ffprobe could not read.
func TestRemuxLeavesOutDataStreams(t *testing.T) {
	encodeTools(t)
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	original := timecodeSource(t, clip)
	output := filepath.Join(t.TempDir(), "output.mkv")
	log, err := runSptenc(t, nil, "remux", original, clip, output)
	if err != nil {
		t.Fatalf("remux: %s\n%s", err, log)
	}
	if strings.Count(log, timecodeLine) != 1 {
		t.Errorf("expected the line %q once in:\n%s", timecodeLine, log)
	}
	if got, want := fileStreams(t, output), []string{"ffv1,video", "pcm_s16le,audio"}; !slices.Equal(got, want) {
		t.Errorf("want the output's streams %v, got %v", want, got)
	}
	if _, err = os.Stat(output); err != nil {
		t.Errorf("want the output written: %s", err)
	}
}
