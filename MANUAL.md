# Split Encoder - Manual

Start with the [README](README.md). This is the "tell me everything" page. The measurements behind its figures on quality, banding, search time, file size and disk space are in [BENCHMARKS](BENCHMARKS.md).

1. [Input Requirements](#input-requirements)
2. [Disk space](#disk-space)
3. [Processes sptenc starts](#processes-sptenc-starts)
4. [VMAF](#vmaf)
5. [Encoders](#encoders)
6. [Scene Detection](#scene-detection)
7. [Adaptive QP Search](#adaptive-qp-search)
8. [Output](#output)
9. [Base ffmpeg encode options](#base-ffmpeg-encode-options)
10. [Installation details](#installation-details)
11. [Compared to other approaches](#compared-to-other-approaches)

## Input Requirements

**A source whose picture size, pixel format, range or matrix changes mid-stream is not supported.** Scene detection rejects it, before anything is encoded: the master converts the frames after the change, and the final VMAF would refuse the source once every segment is encoded. A colour description appearing after the first frames, as on DVDs, is accepted, and so is a switch between BT.601's two labels (`smpte170m` and `bt470bg`, the same coefficients).

### Constant Frame Rate (CFR)
**Variable frame rate (VFR) content is not supported.** sptenc works on a constant frame grid: segments are cut, counted and put back together by frame index, and the merged video is timestamped at the frame rate of the source. A VFR source would come out retimed: a file mixing 24 and 30 fps parts came out with its 30 fps parts slowed down to 24 fps, its video no longer lasting what its audio does. VMAF does not see it (it pairs the frames of both videos by their index), so sptenc rejects VFR sources before encoding anything: at startup when the frame rates the file declares disagree, then from the measured duration of every frame once they are counted, before the master is written (a VFR Matroska file declares the same rates as a constant one). With a pre-split directory, only the startup check on the declared rates is made, and on the first segment alone: the other segments are compared with its frame rate, which says they are all at one rate, not that each of them is constant.

### Progressive content
**Interlaced content is not supported.** Nothing in the pipeline handles fields: an interlaced source would be encoded as progressive frames with the combing baked in, in a file whose container still declares it interlaced while its frames say progressive. VMAF would validate it all the same (combed pictures compared with the same combed pictures). sptenc rejects inputs declared as interlaced at startup: deinterlace them first, the method being a choice on the content that is yours to make. This relies on what the stream declares: progressive pictures stored in an interlaced stream (PsF) are rejected too.

### RGB sources
**An RGB source is converted to YUV once, with a matrix sptenc states.** Every encoder takes YUV, and so does VMAF: an RGB source, such as the lossless master of an upscaler, is converted when its master is written, with the matrix its primaries call for: BT.709's for BT.709 primaries, BT.2020's non-constant luminance one for BT.2020 primaries. A source declaring other primaries, or none, is refused unless `--rgb-matrix` sets the matrix (`bt709`, `bt2020nc`, or `bt470bg` for BT.601's), on `master`, `split`, `encode` and `vmaf`: a guessed matrix would be declared as a fact by the master and every encode of it. The conversion is to limited range, with the chroma sited on the left, where HEVC decoders expect it when a stream does not say. The master declares the matrix, and so do its encodes and the output. The final VMAF reads the source through the very same conversion: it sees the pictures of the master. Scene detection reads RGB pictures, an RGB source as it is. So does `vmaf` given an RGB file, with the matrix the other file declares, else the same one (or the one `--rgb-matrix` sets): it scores an encode against its RGB source as `encode` did. The RGB segments of a pre-split directory get the same conversion, segment by segment, before the search: split a source, upscale its segments, encode the upscaled ones. `split --master` cuts an RGB master as it is, `encode` converting its segments that way. Left to ffmpeg, the conversion would happen at each step needing YUV, each time with its own matrix and siting: the master of an RGB clip declaring BT.709 primaries came out converted with BT.601's matrix, declaring none, its colors shifted when read with BT.709's.

The conversion is ffmpeg's own, which every build has. Its 16-bit white is slightly below the 16-bit maximum: a 16-bit RGB source whose white is that maximum, as zscale writes it, comes out slightly brighter at the very top of the range than zscale would convert it. If the tool making your source can also write it in YUV, limited range 10-bit 4:2:0, give sptenc that file: it is taken as it is, without any conversion.

### HDR sources
**A PQ source is encoded, scored with Netflix's HDR VMAF models; an HLG source is refused.** A source whose video declares the PQ transfer (`smpte2084`, the transfer of HDR10), a single file or the segments of a pre-split directory, is scored with the HDR models of libvmaf, selected from its height as the SDR ones are (see [Models](#models)):

| Model | Viewing condition | Scale | sptenc |
|---|---|---|---|
| `hdr_vmaf_v1.1.8_3d0h` | 1080p display, from 3 times its height | 0–100 | Selected below 2160 lines |
| `hdr_vmaf_v1.1.8_1d5h_2160` | 2160p display, from 1.5 times its height | 0–100 | Selected from 2160 lines |
| `hdr_vmaf_v1.1.8_5d0h`, `hdr_vmaf_v1.1.8_3d0h_2160` and the `_hfr` variants | As their SDR counterparts | `_3d0h_2160`: 0–110 | Never selected, used with `--vmaf-model`, for the reasons of their SDR counterparts |

An SDR model given HDR pictures converts nothing and warns of nothing: it "scores the HDR pictures as if they were SDR and the result is not meaningful" ([VMAF v1 models](https://github.com/Netflix/vmaf/blob/master/resource/doc/models_v1.md)), and every gate of an encode would act on those scores (see [BENCHMARKS](BENCHMARKS.md#an-hdr-source-through-the-sdr-models)). An HDR model has libvmaf convert each picture from the range, primaries, transfer and matrix it declares. A source declaring an HDR transfer is refused, before anything is written, when:
- **It declares HLG** (`arib-std-b67`): libvmaf refuses HLG pictures for the HDR models, so sptenc has no model to gate them.
- **It declares PQ without its primaries, or without its matrix** where its pictures are YUV (HDR10 declares the `bt2020` primaries and the `bt2020nc` matrix): the model converts the pictures from what they declare, and refuses pictures declaring none.
- **Its HDR metadata can not be read**, in its stream or on its first frame: a mastering display or a light level that can not be told kept or not, a Dolby Vision configuration record that leaves its base layer unknown.
- **It carries Dolby Vision whose base layer is no HDR10 picture**: compatibility 0, profile 5's IPT-PQ-c2.
- **It declares a mastering display or a content light level (0/0 counting as none) and the encoder is not `libx265`, `hevc_nvenc` or `libsvtav1`**, the three measured to keep both in the bitstream of every keyframe of the output (see [BENCHMARKS](BENCHMARKS.md#static-metadata-through-the-encoders)). Each segment is encoded alone, and an encoder losing them in some segments leaves a file whose static metadata change from a keyframe to the next. `av1_nvenc` writes them in the container alone, no metadata OBU in its AV1 stream, which a player reading the stream does not see. `hevc_nvenc` keeps them because sptenc encodes a PQ source without its lookahead, at a cost in size (see [Base ffmpeg encode options](#base-ffmpeg-encode-options)): with one, it wrote them as zeros on the keyframes its driver encoded once the end of a segment was signalled, the first of a segment of 28 frames or fewer (see [BENCHMARKS](BENCHMARKS.md#hdr-static-metadata-with-a-lookahead)). `hevc_vaapi`, `hevc_d3d12va`, `hevc_videotoolbox` and `av1_vaapi` were not measured. A PQ source declaring neither is taken with every encoder: nothing is there to lose.
- **`--vmaf-model` forces an SDR model on it**.

An HDR model forced on an SDR source is refused too. A model sptenc does not know is classified by libvmaf, before any long step: a model refusing pictures declaring no colours and scoring HDR10 ones is an HDR model.

**Requirements.** The HDR models are in libvmaf's master branch since 2026-10-26 ([pull request 1709](https://github.com/Netflix/vmaf/pull/1709)), in none of its releases (v3.2.1 the latest), and ffmpeg's libvmaf filter hands the colours of the frames to libvmaf from ffmpeg's master at commit 58584087 (2026-10-27) on, in none of its releases (9.1 the latest: compare [release/9.1](https://github.com/FFmpeg/FFmpeg/blob/release/9.1/libavfilter/vf_libvmaf.c) with [master](https://github.com/FFmpeg/FFmpeg/blob/master/libavfilter/vf_libvmaf.c), whose `color_map` passes them). A PQ source needs an ffmpeg built from its master from that commit on, with a libvmaf carrying the HDR models, built with zimg. With another ffmpeg it is refused before anything is written, the error saying which of these is missing; SDR sources work with any ffmpeg whose libvmaf is 3.2.0 or newer. `sptenc check` lists the two HDR models after the SDR ones, probed on pictures declaring HDR10's colours, and says under its table what a model that is not available needs; they leave the status of the check to the others.

**Fidelity and banding.** The HDR models feed on CAMBI as the v1 ones do, and sptenc gates on their score with that term set to zero, fidelity, as for SDR (see [Fidelity and banding](#fidelity-and-banding)), `--vmaf-original` gating the model's own score. The thresholds are the same numbers as for SDR, read on another model: no calibration ties a score of an HDR model to the same score of an SDR one, and the defaults come from SDR content. What they cost in size was measured on two excerpts of 30 s only, too few for a figure of HDR content (see [BENCHMARKS](BENCHMARKS.md#excerpts-of-real-content)). Their fidelity is not always 100 against the source: `hdr_vmaf_v1.1.8_3d0h` scored a banded gradient 99.46 against itself, `hdr_vmaf_v1.1.8_1d5h_2160` 100 (see [BENCHMARKS](BENCHMARKS.md#a-source-against-itself)), so a `--vmaf-min` above what a segment scores against itself can not be met and that segment ends as best effort. The CAMBI thresholds are the SDR ones too, not calibrated for PQ. The banding the encoder adds is measured with PQ's transfer (`cambi_eotf=pq`): CAMBI's default, the transfer of SDR pictures, rated the banding of a PQ source 2.19 where PQ's rates it 0.07, and walked a segment down to QP 1, where CAMBI read with PQ's transfer rates the banding the encoder added under the default gate from QP 8 down (see [BENCHMARKS](BENCHMARKS.md#an-hdr-source-through-the-sdr-models)). libvmaf does not take that measure beside an HDR model in one pass, so a run with an HDR model measures the score and the banding in two passes over the same encode, where an SDR run measures both in one; the banding pass took less time per frame than the pass of the model in the runs timed, indicative timings of a machine busy with other work (see [BENCHMARKS](BENCHMARKS.md#the-banding-pass-on-real-content)). In `encode`, both inputs of every pass are read under the source's primaries, transfer and matrix, each keeping its own range: the encodes hold the source's pictures, and an encode declaring other colours, or none, would be scored as a conversion sptenc never made (blurred pictures of a PQ clip scored 44.46 against it declaring BT.709's primaries, 70.13 declaring the clip's; see [BENCHMARKS](BENCHMARKS.md#the-colours-the-pictures-declare)). An RGB PQ source is read as its master: the matrix it is converted with, the limited range.

**What is dropped, and said.** The output is HDR10: the base layer and the static metadata. Dolby Vision (its RPU and its configuration record) and HDR10+ are not carried, nor the enhancement layer of a dual-layer Dolby Vision stream (profile 7), which in the remux measured sits in the same HEVC stream, ffmpeg's decoder giving the base layer alone: the run says so on one line (`WARNING: <source> carries Dolby Vision (profile 7, compatibility 6) dynamic metadata and a Dolby Vision enhancement layer, which sptenc does not carry: the output is HDR10, its base layer and static metadata`, the enhancement layer named when the configuration record declares one), and the output's `sptenc_hdr_dynamic_metadata_dropped` tag names them (see [Metadata tags](#metadata-tags)). Of a pre-split directory of PQ segments, the original file is read for them too, its warning naming it. `master`, and `split` cutting a source, say the same of a PQ source, their master not carrying them either (measured: see [BENCHMARKS](BENCHMARKS.md#what-a-master-carries)); `split --list-scenes` and `split --master` say nothing. A Dolby Vision stream whose base layer is SDR or HLG (compatibility 2 or 4) follows the transfer it declares, with no word of its Dolby Vision: encoded as SDR, refused as HLG by `encode`, and taken by `master` and `split` without a warning.

**The end check.** Once the output is written, its static metadata are compared with the source's (its first keyframe, its stream filling in): the mastering display and the light level its container declares, the ones the bitstream of every keyframe declares, read from their own SEI messages or metadata OBUs, and the matrix, transfer and primaries the bitstream of its first keyframe declares. A difference is a warning naming what differs, how many keyframes and when; nothing is printed when they agree. Every keyframe is read because the segments are encoded one by one: an encoder can lose the metadata in some segments, which a reading of the first keyframe does not see. Read from a decoded frame, a keyframe holding none would show the container's values, or the previous keyframe's (see [BENCHMARKS](BENCHMARKS.md#reading-every-keyframe)). The reading goes through the output twice, a stream copy of its keyframes and ffprobe's list of its packets, at the idle priority.

**Pre-split directories and `concat`.** The PQ segments of a directory must all declare the same mastering display and content light level (0 and 0 counting as none), and carry Dolby Vision (two configuration records compared on their profile and compatibility) and HDR10+ alike, read from each segment's first keyframe, its stream filling in: each segment is encoded alone, and its encode writes the values of its own frames, which a comparison of the streams would miss for values written in the bitstream alone. Compatibility 0 is refused on every segment. `concat` compares its PQ files the same way on the mastering display, the light level and the Dolby Vision configuration record: its stream copy writes the first file's container and carries each file's bitstream (see [BENCHMARKS](BENCHMARKS.md#static-metadata-at-a-merge)). RPUs and HDR10+, which travel with each frame's packets, are not compared by `concat`.

**`vmaf`.** Two files declaring PQ, or one declaring it and the other no transfer, are scored with the HDR model of the reference's height, and the banding with PQ's transfer. Each file is read with its own colours, as players show it, a value one of them does not declare taken from the other (said), and refused where neither declares it: a file converted into other primaries scored 93.06 read with its own colours, 89.11 with the reference's (see [BENCHMARKS](BENCHMARKS.md#the-colours-the-pictures-declare)). With an ffmpeg running no HDR model they are refused, an SDR model forced with `--vmaf-model` scoring them all the same, with a warning. A PQ file against an SDR one, and HLG files, are scored with an SDR model and a warning that those scores, and the banding figures when it measures banding, are not meaningful. An HDR model forced on other pictures is warned of, libvmaf scoring them all the same.

**Limits.** Nothing is invented: a PQ source declaring no mastering display or light level gets none, and a light level of 0/0 comes out as 0/0 or as none depending on the encoder. Scene detection reads PQ frames converted to RGB as they declare, without tone mapping, which was not measured against the cuts of SDR pictures. Only the transfer the video declares is read: HDR pictures in a stream that does not declare its transfer are not detected, and are encoded as SDR ones. HDR sources are judged on the first segment of a pre-split directory, which every other one must match, not on its original file, which is not what is encoded. Segments declaring BT.709's transfer, given an original file declaring PQ, are encoded as SDR and their output declares BT.709's; segments declaring no transfer, given an original file declaring PQ, are SDR sources to sptenc, and their output declares PQ over pictures that may not be PQ, the run saying so (`output color_trc (smpte2084) is the original file's: the encoded video declares none`): declare the colours of your segments (see [Output](#output)).

### Pre-segmented Input (Optional)

Instead of letting sptenc split the input automatically, you can provide an already-split directory of segments. Only `.mkv` and `.mp4` files are read (others are ignored), in the **byte order of their names** — name them accordingly (e.g. `seg_01.mkv`, `seg_02.mkv`: zero-pad the numbers and keep one case) to preserve scene order. All segments must hold a video stream, hold it at the same index among their streams, and declare the same codec, picture size, pixel format, color range, matrix, primaries, transfer and frame rate, none may be interlaced, and they must be all RGB or all YUV. Segments declaring the PQ transfer must also declare the same mastering display and content light level, and carry the same Dolby Vision and HDR10+ metadata, or none (see [HDR sources](#hdr-sources)). A segment that disagrees is refused before anything is encoded, naming the file and both values. Left alone, each of the following went through the whole search before anything looked at it: a segment of another picture size then failed at the final VMAF in two of the three runs measured and gave an output with a corrupt segment in the third (see [BENCHMARKS](BENCHMARKS.md#pre-split-segments-of-different-picture-sizes)); a segment of another pixel format left the reference of the final VMAF, the stream-copy merge of your own segments, holding garbage for it, so that pass scored the whole output far below the floor every segment had passed and wrote that score into the file; a segment declaring another color range or matrix had its label replaced by the first segment's in the output, which carries one value of each of the four (the primaries and the transfer were not run), and an interlaced segment lost its flag the same way (see [BENCHMARKS](BENCHMARKS.md#pre-split-segments-differing-in-another-property)). And a segment holding its video at another index than the first one's, its audio first for instance, lost that video in the same reference: the concat demuxer matches the streams of its files by index, so it poured that segment's audio into the reference's video track instead. The run then paid the whole search before failing on a frame count mismatch naming nothing, or on an opaque ffmpeg status when the odd segment was the first one, and a segment holding a second video stream beside its own, which is compared on the first, let a run complete with no warning at all and write a fidelity harmonic mean of 1.93811 into an output whose own pictures are sound. Segments all holding their video at the same other index are fine and are not refused: what is refused is a disagreement (see [BENCHMARKS](BENCHMARKS.md#pre-split-segments-holding-their-video-at-another-index)). Only what each segment declares is compared, plus the index of its video stream, and only its **first** video stream is looked at: a segment holding more than one is compared on that one and its others are dropped, which is why the run above completed at all — that directory is refused now, its segments disagreeing on the index as well. The declarations are compared without decoding anything: pictures that do not match their own declarations are not detected. The frames, on the other hand, are counted by decoding, against the original file (see [Frames counted against the original file](#frames-counted-against-the-original-file)). Only their video is read: whatever else they hold, such as the audio a tool kept when cutting them, is ignored, the other streams of the output coming from the original file. RGB segments, such as an upscaler delivers from the segments of a split, are converted to YUV before the search, each into a master of its own, as the master of an RGB source is (see [RGB sources](#rgb-sources)), and so are 4:4:4 ones, their chroma subsampled as a source's.

```bash
./sptenc encode ./gop_dir/ output.mkv --original-file original_with_audio.mkv
```

When using a pre-segmented directory, `--original-file` (alias `-f`) is **required** so sptenc can remux audio, subtitles, and other streams into the final output. A file ffprobe can not read is refused at once, naming it: the remux reads it at the very end, and the run used to pay the whole search to fail there.

#### Frames counted against the original file

The audio and subtitles of the output are the original file's, laid over the encoded video, which holds the frames of your segments: a frame the tool making them lost or added puts every picture after it a frame away from its sound. The frame checks of the run compare each encode with its segment and the merge of the encodes with the merge of the segments, never the segments with the file they were cut from. So `--original-file` is also what the frames are counted against, both times by decoding (a packet count would not see frames that do not decode):

- **Before the search**, the video of the original file (its first video stream that is not a cover) is counted, then each segment, and their sum is compared with it. The segments are decoded as the run reads them: in software when they get masters (RGB or 4:4:4 ones), with the run's hardware decoder otherwise.
- **After the remux**, the output is counted, and compared with the segments and with the original file.

At the same frame rate the counts are compared exactly. At another (segments made from a copy converted to another rate), the durations are compared, within half a frame of the segments, the bound included: a conversion rounding to the nearest frame, as ffmpeg's `fps` filter does by default, lands at most half a frame away, and one case measured lands exactly on it (see [BENCHMARKS](BENCHMARKS.md#frames-converted-to-another-rate)). A rate Matroska stores as an approximation is read as the rate it stands for: `19001/317` as `60000/1001`.

A difference is a **warning, not a refusal**: the original file can be another version of the content, only there for its audio and subtitles, and your segments can leave frames out on purpose (a trimmed end). You know which. Before the search, the warning gives both counts and how far the audio and subtitles would be from the pictures at the end of the output, for example:

```
WARNING: the segments hold 35 frames where the original file holds 36: 1 frame fewer.
	The audio and subtitles of the original file, laid over the encoded video, will be 41.7 ms late against the pictures at the end of the output, from wherever the frames differ: sptenc can not tell which segment differs, the tool that made them can.
	Nothing has been encoded yet: interrupting the run now loses nothing.
```

After the remux, the output holding the frames of the segments says that any difference from the original is the one found before the search, repeated for the end of the log; the output holding other frames than the segments is sptenc's own doing, in its concat of the encodes or in the remux, and the warning says so, with what it means against the original file. Either way the output is written and the run ends with status 0: check it before keeping it. An output that can not be counted is a warning too.

The frames are not compared, and the run says why and goes on, when the original file holds no video stream (an audio file), when its only video streams are attached pictures (the cover art of an audio file, which ffmpeg exposes as a video stream of one frame: compared, that one frame would stand against the whole of your segments; a cover beside a video is skipped, wherever it is listed), when its frame rate or the segments' can not be read, when its count fails, and when its frame rate varies: the count of a variable frame rate video says nothing of how long it lasts. 1 s at 24 fps and 1 s at 30 fps joined into Matroska declare 24 fps and hold 54 frames over 2 s: segments holding those 54 frames at 24 fps last 2.25 s and agree with its count, segments converted to the 48 frames of 2 s at 24 fps last what its audio does and differ from it (see [BENCHMARKS](BENCHMARKS.md#what-is-not-the-originals-video)). The output is then compared with the segments alone. The frame rate is measured the way the master of a source measures it (see [Constant Frame Rate](#constant-frame-rate-cfr)).

A warning says that the frames differ, not where: sptenc has nothing to compare one segment with, and a frame lost in one segment and another added elsewhere cancel out, the audio off between the two.

The counts cost a decode of the original file and of every segment before the search, one segment at a time before the first encode, and a decode of the output after the remux; with a hardware decoder, each segment's count also starts an ffprobe, which tells the decoder the segment's codec (not where the segments get masters: they are then counted in software, as the masters are written). On a 2 h 1080p film, extrapolated from synthetic clips, roughly 18 to 40 minutes: a fifth to nearly a half of what the search takes with `hevc_nvenc` at 6 segments at a time, about a tenth with `libx265` (see [BENCHMARKS](BENCHMARKS.md#what-a-count-costs)). `--skip-original-frame-check` turns these comparisons off, and nothing of them is counted nor printed: only the comparisons with the original file are skipped, the frame checks of the encodes and the one before the final VMAF still run. The refusal of an original file ffprobe can not read stays: it protects the remux.

## Disk space

sptenc cuts and measures a lossless copy of the video made of intra frames only, the master (FFV1 on 10 bits, see [Base ffmpeg encode options](#base-ffmpeg-encode-options)), and that copy is large: where a source is usually lossy and stores most of its frames as their differences from neighbouring ones, the master keeps every frame without loss and compresses each one on its own, which lets sptenc cut it at any frame. Measured on two 1080p 8-bit Blu-ray remuxes:

| Source | Source file | Master | Master per hour |
|---|---|---|---|
| 26 min anime episode | 4.04 GiB | 14.29 GiB | 33.0 GiB |
| 101 min live-action film | 23.77 GiB | 59.30 GiB | 35.2 GiB |

Its size depends on the content, and a 4K source has four times as many pixels to store. What each command holds at its peak, besides its output:

| Command | At its peak | The film above |
|---|---|---|
| `encode` on a file | The segments: the master is written directly as its segments, never whole | 59 GiB, plus the encodes |
| `encode` on a pre-split directory | The segments merged back into one file, the reference of the final VMAF. RGB segments, and 4:4:4 ones, get masters of their own first, which are merged instead: twice the master of their pictures | 59 GiB, plus the encodes |
| `split` | The segments, about the master, in the output directory: a source's master is written directly as its segments, never whole | 59 GiB |
| `master` | The master, at its output path | 59 GiB |

The encodes are the encoded segments kept for the output and their merge: twice the encoded video, small next to the master (1.8 GiB each for the film with `hevc_nvenc` at the default). The output file holds the encoded video and every other stream of the source.

Everything but the outputs goes to the temporary directory, `--tmp-dir`: the system's by default (`$TMPDIR`, or `/tmp` when it is not set, on Linux and macOS; `%TMP%` or `%TEMP%` on Windows). Point it to a disk that has the room: where `/tmp` is a tmpfs, it lives in memory, limited to half of it by default, far from what a film needs (`df -h /tmp` tells). It is deleted at the end of a run, or when you interrupt one, but a run that failed, and any run under `--debug`, leaves it in place for inspection when something was written in it: its path is printed, delete it yourself. A run that stops before writing anything in it leaves nothing behind, `--debug` or not: `encode` refusing your source or the segments you gave it, and `vmaf` and `concat` refusing the files they were given, all stop before the first file of the run is written, so the directory is empty, and an empty directory is removed and never announced — being sent to inspect a directory that holds nothing is being sent to look at nothing. Those three make a temporary directory, and so does `remux` when the original file holds covers to add to its output (see [Output](#output)). Under `--debug` the encodes of every QP tried are kept as well, not only the kept one. On Windows its path must be ASCII (a libvmaf limit): with an accented user name, point `--tmp-dir` elsewhere.

## Processes sptenc starts

sptenc runs ffmpeg, ffprobe and mkvpropedit, and the network of the scene detection in a child process of its own (see [TransNetV2](#transnetv2)).

- **At the idle priority.** The long runs are asked for the idle level, nice 19 on Linux and macOS, the idle class on Windows, so that the machine stays responsive: the TransNetV2 child, and ffmpeg's encodes, master and its cut, merges, frame counts, frames of the scene detection, VMAF passes, remux and the reading of the keyframes of a PQ output (see [HDR sources](#hdr-sources)), and mkvpropedit's statistics run. On Windows a process of that class may wait while other programs take every core. The short calls run at sptenc's own level: ffprobe, the version checks, the listings of ffmpeg's encoders and filters, the preflight probes of VMAF, the copy of the source's covers and mkvpropedit's run attaching them to the output (see [Output](#output)). A call that fails to lower a process is printed (`Failed to lower … process priority: …`) and the run goes on. sptenc itself can run under `nice -n 19`: asking for the level it is already at is no rise, which needs no privileges.
- **A cancel ends them.** Ctrl+C, or SIGTERM or SIGQUIT on Linux and macOS, cancels the run, and sptenc ends every process it started before it exits. It then prints `Interrupted:` and the signal received (`Interrupted: interrupt signal received` for a Ctrl+C) instead of an error, and ends with status 1; with `--debug`, the error the run stopped on follows. An `encode` or a `remux` interrupted once it has started writing its output removes it: the file would lack what the steps after the remux add (the source's covers, the statistics tags), or be cut short.
- **Killed without notice**, by SIGKILL (`kill -9`), Task Manager's End task or `Stop-Process -Force`, sptenc runs none of its own code, and the processes it started end with it on Linux and on Windows (see [BENCHMARKS](BENCHMARKS.md#children-of-a-sptenc-killed-without-notice)), except, on Linux, an ffmpeg, ffprobe or mkvpropedit that is set-user-ID or that a launcher in the `PATH` forks. On Windows, when this can not be set up, sptenc prints `Failed to make the processes sptenc starts end with it: …` once and runs without it. On macOS and the other platforms sptenc sets nothing up for this, so the processes it started outlive it, an encode's ffmpeg included: measured on macOS, each orphan runs until the work it holds is done, so an encode's ffmpeg finished the segment it was reading and ended by itself within seconds, the ffmpeg writing a lossless master was still encoding half a minute after the kill and was ended by hand, and the two children of a scene detection ended by themselves within a second (the delays and what each orphan wrote are in [BENCHMARKS](BENCHMARKS.md#darwinarm64-2026-12-15-twice-per-case)). A kill during a long write is therefore the one to look for. Either way sptenc removes its temporary directory only when it runs to its end or is cancelled, so after such a kill expect it left behind, for you to delete (measured on macOS; see [Disk space](#disk-space)).

## VMAF

### Models

By default, sptenc scores with the [VMAF v1 models](https://github.com/Netflix/vmaf/blob/master/resource/doc/models_v1.md), released by Netflix in June 2026 and built into libvmaf 3.2.0 and newer. Compared with the v0.6.1 generation, they add a banding feature ([CAMBI](https://github.com/Netflix/vmaf/blob/master/resource/doc/cambi.md)), a chroma one and an additive impairment term, and drop VIF. The enhancement gain the v0 NEG models removed is clamped in every v1 model: "NEG is enabled by default for VMAF v1 without a need for a separate model" ([Netflix](https://netflixtechblog.com/vmaf-v1-good-is-not-good-enough-60d7e4244ea8)). sptenc gates on their score without its banding term, and measures the banding the encoder adds on its own: see [Fidelity and banding](#fidelity-and-banding).

| Model | Viewing condition | Scale | sptenc |
|---|---|---|---|
| `vmaf_v1.0.16_3d0h` | 1080p display, from 3 times its height | 0–100 | Selected below 2160 lines |
| `vmaf_v1.0.16_1d5h_2160` | 2160p display, from 1.5 times its height | 0–100 | Selected from 2160 lines |
| `vmaf_v1.0.16_5d0h` | Phone (1080p), from 5 times its height | 0–100 | Never selected, used with `--vmaf-model`: from that distance small artifacts go unseen, and they are what a quality floor is about |
| `vmaf_v1.0.16_3d0h_2160` | 2160p display, from 3 times its height | 0–110 | Never selected, used with `--vmaf-model`: same reason, and scores above 100 a threshold can not ask for |
| `_hfr` variants of the four | The same, for ~50/60 fps content | | Never selected, used with `--vmaf-model`: Netflix calls their frame rate handling "an area of active improvement" |

The model is **selected from the height of the input**: a 3840×1600 cropped film gets the 1080p model, a 3840×2160 one the 4K model. `--vmaf-model` forces another one, to judge a 1440p source as it would be seen on a 4K display for instance: a model made for another display than the source's is only a warning, contradicting the rule being the point of forcing it. It takes any model your libvmaf knows: the ones above, [the v0 ones](#the-v0-models), and models released after this version of sptenc, which it says it does not know (their viewing condition and scale are yours to check). The model is printed at the start of a run, written in the output tags (`sptenc_vmaf_model`) and part of the [QP cache](#persistent-stats-from-previous-runs) identity. Keep the viewing condition in mind when interpreting scores for other displays. A source declaring the PQ transfer is scored with the HDR models instead, selected the same way, and `--vmaf-model` can not force a model of the other family on it (see [HDR sources](#hdr-sources)).

> **Requirements.** libvmaf 3.2.0 or newer. `encode` and `vmaf` load the model on two frames generated by ffmpeg before anything starts, and `sptenc check` lists the two models it selects with your libvmaf version, then the two HDR models PQ sources need (see [HDR sources](#hdr-sources)). Once the source is known, and before its master is written, two frames of its own size are scored with the model of the run, and go through the banding measure when the [CAMBI gate](#fidelity-and-banding) is on. libvmaf can not measure pictures below a minimum size, a few hundred pixels depending on the model and on the shape of the picture, and it does not always say so: ffmpeg exits successfully without a complete report. sptenc then stops, naming the size and the measure that refused it. At two kinds of sizes libvmaf 3.2.1 refuses nothing, so sptenc refuses them itself, with an error saying why: pictures CAMBI's window does not fit, in every pass computing CAMBI (a model feeding on it, the v1 ones, fidelity included, or the banding measure), refused before ffmpeg runs, whether too wide for their height (1920×160 is, 1864×160 is not), where libvmaf reads and writes before the buffers of the picture, crashing or writing a report depending on how it was built, or too tall for their width (160×1900), where it stays inside its buffers but counts columns that are not in the picture; and pictures too small for the chroma feature of the v1 models, which libvmaf says before it reads outside the pictures, crashing at every such size measured, on both machines measured (216×159 with the models sptenc selects). A run computing no CAMBI, a v0 model forced with `--vmaf-model` and no CAMBI threshold, is not refused by the first: `vmaf_v0.6.1` scored 1920×160 in each of 30 runs on an Apple M4 Max. There is no option to lift either refusal (the limits measured, and the rule of the window, are in [BENCHMARKS](BENCHMARKS.md#minimum-picture-sizes)).

#### The v0 models

sptenc v0.1.0 scored with the previous generation, the v0.6.1 models. libvmaf still builds them in and `--vmaf-model` still takes them, but sptenc never selects them: **they measure luma only, and do not see banding** (their NEG variants barely do). [What VMAF sees](#what-vmaf-sees-and-what-it-does-not) measures each of these defects with both generations. A run forcing one warns about it. With no banding feature, their score has nothing to take out: it is their fidelity score, `--vmaf-original` changes nothing, and the [CAMBI gate](#fidelity-and-banding) is off unless a CAMBI threshold asks for it. Without it, the run scores, prints and caches as sptenc v0.1.0 did, and tags as it did plus the [scene tags](#metadata-tags) when sptenc detected the scenes.

| Model | Viewing condition |
|---|---|
| `vmaf_v0.6.1` | 1080p display, from 3 times its height |
| `vmaf_v0.6.1neg` | The same, with No Enhancement Gain: enhancements such as sharpening can not raise the score ([NEG mode](https://github.com/Netflix/vmaf/blob/master/resource/doc/models_v0.md#disabling-enhancement-gain-neg-mode)) |
| `vmaf_4k_v0.6.1` | 2160p display, from 1.5 times its height |
| `vmaf_4k_v0.6.1neg` | The same, with No Enhancement Gain (built into libvmaf 3.0 and newer) |

Forcing one is for comparisons: scoring the way the [published anchors](#for-reference-the-v0-anchors) were measured, or the way sptenc v0.1.0 did (the QP statistics it gathered with that model are then reused, see [the cache](#persistent-stats-from-previous-runs)). v0.1.0 could also compute them on an NVIDIA GPU: see [why VMAF now runs on the CPU](#vmaf-runs-on-the-cpu).

### Fidelity and banding

The v1 models put two different measures into one score. Their full-reference features (ADM with an additive impairment term, motion, chroma) measure what the encode lost against its source. CAMBI, fed to the same model, rates how banded the encoded picture is on its own, without looking at the source: the banding a source already has counts as if the encoder had made it. A banded source scores below 100 against itself: down to 90.9 on the segments of the two Blu-ray remuxes measured (see [BENCHMARKS](BENCHMARKS.md#sources-against-themselves)). Behind a gate, that is a penalty for something the encoder did not do, and it even bends the search: an encoder smooths the source's steps, so CAMBI finds the encodes less banded as the QP rises, and a dark scene of the film scored higher at QP 4 than at QP 0. sptenc promises a floor on what the encoder did, so it takes the two measures apart:

- **The VMAF thresholds gate fidelity**: the score of the same model with its CAMBI term set to zero (libvmaf's `cambi_max_val` option), which scores a source 100 against itself with the v1 models (not always with the HDR models: see [HDR sources](#hdr-sources)). It never rose with the QP on the real segments measured, where the model's own score rose on most of them. On pictures CAMBI rates 0, coarse posterization included, both scores are the same.
- **The banding the encoder added is gated on its own**, by CAMBI in full-reference mode: it rates each frame of the encode and the same frame of the source, with the settings of the v1 models, and keeps the difference when the encode is more banded (none when the encoder removed some). Fidelity alone does not see it well: a smooth gradient turned into 8-bit-like steps passes fidelity at 95, while CAMBI rates the steps far more banded than the gradient (see [What VMAF sees](#what-vmaf-sees-and-what-it-does-not)).

**Reading the banding values.** CAMBI rates how banded a picture looks, from 0 (none) up: "a CAMBI score around 5 is where banding starts to become slightly annoying", and "the maximum CAMBI observed in a sequence is 24 (unwatchable)" ([CAMBI](https://github.com/Netflix/vmaf/blob/master/resource/doc/cambi.md)). The gate reads the banding the encoder added: for each frame, how much higher the encode rates than the same frame of the source, 0 when it does not rate higher, then its mean over the frames of the segment and its worst frame. The arithmetic mean, not the harmonic mean of the VMAF gate: a harmonic mean leans toward the lowest values, which for a score are the worst frames, but here the frames with nothing added (90 frames at 0 and 10 at 5 average 0.5, their harmonic mean is 0.09). A mean of 1 is an encode rated one point above its source on average, the frames not rated higher counting 0. It is not the difference between their averages: over the anime episode measured, the source rates 7.0 on average (it is banded already) and its encode with NVENC's adaptive quantization on 1.9 (the encoder smoothed most of it), while the banding added is 0.002 on average and 2.7 on the worst frame, 0.004 and 3.0 at the default (see [BENCHMARKS](BENCHMARKS.md#the-default-on-the-two-contents)). The final report and the [output tags](#metadata-tags) give all of them, and `--debug` prints them at every banding measure of a segment.

| Metric | Flag | Default | Meaning (threshold T) |
|---|---|---|---|
| Mean added banding | `--cambi-mean` | **1** | The banding the encoder added, averaged over the frames of the segment: at most T |
| Worst frame | `--cambi-max` | disabled | No frame of the segment with more than T of added banding |

Set a threshold to `-1` to disable it, both to turn the gate off; 0 is a threshold (no added banding at all). They apply to `encode`, the command that encodes.

**How the search uses them.** The VMAF search runs first (see [Adaptive QP Search](#adaptive-qp-search)) and measures no banding. At the QP it found, the added banding is measured once: if the CAMBI thresholds pass, that QP is kept and nothing more is encoded. Otherwise sptenc tries the QP below, then the next one, each for both the VMAF and the CAMBI thresholds (a QP the VMAF search already encoded only needs its banding measured), and keeps the first one passing both: the highest QP at or below the VMAF search's. It never jumps: the added banding does not always shrink as the QP goes down (the worst frame of a segment of the episode adds more at QP 20 than at 28), a jump could skip the QP to keep, and every QP too low is size for nothing.

When no QP passes down to the encoder's lowest, the segment is a **CAMBI best effort**, counted apart from the VMAF ones: it keeps the highest QP passing the VMAF thresholds and the mean one, the worst frame threshold given up, and the QP the VMAF search found if even the mean could not be met. A best effort must not buy size for a threshold nothing meets. Knowing that nothing passes takes trying every QP down to the lowest. A segment that is a VMAF best effort has its banding measured all the same, and can be both.

**A mean of 1 is a safety net.** On the two contents measured, the gate lowered no segment: at the QPs the VMAF search picked, 9 of their 388 segments came above a mean of 0.1, the highest at 0.80, on grain over a dark wall that `hevc_nvenc` flattened into smooth patches (see [BENCHMARKS](BENCHMARKS.md#the-default-on-the-two-contents)). Dark, grainy content can reach it: on an action stretch of another live-action film, it lowered up to 19% of the segments of a run with `hevc_videotoolbox`, and `libx265` fails it too on 4 of 5 of those segments (see [BENCHMARKS](BENCHMARKS.md#what-the-cambi-gate-weighs-in-the-stretchs-sizes)). It is there for smooth gradients, where encoders add bands while fidelity passes: on synthetic ones, it cost almost nothing on clean gradients and made a grainy one over 100 times the size fidelity alone gave it (see [BENCHMARKS](BENCHMARKS.md#the-cambi-gate-on-smooth-gradients)). A lower default would chase CAMBI's own floor: NVENC adds more than 0.5 to a clean radial gradient at every QP from 0 to 40.

**The worst frame is for strict limits**, master encodes for instance. What it catches on real content is short bursts of a few frames, hard to see: a studio logo whose fine texture the encoder flattened into plateaus one code apart, grain on a near-black background turned into flat blocks. Removing that last one made a segment of the episode four times the size the VMAF search gave it (see [BENCHMARKS](BENCHMARKS.md#the-worst-frame-threshold)).

**What it costs:** 12 to 15% more search time on both contents (`hevc_nvenc -C 6`), the banding being measured once per segment, at the QP the VMAF search found (see [BENCHMARKS](BENCHMARKS.md#search-time)).

**`--vmaf-original`** gates on the model's own score instead, CAMBI included, as libvmaf computes it and Netflix publishes it. It is there to compare with published v1 figures, not to encode: the banding already in the source then counts against every encode, and the files grow for it, by 31 to 41% on the two contents at harmonic mean 93, with `hevc_nvenc`'s adaptive quantization on (see [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents)). The CAMBI gate still applies: it measures something else. Its QP statistics are [cached](#persistent-stats-from-previous-runs) apart from fidelity's, and it changes nothing with a model without banding feature, which the run says.

The `vmaf` command reports the same way: fidelity, or the original score with `--vmaf-original`, the harmonic mean of the other one, and the banding the distorted video adds to the reference.

### Quality Score Reference

VMAF scores are relative to the viewing conditions the models were trained on (1080p display at 3 times its height; 4K display at 1.5 times its height), so treat them as comparable only within the same viewing context.

No subjective study has been published on the v1 scale yet. Netflix built it to read like v0's: "we calibrated the VMAF v1 scale to align with v0 via a score transform, so that the new algorithm preserves the meaning of the numbers" ([Netflix](https://netflixtechblog.com/vmaf-v1-good-is-not-good-enough-60d7e4244ea8)). Fidelity is that scale without its banding term. The published anchors below, established with the v0 models, therefore remain the reference to pick a first value, and sptenc's defaults come from them. Where fidelity departs from them on real content is [measured below](#fidelity-against-v0-on-real-content).

#### For reference: the v0 anchors

These anchors were measured with the v0 models, which sptenc can still score with, blind spots included (see [the v0 models](#the-v0-models)).

| VMAF Score | Verifiable interpretation | Source |
|---|---|---|
| **95–100** | Subjectively indistinguishable from the original, on average (95 is the lowest such score) | Subjective study by Kah et al. ([Proc. SPIE 11842, 2021](https://doi.org/10.1117/12.2593952)), cited by Ozer |
| **~93** | "Either indistinguishable from original or with noticeable but not annoying distortion" for the vast majority of viewers (4K clips) | Rassool, RealNetworks ([IEEE BMSB 2017](https://doi.org/10.1109/BMSB.2017.7986143)), cited by Ozer |
| **40–70** | Typical range of an SD encode at 480p | A contact at Netflix quoted by Ozer (2017) |
| **~20** | A 240p encode at CRF 28, the lowest quality the model was trained on | A contact at Netflix quoted by Ozer (2017) |

See [StreamingLearningCenter — Optimal encoding ladder with VMAF](https://streaminglearningcenter.com/encoding/optimal_encoding_ladder_vmaf.html) and [Netflix via StreamingLearningCenter — Just Noticeable Difference](https://streaminglearningcenter.com/codecs/finding-the-just-noticeable-difference-with-netflix-vmaf.html).

Intermediate bands commonly cited elsewhere (e.g. "80–90 = good quality with minor artifacts", "70–80 = medium quality") are editorial interpolations between these anchors, not verbatim quotes from a verifiable source.

#### Fidelity against v0 on real content

On two 8-bit Blu-ray remuxes, a 26 min anime episode and a 101 min live-action film, fidelity was stricter than v0 on most segments, at 93 as at 95. At 93, with the encoder settings of sptenc v0.1.0 (NVENC's adaptive quantization on), the files came out 15% and 53% larger than those of v0.1.0 gated on v0 at 93, and v0 scores them 94.1 and 95.0. Not on every segment: on the episode, v0 scores its end credits (text on black, where v1 is more lenient than v0) below 93, and some segments just under it. With the adaptive quantization off, as this version runs NVENC, the files of the default are 1% and 8% larger than those of v0.1.0, and v0 scores them 94.3 and 95.1, with the end credits and the studio logo of the film below 93 as well. Every run is in [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents).

The defaults and the values recommended below still come from the v0 anchors. sptenc promises a quality floor, and a stricter floor is the side to err on: if yours proves more demanding than you need, encode a few segments of your content at a lower value, look at them, and lower the gate.

### What VMAF sees, and what it does not

Every guarantee sptenc makes is a guarantee on a VMAF score and on CAMBI: it is worth what the metrics are worth. VMAF is a good predictor of perceived quality for what it was built for, compression and scaling artifacts on the picture structure. The v1 [models](#models) see defects the v0.6.1 ones were blind to, not all of them. Measured on synthetic 10-bit 1080p clips (`testsrc2` and a dark gradient from ffmpeg's `lavfi`, see [BENCHMARKS](BENCHMARKS.md#synthetic-clips)), scores given as v0.6.1 / v0.6.1 NEG / v1 fidelity:

- **Color, partly.** v0 only measures luma. v1 has a chroma feature: a copy with its hues rotated by 90° scores 66.0 with fidelity (99.65 with both v0 models, the score of the untouched copy), one with heavily blurred chroma 66.2. But a fully desaturated (grayscale) copy still scores 100: the chroma feature reacts to changes within the chroma planes, not to the color being gone. In practice encoders quantize luma and chroma together, so a segment passing is not expected to be damaged on chroma alone: this is an expectation, not something sptenc verifies.
- **Banding, seen twice.** A smooth dark gradient reduced to 18, 10 and 5 luma levels scores 100 at every step with v0 (the added edges count as an enhancement), 96 with its NEG variant, and 91.2, 87.9 and 82.1 with fidelity: coarse steps are for its full-reference features. Fine staircases are for [the CAMBI gate](#fidelity-and-banding): the same gradient in 8-bit-like steps (4 codes every 48 pixels) scores 99.3 / 96.3 / 95.2, a pass at 95, while CAMBI rates it 22.5, against 6.7 for the smooth gradient: 15.8 added, where the gate stops at 1 by default. The mandatory 10-bit output is still there to avoid creating banding in the first place.
- **Pictures and labels.** Within `encode`, VMAF compares the pictures as they are decoded: the encodes declare the colors of their master. ffmpeg, left alone, would convert one into the matrix of the other where they declare different ones, or one declares none, and the very same pictures would score far below 100. `vmaf` compares files from anywhere, and takes what they declare as what a player shows them with: the distorted video is scored as it is, and the reference is brought to its colors, its matrix, primaries and transfer where both files declare them and they differ, and its range. A file converted into another matrix, and declaring it, scores what its pictures are worth; a mislabelled one is scored as players show it, in other colors. Primaries and transfers are converted with ffmpeg's colorspace filter, an indication only: tools convert them differently. An HDR picture against an SDR one is compared as it is, without tone mapping (no such score is meaningful: see the HDR point below), and so is a color only one of the files declares, the score meaning little: declare it in the file, if you know it. Two PQ files scored with an HDR model are another matter: libvmaf converts each from the colors it declares (see [HDR sources](#hdr-sources)). `vmaf` warns about each case. An RGB input is converted with the matrix the other file declares, else as sptenc converts an RGB source (see [RGB sources](#rgb-sources)).
- **What happens between frames.** Frames are scored one by one, then the scores are pooled. A quality changing from a frame to the next (flicker, keyframe pulsing) is not judged as such, only the score of each frame is. The [VMAF FAQ](https://github.com/Netflix/vmaf/blob/master/resource/doc/faq.md) itself mentions psycho-visual evidence that viewers weigh the worst frames more heavily than an arithmetic mean does: this is what the percentile and minimum gates are for.
- **HDR.** A PQ source is scored with Netflix's HDR models (see [HDR sources](#hdr-sources)), which have libvmaf convert each picture from the range, primaries, transfer and matrix it declares, and refuse pictures declaring none ([`picture.c`](https://github.com/Netflix/vmaf/blob/master/libvmaf/src/picture.c): "the model requires source colorimetry"). They are in libvmaf's master branch since 2026-10-26 ([pull request 1709](https://github.com/Netflix/vmaf/pull/1709), [README news](https://github.com/Netflix/vmaf)), not in v3.2.1, and ffmpeg's libvmaf filter gives libvmaf the colours of the frames on ffmpeg's master branch only, not in its 9.1 release ([release/9.1](https://github.com/FFmpeg/FFmpeg/blob/release/9.1/libavfilter/vf_libvmaf.c) against [master](https://github.com/FFmpeg/FFmpeg/blob/master/libavfilter/vf_libvmaf.c), whose `color_map` passes the transfer, primaries, matrix and range of the frames). The SDR models score HDR pictures as SDR ones, without any tone mapping, and CAMBI reads them with the transfer function of standard dynamic range pictures, its default: `vmaf` given HDR files it does not score with an HDR model (an HLG file, a PQ file against an SDR one) warns that those figures are not meaningful.

If your content is exposed to flicker, have a look at a few segments yourself before trusting the numbers and deleting a source.

### sptenc thresholds

VMAF scores range from 0 to 100 with the models sptenc selects. A difference of about 6 points is often quoted as one Just Noticeable Difference (JND): a rule of thumb from a contact at Netflix ([quoted by Ozer](https://streaminglearningcenter.com/codecs/finding-the-just-noticeable-difference-with-netflix-vmaf.html)), established with the v0 models, not a threshold measured on your content.

| Metric | Flag | Default | Meaning (threshold T) |
|---|---|---|---|
| Harmonic mean | `--vmaf-hmean` | **93** | Average quality, never above the mean. **The default, and the gate to use alone** |
| Arithmetic mean | `--vmaf-mean` | disabled | Average quality, libvmaf's default pooled score. The gate to pair with tail gates |
| Median | `--vmaf-median` | disabled | ≥ 50% of frames at or above T |
| Percentile 25 | `--vmaf-p25` | disabled | ≥ 75% of frames at or above T |
| Percentile 10 | `--vmaf-p10` | disabled | ≥ 90% of frames at or above T |
| Percentile 5 | `--vmaf-p5` | disabled | ≥ 95% of frames at or above T |
| Percentile 1 | `--vmaf-p1` | disabled | ≥ 99% of frames at or above T |
| Min | `--vmaf-min` | disabled | 100% of frames at or above T — strictest floor. Can over-fire on transient frames (title cards, flash frames) and inflate bitrate |

**Mathematically guaranteed relationships:** `min ≤ p1 ≤ p5 ≤ p10 ≤ p25 ≤ median`; `min ≤ hmean ≤ mean`.

**What the harmonic mean does not do.** The harmonic mean libvmaf computes (`n / Σ 1/(score+1) − 1`) stays very close to the mean on the scores sptenc works with, and only falls well below it when some frames are very bad: 2 frames at 40 in a 120-frame segment otherwise at 95 take it to 92.9 (mean 94.1). But 3 frames at 70 in a 100-frame segment otherwise at 94.5 leave it at 93.5 (mean 93.8): that segment passes an hmean 93 gate. The harmonic mean is a small margin on the average, not a guard against bad frames: bounding those is the job of the percentile and min gates.

How to compose a profile:
- **A single gate: the harmonic mean** (the default). It is never weaker than the mean at the same value, and costs very little more.
- **Tail gates (percentiles, min): pair them with the mean**, and disable the harmonic mean (`--vmaf-hmean -1`). The tail gates bound the bad frames, the mean sets the overall level. Gating both means at the same value would be redundant anyway: hmean ≥ T implies mean ≥ T.
- **Diagnostics:** the gap between the mean and a low percentile or the min tells a uniformly good segment from one good on average with bad patches. The gap between the mean and the harmonic mean is too small to tell. The final VMAF of the file is always logged with every statistic, and `--debug` logs them for every attempt of every segment.

**Rules:**
- All enabled thresholds must pass simultaneously (AND logic)
- Set any threshold to `-1` to disable it — remember that the harmonic mean gate is enabled by default, so pass `--vmaf-hmean -1` to silence it when you test other gates in isolation
- The [CAMBI thresholds](#fidelity-and-banding) are checked after them, at the QP they lead to

> 💡 **Tip:** run a first encode with `--debug` to see the statistics of every attempt, segment by segment: the segments whose p5 or min fall far below their mean are the ones a tail gate would act on. On a segment of fewer than 150 frames, p1 is its worst frame, the same as min, and segments are cut at every shot boundary, as short as the shots (see [Every cut a segment](#every-cut-a-segment)).

### Recommended Values

These values come from the [v0 anchors](#for-reference-the-v0-anchors): on both contents measured, fidelity at 93 and 95 was the stricter of the two on most segments (see [Fidelity against v0](#fidelity-against-v0-on-real-content)).

| Use Case | Gate | Target value |
|---|---|---|
| "I am afraid of deleting my lossless master file" | `--vmaf-mean` + `--vmaf-min` + `--cambi-mean` | `99` + `94` + `0.25` ¹ ³ ⁴ |
| Archival / mastering | `--vmaf-hmean` | `95` |
| General viewing, streaming, VOD | `--vmaf-hmean` | `93` (default) ² |
| Small files, mobile, bandwidth-constrained | `--vmaf-p25` + `--vmaf-p1` | `88` + `82` ¹ ⁵ |
| Quality consistency critical | `--vmaf-mean` + `--vmaf-p5` | `93` + `90` ¹ |

¹ With `--vmaf-hmean -1`: the tail gate bounds the bad frames, the mean sets the level (see above).

² fast-motion content needs no dedicated profile: motion-heavy segments fail the gate and converge to a lower QP automatically.

³ A minimum one JND below the source, which fidelity scores 100: about 6 points, the rule of thumb of [sptenc thresholds](#sptenc-thresholds), given for the rungs of a bitrate ladder (whole encodes) and applied here to single frames. At a mean of 99 it rarely acts: on 20 segments of the two contents measured, the worst frame stayed at 95 or above on 19, and 94 cost 1% more than 93 (see [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents)).

⁴ A quarter of the default [CAMBI mean](#fidelity-and-banding). At the QPs of this profile, real content adds almost no banding: 0.009 at most on average over the frames of a segment, on the 20 segments measured, and nothing on the one adding 0.80 at the default. It acts on smooth gradients, where the default would let `hevc_nvenc` add 0.39 to a dark ramp (see [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents)).

⁵ Three quarters of the frames within about two JNDs of the source (p25) and the worst ones within three (p1), by the rule of thumb of [sptenc thresholds](#sptenc-thresholds), applied to single frames as in ³. Not from the anchors: look at a few segments of your content and adjust. The p1 steers the tail rather than forcing it: from 150 frames on, it lets 1% of the frames of a segment go below (under 150, p1 is the worst frame). On the two contents measured, this profile made the video 18% smaller than the default on the anime episode and 35% on the live-action film: 0.78 and 1.64 Mb/s, against 0.95 and 2.52. It kept a lower QP than the default on 11 and 7 of their segments, where the default's harmonic mean passes with a p1 below 82 or a p25 below 88, and the worst frame of each file rose, from 55 to 68 and from 54 to 76 (see [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents)).

> **93 vs 95?** The 93 target comes from Rassool (RealNetworks, [IEEE BMSB 2017](https://doi.org/10.1109/BMSB.2017.7986143)), who found that encoding to about 93 would serve the vast majority of viewers with content *"either indistinguishable from original or with noticeable but not annoying distortion"* (the two best ratings of the 5-level scale of his test, on 4K clips). The 95 target comes from Kah et al. ([Proc. SPIE 11842, Applications of Digital Image Processing XLIV, 2021](https://doi.org/10.1117/12.2593952)): VMAF 95 is the lowest score *"at which a video signal is on average subjectively indistinguishable from the original video signal"* (ITU-R BT.500 subjective tests on a 4K OLED TV viewed from twice its height), a deliberately higher bar. In Ozer's test on the *Meridian* clip, choosing 95 over 93 cost about 1400 kbps on the top rung (clip-specific, not universal). The default targets the first; the jump to 95 remains an explicit opt-in. Both studies used the v0 models: on the episode and the film [measured above](#fidelity-against-v0-on-real-content), v0 scores the fidelity encodes above the gate, at 93 as at 95.

### VMAF runs on the CPU

sptenc v0.1.0 could compute VMAF on an NVIDIA GPU (`--vmaf-cuda`, with `libvmaf_cuda`). The v1 models can not run there: libvmaf's CUDA code only covers the features of the v0 models, and loading a v1 model in `libvmaf_cuda` fails on its banding feature (`could not initialize feature extractor "Cambi_feature_cambi_score"`). VMAF is computed on the CPU, whatever the encoder; the GPU can still decode its inputs (see [Hardware decoding](#hardware-decoding)).

That is the price of seeing banding and color: with `hevc_nvenc`, the search of the episode measured took about 1.65 times as long at the default as with v0 on the GPU. v1 itself costs less CPU than v0, but the search spends more of it decoding the lossless intermediate, twice per attempt, than computing VMAF, and the CAMBI gate decodes the segment and its encode once more: it adds 12 to 15% to the search time (see [BENCHMARKS](BENCHMARKS.md#search-time)).

In exchange, CPU scores are reproducible: the same encode compared with the same reference got the same scores in every run, whatever the number of threads and of computations running at once, and `-C 1` and `-C 2` produced the same file. `libvmaf_cuda`'s scores varied from one run to the next (see [BENCHMARKS](BENCHMARKS.md#vmaf-scores-from-one-run-to-the-next)).

## Encoders

sptenc supports multiple HEVC and AV1 encoders. The `--encoder` flag (alias `-e`) selects which one to use.

| Encoder | Codec | Type | Platforms |
|---|---|---|---|
| `libx265` | HEVC | CPU | All |
| `hevc_nvenc` | HEVC | NVIDIA GPU | All (10-bit HEVC encoding: GTX 10 series / Pascal or newer) |
| `hevc_vaapi` | HEVC | VAAPI GPU | Linux |
| `hevc_d3d12va` | HEVC | D3D12VA GPU | Windows |
| `hevc_videotoolbox` | HEVC | VideoToolbox GPU | macOS (Apple Silicon) |
| `libsvtav1` | AV1 | CPU | All |
| `av1_nvenc` | AV1 | NVIDIA GPU | All (Ada Lovelace / RTX 40 series or newer) |
| `av1_vaapi` | AV1 | VAAPI GPU | Linux (Intel Arc or Core Ultra, AMD RDNA 3 or newer) |

> **Note:** `libaom-av1` is not supported. It is too slow for sptenc's iterative per-segment QP search, where each segment may be encoded multiple times. `libsvtav1` is the CPU AV1 encoder sptenc supports. Run `sptenc check` to see which encoders your ffmpeg build supports.

> **Untested encoders:** `av1_vaapi` and `hevc_d3d12va` are implemented but have not been validated end to end (`hevc_vaapi` was, on Linux with an Intel iGPU, the NVENC encoders on an RTX 5090 only, and `hevc_videotoolbox` on an Apple M4 Max). `av1_vaapi` needs a GPU that encodes AV1, and the author's only decodes it, as do the Intel iGPUs from Tiger Lake to Raptor Lake (11th to 14th generation Core, N100 included): ffmpeg then refuses to open the encoder, `No usable encoding entrypoint found for profile VAProfileAV1Profile0`. A GPU that can encode AV1 lists `VAEntrypointEncSlice` or `VAEntrypointEncSliceLP` for `VAProfileAV1Profile0` in `vainfo --display drm --device /dev/dri/renderD128`. `hevc_d3d12va` targets Intel and AMD GPUs on Windows, which the author does not have: NVIDIA users should use `hevc_nvenc` and `av1_nvenc`, not D3D12VA. Feedback from Intel or AMD hardware is welcome.

### Encoder selection vs file size

A CPU encoder makes the smallest file, a hardware encoder a larger one, by an amount that depends on the hardware encoder. Measured on one 26 min 1080p episode at the default, cut into segments by `scdet` with a 5 s minimum segment length, which sptenc no longer does (see [BENCHMARKS](BENCHMARKS.md#encoders) and its [Setup](BENCHMARKS.md#setup)):

| Hardware encoder | `libx265`'s stream against it |
|---|---|
| `hevc_nvenc` at preset p7, on an RTX 5090 | 3% smaller |
| `hevc_vaapi`, on the integrated GPU of a Core i7-14700T | 17% smaller |
| `hevc_videotoolbox`, on an Apple M4 Max | 23% smaller |

A hardware encoder's output meets the same floor as a CPU encoder's: it is a final file like any other, and a hardware encoder is also the fast way to prototype a VMAF profile. Encoding the final file with a CPU encoder instead is worth its time in proportion to the gap above. On the RTX 5090's machine, a 16 cores / 32 threads CPU, `hevc_nvenc` searched the episode in 19 minutes with 6 segments at a time (`-C 6`), `libx265` at preset slow in 62 with 3 (`-C 3`, decoding on NVDEC): 3.2 times as long for a stream 3% smaller, little gained. Over the Intel iGPU and the M4 Max, the CPU encode saves 17% and 23%, in times not measured on those machines. The times compare these setups, concurrency included, not the encoders alone (see below).

One episode is one data point: the size gap depends on the content, on the encoder settings (15% with NVENC's adaptive quantization on, which sptenc turns off; VA-API runs at ffmpeg's settings, the driver's own quality level included, as does VideoToolbox but for its keyframe interval and B-frames) and on the score gated (31% gated on the model's original score, AQ on), and the times on the machine and on `-C`. On the RTX 5090's machine, the GPU search was limited by the CPU, which decodes the lossless FFV1 intermediate twice per attempt and computes VMAF, not by the GPU: a smaller CPU would have made it slower, smaller GPUs were not measured.

> **Concurrent segments (`-C`)**: segments are searched one at a time by default. The output is the same whatever the value, only the time it takes changes.
>
> **With a GPU encoder**, the number of encoding engines on the card is not the limit: a worker only feeds the encoder while it encodes and waits for VMAF the rest of the time, and the frames come from the CPU decoding the FFV1 intermediate, as measured above. On the RTX 5090 (three NVENC engines), `-C 6` kept the encoders busy 21 to 26% of the time and the CPU 85%: raise it until the CPU is saturated, the driver's encode session limit being the hard stop (an encode then fails to open its session).
>
> **With VideoToolbox**, raise it as well. sptenc runs the encodes themselves one at a time, since two at once change each other's output (keyframes added, see [BENCHMARKS](BENCHMARKS.md#two-encodes-at-once)), and nothing else: from `-C 2`, one segment encodes while the others count their frames and compute VMAF. On the M4 Max, `-C 2` searched the episode in 46 minutes, `-C 1` in 52, for the same output. This holds within one sptenc run: two runs encoding with VideoToolbox at the same time would disturb each other, run them one after the other. [`cmd/concurrency-check`](cmd/concurrency-check), a program apart from sptenc, runs that test on your machine for any encoder (`go run ./cmd/concurrency-check -encoder hevc_videotoolbox`, from the sources), and says when the result contradicts what sptenc assumes, which is worth reporting.
>
> **With a CPU encoder**, a single encode already uses every thread of the machine, but does not keep a many-core CPU fully busy: on a 16 cores / 32 threads CPU, `libx265` at 1080p encoded 26% more frames per second with 2 concurrent segments (measured with VMAF v0 on the CPU). Expect less with fewer cores or bigger pictures (encodes alone, 2 at a time: +45% at 1080p, +21% at 2160p; see [BENCHMARKS](BENCHMARKS.md#concurrent-segments-with-a-cpu-encoder)), mind the memory with 4K content, and measure on your machine.
>
> Segments started together can not learn from each other, so a few more attempts are needed at the beginning of a run: a cost only visible on short inputs.

### GPU selection flags

When using a GPU encoder, you can target a specific device:

| Flag | Default | Used with |
|---|---|---|
| `--nvidia-gpu-index` | `0` | `hevc_nvenc`, `av1_nvenc` |
| `--vaapi-renderer-path` | `/dev/dri/renderD128` | `hevc_vaapi`, `av1_vaapi` |
| `--d3d12va-gpu-index` | `0` | `hevc_d3d12va` |

> These flags select the GPU device for **encoding**, and for **decoding** as well (see below).

### Hardware decoding

Decoding is hardware accelerated whenever sptenc knows it can be: a hardware encoder decodes with its own GPU. With a CPU encoder, or with `master`, `split` and `vmaf`, ask for it with `--nvdec`, `--vaapi-dec`, `--d3d12va-dec` or `--videotoolbox-dec`; the device flags above apply to them. A decode flag contradicting the hardware encoder is refused. The same decoder serves the inputs of VMAF, which itself runs on the CPU. The lossless FFV1 intermediate has no hardware decoder: the CPU always decodes it.

- **Same pixels from H.264, HEVC, VP8, VP9, AV1 and VC-1 sources**, so the same output file: NVDEC decoded each of them to the very frames of ffmpeg's software decode (HEVC, VP9 and AV1 in 8 and 10 bits; see [BENCHMARKS](BENCHMARKS.md#hardware-decoding-against-the-software-decode)), and the specifications of all but VC-1 define the decoded pixels exactly. AV1's film grain is the one exception its specification allows: a decoder may synthesize a grain that only looks the same (NVDEC's matched the software decode's).
- **MPEG-1, MPEG-2, MPEG-4 Part 2 and MJPEG sources are always decoded by the CPU** (DVDs, older captures), whatever the encoder and the flags. Their decoded pixels depend on the inverse DCT of the decoder, whose error the MPEG-1, MPEG-2 and JPEG standards only bound: NVDEC's frames differed from ffmpeg's on every frame of a test clip of each (PSNR above 60 dB: see [BENCHMARKS](BENCHMARKS.md#hardware-decoding-against-the-software-decode)), and ffmpeg's own inverse DCTs do not agree either. Invisible, but the master, and the output with it, would not be the one a software decode gives.
- **The same scores.** A hardware decoder hands its pictures back in its own layout (`p010le`, `nv12`), which VMAF does not take: sptenc repacks them into the pixel format of a software decode, which loses nothing, so that every VMAF pass compares what it would with a software decode. Left to ffmpeg, the final VMAF of an 8-bit source compared an 8-bit copy of the encodes (the banding it reported was higher than the encodes had), and the one of a full range 4:4:4 source compared the encodes upsampled to 4:4:4: its scores no longer were the ones of the search.
- **A codec the decoder does not support** falls back to software with a warning, as do the four above. A profile it does not support within a supported codec (H.264 4:4:4 on NVDEC, for instance) is not detected: ffmpeg falls back to software by itself, except with a hardware encoder given a pre-split directory, where segments it can not decode make the encode fail (seen with NVENC).

## Scene Detection

Scene detection splits a video into independent segments, and each segment gets its own QP and its own quality gate. sptenc finds the shot boundaries with TransNetV2, a neural network built into it, and cuts at every one scoring at or above the threshold: there is no minimum segment length and no merge, so that a shot does not share its gate with its neighbours.

### TransNetV2

TransNetV2 is built into sptenc, nothing to install: the network, written in Go, and its weights, embedded in the binary. The weights are TransNetV2's own: its TensorFlow weights, converted by the script of its official PyTorch port and saved by seedvr2x, values unchanged, a conversion made by a third party and not by TransNetV2's authors. The network gives the probabilities of that PyTorch model: within a millionth of PyTorch's, with the same cuts and the same 4-decimal scores, on the synthetic frames of its tests, and the same bits whatever the number of cores. On the frames of two whole real contents, a film and an anime episode, its cuts fell on PyTorch's frames, and its probabilities came within 1.25e-6 of PyTorch's, one of them more than a millionth away; some of them round to other 4 decimals than PyTorch's, 2 on the episode, one of them the score of a cut, and 7 on the film, 3 of them scores of cuts (see [TransNetV2's probabilities against PyTorch's](BENCHMARKS.md#transnetv2s-probabilities-against-pytorchs)).

TransNetV2 is under the MIT License: `sptenc --version` names it with the SHA-256 of the weights, and `sptenc --license` prints its licence after sptenc's. `--license` prints the licences and runs no command, whatever command, flags and arguments follow it, unless the parsing of that command's flags ends the run first: `sptenc --license encode --help` prints `encode`'s help, `sptenc --license --help` the root help, and `sptenc --license encode --nosuchflag`, or a flag given a value it refuses, the usage error of that flag.

The network runs on the CPU, in a child process: for each detection sptenc starts its own executable again, which refuses to run for another version of sptenc or other weights, relays to it the frames ffmpeg decodes and reads its probabilities back, so ffmpeg goes on decoding while the network scores a window. The child runs at the idle priority, as the long runs of ffmpeg do (see [Processes sptenc starts](#processes-sptenc-starts)). A cancel (Ctrl+C) ends the child at once. The child has run on linux/amd64, windows/amd64 and darwin/arm64 (an Apple M4 Max), and on no other platform.

The child computes on one thread per physical core of the machine, never more than the logical CPUs sptenc may use (16 on a CPU of 16 cores and 32 logical CPUs; a process held to both logical CPUs of 4 cores gets 8), not on every logical CPU where a core has two, because ffmpeg decodes the frames beside it: on an AMD Ryzen 9 9950X3D, the episode of the benchmarks decoded by NVDEC, the detection ran 1.23 times as fast so (579.1 frames per second instead of 471.6, the same scenes), where the network alone runs about 10% faster on every logical CPU. Where a core has one logical CPU, one thread per core is every one of them and nothing is given up to the decode. On an Apple M4 Max that count was the fastest of the six measured, from 14 threads down to 4, every lower count slower. That choice was measured on two machines, one source on each (see [TransNetV2's threads](BENCHMARKS.md#transnetv2s-threads)), and the count of cores says nothing of which cores the threads run on. The `GOMAXPROCS` environment variable, when set, gives the network that many threads instead. With `--debug`, a detection shows how many threads the child computed on whenever the child ended with status 0, the detection failing or not; a child that failed by itself, the detection not cancelled, has that line inside the error sptenc prints, with the end of its standard error, `--debug` or not; a child that sptenc killed, by a cancel or a failure of the frames' feed, shows it nowhere.

Its matrix products, nearly all of its work, run in assembly on arm64 (NEON) and on amd64 CPUs that have AVX (AVX-512 on those that have AVX2 and AVX512F, AVX on the others), and in Go on the other architectures and on amd64 CPUs without AVX: all give the same bits. On an Apple M4 Max the NEON assembly made the network 3.7 times as fast, a detection of 3,000 frames running at 322.5 frames per second instead of 86.50 on all cores, and at 36.11 instead of 9.597 on one; on an AMD Ryzen 9 9950X3D under WSL2 the AVX assembly made it 11.8 times as fast on all cores and 15.0 times on one (704.4 frames per second instead of 59.83, and 55.24 instead of 3.671, as the benchmark's clock, 1.42% fast there, gave them), and in a later session the AVX-512 assembly ran 1.09 times as fast as the AVX assembly on all cores and 1.15 times on one (794.3 frames per second instead of 728.8, and 73.16 instead of 63.80), decoding not included (see [TransNetV2's speed](BENCHMARKS.md#transnetv2s-speed)). The AVX-512 figures are those of an AMD Ryzen 9 9950X3D alone: on other CPUs that have AVX-512 the speed of the AVX-512 assembly against the AVX one is not measured, and it may be no faster there, or slower. Where the assembly has run: the NEON kernel on darwin/arm64 and linux/arm64, the AVX-512 kernel on linux/amd64 and windows/amd64, the AVX kernel on linux/amd64 and windows/amd64 (on a CPU that has AVX-512, with AVX512F masked), and on no CPU lacking AVX2; windows/arm64 builds its kernel, not run there. The Go code of an amd64 CPU without AVX has run on a CPU with AVX, AVX2 and AVX512F masked, not on one lacking them.

sptenc says which code computes the network: `sptenc --version` as its third line, and `encode` and `split` before every detection, between `Detecting scenes with threshold at …` and the count of the scenes detected:

- `TransNetV2 runs on its NEON assembly kernel` (arm64), `TransNetV2 runs on its AVX512 assembly kernel` (amd64, a CPU with AVX2 and AVX512F) or `TransNetV2 runs on its AVX assembly kernel` (amd64, a CPU with AVX without both of those): the assembly computes the matrix products.
- `TransNetV2 runs on its Go code, not accelerated: no assembly kernel for <architecture> in this build`: the Go code computes them, on an architecture without a kernel or in a build tagged `transnetv2_nokernels`. It gives the same probabilities, so the same cuts, and is slower by an amount measured on two machines (see above). This is the normal state of sptenc on such a platform.
- `TransNetV2 runs on its Go code, not accelerated: this CPU has no AVX`: the Go code computes them on an amd64 CPU without AVX, the same probabilities, so the same cuts, more slowly. This is the normal state of sptenc on such a CPU.

The line reads which code the network was set to run on when sptenc started: it measures no speed, and the output file does not record it, the cuts being the same either way.

sptenc decodes the source (with the hardware decoder of the run), scales every frame to the 48×27 RGB pictures the model reads and runs the network on them, in windows of 100 frames every 50 as TransNetV2's own inference does, which gives each frame its probability of being the last of its shot. sptenc makes the cuts from them: a boundary on the frame after each run of frames at 0.3 or above, at its highest probability, scored with that probability rounded to 4 decimals. Nothing exists under 0.3: the cuts are made there. An RGB source with unknown primaries still needs `--rgb-matrix`: the detection does not use it, but the master and the final VMAF do.

### The threshold

`--threshold` (`-T`, on `encode` and `split`) keeps the boundaries whose score reaches it: a probability from 0.3 to 1. Its default, 0.3, keeps every cut TransNetV2 finds: recall first, since a missed cut puts two shots under one gate, where one of them can fall under it unseen, while a false cut costs a keyframe and a search, the gate still held on each side. Not measured for sptenc beyond two contents: without a minimum segment length, 0.3 against 0.5 moved the size by −3.9% on a live-action stretch and +0.6% on an anime episode, and in a blind check by eye of a sample of TransNetV2's cuts, 14 of the 19 rows scoring 0.3 to 0.5 were a real shot boundary, against 15 of 19 from 0.5 to 0.7 (see [Scene detectors per shot](BENCHMARKS.md#scene-detectors-per-shot) and [TransNetV2's cuts checked by eye](BENCHMARKS.md#transnetv2s-cuts-checked-by-eye)). A higher threshold keeps fewer cuts, and pools the shots between the cuts it drops in one segment.

`split --list-scenes` prints the scenes a threshold gives (frame, time, duration, score), without writing any file, and under the list the flag keeping its first boundary and the stronger ones: `--threshold 0.6123`. Any listed score works the same way: sptenc compares the threshold with the score rounded to 4 decimals, the one it shows, so the score of a cut keeps it and every cut scoring as much or more. The output of `encode` records the threshold and the SHA-256 of the weights in its [tags](#metadata-tags): the same threshold on the same source cuts it the same way.

`split --master` detects the scenes on the master it is given. TransNetV2 reads the pictures converted to RGB: the master of a limited range 8-bit test clip gave it the very pictures of the source; the master of a full range one did not, and a flat white frame scored 0.9882 there against 1.0000 on the source. Split the source itself to cut where `encode` does.

### Every cut a segment

Every boundary is a segment boundary, whatever the length of the segment it leaves. This gives every shot its own QP and keeps VMAF metrics honest: in a short segment, bad frames have fewer good ones to hide among. A min or low percentile gate catches them; an average gate, harmonic mean included, only when they are many or very bad (see [sptenc thresholds](#sptenc-thresholds)). A segment can be a single frame: a cut right after the first frame of the source, or on its last frame (two cuts inside the source are 2 frames apart at least, the frame ending a run of scores being under 0.3). It is encoded and gated like any other, every statistic of its VMAF being the score of that frame. The final VMAF, over the whole output, can score that frame higher than its own pass did: on a synthetic source, 100 against 93.30 to 96.79 with three encoders, so the final report showed a maximum of 100 (see [Segments of one frame](BENCHMARKS.md#segments-of-one-frame)).

Short segments have their costs:
- **Keyframes.** Every boundary forces one. Without a minimum segment length, the anime episode came out 3.9% (`hevc_videotoolbox`) and 2.2% (`libx265`) smaller than with the 5 s minimum sptenc had, the live-action stretch 3.6% larger than with a 2 s minimum, with 105 keyframes more (see [Scene detectors per shot](BENCHMARKS.md#scene-detectors-per-shot)).
- **Percentiles on few frames.** They collapse onto the worst frames: below 150 frames, p1 is the worst frame; below 30, p5 is. The default profile gates the harmonic mean alone; what a percentile gate means on a segment of a few frames was not studied.
- **Attempts.** More segments take more attempts: on the episode with `libx265`, from 677 with the 5 s minimum to 1,655 without, for a search time that did not grow (2h12m33s, then 2h10m8s), the frames encoded hardly changing (+1.0%).

A higher threshold pools shots: B/P-frames go further, but the segment must bow to its hardest passage, and a short complex passage inside a long easy segment can fail VMAF locally while the segment-wide average still passes. An average gate does not see it, and a percentile gate lets through any passage shorter than its share of the segment (p5 tolerates its worst 5%: 4.5 s of a 90 s segment).

### Why TransNetV2 alone, and every cut

sptenc had a second detector, ffmpeg's `scdet` filter (the default until then), a minimum segment length (5 s by default) merging the shorter segments into their shorter neighbour, and two commands searching the threshold: `thresholds`, previewing the segments of candidate thresholds, and `batchsearch`, encoding several and keeping the smallest passing file. They were removed on 2026-12-03, on these measurements (see [Scene detectors per shot](BENCHMARKS.md#scene-detectors-per-shot) and [TransNetV2's cuts checked by eye](BENCHMARKS.md#transnetv2s-cuts-checked-by-eye)):
- **Shots under the gate, unseen.** A segment holding several shots passes on their pooled score. Taking TransNetV2's cuts at 0.5 as the shots, the time spent in shots scoring under 93 inside segments that all passed was, on an action stretch of a live-action film with `hevc_videotoolbox`, 17.4% with `scdet` at 5 s and 15.4% at 2 s, 11.8% with TransNetV2 at 5 s, 4.4% at 2 s and none without a minimum, each shot its own segment; on an anime episode, 24.4% with `scdet` at 5 s and 14.5% at 2 s, 20.0% with TransNetV2 at 5 s (21.8% with `libx265`), 5.1% at 2 s (5.5%) and 0.9% without a minimum (0%), one shot under 93 by 0.001, from the difference between its segment's own pass and the final one.
- **Cuts `scdet` missed.** A shorter minimum could not bring them back: at 2 s, `scdet` left 14.5% of the episode in shots under 93, TransNetV2 5.1%, for sizes within 0.3% of each other.
- **TransNetV2's cuts, checked by eye.** On a blind sample of the two contents, every sampled cut scoring 0.9 or more is a hard cut (19 of 19); weighted by the size of each score band, 97.5% to 98.7% of the film's cuts scoring 0.5 or more and 92.5% of the episode's are a real shot boundary (93.5% to 94.7% and 92.5% in a second pass, not blind). Of 18 `scdet` markers with no TransNetV2 cut, 7 were labelled a real boundary blind, 1 in the second pass.
- **The smallest file is the wrong judge.** A threshold keeping fewer cuts can give a smaller file by pooling shots under one gate, which is what a search for the smallest passing file rewards. And the threshold barely moved the sizes: compared by size alone on the episode, neither the detector nor TransNetV2's threshold moved the size by more than 0.31%.

What they do not settle: two contents, one of them a stretch chosen because `scdet` does badly there; TransNetV2's own cuts taken as the shots, which favours it, checked by eye on a sample only, by one labeller, on still frames; `scdet` at a single threshold; TransNetV2 run then through its PyTorch port, not the Go network sptenc runs now, which makes the same cuts at 0.3 and at 0.5 on the frames of the whole film and of the episode (see [TransNetV2's probabilities against PyTorch's](BENCHMARKS.md#transnetv2s-probabilities-against-pytorchs)).

The segments are now TransNetV2's shots, as short as they come, and the threshold of an earlier output tagged `scdet` (a score from 0 to 100) means nothing to `--threshold`. **To cut a source another way**, with another detector, a minimum length or cuts of your own, split it yourself and give `encode` the directory of its segments (see [Pre-segmented Input](#pre-segmented-input-optional)).

## Adaptive QP Search

sptenc's per-segment QP search converges on the highest valid QP (smallest file) in three steps, efficiently even on the first run, then checks the banding the encoder added:

1. **Smart start** — The first candidate is the mean QP of the segments already done in this run, seeded with the mean of previous runs (see [below](#persistent-stats-from-previous-runs)): the first segment starts from that seed, whose weight then fades as segments complete. Without any previous run, the seed is the midpoint of the encoder's QP range (e.g. QP 26 for libx265's 0–51 range).
2. **Bracketing** — Steps away from the starting point, one standard deviation further at each encode, to find one valid QP (passes VMAF) and one invalid QP (fails VMAF), closing the search range around the boundary. The standard deviation comes from the same statistics as the mean; without any previous run, it starts at a quarter of the QP range (e.g. 13 for libx265's 0–51 range).
3. **Interpolation** — Once bracketed, **Fritsch-Butland monotone cubic interpolation** forecasts the VMAF of the untested QPs within the range and picks the next one to encode, walking toward the highest valid QP without blind probing. A forecast only chooses the next encode: every QP kept was encoded and measured, and the next higher one encoded and found failing — unless the kept QP is the encoder's highest, which nothing above it can refute.
4. **Banding check** — At the QP found, the banding the encoder added is measured once. When a [CAMBI threshold](#fidelity-and-banding) fails, the QPs below are tried one at a time until one passes both.

This typically takes 3 to 5 encodes per segment, under 4 on average at the default with `hevc_nvenc` on both contents measured and with `libx265` and `hevc_vaapi` on the episode, 4.8 with `hevc_videotoolbox` (see [BENCHMARKS](BENCHMARKS.md#gates-on-the-two-contents) and [Encoders](BENCHMARKS.md#encoders)), where a plain bisection of libx265's 0–51 range takes about 6 whatever the content.

### Persistent stats from previous runs

After each encode job finishes, sptenc stores QP statistics **per encoder, VMAF model and VMAF profile** (i.e. the combination of the encoder, the 1080p or 4K model, the enabled metrics, and their target values), weighted by the number of segments. They are the QPs the VMAF search found, before the [CAMBI gate](#fidelity-and-banding) could lower them: the CAMBI thresholds are not part of the profile. Gating the model's original score (`--vmaf-original`) keeps statistics of its own.

These statistics only seed a search. In the run's own statistics they weigh a single segment, however many files they aggregate, so the file being encoded takes over within a handful of segments: a cache built on other content sets the starting point, it does not hold the search to its mean.

What is at stake is the number of encodes per segment. From a cold cache, the runs measured at the default already averaged under 4 (4.8 with `hevc_videotoolbox`), the run's own statistics doing the learning from the first segments on. A segment takes at least two encodes in the general case, the QP kept and the next one failing (a first candidate already at one end of the encoder's range ends it in one: a passing highest QP, a failing lowest one), so what a warm cache can save is bounded by that: it has not been measured on real content, only simulated on synthetic segments (see [BENCHMARKS](BENCHMARKS.md#the-weight-of-the-caches-seed)).

The cache provides:
- **Mean QP** — a better-informed starting point than the encoder midpoint
- **Standard deviation** — a tuned step size for bracketing, rather than a heuristic fraction of the range

The stats files are **profile-specific**: changing the encoder, the VMAF model (`--vmaf-model`, or a 4K source), any VMAF threshold value or the score gated (`--vmaf-original`) starts a fresh learning curve. The statistics of sptenc v0.1.0 were gathered with the v0 models, whose names are in their file names: later versions only read them again for a run forcing the same v0 model with `--vmaf-model`. `sptenc cache` lists the files with their model and the score they were gathered on, and deletes them by index. One kind of file is out of its reach: a cache file written for a threshold of `NaN`, which sptenc v0.1.0 and the v0.2.0 development builds wrote while they still accepted a threshold that is not a number, their range check letting it through. Such a name no longer parses, so `cache list` does not show it and `cache delete` leaves it alone, including without an index, which deletes every entry of that listing. The thresholds are encoded in the file name, so `NaN` cannot be read in it either: the file is the `qphistory_*.json` of the cache directory that `cache list` does not show, to be deleted by hand, or the directory emptied.

### Cache isolation with profiles

Because a given VMAF target can require very different QP distributions depending on the source (e.g. clean animation vs. grainy film), mixing them into the same cache effectively poisons it. Use `--cache-profile <name>` (e.g. `pixar_animation`, `grainy_90s`) to keep these histories separate. Without a profile, all runs with the same encoder, VMAF model, gated score and VMAF profile share the same cache.

| Flag | Short | Default | Description |
|---|---|---|---|
| `--stats-cache-dir` | `-s` | OS cache dir (`~/.cache/sptenc` or equivalent) | Directory where QP statistics are stored |
| `--cache-profile` | `-c` | *(none)* | Isolate cache history between content types |

## Output

The output is always Matroska (`.mkv`) because it is the most permissive container for stream copy.

Every stream of the source other than video that Matroska can hold (audio, subtitles, attachments) is copied into the output; the video keeps the place it had against them: a source whose video starts after its audio keeps that gap. Its data streams, which Matroska can not hold (the timecode track of a MOV or an MP4 file, the data streams of an MPEG-TS file), are left out, on a line naming them before the remux runs. Subtitles in a codec Matroska can not hold are converted to SubRip where that keeps their text, their cues kept to the millisecond with their language and title, and left out otherwise, each on a line naming them before the remux runs: the timed text of an MP4 or a MOV file (`mov_text`) and the EIA-608 closed captions of a MOV file's track are converted (the styling of timed text, which SubRip has no place for, is not kept), TTML subtitles of an MP4 file and DVB teletext, which ffmpeg can not decode, are left out. A remux that fails leaves no output file. Its cover images, which ffmpeg reads as video streams of one picture and would write back as video tracks, moving every stream of the output, are added to it afterwards as attachments, with mkvpropedit, each with the file name, the MIME type and the description the source declares; a cover of an MP4 file declares none, and is named `cover.jpg`, `cover.png` or `cover.bmp` after its format (`cover_2.jpg` for a second one, and so on). They come after the source's other attachments, whatever their order in the source. A cover that can not be added is a warning naming it, and the run goes on. The same holds for the `remux` command, which needs mkvpropedit only when the original holds covers; it copies them into a temporary directory of its `--tmp-dir`, removed once they are added, and kept, the run saying where, with `--debug` or when a cover was not added (not when the run is interrupted, which leaves no output file either); a `--tmp-dir` that does not exist is refused before anything is written. When every audio track is 16 or 24-bit little-endian PCM (`pcm_s16le`, `pcm_s24le`, as in MKV remuxes of Blu-ray discs), they are losslessly compressed to FLAC; otherwise audio is copied as is. Those PCM tracks and the subtitles converted to SubRip aside, sptenc decodes the video alone: a track ffmpeg can not decode is copied like the others.

**For small files, shrinking the audio is up to you.** The lossless tracks of a Blu-ray remux can outweigh a video encoded with the [small files profile](#recommended-values). Dropping the tracks you do not need and keeping the lossy core of the others re-encodes nothing. Do it on sptenc's output with mkvmerge, which comes with MKVToolNix: it keeps sptenc's tags and rewrites the statistics of the tracks.
- **DTS-HD**: `--reduce-to-core` keeps its DTS core (ffmpeg's `dca_core` bitstream filter does the same).
- **TrueHD**: unlike DTS-HD, it carries no lossy core in its own stream. The AC-3 core some TrueHD sources embed is a separate stream, which remuxing tools list as a track of its own (MakeMKV and mkvmerge do): a remux holds it if whoever made it kept it, `mkvmerge -i` lists the tracks of a file. Keep that AC-3 track if the remux has one, and drop the TrueHD. If it has none, nothing extracts one from the TrueHD: only re-encoding gives a lossy track. ffmpeg's `truehd_core` bitstream filter is something else: it keeps the TrueHD, without its Atmos data.

Re-encoding the audio is the step beyond, and its quality is nothing sptenc measures.

At the end, the whole output is scored against its source: every statistic of the gated score (fidelity, or the original score with `--vmaf-original`) and the harmonic mean of the other one, with a model that has a banding feature, and the banding when the [CAMBI gate](#fidelity-and-banding) is on: added by the encoder (mean and worst frame), in the source and in the encode (means). They are printed and written in the [tags](#metadata-tags).

The output declares the color metadata of the encoded video, whose pictures it holds, the original file giving its other streams: the color range (`color_range`), the matrix (`colorspace`), the transfer (`color_trc`) and the primaries (`color_primaries`). The original file's video gives only what the encoded video does not declare, and what it gives is said, one line per property, for a pre-split directory and for `remux`. The encodes of a file keep the transfer and primaries of the source, so its output declares the source's, and the end of the run warns if it does not. The segments of a pre-split directory may have been converted by an upscaler, and their output declares their own, not the original file's (see [HDR sources](#hdr-sources) for segments declaring none). The `remux` command declares the same way, whatever new video it is given. A full range ("PC") source comes out in limited range ("TV"), converted when the master is written (see [Base ffmpeg encode options](#base-ffmpeg-encode-options)), and an RGB source with the matrix it was converted to YUV with (see [RGB sources](#rgb-sources)). Tested with libx265, hevc_nvenc, libsvtav1 and av1_nvenc, on 8-bit and 10-bit full range sources and on a 16-bit RGB one; that the encodes keep the transfer and primaries of their input, with the same four encoders, run with plain ffmpeg command lines, on a clip declaring SMPTE 170M's. The output of a PQ source also carries its static metadata, the mastering display and the content light level, which the end of the run checks in its container and in the bitstream of every keyframe, and none of its Dolby Vision or HDR10+ metadata (see [HDR sources](#hdr-sources)).

**The `concat` command writes the video of the files it is given and nothing else, and they must all declare the same video.** Their packets are copied as they are, into one video track that carries one value of each property, the first file's, the concat demuxer taking the output's streams from its first input. So every file must hold a video stream, hold it at the same index among its streams as the first file's (the demuxer matches the streams of its files by index), declare the same video codec, picture size, pixel format, color range, matrix, primaries and transfer as the first one, and be at the same frame rate, and none may be interlaced; files declaring PQ must also declare the same mastering display, content light level and Dolby Vision configuration record, as each decodes (see [HDR sources](#hdr-sources)). A file that disagrees is refused before anything is written; each comparison with the first file names both files and what each of them declares. Left alone, all of those differences but two merged with status 0 and no warning line (only a file holding no video stream, and a frame rate that is not the original's when `--original-file` is given, were refused): the odd file lost its declaration simply (the color range, the matrix, the primaries, the transfer, the field order: the same pictures read another way), its pictures (the picture size, the pixel format) or every one of its packets (the codec), and a file whose video sat at another index had its other stream poured into the output's video track and its video left out (see [BENCHMARKS](BENCHMARKS.md#files-of-a-concat-differing-in-a-property)). A refusal, not a conversion: a stream copy converts nothing, so there is no right output to make of files that differ, and the command that converts is `encode`. Only what each file declares is read and nothing is decoded: a file whose pictures do not match its declarations, a property changing inside a file, and two files whose parameter sets disagree are not detected. Take the audio of the result from the original media file with `remux`, after the merge: this command writes video alone.

You specify the output path explicitly as the final positional argument for file-producing commands (`encode`, `remux`, `master`, `concat`). Directory-producing commands (`split`) take an output directory in the same way.

### Metadata tags

The output file contains the following metadata tags on the video stream:

- `sptenc_url` and `sptenc_version` — tool provenance
- `sptenc_encoder` and `sptenc_encoder_preset` — encoder used, and its preset for the encoders that have one (`libx265`, NVENC, `libsvtav1`)
- `sptenc_segments_count` — number of segments
- `sptenc_scene_detector` — the scene detector the segments were cut with: `transnetv2` (outputs of earlier versions may say `scdet`, the other detector sptenc had, on a scale of 0 to 100, and carry `sptenc_scene_min_segment_length`, the minimum segment length sptenc then applied, and `sptenc_scene_detector_version`)
- `sptenc_scene_threshold` — the threshold given to `encode`, which reproduces the cuts with `encode -T`
- `sptenc_scene_detector_model_sha256` — the SHA-256 of the weights that detected the scenes (the version of sptenc tells the rest)
- `sptenc_stats_min_qp`, `sptenc_stats_max_qp`, `sptenc_stats_weighted_qp` — QP statistics
- `sptenc_vmaf_model` — VMAF model used, an HDR one for a PQ source (see [HDR sources](#hdr-sources))
- `sptenc_vmaf_score` — the score the VMAF thresholds gated: `fidelity`, or `original` with `--vmaf-original` (omitted with a model without banding feature, whose score is both)
- `sptenc_vmaf_conf_*` — all enabled VMAF threshold values
- `sptenc_vmaf_result_*` — final scores of the gated score (min, p1, p5, p10, p25, median, hmean, mean, max)
- `sptenc_vmaf_original_result_hmean` — final harmonic mean of the original score when fidelity was gated (`sptenc_vmaf_fidelity_result_hmean` the other way around)
- `sptenc_best_effort_segments` — number of segments that stopped at minimum QP without reaching the target VMAF profile (omitted if zero)
- `sptenc_cambi_conf_mean`, `sptenc_cambi_conf_max` — the enabled CAMBI thresholds
- `sptenc_cambi_result_added_mean`, `sptenc_cambi_result_added_max` — the banding the encoder added over the whole file (mean, worst frame)
- `sptenc_cambi_result_source_mean`, `sptenc_cambi_result_encode_mean` — the banding of the source and of the encode (means)
- `sptenc_cambi_lowered_segments` — number of segments whose QP the CAMBI gate lowered (omitted if zero)
- `sptenc_cambi_best_effort_segments` — number of segments where no QP met the CAMBI thresholds (omitted if zero)
- `sptenc_cambi_eotf` — `pq` when the banding was read with PQ's transfer, on a PQ source (omitted otherwise: CAMBI's default, the transfer of SDR pictures, rates the same pictures otherwise)
- `sptenc_hdr_dynamic_metadata_dropped` — the dynamic metadata of a PQ source the output does not carry: `Dolby Vision`, `HDR10+`, or both, as `Dolby Vision, HDR10+` (omitted when there were none)

The scene tags are written when sptenc detected the scenes, on a file given to `encode`; a pre-split directory gets none, nothing was detected. The CAMBI tags are written when the gate is on, `sptenc_cambi_eotf` with them. An SDR source gets no tag it did not get before the HDR models.

## Base ffmpeg encode options

These are the options sptenc passes to ffmpeg. They are fixed, not defaults: the QP is the only dial, so that the search, its statistics and the [QP cache](#persistent-stats-from-previous-runs) work the same way on every run, and what you tune is the **VMAF thresholds** and the **scene detection**, not encoder minutiae. If you need full control over every ffmpeg flag, ffmpeg itself is the right tool.

They aim at **a VMAF target met by every segment, at the smallest file size**, with one compromise: the search encodes every segment several times, so `libx265` runs at preset `slow` and `libsvtav1` at preset 3, not at their slowest settings. NVENC runs at its best preset, `p7`, the VA-API, D3D12VA and VideoToolbox encoders at ffmpeg's default settings, but for VideoToolbox's keyframe interval and B-frames (see [its options](#hevc)). NVENC runs with a lookahead of 32 frames, with which the driver turns B frames into P frames: ffmpeg codes NVENC's B frames above the QP given, so at the same QP the encode with the lookahead came out the same size or larger and scored higher, and the search ended at a higher or equal QP. Which file is smaller at the default gates differed between the two sets measured: without the lookahead the outputs came out 1.7% to 11.8% larger on live-action PQ excerpts, scored with an HDR model, and 0.3% to 3% smaller on animated SDR ones, scored with the v1 models (see [BENCHMARKS](BENCHMARKS.md#nvenc-lookahead)). Whether the content, the dynamic range or the model makes that difference is not known, and no live-action SDR source was measured. A PQ source is encoded without the lookahead: `hevc_nvenc` given one wrote the static metadata of a PQ source as zeros on the keyframes its driver encoded at the end of a segment, through what looks like a defect of ffmpeg's NVENC wrapper, and it keeps them without (see [HDR sources](#hdr-sources)). A PQ source can come out larger for it: the live-action excerpts above are PQ, 1.7% to 11.8% larger without the lookahead. NVENC's adaptive quantization is off: under constant QP it gives flat and static areas extra bits by NVIDIA's model of what the eye sees, which the VMAF gate does not reward. Turning it off made the outputs of the two contents measured 12% and 30% smaller at the default, with more banding added, still under the CAMBI gate, which measures it on every segment and lowers the QP only where it exceeds its threshold (see [BENCHMARKS](BENCHMARKS.md#nvenc-adaptive-quantization)).

> **10-bit output is mandatory.** Every encoder gets 10-bit 4:2:0 frames (`main10` for HEVC, `main` for AV1 which includes 10-bit): `yuv420p10le` for the CPU encoders, and `p010` for the hardware ones, the layout their APIs require (the same samples, with the chroma planes interleaved and the values stored in the high bits). Repacking one into the other is lossless: checked frame by frame for the CUDA and software conversions sptenc uses (VA-API converts on the GPU, not checked). 10-bit greatly reduces banding and improves compression efficiency at low bitrates — it is the modern baseline for quality encoding.
>
> The lossless FFV1 master is already stored as `yuv420p10le`. From a limited range ("TV") 8-bit or 10-bit 4:2:0 source, by far the most common kind, it holds every sample of the source without loss (8-bit values are shifted to 10 bits, exactly). Other sources are converted at that step, as the final encode would require anyway: 4:2:2 and 4:4:4 ones get their chroma subsampled (luma stays exact, and VMAF compares the encodes with this master: the chroma resolution lost here is not something it can see; the chroma of a 4:4:4 source is sited on the left, where HEVC decoders expect it when a stream does not say, and which AV1 can declare), sources deeper than 10 bits are reduced to 10 bits, and full range ("PC") sources are converted to limited range: without loss from 8 bits (each 8-bit level gets a 10-bit level of its own), with a slight loss from 10 bits (the 1024 luma levels of the source share the 877 of the limited range). RGB sources are converted to YUV, with a matrix (see [RGB sources](#rgb-sources)).

Under the hood, here are the base options used by sptenc. `X` is the QP value being tested for the current segment.

### HEVC

**libx265**
```bash
ffmpeg [...] -c:v 'libx265' -profile:v 'main10' -preset 'slow' -qp 'X' [...]
```

**hevc_nvenc**
```bash
ffmpeg [...] -c:v 'hevc_nvenc' -profile:v 'main10' -preset 'p7' -tune 'hq' -rc 'constqp' -qp 'X' -spatial-aq 0 -temporal-aq 0 -rc-lookahead 32 [...]
```

`-rc-lookahead 32` is left out for a PQ source (see [Base ffmpeg encode options](#base-ffmpeg-encode-options)).

**hevc_vaapi**
```bash
ffmpeg [...] -c:v 'hevc_vaapi' -profile:v 'main10' -rc_mode 'CQP' -qp 'X' [...]
```

**hevc_d3d12va**
```bash
ffmpeg [...] -c:v 'hevc_d3d12va' -profile:v 'main10' -rc_mode 'CQP' -qp 'X' [...]
```

**hevc_videotoolbox**
```bash
ffmpeg [...] -c:v 'hevc_videotoolbox' -profile:v 'main10' -q:v '101-X' -g 250 -bf 1 -bsf:v 'dump_extra' [...]
```

sptenc drives VideoToolbox's quality setting, from 1 (worst) to 100 (best), inverted so that the search sees a QP-like scale (X from 1 to 100, higher meaning smaller and worse). For HEVC, VideoToolbox turns each value into a fixed HEVC QP, the quantizer written in the stream, the same on every frame (Apple's documentation: "for some formats, this property will direct encoder to use a fixed quantization parameter"). Its steps are uneven: neighbouring values of sptenc's scale can make the very same encode, and some HEVC QPs are never reached, so the search tends to end further above its gate than with the other encoders (see [BENCHMARKS](BENCHMARKS.md#a-constant-qp-in-uneven-steps)). `-g 250` allows up to 250 frames between keyframes, `libx265`'s default maximum: without it, ffmpeg gives this encoder a keyframe every 12 frames, a generic default its VideoToolbox wrapper passes on. `-bf 1` allows B-frames, which VideoToolbox uses by default and ffmpeg turns off with its generic default of 0 (the wrapper only reads whether the value is 0, not a number of B-frames). Each made the episode 17% smaller than without it (see [BENCHMARKS](BENCHMARKS.md#keyframe-interval-and-b-frames)). `dump_extra` repeats the parameter sets before every keyframe: this encoder writes the quality into them, and without it the segments put back together would be decoded with the parameters of the first one.

### AV1

**libsvtav1**
```bash
ffmpeg [...] -c:v 'libsvtav1' -preset '3' -qp 'X' [...]
```

**av1_nvenc**
```bash
ffmpeg [...] -c:v 'av1_nvenc' -preset 'p7' -tune 'hq' -rc 'constqp' -qp 'X' -spatial-aq 0 -temporal-aq 0 -rc-lookahead 32 [...]
```

`-rc-lookahead 32` is left out for a PQ source, as with `hevc_nvenc`.

**av1_vaapi**
```bash
ffmpeg [...] -c:v 'av1_vaapi' -profile:v 'main' -rc_mode 'CQP' -global_quality 'X' [...]
```

## Installation details

Where the binaries are looked for:

| Binary | Linux / macOS | Windows | Override (global flag) |
|---|---|---|---|
| `ffmpeg` | `PATH` | `PATH` | `--ffmpeg-path` |
| `ffprobe` | `PATH` | `PATH` | `--ffprobe-path` |
| `mkvpropedit` | `PATH` | `PATH`, else `C:\Program Files\MKVToolNix\mkvpropedit.exe` | `--mkvpropedit-path` |

Example: `sptenc --ffmpeg-path /opt/ffmpeg/bin/ffmpeg encode [...]`. A path given with a flag is run as it is, with no fallback. MKVToolNix's Windows installer puts its programs in `C:\Program Files\MKVToolNix` without adding that directory to the `PATH`, hence the second place. Nothing is run from the current directory: on Windows an `ffmpeg.exe` found there is refused, `cannot run executable found relative to current directory`, even when the `PATH` holds another ffmpeg, and sptenc says what to do: give it by its path, `--ffmpeg-path .\ffmpeg.exe`, to run it, or run sptenc from another directory to run the `PATH`'s (sptenc v0.1.0 looked for `.\ffmpeg.exe` and `.\ffprobe.exe` there). Run `sptenc check` to verify everything is found and usable.

## Compared to other approaches

### How does it compare to Av1an?

[Av1an](https://github.com/rust-av/Av1an) is the reference tool for scene based chunked encoding, and its Target Quality mode looks like what sptenc does: find, for each scene, the encoder setting reaching a metric score. If you know Av1an, this is the question you have. Both tools overlap, they do not aim at the same thing. As of Av1an's sources in September 2026 (commit `6487fa5`; its documentation site still describes some older options):

| | Av1an (Target Quality) | sptenc |
|---|---|---|
| Purpose | Encode faster by running several encoder processes in parallel; Target Quality is one of its modes | Enforce a quality floor on every scene, the encoder setting the time and the size; segments are searched in parallel too (`-C`) |
| What is promised for a scene | A score to aim at: a window around the target (±1% of a single value, or a range you give), searched with a limited number of probes (4 by default). The highest quantizer landing in the window is kept, or the probe closest to the target when none does | A floor: no limit on attempts, a segment is only accepted once it passes, or is flagged as best effort when even the lowest QP of the encoder can not pass |
| What is measured | Probes, scored on every frame and at 1920×1080 by default (`--probing-rate`, `--probe-res`, `--vmaf-res`). By default they are encoded with Av1an's own fast settings, and the chunk is then encoded again with yours, without being measured. With `--probe-video-params copy` (and no frame sampling, filter nor proxy), the probe kept is the chunk itself | The segments ending up in the output file, always, at their own resolution |
| Quality gate | One statistic of one metric (mean, harmonic mean, a percentile, minimum...), the 1st percentile of VMAF by default | Any combination of 8 statistics of VMAF, all having to pass, then the banding the encoder added (its mean, and its worst frame if asked) |
| Metrics | VMAF (a chroma-weighted variant included), SSIMULACRA2, Butteraugli, XPSNR | VMAF: the v1 models by default (luma and part of the color defects, see [what VMAF sees](#what-vmaf-sees-and-what-it-does-not)), without their banding term, and its banding feature, CAMBI, for the banding the encoder added (see [Fidelity and banding](#fidelity-and-banding)); the v0 models or any other model libvmaf knows when forced (see [Models](#models)) |
| Dial | The encoder's own quality setting: CRF (x264, x265, SVT-AV1), CQ level (aomenc, vpxenc), quantizer (rav1e) | Constant QP (see [why](#why-qp-instead-of-crf)) |
| Encoders | aomenc, SVT-AV1, rav1e, vpxenc, x264, x265 (their command line tools), with your own parameters | libx265, SVT-AV1 and hardware encoders (NVENC, VAAPI, D3D12VA, VideoToolbox) through ffmpeg, with fixed opinionated parameters |
| GPU | Decoding (DGDecNV), SSIMULACRA2 and Butteraugli (Vapoursynth-HIP) | Encoding and decoding |
| Scene cuts | av-scenechange, cuts 24 frames apart at least, scenes longer than 10 s split further (defaults). Frame exact chunks piped from a VapourSynth source plugin, no intermediate file; without one, keyframe cuts into intermediate files (`hybrid`, can lose frames with open GOPs) or `select`, exact but decoding the whole source for every chunk | TransNetV2 built in, a boundary at every shot boundary it finds at or above the threshold, no minimum length, no maximum length (see [why](#why-transnetv2-alone-and-every-cut)); frame exact cuts of a lossless intermediate (large: see [disk space](#disk-space)) |
| Verification | Frame count of every chunk; optional VMAF plot of the result | Frame counts of every encode, before it is measured, and of the final file, final VMAF of the whole file embedded in its tags |
| Learning | None: every chunk starts its search from the middle of the quantizer range | QP statistics of the previous segments and encodes, to start the next searches closer |
| Interrupted run | Can be resumed | Starts over |
| Requirements | FFmpeg, VapourSynth (and a source plugin for frame exact chunks), the encoders' command line tools | ffmpeg (with libvmaf 3.2.0 or newer), ffprobe and mkvpropedit |

In short: choose Av1an to encode fast and well, with the encoder, the parameters and the metric of your choice, metrics seeing color (SSIMULACRA2, Butteraugli, XPSNR) included. Choose sptenc when the point is not to get close to a score but to never get under it, with several statistics at once, hardware encoders included, and to have the result written in the file.

### Why QP instead of CRF?

sptenc controls quality with **QP (Quantization Parameter)** in **CQP (Constant QP)** mode, not CRF.

This is not because CRF could not be searched: for a given segment, both dials are deterministic (same value, same file) and monotonic in practice (VMAF goes down as the value goes up: fidelity never rose with the QP on 20 real segments; the model's original score did on banded ones, see [Fidelity and banding](#fidelity-and-banding), and fidelity itself on smooth synthetic gradients costing a few hundred bytes per frame), which is all the interpolation search needs to converge in a few attempts. The reasons are elsewhere:

- **One dial for every encoder.** CRF is a software encoder concept. Hardware encoders expose a constant quantizer, or their own flavor of quality target, not CRF. With QP, the same search and the same statistics apply to every supported encoder.
- **No rate control competing with the search.** CRF is a rate control: the encoder moves bits between frames and blocks following its own perceptual model (adaptive quantization, cu-tree), which is not VMAF. sptenc already has something deciding where quality must vary, against the metric you chose: the scene splitter, then the search of each segment. A segment being cut on shot boundaries (every one the detector finds), its content is mostly homogeneous: there is not much left for a rate control to adapt to. Netflix's [Dynamic Optimizer](https://netflixtechblog.com/dynamic-optimizer-a-perceptual-video-encoding-optimization-framework-e19f1e3a277f) article makes the same point: *"Within a homogeneous set of frames, such as those that belong to the same shot, there is much less need to use rate-control, since very simple coding schemes, such as the fixed-quantization parameter ("fixed QP") mode, supported by virtually all existing video encoders, offers a very consistent video quality, with almost minimal bitrate variation."*

What happens around that base QP depends on the encoder. `libx265` turns adaptive quantization and cu-tree off by itself in constant QP mode, whatever is asked: the QP requested is the QP applied, frame type offsets aside. `libsvtav1` has its adaptive quantization off as well: ffmpeg's `-qp` sets its `aq-mode` to 0. NVENC encoders would honor their spatial and temporal adaptive quantization under `constqp`, the QP requested becoming a base the driver modulates per block: sptenc turns it off, and gives them a lookahead, but for a PQ source (see [Base ffmpeg encode options](#base-ffmpeg-encode-options)). VideoToolbox is driven through its quality setting, which its HEVC encoder turns into a constant QP, the same on every frame and without per-block changes, in coarser steps (see [its options](#hevc)). In every case these settings are **identical for every tested QP**, only the base QP moves, so the comparison between candidates remains stable.

Whether CRF would give a smaller or a bigger file at the same VMAF score depends on the content and is not something sptenc relies on. The guarantee does not come from the dial anyway: it comes from measuring every segment after it has been encoded, and encoding it again when it fails.
