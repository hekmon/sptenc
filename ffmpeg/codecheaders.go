package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// CodecHeadersConfig holds the configuration of ReadCodecHeaders and of
// CodecHeaders.InEveryKeyframe.
type CodecHeadersConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0)
	Path string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// CodecHeaders are the codec headers a container holds apart from the packets of a video stream
// (libavformat's extradata: the CodecPrivate of a Matroska track, the avcC, hvcC, esds or glbl of an
// MP4 one), which its decoder is given before the first packet.
//
// # WHY FILES MERGED BY A STREAM COPY MUST HOLD THE SAME
//
// The concat demuxer gives its output the headers of the first file, and the packets of the next
// files are decoded with them. Measured on two files of 36 frames of 320x192 declaring the same
// codec, picture size, pixel format, colors, frame rate and time base, merged into Matroska in both
// orders and their frames compared with those of each file decoded alone, with ffmpeg's master
// build of 2026-12 (N-130592) and 9.0.2, the same outcomes (BENCHMARKS.md, Files of a concat
// differing in their codec headers):
//   - FFV1 with other slices, another coder, slice checksums or not, version 1 or 3; HEVC with other
//     parameter sets (coding tree of 64 or 32, SAO, weighted prediction, wavefronts, presets
//     ultrafast and slow); MPEG-4 Part 2 with another quantization, quarter-pel, another
//     encoder, or another unit of time; HuffYUV and FFVHuff with another predictor or context:
//     status 0 and the second file's pictures wrong or missing, sometimes without an error line from
//     the decoder either.
//   - HEVC and MPEG-4 Part 2 without B-frames, then with: the frames in another order. The other way
//     round, right.
//   - H.264 with other parameter sets: the right pictures. The demuxer passes H.264 through
//     h264_mp4toannexb (auto_convert), file by file, which writes each file's own before its IDR
//     pictures. A file starting on a keyframe that is not an IDR picture (open GOP, intra refresh)
//     gets none: wrong.
//   - AV1, MPEG-2 and ProRes: right, their keyframes carrying what decodes them (see
//     CodecHeadersInPackets).
//
// # WHY THE PARAMETER SETS OF H.264 AND HEVC, NOT EVERY BYTE
//
// libx265 writes its version and its options in an SEI message it puts in the headers: encodes made
// at another CRF or QP, or by another build of libx265, hold other bytes and the same parameter
// sets, and merge right. The parameter sets are compared, and for HEVC the size of the lengths that
// prefix the NAL units of the packets, which the merge keeps under the first file's headers (a file
// of 2-byte lengths after one of 4: 48 frames of 96 decoded; H.264, whose lengths the demuxer
// rewrites, right in both orders). The other codecs are compared byte for byte.
type CodecHeaders struct {
	codec     CodecName
	extradata []byte
	// Of an H.264 or HEVC decoder configuration record: the size of the NAL unit lengths and its
	// parameter sets. lengthSize is 0 for another codec and for headers that are no such record,
	// compared byte for byte.
	lengthSize int
	sets       []NALUnit
}

// CodecHeadersInPackets tells whether the keyframes of a codec carry everything that decodes them,
// so that files holding other headers can be merged by a stream copy: AV1 (its sequence header),
// MPEG-2 (its sequence header) and ProRes (its frame header), as their encoders write them. Only
// codecs measured so are listed. An MPEG-2 file whose sequence headers were taken out of its packets
// (mkvmerge --engage use_codec_state_only) is not told apart: beside one of another matrix, it merges
// wrong.
func CodecHeadersInPackets(codec CodecName) bool {
	return codec == CodecVideoAV1 || codec == CodecVideoMPEG2 || codec == CodecVideoProRes
}

// ReadCodecHeaders reads the codec headers of the video of a file. One short run of ffprobe, no
// packet read beyond its probe.
func ReadCodecHeaders(ctx context.Context, config CodecHeadersConfig) (headers CodecHeaders, err error) {
	if config.Path == "" {
		return headers, errors.New("input path can not be empty")
	}
	args := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "stream=codec_name,extradata",
		"-show_data", "-of", "json", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the codec headers of the video: %s", getPrintableCMDLine(FFProbeBinary, args)))
	}
	report, err := runCapture(ctx, FFProbeBinary, args, config.RuntimeError)
	if err != nil {
		return
	}
	var probed struct {
		Streams []struct {
			CodecName CodecName `json:"codec_name"`
			Extradata string    `json:"extradata"`
		} `json:"streams"`
	}
	if err = json.Unmarshal(report, &probed); err != nil {
		return headers, fmt.Errorf("failed to read %s's description of the video: %w", FFProbeBinary, err)
	}
	if len(probed.Streams) != 1 {
		return headers, fmt.Errorf("%s describes %d video streams", FFProbeBinary, len(probed.Streams))
	}
	extradata, err := parseHexDump(probed.Streams[0].Extradata)
	if err != nil {
		return headers, fmt.Errorf("the codec headers of the video: %w", err)
	}
	return newCodecHeaders(probed.Streams[0].CodecName, extradata), nil
}

// newCodecHeaders describes the headers of a stream of the codec given.
func newCodecHeaders(codec CodecName, extradata []byte) (headers CodecHeaders) {
	headers = CodecHeaders{codec: codec, extradata: extradata}
	switch codec {
	case CodecVideoAVC:
		if lengthSize, sets, err := parseAVCDecoderConfiguration(extradata); err == nil {
			headers.lengthSize, headers.sets = lengthSize, sets
		}
	case CodecVideoHEVC:
		if lengthSize, units, err := parseHEVCDecoderConfiguration(extradata); err == nil {
			headers.lengthSize = lengthSize
			headers.sets = slices.DeleteFunc(units, func(unit NALUnit) bool {
				return unit.Type != hevcNALUnitVPS && unit.Type != hevcNALUnitSPS && unit.Type != hevcNALUnitPPS
			})
		}
	}
	return
}

// Same tells whether the packets of a stream with the headers other decode with these ones: the same
// parameter sets, whatever their order, for two H.264 or HEVC decoder configuration records, and for
// HEVC the same size of NAL unit lengths (the demuxer rewrites the lengths of H.264), the same bytes
// otherwise.
func (h CodecHeaders) Same(other CodecHeaders) bool {
	switch {
	case h.codec != other.codec:
		return false
	case h.lengthSize == 0 || other.lengthSize == 0:
		return bytes.Equal(h.extradata, other.extradata)
	case h.codec == CodecVideoHEVC && h.lengthSize != other.lengthSize:
		return false
	}
	return holdsNALUnits(h.sets, other.sets) && holdsNALUnits(other.sets, h.sets)
}

// holdsNALUnits tells whether units hold every one of wanted, byte for byte.
func holdsNALUnits(units, wanted []NALUnit) bool {
	for _, want := range wanted {
		if !slices.ContainsFunc(units, want.SameBytes) {
			return false
		}
	}
	return true
}

// ParameterSets tells whether the headers are the parameter sets of H.264 or HEVC, which the packets
// can carry too (see InEveryKeyframe).
func (h CodecHeaders) ParameterSets() bool { return h.lengthSize != 0 }

// h264NALUnitIDR is the H.264 NAL unit type of a slice of an IDR picture.
const h264NALUnitIDR = 5

// NALUnitLengthSize is how many bytes prefix each NAL unit of the packets with its length, 0 for the
// headers of another codec than H.264 and HEVC.
func (h CodecHeaders) NALUnitLengthSize() int { return h.lengthSize }

// InEveryKeyframe tells whether the concat demuxer gives every keyframe of the file these headers
// were read from with its own parameter sets: its packet holds every one of them, or, for H.264, a
// slice of an IDR picture, before which the demuxer writes them (h264_mp4toannexb). without is the
// time of the first keyframe given without them, in seconds as ffprobe prints it, empty when there is
// none. The headers of another codec are in no packet: their first keyframe is the one returned. One
// run of ffprobe listing the packets, and one of ffmpeg, a stream copy of the keyframes alone, both
// reading the file up to that keyframe at least.
//
// # WHY EVERY KEYFRAME, NOT THE FIRST
//
// The merge holds the first file's headers. Files whose first keyframes carry their own merge right
// from their start to their end, each decoded with the sets it brought, but a player seeking to a
// later keyframe that carries none has the first file's alone: H.264 of open GOPs, its keyframes
// after the first not IDR pictures, at two CRF, gave 0 right frames of 24 from a keyframe in the
// middle of the second file. And a player seeking back to the first file keeps the sets of the
// second, so the first file must carry its own too.
func (h CodecHeaders) InEveryKeyframe(ctx context.Context, config CodecHeadersConfig) (without string, err error) {
	if config.Path == "" {
		return "", errors.New("input path can not be empty")
	}
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts_time,size,flags", "-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the keyframes: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	list, err := runCapture(ctx, FFProbeBinary, probeArgs, config.RuntimeError)
	if err != nil {
		return "", err
	}
	times, sizes, err := keyframeSizes(list)
	if err != nil {
		return "", err
	}
	// one after the other in the pipe, cut at the sizes listed
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path, "-map", "0:V:0", "-c:v", "copy",
		"-bsf:v", "noise=drop=not(key)", "-f", "data", "pipe:1"}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the keyframes: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	errFound := errors.New("a keyframe without its parameter sets") // what stops ffmpeg there
	err = runPiped(ctx, args, config.RuntimeError, func(r io.Reader) error {
		var packet []byte
		for i, size := range sizes {
			packet = slices.Grow(packet[:0], size)[:size]
			if _, err := io.ReadFull(r, packet); err != nil {
				return fmt.Errorf("keyframe %d of %d: %d bytes listed, %s wrote fewer: %w", i+1, len(sizes), size, FFMPEGBinary, err)
			}
			if !h.carriedBy(packet) {
				without = times[i]
				return errFound
			}
		}
		if n, _ := io.Copy(io.Discard, r); n > 0 {
			return fmt.Errorf("%s wrote %d bytes more than the %d keyframes listed", FFMPEGBinary, n, len(sizes))
		}
		return nil
	})
	if errors.Is(err, errFound) {
		err = nil
	}
	return
}

// keyframeSizes returns the times and sizes of the packets flagged as keyframes in ffprobe's packet
// list (csv, pts_time, size, then flags), in their order.
func keyframeSizes(list []byte) (times []string, sizes []int, err error) {
	for line := range strings.Lines(string(list)) {
		// the comma ffprobe 9.0.2 ends a packet holding side data with (see pairPacketRPUs)
		if line = strings.TrimRight(strings.TrimSpace(line), ","); line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 3 {
			return nil, nil, fmt.Errorf("unexpected packet line from %s: %q", FFProbeBinary, line)
		}
		if !strings.Contains(fields[2], "K") {
			continue
		}
		size, convErr := strconv.Atoi(fields[1])
		if convErr != nil || size < 0 {
			return nil, nil, fmt.Errorf("unexpected packet size from %s: %q", FFProbeBinary, line)
		}
		times, sizes = append(times, fields[0]), append(sizes, size)
	}
	return
}

// carriedBy tells whether the packet of a keyframe is given with these headers (see
// InEveryKeyframe): false for the headers of another codec, and for a packet that can not be cut into
// NAL units.
func (h CodecHeaders) carriedBy(packet []byte) bool {
	if h.lengthSize == 0 {
		return false
	}
	units, err := lengthPrefixedNALUnits(packet, h.lengthSize)
	if err != nil || len(units) == 0 {
		return false
	}
	if h.codec == CodecVideoAVC && slices.ContainsFunc(units, func(unit NALUnit) bool { return unit.Head[0]&0x1f == h264NALUnitIDR }) {
		return true
	}
	return holdsNALUnits(units, h.sets)
}

// parseAVCDecoderConfiguration reads an H.264 decoder configuration record (ISO/IEC 14496-15, avcC):
// the size of the NAL unit lengths of the packets and its sequence and picture parameter sets. What
// follows them (the chroma format and bit depths of the high profiles, which the sequence parameter
// sets hold) is not read.
func parseAVCDecoderConfiguration(record []byte) (lengthSize int, sets []NALUnit, err error) {
	if len(record) < 7 || record[0] != 1 {
		return 0, nil, fmt.Errorf("not an H.264 decoder configuration record of version 1 (%d bytes)", len(record))
	}
	lengthSize = int(record[4]&3) + 1
	rest := record[5:]
	for _, mask := range []byte{0x1f, 0xff} { // the counts of the sequence, then of the picture parameter sets
		if len(rest) < 1 {
			return 0, nil, errors.New("a count of parameter sets missing")
		}
		count := int(rest[0] & mask)
		rest = rest[1:]
		for range count {
			if len(rest) < 2 {
				return 0, nil, errors.New("a parameter set length cut short")
			}
			length := int(binary.BigEndian.Uint16(rest[:2]))
			rest = rest[2:]
			if length < 1 || length > len(rest) {
				return 0, nil, fmt.Errorf("a parameter set of %d bytes where %d are left", length, len(rest))
			}
			sets = append(sets, NewNALUnit(rest[:length]))
			rest = rest[length:]
		}
	}
	return lengthSize, sets, nil
}
