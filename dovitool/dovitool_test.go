package dovitool

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// TestCheckVersion reads the output of dovi_tool --version: 2.3.5 taken, later versions taken
// whatever their number of digits, earlier ones refused with the oldest sptenc runs, and an output
// holding no version line refused.
func TestCheckVersion(t *testing.T) {
	for _, tc := range []struct {
		output, version, refusal string
	}{
		{"dovi_tool 2.3.5\n", "2.3.5", ""},
		{"dovi_tool 2.3.10\n", "2.3.10", ""},
		{"dovi_tool 2.10.0\n", "2.10.0", ""},
		{"dovi_tool 3.0.0\n", "3.0.0", ""},
		{"dovi_tool 2.3.4\n", "2.3.4", "dovi_tool 2.3.4 is older than 2.3.5, the oldest sptenc runs"},
		{"dovi_tool 2.2.9\n", "2.2.9", "dovi_tool 2.2.9 is older than 2.3.5, the oldest sptenc runs"},
		{"dovi_tool 1.9.9\n", "1.9.9", "dovi_tool 1.9.9 is older than 2.3.5, the oldest sptenc runs"},
		{"something else\n", "", "version line not found"},
	} {
		version, err := checkVersion(tc.output)
		if version != tc.version || (tc.refusal == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.refusal)) {
			t.Errorf("%q: want %q and %q, got %q and %v", tc.output, tc.version, tc.refusal, version, err)
		}
	}
}

// The summaries dovi_tool 2.3.5 printed (info -s) for RPUs it generated as profile 8.1 and the same
// converted to profile 7 MEL by its editor (mode 1).
const (
	summaryProfile8 = "Parsing RPU file...\n\nSummary:\n  Frames: 48\n  Profile: 8\n  DM version: 2 (CM v4.0)\n" +
		"  Scene/shot count: 2\n  RPU mastering display: 0.0001/1000 nits\n" +
		"  L6 metadata: Mastering display: 0.0001/1000 nits. MaxCLL: 1000 nits, MaxFALL: 400 nits\n" +
		"  L5 offsets: top=0, bottom=0, left=0, right=0\n  L9 MDP: DCI-P3 D65\n"
	summaryProfile7MEL = "Parsing RPU file...\n\nSummary:\n  Frames: 96\n  Profile: 7 (MEL)\n  DM version: 2 (CM v4.0)\n" +
		"  Scene/shot count: 1\n  RPU mastering display: 0.0001/1000 nits\n" +
		"  L6 metadata: Mastering display: 0.0001/1000 nits. MaxCLL: 0 nits, MaxFALL: 0 nits\n" +
		"  L5 offsets: top=0, bottom=0, left=0, right=0\n  L9 MDP: DCI-P3 D65\n"
)

// TestParseSummary reads the frames, the profile and the enhancement layer of dovi_tool's
// summaries, a layer named FEL as MEL is, and refuses a summary without the two lines.
func TestParseSummary(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   Summary
	}{
		{summaryProfile8, Summary{Frames: 48, Profile: 8}},
		{summaryProfile7MEL, Summary{Frames: 96, Profile: 7, Layer: LayerMEL}},
		{strings.Replace(summaryProfile7MEL, "(MEL)", "(FEL)", 1), Summary{Frames: 96, Profile: 7, Layer: LayerFEL}},
	} {
		if got, err := parseSummary([]byte(tc.output)); err != nil || got != tc.want {
			t.Errorf("want %+v, got %+v (%v)", tc.want, got, err)
		}
	}
	for _, output := range []string{"", "Summary:\n  Frames: 48\n", "Summary:\n  Profile: 8\n"} {
		if _, err := parseSummary([]byte(output)); err == nil {
			t.Errorf("%q: want a refusal", output)
		}
	}
}

// TestRPUFiles writes RPUs and reads them back, the bytes of the file the start code then each RPU;
// refused, a file not starting with a start code, one holding an empty RPU, and nothing to write.
func TestRPUFiles(t *testing.T) {
	dir := t.TempDir()
	rpus := [][]byte{{0x01, 0x02}, {0x00, 0x00, 0x03, 0x80}, {0x7f}}
	path := filepath.Join(dir, "rpus.bin")
	if err := WriteRPUs(path, rpus); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0, 0, 0, 1, 0x01, 0x02, 0, 0, 0, 1, 0x00, 0x00, 0x03, 0x80, 0, 0, 0, 1, 0x7f}; !bytes.Equal(data, want) {
		t.Errorf("want %x, got %x", want, data)
	}
	if got, err := ReadRPUs(path); err != nil || !slices.EqualFunc(got, rpus, bytes.Equal) {
		t.Errorf("want %x, got %x (%v)", rpus, got, err)
	}
	for name, data := range map[string][]byte{"no start code": {0x01, 0, 0, 0, 1, 0x02}, "an empty RPU": {0, 0, 0, 1, 0, 0, 0, 1, 0x02}} {
		path := filepath.Join(dir, "bad.bin")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRPUs(path); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	if err := WriteRPUs(filepath.Join(dir, "none.bin"), nil); err == nil {
		t.Error("no RPU: want a refusal")
	}
}

// testClip makes, in dir, a Matroska file of a libx265 stream of 24 frames of 64x64 (b-frames in
// a pyramid) carrying RPUs dovi_tool generated as profile 8.1, each with another L1 average, and
// returns it with the raw stream without RPUs and the RPU file. It skips the test without dovi_tool
// 2.3.5 or newer, ffmpeg's libx265 or mkvmerge.
func testClip(t *testing.T, ctx context.Context, dir string) (dv, raw, rpus string) {
	t.Helper()
	const frames = 24
	for _, bin := range []string{Binary, ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary, mkvtoolnix.MKVMerge()} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if _, err := Version(ctx); err != nil {
		t.Skip(err)
	}
	run := func(name string, args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
				t.Skipf("ffmpeg has no libx265:\n%s", output)
			}
			t.Fatalf("%s %s: %s\n%s", name, strings.Join(args, " "), err, output)
		}
	}
	raw = filepath.Join(dir, "base.hevc")
	run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=24:duration=1,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error:bframes=4:b-pyramid=1:keyint=24", raw)
	var edits []string
	for i := range frames {
		edits = append(edits, fmt.Sprintf(`{"edit_offset": %d, "metadata_blocks": [{"Level1": {"min_pq": 0, "max_pq": 3000, "avg_pq": %d}}]}`, i, 1300+10*i))
	}
	config := fmt.Sprintf(`{"cm_version": "V40", "length": %d, "level6": {"max_display_mastering_luminance": 1000, "min_display_mastering_luminance": 1, "max_content_light_level": 0, "max_frame_average_light_level": 0},
		"shots": [{"start": 0, "duration": %d, "frame_edits": [%s]}]}`, frames, frames, strings.Join(edits, ", "))
	if err := os.WriteFile(filepath.Join(dir, "generate.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	rpus = filepath.Join(dir, "rpus.bin")
	run(Binary, "generate", "-j", filepath.Join(dir, "generate.json"), "-o", rpus)
	if err := Inject(ctx, raw, rpus, filepath.Join(dir, "dv.hevc"), nil); err != nil {
		t.Fatal(err)
	}
	dv = filepath.Join(dir, "dv.mkv")
	run(mkvtoolnix.MKVMerge(), "-q", "-o", dv, "--default-duration", "0:24p", filepath.Join(dir, "dv.hevc"))
	return
}

// TestSummaryEdit runs dovi_tool for real on the RPUs generated for a clip of 24 frames:
// GetSummary tells profile 8 and 24 frames; Edit given mode 1 makes profile 7 MEL of them, as many.
// A cancelled conversion returns the cancellation.
func TestSummaryEdit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, _, generated := testClip(t, ctx, dir)
	if summary, err := GetSummary(ctx, generated, nil); err != nil || summary != (Summary{Frames: 24, Profile: 8}) {
		t.Errorf("want 24 frames of profile 8, got %+v (%v)", summary, err)
	}
	mel := filepath.Join(dir, "mel.bin")
	if err := Edit(ctx, generated, `{"mode":1}`, mel, nil); err != nil {
		t.Fatal(err)
	}
	if summary, err := GetSummary(ctx, mel, nil); err != nil || summary != (Summary{Frames: 24, Profile: 7, Layer: LayerMEL}) {
		t.Errorf("want 24 frames of profile 7 MEL, got %+v (%v)", summary, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Edit(cancelled, generated, `{"mode":2}`, filepath.Join(dir, "cancelled.bin"), nil); err != context.Canceled {
		t.Errorf("a cancelled conversion: want its cancellation, got %v", err)
	}
}
