package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/cunits/v3"
	"github.com/hekmon/liveprogress/v2"
	"github.com/urfave/cli/v3"
)

const encodeToFLACFlagName = "encode-to-flac"

var remuxCommand = &cli.Command{
	Name:     "remux",
	Aliases:  []string{"r"},
	Category: "Tooling",
	Usage:    "Replace the video track of a file with a new one without re-encoding",
	Description: "Takes the video stream from the new video file and copies the other streams\n" +
		"(audio, subtitles, attachments) from the original file into a new .mkv output.\n" +
		"The new video starts where the original's did against those streams.\n" +
		"The data streams of the original (a timecode track, for one), which Matroska can not\n" +
		"hold, are left out, on a line naming them. Subtitles in a codec Matroska can not hold\n" +
		"are converted to SubRip where that keeps their text (mov_text, EIA-608 closed captions),\n" +
		"and left out otherwise (TTML, DVB teletext), on a line naming them. Audio in a codec\n" +
		"Matroska can not hold is converted: the PCM of a Blu-ray or of a DVD to FLAC, without\n" +
		"loss, any other to FLAC or PCM holding what ffmpeg decodes of it. An audio track ffmpeg\n" +
		"can not decode either is left out with a warning, and one without a packet on a line. An\n" +
		"MPEG-PS original, and an MPEG-TS one with a stream whose packets are not met near its\n" +
		"start, is read once more whole first, for the audio that starts late in it.\n" +
		"A remux that fails leaves no output file.\n" +
		"The cover images of the original file are added to the output afterwards, as attachments,\n" +
		"with mkvpropedit, which is then required: each keeps the file name, MIME type and\n" +
		"description the original declares (an MP4 cover declares none: it is named cover.jpg,\n" +
		"cover.png or cover.bmp after its format). Those of the new video file are not copied.\n" +
		"The subtitles and the attachments of the original are first copied into a directory of\n" +
		"--tmp-dir, removed when the remux ends, for the remux to read each in step with the video.\n" +
		"The covers are copied into a directory of --tmp-dir, removed once they are added and\n" +
		"kept with --debug or when a cover was not added (not when the run is interrupted).\n" +
		"An interrupted run leaves no output file.\n" +
		"The output declares the color range, matrix, transfer and primaries of the new video,\n" +
		"which holds its pictures, and the original's video's only for what the new video\n" +
		"does not declare (the matrix only between two RGB or two YUV videos); each value\n" +
		"taken from the original is said on a line of its own.\n\n" +
		"This is the post-processing step used by the encode pipeline to graft an encoded video\n" +
		"back onto its source container.",
	Flags: []cli.Flag{
		&cli.BoolFlag{
			Name:     encodeToFLACFlagName,
			Aliases:  []string{"f"},
			Usage:    "Re-encode audio to FLAC (only if all tracks are PCM; otherwise copied, but for what Matroska can not hold)",
			Value:    false,
			OnlyOnce: true,
		},
		&cli.StringFlag{
			Name:     tmpDirFlagName,
			Aliases:  []string{"t"},
			Usage:    "Directory for temporary working files (the subtitles, attachments and covers of the original file)",
			Value:    os.TempDir(),
			OnlyOnce: true,
			// no validateTmpDir: it refuses the paths libvmaf can not open on Windows (non ASCII),
			// and remux runs no libvmaf; ffmpeg and mkvpropedit open such paths
			Category: "Directories",
		},
	},
	Arguments: []cli.Argument{
		&cli.StringArg{
			Name:      "original",
			UsageText: "<original file>",
		},
		&cli.StringArg{
			Name:      "newvideo",
			UsageText: "<new video file>",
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
		// Check arguments
		if cmd.Args().Len() != 3 {
			return ctx, errors.New("exactly three arguments are required: original file, new video file, and output file")
		}
		originalPath := cmd.Args().First()
		newVideoPath := cmd.Args().Get(1)
		outputPath := cmd.Args().Get(2)
		// Validate original file
		origInfo, err := os.Stat(originalPath)
		if err != nil {
			return ctx, fmt.Errorf("failed to access original file: %w", err)
		}
		if !origInfo.Mode().IsRegular() {
			return ctx, errors.New("original file must be a regular file")
		}
		// Validate new video file
		newInfo, err := os.Stat(newVideoPath)
		if err != nil {
			return ctx, fmt.Errorf("failed to access new video file: %w", err)
		}
		if !newInfo.Mode().IsRegular() {
			return ctx, errors.New("new video file must be a regular file")
		}
		// Prevent same-file inputs/outputs
		if originalPath == newVideoPath {
			return ctx, errors.New("original file and new video file must be different paths")
		}
		if originalPath == outputPath {
			return ctx, errors.New("original file and output file must be different paths")
		}
		if newVideoPath == outputPath {
			return ctx, errors.New("new video file and output file must be different paths")
		}
		// Validate output path
		if err := validateOutputPath(outputPath); err != nil {
			return ctx, err
		}
		// Validate new video file has a video stream
		newStats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{
			Path: newVideoPath,
		})
		if err != nil {
			return ctx, fmt.Errorf("failed to probe new video file: %w", err)
		}
		// its video, not a cover: the remux maps the video streams that are not attached pictures
		// (see ffmpeg.RemuxSwapVideo), and a file holding a cover alone failed inside ffmpeg on a
		// message naming neither
		if newStats.VideoTrackSkippingCovers() == nil {
			if newStats.VideoTrack() != nil {
				return ctx, errors.New("new video file has no video stream but an attached picture (a cover)")
			}
			return ctx, errors.New("new video file has no video stream")
		}
		// the covers of the original are added to the output by mkvpropedit (see addOriginalCovers):
		// checked before anything is written, as encode checks it
		origStats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{
			Path: originalPath,
		})
		if err != nil {
			return ctx, fmt.Errorf("failed to probe original file: %w", err)
		}
		// only the covers that will be attached: one declaring no MIME type is left out with a
		// warning (see addOriginalCovers), so it needs no mkvpropedit
		if covers := len(coversToAttach(&origStats)); covers > 0 {
			what, them := "an attached picture (a cover), which is", "it is"
			if covers > 1 {
				what, them = fmt.Sprintf("attached pictures (%d covers), which are", covers), "they are"
			}
			if err := checkMKVPropEdit(ctx); err != nil {
				return ctx, fmt.Errorf("the original file holds %s added to the output with mkvpropedit: %w", what, err)
			}
			// the directory the covers are copied into, checked before the remux writes the output:
			// found missing after it, the covers were left out with a warning and status 0. Its
			// existence alone: the flag takes any path (see its declaration). The path is said once:
			// the error of os.Stat names it again, so only its cause is kept
			tmpDir := cmd.String(tmpDirFlagName)
			info, err := os.Stat(tmpDir)
			if err == nil && !info.IsDir() {
				err = errors.New("not a directory")
			}
			if err != nil {
				var pathErr *fs.PathError
				if errors.As(err, &pathErr) {
					err = pathErr.Err
				}
				return ctx, fmt.Errorf("the original file holds %s copied into a temporary directory of --%s before %s added to the output, and %s can not be used: %w",
					what, tmpDirFlagName, them, shellescape.Quote(tmpDir), err)
			}
		}
		return ctx, nil
	},
	Action: func(ctx context.Context, cmd *cli.Command) (err error) {
		originalPath := cmd.StringArg("original")
		newVideoPath := cmd.StringArg("newvideo")
		outputPath := cmd.StringArg("output")

		// Start live progress
		if err = liveprogress.Start(); err != nil {
			return fmt.Errorf("failed to start live progress: %w", err)
		}
		defer liveprogress.Stop(false)
		bypass := liveprogress.Bypass()
		liveprogress.AddCustomLine(func() string { return "" }) // separate logs from live status updates

		// Probe original file for duration
		origStats, err := getStreamsInfos(ctx, originalPath, cmd.Bool(debugFlagName))
		if err != nil {
			return fmt.Errorf("failed to probe original file: %w", err)
		}

		// Determine FLAC encoding (only for PCM audio, like the encode pipeline)
		encodeToFlac := false
		if cmd.Bool(encodeToFLACFlagName) {
			encodeToFlac = AllAudioTracksPCM(origStats)
			if !encodeToFlac {
				// AllAudioTracksPCM is also false without any audio track: do not blame non PCM tracks then
				if hasAudioTracks(origStats) {
					fmt.Fprintf(bypass, "WARNING: --%s is set but not all audio tracks are PCM; copying audio instead\n", encodeToFLACFlagName)
				} else {
					fmt.Fprintf(bypass, "WARNING: --%s is set but the original file has no audio track; nothing to encode\n", encodeToFLACFlagName)
				}
			}
		}

		fmt.Fprintf(bypass, "Remuxing %s with video from %s into %s\n",
			shellescape.Quote(filepath.Base(originalPath)),
			shellescape.Quote(filepath.Base(newVideoPath)),
			shellescape.Quote(outputPath),
		)

		// Remux, the output removed when the run is interrupted from here on
		defer func() { removeInterruptedOutput(ctx, err, outputPath) }()
		start := time.Now()
		if err = liveRemuxSwapVideo(ctx, originalPath, newVideoPath, outputPath, cmd.String(tmpDirFlagName),
			encodeToFlac, nil, origStats.Format.Duration, "the new video",
			false, // any file: a declared rate does not prove a Matroska video constant, and clearing the durations could replace real ones
			cmd.Bool(debugFlagName)); err != nil {
			return fmt.Errorf("failed to remux: %w", err)
		}
		// the covers of the original, which the remux leaves out (see addOriginalCovers), before the
		// size of the output is read
		if len(ffmpeg.FileCovers(&origStats)) > 0 {
			if err = remuxOriginalCovers(ctx, &origStats, originalPath, outputPath,
				cmd.String(tmpDirFlagName), cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		duration := time.Since(start)

		// Report
		outputSize, sizeErr := getFileSize(outputPath)
		if sizeErr != nil {
			fmt.Fprintf(bypass, "WARNING: failed to get output file size: %s\n", sizeErr)
		}
		fmt.Fprintf(bypass, "\tRemuxed into %s (%s) in %s\n",
			shellescape.Quote(outputPath),
			cunits.ImportInBytes(float64(outputSize)),
			duration.Round(time.Second),
		)

		return
	},
}

// coversToAttach returns the covers of a file that addOriginalCovers attaches: those whose MIME
// type is known, the others being left out with a warning.
func coversToAttach(stats *ffmpeg.FFProbeStats) (covers []ffmpeg.Cover) {
	for _, cover := range ffmpeg.FileCovers(stats) {
		if cover.MIMEType != "" {
			covers = append(covers, cover)
		}
	}
	return
}

// remuxOriginalCovers adds the covers of the original file to the output of the remux command,
// extracting them into a temporary directory of tmpDir. The directory is removed silently when
// nothing was written in it; it is kept, and said so, with --debug, or when a cover was not added
// and the run was not interrupted, as concat keeps its own: what was extracted and the option file
// given to mkvpropedit are what tell why. err is returned only when ctx is cancelled (see
// addOriginalCovers), and a cancelled run removes its directory without --debug, as every command
// stopped by a signal does: what it left out is the signal's doing, not something to inspect.
//
// No directory is made when no cover is to be attached, every cover declaring no MIME type:
// addOriginalCovers then only warns of each, writing nothing, and the Before of the command checks
// --tmp-dir only for covers to attach (coversToAttach), so that a directory which can not be made
// would have been the warning in place of the cause, the MIME type.
func remuxOriginalCovers(ctx context.Context, original *ffmpeg.FFProbeStats, originalFile, outputFile,
	tmpDir string, debug bool) (err error) {
	if len(coversToAttach(original)) == 0 {
		_, err = addOriginalCovers(ctx, original, originalFile, outputFile, "", debug)
		return
	}
	bypass := liveprogress.Bypass()
	workingDir, err := createTempDir(tmpDir)
	if err != nil {
		fmt.Fprintf(bypass, "WARNING: the original file's covers were not added to the output: failed to create a temporary directory in %s: %s\n",
			shellescape.Quote(tmpDir), err)
		return nil
	}
	allAdded := false
	defer func() {
		if entries, readErr := os.ReadDir(workingDir); readErr == nil && len(entries) == 0 {
			if os.Remove(workingDir) == nil {
				return
			}
		}
		if debug || (!allAdded && ctx.Err() == nil) {
			fmt.Fprintf(bypass, "Temporary directory left for inspection: %s\n", shellescape.Quote(workingDir))
		} else {
			if removeErr := os.RemoveAll(workingDir); removeErr != nil {
				fmt.Fprintf(bypass, "Failed to delete temporary working directory %s: %s\n", shellescape.Quote(workingDir), removeErr)
			}
		}
	}()
	if debug {
		fmt.Fprintf(bypass, "DEBUG: Temporary directory created: %s\n", shellescape.Quote(workingDir))
	}
	allAdded, err = addOriginalCovers(ctx, original, originalFile, outputFile, workingDir, debug)
	return
}
