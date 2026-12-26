package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/childprocess"
)

// testHEVCClip makes, in dir, a Matroska file of 12 frames of libx265 at 64x64, for the probes of
// the readers of every packet, whose ffmpeg the tests replace.
func testHEVCClip(t *testing.T, ctx context.Context, dir string) string {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	clip := filepath.Join(dir, "clip.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size=64x64:rate=24:duration=0.5", "-c:v", "libx265", "-x265-params", "log-level=error", clip).CombinedOutput(); err != nil {
		if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
			t.Skipf("ffmpeg has no libx265:\n%s", output)
		}
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	return clip
}

// testReadFailure runs read with FFMPEGBinary replaced by the fake named (fakeFFmpegOutputHold or
// fakeFFmpegOutputFail), writing output on its standard output, and returns its error, failing the
// test when it returns none.
func testReadFailure(t *testing.T, fake string, output []byte, read func() error) error {
	t.Helper()
	written := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(written, output, 0o644); err != nil {
		t.Fatal(err)
	}
	useFakeFFmpeg(t, fake, written)
	t.Setenv(fakeFFmpegStderrEnv, "the fake's own failure")
	err := read()
	if err == nil {
		t.Fatal("want an error, got none")
	}
	return err
}

// TestVideoNALUnitsReadError: a read error of VideoNALUnits, which kills its ffmpeg, is the error
// returned when that kill ended ffmpeg (an ffmpeg writing a first packet whose first NAL unit
// claims more bytes than the packet, then waiting), where the kill's own "signal: killed" was
// returned before; ffmpeg's own failure is the error returned when it ended by itself (an ffmpeg
// writing nothing and exiting with status 3), its standard error with it.
func TestVideoNALUnitsReadError(t *testing.T) {
	ctx := context.Background()
	clip := testHEVCClip(t, ctx, t.TempDir())
	sizes, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "packet=size",
		"-of", "csv=p=0", clip).Output()
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.Atoi(strings.TrimRight(strings.Fields(string(sizes))[0], ","))
	if err != nil {
		t.Fatal(err)
	}
	read := func() error {
		_, err := VideoNALUnits(ctx, VideoNALUnitsConfig{Path: clip})
		return err
	}
	t.Run("killed by sptenc", func(t *testing.T) {
		err := testReadFailure(t, fakeFFmpegOutputHold, bytes.Repeat([]byte{0xff}, first), read)
		if !strings.HasPrefix(err.Error(), "packet 1: ") || strings.Contains(err.Error(), "killed") {
			t.Errorf("want the read error of packet 1, got: %v", err)
		}
	})
	t.Run("failing by itself", func(t *testing.T) {
		err := testReadFailure(t, fakeFFmpegOutputFail, nil, read)
		if !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "the fake's own failure") {
			t.Errorf("want ffmpeg's own failure, its status and its standard error, got: %v", err)
		}
	})
}

// TestReadPacketMetadataReadError: a read error of ReadPacketMetadata, which kills its ffmpeg, is
// the error returned when that kill ended ffmpeg (an ffmpeg writing an SEI NAL unit before any
// access unit delimiter, then waiting), where the read error was returned before whatever ended
// ffmpeg; ffmpeg's own failure is the error returned when it ended by itself (an ffmpeg writing that
// SEI NAL unit cut short, the reader's error found at the end of the stream, and exiting with status
// 3), its standard error with it, where the read error was returned before.
func TestReadPacketMetadataReadError(t *testing.T) {
	ctx := context.Background()
	clip := testHEVCClip(t, ctx, t.TempDir())
	read := func() error {
		_, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: clip})
		return err
	}
	seiFirst := []byte{0, 0, 1, hevcNALUnitPrefixSEI << 1, 1, 5, 0, 0, 1, hevcNALUnitAUD << 1, 1, 0x50}
	t.Run("killed by sptenc", func(t *testing.T) {
		err := testReadFailure(t, fakeFFmpegOutputHold, seiFirst, read)
		if !strings.Contains(err.Error(), "before any access unit delimiter") || strings.Contains(err.Error(), "killed") {
			t.Errorf("want the read error, got: %v", err)
		}
	})
	t.Run("failing by itself", func(t *testing.T) {
		err := testReadFailure(t, fakeFFmpegOutputFail, seiFirst[:6], read)
		if !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "the fake's own failure") {
			t.Errorf("want ffmpeg's own failure, its status and its standard error, got: %v", err)
		}
	})
}

// TestWaitReader: the error reported of an ffmpeg whose reader stops on an error of its own, the end
// of the process and the kill put in each order. The kill is made before Wait in every case, and
// once the process has ended by itself where it does: an ffmpeg that ended with status 0 before it
// (its Wait then returning the context's error, which was reported in place of the read error) and
// one killed while it runs give the read error, one that failed before the kill its own failure. An
// ffmpeg read to its end gives its own end.
func TestWaitReader(t *testing.T) {
	errRead := errors.New("the reader's own error")
	output := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(output, []byte("the output"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, fake string
		read       error
		wantRead   bool
		wantWait   string // the end of waitErr, "" for none
	}{
		{"ended before the kill", fakeFFmpegOutput, errRead, true, ""},
		{"killed", fakeFFmpegOutputHold, errRead, true, ""},
		{"failed before the kill", fakeFFmpegOutputFail, errRead, false, "exit status 3"},
		{"read to its end", fakeFFmpegOutput, nil, false, ""},
		{"failed", fakeFFmpegOutputFail, nil, false, "exit status 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFFmpeg(t, tc.fake, output)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := childprocess.CommandContext(ctx, FFMPEGBinary)
			kill, killed := cmd.Cancel, make(chan struct{})
			cmd.Cancel = func() error {
				defer close(killed)
				return kill()
			}
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if tc.fake == fakeFFmpegOutputHold {
				_, err = io.ReadFull(pipe, make([]byte, len("the output")))
			} else {
				_, err = io.Copy(io.Discard, pipe) // its end: the process is ending, its status set
			}
			if err != nil {
				t.Fatal(err)
			}
			readErr, waitErr := waitReader(cmd, func() { cancel(); <-killed }, tc.read)
			if (readErr == errRead) != tc.wantRead || (readErr != nil) != tc.wantRead {
				t.Errorf("read error: want it returned %t, got %v", tc.wantRead, readErr)
			}
			if (waitErr == nil) != (tc.wantWait == "") || waitErr != nil && waitErr.Error() != tc.wantWait {
				t.Errorf("end of ffmpeg: want %q, got %v", tc.wantWait, waitErr)
			}
		})
	}
}

// TestRunPipedCancelled: the cancellation of the caller is what runPiped returns, the reader failing
// with an error of its own because of it, on an ffmpeg still running and on one that ended.
func TestRunPipedCancelled(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(output, []byte("the output"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, fake := range []string{fakeFFmpegOutput, fakeFFmpegOutputHold, fakeFFmpegOutputFail} {
		useFakeFFmpeg(t, fake, output)
		ctx, cancel := context.WithCancel(t.Context())
		if err := runPiped(ctx, nil, nil, func(io.Reader) error {
			cancel()
			return errors.New("the reader's own error")
		}); err != context.Canceled {
			t.Errorf("%s: want the cancellation, got %v", fake, err)
		}
	}
}
