package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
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
	// ST 2094-40), the two names both builds hold (read in the strings of their ffprobe binaries).
	// A frame shows the first: the first frame of a libx265 encode given dhdr10-info, with both
	// builds. The second, which ffmpeg gives packets and streams, was never seen: that encode's
	// Matroska stream held no side data.
	SideDataHDR10PlusFrame  = "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"
	SideDataHDR10PlusPacket = "HDR10+ Dynamic Metadata (SMPTE 2094-40)"
)

// HDRSideData is what a side data list declares of HDR beyond the transfer of its stream: the
// static metadata (mastering display, light level) and the dynamic metadata sptenc recognises
// (Dolby Vision, HDR10+). See ReadHDRSideData, and FrameThenStream for a file's.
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
	// DolbyVisionRPUProfile is the Dolby Vision profile the header of that RPU tells, as ffmpeg
	// guesses it (see guessDolbyVisionProfile): 4, 5, 7 or 8, and 0 when it tells none or the list
	// holds no parsed RPU (SideDataDOVIMetadata).
	DolbyVisionRPUProfile int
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

// HDRSideDataError is the error of ReadHDRSideData: the kind of the entry it could not read, its
// side_data_type (SideDataMasteringDisplay, SideDataLightLevel or SideDataDOVIRecord), and why. A
// caller tells an unreadable Dolby Vision configuration record from a malformed mastering display by
// its Kind (errors.As).
type HDRSideDataError struct {
	Kind string
	Err  error
}

// Error gives the kind, then why.
func (e *HDRSideDataError) Error() string {
	return e.Kind + ": " + e.Err.Error()
}

// Unwrap gives why.
func (e *HDRSideDataError) Unwrap() error {
	return e.Err
}

// ReadHDRSideData reads the HDR side data of a list, a stream's (FFProbeBinaryStream.SideDataList)
// or a frame's (FFProbeFrame.SideDataList). It fails, with an *HDRSideDataError naming the kind, on
// the first entry of an HDR kind it can not read: a key of the kind printed as another JSON type
// than ffprobe prints it, a chromaticity or a luminance that is not a rational, a group of them half
// given, a light level or a Dolby Vision configuration record missing a field. The other entries
// are ignored.
func ReadHDRSideData(list []FFProbeBinaryDataType) (data HDRSideData, err error) {
	fail := func(kind string, why error) (HDRSideData, error) {
		return HDRSideData{}, &HDRSideDataError{Kind: kind, Err: why}
	}
	for _, entry := range list {
		if entry.kindError != nil {
			return fail(entry.SideDataType, entry.kindError)
		}
		switch entry.SideDataType {
		case SideDataMasteringDisplay:
			if data.MasteringDisplay, err = entry.MasteringDisplay.read(); err != nil {
				return fail(entry.SideDataType, err)
			}
		case SideDataLightLevel:
			if entry.LightLevel.MaxContent == nil || entry.LightLevel.MaxAverage == nil {
				return fail(entry.SideDataType, errors.New("max_content and max_average must both be given"))
			}
			data.LightLevel = &LightLevel{MaxContent: *entry.LightLevel.MaxContent, MaxAverage: *entry.LightLevel.MaxAverage}
		case SideDataDOVIRecord:
			if data.DolbyVision, err = entry.DOVIRecord.read(); err != nil {
				return fail(entry.SideDataType, err)
			}
		case SideDataDOVIRPU:
			data.DolbyVisionRPU = true
		case SideDataDOVIMetadata:
			data.DolbyVisionRPU = true
			data.DolbyVisionRPUProfile = entry.DOVIMetadata.guessDolbyVisionProfile()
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

// guessDolbyVisionProfile tells the Dolby Vision profile of an RPU from its header, by the rule
// ffmpeg applies to a stream carrying RPUs and no configuration record (ff_dovi_guess_profile_hevc,
// libavcodec/dovi_rpu.c, read in ffmpeg 9.0.2's source): vdr_rpu_profile 0 with
// bl_video_full_range_flag set is profile 5; vdr_rpu_profile 1 is profile 7 with
// el_spatial_resampling_filter_flag set, disable_residual_flag clear and vdr_bit_depth 12, profile 4
// with the first two so and another depth, profile 8 otherwise; anything else, or a field missing,
// is 0, none told. An RPU generated as profile 5 by dovi_tool and carried with no configuration
// record (an MPEG-TS copy of its Matroska) printed vdr_rpu_profile 0 and bl_video_full_range_flag 1
// on its first frame (ffmpeg's master build of 2026-12, N-130592).
func (header FFProbeDOVIMetadata) guessDolbyVisionProfile() int {
	if header.VDRRPUProfile == nil {
		return 0
	}
	flag := func(field *int) (set, known bool) {
		if field == nil {
			return false, false
		}
		return *field != 0, true
	}
	switch *header.VDRRPUProfile {
	case 0:
		if full, known := flag(header.BLVideoFullRangeFlag); known && full {
			return 5
		}
	case 1:
		resampling, knownResampling := flag(header.ELSpatialResamplingFilterFlag)
		disabled, knownDisabled := flag(header.DisableResidualFlag)
		if !knownResampling || !knownDisabled {
			return 0
		}
		if resampling && !disabled {
			if header.VDRBitDepth != nil && *header.VDRBitDepth == 12 {
				return 7
			}
			return 4
		}
		return 8
	}
	return 0
}

// FrameThenStream gives the HDR side data of a file from the side data of its first frame and of
// its stream, kind by kind: the mastering display and the light level each from the frame when the
// frame declares it, else from the stream; the Dolby Vision configuration record from the stream (a
// frame holds none); the RPU and HDR10+ wherever either holds them, the profile an RPU tells from the
// frame (a stream holds no parsed RPU). A mastering display with no value and a light level of 0
// and 0 count as none (see MasteringDisplay.None and LightLevel.None).
//
// # WHY THE FRAME FIRST
//
// It is what ffmpeg carries into the master and the encodes. A decoded frame holds the values of
// the bitstream, and the container's only where the bitstream holds none: a libx265 encode given a
// mastering display and a light level as SEI, then other values in its Matroska colour by
// mkvpropedit, declares the mkvpropedit values in its stream's side data and the SEI's on its first
// frame, and a libx265 encode of that file carries the SEI's, in its container and in its SEI
// (ffmpeg 9.0.2 and its master build of 2026-12, N-130592). Read stream first, that source would be
// taken for the values no output of it holds.
//
// # WHY KIND BY KIND
//
// A file holds its HDR metadata in its container, in its bitstream, or in both, and not every kind
// in the same place: a Dolby Vision profile 7 UHD Blu-ray remux holds its configuration record (and
// its enhancement layer's configuration) in the side data of its stream, and its mastering display
// and light level on its first frame only; a file holding static metadata in its container alone
// shows it on its first frame too (ffmpeg gives a decoded frame the container's when the bitstream
// holds none), and in its stream's side data. The record is read from the stream, where it is.
func FrameThenStream(frame, stream HDRSideData) HDRSideData {
	file := frame
	if file.MasteringDisplay.None() {
		file.MasteringDisplay = stream.MasteringDisplay
	}
	if file.LightLevel.None() {
		file.LightLevel = stream.LightLevel
	}
	file.DolbyVision = stream.DolbyVision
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

// None reports whether the mastering display declares nothing: none given, or an entry holding
// neither the chromaticities nor the luminances, which is how ffprobe reads a mastering display SEI
// whose values are all 0 (hevc_nvenc given -rc-lookahead 32 wrote one, from a source declaring a
// mastering display, with both builds).
func (md *MasteringDisplay) None() bool {
	return md == nil || (!md.HasPrimaries && !md.HasLuminance)
}

// Equal reports whether two mastering displays declare the same, each value within the precision
// of the coarsest form an output of sptenc carries it in: a chromaticity within 1/50000 and a
// minimum luminance within 1/10000 cd/m², the units of the HEVC SEI (SMPTE ST 2086), and a maximum
// luminance within 1/256 cd/m², the unit of the AV1 metadata OBU. A display declaring nothing
// (None) equals one declaring nothing only; the chromaticities, and the luminances, must be
// declared by both or by neither.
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
	if md.None() || other.None() {
		return md.None() && other.None()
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
// minimum), "none" when it declares nothing.
func (md *MasteringDisplay) String() string {
	if md.None() {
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
	return strings.Join(parts, " ")
}

// FFProbeFrame is a frame of an ffprobe report: what FirstFrameSideData and BitstreamSideData read
// of it.
type FFProbeFrame struct {
	StreamIndex    int                     `json:"stream_index"`
	KeyFrame       int                     `json:"key_frame"`
	PixFmt         string                  `json:"pix_fmt,omitempty"`
	ColorRange     string                  `json:"color_range,omitempty"`
	ColorSpace     string                  `json:"color_space,omitempty"`
	ColorPrimaries string                  `json:"color_primaries,omitempty"`
	ColorTransfer  string                  `json:"color_transfer,omitempty"`
	ChromaLocation string                  `json:"chroma_location,omitempty"`
	SideDataList   []FFProbeBinaryDataType `json:"side_data_list,omitempty"`
}

// FirstFrameSideDataConfig holds the configuration for FirstFrameSideData.
type FirstFrameSideDataConfig struct {
	// Input
	Path string
	// Reporting
	Debug func(msg string)
	// Reading names what the frame is read for in the lines given to Debug, its side data when
	// empty: a run reading the first keyframe of an SDR output for its chroma location alone says
	// so, and reads none of its HDR side data.
	Reading string
}

// FirstFrameSideData decodes the first keyframe of the video of a file, its first video stream
// that is not a cover (V:0, the stream every command reads, see
// FFProbeStats.VideoTrackSkippingCovers), and returns the frame it gives: its colours and its side
// data. The first packet is read alone, and when it gives no keyframe the first
// firstKeyframeMaxPackets packets are; it fails when they give none, a file without such a video
// stream included. It took 0.08 to 0.13 s on two UHD Blu-ray remuxes, each starting with a
// keyframe (both builds).
//
// # WHY A FRAME
//
// The side data of a stream are the container's: a file holding its HDR metadata in its bitstream
// alone, as libx265's encodes and an HDR10 UHD Blu-ray remux hold their mastering display and light
// level, declares none there, and a decoded frame carries what the bitstream holds, and what the
// container holds where the bitstream holds none (in Matroska and in MP4): to read the bitstream
// alone, see BitstreamSideData.
//
// # WHY A KEYFRAME
//
// A stream cut inside a group of pictures starts with packets that decode to nothing alone: a
// libx265 encode of a keyframe every 24 frames, its first packet dropped, gave no frame from its
// first packet, and its second keyframe, 23 packets on, from the first 30 read with the decoder
// skipping every frame but the keyframes (-skip_frame nokey), with its mastering display and light
// level (both builds). Without -skip_frame, the decoder dropped the packets before that keyframe
// (an error line each) and ffprobe decoded and reported every frame after it, 7 frames for those 30
// packets: skipping them decodes the keyframes alone, and the first frame with key_frame set is
// returned all the same. The first packet is read alone first: a file
// starting with a keyframe, as every clip and the two UHD remuxes measured do, is read for one
// packet, where firstKeyframeMaxPackets packets of a UHD remux at 24 fps are 25 s of it.
//
// # EDGE CASES
//
//   - ffprobe counts the packets of the stream it is told to read (-select_streams), whatever the
//     other streams hold before it: a file whose audio starts 0.3 s before its video gave its
//     video's first frame.
//   - A stream with no keyframe in its first firstKeyframeMaxPackets packets fails.
func FirstFrameSideData(ctx context.Context, config FirstFrameSideDataConfig) (frame FFProbeFrame, err error) {
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	var frames []FFProbeFrame
	for _, packets := range []int{1, firstKeyframeMaxPackets} {
		if frames, err = firstKeyframes(ctx, config, packets); err != nil || len(frames) > 0 {
			break
		}
	}
	if err != nil {
		return
	}
	for _, frame := range frames {
		if frame.KeyFrame == 1 {
			return frame, nil
		}
	}
	err = fmt.Errorf("the first %d packets of the video of %s gave no keyframe", firstKeyframeMaxPackets, config.Path)
	return
}

// firstKeyframeMaxPackets is how many packets FirstFrameSideData reads, at most, for a keyframe:
// 600, which holds a keyframe of any stream whose keyframes are 250 frames apart at most, the
// default of libx264 and libx265, at any frame rate, and one every 10 s at 60 fps.
const firstKeyframeMaxPackets = 600

// firstKeyframes runs ffprobe on the first packets of the video of the file and returns the
// keyframes they give.
func firstKeyframes(ctx context.Context, config FirstFrameSideDataConfig, packets int) (frames []FFProbeFrame, err error) {
	args := []string{"-loglevel", "error", "-print_format", "json",
		"-select_streams", "V:0", // the video every command reads: the first video stream that is not a cover
		"-skip_frame", "nokey", // keyframes alone: see WHY A KEYFRAME
		"-read_intervals", "%+#" + strconv.Itoa(packets), // its first packets, flushed out of the decoder
		"-show_entries", "frame=stream_index,key_frame,pix_fmt,color_range,color_space,color_primaries,color_transfer,chroma_location:frame_side_data",
		config.Path,
	}
	if config.Debug != nil {
		reading := config.Reading
		if reading == "" {
			reading = "side data"
		}
		config.Debug(fmt.Sprintf("Read the first keyframe's %s: %s", reading, getPrintableCMDLine(FFProbeBinary, args)))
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
	return report.Frames, nil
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
	// Reading names what the frame is read for in the lines given to Debug (see
	// FirstFrameSideDataConfig.Reading), its side data when empty.
	Reading string
}

// BitstreamSideData copies the first keyframe of the video of a file (V:0, as FirstFrameSideData)
// to a raw elementary stream, its parameter sets included, and returns the frame it decodes to, as
// FirstFrameSideData does: the side data and the colours its bitstream declares, nothing of its
// container. The packet is written to a temporary file, removed before it returns. A stream copy
// starts at the first keyframe (ffmpeg drops the packets before it without -copyinkf): a stream
// whose first packet is not one gives its first keyframe, as FirstFrameSideData does.
//
// # WHY A RAW STREAM
//
// ffmpeg gives a decoded frame the mastering display and the light level its container declares
// where its bitstream holds none: a libx265 encode without any HDR SEI, given both in its Matroska
// colour by mkvpropedit, shows both on its first decoded frame, in Matroska and copied to MP4 (the
// light level there), and so does an av1_nvenc encode, which writes them in the container only
// (ffmpeg's master build of 2026-12, N-130592). Copied to a raw stream, which has no container,
// the first frame of either shows none, the colours its bitstream declares kept. No ffprobe option
// drops the container's side data from the frame: -side_data_prefer_packet chooses which of the two
// wins where both declare a kind, not whether the container's is given.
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
		if config.Reading == "" {
			config.Debug(fmt.Sprintf("Copy the first packet to a raw stream: %s", getPrintableCMDLine(FFMPEGBinary, args)))
		} else {
			config.Debug(fmt.Sprintf("Copy the first packet, for its %s, to a raw stream: %s", config.Reading, getPrintableCMDLine(FFMPEGBinary, args)))
		}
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
	return FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: packet, Debug: config.Debug, Reading: config.Reading})
}

// KeyframeHDR is what the bitstream of one keyframe of a file declares of its static HDR metadata:
// see KeyframesHDRSideData.
type KeyframeHDR struct {
	// Time is the presentation time of the keyframe in seconds, as ffprobe prints it (pts_time),
	// "N/A" when the packet has none.
	Time string
	// Data holds the mastering display and the light level of the keyframe's own SEI messages
	// (HEVC) or metadata OBUs (AV1), each nil when the keyframe carries none; nothing else of it is
	// set.
	Data HDRSideData
}

// KeyframesHDRSideDataConfig holds the configuration for KeyframesHDRSideData.
type KeyframesHDRSideDataConfig struct {
	// Input
	Path string
	// Codec is the codec of the video of the file (FFProbeBinaryStream.CodecName): HEVC and AV1
	// only, the codecs of sptenc's encodes.
	Codec CodecName
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// KeyframesHDRSideData returns, for every keyframe of the video of a file (V:0, as
// FirstFrameSideData; a keyframe being a packet its container flags as one), in decode order, the
// mastering display and the light level its own bitstream declares: the mastering display colour
// volume (payload type 137) and content light level (144) SEI messages of an HEVC access unit, the
// HDR_MDCV (2) and HDR_CLL (1) metadata OBUs of an AV1 temporal unit, each read as ffmpeg's decoder
// of the codec reads it (see hevcMasteringDisplay and av1MasteringDisplay): the reading of the
// source it is compared with is ffmpeg's (see ReadHDRSideData). Nothing is decoded: ffmpeg copies the stream, drops the packets that are not keyframes
// (noise), gives each keyframe left a delimiter of its own (an access unit delimiter, a temporal
// delimiter) and keeps the delimiters and the SEI messages or metadata OBUs alone (filter_units),
// and the raw stream it writes is read here; ffprobe lists the times of the packets.
//
// # WHY EVERY KEYFRAME
//
// Each segment of an encode is encoded on its own, and an encoder can carry the metadata into some
// segments and not into others: hevc_nvenc given a lookahead of 32 frames wrote a mastering display
// and a light level of zeros on the keyframes it encoded in the last 28 frames of a segment, every
// keyframe of a segment of 28 frames or fewer (sptenc writes them itself, see ErrHDRStaticLeftOut),
// and a reading of the first keyframe alone sees the first segment.
//
// # WHY THE BITSTREAM, AND NOT DECODED FRAMES
//
// A decoded frame holds what the bitstream declares where it declares it, the container's values
// where it does not (see BitstreamSideData), and, decoded from a raw stream, the values of an
// earlier keyframe: three libx265 segments concatenated, the SEI messages of the second one removed
// (filter_units=remove_types=39), decoded keyframe by keyframe by ffprobe (-skip_frame nokey) gave
// the second keyframe the Matroska container's mastering display (17/25), and copied to a raw HEVC
// stream the first keyframe's (34000/50000), where its packet holds no SEI message (ffmpeg's master
// build of 2026-12, N-130592).
//
// # WHY THE DELIMITERS
//
// filter_units drops a packet it leaves empty: a keyframe carrying no SEI message would vanish from
// the stream, and every keyframe after it be taken for the one before. A delimiter in every
// keyframe keeps one unit per keyframe, and their count is checked against ffprobe's.
//
// # LIMITS
//
//   - Only what each keyframe's packet holds is read: the SEI messages an HEVC decoder
//     configuration record (hvcC) may carry, which libx265's encodes hold in their Matroska codec
//     private data, are not.
//   - A random access picture the container does not flag as a keyframe is not read.
//
// Its two commands took 0.11 to 0.15 s together on a 2160p 10-bit libx265 encode of 300 frames
// and 38 keyframes, 24 MB, and 1.3 to 2.4 s on a Matroska file of 200 libx265 segments of 240
// frames, 1080p, 830 MB, one keyframe each (ffprobe's list of the 48,000 packets 0.4 to 1.1 s of
// it), both read from the page cache (ffmpeg's master build of 2026-12, a machine loaded by other
// encodes: three runs each). Decoding the keyframes instead, besides missing what is described
// above, took 1.05 to 1.40 s on the first file.
func KeyframesHDRSideData(ctx context.Context, config KeyframesHDRSideDataConfig) (keyframes []KeyframeHDR, err error) {
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	var format, filters string
	var parse func([]byte) ([]HDRSideData, error)
	switch config.Codec {
	case CodecVideoHEVC:
		format, filters, parse = "hevc", "noise=drop=not(key),hevc_metadata=aud=insert,filter_units=pass_types=35|39", hevcKeyframesHDR
	case CodecVideoAV1:
		format, filters, parse = "obu", "noise=drop=not(key),av1_metadata=td=insert,filter_units=pass_types=2|5", av1KeyframesHDR
	default:
		err = fmt.Errorf("no reading of the keyframes of the codec %q: HEVC and AV1 only", config.Codec)
		return
	}
	// the times of the keyframes
	probeArgs := []string{"-loglevel", "error", "-select_streams", "V:0", "-show_entries", "packet=pts_time,flags",
		"-of", "csv=p=0", config.Path}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("List the keyframes: %s", getPrintableCMDLine(FFProbeBinary, probeArgs)))
	}
	packets, err := runCapture(ctx, FFProbeBinary, probeArgs, config.RuntimeError)
	if err != nil {
		return
	}
	times, err := keyframeTimes(packets)
	if err != nil {
		return
	}
	// what each keyframe declares
	args := []string{"-loglevel", "error", "-nostats",
		"-i", config.Path,
		"-map", "0:V:0", // the video every command reads: the first video stream that is not a cover
		"-c", "copy", "-bsf:v", filters,
		"-f", format, "pipe:1",
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Read every keyframe's mastering display and light level: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	stream, err := runCapture(ctx, FFMPEGBinary, args, config.RuntimeError)
	if err != nil {
		return
	}
	data, err := parse(stream)
	if err != nil {
		err = fmt.Errorf("failed to read the HDR metadata of the keyframes of %s: %w", config.Path, err)
		return
	}
	return pairKeyframes(config.Path, times, data)
}

// keyframeTimes returns the times of the packets flagged as keyframes in
// ffprobe's packet list (csv, pts_time then flags), in their order.
func keyframeTimes(packets []byte) (times []string, err error) {
	for line := range strings.SplitSeq(string(packets), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		time, flags, found := strings.Cut(line, ",")
		if !found {
			return nil, fmt.Errorf("unexpected packet line from %s: %q", FFProbeBinary, line)
		}
		if strings.Contains(flags, "K") {
			times = append(times, time)
		}
	}
	return
}

// pairKeyframes gives each keyframe read from the bitstream the time ffprobe
// lists for it. The two lists come from two runs and are paired by their
// order alone, so they must hold as many keyframes: a keyframe the filters
// dropped (a packet they left empty, without its delimiter) would shift every
// later reading onto the time of another keyframe, the place a warning names.
func pairKeyframes(path string, times []string, data []HDRSideData) (keyframes []KeyframeHDR, err error) {
	if len(data) != len(times) {
		return nil, fmt.Errorf("%s lists %d keyframes in %s, %d were read", FFProbeBinary, len(times), path, len(data))
	}
	keyframes = make([]KeyframeHDR, len(data))
	for i := range data {
		keyframes[i] = KeyframeHDR{Time: times[i], Data: data[i]}
	}
	return
}

// runCapture runs a program to its end at ProcessPriority and returns its standard output. Both of
// its runs read every packet of a file (see KeyframesHDRSideData), a long run on a film: they ask
// for the level of the package's other long runs. runtimeError, when not nil, is told of a priority
// that could not be lowered, the run going on.
func runCapture(ctx context.Context, program string, args []string, runtimeError func(err error)) ([]byte, error) {
	cmd := childprocess.CommandContext(ctx, program, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("error starting %s: %w\n%s", program, err, getPrintableCMDLine(program, args))
	}
	if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", program, err))
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("error during %s execution: %w\n%s\n%s", program, err, stderr.String(), getPrintableCMDLine(program, args))
	}
	return stdout.Bytes(), nil
}

// hevcKeyframesHDR reads a raw HEVC stream of access unit delimiters and prefix SEI NAL units (see
// KeyframesHDRSideData): one entry per delimiter, holding the mastering display and the light level
// of the SEI messages that follow it.
func hevcKeyframesHDR(stream []byte) (keyframes []HDRSideData, err error) {
	for _, nal := range annexBNALUnits(stream) {
		if len(nal) < 2 {
			return nil, fmt.Errorf("a NAL unit of %d bytes", len(nal))
		}
		switch (nal[0] >> 1) & 0x3f {
		case 35: // access unit delimiter
			keyframes = append(keyframes, HDRSideData{})
		case 39: // prefix SEI
			if len(keyframes) == 0 {
				return nil, errors.New("an SEI NAL unit before any access unit delimiter")
			}
			if err = readHEVCSEI(removeEmulationPrevention(nal[2:]), &keyframes[len(keyframes)-1]); err != nil {
				return nil, err
			}
		}
	}
	return
}

// annexBNALUnits splits a raw stream at its start codes, each NAL unit without the zero bytes that
// end it (a start code of four bytes, or trailing_zero_8bits).
func annexBNALUnits(stream []byte) (units [][]byte) {
	startCode := []byte{0, 0, 1}
	start := bytes.Index(stream, startCode)
	for start >= 0 {
		begin := start + len(startCode)
		end := bytes.Index(stream[begin:], startCode)
		next := -1
		if end < 0 {
			end = len(stream)
		} else {
			end += begin
			next = end
		}
		units = append(units, bytes.TrimRight(stream[begin:end], "\x00"))
		start = next
	}
	return
}

// removeEmulationPrevention turns the payload of a NAL unit into its raw byte sequence: the
// emulation_prevention_three_byte after every two zero bytes removed.
func removeEmulationPrevention(payload []byte) []byte {
	rbsp := make([]byte, 0, len(payload))
	zeros := 0
	for _, b := range payload {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		rbsp = append(rbsp, b)
	}
	return rbsp
}

// readHEVCSEI reads the SEI messages of the raw byte sequence of an SEI NAL unit into data: its
// mastering display colour volume (payload type 137) and content light level (144) messages.
func readHEVCSEI(rbsp []byte, data *HDRSideData) error {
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
			return err
		}
		size, err := value()
		if err != nil {
			return err
		}
		if pos+size > len(rbsp) {
			return fmt.Errorf("an SEI message of type %d and %d bytes, %d left", payloadType, size, len(rbsp)-pos)
		}
		payload := rbsp[pos : pos+size]
		pos += size
		switch payloadType {
		case 137:
			if size < 24 {
				return fmt.Errorf("a mastering display colour volume SEI message of %d bytes", size)
			}
			data.MasteringDisplay = hevcMasteringDisplay(payload)
		case 144:
			if size < 4 {
				return fmt.Errorf("a content light level SEI message of %d bytes", size)
			}
			data.LightLevel = &LightLevel{MaxContent: int(binary.BigEndian.Uint16(payload)), MaxAverage: int(binary.BigEndian.Uint16(payload[2:]))}
		}
	}
	return nil
}

// hevcMasteringDisplay reads the payload of a mastering display colour volume SEI message (24
// bytes at least) as ffmpeg's HEVC decoder does (libavcodec/h2645_sei.c, ff_h2645_sei_to_frame):
// the chromaticities declared only when each of the eight lies in its range, an x from 5 to 37000
// and a y from 5 to 42000 in units of 1/50000, the luminances only when the maximum lies from 50000
// to 100000000 and the minimum at 50000 at most and below the maximum, in units of 1/10000 cd/m². A
// message of zeros so declares neither (see MasteringDisplay.None).
//
// # WHY FFMPEG'S RANGES
//
// The source is read by ffmpeg's decoder (ffprobe), which drops the values out of those ranges:
// libx265 given a red x of 40000, or a maximum luminance of 40000 (4 cd/m²), or a minimum of 60000,
// wrote them in its SEI, and ffprobe read the first frame without its chromaticities, or without
// its luminances, with ffmpeg 9.0.2 and its master build of 2026-12 (N-130592), as the source tree
// of September 2026 read here has it; a minimum of 0 is kept, as there. The same message read with
// its values here would differ from the source's reading of it. ffmpeg's strict mode, which also
// drops a minimum of 0, is not sptenc's.
func hevcMasteringDisplay(payload []byte) *MasteringDisplay {
	u16 := func(i int) int64 { return int64(binary.BigEndian.Uint16(payload[i:])) }
	inRange := func(v, low, high int64) bool { return v >= low && v <= high }
	display := &MasteringDisplay{HasPrimaries: true}
	// display_primaries in the order of HEVC's SEI, green, blue then red (the order ffmpeg's decoder
	// reads them in), then the white point, the maximum and the minimum luminances
	chromaticity := func(i int) Chromaticity {
		display.HasPrimaries = display.HasPrimaries && inRange(u16(i), 5, 37000) && inRange(u16(i+2), 5, 42000)
		return Chromaticity{X: big.NewRat(u16(i), 50000), Y: big.NewRat(u16(i+2), 50000)}
	}
	red, green, blue, white := chromaticity(8), chromaticity(0), chromaticity(4), chromaticity(12)
	if display.HasPrimaries {
		display.Red, display.Green, display.Blue, display.WhitePoint = red, green, blue, white
	}
	maxLum, minLum := int64(binary.BigEndian.Uint32(payload[16:])), int64(binary.BigEndian.Uint32(payload[20:]))
	if inRange(maxLum, 50000, 100000000) && minLum <= 50000 && minLum < maxLum {
		display.HasLuminance, display.MinLuminance, display.MaxLuminance = true, big.NewRat(minLum, 10000), big.NewRat(maxLum, 10000)
	}
	return display
}

// av1MasteringDisplay makes the mastering display of an HDR_MDCV metadata OBU as ffmpeg's AV1
// decoders do (libavcodec/av1dec.c, export_metadata; libdav1d.c): every value declared, zeros
// included, no range checked, so that an OBU of zeros reads as a display of zeros, as ffmpeg reads
// it (from its source tree of September 2026; no such OBU from an encoder was seen).
func av1MasteringDisplay(red, green, blue, white Chromaticity, minLum, maxLum *big.Rat) *MasteringDisplay {
	return &MasteringDisplay{HasPrimaries: true, Red: red, Green: green, Blue: blue, WhitePoint: white,
		HasLuminance: true, MinLuminance: minLum, MaxLuminance: maxLum}
}

// av1KeyframesHDR reads a raw AV1 stream of temporal delimiters and metadata OBUs, each with its
// size (see KeyframesHDRSideData): one entry per temporal delimiter, holding the mastering display
// and the light level of the metadata OBUs that follow it.
func av1KeyframesHDR(stream []byte) (keyframes []HDRSideData, err error) {
	for pos := 0; pos < len(stream); {
		header := stream[pos]
		pos++
		obuType := (header >> 3) & 0x0f
		if header&0x04 != 0 { // obu_extension_flag
			pos++
		}
		if header&0x02 == 0 {
			return nil, fmt.Errorf("an OBU of type %d without its size", obuType)
		}
		if pos > len(stream) {
			return nil, errors.New("an OBU header cut short")
		}
		size, n, err := readLEB128(stream[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if size > uint64(len(stream)-pos) {
			return nil, fmt.Errorf("an OBU of type %d and %d bytes, %d left", obuType, size, len(stream)-pos)
		}
		payload := stream[pos : pos+int(size)]
		pos += int(size)
		switch obuType {
		case 2: // temporal delimiter
			keyframes = append(keyframes, HDRSideData{})
		case 5: // metadata
			if len(keyframes) == 0 {
				return nil, errors.New("a metadata OBU before any temporal delimiter")
			}
			if err = readAV1Metadata(payload, &keyframes[len(keyframes)-1]); err != nil {
				return nil, err
			}
		}
	}
	return
}

// readLEB128 reads an unsigned LEB128 value (AV1's leb128()), at most 8 bytes, and how many bytes
// it took.
func readLEB128(b []byte) (value uint64, n int, err error) {
	for n < 8 {
		if n >= len(b) {
			return 0, 0, errors.New("a leb128 value cut short")
		}
		value |= uint64(b[n]&0x7f) << (7 * n)
		n++
		if b[n-1]&0x80 == 0 {
			return value, n, nil
		}
	}
	return 0, 0, errors.New("a leb128 value of more than 8 bytes")
}

// readAV1Metadata reads a metadata OBU into data: HDR_CLL (metadata type 1) and HDR_MDCV (2).
func readAV1Metadata(payload []byte, data *HDRSideData) error {
	metadataType, n, err := readLEB128(payload)
	if err != nil {
		return err
	}
	p := payload[n:]
	switch metadataType {
	case 1:
		if len(p) < 4 {
			return fmt.Errorf("an HDR_CLL metadata OBU of %d bytes", len(p))
		}
		data.LightLevel = &LightLevel{MaxContent: int(binary.BigEndian.Uint16(p)), MaxAverage: int(binary.BigEndian.Uint16(p[2:]))}
	case 2:
		if len(p) < 24 {
			return fmt.Errorf("an HDR_MDCV metadata OBU of %d bytes", len(p))
		}
		// red, green, blue, then the white point, in 0.16 fixed point; the maximum luminance in
		// 24.8, the minimum in 18.14
		u16 := func(i int) int64 { return int64(binary.BigEndian.Uint16(p[i:])) }
		chromaticity := func(i int) Chromaticity {
			return Chromaticity{X: big.NewRat(u16(i), 65536), Y: big.NewRat(u16(i+2), 65536)}
		}
		data.MasteringDisplay = av1MasteringDisplay(chromaticity(0), chromaticity(4), chromaticity(8), chromaticity(12),
			big.NewRat(int64(binary.BigEndian.Uint32(p[20:])), 16384), big.NewRat(int64(binary.BigEndian.Uint32(p[16:])), 256))
	}
	return nil
}
