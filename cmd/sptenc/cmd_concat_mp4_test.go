package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
)

// concatMP4Box is a box of an MP4 file: its type, where it starts and its size, header included.
type concatMP4Box struct {
	kind        string
	start, size int
}

// concatMP4Boxes lists the boxes of data between start and end, refusing a box of a 64-bit size or
// one running past end.
func concatMP4Boxes(t *testing.T, data []byte, start, end int) (boxes []concatMP4Box) {
	t.Helper()
	for i := start; i < end; {
		if end-i < 8 {
			t.Fatalf("a box header cut short at %d", i)
		}
		size := int(binary.BigEndian.Uint32(data[i:]))
		if size < 8 || i+size > end {
			t.Fatalf("a box of %d bytes at %d, its parent ending at %d", size, i, end)
		}
		boxes = append(boxes, concatMP4Box{string(data[i+4 : i+8]), i, size})
		i += size
	}
	return
}

// concatMP4Child returns the first box of the given type among boxes, failing the test without one.
func concatMP4Child(t *testing.T, boxes []concatMP4Box, kind string) concatMP4Box {
	t.Helper()
	for _, box := range boxes {
		if box.kind == kind {
			return box
		}
	}
	t.Fatalf("no %s box", kind)
	return concatMP4Box{}
}

// concatRewriteEditList writes to out the MP4 file in, written by ffmpeg, with the edit list of its
// video track replaced by edits of the given durations in the movie's timescale, each starting at the
// media time the file's own first edit starts at (ffmpeg writes one edit, its media time the delay of
// the B-frames). The moov box must come after the media data, as ffmpeg writes it without
// -movflags faststart: its size changes, and no chunk offset with it.
func concatRewriteEditList(t *testing.T, in, out string, durations ...uint32) {
	t.Helper()
	data, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	top := concatMP4Boxes(t, data, 0, len(data))
	moov := concatMP4Child(t, top, "moov")
	if mdat := concatMP4Child(t, top, "mdat"); mdat.start > moov.start {
		t.Fatalf("%s: its moov box comes before its media data", in)
	}
	var trak, edts concatMP4Box
	found := false
	for _, box := range concatMP4Boxes(t, data, moov.start+8, moov.start+moov.size) {
		if box.kind != "trak" {
			continue
		}
		children := concatMP4Boxes(t, data, box.start+8, box.start+box.size)
		mdia := concatMP4Child(t, children, "mdia")
		hdlr := concatMP4Child(t, concatMP4Boxes(t, data, mdia.start+8, mdia.start+mdia.size), "hdlr")
		if string(data[hdlr.start+16:hdlr.start+20]) == "vide" {
			trak, edts, found = box, concatMP4Child(t, children, "edts"), true
			break
		}
	}
	if !found {
		t.Fatalf("%s: no video track", in)
	}
	elst := concatMP4Child(t, concatMP4Boxes(t, data, edts.start+8, edts.start+edts.size), "elst")
	if data[elst.start+8] != 0 || binary.BigEndian.Uint32(data[elst.start+12:]) != 1 {
		t.Fatalf("%s: want an edit list of version 0 holding one edit", in)
	}
	mediaTime := binary.BigEndian.Uint32(data[elst.start+20:])
	var entries bytes.Buffer
	for _, duration := range durations {
		for _, field := range []uint32{duration, mediaTime, 1 << 16} {
			_ = binary.Write(&entries, binary.BigEndian, field)
		}
	}
	box := func(kind string, payload []byte) []byte {
		header := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))
		return append(append(header, kind...), payload...)
	}
	newElst := box("elst", append(binary.BigEndian.AppendUint32([]byte{0, 0, 0, 0}, uint32(len(durations))), entries.Bytes()...))
	newEdts := box("edts", newElst)
	delta := len(newEdts) - edts.size
	rewritten := append(append(append([]byte{}, data[:edts.start]...), newEdts...), data[edts.start+edts.size:]...)
	for _, parent := range []concatMP4Box{trak, moov} {
		binary.BigEndian.PutUint32(rewritten[parent.start:], uint32(parent.size+delta))
	}
	if err = os.WriteFile(out, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestConcatRefusesCloseLeadingPictures runs concat for real on 6 s of noisy 320x180 libx265 at
// 24000/1001 (x265's own frame decisions, a keyframe every 24 frames: open GOPs of CRA pictures)
// remuxed whole to MP4, and on its cut by an input seek (ffmpeg -ss 1.303 -i clip -c copy -t 0.45),
// which starts on a CRA picture whose leading pictures ffmpeg writes one tick of 1/16000 apart, hidden
// by its edit list: refused naming the cut, first or last, where both merges ended with status 0, the
// first into an output declaring 6250/219 fps, 4 of its first 5 packets without a timestamp, and the
// second into 143 frames decoded where the two files show 158 (seen failing with the refusal
// removed). And the segments ffmpeg's segment muxer cuts from the
// clip straight into MP4, whose leading pictures lie a frame apart: merged, the output holding the
// clip's 144 pictures on the frame grid.
func TestConcatRefusesCloseLeadingPictures(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	clip, whole, cut := filepath.Join(dir, "clip.mkv"), filepath.Join(dir, "whole.mp4"), filepath.Join(dir, "cut.mp4")
	concatCutEncode(t, ctx, "libx265", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24000/1001,noise=alls=60:allf=t+u", "-t", "6",
		"-pix_fmt", "yuv420p", "-c:v", "libx265", "-x265-params", "log-level=error:keyint=24:min-keyint=24:scenecut=0", clip)
	concatCutEncode(t, ctx, "libx265", "-i", clip, "-c", "copy", whole)
	concatCutEncode(t, ctx, "libx265", "-ss", "1.303", "-i", clip, "-c", "copy", "-t", "0.45", cut)
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: cut})
	if err != nil {
		t.Fatal(err)
	}
	close, sorted := false, slices.Sorted(slices.Values(count.Timestamps))
	for k := 1; k < len(sorted); k++ {
		close = close || sorted[k]-sorted[k-1] == 1
	}
	if !close || count.TimeBase != "1/16000" {
		t.Fatalf("the cut was meant to hold two pictures one tick of 1/16000 apart, got %+v: the case is not made", count)
	}
	const refusal = " do not lie a frame apart: at 24000/1001 fps, a frame lasting 41.708 ms, they are up to "
	concatRefused(t, concatDir(t, cut, whole), "the pictures of seg_01.mp4"+refusal)
	concatRefused(t, concatDir(t, whole, cut), "the pictures of seg_02.mp4"+refusal)

	segments := filepath.Join(dir, "segments")
	if err = os.Mkdir(segments, 0o755); err != nil {
		t.Fatal(err)
	}
	concatCutEncode(t, ctx, "libx265", "-i", clip, "-c", "copy", "-f", "segment", "-segment_time", "1", "-reset_timestamps", "1",
		filepath.Join(segments, "s%02d.mp4"))
	files, err := filepath.Glob(filepath.Join(segments, "*.mp4"))
	if err != nil || len(files) < 2 {
		t.Fatalf("want segments, got %v (%v)", files, err)
	}
	led := false
	for _, file := range files {
		count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: file})
		if err != nil {
			t.Fatal(err)
		}
		led = led || count.BeforeStart > 0
	}
	if !led {
		t.Fatal("a segment was meant to hold leading pictures its edit list hides: the case is not made")
	}
	outputPath, log, err := concatRun(t, segments)
	if err != nil {
		t.Fatalf("%s\n%s", err, log)
	}
	concatOnTheGrid(t, ctx, outputPath, "24000/1001", frameSums(t, ctx, clip))
}

// TestConcatRefusesPacketsHiddenAtTheEnd runs concat for real on 6 s of 320x180 H.264 at 24000/1001
// with two B-frames remuxed to MP4, its edit list rewritten to end at 2 s: the mov demuxer reads 73
// packets, 25 of them after the end of the edit, flagged discarded and presented after its 48
// pictures. Merged before or after the clip remuxed whole, refused naming the file and the 25 packets,
// where both merges ended with status 0 into 217 frames where the two files show 192 (seen failing
// with the refusal removed).
func TestConcatRefusesPacketsHiddenAtTheEnd(t *testing.T) {
	ctx := t.Context()
	_, whole := concatCutClip(t, ctx, "2")
	trimmed := filepath.Join(t.TempDir(), "trimmed.mp4")
	concatRewriteEditList(t, whole, trimmed, 2000)
	count, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: trimmed})
	if err != nil {
		t.Fatal(err)
	}
	if count.Packets != 73 || count.DiscardedAfterEnd != 25 {
		t.Fatalf("the file was meant to hold 73 packets, 25 of them hidden after its last picture, got %+v: the case is not made", count)
	}
	const refusal = " holds 25 video packets its MP4 edit list hides after its last picture"
	concatRefused(t, concatDir(t, trimmed, whole), "seg_01.mp4"+refusal)
	concatRefused(t, concatDir(t, whole, trimmed), "seg_02.mp4"+refusal)
}

// TestConcatRefusesSeveralEdits runs concat for real on the clip of concatCutClip with two B-frames
// remuxed whole to MP4 and that MP4 with its edit list rewritten into two edits showing its first
// 3.003 s twice: refused naming the file, its edits and the two times its packets are moved by, in
// seconds, first or last, before anything is written.
func TestConcatRefusesSeveralEdits(t *testing.T) {
	ctx := t.Context()
	_, whole := concatCutClip(t, ctx, "2")
	twice := filepath.Join(t.TempDir(), "twice.mp4")
	concatRewriteEditList(t, whole, twice, 3003, 3003)
	const refusal = ": the edit list of the video holds several edits, moving its packets by different times (0.042000 s and -2.961000 s)"
	concatRefused(t, concatDir(t, whole, twice), "failed to read the video packets of seg_02.mp4"+refusal)
	concatRefused(t, concatDir(t, twice, whole), "failed to read the video packets of seg_01.mp4"+refusal)
}

// TestConcatHiddenEndRefusal holds concatHiddenEndRefusal on literal counts: the file and the count
// named, one packet in the singular.
func TestConcatHiddenEndRefusal(t *testing.T) {
	for hidden, want := range map[int]string{
		1:  "seg_02.mp4 holds 1 video packet its MP4 edit list hides after its last picture",
		25: "seg_02.mp4 holds 25 video packets its MP4 edit list hides after its last picture",
	} {
		if err := concatHiddenEndRefusal("/d/seg_02.mp4", hidden); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d: want a refusal holding %q, got %v", hidden, want, err)
		}
	}
}
