package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/dovitool"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/hdr10plustool"
	"github.com/hekmon/sptenc/metadata"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// dvTools skips the test unless the programs keeping Dolby Vision run: what encodeTools asks,
// dovi_tool 2.3.5 or newer, mkvmerge and mkvextract.
func dvTools(t *testing.T) {
	t.Helper()
	encodeTools(t)
	for _, bin := range []string{dovitool.Binary, mkvtoolnix.MKVMerge(), mkvtoolnix.MKVExtract()} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if _, err := dovitool.Version(t.Context()); err != nil {
		t.Skip(err)
	}
}

// dvEncodeTools skips the tests running encode on a Dolby Vision source, a PQ one, unless dvTools
// finds its programs and the libvmaf of ffmpeg runs the HDR models.
func dvEncodeTools(t *testing.T) {
	t.Helper()
	dvTools(t)
	needsHDRModels(t)
}

// dvKind is a kind of Dolby Vision source dvSource makes.
type dvKind int

const (
	// dvProfile81: 48 frames carrying RPUs generated as profile 8.1
	dvProfile81 dvKind = iota
	// dvProfile7MEL: the same RPUs converted to profile 7 MEL by dovi_tool's editor (mode 1), the
	// record mkvmerge writes from them of profile 7, compatibility 6, an enhancement layer declared
	dvProfile7MEL
	// dvOpenGOPCut: 96 frames of profile 8.1 encoded in open GOPs, without audio and without the
	// white frames, cut by a stream copy at 1.5 s: 72 frames, after 3 leading pictures without a
	// presentation timestamp (RASL); the uncut file is left beside it, named with ".uncut.mkv"
	// added
	dvOpenGOPCut
	// dvOpenGOPCutAudio: the same with its FLAC audio, cut the same way: 2 of its leading pictures
	// without a presentation timestamp, and the third with one (a stream copy of the whole file
	// starting at the audio's first packet)
	dvOpenGOPCutAudio
	// dvProfile5TS: 48 frames carrying RPUs generated as profile 5, in MPEG-TS, which holds no
	// configuration record
	dvProfile5TS
	// dvProfile81NoStatic: dvProfile81 declaring no mastering display nor light level
	dvProfile81NoStatic
	// dvSegmentCut: the 96 frames of dvOpenGOPCutAudio cut by ffmpeg's segment muxer at 1.5 s, its
	// timestamps reset, the second segment: 48 frames, after 3 leading pictures that have a
	// presentation timestamp each, lower than the CRA's (the uncut file is left beside it, named
	// with ".uncut.mkv" added)
	dvSegmentCut
	// dvHighPOCCut: 400 frames of profile 8.1 encoded in open GOPs, their picture order counts on
	// 8 bits, without audio and without the white frames, cut by a stream copy at 7.01 s, on the
	// CRA picture of frame 144, whose picture order count is 144: 256 frames after 3 leading
	// pictures, crossing the counts' wrap at 256, which dovi_tool's extraction misorders (the uncut
	// file is left beside it, named with ".uncut.mkv" added)
	dvHighPOCCut
	// dvBLA: the 96 frames of dvOpenGOPCut, uncut, its second CRA picture (frame 48) rewritten as a
	// BLA one (NAL unit type 16): the decoder skips the 3 leading pictures after it, which have a
	// presentation timestamp each, and outputs 93 frames
	dvBLA
	// dvPartialRPUs: dvProfile81 whose access units from the 25th on, in decoding order, were
	// stripped of their RPU: 24 packets carry one, 24 none
	dvPartialRPUs
	// dvProfile7BLA: dvBLA carrying the RPUs of dvProfile7MEL
	dvProfile7BLA
	// dvCutBeforeKeyframe: 96 frames of profile 8.1 with its FLAC audio, the first 5 packets of
	// its video in decode order dropped by a stream copy (noise=drop=lt(n\,5)): a stream starting on
	// packets that are not keyframes, which decode to no frame, the decoder starting at the first
	// keyframe (the uncut file is left beside it, named with ".uncut.mkv" added)
	dvCutBeforeKeyframe
)

// dvSource makes in dir a Dolby Vision source of the kind given, named name: a libx265 stream of
// 320x192 at 24 fps declaring PQ, BT.2020's primaries and matrix, a mastering display and a light
// level (but dvProfile81NoStatic), dark but for a white frame at the end of every second (the cuts brightnessScorer finds),
// b-frames in a pyramid, carrying RPUs dovi_tool generates, each with another L1 average so that
// an RPU on another frame is told apart, injected with dovi_tool and muxed by mkvmerge beside a
// FLAC audio. The values of the metadata are made up for the test. The open GOP cuts are encoded
// without the white frames nor the pyramid and with x265's preset fast, with which its keyframes
// in the middle of the clip are followed by leading pictures (with the white frame before each
// keyframe and the pyramid of the other kinds, none was).
func dvSource(t *testing.T, ctx context.Context, dir, name string, kind dvKind) string {
	t.Helper()
	return dynamicSource(t, ctx, dir, name, kind, dynamicOptions{})
}

// dynamicOptions are the dynamic metadata dynamicSource gives a source beside the encode of its
// kind; the zero value is dvSource's: Dolby Vision alone.
type dynamicOptions struct {
	// noDolbyVision makes a source carrying no RPU
	noDolbyVision bool
	// hdr10Plus is the number of frames libx265 is given HDR10+ metadata for (hpFramesJSON), from
	// the first; 0 none, -1 every frame
	hdr10Plus int
	// hdr10PlusVersion0 rewrites the application version of every HDR10+ message to 0
	hdr10PlusVersion0 bool
	// hdr10PlusSuffix moves every HDR10+ message into a suffix SEI NAL unit (hpMoveToSuffix)
	hdr10PlusSuffix bool
	// hdr10PlusBeside puts a user data unregistered message before every HDR10+ message, in its SEI
	// NAL unit (hpAddMessageBefore)
	hdr10PlusBeside bool
	// large adds noise to the pictures and encodes them at CRF 1, not at x265's default of 28: 3.3 MB
	// for 48 frames where the others take 54 kB, a stream no pipe holds whole
	large bool
}

// dynamicSource makes the source dvSource makes, carrying the dynamic metadata of options: HDR10+
// written by libx265 (dhdr10-info), in the prefix SEI NAL unit of each frame given metadata, each
// frame's MaxScl its own (see hpFramesJSON), and Dolby Vision unless noDolbyVision (dovi_tool
// inject-rpu keeps the SEI NAL units of the stream).
func dynamicSource(t *testing.T, ctx context.Context, dir, name string, kind dvKind, options dynamicOptions) string {
	t.Helper()
	work := t.TempDir()
	frames, params := 48, "bframes=4:b-pyramid=1:keyint=24:min-keyint=1"
	filter, preset := ",drawbox=enable='eq(mod(n\\,24)\\,23)':c=white:t=fill", "slow"
	if kind == dvCutBeforeKeyframe {
		frames = 96
	}
	bla := kind == dvBLA || kind == dvProfile7BLA
	openGOP := kind == dvOpenGOPCut || kind == dvOpenGOPCutAudio || kind == dvSegmentCut || kind == dvHighPOCCut || bla
	if openGOP {
		frames, params, filter, preset = 96, "bframes=4:open-gop=1:keyint=24:min-keyint=24:scenecut=0", "", "fast"
	}
	if kind == dvHighPOCCut {
		frames, params = 400, "bframes=4:b-pyramid=1:open-gop=1:keyint=24:min-keyint=24:scenecut=0:log2-max-poc-lsb=8"
	}
	static := ":master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,1):max-cll=1000,400"
	if kind == dvProfile81NoStatic {
		static = ""
	}
	if options.large {
		filter, params = ",noise=alls=40:allf=t"+filter, params+":crf=1"
	}
	if entries := options.hdr10Plus; entries != 0 {
		if entries < 0 {
			entries = frames
		}
		jsonPath := filepath.Join(work, "hdr10plus.json")
		if err := os.WriteFile(jsonPath, hpFramesJSON(entries), 0o644); err != nil {
			t.Fatal(err)
		}
		// a name relative to work, where libx265 runs: the colon of a Windows path would end the
		// option in x265-params
		static += ":hdr10=1:dhdr10-info=hdr10plus.json"
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = work
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %s\n%s", name, strings.Join(args, " "), err, output)
		}
	}
	raw := filepath.Join(work, "base.hevc")
	run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		fmt.Sprintf("testsrc2=size=320x192:rate=24,lutyuv=y=val/6%s,"+
			"setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv", filter),
		"-frames:v", strconv.Itoa(frames), "-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-preset", preset, "-x265-params", "log-level=error:"+params+static, raw)
	audio := filepath.Join(work, "audio.mka")
	run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", frames/24),
		"-c:a", "flac", audio)
	// an average of its own on every frame, under max_pq: avg_pq is 12 bits, and values past
	// 4095 would make the RPUs of the last frames of a long clip equal
	var edits []string
	for i := range frames {
		edits = append(edits, fmt.Sprintf(`{"edit_offset": %d, "metadata_blocks": [{"Level1": {"min_pq": 0, "max_pq": 3000, "avg_pq": %d}}]}`, i, 1300+i))
	}
	profile := "8.1"
	if kind == dvProfile5TS {
		profile = "5"
	}
	config := fmt.Sprintf(`{"cm_version": "V40", "profile": %q, "length": %d, "level6": {"max_display_mastering_luminance": 1000, "min_display_mastering_luminance": 1, "max_content_light_level": 1000, "max_frame_average_light_level": 400},
		"shots": [{"start": 0, "duration": %d, "frame_edits": [%s]}]}`, profile, frames, frames, strings.Join(edits, ", "))
	if err := os.WriteFile(filepath.Join(work, "generate.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	rpus := filepath.Join(work, "rpus.bin")
	if options.noDolbyVision {
		if err := os.Rename(raw, filepath.Join(work, "dv.hevc")); err != nil {
			t.Fatal(err)
		}
	} else {
		run(dovitool.Binary, "generate", "-j", filepath.Join(work, "generate.json"), "-o", rpus)
		if kind == dvProfile7MEL || kind == dvProfile7BLA {
			if err := os.WriteFile(filepath.Join(work, "mel.json"), []byte(`{"mode":1}`), 0o644); err != nil {
				t.Fatal(err)
			}
			run(dovitool.Binary, "editor", "-i", rpus, "-j", filepath.Join(work, "mel.json"), "-o", filepath.Join(work, "mel.bin"))
			rpus = filepath.Join(work, "mel.bin")
		}
		run(dovitool.Binary, "inject-rpu", "-i", raw, "-r", rpus, "-o", filepath.Join(work, "dv.hevc"))
	}
	if bla {
		dvRewriteCRA(t, filepath.Join(work, "dv.hevc"), 2)
	}
	if kind == dvPartialRPUs {
		dvStripRPUsFrom(t, filepath.Join(work, "dv.hevc"), 25)
	}
	if options.hdr10PlusVersion0 {
		hpRewriteVersion(t, filepath.Join(work, "dv.hevc"), 0)
	}
	if options.hdr10PlusSuffix {
		hpMoveToSuffix(t, filepath.Join(work, "dv.hevc"))
	}
	if options.hdr10PlusBeside {
		hpAddMessageBefore(t, filepath.Join(work, "dv.hevc"))
	}
	path := filepath.Join(dir, name)
	muxed := path
	if (openGOP && !bla) || kind == dvProfile5TS || kind == dvCutBeforeKeyframe {
		muxed = filepath.Join(work, "dv.mkv")
	}
	inputs := []string{filepath.Join(work, "dv.hevc"), audio}
	if kind == dvOpenGOPCut || kind == dvHighPOCCut || bla {
		inputs = inputs[:1]
	}
	run(mkvtoolnix.MKVMerge(), append([]string{"-q", "-o", muxed, "--default-duration", "0:24p"}, inputs...)...)
	switch kind {
	case dvOpenGOPCut, dvOpenGOPCutAudio, dvHighPOCCut:
		at := "1.5"
		if kind == dvHighPOCCut {
			at = "7.01"
		}
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-ss", at, "-i", muxed, "-map", "0", "-c", "copy", path)
		if err := os.Rename(muxed, path+".uncut.mkv"); err != nil {
			t.Fatal(err)
		}
	case dvSegmentCut:
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", muxed, "-map", "0", "-c", "copy",
			"-f", "segment", "-segment_times", "1.5", "-reset_timestamps", "1", filepath.Join(work, "segment_%d.mkv"))
		if err := os.Rename(filepath.Join(work, "segment_1.mkv"), path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(muxed, path+".uncut.mkv"); err != nil {
			t.Fatal(err)
		}
	case dvProfile5TS:
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", muxed, "-map", "0", "-c", "copy", path)
	case dvCutBeforeKeyframe:
		run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", muxed, "-map", "0", "-c", "copy",
			"-bsf:v", `noise=drop=lt(n\,5)`, path)
		if err := os.Rename(muxed, path+".uncut.mkv"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// hpRewriteVersion rewrites, in place, the application version of every HDR10+ message of a raw
// HEVC stream: the byte after the T.35 header of HDR10+ (country 0xB5, provider 0x003C, oriented
// code 0x0001, application identifier 4), which holds no two zero bytes in a row and so no
// emulation prevention byte.
func hpRewriteVersion(t *testing.T, path string, version byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head := []byte{0xb5, 0, 0x3c, 0, 1, 4}
	rewritten := 0
	for i := bytes.Index(data, head); i >= 0; {
		data[i+len(head)] = version
		rewritten++
		next := bytes.Index(data[i+1:], head)
		if next < 0 {
			break
		}
		i += 1 + next
	}
	if rewritten == 0 {
		t.Fatalf("no HDR10+ message in %s", path)
	}
	if err = os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// hpMoveToSuffix moves, in the raw HEVC stream of path, every prefix SEI NAL unit (type 39) holding
// an HDR10+ message into a suffix SEI NAL unit (type 40) right after the first slice of its access
// unit, where a suffix SEI NAL unit may sit (before the RPU, which stays last).
func hpMoveToSuffix(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 1<<20), maxNALUnit)
	scanner.Split(splitAnnexB)
	var rewritten []byte
	var pending [][]byte
	moved := 0
	for scanner.Scan() {
		nal := scanner.Bytes()
		nalType := (nal[0] >> 1) & 0x3f
		if nalType == 39 && bytes.Contains(nal, []byte{0xb5, 0, 0x3c, 0, 1, 4}) {
			suffix := bytes.Clone(nal)
			suffix[0] = suffix[0]&0x81 | 40<<1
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
	if err = scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if moved == 0 || len(pending) != 0 {
		t.Fatalf("moved %d HDR10+ SEI NAL units of %s, %d left", moved, path, len(pending))
	}
	if err = os.WriteFile(path, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
}

// hpAddMessageBefore puts, in the raw HEVC stream of path, a user data unregistered SEI message
// (payload type 5, 18 bytes, none of them 0, so that no emulation prevention byte is needed) before
// the HDR10+ message of every prefix SEI NAL unit holding one: the SEI NAL unit then holds two
// messages, the HDR10+ one second.
func hpAddMessageBefore(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// a start code, the header of a prefix SEI NAL unit (type 39, layer 0, temporal id 1) and the
	// payload type 4, then a size of one byte and the head of an HDR10+ payload
	n := 0
	message := append([]byte{5, 18}, bytes.Repeat([]byte{0x5a}, 18)...)
	var out []byte
	for i := 0; i < len(data); {
		j := bytes.Index(data[i:], []byte{0, 0, 1, 0x4e, 0x01, 0x04})
		if j < 0 {
			out = append(out, data[i:]...)
			break
		}
		j += i
		head := j + 5
		if bytes.HasPrefix(data[head+2:], []byte{0xb5, 0, 0x3c, 0, 1, 4}) {
			out = append(append(out, data[i:head]...), message...)
			n++
		} else {
			out = append(out, data[i:head]...)
		}
		i = head
	}
	if n == 0 {
		t.Fatalf("no HDR10+ SEI NAL unit in %s", path)
	}
	if err = os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// dvRewriteCRA rewrites the n-th CRA picture (NAL unit type 21) of a raw HEVC stream as a BLA one
// (type 16), in place.
func dvRewriteCRA(t *testing.T, path string, n int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for i := 0; i+3 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 || data[i+2] != 1 || (data[i+3]>>1)&0x3f != 21 {
			continue
		}
		if found++; found == n {
			data[i+3] = data[i+3]&0x81 | 16<<1
			if err = os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no CRA picture %d in %s", n, path)
}

// dvStripRPUsFrom removes from the raw stream of path, written by dovi_tool inject-rpu, the RPUs
// (NAL unit type 62) of the access units from the nth on, in decoding order: inject-rpu starts every
// access unit with a delimiter (type 35), which numbers them.
func dvStripRPUsFrom(t *testing.T, path string, n int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// the start of each NAL unit's start code, its zero byte before 00 00 01 included
	var starts []int
	for i := 0; i+3 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			start := i
			if i > 0 && data[i-1] == 0 {
				start = i - 1
			}
			starts = append(starts, start)
			i += 2
		}
	}
	var kept []byte
	accessUnit, stripped := 0, 0
	for i, start := range starts {
		end := len(data)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		header := bytes.Index(data[start:end], []byte{0, 0, 1}) + 3
		switch (data[start+header] >> 1) & 0x3f {
		case hevcNALUnitAUD:
			accessUnit++
		case hevcNALUnitRPU:
			if accessUnit >= n {
				stripped++
				continue
			}
		}
		kept = append(kept, data[start:end]...)
	}
	if stripped == 0 {
		t.Fatalf("no RPU stripped in %s from access unit %d of %d", path, n, accessUnit)
	}
	if err = os.WriteFile(path, kept, 0o644); err != nil {
		t.Fatal(err)
	}
}

// dvShownRPUs gives the RPUs of the frames of a file, in presentation order: the RPUs of its packets
// (see ffmpeg.PacketRPUs) whose presentation timestamp is one of the frames ffprobe decodes, sorted
// by it (nil for a packet holding none), and how many packets have no timestamp. A reading of its
// own, the frames' timestamps from ffprobe, not from ffmpeg.CountFrames.
func dvShownRPUs(t *testing.T, ctx context.Context, path string) (rpus [][]byte, withoutPTS int) {
	t.Helper()
	packets, err := ffmpeg.PacketRPUs(ctx, ffmpeg.PacketRPUsConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to read the RPUs of %s: %s", filepath.Base(path), err)
	}
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "frame=pts",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe failed to list the frames of %s: %s", filepath.Base(path), err)
	}
	frames := map[string]bool{}
	for line := range strings.FieldsSeq(string(list)) {
		// ffprobe 9.0.2 ends the line with a comma, its master build of 2026-12 does not
		pts, _, _ := strings.Cut(line, ",")
		frames[pts] = true
	}
	var shown []ffmpeg.PacketRPU
	for _, packet := range packets {
		if !packet.HasPTS {
			withoutPTS++
		}
		if !packet.HasPTS || !frames[strconv.FormatInt(packet.PTS, 10)] {
			continue
		}
		shown = append(shown, packet)
	}
	slices.SortFunc(shown, func(a, b ffmpeg.PacketRPU) int { return int(a.PTS - b.PTS) })
	for _, packet := range shown {
		rpus = append(rpus, packet.RPU)
	}
	return
}

// dvConverted gives rpus converted by dovi_tool's editor in the mode given, as encode converts a
// profile 7 source's.
func dvConverted(t *testing.T, ctx context.Context, rpus [][]byte, mode int) [][]byte {
	t.Helper()
	dir := t.TempDir()
	if err := dovitool.WriteRPUs(filepath.Join(dir, "in.bin"), rpus); err != nil {
		t.Fatal(err)
	}
	if err := dovitool.Edit(ctx, filepath.Join(dir, "in.bin"), fmt.Sprintf(`{"mode":%d}`, mode), filepath.Join(dir, "out.bin"), nil); err != nil {
		t.Fatal(err)
	}
	converted, err := dovitool.ReadRPUs(filepath.Join(dir, "out.bin"))
	if err != nil {
		t.Fatal(err)
	}
	return converted
}

// dvShownRPUsApart gives the RPUs of the frames of a Matroska file in presentation order, as
// dvShownRPUs does, read apart from ffmpeg.PacketRPUs: ffprobe dumps the bytes of every packet,
// this function cuts them into the NAL units their lengths of 4 bytes prefix (mkvmerge's and
// ffmpeg's Matroska muxers write 4) and keeps the one of type 62 without its header, and the
// packets whose presentation timestamp is a frame's ffprobe decodes are sorted by it.
func dvShownRPUsApart(t *testing.T, ctx context.Context, path string) (rpus [][]byte) {
	t.Helper()
	dump, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "packet=pts,data", "-show_data", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe failed to dump the packets of %s: %s", filepath.Base(path), err)
	}
	var listed struct {
		Packets []struct {
			PTS  *int64 `json:"pts"`
			Data string `json:"data"`
		} `json:"packets"`
	}
	if err = json.Unmarshal(dump, &listed); err != nil {
		t.Fatal(err)
	}
	frames, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "frame=pts",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe failed to list the frames of %s: %s", filepath.Base(path), err)
	}
	shown := map[int64]bool{}
	for line := range strings.FieldsSeq(string(frames)) {
		pts, err := strconv.ParseInt(strings.TrimRight(line, ","), 10, 64)
		if err != nil {
			t.Fatalf("a frame timestamp %q: %s", line, err)
		}
		shown[pts] = true
	}
	// a line of the dump: an offset, a colon, up to 8 groups of 4 hexadecimal digits, the characters
	group := regexp.MustCompile(`^[0-9a-f]{2,4}$`)
	type packetRPU struct {
		pts int64
		rpu []byte
	}
	var kept []packetRPU
	for i, packet := range listed.Packets {
		var data []byte
		for line := range strings.SplitSeq(packet.Data, "\n") {
			_, hexPart, found := strings.Cut(line, ": ")
			if !found {
				continue
			}
			for _, field := range strings.Fields(hexPart[:min(len(hexPart), 40)]) {
				if !group.MatchString(field) {
					break
				}
				for j := 0; j+2 <= len(field); j += 2 {
					b, err := strconv.ParseUint(field[j:j+2], 16, 8)
					if err != nil {
						t.Fatal(err)
					}
					data = append(data, byte(b))
				}
			}
		}
		var rpu []byte
		for len(data) > 0 {
			if len(data) < 4 {
				t.Fatalf("packet %d: %d bytes left where a NAL unit length takes 4", i+1, len(data))
			}
			n := int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
			if n < 2 || 4+n > len(data) {
				t.Fatalf("packet %d: a NAL unit of %d bytes where %d are left", i+1, n, len(data)-4)
			}
			if nal := data[4 : 4+n]; nal[0]>>1&0x3f == 62 {
				rpu = bytes.Clone(nal[2:])
			}
			data = data[4+n:]
		}
		if packet.PTS != nil && shown[*packet.PTS] {
			kept = append(kept, packetRPU{*packet.PTS, rpu})
		}
	}
	slices.SortFunc(kept, func(a, b packetRPU) int { return int(a.pts - b.pts) })
	for _, packet := range kept {
		rpus = append(rpus, packet.rpu)
	}
	return rpus
}

// dvAveragePQ gives the L1 average (avg_pq) of each RPU, read by dovi_tool export: what dvSource
// generated, 1300 on its first frame and one more on each next one.
func dvAveragePQ(t *testing.T, ctx context.Context, rpus [][]byte) (averages []int) {
	t.Helper()
	dir := t.TempDir()
	if err := dovitool.WriteRPUs(filepath.Join(dir, "rpus.bin"), rpus); err != nil {
		t.Fatal(err)
	}
	if said, err := exec.CommandContext(ctx, dovitool.Binary, "export", "-i", filepath.Join(dir, "rpus.bin"),
		"-d", "all="+filepath.Join(dir, "rpus.json")).CombinedOutput(); err != nil {
		t.Fatalf("dovi_tool export: %s\n%s", err, said)
	}
	content, err := os.ReadFile(filepath.Join(dir, "rpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	var exported []struct {
		DM struct {
			CMv29 struct {
				Blocks []map[string]json.RawMessage `json:"ext_metadata_blocks"`
			} `json:"cmv29_metadata"`
		} `json:"vdr_dm_data"`
	}
	if err = json.Unmarshal(content, &exported); err != nil {
		t.Fatal(err)
	}
	for i, rpu := range exported {
		average := -1
		for _, block := range rpu.DM.CMv29.Blocks {
			if raw, found := block["Level1"]; found {
				var l1 struct {
					AvgPQ int `json:"avg_pq"`
				}
				if err = json.Unmarshal(raw, &l1); err != nil {
					t.Fatal(err)
				}
				average = l1.AvgPQ
			}
		}
		if average < 0 {
			t.Fatalf("RPU %d holds no L1 metadata", i+1)
		}
		averages = append(averages, average)
	}
	return averages
}

// dvOutput is what the Dolby Vision tests read of an output.
type dvOutput struct {
	record *ffmpeg.DolbyVisionRecord
	rpus   [][]byte // the RPU of each frame, in presentation order, nil for a frame holding none
	// rpusApart are the same read by dvShownRPUsApart, averages their L1 averages
	rpusApart [][]byte
	averages  []int
	tags      map[string]string
}

// readDVOutput reads the configuration record, the RPUs (of an HEVC video) and the tags of the
// video of an output.
func readDVOutput(t *testing.T, ctx context.Context, path string) (out dvOutput) {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe the output: %s", err)
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		t.Fatal("no video stream in the output")
	}
	data, err := ffmpeg.ReadHDRSideData(video.SideDataList)
	if err != nil {
		t.Fatal(err)
	}
	out.record, out.tags = data.DolbyVision, video.Tags
	if video.CodecName == ffmpeg.CodecVideoHEVC { // an AV1 stream holds no NAL unit
		out.rpus, _ = dvShownRPUs(t, ctx, path)
		out.rpusApart = dvShownRPUsApart(t, ctx, path)
		if out.record != nil && !slices.ContainsFunc(out.rpusApart, func(rpu []byte) bool { return rpu == nil }) {
			out.averages = dvAveragePQ(t, ctx, out.rpusApart)
		}
	}
	return
}

// checkDVKept fails the test unless the output carries Dolby Vision profile 8.1 with the RPUs
// given on its frames, in presentation order, its tag the value given and nothing tagged dropped.
func checkDVKept(t *testing.T, name string, out dvOutput, rpus [][]byte, tag string) {
	t.Helper()
	if r := out.record; r == nil || r.Profile != 8 || r.BLCompatibilityID != 1 || r.ELPresent || !r.RPUPresent {
		t.Errorf("%s: want a record of profile 8, compatibility 1, an RPU and no enhancement layer, got %+v", name, r)
	}
	if len(out.rpus) != len(rpus) {
		t.Errorf("%s: want %d frames, got %d", name, len(rpus), len(out.rpus))
	} else {
		for i := range rpus {
			if !bytes.Equal(out.rpus[i], rpus[i]) {
				t.Errorf("%s: frame %d does not carry its RPU", name, i+1)
			}
		}
	}
	// read apart from ffmpeg.PacketRPUs, and the averages generated: one more on each frame
	if !slices.EqualFunc(out.rpusApart, rpus, bytes.Equal) {
		t.Errorf("%s: the RPUs read apart from ffmpeg.PacketRPUs are not those of the frames", name)
	}
	if len(out.averages) != len(rpus) || len(rpus) == 0 {
		t.Errorf("%s: want the L1 averages of %d RPUs, got %d", name, len(rpus), len(out.averages))
	} else {
		for i, average := range out.averages {
			if average != out.averages[0]+i || out.averages[0] < 1300 {
				t.Errorf("%s: want the L1 averages generated, from 1300 up, one more on each frame, got %v", name, out.averages)
				break
			}
		}
	}
	if got := out.tags["SPTENC_HDR_DOLBY_VISION"]; got != tag {
		t.Errorf("%s: want SPTENC_HDR_DOLBY_VISION=%q, got %q", name, tag, got)
	}
	if got, found := out.tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; found {
		t.Errorf("%s: want nothing tagged dropped, got %q", name, got)
	}
}

// checkDVDropped fails the test unless the output carries no Dolby Vision, its record nor any
// RPU, tags it dropped and has no Dolby Vision tag.
func checkDVDropped(t *testing.T, name string, out dvOutput) {
	t.Helper()
	if out.record != nil {
		t.Errorf("%s: want no Dolby Vision record, got %+v", name, out.record)
	}
	if slices.ContainsFunc(out.rpus, func(rpu []byte) bool { return rpu != nil }) {
		t.Errorf("%s: want no RPU in the output", name)
	}
	if got := out.tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; got != metadata.DynamicMetadataDolbyVision {
		t.Errorf("%s: want SPTENC_HDR_DYNAMIC_METADATA_DROPPED=%s, got %q", name, metadata.DynamicMetadataDolbyVision, got)
	}
	if got, found := out.tags["SPTENC_HDR_DOLBY_VISION"]; found {
		t.Errorf("%s: want no SPTENC_HDR_DOLBY_VISION, got %q", name, got)
	}
}

// dvEncode runs encode for real on source with the encoder the arguments give (libx265 when none), the
// network replaced by brightnessScorer, in the directory dir, its stats cache in a directory of its
// own and its temporary directory tmp (relative to dir when it is), the environment and the
// arguments given added, and returns its log, its output and its error.
func dvEncode(t *testing.T, dir, tmp string, env []string, source string, args ...string) (log, output string, err error) {
	t.Helper()
	output = filepath.Join(dir, "output.mkv")
	all := []string{"encode", "--" + statsCacheDirFlagName, t.TempDir(), "--" + cacheProfileFlagName, "test", "--" + tmpDirFlagName, tmp}
	if !slices.Contains(args, "--"+encoderFlagName) {
		all = append(all, "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265))
	}
	all = append(all, args...)
	cmd := sptencCommand(t.Context(), append([]string{sptencBrightnessScorerEnv + "=1"}, env...), append(all, source, output)...)
	cmd.Dir = dir
	said, err := cmd.CombinedOutput()
	return string(said), output, err
}

// dvVersions gives the versions encode tags: dovi_tool's and mkvmerge's first word.
func dvVersions(t *testing.T) (doviTool, mkvmerge string) {
	t.Helper()
	doviTool, err := dovitool.Version(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	version, err := mkvtoolnix.GetMKVMergeVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mkvmerge, _, _ = strings.Cut(version, " ")
	return
}

// pathWithoutDoviTool gives a PATH holding ffmpeg, ffprobe, mkvpropedit, mkvmerge and mkvextract
// alone, as links in a directory of the test.
func pathWithoutDoviTool(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary, mkvtoolnix.MKVPropEdit, mkvtoolnix.MKVMerge(), mkvtoolnix.MKVExtract()} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not found: %s", tool, err)
		}
		if err = os.Symlink(path, filepath.Join(dir, filepath.Base(path))); err != nil {
			t.Skipf("can not link %s: %s", tool, err)
		}
	}
	return dir
}

// TestEncodeKeepsDolbyVision runs encode for real (libx265) on a source of 48 frames carrying
// Dolby Vision profile 8.1 and FLAC audio, its temporary directory given as a relative path
// starting with '@' (mkvmerge and mkvextract read such an argument as an option file): the run says
// it keeps it and that the output carries it, and the output carries a record of profile 8.1 and on
// every frame the source's RPU, tagged with the versions of dovi_tool and mkvmerge. Run again with a
// PATH holding no dovi_tool, it says why it drops it, beside the warning of the dynamic metadata
// dropped, and the output is HDR10 and tagged so. The video packets of the two outputs, the NAL
// units the injection adds taken out, and their audio packets are the same.
func TestEncodeKeepsDolbyVision(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	rpus, _ := dvShownRPUs(t, ctx, source)
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "@work"), 0o755); err != nil {
		t.Fatal(err)
	}
	log, kept, err := dvEncode(t, dir, "@work", nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{"Keeping Dolby Vision as profile 8.1 (source profile 8.1), 48 RPUs read from its 48 packets, put on its frames once they are counted\n",
		"\tThe Dolby Vision shot metadata (L1) of the output is the source's, measured on the source's pictures, not on the encode's\n",
		"\tDolby Vision kept: profile 8.1, 48 RPUs\n"} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkDVKept(t, "kept", readDVOutput(t, ctx, kept), rpus,
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
	// without dovi_tool
	other := t.TempDir()
	log, dropped, err := dvEncode(t, other, other, []string{"PATH=" + pathWithoutDoviTool(t)}, source)
	if err != nil {
		t.Fatalf("encode without dovi_tool: %s\n%s", err, log)
	}
	for _, want := range []string{
		"WARNING: the source dv.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata\n",
		"WARNING: Dolby Vision is not kept: dovi_tool is needed to keep it (2.3.5 or newer, in the PATH or given by --dovi-tool-path): ",
	} {
		if strings.Count(log, want) != 1 {
			t.Errorf("without dovi_tool: want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "Keeping Dolby Vision") || strings.Contains(log, "Dolby Vision kept") {
		t.Errorf("without dovi_tool: want nothing said kept, got\n%s", log)
	}
	checkDVDropped(t, "without dovi_tool", readDVOutput(t, ctx, dropped))
	// the same packets
	videoPackets := func(path string) []ffmpeg.VideoPacket {
		_, packets, err := ffmpeg.VideoPackets(ctx, ffmpeg.VideoPacketsConfig{Path: path, RemoveTypes: "32|33|34|35|39|62"})
		if err != nil {
			t.Fatal(err)
		}
		return packets
	}
	if a, b := videoPackets(kept), videoPackets(dropped); len(a) != 48 || !slices.Equal(a, b) {
		t.Errorf("want the same 48 video packets in both outputs, got\n%+v\n%+v", a, b)
	}
	audioPackets := func(path string) string {
		output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-i", path, "-map", "0:a", "-c", "copy",
			"-f", "framemd5", "-").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(output)
	}
	if a, b := audioPackets(kept), audioPackets(dropped); a != b || !strings.Contains(a, "flac") {
		t.Errorf("want the same FLAC packets in both outputs, got\n%s\n%s", a, b)
	}
}

// TestEncodeKeepsDolbyVisionProfile7 runs encode for real (libx265) on a source carrying Dolby
// Vision profile 7 with a minimal enhancement layer (RPUs converted by dovi_tool's editor, mode 1;
// the stream holds no enhancement layer, which encode does not read): it says the source profile
// 7 MEL, no warning of a full layer, and the output carries profile 8.1 and on every frame the
// source's RPU converted by mode 2, tagged so.
func TestEncodeKeepsDolbyVisionProfile7(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "mel.mkv", dvProfile7MEL)
	rpus, _ := dvShownRPUs(t, ctx, source)
	converted := dvConverted(t, ctx, rpus, 2)
	if slices.EqualFunc(rpus, converted, bytes.Equal) {
		t.Fatal("the conversion changed no RPU")
	}
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{"Keeping Dolby Vision as profile 8.1 (source profile 7 MEL), 48 RPUs read from its 48 packets, put on its frames once they are counted\n",
		"\tDolby Vision kept: profile 8.1, 48 RPUs\n"} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkDVKept(t, "profile 7 MEL", readDVOutput(t, ctx, output), converted,
		fmt.Sprintf("profile 8.1 from source profile 7 MEL, RPUs converted by mode 2, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
}

// TestEncodeKeepsDolbyVisionWithoutStaticMetadata runs encode for real (libx265) on a profile 8.1
// source declaring no mastering display nor light level: the encodes' first packet then holds no
// parameter set, and mkvextract writes the SEI message of the decoder configuration (libx265's
// options) in-band before it, which the check of the stream carrying the RPUs must take out. The
// output carries every RPU, each on its own frame, with no warning, and declares the light level
// measured on the source.
func TestEncodeKeepsDolbyVisionWithoutStaticMetadata(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "plain.mkv", dvProfile81NoStatic)
	rpus, _ := dvShownRPUs(t, ctx, source)
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if want := "\tDolby Vision kept: profile 8.1, 48 RPUs\n"; strings.Count(log, want) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkDVKept(t, "no static metadata", readDVOutput(t, ctx, output), rpus,
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
	// declaring no light level, the source has one measured, which the output rewritten by mkvmerge
	// declares (the end check, silent, compared every keyframe with it)
	if !strings.Contains(log, "\tMeasured MaxCLL ") {
		t.Errorf("want the light level measured, got\n%s", log)
	}
	if light := testFileHDRSideData(t, ctx, output).LightLevel; light.None() {
		t.Errorf("want the output declaring the measured light level, got %s", light)
	}
}

// TestEncodeKeepsDolbyVisionOpenGOPCut runs encode for real (libx265) on a source cut by a stream
// copy on an open GOP: its 3 leading pictures have no presentation timestamp and decode to no frame.
// The run says it leaves their RPUs out, and the output's 72 frames carry the RPUs of the source's
// 72 frames, each its own.
func TestEncodeKeepsDolbyVisionOpenGOPCut(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "cut.mkv", dvOpenGOPCut)
	rpus, withoutPTS := dvShownRPUs(t, ctx, source)
	if len(rpus) != 72 || withoutPTS != 3 {
		t.Fatalf("want a source of 72 frames after 3 leading pictures, got %d and %d", len(rpus), withoutPTS)
	}
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{"Keeping Dolby Vision as profile 8.1 (source profile 8.1), 75 RPUs read from its 75 packets, put on its frames once they are counted\n",
		"\tLeft out the RPUs of 3 packets the decoder shows no frame of\n",
		"\tDolby Vision kept: profile 8.1, 72 RPUs\n"} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	checkDVKept(t, "an open GOP cut", readDVOutput(t, ctx, output), rpus,
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
}

// TestEncodeKeepsDolbyVisionLeadingPictureTimed runs encode for real (libx265) on a source cut by a
// stream copy on an open GOP with its audio: one of its 3 leading pictures keeps a presentation
// timestamp, and decodes to no frame all the same. Told by the frames decoded, the 3 are left out,
// and the output's 72 frames carry the RPUs of the source's 72, each its own: those of the uncut
// stream's last 72 frames, a reference that does not read the leading pictures.
func TestEncodeKeepsDolbyVisionLeadingPictureTimed(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "cut.mkv", dvOpenGOPCutAudio)
	if rpus, withoutPTS := dvShownRPUs(t, ctx, source); len(rpus) != 72 || withoutPTS != 2 {
		t.Fatalf("want 72 frames and 2 packets without a timestamp, got %d and %d", len(rpus), withoutPTS)
	}
	dvKeptAfterLeadingPictures(t, ctx, source, 96, 72, 3)
}

// TestEncodeKeepsDolbyVisionSegmentCut runs encode for real (libx265) on the second segment ffmpeg's
// segment muxer cut of an open GOP stream with its audio: its 3 leading pictures each have a
// presentation timestamp, lower than its CRA's. They are left out, and the output's 48 frames
// carry the RPUs of the source's 48.
func TestEncodeKeepsDolbyVisionSegmentCut(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "segment.mkv", dvSegmentCut)
	if _, withoutPTS := dvShownRPUs(t, ctx, source); withoutPTS != 0 {
		t.Fatalf("want every packet with a timestamp, got %d without", withoutPTS)
	}
	dvKeptAfterLeadingPictures(t, ctx, source, 96, 48, 3)
}

// TestEncodeKeepsDolbyVisionHighPOCCut runs encode for real (libx265) on a stream cut on a CRA
// picture whose picture order count is in the upper half of its 8 bits (dvHighPOCCut): dovi_tool's
// own extraction puts RPUs on other frames there, where the output's 256 frames carry the RPUs of
// the source's 256, each its own, the uncut stream's last 256.
func TestEncodeKeepsDolbyVisionHighPOCCut(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "cut.mkv", dvHighPOCCut)
	uncut, _ := dvShownRPUs(t, ctx, source+".uncut.mkv")
	// dovi_tool's order: its last 256 RPUs are not those of the 256 frames
	extracted := filepath.Join(t.TempDir(), "extracted.bin")
	if said, err := exec.CommandContext(ctx, dovitool.Binary, "extract-rpu", source, "-o", extracted).CombinedOutput(); err != nil {
		t.Fatalf("dovi_tool extract-rpu: %s\n%s", err, said)
	}
	theirs, err := dovitool.ReadRPUs(extracted)
	if err != nil || len(theirs) != 259 {
		t.Fatalf("want 259 RPUs extracted by dovi_tool, got %d (%v)", len(theirs), err)
	}
	misplaced := 0
	for i, rpu := range theirs[3:] {
		if !bytes.Equal(rpu, uncut[400-256+i]) {
			misplaced++
		}
	}
	if misplaced == 0 {
		t.Fatal("dovi_tool's extraction puts every RPU on its frame: the clip does not hold the case")
	}
	t.Logf("dovi_tool's extraction puts %d of the 256 RPUs on other frames", misplaced)
	dvKeptAfterLeadingPictures(t, ctx, source, 400, 256, 3)
}

// TestMapDolbyVisionFramesBLA maps the RPUs of a stream whose CRA picture of frame 48 is a BLA one
// (dvBLA) onto its frames, as encode does once the master's frames are counted: the 3 leading
// pictures after it have presentation timestamps, and the decoder skips them. Their RPUs are left
// out, and the 93 frames get the RPUs of the 93 frames ffprobe decodes, each its own. encode
// itself refuses such a source before that, its frames lasting 41 ms to 167 ms (a variable frame
// rate, see README.md, Constant frame rate only): the mapping is tested alone.
func TestMapDolbyVisionFramesBLA(t *testing.T) {
	dvTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "bla.mkv", dvBLA)
	want, withoutPTS := dvShownRPUs(t, ctx, source)
	if len(want) != 93 || withoutPTS != 0 {
		t.Fatalf("want 93 frames and every packet with a timestamp, got %d and %d without", len(want), withoutPTS)
	}
	packets, err := ffmpeg.PacketRPUs(ctx, ffmpeg.PacketRPUsConfig{Path: source})
	if err != nil || len(packets) != 96 {
		t.Fatalf("want the RPUs of 96 packets, got %d (%v)", len(packets), err)
	}
	probe, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: source})
	if err != nil {
		t.Fatal(err)
	}
	stream := probe.VideoTrackSkippingCovers()
	frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: source, Timestamps: true})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetReadFrames(frames)
	dv := &dolbyVision{kept: true, sourceProfile: "8.1", packets: packets, timeBase: stream.TimeBase}
	var w bytes.Buffer
	mapDolbyVisionFrames(&w, hdrSource{pq: true, sideData: ffmpeg.HDRSideData{DolbyVision: &ffmpeg.DolbyVisionRecord{Profile: 8, BLCompatibilityID: 1}}, dolbyVision: dv},
		stream, t.TempDir())
	if said := "\tLeft out the RPUs of 3 packets the decoder shows no frame of\n"; w.String() != said || !dv.kept {
		t.Fatalf("want %q and Dolby Vision kept, got %q and kept %t", said, w.String(), dv.kept)
	}
	if !slices.EqualFunc(dv.rpus, want, bytes.Equal) || dv.leftOut != 3 {
		t.Errorf("want the RPUs of the 93 frames ffprobe decodes and 3 left out, got %d RPUs (%d left out), the same ones %t",
			len(dv.rpus), dv.leftOut, slices.EqualFunc(dv.rpus, want, bytes.Equal))
	}
}

// dvKeptAfterLeadingPictures encodes a cut of dvSource whose uncut stream of uncutFrames frames is
// beside it (".uncut.mkv" added, see dvSegmentCut), holding frames frames after leading leading
// pictures, and requires the output to carry Dolby Vision on every frame, each frame the RPU of the
// uncut stream's frame it is, its last frames.
func dvKeptAfterLeadingPictures(t *testing.T, ctx context.Context, source string, uncutFrames, frames, leading int) {
	t.Helper()
	uncut, _ := dvShownRPUs(t, ctx, source+".uncut.mkv")
	if len(uncut) != uncutFrames {
		t.Fatalf("want %d frames in the uncut stream, got %d", uncutFrames, len(uncut))
	}
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{fmt.Sprintf("Keeping Dolby Vision as profile 8.1 (source profile 8.1), %d RPUs read from its %d packets, put on its frames once they are counted\n", frames+leading, frames+leading),
		fmt.Sprintf("\tLeft out the RPUs of %d packets the decoder shows no frame of\n", leading),
		fmt.Sprintf("\tDolby Vision kept: profile 8.1, %d RPUs\n", frames)} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkDVKept(t, "leading pictures", readDVOutput(t, ctx, output), uncut[uncutFrames-frames:],
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
}

// TestEncodeKeepsDolbyVisionHardware runs encode for real with hevc_nvenc, hevc_vaapi and hevc_videotoolbox on the
// profile 8.1 source, each skipped where it does not encode: the output carries the source's RPUs on
// its frames.
func TestEncodeKeepsDolbyVisionHardware(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	rpus, _ := dvShownRPUs(t, ctx, source)
	doviTool, mkvmerge := dvVersions(t)
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderVideoToolbox} {
		t.Run(string(encoder), func(t *testing.T) {
			needsEncoder(t, ctx, encoder, source)
			dir := t.TempDir()
			log, output, err := dvEncode(t, dir, dir, nil, source, "--"+encoderFlagName, string(encoder))
			if err != nil {
				t.Fatalf("encode: %s\n%s", err, log)
			}
			if want := "\tDolby Vision kept: profile 8.1, 48 RPUs\n"; strings.Count(log, want) != 1 {
				t.Errorf("want %q once, got\n%s", want, log)
			}
			checkDVKept(t, string(encoder), readDVOutput(t, ctx, output), rpus,
				fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
		})
	}
}

// needsEncoder skips the test unless the encoder encodes the clip on this machine, asked of ffmpeg alone: with
// arguments of sptenc's, one the encoder refuses would skip the test instead of failing it. hevc_vaapi, which takes
// pictures on its device alone, is given them there. hevc_videotoolbox is skipped without Apple silicon, where ffmpeg
// refuses it the constant quality sptenc sets (-q:v).
func needsEncoder(t *testing.T, ctx context.Context, encoder ffmpeg.Encoder, clip string) {
	t.Helper()
	if encoder == ffmpeg.HEVCEncoderVideoToolbox && runtime.GOARCH != "arm64" {
		t.Skipf("%s has no constant quality without Apple silicon", encoder)
	}
	args := []string{"-loglevel", "error", "-nostdin", "-y"}
	if encoder == ffmpeg.HEVCEncoderVAAPI {
		args = append(args, "-init_hw_device", "vaapi=va:"+ffmpeg.VAAPIDefaultDevice, "-filter_hw_device", "va", "-i", clip, "-vf", "format=p010le,hwupload")
	} else {
		args = append(args, "-i", clip)
	}
	args = append(args, "-map", "0:V:0", "-frames:v", "2", "-c:v", string(encoder), filepath.Join(t.TempDir(), "probe.mkv"))
	if said, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, args...).CombinedOutput(); err != nil {
		t.Skipf("%s does not encode on this machine: %s\n%s", encoder, err, said)
	}
}

// TestEncodeDolbyVisionAV1 runs encode for real with libsvtav1 on the profile 8.1 source: the run
// says Dolby Vision is carried in HEVC outputs only, and the output is HDR10, tagged so.
func TestEncodeDolbyVisionAV1(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	if encoders, err := ffmpeg.GetEncoders(ctx); err != nil || !encoders.Has(string(ffmpeg.AV1EncoderSVTAV1)) {
		t.Skipf("%s not available (%v)", ffmpeg.AV1EncoderSVTAV1, err)
	}
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source, "--"+encoderFlagName, string(ffmpeg.AV1EncoderSVTAV1))
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if want := "WARNING: Dolby Vision is not kept: Dolby Vision is carried in HEVC outputs only, and libsvtav1 encodes AV1\n"; strings.Count(log, want) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	checkDVDropped(t, "libsvtav1", readDVOutput(t, ctx, output))
}

// TestEncodeRefusesDolbyVisionProfile5RPUs runs encode for real on a source carrying RPUs of
// profile 5 and no configuration record (MPEG-TS): refused, its base layer being no HDR10 picture,
// before anything is encoded.
func TestEncodeRefusesDolbyVisionProfile5RPUs(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv5.ts", dvProfile5TS)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	want := "dv5.ts carries Dolby Vision RPUs of profile 5 and no configuration record: its base layer is IPT-PQ-c2, no HDR10 picture"
	if err == nil || !strings.Contains(log, want) {
		t.Errorf("want refused with %q, got %v\n%s", want, err, log)
	}
	noOutput(t, output, log)
	if strings.Contains(log, "Finding optimal QP") {
		t.Errorf("want nothing encoded, got\n%s", log)
	}
}

// TestEncodeDolbyVisionOutputChecked runs encode for real (libx265) on the profile 8.1 source, the
// directory of its output holding a file of the user's named as the temporary name is but for its
// random part (".output.mkv.unchecked.mkv"), with an ffmpeg standing in for the remux of the
// output carrying Dolby Vision, written under a temporary name of its own beside the output:
//   - "check fails": the stand-in takes the RPUs out of what the remux wrote: the end check fails,
//     the run says so and remuxes again from the merged encodes, and the output is HDR10, tagged
//     with Dolby Vision dropped; the remux checked was never written at the output path.
//   - "remux fails": the stand-in exits with status 1 there: the run drops Dolby Vision, said, and
//     remuxes the merged encodes, ending with status 0 and an HDR10 output tagged so.
//
// Both leave the output and the user's file alone in its directory, the user's file as it was. The
// stand-in is a shell script: Unix alone.
func TestEncodeDolbyVisionOutputChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, action, warning string
	}{
		{"check fails",
			"  " + "\"$real\" \"$@\" || exit $?\n" +
				"  if [ -e \"$output\" ]; then : > \"$there\"; fi\n" +
				"  \"$real\" -loglevel error -nostdin -y -i \"$last\" -map 0 -c copy -bsf:v filter_units=remove_types=62 \"$last.stripped.mkv\" || exit $?\n" +
				"  exec mv \"$last.stripped.mkv\" \"$last\"\n",
			"WARNING: Dolby Vision is not kept: packet 1 (presentation timestamp 0) holds no RPU; writing the output again without it\n"},
		{"remux fails",
			"  echo 'made up' >&2\n  exit 1\n",
			"WARNING: Dolby Vision is not kept: the remux of the video carrying it failed: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			output, mark, there := filepath.Join(dir, "output.mkv"), filepath.Join(t.TempDir(), "remuxed"), filepath.Join(t.TempDir(), "output there")
			users := filepath.Join(dir, ".output.mkv.unchecked.mkv")
			if err := os.WriteFile(users, []byte("the user's"), 0o644); err != nil {
				t.Fatal(err)
			}
			standIn := filepath.Join(t.TempDir(), "ffmpeg")
			script := "#!/bin/sh\n" +
				"real=" + shellQuote(real) + "; output=" + shellQuote(output) + "; there=" + shellQuote(there) + "\n" +
				"eval \"last=\\${$#}\"\n" +
				"case \"$last\" in " + shellQuote(dir+"/.output.mkv.") + "*" + shellQuote(".unchecked.mkv") + ")\n" +
				"  if [ ! -e " + shellQuote(mark) + " ]; then\n" +
				"  : > " + shellQuote(mark) + "\n" +
				tc.action +
				"  fi;;\n" +
				"esac\n" +
				"exec \"$real\" \"$@\"\n"
			if err := os.WriteFile(standIn, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			log, _, err := dvEncode(t, dir, t.TempDir(), nil, source, "--"+ffmpegPathFlagName, standIn)
			if err != nil {
				t.Fatalf("encode: %s\n%s", err, log)
			}
			if _, err := os.Stat(mark); err != nil {
				t.Fatalf("the stand-in never met the remux under the temporary name: %s\n%s", err, log)
			}
			if _, err := os.Stat(there); err == nil {
				t.Errorf("the remux checked was written at the output path")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "output.mkv" && entry.Name() != filepath.Base(users) {
					t.Errorf("want the output and the user's file alone in its directory, found %s too", entry.Name())
				}
			}
			if content, err := os.ReadFile(users); err != nil || string(content) != "the user's" {
				t.Errorf("want the user's file as it was, got %q, %v", content, err)
			}
			if strings.Count(log, tc.warning) != 1 {
				t.Errorf("want %q once, got\n%s", tc.warning, log)
			}
			if strings.Contains(log, "Dolby Vision kept") {
				t.Errorf("want nothing said kept, got\n%s", log)
			}
			checkDVDropped(t, tc.name, readDVOutput(t, ctx, output))
		})
	}
}

// TestEncodeDolbyVisionInterruptedAtTheCheck runs encode for real (libx265) on the profile 8.1
// source with an ffprobe standing in that waits when it probes the output written under its
// temporary name, its end check, and interrupts sptenc then: the run says it was interrupted, and
// leaves no output, nothing under the temporary name and no temporary directory. The stand-in is a
// shell script and the signal SIGINT: Unix alone.
func TestEncodeDolbyVisionInterruptedAtTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script, and the test sends SIGINT")
	}
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	real, err := exec.LookPath(ffmpeg.FFProbeBinary)
	if err != nil {
		t.Fatal(err)
	}
	tmp, dir := t.TempDir(), t.TempDir()
	output, started := filepath.Join(dir, "output.mkv"), filepath.Join(t.TempDir(), "started")
	standIn := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in " + shellQuote(dir+"/.output.mkv.") + "*" + shellQuote(".unchecked.mkv") + ")\n" +
		"  : > " + shellQuote(started) + "; exec sleep 30;; esac; done\n" +
		"exec " + shellQuote(real) + " \"$@\"\n"
	if err = os.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := sptencCommand(ctx, []string{sptencBrightnessScorerEnv + "=1"}, "--"+ffprobePathFlagName, standIn, "encode",
		"--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+statsCacheDirFlagName, t.TempDir(),
		"--"+cacheProfileFlagName, "test", "--"+tmpDirFlagName, tmp, source, output)
	log := interruptOnceStarted(t, cmd, started, 5*time.Minute)
	if !strings.Contains(log, "Interrupted: ") {
		t.Errorf("want the run said interrupted, got\n%s", log)
	}
	noOutput(t, output, log)
	removedDir(t, tmp, log)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Errorf("want nothing left beside the output, found %s", entry.Name())
	}
}

// TestEncodeDolbyVisionCancelled runs encode for real (libx265) on the profile 8.1 source with a
// dovi_tool standing in whose injection waits, and interrupts sptenc once it started: the run says
// it was interrupted, warns of no Dolby Vision dropped, and leaves no output and no temporary
// directory. The stand-in is a shell script and the signal SIGINT: Unix alone.
func TestEncodeDolbyVisionCancelled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script, and the test sends SIGINT")
	}
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	real, err := exec.LookPath(dovitool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(t.TempDir(), "started")
	standIn := filepath.Join(t.TempDir(), "dovi_tool")
	script := "#!/bin/sh\ncase \"$1\" in inject-rpu) : > " + shellQuote(started) + "; exec sleep 30;; esac\nexec " + shellQuote(real) + " \"$@\"\n"
	if err = os.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp, dir := t.TempDir(), t.TempDir()
	output := filepath.Join(dir, "output.mkv")
	cmd := sptencCommand(ctx, []string{sptencBrightnessScorerEnv + "=1"}, "--"+doviToolPathFlagName, standIn, "encode",
		"--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+statsCacheDirFlagName, t.TempDir(),
		"--"+cacheProfileFlagName, "test", "--"+tmpDirFlagName, tmp, source, output)
	log := interruptOnceStarted(t, cmd, started, 5*time.Minute)
	if strings.Contains(log, "Dolby Vision is not kept") {
		t.Errorf("want no warning of Dolby Vision dropped, got\n%s", log)
	}
	noOutput(t, output, log)
	removedDir(t, tmp, log)
}

// TestEncodePreSplitDropsDolbyVision runs encode for real (libx265) on a pre-split directory whose
// one segment and original file carry Dolby Vision profile 8.1: a directory keeps dropping it,
// said, and the output is HDR10, tagged so.
func TestEncodePreSplitDropsDolbyVision(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	segments := t.TempDir()
	source := dvSource(t, ctx, segments, "seg_01.mkv", dvProfile81)
	original := filepath.Join(t.TempDir(), "original.mkv")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(original, data, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, segments, "--"+originalFileFlagName, original)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{
		"WARNING: segment seg_01.mkv, and with it every segment of " + filepath.Base(segments) + ", carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata\n",
		"WARNING: the original file original.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments\n",
	} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "Keeping Dolby Vision") || strings.Contains(log, "Dolby Vision kept") {
		t.Errorf("want nothing said kept, got\n%s", log)
	}
	checkDVDropped(t, "a pre-split directory", readDVOutput(t, ctx, output))
}

// TestCheckDolbyVisionOutput runs the check of an output on files muxed for the test: the profile
// 8.1 source checked against its own RPUs passes; against them reversed, or the same stream given
// its RPUs reversed checked against them in order, it finds the first frame carrying another
// frame's RPU; a stream starting with leading pictures without a timestamp is refused, and so are
// RPUs fewer than injected; a stream without any record, and the profile 7 source, are refused for
// their record.
func TestCheckDolbyVisionOutput(t *testing.T) {
	dvTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	source := dvSource(t, ctx, dir, "dv.mkv", dvProfile81)
	rpus, _ := dvShownRPUs(t, ctx, source)
	check := func(path string, rpus [][]byte) error {
		return checkDolbyVisionOutput(ctx, io.Discard, path, t.TempDir(), &dolbyVision{kept: true, rpus: rpus}, false)
	}
	if err := check(source, rpus); err != nil {
		t.Errorf("its own RPUs: want no error, got %s", err)
	}
	reversed := slices.Clone(rpus)
	slices.Reverse(reversed)
	const wrong = "frame 1 in presentation order does not carry the RPU injected for it"
	if err := check(source, reversed); err == nil || err.Error() != wrong {
		t.Errorf("its RPUs reversed: want %q, got %v", wrong, err)
	}
	// the same stream, its RPUs injected reversed
	work := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		if said, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %s\n%s", name, strings.Join(args, " "), err, said)
		}
	}
	run(ffmpeg.FFMPEGBinary, "-loglevel", "error", "-i", source, "-map", "0:V:0", "-c", "copy", "-bsf:v", "hevc_mp4toannexb,filter_units=remove_types=35|62",
		"-f", "hevc", filepath.Join(work, "base.hevc"))
	if err := dovitool.WriteRPUs(filepath.Join(work, "reversed.bin"), reversed); err != nil {
		t.Fatal(err)
	}
	if err := dovitool.Inject(ctx, filepath.Join(work, "base.hevc"), filepath.Join(work, "reversed.bin"), filepath.Join(work, "reversed.hevc"), nil); err != nil {
		t.Fatal(err)
	}
	run(mkvtoolnix.MKVMerge(), "-q", "-o", filepath.Join(work, "reversed.mkv"), "--default-duration", "0:24p", filepath.Join(work, "reversed.hevc"))
	if err := check(filepath.Join(work, "reversed.mkv"), rpus); err == nil || err.Error() != wrong {
		t.Errorf("a stream given its RPUs reversed: want %q, got %v", wrong, err)
	}
	if err := check(filepath.Join(work, "reversed.mkv"), reversed); err != nil {
		t.Errorf("a stream given its RPUs reversed, against them: want no error, got %s", err)
	}
	// records
	run(mkvtoolnix.MKVMerge(), "-q", "-o", filepath.Join(work, "base.mkv"), "--default-duration", "0:24p", filepath.Join(work, "base.hevc"))
	if err := check(filepath.Join(work, "base.mkv"), rpus); err == nil || err.Error() != "no Dolby Vision configuration record" {
		t.Errorf("no record: want it said, got %v", err)
	}
	// a file starting with leading pictures without a presentation timestamp, against the RPUs of
	// its frames: an output holds no such picture
	cut := dvSource(t, ctx, dir, "cut.mkv", dvOpenGOPCut)
	cutRPUs, _ := dvShownRPUs(t, ctx, cut)
	if err := check(cut, cutRPUs); err == nil || !strings.HasPrefix(err.Error(), "packet ") || !strings.HasSuffix(err.Error(), " has no presentation timestamp") {
		t.Errorf("leading pictures: want a packet without a timestamp refused, got %v", err)
	}
	// one RPU fewer than injected
	if err := check(source, append(slices.Clone(rpus), rpus[0])); err == nil || err.Error() != "48 frames carry an RPU where 49 RPUs were injected" {
		t.Errorf("an RPU more injected: want it said, got %v", err)
	}
	mel := dvSource(t, ctx, dir, "mel.mkv", dvProfile7MEL)
	melRPUs, _ := dvShownRPUs(t, ctx, mel)
	if err := check(mel, melRPUs); err == nil || !strings.HasPrefix(err.Error(), "a Dolby Vision configuration record of profile 7, compatibility 6, enhancement layer true") {
		t.Errorf("profile 7: want its record refused, got %v", err)
	}
}

// TestFramesRPUs holds the mapping of the RPUs of a stream's packets onto its frames, on literal
// packets (time base 1/1000) and frames (microseconds): in presentation order whatever the decode
// order; the packets of no frame left out, without a timestamp, with one lower than the others
// (the segment muxer's leading pictures), or in the middle (the leading pictures of a BLA picture);
// and refused, a frame decoded without a timestamp, two frames at one time, a frame no packet has,
// a packet holding no RPU, and two packets at one frame's time.
func TestFramesRPUs(t *testing.T) {
	rpu := func(b byte) []byte { return []byte{b} }
	packet := func(pts int64, b byte) ffmpeg.PacketRPU { return ffmpeg.PacketRPU{PTS: pts, HasPTS: true, RPU: rpu(b)} }
	untimed := func(b byte) ffmpeg.PacketRPU { return ffmpeg.PacketRPU{RPU: rpu(b)} }
	ms := func(times ...int) (frames []time.Duration) {
		for _, t := range times {
			frames = append(frames, time.Duration(t)*time.Millisecond)
		}
		return
	}
	decodeOrder := []ffmpeg.PacketRPU{packet(0, 1), packet(3, 4), packet(1, 2), packet(2, 3)}
	for _, tc := range []struct {
		name       string
		packets    []ffmpeg.PacketRPU
		frames     []time.Duration
		withoutPTS int
		rpus       [][]byte
		leftOut    int
		refusal    string
	}{
		{name: "reordered", packets: decodeOrder, frames: ms(0, 1, 2, 3), rpus: [][]byte{rpu(1), rpu(2), rpu(3), rpu(4)}},
		{name: "leading pictures without timestamps", packets: append([]ffmpeg.PacketRPU{packet(0, 1), untimed(7), untimed(8)}, decodeOrder[1:]...),
			frames: ms(0, 1, 2, 3), rpus: [][]byte{rpu(1), rpu(2), rpu(3), rpu(4)}, leftOut: 2},
		{name: "leading pictures with lower timestamps", packets: []ffmpeg.PacketRPU{packet(10, 9), packet(1, 7), packet(2, 8), packet(11, 1)},
			frames: ms(10, 11), rpus: [][]byte{rpu(9), rpu(1)}, leftOut: 2},
		{name: "leading pictures in the middle", packets: []ffmpeg.PacketRPU{packet(0, 1), packet(4, 5), packet(2, 3), packet(3, 4), packet(5, 6)},
			frames: ms(0, 4, 5), rpus: [][]byte{rpu(1), rpu(5), rpu(6)}, leftOut: 2},
		{name: "a frame without a timestamp", packets: decodeOrder, frames: ms(0, 1, 2), withoutPTS: 1,
			refusal: "1 frame was decoded without a presentation timestamp"},
		{name: "two frames at one time", packets: decodeOrder, frames: ms(0, 1, 1, 2),
			refusal: "two frames were decoded at 1ms"},
		{name: "a frame no packet has", packets: decodeOrder, frames: ms(0, 1, 2, 3, 4),
			refusal: "5 frames decoded where 4 of its 4 packets have their timestamps"},
		{name: "no RPU", packets: []ffmpeg.PacketRPU{packet(0, 1), {PTS: 1, HasPTS: true}}, frames: ms(0, 1),
			refusal: "packet 2 (presentation timestamp 1) holds no RPU"},
		{name: "a timestamp twice", packets: []ffmpeg.PacketRPU{packet(0, 1), packet(0, 2)}, frames: ms(0),
			refusal: "packets 1 and 2 have the presentation timestamp of the frame at 0s"},
	} {
		rpus, leftOut, err := framesRPUs(tc.packets, "1/1000", tc.frames, tc.withoutPTS)
		if !slices.EqualFunc(rpus, tc.rpus, bytes.Equal) || leftOut != tc.leftOut || (tc.refusal == "") != (err == nil) || (err != nil && err.Error() != tc.refusal) {
			t.Errorf("%s: want %v, %d and %q, got %v, %d and %v", tc.name, tc.rpus, tc.leftOut, tc.refusal, rpus, leftOut, err)
		}
	}
}

// TestPresentationRPUs holds the reading of the RPUs of an output, on literal packets: sorted by
// their timestamps; refused, a packet without a timestamp, one without an RPU, and a timestamp
// twice.
func TestPresentationRPUs(t *testing.T) {
	rpu := func(b byte) []byte { return []byte{b} }
	packet := func(pts int64, b byte) ffmpeg.PacketRPU { return ffmpeg.PacketRPU{PTS: pts, HasPTS: true, RPU: rpu(b)} }
	for _, tc := range []struct {
		name    string
		packets []ffmpeg.PacketRPU
		rpus    [][]byte
		refusal string
	}{
		{name: "reordered", packets: []ffmpeg.PacketRPU{packet(0, 1), packet(2, 3), packet(1, 2)}, rpus: [][]byte{rpu(1), rpu(2), rpu(3)}},
		{name: "no timestamp", packets: []ffmpeg.PacketRPU{packet(0, 1), {RPU: rpu(2)}}, refusal: "packet 2 has no presentation timestamp"},
		{name: "no RPU", packets: []ffmpeg.PacketRPU{{PTS: 4, HasPTS: true}}, refusal: "packet 1 (presentation timestamp 4) holds no RPU"},
		{name: "a timestamp twice", packets: []ffmpeg.PacketRPU{packet(0, 1), packet(0, 2)}, refusal: "two packets have the presentation timestamp 0"},
	} {
		rpus, err := presentationRPUs(tc.packets)
		if !slices.EqualFunc(rpus, tc.rpus, bytes.Equal) || (tc.refusal == "") != (err == nil) || (err != nil && err.Error() != tc.refusal) {
			t.Errorf("%s: want %v and %q, got %v and %v", tc.name, tc.rpus, tc.refusal, rpus, err)
		}
	}
}

// TestPrintDolbyVisionPlan holds what encode says of the Dolby Vision of a source before the
// search, on literal plans: kept from profile 8.1, from profile 7 MEL, from profile 7 FEL (the
// enhancement layer said lost, the shot metadata said measured on the composed pictures), from a
// profile 7 source dovi_tool could not tell; and dropped, with the warning of the dynamic metadata
// dropped and the cause.
func TestPrintDolbyVisionPlan(t *testing.T) {
	record := &ffmpeg.DolbyVisionRecord{Profile: 7, BLCompatibilityID: 6, RPUPresent: true, ELPresent: true, BLPresent: true}
	source := func(dv *dolbyVision) hdrSource {
		return hdrSource{pq: true, sideData: ffmpeg.HDRSideData{DolbyVision: record, DolbyVisionRPU: true}, dolbyVision: dv}
	}
	two := []ffmpeg.PacketRPU{{RPU: []byte{1}}, {RPU: []byte{2}}}
	const (
		l1      = "\tThe Dolby Vision shot metadata (L1) of the output is the source's, measured on the source's pictures, not on the encode's\n"
		l1FEL   = "\tThe Dolby Vision shot metadata (L1) of the output is the source's, measured on the source's pictures composed with their enhancement layer, not on the encode's\n"
		fel     = "WARNING: x.mkv carries a Dolby Vision full enhancement layer (FEL), picture data the output does not carry: its pictures are the base layer's, with the RPUs' mapping, not the enhancement layer's residual\n"
		dropped = "WARNING: x.mkv carries Dolby Vision (profile 7, compatibility 6) dynamic metadata and a Dolby Vision enhancement layer, which the output does not carry: the output is HDR10, its base layer and static metadata\n"
	)
	for _, tc := range []struct {
		name string
		dv   *dolbyVision
		want string
	}{
		{"8.1", &dolbyVision{kept: true, sourceProfile: "8.1", packets: two, nbRPUs: 2},
			"Keeping Dolby Vision as profile 8.1 (source profile 8.1), 2 RPUs read from its 2 packets, put on its frames once they are counted\n" + l1},
		{"7 MEL", &dolbyVision{kept: true, sourceProfile: "7 MEL", mode: 2, packets: two[:1], nbRPUs: 1},
			"Keeping Dolby Vision as profile 8.1 (source profile 7 MEL), 1 RPU read from its 1 packet, put on its frames once they are counted\n" + l1},
		{"7 FEL", &dolbyVision{kept: true, sourceProfile: "7 FEL", fel: true, mode: 2, packets: two, nbRPUs: 1},
			"Keeping Dolby Vision as profile 8.1 (source profile 7 FEL), 1 RPU read from its 2 packets, put on its frames once they are counted\n" + fel + l1FEL},
		{"7 unknown", &dolbyVision{kept: true, sourceProfile: "7", mode: 2, packets: two, nbRPUs: 2, layerUnknown: "it names none"},
			"Keeping Dolby Vision as profile 8.1 (source profile 7), 2 RPUs read from its 2 packets, put on its frames once they are counted\n" +
				"WARNING: dovi_tool could not tell whether the Dolby Vision enhancement layer of x.mkv is a minimal or a full one (it names none): it may carry picture data, which the output does not carry\n" + l1},
		{"dropped", &dolbyVision{dropped: "a cause"}, dropped + "WARNING: Dolby Vision is not kept: a cause\n"},
	} {
		var w bytes.Buffer
		printDolbyVisionPlan(&w, "x.mkv", source(tc.dv))
		if w.String() != tc.want {
			t.Errorf("%s: want\n%s\ngot\n%s", tc.name, tc.want, w.String())
		}
	}
	// HDR10+ beside it, still dropped: the warning names it alone, and what the output is
	for _, tc := range []struct {
		name string
		dv   *dolbyVision
		want string
	}{
		{"kept", &dolbyVision{kept: true, sourceProfile: "7 FEL", fel: true, mode: 2, packets: two, nbRPUs: 2},
			"WARNING: x.mkv carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10 and Dolby Vision profile 8.1\n" +
				"Keeping Dolby Vision as profile 8.1 (source profile 7 FEL), 2 RPUs read from its 2 packets, put on its frames once they are counted\n" + fel + l1FEL},
		{"dropped", &dolbyVision{dropped: "a cause"},
			"WARNING: x.mkv carries Dolby Vision (profile 7, compatibility 6) and HDR10+ dynamic metadata and a Dolby Vision enhancement layer, which the output does not carry: the output is HDR10, its base layer and static metadata\n" +
				"WARNING: Dolby Vision is not kept: a cause\n"},
	} {
		withHDR10Plus := source(tc.dv)
		withHDR10Plus.sideData.HDR10Plus = true
		var w bytes.Buffer
		printDolbyVisionPlan(&w, "x.mkv", withHDR10Plus)
		if w.String() != tc.want {
			t.Errorf("HDR10+, %s: want\n%s\ngot\n%s", tc.name, tc.want, w.String())
		}
	}
}

// TestMapDolbyVisionFrames puts the RPUs of literal packets on the frames of a literal count: one
// per frame keeps it, the RPU file written in their order and the packets of no frame said left
// out; a count whose timestamps are not every frame's, and a frame without its packet, drop it,
// said, and the tag of the output then names it dropped.
func TestMapDolbyVisionFrames(t *testing.T) {
	packets := []ffmpeg.PacketRPU{{PTS: 0, HasPTS: true, RPU: []byte{1}}, {RPU: []byte{9}}, {PTS: 42, HasPTS: true, RPU: []byte{2}}}
	const warning = "WARNING: Dolby Vision is not kept: %s; the output is HDR10, its base layer and static metadata\n"
	for _, tc := range []struct {
		name    string
		counted ffmpeg.FFProbeBinaryStream
		want    string
	}{
		{"kept", ffmpeg.FFProbeBinaryStream{NbReadFrames: 2, ReadFramesPTS: []time.Duration{0, 42 * time.Millisecond}},
			"\tLeft out the RPUs of 1 packet the decoder shows no frame of\n"},
		{"timestamps not every frame's", ffmpeg.FFProbeBinaryStream{NbReadFrames: 3, ReadFramesPTS: []time.Duration{0, 42 * time.Millisecond}},
			fmt.Sprintf(warning, "the timestamps of 2 frames were read where 3 frames were counted")},
		{"a frame without its packet", ffmpeg.FFProbeBinaryStream{NbReadFrames: 3, ReadFramesPTS: []time.Duration{0, 42 * time.Millisecond, 84 * time.Millisecond}},
			fmt.Sprintf(warning, "its RPUs do not map onto its frames: 3 frames decoded where 2 of its 3 packets have their timestamps")},
	} {
		dv := &dolbyVision{kept: true, sourceProfile: "8.1", packets: slices.Clone(packets), timeBase: "1/1000"}
		source := hdrSource{pq: true, sideData: ffmpeg.HDRSideData{DolbyVision: &ffmpeg.DolbyVisionRecord{Profile: 8, BLCompatibilityID: 1}}, dolbyVision: dv}
		dir := t.TempDir()
		var w bytes.Buffer
		mapDolbyVisionFrames(&w, source, &tc.counted, dir)
		kept := tc.name == "kept"
		if w.String() != tc.want || dv.kept != kept {
			t.Errorf("%s: want %q and kept %t, got %q and %t", tc.name, tc.want, kept, w.String(), dv.kept)
		}
		if kept {
			written, err := dovitool.ReadRPUs(dv.rpusPath)
			if want := [][]byte{{1}, {2}}; err != nil || !slices.EqualFunc(written, want, bytes.Equal) || !slices.EqualFunc(dv.rpus, want, bytes.Equal) || dv.leftOut != 1 {
				t.Errorf("%s: want the RPUs 1 then 2 written and kept, 1 left out, got %v, %v, %d (%v)", tc.name, written, dv.rpus, dv.leftOut, err)
			}
		}
		if dropped := slices.Contains(source.droppedDynamicMetadata(), metadata.DynamicMetadataDolbyVision); dropped == kept {
			t.Errorf("%s: want Dolby Vision tagged dropped %t, got %t", tc.name, !kept, dropped)
		}
	}
}

// TestDolbyVisionTag holds the value of sptenc_hdr_dolby_vision: none unless kept, the source's
// RPUs or their conversion named.
func TestDolbyVisionTag(t *testing.T) {
	for _, tc := range []struct {
		dv   *dolbyVision
		want string
	}{
		{nil, ""},
		{&dolbyVision{dropped: "a cause", sourceProfile: "8.1"}, ""},
		{&dolbyVision{kept: true, sourceProfile: "8.1", doviToolVersion: "2.3.5", mkvmergeVersion: "v82.0"},
			"profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool 2.3.5, mkvmerge v82.0"},
		{&dolbyVision{kept: true, sourceProfile: "7 FEL", mode: 2, doviToolVersion: "2.3.5", mkvmergeVersion: "v82.0"},
			"profile 8.1 from source profile 7 FEL, RPUs converted by mode 2, dovi_tool 2.3.5, mkvmerge v82.0"},
	} {
		if got := tc.dv.tag(); got != tc.want {
			t.Errorf("%+v: want %q, got %q", tc.dv, tc.want, got)
		}
	}
}

// TestWriteEncoderTag: the encoder tag of the merged encodes given to mkvmerge as a tags file, a
// value holding characters XML escapes written escaped.
func TestWriteEncoderTag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tags.xml")
	if err := writeEncoderTag(path, `Lavc x265 <a & "é">`); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "<String>Lavc x265 &lt;a &amp; &#34;é&#34;&gt;</String>"; !strings.Contains(string(data), want) {
		t.Errorf("want %q in\n%s", want, data)
	}
}

// TestCheckDynamicMetadataTools runs check for real with dovi_tool and hdr10plus_tool in the PATH,
// then without them: each has its row, saying its version, then that it is missing, its first line
// alone (the command line run left out), its label saying what it is for, and the status of check is the same both ways; without
// them in the PATH, hdr10plus_tool given by --hdr10plus-tool-path is found.
func TestCheckDynamicMetadataTools(t *testing.T) {
	dvTools(t)
	hpTools(t)
	run := func(env []string) (string, error) {
		cmd := sptencCommand(t.Context(), env, "check")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, io.Discard
		err := cmd.Run()
		return out.String(), err
	}
	with, withErr := run(nil)
	without, withoutErr := run([]string{"PATH=" + pathWithoutDoviTool(t)})
	doviTool, _ := dvVersions(t)
	row := func(log, tool string) string {
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, tool) && !strings.Contains(line, "Dynamic HDR metadata") {
				return line
			}
		}
		return ""
	}
	for tool, version := range map[string]string{"dovi_tool": doviTool, "hdr10plus_tool": hpVersion(t)} {
		if got := row(with, tool); !strings.Contains(got, "✅") || !strings.Contains(got, version) {
			t.Errorf("with %s: want its row saying %s, got %q\n%s", tool, version, got, with)
		}
		if got := row(without, tool); !strings.Contains(got, "❌") || strings.Contains(without, "--version") {
			t.Errorf("without %s: want its row saying it is missing, without the command line, got %q\n%s", tool, got, without)
		}
	}
	for _, log := range []string{with, without} {
		for _, label := range []string{"dovi_tool (Dolby Vision)", "hdr10plus_tool (HDR10+)", "mkvmerge (both)", "mkvextract (both)"} {
			if got, _, _ := strings.Cut(row(log, label), "│"); strings.TrimSpace(got) != label {
				t.Errorf("want a row labelled %q, got\n%s", label, log)
			}
		}
	}
	// given by its flag, outside the PATH
	real, err := exec.LookPath(hdr10plustool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	cmd := sptencCommand(t.Context(), []string{"PATH=" + pathWithoutDoviTool(t)}, "--"+hdr10PlusToolPathFlagName, real, "check")
	var flagged bytes.Buffer
	cmd.Stdout, cmd.Stderr = &flagged, io.Discard
	_ = cmd.Run()
	if got := row(flagged.String(), "hdr10plus_tool"); !strings.Contains(got, "✅") || !strings.Contains(got, hpVersion(t)) {
		t.Errorf("given by --%s: want its row saying its version, got %q\n%s", hdr10PlusToolPathFlagName, got, flagged.String())
	}
	if !strings.Contains(with, "Dynamic HDR metadata (optional)") {
		t.Errorf("want the table named, got\n%s", with)
	}
	if (withErr == nil) != (withoutErr == nil) {
		t.Errorf("want the same status with and without dovi_tool and hdr10plus_tool, got %v and %v", withErr, withoutErr)
	}
}

// TestCarryDynamicMetadataKeepsTheTrackProperties runs carryDynamicMetadata on a libx265 encode
// of a profile 8.1 source, video alone in Matroska as sptenc's merged encodes are, and compares
// what mkvmerge -J reads of the video track of the file it returns with what it reads of the
// encode's: every property mkvmerge is given from the encode's track (the colour description, the
// mastering display and light level, the chroma siting, the language, the default flag, the encoder
// tag) and the default duration mkvpropedit sets, the encode given a language and no default flag
// so that both differ from what mkvmerge writes of a raw stream. ffprobe reads the colours from the
// stream's VUI whatever the container says, so this compares the container itself.
func TestCarryDynamicMetadataKeepsTheTrackProperties(t *testing.T) {
	dvTools(t)
	ctx := context.Background()
	work := t.TempDir()
	merged, dv := dvMergedEncode(t, ctx, work)
	var said strings.Builder
	carried, err := carryDynamicMetadata(ctx, &said, merged, []dynamicMetadataCarrier{dolbyVisionCarrier{dv}}, work, false)
	if err != nil || carried == merged || !dv.kept {
		t.Fatalf("want an intermediate carrying Dolby Vision, got %q, %v, kept %t\n%s", carried, err, dv.kept, said.String())
	}
	properties := func(path string) map[string]string {
		id, err := mkvtoolnix.Identify(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, track := range id.Tracks {
			if track.Type == "video" {
				out := make(map[string]string, len(track.Properties))
				for name, raw := range track.Properties {
					out[name] = string(raw)
				}
				return out
			}
		}
		t.Fatalf("no video track in %s", path)
		return nil
	}
	want, got := properties(merged), properties(carried)
	for _, name := range []string{"chroma_siting", "chromaticity_coordinates", "white_color_coordinates",
		"color_matrix_coefficients", "color_primaries", "color_range", "color_transfer_characteristics",
		"max_content_light", "max_frame_light", "max_luminance", "min_luminance",
		"default_duration", "default_track", "language", "tag_encoder", "pixel_dimensions", "display_dimensions"} {
		if _, found := want[name]; !found {
			t.Errorf("the encode's track has no %s: the test compares nothing of it", name)
			continue
		}
		if got[name] != want[name] && !sameFloat32s(got[name], want[name]) {
			t.Errorf("%s: want %s, got %s", name, want[name], got[name])
		}
	}
}

// sameFloat32s reports whether two lists of numbers as mkvmerge -J writes them (one, or several
// separated by commas, quoted or not) are the same once each is rounded to a float32: mkvmerge
// v82.0 writes the floats of a mastering display in 4 bytes, ffmpeg in 8, and the minimum luminance
// ffmpeg wrote as 0.0001 came back from mkvmerge's file as 9.999999747378752e-05, float32(0.0001).
func sameFloat32s(a, b string) bool {
	split := func(s string) []string { return strings.Split(strings.Trim(s, `"`), ",") }
	as, bs := split(a), split(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		x, errX := strconv.ParseFloat(as[i], 64)
		y, errY := strconv.ParseFloat(bs[i], 64)
		if errX != nil || errY != nil || float32(x) != float32(y) {
			return false
		}
	}
	return true
}

// dvMergedEncode makes in work what carryDynamicMetadata is given: a libx265 encode of a profile 8.1
// source, video alone in Matroska as sptenc's merged encodes are, given a language and no default
// flag, and the source's Dolby Vision kept, its RPUs written in an RPU file.
func dvMergedEncode(t *testing.T, ctx context.Context, work string) (merged string, dv *dolbyVision) {
	t.Helper()
	source := dvSource(t, ctx, work, "dv.mkv", dvProfile81)
	rpus, _ := dvShownRPUs(t, ctx, source)
	merged = filepath.Join(work, "merged.mkv")
	if said, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-i", source, "-map", "0:V:0",
		"-c:v", "libx265", "-x265-params", "log-level=error", "-pix_fmt", "yuv420p10le",
		"-metadata:s:v:0", "language=fre", "-disposition:v:0", "0", merged).CombinedOutput(); err != nil {
		t.Fatalf("%s\n%s", err, said)
	}
	rpusPath := filepath.Join(work, "rpus.bin")
	if err := dovitool.WriteRPUs(rpusPath, rpus); err != nil {
		t.Fatal(err)
	}
	return merged, &dolbyVision{kept: true, rpus: rpus, rpusPath: rpusPath}
}

// fakeCarrier is a dynamic metadata carrier for the tests of carryDynamicMetadata: its injection
// copies the stream, adding nothing, and its check fails on the files whose names failOn holds
// (the base name; "*" for any), counting its injections and checks.
type fakeCarrier struct {
	isKept     bool
	altered    bool // by alteringCarrier
	cause      string
	failOn     string
	injections int
	checks     int
}

func (c *fakeCarrier) name() string             { return "Fake" }
func (c *fakeCarrier) kept() bool               { return c.isKept }
func (c *fakeCarrier) drop(cause string)        { c.isKept, c.cause = false, cause }
func (c *fakeCarrier) dropped() string          { return c.cause }
func (c *fakeCarrier) adds(ffmpeg.NALUnit) bool { return false }
func (c *fakeCarrier) carried() string          { return "Fake kept" }
func (c *fakeCarrier) inject(_ context.Context, stream, output string, _ func(error)) error {
	c.injections++
	content, err := os.ReadFile(stream)
	if err != nil {
		return err
	}
	return os.WriteFile(output, content, 0o644)
}
func (c *fakeCarrier) check(_ context.Context, _ io.Writer, path, _ string, _ bool) error {
	c.checks++
	if c.failOn == "*" || c.failOn == filepath.Base(path) {
		return errors.New("made up")
	}
	return nil
}

// TestCarryDynamicMetadataKeepsTheOthers holds that one carrier failing its own check drops it
// alone: with a carrier whose check of the intermediate fails beside Dolby Vision, the intermediate
// is written again from the encodes with Dolby Vision alone, which it carries, each frame its own
// RPU; and checkCarriedOutput, given an output that one fails and Dolby Vision passes, drops that
// one alone and asks for the output to be written again, carryDynamicMetadata then writing it with
// Dolby Vision alone.
func TestCarryDynamicMetadataKeepsTheOthers(t *testing.T) {
	dvTools(t)
	ctx := context.Background()
	work := t.TempDir()
	merged, dv := dvMergedEncode(t, ctx, work)
	// before the remux
	fake := &fakeCarrier{isKept: true, failOn: "*"}
	var said strings.Builder
	carried, err := carryDynamicMetadata(ctx, &said, merged, []dynamicMetadataCarrier{fake, dolbyVisionCarrier{dv}}, work, false)
	if err != nil || carried == merged || !dv.kept || fake.kept() {
		t.Fatalf("want an intermediate carrying Dolby Vision alone, got %q, %v, Dolby Vision kept %t, the other kept %t\n%s",
			carried, err, dv.kept, fake.kept(), said.String())
	}
	if want := "WARNING: Fake is not kept: the check of the stream carrying it failed: made up\n"; said.String() != want {
		t.Errorf("want %q, got %q", want, said.String())
	}
	if fake.injections != 1 || fake.checks != 1 {
		t.Errorf("want the other injected and checked once, got %d and %d", fake.injections, fake.checks)
	}
	if err = checkDolbyVisionOutput(ctx, io.Discard, carried, t.TempDir(), dv, false); err != nil {
		t.Errorf("the intermediate written again: %s", err)
	}
	// after the remux, the intermediate standing for the output
	fake = &fakeCarrier{isKept: true, failOn: filepath.Base(carried)}
	said.Reset()
	carriers := []dynamicMetadataCarrier{fake, dolbyVisionCarrier{dv}}
	redo, err := checkCarriedOutput(ctx, &said, carried, carriers, work, false)
	if err != nil || !redo || !dv.kept || fake.kept() {
		t.Fatalf("want the output written again, Dolby Vision kept, got %t, %v, %t and %t", redo, err, dv.kept, fake.kept())
	}
	if want := "WARNING: Fake is not kept: made up; writing the output again without it\n"; said.String() != want {
		t.Errorf("want %q, got %q", want, said.String())
	}
	said.Reset()
	again, err := carryDynamicMetadata(ctx, &said, merged, carriers, work, false)
	if err != nil || again == merged || fake.injections != 0 || said.String() != "" {
		t.Fatalf("want it written again with Dolby Vision alone, got %q, %v, the other injected %d times\n%s", again, err, fake.injections, said.String())
	}
	if err = checkDolbyVisionOutput(ctx, io.Discard, again, t.TempDir(), dv, false); err != nil {
		t.Errorf("the output written again: %s", err)
	}
}

// TestCompareAccessUnits compares streams NAL unit by NAL unit, access unit by access unit, on
// literal streams: the encodes, two access units of a slice and a mastering display SEI, the first
// and the third keyframes, the parameter sets of their decoder configuration in-band in the third.
// Accepted: what Dolby Vision adds (an access unit delimiter and an RPU in every one), an RPU in
// place of one the encodes hold, the decoder configuration (its parameter sets and its SEI message,
// in its order) before the first keyframe and its parameter sets before a later keyframe whose
// packet holds none, and with the HDR10+ carrier the SEI it adds. Refused, each with what differs:
// every other unit added, missing, moved or of other bytes (the mastering display SEI with one byte
// changed, beside both carriers), the decoder configuration before a keyframe whose packet holds
// parameter sets, before a frame that is no keyframe, in part, or its SEI message before a later
// keyframe, two RPUs in an access unit, and other timestamps, keyframe flags, counts or time base.
func TestCompareAccessUnits(t *testing.T) {
	unit := ffmpeg.NewNALUnit
	var (
		vps, sps, pps = unit([]byte{32 << 1, 1, 0x0c}), unit([]byte{33 << 1, 1, 0x01}), unit([]byte{34 << 1, 1, 0xc1})
		options       = unit([]byte{39 << 1, 1, 5, 3, 'x', '2', '6'})
		mastering     = unit([]byte{39 << 1, 1, 137, 2, 0x33, 0x44})
		altered       = unit([]byte{39 << 1, 1, 137, 2, 0x33, 0x45})
		slice1        = unit([]byte{20 << 1, 1, 0xa1})
		slice2        = unit([]byte{1 << 1, 1, 0xa2})
		slice3        = unit([]byte{21 << 1, 1, 0xa3})
		aud           = unit([]byte{35 << 1, 1, 0x50})
		rpu1, rpu2    = unit([]byte{62 << 1, 1, 0x19, 1}), unit([]byte{62 << 1, 1, 0x19, 2})
		hdr10Plus     = unit([]byte{39 << 1, 1, 4, 9, 0xb5, 0, 0x3c, 0, 1, 4, 1})
	)
	encodes := func() ffmpeg.NALUnitsStream {
		return ffmpeg.NALUnitsStream{TimeBase: "1/1000", Configuration: []ffmpeg.NALUnit{vps, sps, pps, options},
			AccessUnits: []ffmpeg.AccessUnit{
				{PTS: "0", DTS: "N/A", Keyframe: true, Units: []ffmpeg.NALUnit{mastering, slice1}},
				{PTS: "42", DTS: "0", Units: []ffmpeg.NALUnit{slice2}},
				{PTS: "83", DTS: "42", Keyframe: true, Units: []ffmpeg.NALUnit{mastering, slice3}},
			}}
	}
	carrying := func(units ...[]ffmpeg.NALUnit) ffmpeg.NALUnitsStream {
		s := encodes()
		for i := range s.AccessUnits {
			s.AccessUnits[i].Units = units[i]
		}
		return s
	}
	u := func(units ...ffmpeg.NALUnit) []ffmpeg.NALUnit { return units }
	dv := []dynamicMetadataCarrier{dolbyVisionCarrier{&dolbyVision{kept: true}}}
	withHDR10Plus := append(slices.Clone(dv), keptHDR10PlusCarrier())
	// the encodes with an RPU of their own in the second access unit, which Dolby Vision replaces
	withRPU := encodes()
	withRPU.AccessUnits[1].Units = u(slice2, rpu1)
	for _, tc := range []struct {
		name     string
		encodes  ffmpeg.NALUnitsStream
		got      ffmpeg.NALUnitsStream
		carriers []dynamicMetadataCarrier
		refusal  string
	}{
		{"Dolby Vision added", encodes(), carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv, ""},
		{"an RPU replaced", withRPU, carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv, ""},
		{"the configuration in-band", encodes(),
			carrying(u(aud, vps, sps, pps, options, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, vps, sps, pps, mastering, slice3, rpu1)), dv, ""},
		{"HDR10+ added", encodes(),
			carrying(u(aud, mastering, hdr10Plus, slice1, rpu1), u(aud, hdr10Plus, slice2, rpu2), u(aud, mastering, hdr10Plus, slice3, rpu1)), withHDR10Plus, ""},
		{"an SEI byte changed", encodes(), carrying(u(aud, altered, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 39 and 6 bytes whose bytes are not the encodes'"},
		{"an SEI byte changed beside HDR10+", encodes(),
			carrying(u(aud, mastering, hdr10Plus, slice1, rpu1), u(aud, hdr10Plus, slice2, rpu2), u(aud, altered, hdr10Plus, slice3, rpu1)), withHDR10Plus,
			"access unit 3 (presentation timestamp 83): a NAL unit of type 39 and 6 bytes whose bytes are not the encodes'"},
		{"HDR10+ without its carrier", encodes(), carrying(u(aud, mastering, hdr10Plus, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 39 and 11 bytes where the encodes hold a NAL unit of type 20 and 3 bytes"},
		{"an SEI missing", encodes(), carrying(u(aud, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 20 and 3 bytes where the encodes hold a NAL unit of type 39 and 6 bytes"},
		{"a unit more", encodes(), carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 2 (presentation timestamp 42): a NAL unit of type 1 and 3 bytes the encodes do not hold"},
		{"units moved", encodes(), carrying(u(aud, slice1, mastering, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 20 and 3 bytes where the encodes hold a NAL unit of type 39 and 6 bytes"},
		{"the configuration where the packet holds parameter sets", carrying(u(vps, sps, pps, mastering, slice1), u(slice2), u(mastering, slice3)),
			carrying(u(aud, vps, sps, pps, options, vps, sps, pps, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 39 and 7 bytes where the encodes hold a NAL unit of type 39 and 6 bytes"},
		{"the parameter sets before no keyframe", encodes(),
			carrying(u(aud, mastering, slice1, rpu1), u(aud, vps, sps, pps, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 2 (presentation timestamp 42): a NAL unit of type 32 and 3 bytes where the encodes hold a NAL unit of type 1 and 3 bytes"},
		{"the configuration in part", encodes(),
			carrying(u(aud, vps, sps, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): a NAL unit of type 32 and 3 bytes where the encodes hold a NAL unit of type 39 and 6 bytes"},
		{"its SEI before a later keyframe", encodes(),
			carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, vps, sps, pps, options, mastering, slice3, rpu1)), dv,
			"access unit 3 (presentation timestamp 83): a NAL unit of type 39 and 7 bytes where the encodes hold a NAL unit of type 39 and 6 bytes"},
		{"two RPUs", encodes(), carrying(u(aud, mastering, slice1, rpu1, rpu2), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1)), dv,
			"access unit 1 (presentation timestamp 0): two NAL units of type 62 added by Dolby Vision"},
		{"a timestamp", encodes(), func() ffmpeg.NALUnitsStream {
			s := carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1))
			s.AccessUnits[1].PTS = "43"
			return s
		}(), dv, "access unit 2 (presentation timestamp 42): timestamps 43 and 0, keyframe false, where the encodes' are 42 and 0, keyframe false"},
		{"a keyframe flag", encodes(), func() ffmpeg.NALUnitsStream {
			s := carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1))
			s.AccessUnits[2].Keyframe = false
			return s
		}(), dv, "access unit 3 (presentation timestamp 83): timestamps 83 and 42, keyframe false, where the encodes' are 83 and 42, keyframe true"},
		{"an access unit less", encodes(), func() ffmpeg.NALUnitsStream {
			s := carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1))
			s.AccessUnits = s.AccessUnits[:2]
			return s
		}(), dv, "2 access units where the encodes hold 3"},
		{"a time base", encodes(), func() ffmpeg.NALUnitsStream {
			s := carrying(u(aud, mastering, slice1, rpu1), u(aud, slice2, rpu2), u(aud, mastering, slice3, rpu1))
			s.TimeBase = "1/90000"
			return s
		}(), dv, "time base 1/90000 where the encodes have 1/1000"},
	} {
		err := compareAccessUnits(tc.encodes, tc.got, tc.carriers)
		switch {
		case tc.refusal == "" && err != nil:
			t.Errorf("%s: want it accepted, got %v", tc.name, err)
		case tc.refusal != "" && (err == nil || err.Error() != tc.refusal):
			t.Errorf("%s: want %q, got %v", tc.name, tc.refusal, err)
		}
	}
}

// TestCarryDynamicMetadataRefusesAnAlteredUnit runs carryDynamicMetadata with a carrier whose
// injection changes one byte of the first SEI message of libx265's options it finds in the stream
// (the letters "x265"), beside Dolby Vision, before it and after it: the stream it wrote, compared
// with the one it was given, drops it alone, said with the unit that differs, and the intermediate
// carries Dolby Vision, each frame its own RPU. Then, with an mkvextract standing in that cuts the
// stream it writes in half, a step the carriers share, the check of the intermediate against the
// encodes drops both, said, and the merged encodes are returned. The stand-in is a shell script:
// that part on Unix alone.
func TestCarryDynamicMetadataRefusesAnAlteredUnit(t *testing.T) {
	dvTools(t)
	ctx := context.Background()
	work := t.TempDir()
	merged, kept := dvMergedEncode(t, ctx, work)
	for _, altered := range []string{"first", "second"} {
		t.Run(altered, func(t *testing.T) {
			altering := &alteringCarrier{fakeCarrier{isKept: true}}
			dv := &dolbyVision{kept: true, rpus: kept.rpus, rpusPath: kept.rpusPath}
			carriers := []dynamicMetadataCarrier{altering, dolbyVisionCarrier{dv}}
			if altered == "second" {
				carriers = []dynamicMetadataCarrier{dolbyVisionCarrier{dv}, altering}
			}
			var said strings.Builder
			carried, err := carryDynamicMetadata(ctx, &said, merged, carriers, t.TempDir(), false)
			if err != nil || carried == merged || !dv.kept || altering.kept() || !altering.altered {
				t.Fatalf("want the other dropped alone and an intermediate, got %q, %v, Dolby Vision kept %t, the other kept %t, altered %t\n%s",
					carried, err, dv.kept, altering.kept(), altering.altered, said.String())
			}
			want := "WARNING: Fake is not kept: its injection changed the stream beyond what it adds: NAL unit "
			if !strings.HasPrefix(said.String(), want) || !strings.Contains(said.String(), ", a NAL unit of type 39 and ") ||
				!strings.HasSuffix(said.String(), " bytes, holds other bytes in the stream it wrote\n") || strings.Count(said.String(), "WARNING") != 1 {
				t.Errorf("want %q… once and no other warning, got\n%s", want, said.String())
			}
			if err = checkDolbyVisionOutput(ctx, io.Discard, carried, t.TempDir(), dv, false); err != nil {
				t.Errorf("the intermediate: %s", err)
			}
		})
	}
	t.Run("a shared step", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the stand-in is a shell script")
		}
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not found")
		}
		mkvtoolnixStandIns(t, "", dvTruncatingMKVExtract)
		fake := &fakeCarrier{isKept: true}
		dv := &dolbyVision{kept: true, rpus: kept.rpus, rpusPath: kept.rpusPath}
		var said strings.Builder
		carried, err := carryDynamicMetadata(ctx, &said, merged, []dynamicMetadataCarrier{fake, dolbyVisionCarrier{dv}}, t.TempDir(), false)
		if err != nil || carried != merged || dv.kept || fake.kept() {
			t.Fatalf("want both dropped and the merged encodes returned, got %q, %v, Dolby Vision kept %t, the other kept %t\n%s",
				carried, err, dv.kept, fake.kept(), said.String())
		}
		for _, name := range []string{"Fake", "Dolby Vision"} {
			want := "WARNING: " + name + " is not kept: the check of the stream carrying it against the encodes failed: "
			if strings.Count(said.String(), want) != 1 {
				t.Errorf("want %q once, got\n%s", want, said.String())
			}
		}
	})
}

// alteringCarrier is a carrier whose injection changes the first "x265" of the stream into
// "X265", adding nothing (see TestCarryDynamicMetadataRefusesAnAlteredUnit).
type alteringCarrier struct {
	fakeCarrier
}

func (c *alteringCarrier) inject(_ context.Context, stream, output string, _ func(error)) error {
	content, err := os.ReadFile(stream)
	if err != nil {
		return err
	}
	at := bytes.Index(content, []byte("x265"))
	if at < 0 {
		return errors.New("no x265 in the stream")
	}
	content[at] = 'X'
	c.altered = true
	return os.WriteFile(output, content, 0o644)
}

// TestEncodeDolbyVisionPartialRPUs runs encode for real (libx265) on a profile 8.1 source whose
// last 24 packets carry no RPU: Dolby Vision is not kept, said with the first packet holding none,
// and the run ends with status 0, its output HDR10.
func TestEncodeDolbyVisionPartialRPUs(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "partial.mkv", dvPartialRPUs)
	rpus, _ := dvShownRPUs(t, ctx, source)
	if held := len(slices.DeleteFunc(slices.Clone(rpus), func(rpu []byte) bool { return rpu == nil })); len(rpus) != 48 || held != 24 {
		t.Fatalf("want a source of 48 frames, 24 carrying an RPU, got %d and %d", len(rpus), held)
	}
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if want := regexp.MustCompile(`WARNING: Dolby Vision is not kept: [^\n]*packet 25 \(presentation timestamp [0-9]+\) holds no RPU`); len(want.FindAllString(log, -1)) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	if strings.Contains(log, "Dolby Vision kept") {
		t.Errorf("want nothing said kept, got\n%s", log)
	}
	checkDVDropped(t, "partial RPUs", readDVOutput(t, ctx, output))
}

// TestEncodeKeepsDolbyVisionConcurrentSegments runs encode for real (libx265) on the profile 8.1
// source with its 2 segments searched at once (-C 3): the output carries every RPU, each on its
// own frame, with no warning, as one segment at a time.
func TestEncodeKeepsDolbyVisionConcurrentSegments(t *testing.T) {
	dvEncodeTools(t)
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	rpus, _ := dvShownRPUs(t, ctx, source)
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source, "-C", "3")
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if !strings.Contains(log, "Detected 2 scenes") {
		t.Errorf("want 2 scenes, got\n%s", log)
	}
	if want := "\tDolby Vision kept: profile 8.1, 48 RPUs\n"; strings.Count(log, want) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkDVKept(t, "-C 3", readDVOutput(t, ctx, output), rpus,
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
}

// mkvtoolnixStandIns makes a directory holding a link to mkvpropedit and the stand-ins given for
// mkvmerge and mkvextract (shell scripts, "$real" naming the real program), and points
// mkvtoolnix.MKVPropEdit at the link for the test: mkvmerge and mkvextract are then looked for
// there first (see mkvtoolnix.MKVMerge).
func mkvtoolnixStandIns(t *testing.T, mkvmerge, mkvextract string) (mkvpropedit string) {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{"mkvmerge": mkvmerge, "mkvextract": mkvextract} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if script == "" {
			script = "exec \"$real\" \"$@\"\n"
		}
		if err = os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nreal="+shellQuote(real)+"\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	real, err := exec.LookPath(mkvtoolnix.MKVPropEdit)
	if err != nil {
		t.Fatal(err)
	}
	mkvpropedit = filepath.Join(dir, "mkvpropedit")
	if err = os.Symlink(real, mkvpropedit); err != nil {
		t.Fatal(err)
	}
	previous := mkvtoolnix.MKVPropEdit
	mkvtoolnix.MKVPropEdit = mkvpropedit
	t.Cleanup(func() { mkvtoolnix.MKVPropEdit = previous })
	return
}

// dvTruncatingMKVExtract is the script of an mkvextract standing in that writes the track, then
// cuts the stream it wrote before the first access unit starting in its second half (the units of
// its own before the first slice whose first_slice_segment_in_pic_flag is set: its parameter sets
// and prefix SEI messages) and exits with status 0: a stream of whole access units, too few, which
// the injections take as they take any (python3 cuts it).
const dvTruncatingMKVExtract = "\"$real\" \"$@\" || exit $?\n" +
	"for a in \"$@\"; do case \"$a\" in *merged.hevc) python3 -c '\n" +
	"import re, sys\n" +
	"d = open(sys.argv[1], \"rb\").read()\n" +
	"starts = [m.start() + 3 for m in re.finditer(b\"\\x00\\x00\\x01\", d)]\n" +
	"kind = lambda k: (d[starts[k]] >> 1) & 63\n" +
	"k = next(k for k in range(len(starts)) if starts[k] > len(d) // 2 and kind(k) < 32 and d[starts[k] + 2] & 0x80)\n" +
	"while k > 0 and 32 <= kind(k - 1) <= 39:\n" +
	"    k -= 1\n" +
	"i = starts[k] - 3\n" +
	"open(sys.argv[1], \"wb\").write(d[:i - 1 if d[i - 1] == 0 else i])\n" +
	"' \"${a#*:}\" || exit $?;; esac; done\n"

// TestCarryDynamicMetadataToolFailures runs carryDynamicMetadata with Dolby Vision on the merged
// encodes of a profile 8.1 source, mkvmerge or mkvextract standing in that fails, or that exits
// with status 0 having written too few access units (python3 cutting them): each drops Dolby
// Vision, said once with its cause, and
// returns the merged encodes, no error. mkvmerge's status 1 (warnings, its file written) is a
// failure. The stand-ins are shell scripts: Unix alone.
func TestCarryDynamicMetadataToolFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	dvTools(t)
	ctx := context.Background()
	merged, kept := dvMergedEncode(t, ctx, t.TempDir())
	for _, tc := range []struct {
		name, mkvmerge, mkvextract, warning string
	}{
		{"mkvmerge -J fails", "case \"$1\" in -J) echo 'made up' >&2; exit 2;; esac\nexec \"$real\" \"$@\"\n", "",
			"WARNING: Dolby Vision is not kept: reading the encoded video with mkvmerge failed: "},
		{"mkvextract fails", "", "echo 'made up' >&2\nexit 2\n",
			"WARNING: Dolby Vision is not kept: the extraction of the encoded video with mkvextract failed: "},
		{"mkvextract truncates", "", dvTruncatingMKVExtract,
			"WARNING: Dolby Vision is not kept: the check of the stream carrying it against the encodes failed: "},
		{"mkvmerge fails", "case \"$1\" in -J) exec \"$real\" \"$@\";; esac\necho 'made up' >&2\nexit 2\n", "",
			"WARNING: Dolby Vision is not kept: mkvmerge failed: "},
		{"mkvmerge warns", "case \"$1\" in -J) exec \"$real\" \"$@\";; esac\n\"$real\" \"$@\" || exit $?\necho 'Warning: made up'\nexit 1\n", "",
			"WARNING: Dolby Vision is not kept: mkvmerge failed: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath("python3"); tc.mkvextract == dvTruncatingMKVExtract && err != nil {
				t.Skip("python3 not found")
			}
			mkvtoolnixStandIns(t, tc.mkvmerge, tc.mkvextract)
			dv := &dolbyVision{kept: true, rpus: kept.rpus, rpusPath: kept.rpusPath}
			var said strings.Builder
			video, err := carryDynamicMetadata(ctx, &said, merged, []dynamicMetadataCarrier{dolbyVisionCarrier{dv}}, t.TempDir(), false)
			if err != nil || video != merged || dv.kept {
				t.Fatalf("want Dolby Vision dropped and the merged encodes returned, got %q, %v, kept %t\n%s", video, err, dv.kept, said.String())
			}
			if strings.Count(said.String(), tc.warning) != 1 || strings.Count(said.String(), "WARNING") != 1 {
				t.Errorf("want %q once and no other warning, got\n%s", tc.warning, said.String())
			}
		})
	}
}

// TestEncodeDolbyVisionTruncatedExtraction runs encode for real (libx265) on the profile 8.1 source
// with an mkvextract standing in beside the mkvpropedit given by --mkvpropedit-path, which exits
// with status 0 having written a stream cut short: Dolby Vision is not kept, said with the count
// of access units against the encodes', and the run ends with status 0, its output HDR10. The
// stand-in is a shell script: Unix alone.
func TestEncodeDolbyVisionTruncatedExtraction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	dvEncodeTools(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	ctx := context.Background()
	source := dvSource(t, ctx, t.TempDir(), "dv.mkv", dvProfile81)
	mkvpropedit := mkvtoolnixStandIns(t, "", dvTruncatingMKVExtract)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source, "--"+mkvpropeditPathFlagName, mkvpropedit)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if want := regexp.MustCompile(`WARNING: Dolby Vision is not kept: the check of the stream carrying it against the encodes failed: [0-9]+ access units? where the encodes hold 48; the output is HDR10, its base layer and static metadata\n`); len(want.FindAllString(log, -1)) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	if strings.Contains(log, "Dolby Vision kept") {
		t.Errorf("want nothing said kept, got\n%s", log)
	}
	checkDVDropped(t, "truncated extraction", readDVOutput(t, ctx, output))
}

// TestEncodeDolbyVisionRefusedBeforeTheMaster runs encode for real (libx265) on a profile 7 MEL
// source with a BLA picture in its middle, which its frame count refuses as of a variable frame rate
// once the Dolby Vision plan has converted its RPUs: the run fails, and its working directory, where
// the plan wrote the RPU files of the conversion and removed them once read, is removed without a
// word, as a run refused before its master always left it.
func TestEncodeDolbyVisionRefusedBeforeTheMaster(t *testing.T) {
	dvEncodeTools(t)
	source := dvSource(t, t.Context(), t.TempDir(), "bla.mkv", dvProfile7BLA)
	dir, tmp := t.TempDir(), t.TempDir()
	log, output, err := dvEncode(t, dir, tmp, nil, source)
	if err == nil {
		t.Fatalf("want the source refused, got\n%s", log)
	}
	for _, want := range []string{"Keeping Dolby Vision as profile 8.1 (source profile 7 MEL)", "variable frame rate"} {
		if !strings.Contains(log, want) {
			t.Errorf("want %q, got\n%s", want, log)
		}
	}
	noOutput(t, output, log)
	removedDir(t, tmp, log)
}

// keptHDR10PlusCarrier is the carrier of an HDR10+ kept, for the comparisons of streams.
func keptHDR10PlusCarrier() dynamicMetadataCarrier { return hdr10PlusCarrier{&hdr10Plus{kept: true}} }

// TestCreateUncheckedOutput creates the file an output carrying dynamic metadata is remuxed to
// before it is checked: beside the output, hidden, of a name of its own each time, never a file
// already there, and with the permissions a file the user's programs create has (0666 under the
// umask), as an output sptenc writes without dynamic metadata has: os.CreateTemp gave 0600. Given
// the name of a file already there first, it takes the next name, the file left as it was; given
// that name alone, it gives up after its tries, the file left as it was.
func TestCreateUncheckedOutput(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "output.mkv")
	reference := filepath.Join(dir, "reference")
	file, err := os.OpenFile(reference, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	want, err := os.Stat(reference)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for range 3 {
		name, err := createUncheckedOutput(output)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Base(name)
		if filepath.Dir(name) != dir || !strings.HasPrefix(base, ".output.mkv.") || !strings.HasSuffix(base, ".unchecked.mkv") || seen[name] {
			t.Errorf("want a new hidden name beside the output, got %s", name)
		}
		seen[name] = true
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != want.Mode() || info.Size() != 0 {
			t.Errorf("want an empty file of mode %s, got %s of %d bytes", want.Mode(), info.Mode(), info.Size())
		}
	}
	// a file of the user's at the first name drawn
	previous := uncheckedOutputNumber
	t.Cleanup(func() { uncheckedOutputNumber = previous })
	users := filepath.Join(dir, ".output.mkv.7.unchecked.mkv")
	if err = os.WriteFile(users, []byte("the user's"), 0o644); err != nil {
		t.Fatal(err)
	}
	numbers := []uint32{7, 8}
	uncheckedOutputNumber = func() uint32 {
		n := numbers[0]
		numbers = numbers[1:]
		return n
	}
	name, err := createUncheckedOutput(output)
	if want := filepath.Join(dir, ".output.mkv.8.unchecked.mkv"); err != nil || name != want {
		t.Errorf("want %s, got %q, %v", want, name, err)
	}
	if content, err := os.ReadFile(users); err != nil || string(content) != "the user's" {
		t.Errorf("want the user's file left as it was, got %q, %v", content, err)
	}
	tries := 0
	uncheckedOutputNumber = func() uint32 { tries++; return 7 }
	if name, err = createUncheckedOutput(output); err == nil || tries != 10000 {
		t.Errorf("want no name after 10,000 tries, got %q, %v after %d", name, err, tries)
	}
	if content, err := os.ReadFile(users); err != nil || string(content) != "the user's" {
		t.Errorf("want the user's file left as it was, got %q, %v", content, err)
	}
}
