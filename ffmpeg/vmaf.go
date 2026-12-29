package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
	"github.com/olekukonko/tablewriter"
	"github.com/olekukonko/tablewriter/renderer"
	"github.com/olekukonko/tablewriter/tw"
)

/*
 * Models
 */

// VMAFModel names a VMAF model built into libvmaf. sptenc selects between two VMAF v1 models
// (libvmaf 3.2.0 or newer, see VMAFModels) and scores with any other one libvmaf knows when the
// user forces it: whether libvmaf knows a name is for VMAFProbe to tell, so a model released
// after sptenc can be used without waiting for an update. The v1 models fuse ADM (with an
// additive impairment term for blockiness), motion, CAMBI (banding) and a chroma feature; the
// enhancement gain is clamped in all of them (what used to be the NEG variants of v0), and VIF
// is gone. See resource/doc/models_v1.md in the libvmaf repository.
type VMAFModel string

const (
	// VMAFModelFHD predicts the viewing condition of a 1080p display watched from 3 picture
	// heights: the v1 successor of vmaf_v0.6.1.
	VMAFModelFHD VMAFModel = "vmaf_v1.0.16_3d0h"
	// VMAFModelUHD predicts the viewing condition of a 2160p display watched from 1.5 picture
	// heights, the distance at which 4K is worth it: the v1 successor of vmaf_4k_v0.6.1.
	VMAFModelUHD VMAFModel = "vmaf_v1.0.16_1d5h_2160"
	// The other v1 models libvmaf builds in (all of them since 3.2.0), never selected: named
	// for the messages of a run that forces one (see VMAFForcedModels).
	VMAFModelPhone     VMAFModel = "vmaf_v1.0.16_5d0h"
	VMAFModelUHDFar    VMAFModel = "vmaf_v1.0.16_3d0h_2160"
	VMAFModelFHDHFR    VMAFModel = "vmaf_v1.0.16_hfr_3d0h"
	VMAFModelUHDHFR    VMAFModel = "vmaf_v1.0.16_hfr_1d5h_2160"
	VMAFModelPhoneHFR  VMAFModel = "vmaf_v1.0.16_hfr_5d0h"
	VMAFModelUHDFarHFR VMAFModel = "vmaf_v1.0.16_hfr_3d0h_2160"
	// The v0 models sptenc v0.1.0 selected, never selected anymore: named for the messages of
	// a run that forces one (see VMAFV0Models).
	VMAFModelV0FHD    VMAFModel = "vmaf_v0.6.1"
	VMAFModelV0FHDNEG VMAFModel = "vmaf_v0.6.1neg"
	VMAFModelV0UHD    VMAFModel = "vmaf_4k_v0.6.1"
	VMAFModelV0UHDNEG VMAFModel = "vmaf_4k_v0.6.1neg"
	// VMAFModelHDRFHD predicts the viewing condition of VMAFModelFHD for HDR pictures coded
	// with the PQ transfer: the HDR model sptenc selects below 2160 lines (see VMAFHDRModels).
	VMAFModelHDRFHD VMAFModel = "hdr_vmaf_v1.1.8_3d0h"
	// VMAFModelHDRUHD predicts the viewing condition of VMAFModelUHD for HDR pictures coded
	// with the PQ transfer: the HDR model sptenc selects from 2160 lines.
	VMAFModelHDRUHD VMAFModel = "hdr_vmaf_v1.1.8_1d5h_2160"
	// The other HDR models of libvmaf, never selected: named for the messages of a run that
	// forces one (see VMAFHDRForcedModels).
	VMAFModelHDRPhone     VMAFModel = "hdr_vmaf_v1.1.8_5d0h"
	VMAFModelHDRUHDFar    VMAFModel = "hdr_vmaf_v1.1.8_3d0h_2160"
	VMAFModelHDRFHDHFR    VMAFModel = "hdr_vmaf_v1.1.8_hfr_3d0h"
	VMAFModelHDRUHDHFR    VMAFModel = "hdr_vmaf_v1.1.8_hfr_1d5h_2160"
	VMAFModelHDRPhoneHFR  VMAFModel = "hdr_vmaf_v1.1.8_hfr_5d0h"
	VMAFModelHDRUHDFarHFR VMAFModel = "hdr_vmaf_v1.1.8_hfr_3d0h_2160"
)

// VMAFModels lists the models sptenc selects, from the height of the source (see
// SelectVMAFModel), and the ones it checks and lists: the viewing conditions where the small
// artifacts a quality floor is about are seen, at the frame rates the models are made for.
var VMAFModels = []VMAFModel{VMAFModelFHD, VMAFModelUHD}

// VMAFForcedModels lists the other v1 models libvmaf builds in, which sptenc never selects:
// the phone (5 picture heights) and the 4K at 3 picture heights viewing conditions are
// lenient, small artifacts are not seen from there (the latter also scores up to 110, above
// what a threshold can ask for), and the high frame rate variants, made for ~50/60 fps, are in
// Netflix's words "an area of active improvement". Forcing one is the user's call.
var VMAFForcedModels = []VMAFModel{VMAFModelPhone, VMAFModelUHDFar,
	VMAFModelFHDHFR, VMAFModelUHDHFR, VMAFModelPhoneHFR, VMAFModelUHDFarHFR}

// VMAFV0Models lists the v0 models, which sptenc v0.1.0 selected and libvmaf still builds in
// (the 4K NEG one since 3.0). sptenc never selects them: they measure luma only and do not see
// banding (their NEG variants barely do). Forcing one scores like the published VMAF anchors
// were measured, or like a v0.1.0 encode.
var VMAFV0Models = []VMAFModel{VMAFModelV0FHD, VMAFModelV0FHDNEG, VMAFModelV0UHD, VMAFModelV0UHDNEG}

// VMAFHDRModels lists the HDR models sptenc selects for a source coded with the PQ transfer, from
// its height (see SelectVMAFModel): the viewing conditions of VMAFModels. libvmaf converts both
// pictures of an HDR model from the range, primaries, transfer and matrix each one declares, and
// its SDR models score PQ pictures as if they were SDR ones, which is not meaningful (Netflix's
// resource/doc/models_v1.md): a PQ source is scored with a model of this family. The HDR models
// are in libvmaf's master since 2026-10-26 and in none of its tagged releases (v3.2.1 the latest
// read), and they refuse pictures whose colours are not declared: an ffmpeg runs them only when its
// libvmaf filter passes the colours of the frames to libvmaf, which its master does from commit
// 58584087 (2026-10-27) on and its release branches read, up to 9.1, do not.
var VMAFHDRModels = []VMAFModel{VMAFModelHDRFHD, VMAFModelHDRUHD}

// VMAFHDRForcedModels lists the other HDR models libvmaf builds in, which sptenc never selects,
// for the reasons of VMAFForcedModels: the viewing conditions of its phone and 4K at 3 picture
// heights models (a 1080p display at 5 picture heights, a 2160p one at 3, which scores up to 110),
// and the high frame rate variants. Kept apart from VMAFForcedModels, which lists the SDR ones.
var VMAFHDRForcedModels = []VMAFModel{VMAFModelHDRPhone, VMAFModelHDRUHDFar,
	VMAFModelHDRFHDHFR, VMAFModelHDRUHDHFR, VMAFModelHDRPhoneHFR, VMAFModelHDRUHDFarHFR}

// IsV0 reports whether the model is one of the v0 models (see VMAFV0Models).
func (m VMAFModel) IsV0() bool {
	for _, candidate := range VMAFV0Models {
		if m == candidate {
			return true
		}
	}
	return false
}

// IsHDR reports whether the model is one of the HDR models sptenc knows (see VMAFHDRModels and
// VMAFHDRForcedModels), made for pictures coded with the PQ transfer. A model sptenc does not
// know answers false whatever its name: only libvmaf can tell which pictures it takes, not a
// prefix of its name.
func (m VMAFModel) IsHDR() bool {
	return slices.Contains(VMAFHDRModels, m) || slices.Contains(VMAFHDRForcedModels, m)
}

// vmafModelNameRe is what a model name may be made of: it is written into an ffmpeg filter
// graph, where ':', '=', ',' or ';' would be read as options or filters.
var vmafModelNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// String returns the model name as libvmaf knows it.
func (m VMAFModel) String() string {
	return string(m)
}

// Valid reports whether the name can be handed to libvmaf. Whether libvmaf knows the model is
// for VMAFProbe to tell: any model it knows is accepted, a future one included.
func (m VMAFModel) Valid() bool {
	return vmafModelNameRe.MatchString(string(m))
}

// Description returns the viewing condition the model predicts, led by "HDR (PQ)" for an HDR
// model (see IsHDR), empty for a model sptenc does not know.
func (m VMAFModel) Description() string {
	switch m {
	case VMAFModelFHD:
		return "1080p display at 3 picture heights"
	case VMAFModelUHD:
		return "2160p display at 1.5 picture heights"
	case VMAFModelPhone:
		return "phone (1080p) at 5 picture heights"
	case VMAFModelUHDFar:
		return "2160p display at 3 picture heights, scored up to 110"
	case VMAFModelFHDHFR:
		return "1080p display at 3 picture heights, ~50/60 fps"
	case VMAFModelUHDHFR:
		return "2160p display at 1.5 picture heights, ~50/60 fps"
	case VMAFModelPhoneHFR:
		return "phone (1080p) at 5 picture heights, ~50/60 fps"
	case VMAFModelUHDFarHFR:
		return "2160p display at 3 picture heights, ~50/60 fps, scored up to 110"
	case VMAFModelV0FHD:
		return "1080p display at 3 picture heights"
	case VMAFModelV0FHDNEG:
		return "1080p display at 3 picture heights, no enhancement gain"
	case VMAFModelV0UHD:
		return "2160p display at 1.5 picture heights"
	case VMAFModelV0UHDNEG:
		return "2160p display at 1.5 picture heights, no enhancement gain"
	case VMAFModelHDRFHD:
		return "HDR (PQ), 1080p display at 3 picture heights"
	case VMAFModelHDRUHD:
		return "HDR (PQ), 2160p display at 1.5 picture heights"
	case VMAFModelHDRPhone:
		return "HDR (PQ), 1080p display at 5 picture heights"
	case VMAFModelHDRUHDFar:
		return "HDR (PQ), 2160p display at 3 picture heights, scored up to 110"
	case VMAFModelHDRFHDHFR:
		return "HDR (PQ), 1080p display at 3 picture heights, high frame rate"
	case VMAFModelHDRUHDHFR:
		return "HDR (PQ), 2160p display at 1.5 picture heights, high frame rate"
	case VMAFModelHDRPhoneHFR:
		return "HDR (PQ), 1080p display at 5 picture heights, high frame rate"
	case VMAFModelHDRUHDFarHFR:
		return "HDR (PQ), 2160p display at 3 picture heights, high frame rate, scored up to 110"
	default:
		return ""
	}
}

// displayHeight returns the height of the display the model predicts: 2160 for the 4K models,
// 1080 for the others (the phone ones included), 0 for a model sptenc does not know. The HDR
// models' are the ones their files in libvmaf declare (adm_ref_display_height), the same as the SDR
// model of the same name's.
func (m VMAFModel) displayHeight() int {
	switch m {
	case VMAFModelUHD, VMAFModelUHDFar, VMAFModelUHDHFR, VMAFModelUHDFarHFR,
		VMAFModelV0UHD, VMAFModelV0UHDNEG,
		VMAFModelHDRUHD, VMAFModelHDRUHDFar, VMAFModelHDRUHDHFR, VMAFModelHDRUHDFarHFR:
		return Height4K
	case VMAFModelFHD, VMAFModelPhone, VMAFModelFHDHFR, VMAFModelPhoneHFR,
		VMAFModelV0FHD, VMAFModelV0FHDNEG,
		VMAFModelHDRFHD, VMAFModelHDRPhone, VMAFModelHDRFHDHFR, VMAFModelHDRPhoneHFR:
		return 1080
	default:
		return 0
	}
}

// SelectVMAFModel returns the model matching the resolution of a source: the 4K model from
// 2160 lines up, the 1080p model below, of the HDR family (see VMAFHDRModels) for a source coded
// with the PQ transfer (pq), of the SDR one (see VMAFModels) otherwise.
func SelectVMAFModel(height int, pq bool) VMAFModel {
	switch {
	case pq && height >= Height4K:
		return VMAFModelHDRUHD
	case pq:
		return VMAFModelHDRFHD
	case height >= Height4K:
		return VMAFModelUHD
	default:
		return VMAFModelFHD
	}
}

// ResolutionMismatch explains why the model is not made for the display of a source of the
// given height (see SelectVMAFModel), an empty string when it is, or when sptenc does not know
// the model. Only the display is compared, and the model named in the explanation is the one of
// the model's own family, SDR or HDR (see IsHDR): the viewing distance and the frame rate of a
// forced model are the user's choice, and whether its family is the source's is not a question
// of resolution.
func (m VMAFModel) ResolutionMismatch(height int) string {
	expected := SelectVMAFModel(height, m.IsHDR())
	if display := m.displayHeight(); display == 0 || display == expected.displayHeight() {
		return ""
	}
	return fmt.Sprintf("%s (%s) is made for another display than this %dp source, %s is the model of this resolution",
		m, m.Description(), height, expected)
}

/*
 * Pass
 */

// VMAFScore names one of the two scores sptenc computes with a model fed with CAMBI.
//
// # WHY TWO SCORES
//
// A v1 model scores two different things with one number. Its full-reference features (ADM and
// its additive impairment term, motion, chroma) measure what the encode lost against its source.
// CAMBI, fed to the same model, rates the banding of the distorted picture alone: the banding
// already in the source counts as if the encoder had made it, and a banded source scores below
// 100 against itself (95.89 for the dark gradient of BENCHMARKS.md). Fidelity is the score of the
// same model with its CAMBI clipped to 0: 100 for a source against itself, what the encode lost
// otherwise. The banding the encoder added is measured apart (see VMAFMeasures.Banding). A model
// without CAMBI (a v0 one) has a single score, which is both. What was rejected: README.md, VMAF.
type VMAFScore string

const (
	// VMAFScoreFidelity is the model's score with its CAMBI clipped to 0.
	VMAFScoreFidelity VMAFScore = "fidelity"
	// VMAFScoreOriginal is the model's own score, CAMBI included, as libvmaf computes it.
	VMAFScoreOriginal VMAFScore = "original"
)

// VMAFMeasures is what a libvmaf pass computes.
type VMAFMeasures struct {
	Fidelity bool // The model's score with its CAMBI clipped to 0 (see VMAFScoreFidelity).
	Original bool // The model's own score (see VMAFScoreOriginal).
	// Banding adds CAMBI in full-reference mode, fed to no model: per frame, the banding of the
	// distorted picture, of the reference, and what the first adds to the second (see
	// VMAFBanding). Alone, the pass loads no model.
	Banding bool
}

// libvmafParamSeparator separates the parameters of a model or of a feature in the model and
// feature options of the libvmaf filter: a ':' escaped for the option value (\:), then again for
// the filtergraph (\\:), as ffmpeg's documentation of the filter writes it (see vmafPathEscaper).
const libvmafParamSeparator = `\\:`

// cambiClipParam clips the CAMBI a model is fed with to 0, for its fidelity score. A model
// parameter "<feature>.<option>" sets an option of one of the model's features (ffmpeg's
// vf_libvmaf.c hands it to vmaf_model_feature_overload), and cambi_max_val caps the CAMBI of the
// feature. A model without CAMBI has no such feature, and libvmaf ignores the parameter without a
// word, ffmpeg exiting successfully: whether a model feeds on CAMBI is for VMAFCAMBIProbe to tell,
// from its report.
const cambiClipParam = "cambi.cambi_max_val=0"

// bandingFeature is the CAMBI extractor measuring the banding the distorted video adds to the
// reference: CAMBI in full-reference mode (libvmaf 2.3.1 and newer), with the options of the
// v1.0.16 models (the eight of them share them) without their clip.
//
// # WHY NOT THE OPTIONS OF THE MODELS, CLIP INCLUDED
//
// The models clip their CAMBI at 17 (cambi_max_val=17). libvmaf keys a feature by a name built
// from the options that are feature parameters, and full_ref is not one (libvmaf's
// src/feature/cambi.c): given the very options of a model in the same pass, the extractor is taken
// for the model's CAMBI, and the source's CAMBI and the added banding are gone from the report
// (verified with libvmaf f85a8536, a September 2026 build). Without the clip, the options differ
// from those of the v1.0.16 models, clipped to 0 for fidelity or at 17 for the original score, and
// the CAMBI of the distorted picture is not capped at 17 (libvmaf's default cap is 1000): the
// 8-bit-like steps of BENCHMARKS.md rate 22.48, where the models see 17. A model whose CAMBI would
// have the options of the feature takes it the same way: the report lacks the source's CAMBI and
// the added banding, which readVMAFReport refuses.
//
// # WHY THE SPEEDUP OF THE MODELS
//
// cambi_high_res_speedup=1080 downsamples the pictures of 1920×1080 pixels and more (smaller ones
// are computed at full resolution), and libvmaf's documentation expects "some loss of accuracy".
// Against full resolution, on the 776 segment encodes of BENCHMARKS.md, the means of a segment
// stay within 0.085 of each other, never on opposite sides of 0.5, 1, 2 or 3. Full resolution
// rates grain on a near-black background as banding in the source, and then sees none added where
// an encoder turned that grain into flat blocks, which the speedup flags. It is also what the
// models see.
const bandingFeature = "name=cambi" +
	libvmafParamSeparator + "full_ref=true" +
	libvmafParamSeparator + "cambi_high_res_speedup=1080" +
	libvmafParamSeparator + "cambi_vis_lum_threshold=0.06"

// bandingPQParam reads the pictures of bandingFeature with the PQ transfer, for pictures coded with
// it (see vmafPass.bandingPQ): CAMBI reads them with BT.1886's otherwise, its default
// (libvmaf/src/feature/cambi.c), the transfer of SDR pictures, and sees banding PQ pictures do not
// show (BENCHMARKS.md, An HDR source through the SDR models). libvmaf 3.2.1 and its master take the
// option alike, in a pass loading no model.
const bandingPQParam = "cambi_eotf=pq"

// Report keys of bandingFeature. The key of the distorted picture's CAMBI is built by libvmaf
// from the options of the feature (hrs for cambi_high_res_speedup, vlt for
// cambi_vis_lum_threshold, ceot for cambi_eotf): it goes with bandingFeature, and with
// bandingPQParam (see vmafPass.bandingEncodeKey). The source's CAMBI and the banding
// added keep their names with it (ffmpeg 9.0.2 and its master build of 2026-12, N-130592).
const (
	bandingEncodeKey   = "cambi_hrs_1080_vlt_0.06"
	bandingEncodeKeyPQ = "cambi_ceot_pq_hrs_1080_vlt_0.06"
	bandingSourceKey   = "cambi_source"
	bandingAddedKey    = "cambi_full_reference"
)

// Report keys of the scores: "vmaf" when a pass loads a single model. Two models in a pass must
// be named, and their scores are then keyed by their names (see vmafPass.filter).
const vmafScoreKey = "vmaf"

// cambiMetricPrefix starts the key of any CAMBI feature (see modelCAMBIKeys).
const cambiMetricPrefix = "cambi"

// vmafPass describes a libvmaf pass. The filter is built from it (see filter), and its report is
// read with it (see readVMAFReport): the report holds the keys the pass asks for.
type vmafPass struct {
	model      VMAFModel
	modelCAMBI bool // the model feeds on CAMBI (see VMAFCAMBIProbe)
	measures   VMAFMeasures
	// hdrModel: the model converts the pictures from the colours they declare before any feature of
	// the pass reads them, as an HDR model does (see validate): the pass never measures the banding
	// beside it, and the pictures must declare their colours (see VMAFComputeConfig.Relabel).
	hdrModel bool
	// bandingPQ: the banding feature reads the pictures with the PQ transfer (see bandingPQParam),
	// for pictures coded with it, whatever the model.
	bandingPQ bool
}

// computesCAMBI reports whether libvmaf computes CAMBI in the pass: the model feeds on it (its
// fidelity score included, the clip applying to what CAMBI computed), or the banding is measured.
// A model without CAMBI computes none for its score.
func (p vmafPass) computesCAMBI() bool {
	return p.modelCAMBI || p.measures.Banding
}

// validate refuses a pass measuring nothing, a model name that can not be handed to libvmaf, and a
// pass loading an HDR model beside the banding feature.
//
// # WHY THE BANDING IS NEVER MEASURED BESIDE AN HDR MODEL
//
// An HDR model has libvmaf convert both pictures before any feature of the pass reads them (to
// ICtCp-PQ at the model's display size: libvmaf's picture.c and libvmaf.c, read in its master), the
// banding feature included: beside the model, the banding is that of the pictures the model
// converted, which change with the model, not that of the encode. In a pass loading no model,
// nothing converts them. A computation with an HDR model measures its banding in a pass of its own
// (see VMAFCompute), and a pass holding both is never built.
func (p vmafPass) validate() error {
	if !p.measures.Fidelity && !p.measures.Original && !p.measures.Banding {
		return errors.New("the VMAF pass measures nothing: a score or the banding must be asked for")
	}
	clipped, asIs := p.models()
	if (clipped || asIs) && !p.model.Valid() {
		return fmt.Errorf("invalid VMAF model name %q", p.model)
	}
	if p.hdrModel && (clipped || asIs) && p.measures.Banding {
		return fmt.Errorf("the banding is measured in a pass of its own, not beside the HDR model %s, which converts the pictures", p.model)
	}
	return nil
}

// bandingEncodeKey returns the report key of the distorted picture's CAMBI in the banding feature of
// the pass (see bandingEncodeKeyPQ).
func (p vmafPass) bandingEncodeKey() string {
	if p.bandingPQ {
		return bandingEncodeKeyPQ
	}
	return bandingEncodeKey
}

// split returns the passes a computation runs for the pass (see VMAFCompute): the pass itself, or,
// when it loads an HDR model and measures the banding, the scores then the banding, each in a pass
// of its own (see validate).
func (p vmafPass) split() []vmafPass {
	if clipped, asIs := p.models(); !p.hdrModel || !(clipped || asIs) || !p.measures.Banding {
		return []vmafPass{p}
	}
	scores, banding := p, p
	scores.measures.Banding = false
	banding.measures = VMAFMeasures{Banding: true}
	return []vmafPass{scores, banding}
}

// loadsHDRModel reports whether the pass loads an HDR model feeding on CAMBI, whose CAMBI computes on
// the pictures libvmaf scaled to its display (see cambiWindowErrors, and displayLimitErrors for the
// pictures libvmaf refuses to scale).
func (p vmafPass) loadsHDRModel() bool {
	clipped, asIs := p.models()
	return (clipped || asIs) && p.modelCAMBI && p.hdrModel
}

// models returns the models the pass loads: clipped for fidelity, as is for the original score. A
// model without CAMBI is loaded once, as is, whichever score is asked: its score is both, and
// libvmaf would ignore the clip anyway (see cambiClipParam).
func (p vmafPass) models() (clipped, asIs bool) {
	if !p.modelCAMBI {
		return false, p.measures.Fidelity || p.measures.Original
	}
	return p.measures.Fidelity, p.measures.Original
}

// scoreKeys returns the report keys of the fidelity and of the original score, empty for a score
// the pass does not compute. A model without CAMBI has the same key for both: it is loaded once.
func (p vmafPass) scoreKeys() (fidelity, original string) {
	switch clipped, asIs := p.models(); {
	case clipped && asIs:
		return string(VMAFScoreFidelity), string(VMAFScoreOriginal)
	case clipped:
		return vmafScoreKey, ""
	case asIs && !p.modelCAMBI:
		return vmafScoreKey, vmafScoreKey
	case asIs:
		return "", vmafScoreKey
	default:
		return "", ""
	}
}

// filter returns the libvmaf filter of the pass, to be fed the distorted stream then the
// reference one. A model loaded alone is not named, its score keyed "vmaf" as libvmaf does by
// default: a pass computing the original score alone is the filter sptenc v0.1.0 ran.
func (p vmafPass) filter(reportPath string, threads int) string {
	clippedModel := "version=" + p.model.String() + libvmafParamSeparator + cambiClipParam
	asIsModel := "version=" + p.model.String()
	var models string
	switch clipped, asIs := p.models(); {
	case clipped && asIs:
		models = clippedModel + libvmafParamSeparator + "name=" + string(VMAFScoreFidelity) + "|" +
			asIsModel + libvmafParamSeparator + "name=" + string(VMAFScoreOriginal)
	case clipped:
		models = clippedModel
	case asIs:
		models = asIsModel
	}
	var feature string
	if p.measures.Banding {
		feature = ":feature=" + bandingFeature
		if p.bandingPQ {
			feature += libvmafParamSeparator + bandingPQParam
		}
	}
	return fmt.Sprintf("libvmaf=model=%s%s:log_fmt=json:log_path=%s:n_threads=%d",
		models, feature, adaptVMAFPath(reportPath), threads)
}

/*
 * Picture sizes
 */

// ErrVMAFCAMBIWindow is returned by VMAFProbe and VMAFCompute, before ffmpeg is started, for a pass
// computing CAMBI on pictures its window does not fit (see cambiWindow).
var ErrVMAFCAMBIWindow = errors.New("libvmaf's banding measure (CAMBI) can not take pictures of this size")

// ErrVMAFPicturesTooSmall is returned by VMAFProbe when libvmaf says the pictures are too small for
// a feature of the model (see vmafTooSmallMarker), whatever ffmpeg's exit status and its report.
var ErrVMAFPicturesTooSmall = errors.New("the pictures are too small for the features of the VMAF model")

// ErrVMAFDisplayLimit is returned by VMAFProbe and VMAFCompute, before ffmpeg is started, for a pass
// loading an HDR model on pictures libvmaf refuses to scale to the model's display (see
// vmafDisplayLimit), and by VMAFProbe when libvmaf says so (see vmafDisplayLimitLine).
var ErrVMAFDisplayLimit = errors.New("libvmaf does not scale pictures this elongated to the display of an HDR model")

// cambiWindow tells whether CAMBI's window fits pictures of width×height luma samples, with the
// options every pass of sptenc gives CAMBI: a window of 65 (libvmaf's default), the speed-up of
// pictures of 1920×1080 samples or more, counted as width times height
// (cambi_high_res_speedup=1080, the v1.0.16 models' and bandingFeature's), no working size set. It
// returns the window, the picture at CAMBI's last scale, and whether the window fits it.
//
// # WHY
//
// CAMBI works at 5 scales, each halving the picture (rounding up), the first one already halved
// with the speed-up, with a window growing with the width plus the height of the picture. When half
// the window is larger than the height of the picture at the last scale, libvmaf 3.2.1 processes
// rows before row 0: it reads and writes before its buffers, and counts rows that are not in the
// picture into its histograms (calculate_c_values in libvmaf/src/feature/cambi.c, its loops
// bounded by the window and not by the height). When it is larger than the width, the accesses stay
// in the buffers but columns that are not in the picture are counted. Either way the banding
// measured is not the one CAMBI defines, and what libvmaf does depends on its build (on
// darwin/arm64, 1920x160 crashed 3 times in 260 runs and wrote a complete report otherwise): a
// probe can not tell, the picture size can. Reported upstream (Netflix/vmaf issue 1628), unfixed in
// a release. This copies the arithmetic of libvmaf v3.2.1's cambi.c: adjust_window_size (lines
// 411-423) once the speed-up is kept or dropped (516-535), the half window (pad_size, 1114), the
// scales (1279-1289) and the loops of calculate_c_values (1128-1177), where half the window equal
// to a side stays in the picture. The computation is libvmaf's, in integers: the speed-up halves
// the window before it is made odd.
//
// Pictures libvmaf refuses itself (under 216 samples on both sides, a window of 67 or more) are
// not told apart: the rule says nothing of them, and libvmaf's refusal reaches the probe as its
// own error.
func cambiWindow(width, height int) (window, lastWidth, lastHeight int, fits bool) {
	const (
		cambiWindowSize    = 65          // DEFAULT_CAMBI_WINDOW_SIZE, cambi.c:42
		cambiSpeedupPixels = 1920 * 1080 // CAMBI_HIGH_RES_SPEEDUP_THRESHOLD_1080p, cambi.c:61
		cambiScales        = 5           // NUM_SCALES, cambi.c:72
	)
	speedup := width*height >= cambiSpeedupPixels
	window = cambiWindowSize * (width + height) / 375 >> 4
	if speedup {
		window = (window + 1) >> 1
	}
	window |= 1
	pad := window >> 1
	lastWidth, lastHeight = width, height
	for scale := range cambiScales {
		if scale > 0 || speedup {
			lastWidth, lastHeight = (lastWidth+1)>>1, (lastHeight+1)>>1
		}
	}
	fits = pad <= lastWidth && pad <= lastHeight
	return
}

// cambiWindowError returns the error of a pass computing CAMBI on pictures of width×height its
// window does not fit, wrapping ErrVMAFCAMBIWindow, nil when it fits.
func cambiWindowError(width, height int) error {
	window, lastWidth, lastHeight, fits := cambiWindow(width, height)
	if fits {
		return nil
	}
	return fmt.Errorf("%w: at %dx%d, half its window (%d of %d pixels) reaches past the %dx%d picture of its last scale, "+
		"where libvmaf reads samples outside the picture (before its buffers when the picture is too short). "+
		"sptenc refuses such pictures to every pass measuring the banding or loading a model that feeds on CAMBI",
		ErrVMAFCAMBIWindow, width, height, window>>1, window, lastWidth, lastHeight)
}

// vmafHDRDisplays are the heights of the displays the HDR models are made for (see
// VMAFModel.displayHeight), each that of four of the eight HDR models libvmaf's master builds in: the
// displays an HDR model sptenc does not know is checked for (see cambiWindowErrors).
var vmafHDRDisplays = []int{1080, Height4K}

// vmafDisplaySizes returns the sizes libvmaf may scale pictures of width×height to for a model made
// for a display of the given height: their short side brought to it, their long side in proportion,
// rounded down then up, a single size when it is a whole number.
//
// libvmaf's master scales both pictures of an HDR model so that their short side equals the
// display of the model ("Both pictures are scaled so their short side equals it", its picture.c,
// read). How it rounds the long side of the pictures it scales was not read (the long side its
// refusal prints is rounded to the nearest even number, see vmafDisplayLimit, which this check does
// not assume), and the window does not grow with the long side sample by sample: a 225-line picture 2448 samples wide scales to 11750.4 samples for a 1080-line
// display, which CAMBI's window fits rounded down and not rounded up (11751), and a 217-line one
// 2361 wide to 11750.6, which it fits rounded down and not rounded to the nearest. Both are checked.
func vmafDisplaySizes(width, height, display int) (sizes [][2]int) {
	short, long := height, width
	if width < height {
		short, long = width, height
	}
	floor := long * display / short
	ceil := (long*display + short - 1) / short
	for _, scaled := range []int{floor, ceil} {
		size := [2]int{scaled, display}
		if width < height {
			size = [2]int{display, scaled}
		}
		if !slices.Contains(sizes, size) {
			sizes = append(sizes, size)
		}
	}
	return
}

// vmafDisplayLimit returns the long side libvmaf scales pictures of width×height to for a model made
// for a display of the given height, and the longest it takes, four times that display: libvmaf
// refuses the pictures, before computing anything, when the first is over the second.
//
// # WHAT WAS MEASURED
//
// libvmaf's master (159f2da, in ffmpeg's master build of 2026-12, N-130592) refuses such pictures
// for an HDR model with "scaling 1760x160 to a display resolution of 1080 would give a long side of
// 11880, over the limit of 4320" (ffmpeg's exit status 234), and "over the limit of 8640" for a
// 2160-line display. The arithmetic here gives the long side libvmaf printed on every size run, two
// frames of a lavfi source declaring HDR10's colours scored with hdr_vmaf_v1.1.8_3d0h and
// hdr_vmaf_v1.1.8_1d5h_2160 (2026-12-24, linux/amd64):
//   - each side is first made even, one sample shorter when odd: 1741x160 is reported as 1740x160,
//     645x161 as 644x160, in 4:2:0 and in 4:4:4;
//   - the long side is then brought to the display in proportion and rounded to the nearest even
//     number, halfway cases up: 700x160 gives 4726 (4725), 642x160 gives 4334 (4333.5), 654x160
//     4414 (4414.5), 1700x160 11476 (11475), at 1080 lines; 642x160 gives 8668 (8667) at 2160;
//   - the limit is inclusive: 640x160 and 641x160 are scored at both displays, 642x160 refused; at
//     1080 lines 4801x1200 and 9602x2400 (4320.9 samples, rounded to 4320) are scored, 4802x1200
//     and 9604x2400 (4322) refused, 1200x4802 too.
//
// An SDR model is not scaled: vmaf_v1.0.16_3d0h scored 700x160.
func vmafDisplayLimit(width, height, display int) (long, limit int) {
	width, height = width&^1, height&^1
	short, long := height, width
	if width < height {
		short, long = width, height
	}
	limit = 4 * display
	if short <= 0 {
		return limit + 1, limit
	}
	long = 2 * ((long*display + short) / (2 * short))
	return long, limit
}

// displayLimitErrors returns the error of a pass loading an HDR model on pictures of width×height
// libvmaf refuses to scale to its display (see vmafDisplayLimit), nil otherwise. A model sptenc does
// not know is refused only where libvmaf refuses the pictures for every display an HDR model is made
// for (see vmafHDRDisplays): whatever its display, libvmaf refuses them, and pictures one display
// takes are left to libvmaf, whose refusal the probe reads (see vmafDisplayLimitLine).
func (p vmafPass) displayLimitErrors(width, height int) error {
	clipped, asIs := p.models()
	if !p.hdrModel || !(clipped || asIs) {
		return nil
	}
	displays, known := vmafHDRDisplays, false
	if display := p.model.displayHeight(); display != 0 {
		displays, known = []int{display}, true
	}
	var err error
	for _, display := range displays {
		long, limit := vmafDisplayLimit(width, height, display)
		switch {
		case long <= limit:
			return nil
		case err != nil:
		case known:
			err = fmt.Errorf("%w: libvmaf would scale %dx%d pictures to a long side of %d for the %d-line display of the HDR model %s, over its limit of %d, "+
				"four times that display, and refuses them before scoring anything", ErrVMAFDisplayLimit, width, height, long, display, p.model, limit)
		default:
			err = fmt.Errorf("%w: the HDR model %s, whose display sptenc does not know, can not score %dx%d pictures at any display of an HDR model: "+
				"libvmaf would scale them to a long side of %d for a %d-line display, over its limit of %d, four times that display, and refuses them before scoring anything",
				ErrVMAFDisplayLimit, p.model, width, height, long, display, limit)
		}
	}
	return err
}

// pictureSizeErrors returns the error of a pass on pictures of width×height that libvmaf refuses to
// scale to the display of its HDR model (see displayLimitErrors), or that CAMBI's window does not
// fit (see cambiWindowErrors), nil otherwise: libvmaf refuses the first before any CAMBI computes,
// so their reason is libvmaf's.
func (p vmafPass) pictureSizeErrors(width, height int) error {
	if err := p.displayLimitErrors(width, height); err != nil {
		return err
	}
	return p.cambiWindowErrors(width, height)
}

// cambiWindowErrors returns the error of a pass computing CAMBI on pictures of width×height its
// window does not fit (see cambiWindowError), nil when it fits them: the pictures as they are, and
// for a pass loading an HDR model that feeds on CAMBI, the pictures libvmaf scales to the model's
// display, where that model's CAMBI computes (see vmafDisplaySizes), rounded either way. A model
// sptenc does not know has no display it can tell: its pictures are checked for both displays of the
// HDR models (see vmafHDRDisplays).
//
// # WHY THE WINDOW IS CHECKED AT THE DISPLAY, WHICH LIBVMAF NEVER REACHES
//
// The window fits a 1741×160 picture, and not the 11751×1080 one the 1080-line display of
// hdr_vmaf_v1.1.8_3d0h makes of it (computed from cambiWindow's arithmetic): there CAMBI's loops
// would process rows before row 0 (see cambiWindow), reading and writing before its buffers. The
// libvmaf carrying the HDR models (159f2da) never gets there: it refuses to scale pictures whose long
// side would be over four display heights (see vmafDisplayLimit), 4320 samples at 1080 lines and 8640
// at 2160, where the window fits pictures of the display's height up to 11750 and 23224 samples wide
// (computed from cambiWindow's arithmetic), and pictures CAMBI's window does not fit as they are lie
// past that limit too (every size of 2 to 4400 samples on its short side and up to 40000 on its long
// side checked against both rules, computed). So
// pictureSizeErrors refuses those with libvmaf's reason first, and this check is a defence, for a
// libvmaf that would scale pictures past that limit: it was not run on such a picture. A size refused
// where libvmaf's own rounding would have fit is one whose long side, scaled, lies less than a sample
// under 11751 or 23225, pictures between 10.8796 and 10.8806 times as wide as high for a 1080-line
// display, between 10.7519 and 10.7523 for a 2160-line one.
func (p vmafPass) cambiWindowErrors(width, height int) error {
	if !p.computesCAMBI() {
		return nil
	}
	if err := cambiWindowError(width, height); err != nil {
		return err
	}
	if !p.loadsHDRModel() {
		return nil
	}
	displays, known := vmafHDRDisplays, false
	if display := p.model.displayHeight(); display != 0 {
		displays, known = []int{display}, true
	}
	for _, display := range displays {
		for _, size := range vmafDisplaySizes(width, height, display) {
			err := cambiWindowError(size[0], size[1])
			switch {
			case err == nil:
			case known:
				return fmt.Errorf("the HDR model %s scales %dx%d pictures to %dx%d for its %d-line display, where its CAMBI computes: %w",
					p.model, width, height, size[0], size[1], display, err)
			default:
				return fmt.Errorf("the HDR model %s, whose display sptenc does not know (an HDR model's is 1080 or 2160 lines), may scale %dx%d pictures to %dx%d for a %d-line display, where its CAMBI computes: %w",
					p.model, width, height, size[0], size[1], display, err)
			}
		}
	}
	return nil
}

// vmafDisplayLimitMarkers are in the line libvmaf prints when it refuses to scale pictures to the
// display of an HDR model (see vmafDisplayLimit): "scaling 1760x160 to a display resolution of 1080
// would give a long side of 11880, over the limit of 4320".
var vmafDisplayLimitMarkers = []string{"to a display resolution of", "over the limit of"}

// vmafDisplayLimitLine returns the line of ffmpeg's error output holding every one of
// vmafDisplayLimitMarkers, empty when there is none.
func vmafDisplayLimitLine(output string) string {
	for line := range strings.Lines(output) {
		if strings.Contains(line, vmafDisplayLimitMarkers[0]) && strings.Contains(line, vmafDisplayLimitMarkers[1]) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// vmafTooSmallMarker starts the line libvmaf prints when a picture is too small for SpEED, the
// chroma feature of the v1 models (libvmaf/src/feature/speed.c): libvmaf 3.2.1 then ignores its own
// error and reads outside the picture, ffmpeg crashing or not depending on the build. The line is
// libvmaf's word that the pictures are too small, whatever happens next.
const vmafTooSmallMarker = "SpEED: image too small"

// vmafTooSmallLine returns the line of ffmpeg's error output holding vmafTooSmallMarker, empty
// when there is none.
func vmafTooSmallLine(output string) string {
	for line := range strings.Lines(output) {
		if strings.Contains(line, vmafTooSmallMarker) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

/*
 * Colours of the pictures of an HDR model
 */

// VMAFColors are the colours pictures are declared in for libvmaf, as ffprobe and ffmpeg's setparams
// filter name them, an empty field declaring nothing: the tags of the synthetic pictures of a probe
// (see VMAFProbeConfig.Colors), the source's range among them. The inputs of a computation are
// relabelled with a VMAFRelabel instead, which declares no range.
//
// # WHY THE COLOURS MATTER TO AN HDR MODEL
//
// An HDR model has libvmaf convert both pictures from the range, primaries, transfer and matrix each
// one declares, and refuses pictures declaring none of them ("the model requires source
// colorimetry", ffmpeg's master build of 2026-12, N-130592, exit status 234). What a picture
// declares is then part of its score: 6 frames of testsrc2 in 320x192 declaring PQ's colours, and
// the same pictures blurred (gblur sigma 0.3) declaring BT.709's primaries, scored a mean fidelity
// of 44.463318 with hdr_vmaf_v1.1.8_3d0h, where the blurred pictures declaring the source's
// primaries scored 70.134606, and both 70.134606 relabelled with the source's colours (ffmpeg's
// master build of 2026-12, N-130592: TestVMAFComputePQRelabel).
type VMAFColors struct {
	Range     string // tv or pc
	Primaries string // bt2020, for instance
	Transfer  string // smpte2084, for instance
	Matrix    string // bt2020nc, for instance
}

// VMAFHDRProbeColors are the colours of a PQ picture as HDR10 declares them: BT.2020's primaries,
// the PQ transfer, BT.2020's non-constant luminance matrix, limited range: what the pictures of a
// probe declare when no source tells which colours, a model probed again on PQ pictures once
// libvmaf refused it pictures declaring none (an HDR model, see vmafColorimetryMarker).
var VMAFHDRProbeColors = VMAFColors{Range: "tv", Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc"}

// vmafColorNameRe is what a colour name may be made of: it is written into an ffmpeg filter graph,
// where ':', '=', ',' or ';' would be read as options or filters.
var vmafColorNameRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// validate refuses a colour name that can not be handed to setparams.
func (c VMAFColors) validate() error {
	for _, color := range []struct{ name, value string }{
		{"range", c.Range}, {"primaries", c.Primaries}, {"transfer", c.Transfer}, {"matrix", c.Matrix},
	} {
		if color.value != "" && !vmafColorNameRe.MatchString(color.value) {
			return fmt.Errorf("invalid %s %q to declare on the pictures of a VMAF pass", color.name, color.value)
		}
	}
	return nil
}

// complete refuses colours declaring no primaries, transfer or matrix, which an HDR model refuses
// (see VMAFColors), named what in the error.
func (c VMAFColors) complete(what string) error {
	if c.Primaries == "" || c.Transfer == "" || c.Matrix == "" {
		return fmt.Errorf("the %s of a pass loading an HDR model must declare primaries, a transfer and a matrix (got %+v)", what, c)
	}
	return c.validate()
}

// setparams returns the setparams filter declaring the colours, empty when they declare nothing.
func (c VMAFColors) setparams() string {
	var params []string
	for _, param := range []struct{ option, value string }{
		{"range", c.Range}, {"color_primaries", c.Primaries}, {"color_trc", c.Transfer}, {"colorspace", c.Matrix},
	} {
		if param.value != "" {
			params = append(params, param.option+"="+param.value)
		}
	}
	if len(params) == 0 {
		return ""
	}
	return "setparams=" + strings.Join(params, ":")
}

// probeTags returns the colours the pictures of a probe are declared in: the colours given, in
// limited range when they declare none (the range a picture declaring none is read in, see
// declaredRange).
func (c VMAFColors) probeTags() VMAFColors {
	if c.Range == "" {
		c.Range = "tv"
	}
	return c
}

// VMAFRelabel is the primaries, transfer and matrix both inputs of a computation declare last before
// libvmaf (see VMAFComputeConfig.Relabel), as setparams names them: the source's, on its encodes as
// on itself. It holds no range, on purpose.
//
// # WHY NO RANGE
//
// The range of an input is that of its pictures, not a label on them: a full range source's master
// is limited range (see FFV1VideoMaster), and the final VMAF scores the encodes of that master against
// the source itself. One range declared on both inputs misreads one of them: a full range PQ source
// (6 frames of testsrc2 in 320x192) against its master, both relabelled with the source's range,
// scored a mean fidelity of 71.458798 with hdr_vmaf_v1.1.8_3d0h, 68.742321 both relabelled limited,
// where each keeping its own range scores 100 on every frame (ffmpeg's master build of 2026-12,
// N-130592: TestVMAFComputePQFullRangeMaster). An input declaring no range is declared limited,
// the range it is read in (see vmafRelabel).
type VMAFRelabel struct {
	Primaries string // bt2020, for instance
	Transfer  string // smpte2084, for instance
	Matrix    string // bt2020nc, for instance
}

// colors returns the colours of the relabel, declaring no range.
func (r VMAFRelabel) colors() VMAFColors {
	return VMAFColors{Primaries: r.Primaries, Transfer: r.Transfer, Matrix: r.Matrix}
}

/*
 * Probe
 */

// ErrVMAFModelUnavailable is returned by VMAFProbe and VMAFCAMBIProbe when the libvmaf of ffmpeg
// does not know the model (the v1 models are built into libvmaf 3.2.0 and newer).
var ErrVMAFModelUnavailable = errors.New("libvmaf does not know this model")

// ErrVMAFColorimetry is returned by VMAFProbe and VMAFCAMBIProbe, wrapped in a
// *VMAFColorimetryError, when libvmaf refuses the colours the pictures declare: an HDR model given
// pictures declaring none of them, or values it does not take (see vmafColorimetryMarker).
var ErrVMAFColorimetry = errors.New("libvmaf refuses the colours the pictures declare")

// ErrVMAFWithoutZimg is returned by VMAFProbe and VMAFCAMBIProbe when libvmaf says it was built
// without zimg, the library converting the pictures of its HDR models (see vmafWithoutZimgMarker).
var ErrVMAFWithoutZimg = errors.New("libvmaf was built without zimg")

// vmafColorimetryMarker is in the line libvmaf prints when a model refuses the colours a picture
// declares, its master build of 2026-12 (N-130592) printing, for pictures declaring none:
//
//	libvmaf ERROR the model requires source colorimetry, but the reference picture has unspecified: range primaries trc matrix. Set --color_range_ref, …
//
// and for pictures declaring the smpte431 primaries, which libvmaf does not take, "… has
// unspecified: primaries. …". Only the HDR models refuse a picture so: an SDR model scores pictures
// declaring no colours.
const vmafColorimetryMarker = "requires source colorimetry"

// vmafColorimetryRe reads the picture and the properties libvmaf names in its line (see
// vmafColorimetryMarker).
var vmafColorimetryRe = regexp.MustCompile(`requires source colorimetry, but the (\w+) picture has unspecified: ([a-z ]+)`)

// vmafWithoutZimgMarker is in the line libvmaf prints when it was built without zimg and is asked to
// convert pictures, read in its master's picture.c and not run: "libvmaf was built without zimg
// support (configure with -Denable_zimg=true)".
const vmafWithoutZimgMarker = "built without zimg"

// VMAFColorimetryError is libvmaf's refusal of the colours a picture declares (see
// vmafColorimetryMarker): the picture libvmaf names (reference or distorted), the properties it
// calls unspecified, as it names them (range, primaries, trc, matrix), and its line.
type VMAFColorimetryError struct {
	Picture     string
	Unspecified []string
	Line        string
}

// Error returns libvmaf's line.
func (e *VMAFColorimetryError) Error() string {
	return fmt.Sprintf("%s: libvmaf says %q", ErrVMAFColorimetry, e.Line)
}

// Is makes a *VMAFColorimetryError an ErrVMAFColorimetry.
func (e *VMAFColorimetryError) Is(target error) bool {
	return target == ErrVMAFColorimetry
}

// vmafColorimetryRefusal returns libvmaf's refusal of the colours in ffmpeg's error output, nil when
// it holds none.
func vmafColorimetryRefusal(output string) *VMAFColorimetryError {
	line := markerLine(output, vmafColorimetryMarker)
	if line == "" {
		return nil
	}
	refusal := &VMAFColorimetryError{Line: line}
	if match := vmafColorimetryRe.FindStringSubmatch(line); match != nil {
		refusal.Picture, refusal.Unspecified = match[1], strings.Fields(match[2])
	}
	return refusal
}

// markerLine returns the line of ffmpeg's error output holding marker, trimmed, empty when there is
// none.
func markerLine(output, marker string) string {
	for line := range strings.Lines(output) {
		if strings.Contains(line, marker) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// vmafProbeFailure is the error of a probe ffmpeg failed, or whose report could not be used, with
// ffmpeg's error output, which VMAFHDRModelError quotes a line of.
type vmafProbeFailure struct {
	err    error
	output string
}

func (e *vmafProbeFailure) Error() string { return e.err.Error() }
func (e *vmafProbeFailure) Unwrap() error { return e.err }

// vmafErrorPrefix starts the lines libvmaf prints as errors (see VMAFHDRModelError).
const vmafErrorPrefix = "libvmaf ERROR"

// vmafHDRNeeds is what the HDR models need of ffmpeg, said when its libvmaf can not run them (see
// VMAFHDRModelError): libvmaf's master holds them since 2026-10-26 (in no tagged release, v3.2.1 the
// latest read), ffmpeg's master passes the colours of the frames to libvmaf from commit 58584087
// (2026-10-27) on (its release branches read, up to 9.1, do not), and libvmaf converts their pictures
// with zimg. It is said of HDR and SDR pictures, sources or files (see vmafHDRPictures).
func vmafHDRNeeds(pictures vmafHDRPictures) string {
	return fmt.Sprintf("HDR %[1]s need an ffmpeg built from its master from commit 58584087 (2026-10-27) on, whose libvmaf filter passes the frames' colours to a libvmaf carrying the HDR models, built with zimg; SDR %[1]s work with this ffmpeg",
		pictures.kind)
}

// vmafHDRPictures is what the probe of an HDR model stood for, in the sentence of
// VMAFHDRModelError: a source an encode is made of, or a file the vmaf command compares with another,
// which a message calling a source would name wrong.
type vmafHDRPictures struct {
	kind     string              // the pictures in the plural: "sources", "files"
	declares func(string) string // the colours refused, as declared by them
}

// vmafHDRSource and vmafHDRFile are the pictures of VMAFHDRModelError and VMAFHDRFileError.
var vmafHDRSource = vmafHDRPictures{kind: "sources", declares: func(refused string) string { return "this source's " + refused }}

func vmafHDRFile(file string) vmafHDRPictures {
	return vmafHDRPictures{kind: "files", declares: func(refused string) string { return "the " + refused + " " + file + " declares" }}
}

// vmafHDRError is what VMAFHDRModelError makes of a failed probe of an HDR model: its sentence, and
// the probe's error, which it wraps.
type vmafHDRError struct {
	sentence string
	err      error
}

func (e *vmafHDRError) Error() string { return e.sentence }
func (e *vmafHDRError) Unwrap() error { return e.err }

// vmafColorProperties are the properties libvmaf names in its refusal of a picture's colours (see
// vmafColorimetryMarker), with the words of sptenc's messages.
var vmafColorProperties = map[string]string{"range": "range", "primaries": "primaries", "trc": "transfer", "matrix": "matrix"}

// VMAFHDRModelError explains why the probe of an HDR model failed, from the error of VMAFProbe or
// VMAFCAMBIProbe run with its pictures declaring the colours tags (see VMAFProbeConfig.Colors):
//   - libvmaf does not know the model (ErrVMAFModelUnavailable): ffmpeg 9.0.2's libvmaf, as every
//     tagged release of libvmaf, has none of the HDR models;
//   - libvmaf calls every colour declared unspecified (ErrVMAFColorimetry): the libvmaf filter of
//     that ffmpeg does not pass them on, as no release branch of ffmpeg read up to 9.1 does;
//   - libvmaf calls some of them unspecified: libvmaf does not take those values (the smpte431
//     primaries, where it takes BT.709's, BT.2020's and smpte432, ffmpeg's master build of 2026-12);
//   - libvmaf was built without zimg (ErrVMAFWithoutZimg);
//   - anything else: the first line libvmaf printed as an error (see vmafErrorPrefix), the first
//     line of ffmpeg's error output when libvmaf printed none.
//
// The sentence does not name the model: the caller does. The error returned wraps the probe's. It
// speaks of the pictures as a source's (VMAFHDRFileError speaks of a file's).
//
// # WHY NOT FFMPEG'S LAST LINE
//
// ffmpeg ends a libvmaf pass that failed while it ran on lines of its own, the last one "Nothing was
// written into output file, because at least one of its streams received no packets." (its master
// build of 2026-12, N-130592, on the probes refused for the colours of their pictures, the 11th line
// of 11, libvmaf's the first), which says nothing of the cause; libvmaf's own line comes first. A pass whose
// filter libvmaf refuses before any picture prints no such line, and ffmpeg's first line names the
// cause ("problem during vmaf_use_features_from_model" for a model option libvmaf refuses, where the
// last one is "Error : Invalid argument").
func VMAFHDRModelError(tags VMAFColors, err error) error {
	return vmafHDRModelError(vmafHDRSource, tags, err)
}

// VMAFHDRFileError is VMAFHDRModelError for the pictures of a file compared with another, named file
// ("the reference", "the distorted video"), rather than of a source: "libvmaf does not take the
// transfer (arib-std-b67) the distorted video declares", "HDR files need an ffmpeg …; SDR files work
// with this ffmpeg".
func VMAFHDRFileError(file string, tags VMAFColors, err error) error {
	return vmafHDRModelError(vmafHDRFile(file), tags, err)
}

func vmafHDRModelError(pictures vmafHDRPictures, tags VMAFColors, err error) error {
	var sentence string
	var colorimetry *VMAFColorimetryError
	switch {
	case errors.Is(err, ErrVMAFModelUnavailable):
		sentence = "this ffmpeg's libvmaf has no HDR model: " + vmafHDRNeeds(pictures)
	case errors.Is(err, ErrVMAFWithoutZimg):
		sentence = "this ffmpeg's libvmaf was built without zimg, which the HDR models need"
	case errors.As(err, &colorimetry):
		// the values declared that libvmaf calls unspecified, in the order of its line
		declared := map[string]string{"range": tags.Range, "primaries": tags.Primaries, "transfer": tags.Transfer, "matrix": tags.Matrix}
		var refused []string
		for _, property := range colorimetry.Unspecified {
			if name := vmafColorProperties[property]; declared[name] != "" {
				refused = append(refused, fmt.Sprintf("%s (%s)", name, declared[name]))
			}
		}
		nbDeclared := 0
		for _, value := range declared {
			if value != "" {
				nbDeclared++
			}
		}
		switch {
		case len(refused) > 0 && len(refused) == nbDeclared:
			// nothing declared reached libvmaf
			sentence = "this ffmpeg's libvmaf filter does not pass the frames' colours to libvmaf: " + vmafHDRNeeds(pictures)
		case len(refused) > 0:
			sentence = fmt.Sprintf("libvmaf does not take %s, which the HDR model converts its pictures from",
				pictures.declares(strings.Join(refused, " and ")))
		default:
			sentence = fmt.Sprintf("libvmaf can not run the HDR model on pictures declaring %+v: %s", tags, colorimetry.Line)
		}
	default:
		output := err.Error()
		var failure *vmafProbeFailure
		if errors.As(err, &failure) && strings.TrimSpace(failure.output) != "" {
			output = failure.output
		}
		line := markerLine(output, vmafErrorPrefix)
		if line == "" {
			line, _, _ = strings.Cut(strings.TrimSpace(output), "\n")
			line = strings.TrimSpace(line)
		}
		sentence = "libvmaf can not run the HDR model: " + line
	}
	return &vmafHDRError{sentence: sentence, err: err}
}

// Probe pictures: 1080p unless told otherwise, the resolution the models are made for (smaller
// pictures are not scored by every model, see VMAFProbeConfig), and the fewest frames a report
// can be built from.
const (
	vmafProbeWidth    = 1920
	vmafProbeHeight   = 1080
	vmafProbeFrames   = 2
	vmafProbeFileMask = "sptenc-vmaf-probe-*.json"
)

// vmafModelUnavailableMarker is what ffmpeg prints when libvmaf can not load a model by its
// version name.
const vmafModelUnavailableMarker = "could not load libvmaf model with version"

// vmafProbePictures returns the lavfi source of the pictures of a probe: ffmpeg's testsrc2.
func vmafProbePictures(width, height int) string {
	return fmt.Sprintf("testsrc2=size=%dx%d:rate=%d:duration=1", width, height, vmafProbeFrames)
}

// vmafProbeBandedPictures is the lavfi source of banded probe pictures: the dark gradient of
// BENCHMARKS.md, one 10-bit code every 12 pixels from 64, in 1080p. The CAMBI of the v1.0.16
// models rates it 6.65, where testsrc2 rates 0.03 to 0.05: a clip to 0 is seen to take on it (see
// VMAFCAMBIProbe).
var vmafProbeBandedPictures = fmt.Sprintf(
	"color=black:size=%dx%d:rate=%d:duration=1,format=yuv420p10le,geq=lum='64+floor(X/12)':cb=512:cr=512",
	vmafProbeWidth, vmafProbeHeight, vmafProbeFrames)

// VMAFProbeConfig holds the parameters of a libvmaf probe.
type VMAFProbeConfig struct {
	Model      VMAFModel    // Model to load.
	ModelCAMBI bool         // Whether the model feeds on CAMBI (see VMAFCAMBIProbe).
	Measures   VMAFMeasures // What the pass measures: the probe runs the very pass a run uses.
	// Size of the probe pictures, 1920x1080 when zero. libvmaf's minimum depends on the model, on
	// the aspect ratio and on the pass, which a fixed floor can not follow: probing with the size of
	// the source and the passes of the run tells, whatever the model and the libvmaf version, where
	// libvmaf refuses a size itself. CAMBI, in the models and in the banding feature alike, refuses
	// pictures under 216 pixels on both sides, and a window of 67 pixels or more (libvmaf's
	// src/feature/cambi.c): ffmpeg exits successfully, with no report or a report without the
	// metric, which the probe turns into an error (a v0 model scores 215x160, the banding feature
	// beside it reports nothing). Two cases are not refusals, and what libvmaf 3.2.1 does there
	// depends on its build (a crash, or a complete report: see BENCHMARKS.md, Minimum picture
	// sizes), so the probe refuses them itself:
	//   - a pass computing CAMBI on pictures its window does not fit (see cambiWindow): refused
	//     with ErrVMAFCAMBIWindow before ffmpeg is started (1920x160 with the v1 models or the
	//     banding feature, where 1864x160 fits);
	//   - pictures too small for SpEED, the chroma feature of the v1 models, which libvmaf says
	//     before it reads outside them (see vmafTooSmallMarker): refused with
	//     ErrVMAFPicturesTooSmall, whatever ffmpeg's exit status and report (216x159 with the 1080p
	//     and 4K models of VMAFModels, 472x265 with the phone ones, 564x317 with the 4K at 3 picture
	//     heights ones). Where libvmaf does not print its line, the probe judges by ffmpeg's exit
	//     status and the report.
	Width, Height int
	// HDRModel tells that the model is an HDR one, which converts the pictures from the colours they
	// declare (see VMAFComputeConfig.HDRModel); a model sptenc knows to be one (see VMAFModel.IsHDR) is
	// taken for one whatever this says. Its pass must not measure the banding (see
	// vmafPass.validate), pictures libvmaf refuses to scale to its display are refused with
	// ErrVMAFDisplayLimit, and CAMBI's window is also checked at its display (see
	// vmafPass.pictureSizeErrors).
	HDRModel bool
	// BandingPQ makes the banding feature read the pictures with the PQ transfer (see
	// VMAFComputeConfig.BandingPQ).
	BandingPQ bool
	// Colors are what the probe's pictures declare, nothing when empty: the colours of the source,
	// its range included, so that a declaration libvmaf refuses is refused before any long step (an
	// HDR model refuses pictures declaring no primaries, transfer or matrix, and libvmaf does not take
	// every value, see VMAFHDRModelError). A missing range is declared limited, the range a picture
	// declaring none is read in. Nothing is required of them, whatever the model: what pictures a
	// model takes is libvmaf's to tell, and a probe of pictures declaring nothing is how a model
	// refusing them is told apart (see ErrVMAFColorimetry).
	Colors    VMAFColors
	ReportDir string           // Directory the JSON report of the probe is written to (and removed from).
	Debug     func(msg string) // Optional debug logger.
}

// VMAFProbe checks that the libvmaf of ffmpeg can run a pass on pictures of a given size, and
// returns the libvmaf version. It runs libvmaf for real on two synthetic frames generated by
// ffmpeg itself (no file needed), scored against themselves. Success is a report on disk holding
// every metric of the pass for every frame: the exit code of ffmpeg is not to be trusted,
// libvmaf errors have been seen leaving it at zero with no report written, or an incomplete one.
// A model libvmaf does not know is reported with ErrVMAFModelUnavailable, pictures CAMBI's window
// does not fit with ErrVMAFCAMBIWindow, pictures libvmaf refuses to scale to the display of an HDR
// model with ErrVMAFDisplayLimit, pictures libvmaf says are too small with
// ErrVMAFPicturesTooSmall (see VMAFProbeConfig.Width), colours libvmaf refuses with
// ErrVMAFColorimetry and a libvmaf built without zimg with ErrVMAFWithoutZimg (see
// VMAFHDRModelError).
func VMAFProbe(ctx context.Context, config VMAFProbeConfig) (libvmafVersion string, err error) {
	pass := vmafPass{model: config.Model, modelCAMBI: config.ModelCAMBI, measures: config.Measures,
		hdrModel: config.HDRModel || config.Model.IsHDR(), bandingPQ: config.BandingPQ}
	if err = pass.validate(); err != nil {
		return
	}
	var tags VMAFColors
	if tags, err = vmafProbeTags(config.Colors); err != nil {
		return
	}
	if config.Width == 0 || config.Height == 0 {
		config.Width, config.Height = vmafProbeWidth, vmafProbeHeight
	}
	// what libvmaf does with such pictures depends on its build, or libvmaf refuses them with its
	// reason: refused without running it
	if err = pass.pictureSizeErrors(config.Width, config.Height); err != nil {
		return
	}
	report, err := runVMAFProbe(ctx, vmafProbePictures(config.Width, config.Height), pass, tags, config.ReportDir, config.Debug)
	if err != nil {
		return
	}
	if libvmafVersion = report.Version; libvmafVersion == "" {
		libvmafVersion = "unknown"
	}
	return
}

// ErrVMAFCAMBIClip is returned by VMAFCAMBIProbe when libvmaf does not clip the CAMBI of a model
// feeding on it: its fidelity score can not be computed.
var ErrVMAFCAMBIClip = errors.New("libvmaf does not clip the CAMBI of this model")

// VMAFCAMBIProbeConfig holds the parameters of VMAFCAMBIProbe.
type VMAFCAMBIProbeConfig struct {
	Model VMAFModel // Model to load.
	// Colors are what the probe's pictures declare, as VMAFProbeConfig.Colors: an HDR model refuses
	// pictures declaring none.
	Colors    VMAFColors
	ReportDir string           // Directory the JSON reports of the probe are written to (and removed from).
	Debug     func(msg string) // Optional debug logger.
}

// VMAFCAMBIProbe tells whether a model feeds on CAMBI, and checks that libvmaf clips it for the
// fidelity score (see VMAFScore). Everything that depends on the model having CAMBI follows this
// answer: the pass of each score, whether the CAMBI gate is on by default, what is printed,
// tagged and cached.
//
// # WHY THE REPORT, NOT FFMPEG'S SUCCESS
//
// A model without CAMBI (the v0 ones) takes the clip without a word (see cambiClipParam): ffmpeg
// succeeds either way. What tells is the report: a model feeding on CAMBI reports its CAMBI
// feature, one without reports none.
//
// # WHY TWO PASSES ON A BANDED PICTURE
//
// The model is run as is, then clipped. As is, its CAMBI feature is in the report or not, which
// is the answer. Clipped, the feature is still reported, all zeros: that proves the clip took
// only if the same picture rates above zero as is, hence the banded gradient of
// vmafProbeBandedPictures (6.65 for the v1.0.16 models, where testsrc2 rates 0.03 to 0.05, too
// close to 0 to count on for another model). The first pass fails on a model libvmaf does not know
// (ErrVMAFModelUnavailable), the second on a clip that does not take (ErrVMAFCAMBIClip).
//
// An HDR model is probed on the banded gradient declaring the colours of the source (see
// VMAFCAMBIProbeConfig.Colors): the HDR models of libvmaf's master build of 2026-12 rate it 6.58719
// (hdr_vmaf_v1.1.8_3d0h) and 5.738089 (hdr_vmaf_v1.1.8_1d5h_2160) as is, 0 clipped, declaring
// BT.2020's primaries, the PQ transfer, BT.2020's matrix and the limited range.
func VMAFCAMBIProbe(ctx context.Context, config VMAFCAMBIProbeConfig) (modelCAMBI bool, err error) {
	asIs, clipped := vmafCAMBIProbePasses(config.Model)
	if err = asIs.validate(); err != nil {
		return
	}
	var tags VMAFColors
	if tags, err = vmafProbeTags(config.Colors); err != nil {
		return
	}
	report, err := runVMAFProbe(ctx, vmafProbeBandedPictures, asIs, tags, config.ReportDir, config.Debug)
	if err != nil {
		return
	}
	if len(report.modelCAMBIKeys) == 0 {
		return false, nil
	}
	for _, key := range report.modelCAMBIKeys {
		if report.pooledCAMBIMax[key] <= 0 {
			err = fmt.Errorf("can not tell whether libvmaf clips the CAMBI of %s: its %s rates the banded probe pictures %v",
				config.Model, key, report.pooledCAMBIMax[key])
			return
		}
	}
	if report, err = runVMAFProbe(ctx, vmafProbeBandedPictures, clipped, tags, config.ReportDir, config.Debug); err != nil {
		return
	}
	if len(report.modelCAMBIKeys) == 0 {
		err = fmt.Errorf("%w %s: no CAMBI feature reported once clipped", ErrVMAFCAMBIClip, config.Model)
		return
	}
	for _, key := range report.modelCAMBIKeys {
		if report.pooledCAMBIMax[key] != 0 {
			err = fmt.Errorf("%w %s: its %s still rates the banded probe pictures %v",
				ErrVMAFCAMBIClip, config.Model, key, report.pooledCAMBIMax[key])
			return
		}
	}
	return true, nil
}

// vmafProbeTags returns what the pictures of a probe declare (see VMAFProbeConfig.Colors): nothing when
// colors is empty, colors otherwise, in limited range when they declare none.
func vmafProbeTags(colors VMAFColors) (tags VMAFColors, err error) {
	if colors == (VMAFColors{}) {
		return
	}
	if err = colors.validate(); err != nil {
		return
	}
	return colors.probeTags(), nil
}

// vmafCAMBIProbePasses returns the two passes of VMAFCAMBIProbe: the model as is, not known to feed
// on CAMBI, for its original score, then clipped, as a model feeding on CAMBI, for its fidelity.
func vmafCAMBIProbePasses(model VMAFModel) (asIs, clipped vmafPass) {
	asIs = vmafPass{model: model, measures: VMAFMeasures{Original: true}, hdrModel: model.IsHDR()}
	clipped = vmafPass{model: model, modelCAMBI: true, measures: VMAFMeasures{Fidelity: true}, hdrModel: model.IsHDR()}
	return
}

// runVMAFProbe runs a pass on two frames of a lavfi source scored against themselves, declaring the
// colours tags (none when empty), and returns its report: see VMAFProbe.
func runVMAFProbe(ctx context.Context, pictures string, pass vmafPass, tags VMAFColors, reportDir string, debug func(string)) (
	report VMAFReport, err error) {
	// Report file, unique in case of concurrent probes
	reportFd, err := os.CreateTemp(reportDir, vmafProbeFileMask)
	if err != nil {
		err = fmt.Errorf("failed to create the probe report file: %w", err)
		return
	}
	reportPath := reportFd.Name()
	reportFd.Close()
	defer os.Remove(reportPath)
	// One generated stream split in two: the distorted side is the reference itself
	args := []string{
		"-loglevel", "error", "-nostats", "-nostdin", "-y",
		"-f", "lavfi", "-i", pictures,
		"-filter_complex", vmafProbeGraphTagged(pass, tags, reportPath),
		"-f", "null", "-",
	}
	if debug != nil {
		debug(fmt.Sprintf("Probe libvmaf with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	output := strings.TrimSpace(stderr.String())
	if strings.Contains(output, vmafModelUnavailableMarker) {
		err = fmt.Errorf("%w: %s", ErrVMAFModelUnavailable, output)
		return
	}
	// libvmaf's words on the colours, before ffmpeg's exit status: the HDR models need them (see
	// VMAFHDRModelError)
	if line := markerLine(output, vmafWithoutZimgMarker); line != "" {
		err = fmt.Errorf("%w: libvmaf says %q", ErrVMAFWithoutZimg, line)
		return
	}
	if refusal := vmafColorimetryRefusal(output); refusal != nil {
		err = refusal
		return
	}
	// libvmaf's refusal to scale the pictures to the display of an HDR model, which sptenc's own
	// arithmetic refuses before ffmpeg starts (see vmafDisplayLimit): its words where that
	// arithmetic would differ from it
	if line := vmafDisplayLimitLine(output); line != "" {
		err = fmt.Errorf("%w %s: libvmaf says %q", ErrVMAFDisplayLimit, pass.model, line)
		return
	}
	// libvmaf's word, before ffmpeg's exit status and the report: past that line, both are those of
	// reads outside the pictures (see vmafTooSmallMarker)
	if line := vmafTooSmallLine(output); line != "" {
		err = fmt.Errorf("%w %s: libvmaf says %q", ErrVMAFPicturesTooSmall, pass.model, line)
		if runErr != nil {
			err = fmt.Errorf("%w (%s: %w)", err, FFMPEGBinary, runErr)
		}
		return
	}
	if runErr != nil {
		err = &vmafProbeFailure{output: output,
			err: fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, runErr, output, getPrintableCMDLine(FFMPEGBinary, args))}
		return
	}
	// Parse the report
	if report, err = readVMAFReport(reportPath, pass); err != nil {
		err = &vmafProbeFailure{output: output,
			err: fmt.Errorf("libvmaf did not produce a usable report with model %s: %w\n%s", pass.model, err, output)}
		return
	}
	if len(report.Frames) != vmafProbeFrames {
		err = fmt.Errorf("libvmaf scored %d frames out of %d with model %s\n%s", len(report.Frames), vmafProbeFrames, pass.model, output)
		return
	}
	return
}

// vmafProbeGraph returns the filter graph of a probe on pictures declaring no colours: the generated
// stream of its single input split in two, the distorted side being the reference itself, then the
// libvmaf filter of the pass, on one thread.
func vmafProbeGraph(pass vmafPass, reportPath string) string {
	return vmafProbeGraphTagged(pass, VMAFColors{}, reportPath)
}

// vmafProbeGraphTagged returns the filter graph of a probe whose pictures declare the colours tags
// before they are split, as vmafProbeGraph's otherwise.
func vmafProbeGraphTagged(pass vmafPass, tags VMAFColors, reportPath string) string {
	pictures := "format=yuv420p10le"
	if declared := tags.setparams(); declared != "" {
		pictures += "," + declared
	}
	return "[0:V:0]" + pictures + ",split[distorted][reference];[distorted][reference]" + pass.filter(reportPath, 1)
}

/*
 * Compute
 */

// VMAFComputeConfig holds the parameters for a VMAF computation.
type VMAFComputeConfig struct {
	// Input
	ReferencePath  string // Path to the reference (original) video.
	DistortedPath  string // Path to the distorted (encoded) video.
	InputFrameRate string // Frame rate of the input videos (e.g. "24" or "24000/1001").
	// NbFrames is the number of frames of each input, counted by the caller: the report must hold
	// as many (see WHY THE NUMBER OF FRAMES IS CHECKED in VMAFCompute). Required.
	NbFrames int
	// ReferenceRGBToYUV and DistortedRGBToYUV are the matrices an RGB input is converted with (see
	// YUVMatrix), empty for a YUV one: the encodes of an RGB source are scored against the very
	// pictures of its master. Left to ffmpeg, an RGB input was converted with the matrix the other
	// one declares, and with BT.601 when it declares none. An RGB input must be given one: once
	// both inputs declare the same matrix (see vmafSameMatrix), ffmpeg would convert it with
	// BT.601's.
	ReferenceRGBToYUV YUVMatrix
	DistortedRGBToYUV YUVMatrix
	// ReferenceGrayRange and DistortedGrayRange are the ranges of the gray inputs the caller has read
	// (see ReadGrayRange): empty, that of a gray input is read here, once for the computation. A caller
	// scoring the same reference again and again gives it.
	ReferenceGrayRange GrayRange
	DistortedGrayRange GrayRange
	// SubsampleChromaLocation is the chroma location an input sptenc subsamples itself is sited at:
	// an RGB input converted to YUV (ReferenceRGBToYUV, DistortedRGBToYUV) and a full chroma
	// reference brought to a 4:2:0 distorted video, the left when empty, where the master of such a
	// source sites it (see FullChromaToMasterFilter), so that encode leaves it empty. The vmaf command
	// gives the location the other file declares (see its planVMAFColors): both inputs are relabelled
	// with the same location before libvmaf (see vmafSameChromaLocation), and an RGB reference
	// subsampled on the left against a file sited in the center scored a minimum of 99.620606 against
	// its own conversion, 100 subsampled in the center, with ffmpeg 9.0.2 and its master build of
	// 2026-12 alike. One of chromaLocations.
	SubsampleChromaLocation string
	// ReferenceColorFilter brings the reference to the colors the distorted video declares (see
	// ColorConversionFilter), applied once it is YUV: empty for none, as the encodes of sptenc
	// declare the colors of their master.
	ReferenceColorFilter string
	// VMAF generation
	ReportPath string       // Path where the JSON VMAF report will be written.
	Model      VMAFModel    // Model to score with (see SelectVMAFModel).
	ModelCAMBI bool         // Whether the model feeds on CAMBI (see VMAFCAMBIProbe).
	Measures   VMAFMeasures // What the pass measures.
	// HDRModel tells that the model is an HDR one, which has libvmaf convert both pictures from the
	// colours they declare (see VMAFColors); a model sptenc knows to be one (see VMAFModel.IsHDR) is
	// taken for one whatever this says. Its computation measures the banding in a pass of its own
	// (see WHY TWO PASSES WITH AN HDR MODEL in VMAFCompute), its inputs must be given a Relabel,
	// pictures libvmaf refuses to scale to its display are refused with ErrVMAFDisplayLimit, and
	// CAMBI's window is also checked at its display (see vmafPass.pictureSizeErrors).
	HDRModel bool
	// BandingPQ makes the banding feature read the pictures with the PQ transfer (see
	// bandingPQParam), for pictures coded with it, whatever the model scoring them.
	BandingPQ bool
	// Relabel is the primaries, transfer and matrix both inputs declare last before libvmaf instead
	// of having their matrix relabelled unspecified (see vmafSameMatrix), nothing when empty, all
	// three required when the model is an HDR one: an HDR model converts both pictures from what
	// they declare, and refuses pictures declaring none (see VMAFColors). The encodes of a source
	// are scored declaring the source's colours, as their master is, what they declare themselves
	// being a label on its very pictures. Each input keeps its own range (see VMAFRelabel, and
	// vmafRelabel for an input declaring none).
	Relabel VMAFRelabel
	// DistortedRelabel, when set, is what the distorted video declares last before libvmaf instead of
	// Relabel, which the reference alone then declares, all three required when the model is an HDR
	// one: two files from anywhere, each scored from the colours it declares (the vmaf command, see
	// its planVMAFColors), where the encodes of a source declare the source's.
	DistortedRelabel VMAFRelabel
	// Hardware decode
	HWDecoderConfig
	// ReferenceInSoftware decodes the reference in software whatever HWDecoderConfig asks for: a merge
	// of files encoded with different settings (see WHY THE REFERENCE IS DECODED IN SOFTWARE WHERE THE
	// CODEC HEADERS DIFFER).
	ReferenceInSoftware bool
	// Reporting
	Debug             func(msg string)          // Optional debug logger.
	RuntimeError      func(err error)           // Optional callback for non-fatal runtime errors.
	FFMPEGStatsReport func(stats ProgressStats) // Optional callback for FFmpeg progress updates.
}

// VMAFCompute runs FFmpeg with libvmaf to compare a distorted video against its
// reference and returns the parsed VMAF report. The context can be used to cancel
// the long-running ffmpeg process.
// A gray input in limited range is scored with its own levels (see LimitedGrayToMasterFilter), which an
// encoder function given such a file does not keep: the encode of its master is what scores against it.
//
// # WHY THE REFERENCE IS DECODED IN SOFTWARE WHERE THE CODEC HEADERS DIFFER
//
// The merge of H.264 files whose parameter sets differ, each keyframe carrying its own, decodes right
// in software. NVDEC keeps as many surfaces as the first file's reference frames ask for, and fails
// on a later file asking for more: 36 frames of libx264 with 1 reference frame and no B-frames, then
// 36 with 8, came out as 62 frames of 72, on "No decoder surfaces left", and encode, given such
// segments with hevc_nvenc, failed at the frame count of their merge, once its search was done. The
// two files alone decode right. The files of one merge are the only streams changing so: every other
// reference is decoded as HWDecoderConfig asks.
//
// # WHY ONE FILTER GRAPH FOR EVERY FRAME
//
// When the properties of the decoded frames of an input change mid-stream (a colour description
// appearing after the first frames, as on DVDs), ffmpeg rebuilds the filter graph by default. The
// rebuilt graph starts over: libvmaf restarts and overwrites its report, setpts takes a new
// STARTPTS, and nothing fails. Measured with ffmpeg 9.0.1 on an H.264 source of 38 frames whose
// colour description (BT.709, limited range) appears at frame 14, against an x264 encode (QP 30) of
// its master: the report held 24 frames, fidelity 99.007 where its master as the reference scores
// 99.367 over the 38; decoded by VideoToolbox, 24 frames and 17.753. Every pass on such a source
// would score it that way.
//
// -reinit_filter 0 keeps the graph the first frame built for every frame: decoded in software, the
// 38 frames score as against the master, frame by frame. One graph has a cost of its own: a
// conversion in it is set up for the properties of the first frame, and converts every frame
// declaring others into them. Decoded by VideoToolbox, the repack of its pictures (see
// softwarePixelFormat) converted the frames after the change from BT.709 into the unspecified matrix
// of the first ones (BT.601's coefficients): they scored 64.9 to 79.9 instead of 97.6 to 100. So the
// matrix of every frame is relabelled first (vmafSameMatrix), before any conversion, as it is at the
// end anyway: the scores and the banding are then those of the master as the reference, frame by
// frame, with software and VideoToolbox decoding, and those of the same source without the change
// on the distorted side. A colour description changing its primaries or transfer alone is scored
// so too (no conversion of the graph reads them). Without a change, the scores and the banding are
// those of the graph without -reinit_filter 0 and the relabelling, frame by frame, decoded in
// software and with -hwaccel videotoolbox: MPEG-2 and H.264 BT.709, H.264 full range, HEVC 10 bits
// BT.2020, H.264 full range 4:4:4 and HEVC 4:4:4 10 bits against 4:2:0 encodes (each of them as the
// reference and as the distorted video), RGB FFV1 and PNG references.
//
// # WHY A CHANGE OF SIZE, PIXEL FORMAT, RANGE OR MATRIX IS AN ERROR
//
// The master converts such a change into the properties of its first frame (its graph is rebuilt,
// its encoder is not: ffmpeg converts the output of the rebuilt graph into the matrix and range of
// the encoder, 8-bit and 10-bit sources alike), which the single graph of the pass does only when a
// conversion happens to be in it, for its own reasons. Measured on the same kind of H.264 sources,
// scored against an encode of their master, both made as encode makes them (master decoded as the
// pass decodes the source):
//   - a matrix changing from BT.601 to BT.709: the master holds the frames after the change
//     converted into BT.601 (up to 109 10-bit codes from the decoded pictures), the pass compares
//     them with the decoded pictures: 92.058 instead of 99.981, the 24 frames up to 12.3 off
//     (VideoToolbox: 92.058 instead of 99.471; not relabelled, the repack converts them another
//     way, up to 0.84 off). From BT.709 to none: 86.486 instead of 100;
//   - a range changing to full: right in software on an 8-bit source, whose conversion to the 10
//     bits of the encode brings the frames to the first one's range, up to 0.73 off with
//     VideoToolbox; on a 10-bit source, nothing converts them: 74.753 instead of 99.896;
//   - a picture size changing from 320x240 to 352x288: right in software on an 8-bit source, up to
//     0.017 off with VideoToolbox; on a 10-bit source, libvmaf fails reading the pictures;
//   - a pixel format changing: 4:2:0 to 4:2:2 was right, 8 to 10 bits up to 0.004 off with
//     VideoToolbox, and 10 to 8 bits lost the CAMBI of the source from the change on, libvmaf
//     refusing its values.
//
// So a frame of another picture size, pixel format or range than the first one (a missing range
// read as limited), or of another matrix where the first one declares one, fails the pass, on
// either input (see vmafFrameChange). BT.601's two labels are the exception: smpte170m and bt470bg
// name the same coefficients, and MPEG-2, 8-bit and 10-bit H.264 sources switching from one to the
// other at frame 14 of 38 gave a master holding the pictures of each part decoded on its own, on
// every frame (MPEG-2 from smpte170m to bt470bg, H.264 either way), and with the refusal bypassed,
// the same scores as their master as the reference, and as the source without the switch as the
// distorted video, frame by frame (either way), in software and with VideoToolbox (8-bit H.264): a
// switch between them is accepted.
//
// ffmpeg logs such a frame at the warning level when it reaches the graph, the first frame of each
// change, but the pass runs at the error level: libvmaf takes ffmpeg's level for its own messages,
// written to the standard error without a level prefix, and at the warning level it printed about
// 3,900 lines over the 28 passes on the sources without a change. The warnings are written to a
// report file of their own instead (FFREPORT), read once ffmpeg is done: the standard error output
// is unchanged.
//
// # WHY THE NUMBER OF FRAMES IS CHECKED
//
// A score proves a quality floor only if the report holds every frame compared, and neither ffmpeg's
// success nor libvmaf's says so: a rebuilt filter graph left a report of 24 frames out of 38, scored
// as if complete (see WHY ONE FILTER GRAPH FOR EVERY FRAME). Inputs of different lengths lengthen it
// instead: measured with ffmpeg 9.0.1 on FFV1 clips of 38 and 30 frames (testsrc2, 320x240, 24 fps),
// the report held 38 frames, either clip being the reference, the 8 frames after the end of the
// shorter one scoring 0 to 40.8 where the 30 before score 100. So the report must hold exactly the
// number of frames the caller counted in each input (NbFrames), which no default can stand for: a
// report of another length is an error, and no score is returned with it. The pass scores every
// frame it is fed (no n_subsample), so that number is the frame count. Inputs of different lengths
// pass the check when NbFrames is the count of the longer one: callers compare the counts of both
// inputs first.
//
// # WHY TWO PASSES WITH AN HDR MODEL
//
// An HDR model has libvmaf convert both pictures to ICtCp-PQ at the model's display size before any
// feature of the pass reads them, the banding feature included (libvmaf's picture.c and libvmaf.c,
// read in its master): beside the model, the banding is that of the converted pictures, which
// change with the model. A computation with an HDR model asked for a score and the banding (see
// VMAFComputeConfig.HDRModel) runs the scores in a first pass, with the model, then the banding in a
// second one, loading no model (see vmafPass.validate), its report written next to the first one
// (see vmafHDRBandingReportPath), and merges the two (see mergeVMAFReports). The second pass decodes
// both inputs again. Each pass reports its progress from its first frame: ProgressStats holds no
// total, so the caller's bar runs to its end once per pass, every number on it true.
func VMAFCompute(ctx context.Context, config VMAFComputeConfig) (stats VMAFReport, err error) {
	// Validate inputs
	if config.ReferencePath == "" {
		err = errors.New("reference path cannot be empty")
		return
	}
	if config.DistortedPath == "" {
		err = errors.New("distorted path cannot be empty")
		return
	}
	if config.ReportPath == "" {
		err = errors.New("report path cannot be empty")
		return
	}
	if config.InputFrameRate == "" {
		err = errors.New("input frame rate must be set")
		return
	}
	if config.NbFrames <= 0 {
		err = fmt.Errorf("the number of frames the VMAF report must hold must be set (got %d)", config.NbFrames)
		return
	}
	// the passes of the computation: one, or with an HDR model the scores then the banding (see WHY
	// TWO PASSES WITH AN HDR MODEL)
	pass := vmafPass{model: config.Model, modelCAMBI: config.ModelCAMBI, measures: config.Measures,
		hdrModel: config.HDRModel || config.Model.IsHDR(), bandingPQ: config.BandingPQ}
	passes := pass.split()
	distortedRelabel := config.Relabel
	if config.DistortedRelabel != (VMAFRelabel{}) {
		distortedRelabel = config.DistortedRelabel
	}
	if clipped, asIs := pass.models(); pass.hdrModel && (clipped || asIs) {
		if err = config.Relabel.colors().complete("relabel"); err == nil {
			err = distortedRelabel.colors().complete("relabel of the distorted video")
		}
	} else if err = config.Relabel.colors().validate(); err == nil {
		err = distortedRelabel.colors().validate()
	}
	if err != nil {
		return
	}
	for _, pass := range passes {
		if err = pass.validate(); err != nil {
			return
		}
	}
	if config.ReferenceRGBToYUV != "" && !config.ReferenceRGBToYUV.Valid() {
		err = fmt.Errorf("invalid matrix %q to convert the RGB reference to YUV with", config.ReferenceRGBToYUV)
		return
	}
	if config.DistortedRGBToYUV != "" && !config.DistortedRGBToYUV.Valid() {
		err = fmt.Errorf("invalid matrix %q to convert the RGB distorted video to YUV with", config.DistortedRGBToYUV)
		return
	}
	if config.SubsampleChromaLocation != "" && declaredChromaLocation(config.SubsampleChromaLocation) == "" {
		err = fmt.Errorf("invalid chroma location %q to subsample at", config.SubsampleChromaLocation)
		return
	}
	// Apply defaults
	if config.NVDevice == 0 {
		config.NVDevice = CUDADefaultDevice
	}
	if config.VAAPIDevice == "" {
		config.VAAPIDevice = VAAPIDefaultDevice
	}
	if config.D3D12Device == 0 {
		config.D3D12Device = D3D12VADefaultDevice
	}
	// The videos of the inputs, as a software decode gives them
	distortedVideo, referenceVideo := probeVideoStream(ctx, config.DistortedPath), probeVideoStream(ctx, config.ReferencePath)
	// Pictures CAMBI's window does not fit, and pictures libvmaf refuses to scale to the display of an
	// HDR model, are refused before libvmaf runs on them (see vmafPass.pictureSizeErrors), on either
	// input, in any pass, before the first one runs: ffmpeg refuses inputs of different
	// sizes itself. An input whose size can not be read is left to ffmpeg.
	for _, pass := range passes {
		for _, input := range []struct {
			name  string
			video *FFProbeBinaryStream
		}{{"distorted video", distortedVideo}, {"reference", referenceVideo}} {
			if input.video == nil || input.video.Width <= 0 || input.video.Height <= 0 {
				continue
			}
			if err = pass.pictureSizeErrors(input.video.Width, input.video.Height); err != nil {
				err = fmt.Errorf("the %s: %w", input.name, err)
				return
			}
		}
	}
	// Gray pictures in limited range, which ffmpeg would convert as full range ones on their way to
	// libvmaf (see LimitedGrayToMasterFilter), the source as the distorted video
	distortedGray, err := isLimitedGray(ctx, config.DistortedPath, distortedVideo, config.DistortedGrayRange, config.Debug)
	if err != nil {
		return
	}
	referenceGray, err := isLimitedGray(ctx, config.ReferencePath, referenceVideo, config.ReferenceGrayRange, config.Debug)
	if err != nil {
		return
	}
	// Hardware-accelerated decoding, when requested and when the codec allows it, the pictures handed
	// back in the pixel format of a software decode (see softwarePixelFormat)
	distortedHW := HWDecoderConfig{}
	referenceHW := HWDecoderConfig{}
	var distortedFormat, referenceFormat string
	if config.NVDec || config.VAAPIDec || config.D3D12Dec || config.VideoToolboxDec {
		distortedHW = SelectCompatibleDecoders(ctx, config.DistortedPath,
			config.NVDec, config.VAAPIDec, config.D3D12Dec, config.VideoToolboxDec,
			config.NVDevice, config.VAAPIDevice, config.D3D12Device,
		)
		if !config.ReferenceInSoftware {
			referenceHW = SelectCompatibleDecoders(ctx, config.ReferencePath,
				config.NVDec, config.VAAPIDec, config.D3D12Dec, config.VideoToolboxDec,
				config.NVDevice, config.VAAPIDevice, config.D3D12Device,
			)
		}
		distortedHW, distortedFormat = softwarePixelFormat(distortedHW, distortedVideo)
		referenceHW, referenceFormat = softwarePixelFormat(referenceHW, referenceVideo)
	}
	// A full chroma YUV reference against a 4:2:0 distorted video, a source against its encodes: its
	// chroma is subsampled as its master's is (see FullChromaToMasterFilter), into the format and the
	// range of the distorted video. A YUV reference subsampled otherwise (4:2:2) is brought to the
	// format of the distorted video before the chroma location is relabelled, as its encodes were
	// (see vmafSameChromaLocation)
	var referenceChroma string
	if config.ReferenceRGBToYUV == "" && !referenceGray && referenceVideo != nil && distortedVideo != nil && IsYUV420(distortedVideo.PixFmt) {
		switch {
		case IsFullChromaYUV(referenceVideo.PixFmt):
			referenceChroma = fmt.Sprintf("%s:out_range=%s,format=%s", fullChromaSubsampleFilter(config.SubsampleChromaLocation),
				declaredRange(distortedVideo), distortedVideo.PixFmt)
		case referenceVideo.PixFmt != "" && !IsYUV420(referenceVideo.PixFmt) && !IsRGBPixelFormat(referenceVideo.PixFmt):
			referenceChroma = "format=" + distortedVideo.PixFmt
		}
	}
	distorted := vmafInput{repack: distortedFormat, limitedGray: distortedGray, rgbToYUV: config.DistortedRGBToYUV, rgbChromaLocation: config.SubsampleChromaLocation}
	reference := vmafInput{repack: referenceFormat, limitedGray: referenceGray, rgbToYUV: config.ReferenceRGBToYUV, rgbChromaLocation: config.SubsampleChromaLocation,
		color: config.ReferenceColorFilter, chroma: referenceChroma}
	if distortedRelabel != (VMAFRelabel{}) {
		distorted.relabel = vmafRelabel(distortedRelabel, distortedVideo, distorted)
	}
	if config.Relabel != (VMAFRelabel{}) {
		reference.relabel = vmafRelabel(config.Relabel, referenceVideo, reference)
	}
	// Run the passes, each reporting its progress from its first frame (see WHY TWO PASSES WITH AN
	// HDR MODEL)
	reports := make([]VMAFReport, len(passes))
	for i, pass := range passes {
		reportPath := config.ReportPath
		if i > 0 {
			reportPath = vmafHDRBandingReportPath(config.ReportPath)
		}
		if reports[i], err = runVMAFCompute(ctx, config, distortedHW, referenceHW, distorted, reference, pass, reportPath); err != nil {
			return
		}
	}
	if len(reports) == 1 {
		stats = reports[0]
		return
	}
	stats, err = mergeVMAFReports(reports[0], reports[1])
	return
}

// vmafHDRBandingReportPath returns the path of the report of the banding pass of a computation with an
// HDR model (see VMAFCompute) whose report goes to reportPath: "_hdr_banding" before its extension,
// apart from the report of its scores and from the reports of the banding passes of the search
// (pipeline's "_banding.json").
func vmafHDRBandingReportPath(reportPath string) string {
	ext := filepath.Ext(reportPath)
	return strings.TrimSuffix(reportPath, ext) + "_hdr_banding" + ext
}

// mergeVMAFReports returns the report of a computation with an HDR model run in two passes (see VMAFCompute): the
// report of the scores, given the banding of the report of the banding, frame by frame and pooled.
// Each holds the frames of the computation, checked by its pass: two reports of different lengths
// are refused all the same, a frame missing from either leaving another frame's banding on a score.
func mergeVMAFReports(scores, banding VMAFReport) (merged VMAFReport, err error) {
	if !banding.HasBanding {
		err = errors.New("the report of the banding pass holds no banding")
		return
	}
	if len(scores.Frames) != len(banding.Frames) {
		err = fmt.Errorf("the VMAF report of the scores holds %d frames and the one of the banding %d", len(scores.Frames), len(banding.Frames))
		return
	}
	merged = scores
	merged.Frames = slices.Clone(scores.Frames)
	for i := range merged.Frames {
		merged.Frames[i].Banding = banding.Frames[i].Banding
	}
	merged.HasBanding = true
	merged.Pooled.Banding = banding.Pooled.Banding
	return
}

// vmafRelabel returns the colours an input of a computation is relabelled with before libvmaf (see
// VMAFComputeConfig.Relabel): the primaries, transfer and matrix of relabel, the input keeping the
// range it declares, declared limited when it declares none (video, nil when it could not be probed:
// left as it is), unless a filter of the input brings its pictures to a range of its own, which it
// declares (the conversion of RGB pictures, of limited range gray ones, of the colours, of a full chroma
// reference: see vmafInput).
//
// # WHY THE RANGE OF AN INPUT DECLARING NONE
//
// An HDR model refuses pictures declaring no range as it refuses pictures declaring no primaries
// ("unspecified: range", ffmpeg's master build of 2026-12, N-130592). A picture declaring none is
// read in limited range (see declaredRange): the blurred pictures of VMAFColors, relabelled with no
// range then with the limited range, scored 70.134606, as declaring the limited range themselves.
func vmafRelabel(relabel VMAFRelabel, video *FFProbeBinaryStream, input vmafInput) VMAFColors {
	colors := relabel.colors()
	if video != nil && video.ColorRange != "tv" && video.ColorRange != "pc" &&
		input.rgbToYUV == "" && !input.limitedGray && input.color == "" && input.chroma == "" {
		colors.Range = "tv"
	}
	return colors
}

// runVMAFCompute runs one pass of VMAFCompute, its inputs decoded as distortedHW and referenceHW tell
// and going through the filters of distorted and reference, and returns its report, read for the
// pass and holding the number of frames of config.
func runVMAFCompute(ctx context.Context, config VMAFComputeConfig, distortedHW, referenceHW HWDecoderConfig,
	distorted, reference vmafInput, pass vmafPass, reportPath string) (stats VMAFReport, err error) {
	// Build up ffmpeg args
	args := []string{
		"-loglevel", "error", "-nostats", "-progress", "pipe:1", "-stats_period",
		strconv.FormatFloat(float64(StatsPeriod)/float64(time.Second), 'f', -1, 64),
	}
	//// distorted file first
	args = appendHWAccelArgs(args, distortedHW)
	args = append(args,
		"-reinit_filter", "0", // libvmaf must not restart: see WHY ONE FILTER GRAPH FOR EVERY FRAME
		"-r", config.InputFrameRate,
		"-i", config.DistortedPath,
	)
	//// ref file
	args = appendHWAccelArgs(args, referenceHW)
	args = append(args,
		"-reinit_filter", "0", // libvmaf must not restart: see WHY ONE FILTER GRAPH FOR EVERY FRAME
		"-r", config.InputFrameRate,
		"-i", config.ReferencePath,
	)
	//// vmaf filter
	args = append(args, "-filter_complex", vmafComputeGraph(distorted, reference, pass, reportPath, NbThreadsToUse))
	//// no ffmpeg output, and no audio in it. The filter graph names the videos it reads, but
	// ffmpeg adds an audio stream of the inputs by itself to an output that takes one, and the
	// null output does: it was decoded to be thrown away. The vmaf command failed on a reference
	// whose audio can not be decoded (every packet of its AC-3 damaged), the audio decoder giving
	// up and ffmpeg with it, and the final VMAF of a pre-split directory printed that audio
	// timestamps did not increase, where its segments' audio met. Subtitles were never added
	// (checked on a source holding some).
	args = append(args, "-an", "-f", "null", "-")
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Compute VMAF with: %s", getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	//// ffmpeg's log of the frames whose properties are not the graph's, written to a file of its
	// own: see WHY A CHANGE OF SIZE, PIXEL FORMAT, RANGE OR MATRIX IS AN ERROR
	framesLog, err := os.CreateTemp(filepath.Dir(reportPath), vmafFramesLogFileMask)
	if err != nil {
		err = fmt.Errorf("failed to create the frames log file: %w", err)
		return
	}
	framesLogPath := framesLog.Name()
	framesLog.Close()
	defer os.Remove(framesLogPath)
	cmd.Env = append(os.Environ(), "FFREPORT=file="+ffreportPathEscaper.Replace(framesLogPath)+":level="+strconv.Itoa(ffreportLevelWarning))
	//// Prepare output handling
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stderr pipe: %w", err)
		return
	}
	// Start program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w\n%s", FFMPEGBinary, err, getPrintableCMDLine(FFMPEGBinary, args))
		return
	}
	// Start progress monitoring (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		standardProgress(stdoutPipe, config.FFMPEGStatsReport, config.RuntimeError)
	}()
	stderrDone := make(chan struct{})
	go func() {
		stderrForwarder(stderrPipe, config.RuntimeError)
		close(stderrDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", FFMPEGBinary, err))
	}
	<-progressDone
	<-stderrDone
	runErr := cmd.Wait()
	changeErr := vmafFramesChanges(framesLogPath)
	if runErr != nil {
		err = fmt.Errorf("error during %s execution: %w\n%s", FFMPEGBinary, runErr, getPrintableCMDLine(FFMPEGBinary, args))
		if changeErr != nil { // the cause: libvmaf can fail on such frames
			err = fmt.Errorf("%w (%w)", changeErr, err)
		}
		return
	}
	if changeErr != nil {
		err = changeErr
		return
	}
	// Parse report
	if stats, err = readVMAFReport(reportPath, pass); err != nil {
		return
	}
	// see WHY THE NUMBER OF FRAMES IS CHECKED
	if len(stats.Frames) != config.NbFrames {
		err = fmt.Errorf("the VMAF report holds %d frames instead of %d", len(stats.Frames), config.NbFrames)
		stats = VMAFReport{}
		return
	}
	return
}

// vmafInput is what the filter graph of a VMAFCompute pass does to one of its inputs before libvmaf,
// besides the relabelling of its matrix (see vmafInputFilters): each step is empty when the input
// needs none.
type vmafInput struct {
	repack string // the repack of a hardware decoded input (see softwarePixelFormat)
	// limitedGray tells that the input holds gray pictures in limited range, converted to YUV by a filter
	// of their own (see LimitedGrayToMasterFilter). Decoded by hardware, they are not repacked: brought
	// back to gray first, swscale would stretch the levels of the YUV a GPU gives.
	limitedGray bool
	rgbToYUV    YUVMatrix // the matrix an RGB input is converted with (see VMAFComputeConfig.ReferenceRGBToYUV)
	// rgbChromaLocation is where that conversion sites the chroma, the left when empty (see
	// VMAFComputeConfig.SubsampleChromaLocation)
	rgbChromaLocation string
	color             string // the conversion into the colors of the other input (see VMAFComputeConfig.ReferenceColorFilter)
	chroma            string // the subsampling of a full chroma reference (see FullChromaToMasterFilter)
	// relabel is what the input declares last, before libvmaf, when the computation is given a
	// relabel (see vmafRelabel): empty, its matrix is relabelled unspecified (see vmafSameMatrix).
	relabel VMAFColors
}

// vmafInputFilters returns the filters of one input of a VMAFCompute pass, in their order: its
// timestamps from 0, its matrix relabelled before any conversion (see WHY ONE FILTER GRAPH FOR EVERY
// FRAME in VMAFCompute), the repack of a hardware decode or the conversion of limited range gray pictures
// to YUV, the conversion of RGB ones, the conversion of the colors, the subsampling of the chroma, then the matrix relabelled again for
// libvmaf (see vmafSameMatrix), or the colours of its relabel when it is given one (see
// vmafRelabel): the relabel before any conversion stays the unspecified matrix, which an RGB
// conversion reads its matrix past.
func vmafInputFilters(input vmafInput) string {
	// relabelled before any conversion: see WHY ONE FILTER GRAPH FOR EVERY FRAME in VMAFCompute
	filters := "setpts=PTS-STARTPTS," + vmafSameMatrix
	if input.limitedGray {
		filters += "," + LimitedGrayToMasterFilter
	} else if input.repack != "" {
		filters += "," + input.repack
	}
	if input.rgbToYUV != "" {
		filters += "," + rgbToYUVFilterAt(input.rgbToYUV, input.rgbChromaLocation)
	}
	if input.color != "" {
		filters += "," + input.color
	}
	if input.chroma != "" {
		filters += "," + input.chroma
	}
	if relabel := input.relabel.setparams(); relabel != "" {
		return filters + "," + relabel + ":" + vmafSameChromaLocation
	}
	return filters + "," + vmafSameMatrix + ":" + vmafSameChromaLocation
}

// vmafComputeGraph returns the filter graph of a VMAFCompute pass: the distorted video (the first
// input) and the reference (the second) through their filters (see vmafInputFilters), then the
// libvmaf filter of the pass.
func vmafComputeGraph(distorted, reference vmafInput, pass vmafPass, reportPath string, threads int) string {
	// each input's first video stream that is not a cover, as every command reads a file (see
	// FFProbeStats.VideoTrackSkippingCovers): [0:v] took a cover listed before the video
	return "[0:V:0]" + vmafInputFilters(distorted) + "[distorted];[1:V:0]" + vmafInputFilters(reference) +
		"[reference];[distorted][reference]" + pass.filter(reportPath, threads)
}

// vmafSameMatrix gives both inputs of libvmaf the same matrix, an unspecified one, for ffmpeg not
// to convert either into the matrix of the other: VMAF compares the pictures as they are decoded.
//
// # WHY
//
// The libvmaf filter takes its two inputs in one pixel format, one range and one matrix, and ffmpeg
// converts an input declaring another matrix than the other's (libavfilter negotiates the matrix
// since ffmpeg 7.0). Two files of the very same pictures, one declaring BT.709 and the other no
// matrix (or BT.601's), scored a harmonic mean of fidelity of 77.3: ffmpeg converted the BT.709 one
// into the other's matrix, BT.601's coefficients either way (swscale computes an unspecified matrix
// with them). Relabelled, they score 100.
// The matrix a YUV file declares is a label on its pictures: no step of sptenc converts them into
// another matrix (the encodes are made of the very pictures of the master), and an encode or a file
// declaring another matrix, or none, does not hold other pictures for it. Converting it would score
// a conversion sptenc never made.
//
// # WHY NOT THE RANGE
//
// ffmpeg still converts an input to the range of the other: a full range source is converted to
// limited range when its master is written, and the final VMAF scores its encodes against it once
// brought to their range. The scores of a full range 4:4:4 source against its encode are the same,
// frame by frame, with and without the relabelling.
//
// # EDGE CASES
//
//   - An RGB input is converted to YUV first (see VMAFComputeConfig.ReferenceRGBToYUV): an RGB
//     picture needs a matrix to become YUV, and relabelled, the matrix ffmpeg would pick is the
//     unspecified one, BT.601's coefficients.
const vmafSameMatrix = "setparams=colorspace=unknown"

// vmafSameChromaLocation is the option of the setparams filter that gives both inputs of libvmaf
// the same chroma location, an unspecified one, right before libvmaf, with their matrix (see
// vmafSameMatrix) or the colours of their relabel (see vmafRelabel): VMAF compares the pictures as
// they are decoded, not the places their chroma is declared at.
//
// # WHY
//
// ffmpeg's master build of 2026-12 (N-130592) negotiates the chroma location between the filters
// of a graph, as it negotiates the matrix: an input of libvmaf declaring another location than the
// other's has a scale filter inserted before libvmaf ("auto-inserting filter 'auto_scale_0'" at
// -loglevel verbose), which resamples its chroma into the other's location. hevc_nvenc wrote no
// location into its encodes until its bitstream filter (see HEVCNVEncEncodeQP), so they decoded as
// left against a master declaring topleft: on 48 frames of 640x360 testsrc2 subsampled at topleft,
// an encode at QP 30 scored a harmonic mean of fidelity of 94.32 against its master, 95.38 with
// both inputs relabelled, which ffmpeg 9.0.2, which does not negotiate the location, scored as they
// were; the libx265 encode of the same master, declaring topleft, scored 97.86 either way. On 24
// frames of a 1080p clip sited topleft, encode with hevc_nvenc kept QP 32 where it keeps QP 33
// with the relabel (the output 18.5% larger), and on a PQ one ended as best effort at QP 0, a
// harmonic mean of 72.10, where it passes at QP 16 with the relabel. libvmaf itself reads no
// location: what is converted is a conversion sptenc never made, as for the matrix.
//
// # WHY AT THE END ALONE
//
// The matrix is relabelled first too (see WHY ONE FILTER GRAPH FOR EVERY FRAME), the location is
// not: a 4:2:2 reference against a 4:2:0 encode is converted to 4:2:0 in the graph, and that
// conversion must site the chroma where the encode's conversion did, from the place the reference
// declares (see VMAFCompute). Measured with the master build on a 4:2:2 clip declaring topleft and
// its libx265 encode: relabelled before the conversion, the reference scored a harmonic mean of
// 96.56 against the encode, where the reference converted as the encode was (ffmpeg's -pix_fmt
// conversion of the clip to yuv420p10le) scores 97.73; converted before the relabel, 97.73. A
// 4:2:0 input is not resampled by the graph, a full chroma or RGB one is subsampled by sptenc's own
// filters, which declare their location (see FullChromaToMasterFilter and RGBToYUVFilter), at the
// location the other input declares in the vmaf command (see
// VMAFComputeConfig.SubsampleChromaLocation). TestVMAFCompute422ReferenceSitedAsItsEncode holds the
// order: moved to the start, the relabel lowered the harmonic mean of a 4:2:2 clip against its
// libx265 encode from 97.015266 to 96.054881 with the master build.
//
// # EDGE CASES
//
//   - A chroma location appearing or changing mid-stream is not relabelled before the conversions
//     of the graph (the repack of a hardware decode, the conversion of a 4:2:2 reference): with one
//     graph for every frame (see WHY ONE FILTER GRAPH FOR EVERY FRAME), the master build might
//     resample the frames after the change into the location of the first ones (not run).
//   - A distorted video subsampled otherwise than 4:2:0 against a 4:2:0 reference (the vmaf
//     command alone) is converted by ffmpeg after the relabel, from and into the unspecified
//     location (not run).
const vmafSameChromaLocation = "chroma_location=unspecified"

const (
	// what ffmpeg logs when a frame does not have the properties the graph was built with
	// (-reinit_filter 0), the graph's first then the frame's, at the warning level for the first
	// frame of each change:
	//	[graph 0 input from stream 1:0 @ 0x78db02bcc0] filter context - w: 320 h: 240 fmt: 0 csp: unknown range: unknown alpha: unspecified, incoming frame - w: 352 h: 288 fmt: 0 csp: unknown range: unknown alpha: unspecified pts_time: 0.583333
	vmafGraphPropertiesMarker = "filter context - "
	vmafFramePropertiesMarker = "incoming frame - "
	vmafInputMarker           = "input from stream "
	// ffmpeg's report (FFREPORT) of a VMAF pass, written at the warning level (AV_LOG_WARNING)
	vmafFramesLogFileMask = "sptenc-vmaf-frames-*.log"
	ffreportLevelWarning  = 24
)

// ffreportPathEscaper escapes a file path for the file of FFREPORT: the value is read as an option
// value (\ ' and : are special), then % starts a template sequence (%% is a %).
var ffreportPathEscaper = strings.NewReplacer(
	`\`, `\\`,
	`'`, `\'`,
	`:`, `\:`,
	`%`, `%%`,
)

// vmafFramesChanges reads ffmpeg's report of a VMAF pass, written at the warning level, and returns
// the first change of the frames properties VMAF can not score (see vmafFrameChange). A report that
// can not be read is an error: a change could not be ruled out.
func vmafFramesChanges(path string) error {
	report, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read the frames log of the VMAF pass: %w", err)
	}
	for _, line := range strings.Split(string(report), "\n") {
		if strings.Contains(line, vmafGraphPropertiesMarker) && strings.Contains(line, vmafFramePropertiesMarker) {
			if err = vmafFrameChange(line); err != nil {
				return err
			}
		}
	}
	return nil
}

// vmafFrameChange returns an error when a line of ffmpeg reporting a frame whose properties are not
// the graph's (see vmafGraphPropertiesMarker) gives it another picture size, pixel format or range,
// or a matrix where the graph's first frame declared another one, or when it can not be read: see
// WHY A CHANGE OF SIZE, PIXEL FORMAT, RANGE OR MATRIX IS AN ERROR in VMAFCompute. A matrix appearing
// where the first frame declared none is not one, nor a change between BT.601's two labels.
func vmafFrameChange(line string) error {
	input := "an input"
	if _, after, found := strings.Cut(line, vmafInputMarker); found {
		switch index, _, _ := strings.Cut(after, ":"); index {
		case "0":
			input = "the distorted video"
		case "1":
			input = "the reference"
		}
	}
	_, after, _ := strings.Cut(line, vmafGraphPropertiesMarker)
	graphProperties, frameProperties, _ := strings.Cut(after, vmafFramePropertiesMarker)
	type properties struct{ size, format, matrix, colorRange string }
	read := func(text string) (p properties, ok bool) {
		var w, h string
		fields := strings.Fields(text)
		for i := 0; i+1 < len(fields); i++ {
			value := strings.TrimSuffix(fields[i+1], ",")
			switch fields[i] {
			case "w:":
				w = value
			case "h:":
				h = value
			case "fmt:":
				p.format = value
			case "csp:":
				p.matrix = value
			case "range:":
				p.colorRange = value
			}
		}
		p.size = w + "x" + h
		// ffmpeg reads a missing range as limited (see declaredRange)
		if p.colorRange == "unknown" {
			p.colorRange = "tv"
		}
		return p, w != "" && h != "" && p.format != "" && p.matrix != "" && p.colorRange != ""
	}
	graph, graphOK := read(graphProperties)
	frame, frameOK := read(frameProperties)
	if !graphOK || !frameOK {
		return fmt.Errorf("can not tell what changes mid-stream in %s, which VMAF may not score rightly: %s", input, line)
	}
	var change string
	switch {
	case graph.size != frame.size:
		change = "picture size (" + graph.size + " to " + frame.size + ")"
	case graph.format != frame.format:
		change = "pixel format (" + graph.format + " to " + frame.format + " in ffmpeg's numbering)"
	case graph.colorRange != frame.colorRange:
		change = "range (" + graph.colorRange + " to " + frame.colorRange + ")"
	case graph.matrix != "unknown" && graph.matrix != frame.matrix &&
		!((graph.matrix == "smpte170m" || graph.matrix == "bt470bg") && (frame.matrix == "smpte170m" || frame.matrix == "bt470bg")):
		change = "matrix (" + graph.matrix + " to " + frame.matrix + ")"
	default:
		return nil
	}
	return fmt.Errorf("%s changes its %s mid-stream, which VMAF can not score rightly: %s", input, change, line)
}

// softwarePixelFormat returns, for an input of a VMAF pass decoded by hardware, dec as it is and the
// filter handing its pictures back in the pixel format of a software decode (video, see
// probeVideoStream), in their own range. An input whose format is unknown is decoded in software
// (dec disabled). For an input decoded in software, nothing is returned.
//
// # WHY
//
// A hardware decoder hands its pictures back in its own layout, p010le or nv12, which the libvmaf
// filter does not take: ffmpeg converts that input as well, and its format negotiation can then
// convert it into the format of the other input rather than the other input into its own, which is
// what it does when that input comes from a software decode. Measured with NVDEC on the encodes of
// hevc_nvenc, in the final VMAF of encode: the encodes of an 8-bit 4:2:0 source were reduced to 8
// bits (fidelity within 0.03 of the search frame by frame, the banding added read 0.68 on average
// where the same pass decoded in software read 0.46), those of a full range 4:4:4 source were
// brought to 4:4:4 and full range (up to 1.61 from the search on a frame). Repacked into the pixel
// format of a software decode, which loses nothing, the final VMAF matched the search frame by
// frame in both cases.
//
// # WHY THE RANGE IS PINNED
//
// The repack is a conversion like any other, whose output range ffmpeg negotiates with the other
// input: against a full range 4:4:4 reference subsampled by a filter of its own (see
// FullChromaToMasterFilter), ffmpeg brought the encode to full range, which a software decode, its
// range fixed by the decoder, never does. The pictures keep the range they were decoded in.
func softwarePixelFormat(dec HWDecoderConfig, video *FFProbeBinaryStream) (HWDecoderConfig, string) {
	if !dec.Enabled() {
		return dec, ""
	}
	if video != nil && video.PixFmt != "" {
		return dec, fmt.Sprintf("format=pix_fmts=%s:color_ranges=%s", video.PixFmt, declaredRange(video))
	}
	dec.NVDec, dec.VAAPIDec, dec.D3D12Dec, dec.VideoToolboxDec = false, false, false, false
	return dec, ""
}

// probeVideoStream returns the video of a file as ffprobe gives it, the pictures of a software
// decode, nil when it can not tell.
func probeVideoStream(ctx context.Context, path string) *FFProbeBinaryStream {
	if stats, err := GetStreamsInfos(ctx, GetStreamsInfosConfig{Path: path}); err == nil {
		return stats.VideoTrackSkippingCovers()
	}
	return nil
}

// declaredRange returns the range a video declares, limited when it declares none: ffmpeg reads a
// missing range as limited.
func declaredRange(video *FFProbeBinaryStream) string {
	if video.ColorRange == "pc" {
		return "pc"
	}
	return "tv"
}

// appendHWAccelArgs appends the appropriate -hwaccel flags for the given decoder config.
func appendHWAccelArgs(args []string, dec HWDecoderConfig) []string {
	if dec.NVDec {
		args = append(args, "-hwaccel", "cuda")
		if dec.NVDevice >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(dec.NVDevice))
		}
	} else if dec.VAAPIDec {
		args = append(args, "-hwaccel", "vaapi")
		if dec.VAAPIDevice != "" {
			args = append(args, "-vaapi_device", dec.VAAPIDevice)
		}
	} else if dec.D3D12Dec {
		args = append(args, "-hwaccel", "d3d12va")
		if dec.D3D12Device >= 0 {
			args = append(args, "-hwaccel_device", strconv.Itoa(dec.D3D12Device))
		}
	} else if dec.VideoToolboxDec {
		args = append(args, "-hwaccel", "videotoolbox")
	}
	return args
}

/*
 * Report
 */

// VMAFReport holds what sptenc reads from the report of a libvmaf pass (see readVMAFReport): per
// frame and pooled over the frames, the scores the pass computed and the banding measured in
// full-reference mode. What the report does not hold is zero, the Has fields tell.
type VMAFReport struct {
	Version     string
	FPS         float64
	Frames      []VMAFFrameMetrics // in the order of the report, the order of the frames
	Pooled      VMAFPooledMetrics
	HasFidelity bool
	HasOriginal bool
	HasBanding  bool
	// modelCAMBIKeys are the keys of the model's CAMBI features in the pooled metrics (see
	// modelCAMBIKeys), and pooledCAMBIMax their pooled maximums: VMAFCAMBIProbe decides on them.
	modelCAMBIKeys []string
	pooledCAMBIMax map[string]float64
}

// VMAFFrameMetrics holds the metrics of one frame sptenc reads out of the ones libvmaf reports.
type VMAFFrameMetrics struct {
	Fidelity float64 // See VMAFScoreFidelity.
	Original float64 // See VMAFScoreOriginal.
	Banding  VMAFBanding
}

// VMAFBanding is the banding CAMBI rates in full-reference mode (see bandingFeature), from 0
// (none) up: "a CAMBI score around 5 is where banding starts to become slightly annoying"
// (libvmaf's CAMBI documentation).
type VMAFBanding struct {
	Encode float64 // CAMBI of the distorted picture.
	Source float64 // CAMBI of the reference.
	Added  float64 // What the distorted picture adds: max(0, Encode - Source), frame by frame.
}

// VMAFPooledMetrics holds the metrics of VMAFFrameMetrics pooled over the frames by libvmaf.
type VMAFPooledMetrics struct {
	Fidelity VMAFPooledMetric
	Original VMAFPooledMetric
	Banding  VMAFPooledBanding
}

// VMAFPooledBanding holds the metrics of VMAFBanding pooled over the frames by libvmaf.
type VMAFPooledBanding struct {
	Encode VMAFPooledMetric
	Source VMAFPooledMetric
	Added  VMAFPooledMetric
}

// VMAFPooledMetric holds aggregate values (min, max, mean, harmonic mean) for a single metric.
type VMAFPooledMetric struct {
	Min          float64 `json:"min"`
	Max          float64 `json:"max"`
	Mean         float64 `json:"mean"`
	HarmonicMean float64 `json:"harmonic_mean"`
}

// readVMAFReport reads the report of a pass, on explicit keys: the scores under the keys the pass
// gives them (see vmafPass.scoreKeys), and the three keys of the banding feature (see
// bandingFeature). A key the pass asks for and the report does not hold, in any frame or in the
// pooled metrics, is an error, and so is a report without any frame.
//
// # WHY EXPLICIT KEYS
//
// libvmaf keys a feature by a name built from its options. A pass with the banding feature holds
// up to five CAMBI keys (the model's, twice when it is loaded clipped and as is, and the distorted
// picture's, the reference's and the added banding of the feature): a key picked by its "cambi"
// prefix is whichever sorts first. And libvmaf can leave out what was asked for while ffmpeg
// succeeds: the source's CAMBI and the added banding when the feature is taken for the model's
// (see bandingFeature), the whole feature when both sides of the pictures are under 216 pixels
// (see VMAFProbeConfig). A missing key must stop the run, not read as zero.
//
// # THE MODEL'S CAMBI
//
// It is not a metric sptenc reports: it rates the banding of the distorted picture, the source's
// included, and the banding feature measures what the distorted picture adds. Its keys are only
// looked for, in the pooled metrics, for VMAFCAMBIProbe to tell whether the model feeds on CAMBI.
// They are built from the options of the model (cambi_hrs_1080_cmxv_17_vlt_0.06 for the v1.0.16
// models, cmxv_0 under the fidelity clip), which a retrained model changes: sptenc does not choose
// them, and can only find them among the CAMBI keys as the ones that are not the banding feature's
// (see modelCAMBIKeys).
func readVMAFReport(path string, pass vmafPass) (report VMAFReport, err error) {
	reportFd, err := os.Open(path)
	if err != nil {
		err = fmt.Errorf("failed to open VMAF report file: %w", err)
		return
	}
	defer reportFd.Close()
	if report, err = decodeVMAFReport(bufio.NewReader(reportFd), pass); err != nil {
		err = fmt.Errorf("error parsing VMAF JSON output: %w", err)
	}
	return
}

// decodeVMAFReport decodes a libvmaf JSON report for a pass (see readVMAFReport), frame by frame:
// only the metrics sptenc reads are kept.
func decodeVMAFReport(r io.Reader, pass vmafPass) (report VMAFReport, err error) {
	var keys vmafReportKeys
	keys.fidelity, keys.original = pass.scoreKeys()
	keys.banding = pass.measures.Banding
	keys.bandingEncode = pass.bandingEncodeKey()
	report.HasFidelity = keys.fidelity != ""
	report.HasOriginal = keys.original != ""
	report.HasBanding = keys.banding
	dec := json.NewDecoder(r)
	if err = expectJSONDelim(dec, '{'); err != nil {
		return
	}
	var pooled map[string]VMAFPooledMetric
	for dec.More() {
		var key string
		if key, err = readJSONKey(dec); err != nil {
			return
		}
		switch key {
		case "version":
			err = dec.Decode(&report.Version)
		case "fps":
			err = dec.Decode(&report.FPS)
		case "frames":
			err = report.decodeFrames(dec, keys)
		case "pooled_metrics":
			err = dec.Decode(&pooled)
		default:
			err = dec.Decode(new(json.RawMessage)) // not read
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", key, err)
			return
		}
	}
	if err = expectJSONDelim(dec, '}'); err != nil {
		return
	}
	switch {
	case len(report.Frames) == 0:
		err = errors.New("no frame in the report")
	case pooled == nil:
		err = errors.New("no pooled metrics in the report")
	default:
		if err = report.readPooled(pooled, keys); err != nil {
			err = fmt.Errorf("pooled_metrics: %w", err)
		}
	}
	return
}

// vmafReportKeys are the keys a report is read on (see readVMAFReport): the report keys of the
// scores, empty when not computed, whether the banding feature is in the pass, and the key of the
// distorted picture's CAMBI in it (see vmafPass.bandingEncodeKey).
type vmafReportKeys struct {
	fidelity, original string
	banding            bool
	bandingEncode      string
}

// decodeFrames decodes the frames of a report one by one, keeping the metrics sptenc reads.
func (vr *VMAFReport) decodeFrames(dec *json.Decoder, keys vmafReportKeys) (err error) {
	if err = expectJSONDelim(dec, '['); err != nil {
		return
	}
	for dec.More() {
		var frame struct {
			FrameNum int                `json:"frameNum"`
			Metrics  map[string]float64 `json:"metrics"`
		}
		if err = dec.Decode(&frame); err != nil {
			return
		}
		var metrics VMAFFrameMetrics
		if metrics.Fidelity, err = reportMetric(frame.Metrics, keys.fidelity); err != nil {
			return fmt.Errorf("frame %d: %w", frame.FrameNum, err)
		}
		if metrics.Original, err = reportMetric(frame.Metrics, keys.original); err != nil {
			return fmt.Errorf("frame %d: %w", frame.FrameNum, err)
		}
		if keys.banding {
			if metrics.Banding.Encode, err = reportMetric(frame.Metrics, keys.bandingEncode); err != nil {
				return fmt.Errorf("frame %d: %w", frame.FrameNum, err)
			}
			if metrics.Banding.Source, err = reportMetric(frame.Metrics, bandingSourceKey); err != nil {
				return fmt.Errorf("frame %d: %w", frame.FrameNum, err)
			}
			if metrics.Banding.Added, err = reportMetric(frame.Metrics, bandingAddedKey); err != nil {
				return fmt.Errorf("frame %d: %w", frame.FrameNum, err)
			}
		}
		vr.Frames = append(vr.Frames, metrics)
	}
	return expectJSONDelim(dec, ']')
}

// readPooled reads the pooled metrics of a report.
func (vr *VMAFReport) readPooled(pooled map[string]VMAFPooledMetric, keys vmafReportKeys) (err error) {
	if vr.Pooled.Fidelity, err = reportMetric(pooled, keys.fidelity); err != nil {
		return
	}
	if vr.Pooled.Original, err = reportMetric(pooled, keys.original); err != nil {
		return
	}
	if keys.banding {
		if vr.Pooled.Banding.Encode, err = reportMetric(pooled, keys.bandingEncode); err != nil {
			return
		}
		if vr.Pooled.Banding.Source, err = reportMetric(pooled, bandingSourceKey); err != nil {
			return
		}
		if vr.Pooled.Banding.Added, err = reportMetric(pooled, bandingAddedKey); err != nil {
			return
		}
	}
	vr.modelCAMBIKeys = modelCAMBIKeys(pooled)
	vr.pooledCAMBIMax = make(map[string]float64, len(vr.modelCAMBIKeys))
	for _, key := range vr.modelCAMBIKeys {
		vr.pooledCAMBIMax[key] = pooled[key].Max
	}
	return
}

// reportMetric returns the metric of a report under key, the zero value for an empty key (not
// asked for), an error when the report does not hold it.
func reportMetric[V any](metrics map[string]V, key string) (value V, err error) {
	if key == "" {
		return
	}
	value, found := metrics[key]
	if !found {
		err = fmt.Errorf("no %q metric", key)
	}
	return
}

// modelCAMBIKeys returns, sorted, the keys of the CAMBI features of a model among the metrics of a
// report: the keys starting with "cambi" that are not the banding feature's, in an SDR pass or in a
// PQ one (see readVMAFReport).
func modelCAMBIKeys[V any](metrics map[string]V) (keys []string) {
	for key := range metrics {
		switch key {
		case bandingEncodeKey, bandingEncodeKeyPQ, bandingSourceKey, bandingAddedKey:
		default:
			if strings.HasPrefix(key, cambiMetricPrefix) {
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return
}

// expectJSONDelim reads the next token of a JSON stream, which must be the delimiter delim.
func expectJSONDelim(dec *json.Decoder, delim json.Delim) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != delim {
		return fmt.Errorf("expected %q, got %v", delim, token)
	}
	return nil
}

// readJSONKey reads the next key of a JSON object from a stream.
func readJSONKey(dec *json.Decoder) (string, error) {
	token, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, ok := token.(string)
	if !ok {
		return "", fmt.Errorf("expected an object key, got %v", token)
	}
	return key, nil
}

// VMAF percentile constants for statistics calculation.
const (
	vmafPercentile1  = 1
	vmafPercentile5  = 5
	vmafPercentile10 = 10
	vmafPercentile25 = 25
	vmafPercentile50 = 50 // Median
)

// Stats returns the statistics of a score over the frames: the pooled ones of libvmaf, and the
// percentiles libvmaf does not compute. A score the report does not hold is an error.
func (vr VMAFReport) Stats(score VMAFScore) (vs VMAFStats, err error) {
	var (
		pooled VMAFPooledMetric
		value  func(VMAFFrameMetrics) float64
	)
	switch {
	case score == VMAFScoreFidelity && vr.HasFidelity:
		pooled, value = vr.Pooled.Fidelity, func(m VMAFFrameMetrics) float64 { return m.Fidelity }
	case score == VMAFScoreOriginal && vr.HasOriginal:
		pooled, value = vr.Pooled.Original, func(m VMAFFrameMetrics) float64 { return m.Original }
	default:
		err = fmt.Errorf("the VMAF report holds no %s score", score)
		return
	}
	vs.Version = vr.Version
	// Copy existing metrics
	vs.Minimum = pooled.Min
	vs.HarmonicMean = pooled.HarmonicMean
	vs.Mean = pooled.Mean
	vs.Maximum = pooled.Max
	// Compute the missing ones
	scores := make([]float64, len(vr.Frames))
	for i, frame := range vr.Frames {
		scores[i] = value(frame)
	}
	sort.Float64s(scores)
	vs.Percentile1 = scorePercentile(scores, vmafPercentile1)
	vs.Percentile5 = scorePercentile(scores, vmafPercentile5)
	vs.Percentile10 = scorePercentile(scores, vmafPercentile10)
	vs.Percentile25 = scorePercentile(scores, vmafPercentile25)
	vs.Median = scorePercentile(scores, vmafPercentile50)
	return
}

// scorePercentile returns the score at the given percentile of sorted scores.
func scorePercentile(sorted []float64, p float64) float64 {
	index := int(math.Round(float64(len(sorted))/100*p)) - 1
	if index == -1 {
		index = 0
	}
	if index < 0 || index >= len(sorted) {
		return 0
	}
	return sorted[index]
}

// VMAFStats is a user-friendly summary of the statistics of a VMAF score over the frames,
// including computed percentiles.
type VMAFStats struct {
	Version      string
	Minimum      float64 `json:"min"`
	Percentile1  float64 `json:"p1"`
	Percentile5  float64 `json:"p5"`
	Percentile10 float64 `json:"p10"`
	Percentile25 float64 `json:"p25"`
	Median       float64 `json:"median"`
	HarmonicMean float64 `json:"harmonic_mean"`
	Mean         float64 `json:"mean"`
	Maximum      float64 `json:"max"`
}

// String renders the VMAF statistics as an aligned plain-text table.
func (vs VMAFStats) String() string {
	var tableBuffer strings.Builder
	table := tablewriter.NewTable(&tableBuffer,
		tablewriter.WithRenderer(renderer.NewBlueprint(tw.Rendition{
			Borders: tw.BorderNone,
			Symbols: tw.NewSymbolCustom("box").
				WithRow("─").
				WithColumn("│").
				WithCenter("┼"),
		})),
		tablewriter.WithConfig(tablewriter.Config{
			Header: tw.CellConfig{
				Formatting: tw.CellFormatting{
					AutoFormat: tw.Off,
				},
			},
			Row: tw.CellConfig{
				Alignment: tw.CellAlignment{Global: tw.AlignCenter},
			},
		}),
	)
	table.Header([]string{
		"Min",
		"P1",
		"P5",
		"P10",
		"P25",
		"Median",
		"Harmonic Mean",
		"Mean",
		"Max",
	})
	table.Append([]string{
		strconv.FormatFloat(vs.Minimum, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Percentile1, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Percentile5, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Percentile10, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Percentile25, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Median, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.HarmonicMean, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Mean, 'f', -1, float64Precision),
		strconv.FormatFloat(vs.Maximum, 'f', -1, float64Precision),
	})
	table.Render()
	return tableBuffer.String()
}

// VMAFSummary is what sptenc reports of a pass over a whole video, the final VMAF of an encode or
// the vmaf command: the statistics of the score gated, the harmonic mean of the model's other
// score, and the banding the distorted video adds to its reference, as far as the pass measured
// them (see VMAFReport.Summary).
type VMAFSummary struct {
	// Score is the score of Stats, empty for a model without CAMBI: its single score is both, and
	// is not named (see VMAFScore).
	Score VMAFScore
	Stats VMAFStats
	// OtherScore is the other score of a model fed with CAMBI, empty when the pass did not compute
	// it, and OtherHarmonicMean its harmonic mean over the frames.
	OtherScore        VMAFScore
	OtherHarmonicMean float64
	HasBanding        bool
	Banding           VMAFBandingSummary
}

// VMAFBandingSummary is the banding a distorted video adds to its reference, as CAMBI rates it in
// full-reference mode (see VMAFBanding), pooled over the frames.
type VMAFBandingSummary struct {
	AddedMean  float64 // The banding added, averaged over the frames.
	AddedMax   float64 // The banding added to the worst frame.
	SourceMean float64 // The banding of the reference, averaged over the frames.
	EncodeMean float64 // The banding of the distorted video, averaged over the frames.
}

// Summary returns the summary of the report for the score gated (see VMAFSummary). modelCAMBI tells
// whether the model feeds on CAMBI (see VMAFCAMBIProbe): without it, its single score is both
// scores of the report, and names neither. Its harmonic means are held within the minimum and the
// maximum of their score (see pooledHarmonicMean).
func (vr VMAFReport) Summary(score VMAFScore, modelCAMBI bool) (summary VMAFSummary, err error) {
	if summary.Stats, err = vr.Stats(score); err != nil {
		return
	}
	summary.Stats.HarmonicMean = pooledHarmonicMean(VMAFPooledMetric{Min: summary.Stats.Minimum,
		Max: summary.Stats.Maximum, HarmonicMean: summary.Stats.HarmonicMean})
	if modelCAMBI {
		summary.Score = score
		switch {
		case score == VMAFScoreFidelity && vr.HasOriginal:
			summary.OtherScore, summary.OtherHarmonicMean = VMAFScoreOriginal, pooledHarmonicMean(vr.Pooled.Original)
		case score == VMAFScoreOriginal && vr.HasFidelity:
			summary.OtherScore, summary.OtherHarmonicMean = VMAFScoreFidelity, pooledHarmonicMean(vr.Pooled.Fidelity)
		}
	}
	if summary.HasBanding = vr.HasBanding; summary.HasBanding {
		summary.Banding = VMAFBandingSummary{
			AddedMean:  vr.Pooled.Banding.Added.Mean,
			AddedMax:   vr.Pooled.Banding.Added.Max,
			SourceMean: vr.Pooled.Banding.Source.Mean,
			EncodeMean: vr.Pooled.Banding.Encode.Mean,
		}
	}
	return
}

// pooledHarmonicMean returns the harmonic mean libvmaf pooled for a score, held within the minimum
// and the maximum it pooled for the same score.
//
// # WHY IT IS HELD WITHIN THE MINIMUM AND THE MAXIMUM
//
// A harmonic mean lies between the smallest and the largest of the values it is taken of, but
// libvmaf computes it in floating point and writes it with all its digits: a file scored against
// itself, every frame at 100, has its harmonic mean written 100.0000000000000142, which the report
// of vmaf and the output's tags printed as 100.00000000000001, a score above 100. Held within the
// minimum and the maximum, it is 100 there, and nothing a harmonic mean can be changes: only the
// rounding error past either end is taken off. Not held at 100: a model may score on another scale
// (the 4K model at 3 heights goes to 110), and the minimum and the maximum are the same report's.
//
// Summary alone holds it, what is printed and tagged: the search gates on VMAFReport.Stats, where a
// harmonic mean past the maximum by a rounding error passes every threshold it would pass held.
func pooledHarmonicMean(pooled VMAFPooledMetric) float64 {
	return min(max(pooled.HarmonicMean, pooled.Min), pooled.Max)
}

// vmafScoreTitles are the names the scores are printed under.
var vmafScoreTitles = map[VMAFScore]string{
	VMAFScoreFidelity: "Fidelity",
	VMAFScoreOriginal: "Original score",
}

// String renders the summary: the table of the statistics of the score, under its name when the
// model has two, the harmonic mean of the other one, and the banding.
func (vs VMAFSummary) String() string {
	var buffer strings.Builder
	if vs.Score != "" {
		fmt.Fprintf(&buffer, "%s:\n", vmafScoreTitles[vs.Score])
	}
	buffer.WriteString(vs.Stats.String())
	if vs.OtherScore != "" {
		fmt.Fprintf(&buffer, "%s: harmonic mean %s\n", vmafScoreTitles[vs.OtherScore],
			strconv.FormatFloat(vs.OtherHarmonicMean, 'f', -1, float64Precision))
	}
	if vs.HasBanding {
		// Two kinds of values on CAMBI's scale, the banding of a picture, one line each. First how each video rates,
		// next to the legend of the scale, which describes ratings. Then the banding added the gate reads, how much
		// higher the distorted video rates than the reference, signed as the rises they are: unsigned, or next to
		// the legend, they read as ratings. Computed frame by frame, 0 where the distorted video does not rate
		// higher, the rises are not the difference of the two ratings above them.
		fmt.Fprintf(&buffer, "Banding on CAMBI's scale (0 = no banding, ~5 = slightly annoying): the reference rates %s on average over the frames, the distorted video %s.\n",
			strconv.FormatFloat(vs.Banding.SourceMean, 'f', -1, float64Precision),
			strconv.FormatFloat(vs.Banding.EncodeMean, 'f', -1, float64Precision),
		)
		fmt.Fprintf(&buffer, "Banding added, frame by frame how much higher the distorted video rates than the reference: +%s on average over the frames, +%s on the worst frame.\n",
			strconv.FormatFloat(vs.Banding.AddedMean, 'f', -1, float64Precision),
			strconv.FormatFloat(vs.Banding.AddedMax, 'f', -1, float64Precision),
		)
	}
	return buffer.String()
}

// vmafPathEscaper applies the two levels of escaping needed by a filter option value
// embedded in a filtergraph description (without any quoting):
//   - 1st level, the filter option value: \ ' and : are special
//   - 2nd level, the filtergraph description: \ ' [ ] , and ; are special
//
// Each replacement below is the 1st level escaping of the character, escaped again for the 2nd level.
// https://ffmpeg.org/ffmpeg-filters.html#Notes-on-filtergraph-escaping
//
// The same escaping works on every platform: Windows paths do not need their backslashes
// converted, only escaped (checked against a Windows ffmpeg build, drive colon included).
var vmafPathEscaper = strings.NewReplacer(
	`\`, `\\\\`,
	`'`, `\\\'`,
	`:`, `\\:`,
	`[`, `\[`,
	`]`, `\]`,
	`,`, `\,`,
	`;`, `\;`,
)

// adaptVMAFPath escapes a file path to be used as the libvmaf log_path within a filtergraph description.
func adaptVMAFPath(path string) string {
	return vmafPathEscaper.Replace(path)
}
