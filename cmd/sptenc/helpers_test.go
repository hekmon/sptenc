package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/pipeline"

	"github.com/hekmon/liveterm/v2"
	"github.com/urfave/cli/v3"
)

// TestResolveCAMBIGate parses the CAMBI flags for real: whether a threshold was set is what turns
// the gate on with a model without CAMBI.
func TestResolveCAMBIGate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		modelCAMBI bool
		args       []string
		thresholds map[string]float64 // none: the gate is off
	}{
		{"default", true, nil, map[string]float64{"mean": 1}},
		{"both off", true, []string{"--cambi-mean", "-1"}, nil},
		{"worst frame alone", true, []string{"--cambi-mean", "-1", "--cambi-max", "2"}, map[string]float64{"max": 2}},
		{"no added banding at all", true, []string{"--cambi-mean", "0"}, map[string]float64{"mean": 0}},
		{"both", true, []string{"--cambi-max", "3"}, map[string]float64{"mean": 1, "max": 3}},
		// a model without CAMBI: off unless a threshold is set, then the gate with its defaults
		{"no CAMBI, default", false, nil, nil},
		{"no CAMBI, mean set to its default", false, []string{"--cambi-mean", "1"}, map[string]float64{"mean": 1}},
		{"no CAMBI, worst frame set", false, []string{"--cambi-max", "2"}, map[string]float64{"mean": 1, "max": 2}},
		{"no CAMBI, mean set off", false, []string{"--cambi-mean", "-1"}, nil},
		{"no CAMBI, worst frame alone", false, []string{"--cambi-mean", "-1", "--cambi-max", "0.5"}, map[string]float64{"max": 0.5}},
	} {
		var gate core.CAMBIChecker
		cmd := &cli.Command{
			Name:  "test",
			Flags: VMAFFlags(),
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				gate, err = resolveCAMBIGate(cmd, tc.modelCAMBI)
				return
			},
		}
		if err := cmd.Run(context.Background(), append([]string{"test"}, tc.args...)); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		if gate.Enabled() != (tc.thresholds != nil) {
			t.Errorf("%s: expected the gate on %t, got %t", tc.name, tc.thresholds != nil, gate.Enabled())
		}
		if tc.thresholds != nil && !maps.Equal(gate.Thresholds(), tc.thresholds) {
			t.Errorf("%s: expected thresholds %v, got %v", tc.name, tc.thresholds, gate.Thresholds())
		}
	}
	// what the gate refuses is refused on the command line
	for _, value := range []string{"-2", "-0.5", "NaN", "Inf"} {
		cmd := &cli.Command{Name: "test", Flags: VMAFFlags(), Writer: io.Discard, ErrWriter: io.Discard,
			Action: func(context.Context, *cli.Command) error { return nil }}
		if err := cmd.Run(context.Background(), []string{"test", "--cambi-max", value}); err == nil {
			t.Errorf("--cambi-max %s should be refused", value)
		}
	}
}

func TestDescribeCAMBIGate(t *testing.T) {
	for _, tc := range []struct {
		mean, max float64
		expected  string
	}{
		{1, core.CAMBIOffValue, "at most +1 on average over the frames of a segment"},
		{0.5, 2, "at most +0.5 on average over the frames of a segment, and +2 on its worst frame"},
		{core.CAMBIOffValue, 3, "at most +3 on the worst frame of a segment"},
		{core.CAMBIOffValue, core.CAMBIOffValue, "off"},
	} {
		gate, err := core.NewCAMBIChecker(tc.mean, tc.max)
		if err != nil {
			t.Fatal(err)
		}
		if got := describeCAMBIGate(gate); got != tc.expected {
			t.Errorf("mean %v max %v: expected %q, got %q", tc.mean, tc.max, tc.expected, got)
		}
	}
}

// TestSetupVMAF runs the real thing, the probes included (skipped without ffmpeg): the score each
// model and flag lead to, the gate, the cache marker, and what the run says.
func TestSetupVMAF(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	dir := t.TempDir()
	stream := &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 180}
	for _, tc := range []struct {
		name                              string
		model                             ffmpeg.VMAFModel
		gate                              bool
		args                              []string
		score                             ffmpeg.VMAFScore
		modelCAMBI, cambi, cachesOriginal bool
		says, saysNot                     []string
	}{
		{"v1", ffmpeg.VMAFModelFHD, true, nil, ffmpeg.VMAFScoreFidelity, true, true, false,
			[]string{"The VMAF thresholds gate fidelity", "gated too"}, []string{"original"}},
		{"v1, original score", ffmpeg.VMAFModelFHD, true, []string{"--vmaf-original"}, ffmpeg.VMAFScoreOriginal, true, true, true,
			[]string{"The VMAF thresholds gate the original score", "counts against every encode", "gated too"}, []string{"fidelity"}},
		{"v1, original score reported", ffmpeg.VMAFModelFHD, false, []string{"--vmaf-original"}, ffmpeg.VMAFScoreOriginal, true, false, true,
			[]string{"Scoring with the original score", "counts against the distorted video"}, []string{"fidelity", "gate", "every encode"}},
		{"v1, fidelity reported", ffmpeg.VMAFModelFHD, false, nil, ffmpeg.VMAFScoreFidelity, true, false, false,
			[]string{"Scoring fidelity"}, []string{"gate"}},
		// a model without CAMBI: nothing about banding, unless a threshold asks for the gate
		{"v0", ffmpeg.VMAFModelV0FHD, true, nil, ffmpeg.VMAFScoreFidelity, false, false, false,
			nil, []string{"CAMBI", "fidelity"}},
		{"v0, original score", ffmpeg.VMAFModelV0FHD, true, []string{"--vmaf-original"}, ffmpeg.VMAFScoreFidelity, false, false, false,
			[]string{"WARNING: --vmaf-original has no effect with vmaf_v0.6.1: this model has no CAMBI term, so the score sptenc gates on is already its original one"},
			[]string{"gated too"}},
		{"v0, original score reported", ffmpeg.VMAFModelV0FHD, false, []string{"--vmaf-original"}, ffmpeg.VMAFScoreFidelity, false, false, false,
			[]string{"so the score sptenc reports is already its original one"}, nil},
		{"v0, CAMBI threshold", ffmpeg.VMAFModelV0FHD, true, []string{"--cambi-max", "2"}, ffmpeg.VMAFScoreFidelity, false, true, false,
			[]string{"gated too, frame by frame how much higher the encode rates than its source on CAMBI's scale (0 = no banding, ~5 = slightly annoying): at most +1 on average over the frames of a segment, and +2 on its worst frame"},
			[]string{"fidelity"}},
	} {
		flags := []cli.Flag{vmafOriginalFlag("VMAF", false)}
		if tc.gate {
			flags = VMAFFlags()
		}
		flags = append(flags, &cli.StringFlag{Name: tmpDirFlagName, Value: dir})
		var (
			setup vmafSetup
			out   strings.Builder
		)
		cmd := &cli.Command{
			Name:  "test",
			Flags: flags,
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				setup, err = setupVMAF(ctx, cmd, &out, tc.model, stream, tc.gate, vmafPQ{})
				return
			},
		}
		if err := cmd.Run(context.Background(), append([]string{"test"}, tc.args...)); err != nil {
			if errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) {
				t.Skipf("the libvmaf of %s does not know %s: %s", ffmpeg.FFMPEGBinary, tc.model, err)
			}
			t.Fatalf("%s: %s", tc.name, err)
		}
		if setup.score != tc.score || setup.modelCAMBI != tc.modelCAMBI || setup.cambi.Enabled() != tc.cambi ||
			setup.cachesOriginalScore() != tc.cachesOriginal {
			t.Errorf("%s: expected score %s, CAMBI %t, gate %t, original cache %t, got %+v (original cache %t)",
				tc.name, tc.score, tc.modelCAMBI, tc.cambi, tc.cachesOriginal, setup, setup.cachesOriginalScore())
		}
		for _, says := range tc.says {
			if !strings.Contains(out.String(), says) {
				t.Errorf("%s: expected %q in:\n%s", tc.name, says, out.String())
			}
		}
		for _, saysNot := range tc.saysNot {
			if strings.Contains(out.String(), saysNot) {
				t.Errorf("%s: unexpected %q in:\n%s", tc.name, saysNot, out.String())
			}
		}
	}
}

// TestPicturesCAMBIWindowRefused runs encode and vmaf for real on a source of 1920x200 whose
// container crops it to 1920x160, pictures CAMBI's window does not fit (see ffmpeg.VMAFProbeConfig),
// where those of 1920x200 would do: both stop at the check of the picture
// size, with a fatal error naming the size, encode before its master is written (no master nor
// segment in its temporary directory) and vmaf before any VMAF pass (the error the check's, not the
// pass's, the distorted file not counted, no report). Neither leaves that temporary directory
// behind: both stop before anything is written in it, so each removes it for being empty, under
// --debug as well, and says nothing of it. The error of the check wraps the probe's, starts with
// it, and says what a run computing no CAMBI is. It goes by the size the pictures are decoded to,
// cropped or turned.
//
// What a run writes is looked for by a pattern going through its temporary directory, not in that
// directory by its name, so that the check holds whether the directory is there or not.
func TestPicturesCAMBIWindowRefused(t *testing.T) {
	encodeTools(t)
	work := t.TempDir()
	clip := testDeclaring(t, testSegmentDeclaring(t, t.Context(), work, "whole.mkv", "testsrc2=size=1920x200:rate=24",
		"-frames:v", "24", "-pix_fmt", "yuv420p", "-c:v", "ffv1"), "wide.mkv", [4]int{0, 0, 20, 20})
	// what the picture size check adds to the probe's refusal of a score pass
	const checkHint = "A run computing no CAMBI is not refused"
	// what a command left in the temporary directory it was given: the payload it may not have
	// written, globbed through that directory rather than through the directory itself, so the
	// check holds whether the directory is still there or not, and the directory itself, which
	// must be gone, with nothing saying it was left for inspection and sending the user to look
	// at nothing. A directory still there, one holding the payload, or that line is a failure,
	// not a check that falls silent. What these three prove is that nothing is there now and that
	// nothing was written under it; that the command removes the directory only when it is empty,
	// before the branch that keeps it, is read in the code and not visible from outside it: a
	// command writing a payload and then removing the directory whatever it holds would pass
	leftNothing := func(command, base, payload, log string) {
		t.Helper()
		if written, err := filepath.Glob(filepath.Join(base, "sptenc-*", payload)); err != nil || len(written) != 0 {
			t.Errorf("%s wrote %v (%v) before refusing the source\n%s", command, written, err, log)
		}
		if dirs, err := filepath.Glob(filepath.Join(base, "sptenc-*")); err != nil || len(dirs) != 0 {
			t.Errorf("%s: want its empty temporary directory removed, got %v (%v)\n%s", command, dirs, err, log)
		}
		if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
			t.Errorf("%s: nothing was written, want no %q in:\n%s", command, left, log)
		}
	}
	// encode
	encodeTmp := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "--"+debugFlagName, "encode",
		"--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+statsCacheDirFlagName, filepath.Join(work, "cache"),
		"--"+cacheProfileFlagName, "test", "--"+tmpDirFlagName, encodeTmp, clip, output)
	if err == nil || !strings.Contains(log, "at 1920x160") || !strings.Contains(log, ffmpeg.ErrVMAFCAMBIWindow.Error()) {
		t.Errorf("encode: want a failure naming 1920x160 and CAMBI's window, got %v\n%s", err, log)
	}
	leftNothing("encode", encodeTmp, "*.mkv", log)
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("encode wrote its output (%v)", err)
	}
	if !strings.Contains(log, checkHint) {
		t.Errorf("encode: want the error of the picture size check (%q), got\n%s", checkHint, log)
	}
	// vmaf, the source as both files: refused by the check, not by its VMAF pass (which refuses
	// such pictures too, with an error of its own), the distorted file not even counted
	vmafTmp := t.TempDir()
	log, err = runSptenc(t, nil, "--"+debugFlagName, "vmaf", "--"+tmpDirFlagName, vmafTmp, clip, clip)
	if err == nil || !strings.Contains(log, "at 1920x160") || !strings.Contains(log, ffmpeg.ErrVMAFCAMBIWindow.Error()) {
		t.Errorf("vmaf: want a failure naming 1920x160 and CAMBI's window, got %v\n%s", err, log)
	}
	if !strings.Contains(log, checkHint) {
		t.Errorf("vmaf: want the error of the picture size check (%q), got\n%s", checkHint, log)
	}
	for _, later := range []string{"Counting the frames of the distorted file", "Computing VMAF...", "failed to compute VMAF"} {
		if strings.Contains(log, later) {
			t.Errorf("vmaf: %q printed, the check should have stopped it before\n%s", later, log)
		}
	}
	leftNothing("vmaf", vmafTmp, "*.json", log)
	// the error of the check, as the commands get it: the refusal of the score pass of a model
	// feeding on CAMBI, and of the banding pass of a v0 model with the CAMBI gate on, each starting
	// with the window's refusal, which is sptenc's and not libvmaf's
	gate, err := core.NewCAMBIChecker(1, core.CAMBIOffValue)
	if err != nil {
		t.Fatal(err)
	}
	wide := ffmpeg.FFProbeBinaryStream{Width: 1920, Height: 160}
	turned := ffmpeg.FFProbeBinaryStream{Width: 160, Height: 1920, SideDataList: []ffmpeg.FFProbeBinaryDataType{{
		SideDataType: ffmpeg.SideDataDisplayMatrix, DisplayMatrix: ffmpeg.FFProbeDisplayMatrix{0, 65536, 0, -65536, 0, 0, 0, 0, 1 << 30}}}}
	model := vmafSetup{model: ffmpeg.VMAFModelFHD, modelCAMBI: true, score: ffmpeg.VMAFScoreFidelity}
	banding := vmafSetup{model: ffmpeg.VMAFModelV0FHD, score: ffmpeg.VMAFScoreFidelity, cambi: gate, reportBanding: true}
	for _, tc := range []struct {
		setup  vmafSetup
		stream ffmpeg.FFProbeBinaryStream
		hint   string
	}{
		{model, wide, "--" + vmafModelFlagName},
		{model, turned, "--" + vmafModelFlagName},
		{banding, wide, "--" + cambiMeanFlagName + " -1"},
		{banding, turned, "--" + cambiMeanFlagName + " -1"},
	} {
		var checkErr error
		cmd := &cli.Command{
			Name:  "test",
			Flags: []cli.Flag{&cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}},
			Action: func(ctx context.Context, cmd *cli.Command) error {
				checkErr = checkVMAFPictures(ctx, cmd, tc.setup, &tc.stream)
				return nil
			},
		}
		if err := cmd.Run(t.Context(), []string{"test"}); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(checkErr, ffmpeg.ErrVMAFCAMBIWindow) || !strings.HasPrefix(fmt.Sprint(checkErr), ffmpeg.ErrVMAFCAMBIWindow.Error()) ||
			!strings.Contains(fmt.Sprint(checkErr), "1920x160") || !strings.Contains(fmt.Sprint(checkErr), tc.hint) {
			t.Errorf("checkVMAFPictures with %s: want an error starting with ErrVMAFCAMBIWindow, naming 1920x160 and %s, got %v",
				tc.setup.model, tc.hint, checkErr)
		}
	}
}

// testClipTransfer makes a clip of 12 frames of 320x192, FFV1 10-bit 4:2:0 in Matroska, declaring
// BT.2020's primaries and matrix, the limited range and the transfer given, as ffprobe names it, and
// checks that the file declares that transfer: the setparams filter, not -color_trc, is what makes
// ffmpeg write it, and a codec can drop it.
func testClipTransfer(t *testing.T, ctx context.Context, dir, name, transfer string) string {
	t.Helper()
	path := testSegmentDeclaring(t, ctx, dir, name,
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc="+transfer+":colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	if video := stats.VideoTrack(); video == nil || video.ColorTransfer != transfer {
		t.Fatalf("%s does not declare the %s transfer: %+v", name, transfer, video)
	}
	return path
}

// TestEncodeDeclaresTheSourceColors runs encode for real (libx265, the network replaced by
// brightnessScorer, scratch cache and temporary directories) on a file declaring SMPTE 170M's
// primaries, transfer and matrix: its encodes keep them, so the output declares the source's, as it
// did when the remux wrote the source's over whatever the encodes declared, and nothing warns of its
// colors.
func TestEncodeDeclaresTheSourceColors(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	work := t.TempDir()
	source := testSegmentDeclaring(t, ctx, t.TempDir(), "source.mkv",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=smpte170m:color_trc=smpte170m:colorspace=smpte170m:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	output := filepath.Join(work, "output.mkv")
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, source, output)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, path := range []string{source, output} {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatalf("failed to probe %s: %s", path, err)
		}
		video := stats.VideoTrack()
		if video == nil {
			t.Fatalf("%s holds no video stream", path)
		}
		if got, want := [3]string{video.ColorPrimaries, video.ColorTransfer, video.ColorSpace},
			[3]string{"smpte170m", "smpte170m", "smpte170m"}; got != want {
			t.Errorf("%s: want primaries, transfer and matrix %v, got %v", filepath.Base(path), want, got)
		}
	}
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "WARNING: output color") || strings.HasPrefix(line, "WARNING: could not probe the encoded video") {
			t.Errorf("want no warning of the output's colors, got %q", line)
		}
	}
}

// TestEncodeEndCheckReference runs encode for real (libx265, scratch cache and temporary
// directories) on HEVC pictures whose stream declares other colours than their container, as a file
// and as a pre-split directory of one segment. The encodes, and so the output, declare those of the
// stream, as an encoder writing others than its source's would: what the end check says of it holds
// what encode hands it. Of an SDR file it must say the transfer and the primaries, compared with the
// source's, and of an SDR directory nothing, its segments' pictures being the reference: an encode
// telling the check one is the other fails here. Of a PQ source, a file or a directory, it must say
// the matrix and the primaries, compared with the source's: an encode not giving the check the
// source's PQ colours fails here, the matrix of a file and both of a directory unsaid. The PQ cases
// are skipped where ffmpeg can not run the HDR models (see hdrModels).
func TestEncodeEndCheckReference(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name              string
		pq                bool
		container, stream string // primaries, transfer and matrix, as setparams and hevc_metadata take them
		declares, frames  [3]string
		file, directory   []string
	}{
		{
			name:      "SDR",
			container: "color_primaries=bt709:color_trc=bt709:colorspace=bt709", declares: [3]string{"bt709", "bt709", "bt709"},
			stream: "colour_primaries=5:transfer_characteristics=5:matrix_coefficients=5", frames: [3]string{"bt470bg", "bt470bg", "bt470bg"},
			file: []string{
				"WARNING: output color_trc in its container and its bitstream (bt470bg) does not match the source (bt709)",
				"WARNING: output color_primaries in its container and its bitstream (bt470bg) does not match the source (bt709)",
			},
		},
		{
			name: "PQ", pq: true,
			container: "color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", declares: [3]string{"bt2020", "smpte2084", "bt2020nc"},
			stream: "colour_primaries=12:transfer_characteristics=16:matrix_coefficients=1", frames: [3]string{"smpte432", "smpte2084", "bt709"},
			file: []string{
				"WARNING: output colorspace in its container and its bitstream (bt709) does not match the source (bt2020nc)",
				"WARNING: output color_primaries in its container and its bitstream (smpte432) does not match the source (bt2020)",
			},
			directory: []string{
				"WARNING: output colorspace in its container and its bitstream (bt709) does not match the source (bt2020nc)",
				"WARNING: output color_primaries in its container and its bitstream (smpte432) does not match the source (bt2020)",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pq {
				needsHDRModels(t)
			}
			segments := t.TempDir()
			clip := testSegmentDeclaring(t, ctx, t.TempDir(), "clip.mkv",
				"testsrc2=size=320x192:rate=24:duration=0.5,setparams=range=tv:"+tc.container,
				"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error")
			source := filepath.Join(segments, "seg_01.mkv")
			if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", clip, "-c", "copy",
				"-bsf:v", "hevc_metadata="+tc.stream, source).CombinedOutput(); err != nil {
				t.Fatalf("failed to write the colours of the stream: %s\n%s", err, output)
			}
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: source})
			if err != nil {
				t.Fatal(err)
			}
			video := stats.VideoTrack()
			if video == nil || [3]string{video.ColorPrimaries, video.ColorTransfer, video.ColorSpace} != tc.declares {
				t.Fatalf("want the container declaring %v, got %+v", tc.declares, video)
			}
			frame, err := ffmpeg.FirstFrameSideData(ctx, ffmpeg.FirstFrameSideDataConfig{Path: source})
			if err != nil || [3]string{frame.ColorPrimaries, frame.ColorTransfer, frame.ColorSpace} != tc.frames {
				t.Fatalf("want the pictures declaring %v, got %+v (%v)", tc.frames, frame, err)
			}
			for _, run := range []struct {
				name  string
				input []string
				want  []string
			}{
				{"file", []string{source}, tc.file},
				{"directory", []string{"--" + originalFileFlagName, source, segments}, tc.directory},
			} {
				work := t.TempDir()
				args := append([]string{"encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
					"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
					"--" + tmpDirFlagName, work}, run.input...)
				log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, filepath.Join(work, "output.mkv"))...)
				if err != nil {
					t.Fatalf("%s: encode: %s\n%s", run.name, err, log)
				}
				var got []string
				for line := range strings.SplitSeq(log, "\n") {
					if strings.HasPrefix(line, "WARNING: output color") {
						got = append(got, line)
					}
				}
				if !slices.Equal(got, run.want) {
					t.Errorf("%s: want the end check saying %q, got %q\n%s", run.name, run.want, got, log)
				}
			}
		})
	}
}

// TestVerifyColorMetadata checks the output's transfer and primaries against what the remux is
// meant to declare (see ffmpeg.RemuxColorTransfer and ffmpeg.RemuxColorPrimaries), on files ffmpeg
// writes: the encoded video's when it declares them, the source's otherwise, each warning naming
// where the value it expected comes from. For a pre-split directory, an output declaring the
// encoded video's, which differ from the first segment's, is what the remux writes and is not
// warned about. For a file, whose source declares the colors of the pictures, an output declaring
// other values than the source's is warned about as well, an encoder having written them, and a
// line the first comparison printed is not printed twice. The outputs are FFV1, whose bitstream the
// check does not read: see TestVerifyColorMetadataBitstream for those it reads.
func TestVerifyColorMetadata(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, params string) string {
		source := "testsrc2=size=64x64:rate=24:duration=0.25"
		if params != "" {
			source += ",setparams=" + params
		}
		return testSegmentDeclaring(t, ctx, dir, name, source, "-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	}
	bt709 := clip("bt709.mkv", "color_primaries=bt709:color_trc=bt709")
	pq := clip("pq.mkv", "color_primaries=bt2020:color_trc=smpte2084")
	undeclared := clip("undeclared.mkv", "")
	// the first segment of a directory of BT.709 segments, or a BT.709 source
	source := &ffmpeg.FFProbeBinaryStream{CodecType: "video", PixFmt: "yuv420p10le", ColorPrimaries: "bt709", ColorTransfer: "bt709"}
	encodedOverSource := []string{
		"WARNING: output color_trc in its container (bt709) does not match the encoded video (smpte2084)",
		"WARNING: output color_primaries in its container (bt709) does not match the encoded video (bt2020)",
	}
	notTheSource := []string{
		"WARNING: output color_trc in its container (smpte2084) does not match the source (bt709)",
		"WARNING: output color_primaries in its container (bt2020) does not match the source (bt709)",
	}
	for _, tc := range []struct {
		name            string
		singleFile      bool
		output, encoded string
		warnings        []string
	}{
		{"directory, output declaring the source's, as the encoded video", false, bt709, bt709, nil},
		{"directory, output declaring the encoded video's", false, pq, pq, nil},
		{"directory, output declaring the source's over the encoded video's", false, bt709, pq, encodedOverSource},
		{"directory, encoded video declaring none", false, pq, undeclared, notTheSource},
		{"file, output declaring the source's, as the encoded video", true, bt709, bt709, nil},
		// an encoder writing other values than its input's, which the remux declares
		{"file, output declaring the encoded video's", true, pq, pq, notTheSource},
		{"file, output declaring the source's over the encoded video's", true, bt709, pq, encodedOverSource},
		// the first comparison expects the source's already: one line each, not two
		{"file, encoded video declaring none", true, pq, undeclared, notTheSource},
	} {
		var out bytes.Buffer
		previous := liveterm.Output
		liveterm.Output = &out
		err := verifyColorMetadata(ctx, tc.output, source, tc.encoded, tc.singleFile, ffmpeg.Colors{}, chromaExpectation{}, "", false)
		liveterm.Output = previous
		if err != nil {
			t.Errorf("%s: want no error, the output being written, got %s", tc.name, err)
		}
		var got []string
		for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
			if line != "" {
				got = append(got, line)
			}
		}
		if !slices.Equal(got, tc.warnings) {
			t.Errorf("%s: want the warnings %q, got %q", tc.name, tc.warnings, got)
		}
	}
}

// TestHDRStaticMetadataWarnings holds the comparisons of the mastering display and the light level
// an output declares in one place with the source's, on literal side data: none when they agree,
// the same values in the SEI's form (34000/50000) and in ffmpeg's (17/25) included, and a light
// level of 0 and 0 against none either way; one warning per kind that differs, naming the place and
// both values, a field of either kind, a place declaring none, and an entry of no value or a light
// level of zeros said as such; and the source's values taken kind by kind, its mastering display
// from its first frame and its light level from its stream (see ffmpeg.FrameThenStream), each
// compared on its own.
func TestHDRStaticMetadataWarnings(t *testing.T) {
	data := func(sideData ...string) ffmpeg.HDRSideData {
		t.Helper()
		frame := hdrTestFrame(t, fmt.Sprintf(`{"stream_index": 0, "key_frame": 1, "side_data_list": [%s]}`, strings.Join(sideData, ", ")))
		read, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
		if err != nil {
			t.Fatalf("read %v: %s", sideData, err)
		}
		return read
	}
	const (
		masteringSEI     = `{"side_data_type": "Mastering display metadata", "red_x": "34000/50000", "red_y": "16000/50000", "green_x": "13250/50000", "green_y": "34500/50000", "blue_x": "7500/50000", "blue_y": "3000/50000", "white_point_x": "15635/50000", "white_point_y": "16450/50000", "min_luminance": "50/10000", "max_luminance": "10000000/10000"}`
		masteringRedX    = `{"side_data_type": "Mastering display metadata", "red_x": "34050/50000", "red_y": "16000/50000", "green_x": "13250/50000", "green_y": "34500/50000", "blue_x": "7500/50000", "blue_y": "3000/50000", "white_point_x": "15635/50000", "white_point_y": "16450/50000", "min_luminance": "50/10000", "max_luminance": "10000000/10000"}`
		masteringNoValue = `{"side_data_type": "Mastering display metadata"}`
		lightLevelOther  = `{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 401}`
		display          = "R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"
		light            = "MaxCLL 1000, MaxFALL 400 cd/m²"
	)
	hdr10 := data(hdrTestMastering, hdrTestLightLevel)
	kindByKind := ffmpeg.FrameThenStream(data(hdrTestMastering), data(hdrTestLightLevel))
	for _, tc := range []struct {
		name           string
		place          string
		source, output ffmpeg.HDRSideData
		warnings       []string
	}{
		{"equal", "container", hdr10, data(hdrTestMastering, hdrTestLightLevel), nil},
		{"equal, the SEI's form", "bitstream", hdr10, data(masteringSEI, hdrTestLightLevel), nil},
		{"neither declares any", "bitstream", data(), data(), nil},
		{"0/0 against none", "container", data(hdrTestLightLevel0), data(), nil},
		{"none against 0/0", "bitstream", data(), data(hdrTestLightLevel0), nil},
		{"one field of the mastering display different", "container", hdr10, data(masteringRedX, hdrTestLightLevel), []string{
			"WARNING: output mastering display in its container (R(0.681,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)) does not match the source (" + display + ")"}},
		{"one field of the light level different", "bitstream", hdr10, data(hdrTestMastering, lightLevelOther), []string{
			"WARNING: output content light level in its bitstream (MaxCLL 1000, MaxFALL 401 cd/m²) does not match the source (" + light + ")"}},
		{"bitstream none", "bitstream", hdr10, data(), []string{
			"WARNING: output mastering display in its bitstream (none) does not match the source (" + display + ")",
			"WARNING: output content light level in its bitstream (none) does not match the source (" + light + ")"}},
		{"zeros", "bitstream", hdr10, data(masteringNoValue, hdrTestLightLevel0), []string{
			"WARNING: output mastering display in its bitstream (no value: zeros or values out of range) does not match the source (" + display + ")",
			"WARNING: output content light level in its bitstream (MaxCLL 0, MaxFALL 0 cd/m²) does not match the source (" + light + ")"}},
		{"the source declaring none", "container", data(), hdr10, []string{
			"WARNING: output mastering display in its container (" + display + ") does not match the source (none)",
			"WARNING: output content light level in its container (" + light + ") does not match the source (none)"}},
		{"kind by kind, equal", "container", kindByKind, hdr10, nil},
		{"kind by kind, the light level missing", "container", kindByKind, data(hdrTestMastering), []string{
			"WARNING: output content light level in its container (none) does not match the source (" + light + ")"}},
		{"kind by kind, the mastering display missing", "bitstream", kindByKind, data(hdrTestLightLevel), []string{
			"WARNING: output mastering display in its bitstream (none) does not match the source (" + display + ")"}},
	} {
		if got := hdrStaticMetadataWarnings(tc.place, tc.source, tc.output, "the source"); !slices.Equal(got, tc.warnings) {
			t.Errorf("%s: want the warnings %q, got %q", tc.name, tc.warnings, got)
		}
	}
	// a light level measured on the source is named so, the mastering display still the source's
	if got, want := hdrStaticMetadataWarnings("container", hdr10, data(), "the value measured on the source"), []string{
		"WARNING: output mastering display in its container (none) does not match the source (" + display + ")",
		"WARNING: output content light level in its container (none) does not match the value measured on the source (" + light + ")"}; !slices.Equal(got, want) {
		t.Errorf("measured: want the warnings %q, got %q", want, got)
	}
}

// TestColorsWarnings holds the comparison of the four colour properties an output declares, in its
// container and in its bitstream, with the values expected: none when they agree, BT.601's two labels
// of one matrix and the labels of BT.709's curve included, in either place; one warning per property
// that differs, naming the container, the bitstream or both, and the values read, a place declaring
// none included; none for a property nothing is expected of; the container alone when the bitstream
// was not read.
func TestColorsWarnings(t *testing.T) {
	expect := func(colors ffmpeg.Colors, origin string) (expected outputColorExpectations) {
		one := func(value string) []colorExpectation {
			if value == "" {
				return nil
			}
			return []colorExpectation{{value, origin}}
		}
		return outputColorExpectations{one(colors.Range), one(colors.Matrix), one(colors.Transfer), one(colors.Primaries)}
	}
	pal := ffmpeg.Colors{Range: "tv", Matrix: "bt470bg", Primaries: "bt470bg", Transfer: "bt470bg"}
	hdr10 := ffmpeg.Colors{Range: "tv", Matrix: "bt2020nc", Primaries: "bt2020", Transfer: "smpte2084"}
	both := expect(ffmpeg.Colors{Transfer: "smpte2084"}, "encoded video")
	both.transfer = append(both.transfer, colorExpectation{"bt709", "source"})
	for _, tc := range []struct {
		name      string
		expected  outputColorExpectations
		container ffmpeg.Colors
		bitstream *ffmpeg.Colors
		warnings  []string
	}{
		{"equal", expect(hdr10, "source"), hdr10, &hdr10, nil},
		{"BT.601's two labels", expect(pal, "source"), pal,
			&ffmpeg.Colors{Range: "tv", Matrix: "smpte170m", Primaries: "bt470bg", Transfer: "bt470bg"}, nil},
		{"BT.709's curve under other labels", expect(ffmpeg.Colors{Transfer: "bt2020-10"}, "source"),
			ffmpeg.Colors{Transfer: "smpte170m"}, &ffmpeg.Colors{Transfer: "bt709"}, nil},
		{"the bitstream declaring none", expect(hdr10, "source"), hdr10, &ffmpeg.Colors{}, []string{
			"WARNING: output color_range in its bitstream (none) does not match the source (tv)",
			"WARNING: output colorspace in its bitstream (none) does not match the source (bt2020nc)",
			"WARNING: output color_trc in its bitstream (none) does not match the source (smpte2084)",
			"WARNING: output color_primaries in its bitstream (none) does not match the source (bt2020)"}},
		{"the container alone", expect(pal, "encoded video"),
			ffmpeg.Colors{Range: "tv", Matrix: "bt709", Primaries: "bt470bg", Transfer: ""}, &pal, []string{
				"WARNING: output colorspace in its container (bt709) does not match the encoded video (bt470bg)",
				"WARNING: output color_trc in its container (none) does not match the encoded video (bt470bg)"}},
		{"both places, the same value", expect(pal, "source"),
			ffmpeg.Colors{Range: "pc", Matrix: "bt470bg", Primaries: "bt470bg", Transfer: "bt470bg"},
			&ffmpeg.Colors{Range: "pc", Matrix: "bt470bg", Primaries: "bt470bg", Transfer: "bt470bg"}, []string{
				"WARNING: output color_range in its container and its bitstream (pc) does not match the source (tv)"}},
		{"both places, two values", expect(pal, "source"),
			ffmpeg.Colors{Range: "tv", Matrix: "bt470bg", Primaries: "bt709", Transfer: "bt470bg"},
			&ffmpeg.Colors{Range: "tv", Matrix: "bt470bg", Transfer: "bt470bg"}, []string{
				"WARNING: output color_primaries in its container (bt709) and in its bitstream (none) does not match the source (bt470bg)"}},
		{"nothing expected", outputColorExpectations{}, pal, &hdr10, nil},
		{"the bitstream not read", expect(pal, "source"), pal, nil, nil},
		{"two values expected, the second missed", both, ffmpeg.Colors{Transfer: "smpte2084"}, &ffmpeg.Colors{Transfer: "smpte2084"}, []string{
			"WARNING: output color_trc in its container and its bitstream (smpte2084) does not match the source (bt709)"}},
		{"two values expected, both missed, one line", both, ffmpeg.Colors{Transfer: "linear"}, &ffmpeg.Colors{Transfer: "linear"}, []string{
			"WARNING: output color_trc in its container and its bitstream (linear) does not match the encoded video (smpte2084)"}},
	} {
		if got := colorsWarnings(tc.expected, tc.container, tc.bitstream); !slices.Equal(got, tc.warnings) {
			t.Errorf("%s: want the warnings %q, got %q", tc.name, tc.warnings, got)
		}
	}
}

// verifyColorMetadataLines runs verifyColorMetadata, its first packet copied in a directory of its
// own, which it must leave empty, and returns the lines it printed and its error.
func verifyColorMetadataLines(t *testing.T, ctx context.Context, output string, source *ffmpeg.FFProbeBinaryStream, encoded string,
	singleFile bool, pq ffmpeg.Colors) (lines []string, err error) {
	t.Helper()
	var out bytes.Buffer
	previous := liveterm.Output
	liveterm.Output = &out
	defer func() { liveterm.Output = previous }()
	tempDir := t.TempDir()
	err = verifyColorMetadata(ctx, output, source, encoded, singleFile, pq, chromaExpectation{}, tempDir, false)
	if left, readErr := os.ReadDir(tempDir); readErr != nil || len(left) != 0 {
		t.Errorf("want the directory of the first packet left empty, got %d files (%v)", len(left), readErr)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return
}

// TestVerifyColorMetadataBitstream runs the end check of the colours on outputs whose bitstream says
// otherwise than their container, as an encoder dropping colours leaves them: libx265 encodes whose
// headers are rewritten by a stream copy, which keeps the colours of the track, for an SDR source
// (bt470m and fcc) and for a PQ one, each as the encode of a file and of a pre-split directory. A
// property the bitstream loses or changes is warned of, once; another name of the same matrix or
// curve is not, nor is a property the source and the encoded video do not declare. An encoder writing
// other primaries in both places is warned of for a file and for a PQ directory, whose reference is
// the source, and not for an SDR directory, whose reference is the encoded video. Skipped without
// ffmpeg, ffprobe or libx265.
func TestVerifyColorMetadataBitstream(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	encode := func(name, params string) string {
		return testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=64x64:rate=24:duration=0.25,"+params,
			"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error")
	}
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	rewritten := func(name, encode, options string) string {
		path := filepath.Join(dir, name)
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", encode,
			"-c", "copy", "-bsf:v", "hevc_metadata="+options, path).CombinedOutput(); err != nil {
			t.Fatalf("failed to write %s: %s\n%s", path, err, output)
		}
		return path
	}
	stream := func(path string) *ffmpeg.FFProbeBinaryStream {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		return stats.VideoTrackSkippingCovers()
	}
	const unspecified = "colour_primaries=2:transfer_characteristics=2:matrix_coefficients=2"
	fcc := encode("fcc.mkv", "setparams=range=tv:color_primaries=bt470m:color_trc=bt470m:colorspace=fcc")
	fccLost := rewritten("fcc_lost.mkv", fcc, unspecified)
	fccFull := rewritten("fcc_full.mkv", fcc, "video_full_range_flag=1")
	pal := encode("pal.mkv", "setparams=range=tv:color_primaries=smpte170m:color_trc=smpte170m:colorspace=bt470bg")
	palNames := rewritten("pal_names.mkv", pal, "transfer_characteristics=1:matrix_coefficients=6")
	film := encode("film.mkv", "setparams=range=tv:color_primaries=film:color_trc=bt470m:colorspace=fcc")
	undeclared := encode("undeclared.mkv", "setparams=range=tv:color_primaries=unknown:color_trc=unknown:colorspace=unknown")
	undeclaredWritten := rewritten("undeclared_written.mkv", undeclared, "colour_primaries=9:transfer_characteristics=13:matrix_coefficients=9")
	hdr10 := encode("hdr10.mkv", "setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc")
	hdr10Lost := rewritten("hdr10_lost.mkv", hdr10, unspecified)
	hdr10Full := rewritten("hdr10_full.mkv", hdr10, "video_full_range_flag=1")
	hdr10Other := encode("hdr10_other.mkv", "setparams=range=tv:color_primaries=smpte432:color_trc=smpte2084:colorspace=bt2020nc")
	pq := ffmpeg.Colors{Matrix: "bt2020nc", Primaries: "bt2020", Transfer: "smpte2084"}
	for _, tc := range []struct {
		name           string
		source, output string
		encoded        string
		pq             ffmpeg.Colors
		file, segments []string // the warnings for a file, and for a directory
	}{
		{"SDR, agreeing", fcc, fcc, fcc, ffmpeg.Colors{}, nil, nil},
		{"SDR, the bitstream declaring none", fcc, fccLost, fcc, ffmpeg.Colors{}, []string{
			"WARNING: output colorspace in its bitstream (none) does not match the source (fcc)",
			"WARNING: output color_trc in its bitstream (none) does not match the source (bt470m)",
			"WARNING: output color_primaries in its bitstream (none) does not match the source (bt470m)"}, []string{
			"WARNING: output colorspace in its bitstream (none) does not match the source (fcc)",
			"WARNING: output color_trc in its bitstream (none) does not match the source (bt470m)",
			"WARNING: output color_primaries in its bitstream (none) does not match the source (bt470m)"}},
		{"SDR, the range", fcc, fccFull, fcc, ffmpeg.Colors{},
			[]string{"WARNING: output color_range in its bitstream (pc) does not match the source (tv)"},
			[]string{"WARNING: output color_range in its bitstream (pc) does not match the source (tv)"}},
		{"SDR, other names of the same colours", pal, palNames, pal, ffmpeg.Colors{}, nil, nil},
		{"SDR, other primaries in both places", fcc, film, film, ffmpeg.Colors{},
			[]string{"WARNING: output color_primaries in its container and its bitstream (film) does not match the source (bt470m)"}, nil},
		{"SDR, nothing declared", undeclared, undeclaredWritten, undeclared, ffmpeg.Colors{}, nil, nil},
		{"PQ, agreeing", hdr10, hdr10, hdr10, pq, nil, nil},
		{"PQ, the bitstream declaring none", hdr10, hdr10Lost, hdr10, pq, []string{
			"WARNING: output colorspace in its bitstream (none) does not match the source (bt2020nc)",
			"WARNING: output color_trc in its bitstream (none) does not match the source (smpte2084)",
			"WARNING: output color_primaries in its bitstream (none) does not match the source (bt2020)"}, []string{
			"WARNING: output colorspace in its bitstream (none) does not match the source (bt2020nc)",
			"WARNING: output color_trc in its bitstream (none) does not match the source (smpte2084)",
			"WARNING: output color_primaries in its bitstream (none) does not match the source (bt2020)"}},
		{"PQ, the range", hdr10, hdr10Full, hdr10, pq,
			[]string{"WARNING: output color_range in its bitstream (pc) does not match the source (tv)"},
			[]string{"WARNING: output color_range in its bitstream (pc) does not match the source (tv)"}},
		{"PQ, other primaries in both places", hdr10, hdr10Other, hdr10Other, pq,
			[]string{"WARNING: output color_primaries in its container and its bitstream (smpte432) does not match the source (bt2020)"},
			[]string{"WARNING: output color_primaries in its container and its bitstream (smpte432) does not match the source (bt2020)"}},
	} {
		for singleFile, want := range map[bool][]string{true: tc.file, false: tc.segments} {
			got, err := verifyColorMetadataLines(t, ctx, tc.output, stream(tc.source), tc.encoded, singleFile, tc.pq)
			if err != nil {
				t.Errorf("%s, file %t: want no error, the output being written, got %s", tc.name, singleFile, err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, file %t: want the warnings %q, got %q", tc.name, singleFile, want, got)
			}
		}
	}
	// an output none of whose packets is flagged as a keyframe: its bitstream can not be read, which is
	// said of the colours and of the chroma location, and its container is compared all the same
	noKey := filepath.Join(dir, "nokey.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", fcc,
		"-c", "copy", "-bsf:v", "noise=drop=key", noKey).CombinedOutput(); err != nil {
		t.Fatalf("failed to write %s: %s\n%s", noKey, err, output)
	}
	got, err := verifyColorMetadataLines(t, ctx, noKey, stream(pal), pal, true, ffmpeg.Colors{})
	if err != nil {
		t.Errorf("no keyframe: want no error, the output being written, got %s", err)
	}
	if len(got) != 5 || !strings.HasPrefix(got[0], "WARNING: could not read the colours of the output's bitstream: ") ||
		!strings.HasPrefix(got[len(got)-1], "WARNING: could not read the chroma location the output's bitstream declares: ") ||
		!slices.Equal(got[1:len(got)-1], []string{
			"WARNING: output colorspace in its container (fcc) does not match the source (bt470bg)",
			"WARNING: output color_trc in its container (bt470m) does not match the source (smpte170m)",
			"WARNING: output color_primaries in its container (bt470m) does not match the source (smpte170m)"}) {
		t.Errorf("no keyframe: want the read failing said of the colours and of the chroma location, and the container compared, got %q", got)
	}
}

// TestVerifyHDRMetadata runs the end check of the HDR metadata of an output on a file made at test
// time, declaring the PQ triple in its bitstream and a mastering display and a light level in its
// Matroska container alone: a libx265 encode of a PQ clip given no HDR SEI, given both by
// mkvpropedit, as an encoder writing them in the container alone would. Against a source declaring
// the same values, it warns that the bitstream of its one keyframe declares none of either, one
// line each, and nothing of the container. For an SDR source it reads nothing and prints nothing,
// --debug given. Skipped without ffmpeg, ffprobe, libx265 or mkvpropedit.
func TestVerifyHDRMetadata(t *testing.T) {
	ctx := context.Background()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary, mkvtoolnix.MKVPropEdit} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	clip := filepath.Join(t.TempDir(), "container.mkv")
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
		"-c:v", "libx265", "-x265-params", "log-level=error", clip).CombinedOutput(); err != nil {
		t.Fatalf("failed to encode %s: %s\n%s", clip, err, output)
	}
	if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVPropEdit, clip, "--edit", "track:v1",
		"--set", "max-content-light=1000", "--set", "max-frame-light=400",
		"--set", "chromaticity-coordinates-red-x=0.68", "--set", "chromaticity-coordinates-red-y=0.32",
		"--set", "chromaticity-coordinates-green-x=0.265", "--set", "chromaticity-coordinates-green-y=0.69",
		"--set", "chromaticity-coordinates-blue-x=0.15", "--set", "chromaticity-coordinates-blue-y=0.06",
		"--set", "white-coordinates-x=0.3127", "--set", "white-coordinates-y=0.329",
		"--set", "max-luminance=1000", "--set", "min-luminance=0.005").CombinedOutput(); err != nil {
		t.Fatalf("mkvpropedit: %s\n%s", err, output)
	}
	frame := hdrTestFrame(t, fmt.Sprintf(`{"stream_index": 0, "key_frame": 1, "side_data_list": [%s, %s]}`, hdrTestMastering, hdrTestLightLevel))
	sideData, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
	if err != nil {
		t.Fatal(err)
	}
	run := func(hdr hdrSource, debug bool) (lines []string) {
		t.Helper()
		var out bytes.Buffer
		previous := liveterm.Output
		liveterm.Output = &out
		if err := verifyHDRMetadata(ctx, clip, hdr, debug); err != nil {
			t.Errorf("want no error, the output being written, got %s", err)
		}
		liveterm.Output = previous
		for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
		return
	}
	lines := run(hdrSource{pq: true, sideData: sideData}, false)
	if want := []string{
		"WARNING: output mastering display in its bitstream (none) does not match the source (R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)) on 1 of 1 keyframes, at 0s",
		"WARNING: output content light level in its bitstream (none) does not match the source (MaxCLL 1000, MaxFALL 400 cd/m²) on 1 of 1 keyframes, at 0s",
	}; !slices.Equal(lines, want) {
		t.Errorf("PQ: want the lines %q, got %q", want, lines)
	}
	if lines := run(hdrSource{}, true); len(lines) != 0 {
		t.Errorf("SDR: want nothing read nor printed, got %q", lines)
	}
}

// TestKeyframesStaticMetadataWarnings holds the comparisons of the mastering display and the light
// level the keyframes of an output declare in their bitstream with the source's, on literal
// keyframes: none when every keyframe agrees, a light level of 0 and 0 against none included; one
// line per kind and value read that differs, with how many keyframes hold it and the time of the
// first and the last, a keyframe declaring none, one of zeros and a time ffprobe gives none (N/A).
func TestKeyframesStaticMetadataWarnings(t *testing.T) {
	data := func(sideData ...string) ffmpeg.HDRSideData {
		t.Helper()
		frame := hdrTestFrame(t, fmt.Sprintf(`{"stream_index": 0, "key_frame": 1, "side_data_list": [%s]}`, strings.Join(sideData, ", ")))
		read, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
		if err != nil {
			t.Fatalf("read %v: %s", sideData, err)
		}
		return read
	}
	const (
		display = "R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)"
		light   = "MaxCLL 1000, MaxFALL 400 cd/m²"
	)
	hdr10 := data(hdrTestMastering, hdrTestLightLevel)
	keyframes := func(times []string, data ...ffmpeg.HDRSideData) (k []ffmpeg.KeyframeHDR) {
		for i := range data {
			k = append(k, ffmpeg.KeyframeHDR{Time: times[i], Data: data[i]})
		}
		return
	}
	times := []string{"0.000000", "0.500000", "1.000000", "62.500000"}
	for _, tc := range []struct {
		name      string
		source    ffmpeg.HDRSideData
		keyframes []ffmpeg.KeyframeHDR
		warnings  []string
	}{
		{"every keyframe agreeing", hdr10, keyframes(times, hdr10, hdr10, hdr10, hdr10), nil},
		{"0/0 against none", data(), keyframes(times, data(hdrTestLightLevel0), data()), nil},
		{"the middle keyframe declaring none", hdr10, keyframes(times, hdr10, data(), hdr10), []string{
			"WARNING: output mastering display in its bitstream (none) does not match the source (" + display + ") on 1 of 3 keyframes, at 500ms",
			"WARNING: output content light level in its bitstream (none) does not match the source (" + light + ") on 1 of 3 keyframes, at 500ms"}},
		{"none, then zeros, then none again", hdr10,
			keyframes(times, data(), data(`{"side_data_type": "Mastering display metadata"}`, hdrTestLightLevel0), hdr10, data()), []string{
				"WARNING: output mastering display in its bitstream (none) does not match the source (" + display + ") on 2 of 4 keyframes, from 0s to 1m2.5s",
				"WARNING: output mastering display in its bitstream (no value: zeros or values out of range) does not match the source (" + display + ") on 1 of 4 keyframes, at 500ms",
				"WARNING: output content light level in its bitstream (none) does not match the source (" + light + ") on 2 of 4 keyframes, from 0s to 1m2.5s",
				"WARNING: output content light level in its bitstream (MaxCLL 0, MaxFALL 0 cd/m²) does not match the source (" + light + ") on 1 of 4 keyframes, at 500ms"}},
		{"the light level alone missing, no time", hdr10, keyframes([]string{"N/A", "N/A"}, hdr10, data(hdrTestMastering)), []string{
			"WARNING: output content light level in its bitstream (none) does not match the source (" + light + ") on 1 of 2 keyframes, at N/A"}},
		{"the source declaring none", data(), keyframes(times, hdr10), []string{
			"WARNING: output mastering display in its bitstream (" + display + ") does not match the source (none) on 1 of 1 keyframes, at 0s",
			"WARNING: output content light level in its bitstream (" + light + ") does not match the source (none) on 1 of 1 keyframes, at 0s"}},
	} {
		if got := keyframesStaticMetadataWarnings(tc.source, tc.keyframes, "the source"); !slices.Equal(got, tc.warnings) {
			t.Errorf("%s: want the warnings %q, got %q", tc.name, tc.warnings, got)
		}
	}
	// a light level measured on the source is named so, the mastering display still the source's
	if got, want := keyframesStaticMetadataWarnings(hdr10, keyframes(times, data()), "the value measured on the source"), []string{
		"WARNING: output mastering display in its bitstream (none) does not match the source (" + display + ") on 1 of 1 keyframes, at 0s",
		"WARNING: output content light level in its bitstream (none) does not match the value measured on the source (" + light + ") on 1 of 1 keyframes, at 0s"}; !slices.Equal(got, want) {
		t.Errorf("measured: want the warnings %q, got %q", want, got)
	}
}

// TestVerifyHDRMetadataEveryKeyframe runs the end check of the HDR metadata on an output made at
// test time as encode makes one: three libx265 segments of 12 frames at 24 fps, each encoded from a
// PQ FFV1 clip declaring a mastering display and a light level in its container (testClipHDR10),
// concatenated by a stream copy, the second one stripped of its SEI messages
// (filter_units=remove_types=39), as an encoder losing them in some segments would leave it. Against
// the clip's values, it warns that one keyframe of three, at 0.5 s, declares neither in its
// bitstream, one line each, and nothing else: the container and the first keyframe hold them.
// Skipped without ffmpeg, ffprobe or libx265.
func TestVerifyHDRMetadataEveryKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testClipHDR10(t, ctx, dir, "source.mkv")
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %s\n%s", strings.Join(args, " "), err, output)
		}
	}
	var list strings.Builder
	for i, name := range []string{"seg_01.mkv", "seg_02.mkv", "seg_03.mkv"} {
		segment := filepath.Join(dir, name)
		run("-i", clip, "-c:v", "libx265", "-x265-params", "log-level=error", segment)
		if i == 1 {
			stripped := filepath.Join(dir, "stripped.mkv")
			run("-i", segment, "-c", "copy", "-bsf:v", "filter_units=remove_types=39", stripped)
			segment = stripped
		}
		fmt.Fprintf(&list, "file '%s'\n", segment)
	}
	listPath := filepath.Join(dir, "list.ffconcat")
	if err := os.WriteFile(listPath, []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output.mkv")
	run("-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", output)
	var out bytes.Buffer
	previous := liveterm.Output
	liveterm.Output = &out
	err := verifyHDRMetadata(ctx, output, hdrSource{pq: true, sideData: testFileHDRSideData(t, ctx, clip)}, false)
	liveterm.Output = previous
	if err != nil {
		t.Errorf("want no error, the output being written, got %s", err)
	}
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if want := []string{
		"WARNING: output mastering display in its bitstream (none) does not match the source (R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)) on 1 of 3 keyframes, at 500ms",
		"WARNING: output content light level in its bitstream (none) does not match the source (MaxCLL 1000, MaxFALL 400 cd/m²) on 1 of 3 keyframes, at 500ms",
	}; !slices.Equal(lines, want) {
		t.Errorf("want the lines %q, got %q", want, lines)
	}
}

// verifyHDRMetadataLines runs verifyHDRMetadata on output for a PQ source of sideData and the PQ
// triple, and returns the lines it printed and its error.
func verifyHDRMetadataLines(t *testing.T, ctx context.Context, output string, sideData ffmpeg.HDRSideData) (lines []string, err error) {
	t.Helper()
	var out bytes.Buffer
	previous := liveterm.Output
	liveterm.Output = &out
	defer func() { liveterm.Output = previous }()
	err = verifyHDRMetadata(ctx, output, hdrSource{pq: true, sideData: sideData}, false)
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return
}

// TestVerifyHDRMetadataReadFailures runs the end checks of the HDR metadata and of the colours of a
// PQ source on outputs whose bitstream can not be read: an FFV1 file (testClipHDR10), whose codec
// the reading of the keyframes and the copy of the first packet both refuse, and a libx265 encode
// none of whose packets is flagged as a keyframe (noise=drop=key on a stream copy), against the
// values of the FFV1 file and of the encode it was copied from. Each read that fails is a warning
// naming what could not be read and why, and the checks return no error, the output being written.
// Skipped without ffmpeg, ffprobe or libx265.
func TestVerifyHDRMetadataReadFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testClipHDR10(t, ctx, dir, "ffv1.mkv")
	source := hdrTestStream(t, "{"+hdrTestPQColors+"}")
	pq := ffmpeg.Colors{Matrix: "bt2020nc", Primaries: "bt2020", Transfer: "smpte2084"}
	check := func(name, output string, sideData ffmpeg.HDRSideData) (lines []string) {
		t.Helper()
		lines, err := verifyHDRMetadataLines(t, ctx, output, sideData)
		if err != nil {
			t.Errorf("%s: want no error, the output being written, got %s", name, err)
		}
		colors, err := verifyColorMetadataLines(t, ctx, output, source, output, true, pq)
		if err != nil {
			t.Errorf("%s: want no error of the colours, the output being written, got %s", name, err)
		}
		return append(lines, colors...)
	}
	lines := check("FFV1", clip, testFileHDRSideData(t, ctx, clip))
	if want := []string{
		`WARNING: could not read the HDR metadata of the output's keyframes: no reading of the keyframes of the codec "ffv1": HEVC and AV1 only`,
		`WARNING: could not read the colours of the output's bitstream: no raw elementary stream for the codec "ffv1": HEVC and AV1 only`,
		`WARNING: could not read the chroma location the output's bitstream declares: no raw elementary stream for the codec "ffv1": HEVC and AV1 only`,
	}; !slices.Equal(lines, want) {
		t.Errorf("FFV1: want the lines %q, got %q", want, lines)
	}
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	encode, noKey := filepath.Join(dir, "encode.mkv"), filepath.Join(dir, "nokey.mkv")
	for _, args := range [][]string{
		{"-i", clip, "-c:v", "libx265", "-x265-params", "log-level=error", encode},
		{"-i", encode, "-c", "copy", "-bsf:v", "noise=drop=key", noKey},
	} {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append([]string{"-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %s\n%s", strings.Join(args, " "), err, output)
		}
	}
	lines = check("no keyframe", noKey, testFileHDRSideData(t, ctx, encode))
	// the first packet copied is no keyframe either, which its decode reports
	if len(lines) != 3 || lines[0] != "WARNING: could not read the HDR metadata of the output's keyframes: no packet is flagged as one" ||
		!strings.HasPrefix(lines[1], "WARNING: could not read the colours of the output's bitstream: ") ||
		!strings.HasSuffix(lines[1], " gave no keyframe") {
		t.Errorf("no keyframe: want the warnings that no packet is flagged as one and that the bitstream's colours could not be read, got %q", lines)
	}
}

// TestVerifyHDRMetadataCancel cancels the end check of the HDR metadata while it reads the output
// (see cancelWhileHeld): while ffprobe probes it, and while ffmpeg copies its keyframes, a libx265
// encode of a PQ clip. Either way the check returns the cancellation, which encode returns for main
// to report as an interruption, and prints nothing, not the warning of a read that failed. Skipped
// without ffmpeg, ffprobe or libx265.
func TestVerifyHDRMetadataCancel(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testClipHDR10(t, ctx, dir, "source.mkv")
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	output := filepath.Join(dir, "output.mkv")
	if out, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip,
		"-c:v", "libx265", "-x265-params", "log-level=error", output).CombinedOutput(); err != nil {
		t.Fatalf("failed to encode %s: %s\n%s", output, err, out)
	}
	sideData := testFileHDRSideData(t, ctx, output)
	for name, binary := range map[string]*string{
		"the probe of the output":      &ffmpeg.FFProbeBinary,
		"the reading of its keyframes": &ffmpeg.FFMPEGBinary,
	} {
		t.Run(name, func(t *testing.T) {
			var (
				lines    []string
				checkErr error
			)
			cancelWhileHeld(t, binary, func(ctx context.Context) {
				lines, checkErr = verifyHDRMetadataLines(t, ctx, output, sideData)
			})
			if checkErr == nil {
				t.Error("want the cancellation, got no error")
			}
			if len(lines) != 0 {
				t.Errorf("want nothing printed, got %q", lines)
			}
		})
	}
}

// TestRemuxSaysTheOriginalColors runs the remux command for real onto an original declaring the
// limited range, BT.2020's matrix and primaries and PQ's transfer: given a new video declaring
// none of the four, the output declares the original's and the command says so, one line each;
// given a new video declaring BT.709's and the limited range, the output declares those and
// nothing is said.
func TestRemuxSaysTheOriginalColors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, source string) string {
		return testSegmentDeclaring(t, ctx, dir, name, source, "-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	}
	original := clip("original.mkv", "testsrc2=size=64x64:rate=24:duration=0.25,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv")
	// mpeg4 in MP4 declares no range, where FFV1 always declares one
	undeclared := testSegmentDeclaring(t, ctx, dir, "undeclared.mp4", "testsrc2=size=64x64:rate=24:duration=0.25",
		"-pix_fmt", "yuv420p", "-c:v", "mpeg4")
	for _, tc := range []struct {
		name, newVideo string
		want           [2]string // primaries, transfer
		lines          []string
	}{
		{"a new video declaring its own",
			clip("bt709.mkv", "testsrc2=size=64x64:rate=24:duration=0.25,setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv"),
			[2]string{"bt709", "bt709"}, nil},
		{"a new video declaring none", undeclared,
			[2]string{"bt2020", "smpte2084"}, []string{
				"WARNING: output color_range (tv) is the original file's: the new video declares none",
				"WARNING: output colorspace (bt2020nc) is the original file's: the new video declares none",
				"WARNING: output color_trc (smpte2084) is the original file's: the new video declares none",
				"WARNING: output color_primaries (bt2020) is the original file's: the new video declares none",
			}},
	} {
		output := filepath.Join(t.TempDir(), "output.mkv")
		log, err := runSptenc(t, nil, "remux", original, tc.newVideo, output)
		if err != nil {
			t.Fatalf("%s: %s\n%s", tc.name, err, log)
		}
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatalf("%s: failed to probe the output: %s", tc.name, err)
		}
		if video := stats.VideoTrack(); video == nil || [2]string{video.ColorPrimaries, video.ColorTransfer} != tc.want {
			t.Errorf("%s: want primaries and transfer %v, got %+v", tc.name, tc.want, video)
		}
		var got []string
		for line := range strings.SplitSeq(log, "\n") {
			if strings.HasPrefix(line, "WARNING:") {
				got = append(got, line)
			}
		}
		if !slices.Equal(got, tc.lines) {
			t.Errorf("%s: want the lines %q, got %q\n%s", tc.name, tc.lines, got, log)
		}
	}
}

// hdrTestStream decodes a literal stream of an ffprobe report (see ffmpeg.FFProbeBinaryStream).
func hdrTestStream(t *testing.T, report string) *ffmpeg.FFProbeBinaryStream {
	t.Helper()
	var stream ffmpeg.FFProbeBinaryStream
	if err := json.Unmarshal([]byte(report), &stream); err != nil {
		t.Fatalf("decode the stream %s: %s", report, err)
	}
	return &stream
}

// hdrTestFrame decodes a literal frame of an ffprobe report (see ffmpeg.FFProbeFrame).
func hdrTestFrame(t *testing.T, report string) ffmpeg.FFProbeFrame {
	t.Helper()
	var frame ffmpeg.FFProbeFrame
	if err := json.Unmarshal([]byte(report), &frame); err != nil {
		t.Fatalf("decode the frame %s: %s", report, err)
	}
	return frame
}

// The side data of the literal reports below hold the keys ffprobe printed for a UHD Blu-ray remux
// carrying Dolby Vision profile 7 and for an FFV1 clip given a mastering display and a light level
// (ffmpeg 9.0.2 and its master build of 2026-12, N-130592: see the reports of
// ffmpeg/sidedata_test.go); the profile 5 record, the record missing its compatibility id and the
// SDR stream carrying a record of compatibility 2 were written for the test, no file carrying them
// having been probed.
const (
	hdrTestPQ       = `"codec_type": "video", "height": 192, "pix_fmt": "yuv420p10le", "color_range": "tv", "color_transfer": "smpte2084"`
	hdrTestPQColors = hdrTestPQ + `, "color_primaries": "bt2020", "color_space": "bt2020nc"`
	hdrTestDVRecord = `{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0, "dv_profile": %d, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 1, "bl_present_flag": 1, "dv_bl_signal_compatibility_id": %d, "dv_md_compression": "none"}`
	// hdrTestDVRecordNoEL is hdrTestDVRecord declaring no enhancement layer, as profile 8 does
	hdrTestDVRecordNoEL = `{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0, "dv_profile": %d, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 1, "dv_bl_signal_compatibility_id": %d, "dv_md_compression": "none"}`
	// a mastering display declaring its luminances alone
	hdrTestMasteringLuminances = `{"side_data_type": "Mastering display metadata", "min_luminance": "1/200", "max_luminance": "1000/1"}`
	hdrTestMastering           = `{"side_data_type": "Mastering display metadata", "red_x": "17/25", "red_y": "8/25", "green_x": "53/200", "green_y": "69/100", "blue_x": "3/20", "blue_y": "3/50", "white_point_x": "3127/10000", "white_point_y": "329/1000", "min_luminance": "1/200", "max_luminance": "1000/1"}`
	hdrTestLightLevel          = `{"side_data_type": "Content light level metadata", "max_content": 1000, "max_average": 400}`
	hdrTestLightLevel0         = `{"side_data_type": "Content light level metadata", "max_content": 0, "max_average": 0}`
	hdrTestHDR10Plus           = `{"side_data_type": "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "application version": 1, "num_windows": 1}`
	hdrTestRPU                 = `{"side_data_type": "Dolby Vision RPU Data"}`
	// the headers of RPUs dovi_tool 2.3.5 generated as profile 5 and as profile 8.1, as ffprobe
	// printed them on a first frame (ffmpeg's master build of 2026-12, N-130592), cut to the keys
	// the profile is guessed from
	hdrTestRPUProfile5 = `{"side_data_type": "Dolby Vision Metadata", "vdr_rpu_profile": 0, "bl_video_full_range_flag": 1, "el_spatial_resampling_filter_flag": 0, "disable_residual_flag": 1, "vdr_bit_depth": 12}`
	hdrTestRPUProfile8 = `{"side_data_type": "Dolby Vision Metadata", "vdr_rpu_profile": 1, "bl_video_full_range_flag": 0, "el_spatial_resampling_filter_flag": 0, "disable_residual_flag": 1, "vdr_bit_depth": 12}`
)

// TestCheckHDRSource holds what encode does with a source, on literal streams and first frames:
// an SDR source taken, its first frame never read; the refusals of an HDR one, in their
// order; and the PQ sources taken, with the warning of the dynamic metadata they carry.
func TestCheckHDRSource(t *testing.T) {
	stream := func(fields string, sideData ...string) string {
		return fmt.Sprintf(`{"index": 0, %s, "side_data_list": [%s]}`, fields, strings.Join(sideData, ", "))
	}
	frame := func(sideData ...string) string {
		return fmt.Sprintf(`{"stream_index": 0, "key_frame": 1, "side_data_list": [%s]}`, strings.Join(sideData, ", "))
	}
	const what = "the source x.mkv"
	for _, tc := range []struct {
		name, stream, frame string // frame empty: its reading fails
		encoder             ffmpeg.Encoder
		forced              ffmpeg.VMAFModel
		read                bool   // whether the first frame is read
		refusal, warning    string // the error, the warning of the dynamic metadata
		declaredKept        bool   // a PQ source whose light level is kept, nothing measured
	}{
		// SDR sources: nothing read, a model sptenc knows to be an HDR one refused
		{name: "BT.709", stream: stream(`"codec_type": "video", "color_transfer": "bt709"`)},
		{name: "no transfer", stream: stream(`"codec_type": "video"`)},
		{name: "unknown transfer", stream: stream(`"codec_type": "video", "color_transfer": "unknown"`)},
		{name: "Dolby Vision of an SDR base layer (compatibility 2)", stream: stream(`"codec_type": "video", "color_transfer": "bt709"`,
			fmt.Sprintf(hdrTestDVRecord, 8, 2))},
		{name: "an SDR model forced on SDR", stream: stream(`"codec_type": "video", "color_transfer": "bt709"`), forced: ffmpeg.VMAFModelUHD},
		{name: "a model sptenc does not know forced on SDR", stream: stream(`"codec_type": "video", "color_transfer": "bt709"`), forced: "hdr_vmaf_v9_3d0h"},
		{name: "an HDR model forced on SDR", stream: stream(`"codec_type": "video", "height": 192, "color_transfer": "bt709"`), forced: ffmpeg.VMAFModelHDRUHD,
			refusal: "the VMAF model hdr_vmaf_v1.1.8_1d5h_2160 forced by --vmaf-model is an HDR model, made for pictures coded with the PQ transfer, and the source x.mkv declares the bt709 transfer: an SDR model scores it (vmaf_v1.0.16_3d0h for its height)"},
		{name: "an HDR model forced on a source declaring no transfer", stream: stream(`"codec_type": "video", "height": 2160`), forced: ffmpeg.VMAFModelHDRFHD,
			refusal: "the VMAF model hdr_vmaf_v1.1.8_3d0h forced by --vmaf-model is an HDR model, made for pictures coded with the PQ transfer, and the source x.mkv declares no transfer: an SDR model scores it (vmaf_v1.0.16_1d5h_2160 for its height)"},
		// 1. HLG, whatever else
		{name: "HLG", stream: stream(`"codec_type": "video", "color_transfer": "arib-std-b67", "color_primaries": "bt2020", "color_space": "bt2020nc"`),
			encoder: ffmpeg.HEVCEncoderNVEnc, forced: ffmpeg.VMAFModelFHD,
			refusal: "the source x.mkv declares the arib-std-b67 transfer (HLG): libvmaf refuses HLG pictures for the HDR VMAF models, so sptenc has no model to gate them"},
		// 2. PQ without its primaries or its matrix, but the matrix of RGB pictures
		{name: "PQ without primaries", stream: stream(hdrTestPQ + `, "color_space": "bt2020nc"`),
			refusal: "the source x.mkv declares the smpte2084 transfer (PQ) and no primaries: the HDR VMAF models convert the pictures from the colours they declare, declare its primaries in the file (HDR10 declares the bt2020 primaries and the bt2020nc matrix)"},
		{name: "PQ without matrix", stream: stream(hdrTestPQ + `, "color_primaries": "bt2020", "color_space": "unknown"`),
			refusal: "the source x.mkv declares the smpte2084 transfer (PQ) and no matrix: the HDR VMAF models convert the pictures from the colours they declare, declare its matrix in the file (HDR10 declares the bt2020 primaries and the bt2020nc matrix)"},
		{name: "PQ without either", stream: stream(hdrTestPQ),
			refusal: "the source x.mkv declares the smpte2084 transfer (PQ) and no primaries nor matrix: the HDR VMAF models convert the pictures from the colours they declare, declare its primaries and matrix in the file (HDR10 declares the bt2020 primaries and the bt2020nc matrix)"},
		{name: "PQ, RGB without matrix", stream: stream(`"codec_type": "video", "pix_fmt": "gbrp10le", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "gbr"`),
			frame: frame(), read: true},
		// 3. Dolby Vision of a base layer that is no HDR10 picture, or a record that can not be read
		{name: "Dolby Vision profile 5", stream: stream(hdrTestPQColors, fmt.Sprintf(hdrTestDVRecord, 5, 0)), frame: frame(hdrTestRPU),
			encoder: ffmpeg.HEVCEncoderNVEnc, read: true,
			refusal: "the source x.mkv carries Dolby Vision profile 5 with a base layer of compatibility 0 (IPT-PQ-c2), no HDR10 picture: sptenc encodes the base layer of Dolby Vision only where it is an HDR10 one"},
		{name: "Dolby Vision RPUs of profile 5 without a record", stream: stream(hdrTestPQColors), frame: frame(hdrTestRPU, hdrTestRPUProfile5),
			read:    true,
			refusal: "the source x.mkv carries Dolby Vision RPUs of profile 5 and no configuration record: its base layer is IPT-PQ-c2, no HDR10 picture, and sptenc encodes the base layer of Dolby Vision only where it is an HDR10 one"},
		{name: "Dolby Vision RPUs of profile 8 without a record", stream: stream(hdrTestPQColors), frame: frame(hdrTestRPU, hdrTestRPUProfile8),
			read:    true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (an RPU, no configuration record) dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "a Dolby Vision record without its compatibility", stream: stream(hdrTestPQColors,
			`{"side_data_type": "DOVI configuration record", "dv_version_major": 1, "dv_version_minor": 0, "dv_profile": 7, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 1, "bl_present_flag": 1}`),
			refusal: "the source x.mkv carries a Dolby Vision configuration record in its stream that can not be read, which leaves unknown what its base layer is: DOVI configuration record: no dv_bl_signal_compatibility_id"},
		{name: "a mastering display that can not be read", stream: stream(hdrTestPQColors), read: true,
			frame:   frame(`{"side_data_type": "Mastering display metadata", "red_x": "abc"}`),
			refusal: "the source x.mkv declares HDR metadata in its first frame that can not be read: Mastering display metadata: "},
		{name: "the first frame not read", stream: stream(hdrTestPQColors), read: true,
			refusal: "failed to read the HDR metadata of the first frame of the source x.mkv: no frame"},
		// 5. an encoder not known to keep the static metadata: see TestHDRStaticMetadataRefusal
		{name: "static metadata, hevc_vaapi", stream: stream(hdrTestPQColors), frame: frame(hdrTestMastering, hdrTestLightLevel),
			encoder: ffmpeg.HEVCEncoderVAAPI, forced: ffmpeg.VMAFModelFHD, read: true,
			refusal: "the source x.mkv is coded with the PQ transfer, and its output declares the mastering display and the content light level it declares on every keyframe, which was never checked on an encode of hevc_vaapi: use libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc for this source (MANUAL.md, HDR sources, says how to check another)"},
		{name: "static metadata in the stream alone, av1_vaapi", stream: stream(hdrTestPQColors, hdrTestLightLevel), frame: frame(),
			encoder: ffmpeg.AV1EncoderVAAPI, read: true,
			refusal: "the source x.mkv is coded with the PQ transfer, and its output declares the content light level it declares on every keyframe, which was never checked on an encode of av1_vaapi: use libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc for this source (MANUAL.md, HDR sources, says how to check another)"},
		{name: "no static metadata, hevc_vaapi", stream: stream(hdrTestPQColors), frame: frame(hdrTestLightLevel0),
			encoder: ffmpeg.HEVCEncoderVAAPI, read: true,
			refusal: "the source x.mkv is coded with the PQ transfer, and its output declares the content light level measured on its pictures on every keyframe, which was never checked on an encode of hevc_vaapi: use libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc for this source (MANUAL.md, HDR sources, says how to check another)"},
		{name: "nothing declared, hevc_vaapi", stream: stream(hdrTestPQColors), frame: frame(),
			encoder: ffmpeg.HEVCEncoderVAAPI, read: true,
			refusal: "the source x.mkv is coded with the PQ transfer, and its output declares the content light level measured on its pictures on every keyframe, which was never checked on an encode of hevc_vaapi: use libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc for this source (MANUAL.md, HDR sources, says how to check another)"},
		{name: "a mastering display in part, av1_nvenc", stream: stream(hdrTestPQColors, hdrTestLightLevel), frame: frame(hdrTestMasteringLuminances),
			encoder: ffmpeg.AV1EncoderNVEnc, read: true, declaredKept: true}, // left out: see TestLeaveOutMasteringDisplay
		{name: "a mastering display in part, hevc_nvenc", stream: stream(hdrTestPQColors, hdrTestLightLevel), frame: frame(hdrTestMasteringLuminances),
			encoder: ffmpeg.HEVCEncoderNVEnc, read: true, declaredKept: true},
		// 4. the light level measured where pictures can not be read exactly
		{name: "float pictures", stream: stream(`"codec_type": "video", "pix_fmt": "gbrpf32le", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "gbr"`),
			frame: frame(), read: true,
			refusal: "the source x.mkv declares no content light level, and sptenc measures the light level it declares on the output on its pictures, which it can not do here: pixel format gbrpf32le: float samples"},
		{name: "an R'G'B' pixel format whose conversion changes samples", stream: stream(`"codec_type": "video", "pix_fmt": "gbrap12le", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "gbr"`),
			frame: frame(hdrTestLightLevel0), read: true,
			refusal: "the source x.mkv declares no content light level, and sptenc measures the light level it declares on the output on its pictures, which it can not do here: pixel format gbrap12le: ffmpeg's conversion of its samples into planes at their bit depth changes them"},
		{name: "a matrix the measure does not know", stream: stream(hdrTestPQ + `, "color_primaries": "bt2020", "color_space": "bt2020c"`),
			frame: frame(), read: true,
			refusal: "the source x.mkv declares no content light level, and sptenc measures the light level it declares on the output on its pictures, which it can not do here: its matrix bt2020c is none of bt2020nc, bt709, smpte170m, bt470bg, fcc and smpte240m"},
		{name: "a chroma location the measure does not know", stream: stream(hdrTestPQColors + `, "chroma_location": "elsewhere"`),
			frame: frame(), read: true,
			refusal: "the source x.mkv declares no content light level, and sptenc measures the light level it declares on the output on its pictures, which it can not do here: its chroma location \"elsewhere\" is none the measure knows"},
		{name: "a light level declared whole on float pictures: nothing measured", stream: stream(`"codec_type": "video", "pix_fmt": "gbrpf32le", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "gbr"`),
			frame: frame(hdrTestLightLevel), read: true, declaredKept: true},
		{name: "static metadata, libx265", stream: stream(hdrTestPQColors), frame: frame(hdrTestMastering, hdrTestLightLevel), read: true, declaredKept: true},
		{name: "static metadata, hevc_nvenc", stream: stream(hdrTestPQColors), frame: frame(hdrTestMastering, hdrTestLightLevel),
			encoder: ffmpeg.HEVCEncoderNVEnc, read: true, declaredKept: true},
		{name: "static metadata, av1_nvenc", stream: stream(hdrTestPQColors), frame: frame(hdrTestMastering, hdrTestLightLevel),
			encoder: ffmpeg.AV1EncoderNVEnc, read: true, declaredKept: true},
		{name: "no static metadata, hevc_d3d12va", stream: stream(hdrTestPQColors), frame: frame(),
			encoder: ffmpeg.HEVCEncoderD3D12VA, read: true},
		// 6. a model sptenc knows to be an SDR one
		{name: "an SDR model forced on PQ", stream: stream(hdrTestPQColors), frame: frame(), forced: ffmpeg.VMAFModelV0FHD, read: true,
			refusal: "the VMAF model vmaf_v0.6.1 forced by --vmaf-model is an SDR model, whose scores on HDR pictures are not meaningful, and the source x.mkv declares the smpte2084 transfer (PQ): an HDR model scores it (hdr_vmaf_v1.1.8_3d0h for its height)"},
		{name: "a model sptenc does not know forced on PQ", stream: stream(hdrTestPQColors), frame: frame(), forced: "vmaf_v9", read: true},
		{name: "an HDR model forced on PQ", stream: stream(hdrTestPQColors), frame: frame(), forced: ffmpeg.VMAFModelHDRUHDFar, read: true},
		// taken, the dynamic metadata warned about
		{name: "Dolby Vision profile 7", stream: stream(hdrTestPQColors, fmt.Sprintf(hdrTestDVRecord, 7, 6)), read: true,
			frame: frame(hdrTestMastering, hdrTestLightLevel, hdrTestRPU), declaredKept: true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata and a Dolby Vision enhancement layer, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "Dolby Vision of compatibility 1, no enhancement layer", stream: stream(hdrTestPQColors, fmt.Sprintf(hdrTestDVRecordNoEL, 8, 1)), frame: frame(), read: true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "Dolby Vision of compatibility 1, an enhancement layer declared", stream: stream(hdrTestPQColors, fmt.Sprintf(hdrTestDVRecord, 8, 1)), frame: frame(), read: true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata and a Dolby Vision enhancement layer, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "an enhancement layer declared, and HDR10+", stream: stream(hdrTestPQColors, fmt.Sprintf(hdrTestDVRecord, 7, 6)), frame: frame(hdrTestRPU, hdrTestHDR10Plus), read: true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (profile 7, compatibility 6) and HDR10+ dynamic metadata and a Dolby Vision enhancement layer, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "an RPU without a record, and HDR10+", stream: stream(hdrTestPQColors), frame: frame(hdrTestRPU, hdrTestHDR10Plus), read: true,
			warning: "WARNING: the source x.mkv carries Dolby Vision (an RPU, no configuration record) and HDR10+ dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "HDR10+", stream: stream(hdrTestPQColors), frame: frame(hdrTestHDR10Plus), read: true,
			warning: "WARNING: the source x.mkv carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata"},
		{name: "HDR10", stream: stream(hdrTestPQColors), frame: frame(hdrTestMastering), read: true},
	} {
		encoder := tc.encoder
		if encoder == "" {
			encoder = ffmpeg.HEVCEncoderLibx265
		}
		var read int
		source, err := checkHDRSource(context.Background(), hdrTestStream(t, tc.stream), what, encoder, tc.forced,
			func(context.Context) (ffmpeg.FFProbeFrame, error) {
				read++
				if tc.frame == "" {
					return ffmpeg.FFProbeFrame{}, errors.New("no frame")
				}
				return hdrTestFrame(t, tc.frame), nil
			})
		if want := map[bool]int{false: 0, true: 1}[tc.read]; read != want {
			t.Errorf("%s: want the first frame read %d times, got %d", tc.name, want, read)
		}
		switch {
		case tc.refusal == "" && err != nil:
			t.Errorf("%s: want no refusal, got %s", tc.name, err)
		case tc.refusal != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.refusal)):
			t.Errorf("%s: want the refusal %q, got %v", tc.name, tc.refusal, err)
		}
		if err != nil && source != (hdrSource{}) {
			t.Errorf("%s: want nothing found of a source refused, got %+v", tc.name, source)
		}
		if got := source.dynamicMetadataWarning(what); got != tc.warning {
			t.Errorf("%s: want the warning %q, got %q", tc.name, tc.warning, got)
		}
		if pq := tc.read && err == nil; source.pq != pq {
			t.Errorf("%s: want PQ %t, got %t", tc.name, pq, source.pq)
		} // a PQ source measures its light level unless it declares both values above 0
		if pq := tc.read && err == nil; source.light.measure != (pq && !tc.declaredKept) {
			t.Errorf("%s: want the light level measured %t, got %t", tc.name, pq && !tc.declaredKept, source.light.measure)
		}

	}
}

// TestHDRStaticMetadataRefusal holds the encoders a PQ source is taken with, every encoder against
// each declaration: libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 and av1_nvenc
// whatever the source declares, the others refused for every PQ source, the output declaring a content
// light level whether the source declares one or it is measured, each refusal naming what the output
// declares.
func TestHDRStaticMetadataRefusal(t *testing.T) {
	display := hdrTestFrame(t, `{"side_data_list": [`+hdrTestMastering+`]}`)
	light := hdrTestFrame(t, `{"side_data_list": [`+hdrTestLightLevel+`]}`)
	none := hdrTestFrame(t, `{"side_data_list": [`+hdrTestLightLevel0+`]}`)
	read := func(frame ffmpeg.FFProbeFrame) ffmpeg.HDRSideData {
		data, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	both := read(display)
	both.LightLevel = read(light).LightLevel
	part := func(primaries bool) (data ffmpeg.HDRSideData) {
		display := *both.MasteringDisplay
		display.HasPrimaries, display.HasLuminance = primaries, !primaries
		data.MasteringDisplay = &display
		return
	}
	declarations := []struct {
		name     string
		data     ffmpeg.HDRSideData
		measured bool
		carried  string // what the output declares
	}{
		{"none", ffmpeg.HDRSideData{}, true, "the content light level measured on its pictures"},
		{"a light level of 0 and 0", read(none), true, "the content light level measured on its pictures"},
		{"a mastering display", read(display), true, "the mastering display it declares and the content light level measured on its pictures"},
		{"a light level", read(light), false, "the content light level it declares"},
		{"both", both, false, "the mastering display and the content light level it declares"},
		{"the primaries of a mastering display", part(true), true, "the mastering display it declares and the content light level measured on its pictures"},
		{"the luminances of a mastering display", part(false), true, "the mastering display it declares and the content light level measured on its pictures"},
	}
	for encoder, taken := range map[ffmpeg.Encoder]bool{
		ffmpeg.HEVCEncoderLibx265:      true,
		ffmpeg.AV1EncoderSVTAV1:        true,
		ffmpeg.HEVCEncoderNVEnc:        true,
		ffmpeg.AV1EncoderNVEnc:         true,
		ffmpeg.HEVCEncoderD3D12VA:      true,
		ffmpeg.HEVCEncoderVAAPI:        false,
		ffmpeg.HEVCEncoderVideoToolbox: true,
		ffmpeg.AV1EncoderVAAPI:         false,
		ffmpeg.AV1EncoderLibaom:        false,
	} {
		for _, declaration := range declarations {
			err := hdrStaticMetadataRefusal("the source x.mkv", encoder, declaration.data, declaration.measured)
			var want string
			if !taken {
				want = "the source x.mkv is coded with the PQ transfer, and its output declares " + declaration.carried +
					" on every keyframe, which was never checked on an encode of " + string(encoder) +
					": use libx265, hevc_nvenc, hevc_d3d12va, hevc_videotoolbox, libsvtav1 or av1_nvenc for this source (MANUAL.md, HDR sources, says how to check another)"
			}
			if got := fmt.Sprint(err); (want == "" && err != nil) || (want != "" && got != want) {
				t.Errorf("%s, %s: want %q, got %v", encoder, declaration.name, want, err)
			}
		}
	}
}

// TestLeaveOutMasteringDisplay takes a mastering display declared in part out of what an output in AV1 is to declare,
// its light level kept, and says it; the same source keeps it in HEVC, and one declaring it whole in both.
func TestLeaveOutMasteringDisplay(t *testing.T) {
	light := &ffmpeg.LightLevel{MaxContent: 1000, MaxAverage: 400}
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.HEVCEncoderLibx265} {
		for _, display := range []ffmpeg.MasteringDisplay{{HasPrimaries: true}, {HasLuminance: true}, {HasPrimaries: true, HasLuminance: true}} {
			source := hdrSource{pq: true, sideData: ffmpeg.HDRSideData{MasteringDisplay: &display, LightLevel: light}}
			source.leaveOutMasteringDisplay("the source x.mkv", encoder)
			out := encoder != ffmpeg.HEVCEncoderLibx265 && display.HasPrimaries != display.HasLuminance
			if source.sideData.MasteringDisplay.None() != out || source.sideData.LightLevel != light || (source.masteringLeftOut != "") != out ||
				out && !strings.Contains(source.masteringLeftOut, "the output declares no mastering display") {
				t.Errorf("%s, primaries %t, luminances %t: want it left out: %t, got %+v and %q", encoder, display.HasPrimaries, display.HasLuminance, out,
					source.sideData.MasteringDisplay, source.masteringLeftOut)
			}
		}
	}
}

// TestMasteringDisplayInPart tells, of what a source declares, what the encoders of AV1 can not: a part of a mastering
// display. HEVC can, and a display declared whole, or none, is no matter for either.
func TestMasteringDisplayInPart(t *testing.T) {
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.AV1EncoderSVTAV1, ffmpeg.AV1EncoderNVEnc, ffmpeg.AV1EncoderVAAPI, ffmpeg.AV1EncoderLibaom,
		ffmpeg.HEVCEncoderLibx265, ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderD3D12VA, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderVideoToolbox} {
		av1 := strings.Contains(string(encoder), "av1") // the name of each says it
		for _, tc := range []struct {
			display         *ffmpeg.MasteringDisplay
			declares, lacks string // in AV1
		}{
			{nil, "", ""},
			{&ffmpeg.MasteringDisplay{HasPrimaries: true, HasLuminance: true}, "", ""},
			{&ffmpeg.MasteringDisplay{HasPrimaries: true}, "primaries", "luminances"},
			{&ffmpeg.MasteringDisplay{HasLuminance: true}, "luminances", "primaries"},
		} {
			declares, lacks := masteringDisplayInPart(encoder, ffmpeg.HDRSideData{MasteringDisplay: tc.display})
			if av1 && (declares != tc.declares || lacks != tc.lacks) || !av1 && declares+lacks != "" {
				t.Errorf("%s, declaring its %q: got %q declared and %q lacking", encoder, tc.declares, declares, lacks)
			}
		}
	}
}

// TestHDRSourceVMAFPQ holds what setupVMAF is told of a source: nothing for an SDR one; for a PQ one
// the banding read with the PQ transfer and the colours it declares, its range included when it
// declares one, and for an RGB one the matrix of its conversion, in the limited range.
func TestHDRSourceVMAFPQ(t *testing.T) {
	pq := hdrSource{pq: true}
	for _, tc := range []struct {
		name   string
		source hdrSource
		stream string
		matrix ffmpeg.YUVMatrix
		want   vmafPQ
	}{
		{"SDR", hdrSource{}, `{"color_transfer": "bt709", "color_primaries": "bt709", "color_space": "bt709"}`, "", vmafPQ{}},
		{"PQ", pq, `{` + hdrTestPQColors + `}`, "",
			vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Range: "tv", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}}},
		{"PQ declaring no range", pq, `{"color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "bt2020nc", "color_range": "unknown"}`, "",
			vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}}},
		{"PQ in full range", pq, `{"color_range": "pc", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "bt2020nc"}`, "",
			vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}}},
		{"PQ, RGB", pq, `{"pix_fmt": "gbrp10le", "color_range": "pc", "color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "gbr"}`,
			ffmpeg.YUVMatrixBT2020NC,
			vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Range: "tv", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}}},
	} {
		if got := tc.source.vmafPQ(hdrTestStream(t, tc.stream), tc.matrix); got != tc.want {
			t.Errorf("%s: want %+v, got %+v", tc.name, tc.want, got)
		}
	}
}

// testHDR10Mastering and testHDR10LightLevel are the mastering display and the light level
// testClipHDR10 declares, as ffmpeg's -mastering_display and -content_light options take them.
const (
	testHDR10Mastering  = "G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)"
	testHDR10LightLevel = "1000,400"
)

// testClipHDR10 makes the clip of testClipTransfer declaring the PQ transfer, with a mastering
// display and a light level in its container (testHDR10Mastering, testHDR10LightLevel: input
// options of ffmpeg, before the lavfi source), and checks that its stream declares both.
func testClipHDR10(t *testing.T, ctx context.Context, dir, name string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	path := filepath.Join(dir, name)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-mastering_display:v:0", testHDR10Mastering, "-content_light:v:0", testHDR10LightLevel, "-f", "lavfi", "-i",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	video := stats.VideoTrack()
	if video == nil || video.ColorTransfer != "smpte2084" {
		t.Fatalf("%s does not declare the smpte2084 transfer: %+v", name, video)
	}
	if data, err := ffmpeg.ReadHDRSideData(video.SideDataList); err != nil || data.MasteringDisplay.None() || data.LightLevel.None() {
		t.Fatalf("%s does not declare a mastering display and a light level: %+v (%v)", name, data, err)
	}
	return path
}

// testFileHDRSideData reads the HDR side data of a file as checkHDRSource reads a source's: its
// first frame's, its stream's filling in (see ffmpeg.FrameThenStream).
func testFileHDRSideData(t *testing.T, ctx context.Context, path string) ffmpeg.HDRSideData {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	stream, err := ffmpeg.ReadHDRSideData(stats.VideoTrackSkippingCovers().SideDataList)
	if err != nil {
		t.Fatalf("the side data of the stream of %s: %s", path, err)
	}
	frame, err := ffmpeg.FirstFrameSideData(ctx, ffmpeg.FirstFrameSideDataConfig{Path: path})
	if err != nil {
		t.Fatalf("the first frame of %s: %s", path, err)
	}
	frameData, err := ffmpeg.ReadHDRSideData(frame.SideDataList)
	if err != nil {
		t.Fatalf("the side data of the first frame of %s: %s", path, err)
	}
	return ffmpeg.FrameThenStream(frameData, stream)
}

// finalVMAFLines returns the lines of an encode's log between the one announcing the final VMAF
// and the one saying it is computed.
func finalVMAFLines(log string) (lines []string) {
	var in bool
	for line := range strings.SplitSeq(log, "\n") {
		switch {
		case strings.HasPrefix(line, "Computing final VMAF"):
			in = true
		case strings.Contains(line, "Final VMAF computed in"):
			in = false
		case in:
			lines = append(lines, line)
		}
	}
	return
}

// TestEncodeRefusesHDR runs encode for real (libx265, --debug, the network replaced by
// brightnessScorer, scratch cache and temporary directories) on HDR clips. With an ffmpeg whose
// libvmaf runs the HDR models, a clip declaring the PQ transfer, BT.2020's primaries and matrix, a
// mastering display and a light level is encoded whole: status 0, the HDR model of its height
// selected and tagged, the output keeping the source's mastering display and light level, no pass
// measuring an HDR model's score and the banding at once, the final VMAF measuring the banding read
// with the PQ transfer in a pass of its own, and the end check of the HDR metadata reading the
// output's bitstream and saying nothing; and an RGB clip declaring PQ and BT.2020's primaries is
// encoded whole, its passes relabelled with the bt2020nc matrix it is converted with. Where ffmpeg can
// not run them (see hdrModels), the first clip is refused with its reason and what the HDR models
// need, before its scenes are detected and its master written. On either
// build, refused before anything is written, naming the file: a clip declaring HLG's transfer, and
// the PQ clip with an SDR model forced, a v1 one and a v0 one; with the HDR models, a clip declaring
// BT.709's transfer with an HDR model forced. Each refusal leaves the temporary directory of the
// run gone with nothing said of it, and no output. The BT.709 clip, nothing forced, completes
// without a word of HDR, nothing of its HDR side data read, at the start nor at the end.
func TestEncodeRefusesHDR(t *testing.T) {
	encodeTools(t)
	hdr := hdrModels(t)
	ctx := context.Background()
	clips := t.TempDir()
	run := func(clip string, args ...string) (log, work string, err error) {
		t.Helper()
		work = t.TempDir()
		args = append([]string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
			"--" + tmpDirFlagName, filepath.Join(work, "tmp")}, args...)
		if err = os.Mkdir(filepath.Join(work, "tmp"), 0o755); err != nil {
			t.Fatal(err)
		}
		log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, clip, filepath.Join(work, "output.mkv"))...)
		return
	}
	refused := func(name, log, work string, err error, refusal string, later ...string) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: want the source refused, the run completed\n%s", name, log)
			return
		}
		if !strings.Contains(log, refusal) {
			t.Errorf("%s: want %q in:\n%s", name, refusal, log)
		}
		for _, later := range append([]string{"Detecting scenes", "Creating the ffv1", "Finding optimal QP", "Using stats cache"}, later...) {
			if strings.Contains(log, later) {
				t.Errorf("%s: %q printed, the refusal should have stopped the run before\n%s", name, later, log)
			}
		}
		if dirs, globErr := filepath.Glob(filepath.Join(work, "tmp", "sptenc-*")); globErr != nil || len(dirs) != 0 {
			t.Errorf("%s: nothing was written, want no temporary directory left, got %v (%v)", name, dirs, globErr)
		}
		if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
			t.Errorf("%s: nothing was written, want no %q in:\n%s", name, left, log)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: want no output (%v)", name, statErr)
		}
	}
	pq := testClipHDR10(t, ctx, clips, "pq.mkv")
	hlg := testClipTransfer(t, ctx, clips, "hlg.mkv", "arib-std-b67")
	sdr := testClipTransfer(t, ctx, clips, "sdr.mkv", "bt709")
	for _, tc := range []struct {
		name, clip string
		args       []string
		refusal    string
	}{
		{"HLG", hlg, nil, "the source hlg.mkv declares the arib-std-b67 transfer (HLG): libvmaf refuses HLG pictures for the HDR VMAF models, so sptenc has no model to gate them"},
		{"PQ, a v1 model forced", pq, []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelUHD)},
			"the VMAF model vmaf_v1.0.16_1d5h_2160 forced by --vmaf-model is an SDR model, whose scores on HDR pictures are not meaningful, and the source pq.mkv declares the smpte2084 transfer (PQ): an HDR model scores it (hdr_vmaf_v1.1.8_3d0h for its height)"},
		{"PQ, a v0 model forced", pq, []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelV0FHD)},
			"the VMAF model vmaf_v0.6.1 forced by --vmaf-model is an SDR model, whose scores on HDR pictures are not meaningful, and the source pq.mkv declares the smpte2084 transfer (PQ): an HDR model scores it (hdr_vmaf_v1.1.8_3d0h for its height)"},
	} {
		log, work, err := run(tc.clip, tc.args...)
		refused(tc.name, log, work, err, tc.refusal)
	}
	if !hdr.runs {
		// the HDR model is probed before the source's scenes are detected and its master written
		log, work, err := run(pq)
		refused("PQ without the HDR models", log, work, err,
			"the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: "+hdr.refusal)
	} else {
		log, work, err := run(sdr, "--"+vmafModelFlagName, string(ffmpeg.VMAFModelHDRUHD))
		refused("BT.709, an HDR model forced", log, work, err,
			"the VMAF model hdr_vmaf_v1.1.8_1d5h_2160 forced by --vmaf-model is an HDR model, made for pictures coded with the PQ transfer, and the source sdr.mkv declares the bt709 transfer: an SDR model scores it (vmaf_v1.0.16_3d0h for its height)",
			"WARNING: VMAF model hdr_vmaf_v1.1.8_1d5h_2160") // the model resolved: see resolveVMAFModel
		// the PQ clip, encoded whole
		log, work, err = run(pq)
		if err != nil {
			t.Fatalf("PQ: want the clip encoded, got %s\n%s", err, log)
		}
		if want := "VMAF model hdr_vmaf_v1.1.8_3d0h selected for the 192p source"; !strings.Contains(log, want) {
			t.Errorf("PQ: want %q in:\n%s", want, log)
		}
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, "Compute VMAF with") && strings.Contains(line, "version=hdr_") && strings.Contains(line, "full_ref=true") {
				t.Errorf("PQ: a pass measures the score of an HDR model and the banding at once: %s", line)
			}
			if strings.Contains(line, "Compute VMAF with") && strings.Contains(line, "full_ref=true") && !strings.Contains(line, "cambi_eotf=pq") {
				t.Errorf("PQ: a pass measures the banding with the transfer of SDR pictures: %s", line)
			}
		}
		var final []string
		for _, line := range finalVMAFLines(log) {
			if strings.Contains(line, "Compute VMAF with") {
				final = append(final, line)
			}
		}
		if len(final) != 2 || !strings.Contains(final[0], "version=hdr_vmaf_v1.1.8_3d0h") || strings.Contains(final[0], "cambi_eotf") ||
			!strings.Contains(final[1], "cambi_eotf=pq") || strings.Contains(final[1], "version=") {
			t.Errorf("PQ: want the final VMAF in two passes, the model's then the banding read with the PQ transfer, got %q\n%s", final, log)
		}
		output := filepath.Join(work, "output.mkv")
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatalf("PQ: failed to probe the output: %s", err)
		}
		video := stats.VideoTrack()
		if video == nil || video.Tags["SPTENC_VMAF_MODEL"] != string(ffmpeg.VMAFModelHDRFHD) || video.ColorTransfer != "smpte2084" {
			t.Errorf("PQ: want the output declaring PQ and tagged with %s, got %+v", ffmpeg.VMAFModelHDRFHD, video)
		}
		source, got := testFileHDRSideData(t, ctx, pq), testFileHDRSideData(t, ctx, output)
		if !got.MasteringDisplay.Equal(source.MasteringDisplay) || !got.LightLevel.Equal(source.LightLevel) || got.LightLevel.None() {
			t.Errorf("PQ: want the output keeping the mastering display %s and the light level %s, got %s and %s",
				source.MasteringDisplay, source.LightLevel, got.MasteringDisplay, got.LightLevel)
		}
		// the end check of the HDR metadata read the output's bitstream, and found nothing to say
		for _, read := range []string{"Copy the first packet, for its colours and chroma location, to a raw stream", "List the keyframes",
			"Read every keyframe's mastering display and light level"} {
			if !strings.Contains(log, read) {
				t.Errorf("PQ: want the output's bitstream read by the end check (%q), got\n%s", read, log)
			}
		}
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, "WARNING: output") || strings.Contains(line, "HDR metadata") {
				t.Errorf("PQ: want nothing said of the output's metadata, got %q", line)
			}
		}
		// an RGB PQ clip, encoded whole: its passes declare the matrix it is converted with, an RGB
		// matrix being none libvmaf takes
		rgb := testSegmentDeclaring(t, ctx, clips, "pqrgb.mkv",
			"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=gbr:range=pc",
			"-pix_fmt", "gbrp10le", "-c:v", "ffv1")
		log, _, err = run(rgb)
		if err != nil {
			t.Fatalf("RGB PQ: want the clip encoded, got %s\n%s", err, log)
		}
		var scored bool
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, "Compute VMAF with") && strings.Contains(line, "version=hdr_") {
				scored = true
				if !strings.Contains(line, "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc") {
					t.Errorf("RGB PQ: want the pass relabelled with the bt2020nc matrix: %s", line)
				}
			}
		}
		if !scored {
			t.Errorf("RGB PQ: want passes with the HDR model, got\n%s", log)
		}
	}
	// the control
	log, work, err := run(sdr)
	if err != nil {
		t.Fatalf("the clip declaring BT.709's transfer: want the run completed, got %s\n%s", err, log)
	}
	// nothing of its HDR side data is read, at the start (checkHDRSource) nor at the end (verifyHDRMetadata)
	for _, read := range []string{"Read the first keyframe's side data", "List the keyframes", "Read every keyframe's mastering display and light level"} {
		if strings.Contains(log, read) {
			t.Errorf("the clip declaring BT.709's transfer: want no %q, got\n%s", read, log)
		}
	}
	// "HDR" alone is in the name of the test, which the paths of the log hold
	if strings.Contains(log, " HDR") || strings.Contains(log, "hdr_vmaf") || strings.Contains(log, "(PQ)") || !strings.Contains(log, "Detecting scenes") {
		t.Errorf("the clip declaring BT.709's transfer: want its scenes detected and nothing said of HDR, got\n%s", log)
	}
	if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr != nil {
		t.Errorf("the clip declaring BT.709's transfer: want its output written (%v)", statErr)
	}
}

// TestEncodeClassifiedHDRModel runs encode for real (libx265, --debug, the network replaced by
// brightnessScorer, scratch cache and temporary directories) on a PQ clip with a forced HDR model
// sptenc does not know, hdr_vmaf_v1.1.8_3d0h under another name (fakeFFmpegAliasesEnv), which
// does not start as the HDR models' names do, so that only libvmaf's answer tells it: classified
// by the preflight, the model scores the run as hdr_vmaf_v1.1.8_3d0h would, its score and the
// banding measured apart wherever a pass asks for both, in the search and in the final VMAF. The
// CAMBI gate at a mean of 0 makes the search walk, the passes of the walk measuring both. sptenc
// is given the fakes of ffmpeg and ffprobe first in its PATH, their directory as its working
// directory too, and must have run both.
func TestEncodeClassifiedHDRModel(t *testing.T) {
	encodeTools(t)
	needsHDRModels(t)
	const alias = "sptenc_test_hdr"
	_, dir, calls := aliasFFmpeg(t, alias+"="+string(ffmpeg.VMAFModelHDRFHD))
	ctx := context.Background()
	pq := testClipHDR10(t, ctx, t.TempDir(), "pq.mkv")
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	// the fakes first in the PATH, where sptenc looks its programs up on every platform; the working
	// directory is theirs too
	cmd := sptencCommand(t.Context(), []string{sptencBrightnessScorerEnv + "=1", "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")},
		"--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, filepath.Join(work, "tmp"), "--"+vmafModelFlagName, alias, "--"+cambiMeanFlagName, "0",
		pq, filepath.Join(work, "output.mkv"))
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	log := string(output)
	if err != nil {
		t.Fatalf("want the clip encoded, got %s\n%s", err, log)
	}
	// sptenc ran the fakes, ffprobe's too, which stands beside the fake ffmpeg for the real one
	ran, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		name := strings.TrimSuffix(filepath.Base(program), ".exe")
		if !slices.ContainsFunc(strings.Split(string(ran), "\n"), func(line string) bool {
			return strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+".exe ")
		}) {
			t.Errorf("want sptenc to have run the fake %s, it ran:\n%s", name, ran)
		}
	}
	var split bool // a pass asking for both, measured in two
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, "Compute VMAF with") {
			continue
		}
		if strings.Contains(line, "version="+alias) && strings.Contains(line, "full_ref=true") {
			t.Errorf("a pass measures the score of the HDR model and the banding at once: %s", line)
		}
		if strings.Contains(line, "full_ref=true") && !strings.Contains(line, "cambi_eotf=pq") {
			t.Errorf("a pass measures the banding with the transfer of SDR pictures: %s", line)
		}
		split = split || strings.Contains(line, "_hdr_banding.json")
	}
	if !split {
		t.Errorf("want a pass of the search asking for the score and the banding measured in two, none was:\n%s", log)
	}
	var final []string
	for _, line := range finalVMAFLines(log) {
		if strings.Contains(line, "Compute VMAF with") {
			final = append(final, line)
		}
	}
	if len(final) != 2 || !strings.Contains(final[0], "version="+alias) || strings.Contains(final[0], "cambi_eotf") ||
		!strings.Contains(final[1], "cambi_eotf=pq") || strings.Contains(final[1], "version=") {
		t.Errorf("want the final VMAF in two passes, the model's then the banding read with the PQ transfer, got %q\n%s", final, log)
	}
}

// TestEncodeHDRHardware runs encode for real with hevc_nvenc, av1_nvenc and hevc_videotoolbox (the
// network replaced by brightnessScorer, scratch cache and temporary directories), each skipped where it
// does not encode and all where libvmaf does not run the HDR models: a clip declaring the PQ transfer
// and BT.2020's primaries and matrix, and no mastering display nor light level, is encoded, its output
// declaring them, every keyframe carrying in its own bitstream the light level measured and no
// mastering display; a PQ clip declaring a mastering display and a light level, cut into segments of
// 1, 12 and 40 frames, is encoded too, every keyframe of its output carrying the clip's values in its
// own bitstream and the end check saying nothing. The encode command lines --debug prints with NVENC
// hold -rc-lookahead 32: with it hevc_nvenc writes zeros on every keyframe of a segment of 28 frames
// or fewer. av1_nvenc and hevc_videotoolbox never write anything. So the test fails on the three where
// sptenc does not write the values itself (see ffmpeg/README.md, The static metadata of the hardware
// encoders).
func TestEncodeHDRHardware(t *testing.T) {
	encodeTools(t)
	needsHDRModels(t)
	ctx := context.Background()
	clips := t.TempDir()
	pq := testClipTransfer(t, ctx, clips, "pq.mkv", "smpte2084")
	stream, err := (&pipeline.EncoderAdapter{Encoder: ffmpeg.HEVCEncoderNVEnc}).ProbeStream(ctx, pq, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for encoder, codec := range map[ffmpeg.Encoder]ffmpeg.CodecName{
		ffmpeg.HEVCEncoderNVEnc: ffmpeg.CodecVideoHEVC, ffmpeg.AV1EncoderNVEnc: ffmpeg.CodecVideoAV1,
		ffmpeg.HEVCEncoderVideoToolbox: ffmpeg.CodecVideoHEVC} {
		t.Run(string(encoder), func(t *testing.T) {
			if err := (&pipeline.EncoderAdapter{Encoder: encoder}).Encode(ctx, pq, filepath.Join(t.TempDir(), "probe.mkv"), 30, stream, nil, nil, nil); err != nil {
				t.Skipf("%s does not encode on this machine: %s", encoder, err)
			}
			run := func(clip string) (log, output, work string, err error) {
				t.Helper()
				work = t.TempDir()
				output = filepath.Join(work, "output.mkv")
				log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(encoder),
					"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
					"--"+tmpDirFlagName, work, clip, output)
				return
			}
			log, output, _, err := run(pq)
			if err != nil {
				t.Fatalf("PQ declaring no static metadata: want the clip encoded, got %s\n%s", err, log)
			}
			if encoder != ffmpeg.HEVCEncoderVideoToolbox {
				checkNVEncLookahead(t, encoder, "PQ declaring no static metadata", log)
			}
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
			if err != nil {
				t.Fatalf("failed to probe the output: %s", err)
			}
			if video := stats.VideoTrack(); video == nil || video.Tags["SPTENC_VMAF_MODEL"] != string(ffmpeg.VMAFModelHDRFHD) ||
				[3]string{video.ColorPrimaries, video.ColorTransfer, video.ColorSpace} != [3]string{"bt2020", "smpte2084", "bt2020nc"} {
				t.Errorf("want the output declaring BT.2020's primaries and matrix and the PQ transfer, tagged with %s, got %+v", ffmpeg.VMAFModelHDRFHD, video)
			}
			var light ffmpeg.LightLevel
			_, said, _ := strings.Cut(log, "\tMeasured MaxCLL ")
			if _, err = fmt.Sscanf(said, "%d, MaxFALL %d ", &light.MaxContent, &light.MaxAverage); err != nil || light.None() {
				t.Fatalf("want the light level of the clip measured, got %s (%v)\n%s", &light, err, log)
			}
			measured, err := ffmpeg.KeyframesHDRSideData(ctx, ffmpeg.KeyframesHDRSideDataConfig{Path: output, Codec: codec})
			if err != nil || len(measured) == 0 {
				t.Fatalf("want the keyframes of the output read, got %d (%v)", len(measured), err)
			}
			for _, keyframe := range measured {
				if !keyframe.Data.MasteringDisplay.None() || !keyframe.Data.LightLevel.Equal(&light) {
					t.Errorf("the keyframe at %s carries the mastering display %s and the light level %s, want none and the one measured, %s",
						keyframe.Time, keyframe.Data.MasteringDisplay, keyframe.Data.LightLevel, &light)
				}
			}
			// the clip declaring static metadata, its cuts known to brightnessScorer: segments of 1, 12 and
			// 40 frames
			scenes := cutsClip(t, 53, map[int]byte{0: 255, 12: 230})
			hdr10 := filepath.Join(clips, "hdr10.mkv")
			if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
				"-mastering_display:v:0", testHDR10Mastering, "-content_light:v:0", testHDR10LightLevel, "-i", scenes,
				"-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
				"-c:v", "ffv1", hdr10).CombinedOutput(); err != nil {
				t.Fatalf("failed to create %s: %s\n%s", hdr10, err, output)
			}
			source := testFileHDRSideData(t, ctx, hdr10)
			if source.MasteringDisplay.None() || source.LightLevel.None() {
				t.Fatalf("%s declares %+v, want a mastering display and a light level", hdr10, source)
			}
			log, output, work, err := run(hdr10)
			if err != nil {
				t.Fatalf("PQ declaring static metadata: want the clip encoded, got %s\n%s", err, log)
			}
			if encoder != ffmpeg.HEVCEncoderVideoToolbox {
				checkNVEncLookahead(t, encoder, "PQ declaring static metadata", log)
			}
			dirs, err := filepath.Glob(filepath.Join(work, "sptenc-*"))
			if err != nil || len(dirs) != 1 {
				t.Fatalf("want the temporary directory of the encode in %s, got %v (%v)", work, dirs, err)
			}
			if want, got := []int{1, 12, 40}, segmentsFrames(t, dirs[0]); !slices.Equal(got, want) {
				t.Fatalf("want segments of %v frames, got %v", want, got)
			}
			keyframes, err := ffmpeg.KeyframesHDRSideData(ctx, ffmpeg.KeyframesHDRSideDataConfig{Path: output, Codec: codec})
			if err != nil {
				t.Fatal(err)
			}
			if len(keyframes) != 3 {
				t.Errorf("want a keyframe per segment, 3, got %d", len(keyframes))
			}
			for _, keyframe := range keyframes {
				if !keyframe.Data.MasteringDisplay.Equal(source.MasteringDisplay) || !keyframe.Data.LightLevel.Equal(source.LightLevel) {
					t.Errorf("the keyframe at %s carries the mastering display %s and the light level %s, want %s and %s", keyframe.Time,
						keyframe.Data.MasteringDisplay, keyframe.Data.LightLevel, source.MasteringDisplay, source.LightLevel)
				}
			}
			// the end check of the HDR metadata read the output's bitstream, and found nothing to say
			for _, read := range []string{"List the keyframes", "Read every keyframe's mastering display and light level"} {
				if !strings.Contains(log, read) {
					t.Errorf("want the output's bitstream read by the end check (%q), got\n%s", read, log)
				}
			}
			for line := range strings.SplitSeq(log, "\n") {
				if strings.Contains(line, "WARNING: output") || strings.Contains(line, "HDR metadata") {
					t.Errorf("want nothing said of the output's metadata, got %q", line)
				}
			}
		})
	}
}

// TestEncodeLeavesOutMasteringDisplay runs encode for real with libsvtav1 (the network replaced by brightnessScorer,
// scratch cache and temporary directories) on PQ pictures declaring a light level and the primaries of a mastering
// display without its luminances, as mkvpropedit can: a file, and a directory of two segments, that file being its
// original. The part left out is said once, before the search and, for the file, before its scenes are detected; the
// output declares no mastering display, in its container nor on any of its keyframes, and the light level on all of
// them; and the end check, which reads them, says nothing. libsvtav1 alone: what av1_nvenc is given is held by
// TestEncoderAdapter_NoMastering in pipeline. Skipped where libvmaf does not run the HDR models.
func TestEncodeLeavesOutMasteringDisplay(t *testing.T) {
	encodeTools(t)
	needsHDRModels(t)
	ctx := t.Context()
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.AV1EncoderSVTAV1)) {
		t.Skipf("%s not available (%v)", ffmpeg.AV1EncoderSVTAV1, err)
	}
	scenes := cutsClip(t, 24, map[int]byte{11: 255})
	clip := func(path, frames string) string {
		t.Helper()
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-content_light:v:0", testHDR10LightLevel, "-i", scenes,
			"-vf", "trim="+frames+",setpts=PTS-STARTPTS,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le",
			"-c:v", "ffv1", path).CombinedOutput(); err != nil {
			t.Fatalf("failed to create %s: %s\n%s", path, err, output)
		}
		args := []string{path, "--edit", "track:v1"}
		for _, value := range []string{"red-x=0.68", "red-y=0.32", "green-x=0.265", "green-y=0.69", "blue-x=0.15", "blue-y=0.06"} {
			args = append(args, "-s", "chromaticity-coordinates-"+value)
		}
		if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVPropEdit, append(args, "-s", "white-coordinates-x=0.3127", "-s", "white-coordinates-y=0.329")...).CombinedOutput(); err != nil {
			t.Fatalf("%s\n%s", err, output)
		}
		return path
	}
	dir, segments := t.TempDir(), t.TempDir()
	file := clip(filepath.Join(dir, "part.mkv"), "end_frame=24")
	source := testFileHDRSideData(t, ctx, file)
	if display := source.MasteringDisplay; display.None() || display.HasLuminance || source.LightLevel.None() {
		t.Fatalf("the clip declares %+v, want the primaries of a mastering display alone and a light level", source)
	}
	clip(filepath.Join(segments, "seg_01.mkv"), "end_frame=12")
	clip(filepath.Join(segments, "seg_02.mkv"), "start_frame=12")
	const says = " declares the primaries of its mastering display and not its luminances, which an AV1 stream has no way to say: the output declares no mastering display."
	for name, input := range map[string][]string{"a file": {file}, "a directory": {"--" + originalFileFlagName, file, segments}} {
		work := t.TempDir()
		output := filepath.Join(work, "output.mkv")
		args := append([]string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.AV1EncoderSVTAV1),
			"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test", "--" + tmpDirFlagName, work}, input...)
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, output)...)
		if err != nil {
			t.Errorf("%s: want it encoded, got %s\n%s", name, err, log)
			continue
		}
		before, after, said := strings.Cut(log, says)
		if !said || strings.Contains(after, says) || strings.Contains(before, "Starting search") || strings.Contains(before, "Detecting scenes") || !strings.Contains(after, "Starting search") {
			t.Errorf("%s: want %q said once, before the search, got\n%s", name, says, log)
		}
		keyframes, err := ffmpeg.KeyframesHDRSideData(ctx, ffmpeg.KeyframesHDRSideDataConfig{Path: output, Codec: ffmpeg.CodecVideoAV1})
		if err != nil || len(keyframes) != 2 {
			t.Errorf("%s: want a keyframe per segment, 2, got %d (%v)", name, len(keyframes), err)
		}
		for _, keyframe := range keyframes {
			if !keyframe.Data.MasteringDisplay.None() || !keyframe.Data.LightLevel.Equal(source.LightLevel) {
				t.Errorf("%s: the keyframe at %s: want no mastering display and the light level %s, got %s and %s", name, keyframe.Time, source.LightLevel,
					keyframe.Data.MasteringDisplay, keyframe.Data.LightLevel)
			}
		}
		if declared := testFileHDRSideData(t, ctx, output); !declared.MasteringDisplay.None() || !declared.LightLevel.Equal(source.LightLevel) {
			t.Errorf("%s: want no mastering display and the light level %s in the output, got %+v", name, source.LightLevel, declared)
		}
		if !strings.Contains(log, "Read every keyframe's mastering display and light level") {
			t.Errorf("%s: want the output's bitstream read by the end check, got\n%s", name, log)
		}
		for line := range strings.SplitSeq(after, "\n") {
			if strings.Contains(line, "WARNING: output") || strings.Contains(line, "HDR metadata") {
				t.Errorf("%s: want nothing said of the output's metadata, got %q", name, line)
			}
		}
	}
}

// checkNVEncLookahead requires every command line of encoder, an NVENC one, in an encode --debug log (its
// "Encode with:" lines) to give -rc-lookahead 32 once, that of the encoder's trial included, and the log
// to hold at least one such line of a segment.
func checkNVEncLookahead(t *testing.T, encoder ffmpeg.Encoder, what, log string) {
	t.Helper()
	encodes := 0
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, "Encode with:") || !strings.Contains(line, " "+string(encoder)+" ") {
			continue
		}
		if !strings.Contains(line, "encode-trial-") {
			encodes++
		}
		if strings.Count(line, " -rc-lookahead ") != 1 || !strings.Contains(line, " -rc-lookahead 32 ") {
			t.Errorf("%s: want -rc-lookahead 32 once, got\n%s", what, line)
		}
	}
	if encodes == 0 {
		t.Errorf("%s: want the %s command lines in the log, got none in\n%s", what, encoder, log)
	}
}

// TestMasterAndSplitTakeHDR runs master and split --list-scenes for real on a clip declaring the PQ
// transfer (the network replaced by brightnessScorer in split's child): both end with status 0,
// master writing its master declaring that transfer, split finding the clip's one scene, and neither
// says anything of HDR. They compute no VMAF: the refusal of an HDR source is encode's alone, and
// checkSourceVideo, which they share with encode, does not make it.
func TestMasterAndSplitTakeHDR(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testClipTransfer(t, ctx, dir, "pq.mkv", "smpte2084")
	master := filepath.Join(dir, "master.mkv")
	log, err := runSptenc(t, nil, "master", clip, master)
	if err != nil {
		t.Fatalf("master: want the PQ clip taken, got %s\n%s", err, log)
	}
	if strings.Contains(log, "an HDR one") {
		t.Errorf("master: want nothing said of HDR, got\n%s", log)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: master})
	if err != nil {
		t.Fatalf("failed to probe the master: %s", err)
	}
	if video := stats.VideoTrack(); video == nil || video.ColorTransfer != "smpte2084" {
		t.Errorf("master: want the master declaring the smpte2084 transfer, got %+v", video)
	}
	log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", "--"+listScenesFlagName, clip)
	if err != nil {
		t.Fatalf("split: want the PQ clip taken, got %s\n%s", err, log)
	}
	if !strings.Contains(log, "\tDetected 1 scene in ") || strings.Contains(log, "an HDR one") {
		t.Errorf("split: want its one scene detected and nothing said of HDR, got\n%s", log)
	}
}

// TestVMAFWarnsOfHDR runs vmaf for real on HDR files it scores with an SDR model: a PQ file against
// an SDR one, two HLG files, and two PQ files with vmaf_v1.0.16_3d0h forced. Each run ends with status
// 0, the score printed, the model of the run the SDR one, and the warning of HDR pictures printed
// once and first, no other warning saying what the score is worth; the banding of the PQ files is
// read with the PQ transfer, the warning then not speaking of it, where the others' is.
func TestVMAFWarnsOfHDR(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// what vmaf needs, and nothing more: ffmpeg and ffprobe (testClipTransfer skips without them) and
	// a libvmaf scoring with the model it selects for the clips
	pq := testClipTransfer(t, ctx, dir, "pq.mkv", "smpte2084")
	if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelFHD,
		Measures: ffmpeg.VMAFMeasures{Fidelity: true}, ReportDir: t.TempDir()}); err != nil {
		t.Skipf("libvmaf can not score with %s: %s", ffmpeg.VMAFModelFHD, err)
	}
	hlg := testClipTransfer(t, ctx, dir, "hlg.mkv", "arib-std-b67")
	sdr := testClipTransfer(t, ctx, dir, "sdr.mkv", "bt709")
	const (
		sdrModel = "vmaf_v1.0.16_3d0h is an SDR model, whose scores on HDR pictures are not meaningful"
		banding  = ", and the banding CAMBI measures is not meaningful either, CAMBI reading the pictures with the transfer of SDR ones"
		verdict  = ". They are computed and printed all the same (see MANUAL.md, HDR sources)"
	)
	for _, tc := range []struct {
		name                 string
		args                 []string
		reference, distorted string
		warning              string
		modelLine            string
	}{
		{"a PQ file against an SDR one", nil, pq, sdr,
			"WARNING: the reference declares the smpte2084 transfer (PQ), an HDR one: " + sdrModel + banding + verdict,
			"VMAF model vmaf_v1.0.16_3d0h selected for the 192p source"},
		{"HLG files", nil, hlg, hlg,
			"WARNING: the reference and the distorted video declare the arib-std-b67 transfer (HLG), an HDR one: " + sdrModel + banding + verdict,
			"VMAF model vmaf_v1.0.16_3d0h selected for the 192p source"},
		{"PQ files, an SDR model forced", []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelFHD)}, pq, pq,
			"WARNING: the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: " + sdrModel + verdict,
			"VMAF model vmaf_v1.0.16_3d0h forced by --" + vmafModelFlagName},
	} {
		args := append(append([]string{"vmaf", "--" + tmpDirFlagName, t.TempDir()}, tc.args...), tc.reference, tc.distorted)
		log, err := runSptenc(t, nil, args...)
		if err != nil {
			t.Errorf("%s: want the files scored, got %s\n%s", tc.name, err, log)
			continue
		}
		if !strings.Contains(log, tc.modelLine) {
			t.Errorf("%s: want %q in:\n%s", tc.name, tc.modelLine, log)
		}
		if n := strings.Count(log, tc.warning+"\n"); n != 1 {
			t.Errorf("%s: want the warning of HDR pictures once,\n%s\ngot it %d times in:\n%s", tc.name, tc.warning, n, log)
		}
		if first := strings.Index(log, "WARNING:"); first != strings.Index(log, tc.warning) {
			t.Errorf("%s: want the warning of HDR pictures first in:\n%s", tc.name, log)
		}
		if strings.Contains(log, "means little") || strings.Contains(log, "Colors: libvmaf converts") {
			t.Errorf("%s: want no other verdict on the score and no line of an HDR model in:\n%s", tc.name, log)
		}
		if !strings.Contains(log, "Harmonic Mean") || !strings.Contains(log, "VMAF computed in") {
			t.Errorf("%s: want the score printed, got:\n%s", tc.name, log)
		}
	}
}

// TestVMAFScoresPQFiles runs vmaf for real on two files declaring the PQ transfer, the distorted video
// the very pictures of the reference declaring the smpte432 primaries. With an ffmpeg whose libvmaf
// has the HDR models, they are scored with hdr_vmaf_v1.1.8_3d0h, the model of the reference's height,
// set up before the frames are counted: no warning of HDR pictures, the line saying libvmaf converts
// each file from the colors it declares, the primaries that differ warned of, and the distorted video
// scored from its own primaries, below 100 (under the reference's it scores 100); the same pictures
// declaring the reference's primaries score 100, and so do they declaring no transfer, as the
// distorted video or as the reference: the transfer the other file declares is taken, and said so.
// The banding of the two files is read with the PQ transfer, the command of its pass printed with
// debug holding it. Without them, the run is refused before the frames are counted, naming the
// reference and not a source, with what the HDR models need of ffmpeg for HDR files and the way out
// of forcing an SDR model, a file declaring no transfer against a PQ one included.
func TestVMAFScoresPQFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reference := testClipTransfer(t, ctx, dir, "reference.mkv", "smpte2084")
	hdr := hdrModels(t)
	other := testSegmentDeclaring(t, ctx, dir, "smpte432.mkv",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=smpte432:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	// the pictures of the reference declaring its primaries and matrix and no transfer
	noTransfer := testSegmentDeclaring(t, ctx, dir, "notransfer.mkv",
		"testsrc2=size=320x192:rate=24:duration=0.5,setparams=color_primaries=bt2020:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	if stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: noTransfer}); err != nil {
		t.Fatalf("failed to probe %s: %s", noTransfer, err)
	} else if video := stats.VideoTrack(); video == nil || declaredColors(video).Transfer != "" || video.ColorPrimaries != "bt2020" {
		t.Fatalf("%s should declare BT.2020's primaries and no transfer: %+v", noTransfer, video)
	}
	run := func(reference, distorted string) (string, error) {
		return runSptenc(t, nil, "--"+debugFlagName, "vmaf", "--"+tmpDirFlagName, t.TempDir(), reference, distorted)
	}
	if !hdr.runs {
		for _, files := range [][2]string{{reference, other}, {reference, noTransfer}, {noTransfer, reference}} {
			log, err := run(files[0], files[1])
			want := "FATAL ERROR: the VMAF model hdr_vmaf_v1.1.8_3d0h can not score the reference: " + hdr.refusal + ": HDR files need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, " +
				"whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR files work with this ffmpeg\n"
			way := "\nThe files can be scored with an SDR model all the same, whose scores on HDR pictures are not meaningful: --" + vmafModelFlagName + " vmaf_v1.0.16_3d0h\n"
			if err == nil || !strings.Contains(log, want) || !strings.Contains(log, way) {
				t.Errorf("an ffmpeg that can not run the HDR models, %s against %s: want the run refused with\n%s\nand\n%s\ngot %v\n%s",
					filepath.Base(files[0]), filepath.Base(files[1]), want, way, err, log)
			}
			if strings.Contains(log, "Counting the frames") {
				t.Errorf("want the refusal before the frames are counted:\n%s", log)
			}
		}
		return
	}
	harmonicMean := func(log string) string {
		// the row of the fidelity table: its seventh column is the harmonic mean
		lines := strings.Split(log, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "Fidelity:") && i+3 < len(lines) {
				if fields := strings.Split(lines[i+3], "│"); len(fields) == 9 {
					return strings.TrimSpace(fields[6])
				}
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name, reference, distorted string
		primaries                  bool   // the distorted video declares other primaries
		taken                      string // the warning of the transfer taken from the other file
	}{
		{"the same colors", reference, reference, false, ""},
		{"other primaries", reference, other, true, ""},
		{"a distorted video declaring no transfer", reference, noTransfer, false,
			"WARNING: the distorted video declares no transfer, where the reference declares smpte2084: libvmaf is told it declares the same, converting each file from the colors it declares."},
		{"a reference declaring no transfer", noTransfer, reference, false,
			"WARNING: the reference declares no transfer, where the distorted video declares smpte2084: libvmaf is told it declares the same, converting each file from the colors it declares."},
	} {
		log, err := run(tc.reference, tc.distorted)
		if err != nil {
			t.Errorf("%s: want the files scored, got %s\n%s", tc.name, err, log)
			continue
		}
		for _, want := range []string{
			"VMAF model hdr_vmaf_v1.1.8_3d0h selected for the 192p source",
			"Colors: libvmaf converts each file from the range, primaries, transfer and matrix it declares, for the HDR model hdr_vmaf_v1.1.8_3d0h (see MANUAL.md, HDR sources)\n",
		} {
			if !strings.Contains(log, want) {
				t.Errorf("%s: want %q in:\n%s", tc.name, want, log)
			}
		}
		if setUp, counted := strings.Index(log, "Scoring fidelity"), strings.Index(log, "Counting the frames of the reference file"); setUp < 0 || setUp > counted {
			t.Errorf("%s: want the model set up before the frames are counted:\n%s", tc.name, log)
		}
		if strings.Contains(log, "an HDR one") || strings.Contains(log, "is an SDR model") || strings.Contains(log, "colorspace filter") {
			t.Errorf("%s: want no warning of HDR pictures in:\n%s", tc.name, log)
		}
		const differ = "WARNING: the reference declares bt2020 primaries, the distorted video smpte432 primaries: libvmaf converts each file from the primaries it declares before the HDR model compares them, which is right if both declare them truly"
		// libvmaf pools twelve frames of 100 into a harmonic mean of 100.00000000000001
		mean, parseErr := strconv.ParseFloat(harmonicMean(log), 64)
		switch {
		case parseErr != nil:
			t.Errorf("%s: want the harmonic mean of fidelity printed: %s in:\n%s", tc.name, parseErr, log)
		case tc.primaries && (!strings.Contains(log, differ) || mean > 99):
			t.Errorf("%s: want the primaries warned of and a score below 99, got %v in:\n%s", tc.name, mean, log)
		case !tc.primaries && tc.taken == "" && (strings.Contains(log, "WARNING:") || math.Abs(mean-100) > 1e-9):
			t.Errorf("%s: want no warning and a score of 100, got %v in:\n%s", tc.name, mean, log)
		case tc.taken != "" && (strings.Count(log, "WARNING:") != 1 || !strings.Contains(log, tc.taken) || math.Abs(mean-100) > 1e-9):
			t.Errorf("%s: want the transfer taken from the other file said, no other warning and a score of 100, got %v in:\n%s", tc.name, mean, log)
		}
		// the banding of PQ files read with the PQ transfer: the pass measuring it alone (no model)
		var banding []string
		for _, line := range strings.Split(log, "\n") {
			if strings.HasPrefix(line, "DEBUG: Compute VMAF with: ") && strings.Contains(line, "libvmaf=model=:feature=name=cambi") {
				banding = append(banding, line)
			}
		}
		if len(banding) != 1 || !strings.Contains(banding[0], "cambi_eotf=pq") {
			t.Errorf("%s: want one banding pass reading the PQ transfer (cambi_eotf=pq), got %q in:\n%s", tc.name, banding, log)
		}
	}
}

// TestVMAFRefusesTheDistortedColors runs vmaf for real with hdr_vmaf_v1.1.8_3d0h forced on a PQ
// reference and a distorted video declaring the HLG transfer, which libvmaf does not take: the run is
// refused naming the distorted video and its transfer before the frames are counted, where the model
// probed on the reference's colors alone left it to fail once both files were decoded. The HLG file
// as the reference is refused naming the reference. Neither refusal calls the file a source. It
// skips without the HDR models.
func TestVMAFRefusesTheDistortedColors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reference := testClipTransfer(t, ctx, dir, "reference.mkv", "smpte2084")
	needsHDRModels(t)
	hlg := testClipTransfer(t, ctx, dir, "hlg.mkv", "arib-std-b67")
	for _, tc := range []struct{ reference, distorted, want string }{
		{reference, hlg, "FATAL ERROR: the VMAF model hdr_vmaf_v1.1.8_3d0h can not score the distorted video: libvmaf does not take the transfer (arib-std-b67) the distorted video declares, which the HDR model converts its pictures from\n"},
		{hlg, reference, "FATAL ERROR: the VMAF model hdr_vmaf_v1.1.8_3d0h can not score the reference: libvmaf does not take the transfer (arib-std-b67) the reference declares, which the HDR model converts its pictures from\n"},
	} {
		log, err := runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), "--"+vmafModelFlagName, string(ffmpeg.VMAFModelHDRFHD), tc.reference, tc.distorted)
		if err == nil || !strings.Contains(log, tc.want) {
			t.Errorf("want the run refused with\n%s\ngot %v\n%s", tc.want, err, log)
		}
		if strings.Contains(log, "Counting the frames") || strings.Contains(log, "this source") || strings.Contains(log, "HDR sources need") {
			t.Errorf("want the refusal before the frames are counted, calling no file a source:\n%s", log)
		}
	}
}

// TestVMAFHDRModelOnOtherPictures runs vmaf for real with hdr_vmaf_v1.1.8_3d0h forced on files that
// are not both PQ ones: the run reads their banding with the transfer of SDR pictures, so a PQ file
// against an SDR one has the warning of the HDR model say that the banding is not meaningful either,
// where two SDR files, which that transfer reads right, have it say nothing of the banding. It skips
// without the HDR models.
func TestVMAFHDRModelOnOtherPictures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pq := testClipTransfer(t, ctx, dir, "pq.mkv", "smpte2084")
	needsHDRModels(t)
	sdr := testClipTransfer(t, ctx, dir, "sdr.mkv", "bt709")
	const (
		model   = "WARNING: hdr_vmaf_v1.1.8_3d0h is an HDR model, made for pictures coded with the PQ transfer, and "
		worth   = ": libvmaf scores them all the same, converting each file from the colors it declares, a score whose worth is not known"
		banding = ", and the banding CAMBI measures is not meaningful either, CAMBI reading the pictures with the transfer of SDR ones"
		manual  = " (see MANUAL.md, HDR sources)\n"
	)
	for _, tc := range []struct {
		name, reference, distorted, warning string
	}{
		{"a PQ file against an SDR one", pq, sdr, model + "the distorted video declares the bt709 transfer" + worth + banding + manual},
		{"SDR files", sdr, sdr, model + "the reference and the distorted video declare the bt709 transfer" + worth + manual},
	} {
		log, err := runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), "--"+vmafModelFlagName, string(ffmpeg.VMAFModelHDRFHD), tc.reference, tc.distorted)
		if err != nil {
			t.Errorf("%s: want the files scored, got %s\n%s", tc.name, err, log)
			continue
		}
		if !strings.Contains(log, tc.warning) || strings.Count(log, "banding CAMBI measures") != strings.Count(tc.warning, "banding CAMBI measures") {
			t.Errorf("%s: want\n%s\nand nothing else of the banding's meaning in:\n%s", tc.name, tc.warning, log)
		}
		if !strings.Contains(log, "Banding added") {
			t.Errorf("%s: want the banding measured and printed in:\n%s", tc.name, log)
		}
	}
}

// TestVMAFSDROrder runs vmaf for real on two SDR files, with debug: the model is set up once the
// reference's frames are counted and before the distorted video's, and nothing is said of an HDR
// model. Each file is probed once, its ffprobe command printed once, right after the line announcing
// the count of its frames: so it is when the files declare no transfer, the distorted video then
// probed before the counts, a PQ one making an HDR run. The runs of ffprobe are counted through a
// fake recording them (see aliasFFmpeg): one probe of each file for its count, then the VMAF pass's
// own probe of each input (ffmpeg.VMAFCompute, the distorted video first, printing nothing), where the
// probes made to read the transfers ran beside the counts' own.
func TestVMAFSDROrder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reference := testClipTransfer(t, ctx, dir, "reference.mkv", "bt709")
	if _, err := ffmpeg.VMAFProbe(ctx, ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelFHD,
		Measures: ffmpeg.VMAFMeasures{Fidelity: true}, ReportDir: t.TempDir()}); err != nil {
		t.Skipf("libvmaf can not score with %s: %s", ffmpeg.VMAFModelFHD, err)
	}
	noTransfer := testSegmentDeclaring(t, ctx, dir, "notransfer.mkv", "testsrc2=size=320x192:rate=24:duration=0.5",
		"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	const probe = "DEBUG: Extract input file metadata: "
	_, fakes, calls := aliasFFmpeg(t)
	for _, files := range [][2]string{{reference, reference}, {noTransfer, noTransfer}} {
		if err := os.Remove(calls); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		cmd := sptencCommand(t.Context(), []string{"PATH=" + fakes + string(os.PathListSeparator) + os.Getenv("PATH")},
			"--"+debugFlagName, "vmaf", "--"+tmpDirFlagName, t.TempDir(), files[0], files[1])
		cmd.Dir = fakes
		output, err := cmd.CombinedOutput()
		log := string(output)
		if err != nil {
			t.Fatalf("want the files scored, got %s\n%s", err, log)
		}
		name, distorted := filepath.Base(files[0]), filepath.Base(files[1])
		recorded, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		var probes []string
		for line := range strings.SplitSeq(string(recorded), "\n") {
			if strings.HasPrefix(line, "ffprobe ") && strings.Contains(line, "-show_streams") {
				probes = append(probes, filepath.Base(line[strings.LastIndex(line, " ")+1:]))
			}
		}
		if want := []string{name, distorted, distorted, name}; !slices.Equal(probes, want) {
			t.Errorf("%s: want ffprobe run once on each file for its count, then once by the VMAF pass, %q, got %q", name, want, probes)
		}
		var last int
		for _, line := range []string{
			"Computing VMAF of " + distorted + " against " + name + "\n",
			"Counting the frames of the reference file...\n" + probe,
			"\tCounted 12 ffv1 frames in ",
			"VMAF model vmaf_v1.0.16_3d0h selected for the 192p source",
			"Scoring fidelity: the score of vmaf_v1.0.16_3d0h with its banding feature (CAMBI) set to zero, 100 for the source against itself",
			"Counting the frames of the distorted file...\n" + probe,
			"\tCounted 12 ffv1 frames in ",
			"Computing VMAF...\n",
		} {
			at := strings.Index(log[last:], line)
			if at < 0 {
				t.Fatalf("%s: want %q after the line before it in:\n%s", name, line, log)
			}
			last += at + len(line)
		}
		// each line once: the model set up once, after the reference is counted; each file
		// probed once, by the line after the one announcing its count
		for _, line := range []string{"Counting the frames of the reference file...\n", "VMAF model ", "Scoring fidelity: "} {
			if n := strings.Count(log, line); n != 1 {
				t.Errorf("%s: want %q once, got %d in:\n%s", name, line, n, log)
			}
		}
		lines := strings.Split(log, "\n")
		var probed []string
		for i, line := range lines {
			if strings.HasPrefix(line, probe) {
				probed = append(probed, lines[i-1]+" / "+filepath.Base(strings.Trim(line[strings.LastIndex(line, " "):], " '")))
			}
		}
		if want := []string{"Counting the frames of the reference file... / " + name, "Counting the frames of the distorted file... / " + distorted}; !slices.Equal(probed, want) {
			t.Errorf("%s: want each file probed once, by the line after its count's, %q, got %q in:\n%s", name, want, probed, log)
		}
		if strings.Contains(log, "WARNING:") || strings.Contains(log, "Colors:") || strings.Contains(log, "hdr_vmaf") {
			t.Errorf("%s: want nothing said of colors nor of an HDR model in:\n%s", name, log)
		}
	}
}

// TestVMAFLeavesNoEmptyTemporaryDirectory runs vmaf for real on files it refuses, a reference of 24
// frames against a distorted file of 6: nothing is written in its temporary directory before the
// VMAF pass, so the run removes it for being empty and says nothing of it, where it printed that
// the directory was left for inspection and sent the user to look at nothing.
func TestVMAFLeavesNoEmptyTemporaryDirectory(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	clip := func(name, duration string) string {
		return testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=320x192:rate=24:duration="+duration,
			"-pix_fmt", "yuv420p10le", "-c:v", "ffv1")
	}
	reference, distorted := clip("reference.mkv", "1"), clip("distorted.mkv", "0.25")
	work := t.TempDir()
	log, err := runSptenc(t, nil, "--"+debugFlagName, "vmaf", "--"+tmpDirFlagName, work, reference, distorted)
	if err == nil {
		t.Fatalf("expected the files refused, the run completed\n%s", log)
	}
	if want := "frame count mismatch: reference has 24 frames, distorted has 6 frames"; !strings.Contains(log, want) {
		t.Fatalf("expected %q in:\n%s", want, log)
	}
	if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
		t.Errorf("nothing was written, expected no %q in:\n%s", left, log)
	}
	if dirs, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(dirs) != 0 {
		t.Errorf("nothing was written, expected no temporary directory left, got %v (%v)", dirs, globErr)
	}
}

// TestSourceYUVMatrix parses the RGB matrix flag for real: the matrix an RGB source is converted
// with, from its primaries or the flag, the refusal of primaries calling for none, and nothing for a
// source that is not RGB.
func TestSourceYUVMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, pixFmt, primaries string
		args                    []string
		want                    ffmpeg.YUVMatrix
		refused                 bool
		says                    string
	}{
		{"YUV", "yuv420p10le", "bt709", nil, "", false, ""},
		{"YUV, flag set", "yuv420p", "bt709", []string{"--rgb-matrix", "bt2020nc"}, "", false,
			"WARNING: --rgb-matrix has no effect: the source is not RGB (yuv420p)"},
		{"RGB, BT.709 primaries", "gbrp16le", "bt709", nil, ffmpeg.YUVMatrixBT709, false,
			"RGB source (gbrp16le): converted to YUV with the bt709 matrix of its bt709 primaries"},
		{"RGB, BT.2020 primaries", "gbrp10le", "bt2020", nil, ffmpeg.YUVMatrixBT2020NC, false,
			"with the bt2020nc matrix of its bt2020 primaries"},
		{"RGB, no primaries", "rgb48le", "", nil, "", true, ""},
		{"RGB, unknown primaries", "bgr0", "unknown", nil, "", true, ""},
		{"RGB, SD primaries", "gbrp", "smpte170m", nil, "", true, ""},
		{"RGB, no primaries, flag set", "gbrp", "", []string{"--rgb-matrix", "bt470bg"}, ffmpeg.YUVMatrixBT601, false,
			"with the bt470bg matrix forced by --rgb-matrix"},
		{"RGB, flag over the primaries", "gbrp16le", "bt709", []string{"--rgb-matrix", "bt2020nc"}, ffmpeg.YUVMatrixBT2020NC, false,
			"with the bt2020nc matrix forced by --rgb-matrix"},
	} {
		var (
			matrix ffmpeg.YUVMatrix
			out    strings.Builder
		)
		cmd := &cli.Command{
			Name:  "test",
			Flags: []cli.Flag{rgbMatrixFlag("")},
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				matrix, err = sourceYUVMatrix(cmd, &out, &ffmpeg.FFProbeBinaryStream{PixFmt: tc.pixFmt, ColorPrimaries: tc.primaries})
				return
			},
		}
		err := cmd.Run(context.Background(), append([]string{"test"}, tc.args...))
		switch {
		case tc.refused && err == nil:
			t.Errorf("%s: should be refused, got the %q matrix", tc.name, matrix)
		case tc.refused && !strings.Contains(err.Error(), "--rgb-matrix"):
			t.Errorf("%s: the refusal should point to --rgb-matrix: %s", tc.name, err)
		case !tc.refused && err != nil:
			t.Errorf("%s: %s", tc.name, err)
		case matrix != tc.want:
			t.Errorf("%s: want the %q matrix, got %q", tc.name, tc.want, matrix)
		case tc.says == "" && out.Len() > 0:
			t.Errorf("%s: unexpected output %q", tc.name, out.String())
		case !strings.Contains(out.String(), tc.says):
			t.Errorf("%s: expected %q in %q", tc.name, tc.says, out.String())
		}
	}
	// a value the flag does not take
	cmd := &cli.Command{Name: "test", Flags: []cli.Flag{rgbMatrixFlag("")}, Writer: io.Discard, ErrWriter: io.Discard,
		Action: func(context.Context, *cli.Command) error { return nil }}
	if err := cmd.Run(context.Background(), []string{"test", "--rgb-matrix", "gbr"}); err == nil {
		t.Error("--rgb-matrix gbr should be refused")
	}
}

// TestPlanVMAFColors parses the RGB matrix flag of the vmaf command for real, and checks how its
// inputs are brought to the same colors: the matrix of each RGB input, the filter bringing the
// reference to the colors of the distorted video, and what is said; with an HDR model, no filter,
// the colors each input is relabelled and probed with, each its own, a color one does not declare
// taken from the other and refused where neither does, the line saying libvmaf converts each file,
// and a model made for PQ pictures given others warned of first.
func TestPlanVMAFColors(t *testing.T) {
	stream := func(pixFmt, matrix, colorRange, primaries, transfer string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{PixFmt: pixFmt, ColorSpace: matrix, ColorRange: colorRange,
			ColorPrimaries: primaries, ColorTransfer: transfer}
	}
	yuv709 := stream("yuv420p10le", "bt709", "tv", "bt709", "bt709")
	located := func(video *ffmpeg.FFProbeBinaryStream, location string) *ffmpeg.FFProbeBinaryStream {
		copied := *video
		copied.ChromaLocation = location
		return &copied
	}
	rgb709 := stream("gbrp16le", "gbr", "pc", "bt709", "bt709")
	pq := stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "smpte2084")
	pqRelabel := ffmpeg.VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	pqTags := ffmpeg.VMAFColors{Range: "tv", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	// what the warning of HDR pictures says of the score with the model of the cases, which measure
	// banding unless they say otherwise, the one verdict on it when either file declares an HDR
	// transfer: no other warning says what the score is worth then. hdrWarningEnd ends every form of
	// that warning, whatever the model and the banding
	const (
		hdrVerdict    = "vmaf_v1.0.16_3d0h is an SDR model, whose scores on HDR pictures are not meaningful, and the banding CAMBI measures is not meaningful either, CAMBI reading the pictures with the transfer of SDR ones. They are computed and printed all the same (see MANUAL.md, HDR sources)"
		hdrWarningEnd = ". They are computed and printed all the same (see MANUAL.md, HDR sources)"
	)
	for _, tc := range []struct {
		name                                 string
		reference, distorted                 *ffmpeg.FFProbeBinaryStream
		args                                 []string
		referenceRGBToYUV, distortedRGBToYUV ffmpeg.YUVMatrix
		filter                               string // empty: none, else the exact filter
		says                                 []string
		never                                []string // said by no warning
		refusal                              string
		model                                ffmpeg.VMAFModel // empty: vmaf_v1.0.16_3d0h
		noBanding                            bool             // the run measures no banding with the transfer of SDR pictures
		hdrModel                             bool             // the model is an HDR one
		quiet                                bool             // no warning, whatever is said
		// with an HDR model: the relabel of each input, and the colors of its probes
		referenceRelabel, distortedRelabel ffmpeg.VMAFRelabel
		referenceTags, distortedTags       ffmpeg.VMAFColors
	}{
		{name: "same colors", reference: yuv709, distorted: yuv709},
		{name: "YUV inputs, flag set", reference: yuv709, distorted: yuv709, args: []string{"--rgb-matrix", "bt709"},
			says: []string{"--rgb-matrix has no effect: neither the reference (yuv420p10le) nor the distorted video (yuv420p10le) is RGB"}},
		{name: "RGB reference, the matrix of the distorted video", reference: rgb709, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt709", "bt709"),
			referenceRGBToYUV: ffmpeg.YUVMatrixBT2020NC,
			says:              []string{"RGB reference (gbrp16le): converted to YUV with the bt2020nc matrix declared by the distorted video"}},
		{name: "RGB reference without primaries, the matrix of the distorted video", reference: stream("rgb48le", "", "", "", ""), distorted: yuv709,
			referenceRGBToYUV: ffmpeg.YUVMatrixBT709,
			says:              []string{"the reference declares no primaries or transfer, where the distorted video declares bt709 and bt709"}},
		{name: "RGB reference without primaries, nor a matrix from the distorted video", reference: stream("rgb48le", "", "", "", ""),
			distorted: stream("yuv420p", "", "", "", ""), refusal: "the reference is RGB (rgb48le) with unknown primaries"},
		{name: "RGB distorted video, the matrix of the reference", reference: stream("yuv420p10le", "smpte170m", "tv", "smpte170m", "smpte170m"),
			distorted: stream("gbrp10le", "", "", "smpte170m", "smpte170m"), distortedRGBToYUV: ffmpeg.YUVMatrixBT601,
			says: []string{"RGB distorted video (gbrp10le): converted to YUV with the bt470bg matrix declared by the reference"}},
		{name: "RGB inputs", reference: rgb709, distorted: rgb709, referenceRGBToYUV: ffmpeg.YUVMatrixBT709, distortedRGBToYUV: ffmpeg.YUVMatrixBT709},
		{name: "RGB inputs, flag set", reference: rgb709, distorted: rgb709, args: []string{"--rgb-matrix", "bt2020nc"},
			referenceRGBToYUV: ffmpeg.YUVMatrixBT2020NC, distortedRGBToYUV: ffmpeg.YUVMatrixBT2020NC},
		{name: "matrices", reference: yuv709, distorted: stream("yuv420p10le", "smpte170m", "tv", "bt709", "bt709"),
			filter: "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=bt709:trc=bt709",
			says:   []string{"the reference declares the bt709 matrix, the distorted video the smpte170m matrix: the reference is converted into the matrix of the distorted video"}},
		{name: "the same matrix and transfer under other names", reference: stream("yuv420p", "bt470bg", "tv", "bt709", "bt709"),
			distorted: stream("yuv420p", "smpte170m", "tv", "bt709", "bt2020-10")},
		{name: "primaries and matrices", reference: yuv709, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "bt709"),
			filter: "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=bt2020nc:range=tv:primaries=bt2020:trc=bt709",
			says: []string{"converted into the matrix of the distorted video",
				"the reference declares bt709 primaries, the distorted video bt2020 primaries: the reference is converted into the primaries of the distorted video with ffmpeg's colorspace filter, an indication only"}},
		{name: "HDR against SDR", reference: pq, distorted: yuv709,
			says: []string{"the reference declares the smpte2084 transfer (PQ), an HDR one: " + hdrVerdict,
				"the reference declares the smpte2084 transfer, the distorted video the bt709 transfer: bringing an HDR picture to another takes tone mapping, which sptenc does not do, VMAF compares the pictures as they are\n",
				"the reference declares the bt2020nc matrix, the distorted video the bt709 matrix: their transfers can not be brought together, so neither can the rest, VMAF compares the pictures as they are\n",
				"the reference declares bt2020 primaries, the distorted video bt709 primaries: their transfers can not be brought together"}},
		{name: "SDR against HDR", reference: yuv709, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "arib-std-b67"),
			says: []string{"the distorted video declares the arib-std-b67 transfer (HLG), an HDR one: " + hdrVerdict}},
		{name: "HDR files", reference: pq, distorted: pq,
			says: []string{"the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: " + hdrVerdict}},
		{name: "HDR files of two transfers", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "arib-std-b67"),
			says: []string{"the reference declares the smpte2084 transfer (PQ) and the distorted video the arib-std-b67 transfer (HLG), HDR ones: " + hdrVerdict,
				"the reference declares the smpte2084 transfer, the distorted video the arib-std-b67 transfer: bringing an HDR picture to another takes tone mapping"}},
		{name: "HDR against a file declaring no transfer", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", ""),
			says: []string{"the reference declares the smpte2084 transfer (PQ), an HDR one: " + hdrVerdict,
				"the distorted video declares no transfer, where the reference declares smpte2084"}},
		{name: "HDR files, a v0 model measuring no banding", reference: pq, distorted: pq, model: ffmpeg.VMAFModelV0FHD, noBanding: true,
			says: []string{"the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: vmaf_v0.6.1 is an SDR model, whose scores on HDR pictures are not meaningful. They are computed"}},
		{name: "HDR files, a model sptenc does not know", reference: pq, distorted: pq, model: "hdr_vmaf_v1.1.9_3d0h",
			says: []string{"the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: sptenc does not know hdr_vmaf_v1.1.9_3d0h: an SDR model scores HDR pictures as if they were SDR, a result that is not meaningful, which only a model made for them avoids, and the banding CAMBI measures is not meaningful either"}},
		{name: "HDR files, an SDR model forced, the banding read with the PQ transfer", reference: pq, distorted: pq, noBanding: true,
			says:  []string{"the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: vmaf_v1.0.16_3d0h is an SDR model, whose scores on HDR pictures are not meaningful. They are computed"},
			never: []string{"banding"}},
		{name: "HDR files, an HDR model", reference: pq, distorted: pq, model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:  []string{"Colors: libvmaf converts each file from the range, primaries, transfer and matrix it declares, for the HDR model hdr_vmaf_v1.1.8_3d0h (see MANUAL.md, HDR sources)"},
			never: []string{"an HDR one", "is an SDR model"}, quiet: true,
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags, distortedTags: pqTags},
		{name: "HDR files, an HDR model, other primaries", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "tv", "smpte432", "smpte2084"),
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says: []string{"Colors: libvmaf converts each file",
				"the reference declares bt2020 primaries, the distorted video smpte432 primaries: libvmaf converts each file from the primaries it declares before the HDR model compares them, which is right if both declare them truly"},
			never:            []string{"an HDR one", "colorspace filter"},
			referenceRelabel: pqRelabel, distortedRelabel: ffmpeg.VMAFRelabel{Primaries: "smpte432", Transfer: "smpte2084", Matrix: "bt2020nc"},
			referenceTags: pqTags, distortedTags: ffmpeg.VMAFColors{Range: "tv", Primaries: "smpte432", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		{name: "HDR files, an HDR model, ranges", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "pc", "bt2020", "smpte2084"),
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:             []string{"the reference declares the tv color range, the distorted video the pc color range: libvmaf converts each file from the color range it declares"},
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags,
			distortedTags: ffmpeg.VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		{name: "HDR files, an HDR model, a matrix declared by one", reference: pq, distorted: stream("yuv420p10le", "", "", "bt2020", "smpte2084"),
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:             []string{"the distorted video declares no matrix, where the reference declares bt2020nc: libvmaf is told it declares the same"},
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags,
			distortedTags: ffmpeg.VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		{name: "HDR files, an HDR model, a transfer declared by the reference alone", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "unknown"),
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:             []string{"the distorted video declares no transfer, where the reference declares smpte2084: libvmaf is told it declares the same"},
			never:            []string{"is an HDR model, made for", "an HDR one", "the transfer it declares"},
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags, distortedTags: pqTags},
		{name: "HDR files, an HDR model, a transfer declared by the distorted video alone", reference: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", ""), distorted: pq,
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:             []string{"the reference declares no transfer, where the distorted video declares smpte2084: libvmaf is told it declares the same"},
			never:            []string{"is an HDR model, made for", "an HDR one", "the transfer it declares"},
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags, distortedTags: pqTags},
		{name: "HDR files, an HDR model, a matrix declared by neither", reference: stream("yuv420p10le", "", "tv", "bt2020", "smpte2084"),
			distorted: stream("yuv420p10le", "", "", "bt2020", "smpte2084"), model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			refusal: "neither the reference nor the distorted video declares matrix: the HDR model hdr_vmaf_v1.1.8_3d0h has libvmaf convert each file from the colors it declares"},
		{name: "SDR files, an HDR model", reference: yuv709, distorted: yuv709, model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says:             []string{"hdr_vmaf_v1.1.8_3d0h is an HDR model, made for pictures coded with the PQ transfer, and the reference and the distorted video declare the bt709 transfer: libvmaf scores them all the same"},
			referenceRelabel: ffmpeg.VMAFRelabel{Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"},
			distortedRelabel: ffmpeg.VMAFRelabel{Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"},
			referenceTags:    ffmpeg.VMAFColors{Range: "tv", Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"},
			distortedTags:    ffmpeg.VMAFColors{Range: "tv", Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"}},
		{name: "HDR against SDR, an HDR model", reference: pq, distorted: yuv709, model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			says: []string{"hdr_vmaf_v1.1.8_3d0h is an HDR model, made for pictures coded with the PQ transfer, and the distorted video declares the bt709 transfer: libvmaf scores them all the same",
				"the reference declares the smpte2084 transfer, the distorted video the bt709 transfer: libvmaf converts each file from the transfer it declares"},
			never:            []string{"tone mapping", "an HDR one"},
			referenceRelabel: pqRelabel, distortedRelabel: ffmpeg.VMAFRelabel{Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"},
			referenceTags: pqTags, distortedTags: ffmpeg.VMAFColors{Range: "tv", Primaries: "bt709", Transfer: "bt709", Matrix: "bt709"}},
		{name: "an RGB PQ reference, an HDR model", reference: stream("gbrp10le", "gbr", "pc", "bt2020", "smpte2084"), distorted: pq,
			model: ffmpeg.VMAFModelHDRFHD, hdrModel: true, referenceRGBToYUV: ffmpeg.YUVMatrixBT2020NC,
			says: []string{"RGB reference (gbrp10le): converted to YUV with the bt2020nc matrix declared by the distorted video"}, quiet: true,
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags, distortedTags: pqTags},
		{name: "HDR primaries", reference: pq, distorted: stream("yuv420p10le", "bt2020nc", "tv", "smpte432", "smpte2084"),
			says: []string{"the reference and the distorted video declare the smpte2084 transfer (PQ), an HDR one: " + hdrVerdict,
				"the reference declares bt2020 primaries, the distorted video smpte432 primaries: ffmpeg's colorspace filter does not convert pictures in the smpte2084 transfer, VMAF compares the pictures as they are\n"}},
		{name: "a matrix the filter does not know", reference: stream("yuv420p10le", "ictcp", "tv", "bt2020", "bt709"), distorted: stream("yuv420p10le", "bt2020nc", "tv", "bt2020", "bt709"),
			says: []string{"the reference declares the ictcp matrix, the distorted video the bt2020nc matrix: ffmpeg's colorspace filter does not convert it"}},
		{name: "primaries without transfers", reference: stream("yuv420p", "bt709", "tv", "bt709", ""), distorted: stream("yuv420p", "bt709", "tv", "bt470bg", ""),
			says: []string{"converting primaries takes the transfer of the pictures, which they do not declare"}},
		{name: "ranges", reference: stream("yuv444p10le", "bt709", "pc", "bt709", "bt709"), distorted: yuv709,
			says: []string{"the reference declares full range (pc), the distorted video declares limited range (tv): the reference is converted into the range of the distorted video"}},
		{name: "ranges and matrices", reference: stream("yuv444p10le", "bt709", "pc", "bt709", "bt709"), distorted: stream("yuv420p10le", "smpte170m", "", "bt709", "bt709"),
			filter: "colorspace=ispace=bt709:irange=pc:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=bt709:trc=bt709",
			says:   []string{"the distorted video declares no range, which ffmpeg reads as limited"}},
		{name: "chroma locations", reference: located(yuv709, "topleft"), distorted: located(yuv709, "left"),
			says: []string{"the reference declares the topleft chroma location, the distorted video the left one: VMAF compares their chroma samples as they are decoded, where a player shows each file's chroma from the location it declares"}},
		{name: "same chroma location", reference: located(yuv709, "topleft"), distorted: located(yuv709, "topleft")},
		// nothing to compare: no location declared, or full chroma pictures, whose location means nothing
		{name: "a chroma location declared by one file", reference: located(yuv709, "topleft"), distorted: located(yuv709, "unspecified")},
		{name: "a chroma location of full chroma pictures", reference: located(stream("yuv444p10le", "bt709", "tv", "bt709", "bt709"), "left"), distorted: located(yuv709, "topleft"),
			never: []string{"chroma location"}},
		{name: "chroma locations with an HDR model", reference: located(pq, "topleft"), distorted: located(pq, "left"), model: ffmpeg.VMAFModelHDRFHD, hdrModel: true,
			referenceRelabel: pqRelabel, distortedRelabel: pqRelabel, referenceTags: pqTags, distortedTags: pqTags,
			says: []string{"the reference declares the topleft chroma location, the distorted video the left one"}},
		{name: "distorted video declaring nothing", reference: yuv709, distorted: stream("yuv420p10le", "", "", "", ""),
			says: []string{"the distorted video declares no matrix, primaries or transfer, where the reference declares bt709, bt709 and bt709: VMAF compares the pictures as they are, as if it declared the same"}},
	} {
		var (
			plan vmafColors
			out  strings.Builder
		)
		cmd := &cli.Command{
			Name:  "test",
			Flags: []cli.Flag{rgbMatrixFlag("")},
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				model := tc.model
				if model == "" {
					model = ffmpeg.VMAFModelFHD
				}
				plan, err = planVMAFColors(cmd, &out, tc.reference, tc.distorted, model, tc.hdrModel, !tc.noBanding, grayRanges{})
				return
			},
		}
		err := cmd.Run(context.Background(), append([]string{"test"}, tc.args...))
		said := out.String() + strings.Join(plan.lines, "\n") + "\n" + strings.Join(plan.warnings, "\n")
		switch {
		case tc.refusal != "":
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("%s: want the refusal %q, got %v", tc.name, tc.refusal, err)
			}
			continue
		case err != nil:
			t.Errorf("%s: %s", tc.name, err)
			continue
		}
		if plan.referenceRGBToYUV != tc.referenceRGBToYUV || plan.distortedRGBToYUV != tc.distortedRGBToYUV {
			t.Errorf("%s: want the RGB matrices %q and %q, got %q and %q", tc.name, tc.referenceRGBToYUV, tc.distortedRGBToYUV,
				plan.referenceRGBToYUV, plan.distortedRGBToYUV)
		}
		if plan.referenceColorFilter != tc.filter {
			t.Errorf("%s: want the filter %q, got %q", tc.name, tc.filter, plan.referenceColorFilter)
		}
		if (len(tc.says) == 0 || tc.quiet) && len(plan.warnings) > 0 {
			t.Errorf("%s: unexpected warnings %q", tc.name, plan.warnings)
		}
		if plan.referenceRelabel != tc.referenceRelabel || plan.distortedRelabel != tc.distortedRelabel ||
			plan.referenceTags != tc.referenceTags || plan.distortedTags != tc.distortedTags {
			t.Errorf("%s: want the relabels %+v and %+v and the tags %+v and %+v, got %+v, %+v, %+v and %+v", tc.name,
				tc.referenceRelabel, tc.distortedRelabel, tc.referenceTags, tc.distortedTags,
				plan.referenceRelabel, plan.distortedRelabel, plan.referenceTags, plan.distortedTags)
		}
		if tc.hdrModel != (len(plan.lines) == 1) {
			t.Errorf("%s: want the line saying libvmaf converts each file with an HDR model alone, got %q", tc.name, plan.lines)
		}
		for _, says := range tc.says {
			if !strings.Contains(said+"\n", says) {
				t.Errorf("%s: expected %q in:\n%s", tc.name, says, said)
			}
		}
		for _, never := range tc.never {
			if strings.Contains(said, never) {
				t.Errorf("%s: expected no %q in:\n%s", tc.name, never, said)
			}
		}
		// HDR pictures scored with an SDR model: the warning saying so once and first, and no other
		// one saying what the score is worth; none of it without them, nor with an HDR model, whose
		// own warning of other pictures comes first
		hdr := (isHDRTransfer(tc.reference.ColorTransfer) || isHDRTransfer(tc.distorted.ColorTransfer)) && !tc.hdrModel
		var verdicts int
		for i, warning := range plan.warnings {
			if strings.HasSuffix(warning, hdrWarningEnd) {
				verdicts++
				if i != 0 {
					t.Errorf("%s: want the warning of HDR pictures first, got it at %d in %q", tc.name, i, plan.warnings)
				}
			}
			if hdr && strings.Contains(warning, "means little") {
				t.Errorf("%s: the warning of HDR pictures says what the score is worth, want no other verdict, got %q", tc.name, warning)
			}
		}
		if want := map[bool]int{true: 1, false: 0}[hdr]; verdicts != want {
			t.Errorf("%s: want %d warning of HDR pictures, got %d in %q", tc.name, want, verdicts, plan.warnings)
		}
	}
}

// TestPlanVMAFColorsDeclareTheRate: each message saying how to declare the colors a file does not, with an
// SDR model as with an HDR one, states the frame rate that file declares, which can be another rounding of
// the other's; both, where neither declares them.
func TestPlanVMAFColorsDeclareTheRate(t *testing.T) {
	stream := func(matrix, frameRate string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv420p10le", ColorSpace: matrix, ColorRange: "tv", ColorPrimaries: "bt2020", ColorTransfer: "bt709", RFrameRate: frameRate}
	}
	const options = "(ffmpeg's -colorspace, -color_primaries and -color_trc, with -map 0:V -map \"0:a?\" -c copy -r "
	for _, tc := range []struct {
		name                 string
		reference, distorted *ffmpeg.FFProbeBinaryStream
		model                ffmpeg.VMAFModel
		says                 string
	}{
		{"distorted video, SDR model", stream("bt2020nc", "19001/317"), stream("", "60000/1001"), ffmpeg.VMAFModelFHD, "declare them in its file " + options + "60000/1001 into Matroska) and run again"},
		{"reference, SDR model", stream("", "19001/317"), stream("bt2020nc", "60000/1001"), ffmpeg.VMAFModelFHD, "declare them in its file " + options + "19001/317 into Matroska) and run again"},
		{"distorted video, HDR model", stream("bt2020nc", "19001/317"), stream("", "60000/1001"), ffmpeg.VMAFModelHDRFHD, "declare them in its file " + options + "60000/1001 into Matroska) and run again"},
		{"reference, HDR model", stream("", "19001/317"), stream("bt2020nc", "60000/1001"), ffmpeg.VMAFModelHDRFHD, "declare them in its file " + options + "19001/317 into Matroska) and run again"},
		{"neither, HDR model", stream("", "19001/317"), stream("", "60000/1001"), ffmpeg.VMAFModelHDRFHD,
			"Declare them in the files " + options + "19001/317 into Matroska for the reference, -r 60000/1001 for the distorted video) and run again"},
	} {
		var plan vmafColors
		cmd := &cli.Command{Name: "test", Flags: []cli.Flag{rgbMatrixFlag("")},
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				plan, err = planVMAFColors(cmd, io.Discard, tc.reference, tc.distorted, tc.model, tc.model == ffmpeg.VMAFModelHDRFHD, false, grayRanges{})
				return
			}}
		var said []string
		if err := cmd.Run(t.Context(), []string{"test"}); err != nil {
			said = []string{err.Error()}
		} else {
			said = plan.warnings
		}
		if n := strings.Count(strings.Join(said, "\n"), tc.says); n != 1 {
			t.Errorf("%s: want %q once, got it %d times in %q", tc.name, tc.says, n, said)
		}
	}
}

// TestVMAFColorsDeclaredByACopy runs vmaf for real on a file declaring its colors and an MP4 one of the same
// pictures declaring none, its times rounded to the millisecond, as a copy from Matroska leaves them: the
// warning gives the options of ffmpeg declaring them, run as printed, and vmaf scores the copy with nothing left
// to warn of, in either order. Without the rate, the copy declared its average one, 25000/1043 for 24000/1001,
// and was refused for it. The MP4 file has subtitles, which ffmpeg does not copy into Matroska.
func TestVMAFColorsDeclaredByACopy(t *testing.T) {
	encodeTools(t)
	ctx, dir := t.Context(), t.TempDir()
	const pictures = "testsrc2=size=320x192:rate=24000/1001,format=yuv420p,setparams="
	declaring := testSegmentDeclaring(t, ctx, dir, "declaring.mkv", pictures+"range=tv:colorspace=bt709:color_primaries=bt709:color_trc=bt709", "-frames:v", "50", "-c:v", "ffv1")
	none := testSegmentDeclaring(t, ctx, dir, "none.mkv", pictures+"range=tv:colorspace=unknown:color_primaries=unknown:color_trc=unknown", "-frames:v", "50", "-c:v", "ffv1")
	source := filepath.Join(dir, "none.mp4")
	subtitles := filepath.Join(dir, "subtitles.srt")
	if err := os.WriteFile(subtitles, []byte("1\n00:00:00,000 --> 00:00:01,000\nsubtitle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	concatCutEncode(t, ctx, "copy", "-i", none, "-i", subtitles, "-c", "copy", "-c:s", "mov_text", source)
	vmaf := func(reference, distorted string) (string, error) {
		return runSptenc(t, nil, "vmaf", "--"+tmpDirFlagName, t.TempDir(), reference, distorted)
	}
	for _, order := range []struct {
		name string
		run  func(path string) (string, error)
	}{
		{"distorted video", func(path string) (string, error) { return vmaf(declaring, path) }},
		{"reference", func(path string) (string, error) { return vmaf(path, declaring) }},
	} {
		log, err := order.run(source)
		if err != nil {
			t.Fatalf("%s: %s\n%s", order.name, err, log)
		}
		_, printed, _ := strings.Cut(log, "(ffmpeg's -colorspace, -color_primaries and -color_trc, with ")
		options, _, found := strings.Cut(printed, " into Matroska) and run again")
		if !found {
			t.Fatalf("%s: want the options declaring the colors, got\n%s", order.name, log)
		}
		copied := filepath.Join(t.TempDir(), "copy.mkv")
		args := append([]string{"-i", source, "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709"},
			strings.Fields(strings.ReplaceAll(options, `"`, ""))...)
		concatCutEncode(t, ctx, "copy", append(args, copied)...)
		if log, err := order.run(copied); err != nil || strings.Contains(log, "WARNING: ") {
			t.Errorf("%s: want the copy scored without a warning, got %v\n%s", order.name, err, log)
		}
	}
}

// probeSegments is probePreSplitSegments as encode calls it: the first segment's first frame read
// once (see readOnce).
func probeSegments(ctx context.Context, segments []string) ([]time.Duration, bool, error) {
	durations, converted, _, _, err := probePreSplitSegments(ctx, segments, readOnce(firstFrameSideData(segments[0], false)), false)
	return durations, converted, err
}

// TestPQFiles checks which pairs of transfers the vmaf command scores as PQ files, with the HDR model
// when none is forced: both declaring the PQ transfer, or one declaring it and the other none, in
// either order, which the run then relabels with the PQ transfer; not two files declaring none, nor a
// PQ file against another transfer.
func TestPQFiles(t *testing.T) {
	for _, tc := range []struct {
		reference, distorted string
		want                 bool
	}{
		{"smpte2084", "smpte2084", true},
		{"smpte2084", "", true},
		{"", "smpte2084", true},
		{"", "", false},
		{"smpte2084", "bt709", false},
		{"bt709", "smpte2084", false},
		{"smpte2084", "arib-std-b67", false},
		{"bt709", "", false},
	} {
		if got := pqFiles(tc.reference, tc.distorted); got != tc.want {
			t.Errorf("%q against %q: want %t, got %t", tc.reference, tc.distorted, tc.want, got)
		}
	}
}

// TestVMAFReadsDistortedFirst checks when vmaf probes the distorted video before the frames are
// counted: when the reference declares the PQ transfer or none, either of which with a PQ distorted
// video makes an HDR run, and when an HDR model is forced; not for a reference declaring another
// transfer with no model or an SDR model forced, the distorted video then probed when its frames are
// counted, nor for a reference that could not be read.
func TestVMAFReadsDistortedFirst(t *testing.T) {
	stream := func(transfer string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{ColorTransfer: transfer}
	}
	for _, tc := range []struct {
		name      string
		reference *ffmpeg.FFProbeBinaryStream
		args      []string
		want      bool
	}{
		{"PQ", stream("smpte2084"), nil, true},
		{"no transfer", stream(""), nil, true},
		{"an unknown transfer", stream("unknown"), nil, true},
		{"BT.709", stream("bt709"), nil, false},
		{"HLG", stream("arib-std-b67"), nil, false},
		{"not read", nil, nil, false},
		{"BT.709, an HDR model forced", stream("bt709"), []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelHDRFHD)}, true},
		{"BT.709, an SDR model forced", stream("bt709"), []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelFHD)}, false},
		{"PQ, an SDR model forced", stream("smpte2084"), []string{"--" + vmafModelFlagName, string(ffmpeg.VMAFModelFHD)}, true},
	} {
		var got bool
		cmd := &cli.Command{Name: "test", Flags: []cli.Flag{vmafModelFlag("VMAF")},
			Action: func(ctx context.Context, cmd *cli.Command) error {
				got = vmafReadsDistortedFirst(ctx, cmd, tc.reference)
				return nil
			}}
		if err := cmd.Run(context.Background(), append([]string{"test"}, tc.args...)); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: want %t, got %t", tc.name, tc.want, got)
		}
	}
}

// TestSayBandingNotPQ checks the warning of an HDR model given files that are not both PQ ones, one of
// them declaring an HDR transfer: once the run is known to measure the banding, which it reads with
// the transfer of SDR pictures there, the warning says that the banding is not meaningful either,
// before its reference to the manual, once whatever the number of calls; the warning of SDR files
// scored with an HDR model, which BT.1886's transfer reads right, is left as it is, and so are the
// warnings of two PQ files.
func TestSayBandingNotPQ(t *testing.T) {
	stream := func(transfer string) *ffmpeg.FFProbeBinaryStream {
		return &ffmpeg.FFProbeBinaryStream{PixFmt: "yuv420p10le", ColorSpace: "bt2020nc", ColorRange: "tv", ColorPrimaries: "bt2020", ColorTransfer: transfer}
	}
	for _, tc := range []struct {
		name                 string
		reference, distorted *ffmpeg.FFProbeBinaryStream
		banding              bool // the warning says the banding is not meaningful
	}{
		{"PQ against SDR", stream("smpte2084"), stream("bt709"), true},
		{"SDR against PQ", stream("bt709"), stream("smpte2084"), true},
		{"SDR files", stream("bt709"), stream("bt709"), false},
		{"PQ files", stream("smpte2084"), stream("smpte2084"), false},
	} {
		var plan vmafColors
		cmd := &cli.Command{Name: "test", Flags: []cli.Flag{rgbMatrixFlag("")},
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				plan, err = planVMAFColors(cmd, io.Discard, tc.reference, tc.distorted, ffmpeg.VMAFModelHDRFHD, true, false, grayRanges{})
				return
			}}
		if err := cmd.Run(context.Background(), []string{"test"}); err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		before := slices.Clone(plan.warnings)
		plan.sayBandingNotPQ()
		plan.sayBandingNotPQ()
		const clause = ", and the banding CAMBI measures is not meaningful either, CAMBI reading the pictures with the transfer of SDR ones (see MANUAL.md, HDR sources)"
		var said int
		for i, warning := range plan.warnings {
			if strings.Contains(warning, "banding") {
				said++
				if !strings.HasSuffix(warning, clause) || !strings.HasPrefix(warning, "hdr_vmaf_v1.1.8_3d0h is an HDR model, made for pictures coded with the PQ transfer") ||
					strings.TrimSuffix(warning, clause)+" (see MANUAL.md, HDR sources)" != before[i] {
					t.Errorf("%s: want the clause added to the warning of the HDR model, got %q from %q", tc.name, warning, before[i])
				}
			} else if warning != before[i] {
				t.Errorf("%s: want %q left as it is, got %q", tc.name, before[i], warning)
			}
		}
		if want := map[bool]int{true: 1, false: 0}[tc.banding]; said != want || len(plan.warnings) != len(before) {
			t.Errorf("%s: want the banding said %d times, got %d in %q", tc.name, want, said, plan.warnings)
		}
	}
}

// TestProbePreSplitSegments probes real segments: the durations of a directory whose segments agree,
// and a directory mixing RGB and YUV segments, video codecs or pixel formats refused, whichever
// comes first. A pixel format is compared whole: 8-bit among 10-bit, 4:4:4 among 4:2:0 and two RGB
// formats are all refused, the last two although their directories would have worked (a 4:4:4
// segment gives every segment a master, and RGB segments always get one).
func TestProbePreSplitSegments(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	yuv1, yuv2 := testSegment(t, ctx, dir, "seg_01.mkv", "yuv420p10le"), testSegment(t, ctx, dir, "seg_02.mkv", "yuv420p")
	rgb1, rgb2 := testSegment(t, ctx, dir, "seg_03.mkv", "gbrp10le"), testSegment(t, ctx, dir, "seg_04.mkv", "gbrp16le")
	full := testSegment(t, ctx, dir, "seg_05.mkv", "yuv444p10le")
	mpeg4 := testSegment(t, ctx, dir, "seg_06.mkv", "yuv420p", "mpeg4")
	// the same formats again, for the directories that agree
	yuv1Again, rgb1Again := testSegment(t, ctx, dir, "seg_07.mkv", "yuv420p10le"), testSegment(t, ctx, dir, "seg_08.mkv", "gbrp10le")
	fullAgain := testSegment(t, ctx, dir, "seg_09.mkv", "yuv444p10le")
	for _, tc := range []struct {
		segments   []string
		fullChroma bool
	}{{[]string{yuv1, yuv1Again}, false}, {[]string{rgb1, rgb1Again}, false}, {[]string{full, fullAgain}, true}} {
		durations, fullChroma, err := probeSegments(ctx, tc.segments)
		if err != nil {
			t.Fatalf("%v: %s", tc.segments, err)
		}
		if want := []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}; !slices.Equal(durations, want) || fullChroma != tc.fullChroma {
			t.Errorf("%v: want the durations %v and full chroma %t, got %v and %t", tc.segments, want, tc.fullChroma, durations, fullChroma)
		}
	}
	for _, tc := range []struct {
		segments []string
		refusal  string
	}{
		{[]string{yuv1, rgb1}, "segment seg_03.mkv holds RGB pictures where seg_01.mkv holds YUV ones"},
		{[]string{rgb1, rgb2, yuv2}, "segment seg_04.mkv holds gbrp16le pictures where seg_03.mkv holds gbrp10le ones: the segments of a directory must all hold the same pixel format"},
		{[]string{yuv1, mpeg4}, "segment seg_06.mkv holds mpeg4 video where seg_01.mkv holds ffv1: the segments of a directory must all hold the same codec"},
		{[]string{yuv1, yuv2}, "segment seg_02.mkv holds yuv420p pictures where seg_01.mkv holds yuv420p10le ones: the segments of a directory must all hold the same pixel format"},
		{[]string{yuv1, full}, "segment seg_05.mkv holds yuv444p10le pictures where seg_01.mkv holds yuv420p10le ones: the segments of a directory must all hold the same pixel format"},
		{[]string{rgb1, rgb2}, "segment seg_04.mkv holds gbrp16le pictures where seg_03.mkv holds gbrp10le ones: the segments of a directory must all hold the same pixel format"},
	} {
		if _, _, err := probeSegments(ctx, tc.segments); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
}

// TestWriteSegmentsMasters converts real RGB segments: their masters are named as the segments of a
// source, hold their frames, and declare the matrix they were converted with.
func TestWriteSegmentsMasters(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	segments := []string{testSegment(t, ctx, dir, "upscaled_a.mkv", "gbrp16le"), testSegment(t, ctx, dir, "upscaled_b.mkv", "gbrp10le")}
	out := filepath.Join(dir, "work")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	masters, err := writeSegmentsMasters(ctx, segments, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}, out,
		ffmpeg.YUVMatrixBT709, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(out, "seg_000000.mkv"), filepath.Join(out, "seg_000001.mkv")}; !slices.Equal(masters, want) {
		t.Fatalf("want the masters %v, got %v", want, masters)
	}
	for _, master := range masters {
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: master, CountPackets: true})
		if err != nil {
			t.Fatal(err)
		}
		video := stats.VideoTrack()
		if got, want := [4]string{video.PixFmt, video.ColorSpace, video.ColorRange, video.ChromaLocation},
			[4]string{"yuv420p10le", "bt709", "tv", "left"}; got != want || video.NbReadPackets != 12 {
			t.Errorf("%s: want %v and 12 frames, got %v and %d", master, want, got, video.NbReadPackets)
		}
	}
	// Full chroma YUV segments: their chroma subsampled with the left siting, their matrix kept
	full := filepath.Join(dir, "full")
	if err := os.Mkdir(full, 0o755); err != nil {
		t.Fatal(err)
	}
	masters, err = writeSegmentsMasters(ctx, []string{testSegment(t, ctx, dir, "upscaled_c.mkv", "yuv444p10le")},
		[]time.Duration{500 * time.Millisecond}, full, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: masters[0]})
	if err != nil {
		t.Fatal(err)
	}
	if video := stats.VideoTrack(); video.PixFmt != "yuv420p10le" || video.ChromaLocation != "left" {
		t.Errorf("%s: want yuv420p10le with the left siting, got %s with the %q siting", masters[0], video.PixFmt, video.ChromaLocation)
	}
}

// testSegment writes a segment of 12 frames (0.5 s at 24 fps) in the pixel format given. It asks
// ffmpeg for the BT.709 primaries and transfer an upscaler of a BT.709 source would state, which
// ffmpeg 9.1 on darwin/arm64 wrote into none of these files: the segment declares neither, ffprobe
// printing no primaries and no transfer for it (see testSegmentDeclaring, which makes a segment
// declare them with the setparams filter).
func testSegment(t *testing.T, ctx context.Context, dir, name, pixFmt string, codec ...string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if len(codec) == 0 {
		codec = []string{"ffv1"}
	}
	path := filepath.Join(dir, name)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=64x64:rate=24:duration=0.5", "-pix_fmt", pixFmt,
		"-color_primaries", "bt709", "-color_trc", "bt709", "-c:v", codec[0], path).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	return path
}

// testSegmentSized makes a segment of testSegment's kind (FFV1, YUV 4:2:0, half a second) of the
// picture size given.
func testSegmentSized(t *testing.T, ctx context.Context, dir, name string, width, height int) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	path := filepath.Join(dir, name)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=24:duration=0.5", width, height), "-pix_fmt", "yuv420p",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-c:v", "ffv1", path).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	return path
}

// testSegmentDeclaring makes a segment out of the lavfi source given (half a second of 64x64
// testsrc2 at 24 fps for the tests of what the segments of a directory must share, the picture size
// and the frame rate being the source's), written with the ffmpeg output options given: its codec,
// its pixel format, its color range and its matrix are output options (-c:v, -pix_fmt,
// -color_range, -colorspace), while its primaries, its transfer and its field order are only
// declared when the frames carry them, which the setparams filter does (ffmpeg 9.1 on darwin/arm64
// wrote none of those three from -color_primaries, -color_trc or an encoder's own interlacing: the
// file came out with no primaries and no transfer in its report at all, and progressive).
func testSegmentDeclaring(t *testing.T, ctx context.Context, dir, name, source string, options ...string) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	path := filepath.Join(dir, name)
	args := append([]string{"-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i", source}, options...)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, append(args, path)...).CombinedOutput(); err != nil {
		t.Fatalf("failed to create %s: %s\n%s", name, err, output)
	}
	return path
}

// testSegmentWithAudio makes a segment of the lavfi source given in the pixel format given (FFV1 in
// Matroska, as testSegment makes them) carrying FLAC audio beside its video, its two streams
// written in the order asked, and returns its path and the index its video stream sits at, probed
// and not assumed. The order of the streams of a file is the order of the -map options, which takes
// a second input: testSegmentDeclaring takes one lavfi source and writes its video first.
func testSegmentWithAudio(t *testing.T, ctx context.Context, dir, name, source, pixFmt string, audioFirst bool) (string, int) {
	t.Helper()
	maps := []string{"-map", "0:v", "-map", "1:a"}
	if audioFirst {
		maps = []string{"-map", "1:a", "-map", "0:v"}
	}
	options := append([]string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5"}, maps...)
	path := testSegmentDeclaring(t, ctx, dir, name, source,
		append(options, "-pix_fmt", pixFmt, "-c:v", "ffv1", "-c:a", "flac")...)
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	video := stats.VideoTrack()
	if video == nil {
		t.Fatalf("%s holds no video stream", name)
	}
	return path, video.Index
}

// TestProbePreSplitSegmentsVideoStreamIndex probes real segments holding their video at two
// different indexes: a segment whose video does not sit where the first segment's does is refused,
// naming both files and both indexes, wherever it sits in the directory. What is refused is a
// disagreement and not an index: segments all holding their audio first are accepted, their video
// all at index 1. The concat demuxer matches the streams of its files by index, so the merge of the
// segments, the reference of the final VMAF, took the odd segment's audio into its video track and
// left that segment's video out, which nothing compared.
func TestProbePreSplitSegmentsVideoStreamIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	const source = "testsrc2=size=64x64:rate=24:duration=0.5"
	seg := func(name string, audioFirst bool) (string, int) {
		return testSegmentWithAudio(t, ctx, dir, name, source, "yuv420p", audioFirst)
	}
	videoFirst, videoFirstIndex := seg("seg_01.mkv", false)
	videoFirstAgain, _ := seg("seg_02.mkv", false)
	audioFirst, audioFirstIndex := seg("seg_03.mkv", true)
	audioFirstAgain, _ := seg("seg_04.mkv", true)
	audioFirstThird, _ := seg("seg_05.mkv", true)
	if videoFirstIndex != 0 || audioFirstIndex != 1 {
		t.Fatalf("the video streams of the segments sit at index %d and %d, want 0 and 1", videoFirstIndex, audioFirstIndex)
	}
	for _, segments := range [][]string{{videoFirst, videoFirstAgain}, {audioFirst, audioFirstAgain, audioFirstThird}} {
		if _, _, err := probeSegments(ctx, segments); err != nil {
			t.Errorf("%v: %s", segments, err)
		}
	}
	const why = ": the segments of a directory must all hold their video at the same index, the concat demuxer matching the streams of its files by index"
	for _, tc := range []struct {
		segments []string
		refusal  string
	}{
		{[]string{videoFirst, audioFirst, videoFirstAgain},
			"segment seg_03.mkv holds its video as stream 1 where seg_01.mkv holds its video as stream 0" + why},
		{[]string{audioFirst, videoFirst, audioFirstAgain},
			"segment seg_01.mkv holds its video as stream 0 where seg_03.mkv holds its video as stream 1" + why},
	} {
		if _, _, err := probeSegments(ctx, tc.segments); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
}

// TestProbePreSplitSegmentsRefusalOrder probes directories breaking the index of the video stream
// and another rule at once: the index decides, before the kind of pictures and before everything
// after it. A segment whose video does not reach the merge makes every later comparison meaningless
// about what that merge holds, which is why it is compared first of the comparisons with the first
// segment.
func TestProbePreSplitSegmentsRefusalOrder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	const source = "testsrc2=size=64x64:rate=24:duration=0.5"
	yuv, yuvIndex := testSegmentWithAudio(t, ctx, dir, "seg_01.mkv", source, "yuv420p10le", false)
	// audio first, and another pixel format than the first segment: a later comparison
	otherFormat, otherFormatIndex := testSegmentWithAudio(t, ctx, dir, "seg_02.mkv", source, "yuv420p", true)
	// audio first, and RGB where the first segment is YUV: the comparison right after the index
	rgb, rgbIndex := testSegmentWithAudio(t, ctx, dir, "seg_03.mkv", source, "gbrp10le", true)
	if yuvIndex != 0 || otherFormatIndex != 1 || rgbIndex != 1 {
		t.Fatalf("the video streams of the segments sit at index %d, %d and %d, want 0, 1 and 1",
			yuvIndex, otherFormatIndex, rgbIndex)
	}
	for _, tc := range []struct {
		segments []string
		refusal  string
		absent   string // the refusal of the rule the index comes before
	}{
		{segments: []string{yuv, otherFormat}, absent: "pixel format",
			refusal: "segment seg_02.mkv holds its video as stream 1 where seg_01.mkv holds its video as stream 0"},
		{segments: []string{yuv, rgb}, absent: "RGB, or all YUV",
			refusal: "segment seg_03.mkv holds its video as stream 1 where seg_01.mkv holds its video as stream 0"},
	} {
		_, _, err := probeSegments(ctx, tc.segments)
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
			continue
		}
		if strings.Contains(err.Error(), tc.absent) {
			t.Errorf("%q: must not say %q, the index decides first", err, tc.absent)
		}
	}
}

// TestProbePreSplitSegmentsColors probes real segments of several color descriptions: a segment
// declaring another color range, matrix, primaries or transfer than the first one is refused, naming
// the property, its file and both values, where labels the rest of the code reads as one value are
// accepted (a missing range against tv, smpte170m against bt470bg, and the reserved value against a
// segment declaring nothing). FFV1 in Matroska always declares a range, so the segment declaring
// none is the mpeg4 one in MP4, and ffprobe prints the reserved value for mpeg2video and AV1
// (libsvtav1) alone of the codecs tried, for AV1 alone with ffmpeg's master build of 2026-12: only
// what the stream declares is compared, not what holds it. A refusal names the
// range each segment declares, not the range it is read in: a segment declaring none is said to
// declare none, and that such a segment is read as limited is told only where one of the two
// segments declares no range.
//
// Not covered: the value unknown. ffprobe leaves out of its report a property the file does not
// declare (it prints unknown under -show_optional_fields, which sptenc does not pass), so these
// segments reach the reserved case of declaredColors alone.
func TestProbePreSplitSegmentsColors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	seg := func(name string, options ...string) string {
		return testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=64x64:rate=24:duration=0.5",
			append(options, "-pix_fmt", "yuv420p", "-c:v", "ffv1")...)
	}
	var (
		plain      = seg("seg_01.mkv")                                               // tv, no matrix, primaries or transfer
		plainAgain = seg("seg_02.mkv")                                               //
		fullRange  = seg("seg_03.mkv", "-color_range", "pc")                         //
		bt709      = seg("seg_04.mkv", "-colorspace", "bt709")                       //
		smpte170m  = seg("seg_05.mkv", "-colorspace", "smpte170m")                   //
		bt470bg    = seg("seg_06.mkv", "-colorspace", "bt470bg")                     //
		primaries  = seg("seg_07.mkv", "-vf", "setparams=color_primaries=smpte170m") //
		transfer   = seg("seg_08.mkv", "-vf", "setparams=color_trc=smpte170m")       //
		// mpeg4 in MP4 declares no range where mpeg4 in Matroska declares tv
		noRange = testSegmentDeclaring(t, ctx, dir, "seg_09.mp4", "testsrc2=size=64x64:rate=24:duration=0.5", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
		limited = testSegmentDeclaring(t, ctx, dir, "seg_10.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
		// mpeg4 in Matroska declares the full range (pc) where the MP4 one declares none, both read
		// as a declaration of its own and as limited
		fullRangeMPEG4 = testSegmentDeclaring(t, ctx, dir, "seg_11.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-color_range", "pc", "-pix_fmt", "yuv420p", "-c:v", "mpeg4")
		// mpeg2video and libsvtav1 keep the reserved primaries and transfer the setparams filter
		// gives them, where ffv1, mpeg4, libx264 and libvpx-vp9 wrote neither and libx265 refused
		// the value: reserved means "not declared" as unknown does, which ffprobe prints only under
		// -show_optional_fields, an option the probe does not pass. ffprobe 9.0.2 prints the
		// reserved value for both codecs; the ffprobe of ffmpeg's master build of 2026-12
		// (N-130592) prints it for the AV1 segment and prints neither property for the MPEG-2 one,
		// reading its value as not declared: the AV1 pair compares the reserved value on every
		// build, the MPEG-2 one wherever ffprobe prints it (the AV1 pair in a subtest of its own,
		// skipped without libsvtav1)
		reserved   = testSegmentDeclaring(t, ctx, dir, "seg_12.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-vf", "setparams=color_primaries=3:color_trc=3", "-pix_fmt", "yuv420p", "-c:v", "mpeg2video")
		undeclared = testSegmentDeclaring(t, ctx, dir, "seg_13.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-pix_fmt", "yuv420p", "-c:v", "mpeg2video")
	)
	for _, segments := range [][]string{{plain, plainAgain}, {smpte170m, bt470bg}, {limited, noRange},
		{undeclared, reserved}, {reserved, undeclared}} {
		if _, _, err := probeSegments(ctx, segments); err != nil {
			t.Errorf("%v: %s", segments, err)
		}
	}
	t.Run("AV1, reserved against not declared", func(t *testing.T) {
		if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has("libsvtav1") {
			t.Skipf("libsvtav1 not available (%v)", err)
		}
		reservedAV1 := testSegmentDeclaring(t, ctx, dir, "seg_14.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-vf", "setparams=color_primaries=3:color_trc=3", "-pix_fmt", "yuv420p", "-c:v", "libsvtav1")
		undeclaredAV1 := testSegmentDeclaring(t, ctx, dir, "seg_15.mkv", "testsrc2=size=64x64:rate=24:duration=0.5", "-pix_fmt", "yuv420p", "-c:v", "libsvtav1")
		for path, want := range map[string]string{reservedAV1: "reserved", undeclaredAV1: ""} {
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
			if err != nil {
				t.Fatalf("failed to probe %s: %s", filepath.Base(path), err)
			}
			if video := stats.VideoTrack(); video == nil || video.ColorPrimaries != want || video.ColorTransfer != want {
				t.Fatalf("%s was expected to declare %q primaries and the %q transfer, got %+v", filepath.Base(path), want, want, video)
			}
		}
		for _, segments := range [][]string{{undeclaredAV1, reservedAV1}, {reservedAV1, undeclaredAV1}} {
			if _, _, err := probeSegments(ctx, segments); err != nil {
				t.Errorf("%v: %s", segments, err)
			}
		}
	})
	for _, tc := range []struct {
		segments []string
		refusal  string
		absent   string // what the refusal must not say, holding for another case than this one
	}{
		{segments: []string{plain, fullRange}, absent: "declaring none", refusal: "segment seg_03.mkv declares the pc color range where seg_01.mkv declares the tv color range: the segments of a directory must all declare the same color range"},
		{segments: []string{noRange, fullRangeMPEG4}, refusal: "segment seg_11.mkv declares the pc color range where seg_09.mp4 declares no color range: the segments of a directory must all declare the same color range, a segment declaring none being read as limited (tv)"},
		{segments: []string{fullRangeMPEG4, noRange}, refusal: "segment seg_09.mp4 declares no color range where seg_11.mkv declares the pc color range: the segments of a directory must all declare the same color range, a segment declaring none being read as limited (tv)"},
		{segments: []string{plain, bt709}, refusal: "segment seg_04.mkv declares the bt709 matrix where seg_01.mkv declares no matrix: the segments of a directory must all declare the same matrix"},
		{segments: []string{bt709, smpte170m}, refusal: "segment seg_05.mkv declares the smpte170m matrix where seg_04.mkv declares the bt709 matrix: the segments of a directory must all declare the same matrix"},
		{segments: []string{plain, primaries}, refusal: "segment seg_07.mkv declares smpte170m primaries where seg_01.mkv declares no primaries: the segments of a directory must all declare the same primaries"},
		{segments: []string{plain, transfer}, refusal: "segment seg_08.mkv declares the smpte170m transfer where seg_01.mkv declares no transfer: the segments of a directory must all declare the same transfer"},
	} {
		_, _, err := probeSegments(ctx, tc.segments)
		if err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
			continue
		}
		if tc.absent != "" && strings.Contains(err.Error(), tc.absent) {
			t.Errorf("%q: must not say %q", err, tc.absent)
		}
	}
}

// testSegmentSited makes a segment of the lavfi source given (FFV1 in Matroska), its pictures
// brought to 4:4:4 then subsampled to the pixel format given by the scale filter at the chroma
// location given, which the segment then declares, and checks that its probe declares that
// location. The 4:4:4 step makes the subsampling real: testsrc2 is 4:2:0 already, and a scale from
// it would only label its pictures.
func testSegmentSited(t *testing.T, ctx context.Context, dir, name, source, pixFmt, location string, options ...string) string {
	t.Helper()
	path := testSegmentDeclaring(t, ctx, dir, name, source,
		append(options, "-vf", "format=yuv444p,scale=out_chroma_loc="+location+",format="+pixFmt, "-c:v", "ffv1")...)
	if got := probeChromaLocation(t, ctx, path); got != location {
		t.Fatalf("%s declares the %q chroma location, want %q", name, got, location)
	}
	return path
}

// decodedMD5 returns the MD5 of the decoded frames of a file (ffmpeg's md5 muxer), to tell whether
// two files hold the same pictures.
func decodedMD5(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-v", "error", "-nostdin", "-i", path, "-map", "0:V:0", "-f", "md5", "-").Output()
	if err != nil {
		t.Fatalf("failed to decode %s: %s", filepath.Base(path), err)
	}
	return strings.TrimSpace(string(output))
}

// samePictures fails the test unless the files of each group decode to the same pictures and the
// groups to different ones: a pair of locations a test calls the same pictures is that, and a pair
// it calls different holds a chroma placed elsewhere and not a label alone.
func samePictures(t *testing.T, ctx context.Context, groups ...[]string) {
	t.Helper()
	seen := map[string]string{}
	for _, group := range groups {
		sum := decodedMD5(t, ctx, group[0])
		for _, path := range group[1:] {
			if other := decodedMD5(t, ctx, path); other != sum {
				t.Fatalf("%s and %s were expected to hold the same pictures: %s and %s", filepath.Base(group[0]), filepath.Base(path), sum, other)
			}
		}
		if previous, ok := seen[sum]; ok {
			t.Fatalf("%s and %s were expected to hold different pictures: both %s", previous, filepath.Base(group[0]), sum)
		}
		seen[sum] = filepath.Base(group[0])
	}
}

// probeChromaLocation returns the chroma location the video stream of a file declares, as
// declaredChromaLocation reads it.
func probeChromaLocation(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", filepath.Base(path), err)
	}
	video := stats.VideoTrack()
	if video == nil {
		t.Fatalf("%s holds no video stream", filepath.Base(path))
	}
	return declaredChromaLocation(video)
}

// TestChromaLocationReading checks, on literal values, along which axes each kind of pixel format
// has its chroma subsampled (4:2:0 and 4:1:0 both, 4:2:2 and 4:1:1 horizontally, 4:4:0 vertically, a
// missing pixel format both; RGB, 4:4:4, XYZ and gray none), that the unspecified location reads as
// none declared, and which pairs of locations are the same place: along the subsampled axes alone,
// "not declared" a value of its own there, every pair the same on a format without a subsampled
// axis.
func TestChromaLocationReading(t *testing.T) {
	for pixFmt, want := range map[string][2]bool{
		"yuv420p": {true, true}, "yuv420p10le": {true, true}, "nv12": {true, true}, "p010le": {true, true}, "yuv410p": {true, true}, "": {true, true},
		"yuv422p10le": {true, false}, "yuv411p": {true, false}, "uyvy422": {true, false}, "y210le": {true, false},
		"yuv440p": {false, true}, "yuvj440p": {false, true},
		"yuv444p10le": {false, false}, "yuvj444p": {false, false}, "gbrp16le": {false, false}, "rgb24": {false, false},
		"xyz12le": {false, false}, "xyzp12le": {false, false}, "gray10le": {false, false}, "ya8": {false, false}, "monow": {false, false},
	} {
		if horizontal, vertical := chromaSubsampling(pixFmt); [2]bool{horizontal, vertical} != want {
			t.Errorf("chromaSubsampling(%q) = %v, %v, want %v", pixFmt, horizontal, vertical, want)
		}
	}
	for location, want := range map[string]string{"": "", "unspecified": "", "left": "left", "center": "center", "topleft": "topleft"} {
		if got := declaredChromaLocation(&ffmpeg.FFProbeBinaryStream{ChromaLocation: location}); got != want {
			t.Errorf("declaredChromaLocation(%q) = %q, want %q", location, got, want)
		}
	}
	for _, tc := range []struct {
		a, b, pixFmt string
		want         bool
	}{
		{"left", "left", "yuv420p", true},
		{"left", "center", "yuv420p", false},
		{"left", "topleft", "yuv420p", false},
		{"left", "bottomleft", "yuv420p", false},
		{"top", "topleft", "yuv420p", false},
		{"left", "", "yuv420p", false},
		{"", "", "yuv420p", true},
		{"left", "topleft", "yuv422p10le", true},
		{"left", "bottomleft", "yuv422p10le", true},
		{"center", "top", "yuv422p10le", true},
		{"center", "bottom", "yuv422p10le", true},
		{"left", "center", "yuv422p10le", false},
		{"left", "", "yuv422p10le", false},
		{"left", "center", "yuv440p", true},
		{"topleft", "top", "yuv440p", true},
		{"bottomleft", "bottom", "yuv440p", true},
		{"left", "topleft", "yuv440p", false},
		{"top", "bottom", "yuv440p", false},
		{"left", "", "yuv440p", false},
		{"left", "center", "yuv444p10le", true},
		{"left", "", "gbrp10le", true},
		{"left", "center", "xyz12le", true},
		{"left", "somewhere", "yuv422p", false},
		{"somewhere", "somewhere", "yuv422p", true},
	} {
		if got := sameChromaLocation(tc.a, tc.b, tc.pixFmt); got != tc.want {
			t.Errorf("sameChromaLocation(%q, %q, %q) = %v, want %v", tc.a, tc.b, tc.pixFmt, got, tc.want)
		}
	}
}

// TestChromaSubsamplingMatchesFFprobe holds chromaSubsampling against the pixel formats of the
// ffprobe it runs (-show_pixel_formats): a YUV format (not RGB, not a palette, three components or
// more, hardware ones left out) is subsampled horizontally where its log2_chroma_w is above 0 and
// vertically where its log2_chroma_h is, and any other format along neither axis.
func TestChromaSubsamplingMatchesFFprobe(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFProbeBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFProbeBinary, err)
	}
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFProbeBinary, "-v", "error", "-show_pixel_formats", "-of", "json").Output()
	if err != nil {
		t.Fatalf("failed to list the pixel formats: %s", err)
	}
	var list struct {
		PixelFormats []struct {
			Name        string         `json:"name"`
			Components  int            `json:"nb_components"`
			Log2ChromaW int            `json:"log2_chroma_w"`
			Log2ChromaH int            `json:"log2_chroma_h"`
			Flags       map[string]int `json:"flags"`
		} `json:"pixel_formats"`
	}
	if err = json.Unmarshal(output, &list); err != nil {
		t.Fatalf("failed to read the pixel formats: %s", err)
	}
	if len(list.PixelFormats) == 0 {
		t.Fatal("no pixel format listed")
	}
	for _, format := range list.PixelFormats {
		if format.Flags["hwaccel"] == 1 {
			continue
		}
		yuv := format.Flags["rgb"] == 0 && format.Flags["palette"] == 0 && format.Components >= 3
		want := [2]bool{yuv && format.Log2ChromaW > 0, yuv && format.Log2ChromaH > 0}
		if horizontal, vertical := chromaSubsampling(format.Name); [2]bool{horizontal, vertical} != want {
			t.Errorf("chromaSubsampling(%q) = %v, %v, want %v", format.Name, horizontal, vertical, want)
		}
	}
}

// TestProbePreSplitSegmentsChromaLocation probes real segments whose chroma is subsampled at several
// chroma locations, each declaring its own: a segment declaring another one than the first is
// refused, naming both files and both locations, in both orders, a segment declaring none against
// one declaring left included ("not declared" is a value of its own). The pictures of the 4:2:0
// segments at left, center and topleft differ, so each refusal is of a chroma placed elsewhere, not
// of a label. The comparison runs along the axes the pixel format subsamples alone: 4:2:2 left and
// topleft, and 4:4:0 left and center, are the same pictures and are accepted, where 4:2:2 left and
// center, and 4:4:0 left and topleft, differ and are refused. It sits after the transfer and before
// the frame rate. Segments whose chroma is not subsampled are not compared: 4:4:4 segments labelled
// left and center are accepted, and so are RGB ones labelled left and center (by setparams after the
// conversion, a label both builds write: ffmpeg's master build of 2026-12 and 9.0.2).
func TestProbePreSplitSegmentsChromaLocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := "testsrc2=size=64x64:rate=24:duration=0.5"
	var (
		left      = testSegmentSited(t, ctx, dir, "seg_01.mkv", source, "yuv420p", "left")
		leftAgain = testSegmentSited(t, ctx, dir, "seg_02.mkv", source, "yuv420p", "left")
		center    = testSegmentSited(t, ctx, dir, "seg_03.mkv", source, "yuv420p", "center")
		topLeft   = testSegmentSited(t, ctx, dir, "seg_04.mkv", source, "yuv420p", "topleft")
		none      = testSegmentDeclaring(t, ctx, dir, "seg_05.mkv", source, "-pix_fmt", "yuv420p", "-c:v", "ffv1")
		transfer  = testSegmentSited(t, ctx, dir, "seg_06.mkv", "testsrc2=size=64x64:rate=24:duration=0.5,setparams=color_trc=smpte170m", "yuv420p", "center")
		at25      = testSegmentSited(t, ctx, dir, "seg_07.mkv", "testsrc2=size=64x64:rate=25:duration=0.5", "yuv420p", "center")
		labelled  = func(name, pixFmt, location string) string {
			return testSegmentDeclaring(t, ctx, dir, name, source, "-vf", "format="+pixFmt+",setparams=chroma_location="+location, "-c:v", "ffv1")
		}
		fullLeft   = labelled("seg_08.mkv", "yuv444p10le", "left")
		fullCenter = labelled("seg_09.mkv", "yuv444p10le", "center")
		rgbLeft    = labelled("seg_10.mkv", "gbrp10le", "left")
		rgbCenter  = labelled("seg_11.mkv", "gbrp10le", "center")
		left422    = testSegmentSited(t, ctx, dir, "seg_12.mkv", source, "yuv422p10le", "left")
		topLeft422 = testSegmentSited(t, ctx, dir, "seg_13.mkv", source, "yuv422p10le", "topleft")
		center422  = testSegmentSited(t, ctx, dir, "seg_14.mkv", source, "yuv422p10le", "center")
		left440    = testSegmentSited(t, ctx, dir, "seg_15.mkv", source, "yuv440p", "left")
		center440  = testSegmentSited(t, ctx, dir, "seg_16.mkv", source, "yuv440p", "center")
		topLeft440 = testSegmentSited(t, ctx, dir, "seg_17.mkv", source, "yuv440p", "topleft")
	)
	samePictures(t, ctx, []string{left, leftAgain}, []string{center}, []string{topLeft})
	samePictures(t, ctx, []string{left422, topLeft422}, []string{center422})
	samePictures(t, ctx, []string{left440, center440}, []string{topLeft440})
	if got := probeChromaLocation(t, ctx, none); got != "" {
		t.Fatalf("seg_05.mkv declares the %q chroma location, want none", got)
	}
	if left, center := probeChromaLocation(t, ctx, fullLeft), probeChromaLocation(t, ctx, fullCenter); left != "left" || center != "center" {
		t.Fatalf("the 4:4:4 segments declare the %q and %q chroma locations, want left and center", left, center)
	}
	accepted := [][]string{{left, leftAgain}, {fullLeft, fullCenter}, {fullCenter, fullLeft},
		{left422, topLeft422}, {topLeft422, left422}, {left440, center440}, {center440, left440}}
	if probeChromaLocation(t, ctx, rgbLeft) != probeChromaLocation(t, ctx, rgbCenter) {
		accepted = append(accepted, []string{rgbLeft, rgbCenter})
	} else {
		t.Logf("the RGB segments declare the same chroma location to this ffmpeg (%q): their pair tells nothing", probeChromaLocation(t, ctx, rgbLeft))
	}
	for _, segments := range accepted {
		if _, _, err := probeSegments(ctx, segments); err != nil {
			t.Errorf("%v: %s", segments, err)
		}
	}
	for _, tc := range []struct {
		segments []string
		refusal  string
	}{
		{[]string{left, center}, "segment seg_03.mkv declares the center chroma location where seg_01.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{center, left}, "segment seg_01.mkv declares the left chroma location where seg_03.mkv declares the center chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{left, topLeft}, "segment seg_04.mkv declares the topleft chroma location where seg_01.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{left, none}, "segment seg_05.mkv declares no chroma location where seg_01.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{none, left}, "segment seg_01.mkv declares the left chroma location where seg_05.mkv declares no chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{left422, center422}, "segment seg_14.mkv declares the center chroma location where seg_12.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"},
		{[]string{left440, topLeft440}, "segment seg_17.mkv declares the topleft chroma location where seg_15.mkv declares the left chroma location: the segments of a directory must all declare the same chroma location"},
		// after the transfer, before the frame rate
		{[]string{left, transfer}, "segment seg_06.mkv declares the smpte170m transfer where seg_01.mkv declares no transfer"},
		{[]string{left, at25}, "segment seg_07.mkv declares the center chroma location where seg_01.mkv declares the left chroma location"},
	} {
		if _, _, err := probeSegments(ctx, tc.segments); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
}

// TestProbePreSplitSegmentsInterlaced probes a real interlaced segment: it is refused wherever it
// sits in the directory, its file and its field order named, where the first segment alone used to
// be read (by checkProgressive, after this probe).
func TestProbePreSplitSegmentsInterlaced(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := "testsrc2=size=64x64:rate=24:duration=0.5"
	progressive := testSegmentDeclaring(t, ctx, dir, "seg_01.mkv", source, "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	interlaced := testSegmentDeclaring(t, ctx, dir, "seg_02.mkv", source, "-vf", "setparams=field_mode=tff",
		"-flags", "+ilme+ildct", "-pix_fmt", "yuv420p", "-c:v", "ffv1")
	if _, _, err := probeSegments(ctx, []string{progressive, progressive}); err != nil {
		t.Fatalf("progressive segments: %s", err)
	}
	refusal := "segment seg_02.mkv: interlaced content is not supported (field order: tb)"
	for _, segments := range [][]string{{progressive, interlaced}, {interlaced, progressive}} {
		if _, _, err := probeSegments(ctx, segments); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("%v: want %q, got %v", segments, refusal, err)
		}
	}
}

// TestProbePreSplitSegmentsFrameRate probes real segments of two frame rates: a segment at another
// rate than the first is refused here, before anything is encoded, where the search refused it only
// after the first segment had been encoded three times. Two rates the same up to Matroska's
// rounding are accepted (core.SameFrameRate): Matroska writes 60000/1001 as 19001/317, so the two
// declarations only differ in a container that keeps the exact one, MP4 here. FFV1 segments, whose
// codec headers hold no rate: MPEG-4 Part 2 ones hold the unit their times are counted in, another
// at each rate, and are refused for it (see TestConcatCodecHeaders).
//
// Not covered: a rate core.SameFrameRate can not read, refused too. Every file ffmpeg wrote declared
// one it reads.
func TestProbePreSplitSegmentsFrameRate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	seg := func(name, rate string) string {
		return testSegmentDeclaring(t, ctx, dir, name, "testsrc2=size=64x64:rate="+rate+":duration=0.5",
			"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	}
	at24, at24Again, at25 := seg("seg_01.mkv", "24/1"), seg("seg_02.mkv", "24/1"), seg("seg_03.mkv", "25/1")
	exact := testSegmentDeclaring(t, ctx, dir, "seg_04.mp4", "testsrc2=size=64x64:rate=60000/1001:duration=0.5",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	rounded := testSegmentDeclaring(t, ctx, dir, "seg_05.mp4", "testsrc2=size=64x64:rate=19001/317:duration=0.5",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	for _, segments := range [][]string{{at24, at24Again}, {exact, rounded}} {
		if _, _, err := probeSegments(ctx, segments); err != nil {
			t.Errorf("%v: %s", segments, err)
		}
	}
	refusal := "segment seg_03.mkv is at 25/1 fps where seg_01.mkv is at 24/1 fps: the segments of a directory must all be at the same frame rate"
	if _, _, err := probeSegments(ctx, []string{at24, at24Again, at25}); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("want %q, got %v", refusal, err)
	}
}

// TestProbePreSplitSegmentsNoVideoStream probes a real file holding no video stream: in second
// position it is refused for what it is, in a YUV directory as in an RGB one, where it reached the
// encoder in the first case and was refused as holding YUV pictures in the second. In first
// position nothing is compared with it, checkSourceVideo refusing it after this probe: the chain
// returns without an error of its own and without reading a stream it does not hold, which the
// comparisons sitting before the case that switches the others off have to guard themselves.
func TestProbePreSplitSegmentsNoVideoStream(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	yuv, rgb := testSegment(t, ctx, dir, "seg_01.mkv", "yuv420p"), testSegment(t, ctx, dir, "seg_02.mkv", "gbrp10le")
	audio := testSegmentDeclaring(t, ctx, dir, "seg_03.mkv", "sine=frequency=440:duration=0.5", "-c:a", "flac")
	refusal := "segment seg_03.mkv holds no video stream: every segment of a directory must hold one"
	for _, segments := range [][]string{{yuv, audio}, {rgb, audio}} {
		if _, _, err := probeSegments(ctx, segments); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("%v: want %q, got %v", segments, refusal, err)
		}
	}
	// the first segment holding no video stream, a directory this probe goes through to its end
	if _, _, err := probeSegments(ctx, []string{audio, yuv}); err != nil {
		t.Errorf("the first segment holding no video stream: %s", err)
	}
}

// TestProbePreSplitSegmentsPictureSize probes real segments of several picture sizes: three of one
// size pass, and a segment of another height or another width than the first is refused, naming its
// file and both sizes.
func TestProbePreSplitSegmentsPictureSize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a, b, c := testSegmentSized(t, ctx, dir, "seg_01.mkv", 64, 64), testSegmentSized(t, ctx, dir, "seg_02.mkv", 64, 64),
		testSegmentSized(t, ctx, dir, "seg_03.mkv", 64, 64)
	shorter, narrower := testSegmentSized(t, ctx, dir, "seg_04.mkv", 64, 48), testSegmentSized(t, ctx, dir, "seg_05.mkv", 48, 64)
	if _, _, err := probeSegments(ctx, []string{a, b, c}); err != nil {
		t.Fatalf("three segments of one size: %s", err)
	}
	for _, tc := range []struct {
		segments []string
		refusal  string
	}{
		{[]string{a, shorter, c}, "segment seg_04.mkv holds 64x48 pictures where seg_01.mkv holds 64x64 ones: the segments of a directory must all have the same picture size"},
		{[]string{a, b, narrower}, "segment seg_05.mkv holds 48x64 pictures where seg_01.mkv holds 64x64 ones: the segments of a directory must all have the same picture size"},
	} {
		if _, _, err := probeSegments(ctx, tc.segments); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("want %q, got %v", tc.refusal, err)
		}
	}
}

// TestCompareFrames compares counts of frames with the original file's on literal values: at the same
// rate the counts, exactly, and 19001/317, Matroska's reading of 60000/1001, the same rate as it; at
// another rate the durations within half a frame of the frames compared, the bound included, on the
// case measured to land on it (1463 frames at 24000/1001 converted to 3657 at 60000/1001 by the fps
// filter) whichever of its two spellings the converted frames declare.
func TestCompareFrames(t *testing.T) {
	for _, tc := range []struct {
		frames        int
		rate          string
		originalCount int
		originalRate  string
		sameRate      bool
		agree         bool
		short         bool
		offset        string // milliseconds, as the lines print them
	}{
		{35, "24/1", 36, "24/1", true, false, true, "41.7"},
		{37, "24/1", 36, "24/1", true, false, false, "41.7"},
		{36, "24/1", 36, "24/1", true, true, false, "0.0"},
		{3657, "19001/317", 3657, "60000/1001", true, true, false, "0.0"},
		{3656, "19001/317", 3657, "60000/1001", true, false, true, "16.7"},
		{36, "24/1", 45, "30/1", false, true, false, "0.0"},
		{184, "25/1", 176, "24000/1001", false, true, false, "19.3"},
		{3657, "60000/1001", 1463, "24000/1001", false, true, true, "8.3"},
		{3657, "19001/317", 1463, "24000/1001", false, true, true, "8.3"},
		{35, "24/1", 45, "30/1", false, false, true, "41.7"},
		// rates core reads and big.Rat's parser does not, or reads otherwise: read as core reads them
		{35, "24/+1", 36, "24/1", true, false, true, "41.7"},
		{36, " 24/1", 45, "30 / 1", false, true, false, "0.0"},
		{3657, "60000/1001", 1463, "24000/+1001", false, true, true, "8.3"},
		{3657, " 19001/317", 1463, "24000/1001", false, true, true, "8.3"},
		{36, "024/1", 45, "30/1", false, true, false, "0.0"},
	} {
		c := compareFrames(tc.frames, tc.rate, tc.originalCount, tc.originalRate)
		if c.sameRate != tc.sameRate || c.agree != tc.agree || c.short != tc.short || fmt.Sprintf("%.1f", c.offset) != tc.offset {
			t.Errorf("%d at %s against %d at %s: got same rate %t, agree %t, short %t, %.3f ms; want %t, %t, %t, %s ms",
				tc.frames, tc.rate, tc.originalCount, tc.originalRate, c.sameRate, c.agree, c.short, c.offset,
				tc.sameRate, tc.agree, tc.short, tc.offset)
		}
	}
	// 184 at 25/1 against 176 at 24000/1001: 19.333 ms, inside the 20 ms of half a frame at 25 fps
	if c := compareFrames(184, "25/1", 176, "24000/1001"); fmt.Sprintf("%.3f", c.offset) != "19.333" {
		t.Errorf("184 at 25/1 against 176 at 24000/1001: want 19.333 ms, got %.6f", c.offset)
	}
}

// TestFrameRateValueReadsWhatCoreReads holds frameRateValue to core's reading of a frame rate: every
// string readableFrameRate accepts (core.SameFrameRate) is a number for frameRateValue, the same one
// core computes with, and every string it refuses is not, so that compareFrames, whose rates are
// readable, never divides by a nil number. The strings are those of ffprobe's r_frame_rate and the
// ones on which big.Rat's parser and core's disagree.
func TestFrameRateValueReadsWhatCoreReads(t *testing.T) {
	for _, tc := range []struct {
		rate string
		want string // the number, "" when not a rate
	}{
		{"24/1", "24"},
		{"24000/1001", "24000/1001"},
		{"19001/317", "19001/317"},
		{"48000/2002", "24000/1001"},
		{"25", "25"},
		{"24/+1", "24"},
		{"+24/1", "24"},
		{" 24/1", "24"},
		{"24/1 ", "24"},
		{"24 / 1", "24"},
		{"024/1", "24"},
		{"9223372036854775807/1", "9223372036854775807"},
		{"0/1", ""},
		{"0/0", ""},
		{"24/0", ""},
		{"-24/1", ""},
		{"24/-1", ""},
		{"29.97", ""},
		{"1e3", ""},
		{"0x18/1", ""},
		{"abc", ""},
		{"", ""},
		{"/1", ""},
		{"24/", ""},
		{"24/1/1", ""},
		{"9223372036854775808/1", ""},
	} {
		value := frameRateValue(tc.rate)
		if readable := readableFrameRate(tc.rate); readable != (value != nil) {
			t.Errorf("%q: core reads it %t, frameRateValue gives %v", tc.rate, readable, value)
		}
		got := ""
		if value != nil {
			got = value.RatString()
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.rate, got, tc.want)
		}
		if usual := usualFrameRate(tc.rate); (usual != nil) != (value != nil) {
			t.Errorf("%q: usualFrameRate gives %v where frameRateValue gives %v", tc.rate, usual, value)
		}
	}
	// a Matroska approximation written with a space is still read as the rate it stands for
	if usual := usualFrameRate(" 19001/317"); usual == nil || usual.RatString() != "60000/1001" {
		t.Errorf("\" 19001/317\": got %v, want 60000/1001", usual)
	}
}

// TestFramesComparisonLines holds the lines of the comparison before the search and in the output
// on literal values: a difference at the same rate and at another, in both directions, the counts
// agreeing, every case of the output (E1 to E4 here, E5 in TestCheckOutputFramesUncounted), the
// output's own difference with the segments classified against the segments whatever the original
// says, and nothing of the original when its frames are not usable.
func TestFramesComparisonLines(t *testing.T) {
	usable := func(count int, rate string) originalFrames {
		return originalFrames{usable: true, count: count, rate: rate}
	}
	const (
		late       = "\tThe audio and subtitles of the original file, laid over the encoded video, will be 41.7 ms late against the pictures at the end of the output, from wherever the frames differ: sptenc can not tell which segment differs, the tool that made them can."
		early      = "\tThe audio and subtitles of the original file, laid over the encoded video, will be 41.7 ms early against the pictures at the end of the output, from wherever the frames differ: sptenc can not tell which segment differs, the tool that made them can."
		nothingYet = "\tNothing has been encoded yet: interrupting the run now loses nothing."
		check      = "\tThe output is written: check it before keeping it."
	)
	for _, tc := range []struct {
		name     string
		segments int
		rate     string
		original originalFrames
		want     []string
	}{
		{"one frame fewer", 35, "24/1", usable(36, "24/1"), []string{
			"WARNING: the segments hold 35 frames where the original file holds 36: 1 frame fewer.", late, nothingYet}},
		{"one frame more", 37, "24/1", usable(36, "24/1"), []string{
			"WARNING: the segments hold 37 frames where the original file holds 36: 1 frame more.", early, nothingYet}},
		{"the same frames", 36, "24/1", usable(36, "24/1"), []string{
			"\tThe segments hold the 36 frames of the original file."}},
		{"another rate, agreeing", 36, "24/1", usable(45, "30/1"), []string{
			"\tThe segments last what the video of the original file lasts: 1.500 s (36 frames at 24/1 fps) against 1.500 s (45 frames at 30/1 fps)."}},
		{"another rate, shorter", 35, "24/1", usable(45, "30/1"), []string{
			"WARNING: the segments last 1.458 s (35 frames at 24/1 fps) where the video of the original file lasts 1.500 s (45 frames at 30/1 fps): 41.7 ms shorter.", late, nothingYet}},
		{"the original not usable", 35, "24/1", originalFrames{}, nil},
	} {
		if got := segmentsComparisonLines(tc.segments, tc.rate, tc.original); !slices.Equal(got, tc.want) {
			t.Errorf("before the search, %s:\ngot  %q\nwant %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name             string
		output, segments int
		rate             string
		original         originalFrames
		want             []string
	}{
		{"E1, the same rate", 36, 36, "24/1", usable(36, "24/1"), []string{
			"\tThe output holds the 36 frames of the original file."}},
		{"E1, another rate", 36, 36, "24/1", usable(45, "30/1"), []string{
			"\tThe output lasts what the video of the original file lasts: 1.500 s (36 frames at 24/1 fps) against 1.500 s (45 frames at 30/1 fps)."}},
		{"E2, the same rate", 35, 35, "24/1", usable(36, "24/1"), []string{
			"WARNING: the output holds 35 frames where the original file holds 36: 1 frame fewer, the difference found in the segments before the search.",
			"\tIts audio and subtitles are 41.7 ms late against the pictures at its end."}},
		{"E2, another rate", 35, 35, "24/1", usable(45, "30/1"), []string{
			"WARNING: the output lasts 1.458 s (35 frames at 24/1 fps) where the video of the original file lasts 1.500 s (45 frames at 30/1 fps): 41.7 ms shorter, the difference found in the segments before the search.",
			"\tIts audio and subtitles are 41.7 ms late against the pictures at its end."}},
		{"E3, the output differing from the original", 34, 35, "24/1", usable(36, "24/1"), []string{
			"WARNING: the output holds 34 frames where the segments hold 35: 1 frame lost by sptenc, in its concat of the encodes or in the remux, 41.7 ms of video shorter.",
			"\tAgainst the original file, its audio and subtitles are 83.3 ms late against the pictures at its end.", check}},
		{"E3, the output agreeing with the original", 36, 35, "24/1", usable(36, "24/1"), []string{
			"WARNING: the output holds 36 frames where the segments hold 35: 1 frame added by sptenc, in its concat of the encodes or in the remux, 41.7 ms of video longer.",
			"\tAgainst the original file, the output agrees with its audio: these frames make up for the difference the segments had.", check}},
		{"E3, the original not usable", 34, 35, "24/1", originalFrames{}, []string{
			"WARNING: the output holds 34 frames where the segments hold 35: 1 frame lost by sptenc, in its concat of the encodes or in the remux, 41.7 ms of video shorter.", check}},
		{"E4, a variable original", 54, 54, "24/1", originalFrames{}, []string{
			"\tThe output holds the 54 frames of the segments."}},
	} {
		if got := outputComparisonLines(tc.output, tc.segments, tc.rate, tc.original); !slices.Equal(got, tc.want) {
			t.Errorf("in the output, %s:\ngot  %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// TestCheckOutputFramesUncounted: an output that can not be counted is a warning (E5), never an error,
// the run being live: the output is written.
func TestCheckOutputFramesUncounted(t *testing.T) {
	var out strings.Builder
	missing := filepath.Join(t.TempDir(), "missing.mkv")
	if err := checkOutputFrames(t.Context(), &out, missing, 36, "24/1", originalFrames{usable: true, count: 36, rate: "24/1"},
		false, ffmpeg.HWDecoderConfig{}); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if want := "WARNING: could not count the frames of the output, it is not compared with the segments nor with the original file: "; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q in:\n%s", want, out.String())
	}
}

// TestOriginalVideo selects the video of the original file whose frames are compared on literal
// probes: none without a video stream, none when the only video streams are attached pictures (the
// cover art of an audio file, which ffmpeg exposes as a video stream of one frame), and otherwise the
// first video stream that is not one, wherever the covers are listed: the one the counts decode
// (0:V:0).
func TestOriginalVideo(t *testing.T) {
	audio := &ffmpeg.FFProbeBinaryStream{CodecType: "audio"}
	cover := &ffmpeg.FFProbeBinaryStream{CodecType: "video", CodecName: "png"}
	cover.Disposition.AttachedPic = 1
	video := &ffmpeg.FFProbeBinaryStream{CodecType: "video", CodecName: "ffv1"}
	for _, tc := range []struct {
		name    string
		streams []*ffmpeg.FFProbeBinaryStream
		video   *ffmpeg.FFProbeBinaryStream
		line    string
	}{
		{"no video stream", []*ffmpeg.FFProbeBinaryStream{audio}, nil,
			"\tThe original file holds no video stream: its frames are not compared with the segments'."},
		{"an attached picture alone", []*ffmpeg.FFProbeBinaryStream{audio, cover}, nil,
			"\tThe original file holds no video stream but an attached picture: its frames are not compared with the segments'."},
		{"two attached pictures", []*ffmpeg.FFProbeBinaryStream{audio, cover, cover}, nil,
			"\tThe original file holds no video stream but an attached picture: its frames are not compared with the segments'."},
		{"an attached picture first", []*ffmpeg.FFProbeBinaryStream{cover, video, audio}, video, ""},
		{"a video stream", []*ffmpeg.FFProbeBinaryStream{audio, video, cover}, video, ""},
	} {
		got, line := originalVideo(ffmpeg.FFProbeStats{Streams: tc.streams})
		if got != tc.video || line != tc.line {
			t.Errorf("%s: got %v and %q, want %v and %q", tc.name, got, line, tc.video, tc.line)
		}
	}
}

// TestOriginalFramesUnreadableRate: a frame rate core.SameFrameRate can not read, the original's or
// the segments', is said before anything is counted, and the frames are not compared. 0/1 is a
// rational a parser of rationals takes and whose duration is a division by zero, 29.97 a decimal core
// never reads, 0/0 what ffprobe writes for a stream with no rate. Nothing is decoded: the path given
// does not exist.
func TestOriginalFramesUnreadableRate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.mkv")
	stats := func(rate string) ffmpeg.FFProbeStats {
		return ffmpeg.FFProbeStats{Streams: []*ffmpeg.FFProbeBinaryStream{{CodecType: "video", RFrameRate: rate}}}
	}
	for _, rate := range []string{"0/1", "29.97", "abc", "0/0"} {
		var out strings.Builder
		original, err := countOriginalFrames(t.Context(), &out, missing, stats(rate), "24/1", "/dir/seg_01.mkv", false, ffmpeg.HWDecoderConfig{})
		if err != nil || original.usable {
			t.Errorf("the original at %q: got %v, usable %t", rate, err, original.usable)
		}
		if want := fmt.Sprintf("WARNING: the original file declares a frame rate of %q, which sptenc can not read: its frames are not compared with the segments'.\n", rate); !strings.Contains(out.String(), want) {
			t.Errorf("expected %q in:\n%s", want, out.String())
		}
		out.Reset()
		original, err = countOriginalFrames(t.Context(), &out, missing, stats("24/1"), rate, "/dir/seg_01.mkv", false, ffmpeg.HWDecoderConfig{})
		if err != nil || original.usable {
			t.Errorf("the segments at %q: got %v, usable %t", rate, err, original.usable)
		}
		if want := fmt.Sprintf("WARNING: segment seg_01.mkv declares a frame rate of %q, which sptenc can not read: the frames of the original file are not compared with the segments'.\n", rate); !strings.Contains(out.String(), want) {
			t.Errorf("expected %q in:\n%s", want, out.String())
		}
		if strings.Contains(out.String(), "could not count") {
			t.Errorf("the rate is checked before the count, got:\n%s", out.String())
		}
	}
}

// TestCountCancelled tells a cancellation from a failure on literal values: by the context, whatever
// the error says. ffmpeg killed by the cancellation returns the kill's error, which does not wrap
// context.Canceled, where one started on a context already cancelled returns one that does.
func TestCountCancelled(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	killed := errors.New("error during ffmpeg execution: signal: killed")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"killed, the context cancelled", cancelled, killed, true},
		{"killed, the context live", t.Context(), killed, false},
		{"not started, the context cancelled", cancelled, fmt.Errorf("error starting ffmpeg: %w", context.Canceled), true},
		{"no error", cancelled, nil, false},
	} {
		if got := countCancelled(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

// cancelWhileHeld runs call on a context it cancels while the program *binary names runs: *binary is
// set to the test binary with fakeFFmpegHoldEnv, whose fake marks its start then waits to be killed,
// so the cancel falls while the count or the probe runs, on Unix and on Windows, where the kill ends it
// with exit status 1. *binary is restored when the test ends.
func cancelWhileHeld(t *testing.T, binary *string, call func(ctx context.Context)) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previous := *binary
	t.Cleanup(func() { *binary = previous })
	*binary = executable
	mark := filepath.Join(t.TempDir(), "started")
	t.Setenv(fakeFFmpegHoldEnv, mark)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(ctx)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, statErr := os.Stat(mark); statErr == nil {
			break
		}
		select {
		case <-done:
			t.Fatal("the call returned before the fake started")
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the fake did not start within 30 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// TestCountOriginalFramesCancel cancels the count of the original file while ffmpeg runs (see
// cancelWhileHeld). The count returns the cancellation, not the warning of a count that failed, which
// a test of the error for context.Canceled would give: the kill's error does not wrap it.
func TestCountOriginalFramesCancel(t *testing.T) {
	ctx := t.Context()
	original := testSegmentDeclaring(t, ctx, t.TempDir(), "original.mkv", "testsrc2=size=320x192:rate=24:duration=1.5",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: original})
	if err != nil {
		t.Fatal(err)
	}
	var (
		found    originalFrames
		countErr error
		out      strings.Builder
	)
	cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
		found, countErr = countOriginalFrames(ctx, &out, original, stats, "24/1", "seg_01.mkv", false, ffmpeg.HWDecoderConfig{})
	})
	if countErr == nil || found.usable {
		t.Errorf("expected the cancellation, got %v, usable %t", countErr, found.usable)
	}
	if strings.Contains(out.String(), "could not count") {
		t.Errorf("the cancellation was taken for a count that failed:\n%s", out.String())
	}
}

// TestProbeOriginalFileCancel cancels the probe of the original file while ffprobe runs (see
// cancelWhileHeld): the probe returns the cancellation, not the refusal of a file ffprobe can not read,
// which the kill's error would otherwise be taken for.
func TestProbeOriginalFileCancel(t *testing.T) {
	original := filepath.Join(t.TempDir(), "original.mkv")
	if err := os.WriteFile(original, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var probeErr error
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		_, probeErr = probeOriginalFile(ctx, original, false)
	})
	if probeErr == nil {
		t.Fatal("expected the cancellation, got no error")
	}
	if strings.Contains(probeErr.Error(), "can not be read") {
		t.Errorf("the cancellation was taken for a file that can not be read: %v", probeErr)
	}
}

// TestProbeVMAFFileCancel cancels the probe vmaf makes of a file before the counts while ffprobe runs
// (see cancelWhileHeld): the probe returns the cancellation, for the command to stop there, where it
// was taken for a file that can not be read and the command went on to the count, which printed its
// line and started ffprobe again. A file ffprobe can not read is not refused there: its failure is
// kept, and the count of its frames returns it, printing the ffprobe command first, as the count did
// when it probed the file itself.
func TestProbeVMAFFileCancel(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.mkv")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// the fake ffprobe held, in a subtest of its own: it stands for ffprobe until its test ends
	t.Run("cancelled", func(t *testing.T) {
		var (
			probed   *probedVMAFFile
			probeErr error
		)
		cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
			probed, probeErr = probeVMAFFile(ctx, empty, true)
		})
		if probeErr == nil || probed != nil {
			t.Fatalf("expected the cancellation alone, got %v and %+v", probeErr, probed)
		}
	})
	// the real ffprobe, on the same file
	if _, err := exec.LookPath(ffmpeg.FFProbeBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFProbeBinary, err)
	}
	probed, probeErr := probeVMAFFile(t.Context(), empty, true)
	if probeErr != nil || probed == nil || probed.err == nil || probed.video() != nil {
		t.Fatalf("expected the failure kept for the count, got %v and %+v", probeErr, probed)
	}
	var said strings.Builder
	if _, _, err := probed.count(t.Context(), &said, true, ffmpeg.HWDecoderConfig{}); err == nil || !errors.Is(err, probed.err) {
		t.Errorf("expected the count to return the probe's failure %v, got %v", probed.err, err)
	}
	if !strings.HasPrefix(said.String(), "DEBUG: Extract input file metadata: ") {
		t.Errorf("expected the count to print the probe's command first, got %q", said.String())
	}
}

// TestCountSegmentsFramesCancel cancels the count of the segments while ffmpeg runs (see
// cancelWhileHeld): the count returns the cancellation, not the failure of a segment's count.
func TestCountSegmentsFramesCancel(t *testing.T) {
	segment := filepath.Join(t.TempDir(), "seg_01.mkv")
	if err := os.WriteFile(segment, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var countErr error
	cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
		_, countErr = liveCountSegmentsFrames(ctx, []string{segment}, []time.Duration{time.Second}, false, ffmpeg.HWDecoderConfig{})
	})
	if countErr == nil {
		t.Fatal("expected the cancellation, got no error")
	}
	if strings.Contains(countErr.Error(), "failed to count the frames of segment") {
		t.Errorf("the cancellation was taken for a segment whose count failed: %v", countErr)
	}
}

// TestCheckOutputFramesCancel cancels the count of the output while ffmpeg runs (see cancelWhileHeld):
// the check returns the cancellation, not the warning of a count that failed, which it returns as no
// error.
func TestCheckOutputFramesCancel(t *testing.T) {
	ctx := t.Context()
	output := testSegmentDeclaring(t, ctx, t.TempDir(), "output.mkv", "testsrc2=size=320x192:rate=24:duration=1.5",
		"-pix_fmt", "yuv420p", "-c:v", "ffv1")
	var (
		checkErr error
		out      strings.Builder
	)
	cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
		checkErr = checkOutputFrames(ctx, &out, output, 36, "24/1", originalFrames{}, false, ffmpeg.HWDecoderConfig{})
	})
	if checkErr == nil {
		t.Errorf("expected the cancellation, got no error:\n%s", out.String())
	}
	if strings.Contains(out.String(), "could not count") {
		t.Errorf("the cancellation was taken for a count that failed:\n%s", out.String())
	}
}

// TestVerifyColorMetadataBitstreamCancel cancels the end check of the colours while ffmpeg copies the
// first packet of the output (see cancelWhileHeld), a libx265 encode declaring other colours than its
// source: it returns the cancellation and prints nothing, neither the warning of a read that failed
// nor those of the container, probed before. Skipped without ffmpeg, ffprobe or libx265.
func TestVerifyColorMetadataBitstreamCancel(t *testing.T) {
	ctx := context.Background()
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	output := testSegmentDeclaring(t, ctx, t.TempDir(), "output.mkv",
		"testsrc2=size=64x64:rate=24:duration=0.25,setparams=range=tv:color_primaries=bt470m:color_trc=bt470m:colorspace=fcc",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error")
	source := &ffmpeg.FFProbeBinaryStream{CodecType: "video", PixFmt: "yuv420p10le", ColorPrimaries: "bt709", ColorTransfer: "bt709"}
	var (
		lines    []string
		checkErr error
	)
	cancelWhileHeld(t, &ffmpeg.FFMPEGBinary, func(ctx context.Context) {
		lines, checkErr = verifyColorMetadataLines(t, ctx, output, source, output, true, ffmpeg.Colors{})
	})
	if checkErr == nil {
		t.Error("want the cancellation, got no error")
	}
	if len(lines) != 0 {
		t.Errorf("want nothing printed, got %q", lines)
	}
}

// TestVerifyColorMetadataCancel cancels the end check of the colours while ffprobe probes the
// output (see cancelWhileHeld): it returns the cancellation, which encode returns for main to report
// as an interruption, and prints nothing, not the warning of a probe that failed.
func TestVerifyColorMetadataCancel(t *testing.T) {
	source := &ffmpeg.FFProbeBinaryStream{CodecType: "video", PixFmt: "yuv420p10le", ColorPrimaries: "bt709", ColorTransfer: "bt709"}
	dir := t.TempDir()
	var (
		checkErr error
		out      bytes.Buffer
	)
	previous := liveterm.Output
	liveterm.Output = &out
	defer func() { liveterm.Output = previous }()
	cancelWhileHeld(t, &ffmpeg.FFProbeBinary, func(ctx context.Context) {
		checkErr = verifyColorMetadata(ctx, filepath.Join(dir, "output.mkv"), source, filepath.Join(dir, "encoded.mkv"), true, ffmpeg.Colors{}, chromaExpectation{}, "", false)
	})
	if checkErr == nil {
		t.Error("want the cancellation, got no error")
	}
	if out.Len() != 0 {
		t.Errorf("want nothing printed, got\n%s", out.String())
	}
}
