//go:build !transnetv2_nokernels

package transnetv2

import "golang.org/x/sys/cpu"

// AVX2 is not on every CPU Go's amd64 port runs on: the kernel is used only when the CPU has it,
// with the operating system saving the vector registers, which cpu.X86.HasAVX2 includes. kernelName
// is set either way, so that Kernel can say which kernel this CPU lacks.
func init() {
	if cpu.X86.HasAVX2 {
		kernelAsm = kernelAVX2
	}
	kernelName = "AVX2"
}

// kernelAVX2 is kernelAsm in AVX assembly (kernel_amd64.s): for each group of 4 panels of a (k*16
// floats), the 16 rows of c it starts at get c[r][j+q] = sum over kk of a(r, kk) * pb[kk*4+q], for
// q < 4, len(c)/16 groups; k = 0 writes +0. Vectorised across outputs, never inside a sum: each of
// the 8 lanes of an accumulator is one element (the 4 rows of two panels, for one column q), its
// terms added in the order kk = 0, 1, ..., each product rounded to float32 by a VMULPS before a
// VADDPS adds it (no fused multiply-add), into one accumulator starting at +0: the operations of
// madd in kernelGo, on the same values in the same order, so the same bits. It checks no bound: a
// must hold len(c)/16 groups, pb k*4 floats and each row of c j+4 floats (kernel cuts and checks
// them), and it reads and writes no float outside them.
//
//go:noescape
func kernelAVX2(a, pb []float32, c [][]float32, k, j int)
