package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
)

// fakeTrialEnv makes the test binary, given as --ffmpeg-path, a fake ffmpeg whose trials end as asked, on every
// machine (trialFFmpeg). Its value is, on four lines, the path of the real ffmpeg, a file it counts the encodes of
// the trials in, and what the first and the next ones do: fakeTrialPass, or the error they print before they fail; or,
// for the first, fakeTrialNoFFV1, an ffmpeg without that encoder.
const (
	fakeTrialEnv    = "SPTENC_TEST_FAKE_TRIAL"
	fakeTrialPass   = "pass"
	fakeTrialNoFFV1 = "no ffv1"
	fakeTrialFFV1   = "Unknown encoder 'ffv1'"
)

// trialFFmpeg runs the fake ffmpeg of fakeTrialEnv, whose value is spec: the real one makes every run but the
// encodes of a trial that fail, and hevc_nvenc is among its encoders whatever it has. It does not return.
func trialFFmpeg(spec string) {
	lines, args := strings.Split(spec, "\n"), os.Args[1:]
	if codec := slices.Index(args, "-c:v"); lines[2] == fakeTrialNoFFV1 && codec >= 0 && args[codec+1] == "ffv1" {
		fmt.Fprintln(os.Stderr, fakeTrialFFV1)
		os.Exit(8)
	}
	if input := slices.Index(args, "-i"); input >= 0 && strings.Contains(args[input+1], "encode-trial-") {
		count, err := os.OpenFile(lines[1], os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = count.WriteString("x")
			err = errors.Join(err, count.Close())
		}
		var made []byte
		if err == nil {
			made, err = os.ReadFile(lines[1])
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if does := lines[min(1+len(made), 3)]; does != fakeTrialPass {
			fmt.Fprintln(os.Stderr, does)
			os.Exit(234)
		}
	}
	cmd := childprocess.Command(lines[0], args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if slices.Equal(args, []string{"-encoders"}) {
		fmt.Println(" V....D hevc_nvenc           stand-in (codec hevc)")
	}
	os.Exit(0)
}

// TestEncodeTrialInARun runs encode through a stand-in for the failures of an encoder (fakeTrialEnv), on every machine, on a
// file and on a pre-split directory. The encoder is tried once, at the size it is given and at the frame rate of the
// source, its files in the temporary directory of the run, after the model of the run is checked and before the
// scenes are detected or the frames of the segments decoded; a failure that may pass is said, tried again
// after a wait, and the run goes on once it has. One that lasts, or three, refuse the run there, with ffmpeg's words and what to do about a cause they name, and it
// leaves nothing: no output, no statistics, no temporary directory. The trial of a PQ source is the encode of one, NVENC
// with its lookahead, as for any other. A source refused for what it is, an HLG one or an odd size, is refused before.
// The size is that after the crop and the rotation of the container, but for the turned segments NVENC is given from
// NVDEC, which stay as they are coded. An ffmpeg without FFV1 can not try: a file, which needs it for its master, is
// refused, as are the segments that get masters, and those encoded as they are go on, with a line saying so.
func TestEncodeTrialInARun(t *testing.T) {
	encodeTools(t)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	const (
		noGPU  = "[CUDA @ 0x1] cu->cuInit(0) failed -> CUDA_ERROR_NO_DEVICE: no CUDA-capable device is detected"
		memory = "[libx265 @ 0x1] malloc of size 1 failed"
		pq     = ",setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv"
		hlg    = ",setparams=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc:range=tv"
	)
	// clips makes a source and a directory of one segment of the same pictures
	clips := func(t *testing.T, size, filter string, codec []string, crop [4]int, turn []string) (source, segments string) {
		segments = t.TempDir()
		source = testSegmentDeclaring(t, t.Context(), segments, "whole.mkv", "testsrc2=size="+size+":rate=24000/1001,format=yuv444p,format=yuv420p10le"+filter,
			append([]string{"-frames:v", "24", "-c:v"}, codec...)...)
		source, coded := testDeclaring(t, source, "seg_0.mkv", crop, turn...), source
		if err := os.Remove(coded); err != nil {
			t.Fatal(err)
		}
		return
	}
	quarter := []string{"-display_rotation", "90"}
	hevc := []string{"libx265", "-preset", "ultrafast", "-x265-params", "log-level=error"}
	kinds := map[bool]string{false: "file", true: "directory"}
	for _, tc := range []struct {
		name          string
		encoder       ffmpeg.Encoder
		first, second string
		size, filter  string
		codec         []string // FFV1 when nil
		crop          [4]int
		turn          []string
		pictures      string // of the trial, none when the run is refused before
		asCoded       string // the same for a directory, when it differs
		encodes       int
		says          []string
		refused, hdr  bool
		only          string // the one kind of input tried, both when empty: a wait lasts 5 s, and the next 15 s
	}{
		{name: "passes", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialPass, size: "320x192", pictures: "320x192", encodes: 1},
		{name: "cropped", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialPass, size: "322x193", crop: [4]int{0, 2, 0, 1}, pictures: "320x192", encodes: 1},
		{name: "turned", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialPass, size: "320x192", turn: quarter, pictures: "192x320", encodes: 1},
		{name: "turned, decoded by NVDEC", encoder: ffmpeg.HEVCEncoderNVEnc, first: noGPU, size: "320x192", codec: hevc, turn: quarter,
			pictures: "192x320", asCoded: "320x192", encodes: 1, refused: true},
		{name: "fails once", encoder: ffmpeg.HEVCEncoderLibx265, first: memory, second: fakeTrialPass, size: "320x192", pictures: "320x192", encodes: 2, only: "file",
			says: []string{"libx265 failed (malloc of size 1 failed): trying again in 5s", "WARNING: libx265 failed (malloc of size 1 failed), then passed when tried again: the run goes on"}},
		{name: "fails three times", encoder: ffmpeg.HEVCEncoderLibx265, first: memory, second: memory, size: "320x192", pictures: "320x192", encodes: 3, refused: true, only: "directory",
			says: []string{"trying again in 5s", "trying again in 15s", "libx265 failed 3 times on 2 black pictures of 320x192:\n" + memory + "\n"}},
		{name: "no GPU", encoder: ffmpeg.HEVCEncoderNVEnc, first: noGPU, size: "320x192", pictures: "320x192", encodes: 1, refused: true,
			says: []string{"hevc_nvenc failed on 2 black pictures of 320x192:\n" + noGPU + "\nhevc_nvenc needs an NVIDIA GPU, and CUDA sees none", " -rc-lookahead 32 "}},
		{name: "PQ", encoder: ffmpeg.HEVCEncoderNVEnc, first: noGPU, size: "320x192", filter: pq, pictures: "320x192", encodes: 1, refused: true, hdr: true},
		{name: "no FFV1, a file", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialNoFFV1, size: "320x192", pictures: "320x192", refused: true, only: "file",
			says: []string{"failed to make the pictures of the libx265 trial", fakeTrialFFV1}},
		{name: "no FFV1, segments", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialNoFFV1, size: "320x192", pictures: "320x192", only: "directory",
			says: []string{"WARNING: libx265, not tried: the run goes on without knowing whether it works, and stops if a segment fails: failed to make the pictures", fakeTrialFFV1}},
		{name: "no FFV1, segments that get masters", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialNoFFV1, size: "320x192", filter: ",format=yuv444p10le", pictures: "320x192", refused: true, only: "directory",
			says: []string{"failed to make the pictures of the libx265 trial", fakeTrialFFV1}},
		{name: "HLG", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialPass, size: "320x192", filter: hlg, refused: true, says: []string{"HLG"}},
		{name: "odd", encoder: ffmpeg.HEVCEncoderLibx265, first: fakeTrialPass, size: "321x192", refused: true, says: []string{"has an odd width or height"}},
	} {
		for _, directory := range []bool{false, true} {
			if tc.only != "" && tc.only != kinds[directory] {
				continue
			}
			if directory && tc.asCoded != "" {
				tc.pictures = tc.asCoded
			}
			if tc.codec == nil {
				tc.codec = []string{"ffv1"}
			}
			t.Run(tc.name+", "+kinds[directory], func(t *testing.T) {
				if tc.hdr {
					needsHDRModels(t)
				}
				source, segments := clips(t, tc.size, tc.filter, tc.codec, tc.crop, tc.turn)
				work, output, cache, count := t.TempDir(), filepath.Join(t.TempDir(), "output.mkv"), t.TempDir(), filepath.Join(t.TempDir(), "count")
				args := []string{"--" + debugFlagName, "--" + ffmpegPathFlagName, testExecutable(t), "encode", "--" + encoderFlagName, string(tc.encoder),
					"--" + statsCacheDirFlagName, cache, "--" + tmpDirFlagName, work}
				longStep := "Detecting scenes"
				if directory {
					args = append(args, "--"+originalFileFlagName, source, segments)
					longStep = "Count frames with"
				} else {
					args = append(args, source)
				}
				log, err := runSptenc(t, []string{fakeTrialEnv + "=" + strings.Join([]string{real, count, tc.first, tc.second}, "\n"),
					sptencBrightnessScorerEnv + "=1"}, append(args, output)...)
				if (err != nil) != tc.refused {
					t.Fatalf("want the run refused: %t, got %v\n%s", tc.refused, err, log)
				}
				for _, says := range tc.says {
					if !strings.Contains(log, says) {
						t.Errorf("want %q in\n%s", says, log)
					}
				}
				made, _ := os.ReadFile(count)
				if len(made) != tc.encodes {
					t.Errorf("want %d encodes of the trial, got %d in\n%s", tc.encodes, len(made), log)
				}
				said, tried := fmt.Sprintf("Trying %s on two %s pictures...", tc.encoder, tc.pictures), "Make the pictures of the "+string(tc.encoder)+" trial"
				model, says, trial, step := strings.Index(log, "The VMAF thresholds gate"), strings.Index(log, said), strings.Index(log, tried), strings.Index(log, longStep)
				if tc.pictures == "" {
					if trial >= 0 {
						t.Errorf("want the run refused before its encoder is tried, got\n%s", log)
					}
				} else if model < 0 || says < model || trial < says || strings.Count(log, tried) != 1 || !tc.refused && step < trial {
					t.Errorf("want one trial after the model at %d, said at %d, made at %d (%d of them) and before %q at %d, got\n%s", model, says, trial, strings.Count(log, tried), longStep, step, log)
				} else {
					line, _, _ := strings.Cut(log[trial:], "\n")
					if want := "size=" + tc.pictures + ":rate=24000/1001"; !strings.Contains(line, want) || !strings.Contains(line, filepath.Base(work)) {
						t.Errorf("want %q, in %s, got\n%s", want, work, line)
					}
				}
				if tc.hdr && !strings.Contains(log, " -rc-lookahead 32 ") {
					t.Errorf("want a PQ source tried with a lookahead of 32, got\n%s", log)
				}
				if !tc.refused {
					return
				}
				if step >= 0 {
					t.Errorf("want the run refused before %q, got\n%s", longStep, log)
				}
				_, err = os.Stat(output)
				statistics, _ := os.ReadDir(cache)
				if left, _ := os.ReadDir(work); err == nil || len(statistics) != 0 || len(left) != 0 {
					t.Errorf("the refused run left its output (%t), statistics %v or files %v", err == nil, statistics, left)
				}
			})
		}
	}
}

// TestTryEncoderCancelled cancels the trial while its first command runs (see cancelWhileHeld), for every encoder: the
// cancellation is returned, one line is said, and nothing is left. hevc_d3d12va is asked by its own probe alone.
func TestTryEncoderCancelled(t *testing.T) {
	video := &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192, RFrameRate: "24/1"}
	for _, encoder := range allEncoders {
		t.Run(encoder, func(t *testing.T) {
			var out strings.Builder
			dir := t.TempDir()
			cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
				if err := tryEncoder(ctx, &out, &pipeline.EncoderAdapter{Encoder: ffmpeg.Encoder(encoder)}, video, "", dir, false); err != context.Canceled {
					t.Errorf("want the cancellation, got %v", err)
				}
			})
			want := "Trying " + encoder + " on two 320x192 pictures...\n"
			if encoder == string(ffmpeg.HEVCEncoderD3D12VA) {
				want = "Asking the GPU of index 0 whether hevc_d3d12va encodes on it, and with B-frames...\n"
			}
			if left, _ := os.ReadDir(dir); out.String() != want || len(left) != 0 {
				t.Errorf("want %q said and nothing left, got %q and %v", want, out.String(), left)
			}
		})
	}
}

// cancelOnWait cancels a context once a text written to it says that a try is waited for.
type cancelOnWait struct {
	strings.Builder
	cancel context.CancelFunc
}

func (w *cancelOnWait) Write(text []byte) (int, error) {
	if strings.Contains(string(text), "trying again in 5s") {
		w.cancel()
	}
	return w.Builder.Write(text)
}

// TestTryEncoderWaits cancels the trial of an encoder, and the one of hevc_d3d12va, during the wait after a failure that
// may pass: one line says what failed and for how long it waits, and the cancellation is returned before the end of the wait.
func TestTryEncoderWaits(t *testing.T) {
	encodeTools(t)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	binary := ffmpeg.FFMPEGBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = binary })
	ffmpeg.FFMPEGBinary = testExecutable(t)
	const memory = "[encoder @ 0x1] no memory left"
	for encoder, env := range map[ffmpeg.Encoder][2]string{
		ffmpeg.HEVCEncoderLibx265: {fakeTrialEnv, strings.Join([]string{real, filepath.Join(t.TempDir(), "count"), memory, memory}, "\n")},
		ffmpeg.HEVCEncoderD3D12VA: {fakeD3D12VAEnv, strings.Join([]string{real, memory, memory}, "\n")},
	} {
		t.Run(string(encoder), func(t *testing.T) {
			t.Setenv(env[0], env[1])
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out, dir, start := &cancelOnWait{cancel: cancel}, t.TempDir(), time.Now()
			err := tryEncoder(ctx, out, &pipeline.EncoderAdapter{Encoder: encoder}, &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192, RFrameRate: "24/1"}, "", dir, false)
			if took := time.Since(start); err != context.Canceled || took >= 5*time.Second {
				t.Errorf("want the cancellation before the end of the wait, got %v after %s", err, took)
			}
			if want := string(encoder) + " failed (no memory left): trying again in 5s"; strings.Count(out.String(), "trying again") != 1 || !strings.Contains(out.String(), want) {
				t.Errorf("want one line %q, got\n%s", want, out)
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("want nothing left, got %v", left)
			}
		})
	}
}

// TestTryEncoderWithoutPictures: where the pictures of a trial can not be made, a run that is to write masters is refused,
// and one that encodes its segments as they are goes on, with one line saying it, hevc_d3d12va without B-frames.
func TestTryEncoderWithoutPictures(t *testing.T) {
	binary := ffmpeg.FFMPEGBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = binary })
	ffmpeg.FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	video := &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192, RFrameRate: "24/1"}
	for _, encoder := range allEncoders {
		for _, segment := range []string{"", "segment.mkv"} {
			var out strings.Builder
			adapter := &pipeline.EncoderAdapter{Encoder: ffmpeg.Encoder(encoder)}
			err := tryEncoder(t.Context(), &out, adapter, video, segment, t.TempDir(), false)
			if errors.Is(err, ffmpeg.ErrProbePictures) != (segment == "") || err != nil && segment != "" {
				t.Errorf("%s, segment %q: want a refusal: %t, got %v", encoder, segment, segment == "", err)
			}
			if warned := strings.Contains(out.String(), "WARNING: "+encoder+", not tried: the run goes on"); warned != (segment != "") {
				t.Errorf("%s, segment %q: want a warning: %t, got %q", encoder, segment, segment != "", out.String())
			}
			if want := segment != "" && encoder == string(ffmpeg.HEVCEncoderD3D12VA); adapter.D3D12VANoBFrames != want {
				t.Errorf("%s, segment %q: want the B-frames off: %t", encoder, segment, want)
			}
		}
	}
}

// TestEncodeTrialSays: a trial that refuses nothing says what it saw, a failure and a timeout, and nothing when the encoder
// passed at once; a refusal is advised on for every cause known, by the flag that sets it if one does, and on none for
// another.
func TestEncodeTrialSays(t *testing.T) {
	for _, tc := range []struct {
		answer ffmpeg.EncodeTrialAnswer
		want   []string
	}{
		{},
		{ffmpeg.EncodeTrialAnswer{FirstFailure: "why"}, []string{"failed (why), then passed when tried again"}},
		{ffmpeg.EncodeTrialAnswer{TimedOut: true}, []string{"did not encode two pictures within 1m0s"}},
		{ffmpeg.EncodeTrialAnswer{FirstFailure: "why", TimedOut: true}, []string{"failed (why), then did not end when tried again", "did not encode two pictures within 1m0s"}},
	} {
		got := encodeTrialWarnings(ffmpeg.HEVCEncoderLibx265, tc.answer)
		if len(got) != len(tc.want) {
			t.Errorf("%+v: want %d lines, got %q", tc.answer, len(tc.want), got)
			continue
		}
		for i, want := range tc.want {
			if !strings.HasPrefix(got[i], "WARNING: libx265 ") || !strings.Contains(got[i], want) || !strings.Contains(got[i], "the run goes on") {
				t.Errorf("%+v: want %q, got %q", tc.answer, want, got[i])
			}
		}
	}
	adapter := &pipeline.EncoderAdapter{NVIDIAGPUIndex: 7, VAAPIRendererPath: "/dev/dri/renderD129"}
	for cause, want := range map[ffmpeg.EncodeTrialCause]string{
		ffmpeg.EncodeTrialCauseFrameRate:      "does not encode this frame rate, whatever the size of the pictures: use another encoder, libx265 for instance",
		ffmpeg.EncodeTrialCauseNVENCFeatures:  "something ENCODER asks of it, and ffmpeg does not say what: use another encoder",
		ffmpeg.EncodeTrialCauseNVENCSessions:  "as many encodes as its driver allows: wait for some to end, or use another encoder",
		ffmpeg.EncodeTrialCauseUnknown:        "",
		ffmpeg.EncodeTrialCauseSVTAV1Preset:   "at the preset sptenc uses (3): use another encoder, libx265 for instance",
		ffmpeg.EncodeTrialCauseTooLarge:       "larger than ENCODER takes",
		ffmpeg.EncodeTrialCauseTooSmall:       "smaller than ENCODER takes on this GPU",
		ffmpeg.EncodeTrialCauseNoNVIDIAGPU:    "CUDA_VISIBLE_DEVICES",
		ffmpeg.EncodeTrialCauseNVIDIAGPUIndex: "no GPU of index 7: see --" + nvidiaGPUIndexFlagName,
		ffmpeg.EncodeTrialCauseNoVAAPIDevice:  "no GPU at /dev/dri/renderD129: see --" + vaapiRendererPathFlagName,
		ffmpeg.EncodeTrialCauseVAAPISize:      "ffmpeg giving the widths and the heights it takes: use another encoder, libx265 for instance",
		ffmpeg.EncodeTrialCauseOtherSize:      "use another encoder than ENCODER for this size",
	} {
		if got := encodeTrialAdvice(&ffmpeg.EncodeTrialError{Encoder: "ENCODER", Cause: cause}, adapter); !strings.Contains(got, want) || (got == "") != (want == "") {
			t.Errorf("cause %d: want %q, got %q", cause, want, got)
		}
	}
	// NVENC says the same words of a size, which is told where it can be the cause
	for size, want := range map[[2]int]bool{{8194, 256}: true, {256, 8194}: true, {8192, 8192}: false} {
		got := encodeTrialAdvice(&ffmpeg.EncodeTrialError{Encoder: "ENCODER", Cause: ffmpeg.EncodeTrialCauseNVENCFeatures, Width: size[0], Height: size[1]}, adapter)
		if strings.Contains(got, "more than the 8192 pixels a side an RTX 5090 takes") != want {
			t.Errorf("%v: want its size accused: %t, got %q", size, want, got)
		}
	}
}
