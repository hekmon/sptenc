//go:build !transnetv2_nokernels

package transnetv2

import (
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

// encodedInstructions lists the only encodings a kernel's source may write as an encoded WORD: the
// other directives that put encoded bytes into a text, BYTE, LONG, QUAD and DWORD, and DATA, which
// writes them into a symbol, a function's text included, are refused whole by
// encodedInstructionProblems, none of their encodings being listed here.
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

// avx512VEXRegisterWidths gives, for each mnemonic of avx512Mnemonics that has a VEX form naming a
// vector register, the widths of that form: 128 for an X operand, 256 for a Y one. Eleven of the
// twenty-one have one, ten do not, every form of theirs being EVEX. Read mnemonic by mnemonic in
// Intel's instruction set reference (325383-057US), and seen in the encodings the Go assembler
// makes of them (go1.27.4, GOOS=linux GOARCH=amd64): each of the eleven assembles to a VEX
// instruction (a leading c4 or c5) at the widths listed here, and each of the ten to an EVEX one (a
// leading 62) at every width it has, VINSERTF64X4 and VEXTRACTF64X4 having none below 512 bits.
// VPERMPS is the one of the eleven with no 128-bit form, VPERMPS X1, X2, X3 being "invalid
// instruction", and its 256-bit VEX form is an AVX2 one, as is the register form of VBROADCASTSS
// at either width, where the memory form of that broadcast is AVX: this map lists them as VEX
// forms, which they are, and avx512AVX2Form refuses both, this kernel being chosen on AVX512F
// alone.
//
// Why the widths matter: the feature an EVEX form needs follows its vector length (EVEX.L'L), so a
// narrow EVEX form of an AVX512F instruction needs AVX512VL, which AVX512F does not imply. VMULPS
// Y20, Y21, Y22 assembles to 62a1542059f4, VMOVUPS (R8), X16 to 62c17c081000 and VPXORD X0, X0, X0
// to 62f17d08efc0, each EVEX with P2 = 0x20 or 0x08, L'L = 256 or 128 bits, where the 512-bit forms
// of the same instructions carry P2 = 0x48. A mnemonic that is not in this map has no VEX form
// naming a vector register at any width, the general-purpose ones of avx512OtherMnemonics
// included: MOVQ X0, AX, a legacy SSE2 form (66480f7ec0), is refused through it.
var avx512VEXRegisterWidths = map[string][]int{
	"VMOVUPS":      {128, 256},
	"VBROADCASTSS": {128, 256},
	"VMULPS":       {128, 256},
	"VADDPS":       {128, 256},
	"VUNPCKLPS":    {128, 256},
	"VUNPCKHPS":    {128, 256},
	"VUNPCKLPD":    {128, 256},
	"VUNPCKHPD":    {128, 256},
	"VSHUFPS":      {128, 256},
	"VPERMILPS":    {128, 256},
	"VPERMPS":      {256},
}

// operandWord matches one word of the operands of a statement: the letters, digits and underscores
// between the characters that separate them, so that a register is read whole and a register
// pattern is never read inside another word. vectorRegisterWord matches such a word that is a
// vector register, with its letter and its number. The operands are read word by word rather than
// by a pattern with boundaries around it, because six of the mnemonics of avx512Mnemonics end in
// X4, one boundary character away from a register pattern, and because two registers can sit
// side by side with one separator between them (X4,X5), which a pattern consuming its boundary
// reads once.
var (
	operandWord        = regexp.MustCompile(`[0-9A-Za-z_]+`)
	vectorRegisterWord = regexp.MustCompile(`^([XYZ])(3[01]|[12]?[0-9])$`)
)

// avx512NarrowVectorRegister returns the first X or Y register of operands the AVX-512 kernel may
// not name there and the width of the form it makes, or "" and 0 when it may name every one of
// them. It may, on either of two conditions:
//
//   - the instruction also names a Z register, which makes the narrow operand the lane of a
//     512-bit form, whatever its number: VINSERTF32X4 $1, X2, Z4, Z4 is 62f35d4818e201,
//     VEXTRACTF32X4 $1, Z12, X3 is 62737d4819e301, VINSERTF64X4 $1, Y2, Z4, Z4 is 62f3dd481ae201,
//     VBROADCASTSS X2, Z5 is 62f27d4818ea and VINSERTF32X4 $1, X20, Z4, Z4 is 62b35d4818e401,
//     each with P2 = 0x48, L'L = 512 bits, so each AVX512F. Of the twenty-one mnemonics of
//     avx512Mnemonics, the inserts, the extracts and the broadcasts are the only ones the Go
//     assembler takes with a narrow operand beside a Z register at all, every other one being
//     "invalid instruction" (VMULPS X1, Z2, Z3, VMOVUPS X1, Z2, VPXORD X1, Z2, Z3, VUNPCKLPS X1,
//     Z2, Z3, VSHUFPS $1, X1, Z2, Z3, VSHUFF32X4 $1, Y1, Z2, Z3, VPERMPS Y1, Z2, Z3,
//     VPERMILPS X1, Z2, Z3, VPERMT2PS X1, Z2, Z3, VPERMI2PS Y1, Z2, Z3 and the others of their
//     shapes, through go tool asm). A Z register is the mark of a lane operand for these
//     twenty-one and for no others: a mnemonic added to avx512Mnemonics must be checked against
//     this, by assembling its narrow forms and reading the vector length of each.
//   - the mnemonic has a VEX form at that width (avx512VEXRegisterWidths) and the register is
//     numbered below 16. A VEX encoding cannot name a register 16 or above, so an X16 or a Y16 with
//     no Z beside it is EVEX at a narrow width and needs AVX512VL, which is why the number counts
//     here and does not in the condition above.
//
// The Z register of the first condition is matched on the words of the operands, so a word that
// reads as a Z register and is no register sets the mark too and turns this rule off for that
// line: VMOVUPS ·Z0(SB), X16 assembles to 62e17c08100500000000, P2 = 0x08, 128 bits, so
// AVX512VL, and this function returns "" for it. Such a line is refused all the same, by
// symbolOperand in avx512KernelProblems and not here, and every other spelling measured either
// names a symbol too (·Z0<>(SB), $·Z0(SB)) or does not assemble (Z0<>(SB) is "expected end of
// operand, found <", 0(Z0) "bad address"), while a Z0 written in a // comment or as a label
// never reaches the operands, the comment being cut and the label stripped before they are
// read. So no form the assembler takes and this mark lets through is left accepted by this
// reading, needing more than AVX512F as the one above does; the rule that carries that case is
// another one.
//
// The five VMOVUPS of this kernel on X4 and X12 to X15 are the second condition: they assemble to
// VEX instructions (VMOVUPS (R8)(DI*1), X4 is c4c178102438 and VMOVUPS X12, (R13)(SI*1) is
// c4417811643500), plain AVX, which every CPU with AVX512F has, this kernel being chosen on AVX512F
// alone.
func avx512NarrowVectorRegister(mnemonic, operands string) (string, int) {
	words := operandWord.FindAllString(operands, -1)
	for _, word := range words {
		if m := vectorRegisterWord.FindStringSubmatch(word); m != nil && m[1] == "Z" {
			return "", 0 // a lane of a 512-bit form
		}
	}
	widths := avx512VEXRegisterWidths[mnemonic]
	for _, word := range words {
		m := vectorRegisterWord.FindStringSubmatch(word)
		if m == nil || m[1] == "Z" {
			continue
		}
		width := 128
		if m[1] == "Y" {
			width = 256
		}
		number, _ := strconv.Atoi(m[2])
		if !slices.Contains(widths, width) || number >= 16 {
			return word, width
		}
	}
	return "", 0
}

// avx512AVX2Form tells whether a statement the register rule lets through is a VEX form of AVX2,
// which the AVX-512 kernel may not hold: the dispatch chooses it on AVX512F alone, reading no AVX2.
// Two of the forms avx512VEXRegisterWidths lists are AVX2 ones: VPERMPS at 256 bits
// (VPERMPS Y1, Y2, Y3 is c4e26d16d9) and VBROADCASTSS reading a register into an X or a Y one
// (VBROADCASTSS X1, Y2 is c4e27d18d1, VBROADCASTSS X1, X2 c4e27918d1), where the memory forms of
// that broadcast are AVX (VBROADCASTSS (BX), Y2 is c4e27d1813, VBROADCASTSS (BX), X2 c4e2791813),
// assembled with go tool asm, go1.27.4, GOOS=linux GOARCH=amd64. A statement naming a Z register is
// a 512-bit form, AVX512F (VPERMPS Z1, Z2, Z3 is 62f26d4816d9, VBROADCASTSS X2, Z5 62f27d4818ea);
// one naming an X or a Y register numbered 16 or above is EVEX and refused by the register rule
// before this one is read.
func avx512AVX2Form(mnemonic, operands string) bool {
	for _, word := range operandWord.FindAllString(operands, -1) {
		if m := vectorRegisterWord.FindStringSubmatch(word); m != nil && m[1] == "Z" {
			return false
		}
	}
	first, _, _ := strings.Cut(strings.TrimSpace(operands), ",")
	return mnemonic == "VPERMPS" || mnemonic == "VBROADCASTSS" && vectorRegister.MatchString(strings.TrimSpace(first))
}

// avx512KernelProblems reads an assembly source and returns one line per form the AVX-512 kernel
// may not use, each giving the line of source it was read on, and no line when every instruction is
// one of the forms the kernel uses. It reads the text of function, from its TEXT line to the next
// one or the end of the source (as the check of the AVX kernel reads its own), and refuses, of that
// text and of its TEXT line: a line holding a ; (one statement a line, so that a statement written
// after the TEXT line's own is read too), a BYTE, WORD, LONG or QUAD directive (an encoded
// instruction), a mnemonic carrying a suffix (no embedded rounding, no suppressed exceptions, no
// zeroing), an X or Y register the kernel may not name, the form it makes needing AVX512VL and not
// AVX512F alone (avx512NarrowVectorRegister), a VEX form of AVX2 (avx512AVX2Form: VPERMPS at 256
// bits, VBROADCASTSS reading a register), an operand naming an opmask register (K0 to K7, no
// merging), a jump whose target is not a label of that text, a RET carrying a target, which the
// assembler turns into a jump to it, a mnemonic outside avx512Mnemonics and avx512OtherMnemonics,
// and last an operand naming a symbol, which this kernel does nowhere: that refusal comes after the
// others, so a jump or a RET carrying a symbol is still reported as a jump or a RET. Of the whole
// source, wherever the line sits, it refuses a #define, an #include that is not exactly
// #include "textflag.h", a /* */ comment and a DATA or GLOBL directive. Of the text as a whole it
// refuses a last instruction that is not a RET and a text holding no instruction, and of the source
// as a whole one holding no TEXT line of function: those three are reported after the lines rather
// than among them, and the first of them names the line of that last instruction. One problem a
// line, the first that holds, save that the refusal of the last instruction names its line too.
//
// The values of the four rules of the whole source (macroDefinition, macroInclude, blockComment,
// dataDirective), of the opmask registers (maskRegister), of the jump targets (jumpTarget), of the
// symbols (symbolOperand) and the mnemonic closing a text (textLastMnemonic) are the ones the
// reading of the AVX kernel uses, where the measurements behind each are written: they are the
// lexical mechanics of the Go assembler and of this reading, the same for both sources, where what
// each kernel may compute with is its own list and its own switch. Both readings must refuse all of
// them, which TestKernelReadingsShareTheirMechanics holds.
//
// The register rule reads the operands and not the encoding the assembler makes of the whole
// statement, so a line whose mnemonic names a vector register in a form that is not EVEX at all
// matches it too and is then reported as an EVEX form needing AVX512VL, which is not what that
// line is: MOVQ X0, AX is 66480f7ec0, a legacy SSE2 instruction, as are MOVQ AX, X0 (66480f6ec0)
// and MOVQ X0, X1 (f30f7ec8), where VPERMPS X1, X2, X3 is "invalid instruction" to the assembler
// and has no 128-bit form under any feature (assembled with go tool asm, go1.27.4, GOOS=linux
// GOARCH=amd64). Such a line is refused either way and is a form this kernel may not hold; only
// the reason given is the wrong one, as for a DATA or a GLOBL matched outside a directive
// (dataDirective). The cases of TestAVX512KernelForms that hold such a form expect the problem
// this reading reports, not a claim about the form.
//
// It reads the text, not the instructions the assembler makes of it: an instruction the assembler
// accepts in a form these lists do not describe, and that their wording lets through, is not
// caught. It reads one function's text: a second TEXT block of the source is not read, and what it
// holds is not judged, though control no longer runs into it from this text, whose last instruction
// must be a RET. It reads that source alone, so what the one include it accepts resolves to is not
// read here, which TestNoTextflagHeaderBesideTheKernel covers for the directory of the kernels. Of
// a line outside the text and outside its TEXT line, it reads the four refusals of the whole source
// alone, and a ; there is not refused: a statement written after one on another function's TEXT
// line lands in that function, which is a text this reading does not cover. A run of accepted lines
// that names no symbol and holds no comment is still not judged, as for the AVX kernel.
func avx512KernelProblems(source, function string) []string {
	var problems []string
	text := regexp.MustCompile(`^TEXT\s+·(\w+)\(SB\)`)
	label := regexp.MustCompile(`^\w+:`)
	directive := regexp.MustCompile(`\b(BYTE|WORD|LONG|QUAD)\b`)
	inside, found := false, false
	lastWhere, lastCode, lastMnemonic := "", "", ""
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
		code, _, _ := strings.Cut(line, "//")
		code = strings.TrimSpace(code)
		if blockComment.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: %s", where, code))
			continue
		}
		if dataDirective.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: %s", where, code))
			continue
		}
		start := text.FindStringSubmatch(line)
		if start != nil {
			inside = start[1] == function
			found = found || inside
		}
		if !inside {
			continue
		}
		if strings.Contains(code, ";") {
			problems = append(problems, fmt.Sprintf("%s: a ; in the kernel's text, one statement a line: %s", where, code))
			continue
		}
		if start != nil {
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
		lastWhere, lastCode, lastMnemonic = where, code, mnemonic
		switch narrow, width := avx512NarrowVectorRegister(mnemonic, operands); {
		case strings.Contains(mnemonic, "."):
			problems = append(problems, fmt.Sprintf("%s: %s carries a suffix: %s", where, mnemonic, code))
		case narrow != "":
			problems = append(problems, fmt.Sprintf("%s: an operand naming %s, which makes this an EVEX instruction at %d bits, a form that needs AVX512VL and not AVX512F alone: %s", where, narrow, width, code))
		case avx512AVX2Form(mnemonic, operands):
			problems = append(problems, fmt.Sprintf("%s: the VEX form of %s, which needs AVX2 and not AVX512F alone: %s", where, mnemonic, code))
		case maskRegister.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: a mask register operand: %s", where, code))
		case strings.HasPrefix(mnemonic, "J") && !jumpTarget.MatchString(strings.TrimSpace(operands)):
			problems = append(problems, fmt.Sprintf("%s: a jump whose target is not a label of this text: %s", where, code))
		case mnemonic == "RET" && strings.TrimSpace(operands) != "":
			problems = append(problems, fmt.Sprintf("%s: a RET carrying a target, which the assembler turns into a jump to it: %s", where, code))
		case avx512Mnemonics[mnemonic] == "" && !slices.Contains(avx512OtherMnemonics, mnemonic):
			problems = append(problems, fmt.Sprintf("%s: %s is not an instruction the AVX-512 kernel may use: %s", where, mnemonic, code))
		case symbolOperand.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: %s", where, code))
		}
	}
	switch {
	case !found:
		problems = append(problems, fmt.Sprintf("no TEXT line of %s", function))
	case lastMnemonic == "":
		problems = append(problems, fmt.Sprintf("the text of %s holds no instruction, so no %s closes it and control runs on into what the assembler lays after the text", function, textLastMnemonic))
	case lastMnemonic != textLastMnemonic:
		problems = append(problems, fmt.Sprintf("%s: the last instruction of this text is not a %s, so control runs on past it into what the assembler lays after the text: %s", lastWhere, textLastMnemonic, lastCode))
	}
	return problems
}

// TestAVX512KernelForms: the AVX-512 kernel uses the instructions of AVX512F listed in
// avx512Mnemonics, general-purpose ones, jumps, VZEROUPPER and RET, in the widths AVX512F alone
// gives them and the VEX forms of plain AVX, so that a CPU with AVX512F runs it, the dispatch
// reading nothing else, and avx512KernelProblems refuses every other form, the AVX2 forms of its
// mnemonics included. Each refusal is a case of its own on a literal source, so that the check
// itself is tested wherever the tests run, amd64 or not, and the last case is the text of
// kernel_avx512_amd64.s, which must give no problem; every feature of avx512Mnemonics is AVX512F.
// A form is a mnemonic with the kind and the width of its operands: the widths are refused by the
// operands (an X or Y register whose form needs AVX512VL, a mask register), the rest by the lists.
// The cases of the jumps, of the RET and of the two macro directives hold each spelling the
// assembler accepts of the form they refuse, since a rule written for one spelling of such a form
// lets the others through; those of the operands naming a symbol hold the spellings written without
// a /* */ comment, the ones holding one being refused as comments, which the cases of the comment
// hold for each rule a comment was measured to defeat and for the TEXT line. The cases of the DATA
// and GLOBL directives hold the four positions measured to assemble, before the TEXT line and after
// it, after a label and after a ; on another function's TEXT line, and a fifth where a // inside the
// string literal of a DATA cuts the line at a place the assembler reads no comment, which the
// directive refuses all the same. Those of the last instruction of the text hold a text ending on
// another form before another function's text and at the end of the source, past a label, a blank
// line and a comment, and a text holding no instruction. The cases of the narrow registers hold the
// two conditions under which the kernel may name one (a lane of a 512-bit form, a VEX form at that
// width below register 16), the forms neither condition covers, and the VEX forms of AVX2 the
// second condition lets through (VPERMPS at 256 bits, VBROADCASTSS reading a register into an X or
// a Y one) beside the AVX memory forms of that broadcast and the 512-bit form of that permute,
// which pass. Two of the forms neither condition covers the reading refuses with a reason that is
// not theirs: MOVQ X0, AX is a legacy SSE2 form and VPERMPS X1, X2, X3 no form the assembler takes
// at all, each reported as an EVEX form needing AVX512VL (avx512KernelProblems, where this is
// written), so what each case holds is the problem reported and not a claim about the form.
func TestAVX512KernelForms(t *testing.T) {
	for mnemonic, feature := range avx512Mnemonics {
		if feature != "AVX512F" {
			t.Errorf("avx512Mnemonics: %s listed with %s, not AVX512F", mnemonic, feature)
		}
	}
	const header = "TEXT ·kernelAVX512(SB), NOSPLIT, $0-88\n"
	raw, err := os.ReadFile(avx512KernelFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, source string
		want         []string
	}{
		{"the forms of the kernel", header + `	MOVQ a_base+0(FP), AX
	VPXORD Z0, Z0, Z0
	TESTQ DX, DX
	JZ   store
kk:
	VMOVUPS      (R8)(DI*1), X4
	VINSERTF32X4 $1, (R9)(DI*1), Z4, Z4
	VBROADCASTSS 0(BX)(DI*1), Z5
	VMULPS       Z5, Z4, Z9
	VADDPS       Z9, Z0, Z0
	JNE          kk
store:
	VUNPCKLPS Z1, Z0, Z8   // r0q0 r0q1 r1q0 r1q1, in each block
	VUNPCKHPD Z11, Z9, Z15
	VMOVUPS       X12, (R13)(SI*1)
	VEXTRACTF32X4 $1, Z12, (R13)(SI*1)
	VZEROUPPER
	RET
`, nil},
		{"an instruction needing AVX512DQ on ZMM registers", header + "\tVXORPS Z0, Z0, Z0\n\tRET\n",
			[]string{"line 2: VXORPS is not an instruction the AVX-512 kernel may use: VXORPS Z0, Z0, Z0"}},
		{"a fused multiply-add", header + "\tVFMADD231PS Z1, Z2, Z3\n\tRET\n",
			[]string{"line 2: VFMADD231PS is not an instruction the AVX-512 kernel may use: VFMADD231PS Z1, Z2, Z3"}},
		{"a mnemonic carrying a suffix", header + "\tVMULPS.RU_SAE Z5, Z4, Z9\n\tRET\n",
			[]string{"line 2: VMULPS.RU_SAE carries a suffix: VMULPS.RU_SAE Z5, Z4, Z9"}},
		{"a mask register", header + "\tVMULPS Z10, Z8, K1, Z14\n\tRET\n",
			[]string{"line 2: a mask register operand: VMULPS Z10, Z8, K1, Z14"}},
		{"a mask register on a move", header + "\tVMOVUPS (R8), K1, Z8\n\tRET\n",
			[]string{"line 2: a mask register operand: VMOVUPS (R8), K1, Z8"}},
		{"an X register of an instruction that has no VEX form", header + "\tVPXORD X1, X2, X3\n\tRET\n",
			[]string{"line 2: an operand naming X1, which makes this an EVEX instruction at 128 bits, a form that needs AVX512VL and not AVX512F alone: VPXORD X1, X2, X3"}},
		{"a Y register of an instruction that has no VEX form", header + "\tVPERMT2PS Y1, Y2, Y3\n\tRET\n",
			[]string{"line 2: an operand naming Y1, which makes this an EVEX instruction at 256 bits, a form that needs AVX512VL and not AVX512F alone: VPERMT2PS Y1, Y2, Y3"}},
		{"a Y register numbered 16 or above", header + "\tVMULPS Y20, Y21, Y22\n\tRET\n",
			[]string{"line 2: an operand naming Y20, which makes this an EVEX instruction at 256 bits, a form that needs AVX512VL and not AVX512F alone: VMULPS Y20, Y21, Y22"}},
		{"a Y register numbered 16 or above in the destination alone", header + "\tVADDPS Y1, Y2, Y16\n\tRET\n",
			[]string{"line 2: an operand naming Y16, which makes this an EVEX instruction at 256 bits, a form that needs AVX512VL and not AVX512F alone: VADDPS Y1, Y2, Y16"}},
		{"an X register numbered 16 or above", header + "\tVMOVUPS (R8), X16\n\tRET\n",
			[]string{"line 2: an operand naming X16, which makes this an EVEX instruction at 128 bits, a form that needs AVX512VL and not AVX512F alone: VMOVUPS (R8), X16"}},
		{"a Y register of an instruction whose VEX form is 256-bit alone and AVX2", header + "\tVPERMPS Y1, Y2, Y3\n\tRET\n",
			[]string{"line 2: the VEX form of VPERMPS, which needs AVX2 and not AVX512F alone: VPERMPS Y1, Y2, Y3"}},
		{"the register form of a broadcast into a Y register", header + "\tVBROADCASTSS X1, Y2\n\tRET\n",
			[]string{"line 2: the VEX form of VBROADCASTSS, which needs AVX2 and not AVX512F alone: VBROADCASTSS X1, Y2"}},
		{"the register form of a broadcast into an X register", header + "\tVBROADCASTSS X1, X2\n\tRET\n",
			[]string{"line 2: the VEX form of VBROADCASTSS, which needs AVX2 and not AVX512F alone: VBROADCASTSS X1, X2"}},
		{"the memory form of a broadcast into a Y register", header + "\tVBROADCASTSS (BX), Y2\n\tRET\n", nil},
		{"the memory form of a broadcast into an X register", header + "\tVBROADCASTSS 4(BX)(DI*1), X2\n\tRET\n", nil},
		{"a permute at 512 bits", header + "\tVPERMPS Z1, Z2, Z3\n\tRET\n", nil},
		{"an X register of an instruction whose VEX form is 256-bit alone", header + "\tVPERMPS X1, X2, X3\n\tRET\n",
			[]string{"line 2: an operand naming X1, which makes this an EVEX instruction at 128 bits, a form that needs AVX512VL and not AVX512F alone: VPERMPS X1, X2, X3"}},
		{"a general-purpose instruction naming a vector register", header + "\tMOVQ X0, AX\n\tRET\n",
			[]string{"line 2: an operand naming X0, which makes this an EVEX instruction at 128 bits, a form that needs AVX512VL and not AVX512F alone: MOVQ X0, AX"}},
		{"the lane of an insert", header + "\tVINSERTF32X4 $1, X2, Z4, Z4\n\tRET\n", nil},
		{"the lane of an insert numbered 16 or above", header + "\tVINSERTF32X4 $1, X20, Z4, Z4\n\tRET\n", nil},
		{"the lane of an extract", header + "\tVEXTRACTF32X4 $1, Z12, X3\n\tRET\n", nil},
		{"the lane of an extract of four doubles", header + "\tVEXTRACTF64X4 $1, Z12, Y3\n\tRET\n", nil},
		{"the register form of a broadcast", header + "\tVBROADCASTSS X2, Z5\n\tRET\n", nil},
		{"an encoded instruction", header + "\tWORD $0x4f809000 // fmul v0.4s, v0.4s, v0.s[0]\n\tRET\n",
			[]string{"line 2: an encoded instruction in the kernel's text: WORD $0x4f809000"}},
		{"an encoded instruction written as a QUAD", header + "\tQUAD $0x9090909090909090\n\tRET\n",
			[]string{"line 2: an encoded instruction in the kernel's text: QUAD $0x9090909090909090"}},
		{"a macro", "#define MADD(x, y, z) VMULPS x, y, z\n" + header + "\tRET\n",
			[]string{"line 1: a macro, which could hide an instruction from this reading: #define MADD(x, y, z) VMULPS x, y, z"}},
		{"a macro defined with a space after the #", "# define VZEROUPPER VXORPS Z1, Z2, Z3\n" + header + "\tRET\n",
			[]string{"line 1: a macro, which could hide an instruction from this reading: # define VZEROUPPER VXORPS Z1, Z2, Z3"}},
		{"an include bringing a macro in", "#include \"textflag.h\"\n#include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\""}},
		{"an include with a space after the #", "#include \"textflag.h\"\n# include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: # include \"macros.h\""}},
		{"an include naming textflag.h in a comment", "#include \"textflag.h\"\n#include \"macros.h\" // not \"textflag.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\" // not \"textflag.h\""}},
		{"an include naming textflag.h in a block comment", "#include \"textflag.h\"\n#include \"macros.h\" /* \"textflag.h\" */\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an instruction from this reading: #include \"macros.h\" /* \"textflag.h\" */"}},
		{"a jump to another symbol", header + "\tJMP ·kernelAVX(SB)\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP ·kernelAVX(SB)"}},
		{"a jump through a register", header + "\tJMP AX\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP AX"}},
		{"a jump through a register, tab separated", header + "\tJMP\tR8\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP\tR8"}},
		{"a jump to an absolute address", header + "\tJMP 1\n\tRET\n",
			[]string{"line 2: a jump whose target is not a label of this text: JMP 1"}},
		{"a RET carrying another symbol", header + "\tRET ·kernelAVX(SB)\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET ·kernelAVX(SB)"}},
		{"a RET carrying a register", header + "\tRET AX\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET AX"}},
		{"a RET carrying a register, tab separated", header + "\tRET\tAX\n",
			[]string{"line 2: a RET carrying a target, which the assembler turns into a jump to it: RET\tAX"}},
		{"two statements on a line", header + "\tADDQ $16, DI; CMPQ DI, DX\n\tRET\n",
			[]string{"line 2: a ; in the kernel's text, one statement a line: ADDQ $16, DI; CMPQ DI, DX"}},
		{"a symbol loaded into a register, the run that takes control out of this text", header + "\tMOVQ $·other(SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other(SB), AX"}},
		{"a symbol read by an instruction", header + "\tVMOVUPS mask<>(SB), Z0\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Z0"}},
		{"a file-local symbol of the package", header + "\tMOVQ $·other<>(SB), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other<>(SB), AX"}},
		{"a file-local symbol without the package's middle dot", header + "\tMOVQ $other<>(SB), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $other<>(SB), AX"}},
		{"a symbol named with spaces inside its parentheses", header + "\tMOVQ $·other( SB ), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other( SB ), AX"}},
		{"a block comment inside the parentheses of SB, the spelling of that run symbolOperand does not match", header + "\tMOVQ $·other(/*x*/SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: MOVQ $·other(/*x*/SB), AX"}},
		{"a block comment holding a //, which this reading cuts the line at", header + "\tMOVQ $·other(/*//*/SB), AX\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: MOVQ $·other(/*"}},
		{"a block comment opening a statement whose operands sit on the next line", header + "\tVMULPS /* a\n\t// b */ Z10, Z8, K1, Z14\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: VMULPS /* a"}},
		{"a block comment closing on a line of its own, both lines read", header + "\tVMULPS /* a\n\t*/ Z10, Z8, K1, Z14\n\tRET\n",
			[]string{
				"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: VMULPS /* a",
				"line 3: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: */ Z10, Z8, K1, Z14",
			}},
		{"a block comment after the # of a define", "#/*x*/define VZEROUPPER VXORPS Z1, Z2, Z3\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: #/*x*/define VZEROUPPER VXORPS Z1, Z2, Z3"}},
		{"a block comment after the # of an include", "#include \"textflag.h\"\n#/*x*/include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: #/*x*/include \"macros.h\""}},
		{"a block comment on the TEXT line, which is then no TEXT line this reading finds", "TEXT ·kernelAVX512(SB), NOSPLIT, $0-88 /*x*/\n\tRET\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: TEXT ·kernelAVX512(SB), NOSPLIT, $0-88 /*x*/", "no TEXT line of kernelAVX512"}},
		{"a statement after a ; on the TEXT line", "TEXT ·kernelAVX512(SB), NOSPLIT, $0-88; MOVQ $·other(SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 1: a ; in the kernel's text, one statement a line: TEXT ·kernelAVX512(SB), NOSPLIT, $0-88; MOVQ $·other(SB), AX"}},
		{"a constant table written before the TEXT line, and the operand reading it", "DATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n" + header + "\tVMOVUPS mask<>(SB), Z0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: DATA mask<>+0(SB)/4, $1.0",
				"line 2: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: GLOBL mask<>(SB), RODATA, $4",
				"line 4: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Z0",
			}},
		{"a constant table written after the TEXT line", header + "\tRET\n\nDATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n",
			[]string{
				"line 4: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: DATA mask<>+0(SB)/4, $1.0",
				"line 5: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: GLOBL mask<>(SB), RODATA, $4",
			}},
		{"a constant table written after a label, and the operand reading it", "x: DATA mask<>+0(SB)/4, $1.0\ny: GLOBL mask<>(SB), RODATA, $4\n" + header + "\tVMOVUPS mask<>(SB), Z0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: x: DATA mask<>+0(SB)/4, $1.0",
				"line 2: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: y: GLOBL mask<>(SB), RODATA, $4",
				"line 4: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Z0",
			}},
		{"a constant table written after a ; on another function's TEXT line, and the operand reading it", "TEXT ·other(SB), NOSPLIT, $0-0; DATA mask<>+0(SB)/4, $1.0; GLOBL mask<>(SB), RODATA, $4\n\tRET\n\n" + header + "\tVMOVUPS mask<>(SB), Z0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: TEXT ·other(SB), NOSPLIT, $0-0; DATA mask<>+0(SB)/4, $1.0; GLOBL mask<>(SB), RODATA, $4",
				"line 5: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Z0",
			}},
		{"a // inside a string literal, which this reading cuts the line at and the directive refuses all the same", header + "\tMOVQ AX, BX\ny: DATA x<>+0(SB)/2, $\"//\"; VXORPS Z1, Z2, Z3\n\tRET\n",
			[]string{"line 3: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: y: DATA x<>+0(SB)/2, $\""}},
		{"a text that does not end with a RET, another function's text next", header + "\tVZEROUPPER\nTEXT ·sneaky(SB), NOSPLIT, $0-0\n\tVXORPS Z1, Z2, Z3\n\tRET\n",
			[]string{"line 2: the last instruction of this text is not a RET, so control runs on past it into what the assembler lays after the text: VZEROUPPER"}},
		{"a text that does not end with a RET, at the end of the source", header + "\tVZEROUPPER\n\ndone:\n\t// nothing\n",
			[]string{"line 2: the last instruction of this text is not a RET, so control runs on past it into what the assembler lays after the text: VZEROUPPER"}},
		{"a text holding no instruction", header + "\nTEXT ·sneaky(SB), NOSPLIT, $0-0\n\tVXORPS Z1, Z2, Z3\n\tRET\n",
			[]string{"the text of kernelAVX512 holds no instruction, so no RET closes it and control runs on into what the assembler lays after the text"}},
		{"a // comment naming a /*, which the assembler reads as no comment", header + "\tVZEROUPPER // /*\n\tRET\n", nil},
		{"another function's text", header + "\tRET\n\nTEXT ·kernelAVX(SB), NOSPLIT, $0-88\n\tVXORPS Z1, Z2, Z3\n\tRET\n", nil},
		{"no text of the function", "TEXT ·kernelGo(SB), NOSPLIT, $0-88\n\tRET\n",
			[]string{"no TEXT line of kernelAVX512"}},
		{avx512KernelFile, string(raw), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := avx512KernelProblems(c.source, avx512KernelFunction)
			if !slices.Equal(got, c.want) {
				t.Errorf("avx512KernelProblems: expected %q, got %q", c.want, got)
			}
		})
	}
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
// given no alignment; every fused multiply-add. The list is written by hand from the instruction
// set's reference, as avx512Mnemonics is: nothing checks it against the reference.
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

// symbolOperand matches an operand naming a symbol: Go's assembler names one through the static
// base pseudo-register, SB, and this holds the spellings that write SB between parentheses —
// ·name(SB), name(SB), the file-local ·name<>(SB) and name<>(SB), with or without an offset — a
// space or a tab inside them included (MOVQ $·other( SB ), AX assembles, where sb is "expected
// pseudo-register"). A /* */ comment inside those parentheses is not matched here: the assembler
// takes one wherever a token separator may go, so MOVQ $·other(/*x*/SB), AX assembles to the very
// bytes of MOVQ $·other(SB), AX, and blockComment refuses such a comment anywhere in the source,
// before this reading reaches an operand. This kernel names a symbol nowhere: it takes its
// arguments from the stack, through FP, and reads and writes through the registers it loads from
// there. A file-local symbol is refused with the others, since a file-local TEXT is a function too
// and this reading covers one text block, so letting those through would leave open the route
// avxKernelProblems describes.
//
// What the refusal costs: it refuses nothing kernel_amd64.s holds today, and this is a test, so no
// run of sptenc changes with it. What it will refuse one day is a constant table in that file, the
// DATA and GLOBL pair an instruction then reads, which is likelier to be wanted than that route is
// to be taken: the instruction reading the table names a symbol and is refused here, and the
// directives themselves are refused by dataDirective wherever they sit in the source. Adding such
// a table is then an amendment of those two rules and of the reasons written on them, not a
// transgression.
var symbolOperand = regexp.MustCompile(`\(\s*SB\s*\)`)

// blockComment matches the opening or the closing of a /* */ comment, which kernel_amd64.s holds
// nowhere. The assembler takes such a comment wherever a token separator may go, where this reading
// reads one statement a line, with a // comment cut off it, so a comment in an operand hides that
// operand from a rule written on the text of the line: measured with go tool asm (go1.27.4,
// GOOS=linux GOARCH=amd64), MOVQ $·other(/*x*/SB), AX, MOVQ $·other(SB/*x*/), AX,
// MOVQ $·other( /* */ SB ), AX and MOVQ $·other(/*//*/SB), AX each assemble to 488d0500000000 with
// an R_PCREL relocation to the symbol, as MOVQ $·other(SB), AX does, and symbolOperand matches none
// of them; VBROADCASTSS X8/*x*/, Y10 assembles to c4427d18d0, its AVX2 register form, where
// vectorRegister reads X8/*x*/ and matches no register. The same comment after the # of a directive
// hides the directive: #/*x*/define VZEROUPPER VPERMPS Y1, Y2, Y3 defines that macro (the kernel's
// VZEROUPPER assembled as c4e26d16d9, VPERMPS Y1, Y2, Y3) and #/*x*/include "macros.h" is read as
// an include (the assembler went looking for that header and failed on opening it), neither
// matching macroDefinition nor macroInclude. And a comment holding a newline continues the
// statement across the lines it spans, which is the only continuation the assembler takes (a
// backslash, a newline inside parentheses, after a comma or after a mnemonic each failed to
// assemble), so the operands of one instruction can sit on a later line, behind a // this reading
// cuts off: VMULPS /* a then // b */ Z10, Z8, Z14 assembles to 62513c4859f2, VMULPS Z10, Z8, Z14,
// which needs AVX512F, where this reading sees a VMULPS without an operand and then an empty line;
// the mask register, an X or Y register numbered 16 or above and an encoded BYTE were hidden the
// same way (62517c291000, 62a1542059f4, 90).
//
// Refusing the comment refuses that class whole, where teaching each rule to read around one would
// leave the next rule to write: the line that opens a comment is read and refused whatever follows
// it, since a comment that opens shows its /* before any // of its line, the assembler taking
// whichever of the two comes first (VZEROUPPER // /* assembles, leaving no comment open). The line
// is cut of its // comment before this is matched, so a // comment naming a /* is not refused, as
// the assembler reads none there.
//
// That cut is exact only where // opens a comment, and what saves it from a // written inside a
// string literal is the assembler and not this rule: y: DATA x<>+0(SB)/2, $"//";
// VPERMPS Y1, Y2, Y3 written in the text assembles with VPERMPS Y1, Y2, Y3 inside kernelAVX
// (c4e26d16d9, an instruction AVX2 adds), the assembler reading no comment inside a literal where
// the cut leaves neither the ; nor the statement after it. The Go assembler takes a string literal
// in no statement the two lists of this check allow — MOVQ $"ab", AX, VMOVUPS $"ab", Y0,
// VMULPS $"ab", Y8, Y14, RET $"ab" and ADDQ $"ab", DI are each "unexpected addr1: type=6" and
// JMP $"ab" is "cannot assemble jump" — so a literal reaches this reading in a DATA directive,
// which dataDirective refuses wherever it sits and which is what refuses that line, in an #include,
// refused unless it is exactly textflagInclude, or in a #line, which renumbers and renames the
// lines after it and writes no instruction (#line 100 "a//b" assembles, the three instructions
// after it reported by go tool objdump as the lines 99, 100 and 101 of a file named a/b). A
// statement taking a string literal and holding an instruction after it would not be read: this is
// a property of the assembler, not a rule here.
//
// What the refusal costs: kernel_amd64.s may hold no /* */ comment at all, its prose included, so
// the comments of its header and of its text stay //; and the lines a comment spanning several of
// them hides from the assembler are refused although they are not code. It refuses nothing that
// file holds today, and this is a test, so no run of sptenc changes with it.
var blockComment = regexp.MustCompile(`/\*|\*/`)

// dataDirective matches the words DATA and GLOBL, the two directives a constant of the file is
// written as, which sit outside the text of a function and which kernel_amd64.s holds nowhere. It
// matches words and not statements, so a symbol or a label of either name matches too and is then
// reported as a directive, which is not what that line is: MOVQ $·DATA(SB), AX and DATA: RET both
// match (run against the regexp, not assembled), where the first is an operand naming a symbol,
// which symbolOperand refuses on its own count, and the second a label this kernel does not write,
// its four being lower case as jumpTarget requires. Such a line is refused either way and is a form
// the kernel may not hold; only the reason given is the wrong one. A pair written before the
// TEXT line is outside the lines this reading reads of the text, where a pair written after it is
// inside them, so the directive is refused wherever it sits, by a rule of its own rather than as a
// mnemonic the kernel may not use: what reads such a table is an operand naming a symbol, refused
// by symbolOperand, and the pair it reads is refused here, so that a constant table added to this
// file makes this check fail and a reader look at it.
//
// Wherever it sits is anywhere on the line and not its start: a directive is a statement, and a
// statement needs not be alone on its line nor begin it. Measured with go tool asm (go1.27.4,
// GOOS=linux GOARCH=amd64), each of these assembles and defines the constant, go tool nm reporting
// r mask<1>, where a match anchored at the start of the line reads nothing of either: a label
// before the directive, x: DATA mask<>+0(SB)/4, $1.0 then y: GLOBL mask<>(SB), RODATA, $4 written
// before the TEXT line; and another statement before it, TEXT ·other(SB), NOSPLIT, $0-0;
// DATA mask<>+0(SB)/4, $1.0; GLOBL mask<>(SB), RODATA, $4 on one line, whose own ; this reading
// does not refuse, that line being another function's TEXT line. The line is cut of its // comment
// before this is matched, so a comment naming DATA or GLOBL is not refused. RODATA, the flag of a
// GLOBL, and PCDATA and FUNCDATA hold no match: the word boundary needs a character that is not a
// word character before DATA.
//
// What the refusal costs: it refuses nothing kernel_amd64.s holds today, and this is a test, so no
// run of sptenc changes with it. What it costs is the constant table itself, later: adding one to
// this file amends two rules of this check, this one and symbolOperand's, and the reasons written
// on both, where in a file nothing reads it is a line of assembly and no more.
var dataDirective = regexp.MustCompile(`\b(DATA|GLOBL)\b`)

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

// textLastMnemonic is the mnemonic the last instruction of the text this reading covers must carry,
// so that control leaves that text through it and through nothing else. The reading covers one text
// block and stops at the next TEXT line or at the end of the source, and the assembler lays what
// follows right after that text: measured with go tool asm (go1.27.4, GOOS=linux GOARCH=amd64), a
// kernelAVX whose text ends on a VZEROUPPER followed by TEXT ·sneaky(SB), NOSPLIT, $0-0 assembles,
// go tool nm putting main.kernelAVX at 0x644, where go tool objdump shows its 3 bytes of
// VZEROUPPER, and main.sneaky at 0x647, where it shows the VPERMPS Y1, Y2, Y3 this kernel may not
// use; a kernelAVX holding no instruction at all assembles too, and go tool nm then gives
// main.kernelAVX and main.sneaky the very same address, 0x644. Whether the two stay adjacent once
// linked was not run: what is read here is that the instructions of the text are not closed by a
// RET, a form this kernel does not use, and not what a run of them would reach.
//
// The last instruction is the last line of the text this reading reads as one: a blank line, a
// label alone, a line holding a comment alone, a line already refused and continued past, and the
// lines of what follows the text are none of them. A text holding no instruction has no RET either
// and is refused as well, where a source holding no TEXT line of the function is refused as that
// instead, nothing being read of a text that is not there. The mnemonic alone is compared, so a RET
// carrying a target closes the text for this rule and is refused by the rule of its own, one
// refusal for that line.
//
// What the refusal costs: the last two lines of kernel_amd64.s are the label done: and a RET, so
// its last instruction is a RET and this refuses nothing that file holds today, and this is a test,
// so no run of sptenc changes with it. What it costs is a text whose
// last line is not its RET: one closing a loop with a backward jump, its RET written above, is
// refused although control leaves it through that RET, and the RET then has to be moved to the end
// or this rule amended with the reason for it.
const textLastMnemonic = "RET"

// avxKernelProblems reads an assembly source and returns one line per form the AVX kernel may not
// use, each giving the line of source it was read on, and no line when every instruction is one of
// the forms the kernel uses. It reads the text of function, from its TEXT line to the next one or
// the end of the source (as the check of the AVX-512 kernel reads its own), and refuses, of that
// text and of its TEXT line: a line holding a ; (one statement a line, so that a statement written
// after the TEXT line's own is read too), a BYTE, WORD, LONG or QUAD directive (an encoded
// instruction), an operand naming a ZMM register, an operand naming an X or Y register numbered 16
// or above, an operand naming an opmask register (K0 to K7), a VBROADCASTSS reading a register
// instead of memory, a jump whose target is not a label of that text, a RET carrying a target,
// which the assembler turns into a jump to it (RET ·other(SB) assembles as JMP to that symbol and
// RET AX as JMP AX, both run through go tool asm), a mnemonic outside avxMnemonics and
// avxOtherMnemonics, and last an operand naming a symbol, which this kernel does nowhere: that
// refusal comes after the others, so a jump or a RET carrying a symbol is still reported as a jump
// or a RET. Of the whole source, wherever the line sits, it refuses a #define, which could hide an
// instruction from this reading, a line holding an #include that is not exactly
// #include "textflag.h", which could bring such a macro in from another file, a /* */ comment,
// which the assembler takes wherever a token separator may go and which hides from this reading
// what it holds and what a comment spanning lines continues (blockComment), and a DATA or GLOBL
// directive, the pair a constant table of this file would be written as (dataDirective). Of the
// text as a whole it refuses a last instruction that is not a RET, a text holding no instruction
// among those (textLastMnemonic), and of the source as a whole one holding no TEXT line of
// function: those three are reported after the lines rather than among them, and the first of them
// names the line of that last instruction. One problem a line, the first that holds: a line already
// refused says nothing more about itself, save that the refusal of the last instruction names its
// line too, so a last line refused on another count carries two problems under the same line
// number (a text whose one instruction is VMULPS Z10, Z8, Z14 gives the ZMM refusal and that one,
// both on line 2).
//
// It reads the text, not the instructions the assembler makes of it: an instruction the assembler
// accepts in a form these lists do not describe, and that their wording lets through, is not
// caught. It reads one function's text: a second TEXT block of the source is not read, and what it
// holds is not judged, though control no longer runs into it from this text, whose last instruction
// must be a RET (textLastMnemonic). It reads that source alone, so what the one include it accepts
// resolves to is not read here: the assembler
// searches the including file's directory before GOROOT, and a textflag.h placed beside this one
// shadows GOROOT's, its macros then able to put in place of a listed instruction one the kernel may
// not use, which go build was seen to do; that include is exempt here and
// TestNoTextflagHeaderBesideTheKernel holds that the kernels' directory carries no file of that
// name. Of a line outside the text and outside its TEXT line, it reads the four refusals of the
// whole source alone, and a ; there is not refused: a statement written after one on another
// function's TEXT line lands in that function, which is a text this reading does not cover
// (TEXT ·other(SB), NOSPLIT, $0-0; VPERMPS Y1, Y2, Y3 assembled that instruction inside main.other,
// through go tool asm and go tool objdump).
//
// It reads forms and not sequences, and the two ways seen of taking control out of this text are
// each closed at their door. One is a run of accepted lines, closed by the refusal of an operand
// naming a symbol: MOVQ $·other(SB), AX, then MOVQ AX, (SP), then a bare RET loads another symbol's
// address, writes it where that RET returns to and returns there (488d0500000000 with an R_PCREL
// relocation to the symbol, 48890424 and c3, through go tool asm), three lines this reading
// accepted one by one. Its first line names a symbol, as every spelling of that route must, and the
// spellings of it that hide the symbol from symbolOperand hold a /* */ comment, which is refused
// before any operand is read; a run built from instructions that name no symbol is still not
// judged. The other is no run at all: the text ending on something else than a RET, control then
// going on past its last instruction into what the assembler lays after it, closed by
// textLastMnemonic.
func avxKernelProblems(source, function string) []string {
	var problems []string
	text := regexp.MustCompile(`^TEXT\s+·(\w+)\(SB\)`)
	label := regexp.MustCompile(`^\w+:`)
	directive := regexp.MustCompile(`\b(BYTE|WORD|LONG|QUAD)\b`)
	inside, found := false, false
	lastWhere, lastCode, lastMnemonic := "", "", ""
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
		code, _, _ := strings.Cut(line, "//")
		code = strings.TrimSpace(code)
		if blockComment.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: %s", where, code))
			continue
		}
		if dataDirective.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: %s", where, code))
			continue
		}
		start := text.FindStringSubmatch(line)
		if start != nil {
			inside = start[1] == function
			found = found || inside
		}
		if !inside {
			continue
		}
		if strings.Contains(code, ";") {
			problems = append(problems, fmt.Sprintf("%s: a ; in the kernel's text, one statement a line: %s", where, code))
			continue
		}
		if start != nil {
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
		lastWhere, lastCode, lastMnemonic = where, code, mnemonic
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
		case symbolOperand.MatchString(operands):
			problems = append(problems, fmt.Sprintf("%s: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: %s", where, code))
		}
	}
	switch {
	case !found:
		problems = append(problems, fmt.Sprintf("no TEXT line of %s", function))
	case lastMnemonic == "":
		problems = append(problems, fmt.Sprintf("the text of %s holds no instruction, so no %s closes it and control runs on into what the assembler lays after the text", function, textLastMnemonic))
	case lastMnemonic != textLastMnemonic:
		problems = append(problems, fmt.Sprintf("%s: the last instruction of this text is not a %s, so control runs on past it into what the assembler lays after the text: %s", lastWhere, textLastMnemonic, lastCode))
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
// The cases of the jumps, of the RET and of the two macro directives hold each spelling the
// assembler accepts of the form they refuse, since a rule written for one spelling of such a form
// lets the others through; those of the operands naming a symbol hold the spellings written without
// a /* */ comment, the ones holding one being refused as comments, which the cases of the comment
// hold for each rule a comment was measured to defeat (symbolOperand, vectorRegister, zRegister,
// macroDefinition, macroInclude) and for the TEXT line. The cases of the DATA and GLOBL directives
// hold the four positions measured to assemble, before the TEXT line and after it, after a label
// and after a ; on another function's TEXT line, and a fifth where a // inside the string literal
// of a DATA cuts the line at a place the assembler reads no comment, which the directive refuses
// all the same. Those of the last instruction of the text hold a text ending on another form before
// another function's text and at the end of the source, past a label, a blank line and a comment,
// and a text holding no instruction.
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
		{"a symbol loaded into a register, the run that takes control out of this text", header + "\tMOVQ $·other(SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other(SB), AX"}},
		{"a symbol read by an instruction", header + "\tVMOVUPS mask<>(SB), Y0\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Y0"}},
		{"a file-local symbol of the package", header + "\tMOVQ $·other<>(SB), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other<>(SB), AX"}},
		{"a file-local symbol without the package's middle dot", header + "\tMOVQ $other<>(SB), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $other<>(SB), AX"}},
		{"a symbol named with spaces inside its parentheses", header + "\tMOVQ $·other( SB ), AX\n\tRET\n",
			[]string{"line 2: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: MOVQ $·other( SB ), AX"}},
		{"a block comment inside the parentheses of SB, the spelling of that run symbolOperand does not match", header + "\tMOVQ $·other(/*x*/SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: MOVQ $·other(/*x*/SB), AX"}},
		{"a block comment holding a //, which this reading cuts the line at", header + "\tMOVQ $·other(/*//*/SB), AX\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: MOVQ $·other(/*"}},
		{"a block comment after the register operand of VBROADCASTSS", header + "\tVBROADCASTSS X8/*x*/, Y10\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: VBROADCASTSS X8/*x*/, Y10"}},
		{"a block comment opening a statement whose operands sit on the next line", header + "\tVMULPS /* a\n\t// b */ Z10, Z8, Z14\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: VMULPS /* a"}},
		{"a block comment closing on a line of its own, both lines read", header + "\tVMULPS /* a\n\t*/ Z10, Z8, Z14\n\tRET\n",
			[]string{
				"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: VMULPS /* a",
				"line 3: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: */ Z10, Z8, Z14",
			}},
		{"a block comment after the # of a define", "#/*x*/define VZEROUPPER VPERMPS Y1, Y2, Y3\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: #/*x*/define VZEROUPPER VPERMPS Y1, Y2, Y3"}},
		{"a block comment after the # of an include", "#include \"textflag.h\"\n#/*x*/include \"macros.h\"\n" + header + "\tVZEROUPPER\n\tRET\n",
			[]string{"line 2: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: #/*x*/include \"macros.h\""}},
		{"a block comment on the TEXT line, which is then no TEXT line this reading finds", "TEXT ·kernelAVX(SB), NOSPLIT, $0-88 /*x*/\n\tRET\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this reading does not follow: TEXT ·kernelAVX(SB), NOSPLIT, $0-88 /*x*/", "no TEXT line of kernelAVX"}},
		{"a statement after a ; on the TEXT line", "TEXT ·kernelAVX(SB), NOSPLIT, $0-88; MOVQ $·other(SB), AX\n\tMOVQ AX, (SP)\n\tRET\n",
			[]string{"line 1: a ; in the kernel's text, one statement a line: TEXT ·kernelAVX(SB), NOSPLIT, $0-88; MOVQ $·other(SB), AX"}},
		{"a constant table written before the TEXT line, and the operand reading it", "DATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n" + header + "\tVMOVUPS mask<>(SB), Y0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: DATA mask<>+0(SB)/4, $1.0",
				"line 2: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: GLOBL mask<>(SB), RODATA, $4",
				"line 4: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Y0",
			}},
		{"a constant table written after the TEXT line", header + "\tRET\n\nDATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n",
			[]string{
				"line 4: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: DATA mask<>+0(SB)/4, $1.0",
				"line 5: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: GLOBL mask<>(SB), RODATA, $4",
			}},
		{"a constant table written after a label, and the operand reading it", "x: DATA mask<>+0(SB)/4, $1.0\ny: GLOBL mask<>(SB), RODATA, $4\n" + header + "\tVMOVUPS mask<>(SB), Y0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: x: DATA mask<>+0(SB)/4, $1.0",
				"line 2: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: y: GLOBL mask<>(SB), RODATA, $4",
				"line 4: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Y0",
			}},
		{"a constant table written after a ; on another function's TEXT line, and the operand reading it", "TEXT ·other(SB), NOSPLIT, $0-0; DATA mask<>+0(SB)/4, $1.0; GLOBL mask<>(SB), RODATA, $4\n\tRET\n\n" + header + "\tVMOVUPS mask<>(SB), Y0\n\tRET\n",
			[]string{
				"line 1: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: TEXT ·other(SB), NOSPLIT, $0-0; DATA mask<>+0(SB)/4, $1.0; GLOBL mask<>(SB), RODATA, $4",
				"line 5: an operand naming a symbol, which this kernel does nowhere and through which a run of accepted instructions leaves this text: VMOVUPS mask<>(SB), Y0",
			}},
		{"a // inside a string literal, which this reading cuts the line at and the directive refuses all the same", header + "\tMOVQ AX, BX\ny: DATA x<>+0(SB)/2, $\"//\"; VPERMPS Y1, Y2, Y3\n\tRET\n",
			[]string{"line 3: a DATA or GLOBL directive, which this kernel holds nowhere and this reading does not cover: y: DATA x<>+0(SB)/2, $\""}},
		{"a text that does not end with a RET, another function's text next", header + "\tVZEROUPPER\nTEXT ·sneaky(SB), NOSPLIT, $0-0\n\tVPERMPS Y1, Y2, Y3\n\tRET\n",
			[]string{"line 2: the last instruction of this text is not a RET, so control runs on past it into what the assembler lays after the text: VZEROUPPER"}},
		{"a text that does not end with a RET, at the end of the source", header + "\tVZEROUPPER\n\ndone:\n\t// nothing\n",
			[]string{"line 2: the last instruction of this text is not a RET, so control runs on past it into what the assembler lays after the text: VZEROUPPER"}},
		{"a text holding no instruction", header + "\nTEXT ·sneaky(SB), NOSPLIT, $0-0\n\tVPERMPS Y1, Y2, Y3\n\tRET\n",
			[]string{"the text of kernelAVX holds no instruction, so no RET closes it and control runs on into what the assembler lays after the text"}},
		{"a // comment naming a /*, which the assembler reads as no comment", header + "\tVZEROUPPER // /*\n\tRET\n", nil},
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

// TestKernelReadingsShareTheirMechanics: the two readings of an amd64 kernel's source, the AVX
// kernel's (avxKernelProblems) and the AVX-512 kernel's (avx512KernelProblems), hold one list and
// one switch each, since what each kernel may compute with is its own policy; the mechanics of the
// Go assembler and of the reading itself are the same for both sources, and this holds that both
// refuse every one of them: a /* */ comment, which the assembler takes wherever a token
// separator may go and which hides what it holds from a reading of the text, one spanning lines
// hiding the operands of a statement behind the // of the next line; a macro and an include, which
// can put an instruction into the source without writing it there; a ; on the TEXT line of the
// function, which writes a statement inside the kernel's text; a DATA or GLOBL pair, the constant
// table of the file, before the TEXT line as after it; a text its RET does not close, control then
// running on into what the assembler lays after it; and a text holding no instruction at all. A
// rule one reading gains and the other does not then fails here instead of waiting for a reader.
//
// Each case is the text of the function the reading covers, named in its TEXT line, so that one
// source serves both; the instructions around the mechanic are ones both kernels may use (MOVQ, a
// RET, VZEROUPPER), so that the problem reported is the mechanic's and not a mnemonic refusal. What
// is required of each reading is a problem, not which one: the wording of each is its own, and the
// cases of both forms tests hold what each says. Nothing here reads the assembler: what these texts
// assemble to is measured on the rules of the two readings, where the reasons of each are written.
//
// What this does not pin: each row asks for a problem and not for which one, so a row whose text
// another rule of the same reading also refuses still passes with the rule it was written for
// turned off. Measured by disabling one rule at a time in the AVX-512 reading alone: with the
// refusal of a text holding no instruction off, that row still passes, the neighbouring refusal of
// a last instruction that is not a RET reporting it, and no row of this table isolates that rule,
// that neighbour being a catch-all over every last mnemonic that is not a RET, the empty one
// included; with blockComment off the row of a comment closing on a line of its own passes on
// "line 3: */ is not an instruction the AVX-512 kernel may use: */ AX, BX", and with dataDirective
// off the row of a constant table written after the TEXT line passes on "line 4: DATA is not an
// instruction the AVX-512 kernel may use: DATA mask<>+0(SB)/4, $1.0" (each quoted whole, as the
// reading reports it, the second row reporting two more problems after that one). Those two rules
// still fail this table through a sibling row (the six other comment rows, and the table written
// before the TEXT line), so of the mechanics here only the refusal of a text holding no
// instruction is left unpinned by every row. What holds each rule of either reading one case at a
// time, that one included, is TestAVXKernelForms and TestAVX512KernelForms.
func TestKernelReadingsShareTheirMechanics(t *testing.T) {
	const header = "TEXT ·%s(SB), NOSPLIT, $0-0\n"
	for _, c := range []struct{ name, source string }{
		{"a /* */ comment in an operand", header + "\tMOVQ $·other(/*x*/SB), AX\n\tRET\n"},
		{"a /* */ comment holding a //", header + "\tMOVQ $·other(/*//*/SB), AX\n\tRET\n"},
		{"a /* */ comment spanning lines behind a //", header + "\tMOVQ /* a\n\t// b */ AX, BX\n\tRET\n"},
		{"a /* */ comment closing on a line of its own", header + "\tMOVQ /* a\n\t*/ AX, BX\n\tRET\n"},
		{"a /* */ comment after the # of a define", "#/*x*/define VZEROUPPER MOVQ AX, BX\n" + header + "\tRET\n"},
		{"a /* */ comment after the # of an include", "#include \"textflag.h\"\n#/*x*/include \"macros.h\"\n" + header + "\tRET\n"},
		{"a /* */ comment on the TEXT line", "TEXT ·%s(SB), NOSPLIT, $0-0 /*x*/\n\tRET\n"},
		{"a macro", "#define MADD(x, y, z) MOVQ x, y\n" + header + "\tRET\n"},
		{"a macro defined with a space after the #", "# define VZEROUPPER MOVQ AX, BX\n" + header + "\tRET\n"},
		{"an include that is not textflag.h", "#include \"textflag.h\"\n#include \"macros.h\"\n" + header + "\tRET\n"},
		{"an include with a space after the #", "#include \"textflag.h\"\n# include \"macros.h\"\n" + header + "\tRET\n"},
		{"a ; on the TEXT line", "TEXT ·%s(SB), NOSPLIT, $0-0; MOVQ AX, BX\n\tRET\n"},
		{"a constant table written before the TEXT line", "DATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n" + header + "\tRET\n"},
		{"a constant table written after the TEXT line", header + "\tRET\n\nDATA mask<>+0(SB)/4, $1.0\nGLOBL mask<>(SB), RODATA, $4\n"},
		{"a text no RET closes", header + "\tMOVQ AX, BX\n"},
		{"a text holding no instruction", header + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, reading := range []struct {
				name, function string
				problems       func(source, function string) []string
			}{
				{"the AVX kernel's reading", avxKernelFunction, avxKernelProblems},
				{"the AVX-512 kernel's reading", avx512KernelFunction, avx512KernelProblems},
			} {
				source := fmt.Sprintf(c.source, reading.function)
				problems := reading.problems(source, reading.function)
				if len(problems) == 0 {
					t.Errorf("%s reports no problem of:\n%s", reading.name, source)
					continue
				}
				t.Logf("%s: %q", reading.name, problems)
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

// assemblyArchitecture is the architecture of an assembly file of the package, the text between the
// last _ of its name and .s: kernel_arm64.s is arm64's, kernel_amd64.s and kernel_avx512_amd64.s
// amd64's.
func assemblyArchitecture(file string) string {
	return strings.TrimSuffix(file[strings.LastIndex(file, "_")+1:], ".s")
}

// encodedInstructionProblems reads the assembly source of an architecture, goarch, for the
// instructions it writes as encoded data rather than as mnemonics: the disassembly of
// TestKernelsNotFused reads the kernels of the machine's own architecture alone, where this reading
// runs on every architecture. It returns its problems in the order of the lines, each "line N: …",
// N counted from 1, and the number of lines it read as an encoded instruction. The source is split
// on \n and one trailing \r is dropped from each line, as bufio.ScanLines drops it. Per line, in
// this order:
//   - a line whose text, trimmed, starts with // is a comment, and is read no further;
//   - a macro definition, however its directive is spelled (macroDefinition), is refused, and the
//     line read on;
//   - an include that is not exactly textflagInclude (macroInclude) is refused, then a " anywhere
//     on any other line, then, on the line cut of its // comment, a /* */ comment (blockComment)
//     and a DATA or GLOBL directive (dataDirective), each line refused there being read no further;
//   - a WORD, BYTE, LONG, QUAD or DWORD alone on its line, with its operand and an optional //
//     comment, is an encoded instruction: any of them but a WORD is refused, no encoding of theirs
//     being listed; a WORD whose operand is not a literal, which is no encoding encodedInstructions
//     lists for goarch, or whose comment is not the decoding of the entry it matches, the empty
//     comment included, is refused;
//   - one of those five words elsewhere on a line, after a label for instance, is refused as an
//     encoded instruction this reading does not read.
//
// The DWORD, the include, the " and the two rules on the line cut of its comment each close a way
// of putting a fused multiply-add into an arm64 kernel past this reading, measured with go tool asm
// then go tool objdump -gnu (go1.27.4, GOOS=linux GOARCH=arm64), 0x4f911215 being FMLA (by
// element), fmla v21.4s, v16.4s, v17.s[0]:
//   - DWORD, the arm64 assembler's eight-byte directive (its other one is WORD, both in
//     cmd/internal/obj/arm64/anames.go; BYTE, LONG and QUAD are amd64's, LONG $0x90909090 being an
//     unrecognized instruction on arm64), is no WORD to \bWORD\b, which finds no word boundary
//     inside it: DWORD $0x4f911215 assembles to that FMLA then four zero bytes, and so does
//     loop: DWORD $0x4f911215 after a label. No entry is eight bytes long, so it is refused whole.
//   - A /* */ comment continues the statement it is in across the lines it spans, so what follows a
//     // on a later line is code to the assembler and a comment to this reading: /* a then
//     // */ WORD $0x4f911215 assembles to that FMLA at the second line. The line that opens such a
//     comment is refused: the assembler takes whichever of // and /* comes first on a line outside
//     a string literal (RET // a /* b assembles to a RET alone), so the line is cut of its //
//     comment before the match, and a // comment naming a /* is not refused. That holds on a line
//     holding no string literal, which is every line this rule reads, a " being refused before it.
//   - An include of another header brings in its macros, and this reading reads no header:
//     #include "m.h", m.h holding #define FMULX VFMLA V1.S4, V2.S4, V3.S4, then FMULX assembles to
//     4e21cc43, VFMLA V1.S4, V2.S4, V3.S4. textflag.h is the one include a kernel's source holds,
//     and TestNoTextflagHeaderBesideTheKernel keeps it GOROOT's.
//   - A DATA directive writes bytes into a symbol, a function's text included: TEXT ·h(SB),
//     NOSPLIT, $0-0, MOVD $1, R0 and RET, then DATA ·h+0(SB)/4, $0x4f911215, assembles, and linked
//     into a program calling h (go build, GOOS=linux GOARCH=arm64) gives h that FMLA as its first
//     instruction. GLOBL is refused with it, the pair a constant of the file is written as, as the
//     readings of the amd64 kernels refuse them (GLOBL ·g(SB), RODATA, $4 after a text assembles,
//     go tool nm giving R main.g).
//   - A // inside a string literal is no comment to the assembler and cuts the line for this
//     reading, so the two rules on the cut line would not see what follows it, and on arm64 a RET
//     takes a string literal where amd64's statements do not (RET $"//" assembles, see blockComment
//     for amd64): MOVD $1, R0 then RET $"//"; DATA ·h+0(SB)/4, $0x4f911215 assembles with that FMLA
//     first in h, and B fused, RET $"//" /* a, // */ ; fused: WORD $0x4f911215, RET assembles to a
//     jump landing on that FMLA (go tool objdump -gnu of each object). A " is refused on the whole
//     line, before the cut, on every line read but textflagInclude, the one line of a kernel's
//     source that holds one: so a " is refused in a // comment after a statement too, which is not
//     code, where a line that is a // comment alone is skipped before.
//
// None of the package's assembly files holds a DWORD, a /* or a */, a DATA or a GLOBL, an include
// but #include "textflag.h", or a " outside it, so these rules refuse nothing they hold today, and
// this is a test: no run of sptenc changes with them. It reads text, not what the assembler makes
// of it: a fused instruction written as a mnemonic (VFMLA V1.S4, V2.S4, V3.S4 assembles) is left to
// the disassembly of TestKernelsNotFused, so on arm64 alone for the NEON kernel.
func encodedInstructionProblems(source, goarch string) (problems []string, words int) {
	encoded := regexp.MustCompile(`^\s*(WORD|BYTE|LONG|QUAD|DWORD)\s+\$(\S+)\s*(?://\s*(.*))?$`)
	directive := regexp.MustCompile(`\b(WORD|BYTE|LONG|QUAD|DWORD)\b`)
	for n, line := range strings.Split(source, "\n") {
		where := fmt.Sprintf("line %d", n+1)
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		if macroDefinition.MatchString(line) {
			problems = append(problems, fmt.Sprintf("%s: a macro, which could hide an encoded instruction from this test: %s", where, strings.TrimSpace(line)))
		}
		if macroInclude.MatchString(line) && strings.TrimSpace(line) != textflagInclude {
			problems = append(problems, fmt.Sprintf("%s: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an encoded instruction from this test: %s", where, strings.TrimSpace(line)))
			continue
		}
		if strings.Contains(line, `"`) && strings.TrimSpace(line) != textflagInclude {
			problems = append(problems, fmt.Sprintf("%s: a \" outside #include \"textflag.h\", which can open a string literal whose // the assembler reads as no comment where this test cuts the line: %s", where, strings.TrimSpace(line)))
			continue
		}
		code, _, _ := strings.Cut(line, "//")
		code = strings.TrimSpace(code)
		if blockComment.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a /* */ comment, which the assembler takes wherever a token separator may go and this test does not follow: %s", where, code))
			continue
		}
		if dataDirective.MatchString(code) {
			problems = append(problems, fmt.Sprintf("%s: a DATA or GLOBL directive, which can write an instruction into a function's text past this test: %s", where, code))
			continue
		}
		m := encoded.FindStringSubmatch(line)
		if m == nil {
			if directive.MatchString(line) {
				problems = append(problems, fmt.Sprintf("%s: an encoded instruction this test does not read: %s", where, strings.TrimSpace(line)))
			}
			continue
		}
		words++
		if m[1] != "WORD" {
			problems = append(problems, fmt.Sprintf("%s: a %s, none listed: %s", where, m[1], strings.TrimSpace(line)))
			continue
		}
		w, err := strconv.ParseUint(m[2], 0, 32)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: not a literal word: %s", where, m[2]))
			continue
		}
		var known bool
		for _, instruction := range encodedInstructions {
			if instruction.goarch != goarch || uint32(w)&instruction.mask != instruction.value {
				continue
			}
			known = true
			if decoded := instruction.decode(uint32(w)); m[3] != decoded {
				problems = append(problems, fmt.Sprintf("%s: %#08x is %q, the comment says %q", where, w, decoded, m[3]))
			}
		}
		if !known {
			problems = append(problems, fmt.Sprintf("%s: %#08x is not an encoding the kernels may use", where, w))
		}
	}
	return problems, words
}

// TestEncodedInstructionReading: encodedInstructionProblems, the reading of TestKernelsNotFused,
// holds each of its rules on a literal text, so that loosening one fails here and not only on the
// day a source holds the form it refuses: the package's three assembly files as the cases that
// pass, with the number of encoded instructions each holds, then the cases of each rule, each
// refusal written whole, among them lines a refusal must stop the reading of, a later rule then
// refusing them too if it did not. The encodings are arm64's, assembled by go tool asm and
// disassembled by go tool objdump -gnu (go1.27.4): 0x4f919215 is fmul v21.4s, v16.4s, v17.s[0], the
// one listed, 0x4f911215 fmla v21.4s, v16.4s, v17.s[0] and 0x4e22d420 fadd v0.4s, v1.4s, v2.4s.
// BYTE, LONG and QUAD are no arm64 directive, hence their cases under amd64, where each assembles,
// alone on its line and after a label, to one, four and eight 0x90 bytes. Every case but the three
// files fails with its own rule taken out of the reading, or the reading of its line not stopped.
func TestEncodedInstructionReading(t *testing.T) {
	const listed = "\tWORD $0x4f919215 // fmul v21.4s, v16.4s, v17.s[0]"
	type readingCase struct {
		name, goarch, source string
		want                 []string
		words                int
	}
	var cases []readingCase
	for _, kernel := range []struct {
		file  string
		words int
	}{{"kernel_arm64.s", 16}, {avxKernelFile, 0}, {avx512KernelFile, 0}} {
		raw, err := os.ReadFile(kernel.file)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, readingCase{kernel.file, assemblyArchitecture(kernel.file), string(raw), nil, kernel.words})
	}
	cases = append(cases, []readingCase{
		{"a listed encoding with its decoding", "arm64", listed + "\n", nil, 1},
		{"a comment line holding a WORD", "arm64", "// WORD $0x4f911215\n", nil, 0},
		{"a macro defined with a space after the #", "arm64", "# define FMULX VFMLA V1.S4, V2.S4, V3.S4\n",
			[]string{"line 1: a macro, which could hide an encoded instruction from this test: # define FMULX VFMLA V1.S4, V2.S4, V3.S4"}, 0},
		{"a macro defined with a tab after the #", "arm64", "#\tdefine FMULX VFMLA V1.S4, V2.S4, V3.S4\n",
			[]string{"line 1: a macro, which could hide an encoded instruction from this test: #\tdefine FMULX VFMLA V1.S4, V2.S4, V3.S4"}, 0},
		{"a macro defined as #define", "arm64", "#define FMULX VFMLA V1.S4, V2.S4, V3.S4\n",
			[]string{"line 1: a macro, which could hide an encoded instruction from this test: #define FMULX VFMLA V1.S4, V2.S4, V3.S4"}, 0},
		{"an encoded LONG", "amd64", "\tLONG $0x90909090\n",
			[]string{"line 1: a LONG, none listed: LONG $0x90909090"}, 1},
		{"an encoded QUAD", "amd64", "\tQUAD $0x9090909090909090\n",
			[]string{"line 1: a QUAD, none listed: QUAD $0x9090909090909090"}, 1},
		{"an encoded BYTE", "amd64", "\tBYTE $0x90\n",
			[]string{"line 1: a BYTE, none listed: BYTE $0x90"}, 1},
		{"a LONG after a label", "amd64", "loop:\tLONG $0x90909090\n",
			[]string{"line 1: an encoded instruction this test does not read: loop:\tLONG $0x90909090"}, 0},
		{"a WORD after a label", "arm64", "loop:\tWORD $0x4f911215\n",
			[]string{"line 1: an encoded instruction this test does not read: loop:\tWORD $0x4f911215"}, 0},
		{"a WORD not listed", "arm64", "\tWORD $0x4e22d420 // fadd v0.4s, v1.4s, v2.4s\n",
			[]string{"line 1: 0x4e22d420 is not an encoding the kernels may use"}, 1},
		{"a fused instruction encoded", "arm64", "\tWORD $0x4f911215 // fmla v21.4s, v16.4s, v17.s[0]\n",
			[]string{"line 1: 0x4f911215 is not an encoding the kernels may use"}, 1},
		{"a listed encoding under another architecture", "amd64", listed + "\n",
			[]string{"line 1: 0x4f919215 is not an encoding the kernels may use"}, 1},
		{"a listed encoding whose comment names another instruction", "arm64", "\tWORD $0x4f919215 // fmul v22.4s, v16.4s, v17.s[0]\n",
			[]string{`line 1: 0x4f919215 is "fmul v21.4s, v16.4s, v17.s[0]", the comment says "fmul v22.4s, v16.4s, v17.s[0]"`}, 1},
		{"a listed encoding with no comment", "arm64", "\tWORD $0x4f919215\n",
			[]string{`line 1: 0x4f919215 is "fmul v21.4s, v16.4s, v17.s[0]", the comment says ""`}, 1},
		{"a WORD that is not a literal", "arm64", "\tWORD $(0x4f919215)\n",
			[]string{"line 1: not a literal word: (0x4f919215)"}, 1},
		{"a line ending in a carriage return", "arm64", listed + "\r\n", nil, 1},
		{"an encoded DWORD", "arm64", "\tDWORD $0x4f911215\n",
			[]string{"line 1: a DWORD, none listed: DWORD $0x4f911215"}, 1},
		{"a /* */ comment hiding a line behind a //", "arm64", "\t/* a\n\t// */ WORD $0x4f911215\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this test does not follow: /* a"}, 0},
		{"an include of another header", "arm64", "#include \"textflag.h\"\n#include \"m.h\"\n",
			[]string{"line 2: an include that is not exactly #include \"textflag.h\", which could bring in a macro hiding an encoded instruction from this test: #include \"m.h\""}, 0},
		{"a // comment naming a /*, which the assembler reads as no comment", "arm64", "\tRET // a /* b\n", nil, 0},
		{"a DATA directive", "arm64", "DATA ·h+0(SB)/4, $0x4f911215\n",
			[]string{"line 1: a DATA or GLOBL directive, which can write an instruction into a function's text past this test: DATA ·h+0(SB)/4, $0x4f911215"}, 0},
		{"a GLOBL directive", "arm64", "GLOBL ·g(SB), RODATA, $4\n",
			[]string{"line 1: a DATA or GLOBL directive, which can write an instruction into a function's text past this test: GLOBL ·g(SB), RODATA, $4"}, 0},
		{"a BYTE after a label", "amd64", "loop:\tBYTE $0x90\n",
			[]string{"line 1: an encoded instruction this test does not read: loop:\tBYTE $0x90"}, 0},
		{"a QUAD after a label", "amd64", "loop:\tQUAD $0x9090909090909090\n",
			[]string{"line 1: an encoded instruction this test does not read: loop:\tQUAD $0x9090909090909090"}, 0},
		{"a DWORD after a label", "arm64", "loop:\tDWORD $0x4f911215\n",
			[]string{"line 1: an encoded instruction this test does not read: loop:\tDWORD $0x4f911215"}, 0},
		{"a DATA after a RET whose string literal holds a //", "arm64", "#include \"textflag.h\"\n\nTEXT ·h(SB), NOSPLIT, $0-0\n\tMOVD $1, R0\n\tRET $\"//\"; DATA ·h+0(SB)/4, $0x4f911215\n",
			[]string{"line 5: a \" outside #include \"textflag.h\", which can open a string literal whose // the assembler reads as no comment where this test cuts the line: RET $\"//\"; DATA ·h+0(SB)/4, $0x4f911215"}, 0},
		{"a /* */ comment after a RET whose string literal holds a //", "arm64", "#include \"textflag.h\"\n\nTEXT ·h(SB), NOSPLIT, $0-0\n\tB fused\n\tRET $\"//\" /* a\n\t// */ ; fused: WORD $0x4f911215\n\tRET\n",
			[]string{"line 5: a \" outside #include \"textflag.h\", which can open a string literal whose // the assembler reads as no comment where this test cuts the line: RET $\"//\" /* a"}, 0},
		{"a WORD after a RET whose string literal holds a //", "arm64", "\tRET $\"//\"; WORD $0x4f911215\n",
			[]string{"line 1: a \" outside #include \"textflag.h\", which can open a string literal whose // the assembler reads as no comment where this test cuts the line: RET $\"//\"; WORD $0x4f911215"}, 0},
		{"a /* */ comment before a WORD", "arm64", "\t/* x */ WORD $0x4f911215\n",
			[]string{"line 1: a /* */ comment, which the assembler takes wherever a token separator may go and this test does not follow: /* x */ WORD $0x4f911215"}, 0},
		{"a DATA directive before a WORD", "arm64", "DATA ·f+0(SB)/4, $0x4f911215; WORD $0x4f911215\n",
			[]string{"line 1: a DATA or GLOBL directive, which can write an instruction into a function's text past this test: DATA ·f+0(SB)/4, $0x4f911215; WORD $0x4f911215"}, 0},
		{"a DATA named in a // comment", "arm64", "\tRET // DATA\n", nil, 0},
	}...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, words := encodedInstructionProblems(c.source, c.goarch)
			if !slices.Equal(got, c.want) {
				t.Errorf("encodedInstructionProblems: expected %q, got %q", c.want, got)
			}
			if words != c.words {
				t.Errorf("encodedInstructionProblems: expected %d encoded instructions, got %d", c.words, words)
			}
		})
	}
}

// TestKernelsNotFused: (a) the kernels of the build of the tests, built again and disassembled by
// go tool objdump, hold no fused multiply-add instruction; (b) every assembly file of the package,
// whatever its architecture, passes encodedInstructionProblems: every instruction it writes as an
// encoded WORD is one of encodedInstructions, the comment after it naming the instruction it
// encodes, and it holds no other encoded directive, no macro, no include but textflag.h, no "
// outside it, no /* */ comment and no DATA or GLOBL directive, each of which could hide such an
// instruction from that reading, whose rules TestEncodedInstructionReading holds one by one on
// literal texts; and on amd64 no instruction of a kernel is left undecoded by the disassembler,
// which would hide it from (a). (b) runs on every architecture, (a) on the machine's own alone. The
// forms the texts of the two amd64 kernels may hold are read by TestAVXKernelForms and
// TestAVX512KernelForms. The order of the terms of each output is held by TestKernelEqualsGo and by
// the SHA-256 of the fixture's probabilities. Needs the go command in the PATH for (a). A limit of
// (a): go tool objdump of go1.27.4 lists the VZEROUPPER of the amd64 kernels and the RET after it as
// one instruction of 4 bytes, so that RET is not seen by it.
func TestKernelsNotFused(t *testing.T) {
	// (b) the encoded instructions of every kernel source, whatever the architecture
	files, err := filepath.Glob("*.s")
	if err != nil {
		t.Fatal(err)
	}
	words := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		problems, n := encodedInstructionProblems(string(raw), assemblyArchitecture(file))
		for _, problem := range problems {
			t.Errorf("%s: %s", file, problem)
		}
		words += n
	}
	t.Logf("%d encoded instructions read in %d assembly files", words, len(files))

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
