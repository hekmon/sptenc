package ffmpeg

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fromHex returns the bytes of a hexadecimal text, its spaces ignored.
func fromHex(t *testing.T, text string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(text, " ", ""))
	if err != nil {
		t.Fatalf("%q: %s", text, err)
	}
	return b
}

// escapeNAL inserts an emulation_prevention_three_byte where a NAL unit's payload needs one: after
// two zero bytes followed by a byte of 3 or less.
func escapeNAL(payload []byte) []byte {
	var escaped []byte
	zeros := 0
	for _, b := range payload {
		if zeros >= 2 && b <= 3 {
			escaped = append(escaped, 3)
			zeros = 0
		}
		escaped = append(escaped, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return escaped
}

// checkKeyframes fails the test unless got holds, keyframe by keyframe, the mastering display and
// the light level of want: a display compared with MasteringDisplay.Equal and nil only equal to
// nil, a no-value entry (None and not nil) only to a no-value entry, a light level exactly, nil
// only equal to nil.
func checkKeyframes(t *testing.T, name string, got, want []HDRSideData) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d keyframes read, want %d", name, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if (g.MasteringDisplay == nil) != (w.MasteringDisplay == nil) || (g.MasteringDisplay != nil &&
			(g.MasteringDisplay.None() != w.MasteringDisplay.None() || !g.MasteringDisplay.Equal(w.MasteringDisplay))) {
			t.Errorf("%s, keyframe %d: mastering display %v, want %v", name, i, g.MasteringDisplay, w.MasteringDisplay)
		}
		if (g.LightLevel == nil) != (w.LightLevel == nil) || (g.LightLevel != nil && *g.LightLevel != *w.LightLevel) {
			t.Errorf("%s, keyframe %d: light level %s, want %s", name, i, g.LightLevel, w.LightLevel)
		}
	}
}

// TestHEVCKeyframesHDR reads literal HEVC streams as KeyframesHDRSideData writes them: access unit
// delimiters and prefix SEI NAL units. The SEI messages of the first access unit are those libx265
// wrote (hdr10, master-display G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)
// L(10000000,50), max-cll 1000,400), as ffmpeg copied them out (its master build of 2026-12,
// N-130592), an emulation prevention byte in the minimum luminance; the second unit carries none;
// the third, written for the test, carries both messages of zeros in one SEI NAL unit behind a start
// code of four bytes. Each is read for what it holds, and a stream that does not start with a
// delimiter or holds a message cut short is refused.
func TestHEVCKeyframesHDR(t *testing.T) {
	aud := fromHex(t, "000001 4601 50")
	lightLevel := fromHex(t, "000001 4e01 9004 03e8 0190 80")
	display := fromHex(t, "000001 4e01 8918 33c2 86c4 1d4c 0bb8 84d0 3e80 3d13 4042 0098 9680 0000 0300 3280")
	zeros := append(fromHex(t, "00000001 4e01"),
		escapeNAL(append(append(fromHex(t, "9004"), make([]byte, 4)...), append(fromHex(t, "8918"), make([]byte, 24)...)...))...)
	zeros = append(zeros, 0x80)
	stream := slices.Concat(aud, lightLevel, display, aud, aud, zeros)
	got, err := hevcKeyframesHDR(stream)
	if err != nil {
		t.Fatal(err)
	}
	checkKeyframes(t, "the stream", got, []HDRSideData{
		{MasteringDisplay: masteringDisplay(t, testDisplaySEI, testLuminanceSEI), LightLevel: &LightLevel{MaxContent: 1000, MaxAverage: 400}},
		{},
		{MasteringDisplay: &MasteringDisplay{}, LightLevel: &LightLevel{}},
	})
	if !got[0].MasteringDisplay.Equal(masteringDisplay(t, testDisplayReduced, testLuminanceReduced)) {
		t.Errorf("the SEI's display %s is not ffmpeg's side data's", got[0].MasteringDisplay)
	}
	for name, refused := range map[string][]byte{
		"an SEI before any delimiter": slices.Concat(lightLevel, aud),
		"a message cut short":         slices.Concat(aud, fromHex(t, "000001 4e01 9008 03e8 0190 80")),
	} {
		if _, err := hevcKeyframesHDR(refused); err == nil {
			t.Errorf("%s: read, want it refused", name)
		}
	}
}

// TestAV1KeyframesHDR reads literal AV1 streams as KeyframesHDRSideData writes them: temporal
// delimiters and metadata OBUs, each with its size. The metadata OBUs of the first temporal unit
// are those libsvtav1 wrote from frames declaring the display of TestHEVCKeyframesHDR and a light
// level of 1000 and 400, as ffmpeg copied them out (its master build of 2026-12, N-130592); the
// second unit carries none; the third, written for the test, carries both of zeros. Each is read for
// what it holds, and an OBU without its size or a metadata OBU before any delimiter is refused.
func TestAV1KeyframesHDR(t *testing.T) {
	td := fromHex(t, "1200")
	lightLevel := fromHex(t, "2a06 01 03e8 0190 80")
	display := fromHex(t, "2a1a 02 ae14 51ec 43d7 b0a4 2666 0f5c 500d 5439 0003e800 00000052 80")
	zeros := slices.Concat(fromHex(t, "2a06 01"), make([]byte, 4), fromHex(t, "80 2a1a 02"), make([]byte, 24), fromHex(t, "80"))
	got, err := av1KeyframesHDR(slices.Concat(td, lightLevel, display, td, td, zeros))
	if err != nil {
		t.Fatal(err)
	}
	checkKeyframes(t, "the stream", got, []HDRSideData{
		{MasteringDisplay: masteringDisplay(t, testDisplayReduced, testLuminanceReduced), LightLevel: &LightLevel{MaxContent: 1000, MaxAverage: 400}},
		{},
		{MasteringDisplay: &MasteringDisplay{}, LightLevel: &LightLevel{}},
	})
	// as ffmpeg's side data reads the same OBU (see MasteringDisplay.Equal)
	if want := masteringDisplay(t, []string{"44564/65536", "20972/65536", "17367/65536", "45220/65536", "9830/65536", "3932/65536",
		"20493/65536", "21561/65536"}, []string{"82/16384", "256000/256"}); !sameMasteringDisplay(got[0].MasteringDisplay, want) {
		t.Errorf("the OBU's display %s, want %s exactly", got[0].MasteringDisplay, want)
	}
	for name, refused := range map[string][]byte{
		"an OBU without its size":           slices.Concat(td, fromHex(t, "28 01 03e8 0190 80")),
		"a metadata OBU before a delimiter": slices.Concat(lightLevel, td),
		"an OBU cut short":                  slices.Concat(td, fromHex(t, "2a09 01 03e8 0190 80")),
	} {
		if _, err := av1KeyframesHDR(refused); err == nil {
			t.Errorf("%s: read, want it refused", name)
		}
	}
}

// TestKeyframesHDRSideData reads, for real, the keyframes of Matroska files of three segments of 12
// frames at 24 fps concatenated by a stream copy, each segment encoded from an FFV1 clip declaring a
// mastering display and a light level in its container, the second one stripped of its SEI messages
// (filter_units=remove_types=39) or its metadata OBUs (remove_types=5): libx265 and libsvtav1. The
// first and the third keyframes hold the values ffmpeg's own reading of the first keyframe's
// bitstream gives (BitstreamSideData), the second none, at 0, 0.5 and 1 s. A codec other than HEVC
// and AV1 is refused. Skipped without ffmpeg and ffprobe; each case without its encoder.
func TestKeyframesHDRSideData(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	if _, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: "unused.mkv", Codec: "ffv1"}); err == nil ||
		!strings.Contains(err.Error(), `no reading of the keyframes of the codec "ffv1"`) {
		t.Errorf("an FFV1 file: %v, want the refusal of its codec", err)
	}
	encoders, err := GetEncoders(ctx)
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	for _, tc := range []struct {
		encoder string
		codec   CodecName
		args    []string
		strip   string
	}{
		{"libx265", CodecVideoHEVC, []string{"-c:v", "libx265", "-x265-params", "log-level=error"}, "filter_units=remove_types=39"},
		{"libsvtav1", CodecVideoAV1, []string{"-c:v", "libsvtav1", "-preset", "12"}, "filter_units=remove_types=5"},
	} {
		t.Run(tc.encoder, func(t *testing.T) {
			hdrClipNeeds(t, encoders, "ffv1", tc.encoder)
			dir := t.TempDir()
			source := filepath.Join(dir, "source.mkv")
			hdrClipFFmpeg(t, ctx, "-mastering_display:v:0", "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)",
				"-content_light:v:0", "1000,400", "-f", "lavfi", "-i",
				"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
				"-c:v", "ffv1", source)
			var list bytes.Buffer
			for i := range 3 {
				segment := filepath.Join(dir, "seg"+string(rune('1'+i))+".mkv")
				hdrClipFFmpeg(t, ctx, append(append([]string{"-i", source}, tc.args...), segment)...)
				if i == 1 {
					stripped := filepath.Join(dir, "stripped.mkv")
					hdrClipFFmpeg(t, ctx, "-i", segment, "-c", "copy", "-bsf:v", tc.strip, stripped)
					segment = stripped
				}
				// each segment's exact duration, as GenerateConcatList writes it: left to the
				// container, ffmpeg 9.0.2 starts the third keyframe at 0.999 s
				list.WriteString("file '" + segment + "'\nduration 0.5\n")
			}
			listPath := filepath.Join(dir, "list.txt")
			if err := os.WriteFile(listPath, list.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "output.mkv")
			hdrClipFFmpeg(t, ctx, "-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", output)
			first, err := BitstreamSideData(ctx, BitstreamSideDataConfig{Path: output, Codec: tc.codec, TempDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			firstData, err := ReadHDRSideData(first.SideDataList)
			if err != nil || firstData.MasteringDisplay.None() || firstData.LightLevel.None() {
				t.Fatalf("the first keyframe's bitstream: %+v (%v), want a mastering display and a light level", firstData, err)
			}
			keyframes, err := KeyframesHDRSideData(ctx, KeyframesHDRSideDataConfig{Path: output, Codec: tc.codec})
			if err != nil {
				t.Fatal(err)
			}
			var times []string
			var data []HDRSideData
			for _, keyframe := range keyframes {
				times = append(times, keyframe.Time)
				data = append(data, keyframe.Data)
			}
			if want := []string{"0.000000", "0.500000", "1.000000"}; !slices.Equal(times, want) {
				t.Errorf("the keyframes at %q, want %q", times, want)
			}
			ffmpegReading := HDRSideData{MasteringDisplay: firstData.MasteringDisplay, LightLevel: firstData.LightLevel}
			checkKeyframes(t, "the keyframes", data, []HDRSideData{ffmpegReading, {}, ffmpegReading})
		})
	}
}

// TestKeyframeTimesAndPairing holds the reading of ffprobe's packet list and
// the pairing of its keyframes with those read from the bitstream: the times
// of the packets flagged K alone, a line without its flags refused, and lists
// of different lengths refused, a keyframe the filters dropped otherwise
// shifting every later reading onto another keyframe's time.
func TestKeyframeTimesAndPairing(t *testing.T) {
	times, err := keyframeTimes([]byte("0.000000,K__\n0.041708,___\n\n0.083417,__D\n0.500000,K_D\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"0.000000", "0.500000"}; !slices.Equal(times, want) {
		t.Errorf("keyframe times %q, want %q", times, want)
	}
	if _, err = keyframeTimes([]byte("0.000000,K__\n0.041708\n")); err == nil {
		t.Error("a packet line without its flags read, want an error")
	}
	none := HDRSideData{}
	light := HDRSideData{LightLevel: &LightLevel{MaxContent: 1000, MaxAverage: 400}}
	keyframes, err := pairKeyframes("x.mkv", []string{"0.000000", "0.500000"}, []HDRSideData{light, none})
	if err != nil {
		t.Fatal(err)
	}
	if len(keyframes) != 2 || keyframes[0].Time != "0.000000" || keyframes[0].Data.LightLevel == nil ||
		keyframes[1].Time != "0.500000" || keyframes[1].Data.LightLevel != nil {
		t.Errorf("paired keyframes %+v", keyframes)
	}
	for _, data := range [][]HDRSideData{{light}, {light, none, none}} {
		if _, err = pairKeyframes("x.mkv", []string{"0.000000", "0.500000"}, data); err == nil ||
			!strings.Contains(err.Error(), "lists 2 keyframes in x.mkv, "+strconv.Itoa(len(data))+" were read") {
			t.Errorf("%d keyframes read for 2 listed: error %v, want the two counts", len(data), err)
		}
	}
}
