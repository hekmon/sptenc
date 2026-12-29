// Package ffmpeg runs ffmpeg and ffprobe for sptenc: it builds each command, runs it, and reads
// what it prints. Every encode, measure and copy of a video sptenc makes goes through it.
//
// # WHAT IT HOLDS
//
//   - What a file holds: GetStreamsInfos (its streams), CountFrames (its frames, by decoding them),
//     CountVideoPackets and ReadCodecHeaders.
//   - The lossless master: FFV1VideoMaster, whole or cut into segments, and Segment, which cuts one
//     that exists.
//   - The encoders: one function each (HEVCLibx265EncodeQP, HEVCNVEncEncodeQP, AV1SVTAV1EncodeQP
//     and the others), encoding the video of a file at a constant QP, in the range
//     GetEncoderQPRange gives.
//   - VMAF: VMAFProbe tells whether this ffmpeg runs a model, SelectVMAFModel chooses one,
//     VMAFCompute scores a file against another and measures the banding added.
//   - The end: GenerateConcatList and Concat put segments back together, RemuxSwapVideo puts a new
//     video beside the audio and the subtitles of the original.
//   - HDR: the static metadata of a file (ReadHDRSideData, FirstFrameSideData, KeyframesHDRSideData),
//     its Dolby Vision and HDR10+ packet by packet (ReadPacketMetadata, PacketRPUs).
//   - Decoded frames, written to an io.Writer: FeedFrames (small RGB pictures), FeedRawFrames (the
//     frames as decoded).
//
// It does not compute on the frames itself: to measure the light level of a PQ source, a program
// gives them to github.com/hekmon/sptenc/lightlevel, which this package does not import.
//
// # BEFORE THE FIRST CALL
//
// FFMPEGBinary and FFProbeBinary name the two programs: bare names looked up in the PATH by
// default, or a path. Set them, ProcessPriority and StatsPeriod once, before the first call: they
// are plain variables, read by every one.
//
// A program calls childprocess.SetUpProcess (github.com/hekmon/sptenc/childprocess) first thing in
// its main. On Windows, that is what ends the ffmpeg processes with the program when it is killed
// without notice; on Linux each start asks for it by itself, and no goroutine calling this package
// may be locked to its thread (runtime.LockOSThread). See the documentation of that package.
//
//	func main() {
//		if err := childprocess.SetUpProcess(); err != nil {
//			// the ffmpeg processes will not end with this program if it is killed: say so and go on
//		}
//		// ...
//		stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: input})
//		// ...
//		err = ffmpeg.HEVCLibx265EncodeQP(ctx, ffmpeg.HEVCLibx265EncodeQPConfig{
//			Input:             input,
//			Preset:            ffmpeg.Libx265PresetSlow,
//			Quantization:      24,
//			Output:            output,
//			RuntimeError:      func(err error) { log.Println(err) },
//			FFMPEGStatsReport: func(stats ffmpeg.ProgressStats) { bar.Set(stats.CurrentFrame) },
//		})
//	}
//
// # WHAT A CALL DOES
//
//   - It blocks until its processes have ended, and starts none that outlives it. Cancelling its
//     context kills them. The error is then most often the one of the killed process and does not
//     wrap the context's: look at the context to know.
//   - An error of ffmpeg holds its exit status and the command, quoted to be run again in a shell.
//   - The video it reads is the first one that is not a cover (FFProbeStats.VideoTrackSkippingCovers).
//   - An encoder function writes the video alone. The timestamps start where its input's do, or at 0
//     with FromZero.
//   - An encoder function takes a gray file in limited range for a full range one, and its encode comes
//     out with less contrast: give it the master FFV1VideoMaster writes, which keeps the levels, as
//     VMAFCompute does (see LimitedGrayToMasterFilter).
//   - A hardware decoder that does not take the codec of the input is left out for the software one.
//   - Existing outputs are overwritten.
//
// The callbacks of a configuration are optional. Debug is given the command before it starts,
// RuntimeError what goes wrong without ending the call (the lines ffmpeg prints as errors, a
// priority that could not be lowered), and FFMPEGStatsReport the progress, every StatsPeriod. They
// are called from goroutines of the call, two of them possibly at once, and never after it has
// returned. Without RuntimeError these lines are dropped: the error of a failed ffmpeg holds its
// exit status, not its message.
//
// Long runs ask for ProcessPriority, the idle level by default, so that the machine stays usable
// during hours of encoding: one level for all of them. Short ones, such as the versions, the lists
// of encoders, the probes of VMAF and the extraction of a cover, ask for nothing.
//
// Why each command is written as it is, for whoever changes the package: README.md, and the comments
// of the functions.
package ffmpeg

// The executables are looked up in the PATH on every platform, Windows included, where os/exec adds
// the .exe. A bare name is never run from the current directory: os/exec refuses an executable it
// finds there (exec.ErrDot), so an ffmpeg kept beside the files it reads, outside the PATH, is given
// by its path (.\ffmpeg.exe on Windows).
var (
	// FFProbeBinary is the path to the ffprobe executable.
	FFProbeBinary = "ffprobe"
	// FFMPEGBinary is the path to the ffmpeg executable.
	FFMPEGBinary = "ffmpeg"
)
