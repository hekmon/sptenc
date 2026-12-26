//go:build !transnetv2_nokernels

package transnetv2

import "golang.org/x/sys/cpu"

// Neither AVX-512 nor AVX is on every CPU Go's amd64 port runs on: the AVX-512 kernel is used when
// the CPU has AVX512F, since its instructions are AVX512F ones but for six VEX forms of plain AVX,
// which every CPU with AVX512F has (kernelAVX512), else the AVX kernel when it has AVX, since every
// instruction of it is an AVX or general-purpose one (kernelAVX), else the Go code, each feature
// counted only with the operating system saving its registers: cpu.X86.HasAVX requires it of the
// vector registers, and cpu.X86.HasAVX512F requires it of the opmask and ZMM registers besides.
// AVX2 is not read: neither kernel uses an instruction of it (TestAVXKernelForms,
// TestAVX512KernelForms), and every CPU with AVX512F has it anyway. kernelName names the kernel
// chosen, and AVX when none is, so that Kernel can say which kernel this CPU lacks: the one a CPU
// without AVX would need first.
func init() {
	switch {
	case cpu.X86.HasAVX512F:
		kernelAsm = kernelAVX512
		kernelName = "AVX512"
	case cpu.X86.HasAVX:
		kernelAsm = kernelAVX
		kernelName = "AVX"
	default:
		kernelName = "AVX"
	}
}

// kernelAVX is kernelAsm in AVX assembly (kernel_amd64.s): for each group of 4 panels of a (k*16
// floats), the 16 rows of c it starts at get c[r][j+q] = sum over kk of a(r, kk) * pb[kk*4+q], for
// q < 4, len(c)/16 groups; k = 0 writes +0. Vectorised across outputs, never inside a sum: each of
// the 8 lanes of an accumulator is one element (the 4 rows of two panels, for one column q), its
// terms added in the order kk = 0, 1, ..., each product rounded to float32 by a VMULPS before a
// VADDPS adds it (no fused multiply-add), into one accumulator starting at +0: the operations of
// madd in kernelGo, on the same values in the same order, so the same bits. It checks no bound: a
// must hold len(c)/16 groups, pb k*4 floats and each row of c j+4 floats (kernel cuts and checks
// them), and it reads and writes no float outside them. Every instruction of it is an AVX or a
// general-purpose one, VBROADCASTSS in its memory form (its register form is AVX2) and the zeroing
// by VXORPS on Y registers, so an AVX CPU without AVX2 runs it: the forms it may use are held by
// avxKernelProblems, which refuses an operand naming a Z register, the register form of
// VBROADCASTSS, a mask register, an encoded word and a mnemonic outside its list.
//
//go:noescape
func kernelAVX(a, pb []float32, c [][]float32, k, j int)

// kernelAVX512 is kernelAsm in AVX-512 assembly (kernel_avx512_amd64.s), with the arguments, the
// groups and the results of kernelAVX: for each group of 4 panels of a (k*16 floats), the 16 rows
// of c it starts at get c[r][j+q] = sum over kk of a(r, kk) * pb[kk*4+q], for q < 4, len(c)/16
// groups; k = 0 writes +0. Vectorised across outputs, never inside a sum: each of the 16 lanes of
// an accumulator is one element (the 4 rows of the 4 panels, for one column q), its terms added in
// the order kk = 0, 1, ..., each product rounded to float32 by a VMULPS before a VADDPS adds it (no
// fused multiply-add, no rounding override, no mask), into one accumulator starting at +0: the
// operations of madd in kernelGo, on the same values in the same order, so the same bits. Its
// vector instructions are AVX512F ones at 512 bits, but for the five VMOVUPS moving 16 bytes
// through an X register and VZEROUPPER, VEX forms of plain AVX, which every CPU with AVX512F
// has, this kernel being chosen on AVX512F alone; the forms it may use are held by
// avx512KernelProblems, which refuses a mnemonic outside its lists, a mnemonic carrying a suffix,
// a mask register, an encoded word, an X or Y register the kernel may not name there and the AVX2
// forms of its mnemonics. It checks
// no bound: a must hold len(c)/16 groups, pb k*4 floats and each row of c j+4 floats (kernel cuts
// and checks them), and it reads and writes no float outside them.
//
//go:noescape
func kernelAVX512(a, pb []float32, c [][]float32, k, j int)
