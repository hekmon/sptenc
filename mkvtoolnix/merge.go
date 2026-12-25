package mkvtoolnix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hekmon/processpriority"
	"github.com/hekmon/sptenc/childprocess"
)

// MKVMerge and MKVExtract give the paths of mkvmerge and mkvextract, the two programs of MKVToolNix
// besides mkvpropedit that keeping a source's Dolby Vision runs (see Identify, ExtractTrack and
// Merge), looked for where mkvpropedit is: the directory of MKVPropEdit when it names one (a
// --mkvpropedit-path, or the installer's directory on Windows), then the PATH, then on Windows the
// installer's directory (InstallerDir), and the bare name otherwise, so that running it fails on
// the PATH lookup and says so.
//
// # WHY THEY FOLLOW MKVPROPEDIT
//
// The three come in one package of MKVToolNix, and one installation of it is the one used: a user
// who points sptenc at an mkvpropedit has the other two beside it, and gets those even when another
// installation is in the PATH. Two more flags would say what that one says already. Resolved at
// each call, MKVPropEdit being set from its flag once the command line is read.
func MKVMerge() string {
	return lookBesideMKVPropEdit("mkvmerge")
}

// MKVExtract gives the path of mkvextract: see MKVMerge.
func MKVExtract() string {
	return lookBesideMKVPropEdit("mkvextract")
}

// lookBesideMKVPropEdit looks name up as MKVMerge says.
func lookBesideMKVPropEdit(name string) string {
	if dir := filepath.Dir(MKVPropEdit); dir != "." {
		if beside := filepath.Join(dir, name+executableSuffix); isFile(beside) {
			return beside
		}
	}
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	if InstallerDir != "" {
		if installed := filepath.Join(InstallerDir, name+executableSuffix); isFile(installed) {
			return installed
		}
	}
	return name
}

// isFile tells whether path names a file that is no directory.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// GetMKVMergeVersion runs mkvmerge --version and parses its output ("mkvmerge v82.0 (…) 64-bit"
// gives "v82.0 (…) 64-bit", the form GetMKVPropEditVersion gives).
func GetMKVMergeVersion(ctx context.Context) (string, error) {
	return programVersion(ctx, MKVMerge(), "mkvmerge")
}

// GetMKVExtractVersion runs mkvextract --version and parses its output, as GetMKVMergeVersion.
func GetMKVExtractVersion(ctx context.Context) (string, error) {
	return programVersion(ctx, MKVExtract(), "mkvextract")
}

// programVersion runs program --version, a short call at sptenc's own priority, and reads the line
// starting with name.
func programVersion(ctx context.Context, program, name string) (version string, err error) {
	cmd := childprocess.CommandContext(ctx, program, "--version")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("error during %s execution: %w\n%s%s --version", program, err, stderr.String(), program)
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + ` (.+)$`)
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if m := re.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return m[1], nil
		}
	}
	return "", fmt.Errorf("error parsing %s output: version line not found in output", program)
}

// absolute makes path absolute, for the MKVToolNix programs run here.
//
// # WHY ABSOLUTE PATHS
//
// mkvmerge and mkvextract read an argument starting with '@' as an option file, as mkvpropedit does
// (see AddAttachments): mkvextract given @w/M.mkv failed with "The file 'w/M.mkv' could not be
// opened for reading", and mkvmerge given -o @w/o.mkv the same way, status 2 (MKVToolNix v82.0),
// and sptenc's working directory is made in the --tmp-dir the user gives, a directory whose name
// starts with '@' included. An absolute path starts with '/' or a drive letter, never with '@'.
func absolute(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("can not make %s absolute: %w", path, err)
	}
	return abs, nil
}

// Track is a track of a Matroska file as mkvmerge -J describes it: its ID (the TID mkvmerge and
// mkvextract take), its type ("video", "audio", "subtitles") and its properties, each as the JSON
// text mkvmerge printed it, a number as its digits and a string with its quotes.
type Track struct {
	ID         int                        `json:"id"`
	Type       string                     `json:"type"`
	Codec      string                     `json:"codec"`
	Properties map[string]json.RawMessage `json:"properties"`
}

// Identification is what mkvmerge -J says of a file: its tracks.
type Identification struct {
	Tracks []Track `json:"tracks"`
}

// Identify runs mkvmerge -J on path, a short call at sptenc's own priority, and returns its tracks.
func Identify(ctx context.Context, path string) (id Identification, err error) {
	if path, err = absolute(path); err != nil {
		return
	}
	program := MKVMerge()
	args := []string{"-J", path}
	cmd := childprocess.CommandContext(ctx, program, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		return id, fmt.Errorf("error during %s execution: %w\n%s%s", program, err, stderr.String(), commandLine(program, args))
	}
	if err = json.Unmarshal(stdout.Bytes(), &id); err != nil {
		return id, fmt.Errorf("error parsing %s -J output: %w", program, err)
	}
	return
}

// ExtractConfig holds the parameters of ExtractTrack.
type ExtractConfig struct {
	// Path is the Matroska file, TrackID the track extracted (see Track.ID)
	Path    string
	TrackID int
	// Stream is where the track is written as mkvextract writes it (an HEVC track: its NAL units
	// in Annex B), Timestamps where its timestamps are written (timestamps_v2)
	Stream, Timestamps string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// ExtractTrack runs mkvextract once, for a track and its timestamps, a long run at
// ProcessPriority.
func ExtractTrack(ctx context.Context, config ExtractConfig) (err error) {
	paths := []*string{&config.Path, &config.Stream, &config.Timestamps}
	for _, p := range paths {
		if *p, err = absolute(*p); err != nil {
			return
		}
	}
	args := []string{config.Path,
		"tracks", fmt.Sprintf("%d:%s", config.TrackID, config.Stream),
		"timestamps_v2", fmt.Sprintf("%d:%s", config.TrackID, config.Timestamps)}
	return runLong(ctx, MKVExtract(), args, config.Debug, config.RuntimeError)
}

// MergeConfig holds the parameters of Merge.
type MergeConfig struct {
	// Output is the Matroska file written
	Output string
	// Options are the options of the input file, before it (mkvmerge's "--option TID:value" forms);
	// the paths they name are theirs to make absolute (see absolute)
	Options []string
	// Input is the file read
	Input string
	// Reporting
	Debug        func(msg string)
	RuntimeError func(err error) // non fatal errors: a priority that could not be lowered
}

// Merge runs mkvmerge -o Output Options Input, a long run at ProcessPriority. Any status but 0 is a
// failure: mkvmerge's status 1 means warnings, after which its output "might be ok or not", as
// mkvpropedit's (see AddAttachments).
func Merge(ctx context.Context, config MergeConfig) (err error) {
	if config.Output, err = absolute(config.Output); err != nil {
		return
	}
	if config.Input, err = absolute(config.Input); err != nil {
		return
	}
	args := []string{"-o", config.Output}
	args = append(args, config.Options...)
	args = append(args, config.Input)
	return runLong(ctx, MKVMerge(), args, config.Debug, config.RuntimeError)
}

// SetTrackProperties runs mkvpropedit on path, editing the track selected (mkvpropedit's form,
// "track:v1") with each of set ("name=value"), a short call at sptenc's own priority: it rewrites
// header elements in place, not the file.
func SetTrackProperties(ctx context.Context, path, track string, set []string, debug func(msg string)) (err error) {
	if path, err = absolute(path); err != nil {
		return
	}
	args := []string{path, "--edit", track}
	for _, s := range set {
		args = append(args, "--set", s)
	}
	if debug != nil {
		debug("Set track properties with: " + commandLine(MKVPropEdit, args))
	}
	cmd := childprocess.CommandContext(ctx, MKVPropEdit, args...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("error during %s execution: %w\n%s%s", MKVPropEdit, err, output.String(), commandLine(MKVPropEdit, args))
	}
	return
}

// runLong runs a long MKVToolNix program at ProcessPriority, its output kept for the error.
func runLong(ctx context.Context, program string, args []string, debug func(string), runtimeError func(error)) (err error) {
	if debug != nil {
		debug("Run: " + commandLine(program, args))
	}
	cmd := childprocess.CommandContext(ctx, program, args...)
	said := &outputTail{max: outputTailSize}
	cmd.Stdout = said
	cmd.Stderr = said
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("error starting %s: %w", program, err)
	}
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && runtimeError != nil {
		runtimeError(fmt.Errorf("Failed to lower %s process priority: %w", program, err))
	}
	if err = cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			err = fmt.Errorf("%w (warnings, after which its output may be incomplete)", err)
		}
		return fmt.Errorf("error during %s execution: %w%s\n%s", program, err, said.lines(), commandLine(program, args))
	}
	return nil
}

// commandLine gives a command as a debug line or an error shows it, each argument quoted.
func commandLine(program string, args []string) string {
	return fmt.Sprintf("%s \"%s\"", program, strings.Join(args, "\" \""))
}
