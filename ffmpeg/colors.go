package ffmpeg

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Colors are the colors a YUV stream declares, as ffprobe names them: its matrix (color_space), its
// range, its primaries and its transfer, each empty when it declares none.
type Colors struct {
	Matrix, Range, Primaries, Transfer string
}

// The values ffmpeg's colorspace filter converts from and to, under the names ffprobe prints (the
// filter takes them as they are): its matrices, primaries and transfers, the SDR ones. It knows no
// HDR transfer (smpte2084, arib-std-b67): bringing an HDR picture to an SDR one takes tone mapping.
var (
	colorspaceFilterMatrices  = []string{"bt709", "fcc", "bt470bg", "smpte170m", "smpte240m", "ycgco", "bt2020nc"}
	colorspaceFilterPrimaries = []string{"bt709", "bt470m", "bt470bg", "smpte170m", "smpte240m", "smpte428", "film",
		"smpte431", "smpte432", "bt2020", "jedec-p22", "ebu3213"}
	colorspaceFilterTransfers = []string{"bt709", "bt470m", "bt470bg", "smpte170m", "smpte240m", "linear",
		"iec61966-2-1", "iec61966-2-4", "bt2020-10", "bt2020-12"}
)

// ColorConversionFilter returns the filter converting YUV pictures declaring the colors from into the
// colors to: ffmpeg's colorspace filter, told every color of both sides. Every value must be given,
// the ones that do not change included (the same on both sides): the filter converts through RGB, and
// needs the matrix for a change of primaries, the transfer as well.
//
// # WHY NOT THE SCALE FILTER
//
// Given only another matrix, the scale filter (swscale) can hand the frames over untouched under the
// new label: converting BT.709 pictures into BT.601's matrix with it, from yuv420p10le to
// yuv420p10le, gave the very same pictures, declared BT.601 (measured with ffmpeg 9.0.2). The
// colorspace filter always converts.
//
// # EDGE CASES
//
//   - A conversion is not exact: the same RGB pictures converted into BT.709's matrix then by the
//     filter into BT.601's scored 98.8 (harmonic mean of fidelity) against their direct conversion
//     into BT.601's, on 1280x720 color bars, and BT.709 pictures converted by zscale into BT.601's
//     matrix 99.9 against BT.709 ones converted by the filter.
//   - Primaries and transfers are converted through linear light, scene-referred (the inverse of
//     the transfer's OETF): the filter's BT.709 to BT.2020 conversion matches ITU-R BT.2087's matrix
//     to the third decimal. Other tools convert differently (zscale, by default, gave other values),
//     so a file converted by one of them is not given back its source by the filter.
func ColorConversionFilter(from, to Colors) (filter string, err error) {
	for _, check := range []struct {
		property string
		known    []string
		values   [2]string
	}{
		{"matrix", colorspaceFilterMatrices, [2]string{from.Matrix, to.Matrix}},
		{"primaries", colorspaceFilterPrimaries, [2]string{from.Primaries, to.Primaries}},
		{"transfer", colorspaceFilterTransfers, [2]string{from.Transfer, to.Transfer}},
	} {
		for _, value := range check.values {
			if !knownColor(check.known, value) {
				return "", fmt.Errorf("ffmpeg's colorspace filter does not convert the %s %q", check.property, value)
			}
		}
	}
	for _, colorRange := range []string{from.Range, to.Range} {
		if colorRange != "tv" && colorRange != "pc" {
			return "", errors.New("ffmpeg's colorspace filter needs both ranges, tv or pc")
		}
	}
	return fmt.Sprintf("colorspace=ispace=%s:irange=%s:iprimaries=%s:itrc=%s:space=%s:range=%s:primaries=%s:trc=%s",
		from.Matrix, from.Range, from.Primaries, from.Transfer, to.Matrix, to.Range, to.Primaries, to.Transfer), nil
}

// CanConvertColor reports whether ffmpeg's colorspace filter converts from and to the value of a
// property: "matrix", "primaries" or "transfer".
func CanConvertColor(property, value string) bool {
	switch property {
	case "matrix":
		return knownColor(colorspaceFilterMatrices, value)
	case "primaries":
		return knownColor(colorspaceFilterPrimaries, value)
	case "transfer":
		return knownColor(colorspaceFilterTransfers, value)
	default:
		return false
	}
}

// The numbers ITU-T H.273 gives the primaries (ColourPrimaries), the transfers
// (TransferCharacteristics) and the matrices (MatrixCoefficients), which an HEVC stream writes,
// under the names ffprobe prints (libavutil's pixdesc.c). Left out: what declares nothing
// ("unknown", 2, and "reserved", 0 and 3), the identity ("gbr", 0), which is no matrix of YUV
// pictures, and ffmpeg's own "vgamut" and "vlog", numbered 256, past what the stream can hold.
var (
	h273Primaries = map[string]int{"bt709": 1, "bt470m": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "film": 8,
		"bt2020": 9, "smpte428": 10, "smpte431": 11, "smpte432": 12, "ebu3213": 22}
	h273Transfers = map[string]int{"bt709": 1, "bt470m": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "linear": 8,
		"log100": 9, "log316": 10, "iec61966-2-4": 11, "bt1361e": 12, "iec61966-2-1": 13, "bt2020-10": 14,
		"bt2020-12": 15, "smpte2084": 16, "smpte428": 17, "arib-std-b67": 18}
	h273Matrices = map[string]int{"bt709": 1, "fcc": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "ycgco": 8,
		"bt2020nc": 9, "bt2020c": 10, "smpte2085": 11, "chroma-derived-nc": 12, "chroma-derived-c": 13, "ictcp": 14,
		"ipt-c2": 15, "ycgco-re": 16, "ycgco-ro": 17}
)

// hevcColorOptions returns the options of the hevc_metadata bitstream filter declaring the colours
// of the frames an encode is given, read from the first one its input decodes to (see
// FirstFrameSideData): video_full_range_flag, colour_primaries, transfer_characteristics and
// matrix_coefficients, each only when the frame declares the property, joined by ":", "" when it
// declares none. The filter leaves a field it is not given as the encoder wrote it.
//
// # WHY NEITHER THE RANGE NOR THE MATRIX OF RGB AND GRAY PICTURES
//
// They are those of the frame before the encode converts it to its pixel format. From one YUV
// format to another ffmpeg keeps both; RGB, gray, gray with alpha and XYZ pictures it writes in limited
// range, whatever they declare, on frames declaring neither (every pixel format of ffmpeg 9.1 it
// converts to p010le, each declaring pc and bt709). A full range declared over such samples would have
// a decoder show them washed out. Black and white pictures (monob, monow) it writes at 0 and 1023, the
// ends of the 10 bits, on frames declaring neither too: read as limited range, they are still black and
// white, so they are given nothing either. The primaries and the transfer of them all are not touched
// by the conversion, and are given.
func hevcColorOptions(frame FFProbeFrame) string {
	var options []string
	if !convertedToLimitedRange(frame.PixFmt) {
		switch frame.ColorRange {
		case "tv":
			options = append(options, "video_full_range_flag=0")
		case "pc":
			options = append(options, "video_full_range_flag=1")
		}
	}
	if number, declared := h273Primaries[frame.ColorPrimaries]; declared {
		options = append(options, "colour_primaries="+strconv.Itoa(number))
	}
	if number, declared := h273Transfers[frame.ColorTransfer]; declared {
		options = append(options, "transfer_characteristics="+strconv.Itoa(number))
	}
	if number, declared := h273Matrices[frame.ColorSpace]; declared && !convertedToLimitedRange(frame.PixFmt) {
		options = append(options, "matrix_coefficients="+strconv.Itoa(number))
	}
	return strings.Join(options, ":")
}

// convertedToLimitedRange reports whether ffmpeg writes the pictures of a pixel format in limited
// range, whatever they declare, when it converts them to the YUV of an encoder, or as black and white
// that read the same in it (see hevcColorOptions): every format that is not YUV, by the prefixes of
// ffmpeg 9.1's names.
func convertedToLimitedRange(pixFmt string) bool {
	if IsRGBPixelFormat(pixFmt) {
		return true
	}
	for _, prefix := range []string{"gray", "ya", "mono", "xyz"} {
		if strings.HasPrefix(pixFmt, prefix) {
			return true
		}
	}
	return false
}

func knownColor(known []string, value string) bool {
	for _, k := range known {
		if value == k {
			return true
		}
	}
	return false
}
