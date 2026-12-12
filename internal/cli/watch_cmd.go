package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
)

type gateWatchVerifier struct{}

func (gateWatchVerifier) VerifyPR(ctx context.Context, req fleet.WatchVerifyRequest) (fleet.WatchVerifyReceipt, error) {
	receipt, err := gate.RunVerifyAndLand(ctx, gate.VerifyAndLandOptions{
		Workdir: req.Workdir, PRNumber: req.PRNumber, TaskID: req.TaskID,
		MergePolicy: req.MergePolicy, DryRun: req.DryRun, Session: req.Session,
		Getenv: req.Getenv, Now: req.Now,
	})
	return fleet.WatchVerifyReceipt{
		PR: receipt.PR, HeadSHA: receipt.HeadSHA, Status: receipt.Status, CriticVerdict: receipt.CriticVerdict,
		CIStatus: receipt.CIStatus, Bounces: receipt.Bounces, Merged: receipt.Merged,
		EscalationCard: receipt.EscalationCard,
	}, err
}

const (
	watchLaunchdLabel      = "dev.bordersquirrel.watch"
	watchLaunchdPlistName  = "dev.bordersquirrel.watch.plist"
	watchSystemdUnitName   = "bordersquirrel-watch.service"
	watchSystemdRestartSec = 10
)

// WatchDaemonSpec returns the canonical DaemonSpec for `bsq watch`.
func WatchDaemonSpec() bsq.DaemonSpec {
	return bsq.DaemonSpec{
		Label:              watchLaunchdLabel,
		LegacyLabels:       []string{"dev.flightdeck.watch"},
		SystemdUnit:        watchSystemdUnitName,
		LegacySystemdUnits: []string{"bsq-watch.service", "flightdeck-watch.service"},
		Description:        "BorderSquirrel Proactive GitHub Watcher",
		Args:               []string{"watch"},
		LogFile:            "watch.log",
		Restart:            "on-failure",
		RestartSec:         watchSystemdRestartSec,
	}
}

func watchUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  bsq watch [flags]
  bsq watch daemon <print|install|uninstall>

Flags:
  --workdir <dir>          Repository working directory (default .)
  --repos owner/repo,...   Comma-separated GitHub repositories to watch
  --interval <duration>    Polling interval (default 60s)
  --label <label>          Issue label to watch (default bsq:ready)
  --max-concurrent <n>     Maximum concurrent worker dispatches (default 2)
  --once                   Run a single poll cycle and exit
  --dry-run                Observe events without dispatching workers or merging
  --json                   Emit JSON output (for --once)`)
}

func runWatchCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	if len(args) > 0 && args[0] == "daemon" {
		return runWatchDaemonCmd(args[1:], stdout, stderr, DaemonOptions{Stdout: stdout})
	}

	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { watchUsage(stderr) }
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	reposFlag := fs.String("repos", "", "comma-separated owner/repo list")
	intervalFlag := fs.Duration("interval", 0, "polling interval")
	labelFlag := fs.String("label", "", "issue label to watch")
	maxConcFlag := fs.Int("max-concurrent", 0, "maximum concurrent dispatches")
	onceFlag := fs.Bool("once", false, "run a single poll cycle and exit")
	dryRunFlag := fs.Bool("dry-run", false, "observe events without dispatching workers")
	jsonFlag := fs.Bool("json", false, "emit JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	var repos []string
	if strings.TrimSpace(*reposFlag) != "" {
		repos = bsq.ParseRepoList(*reposFlag)
	}

	watcher, err := fleet.NewWatcher(fleet.WatchOptions{
		Workdir:        strings.TrimSpace(*workdirFlag),
		Repos:          repos,
		Interval:       *intervalFlag,
		Label:          strings.TrimSpace(*labelFlag),
		MaxConcurrent:  *maxConcFlag,
		DryRun:         *dryRunFlag,
		Session:        bsq.ResolveSessionEnv(os.Getenv),
		Verifier:       gateWatchVerifier{},
		FleetWakeSweep: true,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq watch: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *onceFlag {
		sum, err := watcher.RunWatchOnce(ctx)
		if *jsonFlag {
			data, mErr := json.MarshalIndent(sum, "", "  ")
			if mErr != nil {
				fmt.Fprintf(stderr, "bsq watch: %v\n", mErr)
				return 1
			}
			_, _ = fmt.Fprintln(stdout, string(data))
		} else {
			_, _ = fmt.Fprintf(stdout, "watch pass: repos=%s observed=%d skipped=%d dispatched=%d buzzed=%d errors=%d\n",
				strings.Join(sum.Repos, ","), sum.Observed, sum.SkippedDup, sum.Dispatched, sum.Buzzed, sum.Errors)
		}
		if err != nil {
			fmt.Fprintf(stderr, "bsq watch: %v\n", err)
			return 1
		}
		return 0
	}

	cfg := watcher.Config()
	_, _ = fmt.Fprintf(stdout, "bsq watch started (repos=%s interval=%s label=%s max_concurrent=%d)\n",
		strings.Join(cfg.Repos, ","), cfg.Interval, cfg.Label, cfg.MaxConcurrent)
	if err := watcher.RunWatchLoop(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(stderr, "bsq watch: %v\n", err)
		return 1
	}
	return 0
}

func runWatchDaemonCmd(args []string, stdout, stderr io.Writer, opts DaemonOptions) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if opts.Stdout == nil {
		opts.Stdout = stdout
	}

	if len(args) == 0 {
		watchUsage(stderr)
		return 2
	}
	sub := args[0]
	if sub == "-h" || sub == "--help" || sub == "help" {
		watchUsage(stdout)
		return 0
	}

	switch sub {
	case "print":
		if err := PrintWatchDaemon(opts); err != nil {
			fmt.Fprintf(stderr, "bsq watch daemon print: %v\n", err)
			return 1
		}
		return 0
	case "install":
		if err := InstallWatchDaemon(context.Background(), opts); err != nil {
			fmt.Fprintf(stderr, "bsq watch daemon install: %v\n", err)
			return 1
		}
		return 0
	case "uninstall":
		if err := UninstallWatchDaemon(context.Background(), opts); err != nil {
			fmt.Fprintf(stderr, "bsq watch daemon uninstall: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "bsq watch daemon: unknown action %q (expected print, install, or uninstall)\n", sub)
		return 2
	}
}

// PrintWatchDaemon writes the generated launchd plist or systemd unit to stdout.
func PrintWatchDaemon(opts DaemonOptions) error {
	return bsq.PrintDaemon(WatchDaemonSpec(), opts)
}

// InstallWatchDaemon writes and enables the `bsq watch` OS service unit.
func InstallWatchDaemon(ctx context.Context, opts DaemonOptions) error {
	return bsq.InstallDaemon(ctx, WatchDaemonSpec(), opts)
}

// UninstallWatchDaemon stops and removes the `bsq watch` OS service unit.
func UninstallWatchDaemon(ctx context.Context, opts DaemonOptions) error {
	return bsq.UninstallDaemon(ctx, WatchDaemonSpec(), opts)
}
