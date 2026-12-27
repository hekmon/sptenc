//go:build !transnetv2_nokernels

#include "textflag.h"

// func kernelAVX512(a, pb []float32, c [][]float32, k, j int)
//
// The 16 lanes of an accumulator are the 4 rows of each of the 4 panels of the group, for one
// column j+q: Zq, lane 4p+i holding row i of panel p. Each step kk loads column kk of the 4 panels
// (4 floats each) into Z4, one 128-bit block per panel, broadcasts pb[kk*4+q] into Z5 to Z8,
// multiplies into Z9 to Z12 and adds those rounded products to the accumulators. The loads read
// exactly the floats of a and pb, a 16 bytes at a time and pb 4 bytes at a time. Once the sums are
// done, the 4 accumulators are transposed in each of their 128-bit blocks (unpack instructions,
// which move bits and compute nothing) into rows of 4 columns, block p of Z(12+i) holding row i of
// panel p, each stored with a 16-byte store at c[r][j:j+4].
//
// AX: the panels of the group, R8 to R11 the start of each of its 4 panels. BX: pb. CX: the rows
// of c of the group. DX: k*16, the bytes of a panel and of pb. SI: j*4. DI: kk*16. R12: the
// groups left. R13: the row being stored.
//
// Of its 86 instructions, 6 need no AVX-512: the five VMOVUPS of 16 bytes through an X register and
// VZEROUPPER, VEX forms of plain AVX. 39 are AVX512F ones at 512 bits, 41 general-purpose ones.
TEXT ·kernelAVX512(SB), NOSPLIT, $0-88
	MOVQ a_base+0(FP), AX
	MOVQ pb_base+24(FP), BX
	MOVQ c_base+48(FP), CX
	MOVQ c_len+56(FP), R12
	MOVQ k+72(FP), DX
	MOVQ j+80(FP), SI
	SHRQ $4, R12 // groups of 4 panels
	JZ   done
	SHLQ $2, SI  // j in bytes
	SHLQ $4, DX  // the bytes of one panel: k*16

group:
	VPXORD Z0, Z0, Z0
	VPXORD Z1, Z1, Z1
	VPXORD Z2, Z2, Z2
	VPXORD Z3, Z3, Z3
	MOVQ AX, R8
	LEAQ (R8)(DX*1), R9
	LEAQ (R9)(DX*1), R10
	LEAQ (R10)(DX*1), R11
	XORQ DI, DI
	TESTQ DX, DX
	JZ   store // k = 0: the sums are empty, +0 is written as kernelGo writes it

kk:
	VMOVUPS      (R8)(DI*1), X4
	VINSERTF32X4 $1, (R9)(DI*1), Z4, Z4
	VINSERTF32X4 $2, (R10)(DI*1), Z4, Z4
	VINSERTF32X4 $3, (R11)(DI*1), Z4, Z4
	VBROADCASTSS 0(BX)(DI*1), Z5
	VBROADCASTSS 4(BX)(DI*1), Z6
	VBROADCASTSS 8(BX)(DI*1), Z7
	VBROADCASTSS 12(BX)(DI*1), Z8
	VMULPS       Z5, Z4, Z9
	VMULPS       Z6, Z4, Z10
	VMULPS       Z7, Z4, Z11
	VMULPS       Z8, Z4, Z12
	VADDPS       Z9, Z0, Z0
	VADDPS       Z10, Z1, Z1
	VADDPS       Z11, Z2, Z2
	VADDPS       Z12, Z3, Z3
	ADDQ         $16, DI
	CMPQ         DI, DX
	JNE          kk

store:
	VUNPCKLPS Z1, Z0, Z8   // r0q0 r0q1 r1q0 r1q1, in each block
	VUNPCKHPS Z1, Z0, Z9   // r2q0 r2q1 r3q0 r3q1
	VUNPCKLPS Z3, Z2, Z10  // r0q2 r0q3 r1q2 r1q3
	VUNPCKHPS Z3, Z2, Z11  // r2q2 r2q3 r3q2 r3q3
	VUNPCKLPD Z10, Z8, Z12 // row 0
	VUNPCKHPD Z10, Z8, Z13 // row 1
	VUNPCKLPD Z11, Z9, Z14 // row 2
	VUNPCKHPD Z11, Z9, Z15 // row 3
	// panel 0: rows 0 to 3
	MOVQ         0(CX), R13
	VMOVUPS      X12, (R13)(SI*1)
	MOVQ         24(CX), R13
	VMOVUPS      X13, (R13)(SI*1)
	MOVQ         48(CX), R13
	VMOVUPS      X14, (R13)(SI*1)
	MOVQ         72(CX), R13
	VMOVUPS      X15, (R13)(SI*1)
	// panel 1: rows 4 to 7
	MOVQ         96(CX), R13
	VEXTRACTF32X4 $1, Z12, (R13)(SI*1)
	MOVQ         120(CX), R13
	VEXTRACTF32X4 $1, Z13, (R13)(SI*1)
	MOVQ         144(CX), R13
	VEXTRACTF32X4 $1, Z14, (R13)(SI*1)
	MOVQ         168(CX), R13
	VEXTRACTF32X4 $1, Z15, (R13)(SI*1)
	// panel 2: rows 8 to 11
	MOVQ         192(CX), R13
	VEXTRACTF32X4 $2, Z12, (R13)(SI*1)
	MOVQ         216(CX), R13
	VEXTRACTF32X4 $2, Z13, (R13)(SI*1)
	MOVQ         240(CX), R13
	VEXTRACTF32X4 $2, Z14, (R13)(SI*1)
	MOVQ         264(CX), R13
	VEXTRACTF32X4 $2, Z15, (R13)(SI*1)
	// panel 3: rows 12 to 15
	MOVQ         288(CX), R13
	VEXTRACTF32X4 $3, Z12, (R13)(SI*1)
	MOVQ         312(CX), R13
	VEXTRACTF32X4 $3, Z13, (R13)(SI*1)
	MOVQ         336(CX), R13
	VEXTRACTF32X4 $3, Z14, (R13)(SI*1)
	MOVQ         360(CX), R13
	VEXTRACTF32X4 $3, Z15, (R13)(SI*1)
	ADDQ $384, CX        // 16 rows of c
	LEAQ (R11)(DX*1), AX // the next group: the end of panel 3
	DECQ R12
	JNZ  group
	VZEROUPPER

done:
	RET
