package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/hdr10plustool"
)

// hdr10Plus is what encode does with the HDR10+ of a file it encodes (see planHDR10Plus): kept, its
// metadata injected into the merged encodes, one message per frame, or dropped, with why.
//
// # WHY THE SOURCE'S OWN MESSAGES
//
// HDR10+ (SMPTE ST 2094-40) is statistics of each frame's pictures a display tone-maps the frame
// with. The encodes hold the source's pictures, frame for frame, and an encode does not carry them
// by itself (libx265 and hevc_nvenc fed frames carrying HDR10+ side data wrote none, nor does the
// FFV1 master keep them): the source's are given back to the merged encodes after the search, as
// the tools converting discs for players do.
type hdr10Plus struct {
	// kept is true while the output is to carry it
	kept bool
	// toolVersion is hdr10plus_tool's version, for the tag
	toolVersion string
	// packets are the source's packets in decode order with their presentation timestamps (in
	// timeBase, its video's) and their HDR10+ payload, and metadata the entries hdr10plus_tool
	// extracted of them, in the same order: read before the search and put on the frames once they
	// are counted (see mapHDR10PlusFrames), then dropped
	packets  []hdr10PlusPacket
	timeBase string
	metadata *hdr10plustool.Metadata
	// payloads are the HDR10+ payloads of the frames, one per frame in presentation order, injected
	// from the entries written in jsonPath, and compared with the output's (checkHDR10PlusOutput)
	payloads [][]byte
	jsonPath string
	// leftOut is how many packets of the source show no frame, their metadata left out (see
	// shownPackets)
	leftOut int
	// dropped says why it is not kept, once it is not
	dropped string
}

// hdr10PlusPacket is a packet of the source: its presentation timestamp and its HDR10+ payload (see
// ffmpeg.HDR10PlusMessage).
type hdr10PlusPacket struct {
	time    packetTime
	payload []byte
}

// drop records why the output does not carry the HDR10+ of its source.
func (hp *hdr10Plus) drop(cause string) {
	hp.kept = false
	hp.dropped = cause
}

// tag is the value of sptenc_hdr_hdr10plus of an output keeping it (see metadata.HDR.HDR10Plus): the
// source's metadata, the version of the program that wrote them into the stream, and how many of the
// source's packets showing no frame were left out.
func (hp *hdr10Plus) tag() string {
	if hp == nil || !hp.kept {
		return ""
	}
	tag := "from the source, hdr10plus_tool " + hp.toolVersion
	if hp.leftOut > 0 {
		tag += fmt.Sprintf(", the metadata of %s showing no frame left out", countNoun(hp.leftOut, "packet", "packets"))
	}
	return tag
}

// hdr10PlusKept reports whether the output of a source is to carry its HDR10+.
func (source hdrSource) hdr10PlusKept() bool {
	return source.hdr10Plus != nil && source.hdr10Plus.kept
}

// planHDR10Plus decides, before the search and before the source is read (see planDynamicMetadata),
// what encode does with the HDR10+ of the file it encodes (stream its video), and returns nil when it
// carries none. It is kept when every step of what keeping it takes succeeds: an HEVC source and
// encoder, hdr10plus_tool, mkvmerge and mkvextract present; then its metadata read from every packet
// (fromPackets); then, once the frames of the master are counted, put on the frames
// (mapHDR10PlusFrames). Otherwise it is dropped, as sptenc always dropped it, with why. The error is
// the cancellation of the run alone.
//
// # WHY A STEP THAT FAILS DROPS IT, AND REFUSES NOTHING
//
// Without HDR10+ the output is what sptenc always made of such a source: HDR10, its static metadata,
// which every HDR display shows. hdr10plus_tool is no requirement of sptenc, and a refusal would stop
// a batch of encodes on a missing program: the drop is said before the search, while stopping the
// run loses nothing, and tagged (sptenc_hdr_dynamic_metadata_dropped), each dynamic metadata on its
// own (Dolby Vision keeps going without HDR10+, and HDR10+ without Dolby Vision). No option turns it
// off: an output that can carry it does.
//
// # WHY HEVC ALONE
//
// hdr10plus_tool reads and writes HEVC streams alone: version 1.7.2 refused an AV1 stream as a file
// and as a pipe, and libsvtav1 given HDR10+ metadata wrote none into its encode. The HDR10+ of a
// source in another codec is read by nothing sptenc runs. Why sptenc does not write it in AV1 itself is in
// README.md, Why an AV1 output carries neither.
func planHDR10Plus(ctx context.Context, stream *ffmpeg.FFProbeBinaryStream, source hdrSource, encoder ffmpeg.Encoder) (hp *hdr10Plus, err error) {
	if !source.pq || !source.sideData.HDR10Plus {
		return nil, nil
	}
	hp = &hdr10Plus{}
	if !slices.Contains(encodersHEVC, string(encoder)) {
		hp.drop(fmt.Sprintf("HDR10+ is carried in HEVC outputs only, hdr10plus_tool reading and writing HEVC streams alone, and %s encodes AV1", encoder))
		return
	}
	if stream.CodecName != ffmpeg.CodecVideoHEVC {
		hp.drop(fmt.Sprintf("its HDR10+ is read from HEVC streams only, and its video is %s", stream.CodecName))
		return
	}
	if hp.toolVersion, err = hdr10plustool.Version(ctx); err != nil {
		if countCancelled(ctx, err) {
			return nil, err
		}
		hp.drop(fmt.Sprintf("hdr10plus_tool is needed to keep it (%d.%d.%d or newer, in the PATH or given by --%s): %s",
			hdr10plustool.MinimumVersion[0], hdr10plustool.MinimumVersion[1], hdr10plustool.MinimumVersion[2], hdr10PlusToolPathFlagName,
			firstLine(withCurrentDirectoryHint(err, "hdr10plus_tool", hdr10PlusToolPathFlagName))))
		return hp, nil
	}
	if _, err = mkvToolNixVersion(ctx); err != nil {
		if countCancelled(ctx, err) {
			return nil, err
		}
		hp.drop(fmt.Sprintf("mkvmerge and mkvextract of MKVToolNix are needed to keep it, looked for beside mkvpropedit then in the PATH: %s",
			firstLine(err)))
		return hp, nil
	}
	hp.kept = true
	return hp, nil
}

// fromPackets takes the HDR10+ of the source's packets (packetsRead, in decode order, their
// timestamps in timeBase, see planDynamicMetadata) and the entries hdr10plus_tool extracted of the
// same stream (in the JSON file at extracted, extractErr its failure): one message per packet, of
// application version 1, and one entry per packet. Otherwise HDR10+ is dropped, with the counts.
//
// # WHY EVERY PACKET MUST CARRY ONE MESSAGE
//
// hdr10plus_tool gives a frame without HDR10+ the metadata of another: a libx265 stream whose HDR10+
// SEI NAL units were removed from 10 of its 108 access units still gave 108 entries, the 10 frames
// holding other frames' values, and a libx265 clip given one entry for 12 frames, which carries one
// message on its first packet, gave 12 (hdr10plus_tool 1.7.2). Its JSON can not tell the source's
// metadata from what it filled in: sptenc counts the messages of every packet itself, the HDR10+
// messages of the prefix SEI NAL units, the NAL units hdr10plus_tool reads (see
// ffmpeg.ReadPacketMetadata), and keeps HDR10+ only when each packet carries exactly one. A source
// carrying it on some frames only is dropped, said with the counts.
//
// # WHY VERSION 1
//
// hdr10plus_tool takes application version 1 alone, and refused a stream whose messages were of
// version 0 with "File doesn't contain dynamic metadata": sptenc says what it found instead, before
// the tool's message could be read as the source carrying none.
func (hp *hdr10Plus) fromPackets(packetsRead []ffmpeg.PacketMetadata, timeBase, extracted string, extractErr error) {
	var carrying, suffixOnly, several int
	versions := make(map[int]int)
	for i, packet := range packetsRead {
		if packet.SEIProblem != "" {
			hp.drop(fmt.Sprintf("an SEI NAL unit of its packet %d can not be read: %s", i+1, packet.SEIProblem))
			return
		}
		switch len(packet.HDR10Plus) {
		case 1:
			carrying++
			versions[packet.HDR10Plus[0].Version()]++
		case 0:
			if packet.HDR10PlusSuffix > 0 {
				suffixOnly++
			}
		default:
			several++
		}
	}
	if carrying != len(packetsRead) {
		cause := fmt.Sprintf("%d of its %s carry one HDR10+ message", carrying, countNoun(len(packetsRead), "packet", "packets"))
		if suffixOnly > 0 {
			cause += fmt.Sprintf(", %d carry theirs in a suffix SEI NAL unit alone, which hdr10plus_tool does not read", suffixOnly)
		}
		if several > 0 {
			cause += fmt.Sprintf(", %d carry several", several)
		}
		hp.drop(cause + ": sptenc keeps the HDR10+ of sources carrying one message on every packet, hdr10plus_tool giving a frame without its own the metadata of another")
		return
	}
	if other := len(packetsRead) - versions[1]; other > 0 {
		var found []string
		for version := range versions {
			if version != 1 {
				found = append(found, fmt.Sprint(version))
			}
		}
		slices.Sort(found)
		hp.drop(fmt.Sprintf("%d of its %s carry HDR10+ metadata of application version %s, where hdr10plus_tool reads version 1 alone",
			other, countNoun(len(packetsRead), "packet", "packets"), strings.Join(found, " and ")))
		return
	}
	if extractErr != nil {
		var tool *hdr10plustool.Error
		if errors.As(extractErr, &tool) {
			hp.drop(toolFailure(extractErr))
		} else {
			hp.drop("hdr10plus_tool failed: " + firstLine(extractErr))
		}
		return
	}
	metadata, err := hdr10plustool.ReadMetadata(extracted)
	if err != nil {
		hp.drop("the HDR10+ metadata hdr10plus_tool extracted can not be read: " + firstLine(err))
		return
	}
	if metadata.Len() != len(packetsRead) {
		hp.drop(fmt.Sprintf("hdr10plus_tool extracted %d entries from its %s", metadata.Len(), countNoun(len(packetsRead), "packet", "packets")))
		return
	}
	hp.packets = make([]hdr10PlusPacket, len(packetsRead))
	for i, packet := range packetsRead {
		hp.packets[i] = hdr10PlusPacket{packetTime{packet.PTS, packet.HasPTS}, packet.HDR10Plus[0].Payload}
	}
	hp.metadata, hp.timeBase = metadata, timeBase
}

// planDynamicMetadata decides, before the search, what encode does with the dynamic metadata of the
// file it encodes (what names it, path is it, stream its video): its Dolby Vision (planDolbyVision)
// and its HDR10+ (planHDR10Plus), recorded in source, and for a PQ HEVC file whose first frame shows
// no HDR10+, whether it carries HDR10+ in suffix SEI NAL units alone (hdr10PlusSuffixAlone), then
// reads what keeping them takes from the source, in one read (ffmpeg.ReadPacketMetadata): the RPU
// and the HDR10+ messages of every packet, sptenc's own reading, and the stream given to
// hdr10plus_tool extract as it is read, ffprobe reading the source beside it for the presentation
// timestamps, hdr10plus_tool given the parameter sets of the first keyframe before it
// (ffmpeg.HEVCParameterSets, a short run reading the source up to that keyframe). A failure of the
// read drops both; one of hdr10plus_tool or of the parameter sets drops HDR10+ alone. The error is
// the cancellation of the run alone.
//
// # WHY ONE READ
//
// A source can be tens of GB on a network share: read once, the extraction runs at about the speed
// of the read, where a second read would cost the whole read again. Five-minute stretches of a
// remux, about 2.1 GB of video each, read from a Windows drive under WSL2 ran at 108.7 and 118.7 MB/s
// read so, ffprobe beside it, against 155.7 and 169.0 MB/s read by ffmpeg alone (BENCHMARKS.md,
// HDR10+ kept from the source).
func planDynamicMetadata(ctx context.Context, w io.Writer, path string, stream *ffmpeg.FFProbeBinaryStream, source *hdrSource,
	encoder ffmpeg.Encoder, workingDir string, debug bool) (err error) {
	if source.dolbyVision, err = planDolbyVision(ctx, stream, *source, encoder); err != nil {
		return
	}
	if source.hdr10Plus, err = planHDR10Plus(ctx, stream, *source, encoder); err != nil {
		return
	}
	if source.pq && !source.sideData.HDR10Plus && stream.CodecName == ffmpeg.CodecVideoHEVC {
		if source.hdr10PlusSuffix, err = hdr10PlusSuffixAlone(ctx, w, path); err != nil {
			return
		}
	}
	dv, hp := source.dolbyVision, source.hdr10Plus
	if !source.dolbyVisionKept() && !source.hdr10PlusKept() {
		return nil
	}
	printDebug := func(s string) {
		if debug {
			fmt.Fprintf(w, "DEBUG: %s\n", s)
		}
	}
	runtimeError := func(err error) { printRuntimeError(ctx, w, "", err) }
	var (
		extraction *hdr10plustool.Extraction
		tee        []io.Writer
		extracted  = filepath.Join(workingDir, "source.hdr10plus.json")
	)
	if source.hdr10PlusKept() {
		// the JSON is held in memory once read: the working directory of a run stopped before its
		// master is left empty, and removed (see encode), but under --debug, which keeps it
		if !debug {
			defer os.Remove(extracted)
		}
		// the parameter sets of the first keyframe, given to hdr10plus_tool before the stream: it
		// parses the slices of the packets before that keyframe of a source cut there with them
		// (see ffmpeg.HEVCParameterSets)
		sets, setsErr := ffmpeg.HEVCParameterSets(ctx, ffmpeg.HEVCParameterSetsConfig{Path: path, Debug: printDebug, RuntimeError: runtimeError})
		switch {
		case setsErr != nil:
			if countCancelled(ctx, setsErr) {
				return setsErr
			}
			hp.drop("the parameter sets of its first keyframe, which hdr10plus_tool is given before the stream, could not be read: " + firstLine(setsErr))
		default:
			if extraction, err = hdr10plustool.Extract(ctx, extracted, runtimeError); err != nil {
				if countCancelled(ctx, err) {
					return err
				}
				hp.drop("hdr10plus_tool could not be started: " + firstLine(err))
				break
			}
			tee = append(tee, &setsFirst{w: extraction, sets: sets})
			printDebug(fmt.Sprintf("Extract the HDR10+ metadata of the stream read, the parameter sets of its first keyframe first: %s extract --skip-reorder - -o %s",
				hdr10plustool.Binary, extracted))
		}
	}
	packets, teeErrs, readErr := ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: path, Tee: tee,
		Debug: printDebug, RuntimeError: runtimeError})
	var extractErr error
	if extraction != nil {
		var writeErr error
		if len(teeErrs) > 0 {
			writeErr = teeErrs[0]
		}
		extractErr = extraction.Finish(writeErr)
	}
	if readErr != nil {
		if countCancelled(ctx, readErr) {
			return readErr
		}
		if source.dolbyVisionKept() {
			dv.drop("the reading of its RPUs failed: " + firstLine(readErr))
		}
		if source.hdr10PlusKept() {
			hp.drop("the reading of its HDR10+ failed: " + firstLine(readErr))
		}
		return nil
	}
	if countCancelled(ctx, extractErr) {
		return extractErr
	}
	if source.dolbyVisionKept() {
		if err = dv.fromPackets(ctx, w, packets, stream.TimeBase, workingDir, debug); err != nil {
			return err
		}
	}
	if source.hdr10PlusKept() {
		hp.fromPackets(packets, stream.TimeBase, extracted, extractErr)
	}
	return nil
}

// setsFirst gives w the parameter sets of a stream (sets) before the stream, in the write of its
// first bytes: one write, whose failure is the stream's, as teeAndRead tells a writer that failed
// (ffmpeg.ReadPacketMetadata's teeErrs).
//
// # WHY IN THE FIRST WRITE
//
// Written apart, the sets would have a write and a failure of their own, which nothing could tell
// from the stream's: hdr10plus_tool closing its input before reading them fails every write after
// them too.
type setsFirst struct {
	w    io.Writer
	sets []byte // nil once written
}

func (s *setsFirst) Write(p []byte) (int, error) {
	if s.sets == nil {
		return s.w.Write(p)
	}
	sets := s.sets
	s.sets = nil
	n, err := s.w.Write(slices.Concat(sets, p))
	return max(0, n-len(sets)), err
}

// hdr10PlusSuffixAlone tells whether the packet of the first keyframe of the video of a PQ HEVC
// file whose first frame, that keyframe's, shows no HDR10+ (what path names) carries HDR10+ in a
// suffix SEI NAL unit alone (see ffmpeg.FirstPacketMetadata), which hdrSource.dynamicMetadataWarning then says the output does not
// carry. A read that fails is said on w and taken as none; the error is the cancellation of the
// run alone.
//
// # WHY IT IS LOOKED FOR
//
// ffmpeg's HEVC decoder gives a frame the HDR10+ of its prefix SEI NAL units alone, so such a
// source showed no HDR10+ in the side data of its first frame, where encode tells a source carries
// it, and its HDR10+ was dropped without a word: no warning, no tag. sptenc keeps the HDR10+ of
// prefix SEI NAL units alone, those hdr10plus_tool reads. The files of a pre-split run, whose HDR10+
// is dropped either way, are not read for it.
func hdr10PlusSuffixAlone(ctx context.Context, w io.Writer, path string) (bool, error) {
	packet, err := ffmpeg.FirstPacketMetadata(ctx, path, func(err error) { printRuntimeError(ctx, w, "", err) })
	if err != nil {
		if countCancelled(ctx, err) {
			return false, err
		}
		fmt.Fprintf(w, "WARNING: the packet of the first keyframe of the source could not be read for HDR10+ in suffix SEI NAL units: %s\n", firstLine(err))
		return false, nil
	}
	return len(packet.HDR10Plus) == 0 && packet.HDR10PlusSuffix > 0, nil
}

// printHDR10PlusPlan prints, before the search, what encode does with the HDR10+ of its source: kept,
// or dropped with its cause (the warning of the dynamic metadata dropped, printDolbyVisionPlan's,
// names it then).
func printHDR10PlusPlan(w io.Writer, source hdrSource) {
	hp := source.hdr10Plus
	if hp == nil {
		return
	}
	if !hp.kept {
		fmt.Fprintf(w, "WARNING: HDR10+ is not kept: %s\n", hp.dropped)
		return
	}
	fmt.Fprintf(w, "Keeping HDR10+, %s read from its %s, put on its frames once they are counted\n",
		countNoun(len(hp.packets), "message", "messages"), countNoun(len(hp.packets), "packet", "packets"))
	fmt.Fprintln(w, "\tThe HDR10+ metadata of the output are the source's, measured on the source's pictures, not on the encode's")
}

// mapHDR10PlusFrames puts the HDR10+ messages read of the source's packets (hp.packets) on its
// frames, once the master's are counted (counted, its video, counted with their timestamps: see
// ffmpeg.CountFramesConfig.Timestamps): one per frame in presentation order (shownPackets), their
// entries written in workingDir for hdr10plus_tool inject, which gives the n-th entry of its file to
// the n-th picture. Otherwise HDR10+ is dropped, said on w with the counts.
func mapHDR10PlusFrames(w io.Writer, source hdrSource, counted *ffmpeg.FFProbeBinaryStream, workingDir string) {
	hp := source.hdr10Plus
	if hp == nil || !hp.kept {
		return
	}
	packets, metadata := hp.packets, hp.metadata
	hp.packets, hp.metadata = nil, nil
	drop := func(cause string) {
		hp.drop(cause)
		fmt.Fprintf(w, "WARNING: HDR10+ is not kept: %s; %s\n", hp.dropped, source.outputDescription())
	}
	if got := len(counted.ReadFramesPTS) + counted.NbReadFramesWithoutPTS; got != counted.NbReadFrames {
		drop(fmt.Sprintf("the timestamps of %s were read where %s were counted", countNoun(got, "frame", "frames"), countNoun(counted.NbReadFrames, "frame", "frames")))
		return
	}
	times := make([]packetTime, len(packets))
	for i, packet := range packets {
		times[i] = packet.time
	}
	order, leftOut, err := shownPackets(times, hp.timeBase, counted.ReadFramesPTS, counted.NbReadFramesWithoutPTS)
	if err != nil {
		drop("its HDR10+ metadata do not map onto its frames: " + err.Error())
		return
	}
	data, err := metadata.Select(order)
	if err != nil {
		drop("its HDR10+ metadata could not be written for hdr10plus_tool: " + err.Error())
		return
	}
	path := filepath.Join(workingDir, "frames.hdr10plus.json")
	if err = os.WriteFile(path, data, 0o644); err != nil {
		drop("its HDR10+ metadata could not be written for hdr10plus_tool: " + err.Error())
		return
	}
	hp.payloads = make([][]byte, len(order))
	for i, packet := range order {
		hp.payloads[i] = packets[packet].payload
	}
	hp.jsonPath, hp.leftOut = path, leftOut
	if leftOut > 0 {
		fmt.Fprintf(w, "\tLeft out the HDR10+ metadata of %s the decoder shows no frame of\n", countNoun(leftOut, "packet", "packets"))
	}
}

// hdr10PlusCarrier carries HDR10+: see hdr10Plus.
type hdr10PlusCarrier struct{ hp *hdr10Plus }

func (c hdr10PlusCarrier) name() string      { return "HDR10+" }
func (c hdr10PlusCarrier) kept() bool        { return c.hp.kept }
func (c hdr10PlusCarrier) drop(cause string) { c.hp.drop(cause) }
func (c hdr10PlusCarrier) dropped() string   { return c.hp.dropped }
func (c hdr10PlusCarrier) adds(unit ffmpeg.NALUnit) bool {
	// the prefix SEI NAL unit hdr10plus_tool inject writes before the first slice of every access
	// unit, its first message an HDR10+ one
	return unit.Type == hevcNALUnitPrefixSEI && ffmpeg.IsHDR10PlusSEIHead(unit.Head[:])
}
func (c hdr10PlusCarrier) inject(ctx context.Context, stream, output string, runtimeError func(error)) error {
	return hdr10plustool.Inject(ctx, stream, c.hp.jsonPath, output, runtimeError)
}
func (c hdr10PlusCarrier) check(ctx context.Context, w io.Writer, path, workingDir string, debug bool) error {
	return checkHDR10PlusOutput(ctx, w, path, c.hp, debug)
}
func (c hdr10PlusCarrier) carried() string {
	return fmt.Sprintf("HDR10+ kept: %s", countNoun(len(c.hp.payloads), "frame", "frames"))
}

// hevcNALUnitPrefixSEI is the type of the HEVC NAL unit HDR10+ is carried in.
const hevcNALUnitPrefixSEI = 39

// checkHDR10PlusOutput checks that a file (path) carries the HDR10+ kept (hp): every packet has its
// own presentation timestamp and carries exactly one HDR10+ message, alone in a prefix SEI NAL unit
// and none in a suffix one, and in presentation order frame k's payload is, byte for byte, the
// source's frame k's (hp.payloads). Read by sptenc (ffmpeg.ReadPacketMetadata), nothing of
// hdr10plus_tool: an extraction or injection that put an entry on another frame, filled a frame or
// skipped one (inject ends with status 0 on a count that does not match) shows here. Run on the
// intermediate file before the remux and on the output after it (see carryDynamicMetadata).
func checkHDR10PlusOutput(ctx context.Context, w io.Writer, path string, hp *hdr10Plus, debug bool) error {
	packets, _, err := ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: path,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(w, "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) { printRuntimeError(ctx, w, "", err) }})
	if err != nil {
		return err
	}
	return checkHDR10PlusPackets(packets, hp.payloads)
}

// checkHDR10PlusPackets checks the packets of a file as ffmpeg.ReadPacketMetadata reads them, in
// decode order, against the payloads injected (payloads, one per frame in presentation order): see
// checkHDR10PlusOutput.
func checkHDR10PlusPackets(packets []ffmpeg.PacketMetadata, payloads [][]byte) error {
	for i, packet := range packets {
		switch {
		case !packet.HasPTS:
			return fmt.Errorf("packet %d has no presentation timestamp", i+1)
		case packet.SEIProblem != "":
			return fmt.Errorf("packet %d: an SEI NAL unit can not be read: %s", i+1, packet.SEIProblem)
		case packet.HDR10PlusSuffix > 0:
			return fmt.Errorf("packet %d (presentation timestamp %d) carries HDR10+ in a suffix SEI NAL unit", i+1, packet.PTS)
		case len(packet.HDR10Plus) != 1:
			return fmt.Errorf("packet %d (presentation timestamp %d) carries %d HDR10+ messages", i+1, packet.PTS, len(packet.HDR10Plus))
		case packet.HDR10Plus[0].Messages != 1:
			return fmt.Errorf("packet %d (presentation timestamp %d) carries its HDR10+ message in an SEI NAL unit of %d messages", i+1, packet.PTS, packet.HDR10Plus[0].Messages)
		}
	}
	if len(packets) != len(payloads) {
		return fmt.Errorf("%s where %s were injected", countNoun(len(packets), "frame carries HDR10+", "frames carry HDR10+"), countNoun(len(payloads), "entry", "entries"))
	}
	sorted := slices.Clone(packets)
	slices.SortStableFunc(sorted, func(a, b ffmpeg.PacketMetadata) int { return cmp.Compare(a.PTS, b.PTS) })
	for i := range sorted {
		if i > 0 && sorted[i].PTS == sorted[i-1].PTS {
			return fmt.Errorf("two packets have the presentation timestamp %d", sorted[i].PTS)
		}
		if !bytes.Equal(sorted[i].HDR10Plus[0].Payload, payloads[i]) {
			return fmt.Errorf("frame %d in presentation order does not carry the HDR10+ metadata of the source's frame %d", i+1, i+1)
		}
	}
	return nil
}

// toolFailure says why a program a carrier runs failed, for a warning: an hdr10plus_tool that failed
// (see hdr10plustool.Error) with the last lines of its standard error, its last 8,192 bytes at most,
// on the lines after; any other error's first line.
//
// # WHY ITS STANDARD ERROR
//
// hdr10plus_tool says why it fails on its standard error ("Error: …") and ends with status 1 or 3
// (hdr10plus_tool 1.7.2): the status alone leaves the cause to --debug, which a user learns of
// once the run is over. The bound is the one of the standard error of sptenc's TransNetV2 process.
func toolFailure(err error) string {
	var tool *hdr10plustool.Error
	if !errors.As(err, &tool) {
		return firstLine(err)
	}
	said := strings.TrimSpace(tool.Stderr)
	if said == "" {
		return tool.Cause()
	}
	return tool.Cause() + ", its standard error ending with:\n\t" + strings.ReplaceAll(said, "\n", "\n\t")
}
