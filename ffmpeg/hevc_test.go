package ffmpeg

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// TestHEVCVideoToolboxEncodeQPOneAtATime checks that the hevc_videotoolbox encodes of the process
// never overlap (see HEVCVideoToolboxEncodeQP), through an ffmpeg that fails when another one runs
// (the test binary, fakeFFmpegLock).
func TestHEVCVideoToolboxEncodeQPOneAtATime(t *testing.T) {
	dir := t.TempDir()
	running := filepath.Join(dir, "running")
	useFakeFFmpeg(t, fakeFFmpegLock, running)
	// The fake does fail one of two runs at once
	first, second := exec.Command(FFMPEGBinary), exec.Command(FFMPEGBinary)
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	firstErr, secondErr := first.Wait(), second.Wait()
	if (firstErr == nil) == (secondErr == nil) {
		t.Fatalf("the fake ffmpeg should fail exactly one of two runs at once, got %v and %v", firstErr, secondErr)
	}
	// Encodes started together run one after the other
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = HEVCVideoToolboxEncodeQP(context.Background(), HEVCVideoToolboxEncodeQPConfig{
				// the input is only probed, and its probe failing is not an error (software decode)
				Input:        filepath.Join(dir, "segment.mkv"),
				Output:       filepath.Join(dir, fmt.Sprintf("encode_%d.mkv", i)),
				Quantization: 39,
				RuntimeError: func(error) {},
			})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("encode %d ran at the same time as another one: %v", i, err)
		}
	}
}
