package main

import "github.com/hekmon/sptenc/metadata"

// droppedDynamicMetadata names the dynamic metadata of a PQ source that its output does not carry,
// as its tags name them (see metadata.HDR.DynamicMetadataDropped): Dolby Vision, told by the
// configuration record of the stream or by the RPU of the first frame, unless the output keeps it
// (see planDolbyVision), then HDR10+, told by its side data, unless the output keeps it (see
// planHDR10Plus), or carried in a suffix SEI NAL unit alone (hdrSource.hdr10PlusSuffix), each carried
// by the source (the first segment of a directory) or by the original file of a directory. The very
// kinds dynamicMetadataWarning and originalDynamicMetadataWarning warn about,
// empty when they warn of none (an SDR source, whose side data are not read, included).
func (source hdrSource) droppedDynamicMetadata() (dropped []string) {
	if (carriesDolbyVision(source.sideData) && !source.dolbyVisionKept()) || carriesDolbyVision(source.original) {
		dropped = append(dropped, metadata.DynamicMetadataDolbyVision)
	}
	if (source.sideData.HDR10Plus && !source.hdr10PlusKept()) || source.hdr10PlusSuffix || source.original.HDR10Plus {
		dropped = append(dropped, metadata.DynamicMetadataHDR10Plus)
	}
	return
}

// metadataHDR returns what the tags of an encode say of an HDR source (see metadata.HDR), nil for an
// SDR one, whose tags stay those an SDR encode always wrote. bandingPQ is whether the run reads the
// banding with the PQ transfer (vmafSetup.bandingPQ): the tags state what the passes did.
func (source hdrSource) metadataHDR(bandingPQ bool) *metadata.HDR {
	if !source.pq {
		return nil
	}
	return &metadata.HDR{BandingPQ: bandingPQ, DynamicMetadataDropped: source.droppedDynamicMetadata(),
		DolbyVision: source.dolbyVision.tag(), HDR10Plus: source.hdr10Plus.tag(), ContentLightLevel: source.light.tag()}
}
