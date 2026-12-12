package bsq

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

func TestRenderLaunchdAndSystemdDeterministicAndEscaped(t *testing.T) {
	t.Parallel()

	spec := DaemonSpec{
		Label:       "dev.bordersquirrel.web",
		SystemdUnit: "bordersquirrel-web.service",
		Description: "BorderSquirrel Web Console",
		Args:        []string{"web", "serve", "--biometric", "approvals", "--note", "a b&c"},
		LogFile:     "web.log",
		Restart:     "always",
		RestartSec:  3,
		Env: map[string]string{
			"Z_VAR":             "last&val",
			"BSQ_WEB_BIOMETRIC": "approvals",
			"A_VAR":             `quote"and\slash`,
		},
	}

	plist := RenderLaunchdPlist(spec, "/opt/bin/bsq", "/var/log/web&out.log", "/home/alice&co", "/usr/bin:/bin")
	if !strings.Contains(plist, "<string>dev.bordersquirrel.web</string>") {
		t.Fatalf("missing label in plist:\n%s", plist)
	}
	if !strings.Contains(plist, "<string>a b&amp;c</string>") {
		t.Fatalf("missing XML-escaped arg in plist:\n%s", plist)
	}
	if !strings.Contains(plist, "<string>/var/log/web&amp;out.log</string>") {
		t.Fatalf("missing XML-escaped log path in plist:\n%s", plist)
	}
	idxA := strings.Index(plist, "<key>A_VAR</key>")
	idxBio := strings.Index(plist, "<key>BSQ_WEB_BIOMETRIC</key>")
	idxHome := strings.Index(plist, "<key>HOME</key>")
	idxPath := strings.Index(plist, "<key>PATH</key>")
	idxZ := strings.Index(plist, "<key>Z_VAR</key>")
	if !(idxA >= 0 && idxA < idxBio && idxBio < idxHome && idxHome < idxPath && idxPath < idxZ) {
		t.Fatalf("plist env keys not sorted deterministically:\n%s", plist)
	}

	unit := RenderSystemdUnit(spec, "/opt/bin/bsq", "/home/alice", "/usr/bin:/bin")
	if !strings.Contains(unit, `ExecStart=/opt/bin/bsq web serve --biometric approvals --note "a b&c"`) {
		t.Fatalf("unexpected ExecStart in unit:\n%s", unit)
	}
	if !strings.Contains(unit, `Environment="A_VAR=quote\"and\\slash"`) {
		t.Fatalf("missing escaped env in unit:\n%s", unit)
	}
	if !strings.Contains(unit, `Environment="BSQ_WEB_BIOMETRIC=approvals"`) {
		t.Fatalf("missing biometric env in unit:\n%s", unit)
	}
	uA := strings.Index(unit, `Environment="A_VAR=`)
	uBio := strings.Index(unit, `Environment="BSQ_WEB_BIOMETRIC=`)
	uZ := strings.Index(unit, `Environment="Z_VAR=`)
	if !(uA >= 0 && uA < uBio && uBio < uZ) {
		t.Fatalf("systemd env keys not sorted deterministically:\n%s", unit)
	}
}

func TestInstallAndUninstallDaemonMigratesLegacyDarwin(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	legacyPlist := LaunchdPlistPath(home, "dev.flightdeck.web")
	if err := os.MkdirAll(filepath.Dir(legacyPlist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPlist, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &stubDaemonRunner{}
	var out bytes.Buffer
	spec := DaemonSpec{
		Label:        "dev.bordersquirrel.web",
		LegacyLabels: []string{"dev.flightdeck.web"},
		Args:         []string{"web", "serve"},
		LogFile:      "web.log",
	}
	opts := DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/usr/local/bin/bsq",
		UID:     "501",
		Getenv:  func(string) string { return "" },
		Runner:  runner,
		Stdout:  &out,
	}

	if err := InstallDaemon(context.Background(), spec, opts); err != nil {
		t.Fatalf("InstallDaemon darwin: %v", err)
	}
	if _, err := os.Stat(legacyPlist); !os.IsNotExist(err) {
		t.Fatalf("expected legacy plist removed, stat err=%v", err)
	}
	canonicalPlist := LaunchdPlistPath(home, "dev.bordersquirrel.web")
	if _, err := os.Stat(canonicalPlist); err != nil {
		t.Fatalf("expected canonical plist at %s: %v", canonicalPlist, err)
	}
	if len(runner.calls) != 3 ||
		strings.Join(runner.calls[0], " ") != "launchctl bootout gui/501/dev.flightdeck.web" ||
		strings.Join(runner.calls[1], " ") != "launchctl bootout gui/501/dev.bordersquirrel.web" ||
		runner.calls[2][1] != "bootstrap" {
		t.Fatalf("unexpected launchctl calls on install: %+v", runner.calls)
	}

	runner.calls = nil
	if err := os.WriteFile(legacyPlist, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UninstallDaemon(context.Background(), spec, opts); err != nil {
		t.Fatalf("UninstallDaemon darwin: %v", err)
	}
	if _, err := os.Stat(canonicalPlist); !os.IsNotExist(err) {
		t.Fatalf("expected canonical plist removed, err=%v", err)
	}
	if _, err := os.Stat(legacyPlist); !os.IsNotExist(err) {
		t.Fatalf("expected legacy plist removed on uninstall, err=%v", err)
	}
	if len(runner.calls) != 2 ||
		strings.Join(runner.calls[0], " ") != "launchctl bootout gui/501/dev.bordersquirrel.web" ||
		strings.Join(runner.calls[1], " ") != "launchctl bootout gui/501/dev.flightdeck.web" {
		t.Fatalf("unexpected launchctl calls on uninstall: %+v", runner.calls)
	}
}

func TestInstallAndUninstallDaemonMigratesLegacyLinux(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	legacy1 := SystemdUnitPath(home, xdgConfig, "bsq-watch.service")
	legacy2 := SystemdUnitPath(home, xdgConfig, "flightdeck-watch.service")
	if err := os.MkdirAll(filepath.Dir(legacy1), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{legacy1, legacy2} {
		if err := os.WriteFile(p, []byte("legacy"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runner := &stubDaemonRunner{}
	var out bytes.Buffer
	spec := DaemonSpec{
		SystemdUnit:        "bordersquirrel-watch.service",
		LegacySystemdUnits: []string{"bsq-watch.service", "flightdeck-watch.service"},
		Description:        "BorderSquirrel Proactive GitHub Watcher",
		Args:               []string{"watch"},
		LogFile:            "watch.log",
		Restart:            "on-failure",
		RestartSec:         10,
	}
	opts := DaemonOptions{
		GOOS:          "linux",
		Home:          home,
		XDGConfigHome: xdgConfig,
		BinPath:       "/usr/local/bin/bsq",
		Username:      "pi",
		Getenv:        func(string) string { return "" },
		Runner:        runner,
		Stdout:        &out,
	}

	if err := InstallDaemon(context.Background(), spec, opts); err != nil {
		t.Fatalf("InstallDaemon linux: %v", err)
	}
	for _, p := range []string{legacy1, legacy2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected legacy unit %s removed, err=%v", p, err)
		}
	}
	canonical := SystemdUnitPath(home, xdgConfig, "bordersquirrel-watch.service")
	if _, err := os.Stat(canonical); err != nil {
		t.Fatalf("expected canonical unit at %s: %v", canonical, err)
	}

	if err := UninstallDaemon(context.Background(), spec, opts); err != nil {
		t.Fatalf("UninstallDaemon linux: %v", err)
	}
	if _, err := os.Stat(canonical); !os.IsNotExist(err) {
		t.Fatalf("expected canonical unit removed, err=%v", err)
	}
}
