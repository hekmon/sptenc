package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/processpriority"
)

// fakeTrialEncodesEnv says what the encodes of fakeFFmpegTrial do, in their order, separated by \x1f. Each is
// fakeTrialPass, fakeTrialHang, fakeTrialPriority, fakeTrialSize and a size, fakeTrialSays and a text, or the text the
// encode prints on its standard error before it fails.
const (
	fakeTrialEncodesEnv = "SPTENC_TEST_FAKE_TRIAL_ENCODES"
	fakeTrialPass       = "pass"
	fakeTrialHang       = "hang"
	// fakeTrialPriority passes, unless its process is lowered to ProcessPriority within half a second.
	fakeTrialPriority = "priority"
	// fakeTrialSize passes, its pictures of the size that follows it.
	fakeTrialSize = "size "
	// fakeTrialSays passes, having printed the text that follows it on its standard error.
	fakeTrialSays = "says "
	// fakeTrialLog and fakeTrialHeld are files of the fake in its directory: its command lines but those of
	// ffprobe, one a line, and the mark of an encode holding still.
	fakeTrialLog  = "commands.log"
	fakeTrialHeld = "held"
)

// runFakeTrial runs fakeFFmpegTrial, dir its directory: ffprobe giving a file the size written in it, ffmpeg making the
// pictures of a trial, or ffmpeg encoding them as fakeTrialEncodesEnv says.
func runFakeTrial(dir string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	last := args[len(args)-1]
	if slices.Contains(args, "-print_format") {
		content, err := os.ReadFile(last)
		var width, height int
		if err == nil {
			_, err = fmt.Sscanf(string(content), "%dx%d", &width, &height)
		}
		if err != nil {
			return fail(err)
		}
		fmt.Printf(`{"streams": [{"index": 0, "codec_type": "video", "codec_name": "ffv1", "pix_fmt": "yuv420p10le", "width": %d, "height": %d}],`+
			`"frames": [{"key_frame": 1}], "format": {"duration": "1", "size": "1", "bit_rate": "1"}}`, width, height)
		return 0
	}
	log, err := os.OpenFile(filepath.Join(dir, fakeTrialLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = fmt.Fprintln(log, strings.Join(args, " "))
		err = errors.Join(err, log.Close())
	}
	if err != nil {
		return fail(err)
	}
	if i := slices.Index(args, "lavfi"); i >= 0 {
		_, size, _ := strings.Cut(args[i+2], "size=")
		size, _, _ = strings.Cut(size, ":")
		if err := os.WriteFile(last, []byte(size), 0o644); err != nil {
			return fail(err)
		}
		return 0
	}
	input := args[slices.Index(args, "-i")+1]
	size, err := os.ReadFile(input)
	if err != nil {
		return fail(err)
	}
	commands, err := os.ReadFile(filepath.Join(dir, fakeTrialLog))
	if err != nil {
		return fail(err)
	}
	does := strings.Split(os.Getenv(fakeTrialEncodesEnv), "\x1f")[strings.Count(string(commands), " -i "+input+" ")-1]
	if does == fakeTrialPriority {
		does = fakeTrialPass
		for start := time.Now(); time.Since(start) < 500*time.Millisecond && does == fakeTrialPass; time.Sleep(10 * time.Millisecond) {
			if priority, _, err := processpriority.Get(os.Getpid()); err != nil || priority == ProcessPriority {
				does = fmt.Sprintf("lowered to %s (%v)", priority, err)
			}
		}
	}
	if other, found := strings.CutPrefix(does, fakeTrialSize); found {
		does, size = fakeTrialPass, []byte(other)
	}
	if text, found := strings.CutPrefix(does, fakeTrialSays); found {
		fmt.Fprintln(os.Stderr, text)
		does = fakeTrialPass
	}
	switch does {
	case fakeTrialPass:
		if err := os.WriteFile(last, size, 0o644); err != nil {
			return fail(err)
		}
		fmt.Println("progress=end")
		return 0
	case fakeTrialHang:
		if err := os.WriteFile(filepath.Join(dir, fakeTrialHeld), nil, 0o644); err != nil {
			return fail(err)
		}
		time.Sleep(time.Minute)
		return 0
	}
	fmt.Fprintln(os.Stderr, does)
	fmt.Println("progress=end") // the end of the progress, which a failed ffmpeg writes too
	return 234
}

// useFakeTrial makes FFMPEGBinary and FFProbeBinary the fake for the rest of the test, its encodes doing what is
// given (see fakeTrialEncodesEnv), and returns its directory.
func useFakeTrial(t *testing.T, encodes ...string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	useFakeFFmpeg(t, fakeFFmpegTrial, dir)
	probe := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = probe })
	FFProbeBinary = FFMPEGBinary
	t.Setenv(fakeTrialEncodesEnv, strings.Join(encodes, "\x1f"))
	shortProbeWaits(t)
	return dir
}

// shortProbeWaits makes the waits of the probes short, and different, for the rest of the test.
func shortProbeWaits(t *testing.T) {
	waits := probeWaits
	t.Cleanup(func() { probeWaits = waits })
	probeWaits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
}

// fakeTrialCommands returns the command lines the fake was given.
func fakeTrialCommands(t *testing.T, dir string) (commands []string) {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(dir, fakeTrialLog))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(log)) {
		commands = append(commands, strings.TrimSuffix(line, "\n"))
	}
	return
}

// trialEncode is the Encode of the trials of these tests.
func trialEncode(ctx context.Context, input, output string, debug func(string), runtimeError func(error)) error {
	return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Output: output, Quantization: 25, FromZero: true, OwnPriority: true,
		Debug: debug, RuntimeError: runtimeError})
}

// What the encoders say when they fail (N-130592 but for its addresses), on the first lines.
const (
	trialPresetError = "Svt[info]: SVT [version]:\tSVT-AV1 Encoder Lib v4.3.0\n" +
		"Svt[error]: 8k+ resolution support is limited to M5 and faster presets.\n[libsvtav1 @ 0x1] Error setting encoder parameters: bad parameter (0x80001005)"
	trialWidthError  = "Svt[error]: Source Width must be less than or equal to 16384\nSvt[error]: Forced Max Width must be less than or equal to 16384"
	trialHeightError = "Svt[error]: Source Height must be less than or equal to 8704)"
	trialSmallError  = "[hevc_nvenc @ 0x1] InitializeEncoder failed: invalid param (8): Frame dimensions are less than the minimum supported value."
	trialNoGPUError  = "[CUDA @ 0x1] cu->cuInit(0) failed -> CUDA_ERROR_NO_DEVICE: no CUDA-capable device is detected\nDevice creation failed: -542398533."
	trialIndexError  = "[CUDA @ 0x1] cu->cuDeviceGet(&hwctx->internal->cuda_device, device_idx) failed -> CUDA_ERROR_INVALID_DEVICE: invalid device ordinal"
	trialVAAPIError  = "[VAAPI @ 0x1] No VA display found for device /dev/dri/renderD128.\nDevice creation failed: -22."
	trialVASizeError = "[hevc_vaapi @ 0x1] Hardware does not support encoding at size 16x16 (constraints: width 32-16384 height 32-12288)."
	trialNoCUDAError = "[CUDA @ 0x1] Cannot load libcuda.so.1\n[CUDA @ 0x1] Could not dynamically load CUDA\nDevice creation failed: -1."
	trialRateError   = "Svt[error]: The maximum allowed frame rate is 240 fps"
	trialNVENCError  = "[hevc_nvenc @ 0x1] Provided device doesn't support required NVENC features"
	trialBusyError   = "[hevc_nvenc @ 0x1] OpenEncodeSessionEx failed: incompatible client key (21): (no details)"
	trialMemoryError = "[hevc_nvenc @ 0x1] CreateBitstreamBuffer failed: out of memory (10): "
)

// TestEncodeTrial runs the trial on a stand-in for ffmpeg and ffprobe, on every machine. An encode that passes is the only
// one; one that fails for what may pass is made again after each wait, told before it, and the first failure is told when
// a later one passes. A failure ffmpeg's words say to last, or one that is still there after the last wait, is an
// *EncodeTrialError: the encoder, the size, how many encodes, ffmpeg's words, those of the banner of SVT-AV1 left out, and
// the cause where the words are known. An encode whose pictures have another size has failed. One that does not end within the
// timeout refuses nothing and is not made again. The pictures have the size and the frame rate given, the encodes
// run at the priority of the process that asks, and nothing is left in the directory given, where the files were.
func TestEncodeTrial(t *testing.T) {
	const (
		memory = "CreateBitstreamBuffer failed: out of memory (10):"
		busy   = "OpenEncodeSessionEx failed: incompatible client key (21): (no details)"
	)
	for _, tc := range []struct {
		name    string
		encodes []string // all of them made
		want    EncodeTrialAnswer
		refused string // the words of the refusal, none when empty
		cause   EncodeTrialCause
	}{
		{name: "passes", encodes: []string{fakeTrialPass}},
		{name: "at the priority of the test", encodes: []string{fakeTrialPriority}},
		{name: "fails once", encodes: []string{trialMemoryError, fakeTrialPass}, want: EncodeTrialAnswer{FirstFailure: memory}},
		{name: "fails twice", encodes: []string{trialBusyError, trialMemoryError, fakeTrialPass}, want: EncodeTrialAnswer{FirstFailure: busy}},
		{name: "hangs", encodes: []string{fakeTrialHang}, want: EncodeTrialAnswer{TimedOut: true}},
		{name: "fails, then hangs", encodes: []string{trialMemoryError, fakeTrialHang}, want: EncodeTrialAnswer{TimedOut: true, FirstFailure: memory}},
		{name: "no known cause", encodes: []string{trialMemoryError, trialMemoryError, trialMemoryError}, refused: strings.TrimSpace(trialMemoryError)},
		{name: "no session", encodes: []string{trialMemoryError, trialBusyError, trialBusyError}, refused: trialBusyError, cause: EncodeTrialCauseNVENCSessions},
		{name: "fails, then for what lasts", encodes: []string{trialMemoryError, trialNoGPUError}, refused: trialNoGPUError, cause: EncodeTrialCauseNoNVIDIAGPU},
		{name: "preset", encodes: []string{trialPresetError}, cause: EncodeTrialCauseSVTAV1Preset, refused: trialPresetError[strings.Index(trialPresetError, "\n")+1:]},
		{name: "too wide", encodes: []string{trialWidthError}, refused: trialWidthError, cause: EncodeTrialCauseTooLarge},
		{name: "too high", encodes: []string{trialHeightError}, refused: trialHeightError, cause: EncodeTrialCauseTooLarge},
		{name: "too small", encodes: []string{trialSmallError}, refused: trialSmallError, cause: EncodeTrialCauseTooSmall},
		{name: "too fast", encodes: []string{trialRateError}, refused: trialRateError, cause: EncodeTrialCauseFrameRate},
		{name: "no GPU", encodes: []string{trialNoGPUError}, refused: trialNoGPUError, cause: EncodeTrialCauseNoNVIDIAGPU},
		{name: "no driver", encodes: []string{trialNoCUDAError}, refused: trialNoCUDAError, cause: EncodeTrialCauseNoNVIDIAGPU},
		{name: "no such GPU", encodes: []string{trialIndexError}, refused: trialIndexError, cause: EncodeTrialCauseNVIDIAGPUIndex},
		{name: "no VA-API GPU", encodes: []string{trialVAAPIError}, refused: trialVAAPIError, cause: EncodeTrialCauseNoVAAPIDevice},
		{name: "a size the VA-API GPU has not", encodes: []string{trialVASizeError}, refused: trialVASizeError, cause: EncodeTrialCauseVAAPISize},
		{name: "a feature the GPU has not", encodes: []string{trialNVENCError}, refused: trialNVENCError, cause: EncodeTrialCauseNVENCFeatures},
		{name: "another size", encodes: []string{fakeTrialSize + "1920x802"}, refused: "its encode holds pictures of 1920x802", cause: EncodeTrialCauseOtherSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if own, _, err := processpriority.Get(os.Getpid()); tc.encodes[0] == fakeTrialPriority && (err != nil || own == ProcessPriority) {
				t.Skipf("the tests run at %s (%v): nothing tells a lowered process", own, err)
			}
			fake, dir := useFakeTrial(t, tc.encodes...), t.TempDir()
			config := EncodeTrialConfig{Encoder: "any", Width: 1920, Height: 800, FrameRate: "24000/1001", Encode: trialEncode, Dir: dir}
			if slices.Contains(tc.encodes, fakeTrialHang) {
				config.Timeout = 5 * time.Second // the default one is left to the stand-ins that end by themselves
			}
			var waited []time.Duration
			config.Waiting = func(failure string, wait time.Duration) {
				if want := probeFailureLine(errors.New(strings.TrimSpace(tc.encodes[len(waited)]))); failure != want {
					t.Errorf("want the wait %d for %q, got %q", len(waited), want, failure)
				}
				waited = append(waited, wait)
			}
			start := time.Now()
			answer, err := EncodeTrial(t.Context(), config)
			if want := probeWaits[:len(tc.encodes)-1]; !slices.Equal(waited, want) || len(want) == 2 && time.Since(start) < want[0]+want[1] {
				t.Errorf("want the waits %v, got %v in %s", want, waited, time.Since(start))
			}
			var refusal *EncodeTrialError
			if errors.As(err, &refusal) != (tc.refused != "") || err != nil && refusal == nil {
				t.Fatalf("want a refusal: %t, got %v", tc.refused != "", err)
			}
			if refusal != nil {
				if want := (EncodeTrialError{Encoder: "any", Width: 1920, Height: 800, Tries: len(tc.encodes), Words: tc.refused, Cause: tc.cause}); *refusal != want {
					t.Errorf("want %+v, got %+v", want, *refusal)
				}
				times := ""
				if len(tc.encodes) > 1 {
					times = fmt.Sprintf(" %d times", len(tc.encodes))
				}
				if want := "any failed" + times + " on 2 black pictures of 1920x800:\n" + tc.refused; err.Error() != want {
					t.Errorf("want the error %q, got %q", want, err)
				}
			}
			if answer != tc.want {
				t.Errorf("want %+v, got %+v", tc.want, answer)
			}
			commands := fakeTrialCommands(t, fake)
			if clip := " -i color=black:size=1920x800:rate=24000/1001 -frames:v 2 "; !strings.Contains(commands[0], clip) || !strings.Contains(commands[0], " "+filepath.Join(dir, "encode-trial-")) {
				t.Errorf("want pictures made with %q in %s, got\n%s", clip, dir, commands[0])
			}
			if len(commands) != 1+len(tc.encodes) {
				t.Errorf("want %d encodes, got\n%s", len(tc.encodes), strings.Join(commands[1:], "\n"))
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("the trial left %v", left)
			}
		})
	}
	t.Run("no pictures", func(t *testing.T) {
		dir := t.TempDir()
		useFakeFFmpeg(t, fakeFFmpegFail, "")
		t.Setenv(fakeFFmpegStderrEnv, "No space left on device")
		_, err := EncodeTrial(t.Context(), EncodeTrialConfig{Encoder: "any", Width: 64, Height: 64, Encode: trialEncode, Dir: dir})
		var refusal *EncodeTrialError
		if !errors.Is(err, ErrProbePictures) || errors.As(err, &refusal) || !strings.Contains(err.Error(), "failed to make the pictures of the any trial") || !strings.Contains(err.Error(), "No space left on device") {
			t.Errorf("want an error that accuses no encoder, got %v", err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("the trial left %v", left)
		}
	})
}

// TestEncodeTrialCancelled cancels the trial while its first encode runs, then while its second does: it returns the
// cancellation, no answer and no refusal, starts nothing else and leaves nothing.
func TestEncodeTrialCancelled(t *testing.T) {
	for _, encodes := range [][]string{{fakeTrialHang, fakeTrialPass}, {trialMemoryError, fakeTrialHang}} {
		t.Run(encodes[0], func(t *testing.T) {
			fake, dir := useFakeTrial(t, encodes...), t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(filepath.Join(fake, fakeTrialHeld)); err == nil {
						cancel()
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			answer, err := EncodeTrial(ctx, EncodeTrialConfig{Encoder: "any", Width: 64, Height: 64, Encode: trialEncode, Dir: dir})
			if err != context.Canceled || answer != (EncodeTrialAnswer{}) {
				t.Errorf("want the cancellation and no answer, got %v and %+v", err, answer)
			}
			if commands := fakeTrialCommands(t, fake); len(commands) != 2+slices.Index(encodes, fakeTrialHang) {
				t.Errorf("want nothing after the encode cancelled, got\n%s", strings.Join(commands, "\n"))
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("the trial left %v", left)
			}
		})
	}
}

// TestProbesCancelledWhileWaiting cancels a trial and the probe of hevc_d3d12va while they wait before another try: each
// returns the cancellation at once, not at the end of its wait, starts nothing else and leaves nothing.
func TestProbesCancelledWhileWaiting(t *testing.T) {
	for name, probe := range map[string]struct {
		fake func() string
		run  func(ctx context.Context, dir string, waiting func(string, time.Duration)) error
		made int // the commands before the wait, the one making the pictures included
	}{
		"trial": {func() string { return useFakeTrial(t, trialBusyError, fakeTrialPass) }, func(ctx context.Context, dir string, waiting func(string, time.Duration)) error {
			_, err := EncodeTrial(ctx, EncodeTrialConfig{Encoder: "any", Width: 64, Height: 64, Encode: trialEncode, Dir: dir, Waiting: waiting})
			return err
		}, 2},
		"hevc_d3d12va": {func() string { return useFakeD3D12VA(t, trialMemoryError, trialMemoryError, fakeD3D12VAPass) }, func(ctx context.Context, dir string, waiting func(string, time.Duration)) error {
			_, err := HEVCD3D12VABFramesProbe(ctx, HEVCD3D12VABFramesProbeConfig{Dir: dir, Waiting: waiting})
			return err
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			fake, dir := probe.fake(), t.TempDir()
			probeWaits = []time.Duration{time.Minute}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var waiting time.Time
			err := probe.run(ctx, dir, func(string, time.Duration) {
				waiting = time.Now()
				time.AfterFunc(50*time.Millisecond, cancel)
			})
			if err != context.Canceled || waiting.IsZero() || time.Since(waiting) > 10*time.Second {
				t.Errorf("want the cancellation at once, got %v, the wait started at %s", err, waiting)
			}
			if commands := fakeTrialCommands(t, fake); len(commands) != probe.made {
				t.Errorf("want nothing after the wait cancelled, got\n%s", strings.Join(commands, "\n"))
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("the probe left %v", left)
			}
		})
	}
}

// TestEncodersOwnPriority runs every encoder function on a stand-in for ffmpeg that fails once its process is lowered: with
// OwnPriority it stays at the priority of the test, without it is lowered.
func TestEncodersOwnPriority(t *testing.T) {
	if own, _, err := processpriority.Get(os.Getpid()); err != nil || own == ProcessPriority {
		t.Skipf("the tests run at %s (%v): nothing tells a lowered process", own, err)
	}
	ctx := t.Context()
	for encoder, encode := range map[Encoder]func(input, output string, own bool) error{
		HEVCEncoderLibx265: func(input, output string, own bool) error {
			return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		HEVCEncoderNVEnc: func(input, output string, own bool) error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		HEVCEncoderVAAPI: func(input, output string, own bool) error {
			return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		HEVCEncoderD3D12VA: func(input, output string, own bool) error {
			return HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		HEVCEncoderVideoToolbox: func(input, output string, own bool) error {
			return HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		AV1EncoderLibaom: func(input, output string, own bool) error {
			return AV1LibaomEncodeQP(ctx, AV1LibaomEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		AV1EncoderSVTAV1: func(input, output string, own bool) error {
			return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		AV1EncoderNVEnc: func(input, output string, own bool) error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
		AV1EncoderVAAPI: func(input, output string, own bool) error {
			return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 25, OwnPriority: own})
		},
	} {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, own %t", encoder, own), func(t *testing.T) {
				useFakeTrial(t, fakeTrialPriority)
				input, output := filepath.Join(t.TempDir(), "input.mkv"), filepath.Join(t.TempDir(), "encode.mkv")
				if err := os.WriteFile(input, []byte("64x64"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := encode(input, output, own); (err == nil) != own {
					t.Errorf("want ffmpeg left at the priority of the test: %t, got %v", own, err)
				}
			})
		}
	}
}
