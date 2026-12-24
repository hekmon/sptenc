package main

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"

	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// hdrModelsRun reports whether ffmpeg runs the HDR models (see ffmpeg.VMAFHDRModelError), skipping
// the test without ffmpeg: the tests below expect what each build does.
func hdrModelsRun(t *testing.T) bool {
	t.Helper()
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	_, err := ffmpeg.VMAFProbe(context.Background(), ffmpeg.VMAFProbeConfig{Model: ffmpeg.VMAFModelHDRFHD,
		Measures: ffmpeg.VMAFMeasures{Original: true}, Width: 320, Height: 192, PQ: true, Colors: ffmpeg.VMAFHDRProbeColors,
		ReportDir: t.TempDir()})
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
		if err == nil || !errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) ||
			!strings.Contains(err.Error(), "this ffmpeg's libvmaf has no HDR model (hdr_vmaf_v1.1.8_3d0h): HDR sources need an ffmpeg built from its master") {
			t.Errorf("an ffmpeg without the HDR models: want what they need, got %v", err)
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

// TestVMAFSetupPassesPQ checks the kinds of passes a run makes: a PQ run measures each score and the
// banding apart, an SDR run as before.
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
	setup.model, setup.hdr, setup.pq = ffmpeg.VMAFModelHDRFHD, true, true
	pq := []ffmpeg.VMAFMeasures{{Fidelity: true}, {Banding: true}, {Fidelity: true, Original: true}}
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
// colours unspecified.
func TestSetupVMAFHDRModelOnSDRPictures(t *testing.T) {
	classified := context.WithValue(context.Background(), hdrModelKey{}, ffmpeg.VMAFModel("hdr_vmaf_v9_3d0h"))
	for _, tc := range []struct {
		ctx   context.Context
		model ffmpeg.VMAFModel
	}{{context.Background(), ffmpeg.VMAFModelHDRFHD}, {classified, "hdr_vmaf_v9_3d0h"}} {
		_, _, err := runSetupVMAF(t, tc.ctx, tc.model, vmafPQ{})
		want := "the VMAF model " + string(tc.model) + " is an HDR model, made for pictures coded with the PQ transfer: this run scores its pictures as SDR ones"
		if err == nil || err.Error() != want {
			t.Errorf("%s: want\n%s\ngot\n%v", tc.model, want, err)
		}
	}
}

// TestSetupVMAFHDR runs setupVMAF for real with an HDR model on PQ pictures: the model fed with
// CAMBI, its fidelity said without the claim of 100 (hdr_vmaf_v1.1.8_3d0h scores the banded
// gradient 99.45963 against itself, clipped), and the passes of the run probed on pictures declaring
// the source's colours; an ffmpeg without the HDR models stops there, saying what they need.
func TestSetupVMAFHDR(t *testing.T) {
	hdr := hdrModelsRun(t)
	setup, out, err := runSetupVMAF(t, context.Background(), ffmpeg.VMAFModelHDRFHD, vmafPQ{on: true, colors: ffmpeg.VMAFHDRProbeColors})
	if !hdr {
		if err == nil || !errors.Is(err, ffmpeg.ErrVMAFModelUnavailable) ||
			!strings.Contains(err.Error(), "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: this ffmpeg's libvmaf has no HDR model") {
			t.Errorf("an ffmpeg without the HDR models: want what they need, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !setup.hdr || !setup.pq || !setup.modelCAMBI || setup.score != ffmpeg.VMAFScoreFidelity || !setup.cambi.Enabled() ||
		setup.colors != ffmpeg.VMAFHDRProbeColors {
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
		vmafPQ{on: true, colors: ffmpeg.VMAFColors{Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}})
	if want := "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: libvmaf does not take this source's primaries (smpte431)"; err == nil ||
		!strings.HasPrefix(err.Error(), want) {
		t.Errorf("want %q, got %v", want, err)
	}
}
