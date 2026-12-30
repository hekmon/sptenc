package ffmpeg

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// SideDataCropping is the type ffprobe gives the crop a container declares for a stream (see
	// FFProbeBinaryStream.DecodedSize), in ffmpeg 9.0.2 and in its master build of 2026-12 (N-130592).
	SideDataCropping = "Frame Cropping"
	// SideDataDisplayMatrix is the type it gives the matrix the pictures of a stream are shown through.
	SideDataDisplayMatrix = "Display Matrix"
)

// FFProbeCropping is a SideDataCropping entry: the columns and rows a container asks to leave out, the PixelCrop
// elements of Matroska or the clean aperture (clap) of MP4 and MOV.
type FFProbeCropping struct {
	Top    int `json:"crop_top"`
	Bottom int `json:"crop_bottom"`
	Left   int `json:"crop_left"`
	Right  int `json:"crop_right"`
}

// Cropping returns the crop the container of the stream declares, zero when it declares none.
func (video *FFProbeBinaryStream) Cropping() FFProbeCropping {
	for _, data := range video.SideDataList {
		if data.SideDataType == SideDataCropping {
			return data.Cropping
		}
	}
	return FFProbeCropping{}
}

// AppliedCropping returns what ffmpeg leaves out of the pictures for the crop their container declares: whole chroma
// samples, the first column and row kept and the size left being rounded down to them. In 4:2:0, a column on the
// left and one on the right both leave out the last two columns: two crops that differ can give the same pictures.
func (video *FFProbeBinaryStream) AppliedCropping() FFProbeCropping {
	crop := video.Cropping()
	if crop == (FFProbeCropping{}) {
		return crop
	}
	shiftX, shiftY := ChromaShifts(video.PixFmt)
	applied := FFProbeCropping{Left: crop.Left >> shiftX << shiftX, Top: crop.Top >> shiftY << shiftY}
	applied.Right = video.Width - applied.Left - (video.Width-crop.Left-crop.Right)>>shiftX<<shiftX
	applied.Bottom = video.Height - applied.Top - (video.Height-crop.Top-crop.Bottom)>>shiftY<<shiftY
	return applied
}

// FFProbeDisplayMatrix is a SideDataDisplayMatrix entry: the nine integers of the matrix, row by row.
type FFProbeDisplayMatrix [9]int

// parseDisplayMatrix reads the matrix as ffprobe prints it: three lines, each an address, a colon and three integers.
func parseDisplayMatrix(text string) (matrix FFProbeDisplayMatrix, err error) {
	read := 0
	for line := range strings.Lines(text) {
		_, values, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		for _, value := range strings.Fields(values) {
			if read == len(matrix) {
				return matrix, fmt.Errorf("a display matrix of more than %d values: %q", len(matrix), text)
			}
			if matrix[read], err = strconv.Atoi(value); err != nil {
				return matrix, fmt.Errorf("a display matrix that can not be read: %w", err)
			}
			read++
		}
	}
	if read != len(matrix) {
		return matrix, fmt.Errorf("a display matrix of %d values, not %d: %q", read, len(matrix), text)
	}
	return
}

// Orientation is what ffmpeg does to the pictures it decodes for the display matrix of their stream, as the filters it
// puts before those of the command: a turn, a flip, both, or none (empty).
type Orientation string

const (
	OrientationNone                 Orientation = ""
	OrientationHFlip                Orientation = "hflip"
	OrientationVFlip                Orientation = "vflip"
	OrientationHalfTurn             Orientation = "hflip,vflip"
	OrientationClockwise            Orientation = "transpose=clock"
	OrientationCounterclockwise     Orientation = "transpose=cclock"
	OrientationClockwiseFlip        Orientation = "transpose=clock_flip"
	OrientationCounterclockwiseFlip Orientation = "transpose=cclock_flip"
	orientationRotate                           = "rotate=" // any other angle, in degrees, the size kept
	orientationTranspose                        = "transpose="
)

// SwapsSides tells whether the width of the pictures becomes their height.
func (o Orientation) SwapsSides() bool { return strings.HasPrefix(string(o), orientationTranspose) }

// String describes the orientation as a sentence says what a file declares.
func (o Orientation) String() string {
	switch o {
	case OrientationNone:
		return "no rotation"
	case OrientationHFlip:
		return "a horizontal flip"
	case OrientationVFlip:
		return "a vertical flip"
	case OrientationHalfTurn:
		return "a rotation of 180 degrees"
	case OrientationClockwise:
		return "a rotation of 90 degrees clockwise"
	case OrientationCounterclockwise:
		return "a rotation of 90 degrees counterclockwise"
	case OrientationClockwiseFlip:
		return "a rotation of 90 degrees clockwise, then a vertical flip"
	case OrientationCounterclockwiseFlip:
		return "a rotation of 90 degrees counterclockwise, then a vertical flip"
	}
	return "a rotation of " + strings.TrimPrefix(string(o), orientationRotate) + " degrees clockwise"
}

// Orientation returns what ffmpeg does to the pictures of the stream for its display matrix, computed as its command line
// does (TestOrientation holds it against the pictures ffmpeg gives): its scale and its translation count for nothing, and
// two matrices that differ by them alone give the same pictures.
//
// The matrix of the stream alone: ffmpeg also obeys the one a decoded frame holds (the display orientation of an H.264 or
// HEVC bitstream), which ffprobe does not tell of the stream.
func (video *FFProbeBinaryStream) Orientation() Orientation {
	for _, data := range video.SideDataList {
		if data.SideDataType == SideDataDisplayMatrix {
			return data.DisplayMatrix.orientation()
		}
	}
	return OrientationNone
}

func (m FFProbeDisplayMatrix) orientation() Orientation {
	theta := 0.0
	if x, y := math.Hypot(float64(m[0]), float64(m[3])), math.Hypot(float64(m[1]), float64(m[4])); x != 0 && y != 0 {
		theta = math.Round(math.Atan2(float64(m[1])/y, float64(m[0])/x) * 180 / math.Pi)
		if theta < 0 {
			theta += 360
		}
	}
	switch theta {
	case 0:
		if m[4] < 0 {
			return OrientationVFlip
		}
		return OrientationNone
	case 1: // ffmpeg turns by more than a degree, and flips below one
		return OrientationNone
	case 90:
		if m[3] > 0 {
			return OrientationCounterclockwiseFlip
		}
		return OrientationClockwise
	case 180:
		if m[4] < 0 {
			return OrientationHalfTurn
		}
		return OrientationHFlip
	case 270:
		if m[3] < 0 {
			return OrientationClockwiseFlip
		}
		return OrientationCounterclockwise
	}
	return Orientation(orientationRotate + strconv.Itoa(int(theta)))
}

// DecodedSize returns the size of the pictures ffmpeg gives of the stream in memory: Width and Height, less the
// crop its container declares, turned as its display matrix says.
//
// # WHY NOT WIDTH AND HEIGHT
//
// ffprobe gives the size before both, for the stream and for its frames alike, and ffmpeg applies them to what
// it decodes, whichever decoder it uses, the crop first: the master, the encodes and libvmaf's inputs all have the
// size they leave. The crop is made of whole chroma samples (AppliedCropping): 322x182 pictures in 4:2:0 cropped
// by a column and a row are decoded to 320x180 (BENCHMARKS.md, Odd picture sizes).
//
// The pictures a decoder leaves on the GPU are the exception, NVDEC's keeping the size before both: see keepsOnGPU.
func (video *FFProbeBinaryStream) DecodedSize() (width, height int) {
	crop := video.AppliedCropping()
	width, height = video.Width-crop.Left-crop.Right, video.Height-crop.Top-crop.Bottom
	if video.Orientation().SwapsSides() {
		return height, width
	}
	return
}

// keepsOnGPU tells whether the encoder functions of a GPU leave the pictures of video, of the file at input, on it from the
// decoder dec to their encoder: where that decoder gives the pictures of a software decode, and no container crops them,
// which ffmpeg does to pictures in memory alone (NVDEC's were seen to keep their size, VA-API's were not run). Turned
// ones are left as they are coded, and their encode declares the matrix.
func keepsOnGPU(ctx context.Context, dec HWDecoderConfig, input string, video *FFProbeBinaryStream, debug func(string), runtimeError func(error)) bool {
	return video.AppliedCropping() == FFProbeCropping{} && dec.decoding(ctx, input, video, debug, runtimeError).Enabled()
}

// EncodeInputSize returns the size of the pictures encoder codes of video, of the file at input, given to its function as
// it is: DecodedSize, or the size before the rotation of its container where that function leaves the pictures on
// the GPU (see keepsOnGPU).
func EncodeInputSize(ctx context.Context, encoder Encoder, input string, video *FFProbeBinaryStream, debug func(string)) (width, height int) {
	if video.Orientation().SwapsSides() {
		var dec HWDecoderConfig
		switch encoder {
		case HEVCEncoderNVEnc, AV1EncoderNVEnc:
			dec.NVDec = true
		case HEVCEncoderVAAPI, AV1EncoderVAAPI:
			dec.VAAPIDec = true
		}
		if dec.Enabled() && keepsOnGPU(ctx, dec, input, video, debug, nil) {
			return video.Width, video.Height
		}
	}
	return video.DecodedSize()
}

// ChromaShifts returns how many times the chroma of the pictures of ffprobe's pixel format (pix_fmt) is halved
// along each axis: 1 and 1 in 4:2:0, 1 and 0 in 4:2:2, 0 and 1 in 4:4:0, 2 and 0 in 4:1:1, 2 and 2 in 4:1:0, 0
// and 0 for every other (4:4:4, RGB, gray, XYZ) and for one that is not known. It knows every YUV format of
// ffmpeg's master build of 2026-12 (N-130592) and of 9.0.2, those of the frames on a GPU left out, which
// TestChromaShifts holds against the ffprobe it runs.
func ChromaShifts(pixFmt string) (x, y int) {
	has := func(prefixes ...string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(pixFmt, prefix) {
				return true
			}
		}
		return false
	}
	switch {
	case has("yuv420", "yuvj420", "yuva420", "nv12", "nv21", "p010", "p012", "p016"):
		return 1, 1
	case has("yuv422", "yuvj422", "yuva422", "nv16", "nv20", "p210", "p212", "p216", "y210", "y212", "y216",
		"uyvy422", "yuyv422", "yvyu422"):
		return 1, 0
	case has("yuv440", "yuvj440"):
		return 0, 1
	case has("yuv411", "yuvj411", "uyyvyy411"):
		return 2, 0
	case has("yuv410"):
		return 2, 2
	}
	return 0, 0
}
