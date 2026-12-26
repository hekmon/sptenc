package ffmpeg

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
)

// TestRemuxStartArgs holds the second output of the remux on literal probes: none where a stream
// kept of the original and the new video each start with their file, else the video where it starts
// with the file, else the first stream starting with it, whatever leaves it out of the output (a data
// stream, a subtitle stream no conversion keeps, a stream of no known type), covers aside, and nothing
// for an original no stream of which is kept.
func TestRemuxStartArgs(t *testing.T) {
	stream := func(index int, kind, codec, start string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{Index: index, CodecType: kind, CodecName: CodecName(codec), StartTime: start}
	}
	cover := stream(0, "video", "png", "1.400000")
	cover.Disposition.AttachedPic = 1
	file := func(start string, streams ...*FFProbeBinaryStream) FFProbeStats {
		return FFProbeStats{Format: &FFProbeFormat{StartTime: start}, Streams: streams}
	}
	encodes := file("0.000000", stream(0, "video", "hevc", "0.000000"))
	null := []string{"-c", "copy", "-t", "0", "-f", "null", "-"}
	for _, tc := range []struct {
		name               string
		original, newVideo FFProbeStats
		maps               []string // nil for no second output
	}{
		{"audio first", file("1.4", stream(0, "video", "h264", "1.523000"), stream(1, "audio", "ac3", "1.400000")), encodes, nil},
		{"audio a microsecond after the file", file("1.4", stream(0, "video", "h264", "1.400000"), stream(1, "audio", "ac3", "1.400001")), encodes, nil},
		{"video first", file("1.4", stream(0, "video", "h264", "1.400000"), stream(1, "audio", "ac3", "1.894667")), encodes, []string{"0:0"}},
		{"second audio first", file("1.4", stream(0, "video", "h264", "1.400000"), stream(1, "audio", "ac3", "1.894667"), stream(2, "audio", "mp2", "1.400000")), encodes, nil},
		{"data first", file("1.4", stream(0, "video", "h264", "1.7"), stream(1, "audio", "ac3", "1.9"), stream(2, "data", "bin_data", "1.4")), encodes, []string{"0:2"}},
		{"unknown first", file("1.4", stream(0, "video", "h264", "1.7"), stream(1, "audio", "ac3", "1.9"), stream(2, "", "", "1.4")), encodes, []string{"0:2"}},
		{"subtitles left out first", file("1.4", stream(0, "video", "h264", "1.7"), stream(1, "audio", "ac3", "1.9"), stream(2, "subtitle", "dvb_teletext", "1.4")), encodes, []string{"0:2"}},
		{"subtitles kept first", file("1.4", stream(0, "video", "h264", "1.7"), stream(1, "audio", "ac3", "1.9"), stream(2, "subtitle", "dvb_subtitle", "1.4")), encodes, nil},
		{"cover listed first", file("1.4", cover, stream(1, "video", "h264", "1.4"), stream(2, "audio", "ac3", "1.9")), encodes, []string{"0:1"}},
		{"data listed before the video, both first", file("1.4", stream(0, "data", "bin_data", "1.4"), stream(1, "video", "h264", "1.4"), stream(2, "audio", "ac3", "1.9")), encodes, []string{"0:1"}},
		{"nothing kept", file("1.4", stream(0, "video", "h264", "1.4"), stream(1, "data", "bin_data", "1.9")), encodes, nil},
		{"audio of an unknown start", file("1.4", stream(0, "video", "h264", "1.4"), stream(1, "audio", "ac3", "N/A")), encodes, []string{"0:0"}},
		{"a file without a start", file("N/A", stream(0, "video", "h264", "1.4"), stream(1, "audio", "ac3", "1.9")), encodes, nil},
		{"new video after its audio", file("0", stream(0, "video", "h264", "0"), stream(1, "audio", "ac3", "0")),
			file("1.4", stream(0, "video", "h264", "1.8"), stream(1, "audio", "ac3", "1.4")), []string{"1:1"}},
		{"both", file("1.4", stream(0, "video", "h264", "1.4"), stream(1, "audio", "ac3", "1.9")),
			file("1.4", stream(0, "audio", "ac3", "1.4"), stream(1, "video", "h264", "1.8")), []string{"0:0", "1:0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []string
			for _, stream := range tc.maps {
				want = append(want, "-map", stream)
			}
			if want != nil {
				want = append(want, null...)
			}
			if got := remuxStartArgs(tc.original, tc.newVideo); !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// remuxStartClips writes the streams of the files of remuxStartFile in dir, each starting at 0: 2 s
// of MPEG-2 video with two B-frames at 24000/1001, AC-3 and MP2 audio, and one packet of DVB
// subtitles, of teletext and of raw bytes.
func remuxStartClips(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) { remuxStartRun(t, args...) }
	run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "2", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", filepath.Join(dir, "video.mkv"))
	run("-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "2", "-c:a", "ac3", filepath.Join(dir, "ac3.mka"))
	run("-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000", "-t", "2", "-c:a", "mp2", filepath.Join(dir, "mp2.mka"))
	// a display set of DVB subtitles showing nothing: a page composition and the end of the set
	subtitles := "\x0f\x10\x00\x01\x00\x02\x02\x04" + "\x0f\x80\x00\x01\x00\x00"
	// a teletext packet: four data units, their 42 bytes of text all 0
	teletext := "\x10"
	for line := range 4 {
		teletext += "\x02\x2c" + string([]byte{byte(0xc7 + line), 0xe4}) + strings.Repeat("\x00", 42)
	}
	for name, content := range map[string]string{"one.dvbsub": subtitles, "one.dvbtxt": teletext, "one.data": strings.Repeat("sptenc", 20)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// remuxStartRun runs ffmpeg on the arguments given, over an output already there.
func remuxStartRun(t *testing.T, args ...string) {
	t.Helper()
	args = append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %s\n%s", args, err, output)
	}
}

// remuxStartFile copies streams of remuxStartClips into a file of dir, each "name@seconds" from that
// time on.
func remuxStartFile(t *testing.T, dir, name string, streams ...string) string {
	t.Helper()
	var inputs, maps []string
	for i, stream := range streams {
		clip, at, _ := strings.Cut(stream, "@")
		inputs = append(inputs, "-itsoffset", at)
		if kind := strings.TrimPrefix(clip, "one."); kind != clip {
			inputs = append(inputs, "-f", kind)
		}
		inputs = append(inputs, "-i", filepath.Join(dir, clip))
		maps = append(maps, "-map", strconv.Itoa(i))
	}
	path := filepath.Join(dir, name)
	remuxStartRun(t, slices.Concat(inputs, maps, []string{"-c", "copy", "-max_interleave_delta", "0", path})...)
	return path
}

// remuxStartUnknown gives the private data streams of an MPEG-TS file ffmpeg wrote (stream type 6)
// a stream type naming no codec, DSM-CC's 0x0b: their entries of the program map table, whose
// checksum is computed again.
func remuxStartUnknown(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var patched int
	for packet := 0; packet+188 <= len(data); packet += 188 {
		// ffmpeg writes the table on PID 0x1000, a section starting in each of its packets
		if pid := int(data[packet+1]&0x1f)<<8 | int(data[packet+2]); pid != 0x1000 || data[packet+1]&0x40 == 0 {
			continue
		}
		section := data[packet+5+int(data[packet+4]):]
		section = section[:3+(int(section[1]&0x0f)<<8|int(section[2]))]
		body := section[:len(section)-4]
		for entry := 12 + (int(body[10]&0x0f)<<8 | int(body[11])); entry < len(body); entry += 5 + (int(body[entry+3]&0x0f)<<8 | int(body[entry+4])) {
			if body[entry] == 0x06 {
				body[entry] = 0x0b
				patched++
			}
		}
		binary.BigEndian.PutUint32(section[len(body):], tableChecksum(body))
	}
	if patched == 0 {
		t.Fatalf("no private data stream found in %s: the case is not made", path)
	}
	if err = os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// tableChecksum returns the checksum of a table of an MPEG-TS file (CRC-32/MPEG-2), given what is before it.
func tableChecksum(table []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, b := range table {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// remuxStartTimes returns the times of a stream of a file in seconds, sorted, as ffprobe gives them:
// entry is frame=best_effort_timestamp_time for the pictures shown, packet=pts_time for packets.
func remuxStartTimes(t *testing.T, ctx context.Context, path, stream, entry string) (times []float64) {
	t.Helper()
	output, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "quiet", "-select_streams", stream, "-show_entries", entry, "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %s", path, err)
	}
	for line := range strings.Lines(string(output)) {
		// a frame's line can hold its side data after its time
		value, _, _ := strings.Cut(strings.TrimSpace(line), ",")
		if seconds, err := strconv.ParseFloat(value, 64); err == nil {
			times = append(times, seconds)
		}
	}
	slices.Sort(times)
	return
}

// TestRemuxSwapVideoStart remuxes for real a new video, the pictures of the original alone, onto
// originals none of whose kept streams starts with the file, or one of which does, in the containers
// whose start ffmpeg moves to the earliest stream mapped and in others: every frame of the output is
// within a millisecond of where the original shows it against each stream kept. Left to ffmpeg, the
// video came late by the gap between the start of the file and the first stream kept: 494.667 ms in
// MPEG-TS with its audio 0.5 s after its video, 489.978 ms in MPEG-PS. A new video in MPEG-TS whose
// audio starts first came out 0.4 s early. A stream of no type ffmpeg knows failed the remux (exit
// status 234).
func TestRemuxSwapVideoStart(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := t.Context()
	dir := t.TempDir()
	remuxStartClips(t, dir)
	const video, ac3, mp2, subtitles, teletext, data = "video.mkv", "ac3.mka", "mp2.mka", "one.dvbsub", "one.dvbtxt", "one.data"
	file := func(name string, streams ...string) string { return remuxStartFile(t, dir, name, streams...) }
	unknown := file("unknown.ts", video+"@0.3", ac3+"@0.5", data+"@0")
	remuxStartUnknown(t, unknown)
	// cut between two keyframes, its first packets showing no picture
	cut := filepath.Join(dir, "cut.ts")
	remuxStartRun(t, "-i", file("whole.ts", video+"@0", ac3+"@0.8"), "-ss", "0.3", "-c", "copy", "-copyinkf", cut)
	for _, tc := range []struct {
		name, original string
		newVideo       string // the clip itself when empty
		second         bool   // a stream left out holds the start of the original, or of the new video
	}{
		{"MPEG-TS, video first", file("late.ts", video+"@0", ac3+"@0.5"), "", true},
		{"MPEG-TS, audio first", file("early.ts", video+"@0.123", ac3+"@0"), "", false},
		{"M2TS, video first", file("late.m2ts", video+"@0", ac3+"@0.5"), "", true},
		{"MPEG-PS, video first", file("late.mpg", video+"@0", mp2+"@0.5"), "", true},
		{"MPEG-TS, two audio streams after the video", file("two.ts", video+"@0", ac3+"@0.7", mp2+"@0.3"), "", true},
		// one packet is too few for ffmpeg to tell where its stream starts: it takes the file's start, as
		// ffprobe. The subtitles are read from a file of their own, which holds no start of the original
		{"MPEG-TS, subtitles between the video and the audio", file("sub.ts", video+"@0", ac3+"@0.5", subtitles+"@0.2"), "", true},
		{"MPEG-TS, subtitles first", file("subfirst.ts", video+"@1.6", ac3+"@1.9", subtitles+"@0"), "", true},
		{"MPEG-TS, teletext first", file("text.ts", video+"@0.3", ac3+"@0.5", teletext+"@0"), "", true},
		{"MPEG-TS, data first", file("data.ts", video+"@0.3", ac3+"@0.5", data+"@0"), "", true},
		{"MPEG-TS, a stream of no known type first", unknown, "", true},
		{"MPEG-TS cut between two keyframes", cut, "", true},
		{"Matroska, video first", file("late.mkv", video+"@0", ac3+"@0.5"), "", true},
		{"MP4, video first", file("late.mp4", video+"@0", ac3+"@0.5"), "", true},
		{"Matroska, audio first", file("early.mkv", video+"@0.123", ac3+"@0"), "", false},
		{"the new video after its audio in MPEG-TS", file("with.mkv", video+"@0", ac3+"@0"), file("new.ts", video+"@0.4", ac3+"@0"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newVideo := tc.newVideo
			if newVideo == "" {
				newVideo = filepath.Join(t.TempDir(), "new.mkv") // the pictures the original shows, from 0
				remuxStartRun(t, "-i", tc.original, "-map", "0:v", "-vf", "setpts=N/(FRAME_RATE*TB)", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "4", newVideo)
			}
			output := filepath.Join(t.TempDir(), "output.mkv")
			var command string
			var leftOut []string
			if err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: tc.original, NewVideoFile: newVideo, OutputFilePath: output,
				DataStreamsLeftOut: func(streams []*FFProbeBinaryStream) {
					for _, stream := range streams {
						leftOut = append(leftOut, strconv.Itoa(stream.Index))
					}
				},
				Debug: func(msg string) {
					if strings.HasPrefix(msg, "Remux with: ") {
						command = msg
					}
				}}); err != nil {
				t.Fatalf("remux: %s", err)
			}
			if second := strings.Contains(command, "-f null"); second != tc.second {
				t.Errorf("a second output: %t, want %t: %s", second, tc.second, command)
			}
			original, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: tc.original})
			if err != nil {
				t.Fatal(err)
			}
			var kept, data []string // of the original, by index
			for _, stream := range original.Streams {
				index := strconv.Itoa(stream.Index)
				switch {
				case stream.CodecType == "audio", stream.CodecType == "subtitle" && stream.CodecName != "dvb_teletext":
					kept = append(kept, index)
				case stream.CodecType != "video" && stream.CodecType != "subtitle":
					data = append(data, index)
				}
			}
			if !slices.Equal(leftOut, data) {
				t.Errorf("DataStreamsLeftOut told the streams %v, want %v", leftOut, data)
			}
			outputStats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatal(err)
			}
			if len(outputStats.Streams) != 1+len(kept) {
				t.Fatalf("%d streams in the output, want the video and the %d kept", len(outputStats.Streams), len(kept))
			}
			const frames, packets = "frame=best_effort_timestamp_time", "packet=pts_time"
			shown, got := remuxStartTimes(t, ctx, tc.original, "V:0", frames), remuxStartTimes(t, ctx, output, "V:0", frames)
			if len(shown) == 0 || len(got) != len(shown) {
				t.Fatalf("%d frames in the output, %d in the original", len(got), len(shown))
			}
			for i, stream := range kept {
				was, is := remuxStartTimes(t, ctx, tc.original, stream, packets), remuxStartTimes(t, ctx, output, strconv.Itoa(i+1), packets)
				if len(was) == 0 || len(is) != len(was) {
					t.Fatalf("stream %s: %d packets in the output, %d in the original", stream, len(is), len(was))
				}
				var largest float64
				for k := range shown {
					// ffprobe prints microseconds, a rounding of each of the four times
					if off := (got[k] - is[0]) - (shown[k] - was[0]); math.Abs(off) > math.Abs(largest) {
						largest = off
					}
				}
				if math.Abs(largest) > 0.001+2e-6 {
					t.Errorf("a frame comes %s ms from where the original shows it against its stream %s", fmt.Sprintf("%.3f", 1000*largest), stream)
				}
			}
		})
	}
}

// TestRemuxSwapVideoStartJoined remuxes for real onto two MPEG-TS files joined byte for byte, the
// audio starting after the video: the timestamps of the second half go back to the start of the
// first, which ffmpeg corrects, and the audio of the output must go on through the join, its packets
// 32 ms apart but the first of the second half, which ffmpeg puts on the timestamp of the last of the
// first, as without the second output. With the video mapped to the second output to its end, the
// audio of the second half came a whole half later; with -copyts and each file moved by its own
// start, that half was written on one timestamp.
func TestRemuxSwapVideoStartJoined(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := t.Context()
	dir := t.TempDir()
	remuxStartClips(t, dir)
	half, err := os.ReadFile(remuxStartFile(t, dir, "half.ts", "video.mkv@0", "ac3.mka@0.5"))
	if err != nil {
		t.Fatal(err)
	}
	joined := filepath.Join(dir, "joined.ts")
	if err = os.WriteFile(joined, slices.Concat(half, half), 0o644); err != nil {
		t.Fatal(err)
	}
	newVideo := filepath.Join(dir, "new.mkv")
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "4", "-c:v", "mpeg2video", "-q:v", "4", newVideo)
	output := filepath.Join(dir, "output.mkv")
	if err = RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: joined, NewVideoFile: newVideo, OutputFilePath: output}); err != nil {
		t.Fatal(err)
	}
	times := remuxStartTimes(t, ctx, output, "a:0", "packet=pts_time")
	if original := remuxStartTimes(t, ctx, joined, "a:0", "packet=pts_time"); len(times) != len(original) || len(times) < 100 {
		t.Fatalf("%d audio packets in the output, %d in the original", len(times), len(original))
	}
	var together int
	for i := range times[1:] {
		switch step := times[i+1] - times[i]; {
		case step < 0.001:
			together++
		case step < 0.030 || step > 0.034:
			t.Errorf("audio packet %d comes %.3f ms after the one before it at %.6f s, want 32", i+1, 1000*step, times[i])
		}
	}
	if together > 1 {
		t.Errorf("%d audio packets on the timestamp of the one before them, want one at most", together)
	}
}
