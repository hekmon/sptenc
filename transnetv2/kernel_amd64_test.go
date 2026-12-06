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
	kernelFunctions = map[string]func(a, pb []float32, c [][]float32, k, j int){"AVX2": kernelAVX2, "AVX512": kernelAVX512}
	if cpu.X86.HasAVX2 {
		testedKernels = append(testedKernels, testedKernel{name: "kernelAVX2", fn: kernelAVX2, panels: 4, vectorPanels: 2})
	}
	if cpu.X86.HasAVX2 && cpu.X86.HasAVX512F {
		testedKernels = append(testedKernels, testedKernel{name: "kernelAVX512", fn: kernelAVX512, panels: 4, vectorPanels: 4})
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

// withoutAVX512Tests are the tests TestWithoutAVX512 runs with AVX512F masked: the committed
// SHA-256 at every thread count, Kernel naming the AVX2 kernel, and the AVX2 kernel against kernelGo,
// alone and as the dispatch.
var withoutAVX512Tests = []string{"TestProbabilitiesSHA256", "TestProbabilitiesSHA256AtEveryThreadCount", "TestKernelReported",
	"TestKernelEqualsGo", "TestKernelEqualsGoOnAnyPanelCount"}

// TestWithoutAVX512 runs withoutAVX512Tests with go test in a process of its own whose GODEBUG holds
// cpu.avx512f=off, which golang.org/x/sys/cpu reads when it initialises and which then reports no
// AVX512F, AVX2 left as it is: the init of kernel_amd64.go chooses kernelAVX2, which computes the
// products of the network, and each of the tests must pass, Kernel giving ("AVX2", "") and
// TestKernelEqualsGo testing kernelAVX2 and not kernelAVX512. It is the CPU of the test with AVX512F
// masked from the package, not a CPU lacking it. Skips on a CPU without AVX2 and AVX512F, where the
// tests of the package run the code it would choose already. The child is given the time this test
// has left (childTimeout). Needs the go command in the PATH. Skips in short mode: that run then
// leaves the AVX2 kernel unchecked on a CPU that has AVX-512, its bits, its results against kernelGo
// and Kernel's answer.
func TestWithoutAVX512(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests with AVX-512 masked are not run; run without -short")
	}
	if !cpu.X86.HasAVX2 || !cpu.X86.HasAVX512F {
		t.Skipf("this CPU has not both AVX2 and AVX512F (AVX2 %t, AVX512F %t): the tests of the package run what masking AVX512F would choose", cpu.X86.HasAVX2, cpu.X86.HasAVX512F)
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	deadline, hasDeadline := t.Deadline()
	args := []string{"test", "-count=1", childTimeout(deadline, hasDeadline, time.Now()), "-v", "-run", "^(" + strings.Join(withoutAVX512Tests, "|") + ")$", "."}
	cmd := exec.CommandContext(t.Context(), goCmd, args...)
	godebug := "cpu.avx512f=off"
	if previous := os.Getenv("GODEBUG"); previous != "" {
		godebug = previous + "," + godebug
	}
	cmd.Env = append(os.Environ(), "GODEBUG="+godebug)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("GODEBUG=%s go %s: %s\n%s", godebug, strings.Join(args, " "), err, output)
	}
	for _, name := range append(withoutAVX512Tests, "TestKernelEqualsGo/kernelAVX2") {
		if !strings.Contains(string(output), "--- PASS: "+name+" ") {
			t.Errorf("with AVX512F masked, %s did not pass", name)
		}
	}
	if strings.Contains(string(output), "kernelAVX512") {
		t.Error("with AVX512F masked, kernelAVX512 was tested")
	}
	if want := `Kernel() = ("AVX2", "")`; !strings.Contains(string(output), want) {
		t.Errorf("with AVX512F masked, TestKernelReported did not log %s", want)
	}
	if t.Failed() {
		t.Logf("GODEBUG=%s go %s:\n%s", godebug, strings.Join(args, " "), output)
	}
}
