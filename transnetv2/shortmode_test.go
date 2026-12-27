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
// runs on alone until its own limit (forced with GOFLAGS='-a -race -p=1' and a parent given 40 s).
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
	"TestWithoutAVX": {
		"transnetv2/kernel_amd64_test.go",
		"short mode: the tests with AVX, AVX2 and AVX512F masked are not run; run without -short",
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

// goTestRunners are the tests of the package that run tests with go test in a process of their own:
// TestGoTestChildrenTimeout requires to find each of them, so that a reading that no longer
// recognises their calls fails instead of finding nothing to check.
var goTestRunners = []string{"TestFallback", "TestWithoutAVX", "TestWithoutAVX512", "TestProbabilitiesSHA256WithoutFusion"}

// TestGoTestChildrenTimeout reads the test files of the package, whatever their build constraints,
// and requires every start of the go command with test as its first argument to pass the -timeout
// of childTimeout(deadline, hasDeadline, time.Now()), deadline and hasDeadline from the Deadline of
// the *testing.T of the function starting it, and no -timeout of its own: a child given none keeps
// go test's default of 10 minutes whatever the user gave the parent, and a literal one whatever the
// parent has left. go test -c builds the tests and runs none: it is left out. The go command is
// started by exec.Command or exec.CommandContext with the literal "go" or a variable assigned from
// exec.LookPath("go"), or through a function forwarding its variadic parameter to it (goCommand),
// its callers then read in its place. The arguments are read inline, from a variable defined once
// as a literal list, or from one defined once as an append to a literal list, whose appended tail
// is not read; each one read must be a string literal, a concatenation starting with one, or the
// call of childTimeout. A start whose arguments are given otherwise is refused, not passed over.
// Each of goTestRunners must be found starting go test.
func TestGoTestChildrenTimeout(t *testing.T) {
	names, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var funcs []*ast.FuncDecl
	for _, name := range names {
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs = append(funcs, fn)
			}
		}
	}
	// The functions forwarding their variadic parameter to the go command, with its index.
	forwarders := make(map[string]int)
	for _, fn := range funcs {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if args, ok := goCommandArgs(fn, call); ok && call.Ellipsis.IsValid() && len(args) == 1 {
				if index, ok := variadicParam(fn, args[0]); ok {
					forwarders[fn.Name.Name] = index
				}
			}
			return true
		})
	}
	found := make(map[string]bool)
	for _, fn := range funcs {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			args, ok := goCommandArgs(fn, call)
			if ok && call.Ellipsis.IsValid() && len(args) == 1 {
				if _, forwarded := variadicParam(fn, args[0]); forwarded {
					return true // read at the calls of fn
				}
			}
			if !ok {
				id, isIdent := call.Fun.(*ast.Ident)
				if !isIdent {
					return true
				}
				index, isForwarder := forwarders[id.Name]
				if !isForwarder || len(call.Args) < index {
					return true
				}
				args = call.Args[index:]
			}
			elements, problem := readArgs(fn, args, call.Ellipsis.IsValid())
			if problem == "" {
				var isTest bool
				if isTest, problem = checkGoTestArgs(fn, elements); isTest && problem == "" {
					found[fn.Name.Name] = true
				}
			}
			if problem != "" {
				t.Errorf("%s: %s: %s", fset.Position(call.Pos()), fn.Name.Name, problem)
			}
			return true
		})
	}
	for _, name := range goTestRunners {
		if !found[name] {
			t.Errorf("%s not found starting go test with the -timeout of childTimeout", name)
		}
	}
}

// goCommandArgs returns the arguments given to the go command when call starts it, in fn: the
// arguments of exec.Command or exec.CommandContext after the program, the program being the literal
// "go" or a variable of fn assigned from exec.LookPath("go").
func goCommandArgs(fn *ast.FuncDecl, call *ast.CallExpr) ([]ast.Expr, bool) {
	program := -1
	switch {
	case isSelector(call.Fun, "exec", "Command"):
		program = 0
	case isSelector(call.Fun, "exec", "CommandContext"):
		program = 1
	}
	if program < 0 || len(call.Args) <= program {
		return nil, false
	}
	switch p := call.Args[program].(type) {
	case *ast.BasicLit:
		if value, err := strconv.Unquote(p.Value); err == nil && p.Kind == token.STRING && value == "go" {
			return call.Args[program+1:], true
		}
	case *ast.Ident:
		for _, assign := range assignments(fn, p.Name) {
			if len(assign.Rhs) != 1 {
				continue
			}
			lookup, ok := assign.Rhs[0].(*ast.CallExpr)
			if ok && isSelector(lookup.Fun, "exec", "LookPath") && len(lookup.Args) == 1 && isString(lookup.Args[0], "go") {
				return call.Args[program+1:], true
			}
		}
	}
	return nil, false
}

// variadicParam tells whether expr is the variadic parameter of fn, and its index.
func variadicParam(fn *ast.FuncDecl, expr ast.Expr) (int, bool) {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return 0, false
	}
	index := 0
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			if _, variadic := field.Type.(*ast.Ellipsis); variadic && name.Name == id.Name {
				return index, true
			}
			index++
		}
	}
	return 0, false
}

// assignments returns the assignments of fn whose left side names name.
func assignments(fn *ast.FuncDecl, name string) []*ast.AssignStmt {
	var found []*ast.AssignStmt
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if assign, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range assign.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
					found = append(found, assign)
				}
			}
		}
		return true
	})
	return found
}

// readArgs returns the arguments args gives the go command, in fn: args themselves, or with an
// ellipsis the elements of the literal list its variable is defined with, once (the head of an
// append to a literal list), or what can not be read.
func readArgs(fn *ast.FuncDecl, args []ast.Expr, ellipsis bool) ([]ast.Expr, string) {
	if !ellipsis {
		return args, ""
	}
	id, ok := args[len(args)-1].(*ast.Ident)
	if !ok || len(args) != 1 {
		return nil, "arguments given with an ellipsis on something else than a variable"
	}
	found := assignments(fn, id.Name)
	if len(found) != 1 || found[0].Tok != token.DEFINE || len(found[0].Lhs) != 1 || len(found[0].Rhs) != 1 {
		return nil, "the arguments in " + id.Name + ", not defined once by a single assignment"
	}
	value := found[0].Rhs[0]
	if call, ok := value.(*ast.CallExpr); ok {
		if fun, ok := call.Fun.(*ast.Ident); ok && fun.Name == "append" && len(call.Args) > 0 {
			value = call.Args[0]
		}
	}
	list, ok := value.(*ast.CompositeLit)
	if !ok {
		return nil, "the arguments in " + id.Name + ", defined neither as a literal list nor as an append to one"
	}
	return list.Elts, ""
}

// checkGoTestArgs tells whether elements, the arguments of the go command in fn, run go test, and
// what is wrong with them when they do.
func checkGoTestArgs(fn *ast.FuncDecl, elements []ast.Expr) (bool, string) {
	if len(elements) == 0 {
		return false, "no argument read"
	}
	first, ok := elements[0].(*ast.BasicLit)
	if !ok || first.Kind != token.STRING {
		return false, "its first argument is not a string literal"
	}
	if !isString(first, "test") {
		return false, ""
	}
	for _, element := range elements {
		if isString(element, "-c") {
			return false, "" // go test -c builds the tests and runs none
		}
	}
	timeouts := 0
	for _, element := range elements[1:] {
		if call, ok := element.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "childTimeout" {
				return true, "an argument is a call, not of childTimeout"
			}
			if problem := ownDeadline(fn, call); problem != "" {
				return true, problem
			}
			timeouts++
			continue
		}
		leftmost := element
		for {
			binary, ok := leftmost.(*ast.BinaryExpr)
			if !ok || binary.Op != token.ADD {
				break
			}
			leftmost = binary.X
		}
		lit, ok := leftmost.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true, "an argument is neither a string literal, nor a concatenation starting with one, nor the call of childTimeout"
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true, err.Error()
		}
		for _, flag := range []string{"-timeout", "--timeout", "-test.timeout", "--test.timeout"} {
			if strings.HasPrefix(value, flag) {
				return true, "a -timeout of its own: " + lit.Value
			}
		}
	}
	if timeouts != 1 {
		return true, "go test given the -timeout of childTimeout " + strconv.Itoa(timeouts) + " times, not once"
	}
	return true, ""
}

// ownDeadline tells what is wrong with call, a call of childTimeout in fn, when it is not
// childTimeout(deadline, hasDeadline, time.Now()), deadline and hasDeadline defined together from
// the Deadline of the *testing.T parameter of fn.
func ownDeadline(fn *ast.FuncDecl, call *ast.CallExpr) string {
	const want = "childTimeout not given the deadline of its own test and time.Now()"
	if len(call.Args) != 3 {
		return want
	}
	now, ok := call.Args[2].(*ast.CallExpr)
	if !ok || len(now.Args) != 0 || !isSelector(now.Fun, "time", "Now") {
		return want
	}
	deadline, ok1 := call.Args[0].(*ast.Ident)
	hasDeadline, ok2 := call.Args[1].(*ast.Ident)
	params := fn.Type.Params.List
	if !ok1 || !ok2 || len(params) != 1 || len(params[0].Names) != 1 {
		return want
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok || !isSelector(star.X, "testing", "T") {
		return want
	}
	found := assignments(fn, deadline.Name)
	if len(found) != 1 || len(assignments(fn, hasDeadline.Name)) != 1 {
		return want
	}
	assign := found[0]
	if assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
		return want
	}
	lhs0, ok1 := assign.Lhs[0].(*ast.Ident)
	lhs1, ok2 := assign.Lhs[1].(*ast.Ident)
	rhs, ok3 := assign.Rhs[0].(*ast.CallExpr)
	if !ok1 || !ok2 || !ok3 || lhs0.Name != deadline.Name || lhs1.Name != hasDeadline.Name ||
		len(rhs.Args) != 0 || !isSelector(rhs.Fun, params[0].Names[0].Name, "Deadline") {
		return want
	}
	return ""
}

// isString tells whether expr is the string literal of value.
func isString(expr ast.Expr, value string) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	unquoted, err := strconv.Unquote(lit.Value)
	return err == nil && unquoted == value
}
