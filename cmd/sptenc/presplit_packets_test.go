package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hekmon/liveterm/v2"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// The video packets of the segments of a pre-split directory whose merge is the reference of the
// final VMAF (see probePreSplitSegments, WHY THE VIDEO PACKETS ARE READ, WHERE THE SEGMENTS ARE
// MERGED). The segments are cut at test time from 3 s of testsrc2 at 24000/1001 (72 frames, a
// keyframe every 24), by ffmpeg's segment muxer in stream copy as a user cuts a source, so that
// what each holds is what that cut leaves.
const packetsSource = "testsrc2=size=320x192:rate=24000/1001:duration=3"

// x265Params are libx265's parameters of the clips: a keyframe every 24 frames, three B-frames, the
// GOP open or closed as given.
func x265Params(openGOP string) string {
	return "keyint=24:min-keyint=24:scenecut=0:bframes=3:log-level=error:open-gop=" + openGOP
}

// packetsClip encodes packetsSource into a file of dir named name with the ffmpeg output options
// given (its encoder among them), skipping the test where ffmpeg has no such encoder.
func packetsClip(t *testing.T, ctx context.Context, dir, name, encoder string, options ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	concatCutEncode(t, ctx, encoder, append(append([]string{"-f", "lavfi", "-i", packetsSource}, options...), path)...)
	return path
}

// packetsCut cuts source with ffmpeg's segment muxer in stream copy into a new directory, its video
// alone, the muxer's options given, and returns the paths of the segments in their order, the
// first skip of them left out.
func packetsCut(t *testing.T, ctx context.Context, source, ext string, skip int, options ...string) []string {
	t.Helper()
	dir := t.TempDir()
	args := append([]string{"-i", source, "-map", "0:v", "-c", "copy", "-f", "segment"}, options...)
	concatCutEncode(t, ctx, "", append(args, filepath.Join(dir, "seg_%02d."+ext))...)
	segments, err := filepath.Glob(filepath.Join(dir, "seg_*."+ext))
	if err != nil || len(segments) <= skip+1 {
		t.Fatalf("the cut of %s gave %v (%v)", filepath.Base(source), segments, err)
	}
	for _, left := range segments[:skip] {
		if err = os.Remove(left); err != nil {
			t.Fatal(err)
		}
	}
	return segments[skip:]
}

// firstSegmentNoTimestampBeforeKeyframe cuts h264Closed, the closed-GOP H.264 clip of the tests, with
// ffmpeg's segment muxer between two keyframes with -reset_timestamps 1, its first 10 frames left
// out: the first segment starts on packets presented before 0 that decode to no frame, two of which
// Matroska gives no presentation timestamp, before its keyframe of frame 24, and the second starts
// on frame 48. It fails the test where the cut does not hold such packets.
func firstSegmentNoTimestampBeforeKeyframe(t *testing.T, ctx context.Context, h264Closed string) []string {
	t.Helper()
	segments := packetsCut(t, ctx, h264Closed, "mkv", 1, "-segment_frames", "10,48", "-break_non_keyframes", "1", "-reset_timestamps", "1")
	packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: segments[0]})
	if err != nil {
		t.Fatal(err)
	}
	if packets.FirstIsKeyframe || packets.NoTimestamp == 0 || packets.NoTimestampFromKeyframe != 0 {
		t.Fatalf("the first segment was meant to hold packets without a timestamp before its first keyframe alone, got %+v: the case is not made", packets)
	}
	return segments
}

// firstSegmentEditList cuts h264ClosedMP4, the closed-GOP H.264 clip of the tests in MP4, with
// ffmpeg's segment muxer on its keyframes, its first segment left out, and puts in its place the cut
// of an input seek at 0.4 s (ffmpeg -ss 0.4 -i clip -c copy -t 0.6), which starts on the keyframe
// of frame 0 and hides the packets presented before 0.4 s behind its edit list. It fails the test
// where the cut does not hide packets.
func firstSegmentEditList(t *testing.T, ctx context.Context, h264ClosedMP4 string) []string {
	t.Helper()
	segments := packetsCut(t, ctx, h264ClosedMP4, "mp4", 1, "-segment_time", "1")
	first := filepath.Join(filepath.Dir(segments[0]), "seg_00.mp4")
	concatCutEncode(t, ctx, "", "-ss", "0.4", "-i", h264ClosedMP4, "-map", "0:v", "-c", "copy", "-t", "0.6", first)
	packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: first})
	if err != nil {
		t.Fatal(err)
	}
	if !packets.FirstIsKeyframe || packets.Discarded == 0 {
		t.Fatalf("the first segment was meant to start on a keyframe and hide packets behind its edit list, got %+v: the case is not made", packets)
	}
	return append([]string{first}, segments...)
}

// firstSegmentCRAWithSamplesBefore cuts hevcClosed, the closed-GOP HEVC clip of the tests, with
// ffmpeg's segment muxer on its keyframes, its first segment left out, and puts in its place the cut
// of an input seek of hevcOpen, the open-GOP HEVC clip, on the CRA picture of frame 24 (ffmpeg -ss
// 1.001 -i clip -c copy, into MP4): its edit list hides the two leading pictures of that picture,
// which the decoder drops whether they are hidden or not, and its sample table also holds the 24
// samples before it, which a demuxer reading the edit list never gives but the mov demuxer gives
// with -ignore_editlist 1. Matroska holds the times of the clip in whole milliseconds: the cut takes
// them back to the frames' own (1001/24000 s each), or the MP4 muxer of ffmpeg 9.0.2 makes its last
// frame 1 ms short, and the first segment of a directory is refused on its average frame rate. Seeking
// in an MP4 clip would need none of it, but puts no sample before the picture. It fails the test where
// the cut does not hold both.
func firstSegmentCRAWithSamplesBefore(t *testing.T, ctx context.Context, hevcOpen, hevcClosed string) []string {
	t.Helper()
	segments := packetsCut(t, ctx, hevcClosed, "mkv", 1, "-segment_time", "1")
	first := filepath.Join(filepath.Dir(segments[0]), "seg_00.mp4")
	concatCutEncode(t, ctx, "", "-ss", "1.001", "-i", hevcOpen, "-map", "0:v", "-c", "copy", "-bsf:v",
		"setts=pts=PTS:dts=DTS:time_base=1/24000,setts=pts=round(PTS/1001)*1001:dts=round(DTS/1001)*1001:duration=1001", first)
	packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: first})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: first})
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-ignore_editlist", "1", "-select_streams", "V:0",
		"-count_packets", "-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", first).Output()
	if err != nil {
		t.Fatalf("%s: %s", ffmpeg.FFProbeBinary, err)
	}
	raw, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}
	if !packets.FirstIsKeyframe || packets.Discarded == 0 || frames.Nb != packets.Packets-packets.Discarded || raw <= packets.Packets {
		t.Fatalf("the first segment was meant to start on a keyframe, hide packets the decoder drops behind its edit list and hold samples before them, got %+v, %d frames and %d packets with the edit list ignored: the case is not made",
			packets, frames.Nb, raw)
	}
	return append([]string{first}, segments...)
}

// segmentsHiddenEnd cuts clip, a closed-GOP H.264 clip of the tests (a keyframe every 24 frames,
// its first at 0), with ffmpeg's segment muxer into MP4 on its keyframes, and puts in place of the
// segment of the given index a stream copy into MP4 of 48 frames from that segment's keyframe,
// whose edit list is rewritten to end at 1001 ms, after the segment's 24 pictures, as an edit list
// trimming a file at its end without re-encoding it ends: the mov demuxer reads the packets after its
// end up to the next keyframe (and one more where the pictures are reordered) and flags them
// discarded, which the segment decoded alone drops and the merge of the segments, a stream copy into
// Matroska, decodes. It returns the segments in their order, and fails the test where the cut does
// not start on a keyframe and hide packets after its last picture alone.
func segmentsHiddenEnd(t *testing.T, ctx context.Context, clip string, index int) []string {
	t.Helper()
	segments := packetsCut(t, ctx, clip, "mp4", 0, "-segment_time", "1")
	long := filepath.Join(t.TempDir(), "long.mp4")
	args := []string{"-i", clip, "-map", "0:v", "-c", "copy", "-t", "2.002", long}
	if index > 0 {
		// the keyframe of frame 24 index times, at 1.001 s each
		args = append([]string{"-ss", strconv.FormatFloat(1.001*float64(index), 'f', 3, 64)}, args...)
	}
	concatCutEncode(t, ctx, "", args...)
	concatRewriteEditList(t, long, segments[index], 1001)
	packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: segments[index]})
	if err != nil {
		t.Fatal(err)
	}
	if !packets.FirstIsKeyframe || packets.DiscardedAfterEnd == 0 || packets.Discarded != packets.DiscardedAfterEnd {
		t.Fatalf("segment %d was meant to start on a keyframe and hide packets after its last picture alone, got %+v: the case is not made", index, packets)
	}
	return segments
}

// TestProbePreSplitSegmentsPackets probes directories whose segments the merge of the final VMAF's
// reference does not take as each decodes alone, each refused naming the segment and why: the
// segments of open-GOP HEVC and H.264, each but the first starting on a keyframe whose leading
// pictures it does not decode alone, in Matroska and in MP4 (a stream copy cut on its keyframes,
// where encode ran its whole search and failed on "source has 144 frames but encoded output has 133
// frames"); the same HEVC cut with -reset_timestamps 1, whose leading pictures get no presentation
// timestamp in Matroska (where the merge failed inside ffmpeg, "Can't write packet with unknown
// timestamp", exit status 234), and a directory whose first segment alone holds such packets (the
// same failure); H.264 cut between two keyframes, each segment but the first starting on packets
// decoded against the pictures before the cut (where encode failed on "source has 144 frames but
// encoded output has 102 frames"); and an MP4 segment after the first whose edit list hides the
// packets from its keyframe to the start of its video (where encode failed on "source has 50 frames
// but encoded output has 41 frames"). And an MP4 segment whose edit list ends before its media,
// hiding packets after its last picture, which the merge decodes: after the first, a packet of
// H.264 without B-frames (where encode ran its whole search and failed on "source has 73 frames but
// encoded output has 72 frames", were those packets read on the first segment alone), or packets of
// H.264 with two B-frames, and on the first segment, refused for those packets and not for the
// frames it decodes to. Accepted, each completing: closed-GOP HEVC and H.264 cut on their
// keyframes, by the segment muxer with and without -reset_timestamps 1 and by mkvmerge; a first
// segment alone holding leading pictures, which the merge drops as the segment alone does; a first
// segment alone starting between two keyframes; MP4 segments counting their timestamps in different
// time bases; and open-GOP 4:4:4 HEVC, whose segments get masters written from each segment decoded
// alone, which the merge takes.
//
// The first segment: its packets without a timestamp before its first keyframe, which the merge
// leaves out, are accepted (a directory encode completes with them), and an MP4 edit list hiding
// packets the decoder gives frames of is refused (where encode ran its whole search and failed on a
// frame count mismatch, the merge holding a frame for each of those packets; the packets it hides
// are said to be before its first picture, as an input seek hides them), where one hiding the
// leading pictures of its keyframe alone, which the merge drops as the segment alone does, is
// accepted, and so is one whose MP4 also holds the samples before the keyframe its edit list starts
// from, which the merge never gives.
func TestProbePreSplitSegmentsPackets(t *testing.T) {
	ctx := context.Background()
	clips := t.TempDir()
	hevcOpen := packetsClip(t, ctx, clips, "hevc_open.mkv", "libx265", "-c:v", "libx265", "-x265-params", x265Params("1"))
	hevcClosed := packetsClip(t, ctx, clips, "hevc_closed.mkv", "libx265", "-c:v", "libx265", "-x265-params", x265Params("0"))
	// open GOP, the keyframe of frame 48 forced to an IDR picture: the CRA picture of frame 24 alone
	// has leading pictures
	hevcMixed := packetsClip(t, ctx, clips, "hevc_mixed.mkv", "libx265", "-c:v", "libx265", "-forced-idr", "1",
		"-force_key_frames", "expr:eq(n,48)", "-x265-params", x265Params("1"))
	hevcOpen444 := packetsClip(t, ctx, clips, "hevc_open_444.mkv", "libx265", "-pix_fmt", "yuv444p", "-c:v", "libx265",
		"-x265-params", x265Params("1"))
	h264 := []string{"-c:v", "libx264", "-g", "24", "-bf", "2", "-x264-params"}
	h264Open := packetsClip(t, ctx, clips, "h264_open.mkv", "libx264", append(h264, "scenecut=0:open-gop=1")...)
	h264Closed := packetsClip(t, ctx, clips, "h264_closed.mkv", "libx264", append(h264, "scenecut=0")...)
	h264ClosedMP4 := packetsClip(t, ctx, clips, "h264_closed.mp4", "libx264", append(h264, "scenecut=0")...)
	h264NoBFrames := packetsClip(t, ctx, clips, "h264_no_b_frames.mkv", "libx264", "-c:v", "libx264", "-g", "24", "-bf", "0",
		"-x264-params", "scenecut=0")
	hevcMixedMP4 := filepath.Join(clips, "hevc_mixed.mp4")
	concatCutEncode(t, ctx, "", "-i", hevcMixed, "-c", "copy", hevcMixedMP4)

	const (
		firstEditList = ": the first segment of a directory must decode alone to the frames the merge of the segments the final VMAF is computed against holds of it"
		hiddenEnd     = " its MP4 edit list hides after its last picture (an edit list ending before the media, as one rewritten to trim a file at its end without re-encoding it, has the mov demuxer read the packets after its end up to the next keyframe): the segments of a directory must hold no such packet"
		leading       = ": the segments of a directory must all decode alone to a frame per video packet but the first"
		noTimestamp   = ": the segments of a directory must all give every video packet one"
		notOnKeyframe = ": the segments of a directory must all start their video on a keyframe but the first"
	)
	everyTwoKeyframes := []string{"-segment_time", "1"}
	resetTimestamps := []string{"-segment_time", "1", "-reset_timestamps", "1"}
	for _, tc := range []struct {
		name     string
		segments func() []string
		refusal  []string // what the error holds, empty for a directory accepted
	}{
		{"open-GOP HEVC", func() []string { return packetsCut(t, ctx, hevcOpen, "mkv", 0, everyTwoKeyframes...) },
			[]string{"segment seg_01.mkv decodes alone to ", " video packets, ", " presented before the start of its video", leading}},
		{"open-GOP HEVC in MP4", func() []string { return packetsCut(t, ctx, hevcOpen, "mp4", 0, everyTwoKeyframes...) },
			[]string{"segment seg_01.mp4 decodes alone to ", leading}},
		{"open-GOP H.264", func() []string { return packetsCut(t, ctx, h264Open, "mkv", 0, everyTwoKeyframes...) },
			[]string{" decodes alone to ", leading}},
		{"open-GOP HEVC with -reset_timestamps 1", func() []string { return packetsCut(t, ctx, hevcOpen, "mkv", 0, resetTimestamps...) },
			[]string{" video packets of segment seg_01.mkv ha", " no presentation timestamp", noTimestamp}},
		{"a first segment alone holding packets without a timestamp",
			func() []string { return packetsCut(t, ctx, hevcMixed, "mkv", 1, resetTimestamps...) },
			[]string{" video packets of segment seg_01.mkv from its first keyframe on ha", noTimestamp}},
		{"H.264 cut between two keyframes",
			func() []string {
				return packetsCut(t, ctx, h264Closed, "mkv", 0, "-segment_frames", "30", "-break_non_keyframes", "1")
			},
			[]string{"segment seg_01.mkv does not start its video on a keyframe", notOnKeyframe}},
		{"an MP4 edit list hiding packets of a segment after the first",
			func() []string {
				segments := packetsCut(t, ctx, h264ClosedMP4, "mp4", 0, everyTwoKeyframes...)
				// the cut of an input seek at 1.4 s, starting on the keyframe of frame 24 (1.001 s)
				// and hiding the packets before 1.4 s behind its edit list
				hidden := filepath.Join(filepath.Dir(segments[0]), "seg_01.mp4")
				concatCutEncode(t, ctx, "", "-ss", "1.4", "-i", h264ClosedMP4, "-map", "0:v", "-c", "copy", "-t", "0.6", hidden)
				return []string{segments[0], hidden}
			},
			[]string{"segment seg_01.mp4 decodes alone to ", leading}},
		{"an MP4 edit list hiding packets of the first segment", func() []string { return firstSegmentEditList(t, ctx, h264ClosedMP4) },
			[]string{"segment seg_00.mp4 decodes alone to ", " stream-copied into Matroska, ", " hidden by its edit list before its first picture (as ffmpeg -ss before -i", firstEditList}},
		{"an MP4 edit list hiding a packet after the last picture of a segment after the first",
			func() []string { return segmentsHiddenEnd(t, ctx, h264NoBFrames, 1) },
			[]string{"segment seg_01.mp4 holds 1 video packet" + hiddenEnd}},
		{"an MP4 edit list hiding packets after the last picture of a segment after the first, with B-frames",
			func() []string { return segmentsHiddenEnd(t, ctx, h264Closed, 1) },
			[]string{"segment seg_01.mp4 holds ", " video packets" + hiddenEnd}},
		{"an MP4 edit list hiding packets after the last picture of the first segment",
			func() []string { return segmentsHiddenEnd(t, ctx, h264Closed, 0) },
			[]string{"segment seg_00.mp4 holds ", " video packets" + hiddenEnd}},
		{"closed-GOP HEVC", func() []string { return packetsCut(t, ctx, hevcClosed, "mkv", 0, everyTwoKeyframes...) }, nil},
		{"closed-GOP H.264", func() []string { return packetsCut(t, ctx, h264Closed, "mkv", 0, everyTwoKeyframes...) }, nil},
		{"closed-GOP H.264 with -reset_timestamps 1", func() []string { return packetsCut(t, ctx, h264Closed, "mkv", 0, resetTimestamps...) }, nil},
		{"closed-GOP H.264 in MP4", func() []string { return packetsCut(t, ctx, h264ClosedMP4, "mp4", 0, everyTwoKeyframes...) }, nil},
		{"a first segment alone holding leading pictures", func() []string { return packetsCut(t, ctx, hevcMixed, "mkv", 1, everyTwoKeyframes...) }, nil},
		{"a first segment alone starting between two keyframes",
			func() []string {
				return packetsCut(t, ctx, h264Closed, "mkv", 1, "-segment_frames", "12,48", "-break_non_keyframes", "1")
			}, nil},
		{"a first segment alone cut between two keyframes with -reset_timestamps 1",
			func() []string { return firstSegmentNoTimestampBeforeKeyframe(t, ctx, h264Closed) }, nil},
		{"an MP4 edit list of the first segment hiding the leading pictures of its keyframe alone",
			func() []string {
				// the cut of an input seek on the CRA picture of frame 24 (1.001 s), its edit list
				// hiding the leading pictures of that picture, then the segment of frames 48 on,
				// starting on an IDR picture
				segments := packetsCut(t, ctx, hevcMixedMP4, "mp4", 1, everyTwoKeyframes...)
				first := segments[0] // seg_01.mp4, written over
				concatCutEncode(t, ctx, "", "-ss", "1.001", "-i", hevcMixedMP4, "-map", "0:v", "-c", "copy", "-frames:v", "24", first)
				packets, err := ffmpeg.CountVideoPackets(ctx, ffmpeg.CountVideoPacketsConfig{Path: first})
				if err != nil {
					t.Fatal(err)
				}
				frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: first})
				if err != nil {
					t.Fatal(err)
				}
				if !packets.FirstIsKeyframe || packets.Discarded == 0 || frames.Nb != packets.Packets-packets.Discarded {
					t.Fatalf("the first segment was meant to start on a keyframe and hide packets the decoder drops behind its edit list, got %+v and %d frames: the case is not made", packets, frames.Nb)
				}
				return segments
			}, nil},
		{"an MP4 first segment cut on a CRA picture, holding the samples before it",
			func() []string { return firstSegmentCRAWithSamplesBefore(t, ctx, hevcOpen, hevcClosed) }, nil},
		{"MP4 segments counting their timestamps in different time bases",
			func() []string {
				segments := packetsCut(t, ctx, h264ClosedMP4, "mp4", 0, everyTwoKeyframes...)
				fine := filepath.Join(t.TempDir(), "seg_00.mp4")
				concatCutEncode(t, ctx, "", "-i", segments[0], "-map", "0", "-c", "copy", "-video_track_timescale", "100000", fine)
				if err := os.Rename(fine, segments[0]); err != nil {
					t.Fatal(err)
				}
				return segments
			}, nil},
		{"open-GOP 4:4:4 HEVC, given masters", func() []string { return packetsCut(t, ctx, hevcOpen444, "mkv", 0, everyTwoKeyframes...) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segments := tc.segments()
			_, _, err := probeSegments(ctx, segments)
			if len(tc.refusal) == 0 {
				if err != nil {
					t.Errorf("expected the directory accepted, got %s", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected the directory refused (%q)", tc.refusal)
			}
			for _, want := range tc.refusal {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("expected %q in %q", want, err)
				}
			}
		})
	}

	// mkvmerge's split on the keyframes of closed-GOP H.264
	t.Run("closed-GOP H.264 split by mkvmerge", func(t *testing.T) {
		if _, err := exec.LookPath(mkvtoolnix.MKVMerge()); err != nil {
			t.Skipf("%s not found: %s", mkvtoolnix.MKVMerge(), err)
		}
		dir := t.TempDir()
		if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVMerge(), "-q", "-o", filepath.Join(dir, "seg.mkv"),
			"--split", "timestamps:1.001s,2.002s", h264Closed).CombinedOutput(); err != nil {
			t.Fatalf("mkvmerge: %s\n%s", err, output)
		}
		segments, err := filepath.Glob(filepath.Join(dir, "seg-*.mkv"))
		if err != nil || len(segments) != 3 {
			t.Fatalf("mkvmerge's split gave %v (%v)", segments, err)
		}
		if _, _, err = probeSegments(ctx, segments); err != nil {
			t.Errorf("expected the directory accepted, got %s", err)
		}
	})
}

// TestEncodePreSplitPackets runs encode for real (libx265, --debug, scratch cache and temporary
// directories) on pre-split directories cut from open-GOP HEVC on its keyframes, with and without
// -reset_timestamps 1, from closed-GOP H.264 between two keyframes, a directory whose first segment
// is an MP4 cut by an input seek, its edit list hiding packets the decoder gives frames of, and two
// directories of MP4 segments of closed-GOP H.264, one whose second segment's edit list ends before
// its media, hiding a packet after its last picture (no B-frames: unrefused, the run makes 13
// encodes and fails on "source has 73 frames but encoded output has 72 frames", naming no segment),
// and one whose first segment's does (two B-frames): each is refused before the frames of the
// segments are counted and before any master or encode, the temporary directory of the run gone
// with nothing said of it, and no output, where each ran its whole search and failed on the merge
// of the segments. The same source cut as closed-GOP HEVC completes, and so does closed-GOP H.264
// cut between two keyframes with -reset_timestamps 1, its first segment alone starting on packets
// without a timestamp before its keyframe, which the merge leaves out, and a directory whose first
// segment is an MP4 cut by an input seek on the CRA picture of open-GOP HEVC, its sample table
// holding the samples before that picture, which the merge never gives.
func TestEncodePreSplitPackets(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	clips := t.TempDir()
	hevcOpen := packetsClip(t, ctx, clips, "hevc_open.mkv", "libx265", "-c:v", "libx265", "-x265-params", x265Params("1"))
	hevcClosed := packetsClip(t, ctx, clips, "hevc_closed.mkv", "libx265", "-c:v", "libx265", "-x265-params", x265Params("0"))
	h264Closed := packetsClip(t, ctx, clips, "h264_closed.mkv", "libx264", "-c:v", "libx264", "-g", "24", "-bf", "2",
		"-x264-params", "scenecut=0")
	h264ClosedMP4 := packetsClip(t, ctx, clips, "h264_closed.mp4", "libx264", "-c:v", "libx264", "-g", "24", "-bf", "2",
		"-x264-params", "scenecut=0")
	h264NoBFrames := packetsClip(t, ctx, clips, "h264_no_b_frames.mkv", "libx264", "-c:v", "libx264", "-g", "24", "-bf", "0",
		"-x264-params", "scenecut=0")
	run := func(source string, segments []string) (string, string, error) {
		work := t.TempDir()
		log, err := runSptenc(t, nil, "--"+debugFlagName, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
			"--"+tmpDirFlagName, work, "--"+originalFileFlagName, source, filepath.Dir(segments[0]), filepath.Join(work, "output.mkv"))
		return log, work, err
	}
	for _, tc := range []struct {
		name     string
		source   string
		segments []string
		refusal  string
	}{
		{"open-GOP HEVC", hevcOpen, packetsCut(t, ctx, hevcOpen, "mkv", 0, "-segment_time", "1"),
			"segment seg_01.mkv decodes alone to "},
		{"open-GOP HEVC with -reset_timestamps 1", hevcOpen,
			packetsCut(t, ctx, hevcOpen, "mkv", 0, "-segment_time", "1", "-reset_timestamps", "1"),
			" video packets of segment seg_01.mkv ha"},
		{"H.264 cut between two keyframes", h264Closed,
			packetsCut(t, ctx, h264Closed, "mkv", 0, "-segment_frames", "30", "-break_non_keyframes", "1"),
			"segment seg_01.mkv does not start its video on a keyframe"},
		{"an MP4 edit list hiding packets of the first segment", h264ClosedMP4, firstSegmentEditList(t, ctx, h264ClosedMP4),
			"segment seg_00.mp4 decodes alone to "},
		{"an MP4 edit list hiding a packet after the last picture of a segment after the first", h264NoBFrames,
			segmentsHiddenEnd(t, ctx, h264NoBFrames, 1), "segment seg_01.mp4 holds 1 video packet its MP4 edit list hides after its last picture"},
		{"an MP4 edit list hiding packets after the last picture of the first segment", h264Closed,
			segmentsHiddenEnd(t, ctx, h264Closed, 0), " video packets its MP4 edit list hides after its last picture"},
	} {
		log, work, err := run(tc.source, tc.segments)
		if err == nil {
			t.Fatalf("%s: expected the directory refused, the run completed\n%s", tc.name, log)
		}
		if !strings.Contains(log, tc.refusal) {
			t.Errorf("%s: expected %q in:\n%s", tc.name, tc.refusal, log)
		}
		for _, step := range []string{"Counting the frames of the segments", "Encode with", "Finding optimal QP"} {
			if strings.Contains(log, step) {
				t.Errorf("%s: expected the directory refused before %q, in:\n%s", tc.name, step, log)
			}
		}
		if dirs, globErr := filepath.Glob(filepath.Join(work, "sptenc-*")); globErr != nil || len(dirs) != 0 {
			t.Errorf("%s: nothing was written, expected no temporary directory left, got %v (%v)", tc.name, dirs, globErr)
		}
		if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
			t.Errorf("%s: nothing was written, expected no %q in:\n%s", tc.name, left, log)
		}
		if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr == nil {
			t.Errorf("%s: expected no output", tc.name)
		}
	}
	for _, tc := range []struct {
		name     string
		source   string
		segments []string
	}{
		{"closed-GOP HEVC", hevcClosed, packetsCut(t, ctx, hevcClosed, "mkv", 0, "-segment_time", "1")},
		{"a first segment alone cut between two keyframes with -reset_timestamps 1", h264Closed,
			firstSegmentNoTimestampBeforeKeyframe(t, ctx, h264Closed)},
		{"an MP4 first segment cut on a CRA picture, holding the samples before it", hevcOpen,
			firstSegmentCRAWithSamplesBefore(t, ctx, hevcOpen, hevcClosed)},
	} {
		if log, work, err := run(tc.source, tc.segments); err != nil {
			t.Errorf("%s: expected the encode to complete, got %v\n%s", tc.name, err, log)
		} else if _, statErr := os.Stat(filepath.Join(work, "output.mkv")); statErr != nil {
			t.Errorf("%s: expected an output: %s", tc.name, statErr)
		}
	}
}

// cancelledContext is a context whose Err says the run is cancelled and whose Done never closes:
// the lines ffmpeg prints then reach RuntimeError after the cancellation, as those read while a
// cancel is killing it would.
type cancelledContext struct{ context.Context }

func (cancelledContext) Err() error { return context.Canceled }

// TestProbePreSplitSegmentsCountErrors: the three counts of the frames of segmentsPacketsRefusal
// print each error line of ffmpeg, which the error of a failed count does not hold, and print
// nothing once the run is cancelled. The stand-in ffmpeg (fakeFFmpegCountFailsEnv) prints a line
// and fails the runs holding one argument: -progress, given to every count and here to nothing run
// before the count tried, and pipe:0, given to the count of a stream copy alone, the count of the
// segment as it is running for real before it.
func TestProbePreSplitSegmentsCountErrors(t *testing.T) {
	ctx := context.Background()
	clips := t.TempDir()
	h264ClosedMP4 := packetsClip(t, ctx, clips, "h264_closed.mp4", "libx264", "-c:v", "libx264", "-g", "24", "-bf", "2",
		"-x264-params", "scenecut=0")
	hevcOpen := packetsClip(t, ctx, clips, "hevc_open.mkv", "libx265", "-c:v", "libx265", "-x265-params", x265Params("1"))
	hidden := firstSegmentEditList(t, ctx, h264ClosedMP4)
	leading := packetsCut(t, ctx, hevcOpen, "mkv", 0, "-segment_time", "1")

	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := ffmpeg.FFMPEGBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = binary })
	ffmpeg.FFMPEGBinary = executable

	for _, tc := range []struct {
		name     string
		segments []string
		codec    ffmpeg.CodecName
		argument string
		failure  string // what the error of the count holds
	}{
		{"a first segment alone", hidden, ffmpeg.CodecVideoAVC, "-progress",
			"failed to count the frames of segment seg_00.mp4, which holds video packets an edit list hides: "},
		{"a first segment stream-copied into Matroska", hidden, ffmpeg.CodecVideoAVC, "pipe:0",
			"failed to count the frames of segment seg_00.mp4 stream-copied into Matroska: "},
		{"a segment holding packets before the start of its video", leading, ffmpeg.CodecVideoHEVC, "-progress",
			"failed to count the frames of segment seg_01.mkv, which holds video packets presented before the start of its video: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(fakeFFmpegCountFailsEnv, tc.argument+"\n"+real)
			probe := func(ctx context.Context) (string, error) {
				var out bytes.Buffer
				previous := liveterm.Output
				liveterm.Output = &out
				defer func() { liveterm.Output = previous }()
				err := segmentsPacketsRefusal(ctx, tc.segments, tc.codec, false)
				return out.String(), err
			}
			printed, err := probe(ctx)
			if err == nil || !strings.HasPrefix(err.Error(), tc.failure) {
				t.Errorf("want %q, got %v", tc.failure, err)
			}
			if want := "ERROR: " + fakeFFmpegCountLine + "\n"; !strings.Contains(printed, want) {
				t.Errorf("want the line %q printed, got %q", want, printed)
			}
			printed, err = probe(cancelledContext{ctx})
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Errorf("want the failure of the cancelled count, got %v", err)
			}
			if printed != "" {
				t.Errorf("want nothing printed once the run is cancelled, got %q", printed)
			}
		})
	}
}
