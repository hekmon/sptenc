package ffmpeg

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/processpriority"

	"github.com/hekmon/sptenc/childprocess"
)

const (
	// remuxAudioLag is how long an audio stream of the original can stay without a packet while another
	// has some and still be read with it: half of what ffmpeg's muxer waits for a stream by default
	// (-max_interleave_delta, 10 s).
	remuxAudioLag = 5 * time.Second
	// remuxTrackClock is the clock the subtitles are given back from the files they are written into,
	// where their times are multiplied by a thousandth of it, those files holding milliseconds: it holds
	// the ticks of MPEG (1/90000) and the finest of a Matroska output (10 µs) exactly.
	remuxTrackClock = 900000
	// remuxTrackShift is added to those times, in seconds: a line can come before what ffmpeg takes for
	// the start of the file (the first lines of an MPEG-TS file starting before its video), and Matroska
	// holds no negative time. It is over the 26.5 hours the timestamps of MPEG span.
	remuxTrackShift = 100000
)

// remuxApart is an input of the remux holding streams of the original read apart from its other ones.
type remuxApart struct {
	args    []string                        // its options and its path, as ffmpeg is given them
	streams map[*FFProbeBinaryStream]string // what names each in it, as -map takes it
	carrier string                          // what names there the stream carrying its own, empty for none (see carrierOf)
	lines   int                             // of a subtitle stream: the packets its file holds, those after them being no line (see readApart)
}

// readApart gives an input of their own to the streams of the original that would hold back the others
// of the remux: its subtitles and its attachments, written into files of a temporary directory, and the
// audio that stays without a packet while another has some (remuxAudioLag), read from the original
// again. The original is read once for it, whole. Nothing is read where nothing needs it: no subtitles,
// no attachment, one audio stream at most, none starting late, and a new video delayed by less than a
// second (offset). done tells whether the remux can be given inputs that go together, true then too.
// remove deletes the files, whatever was returned.
//
// The error is the context's alone: a failure is said through RuntimeError, and the remux then
// reads every stream from the original itself and waits for each without a limit.
//
// # WHY STREAMS ARE READ APART
//
// Reading every stream from one input, the remux, the last step of encode, keeps in memory all of
// the output that follows the last packet of the stream that ends first. The forced subtitles of a
// film, three lines in its first minute, are enough: 369 MB for 327 MB of new video over 2 minutes,
// which is 4.5 GB for an hour at 10 Mb/s.
//
// ffmpeg reads its inputs in step with the stream that is the furthest behind among those not
// finished (trailing_dts, fftools/ffmpeg_sched.c of 9.0.2): the others wait for it. A stream is
// finished when its input is. One of the original without a packet for a while, or without one
// left, lets the original be read alone, to its next packet or to the end, the new video waiting;
// an attachment never has any, so a font in the original does it for the whole file. The muxer, for
// its part, writes a packet once it has one of every stream, or once those it holds span
// -max_interleave_delta. At 0, no limit, the packets are written in the right order and kept in
// memory until then. With a limit alone, the audio of the original is written up to its end and the
// video after it: 110 s behind on those 2 minutes, with "Starting new cluster due to timestamp"
// from the muxer.
//
// A stream alone in its input is read up to its next packet, the others following, and is finished with
// its last one. Every input then moves with the others, and the limit, ffmpeg's 10 s, is what the muxer
// waits for a stream that ended: the memory is bounded by 10 s of the output, whatever the lengths.
//
// # WHY FILES FOR THE SUBTITLES
//
// Read from the original, each would read it whole again, and a film can hold tens of them. Their files
// are small (text some 100 kB, the pictures of a Blu-ray tens of MB), and one read of the original
// writes them all. Audio is not written so: it can be as large as the output.
//
// # WHY EVERY SUBTITLE STREAM, AND NOT THE SPARSE ONES
//
// The probe does not tell them: ffprobe gives a stream it met no packet of the start of the file, and
// nothing tells where one ends. The read that would tell writes them as well.
//
// # WHY THE AUDIO IS MEASURED
//
// Two audio streams that go together stay in the first input. One that starts minutes late, ends early,
// has a hole or no packet holds the other back as subtitles do, and only its packets tell: the framecrc
// muxer lists them, in the order of their times. A stream is held against the other audio and not
// against the video: alone in the first input, it holds nothing back.
//
// # WHY A FILE FOR WHAT HAS NO PACKET
//
// ffmpeg does not read a Matroska file without a packet ("End of file"), one of attachments alone or of
// a subtitle stream without a line. They go together into a file holding a packet of silence, which the
// output does not take. The file of a subtitle stream holds that stream alone: beside another one, the
// muxer kept every line in memory for the packets of the other.
//
// # WHY A PACKET FOLLOWS THE LAST LINE
//
// The filter putting the times of the lines back (setts) holds each packet until the next one, or the
// end of the stream. ffmpeg tells its muxer that a stream ended only once the queue between its inputs
// and the muxer is empty (receive_locked, fftools/thread_queue.c of 9.0.2). Where the muxer is slower
// than the inputs it does not empty, and the last line of the forced subtitles was written up to 17 s
// after its time on an original of 30 s, 10 s before its end. A player reading the file in order does not
// show such a line. It came by itself on Windows, and on Linux with a slower muxer.
//
// The input is therefore read twice (-stream_loop 1). Its filters keep one packet of the second
// reading, at the time of the last line, which it frees at once, and the output drops it. The packets of
// the first reading are counted in the file itself (countLines), and not in the list of those it was
// given: its muxer puts the segments of a Blu-ray subtitle into one packet (pgs_frame_merge), and an
// MPEG-TS file can hold a packet a segment. A number too high keeps lines of the second reading in the
// output, after the last one; one too low drops lines.
//
// Rejected: times that need no filter on the output, the decoding time of a line being its start less
// its duration, for ffmpeg to count it up to its start. The muxer orders the packets by it, and wrote
// each line early by its duration.
//
// # LIMITS
//
//   - The original is read once more, whole but in MP4 and MOV, whose index gives where these streams
//     are. An audio stream apart is another read: up to the end where it ends early or is empty, twice
//     up to its first packet where it starts late.
//   - Where the timestamps of an MPEG-TS or MPEG-PS file jump (files joined), an audio stream apart is
//     placed by its own jumps alone, ffmpeg correcting them by input. So is one with a hole of 10 s or
//     more there, which ffmpeg takes for a jump and closes.
func (plan *remuxAudio) readApart(ctx context.Context, config RemuxSwapVideoConfig, stats FFProbeStats, offset time.Duration) (done bool, remove func(), err error) {
	remove = func() {}
	first := plan.firstInput(stats)
	var subtitles, attachments, audio []*FFProbeBinaryStream
	for _, stream := range first.Streams {
		switch {
		case !remuxKeeps(stream) || !plan.holds(stream):
		case stream.CodecType == "subtitle":
			subtitles = append(subtitles, stream)
		case stream.CodecType == "attachment":
			attachments = append(attachments, stream)
		case stream.CodecType == "audio":
			audio = append(audio, stream)
		}
	}
	if len(subtitles)+len(attachments)+len(plan.late) == 0 && len(audio) < 2 && offset.Abs() < time.Second {
		return true, remove, nil
	}
	fail := func(err error) (bool, func(), error) {
		plan.apart, plan.empty, plan.placed = nil, nil, false
		if ctx.Err() != nil {
			return false, remove, ctx.Err()
		}
		if config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("failed to read the tracks of the original file apart, the remux will keep in memory what follows the last packet of each: %w", err))
		}
		return false, remove, nil
	}
	dir, err := os.MkdirTemp(config.TempDir, "sptenc-remux-*")
	if err != nil {
		return fail(err)
	}
	remove = func() {
		if err := os.RemoveAll(dir); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("failed to remove the temporary files of the remux: %w", err))
		}
	}
	args := []string{"-y", "-loglevel", "error", "-nostats"}
	if len(audio) == 0 {
		args = append(args, "-progress", "pipe:1", "-stats_period", strconv.FormatFloat(StatsPeriod.Seconds(), 'f', -1, 64))
	}
	if slices.ContainsFunc(stats.Streams, (*FFProbeBinaryStream).unknownType) {
		args = append(args, "-copy_unknown") // for the stream the file starts with: see remuxStartArgs
	}
	// The second input is the packet of silence. The filter on it does nothing but fail this read, and
	// not the remux, with an ffmpeg that takes no bitstream filter on an input (before 7.1).
	args = append(args, "-i", config.OriginalFile, "-bsf:a", "null", "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=0.01")
	codec := func(stream *FFProbeBinaryStream) string {
		if RemuxSubtitle(stream) == RemuxSubtitleToSubRip {
			return "srt"
		}
		return "copy"
	}
	const scale = remuxTrackClock / 1000
	path := func(stream *FFProbeBinaryStream, extension string) string {
		return filepath.Join(dir, strconv.Itoa(stream.Index)+extension)
	}
	for _, stream := range subtitles {
		track := []string{"-map", "0:" + strconv.Itoa(stream.Index), "-c", codec(stream)}
		args = append(append(args, track...), "-bsf:s", fmt.Sprintf("setts=pts=(PTS+%[2]d/TB)*%[1]d:dts=(DTS+%[2]d/TB)*%[1]d:duration=DURATION*%[1]d", scale, remuxTrackShift),
			"-f", "matroska", path(stream, ".mkv"))
		args = append(append(args, track...), "-f", "framecrc", path(stream, ".list")) // which tells whether it has a line
	}
	rest := filepath.Join(dir, "rest.mkv")
	if len(subtitles)+len(attachments) > 0 {
		args = append(args, "-map", "1:0", "-c:a", "pcm_s16le")
		for i, stream := range subtitles {
			args = append(args, "-map", "0:"+strconv.Itoa(stream.Index), "-c:s:"+strconv.Itoa(i), codec(stream), "-bsf:s:"+strconv.Itoa(i), "noise=drop=1")
		}
		for _, stream := range attachments {
			args = append(args, "-map", "0:"+strconv.Itoa(stream.Index))
		}
		args = append(args, "-c:t", "copy", "-f", "matroska", rest)
	}
	if len(audio) > 0 {
		for _, stream := range audio {
			args = append(args, "-map", "0:"+strconv.Itoa(stream.Index))
		}
		args = append(args, "-c", "copy", "-f", "framecrc", "pipe:1")
	}
	if len(subtitles)+len(attachments)+len(audio) == 0 {
		// a stream starting late, alone: nothing to read, but the filter still to be asked for
		args = append(args, "-map", "1:0", "-t", "0", "-f", "null", "-")
	}
	// the original counted from the start the remux counts it from
	args = append(args, remuxStartArgs(first, FFProbeStats{}, plan.refused...)...)
	spans := make([]remuxAudioSpan, len(audio))
	if err = plan.runApart(ctx, config, args, spans); err != nil {
		return fail(err)
	}
	without := remuxApart{args: []string{"-i", rest}, streams: make(map[*FFProbeBinaryStream]string)}
	for i, stream := range subtitles {
		empty, err := listsNoPacket(path(stream, ".list"))
		if err != nil {
			return fail(err)
		}
		if empty {
			plan.empty = append(plan.empty, stream)
			without.streams[stream] = "s:" + strconv.Itoa(i)
			continue
		}
		lines, err := countLines(ctx, config, path(stream, ".mkv"))
		if err != nil {
			return fail(err)
		}
		plan.apart = append(plan.apart, remuxApart{
			// Its times as they are: ffmpeg would count them from the first line (-seek_timestamp, which
			// says how to seek, is also what tells it not to). The end of each line goes in place of its
			// presentation timestamp up to the output (subtitleArgs): ffmpeg reads the inputs in step by
			// the end of their packets, and the lines shown during a longer one, a sign of some minutes,
			// were written after it. The packet after the last line is the first of the second reading.
			args: []string{"-stream_loop", "1", "-seek_timestamp", "1", "-bsf:s",
				fmt.Sprintf(`setts=time_base=1/%[1]d:prescale=1:pts=if(lt(N\,%[4]d)\,(PTS+DURATION)/%[2]d-%[3]d\,PREV_OUTDTS):dts=if(lt(N\,%[4]d)\,PTS/%[2]d-%[3]d\,PREV_OUTDTS):duration=0,noise=drop=gt(n\,%[4]d)`,
					remuxTrackClock, scale, remuxTrackShift*remuxTrackClock, lines),
				"-i", path(stream, ".mkv")},
			streams: map[*FFProbeBinaryStream]string{stream: "s:0"},
			lines:   lines,
		})
	}
	for i, stream := range attachments {
		plan.empty = append(plan.empty, stream)
		without.streams[stream] = "t:" + strconv.Itoa(i)
	}
	if len(without.streams) > 0 {
		plan.apart = append(plan.apart, without)
	}
	silent := remuxApart{args: []string{"-i", config.OriginalFile}, streams: make(map[*FFProbeBinaryStream]string)}
	for i, stream := range audio {
		switch {
		case !spans[i].uneven || len(audio) == 1:
		case !spans[i].known:
			plan.empty = append(plan.empty, stream)
			silent.streams[stream] = strconv.Itoa(stream.Index)
		default:
			// The filter goes to that stream alone, by its index: given to every audio stream (-bsf:a), one
			// of them not mapped, it made ffmpeg's master build of 2026-12 abort.
			plan.apart = append(plan.apart, remuxApart{
				args:    []string{"-bsf:" + strconv.Itoa(stream.Index), placedBSF(spans[i].start), "-i", config.OriginalFile},
				streams: map[*FFProbeBinaryStream]string{stream: strconv.Itoa(stream.Index)},
				carrier: carrierOf(stats.Streams, slices.IndexFunc(stats.Streams, func(probed *FFProbeBinaryStream) bool { return probed.Index == stream.Index })),
			})
		}
	}
	if len(silent.streams) > 0 {
		plan.apart = append(plan.apart, silent) // together: each reads the file to its end
	}
	plan.placed = true
	return true, remove, nil
}

// readsApart tells whether a stream of the original is read from an input readApart gave it.
func (plan *remuxAudio) readsApart(stream *FFProbeBinaryStream) bool {
	return slices.ContainsFunc(plan.apart, func(input remuxApart) bool { _, holds := input.streams[stream]; return holds })
}

// subtitleArgs returns the options of the subtitles of an output whose streams are read apart: copied,
// those converted having been so when they were written into their files, their timestamps and their
// durations put back, and what follows the last line dropped (see readApart). The <n> of -bsf:s:<n>
// counts the subtitle streams of the output, which are the original's in their order (see maps).
func (plan *remuxAudio) subtitleArgs() []string {
	args := []string{"-c:s", "copy"}
	n := 0
	for _, stream := range plan.streams {
		if stream.CodecType != "subtitle" || !remuxKeeps(stream) {
			continue
		}
		for _, input := range plan.apart {
			if _, holds := input.streams[stream]; holds && input.lines > 0 {
				specifier := "s:" + strconv.Itoa(n)
				args = append(args, "-time_base:"+specifier, "1/"+strconv.Itoa(remuxTrackClock),
					"-bsf:"+specifier, fmt.Sprintf(`setts=pts=DTS:dts=DTS:duration=PTS-DTS,noise=drop=gte(n\,%d)`, input.lines))
			}
		}
		n++
	}
	return args
}

// startArgs returns the second output of the remux (see remuxStartArgs), the streams read apart being
// none of those the first output takes from the original's first input, with the streams carrying one
// that is read without them (carrierOf). One without a packet is not
// mapped there: that output, waiting for it, would let the original be read whole before the new video.
func (plan *remuxAudio) startArgs(original, newVideo FFProbeStats) []string {
	original = plan.firstInput(original)
	original.Streams = slices.DeleteFunc(original.Streams, func(stream *FFProbeBinaryStream) bool { return slices.Contains(plan.empty, stream) })
	notMapped := slices.Clone(plan.refused)
	for _, stream := range original.Streams {
		if plan.readsApart(stream) {
			notMapped = append(notMapped, stream)
		}
	}
	args := remuxStartArgs(original, newVideo, notMapped...)
	var carriers []string
	for i, late := range plan.late {
		if late.carrier != "" {
			carriers = append(carriers, "-map", strconv.Itoa(2+i)+":"+late.carrier)
		}
	}
	for i, input := range plan.apart {
		if input.carrier != "" {
			carriers = append(carriers, "-map", strconv.Itoa(2+len(plan.late)+i)+":"+input.carrier)
		}
	}
	if len(carriers) > 0 && args == nil {
		args = remuxNoOutput
	}
	return slices.Concat(carriers, args)
}

// listsNoPacket tells whether a list the framecrc muxer wrote holds no packet: ffprobe can not tell it
// from the Matroska file given the same packets, which it does not read without one. How many packets
// that file holds is not in the list (see countLines).
func listsNoPacket(path string) (bool, error) {
	list, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer list.Close()
	scanner := bufio.NewScanner(list)
	for scanner.Scan() {
		if !strings.HasPrefix(scanner.Text(), "#") {
			return false, nil
		}
	}
	return true, scanner.Err()
}

// countLines returns how many packets the file of a subtitle stream holds, as the filters of the remux
// count them when it reads that file. None is an error, the stream having some.
func countLines(ctx context.Context, config RemuxSwapVideoConfig, path string) (int, error) {
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: path, CountPackets: true, Debug: config.Debug, RuntimeError: config.RuntimeError})
	if err != nil {
		return 0, fmt.Errorf("failed to count the lines of a subtitle track: %w", err)
	}
	if len(stats.Streams) != 1 || stats.Streams[0].NbReadPackets == 0 {
		return 0, fmt.Errorf("failed to count the lines of a subtitle track: no line in %s, written from a track that has some", path)
	}
	return stats.Streams[0].NbReadPackets, nil
}

// runApart runs the read of readApart and measures the audio it lists.
func (plan *remuxAudio) runApart(ctx context.Context, config RemuxSwapVideoConfig, args []string, spans []remuxAudioSpan) (err error) {
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the tracks of the original apart with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("error setting up stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("error setting up stderr pipe: %w", err)
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
	}
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	var listErr error
	if len(spans) > 0 {
		if listErr = measureRemuxAudio(stdoutPipe, spans, config.TracksStatsReport); listErr != nil {
			_, _ = io.Copy(io.Discard, stdoutPipe) // for ffmpeg to end
		}
	} else {
		standardProgress(stdoutPipe, config.TracksStatsReport, config.RuntimeError)
	}
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		return fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
	}
	return listErr
}

// remuxAudioSpan is what the packets of an audio stream tell of it.
type remuxAudioSpan struct {
	known  bool          // it has packets
	start  time.Duration // of the first
	uneven bool          // it stays without a packet for more than remuxAudioLag while another has some
	end    float64       // of the last packet, in seconds
	tick   float64       // of its timestamps, in seconds
}

// measureRemuxAudio reads the list of packets the framecrc muxer writes ("#tb <stream>: <num>/<den>" for
// each stream, then "<stream>, <dts>, <pts>, <duration>, <size>, <checksum>" for each packet, in the
// order of their dts) and fills the span of each stream.
func measureRemuxAudio(list io.Reader, spans []remuxAudioSpan, report func(ProgressStats)) error {
	begun := time.Now()
	reported := begun
	end := math.Inf(-1) // of the packets met, whatever their stream
	scanner := bufio.NewScanner(list)
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, "#tb "); ok {
			var stream, num, den int
			if _, err := fmt.Sscanf(rest, "%d: %d/%d", &stream, &num, &den); err != nil || stream < 0 || stream >= len(spans) || den <= 0 {
				return fmt.Errorf("unreadable time base in the list of the audio packets: %q", line)
			}
			spans[stream].tick = float64(num) / float64(den)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		var values [4]int64 // the stream, the dts, the pts, the duration
		rest := line
		for i := range values {
			value, after, ok := strings.Cut(rest, ",")
			var err error
			if values[i], err = strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil || !ok {
				return fmt.Errorf("unreadable line in the list of the audio packets: %q", line)
			}
			rest = after
		}
		if values[0] < 0 || values[0] >= int64(len(spans)) {
			return fmt.Errorf("unknown stream in the list of the audio packets: %q", line)
		}
		span := &spans[values[0]]
		at := float64(values[1]) * span.tick
		if math.IsInf(end, -1) {
			end = at
			for i := range spans {
				spans[i].end = at // what a stream starting later is late from
			}
		}
		if !span.known {
			span.known, span.start = true, time.Duration(math.Round(at*1e6))*time.Microsecond
		}
		if end-span.end > remuxAudioLag.Seconds() {
			span.uneven = true
		}
		span.end = max(span.end, at+float64(values[3])*span.tick)
		end = max(end, span.end)
		if now := time.Now(); report != nil && now.Sub(reported) >= StatsPeriod {
			reported = now
			report(ProgressStats{Time: time.Duration(end * float64(time.Second)), Speed: end / now.Sub(begun).Seconds()})
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading the list of the audio packets: %w", err)
	}
	for i := range spans {
		if !spans[i].known || end-spans[i].end > remuxAudioLag.Seconds() {
			spans[i].uneven = true
		}
	}
	return nil
}

// placedBSF returns the bitstream filter placing the packets of a stream whose first one, wherever ffmpeg
// puts it, comes at start.
func placedBSF(start time.Duration) string {
	placed := func(timestamp string) string {
		return fmt.Sprintf("'if(eq(%[1]s,NOPTS),NOPTS,%[1]s-START%[1]s+%[2]d/(1000000*TB))'", timestamp, start.Microseconds())
	}
	return "setts=pts=" + placed("PTS") + ":dts=" + placed("DTS")
}

// wholeSecondsBSF returns the bitstream filter delaying the packets of an input by whole seconds, which
// every clock holds.
func wholeSecondsBSF(seconds int64) string {
	delayed := func(timestamp string) string {
		return fmt.Sprintf("'if(eq(%[1]s,NOPTS),NOPTS,%[1]s%+[2]d/TB)'", timestamp, seconds)
	}
	return "setts=pts=" + delayed("PTS") + ":dts=" + delayed("DTS")
}
