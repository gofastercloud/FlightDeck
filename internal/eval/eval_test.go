package eval

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

func TestRun_AllTasksDeterministic(t *testing.T) {
	fixedNow := func() time.Time {
		return time.Date(2026, 12, 11, 20, 30, 0, 0, time.UTC)
	}

	r1, err := Run(Options{Version: "test-v1", Now: fixedNow})
	if err != nil {
		t.Fatalf("Run 1 failed: %v", err)
	}
	r2, err := Run(Options{Version: "test-v1", Now: fixedNow})
	if err != nil {
		t.Fatalf("Run 2 failed: %v", err)
	}

	if r1.SchemaVersion != SchemaVersion {
		t.Fatalf("schema_version=%d, want %d", r1.SchemaVersion, SchemaVersion)
	}
	if r1.GeneratedAt != "2026-12-11T20:30:00Z" {
		t.Fatalf("generated_at=%q", r1.GeneratedAt)
	}
	if !r1.AllPassed() || r1.Summary.PassedTasks != 5 || r1.Summary.TotalTasks != 5 {
		t.Fatalf("expected 5/5 passing tasks, got %+v", r1.Summary)
	}
	if r1.Summary.TokensPerPR <= 0 || r1.Summary.TokensPerPR >= r1.Summary.BaselineTokensPerPR {
		t.Fatalf("unexpected tok/PR: opt=%.1f base=%.1f", r1.Summary.TokensPerPR, r1.Summary.BaselineTokensPerPR)
	}
	if r1.Summary.CacheHitPct <= 0 || r1.Summary.LSPCallSavingsPct <= 0 || r1.Summary.LSPTokenSavings <= 0 || r1.Summary.CriticFirstPassPct <= 0 {
		t.Fatalf("expected positive summary metrics, got %+v", r1.Summary)
	}

	// Deterministic quantitative metrics across runs.
	if r1.Summary.TokensPerPR != r2.Summary.TokensPerPR ||
		r1.Summary.CacheHitPct != r2.Summary.CacheHitPct ||
		r1.Summary.LSPCallSavingsPct != r2.Summary.LSPCallSavingsPct ||
		r1.Summary.LSPTokenSavings != r2.Summary.LSPTokenSavings ||
		r1.Summary.CriticFirstPassPct != r2.Summary.CriticFirstPassPct {
		t.Fatalf("metrics differed between runs: %+v vs %+v", r1.Summary, r2.Summary)
	}
}

func TestRun_TaskFilterAndUnknown(t *testing.T) {
	r, err := Run(Options{Task: TaskRepomapPrefix})
	if err != nil {
		t.Fatalf("Run single task failed: %v", err)
	}
	if len(r.Tasks) != 1 || r.Tasks[0].ID != TaskRepomapPrefix || !r.Tasks[0].Passed {
		t.Fatalf("unexpected single task result: %+v", r.Tasks)
	}

	if _, err := Run(Options{Task: "no-such-task"}); err == nil {
		t.Fatal("expected error for unknown task")
	}
}

func TestSaveLoadAndDelta(t *testing.T) {
	base, err := Run(Options{Version: "v0.9"})
	if err != nil {
		t.Fatalf("Run baseline failed: %v", err)
	}
	// Simulate an older, less-efficient baseline for exact delta verification.
	base.Summary.TokensPerPR += 1000
	base.Summary.CacheHitPct -= 10
	base.Summary.LSPTokenSavings -= 50

	path := filepath.Join(t.TempDir(), "nested", "baseline.json")
	if err := SaveReport(path, base); err != nil {
		t.Fatalf("SaveReport failed: %v", err)
	}
	loaded, err := LoadReport(path)
	if err != nil {
		t.Fatalf("LoadReport failed: %v", err)
	}

	cur, err := Run(Options{Version: "v1.0", Baseline: &loaded})
	if err != nil {
		t.Fatalf("Run with baseline failed: %v", err)
	}
	if cur.Delta == nil {
		t.Fatal("expected non-nil Delta")
	}
	if cur.Delta.TokensPerPR != -1000 {
		t.Fatalf("delta TokensPerPR=%.2f, want -1000", cur.Delta.TokensPerPR)
	}
	if cur.Delta.CacheHitPct != 10 {
		t.Fatalf("delta CacheHitPct=%.2f, want 10", cur.Delta.CacheHitPct)
	}
	if cur.Delta.LSPTokenSavings != 50 {
		t.Fatalf("delta LSPTokenSavings=%.2f, want 50", cur.Delta.LSPTokenSavings)
	}

	rendered := FormatText(cur)
	for _, want := range []string{
		TaskRepomapPrefix,
		TaskLSPNavigation,
		TaskTranscriptRollup,
		TaskCriticGate,
		TaskAcornGovernance,
		"Delta vs Baseline (v0.9)",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("FormatText missing %q:\n%s", want, rendered)
		}
	}
}

func TestSaveAndLoadBaselineSnapshot_EvalDiff(t *testing.T) {
	baseRep, err := Run(Options{Version: "v1.3.0"})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	baseRep.Efficiency = &telemetry.EfficiencySummary{
		SampleCount:        4,
		MergedPRCount:      4,
		MedianTokensPerPR:  10000,
		P90TokensPerPR:     12000,
		CacheHitPct:        88.0,
		CriticFirstPassPct: 100.0,
	}

	path := filepath.Join(t.TempDir(), ".bsq", "eval-baseline.json")
	if err := SaveBaseline(path, baseRep, "main"); err != nil {
		t.Fatalf("SaveBaseline failed: %v", err)
	}

	snap, err := LoadBaseline(path)
	if err != nil {
		t.Fatalf("LoadBaseline failed: %v", err)
	}
	if snap.Release != "v1.3.0" || snap.Branch != "main" {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}

	curEff := telemetry.EfficiencySummary{
		SampleCount:        4,
		MergedPRCount:      4,
		MedianTokensPerPR:  13000, // +30% regression
		P90TokensPerPR:     15000,
		CacheHitPct:        80.0, // -8pp regression
		CriticFirstPassPct: 100.0,
	}
	curRep, err := Run(Options{
		Version:          "v1.4.0",
		Branch:           "feat/331",
		BaselineSnapshot: &snap,
		Efficiency:       &curEff,
	})
	if err != nil {
		t.Fatalf("Run with BaselineSnapshot failed: %v", err)
	}
	if curRep.BaselineDiff == nil || !curRep.BaselineDiff.HasRegression {
		t.Fatalf("expected BaselineDiff.HasRegression=true, got %+v", curRep.BaselineDiff)
	}
	rendered := FormatText(curRep)
	for _, want := range []string{"PR Efficiency", "Baseline Diff (v1.3.0 / main)", "Regressions Detected:"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("FormatText missing %q:\n%s", want, rendered)
		}
	}
}
