package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

const (
	ordersLaunchdLabel     = "dev.flightdeck.orders"
	ordersLaunchdPlistName = "dev.flightdeck.orders.plist"
	ordersSystemdService   = "bsq-orders.service"
	ordersSystemdTimer     = "bsq-orders.timer"
	defaultOrdersInterval  = time.Hour
)

func ordersUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  bsq orders list [--workdir <dir>] [--file <path>] [--json]
  bsq orders run [--workdir <dir>] [--file <path>] [--name <order>] [--all] [--due] [--dry-run] [--json]
  bsq orders daemon <print|install|uninstall> [--interval 1h]`)
}

func runOrdersCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		ordersUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]
	if sub == "-h" || sub == "--help" || sub == "help" {
		ordersUsage(stdout)
		return 0
	}

	switch sub {
	case "list":
		return runOrdersListCmd(rest, stdout, stderr)
	case "run":
		return runOrdersRunCmd(rest, stdout, stderr)
	case "daemon":
		return runOrdersDaemonCmd(rest, stdout, stderr, DaemonOptions{Stdout: stdout})
	default:
		fmt.Fprintf(stderr, "bsq orders: unknown subcommand %q\n", sub)
		ordersUsage(stderr)
		return 2
	}
}

func runOrdersListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("orders list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	fileFlag := fs.String("file", "", "orders JSON file path")
	jsonFlag := fs.Bool("json", false, "emit JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	entries, path, fromDefault, err := flightdeck.ListOrdersWithStatus(flightdeck.OrdersRunOptions{
		Workdir: strings.TrimSpace(*workdirFlag),
		File:    strings.TrimSpace(*fileFlag),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq orders list: %v\n", err)
		return 1
	}

	if *jsonFlag {
		payload := struct {
			File        string                    `json:"file"`
			FromDefault bool                      `json:"from_default"`
			Orders      []flightdeck.OrderListEntry `json:"orders"`
		}{
			File:        path,
			FromDefault: fromDefault,
			Orders:      entries,
		}
		data, mErr := json.MarshalIndent(payload, "", "  ")
		if mErr != nil {
			fmt.Fprintf(stderr, "bsq orders list: %v\n", mErr)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, string(data))
		return 0
	}

	source := path
	if fromDefault {
		source = "built-in defaults (no orders.json)"
	}
	_, _ = fmt.Fprintf(stdout, "Orders (%s):\n", source)
	for _, e := range entries {
		lastStr := "never"
		if e.LastRun != nil {
			lastStr = e.LastRun.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(stdout, "  %-22s kind=%-20s interval=%-6s enabled=%-5v due=%-5v last=%s\n",
			e.Name, e.Kind, e.Interval, e.IsEnabled(), e.Due, lastStr)
	}
	return 0
}

func runOrdersRunCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("orders run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	fileFlag := fs.String("file", "", "orders JSON file path")
	nameFlag := fs.String("name", "", "run a specific named order")
	allFlag := fs.Bool("all", false, "run all enabled orders")
	dueFlag := fs.Bool("due", false, "run only orders due according to ledger history")
	dryRunFlag := fs.Bool("dry-run", false, "preview orders without executing or recording")
	jsonFlag := fs.Bool("json", false, "emit JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	results, err := flightdeck.RunOrders(context.Background(), flightdeck.OrdersRunOptions{
		Workdir: strings.TrimSpace(*workdirFlag),
		File:    strings.TrimSpace(*fileFlag),
		Name:    strings.TrimSpace(*nameFlag),
		All:     *allFlag,
		DueOnly: *dueFlag,
		DryRun:  *dryRunFlag,
		Session: flightdeck.ResolveSessionEnv(os.Getenv),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq orders run: %v\n", err)
		return 1
	}

	if *jsonFlag {
		data, mErr := json.MarshalIndent(results, "", "  ")
		if mErr != nil {
			fmt.Fprintf(stderr, "bsq orders run: %v\n", mErr)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, string(data))
	} else {
		if len(results) == 0 {
			_, _ = fmt.Fprintln(stdout, "no matching orders to run")
		}
		for _, r := range results {
			_, _ = fmt.Fprintf(stdout, "%s (%s): status=%s duration=%dms %s\n",
				r.OrderName, r.Kind, r.Status, r.DurationMs, r.Summary)
		}
	}

	for _, r := range results {
		if r.Status == "error" {
			return 1
		}
	}
	return 0
}

func runOrdersDaemonCmd(args []string, stdout, stderr io.Writer, opts DaemonOptions) int {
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
		ordersUsage(stderr)
		return 2
	}

	sub := args[0]
	if sub == "-h" || sub == "--help" || sub == "help" {
		ordersUsage(stdout)
		return 0
	}

	fs := flag.NewFlagSet("orders daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	intervalFlag := fs.Duration("interval", defaultOrdersInterval, "timer interval for due orders")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	interval := *intervalFlag
	if interval <= 0 {
		interval = defaultOrdersInterval
	}

	switch sub {
	case "print":
		if err := PrintOrdersDaemon(opts, interval); err != nil {
			fmt.Fprintf(stderr, "bsq orders daemon print: %v\n", err)
			return 1
		}
		return 0
	case "install":
		if err := InstallOrdersDaemon(context.Background(), opts, interval); err != nil {
			fmt.Fprintf(stderr, "bsq orders daemon install: %v\n", err)
			return 1
		}
		return 0
	case "uninstall":
		if err := UninstallOrdersDaemon(context.Background(), opts, interval); err != nil {
			fmt.Fprintf(stderr, "bsq orders daemon uninstall: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "bsq orders daemon: unknown action %q (expected print, install, or uninstall)\n", sub)
		return 2
	}
}

// RenderOrdersSystemdService renders the Linux systemd --user oneshot service unit for `bsq orders run --due`.
func RenderOrdersSystemdService(binPath string) string {
	return fmt.Sprintf(`[Unit]
Description=BorderSquirrel Maintenance Orders Runner
After=network-online.target

[Service]
Type=oneshot
ExecStart=%s orders run --due
`, binPath)
}

// RenderOrdersSystemdTimer renders the Linux systemd --user timer unit for `bsq orders`.
func RenderOrdersSystemdTimer(interval time.Duration) string {
	if interval <= 0 {
		interval = defaultOrdersInterval
	}
	return fmt.Sprintf(`[Unit]
Description=BorderSquirrel Maintenance Orders Timer

[Timer]
OnBootSec=2m
OnUnitActiveSec=%s
Persistent=true

[Install]
WantedBy=timers.target
`, interval.String())
}

// RenderOrdersLaunchdPlist renders the macOS launchd user agent plist for `bsq orders run --due`.
func RenderOrdersLaunchdPlist(binPath, logPath string, interval time.Duration) string {
	secs := int(interval.Seconds())
	if secs <= 0 {
		secs = int(defaultOrdersInterval.Seconds())
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>orders</string>
    <string>run</string>
    <string>--due</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>StartInterval</key>
  <integer>%d</integer>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, ordersLaunchdLabel, xmlEscape(binPath), secs, xmlEscape(logPath), xmlEscape(logPath))
}

func resolveOrdersDaemonConfig(opts DaemonOptions, interval time.Duration) (targetOS, home, binPath, servicePath, timerPath, serviceContent, timerContent, logPath string, err error) {
	targetOS = opts.resolvedOS()
	home, err = opts.resolvedHome()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "", "", "", "", "", "", "", fmt.Errorf("resolve home directory: %w", err)
	}
	binPath = strings.TrimSpace(opts.BinPath)
	if binPath == "" {
		binPath, err = ResolveAbsoluteBinaryPath()
		if err != nil {
			return "", "", "", "", "", "", "", "", err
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
	logPath = flightdeck.ResolveStateFile(wrapped, "orders.log")

	xdgConfig := strings.TrimSpace(opts.XDGConfigHome)
	if xdgConfig == "" {
		xdgConfig = strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	}

	switch targetOS {
	case "darwin":
		servicePath = filepath.Join(home, "Library", "LaunchAgents", ordersLaunchdPlistName)
		serviceContent = RenderOrdersLaunchdPlist(binPath, logPath, interval)
	case "linux":
		base := xdgConfig
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		systemdDir := filepath.Join(base, "systemd", "user")
		servicePath = filepath.Join(systemdDir, ordersSystemdService)
		timerPath = filepath.Join(systemdDir, ordersSystemdTimer)
		serviceContent = RenderOrdersSystemdService(binPath)
		timerContent = RenderOrdersSystemdTimer(interval)
	default:
		return "", "", "", "", "", "", "", "", fmt.Errorf("unsupported OS %q for daemon management (supported: darwin, linux)", targetOS)
	}
	return targetOS, home, binPath, servicePath, timerPath, serviceContent, timerContent, logPath, nil
}

// PrintOrdersDaemon writes the generated launchd plist or systemd service+timer to stdout.
func PrintOrdersDaemon(opts DaemonOptions, interval time.Duration) error {
	targetOS, _, _, _, _, serviceContent, timerContent, _, err := resolveOrdersDaemonConfig(opts, interval)
	if err != nil {
		return err
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	if targetOS == "linux" {
		_, err = fmt.Fprintf(out, "# %s\n%s\n# %s\n%s", ordersSystemdService, serviceContent, ordersSystemdTimer, timerContent)
		return err
	}
	_, err = io.WriteString(out, serviceContent)
	return err
}

// InstallOrdersDaemon writes and enables the `bsq orders` OS service/timer units.
func InstallOrdersDaemon(ctx context.Context, opts DaemonOptions, interval time.Duration) error {
	targetOS, _, _, servicePath, timerPath, serviceContent, timerContent, logPath, err := resolveOrdersDaemonConfig(opts, interval)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(servicePath), 0o755); err != nil {
		return fmt.Errorf("create service directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	if err := os.WriteFile(servicePath, []byte(serviceContent), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", servicePath, err)
	}
	if timerPath != "" {
		if err := os.WriteFile(timerPath, []byte(timerContent), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", timerPath, err)
		}
	}

	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	runner := opts.resolvedRunner()

	switch targetOS {
	case "darwin":
		domain := "gui/" + opts.resolvedUID()
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+ordersLaunchdLabel)
		if cmdOut, err := runner.Run(ctx, nil, "launchctl", "bootstrap", domain, servicePath); err != nil {
			return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started launchd agent %s (%s)\n", ordersLaunchdLabel, servicePath)
	case "linux":
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "enable", "--now", ordersSystemdTimer); err != nil {
			return fmt.Errorf("systemctl enable --now: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started systemd user timer %s (%s)\n", ordersSystemdTimer, timerPath)

		username := opts.resolvedUsername()
		lingerOut, lingerErr := runner.Run(ctx, nil, "loginctl", "show-user", username, "-p", "Linger")
		if lingerErr != nil || !strings.Contains(strings.ToLower(string(lingerOut)), "linger=yes") {
			fmt.Fprintf(out, "Note: linger is not enabled; to keep the timer running after SSH logout, run:\n  sudo loginctl enable-linger %s\n", username)
		}
	}
	return nil
}

// UninstallOrdersDaemon stops and removes the `bsq orders` OS service/timer units.
func UninstallOrdersDaemon(ctx context.Context, opts DaemonOptions, interval time.Duration) error {
	targetOS, _, _, servicePath, timerPath, _, _, _, err := resolveOrdersDaemonConfig(opts, interval)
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
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+ordersLaunchdLabel)
	case "linux":
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "disable", "--now", ordersSystemdTimer)
	}

	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", servicePath, err)
	}
	if timerPath != "" {
		if err := os.Remove(timerPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", timerPath, err)
		}
	}
	if targetOS == "linux" {
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload")
	}
	fmt.Fprintf(out, "Uninstalled %s (%s)\n", targetOS, servicePath)
	return nil
}
