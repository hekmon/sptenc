//go:build !transnetv2_nokernels

package transnetv2

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fallbackTag is the build tag that compiles no kernel in: every architecture then runs kernelGo.
const fallbackTag = "transnetv2_nokernels"

// fallbackTests are the tests TestFallback runs in the build tagged fallbackTag, by package (the
// directory relative to this one): the bits of the network (the committed SHA-256 at every thread
// count, without fusion, parity with torch, the same bits whatever the threads, the products
// rounded before they are added), the windows, the memory they hold, the failures and the cancel
// of a detection, here and in the pipeline, the weights, the network leaving nothing behind, and
// Kernel reporting the Go code.
var fallbackTests = map[string][]string{
	".": {
		"TestProbabilitiesSHA256", "TestProbabilitiesSHA256AtEveryThreadCount", "TestProbabilitiesSHA256WithoutFusion",
		"TestParityWithTorch", "TestSameBitsWhateverTheThreads", "TestNoArchitectureMath",
		"TestWindowing", "TestNewProbabilities", "TestBoundedMemory", "TestDetectFailures", "TestDetectCancel",
		"TestWeightsEmbedded", "TestWeightsLoading", "TestNetworkLeavesNothing", "TestKernelReported",
	},
	"../pipeline": {"TestDetectScenesTransNetV2Failures", "TestDetectScenesTransNetV2Cancel"},
}

// TestFallback runs fallbackTests with go test in the build tagged fallbackTag, in a process of its
// own (the probabilities of the fixture are computed once per process), and requires each of them
// to pass: the Go code alone gives the committed bits, and everything the network guarantees holds
// without the kernels. The tests of the pipeline need ffmpeg and may skip only when this process
// finds none either. The child is given the time this test has left (childTimeout). Needs the go
// command in the PATH. Skips in short mode: that run then leaves unchecked the bits of the Go code
// in a build without kernels, the windows, the memory, the failures and cancels of a detection
// here and in the pipeline, the weights, the leak check and Kernel reporting the Go code, all
// without the kernels.
func TestFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests of the build tagged transnetv2_nokernels are not run; run without -short")
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	_, ffmpegErr := exec.LookPath("ffmpeg")
	var names, packages []string
	for pkg, tests := range fallbackTests {
		packages = append(packages, pkg)
		names = append(names, tests...)
	}
	deadline, hasDeadline := t.Deadline()
	args := append([]string{"test", "-count=1", childTimeout(deadline, hasDeadline, time.Now()), "-v", "-tags=" + fallbackTag, "-run", "^(" + strings.Join(names, "|") + ")$"}, packages...)
	output, err := exec.CommandContext(t.Context(), goCmd, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %s\n%s", strings.Join(args, " "), err, output)
	}
	for pkg, tests := range fallbackTests {
		for _, name := range tests {
			passed := strings.Contains(string(output), "--- PASS: "+name+" ")
			skipped := strings.Contains(string(output), "--- SKIP: "+name+" ")
			if !passed && !(skipped && pkg != "." && ffmpegErr != nil) {
				t.Errorf("in the build tagged %s, %s did not pass", fallbackTag, name)
			}
		}
	}
	if t.Failed() {
		t.Logf("go %s:\n%s", strings.Join(args, " "), output)
	}
}

// buildTargets are the targets of build.sh, and an architecture without a kernel.
var buildTargets = [][2]string{
	{"windows", "amd64"}, {"windows", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"},
	{"linux", "riscv64"},
}

// goCommand runs the go command with args, cgo off and the target given, and returns its output,
// failing the test with it when the command fails.
func goCommand(t *testing.T, goos, goarch string, args ...string) string {
	t.Helper()
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	cmd := exec.CommandContext(t.Context(), goCmd, args...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("GOOS=%s GOARCH=%s CGO_ENABLED=0 go %s: %s\n%s", goos, goarch, strings.Join(args, " "), err, output)
	}
	return string(output)
}

// TestFallbackBuilds: the package builds without cgo for the targets of build.sh and for
// linux/riscv64, which has no kernel, with the kernels and in the build tagged fallbackTag, and go
// vet, its check of the assembly declarations included, is clean for every target of an
// architecture with kernels, in both builds. Needs the go command in the PATH.
func TestFallbackBuilds(t *testing.T) {
	kernelArchs := make(map[string]bool)
	files, err := filepath.Glob("*_*.s")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		kernelArchs[strings.TrimSuffix(file[strings.LastIndex(file, "_")+1:], ".s")] = true
	}
	for _, tags := range []string{"", fallbackTag} {
		for _, target := range buildTargets {
			goCommand(t, target[0], target[1], "build", "-tags="+tags, ".")
			if kernelArchs[target[1]] {
				goCommand(t, target[0], target[1], "vet", "-tags="+tags, ".")
			}
		}
	}
	if len(kernelArchs) == 0 {
		t.Error("no assembly file found: nothing was vetted")
	}
}

// TestStandardLibraryOnly: no file of the package imports "C"; "unsafe" is imported by
// kernel_pages_test.go alone, the test placing slices against pages without access; and for every
// target of TestFallbackBuilds, with the kernels and without, the package depends on the standard
// library alone, but for golang.org/x/sys/cpu on amd64: no other package of this module, its helper
// transnetv2/cores included, which a program running the network imports apart (the library takes
// its number of threads as a parameter and probes nothing of the system but the CPU's vector
// features). Needs the go command in the PATH.
func TestStandardLibraryOnly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case path == "C":
				t.Errorf("%s: imports \"C\"", fset.Position(spec.Pos()))
			case path == "unsafe" && name != "kernel_pages_test.go":
				t.Errorf("%s: imports \"unsafe\"", fset.Position(spec.Pos()))
			}
		}
	}
	self := reflect.TypeFor[packed]().PkgPath()
	module := strings.TrimSuffix(self, "/transnetv2")
	line := regexp.MustCompile(`^(\S+) (true|false)$`)
	for _, tags := range []string{"", fallbackTag} {
		for _, target := range buildTargets {
			output := goCommand(t, target[0], target[1], "list", "-deps", "-tags="+tags, "-f", "{{.ImportPath}} {{.Standard}}", ".")
			for dep := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
				m := line.FindStringSubmatch(dep)
				switch {
				case m == nil:
					t.Errorf("%s/%s, -tags=%q: unexpected line of go list: %q", target[0], target[1], tags, dep)
				case m[2] == "true", m[1] == self:
				case m[1] == module || strings.HasPrefix(m[1], module+"/"):
					t.Errorf("%s/%s, -tags=%q: depends on %s, another package of this module", target[0], target[1], tags, m[1])
				case m[1] == "golang.org/x/sys/cpu" && target[1] == "amd64":
				default:
					t.Errorf("%s/%s, -tags=%q: depends on %s, neither the standard library nor this module", target[0], target[1], tags, m[1])
				}
			}
		}
	}
}
