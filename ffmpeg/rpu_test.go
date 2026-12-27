package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/mkvtoolnix"
)

// reportFrameDVHeaders holds the header keys of the Dolby Vision Metadata entry of a first frame as
// ffprobe printed them (ffmpeg's master build of 2026-12, N-130592), the rest of the entry cut, for
// three files made for the tests with dovi_tool 2.3.5: RPUs generated as profile 5 injected into a
// libx265 stream and copied into MPEG-TS, which holds no configuration record; RPUs generated as
// profile 8.1; and the same converted to profile 7 MEL by dovi_tool's editor (mode 1).
var reportFrameDVHeaders = map[string]string{
	"profile 5": `{"side_data_type": "Dolby Vision Metadata", "rpu_type": 2, "rpu_format": 18, "vdr_rpu_profile": 0, "vdr_rpu_level": 0,
		"bl_video_full_range_flag": 1, "bl_bit_depth": 10, "el_bit_depth": 10, "vdr_bit_depth": 12, "spatial_resampling_filter_flag": 0,
		"el_spatial_resampling_filter_flag": 0, "disable_residual_flag": 1}`,
	"profile 8.1": `{"side_data_type": "Dolby Vision Metadata", "vdr_rpu_profile": 1, "bl_video_full_range_flag": 0,
		"el_spatial_resampling_filter_flag": 0, "disable_residual_flag": 1, "vdr_bit_depth": 12}`,
	"profile 7 MEL": `{"side_data_type": "Dolby Vision Metadata", "vdr_rpu_profile": 1, "bl_video_full_range_flag": 0,
		"el_spatial_resampling_filter_flag": 1, "disable_residual_flag": 0, "vdr_bit_depth": 12}`,
}

// TestGuessDolbyVisionProfile holds the profile read from the header of a frame's RPU, as ffmpeg
// guesses it (ff_dovi_guess_profile_hevc of ffmpeg 9.0.2): on the headers ffprobe printed for RPUs
// of profile 5, 8.1 and 7 MEL, and on literal headers, each branch of the rule and a field missing
// telling none. The profile is read from a frame alone: FrameThenStream gives the frame's.
func TestGuessDolbyVisionProfile(t *testing.T) {
	for name, want := range map[string]int{"profile 5": 5, "profile 8.1": 8, "profile 7 MEL": 7} {
		data, err := frameSideData(t, `{"frames": [{"side_data_list": [{"side_data_type": "Dolby Vision RPU Data"}, `+reportFrameDVHeaders[name]+`]}]}`)
		if err != nil {
			t.Fatalf("%s: %s", name, err)
		}
		if !data.DolbyVisionRPU || data.DolbyVisionRPUProfile != want {
			t.Errorf("%s: want an RPU of profile %d, got %t and %d", name, want, data.DolbyVisionRPU, data.DolbyVisionRPUProfile)
		}
	}
	for _, tc := range []struct {
		header string
		want   int
	}{
		{`{"vdr_rpu_profile": 0, "bl_video_full_range_flag": 1}`, 5},
		{`{"vdr_rpu_profile": 0, "bl_video_full_range_flag": 0}`, 0},
		{`{"vdr_rpu_profile": 0}`, 0},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 1, "disable_residual_flag": 0, "vdr_bit_depth": 12}`, 7},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 1, "disable_residual_flag": 0, "vdr_bit_depth": 10}`, 4},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 1, "disable_residual_flag": 0}`, 4},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 1, "disable_residual_flag": 1, "vdr_bit_depth": 12}`, 8},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 0, "disable_residual_flag": 0, "vdr_bit_depth": 12}`, 8},
		{`{"vdr_rpu_profile": 1, "disable_residual_flag": 1}`, 0},
		{`{"vdr_rpu_profile": 1, "el_spatial_resampling_filter_flag": 0}`, 0},
		{`{"vdr_rpu_profile": 2, "bl_video_full_range_flag": 1}`, 0},
		{`{}`, 0},
	} {
		var header FFProbeDOVIMetadata
		if err := json.Unmarshal([]byte(tc.header), &header); err != nil {
			t.Fatal(err)
		}
		if got := header.guessDolbyVisionProfile(); got != tc.want {
			t.Errorf("%s: want profile %d, got %d", tc.header, tc.want, got)
		}
	}
	frame := HDRSideData{DolbyVisionRPU: true, DolbyVisionRPUProfile: 5}
	if got := FrameThenStream(frame, HDRSideData{}); got.DolbyVisionRPUProfile != 5 {
		t.Errorf("FrameThenStream: want the frame's profile 5, got %d", got.DolbyVisionRPUProfile)
	}
	if got := FrameThenStream(HDRSideData{}, frame); got.DolbyVisionRPUProfile != 0 {
		t.Errorf("FrameThenStream: want no profile from a stream, got %d", got.DolbyVisionRPUProfile)
	}
}

// annexB joins NAL units as a raw HEVC stream, each after a start code of four bytes.
func annexB(nals ...[]byte) []byte {
	var stream bytes.Buffer
	for _, nal := range nals {
		stream.Write([]byte{0, 0, 0, 1})
		stream.Write(nal)
	}
	return stream.Bytes()
}

// The NAL units of the literal streams of TestPairPacketRPUs: an access unit delimiter (type 35),
// a slice (type 1) and RPUs (type 62), each with the two bytes of an HEVC NAL unit header.
var (
	testAUD   = []byte{35 << 1, 1, 0x50}
	testSlice = []byte{1 << 1, 1, 0xaf, 0x01}
)

func testRPU(payload ...byte) []byte { return append([]byte{62 << 1, 1}, payload...) }

// TestPairPacketRPUs pairs literal raw streams with literal lists of presentation timestamps: each
// packet given the RPU after its delimiter without its header, nil for a packet holding none, and
// "N/A" read as no timestamp; refused, a packet holding two RPUs, an RPU before any delimiter, a
// count of delimiters other than the packets listed, a timestamp that is no number and a NAL unit
// shorter than its header.
func TestPairPacketRPUs(t *testing.T) {
	stream := annexB(testAUD, testRPU(1, 2), testSlice, testAUD, testSlice, testAUD, testRPU(3))
	packets, err := pairPacketRPUs(stream, []byte("1\nN/A\n0\n"))
	if err != nil {
		t.Fatal(err)
	}
	// the lines of ffprobe 9.0.2 on packets holding side data
	withCommas, err := pairPacketRPUs(stream, []byte("1,\nN/A,\n0,\n"))
	if err != nil || len(withCommas) != len(packets) || withCommas[0].PTS != 1 || withCommas[1].HasPTS || withCommas[2].PTS != 0 {
		t.Errorf("lines ending with a comma: want the same packets, got %+v (%v)", withCommas, err)
	}
	want := []PacketRPU{{PTS: 1, HasPTS: true, RPU: []byte{1, 2}}, {}, {PTS: 0, HasPTS: true, RPU: []byte{3}}}
	if len(packets) != len(want) {
		t.Fatalf("want %d packets, got %+v", len(want), packets)
	}
	for i := range want {
		if packets[i].PTS != want[i].PTS || packets[i].HasPTS != want[i].HasPTS || !bytes.Equal(packets[i].RPU, want[i].RPU) ||
			(packets[i].RPU == nil) != (want[i].RPU == nil) {
			t.Errorf("packet %d: want %+v, got %+v", i+1, want[i], packets[i])
		}
	}
	for _, tc := range []struct {
		name         string
		stream, list []byte
		refusal      string
	}{
		{"two RPUs", annexB(testAUD, testRPU(1), testRPU(2)), []byte("0\n"), "packet 1 holds two RPUs"},
		{"an RPU first", annexB(testRPU(1), testAUD), []byte("0\n"), "an RPU before any access unit delimiter"},
		{"a packet more", annexB(testAUD, testRPU(1)), []byte("0\n1\n"), "lists 2 packets, " + FFMPEGBinary + " read 1"},
		{"a packet less", annexB(testAUD, testRPU(1), testAUD), []byte("0\n"), "lists 1 packets, " + FFMPEGBinary + " read 2"},
		{"a timestamp", annexB(testAUD, testRPU(1)), []byte("x\n"), `packet 1: presentation timestamp "x"`},
		{"a short NAL unit", annexB(testAUD, []byte{62 << 1}), []byte("0\n"), "a NAL unit of 1 bytes"},
	} {
		if _, err := pairPacketRPUs(tc.stream, tc.list); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// TestParseFrameMD5 reads a framemd5 list as ffmpeg writes it, its header and lines, and refuses a
// list without its time base, a line of another stream, of another number of fields or whose size
// is no number.
func TestParseFrameMD5(t *testing.T) {
	list := "#format: frame checksums\n#version: 2\n#hash: MD5\n#tb 0: 1/1000\n#media_type 0: video\n" +
		"#codec_id 0: hevc\n#dimensions 0: 320x192\n#sar 0: 1/1\n#stream#, dts,        pts, duration,     size, hash\n" +
		"0,        -83,          0,       41,     3135, 0b1b2bb4f7aa6c10bb1e2d76d50c6e0d\n" +
		"0,        -42,        167,       41,      120, 9f3e9b9bdc5f3bb4e4a0b3c9a5b2d3f1\n"
	timeBase, entries, err := parseFrameMD5([]byte(list))
	if err != nil {
		t.Fatal(err)
	}
	if want := []frameMD5Entry{{3135, "0b1b2bb4f7aa6c10bb1e2d76d50c6e0d"}, {120, "9f3e9b9bdc5f3bb4e4a0b3c9a5b2d3f1"}}; timeBase != "1/1000" ||
		!slices.Equal(entries, want) {
		t.Errorf("want 1/1000 and %+v, got %q and %+v", want, timeBase, entries)
	}
	for _, tc := range []struct{ name, list, refusal string }{
		{"no time base", "0, 0, 0, 41, 3135, 0b\n", "no time base"},
		{"another stream", "#tb 0: 1/1000\n1, 0, 0, 41, 3135, 0b\n", "unexpected stream"},
		{"fields", "#tb 0: 1/1000\n0, 0, 0, 3135, 0b\n", "unexpected framemd5 line"},
		{"a size", "#tb 0: 1/1000\n0, 0, 0, 41, x, 0b\n", "unexpected size"},
	} {
		if _, _, err := parseFrameMD5([]byte(tc.list)); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// dvTestClip makes, in dir, a Matroska file holding a libx265 stream of 24 frames of 64x64 (b-frames
// in a pyramid, so that decode and presentation orders differ), whose frames carry RPUs dovi_tool
// generated as profile 8.1, each with another L1 average, and returns it with the same stream
// without the RPUs (also muxed by mkvmerge) and the RPUs in presentation order. It skips the test
// without ffmpeg's libx265, dovi_tool or mkvmerge.
func dvTestClip(t *testing.T, ctx context.Context, dir string) (dv, base string, rpus [][]byte) {
	t.Helper()
	const frames = 24
	for _, bin := range []string{FFMPEGBinary, FFProbeBinary, "dovi_tool", mkvtoolnix.MKVMerge()} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	run := func(name string, args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			if bytes.Contains(output, []byte("Unknown encoder 'libx265'")) {
				t.Skipf("ffmpeg has no libx265:\n%s", output)
			}
			t.Fatalf("%s %s: %s\n%s", name, strings.Join(args, " "), err, output)
		}
	}
	raw := filepath.Join(dir, "base.hevc")
	run(FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		fmt.Sprintf("testsrc2=size=64x64:rate=24:duration=%g,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv", frames/24.0),
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-x265-params", "log-level=error:bframes=4:b-pyramid=1:keyint=24", raw)
	var edits []string
	for i := range frames {
		edits = append(edits, fmt.Sprintf(`{"edit_offset": %d, "metadata_blocks": [{"Level1": {"min_pq": 0, "max_pq": 3000, "avg_pq": %d}}]}`, i, 1300+10*i))
	}
	config := fmt.Sprintf(`{"cm_version": "V40", "length": %d, "level6": {"max_display_mastering_luminance": 1000, "min_display_mastering_luminance": 1, "max_content_light_level": 0, "max_frame_average_light_level": 0},
		"shots": [{"start": 0, "duration": %d, "frame_edits": [%s]}]}`, frames, frames, strings.Join(edits, ", "))
	if err := os.WriteFile(filepath.Join(dir, "generate.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "rpus.bin")
	run("dovi_tool", "generate", "-j", filepath.Join(dir, "generate.json"), "-o", bin)
	run("dovi_tool", "inject-rpu", "-i", raw, "-r", bin, "-o", filepath.Join(dir, "dv.hevc"))
	dv, base = filepath.Join(dir, "dv.mkv"), filepath.Join(dir, "base.mkv")
	run(mkvtoolnix.MKVMerge(), "-q", "-o", dv, "--default-duration", "0:24p", filepath.Join(dir, "dv.hevc"))
	run(mkvtoolnix.MKVMerge(), "-q", "-o", base, "--default-duration", "0:24p", raw)
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, rpu := range bytes.Split(data, []byte{0, 0, 0, 1})[1:] {
		rpus = append(rpus, rpu)
	}
	if len(rpus) != frames {
		t.Fatalf("want %d RPUs generated, got %d", frames, len(rpus))
	}
	return dv, base, rpus
}

// TestPacketRPUs reads the RPUs of a file of 24 frames carrying dovi_tool's RPUs: one per packet,
// every packet with its presentation timestamp, the packets in decode order (the timestamps not
// increasing), and sorted by them the RPUs generated, in their order, as dovi_tool writes them in
// its files. A file without RPUs gives every packet none.
func TestPacketRPUs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dv, base, rpus := dvTestClip(t, ctx, dir)
	packets, err := PacketRPUs(ctx, PacketRPUsConfig{Path: dv})
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != len(rpus) {
		t.Fatalf("want %d packets, got %d", len(rpus), len(packets))
	}
	increasing := true
	for i := range packets {
		if !packets[i].HasPTS || packets[i].RPU == nil {
			t.Fatalf("packet %d: want a timestamp and an RPU, got %+v", i+1, packets[i])
		}
		increasing = increasing && (i == 0 || packets[i].PTS > packets[i-1].PTS)
	}
	if increasing {
		t.Errorf("the presentation timestamps increase in decode order: the clip has no reordered frames")
	}
	sorted := slices.Clone(packets)
	slices.SortFunc(sorted, func(a, b PacketRPU) int { return int(a.PTS - b.PTS) })
	for i := range sorted {
		if !bytes.Equal(sorted[i].RPU, rpus[i]) {
			t.Errorf("frame %d in presentation order: not the RPU generated for it", i+1)
		}
	}
	// no RPU
	packets, err = PacketRPUs(ctx, PacketRPUsConfig{Path: base})
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != len(rpus) || slices.ContainsFunc(packets, func(p PacketRPU) bool { return p.RPU != nil }) {
		t.Errorf("a file without RPUs: want %d packets holding none, got %+v", len(rpus), packets)
	}
	// cancelled
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = PacketRPUs(cancelled, PacketRPUsConfig{Path: dv}); err != context.Canceled {
		t.Errorf("a cancelled context: want its error, got %v", err)
	}
}

// TestVideoPackets lists the packets of the file carrying RPUs and of the same stream without
// them, NAL units of types 35 and 62 taken out: the same time base and packets, timestamps, sizes,
// MD5 and keyframe flags. With the access unit delimiters dovi_tool added left in, the sizes
// differ.
func TestVideoPackets(t *testing.T) {
	ctx := context.Background()
	dv, base, rpus := dvTestClip(t, ctx, t.TempDir())
	list := func(path, types string) (string, []VideoPacket) {
		t.Helper()
		timeBase, packets, err := VideoPackets(ctx, VideoPacketsConfig{Path: path, RemoveTypes: types})
		if err != nil {
			t.Fatal(err)
		}
		return timeBase, packets
	}
	baseTimeBase, basePackets := list(base, "35|62")
	dvTimeBase, dvPackets := list(dv, "35|62")
	if len(basePackets) != len(rpus) || baseTimeBase != "1/1000" {
		t.Fatalf("want %d packets at 1/1000, got %d at %s", len(rpus), len(basePackets), baseTimeBase)
	}
	if dvTimeBase != baseTimeBase || !slices.Equal(dvPackets, basePackets) {
		t.Errorf("want the same packets, got\n%+v\n%+v", dvPackets, basePackets)
	}
	if !basePackets[0].Keyframe || basePackets[1].Keyframe || basePackets[0].PTS == "N/A" {
		t.Errorf("want the first packet a keyframe with a timestamp and the second no keyframe, got %+v", basePackets[:2])
	}
	if _, dvPackets = list(dv, "62"); slices.Equal(dvPackets, basePackets) {
		t.Errorf("the delimiters left in: want other sizes, got the same packets")
	}
}
