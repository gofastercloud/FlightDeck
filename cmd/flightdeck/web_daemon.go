package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	launchdServiceLabel = "dev.flightdeck.web"
	launchdPlistName    = "dev.flightdeck.web.plist"
	systemdUnitName     = "flightdeck-web.service"
	systemdRestartSec   = 3
)

// DaemonOptions configures installation, removal, or rendering of the
// always-on `flightdeck web serve` OS service unit.
type DaemonOptions struct {
	GOOS          string
	Home          string
	XDGConfigHome string
	Getenv        func(string) string
	BinPath       string
	UID           string
	Username      string
	Runner        WebCommandRunner
	Stdout        io.Writer
}

func (o DaemonOptions) resolvedOS() string {
	if strings.TrimSpace(o.GOOS) != "" {
		return strings.TrimSpace(o.GOOS)
	}
	return runtime.GOOS
}

func (o DaemonOptions) resolvedGetenv() func(string) string {
	if o.Getenv != nil {
		return o.Getenv
	}
	return os.Getenv
}

func (o DaemonOptions) resolvedHome() (string, error) {
	if strings.TrimSpace(o.Home) != "" {
		return strings.TrimSpace(o.Home), nil
	}
	if h := strings.TrimSpace(o.resolvedGetenv()("HOME")); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

func (o DaemonOptions) resolvedRunner() WebCommandRunner {
	if o.Runner != nil {
		return o.Runner
	}
	return execWebCommandRunner{}
}

func (o DaemonOptions) resolvedUID() string {
	if strings.TrimSpace(o.UID) != "" {
		return strings.TrimSpace(o.UID)
	}
	return strconv.Itoa(os.Getuid())
}

func (o DaemonOptions) resolvedUsername() string {
	if strings.TrimSpace(o.Username) != "" {
		return strings.TrimSpace(o.Username)
	}
	if u := strings.TrimSpace(o.resolvedGetenv()("USER")); u != "" {
		return u
	}
	if cur, err := user.Current(); err == nil && cur.Username != "" {
		return cur.Username
	}
	return "user"
}

// ResolveAbsoluteBinaryPath resolves the absolute, symlink-free path to the
// current flightdeck executable.
func ResolveAbsoluteBinaryPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err == nil && resolved != "" {
		exe = resolved
	}
	return filepath.Abs(exe)
}

// WebLogPath returns the log file path for the background web daemon:
// $XDG_STATE_HOME/flightdeck/web.log (falling back to ~/.local/state/flightdeck/web.log).
func WebLogPath(home string, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "flightdeck", "web.log")
	}
	if strings.TrimSpace(home) == "" {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return filepath.Join(os.TempDir(), "flightdeck", "web.log")
	}
	return filepath.Join(home, ".local", "state", "flightdeck", "web.log")
}

// LaunchdPlistPath returns ~/Library/LaunchAgents/dev.flightdeck.web.plist.
func LaunchdPlistPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", launchdPlistName)
}

// SystemdUnitPath returns $XDG_CONFIG_HOME/systemd/user/flightdeck-web.service
// or ~/.config/systemd/user/flightdeck-web.service.
func SystemdUnitPath(home, xdgConfigHome string) string {
	base := strings.TrimSpace(xdgConfigHome)
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user", systemdUnitName)
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// RenderLaunchdPlist renders the macOS launchd user agent plist.
func RenderLaunchdPlist(binPath, logPath string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>web</string>
    <string>serve</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchdServiceLabel, xmlEscape(binPath), xmlEscape(logPath), xmlEscape(logPath))
}

// RenderSystemdUnit renders the Linux systemd --user service unit.
func RenderSystemdUnit(binPath string) string {
	return fmt.Sprintf(`[Unit]
Description=FlightDeck Web Console
After=network-online.target

[Service]
Type=simple
ExecStart=%s web serve
Restart=always
RestartSec=%d

[Install]
WantedBy=default.target
`, binPath, systemdRestartSec)
}

func resolveDaemonConfig(opts DaemonOptions) (targetOS, home, binPath, unitPath, content, logPath string, err error) {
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
	logPath = WebLogPath(home, getenv)
	xdgConfig := strings.TrimSpace(opts.XDGConfigHome)
	if xdgConfig == "" {
		xdgConfig = strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	}

	switch targetOS {
	case "darwin":
		unitPath = LaunchdPlistPath(home)
		content = RenderLaunchdPlist(binPath, logPath)
	case "linux":
		unitPath = SystemdUnitPath(home, xdgConfig)
		content = RenderSystemdUnit(binPath)
	default:
		return "", "", "", "", "", "", fmt.Errorf("unsupported OS %q for daemon management (supported: darwin, linux)", targetOS)
	}
	return targetOS, home, binPath, unitPath, content, logPath, nil
}

// PrintDaemon writes the generated launchd plist or systemd unit to stdout.
func PrintDaemon(opts DaemonOptions) error {
	_, _, _, _, content, _, err := resolveDaemonConfig(opts)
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

// InstallDaemon writes the OS service unit and enables/starts it via the
// platform service manager.
func InstallDaemon(ctx context.Context, opts DaemonOptions) error {
	targetOS, _, _, unitPath, content, logPath, err := resolveDaemonConfig(opts)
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
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+launchdServiceLabel)
		if cmdOut, err := runner.Run(ctx, nil, "launchctl", "bootstrap", domain, unitPath); err != nil {
			return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started launchd agent %s (%s)\n", launchdServiceLabel, unitPath)
	case "linux":
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "enable", "--now", systemdUnitName); err != nil {
			return fmt.Errorf("systemctl enable --now: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started systemd user unit %s (%s)\n", systemdUnitName, unitPath)

		username := opts.resolvedUsername()
		lingerOut, lingerErr := runner.Run(ctx, nil, "loginctl", "show-user", username, "-p", "Linger")
		if lingerErr != nil || !strings.Contains(strings.ToLower(string(lingerOut)), "linger=yes") {
			fmt.Fprintf(out, "Note: linger is not enabled; to keep the service running after SSH logout, run:\n  sudo loginctl enable-linger %s\n", username)
		}
	}
	return nil
}

// UninstallDaemon stops and removes the OS service unit without deleting VAPID
// or subscription state.
func UninstallDaemon(ctx context.Context, opts DaemonOptions) error {
	targetOS, _, _, unitPath, _, _, err := resolveDaemonConfig(opts)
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
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+launchdServiceLabel)
	case "linux":
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "disable", "--now", systemdUnitName)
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
