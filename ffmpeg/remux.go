package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

// FFMEGTags is a list of FFMPEG tags (cli flag + value)
type FFMEGTags []string

// FLAC encoding constants
const (
	FLACExactRiceParams = 1  // Use exact Rice parameters for lossless
	FLACCompressionMin  = 0  // Minimum compression level
	FLACCompressionMax  = 12 // Maximum compression level
)

// RemuxSwapVideoConfig holds the parameters for a video swap remux operation.
type RemuxSwapVideoConfig struct {
	// Input
	OriginalFile string
	NewVideoFile string
	// Output
	// OutputFilePath must use the .mkv extension. Matroska is required because
	// it is the most permissive container for stream copy and it carries HDR
	// container metadata (Colour elements, MaxCLL, MaxFALL) that other containers
	// lack or encode differently.
	OutputFilePath string
	EncodeToFLAC   bool
	// TempDir is where the subtitles and the attachments of the original are written before the remux,
	// in a directory of their own removed when it ends (see readApart); the system's when empty.
	TempDir string
	Tags    FFMEGTags // tags to add, can be nil
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // non fatal errors
	FFMPEGStatsReport func(stats ProgressStats)
	// TracksStatsReport is given the progress of the read of the original that comes before the remux
	// (see readApart), for an original that needs one.
	TracksStatsReport func(stats ProgressStats)
	// OriginalColor, when set, is called before ffmpeg starts for each of the color range, the
	// matrix, the transfer and the primaries the output takes from the original's video because the
	// new video declares none (see RemuxColorRange, RemuxColorSpace, RemuxColorTransfer and
	// RemuxColorPrimaries): property is "color_range", "colorspace", "color_trc" or
	// "color_primaries", the option names, and value the original's, as ffprobe names it. Not
	// called for a property the new video declares, nor for one declared from neither file (the
	// matrix of an original holding the other kind of pictures, RGB or YUV, is not declared). The
	// output holds the new video's pictures, which the original's values may not describe: a
	// caller that can not tell says so.
	OriginalColor func(property, value string)
	// DataStreamsLeftOut, when set, is called before ffmpeg starts with the data streams of the
	// original, which the remux leaves out (see RemuxSwapVideo, its stream mapping): the timecode
	// track of a MOV or an MP4 file, a data stream of an MPEG-TS file, a stream of no type ffmpeg
	// knows. Not called for an original holding none, nor for one that could not be probed, whose
	// data streams are left out all the same.
	DataStreamsLeftOut func(streams []*FFProbeBinaryStream)
	// SubtitlesToSubRip and SubtitlesLeftOut, when set, are called before ffmpeg starts with the
	// subtitle streams of the original whose codec Matroska can not hold, which the remux converts
	// to SubRip, or leaves out where no conversion keeps their text (see RemuxSubtitle). Not
	// called for an original holding none, nor for one that could not be probed, whose subtitles
	// are then all copied.
	SubtitlesToSubRip func(streams []*FFProbeBinaryStream)
	SubtitlesLeftOut  func(streams []*FFProbeBinaryStream)
	// AudioConverted, when set, is called before ffmpeg starts with the audio streams of the original
	// whose codec Matroska can not hold, which the remux converts. AudioLeftOut is called
	// with those it leaves out: refused, which ffmpeg can not decode either, silent, without a packet,
	// and unread, whose packets could not be looked for, the error said (see planRemuxAudio). Not
	// called for an original holding none, nor for one that could not be probed, whose audio is then
	// all copied.
	AudioConverted func(converted []RemuxAudioConversion)
	AudioLeftOut   func(refused, silent, unread []*FFProbeBinaryStream)
	// WholeFileRead, when set, is called before the original is read whole for the audio that starts late
	// in it (see planRemuxAudio): some minutes for a large file on a slow disk.
	WholeFileRead func()
	// NewVideoDurationsFromRate gives every packet of the new video the duration of a frame at its
	// frame rate on the output's own clock, in place of the duration it was read with (see
	// remuxVideoDelayArgs, WHY THE DURATIONS ARE CLEARED). For a new video of a constant frame rate
	// written to Matroska without block durations, as the merged encodes of encode are: its packets
	// are read with its default duration on its own clock, the millisecond, which an output on a
	// finer clock wrote on every frame as a block duration that is neither the frame's nor the gap
	// to the next.
	NewVideoDurationsFromRate bool
}

// RemuxSwapVideo replaces the video stream of OriginalFile with the video from
// NewVideoFile while copying the other streams Matroska holds (audio, subtitles,
// attachments), but for the covers of either file, which ffmpeg reads as video
// streams (see the stream mapping below): the caller adds the original's back
// as attachments of the output (see FileCovers). The data streams of the original
// are left out, Matroska holding none (see DataStreamsLeftOut), and its subtitles
// whose codec Matroska can not hold are converted to SubRip or left out (see
// RemuxSubtitle). If EncodeToFLAC is
// true, audio is re-encoded to FLAC with maximum compression; otherwise it is
// copied as-is, but for the streams whose codec Matroska can not hold, converted
// or left out, and those without a packet (see planRemuxAudio). The
// new video starts where the original's did against those
// streams, the first frame of each read for it where its first packet is not a
// keyframe, its first packet giving the start otherwise (see RemuxVideoOffset).
// When ffmpeg fails, the output it left is removed.
func RemuxSwapVideo(ctx context.Context, config RemuxSwapVideoConfig) (err error) {
	// Validate inputs
	if config.OriginalFile == "" {
		return errors.New("original file path cannot be empty")
	}
	if config.NewVideoFile == "" {
		return errors.New("new video file path cannot be empty")
	}
	if config.OutputFilePath == "" {
		return errors.New("output file path cannot be empty")
	}
	// Matroska is required because:
	// - It is the most permissive container for stream copy (handles arbitrary codecs, attachments, subtitles).
	// - It carries HDR container metadata (Colour elements, MaxCLL, MaxFALL) that other containers lack or encode differently.
	if filepath.Ext(config.OutputFilePath) != ".mkv" {
		return errors.New("output file path must have a .mkv extension")
	}
	// Declare the color metadata of the copied video stream explicitly. With -c:v copy ffmpeg
	// copies encoded packets unchanged, but the output stream's codecpar (which the muxer uses to
	// write container-level color tags / Matroska Colour elements) is inherited from the stream
	// actually mapped. The mapped stream may have left these codecpar fields empty or wrong even
	// when its bitstream SEIs are correct, because encoders write SEIs into the encoded frames
	// while muxers write container tags from codecpar, and the two are independent. By probing
	// both files and passing output-side -color_* flags we override the mapped stream's codecpar
	// with the values it is meant to carry: the new video's own when it declares them, since the
	// output holds its pictures, the original's as a fallback for what it does not declare (see
	// RemuxColorRange, RemuxColorSpace, RemuxColorTransfer and RemuxColorPrimaries). This does not
	// affect or create bitstream-level SEIs.
	// The same two probes tell where the video of each file starts: see RemuxVideoOffset.
	var (
		originalVideo *FFProbeBinaryStream
		newVideo      *FFProbeBinaryStream
		videoOffset   time.Duration
	)
	originalStats, originalErr := GetStreamsInfos(ctx, GetStreamsInfosConfig{
		Path:         config.OriginalFile,
		Debug:        config.Debug,
		RuntimeError: config.RuntimeError,
	})
	if originalErr == nil {
		originalVideo = originalStats.VideoTrackSkippingCovers()
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe original file for color metadata and the start of its video: %w", originalErr))
	}
	newStats, newErr := GetStreamsInfos(ctx, GetStreamsInfosConfig{
		Path:         config.NewVideoFile,
		Debug:        config.Debug,
		RuntimeError: config.RuntimeError,
	})
	if newErr == nil {
		newVideo = newStats.VideoTrackSkippingCovers()
	} else if config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("failed to probe the new video file for its color metadata and the start of its video: %w", newErr))
	}
	colorRange := RemuxColorRange(originalVideo, newVideo)
	colorSpace := RemuxColorSpace(originalVideo, newVideo)
	colorTransfer := RemuxColorTransfer(originalVideo, newVideo)
	colorPrimaries := RemuxColorPrimaries(originalVideo, newVideo)
	if config.OriginalColor != nil {
		// a value declared that is not the new video's own is the original's
		var newColors [4]string
		if newVideo != nil {
			newColors = [4]string{newVideo.ColorRange, newVideo.ColorSpace, newVideo.ColorTransfer, newVideo.ColorPrimaries}
		}
		for i, declared := range [4]struct{ property, value string }{
			{"color_range", colorRange}, {"colorspace", colorSpace}, {"color_trc", colorTransfer}, {"color_primaries", colorPrimaries},
		} {
			if declared.value != "" && declared.value != newColors[i] {
				config.OriginalColor(declared.property, declared.value)
			}
		}
	}
	// what becomes of the audio, first: the original is counted from the streams ffmpeg reads
	var audio remuxAudio
	if originalErr == nil {
		if audio, err = planRemuxAudio(ctx, config, originalStats, false); err != nil {
			return
		}
	}
	if originalErr == nil && newErr == nil {
		// where the pictures of each video start, the first frame it decodes to: see
		// RemuxVideoOffset, WHY FROM THE FIRST FRAME DECODED. Decoded in software, no hardware
		// decoder given: the time read is the timestamp of the first frame's packet, which any
		// decoder carries over to the frame, and a read of a few frames needs no device set up (the
		// remux command has none to give).
		for _, file := range []struct {
			path, name string
			stats      *FFProbeStats
			video      *FFProbeBinaryStream
		}{
			{config.OriginalFile, "original file", &originalStats, originalVideo},
			{config.NewVideoFile, "new video file", &newStats, newVideo},
		} {
			if file.video == nil {
				continue
			}
			packet, err := readFirstPacket(ctx, file.path, "V:0", config.Debug)
			if err == nil && packet == nil {
				err = fmt.Errorf("%s lists no packet of the video of %s", FFProbeBinary, file.path)
			}
			if err != nil {
				if config.RuntimeError != nil {
					config.RuntimeError(fmt.Errorf("failed to read the first video packet of the %s, its video placed from the start its probe gives: %w", file.name, err))
				}
				continue
			}
			// ffprobe gives the start of the file to a video it met no packet of
			file.stats.startFromPacket(file.video, *packet)
			// only a stream not starting on a keyframe starts on packets decoding to no frame: see
			// RemuxVideoOffset, WHY ONLY A STREAM NOT STARTING ON A KEYFRAME
			if packet.keyframe {
				continue
			}
			pts, known, err := FirstFrameTime(ctx, CountFramesConfig{
				Path:         file.path,
				Codec:        file.video.CodecName,
				Debug:        config.Debug,
				RuntimeError: config.RuntimeError,
			})
			if err != nil {
				if config.RuntimeError != nil {
					config.RuntimeError(fmt.Errorf("failed to read the first frame of the %s, its video placed from its first packet: %w", file.name, err))
				}
				continue
			}
			file.video.SetFirstFrameTime(pts, known)
		}
		audio.moveStart(&originalStats)
		videoOffset = RemuxVideoOffset(originalStats, newStats)
	}
	// the streams of the original of no type ffmpeg knows, its data streams aside: see the stream mapping
	var unknownMaps []string
	if originalErr == nil {
		var data []*FFProbeBinaryStream
		for _, stream := range audio.streams { // those of no known type found to be audio aside
			switch {
			case stream.CodecType == "data":
				data = append(data, stream)
			case stream.unknownType():
				data = append(data, stream)
				unknownMaps = append(unknownMaps, "-map", "-0:"+strconv.Itoa(stream.Index))
			}
		}
		if len(data) > 0 && config.DataStreamsLeftOut != nil {
			config.DataStreamsLeftOut(data)
		}
	}
	var subtitleMaps, subtitleCodecs []string
	if originalErr == nil {
		var toSubRip, leftOut []*FFProbeBinaryStream
		subtitleMaps, subtitleCodecs, toSubRip, leftOut = remuxSubtitleArgs(originalStats.Streams)
		if len(toSubRip) > 0 && config.SubtitlesToSubRip != nil {
			config.SubtitlesToSubRip(toSubRip)
		}
		if len(leftOut) > 0 && config.SubtitlesLeftOut != nil {
			config.SubtitlesLeftOut(leftOut)
		}
	} else {
		subtitleMaps, subtitleCodecs, _, _ = remuxSubtitleArgs(nil)
	}
	if originalErr == nil {
		if len(audio.converted) > 0 && config.AudioConverted != nil {
			config.AudioConverted(audio.converted)
		}
		if len(audio.refused)+len(audio.silent)+len(audio.unread) > 0 && config.AudioLeftOut != nil {
			config.AudioLeftOut(audio.refused, audio.silent, audio.unread)
		}
	}
	// The streams that would hold back the others, read apart. Not from an original that could not be
	// probed, whose streams are not known.
	var apart bool
	if originalErr == nil {
		var removeApart func()
		apart, removeApart, err = audio.readApart(ctx, config, originalStats, videoOffset)
		defer removeApart()
		if err != nil {
			return
		}
	}
	// Prepare
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	var startArgs []string
	if originalErr == nil && newErr == nil {
		startArgs = audio.startArgs(originalStats, newStats)
	}
	if len(unknownMaps) > 0 || slices.ContainsFunc(newStats.Streams, (*FFProbeBinaryStream).unknownType) {
		args = append(args, "-copy_unknown") // for -map 0 and startArgs: see the stream mapping below
	}
	// Inputs
	args = append(args, "-i", config.OriginalFile)
	if seconds := videoOffset.Truncate(time.Second); apart && seconds != 0 {
		// The whole seconds of the delay on the input, for ffmpeg to read the new video in step with
		// the others: it does not see the delay the output is given. The rest is given there, the
		// clock of an input not holding it (see RemuxVideoOffset, WHY THE DELAY IS ADDED IN
		// MICROSECONDS).
		args = append(args, "-bsf:V", wholeSecondsBSF(int64(seconds/time.Second)))
		videoOffset -= seconds
	}
	args = append(args, "-i", config.NewVideoFile)
	args = append(args, audio.inputs(config.OriginalFile)...) // the audio starting late (see planRemuxAudio), and the streams read apart (see readApart)
	//// stream mapping: video from the encoded merge, everything else from the original
	// The video of the new video file, not the pictures attached to it (1:V, not 1:v): ffmpeg reads
	// a cover (an image attached to a Matroska file, the covr atom of an MP4 file) as a video
	// stream of one picture, and mapped with the video it came out as a video track of its own,
	// in Matroska and in MP4 alike, every stream of the output starting 41 to
	// 42 ms late, the frame of B-frames between the first decoding and presentation timestamps of
	// the video (ffmpeg 9.0.2 and its master build of 2026-12, N-130592, a new video in mpeg4 with
	// -bf 2 and no delay; with H.264 holding two frames of B-frames, 83 ms). The merged encodes
	// carry no cover: the remux command alone can be given one. The original's own covers are
	// left out too, by -0:v: mapped back they come out as such a track and move the output the
	// same way (ffmpeg writes no attached picture of a stream copy into Matroska as an
	// attachment), so they are attached to the output afterwards, by mkvpropedit, with what the
	// original declares of each (FileCovers, ExtractCover). Its other attachments, fonts among
	// them, are attachment streams and are kept here. Every video stream of
	// the new file that is not a cover, not its first alone (1:V, not 1:v:0): a file holding
	// several kept them all before, and does still (TestRemuxSwapVideoKeepsEveryVideo). The
	// colours declared and the delay are the first one's, read past the covers too
	// (FFProbeStats.VideoTrackSkippingCovers), the stream the output holds first.
	// The data streams of the original are left out too (-0:d): ffmpeg's Matroska muxer takes
	// audio, video, subtitle and attachment streams alone, and refused the timecode track (tmcd) of
	// a MOV file and of an MP4 file, and a data stream of an MPEG-TS file, failing the remux before
	// it wrote a packet (ffmpeg 9.0.2 and its master build of 2026-12, N-130592: "Only audio,
	// video, and subtitles are supported for Matroska.", exit status 234 under encode), which
	// encode reached after its whole search. The caller is told which (DataStreamsLeftOut).
	// So are the streams of no type ffmpeg knows, each by its index: MPEG-TS streams whose stream
	// type names no codec and whose bytes are recognised as none (the private sections and the data
	// carousels of a broadcast among them), which -map 0 refuses before anything is written
	// ("Cannot map stream #0:2 - unsupported type.", exit status 234) unless -copy_unknown lets
	// it take them, and which -map -0:<index> then takes back. -ignore_unknown would leave them out
	// too, but such a stream can be the one the file starts with (see remuxStartArgs), which must be
	// mapped there.
	if len(audio.late)+len(audio.apart) == 0 {
		args = append(args,
			"-map", "1:V", // video from encoded merge
			"-map", "0", // all streams from original...
			"-map", "-0:v", // ...except its video streams, covers included (see above)
			"-map", "-0:d", // ...and its data streams, which Matroska can not hold (see above)
		)
		args = append(args, unknownMaps...)         // ...nor its streams of no known type (see above)
		args = append(args, subtitleMaps...)        // ...and its subtitles no conversion keeps (see RemuxSubtitle)
		args = append(args, audio.leftOutMaps()...) // ...and its audio neither copied nor converted (see planRemuxAudio)
	} else {
		args = append(args, "-map", "1:V")
		args = append(args, audio.maps()...) // the same streams, one by one
	}
	//// codecs
	args = append(args, "-c:v", "copy")
	if apart {
		args = append(args, audio.subtitleArgs()...) // converted already (see readApart)
	} else {
		args = append(args, subtitleCodecs...) // copied, but those converted to SubRip (see RemuxSubtitle)
	}
	args = append(args, "-c:t", "copy")
	// the video of the output alone, the new video's: the other streams are not moved
	args = append(args, remuxVideoDelayArgs(videoOffset, config.NewVideoDurationsFromRate)...)
	if config.EncodeToFLAC {
		args = append(args, flacArgs("a")...)
	} else {
		args = append(args, "-c:a", "copy")
	}
	args = append(args, audio.codecs(config.EncodeToFLAC)...) // but for those converted, and those starting late
	//// container-level options (muxer behavior, metadata, color signaling)
	if colorRange != "" {
		args = append(args, "-color_range:v:0", colorRange)
	}
	if colorSpace != "" {
		args = append(args, "-colorspace:v:0", colorSpaceOptionValue(colorSpace))
	}
	if colorTransfer != "" {
		args = append(args, "-color_trc:v:0", colorTransfer)
	}
	if colorPrimaries != "" {
		args = append(args, "-color_primaries:v:0", colorPrimaries)
	}
	if !apart {
		// a stream holding back the others: every packet waits for one of each, in memory, to be written
		// in its place (see readApart, WHY STREAMS ARE READ APART)
		args = append(args, "-max_interleave_delta", "0")
	}
	args = append(args, config.Tags...)
	//// end with output
	args = append(args, config.OutputFilePath)
	//// a second output, of nothing, where a file starts with a stream left out of the first
	args = append(args, startArgs...)
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Remux with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	// Prepare output handling
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stderr pipe: %w", err)
		return
	}
	// Start program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	// Start progress monitoring (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
		close(progressDone)
	}()
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		// What ffmpeg left is no output: the remux refused by the Matroska muxer for a timecode
		// track left 291 bytes with ffmpeg 9.0.2 and 292 with its master build of 2026-12, which
		// ffprobe reads as "End of file", and a caller refusing to overwrite a file (encode, the
		// remux command) refused the next run on it.
		if removeErr := os.Remove(config.OutputFilePath); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("failed to remove the output ffmpeg left: %w", removeErr))
		}
		return
	}
	return
}

// RemuxSubtitleAction is what RemuxSwapVideo does with a subtitle stream of the original file.
type RemuxSubtitleAction int

const (
	// RemuxSubtitleCopied: the stream is copied, Matroska holding its codec.
	RemuxSubtitleCopied RemuxSubtitleAction = iota
	// RemuxSubtitleToSubRip: the stream is decoded and encoded to SubRip (-c:s:<n> srt).
	RemuxSubtitleToSubRip
	// RemuxSubtitleLeftOut: the stream is not mapped.
	RemuxSubtitleLeftOut
)

// matroskaSubtitleCodecs are the subtitle codecs ffmpeg's Matroska muxer writes: those of its codec
// table (ff_mkv_codec_tags, libavformat/matroska.c of ffmpeg 9.0.2), as ffprobe names them. The
// muxer refuses a subtitle stream of any other codec before it writes a packet ("Subtitle codec
// mov_text (94213) is not supported.", exit status 218; for a DVB teletext stream of an MPEG-TS
// file, "Tag [6][0][0][0] incompatible with output codec id '94215'", exit status 183), which failed
// the remux, and encode after its whole search.
//
// It is a list of what is copied, and not of what is refused: a codec missing from it is converted or
// left out, with a line naming it, where one missing from a list of refusals would fail the remux.
// subrip, ass, text and webvtt were copied by 9.0.2 and by its master build of 2026-12 (N-130592),
// whose own table was not read.
var matroskaSubtitleCodecs = map[CodecName]bool{
	"subrip":             true, // S_TEXT/UTF8
	"text":               true, // S_TEXT/UTF8, S_TEXT/ASCII
	"ass":                true, // S_TEXT/ASS, S_TEXT/SSA, S_ASS, S_SSA
	"dvd_subtitle":       true, // S_VOBSUB
	"dvb_subtitle":       true, // S_DVBSUB
	"hdmv_pgs_subtitle":  true, // S_HDMV/PGS
	"hdmv_text_subtitle": true, // S_HDMV/TEXTST
	"arib_caption":       true, // S_ARIBSUB
	"webvtt":             true, // D_WEBVTT/SUBTITLES and the other D_WEBVTT kinds
}

// subRipSubtitleCodecs are the subtitle codecs Matroska can not hold that the remux converts to
// SubRip, each measured keeping its text and its timing (ffmpeg 9.0.2 and its master build of
// 2026-12, N-130592):
//   - mov_text, the timed text of an MP4 or a MOV file: three cues written from SubRip into an MP4
//     file came back as the same times, to the millisecond, and the same text, a cue on two lines
//     and accented letters included. A styled stream (the fonts, colours and positions of the 3GPP
//     timed text format) was not run: SubRip keeps the text, which is what the conversion is for.
//   - eia_608, the closed captions of a MOV file's c608 track: two pop-on captions of an SCC file
//     written into a MOV file came out as the cues the SCC file itself gives converted to SubRip,
//     the same times and text, the decoder's position and font written as SubRip markup
//     (<font face="Monospace">{\an7}HELLO</font>). The MOV muxer drops the last packet of the
//     track, which has no duration: a caption erased by that packet has no end in the file, and the
//     two builds then ended it at different times (3.000 and 2.604 s), the decoder's guess.
//
// SubRip rather than ASS, which ffmpeg's decoders of both produce: ASS times are in centiseconds,
// and a cue ending at 1.125 s came out of the ASS conversion of the mov_text stream at 1.13 s,
// where SubRip keeps the millisecond. Every other codec Matroska can not hold is left out, no
// conversion keeping its text: ttml (stpp, in MP4) and dvb_teletext have no decoder in either
// build ("Decoding requested, but no decoder found"); a bitmap codec (xsub) has no text to give a
// text format; a stream of a codec ffmpeg does not know (no codec name) has nothing to decode.
// The text formats read from subtitle files (microdvd, sami and the others) have decoders, and no
// video container ffmpeg writes holds them as such (a microdvd stream written into MPEG-TS came
// back as a data stream; MP4, MOV and NUT refused it, AVI too): they are left out by the same rule,
// not run.
//
// An ffmpeg built with libzvbi has a decoder for dvb_teletext: neither build here was (9.0.2 failed
// on opening the SubRip encoder, exit status 183). webvtt in an MP4 file (wvtt) could not be made,
// ffmpeg's muxers refusing it, and the MOV demuxer of 9.0.2 does not name it: such a stream has no
// codec name, and is left out (read, not run).
var subRipSubtitleCodecs = map[CodecName]bool{
	"mov_text": true,
	"eia_608":  true,
}

// RemuxSubtitle returns what RemuxSwapVideo does with a subtitle stream of the original file: copied
// when Matroska holds its codec (matroskaSubtitleCodecs), converted to SubRip when Matroska does not
// and a conversion keeps its text (subRipSubtitleCodecs), left out otherwise.
func RemuxSubtitle(stream *FFProbeBinaryStream) RemuxSubtitleAction {
	switch {
	case matroskaSubtitleCodecs[stream.CodecName]:
		return RemuxSubtitleCopied
	case subRipSubtitleCodecs[stream.CodecName]:
		return RemuxSubtitleToSubRip
	default:
		return RemuxSubtitleLeftOut
	}
}

// remuxSubtitleArgs returns the options RemuxSwapVideo gives ffmpeg for the subtitle streams of the
// original file, given its streams: the maps leaving out those no conversion keeps (-map
// -0:<index>, to follow -map 0), and the codecs (-c:s copy, then -c:s:<n> srt for each stream
// converted), with the streams converted and those left out. The <n> of -c:s:<n> counts the
// subtitle streams of the output, which are the original's in their order, those left out not
// counted: the video of the output comes from the new video file alone (1:V). The later option wins
// over -c:s copy for the stream it names (an ASS stream named so came out SubRip, its neighbours
// copied, both builds). Given no streams, every subtitle is copied: the original could not be
// probed.
func remuxSubtitleArgs(streams []*FFProbeBinaryStream) (maps, codecs []string, toSubRip, leftOut []*FFProbeBinaryStream) {
	codecs = []string{"-c:s", "copy"}
	n := 0
	for _, stream := range streams {
		if stream.CodecType != "subtitle" {
			continue
		}
		switch RemuxSubtitle(stream) {
		case RemuxSubtitleLeftOut:
			maps = append(maps, "-map", "-0:"+strconv.Itoa(stream.Index))
			leftOut = append(leftOut, stream)
			continue
		case RemuxSubtitleToSubRip:
			codecs = append(codecs, "-c:s:"+strconv.Itoa(n), "srt")
			toSubRip = append(toSubRip, stream)
		}
		n++
	}
	return
}

// RemuxVideoOffset returns the delay RemuxSwapVideo gives the new video file for its video to start
// where the original's did against the streams kept from the original, given the probes of both
// files: how long after the start of its file the first frame of the original's video is
// presented, minus the same for the new video (FFProbeStats.StreamFirstFrameInFile). RemuxSwapVideo
// reads the first frame (FirstFrameTime) of each video whose first packet is not a keyframe
// (readFirstPacket); a probe whose first frame was not read, a video starting on a keyframe
// among them, gives the start of its video, its first packet: the time ffmpeg gives the first frame
// of a video starting on a keyframe can be a guess, as for AVI (see WHY ONLY A STREAM NOT STARTING
// ON A KEYFRAME).
//
// # WHY THE NEW VIDEO IS DELAYED
//
// ffmpeg brings every input file to 0: it takes the start of the file, the one of its earliest
// stream, off every timestamp of the file. A video starting after its file keeps that gap against
// the other streams of the same file, and the video of another file does not: the merged encodes
// are video only, their video would land at 0, next to audio and subtitles whose own video started
// later. A source whose video starts 123 ms after its audio (a 288 frames clip at 23.976 fps, H.264
// and AC-3 in Matroska) comes out so with every frame early against the audio by the whole gap: 122
// to 123 ms from the remux command given its master, 123 ms from encode, on the file and on a
// pre-split directory. Delayed by the gap, the video of those outputs has the timestamps of the
// source's, frame by frame, and their other streams did not move (checked packet by packet, with
// two audio tracks and subtitles as well).
//
// # WHY FROM THE FIRST FRAME DECODED
//
// A stream copy cut between two keyframes starts the video on packets that decode to no frame, and
// ffprobe starts the video on the first of them, where the master, the encodes and the output hold
// the decoded frames alone, the first one on the first keyframe. A Matroska source of 6 s of
// testsrc2 at 23.976 fps in H.264 (a keyframe every 24 frames, two B-frames) with AAC audio, copied
// from 0.4 s with those packets (-copyinkf), starts its file at 26.66 ms, its video at 183.92 ms,
// and its first frame at 601 ms: delayed from the first packet, the output of encode (libx265) had
// every one of its 120 frames 416.58 to 417.54 ms early against its audio, in Matroska and in
// MPEG-TS (416.588 to 417.543 ms), and so did the output of a pre-split directory of its frames
// given that source as original; cut from a libx265 source (an open GOP, its first keyframe a CRA
// whose leading pictures the decoder drops), 583.42 to 584.38 ms early; cut from an MPEG-2 source
// in MPEG-PS, 583.412 to 584.368 ms early. Delayed from the first frame, the frames of those outputs
// are within half a millisecond of the source's (-0.46 to +0.50 ms; in MPEG-TS -0.453 to +0.502 ms,
// the 1/90000 of the source's frames, the millisecond of the merged encodes and the 10 µs of the
// output rounding each in turn; in MPEG-PS -0.448 to +0.508 ms, the first frame having no timestamp
// of its own there and ffmpeg placing it one tick of 1/90000 after the same frame in a copy without
// the packets before it), their audio the same packets. TestRemuxSwapVideoCutBeforeKeyframe replays
// the cuts.
//
// The new video is read the same way, the remux command being given any file: a copy of that
// source's video with 3 fewer of those packets, given as the new video, came out up to 125.21 ms
// early delayed from the first packets.
//
// # WHY ONLY A STREAM NOT STARTING ON A KEYFRAME
//
// The first frame is read only for a video whose first packet is not flagged as a keyframe
// (readFirstPacket; VideoStartsOnKeyframe says why that flag): a video starting on one is placed
// from its first packet. A keyframe is where a decoder starts, so such a video decodes to a frame
// from its first packet on, and the start ffprobe gives it is its first picture's: the read would
// only repeat it, or replace it with a guess. AVI records no presentation timestamp, and ffmpeg
// gives the first frame of an AVI file a time guessed from the reordering: 83.417 ms for H.264 with
// two B-frames at 23.976 fps (the master build of 2026-12 and 9.0.2 alike), 41.708 ms for MPEG-4
// Part 2 with B-frames, where the video starts with its audio at 0. A clip whose frame 48 flashes
// as its audio starts a tone, 2002 ms in, written to AVI so: read from that frame, the output of
// encode (libx265) had the flash 83.42 ms after the tone with H.264, and 18.73 ms after it with
// MPEG-4 Part 2 and MP3 audio; placed from the first packet, 0 ms and 22.98 ms before it (the MP3's
// own delay). Keying the read on timestamps was tried and rejected: a first packet without a
// presentation timestamp is no sign of a cut (AVI records none, ffmpeg deducing some: none of the
// 144 packets of the H.264 clip, 95 of the 144 of the MPEG-4 Part 2 one, its first packet not among
// them; MPEG-PS left 39 of 122 without one in a stream starting on a keyframe), and a cut in
// MPEG-PS starts on packets that carry one. Two rules were run, on the first packet and on the
// first 64: one left the MPEG-PS cut 584 ms early, the other read the MPEG-4 Part 2 AVI file from
// its guess.
//
// Measured with ffprobe (-show_entries packet=flags -read_intervals %+#1): the first video packet
// was flagged as a keyframe in every one of 17 sources starting on one (H.264, HEVC, MPEG-2 and
// MPEG-4 Part 2; Matroska, MP4 with and without an edit list, MPEG-TS, MPEG-PS and AVI), a libx265
// stream copied from a CRA picture followed by its leading pictures among them, whose start
// ffprobe gives at its first frame (1.001 s both); and in none of the 7 cut between two keyframes
// by a stream copy keeping the packets before the first one (-copyinkf; H.264 in Matroska, MPEG-TS
// and AVI, HEVC in Matroska, MPEG-2 in MPEG-PS). The outputs of encode built before the read and
// with it, ffmpeg -map 0 -c copy -f framemd5 diffed, are the same packets for the 17 and for a
// pre-split directory of a source whose video starts 123 ms after its audio, and the remux command
// given that source and a new video starting 333.67 ms after its own audio wrote the same packets
// too. A cut in AVI is read from its first frame, whose time is ffmpeg's guess: the H.264 clip
// above cut so, its flash and its tone together when written, came out with the flash 71.66 ms
// after the tone, as ffmpeg reads the cut itself (71.67 ms), where placed from its first packet it
// came 595.67 ms before it.
//
// Not verified: a video whose first packet is a keyframe followed by decodable leading pictures
// (RADL pictures of HEVC, presented before it) is placed from its first packet, so if ffmpeg outputs
// those pictures it comes out late by their span. None could be produced: libx265 with radl=2
// wrote IDR_W_RADL pictures and no RADL picture, kvazaar CRA pictures followed by RASL pictures
// alone, and the RASL NAL units of a cut rewritten as RADL by hand gave a non-conforming stream
// whose first frame ffmpeg still gave as the CRA picture. A possible check, not run: read the
// first frame too where one of the first packets after the keyframe (the first 8, say) carries a
// presentation timestamp below the keyframe's, at the cost of one frame decoded for every stream
// starting on a keyframe followed by leading pictures.
//
// The read of a cut prints the lines the decoder logs on the packets that decode to no frame
// ("non-existing PPS 0 referenced", "no frame!"), as every count of such a source does: 216 error
// lines from encode with --debug on the MPEG-TS cut above, 180 without that read. They are left as
// they are: those packets are damaged as far as a decoder can tell.
//
// # WHY THE DELAY IS ADDED IN MICROSECONDS
//
// -itsoffset, which applied it first, is rounded to the time base of the input it is given
// (fftools/ffmpeg_demux.c: the input's offset rescaled to each packet's time base), the
// millisecond of the merged encodes, a Matroska file holding video alone with ffmpeg 9.0.2 and
// with its master build of 2026-12 (N-130592) alike. That master build writes the output, which
// holds the original's audio, at 1/100000 (10 µs), a clock that holds 12.35 ms: a source whose
// video starts 12.35 ms after its audio (3 s of 320x180 testsrc2 in FFV1 at 23.976 fps, written
// to MOV at 1/100000 and moved by -itsoffset 0.012345, joined with FLAC audio in Matroska) came
// out of encode with libx265 delayed by 12 ms, 24 of its 72 frames more than half a millisecond
// from the source's, 0.81 ms at most. The delay is now added to the timestamps in microseconds,
// the precision of the gap (FFProbeStats.StreamFirstFrameInFile), and the muxer of the output rounds
// the sum once to its clock (see remuxVideoDelayArgs): the same encode came out with its frames
// within half a millisecond of the source's (-0.46 to +0.50 ms), its audio the same packets.
// Where the output's clock is the millisecond (9.0.2, or an original holding no audio), a new
// video in whole milliseconds is moved by the delay rounded to the millisecond, which is what
// -itsoffset gave, but for a negative delay ending on an exact half millisecond. Both round half
// away from zero, -itsoffset the delay alone and this the sum, which is positive: a delay of
// -122.5 ms (an original whose video starts 0.5 ms after its audio, given to the remux command
// with a new video starting 123 ms after its own audio) put every frame 0.5 ms early against the
// original's with -itsoffset and puts it 0.5 ms late now, within half a millisecond either way,
// and with 9.0.2 its 60 video packets of 60 differ. Only the remux command given a new video
// starting after its own file reaches it: the merged encodes of encode start with their video, so
// its delay is never negative. Otherwise the packets are the same: with 9.0.2, that encode, an
// encode of a pre-split directory and the remux command given delays of +123 ms, +0.5 ms,
// -500 ms and 0, and with the master build the remux command given +123 ms, -500 ms and 0.
//
// Setting the output's clock to the millisecond instead (the muxer's -timestamp_scale) was rejected:
// ffmpeg 9.0.2 refuses the option (exit status 8), and the master build then rounds the original's
// audio to it (the first packets of a FLAC stream at 0, 21 and 43 ms, where the original has them at
// 0, 21.33 and 42.67).
//
// # WHY THE GAP IS READ THAT WAY
//
//   - The start of the video minus the start of the file, not the start of the video alone: a
//     source moved whole by half a second (audio at 0.500 s, video at 0.623 s) needs 0.123 s, its
//     file being brought to 0 as any other. Delayed by 0.623 s, its video came out half a second
//     late.
//   - Read from the original, not from the master or the segments: the master numbers its frames
//     at the frame rate and holds the gap rounded to a frame (0.125 s for 0.123 s at 23.976 fps),
//     and the segments are cut with their timestamps reset.
//   - Minus the gap of the new video in its own file, which ffmpeg keeps: the remux command is
//     given any file. An output of sptenc given back as the new video of the same original holds
//     the gap already (video at 0.123 s, audio at 0): delayed again, its video came out at 0.246 s.
//     The merged encodes start with their file, and so does a master (0.125 s, video and file).
//
// # EDGE CASES
//
//   - A file whose cover ffmpeg lists before its video: the gap is the video's, read past the
//     covers (FFProbeStats.VideoTrackSkippingCovers), the stream the remux maps.
//   - A source whose audio starts after its video needs no delay: its video starts with its file,
//     and the audio keeps its own gap, both being timestamps of the original, once ffmpeg counts
//     the file from its start, which it does not by itself for every container (see remuxStartArgs).
//   - A file that does not tell where it starts or where its video does (ffprobe's N/A) can not be
//     compared: no delay.
//   - A video starting too late for ffprobe to meet a packet of it, which it gives the start of the file:
//     RemuxSwapVideo gives it the time of its first packet (FFProbeStats.startFromPacket). A Matroska
//     one starting 8 s after its audio came out 8 s early.
//   - A first frame that could not be read (ffmpeg failed, said by RemuxSwapVideo's RuntimeError)
//     or holds no timestamp: the start of that video, its first packet.
//   - The output can be no closer to the original than its clock and the new video's allow. On a
//     clock of 10 µs (the master build's output holding audio) the frames of merged encodes come
//     within half a millisecond of the original's, their own rounding. On the millisecond (9.0.2,
//     or an original holding no audio), an original whose frames carry a sub-millisecond phase
//     has them within 1 ms of the output's instead of half of one: the new video's frames are
//     whole milliseconds from 0, and the delay is rounded with them. The phase is in the
//     original's frames either as fractions of a millisecond, on a clock finer than it (an MP4
//     file whose video starts at 0.125125 s: 0.58 ms at most on 288 frames, 24 of them beyond
//     half a millisecond), or in whole milliseconds rounded from such fractions (the source above
//     written by 9.0.2 into Matroska from the MOV file by a stream copy, at 1/1000: 24 of 72
//     frames 1 ms from the output's, before and after the delay moved to microseconds).
func RemuxVideoOffset(original, newVideo FFProbeStats) time.Duration {
	originalGap, known := original.StreamFirstFrameInFile(original.VideoTrackSkippingCovers())
	if !known {
		return 0
	}
	newGap, known := newVideo.StreamFirstFrameInFile(newVideo.VideoTrackSkippingCovers())
	if !known {
		return 0
	}
	return originalGap - newGap
}

// remuxKeeps tells whether the output holds a stream of the original, going by its type and by its
// codec, that of its audio aside (see planRemuxAudio).
func remuxKeeps(stream *FFProbeBinaryStream) bool {
	switch stream.CodecType {
	case "video", "data":
		return false
	case "subtitle":
		return RemuxSubtitle(stream) != RemuxSubtitleLeftOut
	}
	return !stream.unknownType()
}

// remuxStartArgs returns the second output RemuxSwapVideo gives ffmpeg, one that writes nothing, for
// ffmpeg to count both files from the start their probes give, the one RemuxVideoOffset counts from:
// "-map <file>:<index> -c copy -t 0 -f null -" for the stream each file starts with, where the first
// output holds none starting so. Nil where it holds one of each file, which leaves the command as it
// is without it.
//
// # WHY A STREAM THE OUTPUT DOES NOT HOLD IS MAPPED
//
// ffmpeg takes the start of an input off its timestamps, and for the containers whose timestamps can
// jump (MPEG-TS and MPEG-PS among them) moves that start first to the earliest of the streams mapped
// ("Correcting start time of Input #0 by 494667 us", at -loglevel verbose). The remux maps the
// original without its video: where that starts first, the audio and the subtitles came out early by
// the gap to the earliest of them, and the video late against them by as much. 3 s of 320x180 at
// 24000/1001 in MPEG-TS whose AC-3 audio starts 494.667 ms after its video: every frame 494.667 ms
// late, from the remux command and from encode, status 0; 489.978 ms in MPEG-PS with MP2 audio, and
// the gap to the first of the streams kept where a stream left out starts the file (a data stream,
// or the video before teletext subtitles). With that stream mapped, 0.003 ms at most with ffmpeg's
// master build of 2026-12 (N-130592) and 0.333 ms with 9.0.2, the rounding of their clocks
// (BENCHMARKS.md, The start of a file at the remux).
//
// The new video file is held the same way: its video alone is mapped, and an MPEG-TS file whose
// audio starts first would have its video counted from the video, where its gap is counted from the
// file.
//
// # WHY NOT THE GAP COUNTED FROM THE EARLIEST STREAM MAPPED
//
// It needs to know which containers ffmpeg does so for, which no probe says, and the list changes
// with the build: 9.0.2 moves the start of an Ogg file, the master build does not. Mapping the stream
// the file starts with needs no list: a file whose start is mapped is not moved, whatever its
// container.
//
// # WHY NOT -copyts
//
// With -copyts and each file moved by its own start (-itsoffset), no start depends on what is mapped
// either, and it gave the same placements on every file whose timestamps do not jump. But it turns off
// ffmpeg's correction of the jumps: the audio of two MPEG-TS files joined byte for byte, which encode
// takes, its second half going back to the start of the first, had that whole half written on one
// timestamp, the last of the first one, where the correction puts it after it.
//
// # WHY AN OUTPUT OF 0 SECONDS
//
// -t 0 ends the output on its first packet, so the packets of the stream mapped here take no part in
// that correction, which is shared by the streams of a file: on those joined files, the video read to
// its end there moved the audio of the second half 3 s later still, the video's own jump added to
// the audio's, where the frames of the encode follow one another.
//
// # WHY THE VIDEO BEFORE ANOTHER STREAM STARTING WITH THE FILE
//
// ffprobe gives the start of the file to a stream whose first packet it did not meet, or that has
// none. Mapped here, such a stream (a data stream listed before the video) kept this output waiting
// for its first packet, and the first one, interleaving without a limit, kept in memory the audio
// read meanwhile: 277 MB for 217 MB of audio over 5 minutes, where the video, whose packets are
// there from the start, takes 39 MB.
//
// # LIMITS
//
//   - Reading an MP4 or a MOV file whose video starts before every stream kept, ffmpeg reads its
//     video too, which it skips when nothing maps it (60.4 MB of a 65.7 MB ProRes file, 7.1 MB
//     without): no probe tells that the start of such a file needs no holding.
//   - An audio stream of an MPEG-TS file silent for more than 10 s, its packets missing, comes out
//     without that hole: ffmpeg takes it for a jump of the timestamps (its -dts_delta_threshold),
//     and closes it so reading the whole file too.
//   - No other command does this, nor needs it: the others read the video alone, concat and the
//     pre-split directories take Matroska and MP4, and a cover is a picture without a time.
//
// audioLeftOut are the audio streams of the original the output does not hold.
func remuxStartArgs(original, newVideo FFProbeStats, audioLeftOut ...*FFProbeBinaryStream) (args []string) {
	startStream := func(stats FFProbeStats, mapped func(*FFProbeBinaryStream) bool) *FFProbeBinaryStream {
		var start *FFProbeBinaryStream
		var anyMapped bool
		for _, stream := range stats.Streams {
			gap, known := stats.StreamStartInFile(stream)
			atStart := known && gap <= time.Microsecond // the precision ffprobe prints both with
			switch {
			case mapped(stream):
				if atStart {
					return nil
				}
				anyMapped = true
			case atStart && stream.Disposition.AttachedPic == 0 && (start == nil || start.CodecType != "video" && stream.CodecType == "video"):
				start = stream
			}
		}
		if !anyMapped {
			return nil // nothing of the file to place
		}
		return start
	}
	for i, stream := range []*FFProbeBinaryStream{
		startStream(original, func(stream *FFProbeBinaryStream) bool {
			return remuxKeeps(stream) && !slices.Contains(audioLeftOut, stream)
		}),
		startStream(newVideo, func(stream *FFProbeBinaryStream) bool {
			return stream.CodecType == "video" && stream.Disposition.AttachedPic == 0
		}),
	} {
		if stream != nil {
			args = append(args, "-map", fmt.Sprintf("%d:%d", i, stream.Index))
		}
	}
	if args == nil {
		return nil
	}
	return slices.Concat(args, remuxNoOutput)
}

// remuxNoOutput are the options, after its -map, of the output of the remux that writes nothing.
var remuxNoOutput = []string{"-c", "copy", "-t", "0", "-f", "null", "-"}

// remuxVideoDelayArgs returns the output options RemuxSwapVideo gives the video of the output to
// delay it by offset (see RemuxVideoOffset, WHY THE DELAY IS ADDED IN MICROSECONDS), and to clear
// the durations of its packets when clearDurations is set (see WHY THE DURATIONS ARE CLEARED). None
// for a delay of 0 and durations kept. For a delay, the stream copy hands the setts bitstream
// filter the timestamps in microseconds (-time_base), the precision of the delay
// (FFProbeStats.StreamFirstFrameInFile), setts adds the delay there, and the muxer rounds the sum
// once to its own clock. Without a delay the timestamps are handed through as they are, setts given
// the identity, its pts and dts both written: a setts given neither sets both to its ts expression,
// the dts, which moved the presentation timestamps of the merged encodes onto their decode
// timestamps and the audio 83 ms against them (ffmpeg's master build of 2026-12, N-130592, with
// duration=0 alone). A missing timestamp (NOPTS) is kept missing: ffmpeg's rescaling of a packet
// keeps it (av_packet_rescale_ts), and the expression does not compute with it. The expressions are
// quoted, their commas separating the filters of a bitstream filter list otherwise.
//
// # WHY THE DURATIONS ARE CLEARED
//
// ffmpeg's Matroska demuxer gives a packet without a block duration the track's default duration
// on the clock of the file (matroskadec.c): 41.708333 ms at 23.976 fps for the merged encodes,
// video alone at 1/1000, read as 41 ms by ffmpeg 9.0.2, which divides, and as 42 ms by its master
// build of 2026-12 (N-130592), which rounds to the nearest. The muxer writes a block duration where
// the duration of a packet is neither the floor nor the ceiling of the default duration on its own
// clock (matroskaenc.c, mkv_write_block). On the millisecond (9.0.2, or the master build with an
// original holding no audio) 41 and 42 are those and nothing is written; on the 10 µs of the master
// build writing an original's audio beside it, 4200 is neither 4170 nor 4171, and every frame of
// the output carried a block duration of 42 ms, 0.29 ms longer than the default duration the same
// track declares, and 1 ms longer than the gap to the next frame on 21 of 71 frames of a 3 s clip.
// A duration of 0 is filled by libavformat with one frame at the stream's average frame rate on
// the output's clock (mux.c, guess_pkt_duration), the rate the muxer writes the default duration
// from: 4171, no block duration written, the track's default duration standing for every frame,
// as on the millisecond. (Read in libavformat of 9.0.2 and of a master of 2026-12 which is not
// exactly N-130592; what they do was checked with both builds.)
//
// Rejected: writing the duration of a frame computed from the rate, in microseconds. It gave the same
// packets, and the caller would have to give the rate.
func remuxVideoDelayArgs(offset time.Duration, clearDurations bool) []string {
	microseconds := offset.Round(time.Microsecond).Microseconds()
	var duration string
	if clearDurations {
		duration = ":duration=0"
	}
	if microseconds == 0 {
		if !clearDurations {
			return nil
		}
		return []string{"-bsf:v", "setts=pts='if(eq(PTS,NOPTS),NOPTS,PTS)':dts='if(eq(DTS,NOPTS),NOPTS,DTS)'" + duration}
	}
	delayed := func(timestamp string) string {
		return fmt.Sprintf("'if(eq(%[1]s,NOPTS),NOPTS,%[1]s%+[2]d)'", timestamp, microseconds)
	}
	return []string{"-time_base:v", "1/1000000", "-bsf:v", "setts=pts=" + delayed("PTS") + ":dts=" + delayed("DTS") + duration}
}

// RemuxColorRange returns the color range RemuxSwapVideo declares for the video it takes from the
// new video file, given the video streams of both files (nil when a file has none or could not be
// probed): the range of the new video when it declares one, the range of the original's otherwise.
//
// # WHY THE NEW VIDEO'S RANGE, NOT THE ORIGINAL'S
//
// The range tells how to read the pixel values: limited ("tv": black at 64, white at 940 in
// 10 bits) or full ("pc": 0 and 1023). It describes a stream, and the stream is the new video's,
// whose pixels are not always in the original's range: a full range source is converted to limited
// range when the master is written, ffmpeg's FFV1 encoder declaring limited range only
// (color_ranges in libavcodec/ffv1enc.c). The encodes of the master are limited range, their first
// decoded frame says so, and declaring the original's range wrote "pc" in the container over them
// (measured with ffmpeg 9.0.2 on 8-bit H.264, 8-bit HEVC and 10-bit HEVC full range sources, with
// libx265, hevc_nvenc, libsvtav1 and av1_nvenc).
//
// Only the container is wrong then, the video stream is the same, and what it misleads depends on
// what reads it. ffmpeg's HEVC and AV1 decoders take the range from the stream (for HEVC, limited
// by default when the stream declares none, as with hevc_nvenc): they rendered those outputs the
// same either way, while MediaInfo (24.01) reported them as full range. ffmpeg's H.264 decoder
// takes it from the container when the stream declares none: a limited range H.264 video grafted
// onto a full range original by the remux command was rendered washed out, the luma of the
// rendered picture spanning 26 to 217 instead of 15 to 228 (out of 255).
//
// Writing limited range whenever the original is full range was rejected: read from the new video,
// the range is right whatever the new video went through. The segments of a pre-split directory
// were not necessarily cut from a master, the remux command is given any new video, and ffmpeg
// versions before 7.1, in which the FFV1 encoder declares no range, were not checked.
//
// # WHY THE FULL RANGE IS NOT KEPT INSTEAD
//
// Keeping a full range source in full range down to the output, which would have kept the
// original's range right, was not attempted: it changes the frames every encoder and every VMAF
// computation are given, not the remux. The conversion loses nothing from 8 bits (each level of
// the source gets a 10-bit level of its own), and little from 10 bits (the 1024 luma levels of the
// source share the 877 of the limited range).
//
// # EDGE CASES
//
//   - The new video declares no range: the original's is declared. ffprobe reports the range of the
//     container, else the one of the stream, so it takes a stream without any range in a container
//     without any, such as H.264 without video signal type (HEVC without it is read as limited
//     range, its default, and AV1 always carries one). The encodes of the master declare one with
//     the four encoders above: ffmpeg declares the master limited range even when the source
//     declares no range.
//   - The remux command is given any new video: a full range one grafted onto a limited range
//     original is declared full range, as its stream is.
func RemuxColorRange(originalVideo, newVideo *FFProbeBinaryStream) string {
	if newVideo != nil && (newVideo.ColorRange == "tv" || newVideo.ColorRange == "pc") {
		return newVideo.ColorRange
	}
	if originalVideo != nil {
		return originalVideo.ColorRange
	}
	return ""
}

// RemuxColorSpace returns the matrix (colorspace) RemuxSwapVideo declares for the video it takes
// from the new video file, given the video streams of both files (nil when a file has none or could
// not be probed), as ffprobe names it: the matrix of the new video when it declares one, the
// original's otherwise, provided both hold the same kind of pictures, RGB or YUV.
//
// # WHY THE NEW VIDEO'S MATRIX, NOT THE ORIGINAL'S
//
// The matrix tells how to turn the YUV of a stream back into RGB: like the range (see
// RemuxColorRange), it describes a stream, and the stream is the new video's. An RGB source
// declares the identity ("gbr" for ffprobe), and its master is converted to YUV with a matrix the
// master and its encodes declare (see YUVMatrix). Declaring the original's identity over the output
// would declare a YUV video as RGB, and does not get that far: ffmpeg's -colorspace option names
// the identity "rgb" and refuses "gbr", so every encode of an RGB source failed at its last step,
// the remux, after the whole search (measured with libx265, hevc_nvenc, libsvtav1 and av1_nvenc),
// and so did the remux command given an RGB original.
//
// A YUV source keeps its matrix down to the new video: the master keeps the one of the frames the
// source decodes to (checked on 8-bit 4:2:0, 10-bit 4:2:0 and full range 10-bit 4:4:4 sources
// declaring BT.709), and the encodes keep the master's (checked with the four encoders above; run
// from plain ffmpeg command lines on FFV1 files of limited range declaring bt709, bt2020nc or
// smpte170m, they declared the same range and matrix). The output declares the source's matrix for
// those.
//
// # EDGE CASES
//
//   - The new video declares no matrix: the original's is declared when both hold the same kind of
//     pictures, judged by their pixel formats. An RGB original's matrix is never declared over a
//     YUV video, nor a YUV original's over an RGB one: no matrix then, rather than a wrong one. A
//     new video that could not be probed counts as YUV, what sptenc encodes.
//   - ffprobe leaves an unspecified matrix out, "unknown" and "reserved" declare nothing either.
//   - The identity is returned as ffprobe names it, "gbr": RemuxSwapVideo hands it to ffmpeg as
//     "rgb" (see colorSpaceOptionValue).
func RemuxColorSpace(originalVideo, newVideo *FFProbeBinaryStream) string {
	declared := func(matrix string) bool {
		return matrix != "" && matrix != "unknown" && matrix != "reserved"
	}
	if newVideo != nil && declared(newVideo.ColorSpace) {
		return newVideo.ColorSpace
	}
	newRGB := newVideo != nil && IsRGBPixelFormat(newVideo.PixFmt)
	if originalVideo != nil && declared(originalVideo.ColorSpace) && IsRGBPixelFormat(originalVideo.PixFmt) == newRGB {
		return originalVideo.ColorSpace
	}
	return ""
}

// RemuxColorTransfer returns the transfer RemuxSwapVideo declares for the video it takes from the
// new video file, given the video streams of both files (nil when a file has none or could not be
// probed), as ffprobe names it: the transfer of the new video when it declares one, the original's
// otherwise.
//
// # WHY THE NEW VIDEO'S TRANSFER, NOT THE ORIGINAL'S
//
// The transfer tells how the values of the pictures turn into light: like the range and the matrix
// (see RemuxColorRange and RemuxColorSpace), it describes a stream, and the stream is the new
// video's. The output holds the pictures of the new video and takes everything else from the
// original. A new video made from the original declares the original's transfer: the master keeps
// the one of its source, an RGB source's included (TestFFV1VideoMasterRGB), and the encodes keep
// their input's (checked with libx265, hevc_nvenc, libsvtav1 and av1_nvenc on a clip declaring
// smpte170m, ffmpeg's master build of 2026-12-23, with plain ffmpeg command lines and not the
// encoder functions of this package, which add no -color_* option; hevc_videotoolbox's writes the
// colours in the bitstream too, see HEVCVideoToolboxEncodeQP), so the output of a source declares
// what it did.
// The segments of a pre-split directory are another matter: an upscaler delivers them, and may
// have converted them on the way. Declaring the original's transfer over them wrote PQ
// (smpte2084) in the container of an output whose segments, and so whose pictures, declared
// BT.709's transfer, given an original file declaring PQ: encode ended with status 0, a warning at
// the end of its run the only line saying so (libx265, three segments of 12 frames). What the
// original still gives, for a new video declaring none, is told to OriginalColor.
//
// # EDGE CASES
//
//   - The new video declares no transfer: the original's is declared, for RGB and YUV pictures
//     alike. Unlike the matrix, which says how the YUV of a stream turns back into RGB and means
//     nothing of RGB pictures, the transfer describes the colors of the pictures however they are
//     coded: an RGB source's master, converted to YUV, keeps the source's transfer.
//   - ffprobe leaves an unspecified transfer out, "unknown" and "reserved" declare nothing either.
//     Neither is declared from the original then: ffmpeg's -color_trc option refuses "reserved"
//     (checked with ffmpeg 9.0.2 and a master build of 2026-12-23), and the remux failed with exit
//     status 234 on an MPEG-2 original that ffprobe 9.0.2 reports declaring it, when the
//     original's transfer was declared whatever it was.
//   - The remux command is given any new video: one declaring its own transfer is declared with it.
func RemuxColorTransfer(originalVideo, newVideo *FFProbeBinaryStream) string {
	declared := func(transfer string) bool {
		return transfer != "" && transfer != "unknown" && transfer != "reserved"
	}
	if newVideo != nil && declared(newVideo.ColorTransfer) {
		return newVideo.ColorTransfer
	}
	if originalVideo != nil && declared(originalVideo.ColorTransfer) {
		return originalVideo.ColorTransfer
	}
	return ""
}

// RemuxColorPrimaries returns the primaries RemuxSwapVideo declares for the video it takes from the
// new video file, given the video streams of both files (nil when a file has none or could not be
// probed), as ffprobe names them: the primaries of the new video when it declares them, the
// original's otherwise.
//
// # WHY THE NEW VIDEO'S PRIMARIES, NOT THE ORIGINAL'S
//
// The primaries tell which red, green and blue the values of the pictures stand for: like the
// transfer (see RemuxColorTransfer), they describe the pictures of a stream, and the stream is the
// new video's. A new video made from the original declares the original's primaries (the master
// and the encodes keep them, checked as the transfer was), and the segments of a pre-split
// directory are an upscaler's, which may have converted them: an SD original declaring smpte170m
// primaries with segments upscaled to BT.709's would have its primaries written over pictures that
// are not in them.
//
// # EDGE CASES
//
//   - The new video declares no primaries: the original's are declared, for RGB and YUV pictures
//     alike, as the transfer is (see RemuxColorTransfer).
//   - ffprobe leaves unspecified primaries out, "unknown" and "reserved" declare nothing either.
//     Neither is declared from the original then: ffmpeg's -color_primaries option refuses
//     "reserved", as its -color_trc option does (see RemuxColorTransfer).
//   - The remux command is given any new video: one declaring its own primaries is declared with
//     them.
func RemuxColorPrimaries(originalVideo, newVideo *FFProbeBinaryStream) string {
	declared := func(primaries string) bool {
		return primaries != "" && primaries != "unknown" && primaries != "reserved"
	}
	if newVideo != nil && declared(newVideo.ColorPrimaries) {
		return newVideo.ColorPrimaries
	}
	if originalVideo != nil && declared(originalVideo.ColorPrimaries) {
		return originalVideo.ColorPrimaries
	}
	return ""
}

// colorSpaceOptionValue returns the value ffmpeg's -colorspace option takes for a matrix as ffprobe
// names it: the option knows the identity of RGB streams as "rgb", and refuses the "gbr" ffprobe
// prints. It takes the other names ffprobe prints for a matrix as they are, but "reserved", which
// RemuxColorSpace never returns (checked with ffmpeg 9.0.2).
func colorSpaceOptionValue(matrix string) string {
	if matrix == "gbr" {
		return "rgb"
	}
	return matrix
}
