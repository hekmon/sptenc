package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	silent    []*FFProbeBinaryStream // left out: without a packet
	unread    []*FFProbeBinaryStream // left out: its packets could not be looked for
	streams   []*FFProbeBinaryStream // the streams of the original, those its first probe missed added
	apart     []remuxApart           // the inputs of the streams read apart (see readApart)
	placed    bool                   // the late streams are placed by their inputs, and not by the output
	empty     []*FFProbeBinaryStream // those of them without a packet, attachments included
}

// remuxLateAudio is an audio stream of the original file whose first packet ffmpeg does not meet when
// it opens the file (see planRemuxAudio).
type remuxLateAudio struct {
	stream    *FFProbeBinaryStream
	specifier string        // what names it in its input
	carrier   string        // what names there the stream carrying it, empty for none (see carrierOf)
	offset    int64         // in the file, where its input is read from
	start     time.Duration // of its first packet, after the start of the file
}

// input returns the options of the input a late stream is read from, the original file given last.
// Its video is given a decoder that takes no packet of a file (wrapped_avframe, ffmpeg's own frames
// passed around): read from the middle of a group of pictures, the video's own decoder, which ffmpeg
// runs to probe the file, printed errors about pictures nothing here reads ("non-existing PPS 0
// referenced"). Another MP2 stream it starts in the middle of can still have its decoder print one or
// two ("Header missing"): nothing is lost.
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
//   - Converted when ffmpeg's Matroska muxer refuses it and ffmpeg decodes it, every decoded sample
//     kept (losslessAudioEncoder).
//   - Left out, and told, when ffmpeg can not decode it either (refused), when it has no packet
//     (silent), or when its packets could not be looked for (unread).
//
// beforeRun is for a caller telling what will be left out before a long run: what is only read for the
// place of a stream, or for one the file does not name as audio, is not read. The error is the context's
// alone: what can not be read is said through RuntimeError.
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
// about alone. A check that could not be started, or was killed, is no answer, and is said: the audio is
// copied, a conversion losing what the copy keeps. On Windows a process killed ends with status 1, a
// refusal's.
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
// # WHICH FILES ARE READ WHOLE ONCE MORE
//
// An MPEG-PS file always, and an MPEG-TS file (M2TS included) one of whose streams ffmpeg met no packet
// of: an audio stream without a sampling rate, or a stream of no type it knows, which DTS and TrueHD
// starting late are to it (stream types 0x82 and 0x83, told by their packets) and the private sections of
// a broadcast too. Those cost that read for nothing: the types that are sections could be told apart, a
// table of our own to keep against the uses private types are put to. Opus alone in its file has its
// parameters from the tables: the file is read up to its first packet (findLateKnown).
//
// # A STREAM WITHOUT A SAMPLING RATE
//
// Without one for lack of a packet, or for lack of a decoder: ffmpeg gives none to the 20-bit PCM of a
// Blu-ray, which it does not decode, nor 9.0.2 to AC-4 in MPEG-TS. Its packets tell (sortWithoutRate):
// the second was said to hold no sound, and its loss passed for nothing.
//
// # LIMITS
//
//   - The timestamps of a late stream are taken as the file holds them: in files joined whose
//     timestamps jump before it, it is placed by its own.
//   - A FLAC stream has the blocks of the packets it is converted from, 360 samples for an M2TS
//     file of ffmpeg's, and is larger for it; so has the FLAC of the PCM of a Matroska file. Longer
//     ones (the asetnsamples filter) join the samples on both sides of a hole and misplace them.
//   - A late subtitle stream of an MPEG-PS file is still not seen.
func planRemuxAudio(ctx context.Context, config RemuxSwapVideoConfig, stats FFProbeStats, beforeRun bool) (plan remuxAudio, err error) {
	plan.streams = slices.Clone(stats.Streams)
	var format FormatName
	if stats.Format != nil {
		format = stats.Format.Name
	}
	noSound := (*FFProbeBinaryStream).withoutRate
	var whole FFProbeStats
	if format == formatMPEGPS && !beforeRun || format == formatMPEGTS && slices.ContainsFunc(stats.Streams, func(stream *FFProbeBinaryStream) bool {
		return noSound(stream) || stream.unknownType() && !beforeRun
	}) {
		if whole, err = plan.findLate(ctx, config, format); err != nil {
			return
		}
	}
	if err = plan.sortWithoutRate(ctx, config, stats, whole); err != nil {
		return
	}
	if format == formatMPEGTS && !beforeRun {
		if err = plan.findLateKnown(ctx, config, stats); err != nil {
			return
		}
	}
	var audio []*FFProbeBinaryStream
	for _, stream := range plan.streams {
		if stream.CodecType == "audio" && !noSound(stream) && plan.holds(stream) {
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
// out because Matroska can not hold their codec and ffmpeg can not decode it: AC-4, MPEG-H 3D Audio, the
// 20-bit PCM of a Blu-ray. For a caller to say so before a long run. An MPEG-TS file with an audio
// stream without parameters is read whole for it, reading being called first: one that starts late is
// kept, and is told from one ffmpeg reads nothing of by its packets. The streams the file does not name
// (see planRemuxAudio) are not looked for here.
func RemuxAudioRefused(ctx context.Context, path string, stats FFProbeStats, reading func(), debug func(msg string)) ([]*FFProbeBinaryStream, error) {
	plan, err := planRemuxAudio(ctx, RemuxSwapVideoConfig{OriginalFile: path, WholeFileRead: reading, Debug: debug}, stats, true)
	return plan.refused, err
}

// withoutRate tells whether a stream is an audio one ffprobe gives no sampling rate, which its packets
// give: it met none, or can not read them.
func (stream *FFProbeBinaryStream) withoutRate() bool {
	return stream.CodecType == "audio" && (stream.SampleRate == "" || stream.SampleRate == "0")
}

// planFailed gives back the cancellation of the run, and says any other error.
func planFailed(ctx context.Context, config RemuxSwapVideoConfig, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to look for the audio of the original file that starts late: %w", err))
	}
	return nil
}

// findLate looks through the whole file for the audio streams its first probe gave no parameters for, no
// type, or did not see, and puts them in the plan. It returns what it read of the file, nothing when it
// could not. A stream without parameters there either has the start it gives, its first packet's.
func (plan *remuxAudio) findLate(ctx context.Context, config RemuxSwapVideoConfig, format FormatName) (whole FFProbeStats, err error) {
	if config.WholeFileRead != nil {
		config.WholeFileRead()
	}
	if whole, err = GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: config.OriginalFile, WholeFile: true, Debug: config.Debug, RuntimeError: config.RuntimeError}); err != nil {
		for _, stream := range plan.streams {
			if stream.withoutRate() {
				plan.unread = append(plan.unread, stream)
			}
		}
		return FFProbeStats{}, planFailed(ctx, config, err)
	}
	order := make(map[*FFProbeBinaryStream]int) // of the streams of the plan in the whole file
	for i, stream := range whole.Streams {
		at := plan.sameStream(whole.Streams, i)
		if stream.CodecType != "audio" || at >= 0 && !plan.streams[at].withoutRate() && !plan.streams[at].unknownType() {
			// not looked for: a stream of no type here that is no audio keeps none, as the remux reads it
			if at >= 0 {
				order[plan.streams[at]] = i
			}
			continue
		}
		index := stream.Index
		if at >= 0 {
			stream.Index = plan.streams[at].Index
			plan.streams[at] = stream
		} else {
			stream.Index = len(plan.streams)
			plan.streams = append(plan.streams, stream)
		}
		order[stream] = i
		if stream.withoutRate() {
			continue
		}
		late := remuxLateAudio{stream: stream, specifier: "i:" + stream.ID}
		var known bool
		if late.start, known = whole.StreamStartInFile(stream); !known {
			err = fmt.Errorf("no start known for stream %d", index)
		} else if format == formatMPEGTS {
			if slices.ContainsFunc(whole.Streams, func(other *FFProbeBinaryStream) bool { return other != stream && other.ID == stream.ID }) {
				late.specifier = strconv.Itoa(index)
				late.carrier = carrierOf(whole.Streams, i)
			}
			var packet *firstPacket
			if packet, err = readFirstPacket(ctx, config.OriginalFile, strconv.Itoa(index), config.Debug); err == nil && packet == nil {
				err = fmt.Errorf("%s lists no packet of stream %d", FFProbeBinary, index)
			}
			if err == nil {
				late.offset = max(0, packet.position-lateAudioMargin)
			}
		} else {
			late.offset, err = programStreamOffset(ctx, config.OriginalFile, stream.ID)
		}
		if err != nil {
			if err = planFailed(ctx, config, err); err != nil {
				return
			}
			plan.unread = append(plan.unread, stream)
			continue
		}
		plan.late = append(plan.late, late)
	}
	if len(plan.late) > 0 {
		// An MPEG-PS file names no stream: the first probe can meet one starting late at the end of the
		// file, which it reads for its length, and not another starting before it.
		slices.SortStableFunc(plan.streams, func(a, b *FFProbeBinaryStream) int { return order[a] - order[b] })
	}
	return
}

// sameStream returns the place in the plan of a stream of another probe of the same file, -1 when it is
// not there: the stream of its id, the second of an id being the second there. The TrueHD of a Blu-ray
// and its AC-3 core are two streams of one id.
func (plan *remuxAudio) sameStream(streams []*FFProbeBinaryStream, i int) int {
	before := 0
	for _, stream := range streams[:i] {
		if stream.ID == streams[i].ID {
			before++
		}
	}
	return slices.IndexFunc(plan.streams, func(known *FFProbeBinaryStream) bool {
		if known.ID != streams[i].ID {
			return false
		}
		before--
		return before < 0
	})
}

// carrierOf returns the index, as -map takes it, of the stream that carries another one of its file, the
// one of its id before it, and nothing for a stream with an id of its own: the TrueHD of a Blu-ray for
// its AC-3 core. ffmpeg gives no packet of the core where nothing maps the TrueHD: the track came out
// empty, status 0. What takes the core alone from an input maps the TrueHD to the output that writes
// nothing (see startArgs).
func carrierOf(streams []*FFProbeBinaryStream, i int) string {
	at := slices.IndexFunc(streams, func(stream *FFProbeBinaryStream) bool { return stream.ID == streams[i].ID })
	if streams[i].ID == "" || at == i {
		return ""
	}
	return strconv.Itoa(at)
}

// sortWithoutRate puts the audio streams without a sampling rate among those left out: refused when they
// have packets, which ffmpeg then can not decode (the 20-bit PCM of a Blu-ray, AC-4 in an MPEG-TS file
// for ffmpeg 9.0.2), silent when they have none, unread when that could not be told. whole is what
// findLate read, nothing where it did not.
func (plan *remuxAudio) sortWithoutRate(ctx context.Context, config RemuxSwapVideoConfig, stats, whole FFProbeStats) (err error) {
	var atStart []int // the streams having a packet in the first seconds of the file
	listed := false
	for _, stream := range plan.streams {
		if !stream.withoutRate() || !plan.holds(stream) {
			continue
		}
		var found bool
		if whole.Format == nil {
			// another container: read up to that packet, whole for a stream without one
			var packet *firstPacket
			packet, err = readFirstPacket(ctx, config.OriginalFile, strconv.Itoa(stream.Index), config.Debug)
			found = packet != nil
		} else if start, known := whole.StreamStartInFile(stream); known && start > time.Microsecond {
			found = true
		} else {
			// The start of the file is its own, or is given to a stream without a packet: the file has
			// been read whole once, its start tells.
			if !listed {
				atStart, err = streamsAtStart(ctx, config)
				listed = err == nil
			}
			found = slices.Contains(atStart, stream.Index)
		}
		switch {
		case err != nil:
			if err = planFailed(ctx, config, err); err != nil {
				return
			}
			plan.unread = append(plan.unread, stream)
		case found:
			plan.refused = append(plan.refused, stream)
		default:
			plan.silent = append(plan.silent, stream)
		}
	}
	return
}

// findLateKnown puts in the plan the Opus of an MPEG-TS file that starts late with no other audio before
// it: the tables of the file give its parameters, and ffprobe gives it the start of the file, where it met
// none of its packets. Read from the remux's first input it was moved to the start of the file from beyond
// 10 s, a jump of the timestamps to ffmpeg. An audio stream of another codec there has packets near the
// start, which gave its parameters, and keeps the Opus in its place: nothing is read then.
func (plan *remuxAudio) findLateKnown(ctx context.Context, config RemuxSwapVideoConfig, stats FFProbeStats) error {
	var late []remuxLateAudio
	for _, stream := range plan.firstInput(stats).Streams {
		if stream.CodecType != "audio" || !plan.holds(stream) {
			continue
		}
		if stream.CodecName != "opus" {
			return nil
		}
		packet, err := readFirstPacket(ctx, config.OriginalFile, strconv.Itoa(stream.Index), config.Debug)
		if err != nil {
			return planFailed(ctx, config, err)
		}
		if packet == nil {
			continue
		}
		stats.startFromPacket(stream, *packet)
		start, known := stats.StreamStartInFile(stream)
		if !known || start <= remuxAudioLag {
			return nil
		}
		late = append(late, remuxLateAudio{stream: stream, specifier: "i:" + stream.ID, start: start, offset: max(0, packet.position-lateAudioMargin)})
	}
	plan.late = append(plan.late, late...)
	return nil
}

// moveStart moves the start of the file, given its probe, to the first stream ffmpeg can map where only
// audio without a sampling rate starts with it. No output takes such a stream ("sample rate not set",
// the null one included), so nothing holds the start of an MPEG-TS or an MPEG-PS file there, which
// ffmpeg counts from the first stream mapped (see remuxStartArgs).
func (plan *remuxAudio) moveStart(stats *FFProbeStats) {
	if stats.Format == nil || stats.Format.Name != formatMPEGTS && stats.Format.Name != formatMPEGPS {
		return
	}
	var first *FFProbeBinaryStream
	var by time.Duration
	for _, stream := range plan.streams {
		if start, known := stats.StreamStartInFile(stream); known && !stream.withoutRate() && (first == nil || start < by) {
			first, by = stream, start
		}
	}
	if by <= time.Microsecond {
		return
	}
	format := *stats.Format
	format.StartTime = first.StartTime
	stats.Format = &format
	for i := range plan.late {
		plan.late[i].start -= by
	}
}

// streamsAtStart returns the index of the streams that have a packet in the first 5 seconds of the
// original file.
func streamsAtStart(ctx context.Context, config RemuxSwapVideoConfig) (streams []int, err error) {
	output, err := runFFProbe(ctx, []string{"-loglevel", "error", "-show_entries", "packet=stream_index", "-of", "csv=p=0", "-read_intervals", "%+5", config.OriginalFile},
		"Look for the audio at the start with", config.Debug)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Fields(string(output)) {
		index, err := strconv.Atoi(strings.TrimRight(line, ","))
		if err != nil {
			return nil, fmt.Errorf("unreadable line in the packets of %s: %q", config.OriginalFile, line)
		}
		if !slices.Contains(streams, index) {
			streams = append(streams, index)
		}
	}
	return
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
// it can come back in to write them, and takes the null device for (/dev/null on Linux, NUL with an
// ffmpeg 9.1 for Windows; refused into a pipe). A check that was killed is no answer: taken for a
// refusal, it turned the AAC and the DTS of a Matroska file into pcm_f32le.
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
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || !exit.Exited()) {
		// not started, or killed: no answer
		if config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("failed to check that Matroska holds the audio of the original file, which is copied: %w", err))
		}
		return true, nil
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
			args = append(args, "-bsf:"+late.specifier, placedBSF(late.start))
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
			return strconv.Itoa(firstLate+i) + ":" + late.specifier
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
		return slices.Contains(plan.silent, stream) || slices.Contains(plan.unread, stream) ||
			slices.ContainsFunc(plan.late, func(late remuxLateAudio) bool { return late.stream == stream })
	})
	return stats
}

// holds tells whether the output holds an audio stream of the original.
func (plan *remuxAudio) holds(stream *FFProbeBinaryStream) bool {
	return !slices.Contains(plan.refused, stream) && !slices.Contains(plan.silent, stream) && !slices.Contains(plan.unread, stream)
}

// leftOutMaps returns the options taking back from -map 0 the audio streams left out.
func (plan *remuxAudio) leftOutMaps() (args []string) {
	for _, stream := range slices.Concat(plan.refused, plan.silent, plan.unread) {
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
