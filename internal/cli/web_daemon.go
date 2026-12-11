package cli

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

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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
// $XDG_STATE_HOME/bsq/web.log (falling back to existing legacy
// $XDG_STATE_HOME/flightdeck/web.log if present).
func WebLogPath(home string, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	wrapped := func(k string) string {
		v := getenv(k)
		if k == "HOME" && strings.TrimSpace(v) == "" && strings.TrimSpace(home) != "" {
			return home
		}
		return v
	}
	return bsq.ResolveStateFile(wrapped, "web.log")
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

func renderLaunchdEnvBlock(home, pathEnv string) string {
	var b strings.Builder
	b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	if h := strings.TrimSpace(home); h != "" {
		fmt.Fprintf(&b, "    <key>HOME</key>\n    <string>%s</string>\n", xmlEscape(h))
	}
	if p := strings.TrimSpace(pathEnv); p != "" {
		fmt.Fprintf(&b, "    <key>PATH</key>\n    <string>%s</string>\n", xmlEscape(p))
	}
	b.WriteString("  </dict>\n")
	return b.String()
}

func systemdEnvValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func renderSystemdEnvBlock(home, pathEnv string) string {
	var b strings.Builder
	if h := strings.TrimSpace(home); h != "" {
		fmt.Fprintf(&b, "Environment=\"HOME=%s\"\n", systemdEnvValue(h))
	}
	if p := strings.TrimSpace(pathEnv); p != "" {
		fmt.Fprintf(&b, "Environment=\"PATH=%s\"\n", systemdEnvValue(p))
	}
	return b.String()
}

// RenderLaunchdPlist renders the macOS launchd user agent plist.
func RenderLaunchdPlist(binPath, logPath string) string {
	home, _ := os.UserHomeDir()
	return RenderLaunchdPlistWithEnv(binPath, logPath, home, bsq.BuildDaemonPATH(home, binPath, os.Getenv("PATH")))
}

// RenderLaunchdPlistWithEnv renders the macOS launchd user agent plist with
// explicit HOME and PATH environment variables.
func RenderLaunchdPlistWithEnv(binPath, logPath, home, pathEnv string) string {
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
`, launchdServiceLabel, xmlEscape(binPath), renderLaunchdEnvBlock(home, pathEnv), xmlEscape(logPath), xmlEscape(logPath))
}

// RenderSystemdUnit renders the Linux systemd --user service unit.
func RenderSystemdUnit(binPath string) string {
	home, _ := os.UserHomeDir()
	return RenderSystemdUnitWithEnv(binPath, home, bsq.BuildDaemonPATH(home, binPath, os.Getenv("PATH")))
}

// RenderSystemdUnitWithEnv renders the Linux systemd --user service unit with
// explicit HOME and PATH environment variables.
func RenderSystemdUnitWithEnv(binPath, home, pathEnv string) string {
	return fmt.Sprintf(`[Unit]
Description=BorderSquirrel Web Console
After=network-online.target

[Service]
Type=simple
%sExecStart=%s web serve
Restart=always
RestartSec=%d

[Install]
WantedBy=default.target
`, renderSystemdEnvBlock(home, pathEnv), binPath, systemdRestartSec)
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

	daemonPATH := bsq.BuildDaemonPATH(home, binPath, getenv("PATH"))

	switch targetOS {
	case "darwin":
		unitPath = LaunchdPlistPath(home)
		content = RenderLaunchdPlistWithEnv(binPath, logPath, home, daemonPATH)
	case "linux":
		unitPath = SystemdUnitPath(home, xdgConfig)
		content = RenderSystemdUnitWithEnv(binPath, home, daemonPATH)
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
