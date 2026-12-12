package telemetry

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPercentileFloat64AndInt64(t *testing.T) {
	if got := PercentileFloat64(nil, 50); got != 0 {
		t.Fatalf("empty PercentileFloat64 = %v, want 0", got)
	}
	if got := PercentileInt64(nil, 90); got != 0 {
		t.Fatalf("empty PercentileInt64 = %v, want 0", got)
	}
	if got := PercentileFloat64([]float64{42}, 90); got != 42 {
		t.Fatalf("single PercentileFloat64 = %v, want 42", got)
	}

	vals := []float64{10, 20, 30, 40, 50}
	if got := PercentileFloat64(vals, 50); got != 30 {
		t.Fatalf("p50 = %v, want 30", got)
	}
	if got := PercentileFloat64(vals, 90); got != 46 {
		t.Fatalf("p90 = %v, want 46", got)
	}
	if got := PercentileFloat64([]float64{10, 20, 30, 40}, 50); got != 25 {
		t.Fatalf("even p50 = %v, want 25", got)
	}

	intVals := []int64{100, 200, 300, 400}
	if got := PercentileInt64(intVals, 50); got != 250 {
		t.Fatalf("int p50 = %d, want 250", got)
	}
	if got := PercentileInt64(intVals, 90); got != 370 {
		t.Fatalf("int p90 = %d, want 370", got)
	}
}

func TestAggregateEfficiency_AndGrouping(t *testing.T) {
	samples := []PRTelemetrySample{
		{
			PRNumber:         1,
			Release:          "v1.4.0",
			Epic:             "telemetry",
			Merged:           true,
			InputTokens:      1000,
			CachedTokens:     8000,
			OutputTokens:     500, // total 9500
			CycleTimeMs:      10000,
			CriticRounds:     1,
			CriticFirstPass:  true,
			Layer1DurationMs: 400,
			EstCostMicrosUSD: 1200,
		},
		{
			PRNumber:         2,
			Release:          "v1.4.0",
			Epic:             "telemetry",
			Merged:           true,
			InputTokens:      2000,
			CachedTokens:     8000,
			OutputTokens:     1000, // total 11000
			CycleTimeMs:      20000,
			CriticRounds:     2,
			CriticBounces:    1,
			CriticFirstPass:  false,
			Layer1DurationMs: 600,
			EstCostMicrosUSD: 1800,
		},
		{
			PRNumber:         3,
			Release:          "v1.4.0",
			Epic:             "gate",
			Merged:           true,
			InputTokens:      1500,
			CachedTokens:     8500,
			OutputTokens:     1000, // total 11000
			CycleTimeMs:      30000,
			CriticRounds:     1,
			CriticFirstPass:  true,
			Layer1DurationMs: 800,
			EstCostMicrosUSD: 1500,
		},
		{
			// Unmerged PR should still contribute to cache/critic/layer1, not merged PR tokens/cycle.
			PRNumber:         4,
			Release:          "v1.5.0",
			Epic:             "gate",
			Merged:           false,
			InputTokens:      500,
			CachedTokens:     500,
			OutputTokens:     200,
			CycleTimeMs:      99999,
			CriticRounds:     3,
			CriticFirstPass:  false, // inferred 2 bounces
			Layer1DurationMs: 1000,
		},
	}

	got := AggregateEfficiency(samples)
	if got.SampleCount != 4 || got.MergedPRCount != 3 {
		t.Fatalf("counts = (%d, %d), want (4, 3)", got.SampleCount, got.MergedPRCount)
	}
	if got.MedianTokensPerPR != 11000 {
		t.Fatalf("MedianTokensPerPR = %.2f, want 11000", got.MedianTokensPerPR)
	}
	if got.P90TokensPerPR != 11000 {
		t.Fatalf("P90TokensPerPR = %.2f, want 11000", got.P90TokensPerPR)
	}
	if got.MedianCycleTimeMs != 20000 || got.P90CycleTimeMs != 28000 {
		t.Fatalf("CycleTimeMs = (%d, %d), want (20000, 28000)", got.MedianCycleTimeMs, got.P90CycleTimeMs)
	}
	// Cached = 25000, Input = 5000 => 25000/30000 = 83.33%
	if got.CacheHitPct != 83.33 {
		t.Fatalf("CacheHitPct = %.2f, want 83.33", got.CacheHitPct)
	}
	// 2 first-pass out of 4 evaluated => 50%, total bounces = 1 + 2 = 3 => avg 0.75
	if got.CriticFirstPassPct != 50.0 {
		t.Fatalf("CriticFirstPassPct = %.2f, want 50.0", got.CriticFirstPassPct)
	}
	if got.TotalCriticBounces != 3 || got.AvgCriticBounces != 0.75 {
		t.Fatalf("Bounces = (%d, %.2f), want (3, 0.75)", got.TotalCriticBounces, got.AvgCriticBounces)
	}
	// Layer1 sorted: [400, 600, 800, 1000] -> median 700, p90 = 940
	if got.MedianLayer1DurationMs != 700 || got.P90Layer1DurationMs != 940 {
		t.Fatalf("Layer1DurationMs = (%d, %d), want (700, 940)", got.MedianLayer1DurationMs, got.P90Layer1DurationMs)
	}
	if got.EstCostMicrosUSD != 4500 {
		t.Fatalf("EstCostMicrosUSD = %d, want 4500", got.EstCostMicrosUSD)
	}

	byRel := AggregateEfficiencyByRelease(samples)
	if len(byRel) != 2 || byRel[0].Key != "v1.4.0" || byRel[1].Key != "v1.5.0" {
		t.Fatalf("unexpected release grouping: %+v", byRel)
	}
	if byRel[0].Summary.MergedPRCount != 3 || byRel[1].Summary.MergedPRCount != 0 {
		t.Fatalf("unexpected release merged counts: %+v", byRel)
	}

	byEpic := AggregateEfficiencyByEpic(samples)
	if len(byEpic) != 2 || byEpic[0].Key != "gate" || byEpic[1].Key != "telemetry" {
		t.Fatalf("unexpected epic grouping: %+v", byEpic)
	}
}

func TestSaveAndLoadBaselineSnapshot_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".bsq", "eval-baseline.json")
	in := BaselineSnapshot{
		SchemaVersion: BaselineSchemaVersion,
		GeneratedAt:   "2026-12-12T12:00:00Z",
		Release:       "v1.4.0",
		Branch:        "main",
		Efficiency: EfficiencySummary{
			SampleCount:        5,
			MergedPRCount:      5,
			MedianTokensPerPR:  12000,
			P90TokensPerPR:     18000,
			CacheHitPct:        85.5,
			CriticFirstPassPct: 80.0,
		},
		EvalSummary: &EvalBaselineMetrics{
			PassedTasks:        5,
			TotalTasks:         5,
			TokensPerPR:        9500,
			CacheHitPct:        86.0,
			CriticFirstPassPct: 100.0,
		},
	}

	if err := SaveBaselineSnapshot(path, in); err != nil {
		t.Fatalf("SaveBaselineSnapshot failed: %v", err)
	}
	out, err := LoadBaselineSnapshot(path)
	if err != nil {
		t.Fatalf("LoadBaselineSnapshot failed: %v", err)
	}
	if out.Release != in.Release || out.Branch != in.Branch || out.Efficiency.MedianTokensPerPR != in.Efficiency.MedianTokensPerPR {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", out, in)
	}
	if out.EvalSummary == nil || out.EvalSummary.TokensPerPR != 9500 {
		t.Fatalf("round-trip EvalSummary mismatch: %+v", out.EvalSummary)
	}
}

func TestCompareBaselines_NoiseResistantAndRegressions(t *testing.T) {
	th := DefaultRegressionThresholds()

	// 1. Insufficient samples should not flag noisy regressions.
	smallBase := BaselineSnapshot{
		Release:    "v1.3.0",
		Efficiency: EfficiencySummary{SampleCount: 2, MergedPRCount: 2, MedianTokensPerPR: 10000, CacheHitPct: 90},
	}
	smallCur := BaselineSnapshot{
		Release:    "v1.4.0",
		Efficiency: EfficiencySummary{SampleCount: 2, MergedPRCount: 2, MedianTokensPerPR: 25000, CacheHitPct: 40},
	}
	diffSmall := CompareBaselines(smallBase, smallCur, th)
	if !diffSmall.InsufficientSamples || diffSmall.HasRegression {
		t.Fatalf("expected InsufficientSamples=true and HasRegression=false, got %+v", diffSmall)
	}

	// 2. Small absolute delta below MinTokenDeltaAbs (500) should not trigger even if >15%.
	tinyBase := BaselineSnapshot{
		Efficiency: EfficiencySummary{SampleCount: 5, MergedPRCount: 5, MedianTokensPerPR: 1000, CacheHitPct: 85},
	}
	tinyCur := BaselineSnapshot{
		Efficiency: EfficiencySummary{SampleCount: 5, MergedPRCount: 5, MedianTokensPerPR: 1250, CacheHitPct: 83},
	}
	diffTiny := CompareBaselines(tinyBase, tinyCur, th)
	if diffTiny.HasRegression {
		t.Fatalf("expected no regression for small absolute noise, got %+v", diffTiny.Regressions)
	}

	// 3. Meaningful regression in token burn, cache hit, cycle time, and critic first-pass.
	base := BaselineSnapshot{
		Release: "v1.3.0",
		Branch:  "main",
		Efficiency: EfficiencySummary{
			SampleCount:        5,
			MergedPRCount:      5,
			MedianTokensPerPR:  10000,
			P90TokensPerPR:     15000,
			MedianCycleTimeMs:  10000,
			CacheHitPct:        88.0,
			CriticFirstPassPct: 90.0,
		},
	}
	cur := BaselineSnapshot{
		Release: "v1.4.0",
		Branch:  "feat/test",
		Efficiency: EfficiencySummary{
			SampleCount:        5,
			MergedPRCount:      5,
			MedianTokensPerPR:  13000, // +30% (+3000 tok) -> error
			P90TokensPerPR:     20000, // +33.3% (+5000 tok) -> warning
			MedianCycleTimeMs:  15000, // +50% (+5000ms) -> warning
			CacheHitPct:        78.0,  // -10pp -> error
			CriticFirstPassPct: 75.0,  // -15pp -> warning
		},
	}
	diff := CompareBaselines(base, cur, th)
	if !diff.HasRegression || len(diff.Regressions) != 5 {
		t.Fatalf("expected 5 regression findings, got %+v", diff.Regressions)
	}

	rendered := FormatBaselineDiffText(diff)
	for _, want := range []string{
		"Baseline Diff (v1.3.0 / main)",
		"median_tokens_per_pr",
		"+30.0%",
		"cache_hit_pct",
		"Regressions Detected:",
		"[ERROR]",
		"[WARNING]",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("FormatBaselineDiffText missing %q:\n%s", want, rendered)
		}
	}
}
