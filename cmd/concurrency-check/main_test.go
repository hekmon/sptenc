package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/ffmpeg"
)

// fakeProgramsEnv makes the test binary, started by TestD3D12VABFrames, the program itself where it is given
// -encoder, and a stand-in for ffmpeg and ffprobe otherwise (fakeProgram). Its value is what an encode of
// hevc_d3d12va with B-frames prints before it fails, or "pass", then, on a second line, the file the command
// lines of the encodes are added to.
const fakeProgramsEnv = "CONCURRENCY_CHECK_TEST_PROGRAMS"

func TestMain(m *testing.M) {
	spec := os.Getenv(fakeProgramsEnv)
	switch {
	case spec == "":
		os.Exit(m.Run())
	case slices.Contains(os.Args[1:], "-encoder"):
		main()
	default:
		os.Exit(fakeProgram(spec, os.Args[1:]))
	}
}

// fakeProgram answers as ffmpeg and ffprobe do to what the program asks, on a machine with one GPU, whose
// encodes all give the same file, for an input of 1920x1080 its container crops to 1920x800.
func fakeProgram(spec string, args []string) int {
	does, log, _ := strings.Cut(spec, "\n")
	switch {
	case slices.Contains(args, "-print_format"):
		fmt.Println(`{"streams": [{"index": 0, "codec_type": "video", "codec_name": "ffv1", "pix_fmt": "yuv420p10le", "width": 1920, "height": 1080, "side_data_list": [{"side_data_type": "Frame Cropping", "crop_top": 140, "crop_bottom": 140, "crop_left": 0, "crop_right": 0}]}], "format": {"duration": "1", "size": "1", "bit_rate": "1"}}`)
	case slices.Contains(args, "packet=flags"):
		fmt.Println("K__\n___")
	case slices.Contains(args, "md5"):
		fmt.Println("MD5=3e4d0500167d")
	case slices.Contains(args, "null"):
		if slices.Contains(args, "d3d12va=d12:0") {
			fmt.Fprintln(os.Stderr, "[D3D12VA @ 000001] Using device 10de:2b85 (Stand-in).")
		}
	case slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "color=black:") }) && !slices.Contains(args, "color=black:size=1920x800:rate=24"):
		fmt.Fprintln(os.Stderr, "the pictures of the probe are not of the size the input is decoded to")
		return 2
	case slices.Contains(args, string(ffmpeg.HEVCEncoderD3D12VA)):
		file, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = fmt.Fprintln(file, strings.Join(args, " "))
			err = errors.Join(err, file.Close())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if does != "pass" && args[slices.Index(args, "-bf")+1] != "0" {
			fmt.Fprintln(os.Stderr, does)
			return 171
		}
		if err = os.WriteFile(args[len(args)-1], []byte("video"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	return 0
}

// TestD3D12VABFrames runs the whole check on hevc_d3d12va, on every machine: its encodes, alone and two at a time,
// have the B-frames the GPU was found to take, as those of sptenc, and one line says when they have none. An index without a GPU is refused before any encode.
func TestD3D12VABFrames(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, does, index string
		bFrames           []string // of the probe, then of the encodes of the check: one alone and two at once
		status            int
		says              string
	}{
		{"pass", "pass", "0", []string{"2", "2", "2", "2"}, 0, "as sptenc assumes of hevc_d3d12va"},
		{"fail", "[hevc_d3d12va @ 000001] Encode failed: Unknown error occurred.", "0", []string{"2", "0", "2", "0", "0", "0"}, 0,
			"hevc_d3d12va failed twice with B-frames on this GPU (Encode failed: Unknown error occurred) and passed without: encoding without them, as sptenc does."},
		{"no such GPU", "pass", "9", nil, 1, "-d3d12va-gpu-index 9: Windows has no GPU of index 9, and ffmpeg would use another one: give one of 0 (Stand-in)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, log := t.TempDir(), filepath.Join(t.TempDir(), "encodes.log")
			cmd := childprocess.CommandContext(t.Context(), self, "-encoder", "hevc_d3d12va", "-d3d12va-gpu-index", tc.index, "-runs", "1",
				"-ffmpeg-path", self, "-ffprobe-path", self)
			cmd.Env = append(os.Environ(), fakeProgramsEnv+"="+tc.does+"\n"+log, "TMPDIR="+work, "TMP="+work, "TEMP="+work)
			output, err := cmd.CombinedOutput()
			if status := cmd.ProcessState.ExitCode(); status != tc.status || !strings.Contains(string(output), tc.says) {
				t.Fatalf("want the status %d and %q, got %v and\n%s", tc.status, tc.says, err, output)
			}
			encodes, _ := os.ReadFile(log)
			var bFrames []string
			for line := range strings.Lines(string(encodes)) {
				args := strings.Fields(line)
				bFrames = append(bFrames, args[slices.Index(args, "-bf")+1])
			}
			if !slices.Equal(bFrames, tc.bFrames) {
				t.Errorf("want encodes with -bf %v, got\n%s", tc.bFrames, encodes)
			}
		})
	}
}

// TestVerdict checks the verdict of every case against what sptenc assumes of the encoder.
func TestVerdict(t *testing.T) {
	lone := encodeResult{size: 994014, pictures: "3e4d0500167d", frames: 270, keyframes: 2}
	extra := encodeResult{size: 1087591, pictures: "157d6f224a48", frames: 270, keyframes: 3}
	for _, tc := range []struct {
		name        string
		encoder     ffmpeg.Encoder
		alone       []encodeResult
		together    []encodeResult
		contradicts bool
		says        string
	}{
		{"VideoToolbox disturbed, as assumed", ffmpeg.HEVCEncoderVideoToolbox,
			[]encodeResult{lone, lone}, []encodeResult{lone, extra}, false, "1 of the 2 encodes"},
		{"VideoToolbox not disturbed", ffmpeg.HEVCEncoderVideoToolbox,
			[]encodeResult{lone, lone}, []encodeResult{lone, lone}, true, "does not need"},
		{"NVENC not disturbed, as assumed", ffmpeg.HEVCEncoderNVEnc,
			[]encodeResult{lone, lone}, []encodeResult{lone, lone}, false, "no encode depends on -C"},
		{"NVENC disturbed", ffmpeg.HEVCEncoderNVEnc,
			[]encodeResult{lone, lone}, []encodeResult{extra, lone}, true, "does not expect"},
		{"lone encodes differing", ffmpeg.HEVCEncoderLibx265,
			[]encodeResult{lone, extra}, []encodeResult{lone, lone}, true, "not all the same"},
	} {
		summary, contradicts := verdict(tc.encoder, tc.alone, tc.together)
		if contradicts != tc.contradicts || !strings.Contains(summary, tc.says) {
			t.Errorf("%s: got %t, %q", tc.name, contradicts, summary)
		}
	}
}
