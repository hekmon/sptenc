//go:build !transnetv2_nokernels

package transnetv2

// Advanced SIMD (NEON) is part of every CPU Go's arm64 port runs on: the kernel needs no detection.
func init() {
	kernelAsm = kernelNEON
	kernelName = "NEON"
}

// kernelNEON is kernelAsm in NEON assembly (kernel_arm64.s): for each group of 4 panels of a (k*16
// floats), the 16 rows of c it starts at get c[r][j+q] = sum over kk of a(r, kk) * pb[kk*4+q], for
// q < 4, len(c)/16 groups; k = 0 writes +0. Vectorised across the 4 columns q, never inside a sum:
// each lane is one element, its terms added in the order kk = 0, 1, ..., each product rounded to
// float32 by a FMUL before a FADD adds it (no fused multiply-add), into one accumulator starting at
// +0: the operations of madd in kernelGo, on the same values in the same order, so the same bits.
// It checks no bound: a must hold len(c)/16 groups, pb k*4 floats and each row of c j+4 floats
// (kernel cuts and checks them).
//
//go:noescape
func kernelNEON(a, pb []float32, c [][]float32, k, j int)
