package ffmpeg

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hekmon/sptenc/childprocess"
)

const (
	// d3d12vaDeviceMarker is what ffmpeg says, from the info level, of the GPU an index gave it: "Using device
	// 10de:2b85 (NVIDIA GeForce RTX 5090)." (8.0.1, 9.0.1 and 9.1).
	d3d12vaDeviceMarker = "Using device "

	// d3d12vaDeviceTimeout is how long each command of CheckD3D12VADevice has: one takes 0.4 s at most on
	// an RTX 5090, and a busy machine makes it far longer (see HEVCD3D12VAProbeTimeout). Past it nothing is
	// known, and nothing is refused.
	d3d12vaDeviceTimeout = 30 * time.Second
)

// CheckD3D12VADevice returns an error when Windows has no GPU of the Direct3D 12 adapter index given, with
// the GPUs ffmpeg can open. D3D12VADefaultDevice always passes, without starting ffmpeg. A context done is returned
// as its error.
//
// # WHY
//
// ffmpeg does not fail on such an index: it opens Windows' default GPU instead, without a word, to decode
// as to encode (d3d12va_device_create in libavutil/hwcontext_d3d12va.c, run on 8.0.1, 9.0.1 and 9.1).
// CUDA and VA-API fail on theirs, and need no check.
//
// # HOW
//
// ffmpeg says which GPU it uses when an index gave it one, and says nothing when it fell back. A run
// that works without that line is an index that does not exist, provided that the first GPU has the line:
// an ffmpeg that says it otherwise, or not at all, must refuse nobody.
//
// Windows lists a software adapter among its GPUs ("Microsoft Basic Render Driver"), which ffmpeg names, then fails to
// open: such an adapter neither encodes nor decodes, and is not among those given.
//
// # LIMIT
//
// The index of an adapter that exists passes, even one ffmpeg can not open: the encode or the decoding fails
// there, with ffmpeg's words.
func CheckD3D12VADevice(ctx context.Context, device int, debug func(msg string)) error {
	if device == D3D12VADefaultDevice {
		return nil
	}
	if _, _, fellBack := d3d12vaDevice(ctx, device, debug); !fellBack {
		return ctx.Err()
	}
	var (
		named   bool
		devices []string
	)
	for i := 0; i != device; i++ {
		name, opened, _ := d3d12vaDevice(ctx, i, debug)
		if name == "" {
			break
		}
		if named = true; opened {
			devices = append(devices, fmt.Sprintf("%d (%s)", i, name))
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !named {
		return nil
	}
	advice := "ffmpeg can open none of those it has"
	if len(devices) > 0 {
		advice = "give one of " + strings.Join(devices, ", ")
	}
	return fmt.Errorf("Windows has no GPU of index %d, and ffmpeg would use another one: %s", device, advice)
}

// d3d12vaDevice opens a Direct3D 12 adapter with ffmpeg and returns the name ffmpeg says it has, empty if it
// says none, whether it opened it, and whether it opened another one instead: it worked without saying any.
func d3d12vaDevice(ctx context.Context, device int, debug func(msg string)) (name string, opened, fellBack bool) {
	ctx, cancel := context.WithTimeout(ctx, d3d12vaDeviceTimeout)
	defer cancel()
	args := []string{
		"-hide_banner", "-loglevel", "info", "-nostats", "-nostdin",
		"-init_hw_device", fmt.Sprintf("d3d12va=d12:%d", device),
		"-f", "lavfi", "-i", "color=black:size=16x16:rate=1",
		"-frames:v", "1",
		"-map", "0:V:0",
		"-f", "null", "-",
	}
	if debug != nil {
		debug(fmt.Sprintf("Look for the GPU of index %d with: %s", device, getPrintableCMDLine(FFMPEGBinary, args)))
	}
	output, err := childprocess.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput()
	_, line, found := strings.Cut(string(output), d3d12vaDeviceMarker)
	if !found {
		return "", false, err == nil
	}
	line, _, _ = strings.Cut(line, "\n")
	line = strings.TrimSuffix(strings.TrimSpace(line), ".")
	if _, words, found := strings.Cut(line, " ("); found { // after the vendor and the device numbers
		line = strings.TrimSuffix(words, ")")
	}
	return line, err == nil, false
}
