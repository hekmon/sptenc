package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/pipeline"
	"github.com/hekmon/sptenc/transnetv2"

	"github.com/urfave/cli/v3"
)

// brightnessScorer stands for the network (see sptencBrightnessScorerEnv): the probability it gives
// each frame of a window is the frame's brightness, the mean of its bytes over 255.
func brightnessScorer(window []byte) []float32 {
	out := make([]float32, transnetv2.Window)
	for j := range out {
		frame := window[j*transnetv2.FrameSize : (j+1)*transnetv2.FrameSize]
		sum := 0
		for _, b := range frame {
			sum += int(b)
		}
		out[j] = float32(float64(sum) / float64(len(frame)) / 255)
	}
	return out
}

// inProcessNetwork runs the network as transnetv2.Detect runs it in this process, scorer standing
// for it: what the tests calling pipeline.DetectScenesTransNetV2 themselves give it to run the
// network with.
func inProcessNetwork(scorer transnetv2.Scorer) func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
	return func(ctx context.Context, config transnetv2.DetectConfig) ([]float32, error) {
		config.Scorer = scorer
		return transnetv2.Detect(ctx, config)
	}
}

// cutsClip writes an FFV1 clip of n frames at 24 fps, 320x180 (a size libvmaf scores): dark ones (a
// pattern of each scene, under 50 of 255) and, at the indexes of markers, a flat grey frame of the
// level given. Scored by brightnessScorer, a marker is the peak of its run of frames and gives a
// cut on the frame after it, as the last frame of a shot does with TransNetV2. Skipped without
// ffmpeg and ffprobe.
func cutsClip(t *testing.T, n int, markers map[int]byte) string {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	const width, height = 320, 180
	var raw bytes.Buffer
	scene := 0
	for i := range n {
		level, marker := markers[i]
		for y := range height {
			for x := range width {
				if marker {
					raw.WriteByte(level)
				} else {
					raw.WriteByte(byte((x*3 + y*5 + scene*17) % 50))
				}
			}
		}
		if marker {
			scene++
		}
	}
	path := filepath.Join(t.TempDir(), "cuts.mkv")
	cmd := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-f", "rawvideo", "-pix_fmt", "gray", "-s", fmt.Sprintf("%dx%d", width, height), "-r", "24", "-i", "pipe:0",
		"-c:v", "ffv1", "-pix_fmt", "yuv420p", path)
	cmd.Stdin = &raw
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to make the clip: %s\n%s", err, output)
	}
	return path
}

// probeLines runs ffprobe on path with the arguments given and returns its output, line by line.
func probeLines(t *testing.T, path string, args ...string) []string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFProbeBinary, append(append([]string{"-v", "error"}, args...), path)...).Output()
	if err != nil {
		t.Fatalf("ffprobe %v %s: %s", args, path, err)
	}
	return strings.Fields(string(output))
}

// segmentsFrames returns the frames of each segment sptenc cut into dir (ffmpeg.SegmentOutputFormat),
// in order.
func segmentsFrames(t *testing.T, dir string) (frames []int) {
	t.Helper()
	segments, err := filepath.Glob(filepath.Join(dir, "seg_[0-9][0-9][0-9][0-9][0-9][0-9].mkv"))
	if err != nil || len(segments) == 0 {
		t.Fatalf("no segment in %s (%v)", dir, err)
	}
	slices.Sort(segments)
	for _, segment := range segments {
		counts := probeLines(t, segment, "-select_streams", "v:0", "-count_packets", "-show_entries", "stream=nb_read_packets", "-of", "csv=p=0")
		if len(counts) != 1 {
			t.Fatalf("%s: unexpected packet count %v", segment, counts)
		}
		count, err := strconv.Atoi(counts[0])
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, count)
	}
	return
}

// cutsOf returns the segment lengths cutting n frames at the frames given.
func cutsOf(n int, cuts []int) (lengths []int) {
	previous := 0
	for _, cut := range append(slices.Clone(cuts), n) {
		lengths = append(lengths, cut-previous)
		previous = cut
	}
	return
}

// encodeTools skips the test when the encode of a clip with libx265 can not run: mkvpropedit,
// libx265 and libvmaf scoring with the model sptenc selects.
func encodeTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath(mkvtoolnix.MKVPropEdit); err != nil {
		t.Skipf("%s not found: %s", mkvtoolnix.MKVPropEdit, err)
	}
	if encoders, err := ffmpeg.GetEncoders(t.Context()); err != nil || !encoders.Has(string(ffmpeg.HEVCEncoderLibx265)) {
		t.Skipf("%s not available (%v)", ffmpeg.HEVCEncoderLibx265, err)
	}
	if _, err := ffmpeg.VMAFProbe(t.Context(), ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelFHD,
		Measures: ffmpeg.VMAFMeasures{Fidelity: true}, ReportDir: t.TempDir()}); err != nil {
		t.Skipf("libvmaf can not score with %s: %s", ffmpeg.VMAFModelFHD, err)
	}
}

// encodeClip runs encode for real on the clip with libx265, the network replaced by
// brightnessScorer, its temporary directory kept (--debug), and returns the output and that
// directory.
func encodeClip(t *testing.T, clip string, extra ...string) (output, workingDir string) {
	t.Helper()
	work := t.TempDir()
	output = filepath.Join(work, "output.mkv")
	args := append([]string{"--" + debugFlagName, "encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
		"--" + tmpDirFlagName, work}, extra...)
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, clip, output)...)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	dirs, err := filepath.Glob(filepath.Join(work, "sptenc-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("expected the temporary directory of the encode in %s, got %v (%v)\n%s", work, dirs, err, log)
	}
	return output, dirs[0]
}

// TestEveryCutKept runs split and encode for real, the network replaced by brightnessScorer, on a
// clip whose cuts are known, among them a segment of 1 frame at each end and one of 2 frames:
// both cut at every cut whose score is at or above the threshold, and nowhere else. split cuts at
// all five at the default threshold, at all five again at the score of the weakest, and at the
// four others just above it; encode cuts its master where split does, at the default threshold and
// just above the weakest score, and tags the threshold it was given.
func TestEveryCutKept(t *testing.T) {
	const n = 48
	clip := cutsClip(t, n, map[int]byte{0: 255, 5: 200, 7: 140, 20: 110, 46: 230})
	// the cuts and their scores, by the detection itself: where it places a cut is tested with the
	// detection (pipeline's tests), the commands must cut where it does
	all, err := pipeline.DetectScenesTransNetV2(t.Context(), pipeline.TransNetV2ScenesConfig{Path: clip,
		Threshold: pipeline.SceneThresholdDefault, FrameRate: "24", RunNetwork: inProcessNetwork(brightnessScorer)})
	if err != nil {
		t.Fatal(err)
	}
	var frames []int
	weakest := all[0]
	for _, scene := range all {
		frames = append(frames, scene.Frame)
		if scene.Score < weakest.Score {
			weakest = scene
		}
	}
	if !slices.Equal(frames, []int{1, 6, 8, 21, 47}) || weakest.Frame != 21 {
		t.Fatalf("expected the cuts [1 6 8 21 47], the weakest at 21, got %+v", all)
	}
	split := func(extra ...string) []int {
		t.Helper()
		dir := t.TempDir()
		args := append(append([]string{"split"}, extra...), clip, dir)
		if log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, args...); err != nil {
			t.Fatalf("split %v: %s\n%s", extra, err, log)
		}
		return segmentsFrames(t, dir)
	}
	everyCut := cutsOf(n, frames)
	if got := split(); !slices.Equal(got, everyCut) {
		t.Errorf("split at the default threshold: expected segments of %v frames, got %v", everyCut, got)
	}
	atWeakest := pipeline.FormatSceneThreshold(weakest.Score)
	if got := split("--"+thresholdFlagName, atWeakest); !slices.Equal(got, everyCut) {
		t.Errorf("split at %s, the weakest score: expected segments of %v frames, got %v", atWeakest, everyCut, got)
	}
	aboveWeakest := pipeline.FormatSceneThreshold(weakest.Score + 0.0001)
	if want, got := cutsOf(n, []int{1, 6, 8, 47}), split("-T", aboveWeakest); !slices.Equal(got, want) {
		t.Errorf("split at %s, above the weakest score: expected segments of %v frames, got %v", aboveWeakest, want, got)
	}
	encodeTools(t)
	_, workingDir := encodeClip(t, clip)
	if got := segmentsFrames(t, workingDir); !slices.Equal(got, everyCut) {
		t.Errorf("encode at the default threshold: expected segments of %v frames, got %v", everyCut, got)
	}
	// Above the default, a threshold encode would ignore, or tag as the default, changes the cuts
	// and the tag: at the default both would come out right all the same
	output, workingDir := encodeClip(t, clip, "-T", aboveWeakest)
	if want, got := cutsOf(n, []int{1, 6, 8, 47}), segmentsFrames(t, workingDir); !slices.Equal(got, want) {
		t.Errorf("encode at %s, above the weakest score: expected segments of %v frames, got %v", aboveWeakest, want, got)
	}
	tags := strings.ToLower(strings.Join(probeLines(t, output, "-select_streams", "v:0", "-show_entries", "stream_tags", "-of", "default=nw=1"), "\n"))
	if !strings.Contains(tags, "tag:sptenc_scene_threshold="+aboveWeakest+"\n") {
		t.Errorf("encode at %s: expected that threshold tagged, got:\n%s", aboveWeakest, tags)
	}
}

// TestOneFrameEdgeSegments encodes for real, with libx265, a source whose first and last scenes are
// 1 frame each (cuts right after frame 0 and on the last frame), the network replaced by
// brightnessScorer: the output has the frames of the source, and its video packets the timestamps
// of the master's, frame by frame. Its tags record the threshold used and no minimum segment
// length.
func TestOneFrameEdgeSegments(t *testing.T) {
	const n = 40
	clip := cutsClip(t, n, map[int]byte{0: 255, 19: 200, 38: 230})
	encodeTools(t)
	output, workingDir := encodeClip(t, clip)
	if want, got := []int{1, 19, 19, 1}, segmentsFrames(t, workingDir); !slices.Equal(got, want) {
		t.Fatalf("expected segments of %v frames, got %v", want, got)
	}
	master := filepath.Join(t.TempDir(), "master.mkv")
	if log, err := runSptenc(t, nil, "master", clip, master); err != nil {
		t.Fatalf("master: %s\n%s", err, log)
	}
	timestamps := func(path string) []string {
		t.Helper()
		lines := probeLines(t, path, "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0")
		slices.SortFunc(lines, func(a, b string) int {
			x, errX := strconv.ParseFloat(a, 64)
			y, errY := strconv.ParseFloat(b, 64)
			if errX != nil || errY != nil {
				t.Fatalf("unreadable timestamps %q, %q", a, b)
			}
			switch {
			case x < y:
				return -1
			case x > y:
				return 1
			}
			return 0
		})
		return lines
	}
	got, want := timestamps(output), timestamps(master)
	if len(got) != n || len(want) != n {
		t.Fatalf("expected %d frames in the output and the master, got %d and %d", n, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("frame %d: the output's timestamp is %s, the master's %s", i, got[i], want[i])
		}
	}
	tags := strings.ToLower(strings.Join(probeLines(t, output, "-select_streams", "v:0", "-show_entries", "stream_tags", "-of", "default=nw=1"), "\n"))
	if !strings.Contains(tags, "tag:sptenc_scene_threshold=0.3\n") || strings.Contains(tags, "sptenc_scene_min_segment_length") {
		t.Errorf("expected the threshold 0.3 tagged and no minimum segment length, got:\n%s", tags)
	}
}

// TestDetectionSaysItsKernel runs split --list-scenes for real, with and without --debug, then
// encode: each prints which code computes the network (kernelSentence of transnetv2.Kernel, after a
// tab) exactly once, after its line announcing the detection and before the one counting the scenes
// detected. With --debug it comes before the line the feed of the detection prints when it starts
// ffmpeg (DEBUG: Feed frames with: …, from inside pipeline.DetectScenesTransNetV2): the line is
// printed before the detection starts, not once it returned. That order is the one of the writes:
// the output is a pipe, where liveprogress writes each line as it is given, unbuffered, stdout and
// stderr being one pipe. The network is replaced by brightnessScorer in the child process running
// it: the line is printed by sptenc, which starts that child from its own executable in its own
// environment, whatever scores the frames.
func TestDetectionSaysItsKernel(t *testing.T) {
	clip := cutsClip(t, 24, map[int]byte{11: 255})
	line := "\t" + kernelSentence(transnetv2.Kernel())
	check := func(name, log string, debug bool) {
		t.Helper()
		lines := strings.Split(log, "\n")
		detecting, found, detected, feed := -1, -1, -1, -1
		count := 0
		for i, l := range lines {
			switch {
			case strings.HasPrefix(l, "Detecting scenes with threshold at ") && detecting < 0:
				detecting = i
			case l == line:
				found = i
				count++
			case strings.HasPrefix(l, "DEBUG: Feed frames with: ") && feed < 0:
				feed = i
			// the noun follows the count: "1 scene in" for a single scene, "scenes" otherwise
			case strings.HasPrefix(l, "\tDetected ") && (strings.Contains(l, " scenes in ") || strings.Contains(l, " scene in ")) && detected < 0:
				detected = i
			}
		}
		if count != 1 || detecting < 0 || detected < 0 || !(detecting < found && found < detected) {
			t.Errorf("%s: expected %q once, between the lines announcing and counting the scenes, got it %d times (lines %d, %d, %d):\n%s",
				name, line, count, detecting, found, detected, log)
		}
		if debug && (feed < 0 || !(found < feed && feed < detected)) {
			t.Errorf("%s: expected %q before the line of the detection starting ffmpeg, then that line before the scenes counted (lines %d, %d, %d):\n%s",
				name, line, found, feed, detected, log)
		}
	}
	for _, debug := range []bool{false, true} {
		args := []string{"split", "--" + listScenesFlagName, clip}
		if debug {
			args = append([]string{"--" + debugFlagName}, args...)
		}
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, args...)
		if err != nil {
			t.Fatalf("%v: %s\n%s", args, err, log)
		}
		check(strings.Join(args[:len(args)-1], " "), log, debug)
	}
	encodeTools(t)
	work := t.TempDir()
	log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, clip, filepath.Join(work, "output.mkv"))
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	check("encode", log, false)
}

// TestRemovedCommands: batchsearch and thresholds, and their aliases, are no commands, and no help
// text, sptenc's or a command's, mentions scdet, the detector choice, the minimum segment length,
// the threshold search flags, batchsearch or the thresholds command.
func TestRemovedCommands(t *testing.T) {
	for _, name := range []string{"batchsearch", "bs", "thresholds", "t"} {
		output, err := runSptenc(t, nil, name, "input.mkv")
		if err == nil || !strings.Contains(output, "No help topic for '"+name+"'") {
			t.Errorf("%s: expected an unknown command, got %v:\n%s", name, err, output)
		}
	}
	helps := [][]string{{"--help"}}
	var walk func(path []string, commands []*cli.Command)
	walk = func(path []string, commands []*cli.Command) {
		for _, cmd := range commands {
			helps = append(helps, append(slices.Clone(append(path, cmd.Name)), "--help"))
			walk(append(path, cmd.Name), cmd.Commands)
		}
	}
	walk(nil, rootCommand().Commands)
	forbidden := []string{"scdet", "--detector", "min-segment-length", "--max-threshold", "--min-threshold", "batchsearch",
		"thresholds command", "'thresholds", "sptenc thresholds"}
	for _, args := range helps {
		output, err := runSptenc(t, nil, args...)
		if err != nil {
			t.Errorf("%v: %s\n%s", args, err, output)
			continue
		}
		for _, word := range forbidden {
			if strings.Contains(output, word) {
				t.Errorf("%v: the help mentions %q:\n%s", args, word, output)
			}
		}
		// the commands the root help lists
		if len(args) == 1 {
			for _, line := range strings.Split(output, "\n") {
				if fields := strings.Fields(line); len(fields) > 0 && (strings.HasPrefix(fields[0], "thresholds") || fields[0] == "t," || fields[0] == "bs,") {
					t.Errorf("the root help lists a removed command: %s", line)
				}
			}
		}
	}
	if len(helps) < 9 {
		t.Errorf("expected the help of every command, got %d helps", len(helps))
	}
}
