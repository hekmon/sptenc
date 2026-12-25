package mkvtoolnix

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestLookBesideMKVPropEdit looks mkvmerge up as MKVMerge does: the directory of an mkvpropedit
// given by its path first, another mkvmerge in the PATH notwithstanding, then the PATH, the bare
// name otherwise. Outside Windows, where the
// installer's directory is looked at too.
func TestLookBesideMKVPropEdit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the installer's directory is looked at on Windows")
	}
	saved := MKVPropEdit
	t.Cleanup(func() { MKVPropEdit = saved })
	empty, inPath, beside, alone := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for _, path := range []string{filepath.Join(inPath, "mkvmerge"), filepath.Join(beside, "mkvmerge"), filepath.Join(beside, "mkvpropedit"),
		filepath.Join(alone, "mkvpropedit")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path, mkvpropedit, want string
	}{
		{"beside mkvpropedit, another in the PATH", inPath, filepath.Join(beside, "mkvpropedit"), filepath.Join(beside, "mkvmerge")},
		{"beside mkvpropedit", empty, filepath.Join(beside, "mkvpropedit"), filepath.Join(beside, "mkvmerge")},
		{"not beside mkvpropedit, in the PATH", inPath, filepath.Join(alone, "mkvpropedit"), "mkvmerge"},
		{"mkvpropedit in the PATH", empty, "mkvpropedit", "mkvmerge"},
		{"nowhere", empty, filepath.Join(empty, "mkvpropedit"), "mkvmerge"},
	} {
		t.Setenv("PATH", tc.path)
		MKVPropEdit = tc.mkvpropedit
		if got := MKVMerge(); got != tc.want {
			t.Errorf("%s: want %q, got %q", tc.name, tc.want, got)
		}
	}
}

// TestMergePathsStartingWithAt runs Identify, ExtractTrack, Merge and SetTrackProperties for real
// on a libx265 stream with reordered frames, every path given as a relative path starting with '@':
// the stream extracted with its timestamps and muxed again at them is the same packets at the same
// times, its default duration set back to the source's; a missing input fails Merge with mkvmerge's
// status and command.
func TestMergePathsStartingWithAt(t *testing.T) {
	for _, bin := range []string{MKVPropEdit, MKVMerge(), MKVExtract(), ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	ctx := context.Background()
	t.Chdir(t.TempDir())
	if err := os.Mkdir("@work", 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi",
		"-i", "testsrc2=size=64x64:rate=24:duration=1", "-c:v", "libx265", "-x265-params", "log-level=error:bframes=4:b-pyramid=1",
		"@work/in.mkv").CombinedOutput(); err != nil {
		if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
			t.Skipf("ffmpeg has no libx265:\n%s", output)
		}
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	id, err := Identify(ctx, "@work/in.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if len(id.Tracks) != 1 || id.Tracks[0].Type != "video" || id.Tracks[0].Properties["default_duration"] == nil {
		t.Fatalf("want one video track with a default duration, got %+v", id.Tracks)
	}
	if err = ExtractTrack(ctx, ExtractConfig{Path: "@work/in.mkv", TrackID: id.Tracks[0].ID,
		Stream: "@work/stream.hevc", Timestamps: "@work/timestamps.txt"}); err != nil {
		t.Fatal(err)
	}
	timestamps, err := filepath.Abs("@work/timestamps.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err = Merge(ctx, MergeConfig{Output: "@work/out.mkv", Options: []string{"--timestamps", "0:" + timestamps},
		Input: "@work/stream.hevc"}); err != nil {
		t.Fatal(err)
	}
	duration := string(id.Tracks[0].Properties["default_duration"])
	if err = SetTrackProperties(ctx, "@work/out.mkv", "track:v1", []string{"default-duration=" + duration}, nil); err != nil {
		t.Fatal(err)
	}
	out, err := Identify(ctx, "@work/out.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tracks) != 1 || string(out.Tracks[0].Properties["default_duration"]) != duration {
		t.Errorf("want the default duration %s, got %+v", duration, out.Tracks)
	}
	// the NAL units mkvextract writes in-band from the decoder configuration taken out
	packets := func(path string) (string, []ffmpeg.VideoPacket) {
		t.Helper()
		timeBase, packets, err := ffmpeg.VideoPackets(ctx, ffmpeg.VideoPacketsConfig{Path: path, RemoveTypes: "32|33|34|39"})
		if err != nil {
			t.Fatal(err)
		}
		return timeBase, packets
	}
	inBase, in := packets("./@work/in.mkv")
	outBase, merged := packets("./@work/out.mkv")
	if inBase != outBase || !slices.Equal(in, merged) {
		t.Errorf("want the same packets, got\n%s %+v\n%s %+v", inBase, in, outBase, merged)
	}
	err = Merge(ctx, MergeConfig{Output: "@work/missing.mkv", Input: "@work/missing.hevc"})
	if err == nil || !strings.Contains(err.Error(), "error during "+MKVMerge()+" execution") || !strings.Contains(err.Error(), "missing.hevc") {
		t.Errorf("a missing input: want mkvmerge's error and command, got %v", err)
	}
}
