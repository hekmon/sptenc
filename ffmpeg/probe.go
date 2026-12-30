package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/processpriority"

	"github.com/hekmon/sptenc/childprocess"
)

// GetStreamsInfosConfig holds the configuration for GetStreamsInfos.
type GetStreamsInfosConfig struct {
	// Input
	Path string
	// CountPackets reads every packet of the file to fill NbReadPackets on each stream
	// (no decoding, the whole file is read).
	CountPackets bool
	// WholeFile looks for the streams and their parameters through the whole file, where ffprobe
	// stops after 5 MB or some seconds: reading it whole when a stream never gives them, and always
	// for an MPEG-PS file, which does not say how many it holds. The packets read are not kept in
	// memory (-fflags nobuffer), so it does not go with CountPackets.
	WholeFile bool
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors
}

// GetStreamsInfos runs ffprobe to extract stream and format metadata from the given file.
func GetStreamsInfos(ctx context.Context, config GetStreamsInfosConfig) (stats FFProbeStats, err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	// Build up args
	args := []string{"-loglevel", "error", "-print_format", "json", "-show_format", "-show_streams"}
	if config.CountPackets {
		args = append(args, "-count_packets")
	}
	if config.WholeFile {
		// 1 TB and 1000 hours: beyond any file
		args = append(args, "-fflags", "nobuffer", "-probesize", "1T", "-analyzeduration", "3600000M")
	}
	args = append(args, config.Path)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Extract input file metadata: %s", getPrintableCMDLine(FFProbeBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFProbeBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Exec program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFProbeBinary, err, getPrintableCMDLine(FFProbeBinary, args))
		return
	}
	if config.WholeFile {
		if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFProbeBinary, err))
		}
	}
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s\n%s", FFProbeBinary, err, stderr.String(), getPrintableCMDLine(FFProbeBinary, args))
		return
	}
	// Extract report infos
	if err = json.Unmarshal(stdout.Bytes(), &stats); err != nil {
		err = fmt.Errorf("error parsing %s output: %w", FFProbeBinary, err)
		return
	}
	return
}

// FFProbeStats represents the top-level output of an ffprobe -show_format -show_streams run.
type FFProbeStats struct {
	Format  *FFProbeFormat         `json:"format"`
	Streams []*FFProbeBinaryStream `json:"streams"`
}

// VideoTrack returns the first video stream from the probe results, or nil if none is found: a
// cover included (see VideoTrackSkippingCovers), which is what tells a file holding a cover and no
// video from a file holding neither. The video a command reads is VideoTrackSkippingCovers'.
func (stats *FFProbeStats) VideoTrack() (videoStream *FFProbeBinaryStream) {
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			videoStream = stream
			break
		}
	}
	return
}

// VideoTrackSkippingCovers returns the first video stream from the probe results that is not an
// attached picture, or nil if none is found: the video ffmpeg's V stream specifier maps, the stream
// every command of sptenc reads (0:V:0) and describes.
//
// # WHY NOT THE FIRST VIDEO STREAM
//
// ffmpeg reads a cover as a video stream of one picture: an image attached to a Matroska file, the
// covr atom of an MP4 file (the attached_pic disposition). ffmpeg lists a Matroska file's
// attachments after its tracks, but an MP4 file's covr atom before its video when the file holds
// its udta box before its trak boxes, and the first video stream (0:v:0, VideoTrack) is then the
// cover:
//   - Every command reading a source refused such a file as of a variable frame rate (the cover
//     declares 90000/1 fps and no average), split, master and encode before anything was written,
//     vmaf after counting the cover's one frame; concat wrote the covers of its files as the
//     video, with status 0 (2.64 KiB for two files of 4 s of 480x270 H.264); and the comparison of
//     the frames of a pre-split directory with such an original was not made.
//   - The remux, given such a new video, declared the cover's range and matrix (pc, gbr) on the
//     video it copied, and given such an original computed the delay from the cover's start, the
//     video of an original starting 123 ms after its audio coming out 123 ms early
//     (TestRemuxSwapVideoCoverFirst); encode and concat read the cover's 90000/1 as the original's
//     frame rate.
//
// What is read (0:V:0) and what is described (this function) are the same stream: a probe of the
// first video stream beside a map of 0:V:0 would describe a cover and read the video.
func (stats *FFProbeStats) VideoTrackSkippingCovers() (videoStream *FFProbeBinaryStream) {
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" && stream.Disposition.AttachedPic == 0 {
			return stream
		}
	}
	return nil
}

// unknownType tells whether a stream is of no media type ffmpeg knows: ffprobe gives it no codec
// type, or "unknown".
func (stream *FFProbeBinaryStream) unknownType() bool {
	return stream.CodecType == "" || stream.CodecType == "unknown"
}

// AudioTrack returns the first audio stream from the probe results, or nil if none is found.
func (stats *FFProbeStats) AudioTrack() (audioStream *FFProbeBinaryStream) {
	for _, stream := range stats.Streams {
		if stream.CodecType == "audio" {
			audioStream = stream
			break
		}
	}
	return
}

// VideoStartInFile returns how long after the start of its file the video of a probed file
// starts, to the microsecond ffprobe prints both with, and whether the probe tells: it does not
// without a video stream, or when one of the two start times is missing (N/A). That start is the one
// ffprobe gives the stream: its first packet's in Matroska, its edit list's in MP4. No command of
// sptenc reads this, the concat one placing its files by their pictures. The gap is the one
// ffmpeg keeps between the first packets of a file's streams when it brings the file to 0 by its
// earliest stream, and the one the concat demuxer places a file with (see frameGridSnap): both act on
// packets, those that decode to no frame included. The remux places the frames from the first one
// decoded where the video's first packet is not a keyframe, and from its first packet otherwise,
// the time of the first frame being ffmpeg's guess in an AVI file (StreamFirstFrameInFile, see
// RemuxVideoOffset). The video is the first video
// stream that is not a cover (VideoTrackSkippingCovers), the one every command reads, and the
// one the concat maps when given its index (ConcatConfig.VideoStreamIndex); StreamStartInFile
// gives the gap of another.
func (stats *FFProbeStats) VideoStartInFile() (gap time.Duration, known bool) {
	return stats.StreamStartInFile(stats.VideoTrackSkippingCovers())
}

// StreamStartInFile returns how long after the start of its file a stream of a probed file
// starts, as VideoStartInFile does for its video, and whether the probe tells: it
// does not for a nil stream.
func (stats *FFProbeStats) StreamStartInFile(video *FFProbeBinaryStream) (gap time.Duration, known bool) {
	if video == nil || stats.Format == nil {
		return 0, false
	}
	videoStart, err := strconv.ParseFloat(video.StartTime, float64Precision)
	if err != nil {
		return 0, false
	}
	fileStart, err := strconv.ParseFloat(stats.Format.StartTime, float64Precision)
	if err != nil {
		return 0, false
	}
	microseconds := func(seconds float64) time.Duration {
		return time.Duration(math.Round(seconds*1e6)) * time.Microsecond
	}
	return microseconds(videoStart) - microseconds(fileStart), true
}

// VideoStartsOnKeyframeConfig holds the configuration of VideoStartsOnKeyframe.
type VideoStartsOnKeyframeConfig struct {
	Path  string
	Debug func(msg string)
}

// VideoStartsOnKeyframe reports whether the first packet, in decode order, of the first video
// stream of a file that is not a cover (V:0) is flagged as a keyframe, as ffprobe lists it: one
// packet read, the file's other streams before it aside. A file whose video holds no packet is an
// error.
//
// # WHY THE FLAG OF THE FIRST PACKET
//
// It tells the streams that start on packets decoding to no frame, a stream copy cut between two
// keyframes, from the others: a keyframe is where a decoder can start, so a stream starting on one
// gives its first frame from its first packet on, and ffprobe's start of the stream, that packet's,
// is its first picture's (see RemuxVideoOffset, WHY ONLY A STREAM NOT STARTING ON A KEYFRAME). The
// flag is what the demuxer marks, not a timestamp, which some containers do not record and ffmpeg
// then guesses. Measured: the first packet carried the flag in every one of 17 synthetic sources
// starting on a keyframe (H.264, HEVC, MPEG-2 and MPEG-4 Part 2; Matroska, MP4 with and without an
// edit list, MPEG-TS, MPEG-PS and AVI), a libx265 stream whose first packet is a CRA picture
// followed by its leading pictures among them, and in none of the 7 cut between two keyframes by a
// stream copy keeping the packets before the first one (-copyinkf; Matroska, MPEG-TS, MPEG-PS and
// AVI).
func VideoStartsOnKeyframe(ctx context.Context, config VideoStartsOnKeyframeConfig) (bool, error) {
	if config.Path == "" {
		return false, errors.New("input path cannot be empty")
	}
	packet, err := readFirstPacket(ctx, config.Path, "V:0", config.Debug)
	if err != nil {
		return false, err
	}
	if packet == nil {
		return false, fmt.Errorf("%s lists no packet of the video of %s", FFProbeBinary, config.Path)
	}
	return packet.keyframe, nil
}

// firstPacket is what ffprobe tells of the first packet of a stream, in decode order.
type firstPacket struct {
	time     string // when it is shown, in seconds, as FFProbeBinaryStream.StartTime; empty when the file does not say
	position int64  // in the file, 0 when ffprobe does not know it
	keyframe bool
}

// readFirstPacket returns the first packet of a stream of a file, given what names it (its index, V:0),
// ffprobe reading the file up to there; nil when it holds none, the file then read whole.
func readFirstPacket(ctx context.Context, path, stream string, debug func(msg string)) (*firstPacket, error) {
	doing := "Read the first packet of a stream with"
	if stream == "V:0" {
		doing = "Read the first video packet with"
	}
	output, err := runFFProbe(ctx, []string{"-loglevel", "error", "-select_streams", stream, "-show_entries", "packet=pts_time,pos,flags",
		"-of", "json", "-read_intervals", "%+#1", path}, doing, debug)
	if err != nil {
		return nil, err
	}
	var report struct {
		Packets []struct {
			Time     string `json:"pts_time"`
			Position string `json:"pos"`
			Flags    string `json:"flags"`
		} `json:"packets"`
	}
	if err = json.Unmarshal(output, &report); err != nil {
		return nil, fmt.Errorf("error parsing %s output: %w", FFProbeBinary, err)
	}
	if len(report.Packets) == 0 {
		return nil, nil
	}
	read := report.Packets[0]
	packet := &firstPacket{time: read.Time, keyframe: strings.Contains(read.Flags, "K")}
	packet.position, _ = strconv.ParseInt(read.Position, 10, 64)
	return packet, nil
}

// runFFProbe runs ffprobe and returns what it writes, at the priority of the long runs: what is asked
// of it can take reading a whole file.
func runFFProbe(ctx context.Context, args []string, doing string, debug func(msg string)) ([]byte, error) {
	if debug != nil {
		debug(fmt.Sprintf("%s: %s", doing, getPrintableCMDLine(FFProbeBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFProbeBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("error starting %s: %w\n%s", FFProbeBinary, err, getPrintableCMDLine(FFProbeBinary, args))
	}
	if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && debug != nil {
		debug(fmt.Sprintf("Failed to lower %s process priority: %s", FFProbeBinary, err))
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("error during %s execution: %w\n%s\n%s", FFProbeBinary, err, stderr.String(), getPrintableCMDLine(FFProbeBinary, args))
	}
	return stdout.Bytes(), nil
}

// startFromPacket gives a stream of a probed file the time of its first packet for start where ffprobe
// gives it the start of the file: what it gives a stream it met no packet of (over 5 MB or some seconds)
// as well as one that starts there. A Matroska video starting 6 s after its audio is one of the first,
// an MPEG-TS one from 8 s. It reads nothing more: the caller read that packet already, for its
// keyframe flag.
func (stats *FFProbeStats) startFromPacket(stream *FFProbeBinaryStream, packet firstPacket) {
	if stats.Format == nil {
		return
	}
	fileStart, err := strconv.ParseFloat(stats.Format.StartTime, float64Precision)
	if err != nil {
		return
	}
	first, err := strconv.ParseFloat(packet.time, float64Precision)
	if err != nil {
		return
	}
	if start, known := stats.StreamStartInFile(stream); (!known || start == 0) && first > fileStart {
		stream.StartTime = packet.time
	}
}

// StreamFirstFrameInFile returns how long after the start of its file the first frame a stream of
// a probed file decodes to is presented, to the microsecond, and whether it tells: the time of that
// frame when it was read (FirstFrameTime, set by SetFirstFrameTime), and otherwise the start of the
// stream, its first packet's (StreamStartInFile). The two differ for a stream starting on packets
// that decode to no frame, as a stream copy cut between two keyframes leaves: that video starts on
// its first packet, its pictures on the first frame decoded, which is what the master, the encodes
// and an output of sptenc hold (see RemuxVideoOffset, WHY FROM THE FIRST FRAME DECODED).
func (stats *FFProbeStats) StreamFirstFrameInFile(stream *FFProbeBinaryStream) (gap time.Duration, known bool) {
	if stream == nil || !stream.HasFirstFramePTS {
		return stats.StreamStartInFile(stream)
	}
	if stats.Format == nil {
		return 0, false
	}
	fileStart, err := strconv.ParseFloat(stats.Format.StartTime, float64Precision)
	if err != nil {
		return 0, false
	}
	return stream.FirstFramePTS - time.Duration(math.Round(fileStart*1e6))*time.Microsecond, true
}

// FFProbeFormat holds the container-level metadata for a probed file.
type FFProbeFormat struct {
	Filename       string            `json:"filename"`
	NbStreams      int               `json:"nb_streams"`
	NbPrograms     int               `json:"nb_programs"`
	NbStreamGroups int               `json:"nb_stream_groups"`
	Name           FormatName        `json:"format_name"`
	LongName       string            `json:"format_long_name"`
	StartTime      string            `json:"start_time"`
	Duration       time.Duration     `json:"duration"`
	Size           string            `json:"size"`
	BitRate        string            `json:"bit_rate"`
	ProbeScore     int               `json:"probe_score"`
	Tags           map[string]string `json:"tags"`
}

// UnmarshalJSON implements json.Unmarshaler to parse the Duration field as seconds.
func (format *FFProbeFormat) UnmarshalJSON(data []byte) (err error) {
	type Mask FFProbeFormat
	tmp := &struct {
		Duration string `json:"duration"`
		*Mask
	}{
		Mask: (*Mask)(format),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	seconds, err := strconv.ParseFloat(tmp.Duration, float64Precision)
	if err != nil {
		return fmt.Errorf("failed to parse duration %q as float: %w", tmp.Duration, err)
	}
	format.Duration = time.Duration(seconds * float64(time.Second))
	return nil
}

// FormatName is the name of a container format as reported by ffprobe.
type FormatName string

// CodecName is the name of an audio or video codec as reported by ffprobe.
type CodecName string

const (
	// Containers
	FormatMatroska  FormatName = "matroska,webm"           // LongName: Matroska / WebM
	FormatQuickTime FormatName = "mov,mp4,m4a,3gp,3g2,mj2" // LongName: QuickTime / MOV
	FormatAVI       FormatName = "avi"                     // LongName: AVI (Audio Video Interleaved)
	// Audio
	CodecAudioPCM       CodecName = "pcm_s16le"  // LongName: PCM signed 16-bit little-endian
	CodecAudioPCM24b    CodecName = "pcm_s24le"  // LongName: PCM signed 24-bit little-endian
	CodecAudioPCMBluray CodecName = "pcm_bluray" // LongName: PCM signed 16|20|24-bit big-endian for Blu-ray media
	CodecAudioPCMDVD    CodecName = "pcm_dvd"    // LongName: PCM signed 16|20|24-bit big-endian for DVD-Video media
	// Video
	CodecVideoMPEG1  CodecName = "mpeg1video"
	CodecVideoMPEG2  CodecName = "mpeg2video"
	CodecVideoMPEG4  CodecName = "mpeg4"
	CodecVideoVC1    CodecName = "vc1"
	CodecVideoAVC    CodecName = "h264"
	CodecVideoHEVC   CodecName = "hevc"
	CodecVideoVP8    CodecName = "vp8"
	CodecVideoVP9    CodecName = "vp9"
	CodecVideoAV1    CodecName = "av1"
	CodecVideoMJPEG  CodecName = "mjpeg"
	CodecVideoProRes CodecName = "prores"
)

// FFProbeBinaryStream holds metadata for a single stream within a media file.
type FFProbeBinaryStream struct {
	Index              int       `json:"index"`
	ID                 string    `json:"id,omitempty"` // of the stream in its container, MPEG-TS, MPEG-PS and MP4 among them: "0x101"
	CodecName          CodecName `json:"codec_name"`
	CodecLongName      string    `json:"codec_long_name"`
	Profile            string    `json:"profile,omitempty"`
	CodecType          string    `json:"codec_type"`
	CodecTagString     string    `json:"codec_tag_string"`
	CodecTag           string    `json:"codec_tag"`
	Width              int       `json:"width,omitempty"`
	Height             int       `json:"height,omitempty"`
	CodedWidth         int       `json:"coded_width,omitempty"`  // need -count_frames to be populated
	CodedHeight        int       `json:"coded_height,omitempty"` // need -count_frames to be populated
	ClosedCaptions     int       `json:"closed_captions,omitempty"`
	FilmGrain          int       `json:"film_grain,omitempty"`
	HasBFrames         int       `json:"has_b_frames,omitempty"`
	SampleAspectRatio  string    `json:"sample_aspect_ratio,omitempty"`
	DisplayAspectRatio string    `json:"display_aspect_ratio,omitempty"`
	PixFmt             string    `json:"pix_fmt,omitempty"`
	Level              int       `json:"level,omitempty"`
	ColorRange         string    `json:"color_range,omitempty"`
	ColorSpace         string    `json:"color_space,omitempty"`
	ColorTransfer      string    `json:"color_transfer,omitempty"`
	ColorPrimaries     string    `json:"color_primaries,omitempty"`
	ChromaLocation     string    `json:"chroma_location,omitempty"`
	FieldOrder         string    `json:"field_order,omitempty"`
	Refs               int       `json:"refs,omitempty"`
	RFrameRate         string    `json:"r_frame_rate"`
	AvgFrameRate       string    `json:"avg_frame_rate"`
	TimeBase           string    `json:"time_base"`
	StartPts           int       `json:"start_pts"`
	StartTime          string    `json:"start_time"`
	BitRate            string    `json:"bit_rate,omitempty"`
	MaxBitRate         string    `json:"max_bit_rate,omitempty"` // need -count_frames to appear (only on video stream)
	NbFrames           int       `json:"nb_frames"`
	NbReadPackets      int       `json:"-"` // need -count_packets (GetStreamsInfosConfig.CountPackets) to be populated
	// Measured by CountFrames and set by SetReadFrames (not part of the ffprobe report), see IsConstantFrameRate
	NbReadFrames          int           `json:"-"` // exact number of frames
	NbFrameDurations      int           `json:"-"` // number of durations measured (time between two consecutive frames)
	ShortestFrameDuration time.Duration `json:"-"`
	LongestFrameDuration  time.Duration `json:"-"`
	TotalFrameDuration    time.Duration `json:"-"` // the durations measured added up, see FrameRateDrift
	// With CountFramesConfig.Timestamps: the presentation timestamps of the frames decoded, and how
	// many had none (see ReadFrames)
	ReadFramesPTS          []time.Duration                `json:"-"`
	NbReadFramesWithoutPTS int                            `json:"-"`
	ExtradataSize          int                            `json:"extradata_size,omitempty"`
	Disposition            FFProbeBinaryStreamDisposition `json:"disposition"`
	Tags                   map[string]string              `json:"tags"`
	SideDataList           []FFProbeBinaryDataType        `json:"side_data_list,omitempty"`
	SampleFmt              string                         `json:"sample_fmt,omitempty"`
	SampleRate             string                         `json:"sample_rate,omitempty"`
	Channels               int                            `json:"channels,omitempty"`
	ChannelLayout          string                         `json:"channel_layout,omitempty"`
	BitsPerSample          int                            `json:"bits_per_sample,omitempty"`
	BitsPerRawSample       string                         `json:"bits_per_raw_sample,omitempty"` // of the samples themselves, 24 for 24 bits decoded into 32
	DmixMode               string                         `json:"dmix_mode,omitempty"`
	LtrtCmixlev            string                         `json:"ltrt_cmixlev,omitempty"`
	LtrtSurmixlev          string                         `json:"ltrt_surmixlev,omitempty"`
	LoroCmixlev            string                         `json:"loro_cmixlev,omitempty"`
	LoroSurmixlev          string                         `json:"loro_surmixlev,omitempty"`
	DurationTs             int                            `json:"duration_ts,omitempty"`
	Duration               string                         `json:"duration,omitempty"`
	InitialPadding         int                            `json:"initial_padding,omitempty"`
	// Read by FirstFrameTime and set by SetFirstFrameTime (not part of the ffprobe report): the
	// presentation time of the first frame the stream decodes to, as the file holds it, and
	// whether it is known (see FFProbeStats.StreamFirstFrameInFile)
	FirstFramePTS    time.Duration `json:"-"`
	HasFirstFramePTS bool          `json:"-"`
}

// UnmarshalJSON implements json.Unmarshaler to parse frame counts as integers.
func (ffpbs *FFProbeBinaryStream) UnmarshalJSON(data []byte) (err error) {
	type Mask FFProbeBinaryStream
	tmp := struct {
		*Mask
		NbFrames      string `json:"nb_frames"`
		NbReadPackets string `json:"nb_read_packets"`
	}{
		Mask: (*Mask)(ffpbs),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	if tmp.NbFrames != "" {
		if ffpbs.NbFrames, err = strconv.Atoi(tmp.NbFrames); err != nil {
			err = fmt.Errorf("failed to parse nb_frames: %w", err)
			return
		}
	}
	if tmp.NbReadPackets != "" {
		if ffpbs.NbReadPackets, err = strconv.Atoi(tmp.NbReadPackets); err != nil {
			err = fmt.Errorf("failed to parse nb_read_packets: %w", err)
			return
		}
	}
	return
}

// SetReadFrames stores on the stream what CountFrames measured by decoding it: its exact number
// of frames and how long they last, which IsConstantFrameRate relies on from then on.
func (ffpbs *FFProbeBinaryStream) SetReadFrames(frames ReadFrames) {
	ffpbs.NbReadFrames = frames.Nb
	ffpbs.NbFrameDurations = frames.NbDurations
	ffpbs.ShortestFrameDuration = frames.ShortestDuration
	ffpbs.LongestFrameDuration = frames.LongestDuration
	ffpbs.TotalFrameDuration = frames.TotalDuration
	ffpbs.ReadFramesPTS = frames.PTS
	ffpbs.NbReadFramesWithoutPTS = frames.NbWithoutPTS
}

// SetFirstFrameTime stores on the stream the presentation time of the first frame FirstFrameTime
// decoded from it, as the file holds it, which StreamFirstFrameInFile reads from then on: known is
// false for a frame without one, which leaves StreamFirstFrameInFile on the start of the stream.
func (ffpbs *FFProbeBinaryStream) SetFirstFrameTime(pts time.Duration, known bool) {
	ffpbs.FirstFramePTS, ffpbs.HasFirstFramePTS = pts, known
}

// IsInterlaced reports whether the stream is declared as interlaced: a field order which is
// neither "progressive" nor "unknown". It reads what ffprobe reports for the stream, no frame
// is analyzed: it has been checked against interlaced and progressive samples (H.264, MPEG-2
// and FFV1 interlaced, top and bottom field first; H.264, HEVC, AV1, VP9, MPEG-2 and FFV1
// progressive; Matroska, MP4, MPEG-TS and VOB), the stream value always matched the frames.
//
// # EDGE CASES
//
//   - "unknown" is not interlaced: ffprobe could not tell, and rejecting every file it can not
//     tell anything about would reject valid progressive ones.
//   - A missing value is not interlaced either: ffprobe always prints one for a video stream, so
//     this is not a video stream (or not a probed one).
//   - Progressive content stored in an interlaced stream (PsF) is reported as interlaced, as the
//     stream says so: only analyzing the pictures could tell, this is not done here.
func (s *FFProbeBinaryStream) IsInterlaced() bool {
	switch s.FieldOrder {
	case "progressive", "unknown", "":
		return false
	default:
		return true
	}
}

// parseFrameRate converts an ffprobe frame-rate string into a float64.
//
// ffprobe reports the same rate in multiple formats depending on the container
// and encoder (e.g. "24000/1001", "23.976024", "30/1", or "30"). String
// comparison therefore rejects legitimate CFR content. This helper normalises
// both rational and decimal forms so callers can compare numerically.
func parseFrameRate(s string) (float64, error) {
	if s == "" {
		return 0, errors.New("empty frame rate")
	}
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		num, err := strconv.ParseFloat(parts[0], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid frame rate numerator %q: %w", parts[0], err)
		}
		den, err := strconv.ParseFloat(parts[1], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid frame rate denominator %q: %w", parts[1], err)
		}
		if den == 0 {
			return 0, errors.New("frame rate denominator is zero")
		}
		return num / den, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid frame rate %q: %w", s, err)
	}
	return v, nil
}

// FrameDurationTolerance is how much the time between two consecutive frames can vary within a
// constant frame rate stream, see IsConstantFrameRate.
const FrameDurationTolerance = time.Millisecond

// IsConstantFrameRate reports whether the stream has a constant frame rate. It relies on the
// frame durations measured by CountFrames when they have been set (SetReadFrames), on the frame
// rates declared by the container otherwise (no frame read).
//
// # WHY THE DECLARED FRAME RATES ARE NOT ENOUGH
//
// Comparing r_frame_rate with avg_frame_rate was the only check for a long time. It works
// when the container computes its average rate out of the frames (MP4: a file with 3 seconds
// at 24 fps then 3 seconds at 30 fps declares 120/1 and 27/1). Matroska does not: its average
// rate comes from a header field, the very same file remuxed to Matroska declares 24/1 for
// both and was accepted as constant. It is not harmless: the encode went fine, VMAF too (frames
// are aligned by their index), but the output had its 30 fps part retimed to 24 fps and
// duplicated timestamps, so a video not lasting what its audio does. Matroska is what sptenc is
// given most of the time, and mixing 24 and 30 fps is a classic of anime DVD sources.
//
// So frame durations are measured, while frames are being counted (no additional pass): a
// stream is constant when its shortest and longest durations are within FrameDurationTolerance.
//
// # WHY ONE MILLISECOND
//
// Durations of a constant frame rate stream are not all equal: Matroska rounds timestamps to
// the millisecond, 23.976 fps gives a mix of 41 and 42 ms. This rounding can not move a duration
// by more than 1 ms, and it is the coarsest of the usual containers: on constant frame rate
// samples (7 codecs, Matroska, MP4, MPEG-TS and VOB, from 23.976 to 120 fps, with B-frames,
// interlaced ones included) the gap between the shortest and the longest duration was 1 ms at
// most, against 9 ms for the 24/30 fps mix. A larger tolerance was rejected: at 2 ms, a mix of
// 24 and 25 fps (41.67 and 40 ms) goes through.
//
// # EDGE CASES
//
//   - A constant frame rate stream with a hole (a frame dropped by a capture device: one
//     duration twice as long as the others) is reported as variable. It is on purpose: nothing
//     here knows how to keep that hole, every frame after it would be shifted.
//   - A stream whose timestamps were rounded twice is reported as variable: files put
//     together at exact starts rounded to the millisecond have frames of 43 ms at 23.976 fps.
//     sptenc's own concat snaps its output for that reason (see Concat). Raising the
//     tolerance to accept them would accept a mix of 24 and 25 fps as well.
//   - Not enough durations measured (no CountFrames run, a single frame, a format without frame
//     timestamps such as AVI): the declared frame rates are compared. Both values are
//     metadata-level estimates, so unparseable or missing ones are treated as variable. They are
//     compared as numbers, the same rate being written in different ways ("24000/1001" and
//     "23.976024"), with a tolerance 24 times smaller than the gap between the two closest standard
//     rates (24 and 23.976 fps).
func (s *FFProbeBinaryStream) IsConstantFrameRate() bool {
	if s.NbFrameDurations > 0 {
		return s.LongestFrameDuration-s.ShortestFrameDuration <= FrameDurationTolerance
	}
	r, err := parseFrameRate(s.RFrameRate)
	if err != nil {
		// Fail-safe: if we cannot parse the declared rate, assume VFR.
		return false
	}
	avg, err := parseFrameRate(s.AvgFrameRate)
	if err != nil {
		return false
	}
	const epsilon = 1e-3
	return math.Abs(r-avg) <= epsilon
}

// FrameRateDrift returns how far from its own time numbering the frames of the stream by their
// index at rate (a fraction or a decimal, as ffprobe writes a rate) puts the last of them: the
// durations CountFrames measured (SetReadFrames) added up, less as many frames at rate. It is
// positive when the frames last longer than rate says, the numbered ones then ending early. frame
// is one frame at rate. measured is false when no duration was measured (no CountFrames run, a
// single frame, a format without frame timestamps): nothing is known then. A frame without a
// timestamp breaks the chain as it does for IsConstantFrameRate, the durations around it alone
// being added up. The rate is the caller's to choose: the one the stream declares (r_frame_rate),
// or the rate that one stands for (sptenc reads a Matroska approximation as the usual rate Matroska
// could not store exactly, 29011/242 as 120000/1001).
//
// # WHY THIS EXISTS
//
// The master numbers the frames by their index at the frame rate the source declares (see
// frameIndexTimestamps), and the rest of the pipeline counts in it (the concat's durations and
// snap, the remux, which places the first frame where the original's starts against its audio).
// IsConstantFrameRate compares the frames with each other, never with that rate: a Matroska stream
// whose 120 frames all last 41.71 ms (24000/1001) under a declared 29579/1215 (24.345 fps) is
// constant, and its master was numbered at 24.345 fps, its last frame at 4.888 s where the source
// has it at 4.963 s, 75 ms early, and so was the video of the output of encode against its audio.
// Such a file is what a stream copy into Matroska makes of an MP4 file whose average rate is not
// its frames' (it declares that average for both rates: an MP4 cut declaring 24000/1001 and an
// average of 3200000/133467 came out declaring 27932/1165), and what a stream copy given -r makes.
//
// # WHY THE DURATIONS ADDED UP, NOT EACH FRAME NOR THEIR MEAN
//
// Each frame of that stream lasts 0.63 ms longer than the declared rate says, less than the
// rounding of a Matroska file at the millisecond moves a sound one (frames of 41 and 42 ms at
// 24000/1001): no tolerance per frame tells the two apart. A tolerance on the mean, relative to
// the rate, is no better: what the numbering costs is the error added up over the stream, which
// grows with its length, while the rounding of the timestamps does not (the durations added up are
// the last timestamp less the first, each rounded once). The total is both: its rounding is that
// of two timestamps whatever the length, and it is the offset of the last numbered frame itself.
// Measured (BENCHMARKS.md, A declared frame rate against the frames' own): on 112 sources of 20 s
// at 23.976 to 120 fps written by ffmpeg and mkvmerge in Matroska, MP4, MOV, MPEG-TS and AVI, with
// libx264, libx265, FFV1, MPEG-4 part 2 and MPEG-2, the drift stayed within 0.71 ms, the rounding
// of Matroska's millisecond; on two hours of 59.94 fps Matroska, read as 19001/317, within 0.58
// ms; on two hours of 119.88 fps Matroska, read as 29011/242, 2.93 ms, most of it the rate's.
//
// # EDGE CASES
//
//   - The rate is read as ffprobe gives it, a fraction or a decimal: one it can not read is an error
//     (IsConstantFrameRate calls such a stream variable before this is reached).
//   - The masters of the sources measured were numbered at their r_frame_rate (their last frame as
//     many frames at it after their first), a Matroska approximation such as 29011/242 included: the
//     drift against r_frame_rate is the master's own, the drift against another rate is not. A
//     stream whose filters get another rate from ffmpeg would be told drifting against the wrong
//     one: none was met.
func (s *FFProbeBinaryStream) FrameRateDrift(rate string) (drift, frame time.Duration, measured bool, err error) {
	if s.NbFrameDurations == 0 {
		return 0, 0, false, nil
	}
	value, err := parseFrameRate(rate)
	if err != nil {
		return 0, 0, false, err
	}
	if value <= 0 {
		return 0, 0, false, fmt.Errorf("invalid frame rate %q", rate)
	}
	numbered := time.Duration(math.Round(float64(s.NbFrameDurations) / value * float64(time.Second)))
	return s.TotalFrameDuration - numbered, time.Duration(math.Round(float64(time.Second) / value)), true, nil
}

// FFProbeBinaryStreamDisposition describes the role and properties of a stream.
type FFProbeBinaryStreamDisposition struct {
	Default         int `json:"default"`
	Dub             int `json:"dub"`
	Original        int `json:"original"`
	Comment         int `json:"comment"`
	Lyrics          int `json:"lyrics"`
	Karaoke         int `json:"karaoke"`
	Forced          int `json:"forced"`
	HearingImpaired int `json:"hearing_impaired"`
	VisualImpaired  int `json:"visual_impaired"`
	CleanEffects    int `json:"clean_effects"`
	AttachedPic     int `json:"attached_pic"`
	TimedThumbnails int `json:"timed_thumbnails"`
	NonDiegetic     int `json:"non_diegetic"`
	Captions        int `json:"captions"`
	Descriptions    int `json:"descriptions"`
	Metadata        int `json:"metadata"`
	Dependent       int `json:"dependent"`
	StillImage      int `json:"still_image"`
}

// FFProbeBinaryDataType carries side-data information for a stream or a frame. The fields of the
// three kinds of HDR side data are filled for an entry of their kind alone (see UnmarshalJSON), and
// hold what ffprobe prints: ReadHDRSideData turns them into values.
type FFProbeBinaryDataType struct {
	SideDataType string `json:"side_data_type"`
	MaxBitrate   int    `json:"max_bitrate"`
	MinBitrate   int    `json:"min_bitrate"`
	AvgBitrate   int    `json:"avg_bitrate"`
	BufferSize   int    `json:"buffer_size"`
	VbvDelay     int    `json:"vbv_delay"`
	// MasteringDisplay is filled for a SideDataMasteringDisplay entry.
	MasteringDisplay FFProbeMasteringDisplay `json:"-"`
	// LightLevel is filled for a SideDataLightLevel entry.
	LightLevel FFProbeLightLevel `json:"-"`
	// DOVIRecord is filled for a SideDataDOVIRecord entry.
	DOVIRecord FFProbeDOVIRecord `json:"-"`
	// DOVIMetadata is filled for a SideDataDOVIMetadata entry.
	DOVIMetadata FFProbeDOVIMetadata `json:"-"`
	// Cropping is filled for a SideDataCropping entry, which is not one of HDR.
	Cropping FFProbeCropping `json:"-"`
	// DisplayMatrix is filled for a SideDataDisplayMatrix entry, which is not one of HDR either.
	DisplayMatrix FFProbeDisplayMatrix `json:"-"`
	// kindError is why the fields of the entry's HDR kind could not be read, for ReadHDRSideData.
	kindError error
}

// FFProbeMasteringDisplay is a mastering display metadata entry as ffprobe prints it: rationals
// written as strings ("17/25"), each chromaticity and luminance absent when the entry declares
// none (ffprobe prints the primaries and the white point only when they are set, and the two
// luminances likewise).
type FFProbeMasteringDisplay struct {
	RedX         string `json:"red_x"`
	RedY         string `json:"red_y"`
	GreenX       string `json:"green_x"`
	GreenY       string `json:"green_y"`
	BlueX        string `json:"blue_x"`
	BlueY        string `json:"blue_y"`
	WhitePointX  string `json:"white_point_x"`
	WhitePointY  string `json:"white_point_y"`
	MinLuminance string `json:"min_luminance"`
	MaxLuminance string `json:"max_luminance"`
}

// FFProbeLightLevel is a content light level metadata entry as ffprobe prints it: two integers in
// cd/m², each nil when the entry lacks it.
type FFProbeLightLevel struct {
	MaxContent *int `json:"max_content"`
	MaxAverage *int `json:"max_average"`
}

// FFProbeDOVIRecord is a Dolby Vision configuration record entry as ffprobe prints it, each field
// nil when the entry lacks it.
type FFProbeDOVIRecord struct {
	VersionMajor        *int   `json:"dv_version_major"`
	VersionMinor        *int   `json:"dv_version_minor"`
	Profile             *int   `json:"dv_profile"`
	Level               *int   `json:"dv_level"`
	RPUPresent          *int   `json:"rpu_present_flag"`
	ELPresent           *int   `json:"el_present_flag"`
	BLPresent           *int   `json:"bl_present_flag"`
	BLCompatibilityID   *int   `json:"dv_bl_signal_compatibility_id"`
	MetadataCompression string `json:"dv_md_compression"`
}

// FFProbeDOVIMetadata is the header of the Dolby Vision RPU of a frame (a SideDataDOVIMetadata
// entry) as ffprobe prints it, the fields ffmpeg guesses the profile of a stream from (see
// HDRSideData.DolbyVisionRPUProfile), each nil when the entry lacks it.
type FFProbeDOVIMetadata struct {
	VDRRPUProfile                 *int `json:"vdr_rpu_profile"`
	VDRBitDepth                   *int `json:"vdr_bit_depth"`
	BLVideoFullRangeFlag          *int `json:"bl_video_full_range_flag"`
	ELSpatialResamplingFilterFlag *int `json:"el_spatial_resampling_filter_flag"`
	DisableResidualFlag           *int `json:"disable_residual_flag"`
}

// UnmarshalJSON implements json.Unmarshaler: the fields of the coded picture buffer (max_bitrate to
// vbv_delay) are read from every entry, and the fields of an HDR kind from an entry of that kind
// only. An entry whose HDR fields can not be read fails nothing here: ReadHDRSideData says why.
//
// # WHY BY KIND, AND WHY NOT HERE
//
// A side data list is read with every probe of a stream (GetStreamsInfos), and a frame's holds
// entries of many types, the Dolby Vision metadata of a frame alone holding dozens of keys and
// nested lists. Read from every entry, a key an HDR kind shares by name with another type printing
// it otherwise (a number where the kind prints a string) would make the probe of the file fail;
// read from the entries of its kind, the keys of the other types are not looked at. And every
// command probes its files, HDR or not: an entry of an HDR kind printed otherwise than sptenc reads
// it fails the reading of the HDR metadata, which only the commands reading it do, not the probe.
//
// The crop of a container (SideDataCropping) and the matrix of its display (SideDataDisplayMatrix) are not such kinds:
// every command goes by the pictures they give, and one that can not be read fails the probe.
func (d *FFProbeBinaryDataType) UnmarshalJSON(data []byte) (err error) {
	type plain FFProbeBinaryDataType
	if err = json.Unmarshal(data, (*plain)(d)); err != nil {
		return
	}
	switch d.SideDataType {
	case SideDataMasteringDisplay:
		d.kindError = json.Unmarshal(data, &d.MasteringDisplay)
	case SideDataLightLevel:
		d.kindError = json.Unmarshal(data, &d.LightLevel)
	case SideDataDOVIRecord:
		d.kindError = json.Unmarshal(data, &d.DOVIRecord)
	case SideDataDOVIMetadata:
		d.kindError = json.Unmarshal(data, &d.DOVIMetadata)
	case SideDataCropping:
		return json.Unmarshal(data, &d.Cropping)
	case SideDataDisplayMatrix:
		var printed struct {
			Matrix string `json:"displaymatrix"`
		}
		if err = json.Unmarshal(data, &printed); err == nil {
			d.DisplayMatrix, err = parseDisplayMatrix(printed.Matrix)
		}
		return
	}
	return nil
}
