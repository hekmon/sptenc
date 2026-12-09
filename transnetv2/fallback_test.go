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
	"runtime"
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

// pipelinePackage is the key of the tests of the pipeline in fallbackTests: the directory of their
// package, where go test runs them.
const pipelinePackage = "../pipeline"

// pipelinePrerequisites returns, for each test of the pipeline in fallbackTests, what it skips
// without on the platform goos, at its top level or in a subtest, as read in
// pipeline/scenes_transnetv2_test.go and pipeline/processes_unix_test.go: the cancel test looks up
// pgrep and ps but on windows, where it lists the processes through the standard library
// (pipeline/processes_windows_test.go), and both make their clip with ffmpeg (markersClip, and the
// subtests of the failures that run ffmpeg). The helpers of another package's tests can not be
// imported, so a change of how those tests skip is followed here by hand.
func pipelinePrerequisites(goos string) map[string][]string {
	cancel := []string{"pgrep", "ps", "ffmpeg"}
	if goos == "windows" {
		cancel = []string{"ffmpeg"}
	}
	return map[string][]string{
		"TestDetectScenesTransNetV2Failures": {"ffmpeg"},
		"TestDetectScenesTransNetV2Cancel":   cancel,
	}
}

// ffmpegMissing tells whether the tests of the pipeline, run on the platform goos in dir, the
// directory of their package (go test runs a package's tests there), find no ffmpeg. On windows
// they run .\ffmpeg.exe (ffmpeg.FFMPEGBinary, ffmpeg/platform_win.go), a file of dir whatever the
// PATH holds, which exec.LookPath takes only as a file and not a directory; elsewhere ffmpeg,
// looked up in the PATH.
func ffmpegMissing(goos, dir string) bool {
	if goos == "windows" {
		info, err := os.Stat(filepath.Join(dir, "ffmpeg.exe"))
		return err != nil || info.IsDir()
	}
	_, err := exec.LookPath("ffmpeg")
	return err != nil
}

// skipped tells whether the verbose output of go test holds a skip of the test name: its own
// "--- SKIP" line, or one of a subtest at any depth, which leaves its parent passing.
func skipped(output, name string) bool {
	return regexp.MustCompile(`--- SKIP: ` + regexp.QuoteMeta(name) + `(/\S+)? `).MatchString(output)
}

// skipAccepted tells whether TestFallback accepts a skip of a test of fallbackTests whose package is
// pkg (its key there) and whose prerequisites are those given, missing holding what is missing in
// this process: only for a test of the pipeline, and only when one of its own prerequisites is
// missing. Judged per test and not per package: on windows, where pgrep is always missing, a skip of
// any pipeline test would otherwise be accepted, ffmpeg present or not.
func skipAccepted(pkg string, prerequisites []string, missing map[string]bool) bool {
	if pkg != pipelinePackage {
		return false
	}
	for _, prerequisite := range prerequisites {
		if missing[prerequisite] {
			return true
		}
	}
	return false
}

// TestFallback runs fallbackTests with go test in the build tagged fallbackTag, in a process of its
// own (the probabilities of the fixture are computed once per process), and requires each of them
// to pass: the Go code alone gives the committed bits, and everything the network guarantees holds
// without the kernels. A test of the pipeline may skip, at its top level or in a subtest, only when
// one of its pipelinePrerequisites is missing in this process too (skipAccepted), ffmpeg looked up
// where those tests look it up (ffmpegMissing); any other skip fails it. The child is given the
// time this test has left (childTimeout). Needs the go command in the PATH. Skips in short mode:
// that run then leaves unchecked the bits of the Go code in a build without kernels, the windows, the
// memory, the failures and cancels of a detection here and in the pipeline, the weights, the leak check
// and Kernel reporting the Go code, all without the kernels.
func TestFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests of the build tagged transnetv2_nokernels are not run; run without -short")
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	_, pgrepErr := exec.LookPath("pgrep")
	_, psErr := exec.LookPath("ps")
	missing := map[string]bool{
		"pgrep": pgrepErr != nil, "ps": psErr != nil, "ffmpeg": ffmpegMissing(runtime.GOOS, pipelinePackage),
	}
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
			switch {
			case skipped(string(output), name):
				if prerequisites := pipelinePrerequisites(runtime.GOOS)[name]; !skipAccepted(pkg, prerequisites, missing) {
					t.Errorf("in the build tagged %s, %s skipped: only a test of the pipeline may skip, when this process misses one of its prerequisites too (its prerequisites %v, missing here %v)",
						fallbackTag, name, prerequisites, missing)
				}
			case !strings.Contains(string(output), "--- PASS: "+name+" "):
				t.Errorf("in the build tagged %s, %s did not pass", fallbackTag, name)
			}
		}
	}
	if t.Failed() {
		t.Logf("go %s:\n%s", strings.Join(args, " "), output)
	}
}

// TestFallbackAcceptsSkips: the skips TestFallback reads in the output of go test, a test's own and
// one of its subtests at any depth, and not those of another test whose name starts with its name;
// and the skips it accepts, on literal cases: the cancel test of the pipeline on linux missing pgrep
// alone, ps alone or ffmpeg alone accepted, missing nothing refused; on windows, where it needs
// neither pgrep nor ps, missing ffmpeg accepted, missing pgrep and ps refused; a test of this
// package refused with a prerequisite missing; a test of the pipeline with no prerequisite refused
// with everything missing.
func TestFallbackAcceptsSkips(t *testing.T) {
	output := "=== RUN   TestA\n--- SKIP: TestA (0.00s)\n" +
		"=== RUN   TestB\n=== RUN   TestB/case\n=== RUN   TestB/case/deeper\n" +
		"        --- SKIP: TestB/case/deeper (0.00s)\n    --- PASS: TestB/case (0.00s)\n--- PASS: TestB (0.00s)\n" +
		"=== RUN   TestCLonger\n--- SKIP: TestCLonger (0.00s)\n=== RUN   TestD\n--- PASS: TestD (0.00s)\n"
	for name, want := range map[string]bool{"TestA": true, "TestB": true, "TestC": false, "TestD": false, "TestB/case": true} {
		if got := skipped(output, name); got != want {
			t.Errorf("skipped(%q) = %v, want %v", name, got, want)
		}
	}
	cancel := pipelinePrerequisites("linux")["TestDetectScenesTransNetV2Cancel"]
	cancelWindows := pipelinePrerequisites("windows")["TestDetectScenesTransNetV2Cancel"]
	everything := map[string]bool{"pgrep": true, "ps": true, "ffmpeg": true}
	for _, c := range []struct {
		name          string
		pkg           string
		prerequisites []string
		missing       map[string]bool
		want          bool
	}{
		{"cancel, pgrep missing", pipelinePackage, cancel, map[string]bool{"pgrep": true}, true},
		{"cancel, ps missing", pipelinePackage, cancel, map[string]bool{"ps": true}, true},
		{"cancel, ffmpeg missing", pipelinePackage, cancel, map[string]bool{"ffmpeg": true}, true},
		{"cancel, nothing missing", pipelinePackage, cancel, map[string]bool{"pgrep": false, "ps": false, "ffmpeg": false}, false},
		{"cancel on windows, ffmpeg missing", pipelinePackage, cancelWindows, map[string]bool{"ffmpeg": true}, true},
		{"cancel on windows, pgrep and ps missing", pipelinePackage, cancelWindows, map[string]bool{"pgrep": true, "ps": true}, false},
		{"this package, its prerequisite missing", ".", []string{"ffmpeg"}, everything, false},
		{"pipeline, no prerequisite", pipelinePackage, nil, everything, false},
	} {
		if got := skipAccepted(c.pkg, c.prerequisites, c.missing); got != c.want {
			t.Errorf("%s: skipAccepted(%q, %q, %v) = %v, want %v", c.name, c.pkg, c.prerequisites, c.missing, got, c.want)
		}
	}
}

// TestFallbackFFmpegLookup: on windows, ffmpeg is missing for the tests of the pipeline when the
// directory given holds no file named ffmpeg.exe (a directory of that name being none), whatever
// the PATH holds; on another platform, when the PATH holds no ffmpeg, whatever that directory
// holds. Runs on any platform: the platform is a literal, the PATH this test's.
func TestFallbackFFmpegLookup(t *testing.T) {
	executable := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// ffmpeg for a PATH lookup on unix, ffmpeg.exe for one on windows, where this test may run too
	withFFmpegOnPath, emptyPath := t.TempDir(), t.TempDir()
	executable(withFFmpegOnPath, "ffmpeg")
	executable(withFFmpegOnPath, "ffmpeg.exe")
	withFFmpeg, without, withDirectory := t.TempDir(), t.TempDir(), t.TempDir()
	executable(withFFmpeg, "ffmpeg.exe")
	if err := os.Mkdir(filepath.Join(withDirectory, "ffmpeg.exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		goos, dir, path string
		want            bool
	}{
		{"windows", withFFmpeg, emptyPath, false},
		{"windows", withFFmpeg, withFFmpegOnPath, false},
		{"windows", without, withFFmpegOnPath, true},
		{"windows", without, emptyPath, true},
		{"windows", withDirectory, withFFmpegOnPath, true},
		{"linux", without, withFFmpegOnPath, false},
		{"linux", withFFmpeg, emptyPath, true},
		{"darwin", without, withFFmpegOnPath, false},
		{"darwin", withFFmpeg, emptyPath, true},
	} {
		t.Setenv("PATH", c.path)
		if got := ffmpegMissing(c.goos, c.dir); got != c.want {
			t.Errorf("ffmpegMissing(%q, %q) with the PATH %q = %v, want %v", c.goos, c.dir, c.path, got, c.want)
		}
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
// kernel_pages_test.go, the test placing slices against pages without access, and by
// kernel_pages_windows_test.go, which turns the address VirtualAlloc gives into those pages, and by
// no other file; and for every target of TestFallbackBuilds, with the kernels and without, the
// package depends on the standard library alone, but for golang.org/x/sys/cpu on amd64: no other
// package of this module, its helper transnetv2/cores included, which a program running the network
// imports apart (the library takes its number of threads as a parameter and probes nothing of the
// system but the CPU's vector features). Needs the go command in the PATH.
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
			case path == "unsafe" && name != "kernel_pages_test.go" && name != "kernel_pages_windows_test.go":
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
