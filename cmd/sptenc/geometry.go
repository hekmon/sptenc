package main

import (
	"fmt"
	"strings"

	"github.com/hekmon/sptenc/ffmpeg"
)

// geometryDifference compares what ffmpeg makes of the pictures of two videos for the crop and the rotation their
// containers declare. It returns the property that differs ("crop" or "rotation") and what each declares, as a sentence
// says it, nothing when the pictures come out alike: other numbers can crop the same pictures (see
// ffmpeg.FFProbeBinaryStream.AppliedCropping and Orientation).
//
// # WHY FILES THAT GO TOGETHER ARE COMPARED ON THEM
//
// A stream copy joining files declares the first one's crop and rotation for all, and neither is in the packets: the pictures
// of the others are cropped as they should not be, or shown turned (BENCHMARKS.md, Files declaring another crop or rotation).
func geometryDifference(video, first *ffmpeg.FFProbeBinaryStream) (property, declared, firstDeclared string) {
	switch {
	case video.AppliedCropping() != first.AppliedCropping():
		return "crop", describeCrop(video.Cropping()), describeCrop(first.Cropping())
	case video.Orientation() != first.Orientation():
		return "rotation", video.Orientation().String(), first.Orientation().String()
	}
	return
}

// describeCrop says the crop a container declares, as a sentence says it.
func describeCrop(crop ffmpeg.FFProbeCropping) string {
	var sides []string
	for _, side := range []struct {
		pixels int
		name   string
	}{{crop.Left, "left"}, {crop.Right, "right"}, {crop.Top, "top"}, {crop.Bottom, "bottom"}} {
		if side.pixels != 0 {
			sides = append(sides, fmt.Sprintf("%s %d", side.name, side.pixels))
		}
	}
	if len(sides) == 0 {
		return "no crop"
	}
	return "a crop (" + strings.Join(sides, ", ") + ")"
}

// originalGeometryWarning says that the original file of a directory declares another crop or rotation than its segments,
// nothing when the pictures are the same or when that can not be told. The output has the pictures of the segments, as they
// declare them, and the original gives it neither.
//
// # WHY A WARNING
//
// As for the other properties of the original, which can be another version of the content (see checkSegmentsFrames).
//
// # WHAT IS NOT A DIFFERENCE
//
// Segments decoded from the original, as the masters of split are, hold its pictures already cropped and turned, and declare
// neither. They are told by their size, or where a crop or a rotation leaves the size as it was, by their codec: a stream
// copy keeps the original's. Segments of any other size, as those of an upscaler, tell nothing.
func originalGeometryWarning(original, segment *ffmpeg.FFProbeBinaryStream) string {
	if original == nil || segment == nil || segment.Width != original.Width || segment.Height != original.Height {
		return ""
	}
	property, segments, originals := geometryDifference(segment, original)
	if property == "" {
		return ""
	}
	unless := ""
	if width, height := original.DecodedSize(); width == segment.Width && height == segment.Height &&
		segment.Cropping() == (ffmpeg.FFProbeCropping{}) && segment.Orientation() == ffmpeg.OrientationNone {
		if segment.CodecName != original.CodecName {
			return ""
		}
		unless = ", unless it was applied to their pictures when they were made"
	}
	return fmt.Sprintf("WARNING: the original file declares %s, the segments %s: the output shows the pictures of the segments as they declare them, not as the original does%s. Nothing has been encoded yet.",
		originals, segments, unless)
}
