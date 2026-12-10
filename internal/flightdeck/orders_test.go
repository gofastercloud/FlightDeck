package flightdeck

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestLoadOrdersDefaultsAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	nilEnv := func(string) string { return "" }

	specs, path, fromDefault, err := LoadOrders("", dir, nilEnv)
	if err != nil {
		t.Fatalf("LoadOrders defaults: %v", err)
	}
	if !fromDefault || len(specs) != 3 {
		t.Fatalf("expected 3 default orders, got len=%d fromDefault=%v", len(specs), fromDefault)
	}
	if path != filepath.Join(dir, ".bsq", "orders.json") {
		t.Fatalf("unexpected default path %q", path)
	}

	// Legacy .flightdeck/orders.json fallback.
	if err := os.MkdirAll(filepath.Join(dir, ".flightdeck"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dir, ".flightdeck", "orders.json")
	if err := os.WriteFile(legacyPath, []byte(`{"orders":[{"name":"nightly","kind":"retro-summary","interval":"12h"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	specs, gotPath, fromDefault, err := LoadOrders("", dir, nilEnv)
	if err != nil {
		t.Fatalf("LoadOrders legacy: %v", err)
	}
	if fromDefault || gotPath != legacyPath || len(specs) != 1 || specs[0].Name != "nightly" {
		t.Fatalf("unexpected legacy load: specs=%+v path=%q fromDefault=%v", specs, gotPath, fromDefault)
	}
}

func TestIsDueDeterministicFromLedger(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	order := OrderSpec{Name: "stale-worktree-reap", Kind: OrderKindStaleWorktreeReap, Interval: "6h"}

	if !IsDue(order, nil, now) {
		t.Fatal("expected order with no history to be due")
	}

	recentPayload, _ := json.Marshal(ledger.OrderRunPayload{OrderName: "stale-worktree-reap", Kind: OrderKindStaleWorktreeReap, Status: "ok"})
	history := []ledger.Envelope{
		{Seq: 1, TS: now.Add(-2 * time.Hour), Type: ledger.EventOrderCompleted, Payload: recentPayload},
	}
	if IsDue(order, history, now) {
		t.Fatal("expected order run 2h ago with 6h interval not to be due")
	}

	if !IsDue(order, history, now.Add(4*time.Hour)) {
		t.Fatal("expected order run 6h ago to be due")
	}

	disabled := false
	order.Enabled = &disabled
	if IsDue(order, nil, now) {
		t.Fatal("expected disabled order never to be due")
	}
}

func TestRunOrdersDepVulnSweepAndCustomSafety(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/test\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	ordersJSON := `[
		{"name":"dep-vuln-sweep","kind":"dep-vuln-sweep","interval":"24h"},
		{"name":"custom-ok","kind":"custom","interval":"1h","command":"echo hello world"}
	]`
	if err := os.WriteFile(filepath.Join(dir, ".bsq", "orders.json"), []byte(ordersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	results, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir: dir,
		DueOnly: true,
		Now:     func() time.Time { return now },
		Getenv:  func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			if name == "go" {
				return "/usr/local/go/bin/go", nil
			}
			return "", errors.New("not found")
		},
		RunCommand: func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
			if name == "go" {
				return []byte("example.com/test\ngithub.com/foo/bar v1.0.0\n"), nil
			}
			if name == "echo" {
				return []byte(strings.Join(args, " ")), nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("RunOrders: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d: %+v", len(results), results)
	}
	if results[0].Status != "ok" || !strings.Contains(results[0].Summary, "inventoried 2 modules") {
		t.Fatalf("unexpected dep-vuln-sweep result: %+v", results[0])
	}
	if results[1].Status != "ok" || results[1].Summary != "hello world" {
		t.Fatalf("unexpected custom-ok result: %+v", results[1])
	}

	// Second run with --due at now+30m must skip both orders because ledger recorded them.
	results2, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir: dir,
		DueOnly: true,
		Now:     func() time.Time { return now.Add(30 * time.Minute) },
		Getenv:  func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunOrders second pass: %v", err)
	}
	if len(results2) != 0 {
		t.Fatalf("expected 0 due orders after 30m, got %+v", results2)
	}

	// Verify shell injection / pipes / redirections are rejected in custom orders.
	badOrders := []OrderSpec{
		{Name: "pipe", Kind: OrderKindCustom, Interval: "1h", Command: "echo hi | cat"},
		{Name: "redir", Kind: OrderKindCustom, Interval: "1h", Command: "echo hi > /tmp/x"},
		{Name: "sub", Kind: OrderKindCustom, Interval: "1h", Command: "echo $(id)"},
	}
	for _, bad := range badOrders {
		if _, _, err := resolveCustomOrderCommand(bad); err == nil {
			t.Fatalf("expected custom command %q to be rejected", bad.Command)
		}
	}
}

func TestRunOrdersStaleWorktreeReap(t *testing.T) {
	dir := t.TempDir()
	stateHome := t.TempDir()
	wtRoot := filepath.Join(stateHome, "bsq", "worktrees")
	staleDir := filepath.Join(wtRoot, "watch-old")
	freshDir := filepath.Join(wtRoot, "watch-fresh")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-48 * time.Hour)
	if err := os.Chtimes(staleDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	freshTime := now.Add(-1 * time.Hour)
	if err := os.Chtimes(freshDir, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}

	getenv := testEnvMap(map[string]string{
		"XDG_STATE_HOME": stateHome,
	})
	results, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir: dir,
		Name:    "stale-worktree-reap",
		Now:     func() time.Time { return now },
		Getenv:  getenv,
		RunCommand: func(_ context.Context, _ string, _ string, _ ...string) ([]byte, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("RunOrders stale-worktree-reap: %v", err)
	}
	if len(results) != 1 || results[0].Status != "ok" {
		t.Fatalf("unexpected result: %+v", results)
	}
	if _, err := os.Stat(staleDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected staleDir %s to be removed, stat err=%v", staleDir, err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("expected freshDir %s to be preserved, stat err=%v", freshDir, err)
	}
}
