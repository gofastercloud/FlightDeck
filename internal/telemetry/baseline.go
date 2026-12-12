package telemetry

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// BaselineSchemaVersion is the stable JSON schema version for BaselineSnapshot.
	BaselineSchemaVersion = 1

	// DefaultBaselineRelPath is the default opt-in repository path for `bsq eval` baselines.
	DefaultBaselineRelPath = ".bsq/eval-baseline.json"
)

// PRTelemetrySample captures normalised per-PR efficiency, quality, and latency metrics.
type PRTelemetrySample struct {
	PRNumber         int    `json:"pr_number,omitempty"`
	Repo             string `json:"repo,omitempty"`
	Epic             string `json:"epic,omitempty"`
	Release          string `json:"release,omitempty"`
	Merged           bool   `json:"merged"`
	InputTokens      int64  `json:"input_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	TotalTokens      int64  `json:"total_tokens,omitempty"`
	CycleTimeMs      int64  `json:"cycle_time_ms"`
	CriticRounds     int    `json:"critic_rounds"`
	CriticBounces    int    `json:"critic_bounces"`
	CriticFirstPass  bool   `json:"critic_first_pass"`
	Layer1DurationMs int64  `json:"layer1_duration_ms"`
	EstCostMicrosUSD int64  `json:"est_cost_micros_usd,omitempty"`
}

// EffectiveTokens returns TotalTokens if explicitly set, or the sum of input,
// cached, and output tokens.
func (s PRTelemetrySample) EffectiveTokens() int64 {
	if s.TotalTokens > 0 {
		return s.TotalTokens
	}
	return s.InputTokens + s.CachedTokens + s.OutputTokens
}

// EffectiveBounces returns CriticBounces if set, or infers bounces from
// CriticRounds when CriticFirstPass is false.
func (s PRTelemetrySample) EffectiveBounces() int {
	if s.CriticBounces > 0 {
		return s.CriticBounces
	}
	if !s.CriticFirstPass && s.CriticRounds > 1 {
		return s.CriticRounds - 1
	}
	return 0
}

// EfficiencySummary aggregates normalised per-PR metrics across a release, epic,
// or evaluation window.
type EfficiencySummary struct {
	SampleCount            int     `json:"sample_count"`
	MergedPRCount          int     `json:"merged_pr_count"`
	MedianTokensPerPR      float64 `json:"median_tokens_per_pr"`
	P90TokensPerPR         float64 `json:"p90_tokens_per_pr"`
	MedianCycleTimeMs      int64   `json:"median_cycle_time_ms"`
	P90CycleTimeMs         int64   `json:"p90_cycle_time_ms"`
	CacheHitPct            float64 `json:"cache_hit_pct"`
	CriticFirstPassPct     float64 `json:"critic_first_pass_pct"`
	AvgCriticBounces       float64 `json:"avg_critic_bounces"`
	TotalCriticBounces     int     `json:"total_critic_bounces"`
	MedianLayer1DurationMs int64   `json:"median_layer1_duration_ms"`
	P90Layer1DurationMs    int64   `json:"p90_layer1_duration_ms"`
	EstCostMicrosUSD       int64   `json:"est_cost_micros_usd,omitempty"`
}

// GroupedEfficiencySummary pairs a grouping key (release or epic) with its summary.
type GroupedEfficiencySummary struct {
	Key     string            `json:"key"`
	Summary EfficiencySummary `json:"summary"`
}

// EvalBaselineMetrics mirrors the deterministic `bsq eval` summary metrics so
// `internal/telemetry` remains the single schema authority without import cycles.
type EvalBaselineMetrics struct {
	PassedTasks         int     `json:"passed_tasks"`
	TotalTasks          int     `json:"total_tasks"`
	TokensPerPR         float64 `json:"tokens_per_pr"`
	BaselineTokensPerPR float64 `json:"baseline_tokens_per_pr"`
	CacheHitPct         float64 `json:"cache_hit_pct"`
	LSPCallSavingsPct   float64 `json:"lsp_call_savings_pct"`
	LSPTokenSavings     float64 `json:"lsp_token_savings"`
	CriticFirstPassPct  float64 `json:"critic_first_pass_pct"`
	WallClockMs         int64   `json:"wall_clock_ms"`
}

// BaselineSnapshot is a compact, deterministic JSON snapshot persisted for
// longitudinal comparisons across releases and branches.
type BaselineSnapshot struct {
	SchemaVersion int                  `json:"schema_version"`
	GeneratedAt   string               `json:"generated_at"`
	Release       string               `json:"release,omitempty"`
	Branch        string               `json:"branch,omitempty"`
	Commit        string               `json:"commit,omitempty"`
	Efficiency    EfficiencySummary    `json:"efficiency"`
	EvalSummary   *EvalBaselineMetrics `json:"eval_summary,omitempty"`
}

// MetricDelta describes the before/after change for a single metric.
type MetricDelta struct {
	Name           string  `json:"name"`
	Baseline       float64 `json:"baseline"`
	Current        float64 `json:"current"`
	Delta          float64 `json:"delta"`
	DeltaPct       float64 `json:"delta_pct"`
	Unit           string  `json:"unit,omitempty"`
	HigherIsBetter bool    `json:"higher_is_better,omitempty"`
}

// RegressionSeverity classifies the urgency of a detected regression.
type RegressionSeverity string

const (
	SeverityWarning RegressionSeverity = "warning"
	SeverityError   RegressionSeverity = "error"
)

// RegressionFinding records a statistically meaningful efficiency regression.
type RegressionFinding struct {
	Metric    string             `json:"metric"`
	Severity  RegressionSeverity `json:"severity"`
	Baseline  float64            `json:"baseline"`
	Current   float64            `json:"current"`
	Delta     float64            `json:"delta"`
	DeltaPct  float64            `json:"delta_pct"`
	Threshold string             `json:"threshold"`
	Message   string             `json:"message"`
}

// RegressionThresholds configures noise-resistant regression gates.
type RegressionThresholds struct {
	MinSamples               int     `json:"min_samples"`
	MaxTokenBurnIncreasePct  float64 `json:"max_token_burn_increase_pct"`
	MinTokenDeltaAbs         float64 `json:"min_token_delta_abs"`
	MaxCacheHitDropPP        float64 `json:"max_cache_hit_drop_pp"`
	MaxCycleTimeIncreasePct  float64 `json:"max_cycle_time_increase_pct"`
	MinCycleTimeDeltaMs      int64   `json:"min_cycle_time_delta_ms"`
	MaxCriticFirstPassDropPP float64 `json:"max_critic_first_pass_drop_pp"`
}

// DefaultRegressionThresholds returns sensible, noise-resistant defaults.
func DefaultRegressionThresholds() RegressionThresholds {
	return RegressionThresholds{
		MinSamples:               3,
		MaxTokenBurnIncreasePct:  15.0,
		MinTokenDeltaAbs:         500.0,
		MaxCacheHitDropPP:        5.0,
		MaxCycleTimeIncreasePct:  25.0,
		MinCycleTimeDeltaMs:      1000,
		MaxCriticFirstPassDropPP: 10.0,
	}
}

func (t RegressionThresholds) withDefaults() RegressionThresholds {
	def := DefaultRegressionThresholds()
	if t.MinSamples <= 0 {
		t.MinSamples = def.MinSamples
	}
	if t.MaxTokenBurnIncreasePct <= 0 {
		t.MaxTokenBurnIncreasePct = def.MaxTokenBurnIncreasePct
	}
	if t.MinTokenDeltaAbs <= 0 {
		t.MinTokenDeltaAbs = def.MinTokenDeltaAbs
	}
	if t.MaxCacheHitDropPP <= 0 {
		t.MaxCacheHitDropPP = def.MaxCacheHitDropPP
	}
	if t.MaxCycleTimeIncreasePct <= 0 {
		t.MaxCycleTimeIncreasePct = def.MaxCycleTimeIncreasePct
	}
	if t.MinCycleTimeDeltaMs <= 0 {
		t.MinCycleTimeDeltaMs = def.MinCycleTimeDeltaMs
	}
	if t.MaxCriticFirstPassDropPP <= 0 {
		t.MaxCriticFirstPassDropPP = def.MaxCriticFirstPassDropPP
	}
	return t
}

// BaselineDiff holds the structured comparison and regression findings between
// a baseline snapshot and a current snapshot.
type BaselineDiff struct {
	BaselineRelease     string              `json:"baseline_release,omitempty"`
	BaselineBranch      string              `json:"baseline_branch,omitempty"`
	BaselineGeneratedAt string              `json:"baseline_generated_at,omitempty"`
	CurrentRelease      string              `json:"current_release,omitempty"`
	CurrentBranch       string              `json:"current_branch,omitempty"`
	InsufficientSamples bool                `json:"insufficient_samples,omitempty"`
	Metrics             []MetricDelta       `json:"metrics"`
	Regressions         []RegressionFinding `json:"regressions,omitempty"`
	HasRegression       bool                `json:"has_regression"`
}

// AggregateEfficiency computes normalised median, p90, cache-hit, Critic, and
// Layer-1 duration metrics from a slice of PRTelemetrySample records.
func AggregateEfficiency(samples []PRTelemetrySample) EfficiencySummary {
	out := EfficiencySummary{
		SampleCount: len(samples),
	}
	if len(samples) == 0 {
		return out
	}

	var mergedTokens []float64
	var mergedCycleMs []int64
	var layer1Ms []int64
	var totalInput, totalCached int64
	var criticEvaluated, criticFirstPass, totalBounces int

	for _, s := range samples {
		out.EstCostMicrosUSD += s.EstCostMicrosUSD

		if s.InputTokens > 0 {
			totalInput += s.InputTokens
		}
		if s.CachedTokens > 0 {
			totalCached += s.CachedTokens
		}
		if s.Layer1DurationMs > 0 {
			layer1Ms = append(layer1Ms, s.Layer1DurationMs)
		}

		if s.Merged {
			out.MergedPRCount++
			mergedTokens = append(mergedTokens, float64(s.EffectiveTokens()))
			if s.CycleTimeMs > 0 {
				mergedCycleMs = append(mergedCycleMs, s.CycleTimeMs)
			}
		}

		if s.CriticRounds > 0 || s.CriticFirstPass || s.CriticBounces > 0 {
			criticEvaluated++
			if s.CriticFirstPass {
				criticFirstPass++
			}
			totalBounces += s.EffectiveBounces()
		}
	}

	if len(mergedTokens) > 0 {
		slices.Sort(mergedTokens)
		out.MedianTokensPerPR = round2(PercentileFloat64(mergedTokens, 50))
		out.P90TokensPerPR = round2(PercentileFloat64(mergedTokens, 90))
	}
	if len(mergedCycleMs) > 0 {
		slices.Sort(mergedCycleMs)
		out.MedianCycleTimeMs = PercentileInt64(mergedCycleMs, 50)
		out.P90CycleTimeMs = PercentileInt64(mergedCycleMs, 90)
	}
	if totalInput+totalCached > 0 {
		out.CacheHitPct = round2(float64(totalCached) * 100.0 / float64(totalInput+totalCached))
	}
	if criticEvaluated > 0 {
		out.CriticFirstPassPct = round2(float64(criticFirstPass) * 100.0 / float64(criticEvaluated))
		out.AvgCriticBounces = round2(float64(totalBounces) / float64(criticEvaluated))
	}
	out.TotalCriticBounces = totalBounces

	if len(layer1Ms) > 0 {
		slices.Sort(layer1Ms)
		out.MedianLayer1DurationMs = PercentileInt64(layer1Ms, 50)
		out.P90Layer1DurationMs = PercentileInt64(layer1Ms, 90)
	}

	return out
}

// AggregateEfficiencyByRelease groups samples by Release (defaulting empty to
// "unreleased") and returns summaries sorted deterministically by key.
func AggregateEfficiencyByRelease(samples []PRTelemetrySample) []GroupedEfficiencySummary {
	return aggregateEfficiencyBy(samples, func(s PRTelemetrySample) string {
		if k := strings.TrimSpace(s.Release); k != "" {
			return k
		}
		return "unreleased"
	})
}

// AggregateEfficiencyByEpic groups samples by Epic (defaulting empty to
// "unassigned") and returns summaries sorted deterministically by key.
func AggregateEfficiencyByEpic(samples []PRTelemetrySample) []GroupedEfficiencySummary {
	return aggregateEfficiencyBy(samples, func(s PRTelemetrySample) string {
		if k := strings.TrimSpace(s.Epic); k != "" {
			return k
		}
		return "unassigned"
	})
}

func aggregateEfficiencyBy(samples []PRTelemetrySample, keyFn func(PRTelemetrySample) string) []GroupedEfficiencySummary {
	if len(samples) == 0 {
		return nil
	}
	buckets := make(map[string][]PRTelemetrySample)
	for _, s := range samples {
		k := keyFn(s)
		buckets[k] = append(buckets[k], s)
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make([]GroupedEfficiencySummary, 0, len(keys))
	for _, k := range keys {
		out = append(out, GroupedEfficiencySummary{
			Key:     k,
			Summary: AggregateEfficiency(buckets[k]),
		})
	}
	return out
}

// PercentileFloat64 computes the p-th percentile (0..100) using linear
// interpolation on a pre-sorted slice. Returns 0 for an empty slice.
func PercentileFloat64(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 || p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	idx := (p / 100.0) * float64(n-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

// PercentileInt64 computes the p-th percentile (0..100) on a pre-sorted int64
// slice, rounding to the nearest integer.
func PercentileInt64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	asFloat := make([]float64, len(sorted))
	for i, v := range sorted {
		asFloat[i] = float64(v)
	}
	return int64(math.Round(PercentileFloat64(asFloat, p)))
}

// LoadBaselineSnapshot reads and validates a BaselineSnapshot JSON file.
func LoadBaselineSnapshot(path string) (BaselineSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("read baseline snapshot %q: %w", path, err)
	}
	var snap BaselineSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return BaselineSnapshot{}, fmt.Errorf("parse baseline snapshot %q: %w", path, err)
	}
	if snap.SchemaVersion == 0 {
		return BaselineSnapshot{}, fmt.Errorf("baseline snapshot %q missing schema_version", path)
	}
	return snap, nil
}

// SaveBaselineSnapshot writes a compact, deterministic indented JSON snapshot
// to path, creating parent directories if needed.
func SaveBaselineSnapshot(path string, snap BaselineSnapshot) error {
	if snap.SchemaVersion == 0 {
		snap.SchemaVersion = BaselineSchemaVersion
	}
	if strings.TrimSpace(snap.GeneratedAt) == "" {
		snap.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create baseline dir for %q: %w", path, err)
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal baseline snapshot: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write baseline snapshot %q: %w", path, err)
	}
	return nil
}

// CompareBaselines computes metric deltas (+/- %) and evaluates noise-resistant
// regression gates between baseline and current snapshots.
func CompareBaselines(baseline, current BaselineSnapshot, thresholds RegressionThresholds) BaselineDiff {
	th := thresholds.withDefaults()

	diff := BaselineDiff{
		BaselineRelease:     baseline.Release,
		BaselineBranch:      baseline.Branch,
		BaselineGeneratedAt: baseline.GeneratedAt,
		CurrentRelease:      current.Release,
		CurrentBranch:       current.Branch,
	}

	hasEff := baseline.Efficiency.SampleCount > 0 || current.Efficiency.SampleCount > 0
	if hasEff {
		diff.Metrics = append(diff.Metrics,
			buildMetricDelta("median_tokens_per_pr", baseline.Efficiency.MedianTokensPerPR, current.Efficiency.MedianTokensPerPR, "tok", false),
			buildMetricDelta("p90_tokens_per_pr", baseline.Efficiency.P90TokensPerPR, current.Efficiency.P90TokensPerPR, "tok", false),
			buildMetricDelta("median_cycle_time_ms", float64(baseline.Efficiency.MedianCycleTimeMs), float64(current.Efficiency.MedianCycleTimeMs), "ms", false),
			buildMetricDelta("p90_cycle_time_ms", float64(baseline.Efficiency.P90CycleTimeMs), float64(current.Efficiency.P90CycleTimeMs), "ms", false),
			buildMetricDelta("cache_hit_pct", baseline.Efficiency.CacheHitPct, current.Efficiency.CacheHitPct, "%", true),
			buildMetricDelta("critic_first_pass_pct", baseline.Efficiency.CriticFirstPassPct, current.Efficiency.CriticFirstPassPct, "%", true),
			buildMetricDelta("avg_critic_bounces", baseline.Efficiency.AvgCriticBounces, current.Efficiency.AvgCriticBounces, "bounces", false),
			buildMetricDelta("median_layer1_duration_ms", float64(baseline.Efficiency.MedianLayer1DurationMs), float64(current.Efficiency.MedianLayer1DurationMs), "ms", false),
			buildMetricDelta("p90_layer1_duration_ms", float64(baseline.Efficiency.P90Layer1DurationMs), float64(current.Efficiency.P90Layer1DurationMs), "ms", false),
		)
	}

	if baseline.EvalSummary != nil && current.EvalSummary != nil {
		if !hasEff {
			diff.Metrics = append(diff.Metrics,
				buildMetricDelta("tokens_per_pr", baseline.EvalSummary.TokensPerPR, current.EvalSummary.TokensPerPR, "tok", false),
				buildMetricDelta("cache_hit_pct", baseline.EvalSummary.CacheHitPct, current.EvalSummary.CacheHitPct, "%", true),
				buildMetricDelta("critic_first_pass_pct", baseline.EvalSummary.CriticFirstPassPct, current.EvalSummary.CriticFirstPassPct, "%", true),
			)
		}
		diff.Metrics = append(diff.Metrics,
			buildMetricDelta("lsp_call_savings_pct", baseline.EvalSummary.LSPCallSavingsPct, current.EvalSummary.LSPCallSavingsPct, "%", true),
			buildMetricDelta("lsp_token_savings", baseline.EvalSummary.LSPTokenSavings, current.EvalSummary.LSPTokenSavings, "tok", true),
			buildMetricDelta("wall_clock_ms", float64(baseline.EvalSummary.WallClockMs), float64(current.EvalSummary.WallClockMs), "ms", false),
		)
	}

	// Minimum sample guard for noisy PR-level telemetry.
	if hasEff && (baseline.Efficiency.SampleCount < th.MinSamples || current.Efficiency.SampleCount < th.MinSamples) {
		diff.InsufficientSamples = true
		return diff
	}

	if hasEff {
		diff.Regressions = append(diff.Regressions, evaluateEfficiencyRegressions(baseline.Efficiency, current.Efficiency, th)...)
	} else if baseline.EvalSummary != nil && current.EvalSummary != nil {
		diff.Regressions = append(diff.Regressions, evaluateEvalRegressions(*baseline.EvalSummary, *current.EvalSummary, th)...)
	}

	diff.HasRegression = len(diff.Regressions) > 0
	return diff
}

func evaluateEfficiencyRegressions(base, cur EfficiencySummary, th RegressionThresholds) []RegressionFinding {
	var findings []RegressionFinding

	if base.MedianTokensPerPR > 0 {
		d := buildMetricDelta("median_tokens_per_pr", base.MedianTokensPerPR, cur.MedianTokensPerPR, "tok", false)
		if d.Delta >= th.MinTokenDeltaAbs && d.DeltaPct >= th.MaxTokenBurnIncreasePct {
			findings = append(findings, RegressionFinding{
				Metric:    "median_tokens_per_pr",
				Severity:  SeverityError,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("+%.1f%% (min +%.0f tok)", th.MaxTokenBurnIncreasePct, th.MinTokenDeltaAbs),
				Message:   fmt.Sprintf("median tokens/PR regressed by %+.1f%% (%+.0f tok: %.0f -> %.0f)", d.DeltaPct, d.Delta, d.Baseline, d.Current),
			})
		}
	}

	if base.P90TokensPerPR > 0 {
		d := buildMetricDelta("p90_tokens_per_pr", base.P90TokensPerPR, cur.P90TokensPerPR, "tok", false)
		if d.Delta >= th.MinTokenDeltaAbs && d.DeltaPct >= th.MaxTokenBurnIncreasePct {
			findings = append(findings, RegressionFinding{
				Metric:    "p90_tokens_per_pr",
				Severity:  SeverityWarning,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("+%.1f%% (min +%.0f tok)", th.MaxTokenBurnIncreasePct, th.MinTokenDeltaAbs),
				Message:   fmt.Sprintf("p90 tokens/PR regressed by %+.1f%% (%+.0f tok: %.0f -> %.0f)", d.DeltaPct, d.Delta, d.Baseline, d.Current),
			})
		}
	}

	if base.CacheHitPct > 0 {
		dropPP := round2(base.CacheHitPct - cur.CacheHitPct)
		if dropPP >= th.MaxCacheHitDropPP {
			d := buildMetricDelta("cache_hit_pct", base.CacheHitPct, cur.CacheHitPct, "%", true)
			findings = append(findings, RegressionFinding{
				Metric:    "cache_hit_pct",
				Severity:  SeverityError,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("-%.1fpp", th.MaxCacheHitDropPP),
				Message:   fmt.Sprintf("prompt-cache hit rate dropped by %.1fpp (%.1f%% -> %.1f%%)", dropPP, base.CacheHitPct, cur.CacheHitPct),
			})
		}
	}

	if base.MedianCycleTimeMs > 0 {
		d := buildMetricDelta("median_cycle_time_ms", float64(base.MedianCycleTimeMs), float64(cur.MedianCycleTimeMs), "ms", false)
		if d.Delta >= float64(th.MinCycleTimeDeltaMs) && d.DeltaPct >= th.MaxCycleTimeIncreasePct {
			findings = append(findings, RegressionFinding{
				Metric:    "median_cycle_time_ms",
				Severity:  SeverityWarning,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("+%.1f%% (min +%dms)", th.MaxCycleTimeIncreasePct, th.MinCycleTimeDeltaMs),
				Message:   fmt.Sprintf("median PR cycle time regressed by %+.1f%% (%+.0fms: %.0fms -> %.0fms)", d.DeltaPct, d.Delta, d.Baseline, d.Current),
			})
		}
	}

	if base.CriticFirstPassPct > 0 {
		dropPP := round2(base.CriticFirstPassPct - cur.CriticFirstPassPct)
		if dropPP >= th.MaxCriticFirstPassDropPP {
			d := buildMetricDelta("critic_first_pass_pct", base.CriticFirstPassPct, cur.CriticFirstPassPct, "%", true)
			findings = append(findings, RegressionFinding{
				Metric:    "critic_first_pass_pct",
				Severity:  SeverityWarning,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("-%.1fpp", th.MaxCriticFirstPassDropPP),
				Message:   fmt.Sprintf("Critic first-pass rate dropped by %.1fpp (%.1f%% -> %.1f%%)", dropPP, base.CriticFirstPassPct, cur.CriticFirstPassPct),
			})
		}
	}

	return findings
}

func evaluateEvalRegressions(base, cur EvalBaselineMetrics, th RegressionThresholds) []RegressionFinding {
	var findings []RegressionFinding

	if base.TokensPerPR > 0 {
		d := buildMetricDelta("tokens_per_pr", base.TokensPerPR, cur.TokensPerPR, "tok", false)
		if d.Delta >= th.MinTokenDeltaAbs && d.DeltaPct >= th.MaxTokenBurnIncreasePct {
			findings = append(findings, RegressionFinding{
				Metric:    "tokens_per_pr",
				Severity:  SeverityError,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("+%.1f%% (min +%.0f tok)", th.MaxTokenBurnIncreasePct, th.MinTokenDeltaAbs),
				Message:   fmt.Sprintf("tokens/PR regressed by %+.1f%% (%+.0f tok: %.0f -> %.0f)", d.DeltaPct, d.Delta, d.Baseline, d.Current),
			})
		}
	}

	if base.CacheHitPct > 0 {
		dropPP := round2(base.CacheHitPct - cur.CacheHitPct)
		if dropPP >= th.MaxCacheHitDropPP {
			d := buildMetricDelta("cache_hit_pct", base.CacheHitPct, cur.CacheHitPct, "%", true)
			findings = append(findings, RegressionFinding{
				Metric:    "cache_hit_pct",
				Severity:  SeverityError,
				Baseline:  d.Baseline,
				Current:   d.Current,
				Delta:     d.Delta,
				DeltaPct:  d.DeltaPct,
				Threshold: fmt.Sprintf("-%.1fpp", th.MaxCacheHitDropPP),
				Message:   fmt.Sprintf("prompt-cache hit rate dropped by %.1fpp (%.1f%% -> %.1f%%)", dropPP, base.CacheHitPct, cur.CacheHitPct),
			})
		}
	}

	return findings
}

func buildMetricDelta(name string, baseline, current float64, unit string, higherIsBetter bool) MetricDelta {
	delta := round2(current - baseline)
	var deltaPct float64
	if baseline != 0 {
		deltaPct = round2(((current - baseline) / math.Abs(baseline)) * 100.0)
	}
	return MetricDelta{
		Name:           name,
		Baseline:       round2(baseline),
		Current:        round2(current),
		Delta:          delta,
		DeltaPct:       deltaPct,
		Unit:           unit,
		HigherIsBetter: higherIsBetter,
	}
}

// FormatBaselineDiffText renders a human-readable +/- % delta table and any
// regression findings for terminal output.
func FormatBaselineDiffText(diff BaselineDiff) string {
	var b strings.Builder

	label := diff.BaselineRelease
	if diff.BaselineBranch != "" {
		if label != "" {
			label += " / " + diff.BaselineBranch
		} else {
			label = diff.BaselineBranch
		}
	}
	if label != "" {
		fmt.Fprintf(&b, "\nBaseline Diff (%s)\n", label)
	} else {
		b.WriteString("\nBaseline Diff\n")
	}

	fmt.Fprintf(&b, "%-26s %12s %12s %12s %10s\n", "METRIC", "BASELINE", "CURRENT", "DELTA", "DELTA %")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 76))
	for _, m := range diff.Metrics {
		fmt.Fprintf(&b, "%-26s %12.1f %12.1f %+12.1f %+9.1f%%\n", m.Name, m.Baseline, m.Current, m.Delta, m.DeltaPct)
	}

	if diff.InsufficientSamples {
		b.WriteString("\nRegressions: skipped (insufficient PR samples for noise-resistant gate)\n")
		return b.String()
	}

	if len(diff.Regressions) == 0 {
		b.WriteString("\nRegressions: none detected\n")
		return b.String()
	}

	b.WriteString("\nRegressions Detected:\n")
	for _, r := range diff.Regressions {
		fmt.Fprintf(&b, "  [%s] %s (threshold: %s)\n", strings.ToUpper(string(r.Severity)), r.Message, r.Threshold)
	}
	return b.String()
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
