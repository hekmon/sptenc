package transnetv2

import (
	"regexp"
	"runtime"
	"testing"
)

// TestKernelReported: Kernel reads the dispatch. It gives a name, uppercase letters and digits,
// and no reason when kernelAsm holds a kernel, and no name and the reason shared by every case
// without a kernel when kernelAsm is nil. On arm64, the build with the kernels holds the NEON
// kernel, and the build tagged transnetv2_nokernels runs the Go code (TestFallback runs this test
// there).
func TestKernelReported(t *testing.T) {
	name, reason := Kernel()
	generic := "no assembly kernel for " + runtime.GOARCH + " in this build"
	switch {
	case kernelAsm != nil && (!regexp.MustCompile(`^[A-Z0-9]+$`).MatchString(name) || reason != ""):
		t.Errorf("kernelAsm holds a kernel: expected its name and no reason, got (%q, %q)", name, reason)
	case kernelAsm == nil && (name != "" || reason != generic):
		t.Errorf("kernelAsm is nil: expected no name and the reason %q, got (%q, %q)", generic, name, reason)
	}
	if runtime.GOARCH != "arm64" {
		t.Logf("Kernel() = (%q, %q), the expected values of arm64 alone are written", name, reason)
		return
	}
	want := [2]string{"", "no assembly kernel for arm64 in this build"}
	if buildTags == "" {
		want = [2]string{"NEON", ""}
	}
	if got := [2]string{name, reason}; got != want {
		t.Errorf("on arm64, in the build tagged %q: expected Kernel() = (%q, %q), got (%q, %q)", buildTags, want[0], want[1], name, reason)
	}
	if (kernelAsm != nil) != (buildTags == "") {
		t.Errorf("on arm64, in the build tagged %q: kernelAsm set %t", buildTags, kernelAsm != nil)
	}
}
