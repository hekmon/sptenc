package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/cunits/v3"
	"github.com/hekmon/liveprogress/v2"
	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/urfave/cli/v3"
)

var concatCommand = &cli.Command{
	Name:     "concat",
	Aliases:  []string{"c"},
	Category: "Tooling",
	Usage:    "Concatenate video files from a directory into a single file",
	Description: "Reads all video files (.mkv, .mp4) from the input directory, sorts them alphabetically, and\n" +
		"concatenates them into a single output file using ffmpeg's concat demuxer.\n\n" +
		"This is useful for merging segments produced by the split command without re-encoding.\n\n" +
		"THE FILES\n" +
		"The video of the files is written, nothing else: their audio, subtitle and other streams are not\n" +
		"copied. Take the audio from the original media file with the " + remuxCommand.Name + " command, after this one.\n" +
		"Their packets are copied as they are, so every file must declare what the first one declares: its\n" +
		"video codec, its picture size, its pixel format, its color range, matrix, primaries and transfer,\n" +
		"for files declaring the PQ transfer the mastering display and content light level each decodes\n" +
		"with and its Dolby Vision configuration record, and its frame rate. A file declaring anything else\n" +
		"is refused, naming both files and what each of them declares, and nothing is written: a stream\n" +
		"copy converts nothing, so there is no right output to make of files that differ, and the command\n" +
		"that converts is encode. An interlaced file, a file holding no video stream, and a file whose\n" +
		"video stream does not sit at the same index among its streams as the first file's, are refused as\n" +
		"well: the concat demuxer matches the streams of its files by index. Only what each file declares\n" +
		"is read, and the first frame of a PQ file: a file whose pictures do not match its declarations,\n" +
		"and a property changing inside a file, are not detected.\n\n" +
		"ORIGINAL FILE\n" +
		"--" + originalFileFlagName + " is optional, and without it the difference is minimal: give it the file the\n" +
		"segments were cut from if you want their timestamps exactly on its frames. Matroska stores the\n" +
		"frame duration in whole nanoseconds, and some frame rates come back from it approximated:\n" +
		"59.94 fps reads as 19001/317 instead of 60000/1001. Merged at that rate, the segments of a source\n" +
		"that was not a Matroska file have some frames about a millisecond off (one in 60 at 59.94 fps,\n" +
		"more over hours), far below anything anyone can see or hear. With the original file its exact\n" +
		"rate is used instead: only its frame rate is read, and it must be the segments' one up to that\n" +
		"rounding.",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:     originalFileFlagName,
			Aliases:  []string{"f"},
			Usage:    "Original media file the segments were cut from, for their exact frame rate (optional, see ORIGINAL FILE)",
			OnlyOnce: true,
		},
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
	},
	Arguments: []cli.Argument{
		&cli.StringArg{
			Name:      "inputdir",
			UsageText: "<input directory>",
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
		if cmd.Args().Len() != 2 {
			return ctx, errors.New("exactly two arguments are required: input directory and output file")
		}
		inputDir := cmd.Args().First()
		outputPath := cmd.Args().Get(1)
		fileInfos, err := os.Stat(inputDir)
		if err != nil {
			return ctx, fmt.Errorf("failed to access input path: %w", err)
		}
		if !fileInfos.IsDir() {
			return ctx, errors.New("input path must be a directory")
		}
		// Validate output path
		if err := validateOutputPath(outputPath); err != nil {
			return ctx, err
		}
		if inputDir == outputPath {
			return ctx, errors.New("input directory and output file must be different paths")
		}
		// Validate the original file, when given
		if originalPath := cmd.String(originalFileFlagName); originalPath != "" {
			originalInfos, err := os.Stat(originalPath)
			if err != nil {
				return ctx, fmt.Errorf("failed to access the original file: %w", err)
			}
			if !originalInfos.Mode().IsRegular() {
				return ctx, errors.New("the original file must be a regular file")
			}
		}
		return ctx, nil
	},
	Action: func(ctx context.Context, cmd *cli.Command) (err error) {
		/*
			Prepare
		*/
		inputDir := cmd.StringArg("inputdir")
		outputPath := cmd.StringArg("output")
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
			// Nothing is written in the working directory before the merge, so a run that stops
			// on its files leaves it empty: an empty directory holds nothing to inspect, and
			// saying it is left for inspection sends the user to look at nothing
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

		/*
			Execute
		*/

		fmt.Fprintf(bypass, "Concatenating video files from %s\n",
			shellescape.Quote(inputDir),
		)

		// get segments
		segmentsPaths, err := getSegmentsFromDir(inputDir)
		if err != nil {
			return fmt.Errorf("failed to get segments from directory: %w", err)
		}
		if len(segmentsPaths) == 0 {
			return errors.New("no video files found in input directory")
		}

		// With the original file, its frame rate: exact where the files may declare Matroska's
		// approximation of it (see ORIGINAL FILE in the description)
		var originalFrameRate string
		if originalPath := cmd.String(originalFileFlagName); originalPath != "" {
			originalStats, probeErr := getStreamsInfos(ctx, originalPath, cmd.Bool(debugFlagName))
			if probeErr != nil {
				return fmt.Errorf("failed to probe the original file: %w", probeErr)
			}
			// its video, not a cover listed before it (see ffmpeg.FFProbeStats.VideoTrackSkippingCovers)
			originalVideoStream := originalStats.VideoTrackSkippingCovers()
			if originalVideoStream == nil {
				return errors.New("no video stream found in the original file" + onlyCovers(originalStats))
			}
			originalFrameRate = originalVideoStream.RFrameRate
		}

		// Calculate total duration and size
		// The concat demuxer places each file at the end of the previous one, and takes
		// that end from the duration the container declares, rounded to its time base: the
		// rounding adds up at every boundary (see ffmpeg.GenerateConcatList). Give it the
		// exact duration of every file instead: its number of video packets (one per frame)
		// at its frame rate. The whole file is read for that, no frame is decoded.
		var (
			fileInfo          os.FileInfo
			totalSize         int64
			totalDuration     time.Duration
			segmentsDurations = make([]time.Duration, len(segmentsPaths))
			segmentsStats     = make([]ffmpeg.FFProbeStats, len(segmentsPaths))
			firstVideoStream  *ffmpeg.FFProbeBinaryStream // the video stream of the first file
			otherStreams      bool                        // a file holds a stream that will not be copied
		)
		// the first frame of a PQ file, read once per file whatever the number of comparisons it
		// takes part in (see concatSameDeclarations)
		firstFrames := concatFirstFrames(cmd.Bool(debugFlagName))
		fmt.Fprintln(bypass, "Counting the frames of each file...")
		for i, path := range segmentsPaths {
			if fileInfo, err = os.Stat(path); err != nil {
				err = fmt.Errorf("failed to access %s: %w", shellescape.Quote(path), err)
				return
			}
			totalSize += fileInfo.Size()
			stats, probeErr := countStreamsPackets(ctx, path, cmd.Bool(debugFlagName))
			if probeErr != nil {
				return fmt.Errorf("failed to probe %s: %w", shellescape.Quote(filepath.Base(path)), probeErr)
			}
			segmentsStats[i] = stats
			videoStream := stats.VideoTrackSkippingCovers()
			if videoStream == nil {
				return fmt.Errorf("no video stream found in %s%s", shellescape.Quote(filepath.Base(path)), onlyCovers(stats))
			}
			// One stream of each file is written, its first video stream that is not a cover:
			// every other stream it holds is left behind, a second video stream, a cover and
			// its audio alike
			for _, stream := range stats.Streams {
				if stream != videoStream {
					otherStreams = true
					break
				}
			}
			fileFrameRate := videoStream.RFrameRate
			if originalFrameRate != "" {
				// the original's rate goes second: the tolerance of core.SameFrameRate is
				// relative to its second argument, and the original is the reference here,
				// every file being compared against it
				same, sameErr := core.SameFrameRate(fileFrameRate, originalFrameRate)
				if sameErr != nil {
					return fmt.Errorf("failed to compare the frame rate of %s with the original file's: %w",
						shellescape.Quote(filepath.Base(path)), sameErr)
				}
				if !same {
					return fmt.Errorf("%s declares a frame rate of %s, not the original file's %s",
						shellescape.Quote(filepath.Base(path)), fileFrameRate, originalFrameRate)
				}
				fileFrameRate = originalFrameRate
			}
			// Every file declares what the first one declares: their packets are copied as they
			// are, and the output declares the first file's properties for all of them (see
			// concatSameDeclarations)
			if i == 0 {
				firstVideoStream = videoStream
			} else if err = concatSameDeclarations(ctx, path, segmentsPaths[0], videoStream, firstVideoStream, firstFrames); err != nil {
				return
			}
			// The scan type of every file, the first one included: one wording covers every
			// position, and nothing else reads it here
			if interlaced := checkProgressive(videoStream); interlaced != nil {
				return fmt.Errorf("%s: %w", shellescape.Quote(filepath.Base(path)), interlaced)
			}
			if segmentsDurations[i], err = core.FramesDuration(videoStream.NbReadPackets, fileFrameRate); err != nil {
				return fmt.Errorf("failed to compute the duration of %s: %w", shellescape.Quote(filepath.Base(path)), err)
			}
			totalDuration += segmentsDurations[i]
			if cmd.Bool(debugFlagName) {
				framesNoun := "frames"
				if videoStream.NbReadPackets == 1 {
					framesNoun = "frame"
				}
				fmt.Fprintf(bypass, "DEBUG: %s %d %s at %s fps, %s (%s), container declares %s\n",
					shellescape.Quote(path), videoStream.NbReadPackets, framesNoun, fileFrameRate,
					segmentsDurations[i], cunits.ImportInBytes(float64(fileInfo.Size())),
					stats.Format.Duration,
				)
			}
		}
		filesNoun := "files"
		if len(segmentsPaths) == 1 {
			filesNoun = "file"
		}
		fmt.Fprintf(bypass, "\t%d video %s with a total duration of %s and a total size of %s\n",
			len(segmentsPaths), filesNoun, totalDuration.Round(time.Millisecond), cunits.ImportInBytes(float64(totalSize)),
		)
		// One video stream is written: a user whose files carry audio, subtitles or a second
		// video stream is told where it went, rather than finding it missing from the output
		if otherStreams {
			fmt.Fprintf(bypass, "\tThe video of the files is written, nothing else: their audio, subtitle and other streams, a second video stream included, are not copied (take the audio from the original media file with the %s command, after this one)\n",
				remuxCommand.Name,
			)
		}
		// The video timestamps are snapped to the frame grid when the files allow it
		frameRate, whyNotSnapped := concatSnapFrameRate(segmentsPaths, segmentsStats, originalFrameRate)
		if whyNotSnapped != "" {
			fmt.Fprintf(bypass, "\tVideo timestamps not snapped to a frame grid: %s\n", whyNotSnapped)
		} else if originalFrameRate == "" {
			if usualRate, found := matroskaApproximatedRate(frameRate); found {
				fmt.Fprintf(bypass, "\tThe files declare %s fps, which is %s fps up to Matroska's rounding: if they come from a %s fps file that is not Matroska, --%s puts their timestamps exactly on its frames (without it, some frames are about a millisecond off)\n",
					frameRate, usualRate, usualRate, originalFileFlagName)
			}
		}

		// concat
		start := time.Now()
		// the index of the first file's video, which every file shares (see concatSameDeclarations)
		if err = liveConcatDuration(ctx, workingDir, outputPath, segmentsPaths, segmentsDurations, frameRate,
			firstVideoStream.Index, totalDuration, cmd.Bool(debugFlagName)); err != nil {
			return fmt.Errorf("failed to concatenate segments: %w", err)
		}
		duration := time.Since(start)

		// report
		var outputSizeStr string
		outputSize, sizeErr := getFileSize(outputPath)
		if sizeErr != nil {
			fmt.Fprintf(bypass, "WARNING: failed to get output file size: %s\n", sizeErr)
		} else {
			outputSizeStr = fmt.Sprintf(" (%s)", cunits.ImportInBytes(float64(outputSize)))
		}
		fmt.Fprintf(bypass, "\tConcatenated %d %s into %s%s in %s\n",
			len(segmentsPaths), filesNoun, shellescape.Quote(outputPath), outputSizeStr, duration.Round(time.Second),
		)

		return
	},
}

// concatSameDeclarations compares what a file declares with what the first file of the directory
// declares, and returns why the two can not be concatenated, nil when they agree: the index of its
// video stream among its streams, its video codec, its picture size, its pixel format, its color
// range, matrix, primaries and transfer, the HDR metadata of files declaring the PQ transfer (the
// mastering display and the content light level each file decodes with, and a Dolby Vision
// configuration record), and its frame rate. video and first are the first video stream of each
// file, path and firstPath their paths. Nothing is decoded but the first frame of a PQ file, given by
// firstFrame (see concatFirstFrames), once the comparisons before the HDR metadata have passed: an
// SDR file is compared on what its stream declares alone.
//
// # WHY EVERY FILE MUST DECLARE WHAT THE FIRST ONE DECLARES
//
// The command copies the packets of its files as they are and writes one video track, which
// carries one value of each property: the first file's, the concat demuxer taking them from its
// first input. A file declaring anything else is written under the first file's declaration, and
// until this check every such difference was merged with status 0, no warning and no error line,
// measured on three synthetic files per case: the odd file's declaration simply lost (the color
// range, the matrix, the primaries, the transfer, the field order: the same pictures read another
// way), its pictures garbage (the picture size, the pixel format, the chroma subsampling), or its
// packets never decoded at all (the codec). The odd file placed first damages two thirds of the
// output instead of one. A stream copy converts nothing, so there is no right output to make of
// files that differ: the command that converts is encode. Hence a refusal, before anything is
// written.
//
// The refusal names both files and what each declares: a directory whose first file is the odd one
// is refused on the second file, which is the first that differs from the reference, and naming
// that one alone would point at the wrong file.
//
// # WHY THE VIDEO STREAM MUST SIT AT THE SAME INDEX
//
// The concat demuxer matches the streams of its files by their index, and the output's streams are
// the first file's: a file whose video is its second stream, among files whose video is their
// first, has its other stream poured into the output's video track and its video left out. Mapping
// the first video stream does not save it, that mapping taking the stream of the demuxer's output
// and not of each file. Measured on two files of 12 video frames and 24 audio packets each, one
// holding its video first and the other its audio first: the merge exited 0 and wrote one video
// track of 36 packets, the first file's 12 video packets then the second file's 24 audio packets,
// 11 of its timestamps carried by two packets each, and decoding it gave the first file's 12
// frames and no others, on 36 error lines of which 11 read "Invalid data found" and 24 "slice
// count 0 is invalid". Hence the index of the video stream is compared before anything it
// declares: a file whose video is not where the first file's is makes every other comparison
// meaningless.
//
// Equivalent labels are equal, as the rest of the code reads them: unknown and reserved mean "not
// declared" (see declaredColors), a missing range is limited (see rangeOrLimited), smpte170m and
// bt470bg are the same matrix (see sameMatrix). For the matrix, the primaries and the transfer
// "not declared" stays a value of its own: what a decoder assumes for an undeclared matrix is not
// ffmpeg's rule alone.
//
// # WHY THE CHROMA LOCATION IS COMPARED
//
// The chroma location says where the chroma samples of subsampled pictures sit against their luma,
// and the output declares the first file's for every frame, Matroska's ChromaSiting for FFV1 files
// and the first file's parameter sets for HEVC ones. Measured on three files of 24 frames of 320x192
// 4:2:0, cut from one 4:4:4 clip subsampled with the left location for the first and the third and
// with the center or the top left one for the second, each declaring its own, as FFV1 and as their
// libx265 encodes, with ffmpeg's master build of 2026-12 (N-130592) and 9.0.2: status 0, no warning,
// the output declaring left for its 72 frames and its odd third identical to its file relabelled
// alike, but against it read as each declares it, the chroma upsampled from its location by the
// master build's scaler, at 35.20 and 35.21 dB (center, FFV1 and HEVC) and 38.20 and 38.52 dB (top
// left); with the center FFV1 file first, the output declared center and its two other thirds came
// out at 35.62 and 35.32 dB (BENCHMARKS.md,
// Files of a concat declaring another chroma location). It is compared after the transfer, along
// the axes the pixel format subsamples alone (see sameChromaLocation: 4:2:2 left and topleft are the
// same pictures), "not declared" a value of its own: see probePreSplitSegments, WHY ANOTHER CHROMA
// LOCATION IS REFUSED.
//
// # WHY THE HDR METADATA OF PQ FILES ARE COMPARED, AS EACH FILE DECODES THEM
//
// The output's container declares the first file's mastering display, light level and Dolby Vision
// configuration record, and a decoded frame takes its container's values where its bitstream holds
// none (see ffmpeg.FirstFrameSideData), while values held in the bitstream (an HEVC SEI) travel with
// their packets. Measured on 64x64 PQ files of 12 frames (ffmpeg's master build of 2026-12,
// N-130592), merged by this command when it compared what their streams declare alone:
//   - Two FFV1 files declaring a mastering display and a light level in their Matroska colour, of
//     1000 and of 4000 cd/m²: status 0, the output's stream declaring 1000 and its 24 frames decoded
//     with 1000, the second file's 4000 lost.
//   - Two libx265 files holding 1000 and 4000 in their SEI alone, their streams declaring none:
//     status 0, 12 frames of each under a stream declaring none.
//   - A libx265 file holding 1000 in its SEI alone, then one holding none anywhere: status 0, and the
//     24 frames of the output decoded with 1000, the second file's frames, which decode with none
//     alone, taking the first file's SEI across the join (ffmpeg's HEVC decoder).
//   - A libx265 file given 1000 as an input option, its stream declaring 1000 and its first frame
//     decoding with 1000, then one holding 1000 in its SEI alone: refused, the second file's stream
//     declaring none, where the merge, compared as below, writes 24 frames decoding with 1000 under
//     a container declaring 1000, every frame as its file decodes it alone.
//
// So what is compared is what each file decodes as, its first keyframe's values then its stream's
// (see ffmpeg.FrameThenStream), as the pre-split chain compares its segments (see
// probePreSplitSegments): files that decode alike keep their values in the merge, the first file's
// container being true of all of them. The refusal says where each file holds the value it decodes
// with, on its first frame or in its stream. That costs one ffprobe start decoding one frame per PQ
// file, the first file's read once: 0.03 s for a libx265 file of 48 frames of 3840x2160 (the same
// build, a Ryzen 9 9950X3D under WSL2, the file in the page cache).
//
// The configuration record is compared on its profile and the compatibility of its base layer: the
// output carries the first file's record, which describes the whole stream (a profile 7 record
// describes an enhancement layer that a profile 8 file does not have). An RPU and HDR10+ are not
// compared: they travel with the packets of each frame.
//
// One rule on the whole pixel format, not on the bit depth alone: ffprobe gives no bit depth for
// HEVC, and a rule on the depth alone would accept yuv422p10le among yuv420p10le, which corrupts
// the output the same way. RGB against YUV needs no step of its own, as it has in a pre-split
// directory (see probePreSplitSegments): this command writes no master, so the difference is a
// pixel format difference and nothing else.
//
// # EDGE CASES
//
//   - A comparison is off when the first file's own value is missing, the first file being the
//     only reference: the later files are then not compared with each other either. A later file
//     whose value is missing while the first declares one is a difference, and the refusal says
//     that file declares none.
//   - The frame rate is compared between the files whether or not the original file is given: two
//     files may both be at the original's rate up to Matroska's rounding without being at each
//     other's. The original's own comparison stays where it is, before this one, so that a run
//     given it keeps that message.
//   - A frame rate that can not be read is refused, as a difference is: nothing can be said of
//     the file's duration either.
//   - Two files declaring the same properties can still hold parameter sets (SPS/PPS) that
//     disagree, and nothing here would show it: no packet is read but the first frame of a PQ file.
//   - A file holding more than one video stream is compared on its first that is not a cover,
//     which is the one the output holds, the mapping taking the stream at its index (see
//     ffmpeg.ConcatConfig.VideoStreamIndex): its other video streams, its covers included, are left
//     behind like its audio, and the line naming the streams that are not copied says so.
func concatSameDeclarations(ctx context.Context, path, firstPath string, video, first *ffmpeg.FFProbeBinaryStream,
	firstFrame func(ctx context.Context, path string) (ffmpeg.FFProbeFrame, error)) error {
	var (
		name        = shellescape.Quote(filepath.Base(path))
		firstName   = shellescape.Quote(filepath.Base(firstPath))
		colors      = declaredColors(video)
		firstColors = declaredColors(first)
	)
	sameRate, rateErr := core.SameFrameRate(video.RFrameRate, first.RFrameRate)
	// how the value of a property reads in a sentence, an absent one included: "hevc video",
	// "no video codec", "64x64 pictures", "the bt709 matrix", "no matrix"
	codec := func(value ffmpeg.CodecName) string {
		if value == "" {
			return "no video codec"
		}
		return string(value) + " video"
	}
	pictures := func(value string) string {
		if value == "" {
			return "no pixel format"
		}
		return value + " pictures"
	}
	size := func(stream *ffmpeg.FFProbeBinaryStream) string {
		if stream.Width <= 0 || stream.Height <= 0 {
			return "no picture size"
		}
		return fmt.Sprintf("%dx%d pictures", stream.Width, stream.Height)
	}
	declares := func(property, value string) string {
		if value == "" {
			return "no " + property
		}
		return describeColor(property, value)
	}
	switch {
	case video.Index != first.Index:
		return fmt.Errorf("%s holds its video as stream %d where %s holds its video as stream %d: the files of a directory must all hold their video at the same index, the concat demuxer matching the streams of its files by index",
			name, video.Index, firstName, first.Index)
	case first.CodecName != "" && video.CodecName != first.CodecName:
		return fmt.Errorf("%s holds %s where %s holds %s: the files of a directory must all hold the same video codec",
			name, codec(video.CodecName), firstName, codec(first.CodecName))
	case first.Width > 0 && first.Height > 0 && (video.Width != first.Width || video.Height != first.Height):
		return fmt.Errorf("%s holds %s where %s holds %s: the files of a directory must all have the same picture size",
			name, size(video), firstName, size(first))
	case first.PixFmt != "" && video.PixFmt != first.PixFmt:
		return fmt.Errorf("%s holds %s where %s holds %s: the files of a directory must all hold the same pixel format",
			name, pictures(video.PixFmt), firstName, pictures(first.PixFmt))
	// the values compared are the ranges the two files are read in, the message the ranges they
	// declare: a file declaring none is not said to declare tv, and how such a file is read is
	// told only where one of the two is in that case
	case rangeOrLimited(colors.Range) != rangeOrLimited(firstColors.Range):
		read := ""
		if colors.Range == "" || firstColors.Range == "" {
			read = ", a file declaring none being read as limited (tv)"
		}
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same color range%s",
			name, declares("color range", colors.Range), firstName, declares("color range", firstColors.Range), read)
	case !sameMatrix(colors.Matrix, firstColors.Matrix):
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same matrix",
			name, declares("matrix", colors.Matrix), firstName, declares("matrix", firstColors.Matrix))
	case colors.Primaries != firstColors.Primaries:
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same primaries",
			name, declares("primaries", colors.Primaries), firstName, declares("primaries", firstColors.Primaries))
	case colors.Transfer != firstColors.Transfer:
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same transfer",
			name, declares("transfer", colors.Transfer), firstName, declares("transfer", firstColors.Transfer))
	// every file holds the first one's pixel format by now: the chroma location of pictures whose
	// chroma is subsampled (see WHY THE CHROMA LOCATION IS COMPARED)
	case !sameChromaLocation(declaredChromaLocation(video), declaredChromaLocation(first), first.PixFmt):
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same chroma location",
			name, declares("chroma location", declaredChromaLocation(video)), firstName, declares("chroma location", declaredChromaLocation(first)))
	// every file declares the first one's transfer by now: the HDR metadata of PQ files (see WHY THE
	// HDR METADATA OF PQ FILES ARE COMPARED, AS EACH FILE DECODES THEM), an SDR file being compared
	// as it always was
	case firstColors.Transfer == "smpte2084":
		if err := concatHDRDifference(ctx, path, firstPath, video, first, firstFrame); err != nil {
			return err
		}
	}
	switch {
	case rateErr != nil:
		return fmt.Errorf("can not compare the frame rate of %s with %s's: %w", name, firstName, rateErr)
	case !sameRate:
		return fmt.Errorf("%s is at %s fps where %s is at %s fps: the files of a directory must all be at the same frame rate",
			name, video.RFrameRate, firstName, first.RFrameRate)
	}
	return nil
}

// concatHDRDifference returns why a PQ file (path, its video stream video) can not be concatenated
// with the first file (firstPath, first), nil when they decode with the same HDR metadata: the
// mastering display and the content light level each decodes with, its first frame's then its
// stream's (see fileHDR), and the Dolby Vision configuration record its stream declares, on its
// presence, its profile and the compatibility of its base layer. The first frame of each file is
// given by firstFrame. See concatSameDeclarations, WHY THE HDR METADATA OF PQ FILES ARE COMPARED, AS
// EACH FILE DECODES THEM. A read ended by the cancellation of the run returns its error as it is,
// not as a file whose metadata can not be read (see countCancelled).
func concatHDRDifference(ctx context.Context, path, firstPath string, video, first *ffmpeg.FFProbeBinaryStream,
	firstFrame func(ctx context.Context, path string) (ffmpeg.FFProbeFrame, error)) error {
	name, firstName := shellescape.Quote(filepath.Base(path)), shellescape.Quote(filepath.Base(firstPath))
	read := func(path, name string, video *ffmpeg.FFProbeBinaryStream) (fileHDR, error) {
		file, err := readFileHDR(ctx, video, func(ctx context.Context) (ffmpeg.FFProbeFrame, error) {
			return firstFrame(ctx, path)
		})
		if err != nil && !countCancelled(ctx, err) {
			err = fmt.Errorf("can not read the HDR metadata of %s, which is compared with the other files': %w", name, err)
		}
		return file, err
	}
	firstFile, err := read(firstPath, firstName, first)
	if err != nil {
		return err
	}
	file, err := read(path, name, video)
	if err != nil {
		return err
	}
	decoded, firstDecoded := file.decoded(), firstFile.decoded()
	switch {
	case !decoded.MasteringDisplay.Equal(firstDecoded.MasteringDisplay):
		return fmt.Errorf("%s holds %s where %s holds %s: the files of a directory must all decode with the same mastering display",
			name, heldMasteringDisplay(file), firstName, heldMasteringDisplay(firstFile))
	case !decoded.LightLevel.Equal(firstDecoded.LightLevel):
		return fmt.Errorf("%s holds %s where %s holds %s: the files of a directory must all decode with the same content light level",
			name, heldLightLevel(file), firstName, heldLightLevel(firstFile))
	case (decoded.DolbyVision != nil) != (firstDecoded.DolbyVision != nil) || !sameDolbyVisionRecord(decoded.DolbyVision, firstDecoded.DolbyVision):
		record := func(record *ffmpeg.DolbyVisionRecord) string {
			if record == nil {
				return "no Dolby Vision configuration record"
			}
			return fmt.Sprintf("a Dolby Vision configuration record of profile %d, compatibility %d", record.Profile, record.BLCompatibilityID)
		}
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same Dolby Vision profile and compatibility, or no record",
			name, record(decoded.DolbyVision), firstName, record(firstDecoded.DolbyVision))
	}
	return nil
}

// heldMasteringDisplay gives how the mastering display a file decodes with reads in a sentence, with
// where the file holds it (see heldWhere): "the mastering display R(0.68,0.32) … L(1000,0.005) (on
// its first frame, its stream declaring none)".
func heldMasteringDisplay(file fileHDR) string {
	frame, stream := file.frame.MasteringDisplay, file.stream.MasteringDisplay
	return declaresMasteringDisplay(file.decoded().MasteringDisplay) + " " + heldWhere(frame.None(), stream.None(), frame.Equal(stream))
}

// heldLightLevel gives how the content light level a file decodes with reads in a sentence, with
// where the file holds it (see heldWhere).
func heldLightLevel(file fileHDR) string {
	frame, stream := file.frame.LightLevel, file.stream.LightLevel
	return declaresLightLevel(file.decoded().LightLevel) + " " + heldWhere(frame.None(), stream.None(), frame.Equal(stream))
}

// heldWhere says where a file holds the value of one kind it decodes with: on its first frame
// (frameNone false), in its stream (streamNone false), both holding the same value (same) or not.
// The first frame's value is the one it decodes with (see ffmpeg.FrameThenStream).
func heldWhere(frameNone, streamNone, same bool) string {
	switch {
	case frameNone && streamNone:
		return "(neither on its first frame nor in its stream)"
	case frameNone:
		return "(in its stream, its first frame holding none)"
	case streamNone:
		return "(on its first frame, its stream declaring none)"
	case same:
		return "(on its first frame and in its stream)"
	}
	return "(on its first frame, its stream declaring another)"
}

// concatFirstFrames returns the reader of the first frame of the files of a concat run (see
// firstFrameSideData), its command line printed with debug: each file is read once, the first file
// being compared with every other one. Not safe for concurrent use: the files are compared one
// after the other.
func concatFirstFrames(debug bool) func(ctx context.Context, path string) (ffmpeg.FFProbeFrame, error) {
	readers := map[string]func(context.Context) (ffmpeg.FFProbeFrame, error){}
	return func(ctx context.Context, path string) (ffmpeg.FFProbeFrame, error) {
		read, found := readers[path]
		if !found {
			read = readOnce(firstFrameSideData(path, debug))
			readers[path] = read
		}
		return read(ctx)
	}
}

// concatSnapFrameRate returns the frame rate the video timestamps of files concatenated in
// that order can be snapped to (see ffmpeg.Concat), or why they can not be. With the frame
// rate of the original file (empty without it), every file has been checked to be at it up to
// Matroska's rounding (core.SameFrameRate): the snap uses it, whatever approximation of it the
// files declare.
//
// # WHY THE CONCAT COMMAND DOES NOT ALWAYS SNAP
//
// The snap moves every video frame onto one frame grid, counted from the first video
// timestamp of the output. The encodes of the pipeline are on one: at the same frame rate,
// their video alone, each starting with it whatever its segment holds (see
// ffmpeg.HEVCLibx265EncodeQP). The concat command is given any files, and for two kinds of them
// the snap corrupts the output instead of fixing it (both measured):
//   - Files at different frame rates have no grid in common: a 23.976 fps file followed by a
//     25 fps one got frames sharing the same timestamp.
//   - Files whose videos do not start as long after their file are placed by their first
//     stream, each video off the grid of the first by the difference: a video starting 22 ms
//     after its audio, between two files starting with their video, got a timestamp shared by
//     two frames, and frames of 0 to 83 ms.
//
// Such files are merged as the demuxer places them, as before the snap existed: frames up to
// 1 ms off, and where the gaps differ, the frames at the joins lasting what the gaps make them
// (21 to 63 ms in that example).
//
// # WHY THE SAME GAP, NOT NO GAP
//
// Files were refused the snap as soon as the video of one started after its file: the grid was
// counted from 0, and a video starting 22 ms after its audio was moved by up to half a frame
// against it. It is counted from the first video timestamp now (see ffmpeg's frameGridSnap),
// which only needs every video to start as long after its file: three segments whose video
// starts 22 ms after their audio came out with frames of 41 to 42 ms, their video still 22 ms
// after the audio, where the merge without the snap left frames of 41 to 43 ms.
//
// The gap is the one ffprobe tells, the start of the video less the start of the file: it is
// what the demuxer places a file with. The first packet of an audio stream sitting before 0, by
// the delay of its encoder (AAC, AC-3), is not part of it and needs no check: segments with AAC
// and with FLAC audio mixed in one list came out on one grid.
//
// # EDGE CASES
//
//   - A start time ffprobe can not give (N/A) can not be compared: no snap.
//   - A file whose frames do not follow its declared frame rate is not detected, no frame is
//     decoded here. Its duration is already wrong in that case: it is computed from its
//     number of frames and its declared frame rate.
func concatSnapFrameRate(paths []string, stats []ffmpeg.FFProbeStats, originalFrameRate string) (frameRate, whyNot string) {
	frameRate = originalFrameRate
	var firstGap time.Duration
	seconds := func(gap time.Duration) string {
		return strconv.FormatFloat(gap.Seconds(), 'f', 6, 64)
	}
	for i := range stats {
		name := shellescape.Quote(filepath.Base(paths[i]))
		videoStream := stats[i].VideoTrackSkippingCovers()
		if videoStream == nil {
			return "", fmt.Sprintf("%s has no video stream", name)
		}
		if originalFrameRate == "" { // otherwise checked against the original's while counting the frames
			if i == 0 {
				frameRate = videoStream.RFrameRate
			} else if videoStream.RFrameRate != frameRate {
				return "", fmt.Sprintf("%s is at %s fps, %s at %s fps",
					shellescape.Quote(filepath.Base(paths[0])), frameRate, name, videoStream.RFrameRate)
			}
		}
		gap, known := stats[i].VideoStartInFile()
		if !known {
			var fileStart string
			if stats[i].Format != nil {
				fileStart = stats[i].Format.StartTime
			}
			return "", fmt.Sprintf("%s does not tell where its video starts in it (the video at %q, the file at %q)",
				name, videoStream.StartTime, fileStart)
		}
		if i == 0 {
			firstGap = gap
		} else if gap != firstGap {
			return "", fmt.Sprintf("the video of %s starts %s s after its file, the video of %s %s s after its own",
				name, seconds(gap), shellescape.Quote(filepath.Base(paths[0])), seconds(firstGap))
		}
	}
	return
}

// matroskaApproximatedRate returns the usual frame rate that frameRate is up to Matroska's
// rounding without being it, if any: 60000/1001 for 19001/317. The usual rates are the whole
// ones and the multiples of 1000/1001, up to 1000 fps: they are at least 1000/1001 apart, so
// at most one of them is within the rounding of any rate (see core.SameFrameRate). Nothing is
// decided on it: it only tells the user that --original-file can make the timestamps exact.
func matroskaApproximatedRate(frameRate string) (usualRate string, found bool) {
	declared, ok := new(big.Rat).SetString(frameRate)
	if !ok || declared.Sign() <= 0 {
		return "", false
	}
	for n := int64(1); n <= 1000; n++ {
		for _, usual := range []*big.Rat{big.NewRat(n, 1), big.NewRat(n*1000, 1001)} {
			if same, _ := core.SameFrameRate(usual.RatString(), frameRate); same {
				return usual.RatString(), usual.Cmp(declared) != 0
			}
		}
	}
	return "", false
}
