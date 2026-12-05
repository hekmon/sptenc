//go:build !transnetv2_nokernels

package transnetv2

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/cpu"
)

func init() {
	if cpu.X86.HasAVX2 {
		testedKernels = append(testedKernels, testedKernel{name: "kernelAVX2", fn: kernelAVX2, panels: 4, vectorPanels: 2})
	}
}

// withoutAVX2Tests are the tests TestWithoutAVX2 runs with AVX2 masked: the committed SHA-256 at
// every thread count, and Kernel saying that this CPU has no AVX2.
var withoutAVX2Tests = []string{"TestProbabilitiesSHA256", "TestProbabilitiesSHA256AtEveryThreadCount", "TestKernelReported"}

// TestWithoutAVX2 runs withoutAVX2Tests with go test in a process of its own whose GODEBUG holds
// cpu.avx2=off, which golang.org/x/sys/cpu reads when it initialises and which then reports no AVX2:
// the init of kernel_amd64.go leaves kernelAsm nil, the Go code computes every product, and each of
// the tests must pass, Kernel giving ("", "this CPU has no AVX2"). It is the CPU of the test with
// AVX2 masked from the package, not a CPU lacking it: the instructions the Go code runs are the
// same, which is what the bits depend on. The child is given the time this test has left
// (childTimeout). Needs the go command in the PATH. Skips in short mode: that run then leaves the
// Go code on amd64 unchecked with AVX2 masked, its bits and Kernel's answer for a CPU without AVX2.
func TestWithoutAVX2(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests with AVX2 masked are not run; run without -short")
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	deadline, hasDeadline := t.Deadline()
	args := []string{"test", "-count=1", childTimeout(deadline, hasDeadline, time.Now()), "-v", "-run", "^(" + strings.Join(withoutAVX2Tests, "|") + ")$", "."}
	cmd := exec.CommandContext(t.Context(), goCmd, args...)
	godebug := "cpu.avx2=off"
	if previous := os.Getenv("GODEBUG"); previous != "" {
		godebug = previous + "," + godebug
	}
	cmd.Env = append(os.Environ(), "GODEBUG="+godebug)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("GODEBUG=%s go %s: %s\n%s", godebug, strings.Join(args, " "), err, output)
	}
	for _, name := range withoutAVX2Tests {
		if !strings.Contains(string(output), "--- PASS: "+name+" ") {
			t.Errorf("with AVX2 masked, %s did not pass", name)
		}
	}
	if want := `Kernel() = ("", "this CPU has no AVX2")`; !strings.Contains(string(output), want) {
		t.Errorf("with AVX2 masked, TestKernelReported did not log %s", want)
	}
	if t.Failed() {
		t.Logf("GODEBUG=%s go %s:\n%s", godebug, strings.Join(args, " "), output)
	}
}
