package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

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
	// stream (ffprobe's start_pts: the first packet's presentation timestamp in decode order in
	// Matroska, the start of the edit list in MP4; the first packet's where libavformat gave the
	// stream the file's start, see StartFromPackets): see CountVideoPackets.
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
	// StartFromPackets tells that the start ffprobe gives the stream is not the video's own: none
	// at all, or the start of its file, given to a video libavformat found no start of its own for
	// (see WHY THE START FROM THE PACKETS). The start of the stream is then Start, the presentation
	// timestamp of its first packet in decode order that is presented (see firstPresented), counted
	// in TimeBase. Start and TimeBase are not set otherwise.
	StartFromPackets bool
	Start            int64
	TimeBase         string
	// FirstShownKnown tells that the file is read by the mov demuxer, whose edit list can start
	// inside a picture, and that its video presents two pictures at least: FirstShown is then how
	// long it shows the first one, the presentation timestamp of its second presented packet less
	// that of its first (packets flagged discarded left out), to the nanosecond (see WHY HOW LONG
	// THE FIRST PICTURE IS SHOWN). FirstShown is not set otherwise.
	FirstShownKnown bool
	FirstShown      time.Duration
	// FirstShortenedKnown tells that the file is read by the mov demuxer and that its video holds
	// two packets with a presentation timestamp at least: FirstShortened is then how much later the
	// demuxer shows its first presented picture than where that picture lies among the others, what
	// an edit list starting inside it took off it, 0 where it took nothing, to the nanosecond (see
	// WHY WHAT THE EDIT LIST TOOK OFF THE FIRST PICTURE). FirstShortened is not set otherwise.
	FirstShortenedKnown bool
	FirstShortened      time.Duration
	// LargestGapKnown tells that the video holds two packets with a presentation timestamp at
	// least: LargestGap is then the largest gap between two of them next to each other in
	// presentation order, the packets an edit list hides included and the first presented picture
	// of a file the mov demuxer reads taken FirstShortened before the time it is shown at, to the
	// nanosecond (see WHY THE LARGEST GAP). LargestGap is not set otherwise.
	LargestGapKnown bool
	LargestGap      time.Duration
	// SmallestGap is the smallest gap between two packets next to each other in presentation order,
	// read as LargestGap is and known where it is (see WHY THE SMALLEST GAP).
	SmallestGap time.Duration
	// DiscardedAfterEnd is how many packets flagged discarded (D, as the mov demuxer flags the
	// packets its edit list hides) are presented after the last presented picture, the packets an
	// edit list ending before the media hides at the end of the video (see WHY THE PACKETS AN EDIT
	// LIST HIDES AT THE END).
	DiscardedAfterEnd int
}

// VideoStartInFile returns how long after the start of its file the video counted starts, and
// whether it is known, stats being the probe of the same file: FFProbeStats.VideoStartInFile, the
// start of the video ffprobe gives less the file's, both to the microsecond, but where that start is
// not the video's own (StartFromPackets), where the start of the video is Start, to the microsecond
// too, and the start of a file ffprobe gives none of is 0, as the concat demuxer takes it
// (file_start_time, libavformat/concatdec.c of 9.0.2). The gap is negative where the video starts
// before the start of its file.
func (count VideoPacketCount) VideoStartInFile(stats *FFProbeStats) (gap time.Duration, known bool) {
	if !count.StartFromPackets {
		return stats.VideoStartInFile()
	}
	if stats.Format == nil {
		return 0, false
	}
	var fileStart float64
	if declared := stats.Format.StartTime; declared != "" && declared != "N/A" {
		var err error
		if fileStart, err = strconv.ParseFloat(declared, float64Precision); err != nil {
			return 0, false
		}
	}
	timeBase, ok := new(big.Rat).SetString(count.TimeBase)
	if !ok || timeBase.Sign() <= 0 {
		return 0, false
	}
	// the start in microseconds, rounded half away from zero once
	microseconds := new(big.Rat).Mul(new(big.Rat).SetInt64(count.Start), timeBase)
	rounded := roundHalfAwayFromZero(microseconds.Mul(microseconds, big.NewRat(1e6, 1)))
	if !rounded.IsInt64() {
		return 0, false
	}
	videoStart := time.Duration(rounded.Int64()) * time.Microsecond
	return videoStart - time.Duration(math.Round(fileStart*1e6))*time.Microsecond, true
}

// roundHalfAwayFromZero rounds a rational to the nearest integer, a half away from zero, as
// av_rescale_q rounds (AV_ROUND_NEAR_INF).
func roundHalfAwayFromZero(value *big.Rat) *big.Int {
	numerator, denominator := value.Num(), value.Denom()
	twice := new(big.Int).Mul(numerator, big.NewInt(2))
	if twice.Sign() >= 0 {
		twice.Add(twice, denominator)
	} else {
		twice.Sub(twice, denominator)
	}
	return twice.Quo(twice, new(big.Int).Mul(denominator, big.NewInt(2)))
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
// The concat demuxer places each file by its start, the earliest of its streams' starts, at the
// end of the file before it, and the concat command gives it that end from each file's number of
// packets at the frame rate. The start of a video stream is ffprobe's start_pts: the presentation
// timestamp of its first packet in decode order in Matroska, the start of its edit list in MP4
// (libavformat/mov.c sets the stream's start_time to the sum of its empty edits), where packets an
// edit list hides come before it (an MP4 cut by ffmpeg -ss before its input, its first packet a
// keyframe 0.4 s before the edit, starts its video at 0 and holds 9 of its 144 packets before
// it). A packet presented before the start of its stream lies before the place the demuxer gives
// the video of the file, in the time the file before it is given, and is not in the time its own
// file is given. Two kinds were
// met, each on the frame grid right before the first packet: the leading pictures of a file whose
// first packet is a CRA picture (a stream copy of an open-GOP HEVC stream cut on its keyframes by
// ffmpeg's segment muxer, 1 to 3 per file), and some of the packets of a stream copy cut between
// two keyframes with the packets before the first one kept (2 of its 12 on an H.264 stream with two
// B-frames). The concat command gives each file the time of its packets less those, plus those of
// the next file (see concatFilesFrames).
//
// # WHY THE START FROM THE PACKETS
//
// libavformat gives a stream the start its demuxer sets (MP4's, from its edit list or its first
// packet, libavformat/mov.c), or else the presentation timestamp of its first packet in decode order,
// once it knows a decode timestamp of the stream while it probes the file (update_initial_timestamps,
// libavformat/demux.c of 9.0.2, returns while it does not), or else the start of its file, the
// earliest of the other streams' (fill_all_stream_timings, the same file). That last start is not
// where the video is, and a short Matroska video gets it: Matroska stores no decode timestamp for
// video, and libavformat derives them from the presentation timestamps of the packets after each one
// (a reordered video), or not before it has guessed the decode delay of an H.264 video, which it does
// once 7 frames are decoded when the stream declares no B-frames (has_decode_delay_been_guessed, the
// same file). ffprobe lists its packets after that probe, with decode timestamps where libavformat
// then derives them, so the listed decode timestamps do not tell. Measured on segments ffmpeg's
// segment muxer cut with their AAC audio from 6 s of 320x180 at 24000/1001, the second one starting on
// a keyframe:
//   - H.264 with two B-frames holding 1, 2 or 3 packets, and libx265 with three B-frames holding 1 or
//     2, got the start of their file, 1.035440 s, where their first packet is presented at 1.084420 s;
//     with 4 and 3 packets, that packet's.
//   - H.264 without B-frames holding 1 to 7 packets got the start of their file, 1.068120 s (its AAC
//     audio's), where their first packet is presented at 1.024220 s, 43.9 ms before the start of the
//     file; with 8, that packet's. ffprobe listed decode timestamps for the packets of 1 to 6 of them.
//   - Holding their video alone, H.264 with two B-frames holding 1 or 2 packets and libx265 with three
//     holding 1 got no start at all, nor did their file.
//
// The concat demuxer places a file from its start, 0 where the file has none (file_start_time,
// libavformat/concatdec.c), and its packets by their timestamps, so such a video starts at its first
// packet: read from ffprobe's start, a directory of such files was refused for a video starting
// after the file before it ended, merged with a join 49 ms off, or with two frames on one timestamp
// and a step of 84 ms; and a video without a start left every file of its directory without one,
// merged 42 to 167 ms off.
//
// So a video whose start ffprobe does not give, or gives as the start of its file where it is not the
// presentation timestamp of its first packet in decode order that is presented (see firstPresented),
// has its start taken from that packet (StartFromPackets), as libavformat would have taken it. Every
// other start is kept: a start that is that packet's is the video's own, and so is a start the
// demuxer set that is not the file's (a start libavformat gives a stream from its file is the file's,
// rescaled to the stream's time base).
//
// # WHY A START THE MOV DEMUXER GIVES IS KEPT
//
// A start the demuxer set can be the file's start and not the first presented packet's, and is the
// video's own all the same: the mov demuxer, which reads MP4 and MOV files, sets the start of every
// video stream holding a packet itself, from its edit list (the sum of its empty edits,
// mov_fix_index) or else from its first packet (mov_build_index, libavformat/mov.c of 9.0.2), so
// libavformat never gives such a video the start of its file. An MP4 cut by an input seek (ffmpeg -ss
// before -i, -c copy) from H.264 with two B-frames starts its video at 0, the start of its edit list
// and of its file, and its first presented packet in decode order can be a P picture presented after
// a B picture presented at 0 (1.1 s into 6 s at 24000/1001, a keyframe every 24 frames: its first
// packets presented at -1584, 416, -912, 0 and 1760 in 1/16000, the first and third discarded). Read
// from that packet, its start was 26 ms late, the picture at 0 counted before it, and read so the
// start of cuts of that clip moved on 5 of the 7 cut points tried, from 0.4 to 1.3 s, by 9 to 59 ms;
// merged with the same clip remuxed whole to MP4, in either order, the cut at 1.1 s came with steps
// of 26 and 57 ms, 15.6 ms off the frame grid and not snapped, where with the start of its edit list
// the timestamps were snapped and every frame came 41 or 42 ms after the one before.
//
// The mov demuxer is told by its name in ffprobe's report (format_name, "mov,mp4,m4a,3gp,3g2,mj2"),
// not by where the start came from, which ffprobe does not say: a stream given its start by
// libavformat from its file gets its file's duration with it (fill_all_stream_timings,
// libavformat/demux.c), which in Matroska, whose demuxer sets no stream's duration, tells such a stream (the short
// H.264 videos above: their duration that of their file, where the video of the next segment, its
// start its own, has none), but the mov demuxer sets every stream's duration too, and the cut above,
// its video alone or beside AAC audio, has the start and the duration of its file. So the demuxer
// libavformat reads the file with is what says the start is its own. A start the mov demuxer does
// not give is taken from the packets as any other (it gives one to every video holding a packet:
// none was met).
//
// # WHY HOW LONG THE FIRST PICTURE IS SHOWN
//
// An edit list can start inside a picture, and the mov demuxer then shows that picture from the
// start of the edit, for what is left of it (mov_fix_index, libavformat/mov.c), the pictures after it
// keeping their timestamps: an MP4 cut by an input seek (ffmpeg -ss X -i clip -c copy) from 6 s of
// H.264 at 24000/1001 shows the picture presented 24.6 ms before 0.4 s from the start of its video,
// 0, and the next one at 17 ms (packets at 0 and 272 in 1/16000), where a frame lasts 41.7 ms. The
// concat command places such a file from that start, and its other pictures, those the edit list
// hides included, are off the frame grid of that start by what the edit list took off the first
// picture (see concatEditListRefusal in sptenc's concat command). So the time the first picture is
// shown is read for a file the mov demuxer reads, the demuxer told as for its start (see WHY A
// START THE MOV DEMUXER GIVES IS KEPT). Matroska has no edit list: the files other demuxers read are
// not read so.
//
// # WHY WHAT THE EDIT LIST TOOK OFF THE FIRST PICTURE
//
// The time the first picture is shown says what the edit list took off it only where the pictures
// lie a frame apart in the file: an MP4 whose timestamps were rounded to the millisecond before it
// was written (a remux, or a cut of ffmpeg's segment muxer, of a Matroska file at 1/1000, as ffmpeg
// 9.0.2 and mkvmerge write them) shows its first picture for 41 ms at 24000/1001 and 33 ms at
// 30000/1001, its edit list taking nothing off it. So what the edit list took is read from the file
// itself: the video packets are listed a second time with the edit list ignored (-ignore_editlist
// 1), each paired with itself by its byte position (pos), and every packet but the first presented
// one is moved by the same time between the two listings, the time the edit list moves the whole
// video by. The first presented picture is shown later than that time puts it by what the edit list
// took off it: on the cut above, shown at 0 where its own timestamp and the time of every other
// packet put it at -400 in 1/16000, 25 ms. With N-130592's ffprobe the time the demuxer shortens
// that packet's duration by was the same on every one of 1,662 MP4 files read both ways (the cuts of
// 6 s of H.264 and libx265 at 24000/1001, 25, 30000/1001 and 60000/1001 every 0.05 s and around half
// a frame and a frame, and segments of the segment muxer), each packet paired, every other packet
// moved by one time. A file whose first presented picture can not be paired, or whose other packets
// are not all moved by one time, is an error: what its edit list took off can not be told. Two
// times are the edits of an edit list of several (SeveralEditsError): three MP4 files of 6 s of
// H.264 at 24000/1001 whose edit list was rewritten into two edits (the first 3 s shown twice, the
// first 2 s shown twice, 2 s from 0 then 2 s from 3.003 s) were read so, and before this reading the
// concat command merged each with the clip whole with status 0 into 338, 290 and 289 frames where the
// two files show 288, 240 and 240, 26 of their steps not a frame. ffprobe 9.0.2 read the cut above
// otherwise: it hid the picture the edit list starts inside and showed the next one at the start of
// the edit, the other pictures moved with it, and read so the edit list takes nothing off the first
// picture shown.
//
// # WHY THE LARGEST GAP
//
// The concat command gives each file as many frames as it holds packets: the pictures of a file must
// lie a frame apart, none missing. A stream copy cut by -t can leave a picture out and keep one
// presented after it, its decode order coming first (from 6 s of H.264 with two B-frames at
// 24000/1001: -t 0.05 into Matroska kept the pictures at 0, 42 and 125 ms; -ss 0.459 -t 0.02 into
// MP4 the pictures at 0 and 125 ms, after those its edit list hides), and such a file merged between
// two others came out with two frames on one timestamp and a step of 83 ms, or last with a step of
// 125 ms, status 0. The largest gap between two packets next to each other in presentation order
// tells it, the first presented picture of an MP4 file taken where it lies among the others (see
// WHY WHAT THE EDIT LIST TOOK OFF THE FIRST PICTURE): the concat command refuses a file whose gap is
// half a frame longer than a frame or more (see concatGapRefusal in sptenc's concat command).
//
// # WHY THE SMALLEST GAP
//
// Two pictures less than half a frame apart can be put on one frame by the snap to the frame grid,
// which rounds each picture to the frame nearest to it. ffmpeg writes such timestamps into MP4 for
// the leading pictures of an open-GOP HEVC CRA picture it has no timestamps for: cut by an input seek (ffmpeg -ss 1.303 -i clip -c copy -t 0.45) from 6 s of noisy libx265 at
// 24000/1001, a keyframe every 24 frames, the MP4 holds the three leading pictures after its CRA
// picture at 1, 2 and 3 ticks of 1/16000 with the edit list ignored, hidden by it. The smallest gap
// between two packets next to each other in presentation order, read as the largest one is, tells
// it: the concat command refuses a file the mov demuxer reads whose gap is under half a frame (see
// concatCloseRefusal in sptenc's concat command). Of 17,423 MP4 files written for the refusals of
// the concat command (cuts, segments and merges of synthetic clips, most at 24000/1001, 25,
// 30000/1001 and 60000/1001), the smallest gap of 180 was one tick and of every other one 0.959
// frame or more. The files other demuxers read are not read so: the Matroska demuxer gives such
// pictures no timestamp at all (NoTimestamp). The gap tells that two pictures are close, not that
// the snap puts them on one frame: an MP4 file at 30 fps whose pictures 50 and 51 are presented
// +10 and -8 ms off their place, 15 ms apart, merges with each on a frame of its own.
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
// concatHiddenEndRefusal in sptenc's concat command). Of the 17,423 MP4 files above, none but the
// files trimmed so held such a packet.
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
	var shortened int64
	if listing.mov && listing.timestamps() >= 2 {
		if report, err = listVideoPackets(ctx, config, true); err != nil {
			return
		}
		var raw packetListing
		if raw, err = parsePacketListing(report); err != nil {
			err = fmt.Errorf("%w: %s", err, config.Path)
			return
		}
		if shortened, err = firstShortened(listing.packets, raw.packets); err != nil {
			if several, ok := errors.AsType[*SeveralEditsError](err); ok {
				several.TimeBase = listing.timeBase
			}
			err = fmt.Errorf("%w: %s", err, config.Path)
			return
		}
		if count.FirstShortened, err = ticksDuration(shortened, listing.timeBase); err != nil {
			err = fmt.Errorf("%w: %s", err, config.Path)
			return
		}
		count.FirstShortenedKnown = true
	}
	count.SmallestGap, count.LargestGap, count.LargestGapKnown = pictureGaps(listing, shortened)
	return
}

// listVideoPackets runs the ffprobe listing of CountVideoPackets, the mov demuxer told to ignore the
// file's edit list where ignoreEditList is set, and returns its report.
func listVideoPackets(ctx context.Context, config CountVideoPacketsConfig, ignoreEditList bool) (report []byte, err error) {
	args := []string{"-loglevel", "error"}
	if ignoreEditList {
		args = append(args, "-ignore_editlist", "1")
	}
	args = append(args, "-select_streams", "V:0", "-show_entries", "format=start_time,format_name:stream=start_pts,time_base:packet=pts,flags,pos",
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
// (nil when ffprobe gives none) and time base, the file's start as ffprobe prints it (empty when it
// gives none), and whether the mov demuxer read the file.
type packetListing struct {
	packets   []reportedPacket
	start     *int64
	timeBase  string
	fileStart string
	mov       bool
}

// timestamps returns how many packets of the listing have a presentation timestamp.
func (listing packetListing) timestamps() (n int) {
	for _, packet := range listing.packets {
		if packet.PTS != nil {
			n++
		}
	}
	return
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
			StartTime  string `json:"start_time"`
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
	listing.fileStart = parsed.Format.StartTime
	listing.mov = demuxerSetsVideoStart(parsed.Format.FormatName)
	return
}

// parseVideoPacketCount reads the report of CountVideoPackets: the packets in decode order, each
// with its presentation timestamp (absent for a packet without one, which is counted, in
// NoTimestamp, and in NoTimestampFromKeyframe from the first keyframe on, and never before the
// start) and its flags (a keyframe, a packet discarded), the stream with its start (absent when
// unknown) and its time base, and the start of the file (absent when unknown) and the name of its
// demuxer. The start is the first presented packet's where ffprobe's is not the video's own (see
// WHY THE START FROM THE PACKETS and WHY A START THE MOV DEMUXER GIVES IS KEPT in
// CountVideoPackets). It returns the report read too, for what CountVideoPackets reads of it next:
// FirstShortened, which takes a second listing, and LargestGap, which takes FirstShortened.
func parseVideoPacketCount(report []byte) (count VideoPacketCount, listing packetListing, err error) {
	if listing, err = parsePacketListing(report); err != nil {
		return
	}
	start, timeBase := listing.start, listing.timeBase
	var first *int64
	for _, packet := range listing.packets {
		if packet.PTS != nil && firstPresented(packet.Flags) {
			first = packet.PTS
			break
		}
	}
	if first == nil { // every packet discarded: the first that has a timestamp
		for _, packet := range listing.packets {
			if packet.PTS != nil {
				first = packet.PTS
				break
			}
		}
	}
	mov := listing.mov
	count.MovDemuxer = mov
	own := start != nil && mov
	if mov {
		count.FirstShown, count.FirstShownKnown = firstShown(listing.packets, timeBase)
	}
	if first != nil && !own && !ownStart(start, *first, listing.fileStart, timeBase) {
		start = first
		count.StartFromPackets = true
		count.Start = *first
		count.TimeBase = timeBase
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

// firstShown returns how long the first picture of packets is shown, the presentation timestamp of
// the second presented packet less that of the first, packets flagged discarded and packets without
// a presentation timestamp left out, timeBase being the video's, rounded to the nanosecond half away
// from zero; and whether it is known: two such packets and a time base that can be read.
func firstShown(packets []reportedPacket, timeBase string) (shown time.Duration, known bool) {
	var presented []int64
	for _, packet := range packets {
		if packet.PTS != nil && firstPresented(packet.Flags) {
			presented = append(presented, *packet.PTS)
		}
	}
	if len(presented) < 2 {
		return 0, false
	}
	base, ok := new(big.Rat).SetString(timeBase)
	if !ok || base.Sign() <= 0 {
		return 0, false
	}
	slices.Sort(presented)
	ticks := new(big.Rat).SetInt(new(big.Int).Sub(big.NewInt(presented[1]), big.NewInt(presented[0])))
	nanoseconds := roundHalfAwayFromZero(ticks.Mul(ticks.Mul(ticks, base), big.NewRat(int64(time.Second), 1)))
	if !nanoseconds.IsInt64() {
		return 0, false
	}
	return time.Duration(nanoseconds.Int64()), true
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

// firstShortened returns, in ticks of the video's time base, how much later the mov demuxer shows the
// first presented picture of edited, the packets listed with the edit list, than the time every other
// packet is moved by puts it, raw being the same packets listed with the edit list ignored: the
// packets are paired by their byte position, and every packet of edited but the first presented one
// that has a presentation timestamp and is paired must be moved by the same time (see WHY WHAT THE
// EDIT LIST TOOK OFF THE FIRST PICTURE in CountVideoPackets). 0 when no packet is presented. A first
// presented picture that can not be paired, or no other packet paired, is an error; two times are a
// SeveralEditsError, its time base left to the caller.
func firstShortened(edited, raw []reportedPacket) (ticks int64, err error) {
	first := firstPresentedIndex(edited)
	if first < 0 {
		return 0, nil
	}
	rawPTS := make(map[string]int64, len(raw))
	for _, packet := range raw {
		if packet.PTS != nil && packet.Pos != "" {
			rawPTS[packet.Pos] = *packet.PTS
		}
	}
	firstRaw, ok := rawPTS[edited[first].Pos]
	if edited[first].Pos == "" || !ok {
		return 0, fmt.Errorf("%s does not list the first presented video packet (at byte %q) with the edit list ignored: what the edit list took off its picture can not be told",
			FFProbeBinary, edited[first].Pos)
	}
	var (
		shift   int64
		shifted bool
	)
	for i, packet := range edited {
		if i == first || packet.PTS == nil || packet.Pos == "" {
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
			return 0, &SeveralEditsError{Shifts: [2]int64{shift, moved}}
		}
	}
	if !shifted {
		return 0, fmt.Errorf("%s lists no video packet but the first presented one both with the edit list and with it ignored: what the edit list took off that picture can not be told",
			FFProbeBinary)
	}
	return *edited[first].PTS - (firstRaw - shift), nil
}

// SeveralEditsError is the error of CountVideoPackets for a file the mov demuxer reads whose edit list
// moves its video packets by different times: an edit list of several edits, each of which moves the
// packets it shows by its own time (mov_fix_index, libavformat/mov.c of 9.0.2, starting each edit's
// packets from its own media time), and repeats the packets two edits show, a packet then listed once
// per edit at the byte position it is listed at once with the edit list ignored. The time a single
// edit moves every packet by is what tells where the first presented picture lies (see WHY WHAT THE
// EDIT LIST TOOK OFF THE FIRST PICTURE in CountVideoPackets): with several there is no such time.
type SeveralEditsError struct {
	// Shifts are two of the times the packets are moved by, in ticks of TimeBase.
	Shifts [2]int64
	// TimeBase is the time base of the video, as ffprobe gives it.
	TimeBase string
}

// Error says what the edit list holds and the two times (see Times).
func (e *SeveralEditsError) Error() string {
	return fmt.Sprintf("the edit list of the video holds several edits, moving its packets by different times (%s): where each of its pictures lies can not be told from one time", e.Times())
}

// Times gives the two times the packets are moved by, in seconds where the time base can be read, in
// ticks otherwise: "0.083000 and -2.920000 s".
func (e *SeveralEditsError) Times() string {
	if first, err := ticksDuration(e.Shifts[0], e.TimeBase); err == nil {
		if other, err := ticksDuration(e.Shifts[1], e.TimeBase); err == nil {
			return fmt.Sprintf("%s and %s s", strconv.FormatFloat(first.Seconds(), 'f', 6, 64), strconv.FormatFloat(other.Seconds(), 'f', 6, 64))
		}
	}
	return fmt.Sprintf("%d and %d ticks", e.Shifts[0], e.Shifts[1])
}

// ticksDuration returns ticks of timeBase as a duration, rounded to the nanosecond half away from
// zero. A time base that can not be read, or a duration out of range, is an error.
func ticksDuration(ticks int64, timeBase string) (time.Duration, error) {
	base, ok := new(big.Rat).SetString(timeBase)
	if !ok || base.Sign() <= 0 {
		return 0, fmt.Errorf("%s gives the video a time base that can not be read: %q", FFProbeBinary, timeBase)
	}
	value := new(big.Rat).Mul(new(big.Rat).SetInt64(ticks), base)
	nanoseconds := roundHalfAwayFromZero(value.Mul(value, big.NewRat(int64(time.Second), 1)))
	if !nanoseconds.IsInt64() {
		return 0, fmt.Errorf("%d ticks of %s are out of range", ticks, timeBase)
	}
	return time.Duration(nanoseconds.Int64()), nil
}

// pictureGaps returns the smallest and the largest gap between two presentation timestamps of the
// listing next to each other once sorted, the first presented picture of a file the mov demuxer reads
// taken shortened ticks before it is shown (see WHY THE LARGEST GAP and WHY THE SMALLEST GAP in
// CountVideoPackets), and whether they are known: two timestamps and a time base that can be read.
func pictureGaps(listing packetListing, shortened int64) (smallest, largest time.Duration, known bool) {
	first := -1
	if listing.mov {
		first = firstPresentedIndex(listing.packets)
	}
	var timestamps []int64
	for i, packet := range listing.packets {
		switch {
		case packet.PTS == nil:
		case i == first:
			timestamps = append(timestamps, *packet.PTS-shortened)
		default:
			timestamps = append(timestamps, *packet.PTS)
		}
	}
	if len(timestamps) < 2 {
		return 0, 0, false
	}
	slices.Sort(timestamps)
	least, most := timestamps[1]-timestamps[0], timestamps[1]-timestamps[0]
	for i := 2; i < len(timestamps); i++ {
		least = min(least, timestamps[i]-timestamps[i-1])
		most = max(most, timestamps[i]-timestamps[i-1])
	}
	var err error
	if smallest, err = ticksDuration(least, listing.timeBase); err != nil {
		return 0, 0, false
	}
	if largest, err = ticksDuration(most, listing.timeBase); err != nil {
		return 0, 0, false
	}
	return smallest, largest, true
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

// demuxerSetsVideoStart tells whether the demuxer ffprobe names (format_name, the names of one
// demuxer joined by commas) sets the start of every video stream holding a packet itself: the mov
// demuxer's (see WHY A START THE MOV DEMUXER GIVES IS KEPT in CountVideoPackets).
func demuxerSetsVideoStart(formatName string) bool {
	return slices.Contains(strings.Split(formatName, ","), "mov")
}

// ownStart tells whether the start ffprobe gives a video, start (nil when it gives none), is the
// video's own, first being the presentation timestamp of its first presented packet in decode order,
// fileStart the start of its file as ffprobe prints it, in seconds (empty when it gives none), and
// timeBase the video's: no start is not its own, a start that is that packet's is, and so is any
// other start but the file's rescaled to the video's time base, which is what libavformat gives a
// stream it found no start for (fill_all_stream_timings, av_rescale_q, libavformat/demux.c of 9.0.2).
// A start that can not be compared with the file's (no file start, a time base that can not be
// read) is kept.
func ownStart(start *int64, first int64, fileStart, timeBase string) bool {
	if start == nil {
		return false
	}
	if *start == first {
		return true
	}
	seconds, ok := new(big.Rat).SetString(fileStart)
	if !ok {
		return true
	}
	base, ok := new(big.Rat).SetString(timeBase)
	if !ok || base.Sign() <= 0 {
		return true
	}
	rescaled := roundHalfAwayFromZero(seconds.Quo(seconds, base))
	return !rescaled.IsInt64() || rescaled.Int64() != *start
}
