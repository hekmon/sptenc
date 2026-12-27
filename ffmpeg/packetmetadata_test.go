package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/mkvtoolnix"
)

// testHDR10PlusPayload is the payload of an HDR10+ SEI message of application version version
// followed by the bytes of metadata.
func testHDR10PlusPayload(version byte, metadata ...byte) []byte {
	return append(append(bytes.Clone(hdr10PlusT35Prefix), version), metadata...)
}

// testSEI is a prefix (suffix false) or suffix SEI NAL unit holding the messages given, each a
// payload type and its payload, its emulation prevention bytes inserted as an encoder inserts them.
func testSEI(suffix bool, messages ...seiMessage) []byte {
	var rbsp []byte
	value := func(v int) {
		for ; v >= 255; v -= 255 {
			rbsp = append(rbsp, 0xff)
		}
		rbsp = append(rbsp, byte(v))
	}
	for _, m := range messages {
		value(m.payloadType)
		value(len(m.payload))
		rbsp = append(rbsp, m.payload...)
	}
	rbsp = append(rbsp, 0x80)
	nalType := byte(hevcNALUnitPrefixSEI)
	if suffix {
		nalType = hevcNALUnitSuffixSEI
	}
	nal := []byte{nalType << 1, 1}
	zeros := 0
	for _, b := range rbsp {
		if zeros >= 2 && b <= 3 {
			nal = append(nal, 3)
			zeros = 0
		}
		nal = append(nal, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return nal
}

// readLiteral reads a literal raw stream with packetMetadataReader, given whole or in pieces of
// size bytes.
func readLiteral(stream []byte, size int) ([]PacketMetadata, error) {
	reader := &packetMetadataReader{}
	for len(stream) > 0 {
		n := min(size, len(stream))
		if err := reader.write(stream[:n]); err != nil {
			return nil, err
		}
		stream = stream[n:]
	}
	if err := reader.end(); err != nil {
		return nil, err
	}
	return reader.packets, nil
}

// TestPacketMetadataReader reads literal raw streams, whole and in pieces of every size from 1 byte,
// so that every start code and every NAL unit is cut at every place: each packet from its
// delimiter, its RPUs counted and the first kept, the HDR10+ messages of its prefix SEI NAL units
// with their payloads unescaped (the metadata hold 00 00 01 and 00 00 03, which the encoder
// escapes) and the number of messages of their NAL unit, those of its suffix SEI NAL units counted
// apart, the other SEI messages ignored, a slice holding bytes that look like NAL unit types read
// skipped, start codes of three bytes and of four, and an SEI NAL unit that can not be read said
// in the packet without failing the read; refused, a NAL unit read before any delimiter, and one
// shorter than its header.
func TestPacketMetadataReader(t *testing.T) {
	escaped := testHDR10PlusPayload(1, 0, 0, 1, 0, 0, 3, 0, 0, 0, 7)
	other := seiMessage{5, []byte("sixteen bytes uu")} // user data unregistered
	slice := []byte{1 << 1, 1, 0xaf, 0, 0, 3, 1, 62 << 1, 39 << 1, 0x80}
	stream := slices.Concat(
		annexB(testAUD, testSEI(false, seiMessage{4, testHDR10PlusPayload(1, 9)}), testRPU(1, 2), testRPU(3), slice),
		[]byte{0, 0, 1}, testAUD, // a start code of three bytes
		annexB(testSEI(false, other, seiMessage{4, escaped}), slice, testSEI(true, seiMessage{4, testHDR10PlusPayload(1, 8)})),
		annexB(testAUD, slice, []byte{hevcNALUnitPrefixSEI << 1, 1, 4, 40, 1, 2}), // a message longer than its NAL unit
		annexB(testAUD, testSEI(false, seiMessage{4, testHDR10PlusPayload(0, 7)}, seiMessage{4, testHDR10PlusPayload(1, 6)})),
	)
	want := []PacketMetadata{
		{RPU: []byte{1, 2}, RPUs: 2, HDR10Plus: []HDR10PlusMessage{{testHDR10PlusPayload(1, 9), 1}}},
		{HDR10Plus: []HDR10PlusMessage{{escaped, 2}}, HDR10PlusSuffix: 1},
		{SEIProblem: "an SEI message of type 4 and 40 bytes, 2 left"},
		{HDR10Plus: []HDR10PlusMessage{{testHDR10PlusPayload(0, 7), 2}, {testHDR10PlusPayload(1, 6), 2}}},
	}
	for size := 1; size <= len(stream); size++ {
		packets, err := readLiteral(stream, size)
		if err != nil {
			t.Fatalf("pieces of %d bytes: %v", size, err)
		}
		if fmt.Sprint(packets) != fmt.Sprint(want) {
			t.Fatalf("pieces of %d bytes:\nwant %v\ngot  %v", size, want, packets)
		}
	}
	if got := want[3].HDR10Plus[0].Version(); got != 0 {
		t.Errorf("version: want 0, got %d", got)
	}
	for _, tc := range []struct {
		name    string
		stream  []byte
		refusal string
	}{
		{"an SEI first", annexB(testSEI(false, seiMessage{4, testHDR10PlusPayload(1)}), testAUD), "an SEI NAL unit (type 39) before any access unit delimiter"},
		{"an RPU first", annexB(testRPU(1), testAUD), "an RPU before any access unit delimiter"},
		{"a short NAL unit", annexB(testAUD, []byte{hevcNALUnitPrefixSEI << 1}), "a NAL unit of 1 bytes"},
	} {
		if _, err := readLiteral(tc.stream, len(tc.stream)); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// TestIsHDR10PlusSEIHead tells the head of a prefix SEI NAL unit whose first message is an HDR10+
// one, whatever its version, its emulation prevention bytes kept, from a suffix one, one whose
// first message is another, one holding another T.35 payload and one cut short.
func TestIsHDR10PlusSEIHead(t *testing.T) {
	for _, tc := range []struct {
		name string
		nal  []byte
		want bool
	}{
		{"HDR10+", testSEI(false, seiMessage{4, testHDR10PlusPayload(1, 1, 2)}), true},
		{"version 0", testSEI(false, seiMessage{4, testHDR10PlusPayload(0)}), true},
		{"a size of 300 bytes", testSEI(false, seiMessage{4, testHDR10PlusPayload(1, make([]byte, 293)...)}), true},
		{"suffix", testSEI(true, seiMessage{4, testHDR10PlusPayload(1)}), false},
		{"another message first", testSEI(false, seiMessage{5, make([]byte, 16)}, seiMessage{4, testHDR10PlusPayload(1)}), false},
		{"another T.35 payload", testSEI(false, seiMessage{4, []byte{0xb5, 0, 0x31, 0x47, 0x41, 0x39, 0x34}}), false},
		{"cut short", testSEI(false, seiMessage{4, testHDR10PlusPayload(1)})[:6], false},
		{"a slice", []byte{1 << 1, 1, 4, 10, 0xb5, 0, 0x3c, 0, 1, 4}, false},
	} {
		head := tc.nal[:min(len(tc.nal), 16)]
		if got := IsHDR10PlusSEIHead(head); got != tc.want {
			t.Errorf("%s: want %t, got %t", tc.name, tc.want, got)
		}
	}
}

// failingWriter fails every write once it has been given after bytes, counting its failures.
type failingWriter struct {
	written, after, failures int
}

var errTestWriter = errors.New("the consumer stopped")

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.written+len(p) > w.after {
		w.failures++
		return 0, errTestWriter
	}
	w.written += len(p)
	return len(p), nil
}

// TestTeeAndRead gives a stream read in pieces to two writers, one of which fails once it has
// taken some: the failing one is given nothing more and its error is kept at its index, the other
// is given the whole stream, and the stream is read to its end.
func TestTeeAndRead(t *testing.T) {
	var stream []byte
	for i := range 2000 {
		stream = append(stream, annexB(testAUD, testSEI(false, seiMessage{4, testHDR10PlusPayload(1, byte(i))}), bytes.Repeat([]byte{1 << 1, 1, 0xaf}, 400))...)
	}
	var whole bytes.Buffer
	failing := &failingWriter{after: 1 << 20}
	errs := make([]error, 2)
	reader := &packetMetadataReader{}
	if err := teeAndRead(bytes.NewReader(stream), []io.Writer{failing, &whole}, errs, reader); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(whole.Bytes(), stream) {
		t.Errorf("the second writer was given %d bytes of %d", whole.Len(), len(stream))
	}
	if errs[0] != errTestWriter || errs[1] != nil {
		t.Errorf("want the first writer's error alone, got %v", errs)
	}
	if failing.failures != 1 {
		t.Errorf("want the failing writer given nothing after its failure, it failed %d writes", failing.failures)
	}
	if len(reader.packets) != 2000 || reader.packets[1999].HDR10Plus[0].Payload[len(hdr10PlusT35Prefix)+1] != byte(1999%256) {
		t.Errorf("want 2000 packets read, got %d", len(reader.packets))
	}
}

// testHDR10PlusFramesJSON is the HDR10+ metadata of frames frames, in the layout libx265's dhdr10-info
// and hdr10plus_tool read, frame i's MaxScl starting at 4000+i so that each frame's is its own.
func testHDR10PlusFramesJSON(frames int) []byte {
	var entries []string
	for i := range frames {
		entries = append(entries, fmt.Sprintf(`{"LuminanceParameters": {"AverageRGB": %d, "LuminanceDistributions": {"DistributionIndex": [1, 5, 10, 25, 50, 75, 90, 95, 99],
			"DistributionValues": [%d, %d, %d, %d, %d, %d, %d, %d, %d]}, "MaxScl": [%d, %d, %d]},
			"NumberOfWindows": 1, "TargetedSystemDisplayMaximumLuminance": 0, "SceneFrameIndex": 0, "SceneId": %d, "SequenceFrameIndex": %d}`,
			1000+13*i, i%50, 100+i, 200+i, 300+i, 400+i, 500+i, 600+i, 700+i, 800+i, 4000+i, 3000+2*i, 2000+3*i, i, i))
	}
	first, numbers := make([]string, frames), make([]string, frames)
	for i := range frames {
		first[i], numbers[i] = fmt.Sprint(i), "1"
	}
	return fmt.Appendf(nil, `{"JSONInfo": {"HDR10plusProfile": "A", "Version": "1.0"}, "SceneInfo": [%s],
		"SceneInfoSummary": {"SceneFirstFrameIndex": [%s], "SceneFrameNumbers": [%s]}, "ToolInfo": {"Tool": "test", "Version": "1.0"}}`,
		strings.Join(entries, ", "), strings.Join(first, ", "), strings.Join(numbers, ", "))
}

// testMaxScl0 reads the first MaxScl of the metadata of an HDR10+ payload of one window whose
// targeted display has no actual peak luminance, as SMPTE ST 2094-40 Annex B lays it out, apart
// from the reader tested: after the version, 2 bits of the number of windows, 27 of the targeted
// system display maximum luminance and 1 of its flag, then the 17 bits of maxscl[0].
func testMaxScl0(payload []byte) int {
	bits := payload[len(hdr10PlusT35Prefix)+1:]
	value := 0
	for i := 2 + 27 + 1; i < 2+27+1+17; i++ {
		value = value<<1 | int(bits[i/8]>>(7-i%8))&1
	}
	return value
}

// testHDR10PlusClip makes, in dir, a Matroska file holding a PQ libx265 stream of frames frames of
// 64x64, b-frames in a pyramid so that decode and presentation orders differ, its frames given
// the metadata of testHDR10PlusFramesJSON. It skips the test without ffmpeg's libx265 or mkvmerge.
func testHDR10PlusClip(t *testing.T, ctx context.Context, dir string, frames int) string {
	t.Helper()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary, mkvtoolnix.MKVMerge()} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	jsonPath := filepath.Join(dir, "hdr10plus.json")
	if err := os.WriteFile(jsonPath, testHDR10PlusFramesJSON(frames), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, clip := filepath.Join(dir, "hdr10plus.hevc"), filepath.Join(dir, "hdr10plus.mkv")
	for _, command := range [][]string{
		{FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
			fmt.Sprintf("testsrc2=size=64x64:rate=24:duration=%g,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv", float64(frames)/24),
			"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params",
			"log-level=error:bframes=4:b-pyramid=1:keyint=24:hdr10=1:dhdr10-info=hdr10plus.json", raw},
		{mkvtoolnix.MKVMerge(), "-q", "-o", clip, "--default-duration", "0:24p", raw},
	} {
		// in dir, the JSON named relative to it: the colon of a Windows path would end the option in
		// x265-params
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
				t.Skipf("ffmpeg has no libx265:\n%s", output)
			}
			t.Fatalf("%s: %s\n%s", strings.Join(command, " "), err, output)
		}
	}
	return clip
}

// TestReadPacketMetadata reads a libx265 clip of 48 frames whose every frame carries its own HDR10+
// metadata: one packet per frame in decode order (the timestamps not increasing), each holding one
// HDR10+ message of version 1 alone in its prefix SEI NAL unit, no suffix one and no RPU, and,
// sorted by their timestamps, frame i's MaxScl read apart; given to two writers, one of which
// fails after 1000 bytes, the same packets, the other given the stream ffmpeg writes of the clip
// with a delimiter in every packet; a cancelled context returns its error.
func TestReadPacketMetadata(t *testing.T) {
	const frames = 48
	ctx := context.Background()
	clip := testHDR10PlusClip(t, ctx, t.TempDir(), frames)
	packets, teeErrs, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: clip})
	if err != nil || len(teeErrs) != 0 {
		t.Fatal(err, teeErrs)
	}
	check := func(name string, packets []PacketMetadata) {
		t.Helper()
		if len(packets) != frames {
			t.Fatalf("%s: want %d packets, got %d", name, frames, len(packets))
		}
		if slices.IsSortedFunc(packets, func(a, b PacketMetadata) int { return int(a.PTS - b.PTS) }) {
			t.Errorf("%s: want the packets in decode order, got increasing timestamps", name)
		}
		sorted := slices.Clone(packets)
		slices.SortFunc(sorted, func(a, b PacketMetadata) int { return int(a.PTS - b.PTS) })
		for i, p := range sorted {
			if !p.HasPTS || p.RPUs != 0 || p.HDR10PlusSuffix != 0 || p.SEIProblem != "" || len(p.HDR10Plus) != 1 ||
				p.HDR10Plus[0].Messages != 1 || p.HDR10Plus[0].Version() != 1 {
				t.Fatalf("%s: frame %d: want one HDR10+ message of version 1 alone in its NAL unit, got %+v", name, i, p)
			}
			if got := testMaxScl0(p.HDR10Plus[0].Payload); got != 4000+i {
				t.Errorf("%s: frame %d: want the MaxScl 4000+%d, got %d", name, i, i, got)
			}
		}
	}
	check("read alone", packets)
	var stream bytes.Buffer
	teed, teeErrs, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: clip, Tee: []io.Writer{&failingWriter{after: 1000}, &stream}})
	if err != nil {
		t.Fatal(err)
	}
	check("teed", teed)
	if len(teeErrs) != 2 || teeErrs[0] != errTestWriter || teeErrs[1] != nil {
		t.Errorf("want the first writer's error alone, got %v", teeErrs)
	}
	want, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-i", clip, "-map", "0:V:0", "-c:v", "copy",
		"-bsf:v", "hevc_metadata=aud=insert", "-f", "hevc", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stream.Bytes(), want) {
		t.Errorf("the writer was given %d bytes, not the %d of the clip's stream", stream.Len(), len(want))
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := ReadPacketMetadata(cancelled, PacketMetadataConfig{Path: clip}); err != context.Canceled {
		t.Errorf("cancelled: want %v, got %v", context.Canceled, err)
	}
}

// TestReadPacketMetadataFailures refuses a file that can not be read and no path, the reader's
// refusal of a stream stopping the read, and a list of another number of packets than read.
func TestReadPacketMetadataFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	missing := filepath.Join(dir, "missing.mkv")
	if _, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{Path: missing}); err == nil || !strings.Contains(err.Error(), "No such file") {
		t.Errorf("a missing file: want ffmpeg's error, got %v", err)
	}
	if _, _, err := ReadPacketMetadata(ctx, PacketMetadataConfig{}); err == nil {
		t.Error("no path: want an error")
	}
	reader := &packetMetadataReader{}
	if err := teeAndRead(bytes.NewReader(annexB(testRPU(1))), nil, nil, reader); err == nil || !strings.Contains(err.Error(), "before any access unit delimiter") {
		t.Errorf("an RPU first: want the reader's refusal, got %v", err)
	}
	if _, err := reader.pair([]byte("0\n1\n")); err == nil || !strings.Contains(err.Error(), "lists 2 packets") {
		t.Errorf("a packet more listed: want the count refused, got %v", err)
	}
}

// testHDR10PlusSuffixClip makes, in dir, the clip of testHDR10PlusClip with every HDR10+ message
// moved from its prefix SEI NAL unit (type 39) into a suffix SEI NAL unit (type 40) right after the
// first slice of its access unit, where a suffix SEI NAL unit may sit.
func testHDR10PlusSuffixClip(t *testing.T, ctx context.Context, dir string, frames int) string {
	t.Helper()
	clip := testHDR10PlusClip(t, ctx, dir, frames)
	stream, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-i", clip, "-map", "0:V:0", "-c:v", "copy",
		"-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	var rewritten []byte
	var pending [][]byte
	moved := 0
	for _, nal := range annexBNALUnits(stream) {
		nalType := (nal[0] >> 1) & 0x3f
		if nalType == hevcNALUnitPrefixSEI && bytes.Contains(nal, hdr10PlusT35Prefix) {
			suffix := slices.Clone(nal)
			suffix[0] = suffix[0]&0x81 | hevcNALUnitSuffixSEI<<1
			pending = append(pending, suffix)
			continue
		}
		rewritten = append(append(rewritten, 0, 0, 0, 1), nal...)
		if nalType < 32 {
			for _, suffix := range pending {
				rewritten = append(append(rewritten, 0, 0, 0, 1), suffix...)
				moved++
			}
			pending = nil
		}
	}
	if moved != frames || len(pending) != 0 {
		t.Fatalf("moved %d HDR10+ SEI NAL units of %d frames, %d left", moved, frames, len(pending))
	}
	raw, suffixClip := filepath.Join(dir, "suffix.hevc"), filepath.Join(dir, "suffix.mkv")
	if err = os.WriteFile(raw, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, mkvtoolnix.MKVMerge(), "-q", "-o", suffixClip, "--default-duration", "0:24p", raw).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge: %s\n%s", err, output)
	}
	return suffixClip
}

// TestFirstPacketMetadata reads the first packet of a libx265 clip whose every frame carries its
// own HDR10+ metadata: one HDR10+ message of version 1, frame 0's, alone in its prefix SEI NAL unit.
// Of the same clip with its messages moved into suffix SEI NAL units, whose first frame's side data
// show no HDR10+ (ffmpeg's decoder reading the prefix ones alone), the first packet counts one in a
// suffix SEI NAL unit and none in a prefix one. A missing file gives ffmpeg's error.
func TestFirstPacketMetadata(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clip := testHDR10PlusClip(t, ctx, dir, 24)
	packet, err := FirstPacketMetadata(ctx, clip, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(packet.HDR10Plus) != 1 || packet.HDR10Plus[0].Messages != 1 || packet.HDR10Plus[0].Version() != 1 ||
		testMaxScl0(packet.HDR10Plus[0].Payload) != 4000 || packet.HDR10PlusSuffix != 0 || packet.RPUs != 0 || packet.SEIProblem != "" {
		t.Errorf("want frame 0's HDR10+ message alone in a prefix SEI NAL unit, got %+v", packet)
	}
	suffix := testHDR10PlusSuffixClip(t, ctx, t.TempDir(), 24)
	frame, err := FirstFrameSideData(ctx, FirstFrameSideDataConfig{Path: suffix})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := ReadHDRSideData(frame.SideDataList); err != nil || data.HDR10Plus {
		t.Errorf("suffix: want no HDR10+ in the first frame's side data, got %+v, %v", data, err)
	}
	if packet, err = FirstPacketMetadata(ctx, suffix, nil); err != nil {
		t.Fatal(err)
	}
	if len(packet.HDR10Plus) != 0 || packet.HDR10PlusSuffix != 1 || packet.SEIProblem != "" {
		t.Errorf("suffix: want one HDR10+ message in a suffix SEI NAL unit alone, got %+v", packet)
	}
	if _, err = FirstPacketMetadata(ctx, filepath.Join(dir, "missing.mkv"), nil); err == nil || !strings.Contains(err.Error(), "No such file") {
		t.Errorf("a missing file: want ffmpeg's error, got %v", err)
	}
}
