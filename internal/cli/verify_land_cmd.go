package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
)

type visualModeFlag string

func (v *visualModeFlag) String() string {
	if v == nil || *v == "" {
		return "auto"
	}
	return string(*v)
}

func (v *visualModeFlag) Set(s string) error {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.EqualFold(trimmed, "true") {
		*v = "on"
		return nil
	}
	if strings.EqualFold(trimmed, "false") {
		*v = "off"
		return nil
	}
	norm, err := gate.ResolveVisualMode(trimmed)
	if err != nil {
		return err
	}
	*v = visualModeFlag(norm)
	return nil
}

func (v *visualModeFlag) IsBoolFlag() bool {
	return true
}

func verifyAndLandUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq verify-and-land <PR#> [flags]

Flags:
  --max-bounces N                        Maximum Critic bounce rounds before aborting (default 3)
  --format yaml|json                     Receipt output format (default yaml)
  --merge-policy auto|ci-green|human-approval  Merge policy override
  --workdir <dir>                        Repository working directory (default .)
  --dry-run                              Run Critic, MQ, and CI checks without commenting or merging
  --visual[=auto|on|off]                 Run visual-reviewer UI gate (auto on UI PRs; --visual sets on)
  --visual-cmd <cmd>                     Preview server command for visual-reviewer gate
  --visual-url <url>                     Preview URL for visual-reviewer gate`)
}

func runVerifyAndLandCmd(args []string, stdout, stderr io.Writer) int {
	return runVerifyAndLandCmdWithRunner(args, stdout, stderr, gate.RunVerifyAndLand)
}

func runVerifyAndLandCmdWithRunner(
	args []string,
	stdout, stderr io.Writer,
	runner func(context.Context, gate.VerifyAndLandOptions) (gate.VerifyAndLandReceipt, error),
) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if runner == nil {
		runner = gate.RunVerifyAndLand
	}

	fs := flag.NewFlagSet("verify-and-land", flag.ContinueOnError)
	fs.SetOutput(stderr)
	maxBouncesFlag := fs.Int("max-bounces", 0, "maximum Critic bounce rounds")
	formatFlag := fs.String("format", "yaml", "output format: yaml or json")
	policyFlag := fs.String("merge-policy", "", "merge policy: auto, ci-green, or human-approval")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	dryRunFlag := fs.Bool("dry-run", false, "run verification without commenting or merging")
	visualMode := visualModeFlag("auto")
	fs.Var(&visualMode, "visual", "run visual-reviewer UI gate: auto, on, or off (--visual sets on)")
	visualCmdFlag := fs.String("visual-cmd", "", "preview server command for visual-reviewer gate")
	visualURLFlag := fs.String("visual-url", "", "preview URL for visual-reviewer gate")

	// Support both `bsq verify-and-land <PR#> [flags]` and `bsq verify-and-land [flags] <PR#>`.
	var prNumber int
	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if n, err := strconv.Atoi(args[0]); err == nil && n > 0 {
			prNumber = n
			parseArgs = args[1:]
		}
	}

	if err := fs.Parse(parseArgs); err != nil {
		return 2
	}
	if prNumber <= 0 && fs.NArg() > 0 {
		n, err := strconv.Atoi(fs.Arg(0))
		if err != nil || n <= 0 {
			fmt.Fprintf(stderr, "bsq verify-and-land: invalid PR number %q\n", fs.Arg(0))
			return 2
		}
		prNumber = n
	}
	if prNumber <= 0 {
		verifyAndLandUsage(stderr)
		return 2
	}

	format := strings.ToLower(strings.TrimSpace(*formatFlag))
	if format == "" {
		format = "yaml"
	}
	if format != "yaml" && format != "json" {
		fmt.Fprintf(stderr, "bsq verify-and-land: unsupported --format %q (must be yaml or json)\n", *formatFlag)
		return 2
	}

	receipt, runErr := runner(context.Background(), gate.VerifyAndLandOptions{
		Workdir:       strings.TrimSpace(*workdirFlag),
		PRNumber:      prNumber,
		MaxBounces:    *maxBouncesFlag,
		MergePolicy:   bsq.MergePolicy(strings.TrimSpace(*policyFlag)),
		Format:        format,
		DryRun:        *dryRunFlag,
		Session:       bsq.ResolveSessionEnv(os.Getenv),
		VisualMode:    visualMode.String(),
		VisualCommand: strings.TrimSpace(*visualCmdFlag),
		VisualURL:     strings.TrimSpace(*visualURLFlag),
	})
	formatted, fmtErr := gate.FormatVerifyAndLandReceipt(receipt, format)
	if fmtErr != nil {
		fmt.Fprintf(stderr, "bsq verify-and-land: %v\n", fmtErr)
		return 1
	}
	_, _ = fmt.Fprint(stdout, formatted)
	if runErr != nil {
		return 1
	}
	return 0
}
