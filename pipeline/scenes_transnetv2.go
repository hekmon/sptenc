package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/transnetv2"
)

// TransNetV2ScenesConfig holds the configuration for DetectScenesTransNetV2.
type TransNetV2ScenesConfig struct {
	// Input
	Path string
	// Threshold is a probability, from SceneThresholdMin to SceneThresholdMax (see there).
	Threshold float64
	// FrameRate is the frame rate of the first video stream, as ffprobe's r_frame_rate
	// ("24000/1001"): the Start of each scene is computed from it and its frame index.
	FrameRate string
	// HWDecoder decodes the frames fed to the network (the decoders incompatible with the codec
	// of the input are ignored by ffmpeg.FeedFrames: software decode).
	HWDecoder ffmpeg.HWDecoderConfig
	// GrayRange is the range of a gray video when the caller has read it, empty otherwise (see
	// ffmpeg.FeedFramesConfig.GrayRange).
	GrayRange ffmpeg.GrayRange
	// RunNetwork runs the network on the frames of the feed it is given and returns their
	// probabilities, as transnetv2.Detect does: sptenc gives it the function running the network
	// in a child process of its own (cmd/sptenc), tests transnetv2.Detect itself with a scorer of
	// their own. It must not be nil: a default running the network in this process would run it
	// at the priority of the caller without a word, where the child runs at the idle level.
	RunNetwork func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error)
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors
	// FramesFedReport is given the number of frames fed to the network so far (see
	// ffmpeg.FeedFramesConfig.FramesReport), ProbabilitiesReport the number of probabilities
	// computed so far (see transnetv2.DetectConfig.ProgressReport, given to RunNetwork). The
	// network works on windows of frames, so the probabilities trail the frames fed, and only they
	// tell how much of the detection is done. Each is called by one goroutine at a time, never
	// after the call returned: the feed's for FramesFedReport, the one RunNetwork reports on for
	// ProbabilitiesReport.
	FramesFedReport     func(frames int)
	ProbabilitiesReport func(probabilities int)
}

// DetectScenesTransNetV2 detects the scenes of a file with TransNetV2: every frame of its first
// video stream is decoded and scaled by ffmpeg (ffmpeg.FeedFrames) into the network, run by
// config.RunNetwork, whose probabilities are turned into cuts (transnetv2.Cuts). It returns the
// scenes whose score reaches config.Threshold, every one of them, ordered, each with Frame the
// index (from 0) of the first frame of the new scene, Start the time of that frame from the first
// frame, and Score. encode and split cut at every one: no minimum segment length, no merge.
//
// It fails without config.RunNetwork, before ffmpeg is started, when the feed does (ffmpeg, a
// picture change mid-stream refused, see ffmpeg.FeedFrames), when the network does, and when ctx
// is done, with the cause of each.
//
// # WHY THE FRAME INDEX IS THE ONE OF THE FEED
//
// The probabilities come back one per frame fed, in order, and the feed writes every frame of the
// first video stream once (see ffmpeg.FeedFrames, WHY -fps_mode passthrough): probability N is
// the one of frame N of the master, so a cut's frame is a frame of the master, which is what cuts
// (see ffmpeg.Scene). Its Start is computed from that index and the frame rate (VFR sources are
// refused before any detection), not read from a timestamp: the network sees no timestamp.
//
// # WHY THE THRESHOLD IS COMPARED WITH THE ROUNDED SCORE
//
// A cut's score is rounded by sptenc (transnetv2.Cuts, WHY THE SCORE IS ROUNDED) and the
// threshold is compared with that very score, the one printed and recorded. So a score handed
// back as a threshold keeps its scene, and every scene scoring less is printed less: a score is
// its own reusable threshold (see FormatSceneScore). ffmpeg's scdet filter, the detector sptenc had
// before, compared its threshold with a score it did not report, and its printed scores had to be
// lowered by half a step to be reused.
func DetectScenesTransNetV2(ctx context.Context, config TransNetV2ScenesConfig) (scenes []ffmpeg.Scene, err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	if err = ValidateSceneThreshold(config.Threshold); err != nil {
		err = fmt.Errorf("invalid threshold %s: %w", FormatSceneThreshold(config.Threshold), err)
		return
	}
	if _, err = core.FramesDuration(0, config.FrameRate); err != nil {
		return
	}
	if config.RunNetwork == nil {
		err = errors.New("the RunNetwork function cannot be nil")
		return
	}
	feed := func(ctx context.Context, frames io.Writer) (int, error) {
		return ffmpeg.FeedFrames(ctx, ffmpeg.FeedFramesConfig{
			Path:            config.Path,
			Width:           transnetv2.FrameWidth,
			Height:          transnetv2.FrameHeight,
			Output:          frames,
			NVDec:           config.HWDecoder.NVDec,
			NVDevice:        config.HWDecoder.NVDevice,
			VAAPIDec:        config.HWDecoder.VAAPIDec,
			VAAPIDevice:     config.HWDecoder.VAAPIDevice,
			D3D12Dec:        config.HWDecoder.D3D12Dec,
			D3D12Device:     config.HWDecoder.D3D12Device,
			VideoToolboxDec: config.HWDecoder.VideoToolboxDec,
			GrayRange:       config.GrayRange,
			Debug:           config.Debug,
			RuntimeError:    config.RuntimeError,
			FramesReport:    config.FramesFedReport,
		})
	}
	// Detect
	probabilities, err := config.RunNetwork(ctx, transnetv2.DetectConfig{
		Feed:           feed,
		ProgressReport: config.ProbabilitiesReport,
	})
	if err != nil {
		return
	}
	if scenes, err = transnetv2Scenes(probabilities, config.Threshold, config.FrameRate); err != nil {
		return
	}
	if config.Debug != nil {
		for i, scene := range scenes {
			config.Debug(fmt.Sprintf("Scene %d detected at frame %d (%v) with score %s",
				i+2, scene.Frame, scene.Start, strconv.FormatFloat(scene.Score, 'f', -1, 64)))
		}
	}
	return
}

// transnetv2Scenes turns the probabilities of the network into the scenes whose score reaches the
// threshold, see WHY THE THRESHOLD IS COMPARED WITH THE ROUNDED SCORE in DetectScenesTransNetV2.
func transnetv2Scenes(probabilities []float32, threshold float64, frameRate string) (scenes []ffmpeg.Scene, err error) {
	cuts, err := transnetv2.Cuts(probabilities)
	if err != nil {
		return nil, err
	}
	for _, cut := range cuts {
		if cut.Score < threshold {
			continue
		}
		start, durationErr := core.FramesDuration(cut.Frame, frameRate)
		if durationErr != nil {
			return nil, durationErr
		}
		scenes = append(scenes, ffmpeg.Scene{Frame: cut.Frame, Start: start, Score: cut.Score})
	}
	return
}
