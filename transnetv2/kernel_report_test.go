package transnetv2

import (
	"reflect"
	"regexp"
	"runtime"
	"testing"

	"golang.org/x/sys/cpu"
)

// TestKernelReported: Kernel reads the dispatch. It gives a name, uppercase letters and digits,
// and no reason when kernelAsm holds a kernel; no name and the reason that this CPU lacks the
// kernel's instructions when kernelAsm is nil and the build holds a kernel for the architecture
// (kernelName set); no name and the reason shared by every build without a kernel otherwise. On
// arm64, the build with the kernels holds the NEON kernel; on amd64 it holds the AVX-512 and the
// AVX kernels: the AVX-512 one runs when cpu.X86 says this CPU has AVX2 and AVX512F, the AVX one
// when it has AVX without both of those, and the AVX kernel is reported missing otherwise; the build
// tagged transnetv2_nokernels runs the Go code (TestFallback runs this test there).
//
// Where kernelFunctions holds the function of the name Kernel gives, kernelAsm must be that
// function: a name alone could be set beside another kernel.
func TestKernelReported(t *testing.T) {
	name, reason := Kernel()
	generic := "no assembly kernel for " + runtime.GOARCH + " in this build"
	switch {
	case kernelAsm != nil && (!regexp.MustCompile(`^[A-Z0-9]+$`).MatchString(name) || reason != ""):
		t.Errorf("kernelAsm holds a kernel: expected its name and no reason, got (%q, %q)", name, reason)
	case kernelAsm == nil && kernelName != "" && (name != "" || reason != "this CPU has no "+kernelName):
		t.Errorf("kernelAsm is nil, kernelName %q: expected no name and the reason %q, got (%q, %q)", kernelName, "this CPU has no "+kernelName, name, reason)
	case kernelAsm == nil && kernelName == "" && (name != "" || reason != generic):
		t.Errorf("kernelAsm is nil: expected no name and the reason %q, got (%q, %q)", generic, name, reason)
	}
	var want [2]string
	var kernelExpected bool
	switch runtime.GOARCH {
	case "arm64":
		want = [2]string{"", "no assembly kernel for arm64 in this build"}
		if buildTags == "" {
			want, kernelExpected = [2]string{"NEON", ""}, true
		}
	case "amd64":
		want = [2]string{"", "no assembly kernel for amd64 in this build"}
		switch {
		case buildTags == "" && cpu.X86.HasAVX2 && cpu.X86.HasAVX512F:
			want, kernelExpected = [2]string{"AVX512", ""}, true
		case buildTags == "" && cpu.X86.HasAVX:
			want, kernelExpected = [2]string{"AVX", ""}, true
		case buildTags == "":
			want = [2]string{"", "this CPU has no AVX"}
		}
	default:
		t.Logf("Kernel() = (%q, %q), the expected values of arm64 and amd64 alone are written", name, reason)
		return
	}
	t.Logf("Kernel() = (%q, %q), cpu.X86.HasAVX %t, cpu.X86.HasAVX2 %t, cpu.X86.HasAVX512F %t", name, reason, cpu.X86.HasAVX, cpu.X86.HasAVX2, cpu.X86.HasAVX512F)
	if got := [2]string{name, reason}; got != want {
		t.Errorf("on %s, in the build tagged %q: expected Kernel() = (%q, %q), got (%q, %q)", runtime.GOARCH, buildTags, want[0], want[1], name, reason)
	}
	if (kernelAsm != nil) != kernelExpected {
		t.Errorf("on %s, in the build tagged %q: kernelAsm set %t", runtime.GOARCH, buildTags, kernelAsm != nil)
	}
	if fn, ok := kernelFunctions[name]; ok && reflect.ValueOf(kernelAsm).Pointer() != reflect.ValueOf(fn).Pointer() {
		t.Errorf("Kernel() names %s, but kernelAsm holds another function", name)
	}
	if runtime.GOARCH == "amd64" && kernelExpected && kernelFunctions[name] == nil {
		t.Errorf("Kernel() names %s, which kernelFunctions does not hold", name)
	}
}

// kernelFunctions are the assembly kernels by the name Kernel gives them, set by the init of the
// test file of an architecture that lists them (kernel_amd64_test.go).
var kernelFunctions map[string]func(a, pb []float32, c [][]float32, k, j int)

// TestKernelReportCases: the three answers of Kernel, given whether kernelAsm holds a kernel, the
// name of the kernel the build holds and the architecture, whatever the machine running the test.
func TestKernelReportCases(t *testing.T) {
	for _, c := range []struct {
		asm                  bool
		name, goarch         string
		wantName, wantReason string
	}{
		{true, "NEON", "arm64", "NEON", ""},
		{true, "AVX", "amd64", "AVX", ""},
		{true, "AVX512", "amd64", "AVX512", ""},
		{false, "AVX", "amd64", "", "this CPU has no AVX"},
		{false, "", "amd64", "", "no assembly kernel for amd64 in this build"},
		{false, "", "riscv64", "", "no assembly kernel for riscv64 in this build"},
	} {
		if name, reason := kernelReport(c.asm, c.name, c.goarch); name != c.wantName || reason != c.wantReason {
			t.Errorf("kernelReport(%t, %q, %q) = (%q, %q), expected (%q, %q)", c.asm, c.name, c.goarch, name, reason, c.wantName, c.wantReason)
		}
	}
}
