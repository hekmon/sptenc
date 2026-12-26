package ffmpeg

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testDroppedPackets is how many packets testCutBeforeKeyframe drops from the start of a stream.
const testDroppedPackets = 5

// testCutBeforeKeyframe makes, in dir, a copy of the Matroska file clip without its first
// testDroppedPackets video packets in decode order (noise=drop=lt(n\,5)): a stream starting on
// packets that are not keyframes, as a stream copy cut between two keyframes leaves, whose packets
// before the first keyframe decode to no frame. It returns the copy, the number of its packets
// ffprobe lists and the index of its first keyframe among them, and fails the test unless its first
// packet is not a keyframe and it holds one.
func testCutBeforeKeyframe(t *testing.T, ctx context.Context, dir, clip string) (cut string, packets, firstKeyframe int) {
	t.Helper()
	cut = filepath.Join(dir, "cut.mkv")
	if output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", clip, "-map", "0",
		"-c", "copy", "-bsf:v", fmt.Sprintf(`noise=drop=lt(n\,%d)`, testDroppedPackets), cut).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, output)
	}
	list, err := exec.CommandContext(ctx, FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "packet=flags",
		"-of", "csv=p=0", cut).Output()
	if err != nil {
		t.Fatal(err)
	}
	flags := strings.Fields(string(list))
	firstKeyframe = slices.IndexFunc(flags, func(f string) bool { return strings.Contains(f, "K") })
	if firstKeyframe < 1 {
		t.Fatalf("want a stream starting on a packet that is not a keyframe and holding one, got the flags %v", flags)
	}
	return cut, len(flags), firstKeyframe
}

// TestReadPacketMetadataBeforeTheFirstKeyframe reads a libx265 clip of 48 frames carrying HDR10+ on
// every frame, its first 5 packets dropped: every packet ffprobe lists is read, the packets before
// the first keyframe included, each with the timestamp and the HDR10+ message of the same packet
// of the uncut clip. Without them copied, ffmpeg wrote the packets from the first keyframe alone and
// the read failed on the count.
func TestReadPacketMetadataBeforeTheFirstKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 48)
	uncut, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: clip})
	if err != nil {
		t.Fatal(err)
	}
	cut, listed, _ := testCutBeforeKeyframe(t, ctx, dir, clip)
	packets, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if want := uncut[testDroppedPackets:]; len(packets) != listed || len(packets) != len(want) {
		t.Fatalf("want the %d packets listed, the uncut clip's last %d, got %d", listed, len(want), len(packets))
	}
	for i, p := range packets {
		u := uncut[testDroppedPackets+i]
		if p.PTS != u.PTS || p.HasPTS != u.HasPTS || len(p.HDR10Plus) != 1 || !bytes.Equal(p.HDR10Plus[0].Payload, u.HDR10Plus[0].Payload) {
			t.Errorf("packet %d: want the uncut clip's packet %d, timestamp %d (%t) and MaxScl %d, got %+v", i+1, testDroppedPackets+i+1, u.PTS, u.HasPTS,
				testMaxScl0(u.HDR10Plus[0].Payload), p)
		}
	}
}

// TestFirstPacketMetadataBeforeTheFirstKeyframe reads the clip of
// TestReadPacketMetadataBeforeTheFirstKeyframe: the HDR10+ message of the packet of its first
// keyframe, the packet of the frame FirstFrameSideData reads, not the message of its first packet,
// which decodes to no frame. Copied with the packets before the first keyframe (-copyinkf), ffmpeg
// gave the first packet's.
func TestFirstPacketMetadataBeforeTheFirstKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 48)
	uncut, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: clip})
	if err != nil {
		t.Fatal(err)
	}
	cut, _, firstKeyframe := testCutBeforeKeyframe(t, ctx, dir, clip)
	packet, err := FirstPacketMetadata(ctx, cut, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := uncut[testDroppedPackets+firstKeyframe].HDR10Plus[0].Payload
	first := uncut[testDroppedPackets].HDR10Plus[0].Payload
	if bytes.Equal(want, first) {
		t.Fatalf("the first packet and the first keyframe carry the same HDR10+ message, MaxScl %d: nothing told apart", testMaxScl0(want))
	}
	if len(packet.HDR10Plus) != 1 || !bytes.Equal(packet.HDR10Plus[0].Payload, want) {
		t.Errorf("want the HDR10+ message of the first keyframe, packet %d, MaxScl %d, not the first packet's, MaxScl %d, got %+v",
			firstKeyframe+1, testMaxScl0(want), testMaxScl0(first), packet)
	}
}

// TestVideoNALUnitsBeforeTheFirstKeyframe reads the NAL units of the clip of
// TestReadPacketMetadataBeforeTheFirstKeyframe: every packet ffprobe lists, the packets before the
// first keyframe included, each holding the units of the same packet of the uncut clip, at its
// presentation timestamp and with its keyframe flag. Without them copied, the packets ffmpeg wrote
// did not make the sizes listed, and the read failed.
func TestVideoNALUnitsBeforeTheFirstKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 48)
	uncut, err := VideoNALUnits(ctx, VideoNALUnitsConfig{Path: clip})
	if err != nil {
		t.Fatal(err)
	}
	cut, listed, _ := testCutBeforeKeyframe(t, ctx, dir, clip)
	stream, err := VideoNALUnits(ctx, VideoNALUnitsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	if want := uncut.AccessUnits[testDroppedPackets:]; len(stream.AccessUnits) != listed || len(stream.AccessUnits) != len(want) {
		t.Fatalf("want the %d packets listed, the uncut clip's last %d, got %d", listed, len(want), len(stream.AccessUnits))
	}
	for i, unit := range stream.AccessUnits {
		u := uncut.AccessUnits[testDroppedPackets+i]
		if unit.PTS != u.PTS || unit.Keyframe != u.Keyframe || !slices.EqualFunc(unit.Units, u.Units, NALUnit.SameBytes) {
			t.Errorf("packet %d: want the units of the uncut clip's packet %d, at %s, keyframe %t, got %d units at %s, keyframe %t",
				i+1, testDroppedPackets+i+1, u.PTS, u.Keyframe, len(unit.Units), unit.PTS, unit.Keyframe)
		}
	}
}

// TestVideoPacketsBeforeTheFirstKeyframe lists the packets of the clip of
// TestReadPacketMetadataBeforeTheFirstKeyframe: every packet ffprobe lists, the packets before the
// first keyframe included, each of the size and MD5 of the same packet of the uncut clip. Without
// them copied, framemd5 listed the packets from the first keyframe alone and the list failed on the
// count.
func TestVideoPacketsBeforeTheFirstKeyframe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 48)
	_, uncut, err := VideoPackets(ctx, VideoPacketsConfig{Path: clip, RemoveTypes: "35"})
	if err != nil {
		t.Fatal(err)
	}
	cut, listed, _ := testCutBeforeKeyframe(t, ctx, dir, clip)
	_, packets, err := VideoPackets(ctx, VideoPacketsConfig{Path: cut, RemoveTypes: "35"})
	if err != nil {
		t.Fatal(err)
	}
	if want := uncut[testDroppedPackets:]; len(packets) != listed || len(packets) != len(want) {
		t.Fatalf("want the %d packets listed, the uncut clip's last %d, got %d", listed, len(want), len(packets))
	}
	for i, p := range packets {
		if u := uncut[testDroppedPackets+i]; p.Size != u.Size || p.MD5 != u.MD5 || p.PTS != u.PTS || p.Keyframe != u.Keyframe {
			t.Errorf("packet %d: want the uncut clip's packet %d, %+v, got %+v", i+1, testDroppedPackets+i+1, u, p)
		}
	}
}

// TestHEVCParameterSets reads the parameter sets of the clip of
// TestReadPacketMetadataBeforeTheFirstKeyframe and of the uncut clip: a VPS, an SPS and a PPS, each
// after a start code, the bytes of those of the uncut clip's decoder configuration record (read by
// VideoNALUnits), the cut's being those of its first keyframe, which is not its first packet. A
// missing file gives ffmpeg's error, and no path an error.
func TestHEVCParameterSets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 48)
	described, err := VideoNALUnits(ctx, VideoNALUnitsConfig{Path: clip})
	if err != nil {
		t.Fatal(err)
	}
	var want []NALUnit
	for _, unit := range described.Configuration {
		if unit.Type >= hevcNALUnitVPS && unit.Type <= hevcNALUnitPPS {
			want = append(want, unit)
		}
	}
	if len(want) != 3 {
		t.Fatalf("want a VPS, an SPS and a PPS in the decoder configuration record, got %+v", described.Configuration)
	}
	cut, _, _ := testCutBeforeKeyframe(t, ctx, dir, clip)
	for _, path := range []string{clip, cut} {
		sets, err := HEVCParameterSets(ctx, HEVCParameterSetsConfig{Path: path})
		if err != nil {
			t.Fatalf("%s: %s", filepath.Base(path), err)
		}
		if !bytes.HasPrefix(sets, []byte{0, 0, 1}) && !bytes.HasPrefix(sets, []byte{0, 0, 0, 1}) {
			t.Errorf("%s: want a raw stream starting with a start code, got % x", filepath.Base(path), sets[:min(len(sets), 8)])
		}
		var got []NALUnit
		for _, nal := range annexBNALUnits(sets) {
			got = append(got, NewNALUnit(nal))
		}
		// ffmpeg 9.0.2 writes the three twice, its master build of 2026-12 once.
		if len(got) == 2*len(want) && slices.EqualFunc(got[len(want):], want, NALUnit.SameBytes) {
			got = got[:len(want)]
		}
		if !slices.EqualFunc(got, want, NALUnit.SameBytes) {
			t.Errorf("%s: want the VPS, SPS and PPS of the decoder configuration record, got %+v", filepath.Base(path), got)
		}
	}
	if _, err = HEVCParameterSets(ctx, HEVCParameterSetsConfig{Path: filepath.Join(dir, "missing.mkv")}); err == nil || !strings.Contains(err.Error(), "No such file") {
		t.Errorf("a missing file: want ffmpeg's error, got %v", err)
	}
	if _, err = HEVCParameterSets(ctx, HEVCParameterSetsConfig{}); err == nil {
		t.Error("no path: want an error")
	}
}

// TestHEVCParameterSetsRefusals gives HEVCParameterSets what an ffmpeg standing in for it writes
// (fakeFFmpegOutput): a VPS, an SPS and a PPS, each after a start code of three or four bytes, are
// returned as written, and a stream missing one of the three, holding none or holding a NAL unit
// shorter than its header is refused, naming the type missing. ffmpeg itself wrote the three on
// every file tried, so the refusals are held on a fake.
func TestHEVCParameterSetsRefusals(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	written := filepath.Join(dir, "written.hevc")
	useFakeFFmpeg(t, fakeFFmpegOutput, written)
	nal := func(nalType int) []byte { return []byte{0, 0, 0, 1, byte(nalType << 1), 1, 0xaa, 0xbb} }
	vps, sps, pps := nal(hevcNALUnitVPS), nal(hevcNALUnitSPS), nal(hevcNALUnitPPS)
	for _, c := range []struct {
		name    string
		stream  []byte
		refusal string // empty when the stream is returned
	}{
		{"the three", slices.Concat(vps, sps, pps), ""},
		{"start codes of three bytes", slices.Concat(vps[1:], sps[1:], pps[1:]), ""},
		{"no VPS", slices.Concat(sps, pps), "no NAL unit of type 32"},
		{"no SPS", slices.Concat(vps, pps), "no NAL unit of type 33"},
		{"no PPS", slices.Concat(vps, sps), "no NAL unit of type 34"},
		{"nothing", nil, "no NAL unit of type 32"},
		{"a NAL unit of one byte", slices.Concat(vps, sps, pps, []byte{0, 0, 1, 0x40}), "a NAL unit of 1 bytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(written, c.stream, 0o644); err != nil {
				t.Fatal(err)
			}
			sets, err := HEVCParameterSets(ctx, HEVCParameterSetsConfig{Path: "source.mkv"})
			switch {
			case c.refusal == "" && err != nil:
				t.Fatalf("want the stream returned, got %v", err)
			case c.refusal == "" && !bytes.Equal(sets, c.stream):
				t.Errorf("want % x, got % x", c.stream, sets)
			case c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)):
				t.Errorf("want a refusal holding %q, got %v and % x", c.refusal, err, sets)
			}
		})
	}
}
