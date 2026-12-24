package mkvtoolnix

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/hekmon/sptenc/childprocess"

	"github.com/hekmon/processpriority"
)

type GenerateMKVStatsConfig struct {
	// Input
	Path string
	// Reporting
	Debug          func(msg string)
	RuntimeError   func(err error) // non fatal errors
	ProgressReport func(percent int)
}

func GenerateMKVStats(ctx context.Context, config GenerateMKVStatsConfig) (err error) {
	// Validate inputs
	if config.Path == "" {
		err = errors.New("input path cannot be empty")
		return
	}
	if filepath.Ext(config.Path) != ".mkv" {
		err = fmt.Errorf("file is not mkv")
		return
	}
	// Args
	args := []string{"--add-track-statistics-tags", pathArgument(config.Path)}
	// Prepare command
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Generate MKV statistics tag with: %s \"%s\"", MKVPropEdit, strings.Join(args, "\" \"")))
	}
	cmd := childprocess.CommandContext(ctx, MKVPropEdit, args...)
	// Prepare output handling: what mkvpropedit says besides its progress, its errors included,
	// is kept for the error (see outputTail)
	said := &outputTail{max: outputTailSize}
	cmd.Stderr = said
	outputPipe, err := cmd.StdoutPipe()
	if err != nil {
		err = fmt.Errorf("error setting up stdout pipe: %w", err)
		return
	}
	// Start program
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("error starting %s: %w", MKVPropEdit, err)
		return
	}
	// Start progress monitoring (after cmd.Start to avoid goroutine leak on error)
	progressDone := make(chan struct{})
	go func() {
		mkvPropStatsProgress(outputPipe, said, config.ProgressReport, config.RuntimeError)
		close(progressDone)
	}()
	if err = processpriority.Set(cmd.Process.Pid, ProcessPriority); err != nil && config.RuntimeError != nil {
		config.RuntimeError(fmt.Errorf("Failed to lower %s process priority: %w", MKVPropEdit, err))
	}
	<-progressDone
	if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("error during %s execution: %w%s", MKVPropEdit, err, said.lines())
		return
	}
	return
}

// outputTailSize bounds what GenerateMKVStats keeps of what mkvpropedit says besides its progress:
// the last 8 KiB, the tail sptenc keeps of its TransNetV2 process's standard error too.
const outputTailSize = 8192

// outputTail keeps the last max bytes written to it, from the goroutine reading mkvpropedit's
// standard output and the one os/exec copies its standard error with.
//
// # WHY
//
// mkvpropedit writes its errors on its standard output, among its progress ("Error: … is not a
// Matroska file or it could not be found.", exit status 2, its standard error sent to /dev/null),
// and GenerateMKVStats handed that output to the progress reader alone, which kept the
// percentages: the statistics step failed on "error during mkvpropedit execution: exit status 2"
// and nothing saying why. Bounded, as a long run printing warnings must not grow it without end.
type outputTail struct {
	mu   sync.Mutex
	max  int
	tail []byte
}

func (w *outputTail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tail = append(w.tail, p...)
	if extra := len(w.tail) - w.max; extra > 0 {
		w.tail = append(w.tail[:0], w.tail[extra:]...)
	}
	return len(p), nil
}

// lines returns what was kept, on lines of its own after a line break, or nothing when nothing
// but blanks was.
func (w *outputTail) lines() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if text := strings.TrimSpace(string(w.tail)); text != "" {
		return "\n" + text
	}
	return ""
}

// mkvPropStatsProgress reads mkvpropedit's standard output: each of its progress lines is reported
// to progress, and every other line is written to said.
//
// # WHAT A PROGRESS LINE IS
//
// mkvpropedit v82.0 writes its progress as "Progress: 0%", "Progress: 24%" and so on, the first
// from the start of its line, each next one after a carriage return, the last one ended by a line
// break (its standard output read byte for byte, without --gui-mode, which sptenc does not give). A
// progress line is therefore read at a '%' ending the text read since the start of the line or the
// last progress line, when that text is a carriage return or nothing, then a label, a colon and a
// whole number: the label holds no colon, no quote and no line break, which keeps the label of
// another language ("Progression : 24%", the form this code named before; no translated
// mkvpropedit was run, this machine having no locale but C and POSIX) and leaves out a message
// holding a '%' ("Error: The file 'take 50%.mkv' is not a Matroska file…"), which was reported as
// progress at 50 and cut out of the error at its '%'. Any other '%' is text of its line.
func mkvPropStatsProgress(mkvpropOutput io.ReadCloser, said io.Writer, progress func(percent int), runtimeError func(error)) {
	output := bufio.NewReader(mkvpropOutput)
	line := bytes.NewBuffer(nil)
	for {
		r, _, err := output.ReadRune()
		if err != nil {
			if !errors.Is(err, io.EOF) && runtimeError != nil {
				runtimeError(fmt.Errorf("error while reading rune from mkvpropstats output: %w", err))
			}
			_, _ = said.Write(line.Bytes()) // a last line without its line break
			return
		}
		line.WriteRune(r)
		switch r {
		case '\n':
			_, _ = said.Write(line.Bytes())
			line.Reset()
		case '%':
			if percent, ok := parseMKVPropStats(line.String()); ok {
				if progress != nil {
					progress(percent)
				}
				line.Reset()
			}
		}
	}
}

// mkvPropStatsProgressLine is a progress line of mkvpropedit (see mkvPropStatsProgress).
var mkvPropStatsProgressLine = regexp.MustCompile(`^\r?[^\r\n:'"]*:\s*([0-9]{1,3})%$`)

// parseMKVPropStats returns the percentage of a progress line, ok false for any other text.
func parseMKVPropStats(text string) (percent int, ok bool) {
	match := mkvPropStatsProgressLine.FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	percent, err := strconv.Atoi(match[1])
	return percent, err == nil
}

// pathArgument returns the argument naming path on mkvpropedit's command line: path itself, but for
// a relative path starting with '@', which is given from the current directory ("./@file.mkv").
//
// # WHY
//
// mkvpropedit reads any argument starting with '@' as the name of an option file (mkvpropedit(1),
// "@options-file.json"): given an output named @output.mkv, encode ran its whole search and failed
// at the statistics step, mkvpropedit v82.0 looking for an option file output.mkv ("could not be
// opened for reading", exit status 2). The same file named from the current directory is edited.
// Only a relative path can start with '@', an absolute one starting with a separator or a volume
// name. Rejected: an option file, as AddAttachments writes one, which needs a directory of the
// caller's for a single argument whose only risk is its first character.
func pathArgument(path string) string {
	if strings.HasPrefix(path, "@") {
		return "." + string(filepath.Separator) + path
	}
	return path
}
