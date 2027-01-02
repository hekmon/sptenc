package ffmpeg

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/processpriority"
	"github.com/shirou/gopsutil/v4/cpu"
)

const (
	float64Precision = 64 // standard float64 precision for formatting
)

// Standard display resolution tiers used for encoder tiling and model selection.
const (
	Width4K   = 3840
	Height4K  = 2160
	WidthFHD  = 1920
	HeightFHD = 1080
)

var (
	// ProcessPriority is asked for every long run of the ffmpeg package (the encodes of hevc.go and
	// av1.go, the master, its cut, the merge, the frame counts, the frames of the scene detection,
	// the VMAF passes, the remux, the reading of every keyframe of an output for its HDR metadata,
	// its ffprobe listing of the packets included): the idle level, the one of every long run sptenc
	// starts (the network of the scene detection and mkvpropedit's statistics run included), so that
	// the machine stays responsive. The reads of ffprobe that can go through a whole file ask for it too
	// (GetStreamsInfosConfig.WholeFile, the first packet of a stream, the lists of packets). The short
	// calls ask for nothing and run at sptenc's own level: ffprobe's other reports of the streams, the
	// version checks, the listings of the encoders and filters, the preflight probes of VMAF and of the encoders. A
	// process at that level asking for a higher one is refused without privileges: sptenc run under
	// nice 19 would see every call fail if it asked for nice 5, where asking for 19 is no rise.
	ProcessPriority = processpriority.Idle
	// NbThreadsToUse is the number of CPU threads to use when auto threading can not be used
	NbThreadsToUse = runtime.NumCPU()
)

func init() {
	// Lower NbThreadsToUse to physical cores count instead of logical if possible
	physicalCores, err := cpu.Counts(false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: Failed to recover physical CPU cores count (will default to %d): %s\n", NbThreadsToUse, err)
	} else if physicalCores > 0 {
		NbThreadsToUse = physicalCores
	}
}

// HWDecoderConfig holds hardware decoder selection settings.
type HWDecoderConfig struct {
	NVDec           bool
	NVDevice        int
	VAAPIDec        bool
	VAAPIDevice     string
	D3D12Dec        bool
	D3D12Device     int
	VideoToolboxDec bool
}

// SelectCompatibleDecoders probes the input file and returns an HWDecoderConfig
// with only the hardware decoders that are both requested and compatible.
func SelectCompatibleDecoders(ctx context.Context, inputPath string, wantNVDec, wantVAAPIDec, wantD3D12Dec, wantVideoToolboxDec bool, nvDevice int, vaDevice string, d3d12Device int) HWDecoderConfig {
	return HWDecoderConfig{
		NVDec: wantNVDec, NVDevice: nvDevice,
		VAAPIDec: wantVAAPIDec, VAAPIDevice: vaDevice,
		D3D12Dec: wantD3D12Dec, D3D12Device: d3d12Device,
		VideoToolboxDec: wantVideoToolboxDec,
	}.CompatibleWith(ctx, inputPath)
}

// CompatibleWith returns the same decoder when it can decode the video of the file, a software
// decode configuration otherwise (the devices are kept). The file is probed for its codec and its
// pictures: see decoding.
func (dec HWDecoderConfig) CompatibleWith(ctx context.Context, inputPath string) HWDecoderConfig {
	return dec.compatibleWith(ctx, inputPath, "", nil, nil)
}

// compatibleWith is CompatibleWith for the ffmpeg functions themselves: a codec the caller knows
// already is not probed when it settles the matter alone, and a failed probe is reported to
// runtimeError (if any) before falling back to software decode.
func (dec HWDecoderConfig) compatibleWith(ctx context.Context, inputPath string, codec CodecName, debug func(string), runtimeError func(error)) HWDecoderConfig {
	if !dec.Enabled() {
		return dec
	}
	video := &FFProbeBinaryStream{CodecName: codec}
	// H.264 is told by its parameter sets, read by decoding, not by the probe
	if codec == "" || codec != CodecVideoAVC && dec.forCodec(codec).Enabled() && picturesDecideDecoder(codec) {
		stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: inputPath})
		if err != nil {
			if runtimeError != nil {
				runtimeError(fmt.Errorf("failed to probe input for hardware decode auto-detection: %w, falling back to software decode", err))
			}
			return dec.software()
		}
		if video = stats.VideoTrackSkippingCovers(); video == nil {
			return dec.software()
		}
	}
	return dec.decoding(ctx, inputPath, video, debug, runtimeError)
}

// decoding returns the same decoder when ffmpeg gives with it the pictures of a video (of the file at
// inputPath, as probed) that a software decode gives, a software decode configuration otherwise. Every
// function of this package that chooses a decoder goes through it, those of the encoders included;
// FFV1VideoMaster is told its own by its caller, through CompatibleWith.
//
// # WHY THE PICTURES, NOT THE CODEC ALONE
//
// ffmpeg asks a GPU for pictures of a codec it does not always decode, and what follows depends on the
// codec (ffmpeg's master build of 2026-12, N-130592, and 9.0.2; an RTX 5090, and a UHD Graphics 770 for VA-API):
//   - H.264 without chroma (4:0:0, what libx264 writes given gray pictures) comes out wrong, its luma
//     nearly flat, without an error: ffmpeg describes such a stream as 4:2:0 and hands it to NVDEC as
//     one. The scores do not tell, the reference being decoded the same way. Only its parameter sets
//     tell it apart (see CodecHeaders.h264WithoutChroma). Seen with NVDEC. D3D12VA on the same GPU and
//     VA-API on its own gave the right pictures; VideoToolbox, told no more than they are, was not run. None
//     is given it: another driver can read it as NVDEC does.
//   - AV1 that is not 4:2:0 in 8 or 10 bits fails: ffmpeg's own decoder, the one that reaches a GPU, has
//     no software fallback ("Your platform doesn't support hardware accelerated AV1 decoding"). NVDEC
//     decodes the monochrome one too, D3D12VA does not.
//   - H.264 whose profile is not Main, High or Constrained Baseline is not decoded by VA-API. ffmpeg names no profile of
//     VA-API for 4:2:2, 4:4:4 and a lossless stream of libx264's, in 4:2:0 too. It names one for 10 bits (High 10), and
//     falls back on software where the driver has none, as on that Intel GPU. All-intra HEVC in 4:2:0 and 8 or 10 bits
//     (Main Intra, Main 10 Intra) has none either. The pictures are right, but an encoder function asking for
//     them on the GPU then fails. The pictures of the lossless H.264 are those of the others: its parameter sets tell
//     it (see CodecHeaders.h264VAAPIProfile).
//   - H.264 coded at 4096x4096 comes out wrong of VA-API, without an error, the encode black and its scores the highest,
//     the reference being decoded the same way. Past 4096 on a side, the driver refuses it, and an encoder function
//     fails. Smaller pictures were right, up to 4096x4080, but past 4096x2304 no level below 6 allows them: VA-API is
//     given none of those (see CodecHeaders.h264VAAPISize). HEVC, VP9 and AV1 were right up to 8192x8192.
//   - The film grain of AV1 is drawn by the decoder, and the specification lets it draw one that only looks the same.
//     VA-API's is another one than the software decode's, on every frame: the output would depend on the
//     decoder. NVDEC's is the same one. A stream declaring a film grain is not given to VA-API (see
//     CodecHeaders.av1FilmGrain), nor one whose headers do not tell: of the files run, only those ffmpeg writes with
//     librav1e into Matroska or MP4 (BENCHMARKS.md, The film grain of AV1). D3D12VA was not run on one.
//   - Gray HEVC and VP9 that is not 4:2:0 are decoded in software by ffmpeg itself, its pictures right.
//     But an encoder function asking for the pictures on the GPU then fails. VideoToolbox's asks for
//     them in memory, and takes gray HEVC.
//
// The parameter sets read are those of the headers. An H.264 stream that turns to 4:0:0 after its start,
// as a stream copy joining two files makes, is given to the GPU, and its gray pictures come out wrong:
// telling it would take reading the whole file. sptenc refuses such a file where its matrix changes with
// it, as after a 4:2:0 part declaring BT.709: libx264 declares none for gray pictures.
//
// Headers that hold no parameter set, those of the stream being in its packets, tell nothing: software,
// and a debug line, there being nothing for the user to do about a file that encodes right.
//
// H.264 and HEVC in 4:2:0 and 4:2:2, in 8 and 10 bits, and HEVC in 4:4:4 and in 12 bits gave the
// pictures of the software decode with NVDEC; H.264 in 4:4:4 too, which ffmpeg decodes in software after an
// error line. So did, with VA-API, H.264 in 8-bit 4:2:0 at the sizes it is given, HEVC in 4:2:0, 4:2:2 and 4:4:4
// in 8, 10 and 12 bits, VP9 and AV1 in 4:2:0 in 8 and 10 bits, AV1 without film grain.
func (dec HWDecoderConfig) decoding(ctx context.Context, inputPath string, video *FFProbeBinaryStream, debug func(string), runtimeError func(error)) HWDecoderConfig {
	if dec = dec.forCodec(video.CodecName); !dec.Enabled() {
		return dec
	}
	switch video.CodecName {
	case CodecVideoAVC:
		headers, err := ReadCodecHeaders(ctx, CodecHeadersConfig{Path: inputPath, RuntimeError: runtimeError})
		if err != nil {
			if runtimeError != nil {
				runtimeError(fmt.Errorf("failed to tell whether the H.264 pictures of the input hold chroma: %w, falling back to software decode", err))
			}
			return dec.software()
		}
		withoutChroma, err := headers.h264WithoutChroma()
		if err != nil && debug != nil {
			debug(fmt.Sprintf("The headers of %s do not tell whether its H.264 pictures hold chroma (%s): decoded in software", inputPath, err))
		}
		if err != nil || withoutChroma {
			return dec.software()
		}
		if dec.VAAPIDec {
			sizeTaken, err := headers.h264VAAPISize()
			if err != nil && debug != nil {
				debug(fmt.Sprintf("The headers of %s do not tell the size of its H.264 pictures (%s): decoded in software", inputPath, err))
			}
			if !sizeTaken || !headers.h264VAAPIProfile() {
				return dec.software()
			}
		}
	case CodecVideoHEVC:
		if IsGray(video.PixFmt) && !dec.VideoToolboxDec {
			return dec.software()
		}
		if dec.VAAPIDec && video.Profile == "Rext" {
			switch video.PixFmt {
			case "yuv420p", "yuvj420p", "yuv420p10le": // Main Intra, in full range too, and Main 10 Intra
				return dec.software()
			}
		}
	case CodecVideoVP9:
		if (dec.NVDec || dec.VAAPIDec) && !IsYUV420(video.PixFmt) {
			return dec.software()
		}
	case CodecVideoAV1:
		switch video.PixFmt {
		case "yuv420p", "yuv420p10le":
		case "gray", "gray10le":
			if !dec.NVDec {
				return dec.software()
			}
		default:
			return dec.software()
		}
		if dec.VAAPIDec {
			headers, err := ReadCodecHeaders(ctx, CodecHeadersConfig{Path: inputPath, RuntimeError: runtimeError})
			if err != nil {
				if runtimeError != nil {
					runtimeError(fmt.Errorf("failed to tell whether the AV1 pictures of the input have a film grain: %w, falling back to software decode", err))
				}
				return dec.software()
			}
			grain, err := headers.av1FilmGrain()
			if err != nil && debug != nil {
				debug(fmt.Sprintf("The headers of %s do not tell whether its AV1 pictures have a film grain (%s): decoded in software", inputPath, err))
			}
			if err != nil || grain {
				return dec.software()
			}
		}
	}
	return dec
}

// picturesDecideDecoder tells whether the codec alone does not settle the decoder: see decoding.
func picturesDecideDecoder(codec CodecName) bool {
	switch codec {
	case CodecVideoAVC, CodecVideoHEVC, CodecVideoVP9, CodecVideoAV1:
		return true
	}
	return false
}

// forCodec keeps the decoder requested when it decodes the codec.
func (dec HWDecoderConfig) forCodec(codec CodecName) HWDecoderConfig {
	dec.NVDec = dec.NVDec && IsNVDecCompatible(codec)
	dec.VAAPIDec = dec.VAAPIDec && IsVAAPIDecCompatible(codec)
	dec.D3D12Dec = dec.D3D12Dec && IsD3D12DecCompatible(codec)
	dec.VideoToolboxDec = dec.VideoToolboxDec && IsVideoToolboxDecCompatible(codec)
	return dec
}

// software returns the configuration without its decoder, the devices kept.
func (dec HWDecoderConfig) software() HWDecoderConfig {
	dec.NVDec, dec.VAAPIDec, dec.D3D12Dec, dec.VideoToolboxDec = false, false, false, false
	return dec
}

// Enabled reports whether a hardware decoder is selected (software decode otherwise).
func (dec HWDecoderConfig) Enabled() bool {
	return dec.NVDec || dec.VAAPIDec || dec.D3D12Dec || dec.VideoToolboxDec
}

// Name returns the name of the selected hardware decoder, "software" when none is.
func (dec HWDecoderConfig) Name() string {
	switch {
	case dec.NVDec:
		return "NVDEC"
	case dec.VAAPIDec:
		return "VA-API"
	case dec.D3D12Dec:
		return "D3D12VA"
	case dec.VideoToolboxDec:
		return "VideoToolbox"
	default:
		return "software"
	}
}

// DecoderForEncoder returns the hardware decoder matching a hardware encoder (the same GPU),
// none for a CPU encoder. Whether the input codec can be decoded by it is not checked here,
// see CompatibleWith.
func DecoderForEncoder(encoder Encoder, nvidiaGPUIndex int, vaapiDevice string, d3d12GPUIndex int) (dec HWDecoderConfig) {
	dec = HWDecoderConfig{NVDevice: nvidiaGPUIndex, VAAPIDevice: vaapiDevice, D3D12Device: d3d12GPUIndex}
	switch encoder {
	case HEVCEncoderNVEnc, AV1EncoderNVEnc:
		dec.NVDec = true
	case HEVCEncoderVAAPI, AV1EncoderVAAPI:
		dec.VAAPIDec = true
	case HEVCEncoderD3D12VA:
		dec.D3D12Dec = true
	case HEVCEncoderVideoToolbox:
		dec.VideoToolboxDec = true
	}
	return
}

// ResolveHWDecoder picks the hardware decoder of an encoding run, by order of precedence:
//
//  1. the one matching the encoder when it is a hardware one (the same GPU is used both ways)
//  2. the one explicitly requested, if any: a CPU encoder is chosen for its file size, not
//     because the machine has no accelerator, and every decode it does not do itself can be
//     taken away from the CPU it needs
//
// The devices always come from requested (they are the device flags). An explicit request
// contradicting the first level is an error: it can not be honored, better to say so than to
// decode with a hardware the user did not ask for.
func ResolveHWDecoder(encoder Encoder, requested HWDecoderConfig) (dec HWDecoderConfig, err error) {
	derived := DecoderForEncoder(encoder, requested.NVDevice, requested.VAAPIDevice, requested.D3D12Device)
	if !derived.Enabled() {
		return requested, nil
	}
	dec = derived
	if requested.Enabled() && requested.Name() != dec.Name() {
		err = fmt.Errorf("%s decoding was requested but the %s encoder implies %s decoding", requested.Name(), encoder, dec.Name())
	}
	return
}

// ToFFV1MasterConfig copies decoder settings into an FFV1VideoMasterConfig.
func (dec HWDecoderConfig) ToFFV1MasterConfig() FFV1VideoMasterConfig {
	return FFV1VideoMasterConfig{
		NVDec:           dec.NVDec,
		NVDevice:        dec.NVDevice,
		VAAPIDec:        dec.VAAPIDec,
		VAAPIDevice:     dec.VAAPIDevice,
		D3D12Dec:        dec.D3D12Dec,
		D3D12Device:     dec.D3D12Device,
		VideoToolboxDec: dec.VideoToolboxDec,
	}
}

func getPrintableCMDLine(program string, args []string) string {
	return shellescape.Quote(program) + " " + shellescape.QuoteCommand(args)
}

// GetEncoderQPRange returns the QP range for the given encoder
func GetEncoderQPRange(encoder Encoder) (qpMin, qpMax int, found bool) {
	switch encoder {
	case HEVCEncoderLibx265:
		return HEVCLibx265QPMin, HEVCLibx265QPMax, true
	case HEVCEncoderNVEnc:
		return HEVCNVEncQPMin, HEVCNVEncQPMax, true
	case HEVCEncoderVAAPI:
		return HEVCVAAPIQPMin, HEVCVAAPIQPMax, true
	case HEVCEncoderD3D12VA:
		return HEVCD3D12VAQPMin, HEVCD3D12VAQPMax, true
	case HEVCEncoderVideoToolbox:
		return HEVCVideoToolboxQPMin, HEVCVideoToolboxQPMax, true
	case AV1EncoderLibaom:
		return AV1LibaomQPMin, AV1LibaomQPMax, true
	case AV1EncoderSVTAV1:
		return AV1SVTAV1QPMin, AV1SVTAV1QPMax, true
	case AV1EncoderNVEnc:
		return AV1NVEncQPMin, AV1NVEncQPMax, true
	case AV1EncoderVAAPI:
		return AV1VAAPIQPMin, AV1VAAPIQPMax, true
	default:
		return
	}
}

// IsNVDecCompatible reports whether sptenc decodes the given codec with NVDEC. It performs a
// codec-level check only; it does not verify whether the specific GPU has the required silicon
// (e.g. AV1 NVDEC requires Ampere or newer, and some datacenter SKUs omit it entirely).
//
// Supported by NVDEC: H.264, HEVC, MJPEG, MPEG-1/2/4, VP8/VP9, VC-1, AV1. MJPEG and MPEG-1/2/4
// are left to the CPU (see the switch).
//
// References:
//   - https://docs.nvidia.com/video-technologies/video-codec-sdk/13.0/nvdec-video-decoder-api-prog-guide/index.html#supported-codecs
//   - https://trac.ffmpeg.org/wiki/HWAccelIntro#NVDECCUVID
func IsNVDecCompatible(codec CodecName) bool {
	switch codec {
	// MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG are left to the CPU on purpose, though NVDEC
	// supports them: their decoded frames depend on the inverse DCT of the decoder. ffmpeg's own
	// inverse DCTs (-idct simple and int) decode each of them to different frames, and NVDEC's
	// frames differed from ffmpeg's software decode on every frame of a test clip of each (PSNR
	// 60 to 66 dB). The MPEG-1, MPEG-2 and JPEG standards only bound the error of the inverse DCT
	// (IEEE 1180, see "mismatch control" in Chad Fogg's MPEG-2 FAQ; ITU-T T.81, A.3.3). Decoded by
	// NVDEC, the master would not be the one a software decode gives. The codecs below decoded to
	// the very frames of the software decode (H.264, VP8, VC-1, and HEVC, VP9 and AV1 in 8 and 10
	// bits, AV1 with film grain as well; ffmpeg 9.0.2, RTX 5090).
	case CodecVideoVC1, CodecVideoAVC, CodecVideoHEVC, CodecVideoVP8, CodecVideoVP9, CodecVideoAV1:
		return true
	default:
		return false
	}
}

// IsVAAPIDecCompatible reports whether sptenc decodes the given codec with VA-API. It performs a
// codec-level check only; actual support depends on the specific driver and hardware generation
// (e.g. AV1 VA-API decode requires Intel Xe-LP+ or AMD VCN3+).
//
// Supported by VA-API: H.264, HEVC, MPEG-2, VP9, VC-1, AV1. MPEG-2 is left to the CPU (see the
// switch).
//
// Reference: https://trac.ffmpeg.org/wiki/HWAccelIntro#VA-API
func IsVAAPIDecCompatible(codec CodecName) bool {
	switch codec {
	// MPEG-2 is left to the CPU on purpose, though VA-API supports it: its decoded frames depend on
	// the inverse DCT of the decoder, see IsNVDecCompatible. VA-API's differed from ffmpeg's on every
	// frame of a test clip (PSNR 62.7 to 66.1 dB, UHD Graphics 770).
	case CodecVideoVC1, CodecVideoAVC, CodecVideoHEVC, CodecVideoVP9, CodecVideoAV1:
		return true
	default:
		return false
	}
}

// IsD3D12DecCompatible reports whether sptenc decodes the given codec with D3D12VA. It performs a
// codec-level check only; actual support depends on the specific GPU, driver, and Windows version
// (e.g. AV1 D3D12VA decode requires recent hardware, and the driver must expose decode tier 2
// support).
//
// Supported by D3D12VA: H.264, HEVC, MPEG-2, VP9, VC-1, AV1. MPEG-2 is left to the CPU (see the
// switch).
//
// References:
//   - https://ffmpeg.org/doxygen/trunk/dir_3b1f69f89eda39a44baf4887988d54a7.html
//   - https://ffmpeg.org/ffmpeg-codecs.html
func IsD3D12DecCompatible(codec CodecName) bool {
	switch codec {
	// MPEG-2 is left to the CPU on purpose, though D3D12VA supports it: its decoded frames depend
	// on the inverse DCT of the decoder, see IsNVDecCompatible (not measured with D3D12VA).
	case CodecVideoVC1, CodecVideoAVC, CodecVideoHEVC, CodecVideoVP9, CodecVideoAV1:
		return true
	default:
		return false
	}
}

// IsVideoToolboxDecCompatible reports whether sptenc decodes the given codec with VideoToolbox.
// It performs a codec-level check only.
//
// Supported by VideoToolbox: H.264, HEVC, MPEG-1, MPEG-2, MPEG-4 Part 2, ProRes. ProRes is omitted
// as sptenc targets consumer codecs, MPEG-1/2/4 are left to the CPU (see the switch).
//
// Reference: https://trac.ffmpeg.org/wiki/HWAccelIntro#VideoToolbox
func IsVideoToolboxDecCompatible(codec CodecName) bool {
	switch codec {
	// MPEG-1, MPEG-2 and MPEG-4 Part 2 are left to the CPU on purpose, though VideoToolbox supports
	// them: their decoded frames depend on the inverse DCT of the decoder, see IsNVDecCompatible
	// (not measured with VideoToolbox).
	case CodecVideoAVC, CodecVideoHEVC:
		return true
	default:
		return false
	}
}
