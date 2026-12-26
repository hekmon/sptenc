// Package transnetv2 runs TransNetV2, a neural network finding shot boundaries, for sptenc: its
// forward pass in Go (network.go), its matrix products in assembly where the architecture has a
// kernel (see THE ASSEMBLY KERNELS), the windows it is run on (Detect), its weights embedded in the
// binary (weights.go), and the probabilities turned into cuts (Cuts). sptenc runs Detect in a
// child process of its own (the transnetv2-probabilities command of cmd/sptenc), fed the frames
// ffmpeg decodes through its standard input; the package is a library, and how a program runs it
// is that program's business.
//
// The network computes on the number of goroutines its caller gives (DetectConfig.Threads), the
// process's GOMAXPROCS by default; the package does not look at the machine to choose it, and the
// bits do not depend on it. Measured on one machine (BENCHMARKS.md, TransNetV2's threads), one
// thread per physical core suits a caller running something else on the CPU beside the network,
// as a feed decoding the frames does, and the default one running the network alone; the package
// github.com/hekmon/sptenc/transnetv2/cores counts the physical cores.
//
// The network is the one of seedvr2x's transnetv2_pytorch.py, TransNetV2's official PyTorch port
// (soCzech/TransNetV2, inference-pytorch), built with its defaults, of which only the single-frame
// head (cls_layer1) is computed, through a sigmoid: each frame's probability of being the last
// frame of a shot. Its weights are the PyTorch conversion of TransNetV2's official TensorFlow
// weights (see weights.go).
//
// # WHY IN GO
//
// TransNetV2 is a 3-D convolutional network, and no Go runtime of ONNX graphs runs one (gonnx and
// onnx-go have no 3-D convolution, onnx-gomlx refuses its average pooling); ONNX Runtime would have
// needed cgo on every target and a shared library beside the binary, where sptenc is a static
// binary cross-compiled for five targets from one machine (build.sh, CGO_ENABLED=0). The network
// in Go, with kernels in Go's own assembly, needs no cgo and the standard library alone, but for
// golang.org/x/sys/cpu on amd64.
//
// # THE ASSEMBLY KERNELS
//
// Every matrix product of the network goes through kernel (gemm.go): 95% of the CPU time of a
// detection in Go alone on an Apple M4 Max (CPU profile of BenchmarkDetect, BENCHMARKS.md,
// TransNetV2's speed: the spatial convolutions 87%, the temporal ones 10%). Their whole groups of 4
// panels are computed by kernelNEON (kernel_arm64.s) on arm64; on amd64 by kernelAVX512
// (kernel_avx512_amd64.s) on a CPU that has AVX512F, else by kernelAVX (kernel_amd64.s) on a CPU
// that has AVX, as golang.org/x/sys/cpu reports them; the rest, and every product on the
// architectures without a kernel and on an amd64 CPU without AVX, by kernelGo, their Go reference.
// The gate of kernelAVX512 is AVX512F alone: its instructions are AVX512F ones at 512 bits but for
// six VEX forms of plain AVX, which every CPU with AVX512F has, and none is an AVX2 one, which
// TestAVX512KernelForms holds; it was AVX2 and AVX512F until 2026-12-26, AVX2 a leftover of the
// time the AVX kernel was gated on it.
// The gate of kernelAVX is AVX and not AVX2 because every instruction of it is an AVX or a
// general-purpose one: every form it uses was classified against the Intel instruction set
// reference (325383-057US), read through the instruction table of golang.org/x/arch, and
// VBROADCASTSS, the one instruction of it that has an AVX2 form, reads memory in all four of its
// uses, the register form being the AVX2 one. cpu.X86.HasAVX requires the operating system to save
// the vector registers by the very check cpu.X86.HasAVX2 requires, so counting AVX alone gives up
// nothing there; the reason recorded for the AVX2 gate until 2026-12-07 was that check, and it does
// not hold. No CPU lacking AVX2 has run kernelAVX: the classification is read, not executed, and
// TestAVXKernelForms holds the forms its text may use.
// The kernel is chosen once, when the package initialises; built with the tag transnetv2_nokernels,
// the package compiles no kernel and runs kernelGo everywhere, which is how the tests run the Go
// code on a machine that has a kernel. Kernel tells which code computes the products in the
// process, read from that choice: the name of the kernel (NEON, AVX512, AVX), or why the Go code
// computes them alone (this CPU has no AVX, or no assembly kernel for the architecture in this
// build). sptenc prints it in --version and before every detection.
//
// Each kernel gives the bits of kernelGo: it is vectorised across outputs, never inside a sum, each
// output keeping one accumulator starting at +0 and its terms in the order of kernelGo, each
// product rounded to float32 by a multiplication before an addition adds it, never fused. Tests:
// TestKernelEqualsGo (each kernel against kernelGo on random, random-bit and special inputs at
// every size and offset), TestKernelEqualsGoOnAnyPanelCount (the dispatching kernel against
// kernelGo over 0 to 9 panels, its inputs left as they were), TestKernelStaysInsideItsSlices and
// TestKernelReadsInsideItsPages (no access outside the slices given), TestKernelsNotFused (no fused
// instruction in the disassembly or among the encoded ones, no instruction left undecoded on
// amd64), TestAVX512KernelForms (the AVX-512 kernel written with listed AVX512F, AVX and
// general-purpose instructions alone, its AVX-512 forms at 512 bits, without rounding override nor
// mask, no X or Y register but the lane of a 512-bit form or a VEX form numbered below 16, no VEX
// form of AVX2, the refusals on literal texts), TestKernelReadingsShareTheirMechanics (both
// readings of an amd64 kernel's source refusing the mechanics they share), TestAVXKernelForms (the
// AVX kernel written with listed AVX and general-purpose instructions alone, no operand naming a
// ZMM or a mask register nor an X or Y register numbered 16 or above (EVEX, which needs AVX-512),
// no register form of VBROADCASTSS, no macro and no jump leaving that text, the refusals on
// literal texts so that they are checked on any architecture),
// TestKernelChosenOnce, TestKernelReported and TestKernelReportCases (what Kernel says, in both
// builds), TestWithoutAVX (on amd64, the bits and what Kernel says with AVX, AVX2 and AVX512F
// masked by GODEBUG: AVX and AVX512F since masking one of them leaves the other kernel chosen, AVX2
// with them, unread by the dispatch, since a CPU without AVX has no AVX2 either),
// TestWithoutAVX512 (on an amd64 CPU with AVX-512, the bits, what Kernel says and the AVX kernel
// against kernelGo with AVX512F masked by GODEBUG=cpu.avx512f=off), and TestFallback, which runs
// the tests of the bits, of the windows, of the weights and of the failures in the build tagged
// transnetv2_nokernels: the probabilities of the fixture are the committed bits with a kernel
// and without. Where they ran: the NEON kernel on darwin/arm64 and on linux/arm64 (there without
// the tests starting the go command or reading the source); the AVX-512 kernel on linux/amd64
// alone; the AVX kernel on linux/amd64 and on windows/amd64 (there without the tests starting
// the go command or reading the source, nor the pages test), on a CPU that has AVX-512, which
// runs it with AVX512F masked since the AVX-512 kernel exists, and on no CPU lacking AVX2, its
// gate having been AVX2 until 2026-12-07. windows/arm64 builds its kernel, and windows/amd64 the
// AVX-512 one, not run there; the Go code of an amd64 CPU without AVX has run on a CPU that has
// it, the features masked, not on a CPU lacking them. The speed of each kernel is in
// BENCHMARKS.md (TransNetV2's speed).
//
// # WHY EVERY PRODUCT IS ROUNDED BEFORE IT IS ADDED
//
// The Go specification lets the compiler fuse x*y + z into one multiply-add rounded once, and it
// does on arm64, and on amd64 from GOAMD64=v3, not at amd64's default level: the same source would
// give other bits on another platform, and a score on a 4-decimal rounding boundary another
// rounding (see Cuts, WHY THE SCORE IS ROUNDED). An explicit conversion rounds to its type and
// prevents the fusion (the specification's rule), so every product of floating-point values then
// added to or subtracted from another is converted first (madd, and the float64 sums), and the
// exponential of the sigmoid is computed by exp, not by math.Exp, which has assembly
// implementations on amd64 and arm64.
package transnetv2

const (
	// FrameWidth and FrameHeight are the size of the frames the network reads, in pixels: the
	// frames of TransNetV2's own extraction, scaled to 48x27.
	FrameWidth  = 48
	FrameHeight = 27
	// FrameSize is the size of one frame in bytes: RGB24, 3 bytes per pixel, rows top to bottom,
	// no padding.
	FrameSize = FrameWidth * FrameHeight * 3
	// Window is the number of frames of one forward pass of the network, and of the windows Detect
	// runs it on.
	Window = 100
)
