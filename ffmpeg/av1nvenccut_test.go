package ffmpeg

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// What ffmpeg says of an AV1 packet the NVIDIA driver cut short (9.0.2 and N-130592 but for its addresses): with the
// filter declaring the chroma location, which leaves the packet out and lets ffmpeg end with status 0, and without it.
const (
	cutPacketFilterError = "[av1_metadata @ 0x1] Invalid OBU length: 3902404, but only 2321831 bytes remaining in fragment.\n" +
		"[av1_metadata @ 0x1] Failed to read temporal unit from packet."
	// the packet cut inside the few bytes telling the size of a picture, which the filter alone words so
	cutPacketSizeError  = "[av1_metadata @ 0x1] Invalid leb128 at obu_size: bitstream ended.\n[av1_metadata @ 0x1] Failed to read temporal unit from packet."
	cutPacketMuxerError = "[matroska @ 0x1] Error when reformatting data of a packet from stream 0.\n[out#0/matroska @ 0x1] Error muxing a packet"
)

// TestAV1NVEncEncodesAgainWhenCut runs AV1NVEncEncodeQP on a stand-in for ffmpeg, on every machine: an encode is made
// again, without B-frames, when ffmpeg tells of a packet cut short, once, and for no other failure, whose lines reach
// RuntimeError whole. RuntimeError gets one line for an encode made again, ffmpeg's going to Debug. A second encode cut
// too is an error, ffmpeg ending with status 0 or not.
func TestAV1NVEncEncodesAgainWhenCut(t *testing.T) {
	const again = "encoding again without B-frames"
	for _, test := range []struct {
		name    string
		encodes []string // what each encode does, see fakeTrialEncodesEnv
		said    []string // a part of each line of RuntimeError
		fails   bool
	}{
		{"passes", []string{fakeTrialPass}, nil, false},
		{"cut, told by the filter, ffmpeg ending well", []string{fakeTrialSays + cutPacketFilterError, fakeTrialPass}, []string{again}, false},
		{"cut, told by the filter", []string{cutPacketFilterError, fakeTrialPass}, []string{again}, false},
		{"cut where a size is told", []string{fakeTrialSays + cutPacketSizeError, fakeTrialPass}, []string{again}, false},
		{"cut, told by the muxer", []string{cutPacketMuxerError, fakeTrialPass}, []string{again}, false},
		{"cut, then no session left", []string{cutPacketFilterError, trialBusyError}, []string{again, trialBusyError}, true},
		{"cut twice", []string{cutPacketMuxerError, cutPacketFilterError},
			append([]string{again}, strings.Split(cutPacketFilterError, "\n")...), true},
		{"cut twice, ffmpeg ending well", []string{fakeTrialSays + cutPacketFilterError, fakeTrialSays + cutPacketFilterError},
			append([]string{again}, strings.Split(cutPacketFilterError, "\n")...), true},
		{"no session left", []string{trialBusyError}, []string{trialBusyError}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := useFakeTrial(t, test.encodes...)
			input := filepath.Join(t.TempDir(), "input.mkv")
			if err := os.WriteFile(input, []byte("64x64"), 0o644); err != nil {
				t.Fatal(err)
			}
			var said, debug []string
			err := AV1NVEncEncodeQP(t.Context(), AV1NVEncEncodeQPConfig{Input: input, Output: filepath.Join(t.TempDir(), "encode.mkv"), Quantization: 5,
				OwnPriority: true, Debug: func(msg string) { debug = append(debug, msg) }, RuntimeError: func(err error) { said = append(said, err.Error()) }})
			if (err != nil) != test.fails {
				t.Errorf("want a failure: %t, got %v", test.fails, err)
			}
			if !slices.EqualFunc(said, test.said, strings.Contains) {
				t.Errorf("RuntimeError was given %q, want lines holding %q", said, test.said)
			}
			commands := fakeTrialCommands(t, dir)
			if len(commands) != len(test.encodes) {
				t.Fatalf("want %d encodes, got %q", len(test.encodes), commands)
			}
			for i, command := range commands {
				if got, want := strings.Contains(command, " -bf 0 "), i > 0; got != want {
					t.Errorf("encode %d: want it without B-frames: %t, got %s", i+1, want, command)
				}
			}
			if len(commands) > 1 {
				first, _, _ := strings.Cut(strings.TrimPrefix(test.encodes[0], fakeTrialSays), "\n")
				if !slices.Contains(debug, "ffmpeg: "+first) {
					t.Errorf("Debug was not given %q: %q", first, debug)
				}
				// nothing else changes from one encode to the other
				if got := strings.Replace(commands[1], " -bf 0 ", " ", 1); got != commands[0] {
					t.Errorf("the second encode is\n%s\nwant, but for -bf 0,\n%s", commands[1], commands[0])
				}
			}
		})
	}
}

// lateContext is a context done once stopped is set, that kills no process: the one of a caller stopping just after
// ffmpeg ended.
type lateContext struct {
	context.Context
	stopped *atomic.Bool
}

func (c lateContext) Err() error {
	if c.stopped.Load() {
		return context.Canceled
	}
	return c.Context.Err()
}

// TestAV1NVEncStoppedAfterCut: an encode of which a packet was cut, ffmpeg ending with status 0, is not returned as a
// success when the caller stops before the second one.
func TestAV1NVEncStoppedAfterCut(t *testing.T) {
	dir := useFakeTrial(t, fakeTrialSays+cutPacketFilterError, fakeTrialPass)
	input := filepath.Join(t.TempDir(), "input.mkv")
	if err := os.WriteFile(input, []byte("64x64"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stopped atomic.Bool
	err := AV1NVEncEncodeQP(lateContext{t.Context(), &stopped}, AV1NVEncEncodeQPConfig{Input: input, Output: filepath.Join(t.TempDir(), "encode.mkv"), Quantization: 5,
		OwnPriority: true, FFMPEGStatsReport: func(ProgressStats) { stopped.Store(true) }})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("want the cancellation, got %v", err)
	}
	if commands := fakeTrialCommands(t, dir); len(commands) != 1 {
		t.Errorf("want one encode, got %q", commands)
	}
}

// TestAV1NVEncStoppedWhenCut: an encode the caller stops once a packet was told cut is not made again, and what
// ffmpeg said of it reaches RuntimeError.
func TestAV1NVEncStoppedWhenCut(t *testing.T) {
	dir := useFakeTrial(t, cutPacketMuxerError, fakeTrialPass)
	input := filepath.Join(t.TempDir(), "input.mkv")
	if err := os.WriteFile(input, []byte("64x64"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stopped := errors.New("stopped")
	var said []string
	err := AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: filepath.Join(t.TempDir(), "encode.mkv"), Quantization: 5, OwnPriority: true,
		RuntimeError: func(err error) { said = append(said, err.Error()) },
		// the stand-in ends its progress as it fails, after its error lines
		FFMPEGStatsReport: func(ProgressStats) { cancel(stopped) }})
	if err == nil {
		t.Error("want the failure of the encode, got none")
	}
	if commands := fakeTrialCommands(t, dir); len(commands) != 1 {
		t.Errorf("want one encode, got %q", commands)
	}
	if want := strings.Split(cutPacketMuxerError, "\n"); !slices.Equal(said, want) {
		t.Errorf("RuntimeError was given %q, want %q", said, want)
	}
}

// TestAV1NVEncEncodesNoise encodes 24 pictures of strong noise at QP 1, whose packets of three pictures are larger than
// the buffer the NVIDIA driver writes them in: the file must hold every picture, close to the input's, whether the
// input declares a chroma location (the packet is read by a filter) or not (by the muxer). The same clip at QP 200, of
// packets that fit, is encoded once, with B-frames. Without the second encode, the first case holds 13 pictures and the
// second fails. The input declares a light level, which the keyframe of the encode kept holds, be it the first or the
// second. Skipped without ffmpeg, ffprobe or av1_nvenc. A driver or an ffmpeg that no longer cuts the packets
// skips the first part too: the second encode is then of no use on this machine. So would one choosing no B-frame
// under the lookahead, which the message tells apart: on this clip the one it was written with (621.47) keeps them.
func TestAV1NVEncEncodesNoise(t *testing.T) {
	ctx := t.Context()
	hevcColorsEncoders(t, ctx, "ffv1", AV1EncoderNVEnc)
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=320x192:duration=0.1",
		"-c:v", string(AV1EncoderNVEnc), "-f", "null", "-").CombinedOutput(); err != nil {
		t.Skipf("av1_nvenc does not encode on this machine: %s\n%s", err, output)
	}
	const frames, samples = 24, 320 * 192 * 3 / 2
	decode := func(path string) (codes []uint16) {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
			"-fps_mode", "passthrough", "-pix_fmt", "yuv420p10le", "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatalf("failed to decode %s: %s", path, err)
		}
		for i := 0; i+1 < len(output); i += 2 {
			codes = append(codes, binary.LittleEndian.Uint16(output[i:]))
		}
		return
	}
	for _, test := range []struct {
		location string
		qp       int
	}{{"left", 1}, {"unspecified", 1}, {"left", 200}} {
		t.Run(test.location+", QP "+map[int]string{1: "1", 200: "200"}[test.qp], func(t *testing.T) {
			dir := t.TempDir()
			input, output := filepath.Join(dir, "input.mkv"), filepath.Join(dir, "encode.mkv")
			hevcColorsFFmpeg(t, ctx, "-content_light:v:0", "7,3", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24,noise=alls=60:allf=t+u,format=yuv420p10le,setparams=chroma_location="+test.location,
				"-frames:v", "24", "-c:v", "ffv1", input)
			var commands, said []string
			if err := AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Preset: NVEncPresetP7, Quantization: test.qp, FromZero: true,
				Debug: func(msg string) {
					if strings.HasPrefix(msg, "Encode with: ") {
						commands = append(commands, msg)
					}
				},
				RuntimeError: func(err error) { said = append(said, err.Error()) }}); err != nil {
				t.Fatalf("%s\n%s", err, strings.Join(said, "\n"))
			}
			if filter := strings.Contains(commands[0], "av1_metadata"); filter != (test.location == "left") {
				t.Errorf("want a filter declaring the chroma location: %t, got %s", !filter, commands[0])
			}
			keyframes, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: output, Codec: CodecVideoAV1})
			if err != nil || len(keyframes) != 1 {
				t.Fatalf("want one keyframe, got %v (%v)", keyframes, err)
			}
			checkKeyframes(t, output, []HDRSideData{keyframes[0].Data}, []HDRSideData{{LightLevel: &LightLevel{MaxContent: 7, MaxAverage: 3}}})
			if test.qp == 200 {
				if len(commands) != 1 || strings.Contains(commands[0], "-bf") || len(said) > 0 {
					t.Errorf("want one encode, its B-frames the encoder's, and nothing said, got %q and %q", commands, said)
				}
				return
			}
			want, got := decode(input), decode(output)
			if len(want) != frames*samples || len(got) != len(want) {
				t.Fatalf("%d samples decoded from the input, %d from its encode, want %d", len(want), len(got), frames*samples)
			}
			for frame := range frames {
				difference := 0
				for i := frame * samples; i < (frame+1)*samples; i++ {
					difference += max(int(got[i]), int(want[i])) - min(int(got[i]), int(want[i]))
				}
				// another picture of this noise is more than 60 codes away
				if mean := float64(difference) / samples; mean > 2 {
					t.Errorf("picture %d differs from the input's by %.2f codes of 1023 on average, want 2 at most", frame, mean)
				}
			}
			if len(commands) == 1 {
				if !av1PacketOfSeveralPictures(t, output) {
					t.Skip("the encoder chose no B-frame for this clip, under its lookahead: no packet holds several pictures, and none could be cut short. " +
						"This says nothing of the defect AV1NVEncEncodeQP works around")
				}
				t.Skip("the driver cut no packet short, some holding several pictures: the defect AV1NVEncEncodeQP works around does not show with this driver " +
					"and this ffmpeg (ffmpeg/README.md, The packets av1_nvenc cuts short, says what to remove once it is gone everywhere)")
			}
			if len(commands) != 2 || len(said) != 1 {
				t.Errorf("want two encodes and one line, got %d and %q", len(commands), said)
			}
		})
	}
}

// av1PacketOfSeveralPictures tells whether a packet of a Matroska file holds more than one picture, as those of an
// encode with B-frames do.
func av1PacketOfSeveralPictures(t *testing.T, path string) (several bool) {
	t.Helper()
	file, err := openMatroska(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.close()
	for {
		id, body, err := file.next()
		if err == io.EOF {
			return
		}
		if err == nil && id == mkvCluster {
			err = eachMatroskaFrame(body, func(_ uint32, _ []byte, block *matroskaBlock, _ func([]byte) []byte) error {
				if block == nil {
					return nil
				}
				units, err := cutAV1Units(block.frame)
				pictures := 0
				for _, unit := range units {
					if unit.obuType == obuFrame || unit.obuType == obuFrameHeader {
						pictures++
					}
				}
				several = several || pictures > 1
				return err
			})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}
