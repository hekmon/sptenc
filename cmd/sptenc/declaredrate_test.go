package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/sptenc/ffmpeg"
)

// TestCheckDeclaredFrameRate holds the bound of checkDeclaredFrameRate on literal streams: a drift of
// exactly half a frame accepted and a nanosecond more refused, either way, the refusal naming both
// rates, the average duration measured and how far the last frame would land, early or late;
// nothing measured accepted.
func TestCheckDeclaredFrameRate(t *testing.T) {
	// 24 fps: 41.666667 ms a frame, half a frame 20.833333 ms (rounded to the nanosecond)
	const half = 20833333 * time.Nanosecond
	numbered := 119 * time.Second / 24 // 4.958333333 s
	for name, tc := range map[string]struct {
		total   time.Duration
		nb      int
		refusal string
	}{
		"exactly at the rate":          {numbered, 119, ""},
		"half a frame long":            {numbered + half, 119, ""},
		"half a frame short":           {numbered - half, 119, ""},
		"more than half a frame long":  {numbered + half + 1, 119, "would end 20.833ms early"},
		"more than half a frame short": {numbered - half - 1, 119, "would end 20.833ms late"},
		"nothing measured":             {0, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkDeclaredFrameRate(&ffmpeg.FFProbeBinaryStream{RFrameRate: "24/1", NbFrameDurations: tc.nb, TotalFrameDuration: tc.total})
			if tc.refusal == "" {
				if err != nil {
					t.Errorf("want it accepted, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) ||
				!strings.Contains(err.Error(), "while it declares a frame rate of 24/1 fps (41.667ms a frame)") {
				t.Errorf("want a refusal holding %q and the declared rate, got %v", tc.refusal, err)
			}
		})
	}
	// 120 frames of 41.71 ms in Matroska at 1/100000 declaring 29579/1215: the whole refusal
	err := checkDeclaredFrameRate(&ffmpeg.FFProbeBinaryStream{RFrameRate: "29579/1215", NbFrameDurations: 119, TotalFrameDuration: 4963290 * time.Microsecond})
	if want := "the frames of the source last 41.708ms on average (23.976 fps) while it declares a frame rate of 29579/1215 fps (41.076ms a frame): its master, numbered at the declared rate, would end 75.194ms early"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("want a refusal starting with %q, got %v", want, err)
	}
	if err := checkDeclaredFrameRate(&ffmpeg.FFProbeBinaryStream{RFrameRate: "abc", NbFrameDurations: 1, TotalFrameDuration: time.Second}); err == nil {
		t.Error("want an unreadable rate refused")
	}
}

// TestCheckDeclaredFrameRateMatroskaApproximation holds that a Matroska approximation is compared as
// the usual rate it stands for, on literal streams: 3.5 h of 119.88 fps frames rounded to the
// millisecond as Matroska writes them, declaring 29011/242 (4.37 ms against the approximation, more
// than half a frame, 0.4 ms against 120000/1001), and 50 h of 59.94 fps ones declaring 19001/317
// (9.31 ms against the approximation, 0.15 ms against 60000/1001), accepted; the frames of 3.5 h at
// 119.88 fps declaring 120/1, 3.5 h at 120 fps declaring 29011/242, and the 120 frames of 23.976 fps
// declaring 29579/1215, an MP4 average and no approximation, refused, the second naming the usual
// rate it was compared at and where its master would end, numbered at the declared rate. 27932/1165,
// an MP4 average 2.43e-6 from 24000/1001 and no rounding of Matroska's, is compared as declared:
// 2 h of 23.976 fps frames under it accepted (17.97 ms late), 3 h refused (25.81 ms).
func TestCheckDeclaredFrameRateMatroskaApproximation(t *testing.T) {
	ms := time.Millisecond
	for name, tc := range map[string]struct {
		rate    string
		nb      int
		total   time.Duration
		refusal string
	}{
		"3.5 h of 119.88 fps declaring 29011/242": {"29011/242", 1510488, 12599987 * ms, ""},
		"50 h of 59.94 fps declaring 19001/317":   {"19001/317", 10789209, 179999970 * ms, ""},
		"3.5 h of 119.88 fps declaring 120/1": {"120/1", 1510488, 12599987 * ms,
			"while it declares a frame rate of 120/1 fps (8.333ms a frame): its master, numbered at the declared rate, would end 12.587s early"},
		"3.5 h of 120 fps declaring 29011/242": {"29011/242", 1511999, 12599992 * ms,
			"while it declares a frame rate of 29011/242 fps, which Matroska writes for 120000/1001 fps (8.342ms a frame): numbered at 120000/1001, they would end 12.599658s late, more than half a frame; its master, numbered at the declared rate, would end 12.594881s late"},
		"2 h of 23.976 fps declaring 27932/1165": {"27932/1165", 172627, 7199984 * ms, ""},
		"3 h of 23.976 fps declaring 27932/1165": {"27932/1165", 258941, 10799998 * ms,
			"while it declares a frame rate of 27932/1165 fps (41.708ms a frame): its master, numbered at the declared rate, would end 25.808ms late"},
		"120 frames of 23.976 fps declaring 29579/1215": {"29579/1215", 119, 4963290 * time.Microsecond,
			"while it declares a frame rate of 29579/1215 fps (41.076ms a frame): its master, numbered at the declared rate, would end 75.194ms early"},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkDeclaredFrameRate(&ffmpeg.FFProbeBinaryStream{RFrameRate: tc.rate, NbFrameDurations: tc.nb, TotalFrameDuration: tc.total})
			if tc.refusal == "" {
				if err != nil {
					t.Errorf("want it accepted, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("want a refusal holding %q, got %v", tc.refusal, err)
			}
		})
	}
}

// TestMatroskaStoredRate holds the reading of matroskaStoredRate: the approximations ffprobe read
// back from Matroska files of usual rates (the farthest, 29053/262 for 111000/1001, and 999/10 for
// 100000/1001, exactly 1e-6 off), the usual rates themselves, an MP4 average 2.43e-6 from
// 24000/1001, another rate, a rate above 120 fps, and what is no rate.
func TestMatroskaStoredRate(t *testing.T) {
	for _, tc := range []struct {
		frameRate, usualRate string
		found                bool
	}{
		{"29011/242", "120000/1001", true},
		{"19001/317", "60000/1001", true},
		{"7001/146", "48000/1001", true},
		{"29053/262", "111000/1001", true},
		{"999/10", "100000/1001", true},
		{"24000/1001", "24000/1001", false},
		{"120/1", "120", false},
		{"27932/1165", "", false},
		{"29579/1215", "", false},
		{"29491/30", "", false}, // 983.03 fps, 1.7e-5 from 984000/1001
		{"abc", "", false},
		{"0/0", "", false},
	} {
		usualRate, found := matroskaStoredRate(tc.frameRate)
		if found != tc.found || usualRate != tc.usualRate {
			t.Errorf("matroskaStoredRate(%q) = %q, %t, want %q, %t", tc.frameRate, usualRate, found, tc.usualRate, tc.found)
		}
	}
}

// declaredRateClip writes 5 s of testsrc2 at 24000/1001 (120 frames, FFV1 with FLAC audio, Matroska)
// into dir, then copies it into name declaring the rate given (a stream copy given -r): the frames
// keep their times, the file declares another rate for them, as a stream copy of an MP4 file into
// Matroska carries the MP4's average rate.
func declaredRateClip(t *testing.T, ctx context.Context, dir, name, rate string) string {
	t.Helper()
	source := filepath.Join(dir, "source.mkv")
	if _, err := os.Stat(source); err != nil {
		if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=320x192:rate=24000/1001:duration=5", "-f", "lavfi", "-i", "sine=frequency=440:duration=5",
			"-map", "0:v", "-map", "1:a", "-c:v", "ffv1", "-c:a", "flac", source).CombinedOutput(); err != nil {
			t.Fatalf("failed to make the source: %s\n%s", err, output)
		}
	}
	path := filepath.Join(dir, name)
	if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y",
		"-i", source, "-map", "0", "-c", "copy", "-r", rate, path).CombinedOutput(); err != nil {
		t.Fatalf("failed to make %s: %s\n%s", name, err, output)
	}
	stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: path})
	if err != nil {
		t.Fatalf("failed to probe %s: %s", name, err)
	}
	if video := stats.VideoTrack(); video == nil || video.RFrameRate != rate || video.AvgFrameRate != rate {
		t.Fatalf("%s does not declare %s for both of its rates: %+v", name, rate, video)
	}
	return path
}

// lastFrameTime returns the presentation time of the last frame of the first video stream of the
// file, decoded, to the microsecond.
func lastFrameTime(t *testing.T, ctx context.Context, path string) time.Duration {
	t.Helper()
	frames, err := ffmpeg.CountFrames(ctx, ffmpeg.CountFramesConfig{Path: path, Timestamps: true})
	if err != nil || len(frames.PTS) == 0 {
		t.Fatalf("failed to read the frames of %s: %v", path, err)
	}
	return frames.PTS[len(frames.PTS)-1]
}

// TestDeclaredFrameRateRefused runs master, split and encode for real on a Matroska file whose 120
// frames last 41.71 ms (24000/1001) and which declares 29579/1215 (24.345 fps) for both of its
// rates: each is refused once the frames are counted, before the master, naming both rates and the
// 75 ms its master's last frame would end early, with no master, no segment and no output written,
// and the temporary directory of encode gone with nothing said of it. The same frames declaring
// 24000/1001 make a master whose last frame is the source's.
func TestDeclaredFrameRateRefused(t *testing.T) {
	ctx := context.Background()
	work := t.TempDir()
	if _, err := exec.LookPath(ffmpeg.FFMPEGBinary); err != nil {
		t.Skipf("%s not found: %s", ffmpeg.FFMPEGBinary, err)
	}
	clip := declaredRateClip(t, ctx, work, "declared.mkv", "29579/1215")
	// 74.904 ms where ffmpeg writes the clip at the millisecond, its audio included (9.0.2 and 9.1),
	// 75.194 at 10 µs (its master of 2026-12)
	refusal := regexp.MustCompile(`while it declares a frame rate of 29579/1215 fps \(41\.076ms a frame\): its master, numbered at the declared rate, would end (75\.194|74\.904)ms early`)
	// master
	master := filepath.Join(work, "master.mkv")
	log, err := runSptenc(t, nil, "master", clip, master)
	if err == nil || !refusal.MatchString(log) || strings.Contains(log, "Creating a ffv1") {
		t.Errorf("master: want the source refused before its master (%q), got %v\n%s", refusal, err, log)
	}
	if _, err := os.Stat(master); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("master wrote its master (%v)", err)
	}
	// split, writing segments
	segments := filepath.Join(work, "segments")
	log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "split", clip, segments)
	if err == nil || !refusal.MatchString(log) || strings.Contains(log, "Creating the ffv1") {
		t.Errorf("split: want the source refused before its master (%q), got %v\n%s", refusal, err, log)
	}
	if written, _ := filepath.Glob(filepath.Join(segments, "*")); len(written) != 0 {
		t.Errorf("split wrote %v", written)
	}
	// the frames declaring their own rate: a master whose last frame is the source's
	fixed := declaredRateClip(t, ctx, work, "fixed.mkv", "24000/1001")
	fixedMaster := filepath.Join(work, "fixed_master.mkv")
	if log, err := runSptenc(t, nil, "master", fixed, fixedMaster); err != nil {
		t.Fatalf("master: want the source declaring its frames' rate taken, got %v\n%s", err, log)
	}
	if source, master := lastFrameTime(t, ctx, fixed), lastFrameTime(t, ctx, fixedMaster); (master - source).Abs() > time.Millisecond {
		t.Errorf("want the last frame of the master at the source's, %v, got %v", source, master)
	}
	// encode
	encodeTools(t)
	encodeTmp := t.TempDir()
	output := filepath.Join(work, "output.mkv")
	log, err = runSptenc(t, []string{sptencBrightnessScorerEnv + "=1"}, "encode",
		"--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265), "--"+statsCacheDirFlagName, filepath.Join(work, "cache"),
		"--"+cacheProfileFlagName, "test", "--"+tmpDirFlagName, encodeTmp, clip, output)
	if err == nil || !refusal.MatchString(log) || strings.Contains(log, "Creating the ffv1") {
		t.Errorf("encode: want the source refused before its master (%q), got %v\n%s", refusal, err, log)
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("encode wrote its output (%v)", err)
	}
	if dirs, err := filepath.Glob(filepath.Join(encodeTmp, "sptenc-*")); err != nil || len(dirs) != 0 {
		t.Errorf("encode: want its temporary directory removed, got %v (%v)\n%s", dirs, err, log)
	}
	if left := "Temporary directory left for inspection"; strings.Contains(log, left) {
		t.Errorf("encode: nothing was written, want no %q in:\n%s", left, log)
	}
}

// TestDeclaredFrameRateAccepted runs master for real on sources whose frames follow the rate they
// declare, each within the rounding of its container: Matroska without audio at the millisecond,
// 60000/1001 read back as 19001/317, MP4 at a timescale of 1000, MPEG-TS and AVI with B-frames, each
// taken.
func TestDeclaredFrameRateAccepted(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, tc := range []struct {
		name, rate, declared string
		options              []string
	}{
		{"ms.mkv", "24000/1001", "24000/1001", []string{"-c:v", "ffv1"}},
		{"approximated.mkv", "60000/1001", "19001/317", []string{"-c:v", "ffv1"}},
		{"timescale.mp4", "30000/1001", "30000/1001", []string{"-c:v", "mpeg4", "-video_track_timescale", "1000"}},
		{"transport.ts", "25", "25/1", []string{"-c:v", "mpeg4", "-bf", "2"}},
		{"index.avi", "24000/1001", "24000/1001", []string{"-c:v", "mpeg4", "-bf", "2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := testSegmentDeclaring(t, ctx, dir, tc.name, "testsrc2=size=320x192:rate="+tc.rate+":duration=3", tc.options...)
			stats, err := ffmpeg.GetStreamsInfos(ctx, ffmpeg.GetStreamsInfosConfig{Path: source})
			if err != nil {
				t.Fatalf("failed to probe %s: %s", tc.name, err)
			}
			if video := stats.VideoTrack(); video == nil || video.RFrameRate != tc.declared {
				t.Fatalf("want %s declaring %s, got %+v", tc.name, tc.declared, video)
			}
			master := filepath.Join(dir, tc.name+".master.mkv")
			if log, err := runSptenc(t, nil, "master", source, master); err != nil {
				t.Errorf("master: want %s taken, got %v\n%s", tc.name, err, log)
			}
		})
	}
}

// TestEncodePreSplitOriginalDeclaredRate runs encode for real (libx265, scratch cache and temporary
// directories) on a pre-split directory cut by ffmpeg's segment muxer, with a stream copy, from an
// original whose 120 frames last 41.71 ms and which declares 29579/1215, its segments declaring the
// same: the run warns before the search that the output's video ends 75 ms early against its audio,
// and completes. Cut from the same frames declaring 24000/1001, nothing is said of it.
func TestEncodePreSplitOriginalDeclaredRate(t *testing.T) {
	encodeTools(t)
	ctx := context.Background()
	work := t.TempDir()
	const warning = "WARNING: the frames of the original file last 41.708ms on average (23.976 fps) while it declares a frame rate of 29579/1215 fps (41.076ms a frame): segments holding them at that rate end 75.194ms early"
	// ffmpeg 9.0.2 writes the original on a clock of the millisecond, its master build of 2026-12 of 10 µs
	const warningMilliseconds = "WARNING: the frames of the original file last 41.706ms on average (23.9774 fps) while it declares a frame rate of 29579/1215 fps (41.076ms a frame): segments holding them at that rate end 74.904ms early"
	for _, tc := range []struct {
		rate string
		warn bool
	}{{"29579/1215", true}, {"24000/1001", false}} {
		t.Run(strings.ReplaceAll(tc.rate, "/", "_"), func(t *testing.T) {
			name := strings.ReplaceAll(tc.rate, "/", "_")
			original := declaredRateClip(t, ctx, work, name+".mkv", tc.rate)
			segments := filepath.Join(work, name)
			if err := os.Mkdir(segments, 0o755); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.CommandContext(ctx, ffmpeg.FFMPEGBinary, "-loglevel", "error", "-nostdin", "-y", "-i", original,
				"-map", "0:v", "-c", "copy", "-f", "segment", "-segment_time", "2", "-reset_timestamps", "1",
				filepath.Join(segments, "seg_%02d.mkv")).CombinedOutput(); err != nil {
				t.Fatalf("failed to cut the segments: %s\n%s", err, output)
			}
			log, err := runSptenc(t, nil, "encode", "--"+encoderFlagName, string(ffmpeg.HEVCEncoderLibx265),
				"--"+statsCacheDirFlagName, filepath.Join(work, "cache"), "--"+cacheProfileFlagName, "test",
				"--"+tmpDirFlagName, t.TempDir(), "--"+originalFileFlagName, original, segments, filepath.Join(work, name+".out.mkv"))
			if err != nil {
				t.Fatalf("encode: %v\n%s", err, log)
			}
			if tc.warn && strings.Contains(log, warningMilliseconds) {
				requireInLog(t, log, warningMilliseconds, searchStartLine, false)
			} else if tc.warn {
				requireInLog(t, log, warning, searchStartLine, false)
			} else if strings.Contains(log, "while it declares a frame rate of") {
				t.Errorf("want nothing said of the declared rate, got\n%s", log)
			}
		})
	}
}
