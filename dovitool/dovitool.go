// Package dovitool runs dovi_tool, the program reading and writing Dolby Vision RPUs
// (github.com/quietvoid/dovi_tool), for what encode does to keep a source's Dolby Vision: its RPUs,
// read from the source by sptenc itself (see ffmpeg.PacketRPUs) and written here in the order of
// their frames (WriteRPUs), told apart by profile (Summary), converted (Edit), and injected into the
// encoded stream (Inject).
//
// Every start goes through childprocess, and the long runs (the summary, the conversion, the
// injection) ask for ProcessPriority, as ffmpeg's do. A long run whose context is cancelled returns
// the context's error, not a failure of dovi_tool.
//
// Version comes first: it says whether dovi_tool is there and recent enough. The program is
// optional to sptenc, which drops Dolby Vision with a warning when it is missing or fails.
//
// # WHY THE RPUS ARE NOT EXTRACTED BY DOVI_TOOL
//
// dovi_tool extract-rpu puts the RPUs in an order it computes from the picture order counts, which
// comes out wrong on some streams starting on a CRA picture, and it has no option keeping the order
// of the stream. ffmpeg.PacketRPUs reads them packet by packet instead (see its comment).
package dovitool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

var (
	// Binary is the path of dovi_tool: looked up in the PATH, or the path given in its place.
	Binary = "dovi_tool"
	// ProcessPriority is asked for the long runs: the idle level of every long run sptenc starts
	// (see ffmpeg.ProcessPriority).
	ProcessPriority = processpriority.Idle
)

// MinimumVersion is the oldest dovi_tool sptenc runs: 2.3.5, the only version every step was run
// with. What an older one does with the same arguments was not run.
var MinimumVersion = [3]int{2, 3, 5}

// Version runs dovi_tool --version, a short call at sptenc's own priority, and returns the version
// it prints ("dovi_tool 2.3.5" gives "2.3.5"), refused when it is older than MinimumVersion.
func Version(ctx context.Context) (version string, err error) {
	cmd := childprocess.CommandContext(ctx, Binary, "--version")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("error during %s execution: %w\n%s%s --version", Binary, err, stderr.String(), Binary)
	}
	return checkVersion(stdout.String())
}

var versionRe = regexp.MustCompile(`^dovi_tool (\d+)\.(\d+)\.(\d+)`)

// checkVersion reads the output of dovi_tool --version and refuses a version older than
// MinimumVersion.
func checkVersion(output string) (string, error) {
	for line := range strings.SplitSeq(output, "\n") {
		m := versionRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		var got [3]int
		for i := range got {
			got[i], _ = strconv.Atoi(m[i+1]) // digits, by the expression
		}
		version := strings.TrimPrefix(strings.TrimSpace(line), "dovi_tool ")
		for i := range got {
			if got[i] != MinimumVersion[i] {
				if got[i] < MinimumVersion[i] {
					return version, fmt.Errorf("dovi_tool %s is older than %d.%d.%d, the oldest sptenc runs",
						version, MinimumVersion[0], MinimumVersion[1], MinimumVersion[2])
				}
				break
			}
		}
		return version, nil
	}
	return "", fmt.Errorf("error parsing %s output: version line not found in output", Binary)
}

// tail gives the last 8 KiB of what a program said, for an error: dovi_tool's progress bars can
// make it long.
func tail(said []byte) string {
	const max = 8192
	if len(said) > max {
		said = said[len(said)-max:]
	}
	if len(said) == 0 {
		return ""
	}
	return string(said) + "\n"
}

// Layer is what the enhancement layer of a profile 7 RPU is, as dovi_tool info --summary names it.
type Layer string

// The enhancement layers dovi_tool tells apart (is_mel, rpu_data_nlq.rs): a minimal enhancement
// layer carries no residual, a full one carries picture data.
const (
	LayerMEL Layer = "MEL"
	LayerFEL Layer = "FEL"
)

// Summary is what dovi_tool info --summary says of an RPU file.
type Summary struct {
	// Frames is the number of RPUs
	Frames int
	// Profile is the profile of the RPUs (5, 7, 8), Layer the enhancement layer of a profile 7 one,
	// empty when the summary names none
	Profile int
	Layer   Layer
}

// GetSummary runs dovi_tool info --summary on an RPU file, at ProcessPriority: it parses every RPU.
func GetSummary(ctx context.Context, path string, runtimeError func(error)) (summary Summary, err error) {
	if path, err = filepath.Abs(path); err != nil {
		return
	}
	output, err := run(ctx, []string{"info", "-s", "-i", path}, runtimeError)
	if err != nil {
		return
	}
	return parseSummary(output)
}

var (
	summaryFramesRe  = regexp.MustCompile(`^Frames:\s*(\d+)`)
	summaryProfileRe = regexp.MustCompile(`^Profile:\s*(\d+)(?:\s*\((\w+)\))?`)
)

// parseSummary reads the lines "Frames: 96" and "Profile: 7 (MEL)" of dovi_tool info --summary
// (dovi_tool 2.3.5).
func parseSummary(output []byte) (summary Summary, err error) {
	var frames, profile bool
	for line := range strings.SplitSeq(string(output), "\n") {
		line = strings.TrimSpace(line)
		if m := summaryFramesRe.FindStringSubmatch(line); m != nil {
			summary.Frames, _ = strconv.Atoi(m[1])
			frames = true
		} else if m := summaryProfileRe.FindStringSubmatch(line); m != nil {
			summary.Profile, _ = strconv.Atoi(m[1])
			summary.Layer = Layer(m[2])
			profile = true
		}
	}
	if !frames || !profile {
		return Summary{}, fmt.Errorf("no Frames and Profile lines in the summary of %s", Binary)
	}
	return
}

// Edit runs dovi_tool editor on an RPU file (in), with the edit configuration editJSON (the JSON
// the editor reads, written beside output as output's name followed by .json), writing output, at
// ProcessPriority.
func Edit(ctx context.Context, in, editJSON, output string, runtimeError func(error)) (err error) {
	if in, err = filepath.Abs(in); err != nil {
		return
	}
	if output, err = filepath.Abs(output); err != nil {
		return
	}
	configPath := output + ".json"
	if err = os.WriteFile(configPath, []byte(editJSON), 0o644); err != nil {
		return fmt.Errorf("failed to write the editor's configuration: %w", err)
	}
	_, err = run(ctx, []string{"editor", "-i", in, "-j", configPath, "-o", output}, runtimeError)
	return
}

// Inject runs dovi_tool inject-rpu: the RPUs of an RPU file (rpus) given to the pictures of a raw
// HEVC stream (stream) in presentation order, written to output, at ProcessPriority. dovi_tool adds
// an access unit delimiter to every access unit that has none, its default.
//
// Its exit status says nothing of the count: given 70 RPUs for 72 pictures it prints "Metadata will
// be duplicated at the end", given 75 "Metadata will be skipped at the end", and exits with 0 both
// times (dovi_tool 2.3.5). The caller checks what the output holds.
func Inject(ctx context.Context, stream, rpus, output string, runtimeError func(error)) (err error) {
	for _, p := range []*string{&stream, &rpus, &output} {
		if *p, err = filepath.Abs(*p); err != nil {
			return
		}
	}
	_, err = run(ctx, []string{"inject-rpu", "-i", stream, "-r", rpus, "-o", output}, runtimeError)
	return
}

// run runs dovi_tool with args at ProcessPriority and returns what it printed. When ctx is done it
// returns ctx's error and not the one of the dovi_tool it killed, so that the caller sees a run
// stopped by its user and not a source dovi_tool could not read.
func run(ctx context.Context, args []string, runtimeError func(error)) ([]byte, error) {
	cmd := childprocess.CommandContext(ctx, Binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("error starting %s: %w", Binary, err)
	}
	if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", Binary, err))
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("error during %s execution: %w\n%s%s%s %s", Binary, err, tail(stderr.Bytes()), tail(stdout.Bytes()),
			Binary, strings.Join(args, " "))
	}
	return stdout.Bytes(), nil
}

// startCode is what precedes every RPU in the files of dovi_tool.
var startCode = []byte{0, 0, 0, 1}

// ReadRPUs reads an RPU file as dovi_tool writes it: each RPU a four-byte start code then the NAL
// unit of type 62 without its two bytes of header, emulation prevention bytes kept (the form of
// ffmpeg.PacketRPU.RPU). The emulation prevention bytes keep a start code out of an RPU, so the file
// splits at its start codes.
func ReadRPUs(path string) (rpus [][]byte, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(data, startCode) {
		return nil, fmt.Errorf("%s does not start with a start code", path)
	}
	for _, rpu := range bytes.Split(data[len(startCode):], startCode) {
		if len(rpu) == 0 {
			return nil, fmt.Errorf("%s holds an empty RPU", path)
		}
		rpus = append(rpus, rpu)
	}
	return
}

// WriteRPUs writes RPUs in the form ReadRPUs reads.
func WriteRPUs(path string, rpus [][]byte) error {
	if len(rpus) == 0 {
		return errors.New("no RPU to write")
	}
	var data bytes.Buffer
	for _, rpu := range rpus {
		data.Write(startCode)
		data.Write(rpu)
	}
	return os.WriteFile(path, data.Bytes(), 0o644)
}
