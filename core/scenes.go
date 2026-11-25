package core

import (
	"fmt"
	"math/big"
	"sort"
	"time"
)

// FilterShortScenes removes scene boundaries that would create segments shorter
// than minDuration. It is applied after scene detection and threshold filtering
// (SelectScenes explains why in that order, and who applies it how) but before
// splitting, so the QP search and VMAF evaluation operate on
// segments that are long enough to be encoder-meaningful and to yield
// statistically valid percentile metrics (p1 needs ≥100 frames, p5 needs ≥20).
// frameRate is the rate of the video stream, as ffprobe writes it ("num/den"):
// segments are counted in its frames, from the Frame of each boundary and, for
// the last one, from totalDuration.
//
// # WHY THIS EXISTS
//
// Scene detection thresholds alone cannot eliminate very short segments on
// fast-cut content (e.g. anime) without destroying legitimate scene structure.
// Empirical data on a typical anime episode at threshold 14 shows 413 scenes
// with 189 sub-second segments (45.8 %). Raising the threshold to 31 reduces
// that to 49 scenes but still leaves 9 sub-second segments (18.4 %). The only
// way to eliminate all micro-segments via threshold is to raise it so high
// that the video collapses to ~20 chunks — losing most legitimate boundaries.
//
// Segments under ~1 second are harmful for three reasons:
//  1. I-frame overhead: each boundary forces a keyframe; sub-10-frame runs
//     never let B/P-frame referencing amortize the intra cost.
//  2. VMAF percentiles become meaningless: p1 needs ≥100 frames to be
//     statistically useful, p5 needs ≥20. A 3-frame segment has no reliable
//     percentile metrics.
//  3. QP search convergence is unstable: the cache records statistics for
//     segments whose VMAF variance is dominated by sample-size noise.
//
// # WHY ON THE FRAME GRID, NOT ON THE TIMESTAMPS
//
// The minimum is given as a duration ("5s" reads better than "120 frames at
// 23.976 fps"), but the segments are measured in frames: a segment is too
// short when its frames last less than minDuration at the frame rate, and
// segments are compared with one another by their number of frames.
//
// The first design compared the durations between the timestamps of the
// scenes. Containers round timestamps, Matroska to the millisecond, and
// muxers do not round alike: mkvmerge rounds half a millisecond down, ffmpeg,
// which writes the master, up. On the 26 min episode of BENCHMARKS.md, the
// source and its master had the very same 1017 boundaries, at the same frames
// with the same scores, and still merged three segments differently. Rounded,
// a frame at 23.976 fps lasts 41 or 42 ms, so segments of the same number of
// frames were a millisecond apart, not at the same places on the source and on
// the master: in a burst of about 75 micro-scenes, which short segment the
// loop below took first, and which neighbour it merged it into, followed the
// rounding. The same threshold did not give the same scenes on a source and on
// its master (split --master).
//
// Rebuilding every time from the frame index and the frame rate gives both the
// same times, but rounded to the nanosecond: two spans of the same number of
// frames can still be a nanosecond apart, and the order and the tie rule of
// the loop stop applying where the frames are equal. A tolerance on the
// durations needs a number to be tuned. Frames are exact, and the frame rate
// is reliable: a variable frame rate is rejected before anything is cut.
//
// # WHY GREEDY SHORTEST-FIRST
//
// The algorithm repeatedly finds the single shortest segment and merges it.
// This is predictable, handles clusters of micro-scenes naturally (a common
// pattern in anime: 3-frame, 4-frame, 5-frame bursts), and converges in a
// single pass without backtracking.
//
// # WHY MERGE INTO THE SHORTER NEIGHBOUR, NOT THE WEAKER BOUNDARY
//
// Merging across the weaker boundary (lower scdet score) was considered, as it
// respects visual coherence. The problem is drowning: a 3-frame segment merged
// into a 300-frame neighbour becomes 1 % of the merged segment. If those 3
// frames contain a quality problem (compression artifact, source defect), the
// VMAF p1/p5 of the 303-frame segment will almost certainly not detect it.
// The segment passes thresholds it should have failed.
//
// For a tool whose promise is provable per-segment quality floors, creating
// invisible blind spots is worse than splitting a visually coherent unit.
// Merging into the shorter neighbour limits the blast radius: a 3-frame
// segment merged into a 30-frame neighbour is still 10 % of the total —
// detectable by percentile metrics.
//
// A duration-ratio tiebreaker (merge across weaker boundary when neighbours
// are within N×) was considered but rejected because no empirically justified
// N was available. Shorter-neighbour is the only heuristic defensible without
// a magic number.
//
// EDGE CASES
//
//   - minDuration == 0: returns scenes unchanged (fast path), without reading
//     the frame rate.
//   - The last segment ends at totalDuration, on the frame grid: rounded to
//     the nearest frame.
//   - Total video shorter than minDuration: returns empty (single segment).
//   - Single scene input + minDuration > 0: still single segment.
//   - Cluster of consecutive short segments: handled iteratively; each merge
//     may create a new segment that is still short, which gets merged again.
func FilterShortScenes(scenes []Scene, frameRate string, totalDuration, minDuration time.Duration) (filtered []Scene, err error) {
	if minDuration <= 0 || len(scenes) == 0 {
		return scenes, nil
	}
	num, den, err := parseFrameRateFraction(frameRate)
	if err != nil {
		return nil, fmt.Errorf("invalid frame rate %q: %w", frameRate, err)
	}
	minFrames := durationToFrames(minDuration, num, den, true)
	filtered = make([]Scene, len(scenes))
	copy(filtered, scenes)
	// Build segment lengths, in frames, from boundaries.
	// lengths[i] is the length of the segment starting at boundary i-1
	// (or the first frame) and ending at boundary i (or totalDuration).
	lengths := make([]int, 0, len(filtered)+1)
	lengths = append(lengths, filtered[0].Frame)
	for i := 1; i < len(filtered); i++ {
		lengths = append(lengths, filtered[i].Frame-filtered[i-1].Frame)
	}
	lengths = append(lengths, durationToFrames(totalDuration, num, den, false)-filtered[len(filtered)-1].Frame)
	// Greedy loop: repeatedly find the shortest sub-minimum segment and merge
	// it into its shorter neighbour until all segments satisfy the floor.
	for {
		// Find the shortest segment
		shortestIdx := -1
		for i, length := range lengths {
			if length < minFrames {
				if shortestIdx == -1 || length < lengths[shortestIdx] {
					shortestIdx = i
				}
			}
		}
		if shortestIdx == -1 {
			break // all segments are long enough, greedy loop done
		}
		// If a segment too short has been found
		switch shortestIdx {
		case 0:
			// First segment is too short: merge right by removing the first boundary.
			lengths[1] += lengths[0]
			lengths = lengths[1:]
			filtered = filtered[1:]
		case len(lengths) - 1:
			// Last segment is too short: merge left by removing the last boundary.
			lengths[len(lengths)-2] += lengths[len(lengths)-1]
			lengths = lengths[:len(lengths)-1]
			filtered = filtered[:len(filtered)-1]
		default:
			// Middle segment: merge into the shorter neighbour. In case of a tie
			// the left neighbour is preferred for determinism.
			leftLength := lengths[shortestIdx-1]
			rightLength := lengths[shortestIdx+1]
			if leftLength <= rightLength {
				// Merge left: remove boundary shortestIdx-1.
				lengths[shortestIdx-1] += lengths[shortestIdx]
				lengths = append(lengths[:shortestIdx], lengths[shortestIdx+1:]...)
				filtered = append(filtered[:shortestIdx-1], filtered[shortestIdx:]...)
			} else {
				// Merge right: remove boundary shortestIdx.
				lengths[shortestIdx] += lengths[shortestIdx+1]
				lengths = append(lengths[:shortestIdx+1], lengths[shortestIdx+2:]...)
				filtered = append(filtered[:shortestIdx], filtered[shortestIdx+1:]...)
			}
		}
		// merging is done...
		if len(filtered) == 0 {
			break // ... but now entire video is a single segment, nothing to do left
		}
		// ... some scenes remain, continue checking for too short segments
	}
	return
}

// durationToFrames returns the number of frames of a num/den frame rate lasting d: rounded up
// with ceil (the fewest frames lasting at least d: a segment lasts less than d exactly when it
// has fewer frames than that), to the nearest frame otherwise. Computed exactly: d times num
// overflows an int64 past 21 hours at 119.88 fps (120000/1001).
func durationToFrames(d time.Duration, num, den int64, ceil bool) int {
	n := new(big.Int).Mul(big.NewInt(int64(d)), big.NewInt(num))
	q := new(big.Int).Mul(big.NewInt(den), big.NewInt(int64(time.Second)))
	if ceil {
		n.Add(n, new(big.Int).Sub(q, big.NewInt(1)))
	} else {
		n.Add(n, new(big.Int).Rsh(q, 1))
	}
	return int(n.Div(n, q).Int64())
}

// Candidate is a threshold along with the scene boundaries it produces.
// See GetCandidates for what a candidate is (and is not).
type Candidate struct {
	Threshold float64
	Scenes    []Scene
}

// SelectScenes returns the scene boundaries a given threshold produces: boundaries scoring
// below the threshold are dropped first, then the ones creating segments shorter than
// minDuration are merged (see FilterShortScenes). The input is never modified, every call
// starts from the full list.
//
// This is the rule every command cuts by, in this order: the threshold picks the cuts, the
// minimum duration is a guardrail applied on the cuts that were picked. The sections below
// explain why both the order and the full list are load-bearing.
//
// # WHO CALLS IT, AND WHO APPLIES THE RULE WITHOUT IT
//
// The threshold searches (thresholds, batchsearch) call it, through GetCandidates, on the list
// detected at their minimum threshold. encode and split do not: they detect at their own
// threshold, so the detection itself drops the boundaries scoring below it, and they merge with
// FilterShortScenes on what it returns, which is the full list for that threshold. Same steps,
// same order, the threshold applied by the detector instead of here.
//
// They must not call it: this function compares the threshold with the score sptenc knows, and
// for scdet that is the score ffmpeg prints, rounded to 3 decimals, while ffmpeg compared the
// threshold with the real one. A boundary scoring 24.27745, printed 24.277, is kept by ffmpeg
// at a threshold of 24.2774, and would be dropped again here. TransNetV2 compares the threshold
// with the score it reports (see pipeline.DetectScenesTransNetV2), so both ways agree there.
//
// The two paths give the same scenes because a search never reports a score as the threshold
// to reuse, but the threshold that makes the detection keep exactly the boundaries this function
// kept (pipeline.SceneDetector.ReusableThreshold). TestSelectionPaths_Scdet and
// TestSelectionPaths_TransNetV2 (pipeline/scenes_selection_test.go) hold them together: every
// candidate's scenes, detected again at its reusable threshold and merged as encode does, are the
// candidate's scenes.
//
// # WHY THE THRESHOLD FIRST AND THE MERGE AFTER, PER THRESHOLD, NOT ONCE ON THE FULL LIST
//
// Merging once upfront then applying each threshold is simpler and was the original design.
// It is wrong. Which segments are too short depends on which markers are kept, so it
// depends on the threshold (markers at time/score 8s/40, 10s/15 and 40s/35, 5s minimum):
//
//	threshold 15: 8s, 10s, 40s -> the 8s-10s segment is too short -> the merge removes the 8s marker
//	threshold 35: 8s, 40s      -> nothing is too short            -> no merge at all
//
// Merging is not a cleanup of the markers list, it is a repair of one particular set of
// markers. The upfront merge is the repair threshold 15 needs. Reused for every threshold, it
// removes the 8s marker for 35 and 40 too, where it was never an issue: a weak marker (10s/15)
// deletes a strong one (8s/40) before being dropped itself by the threshold. Consequences:
//   - a search measures file sizes on scenes poorer than they should be (on a simulated
//     95 min film, about a hundred markers scoring 40+ were lost this way at each candidate);
//   - the scenes of a threshold depend on the minimum threshold used for detection, which is
//     only supposed to bound the search;
//   - the best threshold of a search does not give the same scenes once handed to encode, which
//     only ever sees the markers at or above its own threshold. Finding a threshold on one
//     episode to encode the rest of the season is the main use of a search.
//
// # WHY EVERY SELECTION STARTS FROM THE FULL LIST, NOT FROM THE PREVIOUS RESULT
//
// Chaining (dropping the next scores from the already merged list of a lower threshold) looks
// equivalent. It is not: it has the same flaw as the upfront merge, one step at a time, and adds
// another one: the scenes of a threshold would depend on which thresholds were computed before
// it (in a search, on minDrop and maxCandidates). Starting from the full list, the scenes of a
// threshold depend on two things only: the threshold and the minimum duration.
func SelectScenes(scenes []Scene, threshold float64, frameRate string, totalDuration, minDuration time.Duration) ([]Scene, error) {
	selected := make([]Scene, 0, len(scenes))
	for _, scene := range scenes {
		if scene.Score >= threshold {
			selected = append(selected, scene)
		}
	}
	return FilterShortScenes(selected, frameRate, totalDuration, minDuration)
}

// GetCandidates returns every threshold worth testing up to maxThreshold, in ascending order,
// each one along with the scenes it produces. It is the entry point of a threshold search
// (batchsearch, thresholds); GetOptimalMinDrop then thins the list out.
//
// # A CANDIDATE IS NOT A SCENE MARKER
//
// This is the usual source of confusion. A scene marker is a time and a score. A candidate
// is a threshold: a bare score used as a cut-off line across the whole list of markers.
// Testing a candidate does not select "its" marker, it selects every marker scoring at or
// above it:
//
//	markers (time/score):  8s/40   10s/15   40s/35
//
//	candidate 15 -> keeps 8s, 10s, 40s
//	candidate 35 -> keeps 8s, 40s
//	candidate 40 -> keeps 8s
//
// Candidates are taken from the markers scores only because the set of kept markers changes
// when the line crosses a score, and only then: any threshold between 15 and 35 gives exactly
// what 35 gives. Scores are the only thresholds worth testing.
//
// # THE SCENES OF A CANDIDATE
//
// Each candidate gets the scenes SelectScenes gives for its threshold, from the full list:
// SelectScenes explains why the short segments are merged per candidate and not once upfront,
// and why each candidate starts from the full list and not from the previous candidate result.
// So the scenes of a candidate depend on its threshold and the minimum duration only, not on
// the candidates computed before it: exactly what encode computes with that threshold (once
// made reusable, see SelectScenes), so a candidate is reproducible by construction.
// TestGetCandidates enforces the first point (each candidate is what SelectScenes gives), the
// TestSelectionPaths tests the second (what encode gives).
//
// # WHY EVERY UNIQUE SCORE IS COMPUTED BEFORE THINNING OUT, NOT AFTER
//
// Thinning out first (scene drop counted on raw scores) then computing the scenes of the few
// survivors was tried. The drop was then counted on markers that mostly get merged away: a
// minDrop of 3 meant "3 raw markers", not "3 scenes", and survivors could end up with identical
// scenes, each one wasting a complete search pass (days of encoding). Thinning out must see
// real scenes, so it must come last.
//
// # THE ORDER OF OPERATIONS
//
//  1. scenes detection                                   (ffmpeg, applies the minimum threshold)
//  2. candidates are capped to maxThreshold              (here)
//  3. raw candidates: the unique scores in that range    (here)
//  4. scenes of each raw candidate, from the full list   (here, with SelectScenes)
//  5. candidates with the same scenes are dropped        (here)
//  6. candidates are thinned out by scene drop to fit    (GetOptimalMinDrop, FilterCandidatesByDrop)
//     the maximum number of candidates
//
// # EDGE CASES
//
//   - maxThreshold caps the candidates, not the markers: a marker scoring above maxThreshold
//     is kept by every candidate, as it would be by encode. Removing it from the list would
//     break reproducibility.
//   - Several thresholds producing the same scenes: the lowest one is kept. Any of them would
//     do for this input; there is no principled choice for another input.
//   - Candidates are compared by boundaries only: two lists cutting at the same frames are the
//     same scenes whatever the scores.
//   - minDuration == 0: no merge, every unique score within range is a distinct candidate.
//   - No marker within range: returns no candidates.
func GetCandidates(scenes []Scene, maxThreshold float64, frameRate string, totalDuration, minDuration time.Duration) (candidates []Candidate, err error) {
	// Collect unique scores within range and sort them ascending
	thresholds := make([]float64, 0, len(scenes))
	seen := make(map[float64]bool, len(scenes))
	for _, scene := range scenes {
		if scene.Score <= maxThreshold && !seen[scene.Score] {
			seen[scene.Score] = true
			thresholds = append(thresholds, scene.Score)
		}
	}
	sort.Float64s(thresholds)
	// Compute the scenes of each one, always from the full list
	candidates = make([]Candidate, 0, len(thresholds))
	for _, threshold := range thresholds {
		var selected []Scene
		if selected, err = SelectScenes(scenes, threshold, frameRate, totalDuration, minDuration); err != nil {
			return nil, err
		}
		if len(candidates) > 0 && sameBoundaries(candidates[len(candidates)-1].Scenes, selected) {
			continue
		}
		candidates = append(candidates, Candidate{Threshold: threshold, Scenes: selected})
	}
	return
}

func sameBoundaries(a, b []Scene) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Frame != b[i].Frame {
			return false
		}
	}
	return true
}

// GetOptimalMinDrop finds the smallest minDrop that thins candidates out to at most maxCandidates
// (step 6 of the section comment above). It returns the kept candidates and the minDrop used.
// A nil slice indicates the request could not be satisfied (no candidates or maxCandidates < 1).
func GetOptimalMinDrop(candidates []Candidate, maxCandidates int) (kept []Candidate, minDrop int) {
	if len(candidates) == 0 || maxCandidates < 1 {
		return
	}
	for minDrop = 1; ; minDrop++ {
		if kept = FilterCandidatesByDrop(candidates, minDrop); len(kept) <= maxCandidates {
			return
		}
	}
}

// FilterCandidatesByDrop thins out candidates (as returned by GetCandidates) using pure scene-drop
// logic: the first candidate is always kept as the baseline, then a candidate is only kept if it has
// at least minDrop scenes less than the previous kept one.
//
// # WHY SCENES ARE COUNTED ONCE MERGED
//
// The drop is expressed in real scenes, the ones that will be encoded: this is what makes two
// candidates worth a search pass each. Counting raw markers instead was tried and rejected, see
// GetCandidates.
//
// # EDGE CASES
//
//   - The number of scenes almost always decreases as the threshold rises, but this is not
//     guaranteed: dropping a weak marker can avoid a merge that was removing a strong one. A
//     candidate with as many or more scenes than the previous kept one is simply skipped.
//   - Two candidates with the same number of scenes but different boundaries: the second one is
//     skipped whatever minDrop is (a drop of 0 never satisfies minDrop >= 1). Same count, slightly
//     shifted cuts: not worth a search pass.
func FilterCandidatesByDrop(candidates []Candidate, minDrop int) (kept []Candidate) {
	if len(candidates) == 0 {
		return
	}
	kept = make([]Candidate, 1, len(candidates))
	kept[0] = candidates[0]
	for _, candidate := range candidates[1:] {
		if len(kept[len(kept)-1].Scenes)-len(candidate.Scenes) >= minDrop {
			kept = append(kept, candidate)
		}
	}
	return
}
