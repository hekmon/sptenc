package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/dovitool"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/hdr10plustool"
	"github.com/hekmon/sptenc/metadata"
	"github.com/hekmon/sptenc/mkvtoolnix"
)

// hpFramesJSON is the HDR10+ metadata libx265 is given for frames frames (dhdr10-info), made up for
// the tests: each frame's own, its first MaxScl 4000 plus its index (see hpMaxScl0), so that a
// frame given another frame's metadata is told apart.
func hpFramesJSON(frames int) []byte {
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

// hpTools skips the test unless the programs keeping HDR10+ run: what encodeTools asks,
// hdr10plus_tool 1.7.2 or newer, mkvmerge and mkvextract.
func hpTools(t *testing.T) {
	t.Helper()
	encodeTools(t)
	for _, bin := range []string{hdr10plustool.Binary, mkvtoolnix.MKVMerge(), mkvtoolnix.MKVExtract()} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found: %s", bin, err)
		}
	}
	if _, err := hdr10plustool.Version(t.Context()); err != nil {
		t.Skip(err)
	}
}

// hpEncodeTools skips the tests running encode on an HDR10+ source, a PQ one, unless hpTools finds
// its programs and the libvmaf of ffmpeg runs the HDR models.
func hpEncodeTools(t *testing.T) {
	t.Helper()
	hpTools(t)
	needsHDRModels(t)
}

// hpSource makes in dir a source of the kind given (see dvSource), named name, carrying HDR10+ on
// every frame and no Dolby Vision.
func hpSource(t *testing.T, ctx context.Context, dir, name string, kind dvKind) string {
	t.Helper()
	return dynamicSource(t, ctx, dir, name, kind, dynamicOptions{noDolbyVision: true, hdr10Plus: -1})
}

// hpShownFrames reads the HDR10+ metadata of the frames of a file as ffmpeg's decoder gives them, in
// presentation order: for each frame decoded, every field ffprobe prints of its HDR10+ side data
// joined, empty for a frame carrying none. A reading apart from sptenc's (ffmpeg.ReadPacketMetadata)
// and from hdr10plus_tool's.
func hpShownFrames(t *testing.T, ctx context.Context, path string) (frames []string) {
	t.Helper()
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0",
		"-show_entries", "frame=pts:frame_side_data", "-of", "compact=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe failed to list the frames of %s: %s", filepath.Base(path), err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(list)), "\n") {
		var fields []string
		for field := range strings.SplitSeq(line, "|") {
			if strings.HasPrefix(field, "side_datum/hdr_dynamic_metadata_smpte2094_40") {
				fields = append(fields, field)
			}
		}
		frames = append(frames, strings.Join(fields, "|"))
	}
	return
}

// hpMaxScl gives the first MaxScl of each frame of hpShownFrames (-1 for a frame carrying none),
// for the messages of a failing test.
func hpMaxScl(frames []string) (values []int) {
	for _, frame := range frames {
		value := -1
		if _, after, found := strings.Cut(frame, ":maxscl="); found {
			fmt.Sscanf(after, "%d/", &value)
		}
		values = append(values, value)
	}
	return
}

// checkHPKept fails the test unless the output (path) carries on its frames the HDR10+ of want
// (hpShownFrames of the source's frames, every one carrying some), its tag the value given, and the
// dynamic metadata dropped tagged dropped (nothing when empty).
func checkHPKept(t *testing.T, name, path string, want []string, tag, dropped string) {
	t.Helper()
	got := hpShownFrames(t, context.Background(), path)
	if slices.Contains(want, "") || len(want) == 0 {
		t.Fatalf("%s: want every frame of the source carrying HDR10+, got %v", name, hpMaxScl(want))
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: want the HDR10+ of the source's %d frames, got %d frames, the first MaxScl\n%v\nwant\n%v",
			name, len(want), len(got), hpMaxScl(got), hpMaxScl(want))
	}
	tags := hpTags(t, path)
	if tags["SPTENC_HDR_HDR10PLUS"] != tag {
		t.Errorf("%s: want SPTENC_HDR_HDR10PLUS=%q, got %q", name, tag, tags["SPTENC_HDR_HDR10PLUS"])
	}
	if got := tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; got != dropped {
		t.Errorf("%s: want SPTENC_HDR_DYNAMIC_METADATA_DROPPED=%q, got %q", name, dropped, got)
	}
}

// checkHPDropped fails the test unless the output (path) carries no HDR10+ on any frame, has no
// HDR10+ tag, and tags the dynamic metadata dropped as given.
func checkHPDropped(t *testing.T, name, path, dropped string) {
	t.Helper()
	got := hpShownFrames(t, context.Background(), path)
	if len(got) == 0 || slices.ContainsFunc(got, func(frame string) bool { return frame != "" }) {
		t.Errorf("%s: want no HDR10+ on any frame of the output, got the first MaxScl %v", name, hpMaxScl(got))
	}
	tags := hpTags(t, path)
	if value, found := tags["SPTENC_HDR_HDR10PLUS"]; found {
		t.Errorf("%s: want no SPTENC_HDR_HDR10PLUS, got %q", name, value)
	}
	if got := tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; got != dropped {
		t.Errorf("%s: want SPTENC_HDR_DYNAMIC_METADATA_DROPPED=%q, got %q", name, dropped, got)
	}
}

// hpTags gives the tags of the video of a file.
func hpTags(t *testing.T, path string) map[string]string {
	t.Helper()
	stats, err := ffmpeg.GetStreamsInfos(t.Context(), ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", path, err)
	}
	video := stats.VideoTrackSkippingCovers()
	if video == nil {
		t.Fatalf("no video stream in %s", path)
	}
	return video.Tags
}

// hpVersion gives the version of hdr10plus_tool encode tags.
func hpVersion(t *testing.T) string {
	t.Helper()
	version, err := hdr10plustool.Version(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return version
}

// hpVideoPackets gives the video packets of a file, the NAL units the carriers add, the parameter
// sets and the delimiters taken out (every prefix SEI NAL unit with them: libx265 writes its HDR10+
// in one of its own).
func hpVideoPackets(t *testing.T, path string) []ffmpeg.VideoPacket {
	t.Helper()
	_, packets, err := ffmpeg.VideoPackets(t.Context(), ffmpeg.VideoPacketsConfig{Path: path, RemoveTypes: "32|33|34|35|39|62"})
	if err != nil {
		t.Fatal(err)
	}
	return packets
}

// TestEncodeKeepsHDR10Plus runs encode for real (libx265) on a source of 48 frames carrying HDR10+ on
// every frame, each its own, and no Dolby Vision: the run says it keeps it and that the output
// carries it, and the output's frames carry the source's HDR10+, each its own, read by ffmpeg's
// decoder, tagged with hdr10plus_tool's version. Run again with a PATH holding no hdr10plus_tool, it
// says why it drops it beside the warning of the dynamic metadata dropped, and the output is HDR10,
// tagged so. The video packets of the two outputs, the SEI NAL units taken out, are the same.
func TestEncodeKeepsHDR10Plus(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "hp.mkv", dvProfile81)
	want := hpShownFrames(t, ctx, source)
	if len(want) != 48 {
		t.Fatalf("want a source of 48 frames, got %d", len(want))
	}
	kept := hpKept(t, "kept", source, want)
	// without hdr10plus_tool
	other := t.TempDir()
	log, dropped, err := dvEncode(t, other, other, []string{"PATH=" + pathWithoutDoviTool(t)}, source)
	if err != nil {
		t.Fatalf("encode without hdr10plus_tool: %s\n%s", err, log)
	}
	for _, said := range []string{
		"WARNING: the source hp.mkv carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata\n",
		"WARNING: HDR10+ is not kept: hdr10plus_tool is needed to keep it (1.7.2 or newer, in the PATH or given by --hdr10plus-tool-path): ",
	} {
		if strings.Count(log, said) != 1 {
			t.Errorf("without hdr10plus_tool: want %q once, got\n%s", said, log)
		}
	}
	if strings.Contains(log, "Keeping HDR10+") || strings.Contains(log, "HDR10+ kept") {
		t.Errorf("without hdr10plus_tool: want nothing said kept, got\n%s", log)
	}
	checkHPDropped(t, "without hdr10plus_tool", dropped, metadata.DynamicMetadataHDR10Plus)
	if a, b := hpVideoPackets(t, kept), hpVideoPackets(t, dropped); len(a) != 48 || !slices.Equal(a, b) {
		t.Errorf("want the same 48 video packets in both outputs, got\n%+v\n%+v", a, b)
	}
}

// hpKept encodes a source of hpSource holding 48 frames, with the arguments given, and requires the
// run to say it keeps its HDR10+ and that the output carries it, with no warning, and the output to
// carry on its frames the HDR10+ of want (see checkHPKept), tagged with hdr10plus_tool's version. It
// returns the output.
func hpKept(t *testing.T, name, source string, want []string, args ...string) (output string) {
	t.Helper()
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source, args...)
	if err != nil {
		t.Fatalf("%s: encode: %s\n%s", name, err, log)
	}
	for _, said := range []string{"Keeping HDR10+, 48 messages read from its 48 packets, put on its frames once they are counted\n",
		"\tThe HDR10+ metadata of the output are the source's, measured on the source's pictures, not on the encode's\n",
		"\tHDR10+ kept: 48 frames\n"} {
		if strings.Count(log, said) != 1 {
			t.Errorf("%s: want %q once, got\n%s", name, said, log)
		}
	}
	if strings.Contains(log, "WARNING") || strings.Contains(log, "Dolby Vision") {
		t.Errorf("%s: want no warning and no word of Dolby Vision, got\n%s", name, log)
	}
	checkHPKept(t, name, output, want, "from the source, hdr10plus_tool "+hpVersion(t), "")
	return output
}

// TestEncodeKeepsHDR10PlusHardware runs encode for real with hevc_nvenc, hevc_vaapi and hevc_videotoolbox on the
// source of TestEncodeKeepsHDR10Plus, each skipped where it does not encode: the run says it keeps the
// HDR10+ and that the output carries it, and each frame of the output carries its own, tagged so.
func TestEncodeKeepsHDR10PlusHardware(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "hp.mkv", dvProfile81)
	want := hpShownFrames(t, ctx, source)
	if len(want) != 48 {
		t.Fatalf("want a source of 48 frames, got %d", len(want))
	}
	for _, encoder := range []ffmpeg.Encoder{ffmpeg.HEVCEncoderNVEnc, ffmpeg.HEVCEncoderVAAPI, ffmpeg.HEVCEncoderVideoToolbox} {
		t.Run(string(encoder), func(t *testing.T) {
			needsEncoder(t, ctx, encoder, source)
			hpKept(t, string(encoder), source, want, "--"+encoderFlagName, string(encoder))
		})
	}
}

// TestEncodeKeepsHDR10PlusAndDolbyVision runs encode for real (libx265) on a source of 48 frames
// carrying both HDR10+ and Dolby Vision profile 8.1 on every frame, each frame its own: both kept,
// said, each frame carrying its own HDR10+ and RPU, both tagged. Then each is dropped alone, the
// path of its program given as one that does not exist, the other kept: the warning of the dynamic
// metadata dropped names the one dropped and says what the output is, and the tags name it. The
// video packets of the three outputs, the NAL units the carriers add taken out, are the same.
func TestEncodeKeepsHDR10PlusAndDolbyVision(t *testing.T) {
	dvEncodeTools(t)
	hpTools(t)
	ctx := context.Background()
	source := dynamicSource(t, ctx, t.TempDir(), "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	want := hpShownFrames(t, ctx, source)
	rpus, _ := dvShownRPUs(t, ctx, source)
	if len(want) != 48 || len(rpus) != 48 {
		t.Fatalf("want a source of 48 frames, got %d and %d RPUs", len(want), len(rpus))
	}
	doviTool, mkvmerge := dvVersions(t)
	dvTag := fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge)
	hpTag := "from the source, hdr10plus_tool " + hpVersion(t)
	missing := filepath.Join(t.TempDir(), "missing")
	var outputs []string
	for _, tc := range []struct {
		name    string
		args    []string
		said    []string
		dvKept  bool
		hpKept  bool
		dropped string
	}{
		{"both kept", nil, []string{
			"Keeping HDR10+, 48 messages read from its 48 packets, put on its frames once they are counted\n",
			"Keeping Dolby Vision as profile 8.1 (source profile 8.1), 48 RPUs read from its 48 packets, put on its frames once they are counted\n",
			"\tHDR10+ kept: 48 frames\n", "\tDolby Vision kept: profile 8.1, 48 RPUs\n"}, true, true, ""},
		{"HDR10+ dropped", []string{"--" + hdr10PlusToolPathFlagName, missing}, []string{
			"WARNING: the source both.mkv carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10 and Dolby Vision profile 8.1\n",
			"WARNING: HDR10+ is not kept: hdr10plus_tool is needed to keep it",
			"\tDolby Vision kept: profile 8.1, 48 RPUs\n"}, true, false, metadata.DynamicMetadataHDR10Plus},
		{"Dolby Vision dropped", []string{"--" + doviToolPathFlagName, missing}, []string{
			"WARNING: the source both.mkv carries Dolby Vision (profile 8, compatibility 1) dynamic metadata, which the output does not carry: the output is HDR10 and HDR10+\n",
			"WARNING: Dolby Vision is not kept: dovi_tool is needed to keep it",
			"\tHDR10+ kept: 48 frames\n"}, false, true, metadata.DynamicMetadataDolbyVision},
	} {
		dir := t.TempDir()
		log, output, err := dvEncode(t, dir, dir, nil, source, tc.args...)
		if err != nil {
			t.Fatalf("%s: encode: %s\n%s", tc.name, err, log)
		}
		for _, said := range tc.said {
			if strings.Count(log, said) != 1 {
				t.Errorf("%s: want %q once, got\n%s", tc.name, said, log)
			}
		}
		warnings := 0
		if tc.dropped != "" {
			warnings = 2
		}
		if got := strings.Count(log, "WARNING"); got != warnings {
			t.Errorf("%s: want %d warnings, got\n%s", tc.name, warnings, log)
		}
		out := readDVOutput(t, ctx, output)
		if tc.hpKept {
			checkHPKept(t, tc.name, output, want, hpTag, tc.dropped)
		} else {
			checkHPDropped(t, tc.name, output, tc.dropped)
		}
		if tc.dvKept {
			if !slices.EqualFunc(out.rpus, rpus, bytes.Equal) || out.record == nil || out.record.Profile != 8 {
				t.Errorf("%s: want every frame carrying its RPU and a record of profile 8, got %d RPUs, %+v", tc.name, len(out.rpus), out.record)
			}
			if got := out.tags["SPTENC_HDR_DOLBY_VISION"]; got != dvTag {
				t.Errorf("%s: want SPTENC_HDR_DOLBY_VISION=%q, got %q", tc.name, dvTag, got)
			}
		} else {
			if out.record != nil || slices.ContainsFunc(out.rpus, func(rpu []byte) bool { return rpu != nil }) {
				t.Errorf("%s: want no Dolby Vision in the output", tc.name)
			}
			if got, found := out.tags["SPTENC_HDR_DOLBY_VISION"]; found {
				t.Errorf("%s: want no SPTENC_HDR_DOLBY_VISION, got %q", tc.name, got)
			}
		}
		outputs = append(outputs, output)
	}
	first := hpVideoPackets(t, outputs[0])
	for _, output := range outputs[1:] {
		if got := hpVideoPackets(t, output); len(first) != 48 || !slices.Equal(first, got) {
			t.Errorf("want the same 48 video packets in every output, got\n%+v\n%+v", first, got)
		}
	}
}

// hpKeptAfterLeadingPictures encodes a cut of hpSource whose uncut stream of uncutFrames frames is
// beside it (see dvSegmentCut), holding frames frames after leading leading pictures, and requires
// the output to carry HDR10+ on every frame, each frame the HDR10+ of the uncut stream's frame it
// is, its last frames, and the source's own frames, decoded, to carry the same.
func hpKeptAfterLeadingPictures(t *testing.T, ctx context.Context, source string, uncutFrames, frames, leading int) {
	t.Helper()
	uncut := hpShownFrames(t, ctx, source+".uncut.mkv")
	if len(uncut) != uncutFrames {
		t.Fatalf("want %d frames in the uncut stream, got %d", uncutFrames, len(uncut))
	}
	want := uncut[uncutFrames-frames:]
	if shown := hpShownFrames(t, ctx, source); !slices.Equal(shown, want) {
		t.Fatalf("want the source's frames those of the uncut stream's last %d, got the first MaxScl %v", frames, hpMaxScl(shown))
	}
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, said := range []string{fmt.Sprintf("Keeping HDR10+, %d messages read from its %d packets, put on its frames once they are counted\n", frames+leading, frames+leading),
		fmt.Sprintf("\tLeft out the HDR10+ metadata of %d packets the decoder shows no frame of\n", leading),
		fmt.Sprintf("\tHDR10+ kept: %d frames\n", frames)} {
		if strings.Count(log, said) != 1 {
			t.Errorf("want %q once, got\n%s", said, log)
		}
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkHPKept(t, "leading pictures", output, want,
		fmt.Sprintf("from the source, hdr10plus_tool %s, the metadata of %d packets showing no frame left out", hpVersion(t), leading), "")
}

// TestEncodeKeepsHDR10PlusOpenGOPCut runs encode for real (libx265) on an HDR10+ source cut by a
// stream copy on an open GOP: its 3 leading pictures have no presentation timestamp and decode to
// no frame. Their metadata are left out, said, and the output's 72 frames carry the HDR10+ of the
// source's 72, each its own.
func TestEncodeKeepsHDR10PlusOpenGOPCut(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "cut.mkv", dvOpenGOPCut)
	hpKeptAfterLeadingPictures(t, ctx, source, 96, 72, 3)
}

// TestEncodeKeepsHDR10PlusSegmentCut runs encode for real (libx265) on the second segment ffmpeg's
// segment muxer cut of an open GOP HDR10+ stream with its audio: its 3 leading pictures (RASL) each
// have a presentation timestamp, lower than its CRA's, and decode to no frame. They are left out,
// and the output's 48 frames carry the HDR10+ of the source's 48.
func TestEncodeKeepsHDR10PlusSegmentCut(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "segment.mkv", dvSegmentCut)
	packets, _, err := ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: source})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(packets, func(p ffmpeg.PacketMetadata) bool { return !p.HasPTS }) {
		t.Fatal("want every packet with a timestamp")
	}
	hpKeptAfterLeadingPictures(t, ctx, source, 96, 48, 3)
}

// TestEncodeKeepsHDR10PlusHighPOCCut runs encode for real (libx265) on an HDR10+ stream cut on a CRA
// picture whose picture order count is in the upper half of its 8 bits (dvHighPOCCut), its counts
// wrapping at 256 within the 256 frames it holds: the output's 256 frames carry the HDR10+ of the
// source's 256, each its own, the uncut stream's last 256. hdr10plus_tool's own extraction, which
// orders its entries by those counts, is first required to put some on other frames there.
func TestEncodeKeepsHDR10PlusHighPOCCut(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "cut.mkv", dvHighPOCCut)
	// hdr10plus_tool's own order: its last 256 entries are not those of the 256 frames
	uncut := hpMaxScl(hpShownFrames(t, ctx, source+".uncut.mkv"))
	dir := t.TempDir()
	raw, extracted := filepath.Join(dir, "cut.hevc"), filepath.Join(dir, "extracted.json")
	if said, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-v", "error", "-i", source, "-map", "0:V:0", "-c", "copy",
		"-bsf:v", "hevc_mp4toannexb", "-f", "hevc", raw).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %s\n%s", err, said)
	}
	if said, err := exec.CommandContext(ctx, hdr10plustool.Binary, "extract", raw, "-o", extracted).CombinedOutput(); err != nil {
		t.Fatalf("hdr10plus_tool extract: %s\n%s", err, said)
	}
	theirs := hpExtractedMaxScl(t, extracted)
	if len(theirs) != 259 || len(uncut) != 400 {
		t.Fatalf("want 259 entries extracted by hdr10plus_tool and 400 frames uncut, got %d and %d", len(theirs), len(uncut))
	}
	misplaced := 0
	for i, value := range theirs[3:] {
		if value != uncut[400-256+i] {
			misplaced++
		}
	}
	if misplaced == 0 {
		t.Fatal("hdr10plus_tool's extraction puts every entry on its frame: the clip does not hold the case")
	}
	t.Logf("hdr10plus_tool's extraction puts %d of the 256 entries on other frames", misplaced)
	hpKeptAfterLeadingPictures(t, ctx, source, 400, 256, 3)
}

// TestEncodeKeepsDynamicMetadataCutBeforeKeyframe runs encode for real (libx265) on a source carrying
// Dolby Vision profile 8.1 and HDR10+ on every frame, the first 5 packets of its video dropped
// (dvCutBeforeKeyframe): its packets before the first keyframe decode to no frame. The metadata of
// every packet are read, those packets' left out, said, and the output's frames carry the RPUs and
// the HDR10+ of the source's frames, each its own: those of the uncut stream's last frames, read
// apart from sptenc (dvShownRPUsApart, and the HDR10+ ffmpeg's decoder gives the frames). The
// stream copies reading the source used to drop the packets before the first keyframe, and both
// were dropped on a count that did not match ffprobe's list of the packets; copied, hdr10plus_tool
// failed on them without the parameter sets of the first keyframe given before the stream.
func TestEncodeKeepsDynamicMetadataCutBeforeKeyframe(t *testing.T) {
	dvEncodeTools(t)
	hpTools(t)
	ctx := context.Background()
	source := dynamicSource(t, ctx, t.TempDir(), "cut.mkv", dvCutBeforeKeyframe, dynamicOptions{hdr10Plus: -1})
	const uncutFrames = 96
	uncutHP := hpShownFrames(t, ctx, source+".uncut.mkv")
	uncutRPUs := dvShownRPUsApart(t, ctx, source+".uncut.mkv")
	if len(uncutHP) != uncutFrames || len(uncutRPUs) != uncutFrames {
		t.Fatalf("want %d frames in the uncut stream, got %d and %d RPUs", uncutFrames, len(uncutHP), len(uncutRPUs))
	}
	list, err := exec.CommandContext(ctx, ffmpeg.FFProbeBinary, "-v", "error", "-select_streams", "V:0", "-show_entries", "packet=flags",
		"-of", "csv=p=0", source).Output()
	if err != nil {
		t.Fatal(err)
	}
	flags := strings.Fields(string(list))
	shown := hpShownFrames(t, ctx, source)
	packets, frames := len(flags), len(shown)
	if packets != uncutFrames-5 || strings.Contains(flags[0], "K") || frames >= packets || frames == 0 {
		t.Fatalf("want %d packets, the first not a keyframe, some decoding to no frame, got %d packets (the first's flags %q) and %d frames",
			uncutFrames-5, packets, flags[0], frames)
	}
	if !slices.Equal(shown, uncutHP[uncutFrames-frames:]) {
		t.Fatalf("want the source's frames those of the uncut stream's last %d, got the first MaxScl %v", frames, hpMaxScl(shown))
	}
	leading := packets - frames
	doviTool, mkvmerge := dvVersions(t)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, said := range []string{
		fmt.Sprintf("Keeping Dolby Vision as profile 8.1 (source profile 8.1), %d RPUs read from its %d packets, put on its frames once they are counted\n", packets, packets),
		fmt.Sprintf("Keeping HDR10+, %d messages read from its %d packets, put on its frames once they are counted\n", packets, packets),
		fmt.Sprintf("\tLeft out the RPUs of %d packets the decoder shows no frame of\n", leading),
		fmt.Sprintf("\tLeft out the HDR10+ metadata of %d packets the decoder shows no frame of\n", leading),
		fmt.Sprintf("\tDolby Vision kept: profile 8.1, %d RPUs\n", frames),
		fmt.Sprintf("\tHDR10+ kept: %d frames\n", frames)} {
		if strings.Count(log, said) != 1 {
			t.Errorf("want %q once, got\n%s", said, log)
		}
	}
	if strings.Contains(log, "WARNING") {
		t.Errorf("want no warning, got\n%s", log)
	}
	checkHPKept(t, "cut before a keyframe", output, shown,
		fmt.Sprintf("from the source, hdr10plus_tool %s, the metadata of %d packets showing no frame left out", hpVersion(t), leading), "")
	checkDVKept(t, "cut before a keyframe", readDVOutput(t, ctx, output), uncutRPUs[uncutFrames-frames:],
		fmt.Sprintf("profile 8.1 from source profile 8.1, RPUs as the source's, dovi_tool %s, mkvmerge %s", doviTool, mkvmerge))
}

// hpExtractedMaxScl reads the first MaxScl of every entry of a JSON file hdr10plus_tool extracted,
// in its order.
func hpExtractedMaxScl(t *testing.T, path string) (values []int) {
	t.Helper()
	var extracted struct {
		SceneInfo []struct {
			LuminanceParameters struct {
				MaxScl []int
			}
		}
	}
	if err := json.Unmarshal(mustRead(t, path), &extracted); err != nil {
		t.Fatal(err)
	}
	for _, entry := range extracted.SceneInfo {
		values = append(values, entry.LuminanceParameters.MaxScl[0])
	}
	return
}

// hpStandIn writes a shell script standing in for hdr10plus_tool: script, run with real set to the
// path of the real one, and returns its path.
func hpStandIn(t *testing.T, script string) string {
	t.Helper()
	real, err := exec.LookPath(hdr10plustool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hdr10plus_tool")
	if err = os.WriteFile(path, []byte("#!/bin/sh\nreal="+shellQuote(real)+"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// hpPlan runs planDynamicMetadata on a file with libx265, hdr10plus_tool being the program given
// (Binary restored when the test ends), and returns what it said and the source it decided.
func hpPlan(t *testing.T, ctx context.Context, path, tool string) (string, hdrSource, error) {
	t.Helper()
	previous := hdr10plustool.Binary
	hdr10plustool.Binary = tool
	t.Cleanup(func() { hdr10plustool.Binary = previous })
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	source := hdrSource{pq: true, sideData: testFileHDRSideData(t, ctx, path)}
	var w bytes.Buffer
	err = planDynamicMetadata(ctx, &w, path, stats.VideoTrackSkippingCovers(), &source, ffmpeg.HEVCEncoderLibx265, t.TempDir(), false)
	return w.String(), source, err
}

// TestPlanHDR10PlusSuffixAlone runs the plan of the dynamic metadata of sources whose HDR10+ messages
// sit in suffix SEI NAL units alone, which the side data of their first frame do not show: alone
// and beside Dolby Vision, the source is found carrying HDR10+ its output does not carry, the
// warning of the dynamic metadata dropped naming HDR10+ and saying why, the tags naming HDR10+
// dropped, and Dolby Vision kept. A source carrying its HDR10+ in prefix SEI NAL units and one
// carrying none are not taken for it.
func TestPlanHDR10PlusSuffixAlone(t *testing.T) {
	hpTools(t)
	dvTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	real, err := exec.LookPath(hdr10plustool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	const why = " (the packet of its first keyframe carries its HDR10+ in a suffix SEI NAL unit alone, and sptenc keeps the HDR10+ of prefix SEI NAL units alone)"
	for _, tc := range []struct {
		name    string
		options dynamicOptions
		suffix  bool
		warning string
	}{
		{"suffix", dynamicOptions{noDolbyVision: true, hdr10Plus: -1, hdr10PlusSuffix: true}, true,
			"WARNING: the source carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata" + why},
		{"suffix and Dolby Vision", dynamicOptions{hdr10Plus: -1, hdr10PlusSuffix: true}, true,
			"WARNING: the source carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10 and Dolby Vision profile 8.1" + why},
		{"prefix", dynamicOptions{noDolbyVision: true, hdr10Plus: -1}, false, ""},
		{"none", dynamicOptions{noDolbyVision: true}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := dynamicSource(t, ctx, dir, strings.ReplaceAll(tc.name, " ", "_")+".mkv", dvProfile81, tc.options)
			said, source, err := hpPlan(t, ctx, path, real)
			if err != nil {
				t.Fatalf("want no error, got %v\n%s", err, said)
			}
			if source.hdr10PlusSuffix != tc.suffix {
				t.Errorf("want HDR10+ in suffix SEI NAL units alone %t, got %t", tc.suffix, source.hdr10PlusSuffix)
			}
			if got := source.dynamicMetadataWarning("the source"); got != tc.warning {
				t.Errorf("want the warning %q, got %q", tc.warning, got)
			}
			dropped := source.droppedDynamicMetadata()
			if tc.suffix != slices.Contains(dropped, metadata.DynamicMetadataHDR10Plus) || slices.Contains(dropped, metadata.DynamicMetadataDolbyVision) {
				t.Errorf("want HDR10+ named dropped %t and Dolby Vision kept, got %v", tc.suffix, dropped)
			}
			if tc.suffix && !tc.options.noDolbyVision && !source.dolbyVisionKept() {
				t.Errorf("want Dolby Vision kept, got %+v", source.dolbyVision)
			}
			if strings.Contains(said, "WARNING") {
				t.Errorf("want nothing said of the read, got %q", said)
			}
		})
	}
}

// TestPlanHDR10PlusDrops runs the plan of the dynamic metadata of sources carrying HDR10+, alone and
// beside Dolby Vision, with hdr10plus_tool or a stand-in for it: what reads every packet keeps it,
// and each of these drops it, with its cause, Dolby Vision kept beside it (a source whose HDR10+
// message follows another message in its SEI NAL unit kept):
//   - an hdr10plus_tool older than 1.7.2;
//   - its extraction ending with status 3 and an error, before reading the stream;
//   - its extraction reading 1000 bytes and ending with status 0, the read of the stream going on
//     for Dolby Vision (a write to a consumer that is gone fails that consumer alone);
//   - its extraction closing its input and ending with status 0 without reading anything, the
//     parameter sets it is given first included;
//   - its extraction writing an entry fewer than the packets, and writing a file that is no JSON;
//   - a source carrying HDR10+ on its first 24 frames of 48, where hdr10plus_tool would fill the
//     others with the metadata of other frames;
//   - a source whose messages are of application version 0.
//
// The two extractions that stop reading are given a source whose stream is larger than their input pipe
// holds, checked first. A write fails once the program is gone, and a stream that fits in the pipe can
// be written whole before: on a loaded machine the 54 kB of the other source were, about once in 25
// runs, and HDR10+ was dropped for the JSON file the program had not written. The cause was then another
// one, as true, and not the one these cases hold.
//
// The stand-ins are shell scripts: Unix alone.
func TestPlanHDR10PlusDrops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	hpTools(t)
	dvTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	both := dynamicSource(t, ctx, dir, "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	partial := dynamicSource(t, ctx, dir, "partial.mkv", dvProfile81, dynamicOptions{noDolbyVision: true, hdr10Plus: 24})
	version0 := dynamicSource(t, ctx, dir, "version0.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1, hdr10PlusVersion0: true})
	beside := dynamicSource(t, ctx, dir, "beside.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1, hdr10PlusBeside: true})
	besidePackets, _, err := ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: beside})
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range besidePackets {
		if len(p.HDR10Plus) != 1 || p.HDR10Plus[0].Messages != 2 {
			t.Fatalf("beside: packet %d: want its HDR10+ message in an SEI NAL unit of 2 messages, got %+v", i+1, p)
		}
	}
	large := dynamicSource(t, ctx, dir, "large.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1, large: true})
	var stream bytes.Buffer
	if _, _, err = ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: large, Tee: []io.Writer{&stream}}); err != nil {
		t.Fatal(err)
	}
	// a pipe holds 64 KiB on macOS, and 16 pages on Linux: 64 KiB with pages of 4 KiB, 1 MiB with pages of 64
	if held := max(64<<10, 16*os.Getpagesize()); stream.Len() < 2*held {
		t.Fatalf("large: a stream of %d bytes, want twice what a pipe holds (%d) at least", stream.Len(), held)
	}
	real, err := exec.LookPath(hdr10plustool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	// the output of the extraction is its last argument
	const output = "eval \"out=\\${$#}\"\n"
	for _, tc := range []struct {
		name, source, tool, cause string
		dvKept                    bool
	}{
		{"kept", both, real, "", true},
		{"kept beside another message", beside, real, "", true},
		{"too old", both, hpStandIn(t, "echo 'hdr10plus_tool 1.7.1'\n"),
			"hdr10plus_tool is needed to keep it (1.7.2 or newer, in the PATH or given by --hdr10plus-tool-path): hdr10plus_tool 1.7.1 is older than 1.7.2, the oldest sptenc runs", true},
		{"extraction fails", both, hpStandIn(t, "case \"$1\" in extract) echo 'Error: made up' >&2; exit 3;; esac\nexec \"$real\" \"$@\"\n"),
			"hdr10plus_tool failed: exit status 3, its standard error ending with:\n\tError: made up", true},
		{"extraction stops early", large, hpStandIn(t, "case \"$1\" in extract) head -c 1000 > /dev/null; exit 0;; esac\nexec \"$real\" \"$@\"\n"),
			"hdr10plus_tool failed: it stopped reading the stream, ending with status 0: ", true},
		// reading nothing, the parameter sets of the first keyframe included, which are given to it
		// in the first write of the stream
		{"extraction reads nothing", large, hpStandIn(t, "case \"$1\" in extract) exec 0<&-; exit 0;; esac\nexec \"$real\" \"$@\"\n"),
			"hdr10plus_tool failed: it stopped reading the stream, ending with status 0: ", true},
		{"an entry fewer", both, hpStandIn(t, "case \"$1\" in extract) "+output+
			"\"$real\" \"$@\" || exit $?\npython3 -c 'import json,sys; d=json.load(open(sys.argv[1])); d[\"SceneInfo\"].pop(); json.dump(d, open(sys.argv[1], \"w\"))' \"$out\"; exit $?;; esac\nexec \"$real\" \"$@\"\n"),
			"hdr10plus_tool extracted 47 entries from its 48 packets", true},
		{"no JSON", both, hpStandIn(t, "case \"$1\" in extract) "+output+"cat > /dev/null; echo 'made up' > \"$out\"; exit 0;; esac\nexec \"$real\" \"$@\"\n"),
			"the HDR10+ metadata hdr10plus_tool extracted can not be read: ", true},
		{"partial", partial, real,
			"24 of its 48 packets carry one HDR10+ message: sptenc keeps the HDR10+ of sources carrying one message on every packet, hdr10plus_tool giving a frame without its own the metadata of another", false},
		{"version 0", version0, real,
			"48 of its 48 packets carry HDR10+ metadata of application version 0, where hdr10plus_tool reads version 1 alone", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "an entry fewer" {
				if _, err := exec.LookPath("python3"); err != nil {
					t.Skip("python3 not found")
				}
			}
			said, source, err := hpPlan(t, ctx, tc.source, tc.tool)
			if err != nil {
				t.Fatalf("want no error, got %v\n%s", err, said)
			}
			hp := source.hdr10Plus
			if hp == nil {
				t.Fatal("want an HDR10+ plan")
			}
			if tc.cause == "" {
				if !hp.kept || len(hp.packets) != 48 || hp.metadata == nil || hp.metadata.Len() != 48 {
					t.Errorf("want HDR10+ kept with 48 packets and entries, got kept %t, %d packets, dropped %q", hp.kept, len(hp.packets), hp.dropped)
				}
			} else if hp.kept || !strings.HasPrefix(hp.dropped, tc.cause) {
				t.Errorf("want HDR10+ dropped for %q, got kept %t, dropped %q", tc.cause, hp.kept, hp.dropped)
			}
			if tc.dvKept && (!source.dolbyVisionKept() || len(source.dolbyVision.packets) != 48) {
				t.Errorf("want Dolby Vision kept with the RPUs of 48 packets, got %+v", source.dolbyVision)
			}
		})
	}
}

// TestPlanHDR10PlusParameterSetsUnread runs the plan of the dynamic metadata of a source carrying
// both with an ffmpeg standing in that fails the read of the parameter sets of the first keyframe
// alone (ffmpeg.HEVCParameterSets), running the real ffmpeg for every other command: HDR10+ is
// dropped with that cause, hdr10plus_tool being given no stream it could parse the packets before
// that keyframe of, and Dolby Vision is kept.
func TestPlanHDR10PlusParameterSetsUnread(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	hpTools(t)
	dvTools(t)
	ctx := context.Background()
	source := dynamicSource(t, ctx, t.TempDir(), "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	standIn := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\n" +
		"for arg; do case \"$arg\" in *filter_units=pass_types=32*) echo 'made up: no parameter sets' >&2; exit 1;; esac; done\n" +
		"exec " + shellQuote(real) + " \"$@\"\n"
	if err = os.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := ffmpeg.FFMPEGBinary
	ffmpeg.FFMPEGBinary = standIn
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = previous })
	tool, err := exec.LookPath(hdr10plustool.Binary)
	if err != nil {
		t.Fatal(err)
	}
	said, decided, err := hpPlan(t, ctx, source, tool)
	if err != nil {
		t.Fatalf("want no error, got %v\n%s", err, said)
	}
	const cause = "the parameter sets of its first keyframe, which hdr10plus_tool is given before the stream, could not be read: "
	if hp := decided.hdr10Plus; hp == nil || hp.kept || !strings.HasPrefix(hp.dropped, cause) || !strings.Contains(hp.dropped, "exit status 1") {
		t.Errorf("want HDR10+ dropped for %q and the status of ffmpeg, got %+v", cause, hp)
	}
	if !decided.dolbyVisionKept() || len(decided.dolbyVision.packets) != 48 {
		t.Errorf("want Dolby Vision kept with the RPUs of 48 packets, got %+v", decided.dolbyVision)
	}
}

// TestPlanHDR10PlusSteps decides what encode does with the HDR10+ of literal sources before
// anything is read: none for an SDR source or one carrying none, dropped for an AV1 encoder, an AV1
// source, a missing hdr10plus_tool and missing mkvmerge, said with the cause, and a cancelled run
// returning its cancellation.
func TestPlanHDR10PlusSteps(t *testing.T) {
	hpTools(t)
	ctx := context.Background()
	hevc := &ffmpeg.FFProbeBinaryStream{CodecName: ffmpeg.CodecVideoHEVC}
	pq := hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true}}
	for _, tc := range []struct {
		name    string
		stream  *ffmpeg.FFProbeBinaryStream
		source  hdrSource
		encoder ffmpeg.Encoder
		cause   string
	}{
		{"SDR", hevc, hdrSource{sideData: ffmpeg.HDRSideData{HDR10Plus: true}}, ffmpeg.HEVCEncoderLibx265, "none"},
		{"no HDR10+", hevc, hdrSource{pq: true}, ffmpeg.HEVCEncoderLibx265, "none"},
		{"libsvtav1", hevc, pq, ffmpeg.AV1EncoderSVTAV1,
			"HDR10+ is carried in HEVC outputs only, hdr10plus_tool reading and writing HEVC streams alone, and libsvtav1 encodes AV1"},
		{"an AV1 source", &ffmpeg.FFProbeBinaryStream{CodecName: "av1"}, pq, ffmpeg.HEVCEncoderLibx265,
			"its HDR10+ is read from HEVC streams only, and its video is av1"},
		{"kept", hevc, pq, ffmpeg.HEVCEncoderLibx265, ""},
	} {
		hp, err := planHDR10Plus(ctx, tc.stream, tc.source, tc.encoder)
		switch {
		case err != nil:
			t.Errorf("%s: want no error, got %v", tc.name, err)
		case tc.cause == "none":
			if hp != nil {
				t.Errorf("%s: want no plan, got %+v", tc.name, hp)
			}
		case tc.cause == "":
			if hp == nil || !hp.kept || hp.toolVersion == "" {
				t.Errorf("%s: want kept with the tool's version, got %+v", tc.name, hp)
			}
		case hp == nil || hp.kept || hp.dropped != tc.cause:
			t.Errorf("%s: want dropped for %q, got %+v", tc.name, tc.cause, hp)
		}
	}
	// no hdr10plus_tool, then no mkvmerge beside mkvpropedit nor in the PATH
	previous := hdr10plustool.Binary
	t.Cleanup(func() { hdr10plustool.Binary = previous })
	hdr10plustool.Binary = filepath.Join(t.TempDir(), "hdr10plus_tool")
	if hp, err := planHDR10Plus(ctx, hevc, pq, ffmpeg.HEVCEncoderLibx265); err != nil || hp.kept ||
		!strings.HasPrefix(hp.dropped, "hdr10plus_tool is needed to keep it (1.7.2 or newer, in the PATH or given by --hdr10plus-tool-path): ") {
		t.Errorf("without hdr10plus_tool: want dropped, got %+v, %v", hp, err)
	}
	real, err := exec.LookPath(previous)
	if err != nil {
		t.Fatal(err)
	}
	hdr10plustool.Binary = real
	propedit := mkvtoolnix.MKVPropEdit
	t.Cleanup(func() { mkvtoolnix.MKVPropEdit = propedit })
	mkvtoolnix.MKVPropEdit = filepath.Join(t.TempDir(), "mkvpropedit")
	t.Setenv("PATH", t.TempDir())
	if hp, err := planHDR10Plus(ctx, hevc, pq, ffmpeg.HEVCEncoderLibx265); err != nil || hp.kept ||
		!strings.HasPrefix(hp.dropped, "mkvmerge and mkvextract of MKVToolNix are needed to keep it, looked for beside mkvpropedit then in the PATH: ") {
		t.Errorf("without mkvmerge: want dropped, got %+v, %v", hp, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if hp, err := planHDR10Plus(cancelled, hevc, pq, ffmpeg.HEVCEncoderLibx265); !errors.Is(err, context.Canceled) || hp != nil {
		t.Errorf("cancelled: want the cancellation and no plan, got %+v, %v", hp, err)
	}
}

// TestPlanDynamicMetadataCancelled runs the plan of a source carrying HDR10+ and Dolby Vision with a
// cancelled context: the cancellation is returned, and nothing is said.
func TestPlanDynamicMetadataCancelled(t *testing.T) {
	hpTools(t)
	dvTools(t)
	ctx := context.Background()
	source := dynamicSource(t, ctx, t.TempDir(), "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: source})
	if err != nil {
		t.Fatal(err)
	}
	plan := hdrSource{pq: true, sideData: testFileHDRSideData(t, ctx, source)}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	var w bytes.Buffer
	if err = planDynamicMetadata(cancelled, &w, source, stats.VideoTrackSkippingCovers(), &plan, ffmpeg.HEVCEncoderLibx265, t.TempDir(), false); !errors.Is(err, context.Canceled) {
		t.Errorf("want the cancellation, got %v", err)
	}
	if w.Len() != 0 {
		t.Errorf("want nothing said, got %q", w.String())
	}
}

// TestHDR10PlusFromPackets reads literal packets: one HDR10+ message of version 1 on every packet,
// with the entries of the extraction, keeps it; packets carrying none, theirs in a suffix SEI NAL
// unit alone, several, an SEI that can not be read, other versions, a failed extraction (an error of
// its own, and hdr10plus_tool failing, said with the end of its standard error) and fewer entries
// than packets drop it, each with its cause.
func TestHDR10PlusFromPackets(t *testing.T) {
	message := func(version byte) []ffmpeg.HDR10PlusMessage {
		return []ffmpeg.HDR10PlusMessage{{Payload: []byte{0xb5, 0, 0x3c, 0, 1, 4, version, 0x40}, Messages: 1}}
	}
	packets := func(n int) (p []ffmpeg.PacketMetadata) {
		for i := range n {
			p = append(p, ffmpeg.PacketMetadata{PTS: int64(i), HasPTS: true, HDR10Plus: message(1)})
		}
		return
	}
	extracted := filepath.Join(t.TempDir(), "extracted.json")
	if err := os.WriteFile(extracted, hpFramesJSON(3), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		packets    func() []ffmpeg.PacketMetadata
		extractErr error
		cause      string
	}{
		{"kept", func() []ffmpeg.PacketMetadata { return packets(3) }, nil, ""},
		{"none on one", func() []ffmpeg.PacketMetadata { p := packets(3); p[1].HDR10Plus = nil; return p }, nil,
			"2 of its 3 packets carry one HDR10+ message: sptenc keeps the HDR10+ of sources carrying one message on every packet, hdr10plus_tool giving a frame without its own the metadata of another"},
		{"suffix alone", func() []ffmpeg.PacketMetadata {
			p := packets(3)
			p[1].HDR10Plus, p[1].HDR10PlusSuffix = nil, 1
			return p
		}, nil,
			"2 of its 3 packets carry one HDR10+ message, 1 carry theirs in a suffix SEI NAL unit alone, which hdr10plus_tool does not read: "},
		{"several", func() []ffmpeg.PacketMetadata {
			p := packets(3)
			p[2].HDR10Plus = append(message(1), message(1)...)
			return p
		}, nil,
			"2 of its 3 packets carry one HDR10+ message, 1 carry several: "},
		{"an SEI unread", func() []ffmpeg.PacketMetadata { p := packets(3); p[1].SEIProblem = "made up"; return p }, nil,
			"an SEI NAL unit of its packet 2 can not be read: made up"},
		{"versions", func() []ffmpeg.PacketMetadata {
			p := packets(3)
			p[0].HDR10Plus, p[2].HDR10Plus = message(2), message(0)
			return p
		}, nil, "2 of its 3 packets carry HDR10+ metadata of application version 0 and 2, where hdr10plus_tool reads version 1 alone"},
		{"extraction failed", func() []ffmpeg.PacketMetadata { return packets(3) }, errors.New("made up\nsecond line"),
			"hdr10plus_tool failed: made up"},
		{"hdr10plus_tool failed", func() []ffmpeg.PacketMetadata { return packets(3) },
			&hdr10plustool.Error{Err: errors.New("exit status 3"), Stderr: "Error: made up\nError: again\n", Args: []string{"extract"}},
			"hdr10plus_tool failed: exit status 3, its standard error ending with:\n\tError: made up\n\tError: again"},
		{"entries", func() []ffmpeg.PacketMetadata { return packets(4) }, nil, "hdr10plus_tool extracted 3 entries from its 4 packets"},
	} {
		hp := &hdr10Plus{kept: true}
		hp.fromPackets(tc.packets(), "1/1000", extracted, tc.extractErr)
		if tc.cause == "" {
			if !hp.kept || len(hp.packets) != 3 || hp.metadata.Len() != 3 || hp.timeBase != "1/1000" {
				t.Errorf("%s: want kept with 3 packets, got %+v", tc.name, hp)
			}
			continue
		}
		if hp.kept || !strings.HasPrefix(hp.dropped, tc.cause) || hp.dropped == tc.cause+"\nsecond line" ||
			tc.name == "hdr10plus_tool failed" && hp.dropped != tc.cause {
			t.Errorf("%s: want dropped for %q, got kept %t, %q", tc.name, tc.cause, hp.kept, hp.dropped)
		}
	}
}

// TestMapHDR10PlusFrames maps literal packets onto literal frames: in decode order, their timestamps
// not increasing, the frames get the entries and payloads sorted by presentation, not in the order
// of the packets, a packet whose timestamp is no frame's left out and said; frames whose timestamps were not all read, and packets
// that do not map, drop it, said with what the output is.
func TestMapHDR10PlusFrames(t *testing.T) {
	data := hpFramesJSON(4)
	metadata, err := hdr10plustool.ParseMetadata(data)
	if err != nil {
		t.Fatal(err)
	}
	// decode order: the frames at 0, 2 and 1, then a packet at 4 shown by no frame
	payloads := [][]byte{{0}, {2}, {1}, {4}}
	plan := func() *hdr10Plus {
		hp := &hdr10Plus{kept: true, metadata: metadata, timeBase: "1/1000"}
		for i, pts := range []int64{0, 2, 1, 4} {
			hp.packets = append(hp.packets, hdr10PlusPacket{packetTime{pts, true}, payloads[i]})
		}
		return hp
	}
	hp := plan()
	dir := t.TempDir()
	var w bytes.Buffer
	mapHDR10PlusFrames(&w, hdrSource{pq: true, hdr10Plus: hp}, &ffmpeg.FFProbeBinaryStream{NbReadFrames: 3, ReadFramesPTS: []time.Duration{0, time.Millisecond, 2 * time.Millisecond}}, dir)
	if !hp.kept || w.String() != "\tLeft out the HDR10+ metadata of 1 packet the decoder shows no frame of\n" || hp.leftOut != 1 {
		t.Fatalf("want kept with 1 packet left out, said, got kept %t (%q), %q", hp.kept, hp.dropped, w.String())
	}
	if !slices.EqualFunc(hp.payloads, [][]byte{{0}, {1}, {2}}, bytes.Equal) || hp.packets != nil || hp.metadata != nil {
		t.Errorf("want the payloads of the frames at 0, 1 and 2 and the packets let go, got %v", hp.payloads)
	}
	written, err := hdr10plustool.ReadMetadata(hp.jsonPath)
	if err != nil || written.Len() != 3 || filepath.Dir(hp.jsonPath) != dir {
		t.Fatalf("want 3 entries written in the working directory, got %v", err)
	}
	if want, _ := metadata.Select([]int{0, 2, 1}); !bytes.Equal(mustRead(t, hp.jsonPath), want) {
		t.Errorf("want the entries of the packets 1, 3 and 2 of the decode order, got\n%s", mustRead(t, hp.jsonPath))
	}
	for _, tc := range []struct {
		name   string
		frames *ffmpeg.FFProbeBinaryStream
		cause  string
	}{
		{"timestamps not read", &ffmpeg.FFProbeBinaryStream{NbReadFrames: 4, ReadFramesPTS: []time.Duration{0, time.Millisecond, 2 * time.Millisecond}},
			"WARNING: HDR10+ is not kept: the timestamps of 3 frames were read where 4 frames were counted; the output is HDR10, its base layer and static metadata\n"},
		{"a frame without a packet", &ffmpeg.FFProbeBinaryStream{NbReadFrames: 2, ReadFramesPTS: []time.Duration{0, 5 * time.Millisecond}},
			"WARNING: HDR10+ is not kept: its HDR10+ metadata do not map onto its frames: "},
	} {
		hp := plan()
		var w bytes.Buffer
		mapHDR10PlusFrames(&w, hdrSource{pq: true, hdr10Plus: hp}, tc.frames, t.TempDir())
		if hp.kept || !strings.HasPrefix(w.String(), tc.cause) {
			t.Errorf("%s: want dropped, said %q, got kept %t, %q", tc.name, tc.cause, hp.kept, w.String())
		}
	}
}

// mustRead gives the content of a file.
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestPrintHDR10PlusPlan prints the plans of HDR10+: nothing without one, the warning of a drop with
// its cause, and kept, the counts read.
func TestPrintHDR10PlusPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		hp   *hdr10Plus
		said string
	}{
		{"none", nil, ""},
		{"dropped", &hdr10Plus{dropped: "made up"}, "WARNING: HDR10+ is not kept: made up\n"},
		{"kept", &hdr10Plus{kept: true, packets: make([]hdr10PlusPacket, 1)},
			"Keeping HDR10+, 1 message read from its 1 packet, put on its frames once they are counted\n" +
				"\tThe HDR10+ metadata of the output are the source's, measured on the source's pictures, not on the encode's\n"},
	} {
		var w bytes.Buffer
		printHDR10PlusPlan(&w, hdrSource{pq: true, hdr10Plus: tc.hp})
		if w.String() != tc.said {
			t.Errorf("%s: want %q, got %q", tc.name, tc.said, w.String())
		}
	}
}

// TestHDR10PlusTags gives the tags and the descriptions of outputs of sources carrying HDR10+, Dolby
// Vision or both, each kept or dropped.
func TestHDR10PlusTags(t *testing.T) {
	record := &ffmpeg.DolbyVisionRecord{Profile: 8, BLCompatibilityID: 1, RPUPresent: true}
	keptHP := &hdr10Plus{kept: true, toolVersion: "1.7.2"}
	for _, tc := range []struct {
		name               string
		source             hdrSource
		tag, description   string
		dropped, dynamicIn string
	}{
		{"HDR10+ kept", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true}, hdr10Plus: keptHP},
			"from the source, hdr10plus_tool 1.7.2", "the output is HDR10 and HDR10+", "", ""},
		{"HDR10+ kept, packets left out", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true}, hdr10Plus: &hdr10Plus{kept: true, toolVersion: "1.7.2", leftOut: 3}},
			"from the source, hdr10plus_tool 1.7.2, the metadata of 3 packets showing no frame left out", "the output is HDR10 and HDR10+", "", ""},
		{"HDR10+ dropped", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true}, hdr10Plus: &hdr10Plus{dropped: "made up"}},
			"", "the output is HDR10, its base layer and static metadata", "HDR10+", "HDR10+ dynamic metadata"},
		{"both kept", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true, DolbyVision: record}, hdr10Plus: keptHP,
			dolbyVision: &dolbyVision{kept: true}}, "from the source, hdr10plus_tool 1.7.2", "the output is HDR10, HDR10+ and Dolby Vision profile 8.1", "", ""},
		{"Dolby Vision kept alone", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true, DolbyVision: record}, hdr10Plus: &hdr10Plus{dropped: "made up"},
			dolbyVision: &dolbyVision{kept: true}}, "", "the output is HDR10 and Dolby Vision profile 8.1", "HDR10+", "HDR10+ dynamic metadata"},
		{"HDR10+ kept alone", hdrSource{pq: true, sideData: ffmpeg.HDRSideData{HDR10Plus: true, DolbyVision: record}, hdr10Plus: keptHP,
			dolbyVision: &dolbyVision{dropped: "made up"}}, "from the source, hdr10plus_tool 1.7.2", "the output is HDR10 and HDR10+", "Dolby Vision",
			"Dolby Vision (profile 8, compatibility 1) dynamic metadata"},
	} {
		if got := tc.source.hdr10Plus.tag(); got != tc.tag {
			t.Errorf("%s: want the tag %q, got %q", tc.name, tc.tag, got)
		}
		if got := tc.source.outputDescription(); got != tc.description {
			t.Errorf("%s: want %q, got %q", tc.name, tc.description, got)
		}
		if got := strings.Join(tc.source.droppedDynamicMetadata(), ", "); got != tc.dropped {
			t.Errorf("%s: want %q tagged dropped, got %q", tc.name, tc.dropped, got)
		}
		want := ""
		if tc.dynamicIn != "" {
			want = "WARNING: the source carries " + tc.dynamicIn + ", which the output does not carry: " + tc.description
		}
		if got := tc.source.dynamicMetadataWarning("the source"); got != want {
			t.Errorf("%s: want %q, got %q", tc.name, want, got)
		}
		if got := tc.source.metadataHDR(true).HDR10Plus; got != tc.tag {
			t.Errorf("%s: want the HDR10+ of the tags %q, got %q", tc.name, tc.tag, got)
		}
	}
}

// TestCheckHDR10PlusOutput runs the check of an output on files made for the test: an HDR10+ clip
// checked against its own payloads passes; against them reversed, one fewer or one more, a
// payload of another byte, or checked on a clip carrying no HDR10+, it fails naming what differs.
// Then on literal packets, which no clip made with libx265 holds: an HDR10+ message in an SEI NAL
// unit of two messages, a packet carrying one in a suffix SEI NAL unit too, two packets of one
// presentation timestamp, and a packet without one each fail naming it.
func TestCheckHDR10PlusOutput(t *testing.T) {
	hpTools(t)
	ctx := context.Background()
	dir := t.TempDir()
	clip := hpSource(t, ctx, dir, "hp.mkv", dvProfile81)
	none := dynamicSource(t, ctx, dir, "none.mkv", dvProfile81, dynamicOptions{noDolbyVision: true})
	packets, _, err := ffmpeg.ReadPacketMetadata(ctx, ffmpeg.PacketMetadataConfig{Path: clip})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(packets, func(a, b ffmpeg.PacketMetadata) int { return int(a.PTS - b.PTS) })
	var payloads [][]byte
	for _, p := range packets {
		payloads = append(payloads, p.HDR10Plus[0].Payload)
	}
	reversed := slices.Clone(payloads)
	slices.Reverse(reversed)
	altered := slices.Clone(payloads)
	altered[47] = append(slices.Clone(altered[47][:len(altered[47])-1]), altered[47][len(altered[47])-1]^1)
	for _, tc := range []struct {
		name, path string
		payloads   [][]byte
		err        string
	}{
		{"its own", clip, payloads, ""},
		{"reversed", clip, reversed, "frame 1 in presentation order does not carry the HDR10+ metadata of the source's frame 1"},
		{"one fewer", clip, payloads[:47], "48 frames carry HDR10+ where 47 entries were injected"},
		{"one more", clip, append(slices.Clone(payloads), payloads[0]), "48 frames carry HDR10+ where 49 entries were injected"},
		{"a byte", clip, altered, "frame 48 in presentation order does not carry the HDR10+ metadata of the source's frame 48"},
		{"none", none, payloads, "packet 1 (presentation timestamp 0) carries 0 HDR10+ messages"},
	} {
		var w bytes.Buffer
		err := checkHDR10PlusOutput(ctx, &w, tc.path, &hdr10Plus{kept: true, payloads: tc.payloads}, false)
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || err.Error() != tc.err) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.err, err)
		}
	}
	// literal packets, in decode order, each case failing one check alone: the others pass on it,
	// its payloads those of the frames in presentation order
	message := func(payload []byte, messages int) []ffmpeg.HDR10PlusMessage {
		return []ffmpeg.HDR10PlusMessage{{Payload: payload, Messages: messages}}
	}
	p1, p2 := []byte{0xb5, 0, 0x3c, 0, 1, 4, 1, 0x40}, []byte{0xb5, 0, 0x3c, 0, 1, 4, 1, 0x41}
	for _, tc := range []struct {
		name    string
		packets []ffmpeg.PacketMetadata
		err     string
	}{
		{"its own", []ffmpeg.PacketMetadata{{PTS: 42, HasPTS: true, HDR10Plus: message(p2, 1)}, {PTS: 0, HasPTS: true, HDR10Plus: message(p1, 1)}}, ""},
		{"two messages in its SEI NAL unit", []ffmpeg.PacketMetadata{{PTS: 0, HasPTS: true, HDR10Plus: message(p1, 1)}, {PTS: 42, HasPTS: true, HDR10Plus: message(p2, 2)}},
			"packet 2 (presentation timestamp 42) carries its HDR10+ message in an SEI NAL unit of 2 messages"},
		{"a suffix SEI NAL unit", []ffmpeg.PacketMetadata{{PTS: 0, HasPTS: true, HDR10Plus: message(p1, 1)}, {PTS: 42, HasPTS: true, HDR10Plus: message(p2, 1), HDR10PlusSuffix: 1}},
			"packet 2 (presentation timestamp 42) carries HDR10+ in a suffix SEI NAL unit"},
		{"a presentation timestamp twice", []ffmpeg.PacketMetadata{{PTS: 0, HasPTS: true, HDR10Plus: message(p1, 1)}, {PTS: 0, HasPTS: true, HDR10Plus: message(p2, 1)}},
			"two packets have the presentation timestamp 0"},
		// a packet without a timestamp, the value of its field past the other's
		{"no presentation timestamp", []ffmpeg.PacketMetadata{{PTS: 0, HasPTS: true, HDR10Plus: message(p1, 1)}, {PTS: 42, HDR10Plus: message(p2, 1)}},
			"packet 2 has no presentation timestamp"},
	} {
		err := checkHDR10PlusPackets(tc.packets, [][]byte{p1, p2})
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || err.Error() != tc.err) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.err, err)
		}
	}
}

// TestCarryHDR10PlusInjection runs carryDynamicMetadata on the merged encodes of a source carrying
// HDR10+ and Dolby Vision with an hdr10plus_tool standing in whose injection fails (said with the end
// of its standard error), gives the entries in reverse, leaves the last one out (hdr10plus_tool then
// repeats an entry and ends with status 0), or changes one byte of the last slice of the stream it
// wrote: each drops HDR10+ alone, said once with its cause, and the intermediate returned carries
// Dolby Vision. With a dovi_tool standing in whose injection changes one byte of libx265's options
// SEI in the stream it wrote, Dolby Vision is dropped alone, said once, and the intermediate carries
// HDR10+ and no RPU. The stand-ins are shell scripts: Unix alone.
func TestCarryHDR10PlusInjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	hpTools(t)
	dvTools(t)
	ctx := context.Background()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not found")
	}
	source := dynamicSource(t, ctx, t.TempDir(), "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	work := t.TempDir()
	merged := filepath.Join(work, "merged.mkv")
	// the merged encodes, the source's video re-encoded without its dynamic metadata
	if said, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", source, "-map", "0:V:0",
		"-c:v", "libx265", "-x265-params", "log-level=error:bframes=4:b-pyramid=1:keyint=24", "-pix_fmt", "yuv420p10le",
		"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc", merged).CombinedOutput(); err != nil {
		t.Fatalf("%s\n%s", err, said)
	}
	_, plan, err := hpPlan(t, ctx, source, hdr10plustool.Binary)
	if err != nil || !plan.hdr10PlusKept() || !plan.dolbyVisionKept() {
		t.Fatalf("want both kept, got %v, %+v, %+v", err, plan.hdr10Plus, plan.dolbyVision)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: source})
	if err != nil {
		t.Fatal(err)
	}
	stream := stats.VideoTrackSkippingCovers()
	frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: source, Timestamps: true})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetReadFrames(frames)
	var w bytes.Buffer
	mapDolbyVisionFrames(&w, plan, stream, work)
	mapHDR10PlusFrames(&w, plan, stream, work)
	if !plan.hdr10PlusKept() || !plan.dolbyVisionKept() {
		t.Fatalf("want both mapped, got\n%s", w.String())
	}
	edit := func(code string) string {
		return "case \"$1\" in inject) j=\"$5\"; e=\"$j.edited.json\"; python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); " + code +
			"; json.dump(d, open(sys.argv[2], \"w\"))' \"$j\" \"$e\" || exit $?; exec \"$real\" inject -i \"$3\" -j \"$e\" -o \"$7\";; esac\nexec \"$real\" \"$@\"\n"
	}
	// a script of a stand-in running the real program, then changing with python3 one byte of the
	// stream its injection (subcommand) wrote, its last argument: code changes d, its bytes
	alter := func(subcommand, code string) string {
		return "case \"$1\" in " + subcommand + ") \"$real\" \"$@\" || exit $?; eval \"out=\\${$#}\"; python3 -c 'import sys; f=sys.argv[1]; d=bytearray(open(f, \"rb\").read()); " +
			code + "; open(f, \"wb\").write(d)' \"$out\"; exit $?;; esac\nexec \"$real\" \"$@\"\n"
	}
	for _, tc := range []struct {
		name, script, doviTool, cause string
	}{
		{"fails", "case \"$1\" in inject) echo 'Error: made up' >&2; exit 2;; esac\nexec \"$real\" \"$@\"\n", "",
			"its injection failed: hdr10plus_tool failed: exit status 2, its standard error ending with:\n\tError: made up\n"},
		{"reversed", edit("d[\"SceneInfo\"].reverse()"), "",
			"the check of the stream carrying it failed: frame 1 in presentation order does not carry the HDR10+ metadata of the source's frame 1"},
		{"the last left out", edit("d[\"SceneInfo\"].pop()"), "",
			"the check of the stream carrying it failed: frame 48 in presentation order does not carry the HDR10+ metadata of the source's frame 48"},
		// the last byte of the stream, a byte of the last slice
		{"a byte elsewhere", alter("inject", "d[-1] ^= 1"), "",
			"its injection changed the stream beyond what it adds: NAL unit "},
		// a byte of libx265's options SEI, before the first access unit
		{"Dolby Vision's injection changes a byte", "", alter("inject-rpu", "d[d.index(b\"x265\")] = ord(\"X\")"),
			"its injection changed the stream beyond what it adds: NAL unit "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.script != "" {
				previous := hdr10plustool.Binary
				hdr10plustool.Binary = hpStandIn(t, tc.script)
				t.Cleanup(func() { hdr10plustool.Binary = previous })
			}
			if tc.doviTool != "" {
				real, err := exec.LookPath(dovitool.Binary)
				if err != nil {
					t.Fatal(err)
				}
				standIn := filepath.Join(t.TempDir(), "dovi_tool")
				if err = os.WriteFile(standIn, []byte("#!/bin/sh\nreal="+shellQuote(real)+"\n"+tc.doviTool), 0o755); err != nil {
					t.Fatal(err)
				}
				previous := dovitool.Binary
				dovitool.Binary = standIn
				t.Cleanup(func() { dovitool.Binary = previous })
			}
			hp := &hdr10Plus{kept: true, payloads: plan.hdr10Plus.payloads, jsonPath: plan.hdr10Plus.jsonPath}
			dv := &dolbyVision{kept: true, rpus: plan.dolbyVision.rpus, rpusPath: plan.dolbyVision.rpusPath}
			var said bytes.Buffer
			video, err := carryDynamicMetadata(ctx, &said, merged, []dynamicMetadataCarrier{hdr10PlusCarrier{hp}, dolbyVisionCarrier{dv}}, t.TempDir(), false)
			dropped, kept := "HDR10+", dv.kept
			if tc.doviTool != "" {
				dropped, kept = "Dolby Vision", hp.kept
			}
			if err != nil || video == merged || hp.kept == dv.kept || !kept {
				t.Fatalf("want %s dropped alone and an intermediate, got %q, %v, HDR10+ kept %t, Dolby Vision kept %t\n%s", dropped, video, err, hp.kept, dv.kept, said.String())
			}
			want := "WARNING: " + dropped + " is not kept: " + tc.cause
			if strings.Count(said.String(), want) != 1 || strings.Count(said.String(), "WARNING") != 1 {
				t.Errorf("want %q once and no other warning, got\n%s", want, said.String())
			}
			if tc.doviTool != "" {
				if err := checkHDR10PlusOutput(ctx, io.Discard, video, hp, false); err != nil {
					t.Errorf("want the intermediate carrying HDR10+, got %v", err)
				}
				if rpus, _ := dvShownRPUs(t, ctx, video); slices.ContainsFunc(rpus, func(rpu []byte) bool { return rpu != nil }) {
					t.Errorf("want no RPU in the intermediate")
				}
				return
			}
			if got := hpShownFrames(t, ctx, video); slices.ContainsFunc(got, func(frame string) bool { return frame != "" }) {
				t.Errorf("want no HDR10+ in the intermediate, got %v", hpMaxScl(got))
			}
			if rpus, _ := dvShownRPUs(t, ctx, video); !slices.EqualFunc(rpus, dv.rpus, bytes.Equal) {
				t.Errorf("want the intermediate carrying the RPUs")
			}
		})
	}
}

// TestEncodeHDR10PlusOutputChecked runs encode for real (libx265) on the source carrying HDR10+ and
// Dolby Vision with an ffmpeg standing in for the remux of the output carrying them, which takes
// the prefix SEI NAL units out of what it wrote: the end check of HDR10+ fails, the run says so and
// writes the output again without it, Dolby Vision kept, tagged with HDR10+ dropped. The stand-in is
// a shell script: Unix alone.
func TestEncodeHDR10PlusOutputChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	dvEncodeTools(t)
	hpTools(t)
	ctx := context.Background()
	source := dynamicSource(t, ctx, t.TempDir(), "both.mkv", dvProfile81, dynamicOptions{hdr10Plus: -1})
	rpus, _ := dvShownRPUs(t, ctx, source)
	real, err := exec.LookPath(ffmpeg.FFMPEGBinary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mark := filepath.Join(t.TempDir(), "remuxed")
	standIn := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\n" +
		"real=" + shellQuote(real) + "\n" +
		"eval \"last=\\${$#}\"\n" +
		"case \"$last\" in " + shellQuote(dir+"/.output.mkv.") + "*" + shellQuote(".unchecked.mkv") + ")\n" +
		"  if [ ! -e " + shellQuote(mark) + " ]; then\n" +
		"  : > " + shellQuote(mark) + "\n" +
		"  \"$real\" \"$@\" || exit $?\n" +
		"  \"$real\" -loglevel error -nostdin -y -i \"$last\" -map 0 -c copy -bsf:v filter_units=remove_types=39 \"$last.stripped.mkv\" || exit $?\n" +
		"  exec mv \"$last.stripped.mkv\" \"$last\"\n" +
		"  fi;;\n" +
		"esac\n" +
		"exec \"$real\" \"$@\"\n"
	if err = os.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	log, output, err := dvEncode(t, dir, t.TempDir(), nil, source, "--"+ffmpegPathFlagName, standIn)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("the stand-in never met the remux under the temporary name: %s\n%s", err, log)
	}
	for _, said := range []string{"WARNING: HDR10+ is not kept: packet 1 (presentation timestamp 0) carries 0 HDR10+ messages; writing the output again without it\n",
		"\tDolby Vision kept: profile 8.1, 48 RPUs\n"} {
		if strings.Count(log, said) != 1 {
			t.Errorf("want %q once, got\n%s", said, log)
		}
	}
	if strings.Contains(log, "HDR10+ kept") {
		t.Errorf("want HDR10+ not said kept, got\n%s", log)
	}
	checkHPDropped(t, "the check failed", output, metadata.DynamicMetadataHDR10Plus)
	if out := readDVOutput(t, ctx, output); !slices.EqualFunc(out.rpus, rpus, bytes.Equal) {
		t.Errorf("want the output carrying the RPUs of the source")
	}
}

// TestEncodeHDR10PlusAV1 runs encode for real with libsvtav1 on the HDR10+ source: HDR10+ is not
// kept, said with why, and the output carries none, tagged so.
func TestEncodeHDR10PlusAV1(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	source := hpSource(t, ctx, t.TempDir(), "hp.mkv", dvProfile81)
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, source, "--"+encoderFlagName, string(ffmpeg.AV1EncoderSVTAV1))
	if err != nil {
		if strings.Contains(log, "libsvtav1") && strings.Contains(log, "not available") {
			t.Skip("ffmpeg has no libsvtav1")
		}
		t.Fatalf("encode: %s\n%s", err, log)
	}
	if want := "WARNING: HDR10+ is not kept: HDR10+ is carried in HEVC outputs only, hdr10plus_tool reading and writing HEVC streams alone, and libsvtav1 encodes AV1\n"; strings.Count(log, want) != 1 {
		t.Errorf("want %q once, got\n%s", want, log)
	}
	tags := hpTags(t, output)
	if tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"] != metadata.DynamicMetadataHDR10Plus {
		t.Errorf("want HDR10+ tagged dropped, got %q", tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"])
	}
	if value, found := tags["SPTENC_HDR_HDR10PLUS"]; found {
		t.Errorf("want no SPTENC_HDR_HDR10PLUS, got %q", value)
	}
}

// TestEncodePreSplitDropsHDR10Plus runs encode for real (libx265) on a pre-split directory whose one
// segment and original file carry HDR10+: a directory drops it, said, reads no metadata of a packet
// (nothing said kept), and the output carries none, tagged so.
func TestEncodePreSplitDropsHDR10Plus(t *testing.T) {
	hpEncodeTools(t)
	ctx := context.Background()
	segments := t.TempDir()
	source := hpSource(t, ctx, segments, "seg_01.mkv", dvProfile81)
	original := filepath.Join(t.TempDir(), "original.mkv")
	if err := os.WriteFile(original, mustRead(t, source), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log, output, err := dvEncode(t, dir, dir, nil, segments, "--"+originalFileFlagName, original)
	if err != nil {
		t.Fatalf("encode: %s\n%s", err, log)
	}
	for _, want := range []string{
		"WARNING: segment seg_01.mkv, and with it every segment of " + filepath.Base(segments) + ", carries HDR10+ dynamic metadata, which the output does not carry: the output is HDR10, its base layer and static metadata\n",
		"WARNING: the original file original.mkv carries HDR10+ dynamic metadata, which sptenc does not carry: the output is HDR10, the pictures and static metadata of the segments\n",
	} {
		if strings.Count(log, want) != 1 {
			t.Errorf("want %q once, got\n%s", want, log)
		}
	}
	if strings.Contains(log, "Keeping HDR10+") || strings.Contains(log, "HDR10+ kept") {
		t.Errorf("want nothing said kept, got\n%s", log)
	}
	checkHPDropped(t, "a pre-split directory", output, metadata.DynamicMetadataHDR10Plus)
}
