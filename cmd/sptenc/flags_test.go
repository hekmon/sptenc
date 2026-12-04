package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// parseThreshold parses the args with the threshold flag of encode and split, and returns the
// threshold the action read.
func parseThreshold(t *testing.T, args []string) (threshold float64, err error) {
	t.Helper()
	cmd := &cli.Command{
		Name:      "test",
		Flags:     []cli.Flag{thresholdFlag("Scene detection threshold", "")},
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			threshold = cmd.Float64(thresholdFlagName)
			return nil
		},
		OnUsageError: func(ctx context.Context, cmd *cli.Command, err error, isSubcommand bool) error {
			return err
		},
	}
	err = cmd.Run(context.Background(), append([]string{"test"}, args...))
	return
}

// TestThresholdFlag parses the threshold flag of encode and split for real: --threshold or -T, a
// probability from 0.3 to 1, bounds included, 0.3 when not given; a value out of the range is
// refused by the flag itself, with the range.
func TestThresholdFlag(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		threshold float64
		valid     bool
	}{
		{"not given", nil, 0.3, true},
		{"the floor", []string{"--threshold", "0.3"}, 0.3, true},
		{"a score of 4 decimals", []string{"--threshold", "0.6123"}, 0.6123, true},
		{"alias", []string{"-T", "0.5"}, 0.5, true},
		{"the top", []string{"-T", "1"}, 1, true},
		{"under the floor", []string{"-T", "0.29"}, 0, false},
		{"above 1", []string{"--threshold", "1.01"}, 0, false},
		{"scdet's former default", []string{"-T", "10"}, 0, false},
		{"zero", []string{"-T", "0"}, 0, false},
		// Not a probability, and every comparison with it is false: a range check written as two
		// "out of range" comparisons lets it through, and the detection then keeps every cut
		{"NaN", []string{"-T", "NaN"}, 0, false},
		{"nan", []string{"--threshold", "nan"}, 0, false},
		{"infinity", []string{"-T", "+Inf"}, 0, false},
		{"minus infinity", []string{"-T", "-Inf"}, 0, false},
	} {
		threshold, err := parseThreshold(t, tc.args)
		if (err == nil) != tc.valid {
			t.Errorf("%s: expected valid %t, got error %v", tc.name, tc.valid, err)
			continue
		}
		if !tc.valid && !strings.Contains(err.Error(), "must be between 0.3 and 1") {
			t.Errorf("%s: expected the range in the error, got %s", tc.name, err)
		}
		if tc.valid && threshold != tc.threshold {
			t.Errorf("%s: expected %v, got %v", tc.name, tc.threshold, threshold)
		}
	}
}

// removedSceneFlags are the flags of the scene detection sptenc had with two detectors, a minimum
// segment length and a threshold search: no command defines them anymore.
var removedSceneFlags = []string{"detector", "min-segment-length", "L", "min-threshold", "max-threshold", "M"}

// runSptenc runs sptenc on the arguments given, in a process of its own (sptencMainEnv), with the
// environment variables given on top of the test's, and returns its output and its error.
func runSptenc(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(append(os.Environ(), sptencMainEnv+"=1"), env...)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// TestRemovedSceneFlags: no command defines the flags of the detector choice, the minimum segment
// length and the threshold search, by name or alias, and encode and split, run for real, refuse
// each of them as unknown. A threshold out of its range is refused before the source is read: the
// path given does not exist, and the error is the threshold's.
func TestRemovedSceneFlags(t *testing.T) {
	var commands []*cli.Command
	var walk func(cmd *cli.Command)
	walk = func(cmd *cli.Command) {
		commands = append(commands, cmd)
		for _, sub := range cmd.Commands {
			walk(sub)
		}
	}
	walk(rootCommand())
	for _, cmd := range commands {
		for _, flag := range cmd.Flags {
			for _, name := range flag.Names() {
				for _, removed := range removedSceneFlags {
					if name == removed {
						t.Errorf("%s defines --%s", cmd.Name, name)
					}
				}
			}
		}
	}
	missing := filepath.Join(t.TempDir(), "missing.mkv")
	for _, flag := range removedSceneFlags {
		dash := "--"
		if len(flag) == 1 {
			dash = "-"
		}
		for _, args := range [][]string{
			{"split", dash + flag, "1", missing, t.TempDir()},
			{"encode", dash + flag, "1", missing, filepath.Join(t.TempDir(), "out.mkv")},
		} {
			output, err := runSptenc(t, nil, args...)
			if err == nil || !strings.Contains(output, "flag provided but not defined: -"+flag) {
				t.Errorf("%v: expected the flag refused as unknown, got %v:\n%s", args, err, output)
			}
		}
	}
	for _, args := range [][]string{
		{"split", "-T", "0.2", missing, t.TempDir()},
		{"split", "--threshold", "1.5", "--list-scenes", missing},
		{"encode", "--threshold", "0.29", missing, filepath.Join(t.TempDir(), "out.mkv")},
		{"split", "-T", "NaN", "--list-scenes", missing},
		{"encode", "--threshold", "NaN", missing, filepath.Join(t.TempDir(), "out.mkv")},
	} {
		output, err := runSptenc(t, nil, args...)
		if err == nil || !strings.Contains(output, "must be between 0.3 and 1") || strings.Contains(output, "failed to access") {
			t.Errorf("%v: expected the threshold refused before the source is read, got %v:\n%s", args, err, output)
		}
	}
}
