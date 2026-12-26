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
	kernelFunctions = map[string]func(a, pb []float32, c [][]float32, k, j int){"AVX": kernelAVX, "AVX512": kernelAVX512}
	if cpu.X86.HasAVX {
		testedKernels = append(testedKernels, testedKernel{name: "kernelAVX", fn: kernelAVX, panels: 4, vectorPanels: 2})
	}
	if cpu.X86.HasAVX512F {
		testedKernels = append(testedKernels, testedKernel{name: "kernelAVX512", fn: kernelAVX512, panels: 4, vectorPanels: 4})
	}
}

// withoutAVXTests are the tests TestWithoutAVX runs with AVX, AVX2 and AVX512F masked: the
// committed SHA-256 at every thread count, and Kernel saying that this CPU has no AVX.
var withoutAVXTests = []string{"TestProbabilitiesSHA256", "TestProbabilitiesSHA256AtEveryThreadCount", "TestKernelReported"}

// TestWithoutAVX runs withoutAVXTests with go test in a process of its own whose GODEBUG holds
// cpu.avx=off, cpu.avx2=off and cpu.avx512f=off, which golang.org/x/sys/cpu reads when it
// initialises and which then reports none of the three: the init of kernel_amd64.go leaves
// kernelAsm nil, the Go code computes every product, and each of the tests must pass, Kernel giving
// ("", "this CPU has no AVX"). AVX and AVX512F together, since the kernels are chosen on AVX512F
// and on AVX: masking one of them leaves the other kernel chosen (cpu.avx=off alone leaves AVX512F
// reported, golang.org/x/sys/cpu masking each feature on its own), and this test is the one run of
// the Go code on amd64. AVX2 is masked with them though the init does not read it, so that the
// features the package is shown are those of a CPU without AVX, which has no AVX2 either: left
// reported, the masked CPU would have AVX2 without AVX, which no CPU has. It is the CPU of the test
// with the features masked from the package, not a CPU lacking them: the instructions the Go code
// runs are the same, which is what the bits depend on, and the real run of the Go code is the build
// without kernels (TestFallback). The child is given the time this test has left (childTimeout).
// Needs the go command in the PATH. Skips in short mode: that run then leaves the Go code on amd64
// unchecked with the vector features masked, its bits and Kernel's answer for a CPU without AVX.
func TestWithoutAVX(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests with AVX, AVX2 and AVX512F masked are not run; run without -short")
	}
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the go command is not in the PATH: %s", err)
	}
	deadline, hasDeadline := t.Deadline()
	args := []string{"test", "-count=1", childTimeout(deadline, hasDeadline, time.Now()), "-v", "-run", "^(" + strings.Join(withoutAVXTests, "|") + ")$", "."}
	cmd := exec.CommandContext(t.Context(), goCmd, args...)
	godebug := "cpu.avx=off,cpu.avx2=off,cpu.avx512f=off"
	if previous := os.Getenv("GODEBUG"); previous != "" {
		godebug = previous + "," + godebug
	}
	cmd.Env = append(os.Environ(), "GODEBUG="+godebug)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("GODEBUG=%s go %s: %s\n%s", godebug, strings.Join(args, " "), err, output)
	}
	for _, name := range withoutAVXTests {
		if !strings.Contains(string(output), "--- PASS: "+name+" ") {
			t.Errorf("with AVX, AVX2 and AVX512F masked, %s did not pass", name)
		}
	}
	if want := `Kernel() = ("", "this CPU has no AVX")`; !strings.Contains(string(output), want) {
		t.Errorf("with AVX, AVX2 and AVX512F masked, TestKernelReported did not log %s", want)
	}
	if t.Failed() {
		t.Logf("GODEBUG=%s go %s:\n%s", godebug, strings.Join(args, " "), output)
	}
}

// withoutAVX512Tests are the tests TestWithoutAVX512 runs with AVX512F masked: the committed
// SHA-256 at every thread count, Kernel naming the AVX kernel, and the AVX kernel against kernelGo,
// alone and as the dispatch.
var withoutAVX512Tests = []string{"TestProbabilitiesSHA256", "TestProbabilitiesSHA256AtEveryThreadCount", "TestKernelReported",
	"TestKernelEqualsGo", "TestKernelEqualsGoOnAnyPanelCount"}

// TestWithoutAVX512 runs withoutAVX512Tests with go test in a process of its own whose GODEBUG holds
// cpu.avx512f=off, which golang.org/x/sys/cpu reads when it initialises and which then reports no
// AVX512F, AVX and AVX2 left as they are: the init of kernel_amd64.go chooses kernelAVX, which
// computes the products of the network, and each of the tests must pass, Kernel giving ("AVX", "")
// and TestKernelEqualsGo testing kernelAVX and not kernelAVX512. It is the CPU of the test with
// AVX512F masked from the package, not a CPU lacking it. Skips on a CPU without AVX512F, where the
// tests of the package run the code it would choose already. The child is given the time
// this test has left (childTimeout). Needs the go command in the PATH. Skips in short mode: that run
// then leaves the AVX kernel unchecked on a CPU that has AVX-512, its bits, its results against
// kernelGo and Kernel's answer.
func TestWithoutAVX512(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: the tests with AVX-512 masked are not run; run without -short")
	}
	if !cpu.X86.HasAVX512F {
		t.Skip("this CPU has no AVX512F: the tests of the package run what masking AVX512F would choose")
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
	for _, name := range append(withoutAVX512Tests, "TestKernelEqualsGo/kernelAVX") {
		if !strings.Contains(string(output), "--- PASS: "+name+" ") {
			t.Errorf("with AVX512F masked, %s did not pass", name)
		}
	}
	if strings.Contains(string(output), "kernelAVX512") {
		t.Error("with AVX512F masked, kernelAVX512 was tested")
	}
	if want := `Kernel() = ("AVX", "")`; !strings.Contains(string(output), want) {
		t.Errorf("with AVX512F masked, TestKernelReported did not log %s", want)
	}
	if t.Failed() {
		t.Logf("GODEBUG=%s go %s:\n%s", godebug, strings.Join(args, " "), output)
	}
}
