package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/metadata"
)

// TestDroppedDynamicMetadata holds the dynamic metadata the tags of an encode say were dropped, on
// literal sources: the very kinds the warning of the run names, Dolby Vision (a configuration
// record, an RPU alone) before HDR10+, none for a PQ source carrying neither; and what the tags are
// told of a source, nothing for an SDR one.
func TestDroppedDynamicMetadata(t *testing.T) {
	const what = "the source x.mkv"
	record := &ffmpeg.DolbyVisionRecord{Profile: 7, BLCompatibilityID: 6}
	for _, tc := range []struct {
		name    string
		data    ffmpeg.HDRSideData
		dropped []string
	}{
		{name: "HDR10"},
		{name: "a Dolby Vision record", data: ffmpeg.HDRSideData{DolbyVision: record},
			dropped: []string{metadata.DynamicMetadataDolbyVision}},
		{name: "a Dolby Vision RPU alone", data: ffmpeg.HDRSideData{DolbyVisionRPU: true},
			dropped: []string{metadata.DynamicMetadataDolbyVision}},
		{name: "a Dolby Vision record and its RPU", data: ffmpeg.HDRSideData{DolbyVision: record, DolbyVisionRPU: true},
			dropped: []string{metadata.DynamicMetadataDolbyVision}},
		{name: "HDR10+", data: ffmpeg.HDRSideData{HDR10Plus: true},
			dropped: []string{metadata.DynamicMetadataHDR10Plus}},
		{name: "Dolby Vision and HDR10+", data: ffmpeg.HDRSideData{DolbyVisionRPU: true, HDR10Plus: true},
			dropped: []string{metadata.DynamicMetadataDolbyVision, metadata.DynamicMetadataHDR10Plus}},
	} {
		source := hdrSource{pq: true, sideData: tc.data}
		if got := source.droppedDynamicMetadata(); !slices.Equal(got, tc.dropped) {
			t.Errorf("%s: want %q dropped, got %q", tc.name, tc.dropped, got)
		}
		// the tags say dropped what the run warned about, and only that
		warning := source.dynamicMetadataWarning(what)
		if (warning != "") != (len(tc.dropped) > 0) {
			t.Errorf("%s: the warning %q and the tags %q disagree", tc.name, warning, tc.dropped)
		}
		for _, kind := range tc.dropped {
			if !strings.Contains(warning, kind) {
				t.Errorf("%s: %s tagged as dropped, not in the warning %q", tc.name, kind, warning)
			}
		}
		for _, bandingPQ := range []bool{false, true} {
			tags := source.metadataHDR(bandingPQ)
			if tags == nil || tags.BandingPQ != bandingPQ || !slices.Equal(tags.DynamicMetadataDropped, tc.dropped) {
				t.Errorf("%s: want the tags told BandingPQ %t and %q dropped, got %+v", tc.name, bandingPQ, tc.dropped, tags)
			}
		}
	}
	if tags := (hdrSource{}).metadataHDR(false); tags != nil {
		t.Errorf("an SDR source: want nothing told of HDR, got %+v", tags)
	}
}

// TestEncodePQTags runs encode for real (libx265, the network replaced by brightnessScorer, scratch
// cache and temporary directories) on a clip declaring the PQ transfer and BT.2020's primaries and
// matrix, with an ffmpeg whose libvmaf runs the HDR models: its output names the HDR model of its
// height and, the CAMBI gate on by default, says its banding was read with the PQ transfer beside
// the CAMBI tags, and says nothing dropped, the clip carrying no dynamic metadata. With both CAMBI
// thresholds at -1 the run measures no banding: no CAMBI tag, the transfer included.
func TestEncodePQTags(t *testing.T) {
	encodeTools(t)
	if !hdrModelsRun(t) {
		t.Skip("the libvmaf of ffmpeg has no HDR model")
	}
	ctx := context.Background()
	pq := testClipTransfer(t, ctx, t.TempDir(), "pq.mkv", "smpte2084")
	for _, tc := range []struct {
		name  string
		args  []string
		cambi bool
	}{
		{name: "the CAMBI gate on", cambi: true},
		{name: "the CAMBI gate off", args: []string{"--" + cambiMeanFlagName, "-1", "--" + cambiMaxFlagName, "-1"}},
	} {
		work := t.TempDir()
		output := filepath.Join(work, "output.mkv")
		args := append([]string{"encode", "--" + encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
			"--" + statsCacheDirFlagName, filepath.Join(work, "cache"), "--" + cacheProfileFlagName, "test",
			"--" + tmpDirFlagName, work}, tc.args...)
		log, err := runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, append(args, pq, output)...)
		if err != nil {
			t.Fatalf("%s: encode: %s\n%s", tc.name, err, log)
		}
		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: output})
		if err != nil {
			t.Fatalf("%s: failed to probe the output: %s", tc.name, err)
		}
		video := stats.VideoTrack()
		if video == nil {
			t.Fatalf("%s: no video stream in the output", tc.name)
		}
		if got := video.Tags["SPTENC_VMAF_MODEL"]; got != string(ffmpeg.VMAFModelHDRFHD) {
			t.Errorf("%s: want SPTENC_VMAF_MODEL=%s, got %q", tc.name, ffmpeg.VMAFModelHDRFHD, got)
		}
		if got, found := video.Tags["SPTENC_HDR_DYNAMIC_METADATA_DROPPED"]; found {
			t.Errorf("%s: the clip carries no dynamic metadata, want nothing said dropped, got %q", tc.name, got)
		}
		eotf, found := video.Tags["SPTENC_CAMBI_EOTF"]
		switch {
		case tc.cambi && eotf != "pq":
			t.Errorf("%s: want SPTENC_CAMBI_EOTF=pq, got %q (found %t)", tc.name, eotf, found)
		case tc.cambi && video.Tags["SPTENC_CAMBI_RESULT_ADDED_MEAN"] == "":
			t.Errorf("%s: want the CAMBI results tagged, got %v", tc.name, video.Tags)
		case !tc.cambi:
			for key := range video.Tags {
				if strings.HasPrefix(key, "SPTENC_CAMBI_") {
					t.Errorf("%s: the banding not measured, want no CAMBI tag, got %s", tc.name, key)
				}
			}
		}
	}
}
