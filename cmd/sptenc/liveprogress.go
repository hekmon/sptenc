package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/pipeline"
	"github.com/hekmon/sptenc/transnetv2"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/cunits/v3"
	"github.com/hekmon/liveprogress/v2"
	"github.com/muesli/termenv"
)

/*
 * Progress bar runes
 *
 * Each level of the hierarchy uses a rune matching what it counts:
 *   - segments (default WithMultiplyRunes): '×' discrete pieces of a file
 *   - file:  '━' one continuous line, the pieces merged together
 */

// fileProgressRunes is used for any step working on a whole file: the global progress of a search,
// and every step before the split or after the merge (the merge included).
var fileProgressRunes = liveprogress.BarRunes{
	LeftEnd:  '❮', // https://www.compart.com/unicode/U+276E
	Fill:     '━', // https://www.compart.com/unicode/U+2501
	Head:     '━', // https://www.compart.com/unicode/U+2501
	Empty:    ' ', // https://www.compart.com/unicode/U+0020
	RightEnd: '❯', // https://www.compart.com/unicode/U+276F
}

// formatSpeed writes the speed ffmpeg reports with the precision ffmpeg gives it, three significant
// digits (its progress reads 0.853x, 1.62x, 24.1x, 382x), keeping the trailing zeros ffmpeg drops: a
// steady speed reported as 24x then 24.1x would change the width of the bar's line at every report.
// The width then stays the same from 1x to 99.9x. A fixed number of decimals would drop a digit
// ffmpeg gave (1.62x as 1.6x with one) or invent one (24.1x as 24.10x with two). From 1000x on
// ffmpeg writes an exponent (1.25e+04x), written out here (12500x).
func formatSpeed(speed float64) string {
	var decimals int
	switch {
	case speed < 1:
		decimals = 3
	case speed < 10:
		decimals = 2
	case speed < 100:
		decimals = 1
	}
	return strconv.FormatFloat(speed, 'f', decimals, 64)
}

/*
 * Master
 */

// liveCountNbFrames is liveProbeVideoCF for callers only interested in the exact number of frames.
func liveCountNbFrames(ctx context.Context, inputFilePath string, debug bool, dec ffmpeg.HWDecoderConfig) (nbFrames int, err error) {
	videoInfos, _, err := liveProbeVideoCF(ctx, inputFilePath, debug, dec)
	if err != nil {
		return
	}
	return videoInfos.NbReadFrames, nil
}

// liveProbeVideoCF returns the video stream of the file along with what can only be known by
// decoding it entirely (CF: count frames): its exact number of frames and how long they last.
// Decoders incompatible with the codec of the file are ignored (software decode).
func liveProbeVideoCF(ctx context.Context, inputFilePath string, debug bool, dec ffmpeg.HWDecoderConfig) (
	videoInfos *ffmpeg.FFProbeBinaryStream, duration time.Duration, err error) {
	mediaInfos, err := getStreamsInfos(ctx, inputFilePath, debug)
	if err != nil {
		return
	}
	return liveCountProbedVideo(ctx, inputFilePath, mediaInfos, debug, dec, false)
}

// liveCountProbedVideo is liveProbeVideoCF given the probe of the file (see getStreamsInfos),
// which it does not run again. With timestamps, the presentation timestamp of every frame decoded
// is kept too (see ffmpeg.CountFramesConfig.Timestamps).
func liveCountProbedVideo(ctx context.Context, inputFilePath string, mediaInfos ffmpeg.FFProbeStats, debug bool, dec ffmpeg.HWDecoderConfig,
	timestamps bool) (
	videoInfos *ffmpeg.FFProbeBinaryStream, duration time.Duration, err error) {
	duration = mediaInfos.Format.Duration
	if videoInfos = mediaInfos.VideoTrackSkippingCovers(); videoInfos == nil {
		err = errors.New("input file has no video stream" + onlyCovers(mediaInfos))
		return
	}
	var start time.Duration // the progress of a count keeping the file's timestamps starts there
	if timestamps {
		if seconds, parseErr := strconv.ParseFloat(mediaInfos.Format.StartTime, 64); parseErr == nil {
			start = time.Duration(seconds * float64(time.Second))
		}
	}
	frames, err := liveCountFrames(ctx, inputFilePath, videoInfos.CodecName, duration, debug, dec, timestamps, start)
	if err != nil {
		return
	}
	videoInfos.SetReadFrames(frames)
	return
}

func liveCountFrames(ctx context.Context, path string, codec ffmpeg.CodecName, duration time.Duration, debug bool, dec ffmpeg.HWDecoderConfig,
	timestamps bool, start time.Duration) (
	frames ffmpeg.ReadFrames, err error) {
	// prepare live progress
	var currentStats ffmpeg.ProgressStats
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(duration)),
		liveprogress.WithRunes(fileProgressRunes),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "   Counting | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if currentStats.CurrentFrame == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" left | %d %s | speed: %sx", currentStats.CurrentFrame, framesNoun, formatSpeed(currentStats.Speed))
		}),
	)
	defer liveprogress.RemoveBar(bar)
	progress := func(stats ffmpeg.ProgressStats) {
		currentStats = stats
		bar.CurrentSet(uint64(max(stats.Time-start, 0)))
	}
	// exec ffmpeg
	return ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{
		// Input
		Path:            path,
		Codec:           codec,
		HWDecoderConfig: dec,
		Timestamps:      timestamps,
		// Reporting
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		FFMPEGStatsReport: progress,
	})
}

func liveFFV1Master(ctx context.Context, inputFilePath, finalFile string, nbFrames int, debug bool, masterConfig ffmpeg.FFV1VideoMasterConfig) (err error) {
	// prepare live progress
	encodeBar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(nbFrames)),
		liveprogress.WithRunes(fileProgressRunes),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "     Encode | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if bar.Total() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" left | %d/%d %s", bar.Current(), bar.Total(), framesNoun)
		}),
	)
	defer liveprogress.RemoveBar(encodeBar)
	progress := func(stats ffmpeg.ProgressStats) {
		encodeBar.CurrentSet(uint64(stats.CurrentFrame))
	}
	// build config
	config := ffmpeg.FFV1VideoMasterConfig{
		InputFilePath:   inputFilePath,
		RGBToYUV:        masterConfig.RGBToYUV,
		GrayRange:       masterConfig.GrayRange,
		OutputFilePath:  finalFile,
		SegmentsDir:     masterConfig.SegmentsDir,
		ScenesFrames:    masterConfig.ScenesFrames,
		NVDec:           masterConfig.NVDec,
		NVDevice:        masterConfig.NVDevice,
		VAAPIDec:        masterConfig.VAAPIDec,
		VAAPIDevice:     masterConfig.VAAPIDevice,
		D3D12Dec:        masterConfig.D3D12Dec,
		D3D12Device:     masterConfig.D3D12Device,
		VideoToolboxDec: masterConfig.VideoToolboxDec,
		RawFrames:       masterConfig.RawFrames,
		RawFormat:       masterConfig.RawFormat,
		RawWidth:        masterConfig.RawWidth,
		RawHeight:       masterConfig.RawHeight,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		StatsReport: progress,
	}
	// encode
	return ffmpeg.FFV1VideoMaster(ctx, config)
}

/*
 * Split
 */

// liveSegmentsMasters writes the master of every segment of a pre-split directory (see
// writeSegmentsMasters), one after the other, with one bar over their total duration.
func liveSegmentsMasters(ctx context.Context, segments, masters []string, durations []time.Duration,
	rgbToYUV ffmpeg.YUVMatrix, grayRange ffmpeg.GrayRange, debug bool) (err error) {
	var total time.Duration
	for _, duration := range durations {
		total += duration
	}
	var (
		done         time.Duration // the segments converted already
		current      int
		currentStats ffmpeg.ProgressStats
	)
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(total)),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return " Converting | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | segment %d/%d | speed: %sx", current+1, len(segments), formatSpeed(currentStats.Speed))
		}),
	)
	defer liveprogress.RemoveBar(bar)
	for current = range segments {
		if err = ffmpeg.FFV1VideoMaster(ctx, ffmpeg.FFV1VideoMasterConfig{
			InputFilePath:  segments[current],
			RGBToYUV:       rgbToYUV,
			GrayRange:      grayRange,
			OutputFilePath: masters[current],
			Debug: func(s string) {
				if debug {
					fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
				}
			},
			RuntimeError: func(err error) {
				printRuntimeError(ctx, liveprogress.Bypass(), "", err)
			},
			StatsReport: func(stats ffmpeg.ProgressStats) {
				currentStats = stats
				bar.CurrentSet(uint64(done + stats.Time))
			},
		}); err != nil {
			return fmt.Errorf("segment %s: %w", shellescape.Quote(filepath.Base(segments[current])), err)
		}
		done += durations[current]
		bar.CurrentSet(uint64(done))
	}
	return
}

// liveCountSegmentsFrames counts the frames of every segment of a pre-split directory by decoding
// them (see checkSegmentsFrames), one after the other, with one bar over their total duration
// (durations, as their containers declare them), and returns their sum. A segment whose count fails
// ends the count, named: the search would fail on the same count, once it had encoded the segments
// before it. The cancellation of the run is returned as it is.
func liveCountSegmentsFrames(ctx context.Context, segments []string, durations []time.Duration, debug bool,
	dec ffmpeg.HWDecoderConfig) (total int, err error) {
	var all time.Duration
	for _, duration := range durations {
		all += duration
	}
	var (
		done         time.Duration // the segments counted already
		current      int
		currentStats ffmpeg.ProgressStats
	)
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(all)),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "   Counting | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | segment %d/%d | speed: %sx", current+1, len(segments), formatSpeed(currentStats.Speed))
		}),
	)
	defer liveprogress.RemoveBar(bar)
	for current = range segments {
		frames, countErr := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{
			Path:            segments[current],
			HWDecoderConfig: dec,
			Debug: func(s string) {
				if debug {
					fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
				}
			},
			RuntimeError: func(err error) {
				printRuntimeError(ctx, liveprogress.Bypass(), "", err)
			},
			FFMPEGStatsReport: func(stats ffmpeg.ProgressStats) {
				currentStats = stats
				bar.CurrentSet(uint64(done + stats.Time))
			},
		})
		if countErr != nil {
			if countCancelled(ctx, countErr) {
				return 0, countErr
			}
			return 0, fmt.Errorf("failed to count the frames of segment %s: %w", shellescape.Quote(filepath.Base(segments[current])), countErr)
		}
		total += frames.Nb
		done += durations[current]
		bar.CurrentSet(uint64(done))
	}
	return
}

// sceneScorer computes the probabilities of each window of frames the scene detection scores, in
// the child process running the network (probabilitiesCommand, the only reader): nil for
// TransNetV2's network with its embedded weights, the only scorer outside tests, which give the
// child, run for real, a scorer telling which frame each probability belongs to.
var sceneScorer transnetv2.Scorer

// liveDetectScenes detects the scenes of a file at the threshold given, with a progress bar (see
// pipeline.DetectScenesTransNetV2). It is the single entry point of scene detection: every command
// detecting scenes goes through it. decoder is the hardware decoder of the source, frameRate the
// frame rate of its video stream (r_frame_rate), which the time of a scene and the progress are
// computed from. The frames are converted to RGB as each declares, an RGB source not converted at
// all: the matrix an RGB source is converted to YUV with is the master's and the final VMAF's
// business, not the detection's. Before the detection starts, it prints which code computes the
// network (kernelSentence), once per call: this process's, the child running the network being
// this very executable in the same environment.
//
// It returns the scenes and the frames of the video stream, counted by the detection: the network
// gives one probability per frame. The end of the last scene is computed from them, totalDuration,
// the container's, being only good for the progress bar: a subtitle or an audio stream can end long
// after the video.
//
// grayRange is the range of a gray video when the caller has read it, empty otherwise: the detection
// then reads it (see ffmpeg.FeedFramesConfig.GrayRange).
//
// The network runs in a child process, this executable started again (os.Executable, not a
// lookup in the PATH) as probabilitiesCommand, at the idle priority (see runNetworkInChild): there
// is no other way, a failure to start it fails the detection.
//
// # WHAT THE BAR SHOWS
//
// The work is done when the network has given a probability for every frame, so the bar follows
// the probabilities received from the child, against the frames the source is expected to hold
// (its duration at its frame rate: the exact count is only known once decoded). The frames fed,
// the frames ffmpeg decoded and the feed wrote to the relay towards the child, are shown next to
// them: the network works on windows of frames, and the probabilities trail the frames fed by the
// frames waiting in the relay, the pipes and the child (see runNetworkInChild), so the two differ
// during the run and meet at its end.
func liveDetectScenes(ctx context.Context, path string, threshold float64, totalDuration time.Duration,
	frameRate string, debug bool, decoder ffmpeg.HWDecoderConfig, grayRange ffmpeg.GrayRange) (scenes []ffmpeg.Scene, frames int, err error) {
	// which code computes the network, before it starts: where there is no assembly kernel, what
	// makes the detection slow
	fmt.Fprintf(liveprogress.Bypass(), "\t%s\n", kernelSentence(transnetv2.Kernel()))
	// the frames expected, the total of the bar
	var expected uint64 = 1
	if rate, rateErr := parseFrameRateLocal(frameRate); rateErr == nil && rate > 0 {
		expected = max(1, uint64(math.Round(totalDuration.Seconds()*rate)))
	}
	// live progress: the reports come from other goroutines than the bar's rendering
	var fed, scored atomic.Int64
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(expected),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "  Detecting | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if fed.Load() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" left | %d %s fed | %d scored", fed.Load(), framesNoun, scored.Load())
		}),
	)
	defer liveprogress.RemoveBar(bar)
	// Execute scene detection, the network in a child process: this very executable
	executable, err := os.Executable()
	if err != nil {
		return nil, 0, fmt.Errorf("finding the sptenc executable to run TransNetV2 with: %w", err)
	}
	debugReport := func(s string) {
		if debug {
			fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
		}
	}
	runtimeError := func(err error) {
		printRuntimeError(ctx, liveprogress.Bypass(), "", err)
	}
	runNetwork := childNetworkRunner(executable, runtimeError, debugReport)
	scenes, err = pipeline.DetectScenesTransNetV2(ctx, pipeline.TransNetV2ScenesConfig{
		Path:      path,
		Threshold: threshold,
		FrameRate: frameRate,
		HWDecoder: decoder,
		GrayRange: grayRange,
		RunNetwork: func(ctx context.Context, config transnetv2.DetectConfig) (probabilities []float32, err error) {
			probabilities, err = runNetwork(ctx, config)
			frames = len(probabilities)
			return
		},
		Debug:           debugReport,
		RuntimeError:    runtimeError,
		FramesFedReport: func(frames int) { fed.Store(int64(frames)) },
		ProbabilitiesReport: func(probabilities int) {
			scored.Store(int64(probabilities))
			bar.CurrentSet(min(uint64(probabilities), expected)) // the duration only gives an estimate
		},
	})
	return
}

// scenesFrames returns the frames to cut at (frames, not times: see ffmpeg.Scene).
func scenesFrames(scenes []ffmpeg.Scene) (frames []int) {
	frames = make([]int, len(scenes))
	for i, scene := range scenes {
		frames[i] = scene.Frame
	}
	return
}

func liveSplitScenes(ctx context.Context, path, outputDir string, totalDuration time.Duration, scenes []ffmpeg.Scene, debug bool) (err error) {
	// live progress for splitting
	var currentStats ffmpeg.ProgressStats
	bar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(totalDuration)),
		liveprogress.WithRunes(fileProgressRunes),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "  Splitting | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | speed: %sx", formatSpeed(currentStats.Speed))
		}),
	)
	defer liveprogress.RemoveBar(bar)
	progress := func(stats ffmpeg.ProgressStats) {
		currentStats = stats
		bar.CurrentSet(uint64(stats.Time))
	}
	// Execute segmentation
	return ffmpeg.Segment(ctx, ffmpeg.SegmentConfig{
		// Input
		Input: path,
		// Output
		ScenesFrames: scenesFrames(scenes),
		OutputDir:    outputDir,
		// Reporting
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		FFMPEGStatsReport: progress,
	})
}

/*
 * Encode
 */

// liveConcatDuration merges the files of the concat command, each where placed puts it (see
// concatPlaces), their video alone, the stream of index videoStreamIndex in each (see
// ffmpeg.ConcatConfig.VideoStreamIndex), snapped to the frame grid of frameRate. The merge is then read
// back: one that does not hold the frames of the files, each at its time, is an error (see
// concatMergeError), as is one that can not be read, and its output is removed.
func liveConcatDuration(ctx context.Context, workingDir, outputFile string, segments []string, placed concatPlacement, frameRate string,
	videoStreamIndex int, debug bool) (err error) {
	concatList, err := ffmpeg.GenerateConcatList(workingDir, segments, placed.durations)
	if err != nil {
		err = fmt.Errorf("failed to generate concat list file: %w", err)
		return
	}
	var speed float64
	concatBar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(placed.total)),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "     Concat | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | speed: %sx", formatSpeed(speed))
		}),
	)
	defer liveprogress.RemoveBar(concatBar)
	progress := func(stats ffmpeg.ProgressStats) {
		concatBar.CurrentSet(uint64(max(stats.Time, 0))) // ffmpeg counts it in decode timestamps, which start below 0
		speed = stats.Speed
	}
	if err = ffmpeg.Concat(ctx, ffmpeg.ConcatConfig{
		ConcatListPath: concatList,
		ConcatUnsafe:   true,
		OutputPath:     outputFile,
		// The concat command writes the video of its files and nothing else: one thing is
		// compared between them and one thing is written. Audio cut on video keyframes is
		// another matter, and the audio of the output is to come from the original media file,
		// with the remux command (see the concat command's description)
		VideoOnly:        true,
		VideoStreamIndex: videoStreamIndex,
		FrameRate:        frameRate,
		FirstFrame:       &placed.firstFrame,
		// The output is the user's path, not the working directory --debug keeps: a failed merge
		// leaves nothing there, the command refusing an existing output on the next run (see
		// ffmpeg.Concat, WHAT A FAILED MERGE LEAVES)
		KeepFailedOutput: false,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		FFMPEGStatsReport: progress,
	}); err != nil {
		return
	}
	// Read the merge back
	written, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{
		Path: outputFile,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
	})
	if err != nil {
		err = fmt.Errorf("failed to read the merge back: %w", err)
	} else if err = concatMergeError(written, placed.frames, frameRate); err != nil {
		err = fmt.Errorf("the merge does not hold the frames of the files, each at its time: %w", err)
	}
	if err != nil {
		if removeErr := os.Remove(outputFile); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to remove the output: %w", removeErr))
		}
	}
	return
}

/*
 * Probe
 */

func getStreamsInfos(ctx context.Context, path string, debug bool) (stats ffmpeg.FFProbeStats, err error) {
	return probeStreams(ctx, path, false, debug)
}

// firstFrameSideData returns the reader of the side data of the first frame of the video of a file
// (see ffmpeg.FirstFrameSideData), its command line printed with debug.
func firstFrameSideData(path string, debug bool) func(context.Context) (ffmpeg.FFProbeFrame, error) {
	return func(ctx context.Context) (ffmpeg.FFProbeFrame, error) {
		return ffmpeg.FirstFrameSideData(ctx, ffmpeg.FirstFrameSideDataConfig{
			Path: path,
			Debug: func(s string) {
				if debug {
					fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
				}
			},
		})
	}
}

func probeStreams(ctx context.Context, path string, countPackets, debug bool) (stats ffmpeg.FFProbeStats, err error) {
	return probeStreamsTo(ctx, liveprogress.Bypass(), path, countPackets, debug)
}

// probeStreamsTo is probeStreams printing what it prints (its command line with debug, its runtime
// errors) on out.
func probeStreamsTo(ctx context.Context, out io.Writer, path string, countPackets, debug bool) (stats ffmpeg.FFProbeStats, err error) {
	return ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{
		// Input
		Path:         path,
		CountPackets: countPackets,
		// Reporting
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(out, "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, out, "", err)
		},
	})
}

// printRuntimeError prints err on w as an "ERROR: " line, prefix before it, unless ctx is
// cancelled: every runtime error callback of the commands goes through it, the failures a running
// step reports while it goes on (a line of ffmpeg's standard error, its progress pipe ending
// without its last block, a priority that could not be lowered). Once the run's context is
// cancelled, which only a signal does, its children are killed by it, and the pipes of a killed
// ffmpeg end without their last block: "error reading ffmpeg progress: unexpected end" was the
// cancel's doing, not a failure, and printed it read as a crash of ffmpeg where the user had asked
// the run to stop. main then says the run was interrupted (reportRunEnd). The ffmpeg package does
// not know why its pipe ended, and does not decide this: its callers do.
func printRuntimeError(ctx context.Context, w io.Writer, prefix string, err error) {
	if ctx.Err() != nil {
		return
	}
	fmt.Fprintf(w, "%sERROR: %s\n", prefix, err)
}

// LiveQPSearch received and process search progress signals to translate them as terminal UI progress
// it implements the core.QPSearchCallbacks interface required by core.FindAllSegmentsQP()
type LiveQPSearch struct {
	// Context is the run's: once it is cancelled, Error prints nothing
	Context     context.Context
	PrintDebug  bool
	Concurrency int
	leftOut     sync.Map // what warnLeftOut told of, without its causes
	// Global progress
	globalProgressBar    *liveprogress.Bar
	globalNbSegmentsDone int
	globalAllSegmentSize cunits.Bits
	globalAccess         sync.Mutex
	/*
	 * Per worker
	 */
	// Segment progress (title + qp candidates listing, see segmentCandidates)
	segmentsCurrent          []int
	segmentsStatusLine       []*liveprogress.CustomLine
	segmentsCandidates       []segmentCandidates
	segmentsCandidatesAccess []sync.Mutex
	failedCandidateStyle     termenv.Style
	passedCandidateStyle     termenv.Style
	vmafQPCandidateStyle     termenv.Style
	// File analysis (the bar is in time, the frames counted so far are shown next to it)
	analysisProgressBars []*liveprogress.Bar
	analysisFrames       []atomic.Int64
	// Encode
	encodeProgressBars []*liveprogress.Bar
	// VMAF
	vmafProgressBars []*liveprogress.Bar
}

func (to *LiveQPSearch) Start(totalSegments int, globalDuration time.Duration) {
	to.segmentsCurrent = make([]int, to.Concurrency)
	to.segmentsStatusLine = make([]*liveprogress.CustomLine, to.Concurrency)
	to.segmentsCandidates = make([]segmentCandidates, to.Concurrency)
	to.segmentsCandidatesAccess = make([]sync.Mutex, to.Concurrency)
	termenvProfile := liveprogress.GetTermProfile()
	to.failedCandidateStyle = termenvProfile.String().CrossOut()
	to.passedCandidateStyle = termenvProfile.String().Underline()
	to.vmafQPCandidateStyle = termenvProfile.String().Bold()
	to.analysisProgressBars = make([]*liveprogress.Bar, to.Concurrency)
	to.analysisFrames = make([]atomic.Int64, to.Concurrency)
	to.encodeProgressBars = make([]*liveprogress.Bar, to.Concurrency)
	to.vmafProgressBars = make([]*liveprogress.Bar, to.Concurrency)
	to.globalProgressBar = liveprogress.SetMainLineAsBar(
		liveprogress.WithTotal(uint64(globalDuration)),
		liveprogress.WithRunes(fileProgressRunes),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			if to.Concurrency > 1 {
				return "        Progress | "
			}
			return "   Progress | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			to.globalAccess.Lock()
			done, size := to.globalNbSegmentsDone, to.globalAllSegmentSize
			to.globalAccess.Unlock()
			segmentsNoun := "segments"
			if totalSegments == 1 {
				segmentsNoun = "segment"
			}
			return fmt.Sprintf(" left | %d/%d %s | %s",
				done, totalSegments, segmentsNoun, size,
			)
		}),
	)
}

func (to *LiveQPSearch) Stop() {
	for index, line := range to.segmentsStatusLine {
		if line != nil {
			liveprogress.RemoveCustomLine(line)
			to.segmentsStatusLine[index] = nil
		}
	}
	for index, bar := range to.analysisProgressBars {
		if bar != nil {
			liveprogress.RemoveBar(bar)
			to.analysisProgressBars[index] = nil
		}
	}
	for index, bar := range to.encodeProgressBars {
		if bar != nil {
			liveprogress.RemoveBar(bar)
			to.encodeProgressBars[index] = nil
		}
	}
	for index, bar := range to.vmafProgressBars {
		if bar != nil {
			liveprogress.RemoveBar(bar)
			to.vmafProgressBars[index] = nil
		}
	}
	if to.globalProgressBar != nil {
		liveprogress.RemoveBar(to.globalProgressBar)
		to.globalProgressBar = nil
	}
}

// Debug, Warning and Error are safe for concurrent use: liveprogress.Bypass()
// serializes writes internally with a mutex, so interleaved output is not possible.

func (to *LiveQPSearch) Debug(workerID int, format string, a ...any) {
	if !to.PrintDebug {
		return
	}
	if to.Concurrency > 1 {
		fmt.Fprintln(liveprogress.Bypass(), fmt.Sprintf("[worker %d] DEBUG: ", workerID)+fmt.Sprintf(format, a...))
	} else {
		fmt.Fprintln(liveprogress.Bypass(), "DEBUG: "+fmt.Sprintf(format, a...))
	}
}

func (to *LiveQPSearch) Warning(workerID int, format string, a ...any) {
	if to.Concurrency > 1 {
		fmt.Fprintln(liveprogress.Bypass(), fmt.Sprintf("[worker %d] WARNING: ", workerID)+fmt.Sprintf(format, a...))
	} else {
		fmt.Fprintln(liveprogress.Bypass(), "WARNING: "+fmt.Sprintf(format, a...))
	}
}

// warnLeftOut prints on w, for an error telling of the static metadata an encode goes without
// (ffmpeg.ErrHDRStaticLeftOut), a warning, the encode being good, and once for each value left out: every encode of a
// source tells the same, and its cause, after the text of ErrHDRStaticLeftOut, may name the files of that encode (a file
// that can not be renamed). It tells whether err is such a one.
func (to *LiveQPSearch) warnLeftOut(w io.Writer, err error) bool {
	if !errors.Is(err, ffmpeg.ErrHDRStaticLeftOut) {
		return false
	}
	what, _, _ := strings.Cut(err.Error(), ffmpeg.ErrHDRStaticLeftOut.Error())
	if _, said := to.leftOut.LoadOrStore(what, nil); !said && to.Context.Err() == nil {
		fmt.Fprintf(w, "WARNING: %s\n", err)
	}
	return true
}

// Error prints nothing once the run is cancelled (see printRuntimeError): core reports through it
// the progress pipe of an encode or of a VMAF pass the cancel killed, and the encode it could not
// remove, which the removal of the working directory at the end of encode reports in its place.
func (to *LiveQPSearch) Error(workerID int, err error) {
	if to.warnLeftOut(liveprogress.Bypass(), err) {
		return
	}
	if to.Concurrency > 1 {
		printRuntimeError(to.Context, liveprogress.Bypass(), fmt.Sprintf("[worker %d] ", workerID), err)
	} else {
		printRuntimeError(to.Context, liveprogress.Bypass(), "", err)
	}
}

func (to *LiveQPSearch) OnSegmentStart(workerID, segmentIndex int, segmentPath string) {
	to.segmentsCurrent[workerID] = segmentIndex
	to.segmentsCandidatesAccess[workerID].Lock()
	to.segmentsCandidates[workerID].reset()
	to.segmentsCandidatesAccess[workerID].Unlock()
	if to.segmentsStatusLine[workerID] != nil {
		liveprogress.RemoveCustomLine(to.segmentsStatusLine[workerID])
		// no need to nullify we are about to reset it
	}
	to.segmentsStatusLine[workerID] = liveprogress.AddCustomLine(func() string {
		to.segmentsCandidatesAccess[workerID].Lock()
		candidates := to.segmentsCandidates[workerID].render(to.failedCandidateStyle.Styled,
			to.passedCandidateStyle.Styled, to.vmafQPCandidateStyle.Styled)
		to.segmentsCandidatesAccess[workerID].Unlock()
		if candidates == "" {
			// first step is to analyse source files for total number of frames, no candidate yet
			if to.Concurrency > 1 {
				return fmt.Sprintf(" [#%d]    Segment | %d - Searching for optimal QP...", workerID, segmentIndex+1)
			}
			return fmt.Sprintf("    Segment | %d - Searching for optimal QP...", segmentIndex+1)
		}
		if to.Concurrency > 1 {
			return fmt.Sprintf(" [#%d]    Segment | %d - Searching for optimal QP: %s", workerID, segmentIndex+1, candidates)
		}
		return fmt.Sprintf("    Segment | %d - Searching for optimal QP: %s", segmentIndex+1, candidates)
	})
}

func (to *LiveQPSearch) OnSegmentNewCandidate(workerID, qpCandidate int) {
	to.segmentsCandidatesAccess[workerID].Lock()
	to.segmentsCandidates[workerID].search = append(to.segmentsCandidates[workerID].search, liveCandidate{qp: qpCandidate})
	to.segmentsCandidatesAccess[workerID].Unlock()
}

func (to *LiveQPSearch) OnSegmentCandidateDone(workerID, qpCandidate int, passed bool) {
	to.segmentsCandidatesAccess[workerID].Lock()
	markCandidate(to.segmentsCandidates[workerID].search, qpCandidate, passed)
	to.segmentsCandidatesAccess[workerID].Unlock()
}

func (to *LiveQPSearch) OnSegmentCAMBIStart(workerID, vmafQP int) {
	to.segmentsCandidatesAccess[workerID].Lock()
	to.segmentsCandidates[workerID].vmafQP = vmafQP
	to.segmentsCandidatesAccess[workerID].Unlock()
}

func (to *LiveQPSearch) OnSegmentCAMBICandidate(workerID, qpCandidate int) {
	to.segmentsCandidatesAccess[workerID].Lock()
	to.segmentsCandidates[workerID].walk = append(to.segmentsCandidates[workerID].walk, liveCandidate{qp: qpCandidate})
	to.segmentsCandidatesAccess[workerID].Unlock()
}

func (to *LiveQPSearch) OnSegmentCAMBICandidateDone(workerID, qpCandidate int, passed bool) {
	to.segmentsCandidatesAccess[workerID].Lock()
	markCandidate(to.segmentsCandidates[workerID].walk, qpCandidate, passed)
	to.segmentsCandidatesAccess[workerID].Unlock()
}

// segmentDoneLine returns the line logged for a finished segment: the QP kept, and when the CAMBI
// stage lowered it, the QP of the VMAF search and the QPs its walk tried.
func segmentDoneLine(segmentIndex int, segment core.SegmentResult, workerID, concurrency int) string {
	framesNoun, attemptsNoun := "frames", "attempts"
	if segment.Frames == 1 {
		framesNoun = "frame"
	}
	if segment.Attempts == 1 {
		attemptsNoun = "attempt"
	}
	line := fmt.Sprintf("\tSegment %d: QP %d selected for this segment of %d %s (%d %s)",
		segmentIndex+1, segment.QP, segment.Frames, framesNoun, segment.Attempts, attemptsNoun)
	if segment.QP < segment.VMAFQP {
		walk := make([]string, len(segment.CAMBIWalk))
		for i, qp := range segment.CAMBIWalk {
			walk[i] = strconv.Itoa(qp)
		}
		line += fmt.Sprintf(", lowered from QP %d by the CAMBI gate (walk: %s)", segment.VMAFQP, strings.Join(walk, " "))
	}
	if concurrency > 1 {
		line += fmt.Sprintf(" [worker #%d]", workerID)
	}
	return line
}

// segmentCandidates is what the live line of a worker shows of the search of its segment: the QPs
// the VMAF search encoded, the one it found once the CAMBI stage starts, and the QPs of the walk.
type segmentCandidates struct {
	search []liveCandidate
	vmafQP int // the QP the VMAF search found, -1 until the CAMBI stage starts
	walk   []liveCandidate
}

// liveCandidate is a QP of the live line, measured or being measured.
type liveCandidate struct {
	qp     int
	done   bool
	passed bool
}

// reset empties the candidates for a new segment, keeping their capacity.
func (sc *segmentCandidates) reset() {
	sc.search, sc.vmafQP, sc.walk = sc.search[:0], -1, sc.walk[:0]
}

// markCandidate records the result of the last candidate of qp.
func markCandidate(candidates []liveCandidate, qp int, passed bool) {
	for i := len(candidates) - 1; i >= 0; i-- {
		if candidates[i].qp == qp {
			candidates[i].done, candidates[i].passed = true, passed
			return
		}
	}
}

// render returns the candidates as the live line shows them: the QPs measured struck when they
// failed and underlined when they passed, the one being measured plain, the QP the VMAF search
// found in bold on top of its mark (struck for a VMAF best effort), and the walk of the CAMBI stage
// after a "· CAMBI" label, alone while the banding of that QP is being measured.
func (sc segmentCandidates) render(failed, passed, vmafQP func(string) string) string {
	parts := make([]string, 0, len(sc.search)+1+len(sc.walk))
	for _, candidate := range sc.search {
		text := candidate.text(failed, passed)
		if candidate.qp == sc.vmafQP {
			text = vmafQP(text)
		}
		parts = append(parts, text)
	}
	if sc.vmafQP >= 0 {
		parts = append(parts, "· CAMBI")
		for _, candidate := range sc.walk {
			parts = append(parts, candidate.text(failed, passed))
		}
	}
	return strings.Join(parts, " ")
}

// text returns the QP of the candidate, struck when it failed, underlined when it passed, plain
// while it is being measured.
func (lc liveCandidate) text(failed, passed func(string) string) string {
	switch {
	case !lc.done:
		return strconv.Itoa(lc.qp)
	case lc.passed:
		return passed(strconv.Itoa(lc.qp))
	default:
		return failed(strconv.Itoa(lc.qp))
	}
}

func (to *LiveQPSearch) OnSegmentAnalysisStart(workerID int, duration time.Duration) {
	if to.analysisProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.analysisProgressBars[workerID])
		// no need to nullify we are about to reset it
	}
	to.analysisFrames[workerID].Store(0)
	to.analysisProgressBars[workerID] = liveprogress.AddBar(
		liveprogress.WithTotal(uint64(duration)),
		liveprogress.WithMultiplyRunes(),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			if to.Concurrency > 1 {
				return fmt.Sprintf(" [#%d]   Counting | ", workerID)
			}
			return "   Counting | "
		}),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if to.analysisFrames[workerID].Load() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" | %d %s", to.analysisFrames[workerID].Load(), framesNoun)
		}),
	)
}

func (to *LiveQPSearch) OnSegmentAnalysisProgress(workerID int, stats core.ProgressStats) {
	if to.analysisProgressBars[workerID] != nil {
		to.analysisFrames[workerID].Store(int64(stats.CurrentFrame))
		to.analysisProgressBars[workerID].CurrentSet(uint64(stats.Time))
	}
}

func (to *LiveQPSearch) OnSegmentAnalysisStop(workerID int) {
	if to.analysisProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.analysisProgressBars[workerID])
		to.analysisProgressBars[workerID] = nil
	}
}

func (to *LiveQPSearch) OnSegmentEncodeStart(workerID, totalFrames int) {
	if to.encodeProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.encodeProgressBars[workerID])
	}
	to.encodeProgressBars[workerID] = liveprogress.AddBar(
		liveprogress.WithTotal(uint64(totalFrames)),
		liveprogress.WithMultiplyRunes(),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			if to.Concurrency > 1 {
				return fmt.Sprintf(" [#%d]     Encode | ", workerID)
			}
			return "     Encode | "
		}),
		// liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		// liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if bar.Total() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" | %d/%d %s", bar.Current(), bar.Total(), framesNoun)
		}),
	)
}

func (to *LiveQPSearch) OnSegmentEncodeProgress(workerID int, stats core.ProgressStats) {
	if to.encodeProgressBars[workerID] != nil {
		to.encodeProgressBars[workerID].CurrentSet(uint64(stats.CurrentFrame))
	}
}

func (to *LiveQPSearch) OnSegmentEncodeStop(workerID int) {
	if to.encodeProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.encodeProgressBars[workerID])
		to.encodeProgressBars[workerID] = nil
	}
}

func (to *LiveQPSearch) OnSegmentVMAFStart(workerID, totalFrames int) {
	if to.vmafProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.vmafProgressBars[workerID])
	}
	to.vmafProgressBars[workerID] = liveprogress.AddBar(
		liveprogress.WithTotal(uint64(totalFrames)),
		liveprogress.WithMultiplyRunes(),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			if to.Concurrency > 1 {
				return fmt.Sprintf(" [#%d]       VMAF | ", workerID)
			}
			return "       VMAF | "
		}),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if bar.Total() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" | %d/%d %s", bar.Current(), bar.Total(), framesNoun)
		}),
	)
}

func (to *LiveQPSearch) OnSegmentVMAFProgress(workerID int, stats core.ProgressStats) {
	if to.vmafProgressBars[workerID] != nil {
		to.vmafProgressBars[workerID].CurrentSet(uint64(stats.CurrentFrame))
	}
}

func (to *LiveQPSearch) OnSegmentVMAFStop(workerID int) {
	if to.vmafProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.vmafProgressBars[workerID])
		to.vmafProgressBars[workerID] = nil
	}
}

func (to *LiveQPSearch) OnSegmentDone(workerID int, segment core.SegmentResult,
	currentTotalDuration time.Duration, currentTotalSize int64) {
	// Clean up this worker's child UI elements
	if to.segmentsStatusLine[workerID] != nil {
		liveprogress.RemoveCustomLine(to.segmentsStatusLine[workerID])
		to.segmentsStatusLine[workerID] = nil
	}
	if to.analysisProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.analysisProgressBars[workerID])
		to.analysisProgressBars[workerID] = nil
	}
	if to.encodeProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.encodeProgressBars[workerID])
		to.encodeProgressBars[workerID] = nil
	}
	if to.vmafProgressBars[workerID] != nil {
		liveprogress.RemoveBar(to.vmafProgressBars[workerID])
		to.vmafProgressBars[workerID] = nil
	}
	// Finished segment data
	fmt.Fprintln(liveprogress.Bypass(), segmentDoneLine(to.segmentsCurrent[workerID], segment, workerID, to.Concurrency))
	// Global progress
	newSize := cunits.ImportInBytes(float64(currentTotalSize))
	to.globalAccess.Lock()
	if to.globalProgressBar != nil && uint64(currentTotalDuration) > to.globalProgressBar.Current() {
		to.globalProgressBar.CurrentSet(uint64(currentTotalDuration))
	}
	to.globalNbSegmentsDone++
	if newSize > to.globalAllSegmentSize {
		to.globalAllSegmentSize = newSize
	}
	to.globalAccess.Unlock()
}

/*
 * VMAF
 */

func liveVMAF(ctx context.Context, config ffmpeg.VMAFComputeConfig, totalFrames int, debug bool) (
	stats ffmpeg.VMAFReport, err error) {
	bypass := liveprogress.Bypass()
	barOpts := []liveprogress.BarOption{
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "       VMAF | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if bar.Total() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" left | %d/%d %s", bar.Current(), bar.Total(), framesNoun)
		}),
	}
	if totalFrames > 0 {
		barOpts = append(barOpts, liveprogress.WithTotal(uint64(totalFrames)))
	}
	vmafBar := liveprogress.AddBar(barOpts...)
	defer liveprogress.RemoveBar(vmafBar)
	// Inject progress into config (preserve caller callbacks if any)
	origStatsReport := config.FFMPEGStatsReport
	config.FFMPEGStatsReport = func(stats ffmpeg.ProgressStats) {
		vmafBar.CurrentSet(uint64(stats.CurrentFrame))
		if origStatsReport != nil {
			origStatsReport(stats)
		}
	}
	origDebug := config.Debug
	config.Debug = func(s string) {
		if debug {
			fmt.Fprintf(bypass, "DEBUG: %s\n", s)
		}
		if origDebug != nil {
			origDebug(s)
		}
	}
	origRuntimeError := config.RuntimeError
	config.RuntimeError = func(err error) {
		printRuntimeError(ctx, bypass, "", err)
		if origRuntimeError != nil {
			origRuntimeError(err)
		}
	}
	return ffmpeg.VMAFCompute(ctx, config)
}

// liveConcat merges the segments of the encode pipeline, each lasting its duration, their video
// timestamps snapped to the frame grid of frameRate when it is given (see ffmpeg.Concat), and
// keeps their video alone when videoOnly is set, the stream of index videoStreamIndex in each (see
// ffmpeg.ConcatConfig.VideoStreamIndex).
func liveConcat(ctx context.Context, workingDir, outputFile string, segments []string, segmentsDurations []time.Duration, frameRate string,
	videoOnly bool, videoStreamIndex int, totalFrames int, debug bool) (err error) {
	concatList, err := ffmpeg.GenerateConcatList(workingDir, segments, segmentsDurations)
	if err != nil {
		err = fmt.Errorf("failed to generate concat list file: %w", err)
		return
	}
	concatBar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(totalFrames)),
		liveprogress.WithRunes(fileProgressRunes),
		// liveprogress.WithWidth(barsWidth),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "     Concat | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			framesNoun := "frames"
			if bar.Total() == 1 {
				framesNoun = "frame"
			}
			return fmt.Sprintf(" left | %d/%d %s", bar.Current(), bar.Total(), framesNoun)
		}),
	)
	defer liveprogress.RemoveBar(concatBar)
	progress := func(stats ffmpeg.ProgressStats) {
		concatBar.CurrentSet(uint64(stats.CurrentFrame))
	}
	return ffmpeg.Concat(ctx, ffmpeg.ConcatConfig{
		ConcatListPath:   concatList,
		ConcatUnsafe:     true,
		OutputPath:       outputFile,
		VideoOnly:        videoOnly,
		VideoStreamIndex: videoStreamIndex,
		FrameRate:        frameRate,
		// The merges of encode are written in its working directory, which is left for inspection
		// when the run fails but by an interruption, and with --debug, and removed whole otherwise:
		// what a failed ffmpeg wrote there is what to inspect, and the next run writes into a
		// directory of its own
		KeepFailedOutput: true,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		FFMPEGStatsReport: progress,
	})
}

// liveFinalVMAF computes the final VMAF on the fully encoded/concatenated output: the score the
// thresholds gated, the other score of a model fed with CAMBI, and the banding when the CAMBI gate
// is on (see vmafSetup.finalMeasures), in one pass, or with an HDR model in two, the banding in a
// pass of its own (see ffmpeg.VMAFCompute), the progress bar running once per pass. It is used by
// the encode pipeline as the last quality-check step. Both files are decoded by dec when their codec allows
// it (software decode otherwise). An RGB source is converted to YUV with sourceRGBToYUV, as its
// master was (see ffmpeg.VMAFComputeConfig.ReferenceRGBToYUV), and so is a gray one in limited range,
// told by grayRange (see ffmpeg.VMAFComputeConfig.ReferenceGrayRange).
func liveFinalVMAF(ctx context.Context, source, distorted string, videoStream *ffmpeg.FFProbeBinaryStream, totalFrames int,
	sourceRGBToYUV ffmpeg.YUVMatrix, grayRange ffmpeg.GrayRange, setup vmafSetup, debug bool, dec ffmpeg.HWDecoderConfig, sourceInSoftware bool) (summary ffmpeg.VMAFSummary, err error) {
	report, err := liveVMAF(ctx, ffmpeg.VMAFComputeConfig{
		ReferencePath:       source,
		ReferenceRGBToYUV:   sourceRGBToYUV,
		ReferenceGrayRange:  grayRange,
		DistortedPath:       distorted,
		InputFrameRate:      videoStream.RFrameRate,
		NbFrames:            totalFrames,
		ReportPath:          distorted + "_vmaf.json",
		Model:               setup.model,
		ModelCAMBI:          setup.modelCAMBI,
		Measures:            setup.finalMeasures(),
		HDRModel:            setup.hdr,
		BandingPQ:           setup.bandingPQ,
		Relabel:             setup.relabel,
		HWDecoderConfig:     dec,
		ReferenceInSoftware: sourceInSoftware,
	}, totalFrames, debug)
	if err != nil {
		return
	}
	return report.Summary(setup.score, setup.modelCAMBI)
}

/*
 * Post-processing
 */

// liveRemuxSwapVideo runs ffmpeg.RemuxSwapVideo under a progress bar. newVideoName names the new
// video in the line printed for each of the color range, the matrix, the transfer and the primaries
// the output takes from the original file because the new video declares none ("the encoded video"
// for a pre-split directory, "the new video" for the remux command); empty, nothing is printed,
// which is the case of an encode of a file, whose encodes are made of the original file itself.
// durationsFromRate gives the new video's packets the duration of a frame at its rate on the
// output's clock, for the merged encodes of encode alone (see
// ffmpeg.RemuxSwapVideoConfig.NewVideoDurationsFromRate). Those lines are said here because the
// remux alone knows what it took from which file: verifyColorMetadata, which only encode runs,
// reads the output. The bar runs twice where the tracks of the original are read first, its name
// telling which: that read goes to files in tmpDir.
func liveRemuxSwapVideo(ctx context.Context, originalFile, newVideoFile, outputFile, tmpDir string, encodeToFLAC bool, tags ffmpeg.FFMEGTags,
	expectedDuration time.Duration, newVideoName string, durationsFromRate, debug bool) (err error) {
	var currentStats ffmpeg.ProgressStats
	step := "   Remuxing | "
	remuxBar := liveprogress.AddBar(
		liveprogress.WithTotal(uint64(expectedDuration)),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return step
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return fmt.Sprintf(" left | speed: %sx", formatSpeed(currentStats.Speed))
		}),
	)
	defer liveprogress.RemoveBar(remuxBar)
	progress := func(stats ffmpeg.ProgressStats) {
		currentStats = stats
		remuxBar.CurrentSet(uint64(min(max(0, stats.Time), expectedDuration)))
	}
	var originalColor func(property, value string)
	if newVideoName != "" {
		originalColor = func(property, value string) {
			fmt.Fprintf(liveprogress.Bypass(), "WARNING: output %s (%s) is the original file's: %s declares none\n",
				property, value, newVideoName)
		}
	}
	return ffmpeg.RemuxSwapVideo(ctx, ffmpeg.RemuxSwapVideoConfig{
		OriginalFile:   originalFile,
		NewVideoFile:   newVideoFile,
		OutputFilePath: outputFile,
		EncodeToFLAC:   encodeToFLAC,
		TempDir:        tmpDir,
		Tags:           tags,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		FFMPEGStatsReport: func(stats ffmpeg.ProgressStats) {
			step = "   Remuxing | "
			progress(stats)
		},
		TracksStatsReport: func(stats ffmpeg.ProgressStats) {
			step = "   Reading the tracks | "
			progress(stats)
		},
		OriginalColor: originalColor,
		DataStreamsLeftOut: func(streams []*ffmpeg.FFProbeBinaryStream) {
			fmt.Fprintln(liveprogress.Bypass(), dataStreamsLeftOutLine(streams))
		},
		SubtitlesToSubRip: func(streams []*ffmpeg.FFProbeBinaryStream) {
			fmt.Fprintln(liveprogress.Bypass(), subtitlesToSubRipLine(streams))
		},
		SubtitlesLeftOut: func(streams []*ffmpeg.FFProbeBinaryStream) {
			fmt.Fprintln(liveprogress.Bypass(), subtitlesLeftOutLine(streams))
		},
		AudioConverted: func(converted []ffmpeg.RemuxAudioConversion) {
			fmt.Fprintln(liveprogress.Bypass(), audioConvertedLine(converted))
		},
		AudioLeftOut: func(refused, silent, unread []*ffmpeg.FFProbeBinaryStream) {
			if len(refused) > 0 {
				fmt.Fprintln(liveprogress.Bypass(), audioRefusedLine(refused, false))
			}
			if len(silent) > 0 {
				fmt.Fprintln(liveprogress.Bypass(), audioSilentLine(silent))
			}
			if len(unread) > 0 {
				fmt.Fprintln(liveprogress.Bypass(), audioUnreadLine(unread))
			}
		},
		WholeFileRead: func() {
			fmt.Fprintln(liveprogress.Bypass(), wholeFileReadLine)
		},
		NewVideoDurationsFromRate: durationsFromRate,
	})
}

// dataStreamsLeftOutLine is the line saying which data streams of the original file the remux
// leaves out, Matroska holding none (see ffmpeg.RemuxSwapVideo): each by its index in the original
// and what ffprobe tells of it, its codec (the tag of the codec when ffprobe names none, as for a
// timecode track, tmcd) and the handler name the file gives it. A plain line and not a warning, as
// concat says what it does not copy: Matroska has no place for them, and there is nothing to do.
// Printed before ffmpeg runs, as every line of the remux is.
func dataStreamsLeftOutLine(streams []*ffmpeg.FFProbeBinaryStream) string {
	return "\tLeft out of the output, Matroska holding no data streams: the original file's " +
		describeStreams("data stream", streams, "handler_name")
}

// subtitlesToSubRipLine is the line saying which subtitle streams of the original file the remux
// converts to SubRip, Matroska not holding their codec (see ffmpeg.RemuxSubtitle): each by its
// index in the original, its codec, and the language and the title the file gives it, which the
// converted stream keeps. Printed before ffmpeg runs.
func subtitlesToSubRipLine(streams []*ffmpeg.FFProbeBinaryStream) string {
	what := "its codec"
	if len(streams) > 1 {
		what = "their codecs"
	}
	return "\tConverted to SubRip, Matroska not holding " + what + ": the original file's " +
		describeStreams("subtitle stream", streams, "language", "title")
}

// subtitlesLeftOutLine is the line saying which subtitle streams of the original file the remux
// leaves out, Matroska not holding their codec and no conversion keeping their text (see
// ffmpeg.RemuxSubtitle), each described as subtitlesToSubRipLine describes it. Printed before
// ffmpeg runs.
func subtitlesLeftOutLine(streams []*ffmpeg.FFProbeBinaryStream) string {
	what := "its codec and no conversion keeping its text"
	if len(streams) > 1 {
		what = "their codecs and no conversion keeping their text"
	}
	return "\tLeft out of the output, Matroska not holding " + what + ": the original file's " +
		describeStreams("subtitle stream", streams, "language", "title")
}

// audioConvertedLine is the line saying which audio streams of the original file the remux converts,
// Matroska not holding their codec (see ffmpeg.RemuxAudioConversion): each described as
// subtitlesToSubRipLine describes a subtitle stream, with what it is converted to. Without loss for PCM:
// of another codec, what ffmpeg decodes is kept, which can not be coded back into what was read. Printed
// before ffmpeg runs.
func audioConvertedLine(converted []ffmpeg.RemuxAudioConversion) string {
	described, how := make([]string, len(converted)), " without loss"
	for i, conversion := range converted {
		if codec := string(conversion.Stream.CodecName); !strings.HasPrefix(codec, "pcm_") && codec != "s302m" {
			how = ""
		}
		described[i] = strings.TrimPrefix(describeStreams("audio stream", []*ffmpeg.FFProbeBinaryStream{conversion.Stream}, "language", "title"), "audio stream ") +
			" to " + conversion.Encoder
	}
	what, kind := "its codec", "audio stream "
	if len(converted) > 1 {
		what, kind = "their codecs", "audio streams "
	}
	return "\tConverted" + how + ", Matroska not holding " + what + ": the original file's " + kind + strings.Join(described, ", ")
}

// wholeFileReadLine is the line said before the original file is read whole to find its audio starting
// late (see ffmpeg.RemuxSwapVideoConfig.WholeFileRead), which can take minutes and has no progress.
const wholeFileReadLine = "\tReading the whole original file to find the audio that starts late in it..."

// audioRefusedLine is the line saying which audio streams of the original file the remux leaves out,
// ffmpeg not decoding their codec, and Matroska not holding it (see ffmpeg.RemuxAudioRefused). A
// warning: the output lacks a sound the original has. planned for the line said before the search (see
// warnAudioRefused).
func audioRefusedLine(streams []*ffmpeg.FFProbeBinaryStream, planned bool) string {
	when := "left"
	if planned {
		when = "to be left"
	}
	what := "its codec and ffmpeg not decoding it"
	if len(streams) > 1 {
		what = "their codecs and ffmpeg not decoding them"
	}
	return "WARNING: " + when + " out of the output, Matroska not holding " + what + ": the original file's " +
		describeStreams("audio stream", streams, "language", "title")
}

// audioUnreadLine is the line saying which audio streams of the original file the remux leaves out, the
// search for their packets having failed: the error comes before it. A warning: they can hold sound.
func audioUnreadLine(streams []*ffmpeg.FFProbeBinaryStream) string {
	return "WARNING: left out of the output, their packets not found, the search for them having failed: the original file's " +
		describeStreams("audio stream", streams, "language", "title")
}

// audioSilentLine is the line saying which audio streams of the original file the remux leaves out,
// declared by the file without a packet.
func audioSilentLine(streams []*ffmpeg.FFProbeBinaryStream) string {
	return "\tLeft out of the output, holding no sound: the original file's " +
		describeStreams("audio stream", streams, "language", "title")
}

// describeStreams names the streams given, of the kind given ("data stream", in the plural for
// more than one), each by its index in the original and what ffprobe tells of it: its codec (the
// tag of the codec when ffprobe names none, as for a timecode track, tmcd, a tag of bytes such as
// [6][0][0][0] left out) and the values of the tags named, in that order, whatever the case of
// their keys (a language of "und", undetermined, left out).
func describeStreams(kind string, streams []*ffmpeg.FFProbeBinaryStream, tags ...string) string {
	described := make([]string, len(streams))
	for i, stream := range streams {
		var what []string
		if codec := string(stream.CodecName); codec != "" && codec != "unknown" {
			what = append(what, codec)
		} else if tag := stream.CodecTagString; tag != "" && !strings.Contains(tag, "[") {
			what = append(what, tag)
		}
		for _, tag := range tags {
			for name, value := range stream.Tags {
				if strings.EqualFold(name, tag) && value != "" && (tag != "language" || value != "und") {
					what = append(what, value)
					break
				}
			}
		}
		described[i] = strconv.Itoa(stream.Index)
		if len(what) > 0 {
			described[i] += " (" + strings.Join(what, ", ") + ")"
		}
	}
	if len(streams) > 1 {
		kind += "s"
	}
	return kind + " " + strings.Join(described, ", ")
}

func liveGenerateMKVStats(ctx context.Context, outputPath string, debug bool) (err error) {
	mkvStatsBar := liveprogress.AddBar(
		liveprogress.WithTotal(100),
		liveprogress.WithRunes(fileProgressRunes),
		liveprogress.WithSameAutoSizeInternalPadding(true, false),
		liveprogress.WithPrependDecorator(func(bar *liveprogress.Bar) string {
			return "  MKV Stats | "
		}),
		liveprogress.WithPrependTimeElapsed(liveprogress.BaseStyle()),
		liveprogress.WithAppendPercent(liveprogress.BaseStyle()),
		liveprogress.WithAppendTimeRemaining(liveprogress.BaseStyle()),
		liveprogress.WithAppendDecorator(func(bar *liveprogress.Bar) string {
			return " left"
		}),
	)
	defer liveprogress.RemoveBar(mkvStatsBar)
	return mkvtoolnix.GenerateMKVStats(ctx, mkvtoolnix.GenerateMKVStatsConfig{
		Path: outputPath,
		Debug: func(s string) {
			if debug {
				fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", s)
			}
		},
		RuntimeError: func(err error) {
			printRuntimeError(ctx, liveprogress.Bypass(), "", err)
		},
		ProgressReport: func(percent int) {
			mkvStatsBar.CurrentSet(uint64(percent))
		},
	})
}

// addOriginalCovers adds the covers of the original file (the pictures attached to it, see
// ffmpeg.Cover) to the output, a Matroska file the remux wrote, and says so on one line. dir is an
// existing directory of the run where the covers are extracted. Nothing is started for an original
// without a cover. allAdded tells whether every cover was attached. err is returned only when ctx
// is cancelled: a cover that can not be added is a warning naming it, and the run goes on.
//
// # WHY THE COVERS ARE ADDED AFTER THE REMUX
//
// ffmpeg reads a cover as a video stream of one picture, and a stream copy writes it back into
// Matroska as a video track and not as an attachment, which moves every stream of the output (see
// ffmpeg.RemuxSwapVideo, its stream mapping). The remux leaves them out, and mkvpropedit attaches
// each one again here, with the file name, the MIME type and the description the original
// declares (see ffmpeg.FileCovers). The video and audio packets of the output are the same as
// without them (timestamps and sizes, checked with ffprobe), and its other attachments, fonts
// among them, are the remux's.
//
// # WHY A COVER THAT CAN NOT BE ADDED IS A WARNING
//
// The output holds everything else by then: its video, what the original holds beside it but its
// covers, and its tags; for encode, after a search that can take days. Failing the run there would
// throw that output away for a picture the original still holds. Each cover is extracted on its
// own (see ffmpeg.ExtractCover), so a cover that can not be is the only one left out, and the
// warning names the covers left out and why. A failure of mkvpropedit while it wrote may leave the
// file damaged (its status 1 means warnings after which the file "might be ok or not",
// mkvpropedit(1)): encode's statistics step, which runs mkvpropedit on the output next and fails
// the run when it fails, is the check of that; the remux command has none (not run: no such
// failure could be caused).
func addOriginalCovers(ctx context.Context, original *ffmpeg.FFProbeStats, originalFile, outputFile, dir string, debug bool) (allAdded bool, err error) {
	bypass := liveprogress.Bypass()
	printDebug := func(s string) {
		if debug {
			fmt.Fprintf(bypass, "DEBUG: %s\n", s)
		}
	}
	quoted := func(covers []ffmpeg.Cover) string {
		names := make([]string, len(covers))
		for i, cover := range covers {
			names[i] = shellescape.Quote(cover.Name)
		}
		return strings.Join(names, ", ")
	}
	allAdded = true
	var extracted []ffmpeg.Cover
	for _, cover := range ffmpeg.FileCovers(original) {
		if cover.MIMEType == "" {
			fmt.Fprintf(bypass, "WARNING: the original file's cover %s (stream %d) was not added to the output: its MIME type is declared nowhere\n",
				shellescape.Quote(cover.Name), cover.StreamIndex)
			allAdded = false
			continue
		}
		written, extractErr := ffmpeg.ExtractCover(ctx, ffmpeg.ExtractCoverConfig{
			File:  originalFile,
			Cover: cover,
			Dir:   dir,
			Debug: printDebug,
		})
		if extractErr != nil {
			if ctx.Err() != nil {
				return false, fmt.Errorf("failed to add the original file's covers to the output: %w", extractErr)
			}
			fmt.Fprintf(bypass, "WARNING: the original file's cover %s was not added to the output: failed to extract it: %s\n",
				shellescape.Quote(cover.Name), extractErr)
			allAdded = false
			continue
		}
		extracted = append(extracted, written)
	}
	if len(extracted) == 0 {
		return allAdded, nil
	}
	attachments := make([]mkvtoolnix.Attachment, len(extracted))
	for i, cover := range extracted {
		attachments[i] = mkvtoolnix.Attachment{
			Path:        cover.Path,
			Name:        cover.Name,
			MIMEType:    cover.MIMEType,
			Description: cover.Description,
		}
	}
	if attachErr := mkvtoolnix.AddAttachments(ctx, mkvtoolnix.AddAttachmentsConfig{
		Path:        outputFile,
		Attachments: attachments,
		OptionsDir:  dir,
		Debug:       printDebug,
	}); attachErr != nil {
		if ctx.Err() != nil {
			return false, fmt.Errorf("failed to add the original file's covers to the output: %w", attachErr)
		}
		what := "cover %s was"
		if len(extracted) > 1 {
			what = "covers %s were"
		}
		fmt.Fprintf(bypass, "WARNING: the original file's "+what+" not added to the output: failed to attach them: %s\n",
			quoted(extracted), attachErr)
		return false, nil
	}
	if len(extracted) == 1 {
		fmt.Fprintf(bypass, "\tAdded the original file's cover %s to the output\n", quoted(extracted))
	} else {
		fmt.Fprintf(bypass, "\tAdded the original file's %d covers to the output: %s\n", len(extracted), quoted(extracted))
	}
	return allAdded, nil
}
