# pipeline: the adapter and the scene detection

Why `pipeline` is written as it is, for who changes it. A program importing it reads its package doc (`go doc github.com/hekmon/sptenc/pipeline`).

1. [The adapter](#the-adapter)
2. [Scene detection](#scene-detection)

## The adapter

`EncoderAdapter` (`encoder.go`) gives `core` the encoders of `ffmpeg`: it implements `core.SegmentEncoder`, and chooses for each encoder its function, its preset and its device.

**The switch of `Encode` is long and explicit on purpose.** Each encoder has its own function, its own options and its own exceptions; a generic call would save a few dozen lines and hide which encoder gets what ([why the functions are written out too](../ffmpeg/README.md#one-explicit-function-per-encoder)).

**A new encoder, or another preset**, is followed in all of these:

| Where | What |
|---|---|
| `ffmpeg/hevc.go`, `ffmpeg/av1.go` | Its function, every flag written out |
| `ffmpeg/encoders.go`, `ffmpeg/helpers.go` | `IsGPU`, `GetEncoderQPRange`, and `GetCPURelative`, for other programs (nothing in sptenc calls it) |
| `pipeline/encoder.go` | Its case in `Encode`, with its preset and its device |
| `metadata/tags.go` | The preset tag of `GenerateTags`, with the very value used here |
| `cmd/sptenc/encoders.go` | The list the commands offer |

**`Name` is what the QP statistics are kept under**, so a setting that changes from one machine to another and moves the QPs is in it. There is one: [the B-frames of `hevc_d3d12va`](../ffmpeg/README.md#b-frames-and-the-driver), whose name ends with `~bf0` without them. With them it has no mark, so that the statistics sptenc v0.2.0 gathered, with ffmpeg's default of two, are still read. The front-end asks the GPU, sets `D3D12VANoBFrames`, then reads `Name`.

**`Trial` encodes with a copy of the adapter**, through `Encode`: what is tried is what a segment gets, whatever is added to a function later ([the trial](../ffmpeg/README.md#the-trial-of-an-encoder)).

It joins the encoders a PQ source is taken with (`hdrStaticEncoders`, `cmd/sptenc/helpers.go`) only once measured ([HDR sources](../cmd/sptenc/README.md#hdr-sources)). `libaom-av1` has a case here and is not offered: it is too slow for a search that encodes each segment several times.

## Scene detection

`DetectScenesTransNetV2` decodes the first video stream into TransNetV2, a neural network finding shot boundaries ([transnetv2](../transnetv2/README.md)), and turns its probabilities into cuts. `encode` and `split` cut at every one it returns.

### The rules

- **Every cut at or above the threshold is a segment boundary**, and nothing else is: no minimum length, no merge (`TestEveryCutKept`). Where the cuts fall is `transnetv2.Cuts`' business, not the network's.
- **Scenes are detected on the source, never on a master made from it.** The master of a full range source does not hold its pictures, and scores otherwise.
- **Frame N fed is frame N of the master**: every frame of the source is fed once, and a cut is an index, not a time (the comment of `DetectScenesTransNetV2`).
- **The threshold is compared with the score as printed**, rounded to 4 decimals, so that a score of `split --list-scenes` can be given back as a threshold.
- **The conversion of the frames to RGB stays ffmpeg's default**, each frame read as it declares, an RGB one not converted at all. Gray in limited range alone goes through a filter first: ffmpeg would read it as full range, and the cuts would depend on the decoder, a GPU giving YUV ([scores](../BENCHMARKS.md#what-the-scene-detection-reads)). The conversion is not exact, and it is what the network was validated on. Another one needs the detection measured again, and the maintainer's agreement (the comment of `ffmpeg.FeedFrames`).
- **The network is run by the function the caller gives** (`RunNetwork`), refused when nil: in `sptenc`, a child process at the idle priority ([why](../cmd/sptenc/README.md#the-detections-child-process)).

### How to judge a change

sptenc makes the smallest file for a quality held *per shot*. A segment holding several shots passes on their pooled score, and the bad one goes unseen. So a detector, a minimum length or a threshold is judged on **the shots left under the gate**; the size is what holding them costs, and the search time is no argument against holding them better.

**The default threshold is the floor, 0.3**: every cut the network finds. A missed cut puts two shots under one gate; a false one costs a keyframe and a search, with the gate still held on each side. This is the maintainer's decision, and so is changing it. Its basis is in the comment of `SceneThresholdDefault`.

### Rejected

The measurements are in [Scene detectors per shot](../BENCHMARKS.md#scene-detectors-per-shot), the summary for users in the [manual](../MANUAL.md#why-transnetv2-alone-and-every-cut).

- **ffmpeg's `scdet`, alone or as a choice.** At the same minimum length, its segments always left more time in shots under the gate. It misses cuts, and a shorter minimum length does not bring them back.
- **A minimum length, merging the short segments into a neighbour.** The longer it was, the more shots were left under the gate.
- **A search of the threshold for the smallest file.** The threshold hardly moves the sizes, and the smallest file is the wrong judge: dropping cuts can win on size by pooling a bad shot with good ones.
- **Detectors as plugins.** Go's `plugin` does not exist on Windows, needs cgo, and ties a plugin to the exact toolchain and dependencies of the binary. With any program speaking a protocol instead, sptenc would not know on which scale a threshold is.

To cut a source another way, with another detector, a minimum length or cuts by hand, the user gives `encode` a [pre-split directory](../MANUAL.md#pre-segmented-input-optional). That is what they are for.

### Still open

What could change the above, on contents of the same kind as those measured:

- The cuts themselves were checked by eye on [a sample](../BENCHMARKS.md#transnetv2s-cuts-checked-by-eye), by one person, on still frames: more of them, in motion, and the cuts every detector misses.
- Live action with little motion, where the keyframes of short segments cost the most; `libx265` on a whole film; and those runs, made with the network's PyTorch version, made again with the one sptenc has.
- The threshold of 0.3 against others on more contents, mostly for the cuts scoring 0.3 to 0.5.
- On the action stretch measured, the sizes compared are mostly those of [the CAMBI walks](../BENCHMARKS.md#what-the-cambi-gate-weighs-in-the-stretchs-sizes): whether that banding is visible, how often `libx265` walks there, and `hevc_nvenc` on it.
- What a percentile threshold means on a segment of a few frames.
- PQ pictures reach the network converted to RGB without tone mapping. That was not measured against a reference.
