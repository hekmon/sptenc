package childprocess

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// startFunctions are, by import path, the functions of the standard library and of
// golang.org/x/sys that start a process, or replace the process with another, without going
// through this package: a reference to one outside this package, called or taken as a value, is a
// start that escapes the configuration of Command and CommandContext.
//
// golang.org/x/sys/execabs's constructors have os/exec's signatures and return an *exec.Cmd
// without this package's configuration. windows.ShellExecuteEx is not in the golang.org/x/sys the
// module requires (v0.50.0): it is listed for a later one.
var startFunctions = map[string][]string{
	"os/exec":                  {"Command", "CommandContext"},
	"golang.org/x/sys/execabs": {"Command", "CommandContext"},
	"os":                       {"StartProcess"},
	"syscall":                  {"StartProcess", "ForkExec", "Exec", "CreateProcess", "CreateProcessAsUser"},
	"golang.org/x/sys/unix":    {"Exec"},
	"golang.org/x/sys/windows": {"CreateProcess", "CreateProcessAsUser", "ShellExecute", "ShellExecuteEx"},
}

// cmdPackages are the packages whose Cmd is exec.Cmd (execabs.Cmd is an alias of it).
var cmdPackages = []string{"os/exec", "golang.org/x/sys/execabs"}

// lockFunctions are, by import path, the functions no non-test code of the module may call, this
// package's included: on Linux the kernel sends a child's Pdeathsig when the thread that started
// it dies, and Go's runtime ends a thread while the process lives when a goroutine locked to it
// exits, killing a child sptenc still needs.
var lockFunctions = map[string][]string{
	"runtime": {"LockOSThread"},
}

// startProblems reads the source of one file and returns what it holds that this package forbids:
// a start function of startFunctions, a value of exec.Cmd (a composite literal, new, a variable:
// anything naming exec.Cmd but as *exec.Cmd), and an assignment to a field named SysProcAttr
// (which would replace or change the configuration Command and CommandContext gave the command),
// unless the file is one of this package (exempt), and a lock function of lockFunctions in any
// file. The packages are recognised by their
// import path, whatever name the file gives them; a dot import of one of them is refused, its
// functions then going by their bare names.
//
// It reads the syntax of the file alone. A start reached through a dependency, reflect or
// go:linkname is not seen. A variable of the file named as one of those imports is taken for it, so
// a method Command called on it is refused though it starts nothing; and a field named SysProcAttr
// is refused whatever its type: false refusals, never a missed start.
func startProblems(fset *token.FileSet, file *ast.File, exempt bool) []string {
	var problems []string
	report := func(pos token.Pos, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
	}
	forbidden := map[string][]string{} // local name of an import → names forbidden through it
	execNames := map[string]bool{}     // local names of os/exec
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			report(spec.Pos(), "unreadable import path %s", spec.Path.Value)
			continue
		}
		var names []string
		if !exempt {
			names = append(names, startFunctions[path]...)
		}
		names = append(names, lockFunctions[path]...)
		watchCmd := slices.Contains(cmdPackages, path) && !exempt
		if len(names) == 0 && !watchCmd {
			continue
		}
		local := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			local = spec.Name.Name
		}
		switch local {
		case "_":
			continue
		case ".":
			report(spec.Pos(), "dot import of %q: its functions would go by their bare names", path)
			continue
		}
		forbidden[local] = append(forbidden[local], names...)
		if watchCmd {
			execNames[local] = true
		}
	}
	if !exempt {
		ast.Inspect(file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range assign.Lhs {
				ast.Inspect(lhs, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SysProcAttr" {
						report(sel.Pos(), "an assignment to SysProcAttr, which replaces or changes the configuration of this package")
						return false
					}
					return true
				})
			}
			return true
		})
	}
	pointed := map[*ast.SelectorExpr]bool{} // exec.Cmd under a *
	ast.Inspect(file, func(n ast.Node) bool {
		if star, ok := n.(*ast.StarExpr); ok {
			if sel, ok := star.X.(*ast.SelectorExpr); ok {
				pointed[sel] = true
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if slices.Contains(forbidden[pkg.Name], sel.Sel.Name) {
			report(sel.Pos(), "%s.%s", pkg.Name, sel.Sel.Name)
		}
		if execNames[pkg.Name] && sel.Sel.Name == "Cmd" && !pointed[sel] {
			report(sel.Pos(), "a value of %s.Cmd, not made by this package", pkg.Name)
		}
		return true
	})
	return problems
}

// parseSource parses one source text, failing the test on a syntax error.
func parseSource(t *testing.T, fset *token.FileSet, name, src string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// TestStartProblems holds each rule of startProblems on literal sources, so that a rule removed
// or narrowed fails here whatever the module holds: each refused text must give at least one
// problem, each accepted text none.
func TestStartProblems(t *testing.T) {
	refused := map[string]string{
		"a start written directly": `package p
import "os/exec"
func f() { _ = exec.Command("ffmpeg").Run() }`,
		"a start with a context written directly": `package p
import ("context"; "os/exec")
func f(ctx context.Context) { _ = exec.CommandContext(ctx, "ffmpeg").Run() }`,
		"an aliased import": `package p
import run "os/exec"
func f() { _ = run.Command("ffmpeg").Run() }`,
		"a function taken as a value": `package p
import "os/exec"
var start = exec.CommandContext`,
		"a composite literal": `package p
import "os/exec"
func f() { _ = (&exec.Cmd{Path: "ffmpeg"}).Run() }`,
		"a composite literal through an aliased import": `package p
import x "os/exec"
func f() { c := x.Cmd{Path: "ffmpeg"}; _ = c.Run() }`,
		"new": `package p
import "os/exec"
func f() { c := new(exec.Cmd); c.Path = "ffmpeg"; _ = c.Run() }`,
		"a variable": `package p
import "os/exec"
func f() { var c exec.Cmd; c.Path = "ffmpeg"; _ = c.Run() }`,
		"a dot import": `package p
import . "os/exec"
func f() { _ = Command("ffmpeg").Run() }`,
		"execabs.Command": `package p
import "golang.org/x/sys/execabs"
func f() { _ = execabs.Command("ffmpeg").Run() }`,
		"execabs.CommandContext": `package p
import ("context"; "golang.org/x/sys/execabs")
func f(ctx context.Context) { _ = execabs.CommandContext(ctx, "ffmpeg").Run() }`,
		"an execabs.Cmd literal": `package p
import "golang.org/x/sys/execabs"
func f() { _ = (&execabs.Cmd{Path: "ffmpeg"}).Run() }`,
		"windows.ShellExecute": `package p
import "golang.org/x/sys/windows"
func f(file *uint16) error { return windows.ShellExecute(0, nil, file, nil, nil, 0) }`,
		"windows.ShellExecuteEx": `package p
import "golang.org/x/sys/windows"
var start = windows.ShellExecuteEx`,
		"SysProcAttr replaced": `package p
import "github.com/hekmon/sptenc/childprocess"
func f() { cmd := childprocess.Command("ffmpeg"); cmd.SysProcAttr = nil; _ = cmd.Run() }`,
		"SysProcAttr replaced by another": `package p
import ("syscall"; "github.com/hekmon/sptenc/childprocess")
func f() { cmd := childprocess.Command("ffmpeg"); cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}; _ = cmd.Run() }`,
		"a field of SysProcAttr set": `package p
import "github.com/hekmon/sptenc/childprocess"
func f() { cmd := childprocess.Command("ffmpeg"); cmd.SysProcAttr.Setpgid = true; _ = cmd.Run() }`,
		"SysProcAttr overwritten through its pointer": `package p
import ("syscall"; "github.com/hekmon/sptenc/childprocess")
func f() { cmd := childprocess.Command("ffmpeg"); *cmd.SysProcAttr = syscall.SysProcAttr{}; _ = cmd.Run() }`,
		"SysProcAttr among several assigned": `package p
import "github.com/hekmon/sptenc/childprocess"
func f() { cmd := childprocess.Command("ffmpeg"); var n int; n, cmd.SysProcAttr = 1, nil; _ = n }`,
		"os.StartProcess": `package p
import "os"
func f() { _, _ = os.StartProcess("ffmpeg", nil, nil) }`,
		"syscall.StartProcess": `package p
import "syscall"
func f() { _, _, _ = syscall.StartProcess("ffmpeg", nil, nil) }`,
		"syscall.ForkExec, aliased": `package p
import sc "syscall"
func f() { _, _ = sc.ForkExec("ffmpeg", nil, nil) }`,
		"syscall.Exec": `package p
import "syscall"
func f() { _ = syscall.Exec("ffmpeg", nil, nil) }`,
		"unix.Exec": `package p
import "golang.org/x/sys/unix"
func f() { _ = unix.Exec("ffmpeg", nil, nil) }`,
		"windows.CreateProcess": `package p
import "golang.org/x/sys/windows"
var start = windows.CreateProcess`,
		"runtime.LockOSThread": `package p
import "runtime"
func f() { runtime.LockOSThread() }`,
		"runtime.LockOSThread, aliased": `package p
import rt "runtime"
func f() { go func() { rt.LockOSThread() }() }`,
	}
	accepted := map[string]string{
		"this package's constructors and the other names of os/exec": `package p
import ("errors"; "os/exec"; "github.com/hekmon/sptenc/childprocess")
func f() error {
	var cmd *exec.Cmd = childprocess.Command("ffmpeg")
	var exitErr *exec.ExitError
	if _, err := exec.LookPath("ffmpeg"); err != nil { return err }
	if err := cmd.Run(); errors.As(err, &exitErr) { return err }
	return nil
}`,
		"a function named Command of another package": `package p
import "github.com/urfave/cli/v3"
var c = cli.Command{Name: "x"}`,
		"runtime's other functions": `package p
import "runtime"
var n = runtime.GOMAXPROCS(0)
func f() { runtime.UnlockOSThread() }`,
		"a blank import": `package p
import _ "os/exec"`,
		"SysProcAttr read": `package p
import "github.com/hekmon/sptenc/childprocess"
func f() bool { return childprocess.Command("ffmpeg").SysProcAttr != nil }`,
	}
	fset := token.NewFileSet()
	for name, src := range refused {
		if problems := startProblems(fset, parseSource(t, fset, name+".go", src), false); len(problems) == 0 {
			t.Errorf("%s: not refused", name)
		}
	}
	for name, src := range accepted {
		if problems := startProblems(fset, parseSource(t, fset, name+".go", src), false); len(problems) != 0 {
			t.Errorf("%s: refused: %v", name, problems)
		}
	}
	// this package's own files may start processes, never lock a thread
	exempt := `package childprocess
import ("os/exec"; "runtime"; "syscall")
func Command(name string) *exec.Cmd { cmd := exec.Command(name); cmd.SysProcAttr = &syscall.SysProcAttr{}; return cmd }
func g() { runtime.LockOSThread() }`
	problems := startProblems(fset, parseSource(t, fset, "exempt.go", exempt), true)
	if len(problems) != 1 || !strings.Contains(problems[0], "LockOSThread") {
		t.Errorf("a file of this package: expected the lock alone refused, got %v", problems)
	}
}

// moduleRoot returns the directory of the module's go.mod, above the test's directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

// TestNoDirectStart reads every non-test Go file of the module, whatever its build constraints
// (directories starting with a dot or an underscore and testdata aside, which the go command
// ignores), and requires startProblems to find nothing. Outside this package: no function starting a
// process or replacing it by another (startFunctions), no value of exec.Cmd made otherwise than by
// Command and CommandContext, no assignment to a SysProcAttr. Everywhere: no goroutine locked to its
// thread. It also requires the reading to
// have reached this package's files and calls of its constructors elsewhere, so that a walk that
// read nothing does not pass.
func TestNoDirectStart(t *testing.T) {
	root := moduleRoot(t)
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files, own, constructors int
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") || entry.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		exempt := filepath.Dir(path) == self
		if exempt {
			own++
		}
		for _, problem := range startProblems(fset, file, exempt) {
			t.Errorf("%s", problem)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && !exempt {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "childprocess" &&
					(sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
					constructors++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if own == 0 || constructors == 0 {
		t.Errorf("the reading of %d files found %d of this package and %d calls of its constructors elsewhere", files, own, constructors)
	}
	t.Logf("%d non-test files read, %d of this package, %d calls of Command and CommandContext elsewhere", files, own, constructors)
}
