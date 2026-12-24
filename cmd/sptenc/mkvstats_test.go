package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestEncodeOutputNameStartingWithAt runs encode for real with libx265, the network replaced by
// brightnessScorer, its output given as a relative path starting with '@' from the directory the
// run is started in: the run completes and the output holds the statistics tags of its tracks.
// mkvpropedit reads any argument starting with '@' as the name of an option file: given that
// path as it is, the statistics step, the last one, failed once the whole search had run.
func TestEncodeOutputNameStartingWithAt(t *testing.T) {
	encodeTools(t)
	clip := cutsClip(t, 24, map[int]byte{12: 255})
	work := t.TempDir()
	cmd := sptencCommand(t.Context(), []string{sptencBrightnessScorerEnv + "=1"}, "encode",
		"--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
		"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
		"--"+tmpDirFlagName, work, clip, "@output.mkv")
	cmd.Dir = work
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	frames := strings.Join(probeLines(t, filepath.Join(work, "@output.mkv"), "-select_streams", "V",
		"-show_entries", "stream_tags=NUMBER_OF_FRAMES", "-of", "csv=p=0"), " ")
	if frames != "24" {
		t.Errorf("expected the statistics tags of the output's video to count 24 frames, got %q", frames)
	}
}
