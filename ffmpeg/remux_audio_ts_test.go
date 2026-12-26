package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// tsUnit is a table or a packet of a stream of an MPEG-TS file: what its transport packets carry.
type tsUnit struct {
	pid  int
	data []byte // a table without its pointer field and its stuffing
}

// table tells whether the unit is a table and not a packet of a stream.
func (unit tsUnit) table() bool { return !bytes.HasPrefix(unit.data, []byte{0, 0, 1}) }

// rewriteTS writes an M2TS file again in path, each of its units given to edit, which changes it or
// drops it (false): what ffmpeg's own muxer does not write.
func rewriteTS(t *testing.T, original, path string, edit func(unit *tsUnit) bool) {
	t.Helper()
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	const size, extra = 192, 4 // a timestamp before each packet of 188 bytes
	var units []*tsUnit
	open := make(map[int]*tsUnit)
	for ; len(data) >= size; data = data[size:] {
		packet := data[extra:size]
		pid, payload := int(packet[1]&0x1f)<<8|int(packet[2]), 4
		if packet[0] != 0x47 {
			t.Fatalf("%s is not made of packets of %d bytes", original, size)
		}
		if packet[3]&0x20 != 0 {
			payload += 1 + int(packet[4])
		}
		if packet[3]&0x10 == 0 || pid == 0x1fff {
			continue
		}
		if packet[1]&0x40 != 0 {
			open[pid] = &tsUnit{pid: pid}
			units = append(units, open[pid])
		}
		if unit := open[pid]; unit != nil {
			unit.data = append(unit.data, packet[payload:]...)
		}
	}
	var out []byte
	counters := make(map[int]byte)
	for _, unit := range units {
		if unit.table() {
			section := unit.data[1+int(unit.data[0]):]
			unit.data = section[:3+(int(section[1]&0x0f)<<8|int(section[2]))]
		}
		if !edit(unit) {
			continue
		}
		rest := unit.data
		if unit.table() {
			rest = append([]byte{0}, rest...)
			rest = append(rest, bytes.Repeat([]byte{0xff}, 184-len(rest)%184)...)
		}
		for start := byte(0x40); len(rest) > 0; start = 0 {
			n := min(184, len(rest))
			packet := []byte{0, 0, 0, 0, 0x47, start | byte(unit.pid>>8), byte(unit.pid), 0x10 | counters[unit.pid]}
			counters[unit.pid] = (counters[unit.pid] + 1) & 0x0f
			if n < 184 {
				packet[7] |= 0x20
				stuffing := append([]byte{byte(183 - n), 0}, bytes.Repeat([]byte{0xff}, 184)...)
				packet = append(packet, stuffing[:184-n]...)
			}
			out = append(append(out, packet...), rest[:n]...)
			rest = rest[n:]
		}
	}
	if err = os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// shareStreamID writes an M2TS file holding TrueHD then AC-3 again as a Blu-ray holds a TrueHD track:
// the AC-3, its core, in packets of the TrueHD's id, told apart by the extension of their header, and
// the TrueHD alone in the program table. core tells which of its packets are kept, by their number.
func shareStreamID(t *testing.T, original, path string, core func(n int) bool) {
	t.Helper()
	const trueHD, ac3 = 0x1100, 0x1101 // as ffmpeg numbers the audio of an M2TS file
	var cores, tables int
	rewriteTS(t, original, path, func(unit *tsUnit) bool {
		if unit.table() {
			if unit.data[0] != 2 { // not the program map
				return true
			}
			at := 12 + (int(unit.data[10]&0x0f)<<8 | int(unit.data[11]))
			table := slices.Clone(unit.data[:at])
			for entries := unit.data[at : len(unit.data)-4]; len(entries) > 0; {
				length := 5 + (int(entries[3]&0x0f)<<8 | int(entries[4]))
				if int(entries[1]&0x1f)<<8|int(entries[2]) != ac3 {
					table = append(table, entries[:length]...)
				} else {
					tables++
				}
				entries = entries[length:]
			}
			binary.BigEndian.PutUint16(table[1:], binary.BigEndian.Uint16(table[1:])&0xf000|uint16(len(table)+4-3))
			unit.data = binary.BigEndian.AppendUint32(table, tableChecksum(table))
			return true
		}
		var extension byte
		switch unit.pid {
		case trueHD:
			extension = 0x72
		case ac3:
			if cores++; !core(cores - 1) {
				return false
			}
			extension, unit.pid = 0x76, trueHD
		default:
			return true
		}
		header := slices.Clone(unit.data[:9])
		fields := unit.data[9 : 9+5*(int(header[7]>>6)-1)] // its timestamps, 5 bytes each
		payload := unit.data[9+int(header[8]):]
		if length := int(binary.BigEndian.Uint16(header[4:])); length > 0 {
			payload = unit.data[9+int(header[8]) : 6+length]
		}
		header[3], header[7], header[8] = 0xfd, header[7]|1, byte(len(fields)+3)
		unit.data = slices.Concat(header, fields, []byte{0x0f, 0x81, extension}, payload)
		binary.BigEndian.PutUint16(unit.data[4:], uint16(len(unit.data)-6))
		return true
	})
	if cores == 0 || tables == 0 {
		t.Fatalf("%d packets of AC-3 and %d program tables naming it in %s: the case is not made", cores, tables, original)
	}
}

// audioPacket is a packet of an audio stream: its time after the first picture of its file, and the
// checksum of its bytes.
type audioPacket struct {
	time float64
	hash string
}

// audioStreamPackets returns the packets of each audio stream of a file, by its codec, ffprobe reading
// the file whole for their parameters.
func audioStreamPackets(t *testing.T, path string) map[CodecName][]audioPacket {
	t.Helper()
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: path, WholeFile: true})
	if err != nil {
		t.Fatal(err)
	}
	codecs := make(map[string]CodecName)
	for _, stream := range stats.Streams {
		codecs[strconv.Itoa(stream.Index)] = stream.CodecName
	}
	list, err := runFFProbe(t.Context(), []string{"-v", "quiet", "-probesize", "100M", "-analyzeduration", "3600M", "-show_data_hash", "crc32",
		"-show_entries", "packet=stream_index,pts_time,data_hash", "-of", "csv=p=0", path}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	packets, first := make(map[CodecName][]audioPacket), math.Inf(1)
	for _, line := range strings.Fields(string(list)) {
		values := strings.Split(line, ",")
		if len(values) < 3 {
			t.Fatalf("unreadable packet %q", line)
		}
		at, err := strconv.ParseFloat(values[1], 64)
		if err != nil {
			continue // pictures of an MPEG-2 stream, whose times its packets do not all give
		}
		if codec := codecs[values[0]]; codec == "mpeg2video" {
			first = min(first, at)
		} else {
			packets[codec] = append(packets[codec], audioPacket{at, values[2]})
		}
	}
	for _, read := range packets {
		for i := range read {
			read[i].time -= first
		}
	}
	return packets
}

// samePackets tells whether two streams hold the same packets, none 1 ms from its place: 9.0.2 writes
// the times of an output in milliseconds.
func samePackets(a, b []audioPacket) bool {
	return len(a) > 0 && slices.EqualFunc(a, b, func(a, b audioPacket) bool { return a.hash == b.hash && math.Abs(a.time-b.time) < 0.001+2e-6 })
}

// TestRemuxSwapVideoSharedStreamID remuxes for real onto M2TS originals whose TrueHD and its AC-3 core
// have one id, as a Blu-ray's have: both are in the output, every packet of each at its place, whichever
// of the two starts late, or has a hole. The AC-3 was said left out and came out at 0 when both started
// 12 s in, was left out when it started late alone, and had no packet when it was read apart for its hole,
// status 0 each time.
func TestRemuxSwapVideoSharedStreamID(t *testing.T) {
	dir := remuxAudioClips(t)
	clip := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", clip("long.mkv"))
	noise := []string{"-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:amplitude=0.3:seed=3:duration=15", "-ac", "2", "-strict", "-2"}
	remuxStartRun(t, slices.Concat(noise, []string{"-c:a", "truehd", clip("long.thd.mka")})...)
	remuxStartRun(t, slices.Concat(noise, []string{"-c:a", "ac3", clip("long.ac3.mka")})...)
	for _, tc := range []struct {
		name string
		at   string           // where both start
		core func(n int) bool // which packets of the core, of 96 ms, the file holds
	}{
		{"both from the start", "0", func(int) bool { return true }},
		{"both late", "12", func(int) bool { return true }},
		{"the core late", "0", func(n int) bool { return n >= 125 }},
		{"a hole in the core", "0", func(n int) bool { return n < 40 || n >= 125 }}, // under the 10 s ffmpeg takes for a jump of the timestamps
	} {
		t.Run(tc.name, func(t *testing.T) {
			apart, original := filepath.Join(t.TempDir(), "apart.m2ts"), filepath.Join(t.TempDir(), "original.m2ts")
			remuxStartRun(t, "-i", clip("long.mkv"), "-itsoffset", tc.at, "-i", clip("long.thd.mka"), "-itsoffset", tc.at, "-i", clip("long.ac3.mka"),
				"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-t", "15", "-max_interleave_delta", "0", apart)
			shareStreamID(t, apart, original, tc.core)
			run := remuxAudioRun(t, original)
			if len(run.audio) != 2 || run.audio[0].CodecName != "truehd" || run.audio[1].CodecName != "ac3" || len(run.refused)+len(run.silent)+len(run.unread) > 0 {
				t.Fatalf("%d audio streams in the output, %d refused, %d silent, %d unread, want TrueHD then AC-3: %s",
					len(run.audio), len(run.refused), len(run.silent), len(run.unread), run.command)
			}
			was, is := audioStreamPackets(t, original), audioStreamPackets(t, run.path)
			for _, codec := range []CodecName{"truehd", "ac3"} {
				if !samePackets(was[codec], is[codec]) {
					t.Errorf("%s: %d packets in the output, not the %d of the original at their places: %s", codec, len(is[codec]), len(was[codec]), run.command)
				}
			}
		})
	}
}

// TestRemuxSwapVideoLateUntyped remuxes for real onto MPEG-TS originals an audio stream of which starts
// 12 s in and is given no type by ffprobe (DTS and TrueHD, by their stream type alone), or its parameters
// but the start of the file (Opus, alone): each is in the output at its place, the whole file being said
// read for the first two and for a private stream that is no audio, whose output is what it was without
// that read. They were left out as data streams, and the Opus put at 0. A second video of no type but to the
// whole read stays left out: taken for what that read says, it was mapped, and failed the remux (exit status
// 234).
func TestRemuxSwapVideoLateUntyped(t *testing.T) {
	dir := remuxAudioClips(t)
	clip := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", clip("long.mkv"))
	for _, tc := range []struct {
		encoder, codec string
		others         []string
		read           int
	}{
		{"dca", "dts", nil, 1},
		{"truehd", "truehd", []string{"ac3.mka@0"}, 1},
		{"libopus", "opus", nil, 0},
	} {
		t.Run(tc.codec, func(t *testing.T) {
			if tc.encoder == "libopus" {
				encoders, err := GetEncoders(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if !encoders.Has("libopus") {
					t.Skip("ffmpeg has no libopus")
				}
			}
			remuxStartRun(t, "-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:amplitude=0.3:duration=2", "-ac", "2", "-c:a", tc.encoder, "-strict", "-2", clip("late.mka"))
			original := remuxStartFile(t, dir, tc.codec+".ts", append([]string{"long.mkv@0", "late.mka@12"}, tc.others...)...)
			run := remuxAudioRun(t, original)
			if len(run.audio) != 1+len(tc.others) || run.audio[0].CodecName != CodecName(tc.codec) || run.read != tc.read {
				t.Fatalf("%d audio streams in the output, the whole file read %d times, want %s and %v, %d: %s", len(run.audio), run.read, tc.codec, tc.others, tc.read, run.command)
			}
			was, is := audioStreamPackets(t, original)[CodecName(tc.codec)], audioStreamPackets(t, run.path)[CodecName(tc.codec)]
			if !samePackets(was, is) {
				t.Errorf("%d packets in the output, not the %d of the original at their places: %s", len(is), len(was), run.command)
			}
			if at := remuxAudioStart(t, run.path, "a:0"); math.Abs(at-12) > 0.012 { // an encoder starts before the time given, by 6.5 ms for Opus
				t.Errorf("it starts %.3f s after the video, want 12", at)
			}
		})
	}
	t.Run("a video", func(t *testing.T) {
		typed, original := clip("typed.m2ts"), clip("untyped.m2ts")
		remuxStartRun(t, "-i", clip("long.mkv"), "-i", clip("ac3.mka"), "-itsoffset", "12", "-i", clip("video.mkv"),
			"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-streamid", "2:0x1012", "-max_interleave_delta", "0", typed)
		rewriteTS(t, typed, original, func(unit *tsUnit) bool {
			if !unit.table() || unit.data[0] != 2 {
				return true
			}
			end := len(unit.data) - 4
			for at, videos := 12+(int(unit.data[10]&0x0f)<<8|int(unit.data[11])), 0; at < end; at += 5 + (int(unit.data[at+3]&0x0f)<<8 | int(unit.data[at+4])) {
				if unit.data[at] == 0x02 {
					if videos++; videos == 2 {
						unit.data[at] = 0x0b
					}
				}
			}
			binary.BigEndian.PutUint32(unit.data[end:], tableChecksum(unit.data[:end]))
			return true
		})
		for _, whole := range []bool{false, true} { // a video for the second probe alone
			probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: original, WholeFile: whole})
			if err != nil {
				t.Fatal(err)
			}
			if len(probe.Streams) != 3 || probe.Streams[2].unknownType() == whole {
				t.Fatalf("read whole %t: the case is not made", whole)
			}
		}
		output := filepath.Join(t.TempDir(), "output.mkv")
		var data []int
		if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: clip("video.mkv"), OutputFilePath: output,
			DataStreamsLeftOut: func(streams []*FFProbeBinaryStream) {
				for _, stream := range streams {
					data = append(data, stream.Index)
				}
			}}); err != nil {
			t.Fatalf("remux: %s", err)
		}
		stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatal(err)
		}
		if len(stats.Streams) != 2 || !slices.Equal(data, []int{2}) {
			t.Errorf("%d streams in the output, the streams %v told left out, want the new video and the AC-3, and 2", len(stats.Streams), data)
		}
	})
	t.Run("no audio", func(t *testing.T) {
		original := remuxStartFile(t, dir, "sections.ts", "long.mkv@0", "ac3.mka@0.5", "one.data@0")
		remuxStartUnknown(t, original)
		run := remuxAudioRun(t, original)
		if len(run.audio) != 1 || run.audio[0].CodecName != "ac3" || run.read != 1 || len(run.refused)+len(run.silent)+len(run.unread) > 0 {
			t.Fatalf("%d audio streams in the output, the file read %d times, %d refused, %d silent, %d unread, want the AC-3 and once: %s",
				len(run.audio), run.read, len(run.refused), len(run.silent), len(run.unread), run.command)
		}
		if strings.Contains(run.command, "-skip_initial_bytes") || strings.Count(run.command, "-i "+original) != 1 {
			t.Errorf("want the original read by one input: %s", run.command)
		}
	})
}

// TestRemuxSwapVideoLateOrder remuxes for real onto an MPEG-PS original two of whose audio streams start
// late, the second one alone near the end of the file, which ffprobe reads for its length and so lists it
// and not the first: they are in the output in the order of the file. The first came last, the player's
// default being then the other.
func TestRemuxSwapVideoLateOrder(t *testing.T) {
	dir := remuxAudioClips(t)
	clip := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", clip("long.mkv"))
	remuxStartRun(t, "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1", "-ac", "2", "-c:a", "pcm_s16le", clip("pcm.mka"))
	original := clip("original.vob")
	remuxStartRun(t, "-i", clip("long.mkv"), "-itsoffset", "8", "-i", clip("pcm.mka"), "-itsoffset", "13", "-i", clip("ac3.mka"),
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-c:a:0", "pcm_dvd", "-max_interleave_delta", "0", original)
	probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: original})
	if err != nil {
		t.Fatal(err)
	}
	if audio := probe.AudioTrack(); audio == nil || audio.CodecName != "ac3" {
		t.Fatalf("ffprobe lists %d streams, not the AC-3 alone of the audio: the case is not made", len(probe.Streams))
	}
	run := remuxAudioRun(t, original)
	if len(run.audio) != 2 || run.audio[0].CodecName != "flac" || run.audio[1].CodecName != "ac3" {
		t.Errorf("%d audio streams, want the PCM then the AC-3: %s", len(run.audio), run.command)
	}
}

// TestRemuxSwapVideoUndecodedAudio remuxes for real onto M2TS originals one of whose tracks is the
// 20-bit PCM of a Blu-ray, which ffmpeg does not decode and gives no sampling rate, from the start and
// from 12 s in: it is left out and told refused, before the run and at the remux, and the other audio
// keeps its place, though nothing holds the start of a file for the output where that track alone starts
// it. It was said to hold no sound, and not told of before the run.
func TestRemuxSwapVideoUndecodedAudio(t *testing.T) {
	dir := remuxAudioClips(t)
	clip := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", clip("long.mkv"))
	remuxStartRun(t, "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=2", "-ac", "2", "-c:a", "pcm_s24le", clip("pcm.mka"))
	for _, at := range []string{"0", "12"} {
		t.Run("from "+at+" s", func(t *testing.T) {
			whole, original := filepath.Join(t.TempDir(), "whole.m2ts"), filepath.Join(t.TempDir(), "original.m2ts")
			remuxStartRun(t, "-itsoffset", "0.3", "-i", clip("long.mkv"), "-itsoffset", at, "-i", clip("pcm.mka"), "-itsoffset", "0.6", "-i", clip("ac3.mka"),
				"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-c:a:0", "pcm_bluray", "-max_interleave_delta", "0", whole)
			var packets int
			rewriteTS(t, whole, original, func(unit *tsUnit) bool {
				if unit.pid == 0x1100 { // the bits of its samples, in the header of each packet: 2 for 20
					unit.data[9+int(unit.data[8])+3] = unit.data[9+int(unit.data[8])+3]&0x3f | 2<<6
					packets++
				}
				return true
			})
			if packets == 0 {
				t.Fatal("no PCM: the case is not made")
			}
			run := remuxAudioRun(t, original)
			if len(run.refused) != 1 || run.refused[0].Index != 1 || len(run.converted)+len(run.silent)+len(run.unread) > 0 {
				t.Errorf("told of %d refused, %d converted, %d silent, %d unread, want stream 1 refused alone", len(run.refused), len(run.converted), len(run.silent), len(run.unread))
			}
			if len(run.audio) != 1 || run.audio[0].CodecName != "ac3" {
				t.Fatalf("want the AC-3 alone in the output: %s", run.command)
			}
			if off := remuxAudioStart(t, run.path, "a:0") - 0.3; math.Abs(off) > 0.007 { // AC-3 starts 5.3 ms early
				t.Errorf("the AC-3 starts %.3f ms from where it was", 1000*off)
			}
			probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: original})
			if err != nil {
				t.Fatal(err)
			}
			told, err := RemuxAudioRefused(t.Context(), original, probe, nil, nil)
			if err != nil || len(told) != 1 || told[0].Index != 1 {
				t.Errorf("RemuxAudioRefused: %d streams, %v, want stream 1", len(told), err)
			}
		})
	}
}

// TestRemuxSwapVideoAudioChecksFailed remuxes for real with a check of the audio failing, ffmpeg or
// ffprobe standing in: killed while it asks whether Matroska holds the audio, all of it is copied; failing
// to read the whole file, or to find the first packet of the late stream, that stream is told unread, not
// without sound. Each is said, and the output is written. Cancelled there, the run ends with the
// cancellation and leaves no output.
func TestRemuxSwapVideoAudioChecksFailed(t *testing.T) {
	dir := remuxAudioClips(t)
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", filepath.Join(dir, "long.mkv"))
	original := remuxStartFile(t, dir, "original.ts", "long.mkv@0", "ac3.mka@0.2", "mp2.mka@12")
	for _, tc := range []struct {
		name, fake string
		probe      bool // the fake is of ffprobe
		audio      int  // streams of the output, the others told unread
		said       string
	}{
		{"the muxer check killed", fakeFFmpegMuxerKilled, false, 2, "failed to check that Matroska holds the audio of the original file, which is copied: "},
		{"the whole read", fakeFFprobeNoWhole, true, 1, "failed to look for the audio of the original file that starts late: "},
		{"the first packet", fakeFFprobeNoPacketFlags, true, 1, "failed to look for the audio of the original file that starts late: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.fake == fakeFFmpegMuxerKilled && runtime.GOOS == "windows" {
				t.Skip("a process killed ends with exit status 1 there")
			}
			if tc.probe {
				useFakeFFprobe(t, tc.fake)
			} else {
				real, err := exec.LookPath(FFMPEGBinary)
				if err != nil {
					t.Fatal(err)
				}
				useFakeFFmpeg(t, tc.fake, real)
			}
			var said []string
			var unread []*FFProbeBinaryStream
			output := filepath.Join(t.TempDir(), "output.mkv")
			if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: filepath.Join(dir, "video.mkv"), OutputFilePath: output,
				RuntimeError:   func(err error) { said = append(said, err.Error()) },
				AudioConverted: func(converted []RemuxAudioConversion) { t.Errorf("%d streams converted", len(converted)) },
				AudioLeftOut: func(refused, silent, left []*FFProbeBinaryStream) {
					if unread = left; len(refused)+len(silent) > 0 {
						t.Errorf("%d refused, %d silent", len(refused), len(silent))
					}
				}}); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(said, func(line string) bool { return strings.HasPrefix(line, tc.said) }) {
				t.Errorf("want %q said, got %q", tc.said, said)
			}
			if want := 2 - tc.audio; len(unread) != want || want == 1 && unread[0].Index != 2 {
				t.Errorf("%d streams told unread, want %d", len(unread), want)
			}
			stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatal(err)
			}
			var codecs []string
			for _, stream := range stats.Streams[1:] {
				codecs = append(codecs, string(stream.CodecName))
			}
			if !slices.Equal(codecs, []string{"ac3", "mp2"}[:tc.audio]) {
				t.Errorf("the output holds %v", codecs)
			}
		})
	}
	for _, step := range []string{"the whole read", "Check that Matroska holds the audio with: "} {
		t.Run("cancelled at "+strings.TrimSuffix(step, " with: "), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			output := filepath.Join(t.TempDir(), "output.mkv")
			err := RemuxSwapVideo(ctx, RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: filepath.Join(dir, "video.mkv"), OutputFilePath: output,
				RuntimeError: func(err error) { t.Errorf("said: %s", err) },
				WholeFileRead: func() {
					if step == "the whole read" {
						cancel()
					}
				},
				Debug: func(msg string) {
					if strings.HasPrefix(msg, step) {
						cancel()
					}
				}})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("got %v, want the cancellation", err)
			}
			if _, err = os.Stat(output); !os.IsNotExist(err) {
				t.Errorf("an output is left: %v", err)
			}
		})
	}
}

// TestWholeReadLowersItsProcess starts the fake fakeFFprobePriority through the reads of a whole file,
// that of GetStreamsInfos and that of the packets: both ask for ProcessPriority.
func TestWholeReadLowersItsProcess(t *testing.T) {
	useFakeFFprobe(t, fakeFFprobePriority)
	want := ProcessPriority.String()
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: "original.ts", WholeFile: true, RuntimeError: func(err error) { t.Error(err) }})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Format == nil || string(stats.Format.Name) != want {
		t.Errorf("the whole probe ran at %+v, want %s", stats.Format, want)
	}
	output, err := runFFProbe(t.Context(), nil, "", nil)
	if err != nil || !strings.Contains(string(output), `"`+want+`"`) {
		t.Errorf("the read of the packets ran at %s (%v), want %s", output, err, want)
	}
}

// TestRemuxSwapVideoLateVideo remuxes for real onto originals whose video starts 12 s after their audio,
// and with a new video starting 12 s after its own audio, in every container ffprobe gives such a video
// the start of its file in: the pictures are where the original has them against its audio. They were put
// at the start of the file, 12 s early, or late for the new video.
func TestRemuxSwapVideoLateVideo(t *testing.T) {
	dir := remuxAudioClips(t)
	remuxStartRun(t, "-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000", "-t", "15", "-c:a", "ac3", filepath.Join(dir, "long.mka"))
	plain := remuxStartFile(t, dir, "plain.mkv", "video.mkv@0", "long.mka@0")
	files := map[string][2]string{"new video, Matroska": {plain, remuxStartFile(t, dir, "new.mkv", "long.mka@0", "video.mkv@12")}}
	for _, name := range []string{"original.mkv", "original.mp4", "original.ts", "original.m2ts", "original.vob"} {
		files[name] = [2]string{remuxStartFile(t, dir, name, "long.mka@0", "video.mkv@12"), filepath.Join(dir, "video.mkv")}
	}
	for name, file := range files {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output.mkv")
			if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: file[0], NewVideoFile: file[1], OutputFilePath: output,
				RuntimeError: func(err error) { t.Error(err) }}); err != nil {
				t.Fatal(err)
			}
			want := 0.0
			if file[0] != plain {
				want = -12
			}
			if got := remuxAudioStart(t, output, "a:0"); math.Abs(got-want) > 0.006 { // the AC-3 starts 5.3 ms early
				t.Errorf("the audio starts %.3f s after the video, want %.0f", got, want)
			}
		})
	}
}
