package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// Encoder is an FFmpeg encoder identifier (e.g. "libx265").
type Encoder string

/*
 * NVENC shared resources
 * Used by both HEVC and AV1 hardware encoders.
 */

// NVEncEncodingPreset represents the encoding preset for NVIDIA NVENC encoders.
// The p1-p7 presets trade encoding speed for compression efficiency.
type NVEncEncodingPreset string

const (
	// NVEncPresetP1 is the fastest preset with the lowest compression efficiency.
	NVEncPresetP1 NVEncEncodingPreset = "p1"
	// NVEncPresetP2 offers very fast encoding at the cost of file size.
	NVEncPresetP2 NVEncEncodingPreset = "p2"
	// NVEncPresetP3 provides fast encoding with moderate compression.
	NVEncPresetP3 NVEncEncodingPreset = "p3"
	// NVEncPresetP4 is the default preset balancing speed and compression.
	NVEncPresetP4 NVEncEncodingPreset = "p4"
	// NVEncPresetP5 is slower than the default with slightly better compression.
	NVEncPresetP5 NVEncEncodingPreset = "p5"
	// NVEncPresetP6 provides significantly better compression than p5.
	NVEncPresetP6 NVEncEncodingPreset = "p6"
	// NVEncPresetP7 is the slowest preset with the best compression efficiency.
	NVEncPresetP7 NVEncEncodingPreset = "p7"

	// CUDADefaultDevice is the default CUDA device index.
	CUDADefaultDevice = 0

	nvEncSpatialAQ  = 0           // spatial adaptive quantization off (see HEVCNVEncEncodeQP)
	nvEncTemporalAQ = 0           // temporal adaptive quantization off (see HEVCNVEncEncodeQP)
	nvEncLookahead  = 32          // driver's lookahead depth, for every input but a PQ one (see HEVCNVEncEncodeQP)
	nvEncPQTransfer = "smpte2084" // the transfer of a PQ input, as ffprobe names it, which goes without a lookahead
)

/*
 * GPU/CPU encoders relationship
 */

// IsGPU reports whether the encoder is a hardware (GPU) encoder.
func IsGPU(encoder Encoder) bool {
	switch encoder {
	case HEVCEncoderNVEnc, HEVCEncoderVAAPI, HEVCEncoderD3D12VA, HEVCEncoderVideoToolbox,
		AV1EncoderNVEnc, AV1EncoderVAAPI:
		return true
	default:
		return false
	}
}

// GetCPURelative returns the CPU encoder of the codec of the given encoder, and whether that is the
// given encoder itself: for a GPU encoder (e.g. hevc_nvenc, av1_nvenc), the CPU one (libx265 for
// HEVC, libsvtav1 for AV1) and false; for a CPU encoder, itself and true; for an unsupported one,
// "" and false.
func GetCPURelative(encoder Encoder) (cpuRelative Encoder, alreadyCPU bool) {
	switch encoder {
	// HEVC
	case HEVCEncoderLibx265:
		return HEVCEncoderLibx265, true
	case HEVCEncoderNVEnc, HEVCEncoderVAAPI,
		HEVCEncoderD3D12VA, HEVCEncoderVideoToolbox:
		return HEVCEncoderLibx265, false
	// AV1
	case AV1EncoderSVTAV1:
		return AV1EncoderSVTAV1, true
	case AV1EncoderNVEnc, AV1EncoderVAAPI:
		return AV1EncoderSVTAV1, false
	// unsupported
	default:
		return "", false
	}
}

/*
 * Picture sizes
 */

// CheckEncodeSize tells whether the encodes of encoder hold pictures of width x height as they are: nil when
// they do, an error saying why when they do not. Every encode is 4:2:0, whatever its source.
//
// # WHY
//
// Of the encoders given an odd width or height, only libsvtav1 was seen to give back the pictures it was
// given (BENCHMARKS.md, Odd picture sizes):
//
//   - HEVC codes blocks and crops them by whole chroma samples: in 4:2:0, no stream of any encoder has an
//     odd size. libx265 refuses one, hevc_nvenc adds a column or a row.
//   - av1_nvenc adds one too, though AV1 has odd sizes: its driver writes the even size as the one of the
//     frames, and the size asked for as a hint decoders leave aside.
//   - libaom-av1 keeps the size, and loses the last column or row of chroma.
//
// A rule and not left to EncodeTrial, which sees the size of an encode: it would not tell of libaom-av1, and for
// HEVC no encoder can change the answer.
//
// The size to give is the one the pictures are decoded to (FFProbeBinaryStream.DecodedSize): the crop of a container
// makes an odd size even, and an even one odd.
//
// # LIMITS
//
//   - av1_vaapi was not run: its odd sizes are let through. If it adds a line too, EncodeTrial refuses it.
//   - The rule on the two AV1 encoders is what was measured, and nothing reads their version: once one of
//     them is corrected, it still refuses. TestEncodersOddSizes fails then.
//   - The largest and the smallest pictures of an encoder are not looked at: EncodeTrial tells.
func CheckEncodeSize(encoder Encoder, width, height int) error {
	if width%2 == 0 && height%2 == 0 {
		return nil
	}
	var reason string
	switch encoder {
	case HEVCEncoderLibx265, HEVCEncoderNVEnc, HEVCEncoderVAAPI, HEVCEncoderD3D12VA, HEVCEncoderVideoToolbox:
		reason = "HEVC has no odd size in 4:2:0"
	case AV1EncoderNVEnc:
		reason = fmt.Sprintf("it would make them %dx%d", width+width%2, height+height%2)
	case AV1EncoderLibaom:
		reason = "it would lose the last column or row of their chroma"
	default:
		return nil
	}
	return fmt.Errorf("%s can not encode %dx%d pictures as they are: %s", encoder, width, height, reason)
}

/*
 * encoders infos from ffmpeg
 */

// GetEncoders runs ffmpeg -encoders and parses its output.
func GetEncoders(ctx context.Context) (info EncodersInfo, err error) {
	args := []string{"-encoders"}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, err, stderr.String(), getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	if err = info.Parse(stdout.Bytes()); err != nil {
		err = fmt.Errorf("error parsing %s output: %w", FFMPEGBinary, err)
		return
	}
	return
}

// EncodersInfo holds the parsed output of ffmpeg -encoders.
type EncodersInfo struct {
	VersionInfo
	Encoders []EncoderProfile
}

// Has reports whether an encoder with the given name is available.
func (ei *EncodersInfo) Has(name string) bool {
	for _, e := range ei.Encoders {
		if e.Name == name {
			return true
		}
	}
	return false
}

// EncoderProfile represents a single encoder entry from ffmpeg -encoders.
type EncoderProfile struct {
	Flags       string // e.g. "V....D" or "A....D"
	Name        string
	Description string
	Codec       string // Populated if the description ends with "(codec xxx)"
}

var (
	encodersHeaderRe = regexp.MustCompile(`^\s*Encoders:\s*$`)
	encodersSepRe    = regexp.MustCompile(`^\s*[-=]{3,}\s*$`)
	encoderLineRe    = regexp.MustCompile(`^\s+([A-Z.]{6})\s+(\S+)\s+(.+)$`)
	codecAliasRe     = regexp.MustCompile(`\(codec\s+(\S+)\)$`)
)

// Parse populates EncodersInfo from the raw ffmpeg -encoders output.
func (ei *EncodersInfo) Parse(data []byte) error {
	// First, try to parse the version header.
	if err := ei.VersionInfo.Parse(data); err != nil {
		ei.VersionInfo = VersionInfo{}
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	inList := false
	for scanner.Scan() {
		line := scanner.Text()

		// Look for the "Encoders:" header.
		if encodersHeaderRe.MatchString(line) {
			inList = false
			continue
		}

		// Skip legend lines (contain " = ") and separator lines.
		if strings.Contains(line, " = ") || encodersSepRe.MatchString(line) {
			inList = true
			continue
		}

		if !inList || strings.TrimSpace(line) == "" {
			continue
		}

		if m := encoderLineRe.FindStringSubmatch(line); m != nil {
			enc := EncoderProfile{
				Flags:       m[1],
				Name:        m[2],
				Description: strings.TrimSpace(m[3]),
			}
			// Extract codec alias if present.
			if ca := codecAliasRe.FindStringSubmatch(enc.Description); ca != nil {
				enc.Codec = ca[1]
			}
			ei.Encoders = append(ei.Encoders, enc)
		}
	}
	return scanner.Err()
}
