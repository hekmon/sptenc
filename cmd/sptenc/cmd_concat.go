package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
		"The frames of each file follow those of the file before it, one frame apart at the frame rate the\n" +
		"files declare, whatever streams the files hold beside their video.\n" +
		"Their packets are copied as they are, so every file must declare what the first one declares: its\n" +
		"video codec, its picture size, its pixel format, the crop and the rotation its container declares (by\n" +
		"the pictures they leave), its color range, matrix, primaries and transfer,\n" +
		"its chroma location where its pixel format subsamples the chroma, for files declaring the PQ\n" +
		"transfer the mastering display and content light level each decodes with and its Dolby Vision\n" +
		"configuration record, its frame rate, and the time base its video counts its timestamps in (the\n" +
		"concat demuxer reads every file's in the first file's). A file declaring anything else is refused,\n" +
		"naming both files and what each of them declares, and nothing is written: a stream copy converts\n" +
		"nothing, so there is no right output to make of files that differ, and the command that converts is\n" +
		"encode. An interlaced file, a file holding no video stream, and a file whose video stream does not\n" +
		"sit at the same index among its streams as the first file's, are refused as well: the concat demuxer\n" +
		"matches the streams of its files by index. So are a file after the first whose video does not start\n" +
		"on a keyframe, as a stream copy cut between two keyframes starts, its first packets being decoded\n" +
		"against the pictures of the file before it, and a file holding video packets without a presentation\n" +
		"timestamp, as Matroska leaves the leading pictures of a stream copy cut with -reset_timestamps 1,\n" +
		"which the concat can not place. So is a file whose pictures do not lie a frame apart, each file being\n" +
		"given the time of as many frames as it holds pictures: a file missing a picture between two others, as\n" +
		"a stream copy cut with -t can leave one out; a file holding pictures at one time or a tick apart, as\n" +
		"ffmpeg writes the leading pictures of an open-GOP HEVC picture it cuts with -ss before -i, or remuxes\n" +
		"from Matroska segments cut with -reset_timestamps 1; a file of a variable frame rate; and an MP4 file\n" +
		"cut with -ss before -i and -c copy within the last millisecond of a picture: cut it again, a\n" +
		"millisecond earlier or later, or with -ss after -i. So are an MP4 file whose edit list hides video\n" +
		"packets after its last picture, as an edit list trimming a file at its end without re-encoding does,\n" +
		"the concat writing every packet of a file, and an MP4 file whose edit list holds several edits moving\n" +
		"its packets by different times. So is a file whose video starts so long after its audio, or after 0,\n" +
		"that it would have to start before the first file for its video to follow the files before it: merge\n" +
		"copies of every file's video alone, brought to 0, as the refusal says. So is a file holding other codec\n" +
		"headers than the first one, what its container holds of its encoder's settings apart from its\n" +
		"packets, as the same encoder run with other settings writes: the output holds the first file's, and\n" +
		"decodes every packet with them. AV1, MPEG-2 and ProRes files may differ in them, and so may H.264\n" +
		"and HEVC files when every keyframe of each carries parameter sets of its own, whole, in order and\n" +
		"before its slices, or for H.264 is an IDR picture carrying none before which ffmpeg writes the\n" +
		"file's, as it does for libx264's default files, HEVC files giving the lengths of their NAL units on\n" +
		"as many bytes besides. Remuxed by mkvmerge, an HEVC file whose keyframes carry none has its own at\n" +
		"every keyframe. Only what each file declares, its codec headers and the timestamps of its video\n" +
		"packets are read, with, where the headers differ, the video packets of H.264 files and the\n" +
		"keyframes of HEVC ones, and the first frame of a PQ file, and of a gray one declaring the limited\n" +
		"range: a file whose pictures do not match its declarations, and a property changing inside a file,\n" +
		"are not detected.\n\n" +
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

		// Read every file: what it declares, then its video packets, the whole file read and no
		// frame decoded, for its number of frames and where its first one lies (see
		// concatFirstFrame), which place it after the frames of the files before it
		var (
			fileInfo         os.FileInfo
			totalSize        int64
			segmentsRates    = make([]string, len(segmentsPaths)) // the frame rate each declares
			segmentsFrames   = make([]int, len(segmentsPaths))
			filesVideos      = make([]concatFileVideo, len(segmentsPaths))
			segmentsStats    = make([]ffmpeg.FFProbeStats, len(segmentsPaths))
			segmentsPackets  = make([]ffmpeg.VideoPacketCount, len(segmentsPaths))
			segmentsSizes    = make([]int64, len(segmentsPaths))
			firstVideoStream *ffmpeg.FFProbeBinaryStream // the video stream of the first file
			otherStreams     bool                        // a file holds a stream that will not be copied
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
			segmentsSizes[i] = fileInfo.Size()
			stats, probeErr := getStreamsInfos(ctx, path, cmd.Bool(debugFlagName))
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
			segmentsRates[i] = videoStream.RFrameRate
			if originalFrameRate != "" {
				// the original's rate goes second: the tolerance of core.SameFrameRate is
				// relative to its second argument, and the original is the reference here,
				// every file being compared against it
				same, sameErr := core.SameFrameRate(videoStream.RFrameRate, originalFrameRate)
				if sameErr != nil {
					return fmt.Errorf("failed to compare the frame rate of %s with the original file's: %w",
						shellescape.Quote(filepath.Base(path)), sameErr)
				}
				if !same {
					return fmt.Errorf("%s declares a frame rate of %s, not the original file's %s",
						shellescape.Quote(filepath.Base(path)), videoStream.RFrameRate, originalFrameRate)
				}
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
			// Its video packets, the whole file read
			if segmentsPackets[i], err = ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{
				Path: path,
				Debug: func(msg string) {
					if cmd.Bool(debugFlagName) {
						fmt.Fprintf(bypass, "DEBUG: %s\n", msg)
					}
				},
			}); err != nil {
				return fmt.Errorf("failed to read the video packets of %s: %w", shellescape.Quote(filepath.Base(path)), err)
			}
			// Every packet must have a presentation timestamp: one without is placed nowhere (see
			// concatNoTimestampRefusal)
			if segmentsPackets[i].NoTimestamp > 0 {
				return concatNoTimestampRefusal(path, segmentsPackets[i].NoTimestamp, segmentsPackets[i].Packets)
			}
			// A file after the first must start on a keyframe: the packets before it are decoded
			// against the pictures of the file before it (see concatCutFileRefusal)
			if i > 0 && !segmentsPackets[i].FirstIsKeyframe {
				return concatCutFileRefusal(path)
			}
			// Its frames: its packets, but those the first file holds before its first keyframe, which
			// ffmpeg's stream copy leaves out
			if segmentsFrames[i] = segmentsPackets[i].Packets - segmentsPackets[i].BeforeKeyframe; segmentsFrames[i] == 0 {
				return fmt.Errorf("the video of %s holds no keyframe: a stream copy starts on one, and would write none of it",
					shellescape.Quote(filepath.Base(path)))
			}
			// No packet its edit list hides after its last picture: the concat would write them (see
			// concatHiddenEndRefusal)
			if segmentsPackets[i].DiscardedAfterEnd > 0 {
				return concatHiddenEndRefusal(path, segmentsPackets[i].DiscardedAfterEnd)
			}
		}
		// Where the frames of each file start on its own clock, at the one rate they are merged at
		frameRate := originalFrameRate
		if frameRate == "" {
			frameRate = concatFrameRate(segmentsRates, segmentsFrames)
		}
		for i, path := range segmentsPaths {
			if filesVideos[i].fileStart, err = concatFileStart(path, segmentsStats[i]); err != nil {
				return
			}
			if filesVideos[i].firstFrame, filesVideos[i].slack, err = concatFirstFrame(path,
				segmentsPackets[i].Timestamps[segmentsPackets[i].BeforeKeyframe:], segmentsPackets[i].TimeBase, frameRate); err != nil {
				return
			}
			filesVideos[i].path, filesVideos[i].frames = path, segmentsFrames[i]
		}
		// The codec headers their containers hold apart from the packets, the output keeping the first
		// file's (see codecHeadersRefusal)
		if !ffmpeg.CodecHeadersInPackets(firstVideoStream.CodecName) {
			if _, err = codecHeadersRefusal(ctx, segmentsPaths, firstVideoStream.CodecName, "file", "their merge", cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		// The durations placing each file's frames after those of the files before it (see concatPlaces)
		placed, err := concatPlaces(filesVideos, frameRate)
		if err != nil {
			return
		}
		if cmd.Bool(debugFlagName) {
			for i, path := range segmentsPaths {
				framesNoun := "frames"
				if segmentsFrames[i] == 1 {
					framesNoun = "frame"
				}
				fmt.Fprintf(bypass, "DEBUG: %s %d %s at %s fps, from %s s in a file starting at %s s, listed for %s (%s), container declares %s\n",
					shellescape.Quote(path), segmentsFrames[i], framesNoun, frameRate,
					strconv.FormatFloat(filesVideos[i].firstFrame.Seconds(), 'f', 6, 64),
					strconv.FormatFloat(filesVideos[i].fileStart.Seconds(), 'f', 6, 64), placed.durations[i],
					cunits.ImportInBytes(float64(segmentsSizes[i])), segmentsStats[i].Format.Duration,
				)
			}
		}
		filesNoun := "files"
		if len(segmentsPaths) == 1 {
			filesNoun = "file"
		}
		fmt.Fprintf(bypass, "\t%d video %s with a total duration of %s and a total size of %s\n",
			len(segmentsPaths), filesNoun, placed.total.Round(time.Millisecond), cunits.ImportInBytes(float64(totalSize)),
		)
		// One video stream is written: a user whose files carry audio, subtitles or a second
		// video stream is told where it went, rather than finding it missing from the output
		if otherStreams {
			fmt.Fprintf(bypass, "\tThe video of the files is written, nothing else: their audio, subtitle and other streams, a second video stream included, are not copied (take the audio from the original media file with the %s command, after this one)\n",
				remuxCommand.Name,
			)
		}
		if originalFrameRate == "" {
			if usualRate, found := matroskaApproximatedRate(frameRate); found {
				fmt.Fprintf(bypass, "\tThe files declare %s fps, which is %s fps up to Matroska's rounding: if they come from a %s fps file that is not Matroska, --%s puts their timestamps exactly on its frames (without it, some frames are about a millisecond off)\n",
					frameRate, usualRate, usualRate, originalFileFlagName)
			}
		}

		// concat
		start := time.Now()
		// the index of the first file's video, which every file shares (see concatSameDeclarations)
		if err = liveConcatDuration(ctx, workingDir, outputPath, segmentsPaths, placed, frameRate,
			firstVideoStream.Index, cmd.Bool(debugFlagName)); err != nil {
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
// video stream among its streams, its video codec, its picture size, its pixel format, its crop and its
// rotation (see geometryDifference), its color range, matrix, primaries and transfer, its chroma location where the pixel format subsamples the
// chroma, the HDR metadata of files declaring the PQ transfer (the mastering display and the
// content light level each file decodes with, and a Dolby Vision configuration record), its frame
// rate, and the time base of its video. video and first are the first video stream of each file,
// path and firstPath their paths. Nothing is decoded but the first frame of a PQ file, and of a gray
// one declaring the limited range, given by firstFrame (see concatFirstFrames), once the comparisons
// before theirs have passed: any other file is compared on what its stream declares alone.
//
// # WHY EVERY FILE MUST DECLARE WHAT THE FIRST ONE DECLARES
//
// The command copies the packets of its files as they are and writes one video track, which carries
// one value of each property: the first file's, the concat demuxer taking them from its first
// input. A file declaring anything else would be written under the first file's declaration, with
// status 0, no warning and no error line, measured on three synthetic files per case: the odd
// file's declaration simply lost (the color range, the matrix, the primaries, the transfer, the
// field order: the same pictures read another way), its pictures garbage (the picture size, the
// pixel format, the chroma subsampling), or its packets never decoded at all (the codec). The odd
// file placed first damages two thirds of the output instead of one. A stream copy converts
// nothing, so there is no right output to make of files that differ: the command that converts is
// encode. Hence a refusal, before anything is written.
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
// declared" (see declaredColors), a missing range is limited (see rangeOrLimited) but for gray files
// (see concatGrayDifference), smpte170m and bt470bg are the same matrix (see sameMatrix). For the
// matrix, the primaries and the transfer "not declared" stays a value of its own: what a decoder
// assumes for an undeclared matrix is not ffmpeg's rule alone.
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
// none (see ffmpeg.FirstFrameSideData), while values held in the bitstream (an HEVC SEI) travel
// with their packets. Measured on 64x64 PQ files of 12 frames (ffmpeg's master build of 2026-12,
// N-130592), merged with what their streams declare compared alone:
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
// # WHY THE TIME BASE IS COMPARED
//
// The concat demuxer gives its output stream the time base of the first file's (copy_stream_props,
// libavformat/concatdec.c) and adds to every packet of a later file the offset of that file
// rescaled to it, the packet's own timestamp kept as a number of its own file's ticks: a file
// counting them in another time base is read in the first file's. Two MP4 copies of one H.264 clip
// of 144 frames, the first written with -video_track_timescale 100000 and the second at ffmpeg's
// default of 1/16000, merged with status 0 and no warning into an output whose second 144 packets
// all lay on one timestamp (5.881 s). Matroska files written by ffmpeg's master build of 2026-12
// (N-130592) hold their video at 1/100000 beside audio and at 1/1000 alone, where 9.0.2 wrote both
// at 1/1000. It is compared last, after the frame rate.
//
// # EDGE CASES
//
//   - A comparison is off when the first file's own value is missing, the first file being the
//     only reference: the later files are then not compared with each other either. A later file
//     whose value is missing while the first declares one is a difference, and the refusal says
//     that file declares none.
//   - The frame rate is compared between the files whether or not the original file is given: two
//     files may both be at the original's rate up to Matroska's rounding without being at each
//     other's. The comparison with the original comes before this one.
//   - A frame rate that can not be read is refused, as a difference is: nothing can be said of
//     the file's duration either.
//   - Two files declaring the same properties can still hold codec headers that disagree: they are
//     compared once every file passed this comparison (see codecHeadersRefusal).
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
	geometry, declared, firstDeclared := geometryDifference(video, first)
	grayDifference := sync.OnceValue(func() error {
		return concatGrayDifference(ctx, path, firstPath, video, first, firstFrame)
	})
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
	// what ffmpeg makes of the pictures of both, which are of one size and pixel format by now
	case geometry != "":
		return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same %s",
			name, declared, firstName, firstDeclared, geometry)
	// gray files, by the ranges of their pictures (see concatGrayDifference)
	case grayDifference() != nil:
		return grayDifference()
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
	// the clock the timestamps of the video are counted in (see WHY THE TIME BASE IS COMPARED)
	case first.TimeBase != "" && video.TimeBase != first.TimeBase:
		timeBase := func(value string) string {
			if value == "" {
				return "no time base"
			}
			return "a time base of " + value
		}
		return fmt.Errorf("%s counts the timestamps of its video in %s where %s counts them in %s: the files of a directory must all count them in the same, the concat demuxer giving every file's timestamps the first file's",
			name, timeBase(video.TimeBase), firstName, timeBase(first.TimeBase))
	}
	return nil
}

// concatGrayDifference returns why a gray file (path, its video stream video) can not be concatenated
// with the first file (firstPath, first), nil when their pictures are in the same range (see
// ffmpeg.ReadGrayRange) or are not gray. A gray file declaring no range is read as full range, where any
// other is read as limited: beside a limited one, the output would declare one range for pictures of
// both. The first frame of a file is given by firstFrame. The message is that of the segments of a
// pre-split directory (see probePreSplitSegments).
func concatGrayDifference(ctx context.Context, path, firstPath string, video, first *ffmpeg.FFProbeBinaryStream,
	firstFrame func(ctx context.Context, path string) (ffmpeg.FFProbeFrame, error)) error {
	read := func(path string, video *ffmpeg.FFProbeBinaryStream) (ffmpeg.GrayRange, error) {
		return ffmpeg.ReadGrayRange(ctx, path, video, func(ctx context.Context) (ffmpeg.FFProbeFrame, error) {
			return firstFrame(ctx, path)
		})
	}
	firstGray, err := read(firstPath, first)
	if err != nil || firstGray == "" {
		return err
	}
	gray, err := read(path, video)
	if err != nil || gray == firstGray {
		return err
	}
	how := ""
	if gray == ffmpeg.GrayRangeUndeclared || firstGray == ffmpeg.GrayRangeUndeclared {
		undeclared := video
		if firstGray == ffmpeg.GrayRangeUndeclared {
			undeclared = first
		}
		how = ", a gray file declaring none being read as full range (pc). " + declareGrayRange(undeclared)
	}
	return fmt.Errorf("%s declares %s where %s declares %s: the files of a directory must all declare the same color range%s",
		shellescape.Quote(filepath.Base(path)), describeGrayRange(gray), shellescape.Quote(filepath.Base(firstPath)), describeGrayRange(firstGray), how)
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

// concatFrameRate returns the frame rate files are merged at without their original: the one they
// declare, or, where they declare one rate in several roundings (core.SameFrameRate), the usual rate it
// is (see matroskaApproximatedRate), or the longest file's when it is none. frames are the frames of
// each file.
//
// The snap to the frame grid needs one rate for every file, and the roundings are not worth the same:
// Matroska's 19001/317 is 5e-8 off 60000/1001, but an MP4 file of two frames declared a rate 5e-5 off
// 24000/1001, its duration being counted in ticks, and 74 frames merged at it ended 0.58 ms off.
func concatFrameRate(declared []string, frames []int) string {
	longest, several := 0, false
	for i := range declared {
		several = several || declared[i] != declared[0]
		if frames[i] > frames[longest] {
			longest = i
		}
	}
	if !several {
		return declared[0]
	}
	if usual, _ := matroskaApproximatedRate(declared[longest]); usual != "" {
		return usual
	}
	return declared[longest]
}

// concatFilePlacementMargin is how much less than a frame the places of the pictures of a file must
// spread over (see concatFirstFrame), or half a frame where a frame is shorter than twice that.
const concatFilePlacementMargin = 1050 * time.Microsecond

// concatFirstFrame returns the time of the first frame of a file of the concat on the file's own
// clock, timestamps being the presentation timestamps of the video packets the merge writes of it, in
// decode order, counted in timeBase, and frameRate the rate the files are merged at, and slack, how far
// from there it can be placed and each picture still be the nearest to its own frame; or why its
// pictures can not be put on one frame each.
//
// # WHERE A FILE IS PLACED
//
// The merge holds the video of the files and nothing else, one file after the other, so picture k
// of the file, in presentation order, is frame k after the frames of the files before it. The
// durations of the list put its first frame there (see concatPlaces), and the snap to the frame
// grid (see ffmpeg.Concat) puts each picture on the frame nearest to it. So the pictures need only
// lie within half a frame of their frames, and the time returned is the one that leaves the
// furthest of them the nearest: halfway between the earliest and the latest place the pictures give
// their first frame. It is the first picture's where they lie a frame apart, to half the rounding
// of their timestamps. Where an MP4 edit list starts inside a picture (ffmpeg -ss X -i clip -c
// copy), the mov demuxer shows that one late, by up to a frame, and the others on their frames: the
// time is half as late. Taking the first picture's own time instead would carry the whole of it to
// every frame, and halve how late such a picture can be and the file still be merged.
//
// What the file holds beside its video, and where the demuxer has the file start, do not count.
//
// # WHY ONE REFUSAL
//
// Pictures whose places spread over a frame or more can not all be nearest to their own frame. The
// causes met: a picture missing between two others, the places after it a frame later (a stream copy
// cut by -t kept the pictures at 0, 42 and 125 ms of a clip at 24000/1001, and a merge gave two frames
// one timestamp); pictures one tick apart, as ffmpeg writes into MP4 the leading pictures of an open-GOP
// HEVC CRA picture it has no timestamp for (a merge into 143 frames where the files show 158), or at one
// time, as it writes them into Matroska beside audio, though no decoder shows those; an MP4
// edit list of several edits, its packets listed twice or hidden between two edits; frames that do not
// follow the rate the file declares, the places drifting.
//
// The bound is concatFilePlacementMargin under a frame. A picture is off by up to half the spread, and
// by half a millisecond more once its timestamp is handed to the snap in the output's milliseconds, so a
// spread of a frame less a millisecond is the most the snap can take. It is also the least a missing
// picture makes in a file whose timestamps are rounded to the millisecond, so that a file missing a
// picture is never taken for one cut inside its first picture. The 50 µs are for the microseconds of
// the list. A cut made within the last 1.05 ms of a picture is refused so: cut every 0.3 to 1.7 ms over
// three frames at 23.976, 59.94 and 119.88 fps, those merged with frames on one timestamp from 0.85 ms
// on, and every other one right.
func concatFirstFrame(path string, timestamps []int64, timeBase, frameRate string) (start, slack time.Duration, err error) {
	name := shellescape.Quote(filepath.Base(path))
	tick, ok := new(big.Rat).SetString(timeBase)
	if !ok || tick.Sign() <= 0 {
		return 0, 0, fmt.Errorf("%s counts its video timestamps in a time base that can not be read: %q", name, timeBase)
	}
	rate, ok := new(big.Rat).SetString(frameRate)
	if !ok || rate.Sign() <= 0 {
		return 0, 0, fmt.Errorf("the frame rate of %s can not be read: %q", name, frameRate)
	}
	sorted := slices.Clone(timestamps)
	slices.Sort(sorted)
	// the place picture k gives the first frame, its time less k frames, in units of
	// 1/(rate's numerator × time base's denominator) s
	var (
		tickUnits        = new(big.Int).Mul(tick.Num(), rate.Num())
		frameUnits       = new(big.Int).Mul(rate.Denom(), tick.Denom())
		unit             = new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Mul(rate.Num(), tick.Denom()))
		place, frames    big.Int
		earliest, latest big.Int
	)
	for k, timestamp := range sorted {
		place.Mul(place.SetInt64(timestamp), tickUnits)
		place.Sub(&place, frames.Mul(frames.SetInt64(int64(k)), frameUnits))
		if k == 0 || place.Cmp(&earliest) < 0 {
			earliest.Set(&place)
		}
		if k == 0 || place.Cmp(&latest) > 0 {
			latest.Set(&place)
		}
	}
	duration := func(units *big.Int, half bool) time.Duration {
		seconds := new(big.Rat).Mul(new(big.Rat).SetInt(units), unit)
		if half {
			seconds.Quo(seconds, big.NewRat(2, 1))
		}
		value, _ := seconds.Mul(seconds, big.NewRat(int64(time.Second), 1)).Float64()
		return time.Duration(math.Round(value))
	}
	frame := duration(frameUnits, false)
	spread := duration(new(big.Int).Sub(&latest, &earliest), false)
	if slack = (frame - min(concatFilePlacementMargin, frame/2) - spread) / 2; slack <= 0 {
		// the two pictures whose time apart is the furthest from a frame
		var worst int
		apart := func(k int) time.Duration {
			return duration(new(big.Int).Mul(big.NewInt(sorted[k+1]-sorted[k]), tickUnits), false)
		}
		for k := range len(sorted) - 1 {
			if (apart(k) - frame).Abs() > (apart(worst) - frame).Abs() {
				worst = k
			}
		}
		return 0, 0, fmt.Errorf("the pictures of %s do not lie a frame apart: at %s fps, a frame lasting %s ms, they are up to %s ms off the frames they follow each other on, its pictures %d and %d, in the order they are shown, being %s ms apart. The concat gives a file the time of as many frames as it holds pictures, and could not put each on its own. A picture may be missing (a stream copy cut with -t can leave one out and keep a later one), a cut made with -ss before -i and -c copy may start on an open-GOP HEVC picture whose leading pictures ffmpeg writes at one time or a tick apart, or, in MP4, within the last millisecond of a picture (cut it again, a little earlier or later, or with -ss after -i), or the frame rate vary",
			name, frameRate, concatMilliseconds(frame), concatMilliseconds(spread), worst+1, worst+2, concatMilliseconds(apart(worst)))
	}
	return duration(new(big.Int).Add(&earliest, &latest), true).Round(time.Microsecond), slack, nil
}

// concatFileStart returns the start of a probed file, the earliest of its streams', where the concat
// demuxer has it start (file_inpoint, libavformat/concatdec.c of 9.0.2): 0 for a file declaring none.
func concatFileStart(path string, stats ffmpeg.FFProbeStats) (start time.Duration, err error) {
	if stats.Format == nil || stats.Format.StartTime == "" || stats.Format.StartTime == "N/A" {
		return 0, nil
	}
	seconds, err := strconv.ParseFloat(stats.Format.StartTime, 64)
	if err != nil {
		return 0, fmt.Errorf("the start of %s can not be read: %w", shellescape.Quote(filepath.Base(path)), err)
	}
	return time.Duration(math.Round(seconds*1e6)) * time.Microsecond, nil
}

// concatFileVideo is what places the video of a file in the merge: its frames, the start of the file,
// the time of its first frame on the same clock and how far from there it can be placed (see
// concatFirstFrame).
type concatFileVideo struct {
	path                         string
	frames                       int
	fileStart, firstFrame, slack time.Duration
}

// concatPlacement is where the files of a merge go: the duration of each in the concat list, where the
// list puts the first frame (see ffmpeg.ConcatConfig.FirstFrame), and the frames and time of the merge.
type concatPlacement struct {
	durations  []time.Duration
	firstFrame time.Duration
	frames     int
	total      time.Duration
}

// concatPlaces returns the durations of the concat list putting the first frame of each file right
// after the frames of the files before it, whatever the files hold beside their video.
//
// The demuxer puts the start of a file at the end of the durations before it, and the first frame of
// its video comes after that by its gap, the time between the two in the file (audio starting before the
// video, or, with a gap below 0, leading pictures presented before the first packet of a file holding
// its video alone). So file k is listed at the frames before it, less its gap, plus the first file's,
// whose own start is always 0: every first frame is on the grid counted from the first one. A duration
// is the difference of two such places, each rounded to the microsecond of the list once, so that the
// rounding does not add up from file to file. It can be below 0.
//
// # WHY NOT AN INPOINT
//
// An inpoint per file gives the same places without the gaps, but the demuxer seeks a file it is given
// one for, and after a seek libavformat no longer finds the decoding time of the first packet of an
// MPEG-2 or MPEG-4 Part 2 video in Matroska, which stores none: that packet's presentation time stands
// for it (2002 in place of 1877 ms), the leading pictures come behind it and the muxer moves them onto
// its time. The merges of segments cut from ffmpeg's default MPEG-2 encode with two B pictures had
// three frames on one timestamp at each join, status 0, with ffmpeg 9.0.2 and its master build of
// 2026-12.
//
// # A FILE THAT WOULD COME BEFORE THE START OF THE LIST
//
// The demuxer refuses a list whose durations sum below 0 before one of its files: a file whose gap is
// longer than the frames before it last and the first file's gap, as a video starting after its audio in
// one of the first files, or a Matroska file of one or two frames that kept the timestamps of the source it
// was cut from with B-frames, for which libavformat gives no start. It is put at 0 where its pictures
// still are nearest to their frames (its slack), which takes in the rounding of the timestamps, and
// refused otherwise: copies of the files' videos alone, their earliest picture brought to 0, have no
// such gap (of every file, ffmpeg's master build counting a Matroska file without audio in another time base
// than one with). The command given takes each file's own time: ffmpeg's STARTPTS is that of the first packet, the
// keyframe's, and puts the leading pictures of an open GOP below 0, where Matroska gives them no timestamp.
//
// It states the rate the files are merged at (-r). Without it, ffmpeg's Matroska muxer writes the average
// rate of a file, which differs from file to file where MP4 times were rounded to the millisecond, by a
// copy from Matroska: the concat refused such copies, or, where the averages were the same, merged them at
// that rate, frames up to 3 ms off. -r alone would hand the filter a clock of one tick a frame, hence the
// microsecond (-time_base), which the times ffprobe lists are written to.
//
// Its decode timestamps are the presentation ones 1e12 µs, 11 days, earlier, or a tick after the one before
// for a picture shown before one decoded ahead of it: they increase and raise no picture (see
// ffmpeg.Concat) in any file whose timestamps stay under these 11 days, where 10 s were less than 16
// B-frames last at 1.5 fps. Without B-frames they keep the pictures apart where Matroska holds them in place
// of the presentation ones, as for MagicYUV or PNG: numbered a tick apart, they gave copies of such files
// whose pictures were 1 ms apart or at one time, which the concat refuses.
func concatPlaces(files []concatFileVideo, frameRate string) (placed concatPlacement, err error) {
	placed.firstFrame = files[0].firstFrame - files[0].fileStart
	placed.durations = make([]time.Duration, len(files))
	var start time.Duration // of the file, in the list
	for i, file := range files {
		if i > 0 {
			previous := start
			gap := file.firstFrame - file.fileStart
			if start = placed.total + placed.firstFrame - gap; start < 0 {
				if -start > file.slack {
					name := shellescape.Quote(filepath.Base(file.path))
					return placed, fmt.Errorf("the concat demuxer places %s by the start of its file, 0 for a file declaring none, and its first frame comes %s ms after it, longer than the frames of the files before it last (%s ms): it would have to start %s ms before the first file. Merge copies of the files instead, each the video alone of its file, brought to 0. Every file of the directory needs its own command: ffmpeg -copyts -i in.mkv -map 0:V:0 -c copy -r %s -time_base 1/1000000 -bsf:v \"setts=pts=PTS-T/TB:dts='max(PTS-1e12,PREV_OUTDTS+1)'\" out.mkv, where T is the smallest of the times that ffprobe -v error -select_streams V:0 -show_entries packet=pts_time -of csv=p=0 in.mkv lists for that file",
						name, concatMilliseconds(gap), concatMilliseconds(placed.total), concatMilliseconds(-start), frameRate)
				}
				start = 0
			}
			placed.durations[i-1] = start - previous
		}
		placed.frames += file.frames
		if placed.total, err = core.FramesDuration(placed.frames, frameRate); err != nil {
			return placed, fmt.Errorf("failed to compute the duration of %s: %w", shellescape.Quote(filepath.Base(file.path)), err)
		}
		placed.total = placed.total.Round(time.Microsecond)
	}
	// the last file's places nothing: the frames it holds
	last := len(files) - 1
	if placed.durations[last], err = core.FramesDuration(files[last].frames, frameRate); err != nil {
		return placed, fmt.Errorf("failed to compute the duration of %s: %w", shellescape.Quote(filepath.Base(files[last].path)), err)
	}
	return
}

// concatMergeError returns how the video packets of a merge differ from what it must hold, frames
// packets, one per frame, frame k at k/frameRate, nil when they do not: how many there are, then the
// first one off its frame, in the order they are shown.
//
// ffmpeg ends with status 0 on a merge whose packets do not come where the list puts them (the muxer
// raises a packet behind the one before it onto its time, a demuxer can start a file past its first
// packets), so what it wrote is read back, the whole output, nothing decoded. A frame is on its place
// within half a millisecond, what the snap rounds it by (see ffmpeg.Concat), and a microsecond for the
// double precision it computes in. Two frames within that of one time need a frame shorter than a
// millisecond: they are looked for all the same.
func concatMergeError(packets ffmpeg.VideoPacketCount, frames int, frameRate string) error {
	var problems []string
	if packets.Packets != frames {
		problems = append(problems, fmt.Sprintf("it holds %d video packets where the files hold %d", packets.Packets, frames))
	}
	if packets.NoTimestamp > 0 {
		problems = append(problems, fmt.Sprintf("%d of its video packets have no presentation timestamp", packets.NoTimestamp))
	}
	tick, tickRead := new(big.Rat).SetString(packets.TimeBase)
	rate, rateRead := new(big.Rat).SetString(frameRate)
	if !tickRead || !rateRead || rate.Sign() <= 0 {
		return fmt.Errorf("its video packets can not be placed: a time base of %q and a frame rate of %q", packets.TimeBase, frameRate)
	}
	sorted := slices.Clone(packets.Timestamps)
	slices.Sort(sorted)
	tolerance := big.NewRat(501, 1000000)
	var at, want, off big.Rat
	for k, timestamp := range sorted {
		at.Mul(at.SetInt64(timestamp), tick)
		want.Quo(want.SetInt64(int64(k)), rate)
		if off.Abs(off.Sub(&at, &want)).Cmp(tolerance) > 0 {
			problems = append(problems, fmt.Sprintf("its frame %d is at %s s, not at %s s", k, at.FloatString(3), want.FloatString(3)))
			break
		}
		if k > 0 && timestamp == sorted[k-1] {
			problems = append(problems, fmt.Sprintf("its frames %d and %d are both at %s s", k-1, k, at.FloatString(3)))
			break
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, ", "))
}

// concatNoTimestampRefusal is the refusal of a file whose video holds packets without a
// presentation timestamp.
//
// # WHY A REFUSAL
//
// ffmpeg's Matroska demuxer gives no presentation timestamp to a block before 0: the leading
// pictures of a keyframe in the segments ffmpeg's segment muxer cuts from an open-GOP HEVC or
// H.264 stream with -reset_timestamps 1 (1 to 3 per file but the first on 6 s of libx265, 2 per
// file but the first two on 6 s of libx264), and the first 5 packets of 6 s of H.264 copied with
// -output_ts_offset -0.2 -avoid_negative_ts disabled. Such a packet can not be
// counted before or after its file's start, and the merge failed inside ffmpeg on the first one,
// the Matroska muxer refusing it ("Can't write packet with unknown timestamp", exit status 234),
// after writing the files before it (22 packets of the libx265 segments, 47 of the libx264 ones).
// Refused before anything is written, naming the file.
func concatNoTimestampRefusal(path string, noTimestamp, packets int) error {
	noun, verb := "packets", "have"
	if packets == 1 {
		noun = "packet"
	}
	if noTimestamp == 1 {
		verb = "has"
	}
	return fmt.Errorf("%d of the %d video %s of %s %s no presentation timestamp (a Matroska file gives none to a picture before 0, as a stream copy with -reset_timestamps 1 leaves the leading pictures of an open GOP): the concat can not place them, and ffmpeg's muxer refuses them",
		noTimestamp, packets, noun, shellescape.Quote(filepath.Base(path)), verb)
}

// concatCutFileRefusal is the refusal of a file, after the first, whose first video packet is not a
// keyframe.
//
// # WHY A REFUSAL
//
// Such a file starts on packets that decode to no frame on their own, as a stream copy cut between
// two keyframes leaves them: they reference pictures that came before the cut. Merged after another
// file, the decoder has pictures to decode them against, the other file's, and gives frames that
// are in neither file. 6 s of H.264 at 24000/1001 with two B-frames cut between two keyframes with
// the packets before the first one kept (-copyinkf), merged after the whole clip, gave 266 frames
// where the two files decode to 264. Merged first, those packets come before the first keyframe of
// the output, and ffmpeg's stream copy leaves them out: that file is taken. A stream copy converts
// nothing, so there is no right output to make of the others (see concatSameDeclarations). No right
// merge is refused so: two cuts of one clip made one after the other, its first 2 s then the rest,
// gave the clip's pictures but not its timestamps.
func concatCutFileRefusal(path string) error {
	return fmt.Errorf("%s does not start its video on a keyframe (a stream copy cut between two keyframes starts on packets that decode against pictures before the cut): copied after another file, its first packets would be decoded against that file's pictures, so only the first file may start so",
		shellescape.Quote(filepath.Base(path)))
}

// concatHiddenEndRefusal is the refusal of a file holding video packets its MP4 edit list hides after
// its last picture, hidden of them.
//
// # WHY A REFUSAL
//
// The mov demuxer reads the packets of an edit list ending before the media up to the keyframe
// after its end (and the next one where the video reorders its pictures), and flags those after the
// end to be discarded (mov_fix_index, libavformat/mov.c of 9.0.2): a file trimmed at its end
// without re-encoding, by rewriting its edit list. Played alone it shows none of them, and the
// concat demuxer gives them to the stream copy, which writes them: 6 s of H.264 with two B-frames
// at 24000/1001 remuxed to MP4 and its edit list ended at 2 s, 73 packets of which 25 after its
// last picture, 48 frames shown, would be merged before the clip remuxed whole with status 0 into
// 217 frames where the two files show 192. Placing them right would mean leaving them out of a
// stream copy, which the concat demuxer does not do for one file of many: refused, naming the file.
// None of 17,423 MP4 files written by ffmpeg (cuts, segments and merges of synthetic clips) holds
// such a packet.
func concatHiddenEndRefusal(path string, hidden int) error {
	noun := "packets"
	if hidden == 1 {
		noun = "packet"
	}
	return fmt.Errorf("%s holds %d video %s its MP4 edit list hides after its last picture, as an edit list ending before the media does (a file trimmed at its end without re-encoding): the stream copy of the concat writes every packet of a file, so the output would show pictures this file does not show alone",
		shellescape.Quote(filepath.Base(path)), hidden, noun)
}

// concatMilliseconds is a duration in milliseconds as concat prints it: 3 decimals.
func concatMilliseconds(duration time.Duration) string {
	return strconv.FormatFloat(float64(duration)/float64(time.Millisecond), 'f', 3, 64)
}

// matroskaApproximatedRate returns the usual frame rate that frameRate is up to Matroska's
// rounding without being it, if any: 60000/1001 for 19001/317. The usual rates are the whole
// ones and the multiples of 1000/1001, up to 1000 fps: they are at least 1000/1001 apart, so
// at most one of them is within the rounding of any rate (see core.SameFrameRate). usualRate is given
// for a usual rate too, found telling the two apart.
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
