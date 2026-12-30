package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/pipeline"
)

// fakeD3D12VAEnv makes the test binary, given as --ffmpeg-path, a fake ffmpeg that has hevc_d3d12va on every
// machine (d3d12vaFFmpeg). Its value is, on three lines, the path of the real ffmpeg, then what an encode
// with B-frames and one without do: fakeD3D12VAPass, or the error they print before they fail.
const (
	fakeD3D12VAEnv  = "SPTENC_TEST_FAKE_D3D12VA"
	fakeD3D12VAPass = "pass"
	// fakeD3D12VAGPUs is how many GPUs it has: it opens another index without a word, as ffmpeg does.
	fakeD3D12VAGPUs = 4
)

// d3d12vaFFmpeg runs the fake ffmpeg of fakeD3D12VAEnv, whose value is spec: it adds hevc_d3d12va to the
// encoders of the real one, which makes every other run, without the GPU: the encodes of hevc_d3d12va that pass
// with libx265, their pictures not uploaded, and what is decoded on the CPU. It says which GPU it opens, as
// ffmpeg does, where nothing is encoded. It does not return.
func d3d12vaFFmpeg(spec string) {
	lines := strings.Split(spec, "\n")
	args := os.Args[1:]
	if slices.Contains(args, string(ffmpeg.HEVCEncoderD3D12VA)) {
		does := lines[1]
		if args[slices.Index(args, "-bf")+1] == "0" {
			does = lines[2]
		}
		if does != fakeD3D12VAPass {
			fmt.Fprintln(os.Stderr, does)
			os.Exit(171)
		}
	}
	if device := slices.Index(args, "-init_hw_device"); device >= 0 && args[len(args)-1] == "-" {
		if index, err := strconv.Atoi(strings.TrimPrefix(args[device+1], "d3d12va=d12:")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		} else if index >= 0 && index < fakeD3D12VAGPUs {
			fmt.Fprintf(os.Stderr, "[D3D12VA @ 000001fe4698f840] Using device 10de:2b85 (Stand-in %d).\n", index)
		}
	}
	var software []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-init_hw_device", "-filter_hw_device", "-hwaccel", "-hwaccel_device", "-rc_mode":
			i++ // with its value
		case string(ffmpeg.HEVCEncoderD3D12VA):
			software = append(software, string(ffmpeg.HEVCEncoderLibx265), "-preset", "ultrafast", "-x265-params", "log-level=error")
		default:
			software = append(software, strings.Replace(args[i], ",format=p010le,hwupload", ",format=yuv420p10le", 1))
		}
	}
	cmd := childprocess.Command(lines[0], software...)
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
		fmt.Println(" V....D hevc_d3d12va         stand-in (codec hevc)")
	}
	os.Exit(0)
}

// TestEncodeD3D12VABFrames runs encode with hevc_d3d12va, on every machine, through a stand-in for the driver
// (fakeD3D12VAEnv), on a file and on a pre-split directory. B-frames that pass are those of every encode, and
// nothing is said; where they fail, every encode goes without, one line says so with ffmpeg's error, and
// the QP statistics go to a file of their own. The probe comes before the scenes are detected and the frames
// counted, after a line saying that the GPU is asked, on the GPU of the run, at the size its pictures
// are decoded to, their container's crop off, its files in the temporary directory of the run. Where both fail, the run is refused there, with what an ffmpeg
// too old needs, and leaves nothing: no output, no statistics, no temporary directory. A source refused for what
// it is, a PQ one, is refused before the GPU is asked.
func TestEncodeD3D12VABFrames(t *testing.T) {
	encodeTools(t)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	const (
		driver = "[hevc_d3d12va @ 0000014d02b28a80] Encode failed: Unknown error occurred."
		header = "[out#0/matroska @ 000001] Could not write header (incorrect codec parameters ?): Invalid data found when processing input"
	)
	ctx := t.Context()
	// 324x196, cropped to 320x192 by their container
	clip := func(dir, name, duration string) string {
		return testDeclaring(t, testSegmentDeclaring(t, ctx, t.TempDir(), name, "testsrc2=size=324x196:rate=24:duration="+duration, "-pix_fmt", "yuv420p", "-c:v", "ffv1"),
			filepath.Join("..", filepath.Base(dir), name), [4]int{4, 0, 2, 2})
	}
	source, segments := clip(t.TempDir(), "source.mkv", "1"), t.TempDir()
	clip(segments, "seg_01.mkv", "0.5")
	clip(segments, "seg_02.mkv", "0.5")
	pqSegments := t.TempDir()
	pqSource := testSegmentDeclaring(t, ctx, pqSegments, "seg_01.mkv",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	const probed, asked = "Make the pictures of the hevc_d3d12va probe", "Asking the GPU of index 3 whether hevc_d3d12va encodes on it, and with B-frames..."
	for _, tc := range []struct {
		name          string
		with, without string
		bFrames       string // of every encode of a segment, none when the run is refused
		cache         string
		warning       string
		refusal       []string
		pq            bool // refused before the GPU is asked
	}{
		{name: "pass", with: fakeD3D12VAPass, without: driver, bFrames: "2", cache: "qphistory_hevc_d3d12va.model~*.json"},
		{name: "fail", with: driver, without: fakeD3D12VAPass, bFrames: "0", cache: "qphistory_hevc_d3d12va~bf0.model~*.json",
			warning: "WARNING: hevc_d3d12va failed twice with B-frames on the GPU of index 3 (Encode failed: Unknown error occurred, as on NVIDIA's drivers) " +
				"and passed without: encoding without them, which can make the output larger"},
		{name: "ffmpeg too old", with: header, without: header, refusal: []string{"hevc_d3d12va failed on the GPU of index 3, on 320x192 pictures", header, "ffmpeg 9.1 or newer"}},
		{name: "PQ", with: fakeD3D12VAPass, without: fakeD3D12VAPass, refusal: []string{"coded with the PQ transfer"}, pq: true},
	} {
		for _, directory := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, directory %t", tc.name, directory), func(t *testing.T) {
				work, output, cache := t.TempDir(), filepath.Join(t.TempDir(), "output.mkv"), t.TempDir()
				args := []string{"--" + debugFlagName, "--" + ffmpegPathFlagName, testExecutable(t), "encode",
					"--" + encoderFlagName, string(ffmpeg.HEVCEncoderD3D12VA), "--" + statsCacheDirFlagName, cache, "--" + tmpDirFlagName, work,
					"--" + d3d12vaGPUIndexFlagName, "3"}
				source, segments := source, segments
				if tc.pq {
					source, segments = pqSource, pqSegments
				}
				longStep := "Detecting scenes"
				if directory {
					args = append(args, "--"+originalFileFlagName, source, segments)
					longStep = "Count frames with"
				} else {
					args = append(args, source)
				}
				log, err := runSptenc(t, []string{fakeD3D12VAEnv + "=" + strings.Join([]string{real, tc.with, tc.without}, "\n"),
					sptencBrightnessScorerEnv + "=1"}, append(args, output)...)
				caches, _ := filepath.Glob(filepath.Join(cache, "*.json"))
				if tc.refusal != nil {
					if err == nil {
						t.Fatalf("want the run refused, got\n%s", log)
					}
					for _, want := range tc.refusal {
						if !strings.Contains(log, want) {
							t.Errorf("want %q in\n%s", want, log)
						}
					}
					if strings.Contains(log, longStep) {
						t.Errorf("want the run refused before %q, got\n%s", longStep, log)
					}
					if strings.Contains(log, probed) == tc.pq {
						t.Errorf("want the GPU asked: %t, got\n%s", !tc.pq, log)
					}
					if _, err := os.Stat(output); err == nil || len(caches) != 0 {
						t.Errorf("the refused run left its output (%v) or statistics %v", err == nil, caches)
					}
					if left, _ := os.ReadDir(work); len(left) != 0 {
						t.Errorf("the refused run left %v", left)
					}
					return
				}
				if err != nil {
					t.Fatalf("want the run to complete, got %v\n%s", err, log)
				}
				says, probe, step := strings.Index(log, asked), strings.Index(log, probed), strings.Index(log, longStep)
				if says < 0 || probe < says || step < probe || strings.Count(log, probed) != 1 {
					t.Fatalf("want one probe, after %q and before %q, got one at %d, and those at %d and %d", asked, longStep, probe, says, step)
				}
				for line := range strings.Lines(log[probe:step]) {
					if strings.Contains(line, probed) && !(strings.Contains(line, "size=320x192:") && strings.Contains(line, filepath.Base(work))) {
						t.Errorf("want pictures of 320x192 in %s, got\n%s", work, line)
					}
					if strings.Contains(line, " -c:v hevc_d3d12va ") && !strings.Contains(line, "d3d12va=d12:3 ") {
						t.Errorf("want the probe on the GPU of index 3, got\n%s", line)
					}
				}
				if got := strings.Count(log, "WARNING: hevc_d3d12va failed"); (got == 1) != (tc.warning != "") || got > 1 || !strings.Contains(log, tc.warning) {
					t.Errorf("want once %q, got %d such lines in\n%s", tc.warning, got, log)
				}
				encodes := 0
				for line := range strings.Lines(log[step:]) {
					if strings.Contains(line, " -c:v hevc_d3d12va ") {
						if encodes++; !strings.Contains(line, " -bf "+tc.bFrames+" ") {
							t.Errorf("want -bf %s in\n%s", tc.bFrames, line)
						}
					}
				}
				if encodes < 2 {
					t.Errorf("want the encodes of a search, got %d", encodes)
				}
				if matching, _ := filepath.Glob(filepath.Join(cache, tc.cache)); len(caches) != 1 || !slices.Equal(caches, matching) {
					t.Errorf("want the statistics in %s, got %v", tc.cache, caches)
				}
				stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output, CountPackets: true})
				if err != nil {
					t.Fatal(err)
				}
				if video := stats.VideoTrack(); video.NbReadPackets != 24 {
					t.Errorf("want 24 frames in the output, got %d", video.NbReadPackets)
				}
			})
		}
	}
}

// TestProbeD3D12VABFramesCancelled cancels the probe while its first command runs (see cancelWhileHeld): it
// returns the cancellation, says nothing but that it asks, and leaves the adapter as it was. The other encoders are asked
// nothing: ffmpeg is not started for them.
func TestProbeD3D12VABFramesCancelled(t *testing.T) {
	var out strings.Builder
	adapter := &pipeline.EncoderAdapter{Encoder: ffmpeg.HEVCEncoderD3D12VA}
	video, dir := &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192}, t.TempDir()
	cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
		if err := probeD3D12VABFrames(ctx, &out, adapter, video, "", dir, false); !errors.Is(err, context.Canceled) {
			t.Errorf("want the cancellation, got %v", err)
		}
	})
	if left, _ := os.ReadDir(dir); strings.Count(out.String(), "\n") != 1 || adapter.D3D12VANoBFrames || len(left) != 0 {
		t.Errorf("want one line said, nothing set nor left, got %q, %t and %v", out.String(), adapter.D3D12VANoBFrames, left)
	}
	ffmpeg.FFMPEGBinary = filepath.Join(dir, "no-ffmpeg") // cancelWhileHeld restores it when the test ends
	for _, encoder := range allEncoders {
		if encoder == string(ffmpeg.HEVCEncoderD3D12VA) {
			continue
		}
		if err := probeD3D12VABFrames(t.Context(), &out, &pipeline.EncoderAdapter{Encoder: ffmpeg.Encoder(encoder)}, video, "", dir, false); err != nil {
			t.Errorf("%s was probed: %s", encoder, err)
		}
	}
}

// TestD3D12VAGPUIndex gives every command using D3D12VA, to encode or only to decode, a GPU index the stand-in for
// the driver does not have: each is refused with the GPUs there are, before its input is read, and leaves nothing.
// An index that nothing reads, without a decode flag or a D3D12VA encoder, is not looked at, and a negative
// one is refused as a flag.
func TestD3D12VAGPUIndex(t *testing.T) {
	encodeTools(t)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	source := testSegmentDeclaring(t, t.Context(), t.TempDir(), "source.mkv", "testsrc2=size=320x192:rate=24:duration=0.5", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	decode, output := "--"+d3d12DecFlagName, "OUTPUT"
	const missing = "--d3d12va-gpu-index 9: Windows has no GPU of index 9, and ffmpeg would use another one: give one of " +
		"0 (Stand-in 0), 1 (Stand-in 1), 2 (Stand-in 2), 3 (Stand-in 3)"
	for _, tc := range []struct {
		name, index, refusal string
		command              []string
	}{
		{"encode, the encoder", "9", missing, []string{"encode", "--" + encoderFlagName, "hevc_d3d12va", source, output}},
		{"encode, the decoder", "9", missing, []string{"encode", "--" + encoderFlagName, "libx265", decode, source, output}},
		{"encode, negative", "-1", "must be 0", []string{"encode", "--" + encoderFlagName, "hevc_d3d12va", source, output}},
		{"master", "9", missing, []string{"master", decode, source, output}},
		{"split", "9", missing, []string{"split", decode, source, output}},
		{"vmaf", "9", missing, []string{"vmaf", decode, source, source}},
		{"master, not read", "9", "", []string{"master", source, output}},
		{"master, one there is", "3", "", []string{"master", decode, source, output}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			args := []string{"--" + ffmpegPathFlagName, testExecutable(t), tc.command[0], "--" + d3d12vaGPUIndexFlagName + "=" + tc.index}
			if tc.command[0] == "encode" {
				args = append(args, "--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+tmpDirFlagName, work)
			}
			for _, arg := range tc.command[1:] {
				if arg == output {
					arg = filepath.Join(work, "output.mkv")
				}
				args = append(args, arg)
			}
			log, err := runSptenc(t, []string{fakeD3D12VAEnv + "=" + strings.Join([]string{real, fakeD3D12VAPass, fakeD3D12VAPass}, "\n")}, args...)
			if (err != nil) != (tc.refusal != "") || !strings.Contains(log, tc.refusal) {
				t.Fatalf("want it refused: %t, with %q, got %v and\n%s", tc.refusal != "", tc.refusal, err, log)
			}
			if left, _ := os.ReadDir(work); tc.refusal != "" && len(left) != 0 {
				t.Errorf("the refused run left %v", left)
			}
		})
	}
}
