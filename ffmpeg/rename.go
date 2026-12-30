package ffmpeg

import (
	"context"
	"os"
	"time"
)

// renameFor is how long RenameFile tries.
const renameFor = 10 * time.Second

// RenameFile gives the file at from the name to, in place of the file that may have it, as os.Rename. On Windows it
// tries again for up to 10 seconds while another program holds one of the two open; it stops when ctx is done, the
// two files as they were.
//
// Windows refuses to rename a file, or over one, that is open, whatever its reader agreed to share. An antivirus or an
// indexer opens a file as it is closed, for a moment: the encodes and the output of a run are renamed right then, and
// a single refusal would end the run. Elsewhere an open file is no obstacle and the first try is the only one.
func RenameFile(ctx context.Context, from, to string) error {
	deadline := time.Now().Add(renameFor)
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 500*time.Millisecond) {
		err := os.Rename(from, to)
		if err == nil || !heldOpen(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}
