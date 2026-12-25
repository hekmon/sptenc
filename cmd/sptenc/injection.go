package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/hekmon/sptenc/ffmpeg"
)

// sameInjection fails when the raw HEVC stream a carrier wrote (output) holds anything but the
// stream it was given (input) with what the carrier adds: read NAL unit by NAL unit, every unit of
// input that the carrier does not add (see dynamicMetadataCarrier.adds) must be in output, in its
// order and of the same bytes, and output may hold no other unit but those the carrier adds. See
// carryDynamicMetadata, which runs it on each injection before the next carrier is given its output.
//
// # WHY EACH INJECTION AGAINST ITS OWN INPUT
//
// The check of the intermediate against the encodes (sameAccessUnits) sees the stream once every
// carrier has written into it: an injection that changed a byte outside its own units (an
// hdr10plus_tool standing in that changed one byte of a slice, or of libx265's options SEI) failed
// that check, a step the carriers share, and Dolby Vision was dropped with HDR10+ although
// dovi_tool's injection was sound. Compared with its own input, the injection at fault is known
// before the next carrier runs, and drops itself alone, the next carrier given the stream it was
// given.
//
// # WHY THE UNITS IN ONE SEQUENCE
//
// A raw stream has no packets to pair: the units of both streams are compared in their order, the
// access units being told apart by the check of the intermediate, which reads them from the
// container (sameAccessUnits). A unit is its bytes between two start codes, without the zero bytes
// that end it (a start code of four bytes, trailing_zero_8bits), which tools write as they like.
func sameInjection(ctx context.Context, input, output string, c dynamicMetadataCarrier) error {
	in, err := os.Open(input)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Open(output)
	if err != nil {
		return err
	}
	defer out.Close()
	return compareInjection(ctx, in, out, c.adds)
}

// compareInjection compares the raw HEVC stream a carrier wrote (out) with the one it was given
// (in), the units for which adds is true left out of both: see sameInjection.
func compareInjection(ctx context.Context, in, out io.Reader, adds func(ffmpeg.NALUnit) bool) error {
	given, written := newAnnexBUnits(in), newAnnexBUnits(out)
	next := func(units *annexBUnits) (ffmpeg.NALUnit, bool, error) {
		for {
			unit, ok, err := units.next()
			if err != nil || !ok || !adds(unit) {
				return unit, ok, err
			}
		}
	}
	describe := func(unit ffmpeg.NALUnit) string {
		return fmt.Sprintf("a NAL unit of type %d and %d bytes", unit.Type, unit.Size)
	}
	for n := 1; ; n++ {
		if n%4096 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		want, wantOK, err := next(given)
		if err != nil {
			return fmt.Errorf("the stream it was given: %w", err)
		}
		got, gotOK, err := next(written)
		if err != nil {
			return fmt.Errorf("the stream it wrote: %w", err)
		}
		switch {
		case !wantOK && !gotOK:
			return nil
		case !gotOK:
			return fmt.Errorf("the stream it wrote ends before NAL unit %d of the stream it was given, %s", n, describe(want))
		case !wantOK:
			return fmt.Errorf("the stream it wrote holds, after every NAL unit of the stream it was given, %s it does not add", describe(got))
		case got.Type != want.Type || got.Size != want.Size:
			return fmt.Errorf("NAL unit %d of the stream it was given, %s, is %s in the stream it wrote", n, describe(want), describe(got))
		case !got.SameBytes(want):
			return fmt.Errorf("NAL unit %d of the stream it was given, %s, holds other bytes in the stream it wrote", n, describe(want))
		}
	}
}

// maxNALUnit bounds the size of a NAL unit annexBUnits reads: a slice of a 2160p keyframe takes a
// few MB.
const maxNALUnit = 256 << 20

// annexBUnits reads the NAL units of a raw HEVC stream as they come, one held at a time.
type annexBUnits struct {
	scanner *bufio.Scanner
}

// newAnnexBUnits reads the NAL units of r: see annexBUnits.
func newAnnexBUnits(r io.Reader) *annexBUnits {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), maxNALUnit)
	scanner.Split(splitAnnexB)
	return &annexBUnits{scanner: scanner}
}

// next gives the next NAL unit of the stream, ok false at its end.
func (u *annexBUnits) next() (unit ffmpeg.NALUnit, ok bool, err error) {
	if !u.scanner.Scan() {
		if err = u.scanner.Err(); errors.Is(err, bufio.ErrTooLong) {
			err = fmt.Errorf("a NAL unit longer than %d bytes", maxNALUnit)
		}
		return unit, false, err
	}
	nal := u.scanner.Bytes()
	if len(nal) < 2 {
		return unit, false, fmt.Errorf("a NAL unit of %s", countNoun(len(nal), "byte", "bytes"))
	}
	return ffmpeg.NewNALUnit(nal), true, nil
}

// errBeforeStartCode is the error of a raw stream holding other bytes than zeros before its first
// start code.
var errBeforeStartCode = errors.New("bytes other than zeros before the first start code")

// splitAnnexB is the split function of bufio.Scanner cutting a raw HEVC stream into its NAL units:
// each token the bytes after a start code (00 00 01) up to the next one or the end of the stream,
// without the zero bytes that end it.
func splitAnnexB(data []byte, atEOF bool) (advance int, token []byte, err error) {
	startCode := []byte{0, 0, 1}
	start := bytes.Index(data, startCode)
	if start < 0 {
		if len(bytes.Trim(data, "\x00")) > 0 {
			return 0, nil, errBeforeStartCode
		}
		if atEOF {
			return len(data), nil, nil
		}
		return max(0, len(data)-2), nil, nil // a start code may start in the last two bytes
	}
	if len(bytes.Trim(data[:start], "\x00")) > 0 {
		return 0, nil, errBeforeStartCode
	}
	begin := start + len(startCode)
	end := bytes.Index(data[begin:], startCode)
	if end < 0 {
		if !atEOF {
			return start, nil, nil // the whole unit is not read yet
		}
		return len(data), bytes.TrimRight(data[begin:], "\x00"), nil
	}
	return begin + end, bytes.TrimRight(data[begin:begin+end], "\x00"), nil
}
