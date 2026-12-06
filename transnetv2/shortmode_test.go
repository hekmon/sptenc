package transnetv2

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// childTimeout is the -timeout argument given to a go test that a test starts to run tests, the
// test's deadline being deadline (hasDeadline false: it has none, as t.Deadline reports) and the
// time now: the time left before the deadline less 10 seconds, in whole seconds (truncated), not
// below 1 second, and no limit when the test has none. So the -timeout a user gives go test limits
// the tests run by those children too, where a child given none would keep go test's default of
// 10 minutes whatever the user asked: a slow machine could not run them at any flag. The 10
// seconds leave the parent the time to report the child's output when the child's tests run out of
// time. go test's -timeout limits the run of the child's test binaries, not its build: a child
// whose build takes longer than those 10 seconds can still be running at the parent's deadline,
// where the parent's own limit stops the parent, its panic naming the parent alone, and the child
// runs on alone until its own limit.
func childTimeout(deadline time.Time, hasDeadline bool, now time.Time) string {
	if !hasDeadline {
		return "-timeout=0"
	}
	seconds := int64(deadline.Sub(now)/time.Second) - 10
	if seconds < 1 {
		seconds = 1
	}
	return "-timeout=" + strconv.FormatInt(seconds, 10) + "s"
}

// TestChildTimeout: childTimeout on literal values, a deadline 25 minutes away, 25 minutes and
// 0.9 second away (the second truncated), 5 seconds away (raised to 1 second), and none.
func TestChildTimeout(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		deadline    time.Time
		hasDeadline bool
		want        string
	}{
		{now.Add(25 * time.Minute), true, "-timeout=1490s"},
		{now.Add(25*time.Minute + 900*time.Millisecond), true, "-timeout=1490s"},
		{now.Add(5 * time.Second), true, "-timeout=1s"},
		{time.Time{}, false, "-timeout=0"},
	} {
		if got := childTimeout(c.deadline, c.hasDeadline, now); got != c.want {
			t.Errorf("childTimeout(%v, %v, %v) = %q, want %q", c.deadline, c.hasDeadline, now, got, c.want)
		}
	}
}

// shortModeSkips are the tests that skip in short mode, by the path of their file from the module
// root, with the message they skip with: the three reruns of the package's tests in a process of
// their own. A skip anywhere else would silently take its test out of every short run.
var shortModeSkips = map[string]struct{ file, message string }{
	"TestFallback": {
		"transnetv2/fallback_test.go",
		"short mode: the tests of the build tagged transnetv2_nokernels are not run; run without -short",
	},
	"TestWithoutAVX2": {
		"transnetv2/kernel_amd64_test.go",
		"short mode: the tests with AVX2 masked are not run; run without -short",
	},
	"TestWithoutAVX512": {
		"transnetv2/kernel_amd64_test.go",
		"short mode: the tests with AVX-512 masked are not run; run without -short",
	},
}

// TestShortModeOnlyInTheReruns reads every .go file of the directories of the module's packages
// (go list ./... from the module root), whatever its build constraints, but for the names starting
// with "." or "_", which the go tool leaves out, and requires: the package testing imported under
// its own name only; its function Short named exactly once per test of shortModeSkips (three times),
// each time as the whole condition of an if statement without init nor else that is the first
// statement of the body of one of shortModeSkips, in its file, whose block is the one call of Skip
// on the function's *testing.T parameter with the message of shortModeSkips as a string literal;
// and the name of the flag of short mode in no string literal (a test could set it or read it). It
// reads the syntax: GOFLAGS holding the flag, or a test skipping on another signal, is outside it.
// Needs the go command in the PATH.
func TestShortModeOnlyInTheReruns(t *testing.T) {
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	output, err := exec.CommandContext(t.Context(), goCmd, "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Fatalf("go list -m: %s", err)
	}
	root := strings.TrimSpace(string(output))
	cmd := exec.CommandContext(t.Context(), goCmd, "list", "-f", "{{.Dir}}", "./...")
	cmd.Dir = root
	output, err = cmd.Output()
	if err != nil {
		t.Fatalf("go list ./... in %s: %s", root, err)
	}
	// The flag's name, built so that this file holds it in no string literal.
	flagName := strings.Join([]string{"test", "short"}, ".")
	const short = "Short"
	fset := token.NewFileSet()
	var occurrences []*ast.SelectorExpr // every testing.Short of the files
	allowed := make(map[*ast.SelectorExpr]string)
	found := make(map[string]int)
	nbFiles := 0
	for dir := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			path := filepath.Join(dir, name)
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			nbFiles++
			for _, spec := range file.Imports {
				if spec.Path.Value == strconv.Quote("testing") && spec.Name != nil {
					t.Errorf("%s: imports testing with a name (%s): the import must be unnamed", fset.Position(spec.Pos()), spec.Name.Name)
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if n.Kind == token.STRING {
						value, err := strconv.Unquote(n.Value)
						if err != nil {
							t.Errorf("%s: %s", fset.Position(n.Pos()), err)
						} else if strings.Contains(value, flagName) {
							t.Errorf("%s: a string literal holds %s", fset.Position(n.Pos()), flagName)
						}
					}
				case *ast.SelectorExpr:
					if x, ok := n.X.(*ast.Ident); ok && x.Name == "testing" && n.Sel.Name == short {
						occurrences = append(occurrences, n)
					}
				}
				return true
			})
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil {
					continue
				}
				skip, ok := shortModeSkips[fn.Name.Name]
				if !ok || rel != skip.file {
					continue
				}
				found[fn.Name.Name]++
				if sel, problem := shortModeIf(fn, skip.message, short); problem != "" {
					t.Errorf("%s: %s: %s", fset.Position(fn.Pos()), fn.Name.Name, problem)
				} else {
					allowed[sel] = fn.Name.Name
				}
			}
		}
	}
	if nbFiles == 0 {
		t.Fatalf("no .go file found under %s", root)
	}
	for name, skip := range shortModeSkips {
		if found[name] != 1 {
			t.Errorf("%s is declared %d times in %s, not once", name, found[name], skip.file)
		}
	}
	for _, sel := range occurrences {
		if _, ok := allowed[sel]; !ok {
			t.Errorf("%s: testing.%s outside the first statement of %s", fset.Position(sel.Pos()), short, strings.Join(slices.Sorted(maps.Keys(shortModeSkips)), ", "))
		}
	}
	if len(occurrences) != len(shortModeSkips) {
		t.Errorf("testing.%s is named %d times, not %d", short, len(occurrences), len(shortModeSkips))
	}
}

// shortModeIf returns the selector testing.<short> of the if statement that must be the first
// statement of fn, skipping with message, or what is wrong with it.
func shortModeIf(fn *ast.FuncDecl, message, short string) (*ast.SelectorExpr, string) {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) != 1 {
		return nil, "not a function of one *testing.T parameter"
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok || !isSelector(star.X, "testing", "T") {
		return nil, "not a function of one *testing.T parameter"
	}
	param := params[0].Names[0].Name
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return nil, "no statement in its body"
	}
	stmt, ok := fn.Body.List[0].(*ast.IfStmt)
	if !ok || stmt.Init != nil || stmt.Else != nil {
		return nil, "its first statement is not an if statement without init nor else"
	}
	call, ok := stmt.Cond.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 || !isSelector(call.Fun, "testing", short) {
		return nil, "the condition of its first statement is not the call testing." + short + "()"
	}
	if len(stmt.Body.List) != 1 {
		return nil, "the block of its first statement does not hold one statement"
	}
	skip, ok := stmt.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return nil, "the block of its first statement is not a call of " + param + ".Skip"
	}
	skipCall, ok := skip.X.(*ast.CallExpr)
	if !ok || !isSelector(skipCall.Fun, param, "Skip") || len(skipCall.Args) != 1 || skipCall.Ellipsis.IsValid() {
		return nil, "the block of its first statement is not a call of " + param + ".Skip with one argument"
	}
	lit, ok := skipCall.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil, "the argument of " + param + ".Skip is not a string literal"
	}
	if value, err := strconv.Unquote(lit.Value); err != nil || value != message {
		return nil, "it skips with " + lit.Value + ", not " + strconv.Quote(message)
	}
	return call.Fun.(*ast.SelectorExpr), ""
}

// isSelector tells whether expr is the selector x.sel, x an identifier.
func isSelector(expr ast.Expr, x, sel string) bool {
	s, ok := expr.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != sel {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == x
}
