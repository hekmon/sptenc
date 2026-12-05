//go:build !transnetv2_nokernels

#include "textflag.h"

// func kernelAVX2(a, pb []float32, c [][]float32, k, j int)
//
// The 8 lanes of an accumulator are the 4 rows of panel 2p of the group (lanes 0 to 3) and of panel
// 2p+1 (lanes 4 to 7), for one column j+q: Y(4p+q). Each step kk loads column kk of the 4 panels
// (4 floats each) into Y8 (panels 0 and 1) and Y9 (panels 2 and 3), broadcasts pb[kk*4+q] into
// Y10 to Y13, multiplies into Y14 and Y15 and adds those rounded products to the accumulators.
// The loads read exactly the floats of a and pb, a 16 bytes at a time and pb 4 bytes at a time.
// Once the sums are done, the 4 accumulators of each pair of panels are transposed in their two
// 128-bit halves (unpack instructions, which move bits and compute nothing) into rows of 4
// columns, each stored with a 16-byte store at c[r][j:j+4].
//
// AX: the panels of the group, R8 to R11 the start of each of its 4 panels. BX: pb. CX: the rows
// of c of the group. DX: k*16, the bytes of a panel and of pb. SI: j*4. DI: kk*16. R12: the
// groups left. R13: the row being stored.
TEXT ·kernelAVX2(SB), NOSPLIT, $0-88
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
	VXORPS Y0, Y0, Y0
	VXORPS Y1, Y1, Y1
	VXORPS Y2, Y2, Y2
	VXORPS Y3, Y3, Y3
	VXORPS Y4, Y4, Y4
	VXORPS Y5, Y5, Y5
	VXORPS Y6, Y6, Y6
	VXORPS Y7, Y7, Y7
	MOVQ AX, R8
	LEAQ (R8)(DX*1), R9
	LEAQ (R9)(DX*1), R10
	LEAQ (R10)(DX*1), R11
	XORQ DI, DI
	TESTQ DX, DX
	JZ   store // k = 0: the sums are empty, +0 is written as kernelGo writes it

kk:
	VMOVUPS     (R8)(DI*1), X8
	VINSERTF128 $1, (R9)(DI*1), Y8, Y8
	VMOVUPS     (R10)(DI*1), X9
	VINSERTF128 $1, (R11)(DI*1), Y9, Y9
	VBROADCASTSS 0(BX)(DI*1), Y10
	VBROADCASTSS 4(BX)(DI*1), Y11
	VBROADCASTSS 8(BX)(DI*1), Y12
	VBROADCASTSS 12(BX)(DI*1), Y13
	VMULPS Y10, Y8, Y14
	VMULPS Y10, Y9, Y15
	VADDPS Y14, Y0, Y0
	VADDPS Y15, Y4, Y4
	VMULPS Y11, Y8, Y14
	VMULPS Y11, Y9, Y15
	VADDPS Y14, Y1, Y1
	VADDPS Y15, Y5, Y5
	VMULPS Y12, Y8, Y14
	VMULPS Y12, Y9, Y15
	VADDPS Y14, Y2, Y2
	VADDPS Y15, Y6, Y6
	VMULPS Y13, Y8, Y14
	VMULPS Y13, Y9, Y15
	VADDPS Y14, Y3, Y3
	VADDPS Y15, Y7, Y7
	ADDQ $16, DI
	CMPQ DI, DX
	JNE  kk

store:
	// panels 0 and 1: rows 0 to 3 in the low halves, 4 to 7 in the high ones
	VUNPCKLPS Y1, Y0, Y8  // r0q0 r0q1 r1q0 r1q1
	VUNPCKHPS Y1, Y0, Y9  // r2q0 r2q1 r3q0 r3q1
	VUNPCKLPS Y3, Y2, Y10 // r0q2 r0q3 r1q2 r1q3
	VUNPCKHPS Y3, Y2, Y11 // r2q2 r2q3 r3q2 r3q3
	VUNPCKLPD Y10, Y8, Y12 // row 0
	VUNPCKHPD Y10, Y8, Y13 // row 1
	VUNPCKLPD Y11, Y9, Y14 // row 2
	VUNPCKHPD Y11, Y9, Y15 // row 3
	MOVQ 0(CX), R13
	VMOVUPS X12, (R13)(SI*1)
	MOVQ 96(CX), R13
	VEXTRACTF128 $1, Y12, (R13)(SI*1)
	MOVQ 24(CX), R13
	VMOVUPS X13, (R13)(SI*1)
	MOVQ 120(CX), R13
	VEXTRACTF128 $1, Y13, (R13)(SI*1)
	MOVQ 48(CX), R13
	VMOVUPS X14, (R13)(SI*1)
	MOVQ 144(CX), R13
	VEXTRACTF128 $1, Y14, (R13)(SI*1)
	MOVQ 72(CX), R13
	VMOVUPS X15, (R13)(SI*1)
	MOVQ 168(CX), R13
	VEXTRACTF128 $1, Y15, (R13)(SI*1)
	// panels 2 and 3: rows 8 to 11 in the low halves, 12 to 15 in the high ones
	VUNPCKLPS Y5, Y4, Y8  // r0q0 r0q1 r1q0 r1q1
	VUNPCKHPS Y5, Y4, Y9  // r2q0 r2q1 r3q0 r3q1
	VUNPCKLPS Y7, Y6, Y10 // r0q2 r0q3 r1q2 r1q3
	VUNPCKHPS Y7, Y6, Y11 // r2q2 r2q3 r3q2 r3q3
	VUNPCKLPD Y10, Y8, Y12 // row 0
	VUNPCKHPD Y10, Y8, Y13 // row 1
	VUNPCKLPD Y11, Y9, Y14 // row 2
	VUNPCKHPD Y11, Y9, Y15 // row 3
	MOVQ 192(CX), R13
	VMOVUPS X12, (R13)(SI*1)
	MOVQ 288(CX), R13
	VEXTRACTF128 $1, Y12, (R13)(SI*1)
	MOVQ 216(CX), R13
	VMOVUPS X13, (R13)(SI*1)
	MOVQ 312(CX), R13
	VEXTRACTF128 $1, Y13, (R13)(SI*1)
	MOVQ 240(CX), R13
	VMOVUPS X14, (R13)(SI*1)
	MOVQ 336(CX), R13
	VEXTRACTF128 $1, Y14, (R13)(SI*1)
	MOVQ 264(CX), R13
	VMOVUPS X15, (R13)(SI*1)
	MOVQ 360(CX), R13
	VEXTRACTF128 $1, Y15, (R13)(SI*1)
	ADDQ $384, CX // 16 rows of c
	LEAQ (R11)(DX*1), AX // the next group: the end of panel 3
	DECQ R12
	JNZ  group
	VZEROUPPER

done:
	RET
