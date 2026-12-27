package pipeline

import (
	"fmt"
	"strconv"

	"github.com/hekmon/sptenc/transnetv2"
)

// SceneDetectorName names the scene detector, TransNetV2 (see the transnetv2 package and
// DetectScenesTransNetV2), in the tags of an output (sptenc_scene_detector): the outputs of earlier
// versions of sptenc may name scdet there, ffmpeg's filter, the detector sptenc had before.
const SceneDetectorName = "transnetv2"

// The range of a scene detection threshold, bounds included, and its default.
//
// A threshold is a probability, compared with the score of a cut rounded to 4 decimals (see
// DetectScenesTransNetV2, WHY THE THRESHOLD IS COMPARED WITH THE ROUNDED SCORE). Nothing exists
// under the floor, where the runs of frames giving the cuts are cut (see transnetv2.Cuts, WHY THE
// FLOOR).
//
// # WHY THE FLOOR BY DEFAULT
//
// The default keeps every cut the network finds: the maintainer's decision, recall first. Every cut
// is a segment boundary (no minimum segment length, no merge): a missed cut puts two shots under
// one quality gate, where one of them can fall under it unseen, while a false cut costs a keyframe
// and a search, the gate still held on each side. Its basis:
//   - seedvr2x's labelled study (seedvr2x/research/docs/scene-detection.md: the maintainer's blind
//     labels of 130 candidates, 84 animated and 46 live action, drawn where the detectors
//     disagree), on its own contents and for an upscaler: at 0.3, a recall of 0.90 and a precision
//     of 0.82 on animation, 0.98 and 0.84 on live action, against 0.87 and 0.89, 0.92 and 0.86 at
//     0.5. It estimates the cuts missed per hour at 92 instead of 122 on animation, 19 instead of
//     70 on live action;
//   - the check by eye of BENCHMARKS.md (TransNetV2's cuts checked by eye): 14 real boundaries of
//     the 19 rows scoring 0.3 to 0.5, 15 of 19 from 0.5 to 0.7, one labeller, still frames;
//   - the sizes of BENCHMARKS.md (TransNetV2 at 0.3 against 0.5, without a minimum): -3.9% and
//     +0.6% on the two contents measured, the only measurement of 0.3 for sptenc.
const (
	SceneThresholdMin     = transnetv2.ProbabilityFloor
	SceneThresholdMax     = 1.0
	SceneThresholdDefault = transnetv2.ProbabilityFloor
)

// ValidateSceneThreshold returns an error when the threshold is out of its range. The check asks
// for a value inside the range rather than looking for one outside it: NaN, which "NaN" parses to,
// fails every comparison, and would pass a check for a value under the floor or above 1.
func ValidateSceneThreshold(threshold float64) error {
	if !(threshold >= SceneThresholdMin && threshold <= SceneThresholdMax) {
		return fmt.Errorf("must be between %s and %s", FormatSceneThreshold(SceneThresholdMin), FormatSceneThreshold(SceneThresholdMax))
	}
	return nil
}

// FormatSceneThreshold formats a threshold for display, and for the user to paste back: every
// decimal it has.
func FormatSceneThreshold(threshold float64) string {
	return strconv.FormatFloat(threshold, 'f', -1, 64)
}

// FormatSceneScore formats the score of a cut for display in a scene list, with the 4 decimals it
// is rounded to (see transnetv2.Cuts, WHY THE SCORE IS ROUNDED): a listed score is told from its
// neighbours, and is itself the threshold keeping its cut and the stronger ones (see
// DetectScenesTransNetV2, WHY THE THRESHOLD IS COMPARED WITH THE ROUNDED SCORE).
func FormatSceneScore(score float64) string {
	return strconv.FormatFloat(score, 'f', transnetv2.ScoreDecimals, 64)
}
