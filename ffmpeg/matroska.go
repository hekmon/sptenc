package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

/*
 * Matroska files, read and written by sptenc itself
 *
 * What no option nor bitstream filter of ffmpeg writes in an encode, sptenc writes in the Matroska file
 * ffmpeg made of it. The files are those of the encoder functions: one video track, every size known, no
 * lacing. Anything else is refused by name: a file taken for what it is not would be damaged without a word.
 *
 * WHY NOT A PROGRAM: ffmpeg would mux the packets again from a raw stream, which has no timestamps, and
 * mkvmerge given an IVF file of an AV1 encode changed its packets and their times. Here every packet is copied
 * with its head, times and flags included.
 *
 * WHY NO LIBRARY: the whole of what is needed is here, and the module has no other use for one.
 */

// The elements of a Matroska file this file names (RFC 9559, RFC 8794).
const (
	mkvEBML           = 0x1A45DFA3
	mkvSegment        = 0x18538067
	mkvSeekHead       = 0x114D9B74
	mkvInfo           = 0x1549A966
	mkvTracks         = 0x1654AE6B
	mkvTrackEntry     = 0xAE
	mkvCodecID        = 0x86
	mkvCodecPrivate   = 0x63A2
	mkvContentEncoded = 0x6D80 // ContentEncodings: blocks compressed or encrypted
	mkvCluster        = 0x1F43B675
	mkvTimestamp      = 0xE7
	mkvPosition       = 0xA7
	mkvPrevSize       = 0xAB
	mkvSimpleBlock    = 0xA3
	mkvBlockGroup     = 0xA0
	mkvBlock          = 0xA1
	mkvReferenceBlock = 0xFB
	mkvCues           = 0x1C53BB6B
	mkvTags           = 0x1254C367
	mkvChapters       = 0x1043A770
	mkvAttachments    = 0x1941A469
	mkvVoid           = 0xEC
	mkvCRC32          = 0xBF
)

// mkvCodecs are the codecs of sptenc's encodes as Matroska names them.
var mkvCodecs = map[CodecName]string{CodecVideoAV1: "V_AV1", CodecVideoHEVC: "V_MPEGH/ISO/HEVC"}

// errNotMatroska tells a file that is not a Matroska one: an encode asked in another container.
var errNotMatroska = errors.New("not a Matroska file")

// matroskaReader reads a Matroska file element by element, those of its segment (its level 1), each held whole in
// memory: ffmpeg cuts the clusters at a few seconds and a few MB.
type matroskaReader struct {
	file *os.File
	r    *bufio.Reader
	head []byte // the EBML header, whole
	at   int64  // where the next element is in the file
	end  int64  // where the segment ends
}

// openMatroska opens a file and reads it up to the first element of its segment, which must have a size and end the
// file.
func openMatroska(path string) (m *matroskaReader, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			file.Close()
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	m = &matroskaReader{file: file, r: bufio.NewReaderSize(file, 1<<20), end: info.Size()}
	if start, _ := m.r.Peek(4); !bytes.Equal(start, binary.BigEndian.AppendUint32(nil, mkvEBML)) {
		return nil, errNotMatroska
	}
	_, body, err := m.next()
	if err != nil {
		return nil, fmt.Errorf("the EBML header: %w", err)
	}
	m.head = appendMatroska(nil, mkvEBML, body)
	id, size, n, err := readMatroskaHead(m.r)
	if err != nil {
		return nil, fmt.Errorf("the head of the segment: %w", err)
	}
	m.at += int64(n)
	if id != mkvSegment {
		return nil, fmt.Errorf("an element %X where the segment is expected", id)
	}
	if size < 0 {
		return nil, errors.New("a segment of unknown size")
	}
	if size != m.end-m.at {
		return nil, fmt.Errorf("a segment of %d bytes, %d in the file", size, m.end-m.at)
	}
	return m, nil
}

// next reads the next element whole, io.EOF after the last one.
func (m *matroskaReader) next() (id uint32, body []byte, err error) {
	if m.at == m.end {
		return 0, nil, io.EOF
	}
	id, size, n, err := readMatroskaHead(m.r)
	if err != nil {
		return 0, nil, fmt.Errorf("the element at byte %d: %w", m.at, err)
	}
	if size < 0 {
		return 0, nil, fmt.Errorf("an element %X of unknown size at byte %d", id, m.at)
	}
	if size > m.end-m.at-int64(n) {
		return 0, nil, fmt.Errorf("an element %X of %d bytes at byte %d, %d left", id, size, m.at, m.end-m.at-int64(n))
	}
	body = make([]byte, size)
	if _, err = io.ReadFull(m.r, body); err != nil {
		return 0, nil, fmt.Errorf("the element %X at byte %d: %w", id, m.at, err)
	}
	m.at += int64(n) + size
	return id, body, nil
}

func (m *matroskaReader) close() error { return m.file.Close() }

// readMatroskaHead reads the head of an element: its ID, marker bits kept, its size, -1 for an unknown one, and how
// many bytes they take.
func readMatroskaHead(r io.ByteReader) (id uint32, size int64, n int, err error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, unexpectedEnd(err)
	}
	length := vintLength(first)
	if length > 4 {
		return 0, 0, 0, fmt.Errorf("no element ID starts with %#x", first)
	}
	id = uint32(first)
	for range length - 1 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, unexpectedEnd(err)
		}
		id = id<<8 | uint32(b)
	}
	n = length
	if first, err = r.ReadByte(); err != nil {
		return 0, 0, 0, unexpectedEnd(err)
	}
	if length = vintLength(first); length > 8 {
		return 0, 0, 0, errors.New("no element size starts with 0")
	}
	value := uint64(first) & (1<<(8-length) - 1)
	for range length - 1 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, 0, 0, unexpectedEnd(err)
		}
		value = value<<8 | uint64(b)
	}
	if value == 1<<(7*length)-1 { // every bit set
		return id, -1, n + length, nil
	}
	return id, int64(value), n + length, nil
}

// vintLength gives how many bytes a variable-size integer takes from its first one, 9 for no such integer.
func vintLength(first byte) int {
	length := 1
	for mask := byte(0x80); length <= 8 && first&mask == 0; mask >>= 1 {
		length++
	}
	return length
}

// unexpectedEnd gives err, the end of the file being one in the middle of an element.
func unexpectedEnd(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// eachMatroska calls do on every element of the body of another, in their order, at being where its body starts.
func eachMatroska(body []byte, do func(id uint32, at int, body []byte) error) error {
	r := bytes.NewReader(body)
	for r.Len() > 0 {
		id, size, _, err := readMatroskaHead(r)
		if err != nil {
			return err
		}
		if size < 0 {
			return fmt.Errorf("an element %X of unknown size", id)
		}
		if size > int64(r.Len()) {
			return fmt.Errorf("an element %X of %d bytes, %d left", id, size, r.Len())
		}
		at := len(body) - r.Len()
		if err = do(id, at, body[at:at+int(size)]); err != nil {
			return err
		}
		if _, err = r.Seek(size, io.SeekCurrent); err != nil {
			return err
		}
	}
	return nil
}

// appendMatroska appends an element to dst, its size on the fewest bytes, as ffmpeg writes the blocks.
func appendMatroska(dst []byte, id uint32, body []byte) []byte {
	dst = append(dst, bytes.TrimLeft(binary.BigEndian.AppendUint32(nil, id), "\x00")...)
	length := 1
	for uint64(len(body)) >= 1<<(7*length)-1 { // every bit set is an unknown size
		length++
	}
	dst = append(dst, binary.BigEndian.AppendUint64(nil, uint64(len(body))|1<<(7*length))[8-length:]...)
	return append(dst, body...)
}

// matroskaCRC gives the body of a CRC-32 element: that of what follows it in its parent (RFC 8794, 11.3.1).
func matroskaCRC(rest []byte) []byte {
	return binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(rest))
}

// checkMatroskaCRC refuses the body of an element that starts with a checksum (CRC-32) which is not that of what follows:
// one made again over damaged bytes would vouch for them.
func checkMatroskaCRC(body []byte) error {
	if !bytes.HasPrefix(body, []byte{mkvCRC32}) {
		return nil
	}
	if len(body) < 6 || body[1] != 0x84 {
		return errors.New("a checksum that is not on 4 bytes")
	}
	if !bytes.Equal(body[2:6], matroskaCRC(body[6:])) {
		return errors.New("its checksum is wrong")
	}
	return nil
}

// matroskaVideoTrack reads the Tracks of a file, which must hold one track alone, of codec, its blocks neither
// compressed nor encrypted, and returns its CodecPrivate and where it is in tracks.
func matroskaVideoTrack(tracks []byte, codec CodecName) (private []byte, at int, err error) {
	entries, name := 0, ""
	err = eachMatroska(tracks, func(id uint32, entryAt int, entry []byte) error {
		if id != mkvTrackEntry {
			return nil
		}
		if entries++; entries > 1 {
			return errors.New("several tracks")
		}
		return eachMatroska(entry, func(id uint32, bodyAt int, body []byte) error {
			switch id {
			case mkvCodecID:
				name = string(bytes.TrimRight(body, "\x00"))
			case mkvCodecPrivate:
				private, at = body, entryAt+bodyAt
			case mkvContentEncoded:
				return errors.New("a track whose blocks are compressed or encrypted")
			}
			return nil
		})
	})
	if err == nil && (mkvCodecs[codec] == "" || name != mkvCodecs[codec]) {
		err = fmt.Errorf("a track of codec %q, want %s", name, codec)
	}
	if err == nil && private == nil {
		err = errors.New("a track without the headers of its codec (CodecPrivate)")
	}
	if err != nil {
		return nil, 0, err
	}
	return
}

// matroskaBlock is the frame of a SimpleBlock or of a Block: its head (track, time and flags) and its bytes.
type matroskaBlock struct {
	head, frame []byte
	keyframe    bool
}

// cutMatroskaBlock cuts a block into its head and its frame: one alone, a laced block being refused.
func cutMatroskaBlock(body []byte) (block matroskaBlock, err error) {
	if len(body) == 0 {
		return block, errors.New("an empty block")
	}
	head := vintLength(body[0]) + 3 // the track's number, a time on two bytes, the flags
	if head > 8+3 || len(body) < head {
		return block, fmt.Errorf("a block of %d bytes, cut short", len(body))
	}
	flags := body[head-1]
	if flags&0x06 != 0 {
		return block, errors.New("a laced block")
	}
	return matroskaBlock{head: body[:head], frame: body[head:], keyframe: flags&0x80 != 0}, nil
}

// eachMatroskaFrame calls do on every element of a cluster that has a place in a file whose packets change size, in
// their order: block is nil for what is not one, else its frame, and rest gives the element with another frame in it.
// The place of the cluster in the file (Position, PrevSize), its checksum and its padding are left out.
func eachMatroskaFrame(cluster []byte, do func(id uint32, body []byte, block *matroskaBlock, rest func(frame []byte) []byte) error) error {
	return eachMatroska(cluster, func(id uint32, _ int, body []byte) error {
		switch id {
		case mkvCRC32, mkvPosition, mkvPrevSize, mkvVoid:
			return nil
		case mkvTimestamp:
			return do(id, body, nil, nil)
		case mkvSimpleBlock:
			block, err := cutMatroskaBlock(body)
			if err != nil {
				return err
			}
			return do(id, body, &block, func(frame []byte) []byte { return append(bytes.Clone(block.head), frame...) })
		case mkvBlockGroup: // a keyframe is a block that refers to no other
			if err := checkMatroskaCRC(body); err != nil {
				return fmt.Errorf("a group: %w", err)
			}
			var block *matroskaBlock
			keyframe := true
			if err := eachMatroska(body, func(id uint32, _ int, body []byte) error {
				switch id {
				case mkvReferenceBlock:
					keyframe = false
				case mkvBlock:
					if block != nil {
						return errors.New("a group of several blocks")
					}
					cut, err := cutMatroskaBlock(body)
					block = &cut
					return err
				}
				return nil
			}); err != nil {
				return err
			}
			if block == nil {
				return errors.New("a group without a block")
			}
			block.keyframe = keyframe
			return do(id, body, block, func(frame []byte) (group []byte) {
				_ = eachMatroska(body, func(id uint32, _ int, body []byte) error { // read above
					switch id {
					case mkvCRC32, mkvVoid:
						return nil
					case mkvBlock:
						body = append(bytes.Clone(block.head), frame...)
					}
					group = appendMatroska(group, id, body)
					return nil
				})
				return
			})
		}
		return fmt.Errorf("an element %X in a cluster", id)
	})
}

// matroskaRewrite is a change of the keyframes of a Matroska file: see rewriteMatroskaKeyframes.
type matroskaRewrite struct {
	// Codec is the codec of the only track of the file.
	Codec CodecName
	// Private reads the CodecPrivate of the track before anything is written, and refuses one Frame can not go with.
	Private func(private []byte) error
	// Frame gives the bytes a keyframe is to have, from those it has.
	Frame func(frame []byte) ([]byte, error)
	// Other reads every other packet, and refuses one that should have been a keyframe.
	Other func(frame []byte) error
	// Check compares a keyframe read back from the file written with what it was.
	Check func(was, written []byte) error
}

// rewriteMatroskaKeyframes changes the keyframes of the file at path, and returns how many it holds. Every other
// packet, and the head of every one (its time, its flags), keep their bytes, as does every element but those that are
// about places in the file, which move: the index (Cues), the table of contents (SeekHead) and the padding are left
// out, the checksum of a cluster is made again, once the one it had is found right: a new one on bytes damaged
// since they were written would tell they are not. A reader without an index finds a time by reading the clusters.
//
// The new file is written beside the other, read back against it, block by block, then takes its name. On an error or a
// cancellation it is removed, and the file at path is as it was.
func rewriteMatroskaKeyframes(ctx context.Context, path string, rewrite matroskaRewrite) (keyframes int, err error) {
	source, err := openMatroska(path)
	if err != nil {
		return 0, err
	}
	defer func() {
		if source != nil {
			source.close()
		}
	}()
	info, err := source.file.Stat()
	if err != nil {
		return 0, err
	}
	// a new name: one made from path alone could be a file of the caller's
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.rewrite")
	if err != nil {
		return 0, err
	}
	beside := file.Name()
	defer func() {
		if err != nil {
			file.Close() // closed already but for an error met while writing
			os.Remove(beside)
		}
	}()
	if err = file.Chmod(info.Mode().Perm()); err != nil && runtime.GOOS != "windows" { // a new file is 0600, one of ffmpeg's is not
		return 0, err
	}
	if keyframes, err = writeMatroskaKeyframes(ctx, file, source, rewrite); err != nil {
		return 0, err
	}
	if err = file.Close(); err != nil {
		return 0, err
	}
	if err = checkMatroskaKeyframes(ctx, path, beside, keyframes, rewrite); err != nil {
		return 0, fmt.Errorf("the file read back: %w", err)
	}
	// Windows renames over no file that is open
	err = source.close()
	source = nil
	if err != nil {
		return 0, err
	}
	if err = RenameFile(ctx, beside, path); err != nil {
		return 0, err
	}
	return keyframes, nil
}

// writeMatroskaKeyframes writes to file what source holds, its keyframes changed.
func writeMatroskaKeyframes(ctx context.Context, file *os.File, source *matroskaReader, rewrite matroskaRewrite) (keyframes int, err error) {
	w := bufio.NewWriterSize(file, 1<<20)
	w.Write(source.head)
	w.Write(binary.BigEndian.AppendUint32(nil, mkvSegment))
	sizeAt, size := int64(len(source.head)+4), int64(0) // the size of the segment is written once known
	w.Write(make([]byte, 8))
	tracks := false
	for {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		id, body, err := source.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		switch id {
		case mkvSeekHead, mkvCues, mkvVoid, mkvCRC32:
			continue
		case mkvInfo, mkvTags, mkvChapters, mkvAttachments:
		case mkvTracks:
			if tracks {
				return 0, errors.New("several lists of tracks")
			}
			tracks = true
			private, _, err := matroskaVideoTrack(body, rewrite.Codec)
			if err == nil {
				err = rewrite.Private(private)
			}
			if err != nil {
				return 0, err
			}
		case mkvCluster:
			if !tracks {
				return 0, errors.New("a cluster before the tracks")
			}
			if err = checkMatroskaCRC(body); err != nil {
				return 0, fmt.Errorf("a cluster: %w", err)
			}
			var cluster []byte
			if err = eachMatroskaFrame(body, func(id uint32, body []byte, block *matroskaBlock, rest func([]byte) []byte) error {
				if block != nil && block.keyframe {
					keyframes++
					frame, err := rewrite.Frame(block.frame)
					if err != nil {
						return fmt.Errorf("keyframe %d: %w", keyframes, err)
					}
					body = rest(frame)
				} else if block != nil {
					if err := rewrite.Other(block.frame); err != nil {
						return fmt.Errorf("a packet after keyframe %d: %w", keyframes, err)
					}
				}
				cluster = appendMatroska(cluster, id, body)
				return nil
			}); err != nil {
				return 0, err
			}
			if bytes.HasPrefix(body, []byte{mkvCRC32}) {
				cluster = append(appendMatroska(nil, mkvCRC32, matroskaCRC(cluster)), cluster...)
			}
			body = cluster
		default:
			return 0, fmt.Errorf("an element %X in the segment", id)
		}
		element := appendMatroska(nil, id, body)
		size += int64(len(element))
		if _, err = w.Write(element); err != nil {
			return 0, err
		}
	}
	if keyframes == 0 {
		return 0, errors.New("no keyframe")
	}
	if err = w.Flush(); err != nil {
		return 0, err
	}
	_, err = file.WriteAt(binary.BigEndian.AppendUint64(nil, uint64(size)|1<<56), sizeAt)
	return keyframes, err
}

// checkMatroskaKeyframes compares the file written with the one it was made from: the same elements, the same blocks in
// the same order, each with the same head and, but for the keyframes, which rewrite compares, the same bytes.
func checkMatroskaKeyframes(ctx context.Context, path, written string, keyframes int, rewrite matroskaRewrite) error {
	was, err := openMatroska(path)
	if err != nil {
		return err
	}
	defer was.close()
	is, err := openMatroska(written)
	if err != nil {
		return err
	}
	defer is.close()
	next := func(m *matroskaReader) (id uint32, body []byte, err error) {
		for {
			if id, body, err = m.next(); err != nil || id != mkvSeekHead && id != mkvCues && id != mkvVoid && id != mkvCRC32 {
				return
			}
		}
	}
	type part struct {
		id    uint32
		body  []byte
		block *matroskaBlock
		rest  func([]byte) []byte
	}
	cut := func(cluster []byte) (parts []part, err error) {
		err = eachMatroskaFrame(cluster, func(id uint32, body []byte, block *matroskaBlock, rest func([]byte) []byte) error {
			parts = append(parts, part{id, body, block, rest})
			return nil
		})
		return
	}
	seen := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wasID, wasBody, wasErr := next(was)
		isID, isBody, isErr := next(is)
		if wasErr == io.EOF && isErr == io.EOF {
			break
		}
		if err := errors.Join(wasErr, isErr); err != nil {
			return err
		}
		if wasID != isID {
			return fmt.Errorf("an element %X where %X was", isID, wasID)
		}
		if wasID != mkvCluster {
			if !bytes.Equal(wasBody, isBody) {
				return fmt.Errorf("the element %X is another one", wasID)
			}
			continue
		}
		if err := checkMatroskaCRC(isBody); err != nil {
			return fmt.Errorf("a cluster: %w", err)
		}
		wasParts, err := cut(wasBody)
		if err != nil {
			return err
		}
		isParts, err := cut(isBody)
		if err != nil {
			return err
		}
		if len(wasParts) != len(isParts) {
			return fmt.Errorf("a cluster of %d elements where it had %d", len(isParts), len(wasParts))
		}
		for i, was := range wasParts {
			is := isParts[i]
			same := was.id == is.id && (was.block == nil) == (is.block == nil)
			if same && (was.block == nil || !was.block.keyframe) {
				same = bytes.Equal(was.body, is.body)
			} else if same { // all but the frame
				same = bytes.Equal(was.rest(nil), is.rest(nil))
			}
			if !same {
				return fmt.Errorf("an element %X of a cluster is another one", was.id)
			}
			if was.block != nil && was.block.keyframe {
				seen++
				if err := rewrite.Check(was.block.frame, is.block.frame); err != nil {
					return fmt.Errorf("keyframe %d: %w", seen, err)
				}
			}
		}
	}
	if seen != keyframes {
		return fmt.Errorf("%d keyframes, %d written", seen, keyframes)
	}
	return nil
}
