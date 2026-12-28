package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

// NALUnitHeadSize is how many first bytes of a NAL unit NALUnit keeps: its two bytes of header and
// enough of an SEI message to tell its payload (its type, its size, and for an ITU-T T.35 one its
// country, provider and application codes).
const NALUnitHeadSize = 16

// NALUnit is a NAL unit of an HEVC stream as VideoNALUnits reads it: its type, its size, the
// SHA-256 of its bytes (header included, emulation prevention bytes kept) and its first bytes.
type NALUnit struct {
	Type int
	Size int
	Sum  [sha256.Size]byte
	// Head is its first NALUnitHeadSize bytes, all of them for a shorter one
	Head []byte
}

// SameBytes reports whether two NAL units hold the same bytes.
func (u NALUnit) SameBytes(other NALUnit) bool {
	return u.Type == other.Type && u.Size == other.Size && u.Sum == other.Sum
}

// NewNALUnit describes the NAL unit nal, its two bytes of header first.
func NewNALUnit(nal []byte) NALUnit {
	head := nal[:min(len(nal), NALUnitHeadSize)]
	return NALUnit{Type: int(nal[0]>>1) & 0x3f, Size: len(nal), Sum: sha256.Sum256(nal), Head: bytes.Clone(head)}
}

// AccessUnit is a packet of an HEVC stream as VideoNALUnits reads it: its timestamps in the time
// base of its stream as ffprobe prints them ("N/A" for none), whether its container flags it as a
// keyframe, and its NAL units in their order.
type AccessUnit struct {
	PTS, DTS string
	Keyframe bool
	Units    []NALUnit
}

// NALUnitsStream is the HEVC video of a file as VideoNALUnits reads it.
type NALUnitsStream struct {
	// TimeBase is the time base of the stream, as ffprobe prints it
	TimeBase string
	// Configuration are the NAL units of its decoder configuration record (the hvcC of a Matroska
	// or MP4 file): its parameter sets and SEI messages
	Configuration []NALUnit
	// AccessUnits are its packets, in decode order
	AccessUnits []AccessUnit
}

// VideoNALUnitsConfig holds the configuration of VideoNALUnits.
type VideoNALUnitsConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0), HEVC whose packets
	// hold NAL units prefixed by their length (Matroska, MP4), as its decoder configuration record
	// declares
	Path string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// VideoNALUnits reads the HEVC video of a file NAL unit by NAL unit: the units of its decoder
// configuration record, then every packet in decode order with its timestamps, its keyframe flag
// and each of its NAL units, described by NALUnit. ffprobe gives the record and the timestamps,
// flags and sizes of the packets, and ffmpeg copies the packets as they are into a pipe (the data
// muxer, which converts nothing, where the raw HEVC muxer inserts the record's units before random
// access points), cut at those sizes and into NAL units at the lengths prefixed, the packets before
// the first keyframe included as ffprobe lists them (-copyinkf, see ReadPacketMetadata, WHY THE
// PACKETS BEFORE THE FIRST KEYFRAME ARE COPIED). Three runs, the long ones at ProcessPriority.
//
// # WHY THE PACKETS ARE READ AS THEY ARE
//
// Two files compared unit by unit, the merged encodes and the same stream carrying dynamic
// metadata (see the end check of encode's carriers), differ by exactly what was added: a filter
// rewriting the packets (hevc_mp4toannexb, filter_units) would add or take out units of its own.
func VideoNALUnits(ctx context.Context, config VideoNALUnitsConfig) (stream NALUnitsStream, err error) {
	if config.Path == "" {
		return stream, errors.New("input path can not be empty")
	}
	// the record and the time base
	streamArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "stream=codec_name,time_base,extradata",
		"-show_data", "-of", "json", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the decoder configuration of the video: %s", getPrintableCMDLine(FFProbeBinary, streamArgs)))
	}
	described, err := runCapture(ctx, FFProbeBinary, streamArgs, config.RuntimeError)
	if err != nil {
		return
	}
	var probed struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			TimeBase  string `json:"time_base"`
			Extradata string `json:"extradata"`
		} `json:"streams"`
	}
	if err = json.Unmarshal(described, &probed); err != nil {
		return stream, fmt.Errorf("failed to read %s's description of the video: %w", FFProbeBinary, err)
	}
	if len(probed.Streams) != 1 {
		return stream, fmt.Errorf("%s describes %d video streams", FFProbeBinary, len(probed.Streams))
	}
	if probed.Streams[0].CodecName != string(CodecVideoHEVC) {
		return stream, fmt.Errorf("the video is %s, not HEVC", probed.Streams[0].CodecName)
	}
	stream.TimeBase = probed.Streams[0].TimeBase
	record, err := parseHexDump(probed.Streams[0].Extradata)
	if err != nil {
		return stream, fmt.Errorf("the decoder configuration of the video: %w", err)
	}
	lengthSize, configuration, err := parseHEVCDecoderConfiguration(record)
	if err != nil {
		return stream, fmt.Errorf("the decoder configuration of the video: %w", err)
	}
	stream.Configuration = configuration
	// the packets
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts,dts,size,flags",
		"-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the timestamps, sizes and flags of the video packets: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	list, err := runCapture(ctx, FFProbeBinary, probeArgs, config.RuntimeError)
	if err != nil {
		return
	}
	var sizes []int
	for line := range strings.SplitSeq(string(list), "\n") {
		// the comma ffprobe 9.0.2 ends a packet holding side data with (see pairPacketRPUs)
		if line = strings.TrimRight(strings.TrimSpace(line), ","); line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 4 {
			return stream, fmt.Errorf("unexpected packet line from %s: %q", FFProbeBinary, line)
		}
		size, convErr := strconv.Atoi(fields[2])
		if convErr != nil || size < 0 {
			return stream, fmt.Errorf("unexpected packet size from %s: %q", FFProbeBinary, line)
		}
		sizes = append(sizes, size)
		stream.AccessUnits = append(stream.AccessUnits, AccessUnit{PTS: fields[0], DTS: fields[1], Keyframe: strings.Contains(fields[3], "K")})
	}
	// their NAL units
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path, "-map", "0:V:0", "-c:v", "copy", "-copyinkf", "-f", "data", "pipe:1"}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the NAL units of the video packets: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	return stream, runPiped(ctx, args, config.RuntimeError, func(r io.Reader) error {
		return readAccessUnits(r, sizes, lengthSize, stream.AccessUnits)
	})
}

// runPiped runs ffmpeg with the arguments given at ProcessPriority, its standard output given to
// read as it comes, and ends ffmpeg when read fails, returning that error.
func runPiped(ctx context.Context, args []string, runtimeError func(err error), read func(r io.Reader) error) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := childprocess.CommandContext(runCtx, FFMPEGBinary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("error creating the output pipe of %s: %w", FFMPEGBinary, err)
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
	}
	if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	readErr, waitErr := waitReader(cmd, cancel, read(bufio.NewReaderSize(pipe, 1<<20)))
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case readErr != nil:
		return readErr
	case waitErr != nil:
		return fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, waitErr, stderr.String(), getPrintableCMDLine(FFMPEGBinary, args))
	}
	return nil
}

// readAccessUnits reads from r the packets whose sizes are given, in their order, each made of NAL
// units prefixed by their length on lengthSize bytes, into the units of accessUnits (as many), and
// fails unless r ends right after them.
func readAccessUnits(r io.Reader, sizes []int, lengthSize int, accessUnits []AccessUnit) error {
	var packet []byte
	for i, size := range sizes {
		if cap(packet) < size {
			packet = make([]byte, size)
		}
		packet = packet[:size]
		if _, err := io.ReadFull(r, packet); err != nil {
			return fmt.Errorf("packet %d of %d: %d bytes listed, %s wrote fewer: %w", i+1, len(sizes), size, FFMPEGBinary, err)
		}
		units, err := lengthPrefixedNALUnits(packet, lengthSize)
		if err != nil {
			return fmt.Errorf("packet %d: %w", i+1, err)
		}
		accessUnits[i].Units = units
	}
	if n, _ := io.Copy(io.Discard, r); n > 0 {
		return fmt.Errorf("%s wrote %d bytes more than the %d packets listed", FFMPEGBinary, n, len(sizes))
	}
	return nil
}

// describeNALUnits describes each of the NAL units given.
func describeNALUnits(nals [][]byte) (units []NALUnit) {
	for _, nal := range nals {
		units = append(units, NewNALUnit(nal))
	}
	return
}

// lengthPrefixedNALUnits describes the NAL units of a packet, cut by cutNALUnits.
func lengthPrefixedNALUnits(packet []byte, lengthSize int) ([]NALUnit, error) {
	nals, err := cutNALUnits(packet, lengthSize)
	return describeNALUnits(nals), err
}

// cutNALUnits cuts a packet into its NAL units, each prefixed by its length on lengthSize bytes,
// big-endian, which must make the whole packet. They are slices of the packet, their lengths left
// out.
func cutNALUnits(packet []byte, lengthSize int) (nals [][]byte, err error) {
	for len(packet) > 0 {
		if len(packet) < lengthSize {
			return nil, fmt.Errorf("%d bytes left where a NAL unit length takes %d", len(packet), lengthSize)
		}
		var length uint64
		for _, b := range packet[:lengthSize] {
			length = length<<8 | uint64(b)
		}
		packet = packet[lengthSize:]
		if length < 2 || length > uint64(len(packet)) {
			return nil, fmt.Errorf("a NAL unit of %d bytes where %d are left", length, len(packet))
		}
		nals = append(nals, packet[:length])
		packet = packet[length:]
	}
	return nals, nil
}

// parseHEVCDecoderConfiguration describes the NAL units of an HEVC decoder configuration record, cut
// by cutHEVCDecoderConfiguration.
func parseHEVCDecoderConfiguration(record []byte) (lengthSize int, units []NALUnit, err error) {
	lengthSize, nals, err := cutHEVCDecoderConfiguration(record)
	return lengthSize, describeNALUnits(nals), err
}

// cutHEVCDecoderConfiguration reads an HEVC decoder configuration record (ISO/IEC 14496-15, hvcC):
// the size of the NAL unit lengths of the packets (lengthSizeMinusOne + 1) and its NAL units, array
// by array, slices of the record.
func cutHEVCDecoderConfiguration(record []byte) (lengthSize int, nals [][]byte, err error) {
	if len(record) < 23 || record[0] != 1 {
		return 0, nil, fmt.Errorf("not an HEVC decoder configuration record of version 1 (%d bytes)", len(record))
	}
	lengthSize = int(record[21]&3) + 1
	if lengthSize == 3 {
		return 0, nil, errors.New("NAL unit lengths of 3 bytes")
	}
	arrays := int(record[22])
	rest := record[23:]
	for range arrays {
		if len(rest) < 3 {
			return 0, nil, errors.New("an array of NAL units cut short")
		}
		count := int(binary.BigEndian.Uint16(rest[1:3]))
		rest = rest[3:]
		for range count {
			if len(rest) < 2 {
				return 0, nil, errors.New("a NAL unit length cut short")
			}
			length := int(binary.BigEndian.Uint16(rest[:2]))
			rest = rest[2:]
			if length < 2 || length > len(rest) {
				return 0, nil, fmt.Errorf("a NAL unit of %d bytes where %d are left", length, len(rest))
			}
			nals = append(nals, rest[:length])
			rest = rest[length:]
		}
	}
	return lengthSize, nals, nil
}

// parseHexDump reads the bytes of a hexadecimal dump as ffprobe's -show_data prints them: lines of
// an offset, a colon and a space, then up to 16 bytes in groups of two padded to 41 characters,
// then their characters.
func parseHexDump(dump string) (data []byte, err error) {
	for line := range strings.SplitSeq(dump, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		offset, rest, found := strings.Cut(line, ": ")
		if !found || len(offset) != 8 {
			return nil, fmt.Errorf("unexpected line of a hexadecimal dump: %q", line)
		}
		rest = rest[:min(len(rest), 41)]
		decoded, decodeErr := hex.DecodeString(strings.ReplaceAll(rest, " ", ""))
		if decodeErr != nil {
			return nil, fmt.Errorf("unexpected line of a hexadecimal dump: %q: %w", line, decodeErr)
		}
		if want, _ := strconv.ParseUint(offset, 16, 64); want != uint64(len(data)) {
			return nil, fmt.Errorf("a hexadecimal dump at offset %s where %d bytes were read", offset, len(data))
		}
		data = append(data, decoded...)
	}
	return data, nil
}
