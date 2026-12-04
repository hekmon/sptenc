package ffmpeg

import (
	"fmt"
	"strings"
	"time"
)

// Scene represents a detected scene boundary: where the new scene starts and its detection score.
//
// # WHY A FRAME INDEX ON TOP OF A TIME
//
// A boundary used to be a time only, and the video was cut at that time. It is wrong as soon as
// detection and cut do not run on the same file, which is the case of encode: scenes are detected
// on the original file (to benefit from hardware decoding) while the cut is done on the lossless
// master. These two files do not share the same timeline:
//   - the master only holds the video stream, so ffmpeg makes it start at 0. In the original file
//     the video stream can start after the audio (usual with MP4 or TS sources): every cut was
//     then late by that offset, a constant number of frames.
//   - the master is a Matroska file, its timestamps are rounded to the millisecond. Times
//     reported by the detection were rounded to the millisecond too, but not from the same value
//     when the original file was not a Matroska one: both rounding disagreed often enough to push
//     a cut to the next frame (about one cut out of two on a 23.976 fps MP4 source).
//
// Nothing fails when it happens, frame counts still match: a segment simply ends with the first
// frames of the next scene, which pays the scene change twice (once within the segment, once as
// the first frame of the next one) and encodes these frames with the QP of the wrong scene.
//
// Aligning the two timelines (time of the first video frame subtracted from the detection) was
// tried: the offset goes away, not the rounding. A tolerance on the cut time would hide it but
// has to be tuned against the frame rate. Frames do not have any of these issues: the Nth frame
// out of the decoder is the Nth frame of the master, whatever the containers and their timestamps.
// So Frame is what cuts (see Segment), Start is only there to be printed.
type Scene struct {
	Frame int           // index (from 0) of the first frame of the new scene, which is also the number of frames before it
	Start time.Duration // time of that frame since the first frame of the video stream
	Score float64
}

const (
	// the lines the metadata filter prints for each frame (see CountFrames)
	metadataMarker   = "Parsed_metadata_"
	metadataFrameKey = "frame:"
	// what ffmpeg logs when a frame does not have the properties the graph was built with
	// (-reinit_filter 0), the graph's first then the frame's:
	//	[graph -1 input from stream 0:0] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 160 h: 120 fmt: 0 csp: bt709 range: tv alpha: unspecified pts_time: 0.583333
	graphPropertiesMarker = "filter context - "
	framePropertiesMarker = "incoming frame - "
)

// pictureChange returns an error when a line of ffmpeg reporting a frame whose properties are
// not the graph's (see graphPropertiesMarker) gives it another picture size or pixel format, or
// another range, or another matrix where the graph's first frame declared one, or when it can not
// be read: see WHY A CHANGE OF PICTURE SIZE, PIXEL FORMAT, RANGE OR MATRIX IS REFUSED in
// FeedFrames. A matrix appearing where the first frame declared none is not one, nor a change
// between BT.601's two labels. A line that does not give the range and the matrix can not rule a
// change out, and fails like an unreadable one.
func pictureChange(line string) error {
	_, after, _ := strings.Cut(line, graphPropertiesMarker)
	graphProperties, frameProperties, _ := strings.Cut(after, framePropertiesMarker)
	type properties struct{ size, format, matrix, colorRange string }
	read := func(text string) (p properties, ok bool) {
		var w, h string
		fields := strings.Fields(text)
		for i := 0; i+1 < len(fields); i++ {
			value := strings.TrimSuffix(fields[i+1], ",")
			switch fields[i] {
			case "w:":
				w = value
			case "h:":
				h = value
			case "fmt:":
				p.format = value
			case "csp:":
				p.matrix = value
			case "range:":
				p.colorRange = value
			}
		}
		p.size = w + "x" + h
		// ffmpeg reads a missing range as limited (see declaredRange)
		if p.colorRange == "unknown" {
			p.colorRange = "tv"
		}
		return p, w != "" && h != "" && p.format != "" && p.matrix != "" && p.colorRange != ""
	}
	graph, graphOK := read(graphProperties)
	frame, frameOK := read(frameProperties)
	if !graphOK || !frameOK {
		return fmt.Errorf("can not tell what changes mid-stream in the video: %s", line)
	}
	if graph.size != frame.size || graph.format != frame.format {
		return fmt.Errorf("the video changes its picture size or pixel format mid-stream (%s to %s): the master converts such frames and the final VMAF refuses the source, which it would do only once every segment is encoded: %s",
			graph.size, frame.size, line)
	}
	bt601 := func(matrix string) bool { return matrix == "smpte170m" || matrix == "bt470bg" }
	var change string
	switch {
	case graph.colorRange != frame.colorRange:
		change = "range (" + graph.colorRange + " to " + frame.colorRange + ")"
	case graph.matrix != "unknown" && graph.matrix != frame.matrix && !(bt601(graph.matrix) && bt601(frame.matrix)):
		change = "matrix (" + graph.matrix + " to " + frame.matrix + ")"
	default:
		return nil
	}
	return fmt.Errorf("the video changes its %s mid-stream: scene detection reads it, but the master converts such frames and the final VMAF refuses the source, which it would do only once every segment is encoded: %s",
		change, line)
}
