package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hekmon/sptenc/ffmpeg"

	"github.com/fatih/color"
	"github.com/olekukonko/tablewriter"
	"github.com/olekukonko/tablewriter/renderer"
	"github.com/olekukonko/tablewriter/tw"
)

var (
	encodersHEVC = []string{
		// HEVC
		string(ffmpeg.HEVCEncoderLibx265), string(ffmpeg.HEVCEncoderNVEnc),
		string(ffmpeg.HEVCEncoderVAAPI), string(ffmpeg.HEVCEncoderD3D12VA),
		string(ffmpeg.HEVCEncoderVideoToolbox),
	}
	encodersAV1 = []string{
		// AV1
		string(ffmpeg.AV1EncoderSVTAV1),
		string(ffmpeg.AV1EncoderNVEnc), string(ffmpeg.AV1EncoderVAAPI),
	}
	allEncoders = append(encodersHEVC, encodersAV1...)
)

var (
	tableConfig = tablewriter.Config{
		Header: tw.CellConfig{
			Formatting: tw.CellFormatting{
				AutoFormat: tw.Off,
			},
			Alignment: tw.CellAlignment{
				PerColumn: []tw.Align{
					tw.AlignLeft, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter,
				},
			},
		},
		Row: tw.CellConfig{
			Alignment: tw.CellAlignment{
				PerColumn: []tw.Align{
					tw.AlignRight, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter, tw.AlignCenter,
				},
			},
		},
	}
	// Override the Colorized renderer defaults to remove the background color
	// (BgBlack) from borders and separators while keeping a white foreground.
	// This makes tables easier to read without introducing colorful styling
	// that might conflict with user terminal themes.
	tableColorCfg = renderer.ColorizedConfig{
		Header: renderer.Tint{
			FG: renderer.Colors{color.Bold},
			Columns: []renderer.Tint{
				{FG: renderer.Colors{color.Underline, color.Bold}}, // column 0
			},
		},
		Column: renderer.Tint{
			Columns: []renderer.Tint{
				{FG: renderer.Colors{color.Bold}}, // column 0
			},
		},
		Border: renderer.Tint{
			FG: renderer.Colors{color.FgWhite},
		},
		Separator: renderer.Tint{
			FG: renderer.Colors{color.FgWhite},
		},
	}
)

func renderHEVCEncodersAvailability(encoders ffmpeg.EncodersInfo) string {
	var buff strings.Builder
	table := tablewriter.NewTable(&buff,
		tablewriter.WithConfig(tableConfig),
		tablewriter.WithRenderer(renderer.NewColorized(tableColorCfg)),
	)
	table.Header("HEVC", "CPU", "NVIDIA GPU", "AMD GPU", "Intel GPU", "Apple Silicon")
	table.Append([]string{
		"Linux",
		encoderCell(ffmpeg.HEVCEncoderLibx265, encoders),
		encoderCell(ffmpeg.HEVCEncoderNVEnc, encoders),
		encoderCell(ffmpeg.HEVCEncoderVAAPI, encoders),
		encoderCell(ffmpeg.HEVCEncoderVAAPI, encoders),
		"n/a",
	})
	table.Append([]string{
		"Windows",
		encoderCell(ffmpeg.HEVCEncoderLibx265, encoders),
		encoderCell(ffmpeg.HEVCEncoderNVEnc, encoders),
		encoderCell(ffmpeg.HEVCEncoderD3D12VA, encoders),
		encoderCell(ffmpeg.HEVCEncoderD3D12VA, encoders),
		"n/a",
	})
	table.Append([]string{
		"MacOS",
		encoderCell(ffmpeg.HEVCEncoderLibx265, encoders),
		"n/a",
		"n/a",
		"n/a",
		encoderCell(ffmpeg.HEVCEncoderVideoToolbox, encoders),
	})
	table.Render()
	return buff.String()
}

func renderAV1EncodersAvailability(encoders ffmpeg.EncodersInfo) string {
	var buff strings.Builder
	table := tablewriter.NewTable(&buff,
		tablewriter.WithConfig(tableConfig),
		tablewriter.WithRenderer(renderer.NewColorized(tableColorCfg)),
	)
	table.Header("AV1", "CPU", "NVIDIA GPU", "AMD GPU", "Intel GPU", "Apple Silicon")
	cpuLinux := encoderCell(ffmpeg.AV1EncoderSVTAV1, encoders)
	table.Append([]string{
		"Linux",
		cpuLinux,
		encoderCell(ffmpeg.AV1EncoderNVEnc, encoders),
		encoderCell(ffmpeg.AV1EncoderVAAPI, encoders),
		encoderCell(ffmpeg.AV1EncoderVAAPI, encoders),
		"n/a",
	})
	table.Append([]string{
		"Windows",
		cpuLinux,
		encoderCell(ffmpeg.AV1EncoderNVEnc, encoders),
		"unsupported",
		"unsupported",
		"n/a",
	})
	table.Append([]string{
		"MacOS",
		cpuLinux,
		"n/a",
		"n/a",
		"n/a",
		"unsupported",
	})
	table.Render()
	return buff.String()
}

// hdrEncoderMark follows, in the tables of check, the name of an encoder a PQ source is taken with.
const hdrEncoderMark = "*"

// encoderCell is the cell of an encoder in the tables of check: its name, struck when this ffmpeg does not
// have it, then hdrEncoderMark for one of hdrStaticEncoders, the list encode refuses a PQ source by. The
// mark is not struck: it tells of the encoder, whatever the ffmpeg.
func encoderCell(encoder ffmpeg.Encoder, encoders ffmpeg.EncodersInfo) string {
	cell := string(encoder)
	if !encoders.Has(cell) {
		cell = color.New(color.CrossedOut).Sprint(cell)
	}
	if slices.Contains(hdrStaticEncoders, encoder) {
		cell += hdrEncoderMark
	}
	return cell
}

// hdrEncodersLegend says, under the tables, what hdrEncoderMark tells, and which encoders keep the dynamic
// metadata (see planDynamicMetadata). hasHDRModels false adds that this ffmpeg encodes no HDR10 source,
// whatever the encoder: the marks alone would promise it.
func hdrEncodersLegend(hasHDRModels bool) string {
	legend := "  " + hdrEncoderMark + " takes HDR10 (PQ) sources, the others refuse them. Dolby Vision and HDR10+ are kept with the\n" +
		"    HEVC ones alone, using the programs listed above.\n"
	if !hasHDRModels {
		legend += "    No HDR10 source can be encoded with this ffmpeg until it has the HDR models.\n"
	}
	return legend
}

func encoderValidator(e string) error {
	if !slices.Contains(allEncoders, e) {
		return fmt.Errorf("invalid encoder %q, valid values are: %s", e, strings.Join(allEncoders, ", "))
	}
	return nil
}

// checkEncoderSize refuses a source whose pictures the encoder does not hold as they are (see
// ffmpeg.CheckEncodeSize), saying what to do: sptenc does not crop by itself, which line to lose being the
// user's choice. name is the source in the refusal. No video is no refusal: checkSourceVideo says it.
func checkEncoderSize(encoder ffmpeg.Encoder, video *ffmpeg.FFProbeBinaryStream, name string) error {
	if video == nil {
		return nil
	}
	width, height := video.DecodedSize()
	if err := ffmpeg.CheckEncodeSize(encoder, width, height); err != nil {
		return fmt.Errorf("%s has an odd width or height: %w\nEncode it with %s, which keeps its size, or crop it to %dx%d first (see MANUAL.md, Odd picture sizes)",
			name, err, ffmpeg.AV1EncoderSVTAV1, width-width%2, height-height%2)
	}
	return nil
}
