package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// CountVideoPacketsConfig holds the configuration of CountVideoPackets.
type CountVideoPacketsConfig struct {
	Path  string
	Debug func(msg string)
}

// VideoPacketCount is what CountVideoPackets reads of the packets of a video stream.
type VideoPacketCount struct {
	// Packets is the number of packets of the stream, as -count_packets counts them.
	Packets int
	// BeforeStart is how many of them have a presentation timestamp before the start of the
	// stream: the start of the edit list in MP4 (ffprobe's start_pts), the presentation timestamp of
	// its first packet in decode order that is presented otherwise (see CountVideoPackets).
	BeforeStart int
	// NoTimestamp is how many of them have no presentation timestamp. They are counted in Packets
	// and never in BeforeStart.
	NoTimestamp int
	// NoTimestampFromKeyframe is how many of those come, in decode order, at or after the first
	// packet flagged as a keyframe (none in a stream holding no keyframe): those ffmpeg's stream copy
	// keeps (see BeforeKeyframe).
	NoTimestampFromKeyframe int
	// Discarded is how many of them are flagged as discarded (ffprobe's D): the packets an MP4 edit
	// list hides, which the decoder of the file drops (AV_PKT_FLAG_DISCARD, set by the mov demuxer
	// alone among the demuxers of libavformat 9.0.2, and honored by libavcodec's decode.c).
	Discarded int
	// FirstIsKeyframe tells whether the first packet, in decode order, is flagged as a keyframe
	// (see VideoStartsOnKeyframe).
	FirstIsKeyframe bool
	// BeforeKeyframe is how many of them come, in decode order, before the first one flagged as a
	// keyframe (all of them in a stream holding none): those ffmpeg's stream copy leaves out of
	// its output without -copyinkf (of_streamcopy, fftools/ffmpeg_mux.c).
	BeforeKeyframe int
	// MovDemuxer tells that the mov demuxer read the file, as it reads MP4 and MOV files (see WHY A
	// START THE MOV DEMUXER GIVES IS KEPT).
	MovDemuxer bool
	// Timestamps are the presentation timestamps of the packets that have one, in decode order, those
	// flagged discarded included, counted in TimeBase, the video's time base as ffprobe gives it.
	Timestamps []int64
	TimeBase   string
	// DiscardedAfterEnd is how many packets flagged discarded (D, as the mov demuxer flags the
	// packets its edit list hides) are presented after the last presented picture, the packets an
	// edit list ending before the media hides at the end of the video (see WHY THE PACKETS AN EDIT
	// LIST HIDES AT THE END).
	DiscardedAfterEnd int
}

// CountVideoPackets lists the packets of the first video stream of a file that is not a cover
// (V:0), the whole file read and nothing decoded, as -count_packets reads it: how many there are,
// how many are presented before the start of the stream, how many have no presentation timestamp
// (and how many of those come from the first keyframe on), how many are flagged as discarded,
// whether the first one is a keyframe and how many come before the first keyframe. A file whose
// video holds no packet is an error.
//
// # WHY THE PACKETS BEFORE THE START
//
// A packet presented before the start of its video decodes to no frame alone, or is hidden by an MP4
// edit list, and is written by a stream copy all the same. Three kinds were met, each on the frame
// grid right before the first packet: the leading pictures of a file whose first packet is a CRA
// picture (a stream copy of an open-GOP HEVC stream cut on its keyframes by ffmpeg's segment muxer, 1
// to 3 per file), some of the packets of a stream copy cut between two keyframes with the packets
// before the first one kept (2 of its 12 on an H.264 stream with two B-frames), and the packets an MP4
// edit list hides (an MP4 cut by ffmpeg -ss before its input, its first packet a keyframe 0.4 s before
// the edit, starts its video at 0 and holds 9 of its 144 packets before it).
//
// The start is the presentation timestamp of the first packet in decode order that is presented (see
// firstPresented), not ffprobe's start_pts: libavformat gives a short Matroska video the start of its
// file, the earliest of its other streams', or none (fill_all_stream_timings, libavformat/demux.c of
// 9.0.2), as it did segments of 1 to 7 packets cut with their AAC audio, their first packet presented
// 44 ms before that start or 49 ms after it. A start the mov demuxer gives is the exception.
//
// # WHY A START THE MOV DEMUXER GIVES IS KEPT
//
// The mov demuxer, which reads MP4 and MOV files, sets the start of every video stream holding a
// packet itself, from its edit list (the sum of its empty edits, mov_fix_index) or else from its first
// packet (mov_build_index, libavformat/mov.c of 9.0.2), and the first presented packet of an MP4 cut
// by an input seek can be a P picture presented after a B picture presented at that start (1.1 s into 6
// s of H.264 at 24000/1001, a keyframe every 24 frames: packets at -1584, 416, -912, 0 and 1760 in
// 1/16000, the first and third discarded): read from that packet, the picture at 0 was counted before
// the start. The demuxer is told by its name in ffprobe's report (format_name,
// "mov,mp4,m4a,3gp,3g2,mj2").
//
// # WHY AN EDIT LIST OF SEVERAL EDITS IS AN ERROR
//
// Each edit of an MP4 edit list moves the packets it shows by its own time (mov_fix_index), and a
// packet two edits show is listed twice: a file so made is not its packets one after the other, and a
// stream copy writes the packets each edit hides between them. Three MP4 files of 6 s of H.264 at
// 24000/1001 whose edit list was rewritten into two edits (the first 3 s shown twice, the first 2 s
// shown twice, 2 s from 0 then 2 s from 3.003 s) were merged with the clip whole with status 0 into
// 338, 290 and 289 frames where the two files show 288, 240 and 240. They are told by a second listing,
// the edit list ignored (-ignore_editlist 1): each packet is paired with itself by its byte position
// (pos), and one edit moves them all by one time, but the first presented one, which the demuxer
// shows from the start of the edit when the edit starts inside it. One time moved them on 1,662 MP4
// files of one edit.
//
// # WHY THE PACKETS AN EDIT LIST HIDES AT THE END
//
// An edit list can end before the media, as one rewritten to trim a file at its end without
// re-encoding it: the mov demuxer then reads the packets after its end up to the next keyframe (and
// one more where the video reorders its pictures) and flags them to be discarded (mov_fix_index,
// libavformat/mov.c of 9.0.2). Played alone the file shows none of them, but a stream copy writes
// them: 6 s of H.264 with two B-frames at 24000/1001 remuxed to MP4 and its edit list ended at 2 s
// lists 73 packets, 25 of them flagged and presented after its last picture, 48 shown. They are
// counted apart (DiscardedAfterEnd), the concat command refusing such a file (see
// concatHiddenEndRefusal in sptenc's concat command). None of 17,423 MP4 files
// written by ffmpeg (cuts, segments and merges of synthetic clips) held such a packet.
//
// # WHY ONE LIST AND NOT -COUNT_PACKETS
//
// The count and the timestamps come from the same read of the file, the one -count_packets made:
// the stream's start and the first packet's flag are printed with the packets.
func CountVideoPackets(ctx context.Context, config CountVideoPacketsConfig) (count VideoPacketCount, err error) {
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	report, err := listVideoPackets(ctx, config, false)
	if err != nil {
		return
	}
	count, listing, err := parseVideoPacketCount(report)
	if err != nil {
		err = fmt.Errorf("%w: %s", err, config.Path)
		return
	}
	if listing.mov && len(count.Timestamps) >= 2 {
		if report, err = listVideoPackets(ctx, config, true); err != nil {
			return
		}
		var raw packetListing
		if raw, err = parsePacketListing(report); err != nil {
			err = fmt.Errorf("%w: %s", err, config.Path)
			return
		}
		if err = severalEdits(listing, raw.packets); err != nil {
			err = fmt.Errorf("%w: %s", err, config.Path)
			return
		}
	}
	return
}

// listVideoPackets runs the ffprobe listing of CountVideoPackets, the mov demuxer told to ignore the
// file's edit list where ignoreEditList is set, and returns its report.
func listVideoPackets(ctx context.Context, config CountVideoPacketsConfig, ignoreEditList bool) (report []byte, err error) {
	args := []string{"-loglevel", "error"}
	if ignoreEditList {
		args = append(args, "-ignore_editlist", "1")
	}
	args = append(args, "-select_streams", "V:0", "-show_entries", "format=format_name:stream=start_pts,time_base:packet=pts,flags,pos",
		"-print_format", "json", config.Path)
	if config.Debug != nil {
		listed := "the video packets"
		if ignoreEditList {
			listed = "the video packets without the edit list"
		}
		config.Debug(fmt.Sprintf("List %s with: %s", listed, getPrintableCMDLine(FFProbeBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFProbeBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFProbeBinary, err, getPrintableCMDLine(FFProbeBinary, args))
		return
	}
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s\n%s", FFProbeBinary, err, stderr.String(), getPrintableCMDLine(FFProbeBinary, args))
		return
	}
	return stdout.Bytes(), nil
}

// packetListing is a report of CountVideoPackets: the packets in decode order, the video's start
// (nil when ffprobe gives none) and time base, and whether the mov demuxer read the file.
type packetListing struct {
	packets  []reportedPacket
	start    *int64
	timeBase string
	mov      bool
}

// parsePacketListing reads a report of CountVideoPackets. A report without a packet is an error.
func parsePacketListing(report []byte) (listing packetListing, err error) {
	var parsed struct {
		Packets []reportedPacket `json:"packets"`
		Streams []struct {
			StartPTS *int64 `json:"start_pts"`
			TimeBase string `json:"time_base"`
		} `json:"streams"`
		Format struct {
			FormatName string `json:"format_name"`
		} `json:"format"`
	}
	if err = json.Unmarshal(report, &parsed); err != nil {
		err = fmt.Errorf("error parsing %s output: %w", FFProbeBinary, err)
		return
	}
	if len(parsed.Packets) == 0 {
		err = fmt.Errorf("%s lists no packet of the video", FFProbeBinary)
		return
	}
	listing.packets = parsed.Packets
	if len(parsed.Streams) > 0 {
		listing.start, listing.timeBase = parsed.Streams[0].StartPTS, parsed.Streams[0].TimeBase
	}
	listing.mov = slices.Contains(strings.Split(parsed.Format.FormatName, ","), "mov")
	return
}

// parseVideoPacketCount reads the report of CountVideoPackets: the packets in decode order, each
// with its presentation timestamp (absent for a packet without one, which is counted, in
// NoTimestamp, and in NoTimestampFromKeyframe from the first keyframe on, and never before the
// start) and its flags (a keyframe, a packet discarded), the stream with its start (absent when
// unknown) and its time base, and the name of the file's demuxer. It returns the report read too, for
// the second listing of CountVideoPackets.
func parseVideoPacketCount(report []byte) (count VideoPacketCount, listing packetListing, err error) {
	if listing, err = parsePacketListing(report); err != nil {
		return
	}
	count.MovDemuxer, count.TimeBase = listing.mov, listing.timeBase
	var start *int64 // the mov demuxer's, or the first presented packet's
	if listing.mov {
		start = listing.start
	}
	for _, packet := range listing.packets {
		if packet.PTS == nil {
			continue
		}
		count.Timestamps = append(count.Timestamps, *packet.PTS)
		if start == nil && firstPresented(packet.Flags) {
			start = packet.PTS
		}
	}
	if start == nil && len(count.Timestamps) > 0 { // every packet discarded: the first that has a timestamp
		start = &count.Timestamps[0]
	}
	count.Packets = len(listing.packets)
	count.FirstIsKeyframe = strings.Contains(listing.packets[0].Flags, "K")
	for _, packet := range listing.packets {
		if strings.Contains(packet.Flags, "K") {
			break
		}
		count.BeforeKeyframe++
	}
	for i, packet := range listing.packets {
		if !firstPresented(packet.Flags) {
			count.Discarded++
		}
		switch {
		case packet.PTS == nil:
			count.NoTimestamp++
			if i >= count.BeforeKeyframe {
				count.NoTimestampFromKeyframe++
			}
		case start != nil && *packet.PTS < *start:
			count.BeforeStart++
		}
	}
	count.DiscardedAfterEnd = discardedAfterEnd(listing.packets)
	return
}

// reportedPacket is a packet of the report of CountVideoPackets: its presentation timestamp, nil
// for a packet without one, its flags, and its byte position in the file (empty when ffprobe gives
// none).
type reportedPacket struct {
	PTS   *int64 `json:"pts"`
	Flags string `json:"flags"`
	Pos   string `json:"pos"`
}

// firstPresentedIndex returns the index in packets of the first presented picture, the packet not
// flagged discarded with the lowest presentation timestamp, the first of equal ones; -1 when no
// packet is presented.
func firstPresentedIndex(packets []reportedPacket) int {
	index := -1
	for i, packet := range packets {
		if packet.PTS != nil && firstPresented(packet.Flags) && (index < 0 || *packet.PTS < *packets[index].PTS) {
			index = i
		}
	}
	return index
}

// severalEdits returns the error of a file whose edit list moves its video packets by different times
// (see WHY AN EDIT LIST OF SEVERAL EDITS IS AN ERROR in CountVideoPackets), nil when one time moves them
// all: edited are the packets listed with the edit list, raw the same packets listed with it ignored,
// paired by their byte position, the first presented one and those that can not be paired left out.
func severalEdits(edited packetListing, raw []reportedPacket) error {
	rawPTS := make(map[string]int64, len(raw))
	for _, packet := range raw {
		if packet.PTS != nil && packet.Pos != "" {
			rawPTS[packet.Pos] = *packet.PTS
		}
	}
	first := firstPresentedIndex(edited.packets)
	if first < 0 {
		return nil
	}
	var (
		shift   int64
		shifted bool
	)
	for i, packet := range edited.packets {
		if i == first || packet.PTS == nil {
			continue
		}
		paired, ok := rawPTS[packet.Pos]
		if !ok {
			continue
		}
		switch moved := paired - *packet.PTS; {
		case !shifted:
			shift, shifted = moved, true
		case moved != shift:
			return fmt.Errorf("the edit list of the video holds several edits, moving its packets by different times (%s and %s): where each of its pictures lies can not be told from one time",
				ticksTime(shift, edited.timeBase), ticksTime(moved, edited.timeBase))
		}
	}
	return nil
}

// ticksTime writes ticks of timeBase in seconds, "-2.920000 s", or in ticks where the time base can
// not be read.
func ticksTime(ticks int64, timeBase string) string {
	base, ok := new(big.Rat).SetString(timeBase)
	if !ok {
		return fmt.Sprintf("%d ticks", ticks)
	}
	return base.Mul(base, new(big.Rat).SetInt64(ticks)).FloatString(6) + " s"
}

// discardedAfterEnd returns how many packets of packets are flagged discarded and presented after the
// last presented picture, the packet not flagged discarded with the highest presentation timestamp
// (see WHY THE PACKETS AN EDIT LIST HIDES AT THE END in CountVideoPackets); none when no packet is
// presented.
func discardedAfterEnd(packets []reportedPacket) (n int) {
	var (
		last      int64
		presented bool
	)
	for _, packet := range packets {
		if packet.PTS != nil && firstPresented(packet.Flags) && (!presented || *packet.PTS > last) {
			last, presented = *packet.PTS, true
		}
	}
	if !presented {
		return 0
	}
	for _, packet := range packets {
		if packet.PTS != nil && !firstPresented(packet.Flags) && *packet.PTS > last {
			n++
		}
	}
	return
}

// firstPresented tells whether a packet of the given ffprobe flags is presented: not flagged as
// discarded (D), as MP4 flags the packets its edit list hides, which libavformat does not start a
// stream from (update_initial_timestamps, libavformat/demux.c of 9.0.2).
func firstPresented(flags string) bool {
	return !strings.Contains(flags, "D")
}
