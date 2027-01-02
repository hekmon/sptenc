package ffmpeg

import (
	"bytes"
	"encoding/hex"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// avcC makes an H.264 decoder configuration record of one sequence and one picture parameter set,
// what follows them given.
func avcC(lengthSize int, sps, pps []byte, after ...byte) []byte {
	record := []byte{1, 100, 0, 30, 0xfc | byte(lengthSize-1), 0xe0 | 1, 0, byte(len(sps))}
	record = append(record, sps...)
	record = append(append(record, 1, 0, byte(len(pps))), pps...)
	return append(record, after...)
}

// prefixed makes a packet of NAL units prefixed by their length on 4 bytes.
func prefixed(units ...[]byte) (packet []byte) {
	for _, unit := range units {
		packet = append(append(packet, 0, 0, 0, byte(len(unit))), unit...)
	}
	return
}

// TestParseAVCDecoderConfiguration reads the size of the NAL unit lengths and the parameter sets of a
// record, and refuses another version and records cut short.
func TestParseAVCDecoderConfiguration(t *testing.T) {
	sps, pps := []byte{0x67, 1, 2, 3}, []byte{0x68, 4, 5}
	record := avcC(4, sps, pps, 0xfd, 0xf8, 0xf8, 0)
	lengthSize, sets, err := parseAVCDecoderConfiguration(record)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]byte{sps, pps}; lengthSize != 4 || !slices.EqualFunc(sets, want, bytes.Equal) {
		t.Errorf("want lengths of 4 bytes and %v, got %d and %v", want, lengthSize, sets)
	}
	for _, cut := range [][]byte{nil, append([]byte{0}, record[1:]...), record[:6], record[:9], record[:12], record[:14], record[:16], avcC(4, nil, pps)} {
		if _, sets, err := parseAVCDecoderConfiguration(cut); err == nil {
			t.Errorf("% x: want an error, got %v", cut, sets)
		}
	}
}

// TestCodecHeadersSame compares headers on literal bytes: H.264 and HEVC records on their parameter
// sets, whatever their order and what else they hold (an SEI message of libx265's options), and on
// the size of the NAL unit lengths for HEVC alone, other headers, a record that can not be read included, byte for
// byte.
func TestCodecHeadersSame(t *testing.T) {
	var (
		vps, sps, pps = []byte{32 << 1, 1, 1}, []byte{33 << 1, 1, 2}, []byte{34 << 1, 1, 3}
		otherPPS      = []byte{34 << 1, 1, 4}
		sei, otherSEI = []byte{39 << 1, 1, 5, 1}, []byte{39 << 1, 1, 5, 2}
		avcSPS        = []byte{0x67, 1, 2}
		avcPPS        = []byte{0x68, 3}
	)
	for _, tc := range []struct {
		name  string
		codec CodecName
		a, b  []byte
		same  bool
		sets  bool
	}{
		{"HEVC, other SEI messages", CodecVideoHEVC, hvcC(4, vps, sps, pps, sei), hvcC(4, vps, sps, pps, otherSEI), true, true},
		{"HEVC, an SEI message and none, another order", CodecVideoHEVC, hvcC(4, vps, sps, pps, sei), hvcC(4, pps, sps, vps), true, true},
		{"HEVC, another PPS", CodecVideoHEVC, hvcC(4, vps, sps, pps), hvcC(4, vps, sps, otherPPS), false, true},
		{"HEVC, a PPS more", CodecVideoHEVC, hvcC(4, vps, sps, pps), hvcC(4, vps, sps, pps, otherPPS), false, true},
		{"HEVC, other lengths", CodecVideoHEVC, hvcC(4, vps, sps, pps), hvcC(2, vps, sps, pps), false, true},
		{"H.264, other lengths", CodecVideoAVC, avcC(4, avcSPS, avcPPS), avcC(2, avcSPS, avcPPS), true, true},
		{"HEVC, no record", CodecVideoHEVC, []byte{0, 0, 1, 64}, []byte{0, 0, 1, 66}, false, false},
		{"H.264, what follows the sets", CodecVideoAVC, avcC(4, avcSPS, avcPPS), avcC(4, avcSPS, avcPPS, 0xfd, 0xf8, 0xf8, 0), true, true},
		{"H.264, another PPS", CodecVideoAVC, avcC(4, avcSPS, avcPPS), avcC(4, avcSPS, []byte{0x68, 4}), false, true},
		{"FFV1, the same", "ffv1", []byte{1, 2}, []byte{1, 2}, true, false},
		{"FFV1, another byte", "ffv1", []byte{1, 2}, []byte{1, 3}, false, false},
		{"FFV1, none and some", "ffv1", nil, []byte{1, 3}, false, false},
		{"VP9, none", CodecVideoVP9, nil, nil, true, false},
	} {
		a, b := newCodecHeaders(tc.codec, tc.a), newCodecHeaders(tc.codec, tc.b)
		if a.Same(b) != tc.same || b.Same(a) != tc.same {
			t.Errorf("%s: want same %t, got %t and %t the other way round", tc.name, tc.same, a.Same(b), b.Same(a))
		}
		if a.ParameterSets() != tc.sets {
			t.Errorf("%s: want parameter sets %t", tc.name, tc.sets)
		}
	}
}

// unhex returns the bytes of a hexadecimal literal.
func unhex(t *testing.T, literal string) []byte {
	t.Helper()
	data, err := hex.DecodeString(literal)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCodecHeadersCarriedBy tells, on literal packets, whether a keyframe gives the decoder parameter
// sets of its own that decode it, and what is said of the ones that do not. Taken: a packet carrying,
// for each set of its container, one of the same kind and id, whatever its content (another PPS 0, as
// a scene at another QP has), a second copy of them all included, and one holding an H.264 unit of
// one byte. Not taken: none, some or one set missing, a set before the one it refers to, that one given
// again after it included, a set after the slices, one that can not be read, in the packet or in the
// container, a packet carrying no PPS where the container holds no set, and one that can not be cut
// into units. The packets of H.264 are those of the concat demuxer, start codes in the place of the
// lengths. The sets are whole ones, written by libx265 and libx264: the id of an HEVC SPS lies past the
// first bytes NALUnit keeps.
func TestCodecHeadersCarriedBy(t *testing.T) {
	const none = "does not carry its own"
	var (
		vps       = unhex(t, "40010c01ffff01600000030090000003000003003c959409")
		sps       = unhex(t, "42010101600000030090000003000003003ca00a080c16595953930bc05a020000030002000003003010") // a coding tree of 64
		otherSPS  = unhex(t, "42010101600000030090000003000003003ca00a080c16595952930bc05a020000030002000003003010") // of 32
		pps       = unhex(t, "4401c072b06240")
		otherPPS  = unhex(t, "4401c073c189")
		pps1      = unhex(t, "4401501cac1890") // pps, its id 1
		layerPPS  = unhex(t, "4409c072b06240") // pps, of layer 1
		idr       = []byte{19 << 1, 1, 0xa0, 9}
		sei       = []byte{39 << 1, 1, 5}
		hevc      = newCodecHeaders(CodecVideoHEVC, hvcC(4, vps, sps, pps, sei))
		avcSPS    = unhex(t, "6764000cacb20283360220000003002000000601e28549")
		avcPPS    = unhex(t, "68cbc3cb22c0")
		avcPPS1   = unhex(t, "6852f0f2c8b0")
		avcSlice  = []byte{0x41, 0x9a}
		avcIDR    = []byte{0x65, 0x88}
		avcSEI    = []byte{0x06, 5}
		avc       = newCodecHeaders(CodecVideoAVC, avcC(4, avcSPS, avcPPS))
		avcTwoPPS = newCodecHeaders(CodecVideoAVC, slices.Concat(avcC(4, avcSPS, avcPPS)[:8+len(avcSPS)], []byte{2, 0, byte(len(avcPPS))}, avcPPS, []byte{0, byte(len(avcPPS1))}, avcPPS1))
	)
	if len(avcTwoPPS.sets) != 3 {
		t.Fatalf("want a record of three sets, got %d", len(avcTwoPPS.sets))
	}
	for _, tc := range []struct {
		name    string
		headers CodecHeaders
		packet  []byte
		want    string // empty for a keyframe that is taken
		none    bool
	}{
		{"HEVC, every set", hevc, prefixed(vps, sps, pps, sei, idr), "", false},
		{"HEVC, another PPS", hevc, prefixed(vps, sps, otherPPS, idr), "", false},
		{"HEVC, another SPS and another PPS", hevc, prefixed(vps, otherSPS, otherPPS, idr), "", false},
		{"HEVC, a PPS more", hevc, prefixed(vps, sps, pps, pps1, idr), "", false},
		{"HEVC, every set twice", hevc, prefixed(vps, sps, pps, vps, sps, pps, idr), "", false},
		{"HEVC, an IDR picture alone", hevc, prefixed(idr), none, true},
		{"HEVC, no VPS", hevc, prefixed(sps, pps, idr), "carries SPS 0 without VPS 0, which it refers to", false},
		{"HEVC, no SPS", hevc, prefixed(vps, pps, idr), "carries PPS 0 without SPS 0, which it refers to", false},
		{"HEVC, no PPS", hevc, prefixed(vps, sps, idr), "carries parameter sets but not PPS 0, which its container holds", false},
		{"HEVC, a PPS of another id", hevc, prefixed(vps, sps, pps1, idr), "carries parameter sets but not PPS 0, which its container holds", false},
		{"HEVC, the PPS before the SPS", hevc, prefixed(vps, pps, sps, idr), "carries SPS 0 after PPS 0, which refers to it", false},
		{"HEVC, the SPS again after the PPS", hevc, prefixed(vps, sps, pps, otherSPS, idr), "carries SPS 0 after PPS 0, which refers to it", false},
		{"HEVC, the SPS before the VPS", hevc, prefixed(sps, vps, pps, idr), "carries VPS 0 after SPS 0, which refers to it", false},
		{"HEVC, the sets after the slices", hevc, prefixed(idr, vps, sps, pps), "carries VPS 0 after its first slice", true},
		{"HEVC, a PPS after the slices", hevc, prefixed(vps, sps, pps, idr, otherPPS), "carries PPS 0 after its first slice", false},
		{"HEVC, an SPS cut before its id", hevc, prefixed(vps, sps[:15], pps, idr), "carries an SPS that can not be read (cut short)", false},
		{"HEVC, a PPS of another layer", hevc, prefixed(vps, sps, pps, layerPPS, idr), "carries a PPS that can not be read (of layer 1)", false},
		{"HEVC, an SPS of the container cut before its id", newCodecHeaders(CodecVideoHEVC, hvcC(4, vps, sps[:15], pps)), prefixed(vps, sps, pps, idr),
			"can not be compared with its container, which holds an SPS that can not be read (cut short)", false},
		{"H.264, a unit of the container that is no parameter set", newCodecHeaders(CodecVideoAVC, avcC(4, []byte{0x6f, 100, 0, 30, 0x80}, avcPPS)), annexB(avcSPS, avcPPS, avcIDR),
			"can not be compared with its container, which holds a unit that can not be read (not a parameter set)", false},
		{"HEVC, a container holding no set, every set", newCodecHeaders(CodecVideoHEVC, hvcC(4)), prefixed(vps, sps, pps, idr), "", false},
		{"HEVC, a container holding no set, no PPS", newCodecHeaders(CodecVideoHEVC, hvcC(4)), prefixed(vps, sps, idr), "carries parameter sets but no PPS", false},
		{"HEVC, a packet cut short", hevc, prefixed(vps, sps, pps, idr)[:20], "can not be cut into NAL units", false},
		{"HEVC, no packet", hevc, nil, "can not be cut into NAL units", false},
		{"H.264, an IDR picture", avc, annexB(avcSEI, avcIDR), none, true},
		{"H.264, an IDR picture and every set", avc, annexB(avcSPS, avcPPS, avcSEI, avcIDR), "", false},
		{"H.264, an IDR picture and the SPS", avc, annexB(avcSPS, avcIDR), "carries parameter sets but not PPS 0, which its container holds", false},
		{"H.264, an IDR picture and one PPS of two", avcTwoPPS, annexB(avcSPS, avcPPS, avcIDR), "carries parameter sets but not PPS 1, which its container holds", false},
		{"H.264, an IDR picture and two PPS", avcTwoPPS, annexB(avcSPS, avcPPS, avcPPS1, avcIDR), "", false},
		{"H.264, the PPS before the SPS", avc, annexB(avcPPS, avcSPS, avcIDR), "carries SPS 0 after PPS 0, which refers to it", false},
		{"H.264, the sets after the slices", avc, annexB(avcIDR, avcSPS, avcPPS), "carries SPS 0 after its first slice", true},
		{"H.264, a PPS cut before its id", avc, annexB(avcSPS, []byte{0x68, 0}, avcIDR), "carries a PPS that can not be read (cut short)", false},
		{"H.264, an IDR picture, a container holding no set", newCodecHeaders(CodecVideoAVC, []byte{1, 100, 0, 30, 0xff, 0xe0, 0}), annexB(avcIDR), none, true},
		{"H.264, an end of sequence and an end of stream, of one byte", avc, annexB(avcSPS, avcPPS, avcIDR, []byte{10}, []byte{11}), "", false},
		{"H.264, start codes of 3 bytes, zeros after a unit", avc, slices.Concat([]byte{0, 0, 1}, avcSPS, []byte{0, 0, 0, 0, 1}, avcPPS, []byte{0, 0, 1}, avcIDR, []byte{0, 0}), "", false},
		{"H.264, lengths in the place of the start codes", avc, prefixed(avcSPS, avcPPS, avcIDR), "can not be cut into NAL units", false},
		{"H.264, no packet", avc, nil, "can not be cut into NAL units", false},
		{"HEVC, a unit of one byte", hevc, prefixed(vps, sps, pps, idr, []byte{10}), "can not be cut into NAL units", false},
		{"H.264, another keyframe", avc, annexB(avcSEI, avcSlice), none, true},
		{"H.264, another keyframe and every set", avc, annexB(avcSPS, avcPPS, avcSlice), "", false},
		{"FFV1", newCodecHeaders("ffv1", []byte{1}), prefixed([]byte{1, 2}), none, true},
	} {
		if got, carriesNone := tc.headers.notCarriedBy(tc.packet); got != tc.want || carriesNone != tc.none {
			t.Errorf("%s: want %q, none carried %t, got %q, %t", tc.name, tc.want, tc.none, got, carriesNone)
		}
	}
}

// TestReadParameterSet reads the place of parameter sets and of the ones they refer to: libx265's with
// three sublayers, their ids checked with ffmpeg's trace_headers, and sets made bit by bit for ids
// other than 0, an HEVC SPS giving a profile and a level for its first sublayer and a level for its
// second one among them. An id past the highest one its codec allows is refused, and so are more zeros
// than an id has.
func TestReadParameterSet(t *testing.T) {
	made := func(header []byte, fields ...string) []byte { // the fields in bits, a stop bit after them
		bits := strings.Join(fields, "") + "1"
		bits += strings.Repeat("0", -len(bits)&7)
		for ; len(bits) > 0; bits = bits[8:] {
			value, err := strconv.ParseUint(bits[:8], 2, 8)
			if err != nil {
				t.Fatal(err)
			}
			header = append(header, byte(value))
		}
		return header
	}
	level := strings.Repeat("01", 4)
	profile := strings.Repeat("01", 44)
	hevcSPS, hevcPPS, avcSPS, avcPPS := []byte{33 << 1, 1}, []byte{34 << 1, 1}, []byte{0x27}, []byte{0x28}
	for _, tc := range []struct {
		name     string
		codec    CodecName
		nal      []byte
		set      string
		refersTo parameterSetPlace
		refusal  string
	}{
		{"HEVC, a VPS", CodecVideoHEVC, []byte{32 << 1, 1, 0x3c}, "VPS 3", parameterSetPlace{}, ""},
		{"HEVC, an SPS of three sublayers", CodecVideoHEVC, unhex(t, "42010401600000030090000003000003003c0000a00a080c1659594aca5654a4c2f016808000000300800000"), "SPS 0", parameterSetPlace{vpsKind, 0}, ""},
		{"HEVC, an SPS, its sublayers described", CodecVideoHEVC, made(hevcSPS, "0011", "010", "1", profile, level, "11", "01", strings.Repeat("00", 6), profile, level, level, "00110"),
			"SPS 5", parameterSetPlace{vpsKind, 3}, ""},
		{"HEVC, a PPS", CodecVideoHEVC, made(hevcPPS, "00000111111", "00110"), "PPS 62", parameterSetPlace{spsKind, 5}, ""},
		{"HEVC, a PPS past the last one", CodecVideoHEVC, made(hevcPPS, "0000001000001", "1"), "", parameterSetPlace{}, "an id out of range"},
		{"H.264, an SPS", CodecVideoAVC, made(avcSPS, strings.Repeat("01", 12), "00000100000"), "SPS 31", parameterSetPlace{}, ""},
		{"H.264, an SPS past the last one", CodecVideoAVC, made(avcSPS, strings.Repeat("01", 12), "00000100001"), "", parameterSetPlace{}, "an id out of range"},
		{"H.264, a PPS", CodecVideoAVC, made(avcPPS, "000000010000000", "011"), "PPS 127", parameterSetPlace{spsKind, 2}, ""},
		{"H.264, too many zeros", CodecVideoAVC, slices.Concat(avcPPS, bytes.Repeat([]byte{0, 0, 3}, 5), []byte{1}), "", parameterSetPlace{}, "an id out of range"},
		{"H.264, a slice", CodecVideoAVC, []byte{0x65, 0x88}, "", parameterSetPlace{}, "not a parameter set"},
	} {
		set, err := readParameterSet(tc.codec, tc.nal)
		if tc.refusal != "" {
			if err == nil || err.Error() != tc.refusal {
				t.Errorf("%s: want %q, got %s, %v", tc.name, tc.refusal, set, err)
			}
			continue
		}
		if err != nil || set.String() != tc.set || set.refersTo != tc.refersTo {
			t.Errorf("%s: want %s referring to %v, got %s referring to %v, %v", tc.name, tc.set, tc.refersTo, set, set.refersTo, err)
		}
	}
}

// TestInEveryKeyframeFiltered: a list of the filtered keyframes shorter than ffprobe's, as ffmpeg writes
// when its filter fails on one, is an error, the sizes of one list being read against the other
// otherwise.
func TestInEveryKeyframeFiltered(t *testing.T) {
	dir := t.TempDir()
	clip, list := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "list")
	if _, err := exec.LookPath(FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", FFMPEGBinary, err)
	}
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=24:duration=0.1",
		"-c:v", "ffv1", "-g", "1", clip).CombinedOutput(); err != nil {
		t.Fatalf("failed to encode the clip: %s\n%s", err, output)
	}
	if err := os.WriteFile(list, []byte("#tb 0: 1/1000\n0, 0, 0, 42, 100, 0b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	useFakeFFmpeg(t, fakeFFmpegOutput, list)
	fault, err := CodecHeaders{codec: CodecVideoAVC, lengthSize: 4}.InEveryKeyframe(t.Context(), CodecHeadersConfig{Path: clip})
	if want := "1 once filtered"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("want an error ending with %q, got %v, %v", want, fault, err)
	}
}

// TestKeyframeSizes reads ffprobe's packet list on literal lines: the keyframes alone, those an MP4
// edit list hides and a packet holding side data (a comma more) included, one without a timestamp
// too; a line of other fields or of no size refused.
func TestKeyframeSizes(t *testing.T) {
	times, sizes, err := keyframeSizes([]byte("-0.041667,500,KD_\n0.000000,12,__\nN/A,600,K__,\n\n1.000000,700,K__\n"))
	if err != nil || !slices.Equal(times, []string{"-0.041667", "N/A", "1.000000"}) || !slices.Equal(sizes, []int{500, 600, 700}) {
		t.Errorf("want the three keyframes, got %v, %v, %v", times, sizes, err)
	}
	for _, list := range []string{"0.000000,K__\n", "0.000000,N/A,K__\n"} {
		if _, _, err := keyframeSizes([]byte(list)); err == nil {
			t.Errorf("%q: want an error", list)
		}
	}
}

// TestH264WithoutChromaHeaders reads the chroma format on literal headers: the record of a container and
// the units of a stream, a High sequence parameter set of libx264's without chroma and one in 4:2:0, a
// Main one, which states none, two sets of which one alone is without chroma. Headers holding no
// sequence parameter set, or one cut short, are an error.
func TestH264WithoutChromaHeaders(t *testing.T) {
	var (
		gray, yuv = unhex(t, "6764001ef3650280bfe27016c80000030008000003018078b16cb0"), unhex(t, "6764001eacd940a02ff97011000003000100000300300f162d96")
		main      = unhex(t, "674d401eeca0a02ff97011000003000100000300300f162d96")
		pps       = unhex(t, "68eae1b2c8b0")
		start     = []byte{0, 0, 0, 1}
	)
	for _, tc := range []struct {
		name          string
		extradata     []byte
		without, fail bool
	}{
		{"a record without chroma", avcC(4, gray, pps, 0xfc, 0xf8, 0xf8, 0), true, false},
		{"a record in 4:2:0", avcC(4, yuv, pps, 0xfd, 0xf8, 0xf8, 0), false, false},
		{"a record of the Main profile", avcC(4, main, pps), false, false},
		{"units without chroma", slices.Concat(start, gray, start, pps), true, false},
		{"units in 4:2:0", slices.Concat(start, yuv, start, pps), false, false},
		{"units of both", slices.Concat(start, yuv, start, gray, start, pps), true, false},
		{"no sequence parameter set", slices.Concat(start, pps), false, true},
		{"a set cut short", avcC(4, gray[:4], pps), false, true},
		{"no headers", nil, false, true},
	} {
		without, err := newCodecHeaders(CodecVideoAVC, tc.extradata).h264WithoutChroma()
		if without != tc.without || (err != nil) != tc.fail {
			t.Errorf("%s: want %t (an error: %t), got %t and %v", tc.name, tc.without, tc.fail, without, err)
		}
	}
}

// TestH264VAAPIProfile reads, on literal headers, the profiles ffmpeg hands to VA-API: Main, High and the
// Constrained Baseline, the last told from Baseline by a constraint flag. Refused: Baseline without it, High 10,
// High 4:2:2, High 4:4:4 Predictive, a stream whose second set alone is of another profile, and headers holding
// no sequence parameter set.
func TestH264VAAPIProfile(t *testing.T) {
	set := func(profile, constraints string) []byte {
		return unhex(t, "67"+profile+constraints+"1eacd940a02ff97011000003000100000300300f162d96")
	}
	start, pps := []byte{0, 0, 0, 1}, unhex(t, "68eae1b2c8b0")
	for _, tc := range []struct {
		name      string
		extradata []byte
		want      bool
	}{
		{"High", slices.Concat(start, set("64", "00"), start, pps), true},
		{"Main", slices.Concat(start, set("4d", "40"), start, pps), true},
		{"Constrained Baseline", slices.Concat(start, set("42", "c0"), start, pps), true},
		{"Baseline", slices.Concat(start, set("42", "00"), start, pps), false},
		{"High 10", slices.Concat(start, set("6e", "00"), start, pps), false},
		{"High 4:2:2", slices.Concat(start, set("7a", "00"), start, pps), false},
		{"High 4:4:4 Predictive", slices.Concat(start, set("f4", "00"), start, pps), false},
		{"High in a record", avcC(4, set("64", "00"), pps, 0xfd, 0xf8, 0xf8, 0), true},
		{"High 10 in a record", avcC(4, set("6e", "00"), pps, 0xfd, 0xfa, 0xfa, 0), false},
		{"High then High 10", slices.Concat(start, set("64", "00"), start, set("6e", "00"), start, pps), false},
		{"no sequence parameter set", slices.Concat(start, pps), false},
		{"no headers", nil, false},
	} {
		if got := newCodecHeaders(CodecVideoAVC, tc.extradata).h264VAAPIProfile(); got != tc.want {
			t.Errorf("%s: want %t, got %t", tc.name, tc.want, got)
		}
	}
}

// h264Set writes a sequence parameter set of High, or of High 4:4:4 Predictive where chroma is 3, cut after the size of
// its pictures and frame_mbs_only_flag (frames). matrices are the scaling matrices it states, each the codes it holds,
// nil for one it does not give, and countType its type of picture order count.
func h264Set(chroma uint, matrices [][]int, countType, columns, rows uint, frames bool) []byte {
	var written []byte // one bit each
	flag := func(set bool) {
		written = append(written, 0)
		if set {
			written[len(written)-1] = 1
		}
	}
	code := func(value uint) { // ue(v)
		length := bits.Len(value + 1)
		for range length - 1 {
			flag(false)
		}
		for i := length - 1; i >= 0; i-- {
			flag((value+1)>>i&1 == 1)
		}
	}
	signed := func(value int) { // se(v)
		if value > 0 {
			code(uint(2*value - 1))
		} else {
			code(uint(-2 * value))
		}
	}
	code(0) // the id
	code(chroma)
	if chroma == 3 {
		flag(false)
	}
	code(0) // 8 bits of luma
	code(0) // and of chroma
	flag(false)
	flag(matrices != nil)
	for _, matrix := range matrices {
		flag(matrix != nil)
		for _, difference := range matrix {
			signed(difference)
		}
	}
	code(3)
	code(countType)
	switch countType {
	case 0:
		code(4)
	case 1:
		flag(true)
		signed(-70000)
		signed(3)
		code(2)
		signed(1)
		signed(-2)
	}
	code(4)
	flag(false)
	code(columns - 1)
	code(rows - 1)
	flag(frames)
	profile := byte(100)
	if chroma == 3 {
		profile = 244
	}
	set := []byte{0x67, profile, 0, 51}
	for len(written)%8 != 0 {
		flag(false)
	}
	for i := 0; i < len(written); i += 8 {
		var value byte
		for _, bit := range written[i : i+8] {
			value = value<<1 | bit
		}
		// no start code nor its prefix within a set (the emulation prevention)
		if last := len(set); value <= 3 && set[last-1] == 0 && set[last-2] == 0 {
			set = append(set, 3)
		}
		set = append(set, value)
	}
	return set
}

// TestH264VAAPISize reads the size the pictures are coded at in the sequence parameter sets of libx264, in whole
// macroblocks and before the crop, the rows counted twice where a field can be coded apart; and in sets holding what
// libx264 does not write: scaling matrices, whole or cut by a zero, 8 of them or the 12 of 4:4:4, and the
// three types of picture order count. Given to VA-API: both sides up to 4096, and no more pixels than 4096x2304,
// whichever way it is turned. Not given: one macroblock more, either way, a second set that is larger, and headers that
// do not tell, which are an error.
func TestH264VAAPISize(t *testing.T) {
	list := func(length int, first ...int) []int { return append(first, make([]int, length-len(first))...) }
	matrices := func(count int) (lists [][]int) {
		for i := range count {
			switch {
			case i == 1:
				lists = append(lists, nil) // not given
			case i == 2:
				lists = append(lists, []int{-8}) // the default one
			case i == 3:
				lists = append(lists, []int{-2, 5, 120, 4, 121}) // 6, 11, 131, 135, then 0: the last one to its end
			case i < 6:
				lists = append(lists, list(16, 4, -3, 100, 100, 100)) // past 255
			default:
				lists = append(lists, list(64, -7, 1, 1))
			}
		}
		return
	}
	start, pps := []byte{0, 0, 0, 1}, unhex(t, "68eae1b2c8b0")
	for _, tc := range []struct {
		name          string
		set           []byte
		width, height int
		taken         bool
	}{
		{"libx264, 1920x1080", unhex(t, "6742c028da01e0089f97011000000300100000030300f1832a"), 1920, 1088, true},
		{"libx264, interlaced 1920x1080", unhex(t, "674d4028f403c0227ef011000003000100000300301f162ea0"), 1920, 1088, true},
		{"libx264, 4096x2304", unhex(t, "6742c033da004000486c0440000003004000000c03c60ca8"), 4096, 2304, true},
		{"libx264, 3072x3072", unhex(t, "6742c033da00c00181b011000003000100000300300f1832a0"), 3072, 3072, true},
		{"libx264, 4096x2320", unhex(t, "6742c03cda00400048ec0440000003004000000c03c2010a80"), 4096, 2320, false},
		{"libx264, 4096x4096", unhex(t, "6742c03cda004000201b011000000300100000030300f08042a0"), 4096, 4096, false},
		{"libx264, 4090x4082", unhex(t, "6742c03cda004000201e488c0440000003004000000c03c2010a80"), 4096, 4096, false},
		{"libx264, 4112x2160", unhex(t, "6742c033da00404043ec0440000003004000000c03c60ca8"), 4112, 2160, false},
		{"libx264, 2160x4112", unhex(t, "6742c033da00870080ec0440000003004000000c03c60ca8"), 2160, 4112, false},
		{"scaling matrices", h264Set(1, matrices(8), 0, 120, 68, true), 1920, 1088, true},
		{"scaling matrices of 4:4:4", h264Set(3, matrices(12), 2, 120, 68, true), 1920, 1088, true},
		{"picture order counts of type 1", h264Set(1, nil, 1, 120, 68, true), 1920, 1088, true},
		{"fields of 4096x2304", h264Set(1, nil, 0, 256, 72, false), 4096, 2304, true},
		{"fields of 4096x2336", h264Set(1, nil, 0, 256, 73, false), 4096, 2336, false},
		{"2304x4096", h264Set(1, nil, 0, 144, 256, true), 2304, 4096, true},
		{"narrow and too high", h264Set(1, nil, 0, 4, 257, true), 64, 4112, false},
		{"wide and too low", h264Set(1, nil, 0, 257, 4, true), 4112, 64, false},
	} {
		if width, height, err := h264CodedSize(tc.set); err != nil || width != tc.width || height != tc.height {
			t.Errorf("%s: want %dx%d, got %dx%d and %v", tc.name, tc.width, tc.height, width, height, err)
		}
		for container, extradata := range map[string][]byte{"units": slices.Concat(start, tc.set, start, pps), "a record": avcC(4, tc.set, pps)} {
			if taken, err := newCodecHeaders(CodecVideoAVC, extradata).h264VAAPISize(); err != nil || taken != tc.taken {
				t.Errorf("%s in %s: want %t, got %t and %v", tc.name, container, tc.taken, taken, err)
			}
		}
	}
	small, large := h264Set(1, nil, 0, 120, 68, true), h264Set(1, nil, 0, 256, 256, true)
	if taken, err := newCodecHeaders(CodecVideoAVC, slices.Concat(start, small, start, large, start, pps)).h264VAAPISize(); err != nil || taken {
		t.Errorf("a second set larger: want false, got %t and %v", taken, err)
	}
	for name, extradata := range map[string][]byte{
		"no headers":                nil,
		"no sequence parameter set": slices.Concat(start, pps),
		"a set cut before the size": slices.Concat(start, small[:6], start, pps),
		"a set cut in a matrix":     slices.Concat(start, h264Set(1, matrices(8), 0, 120, 68, true)[:20], start, pps),
		"a set of its type alone":   slices.Concat(start, small[:1], start, pps),
	} {
		if taken, err := newCodecHeaders(CodecVideoAVC, extradata).h264VAAPISize(); err == nil || taken {
			t.Errorf("%s: want an error, got %t and %v", name, taken, err)
		}
	}
}

// TestAV1FilmGrain reads, on literal headers, whether an AV1 stream declares a film grain: those libsvtav1 (film-grain=20)
// and libaom-av1 (a denoise level of 30) write with one and without, and av1_nvenc's, in the record of a container and as
// the units ffprobe takes from an IVF file. The bit read is the last one before those that end the header, which can
// fall in the byte before and be followed by zeros. Headers that hold no sequence header, or one that does not end, are
// an error.
func TestAV1FilmGrain(t *testing.T) {
	for _, tc := range []struct {
		name, extradata string
		want, fail      bool
	}{
		{"libsvtav1 with grain", "81050c000a0c0200002d6a67fd9e017c0060", true, false},
		{"libsvtav1 without", "81050c000a0c0200002d6a67fd9e017c0020", false, false},
		{"libsvtav1 with grain, 10 bits", "81054c000a0c0200002d6a67fd9e017c2060", true, false},
		{"libaom-av1 with grain", "81050c000a0b0000002d4cffb3ccaf900c", true, false},
		{"libaom-av1 without", "81050c000a0b0000002d4cffb3ccaf9004", false, false},
		{"av1_nvenc", "81050c000a0b0000002d4cffb3c0219804", false, false},
		{"libsvtav1 with grain in IVF", "0a0c0200002d6a67fd9e357cc060", true, false},
		{"libsvtav1 without in IVF", "0a0c0200002d6a67fd9e357cc020", false, false},
		{"after a temporal delimiter", "12000a0c0200002d6a67fd9e357cc060", true, false},
		{"the end in a byte of its own, with grain", "0a0c0200002d6a67fd9e357cc180", true, false},
		{"the end in a byte of its own, without", "0a0c0200002d6a67fd9e357cc080", false, false},
		{"zeros after the end, with grain", "0a0d0200002d6a67fd9e357cc06000", true, false},
		{"zeros after the end, without", "0a0d0200002d6a67fd9e357cc02000", false, false},
		{"no headers", "", false, true},
		{"a record without units", "81050c00", false, true},
		{"no sequence header", "1200", false, true},
		{"an empty one", "0a00", false, true},
		{"one of zeros", "0a020000", false, true},
		{"one of its end alone", "0a0180", false, true},
		{"one cut short", "0a0c0200002d6a67", false, true},
	} {
		if got, err := newCodecHeaders(CodecVideoAV1, unhex(t, tc.extradata)).av1FilmGrain(); got != tc.want || (err != nil) != tc.fail {
			t.Errorf("%s: want %t (an error: %t), got %t and %v", tc.name, tc.want, tc.fail, got, err)
		}
	}
}
