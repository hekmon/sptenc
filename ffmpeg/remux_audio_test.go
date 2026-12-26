package ffmpeg

import (
	"bytes"
	"context"
	"errors"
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

// TestLosslessAudioEncoder holds the encoder an audio stream is converted with on the sample formats
// ffprobe gives: FLAC for the integers it holds, PCM for the others, none for a stream ffmpeg does not
// decode.
func TestLosslessAudioEncoder(t *testing.T) {
	for _, tc := range []struct{ format, bits, want string }{
		{"s16", "", "flac"},
		{"s16p", "", "flac"},
		{"s32", "24", "flac"}, // the 24 bits of a Blu-ray
		{"s32", "20", "flac"}, // and the 20 of a DVD
		{"s32p", "24", "flac"},
		{"s32", "32", "pcm_s32le"},
		{"s32", "", "pcm_s32le"}, // unknown: not cut to 24
		{"s32", "0", "pcm_s32le"},
		{"u8", "", "pcm_u8"},
		{"s64", "", "pcm_s64le"},
		{"flt", "", "pcm_f32le"},
		{"fltp", "", "pcm_f32le"},
		{"dbl", "", "pcm_f64le"},
		{"", "", ""},
	} {
		if got := losslessAudioEncoder(&FFProbeBinaryStream{SampleFmt: tc.format, BitsPerRawSample: tc.bits}); got != tc.want {
			t.Errorf("%q, %q bits: got %q, want %q", tc.format, tc.bits, got, tc.want)
		}
	}
}

// TestRemuxAudioArgs holds the options of a plan on literal streams: those left out taken back from
// -map 0, the encoders and the places counted over the audio streams of the output, a late stream
// mapped at its place among the others and by its id in its own input, and what is left for the start
// of the file.
func TestRemuxAudioArgs(t *testing.T) {
	stream := func(index int, kind, codec, id string) *FFProbeBinaryStream {
		return &FFProbeBinaryStream{Index: index, CodecType: kind, CodecName: CodecName(codec), ID: id}
	}
	video, text, data := stream(0, "video", "h264", "0x100"), stream(3, "subtitle", "dvb_subtitle", "0x103"), stream(5, "data", "bin_data", "0x105")
	lpcm, silent, late, ac4 := stream(1, "audio", "pcm_bluray", "0x101"), stream(2, "audio", "mp3", "0x102"),
		stream(4, "audio", "ac3", "0x104"), stream(6, "audio", "ac4", "0x106")
	float := stream(7, "audio", "pcm_f32be", "0x107")
	plan := remuxAudio{
		streams:  []*FFProbeBinaryStream{video, lpcm, silent, text, late, data, ac4, float},
		encoders: map[int]string{1: "flac", 7: "pcm_f32le"},
		silent:   []*FFProbeBinaryStream{silent}, refused: []*FFProbeBinaryStream{ac4},
		late: []remuxLateAudio{{stream: late, specifier: "i:0x104", offset: 4096, start: 12500 * time.Millisecond}},
	}
	flac := append(flacArgs("a:0"), "-bsf:a:1",
		"setts=pts='if(eq(PTS,NOPTS),NOPTS,PTS-STARTPTS+12500000/(1000000*TB))':dts='if(eq(DTS,NOPTS),NOPTS,DTS-STARTDTS+12500000/(1000000*TB))'",
		"-c:a:2", "pcm_f32le")
	for _, tc := range []struct {
		name      string
		got, want []string
	}{
		{"left out", plan.leftOutMaps(), strings.Fields("-map -0:6 -map -0:2")},
		{"maps", plan.maps(), strings.Fields("-map 0:1 -map 0:3 -map 2:i:0x104 -map 0:7")},
		{"codecs", plan.codecs(false), flac},
		{"input", plan.inputs("in.ts"), strings.Fields("-skip_initial_bytes 4096 -probesize 33554432 -analyzeduration 3600M -c:v wrapped_avframe -i in.ts")},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, tc.got, tc.want)
		}
	}
	// every audio stream asked to be encoded to FLAC, by a caller that did not see the late one, of a lossy codec
	if got := (&remuxAudio{streams: plan.streams, late: plan.late}).codecs(true); len(got) < 2 || !slices.Equal(got[:2], []string{"-c:a:2", "copy"}) {
		t.Errorf("a late AC-3 stream beside PCM encoded to FLAC: got %q, want it copied", got)
	}
	// placed by its input where the streams are read apart, those numbered after it; the maps keep the
	// order of the original
	apart := plan
	apart.placed = true
	apart.apart = []remuxApart{{args: []string{"-i", "text.mkv"}, streams: map[*FFProbeBinaryStream]string{text: "s:0"}}}
	if got, want := apart.inputs("in.ts"), slices.Concat([]string{"-bsf:i:0x104", placedBSF(12500 * time.Millisecond)}, plan.inputs("in.ts"), []string{"-i", "text.mkv"}); !slices.Equal(got, want) {
		t.Errorf("the inputs, the late stream placed by its own: got %q, want %q", got, want)
	}
	if got, want := apart.codecs(false), append(flacArgs("a:0"), "-c:a:2", "pcm_f32le"); !slices.Equal(got, want) {
		t.Errorf("the codecs, the late stream placed by its input: got %q, want %q", got, want)
	}
	if got, want := apart.maps(), strings.Fields("-map 0:1 -map 3:s:0 -map 2:i:0x104 -map 0:7"); !slices.Equal(got, want) {
		t.Errorf("the maps, the subtitles read apart: got %q, want %q", got, want)
	}
	// a stream carried by another, late or read apart: that one is mapped where nothing is written
	carried := remuxAudio{streams: plan.streams, late: []remuxLateAudio{{stream: late, specifier: "4", carrier: "1"}},
		apart: []remuxApart{{streams: map[*FFProbeBinaryStream]string{float: "7"}, carrier: "6"}}}
	if got, want := carried.maps(), strings.Fields("-map 0:1 -map 0:2 -map 0:3 -map 2:4 -map 0:6 -map 3:7"); !slices.Equal(got, want) {
		t.Errorf("the maps, two streams carried by others: got %q, want %q", got, want)
	}
	if got, want := carried.startArgs(FFProbeStats{}, FFProbeStats{}), strings.Fields("-map 2:1 -map 3:6 -c copy -t 0 -f null -"); !slices.Equal(got, want) {
		t.Errorf("the output writing nothing, two streams carried by others: got %q, want %q", got, want)
	}
	for i, want := range []string{"", "", "1"} { // the second stream of an id is carried by the first
		if got := carrierOf([]*FFProbeBinaryStream{{ID: "0x1011"}, {ID: "0x1100"}, {ID: "0x1100"}}, i); got != want {
			t.Errorf("the carrier of stream %d: got %q, want %q", i, got, want)
		}
	}
	var first []int
	for _, stream := range plan.firstInput(FFProbeStats{}).Streams {
		first = append(first, stream.Index)
	}
	if want := []int{0, 1, 3, 5, 6, 7}; !slices.Equal(first, want) {
		t.Errorf("the streams of the first input: got %v, want %v", first, want)
	}
	if got := (&remuxAudio{}).codecs(false); got != nil {
		t.Errorf("no plan: got %q, want nothing", got)
	}
	// audio left out does not start the file for the output: the second output holds it
	ac4.StartTime, lpcm.StartTime = "1.4", "1.9"
	original := FFProbeStats{Format: &FFProbeFormat{StartTime: "1.4"}, Streams: []*FFProbeBinaryStream{lpcm, ac4}}
	if got, want := remuxStartArgs(original, FFProbeStats{}, ac4), strings.Fields("-map 0:6 -c copy -t 0 -f null -"); !slices.Equal(got, want) {
		t.Errorf("the start of a file starting with audio left out: got %q, want %q", got, want)
	}
	// nor do subtitles read apart, which hold it for the output themselves when no other stream starts
	// so, unless they hold no packet
	text.StartTime = "1.4"
	original.Streams = []*FFProbeBinaryStream{lpcm, text}
	started := remuxAudio{streams: original.Streams, apart: apart.apart}
	if got, want := started.startArgs(original, FFProbeStats{}), strings.Fields("-map 0:3 -c copy -t 0 -f null -"); !slices.Equal(got, want) {
		t.Errorf("the start of a file starting with subtitles read apart: got %q, want %q", got, want)
	}
	started.empty = []*FFProbeBinaryStream{text}
	if got := started.startArgs(original, FFProbeStats{}); got != nil {
		t.Errorf("the start of a file given by subtitles without a packet: got %q, want nothing", got)
	}
}

// remuxAudioClips returns a directory holding the clips of remuxStartClips, and skips without ffmpeg
// and ffprobe.
func remuxAudioClips(t *testing.T) (dir string) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir = t.TempDir()
	remuxStartClips(t, dir)
	return dir
}

// remuxAudioOutput is what a remux of remuxAudioRun gave, and what it told of the audio.
type remuxAudioOutput struct {
	path                    string
	audio                   []*FFProbeBinaryStream // of the output, its first stream being the video
	command                 string
	converted               []RemuxAudioConversion
	read                    int // times the original was said read whole
	refused, silent, unread []*FFProbeBinaryStream
}

// remuxAudioRun remuxes onto an original its own pictures, encoded again.
func remuxAudioRun(t *testing.T, original string) (run remuxAudioOutput) {
	t.Helper()
	newVideo := filepath.Join(t.TempDir(), "new.mkv")
	remuxStartRun(t, "-i", original, "-map", "0:v", "-vf", "setpts=N/(FRAME_RATE*TB)", "-c:v", "mpeg2video", "-bf", "2", "-q:v", "4", newVideo)
	run.path = filepath.Join(t.TempDir(), "output.mkv")
	if err := RemuxSwapVideo(t.Context(), RemuxSwapVideoConfig{OriginalFile: original, NewVideoFile: newVideo, OutputFilePath: run.path,
		AudioConverted: func(converted []RemuxAudioConversion) { run.converted = converted },
		AudioLeftOut: func(refused, silent, unread []*FFProbeBinaryStream) {
			run.refused, run.silent, run.unread = refused, silent, unread
		},
		WholeFileRead: func() { run.read++ },
		RuntimeError: func(err error) {
			if strings.HasPrefix(err.Error(), "failed to ") { // of the remux itself, the others ffmpeg's of its decoders
				t.Errorf("said: %s", err)
			}
		},
		Debug: func(msg string) {
			if strings.HasPrefix(msg, "Remux with: ") {
				run.command = msg
			}
		}}); err != nil {
		t.Fatalf("remux: %s", err)
	}
	stats, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: run.path})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Streams[0].CodecType != "video" {
		t.Fatalf("the first stream of the output is %s", stats.Streams[0].CodecType)
	}
	run.audio = stats.Streams[1:]
	return
}

// remuxAudioSamples returns the samples of an audio stream, decoded to the PCM encoder given: its
// parameters looked for through the whole file, for those that come late.
func remuxAudioSamples(t *testing.T, path, stream, encoder string) []byte {
	t.Helper()
	samples, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-probesize", "100M", "-analyzeduration", "3600M",
		"-i", path, "-map", stream, "-c:a", encoder, "-f", strings.TrimPrefix(encoder, "pcm_"), "-").Output()
	if err != nil {
		t.Fatalf("failed to decode the stream %s of %s: %s", stream, path, err)
	}
	return samples
}

// remuxAudioStart returns how long after the first picture shown an audio stream of a file starts.
func remuxAudioStart(t *testing.T, path, stream string) float64 {
	t.Helper()
	shown := remuxStartTimes(t, t.Context(), path, "V:0", "frame=best_effort_timestamp_time")
	packets := remuxStartTimes(t, t.Context(), path, stream, "packet=pts_time")
	if len(shown) == 0 || len(packets) == 0 {
		t.Fatalf("%s: %d frames, %d packets of the stream %s", path, len(shown), len(packets), stream)
	}
	return packets[0] - shown[0]
}

// TestRemuxSwapVideoConvertsAudio remuxes for real onto originals holding audio ffmpeg's Matroska muxer
// refuses ("No wav codec tag found for codec pcm_bluray", exit status 234): the PCM of a Blu-ray, of a
// DVD and of a broadcast, and the big-endian floats and the signed bytes of a MOV file. Each comes out
// converted, the very samples of the original, at its rate, with its channels, its language and its
// place against the video, a hole of a second kept; the AC-3 beside it is copied.
func TestRemuxSwapVideoConvertsAudio(t *testing.T) {
	dir := remuxAudioClips(t)
	for _, tc := range []struct {
		name, file, codec, format string // the original, its codec and the sample format given to its encoder
		rate, layout              string
		want, samples             string // the codec of the output, and the PCM both are compared in
	}{
		{"Blu-ray, 24 bits, 7.1 at 96 kHz", "bluray.m2ts", "pcm_bluray", "s32", "96000", "7.1", "flac", "pcm_s32le"},
		{"Blu-ray, 16 bits, 3.0", "bluray16.m2ts", "pcm_bluray", "s16", "48000", "3.0", "flac", "pcm_s16le"},
		{"DVD, 24 bits", "dvd.vob", "pcm_dvd", "s32", "48000", "stereo", "flac", "pcm_s32le"},
		{"broadcast, 16 bits", "broadcast.ts", "s302m", "s16", "48000", "stereo", "flac", "pcm_s16le"},
		{"MOV, 32-bit floats", "float.mov", "pcm_f32be", "flt", "48000", "stereo", "pcm_f32le", "pcm_f32le"},
		{"MOV, 64-bit floats", "double.mov", "pcm_f64be", "dbl", "48000", "stereo", "pcm_f64le", "pcm_f64le"},
		{"MOV, signed bytes", "bytes.mov", "pcm_s8", "u8", "48000", "stereo", "pcm_u8", "pcm_s16le"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := filepath.Join(dir, tc.file)
			remuxStartRun(t, "-itsoffset", "0.2", "-i", filepath.Join(dir, "video.mkv"), "-i", filepath.Join(dir, "ac3.mka"),
				"-itsoffset", "0.7", "-f", "lavfi", "-i", "anoisesrc=sample_rate="+tc.rate+":amplitude=0.4:seed=1:duration=1.5",
				"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-c:a:1", tc.codec, "-strict", "-2",
				"-filter:a:1", "aformat=sample_fmts="+tc.format+":channel_layouts="+tc.layout, "-metadata:s:a:1", "language=ita",
				"-max_interleave_delta", "0", original)
			probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: original})
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(probe.Streams, func(stream *FFProbeBinaryStream) bool { return stream.CodecName == CodecName(tc.codec) })
			if at < 0 {
				t.Fatalf("no %s in the original: the case is not made", tc.codec)
			}
			source := probe.Streams[at]
			run := remuxAudioRun(t, original)
			if len(run.converted) != 1 || run.converted[0].Stream.Index != at || run.converted[0].Encoder != tc.want || len(run.refused)+len(run.silent) > 0 {
				t.Errorf("told of %d converted, %d refused, %d silent, want stream %d to %s alone", len(run.converted), len(run.refused), len(run.silent), at, tc.want)
			}
			if len(run.audio) != 2 || run.audio[0].CodecName != "ac3" || run.audio[1].CodecName != CodecName(tc.want) {
				t.Fatalf("want ac3 and %s in the output: %s", tc.want, run.command)
			}
			got := run.audio[1]
			if got.SampleRate != source.SampleRate || got.Channels != source.Channels || got.Tags["language"] != source.Tags["language"] {
				t.Errorf("%s Hz, %d channels, language %q, want %s, %d, %q", got.SampleRate, got.Channels, got.Tags["language"],
					source.SampleRate, source.Channels, source.Tags["language"])
			}
			if tc.want == "flac" && got.ChannelLayout != source.ChannelLayout {
				t.Errorf("channel layout %q, want %q", got.ChannelLayout, source.ChannelLayout)
			}
			was, is := remuxAudioSamples(t, original, "0:"+strconv.Itoa(at), tc.samples), remuxAudioSamples(t, run.path, "0:2", tc.samples)
			if len(was) == 0 || !bytes.Equal(was, is) {
				t.Errorf("%d bytes of samples in the output, not the %d of the original", len(is), len(was))
			}
			for _, stream := range []string{"a:0", "a:1"} {
				if off := remuxAudioStart(t, run.path, stream) - remuxAudioStart(t, original, stream); math.Abs(off) > 0.001+2e-6 {
					t.Errorf("stream %s starts %.3f ms from where the original has it against the video", stream, 1000*off)
				}
			}
		})
	}
	t.Run("a hole", func(t *testing.T) {
		original := filepath.Join(dir, "hole.m2ts")
		remuxStartRun(t, "-i", filepath.Join(dir, "video.mkv"), "-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:duration=2,aselect='not(between(t,0.5,1.5))'",
			"-map", "0", "-map", "1", "-c:v", "copy", "-c:a", "pcm_bluray", "-ac", "2", original)
		run := remuxAudioRun(t, original)
		var largest [2]float64
		for i, path := range []string{original, run.path} {
			packets := remuxStartTimes(t, t.Context(), path, "a:0", "packet=pts_time")
			for k := 1; k < len(packets); k++ {
				largest[i] = max(largest[i], packets[k]-packets[k-1])
			}
		}
		// a packet of the output is longer than one of the original
		if largest[0] < 0.9 || math.Abs(largest[1]-largest[0]) > 0.1 {
			t.Errorf("the largest step between packets is %.3f s in the original and %.3f in the output, want the hole of 1 s in both", largest[0], largest[1])
		}
	})
}

// TestRemuxSwapVideoAudioLeftOut remuxes for real onto a MOV original one of whose audio tracks names a
// codec Matroska does not hold and ffmpeg does not decode (the sample entry of a PCM track rewritten):
// AC-4, and one ffmpeg does not know. The track is left out and told, the other one copied;
// RemuxAudioRefused tells it of the original alone. With every audio stream mapped, the remux failed on
// exit status 234.
func TestRemuxSwapVideoAudioLeftOut(t *testing.T) {
	dir := remuxAudioClips(t)
	whole := filepath.Join(dir, "whole.mov")
	remuxStartRun(t, "-i", filepath.Join(dir, "video.mkv"), "-i", filepath.Join(dir, "mp2.mka"), "-i", filepath.Join(dir, "ac3.mka"),
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-c:a:0", "pcm_s16le", whole)
	data, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte("sowt")) != 1 {
		t.Fatal("the sample entry of the PCM track is not named once: the case is not made")
	}
	for _, entry := range []string{"ac-4", "zzzz"} {
		t.Run(entry, func(t *testing.T) {
			original := filepath.Join(t.TempDir(), "original.mov")
			if err := os.WriteFile(original, bytes.Replace(data, []byte("sowt"), []byte(entry), 1), 0o644); err != nil {
				t.Fatal(err)
			}
			run := remuxAudioRun(t, original)
			if len(run.refused) != 1 || run.refused[0].Index != 1 || len(run.converted)+len(run.silent) > 0 {
				t.Errorf("told of %d refused, %d converted, %d silent, want stream 1 refused alone", len(run.refused), len(run.converted), len(run.silent))
			}
			if len(run.audio) != 1 || run.audio[0].CodecName != "ac3" {
				t.Fatalf("want the AC-3 alone in the output: %s", run.command)
			}
			probe, err := GetStreamsInfos(t.Context(), GetStreamsInfosConfig{Path: original})
			if err != nil {
				t.Fatal(err)
			}
			told, err := RemuxAudioRefused(t.Context(), original, probe, nil, nil)
			if err != nil || len(told) != 1 || told[0].Index != 1 {
				t.Errorf("RemuxAudioRefused: %d streams, %v, want stream 1", len(told), err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = RemuxAudioRefused(ctx, original, probe, nil, nil); !errors.Is(err, context.Canceled) {
				t.Errorf("RemuxAudioRefused, cancelled: %v, want the cancellation", err)
			}
		})
	}
}

// TestRemuxSwapVideoLateAudio remuxes for real onto originals one of whose audio streams has its first
// packet 12 s after the video, later than ffmpeg looks for it when it opens the file: every stream is
// in the output, in the order of the file, with the sound of the original at its place against the
// video; a stream declared without a packet is left out and told. The remux of the MPEG-TS files failed
// ("sample rate not set", exit status 234), and that of the MPEG-PS files ended with status 0 without
// the stream.
func TestRemuxSwapVideoLateAudio(t *testing.T) {
	dir := remuxAudioClips(t)
	clip := func(name string) string { return filepath.Join(dir, name) }
	remuxStartRun(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-t", "15", "-c:v", "mpeg2video", "-bf", "2", "-g", "12", "-q:v", "4", clip("long.mkv"))
	remuxStartRun(t, "-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000", "-t", "15", "-c:a", "ac3", clip("long.mka"))
	remuxStartRun(t, "-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:amplitude=0.4:duration=2", "-ac", "2", "-c:a", "pcm_s16le", clip("pcm.mka"))
	remuxStartRun(t, "-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000", "-t", "2", "-c:a", "aac", clip("aac.mka"))
	file := func(name string, streams ...string) string { return remuxStartFile(t, dir, name, streams...) }
	pcm := clip("late.m2ts")
	remuxStartRun(t, "-i", clip("long.mkv"), "-i", clip("long.mka"), "-itsoffset", "12", "-i", clip("pcm.mka"),
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-c:a:1", "pcm_bluray", "-max_interleave_delta", "0", pcm)
	data, err := os.ReadFile(file("whole.ts", "long.mkv@0", "long.mka@0.2", "mp2.mka@13"))
	if err != nil {
		t.Fatal(err)
	}
	cut := clip("cut.ts") // as a recording starts: on a packet, in the middle of a group of pictures
	if err = os.WriteFile(cut, data[len(data)/11/188*188:], 0o644); err != nil {
		t.Fatal(err)
	}
	// its program tables taken away from 500 packets before the first of the late stream (PID 0x102) to
	// its end, as those of a stream starting right before the end of a file are
	sparse := clip("sparse.ts")
	remuxStartRun(t, "-i", clip("long.mkv"), "-i", clip("long.mka"), "-itsoffset", "12", "-i", clip("mp2.mka"), "-map", "0", "-map", "1", "-map", "2",
		"-c", "copy", "-metadata:s:a:0", "language=ita", "-metadata:s:a:1", "language=spa", "-max_interleave_delta", "0", clip("tables.ts"))
	if data, err = os.ReadFile(clip("tables.ts")); err != nil {
		t.Fatal(err)
	}
	pid := func(packet int) int { return int(data[packet*188+1]&0x1f)<<8 | int(data[packet*188+2]) }
	first := 0
	for pid(first) != 0x102 {
		first++
	}
	var kept []byte
	for packet := range len(data) / 188 {
		if table := pid(packet) == 0 || pid(packet) == 0x1000; !table || packet < first-500 {
			kept = append(kept, data[packet*188:(packet+1)*188]...)
		}
	}
	if err = os.WriteFile(sparse, kept, 0o644); err != nil {
		t.Fatal(err)
	}
	empty := clip("empty.ts") // -t ends it before the first packet of its last stream
	remuxStartRun(t, "-i", clip("video.mkv"), "-i", clip("ac3.mka"), "-itsoffset", "10", "-i", clip("mp2.mka"),
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy", "-t", "2", empty)
	for _, tc := range []struct {
		name, original string
		codecs         string // of the output's audio
		languages      string // of the output's audio, where the original declares them
		silent         int    // the stream left out, 0 for none
		// where the late stream of an MPEG-PS file starts: ffprobe lists no packet of it
		stream int
		start  float64
	}{
		{name: "MPEG-TS, the last of two", original: file("last.ts", "long.mkv@0", "long.mka@0.5", "mp2.mka@12"), codecs: "ac3 mp2"},
		{name: "MPEG-TS, before another", original: file("middle.ts", "long.mkv@0.3", "mp2.mka@12", "long.mka@0"), codecs: "mp2 ac3"},
		{name: "MPEG-TS, the only one", original: file("only.ts", "long.mkv@0", "ac3.mka@12"), codecs: "ac3"},
		{name: "MPEG-TS, two late", original: file("both.ts", "long.mkv@0", "aac.mka@12", "ac3.mka@13"), codecs: "aac ac3"},
		{name: "MPEG-TS, cut", original: cut, codecs: "ac3 mp2"},
		{name: "MPEG-TS, after its last program tables", original: sparse, codecs: "ac3 mp2", languages: "ita spa"},
		{name: "M2TS, the PCM of a Blu-ray", original: pcm, codecs: "ac3 flac"},
		{name: "MPEG-TS, without a packet", original: empty, codecs: "ac3", silent: 2},
		{name: "MPEG-PS of MPEG-1", original: file("late.mpg", "long.mkv@0", "mp2.mka@0.5", "ac3.mka@12"), codecs: "mp2 ac3", stream: 1, start: 12},
		{name: "MPEG-PS of MPEG-2", original: file("late.vob", "long.mkv@0", "mp2.mka@12"), codecs: "mp2", stream: 0, start: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := remuxAudioRun(t, tc.original)
			var codecs, languages []string
			for _, stream := range run.audio {
				codecs = append(codecs, string(stream.CodecName))
				if language, declared := stream.Tags["language"]; declared {
					languages = append(languages, language)
				}
			}
			if got := strings.Join(languages, " "); got != tc.languages {
				t.Errorf("the output's audio is in %q, want %q", got, tc.languages)
			}
			if got := strings.Join(codecs, " "); got != tc.codecs {
				t.Fatalf("the output's audio is %q, want %q: %s", got, tc.codecs, run.command)
			}
			var silent []int
			for _, stream := range run.silent {
				silent = append(silent, stream.Index)
			}
			if (tc.silent == 0) != (len(silent) == 0) || tc.silent != 0 && !slices.Equal(silent, []int{tc.silent}) || len(run.refused) > 0 {
				t.Errorf("told of the streams %v silent and %d refused, want %d silent (0 for none)", silent, len(run.refused), tc.silent)
			}
			for i := range codecs {
				stream := "a:" + strconv.Itoa(i)
				got := remuxAudioStart(t, run.path, stream)
				if tc.start != 0 && i == tc.stream {
					// the first samples of an encoder come before the time given: 5.3 ms of AC-3, 10 of MP2
					if got > tc.start+0.001 || got < tc.start-0.011 {
						t.Errorf("stream %s starts %.6f s after the video, want %.0f s", stream, got, tc.start)
					}
				} else if want := remuxAudioStart(t, tc.original, stream); math.Abs(got-want) > 0.001+2e-6 {
					t.Errorf("stream %s starts %.6f s after the video, want %.6f", stream, got, want)
				}
				was, is := remuxAudioSamples(t, tc.original, "0:"+stream, "pcm_s16le"), remuxAudioSamples(t, run.path, "0:"+stream, "pcm_s16le")
				if len(was) == 0 || !bytes.Equal(was, is) {
					t.Errorf("stream %s: %d bytes of samples in the output, not the %d of the original", stream, len(is), len(was))
				}
			}
		})
	}
}
