//go:build !transnetv2_nokernels

#include "textflag.h"

// The FMUL (by element) instructions are written as their encodings, the Go assembler having no
// mnemonic for them (it refuses VFMUL with an element operand): FMUL Vd.4S, Vn.4S, Vm.S[i], single
// precision, Q=1, is 0 Q 0 01111 1 sz L M Rm 1001 H 0 Rn Rd with sz=0, the index i = H:L and the
// register Rm on 5 bits M:Rm (Arm A64 instruction set, FMUL (by element), vector), 0x4F809000 with
// those fields. Each WORD is followed by the instruction it encodes, which TestKernelsNotFused
// decodes and compares.

// func kernelNEON(a, pb []float32, c [][]float32, k, j int)
//
// V0-V15: the accumulators, V(4g+i) row i of panel g of the group, lane q column j+q.
// V16: row kk of pb (4 columns). V17-V20: column kk of panels 0 to 3 (4 rows each).
// V21-V28: the rounded products, waiting for their FADD.
TEXT ·kernelNEON(SB), NOSPLIT, $0-88
	MOVD a_base+0(FP), R0
	MOVD pb_base+24(FP), R2
	MOVD c_base+48(FP), R3
	MOVD c_len+56(FP), R7
	MOVD k+72(FP), R4
	MOVD j+80(FP), R5
	LSR  $4, R7, R7 // groups of 4 panels
	CBZ  R7, done
	LSL  $2, R5, R5 // j in bytes
	LSL  $4, R4, R6 // the bytes of one panel: k*16

group:
	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V2.B16, V2.B16, V2.B16
	VEOR V3.B16, V3.B16, V3.B16
	VEOR V4.B16, V4.B16, V4.B16
	VEOR V5.B16, V5.B16, V5.B16
	VEOR V6.B16, V6.B16, V6.B16
	VEOR V7.B16, V7.B16, V7.B16
	VEOR V8.B16, V8.B16, V8.B16
	VEOR V9.B16, V9.B16, V9.B16
	VEOR V10.B16, V10.B16, V10.B16
	VEOR V11.B16, V11.B16, V11.B16
	VEOR V12.B16, V12.B16, V12.B16
	VEOR V13.B16, V13.B16, V13.B16
	VEOR V14.B16, V14.B16, V14.B16
	VEOR V15.B16, V15.B16, V15.B16
	MOVD R0, R8
	ADD  R6, R8, R9
	ADD  R6, R9, R10
	ADD  R6, R10, R11
	MOVD R2, R12
	MOVD R4, R13
	CBZ  R13, store // k = 0: the sums are empty, +0 is written as kernelGo writes it

kk:
	VLD1.P 16(R12), [V16.S4]
	VLD1.P 16(R8), [V17.S4]
	VLD1.P 16(R9), [V18.S4]
	VLD1.P 16(R10), [V19.S4]
	VLD1.P 16(R11), [V20.S4]
	WORD $0x4f919215 // fmul v21.4s, v16.4s, v17.s[0]
	WORD $0x4fb19216 // fmul v22.4s, v16.4s, v17.s[1]
	WORD $0x4f919a17 // fmul v23.4s, v16.4s, v17.s[2]
	WORD $0x4fb19a18 // fmul v24.4s, v16.4s, v17.s[3]
	WORD $0x4f929219 // fmul v25.4s, v16.4s, v18.s[0]
	WORD $0x4fb2921a // fmul v26.4s, v16.4s, v18.s[1]
	WORD $0x4f929a1b // fmul v27.4s, v16.4s, v18.s[2]
	WORD $0x4fb29a1c // fmul v28.4s, v16.4s, v18.s[3]
	VFADD V21.S4, V0.S4, V0.S4
	VFADD V22.S4, V1.S4, V1.S4
	VFADD V23.S4, V2.S4, V2.S4
	VFADD V24.S4, V3.S4, V3.S4
	VFADD V25.S4, V4.S4, V4.S4
	VFADD V26.S4, V5.S4, V5.S4
	VFADD V27.S4, V6.S4, V6.S4
	VFADD V28.S4, V7.S4, V7.S4
	WORD $0x4f939215 // fmul v21.4s, v16.4s, v19.s[0]
	WORD $0x4fb39216 // fmul v22.4s, v16.4s, v19.s[1]
	WORD $0x4f939a17 // fmul v23.4s, v16.4s, v19.s[2]
	WORD $0x4fb39a18 // fmul v24.4s, v16.4s, v19.s[3]
	WORD $0x4f949219 // fmul v25.4s, v16.4s, v20.s[0]
	WORD $0x4fb4921a // fmul v26.4s, v16.4s, v20.s[1]
	WORD $0x4f949a1b // fmul v27.4s, v16.4s, v20.s[2]
	WORD $0x4fb49a1c // fmul v28.4s, v16.4s, v20.s[3]
	VFADD V21.S4, V8.S4, V8.S4
	VFADD V22.S4, V9.S4, V9.S4
	VFADD V23.S4, V10.S4, V10.S4
	VFADD V24.S4, V11.S4, V11.S4
	VFADD V25.S4, V12.S4, V12.S4
	VFADD V26.S4, V13.S4, V13.S4
	VFADD V27.S4, V14.S4, V14.S4
	VFADD V28.S4, V15.S4, V15.S4
	SUBS $1, R13, R13
	BNE  kk

store:
	MOVD 0(R3), R14
	ADD  R5, R14, R14
	VST1 [V0.S4], (R14)
	MOVD 24(R3), R14
	ADD  R5, R14, R14
	VST1 [V1.S4], (R14)
	MOVD 48(R3), R14
	ADD  R5, R14, R14
	VST1 [V2.S4], (R14)
	MOVD 72(R3), R14
	ADD  R5, R14, R14
	VST1 [V3.S4], (R14)
	MOVD 96(R3), R14
	ADD  R5, R14, R14
	VST1 [V4.S4], (R14)
	MOVD 120(R3), R14
	ADD  R5, R14, R14
	VST1 [V5.S4], (R14)
	MOVD 144(R3), R14
	ADD  R5, R14, R14
	VST1 [V6.S4], (R14)
	MOVD 168(R3), R14
	ADD  R5, R14, R14
	VST1 [V7.S4], (R14)
	MOVD 192(R3), R14
	ADD  R5, R14, R14
	VST1 [V8.S4], (R14)
	MOVD 216(R3), R14
	ADD  R5, R14, R14
	VST1 [V9.S4], (R14)
	MOVD 240(R3), R14
	ADD  R5, R14, R14
	VST1 [V10.S4], (R14)
	MOVD 264(R3), R14
	ADD  R5, R14, R14
	VST1 [V11.S4], (R14)
	MOVD 288(R3), R14
	ADD  R5, R14, R14
	VST1 [V12.S4], (R14)
	MOVD 312(R3), R14
	ADD  R5, R14, R14
	VST1 [V13.S4], (R14)
	MOVD 336(R3), R14
	ADD  R5, R14, R14
	VST1 [V14.S4], (R14)
	MOVD 360(R3), R14
	ADD  R5, R14, R14
	VST1 [V15.S4], (R14)
	ADD  $384, R3, R3 // 16 rows of c
	ADD  R6, R10, R0  // the next group: the end of panel 3
	SUBS $1, R7, R7
	BNE  group

done:
	RET
