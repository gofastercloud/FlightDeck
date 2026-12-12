package report

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestParseStatsScope(t *testing.T) {
	cases := []struct {
		raw     string
		want    StatsScope
		wantErr bool
	}{
		{"", StatsScopeRepo, false},
		{"repo", StatsScopeRepo, false},
		{" PROJECT ", StatsScopeProject, false},
		{"User", StatsScopeUser, false},
		{"team", StatsScopeTeam, false},
		{"org", "", true},
		{"unknown", "", true},
	}
	for _, tc := range cases {
		got, err := ParseStatsScope(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseStatsScope(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("ParseStatsScope(%q)=%q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestParseStatsSince(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	ts, win, err := ParseStatsSince("", now)
	if err != nil || win != "7d" || !ts.Equal(now.Add(-7*24*time.Hour)) {
		t.Fatalf("default ParseStatsSince = (%v, %q, %v)", ts, win, err)
	}

	ts, win, err = ParseStatsSince("24h", now)
	if err != nil || win != "24h" || !ts.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("24h ParseStatsSince = (%v, %q, %v)", ts, win, err)
	}

	ts, win, err = ParseStatsSince("30d", now)
	if err != nil || win != "30d" || !ts.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("30d ParseStatsSince = (%v, %q, %v)", ts, win, err)
	}

	ts, win, err = ParseStatsSince("all", now)
	if err != nil || win != "all" || !ts.IsZero() {
		t.Fatalf("all ParseStatsSince = (%v, %q, %v)", ts, win, err)
	}

	for _, bad := range []string{"0d", "-7d", "0s", "-1h", "bogus", "d"} {
		if _, _, err := ParseStatsSince(bad, now); err == nil {
			t.Fatalf("expected error for invalid window %q", bad)
		}
	}
}

func TestCollectStatsRepoFullMetricsAndDeduplication(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	// Write Critic verdicts in BOTH .bsq/verdicts and .flightdeck/verdicts,
	// plus a duplicate CRITIC_VERDICT in ledger.jsonl.
	bsqVerdicts := filepath.Join(dir, ".bsq", "verdicts")
	fdVerdicts := filepath.Join(dir, ".flightdeck", "verdicts")
	if err := os.MkdirAll(bsqVerdicts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fdVerdicts, 0o755); err != nil {
		t.Fatal(err)
	}

	v1Fail := gate.CriticVerdict{
		SchemaVersion: "1",
		TaskID:        "task-1",
		Verdict:       gate.VerdictFail,
		Attempt:       1,
		DiffSHA:       strings.Repeat("a", 40),
		CreatedAt:     now.Add(-2 * time.Hour),
		EvidenceCommands: []gate.EvidenceCommand{
			{Command: "ruff check .", ExitCode: 1},
			{Command: "go test ./...", ExitCode: 0},
		},
		BlockingFindings: []gate.BlockingFinding{
			{Code: gate.FindingLinterFailed, Severity: gate.SeverityBlocking, File: "a.py", Line: 1, Message: "[ruff:E501] line too long"},
		},
		AdvisoryFindings: []gate.AdvisoryFinding{
			{Code: gate.FindingLinterFailed, Severity: gate.SeverityAdvisory, File: "b.go", Line: 2, Message: "[gofmt] needs formatting"},
		},
	}
	v1Pass := gate.CriticVerdict{
		SchemaVersion: "1",
		TaskID:        "task-1",
		Verdict:       gate.VerdictPass,
		Attempt:       2,
		DiffSHA:       strings.Repeat("b", 40),
		CreatedAt:     now.Add(-1 * time.Hour),
		EvidenceCommands: []gate.EvidenceCommand{
			{Command: "ruff check .", ExitCode: 0},
			{Command: "go test ./...", ExitCode: 0},
		},
	}
	v2Pass := gate.CriticVerdict{
		SchemaVersion: "1",
		TaskID:        "task-2",
		Verdict:       gate.VerdictPass,
		Attempt:       1,
		DiffSHA:       strings.Repeat("c", 40),
		CreatedAt:     now.Add(-30 * time.Minute),
		EvidenceCommands: []gate.EvidenceCommand{
			{Command: "go test ./...", ExitCode: 1},
		},
	}

	writeVerdictJSON(t, filepath.Join(bsqVerdicts, "task-1-attempt-1.json"), v1Fail)
	writeVerdictJSON(t, filepath.Join(fdVerdicts, "task-1-attempt-1.json"), v1Fail) // duplicate on disk
	writeVerdictJSON(t, filepath.Join(bsqVerdicts, "task-1-attempt-2.json"), v1Pass)
	writeVerdictJSON(t, filepath.Join(bsqVerdicts, "task-2-attempt-1.json"), v2Pass)

	// Open ledger and write duplicate CRITIC_VERDICT, ORDER_COMPLETED, PR_MERGED, and UsageAttribution.
	store, _, err := ledger.Open(ledger.Options{
		Dir: filepath.Join(dir, ".bsq"),
		Now: func() time.Time { return now.Add(-1 * time.Hour) },
	})
	if err != nil {
		t.Fatal(err)
	}
	v1FailBytes, _ := json.Marshal(v1Fail)
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventCriticVerdict,
		Session: "FD-repo",
		TaskID:  "task-1",
		Payload: v1FailBytes,
		Usage: &ledger.UsageAttribution{
			Backend:          "agy",
			Model:            "gemini-4-hydrogen-medium",
			InputTokens:      1000,
			CachedTokens:     400,
			OutputTokens:     500,
			EstCostMicrosUSD: 2500,
		},
	}); err != nil {
		t.Fatal(err)
	}
	orderBytes, _ := json.Marshal(ledger.OrderRunPayload{
		OrderName: "nightly-lint",
		Kind:      "lint",
		Status:    "ok",
	})
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventOrderCompleted,
		Session: "FD-repo",
		Payload: orderBytes,
		Usage: &ledger.UsageAttribution{
			Backend:          "agy",
			Model:            "gemini-4-hydrogen-medium",
			InputTokens:      1000,
			CachedTokens:     600,
			OutputTokens:     500,
			EstCostMicrosUSD: 1500,
		},
	}); err != nil {
		t.Fatal(err)
	}
	// PR #10 is also returned by FetchPRs, PR #11 is ledger-only.
	for _, prNum := range []int{10, 11} {
		b, _ := json.Marshal(ledger.MergedPRInfo{PR: prNum, MergedAt: now.Add(-20 * time.Minute)})
		if _, err := store.Append(ledger.Envelope{Type: ledger.EventPRMerged, Session: "FD-repo", Payload: b}); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.Close()

	mergedAt10 := now.Add(-2 * time.Hour)
	closedAt12 := now.Add(-1 * time.Hour)
	oldTime := now.Add(-10 * 24 * time.Hour)

	deps := &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud", "bordersquirrel", nil },
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
		FetchPRs: func(context.Context, string, *time.Time) ([]StatsPR, error) {
			return []StatsPR{
				{Repo: "gofastercloud/bordersquirrel", Number: 10, Author: "alice", State: "MERGED", Additions: 300, Deletions: 100, CreatedAt: now.Add(-3 * time.Hour), MergedAt: &mergedAt10},
				{Repo: "gofastercloud/bordersquirrel", Number: 12, Author: "bob", State: "CLOSED", Additions: 50, Deletions: 50, CreatedAt: now.Add(-4 * time.Hour), ClosedAt: &closedAt12},
				{Repo: "gofastercloud/bordersquirrel", Number: 13, Author: "alice", State: "OPEN", Additions: 200, Deletions: 0, CreatedAt: now.Add(-30 * time.Minute)},
				// Outside 7d window:
				{Repo: "gofastercloud/bordersquirrel", Number: 9, Author: "alice", State: "OPEN", Additions: 999, Deletions: 999, CreatedAt: oldTime},
			}, nil
		},
	}

	report, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Workdir: dir,
		Since:   "7d",
	}, deps)
	if err != nil {
		t.Fatalf("CollectStats failed: %v", err)
	}

	if report.SchemaVersion != 1 || report.Scope != StatsScopeRepo || report.Window != "7d" {
		t.Fatalf("unexpected report metadata: %+v", report)
	}

	// Delivery: PRs 10, 12, 13 opened (3); PRs 10 + 11 merged (2); PR 12 closed (1).
	// Additions: 300+50+200 = 550; Deletions: 100+50+0 = 150; Net: 400; Gross: 700.
	d := report.Totals.Delivery
	if d.PRsOpened != 3 || d.PRsMerged != 2 || d.PRsClosed != 1 || d.Additions != 550 || d.Deletions != 150 || d.NetLoC != 400 || d.GrossLoC != 700 {
		t.Fatalf("unexpected delivery metrics: %+v", d)
	}

	// Quality: 2 tasks (task-1 failed once then passed; task-2 passed first try).
	q := report.Totals.Quality
	if q.PRsEvaluated != 2 || q.PRsRejected != 1 || q.CriticRounds != 1 || q.FirstPassApproved != 1 || q.FirstPassApprovalRate != 0.5 {
		t.Fatalf("unexpected quality metrics: %+v", q)
	}

	// Code Quality: ruff 1 error, gofmt 1 warning; lint runs: 2 (v1Fail, v1Pass) + 1 (order) = 3, passes = 2; test runs: 3, passes = 2.
	cq := report.Totals.CodeQuality
	if cq.TotalErrors != 1 || cq.TotalWarnings != 1 || cq.ToolDiagnostics["ruff"].Errors != 1 || cq.ToolDiagnostics["gofmt"].Warnings != 1 {
		t.Fatalf("unexpected tool diagnostics: %+v", cq)
	}
	if cq.LintRuns != 3 || cq.LintPasses != 2 || cq.TestRuns != 3 || cq.TestPasses != 2 {
		t.Fatalf("unexpected lint/test counts: %+v", cq)
	}

	// Tokens: Input 2000, Cached 1000 (33.3% = 1000/(2000+1000)), Output 1000, Cost 4000 micros ($0.004),
	// Total tokens 4000 / 2 merged PRs = 2000; 4000 / 0.7 kLoC.
	tok := report.Totals.Tokens
	wantCacheHitRate := 1000.0 / 3000.0
	if tok.InputTokens != 2000 || tok.CachedTokens != 1000 || tok.OutputTokens != 1000 || tok.EstCostMicrosUSD != 4000 {
		t.Fatalf("unexpected token metrics: %+v", tok)
	}
	if tok.CacheHitRate < wantCacheHitRate-1e-9 || tok.CacheHitRate > wantCacheHitRate+1e-9 {
		t.Fatalf("expected CacheHitRate=%v, got %v", wantCacheHitRate, tok.CacheHitRate)
	}
	if tok.TokensPerMergedPR != 2000 {
		t.Fatalf("expected TokensPerMergedPR=2000, got %v", tok.TokensPerMergedPR)
	}
	if tok.TokensPerKLoC <= 0 {
		t.Fatalf("expected positive TokensPerKLoC, got %v", tok.TokensPerKLoC)
	}

	text := FormatStatsText(report)
	for _, want := range []string{"bsq stats", "Delivery:", "Quality:", "Code Quality:", "Tokens:", "ruff(1e/0w)", "Rollups:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("FormatStatsText missing %q:\n%s", want, text)
		}
	}
}

func TestCollectStatsOfflineFallbackAndDivByZeroGuards(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	deps := &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud", "bordersquirrel", nil },
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
		FetchPRs: func(context.Context, string, *time.Time) ([]StatsPR, error) {
			return nil, errors.New("gh not authenticated")
		},
	}

	report, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Workdir: dir,
		Since:   "all",
	}, deps)
	if err != nil {
		t.Fatalf("expected non-fatal offline fallback, got err: %v", err)
	}
	if len(report.Warnings) == 0 || !strings.Contains(report.Warnings[0], "gh not authenticated") {
		t.Fatalf("expected warning about github PRs, got %v", report.Warnings)
	}
	if report.Totals.Quality.FirstPassApprovalRate != 0 || report.Totals.Tokens.CacheHitRate != 0 || report.Totals.Tokens.TokensPerMergedPR != 0 || report.Totals.Tokens.TokensPerKLoC != 0 {
		t.Fatalf("expected 0 rates on empty data, got %+v", report.Totals)
	}
}

func TestCollectStatsProjectUserTeamScopes(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ws1 := t.TempDir()
	ws2 := t.TempDir()

	// Seed APPROVAL_RESOLVED in ws1 for user & team attribution.
	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(ws1, ".bsq"), Now: func() time.Time { return now.Add(-1 * time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	apBytes, _ := json.Marshal(ledger.ApprovalResolvedPayload{
		ApprovalID: "ap-1",
		Action:     "merge",
		PRNumber:   1,
		OrgID:      "platform-team",
		UserID:     "alice",
	})
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventApprovalResolved,
		Session: "FD-a",
		Payload: apBytes,
		Usage:   &ledger.UsageAttribution{Backend: "agy", Model: "m", InputTokens: 500, OutputTokens: 100},
	}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	mergedAt := now.Add(-30 * time.Minute)
	deps := &StatsDeps{
		Now:       func() time.Time { return now },
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
		DiscoverFleet: func(opts fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Project: opts.Project,
				Sessions: []fleet.FleetSession{
					{Session: "FD-a", Workspace: ws1, Repos: []string{"org/repo-a"}},
					{Session: "FD-b", Workspace: ws2, Repos: []string{"org/repo-b"}},
				},
				UnreachableHosts: []fleet.UnreachableHost{{Host: "pi-2", Error: "timeout"}},
			}
		},
		FetchPRs: func(_ context.Context, repo string, _ *time.Time) ([]StatsPR, error) {
			if repo == "org/repo-a" {
				return []StatsPR{{Repo: repo, Number: 1, Author: "alice", State: "MERGED", Additions: 10, Deletions: 2, CreatedAt: now.Add(-2 * time.Hour), MergedAt: &mergedAt}}, nil
			}
			return []StatsPR{{Repo: repo, Number: 2, Author: "bob", State: "OPEN", Additions: 20, Deletions: 5, CreatedAt: now.Add(-2 * time.Hour)}}, nil
		},
	}

	// Project scope
	projRep, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeProject, Project: "demo", Since: "7d"}, deps)
	if err != nil {
		t.Fatalf("project scope failed: %v", err)
	}
	if len(projRep.Rollups) != 2 || projRep.Rollups[0].Key != "org/repo-a" || projRep.Rollups[1].Key != "org/repo-b" {
		t.Fatalf("unexpected project rollups: %+v", projRep.Rollups)
	}
	if len(projRep.Warnings) == 0 || !strings.Contains(projRep.Warnings[0], "pi-2") {
		t.Fatalf("expected unreachable host warning, got %v", projRep.Warnings)
	}

	// User scope
	userDeps := &StatsDeps{
		Now:         deps.Now,
		ResolveRepo: func(string) (string, string, error) { return "org", "repo-a", nil },
		FetchPRs:    deps.FetchPRs,
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
	}
	userRep, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeUser, Workdir: ws1, Since: "7d"}, userDeps)
	if err != nil {
		t.Fatalf("user scope failed: %v", err)
	}
	if len(userRep.Rollups) != 1 || userRep.Rollups[0].Key != "alice" || userRep.Rollups[0].Metrics.Tokens.InputTokens != 500 {
		t.Fatalf("unexpected user rollups: %+v", userRep.Rollups)
	}

	// Team scope (org/repo-a has platform-team, and an unattributed PR falls back to "local")
	teamDeps := &StatsDeps{
		Now:         deps.Now,
		ResolveRepo: func(string) (string, string, error) { return "org", "repo-a", nil },
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
		FetchPRs: func(_ context.Context, repo string, _ *time.Time) ([]StatsPR, error) {
			return []StatsPR{
				{Repo: repo, Number: 1, Author: "alice", State: "MERGED", CreatedAt: now.Add(-2 * time.Hour), MergedAt: &mergedAt},
				{Repo: repo, Number: 99, Author: "bob", State: "OPEN", CreatedAt: now.Add(-1 * time.Hour)},
			}, nil
		},
	}
	teamRep, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeTeam, Workdir: ws1, Since: "7d"}, teamDeps)
	if err != nil {
		t.Fatalf("team scope failed: %v", err)
	}
	if len(teamRep.Rollups) != 2 || teamRep.Rollups[0].Key != "platform-team" || teamRep.Rollups[1].Key != "local" {
		t.Fatalf("unexpected team rollups: %+v", teamRep.Rollups)
	}
}

func TestCollectStatsGHAppRESTClientAndCLIFallback(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_test_token",
				"expires_at": now.Add(time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/gofastercloud/bordersquirrel/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     42,
					"title":      "feat: stats",
					"state":      "closed",
					"created_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
					"updated_at": now.Add(-1 * time.Hour).Format(time.RFC3339),
					"merged_at":  now.Add(-1 * time.Hour).Format(time.RFC3339),
					"user":       map[string]string{"login": "alice"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/gofastercloud/bordersquirrel/pulls/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"additions": 120,
				"deletions": 30,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := gh.GHAppConfig{
		AppID:          "123",
		InstallationID: "456",
		PrivateKeyPath: keyPath,
		APIBaseURL:     srv.URL,
		HTTPClient:     srv.Client(),
	}

	rep, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Repo:    "gofastercloud/bordersquirrel",
		Workdir: t.TempDir(),
		Since:   "7d",
	}, &StatsDeps{
		Now:         func() time.Time { return now },
		GHAppConfig: &cfg,
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("GH App stats failed: %v", err)
	}
	if rep.Totals.Delivery.PRsMerged != 1 || rep.Totals.Delivery.Additions != 120 || rep.Totals.Delivery.Deletions != 30 {
		t.Fatalf("unexpected GH App delivery metrics: %+v (warnings=%v)", rep.Totals.Delivery, rep.Warnings)
	}

	// Test `gh` CLI fallback when no GH App is configured.
	binDir := t.TempDir()
	ghScript := filepath.Join(binDir, "gh")
	scriptBody := `#!/bin/sh
echo '[{"number":7,"title":"cli pr","additions":40,"deletions":10,"state":"OPEN","createdAt":"2026-12-10T10:00:00Z","author":{"login":"bob"}}]'
`
	if err := os.WriteFile(ghScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(bsq.EnvGHAppConfigDir, filepath.Join(t.TempDir(), "missing"))
	t.Setenv(bsq.EnvGHAppID, "")
	t.Setenv(bsq.EnvGHAppInstallationID, "")
	t.Setenv(bsq.EnvGHAppPrivateKeyPath, "")

	cliRep, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Repo:    "gofastercloud/bordersquirrel",
		Workdir: t.TempDir(),
		Since:   "7d",
	}, &StatsDeps{
		Now:       func() time.Time { return now },
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("gh CLI fallback failed: %v", err)
	}
	if cliRep.Totals.Delivery.PRsOpened != 1 || cliRep.Totals.Delivery.Additions != 40 || cliRep.Totals.Delivery.Deletions != 10 {
		t.Fatalf("unexpected gh CLI fallback metrics: %+v", cliRep.Totals.Delivery)
	}
}

func writeVerdictJSON(t *testing.T, path string, v gate.CriticVerdict) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectStats_CacheHitRateCapAndScopeAttributionAndPRHistory(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	verdictsDir := filepath.Join(dir, ".bsq", "verdicts")
	if err := os.MkdirAll(verdictsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Local verdict for pr-10 (owned by alice).
	writeVerdictJSON(t, filepath.Join(verdictsDir, "pr-10-attempt-1.json"), gate.CriticVerdict{
		SchemaVersion: gate.VerdictSchemaVersion,
		TaskID:        "pr-10",
		Verdict:       gate.VerdictPass,
		Attempt:       1,
		DiffSHA:       strings.Repeat("a", 40),
		CreatedAt:     now.Add(-2 * time.Hour),
	})

	// Ledger: approval for pr-10 (team-alpha) and pr-11 (bob, team-beta) + high-cache usage.
	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(dir, ".bsq")})
	if err != nil {
		t.Fatal(err)
	}
	ap10, _ := json.Marshal(ledger.ApprovalResolvedPayload{
		PRNumber: 10, UserID: "alice", OrgID: "team-alpha",
	})
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventApprovalResolved,
		Session: "sess-a",
		Payload: ap10,
		Usage: &ledger.UsageAttribution{
			Backend: "acp", Model: "m", InputTokens: 1000, CachedTokens: 9000, OutputTokens: 500, EstCostMicrosUSD: 100,
		},
	}); err != nil {
		t.Fatal(err)
	}
	ap11, _ := json.Marshal(ledger.ApprovalResolvedPayload{
		PRNumber: 11, UserID: "bob", OrgID: "team-beta",
	})
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventApprovalResolved,
		Session: "sess-b",
		Payload: ap11,
	}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	merged10 := now.Add(-1 * time.Hour)
	merged11 := now.Add(-30 * time.Minute)
	prs := []StatsPR{
		{
			Repo: "gofastercloud/bordersquirrel", Number: 10, Author: "alice", State: "MERGED",
			Additions: 500, Deletions: 500, CreatedAt: now.Add(-3 * time.Hour), MergedAt: &merged10,
		},
		{
			// No local verdict -> PR history fallback: 2 CHANGES_REQUESTED + Approved by CTO.
			Repo: "gofastercloud/bordersquirrel", Number: 11, Author: "bob", State: "MERGED",
			Additions: 200, Deletions: 0, CreatedAt: now.Add(-2 * time.Hour), MergedAt: &merged11,
			ChangesRequests: 2, ApprovedByCTO: true,
		},
		{
			// No local verdict -> PR history fallback: [CRITIC_VERDICT] PASS comment.
			Repo: "gofastercloud/bordersquirrel", Number: 12, Author: "carol", State: "OPEN",
			Additions: 50, Deletions: 0, CreatedAt: now.Add(-1 * time.Hour),
			CriticComments: []string{"[CRITIC_VERDICT] PASS - looks good"},
		},
	}

	// Verify scope=user attributes verdicts to alice, bob, carol instead of "local".
	userRep, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeUser,
		Repo:    "gofastercloud/bordersquirrel",
		Workdir: dir,
		Since:   "7d",
	}, &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud", "bordersquirrel", nil },
		FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return prs, nil },
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CollectStats scope=user failed: %v", err)
	}

	// Totals: CacheHitRate = 9000 / (1000+9000) = 0.90 (never >1.0).
	if userRep.Totals.Tokens.CacheHitRate != 0.9 {
		t.Fatalf("expected CacheHitRate=0.9, got %v", userRep.Totals.Tokens.CacheHitRate)
	}
	// Totals Quality: 3 evaluated (pr-10 pass, pr-11 2 bounces + pass, pr-12 pass), 1 rejected, 2 bounces, 2 first-pass.
	q := userRep.Totals.Quality
	if q.PRsEvaluated != 3 || q.PRsRejected != 1 || q.CriticRounds != 2 || q.FirstPassApproved != 2 {
		t.Fatalf("unexpected Quality totals: %+v", q)
	}

	byUser := make(map[string]StatsRollupRow)
	for _, r := range userRep.Rollups {
		byUser[r.Key] = r
	}
	if byUser["alice"].Metrics.Quality.FirstPassApproved != 1 {
		t.Fatalf("expected alice FirstPassApproved=1, got %+v", byUser["alice"].Metrics.Quality)
	}
	if byUser["bob"].Metrics.Quality.CriticRounds != 2 || byUser["bob"].Metrics.Quality.PRsRejected != 1 {
		t.Fatalf("expected bob CriticRounds=2, PRsRejected=1, got %+v", byUser["bob"].Metrics.Quality)
	}
	if byUser["carol"].Metrics.Quality.FirstPassApproved != 1 {
		t.Fatalf("expected carol FirstPassApproved=1, got %+v", byUser["carol"].Metrics.Quality)
	}

	// Verify scope=team attributes verdicts to team-alpha and team-beta.
	teamRep, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeTeam,
		Repo:    "gofastercloud/bordersquirrel",
		Workdir: dir,
		Since:   "7d",
	}, &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud", "bordersquirrel", nil },
		FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return prs, nil },
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CollectStats scope=team failed: %v", err)
	}
	byTeam := make(map[string]StatsRollupRow)
	for _, r := range teamRep.Rollups {
		byTeam[r.Key] = r
	}
	if byTeam["team-alpha"].Metrics.Quality.FirstPassApproved != 1 {
		t.Fatalf("expected team-alpha FirstPassApproved=1, got %+v", byTeam["team-alpha"].Metrics.Quality)
	}
	if byTeam["team-beta"].Metrics.Quality.CriticRounds != 2 {
		t.Fatalf("expected team-beta CriticRounds=2, got %+v", byTeam["team-beta"].Metrics.Quality)
	}
}

func writeTestRSAPrivateKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return keyPath
}

func TestFetchStatsPRsViaGHApp_GraphQLPaginationOver100(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	keyPath := writeTestRSAPrivateKey(t)

	pageCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_test_token",
				"expires_at": now.Add(time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			pageCalls++
			var body struct {
				Variables struct {
					Cursor *string `json:"cursor"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)

			makeNodes := func(start, count int, oldTail bool) []map[string]any {
				nodes := make([]map[string]any, 0, count)
				for i := 0; i < count; i++ {
					num := start - i
					ts := now.Add(-time.Duration(i+1) * time.Minute)
					if oldTail && i == count-1 {
						ts = now.Add(-30 * 24 * time.Hour)
					}
					nodes = append(nodes, map[string]any{
						"number":    num,
						"title":     fmt.Sprintf("PR %d", num),
						"state":     "MERGED",
						"additions": 10,
						"deletions": 2,
						"createdAt": ts.Format(time.RFC3339),
						"updatedAt": ts.Format(time.RFC3339),
						"mergedAt":  ts.Format(time.RFC3339),
						"author":    map[string]string{"login": "alice"},
						"reviews": map[string]any{
							"nodes": []map[string]string{{"state": "CHANGES_REQUESTED"}},
						},
						"comments": map[string]any{
							"nodes": []map[string]string{{"body": "Approved by CTO"}},
						},
					})
				}
				return nodes
			}

			if body.Variables.Cursor == nil {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"pullRequests": map[string]any{
								"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cursor-2"},
								"nodes":    makeNodes(200, 100, false),
							},
						},
					},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"pullRequests": map[string]any{
								"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cursor-3"},
								"nodes":    makeNodes(100, 25, true),
							},
						},
					},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := gh.GHAppConfig{
		AppID:          "123",
		InstallationID: "456",
		PrivateKeyPath: keyPath,
		APIBaseURL:     srv.URL,
		HTTPClient:     srv.Client(),
	}
	since := now.Add(-7 * 24 * time.Hour)
	prs, err := fetchStatsPRsViaGHApp(context.Background(), cfg, "gofastercloud", "bordersquirrel", &since)
	if err != nil {
		t.Fatalf("fetchStatsPRsViaGHApp GraphQL failed: %v", err)
	}
	// 100 from page 1 + 24 in-window from page 2 = 124 (>100 cap!), stopped at oldTail.
	if len(prs) != 124 {
		t.Fatalf("expected 124 PRs across 2 GraphQL pages, got %d", len(prs))
	}
	if pageCalls != 2 {
		t.Fatalf("expected 2 GraphQL page calls, got %d", pageCalls)
	}
	if prs[0].ChangesRequests != 1 || !prs[0].ApprovedByCTO {
		t.Fatalf("expected ChangesRequests=1 and ApprovedByCTO=true, got %+v", prs[0])
	}
}
