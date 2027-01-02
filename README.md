# Split Encoder

`sptenc` (Split Encoder) is a scene-aware, [VMAF](https://github.com/Netflix/vmaf)-driven video transcoder for enthusiasts who want every scene of their encodes to meet a measured quality target, at the smallest size that still meets it. The floor is the same with every encoder, CPU or GPU, and the encoder sets the time and the size: among the HEVC encoders compared, a CPU encoder made the smallest file and a GPU encoder a larger one in less time, how much larger depending on the GPU encoder and on the content.

It splits the input into scene-aligned segments, encodes each one independently, and validates the result against configurable VMAF thresholds before accepting it.
Failed segments are automatically re-encoded at a lower QP until all thresholds are met.
A final, complete VMAF comparison between the encoded output and original source is performed at the end, and its results are embedded into the output file's metadata tags.

This approach gives each scene the highest QP, so the smallest size, that still passes the quality target defined by the VMAF profile. A single CRF pass followed by a whole-file VMAF check does not give that floor. The check comes after the fact: the average of an otherwise steady movie can hide one destroyed scene, and a low percentile catching it says neither which scene it was nor what it needed. sptenc enforces its quality floor on every single scene independently.

> **Time and file size:** several QP values are tested on every segment and each one is measured with VMAF, so an encode costs a few passes of the chosen encoder where a CRF encode costs one, and a GPU encoder searches faster than a CPU one. In the HEVC comparison of [Encoder selection vs file size](MANUAL.md#encoder-selection-vs-file-size), a CPU encoder gave the smaller file, the gap depending on the GPU encoder and on the content. A GPU encoder does not free the CPU, which still decodes the lossless intermediate and computes VMAF.

> **Disk space:** sptenc works on a lossless copy of the video, 33 to 35 GiB per hour of 1080p on the content measured. `encode` holds it once, cut into segments: count on about 35 GiB free per hour of 1080p video in the temporary directory (59 GiB for a 101 min film, plus its encodes). Point `--tmp-dir` to a disk that has the room: it is the system's temporary directory by default. The details per command are in [Disk space](MANUAL.md#disk-space).

> **Inspiration:** sptenc is inspired by Netflix's [Dynamic Optimizer](https://netflixtechblog.com/dynamic-optimizer-a-perceptual-video-encoding-optimization-framework-e19f1e3a277f), a framework that optimizes the encoding of each shot of a video against VMAF, Netflix's perceptual quality metric. This project is built for power users encoding on their own hardware, not for streaming-scale infrastructure.

## Who is this for?

You probably don't need sptenc for a quick encode you will not keep. Standard tools like HandBrake or ffmpeg with CRF are faster and perfectly fine for that.

sptenc is built for workflows where you want the **smallest file size that still meets a VMAF floor you can prove, scene by scene**:

- **Archival & preservation** — You have a high-bitrate source or lossless master (or an expensive AI-upscaled restoration) and want to compress it without any scene dropping below a VMAF floor you can prove.
- **Small files** — You want small files, for a small NAS or a slow connection, and accept a visible loss, but not a scene falling apart. A fixed size or bitrate gives no scene a floor: each one gets what the rate control makes of the budget. With sptenc you set a lower floor instead, every scene meets it, and the size follows the content: the manual has a profile for it (see [Recommended Values](MANUAL.md#recommended-values)). Only the video is encoded: the audio tracks are copied (compressed losslessly to FLAC when all of them are PCM), shrinking them is up to you.
- **Quality-per-bit optimization** — You target a specific visual fidelity at the smallest size and currently do manual CRF sweeps, screenshot comparisons, or test encodes to find the right settings. sptenc automates that search and writes the resulting VMAF scores into the output file.
- **Large collection processing** — You process many files against a single, carefully tuned quality profile. sptenc treats that profile as a contract: every segment is encoded, measured, and corrected until it passes, without you checking scores by hand.
- **NAS / media server optimization** — You maintain a personal library of high-bitrate remuxes and need to balance quality against storage costs. sptenc replaces manual CRF trial-and-error with a measurable guarantee, so you keep the quality that matters and reclaim the space that doesn't.

If you already know how an average VMAF score can hide bad scenes, sptenc closes the loop: encode, measure, correct, converge.

Coming from Av1an or CRF with VMAF spot checks? See [how sptenc compares](MANUAL.md#compared-to-other-approaches).

## Key Features

- 🎯 **VMAF-driven encoding** - The quality gate is a perceptual score measured on the output, not a CRF or bitrate you hope will be enough. Netflix's VMAF v1 models see banding and part of the color defects the previous generation was blind to; the 1080p or 4K one is selected from the height of the input (see [what VMAF sees](MANUAL.md#what-vmaf-sees-and-what-it-does-not)). An HDR10 source, coded with the PQ transfer, is scored with Netflix's HDR models; an HLG source is refused. The Dolby Vision of a profile 8.1 or 7 source is kept as profile 8.1 in an HEVC output, given dovi_tool, and its HDR10+ metadata, given hdr10plus_tool, each frame carrying the source's own; each is dropped otherwise, on its own; the run says what is kept and what is dropped, and the output's tags record it (see [HDR sources](MANUAL.md#hdr-sources))
- 🎨 **Banding kept apart** - v1 counts the banding a source already has against its encode. sptenc gates on what the encoder lost, the fidelity score, and holds the banding the encoder added under a threshold of its own, measured by CAMBI (see [Fidelity and banding](MANUAL.md#fidelity-and-banding))
- 🎬 **Scene-aware segmentation** - Segments are cut on scene changes and each one must pass the floor on its own: a bad scene can not hide in the average of the whole file. The whole-file VMAF computed at the end is recorded in the output, it is not the gate
- 🎞️ **Shot boundaries found by a neural network** - TransNetV2, built into sptenc, finds the shot boundaries, and every one it finds is a segment boundary: no minimum segment length, no merge, so that a shot does not share its gate with its neighbours (see [Scene Detection](MANUAL.md#scene-detection))
- 📊 **Multi-metric validation** - Combine mean, harmonic mean, median, percentiles (P1/P5/P10/P25) and worst frame; every enabled threshold must pass
- 🧠 **Adaptive QP search** - Each segment converges on the highest QP that still passes in a few attempts, the run learning from its own segments as it goes and starting from what earlier runs found (see [Adaptive QP Search](MANUAL.md#adaptive-qp-search))
- ⚡ **CPU and GPU encoders** - HEVC and AV1 with `libx265`, `libsvtav1`, NVENC, VAAPI, D3D12VA and VideoToolbox, the floor measured the same way with each (`av1_vaapi` is not yet validated end to end, nor `hevc_d3d12va` on an Intel or AMD GPU, see [Encoders](MANUAL.md#encoders)). Keep the GPU encode as the final file, or encode the final file on the CPU for a smaller one, by an amount that depends on the GPU encoder and the content. The GPU is also the fast way to try a VMAF profile (see [Encoders](MANUAL.md#encoders))
- 🚀 **Hardware acceleration wherever it helps** - GPU decoding even alongside a CPU encoder and several segments searched in parallel: same quality floor, less time. VMAF itself runs on the CPU: the v1 models have no CUDA implementation (see [why](MANUAL.md#vmaf-runs-on-the-cpu))
- 📋 **A file that remembers** - The output's tags record how it was made and what it scored: the whole-file VMAF and banding, the model and the thresholds, the encoder and its preset, the QP statistics and the number of best effort segments, and how its segments were cut (scene detector and threshold) (see [Metadata tags](MANUAL.md#metadata-tags))

## How It Works

1. **Scene detection** - TransNetV2, a neural network built into sptenc, gives every frame its probability of ending a shot, and the video is split at every shot boundary it finds with a score at or above the threshold (`--threshold`, 0.3 by default: every one it finds), whatever the length of the segments it leaves (see [Scene Detection](MANUAL.md#scene-detection)). For precise frame-accurate cuts, a lossless FFV1 master is used: every frame is self-contained, so a cut can fall on any frame without losing any. It also shields against open GOPs, where a cut can leave frames referencing others in the neighboring segment: they can not be decoded anymore and are dropped, a drift (against the audio for instance) that accumulates with every cut.
2. **Per-segment encoding** - Each segment is encoded independently with the chosen encoder (e.g. `libx265`, `hevc_nvenc`, `libsvtav1`).
3. **VMAF validation (post-encode)** - After encoding, each segment's VMAF scores are computed and checked against all configured thresholds. Any failure triggers a re-encode at a lower QP.
4. **Adaptive QP search** - Each segment starts from a smart QP estimate, brackets the valid range with stepped probes, then uses interpolation to converge on the highest valid QP (smallest file) in just a few attempts. Statistics kept from previous runs seed the first segments, the file being encoded taking over within a handful of them (see [Adaptive QP Search](MANUAL.md#adaptive-qp-search)).
5. **Banding check** - At the QP found, CAMBI measures the banding the encoder added. Above its threshold, lower QPs are tried one at a time until one passes both.
6. **Best effort** - If the encoder's minimum QP is reached and thresholds are still not met (e.g. pathological scene), the segment is accepted, flagged as "best effort" in the logs and counted in the output's tags. A segment where no QP meets the banding threshold is a banding best effort, counted apart.
7. **Muxing & tagging** - Segments are merged into a single output file. Audio, subtitles, and attachments from the original source are remuxed into the final file; its data streams (a timecode track, for one), which Matroska can not hold, are left out, on a line naming them; subtitles Matroska can not hold are converted to SubRip where that keeps their text (the timed text of an MP4 file, for one) and left out otherwise, on a line naming them. When every audio track is 16 or 24-bit PCM (as in MKV remuxes of Blu-ray discs), they are losslessly compressed to FLAC; audio is copied as is otherwise, but for what Matroska can not hold (the LPCM of a Blu-ray's M2TS), converted without loss. A final VMAF comparison between the complete encoded file and original source is performed, with results displayed in logs and embedded in the output file's metadata tags. The Matroska statistics tags (bitrate, duration, frame count), which players and tools display, are regenerated for every track.

## Commands

sptenc is organized into subcommands. Run `sptenc <command> --help` for detailed usage of each.

| Command | Alias | Category | Purpose |
|---|---|---|---|
| `encode` | `e` | Main | Full pipeline: split (if needed), encode segments, validate VMAF, remux, and tag |
| `check` | `k` | Main | Check that ffmpeg, ffprobe, and mkvpropedit are present and list available encoders, and the optional programs keeping Dolby Vision and HDR10+ (dovi_tool, hdr10plus_tool, mkvmerge, mkvextract) |
| `master` | `m` | Tooling | Create a lossless FFV1 intermediate from a source file for frame-accurate splitting |
| `split` | `s` | Tooling | Detect scene changes and split a video into separate segment files |
| `concat` | `c` | Tooling | Concatenate the video of the files of a directory, which must all declare the same video, into a single file without re-encoding |
| `remux` | `r` | Tooling | Replace the video track of a file with a new one without re-encoding |
| `vmaf` | `v` | Tooling | Compute VMAF between a reference and a distorted video |
| `cache` | — | Tooling | List the persistent QP statistics cache entries and delete them by index |

## Quick Start

### Check your environment
```bash
./sptenc check
```

### Basic encode - VMAF harmonic mean ≥ 93 (default)
```bash
./sptenc encode video.mkv output.mkv
```

### Strict quality with multiple thresholds
```bash
# The tail is gated (p5, worst frame): the average gate moves from the harmonic mean to the mean
./sptenc encode video.mkv output.mkv --vmaf-hmean -1 --vmaf-mean 95 --vmaf-p5 85 --vmaf-min 70
```

### Force the VMAF model
```bash
# A 1440p source judged as it would be on a 4K display (below 2160 lines, the 1080p model is selected)
./sptenc encode video.mkv output.mkv --vmaf-model vmaf_v1.0.16_1d5h_2160
```

### Encode on an NVIDIA GPU
```bash
# The same floor as with libx265, in less time and a larger file, and the fast way to try a VMAF
# profile. -C searches several segments at a time: raise it until the CPU, which still decodes
# the lossless intermediate and computes VMAF, is saturated
./sptenc encode video.mkv output.mkv --encoder hevc_nvenc -C 3
```

### CPU encode with the GPU decoding on the side
```bash
# libx265 runs on the CPU: the source and the encoded segments are decoded by NVDEC instead (a
# hardware encoder does this by itself), only the lossless intermediate stays decoded by the CPU.
# A single encode does not keep a many-core CPU busy: 2 or 3 segments at a time encode faster
./sptenc encode video.mkv output.mkv --nvdec -C 2
```

### Pre-segmented directory
```bash
./sptenc encode ./gop_dir/ output.mkv --original-file original_with_audio.mkv --vmaf-hmean 95
```

### Concatenate segments without re-encoding
```bash
# The video of the files is written, nothing else, and they must all declare the same video:
# take the audio from the original media file with remux, after the merge
./sptenc concat ./segments/ merged.mkv
```

### Compute VMAF between two videos
```bash
# VMAF runs on the CPU, the GPU decodes both videos
./sptenc vmaf --nvdec original.mkv encoded.mkv

# With another model than the one selected from the height of the reference
./sptenc vmaf --vmaf-model vmaf_v1.0.16_1d5h_2160 original.mkv encoded.mkv
```

### Split, then encode the segments
```bash
./sptenc split video.mkv ./segments/ --threshold 0.5
./sptenc encode ./segments/ output.mkv --original-file video.mkv
```

> `split` detects the scenes on the source and writes the lossless master directly as its segments, so the master is never on disk whole beside them. `master` writes it whole, for your own tools. An output encoded from a directory carries no scene tags.

> `split --list-scenes` prints the scenes a threshold gives, with the score of every cut, without writing any file. `--threshold` (`-T`) is a probability from 0.3 to 1: higher values keep fewer cuts, and 0.3, the default, keeps every cut TransNetV2 finds. The score of a cut, given as `--threshold`, keeps it and the stronger ones. To cut a source another way (another detector, a minimum length, cuts of your own), split it yourself and give `encode` the directory of its segments (see [Pre-segmented Input](MANUAL.md#pre-segmented-input-optional)).
>
> **Use everything you have.** A hardware encoder decodes with its own GPU: nothing to set. With a CPU encoder (the smallest files, out of the CPU alone), hand the decoding to whatever GPU is in the machine, integrated or Apple silicon included: `--nvdec`, `--vaapi-dec`, `--d3d12va-dec` or `--videotoolbox-dec`. More CPU left for the encoder and the VMAF computations, and the same file out: a GPU is only handed the codecs it decodes to the pixels of a software decode (H.264, HEVC, VP8, VP9, AV1 and VC-1), MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG sources stay on the CPU. The same flags serve `master`, `split` and `vmaf`. A source codec the decoder does not support falls back to software with a warning, a flag contradicting the encoder is refused. The lossless FFV1 intermediate has no hardware decoder, and VMAF itself runs on the CPU. The details (AV1 film grain, profiles a GPU does not decode) are in [Hardware decoding](MANUAL.md#hardware-decoding).

## Installation

Standalone binaries for Windows (amd64, arm64), Linux (amd64, arm64) and macOS (arm64) are available on the [releases page](https://github.com/hekmon/sptenc/releases). From the sources, with Go 1.27 or newer: `go build ./cmd/sptenc` in a clone of the repository.

**External Dependencies:**
- `ffmpeg` - built with `libvmaf` **3.2.0 or newer**, the first release with the VMAF v1 models, and with `libx265` (or another supported encoder). Availability:
  - Arch Linux's and Homebrew's (libvmaf 3.2.1), and the builds linked from [ffmpeg.org](https://ffmpeg.org/download.html) for Windows and Linux (BtbN's GPL ones, gyan.dev's from 9.0.1 on) have both. gyan.dev's 8.1.1 has a libvmaf without the v1 models.
  - Debian's and Ubuntu's have no `libvmaf`, RPM Fusion's uses Fedora's, which is 3.0.0 on Fedora 43 and 44 (3.2.1 in Rawhide), and Fedora's own `ffmpeg-free` has no `libx265` (`libsvtav1` works with it).
  - If yours lacks one, the [build guide](https://gist.github.com/hekmon/b273e55139183370c5000f766fccc128) compiles a static ffmpeg with both, libvmaf included from its current sources. It is written for Ubuntu 24.04 under WSL on Windows.
  - HDR10 (PQ) sources need more, which no release has yet: Netflix's HDR models are in libvmaf's master branch, and only ffmpeg's master branch hands libvmaf the colours of the frames they need. They run with an ffmpeg built from its master from commit 58584087 (2026-10-27) on, with a libvmaf carrying the HDR models, built with zimg; `sptenc check` says whether yours runs them. Every PQ output declares a content light level, the source's, or measured on its pictures before the search when the source declares none, so a PQ source is encoded with `libx265`, `hevc_nvenc`, `hevc_vaapi`, `hevc_d3d12va`, `hevc_videotoolbox`, `libsvtav1` or `av1_nvenc`, the encoders whose files were measured to hold the static metadata on every keyframe (see [HDR sources](MANUAL.md#hdr-sources)).
- `ffprobe` - bundled with ffmpeg
- `mkvpropedit` - from [MKVToolNix](https://mkvtoolnix.download/)
- Optional, to keep the Dolby Vision of a source: [`dovi_tool`](https://github.com/quietvoid/dovi_tool) 2.3.5 or newer, and `mkvmerge` and `mkvextract`, from MKVToolNix too. To keep its HDR10+: [`hdr10plus_tool`](https://github.com/quietvoid/hdr10plus_tool) 1.7.2 or newer, and the same `mkvmerge` and `mkvextract`. Without them its Dolby Vision or its HDR10+ is dropped, and the run says so (see [HDR sources](MANUAL.md#hdr-sources)).

On Windows, `winget install Gyan.FFmpeg` installs gyan.dev's latest ffmpeg, 9.1 with libvmaf at the time of writing, and puts `ffmpeg` and `ffprobe` in the `PATH`; `winget install MoritzBunkus.MKVToolNix` installs MKVToolNix, whose installer puts `mkvpropedit` in `C:\Program Files\MKVToolNix` and not in the `PATH`: sptenc looks there when the `PATH` holds none.

Run `sptenc check` to verify everything is found and usable: it loads both VMAF models for real and prints the version libvmaf reports, then lists the two HDR models, the optional programs that keep Dolby Vision and HDR10+, and the encoders, an asterisk marking those that take HDR10 (PQ) sources. The binaries are looked for in the `PATH`, and nothing is run from the current directory: an `ffmpeg.exe` kept beside your files is given by its path, `--ffmpeg-path .\ffmpeg.exe` (see [where the binaries are looked for](MANUAL.md#installation-details)).

## Going further

Still here? The [manual](MANUAL.md) covers everything else: VMAF models and thresholds, encoder choice and file size, scene detection, the QP search and its cache, the output and its tags, and how sptenc compares to other approaches. The measurements behind the figures, on real contents and synthetic clips, are in [BENCHMARKS](BENCHMARKS.md).

## License

MIT. See [LICENSE](LICENSE).

sptenc embeds TransNetV2's network and weights, under the MIT License, Copyright (c) 2020 Tomáš Souček: see [transnetv2/transnetv2.LICENSE](transnetv2/transnetv2.LICENSE). `sptenc --license` prints both licences. TransNetV2 runs in a child process at the idle priority, its matrix products in assembly where the CPU allows, the same cuts everywhere; `sptenc --version` says which code runs (see [TransNetV2](MANUAL.md#transnetv2)).
