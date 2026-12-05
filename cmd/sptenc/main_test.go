package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/hekmon/sptenc/transnetv2"

	"github.com/urfave/cli/v3"
	"golang.org/x/sys/cpu"
)

// sptencMainEnv makes the test binary run sptenc itself (main), on the arguments given after its
// name: a command run in a process of its own, as a user runs it. The commands are values of the
// package whose flags remember having been set, so a command can only be run once in the process
// of the tests.
const sptencMainEnv = "SPTENC_TEST_RUN_MAIN"

// sptencBeforeEnv makes the test binary run sptenc on the arguments given after its name, as
// sptencMainEnv does, the action of the command its value names replaced by one printing
// beforeOnlyPassed: the start-up of that command (its flags, sptenc's and its own Before) run for
// real in a process of its own, without the work of the command.
const sptencBeforeEnv = "SPTENC_TEST_RUN_BEFORE"

// beforeOnlyPassed is what the action printed under sptencBeforeEnv prints.
const beforeOnlyPassed = "start-up passed, action not run"

// sptencBrightnessScorerEnv makes the scene detection of sptenc, run under sptencMainEnv, score
// each frame by its brightness (brightnessScorer) instead of running the network: the cuts of a
// clip made of flat bright frames among dark ones then fall where the test put them.
const sptencBrightnessScorerEnv = "SPTENC_TEST_BRIGHTNESS_SCORER"

func TestMain(m *testing.M) {
	if os.Getenv(sptencMainEnv) != "" {
		if os.Getenv(sptencBrightnessScorerEnv) != "" {
			sceneScorer = brightnessScorer
		}
		main()
		os.Exit(0)
	}
	if name := os.Getenv(sptencBeforeEnv); name != "" {
		os.Exit(runBeforeOnly(name))
	}
	os.Exit(m.Run())
}

// runBeforeOnly runs sptenc on the arguments of the process, the action of the command named
// replaced by one printing beforeOnlyPassed, and returns the exit status.
func runBeforeOnly(name string) int {
	root := rootCommand()
	found := false
	for _, command := range root.Commands {
		if command.Name == name {
			command.Action = func(ctx context.Context, cmd *cli.Command) error {
				fmt.Println(beforeOnlyPassed)
				return nil
			}
			found = true
		}
	}
	if !found {
		fmt.Fprintf(os.Stderr, "no command %q\n", name)
		return 2
	}
	if err := root.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL ERROR: %v\n", err)
		return 1
	}
	return 0
}

// TestVersion: --version prints the version of sptenc, then TransNetV2's notice (its licence, its
// copyright and the SHA-256 of the weights embedded), then which code computes the network (the NEON
// kernel on arm64 in the build with the kernels, the AVX2 kernel on amd64 when the CPU has AVX2),
// then where the licence texts are.
func TestVersion(t *testing.T) {
	var out bytes.Buffer
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = &out, &out
	if err := cmd.Run(t.Context(), []string{"sptenc", "--version"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], " version ") {
		t.Errorf("first line: not sptenc's version: %s", lines[0])
	}
	for _, want := range []string{"TransNetV2", "MIT", "Tomáš Souček", "2020",
		"bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("second line: %q missing: %s", want, lines[1])
		}
	}
	if want := kernelSentence(transnetv2.Kernel()); lines[2] != want {
		t.Errorf("third line: expected %q, got %q", want, lines[2])
	}
	if want := "TransNetV2 runs on its NEON assembly kernel"; runtime.GOARCH == "arm64" && kernelsBuild && lines[2] != want {
		t.Errorf("third line, on arm64 with the kernels: expected %q, got %q", want, lines[2])
	}
	if runtime.GOARCH == "amd64" && kernelsBuild {
		want := "TransNetV2 runs on its Go code, not accelerated: this CPU has no AVX2"
		if cpu.X86.HasAVX2 {
			want = "TransNetV2 runs on its AVX2 assembly kernel"
		}
		if lines[2] != want {
			t.Errorf("third line, on amd64 with the kernels, AVX2 %t: expected %q, got %q", cpu.X86.HasAVX2, want, lines[2])
		}
	}
	if !strings.Contains(lines[3], "--license") {
		t.Errorf("fourth line: --license missing: %s", lines[3])
	}
}

// TestKernelSentence: the two forms of the sentence telling which code computes TransNetV2.
func TestKernelSentence(t *testing.T) {
	for _, c := range []struct{ name, reason, want string }{
		{"NEON", "", "TransNetV2 runs on its NEON assembly kernel"},
		{"AVX2", "", "TransNetV2 runs on its AVX2 assembly kernel"},
		{"", "this CPU has no AVX2", "TransNetV2 runs on its Go code, not accelerated: this CPU has no AVX2"},
		{"", "no assembly kernel for riscv64 in this build",
			"TransNetV2 runs on its Go code, not accelerated: no assembly kernel for riscv64 in this build"},
	} {
		if got := kernelSentence(c.name, c.reason); got != c.want {
			t.Errorf("kernelSentence(%q, %q): expected %q, got %q", c.name, c.reason, c.want, got)
		}
	}
}

// TestLicense: --license prints sptenc's LICENSE file, then TransNetV2's licence file committed next
// to its weights, each byte for byte.
func TestLicense(t *testing.T) {
	var out bytes.Buffer
	cmd := rootCommand()
	cmd.Writer, cmd.ErrWriter = &out, &out
	if err := cmd.Run(t.Context(), []string{"sptenc", "--license"}); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, path := range []string{"../../LICENSE", "../../transnetv2/transnetv2.LICENSE"} {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(text))
	}
	first := strings.Index(out.String(), texts[0])
	second := strings.LastIndex(out.String(), texts[1])
	if first < 0 || second < 0 || second < first+len(texts[0]) {
		t.Errorf("expected sptenc's LICENSE then TransNetV2's, byte for byte, got:\n%s", out.String())
	}
	if strings.Contains(out.String(), "NAME:") {
		t.Errorf("the help printed with the licences:\n%s", out.String())
	}
}
