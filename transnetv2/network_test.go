package transnetv2

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The fixture: synthetic frames made by testdata/make_fixture.py, with the probabilities
// seedvr2x's PyTorch detector gives them at each fixture length (see that script).
const (
	fixturePath   = "testdata/fixture.rgb"
	referencePath = "testdata/torch_reference.json"
	// fixtureProbabilitiesSHA256 is the SHA-256 of the probabilities of the full fixture, written
	// in frame order as little-endian IEEE-754 float32: the bits every platform must compute.
	fixtureProbabilitiesSHA256 = "1e164b19fae59b4b8cdf4ed1fd22f0e74b14432fb1a72218a16caa975e7b3531"
)

// torchReference is testdata/torch_reference.json.
type torchReference struct {
	Torch   string `json:"torch"`
	Lengths []struct {
		Frames        int      `json:"frames"`
		Probabilities []string `json:"probabilities"`
	} `json:"lengths"`
}

func loadFixture(t *testing.T) []byte {
	t.Helper()
	frames, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames)%FrameSize != 0 || len(frames)/FrameSize < 300 {
		t.Fatalf("%s: %d bytes, not 300 frames or more of %d bytes", fixturePath, len(frames), FrameSize)
	}
	return frames
}

// loadReference returns the torch probabilities of each fixture length, by length.
func loadReference(t *testing.T) (reference map[int][]float32, torchVersion string) {
	t.Helper()
	raw, err := os.ReadFile(referencePath)
	if err != nil {
		t.Fatal(err)
	}
	var ref torchReference
	if err = json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	reference = make(map[int][]float32, len(ref.Lengths))
	for _, length := range ref.Lengths {
		if len(length.Probabilities) != length.Frames {
			t.Fatalf("%s: %d probabilities for %d frames", referencePath, len(length.Probabilities), length.Frames)
		}
		probabilities := make([]float32, length.Frames)
		for i, text := range length.Probabilities {
			value, err := strconv.ParseFloat(text, 32) // the shortest text of a float32 reads back as itself
			if err != nil {
				t.Fatal(err)
			}
			probabilities[i] = float32(value)
		}
		reference[length.Frames] = probabilities
	}
	return reference, ref.Torch
}

// detectFrames runs Detect with the network on frames, written one frame per write as
// ffmpeg.FeedFrames does.
func detectFrames(t *testing.T, frames []byte) []float32 {
	t.Helper()
	probabilities, err := Detect(t.Context(), DetectConfig{Feed: func(ctx context.Context, w io.Writer) (int, error) {
		for i := 0; i < len(frames)/FrameSize; i++ {
			if _, err := w.Write(frames[i*FrameSize : (i+1)*FrameSize]); err != nil {
				return i, err
			}
		}
		return len(frames) / FrameSize, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(probabilities) != len(frames)/FrameSize {
		t.Fatalf("%d probabilities for %d frames", len(probabilities), len(frames)/FrameSize)
	}
	return probabilities
}

// withGOMAXPROCS runs fn with GOMAXPROCS set to n, then puts it back.
func withGOMAXPROCS[T any](n int, fn func() T) T {
	previous := runtime.GOMAXPROCS(n)
	defer runtime.GOMAXPROCS(previous)
	return fn()
}

// fullFixtureAt8 is the probabilities of the full fixture with GOMAXPROCS at 8, computed once for
// the tests that need them (a forward pass of the network takes about a second a window).
var fullFixtureAt8 struct {
	once          sync.Once
	probabilities []float32
}

func fullFixtureProbabilities(t *testing.T) []float32 {
	t.Helper()
	fullFixtureAt8.once.Do(func() {
		frames := loadFixture(t)
		fullFixtureAt8.probabilities = withGOMAXPROCS(8, func() []float32 { return detectFrames(t, frames) })
	})
	if fullFixtureAt8.probabilities == nil {
		t.Fatal("the full fixture could not be detected")
	}
	return fullFixtureAt8.probabilities
}

func probabilitiesSHA256(probabilities []float32) string {
	raw := make([]byte, 4*len(probabilities))
	for i, p := range probabilities {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(p))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cutFrames(t *testing.T, probabilities []float32) []int {
	t.Helper()
	cuts, err := Cuts(probabilities)
	if err != nil {
		t.Fatal(err)
	}
	frames := make([]int, len(cuts))
	for i, cut := range cuts {
		frames[i] = cut.Frame
	}
	return frames
}

// nearBoundary tells whether a torch probability lies within 1e-6 of a 4-decimal rounding boundary
// (x.xxxx5) or of the floor: another engine's last bits can move its rounding there.
func nearBoundary(p float32) bool {
	v := float64(p)
	toBoundary := math.Abs(math.Mod(v*1e4, 1)-0.5) / 1e4
	return toBoundary <= 1e-6 || math.Abs(v-ProbabilityFloor) <= 1e-6
}

// TestParityWithTorch: at each fixture length, the network's probabilities are within 1e-6 of the
// torch reference, give the cuts on the same frames, and the same 4-decimal score on every frame
// whose torch probability is not within 1e-6 of a rounding boundary or of the floor.
func TestParityWithTorch(t *testing.T) {
	frames := loadFixture(t)
	reference, torchVersion := loadReference(t)
	lengths := []int{1, 2, 49, 50, 51, 99, 100, 101, 150, len(frames) / FrameSize}
	for _, length := range lengths {
		want, ok := reference[length]
		if !ok {
			t.Fatalf("no torch reference for %d frames", length)
		}
		var got []float32
		if length == len(frames)/FrameSize {
			got = fullFixtureProbabilities(t)
		} else {
			got = detectFrames(t, frames[:length*FrameSize])
		}
		var maxDiff float64
		for i := range want {
			diff := math.Abs(float64(got[i]) - float64(want[i]))
			maxDiff = max(maxDiff, diff)
			if diff > 1e-6 {
				t.Errorf("%d frames, frame %d: %v, torch %s %v (%.3g apart)", length, i, got[i], torchVersion, want[i], diff)
			}
			if !nearBoundary(want[i]) && roundScore(got[i]) != roundScore(want[i]) {
				t.Errorf("%d frames, frame %d: score %v, torch %v", length, i, roundScore(got[i]), roundScore(want[i]))
			}
		}
		if g, w := cutFrames(t, got), cutFrames(t, want); !slices.Equal(g, w) {
			t.Errorf("%d frames: cuts at %v, torch at %v", length, g, w)
		}
		t.Logf("%d frames: max difference with torch %s %.3g, cuts at %v", length, torchVersion, maxDiff, cutFrames(t, want))
	}
}

// TestSameBitsWhateverTheThreads: the probabilities of the full fixture are the same bits with
// GOMAXPROCS at 1 and at 8, whatever the machine's CPU count.
func TestSameBitsWhateverTheThreads(t *testing.T) {
	frames := loadFixture(t)
	at8 := fullFixtureProbabilities(t)
	at1 := withGOMAXPROCS(1, func() []float32 { return detectFrames(t, frames) })
	for i := range at8 {
		if math.Float32bits(at1[i]) != math.Float32bits(at8[i]) {
			t.Errorf("frame %d: %v with GOMAXPROCS=1, %v with GOMAXPROCS=8", i, at1[i], at8[i])
		}
	}
}

// TestProbabilitiesSHA256: the probabilities of the full fixture are the committed bits. Run on
// another platform, it tells whether it computes the same ones.
func TestProbabilitiesSHA256(t *testing.T) {
	if got := probabilitiesSHA256(fullFixtureProbabilities(t)); got != fixtureProbabilitiesSHA256 {
		t.Errorf("SHA-256 of the probabilities of the full fixture %s, committed %s", got, fixtureProbabilitiesSHA256)
	}
}

// TestProbabilitiesSHA256WithoutFusion builds the tests again with the compiler's fusion of
// multiply-adds disabled everywhere (-d=fmahash=n, its debugging switch: no fused instruction is
// emitted) and runs TestProbabilitiesSHA256 there: the probabilities must be the same bits as in
// the build of this test, which fuses wherever the code lets the compiler (on arm64 and on amd64
// from GOAMD64=v3). Needs the go command in the PATH.
func TestProbabilitiesSHA256WithoutFusion(t *testing.T) {
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	cmd := exec.CommandContext(t.Context(), goCmd, "test", "-count=1", "-v", "-gcflags=all=-d=fmahash=n",
		"-run", "^TestProbabilitiesSHA256$", ".")
	output, err := cmd.CombinedOutput()
	if err == nil && !strings.Contains(string(output), "--- PASS: TestProbabilitiesSHA256 ") {
		t.Fatalf("without fusion: TestProbabilitiesSHA256 did not run:\n%s", output)
	}
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		var kept []string // the compiler prints every multiply-add it does not fuse
		for _, line := range lines {
			if !strings.Contains(line, "fmahash triggered") && !strings.Contains(line, "[bisect-match") {
				kept = append(kept, line)
			}
		}
		t.Fatalf("without fusion: %s\n%s", err, strings.Join(kept, "\n"))
	}
}

// TestNoArchitectureMath: the code of the package calls neither math.Exp, which has assembly
// implementations on amd64 and arm64, nor math.FMA (see WHY EVERY PRODUCT IS ROUNDED BEFORE IT IS
// ADDED in the package documentation).
func TestNoArchitectureMath(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "math" && (sel.Sel.Name == "Exp" || sel.Sel.Name == "FMA") {
					t.Errorf("%s: math.%s", fset.Position(sel.Pos()), sel.Sel.Name)
				}
			}
			return true
		})
	}
}
