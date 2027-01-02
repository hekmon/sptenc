# Split Encoder - Benchmarks

The measurements behind the quality, banding, search time, file size and disk space figures of the [README](README.md) and the [manual](MANUAL.md). One machine for most runs, the others named in [Setup](#setup), two contents for most figures, others named in the sections that use them, synthetic clips: they tell what happened there, not what will happen on yours.

1. [Setup](#setup)
2. [Gates on the two contents](#gates-on-the-two-contents)
3. [Search time](#search-time)
4. [Encoders](#encoders)
5. [NVENC adaptive quantization](#nvenc-adaptive-quantization)
6. [NVENC lookahead](#nvenc-lookahead)
7. [VideoToolbox](#videotoolbox)
8. [Banding](#banding)
9. [Synthetic clips](#synthetic-clips)
10. [Segments of one frame](#segments-of-one-frame)
11. [Pre-split segments of different picture sizes](#pre-split-segments-of-different-picture-sizes)
12. [Pre-split segments differing in another property](#pre-split-segments-differing-in-another-property)
13. [Pre-split segments holding their video at another index](#pre-split-segments-holding-their-video-at-another-index)
14. [Pre-split segments that do not decode alone to what their merge holds](#pre-split-segments-that-do-not-decode-alone-to-what-their-merge-holds)
15. [Frames of a pre-split directory against the original file](#frames-of-a-pre-split-directory-against-the-original-file)
16. [Files of a concat differing in a property](#files-of-a-concat-differing-in-a-property)
17. [Minimum picture sizes](#minimum-picture-sizes)
18. [Scene detectors per shot](#scene-detectors-per-shot)
19. [TransNetV2's speed](#transnetv2s-speed)
20. [TransNetV2's threads](#transnetv2s-threads)
21. [TransNetV2's input frames](#transnetv2s-input-frames)
22. [TransNetV2's probabilities against PyTorch's](#transnetv2s-probabilities-against-pytorchs)
23. [Children of a sptenc killed without notice](#children-of-a-sptenc-killed-without-notice)
24. [The processes sptenc starts: priorities, windows, signals](#the-processes-sptenc-starts-priorities-windows-signals)
25. [Concurrent segments with a CPU encoder](#concurrent-segments-with-a-cpu-encoder)
26. [VMAF scores from one run to the next](#vmaf-scores-from-one-run-to-the-next)
27. [Hardware decoding against the software decode](#hardware-decoding-against-the-software-decode)
28. [Segment durations at the concat](#segment-durations-at-the-concat)
29. [A source cut between two keyframes at the remux](#a-source-cut-between-two-keyframes-at-the-remux)
30. [The start of a file at the remux](#the-start-of-a-file-at-the-remux)
31. [Audio Matroska can not hold](#audio-matroska-can-not-hold)
32. [Audio starting late in its file](#audio-starting-late-in-its-file)
33. [A video starting late in its file](#a-video-starting-late-in-its-file)
34. [Memory of the remux](#memory-of-the-remux)
35. [Block durations of the remuxed video](#block-durations-of-the-remuxed-video)
36. [Covers and the streams ffmpeg maps](#covers-and-the-streams-ffmpeg-maps)
37. [Files of a concat holding packets before their start](#files-of-a-concat-holding-packets-before-their-start)
38. [A declared frame rate against the frames' own](#a-declared-frame-rate-against-the-frames-own)
39. [Error lines of counting a source off the frame grid](#error-lines-of-counting-a-source-off-the-frame-grid)
40. [CRF against constant QP](#crf-against-constant-qp)
41. [A lossless HEVC master against FFV1](#a-lossless-hevc-master-against-ffv1)
42. [The weight of the cache's seed](#the-weight-of-the-caches-seed)
43. [PQ sources and the HDR models](#pq-sources-and-the-hdr-models)
44. [An HDR source through the SDR models](#an-hdr-source-through-the-sdr-models)
45. [Chroma locations](#chroma-locations)
46. [The colours VideoToolbox writes](#the-colours-videotoolbox-writes)
47. [Gray sources in limited range](#gray-sources-in-limited-range)
48. [`hevc_d3d12va` on an NVIDIA GPU](#hevc_d3d12va-on-an-nvidia-gpu)
49. [`hevc_vaapi` on an Intel GPU](#hevc_vaapi-on-an-intel-gpu)
50. [Odd picture sizes](#odd-picture-sizes)
51. [Packets `av1_nvenc` cuts short](#packets-av1_nvenc-cuts-short)
52. [The sequence header in the track of an AV1 encode](#the-sequence-header-in-the-track-of-an-av1-encode)

## Setup

- **Machines:** AMD Ryzen 9 9950X3D (16 cores, 32 threads), NVIDIA RTX 5090, Linux under WSL2 on Windows, ffmpeg n9.0.2 with libvmaf f85a8536 (a September 2026 build), for every run but those whose section names another machine: `hevc_vaapi`'s, on an Intel Core i7-14700T and its integrated GPU (Linux, iHD driver 26.3.2, ffmpeg n9.0.2; see [Encoders](#encoders) and [Two encodes at once](#two-encodes-at-once); with iHD 26.4.3 in [`hevc_vaapi` on an Intel GPU](#hevc_vaapi-on-an-intel-gpu)), and those on an Apple M4 Max, VideoToolbox's (see [VideoToolbox](#videotoolbox)) and the runs of [Segments of one frame](#segments-of-one-frame) but its `av1_nvenc` run, [Pre-split segments of different picture sizes](#pre-split-segments-of-different-picture-sizes), [Pre-split segments differing in another property](#pre-split-segments-differing-in-another-property), [Pre-split segments holding their video at another index](#pre-split-segments-holding-their-video-at-another-index), [Files of a concat differing in a property](#files-of-a-concat-differing-in-a-property), [The same sizes on an Apple M4 Max](#the-same-sizes-on-an-apple-m4-max), [Scene detectors per shot](#scene-detectors-per-shot), [NEON, Apple M4 Max](#neon-apple-m4-max), the arm64 part of [Fused multiply-adds, on both machines](#fused-multiply-adds-on-both-machines), the second machine's runs in [TransNetV2's threads](#transnetv2s-threads) and [TransNetV2's probabilities against PyTorch's](#transnetv2s-probabilities-against-pytorchs), [The counts through a hardware decoder](#the-counts-through-a-hardware-decoder) of [Frames of a pre-split directory against the original file](#frames-of-a-pre-split-directory-against-the-original-file), the two darwin/arm64 parts of [Children of a sptenc killed without notice](#children-of-a-sptenc-killed-without-notice), and the runs that name it in the other sections. Those of 2026-12-28 on that machine that link here ran, unless they say otherwise, on macOS 27.2.1 (build 26B131), with Homebrew ffmpeg 9.1, libvmaf reporting itself as 3.2.0, MKVToolNix v104.0 and sptenc built from `4a53410`, on synthetic clips, other work running on the machine.
- **Contents:** two 8-bit 1080p Blu-ray remuxes at 23.976 fps. A 26 min anime episode with dark gradients (37,393 frames, cut in 163 segments at threshold 8.0055) and a 101 min live-action film (145,397 frames, 225 segments at threshold 10), both by `scdet` with the 5 s minimum segment length, sptenc's defaults at the time (both since removed: see [Scene detectors per shot](#scene-detectors-per-shot)). Every run of a content on the first machine encoded the very same segments; the runs on the other machines cut the episode from its source, with builds cutting a few segments differently, and are compared on the segments cut the same way. Source files of 4.04 and 23.77 GiB, lossless FFV1 masters of 14.29 and 59.30 GiB (33.0 and 35.2 GiB per hour). A third content, another live-action film, serves the comparison of the scene detectors only (see [Scene detectors per shot](#scene-detectors-per-shot)).
- **Runs:** `hevc_nvenc` with `-C 6` (in [Encoders](#encoders), `libx265` with `-C 3`, `hevc_vaapi` and `hevc_videotoolbox` with `-C 2`), a cold cache for each run (an empty cache directory), a harmonic mean gate unless said otherwise. sptenc v0.1.0 for the v0 runs, development builds of v0.2.0 for the others. NVENC ran with its adaptive quantization on, which sptenc has since turned off, except in the runs labeled AQ off (see [NVENC adaptive quantization](#nvenc-adaptive-quantization)). The NVENC encodes made by sptenc before 2026-12-24 ran with `-rc-lookahead 32`, as those of today do for every source but a PQ one (see [NVENC lookahead](#nvenc-lookahead)).
- **Scores of the outputs:** each output scored against its source (or its lossless master, the same pictures), the whole file at once, then split back into its segments.
- **Durations** of the encode runs are wall clock times, read from the timestamps of the logs. The Linux kernel of the first machine had its clock tick adjusted, running from 3% slow to 10% fast depending on the day, and every duration measured on it ran with it, the ones sptenc prints included: only the timestamps follow the host's clock.

## Gates on the two contents

The v0.6.1 runs are sptenc v0.1.0. "v1 original" gates on the score of `vmaf_v1.0.16_3d0h` as the model computes it, CAMBI included (`--vmaf-original`), "fidelity" on the same model with its CAMBI term set to zero, the default (see [Fidelity and banding](MANUAL.md#fidelity-and-banding)). Mean QP is weighted by the frame count of each segment, scores are harmonic means over the whole file, an empty cell a score that was not measured.

**Anime episode**

| Gate | Video stream | Against v0.1.0 | Mean QP | Attempts per segment | Best effort | v0.6.1 | v1 original | Fidelity |
|---|---|---|---|---|---|---|---|---|
| v0.6.1 at 93 | 175.0 MiB | | 26.6 | 3.79 | 0 | 93.40 | 90.99 | |
| v1 original at 93 | 283.4 MiB | +62% | 23.5 | 3.99 | 0 | 95.03 | 93.31 | |
| v1 original at 95 | 845.4 MiB | +383% | 19.1 | 4.33 | 2 | 96.44 | 95.21 | 96.72 |
| Fidelity at 93 | 200.9 MiB | +15% | 25.8 | 3.72 | 0 | 94.05 | 92.02 | 93.36 |
| Fidelity at 95 | 299.8 MiB | +71% | 22.7 | 3.88 | 0 | 95.51 | 93.89 | 95.29 |
| Fidelity at 93, AQ off: the default | 176.5 MiB | +1% | 24.4 | 3.92 | 0 | 94.32 | 92.15 | 93.43 |

**Live-action film**

| Gate | Video stream | Against v0.1.0 | Mean QP | Attempts per segment | Best effort | v0.6.1 | v1 original | Fidelity |
|---|---|---|---|---|---|---|---|---|
| v0.6.1 at 93 | 1687.7 MiB | | 24.5 | 3.70 | 0 | 93.40 | 90.13 | |
| v1 original at 93 | 3387.1 MiB | +101% | 21.2 | 3.70 | 0 | 95.62 | 93.42 | |
| v1 original at 95 | 6372.0 MiB | +278% | 18.3 | 3.89 | 2 | 96.97 | 95.36 | 96.29 |
| Fidelity at 93 | 2587.6 MiB | +53% | 22.5 | 3.54 | 0 | 94.96 | 92.42 | 93.48 |
| Fidelity at 95 | 4440.9 MiB | +163% | 19.9 | 3.67 | 0 | 96.39 | 94.51 | 95.42 |
| Fidelity at 93, AQ off: the default | 1820.4 MiB | +8% | 20.7 | 3.78 | 0 | 95.14 | 92.11 | 93.37 |

The default of v0.2.0, fidelity at 93 with the CAMBI gate at a mean of 1, gave the output of fidelity at 93 on both contents with AQ on, packet for packet: the gate lowered no segment. With AQ off, it lowered none either (see [NVENC adaptive quantization](#nvenc-adaptive-quantization)). At the default, the video stream averages 0.95 Mb/s on the episode and 2.52 Mb/s on the film.

Per segment, at 93:
- **v1 original against v0.1.0:** v1 lowered the QP of 153 segments out of 163 on the episode (by up to 12) and raised it on 7, of 216 out of 225 on the film (by up to 11) and raised it on one. Most lost 2 to 5 QP (69% of the episode's segments, 80% of the film's), about 3 on average on both. The segments that lost exactly 3 grew 1.44 times on the episode, 1.93 times on the film.
- **Fidelity against v0.1.0:** lower on 108 segments of the episode, equal on 33, higher on 22 (from 5 below to 7 above); lower on 195 of the film, equal on 25, higher on 5 (from 6 below to 2 above). v0 scores 93 or more the segments holding 83.5% of the episode's frames and 98.9% of the film's. Below it on the episode: the end credits, text on black, where v1 is more lenient than v0 (v0 88.0 to 91.2), and 17 segments within 0.9 of it.
- **Best efforts:** the two segments per content that no QP could pass with the original score at 95 peak at 94.05 to 94.94, their lowest QP scoring below the peak (see [the banded sources](#sources-against-themselves)), and end at QP 0 with a stream 1.6 to 1.9 times the size of their peak's (which segment gave which is not recorded). Fidelity at 95 has none.

At 95, v0 scores 95 or more the segments of fidelity holding 65.1% of the episode's frames (117 segments out of 163) and 93.8% of the film's (208 out of 225).

Fidelity at 92, run once on each content in the night before the analysis of 2026-09-27, with `hevc_nvenc -C 6` and a cold cache (AQ not recorded), to see whether a fidelity gate finds the sizes of v0.1.0: 177.4 MiB on the episode (+1.3% against v0.1.0), 2013.2 MiB on the film (+19.3%). v0 scores the outputs 93.31 and 94.19, and below 93 the segments holding 40.2% of the episode's frames and 20.5% of the film's (16.5% and 1.1% at fidelity 93). Their mean QP and attempts are not recorded.

The master profile of the manual, a mean of 99 and a minimum of 94, estimated on the 20 segments encoded every 2 QPs from 0 to 40 for [the banding survey](#sources-against-themselves), fidelity's harmonic mean standing for its mean (it is never higher): at the highest QP reaching 99, the worst frame is at 95.1 to 98.6 on 19 segments, and at 91.7 on the last one, which a minimum of 93 takes 2 QPs lower and one of 94 4 QPs lower. Over the 20 segments, a minimum of 93 adds 0.7% to the size a mean of 99 gives alone, one of 94 1.7%. At those QPs, they add 0.009 of banding at most on average over their frames (0.78 on the worst frame): no CAMBI mean threshold from 0.1 to 1 lowers any of them (NVENC ran with AQ on). With AQ off, the film segment that adds 0.80 at the default adds nothing from QP 14 down, and this profile keeps QP 8 for it. On the [smooth gradients](#the-cambi-gate-on-smooth-gradients), a mean of 0.25 takes the `hevc_nvenc` ramp from QP 19 (0.39) to 18 (0.24), where 0.5 keeps 19, and both take the `libx265` clean sky, which adds 1.12 at QP 14, down to QP 8 (0.06, 1.11 times the size, sampled every 2 QPs); the grainy sky and the vignette reach fidelity 99 at no QP, with `hevc_nvenc` as with `libx265`.

The small files profile of the manual, a p25 of 88 and a p1 of 82 with the harmonic mean off, on the same 20 segments, encoded with sptenc's `hevc_nvenc` arguments (AQ off) at every QP from 12 to 46 through its encoder adapter, each encode scored as sptenc scores it. The QP a profile keeps is the highest passing all its gates; the CAMBI gate, at a mean of 1, then lowered none. Data summed over the 20 segments, against the default; scores averaged over the segments, at the QPs kept:

| Profile | Data | Mean QP | Harmonic mean | p1 | Worst frame |
|---|---|---|---|---|---|
| Harmonic mean 93, the default | 1 | 23.20 | 93.47 | 87.47 | 87.10 |
| p25 88 + p1 82 | 0.67 | 26.05 | 90.90 | 84.35 | 83.97 |
| p25 88 alone | 0.62 | 26.50 | 90.44 | 83.48 | 82.97 |
| p25 88 + worst frame 82 | 0.68 | 25.95 | 91.04 | 84.64 | 84.24 |
| Harmonic mean 90 | 0.63 | 26.25 | 90.61 | 83.41 | 82.95 |
| Harmonic mean 88 | 0.52 | 27.90 | 88.75 | 80.80 | 80.32 |
| Harmonic mean 85 | 0.39 | 30.20 | 85.75 | 76.44 | 75.75 |

The p1 lowered the QP of 4 segments, by 2 or 3, for 7% more data than the p25 alone. On two of them, the default keeps a higher QP, its harmonic mean passing with the worst frames far below: segment 73 of the episode at QP 27 (harmonic mean 93.23, p1 77.90), where the small files profile keeps QP 24 (p1 85.21, 1.37 times the default's size), and segment 114 at QP 30 (93.59, p1 81.00), where it keeps QP 29 (p1 82.58) with its worst frame at 80.82: a worst frame threshold of 82 would take it one QP lower.

The same profile on the two whole contents, run as the default was (`hevc_nvenc -C 6`, the same pre-cut segments, a cold cache). The whole run counts everything after the segments: the search, the merges, the frame counts, the final VMAF and the remux.

| Content, profile | Video stream | Bitrate | Mean QP | Attempts per segment | Search | Whole run | Fidelity: harmonic mean, p1, worst frame | Banding added: mean, worst frame |
|---|---|---|---|---|---|---|---|---|
| Episode, the default | 176.5 MiB | 0.95 Mb/s | 24.4 | 3.92 | 19m10s | 27m37s | 93.43, 86.36, 54.74 | 0.0038, 3.04 |
| Episode, small files | 144.9 MiB | 0.78 Mb/s | 27.3 | 3.94 | 19m37s | 28m18s | 90.98, 84.30, 67.77 | 0.0025, 2.35 |
| Film, the default | 1820.4 MiB | 2.52 Mb/s | 20.7 | 3.78 | 1h13m41s | 1h50m2s | 93.37, 84.21, 53.52 | 0.0138, 6.30 |
| Film, small files | 1186.1 MiB | 1.64 Mb/s | 23.0 | 3.64 | 1h8m3s | 1h43m23s | 91.36, 83.24, 75.83 | 0.0402, 5.01 |

The small files profile made the video 18% smaller on the episode and 35% on the film. Against the default, it kept a higher QP on 144 of the episode's 163 segments and 200 of the film's 225 (3.3 and 3.4 higher on average), the same on 8 and 18, and a lower one on 11 and 7: at the default's QP, those fail a p1 of 82 or a p25 of 88, which the default's harmonic mean let through, the end credits of the film among them (QP 28 against 37). The worst frame of each file rose, from 54.74 to 67.77 and from 53.52 to 75.83. The CAMBI gate lowered 5 segments of the film by 2 to 4 QPs (11 more encodes), where it lowered none at the default: segments 136 to 142, around the one adding 0.80 at the default (see [The default on the two contents](#the-default-on-the-two-contents)), the higher QPs adding more.

## Search time

The search alone, wall clock, `hevc_nvenc -C 6`, harmonic mean 93, AQ on but in the last row:

| VMAF | Episode | Film | CPU busy (episode, film) |
|---|---|---|---|
| v0.6.1 on the GPU, `libvmaf_cuda` (sptenc v0.1.0) | about 11m35s ¹ | | |
| v0.6.1 on the CPU (sptenc v0.1.0) | 16m35s | 1h2m53s | 87%, 86% |
| v1 original | 17m46s | 1h3m19s | 81%, 79% |
| Fidelity | 16m19s ² | 1h4m24s | 81%, 78% |
| Fidelity and the CAMBI gate | 18m20s, 18m51s ³ | 1h12m2s, 1h13m41s ³ | 83%, 79% |
| Fidelity, CAMBI measured in every attempt ⁴ | 19m18s | 1h17m29s | 87%, 82% |
| Fidelity and the CAMBI gate, AQ off: the default | 19m10s | 1h13m41s ⁵ | 85%, 82% |

¹ Its log has no timestamps: sptenc printed 11m13s, corrected by the ratio of that run's printed total to its wall clock total (0.968).
² Two runs, in the evening then at night: 16m22s and 16m16s, the same QPs on every segment and the same video.
³ Two runs, a development build at night, then the implementation in the evening: the same ffmpeg commands (compared with `--debug` on a synthetic clip), the same QPs on every segment and the same video.
⁴ Not what sptenc does: the CAMBI gate measures the banding once per segment, at the QP the VMAF search found (see [Fidelity and banding](MANUAL.md#fidelity-and-banding)).
⁵ The same time, to the second, as the evening run of fidelity and the CAMBI gate with AQ on, in the notes made from the logs of both runs. The logs were not kept: whether the two runs took the same time or one figure was copied for the other could not be checked again.

Measured once per segment, the CAMBI gate added 12 to 15% to the search time and 14 to 17% to the CPU time, depending on the runs compared. On the episode, 12.7% and 14.2% against the fidelity run of the same night, 15.2% and 17.2% for the evening run against the evening fidelity run of the day before. On the film, 14.4% and 16.3% evening against evening (11.9% and 14.2% for the night run against the evening fidelity run). The same work does not always take the same time on that machine: the evening runs of fidelity and the CAMBI gate (AQ on) took 2.8% (episode) and 2.3% (film) longer than the night ones, and the evening fidelity run of the episode 0.6% longer than the night one (up to about 3% along the way). Measured in every attempt, the banding added 18.6% to the search time and 26.0% to the CPU time of the episode, against the fidelity run of the same night, and 20.3% and 27.3% on the film (its morning run against the evening fidelity run). On each content, the fidelity runs above, with and without the CAMBI gate, gave the same QP on every segment and packet-identical video streams, and both ways of measuring the banding the same values at the QPs kept. NVENC was busy 21 to 26% of the time in every run computing VMAF on the CPU (37% with `libvmaf_cuda`): the CPU is what limits a GPU search, decoding the lossless intermediate twice per attempt (once for the encode, once as the VMAF reference) and computing VMAF.

Where that CPU time goes, per 1080p frame, on a segment of the episode (886 frames, both inputs decoded beforehand, 16 threads, the mean of 3 runs): libvmaf spent 0.056 CPU-seconds with v0.6.1, 0.036 with the v1 original score, 0.035 with fidelity and 0.020 on the added banding alone. Decoding the FFV1 intermediate took 0.030 (0.046 with 12 segments decoded at once), and an attempt decodes it twice: more than VMAF itself.

## Encoders

The episode (the film was not encoded with `libx265`), at the default (fidelity at 93, the CAMBI gate at a mean of 1) and gated on the v1 original score at 93. On the first machine, `libx265` with `-C 3` (decoding on NVDEC) and `hevc_nvenc` with `-C 6`, at sptenc's presets (slow and p7), `hevc_nvenc` with its adaptive quantization off, as sptenc runs it, and on, as in the other sections. On the Core i7-14700T, with its integrated GPU, `hevc_vaapi` with `-C 2`, at ffmpeg's settings: a keyframe at most every 120 frames, B-frames, and the driver's own speed and quality level (`-compression_level` is not set). On the M4 Max, `hevc_videotoolbox` with `-C 2`, its encodes one at a time (see [Two encodes at once](#two-encodes-at-once)), at ffmpeg's settings but for its keyframe interval and B-frames (see [VideoToolbox](#videotoolbox)):

| Encoder, gate | Search | Video stream | Attempts per segment | Mean QP | CPU busy |
|---|---|---|---|---|---|
| `libx265`, default | 1h2m6s | 170.5 MiB | 3.88 | 25.9 | 88% |
| `hevc_nvenc`, default | 19m10s | 176.5 MiB | 3.92 | 24.4 | 85% |
| `hevc_vaapi`, default, on the i7-14700T | 52m19s | 204.7 MiB | 3.74 | 24.4 | 66% |
| `hevc_videotoolbox`, default, on the M4 Max | 46m16s | 220.0 MiB | 4.79 | 23.7 ¹ | 97% |
| `hevc_nvenc` with AQ on, default | 18m20s, 18m51s | 200.9 MiB | 3.72 | 25.8 | 83% |
| `hevc_nvenc` with AQ on, v1 original | 17m46s | 283.4 MiB | 3.99 | 23.5 | 81% |
| `libx265`, v1 original | 1h1m14s | 196.5 MiB | 3.96 | 24.7 | 90% |

¹ The HEVC QP written in its stream, the same on every frame of a segment (see [A constant QP in uneven steps](#a-constant-qp-in-uneven-steps)). The QPs of the search, VideoToolbox's quality setting inverted, averaged 43.5.

At the default, the `libx265` stream is 3% smaller than the `hevc_nvenc` one, for a search 3.2 times as long on the same machine: smaller on 115 segments out of 163, larger on 48 (from 42% smaller to 43% larger). It was 15% smaller than the `hevc_nvenc` stream with AQ on, and 31% gated on the original score: fidelity made the `hevc_nvenc` stream (AQ on) 29% smaller than the original score did, the `libx265` one 13% (it raised the QP of `libx265` on 120 segments out of 163 and lowered none). The `libx265` stream is 17% smaller than the `hevc_vaapi` one, smaller on 149 of the 160 segments cut the same way (from 61% smaller to 62% larger), and the `hevc_nvenc` stream 14% smaller. It is 23% smaller than the `hevc_videotoolbox` one, smaller on 154 of the 156 segments cut the same way (from 62% smaller to 18% larger), and the `hevc_nvenc` stream 20% smaller. The `hevc_vaapi` and `hevc_videotoolbox` runs cut the episode from its source, with builds cutting 3 and 7 segments differently, on machines where `libx265` did not run: their times say nothing of what a CPU final encode would cost there. At the default, the CAMBI gate lowered no segment of any of the four encoders; the banding `libx265` added is 0.0045 on average over the frames and 3.64 on its worst frame (`hevc_nvenc`: 0.0038 and 3.04, and 0.0017 and 2.70 with AQ on; `hevc_vaapi`: 0.0054 and 2.90; `hevc_videotoolbox`: 0.0063 and 3.03).

## NVENC adaptive quantization

Under constant QP, NVENC honors its adaptive quantization: the QP asked for becomes a base, lowered where NVIDIA's model of the eye wants more bits. The 20 segments sampled for [the banding survey](#sources-against-themselves), encoded with sptenc's arguments and both AQ flags on or off, each encode scored for fidelity and the added banding. The size reaching fidelity 93 is interpolated on a log scale between the highest QP passing and the next one: `hevc_nvenc` encoded at every QP within 6 of that boundary, `av1_nvenc` bisected over its 0–255 range.

| AQ off against on, size reaching fidelity 93 | `hevc_nvenc` | `av1_nvenc` |
|---|---|---|
| All 20 segments | −22% | −22% |
| Film (10 segments) | −25% | −29% |
| Episode (10 segments) | −14% | −7% |
| Per segment | −4% to −37% | −4% to −49% |

Each of the 20 segments was smaller with AQ off, with both encoders. With `hevc_nvenc`, AQ on made 1.57 times the data at the same QP (median of 260 encodes, 1.07 to 3.13 times) for one more point of fidelity (median, −0.13 to +3.21): AQ off needed 0 to 3 QPs lower to reach 93 and still made smaller files. The CAMBI gate lowered no segment in either setting, and on the grain over black of the episode (segment 140), AQ off added less banding, 0.005 on average against 0.048. At normal levels the encodes of the darkest segments look the same; with their levels stretched, AQ on turns that grain into more flat blocks than AQ off. On the synthetic gradients, AQ off adds more banding at the same QP, and the CAMBI gate walks them further down, to about the size AQ on reached (see [The CAMBI gate on smooth gradients](#the-cambi-gate-on-smooth-gradients)).

### The default on the two contents

The whole contents at the default, `hevc_nvenc -C 6` (the rows "AQ off: the default" of [Gates on the two contents](#gates-on-the-two-contents)), against the same runs with AQ on. AQ off made the video stream 12% smaller on the episode and 30% on the film, not on every segment: 9 of the episode's 163 segments came out larger (up to 17%), and 2 of the film's 225, its end credits among them (24% larger at a QP one higher). It lowered the QP of 125 segments of the episode and raised it on 8 (from 4 lower to 3 higher), lowered it on 215 of the film and raised it on 2 (from 5 lower to 1 higher), for 5% and 7% more attempts, and searches 4.5% and 2.3% longer than the night runs with AQ on (the film's time: see note ⁵ of [Search time](#search-time)).

It added more banding. The CAMBI gate lowered no segment in either setting:

| Per segment, both contents (388) | AQ off | AQ on |
|---|---|---|
| Added banding, mean above 0.1 | 9 | 0 |
| Highest mean | 0.80 | 0.07 |
| Worst frame above 1, 3 and 5 | 31, 5 and 1 | 10, 0 and 0 |
| Highest worst frame | 6.30 | 2.70 |

The segment at 0.80 is grain on a dark wall behind a face, in the film (QP 20; 0.017 at QP 22 with AQ on). Both settings remove the grain, AQ off leaves flatter patches: 75 frames above 1, in bursts of up to 8. With the levels stretched 16 times the difference is plain; at normal levels, on its worst frame (3.62), the encodes look alike. One QP lower it adds 0.52, two lower 0.24 (1.7 times the size), three lower 0.04. The 6.30 is a single frame at the end of a fade to black in the film's end credits: the source is nearly black there, and the encode, at QP 37, still carries the blocks of the frame before, a few codes above black.

Over the whole files, the added banding is 0.0038 on average over the frames and 3.04 on the worst frame of the episode (0.0017 and 2.70 with AQ on), 0.0138 and 6.30 on the film (0.0014 and 1.79). The sources rate 7.03 on average over the episode's frames and 6.28 over the film's (CAMBI not capped, as the final report gives it); the encode of the episode with AQ on rates 1.88, the encoder having smoothed most of the source's banding (the encodes with AQ off: not recorded). v0 scores the outputs 94.32 and 95.14 (94.05 and 94.96 with AQ on), and 93 or more the segments holding 92.5% of the episode's frames and 94.7% of the film's: below it, the end credits of both, the studio logo of the film, and 5 segments of the episode within 0.8 of it.

## NVENC lookahead

sptenc passes `-rc-lookahead 32` to `hevc_nvenc` and `av1_nvenc`, which turns on the driver's lookahead (ffmpeg's verbose log: `Lookahead enabled: depth 32, scenecut enabled, B-adapt enabled`; without the option it prints no such line), for every source. The same `encode` runs at the default (fidelity harmonic mean 93, the CAMBI gate at a mean of 1, threshold 0.3), built from one commit with the option and without it, nothing else changed, on animated SDR excerpts and on live-action PQ ones: without the lookahead the first came out 0.3% to 3.0% smaller, the second 1.7% to 11.8% larger.

### On animation

- **Machine:** the AMD Ryzen 9 9950X3D and RTX 5090 of [Setup](#setup), NVIDIA driver 621.47, Linux under WSL2, ffmpeg `N-130592-g2f9b44c128-20261223`, sptenc at commit `c00de8b`; `av1_nvenc` with its QP range starting at 1, as sptenc's has since (at 0 its driver refuses to open, and a search reaching it fails). Another workload ran on the machine at the same time: the durations are not compared.
- **Contents:** excerpts cut by a stream copy, the video alone. The anime episode of [Setup](#setup), two excerpts of 4 min (5,763 and 5,780 frames, 61 and 58 segments); a hand-drawn animated feature film, an 8-bit 1080p H.264 Blu-ray at 23.976 fps declaring no range nor matrix, two excerpts of 4 min (5,762 and 5,775 frames, 57 and 88 segments); a 4K animated short, ProRes 422 10-bit at 24 fps, one excerpt of 40 s (960 frames, 9 segments, `vmaf_v1.0.16_1d5h_2160`). Animation only, SDR only: the live-action excerpts measured are PQ ([On live action](#on-live-action)), and no live-action SDR content was measured.
- **Runs:** `-C 6`, an empty cache directory for each run, one run per setting and excerpt, two of each setting on the first excerpt of the episode and of the film. Per segment, the QP and the walk from the line sptenc prints when it is done, the size from the packets of the output (`ffprobe -show_entries packet=size`, summed over each segment's frames in file order); the scene cuts were the same with and without the option on every excerpt, so the segments are compared one to one.

| Excerpt | Encoder | Video stream, with → without | Fidelity harmonic mean | Fidelity, worst frame | Added banding, mean / worst frame | Segments lowered by the CAMBI gate (walk encodes) |
|---|---|---|---|---|---|---|
| Episode, 1 | `hevc_nvenc` | 27,455,807 → 27,266,207 bytes (−0.69%) | 93.290 → 93.240 | 61.11 → 57.04 | 0.00002 / 0.08 → 0.00008 / 0.34 | 0 → 0 |
| Episode, 2 | `hevc_nvenc` | 24,595,026 → 24,205,767 (−1.58%) | 93.448 → 93.453 | 80.14 → 79.78 | 0.0008 / 1.08 → 0.0015 / 1.21 | 0 → 0 |
| Film, 1 | `hevc_nvenc` | 30,573,533 → 30,468,788 (−0.34%) | 93.690 → 93.686 | 78.48 → 85.76 | 0.264 / 2.35 → 0.257 / 2.63 | 5 (7) → 5 (8) |
| Film, 2 | `hevc_nvenc` | 23,383,102 → 23,198,871 (−0.79%) | 93.961 → 93.975 | 81.42 → 82.48 | 0.290 / 2.93 → 0.282 / 2.91 | 19 (119) → 19 (108) |
| Short | `hevc_nvenc` | 191,060,635 → 185,417,965 (−2.95%) | 93.859 → 93.568 | 77.41 → 75.64 | 0.381 / 3.94 → 0.379 / 4.09 | 1 (8) → 1 (7) |
| Episode, 1 | `av1_nvenc` | 22,122,267 → 22,051,782 (−0.32%) | 93.073 → 93.086 | 63.45 → 58.90 | 0.00005 / 0.18 → 0.00005 / 0.18 | 0 → 0 |
| Film, 1 | `av1_nvenc` | 33,173,943 → 33,030,176 (−0.43%) | 93.632 → 93.638 | 80.97 → 86.65 | 0.384 / 2.46 → 0.377 / 2.94 | 7 (342) → 7 (332) |

Every segment passed the gates in every run, with no best effort, and the CAMBI gate lowered as many segments with and without the lookahead on every excerpt (the table above). Which ones was recorded on the first excerpt of the film (segments 14, 27, 32, 33 and 35 both ways) and on the short (segment 5 both ways, ending at QP 19 both ways): the same ones; it lowered none on the excerpts of the episode; on the second excerpt of the film and in the two `av1_nvenc` runs the counts alone were recorded. Per segment, without the lookahead against with it:

| Excerpt | Encoder | QP lower / equal / higher | Smaller / larger / byte-identical | Same QP: size ratio | Segments under 29 frames | 29 to 99 frames | 100 frames or more |
|---|---|---|---|---|---|---|---|
| Episode, 1 | `hevc_nvenc` | 17 / 44 / 0 | 19 / 12 / 30 | 0.899 to 1.000 | 13, +1.70% | 30, −2.69% | 18, −1.74% |
| Episode, 2 | `hevc_nvenc` | 17 / 41 / 0 | 23 / 10 / 25 | 0.889 to 1.000 | 7, +6.38% | 30, −1.71% | 21, −1.80% |
| Film, 1 | `hevc_nvenc` | 14 / 43 / 0 | 18 / 10 / 29 | 0.907 to 1.000 | 2, +0.23% | 32, +0.26% | 23, −0.65% |
| Film, 2 | `hevc_nvenc` | 18 / 70 / 0 | 25 / 12 / 51 | 0.850 to 1.001 | 6, −6.64% | 67, −0.90% | 15, +0.43% |
| Short | `hevc_nvenc` | 6 / 3 / 0 | 2 / 5 / 2 | 0.871 to 1.000 | 5, +3.28% | 2, +2.24% | 2, −3.63% |
| Episode, 1 | `av1_nvenc` | 30 / 31 / 0 | 16 / 18 / 27 | 0.936 to 1.000 | 13, +0.09% | 30, +0.29% | 18, −1.22% |
| Film, 1 | `av1_nvenc` | 33 / 22 / 2 | 30 / 14 / 13 | 0.989 to 1.008 | 2, −1.36% | 32, −0.40% | 23, −0.44% |

With `hevc_nvenc`, the QP the gate accepted without the lookahead was lower or equal on all 273 segments (1 to 7 lower where it moved), and at the same QP (201 segments) the size without it over the size with it, computed to three decimals, was 1.000 or less on 200 segments and 1.001 on the other one, of the second excerpt of the film (the column "Same QP: size ratio" above). On the first excerpt of the episode, the 30 segments byte-identical at the same QP are exactly the 30 whose frame types are the same frame for frame (`ffprobe -show_entries frame=pict_type`); over that output, 69 I, 1,646 P and 4,048 B frames with the lookahead, 67 I, 1,453 P and 4,243 B without: where the lookahead changes the encode, it turns B frames into P frames. That those P frames score higher at the same QP is inferred from the lower QPs the gate accepts without them; no score at an equal QP was kept here (it was on the live action, [On live action](#on-live-action)).

The two runs of each setting on the first excerpts of the episode and of the film gave the same QP and the same size on every segment, and on the episode the same video stream (MD5 of `ffmpeg -map 0:v:0 -c copy -f md5`): the differences above are not run-to-run noise. The attempts differed by one between the two runs of a setting on the episode (235 and 236, 246 and 245).

Lossless, outside the search (`-tune lossless`, a 4 s 640x360 `testsrc2` clip in FFV1, ffmpeg's master build above): without the lookahead the stream holds 1 I, 24 P and 71 B frames and 1,919,402 bytes, with it 1 I, 25 P and 70 B and 1,933,410 bytes, and both decode to the source's 10-bit frames (the same MD5 of `-f md5`).

### On live action

The same `encode` runs as above, `hevc_nvenc -C 6`, an empty cache directory for each run, built from one commit (`9e67ba3`) with `-rc-lookahead 32` and without it.

- **Machine:** the AMD Ryzen 9 9950X3D and RTX 5090 of [Setup](#setup), NVIDIA driver 621.47, Linux under WSL2, ffmpeg `N-130592-g2f9b44c128-20261223`. Other workloads ran at the same time: the durations are not compared.
- **Contents:** two live-action feature films from 4K UHD Blu-ray remuxes, HEVC Main 10, 23.976 fps, PQ (HDR10; one carries Dolby Vision, whose HDR10 base layer sptenc encodes), scored with `hdr_vmaf_v1.1.8_1d5h_2160`. From each, a calm excerpt (dialogue) and a busy one (action), 60 s, cut by a stream copy ending before a keyframe: 1,442 to 1,448 frames, 15 to 55 segments. The second film is shot on film, with visible grain. No live-action SDR source was measured.
- **Runs:** one per setting and excerpt, two of each on the calm excerpt of the first film (the same video stream, MD5, each time; the same QP and size on every segment). Per segment, the QP from sptenc's line, the size from the output's packets, the frame types from `ffprobe -show_entries frame=pict_type`; the scene cuts were the same with and without the option on every excerpt.

| Excerpt | Video stream, with → without | Fidelity harmonic mean | Segments lowered by the CAMBI gate | I / P / B frames, with → without |
|---|---|---|---|---|
| Film 1, calm (23 segments) | 667,282,915 → 678,394,304 bytes (+1.67%) | 93.557 → 93.751 | 0 → 0 | 23/691/728 → 23/362/1057 |
| Film 1, busy (37) | 299,053,733 → 316,148,929 (+5.72%) | 93.567 → 93.757 | 3 → 2 | 37/902/506 → 37/367/1041 |
| Film 2, calm (15) | 627,700,029 → 640,860,420 (+2.10%) | 93.560 → 93.724 | 0 → 0 | 16/820/612 → 16/365/1067 |
| Film 2, busy (55) | 232,068,601 → 259,392,370 (+11.77%) | 93.552 → 93.744 | 0 → 0 | 55/1261/128 → 55/366/1023 |

Every segment passed the gates in every run, with no best effort. Per segment, without the lookahead against with it:

| Excerpt | QP lower / equal / higher | Smaller / larger / byte-identical | Same QP: size ratio | Segments under 29 frames | 29 to 99 frames | 100 frames or more |
|---|---|---|---|---|---|---|
| Film 1, calm | 21 / 2 / 0 | 6 / 15 / 2 | 1.000 (2 segments) | 1, +24.02% | 19, +1.36% | 3, +2.11% |
| Film 1, busy | 32 / 5 / 0 | 12 / 24 / 1 | 0.835 to 1.000 (5) | 13, +2.98% | 24, +6.28% | 0 |
| Film 2, calm | 8 / 7 / 0 | 5 / 3 / 7 | 1.000 (7) | 0 | 10, −0.76% | 5, +4.18% |
| Film 2, busy | 55 / 0 / 0 | 4 / 51 / 0 | none at the same QP | 40, +14.32% | 14, +10.54% | 1, +9.87% |

Without the lookahead the gate accepted a QP 1 to 4 lower on 116 of 130 segments and a higher one on none; at the same QP (14 segments) the size without it was the same or smaller, as on the animation. The search's own VMAF passes at an equal QP, paired between the two runs of an excerpt (the fidelity harmonic mean of the segment, with the lookahead minus without), scored higher with the lookahead on 161 of 202 pairs, the same on 40 and lower on 1 (by 0.18): medians of +1.68, +2.35, 0.00 and +4.03 on the four excerpts in the order of the table. Where the lookahead changes the encode it turns B frames into P frames, as on the animation, and here the higher QP it is then given saves more than its P frames cost.

ffmpeg's `hevc_nvenc` codes B frames above the QP given and I frames below it: under `-rc constqp -qp X` its wrapper sets the B frames' QP to X×1.25+1.25 and the I frames' to X×0.8 (`libavcodec/nvenc.c` and `options_table.h` of 9.0.2, read: the defaults `b_qfactor` 1.25, `b_qoffset` 1.25, `i_qfactor` −0.8), and an encode of a 2 s 640x360 `testsrc2` clip at sptenc's arguments and `-qp 16` held I slices at QP 13, P at 16 and B at 18 and 21 (`trace_headers`, master build). A P frame in place of a B frame is coded at the QP given. That this content rewards it and the animation does not is inferred from the two sets of runs, not isolated.

With the lookahead, every keyframe within the last 28 frames of its segment carried a mastering display SEI of zeros, and on the second film a light level SEI of zeros too: 1 of 23, 13 of 37, 1 of 16 and 40 of 55 keyframes in the order of the table, as in [HDR static metadata with a lookahead](#hdr-static-metadata-with-a-lookahead), and the end check of `encode` warned of them, status 0; without it, none. The encodes of these runs are as ffmpeg made them: sptenc did not write the metadata itself, as it does ([Static metadata through the encoders](#static-metadata-through-the-encoders)).

### HDR static metadata with a lookahead

`hevc_nvenc` at sptenc's arguments of the time, QP 30, the lookahead given or not as each row says, the frames uploaded to the GPU (`hwupload,scale_cuda=format=p010le`) and, for one source, decoded by NVDEC. The machine and driver above, ffmpeg `N-130592-g2f9b44c128-20261223` (the master build) and `n9.0.2-22-g46d8f462ee-20261001` (9.0.2). The SEIs were read with `ffmpeg -loglevel trace -i <encode> -map 0:v:0 -c copy -bsf:v trace_headers -f null -`, and what a row gives is `display_primaries_x[0]` of the mastering display SEI (payload type 137) of the packet it names: 13250 is the source's value, 0 a SEI of zeros. The luminances and the content light level SEI (type 144) followed it in every full listing read (the encodes of 12, 31, 32, 33 and 40 frames).

- **Synthetic clips:** `testsrc2` at 320x192 and 24 fps, FFV1 10-bit 4:2:0 declaring BT.2020's primaries and matrix, PQ, a mastering display `G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50)` and a content light level of 1000/400 (given to ffmpeg as the input options `-mastering_display:v:0` and `-content_light:v:0`), of 12, 31, 32, 33, 40 and 300 frames, and the 40-frame clip encoded cut to fewer frames (`-frames:v`). These arguments put one B frame between P frames by default.

| Encode | First keyframe's SEI, by length of the encode in frames |
|---|---|
| No lookahead, master build | 1, 2, 12, 31, 32, 33 and 40: the source's; 34 to 39, in a later check, the source's |
| `-rc-lookahead 32` | 1 to 28: zeros; 29 to 40: the source's |
| `-rc-lookahead 8` | 1 to 8: zeros; 9 to 40: the source's |
| `-rc-lookahead 1` | 1: zeros; 2 to 40: the source's |
| `-rc-lookahead 32`, `-bf 0` | 12 to 30: zeros; 32 to 36: the source's |
| `-rc-lookahead 32`, `-bf 3` | 12 to 28: zeros; 29 to 36: the source's |
| `-rc-lookahead 1`, `-bf 0` and `-bf 3` | 1: zeros; 2 to 5: the source's |
| 9.0.2, `-rc-lookahead 32` | 1, 12 and 28: zeros; 29, 30 and 40: the source's |
| 9.0.2, `-rc-lookahead 1` | 1: zeros; 2, 3, 4 and 6: the source's |
| 9.0.2, no lookahead | 1 and 12: the source's |

Later keyframes, `-rc-lookahead 32`: on the clip of 300 frames both keyframes (packets 1 and 251, a keyframe every 250 frames by default) carried the source's values; with `-g 48` (keyframes on packets 1, 49, … 289), packets 1 to 241 the source's and packet 289, 12 frames before the end, zeros, with both builds; encoded to 251 frames, packet 251, the last frame, zeros with `-rc-lookahead 32` and with `-rc-lookahead 1`, the source's without a lookahead; to 280 frames with `-rc-lookahead 32`, packet 251, 29 frames before the end, the source's. With `-rc-lookahead 1` and `-g 48`, every keyframe of the 300 frames carried the source's values.

The values are read late: a source of 10 frames declaring the values above followed by 60 frames declaring others (green 11111, a maximum luminance of 40000000 and a light level of 2000/300; two libx265 encodes joined by a stream copy), encoded with a single keyframe (`-g 1000`), had on that keyframe the first frame's values without a lookahead, and the later frames' with `-rc-lookahead 32`, whether its frames were uploaded or decoded by NVDEC.

- **HDR10 Blu-ray remux:** 2 s (77 frames) cut from it by a stream copy, its bitstream carrying a mastering display SEI and a light level SEI, cut by ffmpeg's segment muxer into FFV1 segments of 12, 28 and 37 frames, each encoded alone:

| Segment | `-rc-lookahead 32`, master build | `-rc-lookahead 32`, 9.0.2 | No lookahead | `-rc-lookahead 1`, `2`, `4` and `8` |
|---|---|---|---|---|
| 12 frames | zeros | zeros | the source's | the source's |
| 28 frames | zeros | zeros | the source's | the source's |
| 37 frames | the source's | the source's | the source's | the source's |

No light level SEI was written in these encodes: the FFV1 segments declared none, the source's light level not being carried into them.

What a decoder gets: the Matroska container of the encode, of the merge of the three segments and of the remux with the source held the source's mastering display whatever the SEI held, and ffmpeg's decoder preferred the bitstream's (the first frame of a zeroed segment carrying a mastering display entry with no field, as ffprobe prints it, and on the 12-frame synthetic encode a light level of 0/0); given `-side_data_prefer_packet mastering_display_metadata`, it took the container's.

`av1_nvenc` at sptenc's arguments of the time (QP 100), on the 40-frame synthetic clip cut to 12 and 40 frames, with and without `-rc-lookahead 32`: no metadata OBU in any of the four streams, the first decoded frame carrying the container's values.

### Where the values are lost

Why `hevc_nvenc` writes zeros with a lookahead, and whether `av1_nvenc` is lost to the same cause. Run on 2026-12-30 on the machine above (driver 621.47), with ffmpeg `N-130592-g2f9b44c128-20261223` and 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`).

- **What was put between.** A library of the name of the driver's (`libnvidia-encode.so.1`), handing every call to it. On each picture (`nvEncEncodePicture`) it looks in the parameters for addresses of the caller's stack, and either counts them or gives in their place those of copies made on the heap and never freed. The layout of the structures is that of NVIDIA's public header.
- **The encodes.** `testsrc2` at 24 fps, PQ, a mastering display and a content light level of 1234/321 declared, 12 and 40 frames, `-preset p7 -rc constqp -qp 30 -rc-lookahead 32`. The metadata were read on the only keyframe, in the bitstream. The same answers with both ffmpeg.

| Encoder | Addresses of the stack in the first picture | 12 frames, untouched | 12 frames, copies that last | 40 frames, both ways |
|---|---|---|---|---|
| `hevc_nvenc` | 2 | zeros | the source's | the source's |
| `av1_nvenc` | 2 | no metadata OBU | no metadata OBU | no metadata OBU |

So the zeros of `hevc_nvenc` come from addresses the driver reads once what they point to is gone, and the two of `av1_nvenc` are given and never written. What the driver does with them is not known.

**The time sptenc's own writing takes**, the reading back included: 0.8 to 1.1 s for a `hevc_nvenc` encode of 514 MB, 1.0 to 1.2 s for an `av1_nvenc` one of 584 MB (three calls each, 240 frames of 1920x1080 under noise at QP 8, one keyframe, the files in the page cache of a machine doing nothing else of sptenc's). It is made once for each encode of a search.

## VideoToolbox

`hevc_videotoolbox` on an Apple M4 Max (14 cores: 10 performance, 4 efficiency), macOS 27.0, ffmpeg 9.0.1, encoding the anime episode of [Setup](#setup) at the default, 2 segments at a time (`-C 2`).

### A constant QP in uneven steps

The quality setting sptenc drives (`-q:v`) is a constant QP for HEVC. In the output of the episode (keyframes at most every 250 frames, B-frames), every frame of a segment carries the same HEVC QP, I, P and B frames alike, none of the 301 parameter sets allows a change per block, and each value gave the same QP on every segment. The values the search kept:

| `-q:v` | 66 | 64 | 62 | 61 | 60 | 57 | 55 | 54 | 53 | 51 | 46 | 43 | 42 | 41 | 38 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| HEVC QP | 19 | 20 | 21 | 23 | 23 | 24 | 25 | 26 | 26 | 28 | 30 | 31 | 32 | 32 | 34 |

Neighbouring values often make the very same encode. On a segment of the episode (segment 107, 270 frames), `-q:v` 55 and 56, 57 to 59, 60 and 61, 62 and 63, 64 and 65, 66 and 67, 68 and 69 gave encodes of the same size to the byte and the same scores, in each of the settings where they were tried (keyframes every 12 frames, every 30 or at most every 250, with or without B-frames). No whole value gives QP 22: from `-q:v` 61 to 62, the fidelity of that segment jumped by about two points (91.87 to 93.98 with a keyframe every 12 frames). The search keeps the highest step that passes, and coarse steps land further above the gate: over the whole episode, a fidelity harmonic mean of 93.64 (93.68 without B-frames), against 93.43 with `hevc_nvenc` and 93.45 with `libx265`.

### Keyframe interval and B-frames

ffmpeg gives every encoder a keyframe every 12 frames and no B-frames, unless its wrapper replaces those defaults, and the VideoToolbox wrapper replaces neither (FFmpeg n9.0.2): sptenc passes `-g 250` and `-bf 1`. Segment 107 of the episode (270 frames), encoded alone, at the setting the search would keep, the highest `-q:v` step passing a fidelity harmonic mean of 93:

| Setting | Keyframes | Kept `-q:v` | Fidelity | Size |
|---|---|---|---|---|
| `-g 12`, ffmpeg's default | 23, every 12 frames | 62 | 93.98 | 4.07 MB |
| `-g 0`, left to VideoToolbox | 9, every 30 frames | 62 | 94.20 | 2.34 MB |
| `-g 250` | 2, frames 0 and 250 | 60 | 93.09 | 0.91 MB |
| `-g 250`, B-frames | 2, frames 0 and 248 | 62 | 94.60 | 0.99 MB |

`libx265` and `hevc_nvenc`, left to their defaults, put their keyframes on the same frames of this segment as `-g 250`. Fewer keyframes raised the fidelity at the same `-q:v` (93.98, 94.20 and 94.89 at 62), which is how `-g 250` passed one step lower. `-bf 1` and `-bf 4` gave the same encode, same size and same pictures: the wrapper reads the value as allowed or not. At the same `-q:v`, B-frames made this segment 16 to 29% smaller for 0.2 to 0.6 less fidelity: 17% smaller at a fidelity of 93, interpolated on a log scale between the steps around it, but the coarse steps put its encodes at 92.66 and 94.60, on either side of the gate, and the encode kept is 9% larger than without B-frames.

The whole episode, each run from a cold cache:

| Settings | Video stream | Keyframe every | Attempts per segment | Search | CPU busy | Fidelity |
|---|---|---|---|---|---|---|
| ffmpeg's defaults (12 frames, no B-frames) | 322.4 MiB | 11.6 frames | 4.73 | 51m25s | 99% | 93.64 |
| `-g 250` | 267.8 MiB | 114.0 frames | 4.80 | 43m38s | 98% | 93.68 |
| `-g 250`, B-frames: sptenc's | 221.2 MiB | 124.6 frames | 4.79 | 43m39s | 98% | 93.64 |

`-g 250` made the video 17% smaller than ffmpeg's defaults, smaller on 147 of the 159 segments cut the same way (the first run was cut by an older build), 3 to 7 times on the end credits and segment 107. 122 of those segments kept their QP, 32 needed a lower one, 5 got a higher one. B-frames made it 17% smaller again than `-g 250` alone, smaller on 155 of the 163 segments, with 74% of the frames B-frames: the kept QP moved on 19 segments only, 10 up and 9 down, the coarse steps landing on either side of the gate about as often. The steps of the first run before the search took longer too (2m51s to count the frames, against 2m18s): its longer search can not be attributed to the settings alone. With B-frames, the timestamps of the output are those of the run without them, and of the `hevc_nvenc` output, on every frame.

### Two encodes at once

Two `hevc_videotoolbox` encodes running at the same time change each other's output, although the two ffmpeg processes share nothing but the media engine of the chip. Segment 107, encoded by sptenc's command, alone and two at a time, each encode described by its size, the checksum of its decoded pictures and its keyframes:

| Encodes | The same as alone | One keyframe more | Two keyframes more |
|---|---|---|---|
| Alone (`-g 250`, B-frames, `-q:v 62`), 10 | 10 | | |
| Two at a time, 20 | 3 | 10, 9 to 13% larger | 7, 21 to 24% larger |
| Two at a time with `-prio_speed 0`, 20 | 4 | 9, 9 to 13% larger | 7, 22 to 25% larger |
| Alone while VideoToolbox decodes: in a loop, 10, and for a VMAF pass, 10 | 20 | | |

The different encodes repeat (the same size and pictures up to 5 times), as if the extra keyframes landed on a few frames, which ones depending on how the two encodes shared the engine. A first test, with the keyframe every 12 frames of ffmpeg's default, gave 7 lone encodes alike, one of them while two VMAF passes loaded the CPU, and 1 of 4 encodes run two at a time with a keyframe more (2.5% larger). In the episode runs above, all with 2 segments at a time, the encode kept for segment 107 differed from the lone one every time, from 5 to 14% larger: their sizes carry keyframes this added, the settings they compare having all run that way. The stream of a lone encode is not the same from one run to the next, only its pictures and its size are.

When the keyframes come: segment 107 at `-q:v 62`, encoded alone in 1.56 s with its keyframes at frames 0 and 248, then two at a time, the second ffmpeg started from 0 to 1.5 s after the first:

| Second encode started after the first | First encode's keyframes | Second encode's keyframes |
|---|---|---|
| Alone | 0, 248 | |
| 0.01 s | 0, 248, 267 | 0, 3, 9, 257 |
| 0.23 s | 0, 51 | 0, 231 |
| 0.42 s | 0, 81, 82, 87 | 0, 212 |
| 0.62 s | 0, 141, 145 | 0, 138 |
| 0.82 s | 0, 201 | 0, 78 |
| 1.02 s | 0, 225, 228 | 0, 63 |
| 1.22 s | 0, 209, 219 | 0, 75 |
| 1.52 s | 0, 248 | 0, 248 |

Every pair that ran together got keyframes more, in both encodes. From 0.23 to 1.02 s apart, the ones added to the first encode come later the later the second one started (from frame 51 to 225), the ones added to the second earlier (from 231 to 63), as if an encode got a keyframe when the other one started or ended. A keyframe added restarts the count to the next one, 248 frames later (9 then 257). Started 1.52 s after the first, 0.22 s before it ended, the second encode got none, and neither did the first.

sptenc now runs the `hevc_videotoolbox` encodes of a process one at a time, whatever `-C`: its hardware decoding and the rest of the work of a segment stay concurrent. The whole episode, at sptenc's settings, before and with it:

| Encodes | Video stream | Keyframes | Attempts per segment | Search | CPU busy |
|---|---|---|---|---|---|
| Two at a time, `-C 2`, before the lock | 221.2 MiB | 300 | 4.79 | 43m39s ¹ | 98% |
| One at a time, `-C 2` | 220.0 MiB | 219 | 4.79 | 46m16s | 97% |
| One at a time, `-C 1` | 220.0 MiB | 219 | 4.70 | 52m20s | 84% |

¹ A build counting the frames of the encode kept for each segment, where the later ones count those of every encode: the run with the lock at `-C 2` took 4.4% more CPU time for as many attempts, and its search 6% longer.

With the lock, the output is the same at `-C 2` and `-C 1`: the same QP, size, keyframes and pictures on every segment, the same scores. The run before it differs from them on 71 of the 163 segments: 81 keyframes more, on 55 segments, and another QP on 6, for a stream 0.55% larger. The 219 keyframes are the ones `-g 250` puts, at both values of `-C`: at the start of each segment and every 248 frames within it, the interval VideoToolbox keeps with B-frames under a maximum of 250. `-C 1` searched 13% longer than `-C 2`, the CPU busy 84% of the time against 97%, although a segment searched alone starts from what the previous ones found: 15 attempts less in all.

[`cmd/concurrency-check`](cmd/concurrency-check), a program apart from sptenc, repeats the test for any encoder: 10 encodes alone and 10 rounds of two at once, each encode in a process of its own through sptenc's encoder adapter, by default on a synthetic clip (10 s of 1080p, ffmpeg's `testsrc2` with temporal noise) at the middle of the encoder's QP range, and it says whether the result contradicts what sptenc assumes of the encoder (`go run ./cmd/concurrency-check -encoder hevc_videotoolbox`, `-input` for a file of your own):

| Encoder, clip, QP | Alone | Two at a time |
|---|---|---|
| `hevc_videotoolbox` (M4 Max), synthetic, 50 | 10 identical, 1 keyframe | 15 of 20 different: 13 with one keyframe more, 2 with two, 0.3 to 0.8% larger |
| `hevc_videotoolbox` (M4 Max), segment 107, 50 | 10 identical, 2 keyframes | 17 of 20 different: 10 with one keyframe more, 16 to 18% larger, 7 with two, 33 to 35% larger |
| `hevc_nvenc` (the RTX 5090 of [Setup](#setup)), synthetic, 25, 3 runs | 3 identical | 6 of 6 identical |
| `hevc_vaapi` (Core i7-14700T), synthetic, 26 | 10 identical, 2 keyframes | 20 of 20 identical |
| `hevc_vaapi` (Core i7-14700T), segment 107, 26 | 10 identical, 3 keyframes | 20 of 20 identical |

A synthetic clip is enough to show it. The keyframes added cost little there, its temporal noise making every frame expensive, and much on segment 107, where they replace cheap predicted frames.

In the `hevc_vaapi` run of the episode ([Encoders](#encoders)), 2 segments at a time, the encode kept for segment 107 is the one a lone encode gives at the same QP, 22: the same size and pictures.

### Keyframes inside a segment

What `hevc_videotoolbox` writes at the keyframes it places after the first one, on 2026-12-28 on the M4 Max (see [Setup](#setup)), 720p pictures at 24000/1001 fps, one run each:

- **A scene of 240 frames** encoded with sptenc's options at `-q:v 50`, but a keyframe every 48 frames (`-g 48`): 5 keyframes, the first an IDR picture, the four others CRA pictures (NAL unit types 20 and 21), each followed by 3 pictures shown before it, the leading pictures of an open GOP.
- **Cut at each of those keyframes by a stream copy:** segments of 45, 48, 48, 48 and 51 packets, of which 45, 45, 45, 45 and 48 pictures decode alone. `encode` refused that directory, naming the second segment. `concat` merged it back into the pictures of the whole.
- **A scene of 480 frames through `encode`** (`-g 250`): an IDR picture and a CRA one, 480 pictures, each on its time, no error line from a decode in software nor from one by VideoToolbox.
- **An output of `encode` of six scenes of 240 frames, cut where its scenes start:** each segment starts on an IDR picture and gives its 240 pictures alone, and `encode` took the directory.

## Banding

CAMBI rates banding from 0 (none) up, and "a CAMBI score around 5 is where banding starts to become slightly annoying" ([CAMBI documentation](https://github.com/Netflix/vmaf/blob/master/resource/doc/cambi.md)). The v1 models cap it at 17 in their score; the banding sptenc measures is not capped. Unless said otherwise, it is computed with the settings of the v1 models (`cambi_high_res_speedup=1080`, `cambi_vis_lum_threshold=0.06`).

The sections below measure the two contents of [Setup](#setup), on which the CAMBI gate lowered no segment at the default. On the dark action stretch of another live-action film, encoded with `hevc_videotoolbox`, it lowered 10 to 75 segments per run, and `libx265` fails it too on 4 of 5 of those segments measured: see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes).

### Sources against themselves

Every segment of both contents scored against itself with the v1 original score: median 98.8 on the film, 96.9 on the episode. 16% and 12% of the frames are in segments at 99.9 or above, 35% and 55% in segments below 97, down to 90.9. CAMBI rates the source's own banding as if the encoder had made it. Fidelity scored 100 on the 8 segments measured, 4 banded and 4 clean.

That penalty is most of the QP v1 costs against v0 behind the same gate (the v1 original score and v0.6.1, both at 93, in [Gates on the two contents](#gates-on-the-two-contents)): the segments whose source scores 99.9 or more against itself lost 0.5 QP on average on the episode and 2.8 on the film, those below 97 lost 4.2 to 4.3 on both. Whether the averages are over the segments or weighted by their frames, and the segments in between, are not recorded.

That banding bends the curve of the original score. A 9 s dark scene of the film (source CAMBI 14.0) scores 91.8 against itself, its encodes less banded by CAMBI's measure (9.5 at QP 0, 7.1 at QP 9, 3.5 at QP 20) and scoring above it: a peak of 94.05 at QP 4, 93.65 at QP 0. The search at 93 kept QP 9, where v0 had been satisfied at QP 20 with a stream 15 times smaller.

That curve replayed with the mock encoder of `core`'s tests, gating the original score: a gate above the peak ends as a best effort at the lowest QP, whose score is under the peak's; a gate between the score of QP 0 and the peak ends so from a cold start (QPs 26, 13, 0), though QPs 1 to 6 pass, and at QP 6 from a seed of 21 ± 3.

Adding back to the original score what the source loses against itself does not repair it, as an offset or as a ratio, per segment or per frame: the encode has already shed most of the source's banding, so the corrected score came 4 to 6 points too high at the QPs a gate lands on, passed 100 at low QPs, and kept the peak. Per frame moved the worst frame and not the pooled score (within 0.1 of per segment).

Sampled every 2 QPs from 0 to 40 on 20 segments of both contents (self-scores from 93.5 to 100), fidelity never rose with the QP and is 99.94 to 100 at QP 0. The original score rose on 15 of them, by up to 0.41.

### Added banding at the QPs the VMAF search picked

The 776 segment encodes of fidelity at 93 and 95 on both contents, with AQ on (the default with AQ off adds more: see [The default on the two contents](#the-default-on-the-two-contents)), the statistic of each segment over its frames:

| Per segment | Above 0.5 | Above 1 | Above 2 | Above 3 | Above 5 | Highest |
|---|---|---|---|---|---|---|
| Mean | 0 | 0 | 0 | 0 | 0 | 0.10 |
| 95th percentile | 1 | 0 | 0 | 0 | 0 | 0.52 |
| 99th percentile | 7 | 2 | 1 | 0 | 0 | 2.35 |
| Worst frame | 39 | 13 | 5 | 2 | 1 | 10.68 |

The frames above 1 come in bursts of at most 8 frames. The 10.68 is three frames of a studio logo on flat blue, whose fine line texture the encoder turned into flat plateaus one code apart (visible with the contrast raised 48 times). One QP lower, at 29, the same frames add 0.6 at most, and 0.11 at most at QP 33. The 3.42 of the episode is grain on a near-black background turned into flat one-code blocks.

Over the 1,403 attempts of the two fidelity searches at 93 that measured it on every attempt, at every QP they tried, a single segment mean is above 0.5: 0.51, at a QP fidelity rejected (91.88), on the only segment whose added banding climbs past 0.1 as the QP rises (0.017 at QP 22, 0.218 at 23, 0.514 at 24).

Below the QP it keeps, the VMAF search of fidelity at 93 (AQ on) tried no QP on 28% of the episode's segments and 34% of the film's, and a single one on 54% and 51%: what a measure of the banding in every attempt would have ready for a walk. Which run of each content they come from, and the counts behind the shares, are not recorded.

The added banding is not monotonic in QP. On the 20 segments sampled from QP 0 to 40, 18 add nothing above 0.5 on any frame. One adds more from QP 30 up, above the QP fidelity picks for it at 93 (21). The worst frame of the episode's segment above adds 0.78 at QP 16, 4.89 at 20 to 22, 1.52 at 28, 0.17 at 30 and 2.37 at 40, fidelity picking QP 27 at 93. At high QP, the coarse steps escape CAMBI and fidelity is what catches them.

### The worst frame threshold

Its cost on the episode's segment above: at fidelity 95 (QP 25, worst frame 3.42), any worst frame threshold from 0.78 to 3 takes it down to QP 16 or 17 (its worst frame is 3.3 to 4.9 from QP 18 to 24, and 0.78 at 16, sampled every 2 QPs), four times the size of that segment, and a lower threshold to QP 14 or 15. At fidelity 93 (QP 27, 2.23), a threshold of 3 passes and one of 2 takes it down to the same QPs. With a threshold of 3, the logo segment at 95 needs one QP less (29: 2.09).

### The CAMBI gate on smooth gradients

Four synthetic 10-bit 1080p clips of 5 s where encoders add banding, encoded with sptenc's `hevc_nvenc` and `libx265` arguments: `hevc_nvenc` at every QP from 0 to 50, `libx265` and `hevc_nvenc` with AQ on every 2 QPs from 10 to 50 (and 0 to 8 where needed). The QP fidelity at 93 picks, the mean banding the encoder added there, and where a mean of 1 takes it; run on the four clips with `hevc_nvenc`, sptenc itself kept the QPs of the rows without AQ:

| Clip | Encoder | Fidelity at 93 (added mean) | With the CAMBI gate | File size |
|---|---|---|---|---|
| Dark ramp brightening over time | `hevc_nvenc` | QP 38 (3.17) | QP 19 (0.39) | 0.80 times |
| Dark ramp brightening over time | `hevc_nvenc` with AQ on | QP 46 (2.05) | QP 28 (0.36) | 1.09 times |
| Bluish vertical gradient (sky) | `libx265` | QP 36 (3.28) | QP 34 (0) | 1.02 times |
| The sky with grain | `hevc_nvenc` | QP 12 (2.76) | QP 3 (0.92) | 199 times |
| The sky with grain | `hevc_nvenc` with AQ on | QP 20 (3.02) | QP 10 (0.88) | 174 times |
| The sky with grain | `libx265` | QP 14 (2.07) | QP 4 (0) | 117 times |
| Radial vignette | `hevc_nvenc` | QP 35 (0.60) | QP 35 | the same |
| Radial vignette | `hevc_nvenc` with AQ on | QP 42 (0.78) | QP 42 | the same |
| The ramp, the sky, the vignette | the other encoder | 0 to 0.16 | the same | the same |

Sampled every 2 QPs, the gate, walking one QP at a time, can stop one QP higher. Fidelity rises with the QP on 7 of the 8 pairs sampled every 2 QPs, by up to 2.35, and over the same QPs on 3 of the 4 clips with `hevc_nvenc` AQ off, by up to 1.15: these clips cost the encoders a few hundred bytes per frame, and the ramp encode the gate keeps is even smaller than fidelity's. The added banding does not always shrink as the QP goes down either: at high QP the steps turn coarse and CAMBI rates them lower (the worst frame of the `libx265` ramp adds 9.67 at QP 36, nothing at 50). The vignette gets more than 0.5 from `hevc_nvenc` at every QP from 0 to 40, 0.74 to 1.19 below the QP fidelity picks: a gate at 0.5 would walk it down to QP 0 for nothing and keep QP 35, a CAMBI best effort. With AQ on, it got 0.63 to 1.28 from QP 6 to 42 and 0.22 at QP 0, and a gate at 0.5 would have taken it from QP 42 down to 4.

The clips, as ffmpeg `lavfi` graphs (`nullsrc=s=1920x1080:r=24000/1001:d=5,format=yuv420p10le,` then):
- ramp: `geq=lum='64+160*X/W+20*T':cb=512:cr=512`
- sky: `geq=lum='300+400*Y/H':cb=600:cr=450`
- sky with grain: the sky, then `noise=alls=1:allf=t`
- vignette: `geq=lum='120+400*(1-hypot(X-W/2\,Y-H/2)/hypot(W/2\,H/2))':cb=512:cr=512`

### The models' settings against full resolution

libvmaf applies `cambi_high_res_speedup` from 1920×1080 pixels up (a 1920×800 source is computed at full resolution either way), and its documentation expects "some loss of accuracy". On the 776 encodes above, the segment means of both settings are within 0.085 of each other and never on opposite sides of 0.5, 1, 2 or 3. On the worst frame, the models' setting reported more banding by over 0.05 on 68 encodes, full resolution on 3 (10.68 against 11.76 on the logo). They disagree on the source: full resolution rates grain on a near-black background as banding (5.25 against 2.78 on one frame, the encode 4.04 and 4.03), and then sees no banding added where the encoder turned that grain into flat blocks, which the models' setting flags (1.26).

## Synthetic clips

What the [What VMAF sees](MANUAL.md#what-vmaf-sees-and-what-it-does-not) section of the manual quotes: 10 to 12 frames of 10-bit 1080p each, scored with libvmaf against their reference, CAMBI with the settings above.

| Clip | Reference | v0.6.1 | v0.6.1 NEG | v1 original | Fidelity | CAMBI added |
|---|---|---|---|---|---|---|
| `testsrc2` | itself | 99.65 | 99.65 | 100 | 100 | 0 |
| Hues rotated by 90° | `testsrc2` | 99.65 | 99.65 | 65.93 | 65.97 | 0 |
| Chroma blurred (radius 10) | `testsrc2` | 99.65 | 99.65 | 66.18 | 66.22 | 0 |
| Grayscale | `testsrc2` | 99.65 | 99.65 | 100 | 100 | 0 |
| Dark gradient | itself | 97.40 | 97.40 | 95.89 | 100 | 0 |
| Posterized to 18 levels | dark gradient | 100 | 96.19 | 91.24 | 91.24 | 0 |
| Posterized to 10 levels | dark gradient | 100 | 95.96 | 87.90 | 87.90 | 0 |
| Posterized to 5 levels | dark gradient | 100 | 95.96 | 82.12 | 82.12 | 0 |
| 8-bit-like steps | dark gradient | 99.26 | 96.28 | 84.52 | 95.19 | 15.83 |

CAMBI rates the dark gradient 6.65 and its 8-bit-like steps 22.48: 15.83 added. It rates the posterized gradients 0, which is why both v1 scores agree on them. The clips, at 24 fps, are converted to 10 bits after their source (`ffmpeg -f lavfi -i <source> -vf format=yuv420p10le,<filter>`: `testsrc2` drawn in 10 bits directly moves the second decimals):
- `testsrc2=s=1920x1080`; hues rotated: `geq=lum='lum(X,Y)':cb='1024-cr(X,Y)':cr='cb(X,Y)'`; chroma blurred: `boxblur=luma_radius=0:chroma_radius=10`; grayscale: `lutyuv=u=512:v=512`
- dark gradient, one 10-bit code every 12 pixels from 64 to 223: `geq=lum='64+floor(X/12)':cb=512:cr=512` on a 1920×1080 `color=black`
- posterized to N levels: `lum='64+floor(floor((X/12)/S)*S)'` with S = 160/N
- 8-bit-like steps, 4 codes every 48 pixels, the same slope: `lum='64+4*floor(X/48)'`

## Segments of one frame

A segment can be a single frame, at either end of a source (see [Every cut a segment](MANUAL.md#every-cut-a-segment)). Measured on 2026-12-06, how its own VMAF pass and the final VMAF over the whole output score that frame, on the material of a run of 2026-12-03, run again.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), macOS 27.2.1, ffmpeg 9.1 (Homebrew) with Homebrew's libvmaf 3.2.1, whose reports give their version as 3.2.0. sptenc at commit `18635c8`, with an uncommitted change to the print formats of the search summary of `encode`. Other programs ran on the machine meanwhile: no timing is given.
- **Source:** synthetic, 1280×720 at 24000/1001 fps, 145 frames in five parts of 1, 48, 48, 47 and 1 frames, a hard cut between each: ffmpeg's `testsrc`, `mandelbrot`, `testsrc2`, `smptehdbars` (with `noise=alls=12:allf=t,hue=H=t`) and `cellauto` (rule 110), encoded by libx264 (`-crf 16 -preset medium`, `yuv420p`, BT.709 primaries, transfer and matrix declared, limited range), with FLAC audio (a 440 Hz sine) starting with the video.
- **Segments:** the source's FFV1 master (`sptenc master`, a build of 2026-12-03) cut by ffmpeg's segment muxer, stream copy, at frames 1, 49, 97 and 144 (`-segment_frames 1,49,97,144 -reset_timestamps 1`): five segments of 1, 48, 48, 47 and 1 frames, encoded as a pre-split directory.
- **Runs:** `encode <directory> --encoder <encoder> --original-file <source> --debug` with `libx265`, `libsvtav1` and `hevc_videotoolbox`, one run each, one after the other, at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`, a cold cache for each run (an empty cache directory). The same command as on 2026-12-03. All three completed.
- **Compared:** each frame's fidelity and libvmaf's motion features (`integer_motion2_mmxv_18`, `integer_motion3_mmxv_18`) in the per-frame report of its segment's own pass at the QP kept and in the report of the final VMAF; the output's video packet timestamps, frame by frame, against the source's and the master's.

The two segments of one frame, the QP kept (attempts) and the fidelity of their frame in each pass:

| Encoder | Segment 1, frame 0 | Own pass | Final pass | Segment 5, frame 144 | Own pass | Final pass |
|---|---|---|---|---|---|---|
| `libx265` | QP 44 (6) | 95.079846 | 100 | QP 34 (4) | 93.515870 | 100 |
| `libsvtav1` | QP 63 (3) | 96.794274 | 100 | QP 51 (6) | 93.331870 | 100 |
| `hevc_videotoolbox` | QP 79 (6) | 94.454136 | 100 | QP 50 (4) | 93.300976 | 100 |

Frames 0 and 144 are the only frames of the 145 whose fidelity differs between the two passes, with each encoder, and the final report gives a maximum of 100 in all three runs. Their own passes found no banding added (a mean and a worst frame of 0). What the reports give of motion, the same with the three encoders:
- Frame 0: `integer_motion3` 0 in its own pass, 18 in the final pass; `integer_motion2` 0 in both.
- Frame 144: `integer_motion2` and `integer_motion3` 0 in its own pass, 18 and 18 in the final pass.
- The first frames of the longer segments (1, 49 and 97): `integer_motion2` 0 in their own pass, 0.872999, 2.743702 and 1.874742 in the final pass; `integer_motion3` the same in both passes, and so is their fidelity, as for every other frame of segments 2 to 4.

Why libvmaf gives these values was not established: its source was not read.

The output of each run held 145 frames (packets and decoded frames), as the source and the master do, its video packet timestamps those of the source and of the master on every frame (0 ms of difference), its video and audio starting at 0.

Against the run of 2026-12-03, for the three encoders: every attempt's VMAF and banding figures, the QPs tried and their order, the CAMBI walks, the QPs kept, the attempt counts and the final report are the same, and so are the fidelity and the motion features of all 145 frames in both passes and the output's timestamps. The video streams of `libx265` and `libsvtav1` are the same bytes. `hevc_videotoolbox`'s has the same size and decodes to the same pictures, in other stream bytes (as in [Two encodes at once](#two-encodes-at-once)).

What they do not settle:
- One synthetic source, a hard cut on either side of each segment of one frame: no real content, no gradual transition next to such a segment.
- A pre-split directory only: segments of one frame cut where TransNetV2 finds them in a file were not run.
- Three encoders: `hevc_nvenc`, `av1_nvenc`, `hevc_vaapi`, `av1_vaapi` and `hevc_d3d12va` were not run on this machine.
- One libvmaf and one ffmpeg; one run per encoder.

### `av1_nvenc` on the first machine

Run on 2026-12-09, once, to see whether `av1_nvenc` encodes segments of one frame.

- **Machine:** the AMD Ryzen 9 9950X3D and RTX 5090 of [Setup](#setup), Linux under WSL2, ffmpeg n9.0.2-22-g46d8f462ee-20261001 (a static build with libvmaf, its libvmaf's version not recorded), sptenc at commit `5c55232`.
- **Segments:** three FFV1 files (`yuv420p10le`) of 1, 48 and 1 frames, each written by ffmpeg from the start of a 1280×720 `testsrc2` at 24000/1001 fps, so that the first frame of each is `testsrc2`'s first frame: not cut from one source, unlike the material above. The original file, for its frame rate and its timestamps, is a fourth such file of 50 frames.
- **Run:** `encode <directory> -e av1_nvenc --original-file <original>` with a cache directory of its own, empty, at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`.

| Segment | Frames | QP kept (attempts) |
|---|---|---|
| 1 | 1 | 193 (7) |
| 2 | 48 | 167 (4) |
| 3 | 1 | 193 (6) |

The QPs are on `av1_nvenc`'s scale, whose range was 0 to 255 when this ran and is 1 to 255 since, the driver refusing a QP of 0 (`ffmpeg.AV1NVEncQPMin`): its first segment starts the same on either range, the cold start rounding to a mean of 128 and a standard deviation of 64 on both, but the next ones may start one QP apart: the run's cache weighs the range's midpoint as one segment, 127.5 on the old range and 128 on the new one, so that after the first segment's 193 the second starts at a mean of 160 on the old range and 161 on the new one, the third at 163 on both (`core.NewEphemeralStatsCache` over an empty cache, fed this run's QPs in order, the segments being searched one at a time). The path of this search may differ on the current range. The CAMBI gate lowered no segment. The run ended with status 0, its output holding 50 video packets. The final VMAF gave a fidelity of 90.136815 at least, 95.750916 at most and 93.29239 of harmonic mean: no frame came to 100 in the final pass, where every segment of one frame did with the three encoders above. The sorted video packet timestamps of the output and of the original file were compared and found identical, but that comparison was not logged.

What it does not settle:
- The per-frame reports were not kept, so which frames scored what, and how each segment of one frame scored in its own pass, is not known.
- Other material than the runs above: whether the final pass scores a segment of one frame otherwise with this encoder, or with this material, can not be told from one run.
- One run, one encoder: VAAPI and D3D12VA were not run on such segments.

### `hevc_nvenc` on the first machine

Run on 2026-12-06, once, to see whether `hevc_nvenc` encodes segments of one frame.

- **Machine:** the AMD Ryzen 9 9950X3D and RTX 5090 of [Setup](#setup), Linux under WSL2, as the log of the session that made the run gives it; the run's own output does not name it. The ffmpeg and the commit of the sptenc build are not recorded.
- **Segments:** a pre-split directory of three segments of 1, 48 and 1 frames of a 1280×720 `testsrc2` at 24000/1001 fps (how they were written is not recorded), with an original file holding the 50 frames.
- **Run:** `encode -e hevc_nvenc` on the directory (the rest of the command line is not recorded), at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`, its search starting from a mean of 26 and a standard deviation of 13, the cold start of the 0–51 range.

| Segment | Frames | QP kept (attempts) |
|---|---|---|
| 1 | 1 | 44 (5) |
| 2 | 48 | 34 (3) |
| 3 | 1 | 44 (4) |

The CAMBI gate lowered no segment. The run ended with status 0, its output holding 50 frames. The final VMAF gave a fidelity of 91.132307 at least, 99.79162 at most and 93.936544 of harmonic mean: no frame came to 100 in the final pass, as with `av1_nvenc`. The video timestamps of the output were compared with the original file's and found identical; that comparison is not in the run's log, which holds sptenc's output alone. The per-frame reports were not kept.

## Pre-split segments of different picture sizes

What `encode` did with a pre-split directory whose segments do not all have the same picture size, before it compared them (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)). Run on 2026-12-06.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), libvmaf reporting itself as 3.2.0. sptenc at commit `18635c8`, with uncommitted changes that did not compare the sizes either (first set) and at `18635c8` itself (second set).
- **Runs:** `encode <directory> --encoder libx265 --original-file <original> --debug`, with a temporary directory of their own, at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`. The three runs of the first set each started from an empty cache of its own; the run of the second set started from the cache written just before by a run of a build of the size check with its comparison removed, on the same directory.
- **First set:** three segments of 3 s (72 frames each), `testsrc2` at 24000/1001 fps encoded by libx264 (`-qp 0 -pix_fmt yuv420p`) in Matroska, and a 9 s 1280×720 original holding FLAC audio. Three directories: a control of three 1280×720 segments, then the second segment at 960×540, then at 1280×544, the others at 1280×720.
- **Second set:** three FFV1 segments of 0.5 s (12 frames each), `testsrc2` at 24 fps, 320×192, 320×176 and 320×192, made as `cmd/sptenc/helpers_test.go` makes them (`testSegmentSized`), and a 320×192 FFV1 original.

What each run did:

| Directory | Exit status | Outcome |
|---|---|---|
| 3 × 1280×720 (control) | 0 | complete: 216 frames of 1280×720, decoded without an error, fidelity harmonic mean 93.63 |
| 960×540 among 1280×720 | 1 | the search (14 encodes, QPs 36, 37 and 36), both merges and the frame count check without a warning, then the final VMAF failed: `failed to compute final vmaf: the reference changes its picture size (1280x720 to 960x540) mid-stream, which VMAF can not score rightly`; no output |
| 1280×544 among 1280×720 | 1 | the same (13 encodes, QPs 36, 37 and 36), `(1280x720 to 1280x544)`; no output |
| 320×176 among 320×192 | 0 | complete: the final VMAF printed a fidelity minimum of 0 and a harmonic mean of 2.19 (mean 63.23) and the output was written and tagged; 36 frames declared 320×192, decoded by ffmpeg without an error |

In the two runs that failed, each encode kept the size of its segment, and the merge of the source segments, the reference of the final VMAF, decoded as 144 frames of 1280×720 and 72 of the second segment's size (`ffprobe -show_frames`). In the run that completed, that merge decoded as 36 frames of 320×192, the first segment's size, the 320×176 segment's frames included. The merge of the encodes declared 1280×720 for its 216 frames and decoded without an error (`ffmpeg -v error -i <merge> -f null -` printed nothing and exited 0); one frame of the 960×540 segment extracted from it, at 4 s, was garbage, a green field with fragments of blocks (the same was not looked at in the 1280×544 run). In the run that completed, one frame of the 320×176 segment extracted from the output (frame 18) had its lower third visibly corrupt, and one of the first segment (frame 5) was clean. A build of the size check with its comparison removed did the same on the second set.

The final VMAF refused the two references that changed size as decoded, and scored the third, which did not. Why the merge of the sources kept the first segment's size in the third run was not established. What these runs do not settle:
- Synthetic segments, one encoder (`libx265`), one machine, one run per directory and build.
- Directories whose segments differ in another property are in [Pre-split segments differing in another property](#pre-split-segments-differing-in-another-property): the pixel format (both bit depths and 4:4:4), the colour range, the matrix, the scan type and the frame rate were run there, the primaries and the transfer were not. Neither this section nor the next ran a directory whose first segment is the odd one (the index runs did: see [Pre-split segments holding their video at another index](#pre-split-segments-holding-their-video-at-another-index)); nothing was run on an encoder other than `libx265`, on RGB segments mixed with another property, on a directory of more than three segments, on a really field-coded interlaced stream or on a frame rate that can not be read.

## Pre-split segments differing in another property

What `encode` did with a pre-split directory whose segments do not all declare the same pixel format, colour range, matrix or scan type, or that holds one at another frame rate, before it compared them (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)); the picture size is in [Pre-split segments of different picture sizes](#pre-split-segments-of-different-picture-sizes). Run on 2026-12-06.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), libvmaf giving its version as 3.2.0 on every VMAF line these runs printed; besides sptenc's own version tag below, their output holds no other version, and the machine was read a day later, on 2026-12-07, as macOS 27.2.1, Homebrew ffmpeg 9.1 and mkvpropedit v104.0. sptenc built from commit `342e53d` with uncommitted changes, which compared none of these properties: its outputs tag `sptenc_version=v0.1.1-0.20261206185732-342e53db33d5+dirty`.
- **Runs:** `sptenc --debug encode -e libx265 -f <original> -s <cache directory> -c <case> -t <temporary directory> <directory> <output>`, at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`; one run per case, each from an empty cache of its own (a cache profile of its own) and its own temporary directory. Every run was given an original file; that a directory without one is refused before anything is read, with `when input path is a directory, you must specify the --original-file flag`, is read in `cmd/sptenc/cmd_encode.go`, not run here.
- **Segments:** three FFV1 Matroska segments, 320×192, video only, cut from one `testsrc2` run: 24 frames each (about 1 s at 24000/1001 fps), frames 0 to 23, 24 to 47 and 48 to 71, in every case but the frame rate one, whose odd segment is 25 frames cut from a `testsrc2` run at 25 fps (its frames 24 to 48), so that it lasts about a second as well. Left alone, a segment declares `yuv420p10le`, limited range (`tv`) and the `bt709` matrix, and is progressive; the odd segment is the second of the three in every case, and each case's name below gives what it declares against what the other two do. The original file every run was given is the same 72 frames, FFV1 320×192 `yuv420p10le` `tv` `bt709` at 24000/1001, video only, whatever the case: never the odd segment's properties.
- **Two traps the figures below are measured around.** ffmpeg pairs the two inputs of its `psnr` filter by timestamp, so comparing files whose frames do not carry the same timestamps pairs the wrong frames: measured on the files of another probe, the last 60 frames of a 1280×720 output of the `concat` command against the 60-frame file they were copied from, brought to the pixel format the output declares, the output's side trimmed and its timestamps reset (`setpts=PTS-STARTPTS`): 25.42 dB on average over those 60 frames, 21.51 dB on the worst of them, where the same 60 frames paired by frame index are 46.43 dB apart, 45.69 dB on the worst. Every PSNR here pairs by frame index instead (`setpts=N` on both branches). And ffmpeg converts an input declaring another matrix or range into the other's: measuring an output declaring `bt709` against a source segment declaring `smpte170m` measures that conversion, 23.99 dB, where the same pictures relabelled alike are 36.54 dB apart. Every PSNR about the pictures therefore has both sides relabelled (`setparams=colorspace=bt709:range=tv`); the ones about a label convert on purpose and say so.

What each run did:

| Directory | Exit status | Encodes | Output | Printed beyond the control's lines |
|---|---|---|---|---|
| 3 × `yuv420p10le` (control) | 0 | 12 | written | — |
| one `yuv420p` among `yuv420p10le` | 0 | 12 | written | 8 `ERROR:` lines of the ffv1 decoder; the final VMAF collapsed |
| one `yuv420p10le` among `yuv420p` | 0 | 13 | written | nothing; the final VMAF collapsed |
| one `yuv444p10le` among `yuv420p10le` | 0 | 12, after 3 masters | written | `Writing the 4:2:0 masters of the 3 segments...` |
| one `pc` among `tv` | 0 | 11 | written | — |
| one `smpte170m` among `bt709` | 0 | 12 | written | — |
| one `tb` field order among progressive | 0 | 12 | written | — |
| one 25 fps among 24000/1001 | 1 | 3 | none | the error below |

No run printed a `WARNING:` line, and the check of the output's colour metadata said nothing in any of them.

Of these properties the frame rate is the only one that was compared, by the search and not by the probe of the segments, so that run was refused at its second segment, after the first had been searched whole (3 encodes): `FATAL ERROR: failed to encode segments: failed to find the right encoding QP for segment 2 (seg_01.mkv): the segment declares a frame rate of 25/1 while its source is at 24000/1001: its frames can not be put back on the source's frame grid`, no output. The last line of the standard output about a segment is `Segment 1: QP 38 selected for this segment of 24 frames (3 attempts)`; after it come three `DEBUG:` lines of the second segment (its search announced, its ffprobe, its frame count) and the line naming the temporary directory left for inspection.

**Every output written is 320×192 `hevc` Main 10 `yuv420p10le` `tv` `bt709` progressive**, 72 packets and 72 frames, all of one size and one pixel format, 21 gaps of 41 ms and 50 of 42 ms from 0 to 2.961 s, and `ffmpeg -v error -i <output> -f null -` exits 0 with no line. The reason is the encoder command, the same in every case: `-c:v libx265 -profile:v main10 -pix_fmt yuv420p10le -preset slow -qp <QP> -x265-params log-level=error`, each segment encoded on its own, from its own file, into one and the same format. PSNR of each third of the output against its source segment, both sides relabelled so that nothing is converted:

| Directory | frames 0 to 23 | frames 24 to 47 (the odd segment) | frames 48 to 71 |
|---|---|---|---|
| control | 34.86 | 34.96 | 34.75 |
| one `yuv420p` among `yuv420p10le` | 34.86 | 34.87 | 34.75 |
| one `yuv420p10le` among `yuv420p` | 35.01 | 34.96 | 34.05 |
| one `yuv444p10le` among `yuv420p10le` | 34.86 | 34.70 | 34.75 |
| one `pc` among `tv` | 34.86 | 34.26 (QP 39, not 38) | 34.75 |
| one `smpte170m` among `bt709` | 34.86 | 36.54 (QP 36, not 38) | 34.75 |
| one `tb` field order among progressive | 34.86 | 34.96 | 34.75 |

What the odd segment's encodes do carry over is its colour description, which the merge and the output then drop: they declare `pc`, `smpte170m` and `field_order=tb` where the merge of the encodes and the output declare `tv`, `bt709` and `progressive`. What a lost label costs depends on how the two sides are paired, so both pairings of the odd third are given, on the same frames of the same files:

| Pairing of the odd third of the output against its source segment, in dB | one `pc` among `tv` | one `smpte170m` among `bt709` |
|---|---|---|
| each side read as its own file declares it, libavfilter bringing one into the other's label: the encode's own loss and the label together | **26.30** | **23.99** |
| both sides relabelled alike (`setparams=colorspace=bt709:range=tv`), nothing converted: the encode's loss alone, the table above | 34.26 | 36.54 |

The two thirds whose label was kept are 34.86 and 34.75 dB in both pairings of both runs: what separates the two lines is the label the output no longer carries for its odd third. Which pairing a figure comes from therefore has to be said: read as declared, a sound encode measures as a poor one. The interlaced run came out figure for figure the control's, the same QPs, the same PSNR per third and the same final VMAF: what is lost there is the instruction to deinterlace those 24 frames, not a picture. None of those three runs wrote masters: of the eight, only the full chroma case printed a masters line.

**The two pixel format cases completed with status 0 and an output whose pictures are sound, and a final VMAF that is meaningless and is written into that output's tags.** The reference of the final VMAF is the stream-copy merge of the user's own segments, which declares the first segment's pixel format for all 72 frames:

| Directory | the reference declares | its thirds against the source segments |
|---|---|---|
| control | `ffv1` `yuv420p10le` | the three identical to them (PSNR `inf`) |
| one `yuv420p` among `yuv420p10le` | `ffv1` `yuv420p10le` | the first and the last identical, **the odd one not the segment's pictures** |
| one `yuv420p10le` among `yuv420p` | `ffv1` `yuv420p` | the same |

What each reference declares is what the probe run beside them printed; the comparison of its thirds was made on 2026-12-07 from the merges the runs left, each third against the source segment it was cut from, paired by frame index and nothing relabelled (the two declare the same colours here, only the pixel format differs): `ffmpeg -i <source_segments_merged.mkv> -i <in/seg_0N.mkv> -lavfi "[0:v]trim=start_frame=24:end_frame=48,setpts=N[d];[1:v]setpts=N[r];[d][r]psnr" -f null -` for the odd third, and the same with the other two spans. Every third whose pixel format is the reference's came back identical to its segment (`inf`), the odd third of the two mixed directories never did.

No dB figure is given for that odd third, because a damaged stream decoded twice does not give the same pictures. On the 8-bit-among-10-bit reference, the one the ffv1 decoder prints `bytestream end mismatching by -7` on (the run printed that line too), the command above gave 14.57, 14.58 and 14.58 dB on average over its 24 frames in three runs and, in a fourth at `-threads 1`, 9.68 dB with other per-frame extremes: the decoder does not put the same garbage in those frames twice, so a figure measured there says nothing about another decode of the same file. The reverse case, whose decode printed no line at all, was measured once and gets no figure either.

Frame 34 of each reference looked at: in the first it is the picture of frame 23, the last frame of the previous segment, instead of frame 34; in the second it is visibly corrupt, green streaks across the right half, the bars at the wrong widths, a band of garbage at the top. The same frame of each output is clean. What the two runs then reported, against the control:

| Fidelity | control | one `yuv420p` among `yuv420p10le` | one `yuv420p10le` among `yuv420p` |
|---|---|---|---|
| minimum, p1, p5, p10, p25 | 90.68, 90.68, 91.25, 91.52, 92.96 | **0, 0, 0, 0, 0** | **0, 0, 0, 0, 0** |
| median | 93.615451 | 92.643687 | 92.665892 |
| harmonic mean | **93.456614** | **2.516169** | **1.937766** |
| mean | 93.46993 | 62.816137 | 62.280986 |
| maximum | 95.612213 | 95.745224 | 95.44569 |
| the original score's harmonic mean | 93.134456 | 2.46893 | 1.937589 |

Those figures went into the output: `SPTENC_VMAF_RESULT_MIN` to `SPTENC_VMAF_RESULT_P25` at 0, `SPTENC_VMAF_RESULT_MEDIAN=92.643687`, `SPTENC_VMAF_RESULT_HMEAN=2.516169`, `SPTENC_VMAF_RESULT_MEAN=62.816137`, `SPTENC_VMAF_RESULT_MAX=95.745224` and `SPTENC_VMAF_ORIGINAL_RESULT_HMEAN=2.46893` for the 8-bit-among-10-bit run. All the run said about it was eight `ERROR:` lines: four while the frame counts were verified, each `[ffv1 @ ...] [error] bytestream end mismatching by -7`, and four while the final VMAF ran, two of that message without its `[error]` tag, each followed by `Last message repeated 1 times`. The reverse case printed no decoder line at all.

The search itself is not affected in any of these runs: every segment is encoded and scored against its own file, so the gate held on each of them and the QPs are the control's or within 2 of them.

The one case the run came out sound in every figure is **`yuv444p10le` among `yuv420p10le`**: a full chroma segment makes sptenc write a 4:2:0 master for all three segments (`-c:v ffv1 -g 1 -pix_fmt yuv420p10le` each, `Masters written in 0s (752.08 KiB)`), so the search, both merges, the final VMAF and the output are all in one format, the reference decoding as 72 frames of `yuv420p10le` without an error, at a fidelity harmonic mean of 93.435746 against the control's 93.456614. The three colour and scan cases scored 93.923940, 93.734402 and 93.456614, their references decoding as 72 uniform frames without an error: neither the per-segment gate nor the final VMAF reads a label.

What these runs do not settle:
- Synthetic segments, one encoder (`libx265`), one machine, one ffmpeg, one run per case, the decoders ffmpeg's software ones. Whether another encoder normalises the format of its encodes as libx265's `-profile:v main10 -pix_fmt yuv420p10le` does here was not checked.
- The odd segment is the second of three: a directory whose **first** segment is the odd one was not run (that an interlaced first segment is refused by `checkProgressive`, which reads that segment alone, is read in the code, not run), and neither was a directory of more than three segments.
- The primaries and the transfer were not run, nor a segment holding no video stream, nor RGB segments mixed with another property, nor a frame rate that can not be read.
- The scan type case is a stream declaring the `tb` field order; a really field-coded stream (field pictures) was not run.
- Every run was given the same original file: one matching the odd segment's properties was not run.
- Why the reference of the 8-bit-among-10-bit run shows the previous segment's picture at frame 34 where the reverse case's is corrupt, and why that reverse case printed no decoder line at all, was not established.
- Whether a mislabelled range or matrix looks wrong in a real player: only the PSNR between the two readings and pictures of a saturated test pattern on one display were looked at.

### The average frame rate short MP4 segments declare

What holding every segment of a directory to the check of a source's declared rates (`r_frame_rate` against `avg_frame_rate`, within 1e-3 fps) would refuse: `encode` makes it on the first segment alone. On darwin/arm64, ffmpeg 9.1; the files were not kept.

- **Two MP4 segments** at 24000/1001 fps and a timescale of 12800, of 24 and 12 frames, were refused: `declares 24000/1001 fps where its average is 153600/6407 fps`. Without the check on every segment the same directory completed, its 36 frames 41 and 42 ms apart, and the measured durations of the segments' frames spread over one tick, 0.078 ms.
- **Where that average comes from:** it is 24 × 12800 / 12814, a track of 12,814 ticks, where 24 frames last 12,812.8. The two rates are 0.0022453 fps apart on 24 frames; the same error over 120 frames is 4.491e-4 fps, under the check's bound (computed).
- **At a timescale of 1000**, a segment of 7 frames was refused the same way.

### Pre-split segments declaring another chroma location

What `encode` did with a pre-split directory whose second segment holds its chroma at another location than the two others, and declares it, before it compared the location. Run on 2026-12-25.

- **Machine:** the Ryzen 9 9950X3D under WSL2 (linux/amd64), ffmpeg's master build `N-130592-g2f9b44c128-20261223` and `n9.0.2-22-g46d8f462ee-20261001`, each run once per directory with its own ffprobe, mkvpropedit v82.0. sptenc built from `9ab8dc9`, which compared no chroma location (its outputs tag `sptenc_version=v0.1.1-0.20261224175225-9ab8dc9a8769`).
- **Segments:** 72 frames of `testsrc2` at 320×192 and 24000/1001 fps written as FFV1 `yuv444p10le`, `tv`, `bt709` (`-vf format=yuv444p10le,setparams=range=tv:colorspace=bt709:color_primaries=bt709:color_trc=bt709`), then subsampled to `yuv420p10le` three times by the master build, `-vf scale=out_chroma_loc=<left|center|topleft>,format=yuv420p10le -c:v ffv1`, each declaring its location (ffprobe: `chroma_location=left`, `center`, `topleft`). The chroma planes really differ: center against left 48.37 dB on Cb and 45.84 on Cr, top left against left 47.03 and 44.78, luma identical. Three segments of 24 frames cut losslessly (`trim`, FFV1): frames 0 to 23 and 48 to 71 from the left version, frames 24 to 47 from the left (control), center or top left version. The original file: the 72 frames of the left version.
- **Runs:** `sptenc --debug --ffmpeg-path <ffmpeg> --ffprobe-path <ffprobe> encode -e libx265 -f full_left.mkv -s <cache> -t <tmp> <directory> <output>`, an empty cache per run, the default profile.
- **Pairings.** Every PSNR pairs by frame index (`setpts=N`). The master build's libavfilter negotiates the chroma location: where two inputs of `psnr` declare different ones it inserts a scaler converting one into the other's (`auto-inserting filter 'auto_scale_0'` under `-v verbose`), so that the same pictures labelled `left` and `center` came out at 35.61 dB on Cb (9.0.2: identical). "Relabelled alike" sets both sides to `left` (`setparams=chroma_location=left`), nothing converted. "Read as declared" upsamples each side to `yuv444p10le` from the location it declares (`scale,format=yuv444p10le`, then both relabelled unspecified so that no scaler is inserted after), with the master build: its scaler reads the location of the frames (the left version upsampled read as left at 37.15 dB on Cb against the 4:4:4 source, read as center or as declaring none at 33.32), where 9.0.2's reads none (33.32 whatever the label).

Both builds gave the same figures in every run: status 0, no `WARNING:` line, QP 36 on all three segments, 5, 5 and 3 attempts. What each declared:

| | control | center among left | top left among left |
|---|---|---|---|
| the odd segment's encode | `left` | `center` | `topleft` |
| the merge of the encodes, the output, each of its 72 frames | `left` | `left` | `left` |
| the merge of the source segments (the final VMAF's reference) | `left` | `left` | `left` |

The output's extradata is the first encode's (`ffprobe -show_data_hash sha256`), the odd encode's not in it; its middle third holds the odd encode's frames bit for bit (`-f framemd5`). The reference holds each segment's pictures (PSNR `inf` per third, relabelled alike).

PSNR of each third of the output against its source segment, average over Y, Cb and Cr (Cb, Cr):

| Pairing | third | control | center among left | top left among left |
|---|---|---|---|---|
| relabelled alike | 1 (odd) | 36.23 (35.93, 35.03) | 36.28 (36.03, 35.04) | 36.08 (35.62, 34.79) |
| read as declared | 0 | 36.57 | 36.57 | 36.57 |
| read as declared | 1 (odd) | 36.56 (36.89, 36.16) | **32.93** (32.98, 30.91) | **34.40** (34.43, 32.92) |
| read as declared | 2 | 36.33 | 36.33 | 36.33 |
| against the 4:4:4 source, read as declared | 1 (odd) | 33.58 (33.53, 31.82) | 31.55 (31.46, 29.31) | 32.10 (31.92, 30.05) |

Luma is the same in every pairing (36.67, 36.73 and 36.60 dB on the odd third): what the output loses is where the odd third's chroma sits.

The final VMAF and its tags, fidelity: control `SPTENC_VMAF_RESULT_MIN=92.063484`, `HMEAN=94.045182`, `MEAN=94.056966`; center among left 91.653694, 93.994308, 94.00691; top left among left 90.448119, 93.927037, 93.939366. The odd third of the final pass is within 0.28 of that segment's own pass per frame in the master build's three runs alike (9.0.2's not compared): the reference and the encodes declaring the same location, nothing is converted, and the scores are those of the odd segment's own pictures.

What these runs do not settle: synthetic segments, one encoder, one machine, one run per case and build; the odd segment second, never first or last; 4:2:0 alone (4:2:2 and 4:4:0 not run); "read as declared" is the master build's scaler, a player's upsampling was not run.

libvmaf scored a pair of the same pictures labelled `left` and `center` 100 at 320×192: the chroma features of the v1 models (SpEED) read 0 at that size, so the pair says nothing of what VMAF sees of the chroma (see [VMAF across two locations](#vmaf-across-two-locations) for one that does).

### Pre-split segments differing in their codec headers

`encode` on the same kind of files (see [Files of a concat differing in their codec headers](#files-of-a-concat-differing-in-their-codec-headers)), before it compared them, run on 2026-12-26 on the same machine and build: `sptenc encode --encoder libx265 --original-file <original> <directory> <output>`, the default profile, three Matroska segments of 24 frames of a 320×192 `testsrc2` at 24 fps, the second one encoded with other options, each run from an empty cache.

| The second segment | Before | Fidelity harmonic mean (minimum, median) tagged in the output |
|---|---|---|
| FFV1, HEVC, the same options | status 0 | 93.594795 (90.655994, 93.713623), 93.747174 (91.050794, 93.916669) |
| HEVC, coding tree of 32 among 64 | status 0, no error line | **1.937994** (0, 93.008208) |
| FFV1, another coder | status 0, no error line | **1.937848** (0, 92.835337) |
| MPEG-4 Part 2, `-mpeg_quant` | status 0, no error line | 93.747206 (89.862225, 93.894722), against a reference whose second third is not the segment's pictures (36.73 dB on such a pair of files) |
| FFV1, 16 slices among 4 | failed after the search: `frame count mismatch: source has 48 frames but encoded output has 72 frames` | no output |
| HEVC, without wavefronts | the same | no output |
| H.264, CAVLC and one reference | status 0 | 93.859572 (91.132149, 93.935217) |

After: the five directories whose merge is wrong refused before anything is encoded, the others the same three figures. Limits: one source, one encoder, one run per directory and build.

**With `hevc_nvenc`**, the segments decoded by NVDEC (an RTX 5090), directories of two segments, one run each, the merge of the segments decoded by NVDEC (before) and in software where their headers differ (after):

| The two segments | Before | After |
|---|---|---|
| H.264, 1 reference frame and no B-frames, then 8 and 3 | failed after the search, at the frame count of the merge (ffmpeg's exit status 187, `No decoder surfaces left`) | status 0, fidelity harmonic mean 93.338072 |
| AV1 of libsvtav1, then of libaom | status 0, 93.274987 | the same |
| H.264 of one set of options (its merge still decoded by NVDEC) | status 0, 93.278148 | the same |
| H.264, the second's last packet damaged (47 frames of 48) | status 0, 93.288139 | the same |
| H.264, one encode with `intra-refresh=1` cut in two (24 and 13 frames alone, 48 in the merge) | failed after the search: `source has 48 frames but encoded output has 37 frames` | the same |

The five with `libx265`, no hardware decoder: the first completes before too (93.442191), the last fails the same way.

## Pre-split segments holding their video at another index

What `encode` did with a pre-split directory whose segments do not all hold their video stream at the same index among their streams, before it compared those indexes (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)); the properties they declare are in [Pre-split segments differing in another property](#pre-split-segments-differing-in-another-property). Run the night of 2026-12-07 into 2026-12-08.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), ffmpeg and ffprobe 9.1 (Homebrew), libvmaf giving its version as 3.2.0 on every VMAF line these runs printed, the only version besides sptenc's own tag below that their output holds; the machine itself was read on 2026-12-08, the day they ended, as macOS 27.2.1 (build 26B131), kernel `RELEASE_ARM64_T6041`, darwin/arm64, with go1.27.4. sptenc built from commit `de01f87` with two files uncommitted, neither of them in the encode path (`AGENTS.md`, and the check of the forms TransNetV2's AVX kernel may use, `transnetv2/kernels_source_test.go`): the outputs tag `sptenc_version=v0.1.1-0.20261207223120-de01f87363b9+dirty`.
- **Runs:** `sptenc --debug encode -e libx265 -f <original> -s <cache directory> -c <case> -t <temporary directory> <directory> <output>`, at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`; one run per directory, each from an empty cache of its own (a cache profile of its own) and its own temporary directory, then each of them run a second time the same way. No duration is given: another program was loading the machine.
- **Segments:** five directories of three Matroska segments of about 1 s, 320×192 at 24 fps, FFV1 10-bit 4:2:0 video and FLAC audio, 24 video packets and 47 audio packets each, cut from one 3 s original with the segment muxer and their streams reordered with `-map` where a case needs it. Every segment declares what the first one declares (`yuv420p10le`, `tv`, `bt709`, no primaries, no transfer, progressive, `24/1`), so the rest of the comparison chain has nothing to say about any of them. The original file every run was given is that same 3 s file, its video at index 0 and its audio at index 1.

| Directory | seg000 | seg001 | seg002 |
|---|---|---|---|
| control | video, audio | video, audio | video, audio |
| the odd segment second | video, audio | **audio, video** | video, audio |
| the odd segment first | **audio, video** | video, audio | video, audio |
| all audio first | audio, video | audio, video | audio, video |
| a second video stream | audio, video | **its own video, then the same pictures negated, no audio** | audio, video |

The last directory is a construction and not a likely mistake: its second segment holds two video streams of identical declarations, its own at index 0 and the decoy at index 1. Its purpose is to show that the frame count check below is a side effect and not a rule.

**The search is untouched in every case.** All five runs chose QP 37, 39, 39 in 4, 6 and 4 attempts, a mean of 38.33 with a standard deviation of 1.15, 14 attempts for 336 encoded frames: every encoder call maps `0:v:0` of the segment **file**, which takes that file's video whatever its index, and each segment's own VMAF pass reads the same file. Only the merge of the source segments is hit, and with it the final VMAF, its report and its tags.

**What that merge holds.** `encode` merges the user's own segments to make the reference of the final VMAF, with the concat demuxer and `-map 0:v:0 -c copy`. That mapping takes the first video stream of the **demuxer's** output, whose layout is the first file's, and the demuxer pours each later file's stream *i* into output stream *i*:

| Directory | video packets in the merge | timestamps carried by 2 packets | frames decoded | decode error lines |
|---|---|---|---|---|
| control | 72 | 0 | 72 | 0 |
| the odd segment second | 95 (24 + 47 + 24) | 23 | 48 | 94 |
| the odd segment first | 118 (24 + 47 + 47) | 45 | 24 | 191, ffmpeg exiting 69 |
| all audio first | 72 | 0 | 72 | 0 |
| a second video stream | 72 | 0 | 72 | 0 |

The error kinds, repeats not collapsed: with the odd segment second, 47 `slice count 0 is invalid (max=4)` and 47 `Error submitting packet to decoder: Invalid data found when processing input`, one pair per audio packet of the odd segment; with it first, 94 `slice count 0 is invalid (max=4)`, 80 `Error submitting packet to decoder`, 14 `Decoding error: Invalid data found`, then `Decode error rate 0.79661 exceeds maximum 0.666667` (94 bad packets of 118) and the decoder thread terminating. Both merges still declare one `ffv1` 320×192 `yuv420p10le` video stream: nothing about the file says it is broken.

What each run did:

| Directory | Exit status | Output | How it ended |
|---|---|---|---|
| control | 0 | written | — |
| the odd segment second | 1 | none | 94 `ERROR:` lines, then `FATAL ERROR: frame count mismatch: source has 48 frames but encoded output has 72 frames. This will cause VMAF misalignment` |
| the odd segment first | 1 | none | 191 `ERROR:` lines, then `FATAL ERROR: could not count frames in source for verification: error during ffmpeg execution: exit status 69` |
| all audio first | 0 | written | — |
| a second video stream | 0 | written | no warning, and the final VMAF below |

No run of the five printed a `WARNING:` line, and the two that failed printed no `ERROR:` line before their search was over either: both printed the banner, the gate, their `DEBUG:` lines and then the same three per-segment result lines and the same search summary as the control, word for word, paid the 14 attempts and wrote both merges, and only then did their first `ERROR:` line come out. Which message comes out depends on where the odd segment sits — second, sptenc's own frame count check with a readable number; first, the frame counter itself on ffmpeg's `exit status 69`, the merge being worse there, since the demuxer's video index is then the odd segment's (1) and **every other** segment contributes its audio and loses its video (48 of 72 frames gone, against 24 of 72).

**A uniform layout is sound.** Three segments all holding their audio first exited 0 and gave the control's figures, figure for figure: fidelity minimum 90.49792, p1 90.49792, p5 91.426128, p10 91.529626, p25 92.781978, median 93.913109, harmonic mean 93.636501, mean 93.653185, maximum 96.483337, the original score's harmonic mean 93.202298, banding added +0.284833 on average over the frames and +0.641253 on the worst, and the same tags in both outputs. What costs is a disagreement between the files, not an index other than 0 — the rule the `concat` command already enforces (see [Files of a concat differing in a property](#files-of-a-concat-differing-in-a-property)).

**The run that completes and reports a score 92 points off.** With the second segment holding two video streams, the chain compares its *first*, which agrees with everything, and accepts the directory; the encoder encodes index 0, its real video, and the merge takes each file's stream 1, so the middle third of the reference is the decoy. Exit status 0, no warning, 72 packets, 72 frames and no decode error line in the merge, and this final VMAF:

| Fidelity | control, and all audio first | a second video stream |
|---|---|---|
| minimum, p1, p5, p10, p25 | 90.49792, 90.49792, 91.426128, 91.529626, 92.781978 | **0, 0, 0, 0, 0** |
| median | 93.913109 | 92.91113 |
| harmonic mean | **93.636501** | **1.93811** |
| mean | 93.653185 | 62.63985 |
| maximum | 96.483337 | 96.483337 |
| the original score's harmonic mean | 93.202298 | 1.93779 |

Those figures went into the output: `SPTENC_VMAF_RESULT_MIN` to `SPTENC_VMAF_RESULT_P25` at 0, `SPTENC_VMAF_RESULT_MEDIAN=92.91113`, `SPTENC_VMAF_RESULT_HMEAN=1.93811`, `SPTENC_VMAF_RESULT_MEAN=62.63985`, `SPTENC_VMAF_RESULT_MAX=96.483337` and `SPTENC_VMAF_ORIGINAL_RESULT_HMEAN=1.93779`.

**The output of that run is sound; the report is what lies.** PSNR of its middle third (frames 24 to 47), paired by frame index:

| Pair | PSNR average |
|---|---|
| the merge's middle third against the decoy | **inf** (bit-identical) |
| the merge's middle third against the real segment video | 4.806049 dB |
| the output's middle third against the real segment video | **34.202183 dB** |
| the output's middle third against the decoy | 4.816998 dB |
| the control's output against its three segment videos merged | 34.675855 dB |

So every segment was encoded from its own video and passed its own gate at the control's QPs, and the user is handed a harmonic mean 92 points away from what the file holds. **That the encodes are right whatever the index is measured on this run alone**: the two failing directories wrote no output, and for them the claim rests on their identical QPs and on each encoder call mapping `0:v:0` of the segment file — an inference, not a measurement.

**Why the frame count check caught two of the three, and is no rule.** It compares the frames **decoded** from the merge with the frame counts the search verified. Audio packets poured into a video track decode to nothing, so the count comes out short by exactly the frames the odd segment lost (48 against 72) and the check fires. It fires only because those packets are undecodable: where they decode, as the second video stream does, the counts match and nothing is left to notice. Read from the code and from the two measured counts; no other kind of foreign stream was run.

**The `concat` command refuses the same three directories**, each after counting the frames of its files and before anything is written: `seg001.mkv holds its video as stream 1 where seg000.mkv holds its video as stream 0: the files of a directory must all hold their video at the same index, the concat demuxer matching the streams of its files by index`, the indexes the other way round for the two directories whose first segment holds its audio first, where the control and the uniform directory merge with exit 0. Two code paths feeding one demuxer disagreed, which is what the comparison added to the pre-split chain closes.

What these runs do not settle:
- Synthetic segments, one encoder (`libx265`), one machine, darwin/arm64, ffmpeg 9.1, three segments per directory, the odd segment second or first and never last, no MP4 input, and no directory of more than three files. Each case was run twice: the same exit status, the same fatal message and the same final VMAF row both times.
- The foreign stream poured into the video track was FLAC audio or a second FFV1 video stream. No subtitle or data stream was run.
- No directory whose segments hold **different numbers** of streams, their videos all at one index, was run: that shape maps each video to the right output stream by index.
- Where masters are written (an RGB directory, or one holding a full chroma segment), the reference of the final VMAF becomes sptenc's masters, each written video only and so each holding its video at index 0, and the demuxer cannot mix: read in the code, not run.
- Whether a segment holding a second video stream beside its own, where every segment's video sits at index 0, takes the right stream into the merge: read in the code, the mapping taking the demuxer's first video stream, not run.
- Only what each segment declares, plus the index of its video stream, is compared between the segments, and nothing is decoded for that comparison: a segment whose pictures do not match its declarations is not detected, and neither is a property changing inside a segment.

## Pre-split segments that do not decode alone to what their merge holds

What `encode` did with a pre-split directory whose segments decode alone to fewer frames than the stream-copy merge of the segments holds, the reference of the final VMAF, before it read their video packets (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)). Run on 2026-12-26.

- **Machine:** the AMD Ryzen 9 9950X3D under WSL2 (linux/amd64), ffmpeg and ffprobe of ffmpeg's master build of 2026-12 (`N-130592-g2f9b44c128-20261223`), mkvmerge v82.0. sptenc built without this check ("before", the commit it is made on) and with it ("after"), every directory below run with both. No GPU: every decode in software.
- **Runs:** `sptenc --debug encode -e libx265 --stats-cache-dir <cache> --cache-profile test --tmp-dir <temporary directory> -f <original> <directory> <output>`, the default profile, `vmaf_v1.0.16_3d0h`, each run from an empty cache and temporary directory of its own, one run per directory and build. The original given is the file the segments were cut from (for sptenc's own `split`, the FFV1 clip).
- **Sources:** one synthetic clip of 6 s, 320×180 at 24000/1001 (144 frames), three scenes of 2 s (`testsrc2`, `smptebars`, `mandelbrot`), FFV1 and FLAC, encoded with a keyframe every 24 frames and no scene cut: libx265 with 3 B-frames and `open-gop=1` or `0`, libx264 with 2 B-frames and `open-gop=1` or not, and libx264 with AAC audio; 4:4:4 versions of the open-GOP HEVC and the closed-GOP H.264.
- **Directories:** cut by a stream copy with ffmpeg's segment muxer (`-segment_time 1`, on the keyframes: six segments of 24 packets, more or fewer where leading pictures move across a cut), with `-reset_timestamps 1` where named, between two keyframes (`-segment_frames 30,66,102 -break_non_keyframes 1`), and by mkvmerge (`--split timestamps:1.001s,2.002s,3.003s,4.004s,5.005s`); sptenc's `split` of the FFV1 clip (three segments of 48 frames). "The first segment alone": the first file of the cut removed, so that the directory's first segment is the only one starting on a CRA picture with leading pictures (HEVC, keyframes from frame 48 on forced to IDR pictures) or on packets before a keyframe (H.264 cut at frames 12, 48, 72, …). The MP4 edit list: a closed-GOP H.264 MP4 cut at 1.4 s by an input seek and a stream copy of 0.6 s (`-ss 1.4 -i … -c copy -t 0.6`), which starts on the keyframe of frame 24 and hides the 11 packets before 1.4 s, after the first segment of the MP4 cut; and the same cut as the first segment, at 0.4 s (`-ss 0.4 -i … -c copy -t 0.6`: 26 packets from the keyframe of frame 0, 9 of them hidden), before the MP4 segments from frame 24. The first segment cut between two keyframes with `-reset_timestamps 1`: the closed-GOP H.264 cut at frames 9 and 48 (`-segment_frames 9,48 -break_non_keyframes 1 -reset_timestamps 1`), the first file removed, so that the first segment holds frames 9 to 47, 39 packets, two of them before its keyframe (frame 24) without a presentation timestamp, and the second frames 48 to 143. The time bases: the first (1/100000) or the third (1/90000, 1/1000) segment of the MP4 closed-GOP H.264 cut copied again with `-video_track_timescale`, the others at 1/24000. The MP4 first segment cut on a CRA picture: the open-GOP HEVC clip cut by an input seek on the CRA picture of frame 24 to its end (`-ss 1.001 -i … -c copy`, into MP4: 123 packets, the 3 leading pictures of that picture hidden by the edit list, and the 24 samples before it in the file, 144 packets with the edit list ignored), alone in its directory; and, from another clip of 4 s of `testsrc2` at 320×192 encoded the same way (96 frames), the same cut (74 packets, 2 hidden, 96 with the edit list ignored) followed by a closed-GOP HEVC segment of 48 frames, its original that clip; and the first cut stopped at 0.96 s (`-t 0.96`: 29 packets, 3 hidden, 50 with the edit list ignored) followed by the segment muxer's closed-GOP HEVC segments from frame 48, refused as of a variable frame rate before and after (its average rate 10000/417).

**Before: the directories that failed after their search.** Each paid its whole search, wrote both merges, and failed with nothing naming a segment:

| Directory | Encodes before the failure | How it ended |
|---|---|---|
| open-GOP HEVC, Matroska | 29 | `frame count mismatch: source has 144 frames but encoded output has 133 frames` |
| open-GOP HEVC, mkvmerge's split | 29 | the same |
| open-GOP HEVC, `-reset_timestamps 1` | 29 | `Can't write packet with unknown timestamp` in the merge of the segments, ffmpeg exiting 234 |
| the first segment alone holding leading pictures, `-reset_timestamps 1` | 21 | the same |
| open-GOP H.264, Matroska, MP4, mkvmerge's split | 29 each | 144 against 136 frames |
| H.264 cut between two keyframes | 20 | 144 against 102 frames |
| an MP4 edit list hiding packets of a segment after the first | 11 | 50 against 41 frames |
| an MP4 edit list hiding packets of the first segment | 32 | 146 against 137 frames |

The open-GOP HEVC cut into MP4 was refused at once, before and after, as of a variable frame rate before (`checkSourceVideo` of its first segment), for its leading pictures after. A directory whose first segment holds no keyframe at all was refused before and after by the count of its frames (`ffmpeg did not count any frame`).

What the segments hold, read from their packet lists (`ffmpeg.CountVideoPackets`) and decoded alone: in the open-GOP HEVC cut, the second segment 26 packets, 3 of them presented before the start of its video, 23 frames decoded alone; in the open-GOP H.264 cut, the third 24 packets, 2 before its start, 22 frames; in the `-reset_timestamps 1` cut of the open-GOP HEVC, 3 of the second segment's 26 packets without a presentation timestamp; in the cut between two keyframes, the second segment starting on a packet that is no keyframe, 36 packets and 18 frames decoded alone; the MP4 segment behind its edit list, 26 packets, 11 before its start, 17 frames; the first segment behind its edit list, 26 packets, 9 flagged discarded, 17 frames decoded alone and 26 stream-copied into Matroska (26 with its edit list ignored, `-ignore_editlist 1`, too), and the merge of that directory 146 frames, 26 for that segment.

**After: refused before anything is written.** Each of those directories was refused with the segment named, before the frames of the segments were counted and before any master or encode, no temporary directory left and nothing said of one, no output: 0 encodes in every run. The refusals read `segment seg_01.mkv decodes alone to 23 frames of its 26 video packets, 3 of them presented before the start of its video …`, `3 of the 26 video packets of segment seg_01.mkv have no presentation timestamp …`, `segment seg_01.mkv does not start its video on a keyframe …` and `segment seg_00.mp4 decodes alone to 17 frames and to 26 stream-copied into Matroska, 9 of its 26 video packets hidden by its edit list …`.

**The directories that completed, before and after.** 20 directories, each completing after the change with the very output video packets (the MD5 of the list `ffmpeg -map 0:v -c copy -f framemd5` gives) and the final VMAF it had before:

| Directory | Output video packets | Fidelity harmonic mean |
|---|---|---|
| closed-GOP H.264: Matroska, `-reset_timestamps 1`, MP4, mkvmerge's split | 144 | 93.345207 |
| closed-GOP H.264 with AAC audio: Matroska, mkvmerge's split | 144 | 93.345207 |
| closed-GOP H.264 MP4, a segment at 1/100000, 1/90000 or 1/1000 among segments at 1/24000 | 144 | 93.345207 |
| closed-GOP HEVC: Matroska, mkvmerge's split | 144 | 93.606188 |
| sptenc's `split` (FFV1) | 144 | 93.558781 |
| the first segment alone holding leading pictures (HEVC) | 120 | 93.650287 |
| the first segment alone starting before a keyframe (H.264) | 120 | 93.28239 |
| the first segment alone starting before a keyframe, `-reset_timestamps 1` (H.264), two of its packets before that keyframe without a presentation timestamp | 120 | 93.822974 |
| 4:4:4 open-GOP HEVC, with and without `-reset_timestamps 1` | 133 | 93.694404 |
| 4:4:4 H.264 cut between two keyframes | 102 | 93.630221 |
| the MP4 first segment cut on a CRA picture, alone (HEVC) | 120 | 93.249093 |
| the MP4 first segment cut on a CRA picture, then a closed-GOP segment (HEVC, the clip of 4 s) | 120 | 94.065963 |

None of the closed-GOP segments holds a packet presented before the start of its video, so none was decoded by the change. The 4:4:4 directories get masters, each written from its segment decoded alone, which the merge takes: they completed before and after, their frames lost against the original said before the search (`the segments hold 133 frames where the original file holds 144`, and 102), and their packets are not read. The directories whose first segment alone loses frames lose them in the merge too, its stream copy starting on the first keyframe: the merge of the `-reset_timestamps 1` one, whose packets without a timestamp come before that keyframe, held the pictures of the segments each decoded alone, in order, as before the change.

**An MP4 first segment hiding leading pictures alone.** Open-GOP HEVC with its keyframes from frame 48 on forced to IDR pictures, remuxed to MP4 and cut by an input seek on the CRA picture of frame 24 (`-ss 1.001 -i … -c copy -frames:v 27`: 27 packets, the 3 leading pictures of that picture hidden by the edit list), then the segments of that MP4 from frame 48: the cut decoded to 24 frames as it is, stream-copied into Matroska and with its edit list ignored, and a merge of the directory by ffmpeg's concat demuxer in a stream copy to Matroska held 120 frames, the pictures of the segments each decoded alone, frame for frame. Not refused by the change, where a frame per packet asked of the first segment would refuse it; `encode` refuses that directory as of a variable frame rate before and after (its first segment declares an average rate of 27000/1127 for 24000/1001, the hidden packets counted).

**An MP4 first segment holding the samples before its keyframe.** The two directories of the MP4 first segment cut on a CRA picture completed before the change, the merge of the segments, kept by `--debug`, holding the pictures of the segments each decoded alone, in order (120 frames each). Counted with its edit list ignored (`-ignore_editlist 1`), such a segment gives the samples before the CRA picture that no demuxer reading the edit list gives, the merge's included, and a refusal on that count refused both before the search (`segment s1.mp4 decodes alone to 72 frames and to 96 with its edit list ignored`, and 120 against 144); counted stream-copied into Matroska, as the change counts it, both complete with the output video packets and final VMAF they had before. The cuts measured one by one, each counted as it is, with its edit list ignored, stream-copied into Matroska (`ffmpeg -i <cut> -map 0:V:0 -c copy -f matroska`, then a count), and merged alone by ffmpeg's concat demuxer in a stream copy to Matroska: on 17 MP4 cuts by input seeks at 0.2 to 1.2 s of closed-GOP H.264, open-GOP H.264 and open-GOP HEVC, the stream copy decoded to the count and the pictures (MD5 of the decoded frames) of that merge every time, and to the count with the edit list ignored on 8 of them; on the 9 others the edit list ignored gave the samples before the keyframe the edit list starts from too (96 against 72, 50 against 26, 144 against 120). The 7 cuts on a CRA picture of open-GOP HEVC decoded to the same count and pictures as they are, stream-copied and merged (72, 24, 26 and 120 frames); a closed-GOP H.264 cut at 1.05 s, 72 packets listed, 1 hidden, decoded to 71 frames alone, 72 stream-copied and 96 with its edit list ignored, refused either way. Every directory of this section run with the build before the check and with the build after it, 40 in all: the same status, number of encodes, output video packets and final VMAF for 28 (the 25 completing, the first segment holding no keyframe, and two refused as of a variable frame rate by both); the 12 others are the directories refused by the change, 10 of them after a whole search before it and 2 refused as of a variable frame rate before it.

**MP4 segments after the first whose edit list starts inside their first picture.** The closed-GOP H.264 MP4 cut on its keyframes, its second segment replaced by an input seek inside the picture of its keyframe (`-ss 1.01`, `1.02`, `1.025`, `1.03` and `1.04` before `-i`, `-c copy -frames:v 24`: frames 24 to 47, no packet hidden, the first picture shown 32.7, 22.7, 17.7, 12.7 and 2.7 ms). The chain lets them through (no packet presented before the start, none discarded), where `concat` refuses the last three (`seg_01.mp4 shows its first picture for 17.708 ms only …`). Each completed, before and after, with the output video packets and final VMAF of the directory cut on its keyframes (144 packets, 93.345207), the merge of the segments holding their pictures in order; for the last three, two steps of its sorted timestamps were not 41 or 42 ms and the frame count of that merge printed a `non monotonically increasing dts` error line. Not refused.

**The time bases.** The merge of the segments, kept by `--debug`, decoded to the pictures of the segments each decoded alone, in order (`-f framemd5` of both, compared), in the three MP4 directories mixing time bases as in the one of a single time base; its timestamps, sorted, held 109 (a first segment at 1/100000), 96 (a third at 1/90000) and 25 (a third at 1/1000) steps that are not 41 or 42 ms, spanning 1.418 s, 11.094 s and 5.964 s, against none and 5.964 s for the single time base, and the frame count of that merge printed `non monotonically increasing dts` error lines; the outputs and the final VMAF were those of the single time base. Not refused.

**The gaps.** Segments each holding their AAC audio, their video starting after it, in Matroska from the segment muxer and from mkvmerge's split: the merge held the pictures of the segments in order (1 and 0 steps off 41 or 42 ms, spanning 6.029 s and 5.987 s), and the final VMAF was that of the same segments without audio, 93.345207. The merge of the segments was left without the placement `concat` gives its files.

**MP4 segments whose edit list ends before their media.** Run on 2026-12-26 on the same machine and build, sptenc built from the commit before this refusal and with it, each directory run once with each, as above. An edit list ending before the media, as one rewritten to trim a file at its end without re-encoding it, has the mov demuxer read the packets after its end up to the next keyframe (and one more where the pictures are reordered) and flag them discarded, after the last picture: decoded alone the segment drops them, and the merge of the segments, a stream copy into Matroska, decodes them. The edit lists were rewritten in the MP4 files themselves (one edit, its media time kept, its duration in the movie's timescale given):

| Directory | Before | After |
|---|---|---|
| 6 s of 320×192 noisy `testsrc2` at 24 fps, closed-GOP libx264 without B-frames (`-g 24 -bf 0`), three MP4 segments of 2 s by stream copies, the second cut with `-t 3` and its edit list ended at 2000 ms (49 packets, 1 hidden after its 48 pictures) | 12 encodes, then `frame count mismatch: source has 145 frames but encoded output has 144 frames`, naming no segment | refused before anything is written: `segment seg_02.mp4 holds 1 video packet its MP4 edit list hides after its last picture …` |
| the same, the first segment so | refused: `segment seg_01.mp4 decodes alone to 48 frames and to 49 stream-copied into Matroska, 1 of its 49 video packets hidden by its edit list (as ffmpeg -ss before -i with -c copy cuts an MP4 file) …` | refused: `segment seg_01.mp4 holds 1 video packet its MP4 edit list hides after its last picture …` |
| the segment muxer's MP4 segments of the closed-GOP H.264 clip of this section (two B-frames), the second replaced by a stream copy of 2.002 s from its keyframe (`-ss 1.001` into the clip's Matroska encode, whose packets are the MP4's byte for byte; 48 frames, at the segments' 1/24000) whose edit list ends at 1001 ms (49 packets, 25 hidden after its 24 pictures) | 30 encodes, then 169 against 144 frames | refused: `segment seg_01.mp4 holds 25 video packets …` |
| the same, the first segment so | refused: `segment seg_00.mp4 decodes alone to 24 frames and to 49 stream-copied into Matroska, 25 of its 49 video packets hidden by its edit list (as ffmpeg -ss before -i …) …` | refused: `segment seg_00.mp4 holds 25 video packets …` |

Refused after, each with 0 encodes, before the frames of the segments are counted and before any master, no temporary directory left and nothing said of one, no output. Before, a segment after the first went through the chain: it starts on a keyframe and its hidden packets come after its last picture, not before its start, and the chain read the hidden packets of the first segment alone. The first segment was refused by the count of its stream copy, in words naming an input seek; with that count removed from the build before, the first directory without B-frames ran 12 encodes and failed on 145 against 144 frames, and the one with B-frames was refused as of a variable frame rate (its first segment declaring an average rate of 10000/417 for 24000/1001, the hidden packets counted): the merge decodes those packets wherever the segment is. ffmpeg's concat demuxer, in a stream copy to Matroska, merged the four directories into 145, 145, 169 and 169 frames. The first segment is now refused for those packets without being decoded, as every segment, and the count of its stream copy reached only by packets hidden before its first picture, which its refusal now says. The 40 directories of the earlier runs above, rebuilt by their scripts, ran again with both builds: the same status, encodes, output video packets, final VMAF and refusal for 39; the 40th, the MP4 first segment cut at 0.4 s, refused in the words `9 of its 26 video packets hidden by its edit list before its first picture`.

**The cost of the reading.** The packet list against a decode of the same file, three runs each, in the page cache: 20 s of 1080p FFV1, 12 to 22 ms against 0.97 to 1.41 s; 60 s of 1080p H.264, 17 to 19 ms against 0.53 to 0.55 s.

Limits: one synthetic source at 320×180, libx265 and libx264, ffmpeg's master build alone, one run per directory and build; libx265's `radl` option wrote no RADL picture (the NAL unit types of its stream were those of a closed GOP), so a segment whose leading pictures decode alone was not met; RGB segments were not run; the count of a first segment stream-copied into Matroska was compared with the merge of the cut alone by the concat demuxer on 17 cuts, and with the merge of its directory on three (the H.264 cut at 0.4 s and the two directories of HEVC cuts on a CRA picture); the copy, a second ffmpeg and a pipe for such a first segment alone, was not timed.

## Frames of a pre-split directory against the original file

The measurements behind the comparison of the frames of a pre-split directory, and of its output, with the original file's (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)): the tolerance at another frame rate, the original files that are not compared, and what the counts cost. Run on 2026-12-14 on the first machine of [Setup](#setup), its ffmpeg and ffprobe `n9.0.2-22-g46d8f462ee-20261001`, linux/amd64 under WSL2.

### Frames converted to another rate

`testsrc2` at 24000/1001 of 1, 7.3 and 61 s (24, 176 and 1463 frames), each converted by ffmpeg's `fps` filter (`-vf fps=<rate>`, its default rounding to the nearest frame) to 25, 30000/1001 and 60000/1001, written as FFV1 in Matroska and as MPEG-4 Part 2 in MP4, the frames of every file counted by `ffprobe -count_frames`; the durations computed from the counts and the rates in exact fractions (Python's `fractions`).

| Source frames | To | Frames | Difference from the source | Half a frame of the new rate |
|---|---|---|---|---|
| 24 | 25 | 25 | −1.000 ms | 20.000 ms |
| 24 | 30000/1001 | 30 | 0 | 16.683 ms |
| 24 | 60000/1001 | 60 | 0 | 8.342 ms |
| 176 | 25 | 184 | +19.333 ms | 20.000 ms |
| 176 | 30000/1001 | 220 | 0 | 16.683 ms |
| 176 | 60000/1001 | 440 | 0 | 8.342 ms |
| 1463 | 25 | 1525 | −19.292 ms | 20.000 ms |
| 1463 | 30000/1001 | 1829 | +8.342 ms | 16.683 ms |
| 1463 | 60000/1001 | 3657 | −8.342 ms, exactly half a frame | 8.342 ms |

- The two containers gave the same counts. Every difference is within half a frame of the new rate, the largest 19.333 ms against 20 ms, and 1463 frames converted to 3657 at 60000/1001 land exactly on it (3657 × 1001 / 60000 against 1463 × 1001 / 24000 is 1001/120000 s): hence a tolerance of half a frame of the segments, the bound included, in exact arithmetic.
- The Matroska files of 60000/1001 declare `19001/317`, the MP4 ones `60000/1001`. Read at `19001/317`, the 3657 frames are 8.345 ms from the source, 3.2 µs over the bound (1463/456024000 s): the comparison reads a Matroska approximation as the usual rate it stands for. In the microseconds sptenc rounds durations to elsewhere, the case on the bound falls over it at either reading (8.342 ms against 8.3417 ms, the difference of the two rounded durations).

### What is not the original's video

- **Cover art.** A FLAC file in Matroska carrying a 16×16 PNG attached as `image/png`: ffprobe lists the PNG as a video stream (`codec_type=video`, `r_frame_rate=90000/1`, `attached_pic=1`), and decoding the first video stream (`-map 0:v:0`) gives 1 frame. Compared, that one frame would stand against the whole of the segments.
- **A variable frame rate.** 1 s of `testsrc2` at 24 fps and 1 s at 30 fps, FFV1 320×192, joined by the concat demuxer with `-c copy` into Matroska: ffprobe gives `r_frame_rate=24/1`, `avg_frame_rate=24/1`, 54 frames read and a duration of 2.000000 s, and sptenc measured its frames lasting from 33 ms to 42 ms. Segments holding those 54 frames at 24 fps last 2.25 s, and their count agrees with the original's; segments converted to 48 frames at 24 fps last the 2 s of the original, and their count differs.

### What a count costs

Clips of 240 frames of 1920×1080 `testsrc2` at 24 fps, 10-bit 4:2:0: FFV1; the same with noise added (`noise=alls=12:allf=t`), FFV1 again; that noisy clip encoded by `libx265` at the `ultrafast` preset and QP 28; and a single frame in FFV1. Each counted three times by the command `ffmpeg.CountFrames` runs (software decode, `-map 0:v:0`, the metadata filter printing every frame's timestamp, `-fps_mode passthrough`, null output), timed by the shell's realtime clock.

| Clip | Size | Three runs | Frames per second |
|---|---|---|---|
| FFV1 | 30.2 MB | 0.434, 0.430, 0.433 s | about 555 |
| FFV1 with noise | 553.5 MB | 2.250, 2.260, 2.298 s | about 106 |
| HEVC 10-bit (`libx265`) | 32.4 MB | 0.472, 0.469, 0.460 s | about 515 |
| One frame of FFV1 | 0.14 MB | 0.032, 0.031, 0.031 s | the cost of one start |

With a hardware decoder, each segment's count starts an ffprobe first (the decoder is chosen for the segment's codec, which the count is not given: `ffmpeg.CountFrames` probes it), where the original and the output are counted after a probe the comparison makes anyway. ffprobe as `ffmpeg.GetStreamsInfos` runs it (`-loglevel error -print_format json -show_format -show_streams`), on the one-frame FFV1 clip, five runs: 7.8, 7.1, 7.1, 7.1 and 7.0 ms. In software, the case of the segments when masters are written, no ffprobe is started.

Extrapolated, not measured on real content: a 2 h film at 24 fps is 172,800 frames, cut in about 2,250 segments at TransNetV2's default threshold of 0.3 (1,885 for the 101 min film of [Setup](#setup): its 1,884 cuts at 0.3, see [The whole film, detection only](#the-whole-film-detection-only), make one segment more than they are; 492 for the 26 min episode, see [TransNetV2 at 0.3 against 0.5, without a minimum](#transnetv2-at-03-against-05-without-a-minimum)). Counting the segments takes from 5 min (FFV1 of clean pictures) to 27 min (noisy ones), plus about 70 s of ffmpeg starts, and with a hardware decoder about 16 s of ffprobe starts; the original, decoded in software at the rate of the HEVC clip, about 5.6 min, less with a hardware decoder (not measured); the output after the remux about as long again. In all, roughly 18 to 40 min. At the default, `hevc_nvenc -C 6`, the search took 19m10s on the 26 min episode and 1h13m41s on the 101 min film (see [Search time](#search-time)), about 88 min scaled to 2 h: the counts add a fifth to nearly a half of it. With `libx265`, whose search took 3.2 times as long at the default (see [Encoders](#encoders)), they add about a tenth.

### The counts through a hardware decoder

Whether a count made with the run's hardware decoder gives the same number of frames as the software decode, the comparison the tests cannot make, none of them being given a hardware decoder. Run on 2026-12-15, by hand, on the Apple M4 Max of [VideoToolbox](#videotoolbox), read that day as macOS 27.2.1 (build 26B131), kernel `Darwin 27.2.0`, ffmpeg and ffprobe 9.1 (Homebrew), darwin/arm64, with sptenc built from `313794d`; VideoToolbox is the only hardware decoder this machine has.

The clip is 1,280×720 `yuv420p` h264 in Matroska, 24000/1001 fps, 1,440 frames, six scenes, with an AAC track, built from six 10 s `lavfi` sources joined by the `concat` filter. `sptenc split` cut it into six FFV1 segments of 240 frames, and those six were re-encoded to 10-bit HEVC and nothing else to make a second directory, which is what let the segments be counted in hardware at all. Each file's **hardware** figure is sptenc's own count command for that file, taken verbatim from its `--debug` line and run again, read both as the number of metadata records the filter printed, which is what `ffmpeg.CountFrames` parses, and as the `frame=` of the last progress record; the **software** figure is `ffmpeg -i <file> -map 0:v:0 -f null -`.

| File | Role | Codec | Hardware (VideoToolbox) | Software |
|---|---|---|---|---|
| the clip | the original file | h264 | 1440 | 1440 |
| the output of the HEVC directory | the output | HEVC | 1440 | 1440 |
| segment 1 of the HEVC directory | a segment | HEVC | 240 | 240 |
| segment 2 of the HEVC directory | a segment | HEVC | 240 | 240 |
| segment 3 of the HEVC directory | a segment | HEVC | 240 | 240 |

No pair disagrees. Both `encode` runs completed with status 0 and said the counts agreed, before the search and after the remux: 1,440 frames counted in the original, 1,440 in the six segments and 1,440 in the output, in each of the two directories.

Which counts run in hardware is decided by the codec, not by the directory: `ffmpeg.CountFrames` probes each file and keeps the run's decoder only for the codecs that decoder accepts, and none of the four sptenc offers accepts FFV1 (VideoToolbox takes AVC and HEVC, NVDEC VC1, AVC, HEVC, VP8, VP9 and AV1, VA-API and D3D12VA VC1, AVC, HEVC, VP9 and AV1). In the run on the `split`-made directory, `-hwaccel videotoolbox` is therefore on the original's count command and on the output's and on none of the six segments'; in the run on the HEVC directory it is on all eight. So a directory `split` writes has its segments counted in software whatever the run's decoder, and a directory of AVC or HEVC segments has them counted in hardware.

What it does not settle: one machine, one hardware decoder of the four, one clip, one run of each count, 8-bit h264 and 10-bit HEVC at 1,280×720 only. No test covers any of it — a run by hand is not a test, and nothing was added to the suite — and the HEVC segments were made for this comparison, not by any command of sptenc. A hardware decoder that returned the wrong count on another codec, another picture size or a damaged file would not be caught by these runs; that a hardware decoder can differ from the software decode on the pictures themselves, which is why sptenc leaves four codecs to the CPU, is measured in [Hardware decoding against the software decode](#hardware-decoding-against-the-software-decode).

## Files of a concat differing in a property

What the `concat` command did with a directory whose files do not all declare the same video properties, before it compared them (see [Output](MANUAL.md#output)). Run on 2026-12-07.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), read on the day of these runs as macOS 27.2.1 (build 26B131), kernel `RELEASE_ARM64_T6041`, Homebrew ffmpeg and ffprobe 9.1 and go1.27.4, darwin/arm64; that it is that machine is read from those values, the logs recording its hostname and no model. sptenc built from commit `c558661`, whose tree held three untracked files and no modified tracked one: its version prints `v0.1.1-0.20261207131655-c55866152cab+dirty`, and a clone of the same commit built elsewhere prints the same string without that suffix.
- **Runs:** `sptenc concat --tmp-dir <temporary directory> <input directory> <output>`, one run per directory, no `--debug`, with `--original-file` added for one case. The control directory was merged a second time, to see whether two runs give the same bytes; nothing else was repeated.
- **Files:** three Matroska files per directory, half a second of `testsrc2` at 320×192 and 24000/1001 fps (12 frames, 13 for the one at 25 fps), encoded by libx265 into `yuv420p10le`, limited range (`tv`), `bt709` matrix, primaries and transfer: `ffmpeg -loglevel error -nostdin -y -f lavfi -i testsrc2=size=320x192:rate=24000/1001:duration=0.5 -vf hue=h=<H>,setparams=color_primaries=bt709:color_trc=bt709 -pix_fmt yuv420p10le -c:v libx265 -x265-params log-level=error -colorspace bt709 -color_range tv <file>`. The hue is 0, 120 and 240 degrees for the first, second and third file, so a third compared with the wrong file shows it: the control's second third against the **first** file is 10.482817 dB where against its own file it is identical. The odd file is the second of the three in twelve directories and the first in three; the primaries, the transfer and the interlaced field order are declared through the `setparams` filter, and every odd file was probed to declare what its case is named after.
- **The two pairings of every PSNR figure.** Each third of the output is compared with the file it was made from, paired by frame index (`setpts=N` on both branches), 12 frames per figure, 13 for the third made from the 25 fps file, and none where `psnr` refused the pair. Read as each file declares it, libavfilter brings one side into the other's label, so where the labels differ the figure is about that conversion; relabelled alike (`setparams=range=tv:colorspace=bt709:color_primaries=bt709:color_trc=bt709`), nothing is converted and the figure is about the stored pictures. `inf`, written "identical" below, means a mean squared error of 0.

What each run did. Every successful run printed the same five lines — live progress disabled because the output is not a terminal, the directory it is merging, `Counting the frames of each file...`, a count line (`3 video files with a total duration of 1.502s and a total size of 42.59 KiB` in the control) and `Concatenated 3 files into <output>` — and no run printed a line with one of sptenc's own `ERROR:` or `WARNING:` prefixes. The two refusals printed the first three of those lines, then `Temporary directory left for inspection: <path>` and a `FATAL ERROR:` line:

| Directory | Exit status | Printed beyond those lines | The output | The odd third against its own file |
|---|---|---|---|---|
| 3 × 320×192 `yuv420p10le` `tv` `bt709` (control) | 0 | — | declares 320×192 `yuv420p10le`, `tv`, the `bt709` matrix, primaries and transfer, progressive, 24000/1001, 36 packets, 36 frames decoded, no decoder line | the three thirds identical, both pairings |
| one 320×176 among 320×192, second | 0 | — | declares 320×192, 36 packets, 36 frames decoded, every one 320×192, no decoder line | no figure: `psnr` refuses two sizes (`Width and height of input videos must be same.`), in both pairings |
| one 320×176 among 320×192, **first** | 0 | — | declares **320×176**, the first file's, 36 packets, 36 frames decoded, every one 320×176 | no figure for the second and third thirds, the same refusal; the first identical |
| one `h264` among `hevc`, second | 0 | — | declares `hevc` Main 10, 36 packets but **24 frames decoded**, on 24 `Invalid NAL unit size` and 24 `Error splitting the input into NAL units` lines | no figure for the odd third: its 12 packets never decode, so the output's frames 12 to 23 are the third file's pictures, which the pass over those frames scored 11.923621 dB against `seg_02.mkv` over 12 frames, and the pass over frames 24 to 35 compared nothing; the first third identical |
| one `yuv420p` among `yuv420p10le`, second | 0 | — | declares `yuv420p10le` Main 10, 36 packets, 36 frames decoded, every one `yuv420p10le`, no decoder line | **9.800681 dB** on average, the same in both pairings; the two other thirds identical |
| one `yuv420p` among `yuv420p10le`, **first** | 0 | — | declares **`yuv420p`** Main, the first file's, 36 packets, 36 frames decoded, every one `yuv420p` | the second and third thirds at **11.666467** and **12.337531 dB**, the same in both pairings, the first identical: two thirds damaged instead of one |
| one `yuv444p10le` among `yuv420p10le`, second | 0 | — | declares `yuv420p10le`, 36 packets, 36 frames decoded, no decoder line | **10.400930 dB** on average (6.861404 on its worst frame), the same in both pairings |
| one `pc` among `tv`, second | 0 | — | declares `color_range=tv` for the whole file | 30.278828 dB read as declared, **identical** relabelled: the pictures are the source's, the label is lost |
| one `pc` among `tv`, **first** | 0 | — | declares **`color_range=pc`**, the first file's, for the whole file | the second and third thirds at 30.272792 and 30.888336 dB read as declared, both identical relabelled: two thirds carry a label meant to be read the other way |
| one `smpte170m` matrix among `bt709` | 0 | — | declares `color_space=bt709` for the whole file | 19.649276 dB read as declared, identical relabelled |
| one `smpte170m` primaries among `bt709` | 0 | — | declares `color_primaries=bt709` for the whole file | identical in both pairings: the pictures are untouched, only the declaration is gone |
| one `smpte170m` transfer among `bt709` | 0 | — | declares `color_transfer=bt709` for the whole file | identical in both pairings |
| one `tb` field order among progressive | 0 | — | declares `field_order=progressive` | identical in both pairings |
| one 25/1 among 24000/1001, no `--original-file` | 0 | `Video timestamps not snapped to a frame grid: seg_01.mkv is at 24000/1001 fps, seg_02.mkv at 25/1 fps` | declares `r_frame_rate=24000/1001` and a duration of 1.522 s for 37 packets and 37 frames decoded, 13 of them lasting 40 ms and 24 lasting 42 ms | identical in all three thirds, both pairings: every picture is kept, in a file declaring one rate over frames of two |
| one 25/1 among 24000/1001, with an `--original-file` at 24000/1001 | **1** | `FATAL ERROR: seg_02.mkv declares a frame rate of 25/1, not the original file's 24000/1001` | none written | — |
| one file holding FLAC audio alone, second | **1** | `FATAL ERROR: no video stream found in seg_02.mkv` | none written | — |

**Every output's parameter sets are its first file's.** The extradata of each of the fourteen outputs is byte-identical to its first file's (`ffprobe -show_data_hash sha256`), and where the odd file is not the first one, its own extradata is in no output: the codec case's 48 bytes, the 8-bit file's 2438 bytes against the others' 2429. Where the odd file is the first one, the output carries its extradata instead, those 2438 bytes among them. Each of the ten outputs whose stream was traced holds exactly one Video, one Sequence and one Picture Parameter Set (`trace_headers`), parsed at lines 65, 131 and 234 of every one of those traces, all before that output's first packet at line 2610: they come from the container's extradata and none travels in the stream, so every packet of the second and third file is decoded against the first file's. The four outputs of the three directories whose odd file is first and of the frame rate case were not traced. In the field order case the three inputs share one extradata hash, so the `tb` field order of the odd file is not in the HEVC parameter sets; where it is was not read.

**One frame looked at in four of the directories**, extracted from the middle of the output's second third and from the file that third was made from: the control's is the ordinary `testsrc2` frame, and its PNG is 120211 bytes, exactly its source frame's; the 320×176-among-320×192 one has a recognisable top and a corrupt bottom; the 8-bit and the 4:4:4 ones are noise with nothing of the source recognisable. Judgements by eye on one frame each, on one display; the PSNR figures above are the measurement.

**Both failing runs left an empty temporary directory behind and said it was left for inspection**, both errors coming after the line saying so, itself after `Counting the frames of each file...`: the two checks sit in the loop that counts each file's packets, before anything is written. The command now removes a temporary directory left empty and prints nothing about it (`cmd/sptenc/cmd_concat.go`).

### The video stream's index, measured through the command

Two Matroska files of the same pictures, one FFV1 video stream of 12 frames and one FLAC audio stream of 24 packets each: `A.mkv` holds its video at index 0, `B.mkv` at index 1. Their video packet sizes are the same twelve (`2195 1949 1929 …`), `B.mkv`'s audio sizes `386 352 331 … 207`. Run on the machine of this section, the logs of these runs recording its ffmpeg version, 9.1, and nothing else of it; each merge given the two files in that order:

| What ran | The output's tracks | Timestamps carried by two packets | Decoding it |
|---|---|---|---|
| the command built from the change with the index comparison removed (it maps `0:v:0` and snaps the timestamps) | one video track of 36 packets: `A.mkv`'s 12 video sizes then `B.mkv`'s 24 audio sizes | 11 of 25 distinct timestamps | 12 frames, `A.mkv`'s 12 in order and bit for bit (`framemd5`), on 36 error lines: 11 holding `Invalid data found`, 24 `slice count 0 is invalid`, one `Last message repeated 13 times` |
| the command at `c558661`, which maps no stream | the same video track of 36 packets, and a `flac` audio track of 36 packets beside it, whose packets were not listed | the same 11 | 12 frames, on 89 error lines: 23 holding `Invalid data found`, 24 `slice count 0 is invalid` |
| ffmpeg's concat demuxer alone on the same list, `ffmpeg -safe 0 -i list.ffconcat -map 0:v:0 -c copy`, without the snap | one video track of the same 36 packets | none: all 36 distinct | 12 frames, on the same 36 error lines (11 / 24) |

The merge with the comparison removed exited 0 and wrote 33149 bytes. The shared timestamps are the command's snap, not the demuxer's: snapped to the 24 fps grid, the 36 packets fall onto 25 positions, the 12 video packets each on one of their own and the 24 audio packets on the 13 others, 11 of which take two packets each. With the comparison, the command refuses that pair and writes nothing, in both orders of the two files.

### The direction of the frame rate comparison

`core.SameFrameRate` accepts when the two rates differ by at most 1e-4 of its **second** argument, so which rate is the reference decides for rates within about that of each other. Two Matroska files written at 19.999 and 20.001 fps (FFV1, `yuv420p`) declare `19999/1000` and `20001/1000` exactly, as `r_frame_rate` and as `avg_frame_rate`: they are 0.002 fps apart, which is 1.00005e-4 of the slower rate and 9.9995e-5 of the faster one, so they are one rate measured against the faster and two rates measured against the slower (`SameFrameRate(19999/1000, 20001/1000)` true, the reverse false). The same holds of `24/1` against `2400240012/100000000`. Those two files were written and probed, and `core.SameFrameRate` run on the rates they declare; they were not merged by the command.

What these runs do not settle:
- Synthetic clips only: half a second of `testsrc2` at 320×192, three files per directory, one directory per case and one run per directory (the control twice), on one machine with one ffmpeg build. The index pair is two more files, merged three ways as above.
- One encoder, libx265, everywhere but the codec case (libx264), the file holding audio alone (FLAC) and the two pairs above (FFV1). No hardware encoder, no AV1, no `.mp4` input, no directory of more than three files.
- Only what each file **declares** was varied. A file whose pictures do not match its own declarations, and a property changing inside one file, were not produced, and neither, in these runs, was a case of two files agreeing on every declared property and disagreeing on their parameter sets (see [Files of a concat differing in their codec headers](#files-of-a-concat-differing-in-their-codec-headers)).
- The odd file sits second in twelve directories and first in three; none puts it last, and no directory breaks two properties at once.
- Two runs of the control gave files of the same size, 37631 bytes, and two different SHA-256 sums, so no output here is compared by its bytes; the comparisons are of declarations, packets and pictures.
- The index pair was merged by a build of the change with its comparison removed and by the command at `c558661`, not by any committed build in between.

### Files of a concat declaring another chroma location

The `concat` command on the segments of [Pre-split segments declaring another chroma location](#pre-split-segments-declaring-another-chroma-location), before it compared the location, run on 2026-12-25 with sptenc built from `9ab8dc9`, with the master build and 9.0.2 alike: `sptenc --ffmpeg-path <ffmpeg> --ffprobe-path <ffprobe> concat --tmp-dir <tmp> <directory> <output>`, on the FFV1 directories, on the libx265 encodes of the three runs there (`seg_00000N_qp036.mkv`), and on the center directory with its odd file first. Every run: status 0, no `WARNING:` line, the output declaring the first file's location for its 72 frames (`left`, `center` with the center file first). Every third identical to its file relabelled alike (pairings as in that section, the master build reading). Read as declared:

| Directory | odd third (Cb, Cr) |
|---|---|
| FFV1, center among left | 35.20 (34.78, 32.41) |
| FFV1, top left among left | 38.20 (37.57, 35.55) |
| libx265, center among left | 35.21 (34.83, 32.40) |
| libx265, top left among left | 38.52 (37.87, 35.88) |
| FFV1, center first | second and third thirds 35.62 and 35.32 |

The thirds whose location the output declares are identical in both pairings. Luma identical everywhere.

Labels on pictures that are not subsampled, run with both builds: 4:4:4 frames labelled `left` and `center` read as identical RGB, and their 4:2:0 masters (`scale=out_chroma_loc=left`) are identical; RGB FFV1 files converted from the left and the center versions declare `left` and `center` with the master build, none with 9.0.2. Streams declaring no location: libx264, libx265 (given frames declaring none) and mpeg4 files of 4:2:0 were probed as `left` with both builds, FFV1 and libsvtav1 ones (given frames declaring none) as declaring none.

Locations along one axis, run with both builds on a 4:4:4 `testsrc2` clip of 320×192 (FFV1 `yuv444p`): `-vf format=yuv444p,scale=out_chroma_loc=<location>,format=<pixel format> -c:v ffv1` at each of the six locations, the decoded frames compared by MD5 (`-map 0:V:0 -f md5`). The same MD5s with both builds:

| Pixel format | the same pictures |
|---|---|
| `yuv420p10le` | none: six different pictures |
| `yuv422p10le` | left, top left, bottom left; center, top, bottom |
| `yuv440p` | left, center; top left, top; bottom left, bottom |

4:2:2 is subsampled horizontally alone and 4:4:0 vertically alone, so a location tells only its place along that axis. The files at bottom left and bottom read back from Matroska as `unspecified`, Matroska's chroma siting having no bottom place; the four others as written.

### Files declaring another crop or rotation

Two files of 12 frames at 640x360 and 24 fps, 4:2:0, H.264 or FFV1 in Matroska: one of them, or both, given a crop by `mkvpropedit` or a rotation by a stream copy of ffmpeg (`-display_rotation`). Run on 2026-12-29 on the first machine of [Setup](#setup), with N-130592 and sptenc at `158383c`, before it compared either.

| The two files | `encode`, a directory of them | `concat` |
|---|---|---|
| no crop, then a crop to 624x328; the reverse; two crops to 624x328; two crops to other sizes | `libx265`, and `hevc_nvenc` on FFV1: status 0, a final VMAF of 0.98 (harmonic mean of the original score, half of the frames at 0). `hevc_nvenc` on H.264: fails at the first VMAF | status 0, the first file's crop declared for all |
| no rotation, then 180 or 90 degrees | `libx265` on both, `hevc_nvenc` on FFV1: status 0, a final VMAF of 0.98. `hevc_nvenc` on H.264: status 0, 93.54, the second file's pictures shown as if it declared none | status 0, no rotation declared |
| the same crop on both | `libx265`, and `hevc_nvenc` on FFV1: status 0, 92.89 to 93.30. `hevc_nvenc` on H.264: fails at the first VMAF, a defect of its own | status 0, that crop declared |

The rotation by 90 degrees was run on H.264 alone.

A crop or a rotation declared by the original file alone, or by the segments alone, changes nothing of an output but what the segments give: with `libx265` and `hevc_nvenc`, an uncropped directory whose original declares a crop to 624x328 came out at 640x360, and a cropped one whose original declares none at 624x328. The same for a rotation by 90 degrees. The segments ffmpeg's segment muxer and mkvmerge's `--split` cut from such an original, in Matroska, declare what it declares.

### Files of a concat differing in their codec headers

Files declaring the same video but holding other codec headers, what a container holds of the encoder's settings apart from the packets (libavformat's extradata), through the `concat` command before it compared them. Run on 2026-12-26 on the AMD Ryzen 9 9950X3D under WSL2, with ffmpeg's master build of 2026-12 (`N-130592-g2f9b44c128-20261223`), everything in software.

- **Files:** two of 36 frames, 320×192 at 24 fps, 8-bit 4:2:0 but for ProRes and DNxHR, one keyframe every 24 frames, `testsrc2` then `mandelbrot`, encoded with the same command but for the options of the case; Matroska, and MP4 where it takes the codec. Merged in both orders, `sptenc concat --tmp-dir <tmp> <directory> <output>`: 180 merges.
- **Compared:** the MD5 of each frame of the output (`-f framemd5`) against those of the two files decoded alone, not their timestamps. Right: the same 72 frames. Every merge ended with status 0, sptenc saying nothing.

The 136 merges of files whose headers differ, 86 right and 50 wrong (the same outcome in Matroska and in MP4, and in all 180 with ffmpeg 9.0.2):

| Codec | Wrong: what differs (frames right of 72, first order / second order) | Right: what differs |
|---|---|---|
| FFV1 (Matroska) | 4 or 16 slices (36 / 36); coder (36 / 36, two pairs); slice checksums or not (36 / 36); version 1 or 3 (36 / 36) | `-g` 1 or 24 |
| HEVC, libx265 | preset ultrafast or slow (36 / 36); coding tree of 64 or 32 (36 / 36); SAO (36 / 36); weighted prediction (37 / 37); wavefronts (36 / 36); no B-frames then 4 (45) | CRF, QP, libx265's options written or not, preset medium or slow, level, 4 B-frames then none; coding tree of 64 or 32 with `repeat-headers=1` |
| MPEG-4 Part 2 | `-mpeg_quant` (36 / 36); quarter-pel (40 / 40); ffmpeg's encoder or libxvid (36 / 36); no B-frames then 2 (37) | aspect ratio, 2 B-frames then none |
| HuffYUV, FFVHuff (Matroska) | predictor (36 / 36); `-context` (36 / 36) | |
| H.264, libx264 | | CRF, QP, references, CAVLC or CABAC, profile, B-frames, preset, level |
| AV1, MPEG-2, VVC | | libsvtav1 with libaom or librav1e; matrix, `-maxrate`; QP |

A wrong merge decoded to 36 to 42 frames on 36 to 75 error lines, or to its 72 frames with the second file's wrong, on 0 to 3 error lines: none for `-mpeg_quant`, quarter-pel, libxvid, the predictor and the B-frames, nor in one order for the slices, a coder pair, the coding tree and FFVHuff. The 44 merges of files holding the same headers were right: the same settings encoded twice, and other settings the headers do not hold (FFV1 `-context`, `-q:v` of MPEG-4, CRF of AV1 and VP9, a DNxHR profile, predictors of UtVideo and MagicYUV).

**Why.** The output holds the first file's headers. ffmpeg's demuxer inserts `h264_mp4toannexb` for each H.264 file (`Auto-inserting h264_mp4toannexb bitstream filter`, twice in the verbose log; no such line for HEVC), which writes each file's parameter sets before its IDR pictures, those of these files (see "What the demuxer writes before an IDR picture" below for others). Of the two MPEG-4 Part 2 files of [Files of a concat holding packets before their start](#files-of-a-concat-holding-packets-before-their-start) at 60000/1001 and 19001/317, the headers hold a `vop_time_increment_resolution` of 60000 and of 19001: the time of each picture is written on 16 bits in the first file and 15 in the second, whose picture headers are then read one bit off (`marker does not match f_code`, `ac-tex damaged`): two such files of 0.5 s of `testsrc2` at 320×192, 44 frames decoded of 60, 30 of them right. In the other order the 60 frames were right, without an error line.

**Other cases**, each one directory:

| Files | The merge |
|---|---|
| H.264, the second starting on a keyframe that is not an IDR picture (a cut of an open GOP with B-frames; of an intra refresh), other parameter sets | wrong, 36 right frames, 31 and 24 error lines |
| H.264, a cut of an open GOP without B-frames, whose keyframes are IDR pictures, other parameter sets | right |
| HEVC, coding tree of 64, then of 32 with its parameter sets in its packets | right; wrong in the other order, wrong with a third file like the first (72 of 108 frames right), and, played twice (`-stream_loop 1`), 108 of 144 |
| HEVC, both with their parameter sets in their packets; H.264, AV1, MPEG-2 of other settings | right, and right played twice |
| AV1, MPEG-2, VP9, H.264 and MPEG-4 files remuxed by mkvmerge | as before the remux |
| ProRes, profiles HQ and LT, `prores_ks` and `prores_aw` (headers of 4 bytes, which differ) | right |
| the same settings through ffmpeg 9.0.2 and its master build | right: FFV1 and libx264 hold the same headers, libx265 the same parameter sets, MPEG-4 Part 2 another version of libavcodec |
| FFV1 encoded on 1 and on 16 threads; the segments of sptenc's `split` | the same headers |

**After**, the same directories: the 50 wrong merges refused, and the wrong ones of the last table. Of the 86 right merges of files whose headers differ, 68 done and 18 refused: FFV1 of another `-g` (2), HEVC with B-frames then without (2) and of another level (4), MPEG-4 Part 2 of another aspect ratio (4) and with B-frames then without (2), VVC (4). The 44 others done. Two of the 68 have the right pictures and some of them off their time, H.264 without B-frames then with, in Matroska (`-bf` 0 then 3, preset ultrafast then slow), and are on it since ([Files of a concat declaring other reordered pictures](#files-of-a-concat-declaring-other-reordered-pictures)). The outcome of the 178 other merges is unchanged. Refused though right too: of the last table, the HEVC pair whose first file has a coding tree of 64, and MPEG-4 Part 2 of the two builds; and the MPEG-4 Part 2 files at 19001/317 then 60000/1001. Reading the headers of a file takes one ffprobe start, 6 to 10 ms on a file of 48 frames (60 runs), 12 to 17 ms a file in whole runs of `concat` on the same machine busier; where parameter sets differ, listing the packets and reading the keyframes take one more start each, 7 to 11 and 7 to 13 ms (60 runs each). Every packet of an H.264 file goes through the demuxer's filter since, in one more run of ffmpeg: on the M4 Max, macOS, ffmpeg 9.1, 60 s of 1080p at 4.5 GB (`libx264` at `-qp 12`, noise added), the three runs took 1.32 s (1.79 s the first time), against 0.77 to 0.78 s for the two before (8 times each, the file in the page cache, the machine not idle).

**After a seek.** Directories of two files of 48 frames, 320×192 at 24 fps, a keyframe every 12 frames, `testsrc2` then `mandelbrot`, the merge decoded whole and from every half second (`-ss` before `-i`, each on a keyframe but for libx264's default GOPs), against the files decoded alone; ffmpeg's master build, the first version of the rule reading the first keyframe of each file alone:

| Files | The merge |
|---|---|
| H.264, open GOPs (`open-gop=1`), CRF 18 then 28, parameter sets out of band; Matroska, MP4, and remuxed by mkvmerge | **right whole, wrong after a seek**: from 3.0 s 0 right frames of 24, 73 error lines, from 3.5 s 0 of 12, 51 error lines, in the three alike. Refused since every keyframe is read |
| the same with `repeat-headers=1`; with Blu-ray settings besides (`bluray-compat=1:slices=4:nal-hrd=vbr:aud=1`) | right everywhere |
| H.264, libx264's default GOPs, CRF 18 then 28; keyframes every 12 frames in Matroska and in MP4 | right everywhere |
| HEVC, coding tree of 64 then 32, wavefronts or not, no B-frames then 4 (the pictures), a `-maxrate` or not, each file remuxed by mkvmerge; `repeat-headers=1` | right everywhere |
| HEVC, sets repeated, NAL unit lengths on 4 then 2 bytes | 48 frames decoded of 96. Refused since. H.264 so, in both orders: right everywhere |
| MPEG-2 of two matrices, sequence headers taken out of the packets (`mkvmerge --engage use_codec_state_only`) | wrong, 48 right frames of 96, accepted |
| HEVC, a `concat` of coding trees of 64 and 32 with their sets repeated, then a file of 64 without | wrong, 96 right frames of 144, accepted |

**What a keyframe carries.** Run on 2026-12-28 on an M4 Max, macOS, with ffmpeg 9.1 and mkvmerge v104.0, everything decoded in software. Two files of 320×192 at 24 fps, a keyframe every 12 frames, `testsrc2` then `mandelbrot`, of 48 frames each but for the H.264 one cut to 36: `libx265` with a coding tree of 64 then of 32, `repeat-headers=1`, and `libx264`. The keyframes of the second file were rewritten, in place in an MP4 file for HEVC, in the raw stream before it was muxed for H.264 (its slices given the PPS 1, a copy of the PPS 0 carried by the first keyframe alone, which the cut left out). Its container holds every set, and each file decodes alone without an error line. Merged by `concat` when it asked each keyframe for the sets of its container, byte for byte, in any order and at any place, and took any H.264 IDR picture; every merge ended with status 0:

| Each keyframe of the second file | The merge | Now |
|---|---|---|
| HEVC, the PPS before the SPS, before the VPS | 84 frames decoded of 96, all right, the 12 others lost, 12 error lines (`PPS id out of range`) | refused |
| HEVC, the sets after the slices | 85 frames of 96, 84 right, 22 error lines | refused |
| the same, the second file remuxed by mkvmerge, which puts the sets before the slices | right | merged |
| H.264, an IDR picture carrying its SPS and its PPS 0, its slices using the PPS 1 its container holds | 48 frames of 84, 48 right, 129 error lines (`non-existing PPS 1 referenced`) | refused |
| HEVC, the SPS and the PPS before the VPS | right | refused |
| HEVC, no VPS (`filter_units`); the VPS after the slices | right, whole and from each keyframe of the second file, with ffmpeg's master build N-131011-gd65878e7c9 too | refused |

mkvmerge leaves the keyframes of the first row as they are, and the file merges as wrong as before. It leaves so HEVC keyframes lacking their VPS, their SPS or their PPS (`filter_units`), refused before the remux and after it.

**What the demuxer writes before an IDR picture.** Same day and machine, ffmpeg 9.1. Two `libx264` files of 24 frames of 320×192 at 24 fps in MP4, without B-frames, `testsrc2` with 3 references and CAVLC, then `mandelbrot` with 1 reference and CABAC, merged by `concat` when it took any IDR picture carrying no set. The packets of the second file were rewritten in place where the row does not name an encoder's option, and its container holds its sets. It decodes right alone, from its start and from each keyframe named, and every merge is right from its start, with status 0:

| The second file | Where the demuxer wrote its sets | The merge decoded from a keyframe of the second file (`-ss`) | Now |
|---|---|---|---|
| every picture an IDR one, the first alone carrying the sets | nowhere | 0 right frames of 23, 22, 12 and 1 from frames 1, 2, 12 and 23 | refused |
| a first GOP of one picture, then GOPs of 12, the first keyframe alone carrying the sets | not before the second keyframe | 7 of 23 from frame 1, the 12 of its GOP and the last 4 lost, right from frame 13 | refused |
| `-g 1` with `nal-hrd=vbr`, as `libx264` writes it, the sets in no packet | before the first picture alone | 0 of 23, 22, 12 and 1 from frames 1, 2, 12 and 23 | refused |
| `nal-hrd=vbr`, a first GOP of one picture, then GOPs of 12, as `libx264` writes it | not before the second keyframe | 11 of 23 from frame 1, the 12 of its GOP lost, right from frame 13 | refused |
| GOPs of 12, the sets at the end of the P picture before the second keyframe, in no keyframe | not before the second keyframe | 0 of 12 from frame 12 | refused |
| GOPs of 12, a P picture carrying a PPS of another id alone, the sets in no keyframe | before each keyframe, that PPS in the place of the file's from the second one on | 0 of 12 from frame 12 | refused |
| GOPs of 12, the first keyframe alone carrying the sets; `nal-hrd=vbr`; the sets before a P picture, in no keyframe | before each keyframe carrying none | right | merged |
| every picture an IDR one, the sets in no packet | before each picture | right | merged |

ffmpeg's master build (N-131011-gd65878e7c9) writes the same sets at the same places. Its seeks to a frame land on an earlier packet in some of these files: from frame 1, the four files starting on two IDR pictures in a row gave the right pictures, the first picture carrying the sets being decoded too, and the second row gave 7 of 11 from frame 13; the other wrong ones were as wrong. An IDR picture carrying its SPS alone, or its PPS alone, is given the other by the filter: GOPs of 12 so made merge right, whole and from each keyframe, with both, and are merged, where `concat` refused them when it judged the packet as the file holds it. Of a picture of three slices carrying its SPS alone, 9.1 writes the PPS before each slice, which is refused though the merge is right, and the master build before the first alone, which is merged.

`concat` judges the keyframes as the same filter gives them, run on the file by itself (`-c:v copy -copyinkf -bsf:v h264_mp4toannexb`). Its packets are the demuxer's: the same size and MD5 for the 19,245 packets of 636 files, with each of the two builds, the files of this table and of the tests among them, a cut holding an MP4 edit list, one starting between two keyframes, and 150 with sets and buffering periods placed or taken out at random.

Two outputs as `encode` makes them with `hevc_videotoolbox`, 1280×720, three scenes each, encoded from generated pictures, one at a time, with sptenc's arguments at `-q:v` 60, 40, 75 and 35, 70, 55, and merged by `concat`: 408 and 192 frames, each scene with a PPS of its own, the container of each output holding its first scene's. Refused with the sets compared byte for byte, as not carrying their own, which they do. Merged with their kinds and ids compared: the 600 frames of the files, in their order, in both orders of the files, whole and from each of the 7 keyframes, without an error line.

One segment of 240 frames encoded by `hevc_videotoolbox` at `-q:v` 40 and 60, on 2026-12-28 on the M4 Max (see [Setup](#setup)): the quality is in the parameter sets (`init_qp_minus26` 8 and −3). With those in the container alone, `concat` refused the two files; merged by ffmpeg's concat demuxer, they decode without an error line, the second half at 13.9 dB of PSNR from its own pictures. With a copy of the sets before each keyframe (`dump_extra`, as sptenc encodes), or once each file is remuxed by mkvmerge, `concat` gives the 480 right pictures.

**Refused though right**, seen on the merge ffmpeg's concat demuxer makes of them: libx265 at 60000/1001 and 19001/317 fps in one time base (both orders, 60 frames of 60), libx265 at CRF 20 without then with `-maxrate 2M`, `hevc_nvenc` at QP 20 then at 40 Mb/s, MPEG-4 Part 2 encoded on 1 then 4 threads and the reverse (96 of 96). `hevc_nvenc` at QP 20 then 30 holds the same parameter sets and is merged.

Limits: synthetic clips, linux/amd64 but for what a keyframe carries, software encoders but for those of `hevc_nvenc` and `hevc_videotoolbox`; the merges decoded by ffmpeg in software, not by a hardware decoder nor by another player; a header changing inside a file but for those above, and `.mov` files (which `concat` does not take) were not run.

### Files of a concat declaring other reordered pictures

Files whose decoder holds back another number of pictures to put them in order (ffprobe's `has_b_frames`), through the `concat` command as it was before it wrote the decoding times itself, but for "The merges of today". Run on 2026-12-26 on the AMD Ryzen 9 9950X3D under WSL2, with ffmpeg's master build of 2026-12 (`N-130592-g2f9b44c128-20261223`), an RTX 5090 for the NVENC encoders.

- **Files:** 320×192 at 24000/1001, 48 frames unless a row says otherwise, a keyframe every 24 frames, `testsrc2` then `mandelbrot` unless a row says otherwise. Declaring 0: no B-frames (`-bf 0`, `bframes=0`, libx264's `ultrafast`). 1: B-frames not used as references (`b-pyramid=none`). 2: B-frames used as references, the default of libx264, libx265 and NVENC here. HEVC files repeat their parameter sets, or were remuxed by mkvmerge.
- **Compared:** the timestamp of each picture of the merge with its place at 24000/1001, to 1.5 ms, and the MD5 of each frame with those of the files decoded alone. Every merge of the table below ended with status 0, sptenc saying nothing, and held the right pictures in their order, but for the leading pictures of the open GOPs, below.

| Files, in Matroska | Pictures off their time |
|---|---|
| H.264, 0 then 2 (`mandelbrot`, `testsrc2`, a grey picture); 0, 0, 2; 0, 2, 0; 0 of one frame then 2; `h264_nvenc` | 3 |
| H.264, 0 then 2 of 5 frames, of 3 frames | 3, 1 |
| HEVC, 0 then 2 (`testsrc2`; a grey picture; `mandelbrot` with `b-adapt=0`); each remuxed by mkvmerge (`testsrc2`, grey) | 3, 4, 4; 3, 4 |
| HEVC, 0 then 2 (`mandelbrot`, whose second packet is its second picture) | 0 |
| H.264, 0 then 2 of 1 frame, of 2 frames, of noise, coded without a B-frame | 0 |
| H.264 and HEVC, 0 then 1, 1 then 2; H.264, 2 then 0, 2 then 1, 2, 0, 2 and 1, 2, 1 | 0 |
| H.264, a second file starting on the leading pictures of an open GOP: 0 then 1, 0 then 2, 1 then 2 | 3, 3, 1 |
| the same, 1 then 1, 2 then 2 | 0 |
| H.264, HEVC and `h264_nvenc`, 0 then 2, every file stream-copied into MP4 | 0 |

ffmpeg 9.0.2 gave the same outcome on the 25 directories run with it, H.264, HEVC and MPEG-2 (which declares 1 with B-frames and without). The leading pictures of the open GOPs decode after another file against its pictures, whatever is declared: 47 or 48 frames the same of the 69 the two files decode to alone.

**What a wrong merge plays as.** H.264 0 then 2 and HEVC 0 then 2: four pictures at 2.169 s, and decoded at a constant frame rate (`-fps_mode cfr`) 98 frames for 96, one picture dropped and three repeated; 2 then 0, the 96 frames. The muxer says `Non-monotonic DTS; previous: 2169, current: 2127; changing to 2169`, which the command does not show.

**What one encoder declares.** 19 settings (libx264: the default, `-bf 0`, `ultrafast`, `veryslow`, `stillimage`, `b-pyramid=none`; libx265: the default, `bframes=0`; `h264_nvenc`: 6; `hevc_nvenc`: 4; libopenh264), each on ten files of 1, 2, 3, 13, 24, 48 and 60 frames, stills and noise among them, in Matroska and in MP4: one value per setting, whatever the file holds.

**The merges of today.** The snap of `concat` writes the decoding times 64 frames earlier (see [Files of a concat holding packets before their start](#files-of-a-concat-holding-packets-before-their-start)), so the muxer moves no picture, and no file is refused for what it declares. On 2026-12-27, files of 48 frames then of 2, 5 and 48 (`testsrc2`, `mandelbrot`, grey), first files of one frame, three files in a row, at 24000/1001 in Matroska and MP4 and at 60000/1001 in Matroska (`libkvazaar` and VVC in Matroska alone), every pair of one encoder:

| Files | Declaring |
|---|---|
| H.264, `libx264`: no B-frames, 1, 3 (`b-pyramid` none and normal), 8 and 16 (normal and strict, `b-adapt=0`), open GOPs of 3, 8 and 16; `h264_nvenc`: none, 3 (`b_ref_mode` middle), 4 (each) | 0, 1, 2 |
| HEVC, `libx265`: no B-frames, 4, 8, 16, open GOPs of 4, 8 and 16 | 0, 2 |
| HEVC, `hevc_nvenc`: none, 3 (middle), 5 (each); `libkvazaar` with GOPs of 4, 8, 16 and none; both and `libx265` mixed | 0, 1, 2, 15 |
| MPEG-2, `-bf` 0, 1, 2, 4 and 16; MPEG-4 Part 2, 0, 1, 2 and 4; VVC, `libvvenc` | 1; 0, 1; 1 |

8,373 merges with ffmpeg's master build and 5,414 with 9.0.2 (24000/1001 alone): every picture on its time in each, and the pictures of the files in their order but in 297 and 198 of them, which hold a file cut from an open GOP. MPEG-4 Part 2 files with B-frames and without are refused for their codec headers, whichever comes first; merged by a build without that refusal, each picture is on its time. `libxvid` files with B-frames are refused, their second picture coming 120 ms after the first at 25 fps. The VVC files, whose keyframes come 23 pictures after the first one shown, had their first frame at 292 ms with the decoding times put back 16 frames; a plain `ffmpeg -c copy` of such a file into Matroska gives 47 of its 48 frames.

**The copies into MP4.** Files of 1 to 60 frames in Matroska, each stream-copied into MP4, declared another frame rate than theirs at up to 14 frames at 24000/1001 (24/1, 145/6), 8 at 24, 14 at 30000/1001, 18 at 30 and 16 at 60000/1001 fps, at no length at 25 and 50 (60 files per rate): `concat` refuses those for their frame rate. Longer ones merged right at 24000/1001, 24, 25 and 50 fps.

**`encode`** on pre-split directories of the H.264 and HEVC files declaring 0 then 2, in Matroska, with `libx265` and `hevc_nvenc`: status 0, the 96 frames of each output on their time, the QPs and the scores of the final VMAF those of the same packets in MP4, the pictures the segments' in their order (34.27 dB of PSNR for the worst frame). Counting the merge of the segments printed 4 `non monotonically increasing dts` lines, none in MP4.

Limits: synthetic clips of one size, one machine; `hevc_nvenc` on a RTX 5090, driver 621.47.

## Minimum picture sizes

Below a minimum size, libvmaf can not measure a picture, and it does not always say so. Tested with libvmaf 3.2.1 (commit f85a8536) on the first machine of [Setup](#setup), the libvmaf Setup gives for it (which ffmpeg build ran these probes is not recorded), the way sptenc's probe does: two frames of `testsrc2` at that size, in 10 bits, scored against themselves; a size passes when ffmpeg exits successfully with a report holding every metric the pass asks for. The sizes on each side of the limits found, with the cause of each failure (below):

| Pass | Passes | Fails |
|---|---|---|
| `vmaf_v1.0.16_3d0h` and `vmaf_v1.0.16_1d5h_2160`, the models sptenc selects | 216×160, 1864×160 | 216×159 (crash: SpEED), 215×160 (no report, ffmpeg exits successfully: libvmaf's refusal), 1872×160 and 1920×160 (crash once the report is written: CAMBI's window) |
| `vmaf_v1.0.16_5d0h`, phone | 472×266, 480×270 | 472×265, 470×264 (crash: SpEED) |
| `vmaf_v1.0.16_3d0h_2160`, 4K at 3 times the height | 566×318, 568×320 | 564×317 (crash: SpEED) |
| The banding measure, whatever the model | 216×160, 160×216 | 215×160, 215×215 (a report without frames, ffmpeg exits successfully: libvmaf's refusal) |

The banding measure needs 216 pixels on one side at least, as libvmaf's CAMBI requires (`libvmaf/src/feature/cambi.c`). The v1 models feed on CAMBI, hence their 216 pixels too: a v0 model, without CAMBI, scores 215×160.

### The three causes

Read in libvmaf's source at tag v3.2.1 (`libvmaf/src/feature/cambi.c` and `speed.c`); the same code is on its master branch at commit 69c81c9f (2026-11-30).

- **libvmaf's refusals.** CAMBI's initialisation refuses pictures under 216 pixels on both sides (`cambi.c`, lines 503-508) and a window of 67 pixels or more (lines 580-585: the window squared must stay under 4,226, the size of a lookup table), which takes a width plus a height of 6,093 or more below 2,073,600 samples. It returns an error, the same on every platform: ffmpeg exits successfully, with no report or one without the metric, which the probe turns into an error. sptenc leaves these to libvmaf.
- **CAMBI's window.** CAMBI works at 5 scales, each halving the picture (rounding up), with a window growing with the picture's width plus height. With the options of every pass of sptenc (a window of 65, the speed-up of `cambi_high_res_speedup=1080`, no working size set), for a picture of W×H luma samples:
  - S = 1 if W·H ≥ 2,073,600, else 0 (lines 516-535);
  - window = ⌊⌊65·(W+H)/375⌋/16⌋, halved when S = 1 (⌊(window+1)/2⌋), then made odd (lines 411-423);
  - half window = ⌊window/2⌋ (line 1114);
  - the picture at the last scale: ⌈W/2^(4+S)⌉ × ⌈H/2^(4+S)⌉ (lines 1279-1289);
  - the window does not fit when the half window is larger than either side of that picture: 1864×160 and 1870×160 fit (half window 10, last height 10), 1871×160 and 1920×160 do not (11 against 10), nor 160×1900 (11 against a last width of 10), nor 7680×270 (S = 1, 21 against 9); 1920×1080, 3840×2160 and 7680×4320 fit.

  The loops of `calculate_c_values` (lines 1128-1177) are bounded by the half window, not by the picture. When the half window is larger than the height, they process rows before row 0, reading and writing before the buffers of the picture, and count rows that are not in the picture into the histograms of the rows that are. When it is larger than the width, no access leaves the buffers (the columns are clamped, and the stride holds 32 samples at least), but columns that are not in the picture are counted: upstream measured another score at 64×1920 (15.950973, and 15.941469 with the loops bounded). That this leaves the score of a surviving run wrong, in either direction, is read in the source, not measured here. Reported upstream as issue 1628, fixed by pull request 1629, both open, the pull request not merged (2026-12-06). The recorded limit, 1864×160 passing and 1872×160 failing, is where the rule puts it.
- **SpEED's ignored error.** SpEED, the chroma feature of the v1 models, works on the chroma planes (in 4:2:0 the luma sides halved, rounded down: `init_chroma`, `speed.c`, lines 1300-1303) scaled by the model's prescale (1 for the 1080p and 4K models, 0.6 for the phone ones, 0.5 for the 4K at 3 times the height ones) and rounded to the nearest integer, halves up, then divided by 16 and cut to blocks of 5 (`speed.c`, lines 1028-1057: `(int)(original * speed_prescale + 0.5)`, then shifted right by 4): a chroma side c leaves no block when ⌊c·prescale + 0.5⌋ is under 80. libvmaf prints `SpEED: image too small, operating width or height is 0` and returns an error, which `speed_init` ignores (line 1063), as `init_chroma` ignores `speed_init`'s (line 1325): its sizes wrap and it reads out of the picture. Reported upstream as pull request 1620, open, not merged (2026-12-06). This accounts for every other crash of the table, by their chroma heights: 216×159 (a chroma height of 79, ⌊79 + 0.5⌋ = 79), 472×265 and 470×264 (132, ⌊132·0.6 + 0.5⌋ = ⌊79.7⌋ = 79) and 564×317 (158, ⌊158·0.5 + 0.5⌋ = ⌊79.5⌋ = 79); and the sizes next to them pass: 216×160 (80), 472×266 (133, ⌊79.8 + 0.5⌋ = 80) and 566×318 (159, ⌊79.5 + 0.5⌋ = 80). The v0 models and the banding measure do not use SpEED.

Neither out-of-bounds case is a refusal: what libvmaf does there depends on its build, which is why sptenc refuses both itself (see [the manual](MANUAL.md#models)). CAMBI's window is computed from the picture size, before ffmpeg is started, for every pass computing CAMBI (a model feeding on it, its fidelity score included, or the banding measure), in the probe and in every VMAF pass. SpEED's case is recognised by libvmaf's line in the error output of the probe, whatever ffmpeg's exit status and report.

### The same sizes on an Apple M4 Max

ffmpeg 9.1 with Homebrew's libvmaf 3.2.1 (the same source, commit f85a8536, which reports itself as 3.2.0), where CAMBI runs its C code (libvmaf v3.2.1 has no arm64 code for it). Each size was probed 30 times through sptenc's probe (`ffmpeg.VMAFProbe`, before the refusals above), 4 probes at a time, on a machine shared with other work (load average 7.7 to 17.6). Failures with a crash were all SIGBUS but at 7680×270 (SIGSEGV).

| Pass | Size | Outcome of 30 probes |
|---|---|---|
| `vmaf_v1.0.16_3d0h`, model score | 320×180, 216×160, 1864×160, 3840×540 | 30 complete reports each |
| | 1872×160, 1920×160 (window) | 30 complete reports each |
| | 2056×160, 2400×160, 3000×160, 3840×180 (window) | 1, 4, 2 and 1 crashes, complete reports otherwise |
| | 5000×200, 7680×270 (window) | 15 and 30 crashes |
| | 160×1900 (window, the width direction) | 30 complete reports |
| | 216×159, 1000×158, 1000×144 (SpEED) | 30 crashes each, SpEED's line in every one |
| | 1920×158, 1920×144 (window and SpEED) | 30 crashes each, SpEED's line in every one but one at 1920×144 |
| | 16×16, 215×160 (under 216) | 30 errors each, no report |
| | 6000×160 (a window of 67) | 30 errors: `cambi: window_size 67 too large for reciprocal LUT`, then 69 |
| `vmaf_v1.0.16_3d0h`, fidelity | 216×160 | 30 complete reports |
| | 1920×160 (window) | 1 crash, 29 complete reports |
| | 215×160 (under 216) | 30 errors |
| `vmaf_v1.0.16_3d0h`, fidelity and banding | 1920×160, 3840×180 (window) | 4 and 22 crashes |
| `vmaf_v1.0.16_1d5h_2160`, model score | 216×160, 1864×160 | 30 complete reports each |
| | 1872×160 (window) | 2 crashes, 28 complete reports |
| | 1920×160 (window) | 30 complete reports |
| | 216×159 (SpEED) | 30 crashes, SpEED's line in every one |
| `vmaf_v1.0.16_5d0h`, model score | 640×360, 472×266, 480×270 | 30 complete reports each |
| | 320×180, 472×265, 470×264 (SpEED) | 30 crashes each, SpEED's line in every one |
| `vmaf_v1.0.16_3d0h_2160`, model score | 640×360, 566×318, 568×320 | 30 complete reports each |
| | 512×288, 564×317 (SpEED) | 30 crashes each, SpEED's line in every one |
| The banding measure | 160×216, 216×160 | 30 complete reports each |
| | 1920×160, 160×1900, 216×3000 (window) | 30 complete reports each |
| | 2400×160, 3840×180 (window) | 1 crash each |
| | 7680×270 (window) | 30 crashes |
| | 160×215, 215×160, 215×215 (under 216), 6000×160, 160×6000 (a window of 67 or more) | 30 errors each, a report without frames |
| `vmaf_v0.6.1`, model score | 215×160, 1920×160 | 30 complete reports each |
| `vmaf_v0.6.1`, model score and banding | 216×160 | 30 complete reports |
| | 1920×160, 3840×180 (window) | 30 complete reports, 10 crashes |
| | 215×160 (under 216) | 30 errors |

By hand, the probe's ffmpeg command with `vmaf_v1.0.16_3d0h` at 1920×160 wrote a complete report in 257 runs of 260, the same scores in each, and died of SIGBUS in 3. On the first machine (linux/amd64), the table above records a crash at 1872×160 and 1920×160.

What this shows and what it does not:
- libvmaf's refusals behaved the same in every run here, as the table above records them.
- SpEED's case crashed in every run here, as on the first machine: by accident of the build, not by a refusal. Its line was printed in every one of those crashes but one, at 1920×144: where the line is missing, the probe judges by ffmpeg's exit status and the report.
- The window's case crashed from 0 to 30 times in 30 depending on the size and on the number of CAMBI computations in the pass, and wrote a complete report otherwise: the crashes can not place the boundary here. That the window leaves the picture from 1871×160 and not at 1870×160 is read in libvmaf's source; the limit measured on the first machine (1864×160 passing, 1872×160 failing) agrees with it; it was not observed on this machine.
- In the width direction, that no access leaves the buffers is read in the source, and the other score is upstream's measurement: neither was measured here.
- The refusals of sptenc ran on linux/amd64 on 2026-12-09, on the first machine (sptenc at `5c55232`, ffmpeg n9.0.2-22-g46d8f462ee-20261001 built with libvmaf, whose version was not recorded), in each of the four runs of their tests made that day (`TestVMAFProbeSize`, `TestVMAFComputeCAMBIWindow`, run alone and in three runs of the whole module, one of them without the kernels of TransNetV2), all passing: 1872×160 and 1920×160 with `vmaf_v1.0.16_3d0h`, sizes the first machine's table records as crashing, came back as the window's refusal before ffmpeg started, as did 160×1900 and 1920×144, which that table does not hold; the phone model at 320×180 and the 4K at 3 times the height model at 512×288 came back as libvmaf's SpEED line in each run. The window's sizes no longer reach ffmpeg, so how often they crash with this build is not known; whether ffmpeg crashed after printing the SpEED line was not recorded.

## Scene detectors per shot

sptenc gates segments, and a segment holding several shots passes on their pooled score: a shot under the gate can pass beside easier ones, unseen. The purpose is the smallest file for a quality held per shot, so these runs judge each output on its shots, the shots left under the gate first, the size being what holding them costs. They compare the two detectors sptenc had, `scdet` and TransNetV2, and three minimum segment lengths, 5 s (the default then), 2 s and none (`-L 0s`), on two contents, and without a minimum TransNetV2's threshold, its floor of 0.3 against 0.5; one subsection checks a sample of TransNetV2's cuts, the shots of these figures, by eye, and one reads the stretch's sizes against the CAMBI gate. When they were run, `scdet`, 5 s, and TransNetV2's 0.5 (0.3 to 0.9 for a threshold search) were sptenc's defaults. On these measurements, `scdet`, the minimum segment length, its merge and the threshold searches (`thresholds`, `batchsearch`) were removed: sptenc now cuts at every cut TransNetV2 finds at or above its threshold, 0.3 by default (see [Scene Detection](MANUAL.md#scene-detection)).

- **Contents:** a 2014 live-action science-fiction film, an 8-bit 1080p H.264 Blu-ray remux at 24000/1001 fps, 163,248 frames (113 min), not one of the two contents of [Setup](#setup), of which an action stretch was encoded; and the anime episode of [Setup](#setup), encoded whole.
- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), ffmpeg 9.1 with libvmaf reporting itself as 3.2.0 (Homebrew's 3.2.1, as in [Segments of one frame](#segments-of-one-frame)). Every run was launched at the lowest priority (nice 19).
- **TransNetV2** ran through a Python stand-in: the PyTorch detector of the seedvr2x project, on the CPU, in the separate helper process sptenc ran TransNetV2 in at the time. sptenc now runs TransNetV2 itself, a network in Go held to PyTorch's probabilities by its tests (see [TransNetV2](MANUAL.md#transnetv2)), which makes PyTorch's cuts at 0.3 and at 0.5 on the frames of the whole film and of the episode (see [TransNetV2's probabilities against PyTorch's](#transnetv2s-probabilities-against-pytorchs)); these runs were not repeated with it.

### The whole film, detection only

`split --list-scenes`, the raw markers (no minimum length), then the segments the 5 s merge leaves:

| Detector, threshold | Raw markers | Segments, 5 s merge | Median segment | Segments over 60 s |
|---|---|---|---|---|
| `scdet` 8.0055 | 908 | 417 | 9.30 s | 9 |
| `scdet` 10 | 537 | 266 | 11.09 s | 22 |
| TransNetV2 0.3 | 1,884 | | | |
| TransNetV2 0.5 | 1,684 | 715 | 8.17 s | 2 |
| TransNetV2, 0.9 or more | 620 | | | |

Within 2 frames, `scdet` at 8.0055 has a marker on 50.8% of TransNetV2's cuts scoring 0.9 or more (315 of 620) and on 43.5% of those at 0.5 (732 of 1,684); at 10, on 31.1% (193) and 26.1% (439). 111 of the 908 markers of `scdet` at 8.0055 have no TransNetV2 cut at 0.3 or more within 2 frames (61 of the 537 at 10). Its long segments hold the cuts it missed: one of 181 s holds 33 TransNetV2 cuts scoring 0.9 or more, one of 152 s holds 29. A detection took 208 to 237 s with `scdet` and 975 to 1,102 s with TransNetV2.

### An action stretch of the film encoded five ways

An excerpt of 35,248 frames (24 min 30 s), copied out of the film from 43:38, an action stretch where `scdet` does badly: it holds the two long segments above. `encode -e hevc_videotoolbox -C 2` at the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `vmaf_v1.0.16_3d0h`, a cold cache for each run (a cache directory of its own), the runs one after the other. `scdet` at 8.0055, the lowest candidate of its threshold search, and TransNetV2 at 0.5, each with `-L 5s` and `-L 2s`, and a fifth run of TransNetV2 at 0.5 with no minimum (`-L 0s`), each of its scenes a segment, the shortest of 3 frames. They ran with `--debug`, the only way to keep the per-frame VMAF reports; it also keeps the encodes of the QPs not selected, which changes nothing in the selection. Every segment of every run met the gate, with no best effort.

| | `scdet`, 5 s | `scdet`, 2 s | TransNetV2, 5 s | TransNetV2, 2 s | TransNetV2, none |
|---|---|---|---|---|---|
| Segments (raw scenes) | 90 (195) | 131 (195) | 170 (395) | 292 (395) | 395 (395) |
| Attempts | 512 | 723 | 1,158 | 1,969 | 2,752 |
| Video stream | 525,089,939 bytes | 530,011,582 bytes | 627,184,406 bytes | 625,521,868 bytes | 648,102,946 bytes |
| Against `scdet`, 5 s | | +0.9% | +19.4% | +19.1% | +23.4% |
| Keyframes, their share of the stream | 180, 1.3% | 212, 1.5% | 209, 1.5% | 314, 2.3% | 419, 2.9% |
| Segments lowered by the CAMBI gate (encodes more) | 10 (111) | 14 (142) | 32 (366) | 49 (593) | 70 (869) |
| Fidelity of the output: harmonic mean, p1 | 94.521, 87.71 | 94.543, 87.96 | 94.411, 88.26 | 94.365, 88.51 | 94.422, 88.86 |
| Banding added: mean, worst frame | 0.51, 6.29 | 0.51, 6.12 | 0.47, 5.38 | 0.44, 4.69 | 0.43, 4.69 |
| Search | 1h33m47s | 1h14m29s | 1h35m32s | 1h24m2s | 1h43m28s |

The search times do not follow the attempts (the 5 s `scdet` run searched 19 minutes longer than the 2 s one, with 211 attempts less): the machine ran them at the lowest priority, and they are given as measured, not compared.

Without a minimum, the CAMBI gate walked short segments a long way down: a segment of 19 frames from QP 48 to 23 (a walk of 25 QPs), one of 34 frames from 41 to 23. The banding it answers is measured the same on those frames in longer segments, and segments of every length are walked (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).

**Per shot.** The per-frame fidelity of the final VMAF pass of each output (the whole file against its master; its harmonic mean is the one printed) is pooled over each shot with libvmaf's harmonic mean, a shot being the frames between two consecutive cuts of a reference list, and compared with the gate the segments were held to, 93. Shots under 1 s (24 frames) are left out. A shot belongs to the segment holding most of its frames, and is alone there when no other shot of the same reference, of 12 frames or more, overlaps that segment. Three references, the same for the five runs:
- A, TransNetV2's cuts at 0.5: 395 shots, 359 of 1 s or more.
- B, its cuts scoring 0.9 or more: 175 shots, 174 of 1 s or more.
- C, the raw markers of `scdet` at 8.0055: 195 shots, 153 of 1 s or more.

| Shots of 1 s or more | `scdet`, 5 s | `scdet`, 2 s | TransNetV2, 5 s | TransNetV2, 2 s | TransNetV2, none |
|---|---|---|---|---|---|
| A: under 93, of 359 | 80 | 71 | 70 | 36 | 0 |
| A: under 90 | 6 | 5 | 2 | 1 | 0 |
| A: the excerpt's time in shots under 93 | 17.4% | 15.4% | 11.8% | 4.4% | 0% |
| A: shots alone in their segment | 20 | 53 | 67 | 215 | 359 |
| B: under 93, of 174 | 30 | 25 | 24 | 9 | 0 |
| B: the excerpt's time in shots under 93 | 9.9% | 8.4% | 5.3% | 1.3% | 0% |
| C: under 93, of 153 | 24 | 16 | 23 | 14 | 6 |
| C: the excerpt's time in shots under 93 | 4.5% | 2.5% | 5.9% | 2.5% | 1.1% |

Without a minimum, the segments of the fifth run are the shots of reference A, and each of its cuts scoring 0.9 or more is a boundary: a shot of references A and B can only fall under 93 there by the difference between a segment's own pass and the final pass over the whole file (none did), so its zeros on them say nothing about the detector. Reference C, which it does not share, still has 6 shots under 93, all sharing their segment with another shot of that reference.

In the four other runs, the shots under 93 share their segment with other shots. Of the shots alone in theirs, three fell under 93 in all (`scdet` at 2 s on references A and B, TransNetV2 at 2 s on C), by 0.06 at most. The shots under 93 fall 1.1 to 1.4 below it on average with references A and B, 0.5 to 1.1 with C, and 4.1 at most. On reference A, the boundaries of the `scdet` runs fall on a cut of the reference 83 times of 89 at 5 s and 114 of 130 at 2 s: they are mostly real cuts, too few of them.

What these figures show, on this excerpt:
- A detector missing cuts puts shots together in segments, where they fall under the gate unseen: with reference A, the time in shots under 93 goes from 17.4% (`scdet`, 5 s) to 11.8% (TransNetV2, 5 s).
- A shorter minimum barely helps `scdet`, which does not have the cuts (17.4% to 15.4%), and helps TransNetV2 a lot (11.8% to 4.4%, and 5.3% to 1.3% with reference B).
- Within a detector, 2 s and 5 s are within 1% of each other in size: +0.9% for `scdet` at 2 s, −0.3% for TransNetV2. The keyframes the shorter minimum adds stay a small share of the stream on this action content, a keyframe weighing 39 kB (`scdet`) to 45 kB (TransNetV2) on average.
- TransNetV2's output is 19.4% larger than `scdet`'s at 5 s, 18.0% at 2 s, for a lower harmonic mean over the whole file (94.411 against 94.521 at 5 s). The CAMBI gate makes that difference, not the fidelity gate held on more shots: at the QPs of the VMAF search, before the walks, TransNetV2's run is 3.9% smaller than `scdet`'s at 5 s (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).
- The CAMBI gate lowers more segments the finer the cuts: 10 with `scdet` at 5 s, 49 with TransNetV2 at 2 s. It answers dark, grainy shots that larger segments pool with brighter frames under its mean of 1.
- With `scdet`'s own markers as the reference (C), the 5 s merge leaves as many shots under 93 with either detector (24 and 23): it dilutes shots the detector did find.
- No minimum at all costs size here: 3.6% more than TransNetV2 at 2 s (23.4% more than `scdet` at 5 s), with 105 keyframes more (419 against 314, 2.9% of the stream) and 70 segments lowered by the CAMBI gate against 49. Before the walks, it is 0.4% larger than at 2 s.

What they do not settle:
- One action stretch of one film, chosen because `scdet` does badly there (the anime episode below is the second content).
- TransNetV2's own cuts define the shots of references A and B. A sample of them was checked by eye afterwards, on the whole film: weighted by the size of each score band, 93.5% to 98.7% of its cuts scoring 0.5 or more are a real shot boundary, depending on the pass and on the rows labelled unsure, and every sampled cut scoring 0.9 or more is a hard cut; one labeller, still frames, 12 rows per band (see [TransNetV2's cuts checked by eye](#transnetv2s-cuts-checked-by-eye)).
- One hardware encoder: no `libx265` run on the film, whose keyframes may weigh differently, but for five segments the CAMBI gate walked (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).
- No low-motion content at 2 s or without a minimum, where keyframes cost the most.
- `scdet` at 10, ffmpeg's default and sptenc's for a single detection at the time, not encoded.
- TransNetV2 through its Python stand-in (PyTorch), not the Go network sptenc runs now.
- Whether the banding the CAMBI gate answers on this stretch, at every minimum length, is visible at normal viewing.

### The anime episode, per shot

The episode of [Setup](#setup), whole (37,393 frames), the first time its outputs were scored per shot, encoded on 2026-12-02 and 03 with the settings of the film runs above: the default profile, `vmaf_v1.0.16_3d0h`, `-C 2`, `--debug`, a cold cache of its own for each run, the runs one after the other. TransNetV2 at 0.5 with `-L 5s`, `-L 2s` and `-L 0s`, once with `hevc_videotoolbox` and once with `libx265`; `scdet` at 8.0055 with `-L 5s` and `-L 2s`, with `hevc_videotoolbox` only. Without a minimum the shortest segment was 2 frames. Every segment met the gate in its own pass, with no best effort.

| | VT, `scdet`, 5 s | VT, `scdet`, 2 s | VT, TN, 5 s | VT, TN, 2 s | VT, TN, none | x265, TN, 5 s | x265, TN, 2 s | x265, TN, none |
|---|---|---|---|---|---|---|---|---|
| Segments (raw scenes) | 163 (1,018) | 299 (1,018) | 178 (419) | 319 (419) | 419 (419) | 178 (419) | 319 (419) | 419 (419) |
| Attempts | 777 | 1,397 | 822 | 1,510 | 1,988 | 677 | 1,221 | 1,655 |
| Video stream, bytes | 230,672,287 | 223,913,933 | 231,053,716 | 224,499,732 | 222,030,853 | 178,271,304 | 175,293,498 | 174,289,056 |
| Against the same encoder at 5 s | | −2.9% (`scdet`) | +0.2% (against `scdet`) | −2.8% | −3.9% | | −1.7% | −2.2% |
| Keyframes, their share of the stream | 219, 2.6% | 335, 4.0% | 222, 2.8% | 342, 4.1% | 442, 5.2% | 463, 6.7% | 489, 7.2% | 524, 7.6% |
| Segments lowered by the CAMBI gate (encodes more) | 0 | 0 | 0 | 1 (10) | 1 (18) | 0 | 1 (0) | 1 (6) |
| Fidelity of the output: harmonic mean, p1 | 93.661, 87.05 | 93.656, 87.60 | 93.648, 86.93 | 93.645, 87.45 | 93.629, 87.61 | 93.428, 87.22 | 93.426, 87.40 | 93.432, 87.51 |
| Banding added: mean, worst frame | 0.006, 3.03 | 0.006, 3.03 | 0.006, 3.65 | 0.005, 4.27 | 0.004, 4.27 | 0.003, 1.88 | 0.004, 3.05 | 0.002, 2.33 |
| Search | 47m34s | 49m21s | 1h9m37s | 1h1m15s | 56m45s | 2h12m33s | 2h8m46s | 2h10m8s |

VT is `hevc_videotoolbox`, x265 `libx265`, TN TransNetV2 at 0.5. The TransNetV2 runs at 5 s compare with `scdet` at 5 s with VideoToolbox; the others with the same detector and encoder at 5 s.

**Per shot**, as on the film. Two references:
- A, TransNetV2's cuts at 0.5: 419 shots, 383 of 1 s or more.
- B, its cuts scoring 0.9 or more: 265 shots, 263 of 1 s or more.

The raw markers of `scdet` at 8.0055 do not serve as shots here: 1,018 of them, of which 702 leave a shot under 1 s and 623 one under 12 frames, where the film had 195. Their figures are in the raw files of the runs, not tabulated.

| Shots of 1 s or more | VT, `scdet`, 5 s | VT, `scdet`, 2 s | VT, TN, 5 s | VT, TN, 2 s | VT, TN, none | x265, TN, 5 s | x265, TN, 2 s | x265, TN, none |
|---|---|---|---|---|---|---|---|---|
| A: under 93, of 383 | 111 | 65 | 105 | 35 | 1 | 121 | 44 | 0 |
| A: under 90 | 12 | 3 | 11 | 1 | 0 | 13 | 1 | 0 |
| A: the episode's time in shots under 93 | 24.4% | 14.5% | 20.0% | 5.1% | 0.9% | 21.8% | 5.5% | 0% |
| A: shots alone in their segment | 37 | 175 | 70 | 250 | 383 | 70 | 250 | 383 |
| B: under 93, of 263 | 73 | 28 | 67 | 16 | 0 | 80 | 20 | 0 |
| B: the episode's time in shots under 93 | 17.1% | 7.2% | 14.7% | 2.7% | 0% | 19.7% | 3.5% | 0% |

The one shot under 93 of the VideoToolbox run without a minimum is a segment of 323 frames at QP 35, alone in its segment in the three VideoToolbox runs with TransNetV2: its own pass scored it 93.0049, the final pass over the whole file 92.9987. It is the whole 0.9% of that run. Without a minimum, as on the film, a shot of references A and B can only fall under 93 by such a difference between the two passes. On reference A, the boundaries of the `scdet` runs fall on a cut of the reference 124 times of 162 at 5 s and 228 of 298 at 2 s.

What these figures show, on this episode:
- At 5 s, the time in shots under 93 is as high on this animation as on the film's action stretch, and higher: 20.0% with TransNetV2 and VideoToolbox, 21.8% with TransNetV2 and `libx265`, 24.4% with `scdet` (11.8% and 17.4% on the film).
- A shorter minimum removes most of it, with either encoder: from 20.0% to 5.1% at 2 s and 0.9% without a minimum with VideoToolbox, from 21.8% to 5.5% and 0% with `libx265`.
- The stream gets smaller as the minimum gets shorter: −2.8% at 2 s and −3.9% without a minimum with VideoToolbox, −1.7% and −2.2% with `libx265`, against 5 s. On the film, 2 s was 0.3% smaller than 5 s and no minimum 3.6% larger than 2 s.
- `scdet` at 2 s stays well above TransNetV2 at 2 s, for the same size within 0.3%: 14.5% of the episode in shots under 93 against 5.1%, for 223,913,933 bytes against 224,499,732.
- `libx265` places keyframes of its own inside segments (463 for 178 segments at 5 s), so 241 more segments without a minimum added 61 keyframes, where VideoToolbox's went from 222 to 442.
- The search time with `libx265` did not grow with the segment count (2h12m33s, 2h8m46s, 2h10m8s), the attempts did (677 to 1,655): the frames encoded hardly changed, 144,840 to 146,236 (+1.0%). With VideoToolbox the search got shorter, from 1h9m37s to 56m45s.

What they do not settle:
- TransNetV2's own cuts define the shots: a reference made of one detector's cuts favours that detector. A sample of them was checked by eye afterwards: weighted by the size of each score band, 92.5% of the episode's cuts scoring 0.5 or more are a real shot boundary, in both passes, and every sampled cut scoring 0.9 or more is a hard cut; one labeller, still frames, 7 rows per band (see [TransNetV2's cuts checked by eye](#transnetv2s-cuts-checked-by-eye)).
- Two contents in all; `libx265` on the episode only.
- `scdet` at 8.0055, not 10, not run without a minimum, nor with `libx265`.
- TransNetV2 through its Python stand-in (PyTorch), not the Go network sptenc runs now.
- Segments down to 2 frames were encoded and gated, but what the percentile gates mean on so few frames was not studied (the default profile gates the harmonic mean alone).

### TransNetV2 at 0.3 against 0.5, without a minimum

Two more runs on 2026-12-03, with the settings of the VideoToolbox runs without a minimum above (`hevc_videotoolbox -C 2`, `--debug`, the default profile, `vmaf_v1.0.16_3d0h`, a cold cache of its own, nice 19): TransNetV2 at 0.3, its floor, with `-L 0s`, on the film's action stretch and on the episode. Each of its scenes is a segment, the shortest of 2 frames on both contents (3 and 2 frames at 0.5). Every segment met the gate in its own pass, with no best effort. The 0.5 columns are the runs without a minimum of the two sections above.

| | Stretch, TN 0.5 | Stretch, TN 0.3 | Episode, TN 0.5 | Episode, TN 0.3 |
|---|---|---|---|---|
| Segments | 395 | 442 | 419 | 492 |
| Attempts | 2,752 | 3,063 | 1,988 | 2,350 |
| Frames encoded | 252,088 | 246,414 | 177,409 | 179,383 |
| Video stream, bytes | 648,102,946 | 623,117,731 | 222,030,853 | 223,467,722 |
| Against 0.5 on the same content | | −3.9% | | +0.6% |
| Mean QP weighted by frames | 44.17 | 44.38 | 43.81 | 43.83 |
| Keyframes, their share of the stream | 419, 2.9% | 462, 3.2% | 442, 5.2% | 515, 5.9% |
| Segments lowered by the CAMBI gate (encodes more) | 70 (869) | 75 (950) | 1 (18) | 1 (18) |
| Fidelity of the output: harmonic mean, p1 | 94.422, 88.86 | 94.370, 89.25 | 93.629, 87.61 | 93.630, 87.79 |
| Banding added: mean, worst frame | 0.43, 4.69 | 0.41, 3.61 | 0.004, 4.27 | 0.004, 4.59 |
| Search | 1h43m28s | 1h49m59s | 56m45s | 1h2m57s |
| Search against 0.5 on the same content | | +6.3% | | +10.9% |

What these figures show:
- Without a minimum, 0.3 moved the size by −3.9% on the stretch and +0.6% on the episode, against 0.5. On the stretch, the output at 0.3 came within 0.6% of the 0.5 runs with a minimum (0.4% smaller than at 2 s, 0.6% smaller than at 5 s). The CAMBI walks make the difference: before them, the two runs without a minimum are within 0.2% of each other (331.9 and 332.6 MiB of segment files), and the walks added 262.9 MiB at 0.3 against 286.0 MiB at 0.5, on 5,985 frames against 6,539 (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).
- The search took 6.3% (stretch) and 10.9% (episode) longer, for 11.3% and 18.2% more attempts.
- The CAMBI gate walked short segments a long way down again on the stretch: a segment of 7 frames from QP 48 to 25, one of 19 frames from 48 to 23. The 7 frames are a strobe, whose mean is carried by its one near-black frame between flashes: the one walked segment of the stretch whose banding sits on a frame or two. The others carry it over their frames, mostly dark ones, and segments of every length are walked (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).

**Per shot**, as above. Each run has a boundary on every cut of references A and B, the cuts of TransNetV2 at 0.5 and at 0.9 or more: 394 of its 441 boundaries fall on a cut of reference A on the stretch, 418 of 491 on the episode, as many as A has cuts. The extra cuts at 0.3 only split shots of those references in several segments. So the shots under 93 are the same at both thresholds: none on the stretch, and on the episode the one shot of 323 frames at QP 35 described above, alone in its segment in both runs, 92.9987 in the final pass (13.5 s, 0.86% of the episode). References A and B can not judge 0.3 against 0.5, being made of the cuts both runs share.

Reference C, the raw markers of `scdet` at 8.0055, is the only one the two runs do not share. With its shots of 1 s or more, 3 of 153 fell under 93 at 0.3 against 6 at 0.5 on the stretch (0.30% of the stretch against 1.10%), 22 of 316 against 29 on the episode (3.26% against 5.22%), where `scdet`'s markers are too dense to stand for shots (above). Of the boundaries 0.3 adds, 16 of 47 fall on the very frame of a `scdet` marker on the stretch, 40 of 73 on the episode: an indication, not a check of those cuts.

What they do not settle:
- Whether the cuts 0.3 adds are real shots: checked by eye on a sample only (see [TransNetV2's cuts checked by eye](#transnetv2s-cuts-checked-by-eye)), where the band from 0.3 to 0.5 gives 14 real shot boundaries of 19 rows (2 no cut and 3 unsure as exported, 4 no boundary and 1 unsure in the second pass), against 15 of 19 in the band from 0.5 to 0.7. A per-shot judgement of 0.3 against 0.5 still needs shots neither threshold defines.
- Two contents, one hardware encoder, no minimum only: 0.3 was not run at 2 s or 5 s, nor with `libx265`.
- Whether the banding the CAMBI gate answers on the stretch is visible at normal viewing (see [What the CAMBI gate weighs in the stretch's sizes](#what-the-cambi-gate-weighs-in-the-stretchs-sizes)).
- TransNetV2 through its Python stand-in (PyTorch), not the Go network sptenc runs now.

### TransNetV2's cuts checked by eye

The shots of every per-shot figure above are TransNetV2's own cuts. On 2026-12-03 a sample of them was labelled by eye, with samples of `scdet`'s markers and of frames far from any boundary, the labeller not knowing where each row came from. Nothing was encoded.

- **Positions:** 110, drawn at random (seed 20261202) from the detections of the two contents of this section: the whole film (163,248 frames, not only the encoded stretch) and the episode (37,393 frames), TransNetV2 at 0.3 (the Python stand-in) and `scdet` at 8.0055, the lists of [The whole film, detection only](#the-whole-film-detection-only) and of the episode's runs. Drawn per content and per stratum:
  - TransNetV2's cuts in four score bands, 0.3 to 0.5, 0.5 to 0.7, 0.7 to 0.9 and 0.9 to 1: 12 rows per band on the film (the last band in two halves of 6 rows, its cuts with a `scdet` marker within 2 frames and those without), 7 on the episode.
  - `scdet` only: the markers of `scdet` with no TransNetV2 cut scoring 0.3 or more within 2 frames, 12 rows on the film, 6 on the episode.
  - Controls: frames 24 frames or more away from any boundary of either list, 10 on the film, 6 on the episode.
- **Rows:** 8 consecutive frames, N−4 to N+3, as tiles of 320×180 pixels side by side, the boundary at N falling on the line between tiles 4 and 5 (N the first frame of the new scene, where sptenc cuts). A row could be opened at full width; no playback. Every frame shown was checked to be the right one: the CRC of each of the 880 frames equals the CRC of the same frame in a full decode from the start.
- **Labels:** one of four per row, a hard cut at the line, a gradual transition (fade, dissolve, wipe), no cut, and unsure or a cut elsewhere in the row. One labeller, the maintainer, the rows shuffled within each content under opaque ids. The question, as stated to the labeller during the check: whether the picture breaks at the line (a shot boundary), not whether the scene changes. One row where the camera does not change but the picture is entirely replaced within one frame was labelled a hard cut on that basis.
- **Excluded:** one control, at frame 5 of the film (its row shows frames 1 to 8, all black: nothing to judge), labelled unsure: 109 rows scored.

| Stratum | Film: population, rows scored | Episode: population, rows scored |
|---|---|---|
| TransNetV2, 0.9 to 1 | 620, 12 (315 with a `scdet` marker, 6 rows; 305 without, 6 rows) | 264, 7 |
| TransNetV2, 0.7 to 0.9 | 810, 12 | 89, 7 |
| TransNetV2, 0.5 to 0.7 | 254, 12 | 65, 7 |
| TransNetV2, 0.3 to 0.5 | 200, 12 | 73, 7 |
| `scdet` only | 111, 12 | 558, 6 |
| Controls | 9 | 6 |

**As exported, blind.** Both contents pooled:

| Stratum | Rows | Hard cut | Gradual | No cut | Unsure |
|---|---|---|---|---|---|
| TransNetV2, 0.9 to 1 | 19 | 19 | 0 | 0 | 0 |
| TransNetV2, 0.7 to 0.9 | 19 | 17 | 1 | 1 | 0 |
| TransNetV2, 0.5 to 0.7 | 19 | 14 | 1 | 3 | 1 |
| TransNetV2, 0.3 to 0.5 | 19 | 14 | 0 | 2 | 3 |
| `scdet` only | 18 | 2 | 5 | 7 | 4 |
| Controls | 15 | 0 | 0 | 13 | 2 |

**Second pass, not blind.** After the results of the first were reported to the labeller, in a report naming several rows with their detector and score, the labeller listed 19 rows as no shot boundary at the line, but a visible cause for a detector to fire (the labeller's examples: a flash, a strobe, one frame darker or brighter, a picture coming out of a white-out). 12 of the 19 had not been labelled no cut in the export: 6 gradual, 5 unsure and 1 hard cut, which the labeller corrected. One of them, a `scdet` only row the labeller noted as a zoom change done within one frame that could count as a cut, is counted as no boundary. Reading all 19 as no boundary, both contents pooled:

| Stratum | Rows | Real boundary (hard or gradual) | No boundary, visible cause | No boundary, none noted | Unsure |
|---|---|---|---|---|---|
| TransNetV2, 0.9 to 1 | 19 | 19 | 0 | 0 | 0 |
| TransNetV2, 0.7 to 0.9 | 19 | 17 | 2 | 0 | 0 |
| TransNetV2, 0.5 to 0.7 | 19 | 15 | 1 | 2 | 1 |
| TransNetV2, 0.3 to 0.5 | 19 | 14 | 2 | 2 | 1 |
| `scdet` only | 18 | 1 | 14 | 2 | 1 |
| Controls | 15 | 0 | 0 | 13 | 2 |

Per content, the real boundaries (hard or gradual) of the rows scored, the rows labelled unsure in parentheses:

| Stratum | Film, as exported | Film, second pass | Episode, as exported | Episode, second pass |
|---|---|---|---|---|
| TransNetV2, 0.9 to 1 | 12 of 12 | 12 of 12 | 7 of 7 | 7 of 7 |
| TransNetV2, 0.7 to 0.9 | 12 of 12 | 11 of 12 | 6 of 7 | 6 of 7 |
| TransNetV2, 0.5 to 0.7 | 10 of 12 (1) | 10 of 12 (1) | 5 of 7 | 5 of 7 |
| TransNetV2, 0.3 to 0.5 | 9 of 12 (1) | 9 of 12 | 5 of 7 (2) | 5 of 7 (1) |
| `scdet` only | 6 of 12 (3) | 1 of 12 (1) | 1 of 6 (1) | 0 of 6 |
| Controls | 0 of 9 (2) | 0 of 9 (2) | 0 of 6 | 0 of 6 |

Weighted by the population of each band (the film's last band by its two halves), the share of TransNetV2's cuts that are a real boundary, the rows labelled unsure counted as no boundary, then as one:

| TransNetV2's cuts | Film, as exported | Film, second pass | Episode, as exported | Episode, second pass |
|---|---|---|---|---|
| Scoring 0.5 or more (1,684 on the film, 418 on the episode) | 97.5% to 98.7% | 93.5% to 94.7% | 92.5% | 92.5% |
| Scoring 0.3 or more (1,884 and 491) | 95.1% to 97.1% | 91.5% to 92.6% | 89.4% to 93.6% | 89.4% to 91.5% |
| From 0.3 to 0.5 (200 and 73) | 75.0% to 83.3% | 75.0% | 71.4% to 100% | 71.4% to 85.7% |

What these figures show, on this sample:
- Every sampled cut scoring 0.9 or more is a hard cut, 19 of 19, on both contents and, on the film, with a `scdet` marker or without.
- The band from 0.3 to 0.5 gives 14 real boundaries of 19 rows in both passes, against 15 of 19 in the band from 0.5 to 0.7 and 17 of 19 from 0.7 to 0.9 (18 as exported).
- Of the 18 `scdet` only rows, 7 were labelled a real boundary as exported (2 hard, 5 gradual), 1 in the second pass, the picture replaced within one frame described above; 14 were listed as no boundary with a visible cause.
- No control was labelled a cut, 2 of 15 unsure.

What they do not settle:
- One labeller, 8 still frames per row at a small size, no motion.
- 6 to 12 rows per band and content: on the film one row of the band from 0.7 to 0.9 stands for 67.5 cuts (810 for 12 rows), and moves the share at 0.5 or more by about four points between the two passes.
- The second pass is not blind.
- A stratified sample: the pooled tables are not rates over the detections, only the weighted ones are.
- Misses are barely sampled: only where `scdet` marked something TransNetV2 scored under 0.3 (18 rows, one real boundary in the second pass) and in the 15 controls. A cut both detectors miss is not sampled. On recall, the source remains the seedvr2x study cited in the comment of `SceneThresholdDefault` (`pipeline/detector.go`).
- The two contents of this section, and TransNetV2 through its Python stand-in.

The frames shown, the sampling key, the frame checks and both lists of labels are kept with the raw files of the runs, outside the repository.

### What the CAMBI gate weighs in the stretch's sizes

The six VideoToolbox runs of the film's action stretch above, read again on 2026-12-03, nothing encoded again but five segments (below). Run with `--debug`, each kept the listing of its temporary directory, which holds the size of every encode, the QPs not selected included: the size of each run at the QPs its VMAF search found, before any CAMBI walk, is exact, not estimated. Sizes here are the sums of the segment files, within 0.1% of the video streams of the tables above. TN is TransNetV2.

| | `scdet`, 5 s | `scdet`, 2 s | TN 0.5, 5 s | TN 0.5, 2 s | TN 0.5, none | TN 0.3, none |
|---|---|---|---|---|---|---|
| Segments lowered by the CAMBI gate | 10 of 90 | 14 of 131 | 32 of 170 | 49 of 292 | 70 of 395 | 75 of 442 |
| The stretch's frames in them | 25.4% | 26.4% | 19.0% | 17.9% | 18.6% | 17.0% |
| Size at the QPs of the VMAF search | 349.8 MiB | 348.9 MiB | 336.3 MiB | 331.2 MiB | 332.6 MiB | 331.9 MiB |
| Against `scdet`, 5 s | | −0.3% | −3.9% | −5.3% | −4.9% | −5.1% |
| Size of the output | 501.1 MiB | 505.8 MiB | 598.5 MiB | 597.0 MiB | 618.6 MiB | 594.8 MiB |
| Against `scdet`, 5 s | | +0.9% | +19.4% | +19.1% | +23.4% | +18.7% |
| Added by the walks, share of the output | 151.3 MiB, 30.2% | 156.9 MiB, 31.0% | 262.2 MiB, 43.8% | 265.8 MiB, 44.5% | 286.0 MiB, 46.2% | 262.9 MiB, 44.2% |
| The lowered segments, kept against before the walk | 3.45 times | 3.44 times | 6.75 times | 8.07 times | 8.54 times | 9.21 times |

**The size gap between the detectors is the CAMBI gate's.** Before the walks, the six runs are within 6% of each other, TransNetV2 below `scdet`: 3.9% smaller at 5 s, 5.1% at 2 s. The walks then add 151.3 MiB to `scdet` at 5 s and 262.2 MiB to TransNetV2 at 5 s, and make TransNetV2's output 19.4% larger. The fidelity gate held on more shots costs nothing in size here.

**The gate answers dark shots, which larger segments pool with brighter ones.** The frames walked without a minimum (TN 0.5) are dark: median source luma 32.0 (8-bit, black at 16) against 48.1 for the others, 84.5% of them under 40 against 28.7%. Over all the frames of that run, at the QPs of the VMAF search, VideoToolbox adds 2.55 of banding on average to frames of luma 20 to 25 (87% of them above 1), 1.69 from 25 to 30, 0.88 from 30 to 40, 0.36 from 40 to 60, 0.09 above. 29 segments walked without a minimum lie in segments the 5 s run did not walk; the 5 s run's encodes add 1.02 to 2.54 on average on those very frames, and the 27 segments holding them pool them under the gate with their other frames (median mean 0.69, highest 0.92). `scdet`, which separates fewer shots, has fewer segments lowered, holding more of the stretch's frames (25.4% against 19.0% at 5 s), and its walks multiply them by less (3.45 times against 6.75).

**The walks are not an artefact of short segments:**
- A frame is measured the same whatever the segment holding it: at the QPs of the VMAF search, where the two runs' QPs are within 2, the banding added on the same frames without a minimum and at 5 s has a ratio of 0.98 to 1.00 for segments of 12 frames or more (0.86 on the 36 frames of segments under 12), and a per-frame correlation of 0.96 on the 1,478 frames walked without a minimum inside 5 s segments not walked.
- The share of segments walked does not rise as they shorten: 12.9%, 21.0%, 14.9% and 22.0% of the segments of 12 to 23, 24 to 47, 48 to 119 and 120 frames or more (none of the 5 under 12), without a minimum at 0.5.
- The banding is spread over the frames: on the 70 segments walked without a minimum at 0.5, at the QP of the VMAF search, 97% of the frames add more than 1 (median), the two worst frames carry 4% of the sum (median) and never more than half, and the worst frame is the first of its segment in 3 of them, the last in 4. Fades and flashes are no more frequent in them than in the others.
- The source is clean: 35 of those 70 segments have a source CAMBI under 0.2 on average, and their frames under 0.05 add 1.37 on average. The encode turns grain into flat patches, which a full-reference measure counts as banding added.
- One exception, at 0.3: a segment of 7 frames, a strobe, whose mean is carried by its one near-black frame between flashes (4.95, the six others 0.92 on average). Its walk from QP 48 to 25 brought that frame to 2.99.

**The walk.** Without a minimum at 0.5, 508 of the 974 QPs walked gave the encode of the QP above (VideoToolbox's uneven steps, see [A constant QP in uneven steps](#a-constant-qp-in-uneven-steps)). Between distinct encodes, 267 of 466 steps lower the banding added by more than 0.05, 196 move it less and 3 raise it: flat, then a drop on the last steps, the last one making 36% of the total drop (median), at 1.39 times the size of the encode above it (median). The first segment (109 frames) adds 2.00 at QP 41, 1.81 at 31, 1.21 at 25 and 0.40 at 23, where the walk stops. The fidelity of the walked segments goes from 93.42 at the QP of the VMAF search to 98.32 at the QP kept (medians).

**The per-shot figures are helped by the walks.** The time in shots under 93 of [An action stretch of the film encoded five ways](#an-action-stretch-of-the-film-encoded-five-ways) (reference A), and the same with the per-frame fidelity of each walked segment taken at the QP of its VMAF search, assuming that search finds the same QPs with the gate off (the gate runs after it, and the caches learn its QP):

| Reference A, shots of 1 s or more | `scdet`, 5 s | `scdet`, 2 s | TN 0.5, 5 s | TN 0.5, 2 s | TN, none (0.5 and 0.3) |
|---|---|---|---|---|---|
| With the walks: the stretch's time in shots under 93 (shots) | 17.4% (80) | 15.4% (71) | 11.8% (70) | 4.4% (36) | 0% |
| Without them | 26.0% (106) | 24.1% (98) | 14.9% (85) | 5.7% (45) | 0% |

**Five walked segments with `libx265`.** Segments 1, 16, 201, 225 and 394 of the run without a minimum at 0.5 (109, 57, 60, 58 and 19 frames, 303 in all), chosen because VideoToolbox walked them a long way, cut from the stretch to FFV1 (their frame counts, and their first and last frames by MD5, checked against the stretch), encoded as a pre-split directory at the default profile, `-C 2`, a cold cache, once with `libx265` and once with `hevc_videotoolbox` as a control. The control gave the full run's QP of the VMAF search, walk, QP kept, fidelity, banding and sizes on all five (one size 1 KiB apart). Each encoder at the QP of its own VMAF search, fidelity 93.05 to 93.99; the source's CAMBI is 0.24 to 0.34 on average on these segments:

| Segment, frames | Encoder | QP of the VMAF search | Fidelity | Banding added: mean, worst frame | Encode's CAMBI | QP kept | KiB before the walk | KiB kept |
|---|---|---|---|---|---|---|---|---|
| 1, 109 | `hevc_videotoolbox` | 41 | 93.42 | 2.00, 2.52 | 2.30 | 23 | 346 | 7,670 |
| | `libx265` | 25 | 93.09 | 0.57, 2.27 | 0.88 | 25 | 242 | 242 |
| 16, 57 | `hevc_videotoolbox` | 44 | 93.05 | 2.20, 2.48 | 2.53 | 23 | 100 | 4,890 |
| | `libx265` | 25 | 93.35 | 1.34, 2.19 | 1.66 | 18 | 81 | 1,070 |
| 201, 60 | `hevc_videotoolbox` | 41 | 93.43 | 2.69, 3.12 | 2.97 | 23 | 110 | 3,927 |
| | `libx265` | 25 | 93.25 | 1.74, 2.41 | 2.02 | 16 | 75 | 1,402 |
| 225, 58 | `hevc_videotoolbox` | 39 | 93.37 | 2.25, 2.51 | 2.49 | 22 | 283 | 5,962 |
| | `libx265` | 22 | 93.33 | 1.79, 2.20 | 2.03 | 14 | 340 | 3,591 |
| 394, 19 | `hevc_videotoolbox` | 48 | 93.99 | 2.47, 2.88 | 2.81 | 23 | 83 | 2,251 |
| | `libx265` | 28 | 93.55 | 1.24, 2.22 | 1.58 | 20 | 70 | 569 |
| All five | `hevc_videotoolbox` | | | | | | 922 | 24,700 |
| | `libx265` | | | | | | 808 | 6,874 |

- At fidelity 93, `libx265` fails the mean of 1 on 4 of the 5 segments, by 0.24 to 0.79, `hevc_videotoolbox` on all 5, by 1.00 to 1.69. VideoToolbox adds 1.3 to 3.5 times the banding of `libx265` at the same fidelity.
- `libx265` walks 7 to 9 QPs, ending at fidelity 96.31 to 97.85, VideoToolbox 17 to 25. The five segments end at 8.5 times their size before the walks with `libx265`, 26.8 times with VideoToolbox.
- The walks of `libx265` have the same shape: segment 225 adds 1.79 at QP 22, 1.87 at 19, 1.41 at 16 and 0.35 at 14.

So the walks come from the content, dark, defocused and grainy areas whose grain the encode flattens, and VideoToolbox makes them worse. Crops of four of the walked frames, compared by eye on one display, show such areas: with their levels stretched 4 times, the grain smoothed into flat patches; at normal levels, on one frame, faint flat patching, the loss of grain being the plain change. The encode's own CAMBI on the walked segments, at the QP of the VMAF search, is 1.70 (median, the 70 segments without a minimum at 0.5), where CAMBI's documentation puts "slightly annoying" around 5.

What these figures do not settle:
- Whether that banding is visible at normal viewing, and worth its bytes: one look at crops, on one display, no viewing test.
- How often `libx265` walks on the whole stretch: five segments, chosen because VideoToolbox walked them.
- `hevc_nvenc` on these segments: this film was not encoded with it. At the default, `hevc_nvenc` had no segment lowered on the live-action film of [Setup](#setup) (its highest mean 0.80, see [The default on the two contents](#the-default-on-the-two-contents)), nor had any of four encoders, VideoToolbox included, on the anime episode at 5 s (see [Encoders](#encoders)): how much of the difference is the encoder and how much this film's darkness is not separated.
- One stretch of one film.
- "Without the walks" assumes the VMAF search finds the same QPs with the gate off: not run.

### Earlier, on the anime episode

Before the per-shot runs above, the episode of [Setup](#setup) was compared by size alone. The TransNetV2 run at 0.5 with VideoToolbox and the 5 s merge gave the very video stream of its per-shot rerun (231,053,716 bytes); the `scdet` run at 8.0055 gave 88,974 bytes more than its rerun (230,761,261 against 230,672,287, the same 163 segments). Those earlier runs were made on the M4 Max, at the default profile with a cold cache for each run, the 5 s merge. With `hevc_videotoolbox -C 2`: `scdet` at 8.0055 gave 163 segments and a video stream of 230,761,261 bytes (fidelity harmonic mean 93.66), TransNetV2 at 0.5 178 segments and 231,053,716 bytes (+0.13%, 93.65), TransNetV2 at 0.8964 149 segments and 230,370,324 bytes (−0.17%, 93.61). With `libx265 -C 1`: `scdet` at 8.0055 gave 163 segments and 177,497,573 bytes (93.41), and TransNetV2 at 0.5, merged by a rule sptenc does not implement (of the two boundaries of a short segment, the one scoring lower is dropped) and encoded as a pre-split directory, 165 segments and 176,940,028 bytes (−0.31%, 93.45). On that content, neither the detector nor TransNetV2's threshold moved the size by more than 0.31%.

## TransNetV2's speed

The network's matrix products run in NEON assembly on arm64, in AVX-512 assembly on amd64 CPUs with AVX512F, in AVX assembly on amd64 CPUs that have AVX without AVX512F, and in Go elsewhere (see [TransNetV2](MANUAL.md#transnetv2)). What that changes was measured on an Apple M4 Max for the NEON kernel and on the AMD Ryzen 9 9950X3D of [Setup](#setup) for the AVX and the AVX-512 kernels, and what the fused multiply-adds they do not use would have given was measured on both. The sections below name that second kernel the AVX2 kernel, as it was named when they were measured: it was chosen on AVX2 until 2026-12-07, when the gate became AVX without one instruction of it changing, so its figures here are the AVX kernel's.

### NEON, Apple M4 Max

Measured on 2026-12-04:

- **Machine:** Apple M4 Max (14 CPUs: 10 performance, 4 efficiency cores), macOS 27.2.1, Go 1.27.4 (darwin/arm64), normal priority. The timings of the NEON kernel are this machine's alone. When they were taken the kernel had run on darwin only; it has run since on linux/arm64 (the tests of the bits, of the kernel against `kernelGo` and of its slices and pages, in a virtual machine, not timed), and windows/arm64 builds it without having run it. amd64 then ran the Go code: its kernel is measured below.
- **What is timed:** `BenchmarkDetect` (`transnetv2/network_test.go`): the detection of 3,000 frames, the 300 frames of the tests' synthetic fixture repeated in order, written one frame per write as ffmpeg feeds them, through TransNetV2's windows (100 frames every 50, so every frame goes through the network twice), the embedded weights loaded by each detection; frames per second over the 3,000. Not the decoding nor the scaling by ffmpeg.
- **Method:** the test binary built at the commit before the kernel (Go code alone) and the one with it, one warm-up run of each discarded, then 5 runs of each, alternated, on all cores; at one core (`GOMAXPROCS=1`), 3 runs of each, the Go code alone taking about 5 minutes a run. `ps -Ao pcpu,comm` just before and just after each run: a run with another process above 50% of one CPU at either point was discarded and run again, and a set was given up after 20 minutes of discarded runs.
- **What was running.** A kept run had no other process above 50% of one CPU at either of its ends, which says nothing of the time between. The processes found above it at the discarded runs: WindowServer (just over 50%), the Go tests of another project, Tailscale, Spotlight (`mds`, `corespotlightd`), an antivirus network filter and WallpaperAgent. The all cores set discarded 7 runs (3 minutes of them), the one core set 1 (5 minutes), the reference set 18 (17 minutes); a first reference set, given up after 20 minutes of runs discarded while Spotlight was indexing, is not in the table. The Go sets and the reference set were measured in the same session, about an hour apart: the Go sets from 17:15 to 17:56, the references from 18:21 to 19:01.
- **References:** PyTorch 2.15.0 runs seedvr2x's detector (the one that made the fixture's reference probabilities): its windows of TransNetV2's own inference, 4 windows per forward pass (its default), on the CPU in float32, the frames pushed then the detection finished; its default of 10 threads, then `torch.set_num_threads(1)`. ONNX Runtime 1.31.0 runs an ONNX export of the same model (a file that is not in this repository, CPU execution provider), the same windows 4 per forward pass, its default threads, then `intra_op_num_threads` 1. Python 3.13.18, numpy 2.5.5. Each run times the detection of the same 3,000 frames once the model is loaded (the load not timed, where the Go benchmark loads the weights in every detection), after a warm-up detection in the same process; 5 runs each, alternated, under the same checks.
- **Where the time goes:** a CPU profile of `BenchmarkDetect` at `071dae7`, the Go code alone, put 95.15% of the CPU time under `kernel`, 86.68% under the spatial convolutions and 9.60% under the temporal ones: one run, taken while another process was at 78% of one CPU.
- **Bits:** the probabilities of the fixture's 300 frames (the full fixture of the tests), compared with the committed ones, whose SHA-256 the tests pin (`TestProbabilitiesSHA256`).

| Engine | Frames/s, all cores (median of 5) | max − min | Frames/s, one core (median of 5, of 3 for Go) | max − min | Bits of the fixture's probabilities |
|---|---|---|---|---|---|
| Go code alone (the commit before the kernel) | 86.50 | 2.66 | 9.597 | 0.821 | the committed ones |
| Go code with the NEON kernel | 322.5 | 9.9 | 36.11 | 5.04 | the committed ones (the same tests, with and without the kernel) |
| PyTorch 2.15.0, seedvr2x's detector | 372.75 (10 threads) | 17.19 | 146.82 | 4.24 | 267 of 300 differ, by 2.24e-7 at most |
| ONNX Runtime 1.31.0 | 204.65 (default threads) | 4.45 | 52.64 | 0.88 | 297 of 300 differ, by 2.38e-7 at most |

With the kernel the detection ran 3.73 times as fast on all cores (322.5 against 86.50 frames/s) and 3.76 times at one core (36.11 against 9.597), the medians farther apart than either set's spread. At one core the kernel's runs swung more than the Go code's (32.43 to 37.47). At one core, PyTorch's single thread ran 146.82 frames/s.

### AVX2, AMD Ryzen 9 9950X3D

Measured on 2026-12-05:

- **Machine:** the AMD Ryzen 9 9950X3D of [Setup](#setup) (16 cores, 32 threads), Windows 10.0.26300 running Linux under WSL2 (kernel 6.6.87.2-microsoft-standard-WSL2, 32 CPUs, 39 GiB of memory given to it), Go 1.27.4 (linux/amd64, `GOAMD64` at its default, v1), normal priority. The AVX2 kernel has run on this machine alone: under WSL2 for everything here, and under Windows 10.0.26300 itself for its tests (the bits, the kernel against `kernelGo`, its slices), which were not timed.
- **What is timed:** `BenchmarkDetect`, as for the M4 Max above.
- **Method:** the test binary built from the commit before the AVX2 kernel (Go code alone, its `go.mod` given the `go 1.27.0` line the kernel's tree declares, to build with the same toolchain) and the one with it, both with Go 1.27.4; one warm-up run of each discarded, then 5 runs of each, alternated, on all cores; at one core (`GOMAXPROCS=1`), 3 runs of each, the Go code alone taking 13.6 minutes a run. `ps -eo pid,pcpu,comm` just before and just after each run, a run with another process above 50% of one CPU at either point to be discarded and run again: none was, the highest other process at 1.1% (`ps` gives a process's CPU time over its whole life, not over the run). Nothing else was run during the timed session (16:52 to 18:00 UTC).
- **The clock:** `BenchmarkDetect` times with the monotonic clock, which under WSL2 runs fast against real time on this machine. Measured against the Windows clock (`[DateTime]::UtcNow.Ticks` read by `powershell.exe`, the midpoint of each call against `time.monotonic()`, 150 s apart) at the start and at the end of the session: the monotonic clock ran 1.01424 and 1.01421 times as fast (±0.0019, the time of the calls), the Linux kernel's tick at 10144 and 10176 µs where 10000 is nominal. The Go figures below are those the benchmark printed; real time makes every one of them 1.42% higher (frames/s printed × 1.0142), the ratios between them unchanged.
- **References:** PyTorch 2.15.0 (its CPU build, `2.15.0+cpu`) runs seedvr2x's detector as on the M4 Max: 4 windows per forward pass, on the CPU in float32, the frames pushed then the detection finished; its default of 16 threads (`torch.get_num_threads()`), then `torch.set_num_threads(1)`. ONNX Runtime 1.31.0 runs an ONNX export of the same model made on this machine (`torch.onnx.export` of PyTorch 2.15.0, its TorchScript exporter, opset 17, the number of windows per forward pass left free, the model unchanged; a file that is not in this repository), CPU execution provider, the same windows 4 per forward pass, the sigmoid of the single-frame head computed in float32 by numpy; its default threads, then `intra_op_num_threads` 1. Python 3.12.3, numpy 2.5.5. As on the M4 Max, each run is a process timing the detection of the same 3,000 frames once the model is loaded (the load not timed), after a warm-up detection in the same process; one warm-up run of each discarded, then 5 runs of each, alternated, under the checks of the method above: none was discarded, the highest other process at 1.0%. PyTorch was also run with 16 and 32 threads set by `torch.set_num_threads`, one warm-up and 3 runs each, alternated. The references were timed in a session of their own, after the Go sets (19:14 to 19:39 UTC).
- **The clock of the references:** measured as above at the start and at the end of their session, the monotonic clock ran 1.01975 and 1.02144 times as fast as the Windows clock (±0.0020), not the 1.0142 of the Go session. Their figures below are those the script printed (`time.perf_counter`); real time makes them 1.98% to 2.14% higher.
- **Bits:** as for the M4 Max: the probabilities of the fixture's 300 frames against the committed ones.

| Engine | Frames/s, all cores (median of 5) | max − min | Frames/s, one core (median of 3 for Go, of 5 for the references) | max − min | Bits of the fixture's probabilities |
|---|---|---|---|---|---|
| Go code alone (the commit before the kernel) | 59.83 | 0.07 | 3.671 | 0.001 | the committed ones |
| Go code with the AVX2 kernel | 704.4 | 5.7 | 55.24 | 0.25 | the committed ones (the same tests, with and without the kernel, and with AVX2 masked) |
| PyTorch 2.15.0, seedvr2x's detector | 436.00 (16 threads) | 11.06 | 78.00 | 1.26 | 276 of 300 differ, by 3.13e-7 at most (at one thread 276, by 2.53e-7) |
| ONNX Runtime 1.31.0, the export made on this machine | 315.42 (default threads) | 10.25 | 99.34 | 1.02 | 279 of 300 differ, by 2.09e-7 at most (the same bits at one thread) |

Runs, in order: all cores, the Go code alone 59.83, 59.83, 59.85, 59.78, 59.83, with the kernel 701.8, 707.5, 703.3, 704.4, 705.2; one core, the Go code alone 3.671, 3.671, 3.670, with the kernel 55.00, 55.25, 55.24. Corrected to real time, the medians are 60.68 and 714.4 frames/s on all cores, 3.723 and 56.02 at one core.

Runs of the references, in order: all cores, PyTorch 437.31, 436.00, 426.25, 436.96, 432.90, ONNX Runtime 312.71, 322.46, 315.42, 312.21, 317.98; one thread, PyTorch 78.03, 78.30, 78.00, 77.04, 77.90, ONNX Runtime 99.61, 99.34, 98.59, 98.81, 99.49. With the threads set, PyTorch ran 432.58, 434.98, 462.02 frames/s on 16 threads (median 434.98) and 396.93, 412.31, 444.55 on 32 (median 412.31). Corrected to real time with the clock of their session (× 1.01975 to × 1.02144), the medians are 444.6 to 445.3 frames/s for PyTorch and 321.6 to 322.2 for ONNX Runtime on all cores, 79.54 to 79.67 and 101.3 to 101.5 on one thread.

PyTorch's probabilities here are not the committed PyTorch ones, made on the M4 Max with the same PyTorch version: 242 of 300 differ, by 1.79e-7 at most (234, by 2.09e-7, at one thread); ONNX Runtime's differ from them on 264, by 1.79e-7 at most.

With the kernel the detection ran 11.8 times as fast on all cores (704.4 against 59.83 frames/s) and 15.0 times at one core (55.24 against 3.671), the medians farther apart than either set's spread. At one thread, PyTorch ran 78.00 frames/s and ONNX Runtime 99.34. In real time, across the two sessions' clocks, the AVX2 kernel ran 714.4 frames/s on all cores where PyTorch ran 444.6 to 445.3, and 56.02 at one core where PyTorch's single thread ran 79.54 to 79.67.

Layouts of the kernel tried on this machine, each against the kept one in 3 alternated runs on all cores, without the checks of the method above: the accumulators of the NEON kernel's layout (the 4 columns of two rows of a panel in each vector, each column of `a` spread by two `VPERMPS`) ran 600.7 to 605.0 frames/s where the kept layout (the 4 rows of two panels for one column) ran 667.8 to 716.2; the kept layout with its loop unrolled over two terms ran 713.6 to 724.3 frames/s against 700.8 to 718.0, and 62.28 against 62.20 at one core (one run each): no gain beyond the runs' spread, not kept. Those binaries were built with Go 1.26.5, before the module moved to Go 1.27. The trial ran in another session than the table's, which differs from it in the toolchain (Go 1.26.5 against 1.27.4), in the number of runs (3 on all cores and one at one core, against 5 and 3), in the checks of other processes (none, against those of the method above) and in the clock (no ratio of its clock to real time was measured, where the table's session and the references' have theirs). Its one-core run of the kept layout, 62.20 frames/s, is 12.6% above the table's 55.24 for the same kernel; that difference was not investigated. The table's figures are the ones the ratios above and the other documents rest on.

### AVX-512, AMD Ryzen 9 9950X3D

Measured on 2026-12-06:

- **Machine:** the AMD Ryzen 9 9950X3D of [Setup](#setup), the machine of the AVX2 measurements above (a Zen 5), under WSL2, Go 1.27.4 (linux/amd64, `GOAMD64` v1), normal priority. The AVX-512 kernel has run on this machine alone: under WSL2 for everything here, and under Windows 10.0.26300 itself for its tests (the bits, the kernel against `kernelGo`, its slices), which were not timed.
- **What is timed:** `BenchmarkDetect`, as for the M4 Max above.
- **Method:** one test binary, built from the tree holding the AVX-512 kernel, run as it is (the AVX-512 kernel, `Kernel()` answering `AVX512`) and with `GODEBUG=cpu.avx512f=off` (the AVX2 kernel, `Kernel()` answering `AVX2`, as `TestWithoutAVX512` checked then); one warm-up run of each discarded, then 5 runs of each, alternated, on all cores, and 3 of each at one core (`GOMAXPROCS=1`). `ps -eo pcpu,pid,comm` just before and just after each run, a run with another process above 50% of one CPU at either point to be discarded: none was, the highest other process at 0.5%. Nothing else was run during the timed runs (09:30 to 09:45 local time). The Go code alone was not measured again: its figures are those of the AVX2 table above.
- **The clock:** the figures are those the benchmark printed, with the monotonic clock. The `date` command around each run gave the same durations, 12 to 17 ms longer (the start of the process): under WSL2 it reads the same Linux clock, and does not correct it. Its ratio to real time was not measured in this session; in the sessions of the AVX2 measurements it ran 1.42% to 2.14% fast. The ratios between the two kernels, measured in the same session, do not depend on it.
- **Bits:** the committed ones with the AVX-512 kernel (`TestProbabilitiesSHA256`, `TestProbabilitiesSHA256AtEveryThreadCount`, `TestParityWithTorch`) and with the AVX2 kernel (the same tests, run with AVX512F masked by `TestWithoutAVX512`).

| Engine | Frames/s, all cores (median of 5) | max − min | Frames/s, one core (median of 3) | max − min | Bits of the fixture's probabilities |
|---|---|---|---|---|---|
| Go code with the AVX-512 kernel | 794.3 | 11.0 | 73.16 | 0.10 | the committed ones |
| Go code with the AVX2 kernel (AVX512F masked) | 728.8 | 16.7 | 63.80 | 0.27 | the committed ones |

Runs, in order: all cores, the AVX-512 kernel 787.2, 796.3, 798.2, 788.9, 794.3, the AVX2 kernel 728.8, 738.5, 729.0, 721.8, 725.0; one core, the AVX-512 kernel 73.23, 73.16, 73.13, the AVX2 kernel 64.06, 63.79, 63.80. The warm-up runs, discarded: 788.0 and 720.7 on all cores, 73.64 and 63.92 at one core. Durations by `date`, all cores: 3.774 to 3.827 s a run with the AVX-512 kernel, 4.078 to 4.172 s with the AVX2 kernel; one core, 40.983 to 41.039 s and 46.842 to 47.040 s.

With the AVX-512 kernel the detection ran 1.09 times as fast as with the AVX2 kernel on all cores (794.3 against 728.8 frames/s) and 1.15 times at one core (73.16 against 63.80), the medians farther apart than either set's spread. The AVX2 kernel ran 728.8 frames/s on all cores here and 704.4 in the table above, 63.80 at one core here and 55.24 there: another session, another binary (the Go code around the kernel unchanged), and at one core the thread may land on either of the CPU's two groups of cores, which alternating the runs does not control; those differences were not investigated. The figures of each table are compared within it.

The layout timed is the first one written (each 16-lane accumulator holding the 4 rows of the 4 panels of a group for one column). Before the table, a gate of 3 alternated runs on all cores with a binary built before the tests and comments of this change were finished, the kernel's source the same, under the same checks, gave 788.4, 781.0, 802.6 frames/s against 728.3, 741.3, 733.0 with AVX512F masked (warm-ups 796.7 and 727.0, discarded). Other layouts (the 4 columns of a panel in each vector, two groups per iteration, `pb` held in registers instead of broadcast from memory, as the kernel timed does with `VBROADCASTSS`) were not tried.

The speed is this CPU's alone, measured on the AMD Ryzen 9 9950X3D. On other CPUs that have AVX-512 the kernel's speed against the AVX2 kernel is not measured: it may be no faster there than the AVX2 kernel, or slower.

### Fused multiply-adds, on both machines

The kernels round every product by a multiplication before an addition adds it, and never fuse the two, so that every platform computes the same bits ([TransNetV2](MANUAL.md#transnetv2) says where each kernel runs). What fusing them would have given, in speed and in bits, was measured once on each machine, in variants that were removed and are in no commit: the NEON kernel with its 16 multiply-and-add pairs replaced by as many fused multiply-adds (`FMLA` by element), on a tree whose kernel differed from the one committed since in its k = 0 path and in writing those multiplications through a macro rather than as the encodings themselves, the macro expanding to the very same instructions, so the loop timed and the bits it computes are the committed kernel's; and the AVX2 kernel with each of its 8 `VMULPS` and `VADDPS` pairs replaced by one `VFMADD231PS`, in the kernel's whole groups of 4 panels only, the panels left over still going to the Go code.

**arm64** (2026-12-04, the Apple M4 Max of the NEON measurements above): `BenchmarkDetect` as above, on all cores, one warm-up run of each discarded, then 5 runs of each, alternated. Each run waited until no other process was above 50% of one CPU before it started, and none was discarded; the method of the NEON measurements above is stricter, checking just before and just after each run and running it again if it was not quiet.

| Kernel | Frames/s, all cores (runs in order) | Median | max − min |
|---|---|---|---|
| Unfused, that tree's kernel | 338.7, 380.7, 362.3, 357.1, 354.4 | 357.1 | 42.0 |
| Fused (`FMLA`) | 592.2, 556.8, 529.3, 534.2, 572.4 | 556.8 | 62.9 |

The warm-up runs, discarded: 371.2 unfused, 530.2 fused. Fused, the detection ran **1.56 times as fast** (556.8 against 357.1 frames/s), the medians farther apart than either set's spread. One core was not measured with the fused variant.

**amd64** (2026-12-05, the AMD Ryzen 9 9950X3D of [Setup](#setup)): `BenchmarkDetect` as above, on all cores, one warm-up run of each, then 5 runs of each, alternated, no run discarded.

| Kernel | Frames/s, all cores (runs in order) | Median | max − min |
|---|---|---|---|
| Unfused, as committed | 706.2, 703.4, 707.8, 700.4, 707.2 | 706.2 | 7.4 |
| Fused (`VFMADD231PS`) | 797.1, 800.9, 789.8, 786.2, 796.6 | 796.6 | 14.7 |

The warm-up runs, discarded: 641.5 unfused, 790.4 fused. Fused, the detection ran **1.128 times as fast** (796.6 against 706.2 frames/s), the medians farther apart than either set's spread; one core was not measured here either. These are the figures the benchmark printed, with the monotonic clock, which runs fast under WSL2 on this machine: measured against the Windows clock that day as the AVX2 measurements above describe, at the two ends of their timed session, it ran 1.01424 and 1.01421 times as fast (±0.0019), and whether these runs fell between those two readings is not recorded. Corrected to real time by that factor, the medians are 716.2 and 807.9 frames/s, and the ratio between them is unchanged.

**What it costs in bits**, the same counts from both experiments, on the synthetic fixture of the tests at its ten lengths, the probabilities read back as float32:

- On the full fixture of 300 frames, 255 of the 300 probabilities differ from the committed ones, by at most 1.64e-7; over the ten lengths, by at most 2.98e-7, reached at 50 frames.
- No 4-decimal score differs at any length, and the cuts at 0.3 with their scores and the cuts scoring 0.5 or more are the same at every length.
- The SHA-256 of the fused probabilities of the full fixture is `a006ded8b61ee4f610e6ca4d19e2b21381ffbbf07602d6a0232e27bea67414a5`, where the committed ones, which the tests pin, hash to `1e164b19fae59b4b8cdf4ed1fd22f0e74b14432fb1a72218a16caa975e7b3531`.
- Both experiments, on the two architectures, gave probabilities hashing to that same value, the arm64 ones computed again from the probabilities of that run and the amd64 ones as its run gave them, not computed again. The two variants never ran on one tree nor in one session, so what that says is that each of them agreed with the other on the fixture, not that a fused kernel was ever shown to give the same bits across architectures in one build.
- Against the fixture's PyTorch probabilities the fused ones are slightly farther than the committed ones, 2.68e-7 at 300 frames against 2.24e-7, and both are within a millionth: the parity with PyTorch holds on either. What fusing breaks is the identity with the committed bits, and nothing else measured here: on arm64 the variant passed `TestParityWithTorch` and failed `TestProbabilitiesSHA256`.

The unfused figures above are not the rates published for the committed kernels earlier in this section. On the M4 Max the unfused kernel ran 357.1 frames/s where the NEON table gives 322.5 for the committed one, and the Go code of that same session 92.95 where that table gives 86.50: two different sets of runs, whose rates are the higher of the two throughout. The published figures were taken on an uncommitted kernel as well, so that is not what separates them, and the variant's tree differs from the committed kernel only outside the loop timed (above): what is left is the session. On the Ryzen the unfused kernel ran 706.2 against the 704.4 of the AVX2 table, inside that table's spread. Each experiment compares a fused kernel with its own unfused kernel in its own session: not with the other machine's, and not with the published rates.

Limits: two variants, each run once, on one machine each and on all cores only, neither kept nor committed. The bit figures are the fixture's: nothing says what fusing would do to the cuts of real content. The amd64 rates carry the clock of their session, measured there; the arm64 rates were not checked against another clock, as the NEON measurements above were not.

## TransNetV2's threads

sptenc's child process gives the network one thread per physical core (`transnetv2.DetectConfig.Threads` from `cores.Physical`), unless `GOMAXPROCS` is set (see [TransNetV2](MANUAL.md#transnetv2)). Measured on two machines, one source on each: the table of the two is at the end of this section, with the second machine's runs and the notes. The runs that follow are the first machine's, the AMD Ryzen 9 9950X3D of [Setup](#setup), the machine of the AVX2 and AVX-512 measurements above (16 cores, 32 logical CPUs, two per core: `lscpu` gives logical CPUs 2k and 2k+1 to core k), under WSL2, Go 1.27.4. The durations are those of the `date` command (or of the benchmark's own clock where said), the machine's clock, which runs about 2% fast against real time on this machine (see the AVX2 measurements above), not corrected: the ratios measured in one session do not depend on it. `ps -eo pcpu,pid,comm` listed the busiest processes, a run with another process above 50% of one CPU to be waited out or discarded: before each run of the network alone, and before and after each run with `Threads` and each detection; none was, the highest other process at 0.6%; for the detection by the child's `GOMAXPROCS`, the same listing was kept before each run, not checked against that rule. The CPU of a process is the sum of `ps -eLo pid,pcpu` over its threads, sampled 30 s into a run (every run of the detection by the child's `GOMAXPROCS`, the first timed run of each binary for the detection before and after): each thread's CPU time over its life, not over a moment, in percent of one CPU. This section names the amd64 kernel of those runs the AVX2 kernel, as it was named when they were measured: it was chosen on AVX2 until 2026-12-07, when the gate became AVX without one instruction of it changing, so its figures here are the AVX kernel's.

**The detection, by the child's `GOMAXPROCS`** (2026-12-06, at the commit running the network in a child process, before it had a number of threads of its own, the AVX2 kernel): `sptenc split -l --nvdec` on the anime episode of [Setup](#setup) (37,393 frames, decoded by NVDEC), the child's `GOMAXPROCS` inherited from sptenc's environment; one warm-up run at the default, then one run at each value from 32 down to 8, then the same values in reverse order. Every run gave 492 scenes.

| Child's `GOMAXPROCS` | Seconds (forward, reverse) | Frames/s (forward, reverse) | Child's CPU (forward, reverse) | ffmpeg's CPU (forward, reverse) |
|---|---|---|---|---|
| 32 (the default) | 85.90, 85.62 | 435.31, 436.71 | 1621%, 1600% | 225%, 227% |
| 28 | 81.75, 81.80 | 457.39, 457.12 | 1670%, 1632% | 254%, 254% |
| 24 | 76.99, 76.32 | 485.71, 489.94 | 1637%, 1691% | 283%, 284% |
| 20 | 69.82, 70.04 | 535.55, 533.90 | 1699%, 1652% | 326%, 326% |
| 16 | 70.86, 70.69 | 527.66, 528.96 | 1447%, 1447% | 328%, 331% |
| 12 | 81.32, 82.76 | 459.82, 451.81 | 1171%, 1122% | 273%, 269% |
| 8 | 104.53, 104.42 | 357.70, 358.08 | 768%, 763% | 201%, 199% |

In the same session ffmpeg's feed alone (the command of the detection, decoding and scaling the frames, its output written to `/dev/null`) ran 866.96 frames/s; beside `BenchmarkDetect` looping on all 32 logical CPUs, 233.38; beside it on `GOMAXPROCS=16`, 596.39 (one run each, the benchmark started 5 s before ffmpeg).

**The network alone, by its threads** (2026-12-06, at the commit of the AVX-512 kernel, before the network had a number of threads of its own): `BenchmarkDetect` (3,000 frames, as above), one warm-up run discarded, then 5 rounds of four configurations in order: A, the default `GOMAXPROCS` (32); B, `GOMAXPROCS=16`; C, `GOMAXPROCS=16` with the process pinned to one logical CPU per core (`taskset`, CPUs 0, 2, …, 30); D, the default `GOMAXPROCS` pinned the same way. Run with the AVX-512 kernel, then with `GODEBUG=cpu.avx512f=off` (the AVX2 kernel). Frames per second as the benchmark printed them, its clock; the durations by `date` gave figures about 0.4% lower, in the same order.

| Configuration | AVX-512 kernel, runs | Median | max − min | Median / A | AVX2 kernel, runs | Median | max − min | Median / A |
|---|---|---|---|---|---|---|---|---|
| A, 32 threads | 787.3, 788.5, 775.6, 787.0, 785.4 | 787.0 | 12.9 | 1.000 | 724.9, 716.2, 720.8, 735.8, 715.8 | 720.8 | 20.0 | 1.000 |
| B, `GOMAXPROCS=16` | 720.7, 712.9, 724.4, 713.7, 690.1 | 713.7 | 34.3 | 0.907 | 656.2, 664.5, 644.5, 660.6, 649.5 | 656.2 | 20.0 | 0.910 |
| C, 16, one per core | 720.8, 712.2, 726.0, 698.8, 712.5 | 712.5 | 27.2 | 0.905 | 651.4, 656.9, 652.8, 657.8, 643.0 | 652.8 | 14.8 | 0.906 |
| D, 32, pinned to 16 CPUs | 715.7, 704.3, 711.1, 678.2, 705.2 | 705.2 | 37.5 | 0.896 | 646.8, 646.6, 645.8, 651.4, 654.1 | 646.8 | 8.3 | 0.897 |

A was the highest of the four in each of the 5 rounds, with either kernel. One run at each other `GOMAXPROCS`, unpinned: with the AVX-512 kernel 479.0 frames/s at 8, 628.1 at 12, 741.8 at 20, 776.3 at 24, 791.2 at 28; with the AVX2 kernel 436.2, 573.2, 671.1, 697.6, 718.5.

**`Threads` against `GOMAXPROCS`** (2026-12-06, with `Threads`): `BenchmarkDetect` given `Threads` by the environment variable of its test file (`TRANSNETV2_BENCHMARK_THREADS`), the AVX-512 kernel, three configurations: A, `Threads` 0 at the default `GOMAXPROCS` (32); B, `Threads` 16 at the default `GOMAXPROCS`; C, `Threads` 0 with `GOMAXPROCS=16`. One warm-up run of each discarded (804.8, 725.6, 717.8), then 5 rounds of A, B, C. Frames per second as the benchmark printed them; durations by `date`, 3.76 to 3.92 s a run for A, 4.10 to 4.37 s for B, 4.12 to 4.27 s for C.

| Configuration | Runs | Median | max − min | Median / A |
|---|---|---|---|---|
| A, `Threads` 0, 32 | 768.3, 779.1, 800.8, 788.8, 793.4 | 788.8 | 32.5 | 1.000 |
| B, `Threads` 16 | 689.5, 711.0, 710.3, 713.5, 735.5 | 711.0 | 46.0 | 0.901 |
| C, `GOMAXPROCS=16` | 705.8, 731.3, 717.4, 717.2, 729.1 | 717.4 | 25.5 | 0.909 |

B and C are within each other's spread: 16 goroutines on 32 threads of the runtime ran as 16 threads.

**The detection, before and after** (2026-12-06): `sptenc split -l --nvdec` on the episode, as above, by a binary built from the commit before `Threads` (the child on the default `GOMAXPROCS`, 32) and by one with it (the child on `Threads` 16, `GOMAXPROCS` not set), both with the AVX-512 kernel; one warm-up run of each, then 3 runs of each, alternated. Every run gave 492 scenes, and the outputs, without their first line (live progress disabled) and the line giving the detection's duration, are byte for byte the same (`cmp`), the scores included.

| Binary | Seconds, runs | Median | Frames/s (median) | Child's CPU | ffmpeg's CPU | Child's threads |
|---|---|---|---|---|---|---|
| Before, 32 | 79.140, 79.292, 81.687 | 79.292 | 471.6 | 1554% | 242% | 37 |
| After, 16 | 63.691, 64.575, 65.441 | 64.575 | 579.1 | 1464% | 376% | 23 |

Warm-up runs: 78.624 s and 63.454 s. The CPU and thread counts are those of the first timed run of each; sptenc's own process was at 5.5% and 5.6%. With one thread per physical core the detection took 0.814 times as long (579.1 against 471.6 frames/s, 1.23 times as fast), the medians farther apart than either set's spread.

**The two machines.** Every cell is one machine's own measurement, made in its own session:

| Machine | Logical CPUs per core | Physical cores, the rule's count | Counts measured | Fastest count measured | The rule's count against the fastest | The rule's count against one thread per logical CPU |
|---|---|---|---|---|---|---|
| The AMD Ryzen 9 9950X3D of [Setup](#setup), the runs above | 2 | 16 | 8 to 32, every fourth count | 20 | slower, within 2% | 21% faster with the AVX2 kernel, 23% with the AVX-512 kernel |
| The Apple M4 Max of [VideoToolbox](#videotoolbox), 10 performance and 4 efficiency cores | 1 | 14 | 4 to 14, every second count | 14, the rule's count | it was the fastest | the same count: 14 cores, 14 logical CPUs |

No column of that table compares the two machines' speed, and the table carries no figure that could: they were measured on a different source, a different frame count, a different decoder, a different kernel and two clock bases, the first machine's about 2% fast and uncorrected, so a number of seconds or of frames per second read from one row against the other would mean nothing. The counts above the second machine's 14 cores — 16, 20 and 28 — were run there in a second session, six rounds of each, and that session separated none of them from the rule's count: its paired standard error against that count, 2.04% at 16, 3.91% at 20 and 4.58% at 28, is larger than the whole span of the four medians, 0.86 s, about 1.6% of the smallest of them, so it shows no count to win. The counts in that machine's row, and the runs below this table, are this section's own session, and none of the second session's figures is among them.

**The detection on the Apple M4 Max** (2026-12-08): `sptenc split --list-scenes --debug` on the clip below, the count given by `GOMAXPROCS` in sptenc's environment, which the child's own count follows; every run set it, 14 included, 14 being the count the rule gives on this machine without it, read there by `cores.Physical` on 2026-12-06 and by no run of this session.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), 14 logical CPUs (10 performance and 4 efficiency cores: the two counts were read here, their kinds come from [NEON, Apple M4 Max](#neon-apple-m4-max), which describes the same machine), read on the day of these runs as macOS 27.2.1 (build 26B131), Homebrew ffmpeg and ffprobe 9.1 and go1.27.4, darwin/arm64. sptenc built from commit `af0b613`, whose tree held three untracked files and no modified tracked one: its version prints `v0.1.1-0.20261208055313-af0b6130472c+dirty`, and it names the NEON assembly kernel.
- **Content:** 12,000 frames cut by stream copy, 20 minutes in, from the live-action film of [Scene detectors per shot](#scene-detectors-per-shot), an 8-bit 1080p H.264 Blu-ray remux at 24000/1001 fps: 1.55 GiB of video alone for those frames, about 26 Mbit/s, so that the decoding and scaling competing with the network are a real content's. The runs above decode a 1080p anime episode by NVDEC, on the GPU of the first machine.
- **The decoder of these runs is named nowhere:** the feed's ffmpeg command, which `--debug` prints in every run, carries no hardware decoding flag and no choice of decoder, and the runs ran at ffmpeg's warning level, so no log of them names one.
- **What is timed:** the whole command, by the shell's realtime clock around it, never a duration sptenc prints. Frames per second is 12,000 over those seconds, the 12,000 counted once outside every timed window (ffmpeg's null muxer).
- **Mean parallelism** is read per process from `ps -A -o pid=,cputime=,args=` sampled every 2 s, the form of every run after the first two timed ones: the cumulative CPU time of the last sample less that of the first, over the time between them, which is exact arithmetic on a counter.
- **Method:** one warm-up run at 14 threads, discarded, then rounds of the six counts in the order 14, 12, 10, 8, 6, 4, never two runs of one count in a row, so that a drift over the session falls on every count. 28 timed runs: 5 each at 14, 12, 10 and 8 and 4 each at 6 and 4 (5 × 4 + 4 × 2), four whole rounds and a fifth that the loop stopped after the count 8, on the deadline it was given. Every run exited 0, the child's line said the count asked for, and the scene lists of all 29 runs, the 28 timed and the warm-up, are one file byte for byte: 175 scenes, 174 boundaries.
- **The machine was not idle:** other programs ran on it throughout, and no figure is given for that load. It was sampled once before each run, with `ps`'s `%cpu`, Darwin's decaying average over up to a minute: not what the load was while it ran, nor anything of what began inside it. The figures below therefore carry a disturbance of unknown size.

| Threads | Timed runs | Wall seconds, median | Wall seconds, min and max | Frames/s, median | Child's mean parallelism, median | ffmpeg's mean parallelism, median |
|---|---|---|---|---|---|---|
| 14, the rule's count | 5 | 46.19 | 44.06, 46.92 | 259.79 | 9.35 (4 runs) | 3.88 |
| 12 | 5 | 47.49 | 46.41, 48.20 | 252.68 | 8.95 (4 runs) | 3.79 |
| 10 | 5 | 50.28 | 48.39, 51.10 | 238.66 | 8.20 | 3.75 (4 runs) |
| 8 | 5 | 54.16 | 51.87, 55.91 | 221.55 | 7.14 | 3.30 |
| 6 | 4 | 62.05 | 61.90, 63.73 | 193.38 | 5.77 | 2.74 |
| 4 | 4 | 85.07 | 84.55, 85.84 | 141.06 | 3.96 | 1.87 |

In each of the four whole rounds the six counts came out in that order, the rule's count fastest and 4 slowest, and the fifth round's four counts did too. The two fastest counts are 2.7% of the slower one's median apart and their ranges overlap (14's slowest run 46.92 s, 12's fastest 46.41 s): the rounds order them, 14 ahead of 12 in all five, and no margin beyond that order is claimed. The session grew faster as it went: the count 14 took 46.92 s in the first round and 44.06 s in the fifth, about 6% apart, and the count 10 ran 50.36, 50.28, 51.10, 48.39 and 48.45 s. That drift is larger than the gap between the two fastest counts, which is why the counts are read within a round and never across rounds.

ffmpeg's mean parallelism is highest at the highest count and falls with it, so no lower count bought the decode more of the machine. Wall time and mean parallelism are what these runs measure, and nothing else: no per-core instruction counts, no stall counters, no scheduler traces, nothing of the relay between ffmpeg and the child, and nothing of which cores the threads ran on. The reason the rule rests on — the second logical CPU of a core is worth more to ffmpeg than to the network — predicts that where a core has one logical CPU there is nothing to hand over and no lower count should win: that is how these runs came out, a prediction confirmed and not a mechanism observed here.

What the instruments leave open:

- A parallelism window is shorter than the run it describes: in the fastest run at 14 threads, 39.66 s for ffmpeg and 41.75 s for the child of 44.065 s of wall time, the samples beginning after a process starts and ending before it exits.
- One of the five ffmpeg figures at 10 threads is dropped as impossible, and the median of that count is the four valid runs': the last sample of that run caught ffmpeg already exited, its counter read as zero, so the difference came out negative, which a cumulative counter cannot be.
- The child's figure is missing for the first two timed runs, at 14 and at 12 threads: they sampled the process name alone, which is `sptenc` for the child as for its parent, so nothing matched the child. The sampler's script was changed after that second run, and from the third run on it read the whole command line.

What the counts leave open: nothing between the six measured, nothing below 4, nothing above 14; the discarded warm-up at 14 threads was faster than all five timed runs of that count (43.926 s against 44.065 s at best); and the counts 6 and 4 never ran in the fifth round, which holds the fastest run of three of the four counts it did run.

Read together: alone, the network runs about 10% faster on the 32 logical CPUs than on 16 threads, pinned one per core or not, with either kernel; with ffmpeg decoding beside it, the detection ran 21% faster with the child on 16 threads than on 32 (527.66 against 435.31 frames/s, the AVX2 kernel) and 23% faster with the AVX-512 kernel (579.1 against 471.6): the second logical CPU of each core is worth more to ffmpeg, whose CPU rose from 225% to 328% and from 242% to 376%, than to the network. 20 threads was the best measured on this machine (535.55 frames/s), within 2% of 16. On the machine with one logical CPU per core the rule's count was the fastest of the six measured there, every lower count slower in every round. Such a machine has no second logical CPU to hand to ffmpeg, so that outcome is the reason's prediction and not a measurement of it. Not measured: a source decoded in software (the episode decoded by ffmpeg in software ran 485.35 frames/s with the child on 32 threads, ffmpeg at 778%; not run on 16), another program using the CPU beside the detection as a condition of the run, and on the second machine the network alone by its thread count, the counts above its 14 cores having been run there in a second session that separated none of them from the rule's count.

## TransNetV2's input frames

The frames sptenc feeds the network (`ffmpeg.FeedFrames`) are converted to RGB and scaled to 48×27 by ffmpeg's default scaler, its default flags included, as TransNetV2's own frame extraction does them (see [TransNetV2](MANUAL.md#transnetv2)). Measured on 2026-12-06, whether the two give the same bytes and how far that default conversion is from the exact one.

- **Machine:** the AMD Ryzen 9 9950X3D of [Setup](#setup), under WSL2, ffmpeg n9.0.2-22-g46d8f462ee-20261001 (a static build), every input decoded in software.
- **The feed's command**, as `FeedFrames` builds it without a hardware decoder: `ffmpeg -hide_banner -nostats -loglevel level+warning -reinit_filter 0 -i FILE -map 0:v:0 -fps_mode passthrough -f rawvideo -pix_fmt rgb24 -s 48x27 pipe:1`. Its output through `FeedFrames` itself has the same SHA-256 as through the command, on the colour clips and the three ramps below.
- **The official extraction's command:** TransNetV2's `inference/transnetv2.py` (commit `85cef72`), `ffmpeg.input(video_fn).output("pipe:", format="rawvideo", pix_fmt="rgb24", s="48x27")`, which ffmpeg-python runs as `ffmpeg -i FILE -f rawvideo -pix_fmt rgb24 -s 48x27 pipe:`; run with `-hide_banner -nostats -v error` added.
- **The clips**, 8-bit, each with what ffprobe reads it declares:
  - Three grey ramps, 320×240 at 24 fps, 220 frames, frame N holding Y = 16 + N and U = V = 128 on every pixel: `-f lavfi -i color=c=black:size=320x240:rate=24 -frames:v 220 -vf "format=PIXFMT,geq=lum=16+N:cb=128:cr=128,setparams=range=tv:colorspace=bt709:color_primaries=bt709:color_trc=bt709" -c:v ffv1` with the file labels `-color_primaries bt709 -color_trc bt709 -colorspace bt709 -color_range tv`, PIXFMT `yuv420p`, `yuv422p` and `yuv444p`. Each decoded back to its pixel format: the codes written on all 220 frames. They declare the limited range and BT.709's matrix, primaries and transfer.
  - The colour clip of `TestFeedFramesPixels`: 320×240 at 24 fps, 38 frames of flat colours (red 7, green 7, blue 12, grey 12), yuv420p planes of BT.709's limited range codes written as raw video (red 63/102/240, green 173/42/26, blue 32/240/118, grey 126/128/128), encoded to FFV1 with `setparams=range=tv:colorspace=bt709` on the frames; decoded back, the planes written. It declares the limited range and BT.709's matrix, no primaries nor transfer.
  - The colour clip that test made before: the same colours converted from RGB by ffmpeg (`scale=out_color_matrix=bt709:out_range=tv,format=yuv420p`), FFV1, which stored red as Y 62, U 102 (103 on 320 of its 19,200 chroma samples), V 239. It declares what the clip above declares.
  - A clip with motion and colour: `testsrc2=size=1280x720:rate=24:duration=10` (240 frames) in `yuv420p`, encoded by libx264 (`-crf 18`, given `-color_primaries bt709 -color_trc bt709 -colorspace bt709`), which declares the limited range and BT.709's matrix, no primaries nor transfer, and by FFV1, given no colour option, which declares the limited range and no matrix, primaries nor transfer.

**The feed against the official extraction:**

| Clip | Frames | SHA-256 of the feed's bytes | Official extraction |
|---|---|---|---|
| Grey ramp, 4:2:0 | 220 | `1c8ccf06…` | the same bytes |
| Grey ramp, 4:2:2 | 220 | `1c8ccf06…` (the 4:2:0 ramp's) | the same bytes |
| Grey ramp, 4:4:4 | 220 | `61eb6b76…` | the same bytes |
| Colours, codes written | 38 | `271c37d6…` | the same bytes |
| Colours, converted from RGB | 38 | `66c133d6…` | the same bytes |
| `testsrc2`, H.264 | 240 | `1a32fe9a…` | the same bytes |
| `testsrc2`, FFV1 | 240 | `97dc8127…` | the same bytes |

**Against the exact conversion.** For a grey of luma Y with neutral chroma the exact conversion is round((Y − 16) · 255 / 219). Every pixel of every frame of the ramps came out as one grey, R = G = B. Number of the 220 luma values at each difference from the exact one:

| Ramp | Default (the feed, the official extraction) | With `-sws_flags bicubic+full_chroma_int` |
|---|---|---|
| 4:2:0 | −2 on 170, −1 on 49, 0 on 1 (16 as 0, 126 as 126, 235 as 253) | 0 on 220 |
| 4:2:2 | −2 on 170, −1 on 49, 0 on 1 (the 4:2:0 ramp's bytes) | 0 on 220 |
| 4:4:4 | 0 on 220 (the bytes of `full_chroma_int`) | 0 on 220 |

The colours, every pixel of each part one triple:

| Clip | Default | With `full_chroma_int` |
|---|---|---|
| Codes written | red 253,0,0; green 0,254,0; blue 0,0,253; grey 126 | red 255,1,0; green 0,255,1; blue 1,0,255; grey 128 |
| Converted from RGB | red 250,0,0; green 0,252,0; blue 0,0,251; grey 126 | red 253,0,0; green 1,254,0; blue 1,0,253 and 1,0,254; grey 128 |

With the codes written, the default is 2 codes at most from the colours the codes were computed from, `full_chroma_int` 1. The 5 codes of red on the clip converted from RGB add the clip's codes, 1 below BT.709's on Y and V, to the default's offset.

**Where the offset comes from.** For 4:2:0 and 4:2:2 inputs scaled to `rgb24`, libswscale outputs through lookup tables whose limited range luma offset is `yoffs = (fullRange ? 384 : 326) + YUVRGB_TABLE_LUMA_HEADROOM` (line 749 of `libswscale/yuv2rgb.c` in ffmpeg's n9.0.2 source, where it was read), about 1.78 codes below the exact one before rounding. A replay of those tables in Python (`ff_yuv2rgb_c_init_tables` and the lookup of `yuv2rgb_X_c_template`, BT.709's coefficient) gives the feed's bytes on all 220 values of the 4:2:0 and of the 4:2:2 ramp. Read and replayed, not traced in ffmpeg.

**`full_chroma_int` is not adopted.** It gives the exact ramps, but other bytes than the official extraction's, which the network was validated on: adopting it would need the detection measured again.

Not measured: hardware decoding, 10-bit and full range sources, other ffmpeg versions and builds, another machine (darwin/arm64 included), and the official extraction on a source whose timestamps do not fill the timeline (it leaves ffmpeg free to drop or repeat frames, the feed passes every frame through).

## TransNetV2's probabilities against PyTorch's

The tests hold sptenc's network to the probabilities of the PyTorch model it was ported from on a synthetic fixture (`TestParityWithTorch`, see [TransNetV2](MANUAL.md#transnetv2)). Measured on 2026-12-06, the same comparison on the frames of two whole real contents.

- **Contents:** the anime episode of [Setup](#setup), 37,393 frames, and the whole film of [Scene detectors per shot](#scene-detectors-per-shot), 163,248 frames: 200,641 frames in all.
- **Frames:** extracted once, on 2026-12-03 (the dates of the files), by the command of `ffmpeg.FeedFrames` without a hardware decoder (`ffmpeg -hide_banner -nostats -loglevel level+warning -reinit_filter 0 -i FILE -map 0:v:0 -fps_mode passthrough -f rawvideo -pix_fmt rgb24 -s 48x27`, run under `nice -n 19`), ffmpeg 9.1 (Homebrew), decoded in software, each content's frame count the one expected. PyTorch's script reads the frames from the file `<content>.rgb` of its working folder; no hash of that file was taken when PyTorch ran, but it was last written before PyTorch's probabilities were (2026-12-03, 15:02 against 15:07 for the episode, 15:07 against 15:24 for the film), and its SHA-256, taken from the same path for sptenc's first run (2026-12-03, 23:11), is that of the copy sptenc's network read on 2026-12-06.
- **sptenc's network:** `transnetv2.Detect` from commit `18635c8` (the package without uncommitted changes), the embedded weights, fed one frame per write, on its NEON kernel (`Kernel()` answering `NEON`), `GOMAXPROCS` at its default (14), normal priority.
- **PyTorch:** torch 2.15.0 on the CPU, seedvr2x's `TransNetV2` (`transnetv2_pytorch.py`), the sigmoid of its single-frame head, over the windows of seedvr2x's detector (100 frames every 50, the first and last frames repeated past the ends, positions 25 to 74 kept), 4 windows per forward pass, 10 threads; Python 3.13.18, numpy 2.5.5, safetensors 0.8.0. Its weights file has a SHA-256 beginning and ending as the embedded weights' do; the whole hash was not compared. One run per content, from the measurements of 2026-12-03.
- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), macOS 27.2.1, Go 1.27.4 (darwin/arm64). Other programs ran on the machine meanwhile: no timing is given.
- **Compared:** the 32 bits of each probability, the difference, the probability rounded to 4 decimals, and the cuts `transnetv2.Cuts` makes from each side, kept at a threshold by sptenc's rule (the 4-decimal score at or above it). Frames are numbered from 0. An independent script, reading both files, gave the same counts.

| | Episode | Film |
|---|---|---|
| Frames, PyTorch and sptenc | 37,393 and 37,393 | 163,248 and 163,248 |
| Probabilities whose 32 bits differ | 33,804 (90.40%) | 148,053 (90.69%) |
| Largest difference | 1.25e-6, frame 31732 (PyTorch 0.662932456, sptenc 0.662931204) | 5.66e-7, frame 138430 (PyTorch 0.465108722, sptenc 0.465109289) |
| Differences over 1e-6 | 1 | 0 |
| Mean absolute difference | 3.15e-9 | 3.63e-9 |
| Frames where PyTorch's probability and sptenc's lie on opposite sides of the floor of 0.3 | 0 | 0 |
| Cuts at 0.3, PyTorch and sptenc | 491 and 491, on the same frames | 1,884 and 1,884, on the same frames |
| Cuts at 0.5, PyTorch and sptenc | 418 and 418, on the same frames | 1,684 and 1,684, on the same frames |
| Probabilities whose 4-decimal rounding differs | 2 | 7 |
| Of them, scores of cuts | 1 (of 0.5 or more) | 3 (2 of 0.5 or more) |

Every probability whose 4-decimal rounding differs, with its distance to the rounding boundary between the two rounded values:

| Content | Frame | PyTorch | Rounded | sptenc | Rounded | PyTorch − boundary | sptenc − boundary | Score of a cut |
|---|---|---|---|---|---|---|---|---|
| Episode | 10406 | 0.860750079 | 0.8608 | 0.8607499 | 0.8607 | +7.92e-8 | −9.97e-8 | the cut on frame 10407 |
| Episode | 31343 | 0.0152499964 | 0.0152 | 0.0152500039 | 0.0153 | −3.55e-9 | +3.9e-9 | no |
| Film | 34497 | 0.0232500024 | 0.0233 | 0.0232499577 | 0.0232 | +2.41e-9 | −4.23e-8 | no |
| Film | 35595 | 0.673549831 | 0.6735 | 0.67355001 | 0.6736 | −1.69e-7 | +9.73e-9 | the cut on frame 35596 |
| Film | 43809 | 0.486850023 | 0.4869 | 0.486849964 | 0.4868 | +2.33e-8 | −3.63e-8 | the cut on frame 43810 |
| Film | 106891 | 0.00835000817 | 0.0084 | 0.00834997278 | 0.0083 | +8.17e-9 | −2.72e-8 | no |
| Film | 107321 | 0.0150499996 | 0.0150 | 0.015050007 | 0.0151 | −4.2e-10 | +7.03e-9 | no |
| Film | 147132 | 0.0157499891 | 0.0157 | 0.0157500114 | 0.0158 | −1.09e-8 | +1.14e-8 | no |
| Film | 154517 | 0.896650076 | 0.8967 | 0.896649957 | 0.8966 | +7.59e-8 | −4.33e-8 | the cut on frame 154518 |

PyTorch's probability lies within 1.7e-7 of the boundary in each of the nine: 1.69e-7 for the farthest (film, frame 35595), then 7.92e-8 and 7.59e-8, the other six within 2.4e-8. None of the four scores that differ makes a cut appear or disappear at 0.3 or at 0.5; a threshold set at exactly one of them keeps the cut with one side's probabilities and not with the other's (0.8608 keeps the episode's cut on frame 10407 with PyTorch's, not with sptenc's).

sptenc's probabilities are bit for bit those of a first run of the same comparison, its files dated 2026-12-03 23:19 (episode) and 2026-12-04 00:15 (film), before the NEON kernel was first committed (`a28d8c3`, 2026-12-04): the same SHA-256 on both contents, all 200,641 probabilities. Every figure above is that run's too, but the distances to the boundary, computed only now. The tree that first run was built from was not recorded, nor which code computed its probabilities.

What they do not settle:
- One machine and the NEON kernel only: the Go code without kernels (`transnetv2_nokernels`), amd64 (its kernels or the Go code) and linux and windows on arm64 were not compared on these frames.
- PyTorch run once per content, on the CPU of the same machine; whether it gives the same probabilities from one run to the next was checked on the episode only (twice, and 4 windows per forward pass against 1: the same). seedvr2x's revision and how torch was built were not recorded.
- The frames extracted once, on 2026-12-03, by ffmpeg 9.1 in software: the network is compared on them, not on frames the feed of `18635c8` extracts, nor on frames decoded by a hardware decoder.
- Two contents, both 8-bit 1080p H.264 Blu-ray remuxes at 24000/1001 fps.

## Children of a sptenc killed without notice

What becomes of the processes sptenc started when sptenc itself is killed without a chance to end them (see the package doc of [`childprocess`](childprocess/childprocess.go)). Three parts, each with its own machine, date, commands and run count: the Linux and Windows runs of 2026-12-09, which compare sptenc with a control built without the mechanism, and the darwin runs of 2026-12-15 and 2026-12-28, which have no control, `childprocess` doing nothing on darwin.

### Linux and Windows, 2026-12-09, once per case

- **Machine:** the AMD Ryzen 9 9950X3D of [Setup](#setup). Linux under WSL2 (kernel 6.6.87.2), ffmpeg n9.0.2-22-g46d8f462ee-20261001 (a static build). Windows 10.0.26300, the runs started from WSL2 through its interop, ffmpeg 9.0.1 (the full build of gyan.dev, its version read afterwards from the same files, unchanged since August).
- **Builds:** sptenc with the change that added this section, before its last revision (below), built for each platform (`go build`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64` for Windows), and a control of each without the mechanism: on Linux the constructor setting no `Pdeathsig`, on Windows `main` setting up no job object.
- **Clips:** `testsrc2` at 320×240 and 24 fps, 900 s encoded by libx264 (21,600 frames), for the detection; 10 s of grey at 1280×720 and 25 fps (45,000 frames over 30 min) encoded by libx264 and looped 180 times by a stream copy (30 min, 45,000 frames), for the master.
- **Commands:** `sptenc split --list-scenes clip.mkv` (the TransNetV2 process and the feed's ffmpeg) and `sptenc master long.mkv out.mkv` (the FFV1 encode's ffmpeg), sptenc killed once its child had been listed for 3 s: `kill -9` on Linux, `Stop-Process -Force` (TerminateProcess) on Windows. The children listed while sptenc ran (`ps --ppid` on Linux with the start time of `/proc/<pid>/stat`; `Get-CimInstance Win32_Process` by parent PID on Windows, with the creation time), then each looked for again 5 s after the kill, by PID and start time.

| Platform | Command | Children listed | sptenc | Control |
|---|---|---|---|---|
| Linux | `split --list-scenes` | the TransNetV2 process, the feed's ffmpeg | both gone | both gone |
| Linux | `master` | the FFV1 encode's ffmpeg | gone | **still running**, killed by the script |
| Windows | `split --list-scenes` | the TransNetV2 process, the feed's ffmpeg | both gone | both gone |
| Windows | `master` | the FFV1 encode's ffmpeg | gone | **still running**, stopped by the script |

The detection's children end without the mechanism too: the feed's ffmpeg writes into a pipe sptenc no longer reads, and the TransNetV2 process reads from one nobody writes, unless it is scoring a window. ffmpeg encoding into a file has nothing to notice: it ran on alone. On Windows every process of the runs, the controls included, was in a job (`IsProcessInJob`): the one WSL2's interop starts it in, which ended nothing when the control's sptenc was stopped. Nothing was left running afterwards on either platform.

Also run, on Windows: `sptenc --debug split --list-scenes` on a clip of 20 s with the creation of the job forced to fail, which printed one line saying so and ended with status 0.

What they do not settle:
- One machine, one run per case, the Windows runs started through WSL2's interop and not from a Windows session of their own.
- Whether the TransNetV2 process was scoring a window when sptenc was killed was not observed: a process held inside a window is the case of `TestChildrenEndWithSptenc`, not of these runs.
- The builds predate the last revision of the change, in which the detection's child stopped setting itself up: on Linux that set-up does nothing, on Windows the child of these runs made a job of its own nested in sptenc's. The forced failure was run on the revised build.

### darwin/arm64, 2026-12-15, twice per case

On darwin `childprocess` does nothing (`childprocess/childprocess_other.go`), so there is no mechanism to compare a control against: these runs measure what a kill without notice leaves behind, and the three kinds of child measured end differently.

- **Machine:** the Apple M4 Max of [VideoToolbox](#videotoolbox), read on the day of these runs as macOS 27.2.1 (build 26B131), kernel `Darwin 27.2.0`, ffmpeg 9.1 (Homebrew), darwin/arm64. sptenc built from `313794d` with `CGO_ENABLED=0 go build -trimpath -ldflags=-s`, its version printing `v0.1.1-0.20261215102616-313794de6d5d (go1.27.4, darwin/arm64)`.
- **Clips:** 10 s of grey at 1280×720 and 25 fps encoded by libx264 and looped by a stream copy into 30 minutes (45,000 frames, as sptenc counted it), built here on the day as the first part's master clip was, by the same recipe, for `master` and `split --list-scenes`; and, for `encode`, the clip of [The counts through a hardware decoder](#the-counts-through-a-hardware-decoder), 1280×720 h264 at 24000/1001 of 1,440 frames and six scenes, which the `encode` cut into six FFV1 master segments of 240 frames, the first of them the segment its killed ffmpeg was encoding.
- **Commands:** `sptenc master long.mkv out.mkv`, `sptenc split --list-scenes long.mkv` and `sptenc encode --encoder libx265 --stats-cache-dir <scratch> --tmp-dir <scratch> clip.mkv out.mkv`, each killed with `kill -9` on the sptenc process alone once the child watched had run about 2 s. Two runs of each case. The children were listed with `ps -o pid,ppid,nice,state,etime,command`, by PID and command line, before the kill and again after it: at fixed delays up to 5 s in the first run of each case and in the master's second, and by a poll every 10 ms in the detection's second run and every 0.25 s in the encode's. "Gone" means `ps` printed no row for that PID. The master's and the detection's delays below are counted from the instant the kill was sent, the encode's from the instant sptenc was reaped; the two instants were 27 ms apart in the master's first run and 6.888 ms in the encode's run A, and were not recorded in the encode's run B, which is the one the delays below come from.

| Command | Child watched | After the kill | First found gone |
|---|---|---|---|
| `master` | the FFV1 encode's ffmpeg | **still encoding**, `ppid` 1, nice 19, state `RN` at every reading | not in the run left to go on: read still running at +30.168 s, then killed by hand |
| `split --list-scenes` | the feed's ffmpeg | gone | +0.033 s (poll every 10 ms) |
| `split --list-scenes` | the TransNetV2 process | gone | +0.379 s (poll every 10 ms) |
| `encode --encoder libx265` | the segment encode's ffmpeg | **ran its segment to the end**, `ppid` 1, nice 19, state `RN` at every reading | +7.784746 s, last seen alive at +7.496587 s (poll every 0.25 s) |

What the master's orphan wrote: 22,282,240 bytes at the kill and 73,138,176 bytes 5.039 s after it, 48.5 MiB while its parent did not exist; the second run 27,525,120 then 87,293,952 bytes, whose orphan the script killed at +5 s. The first run's was left on purpose: it was read still running 30.168 s after the kill with 197,132,288 bytes written, and the `kill -9` sent by hand then stopped it, the file settling at 197,394,432 bytes. So no run let a master's orphan end by itself, and how far it would have gone is arithmetic, not a measurement. Nothing of the step was left afterwards.

What the encode's orphan wrote: the whole encode of its segment, 4,127,337 bytes, 240 frames of a 240-frame segment, the same byte size in both runs, a sound HEVC file ffprobe reads as `hevc`, 1280×720, `yuv420p10le`, 10.010000 s. In run A it was the only descendant sptenc had at the instant of the kill, and the machine-wide listing of every ffmpeg, ffprobe, mkvpropedit and sptenc, made at each of that run's readings and once in run B, held that one process and nothing beside it while it lived, and nothing at all once it had ended; run B's 0.25 s polls read the orphan's PID alone. The run's working directory was left whole under its scratch `--tmp-dir`: the six FFV1 masters sptenc had announced as 122.41 MiB (128,352,511 bytes) and that encode beside them, where the same `encode` stopped by SIGINT or SIGTERM had removed that directory itself and left its scratch `--tmp-dir` empty (see [Stops and failures](cmd/sptenc/README.md#stops-and-failures)).

So an orphan runs until the work it holds is done: the encode's was one segment and it was over in under 8 s, the master's was 45,000 frames and had not ended at 30.168 s. The master's ffmpeg outlives the reader of its progress pipe because ffmpeg ignores SIGPIPE and writes its progress whether the write succeeds or not (read in its sources, not traced in these runs); the feed's ffmpeg, whose output *is* a pipe to sptenc, dies within one poll of the same loss.

What they do not settle:
- One machine, one macOS, one ffmpeg build, one kill signal (SIGKILL), two runs of each case, every child killed over at one moment of its own command.
- Three kinds of start were killed over and no others: a master's ffmpeg, the detection's two children and an encode's ffmpeg. A VMAF pass and a remux are in the next part, a frame count and mkvpropedit were not run, so "nothing else of the run survived" means nothing else was in flight.
- The `ps` readings are instants: between two of them nothing is known, and a delay is the first poll that found the process gone, so +0.033 s means somewhere in (0, 0.033] s. A process reparented to launchd and reaped by it cannot be told apart from one that never existed, and PID reuse inside 5 s was guarded against only by the command line read at each sighting.
- The two delays of the encode's orphan are a hand transcription: a locale bug of the driver truncated them in the run's own metadata file, and the corrected values come from the note beside it.
- Nothing timed: the machine was not verified idle, no run was alternated with another, and no figure here is a speed.
- A kill during an `encode` was run with `-C 1`, the default, so the one encode in flight is the whole of what survived; several workers encoding at once was not run.

### darwin/arm64, 2026-12-28, twice per case

The same question for the encodes of `hevc_videotoolbox`, a VMAF pass and a remux, on the M4 Max (see [Setup](#setup)). `kill -9` was sent to sptenc alone, and the processes were read about every 0.08 s, the delays counted from the end of sptenc. In every run one process survived, an ffmpeg, with `ppid` 1 and at nice 19 at every reading, and it ended by itself:

| Command, and when it was killed | Last seen alive after | What the orphan wrote |
|---|---|---|
| `encode -e hevc_videotoolbox`, a segment of 240 frames of 720p, as its first encode started | 0.49 and 0.49 s | the whole segment, 240 frames |
| The same, a segment of 480 frames of 4K, 2 s into its first encode | 16.50 and 14.96 s | the whole segment, 480 frames, 50 MB |
| `vmaf`, 1,440 frames of 720p, 2 s into the pass | 10.08 and 9.34 s | the whole report, 1,440 frames |
| `remux` of a film of 1,920 s, 0.3 s after its output appeared | 2.00 and 3.06 s | the whole output, 6,488,853,868 bytes, the size of an uninterrupted remux |

- **The output of a killed `remux`** is under its final name, and looks finished. The packets of one were compared with those of an uninterrupted remux: the same (one MD5 for all). The steps sptenc runs after ffmpeg are what it lacks: with an original of 480 s holding a cover, in one more run, the file left held the video, the two audio tracks, the two subtitle tracks and the font, and not the cover (1,622,211,738 bytes, against 1,622,217,022 uninterrupted).
- **The temporary directory** stayed in every run, with what it held: the masters (3.2 GB for the 4K segment), the VMAF report, the tracks read apart for the remux.

Not run: a frame count, mkvpropedit, the remux at the end of an `encode`, several encodes in flight.

## The processes sptenc starts: priorities, windows, signals

What the processes sptenc starts run at, show and leave when sptenc is asked to stop. A kill without notice is in the section above.

### Their priorities

- **darwin/arm64**, on 2026-12-06: the Apple M4 Max, synthetic clips, every process listed with `ps` each 65 to 100 ms.
  - Three detections (`split --list-scenes`): the TransNetV2 process and the feed's ffmpeg at nice 19 in every sample from the first (609 and 595 samples in the first detection), sptenc at 0.
  - Two encodes with `hevc_videotoolbox`: 148 long ffmpeg processes at 19, 10 of them seen at 0 in their first sample and at 19 in the next; 95 ffprobe processes and the 7 preflight probes of VMAF at 0; mkvpropedit's version check at 0 and its statistics run at 19 (started through a script writing its own nice value). A process shorter than a sample may not have been seen.
  - Under `nice -n 19`, `split --list-scenes` ended with status 0 and printed no failure of the priority call.
- **linux/amd64**, on 2026-12-09: a `libx265` encode listed once while it ran, its 68 threads at nice 19.
- **windows/amd64**, on 2026-12-09 (Windows 10.0.26300, the Ryzen 9 9950X3D): during a detection, sptenc in the Normal class and the TransNetV2 process in the Idle one. The class of ffmpeg and of mkvpropedit was not read.

### The console windows on Windows

On 2026-12-14, Windows 10.0.26300, Windows Terminal the default terminal. A machine whose default is the console host was not run.

- **A window per process.** A GUI program (built with `-H=windowsgui`) importing `ffmpeg` opened a Windows Terminal window at every `ffmpeg.CountFrames` of a 1080p clip of 2,160 frames, and none with the flag `CREATE_NO_WINDOW` `childprocess` gives every start (top-level windows listed every 20 ms, two runs each way).
- **What the flag costs:** `ffmpeg -version` in 29.5 ms with it, 22.0 to 22.2 ms without (medians of 40 alternated runs each way, twice).
- **The output of a child** given a handle of its parent's console is lost with the flag, its status still 0: `ffmpeg -version` writing to such a console left no text in it. Through a pipe it is whole.
- **Stopping.** `CTRL_C_EVENT` and `CTRL_BREAK_EVENT` sent to sptenc during the detection of `split --list-scenes`, during the master of `encode` (once each) and during its first `libx265` encode (three times each), with the flag and without: status 1, 11 to 32 ms after the event, and no process of sptenc left 10 ms after its end. `concurrency-check`, which handles no signal, interrupted during an encode: no ffmpeg left 1 s after its end, both ways. A key pressed in a terminal, and a console closed, were not run.
- **The results** did not change with the flag: the same lines from `split --list-scenes --debug`, the same MD5 of the video of an `encode` with `libx265`.

### The live progress and a stop in a Windows console

On 2026-12-27, sptenc `539470f` on Windows 10.0.26300, ffmpeg 9.1 (gyan.dev), the runs started from WSL2 through its interop. The console is a hidden one of 120 columns, held by the console host; Windows Terminal was not run. The source: 288 frames of a synthetic clip at 1280×720, 6 scenes.

- **The live progress:** `encode -e hevc_nvenc -C 2`, the console's text read back ten times during the run and once after it. The bars were refreshed in place, and none was left on the screen at the end; status 0.
- **Stops:** `CTRL_C_EVENT` and `CTRL_BREAK_EVENT` sent by a program during the detection, the master, the first `libx265` encode and the VMAF probe of the start, and `CTRL_C_EVENT` during a VMAF pass with `--debug`, once each. Status 1, 7 to 77 ms after the event, `Interrupted: interrupt signal received`, no output file, and no process of sptenc left 10 ms after its end. The temporary directory was emptied, or kept and said so with `--debug`. A key pressed in a terminal was not run.

### A run stopped by a signal

- **An encode**, on 2026-12-15: a built sptenc given a signal during its first `libx265` encode, SIGINT, SIGTERM and SIGQUIT on linux/amd64, SIGINT and SIGTERM on darwin/arm64 (the M4 Max, macOS 27.2.1, ffmpeg 9.1). Standard error held one line, `Interrupted: interrupt signal received` for SIGINT; status 1, no output file, the working directory removed. With `--debug` the error the run stopped on followed, and the directory was kept and said so. SIGQUIT was not run on darwin, nor a Ctrl+C typed in a terminal, which on Unix reaches the children too.
- **An encode with `hevc_videotoolbox` and a remux**, on 2026-12-28 on the M4 Max (see [Setup](#setup)), the signal sent to sptenc alone, eight runs: `encode -C 2` given SIGINT during its first encode, and SIGINT, then SIGTERM with `--debug`, during a VMAF pass and an encode; `remux` of a film of 1,920 s given SIGINT twice while it read the tracks apart, as its output appeared and 0.8 s later (1.7 GB written), and SIGTERM with `--debug`. Status 1, 5 to 79 ms after the signal, one line starting with `Interrupted:` (then the error the run stopped on, with `--debug`), no output file, and no process of sptenc left at the first reading, about 30 ms after its end. The temporary directory was removed, or kept and said so for the `encode` with `--debug`. An interruption while a cover is attached was not run.
- **A detection**, on darwin/arm64, one run each: SIGINT sent to the process group of sptenc, SIGINT and SIGTERM sent to sptenc alone. Status 1, the cancellation printed, and sptenc, the TransNetV2 process and ffmpeg gone when looked at 3 s later.

## Concurrent segments with a CPU encoder

Measured on 2026-09-22 on the first machine of [Setup](#setup), with a development build of v0.1.0 whose refusal of `-C` above 1 with a CPU encoder was taken out for these runs (sptenc dropped it in `16578f4`), VMAF v0. The record is a note made during the session; the raw files were not kept.

**The pipeline:** `encode` with `libx265` at preset slow, at 1080p, on 7 segments, a cold cache, at `-C` 1, 2 and 3, VMAF computed on the CPU, then with `libvmaf_cuda`. The content, the gate and the times themselves are not recorded. Frames encoded per second, against `-C 1`:

| VMAF | `-C 2` | `-C 3` |
|---|---|---|
| On the CPU | +26% | +31% |
| `libvmaf_cuda` | +36% | +46% |

The video stream had the same checksum (MD5) in every run. The search's wall clock time gained only 10 to 23%: on 7 segments, the segments started together can not learn from each other, which cost 5 to 7 more attempts, and the last segment ran alone.

**The encoders alone:** encodes run outside sptenc, 2 and 4 at a time, their total frames per second against one encode alone (the content, the length of the encodes and the command are not recorded):

| Encoder, picture size | 2 at a time | 4 at a time |
|---|---|---|
| `libx265` slow, 720p | +53% | +74% |
| `libx265` slow, 1080p | +45% | +60% |
| `libx265` slow, 2160p | +21% | not recorded; no more at 3 at a time |
| `libsvtav1` preset 3, 1080p | +34% | +58% |

`libsvtav1` at 2160p gave +42%, with 2 or with 4 encodes at a time: the note does not say.

**x265's threads:** x265 makes one thread per logical CPU, 32 on this machine. Given the 16 physical cores instead (`pools=16`), it wrote the same output, bit for bit, 10% slower (on which encode is not recorded).

### A score that does not fall as the QP rises

On 2026-12-29, on the first machine of [Setup](#setup), ffmpeg's master build `N-130592-g2f9b44c128-20261223`: `encode` of a pre-split directory of three segments of 48 frames, 640x360 at 24 fps, 8-bit H.264 (`libx264 -preset fast -crf 12`): `testsrc2`, `smptehdbars` (flat, still color bars) and `mandelbrot`. The default thresholds, an empty cache for each run, two runs of each, whose streams were the same (MD5). The QPs tried on the bars, in their order:

| Encoder | `-C` | QPs kept, by segment | Tried on the bars |
|---|---|---|---|
| `hevc_nvenc` | 1 | 35, **29**, 25 | 30, 17, 25, 26, 29 |
| | 3 | 35, **34**, 25 | 26, 39, 33, 36, 34, 35 |
| `libx265` | 1 | 38, 34, 29 | 32, 45, 33, 35, 34 |
| | 3 | 38, 34, 29 | 26, 39, 34, 37, 36, 35 |

At `-C 1` the bars start at QP 30, from what the first segment ended on; at `-C 3` the three start together, at 26. Run again at `-C 1` with the cache the first run left, `hevc_nvenc` started them at 32 and kept 34. On Windows, on the same machine, with other encodes of the same three pictures, `libx265` kept 38 and 34 on the bars, `hevc_d3d12va` 31 and 40, at `-C 1` and `-C 3`.

Fidelity of the bars at each QP, harmonic mean, the commands of `encode` run one QP at a time:

| QP | 24 | 25 | 26 | 27 | 28 | 29 | 30 | 31 | 32 | 33 | 34 | 35 | 36 | 37 | 38 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| `hevc_nvenc` | 98.29 | 93.82 | 96.52 | 95.93 | 95.93 | **94.01** | 90.83 | 93.83 | 95.27 | 95.27 | **93.56** | 90.36 | 90.52 | 91.24 | 91.24 |
| `libx265` | 94.06 | 98.52 | 97.97 | 98.79 | 95.21 | 97.64 | 98.48 | 96.07 | 93.14 | 93.36 | **96.18** | 89.39 | 87.74 | 92.76 | 91.86 |

With `hevc_nvenc`, 29 and 34 both pass 93 right below a QP that fails, and each search ended on one of them. The segment takes 3,840 bytes at the first and 3,650 at the second. On the 20 real segments measured, fidelity [never rose with the QP](core/README.md#qp-not-crf).

## VMAF scores from one run to the next

**v1 on the CPU**, on 2026-09-25 on the first machine (ffmpeg n9.0.2, libvmaf f85a8536), with a build of `e4420b3`, which moved sptenc to the v1 models: the same pair of files got the same scores, bit for bit, in repeated runs, with libvmaf on 1, 16 and 32 threads, and with 4 runs at once; `encode` at `-C 1` and `-C 2` kept the same QPs and wrote video streams of the same checksum (MD5). The files, the encoder and the number of runs are not recorded.

**`libvmaf_cuda`**, through sptenc v0.1.0's `--vmaf-cuda` (v0.6.1), on the RTX 5090 of the same machine:
- On 2026-09-25, 8 runs of `sptenc vmaf --vmaf-cuda` on one pair of 96 frames at 640×360: the minimum ranged from 89.48 to 92.96, the 5th percentile from 91.10 to 93.19, the harmonic mean from 94.44 to 94.63. Computed on the CPU, the same pair got the same scores in every run (92.998, 93.469 and 94.697). ffmpeg run alone with the same filter varied too (the harmonic mean within ±0.015), and more with the lower priority and the progress reporting sptenc ran it with.
- On 2026-09-22, the final VMAF of one encode, computed three times on the same files (which encode is not recorded), gave 90.9519, 90.9500 and 90.9509, and two searches of the episode with `hevc_nvenc`, at `-C 3` and `-C 6`, kept QP 29 and QP 28 for one of its segments.

## Hardware decoding against the software decode

On 2026-09-25, on the RTX 5090 of the first machine, ffmpeg 9.0.2: a clip of each codec decoded by NVDEC and by ffmpeg's software decoder, their frames compared.

- **The same frames:** H.264, HEVC, VP8, VP9, AV1 and VC-1, every frame identical, HEVC, VP9 and AV1 in 8 and 10 bits, AV1 with film grain as well. The VC-1 clips were conformance streams of ffmpeg's FATE suite; what the others were is not recorded.
- **Other frames:** MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG, every frame different, at a PSNR of 60 to 66 dB. Checked again on 2026-09-28: 61 to 76 dB, every frame different. ffmpeg's own inverse DCTs (`-idct simple` against `-idct int`) also gave different frames for these four.
- **Once these four were left to the CPU**, MPEG-1, MPEG-2, MPEG-4 and MJPEG masters matched a software decode frame for frame, through `encode` with `hevc_nvenc` and with pre-split MPEG-2 segments with `hevc_nvenc` and `av1_nvenc` as well.

**The film grain of AV1, again** on 2027-01-02, on the same GPU (driver 621.47), with 9.0.2 and ffmpeg's master build `N-130592-g2f9b44c128-20261223`: 48 frames at 1280x720 of `libsvtav1` (`film-grain=20`) and of `libaom-av1` (a denoise level of 30), in 8 and 10 bits. NVDEC gives the frames of the software decode, all of them, which are at 38.2 to 43.9 dB from the same ones without their grain. VA-API on an Intel GPU [draws another one](#the-film-grain-of-av1).

Not recorded, for the runs of 2026-09-25 and 2026-09-28: the length and size of the clips, and whether the PSNR was taken per frame or over a clip.

### Pictures NVDEC does not decode

On 2026-12-29, on the same GPU (driver 621.47), ffmpeg's master build `N-130592-g2f9b44c128-20261223`: short clips of `testsrc2` at 320x192 in every chroma format and depth their encoder writes, decoded in software and with `-hwaccel cuda`, the decoded pictures compared by their MD5, the status of ffmpeg beside.

| Codec | The pictures of the software decode | Others |
|---|---|---|
| H.264 (`libx264`) | 4:2:0 and 4:2:2 in 8 and 10 bits, interlaced, lossless. 4:4:4 and RGB as well, after `Hardware is lacking required capabilities`: ffmpeg decodes them in software | **4:0:0 in 8 and 10 bits, Matroska and MPEG-TS: other pictures, status 0, no message** |
| HEVC (`libx265`) | 4:0:0 (in software), 4:2:0, 4:2:2 and 4:4:4 in 8, 10 and 12 bits, RGB | none |
| VP9 (`libvpx-vp9`) | 4:2:0 in 8, 10 and 12 bits; 4:2:2, 4:4:0, 4:4:4 and RGB (in software) | none |
| AV1 (`libaom-av1`) | 4:2:0 and 4:0:0 in 8 and 10 bits | 12 bits, 4:2:2 and 4:4:4: no picture, status 69, `Your platform doesn't support hardware accelerated AV1 decoding` |

ffprobe describes the 4:0:0 H.264 as 4:2:0 (`yuvj420p`, `yuv420p10le`, profile High): of all it prints, the parameter sets alone differ.

**What the wrong pictures cost.** Two segments of 24 frames at 640x360 (`testsrc2`, `mandelbrot`), limited range gray in 4:0:0 H.264, in a pre-split directory, a harmonic mean of 90. `hevc_nvenc`, which decodes with NVDEC, kept QP 51, its highest, on both, scoring 95.95, the reference being decoded as wrongly; decoded in software, QP 36 and 28. `av1_nvenc` kept 255, scoring 100, then 128 and 186. The same two in one file, `split --list-scenes --nvdec` found no cut, where the software decode finds the one there is, at 0.9874.

**D3D12VA**, on the same GPU under Windows, with ffmpeg 9.1, gave the luma of the software decode on six clips of 8-bit 4:0:0 H.264, every sample. It fails on monochrome AV1. VA-API on an Intel GPU does the same ([its decoding](#what-va-api-decodes)); VideoToolbox was not run.

### What the NVENC functions upload

The same day, GPU and ffmpeg, then ffmpeg n9.0.2-22-g46d8f462ee-20261001: every software pixel format ffmpeg lists, one picture through `format=X,hwupload,scale_cuda=format=p010le`.

- **The master build** takes 21: 4:2:0, 4:2:2 and 4:4:4 in 8 and 10 bits, 4:4:4 in 16 and, padded to 16, in 10 and 12, the semi-planar layouts of 4:2:0 and 4:2:2 up to 16 bits, and four 8-bit RGB ones (`rgb0`, `bgr0`, `rgba`, `bgra`). The others fail, `yuvj420p`, gray, planar 12 bits and alpha channels among them.
- **ffmpeg 9.0.2** takes many more, which it converts itself before the upload, not to a format it is told. It refuses 8-bit gray, alpha channels and the four RGB ones. sptenc uploads as they are the 17 both take.

Encodes of 12 frames of `testsrc2` at 320x192 through the two functions, `hevc_nvenc` at QP 4 and `av1_nvenc` at 10, preset p1, 26 kinds of input, compared with the input converted by ffmpeg to 10-bit 4:2:0 in the range the encode declares. Mean difference of the samples, in codes of 1023:

| Input | Luma | Chroma |
|---|---|---|
| Decoded by NVDEC, with color (H.264, HEVC in 10 and 12 bits) | 0.31 to 0.69 | 0.44 to 0.78 |
| Decoded by NVDEC, monochrome AV1 | 0.15 to 0.18 | 0.00 in 10 bits, 2.00 in 8 |
| Uploaded as it is, 4:2:0 | 0.14 to 0.18 | 0.25 to 0.27 |
| Uploaded as it is, 4:2:2, then 4:4:4 | 0.14 to 0.19 | 1.39 to 1.45, then 2.97 and 2.98 |
| Converted on the CPU, with color (12 bits, alpha channels) | 0.14 to 0.18 | 0.25 to 0.44 |
| Converted on the CPU, gray | 0.14 to 0.40 | 0.00 |
| Converted on the CPU, from `yuvj420p` (MJPEG, H.264 without chroma) | 1.54 to 1.59 | 0.49 to 0.72, 0.00 without chroma |

Full range gray comes out in limited range when it is converted on the CPU, and stays in full range when NVDEC decodes it (AV1): the levels are right both ways, for what each declares. The 10-bit H.264 without chroma, which ffmpeg describes as `yuv420p10le`, is uploaded as it is: 0.29 and 0.30 in luma, 0.00 in chroma.

### Hardware decoded inputs of a VMAF pass

A hardware decoder hands its pictures in a layout of its own (`p010le`, `nv12`), which libvmaf does not take. Left to ffmpeg, that input is converted into the format of the other one. The final VMAF of `hevc_nvenc` encodes decoded by NVDEC, before sptenc repacked them into the format of a software decode, against the passes of the search:

| Source | What was compared | Fidelity, per frame | Banding added, mean, NVDEC | Software |
|---|---|---|---|---|
| 8-bit 4:2:0 | the encodes reduced to 8 bits | within 0.03 of the search | 0.68 | 0.46 |
| 4:4:4, full range | the encodes brought to 4:4:4 and full range | up to 1.61 from the search | 0.67 | 0.18 |

Repacked, the final VMAF equals the search frame by frame. The clips and the date are not recorded.

**With VideoToolbox**, on 2026-12-28 on the M4 Max (see [Setup](#setup)), a clip of 1,440 frames of 720p, 8-bit H.264, six scenes, one run each:
- **`vmaf` of a 10-bit `hevc_videotoolbox` output against the clip**, both decoded in software, then both by VideoToolbox (`--videotoolbox-dec`): 1,440 frames counted in each file both ways, and the 20 metrics of each of the 1,440 frames the same (fidelity: harmonic mean 95.121575).
- **`encode -e libx265` of the clip**, without the option and with it: the same QPs in as many attempts on the six segments, the 28 VMAF reports the same, the same video stream (MD5). The FFV1 segments were decoded in software both ways, the encodes and the clip by VideoToolbox with the option.

## Segment durations at the concat

Before the concat list stated every segment's duration, on 2026-09-22, on the first machine: the output of an `encode` of the episode with `libx265` (the build not recorded; 37,393 frames at 24000/1001 fps, 163 segments), its video timestamps compared with the source's. They drifted at the segment boundaries, 0.284 ms per boundary on average and flat inside each segment, up to 46 ms at the end: the video ended 46 ms behind the audio. The source's own timestamps were exact. Counting the frames of the merged file, ffmpeg's null muxer printed `non monotonically increasing dts` on frames 13,561 to 14,471.

Reproduced on a synthetic clip at 24000/1001 fps cut in 7 segments: 3 ms at its end. With the duration lines, the same clip stayed within 1 ms of its source on every frame, without accumulating, and the null muxer printed nothing.

### A master against its source

How far the frames of a master lie from those of its Matroska source, whose timestamps are rounded to the millisecond, by which tool wrote it. On 2026-12-27, the first machine, ffmpeg's master build `N-130592-g2f9b44c128-20261223`, mkvmerge v82.0: 20 s of `testsrc2` at 320x180, H.264 from `libx264` and HEVC from `libx265`; `sptenc master`, then the presentation timestamps of the packets of both files (`pts_time`), sorted and compared.

| Source, in Matroska | 24000/1001 fps (480 frames) | 30000/1001 (600) | 60000/1001 (1,199) |
|---|---|---|---|
| Written by ffmpeg from MP4 | 0 | 0 | −1 ms on 20 |
| By mkvmerge from MP4 | 0 | +1 ms on 3 | −1 ms on 20 |
| By mkvmerge from MPEG-TS | 0 | 0 | −1 ms on 20 |
| By mkvmerge from the raw stream, H.264 or HEVC (`--default-duration`) | **+1 ms on 20** (frames 12, 36, 60…) | **+1 ms on 20** (15, 45, 75…) | 0 |

From a raw stream mkvmerge times the frames itself, from a duration in whole nanoseconds: the frames that fall on half a millisecond, one in 24 at 24000/1001 fps, come just under it and are rounded down, where the master rounds them up. At 60000/1001 fps the master is numbered at `19001/317`, what Matroska makes of that rate, which puts those same frames, one in 60, just under the half.

## A source cut between two keyframes at the remux

Where `encode` places the video of a source whose video starts on packets that decode to no frame against its audio, with the gap of the original's video counted from its first packet (ffprobe's `start_time`, sptenc up to `0560782`), from its first frame decoded for every video (the variant: a first version of the change, which the change restricts), and from its first frame decoded only where its first packet is not a keyframe (the change after `0560782`): see [When the video starts](ffmpeg/README.md#when-the-video-starts).

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, Linux under WSL2), ffmpeg's master build `N-130592-g2f9b44c128-20261223`, on 2026-12-25.
- **sptenc:** built from `0560782`, from the variant and from the change (`go build ./cmd/sptenc`), `encode -e libx265` at the default settings, scratch cache and temporary directories, the default decoding (no hardware decoder: no `-hwaccel` in the `--debug` command lines).
- **Content:** 6 s of `testsrc2` at 320x180 and 24000/1001 fps, H.264 (`libx264`, `-g 24 -keyint_min 24 -sc_threshold 0 -bf 2`) with AAC audio, in Matroska (`src.mkv`); copied from 0.4 s with the packets before the first keyframe kept (`ffmpeg -i src.mkv -ss 0.4 -map 0 -c copy -copyinkf`), into Matroska and into MPEG-TS; the same source encoded with `libx265` (an open GOP: its keyframe a CRA picture, whose leading pictures the decoder drops) and cut the same way into Matroska.
- **Comparison:** every video packet of the output against the source's frames as decoded, in seconds, the two files aligned on their audio (the output's first audio packet on the source's), and the audio packets of the output against the source's.

| Source | Its file starts at | Its video's first packet | Its first frame | Output against the source, first packet | First frame |
|---|---|---|---|---|---|
| H.264 cut, Matroska | 26.66 ms | 183.92 ms | 601 ms | −417.54 to −416.58 ms, 120 frames of 120 beyond half a millisecond | −0.460 to +0.500 ms, none beyond |
| H.264 cut, MPEG-TS | 1400 ms | 1578.589 ms | 1995.678 ms | −417.543 to −416.588 ms, 120 of 120 | −0.453 to +0.502 ms, 5 beyond by 2 µs at most |
| HEVC cut, Matroska | 17.08 ms (its video) | 17.08 ms | | −584.38 to −583.42 ms, 120 of 120 | −0.46 to +0.50 ms, none beyond |
| A pre-split directory of the H.264 cut's 120 frames in 3 segments, the Matroska cut as original | | | | −417.54 to −416.58 ms, 120 of 120 | −0.460 to +0.500 ms, none beyond |
| MPEG-2 (`-g 24 -bf 2`) with MP2 audio in MPEG-PS, cut the same way | 500 ms (its audio) | 519.111 ms | 1103.033 ms | −584.368 to −583.412 ms, 120 of 120 | −0.448 to +0.508 ms, 2 beyond by 8 µs at most |

The MPEG-PS cut's first frame has no timestamp of its own (`ffprobe -show_entries frame=pts,best_effort_timestamp`: `N/A,99273`), where the same frame of a copy without the packets before it has `99272` at 1/90000: the 2 frames beyond half a millisecond are that one tick, 11 µs, the delay is read late by; against that copy's frames, the same −0.448 to +0.508 ms. The variant and the change wrote the same packets for it. The audio of every output was the source's packets (234 for the MPEG-PS cut), the others 263 of them: equal in Matroska, −0.014 to +0.003 ms in MPEG-TS with either build, ffmpeg's copy of the TS audio. The 5 frames of the MPEG-TS cut beyond half a millisecond: its delay, 595.678 ms, rounded to the output's 10 µs, after the source's 1/90000 and the millisecond of the merged encodes.

The new video given to `remux` is read the same way: the Matroska cut's video copied without its first 3 packets (`noise=drop=lt(n\,3)`), given as the new video of that cut, came out up to 125.21 ms early (125.466 ms in MPEG-TS, `ffmpeg.TestRemuxSwapVideoCutBeforeKeyframe` read with the first packet); counted from its first frame, −0.13 to +0.83 ms, 40 frames of 120 beyond half a millisecond, that copy being Matroska at 1/1000, its frames the source's rounded to the millisecond from its own start, 26.66 ms after the source's.

Outputs of sources starting on a keyframe, from `0560782` and the variant, `ffmpeg -map 0 -c copy -f framemd5` diffed: the same packets for a Matroska source whose video starts 21 ms after its AAC audio (427 packets), one whose video starts 123 ms after its AC-3 audio (332), the same in MP4 (332), an MP4 source whose edit list starts its B-frames at 0 (427), an MP4 cut by an input seek to its 11th frame (`-ss 0.417083`), its edit list flagging the 10 packets before it to be discarded (417), the source itself in Matroska and in MPEG-TS (427 each), and a pre-split directory whose original's video starts 123 ms after its audio (332). ffmpeg's MP4 demuxer starts the video of an edit list at the edit, so the start ffprobe gives there is the first frame shown. Two MP4 cuts were refused by both builds as of a variable frame rate, and not compared, each by another check (read again on a clip made with the 6 s source's settings, see [Files of a concat holding packets before their start](#files-of-a-concat-holding-packets-before-their-start), and [Constant frame rate only](cmd/sptenc/README.md#constant-frame-rate-only)). The H.264 cut's packets copied into MP4 (`-copyinkf`; ffmpeg wrote an edit list, an empty edit of 157.26 ms then the media from 83.42 ms) declare `24000/1001` and an average of `13200000/542209`, its 132 samples over the sum of their durations, the MP4 muxer having given its first three samples a duration of one tick (`ffprobe -v trace`: `sample_count=3, sample_duration=1`), the packets of the Matroska cut carrying no decoding timestamp: refused by the declared check before anything is counted, where its frames last 41.70 to 41.71 ms. A cut by an input seek to 0.4 s (`-ss 0.4 -i src.mkv -c copy`) declares `24000/1001` and `14400000/600601`, the same rate, and is refused by the measured check once its 135 frames are counted (`frames last from 17.08ms to 41.71ms`): its edit list starts at a media time of 0.48342 s, inside a frame, which ffmpeg shows for 17.08 ms.

**Sources starting on a keyframe.** The variant read the first frame of every video; the change reads it only where the first video packet is not flagged as a keyframe (`ffprobe -select_streams V:0 -show_entries packet=flags -read_intervals %+#1`). The flag, on the sources of this section: on the first packet of 17 sources starting on a keyframe (the three AVI clips below, the 6 s source in Matroska and in MPEG-TS, Matroska and MP4 sources whose video starts 123 ms after their AC-3 audio, MP4 sources whose edit list starts their B-frames at 0 and starts a cut at its 11th frame, an MP4 source without an edit list, the MPEG-2 source cut without `-copyinkf`, H.264 and libx265 sources with open GOPs, a source whose video comes from RGB pictures, MP4 sources holding a cover before and after their video, and a libx265 stream copied from its second keyframe, a CRA picture, its 21 first packets dropped (`noise=drop=lt(n\,21)`), its leading pictures after it, whose start ffprobe gives at 1.001 s, its first frame's), and on none of the 7 cuts (the four above, the H.264 open-GOP source cut the same way, and two AVI cuts below).

AVI records no presentation timestamp: ffprobe lists none for the 144 packets of an H.264 AVI with two B-frames, and 49 missing of 144 for an MPEG-4 Part 2 one (`-bf 2`), its first packet among them. ffmpeg gives their first frame a time guessed from the reordering, 83.417 ms and 41.708 ms (the master build and 9.0.2 gave the same 83.417 ms for the H.264 one), where their video starts at 0 with their audio. The clip: 6 s of a black picture at 320x180 and 24000/1001 fps whose frame 48 is white, and audio silent until that frame, 2002 ms in, then a 440 Hz tone, written to AVI (`-g 24 -bf 2`; H.264 with PCM audio, MPEG-4 Part 2 with MP3 audio); the time between the flash and the tone's onset, read on each output (the flash from its frames as decoded, the tone from its samples):

| Source | As ffmpeg reads it | `0560782` | The variant | The change |
|---|---|---|---|---|
| H.264 `-bf 2`, PCM audio, AVI (`flash.avi`) | +83.417 ms | 0.000 ms | +83.420 ms | 0.000 ms, the packets of `0560782` (426) |
| MPEG-4 Part 2 `-bf 2`, MP3 audio, AVI | +18.729 ms | −22.979 ms (the MP3's own delay) | +18.731 ms | −22.979 ms, the packets of `0560782` (395) |
| `testsrc2` H.264 `-bf 2`, PCM audio, AVI (`b.avi`, its frames compared) | | | | the packets of `0560782` (426) |
| `flash.avi` cut from 0.4 s with `-copyinkf` | +71.666 ms | −595.667 ms | | +71.663 ms |

The variant's figures come from `encode` built from it, run on those clips on 2026-12-25 (H.264) and 2026-12-26 (MPEG-4 Part 2, the clip made again with the same commands). The AVI cut is read from its first frame, whose time is ffmpeg's guess: the output follows ffmpeg's reading of the cut, 71.66 ms late against the authored sync, where from its first packet it was 595.67 ms early; `b.avi` (`testsrc2`, the 6 s source's settings) cut the same way came out with its frames within half a millisecond of the cut's as ffmpeg decodes it (−0.462 to +0.497 ms), from −667.792 to −666.833 ms before.

The other sources starting on a keyframe, `0560782` against the change, `ffmpeg -map 0 -c copy -f framemd5` diffed: the same packets for every one: the sources of the variant's check above, made again with the same commands (329 packets here for the two whose video starts 123 ms after its AC-3 audio and for the pre-split directory), the MPEG-2 source in MPEG-PS cut without `-copyinkf` (354), the H.264 and libx265 sources with open GOPs (427 each), the RGB one (427), the MP4 sources with a cover first and last (428 each), the CRA copy (403), and the `remux` command given the Matroska source whose video starts 123 ms after its AC-3 audio and a libx265 new video starting 333.67 ms after its own FLAC audio (329).

What the read of the first frame costs: `-frames:v 1` on the frame counter's decode, three runs each, on 30 s of 1080p 10-bit HEVC (`libx265 -preset ultrafast`, a keyframe every 240 frames, AAC audio), and on that clip copied from 3 s with `-copyinkf`, its first frame 7.01 s after its first packet: 0.04 to 0.08 s and 0.07 to 0.10 s (`/usr/bin/time`, 103 to 104 MB and 150 to 157 MB of resident memory), where decoding the whole cut took 0.31 s. Those durations come from the clock of this machine, which runs skewed (see [Setup](#setup)): indicative.

**With NVDEC**, the first frames of the H.264 cuts in Matroska and in MPEG-TS came at the times of a software decode (601 ms and 1995.678 ms), and an `encode --nvdec` of the HEVC cut within half a millisecond of its source (−0.46 to +0.50 ms), by hand.

**The decoder's error lines** on the packets that decode to no frame are printed at every count of such a source: `encode --debug` prints 216 `ERROR:` lines for the MPEG-TS cut and 120 for the HEVC one, 36 and 24 of them from that read of the first frame.

**The MP4 cut remuxed into Matroska.** The H.264 cut whose packets were copied into MP4, above, remuxed into Matroska declares `29579/1215` for both of its rates, the average of the MP4 file. Its master, numbered at that rate, ended at 5.463 s where the source has 5.538 s: 75 ms, more than half a frame, which the check of [A declared frame rate against the frames' own](#a-declared-frame-rate-against-the-frames-own) refuses (that file was not run through it).

## The start of a file at the remux

Where the `remux` command and `encode` place the video against the streams kept of an original that starts with a stream they leave out, before and with the second output holding that start: see [The remux](ffmpeg/README.md#the-remux).

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, Linux under WSL2), ffmpeg's master build `N-130592-g2f9b44c128-20261223` and 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`), on 2026-12-26.
- **Content:** 3 s of `testsrc2` at 320x180 and 24000/1001 fps (H.264 with two B-frames, MPEG-2 in MPEG-PS and AVI, Theora in Ogg), AC-3 or MP2 audio (Vorbis in Ogg), one packet of DVB subtitles, teletext or raw bytes, each stream moved by `-itsoffset` and copied into the container. The new video: the 72 frames alone, H.264 in Matroska, from 0.
- **Comparison:** the shift of each frame from the source's frames as decoded less the shift of each audio or subtitle stream (`ffprobe`), in milliseconds; every packet of the output (`-f framemd5`) against the output before.

| Original | Late before, master build | With the change, master build | Before, 9.0.2 | With the change, 9.0.2 |
|---|---|---|---|---|
| Audio 0.5 s after the video, MPEG-TS and M2TS | +494.667 | −0.003 | +494.667 | −0.333 |
| The same, MPEG-PS and VOB (MP2) | +489.978 | −0.002 | +489.978 | −0.022 |
| The same, Ogg | −0.458 to +0.500 | −0.458 to +0.500 | +496.875 to +497.833 | −0.458 to +0.500 |
| Two audio streams, 0.7 and 0.3 s after the video, MPEG-TS | +289.977 to +289.978 | −0.003 to −0.002 | +289.667 to +289.978 | −0.333 to −0.022 |
| A data stream 0.3 s before the video, the audio 0.2 s after it, MPEG-TS | +494.667 | −0.003 | +494.667 | −0.333 |
| Teletext 0.3 s before the video, the audio 0.2 s after it, MPEG-TS | +194.667 | −0.003 | +194.667 | −0.333 |
| A stream of an unknown type among them, five stream types, MPEG-TS | failed, exit status 234 | −0.003 | failed, exit status 234 | −0.333 |

The other originals gave the same packets before and after, with both builds: audio 0.5 s after the video in Matroska, MP4, MOV and AVI, the video 0.123 s after the audio in those, MPEG-TS, M2TS and MPEG-PS, subtitles first, between and last in MPEG-TS and Matroska, no audio, two audio streams one of which starts the file, an MPEG-TS and a Matroska file cut between two keyframes with their audio first, a MOV file with a timecode track and an MP4 file with its cover listed first, their audio 0.5 s after their video.

`encode` with `libx265` at the default settings (master build): the MPEG-TS source, the MPEG-PS one, an MPEG-TS source cut between two keyframes and a pre-split directory given the MPEG-TS source as `--original-file` came out 494.667, 489.978, 160.667 and 494.667 ms late before, 0.003 ms at most from their source with the change; the MPEG-TS source whose audio starts first, and the Matroska and MP4 ones whose video does, the same packets.

The other ways, on the same originals: `-copyts` with each file moved by its own start, and the second output without `-t 0`, placed them alike. On two copies of the MPEG-TS source joined byte for byte (timestamps going back 3 s), the 94 audio packets of the second half were written on one timestamp with `-copyts`, 3 s after the join without `-t 0`, and one after the other with `-t 0`.

What the first output holds meanwhile: an MPEG-TS file of 300 s and 224 MB, 8 AC-3 tracks at 640 kb/s, a data stream listed before the video whose first packet comes at 290 s and to which ffprobe gives the start of the file: 277 MB of memory at the peak of `remux` with that stream on the second output (9.0.2: 274), 39 MB with the video (37).

What the second output reads: a MOV file of ProRes and AC-3 whose video starts first, 65.7 MB: 60.4 MB read by an ffmpeg copying its audio (`rchar` of `/proc/<pid>/io`), 7.1 MB without it.

## Audio Matroska can not hold

What ffmpeg's Matroska muxer refuses to copy, and what the conversion of the remux keeps of it: see [The streams it takes](ffmpeg/README.md#the-streams-it-takes).

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, Linux under WSL2), ffmpeg's master build `N-130592-g2f9b44c128-20261223` and 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`), on 2026-12-26.
- **Content:** synthetic audio ffmpeg encodes, in MOV, MP4, MPEG-TS, M2TS, MPEG-PS, AVI, MXF, NUT, WTV, ASF and FLV files beside a video (FLV in part); and a MOV file whose PCM sample entry was rewritten to 78 other names, for the codecs ffmpeg does not write.
- **Comparison:** the exit status of a stream copy into Matroska; the MD5 of the samples decoded from the source and from the converted track.

| Codec | Container | Copied into Matroska | Converted to | Same samples |
|---|---|---|---|---|
| `pcm_bluray`, 16 and 24 bits, mono to 7.1, 48 to 192 kHz | M2TS | refused | FLAC | yes |
| `pcm_dvd`, 16 and 24 bits, mono to 5.1, 48 and 96 kHz | MPEG-PS | refused | FLAC | yes |
| `s302m`, 16 and 24 bits, 2 to 8 channels | MPEG-TS | refused | FLAC | yes |
| `pcm_f32be`, `pcm_f64be` | MOV, MP4 | refused | little-endian PCM | yes |
| `pcm_s8` | MOV | refused | `pcm_u8` | yes |
| `adpcm_ima_qt`, `evrc`, `nellymoser` | MOV, FLV | refused | what their decoder gives | not compared |
| `ac4`, `mpegh_3d_audio`, `smv`, codecs ffmpeg does not know | MOV | refused | no decoder: left out | |
| `pcm_bluray`, 20 bits; `ac4` with 9.0.2 | M2TS; MPEG-TS | refused (`sample rate not set`) | no decoder: left out | |

Refused the same way by both builds (`No wav codec tag found`), as are the planar, the unsigned and the 64-bit big-endian PCM of a NUT file. In AVI, MXF, WTV, ASF and FLV nothing else was refused by both; 9.0.2 names no codec for the Opus of an AVI, a WTV or an ASF file, and refuses it. Copied by both, among others: AC-3, E-AC-3, DTS, TrueHD, AAC, MP1, MP2, MP3, Opus, AMR, Speex, mu-law and A-law, PCM of 16, 24 and 32 bits in both byte orders.

FLAC kept the channel layout of every `pcm_bluray` and `pcm_dvd` track (3.0, 4.0, quad(side), 5.0(side), 5.1(side), 7.0, 7.1); as little-endian PCM in Matroska none was declared. A track starting 0.5 s after the video with a hole of 1 s kept both, as FLAC and as PCM.

**The size of the FLAC blocks.** A FLAC track gets the blocks of the packets it is made from, 360 samples for ffmpeg's M2TS: 30% larger than with blocks of 4608 on 3 s of tones. Blocks of 4608 (`asetnsamples`) put 36 ms of sound on the wrong side of a hole of 1 s.

## Audio starting late in its file

- **Machine and builds:** as above, files in the page cache.
- **Content:** MPEG-TS and MPEG-PS files of 20 s, MPEG-2 or H.264 video, whose AC-3, MP2 or AAC track starts 3 to 15 s in.

| First packet of the track | MPEG-TS, before | MPEG-PS, before | With the change |
|---|---|---|---|
| 3 and 6 s after the video | right | not run | right (MPEG-TS) |
| 9 and 12 s | failed, exit status 234 | missing, status 0 (12 s) | within 0.4 ms of its place |

Also right: two late tracks, a late track listed before another, alone in its file, in a file cut in the middle of a group of pictures, one whose timestamps wrap or start at 1000 s, and two files joined.

What ffprobe gives no type or no place, MPEG-TS and M2TS files of 40 s, both builds, the time of the first packet after the first picture:

| Track, and where it starts | Before | With the change |
|---|---|---|
| DTS or TrueHD at 12 s, `.ts` | left out, status 0 | 12.000 s |
| Opus at 12 s, alone | 0.000 s | 11.993 s (its encoder's delay) |
| TrueHD and its AC-3 core of one id at 12 s, DTS beside | 12.000, 12.000 and 0.000 s, the core said left out | 12.000, 11.995 and 12.000 s |
| the same two without DTS | 12.000 and 0.000 s, the core said left out | 12.000 and 11.995 s |
| the core alone at 11.9 s, TrueHD from 0 | left out | all its 254 packets, at 11.899 s |
| the core ending at 12 s, or with a hole of 8 s | a track without a packet | all its packets (375, 372) |

A file of 1.15 GB holding a stream of a private type that is no audio (0x0b, 0x86), in the page cache: `remux` in 0.5 to 0.7 s before, 0.9 to 1.0 s with the whole read, 37 to 39 MB both, the same packets in the output.

A hole in an MP2 track, MPEG-TS and MPEG-PS files of 40 s, alone or beside a whole AC-3 track: nothing misplaced with 8 and 9.5 s, what follows 10.992 s early with 11 s and 19.992 with 20; nothing in Matroska. With `-dts_delta_threshold 1000000` (master build) nothing misplaced, and two files joined, the second one's timestamps 85 s further, came out with the 85 s between them.

Looking for the track, on MPEG-TS and MPEG-PS files of 2.3 and 2.2 GB at 90 Mb/s, both builds: 1.95 and 3.79 s and 2.3 GB of memory with a longer probe, 0.79 to 0.98 s and 33 to 35 MB with `-fflags nobuffer` beside it. The remux of the MPEG-TS one, its track starting at 200 s: 4.7 s with the master build, run first, 1.4 s with 9.0.2, 85 MB.

## A video starting late in its file

Machine and builds as above: files of 10 s of MPEG-2 video starting after an AC-3 track of 20 s, remuxed onto 3 s of the same video. How far the pictures were put from their place against the audio, `remux`:

| The video starts at | Matroska, MPEG-TS, M2TS, MPEG-PS, before | MP4, before | With the change, all |
|---|---|---|---|
| 3 s | 0 | 0 | 0 |
| 8, 12.3 and 17.25 s | 8, 12.3 and 17.25 s early | 0 | 0 |

## Memory of the remux

The peak of the largest process of `remux` (`/usr/bin/time`), same machine, files in the page cache. New video: MPEG-2 at 20 Mb/s, 163 MB for 60 s, 327 for 120 s, 983 for 360 s. The original: a small video, the tracks named (PCM in 5.1 at 6.9 Mb/s, AC-3 at 640 kb/s, a subtitle line every 3 s). Before: every track read from the original, the muxer waiting for each without a limit. After: the tracks that would hold the others back read apart. Master build; 9.0.2, run at 60 s, within 3 MB, and at 480 s.

| Original | Before, 60 s | Before, 120 s | After, 60 s | After, 120 s | After, 360 s |
|---|---|---|---|---|---|
| Matroska, AC-3 alone | 34 MB | 34 MB | 35 MB | 34 MB | 34 MB |
| Film: PCM, AC-3, subtitles, forced ones ending at 40 s | 106 MB | 328 MB | 71 MB | 72 MB | 73 MB |
| The same without forced subtitles, two fonts | 112 MB | 169 MB | 68 MB | 68 MB | 69 MB |
| PCM, one subtitle 10 s before the end | 101 MB | 153 MB | 67 MB | 67 MB | 68 MB |
| PCM, AC-3 ending at 4 s | 234 MB | 450 MB | 70 MB | 71 MB | 72 MB |
| PCM, an audio track without a packet | 248 MB | 464 MB | 79 MB | 80 MB | 80 MB |
| MP4: two AC-3, subtitles, forced ones | 92 MB | 268 MB | 64 MB | 65 MB | 66 MB |
| MP4: two AC-3, one ending at 4 s | 192 MB | 363 MB | 64 MB | 65 MB | 65 MB |
| MPEG-TS: two AC-3 | 36 MB | 36 MB | 36 MB | 36 MB | 36 MB |
| MPEG-TS: two AC-3, one ending at 4 s | 193 MB | 364 MB | 65 MB | 65 MB | 67 MB |

- **Longer:** the film of 480 s with two fonts, 1702 MB before and 84 after (1701 and 83 with 9.0.2); an MPEG-TS audio track starting at 240 s of 480, 119 and 95 MB, and 96 to 97 after for one starting at 240 s of 960 and of 1920 s, and at 960 s of 1920.
- **On macOS**, on 2026-12-28 on the M4 Max (see [Setup](#setup)): the film with forced subtitles ending at 41 s, a font and a cover, of 120 and 480 s, onto MPEG-2 videos of 301 and 1201 MB: 61 and 67 MB. ffmpeg alone, every track read from the original without a limit: 326 and 1715 MB.
- **Tracks starting late, 240 s:** a subtitle 255 MB before, 68 after; an audio track 242 and 55.
- **Many tracks, 240 s:** 32 text subtitle tracks, 54 MB; four Blu-ray subtitle tracks of 29 MB each, 63 MB.
- **Order of the packets:** the furthest a packet is written after one of a later time was 0.125 s on every row, before and after, and 0.123 s in the file mkvmerge v82.0 writes of the same streams; 0.23 s at most on the late tracks.
- **What is written:** the same packets, bytes and times in every row (`-f framemd5`), both builds.
- **Time:** the film of 120 s 0.8 s before, 0.7 after; of 360 s, 2.1 s after.
- **A real film:** 2 h 14 min, 49 GiB on a Windows drive read under WSL2: TrueHD, AC-3 and E-AC-3, six subtitle tracks of which two forced, a cover; the new video 640 pixels wide, 1 Mb/s, the output 6.7 GB. Master build, one run each. 10.3 GB before, 68 MB after, the same 10,350,265 packets, times, order, tags and chapters. 911 s before, 1414 after: the read before the remux took 494 s of them. In both, 346 s went to the extraction of the cover, which read the whole film and takes 0.06 s since it starts from its last second.

Other ways, on a film of 120 s with fonts, 369 MB before: `-max_interleave_delta` at ffmpeg's 10 s and nothing else, 78 to 81 MB, the video written up to 110 s after the audio of its time, with 37 lines of `Starting new cluster due to timestamp`. On 120 s beside 131 MB of PCM audio, a subtitle at 1 s alone: 492 MB with no limit, 70, 147 and 263 MB with 10, 30 and 60 s, the video up to 108, 88 and 58 s behind.

What reading the tracks apart needs to put every line and packet in its place, and what stays:
- **The end of a line.** Given to the muxer in place of its presentation time, up to the output which puts both back. ffmpeg counts a stream up to the end of its last packet: without it, the lines shown during a sign of some minutes were written after it, up to 17 s late.
- **The delay of the video in whole seconds, given on its input.** On the output alone, a video starting 17 s late was read 17 s too soon and written up to 7.4 s away.
- **The time of the read:** on originals of up to 445 MB in the page cache, the remux took no longer in all than without it.
- **Left as it is:** an MPEG-TS file made of two joined ones. An audio track read apart, holding less than the others of the first one, has its part of the second 16 s early, and a hole of 20 s in it is closed. Without the read apart both come out worse, with packets on one timestamp.
- **A packet after the last line.** The filter that puts the times of the lines back holds each one until the next, or until ffmpeg says that the stream ended, which it does late where the muxer is slower than the inputs. Without that packet, on 2026-12-27:
  - An original of 30 s with two forced lines, the last at 3.3 s. On Windows (10.0.26300, ffmpeg 9.1), the remux command alone wrote it after 0.9 to 1.9 s more of the output in 136 runs of 300, and up to 16.7 s with the log at `debug`, which slows the muxer. On Linux it came with an expression keeping the muxer busy at each audio packet: 16.7 s in 29 runs of 30, with the master build and 9.0.2 (`TestRemuxSwapVideoLastLine`).
  - On 120 s beside a lone audio track starting 60 s in, a last line at 20 s was written after 30 s more of a video at 20 Mb/s (9.0.2).
  - `mkvextract` gives the late line with its times. Shown by ffmpeg reading the file in order (`overlay`), a forced picture subtitle whose end came late stayed on the screen from 2.4 to 20.0 s instead of 3.0.
  - With the packet: 0 late of 1,300 runs of the command on Windows, and 0 of 1,020 remuxes of the three shapes of the tests that failed there now and then (21 of 490 before); the order of the originals in every run on Linux; the memory of the 120 s film and of the MP4 file within 1 MB of what it was, the same packets.
- **The order of the packets**, the times right, is worse on a few shapes: one of two audio tracks starting after the end of everything else, up to 15 s; and a new video file of two videos, one ending early, given to `remux`, 100 s. The last picture of a new video ending more than 10 s before the rest can come late as the last line did (10 s, on a video of 10 s beside audio of 30).

## Block durations of the remuxed video

What Matroska block durations the remux writes on the video, copying the packets of the merged encodes with their durations, and with their durations left to the frame rate (what `encode` does: see [How long its frames last](ffmpeg/README.md#how-long-its-frames-last)). On 2026-12-25, the first machine, ffmpeg's master build `N-130592-g2f9b44c128-20261223` and 9.0.2.

- **Content:** a 3 s clip of two scenes, 72 frames at 24000/1001 fps, with FLAC audio, with AAC audio, and with its video 123 ms after its audio, encoded with `libx265`. The track declares a default duration of 41.708333 ms.
- **Read with** `mkvinfo -v`, ffprobe and `-f framemd5`.

| The video's packets | Master build | 9.0.2 |
|---|---|---|
| Copied with their durations, the original holding audio | 72 block durations of 42 ms, longer by 1 ms than the gap to the next frame on 21 of 71 | none |
| The same, the video copied alone | none | not run |
| Durations from the rate | none (with AAC, one, on the last audio packet) | none |

- **Where they come from:** the segments, the encodes and their merge held none, and mkvpropedit added none. A plain `-c copy` of the merge with the original's FLAC wrote the 72.
- **What else changes:** nothing in the timestamps, sizes and flags of the packets, video and audio. The video is on the timestamps of the source's master, and within −0.46 to +0.50 ms of the source whose video starts late. With the block durations the track ends 0.29 ms later: the Segment Duration, the DURATION tag mkvpropedit writes (3.003000000 s against 3.002708333) and MediaInfo's duration follow. With 9.0.2 the durations from the rate change the Segment Duration alone, 3.003 s for 3.002.
- **What reads them:** ffmpeg decodes 72 frames one step apart with `-fps_mode` `cfr`, `vfr` and `passthrough`, both ways. ffplay times a frame by the gap to the next, and the muxer writes no cue duration for video (both read). mkvmerge writes the block durations again, from the timestamps.
- **The video carrying HDR10+**, as mkvmerge muxes it: 42 block durations on 144 frames at 24000/1001 fps. A plain copy with the original's audio wrote 144 with the master build, the output of `encode` holds none.

What they do not settle: no effect on a viewer was looked for in a player: mpv, VLC, LAV and hardware players were not run. The `remux` command keeps the durations of the file it is given, the 72 above for the merged encodes; a file of a variable frame rate was not run.

## Covers and the streams ffmpeg maps

On 2026-12-24, the first machine, ffmpeg's master build `N-130592-g2f9b44c128-20261223` and 9.0.2, the same figures but where said.

- **A cover listed first.** 4 s of 480x270 H.264 with AAC audio and a PNG cover, its MP4 listing the cover before the video: `-map 0:v:0` decodes 1 frame, the cover, and `-map 0:V:0` the 96 of the video; `[0:v]` against `[0:V:0]` in a filter graph the same; `-select_streams V:0` gives ffprobe the H.264 stream.
- **Covers mapped by a stream copy into Matroska** come out as video tracks and move the output: a Matroska original holding a PNG cover, a JPEG one and a font, mapped whole, gave an output whose every stream starts at 0.042 s (0.041 s with 9.0.2), the covers written as `png` and `mjpeg` tracks, against 0 with the covers left out (`-0:v`). `-disposition attached_pic` given to both changed nothing.

## Files of a concat holding packets before their start

What the `concat` command gives files whose videos start at different times after their files, hold packets presented before their start or are cut inside a picture: see [Putting segments back together](ffmpeg/README.md#putting-segments-back-together) and [The concat command](cmd/sptenc/README.md#the-concat-command).

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, Linux under WSL2), ffmpeg's master build `N-130592-g2f9b44c128-20261223`, and 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`) where a line says so, on 2026-12-26.
- **sptenc:** two builds, merging the same directories. *Before* places a file by the time its video starts after its file, puts the frames on one grid only where every video starts as long after its file, and refuses MP4 cuts by how long they show their first picture. *After* gives each file the place its first frame needs, through the durations of the list, puts every merge on the frame grid and reads it back.
- **Content:** 1 to 6 s of `testsrc2` at 320x180, at 160x96 for the table of merges, `libx264`, `libx265`, `ffv1`, `libsvtav1`, `mpeg2video` or `mpeg4`, a keyframe where a file is to start, with a 440 Hz sine where a file holds audio.
- **Comparison:** a merge is right when its packets, sorted, are frame k at k frames from the first within half a millisecond (the output's own rounding), as many as the files hold, none on one timestamp, and its pictures (`-f framemd5`) those of the files in their order.

**Where the demuxer places a file.** At the earliest start of its streams (`update_stream_timings`, libavformat/demux.c; `file_inpoint`, libavformat/concatdec.c of 9.0.2), its video coming its gap after it, and the next file at the duration given. 6 s at 24000/1001, each file given the frames of its packets and no snap:

| Files | At the join |
|---|---|
| An H.264 cut from 0.4 s, its packets before the first keyframe kept (`-copyinkf`: 132 packets, 2 presented before its start), then the clip | 125 ms |
| The 6 open-GOP HEVC segments of the segment muxer (1 to 3 leading pictures in each but the first) | a timestamp carried by three frames, two by two, four gaps of 83 or 84 ms |
| Closed-GOP H.264 segments with their AAC audio, videos 0 to 175 ms after their files | 90 ms after the first file |

All three ended with status 0. Merged after the clip, the `-copyinkf` cut gave 266 frames where the two files decode to 264: its first packets are decoded against the pictures of the clip.

**What the start of a file says.** ffprobe gives a video of a few packets the start of its file, or none: libavformat sets a stream's start from its first packet once that one has a decoding timestamp, and Matroska stores none for the video of a codec ffmpeg writes its identifier for (`update_initial_timestamps`, `fill_all_stream_timings`, libavformat/demux.c). H.264 with two B-frames got the start of its file for 1 to 3 packets where its video starts 48.98 ms after it, HEVC with three for 1 and 2, H.264 without B-frames for 1 to 7 where its video starts 43.9 ms before it, and the same files holding their video alone none. The packets tell: on 1,820 Matroska, MPEG-TS, AVI, NUT, WebM and FLV files (8 codecs, 4 kinds of audio or none, cuts and segments), both ffmpeg builds, no start ffprobe read from the video differed from the first presented packet's.

**The merges**, each directory by both builds of sptenc:

| Files | Rates | Merges | Right both ways | Wrong before, right after | Refused before, right after | Refused after | Wrong after |
|---|---|---|---|---|---|---|---|
| Segments of the segment muxer | 24000/1001, 24, 25, 30000/1001, 50, 60000/1001, 120000/1001 | 1,344 | 992 | 320 | 12 | 20 | 0 |
| the same, 9.0.2 | 24000/1001, 30000/1001 | 384 | 288 | 88 | 4 | 4 | 0 |
| Cuts of H.264 with and without B-frames, HEVC of closed GOPs, FFV1 | the seven above | 9,243 | 5,613 | 1,302 | 1,251 | 1,077 | 0 |
| Cuts of AV1 and H.264 of open GOPs | 24000/1001, 60000/1001 | 1,080 | 501 | 120 | 121 | 132 | 206 |
| Cuts of HEVC of open GOPs (their pictures not compared) | 24000/1001, 30000/1001 | 534 | 184 | 143 | 54 | 153 | 0 |
| Cuts of H.264 with B-frames and HEVC of closed GOPs, 9.0.2 | 24000/1001, 60000/1001 | 927 | 663 | 117 | 0 | 147 | 0 |
| Mixed files | the seven above | 1,268 | 408 | 99 | 104 | 651 | 6 |
| the same, 9.0.2 | 24000/1001, 60000/1001 | 362 | 108 | 36 | 15 | 202 | 1 |
| MPEG-2, MPEG-4 Part 2 and others, cut five ways | 24000/1001, 25, 30000/1001, 60000/1001 | 2,856 | 1,206 | 900 | 646 | 104 | 0 |
| the same, 9.0.2 | 24000/1001, 25, 30000/1001 | 2,142 | 1,091 | 495 | 468 | 88 | 0 |

- *Segments of the segment muxer:* 72 frames cut into files of 1, 1, 28 and 42 frames, or of 24 each, with their audio: H.264 with and without B-frames and of open GOPs, HEVC of closed and open GOPs, FFV1 and AV1, without audio, with FLAC, AAC and AC-3, in Matroska and MP4, with `--original-file` and without.
- *Cuts:* stream copies of the clip cut by `-ss`, before the input and after it, with and without `-t`, at random times, near a frame and in the middle of one, from Matroska and MP4 into both, without audio and with audio, each merged first, in the middle and last beside the clip whole.
- *Mixed files:* files each given an audio of its own, starting up to 0.3 s before or after its video; directories starting on leading pictures; cuts of open-GOP HEVC; edit lists rewritten to one or two edits; Matroska files whose pictures lie 5 to 35 ms off their frames.
- *Cut five ways:* 80 frames of MPEG-2 and MPEG-4 Part 2 with 0, 1 and 2 B-frames, of open and closed GOPs, H.264 with and without B-frames and of open GOPs, HEVC of closed and open GOPs, without audio, with AC-3 and AAC: cut by the segment muxer in Matroska and MP4 with their timestamps kept and reset, into MPEG-TS files named `.mkv`, by `mkvmerge --split`, and at four times by `-ss` after the input with the packets before the first keyframe kept (`-copyinkf`), that cut then followed by the clip.

No merge whose packets were right before is wrong or refused after. HEVC of open GOPs cut by `-ss` before `-i` into Matroska with its audio is refused now, where the frames a decoder shows came out right: its leading packets, which no decoder shows, share a time in the file. What is refused: cuts leaving a picture out, `-t` keeping a picture coded before one shown earlier (its pictures one frame more apart); cuts showing their first picture for its last millisecond; MP4 files of a few frames, which declare another frame rate than the clip; files whose leading pictures have no timestamp; edit lists of several edits moving the packets by different times, or hiding packets at the end; and MPEG-4 Part 2 in MPEG-TS, which ffmpeg's Matroska muxer does not take, before as after. 27 of them merged wrong before, their pictures not a frame apart.

What is wrong after: 213 merges, all H.264 of open GOPs, every packet on its frame, wrong or refused before. 57 start on the leading pictures of their first file, two frames that decode to nothing, every other one right. 156 hold a cut after a file it was not cut after: 107 frames decoded of 120 for one, two of the cut's first ones between the clip's last. 35 of the 213, cuts inside a picture into MP4, were refused before for how long they show it, where cuts on a frame were merged into such pictures.

**A file that would start before the first.** 113 merges of the 16,325 with the master build and 30 of the 3,815 with 9.0.2 are refused for it, every one refused before too: a video starting after its audio by more than the frames before it last, behind a first file of one frame (the 24 of the segment muxer) or given its audio at random (the mixed ones). The refusal gives a command making, of each file, a copy of its video alone brought to 0. Run on every file of 114 directories (H.264 without B-frames, with three, and of open GOPs of 3 and 16, HEVC of closed and open GOPs, MPEG-2, MPEG-4 Part 2, FFV1 and AV1, Matroska and MP4, files of one to three frames among them, holding their video alone, or audio too, one file's starting 5 s before its video), 59 of them refused so, the copies merged into the clip in 112, with the master build at 24000/1001 fps and with 9.0.2 at 24000/1001 and 25. In the two others the move of the audio had put leading pictures on one time in the file, and `concat` refuses the copies for it. The same copies brought to 0 by `STARTPTS`, the first packet's time, merged in 78 with the master build: the leading pictures of open GOPs went below 0, where Matroska gives them no timestamp.

That command wrote the decoding times a tick apart, and stated no frame rate. The one of today writes them 11 days before the presentation times, for the codecs below, and states the rate the files are merged at. Run on 2026-12-29 on the M4 Max, macOS 27.2.1, with ffmpeg 9.1 and its master build `N-131011-gd65878e7c9`: `testsrc2` cut into files, the video of one or of all starting up to 100 s after its audio, or in Matroska files keeping the times of their source. The command was run in `sh` as printed (the first row in `zsh` too), without a warning of ffmpeg, and every packet and picture of the merge compared with the source:

| Directories refused so | 9.1 | Master build |
|---|---|---|
| 28 encoder settings of 24 codecs, and VVC with the master build, at 11 rates from 24000/1001 to 120 fps, 73 frames in four files, Matroska, and MP4 where it takes the codec | 974, all right | 988, all right |
| H.264 with three B-frames in MP4 files copied from Matroska, 3, 6 and 20 files of 30 to 150 frames, at 24000/1001, 24 and 30000/1001 fps | 54, all right | 54, all right |
| H.264 with 3 and 16 B-frames, HEVC, PNG, JPEG 2000, MagicYUV, and VVC with the master build, at 15 rates from 1.5 to 240 fps, 96 frames in three files: MP4 written directly, copied from Matroska, at a timescale of 1000, with `--original-file`; Matroska | 405, 395 right | 434, 424 right |

*Right* is on the rate Matroska declares, but with `--original-file`: `19001/317` for 60000/1001, `29011/242` for 120000/1001. The 10 others are the MP4 files at 120000/1001 whose times are whole milliseconds: they declare 120/1, and are merged at that rate, up to 1 ms off, as they are without the command.

- **Without the rate**, the copies declare the average one, which ffmpeg's Matroska muxer writes. Of the 54 directories of the second row, 48 were refused for copies at different rates, 5 merged with status 0 at a wrong one (12500/417 for 30000/1001), frames up to 3 ms off, and 1 was right.
- **With the decoding times 10 s before**, ffmpeg moved pictures of H.264 with 16 B-frames at 1.5 fps, a picture being shown more than 10 s before one decoded ahead of it.
- **With the decoding times a tick apart**, the copies of the codecs below had their pictures 1 ms apart or on one time, and `concat` refused them.

**MP4 files at 119.88 and 239.76 fps** whose time scale does not hold their rate exactly declare 120 and 240 fps. The same day, with the same two builds and the same results from both, two files of `testsrc2` in H.264 with two B-frames, without audio, merged directly:

| Rate and time scales | Declared | 32, 120 and 300 frames in each file | 1,200 and 6,000 |
|---|---|---|---|
| 120000/1001 at 600, 1000, 16000, 25600, 30000 and 90000 | 120/1 | merged with status 0, up to 0.8, 2.3 and 5.3 ms off | refused |
| 240000/1001 at 1000, 16000, 25600, 30000, 90000 and 120000 | 240/1 | merged with status 0, up to 0.6, 1.3 and 2.8 ms off | refused |
| Both at 240000 and at ffmpeg's default, and 120000/1001 at 120000, which hold the rate | the right rate | right | right |

60000/1001 is declared right at every one of these time scales, but at 600 with 32 frames (60/1).

**The frame rate the output declares.** ffmpeg writes the average rate of the first file, unless told one. The same day, with the same two builds, sptenc merged the same directories without and with the rate of the grid stated (`-r`), and their packets and declared rates were compared:

- *Directories:* the 28 encoder settings above, and VVC with the master build, in Matroska, and in MP4 with exact times, with whole-millisecond ones and at a time scale of 25600; 15 rates from 1.5 to 240 fps; two to four files of 1 to 700 frames; without audio, with AAC, and with an audio starting before the video; with and without `--original-file`.
- *Packets:* the same times, duration, flags, size and MD5 in every merge, 1,566 with 9.1 and 1,620 with the master build.
- *Rate:* without it, 362 and 387 of the merges declared another one than their grid's, all from MP4 files (10000/417 for 24000/1001, 12500/417 for 30000/1001 and 25000/417 for 60000/1001 where the first file has 50 frames). With it, none.
- *`encode`:* 24 pre-split directories of three MP4 files whose average rates differ, at 24000/1001, 24, 30000/1001 and 60000/1001 fps, encoded by `libx265`, `libsvtav1` and `hevc_videotoolbox` with 9.1: every output declares the rate of its frames, its merges being told none.

**Codecs ffmpeg writes no Matroska identifier for** go as `V_MS/VFW/FOURCC`, their blocks holding the decoding time in place of the presentation one. On 2026-12-28, on the same machine and with the same builds, three files of `testsrc2` at 320x192, 97 frames whole, a cut from 1.02 s and the 97 again, merged by sptenc with the 64 frames of lead rounded with the frame, then apart from it:

| Codecs | 24, 24000/1001, 30000/1001, 60000/1001 fps | 25 fps |
|---|---|---|
| MagicYUV, PNG, HuffYUV, FFVHuff, UT Video, v210, JPEG 2000, CineForm, WMV2, in Matroska | refused by the read-back, then right | right, the same packets |
| H.264 (no B-frames, three, open GOPs), HEVC (closed and open GOPs), MPEG-2 and MPEG-4 Part 2 with two B-frames, AV1, FFV1, MJPEG, in Matroska and MP4; ProRes in Matroska | right, the same packets | right, the same packets |

*Right* is every packet on its time, at 60000/1001 fps from Matroska files on the rate they declare, `19001/317`. *The same packets* is the times, the duration, the flags, the size and the MD5 of each.

**The decoding times of the first packets.** With an inpoint in the list for each file, tried first, the demuxer seeks: the MPEG-2 and MPEG-4 Part 2 segments with B-frames then came out with three frames on one timestamp at each join, status 0, both ffmpeg builds, the first packet of a file having lost its decoding time (2002 where the list without inpoints gives 1877 ms). And merges whose first file starts on leading pictures had them off their frames, HEVC's first frame at 43 ms, H.264's at 1 ms, the decoding times ffmpeg estimates for them being too late: put back 64 frames in the snap, each is on its frame. The table was made with 16 frames; parts of eight of its ten rows run again with 64, both builds of ffmpeg, gave nothing right before that is not right after.

Before, the merges left off the grid without two frames on one timestamp had frames up to 1.8 ms off.

**How much of a picture an MP4 cut can lose.** A cut by an input seek starts its edit list inside a picture, which the mov demuxer of the master build shows late, for what is left of it (9.0.2 leaves it out). 1,452 cuts of H.264 and HEVC at 24000/1001, 60000/1001 and 120000/1001, one every 1.7, 0.6 and 0.3 ms over three frames at the start of the clip and at its second keyframe, each put at the time of its first frame and snapped, nothing else checked, first, last, in the middle and twice in a row: right but for those of 84 cuts, all leaving 0.85 ms or less of the picture. `concat` refuses a cut leaving 1.05 ms or less.

**Leading pictures one tick apart, packets hidden at the end, several edits.**
- *Leading pictures one tick apart.* ffmpeg writes into MP4 the leading pictures of an open-GOP HEVC CRA picture it has no timestamp for one tick apart, hidden by the edit list: 6 s of noise encoded by libx265 (`keyint=24:min-keyint=24:scenecut=0`) and cut by `-ss 1.303` before the input with `-c copy -t 0.45` holds three of them at 1, 2 and 3 ticks of 1/16000. Merged after the clip whole, 143 frames decoded where the two files show 158, status 0. `concat` refuses it, its pictures up to more than a frame off.
- *Packets hidden at the end.* An edit list ending before the media has the mov demuxer read the packets after its end up to the next keyframe (and one more where the pictures are reordered) and flag them discarded (`mov_fix_index`, libavformat/mov.c of 9.0.2), and the stream copy writes them: 6 s of H.264 with two B-frames, its edit list rewritten to end at 2.000 s, 73 packets, 25 of them after its 48 pictures; merged before the clip and after it, 217 frames where the two files show 192. Ended at 2.000 to 2.060 s, 217 to 241 frames where they show 192 to 194. Of 17,423 synthetic MP4 files read, only those trimmed so held such a packet.
- *Several edits.* Each edit moves the packets it shows by its own time: the clip whose edit list shows its first 3.003 s twice lists them twice. Two contiguous edits, and an empty edit before one, move every packet by one time and merge right. One time moved every packet but the first presented one on 1,662 MP4 files of one edit.

**Pictures the edit list hides before the first one shown** are written: an MP4 cut from 0.4588 s holds 144 packets, 11 of them hidden, and merges with the clip into 288 frames, each on its frame, as `ffmpeg -c copy` of that cut into Matroska gives 144.

**Packets without a timestamp.** Matroska gives no presentation timestamp to a block before 0: the segment muxer with `-reset_timestamps 1` on open-GOP streams leaves 1 to 3 such packets per file but the first (HEVC), 2 per file but the first two (H.264), and a stream copy of the H.264 clip with `-output_ts_offset -0.2 -avoid_negative_ts disabled` 5 of 144. The merge failed inside ffmpeg (`Can't write packet with unknown timestamp`, exit status 234) on the first such packet, having written 22 packets (27,727 bytes), 47 packets, and 596 bytes.

**Time bases.** The concat demuxer gives the output stream the time base of the first file (`copy_stream_props`, libavformat/concatdec.c) and the later files their packets' numbers as they are. The H.264 clip's video copied into MP4 at 1/100000 (`-video_track_timescale 100000`) and at ffmpeg's default 1/16000, merged: the second file's 144 packets on 5.881 s, status 0. Two MP4 files at 60000/1001 and 19001/317, at their default time bases 1/60000 and 1/19001: 30 of 60 packets on 0.484 s; both written at 1/1140060000, the merge contiguous (45 of its 60 frames decoded, with `ac-tex damaged` errors: two MPEG-4 Part 2 encodes at those rates, whose headers count the time of a picture in other units, see [Files of a concat differing in their codec headers](#files-of-a-concat-differing-in-their-codec-headers)). A file of 2 s of the clip with its AAC audio (the master build writing it at 1/100000) then the rest of its video alone (1/1000): the second file's packets on 1.983 s, status 0.

**Cost.** On a 30 min file of the clip's settings (153.8 MB, 43,000 video packets), the list of its packets takes 0.10 to 0.11 s and about 36 MB of resident memory (`/usr/bin/time`), on a clock running skewed (see [Setup](#setup)): indicative.

## A declared frame rate against the frames' own

How far from its own time numbering the frames of a constant source at the rate it declares (`r_frame_rate`, the rate the master numbers them at) puts the last of them: the durations sptenc's frame count measures (`ffmpeg.CountFrames`, decoded in software) added up, less as many frames at the declared rate, positive when the frames last longer, the numbered ones then ending early. Half a frame is the bound `encode`, `master` and `split` refuse beyond, a Matroska approximation of a usual rate (`29011/242`, `19001/317`), within 2e-6 of it, compared as the usual rate it stands for (see [Constant frame rate only](cmd/sptenc/README.md#constant-frame-rate-only)). The tables give the drift against the declared rate, as measured before that reading was decided.

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, Linux under WSL2), ffmpeg's master build `N-130592-g2f9b44c128-20261223`, MKVToolNix v82.0, on 2026-12-26.
- **sptenc:** built before the change and with it (`go build ./cmd/sptenc`); the drift read by a program calling `ffmpeg.GetStreamsInfos` and `ffmpeg.CountFrames` of the change.
- **Short sources:** 20 s of `testsrc2` at 160x90 at 24000/1001, 24, 25, 30000/1001, 30, 50, 60000/1001, 60 and 120 fps, each as: `libx264 -g 48 -bf 2` with AAC audio in Matroska, the same video alone in Matroska, both copied into MP4, MPEG-TS and MOV, the MP4 remuxed by mkvmerge, the video alone in MP4 at a timescale of 1000; `libx265` (3 B-frames) in Matroska and copied into MP4; FFV1 in Matroska; MPEG-4 Part 2 (`-bf 2`) in AVI and in MP4. With them, the 24 fps FFV1 video joined to a FLAC audio 20.83 ms before it (half a frame off the grid), the 24000/1001 video alone joined to a FLAC audio 123 ms before it, and MPEG-2 (`-bf 2`) in MPEG-TS at 30000/1001 and 25 fps: 112 files.
- **Long sources:** 2 h of `testsrc` at 64x64, `libx264 -preset ultrafast`, at 60000/1001, 24000/1001 and 120000/1001 fps in Matroska (video alone), each copied into MP4 and that MP4 remuxed by mkvmerge, and 2 h at 60000/1001 with a FLAC audio in Matroska.

Every short source was taken, its master's frames spanning its own to the millisecond (the master's first to last frame against the source's, as the frame count reads them: within ±1 ms on the 112). The largest drift per declared rate:

| Declared rate | Files | Largest drift | Of half a frame | Its file |
|---|---|---|---|---|
| 24000/1001 | 13 | +0.708 ms | 0.034 | libx264, MP4 remuxed by mkvmerge |
| 24/1 | 13 | +0.667 ms | 0.032 | libx264, MP4 remuxed by mkvmerge |
| 25/1 | 13 | 0 | 0 | |
| 30000/1001 | 13 | +0.367 ms | 0.022 | FFV1, Matroska |
| 30/1 | 12 | +0.333 ms | 0.020 | FFV1, Matroska |
| 50/1 | 12 | 0 | 0 | |
| 60000/1001 | 7 | +0.367 ms | 0.044 | libx264, MP4 at a timescale of 1000 |
| 19001/317 (60000/1001 in Matroska) | 5 | +0.368 ms | 0.044 | FFV1, Matroska |
| 60/1 | 12 | +0.667 ms | 0.080 | libx264, MP4 remuxed by mkvmerge |
| 120/1 | 12 | +0.333 ms | 0.080 | FFV1, Matroska |

The drifts above a few microseconds are those of the millisecond, the first and last frames each rounded once to it: Matroska files holding their video alone (ffmpeg writes them at 1/1000, a file beside audio at 1/100000) and mkvmerge's, MP4 at a timescale of 1000, and the videos copied from such files (the libx265 MP4 copies, the two joined to a FLAC audio). The others, Matroska beside AAC audio, MP4 at ffmpeg's default timescale, MOV, MPEG-TS and AVI, came within 3.3 µs.

The long sources:

| Source | Declared rate | Frames | Drift | Of half a frame |
|---|---|---|---|---|
| 59.94 fps, Matroska, video alone | 19001/317 | 431,569 | +0.579 ms | 0.069 |
| 59.94 fps, Matroska, FLAC audio | 19001/317 | 431,568 | +0.382 ms | 0.046 |
| 59.94 fps, the MP4 copy | 60000/1001 | 431,569 | +0.200 ms | 0.024 |
| 59.94 fps, the MP4 remuxed by mkvmerge | 19001/317 | 431,569 | +0.579 ms | 0.069 |
| 23.976 fps, Matroska, the MP4 copy, its mkvmerge remux | 24000/1001 | 172,628 | −0.458 ms each | 0.022 |
| 119.88 fps, Matroska, video alone | 29011/242 | 863,137 | +2.927 ms | 0.702 |
| 119.88 fps, the MP4 copy | 120/1, an average of 863137000/7200001 | 863,137 | +7.193 s | 1726 |
| 119.88 fps, the MP4 remuxed by mkvmerge | 120/1 | 863,137 | +7.193 s | 1726 |

The 119.88 fps video, its frames rounded to the millisecond by Matroska (8 and 9 ms), declared `120/1` once copied into MP4: that MP4 is refused by `master` of both builds before its frames are counted, its two declared rates disagreeing; mkvmerge's remux of it declares `120/1` for both and was taken by the build before, whose master, numbered at 120 fps, spanned 7192.800 s where the source spans 7199.993 s (its frame count printed 22,725 `non monotonically increasing dts` lines). The change refuses it once its frames are counted (`the frames of the source last 8.342ms on average (119.88 fps) while it declares a frame rate of 120/1 fps (8.333ms a frame): its master, numbered at the declared rate, would end 7.193s early`). In Matroska, 119.88 fps reads back as `29011/242`: 2.73 ms of the 2.93 ms over 2 h come from that rate (computed), which reaches half a frame after 1,320,000 frames, 3.06 h (computed); 59.94 fps, read as `19001/317`, after 44 h (computed). The check compares such an approximation as the usual rate it stands for (`120000/1001`, `60000/1001`), the master and the output still numbered at the declared rate.

A 119.88 fps Matroska source longer than 3.06 h, on 2026-12-26: 3.5 h of `testsrc` at 64x64 and 120000/1001 fps, `libx264 -preset ultrafast -g 250` in Matroska, video alone, declaring `29011/242` for both rates, 1,510,490 frames counted in 1m44s. Before the decision `master` refused it (`would end 5.031ms early`); with it `master` took it in 10m42s, and its master, read by ffprobe frame by frame against the source (presentation timestamps sorted, each file's first frame at 0), spans its frames at `29011/242` within 0.031 ms where the source spans them at `120000/1001` within 0.258 ms, its last frame at 12599.991 s against the source's 12599.996 s, 5 ms early, and every frame from the 1,265,940th (10560.05 s, 2.93 h) on more than half a frame (4.17 ms) early, the millisecond of the two files bringing it before the 3.06 h computed. The same source over 2 h (863,137 frames): the master of the change ends at 7199.990 s against 7199.993 s, 3 ms early, no frame half a frame off. Each count of such a source printed one `non monotonically increasing dts` line per shared tick (71,186 on the 3.5 h one from tick 1,161,781, none on the 2 h one nor in the encode of 3 min below), status 0: the count's null muxer rescales each frame's time, the source's rounded to the millisecond, to ticks of 242/29011 s, and once the drift of the two rates and that half millisecond add up past half a tick two frames share a tick; computed so for every frame, 71,186 frames from tick 1,161,781 on the 3.5 h source and none on the 2 h one. `encode -e libx265` (scratch cache and temporary directories, software decoding) of 3 min of `testsrc2` at 320x192 and 120000/1001 fps, `libx264` with FLAC audio in Matroska (21,579 frames, one segment, QP 35 in 5 attempts): the output declares `29011/242` at 1/100000, and its every frame is within −0.57 to +0.49 ms of the source's, the last 0.48 ms early: the 0.07 ms the two rates part by over 3 min (computed) is hidden by the millisecond its frames are numbered on.

The rates Matroska writes for the usual ones: 10 s of `testsrc` at 64x64, FFV1, at every rate n/1 and n·1000/1001 from 1 to 120, written into Matroska by ffmpeg and that file remuxed by mkvmerge, `r_frame_rate` read by ffprobe the same from both. From 6 fps up, 64 of the 235 read back as an approximation, the farthest 1.82e-6 from its rate (111000/1001 as `29053/262`), then `999/10` for 100000/1001 (1e-6), `29021/581` for 50000/1001 (7.23e-7), `29011/242` for 120000/1001 (3.79e-7), `7001/146` for 48000/1001 (1.43e-7), `19001/317` for 60000/1001 (5.26e-8); 24000/1001 and 30000/1001 read back exact. Below 6 fps the reading was another rate (1000/1001 as `24000/1001`, 2000/1001 as `2/1`, 3000/1001 as `12000/1001`, 4000/1001 and 5000/1001 as `12000/1001` and `15000/1001`). The check reads within 2e-6 of a usual rate up to 120 fps as that rate. 20 s of `testsrc` at 64x64 and 120000/1001 fps, `libx264` into MP4: `120000/1001` for both rates at a timescale of 120000, a drift of 0; copied into Matroska, `29011/242`, +32.6 µs; that copied back into MP4 with `-r 120000/1001`, `120/1` and an average of `2398000/20003`, +20 ms.

The refused file: 5 s of `testsrc2` at 320x180 and 24000/1001 fps, `libx264 -g 24 -bf 2` with FLAC audio in Matroska, copied with `-map 0 -c copy -r 29579/1215`, which leaves the timestamps of its frames and declares `29579/1215` (24.345 fps) for both of its rates. The build before took it: its `master` wrote 120 frames ending at 4.888 s where the source's last is at 4.963 s, and its `encode` (libx265) an output whose last frame is at 4.888 s against the same audio, both with status 0; its drift is +75.194 ms, 3.66 halves of a frame. A pre-split directory cut from it by ffmpeg's segment muxer (`-c copy -segment_time 2 -reset_timestamps 1`, 3 segments declaring `29579/1215`), the file as the original, completed with status 0 in both builds, `The output holds the 120 frames of the original file.`, its output's last frame at 4.888 s where the original's is at 4.963 s; the change warns of it before the search. The same frames given `-r 24000/1001` declare `24000/1001`, and the change's master of them ends at 4.963 s.

An MP4 cut of a Matroska file: the libx264 file above without `-r`, copied from 0.5 s with its packets before the first keyframe (`-map 0 -ss 0.5 -c copy -copyinkf`), then into MP4, declares `24000/1001` and an average of `3200000/133467`, and that MP4 remuxed into Matroska by ffmpeg declares `27932/1165` for both rates: its 96 frames drift −11 µs; numbered at that rate, 2 h of such frames would end 17.5 ms late, half a frame after 2.38 h (computed). `27932/1165` is 2.43e-6 from `24000/1001`, beyond the 2e-6 within which the check reads a declared rate as a usual one: it is compared as declared, and refused beyond 2.38 h.

A source whose rate varies: 1 s at 24 fps joined to 1 s at 30 fps is refused in MP4 on the rates it declares (`30/1` and `27/1`), in Matroska, which declares one rate, once its frames are counted (33 to 67 ms).

Outputs of `encode -e libx265` by the build before and the change, scratch cache and temporary directories, the default decoding, `ffmpeg -map 0 -c copy -f framemd5` diffed: the same packets for 4 s of `testsrc2` at 320x192 as `libx264 -g 24 -bf 2` with AAC audio in Matroska (270 packets), its copies into MP4 and MPEG-TS and the MP4 remuxed by mkvmerge (270 each), FFV1 at 60000/1001 in Matroska (`19001/317`, 240), that video joined to a FLAC audio 123 ms before it (413), MPEG-4 Part 2 (`-bf 2`) with PCM audio in AVI (269), and MPEG-2 (`-bf 2`) at 25 fps with MP2 audio in MPEG-TS (254).

## Error lines of counting a source off the frame grid

The frame count keeps the timestamps of the frames, whose durations it measures (see [Frames numbered by their index](ffmpeg/README.md#frames-numbered-by-their-index)). On a source whose frames lie half a frame off the grid, ffmpeg's null muxer prints a line for each tick two of them share (`non monotonically increasing dts`). A synthetic PQ source of 144 frames at 24000/1001 fps, its video 20.7 ms after its audio, `libx265`, ffmpeg's master build of 2026-12:

| `encode` of | Lines | Where |
|---|---|---|
| the file | 42 | the count of the source |
| a pre-split directory of three segments of 48 frames cut from it, their timestamps kept, with or without their audio | 168 | 42 the original file, 14 each segment, 42 the merge of the segments, 42 the output |

Status 0 and the counts right each time. The encodes are on the grid and print none.

## CRF against constant QP

Evaluated on 2026-09-21, at sptenc's presets (`libx265` slow, `libsvtav1` preset 3), on three synthetic clips of a single scene each: the size each encoder needs to reach a VMAF harmonic mean of 93 and of 95 with CRF, against its size with a constant QP. Not recorded: the machine, the VMAF model (sptenc selected v0.6.1 then), how the size at a score was found, the clips beyond what follows, and the figure of each clip. The record is a note made during the session; the raw files were not kept.

| Encoder | Size with CRF against constant QP |
|---|---|
| `libx265` | −7% to +49%, the +49% on grain |
| `libsvtav1` | −19% to 0% |

On one of the clips, temporal noise everywhere, CRF made no difference; on a static one its gain was large (the figure not recorded): a single clip can show either. With `libx265`, CRF was found as deterministic as the QP (the same value, the same file), its VMAF falling as it rose (on which clips is not recorded).

## A lossless HEVC master against FFV1

On 2026-09-25, on the first machine (ffmpeg n9.0.2), the episode: its FFV1 master (14.29 GiB) and an all-intra lossless HEVC master made from it by NVENC (`-preset p1 -tune lossless -g 1`), both cut at the same 163 segments of [Setup](#setup), of the same durations. The record is a note made during the session; the raw files were not kept.

- **Bit for bit:** the frames of the HEVC master, decoded in software and by NVDEC, hashed the same as the FFV1 master's; its 37,393 packets are all keyframes, on the same timestamps.
- **The search:** `encode` on each directory of segments, `hevc_nvenc -C 6`, the v1 original score at harmonic mean 93 (the gate of v0.2.0's development then: the run on the FFV1 segments is the row "v1 original at 93" of [Gates on the two contents](#gates-on-the-two-contents)), AQ not recorded, a cold cache each: the same QP on all 163 segments and the same output. The search took 17m46s on the FFV1 segments and 21m7s on the HEVC ones (wall clock; sptenc printed 17.2 and 20.5 minutes), the whole run 30.7k CPU-seconds and 10.6k (65% less). During the HEVC run the CPU was 27% busy and NVDEC 49%.
- **Decoding:** 12 segments decoded at once, read from memory, ran at 411 frames per second from the HEVC master on NVDEC (NVDEC 87% busy) and at 693 from the FFV1 master on the CPU (its 32 threads). Read from the Windows drive mounted in WSL2 that held the runs' segments: 381 and 691.
- **Size:** the HEVC master of the whole episode took 36.92 GiB, 2.58 times the FFV1 master. On a 2 min excerpt (2,878 frames), all-intra lossless masters took 2.42 times the FFV1 size with NVENC p1, 2.58 with x265 `ultrafast` and 1.93 with x265 `medium` (`lossless=1:keyint=1`), each bit for bit the FFV1 master's pictures, in software and on NVDEC.

The x265 master declares Main 10 Intra, a profile of the range extensions, which ffmpeg's VA-API and DXVA decoders do not take (read in ffmpeg n9.0.2's source; seen with VA-API, [which decodes it in software](#what-va-api-decodes)).

## The weight of the cache's seed

A simulation, on 2026-09-22: sptenc's search of that day (`core.FindAllSegmentsQP`) over synthetic segments, the encoder replaced by a mock whose VMAF falls with the QP along curves, each segment's threshold drawn from a normal distribution around the file's mean QP; runs of 160 and of 20 segments, 5 seeds, at `-C 1` and `-C 6`; the persistent cache replaced by snapshots of a given mean and standard deviation, weighing 5,000 segments down to 1 in the run's statistics, and a cold start. The script was not kept.

- **Cache mean 6 QP away from the file's:** a seed weighing what its cache holds cost 0.7 more attempt per segment (up to 2.1 at 12 QP away, and 67% more attempts with a tight cache standard deviation); a seed weighing one segment, 0.02 more than a cold start, 0.05 at most over the shifts simulated. The note of the session also gives 1.1 more attempts per segment for a 6 QP shift, in a configuration it does not name.
- **Cache mean matching the file's:** every weight within 0.03 attempt per segment of the others; the heaviest gained 0.07 at most.
- **Against a cold start**, a seed weighing one segment saved about 0.1 attempt per segment on 160 segments, and up to 1.2 on a clip of 6 segments whose mean QP sits near an end of the range (44 on 0–51).
- **`-C 6`** changed none of these: its first wave starts from the seed whatever its weight.

## PQ sources and the HDR models

What the HDR models give on pictures coded with the PQ transfer, what sptenc's encoders, master and merges do with the static and dynamic metadata of such a source, and what reading it costs (see [HDR sources](MANUAL.md#hdr-sources)).

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, NVIDIA RTX 5090 with driver 621.47, Linux under WSL2), on 2026-12-24, with ffmpeg's master build `N-130592-g2f9b44c128-20261223`, whose libvmaf filter hands the colours of the frames to a libvmaf carrying the HDR models, and, where a run says both builds, `n9.0.2-22-g46d8f462ee-20261001`, which runs no HDR model. Other encodes ran on the machine at the same time: the durations below are orders of magnitude, from the page cache, never compared between machines.
- **Synthetic clips:** made by ffmpeg, `testsrc2` at 320x192, 10-bit, declaring BT.2020's primaries and non-constant luminance matrix, the limited range and the PQ transfer, and, where a row says so, a mastering display `R(0.68,0.32) G(0.265,0.69) B(0.15,0.06) WP(0.3127,0.329) L(1000,0.005)` and a content light level of 1000/400 (MaxCLL/MaxFALL, cd/m²).
- **Real content:** the first packets of two UHD Blu-ray remuxes of live-action films, an HDR10 one (3840x2160 HEVC, a mastering display and a light level on its first frame) and a Dolby Vision one (profile 7, compatibility 6, an enhancement layer, RPUs on its frames), each cut by a stream copy of its video, from its start unless a run says otherwise, and deleted after the runs.

### A source against itself

Each HDR model scoring pictures against themselves, its CAMBI clipped as sptenc runs it for fidelity, and as is for the model's own score.

| Model | Pictures | Fidelity, mean | Original score, mean | The model's CAMBI, worst frame: as is / clipped |
|---|---|---|---|---|
| `hdr_vmaf_v1.1.8_3d0h` | The banded gradient of sptenc's CAMBI probe, declaring PQ | 99.45963 | 96.129162 | 6.58719 / 0 |
| `hdr_vmaf_v1.1.8_1d5h_2160` | The same | 100 | 98.841218 | 5.738089 / 0 |
| Both | 6 frames of `testsrc2`, FFV1 | 100 | | |

The model's CAMBI reads the pictures with PQ's transfer: its report key is `cambi_ceot_pq_hrs_1080_cmxv_17_vlt_0.06`, `cmxv_0` once clipped. Clipped, `hdr_vmaf_v1.1.8_3d0h` still scores the gradient below 100 against itself, so sptenc does not say that the fidelity of an HDR model is 100 against the source.

### The colours the pictures declare

An HDR model has libvmaf convert each picture from the range, primaries, transfer and matrix it declares, and refuses pictures declaring none ("the model requires source colorimetry", ffmpeg's exit status 234). Mean fidelity of `hdr_vmaf_v1.1.8_3d0h`, 6 frames of 320x192:

| Pictures | Read as | Fidelity |
|---|---|---|
| A PQ clip of `testsrc2` against the same pictures blurred (`gblur` sigma 0.3), declaring BT.709's primaries | each as it declares | 44.463318 |
| The same, the blurred pictures declaring the clip's primaries | each as it declares | 70.134606 |
| The same, both relabelled with the clip's primaries, transfer and matrix | the clip's colours | 70.134606 |
| A full range PQ clip against its FFV1 master, which is limited range | both declaring the clip's range | 71.458798 |
| The same | both declaring the limited range | 68.742321 |
| The same | each in its own range | 100 on every frame |
| A desaturated `testsrc2` (`hue s=0.3`), 4:4:4, BT.2020 and PQ, against the same pictures converted into the `smpte432` primaries (BT.2100's PQ and the BT.2020 to P3-D65 matrix, applied by a script) and declaring them | each with its own colours | 93.064322 |
| The same | both with the reference's colours | 89.110183 |
| The reference against the very same pictures declaring `smpte432`, not converted | each with its own colours | 81.991475 |
| The same | both with the reference's colours | 100 |

These runs are why `encode` scores its encodes under the source's primaries, transfer and matrix, each input keeping its own range, and why `vmaf` reads each file with its own colours. An HDR model given SDR pictures scores them all the same: a blurred BT.709 clip of `testsrc2` against its source, 6 frames of 320x192, scored a mean of 82.854467 with `hdr_vmaf_v1.1.8_3d0h` and 98.275834 with `vmaf_v1.0.16_3d0h`. libvmaf refused the `smpte431` primaries and took `bt709`, `bt2020` and `smpte432` (`ffmpeg.TestVMAFProbePQ`).

### Static metadata through the encoders

Whether the mastering display and the light level of a PQ source reach the bitstream of every keyframe of the output, read from the keyframes' own SEI messages or metadata OBUs (the way `encode` checks its output, see [Reading every keyframe](#reading-every-keyframe)), not from a decoded frame, which shows the container's values where the bitstream holds none. The clips declare both, but for the M4 Max's in the first table, which declare neither.

| Encoder | Encodes | Every keyframe carrying both |
|---|---|---|
| `libx265` | `encode` of a clip of two scenes (`testsrc2` then `smptebars`, 1 s each) | yes, both keyframes (an SEI) |
| `libsvtav1` | the same | yes, both keyframes (a metadata OBU, the maximum luminance written 256000/256) |
| `libx265` | `encode` of a clip of two scenes of 48 and 300 frames | yes: keyframes at 0, 2 and 12.417 s, the last one placed by x265 inside the second segment |
| `libsvtav1` | the same | yes: keyframes at 0, 2 and 8.708 s |
| `libx265`, on the M4 Max (2026-12-28, macOS 27.2.1, ffmpeg `N-131011-gd65878e7c9`) | `encode -C 2` of a clip of two scenes of 48 and 300 frames declaring neither, its light level measured | the light level, yes: keyframes at 0, 2 and 12.417 s; no mastering display, the source having none |
| `libsvtav1`, on the M4 Max | the same | the same: keyframes at 0, 2 and 8.708 s |
| `libx265`, `-C 2` | `encode` of a 2160p clip of two scenes, 320 frames, from an HEVC source declaring both in its SEI | yes: keyframes at 0, 2.5 and 12.917 s |
| `hevc_nvenc` without a lookahead, both builds, as ffmpeg writes it | FFV1 clips of 1, 2, 12, 28, 29, 40 and 251 frames (two keyframes, the second on the last frame), encoded alone at QP 30 | yes, every one |
| The same | HEVC clips of 1, 12 and 28 frames decoded by NVDEC | yes, every one |
| The same with `-rc-lookahead 32`, as ffmpeg writes it | the clips of 1, 2, 12 and 28 frames, and the last keyframe of the clip of 251 | no: zeros (see [HDR static metadata with a lookahead](#hdr-static-metadata-with-a-lookahead)) |
| `hevc_nvenc` without a lookahead, as ffmpeg writes it | `encode` of a clip cut in segments of 1, 12 and 40 frames | yes: the end check silent (with a lookahead, it warned of 2 keyframes of 3) |
| `av1_nvenc`, both builds, as ffmpeg writes it | FFV1 clips of 1, 12 and 40 frames, encoded alone at QP 120 | no: no metadata OBU at all, the values in the container alone |

The `libsvtav1` control of the `av1_nvenc` row, a clip of 3 frames, held metadata OBUs of both types, a light level of 1000 and a maximum luminance of 256000/256.

**With sptenc writing them.** The functions of the hardware encoders, at QP 30 (100 for `av1_nvenc`, 50 for `hevc_videotoolbox`), on 12 clips of 320x192 at 24 fps declaring both: FFV1 ones of 1, 2, 12, 28, 29, 40, 251 and 300 frames, HEVC ones of 1, 12 and 28, and one of 12 whose pictures hold captions (`TestHardwareEncodersKeepHDRStaticMetadata`, 2026-12-30, driver 621.47 for the NVIDIA GPU; `hevc_vaapi` on 2027-01-02). "By itself" counts the clips whose every keyframe was right in the file ffmpeg made, before sptenc wrote in it.

| Encoder | System and ffmpeg | By itself | With sptenc |
|---|---|---|---|
| `hevc_nvenc` | Linux, `N-130592-g2f9b44c128-20261223` and 9.0.2; Windows, 9.1 | 3 of 12, on each | 12 of 12 |
| `av1_nvenc` | the same three | 0 of 12 | 12 of 12 |
| `hevc_d3d12va`, `-bf 0`, on the RTX 5090 | Windows, 9.1 | 0 of 12 | 12 of 12 |
| `hevc_videotoolbox`, on an Apple M4 Max | macOS 27.2.1, 9.1 and `N-131011-gd65878e7c9` | 0 of 12, on each | 12 of 12 |
| `hevc_vaapi`, on a UHD Graphics 770 (Core i7-14700T, iHD 26.4.3) | Linux, `N-130592-g2f9b44c128-20261223` and 9.0.2 | 12 of 12, on each | 12 of 12 |

In each, every keyframe holds the values of the clip and the container too, and the packets' times and flags, the decoded pictures and the captions are those of the file ffmpeg made: `hevc_nvenc` writes all the captions of the clip, `av1_nvenc` too, `hevc_d3d12va` and `hevc_videotoolbox` none.

- **Whole runs**, `encode -C 2` of an invented PQ source of 203 frames in 5 segments (60, 1, 12, 90 and 40 frames), with `hevc_nvenc` and `av1_nvenc`, from the file and from a directory of its segments, with the master build: 203 frames, the 5 keyframes right, the end check silent. Interrupted after 9 s, it leaves neither an output nor a file.
- **`hevc_d3d12va` through its function alone.** `encode` can not take a PQ source on that machine: its ffmpeg has no HDR model.
- **Whole runs of `hevc_vaapi`** are in [its section](#pq-sources-and-whole-runs).
- **Not run**: `hevc_d3d12va` on an Intel or an AMD GPU, `hevc_vaapi` on an AMD one, and `av1_vaapi`.

**`hevc_videotoolbox` on an Apple M4 Max** (2026-12-30, macOS 27.2.1, ffmpeg 9.1 from Homebrew and `N-131011-gd65878e7c9`, called the master build here), on invented clips alone:

- **What it writes by itself**: nothing, with both ffmpeg. The command of [ffmpeg/README.md](ffmpeg/README.md#are-these-defects-still-there), `ENCODER` being `hevc_videotoolbox`, then `hevc_videotoolbox -profile:v main10 -q:v 50`, prints the line holding `video:` alone; with `libx265` it prints 1234, 12340000 and 37.
- **Its function on other clips than the test's**, with both ffmpeg: 1920x1080 at 24000/1001 fps, 650 frames in 3 scenes, at QP 1, 50 and 100 (732 MB, 36 MB and 1.5 MB); 1280x720 at 60000/1001 fps, 650 frames, at QP 40; 3840x2160 under noise, 270 frames, at QP 30 (761 MB); 1280x720, 260 frames declaring nothing, a light level given to the function; 30 frames in HLG declaring both. Every keyframe is right, 17 in all, read by ffmpeg (`-c copy -bsf:v trace_headers`) and by sptenc, and the pictures are those of the file ffmpeg made. The first keyframe is an IDR picture, the next ones CRA pictures; on both the two messages come after the parameter sets and VideoToolbox's own SEI, before the slice.
- **Whole runs**, `sptenc encode -e hevc_videotoolbox -C 2` with the master build (`-f` and the merged segments for a directory). Read in the output, remuxed: every keyframe of the bitstream (`trace_headers`) and the track's Colour element (`mkvmerge -J`), which agree on every row.

| Source, FFV1 but where said | Frames | Keyframes | On every keyframe |
|---|---|---|---|
| 640x360, 3 scenes of 2, 3 and 11 s, declaring both | 384 | 4 | both, the source's |
| The same declaring neither | 384 | 4 | the light level measured (10000 and 8419), no mastering display |
| A directory of segments of 1, 12, 40 and 251 frames, declaring both | 304 | 5 | both, the source's |
| 640x360, 2 scenes of 2 s, declaring a light level alone | 96 | 2 | the light level, no mastering display |
| The same declaring a mastering display alone | 96 | 2 | the mastering display, the light level measured |
| The same declaring a light level and the luminances of a mastering display (mkvpropedit) | 96 | 2 | the light level and the luminances, the primaries at 0; the track declares no primaries |
| The same with its primaries alone | 96 | 2 | the light level and the primaries, the luminances at 0; the track declares no luminance |
| A directory of 8-bit 4:2:0 segments of 24 and 40 frames, declaring both | 64 | 2 | both, the source's |
| The same in 10-bit 4:4:4 | 64 | 2 | both, the source's |
| 3840x2160, HEVC (`libx265`), 2 scenes of 30 and 40 frames, declaring both | 70 | 2 | both, the source's |
| 1920x1080 at 24000/1001 fps, 3 scenes of 300, 530 and 270 frames, with sound, declaring both; `-C 1`, then `-C 3` | 1100 | 7, up to 3 in a segment | both, the source's |

In all of them the status is 0, the end check says nothing, and the bitstream declares the limited range, the `bt2020` primaries, the PQ transfer and the `bt2020nc` matrix. The output has the frames of its source, in their order (each picture compared with the source's 3 before and 3 after, where they differ), at their times within 0.5 ms. `-C 1` and `-C 3` kept the same QPs (33, 46 and 58) and made the same pictures. Interrupted (SIGINT) while its ffmpeg encoded, `encode` ended with status 1, leaving neither an output, a file nor a process.

A 640x360 source of these, and the options that declare the two:

```bash
HDR="setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv:chroma_location=topleft,format=yuv420p10le"
ffmpeg -mastering_display 'G(13000,34000)B(7400,3100)R(33900,16100)WP(15600,16400)L(12340000,37)' -content_light 1234,321 \
  -f lavfi -i "testsrc2=size=640x360:rate=24:duration=2,$HDR[a];mandelbrot=size=640x360:rate=24,trim=duration=3,setpts=PTS-STARTPTS,$HDR[b];smptebars=size=640x360:rate=24:duration=11,$HDR[c];[a][b][c]concat=n=3" \
  -c:v ffv1 pq.mkv
```

Not settled: another Mac, another macOS, real content, and what Apple's own players read of these files.

**A mastering display declared in part**: the primaries alone, then the luminances alone, in the header of an FFV1 clip (mkvpropedit), encoded by ffmpeg alone (the master build above). What the bitstream of the encode holds:

| Encoder | Primaries alone | Luminances alone |
|---|---|---|
| `libx265`, `hevc_nvenc` without a lookahead | the primaries, the luminances at 0, which ffmpeg reads as not declared | the luminances, the primaries at 0, read as not declared |
| `libsvtav1` | no mastering display | the luminances, the primaries at 0,0, read as declared |
| `libaom-av1`, `av1_nvenc` | no mastering display | no mastering display |

Through `encode`, `libx265`, `hevc_nvenc` and `hevc_videotoolbox` end without a word, the output declaring what the source does. `libsvtav1` and `av1_nvenc` leave the part out, which a line says before the search: the output declares no mastering display, in its bitstream nor in its container, and its light level on every keyframe, and the end check says nothing.

### Reading every keyframe

How to read the static metadata of every keyframe of an output, on two `libx265` files declaring both in their SEI. A: 3840x2160, 300 frames, a keyframe every 8 (38 keyframes), 24 MB. B: a 1080p segment of 240 frames concatenated 200 times, 48,000 packets, 200 keyframes, 830 MB. Three runs each, the files in the page cache, the machine loaded by other work.

| Method | A | B | Gives each keyframe's bitstream values |
|---|---|---|---|
| `trace_headers` on every packet, a stream copy to a null output | 0.21 to 0.35 s (15 MB of text) | not run | yes |
| The non-keyframes dropped (`noise=drop=not(key)`), the SEIs kept (`filter_units`), then `trace_headers` | 0.16 to 0.25 s | 2.05 s (56 MB of text) | yes |
| ffprobe decoding the keyframes alone (`-skip_frame nokey -show_frames`) | 1.05 to 1.40 s | 1.43 to 1.53 s | no |
| ffprobe's packet side data (`-show_packets`) | 0.02 to 0.03 s | | no: the container's values alone |
| The non-keyframes dropped, the SEIs kept, a raw `-f hevc` stream piped and parsed by sptenc, the times of the keyframes from ffprobe's packet list (sptenc's) | 0.11 to 0.15 s for both commands | 1.3 to 2.4 s | yes |

Decoding misreads a keyframe that carries none: three `libx265` segments concatenated in Matroska, the second stripped of its SEIs (`filter_units=remove_types=39`), the stripped keyframe decoded showed the container's mastering display, and decoded from a raw copy of the stream, the previous keyframe's; the stream copy read none on it and both on the other two. Not measured: a 2 h film at 24 fps, 172,800 packets, which at B's 27 to 50 µs a packet (1.3 to 2.4 s for 48,000, the machine loaded) would take about 5 to 9 s, plus reading the whole file once more.

The end check of `encode`, run whole on the outputs above: silent on every one, 200 to 207 ms for the 2160p output (three timed calls). On segments encoded by hand with sptenc's NVENC arguments (a lookahead of 32 frames), as ffmpeg writes them, segments of 48, 12 and 48 frames joined with duration lines: for `hevc_nvenc` one warning per kind, the mastering display and the light level, on 1 keyframe of 3, at 2 s, in 70 ms; for `av1_nvenc` the same two kinds on 3 keyframes of 3, from 0 s to 2.5 s, in 162 ms.

### Static metadata at a merge

Two files declaring other values, merged by sptenc's `concat` before it compared them. Two PQ FFV1 files declaring a maximum luminance of 1000 and 4000 cd/m² in their Matroska colour: status 0, the output's stream declaring 1000, and its 24 decoded frames 1000. Two `libx265` files declaring them in their SEI alone: status 0, 12 frames of the output at each value. The stream copy writes the first file's container and carries each file's bitstream: comparing the streams alone accepts the second pair, whose files declare other values in their bitstreams.

What reading the first keyframe of each segment of a directory costs (the commands of `ffmpeg.FirstFrameSideData` and, for comparison, of the stream probe; three runs, the page cache): 100 segments of 320x192 FFV1, 1.20 to 1.36 s, the stream probes 0.95 to 1.12 s; one 3840x2160 FFV1 segment, 0.098 to 0.105 s (its stream probe 0.010 s); one 3840x2160 ProRes 422 HQ segment, 0.034 to 0.036 s. The first frame of 48 frames of the Dolby Vision remux, 0.03 s from its start and 0.06 to 0.07 s 600 s in.

### What a master carries

`sptenc master`, both builds:
- **HDR10+:** a clip of 12 frames encoded by `libx265` given `dhdr10-info`, 12 frames carrying HDR10+ metadata: none in the master (`ffprobe -show_entries frame_side_data=side_data_type`), the run warning of it.
- **Dolby Vision:** the first 48 frames of the Dolby Vision remux, its stream carrying the configuration record (profile 7, compatibility 6) and the enhancement layer's decoder configuration, its frames a mastering display, a light level, an RPU and Dolby Vision metadata: the master's stream and its 48 frames carry the mastering display and the light level alone, no RPU and no record, the run warning of it.

### Measured content light levels

The measure of a PQ source's content light level (MaxCLL, MaxFALL) that `encode` declares where the source declares none (see [HDR sources](MANUAL.md#hdr-sources)), on 2026-12-25, the first machine of [Setup](#setup) under WSL2, ffmpeg's master build `N-130592-g2f9b44c128-20261223`, the machine running other work (load averages of 8 to 13 on 32 logical CPUs), each figure the range of three runs alternated between the settings compared unless a row says otherwise, from the page cache. Excerpts cut by a stream copy and deleted after the runs; the values measured on them are not given, only how they compare:
- **The HDR10 remux:** 509 frames of 3840x2160 HEVC Main 10, 4:2:0, chroma declared at the top left.
- **The ProRes master:** 96 frames of 3840x2160 ProRes 4444 XQ, 12-bit 4:4:4.
- **The ProRes upscale:** 96 frames of 3840x2160 ProRes 422 HQ, 10-bit 4:2:2, declaring no chroma location (read as sited left).

**Where it is measured.** The master cut into its segments (three, at frames chosen for the runs, decoded in software), alone and with its ffmpeg writing the raw frames to the measure as a second output, against the measure in a decode of its own:

| Excerpt | Master | Master and measure | Measure alone | Measure alone, decoded by NVDEC |
|---|---|---|---|---|
| The HDR10 remux | 8.71 to 9.09 s | 10.66 to 12.34 s | 7.34 to 8.20 s | 6.84 to 7.47 s |
| The ProRes master | 2.20 to 2.59 s | 3.04 to 3.35 s | 2.64 to 2.67 s | |
| The ProRes upscale | 1.75 to 1.95 s | 2.34 to 2.49 s | 1.85 to 2.15 s | |

The medians put the master with the measure 23% (the HDR10 remux), 44% (the ProRes master) and 26% (the ProRes upscale) above the master alone, under what a decode of its own costs. Each excerpt gave the same values from the master's ffmpeg, from a decode of its own, decoded by NVDEC, and on Windows (below; the HDR10 remux for the last two).

**The pipe.** The raw frames of the HDR10 remux's excerpt (12,665,548,800 bytes) written by ffmpeg to a pipe a Go program reads by 1 MiB and drops:

| Platform | Pipe | Read and dropped |
|---|---|---|
| Linux | the default, 64 KiB | 5.20 to 6.36 s |
| Linux | 256 KiB | 4.23 to 4.72 s |
| Linux | 1 MiB (`F_SETPIPE_SZ`, sptenc's) | 3.84 to 4.63 s |
| Windows | `os.Pipe`'s, 4,096 bytes as `GetNamedPipeInfo` reports it (reads of 64 KiB and 4 MiB) | 12.71 to 13.60 s |
| Windows | 64 KiB (`CreatePipe`, two runs) | 5.42 to 5.65 s |
| Windows | 256 KiB (sptenc's) | 5.19 to 5.21 s |
| Windows | 1 MiB | 5.43 to 6.18 s |
| Windows | 2 MiB | 5.88 to 6.43 s |
| Windows | 4 MiB | 6.97 to 7.07 s |
| Windows | 16 MiB (reads of 64 KiB and 4 MiB) | 12.08 to 15.92 s |

Decoded to ffmpeg's null output, the same frames took 2.85 to 3.20 s on Linux and 3.76 to 5.19 s on Windows (two sessions). Windows 10.0.26300 through WSL interop, ffmpeg 9.1 of gyan.dev. With sptenc's 256 KiB pipe on Windows, the measure alone of the excerpt took 8.30 to 8.61 s, against 18.07 to 19.28 s through `os.Pipe`'s, and the raw frames read and dropped by sptenc's reader 6.19 to 6.33 s against 15.54 to 16.98 s; the master took 8.49 to 9.50 s, with the measure 10.42 to 12.32 s.

On macOS sptenc leaves the pipe as the system makes it. Measured on 2026-12-28 on the M4 Max (see [Setup](#setup)), on 480 frames of 3840x2160 in 10-bit 4:2:0 (24.9 MB a raw frame), three rounds, read and dropped by sptenc's reader:

| Clip | Decoder | Decoded to ffmpeg's null output | Raw frames to `/dev/null` | Raw frames through the pipe |
|---|---|---|---|---|
| Noisy pictures, HEVC, 152 MB | software | 3.55 to 3.56 s | 3.56 to 3.61 s | 3.89 to 4.07 s (two sessions) |
| The same | VideoToolbox | 3.19 to 3.25 s | not run | 3.07 to 3.14 s |
| A still colour, H.264 | software | 0.22 to 0.24 s | 0.40 to 0.41 s | 2.46 to 2.49 s |

So the pipe carries about 195 frames of this size a second (4.8 GB/s), more than either decoder gave on the noisy clip, where it added 0.3 to 0.5 s to the software decode. A larger pipe was not tried. The commands were timed by `time`, the reads by the Go program making them. The raw frames of the noisy clip have the same SHA-256 decoded in software and by VideoToolbox.

**ffmpeg's conversion to RGB.** A luma code of 940 (the white of a limited range 10-bit stream) converted to `gbrp16le` by ffmpeg comes out at 65283 of 65535, with 9.0.2 and the master build: its light is 3.6% below the 10000 cd/m² of that white.

**The chroma of 4:2:0 and 4:2:2 pictures.** Each luma sample given the chroma sample nearest it (swscale's `neighbor` upsampling to 4:4:4, which repeats the sample of column x/2 in 4:2:2 and takes (x+1)/2 and (y+1)/2 in 4:2:0, checked on test pictures), against the bilinear interpolation at the declared siting sptenc uses: MaxCLL 2.49% higher on the HDR10 remux and 28.78% higher on the ProRes upscale, MaxFALL the same integer on both. The siting changes it little: the HDR10 remux read as sited left and in the center rather than at the top left it declares, MaxCLL 1.30% and 1.41% lower; the ProRes upscale read in the center rather than on the left, 0.05% higher; MaxFALL the same.

**What an encode does to it.** `libx265`, preset `fast`, at QP 18 and 30, the encode measured as the source is: on 120 frames of the HDR10 remux MaxCLL 9.64% and 11.38% lower, on the ProRes upscale (4:2:2 encodes) 0.20% and 1.57% lower; MaxFALL the same integer on all four.

**The bit depth decoded.** 24 frames of 12-bit 4:2:0 HEVC encoded by `libx265` from the ProRes master: decoded by NVDEC at 12 bits, the same frames (MD5) as in software; by NVDEC to 10 bits, 74,710,806 of their 298,598,400 samples (25.0%) differed from the software decode converted to 10 bits by ffmpeg, each NVDEC sample the 12-bit one divided by 4 and rounded.

**Linux and macOS.** A synthetic PQ clip, 48 frames of `testsrc2` at 640x360 in 10-bit 4:2:0 (FFV1, decoded in software), made on each machine with the same frames (MD5): MaxCLL 10000, MaxFALL 8407 on the first machine of [Setup](#setup) under WSL2 (ffmpeg `N-130592-g2f9b44c128-20261223`) and on the M4 Max (macOS 27.2.1, ffmpeg `N-131011-gd65878e7c9`), a separate computation in floats giving 8406.03 before rounding up. MaxCLL is there the ceiling of PQ: MaxFALL is what compares the two. The light level was not measured there from pictures decoded by VideoToolbox.

**An encode.** `sptenc encode -e hevc_nvenc -C 6` on 445 frames of the HDR10 remux (the 509-frame cut ended on frames 83 ms apart, which the master refuses as a variable frame rate, the cut's doing: the stream copy cut again before a keyframe), sptenc built with the measure of the light level: the measure announced, made by the master's ffmpeg, declared on the output's container and first keyframe as measured (read with `ffprobe`), the tag naming the method, no warning of the end check, status 0, 2m56s in all.

### Excerpts of real content

Excerpts cut by a stream copy, 2160p, PQ, BT.2020's primaries and matrix, encoded with the default profile (fidelity harmonic mean 93, the CAMBI gate at a mean of 1), `-C 4` (on which an output depends only where the score does not fall as the QP rises: see [Concurrent segments with a CPU encoder](#concurrent-segments-with-a-cpu-encoder)), empty cache and temporary directories, sptenc at commit `92807e2` (its libvmaf reporting `159f2da`):
- **The HDR10 remux:** 30 s from 30 min in, 749 frames of HEVC Main 10, its first frame declaring a mastering display and a light level.
- **The Dolby Vision remux:** 736 frames from 30 min in, its stream's configuration record declaring profile 7, compatibility 6, an RPU, an enhancement layer and a base layer, the enhancement layer in the same HEVC stream (its NAL units of type 63, about 130 bytes a frame, beside the RPUs' of type 62), its first frame a mastering display and a light level.
- **A ProRes studio master of a 4K native animated short:** 10 s, 240 frames of ProRes 4444 XQ, 12-bit 4:4:4, declaring no mastering display nor light level.

| Excerpt | Encoder | Model | Segments | QPs (mean) | Fidelity, harmonic mean / worst frame | Added banding, mean / worst frame | Video stream against the excerpt's | End check |
|---|---|---|---|---|---|---|---|---|
| HDR10 remux | `libx265` | `hdr_vmaf_v1.1.8_1d5h_2160` | 9, none lowered by the CAMBI gate | 17 to 20 (18.56), 38 encodes | 93.53638 / 85.910661 | 0.003746 / 0.067462 | +5.3% | silent |
| Dolby Vision remux | `libx265` | the same | 7, none lowered | 17 to 20 (18.29) | 93.5446 / 89.247752 | 0.005592 / 0.100717 | +0.5% | silent |
| HDR10 remux | `hevc_nvenc` | the same | 9, of 22 and 33 frames among them, none lowered | 13 to 15 (14.22) | 93.863739 / 82.388989 | 0.016735 / 0.284516 | +15.0% | silent |
| ProRes master | `libx265` | the same | 9, 2 lowered | 11 to 25 | 94.288049 | 0.229641 / 1.716137 | 1.51 GiB to 30.24 MiB (the file) | silent |

The sizes are those of one 30 s excerpt of each remux against the excerpt's own video stream: `libx265` made the HDR10 one 5.3% larger and the Dolby Vision one 0.5% larger, `hevc_nvenc` the HDR10 one 15.0% larger. Two excerpts, one of each disc: no figure of what HDR content costs.

Read apart from sptenc, with `ffprobe`, on the raw streams of the outputs:
- **The HDR10 remux:** with `libx265`, the container held the source's mastering display, and every one of the 10 keyframes the source's mastering display and light level in its SEI, and the PQ transfer, BT.2020's primaries and matrix; with `hevc_nvenc` (no lookahead in any of its 35 encode commands), every one of its 9 keyframes the source's mastering display, and no light level SEI on any.
- **The Dolby Vision remux:** the warning printed once, before the detection (`… carries Dolby Vision (profile 7, compatibility 6) dynamic metadata, which sptenc does not carry: the output is HDR10, its base layer and static metadata`, a build that did not name the enhancement layer yet), the tag `sptenc_hdr_dynamic_metadata_dropped=Dolby Vision`. The output's stream held the mastering display and the light level and no configuration record; it held no NAL unit of type 62 or 63 (`filter_units=pass_types=62-63` kept 0 bytes, where it kept those of both types from the excerpt), no frame any Dolby Vision side data, and every one of its 7 keyframes the source's mastering display and light level. sptenc encoded the base layer, the frames ffmpeg's HEVC decoder outputs (736 counted, the excerpt's 736). That this enhancement layer carries no picture data is inferred from its size alone.
- **The ProRes master:** the CAMBI gate walked a segment of 2 frames from QP 35 to 12 (the banding added 3.71 at QP 35 where the source rates 0, 0.58 at QP 12; fidelity 100 at every QP from 30 down) and one of 7 frames from 20 to 11. Its output declares the limited range, PQ, BT.2020's primaries and matrix, and no mastering display nor light level, in its container and on its 9 keyframes: nothing is invented. The excerpt was written without the timecode track of the master: with it, the remux failed after the search (`Only audio, video, and subtitles are supported for Matroska`, ffmpeg's exit status 234), a failure of every source holding such a data track then, not of HDR ones, which the remux has left out since (MANUAL.md, Output).
- **`vmaf`** of the HDR10 remux's excerpt against the `libx265` output: `hdr_vmaf_v1.1.8_1d5h_2160`, the banding in a pass of its own read with PQ's transfer, no warning, and the figures of the encode's final VMAF to every printed digit.

Earlier runs on the same two remuxes, their first packets, at commits of the implementation: the HDR10 remux's first 64 packets (up to its next keyframe) with `libx265`, status 0, one scene, QP 34 in 5 attempts, a fidelity harmonic mean of 93.38, no banding added on its dark opening frames; its first 24 packets, status 0, 2 passes of the model and 2 banding passes; the Dolby Vision remux's first 24 packets, status 0, the warning once, the output holding no configuration record and the source's mastering display and light level in the SEI of its first frame.

### The banding pass on real content

With an HDR model the banding is measured in a pass of its own, where an SDR run measures it with the score. On the runs of the HDR10 remux's excerpt above, each pass of the search timed from the line announcing it to the line giving its result, summed over the 4 workers. The machine ran other work at the same time (load averages of 88 to 102, the runs overlapping in part), so the times are indicative only.

| Run | Score passes | Banding passes | Final VMAF: score pass / banding pass |
|---|---|---|---|
| `libx265` | 38, 631 s for 3,018 frames: 4.8 frames/s a pass | 9, 64 s for 749 frames: 11.7 frames/s a pass | 165 s / 34 s |
| `hevc_nvenc` | 34, 1,097 s: 2.6 frames/s a pass | 9, 103 s: 7.3 frames/s a pass | 152 s / 20 s |
| `vmaf` of the `libx265` output | | | 203 s (fidelity and the original score) / 51 s |

In the `libx265` run, the banding passes, one per segment with no walk, added about 10% to the time the search spent in VMAF passes, and the second pass of the final VMAF about 21% to its first; the banding pass ran about 2.4 times as fast per frame as the pass of the model: indicative figures, from times measured under that load, which may change the two kinds of passes differently. The search lasted 18m45s with `libx265` and 8m11s with `hevc_nvenc`, by the timestamps of the logs, the runs overlapping under different loads: the two durations are not comparable.

### Dolby Vision RPUs and the frames they belong to

Which RPU belongs to which frame, on `libx265` streams of 320x192 written for the purpose (PQ, b-frames, open GOPs of 24 frames, x265's preset `fast` unless a row says `slow`), each frame given an RPU of its own by dovi_tool 2.3.5's `generate` (its L1 average differing from frame to frame), injected by `inject-rpu` and muxed by mkvmerge v82.0, ffmpeg's master build. The truth is each frame ffprobe decodes and the RPU of the packet holding its presentation timestamp; dovi_tool's order is that of `extract-rpu`, the last RPUs it gives against the frames in presentation order.

| Stream | Packets / frames | dovi_tool `extract-rpu`: RPUs extracted, misplaced |
|---|---|---|
| 400 frames, picture order counts on 8 bits (`log2-max-poc-lsb=8`), cut by a stream copy at 7.01 s, on the CRA picture of frame 144 (its count 144) | 259 / 256 | 259, 24 of the last 256 on other frames |
| The same, preset `slow` | 256 / 256 | 256, 23 |
| 192 frames, counts on 6 bits (`log2-max-poc-lsb=5`, which x265 wrote as 6), cut at 1.01, 1.5, 2.01, 3.01, 4.01 and 5.01 s | 192 / 192 to 99 / 96 | none misplaced |

dovi_tool sorts the RPUs by the picture order count it computes for each picture, in an unsigned 64-bit integer (hevc_parser 0.6.10, `src/hevc/slice.rs`, read, not run): a stream starting on a CRA picture whose count lies in the upper half of its range wraps there, and the pictures after the wrap sort before the others. Its `extract-rpu` has no option keeping the stream's order (`dovi_tool extract-rpu --help`, 2.3.5). sptenc reads the RPU of every packet itself (`ffmpeg.PacketRPUs`) and puts each on the frame of its packet's timestamp: on the first stream above, the 256 frames of `encode`'s output carry the RPUs of the uncut stream's last 256, each its own (`TestEncodeKeepsDolbyVisionHighPOCCut`).

Pictures no frame is shown of, each told by the frames ffprobe decodes:
- **A stream copy cut on a CRA picture (`-ss` 1.5 s, 96 frames):** 75 packets, 72 frames, the 3 leading pictures (RASL) without a presentation timestamp; with its FLAC audio, 2 of them without one and the third with one.
- **ffmpeg's segment muxer** cutting the same stream with its audio at 1.5 s, timestamps reset: 51 packets, 48 frames, the 3 leading pictures each with a presentation timestamp lower than the CRA picture's.
- **A BLA picture:** the second CRA picture of 96 frames rewritten as a BLA one (NAL unit type 16): 96 packets, all with a presentation timestamp, 93 frames, the decoder skipping the 3 leading pictures after it; sptenc's frame count then measured frames of 41 ms to 167 ms and `encode` refused the source as of a variable frame rate. The 400 frames above rewritten so at their third CRA picture: 400 packets, 397 frames.
- **An MP4 edit list:** the 96 frames cut at 1.5 s written to MP4: 75 packets, 60 frames; the packets the edit list starts before have negative presentation timestamps and decode to no frame.

The frames' own timestamps, as the decoder gives them, need `-copyts`: without it, an MPEG-TS file whose first video timestamp was 1.483333 s (its muxer's start) had its first frame counted at 0, and an MP4 file whose video an edit list moves 0.5 s later at 23.22 ms (`TestCountFramesTimestamps`; in another MPEG-TS file, a start time of 1.4 s and a first video timestamp of 1.589 s, the first frame at 0 too). With it, every frame came out at its packet's timestamp rescaled to microseconds: 143010 in 1/90000 at 1,589,000 µs, 18900 in 1/100000 (Matroska with audio) at 189,000 µs, 538 in 1/12800 (MP4) at 42,031 µs.

mkvmerge writes the mastering display of a Matroska video track in 4-byte floats, where ffmpeg writes 8: a minimum luminance of 0.0001, the value the test clips declare, came back from the file mkvmerge wrote as 9.999999747378752e-05, float32(0.0001); the values in the HEVC stream's SEI are the source's bytes.

### Dolby Vision kept on excerpts of real content

`encode -e hevc_nvenc -C 6` at the default profile, sptenc built from the working tree of 2026-12-25 over `9ab8dc9`, dovi_tool 2.3.5 and MKVToolNix v82.0 in the `PATH`, ffmpeg's master build, the RTX 5090 of the first machine; other work ran on the machine at the same time. Two excerpts of UHD Blu-ray remuxes cut by mkvmerge, deleted after the runs:
- **A profile 7 MEL remux:** 981 frames (40.9 s), its first packet an IDR picture.
- **A profile 7 FEL remux carrying HDR10+:** 953 packets, 951 frames (39.8 s), its first packet a CRA picture followed by 2 leading pictures whose timestamps (0 and 42 ms) are below its own (83 ms).

| Excerpt | Said before the search | Segments, QPs | Fidelity, harmonic mean / worst frame | Output | Video against the excerpt |
|---|---|---|---|---|---|
| MEL | `Keeping Dolby Vision as profile 8.1 (source profile 7 MEL), the RPUs of its 981 packets read` | 10, 13 to 16, none lowered by the CAMBI gate | 93.677807 / 88.330648 | `Dolby Vision kept: profile 8.1, 981 RPUs`, status 0 | 259.24 MiB to 323.51 MiB (the files, +24.8%) |
| FEL with HDR10+ | the warning of HDR10+ dropped, the line keeping Dolby Vision from `source profile 7 FEL`, the warning of the full enhancement layer, `Left out the RPUs of 2 packets the decoder shows no frame of` | 14, 12 to 23, 4 lowered by the CAMBI gate and 1 a CAMBI best effort (the cache holding the first run) | 94.902988 / 81.456454 | `Dolby Vision kept: profile 8.1, 951 RPUs`, status 0 | 320.78 MiB to 101.22 MiB (the files) |
| MEL, no dovi_tool in the `PATH` | the warning of the dynamic metadata and enhancement layer dropped, `Dolby Vision is not kept: dovi_tool is needed to keep it (…)` | the same as the first run | 93.677807 / 88.330648 | status 0, tagged `sptenc_hdr_dynamic_metadata_dropped=Dolby Vision`, no configuration record | 259.24 MiB to 323.34 MiB |

Read apart from sptenc: the RPUs of the frames ffprobe decodes from each output, in presentation order, against those of each excerpt read the same way and converted by `dovi_tool editor` (mode 2): equal, 981 of 981 and 951 of 951. Both outputs declare profile 8, compatibility 1, no enhancement layer, hold no NAL unit of type 63, and are tagged `sptenc_hdr_dolby_vision` (`profile 8.1 from source profile 7 MEL, RPUs converted by mode 2, dovi_tool 2.3.5, mkvmerge v82.0`, `… 7 FEL …`), the second also `sptenc_hdr_dynamic_metadata_dropped=HDR10+`; the end check of static metadata printed nothing, and no `.unchecked.mkv` file was left beside them. The run without dovi_tool chose the same QPs and the same fidelity figures; its output is 170,601 bytes smaller than the one keeping Dolby Vision, whose 981 RPUs take 160,874 bytes with their start codes, and whose HEVC stream stripped of them is 4,885 bytes larger, the parameter sets mkvextract writes in-band before keyframes whose packets hold none (`hevc_nvenc`'s). That `hevc_nvenc` made the first excerpt larger than its source at the default gate is that excerpt's figure, not one of Dolby Vision sources.

The line said before the search is quoted as that build printed it: it now counts the RPUs and the packets apart (`…, 981 RPUs read from its 981 packets, …`). That build checked the stream carrying the RPUs against the encodes packet by packet, NAL units of the types it adds and of the parameter sets and SEI messages taken out of both; the check unit by unit that replaced it was not run on these excerpts.

The check unit by unit was run on 10 s excerpts of the same two remuxes, cut by mkvmerge from 40 min in, and of a third, an HDR10 UHD Blu-ray remux of a live-action film without Dolby Vision, with `hevc_nvenc -C 6` and with `libx265`, each run from an empty cache, ffmpeg's master build, dovi_tool 2.3.5, MKVToolNix v82.0, on 2026-12-25:

| Excerpt | Encoder | Segments | Said | Frames whose RPU, read apart from sptenc, is the excerpt's converted by mode 2 |
|---|---|---|---|---|
| MEL, 240 packets, 240 frames | `hevc_nvenc` | 2 | `Dolby Vision kept: profile 8.1, 240 RPUs`, status 0 | 240 of 240 |
| MEL | `libx265` | 2 | the same, status 0 | 240 of 240 |
| FEL with HDR10+, 248 packets, 246 frames | `hevc_nvenc` | 5, one lowered by the CAMBI gate from QP 20 to 12 | `Left out the RPUs of 2 packets the decoder shows no frame of`, `Dolby Vision kept: profile 8.1, 246 RPUs`, status 0 | 246 of 246 |
| FEL with HDR10+ | `libx265` | 5, one lowered from QP 21 to 20 | the same, status 0 | 246 of 246 |

Read apart: ffmpeg copied the video of each file keeping its RPU NAL units alone (`filter_units=pass_types=62`), each packet took the presentation timestamp ffprobe lists for the file's own packet in the same place, and the RPUs of the timestamps of the frames ffprobe decodes, in their order, were compared byte for byte with the excerpt's, read the same way and converted by `dovi_tool editor` (mode 2). Every output declared profile 8, compatibility 1, no enhancement layer, and nothing was left beside it or in its temporary directory. The HDR10 excerpt, encoded the same way by sptenc built from the tree before Dolby Vision was kept (`9ab8dc9`), came out with the same packets, video and audio (`ffmpeg -map 0 -c copy -f framemd5`), with both encoders, its tags the same but for sptenc's version and the date of the statistics tags.

### HDR10+ kept from the source

What hdr10plus_tool 1.7.2 does with streams that do not carry one HDR10+ message per frame, on `libx265` streams of 64x64 written for the purpose (PQ, b-frames, HDR10+ given by `dhdr10-info`, each frame's own unless a row says otherwise), ffmpeg's master build, on 2026-12-25:

| Stream | hdr10plus_tool | Result |
|---|---|---|
| 108 frames, the prefix SEI NAL units of access units 50 to 59 removed | `extract --skip-reorder` | exit status 0, 108 entries, the 10 of those access units each the entry of access unit 49 |
| 12 frames given one entry, which `libx265` writes on the first access unit alone | `extract --skip-reorder` | 12 entries, all the same |
| 12 frames whose messages are of application version 0 | `extract` | `Error: File doesn't contain dynamic metadata`, exit status 1 |
| 108 frames, 100 entries | `inject` | exit status 0, `Warning: mismatched lengths. video 108, HDR10+ JSON 100`, `Metadata will be duplicated at the end` |
| 12 frames, 108 entries | `inject` | exit status 0, `Metadata will be skipped at the end to match video length`, 12 entries in the stream written |
| An AV1 stream (`libsvtav1`) | `extract`, as a file; as a pipe of IVF; as a pipe of OBUs | `Invalid input file type`; `Invalid PPS index`; `File doesn't contain dynamic metadata`: exit status 1 each |

Neither the encodes nor the master carry HDR10+ by themselves: a 12-frame clip carrying it on every frame, encoded by `libx265` and by `hevc_nvenc` and written to FFV1, gave 0 frames with HDR10+ side data, with ffmpeg 9.0.2 and the master build. The order of the entries: on the 400-frame stream of "Dolby Vision RPUs and the frames they belong to" given an HDR10+ message of its own on every frame and cut the same way (259 packets, 256 frames), hdr10plus_tool's `extract`, which orders its entries by the picture order counts it computes, gave 259 entries of which 24 of the last 256 were not the frames' (`TestEncodeKeepsHDR10PlusHighPOCCut`); `--skip-reorder` keeps the stream's order, which sptenc puts on the frames by their timestamps.

The one read of the source: five-minute stretches (`-ss <offset> -t 300`) of the profile 7 FEL remux carrying HDR10+ of "Dolby Vision kept on excerpts of real content", read from a Windows drive under WSL2 (drvfs), each stretch read once (2026-12-25, one run each, not verified out of the page cache), ffmpeg's master build copying the video as a raw HEVC stream with an access unit delimiter per packet (`hevc_metadata=aud=insert`), the bytes counted as they left it (MB are 10^6 bytes):

| Read | From | Bytes of the stream | Time | Rate |
|---|---|---|---|---|
| As sptenc reads: the stream given to `hdr10plus_tool extract --skip-reorder -`, ffprobe listing the presentation timestamps of the packets of the same stretch at the same time | 1000 s | 2,115,857,879 | 19.46 s | 108.7 MB/s |
| As sptenc reads | 2200 s | 2,195,538,207 | 18.49 s | 118.7 MB/s |
| The stream given to hdr10plus_tool, no ffprobe | 3400 s | 2,132,230,974 | 16.48 s | 129.4 MB/s |
| ffmpeg alone, its output counted and thrown away | 1600 s | 2,173,040,386 | 13.95 s | 155.7 MB/s |
| ffmpeg alone | 2800 s | 2,155,777,701 | 12.75 s | 169.0 MB/s |

ffprobe listing the presentation timestamps alone over the stretch from 3800 s took 12.39 s. hdr10plus_tool's extraction of the stretch from 3400 s used 0.93 s of user CPU time and 1.77 s of system time, its resident memory 68 MB at most. Per byte, the read as sptenc makes it ran 24% to 36% slower than ffmpeg alone on these stretches, ffprobe reading the source beside it; a second read would cost the whole read again.

On excerpts of real content: `encode` at the default profile, sptenc built from the working tree of 2026-12-25 over `97d1bff`, hdr10plus_tool 1.7.2, dovi_tool 2.3.5 and MKVToolNix v82.0 in the `PATH`, ffmpeg's master build, the RTX 5090 of the first machine, each run from an empty cache; other work ran on the machine at the same time. Excerpts of the profile 7 FEL remux carrying HDR10+ of "Dolby Vision kept on excerpts of real content", cut by ffmpeg's segment muxer (a stream copy of the video and the first audio stream, timestamps reset), deleted after the runs:

| Excerpt | Encoder | Segments | Said | Frames whose HDR10+, read apart from sptenc, is the excerpt's frame's, byte for byte |
|---|---|---|---|---|
| 250 packets, 250 frames, its first packet an IDR picture | `hevc_nvenc -C 6` | 2, both lowered by the CAMBI gate | `Keeping HDR10+, 250 messages read from its 250 packets, …`, `HDR10+ kept: 250 frames`, `Dolby Vision kept: profile 8.1, 250 RPUs`, status 0 | 250 of 250 |
| 242 packets, 240 frames, its first packet a CRA picture followed by 2 leading pictures | `hevc_nvenc -C 6` | 4, one lowered from QP 20 to 12 | `Left out the RPUs of 2 packets …`, `Left out the HDR10+ metadata of 2 packets the decoder shows no frame of`, `HDR10+ kept: 240 frames`, `Dolby Vision kept: profile 8.1, 240 RPUs`, status 0 | 240 of 240 |
| 82 packets, 82 frames, its first packet an IDR picture | `libx265 -C 3` | 2, the first (1 frame) lowered from QP 21 to 17 | `Keeping HDR10+, 82 messages read from its 82 packets, …`, `HDR10+ kept: 82 frames`, `Dolby Vision kept: profile 8.1, 82 RPUs`, status 0 | 82 of 82 |

Read apart: ffmpeg copied the video of each file with an access unit delimiter per packet (`hevc_metadata=aud=insert`), a script of the test's own split the stream into NAL units, removed the emulation prevention bytes of the SEI NAL units and took the HDR10+ messages of the prefix ones (T.35, United States, Samsung, provider oriented code 1, application identifier 4), each packet took the presentation timestamp ffprobe lists for the file's own packet in the same place, and the messages of the packets of the frames ffprobe decodes, in presentation order, were compared byte for byte with the excerpt's, read the same way. Every packet of every output carried exactly one HDR10+ message; every output declared Dolby Vision profile 8, compatibility 1, no enhancement layer, each of its access units holding one RPU, and was tagged `sptenc_hdr_hdr10plus` (`from the source, hdr10plus_tool 1.7.2`, `…, the metadata of 2 packets showing no frame left out` for the second) beside `sptenc_hdr_dolby_vision`. The HDR10+ of these excerpts changes at scene boundaries alone: the 240 frames of the second hold 4 different messages, the first and the third a single one each, so an entry put on another frame would only show at those changes; the order is held frame by frame by the synthetic clips of the tests, each frame's message its own.

The HDR10 excerpt of "Dolby Vision kept on excerpts of real content" (10 s from 600 s in, 256 frames, 3 segments), encoded with `hevc_nvenc -C 6` by sptenc built from that tree and from `97d1bff`, the tree before HDR10+ was kept, came out with the same packets, video and audio (`ffmpeg -map 0 -c copy -f framemd5`), its tags the same but for sptenc's version and the date of the statistics tags.

On windows/amd64 (Windows 10.0.26300, through WSL2 interop, 2026-12-25): the tests of `hdr10plustool`, the extraction fed through its standard input among them, and of `ffmpeg`'s reading of the packets passed with hdr10plus_tool 1.7.2's Windows build; `sptenc check` found it in the `PATH` (and MKVToolNix v100's mkvmerge), and, run from a directory holding `hdr10plus_tool.exe` with none in the `PATH`, refused it with the hint naming `--hdr10plus-tool-path .\hdr10plus_tool.exe`. No `encode` keeping HDR10+ was run there.

On darwin/arm64 (the M4 Max, macOS 27.2.1, 2026-12-28, ffmpeg `N-131011-gd65878e7c9`): the tests of `hdr10plustool`, `dovitool`, `ffmpeg` and `cmd/sptenc` that read and keep HDR10+ and Dolby Vision passed with hdr10plus_tool 1.7.2, dovi_tool 2.3.5 and MKVToolNix v104.0, their encodes made by `libx265` from synthetic clips; the one of `hevc_nvenc` was skipped. On 2026-12-30, on the same machine and with the same programs, the 16 tests of `cmd/sptenc` that run `encode` on such clips and read what it kept (`TestEncodeKeepsDolbyVision` and the others of that name, those of HDR10+ and `TestEncodeHDR10PlusOutputChecked`) passed with `hevc_videotoolbox` in place of `libx265` and `hevc_nvenc`, a change made for that run alone: each frame of the output has its own RPU and its own HDR10+ message. No real content was run there.

### Packets before the first keyframe

A source cut between two keyframes by a stream copy starts with packets before its first keyframe, which decode to no frame. The stream: `libx265` (`-preset slow`, `bframes=4:b-pyramid=1:keyint=24:min-keyint=1`), 96 frames of `testsrc2` at 320x192, PQ, a white frame every 24, an HDR10+ message of its own on every frame (`dhdr10-info`, its first MaxScl 4000 plus the frame's index), muxed by mkvmerge v82.0 at 24 fps, then copied by ffmpeg without its first 5 packets in decode order (`noise=drop=lt(n\,5)`); ffmpeg's master build, hdr10plus_tool 1.7.2, 2026-12-25:

| Stream | Packets ffprobe lists | Copied by `-c:v copy -bsf:v hevc_metadata=aud=insert` (access unit delimiters) | The same with `-copyinkf` | Frames decoded | hdr10plus_tool `extract --skip-reorder -` given the copy with `-copyinkf` | Given the parameter sets of the first keyframe first |
|---|---|---|---|---|---|---|
| The stream, 96 frames | 96 | 96 | 96 | 96 | 96 entries | 96 entries, the same JSON file (`cmp`) |
| Cut, its first keyframe the 19th packet | 91 | 73 | 91 | 73 | `Error: Invalid PPS index`, exit status 1 | 91 entries |

The parameter sets are what `ffmpeg.HEVCParameterSets` writes (`-frames:v 1 -c:v copy -bsf:v hevc_mp4toannexb,filter_units=pass_types=32|33|34`): the VPS, SPS and PPS of the file's decoder configuration record. A 64x64 stream of 96 frames cut the same way, without HDR10+, listed 91 packets, of which ffmpeg copied 75 without `-copyinkf` and 91 with it. On three sources starting on a keyframe (two synthetic clips of 96 frames, open and closed GOP, and an excerpt of the profile 7 FEL remux carrying HDR10+ of "Dolby Vision kept on excerpts of real content", 66 packets), hdr10plus_tool gave the same JSON file, byte for byte, with the parameter sets written before the stream and without them (96, 96 and 66 entries): `hevc_mp4toannexb` writes the same sets again before the first keyframe. On cut sources whose first packet is not a keyframe, it refused the stream without them (`Invalid PPS index` on the synthetic cuts, `Invalid SPS index` on a cut of that excerpt) and gave one entry per packet with them (91, 61 and 66 entries); on the synthetic cut the entries are the uncut stream's from its 6th packet, in decode order.

`encode` (`libx265`) of the same kind of stream carrying Dolby Vision profile 8.1 and HDR10+ on every frame (`TestEncodeKeepsDynamicMetadataCutBeforeKeyframe`, 91 packets, 73 frames): before the readers copied those packets, both were dropped, `ffprobe lists 91 packets, ffmpeg read 73`, status 0; since, both kept, the RPUs and HDR10+ of 18 packets left out, and each of the 73 frames of the output carrying its own source frame's RPU and message, read apart from sptenc. Cuts of real remuxes, `hevc_nvenc` and `libx265`: an excerpt of the FEL remux carrying HDR10+ of 61 packets whose first keyframe, a CRA picture followed by 2 leading pictures, is the 15th, 16 packets left out and 45 frames keeping both; an excerpt of the MEL remux of 35 packets whose first keyframe, an IDR picture, is the 20th, the RPUs of 19 packets left out and 16 frames keeping Dolby Vision, the RPUs compared with the source's converted by dovi_tool's mode 2.

`dump_extra=freq=all` (after `hevc_mp4toannexb`, before `hevc_metadata=aud=insert`) writes the parameter sets and SEI NAL units of the record before every packet: on the cut above, a VPS, an SPS and a PPS before each of the 91 packets and 96 prefix SEI NAL units more than the copy without it (202 against 106), and on the same cut with an access unit delimiter at the start of every packet, as dovi_tool's injection writes them, 182 delimiters for 91 packets, where `hevc_metadata=aud=insert` alone gave 91.

Packets before the first keyframe coded with other parameter sets than the file declares are not read. Two `libx265` streams of 44 and 48 frames, the first with `sao=0:weightp=0:open-gop=0`, the second with `sao=1:weightp=1:temporal-mvp=0:log2-max-poc-lsb=6:open-gop=0`, joined (`cat`) and muxed by mkvmerge, whose decoder configuration record holds the second one's parameter sets, then cut 30 packets in: 62 packets listed, the first keyframe (the second stream's IDR picture) the 15th, 48 frames decoded. Copied with `-copyinkf`, `hevc_metadata` printed `Failed to read access unit from packet` 11 times and dropped those packets, ffmpeg ending with status 0, 51 access unit delimiters; hdr10plus_tool, given the first keyframe's parameter sets first, gave 51 entries. sptenc dropped HDR10+ on the count, `ffprobe lists 62 packets, ffmpeg read 51` (`ffmpeg read 48` before the readers copied those packets).

## An HDR source through the SDR models

What `encode` did with a PQ source scored by the SDR models, before it refused HDR sources and then scored PQ ones with the HDR models (see [PQ sources and the HDR models](#pq-sources-and-the-hdr-models) and [HDR sources](MANUAL.md#hdr-sources)), and what CAMBI measures on it with the transfer of SDR pictures, its default (`eotf` `bt1886`), and with PQ's.

- **Machine:** the first one of [Setup](#setup) (AMD Ryzen 9 9950X3D, NVIDIA RTX 5090 with driver 621.47, Linux under WSL2), ffmpeg `n9.0.2-22-g46d8f462ee-20261001` (`ffmpeg -version`, its libvmaf's version not recorded), on 2026-12-24.
- **sptenc:** built from commit `82f5015` in a worktree of its own (`go build ./cmd/sptenc`), the last commit before `encode` refused HDR sources.
- **Content:** the first 2 s (48 frames) of a 2160p upscale of an animated episode made by an AI upscaler's HDR model: ProRes 422 HQ, 3840x2160, 10-bit 4:2:2, 24000/1001 fps, declaring BT.2020 primaries, the PQ transfer, BT.2020's non-constant luminance matrix and the limited range, with no mastering display nor content light level. Cut by a stream copy (`ffmpeg -i <source> -t 2 -map 0:v:0 -c copy excerpt.mov`).
- **Run:** `sptenc --debug encode -e hevc_nvenc -s <empty directory> -t <empty directory> excerpt.mov out.mkv`, every other setting at its default (fidelity harmonic mean 93, CAMBI mean 1, one segment at a time). No duration is given: the clock of this machine runs skewed (see [Setup](#setup)), and none was read from real-time timestamps.

It selected `vmaf_v1.0.16_1d5h_2160`, kept the excerpt in one segment and ended with status 0. The VMAF search found QP 16 (fidelity harmonic mean 93.544, QP 17 failing at 92.700), and the CAMBI gate walked the segment from 15 down to 1, where it passed (18 attempts in all): an output of 34,272,857 bytes (32.68 MiB) for the 2 s, declaring the source's primaries, transfer and matrix. The final VMAF gave fidelity 100 on every statistic, CAMBI rating the source 2.19192 and the encode 3.17648 on average over the frames, the banding added +0.984559 on average and +1.466286 on the worst frame.

Then each encode of that run's temporary directory (its FFV1 master, `seg_000000.mkv`, and the encodes at QPs 1 to 17), scored again in software against the master, one pass per transfer, with the pass of the search and the transfer set on the full-reference CAMBI:

```
ffmpeg -r 24000/1001 -i seg_000000_qpNNN.mkv -r 24000/1001 -i seg_000000.mkv -filter_complex \
  "[0:v]setpts=PTS-STARTPTS[distorted];[1:v]setpts=PTS-STARTPTS[reference];[distorted][reference]libvmaf=\
  model=version=vmaf_v1.0.16_1d5h_2160\\:cambi.cambi_max_val=0:feature=name=cambi\\:full_ref=true\\:\
  cambi_high_res_speedup=1080\\:cambi_vis_lum_threshold=0.06\\:cambi_eotf=<bt1886|pq>:log_fmt=json:log_path=…" -an -f null -
```

These passes give, to the last digit of the reports, the fidelity harmonic mean the run's own reports hold at every QP from 1 to 17, and the banding added read with the default transfer, its mean as its worst frame, at QPs 1 to 16, where the run measured it (its search decoded the encodes with NVDEC, these passes in software).

| QP | Size (bytes) | Fidelity (harmonic mean) | Added mean, default | Added mean, PQ | Added worst frame, default | Added worst frame, PQ |
|---|---|---|---|---|---|---|
| 1 | 34,269,910 | 100.000 | 0.9846 | 0.1886 | 1.4663 | 0.7064 |
| 2 | 28,369,311 | 99.975 | 1.1015 | 0.2790 | 1.5982 | 0.8176 |
| 3 | 23,796,846 | 99.820 | 1.1895 | 0.3466 | 1.6459 | 0.8204 |
| 4 | 19,376,127 | 99.553 | 1.3646 | 0.4937 | 1.8439 | 0.9365 |
| 5 | 14,907,230 | 99.121 | 1.5120 | 0.6254 | 2.0868 | 1.0250 |
| 6 | 12,242,235 | 98.784 | 1.6354 | 0.7328 | 2.2839 | 1.2260 |
| 7 | 9,535,386 | 98.361 | 1.7444 | 0.8323 | 2.4788 | 1.5831 |
| 8 | 7,314,198 | 97.989 | 1.8424 | 0.9197 | 2.6813 | 1.8594 |
| 9 | 5,299,562 | 97.357 | 1.9467 | 1.0188 | 2.9130 | 2.1412 |
| 10 | 4,030,096 | 96.819 | 2.0740 | 1.1466 | 3.1372 | 2.4935 |
| 11 | 3,069,371 | 96.239 | 2.1896 | 1.2668 | 3.2821 | 2.7187 |
| 12 | 2,500,597 | 95.807 | 2.2369 | 1.3237 | 3.4055 | 2.7949 |
| 13 | 1,991,033 | 95.303 | 2.3620 | 1.4529 | 3.5573 | 3.0958 |
| 14 | 1,602,055 | 94.722 | 2.4401 | 1.5537 | 3.6769 | 3.4128 |
| 15 | 1,337,040 | 94.216 | 2.4852 | 1.6146 | 3.6976 | 3.4891 |
| 16 | 1,081,970 | 93.544 | 2.5212 | 1.6443 | 3.7381 | 3.5470 |
| 17 | 885,574 | 92.700 | 2.5789 | 1.6996 | 3.7679 | 3.5805 |

CAMBI rated the master itself 2.1919 with the default transfer and 0.0682 with PQ's, in every pass. Read with PQ's transfer, the banding added falls under the default mean gate of 1 at QP 8 (0.9197) and stays under it below; the walk, which keeps the first QP passing from the top, would have stopped there, on an encode of 7,314,198 bytes against the 34,269,910 of QP 1 (read from the table, not run as a gate). The fidelity column is an SDR model scoring PQ pictures, a score Netflix calls not meaningful ([VMAF v1 models](https://github.com/Netflix/vmaf/blob/master/resource/doc/models_v1.md)). One excerpt, one encoder.

## Chroma locations

On 2026-12-25, on the first machine (its RTX 5090), with ffmpeg 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`) and ffmpeg's master build of 2026-12 (`N-130592-g2f9b44c128-20261223`), both on every run below unless one is named. A chroma location says where the chroma samples of a 4:2:0 picture sit against its luma ones (`left`, `topleft`, `center` and three others, ffprobe's names). Each file's was read three ways: what the bitstream of its first keyframe declares (the `trace_headers` bitstream filter: HEVC's `chroma_loc_info_present_flag` and `chroma_sample_loc_type`, AV1's `chroma_sample_position`, 1 for `left`, 2 for `topleft`, 0 for unknown), what ffprobe gives for its stream (the Matroska track), and for its first decoded frame.

### What the encoders write

FFV1 masters of 48 frames of `testsrc2`, 640x360, 24000/1001 fps, 10-bit 4:2:0, written by `FFV1VideoMaster` from clips declaring `topleft`, `left` and `center`, and the master 9.0.2 writes of an 8-bit `topleft` clip, which declares none (see the next section). Each encoded with sptenc's arguments at a QP of 30 (`libsvtav1` at preset 8 instead of 3), as they were, with the encoders' `-chroma_sample_location` output option set to the master's location, and with the bitstream filter of the codec (`hevc_metadata=chroma_sample_loc_type=N`, `av1_metadata=chroma_sample_position=…`). The same on both builds:

| Encoder | Master declaring `topleft`: bitstream / stream / frame | With `-chroma_sample_location` | With the bitstream filter |
|---|---|---|---|
| `libx265` | type 2 / `topleft` / `topleft` | the same | the same, the same packets |
| `libsvtav1` | position 2 / `topleft` / `topleft` | the same | the same, the same packets |
| `hevc_nvenc` | flag 0 / `topleft` / `left` | the same, the same packets | type 2 / `topleft` / `topleft`, the same packets, the SPS of the track's `hvcC` changed |
| `av1_nvenc` | position 0 / `topleft` / `topleft` | the same, the same packets | position 2 / `topleft` / `topleft`, other packets (the sequence header, in-band), the same pictures |

- **A master declaring `left`:** `libx265` type 0 and `libsvtav1` position 1, the bitstream filter changing no packet; `hevc_nvenc` flag 0 and `av1_nvenc` position 0, type 0 and position 1 with the filter.
- **A master declaring `center`:** `libx265` type 1, the same packets with the filter; `libsvtav1` and `av1_nvenc` position 0, unknown, their stream `center`, the same packets with the filter set to unknown; `hevc_nvenc` flag 0, type 1 with the filter.
- **A master declaring none:** `libx265` flag 0 and `libsvtav1` position 0, their stream and frame read as `left` and unspecified; given `-chroma_sample_location topleft`, type 2 and position 2. The NVENC encoders as from a master declaring `topleft`.
- `hevc_nvenc` writes its parameter sets into the `hvcC` of the Matroska track alone: an encode of 120 frames with 3 keyframes held one SPS, the extradata's, the same extradata at QP 20 and QP 40 (`init_qp_minus26` 0); written as a raw HEVC stream, it repeats them before every keyframe. So its bitstream filter changes the track's `hvcC` and not the packets (`-c copy -f framemd5` the same).
- `hevc_nvenc`'s stream declared `topleft` where its bitstream declared nothing: its Matroska track takes the location of the frames, its bitstream none, and a decoder reads the bitstream (the frame `left`).
- **VideoToolbox's chain**, without VideoToolbox: a `libx265` encode with its parameter sets out of band (`+global_header`, as VideoToolbox writes them) through `hevc_metadata=chroma_sample_loc_type=2,dump_extra`: every in-band SPS declared type 2, on both builds. D3D12VA was not run; `hevc_vaapi` was, [on another machine](#the-colours-and-the-chroma-location-hevc_vaapi-writes).
- **`hevc_videotoolbox`**, on 2026-12-28 on the machine of [The colours VideoToolbox writes](#the-colours-videotoolbox-writes), FFV1 clips of 300 frames of the same `testsrc2`, 2 keyframes: with `dump_extra` alone, `chroma_loc_info_present_flag` 0 in its 3 parameter sets whether the clip declares `topleft`, `left` or `center`, its stream declaring the clip's and its frame `left`; with `hevc_metadata=chroma_sample_loc_type=N,dump_extra`, the clip's location in the 3 parameter sets, the stream and the frame, the same pictures.

### What the master declares

The master of a 4:2:0 source is its pictures converted to `yuv420p10le` (`-pix_fmt`). On clips of 48 frames of 640x360:

| Source | 9.0.2's master | The master build's master |
|---|---|---|
| 8-bit, `topleft` | none | `topleft` |
| 8-bit, `left` | none | `left` |
| 10-bit, `topleft` | `topleft` | `topleft` |

Three ways of having 9.0.2's master declare the location were run on the three: `scale=out_chroma_loc=<location>,format=yuv420p10le`, `format=yuv420p10le,setparams=chroma_location=<location>`, and the output option `-chroma_sample_location <location>`. Each declared it with the pictures of the master without it, on both builds (the same MD5 of the decoded frames). On 4:2:2 sources none is right on both builds. Two 4:2:2 clips of the same pictures, one declaring `topleft` and the other `left`: the master build converted each from its own location, into different pictures declaring it; 9.0.2 converted both into the pictures the master build gives the `left` one, declaring none. With `-chroma_sample_location topleft`, 9.0.2 declared `topleft` over those `left` pictures; with `scale=out_chroma_loc=topleft` it wrote pictures of neither build's conversion.

### VMAF across two locations

ffmpeg's master build negotiates the chroma location between the filters of a graph: two inputs of libvmaf declaring different locations get a scale filter inserted before libvmaf (`auto-inserting filter 'auto_scale_0'` at `-loglevel verbose`), which resamples one input's chroma into the other's location. 9.0.2 inserts none. Fidelity of `vmaf_v1.0.16_3d0h` at 640x360:

| Pair | Read as | Master build | 9.0.2 |
|---|---|---|---|
| The `hevc_nvenc` encode at QP 30 of the `topleft` master (48 frames), against it | as declared | 94.321519 | 95.377532 |
| The same | both relabelled `unspecified` | 95.377532 | 95.377532 |
| The `libx265` encode of the same master | either way | 97.863896 | 97.863896 |
| The same pictures declaring `left`, against them declaring `topleft` (12 frames) | as declared | min 99.48732, harmonic mean 99.957077 | 100 |
| The same | both relabelled `unspecified` | 100 | 100 |

A relabel must come after the conversions of the graph that read the location. A 4:2:2 clip declaring `topleft` against its `libx265` encode, the encode made by ffmpeg's own conversion of the clip to `yuv420p10le` (harmonic mean, master build):

| Reference | Harmonic mean |
|---|---|
| The clip converted beforehand as the encode was (`-pix_fmt yuv420p10le`) | 97.733164 |
| The clip, as declared | 97.733164 |
| The clip, relabelled `unspecified` before ffmpeg converts it to 4:2:0 | 96.561671 |
| The clip, converted to `yuv420p10le` in the graph, then relabelled | 97.733164 |

The same clips declaring `left` or none scored 98.112945 every way on both builds, and so did the `topleft` one with 9.0.2.

The same order on another clip, 12 frames of 640x360 `testsrc2` in 4:2:2 declaring `topleft`, against its encode by sptenc's `libx265` function at QP 30 (preset medium; `TestVMAFCompute422ReferenceSitedAsItsEncode`): with the master build, a harmonic mean of 97.015266 against the clip converted in the graph and against the clip converted beforehand, 96.054881 against the clip with the relabel moved to the start of each input's chain; with 9.0.2, 96.967926 against both, either way.

An input sptenc subsamples itself, an RGB one or a full chroma reference against a 4:2:0 file, is sited where its filter says, the left by default. 12 frames of 640x360 `testsrc2` in RGB (`gbrp10le`, BT.709) as the reference, against the same pictures converted to 4:2:0 with the chroma sited in the center and declaring it, both inputs relabelled (`TestVMAFComputeSubsampleChromaLocation`), with the master build (with 9.0.2 the RGB reference subsampled on the left scored the same minimum, 99.620606, and the test passes):

| Reference | Subsampled on the left | Subsampled in the center |
|---|---|---|
| RGB | minimum 99.620606, harmonic mean 99.968275 | 100 on every frame |
| Its 4:4:4 conversion | minimum 99.620666, harmonic mean 99.96828 | 100 on every frame |

Against the conversion sited `topleft` that RGB clip scored 100 either way, and so did a conversion sited `left`. Before the relabel, the master build resampled the left-sited reference into the other file's location itself. `vmaf` subsamples such a file where the other file declares its chroma: run as a command on 12 frames of the same pictures written by `testsrc2` at 0.5 s, the RGB reference and its 4:4:4 conversion scored 100 on every frame against the conversion sited in the center, and a minimum of 99.60289 and 99.598703 when subsampled on the left (master build; `TestVMAFSubsamplesAtTheOtherFilesLocation`).

`vmaf` can not convert a location the way it converts a matrix: given an input and an output location, ffmpeg's scale filter resampled the chroma of a 640x360 clip from `topleft` to `left` with the master build, and with 9.0.2 handed back the very pictures (the same MD5) declaring `left`.

Decoded by NVDEC and in software, the outputs of three runs of the next section (the `topleft` 8-bit 640x360 one, the 1080p one and the HDR10 remux's excerpt, all `hevc_nvenc` with the change) gave the same fidelity statistics in `vmaf` (minimum, percentiles, means, maximum), those of the encode's own final VMAF.

### The search before and after

sptenc at commit `9ab8dc9` against the change (every encode declaring the location of its input in its bitstream, both inputs of libvmaf relabelled, the master declaring the source's location), the default profile, empty cache and temporary directories, `-C 1`.

Synthetic sources of 108 frames, three scenes of 36 frames each (`testsrc2`, `mandelbrot`, `smptehdbars` with noise), 640x360, 24000/1001 fps: H.264 8-bit declaring no location (decoded as `left`), H.264 8-bit declaring `topleft`, HEVC 10-bit `topleft`, H.264 8-bit `center`. Four encoders, two builds, 64 runs, every one ending with status 0, no warning of a chroma location:
- **The source declaring no location:** the same QPs, final VMAF and decoded pictures (the MD5 of every frame) on all 8 pairs. The same packets (`-c copy -f framemd5`) on every HEVC pair: with `hevc_nvenc` on both builds and `libx265` with 9.0.2, whose master declared none, the location now declared, `left` (type 0), is in the SPS of the track's `hvcC` alone. Other packets with `av1_nvenc` on both builds and `libsvtav1` with 9.0.2, the location, `left` (position 1), being in the sequence header, which is in-band; the same packets with `libsvtav1` on the master build.
- **`hevc_nvenc` with the master build, on the three other sources:** the QP of the first scene rose from 32 to 33 on each, and of the third from 21 to 22 on the `center` source.

| Source | QPs, before → after | Fidelity harmonic mean | Output |
|---|---|---|---|
| 8-bit `topleft` | 32, 25, 21 → 33, 25, 21 | 93.495101 → 93.739874 | −0.35% |
| 10-bit `topleft` | 32, 25, 22 → 33, 25, 22 | 93.254457 → 93.366601 | −0.38% |
| 8-bit `center` | 32, 25, 21 → 33, 25, 22 | 93.427137 → 93.366773 | −12.8% |

- **Every other pair:** the same QPs, final VMAF and decoded pictures; where the location is now written, the same packets and another `hvcC` for HEVC (`hevc_nvenc` with 9.0.2, `libx265` with 9.0.2 on the 8-bit sources), other packets for AV1 (`av1_nvenc` on the `topleft` sources, `libsvtav1` with 9.0.2 on the 8-bit `topleft` one).
- **Every output after the change** declared its source's location in its bitstream, its stream and its first frame, but the AV1 ones of the `center` source: unknown in their bitstream, `center` in their stream.

Two clips of 24 frames of 1080p `testsrc2`, written by `libx265` at QP 10 from pictures subsampled at `topleft`, one SDR declaring `topleft` and the same pictures declaring `center`, and a PQ one (BT.2020, `topleft`), with `hevc_nvenc` on the master build, one segment each:

| Source | Before | After |
|---|---|---|
| SDR, `topleft` | QP 32, 93.46531, 404,348 bytes | QP 33, 93.063593, 341,250 bytes |
| SDR, `center` | QP 32, 92.972637, 404,344 bytes | QP 33, 93.063593, 341,250 bytes |
| PQ, `topleft` (`hdr_vmaf_v1.1.8_3d0h`) | QP 0, best effort, 72.09833, 3,228,959 bytes | QP 16, 94.035627, 1,417,811 bytes |

Two excerpts of real content, 96 frames from 30 min in of the HDR10 remux and of the Dolby Vision remux of [Excerpts of real content](#excerpts-of-real-content), 2160p, PQ, declaring `topleft` as the discs do, re-encoded losslessly by `hevc_nvenc` with their timestamps numbered again (an excerpt cut by a stream copy held frames of up to 166 ms, refused as of a variable frame rate). `hevc_nvenc` on the master build, `hdr_vmaf_v1.1.8_1d5h_2160`: the same QPs (13 and 15 for the HDR10 one, 15 for the Dolby Vision one), harmonic means of fidelity of 93.397115 → 93.461755 and 93.603143 → 93.646529, the outputs 17 bytes larger, the location written into the bitstream.

## The colours VideoToolbox writes

On 2026-12-28, on the Apple M4 Max of [VideoToolbox](#videotoolbox), macOS 27.2.1 (build 26B131), Homebrew ffmpeg 9.1 with x265 4.3 and SVT-AV1 4.3.0; `libaom-av1` with ffmpeg's master build of 2026-12 (`N-131011-gd65878e7c9`), Homebrew's having none. Which colours of its input an encode declares in its bitstream, where a decoder reads them, and not in its Matroska track alone.

### Each value, by itself

One clip per value: `testsrc2`, 320x192, 24 fps, `yuv420p10le`, lossless, declaring that value for one property and BT.709 in limited range for the three others (`setparams`), in FFV1, the full range one in lossless H.264, FFV1 coming out limited. Each was encoded with the command of `HEVCVideoToolboxEncodeQP`, `-c:v hevc_videotoolbox -profile:v main10 -q:v 50 -g 250 -bf 1`, twice with `-bsf:v dump_extra` alone, then once with the value given to `hevc_metadata` before `dump_extra`. 300 frames make 2 keyframes, so 3 sequence parameter sets with the track's, all read with `trace_headers`. The two encodes, and the 3 sets of each, always agreed.

| Property | Declared by the input (its H.273 number) | Written by VideoToolbox alone |
|---|---|---|
| Range | `tv` (0), `pc` (1) | the same |
| Primaries | `bt709` (1), `bt470bg` (5), `smpte170m` (6), `bt2020` (9), `smpte431` (11), `smpte432` (12), `ebu3213` (22) | the same |
| | `bt470m` (4), `smpte240m` (7), `film` (8), `smpte428` (10) | **2, unspecified** |
| Transfer | `bt709` (1), `smpte240m` (7), `linear` (8), `iec61966-2-1` (13), `smpte2084` (16), `smpte428` (17), `arib-std-b67` (18) | the same |
| | `smpte170m` (6), `bt2020-10` (14), `bt2020-12` (15) | 1, `bt709`, the same curve |
| | `bt470m` (4), `bt470bg` (5), `iec61966-2-4` (11), `bt1361e` (12) | **2, unspecified** |
| | `log100` (9), `log316` (10) | no encode |
| Matrix | `bt709` (1), `smpte170m` (6), `smpte240m` (7), `bt2020nc` (9) | the same |
| | `bt470bg` (5) | 6, `smpte170m`, the same coefficients |
| | `fcc` (4) | **2, unspecified** |
| | `ycgco` (8), `bt2020c` (10), `smpte2085` (11), `chroma-derived-nc` (12), `chroma-derived-c` (13), `ictcp` (14), `ipt-c2` (15), `ycgco-re` (16), `ycgco-ro` (17) | no encode |

- **With the filter, each of the 33 values that encode is in the 3 parameter sets**, and the pictures are those of the encode without it (the checksums of the decoded frames).
- **The Matroska track declared the input's value every time**, with the filter or without it: read alone, it shows nothing lost.
- **No encode:** ffmpeg refuses to convert pictures declaring these 11 values to `p010le`, the format this encoder is given, so they never reach it.
- **ffmpeg says it as a warning**, `Could not set ycbcr matrix: -12902`, `Could not set color primaries: -12902` and `Could not set gamma level: -12900` for a clip declaring `bt470m` and `fcc`, which the `-loglevel error` of sptenc's commands does not print.
- **The other encoders**, on the same clips cut to 24 frames, read the same way: `libsvtav1` (preset 10) and `libaom-av1` (`-cpu-used 8`) wrote each of the 44 values, `libx265` (preset `ultrafast`) 41, refusing to encode the other 3 (`ebu3213`, `ycgco-re`, `ycgco-ro`).

### In whole encodes

`encode` at its defaults on two sources of 96 frames in two scenes (`testsrc2`, then `mandelbrot`), 640x360, 8-bit H.264, limited range: a file declaring `bt470m` primaries and transfer and the `fcc` matrix, and a pre-split directory of two segments declaring `bt470bg` for the three. sptenc built from commit `4a53410` with uncommitted changes, without the filter's colours, then with them:

| Source | Bitstream without: primaries, transfer, matrix | With | Pictures, QPs, VMAF tags, track |
|---|---|---|---|
| File, `bt470m` and `fcc` | 2, 2, 2 | 4, 4, 4 | the same |
| Directory, `bt470bg` | 5, 2, 6 | 5, 5, 5 | the same |

- The check at the end of `encode`, on the outputs without the filter's colours, warned of the three properties of the first and of the transfer of the second. On those with them, nothing.
- The same two sources with `libx265`, `libsvtav1` and `libaom-av1` (the last one not offered by the commands: a build of sptenc letting it through): every header declares the source's colours, and no warning.

### The input's container against its frames

48 frames of `testsrc2`, 640x360, in HEVC, whose bitstream declares `bt470bg` in full range and whose Matroska track declares BT.709 in limited range: ffmpeg decodes them to frames declaring the bitstream's. Encoded with `-q:v 80`, the filter given one or the other, the first picture converted to RGB by ffmpeg and compared with the input's:

| Colours given to the filter | Mean absolute difference, of 255 |
|---|---|
| The frames' | 0.1 |
| The track's | 13.71 |

### RGB and gray inputs

A frame of each software pixel format of ffmpeg 9.1, declaring `pc` and `bt709`, through `format=p010le`. 50 of the 253 formats could not be made or converted. Of the 203 others, the 118 YUV ones kept both. The 85 RGB, palette, gray, black and white and XYZ ones came out declaring neither, and the encodes of a full range RGB clip and of a full range gray one declare limited range. The black and white ones (`monob`, `monow`) came out at 0 and 1023, the two ends of the 10 bits, and the others in limited range. So the filter is given neither the range nor the matrix for them.

### A merge of both kinds

The two outputs of the `fcc` file above, the one with the colours in its bitstream first, merged by ffmpeg's concat demuxer (`-c copy`, 192 frames), decoded by ffmpeg's command line and compared frame by frame with the outputs alone: the 96 frames of the second part differ, ffmpeg reconfiguring its filters and converting them, where the bitstream goes from `fcc` to unspecified. With `-reinit_filter 0`, none differs. In the other order, none differs either way.

**What it does not settle.** One chip, one version of macOS and one of ffmpeg: what VideoToolbox accepts can change with each. Each value was tried with the others at BT.709, on synthetic pictures. Only ffmpeg read the outputs, no other player. `av1_vaapi` was not run; `hevc_vaapi` was, [on an Intel GPU](#the-colours-and-the-chroma-location-hevc_vaapi-writes), and the NVENC encoders and `hevc_d3d12va`, [on another machine](#hevc_d3d12va-on-an-nvidia-gpu).

## Gray sources in limited range

On 2026-12-28, on the machine of [The colours VideoToolbox writes](#the-colours-videotoolbox-writes), with the same two builds of ffmpeg: Homebrew's 9.1 and the master build `N-131011-gd65878e7c9`. Every figure below is the same with both. What becomes of a gray source in limited range whose container and pictures declare it, with the conversion ffmpeg picks alone, then with the filter sptenc gives it (`LimitedGrayToMasterFilter`).

### The conversion, every code

Every code of each depth, in a picture declaring limited range (`setparams=range=tv`), converted to `yuv420p10le`. Black and white are the codes 16 and 235 of 8 bits and theirs in the other depths, which must come out at 64 and 940. The error is the largest over all the codes, against the code brought to 10 bits by a division or a multiplication, in codes of 1023.

| Filter | Black, white from 8 bits | Error, 8 bits | 9 bits | 10 bits | 12 bits | 14 bits | 16 bits |
|---|---|---|---|---|---|---|---|
| ffmpeg's own: `format=yuv420p10le` | 119, 869 | 83 | 83 | 83 | 83.5 | 83.6 | 83.6 |
| The range named: `scale=in_range=tv` | 119, 869 | 83 | 83 | 83 | 83.5 | 83.6 | 83.6 |
| Full range declared, straight to 10 bits | 64, 943 | 3 | 1 | 0 | 1.25 | 1.81 | 1.89 |
| **The same through YUV of the source's depth: sptenc's** | 64, 940 | 0 | 0 | 0 | 0.75 | 0.94 | 0.98 |
| `zscale=rin=tv:r=tv`, the master build alone | 64, 940 | 0 | 0 | 0 | no picture | no picture | no picture |

The chroma is 512 everywhere. Homebrew's ffmpeg has no `zscale`, and the command given to the master build failed above 10 bits, which was not looked into.

### Masters and encodes

A clip of 12 frames, 320x192, of five flat bars at the 8-bit codes 16, 70, 124, 178 and 235, in FFV1. Brought to 10 bits, they are 64, 280, 496, 712 and 940. Mean luma of the middle of each bar, sptenc built from commit `1f2b23d`, then with the filter:

| Written by | Without | With |
|---|---|---|
| `master`, from `gray`, `gray10le`, `gray12le`, `gray16le` and `ya8` | 119, 304, 489, 674, 869 | 64, 280, 496, 712, 940 |
| `master`, from the same clip declaring full range, or none | 119, 304, 489, 674, 869 | the same as without |
| `encode` with `libx265` | 120, 304, 488, 676, 868 | 62, 282, 497, 712, 942 |
| `encode` with `libsvtav1` | 120.7, 303, 487.4, 672.4, 868 | 64, 279, 495, 711, 939 |
| `encode` with `hevc_videotoolbox` | 121, 305.8, 490.6, 675.2, 870 | 65.1, 279, 495, 711, 941 |

`encode` was run on the 8-bit file and on a pre-split directory of two copies of it, at the default thresholds: the levels are the same.

### The range of the container and of the pictures

ffprobe's range of the stream and of the first decoded frame. First, for gray pictures ffmpeg writes itself, 0.1 s of `testsrc2` at 64x64 in `gray`, `gray10le` and `ya8`, given as full range ones (`setparams=range=pc`), by codec and container:

| Codec | Matroska: stream, frame | MP4, MOV, AVI, NUT: stream, frame |
|---|---|---|
| FFV1, FFVHuff, JPEG 2000, JPEG-LS, raw video | `pc`, `pc` | none, none |
| HEVC (`libx265`), AV1 (`libaom-av1`, the master build), PNG | `pc`, `pc` | `pc`, `pc` |
| MagicYUV | `pc`, `tv` | none, `tv` |

A codec is counted in the containers it could be written to. MagicYUV's frames say `tv` whatever the pictures are.

Then the same bars, black at 0 and white at 255 for the full range ones, through `master` of commit `1f2b23d` and through the one that reads both ranges:

| Pictures | Stream, frame | At `1f2b23d` | Now |
|---|---|---|---|
| Full range, MagicYUV, Matroska | `pc`, `tv` | 64, 304, 489, 674, 937 | the same pictures |
| Full range, MagicYUV, AVI | none, `tv` | 64, 304, 489, 674, 937 | the same pictures |
| Full range, HEVC | `tv`, `pc` | 64, 304, 489, 674, 937 | the same pictures |
| Limited range, HEVC | `pc`, `tv` | 119, 304, 489, 674, 869 | the same pictures |
| Limited range, MagicYUV | `tv`, `tv` | 119, 304, 489, 674, 869 | 64, 280, 496, 712, 940 |

- The pictures are compared by the checksum of the decoded master. `encode` with `libx265` gives the same scores too, 93.96 for the first three and 93.23 for the fourth.
- **Following the frame alone**, the first two came out at 0, 280, 496, 712 and 1020: black and white out of the limited range. Following the stream alone, the third would.
- The fourth is limited range gray read as full range, its container saying so: the wrong label has to be corrected there.

### What the scene detection reads

On 2026-12-29, on the first machine of [Setup](#setup), ffmpeg's master build `N-130592-g2f9b44c128-20261223`: a clip of 10 s, 640x360 at 24 fps, five shots of 2 s in limited range gray (`testsrc2`, `mandelbrot`, `gradients`, `life`, a still sine), and the same luma with a neutral chroma in 4:2:0. `split --list-scenes`, with the pictures read as ffmpeg reads gray, then through the first half of the filter. Scores of the four cuts:

| Clip | Decoded | Without | With |
|---|---|---|---|
| 4:2:0, FFV1 | in software | 0.9765, 0.9866, 0.4749, 0.9570 | the same |
| Gray, FFV1 | in software | 0.9725, 0.9820, 0.5296, 0.9418 | 0.9765, 0.9866, 0.4749, 0.9570 |
| Gray, HEVC (`libx265`, CRF 12) | in software | 0.9725, 0.9821, 0.5300, 0.9423 | 0.9765, 0.9866, 0.4702, 0.9574 |
| Gray, AV1 (`libaom-av1`, CRF 10) | in software | 0.9725, 0.9820, 0.5283, 0.9418 | 0.9765, 0.9865, 0.4752, 0.9570 |
| | by NVDEC | 0.9765, 0.9865, 0.4752, 0.9570 | the same |

- **On ordinary pictures the scores move little, and no cut appears or goes** at the default threshold, 0.3.
- **On dim ones a cut can.** Two shots of 2 s in AV1, sine patterns around 110 of 255, one across, one down: with an amplitude of 26, 0.8604 in software and 0.8989 by NVDEC; with 12, none in software and 0.3490 by NVDEC. With the filter, 0.8989 and 0.3490 either way.
- A full range gray clip gives the scores it gave, 0.9755, 0.9866, 0.4840 and 0.9559.

### What VMAF says of it

Harmonic mean of fidelity. "The right conversion" is the clip converted by the filter, whose levels are those of the source.

| Reference | Distorted video | Without | With |
|---|---|---|---|
| The source, as `encode` scores it | the output of `libx265` | 93.23 | 93.65 |
| | of `libsvtav1` | 99.52 | 99.88 |
| | of `hevc_videotoolbox` | 93.36 | 95.21 |
| The right conversion | the output of `libx265` | **68.88** | 93.65 |
| | of `libsvtav1` | **74.39** | 99.88 |
| | of `hevc_videotoolbox` | **68.92** | 95.21 |
| The source | the right conversion | 94.39 | 100 |
| The right conversion | the source | 75.10 | 100 |

- **Without the filter the score passes on wrong pictures**: the source goes through the conversion of its encode.
- **A clip declaring limited range against the same one declaring none**, with `vmaf`: 100 without a word before, 75.10 with the first as the reference and 94.39 the other way round now, with a warning. ffmpeg reads the second as full range, so the two do not show the same levels.
- **A full range gray clip declaring BT.709 against its own conversion declaring `smpte170m`**, with `vmaf`, which converts the matrix of the reference: 89.71 when the filter converting it is told full range, 100 when it is told limited range. ffmpeg has already converted the picture to limited range by then.

**What it does not settle.** Flat synthetic bars, 12 frames, one machine. For the pictures a GPU decoder gives for gray, NVDEC's alone were read, from AV1 ([above](#what-the-nvenc-functions-upload)); the filter was run here on `nv12` and `p010le` pictures made by ffmpeg. `av1_vaapi` was not run; `hevc_d3d12va` and `hevc_vaapi` were, apart ([the bars of the first](#d3d12va-encodes-of-sptenc), [those of the second](#pq-sources-and-whole-runs)).

## `hevc_d3d12va` on an NVIDIA GPU

On 2026-12-29, on Windows 11 with a Ryzen 9 9950X3D and an RTX 5090 (driver 32.0.16.2147), the only GPU of the machine that encodes. ffmpeg 9.1, 9.0.1 and 8.0.1, the full builds of gyan.dev. Synthetic clips of ffmpeg, 12 to 48 frames unless said otherwise, at QP 27.

### B-frames

| `-bf` | ffmpeg 9.1, Matroska | 9.0.1 and 8.0.1, Matroska | 9.0.1 and 8.0.1, raw HEVC, MPEG-TS, MP4 and NUT |
|---|---|---|---|
| none given (2), 1, 2, 3, 7 | fails at the first B-frame | `Could not write header` | fails at the first B-frame (2 alone was tried) |
| 0 | every frame encoded | `Could not write header` | every frame encoded |

- The failure is `Encode failed: Unknown error occurred`, or an upload of a frame that fails because the encoder has. ffmpeg's debug log shows the I and the P frames sent, then the error at the first B-frame.
- With B-frames, none of these changed it on 9.1: one or two references, `-b_depth` 2 and 3, `-async_depth 1`, `-g 250`, the level, the motion estimation, 8-bit pictures, no QP given, nor a picture of 1280x704, 1024x576, 1920x1080, 1920x1088 or 3840x2160. `h264_d3d12va` does the same, with B-frames and without.
- Without them, sizes from 160x90 to 7680x4320 were encoded, no odd one: 321x192, 320x193, 321x193, 641x361, 1281x721 and 1919x1079 fail at the upload of the first picture (`Could not create the texture`), 320x192 and 322x182 encode, all drawn in 4:4:4 then converted. 128x128 and 144x144 were refused (`Failed to create encoder heap`), under the smallest picture sptenc takes.
- No option nor bitstream filter tried made 9.0.1 or 8.0.1 write Matroska: the encoder gives the container no parameter sets.

### Why the driver fails

Two switches were put in the source of ffmpeg 9.0.2, built for this: leave out the reconstructed picture of the pictures that are not references, or flag every picture as a reference. 12 frames of 640x384 in 8 bits, raw HEVC. With the debug layer of Direct3D 12, the device is reported lost with `DXGI_ERROR_DRIVER_INTERNAL_ERROR`.

| ffmpeg | `-bf` | Result |
|---|---|---|
| as it is | 2 | device lost at the first B-frame |
| as it is | 3, `-b_depth 2` | the I, the P and the B-frame the others refer to pass, device lost at the next B-frame |
| the reconstructed picture left out where the picture is not a reference | 2; 3 with `-b_depth 2` | 12 frames |
| every picture flagged as a reference | 2 | 12 frames |
| no picture flagged as a reference | 0 | device lost at the first I frame |

What makes the driver fail is a picture flagged as no reference and given a place for its reconstruction, not the B-frame. With the first change alone, that ffmpeg encoded 48 frames of 640x384, 1280x720, 1920x1080 and 3840x2160 in 10 bits with 0, 1, 2, 3 and 7 B-frames, and with 3 at a depth of 2 and 7 at a depth of 3. The pictures were compared with their input at 640x384, 1920x1080 and 3840x2160, for 0, 2, 3 at a depth of 2 and 7 at a depth of 3: a luma PSNR of 58.3 dB or more on every frame.

### What B-frames save

The size at a harmonic mean of 93, the original score of `vmaf_v1.0.16_3d0h`, against the same encoder without B-frames. Encodes of 96 frames of 1280x720 at six QPs, the size between two of them interpolated. `hevc_d3d12va` with the ffmpeg changed as above, `hevc_nvenc` with 3 B-frames for comparison.

| Content, made by ffmpeg | D3D12VA, 2 | D3D12VA, 3 at a depth of 2 | NVENC, 3 |
|---|---|---|---|
| a zoom in a fractal | +3.3% | +2.2% | -1.2% |
| a pan over a fractal, with grain | -10.8% | -13.7% | -45.9% |
| a pan over a noise texture | -1.1% | -7.1% | not reached |
| `testsrc2` | +7.4% | +4.6% | +13.7% |

An order of size, on pictures no film looks like.

### The path of the pictures

| Pictures | Kept on the GPU | Through memory |
|---|---|---|
| HEVC 10-bit of `hevc_nvenc`, 1280x720, 1920x1080, 3840x2160 | `Encode failed` | every frame encoded |
| The same at 1920x1088, 2560x1440, 3840x2176 | every frame encoded | every frame encoded |
| HEVC 10-bit of `libx265`, the six sizes | every frame encoded | every frame encoded |
| H.264 8-bit, 1920x1080, converted by `scale_d3d12=format=p010le` | luma PSNR 29.6 dB | 58.3 dB |

- `hevc_nvenc` codes 1280x720 as 1280x736 and 2560x1440 as it is: the pictures that fail are coded larger than they are shown.
- 240 frames of 3840x2160 took 5.0 s through memory.
- The D3D12VA decoder of ffmpeg left H.264 10-bit, HEVC 12-bit and gray HEVC to the CPU. It decoded H.264 8-bit, HEVC 10-bit and AV1 10-bit.

### Colours

38 combinations of range, matrix, transfer and primaries, each value in turn with the others at BT.709 (`pc`, 11 matrices, 15 transfers, 10 primaries), given to the encoder on 3 frames and read in the raw stream: `hevc_d3d12va`, `hevc_nvenc` and `av1_nvenc` kept the 38.

### D3D12VA encodes of sptenc

With ffmpeg 9.1 the probe of B-frames, once a run, turned them off in every run below ([its time](#the-probe-of-b-frames)). Then with ffmpeg's master of 2026-09-19, changed [as above](#why-the-driver-fails), making the encodes of `hevc_d3d12va` and 9.1 the rest: the probe passed, and every encode had its B-frames.

- **Two encodes at once** (`cmd/concurrency-check`, a synthetic 1080p clip of 240 frames at QP 26): the 10 encodes alone and the 20 made two at a time have the same size and the same pictures. So have 3 alone and 6 two at a time with B-frames.
- **`encode`, 144 frames at 24000/1001 in three scenes**, H.264 8-bit and HEVC 10-bit, each as a file and as a directory of three segments: 144 frames in each output, 93 of them B-frames in the second case, BT.709, limited range and chroma on the left declared, no warning but the one on the B-frames.
- **Limited range gray bars** (64, 280, 500, 720 and 940 in 10 bits), 48 frames: 65, 280, 500, 720 and 940 in the output of a file, 63, 277, 498, 719 and 940 in the one of a directory, the chroma at 512, with B-frames and without.

### The probe of B-frames

Eight black frames written with FFV1, encoded with B-frames, without, then with again, on ffmpeg 9.1, where the B-frames fail. Three runs of each size, the longest given.

| Pictures | The whole probe | The second try with B-frames | The clip on the disk |
|---|---|---|---|
| 640x384 | 1.2 s | 0.4 s | 31 kB |
| 1920x1080 | 1.3 s | 0.4 s | 257 kB |
| 3840x2160 | 1.9 s | 0.5 s | 1.0 MB |
| 7680x4320 | 3.8 s | 1.0 s | 4.1 MB |

- **On a busy machine**, 64 threads computing at the normal priority on 32 processors, at 3840x2160: at the idle priority, that of sptenc's long runs, the first encode took 38.3 s and ended with those threads, which ran for 40 s. At the normal priority it took 10.6 s, and the whole probe 22.9 s.
- **The first words of ffmpeg change with the size.** At 3840x2160 and 7680x4320, the upload of a next frame often fails before the encoder says that it has (`Could not create the texture`, `Failed to upload frame`). `Encode failed: Unknown error occurred` was among the lines of the 24 failures read.
- **A GPU index that does not exist** was found in 0.5 to 0.9 s with 9.1. Given such an index, 8.0.1, 9.0.1 and 9.1 work without naming a GPU, where they name the one of the index 0 and of the index 1.

**What it does not settle.** One GPU and one driver: no Intel nor AMD GPU was run, where B-frames are reported to work. Synthetic clips say nothing of its files against those of `hevc_nvenc`.

## `hevc_vaapi` on an Intel GPU

On 2027-01-02, on Linux with a Core i7-14700T and its integrated GPU, a UHD Graphics 770 (iHD 26.4.3, libva 2.24.1). ffmpeg's master build `N-130592-g2f9b44c128-20261223` and 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`), which gave the same on every run below unless one is named. Synthetic clips of ffmpeg. This GPU decodes AV1 and does not encode it: `av1_vaapi` was not run.

### What VA-API decodes

Clips of `testsrc2` under noise, 12 to 120 frames, decoded in software and with `-hwaccel vaapi`, brought to memory (`-pix_fmt` of the software decode) then left on the GPU and converted there (`scale_vaapi=format=p010le`), the pictures compared by their MD5, frame by frame.

| Codec | The pictures of the software decode, both ways | In memory alone, ffmpeg decoding in software by itself | Others |
|---|---|---|---|
| H.264 (`libx264`) | 8-bit 4:2:0 in the Constrained Baseline, Main and High profiles, limited and full range; 4:0:0 | 10 bits, 4:2:2, 4:4:4, lossless 4:2:0, Baseline without its constraint flag | [4096x4096](#the-sizes-of-h264) |
| HEVC (`libx265`) | 4:2:0 in 8, 10 and 12 bits, in 8 and 10 in full range too, lossless, one picture, all-intra in 12 bits | 4:0:0; all-intra 4:2:0 in 8 and 10 bits, limited and full range | none |
| VP9 (`libvpx-vp9`) | 4:2:0 in 8, 10 and 12 bits, in 8 and 10 in full range too, lossless | 4:2:2, 4:4:0 | **RGB: other pictures, status 0, no message** |
| AV1 (`libsvtav1`, `libaom-av1`) | 4:2:0 in 8 and 10 bits, limited and full range | none | **[film grain](#the-film-grain-of-av1): other pictures**; 4:0:0, 4:2:2 and 4:4:4: no picture, `Your platform doesn't support hardware accelerated AV1 decoding` |
| MPEG-2, MJPEG | none | none | other pictures on every frame; MPEG-2: PSNR 64.0 dB, 62.7 to 66.1 by frame |

- HEVC in 4:2:2 and 4:4:4, in 8, 10 and 12 bits, all-intra or not, and VP9 in 4:4:4 give the pictures of the software decode in memory. Left on the GPU, they have another chroma than ffmpeg's own conversion to 4:2:0, whose filter is another one.
- The sizes: 640x360, 1920x1080 and 322x182 for H.264, HEVC, VP9 and AV1 in 4:2:0, 64x64, 128x128, 130x98 and 3840x2160 as well; 4096x4096 (24 frames), 8192x4320 and 8192x8192 (12 frames) for HEVC, VP9 and AV1 in 8 and 10 bits. Those of H.264 are [apart](#the-sizes-of-h264).
- **H.264 in 10 bits** is named to the driver by ffmpeg (High 10), and this one has no such profile: `Codec h264 profile 110 not supported for hardware decode`, then software. `vainfo` lists Constrained Baseline, Main and High.
- **8-bit HEVC in full range is `yuvj420p` for ffprobe**, where VP9 and AV1, and HEVC in 4:2:2 and 4:4:4, keep the name of the limited range.
- **What is in the third column makes an encode fail** when its pictures are asked for on the GPU: `Failed setup for format vaapi: hwaccel initialisation returned error`, or `Impossible to convert between the formats`. Handed to VA-API, every encode of a directory of such segments fails with `hevc_vaapi`, but for 4:4:4 and 4:4:0, which get a 4:2:0 master first: 10-bit and lossless H.264, 10-bit all-intra HEVC and the 8-bit one in full range were run through `encode`, 4:2:2 H.264 and 4:2:2 VP9 through the encode function.
- **A crop in the container** (640x360 H.264 cropped to 608x296 by `mkvmerge`): 608x296 in memory, the same pictures as in software; left on the GPU and encoded, 640x360.

### The sizes of H.264

Clips of `libx264` in 8-bit 4:2:0, 24 frames of `testsrc2` under noise, compared as [above](#what-va-api-decodes), in memory and on the GPU, with both ffmpeg. Coded as fields: in macroblock-adaptive frames and fields (`-flags +ildct+ilme`), then as frames where a field could be coded apart (`fake-interlaced=1`), which changes how the parameter sets count the rows.

| Coded at | As frames | As fields, both kinds |
|---|---|---|
| 720x576, 1920x1088 | [above](#what-va-api-decodes) for 1920x1088 | identical |
| 4096x2160 | identical | identical |
| 2160x4096 | identical | not run |
| 4096x2304, 2304x4096, 3072x3072 (36,864 macroblocks, the most of the levels up to 5.2) | identical | identical |
| 4096x2320, 4080x4080, 4080x4096, 4096x4080 | identical | not run |
| **4096x4096** | **0 frames of 24 identical, status 0, no message** | **the same** |

- At 4096x2304, the same for the Main profile, for the Constrained Baseline of the `ultrafast` preset, and for 12 frames all intra.
- **Past 4096 on a side**, the driver refuses the pictures: `Hardware does not support image size 4096x4112 (constraints: width 0-4096 height 0-4096)`.
- **Through `encode -e hevc_vaapi`**, with the master build, a file of 24 frames at 4096x4096: the output is black, at QP 52, a fidelity of 100, status 0, when VA-API decodes the source. Decoded in software, as sptenc does past 4096x2304: QP 31, 42.1 dB from the source. A directory of two such segments gives the same two results. One of 4352x2176 has no encode when VA-API is asked for it, and is at 41.9 dB decoded in software.

### The film grain of AV1

48 frames at 1280x720 of `libsvtav1` (`film-grain=20`) and of `libaom-av1` (a denoise level of 30), in 8 and 10 bits, every frame holding grain parameters. PSNR over the clip:

| Compared | `libsvtav1` | `libaom-av1` |
|---|---|---|
| decoded by VA-API, and in software | 40.6 and 40.9 dB, no frame identical | 35.2 and 35.3 dB, no frame identical |
| decoded by VA-API, and in software without the grain | 43.6 and 43.9 dB | 38.2 and 38.3 dB |
| decoded in software, with the grain and without | 43.6 and 43.9 dB | 38.2 and 38.3 dB |
| decoded by VA-API twice | identical | identical |
| decoded by VA-API and in software, both without the grain | identical | identical |

The grain of VA-API has the strength of the software decoder's, and is not the same grain.

Through sptenc, with the master build: 48 frames of `libsvtav1` (`film-grain=20`) at 640x360 in 10 bits, decoded in software, then with `--vaapi-dec`, the pictures compared by their MD5. When VA-API decodes them, the file of `master` and the output of `encode -e libx265` are not those of the software decode. With the stream left to the CPU, as sptenc does, both are. Without film grain, the master is the same either way.

**What tells it, without decoding.** `film_grain_params_present`, the last bit of the sequence header, is 1 on the four clips above and 0 on the same ones without grain and on those of `av1_nvenc`, read in the headers both ffprobe give of a file (`extradata`). Their stream's `film_grain` is right only when asked to decode the frames and to export their grain (`-analyze_frames -export_side_data film_grain`): without the second, it is 0 on the clips with grain too.

| Written by | In | The sequence header among the headers |
|---|---|---|
| ffmpeg, from `libsvtav1`, `libaom-av1`, `av1_nvenc` | Matroska, MP4, WebM, AVI, FLV, IVF, OBU | yes |
| `mkvmerge`, from an IVF or an MP4 file | Matroska | yes |
| ffmpeg, from `librav1e` | IVF, OBU, and Matroska copied from them | yes |
| ffmpeg, from `librav1e` | Matroska, MP4, WebM | **no**: a record of 4 bytes |

### What is uploaded

Every software pixel format ffmpeg lists, one picture through `format=X,hwupload,scale_vaapi=format=p010le` then `hevc_vaapi` at a low QP, in limited and in full range. `hwupload` fails on none: a format the driver has no surface for is converted by ffmpeg, which says it in its verbose log alone.

| Input | The surface ffmpeg chose | What comes out of `scale_vaapi` and is declared |
|---|---|---|
| `yuv420p`, `yuv420p9le`, `yuv420p10le` | itself, `p010le` | the same samples as on the CPU, every one |
| 4:2:2, 4:4:0, 4:1:1 and 4:4:4 in 8, 9 and 10 bits | itself, `y210le`, `xv30le` | the same luma, a chroma of another filter |
| 4:2:0, 4:2:2 and 4:4:4 in 16 bits | `p012le`, `y212le`, `xv36le` | luma at 63 dB or more |
| `gray` | itself | full range, the levels right: 64, 512 and 940 for 16, 128 and 235 |
| **`gray10le`** | `x2rgb10le` | **the matrix of RGB, in full range: 121, 510 and 881 for 64, 512 and 940** |
| **with an alpha channel: `yuva420p` and the others, `ya8`** | `rgba` | **the matrix of RGB, in full range** |

Then the functions of sptenc, which upload 4:2:0 in 8 and 10 bits as it is and convert the rest to `p010le` on the CPU: 33 kinds of input, 12 frames of `testsrc2` at 320x192, `hevc_vaapi` at QP 4, compared as [those of NVENC](#what-the-nvenc-functions-upload) (`TestUploadEncodesEveryFormat`). Mean difference of the samples, in codes of 1023, with the master build:

| Input | Luma | Chroma |
|---|---|---|
| Decoded by VA-API (AV1 and H.264 in 8 bits, HEVC in 10), then HEVC in 12 bits | 0.12 to 0.33, then 0.66 | 0.18 to 0.42, then 0.67 |
| Uploaded as it is | 0.12 to 0.30 | 0.00 to 0.47 |
| Uploaded as it is, AV1 with film grain | 1.08 | 1.02 |
| Converted on the CPU | 0.12 to 0.35 | 0.00 to 0.44 |
| Converted on the CPU, from `yuvj420p` (MJPEG, full range all-intra HEVC, H.264 without chroma) | 1.50 to 1.53 | 0.37 to 0.43, 0.00 without chroma |

The luma of the last row is further for what it is compared with: given full range pictures in 8 bits, ffmpeg writes 255 as 1020 in `p010le`, the format uploaded, and as 1023 in `yuv420p10le`, the format compared.

With every software decode uploaded as it is, and the streams of the third column [above](#what-va-api-decodes) given to VA-API, AV1 with film grain as well, the same test fails on 18 of the 33: 6 have no encode, 10, gray or with an alpha channel, are in full range or declare the matrix of RGB, the chroma of 4:4:4 in 10 bits is 7.07 codes away on average, where it is 0.41 converted on the CPU, and the film grain of AV1 is another one, 7.08 codes away in luma. Through `encode`, a directory of FFV1 segments with an alpha channel, declaring BT.709, then ended with status 0 and an output declaring the matrix of RGB in full range; converted on the CPU, it declares BT.709 in limited range.

### The colours and the chroma location `hevc_vaapi` writes

FFV1 clips of 12 frames, 10-bit 4:2:0, declaring one value each, encoded by ffmpeg alone with sptenc's arguments but its bitstream filter, read in the sequence parameter sets and in the Matroska track, which agree:

- **Kept**: limited and full range; the 11 primaries ffmpeg names; 14 transfers, `bt709`, `smpte2084` and `arib-std-b67` among them; the matrices `bt709`, `fcc`, `bt470bg`, `smpte170m`, `smpte240m` and `bt2020nc`. The pictures are the same whatever is declared.
- **No encode**: the transfers `log100` and `log316`, the matrices `ycgco`, `bt2020c`, `smpte2085`, `chroma-derived-nc`, `chroma-derived-c` and `ictcp`. ffmpeg's conversion to `p010le` refuses them before the encoder, [as for VideoToolbox](#each-value-by-itself).
- **The chroma location**: the master build writes `left`, `center`, `topleft` and `top` in the parameter sets. 9.0.2 writes none, which decoders read as `left`. With sptenc's filter both declare the clip's (`TestEncodersDeclareChromaLocation`).

### The keyframes and the B-frames

288 frames of 1280x720 at 24 fps, QP 26: 3 keyframes, one every 120 frames, and 285 B-frames. ffmpeg says in its verbose log `Driver does not support P-frames, replacing them with B-frames`. With `-bf 0`, the file is 28% larger at the same QP (5,326,376 bytes against 4,170,661), its score not measured. Two encodes of the clip give the same pictures.

### The sizes `hevc_vaapi` takes

Two pictures through ffmpeg alone, the size read back.

| Encoded, at their size | Refused |
|---|---|
| 32x32, 64x64, 96x96, 126x126, 128x128, 130x98, 130x130, 160x120, 322x182, 1278x718, 1918x1036, 1920x1080, 3840x2160, 7680x4320, 8192x8192, 8192x8194, 128x8194 | 16x16 and 16386x128: `Hardware does not support encoding at size 16x16 (constraints: width 32-16384 height 32-12288)`. 8200x128, 8194x4320, 12288x6480, 16384x128 and 16384x4320: `Failed to end picture encode issue: 24 (internal encoding error)` |

The driver says 16384, and no width tried above 8192 was encoded. ffmpeg alone ends in 0.03 to 0.1 s on a size outside what the driver says.

### PQ sources and whole runs

What sptenc writes on the keyframes is in [Static metadata through the encoders](#static-metadata-through-the-encoders). `sptenc encode -e hevc_vaapi` with the master build, which has the HDR models, and MKVToolNix 104, on clips with a sound track made of three scenes (`testsrc2`, `mandelbrot` and a moving gradient under noise), each scene 40 frames at 1280x720 unless said otherwise. Read in the output: every keyframe of the bitstream (`-c copy -bsf:v trace_headers`), the track's Colour element (`mkvmerge -J`), which agree on every row, and the decoded frames.

| Source | Frames | Keyframes | On every keyframe |
|---|---|---|---|
| H.264, 8 bits, BT.709; `-C 1`, then `-C 3` | 120 | 3 | nothing, as the source |
| HEVC, PQ, declaring both; `-C 1`, then `-C 2` | 120 | 3 | both, the source's |
| The same, from the directory `split` makes of it | 120 | 3 | both, the source's |
| HEVC, PQ, declaring neither | 120 | 3 | the light level measured (10000 and 8543), no mastering display |
| The same, from the directory `split` makes of it | 120 | 3 | the same |
| 3840x2160, HEVC, PQ, declaring both, scenes of 12 frames | 36 | 3 | both, the source's |
| BT.709 directories of three segments of 24 frames: H.264 in 10 bits, lossless H.264, all-intra HEVC in 10 bits, gray FFV1 in 10 bits, FFV1 with an alpha channel in 10 bits | 72 each | 3 each | nothing, as the source |

- The status is 0 in all of them, and the output declares the limited range and the colours of its source. With `-C 1` and with more, the video streams have the same MD5, the decoded pictures too.
- **The tests of `cmd/sptenc`** that keep Dolby Vision and HDR10+ from synthetic clips pass with `hevc_vaapi` (`TestEncodeKeepsDolbyVisionHardware`, `TestEncodeKeepsHDR10PlusHardware`, dovi_tool 2.3.5 and hdr10plus_tool 1.7.2): each frame of the output has its own RPU and its own HDR10+ message.
- **Limited range gray bars** (64, 280, 500, 720 and 940 in 10 bits), 24 frames: 63, 279, 500, 720 and 942 in the output of a file and of a directory, the chroma at 512.
- **Two encodes at once** (`cmd/concurrency-check`, its synthetic clip at QP 26): the 5 encodes alone and the 10 made two at a time have the same size and the same pictures.
- **A device that does not exist** (`--vaapi-renderer-path /dev/dri/renderD199`): refused in 0.8 s, before the scenes are detected, with ffmpeg's `No VA display found for device` and the option to look at.
- **A size the GPU does not take**, with `--vmaf-model vmaf_v0.6.1`, the default models refusing such pictures first: 128x24 is refused in 0.5 s, 8320x4320 in 27 s, the 20 s of waits included.

**What it does not settle.** One GPU, one driver, synthetic clips: no AMD GPU, no older or newer Intel one, no real HDR content. What another driver takes, decodes and writes can differ.

## Odd picture sizes

On 2026-12-29, on the first machine of [Setup](#setup) (RTX 5090, NVIDIA driver 621.47), with ffmpeg's master build N-130592 (SVT-AV1 v4.3.0-152, libaom 3.15.3) unless said otherwise. sptenc at `158383c`, before it refused any of them, and v0.2.0, which gave the same results on these clips.

- **Clips:** 24 frames of `testsrc2` at 24 fps, its last two columns red and its last two rows blue, at 321x180, 320x181 and 321x181, and at 320x180 to compare. Drawn in 4:4:4, `testsrc2` making an odd size even in 4:2:0. In FFV1 (`yuv420p`, `yuv420p10le`, `yuv444p`) and in VP9 (8 and 10 bits, which NVDEC decodes).
- **Comparison:** the size of the output, its frames, and the PSNR of each plane, of its last column and of its last row alone, against the source decoded to `yuv420p10le`.

### `encode`

| Encoder | A file, the five formats | A directory of two segments, FFV1 and VP9 |
|---|---|---|
| `libsvtav1` | right: the size of the source, 24 frames, and in 4:2:0 the last lines of every plane at 32 dB or more, where those of the 320x180 clips are at 31 or more | right, the same |
| `libx265` | fails at the first encode (`Picture width must be an integer multiple of the specified chroma subsampling`) | the same |
| `hevc_nvenc`, `av1_nvenc` | encodes 322x180, 320x182 or 322x182, then fails at the first VMAF (`the reference (321x181) and distorted (322x182) pictures must be the same size`) | the same |

Every failure came after the scenes were detected and, for a file, after its master was written. The output of `libsvtav1` was right too on 321x181 sources in 4:2:2, gray, RGB and AV1.

`master`, `split`, `concat`, `remux` and `vmaf` completed on each odd clip in 10 bits, FFV1 and VP9, `master` and `vmaf` with `--nvdec` too for VP9. The first four gave the pictures of the FFV1 source sample for sample, and `vmaf` scored them 100.

### What the encoders write

The 10-bit FFV1 clips through ffmpeg alone, at a low QP:

- **`av1_nvenc`** writes 322x182 as the size of the frames in the sequence header, and 321x181 as their render size, a hint: ffmpeg and dav1d decode 322x182, the column added a copy of the last one.
- **`libaom-av1`**, which the commands do not offer, keeps 321x181 but not its chroma. The last column is a copy of the one before (12 and 3 dB for U and V, where the planes are at 25 and 24), the last row is lost as well. The same in 8 and 10 bits, at `-cpu-used` 3 and 6, with ffmpeg 9.0.2 (libaom 3.15.1), and decoded by dav1d or by libaom.

### Sources cropped by their container

Clips of 24 frames whose Matroska file was given a crop by `mkvpropedit` (ffmpeg applies the clean aperture of an MP4 or MOV file the same way, and ffprobe gives both under one name), decoded to a null output, with N-130592 and with ffmpeg 9.0.2, which gave the same sizes but for one, marked. ffprobe gives the size before the crop for the stream and for its frames, and the crop apart (`Frame Cropping`).

| Pictures, and the columns and rows cropped | In software, or by NVDEC then brought to memory | By NVDEC, left on the GPU |
|---|---|---|
| 321x181 FFV1, 4:2:0, 1 and 1 | 320x180 | not decoded by NVDEC |
| 321x181 VP9, 4:2:0, 1 and 1 | 320x180 | 321x181, 322x182 with 9.0.2 |
| 322x182 FFV1, H.264 and HEVC, 4:2:0, 1 and 1 | 320x180 | H.264 and HEVC: 322x182 |
| 322x182 FFV1, H.264 and HEVC, 4:2:0, 2 and 2 | 320x180 | H.264 and HEVC: 322x182 |
| 322x182 FFV1, 4:4:4, 1 and 1 | 321x181 | not decoded by NVDEC |

`encode` at `158383c` went by the size before the crop, and failed on some of them. Going by the size after it, it gives each source at the size of the second column, and refuses at the start the 4:4:4 one with the encoders that take no odd size.

| Source | At `158383c` |
|---|---|
| a directory of H.264, HEVC, VP9 or AV1 segments, `hevc_nvenc` | fails at the first VMAF: `the reference (320x180) and distorted (322x182) pictures must be the same size` |
| PQ declaring no light level, a file or a directory, `libx265` and `hevc_nvenc` | fails at the measure of the light level, a file once its scenes are detected: `ffmpeg raw output does not make whole frames` |
| 4:4:4 cropped to 321x181, `hevc_nvenc` and `libx265` | fails at the first encode or the first VMAF, as another odd source |
| the others: a file in 4:2:0, a directory of FFV1 segments in 4:2:0, any with `libsvtav1` | right |

The cropped PQ clip and the same pictures without a container's crop have the same measured light level (MaxCLL 10000, MaxFALL 8699).

A rotation of 90 degrees was not told by a failure: the light level of 12 PQ frames of 320x192, MaxFALL 8008 as they are, was measured as 7245 at `158383c` once their Matroska file declares it, their rows read as those of 320x192 pictures. It is 8011 at the size of the turned pictures.

### The largest and smallest pictures of the encoders

Two to four frames through ffmpeg alone, with the preset sptenc uses. Those in bold were also given to `encode`, which failed on each at its first encode, once the master was written. `hevc_videotoolbox` was run apart, on the M4 Max: its runs are [below](#the-trial-of-hevc_videotoolbox).

| Encoder | Encoded | Refused |
|---|---|---|
| `hevc_nvenc` | 130x130, 160x62, 256x48, 8192x256, 256x8192 | **128x128**, 256x32, 8194x256, 256x8194, **8194x800**, **800x8194** |
| `av1_nvenc` | 130x130, 190x128, 192x126, 8192x256, 256x8192 | **128x128**, **160x64**, **256x48**, 256x50, 8194x256, 256x8194, **8194x800**, **800x8194** |
| `libsvtav1` | 16x16, 16384x256, 256x8704, 5760x3240, 6016x3384 | 16386x256, 256x8706, **1000x8706**, 6144x3456, 7680x3200, **7680x4320** |
| `libx265` | 16x16, 16386x256, 256x16386, 7680x4320 | none tried |
| `hevc_videotoolbox` (M4 Max) | 2x2, 16x16, 162x90, 642x362, 7680x4320, 8192x8192, 8194x8192, 8192x8194, 16384x8192, 8192x16384 | 8194x8194, 12288x8640, 16384x8194, 8194x16384, 16386x256, 256x16386 |

- 6144x3456 and above fail on the preset: `8k+ resolution support is limited to M5 and faster presets`, where sptenc uses 3. The SVT-AV1 v4.2.0 of ffmpeg 9.0.2 says the same at the same sizes, and v0.2.0 failed the same way.
- The small sizes refused are under what the default VMAF models take, so `encode` was given them with `--vmaf-model vmaf_v0.6.1`. At the smallest sizes those models take (216x160, 160x216, 1864x160), both NVENC encoders encode.
- 8192x8192 failed with both NVENC encoders on `CreateBitstreamBuffer failed: out of memory`, 26 GB of the GPU being free, where 8192x4320 was encoded. Why was not looked for.

### The trial of the encoders

What `encode` adds before its first long step: two black pictures made in FFV1, encoded by the function of the run at the middle of its QP range, and the size of the encode read back (`EncoderAdapter.Trial`, one run of each, on the first machine). The memory is the largest that sptenc's side and its ffmpeg took together.

| Encoder | 1920x1080 | 3840x2160 | 7680x4320 |
|---|---|---|---|
| `libx265` | 0.22 s | 0.62 s | 2.7 s |
| `libsvtav1` | 0.19 s | 0.77 s | refused in 1.0 s; 6016x3384 in 1.6 s |
| `hevc_nvenc` | 0.75 s | 0.91 s | 2.8 s |
| `av1_nvenc` | 0.71 s | 0.99 s | 2.8 s |
| Memory, the largest of the four | 246 MiB | 739 MiB | 1.7 GiB |

- **On Windows 11**, the same machine, ffmpeg 9.1: 0.28 to 0.51 s at 1920x1080, and at 3840x2160 0.47 s with `libx265`, 2.0 s with `libsvtav1`, 0.77 and 0.68 s with `hevc_nvenc` and `av1_nvenc`.
- **On a slow or a busy machine**, the same at 7680x4320 (`libsvtav1` at 6016x3384): on one processor, 7.3 s with `libx265`, 3.8 s with `libsvtav1` and 2.8 s with `hevc_nvenc`; with 64 busy loops on the 32 processors, 4.4, 2.7 and 3.9 s. Each encode has a minute.
- **A whole `encode` refused**, from its start to its end, ffprobe and the check of the VMAF model included: 1.4 to 3.0 s on a 7680x4320 file with `libsvtav1`, 0.5 s on a 1280x720 one with `hevc_nvenc` and no GPU (`CUDA_VISIBLE_DEVICES=-1`).
- **While other encodes hold every session of the GPU**, `hevc_nvenc` on 30 s of 640x360. The driver of the RTX 5090 gives 12: with 11 held the trial passes, with 12 it fails (`OpenEncodeSessionEx failed: incompatible client key (21)`). Held for 2.5 s more, they stop a trial that tries again at once, where `158383c`, which tries nothing, completes: its first encode comes once they have ended. With the waits, 5 s then 15 s, the run completes at the second try; at the third, held for 16.5 s more; and is refused, held for 41.5 s more.

What these runs do not settle: one GPU, whose limits are not those of older ones; `av1_vaapi` was not run, and the sizes of `hevc_vaapi` are [apart](#the-sizes-hevc_vaapi-takes).

### The trial of `hevc_videotoolbox`

Run on 2026-12-31 on the Apple M4 Max of [VideoToolbox](#videotoolbox), macOS 27.2.1, sptenc built from `23d5a3d`, with Homebrew's ffmpeg 9.1 and with ffmpeg's master build N-131011-gd65878e7c9, other work running on the machine. Generated clips alone (`testsrc2`, 24 fps; black for what a refused size prints).

**The sizes it takes**, four 10-bit pictures through ffmpeg alone with sptenc's arguments, the same with both ffmpeg: every even size tried from 2x2 on, multiple of 16 or not, up to 16384 pixels on one side and 8192 on the other. The encodes hold every frame at the size asked, and VideoToolbox decodes the 22 sizes it was given back to the pictures of the software decoder. Beyond, it does not start, and ffmpeg prints, the same with both:

| Size | ffmpeg's first lines |
|---|---|
| both sides above 8192, or a height above 16384: 8194x8194, 16384x8194, 16386x8194, 1600x16386 | `Cannot create compression session: -12903`, then `Try -allow_sw 1. The hardware encoder may be busy, or not supported.` |
| a width above 16384 and a height of 8192 at most: 16386x1600, 16386x8192, 32768x256 | `Cannot prepare encoder: -12902` |
| all of them, next | `Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height.` |

**The time of the trial**, five runs of each, within 0.01 s of each other:

| ffmpeg | 1920x1080 | 3840x2160 | 7680x4320 | 16384x4320 |
|---|---|---|---|---|
| 9.1 | 0.32 s | 0.54 s | 1.6 s | 3.1 s |
| N-131011 | 0.29 s | 0.51 s | 1.5 s | 3.1 s |

**Whole runs of `encode`**, on clips of 2 to 12 frames, those the default models or the CAMBI gate do not take given `--vmaf-model vmaf_v0.6.1` or `--cambi-mean -1`:

- **67 runs that passed the trial all ended well**, 31 with ffmpeg 9.1 and 36 with N-131011, their outputs holding every frame at the size of the source: files in 4:2:0, 8-bit or 10-bit, from 64x64 (16x16 with N-131011) to 16384x6144, 642x362, 1918x1078, 8194x800 and 800x8194 among them; in 10-bit 4:4:4 and in gray, up to 8194x800; directories of HEVC segments at 642x362, 1918x1078 and 8194x800; and PQ files with N-131011, from 216x160 to 8194x4320 and 4320x8194.
- **10 runs were refused by the encoder**, at 16386x1600 (8-bit, 4:4:4, gray, a directory), 1600x16386, 8194x8194 and, in PQ, 16386x4320: status 1 after 24 to 32 s, 20 of them the two waits, ffmpeg naming the size only among what may be wrong. No output, and nothing left in the working directory.
- **`libx265` encodes what it refuses**: 16386x1600 with both ffmpeg, 8194x8194 with 9.1 and 1600x16386 with N-131011, three 10-bit pictures each, ended well.
- **Pictures ffmpeg does not read back from FFV1 fail the trial of every encoder.** It writes them, and refuses them as `slice count unsupported`: 12288x8640 and above, not 16384x6144. The master `sptenc master` writes of a 16384x8192 file is not read either, so `encode` can not take one. A directory of HEVC segments of 16384x8192, which needs none, is refused the same way with `hevc_videotoolbox` and `libx265`, after 29 s, though `hevc_videotoolbox` encodes these pictures.

What these runs do not settle: one chip and one version of macOS; longer clips at the largest sizes; several segments at a time.

## Packets `av1_nvenc` cuts short

What the NVIDIA driver does with an AV1 packet larger than its buffer, why it happens and what the encode sptenc makes instead costs ([the decision](ffmpeg/README.md#the-packets-av1_nvenc-cuts-short)). On the first machine, driver 621.47, ffmpeg `N-130592-g2f9b44c128-20261223` unless said otherwise, 2026-12-30. The encodes are ffmpeg's with sptenc's arguments (10 bits, `-tune hq -rc constqp`, both adaptive quantizations off, `-rc-lookahead 32`), their packets written as they come and read OBU by OBU. Generated clips alone: no film was used.

### The size of the buffer

`testsrc2` under strong noise (`noise=alls=60:allf=t+u`) at QP 1, `-b_adapt 0` so that every group has its B-frames. Every packet cut in a run has the same size, and its last OBU says it holds more than what is left:

| Pictures | Size of the packets cut (bytes) | Bits per pixel |
|---|---|---|
| 640x360 | 770,048 | 26.7 |
| 1280x720 | 3,076,096 | 26.7 |
| 1920x800 | 4,993,024 | 26.0 |
| 1920x1080 | 6,529,024 | 25.2 |
| 2560x1440 | 11,780,096 | 25.6 |
| 3840x2160 | 26,116,096 | 25.2 |
| 1920x1080, encoded in 8 bits | 5,226,496 | 20.2 |

That is 25 bits per pixel (20 in 8 bits) of the size rounded up to a multiple of 64, and 1 to 4 KiB.

- **At 1920x1080, these change nothing**: `-tile-columns 2 -tile-rows 2`, `-split_encode_mode` 2, 3 and 15 (off), `-surfaces 64`, `-multipass fullres`, `-level 6.3 -tier 1`, `-tune uhq`, `-delay 0`, `-highbitdepth 1`, `-b_ref_mode disabled`, `-bf` 1, 3 and 7, presets `p1`, `p4` and `p7`. **With `-bf 0`, no packet is cut**: each holds one picture, of 4.2 MB there.
- **One picture alone fits**: uniform noise over the whole 10-bit range, `-bf 0`, QP 1, took 5,956,431 bytes at most at 1920x1080 (91% of the buffer), 655,890 at 640x360 (85%). The most extreme noise, every sample at 0 or 1023 at random on the three planes, took 6,508,905 at 1920x1080 and 26,029,313 at 3840x2160, 99.7% of the buffer both, nothing cut and every picture above 65 dB.
- **What the driver says of a packet it cuts**, read between ffmpeg and the driver's library: `NV_ENC_SUCCESS`, `hwEncodeStatus` 2 as for the others, and the size of the buffer in `bitstreamSizeInBytes`. `maxEncodeWidth` and `maxEncodeHeight` at 3840x2160, for the same 1920x1080 encode, and no packet is cut: the largest takes 11,767,905 bytes. The `size` of the buffers ffmpeg asks for, which the header calls deprecated, changes nothing.
- **`hevc_nvenc` at a constant QP** is not cut. The two noises at QP 0, 1 and 2, with the lookahead, and at QP 0 without it and with four B-frames, at 320x192, 1920x1080 and 3840x2160: 20.6 bits per pixel at most, 5,290,903 bytes at 1920x1080, every picture above 52 dB.
- **`hevc_nvenc` in lossless** (`-tune lossless`, which sptenc does not use) is cut on the extreme noise, its largest packet being the buffer of the table:

| Pictures | Largest packet (bytes) | The worst picture against its source (dB) |
|---|---|---|
| 320x192 | 196,608 | 17.3 |
| 640x360 | 770,048 | 19.5 |
| 1920x1080 | 6,529,024 | 15.3 |
| 3840x2160 | 26,116,096 | 16.4 |

At 640x360, through the package's function: no error, no line of ffmpeg, the 12 pictures there, and a decode with `-xerror -err_detect explode` ending with status 0. Uniform noise (6,125,366 bytes at 1920x1080), strong gaussian noise and black and white static in the luma come out equal to their source.

### No packet is damaged without being cut

The same noise fading in over 40 s of 640x360, at QP 1, 3, 5 and 7, so that the packets grow through the size of the buffer, and over 6 s of 1920x1080 at QP 1; each encode made with the driver's buffer and with the larger one, the data of the tiles compared byte by byte:

- the 3,547 packets that fit are the same in both, the closest 451 bytes under the buffer;
- the 437 cut are the beginning of the packet the larger buffer holds whole.

### What ffmpeg makes of it

24 pictures of that noise at 320x192, QP 1, 11 packets cut:

| Input | ffmpeg | The file |
|---|---|---|
| declares its chroma location (`av1_metadata` in the command) | `Invalid OBU length: 116443, but only 70240 bytes remaining in fragment.`, **status 0** | **13 pictures of 24** |
| declares none | `Error when reformatting data of a packet from stream 0.`, status 183 | cut at the first one |

The same with ffmpeg 9.0.2, and with 9.1 on Windows, whose status is -1094995529 for 183. With `-xerror`, the first ends with status 183.

A whole packet of three pictures, cut by hand and given to the filter and to the muxer: both tell of every cut tried, inside a picture and inside the few bytes before it that give its size, but of one exactly between two pictures, where neither says a word and a picture is missing.

### From which noise and which QP

36 pictures of 1920x1080, a detailed picture panning by 4 pixels under gaussian grain drawn again on each, in 10 bits, preset `p7`. The grain is given by its standard deviation on the 8-bit scale, as drawn (white) or blurred over 3x3 pixels at the same deviation (soft). QP 1 to 6 were tried, then the even ones up to 22:

| Grain | FFV1 (kB per picture) | Highest QP cut, lookahead 32 | Highest QP cut, no lookahead |
|---|---|---|---|
| white, 2 | 1,968 | none (81% of the buffer at QP 1) | none (81%) |
| white, 4 | 2,361 | none (99.8%) | none (99.8%) |
| white, 8 | 2,775 | 4 | 4 |
| white, 16 | 3,249 | none (59%, no B-frame) | 8 |
| white, 32 | 3,685 | 6 | 18 |
| soft, 4 | 1,950 | none (70%) | none (70%) |
| soft, 8 | 2,355 | none (33%, no B-frame) | none (91%) |
| soft, 16 | 2,769 | none (42%, no B-frame) | 3 |
| soft, 32 | 3,181 | none (52%, no B-frame) | 8 |

- With the lookahead, the encoder chooses its B-frames, and gave some of these clips none: nothing is cut there. Without it, every group has its three levels. `testsrc2` under `noise=alls=60:allf=t` (a deviation of 35) was cut at QP 20 without the lookahead, and not at 30.
- A default search is far from there: `encode` on 24 pictures of 1280x720 each of soft 1, white 4 and white 8 kept QP 22, 26 and 35.

### A run that reached it

The same three segments, `--vmaf-min 99.99`. Without the second encode, the run stopped: `failed to produce QP 1: the encode has 20 frames instead of 24, twice`. With it, that QP was encoded again without B-frames and passed, the search went on to QP 9, and the output held its 72 pictures. At the default thresholds, where nothing is cut, the video of the two outputs is the same, byte for byte.

### What the encode without B-frames costs

The size of the encode sptenc makes instead, against the one the driver would have given with the larger buffer, and the PSNR of both, on the clips above:

| Grain | QP | With B-frames (bytes) | Without | Difference | PSNR with, without (dB) |
|---|---|---|---|---|---|
| white, 8 | 1 | 97,257,799 | 107,671,113 | +10.7% | 61.1, 58.6 |
| white, 8 | 2 | 90,280,343 | 100,338,218 | +11.1% | 61.7, 58.7 |
| white, 8 | 3 | 85,122,650 | 93,095,216 | +9.4% | 61.7, 60.6 |
| white, 32 | 1 | 165,983,700 | 166,391,590 | +0.2% | 67.8, 67.8 |
| white, 32 | 5 | 135,022,481 | 135,503,955 | +0.4% | 62.6, 62.7 |

The PSNR can fall as the QP does, from an encode with B-frames to one without. Fidelity, which the search goes by, does not: `testsrc2` and gradients at 640x360, under `noise` of 14, 24 and 40 (`allf=t`), every QP from 1 to 14 through sptenc's function (1 to 6 for the gradients under 40, of which none was cut). The 40 encodes made again without B-frames are at 100 on every picture, and the size falls from each QP to the next, across the change too.

What these runs do not settle: one GPU and one driver; real grain, whose shape and strength follow the film; sizes above 1920x1080 but for the buffer itself.

## The sequence header in the track of an AV1 encode

The AV1 sequence header a Matroska track declares (`CodecPrivate`), against the one its keyframes hold, field by field with the `trace_headers` bitstream filter. Run on 2026-12-30 on the first machine, with ffmpeg 9.0.2 (`n9.0.2-22-g46d8f462ee-20261001`, SVT-AV1 `v4.2.0-151`) and ffmpeg's master build of 2026-12 (`N-130592-g2f9b44c128-20261223`, SVT-AV1 `v4.3.0-152`), the same fields on both. The clips are FFV1, `testsrc2` with noise at 24000/1001 fps, encoded by sptenc's functions but where ffmpeg alone is named; the presets were compared at 322x182.

| Encoder | Fields 0 in the track and 1 in the stream |
|---|---|
| `libsvtav1`, preset 3 (sptenc's), 4 and 5 | `enable_filter_intra`, `enable_intra_edge_filter`, `enable_interintra_compound`, `enable_warped_motion`, `enable_cdef`, `enable_restoration` |
| `libsvtav1`, presets 1 and 2 | the same, `enable_masked_compound` and `enable_jnt_comp` |
| `libsvtav1`, presets 6 to 8 | those of preset 3 but `enable_filter_intra` |
| `libsvtav1`, presets 9 to 13 | `enable_intra_edge_filter`, `enable_warped_motion`, `enable_cdef` |
| `av1_nvenc`, `libaom-av1` | none |

- **Every other field is the same**: profile, level, tier, operating point, size, depth, colours, chroma location, film grain, display delay. At preset 3 the same six fields differ at 1280x720, 1920x1080 and 3840x2160, from an 8-bit clip, in 8 bits (ffmpeg alone), at QPs of 1, 35 and 63, and on clips of 1, 2, 5, 9 and 40 frames.
- **Between the segments of one output**, at preset 3, `use_128x128_superblock` alone changes: 0 up to a QP of 57, 1 from 58, in the track and in the stream, at 640x360, 854x480, 1280x720 and 1920x1080. At 322x182 and 480x270 it stays 0, at 58 and 63 too. An `encode` of three segments kept at QPs of 63, 49 and 63 holds two sequence headers, and its track the first one's.
- **The merge, `concat`, `remux` and mkvmerge 82.0** copy the track's header as it is.
- **Decoded pictures.** One encode, with the header it has and with the stream's put in its track: the same MD5 for every frame, from the start and after a seek, with libdav1d, libaom, `av1_cuvid` and ffmpeg's `av1` decoder on NVDEC, on both builds. On a merge of segments at QPs of 60, 30 and 60, the four decoders give the same pictures.
- **ffmpeg 9.1 on Windows** (SVT-AV1 `v4.3.0-139`), through its command line at preset 3: the same six fields.

**Corrected by sptenc.** `AV1SVTAV1EncodeQP` puts the header of the first keyframe in the track. Against the same encode by ffmpeg alone: every field the same in both headers, a file of the same length, the packets' times and flags and the decoded pictures the same (`TestSVTAV1TrackHeader`, both builds). Three SDR clips (10-bit FFV1 under noise, 8-bit H.264 declaring no colours, 10-bit HEVC) at two QPs each, with and without the correction: at most 3 bytes differ, in the track, beside the identifiers Matroska draws at random and the checksums over them.

**Through ffmpeg.** With `-flags -global_header`, with `extract_extradata` after the encoder, and with both, the track is unchanged. Through `-f tee "[f=matroska:bsfs/v=extract_extradata]output"` it holds the stream's header. The packets, their timestamps and the decoded pictures are the same, the file is 473 bytes larger, and ffmpeg's progress gives `total_size=N/A`. An output path holding `'`, `|` or `\` fails unless escaped.

What these runs do not settle: `av1_vaapi`, and players on Android, on a television or on Apple's decoder, were not run.
