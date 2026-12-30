package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/fatih/color"
	"github.com/urfave/cli/v3"

	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/core"
	"github.com/hekmon/sptenc/ffmpeg"
)

// hdrBuild is what the ffmpeg of the tests does with the HDR models: it runs them, or it can not and
// sptenc must say why (refusal, the start of its sentence, and cause, the error it wraps).
type hdrBuild struct {
	runs    bool
	refusal string
	cause   error
}

// hdrModels tells which build the ffmpeg of the tests is, skipping the test without ffmpeg: one
// running the HDR models, one whose libvmaf has none (9.0.2), or one whose libvmaf filter does not
// pass the frames' colours to a libvmaf having them (gyan.dev's 9.1). Any other answer fails the test.
//
// The command is the test's own, two synthetic frames declared HDR10 right before libvmaf, and none of
// sptenc's code builds it: sptenc losing the colours of its passes fails the tests on a build that runs
// the models, and is not taken for a build that does not.
func hdrModels(t *testing.T) hdrBuild {
	t.Helper()
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	output, err := exec.CommandContext(t.Context(), ffmpeg.FFMPEGBinary, "-nostdin", "-nostats", "-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24",
		"-frames:v", "2", "-filter_complex", "format=yuv420p10le,setparams=range=tv:color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,"+
			"split[distorted][reference];[distorted][reference]libvmaf=model=version=hdr_vmaf_v1.1.8_3d0h", "-f", "null", "-").CombinedOutput()
	switch {
	case err == nil && strings.Contains(string(output), "VMAF score: "):
		return hdrBuild{runs: true}
	case err != nil && strings.Contains(string(output), "could not load libvmaf model with version: hdr_vmaf_v1.1.8_3d0h"):
		return hdrBuild{refusal: "this ffmpeg's libvmaf has no HDR model", cause: ffmpeg.ErrVMAFModelUnavailable}
	case err != nil && strings.Contains(string(output), "has unspecified: range primaries trc matrix"):
		return hdrBuild{refusal: "this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf", cause: ffmpeg.ErrVMAFColorimetry}
	}
	t.Fatalf("%s neither runs an HDR model nor refuses it in a way known here (%v):\n%s", ffmpeg.FFMPEGBinary, err, output)
	return hdrBuild{}
}

// needsHDRModels skips the test where ffmpeg can not run the HDR models (see hdrModels), saying why.
func needsHDRModels(t *testing.T) {
	t.Helper()
	if build := hdrModels(t); !build.runs {
		t.Skipf("no score of an HDR model: %s", build.refusal)
	}
}

// TestCheckLibVMAFHDR runs the preflight of libvmaf for real on a forced model: an HDR model, which
// refuses the probe's pictures declaring no colours, is probed again on PQ pictures and taken for an
// HDR one, the context returned saying so, where an ffmpeg that can not run the HDR models has its
// reason and what they need said; an SDR model forced is not classified.
func TestCheckLibVMAFHDR(t *testing.T) {
	hdr := hdrModels(t)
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
	if hdr.runs {
		if err != nil || classified != ffmpeg.VMAFModelHDRFHD {
			t.Errorf("want %s probed again and classified HDR, got %q, %v", ffmpeg.VMAFModelHDRFHD, classified, err)
		}
	} else {
		because := ": " // libvmaf does not know the model
		if errors.Is(hdr.cause, ffmpeg.ErrVMAFColorimetry) {
			because = " refuses pictures declaring no colours, as an HDR model does, and " // it does, and was probed again
		}
		want := "the VMAF model hdr_vmaf_v1.1.8_3d0h forced by --" + vmafModelFlagName +
			because + hdr.refusal + ": HDR sources need an ffmpeg built from its master"
		if err == nil || !errors.Is(err, hdr.cause) || !strings.HasPrefix(err.Error(), want) ||
			strings.Count(err.Error(), string(ffmpeg.VMAFModelHDRFHD)) != 1 {
			t.Errorf("an ffmpeg that can not run the HDR models: want %q, the model named once, got %v", want, err)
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

// runSetupVMAF runs setupVMAF in a command holding the VMAF flags of encode, with the context ctx,
// as encode does (the thresholds gating the run).
func runSetupVMAF(t *testing.T, ctx context.Context, model ffmpeg.VMAFModel, pq vmafPQ) (setup vmafSetup, out string, err error) {
	t.Helper()
	return runSetupVMAFGate(t, ctx, model, pq, true)
}

// runSetupVMAFGate is runSetupVMAF, the thresholds gating the run or not (gate false: vmaf).
func runSetupVMAFGate(t *testing.T, ctx context.Context, model ffmpeg.VMAFModel, pq vmafPQ, gate bool) (setup vmafSetup, out string, err error) {
	t.Helper()
	var said strings.Builder
	cmd := &cli.Command{
		Name:  "test",
		Flags: append(VMAFFlags(), &cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}),
		Action: func(_ context.Context, cmd *cli.Command) (err error) {
			setup, err = setupVMAF(ctx, cmd, &said, model, &ffmpeg.FFProbeBinaryStream{Width: 320, Height: 192}, gate, pq)
			return
		},
	}
	err = cmd.Run(context.Background(), []string{"test"})
	return setup, said.String(), err
}

// TestSetupVMAFHDRModelOnSDRPictures: an HDR model, one sptenc knows or one the preflight classified,
// is refused to a run scoring SDR pictures before any probe, the run's passes relabelling their
// colours unspecified, the banding read with the PQ transfer or not: for encode (the gate) naming
// the SDR model that scores such a source, for vmaf saying how its pictures are scored; and an SDR
// model sptenc knows is refused to encode for PQ pictures, naming the HDR model that scores them.
func TestSetupVMAFHDRModelOnSDRPictures(t *testing.T) {
	classified := context.WithValue(context.Background(), hdrModelKey{}, ffmpeg.VMAFModel("hdr_vmaf_v9_3d0h"))
	for _, tc := range []struct {
		ctx    context.Context
		model  ffmpeg.VMAFModel
		family string
	}{
		{context.Background(), ffmpeg.VMAFModelHDRFHD, "is an HDR model, made for pictures coded with the PQ transfer"},
		{classified, "hdr_vmaf_v9_3d0h", "refuses pictures declaring no colours and scores PQ ones, as an HDR model does"},
	} {
		for _, pq := range []vmafPQ{{}, {bandingPQ: true}} {
			_, _, err := runSetupVMAF(t, tc.ctx, tc.model, pq)
			want := "the VMAF model " + string(tc.model) + " " + tc.family +
				", and the source does not declare the PQ transfer: an SDR model scores it (vmaf_v1.0.16_3d0h for its height)"
			if err == nil || err.Error() != want {
				t.Errorf("encode, %s, %+v: want\n%s\ngot\n%v", tc.model, pq, want, err)
			}
			_, _, err = runSetupVMAFGate(t, tc.ctx, tc.model, pq, false)
			want = "the VMAF model " + string(tc.model) + " is an HDR model, made for pictures coded with the PQ transfer: this run scores its pictures as SDR ones"
			if err == nil || err.Error() != want {
				t.Errorf("vmaf, %s, %+v: want\n%s\ngot\n%v", tc.model, pq, want, err)
			}
		}
	}
	pq := vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFHDRProbeColors}
	for _, model := range []ffmpeg.VMAFModel{ffmpeg.VMAFModelFHD, ffmpeg.VMAFModelV0FHD} {
		_, _, err := runSetupVMAF(t, context.Background(), model, pq)
		want := "the VMAF model " + string(model) + " is an SDR model, whose scores on HDR pictures are not meaningful, and the source declares the smpte2084 transfer (PQ): an HDR model scores it (hdr_vmaf_v1.1.8_3d0h for its height)"
		if err == nil || err.Error() != want {
			t.Errorf("encode, %s on PQ pictures: want\n%s\ngot\n%v", model, want, err)
		}
	}
}

// TestSetupVMAFHDR runs setupVMAF for real with an HDR model on PQ pictures: the model fed with
// CAMBI, its fidelity said without the claim of 100 (hdr_vmaf_v1.1.8_3d0h scores the banded
// gradient 99.45963 against itself, clipped), the passes of the run probed on pictures declaring
// the source's colours, its range among them, and its passes relabelled with its primaries, transfer
// and matrix alone; an ffmpeg that can not run the HDR models stops there, its reason and what
// they need said, the model named once.
func TestSetupVMAFHDR(t *testing.T) {
	hdr := hdrModels(t)
	full := ffmpeg.VMAFColors{Range: "pc", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}
	setup, out, err := runSetupVMAF(t, context.Background(), ffmpeg.VMAFModelHDRFHD, vmafPQ{bandingPQ: true, colors: full})
	if !hdr.runs {
		if err == nil || !errors.Is(err, hdr.cause) ||
			!strings.HasPrefix(err.Error(), "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score this source: "+hdr.refusal+": HDR sources need") ||
			strings.Count(err.Error(), string(ffmpeg.VMAFModelHDRFHD)) != 1 {
			t.Errorf("an ffmpeg that can not run the HDR models: want %q, what they need, the model named once, got %v", hdr.refusal, err)
		}
		// vmaf, which compares two files: the reference named, what the HDR models need said of files
		_, _, err = runSetupVMAFGate(t, context.Background(), ffmpeg.VMAFModelHDRFHD, vmafPQ{bandingPQ: true, colors: full}, false)
		if want := "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score the reference: " + hdr.refusal + ": HDR files need an ffmpeg"; err == nil ||
			!errors.Is(err, hdr.cause) || !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "; SDR files work with this ffmpeg") {
			t.Errorf("vmaf, an ffmpeg that can not run the HDR models: want %q, what HDR and SDR files need, got %v", want, err)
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
	// vmaf, which compares two files: the colours probed are the reference's, and it is named
	_, _, err = runSetupVMAFGate(t, context.Background(), ffmpeg.VMAFModelHDRFHD,
		vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFColors{Primaries: "smpte431", Transfer: "smpte2084", Matrix: "bt2020nc"}}, false)
	if want := "the VMAF model hdr_vmaf_v1.1.8_3d0h can not score the reference: libvmaf does not take the primaries (smpte431) the reference declares, which the HDR model converts its pictures from"; err == nil ||
		!strings.HasPrefix(err.Error(), want) {
		t.Errorf("vmaf: want %q, got %v", want, err)
	}
}

// TestCheckVMAFPicturesHDRModelUnknown checks that the probes of a run with an HDR model sptenc does
// not know, classified by the preflight, check its pictures at the displays of the HDR models: a
// 1721x160 source, which libvmaf refuses to scale to either display (a long side over four display
// heights), is refused before ffmpeg starts (one that does not exist), with libvmaf's reason and not
// CAMBI's window, which fits those pictures at 1080 lines and not at 2160.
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
	if want := "libvmaf can not score 1721x160 pictures with the VMAF model hdr_vmaf_v9_3d0h: " + ffmpeg.ErrVMAFDisplayLimit.Error(); !errors.Is(err, ffmpeg.ErrVMAFDisplayLimit) ||
		errors.Is(err, ffmpeg.ErrVMAFCAMBIWindow) || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "over its limit of 4320") {
		t.Errorf("want %q and libvmaf's limit at the 1080-line display, got %v", want, err)
	}
}

// fakeFFmpegAliasesEnv makes the test binary, started under the name of ffmpeg or of ffprobe
// (aliasFFmpeg), that program running the real one: ffmpeg with VMAF models renamed
// (runFFmpegWithAliases), which gives a model libvmaf knows a name sptenc does not, for the preflight
// to classify by what libvmaf does with it; ffprobe as it is, beside the fake ffmpeg, for a sptenc
// given their directory to find its programs in (see ffmpeg.FFMPEGBinary). Its value is
// one entry per line: the file every run appends its arguments to ("calls=<path>"), the real program
// of each name ("program:<name>=<path>"), then each alias and the model it stands for
// ("alias:<alias>=<model>"). The name a program is started under keeps the variable from turning
// the test binary run as sptenc, which inherits it, into one of them.
const fakeFFmpegAliasesEnv = "SPTENC_TEST_FAKE_FFMPEG_ALIASES"

// aliasedProgram returns the real program the test binary stands for under fakeFFmpegAliasesEnv,
// read from spec by the name it was started under, its extension aside: empty under another name.
func aliasedProgram(spec string) (name, real string) {
	name = strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	for line := range strings.SplitSeq(spec, "\n") {
		if program, path, ok := strings.Cut(strings.TrimPrefix(line, "program:"), "="); ok && strings.HasPrefix(line, "program:") && program == name {
			return name, path
		}
	}
	return "", ""
}

// runFFmpegWithAliases runs the fake program of fakeFFmpegAliasesEnv standing for real: it records
// its arguments, runs real with every "version=<alias>" of them written "version=<model>", its
// standard streams the fake's, and exits with its status. It does not return.
func runFFmpegWithAliases(spec, real string) {
	args := slices.Clone(os.Args[1:])
	var calls string
	for line := range strings.SplitSeq(spec, "\n") {
		switch {
		case strings.HasPrefix(line, "calls="):
			calls = strings.TrimPrefix(line, "calls=")
		case strings.HasPrefix(line, "alias:"):
			name, model, _ := strings.Cut(strings.TrimPrefix(line, "alias:"), "=")
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], "version="+name, "version="+model)
			}
		}
	}
	if log, err := os.OpenFile(calls, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(log, filepath.Base(os.Args[0]), strings.Join(os.Args[1:], " "))
		log.Close()
	}
	// childprocess: the real program ends with the fake when a cancel kills it
	cmd := childprocess.Command(real, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// aliasFFmpeg sets up the fake programs of fakeFFmpegAliasesEnv for the test, the aliases given
// ("alias=model"): copies of the test binary under the names of ffmpeg and of ffprobe in a
// directory of its own, the variable set for the test. It returns the path of the fake ffmpeg, that
// directory, which a sptenc started by the test is given as its working directory and first in its
// PATH, and the file the fakes record their runs in; it skips the test without ffmpeg or ffprobe.
// Copies, not links: Windows does not delete a link to a running executable, which the test binary
// is when the test ends, and a link can not cross volumes.
func aliasFFmpeg(t *testing.T, aliases ...string) (fake, dir, calls string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	calls = filepath.Join(t.TempDir(), "calls")
	spec := []string{"calls=" + calls}
	for _, program := range []string{ffmpeg.FFMPEGBinary, ffmpeg.FFProbeBinary} {
		real, err := exec.LookPath(program)
		if err != nil {
			t.Skipf("%s not found: %s", program, err)
		}
		if real, err = filepath.Abs(real); err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(program), ".exe")
		path := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if err := os.WriteFile(path, binary, 0o755); err != nil {
			t.Fatalf("failed to copy the test binary as %s: %s", path, err)
		}
		if program == ffmpeg.FFMPEGBinary {
			fake = path
		}
		spec = append(spec, "program:"+name+"="+real)
	}
	for _, alias := range aliases {
		spec = append(spec, "alias:"+alias)
	}
	t.Setenv(fakeFFmpegAliasesEnv, strings.Join(spec, "\n"))
	return
}

// TestSetupVMAFRefusesTheOtherFamily runs the preflight of libvmaf (checkLibVMAF) then setupVMAF for
// real on forced models sptenc does not know, libvmaf models under other names (see
// fakeFFmpegAliasesEnv): one standing for vmaf_v1.0.16_3d0h, which scores pictures declaring no
// colours, is classified an SDR model and refused to encode for a PQ source, and one standing for
// hdr_vmaf_v1.1.8_3d0h (an ffmpeg running the HDR models only), classified an HDR model and refused
// for an SDR source, each before setupVMAF starts ffmpeg; each taken for a source of its family.
// Neither name starts as the HDR models' names do: only libvmaf's answer tells them apart.
func TestSetupVMAFRefusesTheOtherFamily(t *testing.T) {
	hdr := hdrModels(t)
	const sdrAlias, hdrAlias = "vmaf_sptenc_test_sdr", "sptenc_test_hdr"
	fake, _, calls := aliasFFmpeg(t, sdrAlias+"="+string(ffmpeg.VMAFModelFHD), hdrAlias+"="+string(ffmpeg.VMAFModelHDRFHD))
	binary := ffmpeg.FFMPEGBinary
	t.Cleanup(func() { ffmpeg.FFMPEGBinary = binary })
	ffmpeg.FFMPEGBinary = fake
	countCalls := func() int {
		data, err := os.ReadFile(calls)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
	preflight := func(model string) context.Context {
		t.Helper()
		var classified context.Context
		cmd := &cli.Command{
			Name:  "test",
			Flags: []cli.Flag{&cli.StringFlag{Name: vmafModelFlagName}, &cli.StringFlag{Name: tmpDirFlagName, Value: t.TempDir()}},
			Action: func(ctx context.Context, cmd *cli.Command) (err error) {
				classified, err = checkLibVMAF(ctx, cmd)
				return
			},
		}
		if err := cmd.Run(context.Background(), []string{"test", "--" + vmafModelFlagName, model}); err != nil {
			t.Fatalf("the preflight of %s: %s", model, err)
		}
		return classified
	}
	pqColors := vmafPQ{bandingPQ: true, colors: ffmpeg.VMAFHDRProbeColors}
	for _, tc := range []struct {
		alias   string
		run     bool
		hdr     bool   // classified an HDR model
		refused vmafPQ // the pictures it is refused for
		taken   vmafPQ // the pictures it is taken for
		refusal string
	}{
		{sdrAlias, true, false, pqColors, vmafPQ{},
			"the VMAF model vmaf_sptenc_test_sdr scores pictures declaring no colours, as an SDR model does, whose scores on HDR pictures are not meaningful, and the source declares the smpte2084 transfer (PQ): an HDR model scores it (hdr_vmaf_v1.1.8_3d0h for its height)"},
		{hdrAlias, hdr.runs, true, vmafPQ{}, pqColors,
			"the VMAF model sptenc_test_hdr refuses pictures declaring no colours and scores PQ ones, as an HDR model does, and the source does not declare the PQ transfer: an SDR model scores it (vmaf_v1.0.16_3d0h for its height)"},
	} {
		if !tc.run {
			t.Logf("%s: not run: %s", tc.alias, hdr.refusal)
			continue
		}
		ctx := preflight(tc.alias)
		if got := vmafModelIsHDR(ctx, ffmpeg.VMAFModel(tc.alias)); got != tc.hdr {
			t.Errorf("%s: want classified HDR %t, got %t", tc.alias, tc.hdr, got)
		}
		before := countCalls()
		if before == 0 {
			t.Fatalf("%s: the preflight did not start the fake ffmpeg", tc.alias)
		}
		if _, _, err := runSetupVMAF(t, ctx, ffmpeg.VMAFModel(tc.alias), tc.refused); err == nil || err.Error() != tc.refusal {
			t.Errorf("%s: want the refusal\n%s\ngot\n%v", tc.alias, tc.refusal, err)
		}
		if after := countCalls(); after != before {
			t.Errorf("%s: want the refusal before ffmpeg is started, it was started %d times", tc.alias, after-before)
		}
		if setup, _, err := runSetupVMAF(t, ctx, ffmpeg.VMAFModel(tc.alias), tc.taken); err != nil || setup.hdr != tc.hdr {
			t.Errorf("%s: want it taken for pictures of its family, got %+v, %v", tc.alias, setup, err)
		}
	}
}

// TestCheckListsTheHDRModels runs check for real three times: on the programs of the PATH, then
// given the fakes of ffmpeg and ffprobe (fakeFFmpegAliasesEnv) first in its PATH, their directory as
// its working directory too. With the HDR models' names standing for a model no
// libvmaf knows, both are listed not available, with what they need said once under the table;
// with their names standing for vmaf_v1.0.16_3d0h, which scores the probe's pictures, both are
// listed available with the version of libvmaf. The legend under the encoders says that no HDR10
// source can be encoded in the first case alone. Each time the status, its line and the exit
// status, are those of the run on the programs of the PATH: the SDR models' and the rest's. The test
// skips where check lists no VMAF model, ffmpeg having no libvmaf.
func TestCheckListsTheHDRModels(t *testing.T) {
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	type run struct {
		output string
		status string
		failed bool
	}
	check := func(dir string) (r run) {
		t.Helper()
		var env []string
		if dir != "" {
			env = append(env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
		cmd := sptencCommand(t.Context(), env, "check")
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		r.output, r.failed = string(output), err != nil
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("check did not run: %s\n%s", err, output)
		}
		for line := range strings.SplitSeq(r.output, "\n") {
			if strings.Contains(line, "Status:") {
				r.status = strings.TrimSpace(line)
			}
		}
		if r.status == "" {
			t.Fatalf("check printed no status:\n%s", output)
		}
		return
	}
	// the row of a model, its label then what is said of it
	row := func(output string, model ffmpeg.VMAFModel) string {
		for line := range strings.SplitSeq(output, "\n") {
			if label, value, found := strings.Cut(line, "│"); found && strings.TrimSpace(label) == model.String() {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	plain := check("")
	if row(plain.output, ffmpeg.VMAFModelFHD) == "" {
		t.Skipf("check lists no VMAF model, %s having no libvmaf:\n%s", ffmpeg.FFMPEGBinary, plain.output)
	}
	const missing = "sptenc_test_no_such_model"
	for _, tc := range []struct {
		name      string
		stands    string
		available bool
	}{
		{name: "not available", stands: missing},
		{name: "available", stands: string(ffmpeg.VMAFModelFHD), available: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var aliases []string
			for _, model := range ffmpeg.VMAFHDRModels {
				aliases = append(aliases, string(model)+"="+tc.stands)
			}
			_, dir, _ := aliasFFmpeg(t, aliases...)
			got := check(dir)
			if got.status != plain.status || got.failed != plain.failed {
				t.Errorf("want the status of check on the programs of the PATH, %q (failed: %t), got %q (failed: %t):\n%s",
					plain.status, plain.failed, got.status, got.failed, got.output)
			}
			for _, model := range ffmpeg.VMAFHDRModels {
				value := row(got.output, model)
				switch {
				case tc.available && !strings.HasPrefix(value, "✅ (libvmaf "):
					t.Errorf("want %s listed available with the version of libvmaf, got %q:\n%s", model, value, got.output)
				case !tc.available && value != "❌ (see below)":
					t.Errorf("want %s listed not available, its reason under the table, got %q:\n%s", model, value, got.output)
				}
			}
			reason := ffmpeg.VMAFHDRModelError(ffmpeg.VMAFHDRProbeColors, ffmpeg.ErrVMAFModelUnavailable).Error()
			var said int
			for line := range strings.SplitSeq(got.output, "\n") {
				if strings.Contains(line, reason) {
					said++
					if want := "  " + string(ffmpeg.VMAFHDRModels[0]) + " and " + string(ffmpeg.VMAFHDRModels[1]) + " not available: " + reason; line != want {
						t.Errorf("want the line %q, got %q", want, line)
					}
				}
			}
			if want := map[bool]int{true: 0, false: 1}[tc.available]; said != want {
				t.Errorf("want what the HDR models need said %d time(s), said %d:\n%s", want, said, got.output)
			}
			// the legend of the encoders' tables, whole, right before the status
			if want := hdrEncodersLegend(tc.available) + "\n  Status:"; !strings.Contains(got.output, want) {
				t.Errorf("want the legend %q, got:\n%s", want, got.output)
			}
			if said := strings.Contains(got.output, "No HDR10 source can be encoded with this ffmpeg"); said == tc.available {
				t.Errorf("want it said that no HDR10 source can be encoded without the HDR models alone, said: %t:\n%s", said, got.output)
			}
		})
	}
}

// TestCheckMarksTheHDREncoders renders the encoders' tables of check, every encoder in the ffmpeg then none,
// with colours and without: each name is followed by the mark if it is one of hdrStaticEncoders and only
// then, the mark outside the strike of a name this ffmpeg does not have, and the lines of a table are of one
// width. With another list the marks are the other list's.
func TestCheckMarksTheHDREncoders(t *testing.T) {
	list, noColor := hdrStaticEncoders, color.NoColor
	t.Cleanup(func() { hdrStaticEncoders, color.NoColor = list, noColor })
	var every ffmpeg.EncodersInfo
	for _, name := range allEncoders {
		every.Encoders = append(every.Encoders, ffmpeg.EncoderProfile{Name: name})
	}
	var others []ffmpeg.Encoder // the encoders outside the list
	for _, name := range allEncoders {
		if !slices.Contains(list, ffmpeg.Encoder(name)) {
			others = append(others, ffmpeg.Encoder(name))
		}
	}
	escapes := regexp.MustCompile("\x1b\\[[0-9;]*m")
	for _, encoders := range [][]ffmpeg.Encoder{list, others} {
		hdrStaticEncoders = encoders
		for _, available := range []bool{true, false} {
			for _, color.NoColor = range []bool{true, false} {
				info := ffmpeg.EncodersInfo{}
				if available {
					info = every
				}
				tables := []string{renderHEVCEncodersAvailability(info), renderAV1EncodersAvailability(info)}
				for _, table := range tables {
					var width int
					for line := range strings.Lines(escapes.ReplaceAllString(table, "")) {
						if got := utf8.RuneCountInString(line); width == 0 {
							width = got
						} else if got != width {
							t.Errorf("want lines of one width, got %d and %d:\n%s", width, got, table)
						}
					}
				}
				said := strings.Join(tables, "")
				for _, name := range allEncoders {
					want := name
					if !available && !color.NoColor {
						want = "\x1b[9m" + name + "\x1b[29m"
					}
					cells := strings.Count(said, want)
					marked := strings.Count(said, want+hdrEncoderMark)
					if cells == 0 || cells != strings.Count(said, name) {
						t.Errorf("available: %t, without colours: %t: want every cell of %s as %q, got:\n%s", available, color.NoColor, name, want, said)
					}
					if slices.Contains(encoders, ffmpeg.Encoder(name)) && marked != cells {
						t.Errorf("available: %t, list %v: want %s marked in its %d cells, it is in %d:\n%s", available, encoders, name, cells, marked, said)
					}
					if !slices.Contains(encoders, ffmpeg.Encoder(name)) && marked != 0 {
						t.Errorf("available: %t, list %v: want %s not marked, it is in %d cells:\n%s", available, encoders, name, marked, said)
					}
				}
			}
		}
	}
}
