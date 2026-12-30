package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RawFormat is a planar pixel format ffmpeg writes raw frames in, for a reader computing on every
// sample (the measure of the light level of a PQ source, see FeedRawFrames and
// FFV1VideoMasterConfig.RawFrames): the planes one after the other, no padding, a sample on one
// byte at 8 bits and on two little-endian bytes above.
type RawFormat struct {
	// PixFmt is ffmpeg's name of the format (yuv420p10le, gbrp12le...).
	PixFmt string
	// BitDepth is the bits of a sample, 8 to 16.
	BitDepth int
	// RGB tells planar R'G'B' (gbrp: the planes G, B, R); Y'CbCr otherwise (Y, Cb, Cr).
	RGB bool
	// ChromaShiftX and ChromaShiftY are the subsampling of the chroma planes of a Y'CbCr format,
	// 0 or 1 each (1 and 1 for 4:2:0).
	ChromaShiftX, ChromaShiftY int
	// FullRange tells a format whose samples are full range by definition (ffmpeg's yuvj formats),
	// whatever the stream declares.
	FullRange bool
}

// FrameSize is the size in bytes of a raw frame of width x height in the format.
func (format RawFormat) FrameSize(width, height int) int {
	sample := 1
	if format.BitDepth > 8 {
		sample = 2
	}
	if format.RGB {
		return 3 * width * height * sample
	}
	cw := (width + 1<<format.ChromaShiftX - 1) >> format.ChromaShiftX
	ch := (height + 1<<format.ChromaShiftY - 1) >> format.ChromaShiftY
	return (width*height + 2*cw*ch) * sample
}

// ErrFloatPixelFormat tells a pixel format whose samples are floats, which RawFormatOf refuses.
var ErrFloatPixelFormat = errors.New("float samples")

var (
	planarYUVFormat = regexp.MustCompile(`^yuv(a|j)?(420|422|440|444)p(9|10|12|14|16)?(le|be|msble|msbbe)?$`)
	planarRGBFormat = regexp.MustCompile(`^gbra?p(9|10|12|14|16)?(le|be|msble|msbbe)?$`)
)

// rawFormatsOther are the formats that are not planar, and the planar format each is written in:
// the same samples, repacked.
var rawFormatsOther = map[string]string{
	// semi-planar Y'CbCr (the hardware decoders' formats: p010 for NVDEC, VA-API, D3D12VA and
	// VideoToolbox at 10 bits)
	"nv12": "yuv420p", "nv21": "yuv420p", "nv16": "yuv422p", "nv24": "yuv444p", "nv42": "yuv444p",
	"nv20le": "yuv422p10le", "nv20be": "yuv422p10le",
	"p010le": "yuv420p10le", "p010be": "yuv420p10le", "p012le": "yuv420p12le", "p012be": "yuv420p12le",
	"p016le": "yuv420p16le", "p016be": "yuv420p16le",
	"p210le": "yuv422p10le", "p210be": "yuv422p10le", "p212le": "yuv422p12le", "p212be": "yuv422p12le",
	"p216le": "yuv422p16le", "p216be": "yuv422p16le",
	"p410le": "yuv444p10le", "p410be": "yuv444p10le", "p412le": "yuv444p12le", "p412be": "yuv444p12le",
	"p416le": "yuv444p16le", "p416be": "yuv444p16le",
	// packed Y'CbCr
	"yuyv422": "yuv422p", "uyvy422": "yuv422p", "yvyu422": "yuv422p",
	"y210le": "yuv422p10le", "y212le": "yuv422p12le", "y216le": "yuv422p16le",
	"vuya": "yuv444p", "vuyx": "yuv444p", "ayuv": "yuv444p", "uyva": "yuv444p", "vyu444": "yuv444p",
	"xv30le": "yuv444p10le", "v30xle": "yuv444p10le",
	"xv36le": "yuv444p12le", "xv36be": "yuv444p12le", "xv48le": "yuv444p16le", "xv48be": "yuv444p16le",
	"ayuv64le": "yuv444p16le", "ayuv64be": "yuv444p16le",
	// packed R'G'B'
	"rgb24": "gbrp", "bgr24": "gbrp", "argb": "gbrp", "rgba": "gbrp", "abgr": "gbrp", "bgra": "gbrp",
	"0rgb": "gbrp", "rgb0": "gbrp", "0bgr": "gbrp", "bgr0": "gbrp",
	"x2rgb10le": "gbrp10le", "x2bgr10le": "gbrp10le",
	"rgb48le": "gbrp16le", "rgb48be": "gbrp16le", "bgr48le": "gbrp16le", "bgr48be": "gbrp16le",
	"rgba64le": "gbrp16le", "rgba64be": "gbrp16le", "bgra64le": "gbrp16le", "bgra64be": "gbrp16le",
}

// RawFormatOf returns the planar format the frames of a stream decoded as pixFmt (ffprobe's
// pix_fmt, the software decoder's format) are written in for a reader of every sample: the same
// samples at the same bit depth and subsampling, repacked (planes for a semi-planar or packed
// format, little-endian, the alpha plane dropped). It refuses float formats (ErrFloatPixelFormat),
// and those whose samples are not Y'CbCr or R'G'B' of 8 to 16 bits with a chroma subsampled by at
// most 2 on each axis (gray, palettes, Bayer, XYZ, 4:1:1, 4:1:0, RGB of fewer than 8 bits a
// component).
//
// # WHY THE STREAM'S OWN BIT DEPTH
//
// A sample converted to another bit depth is rounded, and not alike on every path: 24 frames of
// 12-bit 4:2:0 HEVC decoded by NVDEC to 10 bits differed from their software decode converted to 10
// bits by ffmpeg on 25.0% of their samples, where at 12 bits the two decodes were identical
// (BENCHMARKS.md, Measured content light levels). At its own depth a format is only repacked,
// which changes no sample: frames of random samples written in every format RawFormatOf takes, by
// the layout libavutil gives it, came out of
// ffmpeg's conversion with the very samples, and so did the 16-bit layouts hardware decoders hand
// streams of 10 and 12 bits in (TestRawFormatsDirect, ffmpeg 9.0.2 and its master build of 2026-12).
// The formats whose conversion changed samples are refused (rawFormatsInexact).
func RawFormatOf(pixFmt string) (format RawFormat, err error) {
	if strings.Contains(pixFmt, "f32") || strings.Contains(pixFmt, "f16") {
		return RawFormat{}, fmt.Errorf("pixel format %s: %w", pixFmt, ErrFloatPixelFormat)
	}
	if rawFormatsInexact[pixFmt] {
		return RawFormat{}, fmt.Errorf("pixel format %s: ffmpeg's conversion of its samples into planes at their bit depth changes them", pixFmt)
	}
	planar := pixFmt
	if other, found := rawFormatsOther[pixFmt]; found {
		planar = other
	}
	if m := planarYUVFormat.FindStringSubmatch(planar); m != nil {
		depth := 8
		if m[3] != "" {
			depth, _ = strconv.Atoi(m[3])
		}
		format = RawFormat{BitDepth: depth}
		switch m[2] {
		case "420":
			format.ChromaShiftX, format.ChromaShiftY = 1, 1
		case "422":
			format.ChromaShiftX = 1
		case "440":
			format.ChromaShiftY = 1
		}
		switch {
		case m[1] == "j":
			if depth != 8 {
				break
			}
			format.FullRange = true
			format.PixFmt = "yuvj" + m[2] + "p"
		case depth == 8:
			format.PixFmt = "yuv" + m[2] + "p"
		default:
			format.PixFmt = "yuv" + m[2] + "p" + m[3] + "le"
		}
		if format.PixFmt != "" && rawPlanarFormats[format.PixFmt] {
			return format, nil
		}
	}
	if m := planarRGBFormat.FindStringSubmatch(planar); m != nil {
		format = RawFormat{RGB: true, BitDepth: 8, PixFmt: "gbrp"}
		if m[1] != "" {
			format.BitDepth, _ = strconv.Atoi(m[1])
			format.PixFmt = "gbrp" + m[1] + "le"
		}
		if rawPlanarFormats[format.PixFmt] {
			return format, nil
		}
	}
	return RawFormat{}, fmt.Errorf("pixel format %s: not Y'CbCr nor R'G'B' samples of 8 to 16 bits sptenc reads", pixFmt)
}

// rawPlanarFormats are the planar formats ffmpeg has (ffmpeg -pix_fmts, 9.0.2 and the master build
// of 2026-12: TestRawFormatsExist), that RawFormatOf may return.
var rawPlanarFormats = map[string]bool{
	"yuv420p": true, "yuv422p": true, "yuv440p": true, "yuv444p": true,
	"yuvj420p": true, "yuvj422p": true, "yuvj440p": true, "yuvj444p": true,
	"yuv420p9le": true, "yuv422p9le": true, "yuv444p9le": true,
	"yuv420p10le": true, "yuv422p10le": true, "yuv440p10le": true, "yuv444p10le": true,
	"yuv420p12le": true, "yuv422p12le": true, "yuv440p12le": true, "yuv444p12le": true,
	"yuv420p14le": true, "yuv422p14le": true, "yuv444p14le": true,
	"yuv420p16le": true, "yuv422p16le": true, "yuv444p16le": true,
	"gbrp": true, "gbrp9le": true, "gbrp10le": true, "gbrp12le": true, "gbrp14le": true, "gbrp16le": true,
}

// readFrames reads whole frames of frameSize bytes from r and writes each to output, one Write a
// frame, until r ends, a Write fails, cmdCtx is done, or ctx is: ctx is checked after each Write,
// and its cause handed to stop then (see WHY CTX ITSELF IS CHECKED AFTER EACH WRITE in FeedFrames),
// as is the error of a Write. report is given the frames written so far, at most once per
// StatsPeriod; reported is the last count it was given (-1 for none), for the caller to report the
// total once the run is known sound. readErr is the error that ended the reading (io.EOF at the end
// of a stream of whole frames, io.ErrUnexpectedEOF at a partial frame, whose partial bytes are
// returned).
//
// Frames of up to 64 KiB are read through a buffer of 16 frames (the RGB24 frames of the scene
// detection: 3,888 bytes); larger ones straight from r, a read of a whole frame needing no buffer.
func readFrames(ctx, cmdCtx context.Context, stop context.CancelCauseFunc, r io.Reader, frameSize int, output io.Writer,
	report func(frames int)) (frames, partial, reported int, readErr, writeErr error) {
	if frameSize <= 64<<10 {
		r = bufio.NewReaderSize(r, frameSize*16)
	}
	frame := make([]byte, frameSize)
	var lastReport time.Time
	reported = -1
	for cmdCtx.Err() == nil { // nothing more is written once stopped, buffered frames included
		var n int
		if n, readErr = io.ReadFull(r, frame); readErr != nil {
			partial = n
			break
		}
		if _, writeErr = output.Write(frame); writeErr != nil {
			stop(writeErr)
			break
		}
		frames++
		if ctx.Err() != nil { // that Write was the last: see WHY CTX ITSELF IS CHECKED AFTER EACH WRITE
			stop(context.Cause(ctx))
			break
		}
		if report != nil && time.Since(lastReport) >= StatsPeriod {
			report(frames)
			lastReport, reported = time.Now(), frames
		}
	}
	return
}

// FeedRawFramesConfig holds the configuration for FeedRawFrames.
type FeedRawFramesConfig struct {
	// Input
	Path  string
	Codec CodecName // of the video stream, when the caller knows it already (saves a probe where it settles the decoder)
	// Output: every frame at the size it is decoded to (Width x Height, see
	// FFProbeBinaryStream.DecodedSize), in Format (see RawFormatOf), written to Output one whole frame per Write
	Format RawFormat
	Width  int
	Height int
	Output io.Writer
	// Hardware decode (caller decides based on codec compatibility, the decoders incompatible with
	// the input codec are ignored: software decode)
	NVDec           bool   // use NVDEC for hardware-accelerated decoding
	NVDevice        int    // NVIDIA GPU index, see CUDADefaultDevice
	VAAPIDec        bool   // use VA-API for hardware-accelerated decoding
	VAAPIDevice     string // DRM render node, see VAAPIDefaultDevice
	D3D12Dec        bool   // use D3D12VA for hardware-accelerated decoding
	D3D12Device     int    // Direct3D 12 adapter index, see D3D12VADefaultDevice
	VideoToolboxDec bool   // use VideoToolbox for hardware-accelerated decoding
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors
	// FramesReport is given the number of whole frames written to Output so far, at most once per
	// StatsPeriod, and the total once ffmpeg is done
	FramesReport func(frames int)
}

// FeedRawFrames decodes the first video stream of a file and writes its frames to config.Output as
// they are decoded, at their own size and bit depth, repacked into config.Format (see RawFormatOf):
// the input of the measure of the light level of the segments of a pre-split directory. It returns
// the number of frames written.
//
// It is FeedFrames without the scaling and the conversion to RGB24: the same first video stream
// alone, each frame written once and numbered by its index (no error line on frames off the frame
// grid), the same refusal of a frame changing its picture size, pixel format, range or matrix
// mid-stream (a measure computes with the properties of the first frame), the same handling of
// Output's errors and of ctx; see FeedFrames for each.
//
// # WHY A LARGER PIPE
//
// A raw frame is large (24.9 MB for a 3840x2160 4:2:0 10-bit one), and the pipe sets the pace: the
// raw output of 509 frames of a 4K HEVC excerpt (12.7 GB), read and dropped by a Go program, took
// 5.20 to 6.36 s through Linux's default pipe of 64 KiB and 3.84 to 4.63 s through one of 1 MiB; on
// Windows 12.71 to 13.60 s through the default of os.Pipe (4,096 bytes, as GetNamedPipeInfo reports
// it) and 5.19 to 5.21 s through one of 256 KiB, the fastest of the sizes from 64 KiB to 16 MiB
// (decoding alone 2.85 to 3.92 s on both; BENCHMARKS.md, Measured content light levels). See
// rawFramesPipe, whose pipe of a given size is said on Debug (rawPipeLine).
func FeedRawFrames(ctx context.Context, config FeedRawFramesConfig) (frames int, err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	if config.Width <= 0 || config.Height <= 0 {
		err = fmt.Errorf("invalid frame size %dx%d", config.Width, config.Height)
		return
	}
	if !rawPlanarFormats[config.Format.PixFmt] {
		err = fmt.Errorf("invalid raw format %q", config.Format.PixFmt)
		return
	}
	if config.Output == nil {
		err = errors.New("output writer cannot be nil")
		return
	}
	return feed(ctx, feedConfig{
		path:      config.Path,
		output:    config.Output,
		frameSize: config.Format.FrameSize(config.Width, config.Height),
		// no -s: the frames at their own size, as decoded
		outputArgs:      []string{"-pix_fmt", config.Format.PixFmt},
		rawPipe:         true,
		nvDec:           config.NVDec,
		nvDevice:        config.NVDevice,
		vaapiDec:        config.VAAPIDec,
		vaapiDevice:     config.VAAPIDevice,
		d3d12Dec:        config.D3D12Dec,
		d3d12Device:     config.D3D12Device,
		videoToolboxDec: config.VideoToolboxDec,
		codec:           config.Codec,
		changeReasons:   measurePictureChangeReasons,
		debug:           config.Debug,
		runtimeError:    config.RuntimeError,
		framesReport:    config.FramesReport,
	})
}

// rawPipeLine is the debug line of a pipe of the raw frames made at a size of sptenc's (see
// rawFramesPipe), its size in bytes the verb.
const rawPipeLine = "The raw frames come through a pipe of %d bytes"

// rawFormatsInexact are the decoded formats whose conversion by ffmpeg into the planar format of
// their samples changes samples, which RawFormatOf refuses: R'G'B' with an alpha plane above 8 bits,
// and R'G'B' holding its samples in the top bits of 16 (frames of random samples written in each,
// converted by ffmpeg 9.0.2 and its master build of 2026-12: from 14 to 14,018 bytes of 28,140
// differed, TestRawFormatsDirect). Their 8-bit, alpha-less and Y'CbCr counterparts convert exactly.
var rawFormatsInexact = map[string]bool{
	"gbrap10le": true, "gbrap10be": true, "gbrap12le": true, "gbrap12be": true,
	"gbrap14le": true, "gbrap14be": true, "gbrap16le": true, "gbrap16be": true,
	"gbrp10msble": true, "gbrp10msbbe": true, "gbrp12msble": true, "gbrp12msbbe": true,
}
