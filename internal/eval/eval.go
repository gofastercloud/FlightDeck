package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

// Options configures a `bsq eval` benchmark run.
type Options struct {
	Task             string
	Baseline         *Report
	BaselineSnapshot *telemetry.BaselineSnapshot
	Efficiency       *telemetry.EfficiencySummary
	Thresholds       telemetry.RegressionThresholds
	Version          string
	Branch           string
	Now              func() time.Time
}

// Run executes the deterministic benchmark suite (all 5 tasks, or a single
// filtered task when Options.Task is set) inside an isolated temporary directory.
func Run(opts Options) (Report, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "dev"
	}

	selected, err := selectTasks(strings.TrimSpace(opts.Task))
	if err != nil {
		return Report{}, err
	}

	workDir, err := os.MkdirTemp("", "bsq-eval-*")
	if err != nil {
		return Report{}, fmt.Errorf("create temp workspace: %w", err)
	}
	defer os.RemoveAll(workDir)

	suiteStart := time.Now()
	results := make([]TaskResult, 0, len(selected))
	for _, spec := range selected {
		results = append(results, spec.Run(workDir))
	}
	totalWallMs := time.Since(suiteStart).Milliseconds()
	if totalWallMs < 0 {
		totalWallMs = 0
	}

	report := Report{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   nowFn().UTC().Format(time.RFC3339),
		Version:       ver,
		Tasks:         results,
		Summary:       buildSummary(results, totalWallMs),
		Efficiency:    opts.Efficiency,
	}
	if opts.Baseline != nil {
		report.Delta = ComputeDelta(*opts.Baseline, report)
		diff := telemetry.CompareBaselines(opts.Baseline.ToBaselineSnapshot(""), report.ToBaselineSnapshot(opts.Branch), opts.Thresholds)
		report.BaselineDiff = &diff
	} else if opts.BaselineSnapshot != nil {
		diff := telemetry.CompareBaselines(*opts.BaselineSnapshot, report.ToBaselineSnapshot(opts.Branch), opts.Thresholds)
		report.BaselineDiff = &diff
		if opts.BaselineSnapshot.EvalSummary != nil {
			baseRep := Report{
				GeneratedAt: opts.BaselineSnapshot.GeneratedAt,
				Version:     opts.BaselineSnapshot.Release,
				Summary: Summary{
					PassedTasks:         opts.BaselineSnapshot.EvalSummary.PassedTasks,
					TotalTasks:          opts.BaselineSnapshot.EvalSummary.TotalTasks,
					TokensPerPR:         opts.BaselineSnapshot.EvalSummary.TokensPerPR,
					BaselineTokensPerPR: opts.BaselineSnapshot.EvalSummary.BaselineTokensPerPR,
					CacheHitPct:         opts.BaselineSnapshot.EvalSummary.CacheHitPct,
					LSPCallSavingsPct:   opts.BaselineSnapshot.EvalSummary.LSPCallSavingsPct,
					LSPTokenSavings:     opts.BaselineSnapshot.EvalSummary.LSPTokenSavings,
					CriticFirstPassPct:  opts.BaselineSnapshot.EvalSummary.CriticFirstPassPct,
					WallClockMs:         opts.BaselineSnapshot.EvalSummary.WallClockMs,
				},
			}
			report.Delta = ComputeDelta(baseRep, report)
		}
	}
	return report, nil
}

func selectTasks(taskID string) ([]taskSpec, error) {
	all := allTasks()
	if taskID == "" {
		return all, nil
	}
	for _, t := range all {
		if t.ID == taskID {
			return []taskSpec{t}, nil
		}
	}
	return nil, fmt.Errorf("unknown task %q (valid: %s)", taskID, strings.Join(AllTaskIDs(), ", "))
}

func buildSummary(results []TaskResult, totalWallMs int64) Summary {
	s := Summary{
		TotalTasks:  len(results),
		WallClockMs: totalWallMs,
	}

	var repomapCachePct float64
	var hasRepomap bool
	var transcriptCachePct float64
	var hasTranscript bool

	for _, r := range results {
		if r.Passed {
			s.PassedTasks++
		}
		switch r.ID {
		case TaskRepomapPrefix:
			repomapCachePct = r.Metrics["prefix_cache_hit_pct"]
			hasRepomap = true
		case TaskLSPNavigation:
			s.LSPCallSavingsPct = r.Metrics["lsp_call_savings_pct"]
			s.LSPTokenSavings = r.Metrics["lsp_token_savings"]
		case TaskTranscriptRollup:
			s.TokensPerPR = r.Metrics["tokens_per_pr"]
			s.BaselineTokensPerPR = r.Metrics["baseline_tokens_per_pr"]
			transcriptCachePct = r.Metrics["cache_hit_pct"]
			hasTranscript = true
		case TaskCriticGate:
			s.CriticFirstPassPct = r.Metrics["critic_first_pass_pct"]
		}
	}

	switch {
	case hasTranscript:
		s.CacheHitPct = transcriptCachePct
	case hasRepomap:
		s.CacheHitPct = repomapCachePct
	}
	return s
}

// LoadReport reads a previously saved JSON Report from disk.
func LoadReport(path string) (Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Report{}, fmt.Errorf("read baseline %q: %w", path, err)
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return Report{}, fmt.Errorf("parse baseline %q: %w", path, err)
	}
	if r.SchemaVersion == 0 {
		return Report{}, fmt.Errorf("baseline %q missing schema_version", path)
	}
	return r, nil
}

// LoadBaseline reads either a compact telemetry.BaselineSnapshot or a legacy
// eval.Report JSON file and returns the normalised BaselineSnapshot.
func LoadBaseline(path string) (telemetry.BaselineSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return telemetry.BaselineSnapshot{}, fmt.Errorf("read baseline %q: %w", path, err)
	}
	var probe struct {
		SchemaVersion int          `json:"schema_version"`
		Tasks         []TaskResult `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return telemetry.BaselineSnapshot{}, fmt.Errorf("parse baseline %q: %w", path, err)
	}
	if probe.SchemaVersion == 0 {
		return telemetry.BaselineSnapshot{}, fmt.Errorf("baseline %q missing schema_version", path)
	}
	if len(probe.Tasks) > 0 {
		var rep Report
		if err := json.Unmarshal(raw, &rep); err != nil {
			return telemetry.BaselineSnapshot{}, fmt.Errorf("parse baseline report %q: %w", path, err)
		}
		return rep.ToBaselineSnapshot(""), nil
	}
	var snap telemetry.BaselineSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return telemetry.BaselineSnapshot{}, fmt.Errorf("parse baseline snapshot %q: %w", path, err)
	}
	return snap, nil
}

// SaveBaseline writes a compact telemetry.BaselineSnapshot to path.
func SaveBaseline(path string, r Report, branch string) error {
	return telemetry.SaveBaselineSnapshot(path, r.ToBaselineSnapshot(branch))
}

// SaveReport writes a Report as indented JSON to path, creating parent dirs.
func SaveReport(path string, r Report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create output dir for %q: %w", path, err)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write report %q: %w", path, err)
	}
	return nil
}
