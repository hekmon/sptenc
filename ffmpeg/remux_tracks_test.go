package ffmpeg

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
	"time"
)

// peakMemory gives the largest resident memory a process that ended had, in kB: set where the system
// tells it in that unit, Linux, nil elsewhere.
var peakMemory func(*os.ProcessState) int64

// remuxTracksClip writes one of the clips of the originals of the tests here, 30 s of small video,
// of AC-3 or of a subtitle file given its lines, and returns its path.
func remuxTracksClip(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	line := func(start, end float64) string {
		stamp := func(at float64) string {
			return fmt.Sprintf("00:00:%02d,%03d", int(at), int(at*1000+0.5)%1000)
		}
		return stamp(start) + " --> " + stamp(end) + "\nline\n\n"
	}
	var lines string
	switch name {
	case "video.mkv":
		remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=24000/1001", "-t", "30", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "10", path)
		return path
	case "audio.mka":
		remuxStartRun(t, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "30", "-c:a", "ac3", path)
		return path
	case "full.srt":
		for k := range 14 {
			lines += strconv.Itoa(k+1) + "\n" + line(1.125+2*float64(k), 2.5+2*float64(k))
		}
	case "forced.srt":
		lines = "1\n" + line(1.017, 2) + "2\n" + line(3.333, 4)
	case "long.srt": // a line shown for most of the clip, others during it
		lines = "1\n" + line(1, 28) + "2\n" + line(2, 3) + "3\n" + line(5, 6) + "4\n" + line(15, 16)
	case "pictures.sup": // subtitles of a Blu-ray showing nothing, at 0: a composition without an object, and its end
		lines = "PG" + strings.Repeat("\x00", 8) + "\x16\x00\x0b" + "\x07\x80\x04\x38\x10\x00\x00\x80\x00\x00\x00" +
			"PG" + strings.Repeat("\x00", 8) + "\x80\x00\x00"
	case "font.ttf":
		lines = "not a font"
	default:
		t.Fatalf("no clip named %s", name)
	}
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// remuxTracksPackets returns the packets of a file in the order it holds them: the time of each, and
// what a remux must keep of it, its timestamps, its duration, its flags, its size and its checksum.
func remuxTracksPackets(t *testing.T, path string) (times []float64, packets []string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), FFProbeBinary, "-v", "error", "-show_entries",
		"packet=pts_time,stream_index,dts_time,duration_time,size,flags,data_hash", "-show_data_hash", "md5", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %s", path, err)
	}
	for line := range strings.Lines(string(output)) {
		packets = append(packets, strings.TrimSpace(line))
		at, err := strconv.ParseFloat(strings.Split(line, ",")[1], 64)
		if err != nil {
			t.Fatalf("a packet without a time: %q", line)
		}
		times = append(times, at)
	}
	return
}

// TestRemuxSwapVideoTracks remuxes for real originals of 30 s whose tracks do not go together (ending
// early, starting late, holding nothing for a while, or nothing), and holds the output to the packets
// ffmpeg writes waiting for every track without a limit (-max_interleave_delta 0, which keeps in memory
// what follows the end of a track): the same, in every stream, with the same tags; to their order,
// none being written after another shown half a second later; and the command to no longer waiting so.
// Given ffmpeg's own limit alone, the original being the first input of every track, the video came up
// to 20 s after the audio on them. Nothing is left in the temporary directory.
func TestRemuxSwapVideoTracks(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	drop := func(stream, when string) []string { return []string{"-bsf:" + stream, "noise=drop='" + when + "'"} }
	font := []string{"-attach", remuxTracksClip(t, dir, "font.ttf"), "-metadata:s:t:0", "mimetype=font/ttf"}
	for _, tc := range []struct {
		name, file string
		clips      []string // a clip, "@" and its start when it is not 0
		options    []string // of the original
		apart      int      // the inputs beside the original and the new video
	}{
		{"subtitles and a font", "film.mkv", []string{"video.mkv", "audio.mka", "audio.mka", "full.srt", "forced.srt"},
			slices.Concat(font, []string{"-metadata:s:s:1", "language=fra", "-metadata:s:s:1", "title=Forced", "-disposition:s:1", "forced"}), 3},
		{"a font alone", "font.mkv", []string{"video.mkv", "audio.mka"}, font, 1},
		{"one audio stream ending early", "early.mkv", []string{"video.mkv", "audio.mka", "audio.mka"}, drop("a:1", "gt(pts*tb,4)"), 1},
		{"one starting late, before the other", "late.mkv", []string{"video.mkv", "audio.mka", "audio.mka"}, drop("a:0", "lt(pts*tb,16.4)"), 1},
		{"one with a hole", "hole.mkv", []string{"video.mkv", "audio.mka", "audio.mka"}, drop("a:1", "between(pts*tb,4,24)"), 1},
		{"audio and subtitles without a packet", "empty.mkv", []string{"video.mkv", "audio.mka", "audio.mka", "audio.mka", "full.srt", "forced.srt"},
			slices.Concat(drop("a:0", "1"), drop("a:2", "1"), drop("s:0", "1")), 3},
		{"a line shown during others", "long.mkv", []string{"video.mkv", "audio.mka", "long.srt"}, nil, 1},
		{"subtitles of pictures", "picture.mkv", []string{"video.mkv", "audio.mka", "pictures.sup@12.345"}, nil, 1},
		{"timed text of MP4, and audio ending early", "text.mp4", []string{"video.mkv", "audio.mka", "audio.mka", "full.srt", "forced.srt"},
			slices.Concat(drop("a:1", "gt(pts*tb,4)"), []string{"-c:s", "mov_text"}), 3},
		{"the video starting late", "video.mp4", []string{"video.mkv@17.25", "audio.mka", "audio.mka"}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			original := filepath.Join(work, tc.file)
			args := []string{}
			for _, clip := range tc.clips {
				name, at, _ := strings.Cut(clip, "@")
				if at != "" {
					args = append(args, "-itsoffset", at)
				}
				args = append(args, "-i", remuxTracksClip(t, dir, name))
			}
			for i := range tc.clips {
				args = append(args, "-map", strconv.Itoa(i))
			}
			remuxStartRun(t, slices.Concat(args, []string{"-c", "copy"}, tc.options, []string{"-max_interleave_delta", "0", original})...)
			newVideo, output, reference := remuxTracksClip(t, dir, "video.mkv"), filepath.Join(work, "output.mkv"), filepath.Join(work, "reference.mkv")
			temporary := t.TempDir()
			var command string
			if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: output, TempDir: temporary,
				RuntimeError: func(err error) { t.Errorf("runtime error: %s", err) },
				Debug: func(msg string) {
					if rest, ok := strings.CutPrefix(msg, "Remux with: "); ok {
						command = rest
					}
				}}); err != nil {
				t.Fatalf("remux: %s", err)
			}
			if strings.Contains(command, "-max_interleave_delta") || strings.Count(command, " -i ") != 2+tc.apart {
				t.Errorf("want no -max_interleave_delta and %d inputs: %s", 2+tc.apart, command)
			}
			if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
				t.Errorf("%d entries left in the temporary directory (%v)", len(left), err)
			}
			subtitles := "copy"
			if strings.HasSuffix(tc.file, ".mp4") {
				subtitles = "srt"
			}
			remuxTracksReference(t, original, newVideo, reference, subtitles)
			times, got := remuxTracksPackets(t, output)
			_, want := remuxTracksPackets(t, reference)
			if behind := remuxTracksBehind(times); behind > 0.5 {
				t.Errorf("a packet is written after another shown %.3f s later", behind)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%d packets, not those of the reference (%d):\n%s", len(got), len(want), remuxTracksDifference(got, want))
			}
			if got, want := remuxTracksStreams(t, output), remuxTracksStreams(t, reference); got != want {
				t.Errorf("the streams of the output:\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// remuxTracksReference writes what ffmpeg makes of an original and its new video, waiting for every
// track without a limit, the subtitles in the codec given.
func remuxTracksReference(t *testing.T, original, newVideo, reference, subtitles string) {
	t.Helper()
	args := []string{"-i", original, "-i", newVideo, "-map", "1:V", "-map", "0", "-map", "-0:v", "-c", "copy", "-c:s", subtitles, "-max_interleave_delta", "0"}
	remuxStartRun(t, slices.Concat(args, remuxVideoDelayArgs(videoGap(t, original), false), []string{reference})...)
}

// TestRemuxSwapVideoBlurayPackets remuxes for real originals whose Blu-ray subtitles, four display sets
// of three segments, are not packed a set a packet: a packet a segment in an M2TS file, as ffmpeg writes
// it from a .sup file; in Matroska, a set without its END segment, and two sets in one packet, written
// over the bytes of a regular file, which is all ffmpeg writes. The output holds the packets ffmpeg makes
// of them, each once. Counted before the muxer of the file they are read from packs them again, the lines
// were written twice from the M2TS file, one was added without the END segment, and one lost with the two
// sets.
func TestRemuxSwapVideoBlurayPackets(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	segment := func(kind byte, data []byte) []byte {
		return append(binary.BigEndian.AppendUint16([]byte{kind}, uint16(len(data))), data...)
	}
	composition := func(set byte) []byte { // showing nothing
		return segment(0x16, []byte{7, 0x80, 4, 0x38, 0x10, 0, set, 0x80, 0, 0, 0})
	}
	end := segment(0x80, nil)
	// a segment of no meaning, as long as an END segment and a composition
	filler := func(set byte) []byte {
		return segment(0x17, bytes.Repeat([]byte{0xA0 + set}, len(end)+len(composition(set))-3))
	}
	dir := t.TempDir()
	var pictures []byte
	for set := range byte(4) {
		for _, data := range [][]byte{composition(set), filler(set), end} {
			pictures = binary.BigEndian.AppendUint32(append(pictures, "PG"...), (2+3*uint32(set))*90000)
			pictures = append(append(pictures, 0, 0, 0, 0), data...)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "sets.sup"), pictures, 0o644); err != nil {
		t.Fatal(err)
	}
	newVideo := remuxTracksClip(t, dir, "video.mkv")
	for _, tc := range []struct {
		name, file string
		from, to   []byte // the bytes of the file replaced
		packets    [2]int // of the subtitles, in the original and in the output
	}{
		{"a packet a segment", "segments.m2ts", nil, nil, [2]int{12, 4}},
		{"a set a packet", "sets.mkv", nil, nil, [2]int{4, 4}},
		{"a set without its END segment", "noend.mkv", slices.Concat(filler(1), end), slices.Concat(filler(1), segment(0x17, nil)), [2]int{4, 3}},
		{"two sets in one packet", "two.mkv", filler(1), slices.Concat(end, composition(9)), [2]int{4, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			original, output, reference := filepath.Join(work, tc.file), filepath.Join(work, "output.mkv"), filepath.Join(work, "reference.mkv")
			remuxStartRun(t, "-i", newVideo, "-i", remuxTracksClip(t, dir, "audio.mka"), "-i", filepath.Join(dir, "sets.sup"),
				"-map", "0", "-map", "1", "-map", "2", "-c", "copy", original)
			if tc.from != nil {
				content, err := os.ReadFile(original)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Count(content, tc.from) != 1 || len(tc.from) != len(tc.to) {
					t.Fatalf("% x is %d times in the original, to be replaced by % x", tc.from, bytes.Count(content, tc.from), tc.to)
				}
				if err = os.WriteFile(original, bytes.Replace(content, tc.from, tc.to, 1), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: output, TempDir: work,
				RuntimeError: func(err error) { t.Errorf("runtime error: %s", err) }}); err != nil {
				t.Fatalf("remux: %s", err)
			}
			remuxTracksReference(t, original, newVideo, reference, "copy")
			got := [2]int{len(remuxStartTimes(t, t.Context(), original, "s:0", "packet=pts_time")), len(remuxStartTimes(t, t.Context(), output, "s:0", "packet=pts_time"))}
			if got != tc.packets {
				t.Errorf("want %d packets of subtitles in the original and %d in the output, got %d", tc.packets[0], tc.packets[1], got)
			}
			_, packets := remuxTracksPackets(t, output)
			_, want := remuxTracksPackets(t, reference)
			slices.Sort(packets)
			slices.Sort(want)
			if !slices.Equal(packets, want) {
				t.Errorf("%d packets, not those of the reference (%d):\n%s", len(packets), len(want), remuxTracksDifference(packets, want))
			}
		})
	}
}

// remuxTracksBehind returns the longest time a packet is written after one shown later, in seconds.
func remuxTracksBehind(times []float64) (behind float64) {
	latest := math.Inf(-1)
	for _, at := range times {
		latest = max(latest, at)
		behind = max(behind, latest-at)
	}
	return
}

// TestRemuxSwapVideoLastLine remuxes for real an original of 30 s whose forced subtitles end at 4 s,
// with a muxer slower than the inputs, which a filter keeps busy at each packet of audio: the last line
// of each subtitle stream is in its place and not after what is shown later, and no line is there
// twice. Without the packet that follows the last line in its input (see readApart), it was written
// 17 s late.
func TestRemuxSwapVideoLastLine(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	original, newVideo := filepath.Join(dir, "original.mkv"), remuxTracksClip(t, dir, "video.mkv")
	var args []string
	for _, name := range []string{"video.mkv", "audio.mka", "audio.mka", "full.srt", "forced.srt", "long.srt"} {
		args = append(args, "-i", remuxTracksClip(t, dir, name))
	}
	for i := range len(args) / 2 {
		args = append(args, "-map", strconv.Itoa(i))
	}
	remuxStartRun(t, append(args, "-c", "copy", "-max_interleave_delta", "0", original)...)
	_, want := remuxTracksPackets(t, original)
	slices.Sort(want)
	for i := range 3 {
		output := filepath.Join(dir, fmt.Sprintf("output%d.mkv", i))
		if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: output, TempDir: dir,
			RuntimeError: func(err error) { t.Errorf("runtime error: %s", err) },
			// options of the output, as the tags are: a loop of nothing in the thread of the muxer
			Tags: []string{"-bsf:a", `setts=pts=PTS+st(0\,0)*while(lt(ld(0)\,5000)\,st(0\,ld(0)+1)):dts=DTS`},
		}); err != nil {
			t.Fatalf("remux: %s", err)
		}
		times, got := remuxTracksPackets(t, output)
		if behind := remuxTracksBehind(times); behind > 0.5 {
			t.Errorf("a packet is written after another shown %.3f s later", behind)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%d packets, not those of the original (%d):\n%s", len(got), len(want), remuxTracksDifference(got, want))
		}
	}
}

// videoGap returns how long after its file the video of an original starts.
func videoGap(t *testing.T, path string) time.Duration {
	t.Helper()
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	gap, _ := stats.StreamStartInFile(stats.VideoTrackSkippingCovers())
	return gap
}

// remuxTracksDifference returns the first packets of two sorted lists that the other does not hold.
func remuxTracksDifference(got, want []string) string {
	var lines []string
	for _, list := range []struct {
		name     string
		of, from []string
	}{{"only in the output", got, want}, {"only in the reference", want, got}} {
		for _, packet := range list.of {
			if _, found := slices.BinarySearch(list.from, packet); !found && len(lines) < 8 {
				lines = append(lines, list.name+": "+packet)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// remuxTracksStreams returns the codec, the dispositions and the tags of every stream of a file.
func remuxTracksStreams(t *testing.T, path string) string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), FFProbeBinary, "-v", "error", "-show_entries",
		"stream=index,codec_type,codec_name:stream_disposition:stream_tags", "-of", "compact", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %s", path, err)
	}
	return string(output)
}

// TestRemuxSwapVideoMemory holds the memory of the remux to a bound under the size of its output: 48 s
// of new video at 20 Mb/s, 114 MiB, onto two audio streams, subtitles all along and forced ones of two
// lines in the first seconds. Every ffmpeg the remux runs is started through a fake that writes the
// largest resident memory it had: 63 MB for the largest, 10 s of the output held, where it was 159 MB
// with every packet waiting for one of the forced subtitles. The rate is held by the noise of its
// pictures. Linux alone, which tells that memory of a process that ended.
func TestRemuxSwapVideoMemory(t *testing.T) {
	if peakMemory == nil {
		t.Skip("the memory of a process that ended is not told here")
	}
	real, err := exec.LookPath(FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	if _, err = exec.LookPath(FFProbeBinary); err != nil {
		t.Skipf("%s not found: %s", FFProbeBinary, err)
	}
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24,noise=alls=60:allf=t", "-t", "4", "-c:v", "mpeg2video", "-g", "24", "-bf", "2",
		"-b:v", "20M", "-minrate", "20M", "-maxrate", "20M", "-bufsize", "8M", path("4s.mkv"))
	remuxStartRun(t, "-stream_loop", "11", "-i", path("4s.mkv"), "-c", "copy", path("new.mkv"))
	if info, err := os.Stat(path("new.mkv")); err != nil || info.Size() < 110e6 {
		t.Fatalf("the new video is not of the size the test needs: %v, %v", info, err)
	}
	remuxStartRun(t, "-stream_loop", "1", "-i", remuxTracksClip(t, dir, "video.mkv"), "-stream_loop", "1", "-i", remuxTracksClip(t, dir, "audio.mka"),
		"-i", remuxTracksClip(t, dir, "full.srt"), "-i", remuxTracksClip(t, dir, "forced.srt"),
		"-map", "0", "-map", "1", "-map", "1", "-map", "2", "-map", "3", "-c", "copy", "-t", "48", "-max_interleave_delta", "0", path("original.mkv"))
	useFakeFFmpeg(t, fakeFFmpegPeak, real)
	peaks := path("peaks")
	t.Setenv(fakeFFmpegPeaksEnv, peaks)
	if err = RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: path("original.mkv"), NewVideoFile: path("new.mkv"), OutputFilePath: path("output.mkv"),
		TempDir: dir, RuntimeError: func(err error) { t.Errorf("runtime error: %s", err) }}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	lines, err := os.ReadFile(peaks)
	if err != nil {
		t.Fatal(err)
	}
	var largest int64
	for _, line := range strings.Fields(string(lines)) {
		peak, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		largest = max(largest, peak>>10)
	}
	t.Logf("peak memory: %d MB", largest)
	if largest == 0 || largest > 110 {
		t.Errorf("peak memory of %d MB, want 110 at most, the output holding 114 MiB of video", largest)
	}
}

// TestRemuxSwapVideoTracksFailed: an original whose tracks can not be read apart, the temporary
// directory not being there, ffmpeg failing that read or ffprobe the count of the lines, is remuxed all the same, every packet waiting
// for one of each track, the reason said once; the output holds the streams it holds otherwise, its
// timed text converted.
func TestRemuxSwapVideoTracksFailed(t *testing.T) {
	real, err := exec.LookPath(FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	if _, err := exec.LookPath(FFProbeBinary); err != nil {
		t.Skipf("%s not found: %s", FFProbeBinary, err)
	}
	dir := t.TempDir()
	original := filepath.Join(dir, "original.mp4")
	remuxStartRun(t, "-i", remuxTracksClip(t, dir, "video.mkv"), "-i", remuxTracksClip(t, dir, "audio.mka"), "-i", remuxTracksClip(t, dir, "forced.srt"),
		"-map", "0", "-map", "1", "-map", "1", "-map", "2", "-c", "copy", "-c:s", "mov_text", original)
	remux := func(t *testing.T, temporary string) (output, command string, said []string) {
		output = filepath.Join(t.TempDir(), "output.mkv")
		if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: filepath.Join(dir, "video.mkv"),
			OutputFilePath: output, TempDir: temporary, RuntimeError: func(err error) { said = append(said, err.Error()) },
			Debug: func(msg string) {
				if strings.HasPrefix(msg, "Remux with: ") {
					command = msg
				}
			}}); err != nil {
			t.Fatalf("remux: %s", err)
		}
		return
	}
	reference, _, said := remux(t, dir)
	if len(said) > 0 {
		t.Fatalf("the remux without a failure said %q", said)
	}
	_, want := remuxTracksPackets(t, reference)
	slices.Sort(want)
	check := func(t *testing.T, temporary, cause string) {
		output, command, said := remux(t, temporary)
		if !strings.Contains(command, "-max_interleave_delta 0") || strings.Count(command, " -i ") != 2 {
			t.Errorf("want -max_interleave_delta 0 and two inputs: %s", command)
		}
		reasons := slices.DeleteFunc(said, func(line string) bool {
			return !strings.HasPrefix(line, "failed to read the tracks of the original file apart, ")
		})
		if len(reasons) != 1 || !strings.Contains(reasons[0], cause) {
			t.Errorf("want one reason holding %q, got %q", cause, reasons)
		}
		_, got := remuxTracksPackets(t, output)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("other packets than without the failure:\n%s", remuxTracksDifference(got, want))
		}
	}
	t.Run("no temporary directory", func(t *testing.T) {
		check(t, filepath.Join(dir, "missing"), "missing")
	})
	t.Run("the read failing", func(t *testing.T) {
		temporary := t.TempDir()
		useFakeFFmpeg(t, fakeFFmpegTracksFail, real)
		check(t, temporary, "exit status 3")
		if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
			t.Errorf("%d entries left in the temporary directory (%v)", len(left), err)
		}
	})
	t.Run("the count failing", func(t *testing.T) {
		temporary := t.TempDir()
		useFakeFFprobe(t, fakeFFprobeNoCount)
		check(t, temporary, "failed to count the lines of a subtitle track: ")
		if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
			t.Errorf("%d entries left in the temporary directory (%v)", len(left), err)
		}
	})
}

// TestCountLines counts the packets of a file of subtitles, and holds that a file without one is an
// error, as no packet is counted in it.
func TestCountLines(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, drop string
		want       int
	}{{"full.mkv", "0", 14}, {"empty.mkv", "1", 0}} {
		path := filepath.Join(dir, tc.name)
		remuxStartRun(t, "-i", remuxTracksClip(t, dir, "full.srt"), "-c", "copy", "-bsf:s", "noise=drop="+tc.drop, path)
		if got, err := countLines(t.Context(), RemuxSwapVideoConfig{}, path); got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("%s: want %d lines, and an error for none, got %d, %v", tc.name, tc.want, got, err)
		}
	}
}

// TestRemuxSwapVideoTracksCancelled cancels the context as the read of the tracks starts, then as the
// count of their lines does: the remux returns the cancellation, says nothing, runs no other ffmpeg, and
// leaves neither an output nor a temporary file.
func TestRemuxSwapVideoTracksCancelled(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir, temporary := t.TempDir(), t.TempDir()
	original, output := filepath.Join(dir, "original.mkv"), filepath.Join(dir, "output.mkv")
	remuxStartRun(t, "-i", remuxTracksClip(t, dir, "video.mkv"), "-i", remuxTracksClip(t, dir, "forced.srt"), "-map", "0", "-map", "1", "-c", "copy", original)
	for _, step := range []string{"Read the tracks of the original apart with: ", " -count_packets "} {
		t.Run(strings.TrimSpace(step), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: filepath.Join(dir, "video.mkv"), OutputFilePath: output, TempDir: temporary,
				RuntimeError: func(err error) { t.Errorf("runtime error: %s", err) },
				Debug: func(msg string) {
					if strings.Contains(msg, step) {
						cancel()
					}
					if strings.HasPrefix(msg, "Remux with: ") {
						t.Errorf("the remux went on: %s", msg)
					}
				}})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("want the cancellation, got %v", err)
			}
			if _, err := os.Stat(output); err == nil {
				t.Error("an output is left")
			}
			if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
				t.Errorf("%d entries left in the temporary directory (%v)", len(left), err)
			}
		})
	}
}

// TestMeasureRemuxAudio holds which audio streams are read apart, on lists of packets as the framecrc
// muxer writes them, a packet of a second on a line, the other stream's first: those without a packet for
// more than 5 s while another has some.
func TestMeasureRemuxAudio(t *testing.T) {
	list := func(streams ...[]int) string { // the seconds each has a packet at
		text := "#software: Lavf\n"
		for i := range streams {
			text += fmt.Sprintf("#tb %d: 1/%d\n#sample_rate %d: 48000\n", i, 1000*(i+1), i)
		}
		for second := -1; second < 40; second++ {
			for i, seconds := range streams {
				if tick := 1000 * (i + 1); slices.Contains(seconds, second) {
					text += fmt.Sprintf("%d, %10d, %10d, %8d, %8d, 0x5de1a2f4, S=1, 4\n", i, second*tick, second*tick, tick, 1536)
				}
			}
		}
		return text
	}
	seconds := func(from, to int) (all []int) {
		for second := from; second < to; second++ {
			all = append(all, second)
		}
		return
	}
	all := seconds(0, 40)
	for _, tc := range []struct {
		name   string
		other  []int // the second stream, beside one with a packet every second
		uneven bool
		start  time.Duration
	}{
		{"together", all, false, 0},
		{"before the other", seconds(-1, 40), false, -time.Second},
		{"4 s late", seconds(4, 40), false, 4 * time.Second},
		{"6 s late", seconds(6, 40), true, 6 * time.Second},
		{"ending 5 s early", seconds(0, 35), false, 0},
		{"ending 6 s early", seconds(0, 34), true, 0},
		{"a hole of 4 s", append(seconds(0, 10), seconds(14, 40)...), false, 0},
		{"a hole of 6 s", append(seconds(0, 10), seconds(16, 40)...), true, 0},
		{"no packet", nil, true, 0},
	} {
		spans := make([]remuxAudioSpan, 2)
		if err := measureRemuxAudio(strings.NewReader(list(all, tc.other)), spans, nil); err != nil {
			t.Errorf("%s: %s", tc.name, err)
			continue
		}
		if spans[0].uneven || spans[1].uneven != tc.uneven || spans[1].known != (tc.other != nil) || spans[1].start != tc.start {
			t.Errorf("%s: got %+v", tc.name, spans)
		}
	}
	for _, text := range []string{"#tb 0: 1/0\n", "#tb 7: 1/1000\n", "#tb 0: 1/1000\n7, 0, 0, 1, 1, 0x0\n", "#tb 0: 1/1000\n0, zero, 0, 1, 1, 0x0\n", "0, 0\n"} {
		if err := measureRemuxAudio(strings.NewReader(text), make([]remuxAudioSpan, 2), nil); err == nil {
			t.Errorf("%q: read without an error", text)
		}
	}
}
