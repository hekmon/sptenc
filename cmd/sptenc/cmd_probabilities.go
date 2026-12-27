package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"

	"github.com/hekmon/sptenc/transnetv2"
	"github.com/hekmon/sptenc/transnetv2/cores"

	"github.com/urfave/cli/v3"
)

// probabilitiesCommandName is the name of the command a detection runs TransNetV2's network
// with, in a child process of sptenc (see runNetworkInChild).
const probabilitiesCommandName = "transnetv2-probabilities"

// childReadSize is the size of the reads of the child loop on its standard input: its copy buffer.
const childReadSize = 65536

// probabilitiesCommand runs TransNetV2's network on the frames of its standard input and writes
// their probabilities to its standard output (childProbabilities). sptenc starts it, never a user:
// it is hidden, and refuses to run unless its only argument is the identity of its own process
// (processIdentity), which the process starting it passes as its own. A child of another version
// of sptenc, or with other weights, would score the frames with another network than the one the
// parent names in its output: the version and the weights are what the identity holds, and the
// check makes such a child impossible instead of versioning what the two processes exchange.
var probabilitiesCommand = &cli.Command{
	Name:   probabilitiesCommandName,
	Usage:  "run TransNetV2's network for the scene detection of sptenc (started by sptenc itself)",
	Hidden: true,
	Action: func(ctx context.Context, cmd *cli.Command) error {
		args := cmd.Args().Slice()
		if len(args) != 1 || args[0] != processIdentity() {
			return fmt.Errorf("the sptenc executable is not the one that started the detection: it is %q, given %q",
				processIdentity(), args)
		}
		count, err := cores.Physical()
		if err != nil {
			fmt.Fprintf(os.Stderr, "TransNetV2 computes on GOMAXPROCS threads, the physical cores not counted: %s\n", err)
		}
		return childProbabilities(ctx, os.Stdin, os.Stdout, os.Stderr, sceneScorer, networkThreads(os.Getenv("GOMAXPROCS"), count, err))
	},
}

// networkThreads returns the number of threads the child gives the network
// (transnetv2.DetectConfig.Threads), from gomaxprocs, the value of the GOMAXPROCS environment
// variable (empty when absent), and what cores.Physical returned: 0, the process's GOMAXPROCS, when
// the variable is set as Go's runtime takes it (a whole number above 0 in decimal, parsed as the
// runtime parses it), or when the physical cores could not be counted; otherwise the physical
// cores, lowered to transnetv2.MaxThreads.
//
// # WHY ONE THREAD PER PHYSICAL CORE
//
// ffmpeg decodes the frames while the network computes, and both need the CPU. Measured on an AMD
// Ryzen 9 9950X3D (16 cores, 32 logical CPUs) under WSL2, one source decoded by NVDEC (BENCHMARKS.md,
// TransNetV2's threads): with the child's GOMAXPROCS from 32 down to 8, the detection of its 37,393
// frames ran at 435 frames per second on 32 threads, 536 on 20, 528 on 16, 460 on 12 (the kernel
// of kernel_amd64.s, named the AVX2 kernel when it was measured); with Threads, 579 on 16 against
// 472 on 32 (the AVX-512 kernel, medians of 3), the scenes the same. The network alone ran about
// 10% faster on 32 threads than on 16: the second logical CPU of each core is worth more to ffmpeg
// than to the network. The rule is one thread per physical core, a rule for any machine, not 20,
// the best count measured on that machine alone. On an Apple M4 Max, whose cores have one logical
// CPU each, the rule gives every logical CPU, and no lower count was as fast (same section). Two
// machines were measured. What else runs on the CPU (ffmpeg decoding in software, another program)
// is not looked at.
//
// # WHY GOMAXPROCS WINS
//
// It is Go's own setting of the number of threads, and the one way left to the user to choose
// another count, sptenc having no flag for it.
func networkThreads(gomaxprocs string, physical int, physicalErr error) int {
	if n, err := strconv.ParseInt(gomaxprocs, 10, 32); err == nil && n > 0 {
		return 0
	}
	if physicalErr != nil {
		return 0
	}
	return min(physical, transnetv2.MaxThreads)
}

// processIdentity is what tells a sptenc process from another one built from other code or with
// other weights: its version (version) and the SHA-256 of TransNetV2's weights it embeds.
func processIdentity() string {
	return version() + "|" + transnetv2.WeightsSHA256
}

// childProbabilities is the child loop: it runs transnetv2.Detect on the frames read from frames
// until their end, with scorer (nil: the network with its embedded weights) and threads as
// transnetv2.DetectConfig.Threads (networkThreads), and writes to out the
// probabilities of each window as soon as the window is computed (transnetv2.DetectConfig's
// NewProbabilities), each as the 4 bytes of its IEEE 754 float32 in little-endian order, one per
// frame, in order, then, once Detect has returned without error, the end mark, and nothing else.
// The end mark is the last endMarkSize bytes of its input, whatever they are: every byte before
// them is the frames, and they are written back as they were read (runNetworkInChild compares
// them with the ones it wrote). An input of endMarkSize bytes is no frame and its end mark. It
// fails, writing no end mark, when Detect does: a context done (no other window is scored, the
// error wraps its cause), bytes ending inside a frame (the error names the bytes), a read error;
// and when its input ends with fewer than endMarkSize bytes in all, an empty one included. A failed
// write to out cancels the detection, the error wrapping the writer's.
//
// Before it reads anything it writes one line to diagnostics, "TransNetV2 computes on N threads"
// ("thread" when N is 1): N is threads, or runtime.GOMAXPROCS(0) when threads is 0, the workers
// the network is given. A failed write of that line is ignored: the probabilities do not depend
// on it.
//
// # WHY THE THREADS ARE SAID
//
// Nothing else would show them: a command that dropped the count would give the same probabilities,
// about 20% slower. The line tells the workers the network is given, not how many compute at once
// (GOMAXPROCS at most) nor on which cores, and with a scorer in place of the network, as in the
// tests, it names threads nothing computes on.
//
// # WHY EACH WINDOW IS WRITTEN AT ONCE
//
// The process reading out counts the probabilities as the detection's progress, and the network
// works one window after another: written as they are computed, they tell how far the work is,
// where written at the end they would only tell it is done. A window's probabilities are written
// before the next window is scored, so they reach the reader while the network works on.
//
// # WHY THE END MARK IS WRITTEN BACK LAST
//
// It tells the process reading out that this loop read its input to the end and wrote every
// probability before ending: a child ending earlier, with status 0 or not, can not write back
// bytes it has not read. An input ending without one is cut short: the last windows run only once
// the input has ended, and they would score frames that may not be the last ones.
//
// # WHERE THE FRAMES WAIT
//
// The frames are read as Detect takes them, in reads of childReadSize bytes at most: a window runs
// inside the write bringing its last frame, and the reads stop meanwhile. The last endMarkSize
// bytes read are held back until the next read, since they may be the end mark: a window runs
// when the read after the one bringing its last frame comes. The frames waiting are then those
// Detect holds (see transnetv2.Detect), the bytes of one read and endMarkSize bytes more.
func childProbabilities(ctx context.Context, frames io.Reader, out, diagnostics io.Writer, scorer transnetv2.Scorer, threads int) error {
	workers := threads
	if workers == 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	unit := "threads"
	if workers == 1 {
		unit = "thread"
	}
	fmt.Fprintf(diagnostics, "TransNetV2 computes on %d %s\n", workers, unit)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mark []byte
	feed := func(ctx context.Context, w io.Writer) (int, error) {
		// buf holds the bytes held back, kept at its start, then those of the next read
		buf := make([]byte, endMarkSize+childReadSize)
		var copied int64
		kept := 0
		for {
			n, readErr := frames.Read(buf[kept : kept+childReadSize])
			if pass := kept + n - endMarkSize; pass > 0 {
				written, writeErr := w.Write(buf[:pass])
				copied += int64(written)
				if writeErr != nil {
					return int(copied / transnetv2.FrameSize), writeErr
				}
				kept = copy(buf, buf[pass:kept+n])
			} else {
				kept += n
			}
			if errors.Is(readErr, io.EOF) {
				if kept < endMarkSize {
					unit := "bytes"
					if kept == 1 {
						unit = "byte"
					}
					return int(copied / transnetv2.FrameSize), fmt.Errorf("the input ended after %d %s, without the %d bytes of its end mark", kept, unit, endMarkSize)
				}
				mark = buf[:endMarkSize]
				return int(copied / transnetv2.FrameSize), nil
			}
			if readErr != nil {
				return int(copied / transnetv2.FrameSize), fmt.Errorf("reading the frames: %w", readErr)
			}
		}
	}
	var encoded []byte
	_, err := transnetv2.Detect(ctx, transnetv2.DetectConfig{
		Feed:    feed,
		Scorer:  scorer,
		Threads: threads,
		NewProbabilities: func(probabilities []float32) {
			encoded = encoded[:0]
			for _, probability := range probabilities {
				encoded = binary.LittleEndian.AppendUint32(encoded, math.Float32bits(probability))
			}
			if _, writeErr := out.Write(encoded); writeErr != nil {
				cancel(fmt.Errorf("writing the probabilities: %w", writeErr))
			}
		},
	})
	if err != nil {
		return err
	}
	if _, err := out.Write(mark); err != nil {
		return fmt.Errorf("writing the end mark: %w", err)
	}
	return nil
}
