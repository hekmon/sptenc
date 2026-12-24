package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// The side data types the HDR metadata of a stream or a frame comes in, as ffprobe names them
// (side_data_type): the same names in ffmpeg 9.0.2 and in its master build of 2026-12
// (N-130592), read in the reports of both.
const (
	// SideDataMasteringDisplay is the mastering display colour volume (SMPTE ST 2086).
	SideDataMasteringDisplay = "Mastering display metadata"
	// SideDataLightLevel is the content light level (MaxCLL and MaxFALL).
	SideDataLightLevel = "Content light level metadata"
	// SideDataDOVIRecord is the Dolby Vision configuration record of a stream.
	SideDataDOVIRecord = "DOVI configuration record"
	// SideDataDOVIRPU is the Dolby Vision RPU of a frame, as its bytes.
	SideDataDOVIRPU = "Dolby Vision RPU Data"
	// SideDataDOVIMetadata is the Dolby Vision RPU of a frame, as ffmpeg parsed it.
	SideDataDOVIMetadata = "Dolby Vision Metadata"
	// SideDataHDR10PlusFrame and SideDataHDR10PlusPacket are the HDR10+ dynamic metadata (SMPTE
	// ST 2094-40), the two names both builds hold (read in the strings of their ffprobe binaries):
	// which of them a frame shows and which a stream or a packet shows is not verified, no file
	// carrying HDR10+ having been probed.
	SideDataHDR10PlusFrame  = "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"
	SideDataHDR10PlusPacket = "HDR10+ Dynamic Metadata (SMPTE 2094-40)"
)

// HDRSideData is what a side data list declares of HDR beyond the transfer of its stream: the
// static metadata (mastering display, light level) and the dynamic metadata sptenc recognises
// (Dolby Vision, HDR10+). See ReadHDRSideData, and StreamThenFrame for a file's.
type HDRSideData struct {
	// MasteringDisplay is nil when the list holds none.
	MasteringDisplay *MasteringDisplay
	// LightLevel is nil when the list holds none; a light level of 0 and 0 is kept as it is read
	// (see LightLevel.None).
	LightLevel *LightLevel
	// DolbyVision is the Dolby Vision configuration record, held by the side data of a stream; nil
	// when the list holds none.
	DolbyVision *DolbyVisionRecord
	// DolbyVisionRPU is true when the list holds a Dolby Vision RPU, held by the side data of a
	// frame (SideDataDOVIRPU or SideDataDOVIMetadata).
	DolbyVisionRPU bool
	// HDR10Plus is true when the list holds HDR10+ dynamic metadata, under either of its names.
	HDR10Plus bool
}

// MasteringDisplay is a mastering display colour volume (SMPTE ST 2086): the chromaticities of the
// primaries and of the white point (CIE 1931 x and y) and the luminances, in cd/m², each exact as
// ffprobe prints it. A declaration may hold the chromaticities, the luminances, both or neither.
type MasteringDisplay struct {
	HasPrimaries                 bool
	Red, Green, Blue, WhitePoint Chromaticity
	HasLuminance                 bool
	MinLuminance, MaxLuminance   *big.Rat
}

// Chromaticity is a CIE 1931 x, y pair.
type Chromaticity struct {
	X, Y *big.Rat
}

// LightLevel is a content light level: the maximum content light level (MaxCLL) and the maximum
// frame-average light level (MaxFALL), in cd/m².
type LightLevel struct {
	MaxContent, MaxAverage int
}

// DolbyVisionRecord is a Dolby Vision configuration record.
type DolbyVisionRecord struct {
	VersionMajor, VersionMinor int
	Profile, Level             int
	RPUPresent                 bool
	ELPresent                  bool
	BLPresent                  bool
	// BLCompatibilityID tells what the base layer is: 0 none (profile 5, IPT-PQ-c2), 1 HDR10, 2
	// SDR, 4 HLG, 6 an HDR10 Blu-ray base layer.
	BLCompatibilityID int
}

// ReadHDRSideData reads the HDR side data of a list, a stream's (FFProbeBinaryStream.SideDataList)
// or a frame's (FFProbeFrame.SideDataList). It fails on an entry of an HDR kind it can not read: a
// key of the kind printed as another JSON type than ffprobe prints it, a chromaticity or a
// luminance that is not a rational, a group of them half given, a light level or a Dolby Vision
// configuration record missing a field. The other entries are ignored.
func ReadHDRSideData(list []FFProbeBinaryDataType) (data HDRSideData, err error) {
	for _, entry := range list {
		if entry.kindError != nil {
			return HDRSideData{}, fmt.Errorf("%s: %w", entry.SideDataType, entry.kindError)
		}
		switch entry.SideDataType {
		case SideDataMasteringDisplay:
			if data.MasteringDisplay, err = entry.MasteringDisplay.read(); err != nil {
				return HDRSideData{}, fmt.Errorf("%s: %w", entry.SideDataType, err)
			}
		case SideDataLightLevel:
			if entry.LightLevel.MaxContent == nil || entry.LightLevel.MaxAverage == nil {
				return HDRSideData{}, fmt.Errorf("%s: max_content and max_average must both be given", entry.SideDataType)
			}
			data.LightLevel = &LightLevel{MaxContent: *entry.LightLevel.MaxContent, MaxAverage: *entry.LightLevel.MaxAverage}
		case SideDataDOVIRecord:
			if data.DolbyVision, err = entry.DOVIRecord.read(); err != nil {
				return HDRSideData{}, fmt.Errorf("%s: %w", entry.SideDataType, err)
			}
		case SideDataDOVIRPU, SideDataDOVIMetadata:
			data.DolbyVisionRPU = true
		case SideDataHDR10PlusFrame, SideDataHDR10PlusPacket:
			data.HDR10Plus = true
		}
	}
	return
}

// read turns the strings of a mastering display entry into rationals.
func (md FFProbeMasteringDisplay) read() (*MasteringDisplay, error) {
	var display MasteringDisplay
	primaries := []struct {
		name string
		text string
		to   **big.Rat
	}{
		{"red_x", md.RedX, &display.Red.X}, {"red_y", md.RedY, &display.Red.Y},
		{"green_x", md.GreenX, &display.Green.X}, {"green_y", md.GreenY, &display.Green.Y},
		{"blue_x", md.BlueX, &display.Blue.X}, {"blue_y", md.BlueY, &display.Blue.Y},
		{"white_point_x", md.WhitePointX, &display.WhitePoint.X}, {"white_point_y", md.WhitePointY, &display.WhitePoint.Y},
	}
	luminances := []struct {
		name string
		text string
		to   **big.Rat
	}{
		{"min_luminance", md.MinLuminance, &display.MinLuminance}, {"max_luminance", md.MaxLuminance, &display.MaxLuminance},
	}
	for _, group := range []struct {
		has    *bool
		values []struct {
			name string
			text string
			to   **big.Rat
		}
	}{{&display.HasPrimaries, primaries}, {&display.HasLuminance, luminances}} {
		var given, missing []string
		for _, value := range group.values {
			if value.text == "" {
				missing = append(missing, value.name)
				continue
			}
			given = append(given, value.name)
			rat, ok := new(big.Rat).SetString(value.text)
			if !ok {
				return nil, fmt.Errorf("%s is %q, not a rational", value.name, value.text)
			}
			*value.to = rat
		}
		if len(given) > 0 && len(missing) > 0 {
			return nil, fmt.Errorf("%s given without %s", strings.Join(given, ", "), strings.Join(missing, ", "))
		}
		*group.has = len(given) > 0
	}
	return &display, nil
}

// read checks a Dolby Vision configuration record entry holds every field of the record.
func (record FFProbeDOVIRecord) read() (*DolbyVisionRecord, error) {
	var missing []string
	value := func(name string, field *int) int {
		if field == nil {
			missing = append(missing, name)
			return 0
		}
		return *field
	}
	dv := DolbyVisionRecord{
		VersionMajor:      value("dv_version_major", record.VersionMajor),
		VersionMinor:      value("dv_version_minor", record.VersionMinor),
		Profile:           value("dv_profile", record.Profile),
		Level:             value("dv_level", record.Level),
		RPUPresent:        value("rpu_present_flag", record.RPUPresent) != 0,
		ELPresent:         value("el_present_flag", record.ELPresent) != 0,
		BLPresent:         value("bl_present_flag", record.BLPresent) != 0,
		BLCompatibilityID: value("dv_bl_signal_compatibility_id", record.BLCompatibilityID),
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no %s", strings.Join(missing, ", "))
	}
	return &dv, nil
}

// StreamThenFrame gives the HDR side data of a file from the side data of its stream and of its
// first frame, kind by kind: the mastering display and the light level each from the stream when
// the stream holds it, else from the frame; the Dolby Vision configuration record from the stream
// (a frame holds none); the RPU and HDR10+ wherever either holds them. A light level of 0 and 0 in
// the stream counts as none there (see LightLevel.None).
//
// # WHY KIND BY KIND
//
// A file holds its HDR metadata in its container, in its bitstream, or in both, and not every kind
// in the same place: a Dolby Vision profile 7 UHD Blu-ray remux holds its configuration record (and
// its enhancement layer's configuration) in the side data of its stream, and its mastering display
// and light level on its first frame only; an HDR10 UHD Blu-ray remux holds both on its first frame
// only. Taking the first frame's list whole as soon as the stream holds anything would lose the
// mastering display and the light level of such a file.
func StreamThenFrame(stream, frame HDRSideData) HDRSideData {
	file := stream
	if file.MasteringDisplay == nil {
		file.MasteringDisplay = frame.MasteringDisplay
	}
	if file.LightLevel.None() {
		file.LightLevel = frame.LightLevel
	}
	file.DolbyVisionRPU = stream.DolbyVisionRPU || frame.DolbyVisionRPU
	file.HDR10Plus = stream.HDR10Plus || frame.HDR10Plus
	return file
}

// None reports whether the light level declares nothing: none given, or 0 and 0, which encoders
// and muxers write for a light level they were not given: libx265 given a mastering display alone
// writes a light level SEI of 0 and 0, and an FFV1 Matroska file made from its encode holds a
// MaxCLL and a MaxFALL of 0, which ffprobe leaves out of the stream's side data (ffmpeg's master
// build of 2026-12, N-130592).
func (ll *LightLevel) None() bool {
	return ll == nil || (ll.MaxContent == 0 && ll.MaxAverage == 0)
}

// Equal reports whether two light levels declare the same, a light level of 0 and 0 being none.
func (ll *LightLevel) Equal(other *LightLevel) bool {
	if ll.None() || other.None() {
		return ll.None() && other.None()
	}
	return *ll == *other
}

// String gives the light level as "MaxCLL 1000, MaxFALL 400 cd/m²", "none" when it is nil.
func (ll *LightLevel) String() string {
	if ll == nil {
		return "none"
	}
	return fmt.Sprintf("MaxCLL %d, MaxFALL %d cd/m²", ll.MaxContent, ll.MaxAverage)
}

// The precision mastering display values are compared to, see MasteringDisplay.Equal.
var (
	masteringChromaticityUnit = big.NewRat(1, 50000)
	masteringMinLuminanceUnit = big.NewRat(1, 10000)
	masteringMaxLuminanceUnit = big.NewRat(1, 256)
)

// Equal reports whether two mastering displays declare the same, each value within the precision
// of the coarsest form an output of sptenc carries it in: a chromaticity within 1/50000 and a
// minimum luminance within 1/10000 cd/m², the units of the HEVC SEI (SMPTE ST 2086), and a maximum
// luminance within 1/256 cd/m², the unit of the AV1 metadata OBU. A nil display equals a nil one
// only; the chromaticities, and the luminances, must be declared by both or by neither.
//
// # WHY NOT EXACT
//
// The same declaration reads as different rationals depending on where it is stored, each form
// rounding it to its own precision:
//   - An HEVC SEI holds 34000/50000 where ffmpeg's own side data, and a Matroska file it writes,
//     read 17/25 (libx265 given master-display R(34000,16000), and an FFV1 clip given the same
//     values as an input option).
//   - The AV1 metadata OBU rounds the chromaticities to 1/65536, the minimum luminance to 1/16384
//     and the maximum to 1/256: libsvtav1 given 17/25 wrote 44564/65536, and a minimum of 1/200
//     82/16384 (ffmpeg 9.0.2 and its master build of 2026-12, N-130592).
//   - A Matroska file whose colour was written by mkvpropedit holds 32-bit floats: 0.68 read back
//     as 11408507/16777216 (both builds), and libx265 given such a file's frames wrote 34000/50000
//     in its SEI (the master build).
//
// Compared exactly, every one of those would differ from its source. Each form rounds to the
// nearest value it holds, so the same declaration in two forms differs by half a unit of each at
// most, under one unit of the coarser: 0.5/50000 + 0.5/65536 for a chromaticity, 0.5/10000 +
// 0.5/16384 for a minimum luminance, 0.5/256 + 0.5/10000 for a maximum. Two chromaticities, or two
// minimum luminances, one SEI unit apart differ by that unit, and compare different.
//
// # EDGE CASES
//
//   - Two maximum luminances less than 1/256 cd/m² apart compare equal: the AV1 metadata OBU can
//     not tell them apart either (libsvtav1 given 4000.0001 cd/m² wrote 1024000/256, 4000).
//   - A form rounding by truncation rather than to the nearest value could put the same
//     declaration a whole unit apart: none was seen (libsvtav1 rounded 0.32 × 65536 = 20971.52 to
//     20972, 0.69 × 65536 = 45219.84 to 45220).
func (md *MasteringDisplay) Equal(other *MasteringDisplay) bool {
	if md == nil || other == nil {
		return md == nil && other == nil
	}
	if md.HasPrimaries != other.HasPrimaries || md.HasLuminance != other.HasLuminance {
		return false
	}
	within := func(a, b, unit *big.Rat) bool {
		difference := new(big.Rat).Sub(a, b)
		return difference.Abs(difference).Cmp(unit) < 0
	}
	if md.HasPrimaries {
		for _, pair := range [][2]Chromaticity{{md.Red, other.Red}, {md.Green, other.Green}, {md.Blue, other.Blue}, {md.WhitePoint, other.WhitePoint}} {
			if !within(pair[0].X, pair[1].X, masteringChromaticityUnit) || !within(pair[0].Y, pair[1].Y, masteringChromaticityUnit) {
				return false
			}
		}
	}
	if md.HasLuminance {
		if !within(md.MinLuminance, other.MinLuminance, masteringMinLuminanceUnit) ||
			!within(md.MaxLuminance, other.MaxLuminance, masteringMaxLuminanceUnit) {
			return false
		}
	}
	return true
}

// String gives the mastering display as "R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329)
// L(1000,0.005)", each value to 5 decimals at most (chromaticities) or 4 (luminances, maximum then
// minimum), "none" when it is nil.
func (md *MasteringDisplay) String() string {
	if md == nil {
		return "none"
	}
	decimals := func(value *big.Rat, digits int) string {
		text := value.FloatString(digits)
		if strings.Contains(text, ".") {
			text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		}
		return text
	}
	var parts []string
	if md.HasPrimaries {
		for _, primary := range []struct {
			name  string
			value Chromaticity
		}{{"R", md.Red}, {"G", md.Green}, {"B", md.Blue}, {"WP", md.WhitePoint}} {
			parts = append(parts, fmt.Sprintf("%s(%s,%s)", primary.name, decimals(primary.value.X, 5), decimals(primary.value.Y, 5)))
		}
	}
	if md.HasLuminance {
		parts = append(parts, fmt.Sprintf("L(%s,%s)", decimals(md.MaxLuminance, 4), decimals(md.MinLuminance, 4)))
	}
	if len(parts) == 0 {
		return "no value"
	}
	return strings.Join(parts, " ")
}

// FFProbeFrame is a frame of an ffprobe report: what FirstFrameSideData and BitstreamSideData read
// of it.
type FFProbeFrame struct {
	StreamIndex    int                     `json:"stream_index"`
	ColorRange     string                  `json:"color_range,omitempty"`
	ColorSpace     string                  `json:"color_space,omitempty"`
	ColorPrimaries string                  `json:"color_primaries,omitempty"`
	ColorTransfer  string                  `json:"color_transfer,omitempty"`
	SideDataList   []FFProbeBinaryDataType `json:"side_data_list,omitempty"`
}

// FirstFrameSideDataConfig holds the configuration for FirstFrameSideData.
type FirstFrameSideDataConfig struct {
	// Input
	Path string
	// Reporting
	Debug func(msg string)
}

// FirstFrameSideData decodes the first packet of the video of a file, its first video stream that
// is not a cover (V:0, the stream every command reads, see FFProbeStats.VideoTrackSkippingCovers),
// and returns the frame it gives: its colours and its side data. It fails when that packet gives no
// frame, a file without such a video stream included. It took a tenth of a second at most on two
// UHD Blu-ray remuxes.
//
// # WHY A FRAME
//
// The side data of a stream are the container's: a file holding its HDR metadata in its bitstream
// alone, as libx265's encodes and an HDR10 UHD Blu-ray remux hold their mastering display and light
// level, declares none there, and
// a decoded frame carries what the bitstream holds. A decoded frame also carries what the container
// holds, in Matroska: to read the bitstream alone, see BitstreamSideData.
//
// # EDGE CASES
//
//   - ffprobe counts the packets of the stream it is told to read (-select_streams), whatever the
//     other streams hold before it: a file whose audio starts 0.3 s before its video gave its
//     video's first frame.
//   - A stream whose first packet decodes to nothing alone (a file cut inside a group of pictures)
//     gives no frame, and fails.
func FirstFrameSideData(ctx context.Context, config FirstFrameSideDataConfig) (frame FFProbeFrame, err error) {
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	args := []string{"-loglevel", "error", "-print_format", "json",
		"-select_streams", "V:0", // the video every command reads: the first video stream that is not a cover
		"-read_intervals", "%+#1", // its first packet, flushed out of the decoder
		"-show_entries", "frame=stream_index,color_range,color_space,color_primaries,color_transfer:frame_side_data",
		config.Path,
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read the first frame's side data: %s", getPrintableCMDLine(FFProbeBinary, args)))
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
	var report struct {
		Frames []FFProbeFrame `json:"frames"`
	}
	if err = json.Unmarshal(stdout.Bytes(), &report); err != nil {
		err = fmt.Errorf("error parsing %s output: %w", FFProbeBinary, err)
		return
	}
	if len(report.Frames) == 0 {
		err = fmt.Errorf("the first packet of the video of %s gave no frame", config.Path)
		return
	}
	return report.Frames[0], nil
}

// BitstreamSideDataConfig holds the configuration for BitstreamSideData.
type BitstreamSideDataConfig struct {
	// Input
	Path string
	// Codec is the codec of the video of the file (FFProbeBinaryStream.CodecName): HEVC and AV1
	// only, the codecs of sptenc's encodes.
	Codec CodecName
	// TempDir is where the packet is written, the system's temporary directory when empty.
	TempDir string
	// Reporting
	Debug func(msg string)
}

// BitstreamSideData copies the first packet of the video of a file (V:0, as FirstFrameSideData) to
// a raw elementary stream, its parameter sets included, and returns the frame it decodes to, as
// FirstFrameSideData does: the side data and the colours its bitstream declares, nothing of its
// container. The packet is written to a temporary file, removed before it returns.
//
// # WHY A RAW STREAM
//
// ffmpeg's Matroska demuxer gives every decoded frame the mastering display and the light level the
// container declares: a libx265 encode without any HDR SEI, given both in its Matroska colour by
// mkvpropedit, shows both on its first decoded frame, and so does an av1_nvenc encode, which writes
// them in the container only (ffmpeg's master build of 2026-12, N-130592). Copied to a raw stream,
// which has no container, the first frame of either shows none, the colours its bitstream declares
// kept. ffprobe's -side_data_prefer_packet does not do it: told to prefer the packet's mastering
// display and light level, the frame of the mkvpropedit file still showed both.
func BitstreamSideData(ctx context.Context, config BitstreamSideDataConfig) (frame FFProbeFrame, err error) {
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	var format string
	switch config.Codec {
	case CodecVideoHEVC:
		format = "hevc"
	case CodecVideoAV1:
		format = "obu"
	default:
		err = fmt.Errorf("no raw elementary stream for the codec %q: HEVC and AV1 only", config.Codec)
		return
	}
	packetFile, err := os.CreateTemp(config.TempDir, "sptenc-first-packet-*."+format)
	if err != nil {
		err = fmt.Errorf("failed to create the file of the first packet: %w", err)
		return
	}
	packet := packetFile.Name()
	defer os.Remove(packet)
	if err = packetFile.Close(); err != nil {
		err = fmt.Errorf("failed to close the file of the first packet: %w", err)
		return
	}
	args := []string{"-loglevel", "error", "-nostats", "-y",
		"-i", config.Path,
		"-map", "0:V:0", // the video every command reads: the first video stream that is not a cover
		"-frames:v", "1", "-c", "copy",
		"-f", format, packet,
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Copy the first packet to a raw stream: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, err, stderr.String(), getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	return FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: packet, Debug: config.Debug})
}
