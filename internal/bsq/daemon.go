package bsq

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// CommandRunner abstracts subprocess execution for daemon management.
type CommandRunner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.CombinedOutput()
}

// DaemonSpec defines a cross-platform background service unit (launchd + systemd).
type DaemonSpec struct {
	Label              string
	LegacyLabels       []string
	SystemdUnit        string
	LegacySystemdUnits []string
	Description        string
	Args               []string
	LogFile            string
	Restart            string
	RestartSec         int
	Env                map[string]string
}

// DaemonOptions configures installation, removal, or rendering of an OS service unit.
type DaemonOptions struct {
	GOOS          string
	Home          string
	XDGConfigHome string
	Getenv        func(string) string
	BinPath       string
	UID           string
	Username      string
	Runner        CommandRunner
	Stdout        io.Writer
}

func (o DaemonOptions) resolvedHome() (string, error) {
	if h := cmp.Or(strings.TrimSpace(o.Home), strings.TrimSpace(ResolveGetenv(o.Getenv)("HOME"))); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

func (o DaemonOptions) resolvedRunner() CommandRunner {
	if o.Runner != nil {
		return o.Runner
	}
	return execCommandRunner{}
}

func (o DaemonOptions) resolvedUsername() string {
	if u := cmp.Or(strings.TrimSpace(o.Username), strings.TrimSpace(ResolveGetenv(o.Getenv)("USER"))); u != "" {
		return u
	}
	if cur, err := user.Current(); err == nil && cur.Username != "" {
		return cur.Username
	}
	return "user"
}

func (o DaemonOptions) resolvedStdout() io.Writer {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

// ResolveAbsoluteBinaryPath resolves the absolute, symlink-free path to the current executable.
func ResolveAbsoluteBinaryPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	return filepath.Abs(exe)
}

// LaunchdPlistPath returns ~/Library/LaunchAgents/<label>.plist.
func LaunchdPlistPath(home, label string) string {
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

// SystemdUnitPath returns $XDG_CONFIG_HOME/systemd/user/<unit> or ~/.config/systemd/user/<unit>.
func SystemdUnitPath(home, xdgConfigHome, unit string) string {
	base := strings.TrimSpace(xdgConfigHome)
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user", unit)
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func mergedDaemonEnv(home, pathEnv string, extra map[string]string) ([]string, map[string]string) {
	env := make(map[string]string, len(extra)+2)
	if h := strings.TrimSpace(home); h != "" {
		env["HOME"] = h
	}
	if p := strings.TrimSpace(pathEnv); p != "" {
		env["PATH"] = p
	}
	for k, v := range extra {
		if k = strings.TrimSpace(k); k != "" {
			env[k] = v
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys, env
}

func systemdEscapeValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func formatSystemdArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\r\"'\\") {
		return s
	}
	return `"` + systemdEscapeValue(s) + `"`
}

// RenderLaunchdPlist renders a macOS launchd user agent plist for spec.
func RenderLaunchdPlist(spec DaemonSpec, binPath, logPath, home, pathEnv string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	fmt.Fprintf(&b, "  <key>Label</key>\n  <string>%s</string>\n", xmlEscape(spec.Label))
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(binPath))
	for _, arg := range spec.Args {
		fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(arg))
	}
	b.WriteString("  </array>\n")

	keys, env := mergedDaemonEnv(home, pathEnv, spec.Env)
	b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "    <key>%s</key>\n    <string>%s</string>\n", xmlEscape(k), xmlEscape(env[k]))
	}
	b.WriteString("  </dict>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	fmt.Fprintf(&b, "  <key>StandardOutPath</key>\n  <string>%s</string>\n", xmlEscape(logPath))
	fmt.Fprintf(&b, "  <key>StandardErrorPath</key>\n  <string>%s</string>\n", xmlEscape(logPath))
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

// RenderSystemdUnit renders a Linux systemd --user service unit for spec.
func RenderSystemdUnit(spec DaemonSpec, binPath, home, pathEnv string) string {
	restart := strings.TrimSpace(spec.Restart)
	if restart == "" {
		restart = "always"
	}
	restartSec := spec.RestartSec
	if restartSec <= 0 {
		restartSec = 3
	}
	execParts := make([]string, 0, 1+len(spec.Args))
	execParts = append(execParts, formatSystemdArg(binPath))
	for _, arg := range spec.Args {
		execParts = append(execParts, formatSystemdArg(arg))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nAfter=network-online.target\n\n[Service]\nType=simple\n", spec.Description)
	keys, env := mergedDaemonEnv(home, pathEnv, spec.Env)
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=\"%s=%s\"\n", k, systemdEscapeValue(env[k]))
	}
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=%s\nRestartSec=%d\n\n[Install]\nWantedBy=default.target\n",
		strings.Join(execParts, " "), restart, restartSec)
	return b.String()
}

type resolvedDaemon struct {
	targetOS  string
	home      string
	xdgConfig string
	unitPath  string
	content   string
	logPath   string
}

func resolveDaemon(spec DaemonSpec, opts DaemonOptions) (resolvedDaemon, error) {
	targetOS := cmp.Or(strings.TrimSpace(opts.GOOS), runtime.GOOS)
	home, err := opts.resolvedHome()
	if err != nil || strings.TrimSpace(home) == "" {
		return resolvedDaemon{}, fmt.Errorf("resolve home directory: %w", err)
	}
	binPath := strings.TrimSpace(opts.BinPath)
	if binPath == "" {
		binPath, err = ResolveAbsoluteBinaryPath()
		if err != nil {
			return resolvedDaemon{}, err
		}
	}
	getenv := ResolveGetenv(opts.Getenv)
	wrapped := func(k string) string {
		if k == "HOME" && strings.TrimSpace(opts.Home) != "" {
			return opts.Home
		}
		v := getenv(k)
		if k == "HOME" && strings.TrimSpace(v) == "" {
			return home
		}
		return v
	}
	var logPath string
	if strings.TrimSpace(spec.LogFile) != "" {
		logPath = ResolveStateFile(wrapped, spec.LogFile)
	}
	xdgConfig := strings.TrimSpace(opts.XDGConfigHome)
	if xdgConfig == "" {
		xdgConfig = strings.TrimSpace(getenv("XDG_CONFIG_HOME"))
	}
	daemonPATH := BuildDaemonPATH(home, binPath, getenv("PATH"))

	res := resolvedDaemon{targetOS: targetOS, home: home, xdgConfig: xdgConfig, logPath: logPath}
	switch targetOS {
	case "darwin":
		res.unitPath = LaunchdPlistPath(home, spec.Label)
		res.content = RenderLaunchdPlist(spec, binPath, logPath, home, daemonPATH)
	case "linux":
		res.unitPath = SystemdUnitPath(home, xdgConfig, spec.SystemdUnit)
		res.content = RenderSystemdUnit(spec, binPath, home, daemonPATH)
	default:
		return resolvedDaemon{}, fmt.Errorf("unsupported OS %q for daemon management (supported: darwin, linux)", targetOS)
	}
	return res, nil
}

// PrintDaemon writes the generated launchd plist or systemd unit to stdout.
func PrintDaemon(spec DaemonSpec, opts DaemonOptions) error {
	res, err := resolveDaemon(spec, opts)
	if err != nil {
		return err
	}
	_, err = io.WriteString(opts.resolvedStdout(), res.content)
	return err
}

func removeLegacyUnits(ctx context.Context, runner CommandRunner, res resolvedDaemon, spec DaemonSpec, domain string) error {
	if res.targetOS == "darwin" {
		for _, legacy := range spec.LegacyLabels {
			_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+legacy)
			if err := os.Remove(LaunchdPlistPath(res.home, legacy)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove legacy %s: %w", legacy, err)
			}
		}
		return nil
	}
	for _, legacy := range spec.LegacySystemdUnits {
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "disable", "--now", legacy)
		if err := os.Remove(SystemdUnitPath(res.home, res.xdgConfig, legacy)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove legacy %s: %w", legacy, err)
		}
	}
	return nil
}

// InstallDaemon migrates legacy units, writes the canonical OS service unit, and enables/starts it.
func InstallDaemon(ctx context.Context, spec DaemonSpec, opts DaemonOptions) error {
	res, err := resolveDaemon(spec, opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(res.unitPath), 0o755); err != nil {
		return fmt.Errorf("create service directory: %w", err)
	}
	if res.logPath != "" {
		if err := os.MkdirAll(filepath.Dir(res.logPath), 0o750); err != nil {
			return fmt.Errorf("create log directory: %w", err)
		}
	}
	if err := os.WriteFile(res.unitPath, []byte(res.content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", res.unitPath, err)
	}

	out := opts.resolvedStdout()
	runner := opts.resolvedRunner()
	uid := cmp.Or(strings.TrimSpace(opts.UID), strconv.Itoa(os.Getuid()))
	switch res.targetOS {
	case "darwin":
		domain := "gui/" + uid
		_ = removeLegacyUnits(ctx, runner, res, spec, domain)
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+spec.Label)
		if cmdOut, err := runner.Run(ctx, nil, "launchctl", "bootstrap", domain, res.unitPath); err != nil {
			return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started launchd agent %s (%s)\n", spec.Label, res.unitPath)
	case "linux":
		_ = removeLegacyUnits(ctx, runner, res, spec, "")
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		if cmdOut, err := runner.Run(ctx, nil, "systemctl", "--user", "enable", "--now", spec.SystemdUnit); err != nil {
			return fmt.Errorf("systemctl enable --now: %w (%s)", err, strings.TrimSpace(string(cmdOut)))
		}
		fmt.Fprintf(out, "Installed and started systemd user unit %s (%s)\n", spec.SystemdUnit, res.unitPath)
		username := opts.resolvedUsername()
		if lingerOut, lingerErr := runner.Run(ctx, nil, "loginctl", "show-user", username, "-p", "Linger"); lingerErr != nil || !strings.Contains(strings.ToLower(string(lingerOut)), "linger=yes") {
			fmt.Fprintf(out, "Note: linger is not enabled; to keep the service running after SSH logout, run:\n  sudo loginctl enable-linger %s\n", username)
		}
	}
	return nil
}

// UninstallDaemon stops and removes the canonical OS service unit and any legacy units.
func UninstallDaemon(ctx context.Context, spec DaemonSpec, opts DaemonOptions) error {
	res, err := resolveDaemon(spec, opts)
	if err != nil {
		return err
	}
	runner := opts.resolvedRunner()
	domain := "gui/" + cmp.Or(strings.TrimSpace(opts.UID), strconv.Itoa(os.Getuid()))
	switch res.targetOS {
	case "darwin":
		_, _ = runner.Run(ctx, nil, "launchctl", "bootout", domain+"/"+spec.Label)
	case "linux":
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "disable", "--now", spec.SystemdUnit)
	}
	if err := removeLegacyUnits(ctx, runner, res, spec, domain); err != nil {
		return err
	}
	if err := os.Remove(res.unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", res.unitPath, err)
	}
	if res.targetOS == "linux" {
		_, _ = runner.Run(ctx, nil, "systemctl", "--user", "daemon-reload")
	}
	fmt.Fprintf(opts.resolvedStdout(), "Uninstalled %s (%s)\n", res.targetOS, res.unitPath)
	return nil
}
