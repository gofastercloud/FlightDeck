package bsq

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

func TestRunOrdersStaleWorktreeReap_SweepsDeferredAndThreshold(t *testing.T) {
	repoDir := initCleanupTestGitRepo(t)
	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	wtDeferred := filepath.Join(t.TempDir(), "wt-order-deferred")
	wtMerged := filepath.Join(t.TempDir(), "wt-order-merged")
	addSquashMergedWorktree(t, repoDir, "feat/order-deferred", wtDeferred)
	addSquashMergedWorktree(t, repoDir, "feat/order-merged", wtMerged)
	runGitTest(t, repoDir, "merge", "--no-ff", "feat/order-merged", "-m", "merge order-merged")

	// Defer feat/order-deferred by making it dirty first, then cleaning it.
	untracked := filepath.Join(wtDeferred, "dirty.txt")
	if err := os.WriteFile(untracked, []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:    repoDir,
		LedgerDir:  ledgerDir,
		Branch:     "feat/order-deferred",
		SkipRemote: true,
	})
	if err != nil || !res.Deferred {
		t.Fatalf("expected deferred cleanup, got res=%+v err=%v", res, err)
	}
	if err := os.Remove(untracked); err != nil {
		t.Fatal(err)
	}

	getenv := testEnvMap(map[string]string{
		"XDG_STATE_HOME":    t.TempDir(),
		EnvCleanupThreshold: "2",
	})
	results, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir:   repoDir,
		LedgerDir: ledgerDir,
		Name:      "stale-worktree-reap",
		Getenv:    getenv,
	})
	if err != nil {
		t.Fatalf("RunOrders stale-worktree-reap: %v", err)
	}
	if len(results) != 1 || results[0].Status != "ok" {
		t.Fatalf("unexpected result: %+v", results)
	}
	if !strings.Contains(results[0].Summary, "deferred_swept=1") || !strings.Contains(results[0].Summary, "threshold_exceeded=true") {
		t.Fatalf("expected deferred_swept=1 and threshold_exceeded=true in summary, got %q", results[0].Summary)
	}
	if _, err := os.Stat(wtDeferred); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected wtDeferred to be swept, stat err=%v", err)
	}
	if _, err := os.Stat(wtMerged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected wtMerged to be reaped by threshold sweep, stat err=%v", err)
	}
}

func TestOrderSpecValidationCronSourcesAndApproval(t *testing.T) {
	valid := OrderSpec{
		Name:     "daily-brief",
		Acorn:    "code-standards",
		Cron:     "30 7 * * MON-FRI",
		Timezone: "Australia/Sydney",
		Sources:  []string{"gofastercloud/bordersquirrel", "https://example.com/changelog.xml"},
		Approval: OrderApprovalPWAFaceID,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid order to pass: %v", err)
	}
	if valid.Kind != OrderKindAcorn {
		t.Fatalf("expected defaulted Kind=%q, got %q", OrderKindAcorn, valid.Kind)
	}

	invalidCases := []struct {
		name string
		spec OrderSpec
	}{
		{
			name: "both_cron_and_interval",
			spec: OrderSpec{Name: "x", Kind: OrderKindCustom, Cron: "@daily", Interval: "24h"},
		},
		{
			name: "bad_timezone",
			spec: OrderSpec{Name: "x", Kind: OrderKindCustom, Cron: "@daily", Timezone: "Mars/Olympus"},
		},
		{
			name: "bad_approval",
			spec: OrderSpec{Name: "x", Kind: OrderKindCustom, Cron: "@daily", Approval: "slack"},
		},
		{
			name: "metadata_ip_source",
			spec: OrderSpec{Name: "x", Kind: OrderKindAcorn, Acorn: "a", Cron: "@daily", Sources: []string{"http://169.254.169.254/latest/meta-data/"}},
		},
		{
			name: "localhost_source",
			spec: OrderSpec{Name: "x", Kind: OrderKindAcorn, Acorn: "a", Cron: "@daily", Sources: []string{"http://localhost:8080/api"}},
		},
		{
			name: "file_scheme_source",
			spec: OrderSpec{Name: "x", Kind: OrderKindAcorn, Acorn: "a", Cron: "@daily", Sources: []string{"file:///etc/passwd"}},
		},
		{
			name: "bad_slug_source",
			spec: OrderSpec{Name: "x", Kind: OrderKindAcorn, Acorn: "a", Cron: "@daily", Sources: []string{"../escape"}},
		},
		{
			name: "control_char_source",
			spec: OrderSpec{Name: "x", Kind: OrderKindAcorn, Acorn: "a", Cron: "@daily", Sources: []string{"owner/repo\n"}},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.spec
			if err := s.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestIsDueCronAndDedupWindow(t *testing.T) {
	syd, err := ResolveCronLocation("Australia/Sydney")
	if err != nil {
		t.Fatal(err)
	}
	order := OrderSpec{
		Name:               "morning-digest",
		Kind:               OrderKindCustom,
		Cron:               "0 8 * * *",
		Timezone:           "Australia/Sydney",
		DedupWindowSeconds: 3600,
	}

	now := time.Date(2026, 12, 10, 8, 5, 0, 0, syd)
	if !IsDue(order, nil, now) {
		t.Fatal("expected cron order with no history to be due")
	}

	// Ran at 08:01 for the 08:00 slot -> not due at 08:05.
	p, _ := json.Marshal(ledger.OrderRunPayload{OrderName: "morning-digest", Kind: OrderKindCustom, Status: "ok"})
	ranThisSlot := []ledger.Envelope{
		{Seq: 1, TS: time.Date(2026, 12, 10, 8, 1, 0, 0, syd), Type: ledger.EventOrderCompleted, Payload: p},
	}
	if IsDue(order, ranThisSlot, now) {
		t.Fatal("expected cron order already run in current slot not to be due")
	}

	// Even if slot were earlier, dedup window of 3600s blocks re-run within 1h.
	orderHourly := order
	orderHourly.Cron = "*/10 * * * *"
	if IsDue(orderHourly, ranThisSlot, time.Date(2026, 12, 10, 8, 25, 0, 0, syd)) {
		t.Fatal("expected dedup window to block re-run within 3600s")
	}
	if !IsDue(orderHourly, ranThisSlot, time.Date(2026, 12, 10, 9, 5, 0, 0, syd)) {
		t.Fatal("expected order to be due once dedup window elapsed and new slot arrived")
	}
}

func TestRunAcornOrderDryRunApprovalAndHistory(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	acornDir := filepath.Join(home, ".config", "bsq", "acorns", "morning-brief")
	if err := os.MkdirAll(acornDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(`{"name":"morning-brief","version":"0.1.0","artifact_mode":"document"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	ordersJSON := `{"orders":[{
		"name":"daily-brief",
		"acorn":"morning-brief",
		"cron":"0 7 * * *",
		"timezone":"UTC",
		"sources":["gofastercloud/bordersquirrel"],
		"approval":"pwa-faceid",
		"dedup_window_seconds":1800
	}]}`
	if err := os.WriteFile(filepath.Join(dir, ".bsq", "orders.json"), []byte(ordersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	getenv := testEnvMap(map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
	})
	now := time.Date(2026, 12, 10, 7, 15, 0, 0, time.UTC)

	// Dry-run must resolve acorn without writing ledger or history.
	dryRes, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir: dir,
		Name:    "daily-brief",
		DryRun:  true,
		Now:     func() time.Time { return now },
		Getenv:  getenv,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if len(dryRes) != 1 || dryRes[0].Status != "dry_run" || !strings.Contains(dryRes[0].Summary, "acorn=morning-brief") {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	hist, err := LoadOrderHistory(OrdersRunOptions{Workdir: dir}, "", 10)
	if err != nil || len(hist) != 0 {
		t.Fatalf("expected empty history after dry-run, got len=%d err=%v", len(hist), err)
	}

	// Real run with injectable RunAcorn hook + pwa-faceid approval.
	res, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir: dir,
		DueOnly: true,
		Now:     func() time.Time { return now },
		Getenv:  getenv,
		RunAcorn: func(_ context.Context, req AcornOrderRunRequest) (string, string, error) {
			if req.Acorn == nil || req.Acorn.Manifest.Name != "morning-brief" {
				t.Fatalf("unexpected acorn in request: %+v", req.Acorn)
			}
			return "ok", "drafted 3 changelog items", nil
		},
	})
	if err != nil {
		t.Fatalf("RunOrders acorn failed: %v", err)
	}
	if len(res) != 1 || res[0].Status != "draft_pending_approval" || res[0].Acorn != "morning-brief" {
		t.Fatalf("unexpected acorn run result: %+v", res)
	}

	// Verify history record and EventEscalationOpened in ledger.
	hist, err = LoadOrderHistory(OrdersRunOptions{Workdir: dir}, "daily-brief", 10)
	if err != nil {
		t.Fatalf("LoadOrderHistory: %v", err)
	}
	if len(hist) != 1 || hist[0].Status != "draft_pending_approval" || hist[0].Approval != OrderApprovalPWAFaceID {
		t.Fatalf("unexpected order history: %+v", hist)
	}

	envs := readLedgerHistoryBestEffort(ResolveLedgerDir(dir), func() time.Time { return now })
	sawEscalation := false
	for _, env := range envs {
		if env.Type == ledger.EventEscalationOpened {
			sawEscalation = true
		}
	}
	if !sawEscalation {
		t.Fatal("expected EventEscalationOpened to be recorded for pwa-faceid order")
	}
}

func TestRunOrders_TrustedActorAndForkGate(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)

	ordersPath := filepath.Join(dir, "orders.json")
	if err := os.WriteFile(ordersPath, []byte(`[{"name":"triage-scan","kind":"triage","interval":"24h","repos":["org/repo"]}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Untrusted label actor blocks RunOrders.
	_, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir:       dir,
		File:          ordersPath,
		LedgerDir:     filepath.Join(dir, ".bsq"),
		TriggerRepo:   "org/repo",
		TriggerNumber: 55,
		TriggerLabel:  "bsq:ready",
		Timeline: stubTimelineLister{events: []TimelineEvent{
			{Event: "labeled", CreatedAt: now, Actor: TimelineActor{Login: "external", Type: "User"}, Label: &TimelineLabel{Name: "bsq:ready"}},
		}},
	})
	if err == nil {
		t.Fatal("expected untrusted label actor to block RunOrders")
	}

	// Untrusted fork PR blocks RunOrders.
	_, err = RunOrders(context.Background(), OrdersRunOptions{
		Workdir:     dir,
		File:        ordersPath,
		LedgerDir:   filepath.Join(dir, ".bsq"),
		TriggerRepo: "org/repo",
		TriggerPR: &GHPullRequest{
			Number:           56,
			HeadRepoFullName: "attacker/repo",
			BaseRepoFullName: "org/repo",
			IsFork:           true,
			AuthorLogin:      "attacker",
			AuthorType:       "User",
		},
	})
	if err == nil {
		t.Fatal("expected untrusted fork PR to block RunOrders")
	}

	// Verified trusted actor allows OrderKindTriage to run read-only.
	res, err := RunOrders(context.Background(), OrdersRunOptions{
		Workdir:       dir,
		File:          ordersPath,
		LedgerDir:     filepath.Join(dir, ".bsq"),
		TriggerRepo:   "org/repo",
		TriggerNumber: 55,
		TriggerLabel:  "bsq:ready",
		TrustedActors: []string{"trusted-dev"},
		Timeline: stubTimelineLister{events: []TimelineEvent{
			{Event: "labeled", CreatedAt: now, Actor: TimelineActor{Login: "trusted-dev", Type: "User"}, Label: &TimelineLabel{Name: "bsq:ready"}},
		}},
		Getenv: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("expected trusted actor RunOrders to succeed, got %v", err)
	}
	if len(res) != 1 || res[0].Kind != OrderKindTriage || res[0].Status != "ok" {
		t.Fatalf("unexpected triage order result: %+v", res)
	}
}
