package ffmpeg

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

/*
 * The sequence header in the track of a libsvtav1 encode
 *
 * SVT-AV1 gives ffmpeg, for the track of the file (CodecPrivate), a sequence header written before it has chosen its
 * coding tools: some that the pictures use are declared off in it. Matroska's mapping of AV1 wants the one of the
 * stream, which sptenc puts there. Why SVT-AV1 does it, the versions it was seen with, a command telling whether it
 * still does and what to remove once it does not: ffmpeg/README.md, The sequence header of an AV1 track.
 */

// av1TrackHeader is the correction of the Tracks element of a file: its body, and where it is in the file.
type av1TrackHeader struct {
	tracks []byte
	at     int64
}

// readAV1TrackHeader compares the sequence header in the track of an AV1 Matroska file with the one of its first
// keyframe, and returns the correction of the track, nil where the two are the same and for a file that is not a
// Matroska one. Nothing is written. The header of the stream must be as long as the other one: the file is corrected
// in place, every element keeping its size, but for the checksum of the tracks.
func readAV1TrackHeader(path string) (*av1TrackHeader, error) {
	file, err := openMatroska(path)
	if errors.Is(err, errNotMatroska) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.close()
	var track *av1TrackHeader
	var declared []byte // the payload of the track's sequence header, a slice of the tracks
	for {
		id, body, err := file.next()
		if err == io.EOF {
			return nil, errors.New("no keyframe")
		}
		if err != nil {
			return nil, err
		}
		switch id {
		case mkvTracks:
			private, _, err := matroskaVideoTrack(body, CodecVideoAV1)
			if err != nil {
				return nil, err
			}
			if len(private) < 4 || private[0] != 0x81 { // av1C: a marker and version 1, three bytes, then its OBUs
				return nil, errors.New("a track whose headers are not an AV1 configuration of version 1")
			}
			if declared, err = av1SequenceHeader(private[4:]); err != nil {
				return nil, fmt.Errorf("the headers of the track: %w", err)
			}
			track = &av1TrackHeader{tracks: body, at: file.at - int64(len(body))}
		case mkvCluster:
			if track == nil {
				return nil, errors.New("a cluster before the tracks")
			}
			var keyframe []byte
			if err = eachMatroskaFrame(body, func(_ uint32, _ []byte, block *matroskaBlock, _ func([]byte) []byte) error {
				if block != nil && block.keyframe && keyframe == nil {
					keyframe = block.frame
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if keyframe == nil {
				continue
			}
			header, err := av1SequenceHeader(keyframe)
			if err != nil {
				return nil, fmt.Errorf("the first keyframe: %w", err)
			}
			if bytes.Equal(header, declared) {
				return nil, nil
			}
			if len(header) != len(declared) {
				return nil, fmt.Errorf("a sequence header of %d bytes in the track, of %d in the stream", len(declared), len(header))
			}
			// a checksum (CRC-32) comes first: its ID, its size, 4 bytes
			summed := len(track.tracks) > 6 && track.tracks[0] == mkvCRC32 && track.tracks[1] == 0x84
			if summed && !bytes.Equal(track.tracks[2:6], matroskaCRC(track.tracks[6:])) {
				return nil, errors.New("tracks whose checksum is wrong")
			}
			copy(declared, header)
			if summed {
				copy(track.tracks[2:6], matroskaCRC(track.tracks[6:]))
			}
			return track, nil
		}
	}
}

// av1SequenceHeader gives the payload of the only sequence header among OBUs.
func av1SequenceHeader(obus []byte) (header []byte, err error) {
	units, err := cutAV1Units(obus)
	if err != nil {
		return nil, err
	}
	for _, unit := range units {
		if unit.obuType != obuSequenceHeader {
			continue
		}
		if header != nil {
			return nil, errors.New("several sequence headers")
		}
		header = unit.payload
	}
	if len(header) == 0 {
		return nil, errors.New("no sequence header")
	}
	return header, nil
}

// write puts the correction in the file it was read from, in one write.
func (track av1TrackHeader) write(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteAt(track.tracks, track.at)
	return errors.Join(err, file.Close())
}

// correctAV1TrackHeader puts the sequence header of the stream in the track of an encode. An encode it can not
// compare or correct is kept as it is and runtimeError told of it: every keyframe holds the right header, and no
// decoder run reads the other. A write that fails is an error, the file being in an unknown state.
func correctAV1TrackHeader(path string, runtimeError func(err error)) error {
	track, err := readAV1TrackHeader(path)
	if err != nil {
		if runtimeError != nil {
			runtimeError(fmt.Errorf("the sequence header in the track of %s is left as the encoder wrote it: %w", path, err))
		}
		return nil
	}
	if track == nil {
		return nil
	}
	if err = track.write(path); err != nil {
		return fmt.Errorf("failed to write the sequence header in the track of %s: %w", path, err)
	}
	return nil
}
