package main

import (
	"bytes"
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
		"Two files declaring the PQ transfer, or one declaring it and the other no transfer, are scored\n" +
		"with the HDR model of the reference's height. The HDR models need an ffmpeg built from its\n" +
		"master, with a libvmaf carrying them (see MANUAL.md, HDR sources): with another ffmpeg such files\n" +
		"are refused, an SDR model forced with --" + vmafModelFlagName + " scoring them all the same.\n\n" +
		"COLORS\n" +
		"The distorted video is scored as it is decoded, and the reference is brought to the colors it\n" +
		"declares, with ffmpeg's colorspace filter: its matrix, primaries and transfer where both files\n" +
		"declare them and they differ (primaries and transfers an indication only), its range. An RGB\n" +
		"input is converted to YUV with the matrix the other one declares, else as encode converts an RGB\n" +
		"source: with the matrix of its primaries, or the one --" + rgbMatrixFlagName + " sets. What is converted,\n" +
		"what can not be (HDR against SDR) and what only one file declares are warned about (see MANUAL.md,\n" +
		"What VMAF sees, and what it does not). With an HDR model the colorspace filter is not used:\n" +
		"libvmaf converts each file from the range, primaries, transfer and matrix it declares, what\n" +
		"differs being warned about.\n" +
		"The chroma locations are not converted: both files are compared as they are decoded, a warning\n" +
		"saying when they declare different ones.\n" +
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
		requestedDecoder, err := hwDecodeFlags(cmd)
		if err != nil {
			return ctx, err
		}
		if err = checkD3D12VAGPUIndex(ctx, cmd, requestedDecoder); err != nil {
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
				fmt.Fprintf(bypass, "WARNING: the distorted video is not decoded with %s (not supported, or not decoded exactly: see MANUAL.md, Hardware decoding), falling back to software decode for distorted file\n", decoderCfg.Name())
			}
			if !decoderCfg.CompatibleWith(ctx, referencePath).Enabled() {
				fmt.Fprintf(bypass, "WARNING: the reference video is not decoded with %s (not supported, or not decoded exactly: see MANUAL.md, Hardware decoding), falling back to software decode for reference file\n", decoderCfg.Name())
			}
		}

		// The family of the model, from what the files declare, read before anything is decoded: a
		// run scoring with an HDR model is set up first, so that what refuses it comes before the frames
		// are counted (see vmafHDRModelRun). The probes are those the counts of the frames make, run
		// once (see probedVMAFFile).
		reference, err := probeVMAFFile(ctx, referencePath, cmd.Bool(debugFlagName))
		if err != nil {
			return err
		}
		var distorted *probedVMAFFile
		if vmafReadsDistortedFirst(ctx, cmd, reference.video()) {
			if distorted, err = probeVMAFFile(ctx, distortedPath, cmd.Bool(debugFlagName)); err != nil {
				return err
			}
		}
		hdrModel, pq := vmafHDRModelRun(ctx, cmd, reference.video(), distorted.video())
		var (
			setup  vmafSetup
			colors vmafColors
		)
		if hdrModel {
			reference.say(bypass)
			distorted.say(bypass)
			var gray grayRanges
			if gray, err = readGrayRanges(ctx, referencePath, reference.video(), distortedPath, distorted.video(), cmd.Bool(debugFlagName)); err != nil {
				return err
			}
			if setup, colors, err = setupVMAFHDRModel(ctx, cmd, bypass, reference.video(), distorted.video(), pq, gray); err != nil {
				return err
			}
		}

		// Probe reference file for stream info and frame count (incompatible decoders are ignored)
		fmt.Fprintln(bypass, "Counting the frames of the reference file...")
		start := time.Now()
		videoStream, _, err := reference.count(ctx, bypass, cmd.Bool(debugFlagName), decoderCfg)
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
		var distVideoStream *ffmpeg.FFProbeBinaryStream
		if distorted != nil {
			distVideoStream, _, err = distorted.count(ctx, bypass, cmd.Bool(debugFlagName), decoderCfg)
		} else {
			distVideoStream, _, err = liveProbeVideoCF(ctx, distortedPath, cmd.Bool(debugFlagName), decoderCfg)
		}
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
			var gray grayRanges
			if gray, err = readGrayRanges(ctx, referencePath, videoStream, distortedPath, distVideoStream, cmd.Bool(debugFlagName)); err != nil {
				return err
			}
			if colors, err = planVMAFColors(cmd, bypass, videoStream, distVideoStream, setup.model, false,
				setup.reportBanding && !setup.bandingPQ, gray); err != nil {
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
			ReferencePath:           referencePath,
			ReferenceRGBToYUV:       colors.referenceRGBToYUV,
			ReferenceGrayRange:      colors.gray.reference,
			ReferenceColorFilter:    colors.referenceColorFilter,
			DistortedPath:           distortedPath,
			DistortedRGBToYUV:       colors.distortedRGBToYUV,
			DistortedGrayRange:      colors.gray.distorted,
			SubsampleChromaLocation: colors.subsampleChromaLocation,
			InputFrameRate:          videoStream.RFrameRate,
			NbFrames:                totalFrames,
			ReportPath:              filepath.Join(workingDir, "vmaf.json"),
			Model:                   setup.model,
			ModelCAMBI:              setup.modelCAMBI,
			Measures:                setup.finalMeasures(),
			HDRModel:                setup.hdr,
			BandingPQ:               setup.bandingPQ,
			Relabel:                 colors.referenceRelabel,
			DistortedRelabel:        colors.distortedRelabel,
			HWDecoderConfig:         decoderCfg,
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

// probedVMAFFile is a file of the vmaf command as ffprobe read it before anything is decoded (see
// probeVMAFFile), kept for the count of its frames.
//
// # WHY THE COUNT TAKES THE PROBE
//
// Whether the run scores with an HDR model is read from what the files declare before their frames
// are counted (see vmafHDRModelRun), and the count of the frames probes its file first (see
// liveProbeVideoCF): probed apart, an SDR run, which is most of them, ran ffprobe twice on each
// file, its command line printed twice with debug. The count takes the probe instead, and what the
// probe printed is printed where the count printed it, after the line announcing the count: an SDR
// run runs and prints what it did before the transfers were read. A run scoring with an HDR model
// prints it when it decides so, before its set-up, which comes before the counts.
type probedVMAFFile struct {
	path  string
	stats ffmpeg.FFProbeStats
	err   error        // the probe's failure, returned by the count of the frames, where it was
	said  bytes.Buffer // what the probe printed (see probeStreamsTo), not printed yet
}

// probeVMAFFile probes a file of the vmaf command (see probedVMAFFile). A failure of the probe is
// kept for the count of its frames, which returned it before the files were probed first, but for a
// cancellation, returned: the run stops there, printing nothing more and starting nothing more.
func probeVMAFFile(ctx context.Context, path string, debug bool) (*probedVMAFFile, error) {
	probed := &probedVMAFFile{path: path}
	probed.stats, probed.err = probeStreamsTo(ctx, &probed.said, path, false, debug)
	if countCancelled(ctx, probed.err) {
		return nil, probed.err
	}
	return probed, nil
}

// video returns the video stream of the file (the stream its frames are counted on, see
// liveProbeVideoCF), nil when it was not probed or can not be read: the count of its frames then
// fails as it did before this was read.
func (probed *probedVMAFFile) video() *ffmpeg.FFProbeBinaryStream {
	if probed == nil || probed.err != nil {
		return nil
	}
	return probed.stats.VideoTrackSkippingCovers()
}

// say prints what the probe printed and was not yet printed.
func (probed *probedVMAFFile) say(out io.Writer) {
	if probed != nil {
		_, _ = probed.said.WriteTo(out)
	}
}

// count counts the frames of the file (see liveProbeVideoCF) on its probe, run once: what the probe
// printed first, then its failure or the count.
func (probed *probedVMAFFile) count(ctx context.Context, out io.Writer, debug bool, dec ffmpeg.HWDecoderConfig) (
	*ffmpeg.FFProbeBinaryStream, time.Duration, error) {
	probed.say(out)
	if probed.err != nil {
		return nil, 0, probed.err
	}
	return liveCountProbedVideo(ctx, probed.path, probed.stats, debug, dec, false)
}

// vmafReadsDistortedFirst tells whether the vmaf command reads what the distorted video declares
// before the frames are counted, given what the reference declares (nil: not read): when the run
// may score with an HDR model or read the banding with the PQ transfer (see vmafHDRModelRun), which
// takes the distorted video's transfer, that is when an HDR model is forced, or the reference
// declares the PQ transfer or none. Otherwise the distorted video is probed when its frames are
// counted: a run failing on the reference does not probe it.
func vmafReadsDistortedFirst(ctx context.Context, cmd *cli.Command, reference *ffmpeg.FFProbeBinaryStream) bool {
	if reference == nil {
		return false
	}
	if forced := cmd.String(vmafModelFlagName); forced != "" && vmafModelIsHDR(ctx, ffmpeg.VMAFModel(forced)) {
		return true
	}
	transfer := declaredColors(reference).Transfer
	return transfer == "smpte2084" || transfer == ""
}

// vmafHDRModelRun tells whether the vmaf command scores with an HDR model, from what the files
// declare (nil: not read): the model forced with the model flag when sptenc knows it to be one or
// checkLibVMAF classified it so (see vmafModelIsHDR), the HDR model of the reference's height when
// no model is forced and both files are PQ ones (pq): both declare the PQ transfer, or one declares
// it and the other none. A file whose video can not be read makes no HDR run: the count of its frames
// refuses it first.
//
// # WHY BOTH FILES
//
// An HDR model scores PQ pictures, converting each file from the colors it declares (see
// ffmpeg.VMAFColors). A PQ file against an SDR one, or HLG files, which the HDR models refuse, are
// scored with an SDR model, with the warning of HDR pictures (see hdrWarning): vmaf gates nothing,
// and comparing two files is what it is asked. A model forced on the other family is warned of, not
// refused, for the same reason (see planVMAFColors).
//
// # WHY A TRANSFER ONE FILE DOES NOT DECLARE IS THE OTHER'S
//
// A run with an HDR model relabels a file declaring no primaries, transfer or matrix with the other
// file's, and says so (see forHDRModel), as a run with an SDR model compares such a file as if it
// declared the same (see planVMAFColors). Requiring both files to declare the PQ transfer made a PQ
// reference against a distorted video declaring none the one case outside that rule: scored with an
// SDR model, warned of as HDR pictures, and told it was compared "as if it declared the same",
// which declaring the same would have scored with the HDR model. It is the other file's either way,
// the reference's as much as the distorted video's.
func vmafHDRModelRun(ctx context.Context, cmd *cli.Command, reference, distorted *ffmpeg.FFProbeBinaryStream) (hdrModel, pq bool) {
	if reference == nil || distorted == nil {
		return false, false
	}
	pq = pqFiles(declaredColors(reference).Transfer, declaredColors(distorted).Transfer)
	if forced := cmd.String(vmafModelFlagName); forced != "" {
		return vmafModelIsHDR(ctx, ffmpeg.VMAFModel(forced)), pq
	}
	return pq, pq
}

// pqFiles tells whether two files declaring the transfers given (empty: none, see declaredColors)
// are scored as PQ ones by the vmaf command: one declares the PQ transfer, and the other declares it
// too or declares none, which a run with an HDR model takes from the first (see vmafHDRModelRun).
func pqFiles(referenceTransfer, distortedTransfer string) bool {
	pqOrNone := func(transfer string) bool { return transfer == "smpte2084" || transfer == "" }
	return (referenceTransfer == "smpte2084" || distortedTransfer == "smpte2084") && pqOrNone(referenceTransfer) && pqOrNone(distortedTransfer)
}

// setupVMAFHDRModel sets up a vmaf run scoring with an HDR model (see vmafHDRModelRun), before any
// frame is counted: the model, the colors each file is relabelled with (see planVMAFColors), then
// the model probed on pictures declaring the reference's colors (see setupVMAF) and on pictures
// declaring the distorted video's (see probeDistortedColors). An ffmpeg that can not run the HDR
// models (none in its libvmaf, no zimg, or a filter that does not pass the frames' colours, as 9.1's)
// is refused with what they need and the way out of forcing an SDR one, which the run then warns
// does not score HDR pictures meaningfully; so is a reference whose colours libvmaf does not take.
// Once the probe has told whether the run measures the banding, a run whose files are not both PQ
// ones says that the banding is not meaningful either (see vmafColors.sayBandingNotPQ).
//
// # WHY THE WAY OUT IS NOT KEPT FROM A FORCED MODEL
//
// Only a model the libvmaf of ffmpeg knows reaches this: a forced model it does not know, HDR or
// not, is refused before the command's action, with what the HDR models need for an HDR one (see
// checkLibVMAF), and the model of a run whose model is not forced is chosen here. A condition keeping
// the way out from a forced model guarded a case no run reaches, and no test could hold it.
func setupVMAFHDRModel(ctx context.Context, cmd *cli.Command, out io.Writer, reference, distorted *ffmpeg.FFProbeBinaryStream,
	pq bool, gray grayRanges) (setup vmafSetup, colors vmafColors, err error) {
	model := resolveVMAFModel(cmd, out, reference, pq)
	if colors, err = planVMAFColors(cmd, out, reference, distorted, model, true, false, gray); err != nil {
		return
	}
	if setup, err = setupVMAF(ctx, cmd, out, model, reference, false, vmafPQ{bandingPQ: pq, colors: colors.referenceTags}); err != nil {
		if errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) || errors.Is(err, ffmpeg.ErrVMAFWithoutZimg) || errors.Is(err, ffmpeg.ErrVMAFColorimetry) {
			sdr := ffmpeg.SelectVMAFModel(reference.Height, false)
			err = fmt.Errorf("%w\nThe files can be scored with an SDR model all the same, whose scores on HDR pictures are not meaningful: --%s %s",
				err, vmafModelFlagName, sdr)
		}
		return
	}
	if setup.reportBanding && !setup.bandingPQ {
		colors.sayBandingNotPQ()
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
	width, height := reference.DecodedSize()
	if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{
		Model:      setup.model,
		ModelCAMBI: setup.modelCAMBI,
		Measures:   setup.scoreMeasures(false),
		Width:      width,
		Height:     height,
		HDRModel:   true,
		Colors:     colors.distortedTags,
		ReportDir:  cmd.String(tmpDirFlagName),
	}); err != nil {
		return fmt.Errorf("the VMAF model %s can not score the distorted video: %w", setup.model,
			ffmpeg.VMAFHDRFileError("the distorted video", colors.distortedTags, err))
	}
	return nil
}
