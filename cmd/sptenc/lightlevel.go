package main

import (
	"context"
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"time"

	"github.com/hekmon/liveprogress/v2"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/lightlevel"

	"al.essio.dev/pkg/shellescape"
)

// lightLevelPlan is what encode does with the content light level (MaxCLL, MaxFALL) of a PQ source:
// the one it declares kept, or one measured on its pictures and declared on the output (see
// planLightLevel). Its zero value, an SDR source's, measures nothing.
type lightLevelPlan struct {
	// measure tells the light level is measured: the source declares none, 0 and 0, or a pair
	// holding a 0.
	measure bool
	// what names the source in the lines and errors (see checkHDRSource).
	what string
	// declared is the light level the source declares, nil for none; mastering the mastering
	// display it declares, nil for none, for the line of a MaxCLL measured above its maximum.
	declared  *ffmpeg.LightLevel
	mastering *ffmpeg.MasteringDisplay
	// format and config are how the frames are written for the measure and measured: the format
	// of the samples as the stream decodes them (see ffmpeg.RawFormatOf), its size, range, matrix
	// and chroma siting. The segments of a directory are each measured at the siting they declare.
	format ffmpeg.RawFormat
	config lightlevel.Config
	// sitingDeclared and sitingAssumed tell whether the stream measured, or the segments of a
	// directory, declare a chroma siting, and whether one declares none, read on the left (see
	// lightSiting): both may hold for a directory, for the tag.
	sitingDeclared, sitingAssumed bool
	// result is the measure, once made, and elapsed what it took (the master's time for a file,
	// whose measure is made by the master's ffmpeg).
	result  *lightlevel.Result
	elapsed time.Duration
}

// planLightLevel decides what is done with the content light level of a PQ source (stream, named
// what; data its HDR side data, see ffmpeg.FrameThenStream): a light level whose two values are
// above 0 is kept and nothing is measured; one that is absent, 0 and 0, or holds a 0 is measured on
// the source's pictures, before the search, and the measure declared on the output. It refuses a
// source to measure whose pictures can not be read exactly (see ffmpeg.RawFormatOf: float samples
// among them) or whose matrix or chroma siting the measure does not know.
//
// # WHY MEASURED
//
// A PQ output declaring no light level where one could have been measured is not accepted: a display
// reads it to tone map, and a source declaring none, or 0 and 0 (what an encoder writes for a light
// level it was not given, see ffmpeg.LightLevel.None), leaves it guessing. The value declared is the
// source's measured light level, the pictures as decoded before any conversion of sptenc's, not a
// bound on the output's pictures, whose own light level an encode moves (MaxCLL 0.2% to 11.4% lower
// on the encodes measured, MaxFALL the same: BENCHMARKS.md, Measured content light levels).
//
// # WHY A DECLARED PAIR IS KEPT, AND A PAIR HOLDING A 0 MEASURED WHOLE
//
// A pair whose values are both above 0 is what the source's maker declared, by their own method on
// their own pictures: replaced, the output would declare another method's value under the same
// name. A pair holding a 0 declares one value and not the other: filled with a measured value it
// would mix two methods in one pair, so both are measured and the declared one is said replaced.
//
// # WHY A SOURCE IS REFUSED RATHER THAN DECLARING NONE
//
// A light level the measure can not compute exactly (pixel formats whose samples ffmpeg does not
// hand over unchanged, float samples, a matrix or siting it does not know) would be invented or
// truncated: the run is refused before anything long, naming why, and the user can declare the light
// level in the file.
func planLightLevel(what string, stream *ffmpeg.FFProbeBinaryStream, data ffmpeg.HDRSideData) (plan lightLevelPlan, err error) {
	plan = lightLevelPlan{what: what, declared: data.LightLevel, mastering: data.MasteringDisplay}
	if declared := data.LightLevel; declared != nil && declared.MaxContent > 0 && declared.MaxAverage > 0 {
		return plan, nil
	}
	plan.measure = true
	refuse := func(reason string, args ...any) (lightLevelPlan, error) {
		return lightLevelPlan{}, fmt.Errorf("%s declares %s, and sptenc measures the light level it declares on the output on its pictures, which it can not do here: %s",
			what, plan.declaredWords(), fmt.Sprintf(reason, args...))
	}
	if plan.format, err = ffmpeg.RawFormatOf(stream.PixFmt); err != nil {
		return refuse("%s", err)
	}
	width, height := stream.DecodedSize() // the raw frames are read by their size
	plan.config = lightlevel.Config{
		Width:        width,
		Height:       height,
		BitDepth:     plan.format.BitDepth,
		RGB:          plan.format.RGB,
		ChromaShiftX: plan.format.ChromaShiftX,
		ChromaShiftY: plan.format.ChromaShiftY,
		FullRange:    plan.format.FullRange || stream.ColorRange == "pc",
	}
	if !plan.format.RGB {
		matrix := declaredColors(stream).Matrix
		var known bool
		if plan.config.Matrix, known = lightMatrix(matrix); !known {
			return refuse("its matrix %s is none of bt2020nc, bt709, smpte170m, bt470bg, fcc and smpte240m", matrix)
		}
		var siting lightlevel.Siting
		var declared bool
		if siting, declared, err = lightSiting(stream.ChromaLocation); err != nil {
			return refuse("%s", err)
		}
		plan.config.Siting, plan.sitingDeclared, plan.sitingAssumed = siting, declared, !declared
	}
	return plan, nil
}

// lightMatrix is the matrix a stream declaring matrix (ffprobe's color_space) is measured with,
// known false for one the measure has no coefficients for.
func lightMatrix(matrix string) (m lightlevel.Matrix, known bool) {
	switch matrix {
	case "bt2020nc":
		return lightlevel.MatrixBT2020NC, true
	case "bt709":
		return lightlevel.MatrixBT709, true
	case "smpte170m", "bt470bg":
		return lightlevel.MatrixBT601, true
	case "fcc":
		return lightlevel.MatrixFCC, true
	case "smpte240m":
		return lightlevel.MatrixSMPTE240M, true
	}
	return lightlevel.Matrix{}, false
}

// lightSiting is the chroma siting of a stream declaring location (ffprobe's chroma_location), and
// whether it declares one: left where it declares none, as HEVC decoders assume (see
// ffmpeg.FullChromaToMasterFilter).
func lightSiting(location string) (siting lightlevel.Siting, declared bool, err error) {
	switch location {
	case "", "unspecified":
		return lightlevel.SitingLeft, false, nil
	case "left":
		return lightlevel.SitingLeft, true, nil
	case "center":
		return lightlevel.SitingCenter, true, nil
	case "topleft":
		return lightlevel.SitingTopLeft, true, nil
	case "top":
		return lightlevel.SitingTop, true, nil
	case "bottomleft":
		return lightlevel.SitingBottomLeft, true, nil
	case "bottom":
		return lightlevel.SitingBottom, true, nil
	}
	return 0, false, fmt.Errorf("its chroma location %q is none the measure knows", location)
}

// declaredWords says what the source declares of a light level, for the lines and errors.
func (plan lightLevelPlan) declaredWords() string {
	switch declared := plan.declared; {
	case declared == nil:
		return "no content light level"
	case declared.MaxContent == 0 && declared.MaxAverage == 0:
		return "a content light level of 0 and 0, what an encoder writes for one it was not given"
	default:
		return fmt.Sprintf("a content light level of MaxCLL %d and MaxFALL %d, one of them 0", declared.MaxContent, declared.MaxAverage)
	}
}

// startLine is the line printed before the measure.
func (plan lightLevelPlan) startLine() string {
	// the name of a directory's segments ends with a comma, made to stand before "declares"
	line := fmt.Sprintf("Measuring the content light level of %s, which declares %s", strings.TrimSuffix(plan.what, ","), plan.declaredWords())
	if declared := plan.declared; declared != nil && (declared.MaxContent != 0 || declared.MaxAverage != 0) {
		line += ": both values are measured, and replace the declared ones"
	}
	return line
}

// resultLines are the lines printed once the measure is made.
func (plan lightLevelPlan) resultLines() (lines []string) {
	result := plan.result
	frames := fmt.Sprintf("%d %s in %s", result.Frames, pluralize(result.Frames, "frame", "frames"), plan.elapsed.Round(time.Second))
	if result.MaxCLL == 0 && result.MaxFALL == 0 {
		return []string{"\tMeasured no pixel above 0 cd/m² over " + frames + ": no light level declared on the output"}
	}
	line := fmt.Sprintf("\tMeasured MaxCLL %d, MaxFALL %d cd/m² over %s: declared on the output", result.MaxCLL, result.MaxFALL, frames)
	if result.Clamped {
		line += " (MaxCLL reached by pixels whose R', G' or B' came out above 1 from their Y'CbCr, read as 1)"
	}
	lines = append(lines, line)
	if md := plan.mastering; !md.None() && md.HasLuminance && md.MaxLuminance != nil &&
		new(big.Rat).SetInt64(int64(result.MaxCLL)).Cmp(md.MaxLuminance) > 0 {
		lines = append(lines, fmt.Sprintf("\tThe measured MaxCLL is above the maximum luminance of the mastering display %s declares (%s cd/m²): declared as measured",
			plan.what, md.MaxLuminance.FloatString(4)))
	}
	return
}

// contentLight is the light level every encode declares (see pipeline.EncoderAdapter.ContentLight):
// the measured one, nil when nothing was measured (the encoders keep what their input declares). A
// measure of 0 and 0 is declared over a source declaring a pair holding a 0, so that the output does
// not keep half of it, and is not declared over a source declaring none, or 0 and 0, which the
// encoders keep as they are.
func (plan lightLevelPlan) contentLight() *ffmpeg.LightLevel {
	if !plan.measure || plan.result == nil {
		return nil
	}
	light := &ffmpeg.LightLevel{MaxContent: plan.result.MaxCLL, MaxAverage: plan.result.MaxFALL}
	if light.None() && plan.declared.None() {
		return nil
	}
	return light
}

// expected is the light level the output must declare (see verifyHDRMetadata): the measured one, a
// measure of 0 and 0 as none, or the source's (declared) when nothing was measured.
func (plan lightLevelPlan) expected(declared *ffmpeg.LightLevel) *ffmpeg.LightLevel {
	if !plan.measure || plan.result == nil {
		return declared
	}
	light := &ffmpeg.LightLevel{MaxContent: plan.result.MaxCLL, MaxAverage: plan.result.MaxFALL}
	if light.None() {
		return nil
	}
	return light
}

// reference names, in the warnings of verifyHDRMetadata, the light level the output is compared with.
func (plan lightLevelPlan) reference() string {
	if plan.measure && plan.result != nil {
		return "the value measured on the source"
	}
	return "the source"
}

// tag is the value of sptenc_hdr_content_light_level (see metadata.HDR.ContentLightLevel): how the
// light level declared on the output was measured, empty when it was not. Chroma read on the left
// because the stream declares no siting is said so, not as a declared siting.
func (plan lightLevelPlan) tag() string {
	if !plan.measure || plan.result == nil {
		return ""
	}
	tag := "measured: maxRGB, PQ, whole picture, "
	switch {
	case plan.config.RGB:
		tag += "R'G'B' samples"
	case plan.config.ChromaShiftX == 0 && plan.config.ChromaShiftY == 0:
		tag += "full chroma"
	case !plan.sitingAssumed:
		tag += "bilinear chroma at the declared siting"
	case !plan.sitingDeclared:
		tag += "bilinear chroma at the left siting, assumed as none is declared"
	default:
		tag += "bilinear chroma at the declared siting, the left one assumed where none is declared"
	}
	if plan.result.MaxCLL == 0 && plan.result.MaxFALL == 0 {
		tag += "; no pixel above 0 cd/m², none declared"
	}
	return tag
}

// liveMeasureSegmentsLightLevel measures the content light level of the segments of a pre-split
// directory (see planLightLevel), one after the other under one bar, each at the chroma siting it
// declares: the light level of their frames together is the largest MaxCLL and the largest MaxFALL
// of the segments (see lightlevel.Union). It returns their frames, which checkSegmentsFrames
// compares with the original file's then: the measure decodes every frame, as the count did.
//
// The segments are decoded as their count decoded them (see checkSegmentsFrames, WHY DECODED): in
// software where they get masters, with the run's hardware decoder (dec) otherwise, each at its own
// bit depth (see ffmpeg.RawFormatOf). A segment whose picture size, pixel format, range or matrix
// changes mid-stream is refused, as the detection's feed refuses one (see ffmpeg.FeedRawFrames).
func liveMeasureSegmentsLightLevel(ctx context.Context, plan *lightLevelPlan, segments []string, durations []time.Duration,
	segmentsMasters, debug bool, dec ffmpeg.HWDecoderConfig) (frames int, err error) {
	bypass := liveprogress.Bypass()
	fmt.Fprintln(bypass, plan.startLine())
	if segmentsMasters {
		dec = ffmpeg.HWDecoderConfig{}
	}
	var all time.Duration
	for _, duration := range durations {
		all += duration
	}
	var (
		done    time.Duration // the segments measured already
		current int
	)
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(all)),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "  Measuring | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | segment %d/%d", current+1, len(segments))
		}),
	)
	defer liveprogress.RemoveBar(bar)
	start := time.Now()
	var result lightlevel.Result
	plan.sitingDeclared, plan.sitingAssumed = false, false
	for current = range segments {
		name := shellescape.Quote(filepath.Base(segments[current]))
		var stats ffmpeg.FFProbeStats
		if stats, err = getStreamsInfos(ctx, segments[current], debug); err != nil {
			if countCancelled(ctx, err) {
				return 0, err
			}
			return 0, fmt.Errorf("failed to probe segment %s for the measure of its light level: %w", name, err)
		}
		video := stats.VideoTrackSkippingCovers()
		if video == nil {
			return 0, fmt.Errorf("segment %s holds no video stream", name)
		}
		config := plan.config
		if !config.RGB {
			var declared bool
			if config.Siting, declared, err = lightSiting(video.ChromaLocation); err != nil {
				return 0, fmt.Errorf("segment %s: %w", name, err)
			}
			plan.sitingDeclared, plan.sitingAssumed = plan.sitingDeclared || declared, plan.sitingAssumed || !declared
		}
		var measure *lightlevel.Measure
		if measure, err = lightlevel.New(config); err != nil {
			return 0, fmt.Errorf("failed to measure the light level of segment %s: %w", name, err)
		}
		var rate float64
		if value := frameRateValue(video.RFrameRate); value != nil {
			rate, _ = value.Float64()
		}
		segmentDone := done
		_, err = ffmpeg.FeedRawFrames(ctx, ffmpeg.FeedRawFramesConfig{
			Path:            segments[current],
			Codec:           video.CodecName,
			Format:          plan.format,
			Width:           config.Width,
			Height:          config.Height,
			Output:          measure,
			NVDec:           dec.NVDec,
			NVDevice:        dec.NVDevice,
			VAAPIDec:        dec.VAAPIDec,
			VAAPIDevice:     dec.VAAPIDevice,
			D3D12Dec:        dec.D3D12Dec,
			D3D12Device:     dec.D3D12Device,
			VideoToolboxDec: dec.VideoToolboxDec,
			Debug: func(s string) {
				if debug {
					fmt.Fprintf(bypass, "DEBUG: %s\n", s)
				}
			},
			RuntimeError: func(err error) {
				printRuntimeError(ctx, bypass, "", err)
			},
			FramesReport: func(frames int) {
				if rate > 0 {
					bar.CurrentSet(uint64(segmentDone + min(durations[current], time.Duration(float64(frames)/rate*float64(time.Second)))))
				}
			},
		})
		if err != nil {
			if countCancelled(ctx, err) {
				return 0, err
			}
			return 0, fmt.Errorf("failed to measure the light level of segment %s: %w", name, err)
		}
		result = lightlevel.Union(result, measure.Result())
		done += durations[current]
		bar.CurrentSet(uint64(done))
	}
	plan.result, plan.elapsed = &result, time.Since(start)
	for _, line := range plan.resultLines() {
		fmt.Fprintln(bypass, line)
	}
	return result.Frames, nil
}

// checkContentLightOption refuses, before anything long, an ffmpeg that can not declare the light
// level measured on a source (see ffmpeg.ContentLightProbe): the encodes declare it with ffmpeg's
// -content_light option, which the first of them would otherwise fail on, after the detection and
// the master. Nothing is run when nothing is measured. A cancellation is returned as it is.
func checkContentLightOption(ctx context.Context, plan lightLevelPlan) error {
	if !plan.measure {
		return nil
	}
	if err := ffmpeg.ContentLightProbe(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the content light level measured on %s is declared on the output with ffmpeg's -content_light option: %w", plan.what, err)
	}
	return nil
}
