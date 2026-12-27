// Package hdr10plustool runs hdr10plus_tool, the program reading and writing HDR10+ metadata
// (github.com/quietvoid/hdr10plus_tool), for what encode does to keep a source's HDR10+: its metadata
// extracted from the source's stream as sptenc reads it (Extract, its input given by the caller,
// see ffmpeg.ReadPacketMetadata), its entries put in the order of the frames (Metadata.Select), and
// injected into the encoded stream (Inject).
//
// Every start goes through childprocess, and the long runs (the extraction, the injection) ask for
// ProcessPriority, as ffmpeg's do. A long run whose context is cancelled returns the context's error,
// not a failure of hdr10plus_tool.
//
// Version comes first: it says whether hdr10plus_tool is there and recent enough. Then an Extraction
// is an io.Writer: the caller writes the source's raw HEVC stream to it as it comes, and ends it with
// Finish, giving it the failure of its writes if one failed. hdr10plus_tool can stop reading and end
// with status 0, and that failed write is then all that tells it.
//
// The program is optional to sptenc, which drops HDR10+ with a warning when it is missing or fails.
package hdr10plustool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

var (
	// Binary is the path of hdr10plus_tool: looked up in the PATH, or the path given in its place.
	Binary = "hdr10plus_tool"
	// ProcessPriority is asked for the long runs: the idle level of every long run sptenc starts
	// (see ffmpeg.ProcessPriority).
	ProcessPriority = processpriority.Idle
)

// MinimumVersion is the oldest hdr10plus_tool sptenc runs: 1.7.2, the only version every step was
// run with. What an older one does with the same arguments was not run.
var MinimumVersion = [3]int{1, 7, 2}

// Version runs hdr10plus_tool --version, a short call at sptenc's own priority, and returns the
// version it prints ("hdr10plus_tool 1.7.2" gives "1.7.2"), refused when it is older than
// MinimumVersion.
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

var versionRe = regexp.MustCompile(`^hdr10plus_tool (\d+)\.(\d+)\.(\d+)`)

// checkVersion reads the output of hdr10plus_tool --version and refuses a version older than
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
		version := strings.TrimPrefix(strings.TrimSpace(line), "hdr10plus_tool ")
		for i := range got {
			if got[i] != MinimumVersion[i] {
				if got[i] < MinimumVersion[i] {
					return version, fmt.Errorf("hdr10plus_tool %s is older than %d.%d.%d, the oldest sptenc runs",
						version, MinimumVersion[0], MinimumVersion[1], MinimumVersion[2])
				}
				break
			}
		}
		return version, nil
	}
	return "", fmt.Errorf("error parsing %s output: version line not found in output", Binary)
}

// tailSize bounds what an error keeps of what hdr10plus_tool printed: its last 8,192 bytes, as
// sptenc keeps of the standard error of its TransNetV2 process.
const tailSize = 8192

// tail gives the last tailSize bytes of what a program said.
func tail(said []byte) string {
	if len(said) > tailSize {
		said = said[len(said)-tailSize:]
	}
	return string(said)
}

// line gives what a program said as lines of an error: nothing when it said nothing.
func line(said string) string {
	if said == "" {
		return ""
	}
	return said + "\n"
}

// Error is a failure of hdr10plus_tool once started: it ended with another status than 0, or it
// stopped reading the stream given to its extraction (see Extraction.Finish).
type Error struct {
	// Err is the end of the program (an *exec.ExitError), or the failed write of the stream to a
	// program that stopped reading it
	Err error
	// Stopped is true when it stopped reading the stream and ended with status 0
	Stopped bool
	// Stderr and Stdout are the last tailSize bytes it wrote on each, as it wrote them
	Stderr, Stdout string
	// Args are its arguments
	Args []string
}

// Error gives the failure, then what hdr10plus_tool printed and its command line on the lines after.
func (e *Error) Error() string {
	return fmt.Sprintf("%s\n%s%s%s %s", e.Cause(), line(e.Stderr), line(e.Stdout), Binary, strings.Join(e.Args, " "))
}

// Unwrap gives Err.
func (e *Error) Unwrap() error { return e.Err }

// Cause gives the failure alone, on one line, the program named by its name and not by Binary,
// which may be a path.
func (e *Error) Cause() string {
	if e.Stopped {
		return fmt.Sprintf("hdr10plus_tool failed: it stopped reading the stream, ending with status 0: %s", e.Err)
	}
	return fmt.Sprintf("hdr10plus_tool failed: %s", e.Err)
}

// newError makes the Error of hdr10plus_tool run with args.
func newError(err error, stopped bool, stderr, stdout []byte, args []string) *Error {
	return &Error{Err: err, Stopped: stopped, Stderr: tail(stderr), Stdout: tail(stdout), Args: args}
}

// Extraction is an hdr10plus_tool extract running on a raw HEVC stream given to it as it is read
// (see Extract): Write gives it the stream, Finish ends it.
type Extraction struct {
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	stdout, stderr bytes.Buffer
	args           []string
	ctx            context.Context
	finished       bool
}

// Extract starts hdr10plus_tool extract --skip-reorder on its standard input, writing the HDR10+
// metadata of every access unit of the raw HEVC stream it is given (see Extraction.Write) to the
// JSON file at output, at ProcessPriority.
//
// # WHY IN DECODE ORDER
//
// hdr10plus_tool sorts the entries it extracts by the picture order count of their pictures,
// computed in an unsigned 64-bit integer that wraps on a stream starting on a CRA picture whose
// picture order count is in the upper half of its range (hevc_parser 0.6.10, src/hevc/slice.rs, the
// crate hdr10plus_tool 1.7.2 parses HEVC with): on a libx265 stream of 400 frames whose picture
// order counts take 8 bits, cut by a stream copy on the CRA picture of frame 144, 24 of its 256
// entries were not those of the frames in presentation order (TestEncodeKeepsHDR10PlusHighPOCCut).
// --skip-reorder writes them in the order of the stream, one per access unit, and the caller puts
// them in the order of the frames from the container's timestamps (Metadata.Select).
//
// # WHY ITS INPUT IS A PIPE
//
// The stream is the one sptenc reads for the metadata of every packet, given to both as it comes
// (see ffmpeg.ReadPacketMetadata): one read of a source that can be tens of GB. hdr10plus_tool
// needs the slices of the stream, not its SEI messages alone: a stream holding its delimiters and
// SEI NAL units alone gave an error and exit status 1 (hdr10plus_tool 1.7.2).
func Extract(ctx context.Context, output string, runtimeError func(error)) (*Extraction, error) {
	output, err := filepath.Abs(output)
	if err != nil {
		return nil, err
	}
	e := &Extraction{args: []string{"extract", "--skip-reorder", "-", "-o", output}, ctx: ctx}
	e.cmd = childprocess.CommandContext(ctx, Binary, e.args...)
	e.cmd.Stdout = &e.stdout
	e.cmd.Stderr = &e.stderr
	if e.stdin, err = e.cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("error creating the input pipe of %s: %w", Binary, err)
	}
	if err = e.cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("error starting %s: %w", Binary, err)
	}
	if err := processpriority.Set(e.cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", Binary, err))
	}
	return e, nil
}

// Write gives hdr10plus_tool the next bytes of the stream. A write fails once hdr10plus_tool has
// ended: its input is then a broken pipe.
func (e *Extraction) Write(p []byte) (int, error) {
	return e.stdin.Write(p)
}

// Finish ends the input of hdr10plus_tool and waits for its end. It fails when hdr10plus_tool ended
// with another status than 0, and when writeErr, the error of a Write, says it did not read the
// whole stream, whatever its status.
//
// # WHY A FAILED WRITE FAILS IT
//
// A program that stops reading its input may still end with status 0 (head -c 1000 did, its input
// broken after 1000 bytes): only having read to the end and ended with 0 makes the extraction the
// stream's. The write is told failed by its error, never by its text, which Windows writes in the
// language of the system.
func (e *Extraction) Finish(writeErr error) error {
	if e.finished {
		return errors.New("the extraction was finished already")
	}
	e.finished = true
	closeErr := e.stdin.Close()
	waitErr := e.cmd.Wait()
	switch {
	case e.ctx.Err() != nil:
		return e.ctx.Err()
	case waitErr != nil:
		return newError(waitErr, false, e.stderr.Bytes(), e.stdout.Bytes(), e.args)
	case writeErr != nil:
		return newError(writeErr, true, e.stderr.Bytes(), e.stdout.Bytes(), e.args)
	case closeErr != nil && !errors.Is(closeErr, os.ErrClosed):
		return fmt.Errorf("failed to end the input of %s: %w", Binary, closeErr)
	}
	return nil
}

// Inject runs hdr10plus_tool inject: the entries of an HDR10+ JSON file (metadata) given to the
// pictures of a raw HEVC stream (stream) in presentation order, written to output, at
// ProcessPriority. hdr10plus_tool writes one prefix SEI NAL unit before the first slice of every
// access unit.
//
// Its exit status says nothing of the count: given 100 entries for 108 pictures it prints
// "Metadata will be duplicated at the end to match video length", given 120 "Metadata will be
// skipped at the end", and exits with 0 both times (hdr10plus_tool 1.7.2). The caller checks what
// the output holds.
func Inject(ctx context.Context, stream, metadata, output string, runtimeError func(error)) (err error) {
	for _, p := range []*string{&stream, &metadata, &output} {
		if *p, err = filepath.Abs(*p); err != nil {
			return
		}
	}
	args := []string{"inject", "-i", stream, "-j", metadata, "-o", output}
	cmd := childprocess.CommandContext(ctx, Binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("error starting %s: %w", Binary, err)
	}
	if err := processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", Binary, err))
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return newError(err, false, stderr.Bytes(), stdout.Bytes(), args)
	}
	return nil
}

// Metadata is an HDR10+ JSON file as hdr10plus_tool writes and reads it: JSONInfo, SceneInfo (one
// entry per frame), SceneInfoSummary and ToolInfo, the four keys it requires (hdr10plus 1.7.2,
// src/metadata_json.rs). The entries are kept as they were written but for their three numbers of
// position (see Select).
type Metadata struct {
	root    map[string]json.RawMessage
	entries []map[string]json.RawMessage
}

// ReadMetadata reads an HDR10+ JSON file.
func ReadMetadata(path string) (*Metadata, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseMetadata(data)
}

// ParseMetadata reads the bytes of an HDR10+ JSON file.
func ParseMetadata(data []byte) (*Metadata, error) {
	m := &Metadata{}
	if err := json.Unmarshal(data, &m.root); err != nil {
		return nil, fmt.Errorf("HDR10+ JSON: %w", err)
	}
	for _, key := range []string{"JSONInfo", "SceneInfo", "SceneInfoSummary", "ToolInfo"} {
		if _, found := m.root[key]; !found {
			return nil, fmt.Errorf("HDR10+ JSON: no %s", key)
		}
	}
	if err := json.Unmarshal(m.root["SceneInfo"], &m.entries); err != nil {
		return nil, fmt.Errorf("HDR10+ JSON: SceneInfo: %w", err)
	}
	for i, entry := range m.entries {
		if entry == nil {
			return nil, fmt.Errorf("HDR10+ JSON: SceneInfo entry %d is not an object", i+1)
		}
	}
	return m, nil
}

// Len is the number of entries.
func (m *Metadata) Len() int { return len(m.entries) }

// sceneKeys are what tells two entries of one scene from two of two scenes, as hdr10plus_tool
// compares them (compute_scene_information, hdr10plus 1.7.2, src/metadata_json.rs): the luminance
// parameters, the number of windows, the targeted display's maximum luminance, and the Bezier curve
// of a profile B file.
var sceneKeys = []string{"LuminanceParameters", "NumberOfWindows", "TargetedSystemDisplayMaximumLuminance", "BezierCurveData"}

// Select returns an HDR10+ JSON file of the entries given by their index (order), in that order:
// the entries of a stream's access units put in the order of its frames, those of the access units
// showing no frame left out. Their SequenceFrameIndex are numbered from 0 again, and their SceneId
// and SceneFrameIndex, and the SceneInfoSummary, computed again as hdr10plus_tool computes them;
// JSONInfo and ToolInfo are kept. hdr10plus_tool inject reads the entries alone (SceneInfo,
// src/commands/inject.rs): the rest is what makes the file one hdr10plus_tool reads, and one a user
// reading it finds consistent.
func (m *Metadata) Select(order []int) ([]byte, error) {
	if len(order) == 0 {
		return nil, errors.New("no HDR10+ entry to write")
	}
	entries := make([]map[string]json.RawMessage, len(order))
	var firsts, lengths []int
	sceneID, sceneFrame := 0, 0
	for i, index := range order {
		if index < 0 || index >= len(m.entries) {
			return nil, fmt.Errorf("no HDR10+ entry %d of %d", index+1, len(m.entries))
		}
		entry := make(map[string]json.RawMessage, len(m.entries[index]))
		for key, value := range m.entries[index] {
			entry[key] = value
		}
		if i > 0 {
			for _, key := range sceneKeys {
				same, err := sameJSON(entry[key], entries[i-1][key])
				if err != nil {
					return nil, fmt.Errorf("HDR10+ JSON: SceneInfo entry %d: %s: %w", index+1, key, err)
				}
				if !same {
					sceneID, sceneFrame = sceneID+1, 0
					break
				}
			}
		}
		if sceneFrame == 0 {
			firsts, lengths = append(firsts, i), append(lengths, 0)
		}
		lengths[len(lengths)-1]++
		entry["SequenceFrameIndex"] = json.RawMessage(strconv.Itoa(i))
		entry["SceneId"] = json.RawMessage(strconv.Itoa(sceneID))
		entry["SceneFrameIndex"] = json.RawMessage(strconv.Itoa(sceneFrame))
		entries[i] = entry
		sceneFrame++
	}
	root := make(map[string]any, len(m.root))
	for key, value := range m.root {
		root[key] = value
	}
	root["SceneInfo"] = entries
	root["SceneInfoSummary"] = map[string][]int{"SceneFirstFrameIndex": firsts, "SceneFrameNumbers": lengths}
	return json.MarshalIndent(root, "", "  ")
}

// sameJSON tells whether two JSON values are the same value, whatever their spacing and the order
// of their keys (two missing values are the same).
func sameJSON(a, b json.RawMessage) (bool, error) {
	if a == nil || b == nil {
		return a == nil && b == nil, nil
	}
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false, err
	}
	ca, _ := json.Marshal(va) // maps marshal their keys sorted
	cb, _ := json.Marshal(vb)
	return bytes.Equal(ca, cb), nil
}
