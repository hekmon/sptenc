package ffmpeg

import (
	"bytes"
	"context"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestParseHexDump reads hexadecimal dumps as ffprobe's -show_data prints them, a full line of 16
// bytes and a last one of 3, whose characters hold what reads as hexadecimal digits, and refuses a
// line without its offset, an offset that is not the count of the bytes read, and digits that are
// not hexadecimal.
func TestParseHexDump(t *testing.T) {
	dump := "\n00000000: 0102 2000 0000 9000 0000 0000 3cf0 00fc  .. .........<...\n" +
		"00000010: 6162 63" + strings.Repeat(" ", 41-7) + "abc\n" // 2 digits a byte, a space every 2 bytes, padded to 41
	data, err := parseHexDump(dump)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{1, 2, 0x20, 0, 0, 0, 0x90, 0, 0, 0, 0, 0, 0x3c, 0xf0, 0, 0xfc, 'a', 'b', 'c'}
	if !bytes.Equal(data, want) {
		t.Errorf("want % x, got % x", want, data)
	}
	for _, tc := range []struct{ name, dump, refusal string }{
		{"no offset", "0102 2000\n", "unexpected line"},
		{"an offset", "00000010: 0102" + strings.Repeat(" ", 41-4) + "..\n", "at offset 00000010 where 0 bytes"},
		{"digits", "00000000: 01zz" + strings.Repeat(" ", 41-4) + "..\n", "unexpected line"},
	} {
		if _, err := parseHexDump(tc.dump); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// hvcC makes an HEVC decoder configuration record of NAL units of 4-byte lengths (lengthSize given
// as lengthSizeMinusOne + 1), one array per unit.
func hvcC(lengthSize int, units ...[]byte) []byte {
	record := make([]byte, 23)
	record[0] = 1
	record[21] = 0xfc | byte(lengthSize-1)
	record[22] = byte(len(units))
	for _, unit := range units {
		record = append(record, 0x80|(unit[0]>>1)&0x3f, 0, 1, byte(len(unit)>>8), byte(len(unit)))
		record = append(record, unit...)
	}
	return record
}

// TestParseHEVCDecoderConfiguration reads the size of the NAL unit lengths and the units of a
// record, and refuses another version, lengths of 3 bytes and records cut short.
func TestParseHEVCDecoderConfiguration(t *testing.T) {
	vps, sei := []byte{32 << 1, 1, 0xaa}, []byte{39 << 1, 1, 5, 2, 0xbb, 0xcc}
	lengthSize, units, err := parseHEVCDecoderConfiguration(hvcC(4, vps, sei))
	if err != nil {
		t.Fatal(err)
	}
	if want := []NALUnit{NewNALUnit(vps), NewNALUnit(sei)}; lengthSize != 4 || !slices.EqualFunc(units, want, NALUnit.SameBytes) ||
		units[1].Type != 39 || !bytes.Equal(units[1].Head, sei) {
		t.Errorf("want 4 and %+v, got %d and %+v", want, lengthSize, units)
	}
	if lengthSize, _, err = parseHEVCDecoderConfiguration(hvcC(2, vps)); err != nil || lengthSize != 2 {
		t.Errorf("lengths of 2 bytes: want 2, got %d, %v", lengthSize, err)
	}
	version := hvcC(4, vps)
	version[0] = 0
	for _, tc := range []struct {
		name    string
		record  []byte
		refusal string
	}{
		{"version", version, "not an HEVC decoder configuration record"},
		{"short", hvcC(4)[:22], "not an HEVC decoder configuration record"},
		{"3 bytes", hvcC(3, vps), "lengths of 3 bytes"},
		{"array", hvcC(4, vps)[:24], "array of NAL units cut short"},
		{"unit", hvcC(4, vps)[:29], "a NAL unit of 3 bytes where 1 are left"},
	} {
		if _, _, err := parseHEVCDecoderConfiguration(tc.record); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// TestLengthPrefixedNALUnits cuts packets into their units at lengths of 4 and 2 bytes, and refuses
// a length running past the packet, a length cut short and a unit without its header.
func TestLengthPrefixedNALUnits(t *testing.T) {
	a, b := []byte{1 << 1, 1, 0xaa, 0xbb}, []byte{62 << 1, 1, 7}
	units, err := lengthPrefixedNALUnits(slices.Concat([]byte{0, 0, 0, 4}, a, []byte{0, 0, 0, 3}, b), 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 || !units[0].SameBytes(NewNALUnit(a)) || units[1].Type != 62 || units[1].Size != 3 {
		t.Errorf("want two units of types 1 and 62, got %+v", units)
	}
	if units, err = lengthPrefixedNALUnits(slices.Concat([]byte{0, 3}, b), 2); err != nil || len(units) != 1 || units[0].Type != 62 {
		t.Errorf("lengths of 2 bytes: want one unit of type 62, got %+v, %v", units, err)
	}
	for _, tc := range []struct {
		name    string
		packet  []byte
		refusal string
	}{
		{"past the packet", slices.Concat([]byte{0, 0, 0, 5}, a), "a NAL unit of 5 bytes where 4 are left"},
		{"length", []byte{0, 0}, "2 bytes left where a NAL unit length takes 4"},
		{"header", []byte{0, 0, 0, 1, 2}, "a NAL unit of 1 bytes"},
	} {
		if _, err := lengthPrefixedNALUnits(tc.packet, 4); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
	// what ffmpeg writes past the packets listed, and fewer bytes than listed
	stream := slices.Concat([]byte{0, 0, 0, 3}, b)
	if err := readAccessUnits(bytes.NewReader(slices.Concat(stream, []byte{9})), []int{7}, 4, make([]AccessUnit, 1)); err == nil ||
		!strings.Contains(err.Error(), "1 bytes more") {
		t.Errorf("a byte more: want it refused, got %v", err)
	}
	if err := readAccessUnits(bytes.NewReader(stream), []int{7, 7}, 4, make([]AccessUnit, 2)); err == nil ||
		!strings.Contains(err.Error(), "packet 2 of 2") {
		t.Errorf("a packet less: want it refused, got %v", err)
	}
}

// TestVideoNALUnits reads the file of 24 frames carrying dovi_tool's RPUs and the same stream
// without them, both muxed by mkvmerge: the same time base and decoder configuration, the same
// packets in decode order with the same timestamps and keyframe flags, each unit of the stream
// without RPUs found in the same order in the other, which holds one access unit delimiter and one
// RPU more in every packet. The units' sizes and lengths add up
// to the sizes ffprobe lists. A cancelled context returns its error.
func TestVideoNALUnits(t *testing.T) {
	ctx := context.Background()
	dv, base, rpus := dvTestClip(t, ctx, t.TempDir())
	read := func(path string) NALUnitsStream {
		t.Helper()
		stream, err := VideoNALUnits(ctx, VideoNALUnitsConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		return stream
	}
	withRPUs, without := read(dv), read(base)
	if len(without.AccessUnits) != len(rpus) || without.TimeBase != "1/1000" || withRPUs.TimeBase != without.TimeBase {
		t.Fatalf("want %d access units at 1/1000, got %d at %s and %s", len(rpus), len(without.AccessUnits), without.TimeBase, withRPUs.TimeBase)
	}
	if len(without.Configuration) < 3 || !slices.EqualFunc(withRPUs.Configuration, without.Configuration, NALUnit.SameBytes) {
		t.Errorf("want the same decoder configuration, its parameter sets at least, got %+v and %+v", withRPUs.Configuration, without.Configuration)
	}
	sizes, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "packet=size",
		"-of", "csv=p=0", base).Output()
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Fields(string(sizes)) {
		size, _ := strconv.Atoi(strings.TrimRight(line, ","))
		total := 0
		for _, unit := range without.AccessUnits[i].Units {
			total += 4 + unit.Size
		}
		if total != size {
			t.Errorf("packet %d: want its units to make its %d bytes, got %d", i+1, size, total)
		}
	}
	for i := range without.AccessUnits {
		w, g := without.AccessUnits[i], withRPUs.AccessUnits[i]
		if w.PTS != g.PTS || w.DTS != g.DTS || w.Keyframe != g.Keyframe {
			t.Errorf("packet %d: want the same timestamps and flag, got %+v and %+v", i+1, g, w)
		}
		var rest []NALUnit
		delimiters, rpus := 0, 0
		for _, unit := range g.Units {
			switch unit.Type {
			case 35:
				delimiters++
			case 62:
				rpus++
			default:
				rest = append(rest, unit)
			}
		}
		if delimiters != 1 || rpus != 1 || !slices.EqualFunc(rest, w.Units, NALUnit.SameBytes) {
			t.Errorf("packet %d: want the units without RPUs and one delimiter and one RPU more, got %+v and %+v", i+1, g.Units, w.Units)
			continue
		}
	}
	if !without.AccessUnits[0].Keyframe || without.AccessUnits[1].Keyframe {
		t.Errorf("want the first packet a keyframe and the second not, got %+v", without.AccessUnits[:2])
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := VideoNALUnits(cancelled, VideoNALUnitsConfig{Path: dv}); err == nil {
		t.Errorf("a cancelled context: want an error, got none")
	}
}
