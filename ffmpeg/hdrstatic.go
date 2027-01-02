package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

/*
 * The static HDR metadata of the hardware encoders, written by sptenc
 *
 * The mastering display and the content light level of an HDR10 stream are held by its keyframes: two SEI messages in
 * HEVC (payload types 137 and 144), two metadata OBUs in AV1 (AV1 specification, 5.8.3 and 5.8.4). libx265 and libsvtav1 write them
 * from the frames they are given. The hardware encoders do not, or not always:
 *   - hevc_nvenc with a lookahead writes zeros on the keyframes it encodes once the end of the stream is signalled;
 *   - av1_nvenc is asked for them and writes none;
 *   - hevc_d3d12va and hevc_videotoolbox are never handed them by ffmpeg.
 * So the functions of the hardware encoders write them in the file ffmpeg made, in place of what the encoder wrote,
 * zeros included. Where each defect is, the versions it was seen with, a command telling whether it is still there and
 * what to remove once it is not: ffmpeg/README.md, The static metadata of the hardware encoders.
 *
 * WHY EVERY HARDWARE ENCODER: hevc_vaapi writes them by itself (seen with ffmpeg 9.0.2 and its master of 2026-12), and
 * so does av1_vaapi from its code (read in 9.0.2, not run). The same units in place of theirs change nothing, and one
 * rule for all needs no list of who is right in which version.
 *
 * WHY NOT FFMPEG: no option of an encoder or of a muxer and no bitstream filter writes them (read in 9.0.2 and in the
 * master of 2026-12). WHY NOT HEVC_NVENC WITHOUT A LOOKAHEAD: it then writes them right, in files up to 11.8% larger
 * at the same quality (BENCHMARKS.md, NVENC lookahead), and the others are no better for it.
 */

// The payload types of the two SEI messages, and the metadata types of the two OBUs.
const (
	seiMasteringDisplay = 137
	seiLightLevel       = 144
	obuLightLevel       = 1
	obuMasteringDisplay = 2
)

// The types of the OBUs told apart in a temporal unit (AV1 6.2.2).
const (
	obuSequenceHeader    = 1
	obuTemporalDelimiter = 2
	obuFrameHeader       = 3
	obuMetadata          = 5
	obuFrame             = 6
)

// hdrStaticContainers are the names of the files ffmpeg writes with its Matroska muxers, the ones sptenc writes in.
var hdrStaticContainers = []string{".mkv", ".webm"}

// hdrStaticEncode is an encode whose static metadata planHDRStatic prepares.
type hdrStaticEncode struct {
	// Input is what is encoded, Video its video as ffprobe reads it, nil when it could not be read
	Input string
	Video *FFProbeBinaryStream
	// ContentLight is the light level the caller gives, nil for the one Input declares
	ContentLight *LightLevel
	Output       string
	Codec        CodecName
	// NoMastering leaves the mastering display of Input out
	NoMastering  bool
	Debug        func(msg string)
	RuntimeError func(err error)
}

// hdrStatic is what an encode is to hold: see planHDRStatic. nil where nothing is written.
type hdrStatic struct {
	hdrStaticEncode
	data HDRSideData
	// hdr is set for an input coded with the PQ or the HLG transfer, or whose transfer is not known: what can not be
	// written is then an error
	hdr bool
}

// ErrHDRStaticLeftOut is what RuntimeError is given, wrapped, when the encode of an input that is neither PQ nor HLG
// goes without a part of the static metadata this input declares. The encode is good. Every segment of a source says
// the same: a caller encoding many says it once.
//
// # THE STATIC HDR METADATA
//
// The functions of the hardware encoders write the mastering display and the content light level on
// every keyframe of the stream themselves, once ffmpeg has made the file: the encoders write zeros, or nothing. What a
// caller must know:
//   - The values are those the first frame of the input declares, for the whole encode, or ContentLight in place of its
//     light level. A PQ or an HLG input is read for them, and any other whose container declares one of the two. Of an
//     input declaring neither, the encode is left as ffmpeg made it.
//   - They are read and checked before ffmpeg starts. A PQ or an HLG input whose values can not be read or written is
//     an error then: one out of the range of its field, and in AV1 a mastering display declared in part, which HEVC
//     holds, unless NoMastering leaves it out (AV1NVEncEncodeQPConfig). So is an input ffprobe can not read at all,
//     and an Output that is not a .mkv file, or .webm in AV1, when there is something to write.
//   - For any other input the same is no error: what can not be written is left out of the stream, and RuntimeError is
//     told of it, this error in its chain.
//   - The file is written again under another name in the same directory, which takes its size once more for a moment,
//     then takes the name of Output. It has no index (Cues): a player seeks by reading it. A remux makes one.
//   - When the writing fails, the error is returned and Output removed, but for an input that is neither PQ nor HLG,
//     whose encode is kept as ffmpeg made it, RuntimeError told of it.
//
// Why the encoders do not, and why it is done so: ffmpeg/README.md, The static metadata of the hardware encoders.
var ErrHDRStaticLeftOut = errors.New("left out of the encode's stream")

// writeHDRStatic is writeHDRStaticMetadata but in the tests that read what an encoder writes by itself.
var writeHDRStatic = writeHDRStaticMetadata

// planHDRStatic reads, before an encode, the mastering display and the light level its input declares, or takes the
// light level the caller gives in place of the input's, and checks that both can be written: an encode that would end
// in a refusal is not made. write then writes them. Nothing is written for an input declaring neither, whose encode is
// left as ffmpeg makes it.
//
// # WHOSE VALUES
//
// Those of the first frame of the input, its bitstream's over its container's (see FirstFrameSideData): what ffmpeg
// hands the encoder for that frame. An input changing them on the way gets the first ones on every keyframe.
//
// # WHICH INPUTS ARE READ
//
// Those coded with the PQ or the HLG transfer, those declaring one of the two in their container, whatever their
// transfer, and those ffprobe failed on. Any other is an SDR input, which is not read again: a frame more to read on
// every encode, for an input that would declare a mastering display in its bitstream alone. Such a one gets what the
// encoder writes.
//
// # WHAT CAN NOT BE WRITTEN
//
// A value that is no number or out of its field, a mastering display declared in part in AV1, an output that is not a
// Matroska file. For a PQ or an HLG input it is an error: its display reads these values to show the pictures. Any
// other input encodes all the same: they say nothing of how its pictures are shown, and it encoded before anything
// was written there. The one of the two that can not be written is left out, the other written, and RuntimeError told
// of it (ErrHDRStaticLeftOut); left out too means that nothing the encoder wrote in its place stays.
//
// With NoMastering the mastering display is not read: whatever is wrong with it, it is no error, and no one is told.
func planHDRStatic(ctx context.Context, encode hdrStaticEncode) (static *hdrStatic, err error) {
	declares := func(kind string) bool {
		return encode.Video != nil && slices.ContainsFunc(encode.Video.SideDataList, func(entry FFProbeBinaryDataType) bool { return entry.SideDataType == kind })
	}
	plan := hdrStatic{hdrStaticEncode: encode, hdr: encode.Video == nil || isHDRStaticTransfer(encode.Video.ColorTransfer)}
	if !plan.hdr && encode.ContentLight == nil && !declares(SideDataMasteringDisplay) && !declares(SideDataLightLevel) {
		return nil, nil
	}
	if !slices.Contains(hdrStaticContainers, strings.ToLower(filepath.Ext(encode.Output))) {
		plan.hdrStaticEncode.Output = ""
	}
	fail := func(what string, why error) error {
		if plan.hdr || ctx.Err() != nil {
			return fmt.Errorf("the %s of the encode: %w", what, why)
		}
		plan.leftOut(what, why)
		return nil
	}
	const both = "mastering display and the content light level"
	frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: encode.Input, Debug: encode.Debug})
	if err != nil {
		return nil, fail(both, fmt.Errorf("failed to read those of the input: %w", err))
	}
	if encode.Video == nil {
		plan.hdr = isHDRStaticTransfer(frame.ColorTransfer)
	}
	seen := false
	for _, entry := range frame.SideDataList {
		what := map[string]string{SideDataMasteringDisplay: "mastering display", SideDataLightLevel: "content light level"}[entry.SideDataType]
		if what == "" || entry.SideDataType == SideDataLightLevel && encode.ContentLight != nil ||
			entry.SideDataType == SideDataMasteringDisplay && encode.NoMastering {
			continue
		}
		// each read alone: a value no one can read must not hide the other, nor one of another kind stop either
		read, err := ReadHDRSideData([]FFProbeBinaryDataType{entry})
		if err == nil && read.MasteringDisplay.None() && read.LightLevel == nil { // zeros
			continue
		}
		seen = true
		if err == nil {
			_, err = hdrStaticUnits(encode.Codec, read)
		}
		if err != nil {
			if err = fail(what, err); err != nil {
				return nil, err
			}
			continue
		}
		if read.LightLevel != nil {
			plan.data.LightLevel = read.LightLevel
		} else {
			plan.data.MasteringDisplay = read.MasteringDisplay
		}
	}
	if encode.ContentLight != nil {
		seen, plan.data.LightLevel = true, encode.ContentLight
	}
	if !seen {
		return nil, nil
	}
	if plan.Output == "" {
		return nil, fail(both, fmt.Errorf("%s: %w, the only container they are written in (%s)", encode.Output, errNotMatroska, strings.Join(hdrStaticContainers, ", ")))
	}
	return &plan, nil
}

// isHDRStaticTransfer tells the two transfers of HDR pictures, PQ and HLG.
func isHDRStaticTransfer(transfer string) bool {
	return transfer == "smpte2084" || transfer == "arib-std-b67"
}

// leftOut tells RuntimeError of what the encode goes without.
func (static *hdrStatic) leftOut(what string, why error) {
	if static.RuntimeError != nil {
		static.RuntimeError(fmt.Errorf("the %s of the input, which is neither PQ nor HLG, %w: %w", what, ErrHDRStaticLeftOut, why))
	}
}

// write writes in every keyframe of the encode, once ffmpeg has made it, what planHDRStatic prepared, in place of what
// the encoder wrote. On an error the encode is removed, as it may declare zeros, but that of an input that is neither
// PQ nor HLG: it is kept as ffmpeg made it, and RuntimeError told of it. A cancellation is returned for all.
func (static *hdrStatic) write(ctx context.Context) error {
	if static == nil {
		return nil
	}
	keyframes, err := writeHDRStatic(ctx, static.Output, static.Codec, static.data)
	if err != nil && !static.hdr && ctx.Err() == nil {
		static.leftOut("mastering display and the content light level", err)
		return nil
	}
	if err != nil {
		os.Remove(static.Output)
		return fmt.Errorf("the mastering display and the content light level of the encode: %w", err)
	}
	if static.Debug != nil {
		static.Debug(fmt.Sprintf("Mastering display (%s) and content light level (%s) written in %d keyframes of %s",
			static.data.MasteringDisplay, static.data.LightLevel, keyframes, static.Output))
	}
	return nil
}

// hdrStaticUnits gives the units of data in codec, none for data holding neither value.
func hdrStaticUnits(codec CodecName, data HDRSideData) (units [][]byte, err error) {
	switch codec {
	case CodecVideoHEVC:
		return hevcStaticUnits(data)
	case CodecVideoAV1:
		return av1StaticUnits(data)
	}
	return nil, fmt.Errorf("no static metadata written in the codec %q: HEVC and AV1 only", codec)
}

// writeHDRStaticMetadata writes the mastering display and the light level of data in every keyframe of the Matroska
// file at path, of codec, in place of those it holds, and returns how many keyframes there are: see
// rewriteMatroskaKeyframes for what is kept and what is refused. A value data does not hold is taken out.
func writeHDRStaticMetadata(ctx context.Context, path string, codec CodecName, data HDRSideData) (keyframes int, err error) {
	units, err := hdrStaticUnits(codec, data)
	if err != nil {
		return 0, err
	}
	rewrite := matroskaRewrite{Codec: codec,
		Private: func([]byte) error { return nil },
		Frame:   func(frame []byte) ([]byte, error) { return av1InsertStatic(frame, units) },
		Other:   av1NoKeyframe,
		Check:   func(was, written []byte) error { return checkStatic(was, written, units, av1SplitStatic) }}
	if codec == CodecVideoHEVC {
		rewrite.Private = hevcStaticPrivate
		rewrite.Frame = func(frame []byte) ([]byte, error) { return hevcInsertStatic(frame, units) }
		rewrite.Other = hevcNoKeyframe
		rewrite.Check = func(was, written []byte) error { return checkStatic(was, written, units, hevcSplitStatic) }
	}
	if keyframes, err = rewriteMatroskaKeyframes(ctx, path, rewrite); errors.Is(err, errNotMatroska) {
		err = fmt.Errorf("%w, the only container they are written in", err)
	}
	return
}

// checkStatic compares a keyframe with what it was: the same units in the same order but those of the static metadata,
// which are units, byte for byte.
func checkStatic(was, written []byte, units [][]byte, split func([]byte) (rest, static [][]byte, err error)) error {
	wasRest, _, err := split(was)
	if err != nil {
		return err
	}
	rest, static, err := split(written)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(rest, wasRest, bytes.Equal) {
		return errors.New("its units beside the static metadata are others")
	}
	if !slices.EqualFunc(static, units, bytes.Equal) {
		return errors.New("its static metadata are not those written")
	}
	return nil
}

// fixedPoint gives value in units of 1/unit, to the nearest, on 8*size bits, which it must fit.
func fixedPoint(value *big.Rat, unit int64, size int) ([]byte, error) {
	scaled := new(big.Rat).Mul(value, big.NewRat(unit, 1))
	scaled.Add(scaled, big.NewRat(1, 2))
	rounded := new(big.Int).Div(scaled.Num(), scaled.Denom())
	if rounded.Sign() < 0 || rounded.BitLen() > 8*size {
		return nil, fmt.Errorf("a mastering display holding %s, out of the range of its field", value.FloatString(5))
	}
	return rounded.FillBytes(make([]byte, size)), nil
}

// masteringPayload gives the values of a mastering display in the order of a codec: the chromaticities, x then y, then
// the maximum and the minimum luminance. Those that are not declared are zeros.
func masteringPayload(display *MasteringDisplay, points []Chromaticity, chromaticity, maximum, minimum int64) (payload []byte, err error) {
	add := func(declared bool, value *big.Rat, unit int64, size int) {
		field := make([]byte, size)
		if declared && err == nil {
			field, err = fixedPoint(value, unit, size)
		}
		payload = append(payload, field...)
	}
	for _, point := range points {
		add(display.HasPrimaries, point.X, chromaticity, 2)
		add(display.HasPrimaries, point.Y, chromaticity, 2)
	}
	add(display.HasLuminance, display.MaxLuminance, maximum, 4)
	add(display.HasLuminance, display.MinLuminance, minimum, 4)
	return
}

// lightLevelPayload gives the values of a light level, the same in both codecs.
func lightLevelPayload(light LightLevel) (payload []byte, err error) {
	if err = validContentLight(&light); err != nil {
		return nil, err
	}
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, uint16(light.MaxContent)), uint16(light.MaxAverage)), nil
}

// hevcStaticUnits gives the prefix SEI NAL units of data, one a message, the light level first: those of hevc_nvenc,
// byte for byte, when it writes them right.
//
// A mastering display declared in part, its chromaticities alone or its luminances alone, is written with zeros for
// the rest, as libx265 and hevc_nvenc do: 0 is out of the range of a chromaticity and of a maximum luminance, and
// ffmpeg reads the other part alone (see hevcMasteringDisplay).
func hevcStaticUnits(data HDRSideData) (units [][]byte, err error) {
	add := func(payloadType int, payload []byte) {
		message := append(appendSEIMessage(nil, payloadType, payload), 0x80) // the trailing bits
		units = append(units, append([]byte{hevcNALUnitPrefixSEI << 1, 1}, addEmulationPrevention(message)...))
	}
	if data.LightLevel != nil {
		payload, err := lightLevelPayload(*data.LightLevel)
		if err != nil {
			return nil, err
		}
		add(seiLightLevel, payload)
	}
	if display := data.MasteringDisplay; !display.None() {
		payload, err := masteringPayload(display, []Chromaticity{display.Green, display.Blue, display.Red, display.WhitePoint}, 50000, 10000, 10000)
		if err != nil {
			return nil, err
		}
		add(seiMasteringDisplay, payload)
	}
	return units, nil
}

// appendSEIMessage adds a message to the raw byte sequence of an SEI NAL unit: its type and its size, each in bytes of
// 255 and a last one (H.265 7.3.5), one way alone to write each, then its payload. It gives a message read by
// seiMessages its bytes back.
func appendSEIMessage(rbsp []byte, payloadType int, payload []byte) []byte {
	for _, value := range []int{payloadType, len(payload)} {
		for ; value >= 255; value -= 255 {
			rbsp = append(rbsp, 255)
		}
		rbsp = append(rbsp, byte(value))
	}
	return append(rbsp, payload...)
}

// addEmulationPrevention gives the bytes of a NAL unit holding rbsp, which must hold no start code:
// removeEmulationPrevention undoes it.
func addEmulationPrevention(rbsp []byte) (payload []byte) {
	zeros := 0
	for _, b := range rbsp {
		if zeros == 2 && b <= 3 {
			payload, zeros = append(payload, 3), 0
		}
		if zeros++; b != 0 {
			zeros = 0
		}
		payload = append(payload, b)
	}
	return
}

// hevcStaticPrivate refuses the decoder configuration record of a track hevcInsertStatic can not go with: lengths of
// NAL units on other than 4 bytes, and static metadata in the record itself, which a decoder reads before those of the
// keyframes.
func hevcStaticPrivate(record []byte) error {
	lengthSize, units, err := cutHEVCDecoderConfiguration(record)
	if err != nil {
		return err
	}
	if lengthSize != 4 {
		return fmt.Errorf("NAL unit lengths of %d bytes, not 4", lengthSize)
	}
	for _, unit := range units {
		if static, _, err := hevcStaticUnit(unit); err != nil {
			return err
		} else if static {
			return errors.New("static metadata in the headers of the track")
		}
	}
	return nil
}

// hevcUnitType gives the type of a NAL unit.
func hevcUnitType(unit []byte) int { return int(unit[0]>>1) & 0x3f }

// hevcStaticUnit tells whether a NAL unit is an SEI one holding a mastering display or a light level, and gives what is
// left of it without them: nil where it holds nothing else. ffmpeg's hevc_vaapi puts the captions of a picture in one
// unit with the two (ff_cbs_sei_add_message, read in 9.0.2), where the other encoders give each message its own.
func hevcStaticUnit(unit []byte) (static bool, rest []byte, err error) {
	if hevcUnitType(unit) != hevcNALUnitPrefixSEI {
		return false, unit, nil
	}
	messages, err := seiMessages(removeEmulationPrevention(unit[2:]))
	if err != nil {
		return false, nil, err
	}
	var kept []byte
	for _, message := range messages {
		if message.payloadType == seiMasteringDisplay || message.payloadType == seiLightLevel {
			static = true
		} else {
			kept = appendSEIMessage(kept, message.payloadType, message.payload)
		}
	}
	if !static {
		return false, unit, nil
	}
	if len(kept) == 0 {
		return true, nil, nil
	}
	return true, append(bytes.Clone(unit[:2]), addEmulationPrevention(append(kept, 0x80))...), nil // the trailing bits
}

// hevcNoKeyframe refuses a packet its container does not call a keyframe and that holds one: it would go without the
// static metadata, and no reader going by the container would tell.
func hevcNoKeyframe(frame []byte) error {
	units, err := cutNALUnits(frame, 4)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if kind := hevcUnitType(unit); kind >= 16 && kind <= 23 { // the slices a decoder can start at (IRAP)
			return errors.New("a keyframe its container does not tell")
		}
	}
	return nil
}

// hevcSplitStatic gives the NAL units of an access unit without its static metadata, then the units that held them. A
// unit shared with other messages is in both, without its static metadata in the first.
func hevcSplitStatic(frame []byte) (rest, static [][]byte, err error) {
	units, err := cutNALUnits(frame, 4)
	if err != nil {
		return
	}
	for _, unit := range units {
		holds, left, err := hevcStaticUnit(unit)
		if err != nil {
			return nil, nil, err
		}
		if holds {
			static = append(static, unit)
		}
		if left != nil {
			rest = append(rest, left)
		}
	}
	return
}

// hevcInsertStatic gives an access unit with units in place of the static metadata it holds, right before its first
// slice: after its parameter sets and every other SEI unit, where hevc_nvenc writes them.
func hevcInsertStatic(frame []byte, units [][]byte) (written []byte, err error) {
	rest, _, err := hevcSplitStatic(frame)
	if err != nil {
		return nil, err
	}
	add := func(unit []byte) {
		written = append(binary.BigEndian.AppendUint32(written, uint32(len(unit))), unit...)
	}
	slice := false
	for _, unit := range rest {
		if !slice && hevcUnitType(unit) < 32 { // the types under 32 are slices
			slice = true
			for _, unit := range units {
				add(unit)
			}
		}
		add(unit)
	}
	if !slice {
		return nil, errors.New("no slice")
	}
	return written, nil
}

// av1StaticUnits gives the metadata OBUs of data, the light level first: those of libsvtav1, byte for byte.
//
// A mastering display declared in part is refused: AV1 has no value for an unknown one, and zeros would declare
// primaries at 0,0, which ffmpeg reads as such, or a display of no light.
func av1StaticUnits(data HDRSideData) (units [][]byte, err error) {
	add := func(metadataType byte, payload []byte) {
		body := append(append([]byte{metadataType}, payload...), 0x80) // the trailing bits
		units = append(units, append([]byte{obuMetadata<<3 | 2, byte(len(body))}, body...))
	}
	if data.LightLevel != nil {
		payload, err := lightLevelPayload(*data.LightLevel)
		if err != nil {
			return nil, err
		}
		add(obuLightLevel, payload)
	}
	if display := data.MasteringDisplay; !display.None() {
		if !display.HasPrimaries || !display.HasLuminance {
			return nil, fmt.Errorf("a mastering display declared in part (%s), which AV1 can not hold", display)
		}
		payload, err := masteringPayload(display, []Chromaticity{display.Red, display.Green, display.Blue, display.WhitePoint}, 1<<16, 1<<8, 1<<14)
		if err != nil {
			return nil, err
		}
		add(obuMasteringDisplay, payload)
	}
	return units, nil
}

// av1Unit is an OBU of a temporal unit: whole, and its payload.
type av1Unit struct {
	obuType        int
	whole, payload []byte
}

// cutAV1Units cuts a temporal unit into its OBUs, slices of it. The last one may have no size (AV1 in Matroska).
func cutAV1Units(frame []byte) (units []av1Unit, err error) {
	for len(frame) > 0 {
		header, at := frame[0], 1
		if header&0x80 != 0 {
			return nil, errors.New("an OBU whose first bit is set")
		}
		if header&4 != 0 { // an extension
			at++
		}
		size := uint64(0)
		if at > len(frame) {
			return nil, errors.New("an OBU cut short")
		}
		if header&2 != 0 {
			value, n, err := readLEB128(frame[at:])
			if err != nil {
				return nil, err
			}
			at += n
			size = value
		} else {
			size = uint64(len(frame) - at)
		}
		if size > uint64(len(frame)-at) {
			return nil, fmt.Errorf("an OBU of %d bytes, %d left", size, len(frame)-at)
		}
		end := at + int(size)
		units = append(units, av1Unit{obuType: int(header>>3) & 0x0f, whole: frame[:end], payload: frame[at:end]})
		frame = frame[end:]
	}
	return
}

// static tells whether an OBU holds a mastering display or a light level.
func (u av1Unit) static() bool {
	return u.obuType == obuMetadata && len(u.payload) > 0 && (u.payload[0] == obuLightLevel || u.payload[0] == obuMasteringDisplay)
}

// av1NoKeyframe refuses a packet its container does not call a keyframe and that holds one, as hevcNoKeyframe: a frame
// header that is no other frame shown again (show_existing_frame), of the type of a keyframe (AV1 5.9.2).
func av1NoKeyframe(frame []byte) error {
	units, err := cutAV1Units(frame)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if (unit.obuType == obuFrameHeader || unit.obuType == obuFrame) && len(unit.payload) > 0 && unit.payload[0]&0xe0 == 0 {
			return errors.New("a keyframe its container does not tell")
		}
	}
	return nil
}

// av1SplitStatic gives the OBUs of a temporal unit but those of its static metadata, then these.
func av1SplitStatic(frame []byte) (rest, static [][]byte, err error) {
	units, err := cutAV1Units(frame)
	if err != nil {
		return
	}
	for _, unit := range units {
		if unit.static() {
			static = append(static, unit.whole)
		} else {
			rest = append(rest, unit.whole)
		}
	}
	return
}

// av1InsertStatic gives a temporal unit with units in place of the static metadata it holds, right after
// its sequence header, before its first picture: where libsvtav1 writes them.
func av1InsertStatic(frame []byte, units [][]byte) (written []byte, err error) {
	has, err := cutAV1Units(frame)
	if err != nil {
		return nil, err
	}
	sequence, inserted := false, false
	for _, unit := range has {
		if unit.static() {
			continue
		}
		if unit.obuType == obuSequenceHeader {
			sequence = true
		} else if unit.obuType != obuTemporalDelimiter && !inserted {
			if !sequence {
				return nil, errors.New("no sequence header before its first picture")
			}
			inserted = true
			for _, unit := range units {
				written = append(written, unit...)
			}
		}
		written = append(written, unit.whole...)
	}
	if !inserted {
		return nil, errors.New("no picture")
	}
	return written, nil
}
