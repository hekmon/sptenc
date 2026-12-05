//go:build !transnetv2_nokernels

package transnetv2

func init() {
	testedKernels = append(testedKernels, testedKernel{name: "kernelNEON", fn: kernelNEON, panels: 4, vectorPanels: 1})
}
