package hdr10plustool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/ffmpeg"
)

// standInEnv makes the test binary stand in for hdr10plus_tool (see TestMain): "exit0" reads 1000
// bytes of its input and ends with status 0, "fail" ends with status 3 at once, "loud" writes 10,000
// lines on its standard error, numbered, then ends with status 3.
const standInEnv = "SPTENC_TEST_HDR10PLUSTOOL_STANDIN"

func TestMain(m *testing.M) {
	switch os.Getenv(standInEnv) {
	case "":
	case "exit0":
		io.ReadFull(os.Stdin, make([]byte, 1000))
		os.Exit(0)
	case "fail":
		fmt.Fprintln(os.Stderr, "Error: File doesn't contain dynamic metadata")
		os.Exit(3)
	case "loud":
		for i := range 10000 {
			fmt.Fprintf(os.Stderr, "line %d\n", i+1)
		}
		os.Exit(3)
	default:
		os.Exit(2)
	}
	childprocess.SetUpProcess()
	os.Exit(m.Run())
}

// TestCheckVersion reads the output of hdr10plus_tool --version: 1.7.2 taken, later versions taken
// whatever their number of digits, earlier ones refused with the oldest sptenc runs, and an output
// holding no version line refused.
func TestCheckVersion(t *testing.T) {
	for _, tc := range []struct {
		output, version, refusal string
	}{
		{"hdr10plus_tool 1.7.2\n", "1.7.2", ""},
		{"hdr10plus_tool 1.7.10\n", "1.7.10", ""},
		{"hdr10plus_tool 1.10.0\n", "1.10.0", ""},
		{"hdr10plus_tool 2.0.0\n", "2.0.0", ""},
		{"hdr10plus_tool 1.7.1\n", "1.7.1", "hdr10plus_tool 1.7.1 is older than 1.7.2, the oldest sptenc runs"},
		{"hdr10plus_tool 1.6.9\n", "1.6.9", "hdr10plus_tool 1.6.9 is older than 1.7.2, the oldest sptenc runs"},
		{"hdr10plus_tool 0.9.9\n", "0.9.9", "hdr10plus_tool 0.9.9 is older than 1.7.2, the oldest sptenc runs"},
		{"dovi_tool 2.3.5\n", "", "version line not found"},
	} {
		version, err := checkVersion(tc.output)
		if version != tc.version || (tc.refusal == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.refusal)) {
			t.Errorf("%q: want %q and %q, got %q and %v", tc.output, tc.version, tc.refusal, version, err)
		}
	}
}

// testEntry is a SceneInfo entry of profile A whose luminance parameters are v's.
func testEntry(v int) string {
	return fmt.Sprintf(`{"LuminanceParameters": {"AverageRGB": %d, "LuminanceDistributions": {"DistributionIndex": [1, 5, 10, 25, 50, 75, 90, 95, 99],
		"DistributionValues": [%d, 1, 2, 3, 4, 5, 6, 7, 8]}, "MaxScl": [%d, 0, 0]},
		"NumberOfWindows": 1, "TargetedSystemDisplayMaximumLuminance": 0, "SceneFrameIndex": 9, "SceneId": 9, "SequenceFrameIndex": 9}`, v, v%50, v)
}

func testFile(entries ...string) []byte {
	return fmt.Appendf(nil, `{"JSONInfo": {"HDR10plusProfile": "A", "Version": "1.0"}, "SceneInfo": [%s],
		"SceneInfoSummary": {"SceneFirstFrameIndex": [0], "SceneFrameNumbers": [1]}, "ToolInfo": {"Tool": "hdr10plus_tool", "Version": "1.7.2"}}`,
		strings.Join(entries, ", "))
}

// TestSelect puts entries in another order, one left out: each entry's own values in the order
// given, its SequenceFrameIndex numbered from 0, its SceneId and SceneFrameIndex computed as
// hdr10plus_tool computes them (a scene changing when the luminance parameters change, the key order
// and spacing of an entry not counting), the summary computed again, JSONInfo and ToolInfo kept; an
// index out of the entries and no entry refused; files missing a key hdr10plus_tool requires
// refused.
func TestSelect(t *testing.T) {
	// entries 0 and 2 are of one scene, written with their keys in another order
	reordered := `{"NumberOfWindows": 1, "TargetedSystemDisplayMaximumLuminance": 0, "SceneFrameIndex": 0, "SceneId": 0, "SequenceFrameIndex": 0,
		"LuminanceParameters": {"MaxScl": [5, 0, 0], "AverageRGB": 5, "LuminanceDistributions": {"DistributionValues": [5, 1, 2, 3, 4, 5, 6, 7, 8],
		"DistributionIndex": [1, 5, 10, 25, 50, 75, 90, 95, 99]}}}`
	m, err := ParseMetadata(testFile(testEntry(5), testEntry(7), reordered, testEntry(8)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Len() != 4 {
		t.Fatalf("want 4 entries, got %d", m.Len())
	}
	data, err := m.Select([]int{1, 0, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		JSONInfo, ToolInfo map[string]string
		SceneInfo          []struct {
			LuminanceParameters                          struct{ AverageRGB int }
			SequenceFrameIndex, SceneId, SceneFrameIndex int
		}
		SceneInfoSummary struct{ SceneFirstFrameIndex, SceneFrameNumbers []int }
	}
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	type position struct{ average, sequence, scene, sceneFrame int }
	var positions []position
	for _, e := range got.SceneInfo {
		positions = append(positions, position{e.LuminanceParameters.AverageRGB, e.SequenceFrameIndex, e.SceneId, e.SceneFrameIndex})
	}
	if want := []position{{7, 0, 0, 0}, {5, 1, 1, 0}, {5, 2, 1, 1}, {8, 3, 2, 0}}; !slices.Equal(positions, want) {
		t.Errorf("entries: want %v, got %v", want, positions)
	}
	if !slices.Equal(got.SceneInfoSummary.SceneFirstFrameIndex, []int{0, 1, 3}) || !slices.Equal(got.SceneInfoSummary.SceneFrameNumbers, []int{1, 2, 1}) {
		t.Errorf("summary: want [0 1 3] and [1 2 1], got %v", got.SceneInfoSummary)
	}
	if got.JSONInfo["HDR10plusProfile"] != "A" || got.ToolInfo["Tool"] != "hdr10plus_tool" {
		t.Errorf("JSONInfo and ToolInfo: want them kept, got %v and %v", got.JSONInfo, got.ToolInfo)
	}
	if again, err := ParseMetadata(data); err != nil || again.Len() != 4 {
		t.Errorf("the file written: want it read again with 4 entries, got %v", err)
	}
	for _, order := range [][]int{{4}, {-1}, {}} {
		if _, err := m.Select(order); err == nil {
			t.Errorf("order %v: want an error", order)
		}
	}
	for _, key := range []string{"JSONInfo", "SceneInfo", "SceneInfoSummary", "ToolInfo"} {
		var root map[string]json.RawMessage
		json.Unmarshal(testFile(testEntry(1)), &root)
		delete(root, key)
		data, _ := json.Marshal(root)
		if _, err := ParseMetadata(data); err == nil || !strings.Contains(err.Error(), "no "+key) {
			t.Errorf("without %s: want it refused, got %v", key, err)
		}
	}
}

// testStream makes a raw HEVC stream of frames frames with libx265, b-frames in a pyramid, every
// frame given its own HDR10+ metadata (dhdr10-info), and returns it and the JSON given to libx265.
// It skips the test without ffmpeg's libx265 or hdr10plus_tool.
func testStream(t *testing.T, frames int) (stream []byte, given string) {
	t.Helper()
	for _, bin := range []string{ffmpeg.FFMPEGBinary, Binary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	dir := t.TempDir()
	var entries []string
	for i := range frames {
		entries = append(entries, testEntry(100+i))
	}
	given = filepath.Join(dir, "given.json")
	if err := os.WriteFile(given, testFile(entries...), 0o644); err != nil {
		t.Fatal(err)
	}
	// the JSON named relative to dir, where libx265 runs: the colon of a Windows path would end the
	// option in x265-params
	cmd := exec.Command(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-f", "lavfi", "-i",
		fmt.Sprintf("testsrc2=size=64x64:rate=24:duration=%g,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", float64(frames)/24),
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error:bframes=4:b-pyramid=1:keyint=24:hdr10=1:dhdr10-info=given.json",
		"-f", "hevc", "-")
	cmd.Dir = dir
	stream, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && bytes.Contains(exitErr.Stderr, []byte("Unknown encoder 'libx265'")) {
			t.Skipf("ffmpeg has no libx265:\n%s", exitErr.Stderr)
		}
		t.Fatal(err)
	}
	return stream, given
}

// averages reads the AverageRGB of every entry of an HDR10+ JSON file.
func averages(t *testing.T, path string) (values []int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		SceneInfo []struct{ LuminanceParameters struct{ AverageRGB int } }
	}
	if err = json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, e := range file.SceneInfo {
		values = append(values, e.LuminanceParameters.AverageRGB)
	}
	return
}

// TestExtractAndInject runs hdr10plus_tool for real: the stream of a clip of 24 frames written to an
// extraction in pieces gives one entry per access unit, in decode order (not the order libx265 was
// given them in, b-frames reordering them), the entries libx265 was given; put back in presentation
// order and injected into the stream stripped of nothing, hdr10plus_tool's own extraction of the
// result (presentation order) gives them in their order. A cancelled context ends the extraction.
func TestExtractAndInject(t *testing.T) {
	const frames = 24
	stream, given := testStream(t, frames)
	ctx := context.Background()
	dir := t.TempDir()
	extracted := filepath.Join(dir, "extracted.json")
	extraction, err := Extract(ctx, extracted, nil)
	if err != nil {
		t.Fatal(err)
	}
	var writeErr error
	for chunk := range slices.Chunk(stream, 4096) {
		if _, writeErr = extraction.Write(chunk); writeErr != nil {
			break
		}
	}
	if err = extraction.Finish(writeErr); err != nil {
		t.Fatal(err)
	}
	decodeOrder := averages(t, extracted)
	want := averages(t, given)
	if len(decodeOrder) != frames || slices.Equal(decodeOrder, want) {
		t.Fatalf("want %d entries in decode order, which b-frames make another, got %v", frames, decodeOrder)
	}
	sorted := slices.Sorted(slices.Values(decodeOrder))
	if !slices.Equal(sorted, want) {
		t.Fatalf("want the entries given to libx265, got %v", decodeOrder)
	}
	// back in presentation order, by their values (each frame's own), and injected
	m, err := ReadMetadata(extracted)
	if err != nil {
		t.Fatal(err)
	}
	order := make([]int, frames)
	for i, v := range decodeOrder {
		order[v-100] = i
	}
	data, err := m.Select(order)
	if err != nil {
		t.Fatal(err)
	}
	selected, raw, injected := filepath.Join(dir, "selected.json"), filepath.Join(dir, "raw.hevc"), filepath.Join(dir, "injected.hevc")
	if err = os.WriteFile(selected, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(raw, stream, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = Inject(ctx, raw, selected, injected, nil); err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(dir, "again.json")
	if output, err := exec.Command(Binary, "extract", injected, "-o", again).CombinedOutput(); err != nil {
		t.Fatalf("%s\n%s", err, output)
	}
	if got := averages(t, again); !slices.Equal(got, want) {
		t.Errorf("injected: want %v, got %v", want, got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	extraction, err = Extract(cancelled, filepath.Join(dir, "cancelled.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err = extraction.Finish(nil); err != context.Canceled {
		t.Errorf("cancelled: want %v, got %v", context.Canceled, err)
	}
}

// TestExtractFailures fails an extraction whose program ends with another status than 0, and one
// whose program stopped reading its input and ended with status 0 (a write of the stream failed),
// stand-ins for hdr10plus_tool doing each; and an injection whose program fails. The error of each
// holds the end of what the program said, bounded by tailSize: held with a stand-in writing 10,000
// lines on its standard error.
func TestExtractFailures(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	defer func(binary string) { Binary = binary }(Binary)
	Binary = self
	ctx := context.Background()
	stream := bytes.Repeat([]byte{0, 0, 0, 1, 2, 1, 0xaf}, 200000)
	extract := func() error {
		extraction, err := Extract(ctx, filepath.Join(t.TempDir(), "out.json"), nil)
		if err != nil {
			return err
		}
		var writeErr error
		for chunk := range slices.Chunk(stream, 4096) {
			if _, writeErr = extraction.Write(chunk); writeErr != nil {
				break
			}
		}
		return extraction.Finish(writeErr)
	}
	failure := func(name string, err error) *Error {
		t.Helper()
		var tool *Error
		if !errors.As(err, &tool) {
			t.Fatalf("%s: want an *Error, got %v", name, err)
		}
		return tool
	}
	t.Setenv(standInEnv, "fail")
	err = extract()
	if tool := failure("a failing program", err); tool.Cause() != "hdr10plus_tool failed: exit status 3" ||
		tool.Stderr != "Error: File doesn't contain dynamic metadata\n" || !strings.HasPrefix(err.Error(), tool.Cause()+"\n") {
		t.Errorf("a failing program: want its status and what it said, got %q, %q", tool.Cause(), tool.Stderr)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Errorf("a failing program: want its exit error, got %v", err)
	}
	err = Inject(ctx, "in.hevc", "in.json", filepath.Join(t.TempDir(), "out.hevc"), nil)
	if tool := failure("a failing injection", err); tool.Cause() != "hdr10plus_tool failed: exit status 3" || !strings.Contains(tool.Stderr, "doesn't contain") {
		t.Errorf("a failing injection: want its status and what it said, got %q, %q", tool.Cause(), tool.Stderr)
	}
	t.Setenv(standInEnv, "loud")
	for name, err := range map[string]error{"extraction": extract(),
		"injection": Inject(ctx, "in.hevc", "in.json", filepath.Join(t.TempDir(), "out.hevc"), nil)} {
		tool := failure("a program saying 10,000 lines, its "+name, err)
		if len(tool.Stderr) != tailSize || !strings.HasSuffix(tool.Stderr, "\nline 10000\n") || strings.Contains(tool.Stderr, "line 1\n") {
			t.Errorf("its %s: want the last %d bytes of its standard error, got %d bytes ending %q", name, tailSize, len(tool.Stderr),
				tool.Stderr[max(0, len(tool.Stderr)-20):])
		}
	}
	t.Setenv(standInEnv, "exit0")
	err = extract()
	if tool := failure("a program ending with status 0 before the end of its input", err); !tool.Stopped ||
		!strings.HasPrefix(tool.Cause(), "hdr10plus_tool failed: it stopped reading the stream, ending with status 0: ") {
		t.Errorf("a program ending with status 0 before the end of its input: want a failure, got %v", err)
	}
}
