// Package pipeline puts the packages of sptenc together: the encoders of ffmpeg behind the interface
// the QP search of core asks for, and the scene detection, ffmpeg's frames through TransNetV2.
//
// EncoderAdapter is the core.SegmentEncoder of sptenc. It chooses, for the encoder it is given, the
// function of ffmpeg, its preset and its device, and scores with the VMAF model of its fields. A run
// takes one, filled once, and shares it between the segments searched at once.
//
// DetectScenesTransNetV2 returns the shot boundaries of a file as ffmpeg.Scene values, every one
// scoring at or above the threshold it is given (SceneThresholdMin to SceneThresholdMax,
// SceneThresholdDefault for every cut the network finds). The caller gives it the function running
// the network: transnetv2.Detect computes in the process calling it, on every core and at its
// priority, where sptenc runs it in a child process.
//
//	scenes, err := pipeline.DetectScenesTransNetV2(ctx, pipeline.TransNetV2ScenesConfig{
//		Path:       source,
//		Threshold:  pipeline.SceneThresholdDefault,
//		FrameRate:  "24000/1001", // the r_frame_rate of the source's video
//		RunNetwork: transnetv2.Detect,
//	})
//
// The source must have a constant frame rate: the time of a scene is computed from its frame.
package pipeline

import (
	"context"
	"fmt"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// EncoderAdapter bridges ffmpeg concrete operations to the core.SegmentEncoder interface.
type EncoderAdapter struct {
	Encoder           ffmpeg.Encoder
	NVIDIAGPUIndex    int
	VAAPIRendererPath string
	D3D12VAGPUIndex   int
	// D3D12VANoBFrames makes hevc_d3d12va encode without B-frames, for a GPU whose driver fails on
	// them: the answer of ffmpeg.HEVCD3D12VABFramesProbe on D3D12VAGPUIndex, to be set before Name is read.
	// Read by that encoder alone.
	D3D12VANoBFrames bool
	// ContentLight is the light level every encode declares (see
	// ffmpeg.HEVCLibx265EncodeQPConfig.ContentLight): the one measured on a PQ source declaring
	// none, nil to leave the encoders what their input declares. Read by every encoder but
	// libaom-av1, which the CLI does not offer.
	ContentLight *ffmpeg.LightLevel
	// NoMastering leaves the mastering display of the source out of every encode (see
	// ffmpeg.AV1SVTAV1EncodeQPConfig.NoMastering). Read by libsvtav1 and av1_nvenc alone.
	NoMastering bool
	// SegmentsGrayRange is the range of the segments when they are gray (see ffmpeg.ReadGrayRange), read
	// once for all of them. Empty, every VMAF pass on a gray segment may read its first frame again. The
	// encoders do not read it: they take gray pictures as full range ones.
	SegmentsGrayRange ffmpeg.GrayRange
	VMAFModel         ffmpeg.VMAFModel
	// VMAFModelCAMBI tells whether the model feeds on CAMBI (see ffmpeg.VMAFCAMBIProbe), and
	// VMAFScore which of its scores the thresholds gate (see ffmpeg.VMAFScore): fidelity, which
	// is the only score of a model without CAMBI.
	VMAFModelCAMBI bool
	VMAFScore      ffmpeg.VMAFScore
	// VMAFHDRModel tells that the model is an HDR one (see ffmpeg.VMAFComputeConfig.HDRModel),
	// VMAFBandingPQ that the banding is read with the PQ transfer (see
	// ffmpeg.VMAFComputeConfig.BandingPQ), and VMAFRelabel is what both inputs of a pass declare
	// before libvmaf (see ffmpeg.VMAFComputeConfig.Relabel): a source coded with the PQ transfer's
	// colours, nothing for an SDR one.
	VMAFHDRModel  bool
	VMAFBandingPQ bool
	VMAFRelabel   ffmpeg.VMAFRelabel
	// Hardware decoder of the run (see ffmpeg.ResolveHWDecoder): applied by the ffmpeg functions
	// to every input whose codec it can decode, software decode for the others (FFV1 segments).
	HWDecoder ffmpeg.HWDecoderConfig
	// ownPriority leaves the encodes at the priority of this process: those of Trial.
	ownPriority bool
}

// noBFramesMarker follows the name of hevc_d3d12va encoding without B-frames, see Name.
const noBFramesMarker = "~bf0"

// Name returns the encoder identifier, which the QP statistics are kept under: the encoder's name, with a
// mark for hevc_d3d12va without B-frames.
//
// # WHY A MARK WITHOUT B-FRAMES, NONE WITH THEM
//
// The same thresholds are met at other QPs with B-frames and without: the statistics of one can not
// seed the other. sptenc v0.2.0 left ffmpeg's default, B-frames, so the files it wrote are those of the
// encodes with them, and keep their name. Those of every other encoder do too.
func (e *EncoderAdapter) Name() string {
	if e.Encoder == ffmpeg.HEVCEncoderD3D12VA && e.D3D12VANoBFrames {
		return string(e.Encoder) + noBFramesMarker
	}
	return string(e.Encoder)
}

// QPRange returns the valid QP range for the configured encoder.
func (e *EncoderAdapter) QPRange() (min, max int, found bool) {
	return ffmpeg.GetEncoderQPRange(e.Encoder)
}

// Encode produces an encoded segment at the given QP using the configured ffmpeg encoder. Every
// encode numbers its frames from 0 (FromZero): the merge places each encode by its start, which an
// HEVC encode of one frame does not have (see ffmpeg.frameIndexTimestampsFromZero).
func (e *EncoderAdapter) Encode(ctx context.Context, input, output string, qp int, stream core.VideoStream,
	progress func(core.ProgressStats), debug func(string), runtimeError func(error)) error {
	start := time.Now()
	var err error
	switch e.Encoder {
	// HEVC
	case ffmpeg.HEVCEncoderLibx265:
		err = ffmpeg.HEVCLibx265EncodeQP(ctx, ffmpeg.HEVCLibx265EncodeQPConfig{
			Input:             input,
			ContentLight:      e.ContentLight,
			Preset:            ffmpeg.Libx265PresetSlow,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.HEVCEncoderNVEnc:
		err = ffmpeg.HEVCNVEncEncodeQP(ctx, ffmpeg.HEVCNVEncEncodeQPConfig{
			Input:             input,
			Device:            e.NVIDIAGPUIndex,
			ContentLight:      e.ContentLight,
			Preset:            ffmpeg.NVEncPresetP7,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.HEVCEncoderVAAPI:
		err = ffmpeg.HEVCVAAPIEncodeQP(ctx, ffmpeg.HEVCVAAPIEncodeQPConfig{
			Input:             input,
			Device:            e.VAAPIRendererPath,
			ContentLight:      e.ContentLight,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.HEVCEncoderD3D12VA:
		err = ffmpeg.HEVCD3D12VAEncodeQP(ctx, ffmpeg.HEVCD3D12VAEncodeQPConfig{
			Input:             input,
			Device:            e.D3D12VAGPUIndex,
			ContentLight:      e.ContentLight,
			NoBFrames:         e.D3D12VANoBFrames,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.HEVCEncoderVideoToolbox:
		err = ffmpeg.HEVCVideoToolboxEncodeQP(ctx, ffmpeg.HEVCVideoToolboxEncodeQPConfig{
			Input:             input,
			ContentLight:      e.ContentLight,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	// AV1
	case ffmpeg.AV1EncoderLibaom:
		err = ffmpeg.AV1LibaomEncodeQP(ctx, ffmpeg.AV1LibaomEncodeQPConfig{
			Input:             input,
			CPUUsed:           ffmpeg.AV1LibaomCPUUsedDefault,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.AV1EncoderSVTAV1:
		err = ffmpeg.AV1SVTAV1EncodeQP(ctx, ffmpeg.AV1SVTAV1EncodeQPConfig{
			Input:             input,
			ContentLight:      e.ContentLight,
			NoMastering:       e.NoMastering,
			Preset:            ffmpeg.AV1SVTAV1PresetDefault,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.AV1EncoderNVEnc:
		err = ffmpeg.AV1NVEncEncodeQP(ctx, ffmpeg.AV1NVEncEncodeQPConfig{
			Input:             input,
			Device:            e.NVIDIAGPUIndex,
			ContentLight:      e.ContentLight,
			NoMastering:       e.NoMastering,
			Preset:            ffmpeg.NVEncPresetP7,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	case ffmpeg.AV1EncoderVAAPI:
		err = ffmpeg.AV1VAAPIEncodeQP(ctx, ffmpeg.AV1VAAPIEncodeQPConfig{
			Input:             input,
			Device:            e.VAAPIRendererPath,
			ContentLight:      e.ContentLight,
			Quantization:      qp,
			Output:            output,
			FromZero:          true,
			OwnPriority:       e.ownPriority,
			Debug:             debug,
			RuntimeError:      runtimeError,
			FFMPEGStatsReport: adaptProgress(progress),
		})
	default:
		return fmt.Errorf("unsupported encoder: %q", string(e.Encoder))
	}
	if err == nil && debug != nil {
		debug(fmt.Sprintf("Segment encoded in %s", time.Since(start).Round(time.Second)))
	}
	return err
}

// Trial tells whether the encoder of the adapter works on this machine on pictures of a size and a frame rate
// (ffmpeg.EncodeTrial): two black ones go through Encode, with every argument the fields of the adapter give, at
// the middle of its QP range. ContentLight need not be set before, being measured on a PQ source
// later than the answer is wanted. For every encoder but hevc_d3d12va, whose ffmpeg.HEVCD3D12VABFramesProbe tells
// it too, and D3D12VANoBFrames with it. dir is a directory for its files, which it removes. waiting, if not nil, is
// called before each wait for another try, with what failed.
func (e *EncoderAdapter) Trial(ctx context.Context, width, height int, frameRate, dir string, waiting func(failure string, wait time.Duration),
	debug func(string)) (ffmpeg.EncodeTrialAnswer, error) {
	qpMin, qpMax, found := e.QPRange()
	if !found {
		return ffmpeg.EncodeTrialAnswer{}, fmt.Errorf("unsupported encoder: %q", string(e.Encoder))
	}
	trial := *e
	trial.ownPriority = true
	return ffmpeg.EncodeTrial(ctx, ffmpeg.EncodeTrialConfig{
		Encoder:   e.Encoder,
		Width:     width,
		Height:    height,
		FrameRate: frameRate,
		Encode: func(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
			return trial.Encode(ctx, input, output, (qpMin+qpMax)/2, core.VideoStream{}, nil, debug, runtimeError)
		},
		Dir:     dir,
		Waiting: waiting,
		Debug:   debug,
	})
}

// ComputeVMAF measures a distorted segment against its reference using ffmpeg libvmaf, in a
// single call: the gated VMAF score, the banding the distorted segment added, or both, in one pass,
// or with an HDR model in two, the banding in a pass of its own (see ffmpeg.VMAFCompute). A banding
// pass measures a file the search already scored: its report goes next to the VMAF one, not over
// it.
func (e *EncoderAdapter) ComputeVMAF(ctx context.Context, reference, distorted string, stream core.VideoStream,
	measures core.VMAFMeasures, progress func(core.ProgressStats), debug func(string), runtimeError func(error)) (
	vmafStats core.VMAFStats, banding core.BandingStats, err error) {
	passMeasures := ffmpeg.VMAFMeasures{Banding: measures.Banding}
	if measures.Score {
		switch e.VMAFScore {
		case ffmpeg.VMAFScoreFidelity:
			passMeasures.Fidelity = true
		case ffmpeg.VMAFScoreOriginal:
			passMeasures.Original = true
		default:
			err = fmt.Errorf("no VMAF score to gate (%q)", e.VMAFScore)
			return
		}
	}
	reportPath := distorted + "_vmaf.json"
	if !measures.Score {
		reportPath = distorted + "_banding.json"
	}
	report, err := ffmpeg.VMAFCompute(ctx, ffmpeg.VMAFComputeConfig{
		ReferencePath:      reference,
		ReferenceGrayRange: e.SegmentsGrayRange,
		DistortedPath:      distorted,
		InputFrameRate:     stream.RFrameRate,
		NbFrames:           stream.NbReadFrames,
		ReportPath:         reportPath,
		Model:              e.VMAFModel,
		ModelCAMBI:         e.VMAFModelCAMBI,
		Measures:           passMeasures,
		HDRModel:           e.VMAFHDRModel,
		BandingPQ:          e.VMAFBandingPQ,
		Relabel:            e.VMAFRelabel,
		HWDecoderConfig:    e.HWDecoder,
		Debug:              debug,
		RuntimeError:       runtimeError,
		FFMPEGStatsReport:  adaptProgress(progress),
	})
	if err != nil {
		return
	}
	if measures.Score {
		var stats ffmpeg.VMAFStats
		if stats, err = report.Stats(e.VMAFScore); err != nil {
			return
		}
		vmafStats = core.VMAFStats{
			Version:      stats.Version,
			Minimum:      stats.Minimum,
			Percentile1:  stats.Percentile1,
			Percentile5:  stats.Percentile5,
			Percentile10: stats.Percentile10,
			Percentile25: stats.Percentile25,
			Median:       stats.Median,
			HarmonicMean: stats.HarmonicMean,
			Mean:         stats.Mean,
			Maximum:      stats.Maximum,
		}
	}
	if measures.Banding {
		banding = core.BandingStats{
			AddedMean:  report.Pooled.Banding.Added.Mean,
			AddedMax:   report.Pooled.Banding.Added.Max,
			SourceMean: report.Pooled.Banding.Source.Mean,
			EncodeMean: report.Pooled.Banding.Encode.Mean,
		}
	}
	return
}

// ProbeStream extracts video stream information from a media file using ffprobe: metadata
// only, no frame is decoded (see CountFrames).
func (e *EncoderAdapter) ProbeStream(ctx context.Context, path string, debug func(string), runtimeError func(error)) (core.VideoStream, error) {
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{
		Path:         path,
		Debug:        debug,
		RuntimeError: runtimeError,
	})
	if err != nil {
		return core.VideoStream{}, err
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		return core.VideoStream{}, fmt.Errorf("no video track found in %s", path)
	}
	return core.VideoStream{
		NbFrames:   video.NbFrames,
		RFrameRate: video.RFrameRate,
		Height:     video.Height,
		Duration:   stats.Format.Duration,
	}, nil
}

// CountFrames decodes the whole video stream of a media file with ffmpeg to count its frames
// exactly, with the hardware decoder of the run when the codec of the file allows it.
func (e *EncoderAdapter) CountFrames(ctx context.Context, path string, progress func(core.ProgressStats),
	debug func(string), runtimeError func(error)) (int, error) {
	frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{
		Path:              path,
		HWDecoderConfig:   e.HWDecoder,
		Debug:             debug,
		RuntimeError:      runtimeError,
		FFMPEGStatsReport: adaptProgress(progress),
	})
	if err != nil {
		return 0, err
	}
	return frames.Nb, nil
}

// adaptProgress converts a core.ProgressStats callback to an ffmpeg.ProgressStats callback.
func adaptProgress(progress func(core.ProgressStats)) func(ffmpeg.ProgressStats) {
	if progress == nil {
		return nil
	}
	return func(ps ffmpeg.ProgressStats) {
		progress(core.ProgressStats{
			CurrentFrame: ps.CurrentFrame,
			FPS:          ps.FPS,
			Bitrate:      ps.Bitrate,
			TotalSize:    ps.TotalSize,
			Time:         ps.Time,
			Dup:          ps.Dup,
			Drop:         ps.Drop,
			Speed:        ps.Speed,
		})
	}
}
