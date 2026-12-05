package transnetv2

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// TestKernelEqualsGoOnAnyPanelCount: kernel, called as gemm and the spatial convolutions call it (a
// packed matrix, pb of a.k*4 floats, c holding a row per row of a, the panels [p0, p1)), writes the
// bits kernelGo alone writes for the same panels, over 0 to 9 panels (no whole group of 4, one, one
// and 1 to 3 more, two, two and one more) starting at panel 0 and at panel 3, k at 0, 1, 3, 8 and
// 17, j at 0 and 5, on seeded inputs uniform in [-4, 4), and changes no float of c outside columns
// j to j+3 of the rows of those panels, nor any float of a.data or pb: both are bit for bit what
// they were before the call. With a kernel, whole groups go to the assembly kernel and the panels
// left over to kernelGo. It holds the equality of the results, not which code computed them: a
// kernel computing nothing, kernelGo computing every panel, passes it. In the build tagged
// transnetv2_nokernels kernel runs kernelGo alone, and the test compares kernelGo with itself.
func TestKernelEqualsGoOnAnyPanelCount(t *testing.T) {
	sentinel := func(r, i int) float32 { return math.Float32frombits(0x5a5a0000 + uint32(r*100+i)) }
	for _, k := range []int{0, 1, 3, 8, 17} {
		for _, j := range []int{0, 5} {
			for _, p0 := range []int{0, 3} {
				for n := 0; n <= 9; n++ {
					rng := rand.New(rand.NewPCG(uint64(k), uint64(j*1000+p0*100+n)))
					p1 := p0 + n
					a := newPacked((p1+2)*4, k) // two panels past p1, whose rows of c must stay unchanged
					for i := range a.data {
						a.data[i] = rng.Float32()*8 - 4
					}
					pb := make([]float32, k*4)
					for i := range pb {
						pb[i] = rng.Float32()*8 - 4
					}
					rowLen := j + 4 + 3
					c := make([][]float32, a.m)
					ref := make([][]float32, a.m)
					for r := range c {
						c[r] = make([]float32, rowLen)
						for i := range c[r] {
							c[r][i] = sentinel(r, i)
						}
						ref[r] = append([]float32(nil), c[r]...)
					}
					aBefore := append([]float32(nil), a.data...)
					pbBefore := append([]float32(nil), pb...)
					kernel(a, pb, c, j, p0, p1)
					name := fmt.Sprintf("k=%d, j=%d, panels %d to %d", k, j, p0, p1)
					for i := range a.data {
						if math.Float32bits(a.data[i]) != math.Float32bits(aBefore[i]) {
							t.Fatalf("%s: kernel changed a.data[%d]: %#08x, was %#08x",
								name, i, math.Float32bits(a.data[i]), math.Float32bits(aBefore[i]))
						}
					}
					for i := range pb {
						if math.Float32bits(pb[i]) != math.Float32bits(pbBefore[i]) {
							t.Fatalf("%s: kernel changed pb[%d]: %#08x, was %#08x",
								name, i, math.Float32bits(pb[i]), math.Float32bits(pbBefore[i]))
						}
					}
					kernelGo(a, pb, ref, j, p0, p1)
					for r := range c {
						for i := range c[r] {
							got, want := math.Float32bits(c[r][i]), math.Float32bits(ref[r][i])
							if got != want {
								t.Fatalf("%s: row %d, float %d: %#08x (%v), kernelGo %#08x (%v)",
									name, r, i, got, c[r][i], want, ref[r][i])
							}
							inside := r >= p0*4 && r < p1*4 && i >= j && i < j+4
							if !inside && got != math.Float32bits(sentinel(r, i)) {
								t.Fatalf("%s: row %d, float %d changed, outside the panels' columns j to j+3", name, r, i)
							}
						}
					}
				}
			}
		}
	}
}
