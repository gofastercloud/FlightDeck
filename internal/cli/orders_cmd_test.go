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
		{"history", "--help"},
		{"daemon", "--help"},
		{"history", "-h"},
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
		!strings.Contains(printed, "OnUnitActiveSec=2h0m0s") ||
		!strings.Contains(printed, `Environment="HOME=`+home+`"`) ||
		!strings.Contains(printed, `Environment="PATH=`) {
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
	if !strings.Contains(out.String(), "<integer>3600</integer>") ||
		!strings.Contains(out.String(), ordersLaunchdLabel) ||
		!strings.Contains(out.String(), "<key>EnvironmentVariables</key>") ||
		!strings.Contains(out.String(), "<key>HOME</key>") ||
		!strings.Contains(out.String(), "<key>PATH</key>") {
		t.Fatalf("unexpected launchd plist:\n%s", out.String())
	}
}

func TestOrdersCronListPositionalRunHistoryAndCalendarDaemon(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	acornDir := filepath.Join(home, ".config", "bsq", "acorns", "daily-digest")
	if err := os.MkdirAll(acornDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(`{"name":"daily-digest","version":"0.1.0","artifact_mode":"document"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	ordersJSON := `{"orders":[{
		"name":"daily-brief",
		"acorn":"daily-digest",
		"cron":"30 7 * * MON,FRI",
		"timezone":"Australia/Sydney",
		"sources":["gofastercloud/bordersquirrel"],
		"approval":"pwa-faceid"
	}]}`
	if err := os.WriteFile(filepath.Join(dir, ".bsq", "orders.json"), []byte(ordersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	// 1. list --json shows cron, timezone, acorn, approval, next_run_at
	var out, errBuf bytes.Buffer
	if code := runOrdersCmd([]string{"list", "--workdir", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders list failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"cron": "30 7 * * MON,FRI"`) ||
		!strings.Contains(out.String(), `"timezone": "Australia/Sydney"`) ||
		!strings.Contains(out.String(), `"next_run_at"`) {
		t.Fatalf("unexpected list json:\n%s", out.String())
	}

	// 2. positional `bsq orders run daily-brief --dry-run --workdir <dir> --json`
	out.Reset()
	errBuf.Reset()
	if code := runOrdersCmd([]string{"run", "daily-brief", "--dry-run", "--workdir", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders run positional failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "dry_run"`) || !strings.Contains(out.String(), "acorn=daily-digest") {
		t.Fatalf("unexpected positional run output:\n%s", out.String())
	}

	// 3. real run + `bsq orders history daily-brief --limit 5 --json`
	out.Reset()
	errBuf.Reset()
	if code := runOrdersCmd([]string{"run", "daily-brief", "--workdir", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders run failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "draft_pending_approval"`) {
		t.Fatalf("expected draft_pending_approval, got:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runOrdersCmd([]string{"history", "daily-brief", "--limit", "5", "--workdir", dir, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("orders history failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"name": "daily-brief"`) || !strings.Contains(out.String(), `"status": "draft_pending_approval"`) {
		t.Fatalf("unexpected history output:\n%s", out.String())
	}

	// 4. Calendar-aware systemd timer & launchd plist
	out.Reset()
	if err := printOrdersDaemonForRepo(DaemonOptions{
		GOOS:          "linux",
		Home:          home,
		XDGConfigHome: filepath.Join(home, ".config"),
		BinPath:       "/usr/local/bin/bsq",
		Stdout:        &out,
	}, time.Hour, dir, ""); err != nil {
		t.Fatalf("printOrdersDaemonForRepo linux: %v", err)
	}
	if !strings.Contains(out.String(), "OnCalendar=Mon,Fri *-*-* 07:30:00") {
		t.Fatalf("expected OnCalendar in systemd timer:\n%s", out.String())
	}

	out.Reset()
	if err := printOrdersDaemonForRepo(DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/opt/homebrew/bin/bsq",
		Stdout:  &out,
	}, time.Hour, dir, ""); err != nil {
		t.Fatalf("printOrdersDaemonForRepo darwin: %v", err)
	}
	if !strings.Contains(out.String(), "<key>StartCalendarInterval</key>") ||
		!strings.Contains(out.String(), "<key>Minute</key>") ||
		!strings.Contains(out.String(), "<integer>30</integer>") {
		t.Fatalf("expected StartCalendarInterval in launchd plist:\n%s", out.String())
	}
}
