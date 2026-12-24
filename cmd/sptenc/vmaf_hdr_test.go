package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// hdrModelsRun reports whether the libvmaf of ffmpeg has the HDR models, skipping the test without
// ffmpeg: the tests below expect what each build does. Any failure of the probe but the models
// missing (ffmpeg.ErrVMAFModelUnavailable) fails the test: a libvmaf holding the HDR models and
// refusing pictures declaring PQ's colours is no build the tests expect.
func hdrModelsRun(t *testing.T) bool {
	t.Helper()
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	_, err := ffmpeg.VMAFProbe(context.Background(), ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelHDRFHD,
		Measures: ffmpeg.VMAFMeasures{Original: true}, Width: 320, Height: 192, Colors: ffmpeg.VMAFHDRProbeColors,
		ReportDir: t.TempDir()})
	if err != nil && !errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) {
		t.Fatalf("%s has the HDR models and can not run them on pictures declaring %+v: %s", ffmpeg.FFMPEGBinary,
			ffmpeg.VMAFHDRProbeColors, ffmpeg.VMAFHDRModelError(ffmpeg.VMAFHDRProbeColors, err))
	}
	return err == nil
}

// TestCheckLibVMAFHDR runs the preflight of libvmaf for real on a forced model: an HDR model, which
// refuses the probe's pictures declaring no colours, is probed again on PQ pictures and taken for an
// HDR one, the context returned saying so, where an ffmpeg without the HDR models says what they
// need; an SDR model forced is not classified.
func TestCheckLibVMAFHDR(t *testing.T) {
	hdr := hdrModelsRun(t)
	run := func(model ffmpeg.VMAFModel) (classified ffmpeg.VMAFModel, err error) {
		cmd := &cli.Command{
			Name:  "test",
			Flags: []cli.Flag{&cli.StringFlag{Name: vmafModelFlagName}, &cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}},
			Action: func(ctx context.Context, cmd *cli.Command) error {
				ctx, err := checkLibVMAF(ctx, cmd)
				classified, _ = ctx.Value(hdrModelKey{}).(ffmpeg.VMAFModel)
				return err
			},
		}
		err = cmd.Run(context.Background(), []string{"test", "--" + vmafModelFlagName, string(model)})
		return
	}
	classified, err := run(ffmpeg.VMAFModelHDRFHD)
	if hdr {
		if err != nil || classified != ffmpeg.VMAFModelHDRFHD {
			t.Errorf("want %s probed again and classified HDR, got %q, %v", ffmpeg.VMAFModelHDRFHD, classified, err)
		}
	} else {
		want := "the VMAF model hdr_vmaf_v1.1.8_3d0h forced by --" + vmafModelFlagName +
			": this ffmpeg's libvmaf has no HDR model: HDR sources need an ffmpeg built from its master"
		if err == nil || !errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) || !strings.HasPrefix(err.Error(), want) ||
			strings.Count(err.Error(), string(ffmpeg.VMAFModelHDRFHD)) != 1 {
			t.Errorf("an ffmpeg without the HDR models: want what they need, the model named once, got %v", err)
		}
		if classified != "" {
			t.Errorf("nothing should be classified, got %q", classified)
		}
	}
	// an SDR model forced scores the pictures declaring no colours: not probed again
	if classified, err := run(ffmpeg.VMAFModelV0FHD); err != nil || classified != "" {
		t.Errorf("an SDR model: want no classification, got %q, %v", classified, err)
	}
}

// TestVMAFModelIsHDR checks the HDR models a run knows: the ones sptenc knows, and the forced model
// the preflight classified, alone.
func TestVMAFModelIsHDR(t *testing.T) {
	ctx := context.Background()
	classified := context.WithValue(ctx, hdrModelKey{}, ffmpeg.VMAFModel("hdr_vmaf_v9_3d0h"))
	for _, tc := range []struct {
		ctx   context.Context
		model ffmpeg.VMAFModel
		hdr   bool
	}{
		{ctx, ffmpeg.VMAFModelHDRFHD, true},
		{ctx, ffmpeg.VMAFModelFHD, false},
		{ctx, "hdr_vmaf_v9_3d0h", false}, // a name tells nothing
		{classified, "hdr_vmaf_v9_3d0h", true},
		{classified, ffmpeg.VMAFModelFHD, false},
		{classified, ffmpeg.VMAFModelHDRUHD, true},
	} {
		if got := vmafModelIsHDR(tc.ctx, tc.model); got != tc.hdr {
			t.Errorf("%s: want HDR %t", tc.model, tc.hdr)
		}
	}
}

// TestVMAFSetupPassesPQ checks the kinds of passes a run makes: a run with an HDR model measures each
// score and the banding apart, whatever transfer the banding is read with, a run with an SDR model as
// before, the banding read with the PQ transfer or not.
func TestVMAFSetupPassesPQ(t *testing.T) {
	cambi, err := core.NewCAMBIChecker(1, -1)
	if err != nil {
		t.Fatal(err)
	}
	setup := vmafSetup{model: ffmpeg.VMAFModelFHD, modelCAMBI: true, score: ffmpeg.VMAFScoreFidelity, cambi: cambi, reportBanding: true}
	sdr := []ffmpeg.VMAFMeasures{{Fidelity: true}, {Banding: true}, {Fidelity: true, Banding: true}, {Fidelity: true, Original: true, Banding: true}}
	if got := setup.passes(); !slices.Equal(got, sdr) {
		t.Errorf("SDR: want %+v, got %+v", sdr, got)
	}
	setup.bandingPQ = true
	if got := setup.passes(); !slices.Equal(got, sdr) {
		t.Errorf("SDR model, the banding read with the PQ transfer: want %+v, got %+v", sdr, got)
	}
	setup.model, setup.hdr, setup.bandingPQ = ffmpeg.VMAFModelHDRFHD, true, false
	pq := []ffmpeg.VMAFMeasures{{Fidelity: true}, {Banding: true}, {Fidelity: true, Original: true}}
	if got := setup.passes(); !slices.Equal(got, pq) {
		t.Errorf("HDR model, the banding read with BT.1886's transfer: want %+v, got %+v", pq, got)
	}
	setup.bandingPQ = true
	if got := setup.passes(); !slices.Equal(got, pq) {
		t.Errorf("PQ: want %+v, got %+v", pq, got)
	}
	// the gate off: the score, then the final pass, the banding reported apart
	setup.cambi = core.CAMBIChecker{}
	if got, want := setup.passes(), []ffmpeg.VMAFMeasures{{Fidelity: true}, {Fidelity: true, Original: true}, {Banding: true}}; !slices.Equal(got, want) {
		t.Errorf("PQ, gate off: want %+v, got %+v", want, got)
	}
	setup.reportBanding = false
	if got, want := setup.passes(), []ffmpeg.VMAFMeasures{{Fidelity: true}, {Fidelity: true, Original: true}}; !slices.Equal(got, want) {
		t.Errorf("PQ, no banding: want %+v, got %+v", want, got)
	}
}

// runSetupVMAF runs setupVMAF in a command holding the VMAF flags of encode, with the context ctx.
func runSetupVMAF(t *testing.T, ctx context.Context, model ffmpeg.VMAFModel, pq vmafPQ) (setup vmafSetup, out string, err error) {
	t.Helper()
	var said strings.Builder
	cmd := &cli.Command{
		Name:  "test",
		Flags: append(VMAFFlags(), &cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}),
		Action: func(_ context.Context, cmd *cli.Command) (err error) {
			setup, err = setupVMAF(ctx, cmd, &said, model, &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192}, true, pq)
			return
		},
	}
	err = cmd.Run(context.Background(), []string{"test"})
	return setup, said.String(), err
}

// TestSetupVMAFHDRModelOnSDRPictures: an HDR model, one sptenc knows or one the preflight classified,
// is refused to a run scoring SDR pictures before any probe, the run's passes relabelling their
// colours unspecified, the banding read with the PQ transfer or not.
func TestSetupVMAFHDRModelOnSDRPictures(t *testing.T) {
	classified := context.WithValue(context.Background(), hdrModelKey{}, ffmpeg.VMAFModel("hdr_vmaf_v9_3d0h"))
	for _, tc := range []struct {
		ctx   context.Context
		model ffmpeg.VMAFModel
	}{{context.Background(), ffmpeg.VMAFModelHDRFHD}, {classified, "hdr_vmaf_v9_3d0h"}} {
		for _, pq := range []vmafPQ{{}, {bandingPQ: true}} {
			_, _, err := runSetupVMAF(t, tc.ctx, tc.model, pq)
			want := "the VMAF model " + string(tc.model) + " is an HDR model, made for pictures coded with the PQ transfer: this run scores its pictures as SDR ones"
			if err == nil || err.Error() != want {
				t.Errorf("%s, %+v: want\n%s\ngot\n%v", tc.model, pq, want, err)
			}
		}
	}
}

// TestSetupVMAFHDR runs setupVMAF for real with an HDR model on PQ pictures: the model fed with
// CAMBI, its fidelity said without the claim of 100 (hdr_vmaf_v1.1.8_3d0h scores the banded
// gradient 99.45963 against itself, clipped), the passes of the run probed on pictures declaring
// the source's colours, its range among them, and its passes relabelled with its primaries, transfer
// and matrix alone; an ffmpeg without the HDR models stops there, saying what they need, the model
// named once.
func TestSetupVMAFHDR(t *testing.T) {
	hdr := hdrModelsRun(t)
	full := ffmpeg.VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	setup, out, err := runSetupVMAF(t, context.Background(), ffmpeg.VMAFModelHDRFHD, vmafPQ{bandingPQ: true, colors: full})
	if !hdr {
		if err == nil || !errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) ||
			!strings.HasPrefix(err.Error(), "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: this ffmpeg's libvmaf has no HDR model") ||
			strings.Count(err.Error(), string(ffmpeg.VMAFModelHDRFHD)) != 1 {
			t.Errorf("an ffmpeg without the HDR models: want what they need, the model named once, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !setup.hdr || !setup.bandingPQ || !setup.modelCAMBI || setup.score != ffmpeg.VMAFScoreFidelity || !setup.cambi.Enabled() ||
		setup.tags != full || setup.relabel != (ffmpeg.VMAFRelabel{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}) {
		t.Errorf("unexpected setup %+v", setup)
	}
	if want := "The VMAF thresholds gate fidelity: the score of hdr_vmaf_v1.1.8_3d0h with its banding feature (CAMBI) set to zero (see MANUAL.md, HDR sources)\n"; !strings.Contains(out, want) {
		t.Errorf("want %q in:\n%s", want, out)
	}
	if strings.Contains(out, "100 for the source") {
		t.Errorf("an HDR model is not said to score 100 against the source:\n%s", out)
	}
	// colours libvmaf does not take, refused before any long step
	_, _, err = runSetupVMAF(t, context.Background(), ffmpeg.VMAFModelHDRFHD,
		vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}})
	if want := "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: libvmaf does not take this source's primaries (smpte431), which the HDR model converts its pictures from"; err == nil ||
		!strings.HasPrefix(err.Error(), want) {
		t.Errorf("want %q, got %v", want, err)
	}
}

// TestCheckVMAFPicturesHDRModelUnknown checks that the probes of a run with an HDR model sptenc does
// not know, classified by the preflight, check CAMBI's window at both displays of the HDR models: a
// 1721x160 source, whose pictures the window fits at 1080 lines and not at 2160, is refused before
// ffmpeg starts (one that does not exist).
func TestCheckVMAFPicturesHDRModelUnknown(t *testing.T) {
	binary := ffmpeg.FFMPEGBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = binary })
	ffmpeg.FFMPEGBinary = filepath.Join(t.TempDir(), "no-ffmpeg")
	setup := vmafSetup{model: "hdr_vmaf_v9_3d0h", hdr: true, modelCAMBI: true, score: ffmpeg.VMAFScoreFidelity,
		tags: ffmpeg.VMAFHDRProbeColors}
	var err error
	cmd := &cli.Command{
		Name:  "test",
		Flags: []cli.Flag{&cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			err = checkVMAFPictures(ctx, cmd, setup, &ffmpeg.FFProbeBinaryStream{Width: 1721, Height: 160})
			return nil
		},
	}
	if runErr := cmd.Run(context.Background(), []string{"test"}); runErr != nil {
		t.Fatal(runErr)
	}
	if !errors.Is(err, ffmpeg.ErrVMAFCAMBIWindow) || !strings.Contains(err.Error(), "for a 2160-line display") {
		t.Errorf("want the refusal at the 2160-line display, got %v", err)
	}
}
