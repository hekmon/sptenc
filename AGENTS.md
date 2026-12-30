# sptenc for contributors and coding agents

Read this before modifying any code. It holds what sptenc is, where things live, the rules a change breaks without knowing, and where each kind of documentation goes. The reason of a rule is in its line or one link away: read it before you argue with the rule.

## What sptenc is

`sptenc` is a perceptual-quality, VMAF-driven video encoder written in Go. Its promise: **every scene of the output meets a VMAF floor, measured on the segments that end up in the file, at the smallest size that passes.** Archival is one of its uses, not the only one. It is not a general-purpose ffmpeg wrapper, nor a streaming ladder builder.

What an `encode` does:
1. Detect the scenes, and cut a lossless master at each of them. A directory of segments cut beforehand is taken too.
2. For each segment, search the highest QP (the smallest file) passing every VMAF threshold enabled, encoding again as long as one fails.
3. At that QP, measure the banding the encoder added (CAMBI), and lower the QP one step at a time while it is above its thresholds.
4. Merge the segments kept, score the whole video, then add the original's audio, subtitles and attachments, and write the results into the tags.

It is a closed control loop, not a script calling ffmpeg: a change of ten lines in the search, the thresholds, the cuts or the caches can undo months of tuning. When you weigh a change, compare with what others guarantee: Av1an aims probes at a score, a single CRF pass gives an average, sptenc holds a floor on every segment ([MANUAL](MANUAL.md#compared-to-other-approaches)).

## Where things live

| Package | What it holds | Design record |
|---|---|---|
| `core/` | The QP search, its caches, the VMAF and CAMBI gates | [core/README.md](core/README.md) |
| `ffmpeg/` | Every ffmpeg and ffprobe command: encoders, master, merge, remux, VMAF, frames, HDR metadata | [ffmpeg/README.md](ffmpeg/README.md) |
| `pipeline/` | The adapter between `core` and the encoder functions, the scene detection | [pipeline/README.md](pipeline/README.md) |
| `cmd/sptenc/` | The commands, the order of an encode, HDR, pre-split directories, the live progress, the child process of the detection | [cmd/sptenc/README.md](cmd/sptenc/README.md) |
| `transnetv2/` | TransNetV2, the shot detector, in Go with NEON, AVX and AVX-512 kernels, its weights embedded | [transnetv2/README.md](transnetv2/README.md) |
| `transnetv2/cores/` | The physical cores of the machine, for a caller choosing the network's threads | package doc |
| `metadata/` | The tags of an output, shared with any other front-end | package doc |
| `lightlevel/` | The content light level of PQ pictures, measured in integers; the standard library alone | package doc |
| `mkvtoolnix/`, `dovitool/`, `hdr10plustool/` | The programs run beside ffmpeg; the last two are optional | package docs |
| `childprocess/` | How every process is started, so that it ends with sptenc | [package doc](childprocess/childprocess.go) |
| `cmd/concurrency-check/` | A program apart, not in the releases: does an encoder give the same output two encodes at a time | package doc |
| module root (`license.go`) | `LICENSE`, embedded for `sptenc --license` | package doc |

No package is internal, and other programs import some of them (`ffmpeg`, `childprocess`, `transnetv2`). The package docs speak to those programs, the READMEs to who changes the code.

Before changing the search, the thresholds, the cuts or the caches, read `cmd/sptenc/cmd_encode.go` (the whole pipeline, in order), `core/interfaces.go`, `core/qpsearch.go`, `core/cambi.go`, `core/predictor.go` and the two caches, `core/cache_persistent.go` and `core/cache_ephemeral.go`.

## Rules not to break

### The promise

- **Never measure less to go faster**: no sampled frames, no probe standing in for the output, no cap on the attempts. Speed is gained around the measurement (GPU encoders, hardware decoding, segments searched at once): sptenc's users accept to spend time for quality.
- **Everything is refused or said, never guessed in silence.** Input that would give a wrong output is refused before the first long step, and no option bypasses such a refusal ([why](ffmpeg/README.md#sizes-that-are-refused)). What can not be kept (dynamic metadata, a stream Matroska can not hold) is dropped with a line naming it.
- **Do not make the results depend on `-C`**: only the time does, but for a segment whose score does not fall as the QP rises, whose QP, measured all the same, can differ ([why](core/README.md#segments-searched-at-once)).

### The search and its caches

- **`core` imports no `ffmpeg`.** It sees the encoders through `core.SegmentEncoder`, which is what lets it be tested without a process ([why](core/README.md#no-ffmpeg-in-core)).
- **The dial is a constant QP, not CRF**, the same for every encoder. CRF was measured; reopening it needs several clips of real content ([why](core/README.md#qp-not-crf)).
- **The VMAF gates apply to fidelity**: the model's score with its CAMBI term off. Do not correct a score with an offset or a ratio, nor move the gates for the banding of the source ([why](ffmpeg/README.md#vmaf)).
- **The banding is measured once, at the QP the search found**, then the QP goes down by one at a time. No CAMBI in the passes of the search, no larger step ([why](core/README.md#the-cambi-walk)).
- **A cache's history weighs one segment** in the run using it, however many files it holds, and the caches learn the QP of the VMAF search, never the walked one. Do not give the history more weight ([why](core/README.md#the-caches)).
- **A forecast is never a result**: every QP kept was encoded, counted and measured ([why](core/README.md#the-search)).
- What identifies a cache is in its file name (encoder, model, score gated, thresholds): a new setting that moves the QPs goes there too ([why](core/README.md#the-caches)).

### The encoders and ffmpeg

- **One explicit function per encoder, every flag written out**, and an explicit switch in `pipeline/encoder.go`. The ffmpeg command is the business logic: do not factor it ([why](ffmpeg/README.md#one-explicit-function-per-encoder)).
- A new encoder or preset is followed in `ffmpeg/` (its function, `GetEncoderQPRange`), in `pipeline/encoder.go` and in the preset tag of `metadata/tags.go` ([the whole list](pipeline/README.md#the-adapter)).
- **NVENC runs without adaptive quantization, with a lookahead.** Judge a flag on the size reaching the gates on real contents, live action and animation, never on a score at the same QP. Do not add `-b_qfactor`, `-b_qoffset` or `-init_qpB` ([why](ffmpeg/README.md#nvenc)).
- **`av1_nvenc` encodes again without B-frames when the driver cut a packet short**, going by ffmpeg's error lines: ffmpeg can end with status 0, pictures missing ([why, and how to tell it is fixed](ffmpeg/README.md#the-packets-av1_nvenc-cuts-short)).
- **`hevc_d3d12va` asks the GPU whether it takes B-frames**, by an encode before the run. Do not turn them off for all, nor choose by vendor ([why](ffmpeg/README.md#b-frames-and-the-driver)).
- **The function of a hardware encoder writes the mastering display and the light level of an HDR input on every keyframe** (`planHDRStatic`): the encoders write zeros, or nothing. A new one does too ([why, and how to tell it is fixed](ffmpeg/README.md#the-static-metadata-of-the-hardware-encoders)).
- **VideoToolbox**: one encode at a time in a process, the parameter sets before every keyframe, the colours of the decoded frames written in them ([why](ffmpeg/README.md#videotoolbox)).
- **Every command names its streams**: `-map`, or `-an` where a filter graph feeds the output. The video read is `0:V:0`, never `0:v:0`, which takes a cover listed first; behind the concat demuxer, which loses the mark of a cover, it is read by its index. It is described by `VideoTrackSkippingCovers`, never `VideoTrack` ([why](ffmpeg/README.md#the-streams-a-command-reads)).
- **The size of a video's pictures is `DecodedSize`**, its container's crop and rotation applied, not ffprobe's width and height ([why](ffmpeg/README.md#the-size-of-the-pictures)).
- **Every encode of decoded frames numbers them by their index** (`encodeTimestamps`), from 0 in the pipeline, first in its filter chain ([why](ffmpeg/README.md#frames-numbered-by-their-index)).
- **A merge states the duration of every segment and snaps the timestamps to the frame grid.** Neither is optional, and `concat` reads its merge back before it says it worked. A change to how segments are cut or merged is checked frame by frame against the master, in seconds ([how](ffmpeg/README.md#putting-segments-back-together)).
- **The output's colours are those of the encoded video**; the original's fill in only what it leaves undeclared. The original gives everything but the video ([why](ffmpeg/README.md#the-remux)).
- Where the remux reads streams apart, do not bring back `-max_interleave_delta 0`: a packet out of order tells of an input waiting for a stream ([why](ffmpeg/README.md#the-remux)).
- **An RGB, 4:4:4 or limited range gray source is converted once**, by sptenc, an RGB one with a stated matrix, the chroma on the left (`RGBToYUVFilter`, `FullChromaToMasterFilter`, `LimitedGrayToMasterFilter`). No step converts one by itself ([why](ffmpeg/README.md#the-master)).
- **VMAF compares pictures, not labels**: past the one conversion its master went through, `encode` converts no colour before libvmaf ([why](ffmpeg/README.md#vmaf)).
- **Every encode declares the chroma location of its pictures** through its codec's bitstream filter, and a step converting to 4:2:0 declares where it sites the chroma ([why](ffmpeg/README.md#chroma-locations)).
- The master stays FFV1: a second mastering path needs a new fact, such as a much faster hardware decoder ([why](ffmpeg/README.md#the-master)).
- VMAF runs on the CPU with the v1 models. No v0 selection, NEG flag nor CUDA path to be brought back: `--vmaf-model` reaches any model ([why](ffmpeg/README.md#vmaf)).

### Scenes

- **One detector, and every cut at or above the threshold is a segment boundary.** A second detector, a minimum length, a merge of short scenes or a search of the threshold were measured or weighed, and rejected: cutting otherwise is a pre-split directory ([why](pipeline/README.md#scene-detection)).
- Judge the detection on the quality held per shot, not on file size ([why](pipeline/README.md#how-to-judge-a-change)). The default threshold is the maintainer's decision: ask before you change it.
- Scenes are detected on the source, never on a master made from it ([why](cmd/sptenc/README.md#the-order-of-an-encode)).
- **TransNetV2 gives the same bits on every platform.** Every product is rounded before it is added, no `math.Exp`, no fused multiply-add, in the Go code as in the kernels. A change keeps the committed probabilities and stays within 1e-6 of PyTorch's ([why](transnetv2/README.md#the-same-bits-everywhere)).
- `transnetv2` imports the standard library and, on amd64, `golang.org/x/sys/cpu`, no other package of the module.
- The network runs in a child process of sptenc, without a fallback in sptenc's own ([why](cmd/sptenc/README.md#the-detections-child-process)).

### The commands

- **Constant frame rate and progressive pictures only.** A variable rate is a change of design, not a flag ([why](cmd/sptenc/README.md#constant-frame-rate-only)).
- **Files that go together declare the same video.** `concat` and pre-split directories refuse one that differs, naming it. Do not bring back a merge that warns: `encode` is what converts ([concat](cmd/sptenc/README.md#the-concat-command), [pre-split](cmd/sptenc/README.md#pre-split-directories)).
- **PQ pictures are scored by an HDR model, SDR ones by an SDR model, or refused** by `encode`. Do not turn an HDR refusal into a warning ([why](cmd/sptenc/README.md#hdr-sources)).
- An encoder joins those a PQ source is taken with (`hdrStaticEncoders`) once `TestHardwareEncodersKeepHDRStaticMetadata` passes on a machine that has it ([why](cmd/sptenc/README.md#hdr-sources)).
- **A PQ output declares a content light level wherever one can be measured.** A pair the source declares whole is kept ([why](cmd/sptenc/README.md#the-content-light-level)).
- **Dolby Vision and HDR10+ are kept or dropped, each on its own.** A failure drops one with its cause and never refuses the source; an output carrying them is checked under another name before it takes its own ([why](cmd/sptenc/README.md#carrying-dynamic-metadata)).
- The RPUs and the HDR10+ messages are put on the frames by sptenc, by their timestamps. Do not hand that order back to dovi_tool or hdr10plus_tool ([why](cmd/sptenc/README.md#dolby-vision)).
- Programs are looked for in the `PATH` (on Windows, MKVToolNix's also where its installer puts them), never in the current directory; a path given by a flag is run as it is, without a fallback ([why](cmd/sptenc/README.md#where-the-programs-are-looked-for)).

### Processes

- Outside the tests, **every process is started through `childprocess.Command` or `CommandContext`**, never `os/exec`, and nothing else writes a command's `SysProcAttr`. `TestNoDirectStart` reads the module for it.
- Nor does that code call `runtime.LockOSThread`: on Linux a child dies with the thread that started it.
- The `main` of a new program calls `childprocess.SetUpProcess` first ([why, for the three](childprocess/childprocess.go)).
- Long runs are asked for the idle priority, short calls for nothing ([why](cmd/sptenc/README.md#the-priority)).
- A cancelled run returns its cancellation, and leaves no output file ([what is left](cmd/sptenc/README.md#stops-and-failures)).

## Build and tests

- `go build ./cmd/sptenc` builds it, with the Go of `go.mod` and no C compiler. `build.sh` makes the zips of a release; its list of targets and the one of `.github/workflows/release.yml` are kept the same. What to install beside it is in [README.md](README.md#installation), and `sptenc check` verifies it.
- `go test -timeout 30m ./...` runs everything: with ffmpeg and the HDR models, `cmd/sptenc/` alone takes longer than Go's limit of 10 minutes a package, and fails on it (13 to 22 minutes on 16 cores, by what else ran). Tests that need ffmpeg, an encoder, the HDR models or an optional program skip without them, so read what was skipped before you call a run complete.
- `go test -short -timeout 30m ./...` skips the three slow reruns of `transnetv2/` and nothing else. A change to `transnetv2/`, to the scene detection of `pipeline/` or to `go.mod`, and a release, is checked **without** `-short`. Nothing enforces it: the only workflow (`.github/workflows/release.yml`) builds the zips of a release and runs no test ([times and limits](transnetv2/README.md#running-the-tests)).
- `core/` is tested with a mock encoder, without ffmpeg. **A change to `core/` comes with a test.**
- A test of a rule is seen failing without the rule before it is trusted.
- Tests use small synthetic clips, and cache and temporary directories of their own.
- What a test holds, and why, is in its comment.

## Where things are documented

A statement goes where its job is, once; the others link to it.

| Place | What goes there |
|---|---|
| `README.md` | What sptenc is and its commands |
| `MANUAL.md` | Facts for users: how sptenc works, why, what to expect. A number only when the fact needs one, linked to its measurement |
| `BENCHMARKS.md` | Every measurement whole: the machine, the content, the settings, the tables, what was compared with what, what it does not settle |
| Package doc (Go) | What a package does and guarantees, for a program importing it |
| Package `README.md` | The design decisions of a package: what was chosen, what was rejected and why, the limits. The current design, not its history |
| Code comment | The reason of the code it sits on |
| Test comment | What the test holds and the case it comes from |
| `AGENTS.md` | What a newcomer must know before a change, a line or two each, linked to its reason |

- **`AGENTS.md` stays around 3,000 words, 3,500 at most** (`wc -w AGENTS.md`). A new rule that does not fit in two lines goes to a package README, and only its line comes here. A decision nobody would break by accident does not come here at all.
- Every figure, wherever it is, is measured or sourced, and a size names what it is compared with. A figure of the manual without a measurement in `BENCHMARKS.md` or a cited source is removed.
- History is git's: do not write what the code used to do, unless it is an option rejected, with its reason.
- When a section moves or is renamed, the comments and documents naming it follow in the same commit (`grep -rn "README.md, " --include=*.go .`).
