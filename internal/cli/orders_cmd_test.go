package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOrdersCmdHelpReturnsZero(t *testing.T) {
	cases := [][]string{
		{"--help"},
		{"list", "--help"},
		{"run", "--help"},
		{"daemon", "--help"},
	}
	for _, args := range cases {
		var out, errBuf bytes.Buffer
		if code := runOrdersCmd(args, &out, &errBuf); code != 0 {
			t.Fatalf("bsq orders %v returned %d, want 0 (stderr=%s)", args, code, errBuf.String())
		}
	}
}

func TestOrdersListAndRunDryRunJSON(t *testing.T) {
	dir := t.TempDir()
	var out, errBuf bytes.Buffer
	if code := runOrdersCmd([]string{"list", "--workdir", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders list failed (%d): %s", code, errBuf.String())
	}
	var listPayload struct {
		FromDefault bool              `json:"from_default"`
		Orders      []json.RawMessage `json:"orders"`
	}
	if err := json.Unmarshal(out.Bytes(), &listPayload); err != nil {
		t.Fatalf("unmarshal orders list json: %v\n%s", err, out.String())
	}
	if !listPayload.FromDefault || len(listPayload.Orders) != 3 {
		t.Fatalf("expected 3 default orders, got %+v", listPayload)
	}

	out.Reset()
	errBuf.Reset()
	if code := runOrdersCmd([]string{"run", "--workdir", dir, "--due", "--dry-run", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders run --dry-run failed (%d): %s", code, errBuf.String())
	}
	var runResults []struct {
		OrderName string `json:"order_name"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &runResults); err != nil {
		t.Fatalf("unmarshal orders run json: %v\n%s", err, out.String())
	}
	if len(runResults) != 3 || runResults[0].Status != "dry_run" {
		t.Fatalf("unexpected dry-run results: %+v", runResults)
	}
}

func TestOrdersDaemonLinuxSystemdAndDarwinLaunchd(t *testing.T) {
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

	if err := PrintOrdersDaemon(linuxOpts, 2*time.Hour); err != nil {
		t.Fatalf("PrintOrdersDaemon linux: %v", err)
	}
	printed := out.String()
	if !strings.Contains(printed, "ExecStart=/usr/local/bin/bsq orders run --due") ||
		!strings.Contains(printed, "OnUnitActiveSec=2h0m0s") {
		t.Fatalf("unexpected systemd service+timer:\n%s", printed)
	}

	out.Reset()
	if err := InstallOrdersDaemon(context.Background(), linuxOpts, time.Hour); err != nil {
		t.Fatalf("InstallOrdersDaemon linux: %v", err)
	}
	svcPath := filepath.Join(xdgConfig, "systemd", "user", ordersSystemdService)
	tmrPath := filepath.Join(xdgConfig, "systemd", "user", ordersSystemdTimer)
	if _, err := os.Stat(svcPath); err != nil {
		t.Fatalf("expected service at %s: %v", svcPath, err)
	}
	if _, err := os.Stat(tmrPath); err != nil {
		t.Fatalf("expected timer at %s: %v", tmrPath, err)
	}
	if err := UninstallOrdersDaemon(context.Background(), linuxOpts, time.Hour); err != nil {
		t.Fatalf("UninstallOrdersDaemon linux: %v", err)
	}
	if _, err := os.Stat(svcPath); !os.IsNotExist(err) {
		t.Fatalf("expected service removed, stat err=%v", err)
	}
	if _, err := os.Stat(tmrPath); !os.IsNotExist(err) {
		t.Fatalf("expected timer removed, stat err=%v", err)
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
	if err := PrintOrdersDaemon(darwinOpts, time.Hour); err != nil {
		t.Fatalf("PrintOrdersDaemon darwin: %v", err)
	}
	if !strings.Contains(out.String(), "<integer>3600</integer>") || !strings.Contains(out.String(), ordersLaunchdLabel) {
		t.Fatalf("unexpected launchd plist:\n%s", out.String())
	}
}
