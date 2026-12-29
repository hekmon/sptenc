# core: the QP search

How `core` decides at which QP each segment is kept, and why. For who changes the package; a program importing it reads its package doc (`go doc github.com/hekmon/sptenc/core`).

1. [The search](#the-search)
2. [QP, not CRF](#qp-not-crf)
3. [Segments searched at once](#segments-searched-at-once)
4. [The CAMBI walk](#the-cambi-walk)
5. [The caches](#the-caches)
6. [No ffmpeg in core](#no-ffmpeg-in-core)

## The search

`FindAllSegmentsQP` finds, for each segment, the highest QP (the smallest file) whose encode passes every VMAF threshold enabled. `searchSegmentQP` does it in three steps:

1. **Start** at the mean QP the cache gives.
2. **Bracket**: step away from that mean, one standard deviation further at each encode, until one QP passes and a higher one fails.
3. **Interpolate**: inside the bracket, `Predictor` forecasts the VMAF of the QPs not encoded yet (one Fritsch-Butland curve per statistic), and the highest one forecast to pass is encoded next.

It takes 3 to 5 encodes per segment, a little under 4 on average with most encoders ([attempts per segment](../BENCHMARKS.md#gates-on-the-two-contents)).

What must stay true:

- **A forecast only chooses the next encode.** The QP kept was encoded, counted and measured, and so was the next one up, which failed (nothing is above the encoder's highest QP). Do not skip an encode on a forecast.
- **There is no cap on the attempts.**
- **Every encode is counted before it is measured** (`segmentQP`). An encoder can drop a frame and end without an error; VMAF then pairs every later frame with the wrong one, and its score misleads the search. A short encode is made again once, then fails the segment.
- **When no QP passes**, the lowest one is kept: a *best effort*, warned of and counted.

The search assumes that VMAF falls as the QP rises. Where that breaks (see [below](#qp-not-crf)), the QP kept still passes its measure, but a higher one could too; and a segment can end as a best effort at the lowest QP although one above it passes (the comment of `searchSegmentQP`).

The phases are written out one after the other on purpose. The edge cases are at the ends of the QP range and on QPs already encoded: a helper hiding them would make them harder to check.

Interpolating saves little over bisecting the bracket, and how much depends on the content. The benchmark in the comments of `predictor.go` is where Fritsch-Butland was chosen among four curves. Its totals predate the cache of the run and say nothing of today's cost.

## QP, not CRF

Every encoder is driven by a constant QP. The search needs a dial that gives the same encode twice and a score that falls as it rises. QP does, and CRF does too: **CRF is not too noisy to be searched**. The reasons are others:

- **One dial for every encoder.** Hardware encoders have no CRF. The QP ranges and the caches rest on that single dial.
- **One judge of quality.** CRF moves bits by the encoder's own model of perception, which is not VMAF. Here the cuts and the search decide where the quality goes, and a segment cut on its shot boundaries leaves little for a rate control to do.

This does not say that QP makes the smaller file: that depends on the content. CRF was measured on the CPU encoders, on three synthetic clips, against a constant QP at the same VMAF ([figures](../BENCHMARKS.md#crf-against-constant-qp)):

- `libx265`: from 7% smaller to 49% larger. Its cu-tree helps; its adaptive quantization spends bits VMAF does not see, most of all on grain.
- `libsvtav1`: from 19% smaller to the same size. ffmpeg's `-qp` turns its adaptive quantization off (`aq-mode` 0), `-crf` leaves it on (`aq-mode` 2).

That is not enough to change a dial every encoder shares. Reopening it takes real content and several clips of different temporal structures, since a single clip can prove anything. A CRF mode, or a mix of both, is not a flag to add: it is a second dial, with its own range and its own statistics, and nothing like it on the hardware encoders.

Fidelity, the score gated, never rose with the QP on the 20 real segments measured. Two exceptions are known:

- the model's original score, on a source that is banded already ([figures](../BENCHMARKS.md#sources-against-themselves));
- fidelity itself, on synthetic pictures costing little: smooth gradients of a few hundred bytes per frame ([figures](../BENCHMARKS.md#the-cambi-gate-on-smooth-gradients)), flat color bars ([figures](../BENCHMARKS.md#a-score-that-does-not-fall-as-the-qp-rises)).

## Segments searched at once

One segment at a time by default, more with `QPSearchConfig.NbConcurrentSegments` (`-C`), with every encoder. **The results are the same whatever the value, wherever the score falls as the QP rises**: only the time taken changes ([checked](../BENCHMARKS.md#concurrent-segments-with-a-cpu-encoder) down to the checksum of the video, the [VMAF scores](../BENCHMARKS.md#vmaf-scores-from-one-run-to-the-next) too). An encoder whose encodes disturb each other keeps them apart itself: VideoToolbox's does, with a lock in [its function](../ffmpeg/README.md#videotoolbox). `hevc_d3d12va` was checked on an NVIDIA GPU alone ([figures](../BENCHMARKS.md#d3d12va-encodes-of-sptenc)), `av1_vaapi` was not; `cmd/concurrency-check` does it on any machine.

**Where the score does not fall as the QP rises, the QP kept can differ** ([measured](../BENCHMARKS.md#a-score-that-does-not-fall-as-the-qp-rises)). The first QP tried on a segment comes from the segments finished before it and from the runs before (the history on disk), so `-C` can change it, and so can a second run of the same command. From there on the search follows one path between a QP that passes and one that fails. Where several QPs pass right below one that fails, the path decides which of them is found. The one kept was encoded and measured in every case: it passes the gates, or the segment is a best effort, said to be one, which another start could have spared.

Do not add to this: nothing else a search returns may depend on what runs beside it. Starting every segment from the middle of the QP range would remove the difference, and with it what the segments learn from each other ([the caches](#the-caches)), for synthetic pictures: real segments [fell](#qp-not-crf) as the QP rose.

- **The default stays 1.** The right value depends on the sessions the GPU allows, the cores and the memory: it is the user's to choose. A goroutine per segment would run into those limits at once.
- **A CPU encoder gains too.** One `libx265` encode starts a thread per logical CPU and still does not fill a machine of many cores. Holding it to the physical cores was measured and rejected: the same output, 10% slower ([figures](../BENCHMARKS.md#concurrent-segments-with-a-cpu-encoder)).
- **A value chosen for a GPU says nothing of what the CPU can take.** With a GPU encoder, the CPU decodes the master and computes VMAF, and is the ceiling ([figures](../BENCHMARKS.md#search-time)).

It is a pool of workers (`errgroup`). Every callback carries the number of its worker, for a display to tell them apart.

## The CAMBI walk

Once the VMAF search has found its QP, `searchSegmentCAMBI` measures the banding the encoder added there. Most segments pass, and nothing more is encoded. Otherwise the QP goes down **one at a time** until one passes both the VMAF and the CAMBI thresholds.

Rejected, the reasons in the comment of the function:

- **Measuring the banding in every pass of the search**: every segment would pay for what a walk rarely needs, and a value measured lower down lets the walk skip nothing.
- **Larger steps, or a forecast**: the banding added is not monotonic in the QP, so a jump can land below the highest QP that passes.
- **A cache for the walk**: it starts right below the QP found and steps by one, so there is nothing to learn.

When no QP passes both, the threshold on the worst frame is given up first, then the one on the mean, and the highest QP passing what is left is kept: a best effort must not buy size for a threshold nothing meets. Finding out takes the walk down to the lowest QP.

Why the VMAF thresholds apply to fidelity, and the banding is gated apart, is in [ffmpeg/README.md](../ffmpeg/README.md#vmaf).

## The caches

The search and its cache are a loop. The search starts a segment from two numbers, a mean QP and a standard deviation: where it encodes first, and how far it steps. The QP the VMAF search ends on goes back into the cache, and moves the start of the next segment. Every standard deviation of error in the mean is one more encode, on every segment, for as long as the mean is wrong.

An example, on a segment where 22 passes and 23 fails:

| Start | Bracket | Then | Encodes |
|---|---|---|---|
| mean 30, deviation 4 (other files) | 30 fails, 26 fails, 22 passes | 23 fails | 4 |
| mean 23, deviation 3 (this file) | 23 fails, 20 passes | 22 passes | 3 |

(4 for the second one too when the forecast lands on 21 first.)

Two caches are layered:

- **`StatsCacheHistory`**, on disk, holds one entry per encode: its mean, its deviation and its number of segments. `encode` writes it once, at its end; the search only reads it.
- **`EphemeralStatsCache`**, in memory, wraps it for one search. Each segment done is added to it, and every worker reads it when it starts a segment. This is where the learning happens.

**The history weighs one segment, however many files it holds** (`NewEphemeralStatsCache`). It describes other files; the segments done are the only measurements of this one, and must take over at once. Giving the history its real weight was measured and rejected: it costs far more on a file unlike the others than it gains on one like them ([figures](../BENCHMARKS.md#the-weight-of-the-caches-seed)). So `StatsCache.Snapshot` returns no weight, on purpose: do not add one. Weighting the runs by their segments inside the file is another matter: that is how past files are averaged together.

**The history is cheap insurance for the first segments**, a better guess than the middle of the QP range. Richer statistics on disk would gain little, the file overriding them within a handful of segments.

**The caches learn the QP of the VMAF search, never the one a CAMBI walk ended on** (`QPSearchResults.VMAFSearchQPs`): it is what their start predicts. So the CAMBI thresholds are not in the name of the file, and runs with different ones share it.

**What moves the QPs is in the file name** (`computeCacheStatsFileName`): the encoder, as its `Name` gives it (`hevc_d3d12va~bf0` is `hevc_d3d12va` [without B-frames](../pipeline/README.md#the-adapter)), the VMAF model, a mark when the model's original score is gated, the eight thresholds, and the user's profile. A threshold changed by 0.1 starts a new history, on purpose, and so does another model, an HDR one included. The thresholds and the profile are in URL-safe Base64, so that the name reads back without ambiguity and every file system takes it.

**Limit:** segments searched at once can not learn from each other. The first ones all start from the history, which costs encodes only when it is wrong.

## No ffmpeg in core

`core` sees the encoders through one interface, `SegmentEncoder` (`interfaces.go`), and owns the types it speaks in: `VideoStream`, `VMAFStats`, `BandingStats`, `VMAFMeasures`, `ProgressStats`. `pipeline.EncoderAdapter` implements it with the functions of `ffmpeg`. A change of the interface is a change of both packages.

**Do not import `ffmpeg` here.** The decoupling is what lets the search be tested without a process: `mockEncoder` (`qpsearch_test.go`) returns the VMAF and the banding a test gives it for each QP, writes dummy files, and records every call. The guarantees sptenc makes are decided in this package, and those tests are their proof: **a change here comes with a test**.
