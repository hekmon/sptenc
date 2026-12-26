package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/childprocess"
)

const (
	// formatMPEGTS and formatMPEGPS are the names ffprobe gives MPEG-TS (M2TS included) and MPEG-PS
	// (a DVD's VOB files included)
	formatMPEGTS FormatName = "mpegts"
	formatMPEGPS FormatName = "mpeg"
	// lateAudioMargin is how long before the first packet of a late audio stream of an MPEG-TS file
	// its input is read from, for a program map to be met, which gives the stream its language: it is
	// repeated along the file (every 0.1 s as ffmpeg writes it), but not after a stream starting right
	// before its end.
	lateAudioMargin = 4 << 20
	// lateAudioProbeSize bounds what ffmpeg keeps in memory of that input while it looks for the
	// parameters of the stream, which its first packets give.
	lateAudioProbeSize = 32 << 20
)

// RemuxAudioConversion is an audio stream of the original file the remux decodes and encodes, and the
// lossless encoder it is given to.
type RemuxAudioConversion struct {
	Stream  *FFProbeBinaryStream
	Encoder string // "flac", or a PCM encoder, "pcm_f32le" for one
}

// remuxAudio is what RemuxSwapVideo does with the audio of the original file that is not a plain
// copy from its first input. The zero value copies it all.
type remuxAudio struct {
	late      []remuxLateAudio       // each read from an input of its own
	encoders  map[int]string         // the encoder of the streams converted
	converted []RemuxAudioConversion // the same, in the order of the file
	refused   []*FFProbeBinaryStream // left out: neither copied nor decoded
	silent    []*FFProbeBinaryStream // left out: no sound ffmpeg can read
	streams   []*FFProbeBinaryStream // the streams of the original, those its first probe missed added
	apart     []remuxApart           // the inputs of the streams read apart (see readApart)
	placed    bool                   // the late streams are placed by their inputs, and not by the output
	empty     []*FFProbeBinaryStream // those of them without a packet, attachments included
}

// remuxLateAudio is an audio stream of the original file whose first packet ffmpeg does not meet when
// it opens the file (see planRemuxAudio).
type remuxLateAudio struct {
	stream *FFProbeBinaryStream
	offset int64         // in the file, where its input is read from
	start  time.Duration // of its first packet, after the start of the file
}

// input returns the options of the input a late stream is read from, the original file given last.
// Its video is given a decoder that takes no packet of a file (wrapped_avframe, ffmpeg's own frames
// passed around): read from the middle of a group of pictures, the video's own decoder, which ffmpeg
// runs to probe the file, printed errors about pictures nothing here reads ("non-existing PPS 0
// referenced").
func (late remuxLateAudio) input(path string) []string {
	return []string{
		"-skip_initial_bytes", strconv.FormatInt(late.offset, 10),
		"-probesize", strconv.Itoa(lateAudioProbeSize), "-analyzeduration", "3600M",
		"-c:v", "wrapped_avframe", "-i", path,
	}
}

// planRemuxAudio decides what RemuxSwapVideo does with each audio stream of the original file, given
// its probe: copied, as every one is where Matroska takes them all, and otherwise:
//
//   - Read from an input of its own when its first packet comes too late for ffmpeg to know the stream
//     when it opens the file.
//   - Converted without loss when ffmpeg's Matroska muxer refuses it and ffmpeg decodes it
//     (losslessAudioEncoder).
//   - Left out when the muxer refuses it and ffmpeg has no decoder for it, or when it holds no sound
//     ffmpeg can read.
//
// The error is the context's alone: what can not be read is said through RuntimeError.
//
// # WHY THE MUXER IS ASKED
//
// The remux is the last step of encode, after a search that can take days, and a stream the muxer
// refuses failed it: "No wav codec tag found for codec pcm_bluray", exit status 234. A list of the
// codecs it takes, as the subtitles have, would have to hold every codec that is copied today, the
// muxer taking most of those of a WAV or an AVI file besides its own, and would convert the ones it
// misses; a list of those it refuses fails the remux on the ones it misses. A copy of no packet of
// every audio stream into Matroska answers for the build that will write the output, in 12 ms: the
// muxer checks its streams before it writes a packet. Only where it is refused is each stream asked
// about alone.
//
// Measured with ffmpeg 9.0.2 and its master build of 2026-12 (N-130592), on files ffmpeg wrote and on
// MOV files whose sample entry was rewritten: refused by both, pcm_bluray (M2TS), pcm_dvd (MPEG-PS),
// s302m (MPEG-TS), pcm_f32be, pcm_f64be, pcm_s8, adpcm_ima_qt, evrc, smv, ac4 and mpegh_3d_audio (MOV),
// nellymoser (MOV and FLV), the planar and unsigned PCM of a NUT file, and every codec ffmpeg does not
// know.
//
// # WHY AN INPUT OF ITS OWN FOR A LATE STREAM
//
// An MPEG-TS file names its audio streams from its start and gives their parameters in their packets.
// ffmpeg looks for them when it opens the file, over 5 MB or some seconds: the second audio of a
// recording starting 9 s after the video or later had no sample rate, for ffprobe and for the remux
// alike, and failed it ("sample rate not set", exit status 234). An MPEG-PS file names none: such a
// stream was not seen at all, and was missing from the output with status 0.
//
// A longer probe of the original by the remux itself finds them, and keeps in memory all it read to do
// so (2.3 GB for a stream starting 200 s into a file of 90 Mb/s), and a stream alone in its file more
// than 10 s after the video would still be moved to its start, a jump of the timestamps to ffmpeg. The
// probe here keeps nothing (GetStreamsInfosConfig.WholeFile: 35 MB of memory, 0.8 s for that file of
// 2.3 GB in the page cache), and the remux reads the stream from where its first packet is, at the time
// it has in the file (remuxAudio.codecs).
//
// # LIMITS
//
//   - The timestamps of a late stream are taken as the file holds them: in files joined whose
//     timestamps jump before it, it is placed by its own.
//   - A late subtitle stream of an MPEG-PS file is still not seen.
func planRemuxAudio(ctx context.Context, config RemuxSwapVideoConfig, stats FFProbeStats) (plan remuxAudio, err error) {
	plan.streams = slices.Clone(stats.Streams)
	noSound := func(stream *FFProbeBinaryStream) bool {
		return stream.CodecType == "audio" && (stream.SampleRate == "" || stream.SampleRate == "0")
	}
	var format FormatName
	if stats.Format != nil {
		format = stats.Format.Name
	}
	if format == formatMPEGPS || format == formatMPEGTS && slices.ContainsFunc(stats.Streams, noSound) {
		if err = plan.findLate(ctx, config, stats, format, noSound); err != nil {
			return
		}
	}
	// what is left without parameters has no packet to give them
	plan.silent = slices.DeleteFunc(slices.Clone(plan.streams), func(stream *FFProbeBinaryStream) bool { return !noSound(stream) })
	var audio []*FFProbeBinaryStream
	for _, stream := range plan.streams {
		if stream.CodecType == "audio" && !noSound(stream) {
			audio = append(audio, stream)
		}
	}
	if config.EncodeToFLAC {
		// nothing to ask: every stream is decoded, but a late one the caller could not know of,
		// which can be of a lossy codec
		return
	}
	if len(audio) == 0 {
		return
	}
	copied, err := plan.muxerTakes(ctx, config, audio)
	if err != nil || copied {
		return
	}
	for _, stream := range audio {
		if copied, err = plan.muxerTakes(ctx, config, []*FFProbeBinaryStream{stream}); err != nil {
			return
		}
		if copied {
			continue
		}
		encoder := losslessAudioEncoder(stream)
		if encoder == "" {
			plan.refused = append(plan.refused, stream)
			continue
		}
		if plan.encoders == nil {
			plan.encoders = make(map[int]string)
		}
		plan.encoders[stream.Index] = encoder
		plan.converted = append(plan.converted, RemuxAudioConversion{Stream: stream, Encoder: encoder})
	}
	return
}

// losslessAudioEncoder returns the encoder that keeps every sample ffmpeg decodes from an audio stream
// Matroska can not hold, and "" when ffmpeg has no decoder for it (ffprobe then gives no sample format).
//
// FLAC for integers of 16 and 24 bits, as encode does with audio that is PCM: Matroska declares the
// number of channels of a PCM track and not which they are, and the 3.0, 4.0, 5.0(side) or 7.0 of a
// Blu-ray came back as channels of no known place, where FLAC carries them. PCM for the samples FLAC
// does not hold: floating point, integers of 8, 32 and 64 bits.
//
// Measured with both builds (see BENCHMARKS.md, Audio Matroska can not hold): the same samples, rate,
// channels and layout for pcm_bluray and pcm_dvd at 16 and 24 bits, 48, 96 and 192 kHz, mono to 7.1.
// A codec that is not lossless keeps what its decoder gives, in a larger stream.
func losslessAudioEncoder(stream *FFProbeBinaryStream) string {
	switch strings.TrimSuffix(stream.SampleFmt, "p") { // planar or not
	case "u8":
		return "pcm_u8"
	case "s16":
		return "flac"
	case "s32":
		if bits, err := strconv.Atoi(stream.BitsPerRawSample); err == nil && bits > 0 && bits <= 24 {
			return "flac"
		}
		return "pcm_s32le"
	case "s64":
		return "pcm_s64le"
	case "flt":
		return "pcm_f32le"
	case "dbl":
		return "pcm_f64le"
	}
	return ""
}

// RemuxAudioRefused returns the audio streams of a file, given its probe, that RemuxSwapVideo leaves
// out because Matroska can not hold their codec and ffmpeg can not decode it: AC-4 or MPEG-H 3D Audio,
// for two. For a caller to say so before a long run. A stream without parameters is not asked about:
// telling one that starts late from one that is empty takes reading the file (see planRemuxAudio).
func RemuxAudioRefused(ctx context.Context, path string, stats FFProbeStats, debug func(msg string)) ([]*FFProbeBinaryStream, error) {
	stats.Format = nil // no search for late streams
	plan, err := planRemuxAudio(ctx, RemuxSwapVideoConfig{OriginalFile: path, Debug: debug}, stats)
	return plan.refused, err
}

// findLate looks through the whole file for the audio streams its first probe gave no parameters for,
// or did not see, and puts them in the plan. An audio stream found nowhere keeps the parameters it
// does not have.
func (plan *remuxAudio) findLate(ctx context.Context, config RemuxSwapVideoConfig, stats FFProbeStats, format FormatName, noSound func(*FFProbeBinaryStream) bool) error {
	failed := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("failed to look for the audio of the original file starting late: %w", err))
		}
		return nil
	}
	whole, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.OriginalFile, WholeFile: true, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return failed(err)
	}
	for _, stream := range whole.Streams {
		if stream.CodecType != "audio" || noSound(stream) {
			continue
		}
		at := slices.IndexFunc(plan.streams, func(known *FFProbeBinaryStream) bool { return known.ID == stream.ID })
		if at >= 0 && !noSound(plan.streams[at]) {
			continue
		}
		start, known := whole.StreamStartInFile(stream)
		if !known {
			continue
		}
		late := remuxLateAudio{stream: stream, start: start}
		if format == formatMPEGTS {
			late.offset, err = firstPacketOffset(ctx, config, stream)
			late.offset = max(0, late.offset-lateAudioMargin)
		} else {
			late.offset, err = programStreamOffset(ctx, config.OriginalFile, stream.ID)
		}
		if err != nil {
			if err = failed(err); err != nil {
				return err
			}
			continue
		}
		if at >= 0 {
			stream.Index = plan.streams[at].Index
			plan.streams[at] = stream
		} else {
			stream.Index = len(plan.streams)
			plan.streams = append(plan.streams, stream)
		}
		plan.late = append(plan.late, late)
	}
	return nil
}

// firstPacketOffset returns where the first packet of a stream is in the original file, ffprobe
// reading it up to there.
func firstPacketOffset(ctx context.Context, config RemuxSwapVideoConfig, stream *FFProbeBinaryStream) (int64, error) {
	args := []string{"-loglevel", "error", "-select_streams", strconv.Itoa(stream.Index), "-show_entries", "packet=pos",
		"-print_format", "json", "-read_intervals", "%+#1", config.OriginalFile}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Look for a late audio stream with: %s", getPrintableCMDLine(FFProbeBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFProbeBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("error during %s execution: %w\n%s\n%s", FFProbeBinary, err, stderr.String(), getPrintableCMDLine(FFProbeBinary, args))
	}
	var report struct {
		Packets []struct {
			Pos string `json:"pos"`
		} `json:"packets"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return 0, fmt.Errorf("error parsing %s output: %w", FFProbeBinary, err)
	}
	if len(report.Packets) == 0 {
		return 0, fmt.Errorf("%s lists no packet of stream %d", FFProbeBinary, stream.Index)
	}
	return strconv.ParseInt(report.Packets[0].Pos, 10, 64)
}

// programStreamOffset returns where the first packet of a stream of an MPEG-PS file is, read here:
// ffprobe lists no packet of a stream it did not know when it opened the file. id is the one ffprobe
// gives the stream: 0x100 and the id of its packets, or, for a stream carried in private stream 1
// (0xbd), the byte its payload starts with (0x80 for AC-3, 0xa0 for LPCM).
func programStreamOffset(ctx context.Context, path, id string) (int64, error) {
	wanted, err := strconv.ParseUint(id, 0, 16)
	if err != nil {
		return 0, fmt.Errorf("stream id %q: %w", id, err)
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<20)
	var offset int64
	for packets := 0; ; {
		// a packet: 00 00 01, its id, its length on two bytes, its header, its payload
		head, err := reader.Peek(6)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("no packet of stream %s found", id)
			}
			return 0, err
		}
		skip := 1 // not on a packet: looked for byte by byte
		if head[0] == 0 && head[1] == 0 && head[2] == 1 && head[3] >= 0xb9 {
			switch code := head[3]; code {
			case 0xb9: // the end of a program, another one following it in files joined
				skip = 4
			case 0xba: // a pack header, whose length depends on the version and on its stuffing
				skip = 12
				if head[4]&0xc0 == 0x40 {
					if head, err = reader.Peek(14); err == nil {
						skip = 14 + int(head[13]&7)
					}
				}
			default:
				skip = 6 + int(binary.BigEndian.Uint16(head[4:]))
				packet, _ := reader.Peek(skip) // short at the end of a truncated file
				if wanted == 0x100|uint64(code) || code == 0xbd && len(packet) > 6 && wanted == programStreamSubstream(packet[6:]) {
					return offset, nil
				}
			}
			if packets++; packets%4096 == 0 && ctx.Err() != nil {
				return 0, ctx.Err()
			}
		}
		n, _ := reader.Discard(skip) // the end of the file is met by the next Peek
		offset += int64(n)
	}
}

// programStreamSubstream returns the first byte of the payload of a packet of private stream 1, given
// what follows its length: which stream it is of. 0, no stream's, for a packet too short to hold one.
func programStreamSubstream(packet []byte) uint64 {
	at := 0
	if packet[0]&0xc0 == 0x80 && len(packet) > 2 { // MPEG-2: flags, then the length of the rest of the header
		at = 3 + int(packet[2])
	} else { // MPEG-1: stuffing, the size of the decoder's buffer, the timestamps
		for at < len(packet) && packet[at] == 0xff {
			at++
		}
		if at < len(packet) && packet[at]&0xc0 == 0x40 {
			at += 2
		}
		if at < len(packet) {
			switch packet[at] & 0xf0 {
			case 0x20:
				at += 5
			case 0x30:
				at += 10
			default:
				at++
			}
		}
	}
	if at >= len(packet) {
		return 0
	}
	return uint64(packet[at])
}

// muxerTakes tells whether ffmpeg's Matroska muxer takes a copy of audio streams of the original file,
// all together, given no packet. What it writes goes to the null device and not to a pipe: the AAC of
// an MPEG-TS file gives its parameters with its first packet, which the muxer accepts only of a file
// it can come back in to write them, and takes the null device for (Linux, and NUL on Windows).
func (plan *remuxAudio) muxerTakes(ctx context.Context, config RemuxSwapVideoConfig, audio []*FFProbeBinaryStream) (bool, error) {
	args := []string{"-loglevel", "error", "-nostdin", "-i", config.OriginalFile}
	args = append(args, plan.inputs(config.OriginalFile)...)
	for _, stream := range audio {
		args = append(args, "-map", plan.specifier(stream, 1))
	}
	args = append(args, "-c", "copy", "-t", "0", "-f", "matroska", "-y", os.DevNull)
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Check that Matroska holds the audio with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil && config.Debug != nil {
		config.Debug(fmt.Sprintf("It does not: %s\n%s", err, strings.TrimSpace(stderr.String())))
	}
	return err == nil, nil
}

// inputs returns the inputs of the late streams, then those of the streams read apart, to follow the
// ones ffmpeg is given.
func (plan *remuxAudio) inputs(path string) (args []string) {
	for _, late := range plan.late {
		if plan.placed {
			args = append(args, "-bsf:i:"+late.stream.ID, placedBSF(late.start))
		}
		args = append(args, late.input(path)...)
	}
	for _, input := range plan.apart {
		args = append(args, input.args...)
	}
	return
}

// specifier returns what -map names a stream of the original by: its index in the first input, for a
// late one its id in its own input, the late ones numbered from firstLate, or its name in the input
// readApart gave it, those numbered from there on.
func (plan *remuxAudio) specifier(stream *FFProbeBinaryStream, firstLate int) string {
	for i, late := range plan.late {
		if late.stream == stream {
			return fmt.Sprintf("%d:i:%s", firstLate+i, stream.ID)
		}
	}
	for i, input := range plan.apart {
		if name, holds := input.streams[stream]; holds {
			return strconv.Itoa(firstLate+len(plan.late)+i) + ":" + name
		}
	}
	return "0:" + strconv.Itoa(stream.Index)
}

// firstInput returns the probe of the original without the streams its first input does not give the
// output: the late ones, read from inputs of their own, and those without sound, whose start ffprobe
// makes up.
func (plan *remuxAudio) firstInput(stats FFProbeStats) FFProbeStats {
	stats.Streams = slices.DeleteFunc(slices.Clone(plan.streams), func(stream *FFProbeBinaryStream) bool {
		return slices.Contains(plan.silent, stream) ||
			slices.ContainsFunc(plan.late, func(late remuxLateAudio) bool { return late.stream == stream })
	})
	return stats
}

// holds tells whether the output holds an audio stream of the original.
func (plan *remuxAudio) holds(stream *FFProbeBinaryStream) bool {
	return !slices.Contains(plan.refused, stream) && !slices.Contains(plan.silent, stream)
}

// leftOutMaps returns the options taking back from -map 0 the audio streams left out.
func (plan *remuxAudio) leftOutMaps() (args []string) {
	for _, stream := range slices.Concat(plan.refused, plan.silent) {
		args = append(args, "-map", "-0:"+strconv.Itoa(stream.Index))
	}
	return
}

// maps returns the options mapping the streams of the original the output holds one by one, in their
// order. Needed for a stream that comes from another input than the first: mapped after a -map 0, it
// would be the last track of the output whatever its place in the original.
func (plan *remuxAudio) maps() (args []string) {
	for _, stream := range plan.streams {
		if remuxKeeps(stream) && plan.holds(stream) {
			args = append(args, "-map", plan.specifier(stream, 2)) // the original and the new video come first
		}
	}
	return
}

// flacArgs returns the options encoding streams of the output to FLAC, those of the specifier given.
func flacArgs(specifier string) []string {
	return []string{"-c:" + specifier, "flac", "-compression_level:" + specifier, strconv.Itoa(FLACCompressionMax),
		"-exact_rice_parameters:" + specifier, strconv.Itoa(FLACExactRiceParams)}
}

// codecs returns the options of the audio of the output beside the one of all its streams (copied, or
// encoded to FLAC): the encoder of each stream converted, and the place of each late one. The <n> of
// -c:a:<n> counts the audio streams of the output, which are the original's in their order, those left
// out not counted.
//
// A late stream is placed by its first packet, wherever ffmpeg puts it: at the time it has in the
// file. An offset given to its input (-itsoffset) places it as well up to 10 s, the jump beyond which
// ffmpeg takes a timestamp for a discontinuity and closes it. It is placed on its input where the
// streams of the remux are read apart (see readApart): ffmpeg then reads it in step with the others,
// where placed on the output it is read as if it started with the file, and kept in memory for as long
// as it starts late.
func (plan *remuxAudio) codecs(encodeToFLAC bool) (args []string) {
	n := 0
	for _, stream := range plan.streams {
		if stream.CodecType != "audio" || !plan.holds(stream) {
			continue
		}
		specifier := "a:" + strconv.Itoa(n)
		n++
		switch encoder := plan.encoders[stream.Index]; encoder {
		case "":
		case "flac":
			args = append(args, flacArgs(specifier)...)
		default:
			args = append(args, "-c:"+specifier, encoder)
		}
		for _, late := range plan.late {
			if late.stream != stream {
				continue
			}
			if encodeToFLAC && !strings.HasPrefix(string(stream.CodecName), "pcm_") {
				args = append(args, "-c:"+specifier, "copy") // the caller asked for its PCM, not knowing of this one
			}
			if !plan.placed {
				args = append(args, "-bsf:"+specifier, placedBSF(late.start))
			}
		}
	}
	return
}
