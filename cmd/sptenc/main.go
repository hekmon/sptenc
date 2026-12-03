package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/hekmon/sptenc"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/transnetv2"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/liveterm/v2"
	"github.com/urfave/cli/v3"
)

// Global flag names
const (
	debugFlagName           = "debug"
	ffmpegPathFlagName      = "ffmpeg-path"
	ffprobePathFlagName     = "ffprobe-path"
	mkvpropeditPathFlagName = "mkvpropedit-path"
	licenseFlagName         = "license"
)

const (
	// terminal update freq
	updateUIFreq = 100 * time.Millisecond
)

func init() {
	// Align libs on update freq
	liveterm.RefreshInterval = updateUIFreq
	ffmpeg.StatsPeriod = updateUIFreq
	// --version: TransNetV2's notice below sptenc's version
	cli.VersionPrinter = printVersion
}

func main() {
	// Application-wide signal handling
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt,    // Ctrl+C (all platforms)
		syscall.SIGTERM, // systemd stop (Unix)
		syscall.SIGQUIT, // debug dump (Unix)
	)
	defer stop()

	// Start application
	if err := rootCommand().Run(ctx, os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL ERROR: %v\n", err)
		os.Exit(1)
	}
}

// rootCommand returns the sptenc command, its subcommands included.
func rootCommand() *cli.Command {
	return &cli.Command{
		Name:  linkedName(),
		Usage: "Split Encoder: a perceived-quality, VMAF-driven encoder",
		Description: "Split Encoder is a tool that performs scene-aware video encoding.\n\n" +
			"HOW IT WORKS\n" +
			"  1. Splits the input video into scene-aligned segments.\n" +
			"  2. Encodes each segment independently, searching for the highest QP\n" +
			"     (smallest file size) that still passes all enabled VMAF quality thresholds.\n" +
			"  3. Re-encodes at a lower QP if any threshold is not met.\n" +
			"  4. Merges all validated segments into the final output file.\n" +
			"  5. Embeds the final VMAF results as metadata tags.\n\n" +
			"TIME AND FILE SIZE\n" +
			"Every segment meets the target VMAF profile at the highest QP (smallest size) that passes.\n" +
			"Several QP candidates are encoded and measured per segment, where a standard encode makes a\n" +
			"single pass. The floor is the same with every encoder, and the encoder sets the time and the\n" +
			"size: a CPU encoder makes the smallest file, a GPU encoder a larger one in less time, how much\n" +
			"larger depending on the GPU encoder and on the content (see MANUAL.md, Encoders). Several\n" +
			"segments can be searched at once (--concurrent-segments), for the same output.\n\n" +
			"This is not the same as a single CRF pass followed by a whole-file VMAF check.\n" +
			"That approach only validates an average: one complex scene in an otherwise steady movie\n" +
			"can be destroyed while the overall result still looks acceptable. sptenc\n" +
			"enforces its quality floor on every single scene — no segment is accepted until\n" +
			"it passes all thresholds independently.\n\n" +
			"Use 'sptenc <command> --help' for detailed usage of any command.",
		Version: version(),
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:     debugFlagName,
				Aliases:  []string{"d"},
				Usage:    "print debug logs and keep temporary directory if any",
				Value:    false,
				OnlyOnce: true,
			},
			&cli.StringFlag{
				Name:     ffmpegPathFlagName,
				Usage:    "ffmpeg binary path",
				Value:    ffmpeg.FFMPEGBinary,
				OnlyOnce: true,
			},
			&cli.StringFlag{
				Name:     ffprobePathFlagName,
				Usage:    "ffprobe binary path",
				Value:    ffmpeg.FFProbeBinary,
				OnlyOnce: true,
			},
			&cli.StringFlag{
				Name:     mkvpropeditPathFlagName,
				Usage:    "mkvpropedit binary path",
				Value:    mkvtoolnix.MKVPropEdit,
				OnlyOnce: true,
			},
			&cli.BoolFlag{
				Name:     licenseFlagName,
				Usage:    "print the licences of sptenc and of TransNetV2, whose network and weights it embeds",
				OnlyOnce: true,
				Local:    true,
			},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			if cmd.String(ffmpegPathFlagName) != ffmpeg.FFMPEGBinary {
				ffmpeg.FFMPEGBinary = cmd.String(ffmpegPathFlagName)
				if cmd.Bool(debugFlagName) {
					fmt.Printf("DEBUG: using %s as custom ffmpeg path\n", shellescape.Quote(ffmpeg.FFMPEGBinary))
				}
			}
			if cmd.String(ffprobePathFlagName) != ffmpeg.FFProbeBinary {
				ffmpeg.FFProbeBinary = cmd.String(ffprobePathFlagName)
				if cmd.Bool(debugFlagName) {
					fmt.Printf("DEBUG: using %s as custom ffprobe path\n", shellescape.Quote(ffmpeg.FFProbeBinary))
				}
			}
			if cmd.String(mkvpropeditPathFlagName) != mkvtoolnix.MKVPropEdit {
				mkvtoolnix.MKVPropEdit = cmd.String(mkvpropeditPathFlagName)
				if cmd.Bool(debugFlagName) {
					fmt.Printf("DEBUG: using %s as custom mkvpropedit path\n", shellescape.Quote(mkvtoolnix.MKVPropEdit))
				}
			}
			return ctx, nil
		},
		// Without a command: the licences with --license, the help otherwise, as the root command
		// without an action of its own prints it (a name that is no command gets its error)
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Bool(licenseFlagName) {
				return printLicenses(cmd.Root().Writer)
			}
			if name := cmd.Args().First(); name != "" {
				return cli.ShowCommandHelp(ctx, cmd, name)
			}
			return cli.ShowRootCommandHelp(cmd)
		},
		Commands: []*cli.Command{
			// main
			encodeCommand,
			checkCommand,
			// tooling
			masterCommand,
			thresholdsCommand,
			splitCommand,
			concatCommand,
			remuxCommand,
			vmafCommand,
			cacheCommand,
			// advanced
			batchsearchCommand,
		},
	}
}

func linkedName() string {
	infos, ok := debug.ReadBuildInfo()
	if !ok {
		return "sptenc"
	}
	return liveterm.Hyperlink("https://"+infos.Main.Path, "sptenc")
}

// printVersion prints the version of sptenc, then the notice of TransNetV2, whose network and
// weights are embedded in the binary (its MIT licence requires the notice in every copy), and
// where the full texts are.
func printVersion(cmd *cli.Command) {
	w := cmd.Root().Writer
	fmt.Fprintf(w, "%v version %v\n", cmd.Root().Name, cmd.Root().Version)
	fmt.Fprintf(w, "TransNetV2 scene detection, built in: %s License, %s, weights SHA-256 %s\n",
		transnetv2.LicenseName, transnetv2.Copyright, transnetv2.WeightsSHA256)
	fmt.Fprintf(w, "Licence texts: sptenc --%s\n", licenseFlagName)
}

// printLicenses prints the LICENSE file of sptenc, then TransNetV2's licence file, each as it is
// committed, a title line before each.
func printLicenses(w io.Writer) error {
	_, err := fmt.Fprintf(w, "==> sptenc <==\n%s\n==> TransNetV2 (its network and weights, embedded in sptenc) <==\n%s",
		sptenc.License, transnetv2.License)
	return err
}

func version() string {
	infos, ok := debug.ReadBuildInfo()
	if !ok {
		return fmt.Sprintf("unknown (%s/%s)", runtime.GOOS, runtime.GOARCH)
	}
	return fmt.Sprintf("%s (%s, %s/%s)",
		infos.Main.Version, infos.GoVersion, runtime.GOOS, runtime.GOARCH,
	)
}
