package transnetv2

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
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
	"time"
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
	return detectFramesOnThreads(t, frames, 0)
}

// detectFramesOnThreads is detectFrames with DetectConfig.Threads at threads.
func detectFramesOnThreads(t *testing.T, frames []byte, threads int) []float32 {
	t.Helper()
	probabilities, err := Detect(t.Context(), DetectConfig{Threads: threads, Feed: func(ctx context.Context, w io.Writer) (int, error) {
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
// from GOAMD64=v3). The build keeps the build tags of this one: run with the kernels, or in the
// fallback without them. The child is given the time this test has left (childTimeout). Needs the
// go command in the PATH.
func TestProbabilitiesSHA256WithoutFusion(t *testing.T) {
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	deadline, hasDeadline := t.Deadline()
	cmd := exec.CommandContext(t.Context(), goCmd, "test", "-count=1", childTimeout(deadline, hasDeadline, time.Now()), "-v", "-gcflags=all=-d=fmahash=n",
		"-tags="+buildTags, "-run", "^TestProbabilitiesSHA256$", ".")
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
// implementations on amd64 and arm64, nor math.FMA, and leaves no product of floating-point values
// to the compiler's fusion of multiply-adds: a product that is an operand of an addition or a
// subtraction (through parentheses and a unary sign, or as what += and -= add) is converted to its
// own type first (see WHY EVERY PRODUCT IS ROUNDED BEFORE IT IS ADDED in the package
// documentation). The source is read, not the bits: a product left unconverted changes the
// probabilities only where the compiler fuses it and the fused result rounds otherwise, which the
// fixture of TestProbabilitiesSHA256 does not always reach (removing the conversions of the sums
// of exp left its SHA-256 as committed, on darwin/arm64), and a product of two float32 values
// computed in float64 is exact, the same bits fused or not, as in the norms of the network. Not
// covered: a product stored in a variable or in memory, then added by another expression, which
// the specification lets the compiler fuse too (the one product of the package stored without a
// conversion, the alpha of a batch norm, is only ever multiplied).
func TestNoArchitectureMath(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, file)
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "math" && (sel.Sel.Name == "Exp" || sel.Sel.Name == "FMA") {
					t.Errorf("%s: math.%s", fset.Position(sel.Pos()), sel.Sel.Name)
				}
			}
			return true
		})
	}
	// The types of the expressions, to tell a product of floating-point values from one of
	// integers or of constants (computed exactly by the compiler)
	info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue)}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err = conf.Check("transnetv2", fset, parsed, info); err != nil {
		t.Fatal(err)
	}
	floatProduct := func(e ast.Expr) (*ast.BinaryExpr, bool) {
		product, ok := e.(*ast.BinaryExpr)
		if !ok || product.Op != token.MUL {
			return nil, false
		}
		tv := info.Types[product]
		basic, ok := tv.Type.Underlying().(*types.Basic)
		return product, ok && tv.Value == nil && basic.Info()&types.IsFloat != 0
	}
	// checkOperand reports an operand of an addition or a subtraction that is a product, or a
	// product converted to another type than its own.
	checkOperand := func(operand ast.Expr) {
		for {
			switch e := operand.(type) {
			case *ast.ParenExpr:
				operand = e.X
				continue
			case *ast.UnaryExpr:
				if e.Op == token.SUB || e.Op == token.ADD {
					operand = e.X
					continue
				}
			}
			break
		}
		if product, ok := floatProduct(operand); ok {
			t.Errorf("%s: a product added or subtracted without being converted first", fset.Position(product.Pos()))
			return
		}
		call, ok := operand.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || !info.Types[call.Fun].IsType() {
			return
		}
		arg := call.Args[0]
		for paren, ok := arg.(*ast.ParenExpr); ok; paren, ok = arg.(*ast.ParenExpr) {
			arg = paren.X
		}
		if product, ok := floatProduct(arg); ok && !types.Identical(info.Types[call.Fun].Type, info.Types[product].Type) {
			t.Errorf("%s: a %s product converted to %s before it is added or subtracted, not to its own type",
				fset.Position(product.Pos()), info.Types[product].Type, info.Types[call.Fun].Type)
		}
	}
	for _, file := range parsed {
		ast.Inspect(file, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.BinaryExpr:
				if e.Op == token.ADD || e.Op == token.SUB {
					checkOperand(e.X)
					checkOperand(e.Y)
				}
			case *ast.AssignStmt:
				if e.Tok == token.ADD_ASSIGN || e.Tok == token.SUB_ASSIGN {
					checkOperand(e.Rhs[0])
				}
			}
			return true
		})
	}
}

// TestProbabilitiesSHA256AtEveryThreadCount: the probabilities of the full fixture are the
// committed bits with GOMAXPROCS at 1, at 8 and at the number of CPUs, its default: the
// work of a forward pass is shared among as many goroutines, and none may change a bit.
func TestProbabilitiesSHA256AtEveryThreadCount(t *testing.T) {
	frames := loadFixture(t)
	for _, n := range []int{1, 8, runtime.NumCPU()} {
		var probabilities []float32
		if n == 8 {
			probabilities = fullFixtureProbabilities(t)
		} else {
			probabilities = withGOMAXPROCS(n, func() []float32 { return detectFrames(t, frames) })
		}
		if got := probabilitiesSHA256(probabilities); got != fixtureProbabilitiesSHA256 {
			t.Errorf("GOMAXPROCS=%d: SHA-256 of the probabilities of the full fixture %s, committed %s", n, got, fixtureProbabilitiesSHA256)
		}
	}
}

// TestProbabilitiesSHA256OnThreads: the probabilities of the full fixture are the committed bits
// with DetectConfig.Threads at 1, 3 and 16, at the default GOMAXPROCS: the work of a forward pass is
// shared among that many goroutines, and none may change a bit. It is in none of the lists of the
// reruns (fallbackTests, withoutAVX2Tests, withoutAVX512Tests): the worker count takes the same
// path in every build, and the Go code alone at one or three workers would add minutes to them.
func TestProbabilitiesSHA256OnThreads(t *testing.T) {
	frames := loadFixture(t)
	for _, threads := range []int{1, 3, 16} {
		probabilities := detectFramesOnThreads(t, frames, threads)
		if got := probabilitiesSHA256(probabilities); got != fixtureProbabilitiesSHA256 {
			t.Errorf("Threads=%d at GOMAXPROCS=%d: SHA-256 of the probabilities of the full fixture %s, committed %s",
				threads, runtime.GOMAXPROCS(0), got, fixtureProbabilitiesSHA256)
		}
	}
}

// networkGoroutines returns the stacks of the goroutines running code of this package, by their
// header ("goroutine 42"), the caller's excepted.
func networkGoroutines() map[string]string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	stacks := make(map[string]string)
	for i, stack := range strings.Split(string(buf), "\n\n") {
		if i == 0 {
			continue // the caller, listed first
		}
		if strings.Contains(stack, "github.com/hekmon/sptenc/transnetv2.") {
			header, _, _ := strings.Cut(stack, " [")
			stacks[header] = stack
		}
	}
	return stacks
}

// liveHeap returns the bytes of the heap still reachable, after a garbage collection.
func liveHeap() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// TestNetworkLeavesNothing runs the network itself, not a test scorer, on 100 windows made of the
// fixture's frames (window k reads frames 50k to 50k+99, wrapping around the fixture), with
// GOMAXPROCS at the number of CPUs so that its forward passes share their work among goroutines:
// once they are done, no goroutine running code of the package is left, nor more goroutines than
// before, and the live heap after the 100 windows exceeds the one after 10 by less than 1 MiB.
func TestNetworkLeavesNothing(t *testing.T) {
	frames := loadFixture(t)
	n := len(frames) / FrameSize
	goroutines := runtime.NumGoroutine()
	before := networkGoroutines()
	var heapAt10, heapAt100 uint64
	withGOMAXPROCS(runtime.NumCPU(), func() struct{} {
		net, err := newNetwork(weights)
		if err != nil {
			t.Fatal(err)
		}
		window := make([]byte, Window*FrameSize)
		for k := range 100 {
			for i := range Window {
				src := (k*windowStep + i) % n
				copy(window[i*FrameSize:(i+1)*FrameSize], frames[src*FrameSize:(src+1)*FrameSize])
			}
			if p := net.forward(window); len(p) != Window {
				t.Fatalf("window %d: %d probabilities", k, len(p))
			}
			switch k + 1 {
			case 10:
				heapAt10 = liveHeap()
			case 100:
				heapAt100 = liveHeap()
			}
		}
		runtime.KeepAlive(net)
		return struct{}{}
	})
	left := func() (stacks []string) {
		for header, stack := range networkGoroutines() {
			if _, ok := before[header]; !ok {
				stacks = append(stacks, stack)
			}
		}
		return
	}
	// a goroutine whose work is done may still be ending when the forward pass returns
	for deadline := time.Now().Add(time.Second); (runtime.NumGoroutine() > goroutines || len(left()) > 0) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > goroutines {
		t.Errorf("%d goroutines left after the network ran, %d before", got, goroutines)
	}
	if stacks := left(); len(stacks) > 0 {
		t.Errorf("%d goroutines of the network left after it ran:\n%s", len(stacks), strings.Join(stacks, "\n\n"))
	}
	growth := int64(heapAt100) - int64(heapAt10)
	if growth >= 1<<20 {
		t.Errorf("the live heap grew by %d bytes from window 10 to window 100, 1 MiB or more", growth)
	}
	t.Logf("live heap %d bytes after 10 windows, %d after 100", heapAt10, heapAt100)
}

// benchmarkFrames is the number of frames BenchmarkDetect detects, and counts.
const benchmarkFrames = 3000

// benchmarkThreadsVariable is the environment variable BenchmarkDetect reads DetectConfig.Threads
// from, 0 when it is absent or empty.
const benchmarkThreadsVariable = "TRANSNETV2_BENCHMARK_THREADS"

// BenchmarkDetect runs Detect with the network (the embedded weights, loaded by each Detect) on
// 3,000 frames, the frames of the fixture repeated in order until there are 3,000, written one
// frame per write as ffmpeg.FeedFrames does, and reports the frames whose probabilities are
// produced per second. DetectConfig.Threads is read from benchmarkThreadsVariable.
func BenchmarkDetect(b *testing.B) {
	threads := 0
	if text := os.Getenv(benchmarkThreadsVariable); text != "" {
		var err error
		if threads, err = strconv.Atoi(text); err != nil {
			b.Fatalf("%s: %s", benchmarkThreadsVariable, err)
		}
	}
	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		b.Fatal(err)
	}
	n := len(fixture) / FrameSize
	if n == 0 || len(fixture)%FrameSize != 0 {
		b.Fatalf("%s: %d bytes, not frames of %d bytes", fixturePath, len(fixture), FrameSize)
	}
	frames := make([]byte, benchmarkFrames*FrameSize)
	for i := range benchmarkFrames {
		copy(frames[i*FrameSize:(i+1)*FrameSize], fixture[(i%n)*FrameSize:(i%n+1)*FrameSize])
	}
	feed := func(ctx context.Context, w io.Writer) (int, error) {
		for i := range benchmarkFrames {
			if _, err := w.Write(frames[i*FrameSize : (i+1)*FrameSize]); err != nil {
				return i, err
			}
		}
		return benchmarkFrames, nil
	}
	for b.Loop() {
		probabilities, err := Detect(b.Context(), DetectConfig{Feed: feed, Threads: threads})
		if err != nil {
			b.Fatal(err)
		}
		if len(probabilities) != benchmarkFrames {
			b.Fatalf("%d probabilities for %d frames", len(probabilities), benchmarkFrames)
		}
	}
	b.ReportMetric(float64(benchmarkFrames*b.N)/b.Elapsed().Seconds(), "frames/s")
}
