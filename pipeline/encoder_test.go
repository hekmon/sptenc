package pipeline

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// TestEncoderAdapter_ComputeVMAF runs the real thing on the 8-bit-like steps of the dark gradient
// of BENCHMARKS.md (Synthetic clips): what the search asks for is what it gets, the gated score
// the adapter is given, and a banding pass leaves the VMAF report of the file alone.
func TestEncoderAdapter_ComputeVMAF(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, luma string) string {
		path := filepath.Join(dir, name)
		out, err := exec.Command(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"color=black:s=1920x1080:r=24:d=0.5,format=yuv420p10le,geq=lum='"+luma+"':cb=512:cr=512",
			"-c:v", "ffv1", path).CombinedOutput()
		if err != nil {
			t.Fatalf("failed to generate %s: %s\n%s", name, err, out)
		}
		return path
	}
	gradient := clip("gradient.mkv", "64+floor(X/12)")
	steps := clip("seg_000000_qp020.mkv", "64+4*floor(X/48)")
	stream := core.VideoStream{RFrameRate: "24", NbReadFrames: 12}
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	banding := core.BandingStats{AddedMean: 15.83, AddedMax: 15.83, SourceMean: 6.65, EncodeMean: 22.48}
	for _, tc := range []struct {
		score         ffmpeg.VMAFScore
		measures      core.VMAFMeasures
		vmaf          float64
		banding       core.BandingStats
		report, other string // the report written, and the one not
	}{
		{ffmpeg.VMAFScoreFidelity, core.VMAFMeasures{Score: true}, 95.19, core.BandingStats{}, "_vmaf.json", "_banding.json"},
		{ffmpeg.VMAFScoreOriginal, core.VMAFMeasures{Score: true}, 84.52, core.BandingStats{}, "_vmaf.json", "_banding.json"},
		{ffmpeg.VMAFScoreFidelity, core.VMAFMeasures{Banding: true}, 0, banding, "_banding.json", "_vmaf.json"},
		{ffmpeg.VMAFScoreFidelity, core.VMAFMeasures{Score: true, Banding: true}, 95.19, banding, "_vmaf.json", "_banding.json"},
		{ffmpeg.VMAFScoreOriginal, core.VMAFMeasures{Score: true, Banding: true}, 84.52, banding, "_vmaf.json", "_banding.json"},
	} {
		adapter := &EncoderAdapter{Encoder: ffmpeg.HEVCEncoderLibx265, VMAFModel: ffmpeg.VMAFModelFHD, VMAFModelCAMBI: true, VMAFScore: tc.score}
		for _, suffix := range []string{"_vmaf.json", "_banding.json"} {
			if err := os.Remove(steps + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		vmafStats, bandingStats, err := adapter.ComputeVMAF(ctx, gradient, steps, stream, tc.measures, nil, nil, nil)
		if errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) {
			t.Skipf("the libvmaf of %s does not know %s: %s", ffmpeg.FFMPEGBinary, adapter.VMAFModel, err)
		}
		if err != nil {
			t.Fatalf("%s %+v: %s", tc.score, tc.measures, err)
		}
		if got := round(vmafStats.HarmonicMean); got != tc.vmaf {
			t.Errorf("%s %+v: expected a score of %v, got %v", tc.score, tc.measures, tc.vmaf, got)
		}
		if got := (core.BandingStats{AddedMean: round(bandingStats.AddedMean), AddedMax: round(bandingStats.AddedMax),
			SourceMean: round(bandingStats.SourceMean), EncodeMean: round(bandingStats.EncodeMean)}); got != tc.banding {
			t.Errorf("%s %+v: expected banding %+v, got %+v", tc.score, tc.measures, tc.banding, got)
		}
		if _, err := os.Stat(steps + tc.report); err != nil {
			t.Errorf("%s %+v: expected the report %s: %s", tc.score, tc.measures, tc.report, err)
		}
		if _, err := os.Stat(steps + tc.other); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s %+v: expected no report %s, got %v", tc.score, tc.measures, tc.other, err)
		}
	}
	// the score to gate must be named
	if _, _, err := (&EncoderAdapter{VMAFModel: ffmpeg.VMAFModelFHD}).ComputeVMAF(ctx, gradient, steps, stream,
		core.VMAFMeasures{Score: true}, nil, nil, nil); err == nil {
		t.Error("an adapter without a score to gate should refuse a score pass")
	}
	// the report must hold the frames the search counted in the segment
	adapter := &EncoderAdapter{Encoder: ffmpeg.HEVCEncoderLibx265, VMAFModel: ffmpeg.VMAFModelFHD, VMAFModelCAMBI: true,
		VMAFScore: ffmpeg.VMAFScoreFidelity}
	if _, _, err := adapter.ComputeVMAF(ctx, gradient, steps, core.VideoStream{RFrameRate: "24", NbReadFrames: 13},
		core.VMAFMeasures{Score: true}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "holds 12 frames instead of 13") {
		t.Errorf("a segment counted with 13 frames should fail on a report of 12, got %v", err)
	}
}

// TestEncoderAdapter_EncodeVideoAlone encodes for real, with every encoder that works on the
// machine, a segment as a user's own split holds them: with audio, its video starting 60 ms
// after it. The encode must hold the video alone, every frame of it, and start with it: that is
// what puts the encodes of a pre-split directory on one frame grid whatever their segments
// hold (see ffmpeg.HEVCLibx265EncodeQP). An encoder that does not encode on the machine (a GPU or
// a library it does not have) is skipped, one that fails on the video alone is not (see encodeFailed).
func TestEncoderAdapter_EncodeVideoAlone(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %s\n%s", args, err, out)
		}
	}
	const frames = 12
	videoOnly := filepath.Join(dir, "video.mkv")
	run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-frames:v", "12", "-pix_fmt", "yuv420p10le", "-c:v", "ffv1", videoOnly)
	audio := filepath.Join(dir, "audio.mkv")
	run("-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "0.56", "-c:a", "aac", audio)
	segment := filepath.Join(dir, "segment.mkv")
	run("-itsoffset", "0.06", "-i", videoOnly, "-i", audio, "-map", "0:v", "-map", "1:a", "-c", "copy", segment)
	segmentStats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: segment})
	if err != nil {
		t.Fatalf("probe: %s", err)
	}
	if gap, known := segmentStats.VideoStartInFile(); !known || gap != 60*time.Millisecond || len(segmentStats.Streams) != 2 {
		t.Fatalf("the segment was expected with 2 streams and its video 60 ms after its start, got %d streams and %s (known: %t)",
			len(segmentStats.Streams), gap, known)
	}
	for _, encoder := range []ffmpeg.Encoder{
		ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderD3D12VA, ffmpeg.HEVCEncoderVideoToolbox,
		ffmpeg.AV1EncoderLibaom, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI,
	} {
		t.Run(string(encoder), func(t *testing.T) {
			adapter := &EncoderAdapter{Encoder: encoder, VAAPIRendererPath: ffmpeg.VAAPIDefaultDevice, D3D12VANoBFrames: d3d12vaNoBFramesHere(t, encoder)}
			qpMin, qpMax, found := adapter.QPRange()
			if !found {
				t.Fatalf("no QP range for %s", encoder)
			}
			qp := (qpMin + qpMax) / 2
			encode := func(input, name string) (string, error) {
				stream, err := adapter.ProbeStream(ctx, input, nil, nil)
				if err != nil {
					t.Fatalf("probe %s: %s", input, err)
				}
				output := filepath.Join(t.TempDir(), name)
				return output, adapter.Encode(ctx, input, output, qp, stream, nil, nil, nil)
			}
			if _, err := encode(videoOnly, "video_only.mkv"); err != nil {
				encodeFailed(t, encoder, err)
			}
			output, err := encode(segment, "segment.mkv")
			if err != nil {
				t.Fatalf("encode of the segment with audio: %s", err)
			}
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output, CountPackets: true})
			if err != nil {
				t.Fatalf("probe of the encode: %s", err)
			}
			if len(stats.Streams) != 1 || stats.VideoTrack() == nil {
				t.Fatalf("%d streams in the encode, want its video alone", len(stats.Streams))
			}
			if got := stats.VideoTrack().NbReadPackets; got != frames {
				t.Errorf("%d frames in the encode, want %d", got, frames)
			}
			if gap, known := stats.VideoStartInFile(); !known || gap != 0 {
				t.Errorf("the video of the encode starts %s after its file (known: %t), want with it", gap, known)
			}
		})
	}
}

// TestEncoderAdapter_EncodeQPRangeEnds encodes for real, with every encoder that works on the
// machine, at both ends of its QP range (ffmpeg.GetEncoderQPRange): the search reaches either
// one, qpMin on a best effort or a CAMBI walk down to it, qpMax on a segment every QP passes,
// and an end the encoder refuses fails the run there. An encoder that does not encode on the
// machine (a GPU or a library it does not have) is skipped, one that refuses the middle of its
// range is not (see encodeFailed).
func TestEncoderAdapter_EncodeQPRangeEnds(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if out, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001", "-frames:v", "6",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1", clip).CombinedOutput(); err != nil {
		t.Fatalf("failed to generate the clip: %s\n%s", err, out)
	}
	for _, encoder := range []ffmpeg.Encoder{
		ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderD3D12VA, ffmpeg.HEVCEncoderVideoToolbox,
		ffmpeg.AV1EncoderLibaom, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI,
	} {
		t.Run(string(encoder), func(t *testing.T) {
			adapter := &EncoderAdapter{Encoder: encoder, VAAPIRendererPath: ffmpeg.VAAPIDefaultDevice, D3D12VANoBFrames: d3d12vaNoBFramesHere(t, encoder)}
			qpMin, qpMax, found := adapter.QPRange()
			if !found {
				t.Fatalf("no QP range for %s", encoder)
			}
			stream, err := adapter.ProbeStream(ctx, clip, nil, nil)
			if err != nil {
				t.Fatalf("probe %s: %s", clip, err)
			}
			encode := func(qp int) error {
				var (
					command string
					access  sync.Mutex
					stderr  []string
				)
				err := adapter.Encode(ctx, clip, filepath.Join(t.TempDir(), "encode.mkv"), qp, stream, nil,
					func(msg string) { command = msg }, func(err error) {
						access.Lock()
						defer access.Unlock()
						stderr = append(stderr, err.Error())
					})
				if err != nil {
					access.Lock()
					defer access.Unlock()
					t.Logf("QP %d: %s\n%s", qp, command, strings.Join(stderr, "\n"))
				}
				return err
			}
			if err := encode((qpMin + qpMax) / 2); err != nil {
				encodeFailed(t, encoder, err)
			}
			for _, qp := range []int{qpMin, qpMax} {
				if err := encode(qp); err != nil {
					t.Errorf("encode at QP %d, an end of the range [%d, %d]: %s", qp, qpMin, qpMax, err)
				}
			}
		})
	}
}

// encodeFailed ends a test whose first encode, with sptenc's arguments, failed with err: failed when the encoder
// encodes on this machine, skipped otherwise. ffmpeg alone is asked, for two 10-bit pictures, as every encode of
// sptenc, with none of its arguments: one the encoder refuses would skip the test instead of failing it. The VA-API
// ones, which take pictures on their device alone, are given them there. Skipped whatever the cause: hevc_d3d12va, whose
// device such a command does not open, and hevc_videotoolbox without Apple silicon, where ffmpeg refuses it the constant
// quality sptenc sets (-q:v).
func encodeFailed(t *testing.T, encoder ffmpeg.Encoder, err error) {
	t.Helper()
	args, pictures := []string{"-loglevel", "error", "-nostdin"}, "testsrc2=size=320x192:rate=24,format=yuv420p10le"
	switch {
	case encoder == ffmpeg.HEVCEncoderVAAPI, encoder == ffmpeg.AV1EncoderVAAPI:
		args = append(args, "-init_hw_device", "vaapi=va:"+ffmpeg.VAAPIDefaultDevice, "-filter_hw_device", "va", "-f", "lavfi", "-i", pictures, "-vf", "format=p010le,hwupload")
	case encoder == ffmpeg.HEVCEncoderD3D12VA, encoder == ffmpeg.HEVCEncoderVideoToolbox && runtime.GOARCH != "arm64":
		t.Skipf("%s does not encode on this machine: %s", encoder, err)
	default:
		args = append(args, "-f", "lavfi", "-i", pictures)
	}
	if said, plain := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, append(args, "-frames:v", "2", "-c:v", string(encoder), "-f", "null", "-")...).CombinedOutput(); plain != nil {
		t.Skipf("%s does not encode on this machine: %s\n%s", encoder, plain, said)
	}
	t.Fatalf("%s encodes on this machine, and not with sptenc's arguments: %s", encoder, err)
}

// d3d12vaNoBFramesHere asks the GPU, for hevc_d3d12va alone, whether its encodes must go without B-frames,
// as sptenc does before a run: with them, every encode fails on an NVIDIA GPU, and the test would be skipped
// where the encoder works. It skips the test where it does not.
func d3d12vaNoBFramesHere(t *testing.T, encoder ffmpeg.Encoder) bool {
	t.Helper()
	if encoder != ffmpeg.HEVCEncoderD3D12VA {
		return false
	}
	// where ffmpeg does not have it, the probe would wait before it says so
	if encoders, err := ffmpeg.GetEncoders(t.Context()); err != nil || !encoders.Has(string(encoder)) {
		t.Skipf("%s not available (%v)", encoder, err)
	}
	answer, err := ffmpeg.HEVCD3D12VABFramesProbe(t.Context(), ffmpeg.HEVCD3D12VABFramesProbeConfig{Dir: t.TempDir()})
	if err != nil {
		t.Skip(err)
	}
	return answer.Off
}

// TestEncoderAdapter_D3D12VANoBFrames: the adapter gives hevc_d3d12va its B-frames, 2 unless they are off,
// read in the command line from the debug callback. ffmpeg and ffprobe are paths that do not exist: the
// command line is given before ffmpeg starts.
func TestEncoderAdapter_D3D12VANoBFrames(t *testing.T) {
	ffmpegBinary, ffprobeBinary := ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary = ffmpegBinary, ffprobeBinary })
	dir := t.TempDir()
	ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary = filepath.Join(dir, "no-ffmpeg"), filepath.Join(dir, "no-ffprobe")
	for noBFrames, want := range map[bool]string{false: " -bf 2 ", true: " -bf 0 "} {
		var command string
		adapter := &EncoderAdapter{Encoder: ffmpeg.HEVCEncoderD3D12VA, D3D12VAGPUIndex: 3, D3D12VANoBFrames: noBFrames}
		if err := adapter.Encode(t.Context(), filepath.Join(dir, "segment.mkv"), filepath.Join(dir, "encode.mkv"), 26,
			core.VideoStream{}, nil, func(msg string) {
				if strings.HasPrefix(msg, "Encode with: ") { // not the reading of the input's first frame
					command = msg
				}
			}, nil); err == nil {
			t.Error("want the start of ffmpeg failing, got no error")
		}
		for _, want := range []string{want, "d3d12va=d12:3"} {
			if !strings.Contains(command, want) {
				t.Errorf("without B-frames %t: want %q in\n%s", noBFrames, want, command)
			}
		}
	}
}

// TestEncoderAdapter_Trial tries every encoder that works on the machine: 320x192 passes, with the very command of
// the encode of a segment at that QP but for its files; and sizes and a frame rate that encoders do not take are
// refused, with the cause: a width above libsvtav1's largest, more frames a second than it takes, pictures under the
// smallest of NVENC, and an odd size, which it encodes larger.
func TestEncoderAdapter_Trial(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	type refused struct {
		width, height int
		rate          string
		cause         ffmpeg.EncodeTrialCause
	}
	refusals := map[ffmpeg.Encoder][]refused{
		ffmpeg.AV1EncoderSVTAV1: {{16386, 64, "24", ffmpeg.EncodeTrialCauseTooLarge}, {320, 192, "300", ffmpeg.EncodeTrialCauseFrameRate}},
		ffmpeg.HEVCEncoderNVEnc: {{64, 64, "24", ffmpeg.EncodeTrialCauseTooSmall}, {321, 193, "24", ffmpeg.EncodeTrialCauseOtherSize}},
		ffmpeg.AV1EncoderNVEnc:  {{64, 32, "24", ffmpeg.EncodeTrialCauseTooSmall}, {321, 193, "24", ffmpeg.EncodeTrialCauseOtherSize}},
	}
	for _, encoder := range []ffmpeg.Encoder{
		ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderVideoToolbox,
		ffmpeg.AV1EncoderLibaom, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI,
	} {
		t.Run(string(encoder), func(t *testing.T) {
			work := t.TempDir()
			// the command of an encode among debug lines, its files left out
			command := func(lines []string) string {
				for _, line := range lines {
					if _, after, found := strings.Cut(line, "Encode with: "); found {
						for _, file := range []string{"clip.mkv", "encode.mkv"} {
							start := strings.Index(after, work)
							end := strings.Index(after, file)
							if start < 0 || end < start {
								t.Fatalf("want %s of %s in %q", file, work, line)
							}
							after = after[:start] + "FILE" + after[end+len(file):]
						}
						return after
					}
				}
				t.Fatalf("no encode in %q", lines)
				return ""
			}
			adapter := &EncoderAdapter{Encoder: encoder, VAAPIRendererPath: ffmpeg.VAAPIDefaultDevice}
			var trial, segment []string
			clip := filepath.Join(work, "clip.mkv")
			runFFmpeg(t, "-f", "lavfi", "-i", "color=black:size=320x192:rate=24000/1001", "-frames:v", "2", "-c:v", "ffv1", "-pix_fmt", "yuv420p10le", clip)
			qpMin, qpMax, _ := adapter.QPRange()
			if err := adapter.Encode(t.Context(), clip, filepath.Join(work, "encode.mkv"), (qpMin+qpMax)/2, core.VideoStream{}, nil,
				func(msg string) { segment = append(segment, msg) }, nil); err != nil {
				encodeFailed(t, encoder, err)
			}
			answer, err := adapter.Trial(t.Context(), 320, 192, "24000/1001", work, nil, func(msg string) { trial = append(trial, msg) })
			if err != nil {
				t.Fatal(err)
			}
			if answer != (ffmpeg.EncodeTrialAnswer{}) {
				t.Errorf("want it to pass at once, got %+v", answer)
			}
			if tried, want := command(trial), command(segment); tried != want {
				t.Errorf("want the command of a segment\n%s\ngot\n%s", want, tried)
			}
			for _, file := range []string{"clip.mkv", "encode.mkv"} {
				if err = os.Remove(filepath.Join(work, file)); err != nil {
					t.Fatal(err)
				}
			}
			if left, _ := os.ReadDir(work); len(left) != 0 {
				t.Errorf("the trial left %v", left)
			}
			for _, tc := range refusals[encoder] {
				_, err := (&EncoderAdapter{Encoder: encoder}).Trial(t.Context(), tc.width, tc.height, tc.rate, work, nil, nil)
				var refusal *ffmpeg.EncodeTrialError
				if !errors.As(err, &refusal) || refusal.Cause != tc.cause {
					t.Errorf("%dx%d at %s fps: want a refusal of cause %d, got %v", tc.width, tc.height, tc.rate, tc.cause, err)
				} else {
					t.Logf("%s", err)
				}
			}
		})
	}
}

// TestEncoderAdapter_CacheNames pins the name of the QP statistics of every encoder: its own, that of the
// files sptenc v0.2.0 wrote, hevc_d3d12va with B-frames included, which that version encoded with. Without
// B-frames, hevc_d3d12va gets files of its own, read back as such, and no other encoder's name moves.
func TestEncoderAdapter_CacheNames(t *testing.T) {
	off := float64(core.VMAFOffValue)
	profile, err := core.NewVMAFChecker(off, off, off, off, off, off, 93, off)
	if err != nil {
		t.Fatal(err)
	}
	for _, encoder := range []string{"libx265", "hevc_nvenc", "hevc_vaapi", "hevc_d3d12va", "hevc_videotoolbox",
		"libaom-av1", "libsvtav1", "av1_nvenc", "av1_vaapi"} {
		for _, noBFrames := range []bool{false, true} {
			want := encoder
			if encoder == "hevc_d3d12va" && noBFrames {
				want = "hevc_d3d12va~bf0"
			}
			adapter := &EncoderAdapter{Encoder: ffmpeg.Encoder(encoder), D3D12VANoBFrames: noBFrames}
			qpMin, qpMax, found := adapter.QPRange()
			if !found {
				t.Fatalf("no QP range for %s", encoder)
			}
			cache, err := core.NewStatsCacheHistory(t.TempDir(), adapter.Name(), qpMin, qpMax, "vmaf_v1.0.16_3d0h", false, profile, "")
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Base(cache.GetPath())
			if file := "qphistory_" + want + ".model~vmaf_v1.0.16_3d0h_vmaf-LTF8LTF8LTF8LTF8LTF8LTF8OTN8LTE.json"; name != file {
				t.Errorf("%s, without B-frames %t: want %s, got %s", encoder, noBFrames, file, name)
			}
			if identity, ok := core.ParseCacheFilename(name); !ok || identity.Encoder != want || identity.VMAFModel != "vmaf_v1.0.16_3d0h" || identity.OriginalScore {
				t.Errorf("%s read back as %+v (%t)", name, identity, ok)
			}
		}
	}
}

// TestEncoderAdapter_ContentLight reads the command line of every encoder the CLI offers, given to
// the debug callback before an ffmpeg that does not exist fails to start: the adapter's light level is
// declared by -content_light before the input, and nothing is declared without one. hevc_videotoolbox
// is left out: its function reads a frame of its input before it gives a command line.
func TestEncoderAdapter_ContentLight(t *testing.T) {
	ffmpegBinary, ffprobeBinary := ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary = ffmpegBinary, ffprobeBinary })
	dir := t.TempDir()
	ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary = filepath.Join(dir, "no-ffmpeg"), filepath.Join(dir, "no-ffprobe")
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI,
		ffmpeg.HEVCEncoderD3D12VA, ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI} {
		qpMin, qpMax, _ := ffmpeg.GetEncoderQPRange(encoder)
		for _, light := range []*ffmpeg.LightLevel{nil, {MaxContent: 1234, MaxAverage: 567}} {
			var lines []string
			adapter := &EncoderAdapter{Encoder: encoder, ContentLight: light}
			if err := adapter.Encode(context.Background(), filepath.Join(dir, "segment.mkv"), filepath.Join(dir, "encode.mkv"),
				(qpMin+qpMax)/2, core.VideoStream{}, nil, func(msg string) {
					if strings.HasPrefix(msg, "Encode with: ") { // not the reading of the input's first frame
						lines = append(lines, msg)
					}
				}, nil); err == nil {
				t.Errorf("%s, %v: want the start of ffmpeg failing, got no error", encoder, light)
			}
			if len(lines) != 1 {
				t.Fatalf("%s, %v: want one command line, got %q", encoder, light, lines)
			}
			option, input := strings.Index(lines[0], " -content_light "), strings.Index(lines[0], " -i ")
			switch {
			case light == nil && option >= 0:
				t.Errorf("%s: no light level, got\n%s", encoder, lines[0])
			case light != nil && (!strings.Contains(lines[0], " -content_light 1234,567 ") || option > input):
				t.Errorf("%s: want -content_light 1234,567 before the input, got\n%s", encoder, lines[0])
			}
		}
	}
}

// TestEncoderAdapter_NoMastering encodes for real, with libsvtav1 and av1_nvenc, PQ clips declaring a light level and
// a part of a mastering display, its primaries alone then its luminances alone, as mkvpropedit can: with the adapter's
// NoMastering, the encode declares no mastering display, in its container nor on its keyframe, and the light level on
// both. Without it, av1_nvenc refuses the clip and libsvtav1 declares the part in its container, and the luminances on
// its keyframe with primaries at 0,0. The HEVC clips are decoded by the GPU before av1_nvenc, the FFV1 ones on the CPU:
// not the same filters. Skipped without mkvpropedit or libx265, and for an encoder that does not encode here.
func TestEncoderAdapter_NoMastering(t *testing.T) {
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary, "mkvpropedit"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx, dir := t.Context(), t.TempDir()
	run := func(bin string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %s\n%s", bin, args, err, out)
		}
	}
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	var clips []string
	for part, values := range map[string][]string{
		"primaries": {"chromaticity-coordinates-red-x=0.68", "chromaticity-coordinates-red-y=0.32", "chromaticity-coordinates-green-x=0.265",
			"chromaticity-coordinates-green-y=0.69", "chromaticity-coordinates-blue-x=0.15", "chromaticity-coordinates-blue-y=0.06",
			"white-coordinates-x=0.3127", "white-coordinates-y=0.329"},
		"luminances": {"max-luminance=1000", "min-luminance=0.005"},
	} {
		ffv1, hevc := filepath.Join(dir, part+".ffv1.mkv"), filepath.Join(dir, part+".hevc.mkv")
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-content_light:v:0", "1000,400", "-f", "lavfi", "-i",
			"testsrc2=size=320x192:rate=24,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
			"-frames:v", "12", "-c:v", "ffv1", ffv1)
		edit := []string{ffv1, "--edit", "track:v1"}
		for _, value := range values {
			edit = append(edit, "-s", value)
		}
		run("mkvpropedit", edit...)
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", ffv1, "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=error", hevc)
		clips = append(clips, ffv1, hevc)
	}
	declares := func(path string, codec ffmpeg.CodecName) (stream, container ffmpeg.HDRSideData) {
		t.Helper()
		keyframes, err := ffmpeg.KeyframesHDRSideData(ctx, ffmpeg.KeyframesHDRSideDataConfig{Path: path, Codec: codec})
		if err != nil || len(keyframes) != 1 {
			t.Fatalf("%s: want one keyframe, got %d (%v)", path, len(keyframes), err)
		}
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if container, err = ffmpeg.ReadHDRSideData(stats.VideoTrack().SideDataList); err != nil {
			t.Fatal(err)
		}
		return keyframes[0].Data, container
	}
	light := &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc} {
		t.Run(string(encoder), func(t *testing.T) {
			encode := func(clip string, noMastering bool) (string, error) {
				t.Helper()
				adapter := &EncoderAdapter{Encoder: encoder, NoMastering: noMastering}
				stream, err := adapter.ProbeStream(ctx, clip, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				output := filepath.Join(t.TempDir(), "encode.mkv")
				return output, adapter.Encode(ctx, clip, output, 40, stream, nil, nil, nil)
			}
			plain := filepath.Join(t.TempDir(), "plain.mkv")
			run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-f", "lavfi", "-i", "color=size=320x192:rate=24", "-frames:v", "2", "-c:v", "ffv1", plain)
			if _, err := encode(plain, false); err != nil {
				encodeFailed(t, encoder, err)
			}
			for _, clip := range clips {
				name := filepath.Base(clip)
				output, err := encode(clip, true)
				if err != nil {
					t.Errorf("%s: %s", name, err)
					continue
				}
				stream, container := declares(output, ffmpeg.CodecVideoAV1)
				if !stream.MasteringDisplay.None() || !container.MasteringDisplay.None() || !stream.LightLevel.Equal(light) || !container.LightLevel.Equal(light) {
					t.Errorf("%s: want no mastering display and the light level %s, got %s and %s in the stream, %s and %s in the container", name, light,
						stream.MasteringDisplay, stream.LightLevel, container.MasteringDisplay, container.LightLevel)
				}
				output, err = encode(clip, false)
				if encoder == ffmpeg.AV1EncoderNVEnc {
					if err == nil {
						t.Errorf("%s, NoMastering unset: want it refused", name)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s, NoMastering unset: %s", name, err)
				} else if _, container = declares(output, ffmpeg.CodecVideoAV1); container.MasteringDisplay.None() {
					t.Errorf("%s, NoMastering unset: want the part in the container: the clip does not declare it, or ffmpeg no longer carries it", name)
				}
			}
		})
	}
}
