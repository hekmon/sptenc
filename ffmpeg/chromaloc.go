package ffmpeg

import (
	"context"
	"fmt"
	"strconv"
)

// The chroma locations ffprobe names (chroma_location), in the order of libavutil's
// AVChromaLocation from AVCHROMA_LOC_LEFT: the HEVC chroma_sample_loc_type of each is its index
// here (ITU-T H.265, figure E-1), "unspecified" and an empty value declaring none.
var chromaLocations = []string{"left", "center", "topleft", "top", "bottomleft", "bottom"}

// ChromaLocationUnspecified is what ffprobe and the setparams filter name a chroma location that
// is not declared.
const ChromaLocationUnspecified = "unspecified"

// declaredChromaLocation returns the chroma location ffprobe names when it is one of
// chromaLocations, "" otherwise ("unspecified", empty, or a name this package does not know).
func declaredChromaLocation(location string) string {
	for _, known := range chromaLocations {
		if location == known {
			return location
		}
	}
	return ""
}

// EncodeChromaLocation returns the chroma location the encode of a video stream declares in its
// bitstream (see WHY THE CHROMA LOCATION IN THE BITSTREAM): the one the stream declares when its
// pictures are 4:2:0 YUV, "" when it declares none, when they are not 4:2:0 YUV, and for nil (a
// stream that could not be probed). The encoder functions of this package read it from the probe of
// their input; encode reads it from the first of its inputs to know what its output declares (see
// verifyColorMetadata in cmd/sptenc).
//
// # WHY THE CHROMA LOCATION IN THE BITSTREAM
//
// A picture's chroma location says where its chroma samples sit against its luma ones: a decoder
// upsamples the chroma from there, and a picture read from another place has its colors half a
// chroma sample off. The master and the encodes hold the very chroma samples of the source (a 4:2:0
// source is not resampled, an RGB or full chroma one is subsampled on the left: see
// FullChromaToMasterFilter), so they are sited where the source's are, and an encode must declare
// it. Measured with sptenc's arguments, on FFV1 masters of 640x360 declaring topleft, left and
// center, with ffmpeg 9.0.2 and its master build of 2026-12 (N-130592) alike, the location read
// from the bitstream with the trace_headers filter:
//   - libx265 and libsvtav1 write the location of the frames they are given (libx265 in its VUI,
//     chroma_loc_info_present_flag 1; libsvtav1 the chroma_sample_position of its sequence header
//     for left and topleft, 0, unknown, for center).
//   - hevc_nvenc writes none (chroma_loc_info_present_flag 0): its encodes decode as left, HEVC's
//     default, whatever their pictures, and their Matroska track declares the frames' location (the
//     wrapper sets it on the codec context), so the track and the bitstream disagree. av1_nvenc
//     writes chroma_sample_position 0, unknown, whatever the location of its frames.
//   - The encoders' -chroma_sample_location output option changed nothing in the bitstream of
//     either NVENC encoder, the same packets as without it.
//   - A bitstream filter writes it whatever the encoder: hevc_metadata's chroma_sample_loc_type, and
//     av1_metadata's chroma_sample_position, did with all four. Given the location libx265 and
//     libsvtav1 wrote already, they left their packets as they were, the same MD5 for every packet;
//     on the NVENC encodes they changed the parameter sets alone, the decoded pictures the same:
//     hevc_nvenc's in the hvcC of the Matroska track, which holds them all, the packets the same;
//     av1_nvenc's sequence header, which is in-band, in other packets.
//
// So every encoder function of this package runs its encode through the filter of its codec with
// the location of its input (see hevcChromaLocationBSF and av1ChromaLocationBSF): one mechanism for
// every encoder, which needs nothing of the encoder's own support. On a source whose pictures are
// read from another location, the VMAF passes of ffmpeg's master build convert one input's chroma
// before libvmaf (see vmafSameChromaLocation), and a player shows the output half a chroma sample
// off.
//
// # WHY 4:2:0 INPUTS ALONE
//
// An encoder takes 4:2:0 pictures (yuv420p10le, p010le): an input of another subsampling is
// converted by the encode itself, and where the conversion sites its chroma depends on the build.
// Measured on a 4:2:2 FFV1 clip declaring topleft, converted to yuv420p10le as the encodes and the
// master convert it: the master build sited it topleft and declared so, ffmpeg 9.0.2 gave the
// pictures the master build gives a 4:2:2 clip declaring left, declaring none. The location the
// input declares is then not that of the pictures encoded, and no bitstream filter is added: the
// encoder writes what its frames declare, as it did. A 4:2:0 input is not resampled by the encode
// (only its bit depth may change), so its location is that of the pictures encoded.
//
// # EDGE CASES
//
//   - AV1 can only declare left (vertical) and topleft (colocated) in its sequence header: the
//     other locations, center among them, are declared unknown (see AV1ChromaLocation), which no
//     reader can mistake for another location; the Matroska track of the encode declares the
//     frames' location all the same (libsvtav1 and av1_nvenc on a clip declaring center: the track
//     center, the bitstream unknown).
//   - The location a stream declares is read from its probe: where a Matroska track and its
//     bitstream disagree, ffprobe gives one of the two, which is taken for the pictures' (not
//     resolved).
func EncodeChromaLocation(video *FFProbeBinaryStream) string {
	if video == nil || !IsYUV420(video.PixFmt) {
		return ""
	}
	return declaredChromaLocation(video.ChromaLocation)
}

// AV1ChromaLocation returns the chroma location an AV1 bitstream declares for pictures sited at
// location, as ffmpeg reads it back: left and topleft are what the chroma_sample_position of a
// sequence header can say (vertical and colocated), every other location is declared unknown,
// which ffmpeg reads as "unspecified", and "" stays "".
func AV1ChromaLocation(location string) string {
	switch location {
	case "":
		return ""
	case "left", "topleft":
		return location
	default:
		return ChromaLocationUnspecified
	}
}

// hevcChromaLocationBSF returns the bitstream filter declaring the chroma location of an HEVC
// encode (see EncodeChromaLocation), "" when there is none to declare: hevc_metadata's
// chroma_sample_loc_type, the index of the location in chromaLocations, which ITU-T H.265 numbers
// from left (0) to bottom (5). It sets chroma_loc_info_present_flag and both fields' types.
func hevcChromaLocationBSF(location string) string {
	for i, known := range chromaLocations {
		if location == known {
			return "hevc_metadata=chroma_sample_loc_type=" + strconv.Itoa(i)
		}
	}
	return ""
}

// av1ChromaLocationBSF returns the bitstream filter declaring the chroma location of an AV1 encode
// (see EncodeChromaLocation), "" when there is none to declare: av1_metadata's
// chroma_sample_position, vertical for left, colocated for topleft, unknown for the locations AV1
// can not declare (see AV1ChromaLocation), written all the same so that no encoder declares another.
func av1ChromaLocationBSF(location string) string {
	switch AV1ChromaLocation(declaredChromaLocation(location)) {
	case "left":
		return "av1_metadata=chroma_sample_position=vertical"
	case "topleft":
		return "av1_metadata=chroma_sample_position=colocated"
	case ChromaLocationUnspecified:
		return "av1_metadata=chroma_sample_position=unknown"
	default:
		return ""
	}
}

// probeChromaLocation returns the chroma location an encode of input declares (see
// EncodeChromaLocation), from a probe of it, for an encoder function that makes no probe of its own:
// a probe that fails is said through runtimeError, and the encode then declares none, the encoder
// writing what its frames declare.
func probeChromaLocation(ctx context.Context, input string, runtimeError func(err error)) string {
	stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: input})
	if err != nil {
		if runtimeError != nil {
			runtimeError(fmt.Errorf("failed to probe input for its chroma location: %w, declaring none", err))
		}
		return ""
	}
	return EncodeChromaLocation(stats.VideoTrackSkippingCovers())
}
