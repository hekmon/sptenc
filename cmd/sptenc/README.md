# cmd/sptenc: the commands

Why the commands of sptenc do what they do, for who changes them. How to use them is in [MANUAL.md](../../MANUAL.md) and in their `--help`.

1. [The order of an encode](#the-order-of-an-encode)
2. [Where the programs are looked for](#where-the-programs-are-looked-for)
3. [Stops and failures](#stops-and-failures)
4. [Constant frame rate only](#constant-frame-rate-only)
5. [Pre-split directories](#pre-split-directories)
6. [The concat command](#the-concat-command)
7. [HDR sources](#hdr-sources)
8. [The content light level](#the-content-light-level)
9. [Dolby Vision](#dolby-vision)
10. [HDR10+](#hdr10)
11. [Carrying dynamic metadata](#carrying-dynamic-metadata)
12. [The detection's child process](#the-detections-child-process)
13. [The vmaf command](#the-vmaf-command)
14. [The covers of the original](#the-covers-of-the-original)

## The order of an encode

`cmd_encode.go` holds the whole pipeline, in order. **What can refuse a source, or drop something from it, comes as early as it can be known**: a search can take days, and stopping the run before it loses nothing.

| Step | A file | A pre-split directory |
|---|---|---|
| Checks | the source (`checkSourceVideo`), [an odd size](../../ffmpeg/README.md#odd-sizes) the encoder does not keep (`checkEncoderSize`), then [its HDR](#hdr-sources) (`checkHDRSource`) | the odd size, on the first segment, the original file, then every segment (`probePreSplitSegments`), then the two other checks on the first segment |
| VMAF | `setupVMAF`: the model of the run probed, the picture size, whether CAMBI is measured | the same |
| What is lost | the transparency (`warnAlpha`); what is kept of Dolby Vision and HDR10+ (`planDynamicMetadata`); the audio the output can not hold (`warnAudioRefused`) | both metadata said to be dropped; the transparency, by the first segment; the original's audio, as for a file |
| The encoder | two pictures of the size the encodes will have and of the rate of the source encoded by the run's own adapter ([the trial](../../ffmpeg/README.md#the-trial-of-an-encoder), `tryEncoder`): once a run, after every refusal that costs less. `hevc_d3d12va` has [its own](../../ffmpeg/README.md#b-frames-and-the-driver), which sets its B-frames too (`probeD3D12VABFrames`) | the same, at the size its segments are given to the encoder; without FFV1 in ffmpeg, which it needs for nothing else unless they get masters, it goes on untried |
| Pictures | the scenes, detected on the source, then the master written already cut (`createMasterSegments`), which counts the frames and measures [the light level](#the-content-light-level) | the light level measured, the frames counted against the original's (`checkSegmentsFrames`), a master for each segment that is converted (`writeSegmentsMasters`, see [which](#the-segments-sptenc-converts)) |

The size of the pictures is, everywhere here, the one they are [decoded to](../../ffmpeg/README.md#the-size-of-the-pictures).

`check` tries no encoder: it lists those of ffmpeg, and which of them a run would take, at which size, is not known there.

Then, for both:

1. the search and the merge of the encodes (`processSegments`);
2. the merge of the source segments (a directory), the frames of both sides counted, the final VMAF;
3. the dynamic metadata put into the merged encodes (`carryDynamicMetadata`);
4. the remux with the original file, then [its covers](#the-covers-of-the-original), then the statistics tags;
5. the checks of the output: its frames (a directory, `checkOutputFrames`), its colours, in its track and in its bitstream (`verifyColorMetadata`), its HDR static metadata (`verifyHDRMetadata`). They warn, the output being written.

The scenes are detected on the source and never on a master made from it: [the master](../../ffmpeg/README.md#the-master) of a full range source does not hold its pictures. `split --master` detects on the master it is given, having nothing else.

The search prints one line per finished segment: its QP, the QP of the VMAF search and the walk when CAMBI lowered it, and a warning naming the threshold given up when no QP passed.

## Where the programs are looked for

- **ffmpeg, ffprobe and mkvpropedit are bare names looked up in the `PATH`**, on every platform (os/exec adds `.exe` on Windows). `--ffmpeg-path`, `--ffprobe-path` and `--mkvpropedit-path` give another path, run as it is.
- **There is no fallback behind a path the user gave.**
- **On Windows, mkvpropedit has a second place**: where MKVToolNix's installer puts it (`mkvtoolnix.InstallerMKVPropEdit`), because that installer adds nothing to the `PATH`. The help shows that lookup, not the place found on the machine printing it.
- **mkvmerge and mkvextract follow mkvpropedit**: its directory when its path names one, then the `PATH`, then the installer's. One MKVToolNix is used, and they have no flag of their own (`mkvtoolnix/merge.go`).
- **dovi_tool and hdr10plus_tool** are bare names too, or `--dovi-tool-path` and `--hdr10plus-tool-path`. They are optional: `check` lists them (`checkDynamicMetadataTools`) without changing its status, and an encode lacking one drops what it would have kept.
- **Never the current directory.** os/exec refuses a program it finds there (`exec.ErrDot`), on purpose. On Windows it looks there first, so an `ffmpeg.exe` kept beside the files hides the one of the `PATH`. `withCurrentDirectoryHint` adds what to do to that error, in `check` and in the start-up checks of every command: give its path to the flag, or run sptenc from another directory.

## Stops and failures

**A run stopped by a signal says so, and nothing else.** `Interrupted: ` and the signal on standard error, status 1, the error the stop caused with `--debug` alone (`reportRunEnd`). The errors of the children killed are not printed (`printRuntimeError`).

- **A cancellation is told by the context, not by the error** (`countCancelled`). An ffmpeg killed by its context returns the error of the kill, which does not wrap `context.Canceled`, and whose text depends on the platform.
- **No output file is left** (`removeInterruptedOutput`). Before its remux an encode has written none. Once the remux has started, what lies there has no covers or no statistics tags, or is the file of a killed program.

**A run failing by itself keeps its output**, for inspection, with one exception: a remux or a `concat` whose ffmpeg fails removes what it wrote. That file is not one a player can open, and the next run on the same path would be refused for it.

**The temporary directory:**

| | Removed | Kept, and said |
|---|---|---|
| `encode`, `concat`, `vmaf` | at the end of the run; when stopped by a signal; when nothing was written in it, without a word | with `--debug`; when the run fails by itself |
| `remux`, for the covers | the same | with `--debug`; when a cover was not added |

Each command holds its own copy of the block doing it. The empty case matters: most refusals come before anything is written, and `left for inspection` would send the user to look at nothing.

**A sptenc killed without notice** runs no code of its own. What ends its children then, and on which platforms, is in the package doc of `childprocess`. Its temporary directory stays whole, masters included, and on macOS an encode, a VMAF pass or a remux under way runs to its end, the remux leaving an output without the original's covers ([figures](../../BENCHMARKS.md#children-of-a-sptenc-killed-without-notice)). When the job doing it on Windows can not be set up, one line says so and the run goes on.

Limits:

- A run that fails by itself while a signal arrives says `Interrupted:` too: `--debug` shows its error.
- After a cancellation, an encode that `core` could not remove is no longer reported. The directory it lies in is removed all the same.
- A second signal during the cleanup does nothing (read in `os/signal`, not run).
- On Windows, the live progress was run in a console, not in Windows Terminal ([run](../../BENCHMARKS.md#the-live-progress-and-a-stop-in-a-windows-console)).

## Constant frame rate only

The pipeline works on a constant grid: the encoders number the frames at the rate they read, and [the concat](../../ffmpeg/README.md#putting-segments-back-together) rebuilds the timestamps from the frame counts and that rate. A source mixing 24 and 30 fps would come out with its 30 fps parts slowed to 24, and its video no longer as long as its audio. **VMAF would not see it**: it pairs the frames by their order, and none is dropped.

A source is checked twice:

1. **At the start**, on the rates it declares (`checkSourceVideo`). A Matroska file declares one rate whether it holds one or not, so this check says nothing of it.
2. **Before its master is written**, on its frames, all counted by then (`countMasterFrames`): each must last as long as the others, then all of them as long as the declared rate says, within half a frame (`checkDeclaredFrameRate`). The bound, and the reading of a Matroska rate as the usual one it stands for, are explained at `declaredRateDrift` and `matroskaStoredRate` ([figures](../../BENCHMARKS.md#a-declared-frame-rate-against-the-frames-own)).

**The segments of a pre-split directory get the first check only, on the first one.** The others are compared with it, which says that two files declare the same rate and not that one of them is constant. A variable segment goes through, its frames spread evenly in the output (read in the code, not run). It is a mistake of the tool that made it. Rejected:

- **Holding every segment to the declared check.** It refuses sound ones. In MP4 the average rate is rounded to the clock of the track, and the error grows as the file gets shorter; the segments of a directory are short ([figures](../../BENCHMARKS.md#the-average-frame-rate-short-mp4-segments-declare)). In Matroska it sees nothing. Its bound could follow the clock of the track, but that is a rule of its own, still blind in Matroska.
- **Measuring the frames of each segment.** The upscalers these directories come from write a constant rate, and `core` would have to carry the durations for it.

**Two MP4 cuts of a constant source are refused** ([figures](../../BENCHMARKS.md#a-source-cut-between-two-keyframes-at-the-remux)): one whose average rate is wrong because its first packets had no decoding time, by the first check, and one whose edit list starts inside a frame, by the second. The second refusal is right: numbered from a whole first frame, every later one would come early against the audio. The first one costs a sound source. Leaving it to the second check was tried and works, but a variable file is then refused after the detection only; measuring the frames at the start when the declared rates disagree costs one more decode.

**A variable frame rate is a change of design, not a flag.** Each frame's own timestamp would have to go through the encodes and the concat, which both rebuild a grid today.

## Pre-split directories

A directory is what a source becomes when its scenes are cut, or its pictures upscaled, by another tool. Its segments are the source of the encode; `--original-file` gives everything else. `probePreSplitSegments` probes them one by one, and `segmentsPacketsRefusal` reads their packets.

### Files that go together

Every segment must declare what the first one declares. The checks run in this order, and a directory is refused on the first rule it breaks, the segment named:

1. a video stream, at the same index among its streams;
2. RGB or YUV, the codec, the picture size, the pixel format, the crop and the rotation their containers declare;
3. the colour range, matrix, primaries and transfer; the chroma location, on the axes the pixel format subsamples;
4. for PQ segments, the mastering display, the light level, Dolby Vision and HDR10+; what [refuses a source](#hdr-sources) (side data that can not be read, a Dolby Vision base layer that is not HDR10) refuses any of them;
5. the frame rate, within 1e-4 of the first segment's (`core.SameFrameRate`);
6. progressive pictures, read on every segment along the way;
7. packets that decode alone to what the merge holds of them, then the same [codec headers](#the-concat-command) (`codecHeadersRefusal`).

The last point is read only where the merge of the segments is the reference of the final VMAF, not where sptenc writes masters.

**Why.** The output holds one video track, which declares one value of each. And the reference of the final VMAF is a stream copy of the segments one after the other, which takes the properties of the first:

- a segment of another pixel format or codec header, or holding its video at another index, makes a wrong reference. The run then completes with status 0 and a wrong score in its tags ([pixel format](../../BENCHMARKS.md#pre-split-segments-differing-in-another-property), [index](../../BENCHMARKS.md#pre-split-segments-holding-their-video-at-another-index), [headers](../../BENCHMARKS.md#pre-split-segments-differing-in-their-codec-headers)), or fails after the whole search on a frame count;
- another [picture size](../../BENCHMARKS.md#pre-split-segments-of-different-picture-sizes) gives a corrupt output, or a failure naming no segment;
- another crop gives pictures of two sizes in one output, another rotation pictures shown turned, or a wrong score ([figures](../../BENCHMARKS.md#files-declaring-another-crop-or-rotation));
- another range, matrix or [chroma location](../../BENCHMARKS.md#pre-split-segments-declaring-another-chroma-location) is lost, and its pictures are shown wrong. No score sees a label;
- a segment cut on a keyframe of an open GOP, or between two keyframes, decodes to fewer frames alone than in the merge ([figures](../../BENCHMARKS.md#pre-split-segments-that-do-not-decode-alone-to-what-their-merge-holds)).

**How they are compared.** Two labels of one thing count as equal, as everywhere in the code: `unknown` and `reserved` are not declared, a missing range is limited, but for gray, `smpte170m` and `bt470bg` are one matrix. For the matrix, the primaries, the transfer and the chroma location, "not declared" is a value of its own: what a decoder assumes is not ffmpeg's rule alone. A crop and a rotation are compared by [the pictures ffmpeg makes of them](../../ffmpeg/README.md#the-size-of-the-pictures) (`geometryDifference`), here and by `concat`: a column cropped on the left or on the right of 4:2:0 pictures gives the same ones. Segments that get masters (RGB, 4:4:4, limited range gray) are held to it too, though each is cropped and turned in its own master, before the merge: two crops leaving one size, or a half turn on one segment, would come out right. One rule for every directory is easier to state than an exception for these. A comparison is off when the first segment does not tell its own value.

**Gray segments are compared on [the range their stream and pictures declare](../../ffmpeg/README.md#sources-that-are-converted)**, where "not declared" is a value of its own too: ffmpeg reads such gray as full range. Limited and undeclared segments taken together would come out with two contrasts, and nothing would tell. Reading the undeclared ones as the others is a guess, so the directory is refused and the message says how to declare the range. Segments read alike whose containers declare two ranges are refused too, as other segments are.

**Read on the first segment alone, on purpose**: the VMAF model, the probe of the picture size, the matrix of an RGB conversion. They read only what the comparison holds equal.

**Refused, not converted.** The reference of the final VMAF is the user's own segments, and a directory whose segments differ is a mistake made before sptenc. Rejected:

- **A master for every segment when their formats differ.** It would be right for the pixel formats and the ranges, and spend a master of the whole video ([disk space](../../MANUAL.md#disk-space)) to hide that mistake. It would not change a matrix.
- **A rule on the bit depth alone.** ffprobe gives none for HEVC, and 4:2:2 among 4:2:0 would pass.
- **The index last, or only where the merge is read.** No other comparison means anything for a segment whose video does not reach the merge, and segments ordered in two ways are a mistake whatever comes next.
- **Refusing a segment that decodes to fewer frames than its packets.** A directory ending on a damaged packet completes ([figures](../../BENCHMARKS.md#pre-split-segments-differing-in-their-codec-headers)).
- **One chain shared with `concat`.** What each reads, returns and says to the user differs.

The packets have their own list of rejected ways, in the comment of `probePreSplitSegments`. Two choices are worth knowing: the time bases and the gaps of the segments are not compared, as `concat` does, because this merge is read for its pictures alone, never for its timestamps; and the merge keeps the video alone (`ConcatConfig.VideoOnly`).

### The segments sptenc converts

RGB segments get a master each, and so does every segment of a directory holding a 4:4:4 one, and gray segments in limited range (`writeSegmentsMasters`, its reasons in its comment). Upscaling the segments of a split, which upscalers deliver in RGB, is what these directories are for. The search and the final VMAF then work on the masters. An RGB directory mixing pixel formats is refused all the same.

### Frames compared with the original

The audio of the output is the original's, laid over the frames of the segments: one frame lost by the tool that made them shifts every later picture against its sound, in an output that passes every other check.

- **Before the search** (`checkSegmentsFrames`), the frames of the original and of each segment are counted and compared.
- **After the remux** (`checkOutputFrames`), the frames of the output are compared with both. Different from the segments' is sptenc's own fault; different from the original's is what was said before the search.

At the same rate the counts must be equal. At another one, the durations must agree within half a frame, bound included, in exact fractions ([figures](../../BENCHMARKS.md#frames-converted-to-another-rate)).

The choices:

- **A warning, not a refusal.** The original can be another version of the content, or the segments trimmed on purpose. The warning says by how much the audio is off at the end. A crop or a rotation that the original declares and the segments do not, or the reverse, is a warning for the same reason (`originalGeometryWarning`): the output has the segments' pictures. The masters of `split` hold those of the original already cropped and turned, and give none, but for an FFV1 original whose rotation leaves the size as it was: they are then of its size and its codec, as copies that lost the rotation would be, and the warning says when it does not count.
- **Frames are counted by decoding, never as packets.** A cut can hold packets that decode to nothing.
- **The sum of the segments, not a merge of them.** Each encode must hold the frames of its segment, so the sum is what the output holds.
- **The check of the output never fails the run**: it is written.
- **An original ffprobe can not read is refused at the start**, before a search whose remux would fail on it.
- **`--skip-original-frame-check`** turns both comparisons off. They cost a decode of the original, of every segment and of the output ([figures](../../BENCHMARKS.md#what-a-count-costs)).

Not compared, and said: an original of a variable frame rate, one whose rate can not be read, one holding no video but a cover. Rejected: reusing these counts in the search, which would change `core`; and the same comparison for a file given to `encode`, whose segments sptenc cuts itself.

Limits:

- The comparison says that frames differ, not where, and a frame lost and one added cancel out. At another rate, a whole frame lost can go unseen.
- An original damaged in its middle would give a false warning (not run), and a field-coded one would be compared at the wrong rate (never met).
- An original of a variable frame rate prints `non monotonically increasing dts` lines while it is counted: its count is right.
- `core` numbers the output at the original's rate, but for an original without a video, whose rate can not be read, or at another rate than the segments: the first segment's is then used.
- Segments declaring no colours take the original's, one line saying each. Segments declaring BT.709 with a PQ original are encoded as SDR.
- H.264 segments cut from an intra-refresh stream, which has no keyframe, decode to fewer frames alone than merged: such a run fails after its search ([figures](../../BENCHMARKS.md#pre-split-segments-differing-in-their-codec-headers)).
- Only what a segment declares is compared: a picture size changing inside one is seen by the final VMAF.

## The concat command

`concat` puts files one after the other by a stream copy. Two rules make it:

- **It writes the video of its files and nothing else.** The audio of an output comes from the original file, with the `remux` command. One line says what was not copied.
- **Picture k of a file is frame k after the frames of the files before it**, whatever the timestamps say.

### Files that do not go together

The output has one video track, which declares what the first file declares. A file that differs is **refused, before anything is written, both files named**, since the first one can be the odd one. Merged all the same, such files give a status 0 and wrong colours, corrupt pictures or a video lost, depending on the property ([figures](../../BENCHMARKS.md#files-of-a-concat-differing-in-a-property)).

`concatSameDeclarations` compares each file with the first, in this order: the index of the video stream, the codec, the picture size, the pixel format, the range, the matrix, the primaries, the transfer, [the chroma location](../../BENCHMARKS.md#files-of-a-concat-declaring-another-chroma-location), the HDR metadata of PQ files, the frame rate, the time base. Equivalent labels count as equal, and gray files are compared on the range their stream and pictures declare (`concatGrayDifference`), as for [pre-split directories](#files-that-go-together).

- **The index comes first**: the demuxer matches the streams by index, so a file holding its audio first would have it written as video, and nothing else compared would mean anything.
- **The HDR metadata are what the pictures decode as**: the mastering display and the light level of the first frame, those of the stream where it has none, and the Dolby Vision record. The RPUs and the HDR10+ messages travel with each packet, and are not compared.
- **The time base comes last.** The demuxer counts every later file in the first one's ticks.
- **The original's rate is the reference**, given `--original-file`: it is the second argument of `core.SameFrameRate`, whose tolerance is relative to it ([why it matters](../../BENCHMARKS.md#the-direction-of-the-frame-rate-comparison)). The original gives nothing else: encodes differ from it by nature.

Then the packets are read, and each of these files is refused:

| Refused | Why |
|---|---|
| packets without a timestamp (`concatNoTimestampRefusal`) | ffmpeg's muxer stops on them, once the files before are written |
| a file after the first not starting on a keyframe (`concatCutFileRefusal`), a file without any keyframe | its first packets are decoded against the pictures of the file before |
| packets an MP4 edit list hides after the last picture (`concatHiddenEndRefusal`) | the stream copy writes them, and the pictures come back |
| an edit list of several edits (`ffmpeg.CountVideoPackets`) | each moves the pictures by its own time |
| pictures that are not a frame apart (`concatFirstFrame`) | a picture is missing, or the rate declared is not theirs |
| other codec headers (`codecHeadersRefusal`) | the merge takes the first file's, and later files are decoded with them, unless every keyframe carries sets that decode it |

`codecHeadersRefusal` compares H.264 and HEVC on their parameter sets, lets them differ when every keyframe carries its own or, for H.264, is an IDR picture carrying none before which the demuxer writes the file's, does not read the codecs that hold theirs in the packets (AV1, MPEG-2, ProRes), and compares the others byte for byte ([figures](../../BENCHMARKS.md#files-of-a-concat-differing-in-their-codec-headers)). The keyframes of H.264 are judged as the merge gives them, by the demuxer's filter. What a keyframe carries is compared with its container by the kind and the id of each set, not by content: the scenes of one output can each have theirs. The order of the sets and their place before the slices are asked for too ([why](../../ffmpeg/README.md#putting-segments-back-together)). What it says to do is only what was run.

### Where the frames go

The reasons are in the comments of the functions:

1. **`concatPlaces`** gives each file its place: the demuxer places a file by the earliest start of its streams, so the gap before its first picture is taken off the durations listed. A file that would have to start before the list is refused, with the command that makes copies without a gap.
2. **The timestamps are snapped to a grid** counted from the first file's gap (`ffmpeg.ConcatConfig.FirstFrame`), at one rate for every file (`concatFrameRate`): the original's, or the one they declare. The output declares that rate, not the average of the first file. Without the original, a Matroska rate that only approximates a usual one is said. The decoding times are written 64 frames earlier, so that the muxer moves no picture (`frameGridSnap`).
3. **The merge is read back** (`concatMergeError`). ffmpeg ends with status 0 on a merge whose packets are off; a packet off its frame is an error, and the output is removed.

**Where a file starts is for its pictures to tell.** Do not read it from the file or from its stream again: ffprobe gives a short Matroska video the start of its file.

On about 20,000 merges, none whose packets an earlier placement got right came out wrong or refused ([figures](../../BENCHMARKS.md#files-of-a-concat-holding-packets-before-their-start)).

### Rejected

- **A conversion.** A stream copy converts nothing, and `encode` is what converts.
- **A warning and a merge**, for every property or for the labels alone. It is the silent failure again. No flag turns a refusal off, for the same reason.
- **A rule on the bit depth alone**, as for pre-split directories.
- **Copying the audio when its declarations agree**, which says nothing of the samples; refusing files that hold audio; measuring what a join does to the sound (it never was), for a stream that is no longer written.
- **Naming the odd file alone**: when it is the first, the refusal would point at the second.
- **The snap alone, whatever the gaps**: a cut inside its first picture came half a frame off.
- **Numbering the frames in the snap**: the filter sees the packets in decode order.
- **An inpoint for each file**: the demuxer would seek, and MPEG-2 files lose the time of their first packet.
- **`-ignore_editlist 1`** on MP4 files: it also gives what the cut left out.

### Limits

- Only declarations, headers and timestamps are read. A file whose pictures do not match them is not seen, nor a property changing inside a file.
- A file cut from a stream of open GOPs shows its first pictures right only after the file it was cut from. Telling them apart takes reading the slice headers on both sides of each join, for each codec.
- Refused though sound: an MP4 cut within the last 1.05 ms of a picture (`concatFilePlacementMargin`); a cut of a single picture whose packets the demuxer of ffmpeg 9.0.2 hides; open-GOP HEVC cut by `-ss` before `-i` into Matroska with its audio, whose leading packets, which no decoder shows, share a time in the file; 600000/1001 fps in Matroska, whose milliseconds are too coarse; some files of other codec headers (the comment of `codecHeadersRefusal` lists them).
- Files declaring another rate than their frames follow are merged at the declared one, while no picture is a frame off. MP4 files at 119.88 or 239.76 fps whose time scale does not hold the rate exactly are such files: they declare 120 or 240 fps. Two of 300 frames are merged up to 5 ms off, two of 1,200 are refused ([figures](../../BENCHMARKS.md#files-of-a-concat-holding-packets-before-their-start)). The output declares 120 or 240 fps too, the rate its frames are placed at, and `vmaf` refuses it against the source for a frame rate mismatch. With an `--original-file` declaring the right rate the files are refused, theirs being another. What merges them right is a copy of each into Matroska at the source's rate ([the command](../../MANUAL.md#merging-files-with-concat)).
- An MP4 cut by an input seek shows the pictures its edit list hid before its start, as any stream copy of it into Matroska does.
- Files holding audio in some and not in others are refused with ffmpeg's builds of 2026-12, which give the two kinds other time bases.
- A file holding two videos that are not covers is compared and merged on the first (read, not run).
- VC-1, which Matroska has no identifier for and which can have B-frames, was not run: the file keeps its decoding times alone.

A new property to compare goes in `concatSameDeclarations`, with a run showing what a difference costs. The index stays first.

## HDR sources

`encode` takes a PQ source, a file or a directory, and gates it as an SDR one, on fidelity, with [an HDR model](../../ffmpeg/README.md#vmaf) chosen by its height. It refuses the other HDR sources. `checkHDRSource` decides, right after the first checks of the source and before anything long, in this order:

1. **HLG**: libvmaf's HDR models refuse its pictures.
2. **PQ declaring no primaries, or no matrix** (YUV): an HDR model converts the pictures from what they declare.
3. **HDR side data that can not be read**: the mastering display, the light level or the Dolby Vision record.
4. **Dolby Vision without an HDR10 base layer** (compatibility 0; profile 5, told by its RPU where the file holds no record).
5. **A light level to measure on pictures that can not be read exactly** (see [below](#the-content-light-level)).
6. **An encoder outside `hdrStaticEncoders`.** `libx265`, `hevc_nvenc`, `hevc_vaapi`, `hevc_d3d12va`, `hevc_videotoolbox`, `libsvtav1` and `av1_nvenc` were measured holding the mastering display and the light level in the bitstream of every keyframe ([figures](../../BENCHMARKS.md#static-metadata-through-the-encoders)), those of the hardware ones [written by sptenc](../../ffmpeg/README.md#the-static-metadata-of-the-hardware-encoders). `av1_vaapi` gets the same writing, and none of its files was read: it depends on how an encoder cuts its stream into packets. On a machine that has it, `go test -count=1 -v -run TestHardwareEncodersKeepHDRStaticMetadata ./ffmpeg` reads them: **an encoder it passes on, run and not skipped, joins the list**, and the texts naming the list follow. The encoder functions need no change.
   With `libsvtav1` and `av1_nvenc`, a mastering display declared in part is left out of the output, with a line before anything long (`leaveOutMasteringDisplay`): an AV1 stream has no way to say that the rest is missing, and the zeros `libsvtav1` writes there are primaries at 0,0.
7. **An SDR model forced on it.**

Nothing more is read of an SDR source, and an HDR model forced on it is refused. A forced model sptenc does not know is told apart by libvmaf itself (`vmafModelIsHDR`), not by its name: only libvmaf knows which pictures a model takes. An ffmpeg that can not run the HDR models is refused with what it lacks.

**What the output carries:**

- **The mastering display and the light level**, which ffmpeg passes from the source to `libx265` and `libsvtav1`, and sptenc writes in the encodes of the hardware encoders. A mastering display is never invented.
- **Dolby Vision and HDR10+** where they [can be kept](#carrying-dynamic-metadata). Where not, the output is HDR10: one warning names what is dropped, the enhancement layer too when the source declares one, and the tag `sptenc_hdr_dynamic_metadata_dropped` names Dolby Vision, HDR10+ or both.

`verifyHDRMetadata` compares the output with the source at the end: what its container declares and the metadata [of every keyframe](../../ffmpeg/README.md#reading-hdr-side-data-and-packets). Every keyframe, because the segments are encoded one by one and an encoder can lose the metadata in some of them only. The colours are compared by `verifyColorMetadata`, as for an SDR source, in the container and on the first keyframe: the matrix, the transfer and the primaries with the source's, the range with the encodes', a full range source coming out limited.

**For a directory of PQ segments**, the original is read for its dynamic metadata too, to say what is lost, even with `--skip-original-frame-check`. `master` and `split` say what their master drops; `split --list-scenes` and `split --master` read nothing of it.

Rejected:

- **Every encoder allowed, and the difference warned of at the end**: hours of encode for a warning.
- **Refusing Dolby Vision sources**: the base layer of the usual ones (profiles 7 and 8.1) is an HDR10 picture.
- **Declaring a convention** (P3-D65, 1000 cd/m²) where the source declares nothing: the output would state what nobody said.

Limits:

- No release of ffmpeg or libvmaf runs the HDR models yet: they ran with two builds of ffmpeg's master branch, one on linux/amd64 and one on darwin/arm64. The thresholds are the SDR ones, on another model, and were not calibrated.
- Only the declared transfer is read: PQ pictures declaring none are encoded as SDR.
- The detection reads PQ frames as they are, without tone mapping. That was not measured.

## The content light level

**A PQ output declares a light level (MaxCLL and MaxFALL) wherever one can be measured.** `planLightLevel` decides:

| The source declares | The output declares |
|---|---|
| both values, above 0 | the same: nothing is measured |
| none, or 0 and 0 (an encoder writing it was given none) | both, measured on the source |
| one of the two at 0 | both, measured: a pair would otherwise mix two methods |

What is measured, and in integers, is in the package doc of `lightlevel`. Here:

- **A file is measured by the ffmpeg writing its master**, which decodes every frame already and writes them a second time, [as decoded](../../ffmpeg/README.md#raw-frames). A decode of its own would cost more ([figures](../../BENCHMARKS.md#measured-content-light-levels)).
- **The segments of a directory are decoded one by one before the search** (`liveMeasureSegmentsLightLevel`), the largest of each value kept. That decode counts their frames too.
- **The measure must have seen every frame counted**, or the run fails.
- **It is declared on every encode** by ffmpeg's `-content_light` option (`pipeline.EncoderAdapter.ContentLight`), and by sptenc's own writing on the keyframes of the hardware encoders. An ffmpeg without it, before 9.0, is refused before anything long (`checkContentLightOption`).
- **Pictures that can not be read exactly are refused**, not left without a value: float samples, a pixel format ffmpeg changes when it writes planes, an unknown matrix or chroma location. The user can declare a light level in the file.
- **The tag `sptenc_hdr_content_light_level` names the method, not the values**: the container and the bitstream hold those, and a tag could contradict them.

It is the light level of the source, not a bound on the output's: an encode moves its own. The one Dolby Vision's RPUs carry is left as the source's.

Rejected: measuring the output; leaving the black bars out; ffmpeg's own conversion to RGB, whose white is too dark. Do not compute it in floats: in integers, the values are the same on every platform.

## Dolby Vision

`encode` keeps the Dolby Vision of a PQ file of **profile 8.1 or 7**, when it encodes HEVC. The output is profile 8.1: the HDR10 encode as its base layer, and the source's RPUs, those of profile 7 converted by dovi_tool. It takes dovi_tool, mkvmerge and mkvextract.

`planDolbyVision` decides before the search, and says it then. The steps:

1. **The RPUs are read by sptenc**, one per packet, in the order of the stream (`ffmpeg.ReadPacketMetadata`).
2. **Each frame gets the RPU of the packet of its timestamp**, once the frames are counted (`mapDolbyVisionFrames`, `framesRPUs`). A packet whose timestamp no decoded frame has is left out, and said (`shownPackets`).
3. **They are put into the merged encodes** after the search: see [below](#carrying-dynamic-metadata).

**The order is sptenc's, not dovi_tool's.** Its own extraction sorts the RPUs by a picture count that wraps on some cut streams, and puts them on other frames ([figures](../../BENCHMARKS.md#dolby-vision-rpus-and-the-frames-they-belong-to)). Which pictures are shown is the decoder's to tell: a missing timestamp or the type of a packet does not say it.

**Any failure drops Dolby Vision, with its cause, and never refuses the source**: an encoder of another codec, a missing program, a packet without an RPU, counts that do not agree. The output is then what sptenc makes of any HDR10 source. A cancellation alone stops the run.

What the output loses or keeps as it was:

- **The enhancement layer.** A full one (FEL) holds picture data the output does not carry: it is warned of, and so is a layer dovi_tool can not name.
- **The measures of each shot** (L1) are those of the source's pictures, not of the encode's.
- **A pre-split directory drops it**: the RPUs describe the original's pictures, not an upscaler's.

Rejected: a flag to turn it off, an HDR10 output being what a source without Dolby Vision gives; refusing a source when a program is missing, for metadata the source still holds.

Limits: `libx265`, `hevc_nvenc`, `hevc_vaapi` and `hevc_videotoolbox` were run, by the tests, on synthetic clips; `hevc_d3d12va` was not. Profile 8.1 ran on synthetic clips, profile 7 on [excerpts of real sources](../../BENCHMARKS.md#dolby-vision-kept-on-excerpts-of-real-content), a real profile 5 not at all. dovi_tool was run in one version, 2.3.5, the oldest one accepted; MKVToolNix in 82 on Linux and, on synthetic clips alone, in 104 on macOS. The clips of the tests get their RPUs from dovi_tool's `generate`, and their HDR10+ from `libx265`.

## HDR10+

`encode` keeps the HDR10+ of a PQ HEVC file when it encodes HEVC: each frame of the output carries the source's message of that frame, byte for byte. It takes hdr10plus_tool 1.7.2 or newer, mkvmerge and mkvextract, and nothing of dovi_tool: **the two are kept or dropped each on its own**.

- **The source is read once for both** (`planDynamicMetadata`): the stream goes to hdr10plus_tool as sptenc reads it. A source can be tens of GB on a network share ([figures](../../BENCHMARKS.md#hdr10-kept-from-the-source)).
- **sptenc counts the messages itself** (`hdr10Plus.fromPackets`): every packet must carry exactly one, of version 1, and the tool must have extracted as many. hdr10plus_tool gives a frame without a message the one of another frame, so its count alone proves nothing.
- **sptenc puts them on the frames**, by their timestamps, as the RPUs (`mapHDR10PlusFrames`).
- **A failure of the tool is told by its status, by the counts and by the write that failed**, never by its messages. One that stops reading and ends with status 0 has failed.
- **The output is read back by sptenc** (`checkHDR10PlusOutput`), not by the tool.
- **HDR10+ held in suffix SEI messages alone** is not decoded by ffmpeg, and not kept: it is said (`hdr10PlusSuffixAlone`).

A failure drops HDR10+ as it does Dolby Vision, with the end of the tool's error output. A pre-split directory drops it too.

Rejected: keeping it where some packets carry none, which would give their frames the metadata of others.

Limits:

- A source is dropped when a packet carries several messages, none, or one in a suffix SEI, and so is HDR10+ in another codec than HEVC. None was met in a real source.
- Packets before the first keyframe are read ([figures](../../BENCHMARKS.md#packets-before-the-first-keyframe)), but not when they were coded with other parameter sets than the file declares: both kinds of metadata are then dropped.
- An hdr10plus_tool that blocks holds the run until it is stopped: nothing tells it from a slow source.
- A message the tool writes back with other bytes is seen after the search only. Knowing it before would take writing the tool's own format, or a trial on the source.
- Run on real excerpts with `hevc_nvenc` and `libx265`, on Linux, and on the synthetic clips of the tests with `libx265` on Linux and macOS, `hevc_nvenc` and `hevc_vaapi` on Linux and `hevc_videotoolbox` on macOS; no encode keeping it was run on Windows.

## Carrying dynamic metadata

`carryDynamicMetadata` puts what is kept into the merged encodes:

1. mkvextract writes the video of the merge as a raw stream, with its timestamps.
2. Each *carrier* adds its own: HDR10+, then Dolby Vision. What it wrote is compared with what it was given (`sameInjection`).
3. mkvmerge puts the stream back at those timestamps, with the properties of the track, and mkvpropedit sets what mkvmerge gets wrong (the duration of a frame, the progressive flag).
4. The result is compared with the merged encodes, unit by unit (`sameAccessUnits`), then each carrier checks its own metadata, frame by frame.

**Nothing may differ but what a carrier declares it adds** (`dynamicMetadataCarrier.adds`), and the parameter sets mkvextract writes before a keyframe holding none. A comparison leaving some kinds of units aside would let a program change them unseen.

**A carrier that fails is dropped alone**, and the stream is written again with the others. A step they share failing drops them all.

**The output is checked under another name.** The remux writes `.<output>.<random>.unchecked.mkv` beside it (`createUncheckedOutput`); once it passes (`checkCarriedOutput`) it takes the name of the output, then gets its covers and tags. A failed check drops the carrier and writes the output again, with the tags of what it then holds.

**A step only such an output takes never fails the run.** What does fail it is what any remux would meet: the remux of the encodes themselves, or a directory that can not be written.

Rejected:

- **Remuxing at the output's path, then checking**: a run stopped between the two leaves a file nothing has checked.
- **Injecting into each encode, before the merge**: one more step for each encode, and the RPUs of each segment to cut out.
- **ffmpeg writing the raw stream back**: its demuxer has no timestamps for it. Nor does its `dovi_rpu` filter convert a profile.

Every program is started through `childprocess`, and the long runs at the idle priority.

### Why an AV1 output carries neither

An AV1 output is HDR10: its static metadata are kept, Dolby Vision and HDR10+ are dropped with a line saying so. AV1 can hold both: one metadata OBU for each frame shown, as Dolby Vision profile 10.1 and by [AOM's specification of HDR10+](https://aomediacodec.github.io/av1-hdr10plus/). A prototype writing these OBUs into the merged encodes kept both on every frame, with `libsvtav1` and `av1_nvenc`, on synthetic clips. It was left out, for now:

- **Few devices show them** (pages read on 2026-12-30, no device tried here). Dolby Vision 10.1 was reported shown by the Google TV Streamer and the Fire TV Stick 4K Max of 2nd generation ([test](https://github.com/rigaya/NVEnc/issues/672)), with Kodi, and by two TCL sets, one of them with Kodi alone, where a developer doubted the files ([test](https://github.com/jellyfin/jellyfin-androidtv/issues/3578)). One report of a file's HDR10+ reaching a TV from AV1 was found ([test](https://github.com/quietvoid/hdr10plus_tool/issues/50)).
- **Each can cost something.** A box showing the Dolby Vision of an AV1 file showed static HDR10 once HDR10+ was beside it ([test](https://github.com/NuvioMedia/NuvioTV/pull/4589)). Keeping both, as in HEVC, would not be a safe default.
- **The programs used for HEVC do not do it.** dovi_tool 2.3.5 and hdr10plus_tool 1.7.2 take no AV1. Both have a change proposed ([dovi_tool](https://github.com/quietvoid/dovi_tool/pull/424), [hdr10plus_tool](https://github.com/quietvoid/hdr10plus_tool/pull/126)), not merged on 2027-01-02, and hdr10plus_tool's maintainer does not plan to take it [as it is](https://github.com/quietvoid/hdr10plus_tool/issues/50). sptenc would write the OBUs and the Dolby Vision record of the track itself, about 520 lines in the prototype, in the stream that ships.
- **The result could not be judged here**: the bytes can be compared, the picture on a screen can not.

Encoders do not fill the gap. `libsvtav1` takes RPUs from the frames it is given, which a master does not carry, and wrote no HDR10+. `av1_nvenc` takes neither.

To look at again when a device showing one of them is at hand to check the output on, or when dovi_tool or hdr10plus_tool takes AV1 in a release (`dovi_tool inject-rpu` or `hdr10plus_tool inject` given an AV1 stream). Dolby Vision would come first, without HDR10+ beside it.

## The detection's child process

TransNetV2 runs in a child process: sptenc started again, with a hidden command.

| File | What it holds |
|---|---|
| `runner.go` | starts the child, reads its probabilities, tells why it failed (`runNetworkInChild`) |
| `relay.go` | the queue of the frames, between ffmpeg and the child |
| `cmd_probabilities.go` | the child: the command `transnetv2-probabilities` and its loop (`childProbabilities`) |

**Why a child.** In sptenc's own process, the network would take every core at sptenc's priority, and hold ffmpeg back while it scores a window. The child has the idle priority, the display stays reactive, and ffmpeg goes on decoding.

**The same program, not a helper beside it**: nothing to ship or to find. The child refuses to run unless it is given its own version and the SHA-256 of its own weights (`processIdentity`), so there is no protocol to version.

**No fallback in sptenc's process.** A detection that can not start its child fails: the network would otherwise run at sptenc's priority without a word. This code is not in `transnetv2` because how a program runs the network is that program's business.

What goes between them:

- **Frames in, probabilities out**, window by window: they are the progress of the detection.
- **Then an end mark**: 16 bytes drawn at random, written after the last frame, that the child writes back last. It can not write back what it has not read, so a child that stopped early is known, even with status 0.
- **The relay holds 1 MiB** (`relayCapacity`), more than a window, so that ffmpeg goes on while one is scored.

How it ends:

- **Success is all of it**: status 0, one probability per frame, the end mark.
- **Otherwise one cause is given**, the first of a fixed list, read from what the child and the feed left and never from which was noticed first (`runNetworkInChild`).
- **A cancellation kills the child**: it holds nothing worth waiting for.
- **There is no timeout.**

**Threads**: one per physical core, because ffmpeg decodes beside the network. `GOMAXPROCS` wins when the user sets it, there being no flag (`networkThreads`; [the rule](../../transnetv2/README.md#threads), [figures](../../BENCHMARKS.md#transnetv2s-threads)). `--debug` shows the count.

### The priority

Every long run of a program asks for the idle level, ffmpeg and mkvpropedit included, so that the machine stays usable; the short ones run at sptenc's own. One level, the lowest: a sptenc under `nice -n 19` is never refused a rise. A call that fails is printed, and the run goes on.

On Linux the level belongs to each thread, and the library sets each one listed. Its limits:

- a thread created at the very moment of the call can keep the old level;
- a thread already lower stays there;
- a thread that can not be listed or set makes the call fail, the others being set.

Rejected: a process group of its own for the child, which Ctrl+C in a terminal would no longer reach; lowering a thread of sptenc before the start, which stays low; the child lowering itself, one thread only; lowering sptenc, whose display would compete with its children.

### Limits

- Two builds of one version, with other code, are not told apart.
- On Unix, Ctrl+C in a terminal reaches the child and ffmpeg too; on Windows, sptenc alone. The run ends the same way. A key typed in a terminal was not run, signals sent to the processes [were](../../BENCHMARKS.md#a-run-stopped-by-a-signal).
- A child ended from outside is reported as failing by itself.
- Where nothing ends the children of a killed sptenc, ffmpeg stops once its pipe breaks and the child once its input ends, or at the end of its window.
- The priority was read thread by thread on the child and on one `libx265` encode, on Linux; on Windows, on the child alone ([figures](../../BENCHMARKS.md#their-priorities)).
- The tests of the priority of every thread and of the order of the causes are built on Linux alone (`TestPriorityLowersEveryThread`, `TestRunnerCauseOrder`).

## The vmaf command

`encode` compares its own encodes, which hold the pictures of their source whatever their labels say. `vmaf` compares files from anywhere, and **what a file declares is what a player shows**. `planVMAFColors` decides, and every case is warned of. With an SDR model:

- **The distorted video is scored as it is decoded**: it is the one judged. The reference is brought to its range, matrix, primaries and transfer, where both files declare them and they differ.
- **The primaries and the transfer are converted as an indication**: tools do not convert them alike.
- **A value only one file declares is not guessed**: the pictures are compared as they are.
- **A gray file is read in limited range when its stream and its first frame both say so**, in full range otherwise, and a pair of which one declares the limited range and the other none is warned of as two ranges.
- **The chroma location is not converted**, only said: ffmpeg's builds do not convert it alike. Where sptenc subsamples a file itself, an RGB or a 4:4:4 one, it does it at the location the other declares (`subsampleChromaLocation`).

**HDR.** Two PQ files are scored with an HDR model, which converts each from the colours it declares; a value one does not declare is taken from the other, and refused when neither declares it. One of the two can declare no transfer at all. A PQ file against an SDR one, and HLG files, are scored with an SDR model and warned of: `vmaf` gates nothing, and comparing two files is what it is asked. For the same reason a model forced on the other family is a warning here, where `encode` refuses it.

Rejected: converting the distorted video into the colours of the reference; tone mapping an HDR picture to an SDR one.

## The covers of the original

ffmpeg reads the covers of a file as video streams, and writes them back into Matroska as video tracks. [The remux](../../ffmpeg/README.md#the-remux) leaves them out, and `addOriginalCovers` attaches them again, for `encode` and for `remux`: each one is copied out by ffmpeg (`ffmpeg.ExtractCover`), then all are attached by one run of mkvpropedit (`mkvtoolnix.AddAttachments`), with the name, the type and the description the original declares (on macOS, their accented letters [stored as other bytes](../../MANUAL.md#output)).

- **Before the statistics tags**, so that these and the size printed are those of the finished file.
- **A failure is a warning**: the output holds everything else, after a search that can take days, and the original still holds its covers. A cover whose type is declared nowhere is left out the same way.
- **A cancelled run warns of no cover**: it returns its cancellation, and its output is removed.
- **`remux` needs mkvpropedit only for an original with covers to attach**, and checks it then before anything is written, with the directory of `--tmp-dir`. The remux itself copies the subtitles and the attachments there.

Rejected: requiring mkvpropedit for every remux; leaving the covers out with a warning when it is missing.

Limits: the covers come after the other attachments, whatever their order was, and get new identifiers. A file mkvpropedit damaged while writing is seen by the statistics step of `encode`, and by nothing in `remux`. Both commands write Matroska: covers in an MP4 output were not tried.
