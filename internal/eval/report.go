// Package eval implements a deterministic, offline 5-task golden benchmark
// harness (`bsq eval`) for measuring BorderSquirrel token efficiency, cache
// stability, LSP savings, Critic first-pass rate, and governance latency.
package eval

import (
	"fmt"
	"math"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

// SchemaVersion is the stable JSON schema version for Report.
const SchemaVersion = 1

// Canonical task identifiers for the 5-task golden benchmark suite.
const (
	TaskRepomapPrefix    = "repomap-prefix"
	TaskLSPNavigation    = "lsp-navigation"
	TaskTranscriptRollup = "transcript-rollup"
	TaskCriticGate       = "critic-gate"
	TaskAcornGovernance  = "acorn-governance"
)

// Report is the top-level structured output of a `bsq eval` run.
type Report struct {
	SchemaVersion int                          `json:"schema_version"`
	GeneratedAt   string                       `json:"generated_at"`
	Version       string                       `json:"version"`
	Tasks         []TaskResult                 `json:"tasks"`
	Summary       Summary                      `json:"summary"`
	Efficiency    *telemetry.EfficiencySummary `json:"efficiency,omitempty"`
	Delta         *Delta                       `json:"delta,omitempty"`
	BaselineDiff  *telemetry.BaselineDiff      `json:"baseline_diff,omitempty"`
}

// TaskResult records the outcome, latency, and quantitative metrics of one task.
type TaskResult struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Passed      bool               `json:"passed"`
	WallClockMs int64              `json:"wall_clock_ms"`
	Metrics     map[string]float64 `json:"metrics"`
	Notes       string             `json:"notes,omitempty"`
}

// Summary aggregates the headline quantitative metrics across executed tasks.
type Summary struct {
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

// Delta records before/after differences (current minus baseline) when
// `--baseline` is supplied.
type Delta struct {
	BaselineGeneratedAt string  `json:"baseline_generated_at,omitempty"`
	BaselineVersion     string  `json:"baseline_version,omitempty"`
	TokensPerPR         float64 `json:"tokens_per_pr"`
	BaselineTokensPerPR float64 `json:"baseline_tokens_per_pr"`
	CacheHitPct         float64 `json:"cache_hit_pct"`
	LSPCallSavingsPct   float64 `json:"lsp_call_savings_pct"`
	LSPTokenSavings     float64 `json:"lsp_token_savings"`
	CriticFirstPassPct  float64 `json:"critic_first_pass_pct"`
	WallClockMs         int64   `json:"wall_clock_ms"`
}

// AllPassed reports whether at least one task ran and every task passed.
func (r Report) AllPassed() bool {
	return r.Summary.TotalTasks > 0 && r.Summary.PassedTasks == r.Summary.TotalTasks
}

// ToBaselineSnapshot converts this eval Report into a compact, deterministic
// telemetry.BaselineSnapshot for longitudinal persistence and comparison.
func (r Report) ToBaselineSnapshot(branch string) telemetry.BaselineSnapshot {
	var eff telemetry.EfficiencySummary
	if r.Efficiency != nil {
		eff = *r.Efficiency
	}
	return telemetry.BaselineSnapshot{
		SchemaVersion: telemetry.BaselineSchemaVersion,
		GeneratedAt:   r.GeneratedAt,
		Release:       r.Version,
		Branch:        branch,
		Efficiency:    eff,
		EvalSummary: &telemetry.EvalBaselineMetrics{
			PassedTasks:         r.Summary.PassedTasks,
			TotalTasks:          r.Summary.TotalTasks,
			TokensPerPR:         r.Summary.TokensPerPR,
			BaselineTokensPerPR: r.Summary.BaselineTokensPerPR,
			CacheHitPct:         r.Summary.CacheHitPct,
			LSPCallSavingsPct:   r.Summary.LSPCallSavingsPct,
			LSPTokenSavings:     r.Summary.LSPTokenSavings,
			CriticFirstPassPct:  r.Summary.CriticFirstPassPct,
			WallClockMs:         r.Summary.WallClockMs,
		},
	}
}

// ComputeDelta calculates (current - baseline) across all headline summary metrics.
func ComputeDelta(baseline, current Report) *Delta {
	return &Delta{
		BaselineGeneratedAt: baseline.GeneratedAt,
		BaselineVersion:     baseline.Version,
		TokensPerPR:         round2(current.Summary.TokensPerPR - baseline.Summary.TokensPerPR),
		BaselineTokensPerPR: round2(current.Summary.BaselineTokensPerPR - baseline.Summary.BaselineTokensPerPR),
		CacheHitPct:         round2(current.Summary.CacheHitPct - baseline.Summary.CacheHitPct),
		LSPCallSavingsPct:   round2(current.Summary.LSPCallSavingsPct - baseline.Summary.LSPCallSavingsPct),
		LSPTokenSavings:     round2(current.Summary.LSPTokenSavings - baseline.Summary.LSPTokenSavings),
		CriticFirstPassPct:  round2(current.Summary.CriticFirstPassPct - baseline.Summary.CriticFirstPassPct),
		WallClockMs:         current.Summary.WallClockMs - baseline.Summary.WallClockMs,
	}
}

// FormatText renders a human-readable summary table for terminal output.
func FormatText(r Report) string {
	var b strings.Builder

	fmt.Fprintf(&b, "bsq eval (schema v%d, version %s)\n", r.SchemaVersion, r.Version)
	fmt.Fprintf(&b, "%-20s %-6s %10s  %s\n", "TASK", "STATUS", "WALL(ms)", "NOTES")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 76))
	for _, t := range r.Tasks {
		status := "PASS"
		if !t.Passed {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "%-20s %-6s %10d  %s\n", t.ID, status, t.WallClockMs, t.Notes)
	}

	b.WriteString("\nSummary\n")
	fmt.Fprintf(&b, "  Tasks Passed       : %d / %d\n", r.Summary.PassedTasks, r.Summary.TotalTasks)
	fmt.Fprintf(&b, "  Tokens / PR        : %.1f (baseline %.1f)\n", r.Summary.TokensPerPR, r.Summary.BaselineTokensPerPR)
	fmt.Fprintf(&b, "  Cache Hit %%        : %.1f%%\n", r.Summary.CacheHitPct)
	fmt.Fprintf(&b, "  LSP Call Savings   : %.1f%%\n", r.Summary.LSPCallSavingsPct)
	fmt.Fprintf(&b, "  LSP Token Savings  : %.0f tok\n", r.Summary.LSPTokenSavings)
	fmt.Fprintf(&b, "  Critic First-Pass  : %.1f%%\n", r.Summary.CriticFirstPassPct)
	fmt.Fprintf(&b, "  Wall Clock         : %d ms\n", r.Summary.WallClockMs)

	if r.Efficiency != nil && r.Efficiency.SampleCount > 0 {
		b.WriteString("\nPR Efficiency\n")
		fmt.Fprintf(&b, "  Samples / Merged   : %d / %d\n", r.Efficiency.SampleCount, r.Efficiency.MergedPRCount)
		fmt.Fprintf(&b, "  Median / P90 Tok   : %.1f / %.1f\n", r.Efficiency.MedianTokensPerPR, r.Efficiency.P90TokensPerPR)
		fmt.Fprintf(&b, "  Cycle Time Med/P90 : %d ms / %d ms\n", r.Efficiency.MedianCycleTimeMs, r.Efficiency.P90CycleTimeMs)
		fmt.Fprintf(&b, "  Cache Hit %%        : %.1f%%\n", r.Efficiency.CacheHitPct)
		fmt.Fprintf(&b, "  Critic 1st-Pass    : %.1f%% (avg %.2f bounces)\n", r.Efficiency.CriticFirstPassPct, r.Efficiency.AvgCriticBounces)
		fmt.Fprintf(&b, "  Layer-1 Med / P90  : %d ms / %d ms\n", r.Efficiency.MedianLayer1DurationMs, r.Efficiency.P90Layer1DurationMs)
	}

	if r.Delta != nil {
		b.WriteString("\nDelta vs Baseline")
		if r.Delta.BaselineVersion != "" {
			fmt.Fprintf(&b, " (%s)", r.Delta.BaselineVersion)
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "  Tokens / PR        : %+.1f\n", r.Delta.TokensPerPR)
		fmt.Fprintf(&b, "  Cache Hit %%        : %+.1f%%\n", r.Delta.CacheHitPct)
		fmt.Fprintf(&b, "  LSP Call Savings   : %+.1f%%\n", r.Delta.LSPCallSavingsPct)
		fmt.Fprintf(&b, "  LSP Token Savings  : %+.0f tok\n", r.Delta.LSPTokenSavings)
		fmt.Fprintf(&b, "  Critic First-Pass  : %+.1f%%\n", r.Delta.CriticFirstPassPct)
		fmt.Fprintf(&b, "  Wall Clock         : %+d ms\n", r.Delta.WallClockMs)
	}

	if r.BaselineDiff != nil {
		b.WriteString(telemetry.FormatBaselineDiffText(*r.BaselineDiff))
	}

	return b.String()
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
