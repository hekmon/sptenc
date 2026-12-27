// Package cores counts the physical cores of the machine, never more than the logical CPUs a
// process may use (a process held to both logical CPUs of a few cores therefore gets more than its
// cores), for a program choosing the DetectConfig.Threads of the package
// github.com/hekmon/sptenc/transnetv2. It is a package of its own because it depends on
// github.com/shirou/gopsutil/v4, which transnetv2 does not import: that package probes nothing of
// the system but the CPU's vector features, and takes the number of threads from its caller. This
// package and ffmpeg are the only ones of the module importing gopsutil's cpu package.
//
// It has run on linux/amd64 and windows/amd64 (an AMD Ryzen 9 9950X3D: 16) and on darwin/arm64 (an
// Apple M4 Max: 14, its performance and efficiency cores counted alike).
package cores

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/shirou/gopsutil/v4/cpu"
)

// Physical returns the number of physical cores of the machine, as gopsutil counts them
// (cpu.Counts(false): on Linux, the distinct sets of logical CPUs sharing a core under /sys),
// lowered to runtime.GOMAXPROCS(0) when above it. Go's runtime sets GOMAXPROCS from the logical
// CPUs, the CPUs the process is held to and, on Linux, a container's CPU limit (the documentation
// of runtime.GOMAXPROCS), all of which gopsutil's count ignores; the GOMAXPROCS environment
// variable, or a call of runtime.GOMAXPROCS, sets it too, and so lowers the count. It fails, with
// 0, when gopsutil fails (its error wrapped) or reports no core. It prints nothing and keeps no
// state.
//
// It gives a count, not which cores: the operating system places the threads of a program on any
// logical CPU the process may use, and a process held to both logical CPUs of a few cores gets one
// thread per logical CPU from it, two of them on each of those cores.
//
// It is a hint for DetectConfig.Threads, not a default. Measured on an AMD Ryzen 9 9950X3D (16
// cores, 32 logical CPUs) under WSL2 (BENCHMARKS.md, TransNetV2's threads): alone, the network ran
// about 10% faster on every logical CPU than on one thread per physical core; with ffmpeg decoding
// the frames beside it, the whole detection ran about 21% faster on one thread per physical core.
// On an Apple M4 Max, whose cores have one logical CPU each, that count was the fastest of those
// measured for the whole detection. One thread per physical core suits a program running something
// else on the CPU while the network computes, as sptenc's child process does with the frames ffmpeg
// decodes.
func Physical() (int, error) {
	count, err := cpu.Counts(false)
	return lowered(count, err, runtime.GOMAXPROCS(0))
}

// lowered is the arithmetic of Physical: count, the machine's count, and err, the error gopsutil
// gave with it, lowered to maxProcs.
func lowered(count int, err error, maxProcs int) (int, error) {
	if err != nil {
		return 0, fmt.Errorf("counting the physical cores: %w", err)
	}
	if count < 1 {
		return 0, errors.New("counting the physical cores: no core reported")
	}
	return min(count, maxProcs), nil
}
