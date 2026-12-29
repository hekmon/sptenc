package ffmpeg

import "testing"

// The filter graphs of the libvmaf passes, written out: a change to what a pass feeds libvmaf shows
// here as a string that differs, whatever the scores of the clips the other tests run.

const (
	vmafGraphTestReport      = "/tmp/seg_000001.mkv_vmaf.json"
	vmafProbeGraphTestReport = "/tmp/sptenc-vmaf-probe-1.json"
)

// vmafComputeGraphCases are the filter graphs of VMAFCompute passes on SDR inputs, on 8 threads.
var vmafComputeGraphCases = []struct {
	name                 string
	distorted, reference vmafInput
	pass                 vmafPass
	graph                string
}{
	{
		name:  "score",
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:  "original, model without CAMBI",
		pass:  vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Original: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v0.6.1:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:  "banding",
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:  "both",
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Banding: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:  "both scores and banding",
		pass:  vmafPass{model: VMAFModelUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true, Banding: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_1d5h_2160\\:cambi.cambi_max_val=0\\:name=fidelity|version=vmaf_v1.0.16_1d5h_2160\\:name=original:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// both inputs decoded by hardware, repacked into the format of a software decode
		name:      "hardware repack",
		distorted: vmafInput{repack: "format=pix_fmts=yuv420p:color_ranges=tv"},
		reference: vmafInput{repack: "format=pix_fmts=yuv420p:color_ranges=tv"},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,format=pix_fmts=yuv420p:color_ranges=tv,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,format=pix_fmts=yuv420p:color_ranges=tv,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:      "RGB reference",
		reference: vmafInput{rgbToYUV: YUVMatrixBT709},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,scale=out_color_matrix=bt709:out_range=tv:out_chroma_loc=left,format=yuv420p10le,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:      "RGB distorted",
		distorted: vmafInput{rgbToYUV: YUVMatrixBT2020NC},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,scale=out_color_matrix=bt2020nc:out_range=tv:out_chroma_loc=left,format=yuv420p10le,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:      "colour filter",
		reference: vmafInput{color: "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m"},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// the RGB reference converted to YUV before its colors are
		name: "RGB reference and colour filter",
		reference: vmafInput{rgbToYUV: YUVMatrixBT709,
			color: "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m"},
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,scale=out_color_matrix=bt709:out_range=tv:out_chroma_loc=left,format=yuv420p10le,colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// limited range gray inputs decoded by hardware: converted by their filter, and not brought back to
		// gray first, then the colours of the reference
		name:      "limited range gray, hardware decode and colour filter",
		distorted: vmafInput{repack: "format=pix_fmts=gray:color_ranges=tv", limitedGray: true},
		reference: vmafInput{repack: "format=pix_fmts=gray10le:color_ranges=tv", limitedGray: true,
			color: "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=bt709:trc=bt709"},
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=pc,scale=out_range=pc,format=yuv420p|yuv420p9le|yuv420p10le|yuv420p12le|yuv420p14le|yuv420p16le,setparams=range=tv,scale=out_chroma_loc=left,format=yuv420p10le,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=pc,scale=out_range=pc,format=yuv420p|yuv420p9le|yuv420p10le|yuv420p12le|yuv420p14le|yuv420p16le,setparams=range=tv,scale=out_chroma_loc=left,format=yuv420p10le,colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=bt709:trc=bt709,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// a full chroma reference against a 4:2:0 distorted video of 10 bits
		name:      "chroma filter",
		reference: vmafInput{chroma: "scale=out_chroma_loc=left:out_range=tv,format=yuv420p10le"},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,scale=out_chroma_loc=left:out_range=tv,format=yuv420p10le,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// a 4:2:2 reference against a 4:2:0 distorted video: brought to its format from the chroma
		// location it declares, then relabelled (see vmafSameChromaLocation)
		name:      "4:2:2 reference",
		reference: vmafInput{chroma: "format=yuv420p10le"},
		pass:      vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,format=yuv420p10le,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// a full range 4:4:4 reference decoded by hardware, brought to the colors of an 8-bit 4:2:0
		// distorted video decoded by hardware: the order of the filters
		name:      "every filter on the reference",
		distorted: vmafInput{repack: "format=pix_fmts=yuv420p:color_ranges=tv"},
		reference: vmafInput{repack: "format=pix_fmts=yuvj444p:color_ranges=pc",
			color:  "colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m",
			chroma: "scale=out_chroma_loc=left:out_range=tv,format=yuv420p"},
		pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Banding: true}},
		graph: `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,format=pix_fmts=yuv420p:color_ranges=tv,setparams=colorspace=unknown:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,format=pix_fmts=yuvj444p:color_ranges=pc,colorspace=ispace=bt709:irange=tv:iprimaries=bt709:itrc=bt709:space=smpte170m:range=tv:primaries=smpte170m:trc=smpte170m,scale=out_chroma_loc=left:out_range=tv,format=yuv420p,setparams=colorspace=unknown:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
}

// TestVMAFComputeGraph checks the filter graph of VMAFCompute passes on SDR inputs: the scores, the
// banding and both, and each filter an input can be given, alone then together.
func TestVMAFComputeGraph(t *testing.T) {
	for _, tc := range vmafComputeGraphCases {
		if got := vmafComputeGraph(tc.distorted, tc.reference, tc.pass, vmafGraphTestReport, 8); got != tc.graph {
			t.Errorf("%s: want graph\n%s\ngot\n%s", tc.name, tc.graph, got)
		}
	}
}

// vmafProbeGraphCases are the filter graphs of the probes, each with the pass of the probe it names.
var vmafProbeGraphCases = func() []struct {
	name  string
	pass  vmafPass
	graph string
} {
	cambiAsIs, cambiClipped := vmafCAMBIProbePasses(VMAFModelFHD)
	v0AsIs, _ := vmafCAMBIProbePasses(VMAFModelV0FHD)
	return []struct {
		name  string
		pass  vmafPass
		graph string
	}{
		{
			// the preflight of libvmaf and sptenc check
			name:  "VMAFProbe, original score",
			pass:  vmafPass{model: VMAFModelFHD, measures: VMAFMeasures{Original: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, original score, model feeding on CAMBI",
			pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Original: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, original score, model without CAMBI",
			pass:  vmafPass{model: VMAFModelV0FHD, measures: VMAFMeasures{Original: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v0.6.1:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, fidelity",
			pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, banding",
			pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, fidelity and banding",
			pass:  vmafPass{model: VMAFModelFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Banding: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, both scores and banding",
			pass:  vmafPass{model: VMAFModelUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true, Banding: true}},
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_1d5h_2160\\:cambi.cambi_max_val=0\\:name=fidelity|version=vmaf_v1.0.16_1d5h_2160\\:name=original:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFCAMBIProbe, as is",
			pass:  cambiAsIs,
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFCAMBIProbe, clipped",
			pass:  cambiClipped,
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v1.0.16_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			// the one pass of a model without CAMBI: no clipped one follows
			name:  "VMAFCAMBIProbe, as is, model without CAMBI",
			pass:  v0AsIs,
			graph: `[0:V:0]format=yuv420p10le,split[distorted][reference];[distorted][reference]libvmaf=model=version=vmaf_v0.6.1:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
	}
}()

// TestVMAFProbeGraph checks the filter graph of each probe, and the pictures they are fed: testsrc2
// for VMAFProbe, at its default size and at the size it is given, the banded gradient for
// VMAFCAMBIProbe.
func TestVMAFProbeGraph(t *testing.T) {
	for _, tc := range vmafProbeGraphCases {
		if got := vmafProbeGraph(tc.pass, vmafProbeGraphTestReport); got != tc.graph {
			t.Errorf("%s: want graph\n%s\ngot\n%s", tc.name, tc.graph, got)
		}
	}
	for _, tc := range []struct{ got, want string }{
		{vmafProbePictures(vmafProbeWidth, vmafProbeHeight), "testsrc2=size=1920x1080:rate=2:duration=1"},
		{vmafProbePictures(320, 240), "testsrc2=size=320x240:rate=2:duration=1"},
		{vmafProbeBandedPictures, "color=black:size=1920x1080:rate=2:duration=1,format=yuv420p10le,geq=lum='64+floor(X/12)':cb=512:cr=512"},
	} {
		if tc.got != tc.want {
			t.Errorf("want pictures\n%s\ngot\n%s", tc.want, tc.got)
		}
	}
}

// vmafComputeGraphPQCases are the filter graphs of VMAFCompute passes of a PQ computation, on 8
// threads: each input relabelled last with the colours of the source (see vmafRelabel), the
// unspecified matrix before any conversion kept, and the banding read with the PQ transfer in a pass
// loading no model.
var vmafComputeGraphPQCases = []struct {
	name                 string
	distorted, reference vmafInput
	pass                 vmafPass
	graph                string
}{
	{
		name:      "score",
		distorted: vmafInput{relabel: VMAFHDRProbeColors},
		reference: vmafInput{relabel: VMAFHDRProbeColors},
		pass:      vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true, bandingPQ: true},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		name:      "banding",
		distorted: vmafInput{relabel: VMAFHDRProbeColors},
		reference: vmafInput{relabel: VMAFHDRProbeColors},
		pass:      vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, hdrModel: true, bandingPQ: true},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=pq:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// the distorted video declares its range, the reference none: the triple alone on the first
		name:      "range undeclared on the reference",
		distorted: vmafInput{relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		reference: vmafInput{relabel: VMAFHDRProbeColors},
		pass:      vmafPass{model: VMAFModelHDRUHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true, Original: true}, hdrModel: true, bandingPQ: true},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_1d5h_2160\\:cambi.cambi_max_val=0\\:name=fidelity|version=hdr_vmaf_v1.1.8_1d5h_2160\\:name=original:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
	{
		// an RGB reference: converted with the matrix it is told, past the unspecified one, then
		// relabelled
		name:      "RGB reference",
		distorted: vmafInput{relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		reference: vmafInput{rgbToYUV: YUVMatrixBT2020NC, relabel: VMAFColors{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}},
		pass:      vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: true, bandingPQ: true},
		graph:     `[0:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[distorted];[1:V:0]setpts=PTS-STARTPTS,setparams=colorspace=unknown,scale=out_color_matrix=bt2020nc:out_range=tv:out_chroma_loc=left,format=yuv420p10le,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:chroma_location=unspecified[reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/seg_000001.mkv_vmaf.json:n_threads=8`,
	},
}

// TestVMAFComputeGraphPQ checks the filter graph of VMAFCompute passes of a PQ computation, beside
// the SDR ones of TestVMAFComputeGraph, which they leave as they are.
func TestVMAFComputeGraphPQ(t *testing.T) {
	for _, tc := range vmafComputeGraphPQCases {
		if got := vmafComputeGraph(tc.distorted, tc.reference, tc.pass, vmafGraphTestReport, 8); got != tc.graph {
			t.Errorf("%s: want graph\n%s\ngot\n%s", tc.name, tc.graph, got)
		}
	}
}

// TestVMAFProbeGraphPQ checks the filter graph of a probe whose pictures declare colours, beside the
// probes of TestVMAFProbeGraph, whose pictures declare none: the colours declared once the pictures
// are 10 bits, before they are split, and the banding read with the PQ transfer.
func TestVMAFProbeGraphPQ(t *testing.T) {
	asIs, clipped := vmafCAMBIProbePasses(VMAFModelHDRFHD)
	for _, tc := range []struct {
		name  string
		pass  vmafPass
		tags  VMAFColors
		graph string
	}{
		{
			name:  "VMAFCAMBIProbe, as is",
			pass:  asIs,
			tags:  VMAFHDRProbeColors,
			graph: `[0:V:0]format=yuv420p10le,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,split[distorted][reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFCAMBIProbe, clipped",
			pass:  clipped,
			tags:  VMAFHDRProbeColors,
			graph: `[0:V:0]format=yuv420p10le,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,split[distorted][reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h\\:cambi.cambi_max_val=0:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
		{
			name:  "VMAFProbe, banding",
			pass:  vmafPass{model: VMAFModelHDRFHD, modelCAMBI: true, measures: VMAFMeasures{Banding: true}, hdrModel: true, bandingPQ: true},
			tags:  VMAFColors{Range: "pc", Primaries: "smpte432", Transfer: "smpte2084", Matrix: "bt709"},
			graph: `[0:V:0]format=yuv420p10le,setparams=range=pc:color_primaries=smpte432:color_trc=smpte2084:colorspace=bt709,split[distorted][reference];[distorted][reference]libvmaf=model=:feature=name=cambi\\:full_ref=true\\:cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=pq:log_fmt=json:log_path=/tmp/sptenc-vmaf-probe-1.json:n_threads=1`,
		},
	} {
		if got := vmafProbeGraphTagged(tc.pass, tc.tags, vmafProbeGraphTestReport); got != tc.graph {
			t.Errorf("%s: want graph\n%s\ngot\n%s", tc.name, tc.graph, got)
		}
	}
	// declaring nothing, the graph of TestVMAFProbeGraph
	for _, tc := range vmafProbeGraphCases {
		if got := vmafProbeGraphTagged(tc.pass, VMAFColors{}, vmafProbeGraphTestReport); got != tc.graph {
			t.Errorf("%s, declaring nothing: want graph\n%s\ngot\n%s", tc.name, tc.graph, got)
		}
	}
}
