// Package transnetv2 finds the shot boundaries of a video with TransNetV2, a neural network, in Go
// and with nothing to install: the weights are embedded in the binary.
//
// Detect is given the frames of a source, scaled to FrameWidth by FrameHeight in RGB24, by a
// function writing them (Feed), and returns one probability per frame: that of being the last
// frame of a shot. Cuts turns the probabilities into cuts, each with its score. The frames are
// scored as they come: only those the next window reads are kept in memory.
//
// The probabilities do not depend on the platform nor on the number of threads, bit for bit
// (README.md says where that was run). The network computes on the number of goroutines its caller
// gives (DetectConfig.Threads), the process's GOMAXPROCS by default; the package does not look at
// the machine to choose it. One thread per physical core suits a caller running something else on
// the CPU beside the network, as a feed decoding the frames does, and the default one running the
// network alone (measured on two machines: BENCHMARKS.md, TransNetV2's threads); the package
// github.com/hekmon/sptenc/transnetv2/cores counts the physical cores.
//
// A program distributing the package distributes TransNetV2's weights with it, and must include
// their licence (License).
//
// sptenc runs Detect in a child process of its own (the transnetv2-probabilities command of
// cmd/sptenc), fed the frames ffmpeg decodes through its standard input; how a program runs the
// package is that program's business. For whoever changes the package, README.md says where its
// parts are, what was rejected, where it ran and how to run its tests. testdata holds the fixture
// of the tests: synthetic frames, the probabilities of the PyTorch model for them, and
// make_fixture.py, the script making both.
//
// # THE NETWORK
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
// TestAVX512KernelForms holds.
// The gate of kernelAVX is AVX and not AVX2 because every instruction of it is an AVX or a
// general-purpose one: every form it uses was classified against the Intel instruction set
// reference (325383-057US), read through the instruction table of golang.org/x/arch, and
// VBROADCASTSS, the one instruction of it that has an AVX2 form, reads memory in all four of its
// uses, the register form being the AVX2 one. cpu.X86.HasAVX requires the operating system to save
// the vector registers by the very check cpu.X86.HasAVX2 requires, so counting AVX alone gives up
// nothing there. No CPU lacking AVX2 has run kernelAVX: the classification is read, not executed,
// and TestAVXKernelForms holds the forms its text may use.
// The kernel is chosen once, when the package initialises; built with the tag transnetv2_nokernels,
// the package compiles no kernel and runs kernelGo everywhere, which is how the tests run the Go
// code on a machine that has a kernel. Kernel tells which code computes the products in the
// process, read from that choice: the name of the kernel (NEON, AVX512, AVX), or why the Go code
// computes them alone (this CPU has no AVX, or no assembly kernel for the architecture in this
// build). sptenc prints it in --version and before every detection.
//
// Each kernel gives the bits of kernelGo: it is vectorised across outputs, never inside a sum, each
// output keeping one accumulator starting at +0 and its terms in the order of kernelGo, each
// product rounded to float32 by a multiplication before an addition adds it, never fused
// (TestKernelEqualsGo and the tests beside it, in kernels_test.go, kernel_dispatch_test.go,
// kernel_pages_test.go and kernels_source_test.go). Where each kernel ran, and on what, is in
// README.md (Where it ran); their speed is in BENCHMARKS.md (TransNetV2's speed).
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
