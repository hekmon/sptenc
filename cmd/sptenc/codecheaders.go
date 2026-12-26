package main

import (
	"context"
	"fmt"
	"path/filepath"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/liveprogress/v2"
	"github.com/hekmon/sptenc/ffmpeg"
)

// codecHeadersRefusal compares the codec headers the containers of the given files hold apart from
// their packets (see ffmpeg.CodecHeaders), their video being of the codec given, and returns why a
// stream copy can not merge them, nil when it can: one of them holds other headers than the first,
// and, for H.264 and HEVC, a keyframe of one of them, the first included, does not carry its own
// parameter sets (see ffmpeg.CodecHeaders.InEveryKeyframe). differ tells that files it lets through
// hold other headers all the same. noun is what a file of the directory is called, "file" or
// "segment", and merge what their merge is called. A read ended by the cancellation of the run returns
// its error as it is (see countCancelled).
//
// # WHY A REFUSAL
//
// The merge takes the first file's headers, and nothing told of it: concat wrote wrong pictures with
// status 0. encode on a pre-split directory, whose merge is the reference of the final VMAF, ran its
// whole search, then failed on a frame count mismatch naming no segment where the merge had lost
// frames (FFV1 with other slices, HEVC without wavefronts), and otherwise completed, the output
// right, but tagged with the score of a wrong reference: a fidelity harmonic mean of 1.94 for an
// HEVC segment whose coding tree is 32 among segments at 64 (BENCHMARKS.md, Pre-split segments
// differing in their codec headers).
//
// Rejected:
//   - Every byte of the headers, which refuses the files libx265 encoded at another CRF or QP, or by
//     another of its builds, and H.264 files of other settings: all merge into the right pictures (on
//     their time or refused by concat, see concatReorderRefusal).
//   - Decoding each file whose headers differ alone and after the first one, and comparing the
//     pictures, which would refuse exactly the merges that come out wrong: two decodes of every such
//     file, for a command that decodes none.
//   - Writing the parameter sets into the packets of HEVC files, as the demuxer does for H.264: each
//     file rewritten before the merge, for one codec of those that merge wrong.
//   - A master for each segment, as RGB ones get (see writeSegmentsMasters): the merge would be right,
//     for the disk and the time of a master of the whole video, where the segments of a directory are
//     the scenes of one video made by one tool, and another pixel format is refused for the same
//     reason.
//
// It refuses some files that would merge right, and lets through two kinds that do not (see EDGE
// CASES).
//
// # EDGE CASES
//
//   - Refused though they merge right: FFV1 of -g 1 and of a longer one; HEVC declaring another level,
//     as libx265 does given a -maxrate and hevc_nvenc given another rate control, or another frame
//     rate (libx265 at 60000/1001 and 19001/317, one rate up to Matroska's rounding); HEVC or MPEG-4
//     Part 2 with B-frames before files without; MPEG-4 Part 2 of another aspect ratio, encoded on one
//     thread and on several, written by another version of libavcodec, whose name its headers hold, or
//     at 19001/317 before 60000/1001 fps; and VVC of other settings, whose keyframes carry their
//     parameter sets.
//   - Accepted though they merge wrong: an MPEG-2 file whose sequence headers were taken out of its
//     packets (see ffmpeg.CodecHeadersInPackets), and HEVC files holding the same headers one of which
//     changes its parameter sets inside, as an output of concat merging files that repeat other ones
//     does: the file after it, whose keyframes carry none, is decoded with the last ones. The
//     keyframes are read only where the headers differ, so that files of one set of options, the
//     regular case, cost one ffprobe start each.
//
// # WHAT THE REFUSALS SAY TO DO
//
// Only what was run and seen to merge right, whole and from every keyframe. HEVC files remuxed by
// mkvmerge, which writes the parameter sets before every keyframe. Not H.264 ones: mkvmerge leaves
// their packets as they are, and libx264 repeats its parameter sets with repeat-headers=1. Nor HEVC
// ones of another length size, which mkvmerge keeps.
func codecHeadersRefusal(ctx context.Context, paths []string, codec ffmpeg.CodecName, noun, merge string, debug bool) (differ bool, err error) {
	if len(paths) < 2 {
		return false, nil
	}
	config := func(path string) ffmpeg.CodecHeadersConfig {
		return ffmpeg.CodecHeadersConfig{
			Path: path,
			Debug: func(msg string) {
				if debug {
					fmt.Fprintf(liveprogress.Bypass(), "DEBUG: %s\n", msg)
				}
			},
			RuntimeError: func(err error) { printRuntimeError(ctx, liveprogress.Bypass(), "", err) },
		}
	}
	name := func(path string) string { return shellescape.Quote(filepath.Base(path)) }
	failed := func(path string, err error) (bool, error) {
		if countCancelled(ctx, err) {
			return false, err
		}
		return false, fmt.Errorf("failed to read the codec headers of %s: %w", name(path), err)
	}
	headers := make([]ffmpeg.CodecHeaders, len(paths))
	differs := 0 // the first file whose headers are not the first one's
	for i, path := range paths {
		if headers[i], err = ffmpeg.ReadCodecHeaders(ctx, config(path)); err != nil {
			return failed(path, err)
		}
		if differs == 0 && !headers[i].Same(headers[0]) {
			differs = i
		}
	}
	switch {
	case differs == 0:
		return false, nil
	case ffmpeg.CodecHeadersInPackets(codec):
		return true, nil
	}
	refused := func(i int) string { // the file refused, at the start of the refusal
		if noun == "segment" {
			return "segment " + name(paths[i])
		}
		return name(paths[i])
	}
	again := fmt.Sprintf("encode the %ss again with one encoder and one set of options", noun)
	if !headers[0].ParameterSets() || !headers[differs].ParameterSets() {
		return false, fmt.Errorf("%s holds other %s headers than %s (what its container holds of its encoder's settings, apart from its packets): the %ss of a directory must all hold the same, %s decoding every packet with the first %s's; %s",
			refused(differs), codec, name(paths[0]), noun, merge, noun, again)
	}
	if codec == ffmpeg.CodecVideoHEVC {
		for i := range headers {
			if size, first := headers[i].NALUnitLengthSize(), headers[0].NALUnitLengthSize(); size != first {
				return false, fmt.Errorf("%s gives the lengths of the NAL units of its packets on %d bytes where %s gives them on %d: the %ss of a directory must all give them on as many, %s reading them all as the first %s's; %s",
					refused(i), size, name(paths[0]), first, noun, merge, noun, again)
			}
		}
		again = fmt.Sprintf("remux each %s with mkvmerge, which repeats them at every keyframe, or %s", noun, again)
	} else {
		again += ", or with an encoder that repeats them at every keyframe (libx264's repeat-headers=1)"
	}
	for i, path := range paths {
		without, err := headers[i].InEveryKeyframe(ctx, config(path))
		if err != nil {
			return failed(path, err)
		}
		if without != "" {
			return false, fmt.Errorf("%s holds other %s parameter sets than %s (its encoder's settings, which its container holds apart from its packets), and the keyframe of %s at %s s does not carry its own: the %ss of a directory must all hold the same, or each carry its own at every keyframe, %s decoding with the first %s's the packets that carry none; %s",
				refused(differs), codec, name(paths[0]), name(path), without, noun, merge, noun, again)
		}
	}
	return true, nil
}
