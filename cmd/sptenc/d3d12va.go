package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
	"github.com/urfave/cli/v3"
)

// checkD3D12VAGPUIndex refuses the GPU index of a run using D3D12VA when Windows has no such GPU: ffmpeg would
// silently use another one (ffmpeg.CheckD3D12VADevice). dec is the decoder of the run, which D3D12VA is
// for an encode with hevc_d3d12va too (ffmpeg.ResolveHWDecoder). An index nothing reads is not looked at.
func checkD3D12VAGPUIndex(ctx context.Context, cmd *cli.Command, dec ffmpeg.HWDecoderConfig) error {
	if !dec.D3D12Dec {
		return nil
	}
	var debug func(msg string)
	if cmd.Bool(debugFlagName) {
		debug = func(msg string) { fmt.Printf("DEBUG: %s\n", msg) }
	}
	if err := ffmpeg.CheckD3D12VADevice(ctx, dec.D3D12Device, debug); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("--%s %d: %w", d3d12vaGPUIndexFlagName, dec.D3D12Device, err)
	}
	return nil
}

// probeD3D12VABFrames asks the GPU, for hevc_d3d12va alone, whether it encodes pictures of the size of video,
// with B-frames (ffmpeg.HEVCD3D12VABFramesProbe), and sets the adapter of the run after its answer, saying
// on one line that they are off and why. It says that it asks before it does: a driver that hangs
// would hold a silent terminal. A GPU that encodes neither with them nor without refuses the run. Without the
// pictures to ask with, a run that encodes its segments as they are (segment, see tryEncoder) goes on, B-frames
// off. dir is the working directory, left as it was.
func probeD3D12VABFrames(ctx context.Context, w io.Writer, adapter *pipeline.EncoderAdapter, video *ffmpeg.FFProbeBinaryStream, segment, dir string, debug bool) error {
	if adapter.Encoder != ffmpeg.HEVCEncoderD3D12VA {
		return nil
	}
	config := ffmpeg.HEVCD3D12VABFramesProbeConfig{Device: adapter.D3D12VAGPUIndex, Dir: dir, Waiting: sayEncoderWaits(w, adapter.Encoder)}
	config.Width, config.Height = video.DecodedSize()
	if debug {
		config.Debug = func(msg string) { fmt.Fprintf(w, "DEBUG: %s\n", msg) }
	}
	fmt.Fprintf(w, "Asking the GPU of index %d whether %s encodes on it, and with B-frames...\n", adapter.D3D12VAGPUIndex, adapter.Encoder)
	answer, err := ffmpeg.HEVCD3D12VABFramesProbe(ctx, config)
	if segment != "" && errors.Is(err, ffmpeg.ErrProbePictures) {
		adapter.D3D12VANoBFrames = true
		fmt.Fprintf(w, "WARNING: %s, not tried: the run goes on without knowing whether it works, without B-frames, which can make the output larger, and stops if a segment fails: %s\n",
			adapter.Encoder, err)
		return nil
	}
	if err != nil {
		return err
	}
	if adapter.D3D12VANoBFrames = answer.Off; answer.Off {
		fmt.Fprintln(w, d3d12vaNoBFramesWarning(adapter.D3D12VAGPUIndex, answer))
	}
	return nil
}

// d3d12vaNoBFramesWarning says that the B-frames are off, and what was seen: the reason is given only where
// ffmpeg's words are those of a known one.
func d3d12vaNoBFramesWarning(device int, answer ffmpeg.HEVCD3D12VABFrames) string {
	reason := ""
	if answer.NVIDIADriver {
		reason = ", as on NVIDIA's drivers"
	}
	return fmt.Sprintf("WARNING: %s failed twice with B-frames on the GPU of index %d (%s%s) and passed without: encoding without them, which can make the output larger",
		ffmpeg.HEVCEncoderD3D12VA, device, answer.Cause, reason)
}
