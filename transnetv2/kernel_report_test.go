package transnetv2

import (
	"regexp"
	"runtime"
	"testing"

	"golang.org/x/sys/cpu"
)

// TestKernelReported: Kernel reads the dispatch. It gives a name, uppercase letters and digits,
// and no reason when kernelAsm holds a kernel; no name and the reason that this CPU lacks the
// kernel's instructions when kernelAsm is nil and the build holds a kernel for the architecture
// (kernelName set); no name and the reason shared by every build without a kernel otherwise. On
// arm64, the build with the kernels holds the NEON kernel; on amd64 it holds the AVX2 kernel,
// which runs when cpu.X86.HasAVX2 says this CPU has AVX2 and is reported missing otherwise; the
// build tagged transnetv2_nokernels runs the Go code (TestFallback runs this test there).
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
		if buildTags == "" && cpu.X86.HasAVX2 {
			want, kernelExpected = [2]string{"AVX2", ""}, true
		} else if buildTags == "" {
			want = [2]string{"", "this CPU has no AVX2"}
		}
	default:
		t.Logf("Kernel() = (%q, %q), the expected values of arm64 and amd64 alone are written", name, reason)
		return
	}
	t.Logf("Kernel() = (%q, %q), cpu.X86.HasAVX2 %t", name, reason, cpu.X86.HasAVX2)
	if got := [2]string{name, reason}; got != want {
		t.Errorf("on %s, in the build tagged %q: expected Kernel() = (%q, %q), got (%q, %q)", runtime.GOARCH, buildTags, want[0], want[1], name, reason)
	}
	if (kernelAsm != nil) != kernelExpected {
		t.Errorf("on %s, in the build tagged %q: kernelAsm set %t", runtime.GOARCH, buildTags, kernelAsm != nil)
	}
}

// TestKernelReportCases: the three answers of Kernel, given whether kernelAsm holds a kernel, the
// name of the kernel the build holds and the architecture, whatever the machine running the test.
func TestKernelReportCases(t *testing.T) {
	for _, c := range []struct {
		asm                  bool
		name, goarch         string
		wantName, wantReason string
	}{
		{true, "NEON", "arm64", "NEON", ""},
		{true, "AVX2", "amd64", "AVX2", ""},
		{false, "AVX2", "amd64", "", "this CPU has no AVX2"},
		{false, "", "amd64", "", "no assembly kernel for amd64 in this build"},
		{false, "", "riscv64", "", "no assembly kernel for riscv64 in this build"},
	} {
		if name, reason := kernelReport(c.asm, c.name, c.goarch); name != c.wantName || reason != c.wantReason {
			t.Errorf("kernelReport(%t, %q, %q) = (%q, %q), expected (%q, %q)", c.asm, c.name, c.goarch, name, reason, c.wantName, c.wantReason)
		}
	}
}
