//go:build !transnetv2_nokernels

package transnetv2

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fusedMnemonic matches the mnemonics of the fused multiply-adds, as go tool objdump writes them
// (Go's syntax, then the GNU one after //): arm64 FMADD, FMSUB, FNMADD, FNMSUB, FMLA and FMLS, with
// or without a V prefix and whatever their suffix, and amd64 every VFMADD, VFMSUB, VFNMADD and
// VFNMSUB.
var fusedMnemonic = regexp.MustCompile(`(?i)^(V?(FMADD|FMSUB|FNMADD|FNMSUB|FMLA|FMLS)|VFMADD|VFMSUB|VFNMADD|VFNMSUB)`)

// encodedInstruction is an instruction a kernel's source may write as an encoded WORD: the words w
// with w&mask == value, each the non-fused instruction decode writes, in the GNU syntax.
type encodedInstruction struct {
	goarch      string
	mask, value uint32
	decode      func(w uint32) string
}

// encodedInstructions lists the only encodings the kernels may write as a WORD or a BYTE.
var encodedInstructions = []encodedInstruction{{
	// FMUL (by element), vector, single precision, Q=1: 0 1 0 01111 1 0 L M Rm 1001 H 0 Rn Rd. A
	// multiplication alone, rounded to float32; FMLA (by element) differs by its opcode, 0001.
	goarch: "arm64", mask: 0xFFC0F400, value: 0x4F809000,
	decode: func(w uint32) string {
		rd, rn, rm := w&31, w>>5&31, w>>16&31
		index := w>>11&1<<1 | w>>21&1
		return fmt.Sprintf("fmul v%d.4s, v%d.4s, v%d.s[%d]", rd, rn, rm, index)
	},
}}

// avx512Kernel is the AVX-512 kernel: its file, and the function whose text avx512Mnemonics holds.
const (
	avx512KernelFile     = "kernel_avx512_amd64.s"
	avx512KernelFunction = "kernelAVX512"
)

// avx512Mnemonics are the vector instructions the AVX-512 kernel may use, each with the CPU feature
// its 512-bit form needs, all of AVX512F, the foundation every CPU with AVX-512 has: multiply, add,
// moves, broadcasts, inserts and extracts, unpacks, shuffles and permutes, which move bits, and the
// zeroing of a register by an exclusive or of its integers. Not listed, among others: VXORPS,
// VINSERTF32X8, VEXTRACTF32X8 and VBROADCASTF32X8, which need AVX512DQ on ZMM registers; the aligned
// moves, the kernel being given no alignment; every fused multiply-add.
var avx512Mnemonics = map[string]string{
	"VMOVUPS":         "AVX512F",
	"VBROADCASTSS":    "AVX512F",
	"VBROADCASTF32X4": "AVX512F",
	"VINSERTF32X4":    "AVX512F",
	"VEXTRACTF32X4":   "AVX512F",
	"VINSERTF64X4":    "AVX512F",
	"VEXTRACTF64X4":   "AVX512F",
	"VMULPS":          "AVX512F",
	"VADDPS":          "AVX512F",
	"VPXORD":          "AVX512F",
	"VPXORQ":          "AVX512F",
	"VUNPCKLPS":       "AVX512F",
	"VUNPCKHPS":       "AVX512F",
	"VUNPCKLPD":       "AVX512F",
	"VUNPCKHPD":       "AVX512F",
	"VSHUFPS":         "AVX512F",
	"VSHUFF32X4":      "AVX512F",
	"VPERMPS":         "AVX512F",
	"VPERMILPS":       "AVX512F",
	"VPERMT2PS":       "AVX512F",
	"VPERMI2PS":       "AVX512F",
}

// avx512OtherMnemonics are the other instructions the AVX-512 kernel may use: general-purpose
// instructions on addresses and counters, jumps, VZEROUPPER and RET.
var avx512OtherMnemonics = []string{
	"MOVQ", "LEAQ", "ADDQ", "SUBQ", "SHLQ", "SHRQ", "XORQ", "TESTQ", "CMPQ", "DECQ", "INCQ",
	"JMP", "JZ", "JNZ", "JE", "JNE", "VZEROUPPER", "RET",
}

// maskRegister matches an operand naming an opmask register, K0 to K7.
var maskRegister = regexp.MustCompile(`(^|[^A-Za-z0-9_])K[0-7]($|[^A-Za-z0-9_])`)

// checkAVX512KernelText checks the text of the AVX-512 kernel in its source, from its TEXT line to
// the next one or the end of the file: no line holding a ; (one statement a line), no BYTE, WORD,
// LONG or QUAD directive, and every instruction (a line that is not empty, a label alone, a comment
// or the TEXT line) one of avx512Mnemonics or avx512OtherMnemonics, its mnemonic without a suffix
// (no embedded rounding, no suppressed exceptions, no zeroing) and no operand a mask register (no
// merging). It returns the number of instructions read.
func checkAVX512KernelText(t *testing.T) int {
	t.Helper()
	for mnemonic, feature := range avx512Mnemonics {
		if feature != "AVX512F" {
			t.Errorf("avx512Mnemonics: %s listed with %s, not AVX512F", mnemonic, feature)
		}
	}
	raw, err := os.ReadFile(avx512KernelFile)
	if err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`^TEXT\s+·(\w+)\(SB\)`)
	label := regexp.MustCompile(`^\w+:`)
	directive := regexp.MustCompile(`\b(BYTE|WORD|LONG|QUAD)\b`)
	inside, found, instructions := false, false, 0
	for n, line := range strings.Split(string(raw), "\n") {
		where := fmt.Sprintf("%s:%d", avx512KernelFile, n+1)
		if m := text.FindStringSubmatch(line); m != nil {
			inside = m[1] == avx512KernelFunction
			found = found || inside
			continue
		}
		if !inside {
			continue
		}
		if strings.Contains(line, ";") {
			t.Errorf("%s: a ; in the kernel's text, one statement a line: %s", where, strings.TrimSpace(line))
		}
		code, _, _ := strings.Cut(line, "//")
		code = strings.TrimSpace(code)
		if directive.MatchString(code) {
			t.Errorf("%s: an encoded instruction in the kernel's text: %s", where, code)
			continue
		}
		if l := label.FindString(code); l != "" {
			code = strings.TrimSpace(code[len(l):])
		}
		if code == "" {
			continue
		}
		instructions++
		mnemonic, operands, _ := strings.Cut(code, " ")
		switch {
		case strings.Contains(mnemonic, "."):
			t.Errorf("%s: %s carries a suffix: %s", where, mnemonic, code)
		case maskRegister.MatchString(operands):
			t.Errorf("%s: a mask register operand: %s", where, code)
		case avx512Mnemonics[mnemonic] == "" && !slices.Contains(avx512OtherMnemonics, mnemonic):
			t.Errorf("%s: %s is not an instruction the AVX-512 kernel may use: %s", where, mnemonic, code)
		}
	}
	if !found {
		t.Errorf("%s: no TEXT line of %s", avx512KernelFile, avx512KernelFunction)
	}
	return instructions
}

// avxKernel is the AVX kernel: its file, and the function whose text avxMnemonics holds.
const (
	avxKernelFile     = "kernel_amd64.s"
	avxKernelFunction = "kernelAVX"
)

// avxMnemonics are the vector instructions the AVX kernel may use, each with the CPU feature the
// form it uses needs, all of AVX, which is why a CPU with AVX and without AVX2 runs this kernel:
// multiply, add, the unaligned moves, the broadcast of one float from memory, the insert and the
// extract of a 128-bit half, the unpacks, which move bits, the zeroing of a register by an
// exclusive or of its floats, and VZEROUPPER. The widths are not in this list: avxKernelProblems
// refuses an operand naming a ZMM register whatever the mnemonic, since VMULPS, VADDPS, VMOVUPS and
// the unpacks need AVX512F on ZMM registers and VXORPS needs AVX512DQ, it refuses an X or Y
// register numbered 16 or above, which the assembler encodes as EVEX whatever the width, and it
// refuses the register form of VBROADCASTSS, which is AVX2 where its memory form is AVX. Not
// listed, among others:
// VPERMPS, VPBROADCASTD and the other moves of bits AVX2 adds; the aligned moves, the kernel being
// given no alignment; every fused multiply-add.
var avxMnemonics = map[string]string{
	"VMOVUPS":      "AVX",
	"VBROADCASTSS": "AVX",
	"VINSERTF128":  "AVX",
	"VEXTRACTF128": "AVX",
	"VMULPS":       "AVX",
	"VADDPS":       "AVX",
	"VXORPS":       "AVX",
	"VUNPCKLPS":    "AVX",
	"VUNPCKHPS":    "AVX",
	"VUNPCKLPD":    "AVX",
	"VUNPCKHPD":    "AVX",
	"VZEROUPPER":   "AVX",
}

// avxOtherMnemonics are the other instructions the AVX kernel may use: general-purpose instructions
// on addresses and counters, jumps and RET.
var avxOtherMnemonics = []string{
	"MOVQ", "LEAQ", "ADDQ", "SUBQ", "SHLQ", "SHRQ", "XORQ", "TESTQ", "CMPQ", "DECQ", "INCQ",
	"JMP", "JZ", "JNZ", "JE", "JNE", "RET",
}

// zRegister matches an operand naming a ZMM register, Z0 to Z31: the 512-bit form of every vector
// instruction of this kernel needs AVX512F, VXORPS AVX512DQ, which an AVX CPU does not have.
var zRegister = regexp.MustCompile(`(^|[^A-Za-z0-9_])Z(3[01]|[12]?[0-9])($|[^A-Za-z0-9_])`)

// highVectorRegister matches an operand naming an X or Y register numbered 16 or above, X16 to X31
// and Y16 to Y31: those registers are reachable in the EVEX encoding alone, so the assembler
// encodes an instruction naming one as EVEX whatever the width of its operands, which needs
// AVX512VL with AVX512F. VMULPS Y20, Y21, Y22 assembles to 62a1542059f4 and VMOVUPS (R8), X16 to
// 62c17c081000, both EVEX (the leading 62), where this kernel's own instructions on Y0 to Y15 are
// VEX (c4 or c5) and run on a CPU with AVX alone.
var highVectorRegister = regexp.MustCompile(`(^|[^A-Za-z0-9_])[XY](1[6-9]|2[0-9]|3[01])($|[^A-Za-z0-9_])`)

// vectorRegister matches an operand that is a vector register alone, X, Y or Z with its number: a
// VBROADCASTSS reading one is the AVX2 form of that instruction, where the memory form is AVX.
var vectorRegister = regexp.MustCompile(`^[XYZ](3[01]|[12]?[0-9])$`)

// jumpTarget matches the target of a jump that stays inside the text of a function: the name of a
// label of that text, which begins with a lower-case letter, as this kernel's four labels do. The
// Go assembler reads a bare word in jump position as a label of the function it is in and nothing
// else, a register name being spelled in capitals (JMP ax is "undefined label ax", and a bare word
// names no symbol: JMP other, with a func other declared, is "undefined label other"), so the
// targets this does not match are the ones that leave the text: another symbol
// (JMP ·kernelAVX512(SB), JMP other(SB)), a register, through which the assembler jumps to an
// address the text does not hold (JMP AX, ffe0, every one of AX, BX, CX, DX, SI, DI, BP, SP and R8
// to R15 assembling), memory (JMP (AX), JMP 8(AX)), an absolute address (JMP 1, ff242501000000),
// an offset from the program counter (JMP -2(PC)) and an immediate (JMP $0). A label spelled with
// a capital assembles and is refused here, being a form this kernel does not use.
var jumpTarget = regexp.MustCompile(`^[a-z]\w*$`)

// macroDefinition and macroInclude match the two directives of the assembler's preprocessor that
// can put an instruction into a source without writing it there, however they are spelled: the
// assembler accepts spaces or a tab between the # and the word, so "# define VZEROUPPER VPERMPS
// Y1, Y2, Y3" defines that macro and "# include" brings a header in as "#include" does (both run
// through go tool asm). textflagInclude is the one include a kernel source holds, compared with
// the whole line so that nothing else on it counts: the assembler takes a // or a /* */ comment
// after an include, and an include of another header whose comment names textflag.h brings that
// header's macros in.
var (
	macroDefinition = regexp.MustCompile(`#\s*define`)
	macroInclude    = regexp.MustCompile(`#\s*include`)
)

const textflagInclude = `#include "textflag.h"`

// avxKernelProblems reads an assembly source and returns one line per form the AVX kernel may not
// use, each giving the line of source it was read on, and no line when every instruction is one of
// the forms the kernel uses. It reads the text of function, from its TEXT line to the next one or
// the end of the source (as the check of the AVX-512 kernel reads its own), and refuses: a line
// holding a ; (one statement a line), a BYTE, WORD, LONG or QUAD directive (an encoded
// instruction), an operand naming a ZMM register, an operand naming an X or Y register numbered 16
// or above, an operand naming an opmask register (K0 to K7), a VBROADCASTSS reading a register
// instead of memory, a jump whose target is not a label of that text, a RET carrying a target,
// which the assembler turns into a jump to it (RET ·other(SB) assembles as JMP to that symbol and
// RET AX as JMP AX, both run through go tool asm), and a mnemonic outside avxMnemonics and
// avxOtherMnemonics; a #define anywhere in the source, which could hide an instruction from this
// reading, a line holding an #include that is not exactly #include "textflag.h", which could
// bring such a macro in from another file, and a source holding no TEXT line of function. One
// problem a line, the first that holds: a line already refused says nothing more about itself.
//
// It reads the text, not the instructions the assembler makes of it: an instruction the assembler
// accepts in a form these lists do not describe, and that their wording lets through, is not
// caught. It reads one function's text: a second TEXT block of the source is not read. It reads
// that source alone, so what the one include it accepts resolves to is not read here: the assembler
// searches the including file's directory before GOROOT, and a textflag.h placed beside this one
// shadows GOROOT's, its macros then able to put in place of a listed instruction one the kernel may
// not use, which go build was seen to do; that include is exempt here and
// TestNoTextflagHeaderBesideTheKernel holds that the kernels' directory carries no file of that
// name. And it reads forms, not sequences: a run of listed instructions that loads the address of
// another symbol, writes it where a bare RET returns to and returns, seen to assemble, takes
// control out of this text with no single line doing so.
func avxKernelProblems(source, function string) []string {
	var problems []string
	text := regexp.MustCompile(`^TEXT\s+·(\w+)\(SB\)`)
	label := regexp.MustCompile(`^\w+:`)
	directive := regexp.MustCompile(`\b(BYTE|WORD|LONG|QUAD)\b`)
	inside, found := false, false
	for n, line := range strings.Split(source, "\n") {
		where := fmt.Sprintf("line %d", n+1)
		if macroDefinition.MatchString(line) {
			problems = append(problems, fmt.Sprintf("%s: a macro, which could hide an instruction from this reading: %s", where, strings.TrimSpace(line)))
			continue
		}
		if macroInclude.MatchString(line) && strings.TrimSpace(line) != textflagInclude {
			problems = append(problems, fmt.Sprintf("%s: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: %s", where, strings.TrimSpace(line)))
			continue
		}
		if m := text.FindStringSubmatch(line); m != nil {
			inside = m[1] == function
			found = found || inside
			continue
		}
		if !inside {
			continue
		}
		code, _, _ := strings.Cut(line, "//")
		code = strings.TrimSpace(code)
		if strings.Contains(code, ";") {
			problems = append(problems, fmt.Sprintf("%s: a ; in the kernel's text, one statement a line: %s", where, code))
			continue
		}
		if directive.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: an encoded instruction in the kernel's text: %s", where, code))
			continue
		}
		if l := label.FindString(code); l != "" {
			code = strings.TrimSpace(code[len(l):])
		}
		if code == "" {
			continue
		}
		mnemonic, operands := code, ""
		if i := strings.IndexAny(code, " \t"); i != -1 {
			mnemonic, operands = code[:i], code[i:]
		}
		first, _, _ := strings.Cut(strings.TrimSpace(operands), ",")
		switch {
		case zRegister.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: an operand naming a ZMM register, which needs AVX-512: %s", where, code))
		case highVectorRegister.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: an operand naming an X or Y register numbered 16 or above, which the assembler encodes as EVEX and needs AVX-512: %s", where, code))
		case maskRegister.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: a mask register operand, which needs AVX-512: %s", where, code))
		case mnemonic == "VBROADCASTSS" && vectorRegister.MatchString(strings.TrimSpace(first)):
			problems = append(problems, fmt.Sprintf("%s: VBROADCASTSS reading a register, which is its AVX2 form: %s", where, code))
		case strings.HasPrefix(mnemonic, "J") && !jumpTarget.MatchString(strings.TrimSpace(operands)):
			problems = append(problems, fmt.Sprintf("%s: a jump whose target is not a label of this text: %s", where, code))
		case mnemonic == "RET" && strings.TrimSpace(operands) != "":
			problems = append(problems, fmt.Sprintf("%s: a RET carrying a target, which the assembler turns into a jump to it: %s", where, code))
		case avxMnemonics[mnemonic] == "" && !slices.Contains(avxOtherMnemonics, mnemonic):
			problems = append(problems, fmt.Sprintf("%s: %s is not an instruction the AVX kernel may use: %s", where, mnemonic, code))
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("no TEXT line of %s", function))
	}
	return problems
}

// TestAVXKernelForms: the AVX kernel uses the forms of AVX and of the general-purpose instructions
// alone, so that a CPU with AVX and without AVX2 runs it, and avxKernelProblems refuses every other
// form. Each refusal is a case of its own on a literal source, so that the check itself is tested
// wherever the tests run, amd64 or not, and the last case is the text of kernel_amd64.s, which must
// give no problem; every feature of avxMnemonics is AVX. A form is a mnemonic with the kind and the
// width of its operands: the widths are refused by the operands (a ZMM register, an X or Y register
// numbered 16 or above, a mask register, VBROADCASTSS reading a register), the rest by the lists.
// The cases of the jumps, of the RET and of the two directives hold each spelling the assembler
// accepts of a form that leaves this text or hides an instruction from it, since a rule written for
// one spelling of such a form lets the others through.
func TestAVXKernelForms(t *testing.T) {
	for mnemonic, feature := range avxMnemonics {
		if feature != "AVX" {
			t.Errorf("avxMnemonics: %s listed with %s, not AVX", mnemonic, feature)
		}
	}
	const header = "TEXT ·kernelAVX(SB), NOSPLIT, $0-88\n"
	raw, err := os.ReadFile(avxKernelFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, source string
		want         []string
	}{
		{"the forms of the kernel", header + `	MOVQ a_base+0(FP), AX
	VXORPS Y0, Y0, Y0
	TESTQ DX, DX
	JZ   store
kk:
	VMOVUPS     (R8)(DI*1), X8
	VINSERTF128 $1, (R9)(DI*1), Y8, Y8
	VBROADCASTSS 0(BX)(DI*1), Y10
	VMULPS Y10, Y8, Y14
	VADDPS Y14, Y0, Y0
	JNE  kk
store:
	VUNPCKLPS Y1, Y0, Y8  // r0q0 r0q1 r1q0 r1q1
	VUNPCKHPD Y11, Y9, Y15
	VEXTRACTF128 $1, Y12, (R13)(SI*1)
	VZEROUPPER
	RET
`, nil},
		{"an instruction AVX2 adds", header + "\tVPERMPS Y1, Y2, Y3\n\tRET\n",
			[]string{"line 2: VPERMPS is not an instruction the AVX kernel may use: VPERMPS Y1, Y2, Y3"}},
		{"a ZMM register", header + "\tVMULPS Z10, Z8, Z14\n\tRET\n",
			[]string{"line 2: an operand naming a ZMM register, which needs AVX-512: VMULPS Z10, Z8, Z14"}},
		{"a ZMM register of the second group", header + "\tVMOVUPS (R8), Z31\n\tRET\n",
			[]string{"line 2: an operand naming a ZMM register, which needs AVX-512: VMOVUPS (R8), Z31"}},
		{"a Y register numbered 16 or above", header + "\tVMULPS Y20, Y21, Y22\n\tRET\n",
			[]string{"line 2: an operand naming an X or Y register numbered 16 or above, which the assembler encodes as EVEX and needs AVX-512: VMULPS Y20, Y21, Y22"}},
		{"a Y register numbered 16 or above in the destination alone", header + "\tVADDPS Y1, Y2, Y16\n\tRET\n",
			[]string{"line 2: an operand naming an X or Y register numbered 16 or above, which the assembler encodes as EVEX and needs AVX-512: VADDPS Y1, Y2, Y16"}},
		{"an X register numbered 16 or above", header + "\tVMOVUPS (R8), X16\n\tRET\n",
			[]string{"line 2: an operand naming an X or Y register numbered 16 or above, which the assembler encodes as EVEX and needs AVX-512: VMOVUPS (R8), X16"}},
		{"VBROADCASTSS reading a register", header + "\tVBROADCASTSS X8, Y10\n\tRET\n",
			[]string{"line 2: VBROADCASTSS reading a register, which is its AVX2 form: VBROADCASTSS X8, Y10"}},
		{"VBROADCASTSS reading a register after a tab", header + "\tVBROADCASTSS\tX8, Y10\n\tRET\n",
			[]string{"line 2: VBROADCASTSS reading a register, which is its AVX2 form: VBROADCASTSS\tX8, Y10"}},
		{"a mask register", header + "\tVMOVUPS (R8), K1, Y8\n\tRET\n",
			[]string{"line 2: a mask register operand, which needs AVX-512: VMOVUPS (R8), K1, Y8"}},
		{"an encoded instruction", header + "\tWORD $0x4f809000 // fmul v0.4s, v0.4s, v0.s[0]\n\tRET\n",
			[]string{"line 2: an encoded instruction in the kernel's text: WORD $0x4f809000"}},
		{"a macro", "#define MADD(x, y, z) VMULPS x, y, z\n" + header + "\tRET\n",
			[]string{"line 1: a macro, which could hide an instruction from this reading: #define MADD(x, y, z) VMULPS x, y, z"}},
		{"a macro defined with a space after the #", "# define VZEROUPPER VPERMPS Y1, Y2, Y3\n" + header + "\tRET\n",
			[]string{"line 1: a macro, which could hide an instruction from this reading: # define VZEROUPPER VPERMPS Y1, Y2, Y3"}},
		{"an include bringing a macro in", "#include \"textflag.h\"\n#include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\""}},
		{"an include with a space after the #", "#include \"textflag.h\"\n# include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: # include \"macros.h\""}},
		{"an include naming textflag.h in a comment", "#include \"textflag.h\"\n#include \"macros.h\" // not \"textflag.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\" // not \"textflag.h\""}},
		{"an include naming textflag.h in a block comment", "#include \"textflag.h\"\n#include \"macros.h\" /* \"textflag.h\" */\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\" /* \"textflag.h\" */"}},
		{"a jump to another symbol", header + "\tJMP ·kernelAVX512(SB)\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP ·kernelAVX512(SB)"}},
		{"a jump through a register", header + "\tJMP AX\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP AX"}},
		{"a jump through a register, tab separated", header + "\tJMP\tR8\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP\tR8"}},
		{"a jump to an absolute address", header + "\tJMP 1\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP 1"}},
		{"a RET carrying another symbol", header + "\tRET ·kernelAVX512(SB)\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET ·kernelAVX512(SB)"}},
		{"a RET carrying a register", header + "\tRET AX\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET AX"}},
		{"a RET carrying a register, tab separated", header + "\tRET\tAX\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET\tAX"}},
		{"two statements on a line", header + "\tADDQ $16, DI; CMPQ DI, DX\n\tRET\n",
			[]string{"line 2: a ; in the kernel's text, one statement a line: ADDQ $16, DI; CMPQ DI, DX"}},
		{"another function's text", header + "\tRET\n\nTEXT ·kernelAVX512(SB), NOSPLIT, $0-88\n\tVMULPS Z10, Z8, Z14\n\tRET\n", nil},
		{"no text of the function", "TEXT ·kernelGo(SB), NOSPLIT, $0-88\n\tRET\n",
			[]string{"no TEXT line of kernelAVX"}},
		{avxKernelFile, string(raw), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := avxKernelProblems(c.source, avxKernelFunction)
			if !slices.Equal(got, c.want) {
				t.Errorf("avxKernelProblems: expected %q, got %q", c.want, got)
			}
		})
	}
}

// TestNoTextflagHeaderBesideTheKernel: the directory of the kernel sources holds no textflag.h of
// its own, so that the one include avxKernelProblems accepts resolves to GOROOT's header. The
// assembler searches the including file's directory before GOROOT, so a textflag.h committed beside
// kernel_amd64.s shadows GOROOT's, and its macros can put in place of an instruction this reading
// accepts one the kernel may not use: with #define VZEROUPPER VPERMPS Y1, Y2, Y3 added to a copy of
// GOROOT's header in that directory, a build for linux/amd64 succeeded and the disassembly of the
// kernel held c4e26d16d9, VPERMPS Y1, Y2, Y3, an instruction AVX2 adds, at the line
// avxKernelProblems reads as VZEROUPPER. The checker reads one source and cannot see that second
// file, hence this check of the directory, which covers the other kernels of the package too: they
// include the same header and sit beside this one.
func TestNoTextflagHeaderBesideTheKernel(t *testing.T) {
	header := filepath.Join(filepath.Dir(avxKernelFile), "textflag.h")
	switch info, err := os.Lstat(header); {
	case err == nil:
		t.Errorf("%s exists (%s): the assembler searches the including file's directory before GOROOT, so this file shadows GOROOT's textflag.h and its macros can put an instruction the kernels may not use in place of one the reading of their sources accepts; the #include \"textflag.h\" of a kernel must resolve to GOROOT's header", header, info.Mode())
	case !errors.Is(err, os.ErrNotExist):
		t.Fatal(err)
	}
}

// kernelSources returns the assembly files of the package for an architecture, and the functions
// each defines (TEXT ·name(SB)).
func kernelSources(t *testing.T, goarch string) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("*_" + goarch + ".s")
	if err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`^TEXT\s+·(\w+)\(SB\)`)
	sources := make(map[string][]string)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sources[file] = nil
		for line := range strings.SplitSeq(string(raw), "\n") {
			if m := text.FindStringSubmatch(line); m != nil {
				sources[file] = append(sources[file], m[1])
			}
		}
	}
	return sources
}

// TestKernelsNotFused: (a) the kernels of the build of the tests, built again and disassembled by
// go tool objdump, hold no fused multiply-add instruction; (b) every instruction a kernel's source writes as
// an encoded WORD or BYTE is one of encodedInstructions, and the comment after it names the
// instruction it encodes; (c) the text of the AVX-512 kernel uses only the instructions of AVX512F
// listed in avx512Mnemonics, general-purpose ones, jumps, VZEROUPPER and RET, without a suffix nor a
// mask register, one statement a line (checkAVX512KernelText), and on amd64 no instruction of a
// kernel is left undecoded by the disassembler, which would hide it from (a). The order of the terms
// of each output is held by TestKernelEqualsGo and by the SHA-256 of the fixture's probabilities.
// Needs the go command in the PATH for (a).
func TestKernelsNotFused(t *testing.T) {
	// (b) the encoded instructions of every kernel source, whatever the architecture
	files, err := filepath.Glob("*.s")
	if err != nil {
		t.Fatal(err)
	}
	encoded := regexp.MustCompile(`^\s*(WORD|BYTE)\s+\$(\S+)\s*(?://\s*(.*))?$`)
	words := 0
	for _, file := range files {
		goarch := strings.TrimSuffix(file[strings.LastIndex(file, "_")+1:], ".s")
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(f)
		for n := 1; scanner.Scan(); n++ {
			line := scanner.Text()
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if strings.Contains(line, "#define") {
				t.Errorf("%s:%d: a macro, which could hide an encoded instruction from this test", file, n)
			}
			m := encoded.FindStringSubmatch(line)
			if m == nil {
				if strings.Contains(line, "WORD") || strings.Contains(line, "BYTE") {
					t.Errorf("%s:%d: an encoded instruction this test does not read: %s", file, n, strings.TrimSpace(line))
				}
				continue
			}
			words++
			if m[1] == "BYTE" {
				t.Errorf("%s:%d: a BYTE, none listed: %s", file, n, strings.TrimSpace(line))
				continue
			}
			w, err := strconv.ParseUint(m[2], 0, 32)
			if err != nil {
				t.Errorf("%s:%d: not a literal word: %s", file, n, m[2])
				continue
			}
			var known bool
			for _, instruction := range encodedInstructions {
				if instruction.goarch != goarch || uint32(w)&instruction.mask != instruction.value {
					continue
				}
				known = true
				if decoded := instruction.decode(uint32(w)); m[3] != decoded {
					t.Errorf("%s:%d: %#08x is %q, the comment says %q", file, n, w, decoded, m[3])
				}
			}
			if !known {
				t.Errorf("%s:%d: %#08x is not an encoding the kernels may use", file, n, w)
			}
		}
		if err = scanner.Err(); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	t.Logf("%d encoded instructions read in %d assembly files", words, len(files))

	// (c) the instructions of the AVX-512 kernel, whatever the architecture
	t.Logf("%s: %d instructions of %s read", avx512KernelFile, checkAVX512KernelText(t), avx512KernelFunction)

	// (a) the disassembly of the kernels of this build
	sources := kernelSources(t, runtime.GOARCH)
	if len(sources) == 0 {
		t.Logf("no kernel on %s: nothing to disassemble", runtime.GOARCH)
		return
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	// the binary of go test is linked without its symbol table: the tests are built again, with
	// the build tags of this one
	binary := filepath.Join(t.TempDir(), "transnetv2.test")
	if output, err := exec.CommandContext(t.Context(), goCmd, "test", "-c", "-tags="+buildTags, "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %s\n%s", err, output)
	}
	pkg := reflect.TypeFor[packed]().PkgPath()
	for file, functions := range sources {
		for _, function := range functions {
			// an assembly function is listed under its ABI, ABI0
			symbol := pkg + "." + function + ".abi0"
			output, err := exec.CommandContext(t.Context(), goCmd, "tool", "objdump", "-gnu",
				"-s", "^"+regexp.QuoteMeta(symbol)+"$", binary).CombinedOutput()
			if err != nil {
				t.Fatalf("go tool objdump: %s\n%s", err, output)
			}
			if !strings.Contains(string(output), "TEXT "+symbol+"(SB)") {
				t.Errorf("%s: %s is not in the tests built with -tags=%q:\n%s", file, symbol, buildTags, output)
				continue
			}
			instructions, fused := 0, 0
			for line := range strings.SplitSeq(string(output), "\n") {
				fields := strings.Split(strings.TrimSpace(line), "\t")
				if len(fields) < 4 || strings.HasPrefix(line, "TEXT ") {
					continue
				}
				instructions++
				text := fields[len(fields)-1]
				goSyntax, gnuSyntax, _ := strings.Cut(text, "//")
				if runtime.GOARCH == "amd64" && strings.TrimSpace(goSyntax) == "?" {
					t.Errorf("%s: an instruction of %s the disassembler does not decode: %s", file, symbol, strings.TrimSpace(line))
					continue
				}
				for _, syntax := range []string{goSyntax, gnuSyntax} {
					if mnemonic := strings.Fields(syntax); len(mnemonic) > 0 && fusedMnemonic.MatchString(mnemonic[0]) {
						t.Errorf("%s: a fused multiply-add in %s: %s", file, symbol, strings.TrimSpace(line))
						fused++
						break
					}
				}
			}
			if instructions == 0 {
				t.Errorf("%s: no instruction disassembled in %s:\n%s", file, symbol, output)
			}
			t.Logf("%s: %d instructions disassembled, %d fused", symbol, instructions, fused)
		}
	}
}

// TestKernelChosenOnce: which code computes the matrix products is decided once, when the package
// initialises: kernelAsm, the one value kernel dispatches on, and kernelName, the name Kernel
// reports for it, are each declared once, assigned only by the statements of an init function of a
// file of the package (the architecture's kernel file), by an assignment or a range clause, however
// many parentheses surround the name assigned, and never written nor have their address taken
// anywhere else, the tests included; an init assigning one of them assigns the other; the assembly
// kernels, declared without a body, are only named in those init functions outside the tests.
//
// The names are matched as written, not resolved: a variable declared with := under either name is
// refused wherever it is, since an assignment of it in an init would be counted as the init
// assigning the package's. A function literal is not its init's statements, even when written in
// one: it can run after the package initialised (stored, deferred, started as a goroutine), so what
// it assigns is a write outside an init.
func TestKernelChosenOnce(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	chosen := []string{"kernelAsm", "kernelName"}
	declarations := make(map[string]int)
	assigned := make(map[*ast.FuncDecl]map[string]bool) // by init function, the names it assigns
	type parsedFile struct {
		name string
		file *ast.File
	}
	var parsed []parsedFile
	kernels := make(map[string]bool)         // the functions declared without a body: assembly
	kernelNames := make(map[*ast.Ident]bool) // the names in their declarations
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, parsedFile{name, file})
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body == nil {
				kernels[fn.Name.Name] = true
				kernelNames[fn.Name] = true
			}
		}
	}
	if len(kernels) == 0 {
		t.Fatal("no function declared without a body: the kernels' declarations were not found")
	}
	for _, pf := range parsed {
		test := strings.HasSuffix(pf.name, "_test.go")
		// visit reports every write of kernelAsm and kernelName and every reference to a kernel,
		// init being the package init function holding the node, nil outside one
		var visit func(n ast.Node, init *ast.FuncDecl)
		// write reports lhs, the left side of an assignment, a range clause or a short variable
		// declaration (tok), when it names kernelAsm or kernelName
		write := func(lhs ast.Expr, tok token.Token, init *ast.FuncDecl) {
			id, ok := ast.Unparen(lhs).(*ast.Ident)
			if !ok || !slices.Contains(chosen, id.Name) {
				return
			}
			switch {
			case tok == token.DEFINE:
				t.Errorf("%s: a variable named %s declared with :=, whose assignments could not be told from the package's", fset.Position(id.Pos()), id.Name)
			case init != nil && !test:
				if assigned[init] == nil {
					assigned[init] = make(map[string]bool)
				}
				assigned[init][id.Name] = true
			default:
				t.Errorf("%s: %s written outside an init function of a file of the package that is not a test", fset.Position(id.Pos()), id.Name)
			}
		}
		visit = func(root ast.Node, init *ast.FuncDecl) {
			ast.Inspect(root, func(n ast.Node) bool {
				switch e := n.(type) {
				case *ast.FuncDecl:
					if e != root {
						if e.Recv == nil && e.Name.Name == "init" {
							visit(e, e)
						} else {
							visit(e, nil)
						}
						return false
					}
				case *ast.FuncLit:
					if e != root && init != nil {
						visit(e, nil) // not the init's own statements: it may run after the init
						return false
					}
				case *ast.ValueSpec:
					for _, name := range e.Names {
						if slices.Contains(chosen, name.Name) {
							declarations[name.Name]++
							if len(e.Values) > 0 {
								t.Errorf("%s: %s given a value in its declaration", fset.Position(name.Pos()), name.Name)
							}
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range e.Lhs {
						write(lhs, e.Tok, init)
					}
				case *ast.RangeStmt:
					write(e.Key, e.Tok, init) // ILLEGAL without key nor value, nil when absent
					write(e.Value, e.Tok, init)
				case *ast.UnaryExpr:
					if id, ok := ast.Unparen(e.X).(*ast.Ident); ok && e.Op == token.AND && slices.Contains(chosen, id.Name) {
						t.Errorf("%s: the address of %s taken", fset.Position(id.Pos()), id.Name)
					}
				case *ast.Ident:
					if kernels[e.Name] && !test && init == nil {
						if !kernelNames[e] {
							t.Errorf("%s: the kernel %s named outside an init function", fset.Position(e.Pos()), e.Name)
						}
					}
				}
				return true
			})
		}
		visit(pf.file, nil)
	}
	for _, name := range chosen {
		if declarations[name] != 1 {
			t.Errorf("%s declared %d times, not once", name, declarations[name])
		}
	}
	if len(assigned) == 0 {
		t.Error("kernelAsm and kernelName assigned in no init function")
	}
	for init, names := range assigned {
		for _, name := range chosen {
			if !names[name] {
				t.Errorf("%s: an init function assigns %v but not %s", fset.Position(init.Pos()), slices.Sorted(maps.Keys(names)), name)
			}
		}
	}
}
