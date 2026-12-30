package ffmpeg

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

	"github.com/hekmon/processpriority"
)

// fakeD3D12VAEncodesEnv says what the encodes of fakeFFmpegD3D12VA do: the first with B-frames, the ones
// without, then the next ones with B-frames, separated by \x1f. Each is fakeD3D12VAPass, fakeD3D12VAHang,
// fakeD3D12VAPriority, or the text the encode prints on its standard error before it fails. The one without can hold
// several, separated by \x1e, one for each of its encodes, the last for those after them.
const (
	fakeD3D12VAEncodesEnv = "SPTENC_TEST_FAKE_D3D12VA_ENCODES"
	fakeD3D12VAPass       = "pass"
	fakeD3D12VAHang       = "hang"
	// fakeD3D12VAPriority passes, unless its process is lowered to ProcessPriority within half a second.
	fakeD3D12VAPriority = "priority"
	// fakeD3D12VALog and fakeD3D12VAHeld are files of the fake in its directory: its command lines, one a line,
	// and the mark of an encode holding still.
	fakeD3D12VALog  = "commands.log"
	fakeD3D12VAHeld = "held"
)

// What ffmpeg says of a B-frame on an NVIDIA GPU (9.1, its first lines, then the same with the failure of an
// upload before them, at 3840x2160), and of a Matroska file of this
// encoder before 9.1.
const (
	d3d12vaDriverError = "[hevc_d3d12va @ 0000014d02b28a80] Encode failed: Unknown error occurred.\n" +
		"[vost#0:0/hevc_d3d12va @ 0000014d052881c0] [enc:hevc_d3d12va @ 0000014d04f41140] Error submitting video frame to the encoder"
	d3d12vaUploadError = "[AVHWFramesContext @ 000001baa2a8f940] Could not create the texture\n" +
		"[hwupload @ 000001b98ee63900] Failed to allocate frame to upload to.\n" + d3d12vaDriverError
	d3d12vaDriverCause = "Encode failed: Unknown error occurred"
	d3d12vaHeaderError = "[out#0/matroska @ 000001] Could not write header (incorrect codec parameters ?): Invalid data found when processing input"
)

// runFakeD3D12VA runs fakeFFmpegD3D12VA, dir its directory: ffprobe describing the clip of the probe, or
// ffmpeg writing it, or ffmpeg encoding it as fakeD3D12VAEncodesEnv says.
func runFakeD3D12VA(dir string, args []string) int {
	if slices.Contains(args, "-print_format") {
		fmt.Print(`{"streams": [{"index": 0, "codec_type": "video", "codec_name": "ffv1", "pix_fmt": "yuv420p10le"}], "format": {"duration": "1", "size": "1", "bit_rate": "1"}}`)
		return 0
	}
	log, err := os.OpenFile(filepath.Join(dir, fakeD3D12VALog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = fmt.Fprintln(log, strings.Join(args, " "))
		err = errors.Join(err, log.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if i := slices.Index(args, "-init_hw_device"); i >= 0 && args[len(args)-1] == "-" {
		return runFakeD3D12VADevice(strings.TrimPrefix(args[i+1], "d3d12va=d12:"))
	}
	does := fakeD3D12VAPass
	if slices.Contains(args, string(HEVCEncoderD3D12VA)) {
		encodes := strings.Split(os.Getenv(fakeD3D12VAEncodesEnv), "\x1f")
		commands, err := os.ReadFile(filepath.Join(dir, fakeD3D12VALog))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		switch {
		case args[slices.Index(args, "-bf")+1] == "0":
			withouts := strings.Split(encodes[1], "\x1e")
			does = withouts[min(strings.Count(string(commands), " -bf 0 "), len(withouts))-1]
		case strings.Count(string(commands), " -bf 2 ") == 1: // this one
			does = encodes[0]
		default:
			does = encodes[2]
		}
	}
	if does == fakeD3D12VAPriority {
		does = fakeD3D12VAPass
		for start := time.Now(); time.Since(start) < 500*time.Millisecond && does == fakeD3D12VAPass; time.Sleep(10 * time.Millisecond) {
			if priority, _, err := processpriority.Get(os.Getpid()); err != nil || priority == ProcessPriority {
				does = fmt.Sprintf("lowered to %s (%v)", priority, err)
			}
		}
	}
	switch does {
	case fakeD3D12VAPass:
		if err := os.WriteFile(args[len(args)-1], []byte("video"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case fakeD3D12VAHang:
		if err := os.WriteFile(filepath.Join(dir, fakeD3D12VAHeld), nil, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		time.Sleep(time.Minute)
		return 0
	}
	fmt.Fprintln(os.Stderr, does)
	fmt.Println("progress=end") // the end of the progress, which a failed ffmpeg writes too
	return 171
}

// useFakeD3D12VA makes FFMPEGBinary and FFProbeBinary the fake for the rest of the test, its encodes doing
// what is given (see fakeD3D12VAEncodesEnv), and returns its directory.
func useFakeD3D12VA(t *testing.T, withBFrames, without, again string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	useFakeFFmpeg(t, fakeFFmpegD3D12VA, dir)
	probe := FFProbeBinary
	t.Cleanup(func() { FFProbeBinary = probe })
	FFProbeBinary = FFMPEGBinary
	t.Setenv(fakeD3D12VAEncodesEnv, strings.Join([]string{withBFrames, without, again}, "\x1f"))
	shortProbeWaits(t)
	return dir
}

// fakeD3D12VACommands returns the command lines the fake was given, and those of its encodes among them.
func fakeD3D12VACommands(t *testing.T, dir string) (commands, encodes []string) {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(dir, fakeD3D12VALog))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(log)) {
		commands = append(commands, strings.TrimSuffix(line, "\n"))
		if strings.Contains(line, " hevc_d3d12va ") {
			encodes = append(encodes, commands[len(commands)-1])
		}
	}
	return
}

// TestHEVCD3D12VABFramesProbe runs the probe on a stand-in for ffmpeg and ffprobe, on every machine: with
// B-frames passing, their encode alone is made; with them failing or not ending, the same without is, and then
// the first once more, whose success keeps the B-frames and whose failure turns them off, with its cause. The
// cause is said to be the one of NVIDIA's drivers for their words alone. With the encode without B-frames failing
// too, both are made again after each wait, told before it, unless ffmpeg's words or a timeout say that it is no use, and
// a later success is an answer as the first would be. Where they still fail, the error holds ffmpeg's, the GPU and the size asked, and what it means for a Matroska file that can not be
// written. The encodes are those of a segment on the GPU given, but for their B-frames, the pictures have the
// size given, and nothing is left in the directory given, where the pictures were. They run at the priority of
// the process that asks.
func TestHEVCD3D12VABFramesProbe(t *testing.T) {
	const (
		memory = "[hevc_d3d12va @ 000001] Failed to create encoder heap: out of memory"
		closed = "[D3D12VA @ 000001] Failed to create Direct 3D 12 device (8007000e)\nDevice creation failed: -1313558101." // E_OUTOFMEMORY
	)
	for _, tc := range []struct {
		name                 string
		with, without, again string
		bFrames              []string // the -bf of the encodes made
		want                 HEVCD3D12VABFrames
		waits                int
		refused, notesOld    bool
		says                 string
	}{
		{name: "passes", with: fakeD3D12VAPass, bFrames: []string{"2"}},
		{name: "fails, passes without", with: d3d12vaDriverError, without: fakeD3D12VAPass, again: d3d12vaDriverError, bFrames: []string{"2", "0", "2"},
			want: HEVCD3D12VABFrames{Off: true, Cause: d3d12vaDriverCause, NVIDIADriver: true}},
		{name: "fails while a frame is uploaded", with: d3d12vaUploadError, without: fakeD3D12VAPass, again: d3d12vaUploadError, bFrames: []string{"2", "0", "2"},
			want: HEVCD3D12VABFrames{Off: true, Cause: d3d12vaDriverCause, NVIDIADriver: true}},
		{name: "at the priority of the test", with: fakeD3D12VAPriority, bFrames: []string{"2"}},
		{name: "fails for a moment", with: memory, without: fakeD3D12VAPass, again: fakeD3D12VAPass, bFrames: []string{"2", "0", "2"}},
		{name: "fails for another reason", with: d3d12vaDriverError, without: fakeD3D12VAPass, again: memory, bFrames: []string{"2", "0", "2"},
			want: HEVCD3D12VABFrames{Off: true, Cause: "Failed to create encoder heap: out of memory"}},
		{name: "hangs, passes without", with: fakeD3D12VAHang, without: fakeD3D12VAPass, again: fakeD3D12VAHang, bFrames: []string{"2", "0", "2"},
			want: HEVCD3D12VABFrames{Off: true, Cause: "its encode did not end within 5s"}},
		{name: "fails without too", with: d3d12vaDriverError, without: "[d3d12va @ 000001] no device", again: d3d12vaDriverError, bFrames: []string{"2", "0", "2", "0", "2", "0"}, waits: 2,
			refused: true, says: "with B-frames and without, 3 times\n[d3d12va @ 000001] no device"},
		{name: "fails without for a moment", with: memory, without: memory, again: fakeD3D12VAPass, bFrames: []string{"2", "0", "2"}, waits: 1},
		{name: "fails without for a moment, then passes without alone", with: memory, without: memory + "\x1e" + fakeD3D12VAPass, again: d3d12vaDriverError,
			bFrames: []string{"2", "0", "2", "0", "2"}, waits: 1, want: HEVCD3D12VABFrames{Off: true, Cause: d3d12vaDriverCause, NVIDIADriver: true}},
		{name: "a size without a level", with: "[hevc_d3d12va @ 000001] Invalid level 255.", without: "[hevc_d3d12va @ 000001] Invalid level 255.", bFrames: []string{"2", "0"},
			refused: true, says: "with B-frames and without\n[hevc_d3d12va @ 000001] Invalid level 255."},
		{name: "an adapter without video", with: fakeD3D12VADeviceFails, without: fakeD3D12VADeviceFails, bFrames: []string{"2", "0"},
			refused: true, says: "with B-frames and without\n" + fakeD3D12VADeviceFails},
		{name: "a GPU that does not open for a moment", with: closed, without: closed, again: fakeD3D12VAPass, bFrames: []string{"2", "0", "2"}, waits: 1},
		{name: "fails, hangs without", with: d3d12vaDriverError, without: fakeD3D12VAHang, bFrames: []string{"2", "0"},
			refused: true, says: "its encode did not end within 5s"},
		{name: "ffmpeg before 9.1", with: d3d12vaHeaderError, without: d3d12vaHeaderError, bFrames: []string{"2", "0"},
			refused: true, notesOld: true, says: d3d12vaHeaderError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if own, _, err := processpriority.Get(os.Getpid()); tc.with == fakeD3D12VAPriority && (err != nil || own == ProcessPriority) {
				t.Skipf("the tests run at %s (%v): nothing tells a lowered process", own, err)
			}
			fake, dir := useFakeD3D12VA(t, tc.with, tc.without, tc.again), t.TempDir()
			config := HEVCD3D12VABFramesProbeConfig{Device: 3, Width: 1920, Height: 800, Dir: dir}
			if tc.with == fakeD3D12VAHang || tc.without == fakeD3D12VAHang {
				config.Timeout = 5 * time.Second // the default one is left to the stand-ins that end by themselves
			}
			var waited []time.Duration
			config.Waiting = func(failure string, wait time.Duration) {
				if want := probeFailureLine(errors.New(strings.Split(tc.without, "\x1e")[0])); failure != want {
					t.Errorf("want a wait for %q, got %q", want, failure)
				}
				waited = append(waited, wait)
			}
			answer, err := HEVCD3D12VABFramesProbe(t.Context(), config)
			if !slices.Equal(waited, probeWaits[:tc.waits]) {
				t.Errorf("want the waits %v, got %v", probeWaits[:tc.waits], waited)
			}
			if (err != nil) != tc.refused {
				t.Fatalf("want an error: %t, got %v", tc.refused, err)
			}
			if err != nil {
				for _, says := range []string{"hevc_d3d12va failed on the GPU of index 3, on 1920x800 pictures", tc.says} {
					if !strings.Contains(err.Error(), says) {
						t.Errorf("want an error holding %q, got: %s", says, err)
					}
				}
				if strings.Contains(err.Error(), "it takes ffmpeg 9.1 or newer") != tc.notesOld {
					t.Errorf("want an error asking for ffmpeg 9.1: %t, got: %s", tc.notesOld, err)
				}
			}
			if answer != tc.want {
				t.Errorf("want %+v, got %+v", tc.want, answer)
			}
			commands, encodes := fakeD3D12VACommands(t, fake)
			if clip := " -i color=black:size=1920x800:rate=24 -frames:v 8 "; !strings.Contains(commands[0], clip) || !strings.Contains(commands[0], " "+filepath.Join(dir, "d3d12va-probe-")) {
				t.Errorf("want pictures made with %q in %s, got\n%s", clip, dir, commands[0])
			}
			if len(encodes) != len(tc.bFrames) {
				t.Fatalf("want encodes with -bf %v, got\n%s", tc.bFrames, strings.Join(encodes, "\n"))
			}
			for i, encode := range encodes {
				for _, want := range []string{"-init_hw_device d3d12va=d12:3 ", ",format=p010le,hwupload ", " -profile:v main10 -bf " + tc.bFrames[i] + " -rc_mode CQP ", ".mkv"} {
					if !strings.Contains(encode, want) {
						t.Errorf("want %q in the encode\n%s", want, encode)
					}
				}
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("the probe left %v", left)
			}
		})
	}
}

// TestHEVCD3D12VABFramesProbeCancelled cancels the probe while an encode of it runs, each of the three in
// turn: the probe returns the cancellation, no answer, and starts no other encode.
func TestHEVCD3D12VABFramesProbeCancelled(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		with, without, again string
		encodes              int
	}{
		{"with B-frames", fakeD3D12VAHang, fakeD3D12VAPass, fakeD3D12VAPass, 1},
		{"without", d3d12vaDriverError, fakeD3D12VAHang, fakeD3D12VAPass, 2},
		{"with B-frames again", d3d12vaDriverError, fakeD3D12VAPass, fakeD3D12VAHang, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, dir := useFakeD3D12VA(t, tc.with, tc.without, tc.again), t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(filepath.Join(fake, fakeD3D12VAHeld)); err == nil {
						cancel()
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			answer, err := HEVCD3D12VABFramesProbe(ctx, HEVCD3D12VABFramesProbeConfig{Dir: dir})
			if !errors.Is(err, context.Canceled) || answer != (HEVCD3D12VABFrames{}) {
				t.Errorf("want the cancellation and no answer, got %v and %+v", err, answer)
			}
			if _, encodes := fakeD3D12VACommands(t, fake); len(encodes) != tc.encodes {
				t.Errorf("want %d encodes, got\n%s", tc.encodes, strings.Join(encodes, "\n"))
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("the probe left %v", left)
			}
		})
	}
}

// d3d12vaBFramesHere returns whether the encodes of a test must go without B-frames on this machine, as the
// probe says, and skips the test where a command written here, two uploaded frames without B-frames into
// Matroska, does not encode: no ffmpeg, no such encoder or GPU, or an ffmpeg before 9.1. Where it does, a probe
// that refuses is an error: it would have skipped the test of the encoder it breaks.
func d3d12vaBFramesHere(t *testing.T) (noBFrames bool) {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	encoders, err := GetEncoders(t.Context())
	if err != nil {
		t.Fatalf("list ffmpeg's encoders: %s", err)
	}
	if !encoders.Has(string(HEVCEncoderD3D12VA)) {
		t.Skipf("ffmpeg has no %s encoder", HEVCEncoderD3D12VA)
	}
	if output, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-init_hw_device", "d3d12va=d12:0",
		"-filter_hw_device", "d12", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24", "-frames:v", "2", "-vf", "format=p010le,hwupload",
		"-c:v", "hevc_d3d12va", "-bf", "0", filepath.Join(t.TempDir(), "encode.mkv")).CombinedOutput(); err != nil {
		t.Skipf("%s does not encode on this machine: %s\n%s", HEVCEncoderD3D12VA, err, output)
	}
	answer, err := HEVCD3D12VABFramesProbe(t.Context(), HEVCD3D12VABFramesProbeConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Off {
		t.Logf("B-frames fail on this machine: %s", answer.Cause)
	}
	return answer.Off
}
