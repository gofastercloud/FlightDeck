package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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
	watchLaunchdLabel      = "dev.flightdeck.watch"
	watchLaunchdPlistName  = "dev.flightdeck.watch.plist"
	watchSystemdUnitName   = "bsq-watch.service"
	watchSystemdRestartSec = 10
)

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

// RenderWatchSystemdUnit renders the Linux systemd --user service unit for `bsq watch`.
func RenderWatchSystemdUnit(binPath string) string {
	home, _ := os.UserHomeDir()
	return RenderWatchSystemdUnitWithEnv(binPath, home, bsq.BuildDaemonPATH(home, binPath, os.Getenv("PATH")))
}

// RenderWatchSystemdUnitWithEnv renders the Linux systemd --user service unit
// for `bsq watch` with explicit HOME and PATH environment variables.
func RenderWatchSystemdUnitWithEnv(binPath, home, pathEnv string) string {
	return fmt.Sprintf(`[Unit]
Description=BorderSquirrel Proactive GitHub Watcher
After=network-online.target

[Service]
Type=simple
%sExecStart=%s watch
Restart=on-failure
RestartSec=%d

[Install]
WantedBy=default.target
`, renderSystemdEnvBlock(home, pathEnv), binPath, watchSystemdRestartSec)
}

// RenderWatchLaunchdPlist renders the macOS launchd user agent plist for `bsq watch`.
func RenderWatchLaunchdPlist(binPath, logPath string) string {
	home, _ := os.UserHomeDir()
	return RenderWatchLaunchdPlistWithEnv(binPath, logPath, home, bsq.BuildDaemonPATH(home, binPath, os.Getenv("PATH")))
}

// RenderWatchLaunchdPlistWithEnv renders the macOS launchd user agent plist for
// `bsq watch` with explicit HOME and PATH environment variables.
func RenderWatchLaunchdPlistWithEnv(binPath, logPath, home, pathEnv string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>watch</string>
  </array>
%s  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, watchLaunchdLabel, xmlEscape(binPath), renderLaunchdEnvBlock(home, pathEnv), xmlEscape(logPath), xmlEscape(logPath))
}

func resolveWatchDaemonConfig(opts DaemonOptions) (targetOS, home, binPath, unitPath, content, logPath string, err error) {
	targetOS = opts.resolvedOS()
	home, err = opts.resolvedHome()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "", "", "", "", "", fmt.Errorf("resolve home directory: %w", err)
	}
	binPath = strings.TrimSpace(opts.BinPath)
	if binPath == "" {
		binPath, err = ResolveAbsoluteBinaryPath()
		if err != nil {
			return "", "", "", "", "", "", err
		}
	}
	getenv := opts.resolvedGetenv()
	wrapped := func(k string) string {
		if k == "HOME" && strings.TrimSpace(opts.Home) != "" {
			return opts.Home
		}
		v := getenv(k)
		if k == "HOME" && strings.TrimSpace(v) == "" && strings.TrimSpace(home) != "" {
			return home
		}
		return v
	}
	logPath = bsq.ResolveStateFile(wrapped, "watch.log")

	xdgConfig := strings.TrimSpace(opts.XDGConfigHome)
	if xdgConfig == "" {
		xdgConfig = strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	}

	daemonPATH := bsq.BuildDaemonPATH(home, binPath, getenv("PATH"))

	switch targetOS {
	case "darwin":
		unitPath = filepath.Join(home, "Library", "LaunchAgents", watchLaunchdPlistName)
		content = RenderWatchLaunchdPlistWithEnv(binPath, logPath, home, daemonPATH)
	case "linux":
		base := xdgConfig
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		unitPath = filepath.Join(base, "systemd", "user", watchSystemdUnitName)
		content = RenderWatchSystemdUnitWithEnv(binPath, home, daemonPATH)
	default:
		return "", "", "", "", "", "", fmt.Errorf("unsupported OS %q for daemon management (supported: darwin, linux)", targetOS)
	}
	return targetOS, home, binPath, unitPath, content, logPath, nil
}

// PrintWatchDaemon writes the generated launchd plist or systemd unit to stdout.
func PrintWatchDaemon(opts DaemonOptions) error {
	_, _, _, _, content, _, err := resolveWatchDaemonConfig(opts)
	if err != nil {
		return err
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	_, err = io.WriteString(out, content)
	return err
}

// InstallWatchDaemon writes and enables the `bsq watch` OS service unit.
func InstallWatchDaemon(ctx context.Context, opts DaemonOptions) error {
	targetOS, _, _, unitPath, content, logPath, err := resolveWatchDaemonConfig(opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return fmt.Errorf("create service directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", unitPath, err)
	}

	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	runner := opts.resolvedRunner()

	switch targetOS {
	case "darwin":
		domain := "gui/" + opts.resolvedUID()
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+watchLaunchdLabel)
		if cmdOut, err := runner.Run(ctx, nil, "launchctl", "bootstrap", domain, unitPath); err != nil {
			return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started launchd agent %s (%s)\n", watchLaunchdLabel, unitPath)
	case "linux":
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "enable", "--now", watchSystemdUnitName); err != nil {
			return fmt.Errorf("systemctl enable --now: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started systemd user unit %s (%s)\n", watchSystemdUnitName, unitPath)

		username := opts.resolvedUsername()
		lingerOut, lingerErr := runner.Run(ctx, nil, "loginctl", "show-user", username, "-p", "Linger")
		if lingerErr != nil || !strings.Contains(strings.ToLower(string(lingerOut)), "linger=yes") {
			fmt.Fprintf(out, "Note: linger is not enabled; to keep the service running after SSH logout, run:\n  sudo loginctl enable-linger %s\n", username)
		}
	}
	return nil
}

// UninstallWatchDaemon stops and removes the `bsq watch` OS service unit.
func UninstallWatchDaemon(ctx context.Context, opts DaemonOptions) error {
	targetOS, _, _, unitPath, _, _, err := resolveWatchDaemonConfig(opts)
	if err != nil {
		return err
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	runner := opts.resolvedRunner()

	switch targetOS {
	case "darwin":
		domain := "gui/" + opts.resolvedUID()
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+watchLaunchdLabel)
	case "linux":
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "disable", "--now", watchSystemdUnitName)
	}

	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", unitPath, err)
	}
	if targetOS == "linux" {
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload")
	}
	fmt.Fprintf(out, "Uninstalled %s (%s)\n", targetOS, unitPath)
	return nil
}

// Ensure time import is used if needed for future interval helpers.
var _ = time.Second
