package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/hekmon/sptenc"
	"github.com/hekmon/sptenc/childprocess"
	"github.com/hekmon/sptenc/dovitool"
	"github.com/hekmon/sptenc/ffmpeg"
	"github.com/hekmon/sptenc/hdr10plustool"
	"github.com/hekmon/sptenc/mkvtoolnix"
	"github.com/hekmon/sptenc/transnetv2"

	"al.essio.dev/pkg/shellescape"
	"github.com/hekmon/liveterm/v2"
	"github.com/urfave/cli/v3"
)

// Global flag names
const (
	debugFlagName             = "debug"
	ffmpegPathFlagName        = "ffmpeg-path"
	ffprobePathFlagName       = "ffprobe-path"
	mkvpropeditPathFlagName   = "mkvpropedit-path"
	doviToolPathFlagName      = "dovi-tool-path"
	hdr10PlusToolPathFlagName = "hdr10plus-tool-path"
	licenseFlagName           = "license"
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
	// Before any process is started: on Windows, the job that ends every process sptenc starts when
	// sptenc ends, killed without notice included (on Linux each start carries it, see
	// childprocess). Without it the run goes on, its children outliving a kill.
	if setsUpProcess(os.Args) {
		if err := childprocess.SetUpProcess(); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to make the processes sptenc starts end with it: %v\n", err)
		}
	}
	// Application-wide signal handling
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt,    // Ctrl+C (all platforms)
		syscall.SIGTERM, // systemd stop (Unix)
		syscall.SIGQUIT, // debug dump (Unix)
	)
	defer stop()

	// Start application
	root := rootCommand()
	err := root.Run(ctx, os.Args)
	if status := reportRunEnd(ctx, os.Stderr, err, root.Bool(debugFlagName)); status != 0 {
		os.Exit(status)
	}
}

// reportRunEnd prints on w what main says of the error err the root command's Run returned, ctx the
// context Run was given and debug the value of --debug once Run returned, and returns the exit
// status: 0 for no error and for the licences printed (errLicensesPrinted, checked first: it is no
// failure), 1 otherwise.
//
// A run whose context was cancelled, which only a signal does (signal.NotifyContext in main), prints
// "Interrupted: " and the cause of the cancel, the signal's own description ("interrupt signal
// received" for a Ctrl+C), instead of "FATAL ERROR: ": the error Run returns then is what the cancel
// did, a child killed by its context failing with "signal: killed" on Unix and "exit status 1" on
// Windows, and printed as a failure it read as a crash of ffmpeg where the user had asked the run to
// stop. The context is the fact, not the error's text, which depends on the platform and on which
// child died first. The status stays 1, what scripts and the runs measured on Windows see. The error
// is printed below that line with --debug alone, prefixed "DEBUG: ": a run that failed on its own
// while a signal arrived (a crash racing the Ctrl+C, a Ctrl+C during the cleanup of a failure) prints
// "Interrupted: " too, and --debug is how its error is still seen. The prefix covers the first line
// of the error alone: the ffmpeg command line the encoder functions add to theirs follows without it.
//
// Rejected: a status of 130 (128 + SIGINT) for an interruption. It would change what the scripts
// running sptenc see, for a convention Windows does not have.
func reportRunEnd(ctx context.Context, w io.Writer, err error, debug bool) (status int) {
	switch {
	case err == nil, errors.Is(err, errLicensesPrinted):
		return 0
	case ctx.Err() != nil:
		fmt.Fprintf(w, "Interrupted: %v\n", context.Cause(ctx))
		if debug {
			fmt.Fprintf(w, "DEBUG: %v\n", err)
		}
	default:
		fmt.Fprintf(w, "FATAL ERROR: %v\n", err)
	}
	return 1
}

// setsUpProcess reports whether main sets the process up (childprocess.SetUpProcess) for the
// arguments args: every run but the child process of a detection, which sptenc starts with
// probabilitiesCommandName as its first argument (runNetworkInChild). That child starts no process,
// and it is in sptenc's job already: a job of its own would end nothing more, and its failure
// would add a second line to sptenc's with --debug, which shows the child's standard error.
func setsUpProcess(args []string) bool {
	return len(args) < 2 || args[1] != probabilitiesCommandName
}

// errLicensesPrinted is what the Before of the root command returns once it printed the licences
// (--license): it stops the run there, before any command, and main ends on it with status 0,
// printing nothing more. The library handles its own --version that way, printing and running no
// command, but has no such hook for a flag of ours: an error returned by a Before is the one way to
// stop before the command it would run, and an error the library takes for an exit code (cli.Exit)
// would end the process from inside Run.
//
// The library calls that Before once the flags of the command given are parsed: a run whose parsing
// ends there (the help of a command, a flag it does not know, a value a flag refuses) prints no
// licence.
var errLicensesPrinted = errors.New("licences printed")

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
			"  4. Measures the banding the encoder added at that QP, and lowers it while the banding\n" +
			"     exceeds its thresholds.\n" +
			"  5. Merges the segments into the final output file.\n" +
			"  6. Embeds the final VMAF and banding results as metadata tags.\n\n" +
			"TIME AND FILE SIZE\n" +
			"Every segment is kept at the highest QP (smallest size) found to pass. One that no QP of the\n" +
			"encoder makes pass is kept as a best effort, which the run says.\n" +
			"Several QP candidates are encoded and measured per segment, where a standard encode makes a\n" +
			"single pass. The floor is the same with every encoder, and the encoder sets the time and the\n" +
			"size: a CPU encoder makes the smallest file, a GPU encoder a larger one in less time, how much\n" +
			"larger depending on the GPU encoder and on the content (see MANUAL.md, Encoders). Several\n" +
			"segments can be searched at once (--concurrent-segments), for the same quality floor.\n\n" +
			"This is not the same as a single CRF pass followed by a whole-file VMAF check.\n" +
			"That approach only validates an average: one complex scene in an otherwise steady movie\n" +
			"can be destroyed while the overall result still looks acceptable. sptenc\n" +
			"checks its quality floor on every single scene, each segment being measured on its own\n" +
			"against all thresholds.\n\n" +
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
				Name:        mkvpropeditPathFlagName,
				Usage:       "mkvpropedit binary path",
				Value:       mkvtoolnix.MKVPropEdit,
				DefaultText: mkvpropeditDefaultText(),
				OnlyOnce:    true,
			},
			&cli.StringFlag{
				Name:     doviToolPathFlagName,
				Usage:    "dovi_tool binary path, optional: encode keeps a source's Dolby Vision with it",
				Value:    dovitool.Binary,
				OnlyOnce: true,
			},
			&cli.StringFlag{
				Name:     hdr10PlusToolPathFlagName,
				Usage:    "hdr10plus_tool binary path, optional: encode keeps a source's HDR10+ with it",
				Value:    hdr10plustool.Binary,
				OnlyOnce: true,
			},
			&cli.BoolFlag{
				Name:     licenseFlagName,
				Usage:    "print the licences of sptenc and of TransNetV2, whose network and weights it embeds",
				OnlyOnce: true,
				Local:    true,
			},
		},
		// Before runs before any command and before the root's own action: --license prints the
		// licences and stops the run there, so that no command runs (see errLicensesPrinted)
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			if cmd.Bool(licenseFlagName) {
				if err := printLicenses(cmd.Root().Writer); err != nil {
					return ctx, err
				}
				return ctx, errLicensesPrinted
			}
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
			} else if mkvtoolnix.MKVPropEdit == mkvtoolnix.InstallerMKVPropEdit && cmd.Bool(debugFlagName) {
				fmt.Printf("DEBUG: using %s, the PATH holding no mkvpropedit\n", shellescape.Quote(mkvtoolnix.MKVPropEdit))
			}
			if cmd.String(doviToolPathFlagName) != dovitool.Binary {
				dovitool.Binary = cmd.String(doviToolPathFlagName)
				if cmd.Bool(debugFlagName) {
					fmt.Printf("DEBUG: using %s as custom dovi_tool path\n", shellescape.Quote(dovitool.Binary))
				}
			}
			if cmd.String(hdr10PlusToolPathFlagName) != hdr10plustool.Binary {
				hdr10plustool.Binary = cmd.String(hdr10PlusToolPathFlagName)
				if cmd.Bool(debugFlagName) {
					fmt.Printf("DEBUG: using %s as custom hdr10plus_tool path\n", shellescape.Quote(hdr10plustool.Binary))
				}
			}
			return ctx, nil
		},
		// Without a command: the help, as the root command without an action of its own prints it
		// (a name that is no command gets its error); --license never comes here, see Before
		Action: func(ctx context.Context, cmd *cli.Command) error {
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
			splitCommand,
			concatCommand,
			remuxCommand,
			vmafCommand,
			cacheCommand,
			// hidden: run by sptenc itself, for the scene detection
			probabilitiesCommand,
		},
	}
}

// mkvpropeditDefaultText is the default --mkvpropedit-path shows in the help: on Windows the two
// places looked at, the PATH then where the installer of MKVToolNix puts it, not the one found on
// the machine the help is printed on; elsewhere nothing, the help showing the value, mkvpropedit,
// looked up in the PATH as ffmpeg and ffprobe are.
func mkvpropeditDefaultText() string {
	if mkvtoolnix.InstallerMKVPropEdit == "" {
		return ""
	}
	return "mkvpropedit in the PATH, else " + mkvtoolnix.InstallerMKVPropEdit
}

func linkedName() string {
	infos, ok := debug.ReadBuildInfo()
	if !ok {
		return "sptenc"
	}
	return liveterm.Hyperlink("https://"+infos.Main.Path, "sptenc")
}

// printVersion prints the version of sptenc, then the notice of TransNetV2, whose network and
// weights are embedded in the binary (its MIT licence requires the notice in every copy), then
// which code computes the network in this binary (kernelSentence), and where the full texts are.
func printVersion(cmd *cli.Command) {
	w := cmd.Root().Writer
	fmt.Fprintf(w, "%v version %v\n", cmd.Root().Name, cmd.Root().Version)
	fmt.Fprintf(w, "TransNetV2 scene detection, built in: %s License, %s, weights SHA-256 %s\n",
		transnetv2.LicenseName, transnetv2.Copyright, transnetv2.WeightsSHA256)
	fmt.Fprintln(w, kernelSentence(transnetv2.Kernel()))
	fmt.Fprintf(w, "Licence texts: sptenc --%s\n", licenseFlagName)
}

// kernelSentence tells which code computes TransNetV2, from what transnetv2.Kernel returns: the
// name of its assembly kernel, or the reason it runs on its Go code alone. The Go code gives the
// same results, more slowly: running on it is the normal state of a platform without a kernel, so
// the sentence is a plain line, not a warning, and it gives no figure: the ratios measured are those
// of two machines (BENCHMARKS.md, TransNetV2's speed) and say nothing of another. It is printed by
// --version and before every detection, not by check, which lists the programs sptenc runs and names
// no detector.
func kernelSentence(name, reason string) string {
	if name != "" {
		return "TransNetV2 runs on its " + name + " assembly kernel"
	}
	return "TransNetV2 runs on its Go code, not accelerated: " + reason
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
