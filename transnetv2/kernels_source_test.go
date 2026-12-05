//go:build !transnetv2_nokernels

package transnetv2

import (
	"bufio"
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
// instruction it encodes. The order of the terms of each output is held by TestKernelEqualsGo and by
// the SHA-256 of the fixture's probabilities. Needs the go command in the PATH for (a).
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
