# ffmpeg: the commands of ffmpeg and ffprobe

Why `ffmpeg` runs ffmpeg the way it does: what was chosen, what was rejected, what is not known. For who changes the package; a program importing it reads its package doc (`go doc github.com/hekmon/sptenc/ffmpeg`).

1. [One explicit function per encoder](#one-explicit-function-per-encoder)
2. [NVENC](#nvenc)
3. [VideoToolbox](#videotoolbox)
4. [D3D12VA](#d3d12va)
5. [The static metadata of the hardware encoders](#the-static-metadata-of-the-hardware-encoders)
6. [The master](#the-master)
7. [Frames numbered by their index](#frames-numbered-by-their-index)
8. [The streams a command reads](#the-streams-a-command-reads)
9. [Putting segments back together](#putting-segments-back-together)
10. [The remux](#the-remux)
11. [VMAF](#vmaf)
12. [Chroma locations](#chroma-locations)
13. [Reading HDR side data and packets](#reading-hdr-side-data-and-packets)
14. [Raw frames](#raw-frames)

The reasons are kept next to the code they explain, with the measurements behind them. This file gives the decisions and names the function to read.

## One explicit function per encoder

`hevc.go` and `av1.go` hold one function per encoder, and each writes out every flag it gives ffmpeg. **The command is the business logic here**: read one function, and you know what that encoder is asked.

The same constant QP is asked in a different way from each:

| Encoder | How a QP of X is asked | What to know |
|---|---|---|
| `libx265` | `-qp X` | x265 turns its adaptive quantization and cu-tree off by itself |
| `hevc_nvenc`, `av1_nvenc` | `-rc constqp -qp X` | see [NVENC](#nvenc); `av1_nvenc` starts at 1, 0 being its lossless mode, which the driver refused |
| `hevc_vaapi`, `hevc_d3d12va` | `-rc_mode CQP -qp X` | see [D3D12VA](#d3d12va) |
| `hevc_videotoolbox` | `-q:v 101-X` | see [VideoToolbox](#videotoolbox) |
| `libsvtav1` | `-qp X` | ffmpeg sets `aq-mode` to 0 with it: no adaptive quantization |
| `av1_vaapi` | `-rc_mode CQP -global_quality X` | it has no `-qp` |
| `libaom-av1` | `-crf X -b:v 0` | aom's Q mode; too slow for the search, so the commands do not offer it |

**Do not factor these functions**, nor [the switch of the adapter](../pipeline/README.md#the-adapter). The differences are small, belong to one encoder, and break in their own way from one version of ffmpeg to the next. A generic function would save a few dozen lines and cost hours the day one encoder drifts. What makes the search testable is the interface above them, `core.SegmentEncoder`.

What every encoder function does, and a new one must do:

- **Map the video alone** (`-map 0:V:0`): the other streams come from the original at the remux, and an encode holding its video alone starts with it (WHY THE VIDEO ALONE in `HEVCLibx265EncodeQP`).
- **Number the frames first** in its filter chain (`encodeTimestamps`), and write each once (`-fps_mode passthrough`): see [Frames numbered by their index](#frames-numbered-by-their-index).
- **Declare the chroma location** of its input in its bitstream: see [Chroma locations](#chroma-locations).
- **Encode in 10 bits**, 4:2:0.
- **Lower ffmpeg's priority**, unless `OwnPriority` is set, by [the trial](#the-trial-of-an-encoder).
- **Start ffmpeg through `childprocess`**, as every start of the module. Only the constructor of the command is that package's; the arguments stay in the function.

The other places a new encoder touches are listed in [pipeline/README.md](../pipeline/README.md#the-adapter).

### Odd sizes

**An encoder that does not give back an odd width or height is refused by a rule** (`CheckEncodeSize`), which `encode` reads before anything long. Of those run, `libsvtav1` alone gives the pictures back ([measured](../BENCHMARKS.md#odd-picture-sizes)): HEVC has no odd size in 4:2:0, `av1_nvenc` adds a line, `libaom-av1` loses one of chroma.

Rejected:

- **Leaving it to [the trial](#the-trial-of-an-encoder).** For HEVC the answer can not change, and `libaom-av1` gives the right size with wrong pictures.
- **A container's crop on a larger HEVC encode.** ffmpeg crops by whole chroma samples: a 322x182 video its container crops to 321x181 is decoded to 320x180 in software, and to 322x182 by NVDEC.
- **Cropping or padding in sptenc.** The output would not hold the pictures of the source, or would hold more.

Limits:

- `av1_vaapi` was not run, and is let through: the trial refuses it if it pads the size. `TestEncodersOddSizes` tells on a machine that has it.

### The size of the pictures

**The size of a video's pictures is `DecodedSize`, not the width and the height of ffprobe.** Those are the sizes before the crop and the rotation its container can declare: the `PixelCrop` of Matroska or the clean aperture of MP4 and MOV, and a display matrix. ffmpeg applies both to the pictures it decodes into memory, the crop first and by whole chroma samples ([measured](../BENCHMARKS.md#sources-cropped-by-their-container)): the master, the encodes and the inputs of libvmaf have the size they leave. The rule on odd sizes, the trial, the sizes libvmaf takes and the raw frames of the light level go by it.

`AppliedCropping` and `Orientation` say what ffmpeg makes of each, so that two declarations are compared by the pictures they give. The scale and the translation of a matrix count for nothing.

**The pictures a decoder leaves on the GPU have neither** (`keepsOnGPU`):

- **a cropped input is decoded in software** by the functions of NVENC and VA-API, or its encode would have the size before the crop: both were seen to;
- **a turned one stays on the GPU**: ffmpeg writes its encode as it is coded, declaring the matrix, and it is shown as the input is. `EncodeInputSize` gives the size of what is encoded, for the trial.

Limits:

- The VMAF model is still chosen by the height ffprobe gives: a 3840x2160 video its container crops to 3840x1600 is scored with the model of 2160p, where a 3840x1600 one has that of 1080p.
- Both are read from the stream. A frame can hold a display matrix too, from its bitstream, which ffmpeg obeys as well: it is not read.

### The trial of an encoder

**Whether an encoder works here, on pictures of this size, is asked of the encoder** (`EncodeTrial`, called by `EncoderAdapter.Trial`): two black pictures, at the size the encodes will be given and the rate of the source, go through the function and the arguments of a segment, before anything long. ffmpeg starts an encoder whatever the size and fails at the first picture, which was at the first segment, once the master is written.

- **Two pictures**: one coded alone, one predicted from it. Every encoder run answers on them, the end of the input flushing those that hold pictures back. `hevc_d3d12va` needs eight, for its B-frames.
- **The size of the encode is read back**: an encoder that pads a size says nothing of it, and libvmaf refuses its first encode. It costs one ffprobe. The number of its frames is not: the search counts those of every encode.
- **A failure that may pass is tried again 5 s later, then 15 s after** (`probeWaits`), and refuses the run only after the third. Other encodes holding every session of an NVIDIA GPU, or its memory filled, refuse an encoder for a moment, and the first segment of a file comes after its detection and its master: the run would have worked. A second try at once meets the same lack ([measured](../BENCHMARKS.md#the-trial-of-the-encoders)).
- **A failure that lasts refuses at once**: a size, a rate, no GPU, a wrong index, told by ffmpeg's words (`encodeTrialCauses`), the text of each having been seen. Whatever is not known to last is waited for. The advice says no more than those words.
- **A timeout refuses nothing**: a slow machine encodes all the same. The probe of `hevc_d3d12va` counts one as a failure, having another encode to turn to.
- **Pictures that can not be made refuse a run only where it needs FFV1 itself**, for its masters. A directory whose segments are encoded as they are does not: it goes on, untried, with a line saying so (`ErrProbePictures`).
- **At sptenc's own priority** (`OwnPriority`), as every short call: at the idle one, a busy machine would make it time out.
- **`hevc_d3d12va` keeps its own probe**, which answers another question too, and only the making of the pictures and the run of an encode within a timeout are common to both (`makeProbeClip`, `probeEncode`).

Rejected:

- **Raw video for the pictures, to ask nothing of FFV1.** Matroska takes none without an option of its own and NUT, which does, is one more thing ffmpeg can lack; two pictures of 7680x4320 are 199 MB there, 1 MB in FFV1.
- **ffmpeg's warnings in the trial**, which name what an NVIDIA GPU lacks ("Width 8194 exceeds 8192") where its errors do not: the command would no longer be that of a segment.
- **A table of the limits.** They follow the encoder's version, its preset, the GPU and its driver, and say nothing of a missing driver.
- **Another preset of `libsvtav1` for 8K.** The run would not be the one asked, nor its statistics those of the others.
- **The first pictures of the source.** Decoding, converting and measuring them would delay the answer, and fail for what is not the encoder.
- **A timeout that refuses**, for a driver that hangs: nothing tells it from a slow machine.

Limits:

- The pictures declare no colours and come from FFV1: the hardware decoding of a pre-split segment, the conversion of its pixel format, the light level and the mastering display of a PQ source are not tried.
- The memory of a whole segment, and that of several at a time, are not either.
- **A size `hevc_videotoolbox` does not take is refused after the two waits**, not at once: ffmpeg gives VideoToolbox's error number, says for one of the two (-12903) that the encoder may be busy, and names the size only among what may be wrong ([measured](../BENCHMARKS.md#the-trial-of-hevc_videotoolbox)).
- **Above some 100 million pixels, ffmpeg does not read back the FFV1 it writes**: the trial fails there with every encoder, and refuses a directory whose segments would be encoded as they are.
- `hevc_vaapi` fails on pictures wider than 8192 with words that do not name the size (`internal encoding error`), its driver saying that it takes up to 16384 ([measured](../BENCHMARKS.md#the-sizes-hevc_vaapi-takes)): such a width is refused after the waits. A size outside what the driver says is refused at once.
- `av1_vaapi` was not run.

## NVENC

`hevc_nvenc` and `av1_nvenc` follow the same rules. The full reasons are over the flags, in `HEVCNVEncEncodeQP`.

### No adaptive quantization

NVENC applies its spatial and temporal adaptive quantization under `constqp` too, so both are turned off explicitly. With them off, 20 real segments reached fidelity 93 with [22% less data](../BENCHMARKS.md#nvenc-adaptive-quantization), and each of them was smaller.

They do hold banding down, but at a cost on every segment. The CAMBI gate measures the banding on each segment and lowers the QP only where it is too high: judging it is the gate's work, not a heuristic's. **If NVENC's banding matters, the CAMBI thresholds are the dial.**

Do not turn it on, nor tune it, without the size *at the gates* on real content. A better score at the same QP proves nothing, since the search moves the QP.

### A lookahead of 32

Every input gets `-rc-lookahead 32`, whatever it holds. It is one choice for every content: on the animation measured it cost 3% at most; on the live action, all of it PQ, going without cost up to 12% ([figures](../BENCHMARKS.md#nvenc-lookahead)).

With a lookahead, `hevc_nvenc` writes a mastering display and a light level of zeros on the last keyframes of a segment. sptenc writes the right ones [itself](#the-static-metadata-of-the-hardware-encoders): **no HDR input gets a lookahead without that writing.**

Rejected:

- **No lookahead for any source**: up to 12% larger on live action.
- **No lookahead for a PQ source**, whose keyframes are then all right: up to 12% larger, for a defect corrected in about a second for a segment of [half a gigabyte](../BENCHMARKS.md#where-the-values-are-lost).
- **A setting per kind of content**: one choice for every content.
- **`-b_qfactor`, `-b_qoffset`, `-init_qpB`**, which change how the QP is spread over the frame types. sptenc finds the QP a user would choose for an encoder with its own settings; it does not retune the encoder. Do not add them.

Do not remove the lookahead nor change its depth without the size at the gates on live action *and* animation.

**Limits.** No live-action SDR source and no PQ animation was measured: the two sets differ in content, in dynamic range and in VMAF model, and which of the three makes the difference is not known. The excerpts are short (4 minutes at most), from one machine and one driver, and `av1_nvenc` was run on animation alone. Shots holding a flash or a fade, where the lookahead's scene-cut and B-frame decisions could matter, were not looked at apart.

### What is converted before the upload

The frames NVDEC decodes stay on the GPU, where `scale_cuda` brings them to 10 bits. Those of a software decode are uploaded, then converted the same way, when `scale_cuda` takes their format (`scaleCUDATakes`). It refuses the others, and every encode of a pre-split directory of such segments failed: gray, an alpha channel, 12 bits in planes, MJPEG's full range. **Those are converted to `p010le` on the CPU, then uploaded.** The levels, the range and the chroma of each kind are checked on real encodes (`TestUploadEncodesEveryFormat`, [figures](../BENCHMARKS.md#what-the-nvenc-functions-upload)).

- **The list is of the formats that pass**, with the master build and with 9.0.2, so that one nobody tried is converted rather than given to a filter that may refuse it.
- Rejected: **converting every software decode on the CPU.** It is simpler, but the FFV1 master, what most encodes read, passes as it is, and its command stays what it was.

The VA-API functions convert more of them on the CPU: see [VA-API](#va-api).

### The packets `av1_nvenc` cuts short

**An encode of which a packet is cut short is made again without B-frames** (`-bf 0`, in `AV1NVEncEncodeQP`), and said. Every other encode is made once, by the command it always had.

**What happens.** In AV1, the later pictures a B-frame refers to travel in its packet: up to three pictures in one. NVIDIA's driver writes a packet into a buffer sized by the picture alone, about 25 bits per pixel in 10 bits, and cuts there what does not fit. It reports a success, with the size of the buffer as that of the packet. Noise coded at a low QP gets there; the pictures themselves are not damaged, and a packet that fits is whole ([figures](../BENCHMARKS.md#packets-av1_nvenc-cuts-short)).

`hevc_nvenc` puts one picture in a packet, and **with a constant QP, all sptenc asks of it, is free of the defect**: the most extreme noise (every sample at 0 or 1023, at random) takes 81% of the buffer at QP 0. **Its lossless mode (`HEVCLossless`, for programs importing the package) is not**: that noise is cut, 15 to 20 dB from its source, and nothing tells of it. ffmpeg ends with status 0 without a line, every picture is there, and decoding them makes no error. Only comparing the pictures with the source's finds it. Uniform noise comes out exact, as did every other content tried. It is said over `HEVCNVEncEncodeQP` and not worked around.

**Why it matters more than a failure.** ffmpeg sees that the packet is shorter than it says, then does one of two things:

- a bitstream filter reads it first, which is the case of every 4:2:0 input declaring its chroma location: the packet is **left out of the file, and ffmpeg ends with status 0**. Pictures are missing, and only an error line tells of it;
- otherwise Matroska's muxer refuses it, and ffmpeg fails.

So `av1NVEncPacketCut` goes by ffmpeg's lines, not by its status. A packet cut exactly between two pictures gives no line: the function does not see it, but the search counts the frames of every encode, and fails the segment.

**Why without B-frames.** Every packet then holds one picture, which fits: uniform noise at the lowest QP takes 91% of the buffer, and the most extreme noise 99.7%, a content nobody films. Should one be cut there too, the function fails. The segment is still encoded at the QP asked, counted and measured, so a search goes on and the floor holds. It costs size on that encode alone: 0.2% to 11% on those measured.

**The search does not see two kinds of encode.** Where packets were cut, the fidelity of the encode made instead was 100 on every picture, and the size kept falling as the QP rose ([figures](../BENCHMARKS.md#what-the-encode-without-b-frames-costs)). So the QPs the caches learn are not moved, and the name of the encoder in theirs needs no mark, where that of `hevc_d3d12va` without B-frames has one.

Rejected:

- **`-bf 0` for all**, or under some QP: a larger file for contents that never fill the buffer. No QP tells them apart: strong grain was cut at QP 6, light grain not at QP 1.
- **A higher lowest QP** for `av1_nvenc`: a segment that needs less would end as a best effort under its floor, though the encoder can reach it.
- **Fewer B-frames** (`-bf 1`): two pictures in a packet are cut too.
- **ffmpeg's other arguments**: none of those tried enlarges the buffer.
- **`-xerror`**, which makes ffmpeg fail where it leaves a packet out: it stops at the errors of decoding too, and encodes nothing more.

**Where the defect is.** In the driver, behind `nvEncLockBitstream`: it returns `NV_ENC_SUCCESS` for a packet it cut. ffmpeg can not see it there, and could avoid it: with `maxEncodeWidth` and `maxEncodeHeight` set above the size of the picture, which `nvenc_setup_encoder` (`libavcodec/nvenc.c`) leaves at 0, the driver allocates a larger buffer and the same packets come out whole. That a filter's error lets ffmpeg end with status 0 is in `mux_packet_filter` (`fftools/ffmpeg_mux.c`). Seen on an RTX 5090 with driver 621.47, and ffmpeg 9.0.2, 9.1 (Windows) and N-130592-g2f9b44c128.

**Is it still there?** Ask the encoder without the correction:

```bash
ffmpeg -v error -y -f lavfi -i "testsrc2=size=320x192:rate=24:duration=1,noise=alls=60:allf=t+u,format=yuv420p10le" \
  -c:v av1_nvenc -rc constqp -qp 1 -f matroska /dev/null; echo $?
```

- **Still there**: `Error when reformatting data of a packet from stream 0.`, and a status that is not 0 (183).
- **Gone**: nothing but `0`. Add `-bf 0` to see that answer today. Any other error (no GPU, no session) says nothing of it.
- On Windows, `NUL` in place of `/dev/null`, and the status is -1094995529.

`TestAV1NVEncEncodesNoise` asks the same through the function, and is skipped with a line saying so where no packet is cut.

For the lossless mode of `hevc_nvenc`, compare an encode of the most extreme noise with its source:

```bash
ffmpeg -v error -y -f lavfi -i "color=size=320x192:rate=24:duration=0.5,format=yuv420p10le,geq='1023*gt(random(0),0.5)':'1023*gt(random(1),0.5)':'1023*gt(random(2),0.5)'" \
  -c:v ffv1 noise.mkv -c:v hevc_nvenc -tune lossless lossless.mkv
ffmpeg -i lossless.mkv -i noise.mkv -lavfi psnr -f null - 2>&1 | grep -o "average:[^ ]*"
```

- **Still there**: a number, `average:19.756448` on the GPU above.
- **Gone**: `average:inf`, the answer uniform noise gives today (`1023*random(0)` in place of `1023*gt(random(0),0.5)`, and so for the two others).

**What to remove once it is gone**, for the oldest driver and ffmpeg sptenc is to run with, not only the machine at hand:

- in `av1.go`: the body of `AV1NVEncEncodeQP`, `av1NVEncPacketCut`, and the `noBFrames` of `av1NVEncEncodeQP`, which becomes `AV1NVEncEncodeQP` again; the end of its comment, from "An encode of which the driver cuts"; the imports `strings` and `sync`;
- in `hevc.go`: the paragraph on lossless over `HEVCNVEncEncodeQP` and its line at `HEVCLossless`, once the second command says so;
- the tests: `av1nvenccut_test.go`, and `fakeTrialSays` in `encodetrial_test.go`, its case and its mention in the comment of `fakeTrialEncodesEnv`;
- this section, the line of `AGENTS.md` and the paragraph of the manual.

The measurements in `BENCHMARKS.md` stay: they say what was seen, and when.

Limits: one GPU and one driver were run. The buffer may have another size elsewhere: the correction needs it to hold one picture.

## VideoToolbox

The reasons and the figures are in `HEVCVideoToolboxEncodeQP`; the runs are in [BENCHMARKS.md](../BENCHMARKS.md#videotoolbox).

- **The QP is a quality turned over.** `-q:v` goes from 1 to 100, higher being better; the search sees `101-X`. The encoder turns each value into one HEVC QP, in uneven steps: neighbouring values can make the same encode, and some QPs are never reached.
- **`-g 250` and `-bf 1`**: ffmpeg otherwise passes its own defaults on, a keyframe every 12 frames and no B-frame.
- **`dump_extra` must stay.** This encoder writes its quality into the parameter sets, and gives those in the header of the file alone. The merge keeps the header of the first segment, so without a copy before each keyframe every later segment is decoded with foreign parameter sets, into garbage. It is chained *after* the filter declaring the chroma location and the colours, so that the copies carry them: ffmpeg takes one `-bsf:v` per stream, the last one given.
- **The colours are written into the bitstream by `hevc_metadata`**, for this encoder alone ([below](#the-colours-videotoolbox-drops)).
- **Its keyframes after the first are those of open GOPs** (CRA pictures). A stream copy cut there loses the pictures shown before the keyframe, and `encode` refuses such a pre-split directory. Each segment sptenc encodes starts on an IDR picture, so a merge loses nothing ([figures](../BENCHMARKS.md#keyframes-inside-a-segment)).
- **One encode at a time** (`videoToolboxEncodes`). Two encodes at once change each other's output. The lock covers the encode alone: the counts, the VMAF passes and the hardware decodes go on beside it, and do not disturb it ([figures](../BENCHMARKS.md#two-encodes-at-once)).

Rejected for that last point: forcing one segment at a time, which loses the time gained on everything that is not an encode; `-prio_speed 0`, which changes nothing; and documenting the exception, which leaves the output larger and different at each run.

Limits:

- The lock is held by the process. Two programs encoding at once are not kept apart. `cmd/concurrency-check` tests any encoder on any machine.
- The bytes of the stream differ from one lone run to the next; the pictures and the size do not. **Compare those**, never a checksum of the stream.

### The colours VideoToolbox drops

VideoToolbox refuses some of the colours ffmpeg gives it: its bitstream then declares "unspecified" for the BT.470 M primaries and transfer, the BT.470 B/G transfer, the FCC matrix and a few others, under a Matroska track that declares them ([the whole table](../BENCHMARKS.md#the-colours-videotoolbox-writes)). A decoder reads the bitstream. So `HEVCVideoToolboxEncodeQP` gives `hevc_metadata` the range, the primaries, the transfer and the matrix (`hevcColorOptions`), in every parameter set. The pictures do not change.

- **The colours of the first decoded frame, not of the container.** The two can disagree, and the encoder is given the frames. If the frame can not be read, the encode fails: going on would lose colours in silence.
- **Only what the frame declares.** The filter leaves the other fields as the encoder wrote them.
- **No range nor matrix for RGB and gray pictures**, nor for the others that are not YUV: ffmpeg converts them to limited range, whatever they declared. Black and white ones come out at 0 and 1023, which limited range shows as black and white too.
- **The end of `encode` checks the output of every encoder** (`verifyColorMetadata`, `cmd/sptenc`), in the track and in the bitstream. It tells of a bitstream lacking what the track declares, as when an encoder loses a colour, this one included. It warns the same way of a colour the pictures given to the encoder did not declare: an HEVC source with its colours in its container alone, a gray source declaring a matrix. The two are not told apart, and the warning is kept for both: it is true, and the manual says [what it means](../MANUAL.md#output).

Rejected:

- **The same filter in every encoder function.** `libx265`, `libsvtav1` and `libaom-av1` keep every colour they accept, so did NVENC and D3D12VA ([measured](../BENCHMARKS.md#hevc_d3d12va-on-an-nvidia-gpu)) and `hevc_vaapi` ([measured](../BENCHMARKS.md#the-colours-and-the-chroma-location-hevc_vaapi-writes)). A filter would hide what they do, for no known loss. The check tells of one.
- **The check alone, without the filter.** It would warn, at the end of each such encode, of a bitstream the user can not correct with sptenc.
- **The filter alone, without the check.** The next encoder to lose a colour would do it unseen.
- **Following the container.** Where it disagrees with the frames, the output declares colours that are not those of its pictures ([the difference](../BENCHMARKS.md#the-inputs-container-against-its-frames)).

Limit: an output made without these colours and one made with them can be merged by `concat`, and their bitstreams then declare different colours in one file. ffmpeg's command line converts the pictures of the second to the colours of the first when it decodes such a file, unless given `-reinit_filter 0` ([measured](../BENCHMARKS.md#a-merge-of-both-kinds)). Other players were not tried.

## VA-API

### What is uploaded, and what is decoded

**The VA-API functions upload 4:2:0 in 8 and 10 bits alone** (`uploadedToVAAPI`), which their `scale_vaapi` brings to `p010le` without changing a sample, and convert the rest on the CPU. Nothing fails there: `hwupload` takes what the driver has a surface for, and ffmpeg converts the others by itself to the one it finds the closest. On an Intel GPU, that is RGB for pictures with an alpha channel and for gray ones in 10 bits, and the encode declares the matrix of RGB, its colours wrong ([measured](../BENCHMARKS.md#what-is-uploaded)). 4:2:2 and 4:4:4 kept their levels and their colours there, the chroma of 4:4:4 further from its source than the CPU leaves it; they are converted on the CPU, their surfaces being the driver's choice.

**What VA-API decodes is told by more than the codec** (`HWDecoderConfig.decoding`). ffmpeg decodes in software by itself what it has no profile of VA-API for: an encode asking for these pictures on the GPU fails. H.264 is told by the profile of its parameter sets, a lossless stream being described as an 8-bit 4:2:0 one; all-intra HEVC in 4:2:0 by the profile ffprobe gives (`Rext`) and its pixel format, `yuvj420p` in full range.

ffmpeg does name a profile for H.264 in 10 bits (High 10), and asks the driver whether it has it. sptenc leaves it to the CPU all the same: the GPU run does not decode it, so nothing says that another gives the right pictures.

**H.264 stays on the GPU up to 4096 on each side and 36,864 macroblocks**, 4096x2304, the largest picture of the levels up to 5.2. An Intel GPU decodes one of 4096x4096 wrong without an error: the encode was black, the scores the highest, its reference being decoded the same way. Past 4096 on a side it refuses them, which fails the encodes of a pre-split directory ([measured](../BENCHMARKS.md#the-sizes-of-h264)). The size is the coded one, read in the parameter sets: some callers know the codec alone. Sizes between the two were decoded right, up to 4096x4080: what a driver does past the levels it was made for is not relied on, and the CPU gives the same pictures. HEVC, VP9 and AV1 have no such limit: they were right up to 8192x8192.

**AV1 declaring a film grain is decoded in software.** The decoder draws it, and the specification lets it draw one that only looks the same: VA-API's differs from the software decode's on every frame ([measured](../BENCHMARKS.md#the-film-grain-of-av1)), so the master, the scores' reference and the output would depend on the decoder. NVDEC's is the same, and keeps these streams. The sequence header tells it (`av1FilmGrain`), which every container gives but those ffmpeg writes with `librav1e`, Matroska and MP4: such a stream is decoded in software too. Rejected: taking the grain off (`-export_side_data film_grain`), which gives the same pictures on both, but not those of the source.

Limits:

- One Intel GPU was run. A GPU that decodes less, as an older one without HEVC in 4:2:2, makes the encodes of such segments fail: nothing asks it what it decodes.

## D3D12VA

`HEVCD3D12VAEncodeQP` was run on an NVIDIA GPU alone: the runs are in [BENCHMARKS.md](../BENCHMARKS.md#hevc_d3d12va-on-an-nvidia-gpu).

- **B-frames are asked of the GPU, by an encode** (`HEVCD3D12VABFramesProbe`): eight black frames of the source's size through the encoder's own function, with B-frames, then without if that fails, then with them once more. Where it fails without them too, it waits before it refuses, as [the trial](#the-trial-of-an-encoder) does. `-bf` is always written out, 2 or 0. Do not turn them off for all, nor leave them on unasked. See [the driver](#b-frames-and-the-driver).
- **Every picture goes through memory**, in 10 bits, then `hwupload`, whichever decoder gave it. Kept on the GPU, the pictures of a decoder fail the encoder at the sizes their stream codes larger than it shows, 1080p from `hevc_nvenc` among them. `scale_d3d12`, which would convert the 8-bit ones there, changes their colours.
- **ffmpeg 9.1 at least**: an older one can not write a segment into Matroska and says `Could not write header`. The probe writes one, so it tells of it before a master is made.

### The index of the GPU

**An index Windows has no GPU for is refused by sptenc** (`CheckD3D12VADevice`), for the encoder and for the decoder of every command. ffmpeg opens Windows' default GPU instead, and says nothing: the run would work, on another GPU than the one asked. CUDA and VA-API fail on theirs.

ffmpeg's log names the GPU an index gave it (`Using device`), and names none when it fell back. So the check opens the index with ffmpeg and looks for that line. It refuses only if the first GPU has the line: with an ffmpeg that changes its words the check finds nothing, and refuses nobody. The index 0 is not checked.

The adapters ffmpeg names and fails to open are left out of the list a refusal gives: so is Windows' software one (`Microsoft Basic Render Driver`), listed after the GPU of the machine measured.

Rejected: listing the GPUs through Windows' own interface, a second reading of what ffmpeg reads, which could disagree with it.

### B-frames and the driver

**An NVIDIA driver fails on the B-frames ffmpeg sends, and ffmpeg can not be told to send others.** Direct3D 12 takes with each picture a place to write its reconstruction, and a flag telling that later pictures refer to it. For a picture no other refers to, its specification lets the place be missing. ffmpeg gives one all the same, and the driver loses the device: at the first B-frame that is not a reference, which every group of them ends with, whatever their number and depth. Clear the flag of an I frame and it fails the same; give no place, or set the flag on every picture, and B-frames encode ([the proof](../BENCHMARKS.md#why-the-driver-fails)). One of ffmpeg's developers holds it for a defect of the driver ([issue 25216](https://code.ffmpeg.org/FFmpeg/FFmpeg/issues/25216)), and a report there says that B-frames work on an Intel and an AMD GPU.

**Two B-frames, ffmpeg's default**, not three with a reference among them. Three gave files 1% to 6% smaller than two on four generated clips, on one NVIDIA GPU, with an ffmpeg corrected for the measurement ([figures](../BENCHMARKS.md#what-b-frames-save)). That is not the GPUs which get them: on Intel and AMD, two is what was reported to work, and references among B-frames are one more thing for a driver to fail on.

Rejected:

- **`-bf 0` for all.** It takes B-frames from the GPUs this encoder is for, for the defect of one vendor.
- **The vendor, or a list of drivers.** It would be wrong the day a driver or ffmpeg is corrected, and says nothing of a GPU that is not on it.
- **A flag.** The user would learn that it is needed from a failed encode, and would have to think of removing it once a driver works.
- **Waiting for a driver or an ffmpeg that works.** The encoder would fail until then for whoever has the present ones.
- **ffmpeg's own arguments.** None of those tried avoids it.

Limits:

- Only an NVIDIA GPU was run. The case where B-frames pass was run there with an ffmpeg built for it.
- `Failed to create encoder heap` is what ffmpeg says of a size the GPU does not take (128x128 and 8194x256 on an RTX 5090) as of a GPU without memory: such a size is refused after 20 s of waits, like the second.
- `Device creation failed: -22` is not waited for. ffmpeg 9.1 ends with it on an adapter that opens without Direct3D 12's video interface (`d3d12va_device_init` in `libavutil/hwcontext_d3d12va.c`), as Windows' software one, and an adapter has that interface or not. A GPU that does not open, as one without memory, ends with another number (`AVERROR_UNKNOWN`, -1313558101), and is waited for.
- B-frames that fail at both tries for another reason than the driver, as a lack of memory that lasts, are turned off for the run all the same. The run says what was seen, and names NVIDIA's drivers for their error alone.
- ffmpeg leaves the B-frames out by itself on a driver that announces no reference for them (`ff_hw_base_init_gop_structure`), and says it in its verbose log only: the probe passes, and the output has none.

## The static metadata of the hardware encoders

**sptenc writes the mastering display and the content light level of an HDR10 stream into the file of every hardware encode** (`planHDRStatic` and what it returns, `hdrstatic.go`), on every keyframe, before the encode is counted and measured. A player reads them there, as two SEI messages in HEVC and two metadata OBUs in AV1. `libx265` and `libsvtav1` write them. Of the hardware encoders, `hevc_vaapi` alone was seen to on every keyframe:

| Encoder | On its keyframes | Why |
|---|---|---|
| `hevc_nvenc`, with a lookahead | zeros on the last ones of a segment, all of them up to 28 frames | [ffmpeg's wrapper](#hevc_nvenc-and-its-lookahead) |
| `av1_nvenc` | nothing | [the driver](#av1_nvenc) |
| `hevc_d3d12va` | nothing | [ffmpeg hands it none](#hevc_d3d12va-and-hevc_videotoolbox) |
| `hevc_videotoolbox` | nothing | the same |
| `hevc_vaapi` | both, right | [ffmpeg writes them](#hevc_vaapi-and-av1_vaapi) |
| `av1_vaapi` | not run, both as read | the same |

**How it is done:**

- **In the encoder functions**, not in `pipeline` or in `encode`: a program calling `HEVCNVEncEncodeQP` on a PQ file gets no zeros either.
- **The values are those of the first frame of the input**, or the light level the caller gives (`ContentLight`). A PQ or an HLG input is read for them, and any other whose container declares one of the two. The encode of an input declaring neither is left as ffmpeg made it.
- **Read and checked before ffmpeg starts, written once it has ended.** An encode that would end in a refusal is not made.
- **An input that is neither PQ nor HLG never fails for them.** They say nothing of how its pictures are shown, and such an input encoded before anything was written there. What can not be written is left out, the rest written, and a line says it (`ErrHDRStaticLeftOut`), once a run in `encode` for each value, whatever the files it names. For a PQ or an HLG input it is an error: its display reads these values.
- **For every hardware encoder**, the ones that are right too: the same values in place of theirs change nothing, and no list of versions has to be kept.
- **What the encoder wrote is replaced**, zeros included. A stream holding both would leave the choice to the player. In HEVC, the two messages are taken out of an SEI unit they share with others, which stay: ffmpeg's `hevc_vaapi` puts the captions of a picture in that unit (`ff_cbs_sei_add_message`, read in 9.0.2).
- **The Matroska file is read by sptenc and written beside, then renamed** (`matroska.go`). It is read back first: every block must be the same less the units added. Whatever the code does not know is refused, never guessed: lacing, several tracks, an element of unknown size, a keyframe without its headers or that the container does not flag as one, a cluster whose checksum is wrong. The encode of a PQ or an HLG input then fails and its file is removed. The rewritten file has no index (`Cues`): the encode is only read whole.
- **The renaming is tried again for up to 10 seconds on Windows** (`RenameFile`), which refuses it while another program has the file open. An antivirus or an indexer opens a file just closed, and a search renames one for each of its encodes.
- **Where there is something to write, the output is a Matroska file** (`.mkv`, or `.webm` in AV1). Any other is refused.
- **A mastering display declared in part** (its primaries without its luminances, or the reverse) can be said in HEVC, by zeros in the place of what is missing, which is what `libx265` writes and what ffmpeg reads as not declared. It can not be in AV1, where zeros are values: the functions of the hardware AV1 encoders refuse it for a PQ or an HLG input, and leave it out for another. `NoMastering`, which `encode` sets, has `av1_nvenc` encode such an input without it: ffmpeg's `sidedata` filter takes it off the frames, so that the container declares none either. `libsvtav1`, which writes its metadata by itself, has the same setting: left to it, the luminances alone come with primaries at 0,0, and the primaries alone are in the container and not in the stream.

Rejected:

- **An option or a bitstream filter of ffmpeg**: none writes them (read in 9.0.2 and in the master branch of 2026-12).
- **Through a raw stream** muxed again: it loses the timestamps, which the check of a merge holds to the frame.
- **At the end, on the output**: a file of tens of gigabytes would be written twice, and the programs importing the functions would get nothing.

**An encoder no one has run joins those `encode` takes a PQ source with** (`hdrStaticEncoders`, `cmd/sptenc/helpers.go`) once this passes on a machine that has it, its part run and not skipped:

```bash
go test -count=1 -v -run TestHardwareEncodersKeepHDRStaticMetadata ./ffmpeg
```

It encodes clips of 1 to 300 frames with every encoder of the machine, with and without sptenc's writing, and reads every keyframe. It says which encoders are right by themselves.

### Are these defects still there?

One command for all, without sptenc. `ENCODER` is given in each section:

```bash
ffmpeg -mastering_display "G(13000,34000)B(7400,3100)R(33900,16100)WP(15600,16400)L(12340000,37)" -content_light 1234,321 \
  -f lavfi -i "testsrc2=size=640x360:rate=24:duration=0.5,format=p010le" \
  -c:v ENCODER -bsf:v trace_headers -f null - 2>&1 | grep -E "max_c|mastering_lum|luminance_m|video:"
```

On Windows, on one line, `findstr "max_c mastering_lum luminance_m video:"` in place of the `grep`.

- **Still there**: `= 0` at the end of each line above the one holding `video:`, or no line but that one.
- **Gone**: `max_content_light_level … = 1234`, `max_display_mastering_luminance … = 12340000` and `min_… = 37` in HEVC; `max_cll … = 1234`, `luminance_max … = 315904` and `luminance_min … = 61` in AV1. `libx265` and `libsvtav1` in place of `ENCODER` show these answers today.
- **No line holding `video:`** says nothing: the encode failed. ffmpeg 9.0 at least is needed, for the two options.

Then the test above, on every length: "the encoder alone" is skipped with a line saying so for an encoder that is right everywhere.

**What to remove once one is gone**, for the oldest ffmpeg and driver sptenc is to run with, not only the machine at hand. Leaving it costs a rewriting of each PQ encode and nothing else.

- **For one encoder**: in its function, the call of `planHDRStatic` and the writing at the end (`static.write(ctx)`), what its comments say of `ErrHDRStaticLeftOut`, then its line in the table and its section here. Its keyframes are still read by the test, whose part "the encoder alone" is then skipped with a line saying that sptenc no longer writes in its files.
- **With the last one**: `hdrstatic.go` and its test, the rewriting in `matroska.go` (from `matroskaRewrite` on) and its tests, and what `encode` prints of it (`warnLeftOut`). `RenameFile` stays, `encode` naming its output with it, and so does what `av1trackheader.go` reads with. The compiler names what the other files, tests included, still use of the rest, and `grep -rn "planHDRStatic\|ErrHDRStaticLeftOut" .` the comments left.

### `hevc_nvenc` and its lookahead

`ENCODER` is `hevc_nvenc -rc-lookahead 32`: zeros today; `hevc_nvenc` alone shows the right values.

**Where the defect is.** In ffmpeg's `libavcodec/nvenc.c`. `nvenc_send_frame` keeps the two metadata in variables of its own, and `nvenc_set_mastering_display_data` gives the driver their addresses with the picture. With a lookahead the driver holds the picture and reads the addresses later, when the function has returned: it finds what later calls left there, which is mostly the same values. Once the end of the stream is signalled, the function clears its variables and gives no picture, and the driver finds zeros.

**It is proven, not only read**: with a library put between ffmpeg and the driver that copies the two structures where they last, the same ffmpeg writes the right values on every keyframe; with the same library copying nothing, the zeros ([the run](../BENCHMARKS.md#where-the-values-are-lost)). Seen with driver 621.47 and ffmpeg 9.0.2, 9.1 (Windows) and N-130592-g2f9b44c128.

**The values are read late on the other keyframes too.** An input whose metadata change on the way can get those of a later frame. sptenc writes the first frame's on all.

### `av1_nvenc`

`ENCODER` is `av1_nvenc`: the line holding `video:` alone today.

**Where the defect is.** In the driver, or in what it wants to be asked: ffmpeg gives it the addresses of both, for each picture as for HEVC, and it writes no metadata OBU, with a lookahead or without. Structures that last change nothing ([the run](../BENCHMARKS.md#where-the-values-are-lost)). Seen with driver 621.47 and the same three ffmpeg.

### `hevc_d3d12va` and `hevc_videotoolbox`

`ENCODER` is `hevc_d3d12va -bf 0`, with `-init_hw_device d3d12va` first and `-vf hwupload` before `-c:v`: the line holding `video:` alone today. Without `-bf 0`, the encode [fails on an NVIDIA GPU](#b-frames-and-the-driver). On a Mac, `hevc_videotoolbox -profile:v main10 -q:v 50`: the same line alone.

**Where the defect is.** In ffmpeg, which never gives them these metadata: `libavcodec/d3d12va_encode_hevc.c` and `libavcodec/videotoolboxenc.c` name neither (read in 9.0.2 and in the master branch of 2026-12). Seen for `hevc_d3d12va` with ffmpeg 9.1 on Windows and driver 621.47, and for `hevc_videotoolbox` with ffmpeg 9.1 and N-131011-gd65878e7c9 on macOS 27.2.1 (an M4 Max).

### `hevc_vaapi` and `av1_vaapi`

`vaapi_encode_h265.c` and `vaapi_encode_av1.c` write both from the frames (read in the same two). `hevc_vaapi` does, on every keyframe of every clip of the test above, with both ffmpeg (a UHD Graphics 770, iHD 26.4.3): what sptenc writes in its files is what they hold already. It is written all the same: one rule for all needs no list of who is right in which version. `av1_vaapi` was not run.

## The master

`FFV1VideoMaster` writes the lossless file every encode and every VMAF pass of a segment reads: FFV1, intra only, 10-bit 4:2:0, limited range.

**Why FFV1.** It can be cut at any frame, and the CPU decodes it fast. No GPU decodes it, so each attempt decodes it twice on the CPU, and that is accepted. A lossless HEVC master, which NVDEC decodes, was measured: the same outputs for less CPU, but a longer search, NVDEC being the limit, and files 1.9 to 2.6 times as large ([figures](../BENCHMARKS.md#a-lossless-hevc-master-against-ffv1)). A second kind of master is not worth its upkeep without a new fact, such as a much faster hardware decoder.

**Two ways to make segments, one result.** `encode` and `split` have ffmpeg write the master already cut, so that the master and its segments are never on the disk together; `split --master` cuts an existing one (`Segment`). Both share the arguments of the encode (`FFV1VideoMaster`) and those of the cut (`segmentsOutputArgs`), and `TestFFV1VideoMasterSegments` compares their packets. Cuts are frame indexes, not times.

**Never cut the source by a stream copy**: it cuts at keyframes only, and loses frames where the groups of pictures are open (`Segment`).

**Some codecs are always decoded on the CPU**: MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG. Their pictures depend on the inverse DCT of the decoder, and a GPU gives others than ffmpeg (`IsNVDecCompatible`).

**So are some pictures of the other codecs**, by one check every choice of a decoder goes through, the encoder functions' included (`HWDecoderConfig.decoding`); the master is told its decoder by its caller, which asks the same check. The worst is H.264 without chroma: ffmpeg describes it as 4:2:0, NVDEC then gives wrong pictures without an error, and the scores pass, the reference being decoded the same way. Its parameter sets alone tell it, so those of the headers are read, and a file whose sets can not be read is decoded in software. The others fail, or come back from ffmpeg decoded in software ([figures](../BENCHMARKS.md#pictures-nvdec-does-not-decode)). The check leaves to the CPU, for every decoder, H.264 without chroma, though D3D12VA decoded it right on the one GPU tried, and AV1 that is neither 4:2:0 nor, with NVDEC, monochrome: a right picture decoded slowly costs less than a wrong one.

Limit: H.264 that turns to 4:0:0 past its start is not seen, and comes out wrong from NVDEC. Telling it would take reading the whole file (the comment of `decoding`).

### Sources that are converted

**An RGB source is converted once, by `RGBToYUVFilter`**: in the master, and in the final VMAF, which reads the source again. Both then hold the same pictures. The matrix follows the primaries the source declares, or `--rgb-matrix`; the range is limited, and the chroma sited on the left, where HEVC decoders read it when nothing is said.

**A 4:4:4 source is subsampled once, sited on the left too** (`FullChromaToMasterFilter`): ffmpeg sites it in the center by default and declares nothing.

**A gray source in limited range keeps its levels, by `LimitedGrayToMasterFilter`.** swscale reads every gray picture as a full range one, whatever it declares: black comes out at 119 of 1023 instead of 64, white at 869 instead of 940. A final VMAF reading the source the same way passes ([figures](../BENCHMARKS.md#gray-sources-in-limited-range)). The filter goes through full range YUV of the source's depth, then to 10 bits. A gray source in full range, or declaring none, is left to ffmpeg, which is right for it.

- **Limited range is what the stream and the first decoded frame both declare** (`ReadGrayRange`). Each can be wrong alone: a container can say limited over full range pictures, and the frames of ffmpeg's MagicYUV say limited over full range ones ([measured](../BENCHMARKS.md#the-range-of-the-container-and-of-the-pictures)). Where they disagree, ffmpeg's reading stands. The frame is read only where the stream says limited, once per file.
- **The encoder functions do not apply the filter**: a program calling one gives it the master, not the file.
- **No range is read as full range**: ffmpeg's own full range gray declares nothing in several containers, and nothing tells it from limited range.

A step that reads the source as YUV must apply the same filter, with the matrix of the run. The scene detection applies its first half, up to YUV of the source's depth (`limitedGrayToYUVFilter`). The RGB, 4:4:4 and limited range gray segments of a [pre-split directory](../cmd/sptenc/README.md#pre-split-directories) get masters the same way.

Rejected for gray:

- **Refusing it.** The source says what it is, so the right pictures are known.
- **Following the container alone, or the pictures alone**: full range pictures would come out with too much contrast, of the kinds above. Nor is a codec named: the rule holds for the next one.
- **The filter in every encoder function.** The master is where the other sources are converted, once, and the hardware encoders have chains of their own.
- **One conversion straight to 10 bits**: 8-bit codes come out up to 3 too high.
- **`in_range=tv` on the scale filter**: without effect on gray pictures.
- **zscale**: right, but not every ffmpeg has it.
- **Declaring the source's matrix on the master**, to spare the warning at the end of `encode`: gray looks the same under every matrix, and the filter would depend on the source for a line the [manual](../MANUAL.md#output) explains.

Rejected for RGB:

- **ffmpeg's own choice**: BT.601's matrix, declared nowhere, or whatever the other input of a filter graph has.
- **A matrix guessed from the resolution**: every file made would declare the guess as a fact.
- **zscale**: not every ffmpeg has it, and the master would depend on the build.

The master's ffmpeg can also give the decoded frames to a reader while it writes ([Raw frames](#raw-frames)).

## Frames numbered by their index

The master and every encode start their filters with a `setpts` that numbers the frames: frame N is at N times the duration of a frame.

**Why.** An encoder rounds each timestamp to one tick per frame. Where the frames of a source lie half a frame off that grid, two of them round to the same tick: a third of them did, in the master and in the output, with nothing said. A stream on the grid gets the timestamps it had (`frameIndexTimestamps`).

**Where the count starts.** The master starts at the tick of its first frame. The encodes of the pipeline start at 0 (`frameIndexTimestampsFromZero`, asked by `FromZero`): the encode of a segment of one frame declares no start in Matroska, and would land late in the merge if it did not start at 0. For a program calling an encoder function without `FromZero`, the start of its input is kept.

**A new encode of decoded frames puts `encodeTimestamps` first in its filters**, and the pipeline sets its `FromZero`. The frames fed to the detection and to the measure of the light level are numbered too.

**The frame counter is the exception** (`CountFrames`): it measures how long the frames last, to tell a [variable frame rate](../cmd/sptenc/README.md#constant-frame-rate-only). Numbered, they would all last the same.

Limit: counting a file off the grid prints one `non monotonically increasing dts` line per shared tick, even without `--debug` ([figures](../BENCHMARKS.md#error-lines-of-counting-a-source-off-the-frame-grid)). The count is right. The encodes are on the grid and print none.

Rejected:

- **`-enc_time_base demux`**: keeps timestamps that are off the grid, and changes the time base of every encode.
- **`-r` on the input**: numbers the master from 0 too, and puts the rate in every command.
- **From 0 for every caller**: changes what the public functions write.

## The streams a command reads

Without a `-map`, ffmpeg chooses: the video it ranks first, which is not always the first one, and an audio stream wherever the output takes one. The null output takes one, so a command that only looks at the video can fail on an audio track it can not decode.

**Every command names what it reads**: `-map`, or `-an` where a filter graph feeds the output, as in the VMAF passes. A new command does too.

**The video is `0:V:0`, and its description is `VideoTrackSkippingCovers`.** To ffmpeg a cover is a video stream, and an MP4 file can list it before its video. The `V` specifier skips the covers, in ffmpeg, in a filter graph (`[0:V:0]`) and in ffprobe's `-select_streams`. Whatever reads or describes a source goes through these two: the master, the segments, the counts, the frames of the detection, the encodes, the VMAF graph, and the probes of `cmd/sptenc` and of the adapter. `VideoTrack`, which can be a cover, only serves to tell a file holding nothing else.

**Behind the concat demuxer, the video is mapped by its index** (`ConcatConfig.VideoStreamIndex`). The demuxer forgets which streams are covers, so `V` takes them. The index is the one of the first file, and the callers check that every file has its video there.

## Putting segments back together

`GenerateConcatList` writes the list of the files, `Concat` merges them by a stream copy. Two corrections make the timestamps right, and **neither is optional**:

1. **The list says how long each file lasts**: its number of frames, counted, over the frame rate. The duration a container declares is rounded, about 0.3 ms too long per file at 23.976 fps, and the errors add up: [46 ms](../BENCHMARKS.md#segment-durations-at-the-concat) on an episode of 163 segments.
2. **The timestamps are snapped to the frame grid** (`frameGridSnap`). The demuxer rounds the start of each file to the millisecond and adds it to timestamps already rounded, so some frames last 43 ms, and sptenc would refuse its own outputs as of a variable frame rate. The snap only corrects errors under half a frame, which is why it does not replace the first correction.

Two callers use them differently:

- **The merges of `encode`** (the encodes, and the segments of a pre-split directory for the final VMAF) count the grid from the first timestamp of the video. An encode holds its video alone and starts with it, so nothing else is to be known. The segments of a user may not start alike, and it does not matter: VMAF pairs the frames by their order. So their merge is snapped like the other one, and not placed by its gaps.
- **The [`concat` command](../cmd/sptenc/README.md#the-concat-command)**, given any files, says where the first frame belongs (`FirstFrame`), and gives as durations what separates the pictures of one file from those of the next. Such a duration can be negative. The demuxer refuses a list whose sum goes below 0, so `GenerateConcatList` refuses it first. With `FirstFrame`, the snap also writes the decoding times 64 frames earlier (`decodeLeadFrames`): estimated for some first packets, they can come after the time a picture is shown, and the muxer then moves that picture. They are moved by a whole number of ticks: a codec Matroska has no identifier for (MagicYUV, PNG, HuffYUV) has its decoding times stored in place of the presentation ones, and a lead rounded with the frame left some a millisecond off ([figures](../BENCHMARKS.md#files-of-a-concat-holding-packets-before-their-start)).

**The rate of the grid is the source's**, not the one the segments declare. Matroska can not store every rate: 59.94 fps reads back as `19001/317`, which would put the output 1 ms off its master on one frame in 60. A Matroska source at such a rate is read as that approximation from the start: its output matches its master, and both differ from the source's own timestamps in the same way.

**The output of the `concat` command is told that rate** (`-r`, in `concatArgs`): ffmpeg writes the average rate of the first file otherwise, off for a short MP4 file whose times were rounded to the millisecond, and `vmaf` refused such an output against its source. It is given with the filter's clock (`-time_base`): alone, `-r` is that clock, and moves frames. The merges of `encode` do without it: its encodes declare the rate they were made at ([figures](../BENCHMARKS.md#files-of-a-concat-holding-packets-before-their-start)).

**A failed merge removes what it wrote**, unless the file was there before, or the caller keeps its directory for inspection (`KeepFailedOutput`).

**Merged files must hold the same codec headers, or carry their own in every keyframe.** The output has those of the first file, and some codecs then decode the next ones wrong without an error. `CodecHeaders` tells which files go together; the callers ask it. A keyframe carries its own when it holds, for each parameter set of its container, one of the same kind and id, after the one it refers to and before the slices: a decoder keeps one set for each kind and id, so its content does not matter, where a set out of order or late is not there when the slices ask for it ([figures](../BENCHMARKS.md#files-of-a-concat-differing-in-their-codec-headers)). The demuxer writes the file's before an H.264 IDR picture that carries none, but not before each, the packets before it deciding: the keyframes of an H.264 file are judged once every packet went through the demuxer's own filter (`h264_mp4toannexb`), as the merge will give them. Rejected: telling from the packets what the filter writes, a copy of its state, which differs from a version of ffmpeg to another. Rejected too: asking for the container's own sets byte for byte, which refuses an output of `hevc_videotoolbox` whose scenes have several QPs. A merge of files with different headers is decoded in software by the VMAF pass (`ReferenceInSoftware`), NVDEC failing on some.

The rejected ways are in the comments of `GenerateConcatList` and `Concat`: keeping the timestamps of the source in the segments, a container with exact timestamps, a larger tolerance in the check of the frame rate. In `frameGridSnap`: a grid counted from 0, the rescaling of the filter itself, and the muxer's option setting its clock. Numbering the frames by their rank was rejected too: a stream copy hands the filter its packets in the order they are decoded, not shown.

### The sequence header of an AV1 track

**The header SVT-AV1 gives for the track is not its stream's**: some coding tools the pictures use are declared off in it (`enable_cdef`, `enable_restoration` and others). `concat` and the remux copy it. [Matroska's AV1 mapping](https://github.com/ietf-wg-cellar/matroska-specification/blob/master/codec/av1.md) wants the stream's. **So `AV1SVTAV1EncodeQP` puts the header of its first keyframe in the track** (`correctAV1TrackHeader`, `av1trackheader.go`), in place: the two are as long as each other, and nothing else of the file changes but the checksum of its tracks. `av1_nvenc` writes the same header in both.

No decoder run needed it: every keyframe holds the right header, the size, the depth, the level and the colours are the same in both, and libdav1d, libaom, `av1_cuvid` and ffmpeg's `av1` on NVDEC give the same pictures with either ([figures](../BENCHMARKS.md#the-sequence-header-in-the-track-of-an-av1-encode)). That is why a track that can not be corrected, for headers of two lengths or a file it does not read, is left as it is and said (`RuntimeError`): the encode is good. Only a write that fails is an error, the file being in an unknown state.

**Where the defect is.** In SVT-AV1: `svt_av1_enc_stream_header` (`Source/Lib/Globals/enc_handle.c`) writes the header from the settings of the sequence as they are when it is called, and `svt_aom_sig_deriv_pre_analysis_scs` (`Source/Lib/Codec/enc_mode_config.c`) sets these tools only later, called with the first picture (`resource_coordination_process.c`). ffmpeg calls the first right after `svt_av1_enc_init`, before any picture (`eb_enc_init`, `libavcodec/libsvtav1.c`), for a file format that wants the header at its start, as Matroska does. Read in SVT-AV1 v4.2.0 and ffmpeg 9.0.2. Seen with ffmpeg 9.0.2 (SVT-AV1 `v4.2.0-151`), 9.1 on Windows (`v4.3.0-139`) and N-130592-g2f9b44c128 (`v4.3.0-152`).

**Is it still there?** Compare one of the tools in the two headers of an encode made without sptenc:

```bash
ffmpeg -v error -f lavfi -i "testsrc2=size=640x360:rate=24:duration=1,format=yuv420p10le" -c:v libsvtav1 -preset 3 -qp 35 -f matroska - 2>/dev/null \
  | ffmpeg -i - -c copy -bsf:v trace_headers -f null - 2>&1 | grep "enable_cdef "
```

On Windows, in `cmd` (PowerShell may change the bytes a pipe carries), on one line, `NUL` in place of `/dev/null` and `findstr /c:"enable_cdef "` in place of the `grep`.

- **Still there**: two lines, the track's ending with `0 = 0`, then the stream's with `1 = 1`.
- **Gone**: `1 = 1` on both, the answer `-c:v av1_nvenc` gives today in place of `-c:v libsvtav1 -preset 3 -qp 35`. No line at all says nothing: an encoder is missing, or the filter words its lines otherwise.

`TestSVTAV1TrackHeader` asks the same: "the encoder alone" is skipped with a line saying so where the two are the same.

**What to remove once it is gone**, for the oldest SVT-AV1 sptenc is to run with: `av1trackheader.go`, its test, and the last lines of `AV1SVTAV1EncodeQP`, which call it. This section goes too, but for its last point, which another version of SVT-AV1 does not change by itself.

What was tried or weighed:

- **`extract_extradata` alone does not correct it**: the Matroska muxer (`mkv_check_new_extra_data`, `libavformat/matroskaenc.c`) takes a new AV1 header only where the encoder gave none, and `-flags -global_header` does not stop ffmpeg from asking for it.
- **Through the `tee` muxer it does**, `-f tee "[f=matroska:bsfs/v=extract_extradata]output"`, which asks the encoder for none. Rejected: the path of the output then has to be escaped, and the progress loses its size.
- **What is left: the header in the track is not every segment's.** The merge keeps the first file's, and from preset 0 to 5, SVT-AV1 takes superblocks of 128 instead of 64 above a QP of 57, a field of the header (`super_block_size`, `enc_handle.c`), but under 165,120 pixels, where it stays at 64: seen from 640x360, not at 480x270. So an output whose segments are on both sides holds two headers, where the mapping wants those of all the blocks identical, whatever the track says. The decoders above take the change at the keyframe.

### How to check a change

Any change to how segments are cut or merged is checked by comparing the sorted timestamps of the video packets of the output with the master's, frame by frame.

- **In seconds** (`pts_time`), never as raw integers: the clock of a Matroska file depends on the build of ffmpeg, and on whether the file holds audio.
- **Against the master, expect 0 ms on every frame.**
- **With uneven segment lengths, and real encodes.** At 23.976 fps, 144 frames last exactly 6006 ms, which hides the rounding. Segments that are cut and not encoded keep the timestamps of the master, which hides it too.
- **With segments holding audio**: AAC, whose first packet comes before 0, and a video that starts after its audio.
- **Against the source itself**, the clocks differ. Expect 1 ms on one frame in 24 at 23.976 fps when mkvmerge made it from a raw stream, and on one in 60 at 59.94 fps when it was made any other way ([figures](../BENCHMARKS.md#a-master-against-its-source)). Expect up to half a millisecond against a finer clock, or 1 ms when the output's own clock is the millisecond.

## The remux

`RemuxSwapVideo` makes the final file: **the pictures of the new video, and everything else from the original**. It is the last step, after a search that can take days. So it leaves out what Matroska can not hold and says it, rather than fail; and a remux that does fail removes what it wrote.

Refusing before the search a source holding such streams was rejected for each kind: the user would have to strip a track from a source whose every other stream the output can hold.

### When the video starts

ffmpeg brings each file to 0 by its earliest stream. A source whose video starts after its audio keeps that gap; the merged encodes, video alone, lose it. **So the new video is delayed by the gap of the original's video, less its own gap in its file** (`RemuxVideoOffset`). Only the remux reads that gap: the master, the segments and the merge start where they start.

- **The gap is counted from the first packet, or from the first decoded frame when that packet is not a keyframe**, as in a source cut between two keyframes. Do not read the first frame of every video: in an AVI file its time is a guess of ffmpeg's. Do not decide on missing timestamps either: sound files have some.
- **The delay is added in microseconds** and rounded once, by the muxer of the output. `-itsoffset` rounds it first, to the clock of the input.
- **ffmpeg must count both files from the start their probes give.** In MPEG-TS and MPEG-PS it counts from the earliest stream *mapped*, and the remux leaves some out. `remuxStartArgs` therefore maps the stream each file starts with to a second output that writes nothing. **A stream newly left out of the output is left out there too.** Why not `-copyts` is in its comment.

The runs: [a source cut between two keyframes](../BENCHMARKS.md#a-source-cut-between-two-keyframes-at-the-remux), [the start of a file](../BENCHMARKS.md#the-start-of-a-file-at-the-remux), [a video starting late](../BENCHMARKS.md#a-video-starting-late-in-its-file).

### How long its frames last

`encode` clears the durations of its merged encodes (`NewVideoDurationsFromRate`), and the muxer gives each frame the duration of the frame rate. Kept, they are rounded to the millisecond, and a recent ffmpeg writes them on every frame of the output (`remuxVideoDelayArgs`, [figures](../BENCHMARKS.md#block-durations-of-the-remuxed-video)).

- **Only `encode` does it.** The `remux` command takes any file, and a declared rate does not prove that a Matroska video is constant.
- **Never give `setts` a duration without its `pts` and `dts` expressions**: it then sets both to the decode timestamp.

### The colours it declares

The range, the matrix, the transfer and the primaries are **the new video's**, since the output holds its pictures. The original's are declared only where the new video declares none (`unknown` and `reserved` count as none), and that is said (`OriginalColor`). Each has its reasons: `RemuxColorRange`, `RemuxColorSpace`, `RemuxColorTransfer`, `RemuxColorPrimaries`.

Limits:

- An encoder that declared other values than its input's in its track would have them written. The end of `encode` warns of it for the transfer and the primaries of a file, and for the matrix too when the source is PQ, a file or a directory. It does not for the others: in a pre-split directory of SDR video, nothing tells them from segments that declare those values. A bitstream that says otherwise than the track is always told.
- `libx265`, `hevc_nvenc`, `libsvtav1` and `av1_nvenc` keep the values of their input, and `hevc_videotoolbox` is [given them](#the-colours-videotoolbox-drops). `hevc_d3d12va` keeps them in its bitstream, its track being read for BT.709 alone. `hevc_vaapi` keeps them in both.
- Segments that declare no colours are SDR to sptenc, even if their original is PQ. Their output then declares PQ, taken from the original, and the run says so.

### The streams it takes

| Stream | What becomes of it |
|---|---|
| Video of the new file | Every one that is not a cover (`1:V`, not the first alone) |
| Video and covers of the original | Left out (`-0:v`). Mapped, a cover becomes a video track and [moves the output](../BENCHMARKS.md#covers-and-the-streams-ffmpeg-maps) by a frame; the caller [attaches them again](../cmd/sptenc/README.md#the-covers-of-the-original) (`FileCovers`, `ExtractCover`) |
| Audio | Copied; or converted without loss, read apart, or left out (below) |
| Subtitles | Copied, or converted to SubRip where that keeps the text, or left out (`RemuxSubtitle`) |
| Attachments | Copied |
| Data, and streams of no type ffmpeg knows | Left out, and said: Matroska takes none |

**Audio** (`planRemuxAudio`). The Matroska muxer itself is asked, with a copy of no packet: a new audio codec needs nothing here. A stream it refuses is converted without loss, or left out if ffmpeg can not decode it; one that holds no packet is left out too. A stream that starts too late for ffmpeg to see when it opens the file is read from an input of its own, opened at its first packet. The runs: [codecs](../BENCHMARKS.md#audio-matroska-can-not-hold), [late streams](../BENCHMARKS.md#audio-starting-late-in-its-file).

- Do not have the remux probe its own input for longer: ffmpeg keeps in memory all it reads to do so.
- Do not place a late stream by an offset on its input (`-itsoffset`): past 10 s, ffmpeg takes it for a jump of the clock and closes it. A bitstream filter puts its first packet at the time it has in the file (`placedBSF`).

**Subtitles.** The codecs that are copied are listed, not those that are refused: one missing from the list is converted or left out, with a line, where a missing refusal would fail the remux. SubRip and not ASS, whose times are in centiseconds. Leaving all such streams out was rejected: the text of an MP4 file and closed captions convert whole.

Limits:

- What a track declares beside its samples, such as a dynamic range or a downmix, was not compared after a conversion.
- ffmpeg closes a jump of more than 10 s in an MPEG-TS or MPEG-PS file. That puts joined recordings one after the other, and it also closes a real silence. Whether to raise that threshold is not decided.
- The list of subtitle codecs is that of ffmpeg 9.0.2. A stream that ffmpeg fails to decode while converting it was not run. Closed captions inside the video are not a stream, and are not handled.
- A new video in MPEG-PS can hold pictures without a timestamp, and the `remux` command then fails at once. `-fflags +genpts` was rejected: right for MPEG-2, it put two pictures of an MPEG-1 video on one timestamp, with no error.
- A new video in MPEG-TS or MPEG-PS that starts 8 s or more after its own audio fails at once too.

### What it keeps in memory

ffmpeg reads its inputs in step with the stream that is the furthest behind, and the muxer waits for a packet of every stream. Three forced subtitles in the first minute of a film were enough to keep the rest of the output in memory.

**So each stream that would hold the others back is read from an input of its own**, which ends with its last packet (`readApart`): each subtitle track, from a small file written first; the attachments; and the audio that stays without a packet for a while. What the muxer waits for is then bounded, to ffmpeg's own 10 s ([figures](../BENCHMARKS.md#memory-of-the-remux)).

- **A stream added to the remux that can stay without a packet takes an input of its own.**
- **`-max_interleave_delta 0` must not come back** where the streams are read apart: it is no limit at all.
- **The last line of a subtitle track is followed by a packet that the output drops.** Without it, ffmpeg can hold that line until long after its time, where the muxer is slower than the inputs, and a player reading the file in order misses it ([runs](../BENCHMARKS.md#memory-of-the-remux)).

Rejected: one intermediate file for every track, which would hold gigabytes of lossless audio and still have its tracks wait for each other; and mkvmerge, which the `remux` command does not need today, and for which the conversions and the places above would have to be made again.

Limits:

- The original is read once more, and once again for each audio track read apart: up to its end when the track ends early, whole when it holds no packet or a hole.
- The bound is in time, so the memory follows the bit rate: 10 s are 12 MB at 10 Mb/s, 50 MB at 40.
- On a few shapes of files the packets are not in the order they had, their times right on all.
- With a VP8 or VP9 new video, the muxer waits without a limit until the first picture comes (read in its source, not run). The `remux` command alone can be given one.

## VMAF

`vmaf.go` holds the passes, their report and their probes. How a run uses them is decided in `setupVMAF` (`cmd/sptenc/helpers.go`); the CAMBI gate is in `core/cambi.go`, and the tags in `metadata/tags.go`.

**VMAF runs on the CPU, with the v1 models.** Its inputs are decoded by the hardware decoder of the run where it takes their codec. The v1 models see what v0 is blind to: posterized gradients, changes of chroma, banding. `--vmaf-model` reaches any model libvmaf knows, v0 included. Do not bring back a choice of v0, a NEG option or a CUDA path: NEG is built into v1, and `libvmaf_cuda` has the features of v0 alone and fails on CAMBI.

### Fidelity, and the banding added

A v1 model puts two things in one score: what the encode lost against its source, and how much banding the picture shows (CAMBI), *the source's own included*. A banded source scores under 100 against itself, and [its score can even rise with the QP](../BENCHMARKS.md#sources-against-themselves). A floor on that number is no longer a floor on what the encoder did. So the two are gated apart:

- **Fidelity** is the score of the same model with its CAMBI held at 0. A source scores 100 against itself, and the VMAF thresholds apply to it with the values used for v0: 93 by default, 95 for archival.
- **The banding added** is measured by a second CAMBI that compares the encode with its source (`bandingFeature`). It is needed: on smooth gradients, fidelity passes 93 where the encoder adds [2 to 3.3 of banding](../BENCHMARKS.md#the-cambi-gate-on-smooth-gradients).

`--vmaf-original` gates on the whole score, for comparisons with published figures. Its name is chosen so as not to look like a better setting.

Rejected ([figures](../BENCHMARKS.md#gates-on-the-two-contents)):

- **The whole score, with thresholds two points lower**: banded segments still pay for their source, and clean ones are gated too low.
- **Giving the source's penalty back**, as an offset or a ratio. The encode has already smoothed part of that banding away, so this gives 4 to 6 points too many, goes over 100 at low QPs, and still rises with the QP. Doing it frame by frame changes the worst frame, not the pooled score.
- **A threshold chosen to match the sizes of the v0 models**: no value does it on two contents. sptenc promises a quality, not a size.

**Whether a model feeds on CAMBI is asked once, by a probe** (`VMAFCAMBIProbe`). The passes, the lines printed, the tags and the cache follow its answer, not ffmpeg's success: libvmaf says nothing when it is given an option the model does not use.

### A pass and its report

A pass is built from what it is asked to measure (`VMAFMeasures`), and its report is read on the exact keys that pass produces. **A key asked for and missing is an error.** A search by prefix would take one CAMBI for another. `VMAFReport.Summary` is what `encode` and `vmaf` print.

A pass also fails, rather than score something else, when its report does not hold the number of frames the caller counted, and when the size, the pixel format, the range or the matrix changes in the middle of an input (`VMAFCompute`).

### Pictures are compared, not what they declare

ffmpeg converts one input of libvmaf to the matrix the other declares. Two files of the same pictures under two labels then score 77. **Both inputs are given the same matrix right before libvmaf** (`vmafSameMatrix`), so what is scored is what was decoded.

- **`encode` never converts colours.** Nothing in sptenc converts a YUV picture to another matrix, so an encode declaring another one is the same pictures under another label. A colour-managed comparison would score a conversion that never took place. The [`vmaf` command](../cmd/sptenc/README.md#the-vmaf-command), given files from anywhere, does convert.
- **An RGB input must be given its matrix** (`ReferenceRGBToYUV`, `DistortedRGBToYUV`): after the relabel, ffmpeg would convert it with BT.601's.
- **The range is left to ffmpeg**, which brings a full range source to the limited range of its encodes, with the same scores. Not for a gray input in limited range, the reference or the distorted video: ffmpeg would stretch it, so it goes through [the filter of its master](#sources-that-are-converted).
- **What a hardware decoder gives is first put back in the pixel format of a software decode**, its range held (`softwarePixelFormat`), but for limited range gray, which its own filter takes as the YUV a GPU gives: brought back to gray, it would be stretched. Otherwise ffmpeg converts the encode to the format of the source, 8 bits for instance, and the final score is not the one of the search ([figures](../BENCHMARKS.md#hardware-decoded-inputs-of-a-vmaf-pass)).

### Sizes that are refused

Each model has sizes it can not take ([measured](../BENCHMARKS.md#minimum-picture-sizes)). So a run tries two pictures of the size of its source through each kind of pass it will make (`VMAFProbe`), before any long step. For what libvmaf refuses by itself, that is enough, and it follows libvmaf.

Two cases need a rule of our own, because there libvmaf reads outside the pictures and what follows depends on the build:

- **CAMBI's window larger than the picture**, at its smallest scale (`cambiWindow`): refused before ffmpeg starts. In height, libvmaf leaves its buffers. In width it stays inside them, but counts columns that do not exist, and sptenc would gate on that number.
- **SpEED**, the chroma feature: libvmaf prints a line and goes on. The line is looked for. This needs no table of sizes, and works for a model sptenc does not know. Without the line, the outcome of the probe decides.

The window is checked in every pass, not in the probe alone: `vmaf` probes the size of its reference, not the other file's.

**No option turns a refusal off**: that would bring the silent failure back. A version check was rejected too, as `ffmpeg -version` does not give the version of libvmaf.

Limits:

- The rule of the window is that of libvmaf 3.2.1, and nothing reads the version. Once libvmaf is fixed, the rule still refuses until it is removed; if the arithmetic changes, it is wrong.
- A model sptenc does not know is held to the options of the v1.0.16 models (unverified).
- libvmaf's integer ADM also reads outside small pictures (its issue 1736), and neither rule sees it.
- CAMBI rates fine steps in smooth areas, not a coarse posterization.

### HDR

A PQ source is scored with Netflix's HDR models, chosen from its height as the SDR ones are. The rules are the same: fidelity gated with the CAMBI of the model held at 0, the banding apart. Which sources are taken is in [cmd/sptenc](../cmd/sptenc/README.md#hdr-sources), the runs in [BENCHMARKS.md](../BENCHMARKS.md#pq-sources-and-the-hdr-models).

- **Both inputs are declared the primaries, the transfer and the matrix of the source**, each keeping its own range (`VMAFRelabel`). An HDR model converts the pictures from all three, so giving the matrix alone, as for SDR, is not enough.
- **The banding is read with the PQ transfer, in a pass of its own.** Beside an HDR model, CAMBI would measure the pictures the model converted. The caller still makes one call, and the two reports are merged. Each pass shows its own progress: one bar for both would need `core` to know of passes.
- **A source can score a little under 100 against itself** with an HDR model ([figures](../BENCHMARKS.md#a-source-against-itself)), so a threshold on the worst frame can be out of reach.
- **Pictures too long for the display of the model are refused** with libvmaf's own reason (`vmafDisplayLimit`).
- **A model sptenc does not know is classified by libvmaf**, which refuses pictures without colours for an HDR model. Its name is not trusted: only libvmaf knows what a model takes.
- **An ffmpeg that can not run these models is refused at once**, and `VMAFHDRModelError` says which piece is missing.

## Chroma locations

A 4:2:0 picture has one chroma sample for four pixels, and a stream declares where it sits. The master and the encodes hold the very samples of a 4:2:0 source, so **their streams must declare the source's location**. Left alone, some encoders do and some do not: `hevc_nvenc` declares none, which decoders read as the left ([what each writes](../BENCHMARKS.md#what-the-encoders-write)).

- **Every encode passes through `hevc_metadata` or `av1_metadata`** with the location of its input (`EncodeChromaLocation`): one mechanism for every encoder, and only the headers change. The encoders' own option, `-chroma_sample_location`, was rejected: NVENC ignores it.
- **For 4:2:0 inputs alone.** Another subsampling is converted by the encode, at a place that depends on the build, so the encode declares what its own frames do.
- **The master declares it too** (`masterChromaLocation`): ffmpeg 9.0.2 loses it when it goes from 8 to 10 bits.
- **AV1 can declare the left and the top left alone.** Another location is written as unknown, never as a wrong one.
- **The end of `encode` checks it** (`verifyChromaLocation`, `cmd/sptenc`), in the track and in the bitstream of the output.

**A VMAF pass compares samples, not the places they are declared at.** A recent ffmpeg moves the chroma of one input to the location of the other, and the same pictures then score lower. Both inputs are therefore given an unspecified location, *at the end of the graph alone* (`vmafSameChromaLocation`): before that, a 4:2:2 reference is converted to 4:2:0 from the location it declares, as its encodes were.

An input that sptenc subsamples itself, RGB or 4:4:4, is sited on the left in `encode`, as its master is. The `vmaf` command sites it where the other file declares its own (`SubsampleChromaLocation`).

Limits:

- `hevc_vaapi` declares the location with ffmpeg's master build of 2026-12, and none with 9.0.2 ([measured](../BENCHMARKS.md#the-colours-and-the-chroma-location-hevc_vaapi-writes)): it is given the filter. `av1_vaapi` was not run, nor was `hevc_d3d12va` read without the filter: they are given it.
- Encodes of 4:2:2 segments get no filter. `hevc_nvenc` then declares the location of the segments in the track and none in the bitstream, and `av1_nvenc` declares it unknown.
- A location that changes in the middle of a stream is not looked for.

## Reading HDR side data and packets

What a file declares of HDR can be in its container, in its bitstream, or in both. Each reader answers one question:

| Function | Reads | For |
|---|---|---|
| `GetStreamsInfos`, `ReadHDRSideData` | The container | The Dolby Vision record, the static metadata of the track |
| `FirstFrameSideData` | The first keyframe, decoded: the bitstream, else the container | What a source holds; `FrameThenStream` puts it before the container's |
| `BitstreamSideData` | The first keyframe, from a raw stream | What the bitstream alone declares, its colours and its chroma location |
| `KeyframesHDRSideData` | Every keyframe, nothing decoded | The static metadata of an output, segment by segment |
| `ReadPacketMetadata`, `PacketRPUs` | Every packet | The Dolby Vision RPUs and the HDR10+ messages |
| `FirstPacketMetadata` | The packet of the first keyframe | HDR10+ that ffmpeg's decoder does not show |
| `VideoNALUnits` | Every NAL unit of every packet | Comparing two streams byte for byte |

**An output is checked on every keyframe, in its bitstream.** Each segment is encoded alone, and an encoder can lose the metadata in some of them. `KeyframesHDRSideData` copies the messages of the keyframes into a raw stream, parsed in Go, and pairs them with the times ffprobe lists. Reading decoded frames was rejected: where the bitstream holds nothing, they show the values of the container, or those of the previous keyframe ([figures](../BENCHMARKS.md#reading-every-keyframe)).

**The packets are read once for everything.** A film can be tens of gigabytes on a network share, so `ReadPacketMetadata` reads the RPUs and the HDR10+ messages in one pass, and hands the stream to other readers as it comes (`Tee`), hdr10plus_tool among them. The RPUs are read here and not by dovi_tool, whose extraction [puts some on the wrong frames](../BENCHMARKS.md#dolby-vision-rpus-and-the-frames-they-belong-to) (`PacketRPUs`).

**Which packets show a frame is told by timestamps**: `CountFrames` can return those of the frames decoded (`CountFramesConfig.Timestamps`), and `FrameTimestamp` brings a packet's to the same clock. What is done with them is in [Carrying dynamic metadata](../cmd/sptenc/README.md#carrying-dynamic-metadata).

**The packets before the first keyframe are read too** (`-copyinkf`): ffprobe lists them, and the two lists are paired by their order. hdr10plus_tool needs parameter sets before them, and gets those of the first keyframe first (`HEVCParameterSets`). Rejected ([figures](../BENCHMARKS.md#packets-before-the-first-keyframe)):

- **`dump_extra=freq=all`**, to put parameter sets before every packet: what is read is no longer the source's packets, and the delimiters that number them are doubled.
- **Leaving those packets out of the stream of hdr10plus_tool alone**: one stream would be numbered in two ways, to be paired again (not run).

## Raw frames

Two readers take decoded frames through a pipe, one whole frame per write.

**The scene detection** (`FeedFrames`): 48x27 pixels in RGB24, converted and scaled by ffmpeg's default settings, gray in limited range first put [in YUV](#sources-that-are-converted). That conversion is not exact, and it is the one the network was validated on, so it stays ([measured](../BENCHMARKS.md#transnetv2s-input-frames)). Scaling on the other side of the pipe was rejected: a 1080p frame is 6,220,800 bytes there, a scaled one 3,888, and the pipe would set the pace.

The detection is the first pass over a source, so it also refuses the changes in the middle of a stream that the final VMAF would refuse, hours later (`pictureChange`).

**The measure of the light level**: frames at their own size and bit depth, from a decode of their own for the segments of a pre-split directory (`FeedRawFrames`), or as a second output of the ffmpeg writing the master (`FFV1VideoMasterConfig.RawFrames`), which decodes them anyway.

- **The samples must be the ones decoded.** `RawFormatOf` gives the planar format that only repacks them. The formats whose repacking changes samples are listed and refused (`rawFormatsInexact`); every other one was measured (`TestRawFormatsDirect`).
- **The pipe is made larger on Linux and on Windows**, by a function of each platform (`rawFramesPipe`): a 4K frame is about 25 MB, and the default pipe holds the decoder back. macOS keeps the system's: faster there than both decoders on the noisy HEVC clip measured, slower than the decode of a still picture. The other platforms were not measured ([figures](../BENCHMARKS.md#measured-content-light-levels)).
- **`ffmpeg` does not import `lightlevel`.** `cmd/sptenc` gives the measure its frames, and hands the result back to the encoders through their `ContentLight` field, which is ffmpeg's `-content_light` option (`ContentLightOption`, `ContentLightProbe`). How the value is chosen is in [The content light level](../cmd/sptenc/README.md#the-content-light-level).
