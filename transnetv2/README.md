# transnetv2

TransNetV2, the shot detector of sptenc: the network in Go, its assembly kernels, its embedded weights, the windows it runs on (`Detect`) and the cuts made from its probabilities (`Cuts`). The package comment (`go doc ./transnetv2`) says how to use it and why it is written in Go. This file is for whoever changes it.

How sptenc feeds the network and what it makes of the cuts is in [pipeline/README.md](../pipeline/README.md#scene-detection); the child process it runs in is in [cmd/sptenc/README.md](../cmd/sptenc/README.md#the-detections-child-process).

| File | What it holds |
|---|---|
| `network.go`, `exp.go`, `safetensors.go` | the forward pass, the sigmoid's exponential, the reading of the weights |
| `gemm.go` | the matrix product, `kernelGo`, the dispatch to a kernel (`kernel`), `Kernel` |
| `kernel_arm64.*`, `kernel_amd64.*`, `kernel_avx512_amd64.s` | the NEON, AVX and AVX-512 kernels |
| `weights.go`, `transnetv2.safetensors`, `transnetv2.LICENSE` | the embedded weights and their licence |
| `detect.go`, `cuts.go` | the windows, the cuts |
| `cores/` | the physical cores of the machine, for a caller choosing `Threads` |

## The kernels

Nearly all the time of a detection is spent in one matrix product. An assembly kernel computes it where there is one, and the Go code (`kernelGo`) everywhere else. **All give the same bits**; only the speed differs, [by 3.7 times on one machine and 11.8 on another](../BENCHMARKS.md#transnetv2s-speed).

**Which one runs.** One order of preference, decided once, in the `init` of the kernel's file:

| Architecture | Condition | Kernel |
|---|---|---|
| arm64 | none, NEON is part of it | `kernelNEON` |
| amd64 | AVX512F | `kernelAVX512` |
| amd64 | AVX | `kernelAVX` |
| any other, or an amd64 CPU without AVX | | `kernelGo` |

- Each gate is what the instructions need, and nothing more: AVX512F alone for the AVX-512 kernel, AVX and not AVX2 for the AVX kernel (the package comment and `kernel_amd64.go` say why).
- The build tag `transnetv2_nokernels` compiles no kernel in.

**To change a kernel, or add one:**

- Vectorise across the outputs, never inside a sum: each output keeps one accumulator, starting at +0, and adds its terms in the order of `kernelGo`.
- Round each product before it is added: a multiplication, then an addition. Never a fused multiply-add.
- In an amd64 kernel, use only the instructions its test lists (`TestAVXKernelForms`, `TestAVX512KernelForms`). These tests read the source text. They refuse whatever would need more than the kernel's gate, and whatever would hide an instruction from the reading: a macro, an encoded word, a `/* */` comment, a constant table. An instruction to add is first classified by hand from the instruction set's reference, then added to the list.
- `init` sets `kernelAsm` and `kernelName` together, and nothing else writes them (`TestKernelChosenOnce`).
- `TestKernelEqualsGo` compares each kernel with `kernelGo`, `TestKernelReadsInsideItsPages` holds it inside its slices.

**sptenc says which code runs**, in `--version` and before every detection. Without that line, a user on a machine without a kernel waits on a slow detection with nothing saying why. And nothing else would show that a kernel is not used: the Go code gives the same bits, so a dispatch that lost its kernel passes the tests of the bits. That is why `Kernel` reads the dispatch itself and not a constant per architecture.

**Rejected:**

- Fused multiply-adds (`FMLA`, `VFMADD231PS`): [1.56 times as fast on one machine and 1.13 on the other](../BENCHMARKS.md#fused-multiply-adds-on-both-machines), but other bits than the Go code's, so than those of every platform without that kernel.
- A vector library such as viterin/vek: amd64 only, no NEON, and its sums are fused and reordered against its own Go fallback.
- Kernels generated from C: a toolchain to keep working for a few kernels.
- Other layouts of the AVX kernel, [measured](../BENCHMARKS.md#avx2-amd-ryzen-9-9950x3d) and no faster.

## The same bits everywhere

The probabilities are the same, bit for bit, on every platform and at any number of threads, even at a cost in speed. A score is compared with the threshold on 4 decimals, so a last bit that differs could move a cut from one machine to another.

- **Every product that is then added or subtracted is rounded first**, by an explicit conversion: `float32(a*b) + c`. Go's compiler may otherwise fuse the two operations, and does on some platforms only. The package comment gives the rule (*Why every product is rounded before it is added*).
- **The exponential is the package's own** (`exp`), not `math.Exp`, which is assembly on some platforms.
- `TestProbabilitiesSHA256` pins the bits, `TestParityWithTorch` holds them within a millionth of PyTorch's, and `TestNoArchitectureMath` reads the source for a product left to fusion.

`math.FMA` on every platform would give the same bits everywhere too, and was not chosen. It is a float64 operation: Go has no float32 one, and rounding its result to float32 is a second rounding, not proven equal to a float32 fused multiply-add. So the Go code could not be shown to follow a kernel that fuses.

## Weights and licence

- The weights are a plain file of the repository, embedded in the binary. Git LFS and a file fetched at build time are rejected: `go build` and `go install` would not find it (`weights.go`).
- **A release is the binary alone**, so the notice of TransNetV2's MIT licence must be inside it. `sptenc --version` names the licence, the copyright and the SHA-256 of the weights; `sptenc --license` prints the text (`License`). A change of the weights changes `WeightsSHA256`, which is written in the tags of every output whose scenes were detected.

## Threads

`DetectConfig.Threads` is the caller's to set: the right number depends on what else runs on the machine, which the package can not know. It looks at nothing of the machine but the CPU's vector features.

- **Alone, the network is fastest on every logical CPU**, by about 10%: hence the default, `GOMAXPROCS`.
- **sptenc's child process gives it one thread per physical core** (`cores.Physical`), because ffmpeg decodes the frames beside it. Where a core has two logical CPUs, the second one is worth more to ffmpeg than to the network: the detection ran [1.23 times as fast](../BENCHMARKS.md#transnetv2s-threads) so.
- Where a core has one logical CPU, the rule gives every one of them, which was also the fastest count measured there.

Rejected:

- Changing `GOMAXPROCS` in the child: right for sptenc's child, wrong for a program running the network in its own process.
- `cores.Physical` as the default of `Threads`: `transnetv2` would depend on gopsutil, and a program running the network alone would lose those 10%.

Limits:

- Two machines, one source on each: one with two logical CPUs per core, the frames decoded by NVDEC, and one with a single one, whose decoder no log names. A CPU that mixes kinds of cores and also has two logical CPUs on some of them is neither.
- What else uses the CPU, software decoding included, is not looked at.
- On the second machine, giving the network fewer threads did not give ffmpeg more of the CPU: it used less. That agrees with the reason given above, there being no second logical CPU to hand over, and no mechanism was observed.

## Where it ran

The same bits, the committed ones, wherever the tests ran:

| Code | Ran on | Not run |
|---|---|---|
| NEON kernel | darwin/arm64 (an Apple M4 Max); linux/arm64, without the tests that start the `go` command or read the source | windows/arm64, which builds it |
| AVX-512 kernel | linux/amd64 and windows/amd64, on one CPU, a Ryzen 9 9950X3D | a CPU with AVX512F lacking AVX512DQ or AVX512VL |
| AVX kernel | the same machine and systems, with AVX512F masked, alone or with AVX2 | a CPU lacking AVX-512, or AVX2 |
| Go code | the same machines: the build without kernels, and on amd64 with the vector features masked | a CPU lacking AVX |

- That a kernel needs nothing beyond its gate is therefore read, from the lists of its test, not executed on a CPU having nothing more.
- `Kernel` gave each of its answers there; those of a CPU with AVX alone and of one without AVX, with the features masked only.
- No speed was measured on Windows nor on linux/arm64.
- The pages test (`TestKernelReadsInsideItsPages`) ran on the four platforms above.
- A linux/amd64 build at `GOAMD64=v3`, the level from which the compiler may fuse on amd64, gave the committed bits. Whether it fused anything was not checked.
- `go test -race` reported nothing on linux/amd64 for this package, `pipeline` and `cmd/sptenc`.
- On another platform the bits are expected to be the same, and are not verified until `TestProbabilitiesSHA256` has run there.

## Running the tests

`go test ./transnetv2/` takes 7 to 8 minutes on a 16 core machine (an order of magnitude, from single runs), under `go test`'s own limit of 10 minutes per package. Most of it goes to three tests that run others again in a process of their own:

| Test | Runs again | Why |
|---|---|---|
| `TestFallback` | the bits, the windows, the failures, two tests of `pipeline`, in the build without kernels | the coverage of the Go code |
| `TestWithoutAVX` | the bits and what `Kernel` says, with AVX, AVX2 and AVX512F masked | an amd64 CPU without AVX |
| `TestWithoutAVX512` | the bits, what `Kernel` says and the AVX kernel's tests, with AVX512F masked | the AVX kernel on a CPU that has AVX-512 |

- **`go test -short` skips these three and nothing else** in the whole module (`TestShortModeOnlyInTheReruns`). It then leaves unchecked the network on the Go code where there is a kernel, the build without kernels, and the masked features.
- **Run without `-short`** before committing a change to this package, to the scene detection of `pipeline`, or to the Go version or `golang.org/x/sys` in `go.mod`. Nothing enforces it: the repository's only workflow builds releases, and runs no test.
- **A slow machine** needs `-timeout`, which limits the child runs too: each is given the time its parent has left, less 10 seconds (`childTimeout`), and none is given `-short`. A child out of time fails its parent with its own `panic: test timed out` and the tests it was running. A new test starting `go test` must do the same (`TestGoTestChildrenTimeout`).
- **Without a kernel for the machine**, the package's own tests run the Go code: about 5 minutes on that same machine, which `-short` does not shorten.
- **The race detector** does not see inside assembly (inferred, not verified): a race run covers the Go around the kernels, and `kernelGo` in the build without them.

Rules the tests hold:

- No cgo, and `unsafe` in two test files alone, `kernel_pages_test.go` and `kernel_pages_windows_test.go`.
- The standard library alone, but for `golang.org/x/sys/cpu` on amd64, and no other package of the module, `cores/` included (`TestStandardLibraryOnly`).

No other test masks a CPU feature: masking is an aid to debugging, not a path a user takes, and the build without kernels is what covers the Go code.
