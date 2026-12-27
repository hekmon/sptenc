package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/dovitool"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"

	"al.essio.dev/pkg/shellescape"
)

// dolbyVision is what encode does with the Dolby Vision of a file it encodes (see planDolbyVision):
// kept as profile 8.1, its RPUs injected into the merged encodes, or dropped, with why.
//
// # WHY PROFILE 8.1
//
// Profile 8.1 is one HEVC stream whose base layer is HDR10 and whose RPU, a NAL unit of type 62 in
// every access unit, carries the Dolby Vision metadata: what sptenc's encodes of the base layer of
// a profile 8.1 or 7 source can carry. Profile 7, the dual layer of UHD Blu-ray discs, needs its
// enhancement layer, which ffmpeg's decoder does not output and no encoder of sptenc writes; its
// RPUs are converted to 8.1 by dovi_tool (mode 2, which removes the mapping to the enhancement
// layer), as the tools converting such discs for players do.
type dolbyVision struct {
	// kept is true while the output is to carry it
	kept bool
	// sourceProfile names the source's profile as the messages and the tag say it: "8.1", "7 MEL",
	// "7 FEL", or "7" when dovi_tool could not tell its enhancement layer
	sourceProfile string
	// fel is true for a source whose enhancement layer is a full one, carrying picture data
	fel bool
	// mode is the dovi_tool mode the RPUs were converted with, 0 when they are the source's
	mode int
	// packets are the source's packets in decode order with their presentation timestamps (in
	// timeBase, its video's) and their RPUs, converted for a profile 7 source, read before the
	// search and put on the frames once they are counted (see mapDolbyVisionFrames), then dropped
	packets  []ffmpeg.PacketRPU
	timeBase string
	// nbRPUs is how many of those packets hold an RPU
	nbRPUs int
	// rpus are the RPUs injected, one per frame in presentation order, written in rpusPath
	rpus     [][]byte
	rpusPath string
	// the versions of the tools, for the tag
	doviToolVersion, mkvmergeVersion string
	// leftOut is how many packets of the source show no frame, their RPUs left out (see
	// framesRPUs)
	leftOut int
	// layerUnknown says why dovi_tool could not tell the enhancement layer of a profile 7 source,
	// empty when it could
	layerUnknown string
	// dropped says why it is not kept, once it is not
	dropped string
}

// drop records why the output does not carry the Dolby Vision of its source.
func (dv *dolbyVision) drop(cause string) {
	dv.kept = false
	dv.dropped = cause
}

// tag is the value of sptenc_hdr_dolby_vision of an output keeping it (see
// metadata.HDR.DolbyVision): the profile written, the source's, the mode of the conversion and the
// versions of dovi_tool and mkvmerge, the RPUs' bytes depending on the first (its mode 2 rewrites
// them) and the record's level on the second (mkvmerge writes the configuration record from the
// RPUs).
func (dv *dolbyVision) tag() string {
	if dv == nil || !dv.kept {
		return ""
	}
	conversion := "RPUs as the source's"
	if dv.mode != 0 {
		conversion = fmt.Sprintf("RPUs converted by mode %d", dv.mode)
	}
	return fmt.Sprintf("profile 8.1 from source profile %s, %s, dovi_tool %s, mkvmerge %s",
		dv.sourceProfile, conversion, dv.doviToolVersion, dv.mkvmergeVersion)
}

// dolbyVisionKept reports whether the output of a source is to carry its Dolby Vision.
func (source hdrSource) dolbyVisionKept() bool {
	return source.dolbyVision != nil && source.dolbyVision.kept
}

// planDolbyVision decides, before the search and before the source is read (see
// planDynamicMetadata), what encode does with the Dolby Vision of the file it encodes (stream its
// video), and returns nil when it carries none. It is kept when every step of what keeping it takes
// succeeds: a profile 8.1 or 7 record over an HDR10 base layer, an HEVC encoder, dovi_tool, mkvmerge
// and mkvextract present; then the RPU of every packet read (see fromPackets), and converted for
// profile 7; then, once the frames of the master are counted, those RPUs put on the frames
// (mapDolbyVisionFrames). Otherwise it is dropped, as sptenc always dropped it, with why. The error
// is the cancellation of the run alone (see countCancelled).
//
// # WHY A STEP THAT FAILS DROPS IT, AND REFUSES NOTHING
//
// Without Dolby Vision the output is what sptenc always made of such a source: its base layer and
// static metadata, HDR10, which every HDR display shows. dovi_tool is no requirement of sptenc, and
// a refusal would stop a batch of encodes on a missing program: the drop is said before the
// search, while stopping the run loses nothing, and tagged (sptenc_hdr_dynamic_metadata_dropped).
// No option turns it off: an output that can carry it does.
func planDolbyVision(ctx context.Context, stream *ffmpeg.FFProbeBinaryStream, source hdrSource,
	encoder ffmpeg.Encoder) (dv *dolbyVision, err error) {
	if !source.pq || !carriesDolbyVision(source.sideData) {
		return nil, nil
	}
	dv = &dolbyVision{}
	record := source.sideData.DolbyVision
	switch {
	case record == nil:
		dv.drop("it comes as RPUs without a configuration record, which tells what its base layer is: sptenc keeps the Dolby Vision of profile 8.1 and 7 sources declaring theirs")
		return
	case record.Profile == 8 && record.BLCompatibilityID == 1:
		dv.sourceProfile = "8.1"
	case record.Profile == 7 && record.BLCompatibilityID == 6:
		dv.sourceProfile, dv.mode = "7", 2
	default:
		dv.drop(fmt.Sprintf("sptenc keeps the Dolby Vision of profile 8.1 and 7 sources, and this one is profile %d with a base layer of compatibility %d",
			record.Profile, record.BLCompatibilityID))
		return
	}
	if !slices.Contains(encodersHEVC, string(encoder)) {
		dv.drop(fmt.Sprintf("Dolby Vision is carried in HEVC outputs only, and %s encodes AV1", encoder))
		return
	}
	if stream.CodecName != ffmpeg.CodecVideoHEVC {
		dv.drop(fmt.Sprintf("its RPUs are read from HEVC streams only, and its video is %s", stream.CodecName))
		return
	}
	// the tools
	if dv.doviToolVersion, err = dovitool.Version(ctx); err != nil {
		if countCancelled(ctx, err) {
			return nil, err
		}
		dv.drop(fmt.Sprintf("dovi_tool is needed to keep it (%d.%d.%d or newer, in the PATH or given by --%s): %s",
			dovitool.MinimumVersion[0], dovitool.MinimumVersion[1], dovitool.MinimumVersion[2], doviToolPathFlagName,
			firstLine(withCurrentDirectoryHint(err, "dovi_tool", doviToolPathFlagName))))
		return dv, nil
	}
	if dv.mkvmergeVersion, err = mkvToolNixVersion(ctx); err != nil {
		if countCancelled(ctx, err) {
			return nil, err
		}
		dv.drop(fmt.Sprintf("mkvmerge and mkvextract of MKVToolNix are needed to keep it, looked for beside mkvpropedit then in the PATH: %s",
			firstLine(err)))
		return dv, nil
	}
	dv.kept = true
	return dv, nil
}

// mkvToolNixVersion checks that mkvmerge and mkvextract run, and returns the version of mkvmerge
// ("v82.0"), the program writing the intermediate file the dynamic metadata are carried in (see
// carryDynamicMetadata).
func mkvToolNixVersion(ctx context.Context) (string, error) {
	mergeVersion, err := mkvtoolnix.GetMKVMergeVersion(ctx)
	if err == nil {
		_, err = mkvtoolnix.GetMKVExtractVersion(ctx)
	}
	if err != nil {
		return "", err
	}
	version, _, _ := strings.Cut(mergeVersion, " ")
	return version, nil
}

// fromPackets takes the RPUs of the source's packets (packetsRead, in decode order, their timestamps in
// timeBase, see planDynamicMetadata), and converts them for a profile 7 source, with dovi_tool, in
// workingDir; a step that fails drops Dolby Vision. The error is the cancellation of the run alone.
func (dv *dolbyVision) fromPackets(ctx context.Context, w io.Writer, packetsRead []ffmpeg.PacketMetadata, timeBase, workingDir string, debug bool) (err error) {
	runtimeError := func(err error) { printRuntimeError(ctx, w, "", err) }
	packets, err := ffmpeg.RPUsOfPackets(packetsRead)
	if err != nil {
		dv.drop("the reading of its RPUs failed: " + firstLine(err))
		return nil
	}
	var holding []int // the packets holding an RPU
	for i, packet := range packets {
		if packet.RPU != nil {
			holding = append(holding, i)
		}
	}
	dv.nbRPUs = len(holding)
	if len(holding) == 0 {
		dv.drop("none of its packets holds an RPU")
		return nil
	}
	dv.packets, dv.timeBase = packets, timeBase
	if dv.mode == 2 {
		// converted in decode order, one by one: the order is the frames' business
		rpus := make([][]byte, len(holding))
		for i, packet := range holding {
			rpus[i] = packets[packet].RPU
		}
		read := filepath.Join(workingDir, "source.rpu.bin")
		converted := filepath.Join(workingDir, "converted.rpu.bin")
		// the files of the conversion, its RPUs held in memory once read: the working directory of
		// a run stopped before its master is left empty, and removed (see encode), but under
		// --debug, which keeps it with what dovi_tool was given and wrote
		if !debug {
			defer func() {
				for _, path := range []string{read, converted, converted + ".json"} {
					os.Remove(path)
				}
			}()
		}
		if err = dovitool.WriteRPUs(read, rpus); err != nil {
			dv.drop("its RPUs could not be written for dovi_tool: " + err.Error())
			return nil
		}
		summary, summaryErr := dovitool.GetSummary(ctx, read, runtimeError)
		switch {
		case countCancelled(ctx, summaryErr):
			return summaryErr
		case summaryErr == nil && (summary.Layer == dovitool.LayerMEL || summary.Layer == dovitool.LayerFEL):
			dv.sourceProfile += " " + string(summary.Layer)
			dv.fel = summary.Layer == dovitool.LayerFEL
		default:
			dv.layerUnknown = "it names none"
			if summaryErr != nil {
				dv.layerUnknown = firstLine(summaryErr)
			}
		}
		if err = dovitool.Edit(ctx, read, `{"mode":2}`, converted, runtimeError); err != nil {
			if countCancelled(ctx, err) {
				return err
			}
			dv.drop("the conversion of its RPUs to profile 8.1 failed: " + firstLine(err))
			return nil
		}
		if rpus, err = dovitool.ReadRPUs(converted); err != nil {
			dv.drop("the RPUs dovi_tool converted can not be read: " + err.Error())
			return nil
		}
		if len(rpus) != len(holding) {
			dv.drop(fmt.Sprintf("dovi_tool converted %d RPUs into %d", len(holding), len(rpus)))
			return nil
		}
		for i, packet := range holding {
			packets[packet].RPU = rpus[i]
		}
	}
	dv.kept = true
	return nil
}

// printDolbyVisionPlan prints, before the search, what encode does with the Dolby Vision of its
// source (what names it): kept, with the warning of a full enhancement layer lost and the line of
// the shot metadata; dropped, with the warning of the dynamic metadata dropped and its cause. The
// other dynamic metadata dropped (HDR10+) are said by the same warning, which names Dolby Vision only
// when it is dropped.
func printDolbyVisionPlan(w io.Writer, what string, source hdrSource) {
	if warning := source.dynamicMetadataWarning(what); warning != "" {
		fmt.Fprintln(w, warning)
	}
	dv := source.dolbyVision
	if dv == nil {
		return
	}
	if !dv.kept {
		fmt.Fprintf(w, "WARNING: Dolby Vision is not kept: %s\n", dv.dropped)
		return
	}
	fmt.Fprintf(w, "Keeping Dolby Vision as profile 8.1 (source profile %s), %s read from its %s, put on its frames once they are counted\n",
		dv.sourceProfile, countNoun(dv.nbRPUs, "RPU", "RPUs"), countNoun(len(dv.packets), "packet", "packets"))
	if dv.layerUnknown != "" {
		fmt.Fprintf(w, "WARNING: dovi_tool could not tell whether the Dolby Vision enhancement layer of %s is a minimal or a full one (%s): it may carry picture data, which the output does not carry\n",
			what, dv.layerUnknown)
	}
	if dv.fel {
		fmt.Fprintf(w, "WARNING: %s carries a Dolby Vision full enhancement layer (FEL), picture data the output does not carry: its pictures are the base layer's, with the RPUs' mapping, not the enhancement layer's residual\n",
			what)
	}
	measured := "the source's pictures"
	if dv.fel {
		measured = "the source's pictures composed with their enhancement layer"
	}
	fmt.Fprintf(w, "\tThe Dolby Vision shot metadata (L1) of the output is the source's, measured on %s, not on the encode's\n", measured)
}

// mapDolbyVisionFrames puts the RPUs read of the source's packets (dv.packets) on its frames, once
// the master's are counted (counted, its video, counted with their timestamps: see
// ffmpeg.CountFramesConfig.Timestamps): one RPU per frame in presentation order (framesRPUs),
// written in workingDir for dovi_tool inject-rpu, which gives the n-th RPU of its file to the n-th
// picture. Otherwise Dolby Vision is dropped, said on w with the counts.
func mapDolbyVisionFrames(w io.Writer, source hdrSource, counted *ffmpeg.FFProbeBinaryStream, workingDir string) {
	dv := source.dolbyVision
	if dv == nil || !dv.kept {
		return
	}
	packets := dv.packets
	dv.packets = nil
	drop := func(cause string) {
		dv.drop(cause)
		fmt.Fprintf(w, "WARNING: Dolby Vision is not kept: %s; %s\n", dv.dropped, source.outputDescription())
	}
	if got := len(counted.ReadFramesPTS) + counted.NbReadFramesWithoutPTS; got != counted.NbReadFrames {
		drop(fmt.Sprintf("the timestamps of %s were read where %s were counted", countNoun(got, "frame", "frames"), countNoun(counted.NbReadFrames, "frame", "frames")))
		return
	}
	rpus, leftOut, err := framesRPUs(packets, dv.timeBase, counted.ReadFramesPTS, counted.NbReadFramesWithoutPTS)
	if err != nil {
		drop("its RPUs do not map onto its frames: " + err.Error())
		return
	}
	path := filepath.Join(workingDir, "frames.rpu.bin")
	if err = dovitool.WriteRPUs(path, rpus); err != nil {
		drop("its RPUs could not be written for dovi_tool: " + err.Error())
		return
	}
	dv.rpus, dv.rpusPath, dv.leftOut = rpus, path, leftOut
	if leftOut > 0 {
		fmt.Fprintf(w, "\tLeft out the RPUs of %s the decoder shows no frame of\n", countNoun(leftOut, "packet", "packets"))
	}
}

// framesRPUs gives the RPUs of the frames of a stream, in presentation order: the RPUs of its
// packets (packets, in decode order, see ffmpeg.PacketRPUs, their timestamps in timeBase) that show
// the frames decoded (frames, withoutPTS: see shownPackets). leftOut counts the other packets,
// which show no frame. Every frame's packet must hold an RPU.
func framesRPUs(packets []ffmpeg.PacketRPU, timeBase string, frames []time.Duration, withoutPTS int) (rpus [][]byte, leftOut int, err error) {
	times := make([]packetTime, len(packets))
	for i, packet := range packets {
		times[i] = packetTime{packet.PTS, packet.HasPTS}
	}
	order, leftOut, err := shownPackets(times, timeBase, frames, withoutPTS)
	if err != nil {
		return nil, 0, err
	}
	// the first packet in decode order whose frame has no RPU is named, as the stream holds them
	missing := -1
	rpus = make([][]byte, len(order))
	for i, packet := range order {
		if packets[packet].RPU == nil && (missing < 0 || packet < missing) {
			missing = packet
		}
		rpus[i] = packets[packet].RPU
	}
	if missing >= 0 {
		return nil, 0, fmt.Errorf("packet %d (presentation timestamp %d) holds no RPU", missing+1, packets[missing].PTS)
	}
	return rpus, leftOut, nil
}

// packetTime is the presentation timestamp of a packet, HasPTS false when it has none.
type packetTime struct {
	PTS    int64
	HasPTS bool
}

// shownPackets gives the index of the packet of every frame of a stream, in presentation order:
// the packets (in decode order, their presentation timestamps in timeBase) whose presentation
// timestamp is one of the frames decoded (frames, as ffmpeg.CountFrames gives them with the
// file's timestamps; none may be missing, withoutPTS counting those that are), sorted by it.
// leftOut counts the other packets, which show no frame. Every frame must be one packet's.
//
// # WHY THE FRAMES DECODED TELL WHICH PACKETS ARE SHOWN
//
// The decoder decides which pictures it outputs, and whether a packet has a timestamp says nothing
// of it: a stream cut on a CRA picture starts with the RASL pictures that reference what was cut
// off, which it outputs no frame of, and ffmpeg's -ss with a stream copy left 3 of them without a
// timestamp on a libx265 clip, where its segment muxer gave the 3 of a segment timestamps lower
// than the CRA's when the file held audio; a CRA picture rewritten as a BLA one in the middle of a
// stream drops the RASL pictures after it, all with timestamps; an MP4 edit list starting after a
// keyframe drops the pictures before its start. Matched against the frames' timestamps, every one
// of these is a packet whose timestamp no frame has.
//
// Rejected: telling the pictures not shown by the type of their NAL units (the RASL ones after the
// first CRA picture). It is wrong of the leading pictures a segment muxer gave a timestamp, and
// follows neither a BLA picture in the middle of a stream nor an edit list.
func shownPackets(packets []packetTime, timeBase string, frames []time.Duration, withoutPTS int) (order []int, leftOut int, err error) {
	if withoutPTS > 0 {
		return nil, 0, fmt.Errorf("%s decoded without a presentation timestamp", countNoun(withoutPTS, "frame was", "frames were"))
	}
	frameSet := make(map[time.Duration]bool, len(frames))
	for _, frame := range frames {
		if frameSet[frame] {
			return nil, 0, fmt.Errorf("two frames were decoded at %s", frame)
		}
		frameSet[frame] = true
	}
	type shownPacket struct {
		time  time.Duration
		index int
	}
	var shown []shownPacket
	used := make(map[time.Duration]int, len(frames))
	for i, packet := range packets {
		if !packet.HasPTS {
			leftOut++
			continue
		}
		at, err := ffmpeg.FrameTimestamp(packet.PTS, timeBase)
		if err != nil {
			return nil, 0, fmt.Errorf("packet %d: %w", i+1, err)
		}
		if !frameSet[at] {
			leftOut++
			continue
		}
		if other, found := used[at]; found {
			return nil, 0, fmt.Errorf("packets %d and %d have the presentation timestamp of the frame at %s", other, i+1, at)
		}
		used[at] = i + 1
		shown = append(shown, shownPacket{at, i})
	}
	if len(shown) != len(frames) {
		return nil, 0, fmt.Errorf("%s decoded where %d of its %s have their timestamps",
			countNoun(len(frames), "frame", "frames"), len(shown), countNoun(len(packets), "packet", "packets"))
	}
	slices.SortFunc(shown, func(a, b shownPacket) int { return cmp.Compare(a.time, b.time) })
	order = make([]int, len(shown))
	for i, packet := range shown {
		order[i] = packet.index
	}
	return order, leftOut, nil
}

// presentationRPUs gives the RPUs of the packets of a stream every packet of which shows a frame,
// the merged encodes with what was injected into them: each must have a presentation timestamp, its
// own, and an RPU; sorted by it.
func presentationRPUs(packets []ffmpeg.PacketRPU) (rpus [][]byte, err error) {
	sorted := slices.Clone(packets)
	for i, packet := range sorted {
		switch {
		case !packet.HasPTS:
			return nil, fmt.Errorf("packet %d has no presentation timestamp", i+1)
		case packet.RPU == nil:
			return nil, fmt.Errorf("packet %d (presentation timestamp %d) holds no RPU", i+1, packet.PTS)
		}
	}
	slices.SortStableFunc(sorted, func(a, b ffmpeg.PacketRPU) int { return cmp.Compare(a.PTS, b.PTS) })
	for i := range sorted {
		if i > 0 && sorted[i].PTS == sorted[i-1].PTS {
			return nil, fmt.Errorf("two packets have the presentation timestamp %d", sorted[i].PTS)
		}
		rpus = append(rpus, sorted[i].RPU)
	}
	return rpus, nil
}

// checkDolbyVisionOutput checks that a file (path) carries the Dolby Vision encode kept (dv): a
// configuration record of profile 8, compatibility 1 and no enhancement layer, and on every packet
// in presentation order the RPU injected for that frame (presentationRPUs, as many). Run on the
// intermediate file before the remux and on the output after it (see carryDynamicMetadata).
func checkDolbyVisionOutput(ctx context.Context, w io.Writer, path, workingDir string, dv *dolbyVision, debug bool) error {
	stats, err := probeStreams(ctx, path, false, debug)
	if err != nil {
		return err
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		return errors.New("no video stream")
	}
	data, err := ffmpeg.ReadHDRSideData(video.SideDataList)
	if err != nil {
		return err
	}
	switch record := data.DolbyVision; {
	case record == nil:
		return errors.New("no Dolby Vision configuration record")
	case record.Profile != 8 || record.BLCompatibilityID != 1 || record.ELPresent || !record.RPUPresent:
		return fmt.Errorf("a Dolby Vision configuration record of profile %d, compatibility %d, enhancement layer %t, RPU %t, where profile 8, compatibility 1, an RPU and no enhancement layer was written",
			record.Profile, record.BLCompatibilityID, record.ELPresent, record.RPUPresent)
	}
	packets, err := ffmpeg.PacketRPUs(ctx, ffmpeg.PacketRPUsConfig{Path: path,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(w, "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) { printRuntimeError(ctx, w, "", err) }})
	if err != nil {
		return err
	}
	rpus, err := presentationRPUs(packets)
	if err != nil {
		return err
	}
	if len(rpus) != len(dv.rpus) {
		return fmt.Errorf("%s where %s were injected", countNoun(len(rpus), "frame carries an RPU", "frames carry an RPU"), countNoun(len(dv.rpus), "RPU", "RPUs"))
	}
	for i := range rpus {
		if !bytes.Equal(rpus[i], dv.rpus[i]) {
			return fmt.Errorf("frame %d in presentation order does not carry the RPU injected for it", i+1)
		}
	}
	return nil
}

// dynamicMetadataCarrier is dynamic metadata of the source the merged encodes are given back after
// the search (see carryDynamicMetadata): HDR10+, then Dolby Vision (hdrSource.carriers), each kept or
// dropped on its own, with its own program, checks and cause.
type dynamicMetadataCarrier interface {
	// name is what the messages call it
	name() string
	// kept tells it is still to be carried
	kept() bool
	// drop records why it is not, dropped gives it
	drop(cause string)
	dropped() string
	// inject writes stream, a raw HEVC stream, into output with the metadata added
	inject(ctx context.Context, stream, output string, runtimeError func(error)) error
	// adds tells whether a NAL unit of the stream carrying the metadata is one inject adds to an
	// access unit, or puts in place of the one the access unit holds: the only units the check of
	// the stream against the encodes lets differ (see sameAccessUnits), each carrier adding at most
	// one unit of a type to an access unit
	adds(unit ffmpeg.NALUnit) bool
	// check tells whether a Matroska file carries the metadata where they belong, its debug lines
	// and runtime errors written on w
	check(ctx context.Context, w io.Writer, path, workingDir string, debug bool) error
	// carried is the line said once the output carries it
	carried() string
}

// dolbyVisionCarrier carries Dolby Vision as profile 8.1: see dolbyVision.
type dolbyVisionCarrier struct{ dv *dolbyVision }

func (c dolbyVisionCarrier) name() string      { return "Dolby Vision" }
func (c dolbyVisionCarrier) kept() bool        { return c.dv.kept }
func (c dolbyVisionCarrier) drop(cause string) { c.dv.drop(cause) }
func (c dolbyVisionCarrier) dropped() string   { return c.dv.dropped }
func (c dolbyVisionCarrier) adds(unit ffmpeg.NALUnit) bool {
	// the RPU (UNSPEC62), and the access unit delimiter dovi_tool inject-rpu writes at the start of
	// every access unit
	return unit.Type == hevcNALUnitRPU || unit.Type == hevcNALUnitAUD
}
func (c dolbyVisionCarrier) inject(ctx context.Context, stream, output string, runtimeError func(error)) error {
	return dovitool.Inject(ctx, stream, c.dv.rpusPath, output, runtimeError)
}
func (c dolbyVisionCarrier) check(ctx context.Context, w io.Writer, path, workingDir string, debug bool) error {
	return checkDolbyVisionOutput(ctx, w, path, workingDir, c.dv, debug)
}
func (c dolbyVisionCarrier) carried() string {
	return fmt.Sprintf("Dolby Vision kept: profile 8.1, %s", countNoun(len(c.dv.rpus), "RPU", "RPUs"))
}

// carriers returns the dynamic metadata of a source to carry into its output, those planned to be
// kept: HDR10+ first, then Dolby Vision.
//
// # WHY HDR10+ FIRST
//
// The two orders gave byte-identical streams, with libx265 and hevc_nvenc and on an excerpt of a
// remux carrying both (hdr10plus_tool 1.7.2, dovi_tool 2.3.5): each tool keeps what the other
// added. HDR10+ first leaves dovi_tool's handling of the access unit delimiters, which it writes
// into every access unit, to the last injection.
func (source hdrSource) carriers() (carriers []dynamicMetadataCarrier) {
	if source.hdr10PlusKept() {
		carriers = append(carriers, hdr10PlusCarrier{source.hdr10Plus})
	}
	if source.dolbyVisionKept() {
		carriers = append(carriers, dolbyVisionCarrier{source.dolbyVision})
	}
	return
}

// carryDynamicMetadata returns the video the remux takes for the output: merged, the merged
// encodes, when no dynamic metadata are to be carried (carriers still kept) or none could be;
// otherwise an intermediate Matroska file of the same packets carrying them, written in workingDir.
// A failure of a carrier's own step (its injection, the stream it wrote compared with the one it was
// given, its check) drops it alone, said on w, and the intermediate is written again from the
// encodes' raw stream with the carriers left; a failure of a step they share drops them all. The
// error is the cancellation of the run alone.
//
// # HOW
//
//  1. mkvextract writes the HEVC track of merged as a raw stream, with its timestamps
//     (timestamps_v2), in one run: the very NAL units of its packets, where ffmpeg's
//     hevc_mp4toannexb repeats the SEI messages of the decoder configuration before every random
//     access point (60 NAL units against 66, on a libx265 clip of 48 frames).
//  2. Each carrier adds its NAL units to the stream (hdr10plus_tool inject for HDR10+, dovi_tool
//     inject-rpu for Dolby Vision), and what it wrote is compared with what it was given, NAL unit
//     by NAL unit, before the next carrier is given it (sameInjection): one whose injection changed
//     anything but its own units is dropped, the next carrier given the stream it was given.
//  3. mkvmerge muxes the stream at the timestamps of merged, with every property of the track as
//     mkvmerge -J reads it from merged: its colour description, its mastering display and light
//     level, its chroma siting, its default flag, its language, and its encoder tag. Bare mkvmerge
//     writes none of the first three, an interlacing flag of its own and statistics tags, which
//     ffprobe then read as another field order, another encoder and another chroma location.
//     mkvmerge writes the Dolby Vision configuration record from the RPUs, and the floats of the
//     mastering display in 4 bytes, where ffmpeg writes 8: a minimum luminance of 0.0001 came back
//     as 9.999999747378752e-05, float32(0.0001), the bitstream's own values untouched.
//  4. mkvpropedit sets the default duration of merged (without it mkvmerge writes 42 ms, which
//     ffprobe reads as an r_frame_rate of 500/21 at 24 fps) and the progressive flag (2).
//  5. The intermediate is checked: its access units, NAL unit by NAL unit, against merged's, the
//     same timestamps and keyframes, every unit of merged's in its order and of the same bytes,
//     nothing else but what each carrier declares it adds and what mkvextract writes in-band from
//     the decoder configuration of merged (sameAccessUnits); its stream the same picture size,
//     pixel format, colours, chroma location, field order and frame rate; and each carrier's own
//     check. The remux then takes it as it takes merged.
//
// # WHY ONE CARRIER'S FAILURE IS WRITTEN AGAIN WITHOUT IT
//
// A carrier failing its own check leaves in the stream what it added, which the output can not
// carry, beside what the others added correctly: dropping them all would lose what can be carried.
// The stream is written again from the raw stream of the encodes with the carriers that passed, and
// checked again; a round drops at least one carrier, so the rounds end.
//
// Rejected: injecting into each encode before the merge (one more step per encode of the search,
// and a segment's RPUs to cut out of the source's); ffmpeg's own Dolby Vision bitstream filter,
// which converts no profile; letting ffmpeg mux the injected stream, whose raw HEVC demuxer has no
// timestamps to give.
func carryDynamicMetadata(ctx context.Context, w io.Writer, merged string, carriers []dynamicMetadataCarrier,
	workingDir string, debug bool) (video string, err error) {
	carriers = slices.DeleteFunc(slices.Clone(carriers), func(c dynamicMetadataCarrier) bool { return !c.kept() })
	if len(carriers) == 0 {
		return merged, nil
	}
	printDebug := func(s string) {
		if debug {
			fmt.Fprintf(w, "DEBUG: %s\n", s)
		}
	}
	runtimeError := func(err error) { printRuntimeError(ctx, w, "", err) }
	dropAll := func(cause string) (string, error) {
		dropCarried(w, carriers, cause)
		return merged, nil
	}
	failed := func(step string, err error) (string, error) {
		if countCancelled(ctx, err) {
			return "", err
		}
		return dropAll(step + " failed: " + firstLine(err))
	}
	removeUnlessDebug := func(path string) {
		if !debug {
			os.Remove(path)
		}
	}
	id, err := mkvtoolnix.Identify(ctx, merged)
	if err != nil {
		return failed("reading the encoded video with mkvmerge", err)
	}
	var track *mkvtoolnix.Track
	for i := range id.Tracks {
		if id.Tracks[i].Type == "video" {
			track = &id.Tracks[i]
			break
		}
	}
	if track == nil {
		return dropAll("mkvmerge finds no video track in the encoded video")
	}
	raw := filepath.Join(workingDir, "merged.hevc")
	timestamps := filepath.Join(workingDir, "merged.timestamps.txt")
	if err = mkvtoolnix.ExtractTrack(ctx, mkvtoolnix.ExtractConfig{Path: merged, TrackID: track.ID, Stream: raw,
		Timestamps: timestamps, Debug: printDebug, RuntimeError: runtimeError}); err != nil {
		return failed("the extraction of the encoded video with mkvextract", err)
	}
	defer removeUnlessDebug(raw)
	options, err := mergeTrackOptions(track, timestamps, filepath.Join(workingDir, "merged.tags.xml"))
	if err != nil {
		return dropAll("the properties of the encoded video can not be given to mkvmerge: " + err.Error())
	}
	for round := 1; ; round++ {
		var injected []dynamicMetadataCarrier
		stream := raw
		for i, c := range carriers {
			output := filepath.Join(workingDir, fmt.Sprintf("merged.%d.%d.hevc", round, i+1))
			if err = c.inject(ctx, stream, output, runtimeError); err != nil {
				if countCancelled(ctx, err) {
					return "", err
				}
				c.drop("its injection failed: " + toolFailure(err))
				fmt.Fprintf(w, "WARNING: %s is not kept: %s\n", c.name(), c.dropped())
				continue
			}
			// what it wrote against what it was given, before the next carrier is given it: an
			// injection changing anything else drops its carrier alone (see sameInjection)
			if err = sameInjection(ctx, stream, output, c); err != nil {
				if countCancelled(ctx, err) {
					return "", err
				}
				removeUnlessDebug(output)
				c.drop("its injection changed the stream beyond what it adds: " + firstLine(err))
				fmt.Fprintf(w, "WARNING: %s is not kept: %s\n", c.name(), c.dropped())
				continue
			}
			if stream != raw {
				removeUnlessDebug(stream)
			}
			stream = output
			injected = append(injected, c)
		}
		if len(injected) == 0 {
			return merged, nil
		}
		carriers = injected
		// the intermediate
		intermediate := filepath.Join(workingDir, fmt.Sprintf("merged.dynamic.%d.mkv", round))
		if err = mkvtoolnix.Merge(ctx, mkvtoolnix.MergeConfig{Output: intermediate, Options: options, Input: stream,
			Debug: printDebug, RuntimeError: runtimeError}); err != nil {
			return failed("mkvmerge", err)
		}
		removeUnlessDebug(stream)
		set := []string{"interlaced=2"}
		if duration, ok := track.Properties["default_duration"]; ok {
			set = append([]string{"default-duration=" + string(duration)}, set...)
		}
		if err = mkvtoolnix.SetTrackProperties(ctx, intermediate, "track:v1", set, printDebug); err != nil {
			return failed("setting the default duration and progressive flag with mkvpropedit", err)
		}
		// the checks of the intermediate
		if err = sameAccessUnits(ctx, merged, intermediate, carriers, printDebug, runtimeError); err != nil {
			return failed("the check of the stream carrying it against the encodes", err)
		}
		if err = sameVideoStream(ctx, merged, intermediate, debug); err != nil {
			return failed("the check of the stream carrying it against the encodes", err)
		}
		var passed []dynamicMetadataCarrier
		for _, c := range carriers {
			if err = c.check(ctx, w, intermediate, workingDir, debug); err != nil {
				if countCancelled(ctx, err) {
					return "", err
				}
				c.drop("the check of the stream carrying it failed: " + firstLine(err))
				fmt.Fprintf(w, "WARNING: %s is not kept: %s\n", c.name(), c.dropped())
				continue
			}
			passed = append(passed, c)
		}
		if len(passed) == len(carriers) {
			return intermediate, nil
		}
		// written again without what failed its check (see carryDynamicMetadata)
		removeUnlessDebug(intermediate)
		if len(passed) == 0 {
			return merged, nil
		}
		carriers = passed
	}
}

// mergeTrackOptions gives mkvmerge the properties of track, the video of the merged encodes as
// mkvmerge -J describes it, for the raw stream it muxes (TID 0), with the timestamps of that track
// (timestamps, mkvextract's timestamps_v2) and its encoder tag, written as a tags file at tagsPath:
// see carryDynamicMetadata.
func mergeTrackOptions(track *mkvtoolnix.Track, timestamps, tagsPath string) (options []string, err error) {
	if timestamps, err = filepath.Abs(timestamps); err != nil {
		return
	}
	options = []string{"--disable-track-statistics-tags", "--timestamps", "0:" + timestamps}
	property := func(name string) (string, bool, error) {
		raw, found := track.Properties[name]
		if !found {
			return "", false, nil
		}
		if len(raw) > 0 && raw[0] == '"' {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return "", false, fmt.Errorf("property %s: %w", name, err)
			}
			return text, true, nil
		}
		return string(raw), true, nil
	}
	for _, p := range []struct{ property, option string }{
		{"color_matrix_coefficients", "--colour-matrix-coefficients"},
		{"color_range", "--colour-range"},
		{"color_transfer_characteristics", "--colour-transfer-characteristics"},
		{"color_primaries", "--colour-primaries"},
		{"chroma_siting", "--chroma-siting"},
		{"max_content_light", "--max-content-light"},
		{"max_frame_light", "--max-frame-light"},
		{"max_luminance", "--max-luminance"},
		{"min_luminance", "--min-luminance"},
		{"chromaticity_coordinates", "--chromaticity-coordinates"},
		{"white_color_coordinates", "--white-colour-coordinates"},
		{"language", "--language"},
	} {
		value, found, err := property(p.property)
		if err != nil {
			return nil, err
		}
		if found {
			options = append(options, p.option, "0:"+value)
		}
	}
	if value, found, err := property("default_track"); err != nil {
		return nil, err
	} else if found {
		flag := "0"
		if value == "true" {
			flag = "1"
		}
		options = append(options, "--default-track-flag", "0:"+flag)
	}
	encoder, found, err := property("tag_encoder")
	if err != nil {
		return nil, err
	}
	if found {
		if tagsPath, err = filepath.Abs(tagsPath); err != nil {
			return nil, err
		}
		if err = writeEncoderTag(tagsPath, encoder); err != nil {
			return nil, err
		}
		options = append(options, "--tags", "0:"+tagsPath)
	}
	return options, nil
}

// writeEncoderTag writes a Matroska tags file holding the ENCODER tag value, escaped as XML: a value
// holding & and é came back intact through mkvmerge escaped.
func writeEncoderTag(path, value string) error {
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(value)); err != nil {
		return err
	}
	content := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		"<Tags><Tag><Targets/><Simple><Name>ENCODER</Name><String>" + escaped.String() + "</String></Simple></Tag></Tags>\n"
	return os.WriteFile(path, []byte(content), 0o644)
}

// The HEVC NAL unit types the checks of the carriers name.
const (
	hevcNALUnitVPS = 32 // video parameter set
	hevcNALUnitSPS = 33 // sequence parameter set
	hevcNALUnitPPS = 34 // picture parameter set
	hevcNALUnitAUD = 35 // access unit delimiter
	hevcNALUnitRPU = 62 // UNSPEC62, the Dolby Vision RPU
)

// sameAccessUnits fails when the video of other, the merged encodes (reference) carrying dynamic
// metadata, holds anything but their access units with what the carriers add: read NAL unit by
// NAL unit (ffmpeg.VideoNALUnits), the same time base, and for every access unit in decode order
// the same timestamps and keyframe flag and the same NAL units in the same order, but for those a
// carrier adds (see dynamicMetadataCarrier.adds) on either side; and, before a keyframe whose packet
// holds no parameter set, those of the decoder configuration record of reference, its SEI messages
// too before the first access unit (see compareAccessUnits).
func sameAccessUnits(ctx context.Context, reference, other string, carriers []dynamicMetadataCarrier, debug func(string), runtimeError func(error)) error {
	read := func(path string) (ffmpeg.NALUnitsStream, error) {
		return ffmpeg.VideoNALUnits(ctx, ffmpeg.VideoNALUnitsConfig{Path: path, Debug: debug, RuntimeError: runtimeError})
	}
	want, err := read(reference)
	if err != nil {
		return err
	}
	got, err := read(other)
	if err != nil {
		return err
	}
	return compareAccessUnits(want, got, carriers)
}

// compareAccessUnits compares the stream carrying dynamic metadata (got) with the encodes (want):
// see sameAccessUnits.
//
// # WHY UNIT BY UNIT
//
// A carrier adds NAL units to every access unit, and nothing else of the stream may change: a
// parameter set or an SEI message another carrier or a tool rewrote (the mastering display, the
// light level) would leave the pictures decoded the same and declare something else of them. Each
// carrier tells the units it adds, by their type and their first bytes (Dolby Vision its RPU, of
// type 62, and the access unit delimiter dovi_tool writes; HDR10+ a prefix SEI starting with
// its ITU-T T.35 message), so that every other unit is compared byte for byte.
//
// # WHY THE DECODER CONFIGURATION BEFORE KEYFRAMES
//
// mkvextract (v82.0) writes the parameter sets of the track's decoder configuration record in-band
// before every keyframe whose packet holds none, and the record's SEI messages after them before
// the first access unit alone: on the merge of two libx265 encodes of 48 frames, whose packets hold
// no parameter set, the record's VPS, SPS and PPS before each of the 4 keyframes and its SEI
// message (libx265's options, 2,331 bytes) before the first; on the merge of two hevc_nvenc encodes
// of 24 frames, whose record holds no SEI message, the three before each of the 2. They are the
// units a decoder of the encodes reads there from the record, and they are let through there alone,
// exactly the record's in its order, only where the packet of the encodes holds no parameter set;
// any other unit, there or elsewhere, is a difference.
func compareAccessUnits(want, got ffmpeg.NALUnitsStream, carriers []dynamicMetadataCarrier) error {
	if want.TimeBase != got.TimeBase {
		return fmt.Errorf("time base %s where the encodes have %s", got.TimeBase, want.TimeBase)
	}
	if len(want.AccessUnits) != len(got.AccessUnits) {
		return fmt.Errorf("%s where the encodes hold %d", countNoun(len(got.AccessUnits), "access unit", "access units"), len(want.AccessUnits))
	}
	added := func(unit ffmpeg.NALUnit) int {
		for i, c := range carriers {
			if c.adds(unit) {
				return i
			}
		}
		return -1
	}
	isParameterSet := func(unit ffmpeg.NALUnit) bool {
		return unit.Type == hevcNALUnitVPS || unit.Type == hevcNALUnitSPS || unit.Type == hevcNALUnitPPS
	}
	parameterSets := slices.DeleteFunc(slices.Clone(want.Configuration), func(unit ffmpeg.NALUnit) bool { return !isParameterSet(unit) })
	describe := func(unit ffmpeg.NALUnit) string {
		return fmt.Sprintf("a NAL unit of type %d and %d bytes", unit.Type, unit.Size)
	}
	for i := range want.AccessUnits {
		w, g := want.AccessUnits[i], got.AccessUnits[i]
		where := fmt.Sprintf("access unit %d (presentation timestamp %s)", i+1, w.PTS)
		if w.PTS != g.PTS || w.DTS != g.DTS || w.Keyframe != g.Keyframe {
			return fmt.Errorf("%s: timestamps %s and %s, keyframe %t, where the encodes' are %s and %s, keyframe %t",
				where, g.PTS, g.DTS, g.Keyframe, w.PTS, w.DTS, w.Keyframe)
		}
		var wantUnits, gotUnits []ffmpeg.NALUnit
		for _, unit := range w.Units {
			if added(unit) < 0 {
				wantUnits = append(wantUnits, unit)
			}
		}
		addedTypes := make(map[[2]int]bool)
		for _, unit := range g.Units {
			carrier := added(unit)
			if carrier < 0 {
				gotUnits = append(gotUnits, unit)
				continue
			}
			if addedTypes[[2]int{carrier, unit.Type}] {
				return fmt.Errorf("%s: two NAL units of type %d added by %s", where, unit.Type, carriers[carrier].name())
			}
			addedTypes[[2]int{carrier, unit.Type}] = true
		}
		// the decoder configuration mkvextract writes in-band before a keyframe whose packet holds
		// no parameter set: its parameter sets, and before the first access unit its SEI messages
		// too, in the record's order
		if w.Keyframe && !slices.ContainsFunc(wantUnits, isParameterSet) {
			written := parameterSets
			if i == 0 {
				written = want.Configuration
			}
			if len(written) > 0 && len(gotUnits) >= len(written) && slices.EqualFunc(gotUnits[:len(written)], written, ffmpeg.NALUnit.SameBytes) {
				gotUnits = gotUnits[len(written):]
			}
		}
		for j := range max(len(wantUnits), len(gotUnits)) {
			switch {
			case j >= len(gotUnits):
				return fmt.Errorf("%s: %s of the encodes missing", where, describe(wantUnits[j]))
			case j >= len(wantUnits):
				return fmt.Errorf("%s: %s the encodes do not hold", where, describe(gotUnits[j]))
			case gotUnits[j].Type != wantUnits[j].Type || gotUnits[j].Size != wantUnits[j].Size:
				return fmt.Errorf("%s: %s where the encodes hold %s", where, describe(gotUnits[j]), describe(wantUnits[j]))
			case !gotUnits[j].SameBytes(wantUnits[j]):
				return fmt.Errorf("%s: %s whose bytes are not the encodes'", where, describe(gotUnits[j]))
			}
		}
	}
	return nil
}

// sameVideoStream fails when the video stream of other does not declare what the reference's does
// of its pictures: size, pixel format, colours, chroma location, field order and frame rate, the
// properties the remux and the checks after it read of the new video.
func sameVideoStream(ctx context.Context, reference, other string, debug bool) error {
	read := func(path string) (*ffmpeg.FFProbeBinaryStream, error) {
		stats, err := probeStreams(ctx, path, false, debug)
		if err != nil {
			return nil, err
		}
		video := stats.VideoTrackSkippingCovers()
		if video == nil {
			return nil, fmt.Errorf("no video stream in %s", shellescape.Quote(filepath.Base(path)))
		}
		return video, nil
	}
	want, err := read(reference)
	if err != nil {
		return err
	}
	got, err := read(other)
	if err != nil {
		return err
	}
	for _, p := range []struct{ name, want, got string }{
		{"codec", string(want.CodecName), string(got.CodecName)},
		{"width", strconv.Itoa(want.Width), strconv.Itoa(got.Width)},
		{"height", strconv.Itoa(want.Height), strconv.Itoa(got.Height)},
		{"pix_fmt", want.PixFmt, got.PixFmt},
		{"color_range", want.ColorRange, got.ColorRange},
		{"color_space", want.ColorSpace, got.ColorSpace},
		{"color_transfer", want.ColorTransfer, got.ColorTransfer},
		{"color_primaries", want.ColorPrimaries, got.ColorPrimaries},
		{"chroma_location", want.ChromaLocation, got.ChromaLocation},
		{"field_order", want.FieldOrder, got.FieldOrder},
		{"r_frame_rate", want.RFrameRate, got.RFrameRate},
	} {
		if p.want != p.got {
			return fmt.Errorf("%s %q where the encodes declare %q", p.name, p.got, p.want)
		}
	}
	return nil
}

// checkCarriedOutput checks, right after the remux, that the output carries every dynamic metadata
// carried into its new video (see carryDynamicMetadata), and drops each that it does not, said on
// w. It returns whether any was dropped there, for encode to write the output again with the
// others, or from the merged encodes when none is left; the error is the cancellation of the run
// alone.
func checkCarriedOutput(ctx context.Context, w io.Writer, output string, carriers []dynamicMetadataCarrier,
	workingDir string, debug bool) (dropped bool, err error) {
	for _, c := range carriers {
		if !c.kept() {
			continue
		}
		if err = c.check(ctx, w, output, workingDir, debug); err != nil {
			if countCancelled(ctx, err) {
				return false, err
			}
			c.drop("the output failed its check: " + firstLine(err))
			fmt.Fprintf(w, "WARNING: %s is not kept: %s; writing the output again without it\n", c.name(), firstLine(err))
			dropped = true
		}
	}
	if !dropped {
		for _, c := range carriers {
			if c.kept() {
				fmt.Fprintf(w, "\t%s\n", c.carried())
			}
		}
	}
	return dropped, nil
}

// dropCarried drops every dynamic metadata of carriers still kept, for the cause given, said on w:
// a step they all depend on failed, and the output is remuxed from the merged encodes.
func dropCarried(w io.Writer, carriers []dynamicMetadataCarrier, cause string) {
	for _, c := range carriers {
		if c.kept() {
			c.drop(cause)
			fmt.Fprintf(w, "WARNING: %s is not kept: %s; the output is HDR10, its base layer and static metadata\n", c.name(), cause)
		}
	}
}

// createUncheckedOutput creates, in the directory of the output (outputPath), the file the remux
// writes an output carrying dynamic metadata to before it is checked (see encode): a name of its
// own, hidden and holding the output's, created only where no file has it, so that no file of the
// user's is written over nor removed, nor two runs writing the same output each other's.
//
// # WHY NOT os.CreateTemp
//
// The file is renamed to the output once checked, and ffmpeg writes into it as it is, keeping its
// permissions: os.CreateTemp creates its files 0600, and the outputs of a run carrying Dolby Vision
// or HDR10+ came out readable by their owner alone (-rw-------), where every other output of sptenc,
// which ffmpeg creates, has the permissions the user's umask gives (-rw-r--r-- under 0022). The file
// is created 0666 as ffmpeg creates its own, the umask applying alike.
func createUncheckedOutput(outputPath string) (string, error) {
	dir, base := filepath.Dir(outputPath), filepath.Base(outputPath)
	for range 10000 {
		name := filepath.Join(dir, fmt.Sprintf(".%s.%d.unchecked.mkv", base, uncheckedOutputNumber()))
		file, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err = file.Close(); err != nil {
			os.Remove(name)
			return "", err
		}
		return name, nil
	}
	return "", fmt.Errorf("no unused name for a file beside %s", outputPath)
}

// uncheckedOutputNumber gives the number of a name createUncheckedOutput tries, drawn at random; a
// test gives the numbers it wants.
var uncheckedOutputNumber = rand.Uint32

// firstLine gives the first line of an error, the command lines and outputs the errors of the
// programs carry after it left to --debug.
func firstLine(err error) string {
	if err == nil {
		return ""
	}
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

// countNoun gives a count with its noun, singular for 1.
func countNoun(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
