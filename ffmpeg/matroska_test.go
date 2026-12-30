package ffmpeg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The pieces of the small files of these tests: elements, blocks and the units of a keyframe.

func mkvTest(id uint32, bodies ...[]byte) []byte {
	return appendMatroska(nil, id, slices.Concat(bodies...))
}

// mkvTestBlock is the body of a block of track 1 at a time, of flags.
func mkvTestBlock(time byte, flags byte, frame []byte) []byte {
	return append([]byte{0x81, 0, time, flags}, frame...)
}

// mkvTestTracks is the Tracks of a file of one track of codec, more following in its entry.
func mkvTestTracks(codec CodecName, more ...[]byte) []byte {
	private := []byte{0x81, 4, 0x0c, 0}
	if codec == CodecVideoHEVC {
		private = append(append([]byte{1}, make([]byte, 20)...), 0xff, 0) // lengths on 4 bytes, no unit
	}
	return mkvTest(mkvTracks, mkvTest(mkvTrackEntry, append([][]byte{mkvTest(mkvCodecID, []byte(mkvCodecs[codec])), mkvTest(mkvCodecPrivate, private)}, more...)...))
}

// mkvTestFile is a file of the elements given.
func mkvTestFile(elements ...[]byte) []byte {
	return append(mkvTest(mkvEBML, []byte{0x42, 0x82, 0x88}, []byte("matroska")), mkvTest(mkvSegment, elements...)...)
}

// The units of the keyframes of these tests.
var (
	av1TestSequence = []byte{0x0a, 3, 1, 2, 3}
	av1TestPicture  = []byte{0x32, 4, 0x10, 9, 9, 9} // of a keyframe: show_existing_frame 0, frame_type 0
	av1TestOther    = []byte{0x32, 4, 0x30, 9, 9, 9} // of no keyframe
	av1TestMetadata = []byte{0x2a, 3, 4, 7, 0x80}    // metadata of another type
	av1TestZeros    = []byte{0x2a, 6, 1, 0, 0, 0, 0, 0x80}
)

func hevcTestUnits(units ...[]byte) (frame []byte) {
	for _, unit := range units {
		frame = append(binary.BigEndian.AppendUint32(frame, uint32(len(unit))), unit...)
	}
	return
}

// hdrTestStatic are a mastering display and a light level whose messages are known.
func hdrTestStatic() HDRSideData {
	at := func(x, y int64) Chromaticity {
		return Chromaticity{X: big.NewRat(x, 50000), Y: big.NewRat(y, 50000)}
	}
	return HDRSideData{LightLevel: &LightLevel{MaxContent: 1000, MaxAverage: 400},
		MasteringDisplay: &MasteringDisplay{HasPrimaries: true, HasLuminance: true,
			Green: at(13250, 34500), Blue: at(7500, 3000), Red: at(34000, 16000), WhitePoint: at(15635, 16450),
			MaxLuminance: big.NewRat(1000, 1), MinLuminance: big.NewRat(50, 10000)}}
}

// The messages of hdrTestStatic. Those of HEVC are the bytes libx265 wrote for the same values, held by
// TestHEVCKeyframesHDR too, with the byte that keeps the minimum luminance from holding a start code; those of AV1 were
// worked out by hand from the formats of its specification (0.16, 24.8 and 18.14 bits, to the nearest), and
// TestHDRStaticKeepsGoodStreams compares such ones with libsvtav1's.
var (
	hevcTestLight     = []byte{0x4e, 0x01, 144, 4, 0x03, 0xe8, 0x01, 0x90, 0x80}
	hevcTestMastering = []byte{0x4e, 0x01, 137, 24, 0x33, 0xc2, 0x86, 0xc4, 0x1d, 0x4c, 0x0b, 0xb8, 0x84, 0xd0, 0x3e, 0x80,
		0x3d, 0x13, 0x40, 0x42, 0x00, 0x98, 0x96, 0x80, 0x00, 0x00, 0x03, 0x00, 0x32, 0x80}
	av1TestLight     = []byte{0x2a, 6, 1, 0x03, 0xe8, 0x01, 0x90, 0x80}
	av1TestMastering = []byte{0x2a, 26, 2, 0xae, 0x14, 0x51, 0xec, 0x43, 0xd7, 0xb0, 0xa4, 0x26, 0x66, 0x0f, 0x5c,
		0x50, 0x0d, 0x54, 0x39, 0x00, 0x03, 0xe8, 0x00, 0x00, 0x00, 0x00, 0x52, 0x80}
)

// TestHDRStaticUnits compares the units written with known bytes: both kinds, each alone, and a mastering display
// declared in part: zeros for the rest in HEVC, read as not declared, refused in AV1. Values that do not fit their
// field are refused.
func TestHDRStaticUnits(t *testing.T) {
	both := hdrTestStatic()
	light, display := HDRSideData{LightLevel: both.LightLevel}, HDRSideData{MasteringDisplay: both.MasteringDisplay}
	for _, tc := range []struct {
		name      string
		data      HDRSideData
		hevc, av1 [][]byte
	}{
		{"both", both, [][]byte{hevcTestLight, hevcTestMastering}, [][]byte{av1TestLight, av1TestMastering}},
		{"a light level", light, [][]byte{hevcTestLight}, [][]byte{av1TestLight}},
		{"a mastering display", display, [][]byte{hevcTestMastering}, [][]byte{av1TestMastering}},
	} {
		if units, err := hevcStaticUnits(tc.data); err != nil || !slices.EqualFunc(units, tc.hevc, bytes.Equal) {
			t.Errorf("%s: want the SEI units\n%x, got\n%x (%v)", tc.name, tc.hevc, units, err)
		}
		if units, err := av1StaticUnits(tc.data); err != nil || !slices.EqualFunc(units, tc.av1, bytes.Equal) {
			t.Errorf("%s: want the OBUs\n%x, got\n%x (%v)", tc.name, tc.av1, units, err)
		}
	}
	for _, primaries := range []bool{true, false} {
		part := *both.MasteringDisplay
		part.HasPrimaries, part.HasLuminance = primaries, !primaries
		data := HDRSideData{MasteringDisplay: &part}
		units, err := hevcStaticUnits(data)
		if err != nil || len(units) != 1 {
			t.Fatalf("primaries alone %t: want one SEI unit, got %x (%v)", primaries, units, err)
		}
		var read HDRSideData
		if err = readHEVCSEI(removeEmulationPrevention(units[0][2:]), &read); err != nil || !read.MasteringDisplay.Equal(&part) {
			t.Errorf("primaries alone %t: want it read back, got %s (%v)", primaries, read.MasteringDisplay, err)
		}
		if units, err := av1StaticUnits(data); err == nil {
			t.Errorf("primaries alone %t: want no OBU, got %x", primaries, units)
		}
	}
	wide := *both.MasteringDisplay
	wide.Red.X = big.NewRat(2, 1)
	bright := *both.MasteringDisplay
	bright.MaxLuminance = big.NewRat(1<<33, 1)
	for name, data := range map[string]HDRSideData{"a chromaticity of 2": {MasteringDisplay: &wide},
		"2^33 cd/m²": {MasteringDisplay: &bright}, "a light level of 65536": {LightLevel: &LightLevel{MaxContent: 65536}}} {
		if units, err := hevcStaticUnits(data); err == nil {
			t.Errorf("%s: want it refused in HEVC, got %x", name, units)
		}
		if units, err := av1StaticUnits(data); err == nil {
			t.Errorf("%s: want it refused in AV1, got %x", name, units)
		}
	}
}

// TestWriteHDRStatic writes static metadata in small files of both codecs, and reads the whole file written: the units
// in place of the zeros the keyframes held, those of a SimpleBlock and of a BlockGroup, every other unit, block and
// element as it was, the elements about places in the file gone and the checksum of the cluster made again.
func TestWriteHDRStatic(t *testing.T) {
	data := hdrTestStatic()
	buffering, prefix := []byte{0x4e, 1, 0, 1, 7, 0x80}, []byte{0x46, 1, 0x50}
	key, other := []byte{0x26, 1, 5, 6}, []byte{0x02, 1, 8}
	for _, tc := range []struct {
		codec                CodecName
		key, written, others []byte
	}{
		{CodecVideoAV1, slices.Concat(av1TestSequence, av1TestZeros, av1TestMetadata, av1TestPicture),
			slices.Concat(av1TestSequence, av1TestLight, av1TestMastering, av1TestMetadata, av1TestPicture),
			slices.Concat(av1TestZeros, av1TestOther)}, // not a keyframe: left as it is
		{CodecVideoHEVC, hevcTestUnits(prefix, []byte{0x4e, 1, 144, 4, 0, 0, 3, 0, 0, 0x80}, buffering, key),
			hevcTestUnits(prefix, buffering, hevcTestLight, hevcTestMastering, key), hevcTestUnits(other)},
	} {
		t.Run(string(tc.codec), func(t *testing.T) {
			info, tags := mkvTest(mkvInfo, []byte{0x44, 0x89, 0x81, 1}), mkvTest(mkvTags, []byte{1, 2})
			cluster := func(key []byte) []byte {
				return slices.Concat(mkvTest(mkvTimestamp, []byte{5}),
					mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, key)),
					mkvTest(mkvSimpleBlock, mkvTestBlock(1, 0, tc.others)),
					mkvTest(mkvBlockGroup, mkvTest(mkvBlock, mkvTestBlock(2, 0, tc.others)), mkvTest(mkvReferenceBlock, []byte{0xff})),
					mkvTest(mkvBlockGroup, mkvTest(mkvBlock, mkvTestBlock(3, 0, key)), mkvTest(0x9b, []byte{1})))
			}
			was, is := cluster(tc.key), cluster(tc.written)
			path := filepath.Join(t.TempDir(), "encode.mkv")
			file := mkvTestFile(mkvTest(mkvSeekHead, []byte{1, 2, 3}), mkvTest(mkvVoid, make([]byte, 200)), info, mkvTestTracks(tc.codec),
				mkvTest(mkvCluster, mkvTest(mkvCRC32, matroskaCRC(was)), was), mkvTest(mkvCluster, mkvTest(mkvPosition, []byte{9}), was),
				mkvTest(mkvCues, []byte{4}), tags)
			if err := os.WriteFile(path, file, 0o640); err != nil {
				t.Fatal(err)
			}
			keyframes, err := writeHDRStaticMetadata(t.Context(), path, tc.codec, data)
			if err != nil {
				t.Fatal(err)
			}
			if keyframes != 4 {
				t.Errorf("want 4 keyframes, got %d", keyframes)
			}
			elements := slices.Concat(info, mkvTestTracks(tc.codec), mkvTest(mkvCluster, mkvTest(mkvCRC32, matroskaCRC(is)), is), mkvTest(mkvCluster, is), tags)
			want := append(mkvTest(mkvEBML, []byte{0x42, 0x82, 0x88}, []byte("matroska")), 0x18, 0x53, 0x80, 0x67)
			want = append(binary.BigEndian.AppendUint64(want, uint64(len(elements))|1<<56), elements...)
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Errorf("want\n%x, got\n%x (%v)", want, got, err)
			}
			if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
				t.Errorf("want the file alone, got %v", left)
			}
		})
	}
}

// TestHEVCSharedSEIUnit writes in a keyframe whose static metadata share their SEI NAL unit with other messages, as
// those of hevc_vaapi do for a picture with captions (the units of ffmpeg's ff_cbs_sei_add_message, read in 9.0.2; the
// bytes were written for the test): the two messages go, those written take their place, and the others keep their
// bytes and their order in the unit, one of 260 bytes and one of the type 255, both numbers on two bytes,
// and an emulation prevention byte wherever the bytes now side by side need one. The same with the static metadata at
// the end of the unit.
func TestHEVCSharedSEIUnit(t *testing.T) {
	buffering := []byte{0, 3, 7, 0, 0}
	light, captions := []byte{144, 4, 0, 1, 2, 3}, append([]byte{4, 0xff, 5, 0xb5}, bytes.Repeat([]byte{0x42}, 259)...)
	mastering := append([]byte{137, 24}, bytes.Repeat([]byte{0x11}, 24)...)
	other := []byte{0xff, 0, 1, 9}
	key := []byte{0x26, 1, 5, 6}
	units := [][]byte{hevcTestLight, hevcTestMastering}
	for _, tc := range []struct {
		name          string
		unit, written []byte
	}{
		{"among them", slices.Concat([]byte{0x4e, 1}, []byte{0, 3, 7, 0, 0}, light, mastering, captions, other, []byte{0x80}),
			slices.Concat([]byte{0x4e, 1}, buffering, captions, other, []byte{0x80})},
		{"before a message starting with a low byte", slices.Concat([]byte{0x4e, 1}, buffering, mastering, []byte{1, 1, 9, 0x80}),
			slices.Concat([]byte{0x4e, 1}, buffering, []byte{3, 1, 1, 9, 0x80})},
		{"last", slices.Concat([]byte{0x4e, 1}, captions, light, []byte{0x80}), slices.Concat([]byte{0x4e, 1}, captions, []byte{0x80})},
	} {
		got, err := hevcInsertStatic(hevcTestUnits(tc.unit, key), units)
		if want := hevcTestUnits(tc.written, hevcTestLight, hevcTestMastering, key); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: want\n%x, got\n%x (%v)", tc.name, want, got, err)
		}
		if err := checkStatic(hevcTestUnits(tc.unit, key), got, units, hevcSplitStatic); err != nil {
			t.Errorf("%s: read back: %v", tc.name, err)
		}
	}
	lost := hevcTestUnits([]byte{0x4e, 1, 0, 1, 7, 0x80}, hevcTestLight, hevcTestMastering, key)
	if err := checkStatic(hevcTestUnits(slices.Concat([]byte{0x4e, 1, 0, 1, 7}, light, other, []byte{0x80}), key), lost, units, hevcSplitStatic); err == nil {
		t.Error("read back without one of the other messages: want an error")
	}
}

// TestWriteHDRStaticFiles holds what becomes of the files: the mode of the encode is kept (but on Windows, which has
// none), and a file of the caller's beside it, named as the one written for a moment could be, is left alone.
func TestWriteHDRStaticFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encode.mkv")
	file := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}),
		mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, slices.Concat(av1TestSequence, av1TestPicture)))))
	if err := errors.Join(os.WriteFile(path, file, 0o640), os.Chmod(path, 0o640), os.WriteFile(path+".rewrite", []byte("the caller's"), 0o644)); err != nil {
		t.Fatal(err)
	}
	if _, err := writeHDRStaticMetadata(t.Context(), path, CodecVideoAV1, hdrTestStatic()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("want the mode of the file kept, got %s (%v)", info.Mode(), err)
	}
	if got, err := os.ReadFile(path + ".rewrite"); err != nil || string(got) != "the caller's" {
		t.Errorf("want the caller's file as it was, got %q (%v)", got, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 2 {
		t.Errorf("want the two files alone, got %v", left)
	}
}

// TestWriteHDRStaticRefusals gives files it does not know how to write in: each is refused by name, left as it was, and
// nothing is left beside it.
func TestWriteHDRStaticRefusals(t *testing.T) {
	av1Key := slices.Concat(av1TestSequence, av1TestPicture)
	tracks := mkvTestTracks(CodecVideoAV1)
	cluster := func(blocks ...[]byte) []byte {
		return mkvTest(mkvCluster, append([][]byte{mkvTest(mkvTimestamp, []byte{0})}, blocks...)...)
	}
	key := func(frame []byte) []byte { return cluster(mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, frame))) }
	entry := mkvTracksEntry(tracks)
	whole := mkvTestFile(tracks, key(av1Key))
	hevcPrivate := func(record ...byte) []byte {
		return mkvTest(mkvTracks, mkvTest(mkvTrackEntry, mkvTest(mkvCodecID, []byte(mkvCodecs[CodecVideoHEVC])),
			mkvTest(mkvCodecPrivate, append([]byte{1}, make([]byte, 20)...), record)))
	}
	damaged := func(elements ...[]byte) []byte {
		return mkvTest(mkvCluster, append([][]byte{mkvTest(mkvCRC32, []byte{1, 2, 3, 4})}, elements...)...)
	}
	hevcKey := key(hevcTestUnits([]byte{0x26, 1, 5, 6}))
	for _, tc := range []struct {
		name  string
		codec CodecName
		file  []byte
		want  string
	}{
		{"an MP4 file", CodecVideoAV1, []byte("\x00\x00\x00\x20ftypisom0123456789"), "not a Matroska file, the only container"},
		{"a file of another codec", CodecVideoHEVC, whole, `a track of codec "V_AV1"`},
		{"a segment of unknown size", CodecVideoAV1, slices.Concat(mkvTest(mkvEBML), []byte{0x18, 0x53, 0x80, 0x67, 0xff}, tracks), "a segment of unknown size"},
		{"a cluster of unknown size", CodecVideoAV1, mkvTestFile(tracks, []byte{0x1f, 0x43, 0xb6, 0x75, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, key(av1Key)), "of unknown size"},
		{"a file cut short", CodecVideoAV1, whole[:len(whole)-3], "in the file"},
		{"more after the segment", CodecVideoAV1, append(slices.Clone(whole), mkvTest(mkvVoid, []byte{0})...), "in the file"},
		{"two tracks", CodecVideoAV1, mkvTestFile(mkvTest(mkvTracks, entry, entry), key(av1Key)), "several tracks"},
		{"no tracks", CodecVideoAV1, mkvTestFile(key(av1Key), tracks), "a cluster before the tracks"},
		{"a track compressed", CodecVideoAV1, mkvTestFile(mkvTestTracks(CodecVideoAV1, mkvTest(mkvContentEncoded, []byte{0})), key(av1Key)), "compressed or encrypted"},
		{"an element of no known kind", CodecVideoAV1, mkvTestFile(tracks, mkvTest(0x81, []byte{0}), key(av1Key)), "an element 81 in the segment"},
		{"an encrypted block", CodecVideoAV1, mkvTestFile(tracks, cluster(mkvTest(0xaf, []byte{0}))), "an element AF in a cluster"},
		{"a laced block", CodecVideoAV1, mkvTestFile(tracks, cluster(mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x86, av1Key)))), "a laced block"},
		{"a laced block that is no keyframe", CodecVideoAV1, mkvTestFile(tracks, key(av1Key), cluster(mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x02, av1Key)))), "a laced block"},
		{"an empty group", CodecVideoAV1, mkvTestFile(tracks, cluster(mkvTest(mkvBlockGroup, mkvTest(0x9b, []byte{1})))), "a group without a block"},
		{"no keyframe", CodecVideoAV1, mkvTestFile(tracks, cluster(mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0, av1TestOther)))), "no keyframe"},
		{"a keyframe its container does not tell", CodecVideoAV1, mkvTestFile(tracks, key(av1Key), cluster(mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0, av1Key)))),
			"a packet after keyframe 1: a keyframe its container does not tell"},
		{"a keyframe its container does not tell, HEVC", CodecVideoHEVC, mkvTestFile(mkvTestTracks(CodecVideoHEVC), hevcKey,
			cluster(mkvTest(mkvBlockGroup, mkvTest(mkvBlock, mkvTestBlock(0, 0, hevcTestUnits([]byte{0x26, 1, 5, 6}))), mkvTest(mkvReferenceBlock, []byte{0xff})))),
			"a packet after keyframe 1: a keyframe its container does not tell"},
		{"a cluster damaged since its checksum", CodecVideoAV1, mkvTestFile(tracks, key(av1Key), damaged(mkvTest(mkvTimestamp, []byte{0}), mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, av1Key)))),
			"a cluster: "},
		{"a group damaged since its checksum", CodecVideoAV1, mkvTestFile(tracks, cluster(mkvTest(mkvBlockGroup, mkvTest(mkvCRC32, []byte{1, 2, 3, 4}), mkvTest(mkvBlock, mkvTestBlock(0, 0, av1Key))))),
			"a group: "},
		{"a keyframe without its sequence header", CodecVideoAV1, mkvTestFile(tracks, key(av1Key), key(av1TestPicture)), "keyframe 2: no sequence header"},
		{"a keyframe without a picture", CodecVideoAV1, mkvTestFile(tracks, key(av1TestSequence)), "no picture"},
		{"an OBU cut short", CodecVideoAV1, mkvTestFile(tracks, key(av1Key[:len(av1Key)-1])), "an OBU of 4 bytes, 3 left"},
		{"a keyframe without a slice", CodecVideoHEVC, mkvTestFile(mkvTestTracks(CodecVideoHEVC), key(hevcTestUnits([]byte{0x46, 1, 0x50}))), "no slice"},
		{"a NAL unit cut short", CodecVideoHEVC, mkvTestFile(mkvTestTracks(CodecVideoHEVC), key([]byte{0, 0, 0, 9, 0x26, 1})), "a NAL unit of 9 bytes"},
		{"lengths on 2 bytes", CodecVideoHEVC, mkvTestFile(hevcPrivate(0xfd, 0), hevcKey), "lengths of 2 bytes"},
		{"static metadata in the headers", CodecVideoHEVC, mkvTestFile(hevcPrivate(slices.Concat([]byte{0xff, 1, 39, 0, 1, 0, byte(len(hevcTestLight))}, hevcTestLight)...), hevcKey),
			"in the headers of the track"},
	} {
		path := filepath.Join(t.TempDir(), "encode.mkv")
		if err := os.WriteFile(path, tc.file, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := writeHDRStaticMetadata(t.Context(), path, tc.codec, hdrTestStatic()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want a refusal saying %q, got %v", tc.name, tc.want, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, tc.file) {
			t.Errorf("%s: the file is another one (%v)", tc.name, err)
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
			t.Errorf("%s: want the file alone, got %v", tc.name, left)
		}
	}
}

// mkvTracksEntry gives the entries of a Tracks element, its head left out.
func mkvTracksEntry(tracks []byte) (entry []byte) {
	_ = eachMatroska(tracks, func(_ uint32, _ int, body []byte) error { entry = body; return nil })
	return
}

// TestCheckMatroskaKeyframes reads back files that differ from the one they were made from by more than the units
// added: a byte of a picture, a time, a flag, a block, an element, a checksum. Each is found.
func TestCheckMatroskaKeyframes(t *testing.T) {
	key, other := slices.Concat(av1TestSequence, av1TestPicture), av1TestOther
	written := slices.Concat(av1TestSequence, av1TestLight, av1TestPicture)
	file := func(tags []byte, blocks ...[]byte) []byte {
		return mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, append([][]byte{mkvTest(mkvTimestamp, []byte{0})}, blocks...)...), mkvTest(mkvTags, tags))
	}
	block := func(time, flags byte, frame []byte) []byte {
		return mkvTest(mkvSimpleBlock, mkvTestBlock(time, flags, frame))
	}
	changed := func(frame []byte) []byte { frame = slices.Clone(frame); frame[len(frame)-1]++; return frame }
	was := file([]byte{1}, block(0, 0x80, key), block(1, 0, other))
	good := []([]byte){block(0, 0x80, written), block(1, 0, other)}
	sum := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvCRC32, []byte{1, 2, 3, 4}), mkvTest(mkvTimestamp, []byte{0}), good[0], good[1]), mkvTest(mkvTags, []byte{1}))
	units := [][]byte{av1TestLight}
	for _, tc := range []struct {
		name string
		file []byte
		want string // empty: the file is right
	}{
		{"right", file([]byte{1}, good...), ""},
		{"not written", was, "its static metadata are not those written"},
		{"another keyframe", file([]byte{1}, block(0, 0x80, changed(written)), good[1]), "its units beside the static metadata are others"},
		{"another picture", file([]byte{1}, good[0], block(1, 0, changed(other))), "is another one"},
		{"another time", file([]byte{1}, block(2, 0x80, written), good[1]), "is another one"},
		{"another flag", file([]byte{1}, good[0], block(1, 0x80, other)), "is another one"},
		{"a block less", file([]byte{1}, good[0]), "a cluster of 2 elements where it had 3"},
		{"other tags", file([]byte{2}, good...), "the element 1254C367 is another one"},
		{"a wrong checksum", sum, "a cluster: "},
	} {
		dir := t.TempDir()
		path, beside := filepath.Join(dir, "was.mkv"), filepath.Join(dir, "is.mkv")
		if err := errors.Join(os.WriteFile(path, was, 0o644), os.WriteFile(beside, tc.file, 0o644)); err != nil {
			t.Fatal(err)
		}
		err := checkMatroskaKeyframes(t.Context(), path, beside, 1, matroskaRewrite{Codec: CodecVideoAV1,
			Check: func(was, written []byte) error { return checkStatic(was, written, units, av1SplitStatic) }})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.want, err)
		}
	}
}

// TestWriteHDRStaticCancelled stops the writing: its cancellation is returned, the file is as it was, nothing is beside it.
func TestWriteHDRStaticCancelled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encode.mkv")
	file := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}),
		mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, slices.Concat(av1TestSequence, av1TestPicture)))))
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := writeHDRStaticMetadata(ctx, path, CodecVideoAV1, hdrTestStatic()); !errors.Is(err, context.Canceled) {
		t.Errorf("want the cancellation, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, file) {
		t.Errorf("the file is another one (%v)", err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("want the file alone, got %v", left)
	}
}

// TestRewriteMatroskaKeyframesReadBack rewrites a file whose reading back finds a keyframe wrong: the error says so,
// the file is as it was, nothing is beside it.
func TestRewriteMatroskaKeyframesReadBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encode.mkv")
	file := mkvTestFile(mkvTestTracks(CodecVideoAV1), mkvTest(mkvCluster, mkvTest(mkvTimestamp, []byte{0}), mkvTest(mkvSimpleBlock, mkvTestBlock(0, 0x80, av1TestPicture))))
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	wrong := errors.New("not what was written")
	if _, err := rewriteMatroskaKeyframes(t.Context(), path, matroskaRewrite{Codec: CodecVideoAV1,
		Private: func([]byte) error { return nil },
		Frame:   func(frame []byte) ([]byte, error) { return append([]byte{0x12, 0}, frame...), nil },
		Other:   av1NoKeyframe,
		Check:   func(was, written []byte) error { return wrong }}); !errors.Is(err, wrong) || !strings.Contains(err.Error(), "read back") {
		t.Errorf("want the error of the reading back, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, file) {
		t.Errorf("the file is another one (%v)", err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("want the file alone, got %v", left)
	}
}
