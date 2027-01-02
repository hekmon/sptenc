package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/metadata"
	"github.com/hekmon/sptenc/pipeline"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/cunits/v3"
	"github.com/hekmon/liveprogress/v2"
	"github.com/urfave/cli/v3"
)

// Flag names for encode-specific flags and shared helpers defined in this file.
const (
	encoderFlagName      = "encoder"
	cacheProfileFlagName = "cache-profile"
	originalFileFlagName = "original-file"
	// skipOriginalFrameCheckFlagName turns off the comparison of the frames of a pre-split directory
	// and of its output with the original file's (see checkSegmentsFrames and checkOutputFrames)
	skipOriginalFrameCheckFlagName = "skip-original-frame-check"
)

var encodeCommand = &cli.Command{
	Name:    "encode",
	Aliases: []string{"e"},
	Usage:   "Encode video segments to meet perceptual quality targets at minimal file size",
	Description: "INPUT\n" +
		"The input path can be provided in two forms:\n" +
		"  * Single video file: sptenc creates a lossless FFV1 master, written directly as\n" +
		"    scene-aligned segments, and encodes each one (one-shot process).\n" +
		"  * Directory of pre-split video files: every file is treated as an already-segmented scene.\n" +
		"    Files are processed in alphabetical order — name them accordingly (e.g. seg_01.mkv,\n" +
		"    seg_02.mkv) to preserve scene order. All files must hold a video stream, at the same index\n" +
		"    among their streams, declare the same codec, picture size, pixel format, crop, rotation, color range,\n" +
		"    matrix, primaries, transfer, chroma location and frame rate, and, for PQ ones, the same HDR\n" +
		"    metadata, and none may be interlaced: a directory that disagrees is refused before anything\n" +
		"    is encoded, naming the file and both values. YUV 4:2:0 and 4:2:2 segments must also decode\n" +
		"    alone to what their merge holds, which those a stream copy cut from an open GOP or between\n" +
		"    two keyframes do not, and hold the same codec headers, as those one encoder wrote with one\n" +
		"    set of options do, or, for H.264 and HEVC, parameter sets of their own at every keyframe\n" +
		"    (see MANUAL.md, Pre-segmented Input). All must be RGB, or all YUV: RGB ones, an upscaler's\n" +
		"    for instance, are converted to YUV first, and 4:4:4 ones subsampled to 4:2:0, as the master of\n" +
		"    a file is (see MANUAL.md, RGB sources).\n" +
		"    The frames of the segments are counted against the video of --" + originalFileFlagName + " before the\n" +
		"    search, and the frames of the output after the remux: a difference is a warning giving both\n" +
		"    counts and how far the audio would be from the pictures at the end of the output, and the run\n" +
		"    goes on. --" + skipOriginalFrameCheckFlagName + " turns that comparison off (see MANUAL.md,\n" +
		"    Pre-segmented Input).\n" +
		"A source declaring the PQ transfer (HDR10), a file or the segments of a directory, is scored\n" +
		"with the HDR VMAF models, which need an ffmpeg built from its master, with a libvmaf carrying\n" +
		"them (see MANUAL.md, HDR sources): with another ffmpeg, it is refused before anything is\n" +
		"written. It must declare its primaries and its matrix, and is encoded with libx265, hevc_nvenc,\n" +
		"hevc_vaapi, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc alone, checked to keep a\n" +
		"mastering display and a content light level in every segment: every PQ output declares a content\n" +
		"light level, the source's, or measured on its pictures where it declares none above 0. Encoding a\n" +
		"file to HEVC keeps its Dolby Vision as profile 8.1 (from a profile 8.1 or 7 source, with\n" +
		"dovi_tool) and its HDR10+ (with hdr10plus_tool); what is not kept is said by a warning and\n" +
		"tagged, and a Dolby Vision base layer of compatibility 0 is refused. A source declaring the HLG\n" +
		"transfer is refused: libvmaf refuses HLG pictures for the HDR models.\n" +
		"The PQ segments of a directory must all declare the same mastering display and content light\n" +
		"level, and carry the same Dolby Vision and HDR10+ metadata, or none (see MANUAL.md, HDR\n" +
		"sources).\n\n" +
		"SCENE DETECTION\n" +
		"A single video file is cut at every cut TransNetV2, a neural network built into sptenc, finds\n" +
		"with a score at or above --" + thresholdFlagName + " (" + pipeline.FormatSceneThreshold(pipeline.SceneThresholdDefault) + " by default, every cut it finds). Every cut is a\n" +
		"segment boundary: no minimum segment length, a segment can be a single frame. Use\n" +
		"'split --" + listScenesFlagName + "' to preview the scene list (frame, time, duration, score) of a\n" +
		"threshold. To cut the source another way, give a directory of segments you cut yourself (see\n" +
		"INPUT).\n\n" +
		"VMAF METRICS\n" +
		fmt.Sprintf("Each VMAF metric flag sets the minimum acceptable VMAF score (%d-%d). If a segment falls\n", core.VMAFMinValue, core.VMAFMaxValue) +
		fmt.Sprintf("below any enabled threshold, it is re-encoded at a lower QP. Set a value to %d to disable\n", core.VMAFOffValue) +
		"that metric. The VMAF model (v1, libvmaf 3.2.0 or newer) is selected from the height of the\n" +
		"source, --" + vmafModelFlagName + " forces one. The thresholds gate fidelity, the score of the model\n" +
		"without its banding feature (CAMBI): the banding the source already has does not count against\n" +
		"the encode. --" + vmafOriginalFlagName + " gates the model's own score instead, to compare with published\n" +
		"VMAF v1 figures (see MANUAL.md, Fidelity and banding).\n\n" +
		"BANDING\n" +
		"Fidelity does not see the fine bands an encoder can leave on smooth gradients: CAMBI measures\n" +
		"the banding the encoder added, once per segment, at the QP the VMAF search found. Above\n" +
		"--" + cambiMeanFlagName + " (its average over the frames, 1 by default) or --" + cambiMaxFlagName + " (its worst frame, off by\n" +
		"default), the QPs below are tried one at a time until one passes both. -1 disables a threshold,\n" +
		"both turn the gate off, 0 allows no added banding at all. With a VMAF model without CAMBI (a v0\n" +
		"one), the gate is off unless a CAMBI threshold is set.\n\n" +
		"STATS CACHE\n" +
		"The cache records QP search statistics to speed up future encodes with the same encoder,\n" +
		"VMAF model, score gated and VMAF profile: the QPs the VMAF search found, before the banding\n" +
		"gate could lower them. Different content types (clean animation vs grainy film) need very\n" +
		"different QP distributions, so mixing them slows convergence. Use --" + cacheProfileFlagName + " to keep\n" +
		"these histories separate.\n\n" +
		"HARDWARE: USE EVERYTHING YOU HAVE\n" +
		"Two workloads compete for your CPU: encoding, and checking the result (decoding the videos\n" +
		"and scoring every frame with VMAF, for every QP tried). Whatever a GPU can take over from the\n" +
		"second one is time saved, so sptenc takes it by itself whenever it knows it can:\n" +
		"  * A hardware encoder (" + string(ffmpeg.HEVCEncoderNVEnc) + ", " + string(ffmpeg.HEVCEncoderVAAPI) + ", " + string(ffmpeg.HEVCEncoderD3D12VA) + ", " + string(ffmpeg.HEVCEncoderVideoToolbox) + ",\n" +
		"    " + string(ffmpeg.AV1EncoderNVEnc) + ", " + string(ffmpeg.AV1EncoderVAAPI) + ") decodes with the same GPU. Nothing to set. Fast: the right choice\n" +
		"    to try VMAF profiles, and a final file meeting the same floor, larger than a CPU encoder's\n" +
		"    by an amount that depends on the GPU encoder and on the content (see MANUAL.md, Encoders).\n" +
		"  * A CPU encoder (" + string(ffmpeg.HEVCEncoderLibx265) + ", " + string(ffmpeg.AV1EncoderSVTAV1) + ") gives the smallest file, and the CPU is what it has.\n" +
		"    If there is a GPU in the machine anyway, an integrated one or Apple silicon included, hand\n" +
		"    it the decoding: --" + nvdecFlagName + " (NVIDIA), --" + vaapiDecFlagName + " (Intel/AMD on Linux), --" + d3d12DecFlagName + "\n" +
		"    (Windows) or --" + videoToolboxDecFlagName + " (macOS). More CPU left for the encoder.\n" +
		"  * --" + concurrentSegmentsFlagName + " (-C) works on several segments at once, see CONCURRENT ENCODING.\n" +
		"Decoding H.264, HEVC, VP8, VP9, AV1 or VC-1 on a GPU gives the pixels of a software decode, only\n" +
		"who spends the time changes. MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG sources are always decoded\n" +
		"by the CPU: a GPU would not give the same pixels (see MANUAL.md, Hardware decoding). So is the\n" +
		"lossless intermediate sptenc works from (FFV1): no GPU decodes it. A source the decoder does not\n" +
		"take, or gives wrong pictures of, falls back to software with a warning. A decode flag\n" +
		"contradicting the encoder is refused before anything starts. VMAF itself runs on the CPU: the\n" +
		"VMAF v1 models have no CUDA implementation.\n" +
		"Run 'sptenc check' to see the encoders and filters available in your ffmpeg build.\n\n" +
		"CONCURRENT ENCODING\n" +
		"The --" + concurrentSegmentsFlagName + " flag controls how many segments are searched in parallel (default: 1).\n" +
		"The output is the same whatever the value, only the time it takes changes. One exception: a\n" +
		"segment whose score does not fall as the QP rises, as a flat test pattern, can be kept at\n" +
		"another QP, as it can by a second run, which starts from the stats cache of the first.\n" +
		"  * GPU encoders: the encoding engines of the card are not the limit, the CPU decoding the FFV1\n" +
		"    intermediate for them and computing VMAF is. Raise it until the CPU is saturated; the\n" +
		"    driver's encode session limit is the hard stop.\n" +
		"  * CPU encoders use every thread of the machine on their own, but a single encode does not\n" +
		"    keep a many-core CPU fully busy: 2 or 3 concurrent segments encode more frames per second.\n" +
		"    Expect less with fewer cores or bigger pictures, and mind the memory with 4K content.\n" +
		"Measurements are in MANUAL.md (Encoders). Measure on your machine.\n" +
		"Segments started together can not learn from each other: a run with several concurrent\n" +
		"segments needs a few more attempts at its beginning, a cost only visible on short inputs.\n\n" +
		"AUDIO\n" +
		"If all audio tracks are PCM (e.g. from Blu-ray remuxes), they are automatically compressed\n" +
		"to FLAC during the final remux step. This reduces file size with no quality loss.\n" +
		"Otherwise they are copied, but for a track in a codec Matroska can not hold: it is converted,\n" +
		"the PCM of a Blu-ray or of a DVD to FLAC without loss, any other to FLAC or PCM holding what\n" +
		"ffmpeg decodes of it. A track ffmpeg can not decode either is left out, with a warning before\n" +
		"the search, and one without a packet is left out at the remux, on a line naming it.",
	Flags: func() (flags []cli.Flag) {
		flags = []cli.Flag{
			&cli.StringFlag{
				Name:             encoderFlagName,
				Aliases:          []string{"e"},
				Usage:            fmt.Sprintf("Encoder to use. Valid values: %s", strings.Join(allEncoders, ", ")),
				Value:            string(ffmpeg.HEVCEncoderLibx265),
				OnlyOnce:         true,
				Validator:        encoderValidator,
				ValidateDefaults: true,
			},
			thresholdFlag("Scene detection threshold for splitting video", "Single Video File"),
			rgbMatrixFlag(""),
			&cli.StringFlag{
				Name:     originalFileFlagName,
				Aliases:  []string{"f"},
				Usage:    "Original media file for remuxing to recover audio, subtitles, etc. The frames of the segments and of the output are counted against its video",
				Value:    "",
				OnlyOnce: true,
				Category: "Pre-Split Video Files",
			},
			&cli.BoolFlag{
				Name:     skipOriginalFrameCheckFlagName,
				Usage:    "Do not compare the frame counts of the segments and of the output with the original file's: only the comparisons with the original file are skipped, the frame checks of the encodes and before the final VMAF are not affected. The comparison costs a decode of the original file and of every segment before the search, and of the output after the remux",
				Value:    false,
				OnlyOnce: true,
				Category: "Pre-Split Video Files",
			},
			&cli.StringFlag{
				Name:     cacheProfileFlagName,
				Aliases:  []string{"c"},
				Usage:    "Isolate QP history to a named profile",
				Value:    "",
				OnlyOnce: true,
				Category: "Cache isolation",
			},
		}
		flags = append(flags, hardwareAccelFlags(hwAccelScopeEncode)...)
		flags = append(flags, directoryFlags()...)
		flags = append(flags, VMAFFlags()...)
		return
	}(),
	Arguments: []cli.Argument{
		&cli.StringArg{
			Name:      "inputpath",
			UsageText: "<input path>",
		},
		&cli.StringArg{
			Name:      "output",
			UsageText: "<output file>",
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
		if err := checkMKVPropEdit(ctx); err != nil {
			return ctx, err
		}
		// Check requested encoder is available
		encoders, err := ffmpeg.GetEncoders(ctx)
		if err != nil {
			return ctx, fmt.Errorf("failed to list ffmpeg encoders: %w", err)
		}
		requestedEncoder := cmd.String(encoderFlagName)
		if !encoders.Has(requestedEncoder) {
			return ctx, fmt.Errorf("requested encoder %q is not available in this ffmpeg build; run 'sptenc check' to see available encoders", requestedEncoder)
		}
		// Check the decode flags against the encoder
		hwDecoder, err := encodeHWDecoder(cmd, ffmpeg.Encoder(requestedEncoder))
		if err != nil {
			return ctx, err
		}
		if err = checkD3D12VAGPUIndex(ctx, cmd, hwDecoder); err != nil {
			return ctx, err
		}
		// libvmaf must know the model: better now than once the master is done (and the action is
		// told whether a forced model is an HDR one)
		if ctx, err = checkLibVMAF(ctx, cmd); err != nil {
			return ctx, err
		}
		// Check arguments
		if cmd.Args().Len() != 2 {
			return ctx, errors.New("exactly two arguments are required: input path and output file")
		}
		inputPath := cmd.Args().First() // args are not parsed yet, can not use cmd.StringArg("inputpath")
		outputPath := cmd.Args().Get(1)
		fileInfos, err := os.Stat(inputPath)
		if err != nil {
			return ctx, fmt.Errorf("failed to access input path: %w", err)
		}
		inputIsDir := fileInfos.IsDir()
		if !inputIsDir {
			if !fileInfos.Mode().IsRegular() {
				return ctx, errors.New("input path must be a directory or a regular file")
			}
			// --original-file is only meaningful with directory input; reject it for single files
			if cmd.String(originalFileFlagName) != "" {
				return ctx, errors.New("--original-file can not be used when input path is a single file")
			}
			// the comparison it turns off is made with --original-file alone
			if cmd.Bool(skipOriginalFrameCheckFlagName) {
				return ctx, errors.New("--" + skipOriginalFrameCheckFlagName + " can not be used when input path is a single file")
			}
		} else {
			// Directory input: need original file for remuxing audio/subs
			if cmd.String(originalFileFlagName) == "" {
				return ctx, errors.New("when input path is a directory, you must specify the --original-file flag")
			}
			if fileInfos, err = os.Stat(cmd.String(originalFileFlagName)); err != nil {
				return ctx, fmt.Errorf("failed to access original file: %w", err)
			}
			if !fileInfos.Mode().IsRegular() {
				return ctx, errors.New("original file must be a regular file")
			}
		}
		// Validate output path
		if err := validateOutputPath(outputPath); err != nil {
			return ctx, err
		}
		if inputPath == outputPath {
			return ctx, errors.New("input path and output file must be different paths")
		}
		// Create the cache dir if necessary
		if err = os.MkdirAll(cmd.String(statsCacheDirFlagName), 0755); err != nil {
			return ctx, fmt.Errorf("failed to create cache directory: %w", err)
		}
		return ctx, nil
	},
	Action: func(ctx context.Context, cmd *cli.Command) (err error) {
		/*
		 * Prepare
		 */

		// retreive input infos
		inputPath := cmd.StringArg("inputpath")
		inputInfos, err := os.Stat(inputPath)
		if err != nil {
			return fmt.Errorf("failed to access input file: %w", err)
		}
		var inputFileSize int64
		if !inputInfos.IsDir() {
			inputFileSize = inputInfos.Size()
		} else {
			originalFilePath := cmd.String(originalFileFlagName)
			originalInfos, err := os.Stat(originalFilePath)
			if err != nil {
				return fmt.Errorf("failed to access original file: %w", err)
			}
			inputFileSize = originalInfos.Size()
		}

		// start live progress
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
			// Nothing is left in the working directory before the master (the files of the dynamic
			// metadata plan are removed once read, but under --debug: see planDynamicMetadata), so
			// a run that stops on its source or on the segments it was given leaves it empty: an
			// empty directory holds nothing to inspect, and saying it is left for inspection sends
			// the user to look at nothing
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
					fmt.Fprintf(bypass, "Failed to delete temporary working directory %s: %s\n",
						shellescape.Quote(workingDir), removeErr,
					)
				}
			}
		}()
		if cmd.Bool(debugFlagName) {
			fmt.Fprintf(bypass, "DEBUG: Temporary directory created: %s\n", shellescape.Quote(workingDir))
		}

		// Create the VMAF auditor
		vmafAuditor, err := core.NewVMAFChecker(
			cmd.Float64(vmafMinFlagName), cmd.Float64(vmafP1FlagName), cmd.Float64(vmafP5FlagName), cmd.Float64(vmafP10FlagName),
			cmd.Float64(vmafP25FlagName), cmd.Float64(vmafMedianFlagName), cmd.Float64(vmafHMeanFlagName), cmd.Float64(vmafMeanFlagName))
		if err != nil {
			err = fmt.Errorf("failed to create VMAF auditor: %w", err)
			return
		}

		// Hardware decoder of the run (validated in Before), see ffmpeg.ResolveHWDecoder
		hwDecoder, _ := encodeHWDecoder(cmd, ffmpeg.Encoder(cmd.String(encoderFlagName)))
		// The decoder of the source of the final VMAF, in software for the merge of segments whose
		// codec headers differ (see ffmpeg.VMAFComputeConfig.ReferenceInSoftware)
		sourceDecoder := hwDecoder
		// Prepare the encoder adapter (used for cache creation and segment encoding)
		encoderAdapter := &pipeline.EncoderAdapter{
			Encoder:           ffmpeg.Encoder(cmd.String(encoderFlagName)),
			NVIDIAGPUIndex:    cmd.Int(nvidiaGPUIndexFlagName),
			VAAPIRendererPath: cmd.String(vaapiRendererPathFlagName),
			D3D12VAGPUIndex:   cmd.Int(d3d12vaGPUIndexFlagName),
			HWDecoder:         hwDecoder,
			// VMAFModel is set once the source is probed
		}

		/*
		 * Execute process
		 */
		globalStart := time.Now()

		// Step 1 - Segments and media infos
		var (
			segmentsPaths     []string
			sourceStats       ffmpeg.FFProbeStats
			totalDuration     time.Duration
			videoStream       *ffmpeg.FFProbeBinaryStream
			sourceTotalFrames int
			sourceFrameRate   string           // see core.QPSearchConfig.SourceFrameRate
			sourceRGBToYUV    ffmpeg.YUVMatrix // see sourceYUVMatrix: the file's, converted by the final VMAF too
			grayRange         ffmpeg.GrayRange // of a gray file or of gray segments, read once, see ffmpeg.ReadGrayRange
			segmentsDurations []time.Duration  // the segments of a directory
			segmentsRGBToYUV  ffmpeg.YUVMatrix // the RGB segments of a directory, see writeSegmentsMasters
			segmentsMasters   bool             // the segments of a directory get masters, see writeSegmentsMasters
			setup             vmafSetup
			hdr               hdrSource           // what checkHDRSource found of the source (the first segment of a directory)
			sceneCuts         *metadata.SceneCuts // how a file was cut, for its tags: none for a directory, nothing was detected
			originalStats     ffmpeg.FFProbeStats // the original file of a directory, for the comparison of its frames (checkSegmentsFrames)
			// the first frame of the first segment of a directory, read once for the comparison of
			// the segments' HDR metadata (probePreSplitSegments) and for checkHDRSource
			firstSegmentFrame func(context.Context) (ffmpeg.FFProbeFrame, error)
		)
		if !inputInfos.IsDir() {
			fmt.Fprintf(bypass, "\nStarting split encoding of %s (%s) with %s.\n",
				shellescape.Quote(filepath.Base(inputPath)),
				cunits.ImportInBytes(float64(inputInfos.Size())),
				cmd.String(encoderFlagName),
			)
			fmt.Fprintf(bypass, "Each segment will have to validate the following VMAF profile:\n\n%s\n", vmafAuditor)
			// Decoder of the source (scene detection, frame count, master)
			decoderCfg := hwDecoder.CompatibleWith(ctx, inputPath)
			if hwDecoder.Enabled() && !decoderCfg.Enabled() {
				fmt.Fprintf(bypass, "WARNING: the input video is not decoded with %s (not supported, or not decoded exactly: see MANUAL.md, Hardware decoding), falling back to software decode\n", hwDecoder.Name())
			}
			// Get source stats and validate early
			if sourceStats, err = getStreamsInfos(ctx, inputPath, cmd.Bool(debugFlagName)); err != nil {
				return fmt.Errorf("failed to probe input file: %w", err)
			}
			if videoStream, err = checkSourceVideo(sourceStats); err != nil {
				return
			}
			sourceName := "the source " + shellescape.Quote(filepath.Base(inputPath))
			// An odd size the encoder does not keep: the first encode would tell, after the master
			if err = checkEncoderSize(ffmpeg.Encoder(cmd.String(encoderFlagName)), videoStream, sourceName); err != nil {
				return
			}
			// What is done with an HDR source, before anything is written: a PQ one is scored with
			// the HDR models, an HLG one and what they can not gate are refused (see checkHDRSource)
			sourceFirstFrame := readOnce(firstFrameSideData(inputPath, cmd.Bool(debugFlagName)))
			if hdr, err = checkHDRSource(ctx, videoStream, sourceName, ffmpeg.Encoder(cmd.String(encoderFlagName)),
				ffmpeg.VMAFModel(cmd.String(vmafModelFlagName)), sourceFirstFrame); err != nil {
				return
			}
			if hdr.masteringLeftOut != "" {
				fmt.Fprintln(bypass, hdr.masteringLeftOut)
			}
			if err = checkContentLightOption(ctx, hdr.light); err != nil {
				return
			}
			if sourceRGBToYUV, err = sourceYUVMatrix(cmd, bypass, videoStream); err != nil {
				return
			}
			if grayRange, err = ffmpeg.ReadGrayRange(ctx, inputPath, videoStream, sourceFirstFrame); err != nil {
				return
			}
			sourceFrameRate = videoStream.RFrameRate
			totalDuration = sourceStats.Format.Duration
			// The VMAF model of the run and how it scores, checked on pictures of this size:
			// better now than after the master
			if setup, err = setupVMAF(ctx, cmd, bypass, resolveVMAFModel(cmd, bypass, videoStream, hdr.pq), videoStream, true,
				hdr.vmafPQ(videoStream, sourceRGBToYUV)); err != nil {
				return
			}
			warnAlpha(bypass, sourceName, videoStream)
			// What is done with its Dolby Vision and its HDR10+, said before the search (see
			// planDynamicMetadata)
			if err = planDynamicMetadata(ctx, bypass, inputPath, videoStream, &hdr,
				ffmpeg.Encoder(cmd.String(encoderFlagName)), workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
			printDolbyVisionPlan(bypass, sourceName, hdr)
			printHDR10PlusPlan(bypass, hdr)
			if err = warnAudioRefused(ctx, bypass, inputPath, sourceStats, cmd.Bool(debugFlagName)); err != nil {
				return
			}
			// Whether the encoder takes these pictures here, before the first long step
			if err = tryEncoder(ctx, bypass, encoderAdapter, videoStream, "", workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
			// Detect scenes on the original file to take advantage of hw decoding
			threshold := cmd.Float64(thresholdFlagName)
			fmt.Fprintf(bypass, "Detecting scenes with threshold at %s...\n", pipeline.FormatSceneThreshold(threshold))
			var (
				scenes []ffmpeg.Scene
				frames int
			)
			start := time.Now()
			if scenes, frames, err = liveDetectScenes(ctx, inputPath, threshold, totalDuration,
				videoStream.RFrameRate, cmd.Bool(debugFlagName), decoderCfg, grayRange); err != nil {
				return fmt.Errorf("failed to detect scenes: %w", err)
			}
			// of the video, as its segments, which hold it alone, are added up by the search; the
			// length of the segments of a directory is added up from their files on both sides
			totalDuration = videoLength(frames, videoStream.RFrameRate, totalDuration)
			scenesNoun := "scenes"
			if len(scenes) == 0 {
				scenesNoun = "scene"
			}
			fmt.Fprintf(bypass, "\tDetected %d %s in %s\n",
				1+len(scenes), scenesNoun, time.Since(start).Round(time.Second),
			)
			sceneCuts = newSceneCuts(threshold)
			// The master, written cut into its segments: see createMasterSegments
			var counted *ffmpeg.FFProbeBinaryStream
			if sourceTotalFrames, counted, err = createMasterSegments(ctx, inputPath, workingDir, scenes,
				cmd.Bool(debugFlagName), decoderCfg, sourceRGBToYUV, grayRange, "", hdr.dolbyVisionKept() || hdr.hdr10PlusKept(), &hdr.light); err != nil {
				return fmt.Errorf("failed to create the master segments: %w", err)
			}
			// the RPUs and the HDR10+ metadata put on the frames of the master, one per frame, before
			// the search (see mapDolbyVisionFrames and mapHDR10PlusFrames)
			mapDolbyVisionFrames(bypass, hdr, counted, workingDir)
			mapHDR10PlusFrames(bypass, hdr, counted, workingDir)
			// Build segment paths directly from known naming convention rather than
			// scanning the directory, which avoids filesystem ordering issues.
			segmentsPaths = make([]string, len(scenes)+1)
			for i := range segmentsPaths {
				segmentsPaths[i] = filepath.Join(workingDir, fmt.Sprintf(ffmpeg.SegmentOutputFormat, i))
			}
		} else {
			fmt.Fprintf(bypass, "\nStarting split encoding of already splitted video files within %s\n\t(source: %s (%s)) with %s.\n",
				shellescape.Quote(filepath.Base(inputPath)),
				shellescape.Quote(filepath.Base(cmd.String(originalFileFlagName))),
				cunits.ImportInBytes(float64(inputFileSize)),
				cmd.String(encoderFlagName),
			)
			fmt.Fprintf(bypass, "Each segment will have to validate the following VMAF profile:\n\n%s\n", vmafAuditor)
			// get segments
			if segmentsPaths, err = getSegmentsFromDir(inputPath); err != nil {
				err = fmt.Errorf("Failed to get segments from directory: %w", err)
				return
			}
			if len(segmentsPaths) == 0 {
				err = fmt.Errorf("No segment files found in input directory")
				return
			}
			segmentsNoun := "segments"
			if len(segmentsPaths) == 1 {
				segmentsNoun = "segment"
			}
			fmt.Fprintf(bypass, "Found %d %s in directory\n", len(segmentsPaths), segmentsNoun)
			// get stream infos (from first segment)
			if sourceStats, err = getStreamsInfos(ctx, segmentsPaths[0], cmd.Bool(debugFlagName)); err != nil {
				err = fmt.Errorf("Failed to probe segment file: %w", err)
				return
			}
			// An odd size the encoder does not keep, before the packets of every segment are read: the
			// others have the size of the first (see probePreSplitSegments)
			if err = checkEncoderSize(ffmpeg.Encoder(cmd.String(encoderFlagName)), sourceStats.VideoTrackSkippingCovers(),
				"segment "+shellescape.Quote(filepath.Base(segmentsPaths[0]))); err != nil {
				return
			}
			// The segments take the frame rate of the original file when it is theirs up to
			// Matroska's rounding (see core.QPSearchConfig.SourceFrameRate). The original can also
			// be another version of the content, only there for its audio and subtitles (segments
			// cut from a copy converted to another frame rate): its rate is not used then.
			//
			// An original file ffprobe can not read is refused here, whatever
			// --skip-original-frame-check says: the remux takes the audio, subtitles and other
			// streams of the output from it, with the same library, and the run paid the whole
			// search to fail there.
			if segmentVideoStream := sourceStats.VideoTrackSkippingCovers(); segmentVideoStream != nil {
				if originalStats, err = probeOriginalFile(ctx, cmd.String(originalFileFlagName), cmd.Bool(debugFlagName)); err != nil {
					return
				}
				// its video, not a cover listed before it (see ffmpeg.FFProbeStats.VideoTrackSkippingCovers)
				if originalVideoStream := originalStats.VideoTrackSkippingCovers(); originalVideoStream != nil {
					originalFrameRate := originalVideoStream.RFrameRate
					if same, _ := core.SameFrameRate(originalFrameRate, segmentVideoStream.RFrameRate); same {
						sourceFrameRate = originalFrameRate
					} else if cmd.Bool(debugFlagName) {
						fmt.Fprintf(bypass, "DEBUG: the original file is at %s fps, the segments at %s fps: the segments' frame rate is kept\n",
							originalFrameRate, segmentVideoStream.RFrameRate)
					}
				}
			}
			// Calculate total duration of all segments for accurate progress bar, refusing a
			// directory whose segments do not go together: RGB pictures among YUV ones or the
			// reverse, a segment holding no video stream, an interlaced one, and a segment
			// declaring another codec, picture size, pixel format, crop, rotation, color range, matrix,
			// primaries, transfer, chroma location, HDR metadata (PQ segments) or frame rate than
			// the first, and, where their merge is the reference of the final VMAF, a segment whose
			// video packets that merge would not decode to what the segment decodes to alone, or
			// holding other codec headers (see probePreSplitSegments)
			fmt.Fprintln(bypass, "Calculating total duration of segments...")
			var converted, headersDiffer bool
			firstSegmentFrame = readOnce(firstFrameSideData(segmentsPaths[0], cmd.Bool(debugFlagName)))
			if segmentsDurations, converted, headersDiffer, grayRange, err = probePreSplitSegments(ctx, segmentsPaths, firstSegmentFrame, cmd.Bool(debugFlagName)); err != nil {
				return
			}
			for _, duration := range segmentsDurations {
				totalDuration += duration
			}
			fmt.Fprintf(bypass, "\tTotal duration of segments, as their files declare it: %s\n", totalDuration)
			if headersDiffer && hwDecoder.CompatibleWith(ctx, segmentsPaths[0]).Enabled() {
				sourceDecoder = ffmpeg.HWDecoderConfig{}
				fmt.Fprintf(bypass, "\tThe segments hold different codec headers: their merge, the reference of the final VMAF, will be decoded in software, not with %s\n", hwDecoder.Name())
			}
			// The matrix RGB segments are converted with, said before anything long: the first
			// segment stands for the others, all of its kind (see probePreSplitSegments)
			if firstSegment := sourceStats.VideoTrackSkippingCovers(); firstSegment != nil {
				if segmentsRGBToYUV, err = sourceYUVMatrix(cmd, bypass, firstSegment); err != nil {
					return
				}
			}
			segmentsMasters = segmentsRGBToYUV != "" || converted
		}
		// Validate the video stream (both kinds of input end up here: the first segment stands
		// for the others with a directory)
		if videoStream, err = checkSourceVideo(sourceStats); err != nil {
			return
		}
		// The segments of a directory declaring an HDR transfer, before their frames are counted
		// and anything is written: probePreSplitSegments made every segment declare the first
		// one's transfer (a file was checked before its scenes were detected, see checkHDRSource)
		var segmentsName string
		if inputInfos.IsDir() {
			segmentsName = fmt.Sprintf("segment %s, and with it every segment of %s,",
				shellescape.Quote(filepath.Base(segmentsPaths[0])), shellescape.Quote(filepath.Base(inputPath)))
			if hdr, err = checkHDRSource(ctx, videoStream, segmentsName, ffmpeg.Encoder(cmd.String(encoderFlagName)),
				ffmpeg.VMAFModel(cmd.String(vmafModelFlagName)), firstSegmentFrame); err != nil {
				return
			}
			if hdr.masteringLeftOut != "" {
				fmt.Fprintln(bypass, hdr.masteringLeftOut)
			}
			if err = checkContentLightOption(ctx, hdr.light); err != nil {
				return
			}
		}
		// The VMAF model of the run and how it scores, now that the resolution is known (a file
		// had it set up before its master already)
		if setup.model == "" {
			if setup, err = setupVMAF(ctx, cmd, bypass, resolveVMAFModel(cmd, bypass, videoStream, hdr.pq), videoStream, true,
				hdr.vmafPQ(videoStream, segmentsRGBToYUV)); err != nil {
				return
			}
			if warning := hdr.dynamicMetadataWarning(segmentsName); warning != "" {
				fmt.Fprintln(bypass, warning)
			}
		}
		if inputInfos.IsDir() {
			warnAlpha(bypass, "the first segment, "+shellescape.Quote(filepath.Base(segmentsPaths[0]))+",", videoStream)
			if err = warnAudioRefused(ctx, bypass, cmd.String(originalFileFlagName), originalStats, cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		// A crop or a rotation the original declares and the segments do not, or the reverse
		if inputInfos.IsDir() {
			if warning := originalGeometryWarning(originalStats.VideoTrackSkippingCovers(), videoStream); warning != "" {
				fmt.Fprintln(bypass, warning)
			}
		}
		// The dynamic metadata of the original file of a directory of PQ segments, which the
		// segments do not tell (see readOriginalDynamicMetadata): a warning, the original being
		// possibly another version of the content
		if inputInfos.IsDir() && hdr.pq {
			if hdr.original, err = readOriginalDynamicMetadata(ctx, bypass, cmd.String(originalFileFlagName), originalStats,
				cmd.Bool(debugFlagName)); err != nil {
				return
			}
			if warning := hdr.originalDynamicMetadataWarning("the original file " +
				shellescape.Quote(filepath.Base(cmd.String(originalFileFlagName)))); warning != "" {
				fmt.Fprintln(bypass, warning)
			}
		}
		if inputInfos.IsDir() {
			// Whether the encoder takes these pictures here, before the segments are decoded (a file had it
			// tried before its scenes were detected)
			segment := segmentsPaths[0]
			if segmentsMasters {
				segment = ""
			}
			if err = tryEncoder(ctx, bypass, encoderAdapter, videoStream, segment, workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		encoderAdapter.VMAFModel = setup.model
		encoderAdapter.VMAFModelCAMBI = setup.modelCAMBI
		encoderAdapter.VMAFScore = setup.score
		encoderAdapter.VMAFHDRModel = setup.hdr
		encoderAdapter.VMAFBandingPQ = setup.bandingPQ
		encoderAdapter.VMAFRelabel = setup.relabel
		// The frames of the segments of a directory against the original file's, before anything
		// long is written: a difference is a warning while interrupting the run loses nothing (see
		// checkSegmentsFrames)
		var (
			original       originalFrames // what was found of the original file's video
			segmentsFrames int            // the sum of the segments' frames
		)
		// The light level of PQ segments declaring none, measured on them before anything long is
		// written, decoding them as their count does: its frames are their count (see
		// liveMeasureSegmentsLightLevel), and it is made whatever --skip-original-frame-check says
		var measuredFrames *int
		if inputInfos.IsDir() && hdr.light.measure {
			var frames int
			if frames, err = liveMeasureSegmentsLightLevel(ctx, &hdr.light, segmentsPaths, segmentsDurations, segmentsMasters,
				cmd.Bool(debugFlagName), hwDecoder); err != nil {
				return
			}
			measuredFrames = &frames
		}
		checkOriginalFrames := inputInfos.IsDir() && !cmd.Bool(skipOriginalFrameCheckFlagName)
		if checkOriginalFrames {
			if original, segmentsFrames, err = checkSegmentsFrames(ctx, bypass, cmd.String(originalFileFlagName), originalStats,
				segmentsPaths, segmentsDurations, videoStream.RFrameRate, segmentsMasters, cmd.Bool(debugFlagName), hwDecoder,
				measuredFrames); err != nil {
				return
			}
		}
		// The segments of a directory sptenc converts get the master a source gets (see
		// writeSegmentsMasters): the search and the final VMAF work on those
		if segmentsMasters {
			if segmentsPaths, err = writeSegmentsMasters(ctx, segmentsPaths, segmentsDurations, workingDir,
				segmentsRGBToYUV, grayRange, cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}

		// The range of gray segments the encoders are given as they are: the masters are not gray
		encoderAdapter.SegmentsGrayRange = grayRange

		// The light level measured on a PQ source, declared by every encode (see planLightLevel)
		encoderAdapter.ContentLight = hdr.light.contentLight()
		encoderAdapter.NoMastering = hdr.masteringLeftOut != ""

		// Get the stats cache (after probing so we know the VMAF model)
		qpMin, qpMax, qpFound := encoderAdapter.QPRange()
		if !qpFound {
			err = fmt.Errorf("unsupported encoder %s", encoderAdapter.Name())
			return
		}
		statsCache, err := core.NewStatsCacheHistory(cmd.String(statsCacheDirFlagName), encoderAdapter.Name(), qpMin, qpMax, setup.model.String(), setup.cachesOriginalScore(), vmafAuditor, cmd.String(cacheProfileFlagName))
		if err != nil {
			err = fmt.Errorf("failed to create stats cache: %w", err)
			return
		}
		if cmd.Bool(debugFlagName) {
			fmt.Fprintf(bypass, "DEBUG: Using stats cache at: %s\n", shellescape.Quote(statsCache.GetPath()))
		}

		// Step 2 - Process segments
		results, encodedSegmentsMerged, err := processSegments(ctx, segmentsPaths, workingDir, totalDuration,
			sourceFrameRate, vmafAuditor, setup.cambi, statsCache, encoderAdapter, cmd.Int(concurrentSegmentsFlagName), cmd.Bool(debugFlagName))
		if err != nil {
			return // processSegments says which step failed
		}
		// The QPs of the VMAF search, before the CAMBI stage: see core.QPSearchResults.VMAFSearchQPs
		if _, _, err := statsCache.AddRun(results.VMAFSearchQPs); err != nil {
			fmt.Fprintf(bypass, "ERROR: failed to save stats: %s\n", err.Error())
		}

		// Step 3 - Prepare source for VMAF if necessary
		var (
			start      time.Time
			duration   time.Duration
			vmafSource string
		)
		if inputInfos.IsDir() {
			fmt.Fprintln(bypass, "Merging source segments...")
			vmafSource = filepath.Join(workingDir, "source_segments_merged.mkv")
			start = time.Now()
			// Here we use results.TotalSegmentsFrames because all segments frames number have been checked against source in QP search
			var segmentsDurations []time.Duration
			if segmentsDurations, err = results.SegmentsDurations(); err != nil {
				err = fmt.Errorf("failed to compute the source segments durations: %w", err)
				return
			}
			// The reference of the final VMAF, and nothing else: the video of the segments alone,
			// whatever a user's segments hold beside it
			// The video is the first segment's (checkSourceVideo), at the same index in every
			// segment (probePreSplitSegments), at 0 in the masters written in their place
			videoStreamIndex := videoStream.Index
			if segmentsMasters {
				videoStreamIndex = 0
			}
			if err = liveConcat(ctx, workingDir, vmafSource, segmentsPaths, segmentsDurations, results.FrameRate, true, videoStreamIndex,
				results.TotalSegmentsFrames, cmd.Bool(debugFlagName)); err != nil {
				err = fmt.Errorf("failed to concat source segments: %w", err)
				return
			}
			duration = time.Since(start)
			fmt.Fprintf(bypass, "\tSource segments merged in %s.\n", duration.Round(time.Second))
		} else {
			vmafSource = cmd.StringArg("inputpath")
		}

		// Step 4 - final vmaf check
		// Verify frame counts match before computing VMAF to catch misalignment early.
		fmt.Fprintln(bypass, "Verifying frame counts for final VMAF...")
		start = time.Now()
		var sourceFrames, encodedFrames int
		if inputInfos.IsDir() {
			// The merge of the segments, or of their masters: decoded as sourceDecoder says, in software
			// anyway for the codecs no hardware decoder takes, as the masters' FFV1
			sourceFrames, err = liveCountNbFrames(ctx, vmafSource, cmd.Bool(debugFlagName), sourceDecoder)
			if err != nil {
				err = fmt.Errorf("could not count frames in source for verification: %w", err)
				return
			}
		} else {
			// Reuse the exact frame count from createMaster instead of re-probing the source.
			sourceFrames = sourceTotalFrames
		}
		encodedFrames, err = liveCountNbFrames(ctx, encodedSegmentsMerged, cmd.Bool(debugFlagName), hwDecoder)
		if err != nil {
			err = fmt.Errorf("could not count frames in encoded output for verification: %w", err)
			return
		}
		if cmd.Bool(debugFlagName) {
			fmt.Fprintf(bypass, "DEBUG: Frame counts - source: %d, encoded: %d\n", sourceFrames, encodedFrames)
		}
		if sourceFrames != encodedFrames {
			sourceNoun, encodedNoun := "frames", "frames"
			if sourceFrames == 1 {
				sourceNoun = "frame"
			}
			if encodedFrames == 1 {
				encodedNoun = "frame"
			}
			err = fmt.Errorf("frame count mismatch: source has %d %s but encoded output has %d %s. This will cause VMAF misalignment",
				sourceFrames, sourceNoun, encodedFrames, encodedNoun)
			return
		}
		duration = time.Since(start)
		fmt.Fprintf(bypass, "\tFrame counts verified in %s.\n", duration.Round(time.Second))
		fmt.Fprintln(bypass, "Computing final VMAF...")
		start = time.Now()
		finalVMAFStats, err := liveFinalVMAF(ctx, vmafSource, encodedSegmentsMerged, sourceStats.VideoTrackSkippingCovers(),
			results.TotalSegmentsFrames, sourceRGBToYUV, grayRange, setup, cmd.Bool(debugFlagName), hwDecoder, hwDecoder.Enabled() && !sourceDecoder.Enabled(),
		)
		if err != nil {
			err = fmt.Errorf("failed to compute final vmaf: %w", err)
			return
		}
		duration = time.Since(start)
		fmt.Fprintf(bypass, "\tFinal VMAF computed in %s:\n\n%s\n", duration.Round(time.Second), finalVMAFStats)

		// Step 5 - remux final file
		fmt.Fprintln(bypass, "Remuxing to final file...")
		var originalFile string
		if inputInfos.IsDir() {
			originalFile = cmd.String(originalFileFlagName)
		} else {
			originalFile = inputPath
		}
		outputPath := cmd.StringArg("output")
		// Determine whether to auto-convert audio to FLAC.
		// sourceStats was probed from either the input file (single file) or the first segment (directory).
		// Probe originalFile directly to get the correct audio stream info in both cases.
		// The same probe gives the covers added back after the remux.
		var (
			encodeToFlac bool
			coversSource *ffmpeg.FFProbeStats
		)
		if stats, err := getStreamsInfos(ctx, originalFile, cmd.Bool(debugFlagName)); err == nil {
			encodeToFlac = AllAudioTracksPCM(stats)
			coversSource = &stats
		} else {
			fmt.Fprintf(bypass, "WARNING: failed to probe original file for audio and covers, skipping FLAC check and leaving its covers out: %s\n", err)
		}
		if encodeToFlac {
			fmt.Fprintf(bypass, "\tAll audio tracks are PCM, encoding to FLAC during video remuxing.\n")
		}
		// The dynamic metadata of the source given back to the encodes, decided before the tags say
		// it (see carryDynamicMetadata)
		newVideo, err := carryDynamicMetadata(ctx, bypass, encodedSegmentsMerged, hdr.carriers(), workingDir, cmd.Bool(debugFlagName))
		if err != nil {
			return
		}
		generateTags := func() ffmpeg.FFMEGTags {
			return metadata.GenerateTags(vmafAuditor, setup.cambi, ffmpeg.Encoder(cmd.String(encoderFlagName)),
				results, finalVMAFStats, setup.model, len(segmentsPaths), sceneCuts, hdr.metadataHDR(setup.bandingPQ))
		}
		start = time.Now()
		// the color range, matrix, transfer and primaries a pre-split directory leaves undeclared
		// are said to come from the original file, which is not what was encoded; the encodes of a
		// file are made of the original file itself
		var newVideoName string
		if inputInfos.IsDir() {
			newVideoName = "the encoded video"
		}
		// the output is removed when the run is interrupted from here on: its covers, its statistics
		// tags or the checks of its frames and colors left undone (see removeInterruptedOutput)
		defer func() { removeInterruptedOutput(ctx, err, outputPath) }()
		// An output carrying dynamic metadata is remuxed beside the output path, under a name of its
		// own (see createUncheckedOutput), and checked there, then renamed to it: the output path
		// never holds a file whose check failed, whatever happens to the file a failed check leaves
		// (a removal that fails, a run that stops), which is removed when the run ends otherwise.
		//
		// A step of that only an output carrying them takes never fails the run: the remux of the
		// video carrying them, and the removal of what failed its check, drop them all, said, and
		// the output is remuxed from the merged encodes, as a source without dynamic metadata is.
		// What fails the run is what a remux without them hits too: the remux of the merged
		// encodes, a temporary name that can not be created in the output's directory, where the
		// output is written, and the rename of the checked output within that directory, which a
		// plain remux would have written at its path.
		var unchecked string
		defer func() {
			if unchecked != "" {
				os.Remove(unchecked)
			}
		}()
		for {
			remuxPath := outputPath
			if newVideo != encodedSegmentsMerged {
				if unchecked, err = createUncheckedOutput(outputPath); err != nil {
					return fmt.Errorf("failed to create the output's temporary name in its directory: %w", err)
				}
				remuxPath = unchecked
			}
			if err = liveRemuxSwapVideo(ctx, originalFile, newVideo, remuxPath, workingDir, encodeToFlac, generateTags(),
				videoLength(results.TotalSegmentsFrames, videoStream.RFrameRate, totalDuration), newVideoName,
				true, // the merged encodes, or the stream carrying their dynamic metadata muxed at their timestamps: constant frame rate, Matroska (see ffmpeg.RemuxSwapVideoConfig.NewVideoDurationsFromRate)
				cmd.Bool(debugFlagName)); err != nil {
				if remuxPath == outputPath || countCancelled(ctx, err) {
					return fmt.Errorf("failed to remux encoded video with original file: %w", err)
				}
				dropCarried(bypass, hdr.carriers(), "the remux of the video carrying it failed: "+firstLine(err))
				os.Remove(unchecked) // the remux removes what its ffmpeg left, but the name created
				unchecked, newVideo = "", encodedSegmentsMerged
				continue
			}
			if remuxPath == outputPath {
				break
			}
			// The output carries what was carried into its video, checked before anything else is
			// added to it; a failure writes it again with the others, with the tags of what it then
			// carries, from the merged encodes when none is left
			var redo bool
			if redo, err = checkCarriedOutput(ctx, bypass, remuxPath, hdr.carriers(), workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
			if !redo {
				if err = ffmpeg.RenameFile(ctx, remuxPath, outputPath); err != nil {
					return fmt.Errorf("failed to name the output once checked: %w", err)
				}
				unchecked = ""
				break
			}
			if removeErr := os.Remove(remuxPath); removeErr != nil {
				fmt.Fprintf(bypass, "WARNING: failed to remove %s, which failed its check: %s\n", shellescape.Quote(remuxPath), removeErr)
				dropCarried(bypass, hdr.carriers(), "the output that failed its check could not be removed")
				unchecked, newVideo = "", encodedSegmentsMerged
				continue
			}
			unchecked = ""
			if newVideo, err = carryDynamicMetadata(ctx, bypass, encodedSegmentsMerged, hdr.carriers(), workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		duration = time.Since(start)
		fmt.Fprintf(bypass, "\tRemuxed to final file %s in %s\n", shellescape.Quote(outputPath), duration.Round(time.Second))
		// the covers of the original, which the remux leaves out (see addOriginalCovers), before the
		// size of the output is read and its statistics are written
		if coversSource != nil {
			// the working directory is not kept for a cover left out, the warning naming it and why:
			// it can hold the masters of the source, tens of GiB an hour of video
			if _, err = addOriginalCovers(ctx, coversSource, originalFile, outputPath, workingDir, cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		finalFileSize, err := getFileSize(outputPath)
		if err != nil {
			fmt.Fprintf(bypass, "WARNING: failed to get final file size: %s\n", err)
		} else {
			originalSize, err := getFileSize(vmafSource)
			if err != nil {
				fmt.Fprintf(bypass, "WARNING: failed to get source video size: %s\n", err)
			} else {
				fmt.Fprintln(bypass, compressionLine(originalSize, finalFileSize, inputInfos.IsDir()))
			}
		}

		// Step 6 - regen mkv stats
		fmt.Fprintln(bypass, "Regenerating MKV statistics tags...")
		start = time.Now()
		if err = liveGenerateMKVStats(ctx, outputPath, cmd.Bool(debugFlagName)); err != nil {
			err = fmt.Errorf("failed to regenerate MKV statistics tags: %w", err)
			return
		}
		duration = time.Since(start)
		fmt.Fprintf(bypass, "\tMKV statistics tags regenerated in %s\n", duration.Round(time.Second))
		// The frames of the output of a directory against the segments' and the original file's: a
		// line or a warning, never an error, the output being written (see checkOutputFrames)
		if checkOriginalFrames {
			if err = checkOutputFrames(ctx, bypass, outputPath, segmentsFrames, videoStream.RFrameRate, original,
				cmd.Bool(debugFlagName), hwDecoder); err != nil {
				return
			}
		}
		// Verify the colours the output declares, in its container and in the bitstream of its first
		// keyframe: the color range, the matrix, the transfer and the primaries (see
		// verifyColorMetadata for what each is compared with). If this fails (e.g. due to an
		// ffmpeg muxer regression), a future fallback could use mkvpropedit to fix the container tags.
		// And the chroma location of its pictures (see outputChromaLocation): the left for the
		// pictures sptenc subsampled itself, the source's for a 4:2:0 one, the master's otherwise
		converted, rgbMatrix := sourceRGBToYUV != "" || ffmpeg.IsFullChromaYUV(videoStream.PixFmt), sourceRGBToYUV
		if inputInfos.IsDir() {
			converted, rgbMatrix = segmentsMasters, segmentsRGBToYUV
		}
		chroma := outputChromaLocation(ctx, videoStream, converted, segmentsPaths[0], cmd.Bool(debugFlagName))
		pq := hdr.vmafPQ(videoStream, rgbMatrix).colors
		if err = verifyColorMetadata(ctx, outputPath, videoStream, encodedSegmentsMerged, !inputInfos.IsDir(),
			ffmpeg.Colors{Matrix: pq.Matrix, Primaries: pq.Primaries, Transfer: pq.Transfer},
			chroma, workingDir, cmd.Bool(debugFlagName)); err != nil {
			return
		}
		// The mastering display and the light level of the output of a PQ source, in its container
		// and in its bitstream, against the source's (see verifyHDRMetadata): nothing is read for an
		// SDR source
		if err = verifyHDRMetadata(ctx, outputPath, hdr, cmd.Bool(debugFlagName)); err != nil {
			return
		}

		// Done
		fmt.Fprintf(bypass, "Complete split encoding took %s\n", time.Since(globalStart).Round(time.Second))
		return
	},
}

// videoLength returns the length of the video for the bars of the search and of the remux: its
// frames, once they are counted, at the rate it declares. What its file declares, returned where
// that rate can not be read, is the length of its longest stream: with a subtitle ending long after
// the video, the search showed 9% with 2 of its 6 segments done.
func videoLength(frames int, rate string, declared time.Duration) time.Duration {
	if length, err := core.FramesDuration(frames, rate); err == nil && length > 0 {
		return length
	}
	return declared
}

// processSegments runs QP search on the given segments and concatenates the encoded results.
func processSegments(ctx context.Context, segmentsPaths []string, workingDir string, totalDuration time.Duration,
	sourceFrameRate string, vmafAuditor core.VMAFChecker, cambiAuditor core.CAMBIChecker, statsCache core.StatsCache,
	encoder core.SegmentEncoder, concurrency int, debug bool) (
	results core.QPSearchResults, encodedSegmentsMerged string, err error) {
	bypass := liveprogress.Bypass()
	fmt.Fprintln(bypass, "Finding optimal QP for each segment...")
	mean, stddev := statsCache.GetMeanStdDev()
	qpMin, qpMax, found := encoder.QPRange()
	if !found {
		err = fmt.Errorf("failed to get QP range for encoder %s", encoder.Name())
		return
	}
	fmt.Fprintf(bypass, "\tStarting search with mean %d and stddev %d on the %d-%d QP range of %s\n",
		mean, stddev, qpMin, qpMax, encoder.Name())
	lqps := LiveQPSearch{
		Context:     ctx,
		PrintDebug:  debug,
		Concurrency: concurrency,
	}
	lqps.Start(len(segmentsPaths), totalDuration)
	start := time.Now()
	results, err = core.FindAllSegmentsQP(ctx, &lqps,
		core.QPSearchConfig{
			SegmentsPaths:        segmentsPaths,
			Auditor:              vmafAuditor,
			CAMBIAuditor:         cambiAuditor,
			WorkingDir:           workingDir,
			StatsCache:           statsCache,
			KeepInvalidQP:        debug,
			Encoder:              encoder,
			NbConcurrentSegments: concurrency,
			SourceFrameRate:      sourceFrameRate,
		},
	)
	if err != nil {
		lqps.Stop()
		err = fmt.Errorf("failed to encode segments: %w", err)
		return
	}
	duration := time.Since(start)
	lqps.Stop()
	// Print stats
	if debug {
		fmt.Fprintf(bypass, "DEBUG: Segments QPs: %+v\n", results.QPs)
	}
	minQP, maxQP := results.GetMinMaxQPs()
	fmt.Fprintf(bypass, "\t***\n\tSegments QP range: [%d,%d]\n", minQP, maxQP)
	if results.NbBestEfforts > 0 {
		// Best effort stops at the lowest QP of the encoder, which is not 0 for all of them
		qpMin, _, _ := encoder.QPRange()
		if results.NbBestEfforts == 1 {
			fmt.Fprintf(bypass, "WARNING: 1 segment was encoded with best effort, stopping at QP %d but not validating VMAF config. Please check the logs.\n",
				qpMin,
			)
		} else {
			fmt.Fprintf(bypass, "WARNING: %d segments were encoded with best effort, stopping at QP %d but not validating VMAF config. Please check the logs.\n",
				results.NbBestEfforts, qpMin,
			)
		}
	}
	if cambiAuditor.Enabled() {
		fmt.Fprintf(bypass, "\tCAMBI gate: %d %s walked below the QP of the VMAF search (%d more %s), %d lowered.\n",
			results.NbCAMBIWalks, pluralize(results.NbCAMBIWalks, "segment", "segments"),
			results.CAMBIWalkAttempts, pluralize(results.CAMBIWalkAttempts, "encode", "encodes"), results.NbCAMBILowered(),
		)
		switch results.NbCAMBIBestEfforts {
		case 0:
		case 1:
			fmt.Fprintln(bypass, "WARNING: 1 segment was kept as a CAMBI best effort, no QP validating the CAMBI thresholds. Please check the logs.")
		default:
			fmt.Fprintf(bypass, "WARNING: %d segments were kept as CAMBI best efforts, no QP validating the CAMBI thresholds. Please check the logs.\n",
				results.NbCAMBIBestEfforts)
		}
	}
	segmentQPmean, segmentQPstddev := results.GetMeanStdDev()
	fmt.Fprintf(bypass, "\tSegment QP mean is %s with a standard deviation of %s.\n",
		formatSearchFigure(segmentQPmean), formatSearchFigure(segmentQPstddev),
	)
	fmt.Fprintf(bypass, "\tWeighted global QP is %s.\n", formatSearchFigure(results.GlobalWeightedQP))
	segmentsNoun := "segments"
	if len(segmentsPaths) == 1 {
		segmentsNoun = "segment"
	}
	attemptsNoun, encodedFramesNoun, segmentsFramesNoun := "attempts", "frames", "frames"
	if results.TotalNbAttempts == 1 {
		attemptsNoun = "attempt"
	}
	if results.TotalEncodedFrames == 1 {
		encodedFramesNoun = "frame"
	}
	if results.TotalSegmentsFrames == 1 {
		segmentsFramesNoun = "frame"
	}
	// the verb follows the attempts, the possessive the segments
	verb, possessive := "were", "their"
	if results.TotalNbAttempts == 1 {
		verb = "was"
	}
	if len(segmentsPaths) == 1 {
		possessive = "its"
	}
	fmt.Fprintf(bypass, "\t%d encoding %s (for a total of %d encoded %s) %s necessary to encode %d %s (containing %d %s) to %s optimal QP.\n",
		results.TotalNbAttempts, attemptsNoun, results.TotalEncodedFrames, encodedFramesNoun, verb, len(segmentsPaths), segmentsNoun,
		results.TotalSegmentsFrames, segmentsFramesNoun, possessive,
	)
	fmt.Fprintf(bypass, "\tAttempts ratio: x%s\n", formatSearchFigure(float64(results.TotalNbAttempts)/float64(len(segmentsPaths))))
	fmt.Fprintf(bypass, "\tEncoded frames ratio: x%s\n", formatSearchFigure(float64(results.TotalEncodedFrames)/float64(results.TotalSegmentsFrames)))
	fmt.Fprintf(bypass, "\tSegments encoding QP search done in %s.\n", duration.Round(time.Second))
	// Merge encoded segments
	fmt.Fprintln(bypass, "Merging segments...")
	encodedSegmentsMerged = filepath.Join(workingDir, "encoded_segments_merged.mkv")
	start = time.Now()
	segmentsDurations, err := results.SegmentsDurations()
	if err != nil {
		err = fmt.Errorf("failed to compute the encoded segments durations: %w", err)
		return
	}
	// The encodes hold their video alone, each starting with its file whatever its segment holds
	// beside its video (see ffmpeg.HEVCLibx265EncodeQP): they are on one frame grid
	if err = liveConcat(ctx, workingDir, encodedSegmentsMerged, results.EncodedSegmentsPaths, segmentsDurations, results.FrameRate, false, 0,
		results.TotalSegmentsFrames, debug); err != nil {
		err = fmt.Errorf("failed to concat encoded segments: %w", err)
		return
	}
	duration = time.Since(start)
	fmt.Fprintf(bypass, "\tEncoded segments merged in %s.\n", duration.Round(time.Second))
	return
}

// formatSearchFigure prints a figure of the search summary (a mean, a standard
// deviation, a ratio) with two decimals, rounded to nearest. The division
// producing it leaves sixteen digits that are noise, and a fixed count lines
// the figures of several runs up: 44.00 says it is a mean, not a QP. Only the
// print is rounded, what the caches and the tags receive is the value itself.
func formatSearchFigure(v float64) string {
	return fmt.Sprintf("%.2f", v)
}
