package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/hekmon/sptenc/transnetv2"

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
		return childProbabilities(ctx, os.Stdin, os.Stdout, sceneScorer)
	},
}

// processIdentity is what tells a sptenc process from another one built from other code or with
// other weights: its version (version) and the SHA-256 of TransNetV2's weights it embeds.
func processIdentity() string {
	return version() + "|" + transnetv2.WeightsSHA256
}

// childProbabilities is the child loop: it runs transnetv2.Detect on the frames read from frames
// until their end, with scorer (nil: the network with its embedded weights), and writes to out the
// probabilities of each window as soon as the window is computed (transnetv2.DetectConfig's
// NewProbabilities), each as the 4 bytes of its IEEE 754 float32 in little-endian order, one per
// frame, in order, and nothing else. It fails when Detect does: a context done (no other window
// is scored, the error wraps its cause), bytes ending inside a frame (the error names the bytes),
// a read error. A failed write to out cancels the detection, the error wrapping the writer's.
//
// # WHY EACH WINDOW IS WRITTEN AT ONCE
//
// The process reading out counts the probabilities as the detection's progress, and the network
// works one window after another: written as they are computed, they tell how far the work is,
// where written at the end they would only tell it is done. A window's probabilities are written
// before the next window is scored, so they reach the reader while the network works on.
//
// # WHERE THE FRAMES WAIT
//
// The frames are read as Detect takes them, in reads of childReadSize bytes at most: a window runs
// inside the write bringing its last frame, and the reads stop meanwhile. The frames waiting are
// then those Detect holds (see transnetv2.Detect) and the bytes of one read.
func childProbabilities(ctx context.Context, frames io.Reader, out io.Writer, scorer transnetv2.Scorer) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	feed := func(ctx context.Context, w io.Writer) (int, error) {
		buf := make([]byte, childReadSize)
		var copied int64
		for {
			n, readErr := frames.Read(buf)
			if n > 0 {
				written, writeErr := w.Write(buf[:n])
				copied += int64(written)
				if writeErr != nil {
					return int(copied / transnetv2.FrameSize), writeErr
				}
			}
			if errors.Is(readErr, io.EOF) {
				return int(copied / transnetv2.FrameSize), nil
			}
			if readErr != nil {
				return int(copied / transnetv2.FrameSize), fmt.Errorf("reading the frames: %w", readErr)
			}
		}
	}
	var encoded []byte
	_, err := transnetv2.Detect(ctx, transnetv2.DetectConfig{
		Feed:   feed,
		Scorer: scorer,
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
	return err
}
