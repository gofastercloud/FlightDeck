package bsq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

const (
	// StatsSchemaVersion is the stable JSON schema version emitted by CollectStats.
	StatsSchemaVersion = 1

	// DefaultStatsWindow is the default --since window when omitted.
	DefaultStatsWindow = "7d"

	// DefaultStatsRollupTTL is the short freshness window for cached GitHub PR
	// rollup queries and git worktree discovery.
	DefaultStatsRollupTTL = telemetry.DefaultRollupTTL
)

// DefaultStatsCacheDir returns the default on-disk cache directory for `bsq stats`.
func DefaultStatsCacheDir(getenv func(string) string) string {
	return telemetry.DefaultCacheDir(getenv)
}

// StatsScope defines the aggregation dimension for CollectStats.
type StatsScope string

const (
	StatsScopeRepo    StatsScope = "repo"
	StatsScopeProject StatsScope = "project"
	StatsScopeUser    StatsScope = "user"
	StatsScopeTeam    StatsScope = "team"
)

// ParseStatsScope validates and normalises a scope string, defaulting to "repo".
func ParseStatsScope(raw string) (StatsScope, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return StatsScopeRepo, nil
	}
	switch StatsScope(s) {
	case StatsScopeRepo, StatsScopeProject, StatsScopeUser, StatsScopeTeam:
		return StatsScope(s), nil
	default:
		return "", fmt.Errorf("invalid stats scope %q (expected repo, project, user, or team)", raw)
	}
}

// ParseStatsSince parses a window specification ("24h", "7d", "30d", "all",
// positive Go duration, or positive Nd day duration) relative to now.
// When raw is "all", it returns a zero time.Time and "all".
func ParseStatsSince(raw string, now time.Time) (time.Time, string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		s = DefaultStatsWindow
	}
	lower := strings.ToLower(s)
	if lower == "all" {
		return time.Time{}, "all", nil
	}

	var dur time.Duration
	if strings.HasSuffix(lower, "d") && len(lower) > 1 {
		daysStr := strings.TrimSuffix(lower, "d")
		days, err := strconv.Atoi(daysStr)
		if err != nil || days <= 0 {
			return time.Time{}, "", fmt.Errorf("invalid --since window %q: expected positive duration, Nd, or all", raw)
		}
		dur = time.Duration(days) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(lower)
		if err != nil || parsed <= 0 {
			return time.Time{}, "", fmt.Errorf("invalid --since window %q: expected 24h, 7d, 30d, all, or positive duration", raw)
		}
		dur = parsed
	}
	return now.Add(-dur), lower, nil
}

// StatsOptions configures CollectStats.
type StatsOptions struct {
	Scope   StatsScope
	Project string
	Repo    string
	Workdir string
	Since   string
	JSON    bool
	NoCache bool
}

// StatsPR represents a normalised pull request record for stats aggregation.
type StatsPR struct {
	Repo            string     `json:"repo"`
	Number          int        `json:"number"`
	Title           string     `json:"title,omitempty"`
	Author          string     `json:"author,omitempty"`
	State           string     `json:"state"`
	Additions       int        `json:"additions"`
	Deletions       int        `json:"deletions"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
	MergedAt        *time.Time `json:"merged_at,omitempty"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	ChangesRequests int        `json:"changes_requests,omitempty"`
	ApprovedByCTO   bool       `json:"approved_by_cto,omitempty"`
	CriticComments  []string   `json:"critic_comments,omitempty"`
}

// StatsDelivery tracks pull request throughput and line-of-code volume.
type StatsDelivery struct {
	PRsOpened int `json:"prs_opened"`
	PRsMerged int `json:"prs_merged"`
	PRsClosed int `json:"prs_closed"`
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
	NetLoC    int `json:"net_loc"`
	GrossLoC  int `json:"gross_loc"`
}

// StatsQuality tracks Critic evaluation, bounce rounds, and first-pass approval.
type StatsQuality struct {
	PRsEvaluated          int     `json:"prs_evaluated"`
	PRsRejected           int     `json:"prs_rejected"`
	CriticRounds          int     `json:"critic_rounds"`
	FirstPassApproved     int     `json:"first_pass_approved"`
	FirstPassApprovalRate float64 `json:"first_pass_approval_rate"`
}

// ToolDiagCount tracks errors and warnings emitted by a single linter or LSP tool.
type ToolDiagCount struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
}

// StatsCodeQuality tracks automated Layer-1 linter diagnostics and check pass rates.
type StatsCodeQuality struct {
	ToolDiagnostics map[string]ToolDiagCount `json:"tool_diagnostics,omitempty"`
	TotalErrors     int                      `json:"total_errors"`
	TotalWarnings   int                      `json:"total_warnings"`
	LintRuns        int                      `json:"lint_runs"`
	LintPasses      int                      `json:"lint_passes"`
	LintPassRate    float64                  `json:"lint_pass_rate"`
	TestRuns        int                      `json:"test_runs"`
	TestPasses      int                      `json:"test_passes"`
	TestPassRate    float64                  `json:"test_pass_rate"`
}

// StatsTokens tracks token consumption, cache efficiency, and cost attribution.
type StatsTokens struct {
	InputTokens       int64   `json:"input_tokens"`
	CachedTokens      int64   `json:"cached_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	CacheHitRate      float64 `json:"cache_hit_rate"`
	EstCostMicrosUSD  int64   `json:"est_cost_micros_usd"`
	EstCostUSD        float64 `json:"est_cost_usd"`
	TokensPerMergedPR float64 `json:"tokens_per_merged_pr"`
	TokensPerKLoC     float64 `json:"tokens_per_kloc"`
}

// StatsLSP tracks `bsq lsp` usage and estimated savings.
type StatsLSP struct {
	Calls             int `json:"calls"`
	Hits              int `json:"hits"`
	DaemonCalls       int `json:"daemon_calls"`
	EstToolCallsSaved int `json:"est_tool_calls_saved"`
	EstTokensSaved    int `json:"est_tokens_saved"`
}

// StatsMetrics groups the core metric domains.
type StatsMetrics struct {
	Delivery    StatsDelivery    `json:"delivery"`
	Quality     StatsQuality     `json:"quality"`
	CodeQuality StatsCodeQuality `json:"code_quality"`
	Tokens      StatsTokens      `json:"tokens"`
	LSP         StatsLSP         `json:"lsp,omitempty"`
}

// StatsRollupRow holds metrics for a single rollup key (repo, user, or team).
type StatsRollupRow struct {
	Key     string       `json:"key"`
	Label   string       `json:"label"`
	Metrics StatsMetrics `json:"metrics"`
}

// StatsReport is the complete structured output for `bsq stats`.
type StatsReport struct {
	SchemaVersion        int                             `json:"schema_version"`
	Scope                StatsScope                      `json:"scope"`
	Window               string                          `json:"window"`
	Since                *time.Time                      `json:"since,omitempty"`
	Project              string                          `json:"project,omitempty"`
	Repos                []string                        `json:"repos"`
	GeneratedAt          time.Time                       `json:"generated_at"`
	Totals               StatsMetrics                    `json:"totals"`
	Rollups              []StatsRollupRow                `json:"rollups"`
	CacheRegressionAlert *telemetry.CacheRegressionAlert `json:"cache_regression_alert,omitempty"`
	Warnings             []string                        `json:"warnings,omitempty"`
}

// StatsDeps allows injecting external I/O for deterministic unit tests.
type StatsDeps struct {
	Now               func() time.Time
	Getenv            func(string) string
	ResolveRepo       func(workdir string) (string, string, error)
	DiscoverFleet     func(opts FleetOptions) FleetReport
	FetchPRs          func(ctx context.Context, repo string, since *time.Time) ([]StatsPR, error)
	GHAppConfig       *GHAppConfig
	BrainDir          string
	ClaudeDir         string
	StatsCacheDir     string
	CacheTTL          time.Duration
	NoCache           bool
	OnTranscriptParse func(path string)
}

type statsTarget struct {
	Repo    string
	Workdir string
}

type statsAccumulator struct {
	delivery     StatsDelivery
	prsSeen      map[string]struct{}
	mergedPRKeys map[string]struct{}
	verdicts     map[string][]CriticVerdict
	codeQuality  StatsCodeQuality
	tokens       StatsTokens
	lsp          StatsLSP
}

func newStatsAccumulator() *statsAccumulator {
	return &statsAccumulator{
		prsSeen:      make(map[string]struct{}),
		mergedPRKeys: make(map[string]struct{}),
		verdicts:     make(map[string][]CriticVerdict),
		codeQuality: StatsCodeQuality{
			ToolDiagnostics: make(map[string]ToolDiagCount),
		},
	}
}

func (a *statsAccumulator) addPR(pr StatsPR, since *time.Time) {
	prKey := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	state := strings.ToUpper(strings.TrimSpace(pr.State))

	openedInWindow := inStatsWindow(pr.CreatedAt, since)
	mergedInWindow := false
	if pr.MergedAt != nil && !pr.MergedAt.IsZero() {
		mergedInWindow = inStatsWindow(*pr.MergedAt, since)
	} else if state == "MERGED" && openedInWindow {
		mergedInWindow = true
	}

	closedInWindow := false
	if state == "CLOSED" && (pr.MergedAt == nil || pr.MergedAt.IsZero()) {
		if pr.ClosedAt != nil && !pr.ClosedAt.IsZero() {
			closedInWindow = inStatsWindow(*pr.ClosedAt, since)
		} else if openedInWindow {
			closedInWindow = true
		}
	}

	if !openedInWindow && !mergedInWindow && !closedInWindow {
		return
	}

	if openedInWindow {
		a.delivery.PRsOpened++
	}
	if mergedInWindow {
		if _, seen := a.mergedPRKeys[prKey]; !seen {
			a.mergedPRKeys[prKey] = struct{}{}
			a.delivery.PRsMerged++
		}
	}
	if closedInWindow {
		a.delivery.PRsClosed++
	}

	if _, seen := a.prsSeen[prKey]; !seen {
		a.prsSeen[prKey] = struct{}{}
		a.delivery.Additions += pr.Additions
		a.delivery.Deletions += pr.Deletions
	}
}

func (a *statsAccumulator) addMergedPRFromLedger(repo string, info ledger.MergedPRInfo, evTS time.Time, since *time.Time) {
	ts := info.MergedAt
	if ts.IsZero() {
		ts = evTS
	}
	if !inStatsWindow(ts, since) {
		return
	}
	prKey := fmt.Sprintf("%s#%d", repo, info.PR)
	if _, seen := a.mergedPRKeys[prKey]; seen {
		return
	}
	a.mergedPRKeys[prKey] = struct{}{}
	a.delivery.PRsMerged++
}

func (a *statsAccumulator) addVerdict(repo string, v CriticVerdict) {
	taskKey := fmt.Sprintf("%s::%s", repo, strings.TrimSpace(v.TaskID))
	a.verdicts[taskKey] = append(a.verdicts[taskKey], v)

	for _, f := range v.BlockingFindings {
		if strings.EqualFold(strings.TrimSpace(f.Code), FindingLinterFailed) {
			a.addLinterFinding(f, true)
		}
	}
	for _, f := range v.AdvisoryFindings {
		if strings.EqualFold(strings.TrimSpace(f.Code), FindingLinterFailed) {
			a.addLinterFinding(f, false)
		}
	}
	for _, cmd := range v.EvidenceCommands {
		a.addEvidenceCommand(cmd)
	}
}

func (a *statsAccumulator) addLinterFinding(f BlockingFinding, defaultBlocking bool) {
	tool := extractToolFromFindingMessage(f.Message)
	diag := a.codeQuality.ToolDiagnostics[tool]
	isBlocking := f.Severity == SeverityBlocking || (f.Severity == "" && defaultBlocking)
	if isBlocking {
		diag.Errors++
		a.codeQuality.TotalErrors++
	} else {
		diag.Warnings++
		a.codeQuality.TotalWarnings++
	}
	a.codeQuality.ToolDiagnostics[tool] = diag
}

func (a *statsAccumulator) addEvidenceCommand(cmd EvidenceCommand) {
	c := strings.ToLower(strings.TrimSpace(cmd.Command))
	if c == "" {
		return
	}
	passed := cmd.ExitCode == 0
	switch {
	case isLintCommand(c):
		a.codeQuality.LintRuns++
		if passed {
			a.codeQuality.LintPasses++
		}
	case isTestCommand(c):
		a.codeQuality.TestRuns++
		if passed {
			a.codeQuality.TestPasses++
		}
	}
}

func (a *statsAccumulator) addOrderCompletion(p ledger.OrderRunPayload) {
	name := strings.ToLower(strings.TrimSpace(p.OrderName + " " + p.Kind))
	status := strings.ToLower(strings.TrimSpace(p.Status))
	passed := status == "ok" || status == "pass" || status == "passed" || status == "success"
	switch {
	case strings.Contains(name, "lint"):
		a.codeQuality.LintRuns++
		if passed {
			a.codeQuality.LintPasses++
		}
	case strings.Contains(name, "test"):
		a.codeQuality.TestRuns++
		if passed {
			a.codeQuality.TestPasses++
		}
	}
}

func (a *statsAccumulator) addUsage(u *ledger.UsageAttribution) {
	if u == nil {
		return
	}
	a.tokens.InputTokens += u.InputTokens
	a.tokens.CachedTokens += u.CachedTokens
	a.tokens.OutputTokens += u.OutputTokens
	a.tokens.EstCostMicrosUSD += u.EstCostMicrosUSD
}

func (a *statsAccumulator) addLSPSummary(sum telemetry.LSPSummary) {
	a.lsp.Calls += sum.TotalCalls
	a.lsp.Hits += sum.Hits
	a.lsp.DaemonCalls += sum.DaemonCalls
	a.lsp.EstToolCallsSaved += sum.EstToolCallsSaved
	a.lsp.EstTokensSaved += sum.EstTokensSaved
}

func (a *statsAccumulator) finalise() StatsMetrics {
	d := a.delivery
	d.NetLoC = d.Additions - d.Deletions
	d.GrossLoC = d.Additions + d.Deletions

	var q StatsQuality
	q.PRsEvaluated = len(a.verdicts)
	for _, list := range a.verdicts {
		hasFail := false
		hasPass := false
		for _, v := range list {
			switch strings.ToUpper(strings.TrimSpace(string(v.Verdict))) {
			case string(VerdictFail):
				hasFail = true
				q.CriticRounds++
			case string(VerdictPass):
				hasPass = true
			}
		}
		if hasFail {
			q.PRsRejected++
		} else if hasPass {
			q.FirstPassApproved++
		}
	}
	if q.PRsEvaluated > 0 {
		q.FirstPassApprovalRate = float64(q.FirstPassApproved) / float64(q.PRsEvaluated)
	}

	cq := a.codeQuality
	if len(cq.ToolDiagnostics) == 0 {
		cq.ToolDiagnostics = nil
	}
	if cq.LintRuns > 0 {
		cq.LintPassRate = float64(cq.LintPasses) / float64(cq.LintRuns)
	}
	if cq.TestRuns > 0 {
		cq.TestPassRate = float64(cq.TestPasses) / float64(cq.TestRuns)
	}

	tok := a.tokens
	if denom := tok.InputTokens + tok.CachedTokens; denom > 0 {
		tok.CacheHitRate = float64(tok.CachedTokens) / float64(denom)
	}
	tok.EstCostUSD = float64(tok.EstCostMicrosUSD) / 1e6
	totalTokens := tok.InputTokens + tok.CachedTokens + tok.OutputTokens
	if d.PRsMerged > 0 {
		tok.TokensPerMergedPR = float64(totalTokens) / float64(d.PRsMerged)
	}
	if d.GrossLoC > 0 {
		tok.TokensPerKLoC = float64(totalTokens) / (float64(d.GrossLoC) / 1000.0)
	}

	return StatsMetrics{
		Delivery:    d,
		Quality:     q,
		CodeQuality: cq,
		Tokens:      tok,
		LSP:         a.lsp,
	}
}

// CollectStats gathers delivery, Critic quality, Layer-1 code quality, and
// token efficiency metrics across the requested scope and time window.
func CollectStats(ctx context.Context, opts StatsOptions, deps *StatsDeps) (StatsReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deps == nil {
		deps = &StatsDeps{}
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	getenv := deps.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	resolveRepo := deps.ResolveRepo
	if resolveRepo == nil {
		resolveRepo = ResolveGitHubRepo
	}
	discoverFleet := deps.DiscoverFleet
	if discoverFleet == nil {
		discoverFleet = DiscoverFleet
	}

	scope, err := ParseStatsScope(string(opts.Scope))
	if err != nil {
		return StatsReport{}, err
	}

	sinceTime, window, err := ParseStatsSince(opts.Since, now)
	if err != nil {
		return StatsReport{}, err
	}
	var sincePtr *time.Time
	if !sinceTime.IsZero() {
		sincePtr = &sinceTime
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}

	project, err := ResolveProject(opts.Project, workdir, getenv)
	if err != nil {
		return StatsReport{}, err
	}

	report := StatsReport{
		SchemaVersion: StatsSchemaVersion,
		Scope:         scope,
		Window:        window,
		Since:         sincePtr,
		Project:       project,
		Repos:         []string{},
		GeneratedAt:   now,
		Rollups:       []StatsRollupRow{},
	}

	targets, warnings, err := resolveStatsTargets(scope, opts.Repo, workdir, project, resolveRepo, discoverFleet)
	if err != nil {
		return StatsReport{}, err
	}
	report.Warnings = append(report.Warnings, warnings...)

	repoSet := make(map[string]struct{})
	for _, t := range targets {
		if t.Repo != "" {
			repoSet[t.Repo] = struct{}{}
		}
	}
	for r := range repoSet {
		report.Repos = append(report.Repos, r)
	}
	sort.Strings(report.Repos)

	noCache := opts.NoCache || deps.NoCache || strings.TrimSpace(getenv("BSQ_STATS_NO_CACHE")) == "1"
	cacheDir := resolveStatsCacheDir(opts, deps, getenv)
	cacheTTL := deps.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = DefaultStatsRollupTTL
	}
	useRollupCache := !noCache && cacheDir != ""

	rawFetchPRs := deps.FetchPRs
	if rawFetchPRs == nil {
		rawFetchPRs = func(fctx context.Context, repo string, since *time.Time) ([]StatsPR, error) {
			return defaultFetchStatsPRs(fctx, repo, workdir, since, getenv, deps.GHAppConfig)
		}
	}
	fetchPRs := rawFetchPRs
	if useRollupCache {
		fetchPRs = func(fctx context.Context, repo string, since *time.Time) ([]StatsPR, error) {
			cachePath := prRollupCachePath(cacheDir, repo, window)
			if cached, ok := telemetry.LoadTTLJSON[[]StatsPR](cachePath, now, cacheTTL); ok {
				return cached, nil
			}
			prs, err := rawFetchPRs(fctx, repo, since)
			if err != nil {
				return nil, err
			}
			_ = telemetry.WriteCompactJSONAtomic(cachePath, telemetry.TTLCacheFile[[]StatsPR]{
				FetchedAt: now,
				Data:      prs,
			}, 0o600)
			return prs, nil
		}
	}

	var txCache *telemetry.DiskTranscriptCache
	if useRollupCache {
		txCache = telemetry.LoadDiskTranscriptCache(cacheDir, deps.OnTranscriptParse)
		defer txCache.PruneMissingAndSave()
	}

	totalsAcc := newStatsAccumulator()
	rollups := make(map[string]*statsAccumulator)
	labels := make(map[string]string)

	brainDir := strings.TrimSpace(deps.BrainDir)
	if brainDir == "" {
		brainDir = telemetry.DefaultBrainDir()
	}
	claudeDir := strings.TrimSpace(deps.ClaudeDir)
	if claudeDir == "" {
		claudeDir = telemetry.DefaultClaudeDir()
	}
	scannedWorkdirs := make(map[string]bool)

	ensureRollup := func(key, label string) *statsAccumulator {
		k := strings.TrimSpace(key)
		if k == "" {
			k = "local"
		}
		if label == "" {
			label = k
		}
		if acc, ok := rollups[k]; ok {
			return acc
		}
		acc := newStatsAccumulator()
		rollups[k] = acc
		labels[k] = label
		return acc
	}

	for _, target := range targets {
		repoLabel := target.Repo
		if repoLabel == "" && target.Workdir != "" {
			repoLabel = filepath.Base(target.Workdir)
		}
		if repoLabel == "" {
			repoLabel = "local"
		}

		var prs []StatsPR
		if strings.Contains(target.Repo, "/") {
			fetched, fetchErr := fetchPRs(ctx, target.Repo, sincePtr)
			if fetchErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("github PRs unavailable for %s: %v", target.Repo, fetchErr))
			} else {
				prs = fetched
			}
		}

		// Read local Critic verdicts and ledger events across workdir + git worktrees.
		var verdicts []CriticVerdict
		var events []ledger.Envelope
		var allWorkdirs []string
		if target.Workdir != "" {
			wtCacheDir, wtTTL := "", time.Duration(0)
			if useRollupCache {
				wtCacheDir, wtTTL = cacheDir, cacheTTL
			}
			allWorkdirs = []string{target.Workdir}
			if extra, wtErr := telemetry.WorktreePathsCached(target.Workdir, wtCacheDir, wtTTL); wtErr == nil {
				allWorkdirs = append(allWorkdirs, extra...)
			}
			verdicts = collectLocalCriticVerdictsForDirs(allWorkdirs, sincePtr)
			var ledgerWarn string
			events, ledgerWarn = collectLocalLedgerEventsForDirs(allWorkdirs)
			if ledgerWarn != "" {
				report.Warnings = append(report.Warnings, ledgerWarn)
			}
		}

		// Deduplicate Critic verdicts from disk + ledger CRITIC_VERDICT events,
		// then supplement with PR-history signals for PRs lacking local verdicts.
		verdicts = mergeAndDeduplicateVerdicts(verdicts, events, sincePtr)
		verdicts = append(verdicts, synthesizePRHistoryVerdicts(prs, verdicts, sincePtr)...)

		// Build session/task/PR -> user/team attribution maps from APPROVAL_RESOLVED events.
		userByPR := make(map[int]string)
		teamByPR := make(map[int]string)
		userBySession := make(map[string]string)
		teamBySession := make(map[string]string)
		for _, ev := range events {
			if ev.Type != ledger.EventApprovalResolved {
				continue
			}
			var ap ledger.ApprovalResolvedPayload
			if err := json.Unmarshal(ev.Payload, &ap); err != nil {
				continue
			}
			uid := strings.TrimSpace(ap.UserID)
			tid := resolveTeamKey(ap)
			if ap.PRNumber > 0 {
				if uid != "" {
					userByPR[ap.PRNumber] = uid
				}
				if tid != "" {
					teamByPR[ap.PRNumber] = tid
				}
			}
			if ev.Session != "" {
				if uid != "" {
					userBySession[ev.Session] = uid
				}
				if tid != "" {
					teamBySession[ev.Session] = tid
				}
			}
		}

		// Build PR -> author map from fetched PRs for user-scope fallback.
		authorByPR := make(map[int]string)
		for _, pr := range prs {
			if pr.Number > 0 && strings.TrimSpace(pr.Author) != "" {
				authorByPR[pr.Number] = strings.TrimSpace(pr.Author)
			}
		}

		// Aggregate PRs into totals and scope rollups.
		for _, pr := range prs {
			if pr.Repo == "" {
				pr.Repo = repoLabel
			}
			totalsAcc.addPR(pr, sincePtr)
			switch scope {
			case StatsScopeRepo, StatsScopeProject:
				ensureRollup(repoLabel, repoLabel).addPR(pr, sincePtr)
			case StatsScopeUser:
				ukey := strings.TrimSpace(pr.Author)
				if ukey == "" {
					ukey = userByPR[pr.Number]
				}
				if ukey == "" {
					ukey = "local"
				}
				ensureRollup(ukey, ukey).addPR(pr, sincePtr)
			case StatsScopeTeam:
				tkey := teamByPR[pr.Number]
				if tkey == "" {
					tkey = "local"
				}
				ensureRollup(tkey, tkey).addPR(pr, sincePtr)
			}
		}

		// Aggregate Critic verdicts into totals and scope rollups.
		for _, v := range verdicts {
			totalsAcc.addVerdict(repoLabel, v)
			prNum := extractPRNumberFromTaskID(v.TaskID)
			switch scope {
			case StatsScopeRepo, StatsScopeProject:
				ensureRollup(repoLabel, repoLabel).addVerdict(repoLabel, v)
			case StatsScopeUser:
				ukey := ""
				if prNum > 0 {
					ukey = authorByPR[prNum]
					if ukey == "" {
						ukey = userByPR[prNum]
					}
				}
				if ukey == "" {
					ukey = "local"
				}
				ensureRollup(ukey, ukey).addVerdict(repoLabel, v)
			case StatsScopeTeam:
				tkey := ""
				if prNum > 0 {
					tkey = teamByPR[prNum]
				}
				if tkey == "" {
					tkey = "local"
				}
				ensureRollup(tkey, tkey).addVerdict(repoLabel, v)
			}
		}

		// Aggregate ledger events (PR_MERGED fallback, ORDER_COMPLETED, UsageAttribution).
		ledgerSessionsWithUsage := make(map[string]bool)
		for _, ev := range events {
			if !inStatsWindow(ev.TS, sincePtr) {
				continue
			}
			ukey := userBySession[ev.Session]
			if ukey == "" {
				ukey = "local"
			}
			tkey := teamBySession[ev.Session]
			if tkey == "" {
				tkey = "local"
			}

			var targetAcc *statsAccumulator
			switch scope {
			case StatsScopeRepo, StatsScopeProject:
				targetAcc = ensureRollup(repoLabel, repoLabel)
			case StatsScopeUser:
				targetAcc = ensureRollup(ukey, ukey)
			case StatsScopeTeam:
				targetAcc = ensureRollup(tkey, tkey)
			}

			if ev.Usage != nil {
				if sess := strings.TrimSpace(ev.Session); sess != "" {
					ledgerSessionsWithUsage[sess] = true
				}
				totalsAcc.addUsage(ev.Usage)
				if targetAcc != nil {
					targetAcc.addUsage(ev.Usage)
				}
			}

			switch ev.Type {
			case ledger.EventPRMerged:
				var info ledger.MergedPRInfo
				if err := json.Unmarshal(ev.Payload, &info); err == nil && info.PR > 0 {
					totalsAcc.addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
					if scope == StatsScopeUser {
						if prUser := userByPR[info.PR]; prUser != "" {
							ensureRollup(prUser, prUser).addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
						} else if targetAcc != nil {
							targetAcc.addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
						}
					} else if scope == StatsScopeTeam {
						if prTeam := teamByPR[info.PR]; prTeam != "" {
							ensureRollup(prTeam, prTeam).addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
						} else if targetAcc != nil {
							targetAcc.addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
						}
					} else if targetAcc != nil {
						targetAcc.addMergedPRFromLedger(repoLabel, info, ev.TS, sincePtr)
					}
				}
			case ledger.EventOrderCompleted:
				var order ledger.OrderRunPayload
				if err := json.Unmarshal(ev.Payload, &order); err == nil {
					totalsAcc.addOrderCompletion(order)
					if targetAcc != nil {
						targetAcc.addOrderCompletion(order)
					}
				}
			case ledger.EventApprovalResolved:
				if ev.Usage != nil {
					// Already attributed above, but ensure explicit Principal row exists even if Usage is nil.
					var ap ledger.ApprovalResolvedPayload
					if err := json.Unmarshal(ev.Payload, &ap); err == nil {
						if scope == StatsScopeUser && strings.TrimSpace(ap.UserID) != "" {
							ensureRollup(ap.UserID, ap.UserID)
						}
						if scope == StatsScopeTeam {
							tk := resolveTeamKey(ap)
							ensureRollup(tk, tk)
						}
					}
				}
			}
		}

		// Ensure repo/project scope always has a row for each target repo even if 0 events.
		if scope == StatsScopeRepo || scope == StatsScopeProject {
			ensureRollup(repoLabel, repoLabel)
		}

		if strings.TrimSpace(target.Workdir) != "" {
			normWD := telemetry.NormaliseScopePath(target.Workdir)
			if !scannedWorkdirs[normWD] {
				scannedWorkdirs[normWD] = true
				txRes := telemetry.CollectTranscriptUsage(telemetry.UsageRollupOptions{
					BrainDir:                brainDir,
					ClaudeDir:               claudeDir,
					Workdirs:                allWorkdirs,
					Since:                   sincePtr,
					LedgerSessionsWithUsage: ledgerSessionsWithUsage,
					MinCacheHitPct:          telemetry.ResolveCacheHitMinPct(deps.Getenv),
					Cache:                   txCache,
					OnParse:                 deps.OnTranscriptParse,
				})
				report.CacheRegressionAlert = telemetry.PickWorstCacheAlert(report.CacheRegressionAlert, txRes.CacheRegressionAlert)
				if txRes.InputTokens > 0 || txRes.CachedTokens > 0 || txRes.OutputTokens > 0 || txRes.EstCostMicrosUSD > 0 {
					txUsage := ledger.UsageAttribution{
						InputTokens:      txRes.InputTokens,
						CachedTokens:     txRes.CachedTokens,
						OutputTokens:     txRes.OutputTokens,
						EstCostMicrosUSD: txRes.EstCostMicrosUSD,
					}
					totalsAcc.addUsage(&txUsage)
					switch scope {
					case StatsScopeRepo, StatsScopeProject:
						ensureRollup(repoLabel, repoLabel).addUsage(&txUsage)
					case StatsScopeUser, StatsScopeTeam:
						ensureRollup("local", "local").addUsage(&txUsage)
					}
				}
			}
			if lspSum, lspErr := telemetry.LoadLSPTelemetry(target.Workdir, sincePtr); lspErr == nil && lspSum.TotalCalls > 0 {
				totalsAcc.addLSPSummary(lspSum)
				if scope == StatsScopeRepo || scope == StatsScopeProject {
					ensureRollup(repoLabel, repoLabel).addLSPSummary(lspSum)
				}
			}
		}
	}

	report.Totals = totalsAcc.finalise()
	for k, acc := range rollups {
		report.Rollups = append(report.Rollups, StatsRollupRow{
			Key:     k,
			Label:   labels[k],
			Metrics: acc.finalise(),
		})
	}
	sort.Slice(report.Rollups, func(i, j int) bool {
		a, b := report.Rollups[i], report.Rollups[j]
		if a.Metrics.Delivery.PRsMerged != b.Metrics.Delivery.PRsMerged {
			return a.Metrics.Delivery.PRsMerged > b.Metrics.Delivery.PRsMerged
		}
		tokA := a.Metrics.Tokens.InputTokens + a.Metrics.Tokens.CachedTokens + a.Metrics.Tokens.OutputTokens
		tokB := b.Metrics.Tokens.InputTokens + b.Metrics.Tokens.CachedTokens + b.Metrics.Tokens.OutputTokens
		if tokA != tokB {
			return tokA > tokB
		}
		return a.Key < b.Key
	})

	return report, nil
}

func resolveStatsCacheDir(opts StatsOptions, deps *StatsDeps, getenv func(string) string) string {
	if opts.NoCache || (deps != nil && deps.NoCache) {
		return ""
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv("BSQ_STATS_NO_CACHE")) == "1" {
		return ""
	}
	if deps != nil && strings.TrimSpace(deps.StatsCacheDir) != "" {
		return strings.TrimSpace(deps.StatsCacheDir)
	}
	if dir := strings.TrimSpace(getenv("BSQ_STATS_CACHE_DIR")); dir != "" {
		return dir
	}
	// Keep unit tests that inject BrainDir/ClaudeDir/FetchPRs isolated from the host cache.
	if deps != nil && (strings.TrimSpace(deps.BrainDir) != "" || strings.TrimSpace(deps.ClaudeDir) != "" || deps.FetchPRs != nil) {
		if xdg := strings.TrimSpace(getenv("XDG_CACHE_HOME")); xdg != "" {
			return filepath.Join(xdg, "bsq")
		}
		return ""
	}
	return DefaultStatsCacheDir(getenv)
}

func prRollupCachePath(cacheDir, repo, window string) string {
	r := strings.ToLower(strings.TrimSpace(repo))
	w := strings.ToLower(strings.TrimSpace(window))
	if w == "" {
		w = "all"
	}
	sum := sha256.Sum256([]byte(r + "|" + w))
	return filepath.Join(cacheDir, "pr-rollups", hex.EncodeToString(sum[:])+".json")
}

func resolveTeamKey(ap ledger.ApprovalResolvedPayload) string {
	if org := strings.TrimSpace(ap.OrgID); org != "" {
		return org
	}
	for _, g := range ap.Groups {
		if trimmed := strings.TrimSpace(g); trimmed != "" {
			return trimmed
		}
	}
	return "local"
}

func resolveStatsTargets(
	scope StatsScope,
	explicitRepo string,
	workdir string,
	project string,
	resolveRepo func(string) (string, string, error),
	discoverFleet func(FleetOptions) FleetReport,
) ([]statsTarget, []string, error) {
	var warnings []string

	if scope == StatsScopeProject {
		if project == "" {
			return nil, nil, errors.New("--scope project requires a project (--project, BSQ_PROJECT, or .bsq.env)")
		}
		fleet := discoverFleet(FleetOptions{Project: project})
		for _, uh := range fleet.UnreachableHosts {
			warnings = append(warnings, fmt.Sprintf("fleet host %s unreachable: %s", uh.Host, uh.Error))
		}
		warnings = append(warnings, fleet.Warnings...)

		var targets []statsTarget
		seen := make(map[string]struct{})
		addTarget := func(repo, wd string) {
			key := repo + "|" + wd
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			targets = append(targets, statsTarget{Repo: repo, Workdir: wd})
		}

		for _, s := range fleet.Sessions {
			ws := strings.TrimSpace(s.Workspace)
			if len(s.Repos) > 0 {
				for i, r := range s.Repos {
					wd := ""
					if i == 0 {
						wd = ws
					}
					addTarget(strings.TrimSpace(r), wd)
				}
			} else if ws != "" {
				repoName := ""
				if owner, name, err := resolveRepo(ws); err == nil {
					repoName = owner + "/" + name
				}
				addTarget(repoName, ws)
			}
		}

		if r := strings.TrimSpace(explicitRepo); r != "" {
			addTarget(r, workdir)
		}
		if len(targets) == 0 {
			repoName := ""
			if owner, name, err := resolveRepo(workdir); err == nil {
				repoName = owner + "/" + name
			}
			addTarget(repoName, workdir)
		}
		return targets, warnings, nil
	}

	repoName := strings.TrimSpace(explicitRepo)
	if repoName == "" {
		if owner, name, err := resolveRepo(workdir); err == nil {
			repoName = owner + "/" + name
		}
	}
	return []statsTarget{{Repo: repoName, Workdir: workdir}}, warnings, nil
}

func defaultFetchStatsPRs(
	ctx context.Context,
	fullRepo string,
	workdir string,
	since *time.Time,
	getenv func(string) string,
	overrideCfg *GHAppConfig,
) ([]StatsPR, error) {
	owner, repo, err := splitOwnerRepo(fullRepo)
	if err != nil {
		return nil, err
	}

	if overrideCfg != nil {
		return fetchStatsPRsViaGHApp(ctx, *overrideCfg, owner, repo, since)
	}
	if cfg, ok, err := ResolveGHAppConfig(workdir, getenv); err != nil {
		return nil, err
	} else if ok {
		return fetchStatsPRsViaGHApp(ctx, cfg, owner, repo, since)
	}

	return fetchStatsPRsViaGHCLI(ctx, fullRepo, since)
}

const (
	statsMaxPRs        = 1000
	statsDetailWorkers = 8
	statsGraphQLQuery  = `query($owner: String!, $repo: String!, $cursor: String) {
  repository(owner: $owner, name: $repo) {
    pullRequests(first: 100, after: $cursor, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo {
        hasNextPage
        endCursor
      }
      nodes {
        number
        title
        state
        additions
        deletions
        createdAt
        updatedAt
        mergedAt
        closedAt
        author {
          login
        }
        reviews(first: 30) {
          nodes {
            state
          }
        }
        comments(first: 30) {
          nodes {
            body
          }
        }
      }
    }
  }
}`
)

type statsGraphQLResp struct {
	Data struct {
		Repository struct {
			PullRequests struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []statsGraphQLPRNode `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type statsGraphQLPRNode struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	MergedAt  *time.Time `json:"mergedAt"`
	ClosedAt  *time.Time `json:"closedAt"`
	Author    *struct {
		Login string `json:"login"`
	} `json:"author"`
	Reviews struct {
		Nodes []struct {
			State string `json:"state"`
		} `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		Nodes []struct {
			Body string `json:"body"`
		} `json:"nodes"`
	} `json:"comments"`
}

func convertGraphQLPRNode(fullRepo string, n statsGraphQLPRNode) StatsPR {
	state := strings.ToUpper(strings.TrimSpace(n.State))
	if n.MergedAt != nil && !n.MergedAt.IsZero() {
		state = "MERGED"
	}
	author := ""
	if n.Author != nil {
		author = n.Author.Login
	}
	var updatedAt *time.Time
	if !n.UpdatedAt.IsZero() {
		t := n.UpdatedAt
		updatedAt = &t
	}
	changesRequested := 0
	for _, rev := range n.Reviews.Nodes {
		if strings.EqualFold(strings.TrimSpace(rev.State), "CHANGES_REQUESTED") {
			changesRequested++
		}
	}
	approvedByCTO := false
	var criticComments []string
	for _, c := range n.Comments.Nodes {
		body := strings.TrimSpace(c.Body)
		if body == "" {
			continue
		}
		if strings.Contains(body, "Approved by CTO") {
			approvedByCTO = true
		}
		if strings.Contains(strings.ToUpper(body), "[CRITIC_VERDICT]") {
			criticComments = append(criticComments, body)
		}
	}
	return StatsPR{
		Repo:            fullRepo,
		Number:          n.Number,
		Title:           n.Title,
		Author:          author,
		State:           state,
		Additions:       n.Additions,
		Deletions:       n.Deletions,
		CreatedAt:       n.CreatedAt,
		UpdatedAt:       updatedAt,
		MergedAt:        n.MergedAt,
		ClosedAt:        n.ClosedAt,
		ChangesRequests: changesRequested,
		ApprovedByCTO:   approvedByCTO,
		CriticComments:  criticComments,
	}
}

func fetchStatsPRsViaGHApp(ctx context.Context, cfg GHAppConfig, owner, repo string, since *time.Time) ([]StatsPR, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if base == "" {
		base = defaultGHAPIBaseURL
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	ts := NewGHAppTokenSource(cfg)
	tokens := ts.For("cos", repo)

	if prs, err := fetchStatsPRsViaGraphQLHTTP(ctx, httpClient, tokens, base, owner, repo, since); err == nil {
		return prs, nil
	}

	return fetchStatsPRsViaRESTCached(ctx, httpClient, tokens, base, owner, repo, since)
}

func paginateStatsGraphQL(fullRepo string, since *time.Time, fetchPage func(cursor string) ([]byte, error)) ([]StatsPR, error) {
	var out []StatsPR
	var cursor string
	for len(out) < statsMaxPRs {
		raw, err := fetchPage(cursor)
		if err != nil {
			return nil, err
		}
		var gqlResp statsGraphQLResp
		if err := json.Unmarshal(raw, &gqlResp); err != nil {
			return nil, err
		}
		if len(gqlResp.Errors) > 0 && len(gqlResp.Data.Repository.PullRequests.Nodes) == 0 {
			return nil, errors.New(gqlResp.Errors[0].Message)
		}
		if len(gqlResp.Data.Repository.PullRequests.Nodes) == 0 && !bytes.Contains(raw, []byte(`"pullRequests"`)) {
			return nil, errors.New("unexpected non-graphql response")
		}
		nodes := gqlResp.Data.Repository.PullRequests.Nodes
		if len(nodes) == 0 {
			break
		}
		reachedOlderThanSince := false
		for _, n := range nodes {
			if since != nil && !n.UpdatedAt.IsZero() && n.UpdatedAt.Before(*since) && n.CreatedAt.Before(*since) {
				reachedOlderThanSince = true
				continue
			}
			out = append(out, convertGraphQLPRNode(fullRepo, n))
			if len(out) >= statsMaxPRs {
				break
			}
		}
		pageInfo := gqlResp.Data.Repository.PullRequests.PageInfo
		if reachedOlderThanSince || !pageInfo.HasNextPage || strings.TrimSpace(pageInfo.EndCursor) == "" {
			break
		}
		cursor = pageInfo.EndCursor
	}
	return out, nil
}

func fetchStatsPRsViaGraphQLHTTP(
	ctx context.Context,
	client *http.Client,
	tokens TokenProvider,
	base, owner, repo string,
	since *time.Time,
) ([]StatsPR, error) {
	return paginateStatsGraphQL(owner+"/"+repo, since, func(cursor string) ([]byte, error) {
		vars := map[string]any{"owner": owner, "repo": repo, "cursor": nil}
		if cursor != "" {
			vars["cursor"] = cursor
		}
		payload, err := json.Marshal(map[string]any{"query": statsGraphQLQuery, "variables": vars})
		if err != nil {
			return nil, err
		}
		tok, err := tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/graphql", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", ghClientAcceptHeader)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", ghClientUserAgent)

		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, ghClientMaxRespBytes))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("graphql HTTP %d", resp.StatusCode)
		}
		return body, nil
	})
}

func fetchStatsPRsViaRESTCached(
	ctx context.Context,
	httpClient *http.Client,
	tokens TokenProvider,
	base, owner, repo string,
	since *time.Time,
) ([]StatsPR, error) {
	ghClient := NewGHClient(base, tokens, httpClient)
	fullRepo := owner + "/" + repo

	type rawPR struct {
		Number    int        `json:"number"`
		Title     string     `json:"title"`
		State     string     `json:"state"`
		CreatedAt time.Time  `json:"created_at"`
		UpdatedAt time.Time  `json:"updated_at"`
		MergedAt  *time.Time `json:"merged_at"`
		ClosedAt  *time.Time `json:"closed_at"`
		Additions *int       `json:"additions"`
		Deletions *int       `json:"deletions"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
	}

	var out []StatsPR
	var needDetailIdx []int

	for page := 1; len(out) < statsMaxPRs; page++ {
		listPath := fmt.Sprintf("/repos/%s/%s/pulls?state=all&sort=updated&direction=desc&per_page=100&page=%d",
			url.PathEscape(owner), url.PathEscape(repo), page)
		var rawList []rawPR
		if err := ghClient.doJSON(ctx, http.MethodGet, listPath, nil, &rawList); err != nil {
			return nil, err
		}
		if len(rawList) == 0 {
			break
		}

		reachedOlderThanSince := false
		for _, r := range rawList {
			if since != nil && !r.UpdatedAt.IsZero() && r.UpdatedAt.Before(*since) && r.CreatedAt.Before(*since) {
				reachedOlderThanSince = true
				continue
			}
			prState := strings.ToUpper(strings.TrimSpace(r.State))
			if r.MergedAt != nil && !r.MergedAt.IsZero() {
				prState = "MERGED"
			}
			var updatedAt *time.Time
			if !r.UpdatedAt.IsZero() {
				t := r.UpdatedAt
				updatedAt = &t
			}
			item := StatsPR{
				Repo:      fullRepo,
				Number:    r.Number,
				Title:     r.Title,
				Author:    r.User.Login,
				State:     prState,
				CreatedAt: r.CreatedAt,
				UpdatedAt: updatedAt,
				MergedAt:  r.MergedAt,
				ClosedAt:  r.ClosedAt,
			}
			if r.Additions != nil && r.Deletions != nil {
				item.Additions = *r.Additions
				item.Deletions = *r.Deletions
			} else {
				needDetailIdx = append(needDetailIdx, len(out))
			}
			out = append(out, item)
			if len(out) >= statsMaxPRs {
				break
			}
		}
		if reachedOlderThanSince || len(rawList) < 100 {
			break
		}
	}

	if len(needDetailIdx) > 0 {
		workers := statsDetailWorkers
		if len(needDetailIdx) < workers {
			workers = len(needDetailIdx)
		}
		jobs := make(chan int, len(needDetailIdx))
		for _, idx := range needDetailIdx {
			jobs <- idx
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					detailPath := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), out[idx].Number)
					var detail struct {
						Additions int `json:"additions"`
						Deletions int `json:"deletions"`
					}
					if err := ghClient.doJSON(ctx, http.MethodGet, detailPath, nil, &detail); err == nil {
						out[idx].Additions = detail.Additions
						out[idx].Deletions = detail.Deletions
					}
				}
			}()
		}
		wg.Wait()
	}

	return out, nil
}

func fetchStatsPRsViaGHCLI(ctx context.Context, fullRepo string, since *time.Time) ([]StatsPR, error) {
	owner, repo, err := splitOwnerRepo(fullRepo)
	if err == nil {
		if prs, gqlErr := fetchStatsPRsViaGHCLIGraphQL(ctx, fullRepo, owner, repo, since); gqlErr == nil {
			return prs, nil
		}
	}

	out, err := RunGHOutput(ctx, GHExecOptions{Repos: []string{fullRepo}},
		"pr", "list", "-R", fullRepo, "--state", "all", "--limit", "500",
		"--json", "number,title,additions,deletions,author,state,createdAt,updatedAt,mergedAt,closedAt",
	)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	var raw []struct {
		Number    int        `json:"number"`
		Title     string     `json:"title"`
		Additions int        `json:"additions"`
		Deletions int        `json:"deletions"`
		State     string     `json:"state"`
		CreatedAt time.Time  `json:"createdAt"`
		UpdatedAt *time.Time `json:"updatedAt"`
		MergedAt  *time.Time `json:"mergedAt"`
		ClosedAt  *time.Time `json:"closedAt"`
		Author    struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}
	prs := make([]StatsPR, 0, len(raw))
	for _, r := range raw {
		state := strings.ToUpper(strings.TrimSpace(r.State))
		if r.MergedAt != nil && !r.MergedAt.IsZero() {
			state = "MERGED"
		}
		prs = append(prs, StatsPR{
			Repo:      fullRepo,
			Number:    r.Number,
			Title:     r.Title,
			Author:    r.Author.Login,
			State:     state,
			Additions: r.Additions,
			Deletions: r.Deletions,
			CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt,
			MergedAt:  r.MergedAt,
			ClosedAt:  r.ClosedAt,
		})
	}
	return prs, nil
}

func fetchStatsPRsViaGHCLIGraphQL(ctx context.Context, fullRepo, owner, repo string, since *time.Time) ([]StatsPR, error) {
	return paginateStatsGraphQL(fullRepo, since, func(cursor string) ([]byte, error) {
		args := []string{
			"api", "graphql",
			"-f", "query=" + statsGraphQLQuery,
			"-F", "owner=" + owner,
			"-F", "repo=" + repo,
		}
		if cursor != "" {
			args = append(args, "-F", "cursor="+cursor)
		}
		return RunGHOutput(ctx, GHExecOptions{Repos: []string{fullRepo}}, args...)
	})
}

func collectLocalCriticVerdicts(workdir string, since *time.Time) []CriticVerdict {
	return collectLocalCriticVerdictsForDirs([]string{workdir}, since)
}

func collectLocalCriticVerdictsForDirs(workdirs []string, since *time.Time) []CriticVerdict {
	var out []CriticVerdict
	seenFiles := make(map[string]struct{})
	for _, wd := range workdirs {
		if strings.TrimSpace(wd) == "" {
			continue
		}
		verdictsDir := filepath.Join(wd, ".bsq", "verdicts")
		entries, err := os.ReadDir(verdictsDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			fullPath := filepath.Join(verdictsDir, entry.Name())
			if _, ok := seenFiles[fullPath]; ok {
				continue
			}
			seenFiles[fullPath] = struct{}{}
			data, err := os.ReadFile(fullPath)
			if err != nil {
				continue
			}
			var v CriticVerdict
			if err := json.Unmarshal(data, &v); err != nil {
				continue
			}
			if v.TaskID == "" || v.Verdict == "" {
				continue
			}
			if !v.CreatedAt.IsZero() && !inStatsWindow(v.CreatedAt, since) {
				continue
			}
			out = append(out, v)
		}
	}
	return out
}

func collectLocalLedgerEvents(workdir string) ([]ledger.Envelope, string) {
	return collectLocalLedgerEventsForDirs([]string{workdir})
}

func collectLocalLedgerEventsForDirs(workdirs []string) ([]ledger.Envelope, string) {
	var all []ledger.Envelope
	seen := make(map[string]struct{})
	seenDirs := make(map[string]struct{})
	var warn string

	for _, wd := range workdirs {
		if strings.TrimSpace(wd) == "" {
			continue
		}
		stateDir := filepath.Join(wd, ".bsq")
		if _, ok := seenDirs[stateDir]; ok {
			continue
		}
		seenDirs[stateDir] = struct{}{}
		ledgerFile := filepath.Join(stateDir, "ledger.jsonl")
		if _, err := os.Stat(ledgerFile); err != nil {
			continue
		}
		store, _, err := ledger.Open(ledger.Options{Dir: stateDir})
		if err != nil {
			warn = fmt.Sprintf("ledger open %s: %v", stateDir, err)
			continue
		}
		envs, _, readErr := store.ReadAll()
		_ = store.Close()
		if readErr != nil {
			warn = fmt.Sprintf("ledger read %s: %v", stateDir, readErr)
			continue
		}
		for _, ev := range envs {
			key := fmt.Sprintf("%s|%d|%s|%s", stateDir, ev.Seq, ev.TS.UTC().Format(time.RFC3339Nano), ev.Type)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			all = append(all, ev)
		}
	}
	return all, warn
}

func synthesizePRHistoryVerdicts(prs []StatsPR, existing []CriticVerdict, since *time.Time) []CriticVerdict {
	coveredPRs := make(map[int]bool)
	for _, v := range existing {
		if n := extractPRNumberFromTaskID(v.TaskID); n > 0 {
			coveredPRs[n] = true
		}
	}

	var out []CriticVerdict
	for _, pr := range prs {
		if pr.Number <= 0 || coveredPRs[pr.Number] {
			continue
		}
		inWin := inStatsWindow(pr.CreatedAt, since)
		if !inWin && pr.MergedAt != nil && !pr.MergedAt.IsZero() {
			inWin = inStatsWindow(*pr.MergedAt, since)
		}
		if !inWin && pr.ClosedAt != nil && !pr.ClosedAt.IsZero() {
			inWin = inStatsWindow(*pr.ClosedAt, since)
		}
		if !inWin {
			continue
		}

		taskID := fmt.Sprintf("pr-%d", pr.Number)
		attempt := 1
		parsedComment := false
		for _, body := range pr.CriticComments {
			upper := strings.ToUpper(body)
			if !strings.Contains(upper, "[CRITIC_VERDICT]") {
				continue
			}
			var status CriticVerdictStatus
			switch {
			case strings.Contains(upper, "FAIL"):
				status = VerdictFail
			case strings.Contains(upper, "PASS"):
				status = VerdictPass
			}
			if status != "" {
				out = append(out, CriticVerdict{
					SchemaVersion: VerdictSchemaVersion,
					TaskID:        taskID,
					Verdict:       status,
					Attempt:       attempt,
					CreatedAt:     pr.CreatedAt,
				})
				attempt++
				parsedComment = true
			}
		}
		if parsedComment {
			continue
		}

		if pr.ChangesRequests == 0 && !pr.ApprovedByCTO {
			continue
		}
		for i := 0; i < pr.ChangesRequests; i++ {
			out = append(out, CriticVerdict{
				SchemaVersion: VerdictSchemaVersion,
				TaskID:        taskID,
				Verdict:       VerdictFail,
				Attempt:       attempt,
				CreatedAt:     pr.CreatedAt,
			})
			attempt++
		}
		if pr.ApprovedByCTO || (pr.ChangesRequests > 0 && strings.EqualFold(strings.TrimSpace(pr.State), "MERGED")) {
			out = append(out, CriticVerdict{
				SchemaVersion: VerdictSchemaVersion,
				TaskID:        taskID,
				Verdict:       VerdictPass,
				Attempt:       attempt,
				CreatedAt:     pr.CreatedAt,
			})
		}
	}
	return out
}

func mergeAndDeduplicateVerdicts(disk []CriticVerdict, events []ledger.Envelope, since *time.Time) []CriticVerdict {
	seen := make(map[string]struct{})
	var out []CriticVerdict

	add := func(v CriticVerdict, fallbackTS time.Time) {
		ts := v.CreatedAt
		if ts.IsZero() {
			ts = fallbackTS
		}
		if !ts.IsZero() && !inStatsWindow(ts, since) {
			return
		}
		key := fmt.Sprintf("%s|%d|%s|%s", strings.TrimSpace(v.TaskID), v.Attempt, strings.TrimSpace(v.DiffSHA), strings.TrimSpace(string(v.Verdict)))
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}

	for _, v := range disk {
		add(v, time.Time{})
	}
	for _, ev := range events {
		if ev.Type != ledger.EventCriticVerdict {
			continue
		}
		var v CriticVerdict
		if err := json.Unmarshal(ev.Payload, &v); err != nil {
			continue
		}
		if v.TaskID == "" || v.Verdict == "" {
			continue
		}
		add(v, ev.TS)
	}
	return out
}

func inStatsWindow(ts time.Time, since *time.Time) bool {
	if since == nil || since.IsZero() {
		return true
	}
	if ts.IsZero() {
		return false
	}
	return !ts.Before(*since)
}

func extractPRNumberFromTaskID(taskID string) int {
	s := strings.TrimSpace(taskID)
	if s == "" {
		return 0
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"pr-", "pr#", "#"} {
		if strings.HasPrefix(lower, prefix) {
			if n, err := strconv.Atoi(strings.TrimSpace(s[len(prefix):])); err == nil && n > 0 {
				return n
			}
		}
	}
	if idx := strings.LastIndex(s, "#"); idx >= 0 && idx+1 < len(s) {
		if n, err := strconv.Atoi(strings.TrimSpace(s[idx+1:])); err == nil && n > 0 {
			return n
		}
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return 0
}

func extractToolFromFindingMessage(msg string) string {
	s := strings.TrimSpace(msg)
	if strings.HasPrefix(s, "[") {
		if idx := strings.Index(s, "]"); idx > 1 {
			inner := s[1:idx]
			if colon := strings.Index(inner, ":"); colon > 0 {
				inner = inner[:colon]
			}
			if trimmed := strings.TrimSpace(inner); trimmed != "" {
				return trimmed
			}
		}
	}
	return "linter"
}

func isLintCommand(cmd string) bool {
	for _, kw := range []string{"gofmt", "ruff", "eslint", "tsc", "mypy", "pyright", "golangci-lint", "shellcheck", "biome", "prettier", "flake8", "lint", "go vet"} {
		if strings.Contains(cmd, kw) {
			return true
		}
	}
	return false
}

func isTestCommand(cmd string) bool {
	for _, kw := range []string{"go test", "pytest", "npm test", "vitest", "jest", "cargo test", "unittest", "test.sh", "bsq tests"} {
		if strings.Contains(cmd, kw) {
			return true
		}
	}
	return false
}

// FormatStatsText renders a StatsReport as terse, scannable aligned terminal tables.
func FormatStatsText(r StatsReport) string {
	var b strings.Builder

	header := fmt.Sprintf("bsq stats  scope=%s  window=%s", r.Scope, r.Window)
	if r.Project != "" {
		header += fmt.Sprintf("  project=%s", r.Project)
	}
	if len(r.Repos) > 0 {
		header += fmt.Sprintf("  repos=%s", strings.Join(r.Repos, ","))
	}
	b.WriteString(header + "\n")
	b.WriteString(strings.Repeat("-", 72) + "\n")

	t := r.Totals
	b.WriteString(fmt.Sprintf("Delivery:      opened=%d  merged=%d  closed=%d  +%d/-%d (net %+d, gross %d LoC)\n",
		t.Delivery.PRsOpened, t.Delivery.PRsMerged, t.Delivery.PRsClosed,
		t.Delivery.Additions, t.Delivery.Deletions, t.Delivery.NetLoC, t.Delivery.GrossLoC))

	b.WriteString(fmt.Sprintf("Quality:       evaluated=%d  rejected=%d  bounces=%d  first-pass=%d (%.0f%%)\n",
		t.Quality.PRsEvaluated, t.Quality.PRsRejected, t.Quality.CriticRounds,
		t.Quality.FirstPassApproved, t.Quality.FirstPassApprovalRate*100))

	b.WriteString(fmt.Sprintf("Code Quality:  errors=%d  warnings=%d  lint=%d/%d (%.0f%%)  tests=%d/%d (%.0f%%)\n",
		t.CodeQuality.TotalErrors, t.CodeQuality.TotalWarnings,
		t.CodeQuality.LintPasses, t.CodeQuality.LintRuns, t.CodeQuality.LintPassRate*100,
		t.CodeQuality.TestPasses, t.CodeQuality.TestRuns, t.CodeQuality.TestPassRate*100))

	if len(t.CodeQuality.ToolDiagnostics) > 0 {
		tools := make([]string, 0, len(t.CodeQuality.ToolDiagnostics))
		for k := range t.CodeQuality.ToolDiagnostics {
			tools = append(tools, k)
		}
		sort.Strings(tools)
		var parts []string
		for _, tool := range tools {
			dc := t.CodeQuality.ToolDiagnostics[tool]
			parts = append(parts, fmt.Sprintf("%s(%de/%dw)", tool, dc.Errors, dc.Warnings))
		}
		b.WriteString(fmt.Sprintf("  Tools:       %s\n", strings.Join(parts, "  ")))
	}

	b.WriteString(fmt.Sprintf("Tokens:        in=%d  cached=%d (%.0f%%)  out=%d  cost=$%.4f  tok/PR=%.0f  tok/kLoC=%.0f\n",
		t.Tokens.InputTokens, t.Tokens.CachedTokens, t.Tokens.CacheHitRate*100,
		t.Tokens.OutputTokens, t.Tokens.EstCostUSD,
		t.Tokens.TokensPerMergedPR, t.Tokens.TokensPerKLoC))

	if r.CacheRegressionAlert != nil {
		if r.CacheRegressionAlert.Agent != "" {
			b.WriteString(fmt.Sprintf("Cache Alert:   REGRESSION (%s): %s\n", r.CacheRegressionAlert.Agent, r.CacheRegressionAlert.Reason))
		} else {
			b.WriteString(fmt.Sprintf("Cache Alert:   REGRESSION: %s\n", r.CacheRegressionAlert.Reason))
		}
	}

	if t.LSP.Calls > 0 {
		b.WriteString(fmt.Sprintf("LSP:           calls=%d  hits=%d  daemon=%d  saved_calls=%d  saved_tok=%d\n",
			t.LSP.Calls, t.LSP.Hits, t.LSP.DaemonCalls, t.LSP.EstToolCallsSaved, t.LSP.EstTokensSaved))
	}

	if len(r.Rollups) > 0 {
		b.WriteString("\nRollups:\n")
		b.WriteString(fmt.Sprintf("  %-26s %6s %6s %9s %7s %8s %9s\n",
			"KEY", "MERGED", "OPENED", "NET_LOC", "BOUNCES", "TOKENS", "COST_USD"))
		for _, row := range r.Rollups {
			tok := row.Metrics.Tokens.InputTokens + row.Metrics.Tokens.CachedTokens + row.Metrics.Tokens.OutputTokens
			b.WriteString(fmt.Sprintf("  %-26s %6d %6d %+9d %7d %8d %9.4f\n",
				truncateStatsLabel(row.Label, 26),
				row.Metrics.Delivery.PRsMerged,
				row.Metrics.Delivery.PRsOpened,
				row.Metrics.Delivery.NetLoC,
				row.Metrics.Quality.CriticRounds,
				tok,
				row.Metrics.Tokens.EstCostUSD,
			))
		}
	}

	if len(r.Warnings) > 0 {
		b.WriteString("\nWarnings:\n")
		for _, w := range r.Warnings {
			b.WriteString("  - " + w + "\n")
		}
	}

	return b.String()
}

func truncateStatsLabel(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}
