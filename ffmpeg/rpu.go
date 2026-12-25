package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

// PacketRPU is the Dolby Vision RPU of one packet of an HEVC video stream, with the packet's
// presentation timestamp: see PacketRPUs.
type PacketRPU struct {
	// PTS is the presentation timestamp of the packet in the time base of its stream, valid when
	// HasPTS: the leading pictures of an open GOP a stream copy cut before their random access point
	// (RASL) can have none.
	PTS    int64
	HasPTS bool
	// RPU is the NAL unit of type 62 of the packet without its two bytes of header, its emulation
	// prevention bytes kept: what dovi_tool writes after each start code of the RPU files it makes
	// (extract-rpu, editor, generate). nil when the packet holds none.
	RPU []byte
}

// PacketRPUsConfig holds the configuration of PacketRPUs.
type PacketRPUsConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0), HEVC
	Path string
	// TempDir is where the RPUs are written while ffmpeg reads, removed once read
	TempDir string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// PacketRPUs reads the Dolby Vision RPU of every packet of the video of a file, in decode order,
// with the packet's presentation timestamp: ffmpeg copies the stream, each packet given an access
// unit delimiter of its own and keeping it and its RPU alone (hevc_metadata=aud=insert,
// filter_units=pass_types=35|62), written as a raw HEVC stream, while ffprobe lists the
// presentation timestamps of the packets, the two paired by their order. Two long runs, at
// ProcessPriority, run at once: both read the whole file, the second mostly from the page cache.
// Which packets show a frame, and in which order, is the caller's to tell (by the timestamps of
// the frames decoded, see CountFramesConfig.Timestamps).
//
// # WHY THE RPUS ARE READ HERE, AND NOT BY DOVI_TOOL
//
// dovi_tool extract-rpu sorts the RPUs it extracts by the picture order count of their pictures,
// computed in an unsigned 64-bit integer that wraps on a stream starting on a CRA picture whose
// picture order count is in the upper half of its range (hevc_parser 0.6.10, src/hevc/slice.rs):
// on a libx265 stream of 400 frames whose picture order counts take 8 bits, cut by a stream copy
// at 7.01 s on a CRA picture (259 packets, 256 frames), dovi_tool 2.3.5 extracted 259 RPUs, and
// 24 of the last 256 were not those of the frames in presentation order (the order of the frames
// ffprobe decodes, each frame's RPU that of the packet of its timestamp). It has no
// option keeping the order of the stream (dovi_tool 2.3.5, extract-rpu --help). Read here, each
// RPU is its packet's, and the order of the frames is the container's timestamps, which the
// decoder follows.
//
// # WHY THE TIMESTAMPS COME FROM FFPROBE
//
// ffmpeg's muxing makes the decode timestamps it writes increase, and raises a presentation
// timestamp lower than the decode timestamp it gave the packet: a stream copy of a Matroska file
// cut on an open GOP, whose demuxer gives no decode timestamp to its first packets, came out of
// framemd5 with two packets at the presentation timestamp 85 where ffprobe lists 83 and 42 (ffmpeg's
// master build of 2026-12, N-130592). ffprobe lists the timestamps as the demuxer gives them.
//
// # WHY ONE DELIMITER PER PACKET
//
// filter_units drops a packet it leaves empty, and a packet without an RPU would vanish from the
// stream, every RPU after it being given to the packet before; hevc_metadata inserts one access unit
// delimiter in every packet (it replaces those a stream holds already: one per packet in the
// output of dovi_tool inject-rpu, which adds its own), and their count is checked against the
// packets listed.
func PacketRPUs(ctx context.Context, config PacketRPUsConfig) (packets []PacketRPU, err error) {
	if config.Path == "" || config.TempDir == "" {
		return nil, errors.New("input path and temporary directory can not be empty")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// the timestamps
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts",
		"-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the presentation timestamps of the packets: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	type probed struct {
		list []byte
		err  error
	}
	probeDone := make(chan probed, 1)
	go func() {
		list, err := runCapture(runCtx, FFProbeBinary, probeArgs, config.RuntimeError)
		if err != nil {
			cancel()
		}
		probeDone <- probed{list, err}
	}()
	// the RPUs
	rawPath := filepath.Join(config.TempDir, "rpus.hevc")
	defer os.Remove(rawPath)
	args := []string{"-loglevel", "error", "-nostats", "-y", "-i", config.Path,
		"-map", "0:V:0", "-c:v", "copy", "-bsf:v", "hevc_metadata=aud=insert,filter_units=pass_types=35|62",
		"-f", "hevc", rawPath}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the Dolby Vision RPU of every packet: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	readErr := func() error {
		cmd := childprocess.CommandContext(runCtx, FFMPEGBinary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		}
		if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, err, stderr.String(), getPrintableCMDLine(FFMPEGBinary, args))
		}
		return nil
	}()
	if readErr != nil {
		cancel()
	}
	probe := <-probeDone
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case readErr != nil:
		return nil, readErr
	case probe.err != nil:
		return nil, probe.err
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read the RPUs ffmpeg wrote: %w", err)
	}
	return pairPacketRPUs(raw, probe.list)
}

// pairPacketRPUs gives each packet of ffprobe's list of presentation timestamps (list, "N/A" for a
// packet without one) its RPU from the raw stream of delimiters and RPUs (raw), in their order: see
// PacketRPUs.
func pairPacketRPUs(raw, list []byte) (packets []PacketRPU, err error) {
	var rpus [][]byte // one entry per delimiter
	for _, nal := range annexBNALUnits(raw) {
		if len(nal) < 2 {
			return nil, fmt.Errorf("a NAL unit of %d bytes", len(nal))
		}
		switch (nal[0] >> 1) & 0x3f {
		case 35: // access unit delimiter
			rpus = append(rpus, nil)
		case 62: // Dolby Vision RPU
			if len(rpus) == 0 {
				return nil, errors.New("an RPU before any access unit delimiter")
			}
			if rpus[len(rpus)-1] != nil {
				return nil, fmt.Errorf("packet %d holds two RPUs", len(rpus))
			}
			rpus[len(rpus)-1] = bytes.Clone(nal[2:])
		}
	}
	for line := range strings.SplitSeq(string(list), "\n") {
		// ffprobe 9.0.2 ends with a comma the line of a packet holding side data (every packet of
		// an MPEG-TS file), the side data list printing nothing; its master build of 2026-12 does not
		if line = strings.TrimRight(strings.TrimSpace(line), ","); line == "" {
			continue
		}
		packet := PacketRPU{}
		if line != "N/A" {
			if packet.PTS, err = strconv.ParseInt(line, 10, 64); err != nil {
				return nil, fmt.Errorf("packet %d: presentation timestamp %q: %w", len(packets)+1, line, err)
			}
			packet.HasPTS = true
		}
		packets = append(packets, packet)
	}
	if len(rpus) != len(packets) {
		return nil, fmt.Errorf("%s lists %d packets, %s read %d", FFProbeBinary, len(packets), FFMPEGBinary, len(rpus))
	}
	for i := range packets {
		packets[i].RPU = rpus[i]
	}
	return
}

// VideoPacket is a packet of a video stream as VideoPackets lists it.
type VideoPacket struct {
	// PTS and DTS are its timestamps in the time base of its stream, as ffprobe prints them ("N/A"
	// for none), and Keyframe whether its container flags it as one
	PTS, DTS string
	Keyframe bool
	// Size and MD5 are the size and the MD5 of the packet once the NAL units of the types removed
	// are taken out of it, as framemd5 gives them
	Size int
	MD5  string
}

// VideoPacketsConfig holds the configuration of VideoPackets.
type VideoPacketsConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0), HEVC
	Path string
	// RemoveTypes are the HEVC NAL unit types taken out of every packet before it is hashed,
	// filter_units's form ("32|33|34|35|62")
	RemoveTypes string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// VideoPackets lists the packets of the video of a file: the time base of the stream, then for
// every packet in decode order its timestamps and keyframe flag as ffprobe lists them, and its size
// and MD5 with the NAL units of the types RemoveTypes names taken out (ffmpeg, filter_units,
// framemd5), the two lists paired by their order. Two long runs, at ProcessPriority. Two files whose
// lists are equal hold the same pictures at the same times, but for what the types removed carry:
// the check of a stream into which only NAL units of those types were added. The timestamps are
// ffprobe's, framemd5's having gone through the fixes of ffmpeg's muxing (see PacketRPUs).
func VideoPackets(ctx context.Context, config VideoPacketsConfig) (timeBase string, packets []VideoPacket, err error) {
	if config.Path == "" {
		return "", nil, errors.New("input path can not be empty")
	}
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path,
		"-map", "0:V:0", "-c:v", "copy", "-bsf:v", "filter_units=remove_types=" + config.RemoveTypes,
		"-f", "framemd5", "pipe:1"}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the video packets: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	list, err := runCapture(ctx, FFMPEGBinary, args, config.RuntimeError)
	if err != nil {
		return
	}
	timeBase, entries, err := parseFrameMD5(list)
	if err != nil {
		return
	}
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts,dts,flags",
		"-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the timestamps and flags of the video packets: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	probed, err := runCapture(ctx, FFProbeBinary, probeArgs, config.RuntimeError)
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(probed), "\n") {
		// the comma ffprobe 9.0.2 ends a packet holding side data with (see pairPacketRPUs)
		if line = strings.TrimRight(strings.TrimSpace(line), ","); line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 3 {
			return "", nil, fmt.Errorf("unexpected packet line from %s: %q", FFProbeBinary, line)
		}
		packets = append(packets, VideoPacket{PTS: fields[0], DTS: fields[1], Keyframe: strings.Contains(fields[2], "K")})
	}
	if len(packets) != len(entries) {
		return "", nil, fmt.Errorf("%s lists %d packets in %s, %s %d", FFProbeBinary, len(packets), config.Path, FFMPEGBinary, len(entries))
	}
	for i, entry := range entries {
		packets[i].Size, packets[i].MD5 = entry.size, entry.md5
	}
	return
}

// frameMD5Entry is what is read of a line of a framemd5 list.
type frameMD5Entry struct {
	size int
	md5  string
}

// parseFrameMD5 reads a framemd5 list of one stream: the time base its header gives ("#tb 0:
// 1/1000"), and the size and MD5 of each of its lines ("0, dts, pts, duration, size, md5").
func parseFrameMD5(list []byte) (timeBase string, entries []frameMD5Entry, err error) {
	for line := range strings.SplitSeq(string(list), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, found := strings.CutPrefix(line, "#tb 0:"); found {
			timeBase = strings.TrimSpace(rest)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ",")
		if len(fields) != 6 {
			return "", nil, fmt.Errorf("unexpected framemd5 line: %q", line)
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		if fields[0] != "0" {
			return "", nil, fmt.Errorf("unexpected stream in framemd5 line: %q", line)
		}
		size, convErr := strconv.Atoi(fields[4])
		if convErr != nil {
			return "", nil, fmt.Errorf("unexpected size in framemd5 line %q: %w", line, convErr)
		}
		entries = append(entries, frameMD5Entry{size: size, md5: fields[5]})
	}
	if timeBase == "" {
		return "", nil, errors.New("no time base in the framemd5 list")
	}
	return
}
