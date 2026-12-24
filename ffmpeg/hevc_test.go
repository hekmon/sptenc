package ffmpeg

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestHEVCVideoToolboxEncodeQPOneAtATime checks that the hevc_videotoolbox encodes of the process
// never overlap (see HEVCVideoToolboxEncodeQP), through an ffmpeg that fails when another one runs
// (the test binary, fakeFFmpegLock).
func TestHEVCVideoToolboxEncodeQPOneAtATime(t *testing.T) {
	dir := t.TempDir()
	running := filepath.Join(dir, "running")
	useFakeFFmpeg(t, fakeFFmpegLock, running)
	// The fake does fail one of two runs at once
	first, second := exec.Command(FFMPEGBinary), exec.Command(FFMPEGBinary)
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	firstErr, secondErr := first.Wait(), second.Wait()
	if (firstErr == nil) == (secondErr == nil) {
		t.Fatalf("the fake ffmpeg should fail exactly one of two runs at once, got %v and %v", firstErr, secondErr)
	}
	// Encodes started together run one after the other
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = HEVCVideoToolboxEncodeQP(context.Background(), HEVCVideoToolboxEncodeQPConfig{
				// the input is only probed, and its probe failing is not an error (software decode)
				Input:        filepath.Join(dir, "segment.mkv"),
				Output:       filepath.Join(dir, fmt.Sprintf("encode_%d.mkv", i)),
				Quantization: 39,
				RuntimeError: func(error) {},
			})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("encode %d ran at the same time as another one: %v", i, err)
		}
	}
}

// TestNVEncLookahead checks the command lines of the NVENC encode functions, read from their Debug
// callback (see HEVCNVEncEncodeQP): -rc-lookahead 32 for an input that is not PQ, at a QP and in
// lossless, and no lookahead for a PQ input, with hevc_nvenc and av1_nvenc, the input's PQ said by
// the config alone. ffmpeg and ffprobe are paths that do not exist: the command line is given
// before ffmpeg starts, and the probe of the input failing is no error (software decode, the
// config alone then saying PQ), so the test needs neither, nor a GPU.
func TestNVEncLookahead(t *testing.T) {
	ffmpegBinary, ffprobeBinary := FFMPEGBinary, FFProbeBinary
	t.Cleanup(func() { FFMPEGBinary, FFProbeBinary = ffmpegBinary, ffprobeBinary })
	dir := t.TempDir()
	FFMPEGBinary, FFProbeBinary = filepath.Join(dir, "no-ffmpeg"), filepath.Join(dir, "no-ffprobe")
	input, output := filepath.Join(dir, "segment.mkv"), filepath.Join(dir, "encode.mkv")
	for _, tc := range []struct {
		name   string
		encode func(pq bool, debug func(string)) error
	}{
		{"hevc_nvenc, QP 30", func(pq bool, debug func(string)) error {
			return HEVCNVEncEncodeQP(context.Background(), HEVCNVEncEncodeQPConfig{Input: input, PQ: pq, Preset: NVEncPresetP7,
				Quantization: 30, Output: output, Debug: debug})
		}},
		{"hevc_nvenc, lossless", func(pq bool, debug func(string)) error {
			return HEVCNVEncEncodeQP(context.Background(), HEVCNVEncEncodeQPConfig{Input: input, PQ: pq, Preset: NVEncPresetP7,
				Quantization: HEVCLossless, Output: output, Debug: debug})
		}},
		{"av1_nvenc, QP 100", func(pq bool, debug func(string)) error {
			return AV1NVEncEncodeQP(context.Background(), AV1NVEncEncodeQPConfig{Input: input, PQ: pq, Preset: NVEncPresetP7,
				Quantization: 100, Output: output, Debug: debug})
		}},
	} {
		for _, pq := range []bool{false, true} {
			name := fmt.Sprintf("%s, PQ %t", tc.name, pq)
			var lines []string
			if err := tc.encode(pq, func(msg string) { lines = append(lines, msg) }); err == nil {
				t.Errorf("%s: want the start of %s failing, got no error", name, FFMPEGBinary)
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "Encode with: ") {
				t.Fatalf("%s: want one command line, got %q", name, lines)
			}
			depths := lookaheadDepths(lines[0])
			if !pq {
				if !slices.Equal(depths, []string{"32"}) {
					t.Errorf("%s: want -rc-lookahead 32 once, got %q in\n%s", name, depths, lines[0])
				}
			} else if len(depths) != 0 {
				t.Errorf("%s: want no lookahead, got %q in\n%s", name, depths, lines[0])
			}
		}
	}
}

// TestNVEncLookaheadReadsPQ checks that the NVENC encode functions read the transfer of their input
// from the probe they make of it (see HEVCNVEncEncodeQPConfig.PQ): given PQ false, a PQ input
// (FFV1 declaring smpte2084) is encoded without a lookahead, an SDR one (bt709) with -rc-lookahead
// 32, with hevc_nvenc and av1_nvenc. The clips are made with ffmpeg and probed with ffprobe, then
// ffmpeg is a path that does not exist (the command line is given before it starts), so the test
// needs no GPU. Skipped without ffmpeg or ffprobe.
func TestNVEncLookaheadReadsPQ(t *testing.T) {
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	clip := func(name, transfer string) string {
		path := filepath.Join(dir, name)
		if out, err := exec.Command(FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			"testsrc2=size=64x64:rate=24,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv,format=yuv420p10le",
			"-frames:v", "2", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", path, err, out)
		}
		stats, err := GetStreamsInfos(context.Background(), GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if video := stats.VideoTrackSkippingCovers(); video == nil || video.ColorTransfer != transfer {
			t.Fatalf("%s declares %+v, want the transfer %s", path, video, transfer)
		}
		return path
	}
	pq, sdr := clip("pq.mkv", "smpte2084"), clip("sdr.mkv", "bt709")
	ffmpegBinary := FFMPEGBinary
	t.Cleanup(func() { FFMPEGBinary = ffmpegBinary })
	FFMPEGBinary = filepath.Join(dir, "no-ffmpeg")
	output := filepath.Join(dir, "encode.mkv")
	for _, tc := range []struct {
		name   string
		encode func(input string, debug func(string)) error
	}{
		{"hevc_nvenc", func(input string, debug func(string)) error {
			return HEVCNVEncEncodeQP(context.Background(), HEVCNVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7,
				Quantization: 30, Output: output, Debug: debug})
		}},
		{"av1_nvenc", func(input string, debug func(string)) error {
			return AV1NVEncEncodeQP(context.Background(), AV1NVEncEncodeQPConfig{Input: input, Preset: NVEncPresetP7,
				Quantization: 100, Output: output, Debug: debug})
		}},
	} {
		for _, input := range []string{pq, sdr} {
			name := tc.name + ", " + filepath.Base(input) + ", PQ false"
			var lines []string
			if err := tc.encode(input, func(msg string) { lines = append(lines, msg) }); err == nil {
				t.Errorf("%s: want the start of %s failing, got no error", name, FFMPEGBinary)
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "Encode with: ") {
				t.Fatalf("%s: want one command line, got %q", name, lines)
			}
			depths := lookaheadDepths(lines[0])
			if input == sdr && !slices.Equal(depths, []string{"32"}) {
				t.Errorf("%s: want -rc-lookahead 32 once, got %q in\n%s", name, depths, lines[0])
			}
			if input == pq && len(depths) != 0 {
				t.Errorf("%s: want no lookahead, got %q in\n%s", name, depths, lines[0])
			}
		}
	}
}

// lookaheadDepths returns the value given after each -rc-lookahead argument of a command line, as
// getPrintableCMDLine prints it (the arguments of the NVENC tests holding no space).
func lookaheadDepths(line string) (depths []string) {
	args := strings.Fields(line)
	for i, arg := range args {
		if arg == "-rc-lookahead" {
			if i+1 < len(args) {
				depths = append(depths, args[i+1])
			} else {
				depths = append(depths, "")
			}
		}
	}
	return
}
