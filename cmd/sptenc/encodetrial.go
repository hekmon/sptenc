package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
)

// nvencSeenMaxSide is the longest side NVENC was seen to take, on an RTX 5090 (BENCHMARKS.md, The largest and smallest
// pictures of the encoders).
const nvencSeenMaxSide = 8192

// tryEncoder has the encoder of the run encode a few pictures of the size it will be given, before anything long,
// and refuses the run when it fails, with ffmpeg's words, and what to do where they tell the cause: with
// pipeline.EncoderAdapter.Trial, or for hevc_d3d12va with probeD3D12VABFrames, which sets the adapter too. The
// adapter is that of the run, but for the light level it has yet to measure. It says that it tries before it
// does, and that it waits: a driver that hangs would hold a silent terminal. dir is the working directory, left as it was.
//
// video is that of the source, or of segment, a segment the encoder is given as it is, empty where it is given a master.
// Such a run needs no FFV1 encoder in ffmpeg, which makes the pictures: without one, it goes on, untried.
func tryEncoder(ctx context.Context, w io.Writer, adapter *pipeline.EncoderAdapter, video *ffmpeg.FFProbeBinaryStream, segment, dir string, debug bool) error {
	if adapter.Encoder == ffmpeg.HEVCEncoderD3D12VA {
		return probeD3D12VABFrames(ctx, w, adapter, video, segment, dir, debug)
	}
	var debugFunc func(msg string)
	if debug {
		debugFunc = func(msg string) { fmt.Fprintf(w, "DEBUG: %s\n", msg) }
	}
	width, height := video.DecodedSize()
	if segment != "" {
		width, height = ffmpeg.EncodeInputSize(ctx, adapter.Encoder, segment, video, debugFunc)
	}
	fmt.Fprintf(w, "Trying %s on two %dx%d pictures...\n", adapter.Encoder, width, height)
	answer, err := adapter.Trial(ctx, width, height, video.RFrameRate, dir, sayEncoderWaits(w, adapter.Encoder), debugFunc)
	if segment != "" && errors.Is(err, ffmpeg.ErrProbePictures) {
		fmt.Fprintf(w, "WARNING: %s, not tried: the run goes on without knowing whether it works, and stops if a segment fails: %s\n", adapter.Encoder, err)
		return nil
	}
	if err != nil {
		var refusal *ffmpeg.EncodeTrialError
		if errors.As(err, &refusal) {
			if advice := encodeTrialAdvice(refusal, adapter); advice != "" {
				return fmt.Errorf("%w\n%s", err, advice)
			}
		}
		return err
	}
	for _, warning := range encodeTrialWarnings(adapter.Encoder, answer) {
		fmt.Fprintln(w, warning)
	}
	return nil
}

// sayEncoderWaits returns what says, on one line, that an encoder failed and is tried again after a wait.
func sayEncoderWaits(w io.Writer, encoder ffmpeg.Encoder) func(failure string, wait time.Duration) {
	return func(failure string, wait time.Duration) {
		fmt.Fprintf(w, "%s failed (%s): trying again in %s, in case what it lacks is only taken for a moment...\n", encoder, failure, wait)
	}
}

// encodeTrialWarnings says what a trial that refuses nothing saw, a line each.
func encodeTrialWarnings(encoder ffmpeg.Encoder, answer ffmpeg.EncodeTrialAnswer) (warnings []string) {
	if answer.FirstFailure != "" {
		again := "passed"
		if answer.TimedOut {
			again = "did not end"
		}
		warnings = append(warnings, fmt.Sprintf("WARNING: %s failed (%s), then %s when tried again: the run goes on, and stops if a segment fails",
			encoder, answer.FirstFailure, again))
	}
	if answer.TimedOut {
		warnings = append(warnings, fmt.Sprintf("WARNING: %s did not encode two pictures within %s, on a slow or a busy machine, or because of its driver: the run goes on without knowing whether it works",
			encoder, ffmpeg.EncodeTrialTimeout))
	}
	return
}

// encodeTrialAdvice says the cause of a refusal and what to do about it, nothing when ffmpeg's words do not tell it.
func encodeTrialAdvice(refusal *ffmpeg.EncodeTrialError, adapter *pipeline.EncoderAdapter) string {
	switch refusal.Cause {
	case ffmpeg.EncodeTrialCauseSVTAV1Preset:
		return fmt.Sprintf("SVT-AV1 does not encode pictures this large at the preset sptenc uses (%d): use another encoder, %s for instance, or a smaller source (see MANUAL.md, The trial of the encoder)",
			ffmpeg.AV1SVTAV1PresetDefault, ffmpeg.HEVCEncoderLibx265)
	case ffmpeg.EncodeTrialCauseTooLarge:
		return fmt.Sprintf("These pictures are larger than %s takes: use another encoder or a smaller source (see MANUAL.md, The trial of the encoder)", refusal.Encoder)
	case ffmpeg.EncodeTrialCauseTooSmall:
		return fmt.Sprintf("These pictures are smaller than %s takes on this GPU: use another encoder, %s for instance (see MANUAL.md, The trial of the encoder)",
			refusal.Encoder, ffmpeg.HEVCEncoderLibx265)
	case ffmpeg.EncodeTrialCauseFrameRate:
		return fmt.Sprintf("SVT-AV1 does not encode this frame rate, whatever the size of the pictures: use another encoder, %s for instance", ffmpeg.HEVCEncoderLibx265)
	case ffmpeg.EncodeTrialCauseNoNVIDIAGPU:
		return fmt.Sprintf("%s needs an NVIDIA GPU, and CUDA sees none: check the driver and the CUDA_VISIBLE_DEVICES environment variable, or use another encoder", refusal.Encoder)
	case ffmpeg.EncodeTrialCauseNVIDIAGPUIndex:
		return fmt.Sprintf("CUDA has no GPU of index %d: see --%s", adapter.NVIDIAGPUIndex, nvidiaGPUIndexFlagName)
	case ffmpeg.EncodeTrialCauseNoVAAPIDevice:
		return fmt.Sprintf("VA-API has no GPU at %s: see --%s, or use another encoder", adapter.VAAPIRendererPath, vaapiRendererPathFlagName)
	case ffmpeg.EncodeTrialCauseVAAPISize:
		return fmt.Sprintf("This GPU does not encode pictures of this size, ffmpeg giving the widths and the heights it takes: use another encoder, %s for instance (see MANUAL.md, The trial of the encoder)",
			ffmpeg.HEVCEncoderLibx265)
	case ffmpeg.EncodeTrialCauseNVENCFeatures:
		if max(refusal.Width, refusal.Height) > nvencSeenMaxSide {
			return fmt.Sprintf("These pictures have more than the %d pixels a side an RTX 5090 takes: use another encoder or a smaller source (see MANUAL.md, The trial of the encoder)", nvencSeenMaxSide)
		}
		return fmt.Sprintf("This GPU does not do something %s asks of it, and ffmpeg does not say what: use another encoder, %s for instance",
			refusal.Encoder, ffmpeg.HEVCEncoderLibx265)
	case ffmpeg.EncodeTrialCauseNVENCSessions:
		return "The GPU opened no session of its encoder, as when it already runs as many encodes as its driver allows: wait for some to end, or use another encoder"
	case ffmpeg.EncodeTrialCauseOtherSize:
		return fmt.Sprintf("Its encodes could not be compared with the source: use another encoder than %s for this size", refusal.Encoder)
	}
	return ""
}
