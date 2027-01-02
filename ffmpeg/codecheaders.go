package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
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
//     pictures, but not before each (see InEveryKeyframe). A file starting on a keyframe that is not
//     an IDR picture (open GOP, intra refresh) gets none: wrong.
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
	sets       [][]byte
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
		if lengthSize, nals, err := cutHEVCDecoderConfiguration(extradata); err == nil {
			headers.lengthSize = lengthSize
			headers.sets = slices.DeleteFunc(nals, func(nal []byte) bool { return parameterSetKind(codec, nal) == "" })
		}
	}
	return
}

// h264ChromaProfiles are the profiles of H.264 whose sequence parameter sets state a chroma format
// (ITU-T H.264, 7.3.2.1.1). The pictures of any other are 4:2:0.
var h264ChromaProfiles = []uint{44, 83, 86, 100, 110, 118, 122, 128, 134, 135, 138, 139, 244}

// h264WithoutChroma tells whether the pictures of an H.264 stream hold a luma alone (4:0:0), from the
// sequence parameter sets of its headers: one of them saying so is enough. The headers are the record of
// a container (avcC), or the units ffprobe takes from the first packets where a container has none
// (MPEG-TS). Nothing else ffprobe prints tells such a stream from a 4:2:0 one: its pixel
// format is yuv420p or yuv420p10le, its profile High. Headers holding no sequence parameter set are an
// error, not an answer.
func (h CodecHeaders) h264WithoutChroma() (without bool, err error) {
	sets := h.h264SequenceSets()
	for _, nal := range sets {
		r := bitReader{data: removeEmulationPrevention(nal[1:])}
		profile := r.bits(8)
		r.skip(16)      // its constraints and the level
		r.expGolomb(31) // the id
		if slices.Contains(h264ChromaProfiles, profile) && r.expGolomb(3) == 0 {
			without = true
		}
		if r.err != nil {
			return false, fmt.Errorf("a sequence parameter set: %w", r.err)
		}
	}
	if len(sets) == 0 {
		return false, errors.New("no sequence parameter set in its headers")
	}
	return without, nil
}

// h264VAAPIProfile tells whether ffmpeg hands the pictures of an H.264 stream to VA-API, from the profile of the
// sequence parameter sets of its headers: Main, High and the Constrained Baseline that Baseline streams nearly always
// are, all in 8-bit 4:2:0. The others say more than 8 bits, 4:2:2 or 4:4:4: a lossless stream of libx264 is High 4:4:4
// Predictive whatever its chroma. High 10, which ffmpeg offers to the driver, is left to the CPU too: no driver taking
// it was run.
func (h CodecHeaders) h264VAAPIProfile() bool {
	const baseline, main, high, constrained = 66, 77, 100, 0x40
	sets := h.h264SequenceSets()
	for _, nal := range sets {
		if len(nal) < 3 {
			return false
		}
		if profile := nal[1]; profile != main && profile != high && (profile != baseline || nal[2]&constrained == 0) {
			return false
		}
	}
	return len(sets) > 0
}

// The largest H.264 pictures given to VA-API: their sides, and how many macroblocks (16x16) they hold, those of a
// 4096x2304 picture, the most any level up to 5.2 allows (ITU-T H.264, table A-1).
const (
	h264VAAPIMaxSide        = 4096
	h264VAAPIMaxMacroblocks = 36864
)

// h264VAAPISize tells whether the pictures of an H.264 stream are of a size VA-API is given: every sequence parameter
// set of its headers must say so. The size is the coded one, in whole macroblocks, before the crop of the stream: it is
// what the GPU decodes, and ffprobe prints the other (1080 rows where a 1920x1080 stream has 1088). Headers holding no
// sequence parameter set, or one that can not be read, are an error, not an answer.
func (h CodecHeaders) h264VAAPISize() (taken bool, err error) {
	sets := h.h264SequenceSets()
	if len(sets) == 0 {
		return false, errors.New("no sequence parameter set in its headers")
	}
	taken = true
	for _, nal := range sets {
		width, height, err := h264CodedSize(nal)
		if err != nil {
			return false, fmt.Errorf("a sequence parameter set: %w", err)
		}
		if width > h264VAAPIMaxSide || height > h264VAAPIMaxSide || width/16*(height/16) > h264VAAPIMaxMacroblocks {
			taken = false
		}
	}
	return
}

// h264CodedSize reads in a sequence parameter set the size its pictures are coded at, a multiple of 16 on each side and
// of 32 in height where a field can be coded apart (ITU-T H.264, 7.3.2.1.1 and 7.4.2.1.1).
func h264CodedSize(nal []byte) (width, height int, err error) {
	const highestCode = 1<<32 - 2 // of any of its numbers
	r := bitReader{data: removeEmulationPrevention(nal[1:])}
	profile := r.bits(8)
	r.skip(16)      // its constraints and the level
	r.expGolomb(31) // the id
	if slices.Contains(h264ChromaProfiles, profile) {
		lists := 8
		if r.expGolomb(3) == 3 { // the chroma format
			r.skip(1) // three planes coded apart
			lists = 12
		}
		r.expGolomb(6)      // the depth of the luma
		r.expGolomb(6)      // the depth of the chroma
		r.skip(1)           // the lossless transform bypass
		if r.bits(1) == 1 { // scaling matrices
			for i := range lists {
				if r.bits(1) == 0 {
					continue
				}
				coefficients := 16
				if i >= 6 {
					coefficients = 64
				}
				// each is the difference from the last one, and a zero ends the list
				for last := 8; coefficients > 0 && r.err == nil; coefficients-- {
					if last = (last + r.signedExpGolomb() + 256) % 256; last == 0 {
						break
					}
				}
			}
		}
	}
	r.expGolomb(12) // the length of the frame numbers
	switch r.expGolomb(2) {
	case 0: // the length of the picture order counts
		r.expGolomb(12)
	case 1:
		r.skip(1)
		r.expGolomb(highestCode)
		r.expGolomb(highestCode)
		for range r.expGolomb(255) {
			r.expGolomb(highestCode)
		}
	}
	r.expGolomb(highestCode) // the reference frames
	r.skip(1)                // gaps in the frame numbers
	columns, rows := r.expGolomb(1<<16)+1, r.expGolomb(1<<16)+1
	if r.bits(1) == 0 { // the rows are those of a field
		rows *= 2
	}
	return int(columns) * 16, int(rows) * 16, r.err
}

// h264SequenceSets gives the sequence parameter sets of the headers of an H.264 stream, those of the record of a
// container or, where it has none, of the units ffprobe takes from the first packets.
func (h CodecHeaders) h264SequenceSets() [][]byte {
	nals := h.sets
	if !h.ParameterSets() {
		nals = cutAnnexB(h.extradata)
	}
	return slices.DeleteFunc(slices.Clone(nals), func(nal []byte) bool { return parameterSetKind(CodecVideoAVC, nal) != spsKind })
}

// av1FilmGrain tells whether an AV1 stream declares a film grain for its decoder to draw on the pictures, from the
// sequence header among its headers: film_grain_params_present, its last bit before those that end it, a one then zeros
// (AV1 specification, 5.5.1 and 5.3.4). The headers are the record of a container (av1C: a marker and version 1,
// three bytes, then the units), or the units ffprobe takes from the first packets where a container has none (IVF, OBU).
// A stream declaring one can have pictures without it. ffprobe itself tells it only once it has decoded frames, and
// says there is none unless asked to export it (-export_side_data film_grain). Headers
// holding no sequence header, or several, are an error, not an answer.
func (h CodecHeaders) av1FilmGrain() (grain bool, err error) {
	units := h.extradata
	if len(units) >= 4 && units[0] == 0x81 {
		units = units[4:]
	}
	header, err := av1SequenceHeader(units)
	if err != nil {
		return false, err
	}
	end := len(header) - 1
	for end > 0 && header[end] == 0 {
		end--
	}
	last := 8*end + 7 - bits.TrailingZeros8(header[end]) // the one that ends it
	if header[end] == 0 || last == 0 {
		return false, errors.New("a sequence header without its end")
	}
	r := bitReader{data: header, at: last - 1}
	return r.bits(1) == 1, r.err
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

// holdsNALUnits tells whether nals hold every one of wanted, byte for byte.
func holdsNALUnits(nals, wanted [][]byte) bool {
	for _, want := range wanted {
		if !slices.ContainsFunc(nals, func(nal []byte) bool { return bytes.Equal(nal, want) }) {
			return false
		}
	}
	return true
}

// ParameterSets tells whether the headers are the parameter sets of H.264 or HEVC, which the packets
// can carry too (see InEveryKeyframe).
func (h CodecHeaders) ParameterSets() bool { return h.lengthSize != 0 }

// Types of the H.264 NAL units read here.
const (
	h264NALUnitSlice = 1 // the first of the types of a slice, h264NALUnitIDR the last one
	h264NALUnitIDR   = 5 // a slice of an IDR picture
	h264NALUnitSPS   = 7
	h264NALUnitPPS   = 8
)

// NALUnitLengthSize is how many bytes prefix each NAL unit of the packets with its length, 0 for the
// headers of another codec than H.264 and HEVC.
func (h CodecHeaders) NALUnitLengthSize() int { return h.lengthSize }

// KeyframeFault is a keyframe that parameter sets of its own do not decode, as
// CodecHeaders.InEveryKeyframe finds it.
type KeyframeFault struct {
	// Time is its time in seconds, as ffprobe prints it
	Time string
	// Reason is what is wrong with it, a verb first, the keyframe being its subject
	Reason string
	// CarriesNone tells that it carries no parameter set before its first slice, which is where
	// mkvmerge writes those of the container into an HEVC file. It leaves the other keyframes as they
	// are, a set missing or out of order among those they carry.
	CarriesNone bool
}

// InEveryKeyframe tells whether the concat demuxer gives every keyframe of the file these headers
// were read from with parameter sets of its own that decode it. Its packet carries, for each set the
// container holds, one of the same kind and the same id, before its first slice and after the one it
// refers to (a PPS refers to an SPS, and an HEVC SPS to a VPS). fault is the first keyframe that does
// not, nil when there is none. The headers of another codec are in no packet: their first keyframe is
// the one returned. One run of ffprobe listing the packets, and one of ffmpeg, a stream copy of the
// keyframes alone, both reading the file up to that keyframe at least; one more of ffmpeg for H.264,
// reading the whole file.
//
// # WHY THE PACKETS OF H.264 ARE JUDGED ONCE FILTERED
//
// The concat demuxer gives them through h264_mp4toannexb, which writes sets before the IDR pictures
// carrying none, but not before each: none where some went by since the last picture of another kind,
// in the IDR picture just before or at the end of any packet, nor after the first of IDR pictures in a
// row that each start with a buffering period, as libx264's do given nal-hrd and a keyframe interval
// of 1. Such files merged right from their start, and wrong from the keyframe left without sets, which
// was decoded with those of the file before (BENCHMARKS.md, Files of a concat differing in their codec
// headers). So every packet of the file goes through the same filter, by the ffmpeg that merges, and
// its keyframes are judged as they come out: the packets that come out are the demuxer's, byte for
// byte.
//
// Rejected: telling from the packets of the file what the filter writes. It is a copy of its state,
// which is not the same in every version: before a picture of several slices carrying its SPS alone,
// 9.1 writes the PPS once for each slice, and the master build of 2026-12 once.
//
// # WHY THE PLACE OF A SET, NOT ITS CONTENT
//
// A decoder keeps one set of each kind and id, the last one it was given: what a keyframe carries
// replaces what the file before left there, whatever either says. An encoder writing its quality into
// its sets, as hevc_videotoolbox does, gives each scene of an output its own, where the container
// holds those of the first scene alone: compared with the container's, sound keyframes would be
// refused.
//
// # WHY THE ORDER AND THE POSITION COUNT
//
// ffmpeg loses a PPS when another SPS takes the place of the one it refers to: given before its SPS,
// a PPS is gone when the slices ask for it. A set given after the slices comes too late for them. And
// an H.264 IDR picture that carries an SPS and a PPS is given no other one, even where its slices use
// a PPS the container alone holds. Merged, the three gave wrong pictures with status 0, though each
// file decodes right alone, from the sets of its container (BENCHMARKS.md, Files of a concat differing
// in their codec headers). HEVC keyframes merged right without their VPS, or with it after the SPS or
// the slices, and are refused by the same rule.
//
// # WHY EVERY KEYFRAME, NOT THE FIRST
//
// The merge holds the first file's headers. Files whose first keyframes carry their own merge right
// from their start to their end, each decoded with the sets it brought, but a player seeking to a
// later keyframe that carries none has the first file's alone: H.264 of open GOPs, its keyframes
// after the first not IDR pictures, at two CRF, gave 0 right frames of 24 from a keyframe in the
// middle of the second file. And a player seeking back to the first file keeps the sets of the
// second, so the first file must carry its own too.
func (h CodecHeaders) InEveryKeyframe(ctx context.Context, config CodecHeadersConfig) (fault *KeyframeFault, err error) {
	if config.Path == "" {
		return nil, errors.New("input path can not be empty")
	}
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts_time,size,flags", "-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the keyframes: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	list, err := runCapture(ctx, FFProbeBinary, probeArgs, config.RuntimeError)
	if err != nil {
		return nil, err
	}
	times, sizes, err := keyframeSizes(list)
	if err != nil {
		return nil, err
	}
	filter := "noise=drop=not(key)"
	if h.codec == CodecVideoAVC {
		filter = "h264_mp4toannexb," + filter // of every packet, those before the first keyframe included (-copyinkf)
	}
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path, "-map", "0:V:0", "-c:v", "copy", "-copyinkf", "-bsf:v", filter}
	if h.codec == CodecVideoAVC {
		// their sizes once filtered
		listArgs := slices.Concat(args, []string{"-f", "framemd5", "pipe:1"})
		if config.Debug != nil {
			config.Debug(fmt.Sprintf("List the keyframes as the concat demuxer gives them: %s", getPrintableCMDLine(FFMPEGBinary, listArgs)))
		}
		if list, err = runCapture(ctx, FFMPEGBinary, listArgs, config.RuntimeError); err != nil {
			return nil, err
		}
		_, entries, err := parseFrameMD5(list)
		if err != nil {
			return nil, err
		}
		// ffmpeg leaves out a packet its filter fails on, and ends with status 0
		if len(entries) != len(sizes) {
			return nil, fmt.Errorf("%s lists %d keyframes in %s, %s %d once filtered", FFProbeBinary, len(sizes), config.Path, FFMPEGBinary, len(entries))
		}
		for i, entry := range entries {
			sizes[i] = entry.size
		}
	}
	// one after the other in the pipe, cut at the sizes listed
	args = append(args, "-f", "data", "pipe:1")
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
			if reason, carriesNone := h.notCarriedBy(packet); reason != "" {
				fault = &KeyframeFault{Time: times[i], Reason: reason, CarriesNone: carriesNone}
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

// notCarriedBy tells why the packet of a keyframe, as the concat demuxer gives it, does not carry
// parameter sets that decode it (see InEveryKeyframe), empty when it does, and whether it carries none
// before its first slice (see KeyframeFault). A set of the file that can not be read is a reason: which
// one it replaces is not known.
func (h CodecHeaders) notCarriedBy(packet []byte) (reason string, carriesNone bool) {
	const none = "does not carry its own"
	if h.lengthSize == 0 {
		return none, true
	}
	var nals [][]byte
	if h.codec == CodecVideoAVC {
		nals = cutAnnexB(packet)
	} else {
		nals, _ = cutNALUnits(packet, h.lengthSize)
	}
	if len(nals) == 0 {
		return "can not be cut into NAL units", false
	}
	var (
		carried []parameterSet // before the first slice, the last one given at each place, in their order
		late    string         // the first one after it
		slice   bool
	)
	for _, nal := range nals {
		if isSlice(h.codec, nal) {
			slice = true
			continue
		}
		kind := parameterSetKind(h.codec, nal)
		if kind == "" {
			continue
		}
		set, err := readParameterSet(h.codec, nal)
		switch {
		case err != nil:
			return fmt.Sprintf("carries %s that can not be read (%s)", kind.one(), err), false
		case !slice:
			carried = append(slices.DeleteFunc(carried, set.samePlace), set)
		case late == "":
			late = fmt.Sprintf("carries %s after its first slice", set.parameterSetPlace)
		}
	}
	switch {
	case late != "":
		return late, len(carried) == 0
	case len(carried) == 0:
		return none, true
	}
	for i, set := range carried {
		if set.refersTo.kind == "" {
			continue
		}
		switch at := slices.IndexFunc(carried, func(other parameterSet) bool { return other.parameterSetPlace == set.refersTo }); {
		case at < 0:
			return fmt.Sprintf("carries %s without %s, which it refers to", set.parameterSetPlace, set.refersTo), false
		case at > i:
			// not "before": another one of the same place can come first
			return fmt.Sprintf("carries %s after %s, which refers to it", set.refersTo, set.parameterSetPlace), false
		}
	}
	for _, nal := range h.sets {
		set, err := readParameterSet(h.codec, nal)
		if err != nil {
			return fmt.Sprintf("can not be compared with its container, which holds %s that can not be read (%s)", parameterSetKind(h.codec, nal).one(), err), false
		}
		if !slices.ContainsFunc(carried, set.samePlace) {
			return fmt.Sprintf("carries parameter sets but not %s, which its container holds", set.parameterSetPlace), false
		}
	}
	// a container can hold none, leaving them all to the packets
	if !slices.ContainsFunc(carried, func(set parameterSet) bool { return set.kind == ppsKind }) {
		return "carries parameter sets but no PPS", false
	}
	return "", false
}

// cutAnnexB cuts a packet into its NAL units, a start code (0, 0, 1) before each, nil when it does not
// begin with one. They are slices of the packet. The zeros between a unit and the next start code are of
// neither, a unit never ending with one.
func cutAnnexB(packet []byte) (nals [][]byte) {
	for i, nal := range bytes.Split(packet, []byte{0, 0, 1}) {
		switch nal = bytes.TrimRight(nal, "\x00"); {
		case i == 0 && len(nal) > 0:
			return nil
		case len(nal) > 0:
			nals = append(nals, nal)
		}
	}
	return
}

// setKind is the kind of a parameter set, as it is written in a message.
type setKind string

const (
	vpsKind setKind = "VPS"
	spsKind setKind = "SPS"
	ppsKind setKind = "PPS"
)

// one names a set of the kind, its article first, and the unit of a container that is of none.
func (k setKind) one() string {
	switch k {
	case "":
		return "a unit"
	case spsKind:
		return "an SPS"
	}
	return "a " + string(k)
}

// parameterSetPlace is what a decoder keeps a parameter set under: its kind and its id.
type parameterSetPlace struct {
	kind setKind
	id   uint
}

func (p parameterSetPlace) String() string { return fmt.Sprintf("%s %d", p.kind, p.id) }

// parameterSet is the place of a parameter set, and the place of the one it refers to, empty for a VPS
// and for an SPS of H.264.
type parameterSet struct {
	parameterSetPlace
	refersTo parameterSetPlace
}

func (s parameterSet) samePlace(other parameterSet) bool {
	return s.parameterSetPlace == other.parameterSetPlace
}

// isSlice tells whether a NAL unit of H.264 or HEVC holds a slice of a picture.
func isSlice(codec CodecName, nal []byte) bool {
	if codec == CodecVideoAVC {
		unitType := nal[0] & 0x1f
		return unitType >= h264NALUnitSlice && unitType <= h264NALUnitIDR
	}
	return nal[0]>>1&0x3f < hevcNALUnitVPS
}

// parameterSetKind returns the kind of parameter set a NAL unit of H.264 or HEVC is, empty for another
// unit. The type is read here: NALUnit.Type is the one of HEVC.
func parameterSetKind(codec CodecName, nal []byte) setKind {
	if codec == CodecVideoAVC {
		switch nal[0] & 0x1f {
		case h264NALUnitSPS:
			return spsKind
		case h264NALUnitPPS:
			return ppsKind
		}
		return ""
	}
	switch nal[0] >> 1 & 0x3f {
	case hevcNALUnitVPS:
		return vpsKind
	case hevcNALUnitSPS:
		return spsKind
	case hevcNALUnitPPS:
		return ppsKind
	}
	return ""
}

// readParameterSet reads the place of a parameter set of H.264 or HEVC, and of the one it refers to
// (ITU-T H.264, 7.3.2.1.1 and 7.3.2.2; H.265, 7.3.2.1 to 7.3.2.3). The whole unit is read, not the
// first bytes NALUnit keeps: an HEVC SPS gives its id after its profiles and levels, those of its
// sublayers included, in the 19th byte of libx265's. A set of another layer than the base one is
// refused, its SPS being written otherwise.
func readParameterSet(codec CodecName, nal []byte) (set parameterSet, err error) {
	set.kind = parameterSetKind(codec, nal)
	headerSize, maxSPS, maxPPS := 2, uint(15), uint(63)
	if codec == CodecVideoAVC {
		headerSize, maxSPS, maxPPS = 1, 31, 255
	} else if layer := nal[0]&1<<5 | nal[1]>>3; layer != 0 {
		return set, fmt.Errorf("of layer %d", layer)
	}
	r := bitReader{data: removeEmulationPrevention(nal[headerSize:])}
	switch {
	case set.kind == vpsKind:
		set.id = r.bits(4)
	case set.kind == spsKind && codec == CodecVideoAVC:
		r.skip(24) // the profile, its constraints and the level
		set.id = r.expGolomb(maxSPS)
	case set.kind == spsKind:
		set.refersTo = parameterSetPlace{vpsKind, r.bits(4)}
		subLayers := r.bits(3) // but the highest one
		r.skip(1 + 88 + 8)     // the nesting of the sublayers, the general profile and the general level
		if subLayers > 0 {
			present := make([]uint, 8) // of each sublayer, whether its profile, then its level are given
			for i := range present {
				present[i] = r.bits(2)
			}
			for _, given := range present[:subLayers] {
				r.skip(88*int(given>>1) + 8*int(given&1))
			}
		}
		set.id = r.expGolomb(maxSPS)
	case set.kind == ppsKind:
		set.id = r.expGolomb(maxPPS)
		set.refersTo = parameterSetPlace{spsKind, r.expGolomb(maxSPS)}
	default:
		return set, errors.New("not a parameter set")
	}
	return set, r.err
}

// bitReader reads the bits of a raw byte sequence, the highest one of each byte first. The first
// failure is kept in err, and every read after it gives 0.
type bitReader struct {
	data []byte
	at   int // in bits
	err  error
}

// skip passes n bits.
func (r *bitReader) skip(n int) {
	if r.at += n; r.err == nil && r.at > 8*len(r.data) {
		r.err = errors.New("cut short")
	}
}

// bits reads a number of n bits.
func (r *bitReader) bits(n int) (value uint) {
	start := r.at
	if r.skip(n); r.err != nil {
		return 0
	}
	for i := start; i < r.at; i++ {
		value = value<<1 | uint(r.data[i/8]>>(7-i%8)&1)
	}
	return
}

// expGolomb reads an unsigned Exp-Golomb code (ue(v)), which highest bounds.
func (r *bitReader) expGolomb(highest uint) uint {
	zeros := 0
	for r.err == nil && r.bits(1) == 0 {
		zeros++
	}
	// an id takes 7 zeros at most, and 32 can not overflow
	if zeros > 32 {
		r.err = errors.New("an id out of range")
		return 0
	}
	value := uint(1)<<zeros - 1 + r.bits(zeros)
	if r.err == nil && value > highest {
		r.err = errors.New("an id out of range")
	}
	if r.err != nil {
		return 0
	}
	return value
}

// signedExpGolomb reads a signed Exp-Golomb code (se(v)), from -128 to 128.
func (r *bitReader) signedExpGolomb() int {
	code := int(r.expGolomb(256))
	if code%2 == 1 {
		return code/2 + 1
	}
	return -code / 2
}

// parseAVCDecoderConfiguration reads an H.264 decoder configuration record (ISO/IEC 14496-15, avcC):
// the size of the NAL unit lengths of the packets and its sequence and picture parameter sets. What
// follows them (the chroma format and bit depths of the high profiles, which the sequence parameter
// sets hold) is not read.
func parseAVCDecoderConfiguration(record []byte) (lengthSize int, sets [][]byte, err error) {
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
			sets = append(sets, rest[:length])
			rest = rest[length:]
		}
	}
	return lengthSize, sets, nil
}
