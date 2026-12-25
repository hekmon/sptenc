package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestCompareInjection compares literal raw streams, a carrier adding the units of type 62: the
// stream given with an RPU after each slice, written with start codes of 3 or 4 bytes and zero
// bytes after a unit, or read a byte at a time, is accepted, and so is an RPU in place of one the
// stream given holds; a byte of a unit changed, a unit missing, moved, added that the carrier does
// not add or added at the end, and a stream cut short are refused, each naming the unit; bytes other
// than zeros before the first start code, and a unit of 1 byte, are refused, and a cancelled context
// returns its error.
func TestCompareInjection(t *testing.T) {
	var (
		vps    = []byte{32 << 1, 1, 0x0c, 0x01}
		sei    = []byte{39 << 1, 1, 5, 3, 'x', '2', '6', 0x80}
		slice1 = []byte{1 << 1, 1, 0xa1, 0x80}
		slice2 = []byte{1 << 1, 1, 0xa2, 0x80}
		rpu    = []byte{62 << 1, 1, 0x19, 0x80}
		rpu2   = []byte{62 << 1, 1, 0x19, 0x81}
	)
	stream := func(units ...[]byte) []byte {
		var b []byte
		for _, unit := range units {
			b = append(append(b, 0, 0, 0, 1), unit...)
		}
		return b
	}
	adds := func(unit ffmpeg.NALUnit) bool { return unit.Type == 62 }
	given := stream(vps, sei, slice1, slice2)
	withRPU := stream(vps, sei, slice1, rpu2, slice2)
	changed := bytes.Clone(sei)
	changed[4] = 'X'
	threeBytes := append(append(append([]byte{0, 0, 1}, vps...), append([]byte{0, 0, 1}, sei...)...), append([]byte{0, 0, 1}, slice1...)...)
	threeBytes = append(append(threeBytes, 0, 0, 0, 0, 0, 1), rpu...)
	threeBytes = append(append(threeBytes, 0, 0, 1), slice2...)
	threeBytes = append(append(threeBytes, 0, 0, 1), rpu...)
	for _, tc := range []struct {
		name          string
		given, output []byte
		oneByte       bool
		refusal       string
	}{
		{"RPUs added", given, stream(vps, sei, slice1, rpu, slice2, rpu), false, ""},
		{"start codes and zeros", given, threeBytes, false, ""},
		{"a byte at a time", given, stream(vps, sei, slice1, rpu, slice2, rpu), true, ""},
		{"an RPU replaced", withRPU, stream(vps, sei, slice1, rpu, slice2, rpu), false, ""},
		{"a byte changed", given, stream(vps, changed, slice1, rpu, slice2, rpu), false,
			"NAL unit 2 of the stream it was given, a NAL unit of type 39 and 8 bytes, holds other bytes in the stream it wrote"},
		{"a unit missing", given, stream(vps, slice1, rpu, slice2, rpu), false,
			"NAL unit 2 of the stream it was given, a NAL unit of type 39 and 8 bytes, is a NAL unit of type 1 and 4 bytes in the stream it wrote"},
		{"units moved", given, stream(vps, sei, slice2, rpu, slice1, rpu), false,
			"NAL unit 3 of the stream it was given, a NAL unit of type 1 and 4 bytes, holds other bytes in the stream it wrote"},
		{"a unit it does not add", given, stream(vps, sei, sei, slice1, rpu, slice2, rpu), false,
			"NAL unit 3 of the stream it was given, a NAL unit of type 1 and 4 bytes, is a NAL unit of type 39 and 8 bytes in the stream it wrote"},
		{"a unit at the end", given, stream(vps, sei, slice1, rpu, slice2, rpu, slice2), false,
			"the stream it wrote holds, after every NAL unit of the stream it was given, a NAL unit of type 1 and 4 bytes it does not add"},
		{"cut short", given, stream(vps, sei, slice1, rpu), false,
			"the stream it wrote ends before NAL unit 4 of the stream it was given, a NAL unit of type 1 and 4 bytes"},
		{"bytes before the first start code", given, append([]byte{7}, stream(vps, sei, slice1, rpu, slice2, rpu)...), false,
			"the stream it wrote: " + errBeforeStartCode.Error()},
		{"a unit of 1 byte", given, append(stream(vps, sei, slice1, rpu, slice2, rpu), 0, 0, 1, 2), false,
			"the stream it wrote: a NAL unit of 1 byte"},
	} {
		var r io.Reader = bytes.NewReader(tc.output)
		if tc.oneByte {
			r = iotest.OneByteReader(r)
		}
		err := compareInjection(context.Background(), bytes.NewReader(tc.given), r, adds)
		switch {
		case tc.refusal == "" && err != nil:
			t.Errorf("%s: want it accepted, got %v", tc.name, err)
		case tc.refusal != "" && (err == nil || err.Error() != tc.refusal):
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
	// cancelled: the context is read every 4,096 units
	long := bytes.Repeat(stream(slice1), 5000)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := compareInjection(cancelled, bytes.NewReader(long), bytes.NewReader(long), adds); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: want %v, got %v", context.Canceled, err)
	}
	if err := compareInjection(context.Background(), bytes.NewReader(long), bytes.NewReader(long), adds); err != nil {
		t.Errorf("5,000 units: want them accepted, got %v", err)
	}
	if err := compareInjection(context.Background(), strings.NewReader(""), strings.NewReader("\x00\x00"), adds); err != nil {
		t.Errorf("two empty streams: want them accepted, got %v", err)
	}
}
