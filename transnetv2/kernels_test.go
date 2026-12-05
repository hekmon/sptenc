//go:build !transnetv2_nokernels

package transnetv2

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sync/atomic"
	"testing"
)

// testedKernel is an assembly kernel of this build, with the signature of kernelAsm, tested against
// kernelGo, its Go reference: it computes len(c)/(4*panels) groups of panels panels each. One
// vector it loads from a holds column kk of vectorPanels consecutive panels, 4 floats of each.
type testedKernel struct {
	name         string
	fn           func(a, pb []float32, c [][]float32, k, j int)
	panels       int
	vectorPanels int
}

// testedKernels holds the kernels of the architecture, added by the init of its test file
// (kernel_arm64_test.go, kernel_amd64_test.go): none on an architecture without kernels, nor on an
// amd64 CPU without AVX2.
var testedKernels []testedKernel

// The sizes every kernel is tested at: k from 0 to 64 terms, 0 to 4 groups of panels, the 4
// columns written from j = 0 to 15, rows of exactly j+4 floats and of 5 more, and each slice
// starting at every offset from 0 to 15 floats into its backing array.
const (
	kernelMaxK      = 64
	kernelMaxGroups = 4
	kernelMaxJ      = 15
	kernelOffsets   = 16
)

var kernelRowExtras = []int{0, 5}

// kernelSentinel is the value of the i-th float around and inside the slices given to a kernel,
// where it must leave them: finite values no product of the tests is likely to equal, each its own.
func kernelSentinel(i int) float32 {
	return math.Float32frombits(0x5a5a0000 + uint32(i))
}

// kernelSpecials are the values placed in turn at every position of the first and last vector of
// an input: ±0, the smallest subnormal, the smallest and largest finite values, ±Inf and NaN.
var kernelSpecials = []float32{
	0, float32(math.Copysign(0, -1)), math.Float32frombits(1), -math.MaxFloat32, math.MaxFloat32,
	float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN()),
}

// kernelCase is one call of a kernel: its sizes, where each slice starts in its backing array, and
// the backing arrays, filled with sentinels around the slices.
type kernelCase struct {
	kernel            testedKernel
	k, groups, j      int
	rowLen            int
	offA, offPB       int
	offRows           []int
	aBack, pbBack     []float32
	a, pb             []float32
	rowsBack          [][]float32 // the backing array of each row of c, then of the rows past len(c)
	cBack             [][]float32 // the backing array of c: its rows, then 4 rows past its length
	c                 [][]float32
	refRowsBack       [][]float32
	refC              [][]float32
	aBefore, pbBefore []float32
}

// newKernelCase lays out the slices of a call: a (k floats per row) and pb (k*4) at their offsets,
// the rows of c at theirs, each of rowLen floats with 16 sentinels after it inside its capacity,
// and c itself with 4 rows past its length inside its capacity, which the kernel must not touch.
func newKernelCase(kernel testedKernel, k, groups, j, rowLen, offset int) *kernelCase {
	rows := groups * kernel.panels * 4
	kc := &kernelCase{kernel: kernel, k: k, groups: groups, j: j, rowLen: rowLen,
		offA: offset, offPB: (offset + 5) % kernelOffsets}
	kc.aBack = make([]float32, kc.offA+rows*k+kernelOffsets)
	kc.pbBack = make([]float32, kc.offPB+k*4+kernelOffsets)
	kc.a = kc.aBack[kc.offA : kc.offA+rows*k]
	kc.pb = kc.pbBack[kc.offPB : kc.offPB+k*4]
	kc.offRows = make([]int, rows+4)
	kc.rowsBack = make([][]float32, rows+4)
	kc.refRowsBack = make([][]float32, rows+4)
	kc.cBack = make([][]float32, rows+4)
	kc.refC = make([][]float32, rows)
	for r := range rows + 4 {
		kc.offRows[r] = (offset + 3*r + 1) % kernelOffsets
		kc.rowsBack[r] = make([]float32, kc.offRows[r]+rowLen+kernelOffsets)
		kc.refRowsBack[r] = make([]float32, len(kc.rowsBack[r]))
		kc.cBack[r] = kc.rowsBack[r][kc.offRows[r] : kc.offRows[r]+rowLen : len(kc.rowsBack[r])]
		if r < rows {
			kc.refC[r] = kc.refRowsBack[r][kc.offRows[r] : kc.offRows[r]+rowLen]
		}
	}
	kc.c = kc.cBack[:rows]
	kc.aBefore = make([]float32, len(kc.aBack))
	kc.pbBefore = make([]float32, len(kc.pbBack))
	return kc
}

// run fills the inputs with fill (called on a and pb), the rest of every backing array with
// sentinels, and calls the kernel and kernelGo on copies of the same outputs.
func (kc *kernelCase) run(fill func(a, pb []float32)) {
	for i := range kc.aBack {
		kc.aBack[i] = kernelSentinel(i)
	}
	for i := range kc.pbBack {
		kc.pbBack[i] = kernelSentinel(1000 + i)
	}
	fill(kc.a, kc.pb)
	copy(kc.aBefore, kc.aBack)
	copy(kc.pbBefore, kc.pbBack)
	for r, back := range kc.rowsBack {
		for i := range back {
			back[i] = kernelSentinel(2000 + 100*r + i)
		}
		copy(kc.refRowsBack[r], back)
	}
	kc.kernel.fn(kc.a, kc.pb, kc.c, kc.k, kc.j)
	kernelGo(packed{m: len(kc.refC), k: kc.k, data: kc.a}, kc.pb, kc.refC, kc.j, 0, len(kc.refC)/4)
}

func (kc *kernelCase) String() string {
	return fmt.Sprintf("%s, k=%d, %d groups, j=%d, rows of %d floats, a at %d, pb at %d, row 0 at %d",
		kc.kernel.name, kc.k, kc.groups, kc.j, kc.rowLen, kc.offA, kc.offPB, kc.offRows[0])
}

// outputsDiffer returns how the rows of c differ from kernelGo's, every float of their backing
// arrays compared: bit for bit, but that a NaN result equals any NaN result at [j, j+4).
func (kc *kernelCase) outputsDiffer() string {
	for r := range kc.c {
		got, want := kc.rowsBack[r], kc.refRowsBack[r]
		for i := range got {
			g, w := math.Float32bits(got[i]), math.Float32bits(want[i])
			col := i - kc.offRows[r]
			if g == w || col >= kc.j && col < kc.j+4 && got[i] != got[i] && want[i] != want[i] {
				continue
			}
			return fmt.Sprintf("row %d, float %d of the row (%d of its backing array): %#08x (%v), kernelGo %#08x (%v)",
				r, col, i, g, got[i], w, want[i])
		}
	}
	return ""
}

// outsideChanged returns a float the kernel changed outside the elements 0 to len-1 of the slices
// it was given: around a, pb and each row of c in their backing arrays, inside a and pb, and in
// the rows past the length of c.
func (kc *kernelCase) outsideChanged() string {
	for i := range kc.aBack {
		if math.Float32bits(kc.aBack[i]) != math.Float32bits(kc.aBefore[i]) {
			return fmt.Sprintf("a: float %d of its backing array (a starts at %d)", i, kc.offA)
		}
	}
	for i := range kc.pbBack {
		if math.Float32bits(kc.pbBack[i]) != math.Float32bits(kc.pbBefore[i]) {
			return fmt.Sprintf("pb: float %d of its backing array (pb starts at %d)", i, kc.offPB)
		}
	}
	for r, back := range kc.rowsBack {
		for i := range back {
			inside := r < len(kc.c) && i >= kc.offRows[r] && i < kc.offRows[r]+kc.rowLen
			if !inside && math.Float32bits(back[i]) != math.Float32bits(kernelSentinel(2000+100*r+i)) {
				if r >= len(kc.c) {
					return fmt.Sprintf("row %d, past the length of c (%d rows): float %d", r, len(kc.c), i)
				}
				return fmt.Sprintf("row %d of c: float %d of its backing array, outside the row (floats %d to %d)",
					r, i, kc.offRows[r], kc.offRows[r]+kc.rowLen-1)
			}
		}
	}
	return ""
}

// forEachKernelSize calls fn for every kernel of the build and every size of the tests, the values
// of k in parallel subtests, and fails the test after 20 failures reported by fn.
func forEachKernelSize(t *testing.T, fn func(t *testing.T, kernel testedKernel, k, groups, j, rowLen int) []string) {
	if len(testedKernels) == 0 {
		t.Skip("no assembly kernel of this build runs on this CPU")
	}
	var failures atomic.Int64
	for _, kernel := range testedKernels {
		t.Run(kernel.name, func(t *testing.T) {
			for k := 0; k <= kernelMaxK; k++ {
				t.Run(fmt.Sprintf("k=%d", k), func(t *testing.T) {
					t.Parallel()
					for groups := 0; groups <= kernelMaxGroups; groups++ {
						for j := 0; j <= kernelMaxJ; j++ {
							for _, extra := range kernelRowExtras {
								for _, failure := range fn(t, kernel, k, groups, j, j+4+extra) {
									t.Error(failure)
									if failures.Add(1) >= 20 {
										t.Fatal("20 failures, the rest not run")
									}
								}
							}
						}
					}
				})
			}
		})
	}
}

// uniformInputs fills a and pb with values drawn uniformly from [-4, 4).
func uniformInputs(rng *rand.Rand) func(a, pb []float32) {
	return func(a, pb []float32) {
		for i := range a {
			a[i] = rng.Float32()*8 - 4
		}
		for i := range pb {
			pb[i] = rng.Float32()*8 - 4
		}
	}
}

// TestKernelEqualsGo: each assembly kernel of the build writes the bits kernelGo writes, at every
// size and offset of the tests, on inputs drawn uniformly from [-4, 4), on float32 values of
// uniformly random bits (NaN, infinities and subnormals among them), and with each special value
// placed in turn at every position of the first and the last vector of a and of pb, the other
// inputs uniform: in a, the first 4 floats of each of the first vectorPanels panels and the last 4
// of each of the last vectorPanels; in pb, its first and last 4 floats. A NaN result equals any NaN
// result: architectures give NaNs other signs and payloads.
func TestKernelEqualsGo(t *testing.T) {
	for _, kernel := range testedKernels {
		if kernel.vectorPanels < 1 || kernel.vectorPanels > kernel.panels {
			t.Fatalf("%s: vectorPanels is %d, not 1 to %d", kernel.name, kernel.vectorPanels, kernel.panels)
		}
	}
	forEachKernelSize(t, func(t *testing.T, kernel testedKernel, k, groups, j, rowLen int) (failures []string) {
		rng := rand.New(rand.NewPCG(uint64(k), uint64(groups*1000+j*10+rowLen)))
		check := func(kc *kernelCase, inputs string) {
			if diff := kc.outputsDiffer(); diff != "" {
				failures = append(failures, fmt.Sprintf("%s, %s: %s", kc, inputs, diff))
			}
		}
		randomBits := func(a, pb []float32) {
			for i := range a {
				a[i] = math.Float32frombits(rng.Uint32())
			}
			for i := range pb {
				pb[i] = math.Float32frombits(rng.Uint32())
			}
		}
		for offset := range kernelOffsets {
			kc := newKernelCase(kernel, k, groups, j, rowLen, offset)
			kc.run(uniformInputs(rng))
			check(kc, "uniform inputs")
			kc.run(randomBits)
			check(kc, "inputs of random bits")
		}
		// the special values, the offsets taken in turn
		n := 0
		for _, input := range []string{"a", "pb"} {
			for _, special := range kernelSpecials {
				for vec := range 2 {
					// the panels of k*4 floats whose floats a vector of the input holds: in a,
					// vectorPanels of them; in pb, its first and last 4 floats
					vectorPanels := kernel.vectorPanels
					if input == "pb" {
						vectorPanels = 1
					}
					for panel := range vectorPanels {
						for lane := range 4 {
							kc := newKernelCase(kernel, k, groups, j, rowLen, n%kernelOffsets)
							target := kc.a
							if input == "pb" {
								target = kc.pb
							}
							if len(target) < 4 {
								continue
							}
							// from the start of the input forward, from its end backward
							pos := panel*k*4 + lane
							if vec == 1 {
								pos = len(target) - panel*k*4 - 4 + lane
							}
							n++
							kc.run(func(a, pb []float32) {
								uniformInputs(rng)(a, pb)
								target[pos] = special
							})
							check(kc, fmt.Sprintf("%v at float %d of %s", special, pos, input))
						}
					}
				}
			}
		}
		return failures
	})
}

// TestKernelStaysInsideItsSlices: each assembly kernel of the build changes no float outside the
// elements 0 to len-1 of the slices it is given, at every size and offset of the tests: each slice
// sits between sentinels in its backing array, the rows of c and c itself with sentinels inside
// their capacity, which gives no right, and a and pb are left unchanged. The kernel's reads are
// held by TestKernelReadsInsideItsPages.
func TestKernelStaysInsideItsSlices(t *testing.T) {
	forEachKernelSize(t, func(t *testing.T, kernel testedKernel, k, groups, j, rowLen int) (failures []string) {
		rng := rand.New(rand.NewPCG(uint64(k), uint64(groups*1000+j*10+rowLen)))
		for offset := range kernelOffsets {
			kc := newKernelCase(kernel, k, groups, j, rowLen, offset)
			kc.run(uniformInputs(rng))
			if changed := kc.outsideChanged(); changed != "" {
				failures = append(failures, fmt.Sprintf("%s: %s changed", kc, changed))
			}
		}
		return failures
	})
}
