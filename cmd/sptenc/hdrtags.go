package main

import "github.com/hekmon/sptenc/metadata"

// droppedDynamicMetadata names the dynamic metadata of a PQ source that its output does not carry,
// as its tags name them (see metadata.HDR.DynamicMetadataDropped): Dolby Vision, told by the
// configuration record of the stream or by the RPU of the first frame, then HDR10+, told by its side
// data. The very kinds dynamicMetadataWarning warns about, empty when it warns of none (an SDR
// source, whose side data are not read, included).
func (source hdrSource) droppedDynamicMetadata() (dropped []string) {
	if source.sideData.DolbyVision != nil || source.sideData.DolbyVisionRPU {
		dropped = append(dropped, metadata.DynamicMetadataDolbyVision)
	}
	if source.sideData.HDR10Plus {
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
	return &metadata.HDR{BandingPQ: bandingPQ, DynamicMetadataDropped: source.droppedDynamicMetadata()}
}
