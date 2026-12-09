package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/internal/childprocess"

	"github.com/hekmon/processpriority"
)

const (
	// SegmentOutputFormat is the filename pattern used when splitting a video into segments.
	SegmentOutputFormat = "seg_%06d.mkv"
)

// SegmentConfig holds the configuration for Segment.
type SegmentConfig struct {
	// Input
	Input string
	// Output
	// ScenesFrames holds, for each scene but the first, the index (from 0) of its first frame:
	// see Scene for why cuts are frames and not times. Must be strictly increasing.
	// If empty, the whole input becomes the first (and only) segment.
	ScenesFrames []int
	OutputDir    string
	// Reporting
	Debug             func(msg string)
	RuntimeError      func(err error) // non fatal errors
	FFMPEGStatsReport func(stats ProgressStats)
}

// Segment splits a video into segments at the provided frames using ffmpeg's segment muxer.
// It stream copies, so the input must be an all-intra master (see FFV1VideoMaster): every frame
// is a keyframe there, and every cut is exact. Cutting the source directly fails two ways:
//   - a cut can only happen on a keyframe: the muxer waits for the next one otherwise;
//   - with open GOPs, even a cut on a keyframe loses frames: some frames reference frames of
//     another group, which the cut can leave in a different segment, so the decoder drops them
//     and every cut shortens the video a little more, a drift against the audio that
//     accumulates (measured with ffmpeg on x265 and x264 open GOP clips: up to 4 frames lost
//     per cut, 0.66 s after 4 cuts once the x265 segments were re-encoded and merged).
func Segment(ctx context.Context, config SegmentConfig) (err error) {
	// Validate inputs
	if config.Input == "" {
		return errors.New("input path cannot be empty")
	}
	if config.OutputDir == "" {
		return errors.New("output directory cannot be empty")
	}
	if err = checkScenesFrames(config.ScenesFrames); err != nil {
		return
	}
	// Prepare command
	args := []string{
		"-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
		"-i", config.Input,
		"-map", "0:v:0",
		"-c:v", "copy",
	}
	args = append(args, segmentsOutputArgs(config.ScenesFrames, config.OutputDir)...)
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Scene splitting with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	// Prepare output handling
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stderr pipe: %w", err)
		return
	}
	// Start program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	// Start progress monitoring (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
		close(progressDone)
	}()
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	<-progressDone
	<-stderrDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	return
}

// checkScenesFrames validates the cut points of Segment and FFV1VideoMaster.
func checkScenesFrames(scenesFrames []int) error {
	previous := 0
	for _, frame := range scenesFrames {
		// A frame not above the previous one would make ffmpeg produce less segments than
		// expected. It also catches scenes which did not get their frame index (0).
		if frame <= previous {
			return fmt.Errorf("scenes frames must be strictly increasing and above 0, got %d after %d", frame, previous)
		}
		previous = frame
	}
	return nil
}

// segmentsOutputArgs returns the output arguments writing the video stream into segments cut at
// scenesFrames within outputDir. Shared by Segment, which cuts a master, and FFV1VideoMaster,
// which can write the master already cut: both must produce the same segments.
func segmentsOutputArgs(scenesFrames []int, outputDir string) []string {
	if len(scenesFrames) == 0 {
		// Single scene input (or every boundary has been filtered out): nothing to cut.
		// The segment muxer can not be used without cut points (it would fall back to
		// its default fixed segment time), so the video track is the only segment.
		return []string{filepath.Join(outputDir, fmt.Sprintf(SegmentOutputFormat, 0))}
	}
	return []string{
		"-f", "segment",
		"-segment_frames", formatScenesFrames(scenesFrames),
		// Each segment starts at 0. Keeping the source timestamps instead would not
		// change how the segments are put back together: the concat demuxer offsets
		// every file by the previous durations either way, see GenerateConcatList.
		"-reset_timestamps", "1",
		filepath.Join(outputDir, SegmentOutputFormat),
	}
}

func formatScenesFrames(frames []int) (formatted string) {
	strForm := make([]string, len(frames))
	for i := range frames {
		strForm[i] = strconv.Itoa(frames[i])
	}
	return strings.Join(strForm, ",")
}
