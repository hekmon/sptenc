package ffmpeg

import (
	"slices"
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
	if want := []NALUnit{NewNALUnit(sps), NewNALUnit(pps)}; lengthSize != 4 || !slices.EqualFunc(sets, want, NALUnit.SameBytes) {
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

// TestCodecHeadersCarriedBy tells, on literal packets, whether a keyframe gives the decoder its
// file's own parameter sets: an HEVC packet holding every one of them, an H.264 one holding them or
// starting an IDR picture, which the concat demuxer writes them before.
func TestCodecHeadersCarriedBy(t *testing.T) {
	var (
		vps, sps, pps  = []byte{32 << 1, 1, 1}, []byte{33 << 1, 1, 2}, []byte{34 << 1, 1, 3}
		idr            = []byte{19 << 1, 1, 9, 9}
		hevc           = newCodecHeaders(CodecVideoHEVC, hvcC(4, vps, sps, pps, []byte{39 << 1, 1, 5}))
		avcSPS, avcPPS = []byte{0x67, 1, 2}, []byte{0x68, 3}
		avc            = newCodecHeaders(CodecVideoAVC, avcC(4, avcSPS, avcPPS))
	)
	for _, tc := range []struct {
		name    string
		headers CodecHeaders
		packet  []byte
		want    bool
	}{
		{"HEVC, every set", hevc, prefixed(vps, sps, pps, idr), true},
		{"HEVC, an IDR picture alone", hevc, prefixed(idr), false},
		{"HEVC, another PPS", hevc, prefixed(vps, sps, []byte{34 << 1, 1, 4}, idr), false},
		{"HEVC, a packet cut short", hevc, prefixed(vps, sps, pps, idr)[:20], false},
		{"HEVC, no packet", hevc, nil, false},
		{"H.264, an IDR picture", avc, prefixed([]byte{0x06, 5}, []byte{0x65, 9}), true},
		{"H.264, another keyframe", avc, prefixed([]byte{0x06, 5}, []byte{0x41, 9}), false},
		{"H.264, another keyframe and every set", avc, prefixed(avcSPS, avcPPS, []byte{0x41, 9}), true},
		{"FFV1", newCodecHeaders("ffv1", []byte{1}), prefixed([]byte{1, 2}), false},
	} {
		if got := tc.headers.carriedBy(tc.packet); got != tc.want {
			t.Errorf("%s: want %t, got %t", tc.name, tc.want, got)
		}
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
