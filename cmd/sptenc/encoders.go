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
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderLibx265), encoders.Has(string(ffmpeg.HEVCEncoderLibx265))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderNVEnc), encoders.Has(string(ffmpeg.HEVCEncoderNVEnc))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderVAAPI), encoders.Has(string(ffmpeg.HEVCEncoderVAAPI))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderVAAPI), encoders.Has(string(ffmpeg.HEVCEncoderVAAPI))),
		"n/a",
	})
	table.Append([]string{
		"Windows",
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderLibx265), encoders.Has(string(ffmpeg.HEVCEncoderLibx265))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderNVEnc), encoders.Has(string(ffmpeg.HEVCEncoderNVEnc))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderD3D12VA), encoders.Has(string(ffmpeg.HEVCEncoderD3D12VA))),
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderD3D12VA), encoders.Has(string(ffmpeg.HEVCEncoderD3D12VA))),
		"n/a",
	})
	table.Append([]string{
		"MacOS",
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderLibx265), encoders.Has(string(ffmpeg.HEVCEncoderLibx265))),
		"n/a",
		"n/a",
		"n/a",
		strikeIfUnavailable(string(ffmpeg.HEVCEncoderVideoToolbox), encoders.Has(string(ffmpeg.HEVCEncoderVideoToolbox))),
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
	cpuLinux := strikeIfUnavailable(string(ffmpeg.AV1EncoderSVTAV1), encoders.Has(string(ffmpeg.AV1EncoderSVTAV1)))
	table.Append([]string{
		"Linux",
		cpuLinux,
		strikeIfUnavailable(string(ffmpeg.AV1EncoderNVEnc), encoders.Has(string(ffmpeg.AV1EncoderNVEnc))),
		strikeIfUnavailable(string(ffmpeg.AV1EncoderVAAPI), encoders.Has(string(ffmpeg.AV1EncoderVAAPI))),
		strikeIfUnavailable(string(ffmpeg.AV1EncoderVAAPI), encoders.Has(string(ffmpeg.AV1EncoderVAAPI))),
		"n/a",
	})
	table.Append([]string{
		"Windows",
		cpuLinux,
		strikeIfUnavailable(string(ffmpeg.AV1EncoderNVEnc), encoders.Has(string(ffmpeg.AV1EncoderNVEnc))),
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

func strikeIfUnavailable(name string, available bool) string {
	if !available {
		return color.New(color.CrossedOut).Sprint(name)
	}
	return name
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
