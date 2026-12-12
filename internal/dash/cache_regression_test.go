package dash

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDetectCacheRegression(t *testing.T) {
	t.Parallel()
	// Fewer than 3 non-trivial turns should not fire.
	if got := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 9000, CacheReadTokens: 1000},
	}, "cto", 65); got != nil {
		t.Fatalf("expected nil for <3 turns, got %+v", got)
	}

	// Tiny prompts (< 500 tokens) should be ignored and not cause false positives.
	if got := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 200, CacheReadTokens: 0}, // tiny prompt
	}, "cto", 65); got != nil {
		t.Fatalf("expected nil when tiny turn is ignored, got %+v", got)
	}

	// Cold-start / low baseline (< 70%) should not fire.
	if got := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 5000, CacheReadTokens: 5000},
		{InputTokens: 5000, CacheReadTokens: 5000},
		{InputTokens: 9000, CacheReadTokens: 1000},
	}, "cto", 65); got != nil {
		t.Fatalf("expected nil when baseline < 70%%, got %+v", got)
	}

	// Healthy baseline (90%) followed by sharp drop to 30% MUST fire.
	alert := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 7000, CacheReadTokens: 3000},
	}, "builder-1", 65)
	if alert == nil {
		t.Fatal("expected regression alert on 90% -> 30% drop")
	}
	if alert.Agent != "builder-1" || alert.TurnsEvaluated != 3 {
		t.Fatalf("unexpected alert metadata: %+v", alert)
	}
	if alert.DropPct < 59 || alert.RecentPct > 31 {
		t.Fatalf("unexpected percentages: %+v", alert)
	}

	// Drop >= 20pp even when recent is above minPct (e.g. 95% -> 72% with minPct=65) MUST fire.
	dropAlert := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 500, CacheReadTokens: 9500},
		{InputTokens: 500, CacheReadTokens: 9500},
		{InputTokens: 2800, CacheReadTokens: 7200},
	}, "cto", 65)
	if dropAlert == nil || !strings.Contains(dropAlert.Reason, "dropped") {
		t.Fatalf("expected drop-based regression alert, got %+v", dropAlert)
	}

	// Recovery on latest turn should clear alert.
	if got := DetectCacheRegression([]TurnCacheSample{
		{InputTokens: 1000, CacheReadTokens: 9000},
		{InputTokens: 7000, CacheReadTokens: 3000},
		{InputTokens: 1000, CacheReadTokens: 9000},
	}, "cto", 65); got != nil {
		t.Fatalf("expected nil after recovery, got %+v", got)
	}
}

func TestResolveCacheHitMinPct(t *testing.T) {
	t.Parallel()
	if got := ResolveCacheHitMinPct(func(string) string { return "" }); got != DefaultCacheHitMinPct {
		t.Fatalf("empty env = %v, want %v", got, DefaultCacheHitMinPct)
	}
	if got := ResolveCacheHitMinPct(func(string) string { return "75" }); got != 75 {
		t.Fatalf("env=75 = %v, want 75", got)
	}
	if got := ResolveCacheHitMinPct(func(string) string { return "invalid" }); got != DefaultCacheHitMinPct {
		t.Fatalf("invalid env = %v, want %v", got, DefaultCacheHitMinPct)
	}
}

func TestDashRenderAndJSON_CacheRegressionAlert(t *testing.T) {
	t.Parallel()
	alert := &CacheRegressionAlert{
		Agent:           "cto",
		BaselinePct:     91.2,
		RecentPct:       42.0,
		DropPct:         49.2,
		MinThresholdPct: 65.0,
		TurnsEvaluated:  5,
		Reason:          "cache hit dropped 49.2pp (91.2% -> 42.0%, below 65% min)",
	}
	snap := Snapshot{
		GeneratedAt:          time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC),
		CacheRegressionAlert: alert,
		Agents: []AgentSummary{
			{Name: "cto", Role: "cto", State: StateWorking, CacheRegression: alert},
		},
	}

	raw, err := FormatJSON(snap, JSONOptions{Session: "BS-test"})
	if err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}
	var parsed JSONSnapshot
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("Unmarshal JSONSnapshot: %v", err)
	}
	if parsed.CacheRegressionAlert == nil || parsed.CacheRegressionAlert.Agent != "cto" {
		t.Fatalf("missing CacheRegressionAlert in JSON: %+v", parsed.CacheRegressionAlert)
	}
	if len(parsed.Agents) != 1 || parsed.Agents[0].CacheRegression == nil {
		t.Fatalf("missing agent CacheRegression in JSON: %+v", parsed.Agents)
	}

	for _, width := range []int{120, 84, 50} {
		out := Render(snap, RenderOptions{Session: "BS-test", Width: width})
		if !strings.Contains(out, "Cache Alert:") {
			t.Fatalf("width=%d missing Cache Alert indicator:\n%s", width, out)
		}
	}
}
