package ffmpeg

import (
	"context"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestCheckEncodeSize: an even size is taken by every encoder, an odd width or height by libsvtav1, and by
// av1_vaapi, which was not run, alone.
func TestCheckEncodeSize(t *testing.T) {
	for encoder, takesOdd := range map[Encoder]bool{
		HEVCEncoderLibx265: false, HEVCEncoderNVEnc: false, HEVCEncoderVAAPI: false, HEVCEncoderD3D12VA: false,
		HEVCEncoderVideoToolbox: false, AV1EncoderSVTAV1: true, AV1EncoderNVEnc: false, AV1EncoderVAAPI: true,
		AV1EncoderLibaom: false,
	} {
		for _, size := range [][2]int{{320, 180}, {321, 180}, {320, 181}, {321, 181}} {
			want := takesOdd || size == [2]int{320, 180}
			if err := CheckEncodeSize(encoder, size[0], size[1]); (err == nil) != want {
				t.Errorf("%s, %dx%d: want it taken: %t, got %v", encoder, size[0], size[1], want, err)
			}
		}
	}
}

// TestEncodersOddSizes encodes 4 frames of an odd width, an odd height and both with every encoder that runs
// on the machine, and holds CheckEncodeSize to what comes out: the size of the input and its pictures, down to
// the last column and row of each plane, where it says nothing, a failure, another size or other pictures
// where it refuses. The last column and row of the clip differ from those beside them, so that a copy of a
// neighbour shows. An encoder corrected since fails the test: its refusal is to be removed. Skipped without
// ffmpeg or ffprobe, and an encoder that does not encode on the machine: one that does and fails on an even
// size fails the test (see encodeFailed).
func TestEncodersOddSizes(t *testing.T) {
	ctx := context.Background()
	hevcColorsEncoders(t, ctx, "ffv1")
	const frames = 4
	clip := func(t *testing.T, width, height int) string {
		path := filepath.Join(t.TempDir(), "input.mkv")
		// drawn in 4:4:4: testsrc2 makes an odd size even in 4:2:0
		hevcColorsFFmpeg(t, ctx, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=24,format=yuv444p,"+
			"drawbox=x=%d:y=0:w=1:h=ih:color=red:t=fill,drawbox=x=0:y=%d:w=iw:h=1:color=blue:t=fill,format=yuv420p10le",
			width, height, width-1, height-1), "-frames:v", fmt.Sprint(frames), "-c:v", "ffv1", path)
		return path
	}
	// decode returns the samples of every frame of a file, plane after plane
	decode := func(t *testing.T, path string) (codes []int) {
		output, err := exec.CommandContext(ctx, FFMPEGBinary, "-loglevel", "error", "-nostdin", "-i", path, "-map", "0:V:0",
			"-fps_mode", "passthrough", "-pix_fmt", "yuv420p10le", "-f", "rawvideo", "pipe:1").Output()
		if err != nil {
			t.Fatalf("failed to decode %s: %s", path, err)
		}
		for i := 0; i+1 < len(output); i += 2 {
			codes = append(codes, int(binary.LittleEndian.Uint16(output[i:])))
		}
		return
	}
	// kept says what an encode did not keep of its input, nothing when it kept all of it
	kept := func(t *testing.T, input, output string, width, height int) (lost string) {
		if video := probeVideo(t, ctx, output); video.Width != width || video.Height != height {
			return fmt.Sprintf("the encode is %dx%d", video.Width, video.Height)
		}
		want, got := decode(t, input), decode(t, output)
		chromaWidth, chromaHeight := (width+1)/2, (height+1)/2
		if size := frames * (width*height + 2*chromaWidth*chromaHeight); len(want) != size || len(got) != size {
			t.Fatalf("%d samples decoded from the input, %d from its encode, want %d", len(want), len(got), size)
		}
		for offset, frame := 0, 0; frame < frames; frame++ {
			for plane, size := range [][2]int{{width, height}, {chromaWidth, chromaHeight}, {chromaWidth, chromaHeight}} {
				var column, row int
				difference := func(x, y int) int {
					i := offset + y*size[0] + x
					return max(want[i], got[i]) - min(want[i], got[i])
				}
				for y := range size[1] {
					column += difference(size[0]-1, y)
				}
				for x := range size[0] {
					row += difference(x, size[1]-1)
				}
				column, row = column/size[1], row/size[0]
				t.Logf("frame %d, plane %d: mean difference of the last column %d, of the last row %d", frame, plane, column, row)
				// 3 at most seen where they are kept, 145 at least where they are lost
				if column > 40 || row > 40 {
					return fmt.Sprintf("the last column of the plane %d of the frame %d is %d codes of 1023 away on average, its last row %d", plane, frame, column, row)
				}
				offset += size[0] * size[1]
			}
		}
		return ""
	}
	for encoder, encode := range map[Encoder]func(input, output string) error{
		HEVCEncoderLibx265: func(input, output string) error {
			return HEVCLibx265EncodeQP(ctx, HEVCLibx265EncodeQPConfig{Input: input, Output: output, Preset: Libx265PresetFast, Quantization: 8, FromZero: true})
		},
		HEVCEncoderNVEnc: func(input, output string) error {
			return HEVCNVEncEncodeQP(ctx, HEVCNVEncEncodeQPConfig{Input: input, Output: output, Quantization: 8, FromZero: true})
		},
		HEVCEncoderVAAPI: func(input, output string) error {
			return HEVCVAAPIEncodeQP(ctx, HEVCVAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 8, FromZero: true})
		},
		HEVCEncoderD3D12VA: func(input, output string) error {
			return HEVCD3D12VAEncodeQP(ctx, HEVCD3D12VAEncodeQPConfig{Input: input, Output: output, NoBFrames: true, Quantization: 8, FromZero: true})
		},
		HEVCEncoderVideoToolbox: func(input, output string) error {
			return HEVCVideoToolboxEncodeQP(ctx, HEVCVideoToolboxEncodeQPConfig{Input: input, Output: output, Quantization: 8, FromZero: true})
		},
		AV1EncoderSVTAV1: func(input, output string) error {
			return AV1SVTAV1EncodeQP(ctx, AV1SVTAV1EncodeQPConfig{Input: input, Output: output, Preset: 8, Quantization: 8, FromZero: true})
		},
		AV1EncoderNVEnc: func(input, output string) error {
			return AV1NVEncEncodeQP(ctx, AV1NVEncEncodeQPConfig{Input: input, Output: output, Quantization: 20, FromZero: true})
		},
		AV1EncoderVAAPI: func(input, output string) error {
			return AV1VAAPIEncodeQP(ctx, AV1VAAPIEncodeQPConfig{Input: input, Output: output, Quantization: 20, FromZero: true})
		},
		AV1EncoderLibaom: func(input, output string) error {
			return AV1LibaomEncodeQP(ctx, AV1LibaomEncodeQPConfig{Input: input, Output: output, CPUUsed: 8, Quantization: 8, FromZero: true})
		},
	} {
		t.Run(string(encoder), func(t *testing.T) {
			hevcColorsEncoders(t, ctx, encoder)
			for _, size := range [][2]int{{320, 180}, {321, 180}, {320, 181}, {321, 181}} {
				input, output := clip(t, size[0], size[1]), filepath.Join(t.TempDir(), "encode.mkv")
				err := encode(input, output)
				if size == [2]int{320, 180} {
					if err != nil {
						encodeFailed(t, encoder, err)
					}
					if lost := kept(t, input, output, size[0], size[1]); lost != "" {
						t.Fatalf("an even size should be kept: %s", lost)
					}
					continue
				}
				lost := ""
				if err != nil {
					lost = "the encode fails"
				} else {
					lost = kept(t, input, output, size[0], size[1])
				}
				if refusal := CheckEncodeSize(encoder, size[0], size[1]); (refusal != nil) != (lost != "") {
					t.Errorf("%dx%d: CheckEncodeSize says %v, and of the encode: %q", size[0], size[1], refusal, lost)
				} else {
					t.Logf("%dx%d: %v; of the encode: %q", size[0], size[1], refusal, lost)
				}
			}
		})
	}
}
