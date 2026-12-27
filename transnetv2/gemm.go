package transnetv2

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// madd returns a*b + c with the product rounded to float32 first: the explicit conversion keeps the
// compiler from fusing the two operations, so that every platform computes the same bits (see WHY
// EVERY PRODUCT IS ROUNDED BEFORE IT IS ADDED in the package documentation).
func madd(a, b, c float32) float32 {
	return float32(a*b) + c
}

// packed is a matrix of m rows (a multiple of 4) and k columns stored as panels of 4 rows, each
// panel column after column: element (i, kk) at (i/4)*k*4 + kk*4 + i%4. A panel is what the 4x4
// kernel of gemm reads in order.
type packed struct {
	m, k int
	data []float32
}

func newPacked(m, k int) packed {
	if m%4 != 0 {
		panic("packed: rows not a multiple of 4")
	}
	return packed{m: m, k: k, data: make([]float32, m*k)}
}

func (p packed) set(i, kk int, v float32) {
	p.data[(i/4)*p.k*4+kk*4+i%4] = v
}

// gemm sets c[i][j] = sum over kk of a(i, kk) * b[kk][j], for the rows of the panels [p0, p1) of
// a and every column j < n (a multiple of 4). b holds a.k rows and c the rows of a, each of at
// least n floats; pb is a scratch of at least a.k*4 floats.
//
// # WHY THE RESULT DOES NOT DEPEND ON THE THREADS
//
// Each element is the sum of its terms in the order kk = 0, 1, ..., each added by madd into a
// float32 accumulator, whoever computes it: the result does not depend on how the work is split
// between calls, nor on how many goroutines share it (see parallel).
func gemm(a packed, b, c [][]float32, n, p0, p1 int, pb []float32) {
	k := a.k
	pb = pb[:k*4]
	b = b[:k]
	for j := 0; j+4 <= n; j += 4 {
		for kk, row := range b {
			r := row[j : j+4 : j+4]
			q := pb[kk*4 : kk*4+4 : kk*4+4]
			q[0], q[1], q[2], q[3] = r[0], r[1], r[2], r[3]
		}
		kernel(a, pb, c, j, p0, p1)
	}
}

// kernelAsm, when not nil, is the assembly kernel of the architecture, computing what kernelGo
// computes for whole groups of 4 panels, the same bits: a holds the groups (k*16 floats each), c
// their rows (16 a group, each of at least j+4 floats, checked by kernel), pb as kernelGo's. It is
// set once, by the init of the architecture's kernel file (kernel_arm64.go, kernel_amd64.go, which
// chooses between the AVX-512 and the AVX kernels), and never written afterwards; it stays nil on
// the architectures without a kernel, on an amd64 CPU without AVX, and in the builds tagged
// transnetv2_nokernels, which compile no kernel and run kernelGo alone.
var kernelAsm func(a, pb []float32, c [][]float32, k, j int)

// kernelName is the name of the assembly kernel chosen for the architecture, uppercase letters and
// digits only (NEON on arm64; AVX512 or AVX on amd64), and on an amd64 CPU without AVX, where
// kernelAsm holds none, AVX: the kernel that CPU cannot run. The init of the architecture's kernel
// file sets it, together with kernelAsm, and nothing else writes it; it stays empty where the build
// holds no kernel. The reason Kernel gives is made from these two: a third variable holding it was
// rejected, as it could contradict them and would be one more thing for each init to set right.
var kernelName string

// Kernel tells which code computes the network's matrix products in this process, as kernel
// dispatches them: the name of the assembly kernel when kernelAsm holds one (NEON on arm64; on amd64
// AVX512 on a CPU that has AVX512F, AVX on one that has AVX without AVX512F), else
// the reason the Go code computes them alone: the CPU lacks the instructions of the kernel it would
// need (an amd64 CPU without AVX), or the build holds no kernel for the architecture. Exactly one of
// the two is not empty. All give the same bits; the Go code is slower (BENCHMARKS.md, TransNetV2's
// speed). It reports the choice, kernelAsm, not that kernel follows it: that is read in the source
// of kernel, not tested, and nothing is measured.
func Kernel() (name, reason string) {
	return kernelReport(kernelAsm != nil, kernelName, runtime.GOARCH)
}

// kernelReport is what Kernel returns, given whether kernelAsm holds a kernel, kernelName and the
// architecture. An architecture without a kernel and a build tagged transnetv2_nokernels get the same
// reason: telling them apart would take a file selected by the tag and one more variable, for a build
// no release ships.
func kernelReport(asm bool, name, goarch string) (string, string) {
	switch {
	case asm:
		return name, ""
	case name != "":
		return "", "this CPU has no " + name
	default:
		return "", "no assembly kernel for " + goarch + " in this build"
	}
}

// kernel sets c[i][j+q] = sum over kk of a(i, kk) * pb[kk*4+q], for q < 4 and the rows of the
// panels [p0, p1) of a: pb holds columns j to j+3 of the right-hand matrix, packed row after row
// (a.k rows of 4 floats). Each element is the sum of its terms in the order kk = 0, 1, ..., each
// added by madd into a float32 accumulator (see gemm). The whole groups of 4 panels are computed by
// kernelAsm where there is one, the rest by kernelGo. kernelAsm checks no bound: the slices it is
// given are cut here to the lengths it reads, and each row it writes is checked to hold j+4 floats,
// so that whatever kernelGo would refuse panics here first.
func kernel(a packed, pb []float32, c [][]float32, j, p0, p1 int) {
	if kernelAsm != nil {
		k := a.k
		g1 := p0 + (p1-p0)/4*4
		if g1 > p0 {
			rows := c[p0*4 : g1*4]
			for _, row := range rows {
				_ = row[j : j+4]
			}
			kernelAsm(a.data[p0*k*4:g1*k*4], pb[:k*4], rows, k, j)
			p0 = g1
		}
	}
	kernelGo(a, pb, c, j, p0, p1)
}

// kernelGo is kernel in Go, for the panels [p0, p1) one at a time.
func kernelGo(a packed, pb []float32, c [][]float32, j, p0, p1 int) {
	k := a.k
	pb = pb[:k*4]
	for p := p0; p < p1; p++ {
		ap := a.data[p*k*4 : (p+1)*k*4]
		bp := pb
		var c00, c01, c02, c03, c10, c11, c12, c13 float32
		var c20, c21, c22, c23, c30, c31, c32, c33 float32
		for len(ap) >= 4 && len(bp) >= 4 {
			a0, a1, a2, a3 := ap[0], ap[1], ap[2], ap[3]
			b0, b1, b2, b3 := bp[0], bp[1], bp[2], bp[3]
			c00 = madd(a0, b0, c00)
			c01 = madd(a0, b1, c01)
			c02 = madd(a0, b2, c02)
			c03 = madd(a0, b3, c03)
			c10 = madd(a1, b0, c10)
			c11 = madd(a1, b1, c11)
			c12 = madd(a1, b2, c12)
			c13 = madd(a1, b3, c13)
			c20 = madd(a2, b0, c20)
			c21 = madd(a2, b1, c21)
			c22 = madd(a2, b2, c22)
			c23 = madd(a2, b3, c23)
			c30 = madd(a3, b0, c30)
			c31 = madd(a3, b1, c31)
			c32 = madd(a3, b2, c32)
			c33 = madd(a3, b3, c33)
			ap, bp = ap[4:], bp[4:]
		}
		r := c[p*4][j : j+4 : j+4]
		r[0], r[1], r[2], r[3] = c00, c01, c02, c03
		r = c[p*4+1][j : j+4 : j+4]
		r[0], r[1], r[2], r[3] = c10, c11, c12, c13
		r = c[p*4+2][j : j+4 : j+4]
		r[0], r[1], r[2], r[3] = c20, c21, c22, c23
		r = c[p*4+3][j : j+4 : j+4]
		r[0], r[1], r[2], r[3] = c30, c31, c32, c33
	}
}

// parallel runs fn(worker, i) for every i < n on workers goroutines at most, each taking the next i
// when it is done with one, and returns when every call has returned: worker is in [0, workers)
// and identifies the scratch a call may use. Each call computes whole elements of its own, in a
// fixed order, so the result is the same whatever the number of goroutines.
func parallel(workers, n int, fn func(worker, i int)) {
	workers = min(workers, n)
	if workers <= 1 {
		for i := range n {
			fn(0, i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(w, i)
			}
		})
	}
	wg.Wait()
}
