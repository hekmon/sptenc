package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

// HDR10PlusMessage is an HDR10+ message of a packet (SMPTE ST 2094-40 in an ITU-T T.35 SEI
// message): see PacketMetadata.
type HDR10PlusMessage struct {
	// Payload is the payload of the SEI message, its emulation prevention bytes removed: the ITU-T
	// T.35 country code (0xB5), provider code (0x003C), provider oriented code (0x0001), application
	// identifier (4) and application version, then the metadata
	Payload []byte
	// Messages is how many SEI messages the NAL unit holding it holds, itself included
	Messages int
}

// Version is the application version of the message, the byte after its application identifier.
func (m HDR10PlusMessage) Version() int {
	return int(m.Payload[len(hdr10PlusT35Prefix)])
}

// hdr10PlusT35Prefix is how the payload of an HDR10+ message starts: the country code of the United
// States (0xB5), the provider code of Samsung (0x003C), the provider oriented code 1 and the
// application identifier 4 (SMPTE ST 2094-40 Annex B, what hdr10plus_tool and ffmpeg's HEVC decoder
// read as HDR10+). The application version follows.
var hdr10PlusT35Prefix = []byte{0xb5, 0x00, 0x3c, 0x00, 0x01, 0x04}

// IsHDR10PlusSEIHead reports whether the first bytes of an HEVC NAL unit (its two bytes of header
// first, emulation prevention bytes kept, as NALUnit.Head holds them) are those of a prefix SEI
// whose first message is an HDR10+ one, application version aside.
func IsHDR10PlusSEIHead(head []byte) bool {
	if len(head) < 2 || int(head[0]>>1)&0x3f != hevcNALUnitPrefixSEI {
		return false
	}
	rbsp := removeEmulationPrevention(head[2:])
	if len(rbsp) < 1 || rbsp[0] != 4 { // user_data_registered_itu_t_t35
		return false
	}
	pos := 1
	for pos < len(rbsp) && rbsp[pos] == 0xff { // the size, 0xFF bytes then the last one
		pos++
	}
	pos++
	return len(rbsp) >= pos+len(hdr10PlusT35Prefix) && bytes.Equal(rbsp[pos:pos+len(hdr10PlusT35Prefix)], hdr10PlusT35Prefix)
}

// The HEVC NAL unit types PacketMetadata reads.
const (
	hevcNALUnitAUD         = 35 // access unit delimiter
	hevcNALUnitPrefixSEI   = 39
	hevcNALUnitSuffixSEI   = 40
	hevcNALUnitDolbyVision = 62 // UNSPEC62, the Dolby Vision RPU
)

// PacketMetadata is the dynamic HDR metadata of one packet of an HEVC video stream, with the
// packet's presentation timestamp: see ReadPacketMetadata.
type PacketMetadata struct {
	// PTS is the presentation timestamp of the packet in the time base of its stream, valid when
	// HasPTS (see PacketRPU.PTS)
	PTS    int64
	HasPTS bool
	// RPU is its Dolby Vision RPU as PacketRPU.RPU holds it, nil when it holds none; RPUs counts
	// them, RPU being the first
	RPU  []byte
	RPUs int
	// HDR10Plus are its HDR10+ messages in prefix SEI NAL units, in their order, and
	// HDR10PlusSuffix counts those of its suffix SEI NAL units, which hdr10plus_tool does not read
	HDR10Plus       []HDR10PlusMessage
	HDR10PlusSuffix int
	// SEIProblem says why an SEI NAL unit of the packet could not be read, empty when every one
	// could
	SEIProblem string
}

// PacketMetadataConfig holds the configuration of ReadPacketMetadata.
type PacketMetadataConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0), HEVC
	Path string
	// Tee are given the stream ReadPacketMetadata reads as it reads it: the raw HEVC stream of every
	// packet, each starting with an access unit delimiter of its own, every NAL unit of the packet
	// after it. None makes ffmpeg write the NAL units ReadPacketMetadata reads alone.
	Tee []io.Writer
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// ReadPacketMetadata reads the dynamic HDR metadata of every packet of the video of a file, in
// decode order, with the packet's presentation timestamp: its Dolby Vision RPUs and its HDR10+
// messages. ffmpeg copies the stream into a pipe as a raw HEVC stream, each packet given an access
// unit delimiter of its own (hevc_metadata=aud=insert), which numbers the packets as PacketRPUs's
// does, while ffprobe lists the presentation timestamps of the packets, reading the whole file too,
// the two paired by their order. Two long runs, at ProcessPriority, run at once.
//
// What the pipe brings is given to every writer of config.Tee as it comes, before it is read here: a
// writer that fails a write is given nothing more, its error returned in teeErrs at its index, the
// others going on. A writer that blocks holds the others and the read: only the cancellation of ctx
// ends it, which the caller ties to what reads it. With no writer, ffmpeg keeps the NAL units read
// here alone (filter_units), a stream of a few bytes a packet.
//
// # WHY ONE READ
//
// The metadata of a film are read before its search, from a source that can be tens of GB on a
// network share: one read gives the RPUs, the HDR10+ messages, and the stream hdr10plus_tool
// extracts its metadata from.
//
// # WHY THE MESSAGES ARE COUNTED HERE
//
// hdr10plus_tool gives a frame without HDR10+ the metadata of another, and writes one entry a frame
// whatever the stream holds: a stream whose packets do not each carry one message can not be told
// from its output. The prefix SEI messages are read here, their payloads with the emulation
// prevention bytes removed (the size of an SEI message counts the bytes without them), every
// message counted and not every NAL unit (an SEI NAL unit may hold several messages, of which
// hdr10plus_tool reads the first HDR10+ one), the suffix ones counted apart.
//
// # WHY THE PACKETS BEFORE THE FIRST KEYFRAME ARE COPIED
//
// A stream copy drops the packets before the first keyframe unless told to copy them (-copyinkf),
// where ffprobe lists every packet: a libx265 stream of 96 frames with its HDR10+ and RPUs, its
// first 5 packets dropped (noise=drop=lt(n\,5)), lists 91 packets, of which ffmpeg copied 73
// without -copyinkf and 91 with it, and the pairing failed on the count (ffmpeg's master build of
// 2026-12, N-130592), dropping the source's Dolby Vision and HDR10+. Those packets decode to no
// frame (the decoder starts at the keyframe, 73 frames there): their metadata are read, and left
// out once the frames are counted (see the callers' shownPackets), as those of the leading
// pictures of an open GOP are. hdr10plus_tool, given the same stream (Tee) after the parameter
// sets of the first keyframe (HEVCParameterSets), gives them their entries, one per packet.
//
// That holds of packets coded with the parameter sets the file declares (its decoder
// configuration record, or those of its first keyframe). A packet coded with others, a stream
// joined from two encodes cut before the second one's first keyframe, is one hevc_metadata can not
// parse: it prints "Failed to read access unit from packet" and drops it, ffmpeg ending with status
// 0, and the count fails as it did without -copyinkf (62 packets listed, 51 read, 11 dropped, on
// two libx265 streams of other SAO, weighted prediction and picture order count settings joined by
// mkvmerge, which declared the second one's parameter sets, cut 30 packets in).
func ReadPacketMetadata(ctx context.Context, config PacketMetadataConfig) (packets []PacketMetadata, teeErrs []error, err error) {
	if config.Path == "" {
		return nil, nil, errors.New("input path can not be empty")
	}
	// the first failure of the two runs stops the other and is the one returned: the other then
	// fails for having been stopped
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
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
			cancel(err)
		}
		probeDone <- probed{list, err}
	}()
	// the stream
	filters := "hevc_metadata=aud=insert"
	if len(config.Tee) == 0 {
		filters += fmt.Sprintf(",filter_units=pass_types=%d|%d|%d|%d", hevcNALUnitAUD, hevcNALUnitPrefixSEI, hevcNALUnitSuffixSEI, hevcNALUnitDolbyVision)
	}
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path,
		"-map", "0:V:0", "-c:v", "copy", "-copyinkf", "-bsf:v", filters, "-f", "hevc", "pipe:1"}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the dynamic HDR metadata of every packet: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	reader := &packetMetadataReader{}
	teeErrs = make([]error, len(config.Tee))
	readErr := func() error {
		// killed by a read error alone, the probe left running until the error found is known
		ffmpegCtx, kill := context.WithCancel(runCtx)
		defer kill()
		cmd := childprocess.CommandContext(ffmpegCtx, FFMPEGBinary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("error creating the output pipe of %s: %w", FFMPEGBinary, err)
		}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		}
		if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
			config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
		}
		readErr := teeAndRead(pipe, config.Tee, teeErrs, reader)
		if readErr != nil {
			kill()
		}
		waitErr := cmd.Wait()
		switch {
		case readErr != nil && (waitErr == nil || endedByKill(cmd.ProcessState)):
			// ffmpeg ended by the kill the read error asked for: that error says why (see endedByKill)
			return readErr
		case waitErr != nil:
			return fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, waitErr, stderr.String(), getPrintableCMDLine(FFMPEGBinary, args))
		}
		return nil
	}()
	if readErr != nil {
		cancel(readErr)
	}
	probe := <-probeDone
	switch {
	case ctx.Err() != nil:
		return nil, teeErrs, ctx.Err()
	case readErr != nil || probe.err != nil:
		return nil, teeErrs, context.Cause(runCtx)
	}
	packets, err = reader.pair(probe.list)
	return packets, teeErrs, err
}

// FirstPacketMetadata reads the dynamic HDR metadata of the packet of the first keyframe of the
// video of a file (path, its first video stream that is not a cover, V:0, HEVC), as
// ReadPacketMetadata reads every packet's, without its presentation timestamp: ffmpeg copies that
// packet alone into a pipe, kept to the NAL units read here, the stream copy dropping the packets
// before it (no -copyinkf). One short run, at ProcessPriority.
//
// # WHY THE PACKET OF THE FIRST KEYFRAME
//
// ffmpeg's HEVC decoder gives a frame the HDR10+ of its prefix SEI NAL units alone: a source
// carrying its HDR10+ in suffix SEI NAL units alone shows none in the side data of its first frame,
// where a source is told to carry HDR10+ (see ReadHDRSideData), and that frame's packet's NAL units
// tell it. The frame is the first keyframe's (FirstFrameSideData, WHY A KEYFRAME): a stream cut
// between two keyframes starts with packets that decode to no frame, and the packet read is the one
// of the frame whose side data showed no HDR10+, not one of those (ReadPacketMetadata copies them,
// see WHY THE PACKETS BEFORE THE FIRST KEYFRAME ARE COPIED).
func FirstPacketMetadata(ctx context.Context, path string, runtimeError func(err error)) (packet PacketMetadata, err error) {
	if path == "" {
		return packet, errors.New("input path can not be empty")
	}
	args := []string{"-loglevel", "error", "-nostats", "-i", path, "-map", "0:V:0", "-frames:v", "1", "-c:v", "copy",
		"-bsf:v", fmt.Sprintf("hevc_metadata=aud=insert,filter_units=pass_types=%d|%d|%d|%d",
			hevcNALUnitAUD, hevcNALUnitPrefixSEI, hevcNALUnitSuffixSEI, hevcNALUnitDolbyVision),
		"-f", "hevc", "pipe:1"}
	stream, err := runCapture(ctx, FFMPEGBinary, args, runtimeError)
	if err != nil {
		return packet, err
	}
	reader := &packetMetadataReader{}
	if err = reader.write(stream); err == nil {
		err = reader.end()
	}
	switch {
	case err != nil:
		return packet, fmt.Errorf("the first packet %s wrote: %w", FFMPEGBinary, err)
	case len(reader.packets) != 1:
		return packet, fmt.Errorf("%s wrote %d packets where the first one was asked for", FFMPEGBinary, len(reader.packets))
	}
	return reader.packets[0], nil
}

// The HEVC NAL unit types of the parameter sets.
const (
	hevcNALUnitVPS = 32
	hevcNALUnitSPS = 33
	hevcNALUnitPPS = 34
)

// HEVCParameterSetsConfig holds the configuration of HEVCParameterSets.
type HEVCParameterSetsConfig struct {
	// Path is the file read, its first video stream that is not a cover (V:0), HEVC
	Path string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// HEVCParameterSets gives the parameter sets of the first keyframe of the video of a file as a raw
// HEVC stream: its VPS, SPS and PPS NAL units, each after a start code, those of the file's decoder
// configuration record (Matroska, MP4), which hevc_mp4toannexb writes before the first keyframe,
// or those the stream holds before it (MPEG-TS). ffmpeg copies the first keyframe alone, the
// packets before it dropped, kept to those NAL units. One short run, at ProcessPriority. A stream
// whose first keyframe has none is refused.
//
// # WHY
//
// A raw stream holds its parameter sets before its keyframes, and the packets before the first
// keyframe of a stream cut there come before any (see ReadPacketMetadata, WHY THE PACKETS BEFORE
// THE FIRST KEYFRAME ARE COPIED): hdr10plus_tool, which parses the slices of every access unit,
// refused such a stream ("Error: Invalid PPS index", exit status 1, hdr10plus_tool 1.7.2), and
// given these parameter sets first gave one entry per packet, those packets included, where they
// were coded with these sets. On a stream starting on a keyframe its output was the same, byte for
// byte, with and without them: hevc_mp4toannexb writes the same sets again before that keyframe.
func HEVCParameterSets(ctx context.Context, config HEVCParameterSetsConfig) (sets []byte, err error) {
	if config.Path == "" {
		return nil, errors.New("input path can not be empty")
	}
	args := []string{"-loglevel", "error", "-nostats", "-i", config.Path, "-map", "0:V:0", "-frames:v", "1", "-c:v", "copy",
		"-bsf:v", fmt.Sprintf("hevc_mp4toannexb,filter_units=pass_types=%d|%d|%d", hevcNALUnitVPS, hevcNALUnitSPS, hevcNALUnitPPS),
		"-f", "hevc", "pipe:1"}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the parameter sets of the first keyframe: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	if sets, err = runCapture(ctx, FFMPEGBinary, args, config.RuntimeError); err != nil {
		return nil, err
	}
	found := map[int]bool{}
	for _, nal := range annexBNALUnits(sets) {
		if len(nal) < 2 {
			return nil, fmt.Errorf("a NAL unit of %d bytes in the parameter sets %s wrote", len(nal), FFMPEGBinary)
		}
		found[int(nal[0]>>1)&0x3f] = true
	}
	for _, nalType := range []int{hevcNALUnitVPS, hevcNALUnitSPS, hevcNALUnitPPS} {
		if !found[nalType] {
			return nil, fmt.Errorf("the first keyframe of %s has no NAL unit of type %d (VPS 32, SPS 33, PPS 34)", config.Path, nalType)
		}
	}
	return sets, nil
}

// teeAndRead reads r to its end, giving what it reads to every writer of tee that has not failed
// (its first error recorded in errs, at its index) then to read.
func teeAndRead(r io.Reader, tee []io.Writer, errs []error, read *packetMetadataReader) error {
	buf := make([]byte, 1<<20)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			for i, w := range tee {
				if errs[i] != nil {
					continue
				}
				if _, werr := w.Write(buf[:n]); werr != nil {
					errs[i] = werr
				}
			}
			if perr := read.write(buf[:n]); perr != nil {
				return perr
			}
		}
		if err == io.EOF {
			return read.end()
		}
		if err != nil {
			return fmt.Errorf("failed to read the stream of %s: %w", FFMPEGBinary, err)
		}
	}
}

// maxKeptNALUnit bounds the size of a NAL unit packetMetadataReader keeps whole (a delimiter, an SEI,
// an RPU): an RPU takes a few hundred bytes.
const maxKeptNALUnit = 16 << 20

// packetMetadataReader reads a raw HEVC stream as it comes, cut into its NAL units at the start codes
// (00 00 01), the units of the types it reads kept whole, the others dropped as they come.
type packetMetadataReader struct {
	// pending holds the bytes of the current NAL unit not yet dropped, from right after its start
	// code (inUnit), or the bytes before the first start code
	pending []byte
	inUnit  bool
	// skip tells the current NAL unit is not read, its bytes dropped but the last two (a start code
	// may start in them)
	skip bool
	// scanned is how many bytes of pending are known to start no start code
	scanned int
	packets []PacketMetadata
}

// write reads the next bytes of the stream.
func (r *packetMetadataReader) write(p []byte) error {
	r.pending = append(r.pending, p...)
	for {
		if r.inUnit && !r.skip && len(r.pending) > 0 && r.scanned == 0 {
			switch int(r.pending[0]>>1) & 0x3f {
			case hevcNALUnitAUD, hevcNALUnitPrefixSEI, hevcNALUnitSuffixSEI, hevcNALUnitDolbyVision:
			default:
				r.skip = true
			}
		}
		i := bytes.Index(r.pending[r.scanned:], []byte{0, 0, 1})
		if i < 0 {
			break
		}
		i += r.scanned
		if r.inUnit && !r.skip {
			if err := r.unit(bytes.TrimRight(r.pending[:i], "\x00")); err != nil {
				return err
			}
		}
		r.pending, r.inUnit, r.skip, r.scanned = r.pending[i+3:], true, false, 0
	}
	keep := 2 // a start code may start in the last two bytes
	r.scanned = max(0, len(r.pending)-keep)
	if !r.inUnit || r.skip {
		if drop := len(r.pending) - keep; drop > 0 {
			r.pending = append(r.pending[:0], r.pending[drop:]...)
			r.scanned = 0
		}
	} else if len(r.pending) > maxKeptNALUnit {
		return fmt.Errorf("a NAL unit of type %d longer than %d bytes", int(r.pending[0]>>1)&0x3f, maxKeptNALUnit)
	}
	return nil
}

// end reads the last NAL unit of the stream.
func (r *packetMetadataReader) end() error {
	if r.inUnit && !r.skip && len(r.pending) > 0 {
		if err := r.unit(bytes.TrimRight(r.pending, "\x00")); err != nil {
			return err
		}
	}
	r.pending, r.inUnit = nil, false
	return nil
}

// unit reads a NAL unit, its two bytes of header first.
func (r *packetMetadataReader) unit(nal []byte) error {
	if len(nal) < 2 {
		return fmt.Errorf("a NAL unit of %d bytes", len(nal))
	}
	nalType := int(nal[0]>>1) & 0x3f
	if nalType == hevcNALUnitAUD {
		r.packets = append(r.packets, PacketMetadata{})
		return nil
	}
	if len(r.packets) == 0 {
		if nalType == hevcNALUnitDolbyVision {
			return errors.New("an RPU before any access unit delimiter")
		}
		return fmt.Errorf("an SEI NAL unit (type %d) before any access unit delimiter", nalType)
	}
	packet := &r.packets[len(r.packets)-1]
	switch nalType {
	case hevcNALUnitDolbyVision:
		if packet.RPUs == 0 {
			packet.RPU = bytes.Clone(nal[2:])
		}
		packet.RPUs++
	case hevcNALUnitPrefixSEI, hevcNALUnitSuffixSEI:
		messages, err := seiMessages(removeEmulationPrevention(nal[2:]))
		if err != nil {
			if packet.SEIProblem == "" {
				packet.SEIProblem = err.Error()
			}
			return nil
		}
		for _, m := range messages {
			if m.payloadType != 4 || !bytes.HasPrefix(m.payload, hdr10PlusT35Prefix) || len(m.payload) <= len(hdr10PlusT35Prefix) {
				continue
			}
			if nalType == hevcNALUnitSuffixSEI {
				packet.HDR10PlusSuffix++
				continue
			}
			packet.HDR10Plus = append(packet.HDR10Plus, HDR10PlusMessage{Payload: bytes.Clone(m.payload), Messages: len(messages)})
		}
	}
	return nil
}

// pair gives the packets read, in their order, the presentation timestamps of ffprobe's list (-show_entries
// packet=pts -of csv=p=0, one a line, "N/A" for a packet without one).
func (r *packetMetadataReader) pair(list []byte) (packets []PacketMetadata, err error) {
	timestamps, err := parsePacketPTSList(list)
	if err != nil {
		return nil, err
	}
	if len(timestamps) != len(r.packets) {
		return nil, fmt.Errorf("%s lists %d packets, %s read %d", FFProbeBinary, len(timestamps), FFMPEGBinary, len(r.packets))
	}
	for i := range timestamps {
		r.packets[i].PTS, r.packets[i].HasPTS = timestamps[i].PTS, timestamps[i].HasPTS
	}
	return r.packets, nil
}

// seiMessage is an SEI message: its payload type and its payload.
type seiMessage struct {
	payloadType int
	payload     []byte
}

// seiMessages cuts the raw byte sequence of an SEI NAL unit (its emulation prevention bytes removed,
// without its header) into its messages, up to its trailing bits.
func seiMessages(rbsp []byte) (messages []seiMessage, err error) {
	pos := 0
	value := func() (int, error) { // payloadType or payloadSize: 0xFF bytes, then the last one
		v := 0
		for pos < len(rbsp) && rbsp[pos] == 0xFF {
			v += 255
			pos++
		}
		if pos >= len(rbsp) {
			return 0, errors.New("an SEI message cut short")
		}
		v += int(rbsp[pos])
		pos++
		return v, nil
	}
	for pos < len(rbsp) && !(pos == len(rbsp)-1 && rbsp[pos] == 0x80) { // up to the rbsp trailing bits
		payloadType, err := value()
		if err != nil {
			return nil, err
		}
		size, err := value()
		if err != nil {
			return nil, err
		}
		if pos+size > len(rbsp) {
			return nil, fmt.Errorf("an SEI message of type %d and %d bytes, %d left", payloadType, size, len(rbsp)-pos)
		}
		messages = append(messages, seiMessage{payloadType, rbsp[pos : pos+size]})
		pos += size
	}
	return messages, nil
}

// packetPTS is the presentation timestamp of a packet as ffprobe lists it, HasPTS false for "N/A".
type packetPTS struct {
	PTS    int64
	HasPTS bool
}

// parsePacketPTSList reads ffprobe's list of the presentation timestamps of the packets of a stream
// (-show_entries packet=pts -of csv=p=0), one a line, "N/A" for a packet without one.
func parsePacketPTSList(list []byte) (packets []packetPTS, err error) {
	for line := range strings.SplitSeq(string(list), "\n") {
		// ffprobe 9.0.2 ends with a comma the line of a packet holding side data (see pairPacketRPUs)
		if line = strings.TrimRight(strings.TrimSpace(line), ","); line == "" {
			continue
		}
		var packet packetPTS
		if line != "N/A" {
			if packet.PTS, err = strconv.ParseInt(line, 10, 64); err != nil {
				return nil, fmt.Errorf("packet %d: presentation timestamp %q: %w", len(packets)+1, line, err)
			}
			packet.HasPTS = true
		}
		packets = append(packets, packet)
	}
	return
}
