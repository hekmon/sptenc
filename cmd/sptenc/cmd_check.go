package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/hekmon/sptenc/dovitool"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/hdr10plustool"
	"github.com/hekmon/sptenc/mkvtoolnix"

	"github.com/olekukonko/tablewriter"
	"github.com/olekukonko/tablewriter/renderer"
	"github.com/olekukonko/tablewriter/tw"
	"github.com/urfave/cli/v3"
)

var checkCommand = &cli.Command{
	Name:    "check",
	Aliases: []string{"k"},
	Usage:   "Check that third-party tools are present and usable",
	Description: "Check that required external tools are available and functional:\n" +
		"  * ffmpeg (with at least one encoder and libvmaf 3.2.0 or newer: the VMAF v1 models\n" +
		"    are loaded for real, on two frames ffmpeg generates by itself; the HDR models, which\n" +
		"    PQ sources need, are listed after them and leave the status to the others; an asterisk\n" +
		"    marks the encoders taking PQ sources)\n" +
		"  * ffprobe\n" +
		"  * mkvpropedit\n" +
		"  * optional, for keeping the Dolby Vision and the HDR10+ of a source: dovi_tool for the first,\n" +
		"    hdr10plus_tool for the second, mkvmerge and mkvextract for both (listed after the others,\n" +
		"    they leave the status to them)",
	Action: func(ctx context.Context, cmd *cli.Command) (err error) {
		fmt.Println()
		fmt.Println("Third-Party Tools Check")
		fmt.Println()
		fmt.Println()
		var (
			ffprobeOK     bool
			ffmpegOK      bool
			mkvpropeditOK bool
			hasLibvmaf    bool
			hasVMAFModels bool
			hasHDRModels  bool
			hasAnyHEVC    bool
			hasAnyAV1     bool
			encoders      ffmpeg.EncodersInfo
		)
		// Check ffprobe
		ffprobeVersion, ffprobeErr := ffmpeg.GetFFProbeVersion(ctx)
		if ffprobeErr == nil {
			ffprobeOK = true
		}
		ffprobeRows := buildTableRows(ffprobeVersion.Version, withCurrentDirectoryHint(ffprobeErr, "ffprobe", ffprobePathFlagName), nil)
		// Check mkvpropedit
		mkvpropeditVersion, mkvpropeditErr := mkvtoolnix.GetMKVPropEditVersion(ctx)
		if mkvpropeditErr == nil {
			mkvpropeditOK = true
		}
		mkvpropeditRows := buildTableRows(mkvpropeditVersion, withCurrentDirectoryHint(mkvpropeditErr, "mkvpropedit", mkvpropeditPathFlagName), nil)
		// Check ffmpeg
		ffmpegVersion, ffmpegErr := ffmpeg.GetFFMPEGVersion(ctx)
		var (
			ffmpegDetails [][2]string
			hdrReasons    []string
		)
		if ffmpegErr == nil {
			// Check filters first (core of the program)
			filters, filtErr := ffmpeg.GetFilters(ctx)
			if filtErr != nil {
				ffmpegErr = fmt.Errorf("failed to list filters: %w", filtErr)
			} else {
				hasLibvmaf = filters.HasLibVMAF()
				ffmpegDetails = append(ffmpegDetails, [2]string{"libvmaf", boolToEmoji(hasLibvmaf)})
			}
			// Check the VMAF models: libvmaf must be recent enough to know them
			if hasLibvmaf {
				hasVMAFModels = true
				for _, model := range ffmpeg.VMAFModels {
					libvmafVersion, probeErr := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
						Model:     model,
						Measures:  ffmpeg.VMAFMeasures{Original: true},
						ReportDir: os.TempDir(),
					})
					if probeErr != nil {
						hasVMAFModels = false
						reason := probeErr.Error()
						if errors.Is(probeErr, ffmpeg.ErrVMAFModelUnavailable) {
							reason = ffmpeg.ErrVMAFModelUnavailable.Error()
						}
						ffmpegDetails = append(ffmpegDetails, [2]string{model.String(), boolToEmoji(false) + " " + reason})
					} else {
						ffmpegDetails = append(ffmpegDetails, [2]string{model.String(), boolToEmoji(true) + " (libvmaf " + libvmafVersion + ")"})
					}
				}
				// The HDR models, which only PQ sources need: their status is not the command's
				hdrRows, reasons, available := checkHDRModels(ctx)
				ffmpegDetails = append(ffmpegDetails, hdrRows...)
				hdrReasons, hasHDRModels = reasons, available
			}
			// Check encoders
			var encErr error
			encoders, encErr = ffmpeg.GetEncoders(ctx)
			if encErr != nil {
				ffmpegErr = fmt.Errorf("failed to list encoders: %w", encErr)
			} else {
				// HEVC
				for _, e := range encodersHEVC {
					has := encoders.Has(e)
					ffmpegDetails = append(ffmpegDetails, [2]string{e, boolToEmoji(has)})
					if has {
						hasAnyHEVC = true
					}
				}
				// AV1
				for _, e := range encodersAV1 {
					has := encoders.Has(e)
					ffmpegDetails = append(ffmpegDetails, [2]string{e, boolToEmoji(has)})
					if has {
						hasAnyAV1 = true
					}
				}
			}
		}
		if ffmpegErr == nil {
			ffmpegOK = true
		}
		ffmpegRows := buildTableRows(ffmpegVersion.Version, withCurrentDirectoryHint(ffmpegErr, "ffmpeg", ffmpegPathFlagName), ffmpegDetails)
		dynamicMetadataRows := checkDynamicMetadataTools(ctx)
		// Compute common label width across all tables
		maxLabelWidth := maxLabelLen(ffprobeRows, mkvpropeditRows, ffmpegRows, dynamicMetadataRows)
		renderCheckTable("🔍  ffprobe", ffprobeRows, maxLabelWidth)
		renderCheckTable("🎬  ffmpeg", ffmpegRows, maxLabelWidth)
		if len(hdrReasons) > 0 {
			for _, reason := range hdrReasons {
				fmt.Println(reason)
			}
			fmt.Println()
		}
		renderCheckTable("📦  mkvpropedit", mkvpropeditRows, maxLabelWidth)
		renderCheckTable("🌈  Dynamic HDR metadata (optional)", dynamicMetadataRows, maxLabelWidth)
		// Print encoder availability tables
		if ffmpegOK {
			fmt.Println()
			fmt.Println("🎛️  Encoders Availability")
			fmt.Println()
			fmt.Println(renderHEVCEncodersAvailability(encoders))
			fmt.Println(renderAV1EncodersAvailability(encoders))
			fmt.Print(hdrEncodersLegend(hasHDRModels))
		}
		// Determine status
		status, statusEmoji := computeStatus(ffprobeOK, ffmpegOK, mkvpropeditOK, hasLibvmaf && hasVMAFModels, hasAnyHEVC || hasAnyAV1)
		fmt.Printf("\n  Status: %s %s\n\n", statusEmoji, status)
		if status == "not ok" {
			return fmt.Errorf("one or more required tools are missing or misconfigured")
		}
		return nil
	},
}

// checkHDRModels returns the rows of check for the HDR models sptenc selects (see
// ffmpeg.VMAFHDRModels), each probed for real on two frames declaring the colours of HDR10 (see
// ffmpeg.VMAFHDRProbeColors): available, with the version of libvmaf, or not, and then the reasons,
// printed under the table, one line per reason naming the models it holds for (see
// ffmpeg.VMAFHDRModelError). available tells that at least one of them runs.
//
// # WHY THEY DO NOT DECIDE THE STATUS
//
// Only PQ sources need them, and no release of ffmpeg runs them (an ffmpeg built from its master from
// commit 58584087 (2026-10-27) on does, its libvmaf carrying them): an ffmpeg without them encodes SDR
// sources as it did, which is what the status says. encode and vmaf refuse a PQ source on such an
// ffmpeg before any long step, saying what is needed.
//
// # WHY THE REASON IS UNDER THE TABLE, NOT IN ITS ROW
//
// A reason says what the HDR models need, a sentence of some 250 characters, and the table pads every
// row of its column to its widest cell, its cells not wrapping: in the row, every line of the ffmpeg
// table, the encoders' and the SDR models' included, was padded to that width on an ffmpeg without
// them (9.0.2), wrapping into several lines each in a terminal narrower than that. Under the table
// the sentence wraps as text, and is said once for both models when it is the same.
func checkHDRModels(ctx context.Context) (rows [][2]string, reasons []string, available bool) {
	var (
		order  []string
		models = make(map[string][]string)
	)
	for _, model := range ffmpeg.VMAFHDRModels {
		libvmafVersion, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
			Model:     model,
			Measures:  ffmpeg.VMAFMeasures{Original: true},
			HDRModel:  true,
			Colors:    ffmpeg.VMAFHDRProbeColors,
			ReportDir: os.TempDir(),
		})
		if err != nil {
			rows = append(rows, [2]string{model.String(), boolToEmoji(false) + " (see below)"})
			reason := ffmpeg.VMAFHDRModelError(ffmpeg.VMAFHDRProbeColors, err).Error()
			if _, seen := models[reason]; !seen {
				order = append(order, reason)
			}
			models[reason] = append(models[reason], model.String())
			continue
		}
		available = true
		rows = append(rows, [2]string{model.String(), boolToEmoji(true) + " (libvmaf " + libvmafVersion + ")"})
	}
	for _, reason := range order {
		reasons = append(reasons, fmt.Sprintf("  %s not available: %s", strings.Join(models[reason], " and "), reason))
	}
	return
}

// checkDynamicMetadataTools returns the rows of check for the programs encode runs to keep the
// dynamic metadata of a source (see planDynamicMetadata): dovi_tool, at least
// dovitool.MinimumVersion, for its Dolby Vision, hdr10plus_tool, at least
// hdr10plustool.MinimumVersion, for its HDR10+, and the mkvmerge and mkvextract of MKVToolNix, which
// both need, looked for beside mkvpropedit (see mkvtoolnix.MKVMerge). The label of each says what it is for.
//
// # WHY THEY DO NOT DECIDE THE STATUS
//
// Without them encode drops the Dolby Vision or the HDR10+ of a source, as it always did, with a
// warning naming what is missing and the tag sptenc_hdr_dynamic_metadata_dropped, and encodes the
// rest: nothing else needs them.
func checkDynamicMetadataTools(ctx context.Context) (rows [][2]string) {
	// an error's first line alone, the command line and the program's output after it left out of a
	// table, but for the hint of an executable found in the current directory, its last line
	row := func(name, version string, err error) [2]string {
		if err != nil {
			said := firstLine(err)
			if errors.Is(err, exec.ErrDot) {
				lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
				if last := lines[len(lines)-1]; last != said {
					said += " " + last
				}
			}
			return [2]string{name, boolToEmoji(false) + " " + said}
		}
		return [2]string{name, boolToEmoji(true) + " " + version}
	}
	doviVersion, doviErr := dovitool.Version(ctx)
	rows = append(rows, row("dovi_tool (Dolby Vision)", doviVersion, withCurrentDirectoryHint(doviErr, "dovi_tool", doviToolPathFlagName)))
	hdr10PlusVersion, hdr10PlusErr := hdr10plustool.Version(ctx)
	rows = append(rows, row("hdr10plus_tool (HDR10+)", hdr10PlusVersion, withCurrentDirectoryHint(hdr10PlusErr, "hdr10plus_tool", hdr10PlusToolPathFlagName)))
	mergeVersion, mergeErr := mkvtoolnix.GetMKVMergeVersion(ctx)
	rows = append(rows, row("mkvmerge (both)", mergeVersion, mergeErr))
	extractVersion, extractErr := mkvtoolnix.GetMKVExtractVersion(ctx)
	rows = append(rows, row("mkvextract (both)", extractVersion, extractErr))
	return
}

func computeStatus(ffprobeOK, ffmpegOK, mkvpropeditOK, hasLibvmaf, hasAnyEncoder bool) (status, emoji string) {
	if !ffprobeOK || !ffmpegOK || !mkvpropeditOK || !hasLibvmaf || !hasAnyEncoder {
		return "not ok", "❌"
	}
	return "ok", "✅"
}

func buildTableRows(version string, checkErr error, details [][2]string) [][2]string {
	var rows [][2]string
	if checkErr != nil {
		rows = append(rows, [2]string{"Present", "❌"})
		rows = append(rows, [2]string{"Error", checkErr.Error()})
		return rows
	}
	rows = append(rows, [2]string{"Present", "✅"})
	if version != "" {
		rows = append(rows, [2]string{"Version", version})
	}
	rows = append(rows, details...)
	return rows
}

func maxLabelLen(tables ...[][2]string) int {
	max := 0
	for _, table := range tables {
		for _, row := range table {
			if l := len(row[0]); l > max {
				max = l
			}
		}
	}
	return max
}

func renderCheckTable(name string, rows [][2]string, labelWidth int) {
	var buf strings.Builder
	t := tablewriter.NewTable(&buf,
		tablewriter.WithRenderer(renderer.NewBlueprint(tw.Rendition{
			Borders: tw.BorderNone,
			Settings: tw.Settings{
				Separators: tw.Separators{
					BetweenRows:    tw.Off,
					BetweenColumns: tw.On,
				},
			},
		})),
		tablewriter.WithConfig(tablewriter.Config{
			Row: tw.CellConfig{
				Alignment: tw.CellAlignment{PerColumn: []tw.Align{tw.AlignLeft, tw.AlignLeft}},
				Formatting: tw.CellFormatting{
					AutoWrap: tw.WrapNone,
				},
			},
		}),
	)
	for _, row := range rows {
		t.Append([]string{fmt.Sprintf("%*s", labelWidth, row[0]), row[1]})
	}
	t.Render()
	fmt.Printf("%s\n%s\n", name, buf.String())
}

func boolToEmoji(v bool) string {
	if v {
		return "✅"
	}
	return "❌"
}
