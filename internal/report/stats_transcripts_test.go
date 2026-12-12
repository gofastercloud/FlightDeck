package report

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

func TestCollectTranscriptUsage_AgyAndClaudeAndDedup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)

	workdir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	// 1. Agy swarm (coord + builder) where builder touches workdir; includes an out-of-window turn.
	coordID := "swarm-coord-1"
	builderID := "swarm-builder-1"
	swarmDir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	membersJSON, _ := json.Marshal(map[string]any{
		"title": "test-swarm",
		"members": map[string]any{
			"coordinator": map[string]any{
				"conversation_id": coordID,
				"role":            "coordinator",
				"workspace":       workdir,
				"model":           "gemini-3.1-pro-high",
			},
			"builder": map[string]any{
				"conversation_id": builderID,
				"role":            "worker",
				"workspace":       workdir,
				"model":           "gemini-3-flash",
			},
		},
	})
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), membersJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	writeAgyTranscript := func(convID string, lines []string) {
		p := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		content := ""
		for _, l := range lines {
			content += l + "\n"
		}
		if err := os.WriteFile(filepath.Join(p, "transcript.jsonl"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Coordinator: 1 old turn (excluded by since) + 1 in-window turn (100 in, 50 cached, 20 out).
	oldTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-48 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3.1-pro-high",
		"input_tokens":      9999,
		"cache_read_tokens": 9999,
		"output_tokens":     9999,
	})
	coordTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-2 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3.1-pro-high",
		"input_tokens":      100,
		"cache_read_tokens": 50,
		"output_tokens":     20,
	})
	writeAgyTranscript(coordID, []string{string(oldTurn), string(coordTurn)})

	// Builder: 1 in-window turn (200 in, 100 cached, 40 out).
	builderTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-1 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      200,
		"cache_read_tokens": 100,
		"output_tokens":     40,
	})
	writeAgyTranscript(builderID, []string{string(builderTurn)})

	// 2. Standalone Agy session touching workdir via tool call (300 in, 0 cached, 60 out).
	standaloneID := "standalone-agy-1"
	standaloneTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-30 * time.Minute).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      300,
		"cache_read_tokens": 0,
		"output_tokens":     60,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "main.go")}},
		},
	})
	writeAgyTranscript(standaloneID, []string{string(standaloneTurn)})

	// 3. Unrelated Agy session touching another directory (must be excluded).
	otherID := "other-agy-1"
	otherTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-30 * time.Minute).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      8888,
		"cache_read_tokens": 0,
		"output_tokens":     8888,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": "/tmp/unrelated-repo/foo.go"}},
		},
	})
	writeAgyTranscript(otherID, []string{string(otherTurn)})

	// 4. Stale Agy session whose mtime is before since (must be skipped).
	staleID := "stale-agy-1"
	staleTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-1 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      7777,
		"cache_read_tokens": 0,
		"output_tokens":     7777,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "stale.go")}},
		},
	})
	writeAgyTranscript(staleID, []string{string(staleTurn)})
	stalePath := filepath.Join(brainDir, staleID, ".system_generated", "logs", "transcript.jsonl")
	oldMtime := now.Add(-48 * time.Hour)
	if err := os.Chtimes(stalePath, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}

	// 5. Claude project session touching workdir (streaming chunks with same message ID -> deduplicated!).
	clProjDir := filepath.Join(claudeDir, "projects", "test-proj")
	if err := os.MkdirAll(clProjDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clChunk1, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now.Add(-40 * time.Minute).Format(time.RFC3339),
		"cwd":       workdir,
		"message": map[string]any{
			"id":    "msg_1",
			"model": "claude-sonnet-4-6",
			"usage": map[string]any{
				"input_tokens":                400,
				"cache_creation_input_tokens": 100,
				"cache_read_input_tokens":     250,
				"output_tokens":               50,
			},
		},
	})
	clChunk2, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now.Add(-40 * time.Minute).Format(time.RFC3339),
		"cwd":       workdir,
		"message": map[string]any{
			"id":    "msg_1",
			"model": "claude-sonnet-4-6",
			"usage": map[string]any{
				"input_tokens":                400,
				"cache_creation_input_tokens": 100,
				"cache_read_input_tokens":     250,
				"output_tokens":               80,
			},
		},
	})
	if err := os.WriteFile(filepath.Join(clProjDir, "cl-sess-1.jsonl"), []byte(string(clChunk1)+"\n"+string(clChunk2)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 6. Ledger has bsq acp usage (50 in, 10 cached, 15 out) + a duplicate session entry for "dup-agy-sess".
	dupID := "dup-agy-sess"
	dupTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-15 * time.Minute).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      5000,
		"cache_read_tokens": 0,
		"output_tokens":     5000,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "dup.go")}},
		},
	})
	writeAgyTranscript(dupID, []string{string(dupTurn)})

	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(workdir, ".bsq")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventTurnCompleted,
		Session: "acp-sess-1",
		Usage: &ledger.UsageAttribution{
			Backend:          "acp",
			Model:            "gemini-3-flash",
			InputTokens:      50,
			CachedTokens:     10,
			OutputTokens:     15,
			EstCostMicrosUSD: 100,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventTurnCompleted,
		Session: dupID,
		Usage: &ledger.UsageAttribution{
			Backend:          "agy",
			Model:            "gemini-3-flash",
			InputTokens:      111,
			CachedTokens:     0,
			OutputTokens:     22,
			EstCostMicrosUSD: 50,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	// Run CollectStats and verify totals!
	report, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Repo:    "gofastercloud/bordersquirrel",
		Workdir: workdir,
		Since:   "24h",
	}, &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud", "bordersquirrel", nil },
		FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
		BrainDir:    brainDir,
		ClaudeDir:   claudeDir,
	})
	if err != nil {
		t.Fatalf("CollectStats failed: %v", err)
	}

	// Expected InputTokens:
	// - Agy coord (100) + builder (200) + standalone (300) = 600
	// - Claude (400 + 100 = 500)
	// - Ledger acp (50) + ledger dupID (111) = 161
	// Total Input = 600 + 500 + 161 = 1261
	// Expected CachedTokens: 50 + 100 + 0 + 250 + 10 + 0 = 410
	// Expected OutputTokens: 20 + 40 + 60 + 80 + 15 + 22 = 237
	tok := report.Totals.Tokens
	if tok.InputTokens != 1261 || tok.CachedTokens != 410 || tok.OutputTokens != 237 {
		t.Fatalf("unexpected token totals: %+v (want in=1261, cached=410, out=237)", tok)
	}
	if tok.EstCostMicrosUSD <= 0 {
		t.Fatalf("expected positive EstCostMicrosUSD, got %d", tok.EstCostMicrosUSD)
	}
	if tok.CacheHitRate > 1.0 || tok.CacheHitRate <= 0 {
		t.Fatalf("expected CacheHitRate in (0, 1], got %v", tok.CacheHitRate)
	}
	_ = since
}

func TestCollectAgyTranscriptUsage_Scale1000DirsFast(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	oldMtime := now.Add(-30 * 24 * time.Hour)

	brainDir := t.TempDir()
	workdir := t.TempDir()

	for i := 0; i < 1000; i++ {
		logDir := filepath.Join(brainDir, fmt.Sprintf("conv-%04d", i), ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		tp := filepath.Join(logDir, "transcript.jsonl")
		if err := os.WriteFile(tp, []byte(`{"type":"PLANNER_RESPONSE","input_tokens":100}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tp, oldMtime, oldMtime); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	usage := telemetry.CollectTranscriptUsage(telemetry.UsageRollupOptions{
		BrainDir:       brainDir,
		Workdirs:       []string{workdir},
		Since:          &since,
		MinCacheHitPct: telemetry.DefaultCacheHitMinPct,
	})
	elapsed := time.Since(start)
	if usage.InputTokens != 0 {
		t.Fatalf("expected 0 tokens from old mtime dirs, got %+v", usage)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("scanning 1000 stale brain dirs took too long: %v", elapsed)
	}
}

func TestCollectStats_CacheRegressionAlert(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	brainDir := t.TempDir()
	workdir := t.TempDir()
	convID := "conv-regress-1"
	logDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}

	targetFile := filepath.Join(workdir, "main.go")
	lines := []string{
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":%q,"model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":%q}}]}`, now.Add(-3*time.Minute).Format(time.RFC3339), targetFile),
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":%q,"model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now.Add(-2*time.Minute).Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":%q,"model":"gemini-4-neon-high","input_tokens":8000,"cache_read_tokens":2000,"output_tokens":100}`, now.Add(-1*time.Minute).Format(time.RFC3339)),
	}
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Repo:    "acme/widget",
		Workdir: workdir,
		Since:   "24h",
	}, &StatsDeps{
		Now:       func() time.Time { return now },
		Getenv:    func(string) string { return "" },
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
		FetchPRs:  func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if report.CacheRegressionAlert == nil {
		t.Fatal("expected CacheRegressionAlert on StatsReport")
	}
	if report.CacheRegressionAlert.Agent != convID {
		t.Fatalf("alert.Agent = %q, want %q", report.CacheRegressionAlert.Agent, convID)
	}
	text := FormatStatsText(report)
	if !strings.Contains(text, "Cache Alert:") || !strings.Contains(text, "REGRESSION") {
		t.Fatalf("expected Cache Alert line in FormatStatsText:\n%s", text)
	}
}
