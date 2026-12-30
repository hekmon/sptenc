package ffmpeg

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestCorrectAV1TrackHeader corrects small files: the sequence header of the first keyframe takes the place of the
// track's, whether the tracks have a checksum or not, every other byte as it was. A file whose headers are the same,
// one of another container, and those it can not correct are left as they are, the last ones with a line.
func TestCorrectAV1TrackHeader(t *testing.T) {
	tracks := func(sum bool, headers ...byte) []byte {
		entry := mkvTest(mkvTrackEntry, mkvTest(mkvCodecID, []byte("V_AV1")), mkvTest(mkvCodecPrivate, []byte{0x81, 4, 0x0c, 0}, headers))
		if sum {
			entry = append(mkvTest(mkvCRC32, matroskaCRC(entry)), entry...)
		}
		return mkvTest(mkvTracks, entry)
	}
	cluster := func(flags byte, frames ...[]byte) []byte {
		blocks := [][]byte{mkvTest(mkvTimestamp, []byte{0})}
		for i, frame := range frames {
			blocks = append(blocks, mkvTest(mkvSimpleBlock, mkvTestBlock(byte(i), flags, frame)))
		}
		return mkvTest(mkvCluster, blocks...)
	}
	key := slices.Concat(av1TestSequence, av1TestPicture)
	clusters := slices.Concat(cluster(0x80, key), cluster(0, av1TestOther))
	info := mkvTest(mkvInfo, []byte{1, 2})
	was := []byte{0x0a, 3, 1, 0, 0}
	badSum := tracks(true, was...)
	badSum[bytes.IndexByte(badSum, mkvCRC32)+2]++
	for _, tc := range []struct {
		name       string
		file, want []byte // want nil: as it was
		said       string // empty: nothing
	}{
		{"another header", mkvTestFile(info, tracks(false, was...), clusters), mkvTestFile(info, tracks(false, av1TestSequence...), clusters), ""},
		{"another header, a checksum", mkvTestFile(info, tracks(true, was...), clusters), mkvTestFile(info, tracks(true, av1TestSequence...), clusters), ""},
		{"the same header", mkvTestFile(info, tracks(true, av1TestSequence...), clusters), nil, ""},
		{"another container", []byte("\x00\x00\x00\x20ftypisom0123456789"), nil, ""},
		{"a longer header", mkvTestFile(info, tracks(true, 0x0a, 4, 1, 0, 0, 0), clusters), nil, "of 4 bytes in the track, of 3 in the stream"},
		{"no header in the track", mkvTestFile(info, tracks(true), clusters), nil, "the headers of the track: no sequence header"},
		{"two headers in the track", mkvTestFile(info, tracks(true, slices.Concat(was, was)...), clusters), nil, "the headers of the track: several sequence headers"},
		{"two headers in the keyframe", mkvTestFile(info, tracks(true, was...), cluster(0x80, slices.Concat(av1TestSequence, key))), nil, "the first keyframe: several sequence headers"},
		{"a configuration of another version", mkvTestFile(info, bytes.Replace(tracks(false, was...), []byte{0x81, 4, 0x0c, 0}, []byte{0x82, 4, 0x0c, 0}, 1), clusters), nil,
			"not an AV1 configuration of version 1"},
		{"no header in the keyframe", mkvTestFile(info, tracks(true, was...), cluster(0x80, av1TestPicture)), nil, "the first keyframe: no sequence header"},
		{"a wrong checksum", mkvTestFile(info, badSum, clusters), nil, "checksum is wrong"},
		{"no keyframe", mkvTestFile(info, tracks(true, was...), cluster(0, av1TestPicture)), nil, "no keyframe"},
		{"a file cut short", mkvTestFile(info, tracks(true, was...), clusters)[:40], nil, "in the file"},
	} {
		path := filepath.Join(t.TempDir(), "encode.mkv")
		if err := os.WriteFile(path, tc.file, 0o644); err != nil {
			t.Fatal(err)
		}
		var said []error
		if err := correctAV1TrackHeader(path, func(err error) { said = append(said, err) }); err != nil {
			t.Errorf("%s: %s", tc.name, err)
		}
		want := tc.want
		if want == nil {
			want = tc.file
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: want\n%x, got\n%x (%v)", tc.name, want, got, err)
		}
		if tc.said == "" && len(said) > 0 || tc.said != "" && (len(said) != 1 || !strings.Contains(errors.Join(said...).Error(), tc.said)) {
			t.Errorf("%s: want %q said, got %v", tc.name, tc.said, said)
		}
	}
}

// TestCorrectAV1TrackHeaderNotWritten gives a file to correct that can not be written, being read only: unlike a file it
// can not read, it is an error, a write cut short leaving a track no one knows.
func TestCorrectAV1TrackHeaderNotWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encode.mkv")
	private := []byte{0x81, 4, 0x0c, 0, 0x0a, 3, 1, 0, 0}
	file := mkvTestFile(mkvTest(mkvTracks, mkvTest(mkvTrackEntry, mkvTest(mkvCodecID, []byte("V_AV1")), mkvTest(mkvCodecPrivate, private))),
		mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}), mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, slices.Concat(av1TestSequence, av1TestPicture)))))
	if err := os.WriteFile(path, file, 0o444); err != nil {
		t.Fatal(err)
	}
	if opened, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		opened.Close()
		t.Skip("this user writes in a file that is read only")
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) }) // Windows removes no file that is read only
	if err := correctAV1TrackHeader(path, func(err error) { t.Errorf("want nothing said, got %v", err) }); !errors.Is(err, os.ErrPermission) {
		t.Errorf("want the write refused, got %v", err)
	}
}

// TestSVTAV1TrackHeader compares, with ffmpeg's trace_headers, the sequence header in the track of a libsvtav1 encode
// with the one of its stream: the same with sptenc's function. The same command without the correction tells
// whether SVT-AV1 still needs it: where its two headers are the same, that part is skipped, saying so. The packets and
// the pictures are those of that command. Skipped without ffmpeg, ffprobe, FFV1 or libsvtav1.
func TestSVTAV1TrackHeader(t *testing.T) {
	hevcColorsEncoders(t, t.Context(), "ffv1", AV1EncoderSVTAV1)
	dir := t.TempDir()
	input, output, alone := filepath.Join(dir, "input.mkv"), filepath.Join(dir, "encode.mkv"), filepath.Join(dir, "alone.mkv")
	hdrClipFFmpeg(t, t.Context(), "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24,format=yuv420p10le", "-frames:v", "12", "-c:v", "ffv1", input)
	var said []error
	if err := AV1SVTAV1EncodeQP(t.Context(), AV1SVTAV1EncodeQPConfig{Input: input, Output: output, Quantization: 35, FromZero: true,
		RuntimeError: func(err error) { said = append(said, err) }}); err != nil {
		t.Fatal(err)
	}
	if len(said) > 0 {
		t.Errorf("want nothing said, got %v", said)
	}
	hdrClipFFmpeg(t, t.Context(), "-i", input, "-map", "0:V:0", "-vf", encodeTimestamps(true), "-c:v", "libsvtav1", "-pix_fmt", "yuv420p10le",
		"-preset", "3", "-qp", "35", "-fps_mode", "passthrough", "-max_interleave_delta", "0", alone)
	// the fields of each sequence header, the track's first, as the filter prints them
	headers := func(path string) (headers []string) {
		trace, err := exec.CommandContext(t.Context(), FFMPEGBinary, "-nostdin", "-i", path, "-c", "copy", "-bsf:v", "trace_headers", "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("%s\n%s", err, trace)
		}
		inside := false
		for line := range strings.Lines(string(trace)) {
			_, field, found := strings.Cut(line, "] ")
			if !found {
				continue
			}
			field = strings.TrimSpace(field)
			// the name of a header or of a unit has no value
			if !strings.Contains(field, " = ") {
				if inside = field == "Sequence Header"; inside {
					headers = append(headers, "")
				}
				continue
			}
			if inside {
				_, field, _ = strings.Cut(field, " ") // its place in the unit
				headers[len(headers)-1] += strings.TrimSpace(field) + "\n"
			}
		}
		return
	}
	corrected, left := headers(output), headers(alone)
	if len(corrected) != 2 || len(left) != 2 || !strings.Contains(corrected[0], "enable_cdef") {
		t.Fatalf("want two sequence headers in each file, got %q and %q", corrected, left)
	}
	if corrected[0] != corrected[1] {
		t.Errorf("want the header of the stream in the track\n%s, got\n%s", corrected[1], corrected[0])
	}
	packets, pictures := hdrStaticPackets(t, output)
	alonePackets, alonePictures := hdrStaticPackets(t, alone)
	if packets != alonePackets || pictures != alonePictures {
		t.Errorf("want the packets and the pictures of the encoder, got others")
	}
	if was, is := fileSize(t, alone), fileSize(t, output); was != is {
		t.Errorf("want a file of %d bytes, got %d", was, is)
	}
	t.Run("the encoder alone", func(t *testing.T) {
		if left[0] == left[1] {
			t.Skip("SVT-AV1 gives the track the sequence header of its stream by itself: what sptenc writes there is of no use with this ffmpeg " +
				"(ffmpeg/README.md, The sequence header of an AV1 track, says what to remove once it is so everywhere)")
		}
	})
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
