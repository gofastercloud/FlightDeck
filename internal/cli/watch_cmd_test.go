package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubDaemonRunner struct {
	calls [][]string
}

func (s *stubDaemonRunner) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, append([]string{name}, args...))
	if name == "loginctl" {
		return []byte("Linger=yes\n"), nil
	}
	return nil, nil
}

func TestWatchCmdHelpReturnsZero(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := runWatchCmd([]string{"--help"}, &out, &errBuf); code != 0 {
		t.Fatalf("bsq watch --help returned %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runWatchCmd([]string{"daemon", "--help"}, &out, &errBuf); code != 0 {
		t.Fatalf("bsq watch daemon --help returned %d, want 0", code)
	}
}

func TestWatchDaemonLinuxSystemdAndDarwinLaunchd(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	runner := &stubDaemonRunner{}
	var out bytes.Buffer

	linuxOpts := DaemonOptions{
		GOOS:          "linux",
		Home:          home,
		XDGConfigHome: xdgConfig,
		BinPath:       "/usr/local/bin/bsq",
		Username:      "pi",
		Getenv:        func(string) string { return "" },
		Runner:        runner,
		Stdout:        &out,
	}

	if err := PrintWatchDaemon(linuxOpts); err != nil {
		t.Fatalf("PrintWatchDaemon linux: %v", err)
	}
	printed := out.String()
	if !strings.Contains(printed, "ExecStart=/usr/local/bin/bsq watch") ||
		!strings.Contains(printed, "Restart=on-failure") ||
		!strings.Contains(printed, "RestartSec=10") ||
		!strings.Contains(printed, `Environment="HOME=`+home+`"`) ||
		!strings.Contains(printed, `Environment="PATH=`) {
		t.Fatalf("unexpected systemd unit:\n%s", printed)
	}

	out.Reset()
	legacyUnit := filepath.Join(xdgConfig, "systemd", "user", "bsq-watch.service")
	if err := os.MkdirAll(filepath.Dir(legacyUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyUnit, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InstallWatchDaemon(context.Background(), linuxOpts); err != nil {
		t.Fatalf("InstallWatchDaemon linux: %v", err)
	}
	if _, err := os.Stat(legacyUnit); !os.IsNotExist(err) {
		t.Fatalf("expected legacy unit %s removed, err=%v", legacyUnit, err)
	}
	unitPath := filepath.Join(xdgConfig, "systemd", "user", watchSystemdUnitName)
	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("expected systemd unit at %s: %v", unitPath, err)
	}
	if err := UninstallWatchDaemon(context.Background(), linuxOpts); err != nil {
		t.Fatalf("UninstallWatchDaemon linux: %v", err)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("expected systemd unit removed, stat err=%v", err)
	}

	// Darwin launchd
	out.Reset()
	darwinOpts := DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/opt/homebrew/bin/bsq",
		UID:     "501",
		Getenv:  func(string) string { return "" },
		Runner:  runner,
		Stdout:  &out,
	}
	if err := PrintWatchDaemon(darwinOpts); err != nil {
		t.Fatalf("PrintWatchDaemon darwin: %v", err)
	}
	if !strings.Contains(out.String(), "<string>watch</string>") ||
		!strings.Contains(out.String(), watchLaunchdLabel) ||
		!strings.Contains(out.String(), "<key>EnvironmentVariables</key>") ||
		!strings.Contains(out.String(), "<key>HOME</key>") ||
		!strings.Contains(out.String(), "<key>PATH</key>") {
		t.Fatalf("unexpected launchd plist:\n%s", out.String())
	}
	if err := InstallWatchDaemon(context.Background(), darwinOpts); err != nil {
		t.Fatalf("InstallWatchDaemon darwin: %v", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", watchLaunchdPlistName)
	if _, err := os.Stat(plistPath); err != nil {
		t.Fatalf("expected launchd plist at %s: %v", plistPath, err)
	}
	if err := UninstallWatchDaemon(context.Background(), darwinOpts); err != nil {
		t.Fatalf("UninstallWatchDaemon darwin: %v", err)
	}
}
