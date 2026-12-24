package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/liveprogress/v2"
	"github.com/urfave/cli/v3"
)

var vmafCommand = &cli.Command{
	Name:     "vmaf",
	Aliases:  []string{"v"},
	Category: "Tooling",
	Usage:    "Compute VMAF between a reference and a distorted video",
	Description: "Compare a distorted (encoded) video against its reference (original) using VMAF.\n\n" +
		"This computes the full VMAF report and prints the statistics of fidelity, the score of the\n" +
		"model without its banding feature (CAMBI), including percentiles, mean, harmonic mean, min and\n" +
		"max: the banding the reference already has does not count against the distorted video.\n" +
		"--" + vmafOriginalFlagName + " prints the model's own score instead. The harmonic mean of the other score\n" +
		"follows, then the banding the distorted video adds to the reference, as CAMBI rates it (see\n" +
		"MANUAL.md, Fidelity and banding). A VMAF model without CAMBI (a v0 one) has a single score,\n" +
		"printed alone.\n\n" +
		"MODEL\n" +
		"The VMAF model is selected from the height of the reference (see MANUAL.md, Models):\n" +
		"--" + vmafModelFlagName + " forces one. libvmaf 3.2.0 or newer is required (VMAF v1 models).\n" +
		"Two files declaring the PQ transfer are scored with the HDR model of the reference's height,\n" +
		"which needs an ffmpeg whose libvmaf carries the HDR models (see MANUAL.md, HDR sources): with\n" +
		"another ffmpeg they are refused, an SDR model forced with --" + vmafModelFlagName + " scoring them all the same.\n\n" +
		"COLORS\n" +
		"The distorted video is scored as it is decoded, and the reference is brought to the colors it\n" +
		"declares, with ffmpeg's colorspace filter: its matrix, primaries and transfer where both files\n" +
		"declare them and they differ (primaries and transfers an indication only), its range. An RGB\n" +
		"input is converted to YUV with the matrix the other one declares, else as encode converts an RGB\n" +
		"source: with the matrix of its primaries, or the one --" + rgbMatrixFlagName + " sets. What is converted,\n" +
		"what can not be (HDR against SDR) and what only one file declares are warned about (see MANUAL.md,\n" +
		"What VMAF sees). With an HDR model the colorspace filter is not used: libvmaf converts each file\n" +
		"from the range, primaries, transfer and matrix it declares, what differs being warned about.\n" +
		"Files declaring an HDR transfer (PQ or HLG) scored with an SDR model, as a PQ file against an\n" +
		"SDR one and HLG files are, are scored all the same, with a warning: an SDR model's scores on HDR\n" +
		"pictures are not meaningful (see MANUAL.md, HDR sources).\n\n" +
		"HARDWARE ACCELERATION\n" +
		"Use --" + nvdecFlagName + " (NVIDIA), --" + vaapiDecFlagName + " (Intel/AMD), --" + d3d12DecFlagName + " (Windows),\n" +
		"or --" + videoToolboxDecFlagName + " (macOS) to offload frame decoding to the GPU. This reserves\n" +
		"CPU cycles for the libvmaf computation, which runs on the CPU: the VMAF v1 models have no\n" +
		"CUDA implementation. Each decoder is activated only if the input codec is compatible.",
	Flags: func() (flags []cli.Flag) {
		flags = append(flags, hardwareAccelFlags(hwAccelScopeDecode)...)
		flags = append(flags,
			vmafModelFlag("VMAF"),
			vmafOriginalFlag("VMAF", false),
			rgbMatrixFlag(""),
			&cli.StringFlag{
				Name:             tmpDirFlagName,
				Aliases:          []string{"t"},
				Usage:            "Directory for temporary working files",
				Value:            os.TempDir(),
				OnlyOnce:         true,
				Validator:        validateTmpDir,
				ValidateDefaults: true,
				Category:         "Directories",
			},
		)
		return
	}(),
	Arguments: []cli.Argument{
		&cli.StringArg{
			Name:      "reference",
			UsageText: "<reference file>",
		},
		&cli.StringArg{
			Name:      "distorted",
			UsageText: "<distorted file>",
		},
	},
	Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
		// Check required tools
		if err := checkFFMPEG(ctx); err != nil {
			return ctx, err
		}
		if err := checkFFProbe(ctx); err != nil {
			return ctx, err
		}
		// Check arguments
		if cmd.Args().Len() != 2 {
			return ctx, errors.New("exactly two arguments are required: reference file and distorted file")
		}
		referencePath := cmd.Args().First()
		distortedPath := cmd.Args().Get(1)
		// Validate reference file
		refInfo, err := os.Stat(referencePath)
		if err != nil {
			return ctx, fmt.Errorf("failed to access reference file: %w", err)
		}
		if !refInfo.Mode().IsRegular() {
			return ctx, errors.New("reference file must be a regular file")
		}
		// Validate distorted file
		distInfo, err := os.Stat(distortedPath)
		if err != nil {
			return ctx, fmt.Errorf("failed to access distorted file: %w", err)
		}
		if !distInfo.Mode().IsRegular() {
			return ctx, errors.New("distorted file must be a regular file")
		}
		// Only one decode flag at a time
		if _, err := hwDecodeFlags(cmd); err != nil {
			return ctx, err
		}
		// libvmaf must know the model before anything is decoded
		// (and tell the action whether a forced model is an HDR one)
		return checkLibVMAF(ctx, cmd)
	},
	Action: func(ctx context.Context, cmd *cli.Command) (err error) {
		/*
		 * Prepare
		 */
		referencePath := cmd.StringArg("reference")
		distortedPath := cmd.StringArg("distorted")

		// Start live progress
		if err = liveprogress.Start(); err != nil {
			return fmt.Errorf("failed to start live progress: %w", err)
		}
		defer liveprogress.Stop(false)
		bypass := liveprogress.Bypass()
		liveprogress.AddCustomLine(func() string { return "" }) // separate logs from live status updates

		// create a temporary directory
		var workingDir string
		if workingDir, err = createTempDir(cmd.String(tmpDirFlagName)); err != nil {
			return fmt.Errorf("failed to create temporary working directory in %s: %w",
				shellescape.Quote(cmd.String(tmpDirFlagName)), err,
			)
		}
		defer func() {
			// Nothing is written in the working directory before the VMAF pass, so a run that stops
			// on its files leaves it empty: an empty directory holds nothing to inspect, and saying
			// it is left for inspection sends the user to look at nothing
			if entries, readErr := os.ReadDir(workingDir); readErr == nil && len(entries) == 0 {
				if os.Remove(workingDir) == nil {
					return
				}
			}
			if (err != nil && ctx.Err() != context.Canceled) || cmd.Bool(debugFlagName) {
				fmt.Fprintf(bypass, "Temporary directory left for inspection: %s\n",
					shellescape.Quote(workingDir),
				)
			} else {
				if removeErr := os.RemoveAll(workingDir); removeErr != nil {
					fmt.Fprintf(bypass, "ERROR: Failed to delete temporary working directory %s: %s\n",
						shellescape.Quote(workingDir), removeErr,
					)
				}
			}
		}()
		if cmd.Bool(debugFlagName) {
			fmt.Fprintf(bypass, "DEBUG: Temporary directory created: %s\n", shellescape.Quote(workingDir))
		}

		/*
		 * Execute
		 */
		globalStart := time.Now()
		fmt.Fprintf(bypass, "Computing VMAF of %s against %s\n",
			shellescape.Quote(filepath.Base(distortedPath)),
			shellescape.Quote(filepath.Base(referencePath)),
		)

		// Hardware decoder: the decode flags (validated in Before). Warn when a file can not be
		// decoded by it, the ffmpeg functions fall back by themselves.
		decoderCfg, _ := hwDecodeFlags(cmd)
		if decoderCfg.Enabled() {
			if !decoderCfg.CompatibleWith(ctx, distortedPath).Enabled() {
				fmt.Fprintf(bypass, "WARNING: distorted codec is not decoded with %s (not supported, or not decoded exactly: see MANUAL.md, Hardware decoding), falling back to software decode for distorted file\n", decoderCfg.Name())
			}
			if !decoderCfg.CompatibleWith(ctx, referencePath).Enabled() {
				fmt.Fprintf(bypass, "WARNING: reference codec is not decoded with %s (not supported, or not decoded exactly: see MANUAL.md, Hardware decoding), falling back to software decode for reference file\n", decoderCfg.Name())
			}
		}

		// The family of the model, from what the files declare, read before anything is decoded: a
		// run scoring with an HDR model is set up first, so that what refuses it comes before the frames
		// are counted (see vmafHDRModelRun)
		referenceDeclared, distortedDeclared := declaredVideo(ctx, referencePath, cmd.Bool(debugFlagName)),
			declaredVideo(ctx, distortedPath, cmd.Bool(debugFlagName))
		hdrModel, pq := vmafHDRModelRun(ctx, cmd, referenceDeclared, distortedDeclared)
		var (
			setup  vmafSetup
			colors vmafColors
		)
		if hdrModel {
			if setup, colors, err = setupVMAFHDRModel(ctx, cmd, bypass, referenceDeclared, distortedDeclared, pq); err != nil {
				return err
			}
		}

		// Probe reference file for stream info and frame count (incompatible decoders are ignored)
		fmt.Fprintln(bypass, "Counting the frames of the reference file...")
		start := time.Now()
		videoStream, _, err := liveProbeVideoCF(ctx, referencePath, cmd.Bool(debugFlagName), decoderCfg)
		if err != nil {
			return fmt.Errorf("failed to probe reference file: %w", err)
		}
		referenceNoun := "frames"
		if videoStream.NbReadFrames == 1 {
			referenceNoun = "frame"
		}
		fmt.Fprintf(bypass, "\tCounted %d %s %s in %s\n",
			videoStream.NbReadFrames, videoStream.CodecName, referenceNoun, time.Since(start).Round(time.Second),
		)
		if !videoStream.IsConstantFrameRate() {
			return fmt.Errorf("variable frame rate (VFR) content is not supported: reference frames last from %s to %s while it declares a constant frame rate (%s fps)",
				videoStream.ShortestFrameDuration, videoStream.LongestFrameDuration, videoStream.RFrameRate)
		}
		if !hdrModel {
			// two PQ files scored with an SDR model forced: their banding read with the PQ transfer all
			// the same, the transfer of their pictures
			if setup, err = setupVMAF(ctx, cmd, bypass, resolveVMAFModel(cmd, bypass, videoStream, false), videoStream, false,
				vmafPQ{bandingPQ: pq}); err != nil {
				return err
			}
		}

		// Probe distorted file and validate compatibility
		fmt.Fprintln(bypass, "Counting the frames of the distorted file...")
		start = time.Now()
		distVideoStream, _, err := liveProbeVideoCF(ctx, distortedPath, cmd.Bool(debugFlagName), decoderCfg)
		if err != nil {
			return fmt.Errorf("failed to probe distorted file: %w", err)
		}
		distortedNoun := "frames"
		if distVideoStream.NbReadFrames == 1 {
			distortedNoun = "frame"
		}
		fmt.Fprintf(bypass, "\tCounted %d %s %s in %s\n",
			distVideoStream.NbReadFrames, distVideoStream.CodecName, distortedNoun, time.Since(start).Round(time.Second),
		)
		if !distVideoStream.IsConstantFrameRate() {
			return fmt.Errorf("variable frame rate (VFR) content is not supported: distorted frames last from %s to %s while it declares a constant frame rate (%s fps)",
				distVideoStream.ShortestFrameDuration, distVideoStream.LongestFrameDuration, distVideoStream.RFrameRate)
		}

		// Validate frame counts match
		refFrames := videoStream.NbReadFrames
		distFrames := distVideoStream.NbReadFrames
		if refFrames != 0 && distFrames != 0 && refFrames != distFrames {
			refNoun, distNoun := "frames", "frames"
			if refFrames == 1 {
				refNoun = "frame"
			}
			if distFrames == 1 {
				distNoun = "frame"
			}
			return fmt.Errorf("frame count mismatch: reference has %d %s, distorted has %d %s", refFrames, refNoun, distFrames, distNoun)
		}

		// Validate frame rates match (the reference's -r is forced on both inputs). They are
		// compared up to Matroska's rounding: sptenc's output of a 59.94 fps source that is not
		// Matroska declares 19001/317 where the source declares 60000/1001, the same rate (see
		// core.SameFrameRate), and refusing it made its own output impossible to check.
		sameRate, err := core.SameFrameRate(videoStream.RFrameRate, distVideoStream.RFrameRate)
		if err != nil {
			return fmt.Errorf("failed to compare the frame rates: %w", err)
		}
		if !sameRate {
			return fmt.Errorf("frame rate mismatch: reference is %s fps, distorted is %s fps", videoStream.RFrameRate, distVideoStream.RFrameRate)
		}

		totalFrames := refFrames
		if totalFrames == 0 {
			totalFrames = distFrames
		}

		// RGB inputs are converted to YUV as encode converts an RGB source, and what differs in the
		// colors both declare is said
		if !hdrModel {
			if colors, err = planVMAFColors(cmd, bypass, videoStream, distVideoStream, setup.model, false,
				setup.reportBanding && !setup.bandingPQ); err != nil {
				return err
			}
		}
		for _, line := range colors.lines {
			fmt.Fprintln(bypass, line)
		}
		for _, warning := range colors.warnings {
			fmt.Fprintf(bypass, "WARNING: %s\n", warning)
		}

		// Compute VMAF with progress
		fmt.Fprintln(bypass, "Computing VMAF...")
		start = time.Now()
		report, err := liveVMAF(ctx, ffmpeg.VMAFComputeConfig{
			ReferencePath:        referencePath,
			ReferenceRGBToYUV:    colors.referenceRGBToYUV,
			ReferenceColorFilter: colors.referenceColorFilter,
			DistortedPath:        distortedPath,
			DistortedRGBToYUV:    colors.distortedRGBToYUV,
			InputFrameRate:       videoStream.RFrameRate,
			NbFrames:             totalFrames,
			ReportPath:           filepath.Join(workingDir, "vmaf.json"),
			Model:                setup.model,
			ModelCAMBI:           setup.modelCAMBI,
			Measures:             setup.finalMeasures(),
			HDRModel:             setup.hdr,
			BandingPQ:            setup.bandingPQ,
			Relabel:              colors.referenceRelabel,
			DistortedRelabel:     colors.distortedRelabel,
			HWDecoderConfig:      decoderCfg,
		}, totalFrames, cmd.Bool(debugFlagName))
		if err != nil {
			return fmt.Errorf("failed to compute VMAF: %w", err)
		}

		summary, err := report.Summary(setup.score, setup.modelCAMBI)
		if err != nil {
			return fmt.Errorf("failed to read the VMAF report: %w", err)
		}
		fmt.Fprintf(bypass, "\tVMAF computed in %s:\n\n%s\n",
			time.Since(start).Round(time.Second),
			summary,
		)
		fmt.Fprintf(bypass, "Complete VMAF computation took %s\n", time.Since(globalStart).Round(time.Second))
		return nil
	},
}

// declaredVideo returns the video stream of a file as ffprobe reads it, without decoding it (the
// stream the frames of the file are counted on, see liveProbeVideoCF), nil when it can not be read:
// the count of its frames then fails as it did before this was read.
func declaredVideo(ctx context.Context, path string, debug bool) *ffmpeg.FFProbeBinaryStream {
	stats, err := getStreamsInfos(ctx, path, debug)
	if err != nil {
		return nil
	}
	return stats.VideoTrackSkippingCovers()
}

// vmafHDRModelRun tells whether the vmaf command scores with an HDR model, from what the files
// declare (nil: not read): the model forced with the model flag when sptenc knows it to be one or
// checkLibVMAF classified it so (see vmafModelIsHDR), the HDR model of the reference's height when
// no model is forced and both files declare the PQ transfer (pq). A file whose video can not be read
// makes no HDR run: the count of its frames refuses it first.
//
// # WHY BOTH FILES
//
// An HDR model scores PQ pictures, converting each file from the colors it declares (see
// ffmpeg.VMAFColors). A PQ file against an SDR one, or HLG files, which the HDR models refuse, are
// scored with an SDR model as before, with the warning of HDR pictures (see hdrWarning): vmaf gates
// nothing, and comparing two files is what it is asked. A model forced on the other family is
// warned of, not refused, for the same reason (see planVMAFColors).
func vmafHDRModelRun(ctx context.Context, cmd *cli.Command, reference, distorted *ffmpeg.FFProbeBinaryStream) (hdrModel, pq bool) {
	if reference == nil || distorted == nil {
		return false, false
	}
	pq = reference.ColorTransfer == "smpte2084" && distorted.ColorTransfer == "smpte2084"
	if forced := cmd.String(vmafModelFlagName); forced != "" {
		return vmafModelIsHDR(ctx, ffmpeg.VMAFModel(forced)), pq
	}
	return pq, pq
}

// setupVMAFHDRModel sets up a vmaf run scoring with an HDR model (see vmafHDRModelRun), before any
// frame is counted: the model, the colors each file is relabelled with (see planVMAFColors), then
// the model probed on pictures declaring the reference's colors (see setupVMAF) and on pictures
// declaring the distorted video's (see probeDistortedColors). An ffmpeg whose libvmaf has no HDR
// model is refused with what the HDR models need and, when the model was not forced, the way out of
// forcing an SDR one, which the run then warns does not score HDR pictures meaningfully.
func setupVMAFHDRModel(ctx context.Context, cmd *cli.Command, out io.Writer, reference, distorted *ffmpeg.FFProbeBinaryStream,
	pq bool) (setup vmafSetup, colors vmafColors, err error) {
	model := resolveVMAFModel(cmd, out, reference, pq)
	if colors, err = planVMAFColors(cmd, out, reference, distorted, model, true, false); err != nil {
		return
	}
	if setup, err = setupVMAF(ctx, cmd, out, model, reference, false, vmafPQ{bandingPQ: pq, colors: colors.referenceTags}); err != nil {
		if errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) && cmd.String(vmafModelFlagName) == "" {
			sdr := ffmpeg.SelectVMAFModel(reference.Height, false)
			err = fmt.Errorf("%w\nThe files can be scored with an SDR model all the same, whose scores on HDR pictures are not meaningful: --%s %s",
				err, vmafModelFlagName, sdr)
		}
		return
	}
	err = probeDistortedColors(ctx, cmd, setup, colors, reference)
	return
}

// probeDistortedColors probes the HDR model of a vmaf run on pictures declaring the colors of the
// distorted video when they are not the reference's, which setupVMAF probed: libvmaf does not take
// every value (the smpte431 primaries, the HLG transfer: see ffmpeg.VMAFHDRModelError), and a value
// only the distorted video declares would otherwise fail the run once both files are decoded.
func probeDistortedColors(ctx context.Context, cmd *cli.Command, setup vmafSetup, colors vmafColors, reference *ffmpeg.FFProbeBinaryStream) error {
	limited := func(tags ffmpeg.VMAFColors) ffmpeg.VMAFColors {
		if tags.Range == "" {
			tags.Range = "tv"
		}
		return tags
	}
	if limited(colors.distortedTags) == limited(colors.referenceTags) {
		return nil
	}
	if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
		Model:      setup.model,
		ModelCAMBI: setup.modelCAMBI,
		Measures:   setup.scoreMeasures(false),
		Width:      reference.Width,
		Height:     reference.Height,
		HDRModel:   true,
		Colors:     colors.distortedTags,
		ReportDir:  cmd.String(tmpDirFlagName),
	}); err != nil {
		return fmt.Errorf("the VMAF model %s can not score the distorted video: %w", setup.model, ffmpeg.VMAFHDRModelError(colors.distortedTags, err))
	}
	return nil
}
