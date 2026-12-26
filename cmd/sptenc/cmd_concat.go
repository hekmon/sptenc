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
		"which the concat can not place. So is a file whose video starts so long after the start of its file\n" +
		"that the concat demuxer would have to place that file before the start of the first one for its\n" +
		"video to follow the frames before it, as a file holding a few frames of video alone and no start,\n" +
		"which the demuxer places from 0, can be. So is a file leaving a frame and a half or more between two\n" +
		"of its pictures, a picture missing between them, as a stream copy cut with -t can leave one out, the\n" +
		"last file too, the output then holding that gap. So is an MP4 file presenting two of its pictures\n" +
		"less than half a frame apart, as ffmpeg writes the leading pictures of an open-GOP HEVC CRA picture\n" +
		"it cuts with -ss before -i, or remuxes from Matroska segments cut with -reset_timestamps 1; an MP4\n" +
		"file whose edit list hides video packets after its last picture, as an edit list trimming a file at\n" +
		"its end without re-encoding does, the concat writing every packet of a file; and an MP4 file whose\n" +
		"edit list holds several edits moving its packets by different times. So is an MP4 file whose edit\n" +
		"list starts inside its first picture, as ffmpeg -ss before -i with -c copy\n" +
		"cuts, when it shows that picture for too short a time: no more than half a frame and a millisecond\n" +
		"(its one picture, half a frame less a millisecond or more after its place among the pictures the\n" +
		"edit list hides), its next picture or the files after it then put on one timestamp by the snap to\n" +
		"the frame grid, or, where the timestamps are not snapped, more than 0.21 ms after its place among\n" +
		"its other pictures, its pictures then off the frames of the others. Those limits keep a margin, so\n" +
		"they also refuse some cuts made within about a millisecond of them that would merge right: cut such\n" +
		"a file again, a little earlier or later, or with -ss after -i. So is a file holding other codec\n" +
		"headers than the first one, what its container holds of its encoder's settings apart from its\n" +
		"packets, as the same encoder run with other settings writes: the output holds the first file's, and\n" +
		"decodes every packet with them. AV1, MPEG-2 and ProRes files may differ in them, and so may H.264\n" +
		"and HEVC files when every keyframe of each carries its own parameter sets, or for H.264 is an IDR\n" +
		"picture, HEVC files giving the lengths of their NAL units on as many bytes besides. Remuxed by\n" +
		"mkvmerge, an HEVC file has its own at every keyframe. So is a Matroska file declaring two reordered\n" +
		"pictures more than the first one (ffprobe's has_b_frames), as a file encoded with B-frames does\n" +
		"after one without: Matroska holds no decoding timestamps, and its first pictures would share one\n" +
		"timestamp. Those files merge once stream-copied into MP4, but for those under some 20 frames,\n" +
		"whose copy can declare another frame rate. Only what each file declares, its codec headers and the\n" +
		"timestamps of its video packets are read, the keyframes of H.264 and HEVC files whose headers\n" +
		"differ, and the first frame of a PQ file: a file whose pictures do not match its declarations, and\n" +
		"a property changing inside a file, are not detected.\n\n" +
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
		// at its frame rate, those presented before its start counted in the file before it
		// (see concatFilesFrames). The whole file is read for that, no frame is decoded.
		var (
			fileInfo          os.FileInfo
			totalSize         int64
			totalDuration     time.Duration
			segmentsDurations = make([]time.Duration, len(segmentsPaths))
			segmentsStats     = make([]ffmpeg.FFProbeStats, len(segmentsPaths))
			segmentsPackets   = make([]ffmpeg.VideoPacketCount, len(segmentsPaths))
			segmentsRates     = make([]string, len(segmentsPaths))
			segmentsSizes     = make([]int64, len(segmentsPaths))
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
			// Its video packets, the whole file read: their number, those presented before its
			// start, and whether the first one is a keyframe
			if segmentsPackets[i], err = ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{
				Path: path,
				Debug: func(msg string) {
					if cmd.Bool(debugFlagName) {
						fmt.Fprintf(bypass, "DEBUG: %s\n", msg)
					}
				},
			}); err != nil {
				// an edit list of several edits is the file's, not a failure of the reading (see
				// concatSeveralEditsRefusal)
				if several, ok := errors.AsType[*ffmpeg.SeveralEditsError](err); ok {
					return concatSeveralEditsRefusal(path, several)
				}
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
			// Its pictures must lie a frame apart, none missing: it is given the time of as many
			// frames as it holds packets (see concatGapRefusal), and, read by the mov demuxer, no two
			// of them less than half a frame apart (see concatCloseRefusal)
			if segmentsPackets[i].LargestGapKnown {
				var frame time.Duration
				if frame, err = core.FramesDuration(1, fileFrameRate); err != nil {
					return fmt.Errorf("failed to compute the duration of a frame of %s: %w", shellescape.Quote(filepath.Base(path)), err)
				}
				if err = concatGapRefusal(path, segmentsPackets[i].LargestGap, frame, i+1 == len(segmentsPaths)); err != nil {
					return
				}
				if segmentsPackets[i].MovDemuxer {
					if err = concatCloseRefusal(path, segmentsPackets[i].SmallestGap, frame); err != nil {
						return
					}
				}
			}
			// No packet its edit list hides after its last picture: the concat would write them (see
			// concatHiddenEndRefusal)
			if segmentsPackets[i].DiscardedAfterEnd > 0 {
				return concatHiddenEndRefusal(path, segmentsPackets[i].DiscardedAfterEnd)
			}
			segmentsRates[i] = fileFrameRate
		}
		// The codec headers their containers hold apart from the packets, the output keeping the first
		// file's (see codecHeadersRefusal)
		if !ffmpeg.CodecHeadersInPackets(firstVideoStream.CodecName) {
			if _, err = codecHeadersRefusal(ctx, segmentsPaths, firstVideoStream.CodecName, "file", "their merge", cmd.Bool(debugFlagName)); err != nil {
				return
			}
		}
		// How far each file's decoder puts its pictures back in order, after the headers: an HEVC file
		// refused for them is told to go through mkvmerge first (see concatReorderRefusal)
		for i, path := range segmentsPaths[1:] {
			if err = concatReorderRefusal(path, segmentsPaths[0], segmentsStats[i+1].VideoTrackSkippingCovers().HasBFrames,
				firstVideoStream.HasBFrames, segmentsPackets[i+1]); err != nil {
				return
			}
		}
		// The duration of every file, once the packets of the next one are known, and once where
		// its video and the next one's start in their file is known (see concatVideoGaps)
		filesFrames := concatFilesFrames(segmentsPackets)
		gaps := concatVideoGaps(segmentsStats, segmentsPackets)
		for i, path := range segmentsPaths {
			if segmentsDurations[i], err = core.FramesDuration(filesFrames[i], segmentsRates[i]); err != nil {
				return fmt.Errorf("failed to compute the duration of %s: %w", shellescape.Quote(filepath.Base(path)), err)
			}
			if gaps != nil {
				segmentsDurations[i] += gaps[i]
				if i+1 < len(gaps) {
					segmentsDurations[i] -= gaps[i+1]
				}
			}
			// The duration the video of the output spans (see concatOutputFrames)
			var outputDuration time.Duration
			if outputDuration, err = core.FramesDuration(concatOutputFrames(segmentsPackets, i), segmentsRates[i]); err != nil {
				return fmt.Errorf("failed to compute the duration of %s: %w", shellescape.Quote(filepath.Base(path)), err)
			}
			totalDuration += outputDuration
			if cmd.Bool(debugFlagName) {
				packetsNoun := "packets"
				if segmentsPackets[i].Packets == 1 {
					packetsNoun = "packet"
				}
				framesNoun := "frames"
				if filesFrames[i] == 1 {
					framesNoun = "frame"
				}
				gap := "at an unknown time of"
				if gaps != nil {
					gap = concatAfterOrBefore(gaps[i])
				}
				fmt.Fprintf(bypass, "DEBUG: %s %d video %s (%d presented before its start), %d %s at %s fps, its video starting %s its file's start, %s (%s), container declares %s\n",
					shellescape.Quote(path), segmentsPackets[i].Packets, packetsNoun, segmentsPackets[i].BeforeStart,
					filesFrames[i], framesNoun, segmentsRates[i], gap, segmentsDurations[i],
					cunits.ImportInBytes(float64(segmentsSizes[i])), segmentsStats[i].Format.Duration,
				)
			}
		}
		// The concat demuxer places no file before the start of the first one: a file whose place is
		// before it by the rounding of the timestamps alone is placed on it (see
		// concatHeldDurations), and one further before is refused (see concatPlacementRefusal)
		segmentsDurations = concatHeldDurations(segmentsStats, segmentsDurations, gaps)
		if err = concatPlacementRefusal(segmentsPaths, segmentsStats, segmentsDurations, gaps); err != nil {
			return
		}
		// The video timestamps are snapped to the frame grid when the files allow it, and an MP4
		// file whose edit list starts inside its first picture is placed right only where they are
		// (see concatEditListRefusal)
		frameRate, whyNotSnapped := concatSnapFrameRate(segmentsPaths, segmentsStats, segmentsPackets, originalFrameRate)
		if err = concatEditListRefusal(segmentsPaths, segmentsPackets, segmentsRates, whyNotSnapped); err != nil {
			return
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
// at 1/1000. It is compared last, after the frame rate, so that every refusal made before it keeps
// its place.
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

// concatFilesFrames gives the number of frames of the frame grid the concat demuxer is to give each
// file, the file's video packets less those presented before its start, plus those of the next
// file presented before its own (none after the last file).
//
// # WHY NOT THE PACKETS ALONE
//
// The demuxer places a file from its start, and the next file from the end it is given for this
// one; the video of a file starts its gap after that place (see concatVideoGaps), at the start of its
// stream (ffprobe's start_pts: its first packet's presentation timestamp in decode order in
// Matroska, the start of its edit list in MP4). A packet presented before the start of its video
// (see ffmpeg.CountVideoPackets) lies, once placed, before the video of its file: in the time of
// the file before it, which must then be given one frame more for it, and not in its own file's
// time, which must be given one frame less. Counted with the
// packets alone, both ends of every such file were wrong by that many frames:
//   - A stream copy cut between two keyframes, its packets before the first one kept (-copyinkf):
//     6 s of 320x180 H.264 at 24000/1001 with two B-frames and a keyframe every 24 frames, cut at
//     0.4 s and written video alone to Matroska, holds 132 packets, 120 frames decoded, 2 of its
//     packets presented before its start. Merged first, before the whole clip's 144 packets, its
//     last frame came at 5.380 s and the clip's first at 5.505 s, 125 ms later, where 41.7 ms are
//     the frame's (264 frames). Given 130 frames, the clip came at 5.422 s.
//   - ffmpeg's segment muxer, cutting 6 s of open-GOP libx265 (a keyframe every 24 frames) in
//     stream copy on its keyframes: 6 files, each but the first starting on a CRA picture whose
//     leading pictures, 3, 2, 3, 2 and 1 of them, are presented before it. Merged, the 144 frames
//     came out with 0.792 s carried by three frames, 0.834 s and 2.753 s by two, four gaps of 83 or
//     84 ms, and the null muxer saying their timestamps did not increase; counted so, every frame
//     on the source's timestamps and the source's pictures, in its order (the same MD5 sums).
//
// Rejected: the frames each file decodes to (120 for the cut above): the demuxer places from the
// start, the first packet's in that Matroska file, where the first frame decoded is 10 frames
// later, so the clip came over the end of the cut, 9 frames at 5.297 s and two at each of 5.339 s
// and 5.380 s. The leading pictures of a CRA picture decode to no frame in a file of their own
// either, and are frames of the stream once merged.
func concatFilesFrames(packets []ffmpeg.VideoPacketCount) (frames []int) {
	frames = make([]int, len(packets))
	for i, file := range packets {
		frames[i] = file.Packets - file.BeforeStart
		if i+1 < len(packets) {
			frames[i] += packets[i+1].BeforeStart
		}
	}
	return
}

// concatOutputFrames returns how many frames of the output's video the file of index i of the
// files whose video packets are given brings: its packets, less, for the first file, those before
// its first keyframe, which ffmpeg's stream copy leaves out (see ffmpeg.VideoPacketCount); a file
// after the first starts on a keyframe, or is refused (see concatCutFileRefusal).
//
// # WHY NOT THE DURATIONS OF THE LIST
//
// The durations the list gives the demuxer place each file from the start of the next (see
// concatVideoGaps): they add up to the frames of the files plus the gap of the first file's video,
// less the packets of the first file presented before its start. The total the command prints, and
// the progress bar of the merge counts to, is the time the output's video spans, the last frame's
// timestamp plus one frame less the first's. Summed from the durations, it was 11.428 s for the cut
// of concatFilesFrames before the whole clip, whose output spans 11.011 s (264 frames), 11.553 s
// for an MP4 cut by an input seek, 11 of its 144 packets before the start of its edit list, before
// the clip, whose output spans 12.012 s (288 frames), and 1.039 s for a single segment of open-GOP
// H.264 cut with its AAC audio by ffmpeg's segment muxer, its video 121 ms after its file, 2 of its
// 24 packets presented before its start, whose output spans 1.000 s (24 frames, on whole
// milliseconds). Counted so, the total was the span within 1 ms on each, and on 34 other merges
// of synthetic directories (the segments ffmpeg's segment muxer cuts from H.264 and HEVC, open and
// closed GOP, alone or with AAC or FLAC audio, in Matroska and MP4, mkvmerge's and split's segments,
// AV1 and FFV1 files), the output's timestamps being whole milliseconds. Not where ffmpeg's stream
// copy writes two of the first file's packets on one timestamp: a segment of open-GOP HEVC whose
// first packet is a CRA picture followed by 3 leading pictures, 26 packets, is given 1.084 s where
// its output spans 1.042 s, two of those leading pictures, which decode to no frame, written on one
// timestamp.
func concatOutputFrames(packets []ffmpeg.VideoPacketCount, i int) int {
	if i == 0 {
		return packets[i].Packets - packets[i].BeforeKeyframe
	}
	return packets[i].Packets
}

// concatVideoGaps returns how long after the start of its file the video of each file starts
// (ffmpeg.VideoPacketCount.VideoStartInFile: FFProbeStats.VideoStartInFile, the video's first
// packet's where ffprobe gives the video the file's start), or nil when a file does not tell.
// packets are the files' video packets, the same files as stats, in the same order.
//
// # WHY THE GAPS ARE IN THE DURATIONS
//
// The demuxer places a file from its start, the earliest of its streams' (the format's start,
// the smallest of its streams' in update_stream_timings, libavformat/demux.c), not from its
// video's: the video of a file lands its gap after the place of the file. A file's duration in
// the list is where the next file is placed from it, so for the video of the next file to come
// right after the frames of this one, the duration must hold this file's gap and not the next
// one's: frames·f + g_k − g_{k+1}. Files whose gaps are all equal get their frames alone, as
// before. ffmpeg's segment muxer cutting a stream with its AAC audio (-map 0 -c copy -f segment)
// makes files whose video starts from 0 to 175 ms after their file, the audio cut where the
// video is but its packets not on its frames: counted from the frames alone, the joins were off
// by those gaps (H.264 closed GOP: 90 ms between two frames), and further with the packets
// before a file's start counted in the file before it (open-GOP HEVC: 207 ms between two frames,
// then frames of 16 ms; open-GOP H.264: 114 ms). Counted with the gaps, every frame came one
// frame after the one before, in the three cases.
//
// A file whose gap is not known (a video none of whose packets has a presentation timestamp, or a
// start that can not be read) leaves every file without one: a gap taken as 0 for one file would
// move the next one by the other's. Such files are refused the snap too (see concatSnapFrameRate).
//
// # WHY THE START OF A SHORT VIDEO IS ITS FIRST PACKET'S
//
// ffprobe gives a short video the start of its file, or no start at all, not its first packet's
// (see WHY THE START FROM THE PACKETS in ffmpeg.CountVideoPackets), and the demuxer places its
// packets by their timestamps. Segments ffmpeg's segment muxer cut with their AAC audio from 6 s of
// 320x180 at 24000/1001, H.264 with two B-frames or HEVC with three, the second segment's video
// presented 48.98 ms after its file's start, read a gap of 0 for it: 1 frame long, the directory
// was refused, its next file's video starting 44.25 ms after its own file, longer than the 41.71 ms
// the one frame was then given; 2 frames long (and 3 for H.264), it merged with a step of 90 ms at
// the join then steps of 7 to 35 ms, up to 49.3 ms off the source's. H.264 without B-frames, the
// second segment of 1 to 7 frames given the start of its file where its first packet is presented
// 43.9 ms before it, merged with a step of 84 ms and two frames on one timestamp (2 to 6 frames).
// Read from the first packet, each came out with every frame 41 or 42 ms after the one before,
// within 0.71 ms of the source's, the source's pictures in its order. Segments of H.264 without
// B-frames holding their video alone, cut without -reset_timestamps, the second one of 1, 2, 3 or 6
// frames given no start, nor its file, left every gap unknown: the short segment came 1.043 s late
// and the 24 first frames of the next on the timestamp of its last frame. Its file placed from 0, as
// the demuxer places a file declaring no start, and its video from its first packet, every frame of
// the output had the source's timestamp, the source's pictures in its order.
func concatVideoGaps(stats []ffmpeg.FFProbeStats, packets []ffmpeg.VideoPacketCount) (gaps []time.Duration) {
	gaps = make([]time.Duration, len(stats))
	for i := range stats {
		gap, known := packets[i].VideoStartInFile(&stats[i])
		if !known {
			return nil
		}
		gaps[i] = gap
	}
	return
}

// concatSeconds is a gap as concat prints it: seconds with 6 decimals.
func concatSeconds(gap time.Duration) string {
	return strconv.FormatFloat(gap.Seconds(), 'f', 6, 64)
}

// concatAfterOrBefore words a time against a point it is counted from, a length never printed
// negative: "0.048980 s after", "0.000000 s after", or "0.043900 s before".
func concatAfterOrBefore(offset time.Duration) string {
	if offset < 0 {
		return concatSeconds(-offset) + " s before"
	}
	return concatSeconds(offset) + " s after"
}

// concatPlacementRefusal returns why the concat demuxer can not place the files of the given paths
// with the durations given, nil when it can: stats are their probes, gaps how long after the start of
// its file each video starts (see concatVideoGaps, nil when not known), the durations those of the
// list.
//
// # WHY THE RUNNING TOTAL OF THE DURATIONS
//
// The demuxer places the first file from 0 and every other file at the sum of the durations of the
// files before it, and refuses a list one of whose sums is below 0, the last one included, the whole
// list then (libavformat/concatdec.c of 9.0.2, concat_read_header: time + (uint64_t)user_duration >
// INT64_MAX). Measured on three files of 12 frames: durations of 0.5, -0.5 and 0.5 s, or of 0.5,
// -0.4 and 0.5 s, merged with status 0, and a first duration of -0.001 s, durations of 0.5, -0.501
// and 0.5 s, of 0.5, 0.5 and -1.001 s, and of 0.5, -0.5 and -0.001 s were refused, exit status 183
// (Invalid data found when processing input). A negative duration is not a defect: the duration of a
// file holds the gap of its video less the next one's (see concatVideoGaps), and the next video can
// start later after its file than this one ends after its own. A directory of segments ffmpeg's
// segment muxer cut with their audio from H.264 with two B-frames, the 1-frame one remuxed with its
// audio 0.1 s later, holds such a duration (-0.053562 s, the sum staying 0.998458 s), and the
// demuxer, given it, placed every frame within 0.71 ms of the source's. So only a sum below 0 is
// refused: a file whose video starts so long after the start of its file that its file would have to
// start before the first one's for its video to follow the frames before it. The video of a file
// ffprobe gives no start, holding its video alone, starts at its first packet's timestamp after the
// 0 the demuxer takes for the start of its file (see ffmpeg.VideoPacketCount.VideoStartInFile):
// segments of 1 or 2 packets cut without -reset_timestamps from a stream whose first file starts
// 83 ms after 0 lead there. A sum below 0 by the rounding of the timestamps alone is brought to 0
// before (see concatHeldDurations).
func concatPlacementRefusal(paths []string, stats []ffmpeg.FFProbeStats, durations, gaps []time.Duration) error {
	var placed time.Duration // where the demuxer places the next file, to the microsecond it reads
	for i := range durations {
		placed += durations[i].Round(time.Microsecond)
		if placed >= 0 {
			continue
		}
		if i+1 == len(durations) {
			return fmt.Errorf("the durations of the files add up to %s s before the start of the first file, which the concat demuxer refuses: the video of %s ends before that start",
				concatSeconds(-placed), shellescape.Quote(filepath.Base(paths[i])))
		}
		next := shellescape.Quote(filepath.Base(paths[i+1]))
		var why string
		if gaps != nil {
			var noStart string
			if format := stats[i+1].Format; format == nil || format.StartTime == "" || format.StartTime == "N/A" {
				noStart = " (its file declares no start, which the concat demuxer takes for 0)"
			}
			why = fmt.Sprintf(": its video starts %s the start of its file%s, and must start %s the start of the first file to follow the frames before it",
				concatAfterOrBefore(gaps[i+1]), noStart, concatAfterOrBefore(placed+gaps[i+1]))
		}
		return fmt.Errorf("the concat demuxer can not place %s%s, so its file would start %s s before the first file's, and the demuxer places no file there",
			next, why, concatSeconds(-placed))
	}
	return nil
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
// are in neither file. The cut of concatFilesFrames merged after the whole clip gave 266 frames
// where the two files decode to 264, with the durations counted from the packets (a frame at
// 6.340 s decoded between those at 5.923 s and 5.964 s) and as concatFilesFrames counts them (one
// at 6.423 s decoded between the same two). Merged first, those packets come before the first
// keyframe of the output, and ffmpeg's stream copy leaves them out: that file is taken. A stream
// copy converts nothing, so there is no right output to make of the others (see
// concatSameDeclarations).
//
// Two cuts of one clip made one after the other (its first 2 s, then the rest from 2 s with its
// packets before the first keyframe kept) came out with the clip's pictures but not on its
// timestamps, counted either way: nothing that merged right is refused.
func concatCutFileRefusal(path string) error {
	return fmt.Errorf("%s does not start its video on a keyframe (a stream copy cut between two keyframes starts on packets that decode against pictures before the cut): copied after another file, its first packets would be decoded against that file's pictures, so only the first file may start so",
		shellescape.Quote(filepath.Base(path)))
}

// concatReorderRefusal returns why the merge would misplace the first pictures of a file after the
// first, nil when it would not: read by another demuxer than the mov one, it declares that its
// decoder holds back two pictures or more beyond what the first file declares (ffprobe's
// has_b_frames: 0 without B-frames, 1 with, 2 with B-frames used as references), or one when it
// holds packets presented before its start.
//
// # WHY A REFUSAL
//
// Matroska holds no decoding timestamps. The demuxer of each file computes them from the
// presentation ones, none for as many first packets as its stream declares, and the concat demuxer
// gives those packets some, for the number the first file declares. After a file without B-frames,
// the second packet of a file with them, the picture its B-frames are predicted from, is given its
// presentation time, later than the pictures that follow it: the muxer moves the decoding times of
// those up to it, and then their presentation times. Two files of 48 frames at 24000/1001, H.264 or
// HEVC, -bf 0 then B-frames used as references: status 0, every picture right and in order, 3 or 4
// of them off their time, sharing one timestamp (2.169 s four times), and a decode at a constant
// frame rate dropping one and repeating others (BENCHMARKS.md, Files of a concat declaring other
// reordered pictures).
//
// # WHY TWO, AND WHY WHAT IS DECLARED
//
// 0 then 1 and 1 then 2 merged right, as did the reverse of each: the one packet left without a time
// is the keyframe, whose presentation time is the first of its file, or the reordering of the first
// file covers the second packet. With leading pictures, before the keyframe, both came out wrong. Files
// of one encoder and one set of options declare the same whatever they hold, one frame, a still
// picture or noise coded without a B-frame (libx264, libx265, h264_nvenc, hevc_nvenc, libopenh264):
// none is refused. Files of others are, though those whose second packet is their second picture merge
// right (no B-frame used, or none in the first pictures): telling them would be a rule on the pictures
// one encoder chose, for files whose settings differ anyway.
//
// encode refuses nothing for it: it takes the pictures of a pre-split directory's merge by their
// order, and its outputs had every picture on its time.
//
// # WHAT IT SAYS TO DO
//
// MP4 holds the decoding timestamps: each file stream-copied into MP4, the same pairs merged right.
// Of 18 frames or fewer it may declare another frame rate there, MP4's timestamps coming from
// Matroska's milliseconds (24/1 for 14 frames at 24000/1001, up to 18 frames at 30 fps, none at 25 and
// 50), and is refused for it: such files are to be encoded again.
//
// Rejected: writing other decoding timestamps in the snap of the merge (see ffmpeg.Concat) instead of
// refusing: every merge changed, encode's too, for files encoded with different settings.
func concatReorderRefusal(path, firstPath string, reordered, firstReordered int, packets ffmpeg.VideoPacketCount) error {
	allowed := firstReordered + 1
	if packets.BeforeStart > 0 {
		allowed = firstReordered
	}
	if packets.MovDemuxer || reordered <= allowed {
		return nil
	}
	return fmt.Errorf("%s declares has_b_frames=%d, the pictures its decoder waits for to put them in order, where %s declares %d, as a file encoded with B-frames does after one encoded without: Matroska holds no decoding timestamps, and the concat, computing those of its first pictures from what the first file declares, would give several of them one presentation timestamp; stream-copy every file into MP4, which holds them (ffmpeg -i in.mkv -map 0:V:0 -c copy out.mp4; under some 20 frames such a copy can declare another frame rate, and be refused for it), or encode the files again with one encoder and one set of options",
		shellescape.Quote(filepath.Base(path)), reordered, shellescape.Quote(filepath.Base(firstPath)), firstReordered)
}

// concatEditListSnapMargin is how much longer than half a frame the first picture of an MP4 file
// must be shown for the snap to put it and the next one on their own frames, and
// concatEditListUnsnappedTolerance how much its edit list may have taken off it in a merge that is
// not snapped (see concatEditListRefusal).
const (
	concatEditListSnapMargin         = time.Millisecond
	concatEditListUnsnappedTolerance = 210 * time.Microsecond
)

// concatEditListRefusal returns why an MP4 file of the given paths shows its first picture for too
// short a time to be merged right, nil when none does: packets are their video packets
// (ffmpeg.VideoPacketCount.FirstShown, FirstShortened), rates the frame rate each is merged at, and
// whyNotSnapped why their timestamps are not snapped to a frame grid, empty when they are (see
// concatSnapFrameRate).
//
// # WHY A REFUSAL
//
// An MP4 edit list can start inside a picture, and the mov demuxer shows that picture from the
// start of the edit, its next pictures keeping their timestamps (see WHY HOW LONG THE FIRST PICTURE
// IS SHOWN in ffmpeg.CountVideoPackets): ffmpeg -ss X -i clip -c copy, an input seek, makes such
// files. The concat demuxer places the file from that start, so its pictures, those the edit list
// hides included, which the merge into Matroska keeps, are off the frame grid of that start, and of
// the files placed after it, by what the edit list took off its first picture. Measured on MP4 files
// cut so every 0.05 s from 0.05 to 2.50 s, every 0.001 s around half a frame and around a whole one,
// and inside the clip's first picture, from 6 s of 320x180 at 24000/1001, H.264 with two B-frames and
// libx265 with three, each alone and with AAC audio, each cut merged first, second and last of three
// files, the two others the clip remuxed whole to MP4, then on such cuts of 6 s clips at 24000/1001,
// 25, 30000/1001 and 60000/1001 with a keyframe every second (every 0.05 s from 0.05 to 2.00 s, and
// every 0.1 ms where the first picture is shown half a frame -0.5 to +1.6 ms, merged as above; and,
// not snapped, each cut with AAC merged before and after the clip with its video 0.1 s after its
// audio, cut every 0.05 s and every 0.05 ms where the first picture is shown a frame -0.8 to 0 ms):
//   - Snapped, the snap puts each frame on the nearest frame of the grid. Where the second picture
//     came 21.65 ms or more after the first, every frame came one frame after the one before, the
//     pictures of the files in their order, in every position. From 21.20 to 21.50 ms the cut merged
//     first came out with frames on one timestamp and steps of 84 ms, up to 42.2 ms off, and at
//     21.08 ms and less every position did, status 0 each time: the first picture and the next one
//     put on one frame, or, the cut merged first, the frames placed after it half a frame off the
//     grid of the pictures its edit list hides, which come first, each put on one frame or the other
//     as the output's millisecond rounds it. So a file whose second picture comes no more than half a
//     frame and concatEditListSnapMargin after its first is refused: the output rounds each timestamp
//     to its millisecond before the snap, and the file's own timestamps can be rounded to the
//     millisecond too (those of a Matroska source), each by up to half a millisecond. Of the merges
//     that came out wrong at the four rates, the largest margin above half a frame was 0.69 to 0.70
//     ms. That refuses right merges, 90 of the 528 fine ones at 24000/1001, 210 at 25 and at
//     30000/1001 (and 70 of the 480 made every 0.05 s there), 76 at 60000/1001.
//   - Snapped, a file whose edit list leaves it one picture to show (a cut inside the last picture of
//     a clip, or by -ss and a -t shorter than a frame) shows it for a frame less what the edit list
//     took off it, and puts it that much after its place among the pictures the edit list hides: at
//     the four rates, cuts inside the last picture of the clips above, merged in the three places,
//     came out right where that was 20, 20, 16 and 7 ms or less, wrong from 21, 20, 17 and 8 ms on
//     (the clips' timestamps in milliseconds). So such a file is refused where it is half a frame less
//     concatEditListSnapMargin or more, the rule above read on that one picture, which refuses the
//     right merges at 20 ms (24000/1001), 19 and 20 ms (25) and 16 ms (30000/1001).
//   - Not snapped (files whose videos start at different times after their files), the frames keep
//     the files' timestamps, and the first picture comes as late against the others as the edit list
//     made it, read from the file (see WHY WHAT THE EDIT LIST TOOK OFF THE FIRST PICTURE in
//     ffmpeg.CountVideoPackets). Against the frame grid that fits the output best (each timestamp less
//     its index in frames, whose spread less the output's millisecond no common offset explains), the
//     merges were right, their spread beyond the millisecond 0.21 ms or less, where the edit list took
//     0.25, 0.80, 0.24 and 0.21 ms or less off the first picture at 24000/1001, 25, 30000/1001 and
//     60000/1001, and wrong from 0.30, 10, 0.29 and 0.26 ms on (no cut took between 0.80 and 10 ms at
//     25). So a file whose edit list took more than concatEditListUnsnappedTolerance off its first
//     picture is refused there, which refuses the right merges at 0.25 ms (24000/1001), 0.25 to 0.80
//     ms (25) and 0.24 ms (30000/1001). The merges let through spread 1.17, 0, 1.17 and 1.20 ms at
//     most at those rates: every frame within 0.6 ms of that grid. Files whose own timestamps were
//     rounded to the millisecond keep that rounding: segments of the segment muxer cut into MP4 from
//     a Matroska file at 1/1000 and 30000/1001, each starting from its own first picture, merged with
//     a spread of 1.97 ms, every frame within 1 ms of the source's timestamps, its pictures in their
//     order.
//
// Rejected:
//   - Refusing every MP4 file whose edit list hides packets, a criterion on the packets alone. Every
//     cut made every 0.05 s hides one packet at least, so it refuses the 82 of those 200 cuts that
//     merged right in every position, and it lets through the cuts made inside the first picture of
//     the clip, 0.03 and 0.04 s into it, whose edit list hides no packet and shows that picture for
//     11.71 and 1.71 ms: merged, frames on one timestamp, up to 42.2 ms off.
//   - Reading the time the first picture is shown where the timestamps are not snapped: an MP4 whose
//     timestamps were rounded to the millisecond before it was written shows its first picture for
//     41 ms at 24000/1001 and 33 ms at 30000/1001, its edit list taking nothing off it, so segments
//     of the segment muxer cut from a Matroska file at 1/1000 were refused, where their merge held the
//     source's pictures within a millisecond of its timestamps. Comparing the first gap with the
//     file's next ones would read the same files as cut too, those gaps being 41 or 42 ms.
//   - Reading what the edit list took off where the timestamps are snapped: the largest margin of a
//     wrong merge is the same read either way (0.69 to 0.70 ms), and at a margin of a millisecond it
//     refused 120 right merges more at 24000/1001 and 12 more at 30000/1001, as many at 25 and
//     60000/1001.
func concatEditListRefusal(paths []string, packets []ffmpeg.VideoPacketCount, rates []string, whyNotSnapped string) error {
	for i, file := range packets {
		if !file.FirstShownKnown && !file.FirstShortenedKnown {
			continue
		}
		frame, err := core.FramesDuration(1, rates[i])
		if err != nil {
			return fmt.Errorf("failed to compute the duration of a frame of %s: %w", shellescape.Quote(filepath.Base(paths[i])), err)
		}
		cause := "an MP4 edit list starting inside that picture, as ffmpeg -ss before -i with -c copy cuts, shows it from the start of the edit"
		if whyNotSnapped == "" {
			switch {
			case file.FirstShownKnown:
				if 2*file.FirstShown <= frame+2*concatEditListSnapMargin {
					return fmt.Errorf("%s shows its first picture for %s ms only, its second coming that long after it where a frame lasts %s ms (%s): no more than half a frame and %s ms, the snap to the frame grid puts the two pictures, or the files placed after it, on one timestamp",
						shellescape.Quote(filepath.Base(paths[i])), concatMilliseconds(file.FirstShown), concatMilliseconds(frame), cause,
						concatMilliseconds(concatEditListSnapMargin))
				}
			case 2*file.FirstShortened >= frame-2*concatEditListSnapMargin:
				// one presented picture: shown for a frame less what the edit list took off it
				return fmt.Errorf("%s shows its one picture %s ms after its place among the pictures its edit list hides, where a frame lasts %s ms (%s): half a frame less %s ms or more, the snap to the frame grid puts that picture, or the files placed after it, on the timestamp of the next one",
					shellescape.Quote(filepath.Base(paths[i])), concatMilliseconds(file.FirstShortened), concatMilliseconds(frame), cause,
					concatMilliseconds(concatEditListSnapMargin))
			}
			continue
		}
		if late := file.FirstShortened; file.FirstShortenedKnown && (late > concatEditListUnsnappedTolerance || -late > concatEditListUnsnappedTolerance) {
			return fmt.Errorf("%s shows its first picture %s ms after its place among its other pictures, where a frame lasts %s ms (%s), and the video timestamps of these files are not snapped to a frame grid (%s): that picture and the files placed after it would come %s ms off the frames of the others",
				shellescape.Quote(filepath.Base(paths[i])), concatMilliseconds(late), concatMilliseconds(frame), cause,
				whyNotSnapped, concatMilliseconds(max(late, -late)))
		}
	}
	return nil
}

// concatGapRefusal returns why the file at path, whose video is merged at frames of the given
// duration, can not be merged right, nil when it can: gap is the largest gap between two of its
// pictures next to each other in presentation order (ffmpeg.VideoPacketCount.LargestGap), and last
// tells that the file is the last one of the directory, or its only one.
//
// # WHY A REFUSAL
//
// The concat command gives each file the time of as many frames as it holds video packets (see
// concatFilesFrames), so its pictures must lie a frame apart, none missing. A stream copy cut by -t
// can leave out a picture presented before one it keeps (see WHY THE LARGEST GAP in
// ffmpeg.CountVideoPackets): from 6 s of H.264 with two B-frames at 24000/1001, a Matroska file
// holding the pictures at 0, 42 and 125 ms merged between the clip remuxed whole came out with two
// frames on one timestamp and a step of 83 ms; MP4 files cut by -ss and -t with a picture missing,
// their first picture shown 0 to 1 ms late, came out so merged first and second of three, and with a
// step of 125 ms merged last, status 0 each time. Cut by -ss 0.40, 0.459 and 1.13 s and -t 0.01 to
// 0.2 s from 6 s of H.264 and libx265 at 24000/1001, 25, 30000/1001 and 60000/1001, into Matroska and
// MP4, and merged between two copies of the clip whole, the 46 cuts merged wrong all left a frame and
// a half or more between two pictures, and none of the 17 merged right did. A gap of a frame and a
// half or more is refused:
// a picture missing makes it two frames, give or take the millisecond the timestamps of a file can
// be rounded to, and pictures a frame apart make it one.
//
// The last file, or a lone one, is refused too: no file comes after it, so nothing lands on its
// pictures, but the output holds its gap as the file does, a frame missing under the constant frame
// rate the output declares (a Matroska file of 3 s of H.264 at 24000/1001 holding B-frames, its
// picture at 1.293 s left out, merged last after the clip and alone by a build without this refusal,
// status 0: 143 and 71 frames, every one of the file's pictures, a step of 84 ms in each). The message
// says so there, where before another file it says what lands on the frames of that file.
func concatGapRefusal(path string, gap, frame time.Duration, last bool) error {
	if 2*gap < 3*frame {
		return nil
	}
	outcome := "its pictures after that gap would come on the frames of the file placed after it"
	if last {
		outcome = "the output would hold that gap, a frame missing under the constant frame rate it declares"
	}
	return fmt.Errorf("%s leaves %s ms between two of its pictures next to each other where a frame lasts %s ms, a picture missing between them (a stream copy cut with -t can keep a picture presented after one it leaves out): the concat gives each file the time of as many frames as it holds video packets, so %s",
		shellescape.Quote(filepath.Base(path)), concatMilliseconds(gap), concatMilliseconds(frame), outcome)
}

// concatCloseRefusal returns the refusal of the file at path, read by the mov demuxer and merged at
// frames of the given duration, when two of its pictures lie less than half a frame apart, nil when
// none do: smallest is the smallest gap between two of its pictures next to each other in
// presentation order, those its edit list hides included (ffmpeg.VideoPacketCount.SmallestGap).
//
// # WHY A REFUSAL
//
// The snap to the frame grid rounds each picture to the frame nearest to it, and the frames of a file
// are as many as its packets (see concatFilesFrames): two pictures less than half a frame apart can
// be put on one frame. ffmpeg writes such timestamps into MP4, one tick apart, for the leading pictures
// of an open-GOP HEVC CRA picture it was given none it could keep: a stream copy into MP4 started on
// that picture by an input seek (ffmpeg -ss X -i clip -c copy), and the remux into MP4 of the segments
// ffmpeg's segment muxer cut into Matroska with -reset_timestamps 1, whose leading pictures hold no
// timestamp (see concatNoTimestampRefusal). Hidden by the MP4 edit list, they are written by the
// concat all the same, as every packet an edit list hides at the start of a file is (see
// concatFilesFrames), and the build before this refusal merged such files with status 0: cut so from
// 6 s of noisy libx265 at 24000/1001 (x265's own frame decisions, a keyframe every 24 frames; -ss
// 1.303 -t 0.45) and merged before the clip remuxed whole to MP4, an output declaring 6250/219 fps,
// the average frame rate of the cut, 4 of its first 5 packets without a timestamp; merged after it,
// the cut's pictures decoded against the clip's, 143 frames where the two files show 158; the six
// remuxed segments of 6 s of open-GOP libx265, merged in their order, two frames on one timestamp and
// a step of 83 or 84 ms at four of their joins.
//
// Of the 17,423 MP4 files read on the synthetic directories of this and the earlier refusals, the
// smallest gap of 180 was one tick (0.0625 ms) and of every other one 0.959 frame or more, so the
// bound of half a frame lies far from both. Matroska files are not read so: their demuxer gives such
// pictures no timestamp, refused before this (see concatNoTimestampRefusal).
//
// # LIMITS
//
// The refusal reads the gap, not where the snap puts each picture: three pictures within three
// ticks can not reach three frames, but two pictures each less than half a frame off the grid,
// toward each other, are each rounded to a frame of their own. 4 s of 160x96 libx264 at 30 fps with
// two B-frames, cut into two MP4 files at 1/30000, the second with the presentation timestamps of
// its pictures 50 and 51 moved by +10 and -8 ms (decode timestamps untouched, so ffprobe still gives
// 30/1), merged with status 0 by the build before this refusal into 120 frames 33 or 34 ms apart,
// the frames of the two files decoded alone, in order (frame MD5 sums). That file, its pictures
// 15 ms apart, is refused all the same. As a source, such a file is of a variable frame rate to the
// count before its master (master on it: frames last from 15 ms to 44 ms).
func concatCloseRefusal(path string, smallest, frame time.Duration) error {
	if 2*smallest >= frame {
		return nil
	}
	return fmt.Errorf("%s presents two of its pictures %s ms apart where a frame lasts %s ms, less than half a frame: the snap to the frame grid can put two such pictures on one frame of the output, as it does the leading pictures of an open-GOP HEVC CRA picture that ffmpeg writes into MP4 one tick apart when it has no timestamp for them (a stream copy started on that picture by -ss before -i, or a remux of Matroska segments cut with -reset_timestamps 1)",
		shellescape.Quote(filepath.Base(path)), concatMilliseconds(smallest), concatMilliseconds(frame))
}

// concatHiddenEndRefusal is the refusal of a file holding video packets its MP4 edit list hides after
// its last picture, hidden of them.
//
// # WHY A REFUSAL
//
// The mov demuxer reads the packets of an edit list ending before the media up to the keyframe after
// its end (and the next one where the video reorders its pictures), and flags those after the end to
// be discarded (mov_fix_index, libavformat/mov.c of 9.0.2): a file trimmed at its end without
// re-encoding, by rewriting its edit list. Played alone it shows none of them, and the concat demuxer
// gives them to the stream copy, which writes them: 6 s of H.264 with two B-frames at 24000/1001
// remuxed to MP4 and its edit list ended at 2 s, 73 packets of which 25 after its last picture, 48
// frames shown, merged before the clip remuxed whole by the build before this refusal with status 0
// into 217 frames where the two files show 192, its file given the time of 73 frames, as many as its
// packets (see concatFilesFrames). Placing them right
// would mean leaving them out of a stream copy, which the concat demuxer does not do for one file of
// many: refused, naming the file. None of the 17,423 MP4 files read on the synthetic directories of
// the other refusals holds such a packet.
func concatHiddenEndRefusal(path string, hidden int) error {
	noun := "packets"
	if hidden == 1 {
		noun = "packet"
	}
	return fmt.Errorf("%s holds %d video %s its MP4 edit list hides after its last picture, as an edit list ending before the media does (a file trimmed at its end without re-encoding): the stream copy of the concat writes every packet of a file, so the output would show pictures this file does not show alone",
		shellescape.Quote(filepath.Base(path)), hidden, noun)
}

// concatSeveralEditsRefusal is the refusal of a file whose MP4 edit list holds several edits moving
// its video packets by different times (ffmpeg.SeveralEditsError).
//
// # WHY A REFUSAL
//
// The concat demuxer places a file from one start and the stream copy writes every packet of it,
// where the mov demuxer shows each edit's packets from that edit's own time, those two edits show
// twice, once for each: the time each picture is shown at can not be told from one start. Rewritten
// into two such edits (the first 3 s of 6 s of H.264 at 24000/1001 shown twice, the first 2 s shown
// twice, 2 s from 0 then 2 s from 3.003 s), MP4 copies of a clip merged with the clip whole by the
// concat command with status 0, before the edit list was read, into 338, 290 and 289 frames where
// the two files show 288, 240 and 240, 26 of their steps not a frame. Since it is read, the reading
// fails on them, and the command said so as a failure to read the file, naming the time the edit list
// takes off the first picture where the cause is the edits: the refusal names them.
func concatSeveralEditsRefusal(path string, several *ffmpeg.SeveralEditsError) error {
	return fmt.Errorf("%s holds an MP4 edit list of several edits, which move its video packets by different times (%s): the concat places a file from one start and writes every packet of it, so its pictures would not come where its edits show them",
		shellescape.Quote(filepath.Base(path)), several.Times())
}

// concatMilliseconds is a duration in milliseconds as concat prints it: 3 decimals.
func concatMilliseconds(duration time.Duration) string {
	return strconv.FormatFloat(float64(duration)/float64(time.Millisecond), 'f', 3, 64)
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
//     two frames, and frames of 0 to 83 ms. That was measured while each file's duration was its
//     frames alone, the joins then off by the differences of the gaps.
//
// Such files are merged as the demuxer places them, as before the snap existed: frames up to
// 1 ms off. Where the gaps differ, the durations hold them now (see concatVideoGaps), and the
// frames at the joins follow one another as elsewhere: on the segments ffmpeg's segment muxer
// cuts with their AAC audio, their videos 0 to 175 ms after their files, every frame within
// 0.7 ms of the source's, where the joins were gaps of 90 ms. Snapped, the same segments came out
// within 0.5 ms of it: the rule of the same gap could go with the gaps in the durations, which is
// not done here (it was measured on three directories of 144 frames at 23.976 fps alone).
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
// what the demuxer places a file with. packets, when given (the files' video packets, in the order
// of stats), give the start of a video ffprobe gave the start of its file or no start (see
// concatVideoGaps), a file declaring no start counted from 0, as the demuxer places it. The first
// packet of an audio stream sitting before 0, by the delay of its encoder (AAC, AC-3), is not part
// of it and needs no check: segments with AAC and with FLAC audio mixed in one list came out on one
// grid.
//
// # EDGE CASES
//
//   - A start that can not be told (a video none of whose packets has a presentation timestamp, a
//     start that can not be read, or, without packets, a start ffprobe can not give) can not be
//     compared: no snap.
//   - A file whose frames do not follow its declared frame rate is not detected, no frame is
//     decoded here. Its duration is already wrong in that case: it is computed from its
//     number of frames and its declared frame rate.
func concatSnapFrameRate(paths []string, stats []ffmpeg.FFProbeStats, packets []ffmpeg.VideoPacketCount, originalFrameRate string) (frameRate, whyNot string) {
	frameRate = originalFrameRate
	var firstGap time.Duration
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
		if packets != nil {
			gap, known = packets[i].VideoStartInFile(&stats[i])
		}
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
			return "", fmt.Sprintf("the video of %s starts %s the start of its file, the video of %s %s its own",
				name, concatAfterOrBefore(gap), shellescape.Quote(filepath.Base(paths[0])), concatAfterOrBefore(firstGap))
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
