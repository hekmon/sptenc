package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// holdOpen opens a file as another program would, sharing all it can, and returns what closes it.
func holdOpen(t *testing.T, path string) (release func()) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	const shareDelete = 4
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|shareDelete, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = syscall.CloseHandle(handle) }
}

// TestWriteHDRStaticHeldOpen writes in an encode another program has open for 300 ms, as an antivirus or an indexer
// does with a file just closed: Windows refuses the name of the new file until then, and the encode is written all the
// same. Held for longer than the caller waits, the encode is as it was, the cancellation returned, with nothing beside.
func TestWriteHDRStaticHeldOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encode.mkv")
	file := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}),
		mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, slices.Concat(av1TestSequence, av1TestPicture)))))
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	release := holdOpen(t, path)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := writeHDRStaticMetadata(ctx, path, CodecVideoAV1, hdrTestStatic())
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("held open: want the end of the context, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, file) {
		t.Errorf("held open: the file is another one (%v)", err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("held open: want the file alone, got %v", left)
	}

	release = holdOpen(t, path)
	time.AfterFunc(300*time.Millisecond, release)
	if keyframes, err := writeHDRStaticMetadata(t.Context(), path, CodecVideoAV1, hdrTestStatic()); err != nil || keyframes != 1 {
		t.Errorf("held open for a moment: want it written, got %d keyframes and %v", keyframes, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Contains(got, av1TestMastering) {
		t.Errorf("held open for a moment: want the mastering display in the file (%v)", err)
	}
}
