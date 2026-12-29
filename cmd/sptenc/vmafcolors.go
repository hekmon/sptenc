package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/hekmon/sptenc/ffmpeg"

	"github.com/urfave/cli/v3"
)

// vmafColors is how the vmaf command brings its two inputs to the same colors before VMAF compares
// them (see planVMAFColors).
type vmafColors struct {
	referenceRGBToYUV, distortedRGBToYUV ffmpeg.YUVMatrix
	gray                                 grayRanges
	referenceColorFilter                 string   // see ffmpeg.VMAFComputeConfig.ReferenceColorFilter
	subsampleChromaLocation              string   // see ffmpeg.VMAFComputeConfig.SubsampleChromaLocation, and subsampleChromaLocation
	lines                                []string // what is said of the colors, before the warnings
	warnings                             []string // what the user must know about the score
	// With an HDR model, what each input declares last before libvmaf (see
	// ffmpeg.VMAFComputeConfig.Relabel and DistortedRelabel), and the colors the probes of each
	// declare, its range included (see ffmpeg.VMAFProbeConfig.Colors): empty otherwise.
	referenceRelabel, distortedRelabel ffmpeg.VMAFRelabel
	referenceTags, distortedTags       ffmpeg.VMAFColors
	// hdrPictures is, with an HDR model given files that are not both PQ ones, one of them declaring
	// an HDR transfer, 1 + the index in warnings of the warning saying so (see forHDRModel), 0
	// otherwise: the banding is said there once the run is known to measure it (see
	// sayBandingNotPQ).
	hdrPictures int
}

// grayRanges holds the ranges of the gray inputs of the vmaf command, empty for an input that is not
// gray (see ffmpeg.ReadGrayRange).
type grayRanges struct {
	reference, distorted ffmpeg.GrayRange
}

// readGrayRanges reads the ranges of the gray inputs of the vmaf command, once for the plan of the
// colors and for the pass (see ffmpeg.VMAFComputeConfig.ReferenceGrayRange).
func readGrayRanges(ctx context.Context, referencePath string, reference *ffmpeg.FFProbeBinaryStream,
	distortedPath string, distorted *ffmpeg.FFProbeBinaryStream, debug bool) (gray grayRanges, err error) {
	if gray.reference, err = ffmpeg.ReadGrayRange(ctx, referencePath, reference, firstFrameSideData(referencePath, debug)); err != nil {
		return
	}
	gray.distorted, err = ffmpeg.ReadGrayRange(ctx, distortedPath, distorted, firstFrameSideData(distortedPath, debug))
	return
}

// planVMAFColors decides how the vmaf command brings its inputs to the same colors before VMAF
// compares them, and says so: the distorted video is scored as it is decoded, and the reference is
// brought to the colors the distorted video declares, its matrix, primaries and transfer, where
// both declare them and they differ. An RGB input is converted to YUV with the matrix the other input
// declares, else as encode converts an RGB source (see rgbInputMatrix), the RGB matrix flag first.
//
// # WHY THE COLORS THE FILES DECLARE
//
// What a file declares is what a player shows its pictures with, and all there is to tell what
// they are. Two files from anywhere can be converted into one another's colors and declare it: BT.709
// pictures converted into BT.601's matrix by zscale, and declared so, scored a harmonic mean of
// fidelity of 72.3 compared as they are, 99.9 once the reference was converted into BT.601's matrix
// too. A mislabelled file is scored as players show it, in other colors: the very same pictures
// declaring BT.601's matrix scored 77.4 against BT.709 ones. The encodes of sptenc are another
// matter: they declare the colors of their master, and encode compares them as they are (see
// ffmpeg.vmafSameMatrix).
//
// # WHY THE REFERENCE, NOT THE DISTORTED VIDEO
//
// The distorted video is the one scored: its pictures must stay as they are. The reference is
// brought to them, as the master of a source is brought to the format of its encodes, and as ffmpeg
// converts a range.
//
// # WHAT IS NOT CONVERTED
//
//   - A color one file declares and the other does not: nothing tells what to convert from or into,
//     the pictures are compared as they are, as if both declared the same. Declaring it in the file
//     is up to the user.
//   - Values ffmpeg's colorspace filter does not convert, HDR transfers among them: an HDR picture
//     against an SDR one takes tone mapping. Compared as they are, the warning saying the score
//     means little, or, where either file declares an HDR transfer, leaving what the score is worth
//     to the warning of HDR pictures (see below).
//   - A range alone: ffmpeg converts the range by itself, as it does for the final VMAF of encode,
//     the very conversion the master of a full range source went through.
//
// The range of a gray file is the one its stream and its first frame give (gray, see
// ffmpeg.ReadGrayRange), and one declaring none is read as full range, where any other is read as limited:
// two gray files of which one declares the limited range and the other none are warned of as two ranges
// that differ.
//
// # HDR PICTURES
//
// Two files declaring the PQ transfer, or one declaring it and the other no transfer, are scored with
// an HDR model (see vmafHDRModelRun), and the colors are planned for it (see WITH AN HDR MODEL). Otherwise, when either file declares an HDR
// transfer (see isHDRTransfer), one warning, the first, says so (see hdrWarning): the run's model,
// when sptenc knows it, is an SDR model, which Netflix's documentation of the v1 models says scores
// HDR pictures as if they were SDR, a result that is not meaningful; a model sptenc does not know is
// not called either, the warning saying what an SDR model does with HDR pictures. Where the run
// measures banding with the transfer of SDR pictures (sdrBanding), it adds that CAMBI reads the
// pictures with it; two PQ files scored with an SDR model forced have their banding read with the PQ
// transfer, which the warning then does not speak of. The score is computed, where encode refuses an
// SDR model for a PQ source and refuses an HLG one (see checkHDRSource): vmaf gates nothing, and
// comparing two files is what it is asked. The warnings on what differs then leave out what the score
// is worth, which that first warning has said already: one verdict, not one per line.
//
// # WITH AN HDR MODEL
//
// An HDR model (hdrModel: one sptenc knows, or the forced model checkLibVMAF classified) has libvmaf
// convert each file from the range, primaries, transfer and matrix it declares (see
// ffmpeg.VMAFColors): nothing is converted by ffmpeg's colorspace filter, which does not take the
// PQ transfer anyway, each file is relabelled with its own colors (see
// ffmpeg.VMAFComputeConfig.DistortedRelabel), and a line says so. Where the two declare different
// colors, a warning says libvmaf converts each from what it declares; where one declares no
// primaries, transfer or matrix, it is relabelled with the other's (as VMAF compares a file
// declaring none as if it declared the same, see above), and where neither does the run is refused,
// libvmaf refusing pictures declaring none. A file declaring no range is relabelled limited, the range
// it is read in (see ffmpeg.VMAFRelabel). A model made for PQ pictures given others is warned of
// first, in place of the warning of HDR pictures: libvmaf scores them all the same (a blurred
// BT.709 clip of testsrc2, 6 frames of 320x192 against its source, scored a mean of 82.854467 with
// hdr_vmaf_v1.1.8_3d0h and 98.275834 with vmaf_v1.0.16_3d0h, ffmpeg's master build of 2026-12,
// N-130592), and what such a score is worth is not known; where one of them declares an HDR
// transfer and the run measures the banding, the warning adds that the banding is not meaningful
// either, read with the transfer of SDR pictures as for any pair but two PQ files (see
// vmafColors.sayBandingNotPQ). An HLG file is refused by libvmaf, which the probes of the run say
// before any long step (see setupVMAF and probeDistortedColors).
//
// # WHY EACH FILE ITS OWN COLORS
//
// Measured with hdr_vmaf_v1.1.8_3d0h on ffmpeg's master build of 2026-12 (N-130592), 6 frames of
// testsrc2 desaturated (hue s=0.3) in 320x192, 4:4:4 10-bit, declaring BT.2020's primaries, PQ and
// the bt2020nc matrix, against the very same pictures converted into the smpte432 primaries by a
// script applying BT.2100's PQ and the BT.2020 to P3-D65 matrix, declaring smpte432 (the transfer and
// the matrix kept): each relabelled with its own colors, a mean fidelity of 93.064322; both with the
// reference's, 89.110183. The same pictures as the reference declaring smpte432 without being
// converted scored 81.991475 with their own colors, 100 with the reference's. libvmaf converts each
// file from what it declares: own colors score a file that was converted closer to its reference than
// the reference's do, and a mislabelled one as players show it, the rule of the vmaf command for SDR
// pictures (see WHY THE COLORS THE FILES DECLARE). encode is another matter: its encodes are scored
// under the source's colors, being made of its very pictures (see vmafSetup.relabel).
//
// # EDGE CASES
//
//   - Primaries and transfers are converted as ffmpeg's colorspace filter does, an indication only:
//     tools convert them differently (BT.709 pictures converted into BT.2020's primaries by zscale
//     scored 38.7 as they are, 79.2 once the reference was converted by the filter, see
//     ffmpeg.ColorConversionFilter).
//   - The bt470bg and smpte170m matrices are the same coefficients, and the bt709, smpte170m and
//     bt2020 transfers the same curve: they are not told apart.
//
// model is the run's VMAF model, hdrModel whether it is an HDR one (see vmafModelIsHDR), and
// sdrBanding whether its pass measures banding (see vmafSetup.reportBanding) with the transfer of SDR
// pictures (see vmafSetup.bandingPQ): the warning of HDR pictures speaks of what the run computes. gray
// is the ranges of the gray files (see readGrayRanges).
func planVMAFColors(cmd *cli.Command, out io.Writer, reference, distorted *ffmpeg.FFProbeBinaryStream, model ffmpeg.VMAFModel,
	hdrModel, sdrBanding bool, gray grayRanges) (plan vmafColors, err error) {
	ref, dist := declaredColors(reference), declaredColors(distorted)
	plan.gray = gray
	ref.Range, dist.Range = declaredRange(ref.Range, gray.reference), declaredRange(dist.Range, gray.distorted)
	referenceRGB, distortedRGB := ffmpeg.IsRGBPixelFormat(reference.PixFmt), ffmpeg.IsRGBPixelFormat(distorted.PixFmt)
	forced := ffmpeg.YUVMatrix(cmd.String(rgbMatrixFlagName))
	if !referenceRGB && !distortedRGB && forced != "" {
		plan.warnings = append(plan.warnings, fmt.Sprintf("--%s has no effect: neither the reference (%s) nor the distorted video (%s) is RGB",
			rgbMatrixFlagName, reference.PixFmt, distorted.PixFmt))
	}
	// The chroma of an input sptenc subsamples is sited where the other file declares its own
	var siting string
	plan.subsampleChromaLocation, siting = subsampleChromaLocation(reference, distorted)
	if siting != "" && ffmpeg.IsFullChromaYUV(reference.PixFmt) {
		fmt.Fprintf(out, "Full chroma reference (%s): subsampled to 4:2:0 with %s\n", reference.PixFmt, siting)
	}
	// RGB inputs: the distorted video first, the reference then takes its matrix
	if distortedRGB {
		if plan.distortedRGBToYUV, err = rgbMatrixOf(cmd, out, distorted, "distorted video", ref.Matrix, !referenceRGB, "the reference", siting); err != nil {
			return
		}
		dist.Matrix, dist.Range = string(plan.distortedRGBToYUV), "tv"
	}
	if referenceRGB {
		if plan.referenceRGBToYUV, err = rgbMatrixOf(cmd, out, reference, "reference", dist.Matrix, true, "the distorted video", siting); err != nil {
			return
		}
		ref.Matrix, ref.Range = string(plan.referenceRGBToYUV), "tv"
	}
	if hdrModel {
		if err = plan.forHDRModel(model, reference, distorted, ref, dist, gray); err == nil {
			plan.chromaLocations(reference, distorted)
		}
		return
	}
	// What differs, and what the colorspace filter can convert: a transfer or primaries need the
	// pictures in RGB, through a matrix, and primaries in linear light, through a transfer
	both := func(a, b string) bool { return a != "" && b != "" }
	matrixDiffers := both(ref.Matrix, dist.Matrix) && !sameMatrix(ref.Matrix, dist.Matrix)
	transferDiffers := both(ref.Transfer, dist.Transfer) && !sameTransfer(ref.Transfer, dist.Transfer)
	primariesDiffer := both(ref.Primaries, dist.Primaries) && ref.Primaries != dist.Primaries
	known := func(property string, values ...string) bool {
		for _, value := range values {
			if !ffmpeg.CanConvertColor(property, value) {
				return false
			}
		}
		return true
	}
	matrixConvertible := matrixDiffers && known("matrix", ref.Matrix, dist.Matrix)
	fromMatrix, toMatrix := firstDeclared(ref.Matrix, dist.Matrix), firstDeclared(ref.Matrix, dist.Matrix)
	if matrixConvertible {
		toMatrix = dist.Matrix
	}
	throughRGB := fromMatrix != "" && known("matrix", fromMatrix, toMatrix)
	convertTransfer := transferDiffers && throughRGB && known("transfer", ref.Transfer, dist.Transfer)
	// Pictures in different transfers that can not be brought together are left as they are
	bridged := !transferDiffers || convertTransfer
	convertMatrix := matrixConvertible && bridged
	if !convertMatrix {
		toMatrix = fromMatrix
	}
	fromTransfer, toTransfer := firstDeclared(ref.Transfer, dist.Transfer), firstDeclared(ref.Transfer, dist.Transfer)
	if convertTransfer {
		toTransfer = dist.Transfer
	}
	convertPrimaries := primariesDiffer && bridged && throughRGB && fromTransfer != "" && known("transfer", fromTransfer, toTransfer) &&
		known("primaries", ref.Primaries, dist.Primaries)
	// HDR pictures, said first: the score itself means nothing there, whatever is converted
	hdr := isHDRTransfer(ref.Transfer) || isHDRTransfer(dist.Transfer)
	if hdr {
		plan.warnings = append(plan.warnings, hdrWarning(ref.Transfer, dist.Transfer, model, sdrBanding))
	}
	// What is converted, and why not when it is not: with HDR pictures, the warning above already
	// says what the score is worth
	worth := ", a score that means little"
	if hdr {
		worth = ""
	}
	for _, property := range []struct {
		name               string
		differs, converted bool
	}{{"matrix", matrixDiffers, convertMatrix}, {"transfer", transferDiffers, convertTransfer}, {"primaries", primariesDiffer, convertPrimaries}} {
		if !property.differs {
			continue
		}
		declares := fmt.Sprintf("the reference declares %s, the distorted video %s", describeColor(property.name, colorOf(ref, property.name)),
			describeColor(property.name, colorOf(dist, property.name)))
		var why string
		switch {
		case property.converted && property.name == "matrix":
			plan.warnings = append(plan.warnings, declares+": the reference is converted into the matrix of the distorted video before VMAF compares them, which is right if both declare it truly (a mislabelled file is scored as players show it, in other colors)")
			continue
		case property.converted:
			plan.warnings = append(plan.warnings, fmt.Sprintf("%s: the reference is converted into the %s of the distorted video with ffmpeg's colorspace filter, an indication only (tools convert %s differently, a file converted by another one does not get its source back)",
				declares, property.name, property.name))
			continue
		case property.name == "transfer" && hdr:
			why = "bringing an HDR picture to another takes tone mapping, which sptenc does not do"
		case property.name != "transfer" && !bridged:
			why = "their transfers can not be brought together, so neither can the rest"
		case property.name != "matrix" && !throughRGB:
			why = "converting it takes the matrix of the pictures, which they do not declare or ffmpeg's colorspace filter does not know"
		case property.name == "primaries" && fromTransfer == "":
			why = "converting primaries takes the transfer of the pictures, which they do not declare"
		case property.name == "primaries" && !known("transfer", fromTransfer, toTransfer):
			why = "ffmpeg's colorspace filter does not convert pictures in the " + fromTransfer + " transfer"
		default:
			why = "ffmpeg's colorspace filter does not convert it"
		}
		plan.warnings = append(plan.warnings, fmt.Sprintf("%s: %s, VMAF compares the pictures as they are%s", declares, why, worth))
	}
	if convertMatrix || convertTransfer || convertPrimaries {
		// Every color is given to the filter: the ones not converted, the same on both sides, are
		// passed through (a placeholder for one nothing declares or the filter does not know)
		passed := func(property, value string) string {
			if value == "" || !ffmpeg.CanConvertColor(property, value) {
				return "bt709"
			}
			return value
		}
		fromRange := rangeOrLimited(ref.Range)
		if gray.reference != "" { // in limited range by then, whatever it declares, converted by its filter or by ffmpeg
			fromRange = "tv"
		}
		from := ffmpeg.Colors{Matrix: fromMatrix, Range: fromRange, Transfer: passed("transfer", fromTransfer),
			Primaries: passed("primaries", firstDeclared(ref.Primaries, dist.Primaries))}
		to := ffmpeg.Colors{Matrix: toMatrix, Range: rangeOrLimited(dist.Range), Transfer: from.Transfer, Primaries: from.Primaries}
		if convertTransfer {
			from.Transfer, to.Transfer = ref.Transfer, dist.Transfer
		}
		if convertPrimaries {
			from.Primaries, to.Primaries = ref.Primaries, dist.Primaries
		}
		if plan.referenceColorFilter, err = ffmpeg.ColorConversionFilter(from, to); err != nil {
			err = fmt.Errorf("failed to convert the reference into the colors of the distorted video: %w", err)
			return
		}
	}
	if (rangeRead(ref.Range, gray.reference) == "pc") != (rangeRead(dist.Range, gray.distorted) == "pc") {
		rangeOf := func(name, colorRange string, converted bool, gray ffmpeg.GrayRange) string {
			switch {
			case converted:
				return name + " is converted from RGB to limited range"
			case colorRange == "pc":
				return name + " declares full range (pc)"
			case colorRange == "tv":
				return name + " declares limited range (tv)"
			case gray != "":
				return name + " declares no range, which ffmpeg reads as full range for gray pictures"
			default:
				return name + " declares no range, which ffmpeg reads as limited"
			}
		}
		plan.warnings = append(plan.warnings, fmt.Sprintf("%s, %s: the reference is converted into the range of the distorted video before VMAF compares them, which is right only if both declare it truly%s",
			rangeOf("the reference", ref.Range, referenceRGB, gray.reference), rangeOf("the distorted video", dist.Range, distortedRGB, gray.distorted),
			gray.howToDeclare(reference, distorted)))
	}
	// What one declares and the other does not
	for _, pair := range [][2]struct {
		name   string
		video  *ffmpeg.FFProbeBinaryStream
		colors ffmpeg.Colors
	}{{{"the distorted video", distorted, dist}, {"the reference", reference, ref}}, {{"the reference", reference, ref}, {"the distorted video", distorted, dist}}} {
		lacking, other := pair[0], pair[1]
		var names, values []string
		for _, property := range []string{"matrix", "primaries", "transfer"} {
			if colorOf(lacking.colors, property) == "" && colorOf(other.colors, property) != "" {
				names, values = append(names, property), append(values, colorOf(other.colors, property))
			}
		}
		if len(names) > 0 {
			plan.warnings = append(plan.warnings, fmt.Sprintf("%s declares no %s, where %s declares %s: VMAF compares the pictures as they are, as if it declared the same. If it does not, declare them in its file (%s) and run again",
				lacking.name, joinWords(names, "or"), other.name, joinWords(values, "and"), declareColors(lacking.video.RFrameRate)))
		}
	}
	plan.chromaLocations(reference, distorted)
	return
}

// chromaLocations warns when the reference and the distorted video declare different chroma
// locations, both of subsampled pictures: VMAF compares the pictures as they are decoded, both
// relabelled with the same location (see ffmpeg.vmafSameChromaLocation), not as players show them.
//
// # WHY THE CHROMA LOCATIONS ARE NOT CONVERTED
//
// The vmaf command brings the reference to the matrix the distorted video declares, which a player
// shows its pictures in (see WHY THE COLORS THE FILES DECLARE in planVMAFColors), with ffmpeg's
// colorspace filter, which converts on every build. A chroma location has no such filter: ffmpeg's
// scale filter given in and out locations resampled the chroma of a 640x360 clip subsampled at
// topleft into left with ffmpeg's master build of 2026-12 (N-130592), and with ffmpeg 9.0.2 handed
// the very pictures over (the same MD5) declaring left. A conversion would score the same pair
// differently from one build to the other, and say it converted where it did not; zscale, which
// converts a location, is not in every build (see RGBToYUVFilter). So the pictures are compared as
// they are decoded, on every build, and the warning says what a player would show.
//
// # EDGE CASES
//
//   - A location is read from the probe of each file: an hevc_nvenc encode written before its
//     bitstream filter (see ffmpeg.HEVCNVEncEncodeQP) declares its frames' location in its
//     Matroska track and none in its bitstream, and ffprobe gave the track's (not resolved).
//   - A file declaring none is compared as it is, without a warning: H.264 and HEVC decoders read
//     a stream declaring none as left (ffprobe gives left), and a file of another codec gives none.
//   - An RGB or full chroma file has no location of its own: sptenc subsamples it, where the other
//     file declares its chroma (see subsampleChromaLocation), which converts no location.
func (plan *vmafColors) chromaLocations(reference, distorted *ffmpeg.FFProbeBinaryStream) {
	location := func(video *ffmpeg.FFProbeBinaryStream) string {
		if video.PixFmt == "" || ffmpeg.IsRGBPixelFormat(video.PixFmt) || ffmpeg.IsFullChromaYUV(video.PixFmt) ||
			strings.HasPrefix(video.PixFmt, "gray") || video.ChromaLocation == ffmpeg.ChromaLocationUnspecified {
			return ""
		}
		return video.ChromaLocation
	}
	ref, dist := location(reference), location(distorted)
	if ref == "" || dist == "" || ref == dist {
		return
	}
	plan.warnings = append(plan.warnings, fmt.Sprintf("the reference declares the %s chroma location, the distorted video the %s one: VMAF compares their chroma samples as they are decoded, where a player shows each file's chroma from the location it declares",
		ref, dist))
}

// forHDRModel plans the colors of a run scoring with an HDR model (see WITH AN HDR MODEL in
// planVMAFColors), given the inputs and the colors each declares (an RGB input's matrix and range those
// of its conversion): the relabel and the probe colors of each, the line saying libvmaf converts them,
// and the warnings.
func (plan *vmafColors) forHDRModel(model ffmpeg.VMAFModel, reference, distorted *ffmpeg.FFProbeBinaryStream, ref, dist ffmpeg.Colors,
	gray grayRanges) error {
	// a model made for PQ pictures given others: said first
	transfer := func(value string) string {
		if value == "" {
			return "no transfer"
		}
		return describeColor("transfer", value)
	}
	// a file declaring no transfer is a PQ one against a PQ file, relabelled with its transfer below
	// (see vmafHDRModelRun)
	pqFile := func(transfer, other string) bool {
		return transfer == "smpte2084" || transfer == "" && other == "smpte2084"
	}
	var others string
	switch referencePQ, distortedPQ := pqFile(ref.Transfer, dist.Transfer), pqFile(dist.Transfer, ref.Transfer); {
	case !referencePQ && !distortedPQ && ref.Transfer == dist.Transfer:
		others = "the reference and the distorted video declare " + transfer(ref.Transfer)
	case !referencePQ && !distortedPQ:
		others = fmt.Sprintf("the reference declares %s and the distorted video %s", transfer(ref.Transfer), transfer(dist.Transfer))
	case !referencePQ:
		others = "the reference declares " + transfer(ref.Transfer)
	case !distortedPQ:
		others = "the distorted video declares " + transfer(dist.Transfer)
	}
	if others != "" {
		plan.warnings = append(plan.warnings, fmt.Sprintf("%s is an HDR model, made for pictures coded with the PQ transfer, and %s: libvmaf scores them all the same, converting each file from the colors it declares, a score whose worth is not known%s",
			model, others, hdrPicturesSeeAlso))
		if isHDRTransfer(ref.Transfer) || isHDRTransfer(dist.Transfer) {
			plan.hdrPictures = len(plan.warnings)
		}
	}
	// what one declares and the other does not: relabelled with the other's; neither: refused
	var missing []string
	for _, pair := range [][2]struct {
		name   string
		video  *ffmpeg.FFProbeBinaryStream
		colors *ffmpeg.Colors
	}{{{"the distorted video", distorted, &dist}, {"the reference", reference, &ref}}, {{"the reference", reference, &ref}, {"the distorted video", distorted, &dist}}} {
		lacking, other := pair[0], pair[1]
		var names, values []string
		for _, property := range []string{"matrix", "primaries", "transfer"} {
			value := colorOf(*other.colors, property)
			if colorOf(*lacking.colors, property) != "" || value == "" {
				continue
			}
			names, values = append(names, property), append(values, value)
			setColor(lacking.colors, property, value)
		}
		if len(names) > 0 {
			plan.warnings = append(plan.warnings, fmt.Sprintf("%s declares no %s, where %s declares %s: libvmaf is told it declares the same, converting each file from the colors it declares. If it does not, declare them in its file (%s) and run again",
				lacking.name, joinWords(names, "or"), other.name, joinWords(values, "and"), declareColors(lacking.video.RFrameRate)))
		}
	}
	for _, property := range []string{"matrix", "primaries", "transfer"} {
		if colorOf(ref, property) == "" {
			missing = append(missing, property)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("neither the reference nor the distorted video declares %s: the HDR model %s has libvmaf convert each file from the colors it declares, and libvmaf refuses pictures declaring none. Declare them in the files (%s for the reference, -r %s for the distorted video) and run again",
			joinWords(missing, "or"), model, declareColors(reference.RFrameRate), distorted.RFrameRate)
	}
	// what differs: converted by libvmaf, each file from what it declares
	for _, property := range []struct {
		name    string
		differs bool
	}{
		{"matrix", !sameMatrix(ref.Matrix, dist.Matrix)},
		{"primaries", ref.Primaries != dist.Primaries},
		{"transfer", !sameTransfer(ref.Transfer, dist.Transfer)},
		{"color range", rangeRead(ref.Range, gray.reference) != rangeRead(dist.Range, gray.distorted)},
	} {
		if !property.differs {
			continue
		}
		value := func(colors ffmpeg.Colors, gray ffmpeg.GrayRange) string {
			switch {
			case property.name == "color range" && gray == ffmpeg.GrayRangeUndeclared:
				return "no color range, which ffmpeg reads as full range for gray pictures"
			case property.name == "color range":
				return describeColor(property.name, rangeOrLimited(colors.Range))
			}
			return describeColor(property.name, colorOf(colors, property.name))
		}
		// the primaries are plural
		pronoun, howTo := "it", ""
		if property.name == "primaries" {
			pronoun = "them"
		}
		if property.name == "color range" {
			howTo = gray.howToDeclare(reference, distorted)
		}
		plan.warnings = append(plan.warnings, fmt.Sprintf("the reference declares %s, the distorted video %s: libvmaf converts each file from the %s it declares before the HDR model compares them, which is right if both declare %s truly (a mislabelled file is scored as players show it, in other colors)%s",
			value(ref, gray.reference), value(dist, gray.distorted), property.name, pronoun, howTo))
	}
	plan.lines = append(plan.lines, fmt.Sprintf("Colors: libvmaf converts each file from the range, primaries, transfer and matrix it declares, for the HDR model %s (see MANUAL.md, HDR sources)", model))
	plan.referenceRelabel = ffmpeg.VMAFRelabel{Primaries: ref.Primaries, Transfer: ref.Transfer, Matrix: ref.Matrix}
	plan.distortedRelabel = ffmpeg.VMAFRelabel{Primaries: dist.Primaries, Transfer: dist.Transfer, Matrix: dist.Matrix}
	plan.referenceTags = ffmpeg.VMAFColors{Range: ref.Range, Primaries: ref.Primaries, Transfer: ref.Transfer, Matrix: ref.Matrix}
	plan.distortedTags = ffmpeg.VMAFColors{Range: dist.Range, Primaries: dist.Primaries, Transfer: dist.Transfer, Matrix: dist.Matrix}
	return nil
}

// hdrPicturesSeeAlso ends the warning of an HDR model given files that are not both PQ ones (see
// forHDRModel).
const hdrPicturesSeeAlso = " (see MANUAL.md, HDR sources)"

// sayBandingNotPQ adds to the warning of an HDR model given files that are not both PQ ones, one of
// them declaring an HDR transfer (see forHDRModel), that the banding CAMBI measures is not meaningful
// either: such a run reads the banding of both with the transfer of SDR pictures, the PQ transfer
// being read only for two PQ files (see vmafHDRModelRun), as the warning of HDR pictures scored with
// an SDR model says it (see hdrWarning). It is called once the run is known to measure the banding,
// which the probe of the model tells after the colors are planned (see setupVMAFHDRModel).
func (plan *vmafColors) sayBandingNotPQ() {
	if plan.hdrPictures == 0 {
		return
	}
	warning := &plan.warnings[plan.hdrPictures-1]
	*warning = strings.TrimSuffix(*warning, hdrPicturesSeeAlso) + hdrBandingNotMeaningful + hdrPicturesSeeAlso
	plan.hdrPictures = 0 // said once
}

// setColor sets the value of a property of colors: "matrix", "primaries" or "transfer".
func setColor(colors *ffmpeg.Colors, property, value string) {
	switch property {
	case "matrix":
		colors.Matrix = value
	case "primaries":
		colors.Primaries = value
	default:
		colors.Transfer = value
	}
}

// hdrWarning says which of the two inputs of vmaf declare an HDR transfer, given the transfers
// each declares, one at least an HDR one (see isHDRTransfer), and what their score is worth with the
// run's model, and their banding when the run measures it with the transfer of SDR pictures
// (banding): see planVMAFColors. A model sptenc knows (a description, see
// ffmpeg.VMAFModel.Description) that is not an HDR one (see ffmpeg.VMAFModel.IsHDR) is an SDR one,
// the v1.0.16 and v0.6.1 models, and is called so; of any other model it says nothing it can not
// tell. It is never given an HDR model: a run with one, known or found so by checkLibVMAF, has its
// warnings of its own (see WITH AN HDR MODEL in planVMAFColors), two PQ files having nothing to be
// warned of there; the guard on IsHDR keeps an HDR model from ever being called an SDR one.
func hdrWarning(referenceTransfer, distortedTransfer string, model ffmpeg.VMAFModel, banding bool) string {
	var who string
	switch referenceHDR, distortedHDR := isHDRTransfer(referenceTransfer), isHDRTransfer(distortedTransfer); {
	case referenceHDR && distortedHDR && referenceTransfer == distortedTransfer:
		who = "the reference and the distorted video declare " + describeHDRTransfer(referenceTransfer) + ", an HDR one"
	case referenceHDR && distortedHDR:
		who = fmt.Sprintf("the reference declares %s and the distorted video %s, HDR ones",
			describeHDRTransfer(referenceTransfer), describeHDRTransfer(distortedTransfer))
	case referenceHDR:
		who = "the reference declares " + describeHDRTransfer(referenceTransfer) + ", an HDR one"
	default:
		who = "the distorted video declares " + describeHDRTransfer(distortedTransfer) + ", an HDR one"
	}
	var worth string
	if model.Description() != "" && !model.IsHDR() {
		worth = fmt.Sprintf("%s is an SDR model, whose scores on HDR pictures are not meaningful", model)
	} else {
		worth = fmt.Sprintf("sptenc does not know %s: an SDR model scores HDR pictures as if they were SDR, a result that is not meaningful, which only a model made for them avoids", model)
	}
	if banding {
		worth += hdrBandingNotMeaningful
	}
	return who + ": " + worth + ". They are computed and printed all the same (see MANUAL.md, HDR sources)"
}

// hdrBandingNotMeaningful is what the warnings of HDR pictures say of a banding read with the
// transfer of SDR pictures (see hdrWarning and sayBandingNotPQ).
const hdrBandingNotMeaningful = ", and the banding CAMBI measures is not meaningful either, CAMBI reading the pictures with the transfer of SDR ones"

// rgbMatrixOf returns the matrix an RGB input, named what, is converted to YUV with, and says so: the
// one forced with the RGB matrix flag, the one the other input declares (otherMatrix, when useOther),
// the one its primaries call for otherwise (see rgbInputMatrix).
func rgbMatrixOf(cmd *cli.Command, out io.Writer, stream *ffmpeg.FFProbeBinaryStream, what, otherMatrix string, useOther bool,
	otherName, siting string) (matrix ffmpeg.YUVMatrix, err error) {
	if cmd.String(rgbMatrixFlagName) == "" && useOther {
		if matrix = yuvMatrixOf(otherMatrix); matrix != "" {
			announceRGBConversion(out, what, stream.PixFmt, matrix, "declared by "+otherName, siting)
			return
		}
	}
	return rgbInputMatrix(cmd, out, stream, what, siting)
}

// subsampleChromaLocation returns where the vmaf command sites the chroma of the input it subsamples
// itself, an RGB one converted to YUV or a full chroma reference brought to a 4:2:0 distorted video:
// the location the other file declares when it is 4:2:0 and declares one (see
// ffmpeg.EncodeChromaLocation), with the words saying so; nothing otherwise, the left, where encode's
// master sites such pictures (see ffmpeg.VMAFComputeConfig.SubsampleChromaLocation).
//
// # WHY THE OTHER FILE'S LOCATION
//
// Both inputs are relabelled with the same location before libvmaf (see chromaLocations), so the
// samples compared must be sited alike: an RGB reference subsampled on the left against its own
// conversion sited in the center and declaring it scored a minimum of 99.620606 (640x360 testsrc2,
// 12 frames, vmaf_v1.0.16_3d0h fidelity, ffmpeg 9.0.2 and its master build of 2026-12 alike), 100
// subsampled in the center. Before the relabel ffmpeg's master build resampled the left-sited
// reference into the other file's location itself, 9.0.2 never did. The matrix of such a conversion
// is the other file's already (see rgbMatrixOf): the location follows the same rule.
//
// # EDGE CASES
//
//   - Two RGB files, or an RGB file against a full chroma one, have no location to follow: both
//     subsampled on the left.
//   - A full chroma distorted video is not subsampled by sptenc (ffmpeg converts it after the
//     relabel, see ffmpeg.vmafSameChromaLocation): nothing to site.
func subsampleChromaLocation(reference, distorted *ffmpeg.FFProbeBinaryStream) (location, siting string) {
	var other *ffmpeg.FFProbeBinaryStream
	var otherName string
	switch {
	case ffmpeg.IsRGBPixelFormat(reference.PixFmt) || ffmpeg.IsFullChromaYUV(reference.PixFmt):
		other, otherName = distorted, "the distorted video"
	case ffmpeg.IsRGBPixelFormat(distorted.PixFmt):
		other, otherName = reference, "the reference"
	default:
		return
	}
	if location = ffmpeg.EncodeChromaLocation(other); location != "" {
		siting = "the " + location + " chroma siting " + otherName + " declares"
	}
	return
}

// yuvMatrixOf returns the matrix an RGB input can be converted with for a matrix as ffprobe names it,
// empty for none of them.
func yuvMatrixOf(matrix string) ffmpeg.YUVMatrix {
	switch matrix {
	case "bt709":
		return ffmpeg.YUVMatrixBT709
	case "bt2020nc":
		return ffmpeg.YUVMatrixBT2020NC
	case "bt470bg", "smpte170m":
		return ffmpeg.YUVMatrixBT601
	default:
		return ""
	}
}

// declaredColors returns the colors a stream declares, the unknown and reserved values left out.
func declaredColors(stream *ffmpeg.FFProbeBinaryStream) ffmpeg.Colors {
	declared := func(value string) string {
		if value == "unknown" || value == "reserved" {
			return ""
		}
		return value
	}
	return ffmpeg.Colors{Matrix: declared(stream.ColorSpace), Range: declared(stream.ColorRange),
		Primaries: declared(stream.ColorPrimaries), Transfer: declared(stream.ColorTransfer)}
}

// colorOf returns the value of a property of colors: "matrix", "primaries" or "transfer".
func colorOf(colors ffmpeg.Colors, property string) string {
	switch property {
	case "matrix":
		return colors.Matrix
	case "primaries":
		return colors.Primaries
	default:
		return colors.Transfer
	}
}

// describeColor names the value of a property as a sentence does: "the bt709 matrix", "bt709
// primaries", "the bt709 transfer", "the pc color range". The primaries are the one property
// read without an article; any other, the color range included, reads with one.
func describeColor(property, value string) string {
	if property == "primaries" {
		return value + " primaries"
	}
	return "the " + value + " " + property
}

func sameValue(a, b string) bool { return a == b }

// sameMatrix reports whether two matrices are the same coefficients.
func sameMatrix(a, b string) bool {
	canonical := func(matrix string) string {
		if matrix == "smpte170m" {
			return "bt470bg"
		}
		return matrix
	}
	return canonical(a) == canonical(b)
}

// sameTransfer reports whether two transfers are the same curve: the SDR ones of BT.709, BT.601
// (smpte170m) and BT.2020 are.
func sameTransfer(a, b string) bool {
	canonical := func(transfer string) string {
		switch transfer {
		case "smpte170m", "bt2020-10", "bt2020-12":
			return "bt709"
		}
		return transfer
	}
	return canonical(a) == canonical(b)
}

// isHDRTransfer reports whether a transfer, as ffprobe names it, is an HDR one. A transfer added
// here is refused by encode (see checkHDRSource) and warned of by vmaf until a model is meant for it.
func isHDRTransfer(transfer string) bool {
	return transfer == "smpte2084" || transfer == "arib-std-b67"
}

// firstDeclared returns the first value declared, empty when none is.
func firstDeclared(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// declaredRange returns the range a file declares, given its stream's (empty: none) and, for gray
// pictures, theirs (gray), which the stream alone does not tell.
func declaredRange(stream string, gray ffmpeg.GrayRange) string {
	switch gray {
	case "":
		return stream
	case ffmpeg.GrayRangeUndeclared:
		return ""
	}
	return string(gray)
}

// rangeRead returns the range ffmpeg reads the pictures of a file in, given the range it declares
// (empty: none): a missing one is the full range for gray pictures (gray, empty for others), the limited
// one otherwise.
func rangeRead(colorRange string, gray ffmpeg.GrayRange) string {
	if colorRange == "" && gray != "" {
		return "pc"
	}
	return rangeOrLimited(colorRange)
}

// declareColors tells which options of ffmpeg declare the colors of a file by a copy of its video and audio
// into Matroska (see declareGrayRange), frameRate being the one the file declares: the Matroska muxer writes
// the average one otherwise, and the vmaf command refuses the copy for a frame rate mismatch. Into Matroska
// alone: an MP4 file takes its clock from that rate, and a Matroska one at 59.94 fps, declaring 19001/317,
// copied so was refused as of a variable frame rate.
func declareColors(frameRate string) string {
	return "ffmpeg's -colorspace, -color_primaries and -color_trc, with -map 0:V -map \"0:a?\" -c copy -r " + frameRate + " into Matroska"
}

// howToDeclare returns what a warning of two ranges that differ adds where a gray file declares none.
func (gray grayRanges) howToDeclare(reference, distorted *ffmpeg.FFProbeBinaryStream) string {
	switch ffmpeg.GrayRangeUndeclared {
	case gray.reference:
		return ". " + declareGrayRange(reference)
	case gray.distorted:
		return ". " + declareGrayRange(distorted)
	}
	return ""
}

// rangeOrLimited returns the range a stream declares, limited when it declares none: ffmpeg reads a
// missing range as limited, but for gray pictures (see rangeRead).
func rangeOrLimited(colorRange string) string {
	if colorRange == "" {
		return "tv"
	}
	return colorRange
}

// declaredChromaLocation returns the chroma location a video stream declares (ffprobe's
// chroma_location: left, center, topleft…), "" when it declares none. ffprobe leaves the field out
// of its JSON for a stream declaring none, and names it unspecified where it prints every field (its
// compact and csv writers, -show_optional_fields): unspecified means "not declared", as unknown does
// for the colors (see declaredColors).
func declaredChromaLocation(stream *ffmpeg.FFProbeBinaryStream) string {
	if stream.ChromaLocation == "unspecified" {
		return ""
	}
	return stream.ChromaLocation
}

// chromaSubsampling reports along which axes the pictures of ffprobe's pixel format (pix_fmt) have
// their chroma subsampled, horizontally (4:2:0, 4:2:2, 4:1:1, 4:1:0) and vertically (4:2:0, 4:4:0,
// 4:1:0): the axes along which their chroma location places their chroma. The lists hold every YUV
// pixel format of ffmpeg's master build of 2026-12 (N-130592) and of 9.0.2 whose log2_chroma_w or
// log2_chroma_h is above 0 (ffprobe -show_pixel_formats, hwaccel ones left out), which
// TestChromaSubsamplingMatchesFFprobe holds against the ffprobe it runs. Any other pixel format has
// no subsampled axis: RGB, gray, 4:4:4, and XYZ (xyz12, xyzp12, of a chroma resolution equal to the
// luma's), on which a chroma location changes nothing of the pictures. Measured with both builds:
// the same 4:4:4 frames labelled left and center read as identical RGB, and so do the 4:2:0 masters
// subsampled from them on the left (see ffmpeg.FullChromaToMasterFilter); and the master build
// carries the chroma location of a 4:2:0 source onto the RGB frames converted from it (gbrp10le FFV1
// files declaring left and center), where 9.0.2 writes none. A missing pixel format is taken as
// subsampled along both axes: nothing tells that its location changes nothing.
func chromaSubsampling(pixFmt string) (horizontal, vertical bool) {
	if pixFmt == "" {
		return true, true
	}
	has := func(prefixes ...string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(pixFmt, prefix) {
				return true
			}
		}
		return false
	}
	switch {
	case has("yuv420", "yuvj420", "yuva420", "nv12", "nv21", "p010", "p012", "p016", "yuv410"):
		return true, true
	case has("yuv422", "yuvj422", "yuva422", "nv16", "nv20", "p210", "p212", "p216", "y210", "y212", "y216",
		"uyvy422", "yuyv422", "yvyu422", "yuv411", "yuvj411", "uyyvyy411"):
		return true, false
	case has("yuv440", "yuvj440"):
		return false, true
	}
	return false, false
}

// sameChromaLocation reports whether two chroma locations, as declaredChromaLocation reads them,
// place the chroma of pictures of the pixel format given at the same place: compared along the axes
// that format subsamples alone (see chromaSubsampling). Along a full resolution axis the location
// changes nothing. Measured with ffmpeg's master build of 2026-12 (N-130592) and 9.0.2, the six
// locations written by the scale filter's out_chroma_loc from one 4:4:4 clip, the MD5 of the
// decoded frames: 4:2:2 left, topleft and bottomleft are the same pictures, and so are center, top
// and bottom; 4:4:0 left and center, topleft and top, bottomleft and bottom; the six 4:2:0 ones all
// differ. A location not declared is a value of its own on a subsampled axis: see
// probePreSplitSegments, WHY ANOTHER CHROMA LOCATION IS REFUSED. A location outside those six is
// compared whole.
func sameChromaLocation(a, b, pixFmt string) bool {
	horizontal, vertical := chromaSubsampling(pixFmt)
	if !horizontal && !vertical {
		return true
	}
	if a == "" || b == "" {
		return a == b
	}
	// where each location puts the chroma sample, horizontally (on the left, or between two luma
	// samples) and vertically (on the top row, between two rows, or on the bottom row)
	position := map[string][2]int{"left": {0, 1}, "center": {1, 1}, "topleft": {0, 0}, "top": {1, 0},
		"bottomleft": {0, 2}, "bottom": {1, 2}}
	pa, knownA := position[a]
	pb, knownB := position[b]
	if !knownA || !knownB {
		return a == b
	}
	return (!horizontal || pa[0] == pb[0]) && (!vertical || pa[1] == pb[1])
}

// joinWords joins words as a sentence lists them: "a", "a or b", "a, b or c".
func joinWords(words []string, conjunction string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + conjunction + " " + words[len(words)-1]
}
