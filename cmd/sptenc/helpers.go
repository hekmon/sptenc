package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/metadata"
	"github.com/hekmon/sptenc/mkvtoolnix"

	"github.com/hekmon/cunits/v3"
	"github.com/hekmon/liveprogress/v2"
	"github.com/urfave/cli/v3"
)

func checkFFMPEG(ctx context.Context) error {
	if _, err := ffmpeg.GetFFMPEGVersion(ctx); err != nil {
		return fmt.Errorf("ffmpeg check failed: %w", withCurrentDirectoryHint(err, "ffmpeg", ffmpegPathFlagName))
	}
	return nil
}

func checkFFProbe(ctx context.Context) error {
	if _, err := ffmpeg.GetFFProbeVersion(ctx); err != nil {
		return fmt.Errorf("ffprobe check failed: %w", withCurrentDirectoryHint(err, "ffprobe", ffprobePathFlagName))
	}
	return nil
}

func checkMKVPropEdit(ctx context.Context) error {
	if _, err := mkvtoolnix.GetMKVPropEditVersion(ctx); err != nil {
		return fmt.Errorf("mkvpropedit check failed: %w", withCurrentDirectoryHint(err, "mkvpropedit", mkvpropeditPathFlagName))
	}
	return nil
}

// withCurrentDirectoryHint adds to err, the failure of the version check of the tool named, what to
// do when os/exec refused to run the tool it found in the current directory (exec.ErrDot): a bare
// name is looked up in the PATH, and os/exec, which on Windows looks in the current directory
// first, refuses what it finds there unless the PATH leads to that very file, so that an ffmpeg.exe
// kept beside the files, the place sptenc v0.1.0 looked for it on Windows, now fails with os/exec's
// own words, which name the cause and not the remedy, and fails even with another ffmpeg in the
// PATH. Hence two remedies: its path to run it, another directory to run the PATH's. Any other
// error is returned as it is.
func withCurrentDirectoryHint(err error, tool, flag string) error {
	if !errors.Is(err, exec.ErrDot) {
		return err
	}
	path := "./" + tool
	if runtime.GOOS == "windows" {
		path = `.\` + tool + ".exe"
	}
	return fmt.Errorf("%w\n%s is looked up in the PATH and never run from the current directory: to run this one, give its path (--%s %s); to run the PATH's, run sptenc from another directory",
		err, tool, flag, path)
}

// newSceneCuts returns how the segments of an encode were cut, for its tags (see
// metadata.SceneCuts).
func newSceneCuts(threshold float64) *metadata.SceneCuts {
	return &metadata.SceneCuts{Threshold: threshold}
}

// checkSourceVideo returns the video stream sptenc is going to work on, or the reason why it
// can not: no video stream at all (a cover is none, see ffmpeg.FFProbeStats.VideoTrackSkippingCovers),
// a variable frame rate or interlaced content.
//
// # WHY SPLIT AND MASTER CHECK THE SOURCE TOO, NOT ONLY THE ENCODING ONES
//
// master and split do not compute any VMAF nor encode anything, and did not check anything:
// they produce what encode takes as input. A master or a set of segments made out of an
// unsupported source was only rejected once given to encode, after the time and the disk space
// (a lossless master is large) had been spent. The master keeps the properties of its source
// (checked: an interlaced source gives a master declared as interlaced), so the verdict is the
// same at both ends: better to give it first.
func checkSourceVideo(stats ffmpeg.FFProbeStats) (videoStream *ffmpeg.FFProbeBinaryStream, err error) {
	if videoStream = stats.VideoTrackSkippingCovers(); videoStream == nil {
		return nil, errors.New("no video stream found in source" + onlyCovers(stats))
	}
	if !videoStream.IsConstantFrameRate() {
		return nil, errors.New("variable frame rate (VFR) content is not supported: VMAF requires CFR for frame-exact alignment")
	}
	if err = checkProgressive(videoStream); err != nil {
		return nil, err
	}
	return
}

// onlyCovers returns what to add to the refusal of a file holding no video stream sptenc reads when
// its video streams are covers (attached pictures, which no command reads: see
// ffmpeg.FFProbeStats.VideoTrackSkippingCovers), in the singular for one and the plural for more,
// nothing otherwise.
func onlyCovers(stats ffmpeg.FFProbeStats) string {
	if stats.VideoTrackSkippingCovers() != nil {
		return ""
	}
	var covers int
	for _, stream := range stats.Streams {
		if stream.CodecType == "video" {
			covers++
		}
	}
	switch covers {
	case 0:
		return ""
	case 1:
		return ", only an attached picture (a cover)"
	default:
		return fmt.Sprintf(", only attached pictures (%d covers)", covers)
	}
}

// hdrSource is what checkHDRSource found of the source of an encode: nothing for an SDR one (its
// zero value), the HDR side data of its file for a source coded with the PQ transfer.
type hdrSource struct {
	// pq tells the source is coded with the PQ transfer, the one HDR transfer encode takes.
	pq bool
	// sideData is what the file declares of HDR beyond its transfer, its first frame's mastering
	// display and light level first, its stream's filling in, and its stream's Dolby Vision record
	// (see ffmpeg.FrameThenStream).
	sideData ffmpeg.HDRSideData
	// original is the HDR side data of the original file of a pre-split directory of PQ segments,
	// read for its dynamic metadata alone (see readOriginalDynamicMetadata); nothing for a file, and
	// for a directory of SDR segments.
	original ffmpeg.HDRSideData
	// dolbyVision is what encode does with the Dolby Vision of a file (see planDolbyVision), nil
	// when the file carries none and for a pre-split directory, whose Dolby Vision is dropped.
	dolbyVision *dolbyVision
	// hdr10Plus is what encode does with the HDR10+ of a file (see planHDR10Plus), nil when the
	// file carries none and for a pre-split directory, whose HDR10+ is dropped.
	hdr10Plus *hdr10Plus
	// hdr10PlusSuffix tells the packet of the first keyframe of a file whose first frame (that
	// keyframe's) shows no HDR10+ carries HDR10+ in a suffix SEI NAL unit alone, which the output
	// does not carry (see planDynamicMetadata); false for a pre-split directory, whose packets are
	// not read.
	hdr10PlusSuffix bool
	// masteringLeftOut is the warning of a mastering display declared in part, which an output in AV1 goes
	// without (see leaveOutMasteringDisplay), empty for any other source.
	masteringLeftOut string
	// light is what encode does with the content light level of a PQ source (see planLightLevel):
	// the one it declares kept, or one measured on its pictures.
	light lightLevelPlan
}

// checkHDRSource decides what encode does with the video stream it is about to work on, named what
// in the errors: the source file, or the first segment of a pre-split directory, which stands for
// every other one (probePreSplitSegments refuses a segment declaring another transfer than the
// first one's, a missing transfer included, before this runs). encoder is the encoder of the run
// and forced the VMAF model --vmaf-model forces, empty when none is. firstFrame reads the side data
// of the first frame of the stream (see ffmpeg.FirstFrameSideData), called for a PQ source alone.
//
// A source declaring no HDR transfer is an SDR one, as it always was: nothing is read of it, and a
// model sptenc knows to be an HDR one forced on it is refused. A source declaring an HDR transfer
// is refused, in this order:
//  1. HLG (arib-std-b67): libvmaf refuses HLG pictures for the HDR models, so sptenc has no model to
//     gate them;
//  2. PQ (smpte2084) without declared primaries, or without a declared matrix where its pictures
//     are YUV (the matrix of an RGB source is the one it is converted with, see sourceYUVMatrix):
//     an HDR model converts the pictures from what they declare (see ffmpeg.VMAFColors);
//  3. HDR side data that can not be read, in the stream or on its first frame: a mastering display, a
//     content light level or a Dolby Vision configuration record (see hdrSideDataRefusal); then Dolby
//     Vision whose base layer is no HDR10 picture (compatibility 0, profile 5's IPT-PQ-c2);
//  4. no content light level declared, or one of its values 0, on pictures whose light level sptenc
//     can not measure (see planLightLevel);
//  5. an encoder not known to keep the mastering display and the content light level in every
//     segment, which the output of every PQ source declares (see hdrStaticMetadataRefusal);
//  6. a model sptenc knows to be an SDR one forced on it.
//
// A model sptenc does not know is classified by libvmaf (see checkLibVMAF), and its family is
// checked against the source's by setupVMAF, still before any long step.
//
// # WHY PQ IS ENCODED AND HLG REFUSED
//
// libvmaf's HDR models (see ffmpeg.VMAFHDRModels) score PQ pictures, converting both of them from
// the colours they declare, and libvmaf refuses HLG ones for them (ffmpeg's libvmaf filter passes it
// no HLG transfer): a PQ source is encoded with them, an HLG one has no model to gate it. An SDR model scores HDR pictures as if they were SDR ones, which Netflix's
// documentation of the v1 models calls not meaningful (resource/doc/models_v1.md), and its CAMBI
// reads them with the transfer of SDR ones: on a 2 s excerpt of a 2160p PQ upscale encoded with
// hevc_nvenc, the VMAF search found QP 16 and the CAMBI walk took the segment down to QP 1 (see
// BENCHMARKS.md, An HDR source through the SDR models). Hence the refusal of an SDR model forced on
// a PQ source, and of an HDR model forced on an SDR one, which libvmaf would score without a word.
//
// # WHY THE SIDE DATA OF A PQ SOURCE ALONE
//
// An SDR source is read as it always was: one more ffprobe start per encode would buy nothing for
// it, and a Dolby Vision stream whose base layer is SDR or HLG (compatibility 2 or 4) follows the
// transfer it declares.
//
// # LIMITS
//
//   - Only the transfer the stream declares is read: a stream holding PQ or HLG pictures without
//     declaring its transfer is not detected, and is encoded as an SDR one.
//   - The original file of a pre-split directory is not read here: it is not what is encoded. Its
//     dynamic metadata are read for a directory of PQ segments, for a warning alone (see
//     readOriginalDynamicMetadata).
func checkHDRSource(ctx context.Context, stream *ffmpeg.FFProbeBinaryStream, what string, encoder ffmpeg.Encoder,
	forced ffmpeg.VMAFModel, firstFrame func(context.Context) (ffmpeg.FFProbeFrame, error)) (source hdrSource, err error) {
	if !isHDRTransfer(stream.ColorTransfer) {
		if forced.IsHDR() {
			transfer := "no transfer"
			if declared := declaredColors(stream).Transfer; declared != "" {
				transfer = describeColor("transfer", declared)
			}
			err = fmt.Errorf("the VMAF model %s forced by --%s is an HDR model, made for pictures coded with the PQ transfer, and %s declares %s: an SDR model scores it (%s for its height)",
				forced, vmafModelFlagName, what, transfer, ffmpeg.SelectVMAFModel(stream.Height, false))
		}
		return
	}
	if stream.ColorTransfer != "smpte2084" {
		err = fmt.Errorf("%s declares %s: libvmaf refuses HLG pictures for the HDR VMAF models, so sptenc has no model to gate them",
			what, describeHDRTransfer(stream.ColorTransfer))
		return
	}
	colors := declaredColors(stream)
	var undeclared []string
	if colors.Primaries == "" {
		undeclared = append(undeclared, "primaries")
	}
	if colors.Matrix == "" && !ffmpeg.IsRGBPixelFormat(stream.PixFmt) {
		undeclared = append(undeclared, "matrix")
	}
	if len(undeclared) > 0 {
		err = fmt.Errorf("%s declares %s and no %s: the HDR VMAF models convert the pictures from the colours they declare, declare its %s in the file (HDR10 declares the bt2020 primaries and the bt2020nc matrix)",
			what, describeHDRTransfer(stream.ColorTransfer), strings.Join(undeclared, " nor "), strings.Join(undeclared, " and "))
		return
	}
	// the side data of the stream (its container's), then of the first frame (its bitstream's, and
	// the container's where the bitstream holds none): see ffmpeg.FrameThenStream
	streamData, err := ffmpeg.ReadHDRSideData(stream.SideDataList)
	if err != nil {
		err = hdrSideDataRefusal(what, "stream", err)
		return
	}
	frame, err := firstFrame(ctx)
	if err != nil {
		err = fmt.Errorf("failed to read the HDR metadata of the first frame of %s: %w", what, err)
		return
	}
	frameData, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
	if err != nil {
		err = hdrSideDataRefusal(what, "first frame", err)
		return
	}
	source = hdrSource{pq: true, sideData: ffmpeg.FrameThenStream(frameData, streamData)}
	if err = dolbyVisionBaseLayerRefusal(what, source.sideData); err != nil {
		return hdrSource{}, err
	}
	if source.light, err = planLightLevel(what, stream, source.sideData); err != nil {
		return hdrSource{}, err
	}
	if err = hdrStaticMetadataRefusal(what, encoder, source.sideData, source.light.measure); err != nil {
		return hdrSource{}, err
	}
	source.leaveOutMasteringDisplay(what, encoder)
	if forced.Description() != "" && !forced.IsHDR() {
		err = fmt.Errorf("the VMAF model %s forced by --%s is an SDR model, whose scores on HDR pictures are not meaningful, and %s declares %s: an HDR model scores it (%s for its height)",
			forced, vmafModelFlagName, what, describeHDRTransfer(stream.ColorTransfer), ffmpeg.SelectVMAFModel(stream.Height, true))
		return hdrSource{}, err
	}
	return
}

// dolbyVisionBaseLayerRefusal refuses HDR side data (data, of what) carrying Dolby Vision whose
// base layer is no HDR10 picture: a configuration record of compatibility 0, profile 5's IPT-PQ-c2,
// or, without a record, an RPU whose header tells profile 5 (see
// ffmpeg.HDRSideData.DolbyVisionRPUProfile). nil otherwise, side data carrying no Dolby Vision
// included. See checkHDRSource, and segmentHDRMetadata, which refuses it on every segment of a
// directory.
//
// # WHY THE RPU TOO
//
// A profile 5 stream copied out of its Matroska file into MPEG-TS keeps its RPUs and loses its
// record: read by its record alone, such a copy of a stream dovi_tool generated as profile 5 was
// encoded as HDR10, its output declaring PQ over pictures that are not (ffmpeg's master build of
// 2026-12, N-130592). Its first frame's RPU tells profile 5, as ffmpeg reads it.
func dolbyVisionBaseLayerRefusal(what string, data ffmpeg.HDRSideData) error {
	if record := data.DolbyVision; record != nil && record.BLCompatibilityID == 0 {
		return fmt.Errorf("%s carries Dolby Vision profile %d with a base layer of compatibility 0 (IPT-PQ-c2), no HDR10 picture: sptenc encodes the base layer of Dolby Vision only where it is an HDR10 one",
			what, record.Profile)
	}
	if data.DolbyVision == nil && data.DolbyVisionRPUProfile == 5 {
		return fmt.Errorf("%s carries Dolby Vision RPUs of profile 5 and no configuration record: its base layer is IPT-PQ-c2, no HDR10 picture, and sptenc encodes the base layer of Dolby Vision only where it is an HDR10 one",
			what)
	}
	return nil
}

// hdrSideDataRefusal is the refusal of a source whose HDR side data, of its stream or of its first
// frame (where), ffprobe gives in a form sptenc can not read (see ffmpeg.ReadHDRSideData): a Dolby
// Vision configuration record, whose base layer is then unknown, or a mastering display or a light
// level, which then can not be told kept or not.
func hdrSideDataRefusal(what, where string, err error) error {
	var sideDataErr *ffmpeg.HDRSideDataError
	if errors.As(err, &sideDataErr) && sideDataErr.Kind == ffmpeg.SideDataDOVIRecord {
		return fmt.Errorf("%s carries a Dolby Vision configuration record in its %s that can not be read, which leaves unknown what its base layer is: %w",
			what, where, err)
	}
	return fmt.Errorf("%s declares HDR metadata in its %s that can not be read: %w", what, where, err)
}

// hdrStaticEncoders are the encoders keeping in every segment the mastering display and the light
// level of a PQ source, with sptenc's own arguments, every keyframe of its encodes having been read:
//   - libx265 (an SEI) and libsvtav1 (a metadata OBU) write them from the frames they are given.
//   - hevc_vaapi writes them too. hevc_nvenc, av1_nvenc, hevc_d3d12va and hevc_videotoolbox do not, or
//     not on every keyframe: the ffmpeg functions of the hardware encoders, hevc_vaapi's included, write
//     them in the file of every encode (see ffmpeg/README.md, The static metadata of the hardware
//     encoders).
//
// What was run for each is in BENCHMARKS.md, Static metadata through the encoders.
//
// # WHY NOT EVERY HARDWARE ENCODER
//
// The function of each writes them, av1_vaapi's included, but no encode of that one was read: what is
// written depends on how the encoder cuts its stream into packets, which is its own.
// ffmpeg.TestHardwareEncodersKeepHDRStaticMetadata reads it, for every encoder of the machine it runs
// on. An encoder it passes on, its part of the test run and not skipped, joins this list.
var hdrStaticEncoders = []ffmpeg.Encoder{ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI,
	ffmpeg.HEVCEncoderD3D12VA, ffmpeg.HEVCEncoderVideoToolbox, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc}

// hdrStaticMetadataRefusal refuses, for a PQ source, an encoder that is not one of
// hdrStaticEncoders: the output of every PQ source declares a content light level, the source's
// (data, see ffmpeg.FrameThenStream) or the one measured on its pictures (measured, see
// planLightLevel), and the mastering display the source declares. nil for an encoder of
// hdrStaticEncoders, those of AV1 included for a mastering display declared in part, which their output
// goes without (see leaveOutMasteringDisplay).
//
// # WHY EVERY PQ SOURCE
//
// A PQ source declaring no light level, or 0 and 0, gets the one measured on its pictures, so every
// PQ output declares one (0 and 0 only where no pixel is above 0 cd/m², decided after the encoder):
// an encoder losing it in some segments leaves a file whose light level changes from a keyframe to
// the next.
//
// Rejected: every encoder allowed and the difference warned of at the end, hours of encode for a
// warning.
func hdrStaticMetadataRefusal(what string, encoder ffmpeg.Encoder, data ffmpeg.HDRSideData, measured bool) error {
	names := func(encoders []ffmpeg.Encoder) string {
		var list []string
		for _, encoder := range encoders {
			list = append(list, string(encoder))
		}
		return strings.Join(list[:len(list)-1], ", ") + " or " + list[len(list)-1]
	}
	if slices.Contains(hdrStaticEncoders, encoder) {
		return nil
	}
	var declared []string
	if !data.MasteringDisplay.None() {
		declared = append(declared, "the mastering display")
	}
	if !measured {
		declared = append(declared, "the content light level")
	}
	carried := ""
	switch {
	case len(declared) > 0 && measured:
		carried = declared[0] + " it declares and the content light level measured on its pictures"
	case len(declared) > 0:
		carried = strings.Join(declared, " and ") + " it declares"
	default:
		carried = "the content light level measured on its pictures"
	}
	return fmt.Errorf("%s is coded with the PQ transfer, and its output declares %s on every keyframe, which was never checked on an encode of %s: use %s for this source (MANUAL.md, HDR sources, says how to check another)",
		what, carried, encoder, names(hdrStaticEncoders))
}

// leaveOutMasteringDisplay takes the mastering display of a source out of what its output is to declare, when it is
// declared in part and the encoder is one of AV1, and keeps the warning of it.
//
// A source may declare the primaries of its mastering display without its luminances, or the reverse. HEVC
// tells the missing ones by zeros, out of their range, which ffmpeg reads as not declared. AV1 has no such
// value: zeros would be primaries at 0,0, or a display of no light. Without a mastering display a player goes by
// the content light level, which every output declares, and by the pictures.
func (source *hdrSource) leaveOutMasteringDisplay(what string, encoder ffmpeg.Encoder) {
	declares, lacks := masteringDisplayInPart(encoder, source.sideData)
	if declares == "" {
		return
	}
	source.sideData.MasteringDisplay = nil
	source.masteringLeftOut = fmt.Sprintf("WARNING: %s declares the %s of its mastering display and not its %s, which an AV1 stream has no way to say: the output declares no mastering display. To keep it, use an HEVC encoder, or declare its %s in the file",
		what, declares, lacks, lacks)
}

// masteringDisplayInPart tells of a mastering display that encoder can not declare as data does, in part: what it
// declares of its primaries and its luminances, and what it lacks. Both empty for one declared whole, for none, and for
// an HEVC encoder.
func masteringDisplayInPart(encoder ffmpeg.Encoder, data ffmpeg.HDRSideData) (declares, lacks string) {
	display := data.MasteringDisplay
	switch {
	case !isAV1Encoder(encoder) || display.None() || display.HasPrimaries && display.HasLuminance:
		return "", ""
	case display.HasPrimaries:
		return "primaries", "luminances"
	}
	return "luminances", "primaries"
}

// isAV1Encoder tells the encoders of AV1 from those of HEVC.
func isAV1Encoder(encoder ffmpeg.Encoder) bool {
	return slices.Contains([]ffmpeg.Encoder{ffmpeg.AV1EncoderLibaom, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI}, encoder)
}

// dynamicMetadataWarning returns the warning of a PQ source carrying dynamic metadata its output
// does not carry, Dolby Vision (unless it is kept, see planDolbyVision) or HDR10+ (unless it is
// kept, see planHDR10Plus), empty for one carrying neither (and for an SDR source, whose side data
// are not read). Dolby Vision is told by the configuration record of the stream, else by the RPU of
// the first frame; HDR10+ by its side data on either, or by a suffix SEI NAL unit of the first
// packet of a file (hdr10PlusSuffix), which the warning says.
func (source hdrSource) dynamicMetadataWarning(what string) string {
	data := source.sideData
	if source.dolbyVisionKept() {
		data.DolbyVision, data.DolbyVisionRPU = nil, false
	}
	if source.hdr10PlusKept() {
		data.HDR10Plus = false
	}
	if source.hdr10PlusSuffix {
		data.HDR10Plus = true
	}
	dropped := dynamicMetadataDropped(data)
	if dropped == "" {
		return ""
	}
	warning := fmt.Sprintf("WARNING: %s carries %s, which the output does not carry: %s", what, dropped, source.outputDescription())
	if source.hdr10PlusSuffix {
		warning += " (the packet of its first keyframe carries its HDR10+ in a suffix SEI NAL unit alone, and sptenc keeps the HDR10+ of prefix SEI NAL units alone)"
	}
	return warning
}

// outputDescription says what the output of a PQ source is, by the dynamic metadata it is still to
// carry: HDR10, with HDR10+ and Dolby Vision profile 8.1 where they are kept.
func (source hdrSource) outputDescription() string {
	switch dv, hp := source.dolbyVisionKept(), source.hdr10PlusKept(); {
	case dv && hp:
		return "the output is HDR10, HDR10+ and Dolby Vision profile 8.1"
	case dv:
		return "the output is HDR10 and Dolby Vision profile 8.1"
	case hp:
		return "the output is HDR10 and HDR10+"
	}
	return "the output is HDR10, its base layer and static metadata"
}

// dynamicMetadataDropped says what a warning of HDR side data (data) names dropped: the dynamic
// metadata they carry (see dynamicMetadataCarried), "… dynamic metadata", followed by " and a Dolby
// Vision enhancement layer" where their configuration record declares one present
// (el_present_flag); empty when they carry no dynamic metadata.
//
// # WHY THE ENHANCEMENT LAYER IS NAMED
//
// A Dolby Vision profile 7 stream, the dual layer of UHD Blu-ray discs, held its enhancement layer in
// the very HEVC stream of its base layer in the remux measured (NAL units of type 63, beside the
// RPU's of type 62; whether every profile 7 source, a disc's own transport stream among them, holds
// it there was not run), and ffmpeg's HEVC decoder outputs the base layer alone: encode of an excerpt
// of that remux, its record declaring el_present_flag 1, gave an output holding no NAL unit of either
// type. The
// enhancement layer is picture data a Dolby Vision display uses, not metadata: "dynamic metadata"
// alone would not say it is gone. Profile 8 and the others declare no enhancement layer and their
// warning is unchanged. The tag (see hdrSource.droppedDynamicMetadata) still names Dolby Vision
// alone: the enhancement layer goes with it.
func dynamicMetadataDropped(data ffmpeg.HDRSideData) string {
	carried := dynamicMetadataCarried(data)
	if carried == "" {
		return ""
	}
	dropped := carried + " dynamic metadata"
	if data.DolbyVision != nil && data.DolbyVision.ELPresent {
		dropped += " and a Dolby Vision enhancement layer"
	}
	return dropped
}

// dynamicMetadataCarried says which dynamic metadata HDR side data carry, as the warnings name them:
// "Dolby Vision (profile 7, compatibility 6)", told by a configuration record, else "Dolby Vision
// (an RPU, no configuration record)", then "HDR10+", joined by "and"; empty when they carry none.
func dynamicMetadataCarried(data ffmpeg.HDRSideData) string {
	var carried []string
	switch {
	case data.DolbyVision != nil:
		carried = append(carried, fmt.Sprintf("Dolby Vision (profile %d, compatibility %d)",
			data.DolbyVision.Profile, data.DolbyVision.BLCompatibilityID))
	case data.DolbyVisionRPU:
		carried = append(carried, "Dolby Vision (an RPU, no configuration record)")
	}
	if data.HDR10Plus {
		carried = append(carried, "HDR10+")
	}
	return strings.Join(carried, " and ")
}

// originalDynamicMetadataWarning returns the warning of the original file of a pre-split directory
// of PQ segments (what names it) carrying dynamic metadata sptenc does not carry, Dolby Vision or
// HDR10+, read from it (see readOriginalDynamicMetadata); empty when it carries neither.
func (source hdrSource) originalDynamicMetadataWarning(what string) string {
	dropped := dynamicMetadataDropped(source.original)
	if dropped == "" {
		return ""
	}
	return fmt.Sprintf("WARNING: %s carries %s, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments",
		what, dropped)
}

// readOriginalDynamicMetadata reads the HDR side data of the original file of a pre-split directory
// of PQ segments (path, probed as stats), its first keyframe's then its stream's (see
// fileHDRSideData), for the Dolby Vision and HDR10+ dynamic metadata the output does not carry. What
// can not be read is a warning printed to w, the read giving nothing: an original whose video is a
// cover alone is not read. The error is the cancellation of the run alone (see countCancelled).
//
// # WHY THE ORIGINAL FILE, AND WHY A WARNING
//
// A directory made by split holds segments cut from an FFV1 master, which carries neither (see
// masterDynamicMetadataWarning), and an upscaler's segments are new pictures: their first segment
// says nothing of what the source carried, where encode of the source file warns of both and tags
// them. The original file is probed already, for its frame rate and the remux; reading its first
// keyframe is one more ffprobe start, for a directory of PQ segments alone. It may be another
// version of the content, only there for its audio and subtitles: what it carries is said, under
// its name, never refused.
func readOriginalDynamicMetadata(ctx context.Context, w io.Writer, path string, stats ffmpeg.FFProbeStats, debug bool) (data ffmpeg.HDRSideData, err error) {
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		return
	}
	if data, err = fileHDRSideData(ctx, path, video, debug); err != nil {
		if countCancelled(ctx, err) {
			return
		}
		fmt.Fprintf(w, "WARNING: the HDR metadata of the original file %s can not be read, whether it carries Dolby Vision or HDR10+ dynamic metadata is unknown: %s\n",
			shellescape.Quote(filepath.Base(path)), err)
		return ffmpeg.HDRSideData{}, nil
	}
	return
}

// masterDynamicMetadataWarning returns the warning of master and split for a source (path, its
// video stream video) declaring the PQ transfer and carrying Dolby Vision or HDR10+ dynamic
// metadata, which the master they write (written, "the master" or what split makes of it) does not
// carry, read as encode reads a source (see fileHDRSideData); empty for one carrying neither. A
// source declaring another transfer is not read: master and split make the calls they always made
// for it. What can not be read is a warning of its own; the error is the cancellation of the run
// alone (see countCancelled).
//
// # WHY THEY SAY IT
//
// The FFV1 master keeps neither, and nothing after it can bring them back: a libx265 clip given
// HDR10+ (dhdr10-info) carries it on its 12 frames and its master on none, the master's stream
// still declaring PQ (ffmpeg's master build of 2026-12, N-130592), and the master of an excerpt of
// a Dolby Vision profile 7 UHD Blu-ray remux carries the mastering display and the light level on
// its frames, no RPU, and no configuration record in its Matroska (same build). encode of the source
// warns of what it drops and tags it, encode of a directory split made warns from the original file
// it is given (see readOriginalDynamicMetadata): master and split, whose output is read by no other
// step of sptenc that could tell, say it when they drop it. A warning: the static metadata go
// through, and the base layer is what encode takes of such a source.
func masterDynamicMetadataWarning(ctx context.Context, path string, video *ffmpeg.FFProbeBinaryStream, written string, debug bool) (string, error) {
	if video.ColorTransfer != "smpte2084" {
		return "", nil
	}
	name := shellescape.Quote(filepath.Base(path))
	data, err := fileHDRSideData(ctx, path, video, debug)
	if err != nil {
		if countCancelled(ctx, err) {
			return "", err
		}
		return fmt.Sprintf("WARNING: the HDR metadata of %s can not be read, whether it carries Dolby Vision or HDR10+ dynamic metadata, which %s does not carry, is unknown: %s",
			name, written, err), nil
	}
	dropped := dynamicMetadataDropped(data)
	if dropped == "" {
		return "", nil
	}
	return fmt.Sprintf("WARNING: %s carries %s, which %s does not carry", name, dropped, written), nil
}

// alphaPixelFormats are ffprobe's names of the pixel formats holding an alpha channel, without their
// byte order: those ffprobe -show_pixel_formats gives an alpha flag (ffmpeg 9.1), but pal8. That one, a
// palette, as PNG can hold, has the flag whether or not a colour of the palette is transparent: the
// warning would come with files that have no transparency at all.
var alphaPixelFormats = []string{
	"abgr", "argb", "bgra", "bgra64", "rgba", "rgba64", "rgba128", "rgbaf16", "rgbaf32",
	"gbrap", "gbrap10", "gbrap12", "gbrap14", "gbrap16", "gbrap32", "gbrapf16", "gbrapf32",
	"ya8", "ya16", "yaf16", "yaf32",
	"yuva420p", "yuva420p9", "yuva420p10", "yuva420p16",
	"yuva422p", "yuva422p9", "yuva422p10", "yuva422p12", "yuva422p16",
	"yuva444p", "yuva444p9", "yuva444p10", "yuva444p12", "yuva444p16",
	"ayuv", "ayuv64", "uyva", "vuya",
}

// hasAlpha reports whether a video stream declares an alpha channel: by its pixel format, or by its tag
// alpha_mode (ALPHA_MODE in Matroska), which VP8 and VP9 streams carry, their alpha being a second stream
// inside their packets that ffprobe's pixel format does not tell of. An alpha layer of HEVC is not told:
// its decoded frames alone show it.
func hasAlpha(video *ffmpeg.FFProbeBinaryStream) bool {
	for name, value := range video.Tags {
		if strings.EqualFold(name, "alpha_mode") && value == "1" {
			return true
		}
	}
	return slices.Contains(alphaPixelFormats, strings.TrimSuffix(strings.TrimSuffix(video.PixFmt, "le"), "be"))
}

// warnAlpha says that the video of what is written from (what, "the source" and its name or the first
// segment and its own; video its stream, never a cover) has an alpha channel, which neither the master
// nor an encode holds: its colours are kept, any transparency is not. It is a warning, the pictures
// without their transparency being those every encoder here can hold. That the alpha is transparent
// anywhere is not looked for, the pictures alone telling it.
func warnAlpha(w io.Writer, what string, video *ffmpeg.FFProbeBinaryStream) {
	if hasAlpha(video) {
		fmt.Fprintf(w, "WARNING: the video of %s has an alpha channel: any transparency it holds is not kept\n", what)
	}
}

// fileHDRSideData reads the HDR side data of a file whose video stream is video, as checkHDRSource
// reads a source's: its first keyframe's mastering display and light level first, its stream's
// filling in, its stream's Dolby Vision configuration record (see ffmpeg.FrameThenStream).
func fileHDRSideData(ctx context.Context, path string, video *ffmpeg.FFProbeBinaryStream, debug bool) (data ffmpeg.HDRSideData, err error) {
	file, err := readFileHDR(ctx, video, firstFrameSideData(path, debug))
	if err != nil {
		return data, err
	}
	return file.decoded(), nil
}

// fileHDR is the HDR side data of a file in the two places a file holds them: its stream's, which
// its container declares, and its first keyframe's, which its bitstream holds and its container's
// fill in where the bitstream holds none (see ffmpeg.FirstFrameSideData).
type fileHDR struct {
	stream, frame ffmpeg.HDRSideData
}

// decoded is what the file decodes as, its first frame's values then its stream's (see
// ffmpeg.FrameThenStream).
func (file fileHDR) decoded() ffmpeg.HDRSideData {
	return ffmpeg.FrameThenStream(file.frame, file.stream)
}

// readFileHDR reads the HDR side data of a file whose video stream is video: its stream's, then its
// first frame's, given by firstFrame. What can not be read is said with where: "its stream: …", "its
// first frame: …"; the error of firstFrame is returned as it is.
func readFileHDR(ctx context.Context, video *ffmpeg.FFProbeBinaryStream,
	firstFrame func(context.Context) (ffmpeg.FFProbeFrame, error)) (file fileHDR, err error) {
	if file.stream, err = ffmpeg.ReadHDRSideData(video.SideDataList); err != nil {
		return fileHDR{}, fmt.Errorf("its stream: %w", err)
	}
	frame, err := firstFrame(ctx)
	if err != nil {
		return fileHDR{}, err
	}
	if file.frame, err = ffmpeg.ReadHDRSideData(frame.SideDataList); err != nil {
		return fileHDR{}, fmt.Errorf("its first frame: %w", err)
	}
	return file, nil
}

// readOnce returns read made to read once: its first call reads, with the context it is given, and
// every call returns what that read returned, an error included. For the first frame of the first
// segment of a pre-split directory, which probePreSplitSegments compares with the others and
// checkHDRSource reads for the run, within one run and one context.
func readOnce(read func(context.Context) (ffmpeg.FFProbeFrame, error)) func(context.Context) (ffmpeg.FFProbeFrame, error) {
	var (
		once  sync.Once
		frame ffmpeg.FFProbeFrame
		err   error
	)
	return func(ctx context.Context) (ffmpeg.FFProbeFrame, error) {
		once.Do(func() { frame, err = read(ctx) })
		return frame, err
	}
}

// vmafPQ returns what setupVMAF is told of the pictures of a PQ source (see vmafPQ): the banding
// read with the PQ transfer, and the source's colours, its declared range, primaries, transfer and
// matrix. An RGB source declares the matrix it is converted with (rgbMatrix, see sourceYUVMatrix),
// in the limited range its conversion writes (see ffmpeg.RGBToYUVFilter). The zero value for an
// SDR source.
func (source hdrSource) vmafPQ(stream *ffmpeg.FFProbeBinaryStream, rgbMatrix ffmpeg.YUVMatrix) vmafPQ {
	if !source.pq {
		return vmafPQ{}
	}
	colors := declaredColors(stream)
	pq := vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Range: colors.Range, Primaries: colors.Primaries,
		Transfer: colors.Transfer, Matrix: colors.Matrix}}
	if rgbMatrix != "" {
		pq.colors.Range, pq.colors.Matrix = "tv", string(rgbMatrix)
	}
	return pq
}

// describeHDRTransfer names an HDR transfer as a sentence does, with the name it goes by: "the
// smpte2084 transfer (PQ)", "the arib-std-b67 transfer (HLG)".
func describeHDRTransfer(transfer string) string {
	switch transfer {
	case "smpte2084":
		return describeColor("transfer", transfer) + " (PQ)"
	case "arib-std-b67":
		return describeColor("transfer", transfer) + " (HLG)"
	default:
		return describeColor("transfer", transfer)
	}
}

// sourceYUVMatrix returns the matrix an RGB source is converted to YUV with, and says so (see
// rgbInputMatrix), the empty matrix for a source that is not RGB, which no step converts.
func sourceYUVMatrix(cmd *cli.Command, out io.Writer, stream *ffmpeg.FFProbeBinaryStream) (matrix ffmpeg.YUVMatrix, err error) {
	if !ffmpeg.IsRGBPixelFormat(stream.PixFmt) {
		if cmd.String(rgbMatrixFlagName) != "" {
			fmt.Fprintf(out, "WARNING: --%s has no effect: the source is not RGB (%s)\n", rgbMatrixFlagName, stream.PixFmt)
		}
		return
	}
	return rgbInputMatrix(cmd, out, stream, "source", "")
}

// rgbInputMatrix returns the matrix an RGB input, named what in the messages, is converted to YUV
// with, and says so: the one forced with the RGB matrix flag, the one its primaries call for
// otherwise (see ffmpeg.YUVMatrix). An input declaring other primaries, or none, is refused unless
// the flag is set: a guessed matrix would be declared as a fact by the master and every encode of
// it.
//
// siting is how the conversion sites the chroma, as the announcement says it: empty for the left,
// encode's (see ffmpeg.RGBToYUVFilter).
func rgbInputMatrix(cmd *cli.Command, out io.Writer, stream *ffmpeg.FFProbeBinaryStream, what, siting string) (matrix ffmpeg.YUVMatrix, err error) {
	var origin string
	if forced := ffmpeg.YUVMatrix(cmd.String(rgbMatrixFlagName)); forced != "" {
		matrix, origin = forced, "forced by --"+rgbMatrixFlagName
	} else {
		primaries := stream.ColorPrimaries
		if primaries == "" {
			primaries = "unknown"
		}
		var known bool
		if matrix, known = ffmpeg.YUVMatrixFromPrimaries(stream.ColorPrimaries); !known {
			err = fmt.Errorf("the %s is RGB (%s) with %s primaries: sptenc can not tell which matrix to convert it to YUV with, set it with --%s (%s, %s or %s)",
				what, stream.PixFmt, primaries, rgbMatrixFlagName, ffmpeg.YUVMatrixBT709, ffmpeg.YUVMatrixBT2020NC, ffmpeg.YUVMatrixBT601)
			return
		}
		origin = "of its " + primaries + " primaries"
	}
	announceRGBConversion(out, what, stream.PixFmt, matrix, origin, siting)
	return
}

// announceRGBConversion says how an RGB input, named what, is converted to YUV: with which matrix,
// where the matrix comes from (origin), and where the chroma is sited (siting, the left when empty).
func announceRGBConversion(out io.Writer, what, pixFmt string, matrix ffmpeg.YUVMatrix, origin, siting string) {
	if siting == "" {
		siting = "left chroma siting"
	}
	fmt.Fprintf(out, "RGB %s (%s): converted to YUV with the %s matrix %s, in limited range with %s (see MANUAL.md, RGB sources)\n",
		what, pixFmt, matrix, origin, siting)
}

// resolveVMAFModel returns the VMAF model of a run and tells the user which one and why: the
// one forced with the model flag, warned about when it is made for another display than the
// one of the source resolution (it is the point of forcing it: a 1440p source judged as 4K, 4K
// content meant for 1080p screens), said unknown when sptenc does not know it (a model newer
// than sptenc), and warned about when it is a v0 one (see ffmpeg.VMAFV0Models); the one of the
// source resolution otherwise (see ffmpeg.SelectVMAFModel), of the HDR family for a source coded
// with the PQ transfer (pq: the source of an encode, see checkHDRSource; the files of vmaf, see
// vmafHDRModelRun), of the SDR one otherwise.
func resolveVMAFModel(cmd *cli.Command, out io.Writer, stream *ffmpeg.FFProbeBinaryStream, pq bool) ffmpeg.VMAFModel {
	if forced := cmd.String(vmafModelFlagName); forced != "" {
		model := ffmpeg.VMAFModel(forced)
		switch mismatch := model.ResolutionMismatch(stream.Height); {
		case mismatch != "":
			fmt.Fprintf(out, "WARNING: VMAF model %s forced by --%s: %s\n", model, vmafModelFlagName, mismatch)
		case model.Description() == "":
			fmt.Fprintf(out, "VMAF model %s forced by --%s: sptenc does not know this model, its viewing condition and its scale are yours to check\n",
				model, vmafModelFlagName)
		default:
			fmt.Fprintf(out, "VMAF model %s forced by --%s (%s)\n", model, vmafModelFlagName, model.Description())
		}
		if model.IsV0() {
			fmt.Fprintf(out, "WARNING: %s is a VMAF v0 model: it measures luma only and does not see banding (see MANUAL.md, What VMAF sees, and what it does not)\n", model)
		}
		return model
	}
	// vmaf scores two PQ files with the HDR model (see vmafHDRModelRun), any other HDR file with an
	// SDR model, and says so (see hdrWarning)
	model := ffmpeg.SelectVMAFModel(stream.Height, pq)
	fmt.Fprintf(out, "VMAF model %s selected for the %dp source (%s), use --%s to force another one\n",
		model, stream.Height, model.Description(), vmafModelFlagName)
	return model
}

// checkLibVMAF verifies before anything starts that the ffmpeg build can score with VMAF: the
// libvmaf filter is there and it knows the model of the run (the one forced with the model
// flag, the 1080p one otherwise: the v1 models come together, one of them is enough to tell
// the libvmaf version). A model libvmaf does not know surfaces mid-run otherwise, once the
// master and the first segment have been produced. The probe runs at 1080p, the size the
// models are made for: the size of the source is checked once it is known (see
// checkVMAFPictures). The probe report goes to the temporary directory of the command.
//
// The context returned tells whether a forced model sptenc does not know is an HDR one (see
// vmafModelIsHDR), for the run to score with it: the command's Before returns it to its Action.
//
// # WHY A FORCED MODEL IS PROBED AGAIN ON PQ PICTURES
//
// The probe's pictures declare no colours: the SDR models score them, the HDR models refuse them
// ("requires source colorimetry", ffmpeg's master build of 2026-12, N-130592), converting their
// pictures from the colours they declare (see ffmpeg.VMAFColors). A forced model libvmaf refuses
// them for is probed again on pictures declaring the colours of HDR10 (see
// ffmpeg.VMAFHDRProbeColors), and taken for an HDR model when that passes: which pictures a model
// takes is libvmaf's to tell, not a prefix of its name, and a model released after sptenc is
// classified so. A forced model scoring the first pictures is an SDR one. An HDR model sptenc
// knows that libvmaf does not know is said with what the HDR models need (see
// ffmpeg.VMAFHDRModelError).
func checkLibVMAF(ctx context.Context, cmd *cli.Command) (context.Context, error) {
	filters, err := ffmpeg.GetFilters(ctx)
	if err != nil {
		return ctx, fmt.Errorf("failed to list ffmpeg filters: %w", err)
	}
	if !filters.HasLibVMAF() {
		return ctx, errors.New("libvmaf is not available in this ffmpeg build; run 'sptenc check' to see available filters")
	}
	model := ffmpeg.VMAFModelFHD
	forced := cmd.String(vmafModelFlagName)
	if forced != "" {
		model = ffmpeg.VMAFModel(forced)
	}
	if _, err = ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
		Model:     model,
		Measures:  ffmpeg.VMAFMeasures{Original: true},
		ReportDir: cmd.String(tmpDirFlagName),
	}); err != nil {
		switch {
		case errors.Is(err, ffmpeg.ErrVMAFColorimetry) && forced != "":
			// only an HDR model refuses pictures declaring no colours: on PQ pictures then
			if _, err = ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
				Model:     model,
				Measures:  ffmpeg.VMAFMeasures{Original: true},
				HDRModel:  true,
				Colors:    ffmpeg.VMAFHDRProbeColors,
				ReportDir: cmd.String(tmpDirFlagName),
			}); err != nil {
				return ctx, fmt.Errorf("the VMAF model %s forced by --%s refuses pictures declaring no colours, as an HDR model does, and %w",
					model, vmafModelFlagName, ffmpeg.VMAFHDRModelError(ffmpeg.VMAFHDRProbeColors, err))
			}
			return context.WithValue(ctx, hdrModelKey{}, model), nil
		case errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) && model.IsHDR():
			return ctx, fmt.Errorf("the VMAF model %s forced by --%s: %w", model, vmafModelFlagName, ffmpeg.VMAFHDRModelError(ffmpeg.VMAFHDRProbeColors, err))
		case errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) && forced != "":
			return ctx, fmt.Errorf("the libvmaf of this ffmpeg build does not know the VMAF model %s forced by --%s: check its name, or the version of libvmaf (run 'sptenc check' for details)",
				model, vmafModelFlagName)
		case errors.Is(err, ffmpeg.ErrVMAFModelUnavailable):
			return ctx, fmt.Errorf("the libvmaf of this ffmpeg build does not know the VMAF model %s: sptenc needs ffmpeg built against libvmaf 3.2.0 or newer (run 'sptenc check' for details)", model)
		default:
			return ctx, fmt.Errorf("libvmaf check failed: %w", err)
		}
	}
	return ctx, nil
}

// hdrModelKey is the key of the forced model checkLibVMAF classified as an HDR one in the context
// of a command (see vmafModelIsHDR).
type hdrModelKey struct{}

// vmafModelIsHDR reports whether a model is an HDR one: one sptenc knows to be (see
// ffmpeg.VMAFModel.IsHDR), or the forced model checkLibVMAF found to refuse pictures declaring no
// colours and to score PQ ones, in the context of the command.
func vmafModelIsHDR(ctx context.Context, model ffmpeg.VMAFModel) bool {
	classified, _ := ctx.Value(hdrModelKey{}).(ffmpeg.VMAFModel)
	return model.IsHDR() || (classified != "" && classified == model)
}

// vmafSetup is how a run scores the encodes of its segments, decided once its VMAF model is known
// (see setupVMAF).
type vmafSetup struct {
	model      ffmpeg.VMAFModel
	hdr        bool              // the model is an HDR one (see vmafModelIsHDR)
	modelCAMBI bool              // the model feeds on CAMBI (see ffmpeg.VMAFCAMBIProbe)
	score      ffmpeg.VMAFScore  // the score the VMAF thresholds gate
	cambi      core.CAMBIChecker // the CAMBI gate, off (its zero value) for a command that gates nothing
	// reportBanding tells whether the final pass measures the banding (see finalMeasures): when
	// the CAMBI gate is on, or for the vmaf command, which gates nothing, when the model feeds on
	// CAMBI. A model without CAMBI and no gate reports as sptenc v0.1.0 did: nothing about banding.
	reportBanding bool
	// bandingPQ makes the banding of the run read with the PQ transfer (see
	// ffmpeg.VMAFComputeConfig.BandingPQ).
	bandingPQ bool
	// tags are what the pictures of the run's probes declare: the source's colours, its range
	// included (see ffmpeg.VMAFProbeConfig.Colors), empty for a run scoring its pictures as SDR ones.
	tags ffmpeg.VMAFColors
	// relabel is what both inputs of the run's passes are relabelled with: the source's primaries,
	// transfer and matrix, each input keeping its own range (see ffmpeg.VMAFComputeConfig.Relabel).
	relabel ffmpeg.VMAFRelabel
}

// vmafPQ is what setupVMAF is told of the pictures of a run beyond what SDR pictures need, its zero
// value a run scoring SDR pictures: bandingPQ reads the banding with the PQ transfer, for pictures
// coded with it; colors are the source's declared primaries, transfer and matrix (the matrix of the
// conversion of an RGB source), and its range when it declares one, empty for pictures whose colours
// the passes relabel unspecified (see ffmpeg.VMAFComputeConfig.Relabel). The two are apart: an HDR
// model needs the colours, whatever transfer the banding is read with.
type vmafPQ struct {
	bandingPQ bool
	colors    ffmpeg.VMAFColors
}

// finalMeasures returns the measures of the final pass, over the whole video (the final VMAF of an
// encode, the vmaf command): the gated score, the other score of a model fed with CAMBI, and the
// banding when the run reports it.
func (vs vmafSetup) finalMeasures() ffmpeg.VMAFMeasures {
	measures := vs.scoreMeasures(vs.reportBanding)
	if vs.modelCAMBI {
		measures.Fidelity, measures.Original = true, true
	}
	return measures
}

// scoreMeasures returns the measures of a pass computing the gated score, and the banding the
// encode added when banding is set.
func (vs vmafSetup) scoreMeasures(banding bool) ffmpeg.VMAFMeasures {
	return ffmpeg.VMAFMeasures{
		Fidelity: vs.score == ffmpeg.VMAFScoreFidelity,
		Original: vs.score == ffmpeg.VMAFScoreOriginal,
		Banding:  banding,
	}
}

// cachesOriginalScore reports whether the QP statistics of the run are the ones of the model's
// original score, which a cache keeps apart (see core.NewStatsCacheHistory): the score gated is
// the original one, and it is not the model's fidelity score (the model feeds on CAMBI).
func (vs vmafSetup) cachesOriginalScore() bool {
	return vs.modelCAMBI && vs.score == ffmpeg.VMAFScoreOriginal
}

// passes returns every kind of libvmaf pass the run makes (see checkVMAFPictures): the gated score
// (the VMAF search), with the CAMBI gate on the banding alone (at the QP of the VMAF search) and
// both at once (the walk below it, see core.QPSearchConfig.CAMBIAuditor), and the final pass (see
// finalMeasures). A run with an HDR model never measures a score and the banding in one pass (see
// ffmpeg.VMAFCompute): each kind holding both is the two passes it runs, the scores then the
// banding.
func (vs vmafSetup) passes() []ffmpeg.VMAFMeasures {
	kinds := []ffmpeg.VMAFMeasures{vs.scoreMeasures(false)}
	if vs.cambi.Enabled() {
		kinds = append(kinds, ffmpeg.VMAFMeasures{Banding: true}, vs.scoreMeasures(true))
	}
	kinds = append(kinds, vs.finalMeasures())
	var passes []ffmpeg.VMAFMeasures
	for _, kind := range kinds {
		split := []ffmpeg.VMAFMeasures{kind}
		if vs.hdr && kind.Banding && (kind.Fidelity || kind.Original) {
			scores := kind
			scores.Banding = false
			split = []ffmpeg.VMAFMeasures{scores, {Banding: true}}
		}
		for _, pass := range split {
			if !slices.Contains(passes, pass) {
				passes = append(passes, pass)
			}
		}
	}
	return passes
}

// setupVMAF decides how a run scores the encodes of its segments, now that its VMAF model is
// known, and says so: whether the model feeds on CAMBI, probed for real (see
// ffmpeg.VMAFCAMBIProbe), the score the VMAF thresholds gate, and for a command that gates (gate
// set: encode) the CAMBI gate (see resolveCAMBIGate). It then checks that libvmaf runs
// every pass of the run on pictures of the source's size (see checkVMAFPictures), before any long
// step. A run given the source's colours (pq, see vmafPQ) probes pictures declaring them: an HDR
// model refuses pictures declaring none, and libvmaf does not take every value, which is then refused
// here (see ffmpeg.VMAFHDRModelError).
//
// # WHY AN HDR MODEL IS REFUSED TO A RUN GIVEN NO COLOURS
//
// An HDR model converts both pictures from the colours they declare, which the passes of a run
// given none relabel unspecified (see ffmpeg.VMAFCompute): such a run would fail at its first VMAF
// pass, after its master, where it is refused here, before any long step. encode gives the colours of
// a PQ source, vmaf those of its reference whatever their transfer when its model is an HDR one (see
// setupVMAFHDRModel).
//
// # WHY ENCODE REFUSES A MODEL OF THE OTHER FAMILY
//
// For a command that gates (encode), the family of the model must be the source's: an HDR model for
// a PQ source, given its colours (pq), an SDR one otherwise (see checkHDRSource, which refuses a
// model sptenc knows before this runs). A forced model sptenc does not know was classified by
// libvmaf (see checkLibVMAF) and is refused here, before any probe: an SDR model scores PQ pictures
// as SDR ones, without a word, and the scores of an encode would be those.
//
// # WHY FIDELITY BY DEFAULT
//
// The thresholds gate what the encoder did, and a model fed with CAMBI also scores the banding
// the source already has (see ffmpeg.VMAFScore): fidelity takes it out. A model without CAMBI has
// a single score, which is its fidelity score: nothing to take out, nothing to say. The original
// score is for comparisons with published v1 figures (see vmafOriginalFlagName): with a model
// without CAMBI, it is the same score, and the flag only earns a warning.
func setupVMAF(ctx context.Context, cmd *cli.Command, out io.Writer, model ffmpeg.VMAFModel,
	stream *ffmpeg.FFProbeBinaryStream, gate bool, pq vmafPQ) (setup vmafSetup, err error) {
	setup.model = model
	setup.hdr = vmafModelIsHDR(ctx, model)
	setup.bandingPQ, setup.tags = pq.bandingPQ, pq.colors
	setup.relabel = ffmpeg.VMAFRelabel{Primaries: pq.colors.Primaries, Transfer: pq.colors.Transfer, Matrix: pq.colors.Matrix}
	// a model sptenc knows to be of the other family is refused to encode before (see
	// checkHDRSource), and is said so here too; one it does not know, libvmaf classified (see
	// checkLibVMAF)
	family := "is an HDR model, made for pictures coded with the PQ transfer"
	if model.Description() == "" {
		family = "refuses pictures declaring no colours and scores PQ ones, as an HDR model does"
	}
	switch pqPictures := setup.tags != (ffmpeg.VMAFColors{}); {
	case setup.hdr && !pqPictures && gate:
		err = fmt.Errorf("the VMAF model %s %s, and the source does not declare the PQ transfer: an SDR model scores it (%s for its height)",
			model, family, ffmpeg.SelectVMAFModel(stream.Height, false))
		return
	case setup.hdr && !pqPictures:
		err = fmt.Errorf("the VMAF model %s is an HDR model, made for pictures coded with the PQ transfer: this run scores its pictures as SDR ones", model)
		return
	case !setup.hdr && pqPictures && gate:
		family = "is an SDR model"
		if model.Description() == "" {
			family = "scores pictures declaring no colours, as an SDR model does"
		}
		err = fmt.Errorf("the VMAF model %s %s, whose scores on HDR pictures are not meaningful, and the source declares %s: an HDR model scores it (%s for its height)",
			model, family, describeHDRTransfer(setup.tags.Transfer), ffmpeg.SelectVMAFModel(stream.Height, true))
		return
	}
	if setup.modelCAMBI, err = ffmpeg.VMAFCAMBIProbe(ctx, ffmpeg.VMAFCAMBIProbeConfig{
		Model:     model,
		Colors:    setup.tags,
		ReportDir: cmd.String(tmpDirFlagName),
	}); err != nil {
		switch {
		case setup.hdr && gate:
			err = fmt.Errorf("the VMAF model %s can not score this source: %w", model, ffmpeg.VMAFHDRModelError(setup.tags, err))
			return
		case setup.hdr:
			// the vmaf command, which compares two files: the colours probed are the reference's
			err = fmt.Errorf("the VMAF model %s can not score the reference: %w", model, ffmpeg.VMAFHDRFileError("the reference", setup.tags, err))
			return
		}
		err = fmt.Errorf("failed to tell whether the VMAF model %s feeds on CAMBI: %w", model, err)
		return
	}
	setup.score = ffmpeg.VMAFScoreFidelity
	switch original := cmd.Bool(vmafOriginalFlagName); {
	case setup.modelCAMBI && original:
		setup.score = ffmpeg.VMAFScoreOriginal
		lead, against := "Scoring with the original score", "the reference already has counts against the distorted video"
		if gate {
			lead, against = "The VMAF thresholds gate the original score", "the source already has counts against every encode"
		}
		fmt.Fprintf(out, "%s of %s (--%s), its banding feature (CAMBI) included: the banding %s (see MANUAL.md, Fidelity and banding)\n",
			lead, model, vmafOriginalFlagName, against)
	case setup.modelCAMBI:
		lead := "Scoring fidelity"
		if gate {
			lead = "The VMAF thresholds gate fidelity"
		}
		// hdr_vmaf_v1.1.8_3d0h scores smooth pictures below 100 against themselves (99.45963 on the
		// banded gradient of ffmpeg.VMAFCAMBIProbe declaring PQ's colours, ffmpeg's master build of
		// 2026-12, N-130592), where hdr_vmaf_v1.1.8_1d5h_2160 scores 100: no claim of 100 for an HDR
		// model
		if setup.hdr {
			fmt.Fprintf(out, "%s: the score of %s with its banding feature (CAMBI) set to zero (see MANUAL.md, HDR sources)\n",
				lead, model)
		} else {
			fmt.Fprintf(out, "%s: the score of %s with its banding feature (CAMBI) set to zero, 100 for the source against itself (see MANUAL.md, Fidelity and banding)\n",
				lead, model)
		}
	case original:
		verb := "reports"
		if gate {
			verb = "gates on"
		}
		fmt.Fprintf(out, "WARNING: --%s has no effect with %s: this model has no CAMBI term, so the score sptenc %s is already its original one\n",
			vmafOriginalFlagName, model, verb)
	}
	if gate {
		if setup.cambi, err = resolveCAMBIGate(cmd, setup.modelCAMBI); err != nil {
			return
		}
		if setup.cambi.Enabled() {
			// The scale is CAMBI's, the banding of a picture: the thresholds apply to how much higher the
			// encode rates than its source, signed as the rises they are (describeCAMBIGate), or next to
			// the legend of the scale they would read as limits on the rating itself
			fmt.Fprintf(out, "The banding the encoder adds is gated too, frame by frame how much higher the encode rates than its source on CAMBI's scale (0 = no banding, ~5 = slightly annoying): %s\n",
				describeCAMBIGate(setup.cambi))
		}
		setup.reportBanding = setup.cambi.Enabled()
	} else {
		setup.reportBanding = setup.modelCAMBI
	}
	err = checkVMAFPictures(ctx, cmd, setup, stream)
	return
}

// resolveCAMBIGate returns the CAMBI gate of a run out of the CAMBI flags: on by default with a
// model feeding on CAMBI, off with both thresholds at -1.
//
// # WHY OFF BY DEFAULT WITH A MODEL WITHOUT CAMBI
//
// sptenc selects models feeding on CAMBI. A model without it (a v0 one) is forced to score as the
// published VMAF anchors were measured, or as sptenc v0.1.0 did: its default is v0.1.0's, no
// banding measured, printed, tagged nor cached. A CAMBI threshold turns the gate on for any model,
// the banding feature needing nothing from the model: then it is the gate with its thresholds, the
// defaults included.
func resolveCAMBIGate(cmd *cli.Command, modelCAMBI bool) (gate core.CAMBIChecker, err error) {
	mean, max := cmd.Float64(cambiMeanFlagName), cmd.Float64(cambiMaxFlagName)
	if !modelCAMBI && !(cmd.IsSet(cambiMeanFlagName) && mean != core.CAMBIOffValue) &&
		!(cmd.IsSet(cambiMaxFlagName) && max != core.CAMBIOffValue) {
		return // no threshold asked for: the gate stays off
	}
	if gate, err = core.NewCAMBIChecker(mean, max); err != nil {
		err = fmt.Errorf("invalid CAMBI thresholds: %w", err)
	}
	return
}

// describeCAMBIGate returns the active thresholds of a CAMBI gate, in words.
func describeCAMBIGate(gate core.CAMBIChecker) string {
	thresholds := gate.Thresholds()
	mean, hasMean := thresholds["mean"]
	max, hasMax := thresholds["max"]
	switch {
	case hasMean && hasMax:
		return fmt.Sprintf("at most +%s on average over the frames of a segment, and +%s on its worst frame",
			strconv.FormatFloat(mean, 'f', -1, 64), strconv.FormatFloat(max, 'f', -1, 64))
	case hasMean:
		return fmt.Sprintf("at most +%s on average over the frames of a segment", strconv.FormatFloat(mean, 'f', -1, 64))
	case hasMax:
		return fmt.Sprintf("at most +%s on the worst frame of a segment", strconv.FormatFloat(max, 'f', -1, 64))
	default:
		return "off"
	}
}

// checkVMAFPictures verifies, once the source is known and before any long step, that libvmaf
// runs every kind of pass of the run on pictures of the size it is decoded to (see vmafSetup.passes). Below a
// minimum size libvmaf writes no report, or one without some metrics, and that minimum depends on
// the model, on the aspect ratio and on the pass (see ffmpeg.VMAFProbeConfig): two frames of that
// very size go through each pass for real rather than being held against a fixed floor. The sizes
// where what libvmaf does depends on its build are refused by the probe itself, with an error
// naming the cause (ffmpeg.ErrVMAFCAMBIWindow, ffmpeg.ErrVMAFPicturesTooSmall), and so are the
// pictures libvmaf refuses to scale to the display of an HDR model, with libvmaf's reason
// (ffmpeg.ErrVMAFDisplayLimit). Refused later,
// the source would fail at its first VMAF, or at its first banding measure, after the master and a
// first encode.
func checkVMAFPictures(ctx context.Context, cmd *cli.Command, setup vmafSetup, stream *ffmpeg.FFProbeBinaryStream) error {
	width, height := stream.DecodedSize()
	for _, measures := range setup.passes() {
		if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
			Model:      setup.model,
			ModelCAMBI: setup.modelCAMBI,
			Measures:   measures,
			Width:      width,
			Height:     height,
			HDRModel:   setup.hdr,
			BandingPQ:  setup.bandingPQ,
			Colors:     setup.tags,
			ReportDir:  cmd.String(tmpDirFlagName),
		}); err != nil {
			if measures.Banding {
				// the window's refusal is sptenc's, not libvmaf's: its own words, as for a score pass
				if errors.Is(err, ffmpeg.ErrVMAFCAMBIWindow) {
					return fmt.Errorf("%w\nThe CAMBI gate can be turned off with --%s %d --%s %d",
						err, cambiMeanFlagName, core.CAMBIOffValue, cambiMaxFlagName, core.CAMBIOffValue)
				}
				return fmt.Errorf("libvmaf can not measure the banding added to %dx%d pictures: %w\nThe CAMBI gate can be turned off with --%s %d --%s %d",
					width, height, err, cambiMeanFlagName, core.CAMBIOffValue, cambiMaxFlagName, core.CAMBIOffValue)
			}
			// a score pass computing CAMBI: the model feeds on it, which no flag of the gate changes
			if errors.Is(err, ffmpeg.ErrVMAFCAMBIWindow) {
				return fmt.Errorf("%w\nThe VMAF model %s feeds on CAMBI. A run computing no CAMBI is not refused: a v0 model forced with --%s (%s for instance), without a CAMBI threshold (see MANUAL.md, Models)",
					err, setup.model, vmafModelFlagName, ffmpeg.VMAFModelV0FHD)
			}
			return fmt.Errorf("libvmaf can not score %dx%d pictures with the VMAF model %s: %w", width, height, setup.model, err)
		}
	}
	return nil
}

// checkProgressive rejects a video stream declared as interlaced.
//
// # WHY INTERLACED CONTENT IS REJECTED AND NOT DEINTERLACED
//
// Nothing in the pipeline knows about fields: frames are decoded with both fields woven
// together, stored that way in the master and encoded as progressive pictures. It works, no
// error, frame counts match and VMAF validates it (combed pictures compared with the same
// combed pictures). But the result is a stream of progressive frames holding combed pictures,
// with a container still declaring it interlaced (checked on the output of an interlaced H.264
// source: field order kept by the container, every decoded frame flagged as progressive).
// A deinterlacer trusting the frames will leave it alone: the combing is there to stay.
//
// Deinterlacing here is not an option either: which method to use (and whether to keep the
// field rate, doubling the frame rate) is a choice on the content itself, to be made once
// and before sptenc, not an encoding option.
func checkProgressive(stream *ffmpeg.FFProbeBinaryStream) error {
	if stream.IsInterlaced() {
		return fmt.Errorf("interlaced content is not supported (field order: %s): it would be encoded as progressive frames with the combing baked in. "+
			"Deinterlace it first (if the pictures are actually progressive within an interlaced stream, it must be encoded again as progressive as well)",
			stream.FieldOrder)
	}
	return nil
}

// isASCII checks if a string contains only ASCII characters (code points 0-127)
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}

func createTempDir(basePath string) (path string, err error) {
	return os.MkdirTemp(basePath, "sptenc-*")
}

func getCacheDir() string {
	userCacheDir, err := os.UserCacheDir()
	if err != nil {
		userCacheDir = os.TempDir()
	}
	return filepath.Join(userCacheDir, "sptenc")
}

// getSegmentsFromDir returns sorted list of video file paths from inputDir.
// Files are sorted alphabetically and returned as full paths.
func getSegmentsFromDir(inputDir string) (filePaths []string, err error) {
	entries, err := os.ReadDir(inputDir)
	if err != nil {
		err = fmt.Errorf("failed to read input directory: %w", err)
		return
	}
	// Filter video files
	var files []os.DirEntry
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext == ".mkv" || ext == ".mp4" {
			files = append(files, entry)
		}
	}
	// Sort by name to ensure consistent ordering
	sort.Slice(files, func(i, j int) bool {
		return files[i].Name() < files[j].Name()
	})
	// Build full paths
	filePaths = make([]string, len(files))
	for i, file := range files {
		filePaths[i] = filepath.Join(inputDir, file.Name())
	}
	return
}

// probePreSplitSegments probes every segment of a pre-split directory and returns their durations,
// and whether one holds YUV pictures encode converts before the search (converted), as it converts RGB
// ones (see writeSegmentsMasters): full chroma ones (see ffmpeg.IsFullChromaYUV) or gray ones in
// limited range (see ffmpeg.LimitedGrayToMasterFilter). gray is the range of gray segments, empty for
// others (see ffmpeg.ReadGrayRange). Segments must all hold RGB pictures, or all YUV ones: the kind of
// the first one is the kind of the directory. Every segment
// must also hold its video stream at the index the first one holds its own at, and declare what the
// first one declares, as the encode command requires of a pre-split directory: its video codec, its
// picture size, its pixel format, its crop and its rotation (see geometryDifference), its color range,
// matrix, primaries and transfer, its chroma location where the pixel format subsamples the chroma, the HDR metadata of a directory of PQ
// segments (see segmentHDRMetadata), and its frame rate, which the search compares again with the
// original file's. None of them may hold no video stream at all, or be
// interlaced. Where the merge of the segments is the reference of the final VMAF (a directory of
// YUV segments that are not converted), their video packets must also all have a
// presentation timestamp, but the first segment's before its first keyframe, every segment after the
// first start its video on a keyframe and decode alone to a frame per video packet, and the first
// decode alone to what it decodes to stream-copied into Matroska where its MP4 edit list hides
// packets (see segmentsPacketsRefusal), and they must hold the same codec headers, or parameter sets
// of their own that decode every keyframe (see codecHeadersRefusal). headersDiffer tells that they
// hold other codec headers all the same, their merge being decoded in software then (see WHY THE
// REFERENCE IS DECODED IN SOFTWARE WHERE THE CODEC HEADERS DIFFER in ffmpeg.VMAFCompute).
//
// The comparisons are one chain, so that a directory breaking two rules is refused on the first of
// them: per segment, no video stream, the index of its video stream, the kind of pictures (RGB or
// YUV), the codec, the picture size, the pixel format, the crop, the rotation, the color range (of gray segments, the one
// ffmpeg.ReadGrayRange gives, a missing one a range of its own, then their containers'), the matrix, the
// primaries, the transfer, the chroma location where the pixel format subsamples the chroma, the mastering
// display, the content light level, Dolby Vision and HDR10+ (a directory of PQ segments), and the
// frame rate, the scan type being read of every segment, the first one included; then, once every
// segment declares what the first one declares, the video packets of each segment in turn, then the
// codec headers of them all. A comparison needing a value the first segment does not declare is off, as the codec's
// and the picture size's have always been: a first segment holding no video stream at all is refused
// by checkSourceVideo, which runs after this, and the index comparison, which sits before the case
// switching the others off, carries that guard itself.
//
// # WHY A VIDEO STREAM AT ANOTHER INDEX IS REFUSED
//
// The concat demuxer matches the streams of its files by index, and the merge of the segments is
// the reference of the final VMAF (see ffmpeg.ConcatConfig and its VideoOnly): it maps the stream at
// the first file's video index (ffmpeg.ConcatConfig.VideoStreamIndex; the first video stream of the
// demuxer's output, -map 0:v:0, the measurements below, until it read a cover listed first), which
// is each file's stream at that index. So a segment holding its audio first among segments holding their video first has
// that audio poured into the reference's video track and its own video left out. Measured on three
// Matroska segments of 24 video and 47 audio packets each (FFV1 10-bit 4:2:0 and FLAC, 320x192 at
// 24 fps), cut from one source and declaring everything alike, with libx265: the search chose QP
// 37, 39, 39 in 14 attempts in every case, so only the reference is hit. With the odd segment
// second, that reference came out with 95 video packets instead of 72 (24 + 47 + 24), 23 timestamps
// carried by two packets and 48 frames decoded, and the run paid the whole search, wrote both merges
// and then failed on "source has 48 frames but encoded output has 72 frames", after 94 decode error
// lines of ffv1 jargon naming no segment. With the odd segment first, the demuxer's video index
// becomes 1 and every other segment loses its video (118 packets, 24 frames decoded of 72, 191 error
// lines): ffmpeg exits 69 and the run fails on that status. Neither wrote an output. What is refused
// is a disagreement, not an index: three segments all holding their audio first completed at a
// fidelity harmonic mean of 93.636501 and a minimum of 90.49792, figure for figure the control's.
//
// The frame count check that caught those two is no rule of this: it fires only because audio
// packets decode to nothing. Where the foreign packets decode, the counts agree and nothing is left
// to notice: a segment holding two video streams of the same declarations, whose first this chain
// compares, among segments holding their audio first let a run complete with status 0 and no
// warning on a reference whose middle third was the other pictures (72 packets, 72 frames, no
// decode error, that third bit-identical to the other stream and 4.806049 dB of PSNR against the
// real segment video), and write a fidelity harmonic mean of 1.93811 into the output as its tags,
// its minimum to p25 at 0, where that output's own middle third stands at 34.202183 dB against the
// real segment video, the order of the control's 34.675855 dB. That very directory is now refused
// by this comparison: its first and third segments hold their video at index 1 and the odd one at
// index 0, so they disagree. What survives is the narrower shape alone, a segment holding a second
// video stream beside its own where every segment's video sits at the same index: it is still
// compared on its first and its others are dropped, and there the demuxer's stream at that common
// index is the video of every file, so the merge takes the right one — read in the code, not run. The encodes are right
// whatever the index, each encoder call mapping the video of the segment file (0:v:0 then, 0:V:0 now): measured on the
// directory above that completed, an inference for the two that failed, which wrote no output
// (BENCHMARKS.md, Pre-split segments holding their video at another index).
//
// # WHY A MIX IS REFUSED
//
// The segments of a directory are the scenes of one video, made by one tool: a mix is a mistake,
// the YUV segments of one source next to the RGB ones of an upscale for instance. Converting the
// RGB ones would give their encodes a matrix the YUV ones may not have, in one output declaring a
// single matrix.
//
// # WHY A DIFFERENT PICTURE SIZE IS REFUSED
//
// Nothing else compares the sizes of the segments: with three segments of 3 s, the second one 960x540
// where the others were 1280x720 (and 1280x544 in a second run), the probes, the search (14 encodes
// in the first run) and both merges ran without a word, and the run failed at its last step, the
// final VMAF, on a message naming no segment. The merge of the encodes declared 1280x720 for all its
// frames and decoded without an error, the odd segment's pictures garbage. With three segments of
// 0.5 s, the second one 320x176 where the others were 320x192, the run completed with status 0, the
// final VMAF at a fidelity harmonic mean of 2.19, and wrote an output whose second segment was
// visibly corrupt in the one frame of it looked at (BENCHMARKS.md, Pre-split segments of different
// picture sizes). A size is the mistake of an upscaler run with other settings: the segment is
// refused, not scaled.
//
// # WHY ANOTHER PIXEL FORMAT IS REFUSED
//
// The reference of the final VMAF is the stream-copy merge of the user's own segments (see
// ffmpeg.ConcatConfig), which declares the first segment's pixel format for the whole file: a segment
// of another one holds garbage there, which nothing sees, since ffmpeg.VMAFCompute only refuses a
// reference whose properties change as it is decoded. Measured on three segments of about 1 s with
// libx265, the second one yuv420p where the others were yuv420p10le, and the reverse: status 0,
// pictures sound in the output (every encode is normalised to 10-bit 4:2:0), and a final VMAF of
// 2.516169 and 1.937766 of fidelity, where three segments of one format scored 93.456614, written
// into the file as its VMAF tags. The pixel format is compared whole, bit depth and chroma together:
// ffprobe gives no bit depth for HEVC (bits_per_raw_sample was absent from every HEVC file of 193
// probed), and 4:2:2 among 4:2:0 corrupts that reference the same way. One case worked, 4:4:4 among
// 4:2:0 (fidelity 93.435746), because a full chroma segment gives every segment of the directory a
// master, all 10-bit 4:2:0, so the reference becomes those masters: it is refused all the same, one
// rule on the pixel format rather than a rule depending on what the directory happens to contain.
//
// # WHY ANOTHER CROP OR ROTATION IS REFUSED
//
// Neither is in the packets, and that merge declares the first segment's for all, as the merge of the encodes does the first
// encode's. Two segments of 640x360, one of which its container crops, gave status 0 with libx265 and an output whose
// second half was garbage, the final VMAF at a harmonic mean of 0.98; one turned by 180 degrees was shown upside down with
// hevc_nvenc (BENCHMARKS.md, Files declaring another crop or rotation). See geometryDifference.
//
// # WHY ANOTHER COLOR DESCRIPTION, AN INTERLACED SEGMENT OR NO VIDEO STREAM IS REFUSED
//
// The color range, the matrix, the primaries and the transfer were read from the first segment
// alone, and the output carries one value of each for its single video track: the odd segment's
// label was lost. Measured that way for two of them, the primaries and the transfer not run: one
// full range (pc) segment among limited range (tv) ones and one smpte170m among bt709 ones gave
// status 0, no warning, fidelity 93.923940 and 93.734402 (neither the per-segment gate nor the
// final VMAF reads a label), and the odd third of the output, read as each file declares it, which
// lets ffmpeg bring one into the other's label, at 26.30 dB (range) and 23.99 dB (matrix) against
// its source where relabelled alike it is 34.26 and 36.54 dB, the order of the other thirds.
// Equivalent labels are equal, as the rest of the code reads them: unknown and reserved mean "not
// declared" (see declaredColors), a missing range is limited (see rangeOrLimited) but for gray
// segments, which ffmpeg then reads as full range, smpte170m and bt470bg are the same matrix (see
// sameMatrix). For the matrix, the primaries and the transfer "not declared" stays a value of its
// own: what a decoder assumes for an undeclared matrix is not ffmpeg's rule alone. An interlaced segment lost its flag the same way, and checkProgressive reads
// the first segment alone, so an interlaced segment anywhere else went through where a first one is
// refused. A segment holding no video stream reached the encoder, which failed on it, and in an RGB
// directory it was refused as holding YUV pictures, naming the wrong reason. Nothing is decoded
// here: a segment whose pictures do not match what it declares is not detected.
//
// # WHY ANOTHER CHROMA LOCATION IS REFUSED
//
// The chroma location says where the chroma samples of subsampled pictures sit against their luma,
// and a reader upsamples the chroma from there. Each segment is encoded from its own file, and
// libx265 declares the location of its input, but the merge of the encodes and the output declare
// the first segment's for every frame, the parameter sets of the merge being the first encode's
// (BENCHMARKS.md, Pre-split segments declaring another chroma location). Measured with libx265 on
// three FFV1 segments of 24 frames of 320x192 4:2:0, cut from one 4:4:4 clip subsampled with the
// left location for the first and the third and with the center or the top left one for the
// second, each declaring its own, with ffmpeg's master build of 2026-12 (N-130592) and 9.0.2: status
// 0, no warning, the output declaring left; the odd third of the output, read as each file declares
// it (the chroma upsampled to 4:4:4 from its location by the master build's scaler, which reads the
// location of the frames where 9.0.2's does not), at 32.93 dB (center) and 34.40 dB (top left)
// against its source segment, where the thirds whose location was kept are at 36.33 to 36.57 dB and
// the odd third relabelled alike at 36.28 and 36.08 dB, the order of the control's 36.23. The luma
// is the same in both pairings: what is lost is the place of the chroma. The final VMAF is not
// touched: its reference, the merge of the segments, also declares left for the odd segment's
// pictures, and scored 93.994308 and 93.927037 of fidelity against the control's 94.045182, the
// odd segment searched to the control's QP. Hence the location is compared, after the transfer it
// sits with among the declarations and before the HDR metadata, which take a decode.
//
// It is compared along the axes the pixel format subsamples alone (see chromaSubsampling and
// sameChromaLocation): on 4:4:4, RGB and XYZ pictures a location changes nothing, and the master
// build carries a 4:2:0 source's onto the RGB frames converted from it, so that a rule on every
// pixel format would refuse RGB segments for a label that changes nothing of them; 4:2:2 left and
// topleft, and 4:4:0 left and center, are the same pictures (MD5 of the decoded frames).
//
// "Not declared" (ffprobe gives no chroma_location, or names it unspecified) is a value of its own,
// as for the matrix, the primaries and the transfer: what a reader assumes for a missing location is
// not one rule. ffmpeg's H.264, HEVC and MPEG-4 decoders report left for 4:2:0 streams declaring none
// (libx264, libx265 and mpeg4 files written without one were probed as left), where the master
// build's scaler reads a missing location as center (the same left-sited 4:2:0 pictures upsampled at
// 33.32 dB on Cb against their 4:4:4 source read as declaring none or center, 37.15 read as left).
// What it costs: sound segments mixing none and left are refused. Such mixes come from FFV1, ProRes,
// DNxHR and AV1 files, which can declare none, where H.264, HEVC and MPEG-4 streams always read as
// declaring one: FFV1 and libsvtav1 files written from frames declaring none declare none; FFV1
// segments that sptenc split from an H.264 source declaring left declared left with ffmpeg's master
// build and none with 9.0.2; an FFV1 file from that source declared left in Matroska and none in
// MOV, and ProRes from it left in Matroska with the master build and none in MOV or with 9.0.2;
// DNxHR in MOV declared none with both builds (probed with ffprobe of the master build).
//
// # WHY THE HDR METADATA OF PQ SEGMENTS ARE COMPARED, FROM THEIR FIRST FRAME
//
// Each segment is encoded alone, and its stream declares the mastering display and the light level of
// the frames the encoder is given (see hdrStaticEncoders): every encode carries its own
// segment's, while the output's container declares the first encode's, and the end of the run
// compares the output with the first segment alone (see verifyHDRMetadata). A segment declaring
// other values would hold them in its part of the output with nothing said; one declaring none
// among segments declaring some would have the encoders' refusal (see hdrStaticMetadataRefusal)
// decided on the first segment's. The Dolby Vision and HDR10+ dynamic metadata are compared for the
// warning and the tag of the run, read from the first segment (see hdrSource.dynamicMetadataWarning):
// a segment carrying them where the first does not would lose them unsaid. Refused, as every other
// difference of this chain, not reconciled: the segments of a directory are the scenes of one video.
//
// They are read as checkHDRSource reads the first segment, its first keyframe then its stream (see
// segmentHDRMetadata), and not from the stream alone: the encoders take a frame's values, and a
// segment holding them in its bitstream alone (an HEVC segment with its SEI) declares none in its
// stream. That costs one ffprobe start decoding one frame per segment, for a directory of PQ
// segments alone (an SDR directory makes no new call), and only once the comparisons before it have
// passed: 12 ms per segment of 320x192 FFV1 (1.2 to 1.4 s for 100, where probing their streams took
// 1.0 to 1.1 s), 0.10 s for one of 3840x2160 FFV1 and 0.035 s for one of 3840x2160 ProRes 422 HQ
// (ffmpeg's master build of 2026-12, N-130592, a Ryzen 9 9950X3D under WSL2, files in the page
// cache), next to the whole decode of every segment that counting their frames makes before the
// search. The first segment's first frame is read by firstFrame, which checkHDRSource is given too
// (see readOnce): one read of it per run. Rejected: the stream alone, which would accept two HEVC
// segments holding other values in their SEI alone, each encoded with its own.
//
// Dolby Vision is compared on its presence, a configuration record or an RPU, and two records on
// their profile and the compatibility of their base layer: the run keeps neither, and warns and
// tags from the first segment's alone. A record whose base layer is no HDR10 picture
// (compatibility 0) is refused on every segment as checkHDRSource refuses it on the first (see
// segmentHDRMetadata).
//
// # WHY THE VIDEO PACKETS ARE READ, WHERE THE SEGMENTS ARE MERGED
//
// The search encodes and counts each segment alone, but the reference of the final VMAF is the
// stream-copy merge of the segments (see ffmpeg.ConcatConfig), whose decoder carries its pictures
// from one segment into the next. A segment cut by a stream copy on the keyframes of an open GOP
// holds leading pictures, presented before its keyframe and predicted from the pictures before the
// cut: alone the decoder drops them, in the merge it decodes them against the segment before. So
// the merge holds more frames than the encodes, and the run failed after its whole search. Measured
// with libx265, ffmpeg's master build of 2026-12 (N-130592), on directories of six segments of 1 s
// cut from one synthetic 6 s clip of 144 frames at 24000/1001 (BENCHMARKS.md, Pre-split segments
// that do not decode alone to what their merge holds):
//   - HEVC with open GOPs, cut by ffmpeg's segment muxer (in Matroska, and by mkvmerge's --split):
//     29 encodes, then "source has 144 frames but encoded output has 133 frames"; with
//     -reset_timestamps 1, Matroska gives no presentation timestamp to those leading pictures, being
//     before 0, and the merge failed in ffmpeg's muxer ("Can't write packet with unknown timestamp",
//     exit status 234) after 29 encodes, a first segment holding such packets alone failing so after
//     21; in MP4 the run was refused at once, as of a variable frame rate, and is refused for those
//     leading pictures now that the packets are read.
//   - H.264 with open GOPs (libx264, open-gop=1), in Matroska, MP4 and mkvmerge's splits: 29
//     encodes, then 144 against 136 frames.
//   - H.264 cut between two keyframes (-break_non_keyframes 1): every segment after the first
//     starting on packets that decode against pictures before the cut, 20 encodes, then 144 against
//     102 frames.
//   - An MP4 segment whose edit list hides the packets before its start (an input seek): 11 encodes,
//     then 50 against 41 frames; the first segment so, 32 encodes, then 146 against 137 frames, the
//     decoder dropping alone the packets an edit list hides (it drops the frames of the packets
//     flagged discarded: libavcodec/decode.c of 9.0.2) and the merge, a stream copy into Matroska,
//     which has no edit list, decoding them.
//   - An MP4 segment whose edit list ends before its media, as one rewritten to trim a file at its
//     end without re-encoding it: the mov demuxer reads the packets after its end up to the next
//     keyframe (and one more where the pictures are reordered) and flags them discarded, after its
//     last picture. Three MP4 segments of 2 s of closed-GOP H.264 without B-frames at 24 fps, the
//     second cut with -t 3 and its edit list ended at 2 s (49 packets, 1 hidden): 12 encodes, then
//     145 against 144 frames; the segment muxer's MP4 segments of the clip above, the second
//     replaced by a cut of 48 frames of H.264 with two B-frames whose edit list ends after 24 (49
//     packets, 25 hidden): 30 encodes, then 169 against 144. Placed first, such a segment was
//     refused by the count of its stream copy below, and with that count removed it too failed
//     after 12 encodes on 145 against 144: the merge decodes those packets wherever they are.
//
// So the packets of each segment are listed (ffmpeg.CountVideoPackets) and the directory refused
// before anything is written: a video packet without a presentation timestamp, the muxer of the
// merge refusing it whatever its place, on any segment but before the first segment's first
// keyframe (VideoPacketCount.NoTimestampFromKeyframe), which the merge's stream copy, starting on a
// keyframe, leaves out; a segment holding packets an MP4 edit list hides after its last picture
// (VideoPacketCount.DiscardedAfterEnd), the first included, without decoding it, as the concat
// command refuses such a file; a segment after the first whose video does not start on a keyframe;
// a segment after the first holding packets presented before the start of its video
// (VideoPacketCount.BeforeStart), decoded alone to tell whether those packets give frames (they do
// in a segment whose leading pictures decode without the pictures before the cut, which was not
// met: libx265's radl option wrote none) and refused when it does not decode to a frame per packet;
// and a first segment holding packets an MP4 edit list hides before its first picture
// (VideoPacketCount.Discarded, those after its last picture refused before), decoded alone and
// stream-copied into Matroska, which is what the merge holds of it, and refused when the two counts
// differ (see ffmpeg.CountFramesConfig.CopiedIntoMatroska). Not with its edit list ignored
// (-ignore_editlist 1), which also gives the samples an MP4 can hold before the keyframe its edit
// list starts from, which the merge, reading the edit list, never gives: an MP4 cut by an input
// seek on the CRA picture of open-GOP HEVC, -ss 1.001 into 4 s of libx265, lists 74 packets, 2 of
// them hidden, and decodes to 72 frames alone, stream-copied into Matroska and merged by the concat
// demuxer, and to 96 with its edit list ignored; followed by a closed-GOP segment of 48 frames, its
// directory completes, and a count with the edit list ignored refused it before the search. The
// first segment is decoded first in the merge too, which starts on its first keyframe, so its
// packets before that keyframe and the leading pictures of that keyframe are lost in both, and are
// not refused: two directories whose first segment alone held such packets completed, and so does a
// directory whose first segment is cut between two keyframes with -reset_timestamps 1, two of its
// packets before its keyframe without a timestamp (frames 9 to 47 of the clip, closed-GOP H.264).
// Hence no frame per packet asked of the first segment: an MP4 cut by an input seek on the CRA
// picture of open-GOP HEVC, its edit list hiding the leading pictures of that picture alone,
// decoded alone to 24 frames of its 27 packets and to 24 stream-copied into Matroska, and a merge
// of it with the segments after it (ffmpeg's concat demuxer, a stream copy into Matroska) held the
// pictures of each decoded alone, frame for frame (that directory itself is refused as of a
// variable frame rate, its average rate counting the hidden packets). The timestamps and the
// keyframe are read from the list, and a segment is decoded only where the list can not clear it,
// which no closed-GOP segment was (segments cut on the keyframes of closed GOPs, in Matroska and
// MP4, with and without -reset_timestamps 1, by mkvmerge's --split, and the FFV1 segments of
// sptenc's split, every packet of which is a keyframe: none was decoded, and every one of those
// directories completed).
//
// Where masters are written (RGB segments, limited range gray ones, or a directory holding a full
// chroma one: see writeSegmentsMasters), the merge takes the masters, each written from its segment decoded alone:
// three directories of 4:4:4 segments, open-GOP HEVC with and without -reset_timestamps 1 and H.264
// cut between keyframes, completed (RGB segments read in the code, not run), their frames lost
// against the original file said before the search by the comparison with it (see
// checkSegmentsFrames), which warns and does not refuse. Their packets are not read: refusing them
// would refuse directories that complete.
//
// Rejected:
//   - Refusing segments counting their video in different time bases, as concat does: the merge of
//     the segments is read for its pictures alone, and the encodes are merged on their own grid.
//     Three MP4 directories whose first or third segment counted at 1/100000, 1/90000 or 1/1000
//     among segments at 1/24000 completed with the very output video packets and final VMAF of the
//     directory of one time base; their merge held the 144 pictures of the segments in order, its
//     timestamps off one grid (109, 96 and 25 steps of the sorted timestamps that are not 41 or 42
//     ms), which the frame count of that merge prints as error lines.
//   - Placing the videos of that merge by the first frame of each, as concat places its files (see
//     concatFirstFrame and concatPlaces): segments each holding their AAC audio gave a merge of the same pictures in order and
//     the same final VMAF as the same segments without audio (93.345207).
//   - The NAL unit types of the pictures (RASL) to tell the leading pictures: the decoder decides
//     which pictures it shows, and an MP4 edit list hides packets of every type.
//   - Refusing the MP4 segments after the first whose edit list starts inside their first picture,
//     as concat refuses those cut within a picture's last millisecond (see concatFirstFrame): such a cut
//     of the keyframe of frame 24 hides no packet, so the chain lets it through, and five directories
//     of closed-GOP H.264 in MP4 whose second segment is such a cut (ffmpeg -ss 1.01 to 1.04 before
//     -i, its first picture shown 32.7 down to 2.7 ms) completed with the output video packets and
//     final VMAF of the directory cut on keyframes, their merge holding the pictures of the
//     segments in order; where it is shown 17.7 ms or less, two steps of the merge's sorted
//     timestamps were not 41 or 42 ms, which the frame count of that merge prints as an error line.
//     The merge is read for its pictures, as with the time bases above.
func probePreSplitSegments(ctx context.Context, segmentPaths []string, firstFrame func(context.Context) (ffmpeg.FFProbeFrame, error),
	debug bool) (durations []time.Duration, converted, headersDiffer bool, gray ffmpeg.GrayRange, err error) {
	var (
		stats       ffmpeg.FFProbeStats
		rgb         bool                        // the kind of the first segment
		first       *ffmpeg.FFProbeBinaryStream // the video stream of the first segment, nil when it has none
		firstColors ffmpeg.Colors               // the colors the first segment declares
	)
	// the HDR metadata of the first segment of a PQ directory, read once, when the second segment
	// reaches their comparison, its first frame by firstFrame
	firstHDR := sync.OnceValues(func() (ffmpeg.HDRSideData, error) {
		return segmentHDRMetadata(ctx, segmentPaths[0], first, firstFrame)
	})
	durations = make([]time.Duration, len(segmentPaths))
	for i, path := range segmentPaths {
		if stats, err = getStreamsInfos(ctx, path, debug); err != nil {
			err = fmt.Errorf("failed to get stream info for segment %s: %w", path, err)
			return
		}
		video := stats.VideoTrackSkippingCovers()
		segmentRGB := video != nil && ffmpeg.IsRGBPixelFormat(video.PixFmt)
		name, firstName := shellescape.Quote(filepath.Base(path)), shellescape.Quote(filepath.Base(segmentPaths[0]))
		if i == 0 {
			rgb, first = segmentRGB, video
			if video != nil {
				firstColors = declaredColors(video)
				if gray, err = ffmpeg.ReadGrayRange(ctx, path, video, firstFrame); err != nil {
					return
				}
			}
		} else {
			var (
				colors   ffmpeg.Colors // the colors the segment declares
				sameRate bool          // its frame rate is the first segment's
				rateErr  error         // or one of the two can not be read, which is refused as well
				// the HDR metadata of the segment and of the first one, read by readHDR once the
				// comparisons before theirs have passed: a segment refused for its pixel format is
				// not decoded
				hdr, firstHDRData ffmpeg.HDRSideData
				segmentGray       ffmpeg.GrayRange // its range when it is gray, read by readGray as hdr is by readHDR
			)
			firstFrameOf := readOnce(firstFrameSideData(path, debug))
			readGray := sync.OnceValue(func() (readErr error) {
				segmentGray, readErr = ffmpeg.ReadGrayRange(ctx, path, video, firstFrameOf)
				return
			})
			readHDR := sync.OnceValue(func() (readErr error) {
				if firstHDRData, readErr = firstHDR(); readErr != nil {
					return
				}
				hdr, readErr = segmentHDRMetadata(ctx, path, video, firstFrameOf)
				return
			})
			var geometry, declared, firstDeclared string // see geometryDifference
			if video != nil && first != nil {
				geometry, declared, firstDeclared = geometryDifference(video, first)
				colors = declaredColors(video)
				sameRate, rateErr = core.SameFrameRate(video.RFrameRate, first.RFrameRate)
			}
			// how the value of a color property reads in a sentence (see describeColor), a missing
			// one included: "the bt709 matrix", "bt709 primaries", "no transfer"
			declares := func(property, value string) string {
				if value == "" {
					return "no " + property
				}
				return describeColor(property, value)
			}
			switch {
			case video == nil:
				err = fmt.Errorf("segment %s holds no video stream%s: every segment of a directory must hold one", name, onlyCovers(stats))
			// before the kind of pictures: a segment whose video does not reach the merge makes
			// every later comparison meaningless about what that merge holds. It sits before the
			// case switching the others off, so it carries that guard itself: a first segment
			// holding no video stream has no index to compare, and reading one would panic
			case first != nil && video.Index != first.Index:
				err = fmt.Errorf("segment %s holds its video as stream %d where %s holds its video as stream %d: the segments of a directory must all hold their video at the same index, the concat demuxer matching the streams of its files by index",
					name, video.Index, firstName, first.Index)
			case segmentRGB != rgb:
				kind := func(rgb bool) string {
					if rgb {
						return "RGB"
					}
					return "YUV"
				}
				err = fmt.Errorf("segment %s holds %s pictures where %s holds %s ones: the segments of a directory must all be RGB, or all YUV",
					name, kind(segmentRGB), firstName, kind(rgb))
			case first == nil: // the first segment holds no video stream: checkSourceVideo refuses it, nothing is compared with it
			case first.CodecName != "" && video.CodecName != first.CodecName:
				err = fmt.Errorf("segment %s holds %s video where %s holds %s: the segments of a directory must all hold the same codec",
					name, video.CodecName, firstName, first.CodecName)
			case first.Width > 0 && first.Height > 0 && (video.Width != first.Width || video.Height != first.Height):
				err = fmt.Errorf("segment %s holds %dx%d pictures where %s holds %dx%d ones: the segments of a directory must all have the same picture size",
					name, video.Width, video.Height, firstName, first.Width, first.Height)
			case first.PixFmt != "" && video.PixFmt != first.PixFmt:
				err = fmt.Errorf("segment %s holds %s pictures where %s holds %s ones: the segments of a directory must all hold the same pixel format",
					name, video.PixFmt, firstName, first.PixFmt)
			// what ffmpeg makes of the pictures of both, which are of one size and pixel format by now
			case geometry != "":
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same %s",
					name, declared, firstName, firstDeclared, geometry)
			// gray segments, every one of the first one's pixel format by now, by the ranges of their
			// pictures: one declaring none is read as full range, not as limited, and among limited
			// ones, which are converted as what they are, it would come out with another contrast
			case gray != "" && readGray() != nil:
				err = readGray()
			case gray != "" && segmentGray != gray:
				read := ""
				if segmentGray == ffmpeg.GrayRangeUndeclared || gray == ffmpeg.GrayRangeUndeclared {
					undeclared := video
					if gray == ffmpeg.GrayRangeUndeclared {
						undeclared = first
					}
					read = ", a gray segment declaring none being read as full range (pc). " + declareGrayRange(undeclared)
				}
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same color range%s",
					name, describeGrayRange(segmentGray), firstName, describeGrayRange(gray), read)
			// the ranges of the containers, those of gray segments read alike included: their pictures
			// can declare two ranges as well, a change of range inside the merge, which the final VMAF
			// refuses once the whole search is done (two AV1 segments of opposite labels). The values
			// compared are the ranges the two segments are read in, the message the ranges they
			// declare: a segment declaring none is not said to declare tv, and how such a segment is
			// read is told only where one of the two is in that case
			case rangeOrLimited(colors.Range) != rangeOrLimited(firstColors.Range):
				read := ""
				if colors.Range == "" || firstColors.Range == "" {
					read = ", a segment declaring none being read as limited (tv)"
				}
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same color range%s",
					name, declares("color range", colors.Range), firstName, declares("color range", firstColors.Range), read)
			case !sameMatrix(colors.Matrix, firstColors.Matrix):
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same matrix",
					name, declares("matrix", colors.Matrix), firstName, declares("matrix", firstColors.Matrix))
			case colors.Primaries != firstColors.Primaries:
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same primaries",
					name, declares("primaries", colors.Primaries), firstName, declares("primaries", firstColors.Primaries))
			case colors.Transfer != firstColors.Transfer:
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same transfer",
					name, declares("transfer", colors.Transfer), firstName, declares("transfer", firstColors.Transfer))
			// every segment holds the first one's pixel format by now: the chroma location of
			// pictures whose chroma is subsampled (see WHY ANOTHER CHROMA LOCATION IS REFUSED)
			case !sameChromaLocation(declaredChromaLocation(video), declaredChromaLocation(first), first.PixFmt):
				err = fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same chroma location",
					name, declares("chroma location", declaredChromaLocation(video)), firstName, declares("chroma location", declaredChromaLocation(first)))
			// the HDR metadata of PQ segments, every segment declaring the first one's transfer by
			// now (see WHY THE HDR METADATA OF PQ SEGMENTS ARE COMPARED, FROM THEIR FIRST FRAME)
			case firstColors.Transfer == "smpte2084" && readHDR() != nil:
				err = readHDR()
			case firstColors.Transfer == "smpte2084" && segmentHDRDifference(name, firstName, hdr, firstHDRData) != nil:
				err = segmentHDRDifference(name, firstName, hdr, firstHDRData)
			case rateErr != nil:
				err = fmt.Errorf("can not compare the frame rate of segment %s with %s's: %w", name, firstName, rateErr)
			case !sameRate:
				err = fmt.Errorf("segment %s is at %s fps where %s is at %s fps: the segments of a directory must all be at the same frame rate",
					name, video.RFrameRate, firstName, first.RFrameRate)
			}
			if err != nil {
				return
			}
		}
		// the scan type of every segment, the first one included: checkProgressive reads the first
		// segment alone (see checkSourceVideo, which runs after this), so one wording covers every
		// position
		if video != nil {
			if interlaced := checkProgressive(video); interlaced != nil {
				err = fmt.Errorf("segment %s: %w", name, interlaced)
				return
			}
		}
		converted = converted || video != nil && ffmpeg.IsFullChromaYUV(video.PixFmt) || gray == ffmpeg.GrayRangeLimited
		durations[i] = stats.Format.Duration
	}
	// The video packets of the segments, once every segment declares what the first one declares,
	// where their merge is the reference of the final VMAF: the segments sptenc converts get masters,
	// which that merge takes in their place (see writeSegmentsMasters and WHY THE VIDEO PACKETS ARE
	// READ, WHERE THE SEGMENTS ARE MERGED)
	if first != nil && !rgb && !converted {
		if err = segmentsPacketsRefusal(ctx, segmentPaths, first.CodecName, debug); err == nil {
			// that merge decodes with the first segment's codec headers (see codecHeadersRefusal)
			headersDiffer, err = codecHeadersRefusal(ctx, segmentPaths, first.CodecName, "segment",
				"the merge of the segments the final VMAF is computed against", debug)
		}
	}
	return
}

// describeGrayRange names the range of gray pictures as a sentence says what they declare.
func describeGrayRange(gray ffmpeg.GrayRange) string {
	if gray == ffmpeg.GrayRangeUndeclared {
		return "no color range"
	}
	return describeColor("color range", string(gray))
}

// declareGrayRange tells how to declare the range of the gray pictures of a video declaring none: the
// limited one, the full one being the value in brackets. From a container other than Matroska, by a copy
// into Matroska: ffmpeg 9.1 writes no range in an MP4 given -color_range alone. A copy of the video and the
// audio: Matroska refuses the subtitles of an MP4, and a cover listed first would become the video of the
// copy. It states the frame rate the video declares: ffmpeg's Matroska muxer writes the average one
// otherwise, 10000/417 or 25000/1043 for MP4 files of 50 frames at 24000/1001 whose times were rounded to
// the millisecond, and the copies of a directory are then refused for rates that differ.
func declareGrayRange(video *ffmpeg.FFProbeBinaryStream) string {
	return "Declare the range of its pictures in the file declaring none, limited or full: mkvpropedit in.mkv --edit track:v1 --set color-range=1 (2 for full) in Matroska, ffmpeg -i in.mp4 -map 0:V -map \"0:a?\" -c copy -r " +
		video.RFrameRate + " -color_range tv out.mkv (pc for full) from another container" + mkvPropEditPlace()
}

// mkvPropEditPlace says where mkvpropedit is, after a message giving a command that runs it, when sptenc
// runs it from a path: its installer adds nothing to the PATH of Windows, where no shell finds the command
// as it is printed. Empty for the one of the PATH.
func mkvPropEditPlace() string {
	if filepath.Base(mkvtoolnix.MKVPropEdit) == mkvtoolnix.MKVPropEdit {
		return ""
	}
	return " (mkvpropedit is " + mkvtoolnix.MKVPropEdit + ")"
}

// segmentsPacketsRefusal reads the video packets of every segment of a pre-split directory, whose
// video codec is codec, and returns why the merge of the segments would not hold what each segment
// decodes to alone, nil when it would: in this order per segment, a video packet without a
// presentation timestamp (from its first keyframe on, for the first segment), video packets an MP4
// edit list hides after the last picture, a first segment holding packets an MP4 edit list hides
// (before its first picture, by then) that decodes alone to another number of frames than
// stream-copied into Matroska, a segment after the first whose video does not start on a keyframe,
// and a segment after the first holding packets presented before the start of its video that does
// not decode alone to a frame per packet, the third and the last decoded to tell (see
// probePreSplitSegments, WHY THE VIDEO PACKETS ARE READ, WHERE THE SEGMENTS ARE MERGED). A read ended
// by the cancellation of the run returns its error as it is (see countCancelled).
//
// The decodes are made in software, whatever the decoder of the run. A first segment whose edit list
// hides packets before its first keyframe, in decode order, was not met (an input seek starts on a
// keyframe): the count of its stream copy and the merge both leave them out (read, not run).
func segmentsPacketsRefusal(ctx context.Context, segmentPaths []string, codec ffmpeg.CodecName, debug bool) error {
	printDebug := func(s string) {
		if debug {
			fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
		}
	}
	// the error of a failed count holds ffmpeg's status, not the lines saying why
	printError := func(err error) { printRuntimeError(ctx, liveprogress.Bypass(), "", err) }
	for i, path := range segmentPaths {
		name := shellescape.Quote(filepath.Base(path))
		packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: path, Debug: printDebug})
		if err != nil {
			if countCancelled(ctx, err) {
				return err
			}
			return fmt.Errorf("failed to read the video packets of segment %s: %w", name, err)
		}
		// the first segment's packets before its first keyframe are left out of the merge by its
		// stream copy, which starts on a keyframe: only those from its first keyframe on reach the
		// muxer
		noTimestamp, of := packets.NoTimestamp, fmt.Sprintf("%d video packets of segment %s", packets.Packets, name)
		if i == 0 {
			noTimestamp = packets.NoTimestampFromKeyframe
			of = fmt.Sprintf("%d video packets of segment %s from its first keyframe on", packets.Packets-packets.BeforeKeyframe, name)
		}
		switch {
		case noTimestamp > 0:
			verb := "have"
			if noTimestamp == 1 {
				verb = "has"
			}
			return fmt.Errorf("%d of the %s %s no presentation timestamp (a Matroska file gives none to a picture before 0, as a stream copy cut with -reset_timestamps 1 leaves the leading pictures of an open GOP): the segments of a directory must all give every video packet one, but the packets of the first before its first keyframe, which the merge of the segments the final VMAF is computed against leaves out, ffmpeg's muxer refusing such packets in that merge",
				noTimestamp, of, verb)
		case packets.DiscardedAfterEnd > 0:
			// the merge, a stream copy into Matroska, writes every packet of each segment, and
			// decodes those an edit list hides after its last picture, which a segment decoded
			// alone drops, wherever the segment is (see WHY THE VIDEO PACKETS ARE READ, WHERE THE
			// SEGMENTS ARE MERGED)
			packetsHidden := "video packets"
			if packets.DiscardedAfterEnd == 1 {
				packetsHidden = "video packet"
			}
			return fmt.Errorf("segment %s holds %d %s its MP4 edit list hides after its last picture (an edit list ending before the media, as one rewritten to trim a file at its end without re-encoding it, has the mov demuxer read the packets after its end up to the next keyframe): the segments of a directory must hold no such packet, the merge of the segments the final VMAF is computed against, a stream copy into Matroska, which has no edit list, decoding them",
				name, packets.DiscardedAfterEnd, packetsHidden)
		case i == 0 && packets.Discarded > 0:
			// decoded alone the packets an MP4 edit list hides are dropped, in the merge, a stream
			// copy into Matroska, which keeps no such flag, they are decoded: stream-copied into
			// Matroska, the segment decodes to what the merge holds of it (see
			// ffmpeg.CountFramesConfig.CopiedIntoMatroska; read with its edit list ignored, it also
			// gives the samples an MP4 can hold before the keyframe its edit list starts from, which
			// the merge, reading the edit list, never gives)
			alone, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: path, Codec: codec, Debug: printDebug, RuntimeError: printError})
			if err != nil {
				if countCancelled(ctx, err) {
					return err
				}
				return fmt.Errorf("failed to count the frames of segment %s, which holds video packets an edit list hides: %w", name, err)
			}
			merged, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: path, Codec: codec, CopiedIntoMatroska: true, Debug: printDebug, RuntimeError: printError})
			if err != nil {
				if countCancelled(ctx, err) {
					return err
				}
				return fmt.Errorf("failed to count the frames of segment %s stream-copied into Matroska: %w", name, err)
			}
			if alone.Nb != merged.Nb {
				return fmt.Errorf("segment %s decodes alone to %d frames and to %d stream-copied into Matroska, %d of its %d video packets hidden by its edit list before its first picture (as ffmpeg -ss before -i with -c copy cuts an MP4 file): the first segment of a directory must decode alone to the frames the merge of the segments the final VMAF is computed against holds of it, that merge, a stream copy into Matroska, which has no edit list, decoding the packets the edit list hides",
					name, alone.Nb, merged.Nb, packets.Discarded, packets.Packets)
			}
		case i == 0: // decoded first in the merge too: its packets before its first keyframe left out, its leading pictures dropped
		case !packets.FirstIsKeyframe:
			return fmt.Errorf("segment %s does not start its video on a keyframe (a stream copy cut between two keyframes starts on packets that decode against pictures before the cut): the segments of a directory must all start their video on a keyframe but the first, the merge of the segments the final VMAF is computed against decoding those packets against the pictures of the segment before",
				name)
		case packets.BeforeStart > 0:
			frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: path, Codec: codec, Debug: printDebug, RuntimeError: printError})
			if err != nil {
				if countCancelled(ctx, err) {
					return err
				}
				return fmt.Errorf("failed to count the frames of segment %s, which holds video packets presented before the start of its video: %w", name, err)
			}
			if frames.Nb != packets.Packets {
				return fmt.Errorf("segment %s decodes alone to %d frames of its %d video packets, %d of them presented before the start of its video (the leading pictures of an open GOP, as a stream copy cut on its keyframes leaves them, or the packets an MP4 edit list hides): the segments of a directory must all decode alone to a frame per video packet but the first, the merge of the segments the final VMAF is computed against giving a frame for every packet of a segment after the first",
					name, frames.Nb, packets.Packets, packets.BeforeStart)
			}
		}
	}
	return nil
}

// segmentHDRMetadata reads the HDR metadata of a segment of a pre-split directory, its video stream
// video, as checkHDRSource reads a source's: its first keyframe's mastering display and light level
// first, given by firstFrame, its stream's filling in, its stream's Dolby Vision configuration record
// (see ffmpeg.FrameThenStream). Side data ffprobe gives in a form sptenc can not read are refused as
// checkHDRSource refuses them (see hdrSideDataRefusal), and so is a Dolby Vision base layer that is
// no HDR10 picture (see dolbyVisionBaseLayerRefusal), on every segment: checkHDRSource reads the
// first one alone. A read ended by the cancellation of the run returns its error as it is, not as a
// segment whose frame can not be read (see countCancelled).
func segmentHDRMetadata(ctx context.Context, path string, video *ffmpeg.FFProbeBinaryStream,
	firstFrame func(context.Context) (ffmpeg.FFProbeFrame, error)) (data ffmpeg.HDRSideData, err error) {
	name := "segment " + shellescape.Quote(filepath.Base(path))
	streamData, err := ffmpeg.ReadHDRSideData(video.SideDataList)
	if err != nil {
		return data, hdrSideDataRefusal(name, "stream", err)
	}
	frame, err := firstFrame(ctx)
	if err != nil {
		if countCancelled(ctx, err) {
			return data, err
		}
		return data, fmt.Errorf("failed to read the HDR metadata of the first frame of %s: %w", name, err)
	}
	frameData, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
	if err != nil {
		return data, hdrSideDataRefusal(name, "first frame", err)
	}
	data = ffmpeg.FrameThenStream(frameData, streamData)
	if err = dolbyVisionBaseLayerRefusal(name, data); err != nil {
		return ffmpeg.HDRSideData{}, err
	}
	return data, nil
}

// segmentHDRDifference returns why a segment of a directory of PQ segments (name), whose HDR
// metadata are hdr, can not be encoded with the first segment (firstName, first), nil when they
// agree, comparing in this order: the mastering display (see ffmpeg.MasteringDisplay.Equal), the
// content light level (see ffmpeg.LightLevel.Equal, 0 and 0 being none), Dolby Vision (a
// configuration record or an RPU, as the warning of the run tells it; two configuration records on
// their profile and their base layer's compatibility) and HDR10+. See
// probePreSplitSegments, WHY THE HDR METADATA OF PQ SEGMENTS ARE COMPARED, FROM THEIR FIRST FRAME.
func segmentHDRDifference(name, firstName string, hdr, first ffmpeg.HDRSideData) error {
	switch {
	case !hdr.MasteringDisplay.Equal(first.MasteringDisplay):
		return fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same mastering display",
			name, declaresMasteringDisplay(hdr.MasteringDisplay), firstName, declaresMasteringDisplay(first.MasteringDisplay))
	case !hdr.LightLevel.Equal(first.LightLevel):
		return fmt.Errorf("segment %s declares %s where %s declares %s: the segments of a directory must all declare the same content light level",
			name, declaresLightLevel(hdr.LightLevel), firstName, declaresLightLevel(first.LightLevel))
	case carriesDolbyVision(hdr) != carriesDolbyVision(first):
		return fmt.Errorf("segment %s carries %s where %s carries %s: the segments of a directory must all carry the same dynamic metadata",
			name, describeCarried("Dolby Vision", carriesDolbyVision(hdr)), firstName, describeCarried("Dolby Vision", carriesDolbyVision(first)))
	// two records describe two streams: the output keeps the first encode's and drops both, and the
	// warning and the tag of the run name the first segment's (see hdrSource.dynamicMetadataWarning)
	case !sameDolbyVisionRecord(hdr.DolbyVision, first.DolbyVision):
		return fmt.Errorf("segment %s carries %s where %s carries %s: the segments of a directory must all carry the same Dolby Vision profile and compatibility",
			name, dynamicMetadataCarried(hdr), firstName, dynamicMetadataCarried(first))
	case hdr.HDR10Plus != first.HDR10Plus:
		return fmt.Errorf("segment %s carries %s where %s carries %s: the segments of a directory must all carry the same dynamic metadata",
			name, describeCarried("HDR10+", hdr.HDR10Plus), firstName, describeCarried("HDR10+", first.HDR10Plus))
	}
	return nil
}

// declaresMasteringDisplay gives how a mastering display reads in a sentence: "the mastering
// display R(0.68,0.32) … L(1000,0.005)", "no mastering display" when it declares nothing (see
// ffmpeg.MasteringDisplay.None).
func declaresMasteringDisplay(md *ffmpeg.MasteringDisplay) string {
	if md.None() {
		return "no mastering display"
	}
	return "the mastering display " + md.String()
}

// declaresLightLevel gives how a content light level reads in a sentence: "the content light level
// MaxCLL 1000, MaxFALL 400 cd/m²", "no content light level" when it declares nothing, 0 and 0
// included (see ffmpeg.LightLevel.None).
func declaresLightLevel(ll *ffmpeg.LightLevel) string {
	if ll.None() {
		return "no content light level"
	}
	return "the content light level " + ll.String()
}

// carriesDolbyVision reports whether HDR side data carry Dolby Vision, as
// hdrSource.dynamicMetadataWarning tells it: a configuration record, or an RPU.
func carriesDolbyVision(data ffmpeg.HDRSideData) bool {
	return data.DolbyVision != nil || data.DolbyVisionRPU
}

// sameDolbyVisionRecord reports whether two Dolby Vision configuration records declare the same
// profile and the same compatibility of their base layer, true where either is nil: a record is
// compared on its presence elsewhere, and an RPU without a record has no profile to compare.
func sameDolbyVisionRecord(record, other *ffmpeg.DolbyVisionRecord) bool {
	return record == nil || other == nil ||
		record.Profile == other.Profile && record.BLCompatibilityID == other.BLCompatibilityID
}

// describeCarried gives how dynamic metadata carried or not reads in a sentence: "Dolby Vision
// dynamic metadata", "no Dolby Vision dynamic metadata".
func describeCarried(kind string, carried bool) string {
	if carried {
		return kind + " dynamic metadata"
	}
	return "no " + kind + " dynamic metadata"
}

func getFileSize(path string) (size int64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		err = fmt.Errorf("failed to stat path: %w", err)
		return
	}
	size = info.Size()
	return
}

// validateOutputPath checks that the output path has a .mkv extension, does not
// already exist and that its parent directory exists and is writable. The output
// file is only written at the very end of what can be a multi-day process, so a
// bad destination must be caught upfront.
func validateOutputPath(outputPath string) error {
	if filepath.Ext(outputPath) != ".mkv" {
		return errors.New("output file must have a .mkv extension")
	}
	if _, err := os.Stat(outputPath); err == nil {
		return fmt.Errorf("output file already exists: %s", shellescape.Quote(outputPath))
	}
	outputDir := filepath.Dir(outputPath)
	dirInfos, err := os.Stat(outputDir)
	if err != nil {
		return fmt.Errorf("output directory is not accessible: %w", err)
	}
	if !dirInfos.IsDir() {
		return fmt.Errorf("output file parent is not a directory: %s", shellescape.Quote(outputDir))
	}
	// Permission bits do not tell the whole story (ACLs, read-only mounts, Windows...):
	// actually try to create a file.
	probe, err := os.CreateTemp(outputDir, ".sptenc-write-test-*")
	if err != nil {
		return fmt.Errorf("output directory is not writable: %w", err)
	}
	probe.Close()
	if err = os.Remove(probe.Name()); err != nil {
		return fmt.Errorf("failed to remove the write test file: %w", err)
	}
	return nil
}

// removeInterruptedOutput removes outputFile when a run that started writing it returns err with its
// context cancelled: the run is reported as interrupted (reportRunEnd), and an interrupted run leaves
// no output file, as one interrupted before it writes the output does. What the file holds by then is
// not the output asked for: the remux of an encode, or of the remux command, without the covers of
// the original or the statistics tags, or a file ffmpeg or mkvpropedit was killed while writing.
// validateOutputPath refused an existing outputFile, so the file removed is the run's own. A run
// returning nil keeps its output, even when the signal came after its last step: it ends with status
// 0. A failure to remove it is printed, the run's status unchanged.
func removeInterruptedOutput(ctx context.Context, err error, outputFile string) {
	if err == nil || ctx.Err() == nil {
		return
	}
	if removeErr := os.Remove(outputFile); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
		fmt.Fprintf(liveprogress.Bypass(), "Failed to remove the output of the interrupted run %s: %s\n",
			shellescape.Quote(outputFile), removeErr)
	}
}

// hasAudioTracks returns true if there is at least one audio stream in the given stats.
func hasAudioTracks(stats ffmpeg.FFProbeStats) bool {
	for _, stream := range stats.Streams {
		if stream.CodecType == "audio" {
			return true
		}
	}
	return false
}

// warnAudioRefused says which audio streams of the file the output takes its audio from the remux will
// leave out, Matroska not holding their codec and ffmpeg not decoding it (see ffmpeg.RemuxAudioRefused):
// before the search, while stopping the run loses nothing. A warning and not a refusal: the output can
// hold everything else, and the file still holds them. The error is a cancellation alone.
func warnAudioRefused(ctx context.Context, w io.Writer, path string, stats ffmpeg.FFProbeStats, debug bool) error {
	var debugFunc func(string)
	if debug {
		debugFunc = func(msg string) { fmt.Fprintf(w, "DEBUG: %s\n", msg) }
	}
	refused, err := ffmpeg.RemuxAudioRefused(ctx, path, stats, func() { fmt.Fprintln(w, wholeFileReadLine) }, debugFunc)
	if err == nil && len(refused) > 0 {
		fmt.Fprintln(w, audioRefusedLine(refused, true))
	}
	return err
}

// AllAudioTracksPCM returns true if there is at least one audio stream in the given stats and
// all of them are PCM encoded, that of a Blu-ray and of a DVD included. A file without any audio is
// not "all PCM": there is nothing to compress to FLAC, and saying otherwise to the user is misleading.
func AllAudioTracksPCM(stats ffmpeg.FFProbeStats) bool {
	var audioTracks int
	for _, stream := range stats.Streams {
		if stream.CodecType == "audio" {
			switch stream.CodecName {
			case ffmpeg.CodecAudioPCM, ffmpeg.CodecAudioPCM24b, ffmpeg.CodecAudioPCMBluray, ffmpeg.CodecAudioPCMDVD:
			default:
				return false
			}
			audioTracks++
		}
	}
	return audioTracks > 0
}

// compressionLine is the line encode prints of the size of its output against its source's
// (fromSegments: the merge of the segments of a pre-split directory, the source of the final VMAF):
// the reduction and the bytes saved when the output is smaller or the same size, the growth and the
// bytes added when it is larger. An output can be larger, its video taking what the floor of every
// segment needs whatever the source's took: printed as a reduction, the difference, negative, came
// out of the unsigned size formatter as 2.00 EiB saved.
func compressionLine(originalSize, finalSize int64, fromSegments bool) string {
	label := "Compression"
	if fromSegments {
		label = "Compression (source video from segments vs final remux incl. audio/subtitles)"
	}
	sizes := fmt.Sprintf("\t%s: %s -> %s", label, cunits.ImportInBytes(float64(originalSize)), cunits.ImportInBytes(float64(finalSize)))
	if finalSize > originalSize {
		growth := finalSize - originalSize
		return fmt.Sprintf("%s (%s larger, %s more)", sizes,
			formatPercent(float64(growth)/float64(originalSize)*100), cunits.ImportInBytes(float64(growth)))
	}
	reduction := originalSize - finalSize
	return fmt.Sprintf("%s (%s reduction, %s saved)", sizes,
		formatPercent(float64(reduction)/float64(originalSize)*100), cunits.ImportInBytes(float64(reduction)))
}

// formatPercent formats a float64 as a percentage string with up to 1 decimal
// place, trimming trailing ".0" for whole numbers.
func formatPercent(v float64) string {
	s := strconv.FormatFloat(v, 'f', 1, 64)
	if strings.HasSuffix(s, ".0") {
		return s[:len(s)-2] + "%"
	}
	return s + "%"
}

// verifyColorMetadata checks the colours the output of encode declares, and warns via
// liveprogress.Bypass of every difference: the color range, the matrix, the transfer and the
// primaries, in its container (the track ffprobe reports) and in the bitstream of its first
// keyframe (see ffmpeg.BitstreamSideData, its packet copied into tempDir), one line per property
// that differs in either, naming where and the values read.
//
// Both are compared with what ffmpeg.RemuxSwapVideo writes: the values of the encoded video when it
// declares them, those of the source video stream otherwise (see ffmpeg.RemuxColorRange,
// ffmpeg.RemuxColorSpace, ffmpeg.RemuxColorTransfer and ffmpeg.RemuxColorPrimaries). Each warning
// names where the value it expected comes from: the source when the encoded video declares the same
// or none, the encoded video otherwise. A property neither declares is not compared.
//
// singleFile is true for the encode of a file, whose source is the original file itself: its master
// and its encodes convert no colors, so the transfer and the primaries the source declares are
// those of the pictures the output holds, and an output declaring others is warned about too, even
// when it declares what the encoded video does: an encoder writing another transfer or other
// primaries than its input's would otherwise go unseen, the remux declaring the encoded video's.
// The segments of a pre-split directory are compared with what the remux was meant to declare
// alone: an upscaler may have converted them, and the first segment's values are theirs.
//
// pq holds the matrix, the transfer and the primaries of a PQ source, which its passes take (see
// hdrSource.vmafPQ), and is zero for an SDR one: the output of a file as of a directory is compared
// with them, the pictures of every segment being scored under them. The range is not: a full range
// source comes out limited, converted when its master is written.
//
// The chroma location is compared too, with the location of the pictures the output holds (chroma,
// see outputChromaLocation; where it is unknown, the two places with each other, see
// verifyChromaLocation). An AV1 bitstream is expected to declare what AV1 can (see
// ffmpeg.AV1ChromaLocation): unknown for a location other than left and topleft. hevc_nvenc wrote no
// location into its encodes until its bitstream filter (see ffmpeg.HEVCNVEncEncodeQP): their
// Matroska track declared the source's topleft and their bitstream none, which decoders read as
// left, a container alone would not have shown it.
//
// # WHY THE BITSTREAM TOO
//
// Its colours are the ones ffmpeg's decoder gives the frames, and an encoder can drop there what
// the track declares: hevc_videotoolbox writes no fcc matrix in its bitstream by itself, under a
// track declaring it (see ffmpeg.HEVCVideoToolboxEncodeQP, which declares the colours for it). The
// other encoder functions declare none, and what their encoder drops is told here. The first
// keyframe alone is read, for the others: every segment is encoded by the same function, from
// pictures declaring the same colours. A segment of a directory whose frames declare others than its
// container, which is what the segments are compared by, is not seen.
//
// # EDGE CASES
//
//   - Two names of the same coefficients or of the same curve are no difference (see sameMatrix and
//     sameTransfer): they show the same pictures.
//   - Only the bitstream of HEVC and AV1 outputs is read, the codecs of sptenc's encoders. One that
//     can not be read is a warning, the container then being compared alone.
//
// It returns an error only when ctx is cancelled during a read, printing nothing then: the read
// killed by the cancellation is no failure of the output to report, and encode returns the
// cancellation, which main reports as an interruption with status 1. A Ctrl+C sent while the output
// was probed ended encode with status 0, a warning that the probe was killed and the line saying
// the encode was complete. Any other failure is a warning, the output being written.
func verifyColorMetadata(ctx context.Context, outputPath string, sourceStream *ffmpeg.FFProbeBinaryStream, encodedPath string,
	singleFile bool, pq ffmpeg.Colors, chroma chromaExpectation, tempDir string, debug bool) error {
	bypass := liveprogress.Bypass()
	outputStats, err := getStreamsInfos(ctx, outputPath, debug)
	if err != nil {
		if countCancelled(ctx, err) {
			return err
		}
		fmt.Fprintf(bypass, "WARNING: could not verify output color metadata: %s\n", err)
		return nil
	}
	outStream := outputStats.VideoTrackSkippingCovers()
	if outStream == nil {
		fmt.Fprintf(bypass, "WARNING: output file has no video stream, can not verify color metadata\n")
		return nil
	}
	var encodedStream *ffmpeg.FFProbeBinaryStream
	encodedStats, encodedErr := getStreamsInfos(ctx, encodedPath, debug)
	if encodedErr == nil {
		encodedStream = encodedStats.VideoTrackSkippingCovers()
	} else if countCancelled(ctx, encodedErr) {
		return encodedErr
	}
	// the frame of the first keyframe, read once for the colours and the chroma location
	var (
		frame    *ffmpeg.FFProbeFrame
		frameErr error
	)
	if outStream.CodecName == ffmpeg.CodecVideoHEVC || outStream.CodecName == ffmpeg.CodecVideoAV1 ||
		chroma.location != "" || pq != (ffmpeg.Colors{}) {
		printDebug := func(s string) {
			if debug {
				fmt.Fprintf(bypass, "DEBUG: %s\n", s)
			}
		}
		read, err := ffmpeg.BitstreamSideData(ctx, ffmpeg.BitstreamSideDataConfig{Path: outputPath, Codec: outStream.CodecName,
			TempDir: tempDir, Debug: printDebug, Reading: "colours and chroma location"})
		if countCancelled(ctx, err) {
			return err
		}
		if err == nil {
			frame = &read
		}
		frameErr = err
	}
	if encodedErr != nil {
		fmt.Fprintf(bypass, "WARNING: could not probe the encoded video for its color metadata: %s\n", encodedErr)
	}
	if frameErr != nil {
		fmt.Fprintf(bypass, "WARNING: could not read the colours of the output's bitstream: %s\n", frameErr)
	}
	container := declaredColors(outStream)
	var bitstream *ffmpeg.Colors
	if frame != nil {
		colors := declaredColors(&ffmpeg.FFProbeBinaryStream{ColorRange: frame.ColorRange, ColorSpace: frame.ColorSpace,
			ColorPrimaries: frame.ColorPrimaries, ColorTransfer: frame.ColorTransfer})
		bitstream = &colors
	}
	for _, warning := range colorsWarnings(colorExpectations(sourceStream, encodedStream, singleFile, pq), container, bitstream) {
		fmt.Fprintln(bypass, warning)
	}
	verifyChromaLocation(bypass, outStream, frame, frameErr, chroma)
	return nil
}

// colorExpectation is a value the output of encode is expected to declare, and what declares it
// (origin, in the warnings).
type colorExpectation struct {
	value, origin string
}

// outputColorExpectations holds, for each colour property of the output of encode, the values it is
// compared with, in order (see colorExpectations): none for a property that is not compared.
type outputColorExpectations struct {
	colorRange, matrix, transfer, primaries []colorExpectation
}

// colorExpectations returns what verifyColorMetadata compares the colours of the output with, from
// the streams of the source and of the encoded video (nil when it could not be probed): see there
// for singleFile and pq.
func colorExpectations(sourceStream, encodedStream *ffmpeg.FFProbeBinaryStream, singleFile bool, pq ffmpeg.Colors) (expected outputColorExpectations) {
	source := declaredColors(sourceStream)
	remuxed := declaredColors(&ffmpeg.FFProbeBinaryStream{
		ColorRange:     ffmpeg.RemuxColorRange(sourceStream, encodedStream),
		ColorSpace:     ffmpeg.RemuxColorSpace(sourceStream, encodedStream),
		ColorTransfer:  ffmpeg.RemuxColorTransfer(sourceStream, encodedStream),
		ColorPrimaries: ffmpeg.RemuxColorPrimaries(sourceStream, encodedStream),
	})
	// the value the remux writes, the source's when the encoded video declares the same or none
	written := func(value, sourceValue string) []colorExpectation {
		switch value {
		case "":
			return nil
		case sourceValue:
			return []colorExpectation{{value, "source"}}
		default:
			return []colorExpectation{{value, "encoded video"}}
		}
	}
	expected.colorRange = written(remuxed.Range, source.Range)
	if pq != (ffmpeg.Colors{}) {
		expected.matrix = []colorExpectation{{pq.Matrix, "source"}}
		expected.transfer = []colorExpectation{{pq.Transfer, "source"}}
		expected.primaries = []colorExpectation{{pq.Primaries, "source"}}
		return
	}
	expected.matrix = written(remuxed.Matrix, source.Matrix)
	expected.transfer = written(remuxed.Transfer, source.Transfer)
	expected.primaries = written(remuxed.Primaries, source.Primaries)
	if singleFile {
		if source.Transfer != "" && source.Transfer != remuxed.Transfer {
			expected.transfer = append(expected.transfer, colorExpectation{source.Transfer, "source"})
		}
		if source.Primaries != "" && source.Primaries != remuxed.Primaries {
			expected.primaries = append(expected.primaries, colorExpectation{source.Primaries, "source"})
		}
	}
	return
}

// colorsWarnings returns the warnings of verifyColorMetadata for the colours the output declares in
// its container and in its bitstream (nil when it was not read), "" for none, against the values
// expected: one per property, on the first of its values that either place differs from.
func colorsWarnings(expected outputColorExpectations, container ffmpeg.Colors, bitstream *ffmpeg.Colors) (warnings []string) {
	var read ffmpeg.Colors
	if bitstream != nil {
		read = *bitstream
	}
	value := func(v string) string {
		if v == "" {
			return "none"
		}
		return v
	}
	for _, property := range []struct {
		name            string
		expected        []colorExpectation
		container, read string
		same            func(a, b string) bool
	}{
		{"color_range", expected.colorRange, container.Range, read.Range, sameValue},
		{"colorspace", expected.matrix, container.Matrix, read.Matrix, sameMatrix},
		{"color_trc", expected.transfer, container.Transfer, read.Transfer, sameTransfer},
		{"color_primaries", expected.primaries, container.Primaries, read.Primaries, sameValue},
	} {
		for _, want := range property.expected {
			inContainer := !property.same(property.container, want.value)
			inBitstream := bitstream != nil && !property.same(property.read, want.value)
			var where string
			switch {
			case inContainer && inBitstream && property.container == property.read:
				where = fmt.Sprintf("its container and its bitstream (%s)", value(property.container))
			case inContainer && inBitstream:
				where = fmt.Sprintf("its container (%s) and in its bitstream (%s)", value(property.container), value(property.read))
			case inContainer:
				where = fmt.Sprintf("its container (%s)", value(property.container))
			case inBitstream:
				where = fmt.Sprintf("its bitstream (%s)", value(property.read))
			default:
				continue
			}
			warnings = append(warnings, fmt.Sprintf("WARNING: output %s in %s does not match the %s (%s)",
				property.name, where, want.origin, value(want.value)))
			break
		}
	}
	return
}

// chromaExpectation is the chroma location the output of encode is expected to declare (see
// outputChromaLocation), and what it is (origin, in the warnings): empty when it is not known.
type chromaExpectation struct {
	location, origin string
}

// outputChromaLocation returns the chroma location the pictures of the output of encode are sited
// at, which it must declare, and where it comes from: the left for pictures sptenc subsampled
// itself (converted: an RGB or full chroma source, or the masters of the segments of a directory
// sptenc converts, see ffmpeg.FullChromaToMasterFilter); the location a 4:2:0 YUV source (the
// file, or the first segment of a directory) declares, its chroma not resampled on its way (see
// ffmpeg.EncodeChromaLocation); otherwise the location the first input of the encodes declares
// (firstInput, probed: the master of a 4:2:2 file, converted to 4:2:0 by ffmpeg, which sites its
// chroma as the build does), nothing for an input that is not 4:2:0 (a directory of 4:2:2 segments,
// converted by each encode). Nothing either for a source declaring none: nothing tells where its
// chroma sits.
func outputChromaLocation(ctx context.Context, source *ffmpeg.FFProbeBinaryStream, converted bool, firstInput string, debug bool) chromaExpectation {
	switch {
	case converted:
		return chromaExpectation{"left", "master"}
	case source == nil:
		return chromaExpectation{}
	case ffmpeg.IsYUV420(source.PixFmt):
		return chromaExpectation{ffmpeg.EncodeChromaLocation(source), "source"}
	}
	stats, err := getStreamsInfos(ctx, firstInput, debug)
	if err != nil {
		return chromaExpectation{}
	}
	return chromaExpectation{ffmpeg.EncodeChromaLocation(stats.VideoTrackSkippingCovers()), "master"}
}

// verifyChromaLocation is verifyColorMetadata's comparison of the chroma location of the output
// (outStream, its probe) with the one its pictures are sited at (chroma), warning on bypass of each
// place declaring another: its container, and the bitstream of its first keyframe (frame, the frame
// it decodes to, nil when it was not read or could not be, for the reason frameErr gives). Where
// that location is not known, the container and the bitstream are compared with each other, each
// declaring one, and their disagreement is warned about.
//
// # WHY THE CONTAINER AGAINST THE BITSTREAM
//
// Where sptenc does not know the location of the pictures, it can still see an output that says
// two things: the encodes of a pre-split directory of 4:2:2 segments declaring topleft, converted
// to 4:2:0 by hevc_nvenc's own encode (no bitstream filter, the input not being 4:2:0: see
// ffmpeg.EncodeChromaLocation), came out with a Matroska track declaring topleft and a bitstream
// declaring nothing, which ffmpeg's decoder reads as left, and the end check said nothing. Which of
// the two the pictures follow depends on how the build converted them, so neither is named right.
//
// # EDGE CASES
//
//   - A place declaring no location, or an unspecified one (an AV1 sequence header writing unknown
//     included), contradicts nothing and is not compared: an HEVC bitstream declaring none reads
//     as left, so an HEVC output always has a location to compare.
//   - The container of an AV1 output is read as AV1 can declare it (see ffmpeg.AV1ChromaLocation):
//     a track declaring center over a sequence header declaring unknown is no disagreement.
//   - Only HEVC and AV1 outputs are read, the codecs of sptenc's encoders (see
//     ffmpeg.BitstreamSideData).
func verifyChromaLocation(bypass io.Writer, outStream *ffmpeg.FFProbeBinaryStream, frame *ffmpeg.FFProbeFrame, frameErr error,
	chroma chromaExpectation) {
	declared := func(location string) string {
		if location == "" {
			return ffmpeg.ChromaLocationUnspecified
		}
		return location
	}
	if chroma.location != "" && outStream.ChromaLocation != chroma.location {
		fmt.Fprintf(bypass, "WARNING: output chroma_location (%s) does not match the %s (%s)\n",
			declared(outStream.ChromaLocation), chroma.origin, chroma.location)
	}
	expected := chroma.location
	container := outStream.ChromaLocation
	if outStream.CodecName == ffmpeg.CodecVideoAV1 {
		expected = ffmpeg.AV1ChromaLocation(expected)
		container = ffmpeg.AV1ChromaLocation(container)
	}
	switch {
	case frameErr != nil:
		fmt.Fprintf(bypass, "WARNING: could not read the chroma location the output's bitstream declares: %s\n", frameErr)
	case frame == nil:
	case chroma.location != "":
		if declared(frame.ChromaLocation) != expected {
			fmt.Fprintf(bypass, "WARNING: the output's bitstream declares the %s chroma location, where its pictures are sited at the %s's (%s)\n",
				declared(frame.ChromaLocation), chroma.origin, chroma.location)
		}
	case declared(frame.ChromaLocation) != ffmpeg.ChromaLocationUnspecified && declared(container) != ffmpeg.ChromaLocationUnspecified &&
		frame.ChromaLocation != container:
		fmt.Fprintf(bypass, "WARNING: the output's bitstream declares the %s chroma location, its container the %s one: ffmpeg's decoder reads the bitstream's\n",
			frame.ChromaLocation, outStream.ChromaLocation)
	}
}

// verifyHDRMetadata checks the HDR metadata of the output of a PQ encode, and warns via
// liveprogress.Bypass of every difference with the source's, naming what differs and where: the
// mastering display and the light level the output declares in its container (the side data of its
// video stream, one line per kind) and in the bitstream of every keyframe (see
// ffmpeg.KeyframesHDRSideData, one line per kind and value read, see
// keyframesStaticMetadataWarnings). Nothing is printed when they agree. The colours of the output
// are verifyColorMetadata's to compare. The source is what checkHDRSource read of it (hdr: its first
// keyframe's mastering display and light level, its stream's filling in, see
// ffmpeg.FrameThenStream), the first segment for a pre-split directory. For an SDR source (hdr.pq
// false) nothing is read and nothing is printed.
//
// # WHY THE CONTAINER AND THE BITSTREAM APART
//
// Copied to a raw stream, the video of the output keeps what its bitstream declares and nothing of
// its Matroska container, and a decoded frame of the output shows the container's values where its
// bitstream holds none (see ffmpeg.BitstreamSideData): read from a decoded frame, an encode holding
// them in its container alone, as av1_nvenc writes it, would pass. The container is read from the side
// data of the stream alone, the bitstream from the keyframes' own SEI messages or metadata OBUs,
// and each is compared with the source.
//
// # WHY EVERY KEYFRAME
//
// The segments are encoded one by one and an encoder can keep the metadata in some and lose it in
// others: hevc_nvenc given a lookahead of 32 frames writes it as zeros on the keyframes it encodes in
// the last 28 frames of a segment, every keyframe of a segment of 28 frames or fewer (what sptenc
// writes there itself, see ffmpeg/README.md, The static metadata of the hardware encoders), which a
// reading of the first keyframe, the first segment's, does not see.
//
// # WHY A CANCELLATION IS RETURNED
//
// It returns an error only when ctx is cancelled during a read, printing nothing then, as
// verifyColorMetadata: a read killed by the cancellation is no failure of the output to report, and
// encode returns the cancellation, which main reports as an interruption with status 1. The reading
// of every keyframe copies the whole output, the step of the end of a run a Ctrl+C is the likeliest
// to land in on a long film. Any other failure is a warning, the output being written.
//
// # WHY THE VALUES ARE SAID AS THEY ARE READ
//
// A mastering display and a light level of zeros count as none (see ffmpeg.MasteringDisplay.None
// and ffmpeg.LightLevel.None), but a warning says which one it read: hevc_nvenc given a lookahead
// writes a mastering display SEI of zeros, which ffprobe reads as an entry holding no value, and a
// light level SEI of 0 and 0, where the source declares both; "none" says
// the place holds no entry at all.
func verifyHDRMetadata(ctx context.Context, outputPath string, hdr hdrSource, debug bool) error {
	if !hdr.pq {
		return nil
	}
	bypass := liveprogress.Bypass()
	printDebug := func(s string) {
		if debug {
			fmt.Fprintf(bypass, "DEBUG: %s\n", s)
		}
	}
	outputStats, err := getStreamsInfos(ctx, outputPath, debug)
	if err != nil {
		if countCancelled(ctx, err) {
			return err
		}
		fmt.Fprintf(bypass, "WARNING: could not verify the output's HDR metadata: %s\n", err)
		return nil
	}
	outStream := outputStats.VideoTrackSkippingCovers()
	if outStream == nil {
		fmt.Fprintf(bypass, "WARNING: output file has no video stream, can not verify its HDR metadata\n")
		return nil
	}
	// the light level measured on the source where it was measured (see planLightLevel)
	expected := hdr.sideData
	expected.LightLevel = hdr.light.expected(expected.LightLevel)
	if container, err := ffmpeg.ReadHDRSideData(outStream.SideDataList); err != nil {
		fmt.Fprintf(bypass, "WARNING: could not read the HDR metadata of the output's container: %s\n", err)
	} else {
		for _, warning := range hdrStaticMetadataWarnings("container", expected, container, hdr.light.reference()) {
			fmt.Fprintln(bypass, warning)
		}
	}
	keyframes, err := ffmpeg.KeyframesHDRSideData(ctx, ffmpeg.KeyframesHDRSideDataConfig{Path: outputPath,
		Codec: outStream.CodecName, Debug: printDebug,
		RuntimeError: func(err error) { printRuntimeError(ctx, bypass, "", err) }})
	switch {
	case countCancelled(ctx, err):
		return err
	case err != nil:
		fmt.Fprintf(bypass, "WARNING: could not read the HDR metadata of the output's keyframes: %s\n", err)
	case len(keyframes) == 0:
		fmt.Fprintf(bypass, "WARNING: could not read the HDR metadata of the output's keyframes: no packet is flagged as one\n")
	default:
		for _, warning := range keyframesStaticMetadataWarnings(expected, keyframes, hdr.light.reference()) {
			fmt.Fprintln(bypass, warning)
		}
	}
	return nil
}

// keyframesStaticMetadataWarnings returns the warnings of verifyHDRMetadata for the bitstream of the
// output, read keyframe by keyframe (keyframes, see ffmpeg.KeyframesHDRSideData), against the
// source's: one per kind (the mastering display, then the light level) and per value read that
// differs from the source's (see ffmpeg.MasteringDisplay.Equal and ffmpeg.LightLevel.Equal), in the
// order of the first keyframe holding it, giving how many keyframes hold it and the time of the
// first and of the last one. A line per keyframe would print one per segment of an encode.
//
// lightReference names what the light level is compared with: "the source", or "the value measured
// on the source" where it was measured (see lightLevelPlan.reference).
func keyframesStaticMetadataWarnings(source ffmpeg.HDRSideData, keyframes []ffmpeg.KeyframeHDR, lightReference string) (warnings []string) {
	type difference struct {
		value       string
		count       int
		first, last string
	}
	var kinds [2][]*difference // the mastering display, the light level
	add := func(kind int, value, time string) {
		for _, d := range kinds[kind] {
			if d.value == value {
				d.count++
				d.last = time
				return
			}
		}
		kinds[kind] = append(kinds[kind], &difference{value: value, count: 1, first: time, last: time})
	}
	for _, keyframe := range keyframes {
		if !keyframe.Data.MasteringDisplay.Equal(source.MasteringDisplay) {
			add(0, describeMasteringDisplay(keyframe.Data.MasteringDisplay), keyframe.Time)
		}
		if !keyframe.Data.LightLevel.Equal(source.LightLevel) {
			add(1, keyframe.Data.LightLevel.String(), keyframe.Time)
		}
	}
	for kind, what := range [2]struct{ name, reference, source string }{
		{"mastering display", "the source", describeMasteringDisplay(source.MasteringDisplay)},
		{"content light level", lightReference, source.LightLevel.String()},
	} {
		for _, d := range kinds[kind] {
			where := "at " + keyframeTime(d.first)
			if d.count > 1 {
				where = "from " + keyframeTime(d.first) + " to " + keyframeTime(d.last)
			}
			warnings = append(warnings, fmt.Sprintf("WARNING: output %s in its bitstream (%s) does not match %s (%s) on %d of %d keyframes, %s",
				what.name, d.value, what.reference, what.source, d.count, len(keyframes), where))
		}
	}
	return
}

// keyframeTime gives the time of a keyframe, as ffprobe prints it in seconds (pts_time), as a
// duration to the millisecond ("1m2.5s"), as it is printed when it is no number ("N/A").
func keyframeTime(seconds string) string {
	value, err := strconv.ParseFloat(seconds, 64)
	if err != nil {
		return seconds
	}
	return (time.Duration(value * float64(time.Second))).Round(time.Millisecond).String()
}

// hdrStaticMetadataWarnings returns the warnings of verifyHDRMetadata for one place of the output
// (place: "container" or "bitstream"), whose HDR side data is output, against the source's: one for
// the mastering display, one for the light level, each when they differ (see
// ffmpeg.MasteringDisplay.Equal and ffmpeg.LightLevel.Equal, which take a value of zeros for none).
// lightReference names what the light level is compared with (see keyframesStaticMetadataWarnings).
func hdrStaticMetadataWarnings(place string, source, output ffmpeg.HDRSideData, lightReference string) (warnings []string) {
	if !output.MasteringDisplay.Equal(source.MasteringDisplay) {
		warnings = append(warnings, fmt.Sprintf("WARNING: output mastering display in its %s (%s) does not match the source (%s)",
			place, describeMasteringDisplay(output.MasteringDisplay), describeMasteringDisplay(source.MasteringDisplay)))
	}
	if !output.LightLevel.Equal(source.LightLevel) {
		warnings = append(warnings, fmt.Sprintf("WARNING: output content light level in its %s (%s) does not match %s (%s)",
			place, output.LightLevel, lightReference, source.LightLevel))
	}
	return
}

// describeMasteringDisplay gives a mastering display as a warning of verifyHDRMetadata says it:
// "none" when there is no entry, "no value: zeros or values out of range" for an entry holding
// neither chromaticities nor luminances, its values otherwise (see ffmpeg.MasteringDisplay.String:
// an entry holding one group of the two gives that group alone). An entry of no value is what
// ffmpeg's HEVC decoder makes of a mastering display SEI whose chromaticities and luminances are
// each out of the ranges it accepts, a message of zeros among them, and the reading of the
// keyframes reads that SEI as it does (see ffmpeg.KeyframesHDRSideData): the two causes are told
// apart by neither. An AV1 metadata OBU of zeros is read as a display of zeros, as ffmpeg's AV1
// decoders read it, and said so.
func describeMasteringDisplay(md *ffmpeg.MasteringDisplay) string {
	switch {
	case md == nil:
		return "none"
	case md.None():
		return "no value: zeros or values out of range"
	default:
		return md.String()
	}
}

/*
 * The frames of a pre-split directory against the original file
 */

// originalFrames is what the frames of a pre-split directory are compared with: the frames of the
// video of the original file (--original-file), counted by decoding it before the search
// (countOriginalFrames). usable is false when they are not compared: the original holds no video
// but maybe an attached picture, a frame rate can not be read, the count failed, or the frame rate
// of the original varies. Each of those cases was said when it was found.
type originalFrames struct {
	usable bool
	count  int    // the frames of its first video stream, decoded
	rate   string // the frame rate that stream declares, as ffprobe writes it
}

// checkSegmentsFrames counts the frames of the video of the original file and of every segment of a
// pre-split directory, and compares their sum with the original's, before anything long is written:
// a difference is a warning, said while interrupting the run loses nothing. It returns what was
// found of the original and the sum of the segments, for checkOutputFrames to compare the output
// with once it is written. err is the cancellation of the run, or the failure of a segment's count.
// Nothing is written: a run ending here leaves its working directory empty, which the cleanup of
// encode removes unannounced.
//
// # WHY THE SEGMENTS ARE COUNTED AGAINST THE ORIGINAL FILE
//
// The remux lays the audio and subtitles of the original file over the encoded video, which holds
// the frames of the segments and nothing else: the frame checks of the run compare each encode with
// its segment and the merge of the encodes with the merge of the segments, never the segments with
// the file they were cut from. A frame the tool making the segments lost or added put every picture
// after it a frame away from its sound, in an output that passed every check. Counted here, the
// difference is told before the search, its offset at the end of the output with it.
//
// # WHY THE SUM OF THE SEGMENTS
//
// It is what the output holds: each encode is counted and must hold its segment's count (see
// core.FindAllSegmentsQP), and the masters of a directory are written frame for frame from their
// segments (see writeSegmentsMasters). No merge of the segments is written before the search: the
// counts need none, and that merge is the reference of the final VMAF, written after the search.
//
// # WHY DECODED
//
// The frames are those a decoder gives, which is what every later step reads: a packet count would
// not tell a segment cut by stream copy in the middle of a group of pictures, whose first frames do
// not decode. The segments are decoded as the run reads them: in software when they get masters (the
// masters are written from a software decode, see liveSegmentsMasters), with the run's hardware
// decoder otherwise, as the search counts them and the encoders read them.
//
// # WHY A WARNING AND NOT A REFUSAL
//
// The original file can legitimately be another version of the content, only there for its audio and
// subtitles, and the segments can hold on purpose fewer frames than it (a trimmed end): the user is the
// one who knows. The warning gives both counts and the offset the audio would have, and says that
// nothing has been encoded yet.
//
// # EDGE CASES
//
//   - At another frame rate than the segments', the durations are compared within half a frame of
//     the segments (see compareFrames).
//   - A warning says that the frames differ, not where: sptenc has nothing to compare one segment
//     with. A frame lost in one segment and one added in another cancel out.
//   - --skip-original-frame-check turns the comparison off, nothing of it is counted nor printed:
//     the frame checks of the encodes and before the final VMAF are not this one.
//   - measured, when not nil, is the sum of the segments' frames the measure of their light level
//     decoded (see liveMeasureSegmentsLightLevel), decoded as the count decodes them: they are not
//     decoded a second time.
func checkSegmentsFrames(ctx context.Context, out io.Writer, originalPath string, originalStats ffmpeg.FFProbeStats,
	segments []string, durations []time.Duration, segmentsRate string, segmentsMasters, debug bool,
	dec ffmpeg.HWDecoderConfig, measured *int) (original originalFrames, segmentsFrames int, err error) {
	if original, err = countOriginalFrames(ctx, out, originalPath, originalStats, segmentsRate, segments[0], debug, dec); err != nil {
		return
	}
	if measured != nil {
		segmentsFrames = *measured
	} else {
		fmt.Fprintln(out, "Counting the frames of the segments...")
		segmentsDecoder := dec
		if segmentsMasters {
			segmentsDecoder = ffmpeg.HWDecoderConfig{} // see the comment of this function, WHY DECODED
		}
		start := time.Now()
		if segmentsFrames, err = liveCountSegmentsFrames(ctx, segments, durations, debug, segmentsDecoder); err != nil {
			return
		}
		fmt.Fprintf(out, "\tCounted %d %s in the %d %s in %s\n", segmentsFrames, pluralize(segmentsFrames, "frame", "frames"),
			len(segments), pluralize(len(segments), "segment", "segments"), time.Since(start).Round(time.Second))
	}
	for _, line := range segmentsComparisonLines(segmentsFrames, segmentsRate, original) {
		fmt.Fprintln(out, line)
	}
	return
}

// countOriginalFrames counts the frames of the video of the original file (path, stats its probe),
// for checkSegmentsFrames. The segments declare segmentsRate, the first of them being named
// firstSegment. Every case where the frames are not compared is said, as a line or a warning, and
// the run goes on: original is then not usable. err is the cancellation of the run alone.
//
// # WHY AN ATTACHED PICTURE IS NOT THE ORIGINAL'S VIDEO
//
// ffmpeg exposes a cover image as a video stream of one frame (a Matroska attachment, an MP4 cover):
// an audio original carrying its cover art would be compared as one frame against the whole of the
// segments, a warning of their whole duration on a sound run. The count decodes the first video
// stream that is not a cover (0:V:0, see ffmpeg.CountFrames), so an original listing a cover before
// its video is compared on its video, as the probe here reads it (originalVideo).
//
// # WHY A VARIABLE FRAME RATE ORIGINAL IS NOT COMPARED
//
// Its count says nothing of how long its video lasts. Measured: 1 s at 24 fps and 1 s at 30 fps joined
// by stream copy into Matroska declare 24/1, decode to 54 frames and last 2 s. Segments holding those
// 54 frames at 24 fps last 2.25 s, and the counts agree; segments converted to the 48 frames of 2 s at
// 24 fps last what its audio does, and the counts differ. An agreeing count would assert a sync that
// is wrong: the frame rate is measured as the master of a source measures it (see
// FFProbeBinaryStream.IsConstantFrameRate), and a variable one is said and not compared.
//
// # WHY THE ORIGINAL'S DECLARED RATE IS CHECKED
//
// The segments must declare the original's rate (the search compares them), and their encodes and
// the merge number the frames at it, while the output takes its audio from the original. An original
// whose frames last another time than that rate gives them puts the output's video off its audio by
// as much: measured, an original of 120 frames of 41.71 ms declaring 29579/1215 (24.345 fps, an MP4
// average carried into Matroska by a stream copy), cut by ffmpeg's segment muxer into segments
// declaring the same, came out of encode with status 0, the frames of the original and of the output
// agreeing, and the last frame of the output at 4.888 s where the original has it at 4.963 s. Said
// as the variable frame rate of an original is said, a warning before the search, the original
// being possibly another version of the content (see checkSegmentsFrames); the counts are compared
// all the same, the segments' rate being the original's. The bound is the master's, a Matroska
// approximation compared as the usual rate it stands for (see declaredRateDrift).
//
// # WHY A RATE IS CHECKED BEFORE THE COUNT
//
// The comparison needs both rates as numbers, read as core.SameFrameRate reads them (positive whole
// terms): one it can not read is said before the decode, which would be spent for nothing.
func countOriginalFrames(ctx context.Context, out io.Writer, path string, stats ffmpeg.FFProbeStats,
	segmentsRate, firstSegment string, debug bool, dec ffmpeg.HWDecoderConfig) (original originalFrames, err error) {
	fmt.Fprintln(out, "Counting the frames of the original file...")
	video, notCompared := originalVideo(stats)
	if video == nil {
		fmt.Fprintln(out, notCompared)
		return
	}
	if !readableFrameRate(video.RFrameRate) {
		fmt.Fprintf(out, "WARNING: the original file declares a frame rate of %q, which sptenc can not read: its frames are not compared with the segments'.\n",
			video.RFrameRate)
		return
	}
	if !readableFrameRate(segmentsRate) {
		fmt.Fprintf(out, "WARNING: segment %s declares a frame rate of %q, which sptenc can not read: the frames of the original file are not compared with the segments'.\n",
			shellescape.Quote(filepath.Base(firstSegment)), segmentsRate)
		return
	}
	start := time.Now()
	counted, _, countErr := liveProbeVideoCF(ctx, path, debug, dec)
	if countErr != nil {
		if countCancelled(ctx, countErr) {
			err = countErr
			return
		}
		fmt.Fprintf(out, "WARNING: could not count the frames of the original file, its frames are not compared with the segments': %s\n", countErr)
		return
	}
	fmt.Fprintf(out, "\tCounted %d %s in %s\n", counted.NbReadFrames, pluralize(counted.NbReadFrames, "frame", "frames"),
		time.Since(start).Round(time.Second))
	if !counted.IsConstantFrameRate() {
		fmt.Fprintf(out, "WARNING: the frame rate of the original file varies (its frames last from %s to %s, it declares %s fps): the output is at a constant frame rate, so its audio and subtitles may drift against the pictures, and comparing frame counts can not tell whether they do. Its frames are not compared with the segments'.\n",
			counted.ShortestFrameDuration, counted.LongestFrameDuration, counted.RFrameRate)
		return
	}
	// constant, but at the rate it declares? (see WHY THE ORIGINAL'S DECLARED RATE IS CHECKED)
	if drift, driftErr := declaredRateDrift(counted); driftErr != nil {
		fmt.Fprintf(out, "WARNING: the frames of the original file are not compared with its declared frame rate: %s\n", driftErr)
	} else if drift != (rateDrift{}) && drift.compared == "" {
		fmt.Fprintf(out, "WARNING: the frames of the original file %s: segments holding them at that rate end %s against its frames, more than half a frame, and so does the video of the output against its audio. Declare the frames' own rate in the original file and in the segments (a stream copy given -r).\n",
			drift.frames, drift.end)
	} else if drift != (rateDrift{}) {
		fmt.Fprintf(out, "WARNING: the frames of the original file %s: numbered at %s, they end %s against its frames, more than half a frame; segments holding them at the declared rate end %s, and so does the video of the output against its audio. Declare the frames' own rate in the original file and in the segments (a stream copy given -r).\n",
			drift.frames, drift.compared, drift.end, drift.declaredEnd)
	}
	return originalFrames{usable: true, count: counted.NbReadFrames, rate: video.RFrameRate}, nil
}

// originalVideo returns the video stream of the original file whose frames are compared with the
// segments' (see countOriginalFrames): its first video stream that is not an attached picture, the
// one its count decodes (0:V:0, see ffmpeg.FFProbeStats.VideoTrackSkippingCovers), wherever its
// covers are listed. Otherwise video is nil and notCompared the line saying why.
func originalVideo(stats ffmpeg.FFProbeStats) (video *ffmpeg.FFProbeBinaryStream, notCompared string) {
	if video = stats.VideoTrackSkippingCovers(); video != nil {
		return video, ""
	}
	if stats.VideoTrack() == nil {
		return nil, "\tThe original file holds no video stream: its frames are not compared with the segments'."
	}
	return nil, "\tThe original file holds no video stream but an attached picture: its frames are not compared with the segments'."
}

// readableFrameRate reports whether rate is a frame rate the comparison of frames can compute with:
// one core.SameFrameRate reads, of positive whole terms, which frameRateValue then reads the same way
// (TestFrameRateValueReadsWhatCoreReads holds the two together). big.Rat's own parser would take 0/1,
// whose duration is a division by zero, and the decimals 29.97 or 1e3, which core never reads.
func readableFrameRate(rate string) bool {
	_, err := core.SameFrameRate(rate, rate)
	return err == nil
}

// frameRateValue reads rate as core.SameFrameRate does, "num/den" or "num" alone, each term a whole
// number in base 10 once its spaces are trimmed and above 0, and returns it as an exact number; nil when
// it is not such a rate.
//
// # WHY NOT big.Rat's PARSER
//
// It does not read the strings core reads: "24/+1", " 24/1" and "24 / 1" are rates for core and not for
// big.Rat.SetString, which returns nil for them, and "024/1" is 24 for core and 20 for it (an octal
// literal). A rate core accepted would then be a nil number in the arithmetic of compareFrames, or
// another rate than the one the run decided on.
func frameRateValue(rate string) *big.Rat {
	numerator, denominator, isFraction := strings.Cut(rate, "/")
	if !isFraction {
		denominator = "1"
	}
	num, err := strconv.ParseInt(strings.TrimSpace(numerator), 10, 64)
	if err != nil || num <= 0 {
		return nil
	}
	den, err := strconv.ParseInt(strings.TrimSpace(denominator), 10, 64)
	if err != nil || den <= 0 {
		return nil
	}
	return big.NewRat(num, den)
}

// probeOriginalFile probes the original file of a pre-split directory (path), refusing it when ffprobe
// can not read it: the remux takes the audio, subtitles and other streams of the output from it, with
// the same library, and the run paid the whole search to fail there. A cancellation during the probe
// is returned as it is, not as a file that can not be read (see countCancelled).
func probeOriginalFile(ctx context.Context, path string, debug bool) (stats ffmpeg.FFProbeStats, err error) {
	if stats, err = getStreamsInfos(ctx, path, debug); err != nil {
		if countCancelled(ctx, err) {
			return
		}
		err = fmt.Errorf("the original file %s can not be read: %w; the remux takes the audio, subtitles and other streams of the output from it",
			shellescape.Quote(path), err)
	}
	return
}

// countCancelled reports whether the count or the probe that returned err ended because the run was
// cancelled. It reads the context and not the error: ffmpeg and ffprobe killed by the cancellation
// return the kill's error (a signal on Unix, exit status 1 on Windows), which does not wrap
// context.Canceled, where a context cancelled before the start returns one that does. The context
// covers both.
func countCancelled(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() != nil
}

// usualFrameRate returns rate as a number for the arithmetic of durations, read by frameRateValue, a
// Matroska approximation of a usual rate replaced by that rate (see matroskaApproximatedRate): 19001/317
// is 60000/1001. nil when rate can not be read (see readableFrameRate).
//
// # WHY THE USUAL RATE
//
// Matroska stores the frame duration in nanoseconds and ffmpeg reads 60000/1001 back as 19001/317. A
// conversion of 1463 frames at 24000/1001 by the fps filter to 60000/1001 gives 3657 frames, exactly
// half a frame of 59.94 fps away from the original's duration, the tolerance of compareFrames: written
// into Matroska, they declare 19001/317, which puts them 3.2 µs over it. Read at the usual rate they are
// what they are, on the bound.
func usualFrameRate(rate string) *big.Rat {
	value := frameRateValue(rate)
	if value == nil || !readableFrameRate(rate) {
		return nil
	}
	// The approximation is looked for on the number as written by big.Rat, which its parser reads.
	if usual, found := matroskaApproximatedRate(value.RatString()); found {
		value = frameRateValue(usual)
	}
	return value
}

// frameComparison is how a number of frames compares with the original file's (see compareFrames).
type frameComparison struct {
	sameRate bool    // the two are at the same frame rate: the counts were compared
	agree    bool    // the same count, or durations within half a frame of the frames compared
	short    bool    // the frames compared are fewer, or last less, than the original's
	frames   int     // the difference of the counts, at the same rate
	offset   float64 // milliseconds: the difference of the durations, whatever the rates
	// the durations, in seconds, for the lines at another rate
	seconds, originalSeconds float64
}

// compareFrames compares frames, at the frame rate rate, with the originalCount frames of the original
// file, at originalRate. Both rates must be readable (see readableFrameRate). At the same rate, up to
// Matroska's rounding (core.SameFrameRate, the original's first, as the run decides its own rate), the
// counts are compared exactly. At another, the durations are, in exact rational arithmetic, on the usual
// rates (see usualFrameRate), within half a frame of rate, the bound included.
//
// # WHY HALF A FRAME, THE BOUND INCLUDED
//
// Frames converted from one rate to another fall on the grid of the new rate: converting a count and
// rounding it to the nearest frame, as ffmpeg's fps filter does by default, leaves at most half a frame
// of the new rate. Measured (BENCHMARKS.md, Frames converted to another rate): testsrc2 at 24000/1001 of
// 1, 7.3 and 61 s through the fps filter to 25, 30000/1001 and 60000/1001, every difference within half
// a frame, the largest 19.333 ms against 20 ms, and 1463 frames converted to 3657 at 60000/1001 exactly
// on it. At the same rate, half a frame is the count itself.
//
// # WHY EXACT ARITHMETIC
//
// The case on the bound is on it exactly: in the microseconds core.FramesDuration rounds durations to,
// it falls on one side or the other of it.
func compareFrames(frames int, rate string, originalCount int, originalRate string) (c frameComparison) {
	usual, originalUsual := usualFrameRate(rate), usualFrameRate(originalRate)
	duration := new(big.Rat).Quo(big.NewRat(int64(frames), 1), usual)
	originalDuration := new(big.Rat).Quo(big.NewRat(int64(originalCount), 1), originalUsual)
	c.seconds, _ = duration.Float64()
	c.originalSeconds, _ = originalDuration.Float64()
	if same, _ := core.SameFrameRate(originalRate, rate); same {
		c.sameRate = true
		c.agree = frames == originalCount
		c.short = frames < originalCount
		c.frames = frames - originalCount
		if c.frames < 0 {
			c.frames = -c.frames
		}
		c.offset = framesMilliseconds(c.frames, usual)
		return
	}
	difference := new(big.Rat).Sub(duration, originalDuration)
	c.short = difference.Sign() < 0
	difference.Abs(difference)
	halfFrame := new(big.Rat).Inv(new(big.Rat).Mul(big.NewRat(2, 1), usual))
	c.agree = difference.Cmp(halfFrame) <= 0
	c.offset, _ = new(big.Rat).Mul(difference, big.NewRat(1000, 1)).Float64()
	return
}

// framesMilliseconds is how long frames frames last at the frame rate rate, in milliseconds.
func framesMilliseconds(frames int, rate *big.Rat) float64 {
	milliseconds, _ := new(big.Rat).Quo(big.NewRat(int64(frames)*1000, 1), rate).Float64()
	return milliseconds
}

// lateOrEarly is where the audio and subtitles of the original file end up against the pictures at the
// end of the output: late when the pictures are short (the audio lasts longer than they do).
func lateOrEarly(short bool) string {
	if short {
		return "late"
	}
	return "early"
}

// segmentsComparisonLines are the lines of the comparison of the segmentsFrames frames of the segments,
// at segmentsRate, with the original file's, before the search (see checkSegmentsFrames): none when
// the original's frames are not usable, its case said already.
func segmentsComparisonLines(segmentsFrames int, segmentsRate string, original originalFrames) []string {
	if !original.usable {
		return nil
	}
	c := compareFrames(segmentsFrames, segmentsRate, original.count, original.rate)
	switch {
	case c.agree && c.sameRate:
		return []string{fmt.Sprintf("\tThe segments hold the %d %s of the original file.",
			original.count, pluralize(original.count, "frame", "frames"))}
	case c.agree:
		return []string{fmt.Sprintf("\tThe segments last what the video of the original file lasts: %.3f s (%d %s at %s fps) against %.3f s (%d %s at %s fps).",
			c.seconds, segmentsFrames, pluralize(segmentsFrames, "frame", "frames"), segmentsRate,
			c.originalSeconds, original.count, pluralize(original.count, "frame", "frames"), original.rate)}
	}
	var warning string
	if c.sameRate {
		fewer := "more"
		if c.short {
			fewer = "fewer"
		}
		warning = fmt.Sprintf("WARNING: the segments hold %d %s where the original file holds %d: %d %s %s.",
			segmentsFrames, pluralize(segmentsFrames, "frame", "frames"), original.count,
			c.frames, pluralize(c.frames, "frame", "frames"), fewer)
	} else {
		shorter := "longer"
		if c.short {
			shorter = "shorter"
		}
		warning = fmt.Sprintf("WARNING: the segments last %.3f s (%d %s at %s fps) where the video of the original file lasts %.3f s (%d %s at %s fps): %.1f ms %s.",
			c.seconds, segmentsFrames, pluralize(segmentsFrames, "frame", "frames"), segmentsRate,
			c.originalSeconds, original.count, pluralize(original.count, "frame", "frames"), original.rate, c.offset, shorter)
	}
	return []string{
		warning,
		fmt.Sprintf("\tThe audio and subtitles of the original file, laid over the encoded video, will be %.1f ms %s against the pictures at the end of the output, from wherever the frames differ: sptenc can not tell which segment differs, the tool that made them can.",
			c.offset, lateOrEarly(c.short)),
		"\tNothing has been encoded yet: interrupting the run now loses nothing.",
	}
}

// checkOutputFrames counts the frames of the output of a pre-split directory once it is written, and
// compares them with the segmentsFrames frames of the segments, at segmentsRate, and with the
// original file's (see checkSegmentsFrames, which found both). It never fails the run: the output is
// written, and every case is a line or a warning naming its counts and its offset, for the user to
// decide. err is the cancellation of the run alone.
//
// # WHY THE OUTPUT IS COUNTED
//
// The frames compared before the final VMAF are those of the merge of the encodes, and the remux
// copies its video whole (see ffmpeg.RemuxSwapVideo): reading its arguments says nothing of what the
// muxer does with the packets, and the output is what the user keeps. Its first video stream is the
// merge of the encodes, mapped first.
//
// # WHY AGAINST THE SEGMENTS FIRST
//
// The output and the segments are on the same frame grid, so they are compared exactly: the output
// holding the segments' frames means that any difference from the original is the one found before
// the search, the segments'; the output holding others is sptenc's own doing, in its concat of the
// encodes or in the remux, which the warning says, with what it means against the original when its
// frames are usable.
func checkOutputFrames(ctx context.Context, out io.Writer, outputPath string, segmentsFrames int, segmentsRate string,
	original originalFrames, debug bool, dec ffmpeg.HWDecoderConfig) (err error) {
	fmt.Fprintln(out, "Counting the frames of the output...")
	start := time.Now()
	counted, _, countErr := liveProbeVideoCF(ctx, outputPath, debug, dec)
	if countErr != nil {
		if countCancelled(ctx, countErr) {
			return countErr
		}
		fmt.Fprintf(out, "WARNING: could not count the frames of the output, it is not compared with the segments nor with the original file: %s\n", countErr)
		return nil
	}
	fmt.Fprintf(out, "\tCounted %d %s in %s\n", counted.NbReadFrames, pluralize(counted.NbReadFrames, "frame", "frames"),
		time.Since(start).Round(time.Second))
	for _, line := range outputComparisonLines(counted.NbReadFrames, segmentsFrames, segmentsRate, original) {
		fmt.Fprintln(out, line)
	}
	return nil
}

// outputComparisonLines are the lines of the comparison of the outputFrames frames of the output with
// the segmentsFrames frames of the segments, at segmentsRate, and with the original file's (see
// checkOutputFrames). segmentsRate is readable here: the merges computed their durations from it, or
// from the original's when it is the same rate (see core.QPSearchResults.SegmentsDurations).
func outputComparisonLines(outputFrames, segmentsFrames int, segmentsRate string, original originalFrames) []string {
	if outputFrames == segmentsFrames {
		if !original.usable {
			return []string{fmt.Sprintf("\tThe output holds the %d %s of the segments.",
				outputFrames, pluralize(outputFrames, "frame", "frames"))}
		}
		c := compareFrames(outputFrames, segmentsRate, original.count, original.rate)
		switch {
		case c.agree && c.sameRate:
			return []string{fmt.Sprintf("\tThe output holds the %d %s of the original file.",
				original.count, pluralize(original.count, "frame", "frames"))}
		case c.agree:
			return []string{fmt.Sprintf("\tThe output lasts what the video of the original file lasts: %.3f s (%d %s at %s fps) against %.3f s (%d %s at %s fps).",
				c.seconds, outputFrames, pluralize(outputFrames, "frame", "frames"), segmentsRate,
				c.originalSeconds, original.count, pluralize(original.count, "frame", "frames"), original.rate)}
		}
		var warning string
		if c.sameRate {
			fewer := "more"
			if c.short {
				fewer = "fewer"
			}
			warning = fmt.Sprintf("WARNING: the output holds %d %s where the original file holds %d: %d %s %s, the difference found in the segments before the search.",
				outputFrames, pluralize(outputFrames, "frame", "frames"), original.count,
				c.frames, pluralize(c.frames, "frame", "frames"), fewer)
		} else {
			shorter := "longer"
			if c.short {
				shorter = "shorter"
			}
			warning = fmt.Sprintf("WARNING: the output lasts %.3f s (%d %s at %s fps) where the video of the original file lasts %.3f s (%d %s at %s fps): %.1f ms %s, the difference found in the segments before the search.",
				c.seconds, outputFrames, pluralize(outputFrames, "frame", "frames"), segmentsRate,
				c.originalSeconds, original.count, pluralize(original.count, "frame", "frames"), original.rate, c.offset, shorter)
		}
		return []string{
			warning,
			fmt.Sprintf("\tIts audio and subtitles are %.1f ms %s against the pictures at its end.", c.offset, lateOrEarly(c.short)),
		}
	}
	// sptenc's own difference, on the grid of the segments
	difference, lost, shorter := outputFrames-segmentsFrames, "added", "longer"
	if difference < 0 {
		difference, lost, shorter = -difference, "lost", "shorter"
	}
	offset := math.NaN() // never: see the comment of this function
	if usual := usualFrameRate(segmentsRate); usual != nil {
		offset = framesMilliseconds(difference, usual)
	}
	lines := []string{fmt.Sprintf("WARNING: the output holds %d %s where the segments hold %d: %d %s %s by sptenc, in its concat of the encodes or in the remux, %.1f ms of video %s.",
		outputFrames, pluralize(outputFrames, "frame", "frames"), segmentsFrames,
		difference, pluralize(difference, "frame", "frames"), lost, offset, shorter)}
	if original.usable {
		if c := compareFrames(outputFrames, segmentsRate, original.count, original.rate); c.agree {
			lines = append(lines, "\tAgainst the original file, the output agrees with its audio: these frames make up for the difference the segments had.")
		} else {
			lines = append(lines, fmt.Sprintf("\tAgainst the original file, its audio and subtitles are %.1f ms %s against the pictures at its end.",
				c.offset, lateOrEarly(c.short)))
		}
	}
	return append(lines, "\tThe output is written: check it before keeping it.")
}
