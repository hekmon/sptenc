package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// ContentLightOption is the value of ffmpeg's -content_light input option declaring light (MaxCLL,
// then MaxFALL, in cd/m²): "MaxCLL,MaxFALL".
//
// # WHY THE INPUT OPTION
//
// -content_light (ffmpeg 9.0 and newer: fftools/ffmpeg_opt.c and ffmpeg_demux.c,
// add_content_light_to_stream, read in 9.0.2) adds the light level to the input stream's side data
// and has the decoder prefer it to a frame's own (side_data_prefer_packet): every frame the encoder
// is given carries it, from inputs declaring none, 0 and 0, 1000 and 0, or another pair
// (TestContentLightOption, ffmpeg 9.0.2 and its master build of 2026-12). libx265 (an SEI) and
// libsvtav1 (a metadata OBU) write it from there on every keyframe, and ffmpeg in the container of
// every encoder: one input option does for all what each one's own parameter would (x265-params
// max-cll, SVT-AV1's content-light). What the hardware encoders hold on their keyframes is written
// by sptenc (see ErrHDRStaticLeftOut), which is given the same light level.
func ContentLightOption(light LightLevel) string {
	return strconv.Itoa(light.MaxContent) + "," + strconv.Itoa(light.MaxAverage)
}

// validContentLight refuses a light level -content_light does not take: each value 0 to 65535, the
// range of the SEI and of the OBU (ffmpeg_demux.c refuses a value above UINT16_MAX).
func validContentLight(light *LightLevel) error {
	if light == nil {
		return nil
	}
	if light.MaxContent < 0 || light.MaxContent > 65535 || light.MaxAverage < 0 || light.MaxAverage > 65535 {
		return fmt.Errorf("invalid content light level %d,%d: 0 to 65535 each", light.MaxContent, light.MaxAverage)
	}
	return nil
}

// ErrNoContentLightOption tells an ffmpeg that does not take -content_light (older than 9.0).
var ErrNoContentLightOption = errors.New("this ffmpeg has no -content_light option (ffmpeg 9.0 and newer)")

// ContentLightProbe runs ffmpeg with -content_light on one synthetic frame, encoded to nothing: an
// ffmpeg that can not declare a light level is refused before a run measures one, rather than at
// its first encode. ErrNoContentLightOption when ffmpeg says it does not know the option, ffmpeg's
// error otherwise.
func ContentLightProbe(ctx context.Context) error {
	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-content_light", ContentLightOption(LightLevel{MaxContent: 1000, MaxAverage: 400}),
		"-f", "lavfi", "-i", "color=c=gray:s=64x64:d=0.04",
		"-frames:v", "1", "-f", "null", "-",
	}
	output, err := childprocess.CommandContext(ctx, FFMPEGBinary, args...).CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.Contains(string(output), "Unrecognized option 'content_light'") {
		return ErrNoContentLightOption
	}
	return fmt.Errorf("error during %s execution: %w: %s\n%s", FFMPEGBinary, err, strings.TrimSpace(string(output)),
		getPrintableCMDLine(FFMPEGBinary, args))
}
