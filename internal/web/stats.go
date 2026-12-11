package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// StatsProvider supplies aggregated delivery, quality, and token metrics for
// GET /api/stats and GET /api/v1/stats.
type StatsProvider interface {
	Collect(ctx context.Context, opts bsq.StatsOptions) (bsq.StatsReport, error)
}

type cachedWebStatsEntry struct {
	fetchedAt time.Time
	report    bsq.StatsReport
}

type statsReportCache struct {
	mu      sync.RWMutex
	entries map[string]cachedWebStatsEntry
}

func newStatsReportCache() *statsReportCache {
	return &statsReportCache{
		entries: make(map[string]cachedWebStatsEntry),
	}
}

var defaultWebStatsCache = newStatsReportCache()

func webStatsCacheKey(opts bsq.StatsOptions) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s",
		strings.ToLower(strings.TrimSpace(string(opts.Scope))),
		strings.TrimSpace(opts.Project),
		strings.ToLower(strings.TrimSpace(opts.Repo)),
		strings.TrimSpace(opts.Workdir),
		strings.ToLower(strings.TrimSpace(opts.Since)),
	)
}

func cloneStatsReport(r bsq.StatsReport) bsq.StatsReport {
	out := r
	if r.Repos != nil {
		out.Repos = append([]string(nil), r.Repos...)
	}
	if r.Warnings != nil {
		out.Warnings = append([]string(nil), r.Warnings...)
	}
	if r.Rollups != nil {
		out.Rollups = make([]bsq.StatsRollupRow, len(r.Rollups))
		copy(out.Rollups, r.Rollups)
		for i := range out.Rollups {
			if r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics != nil {
				m := make(map[string]bsq.ToolDiagCount, len(r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics))
				for k, v := range r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics {
					m[k] = v
				}
				out.Rollups[i].Metrics.CodeQuality.ToolDiagnostics = m
			}
		}
	}
	if r.Totals.CodeQuality.ToolDiagnostics != nil {
		m := make(map[string]bsq.ToolDiagCount, len(r.Totals.CodeQuality.ToolDiagnostics))
		for k, v := range r.Totals.CodeQuality.ToolDiagnostics {
			m[k] = v
		}
		out.Totals.CodeQuality.ToolDiagnostics = m
	}
	return out
}

// DefaultStatsProvider delegates to bsq.CollectStats with a short-TTL
// in-memory response cache so warm /api/stats requests return in <1ms.
type DefaultStatsProvider struct {
	cache   *statsReportCache
	ttl     time.Duration
	now     func() time.Time
	collect func(ctx context.Context, opts bsq.StatsOptions) (bsq.StatsReport, error)
}

// Collect implements StatsProvider.
func (p DefaultStatsProvider) Collect(ctx context.Context, opts bsq.StatsOptions) (bsq.StatsReport, error) {
	cache := p.cache
	if cache == nil {
		cache = defaultWebStatsCache
	}
	ttl := p.ttl
	if ttl <= 0 {
		ttl = bsq.DefaultStatsRollupTTL
	}
	nowFn := p.now
	if nowFn == nil {
		nowFn = time.Now
	}
	collectFn := p.collect
	if collectFn == nil {
		collectFn = func(c context.Context, o bsq.StatsOptions) (bsq.StatsReport, error) {
			return bsq.CollectStats(c, o, nil)
		}
	}

	key := webStatsCacheKey(opts)
	now := nowFn()
	if !opts.NoCache {
		cache.mu.RLock()
		entry, ok := cache.entries[key]
		cache.mu.RUnlock()
		if ok {
			age := now.Sub(entry.fetchedAt)
			if age >= 0 && age < ttl {
				return cloneStatsReport(entry.report), nil
			}
		}
	}

	report, err := collectFn(ctx, opts)
	if err != nil {
		return bsq.StatsReport{}, err
	}

	cache.mu.Lock()
	cache.entries[key] = cachedWebStatsEntry{
		fetchedAt: nowFn(),
		report:    cloneStatsReport(report),
	}
	cache.mu.Unlock()

	return report, nil
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	rawScope := strings.TrimSpace(q.Get("scope"))
	if rawScope == "" {
		rawScope = string(bsq.StatsScopeRepo)
	}
	scope, err := bsq.ParseStatsScope(rawScope)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid scope: %v", err))
		return
	}

	rawSince := strings.TrimSpace(q.Get("since"))
	if rawSince == "" {
		rawSince = strings.TrimSpace(q.Get("window"))
	}
	if rawSince == "" {
		rawSince = "7d"
	}
	if _, _, err := bsq.ParseStatsSince(rawSince, time.Now().UTC()); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid since: %v", err))
		return
	}

	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		project = s.cfg.Project
	}
	repo := strings.TrimSpace(q.Get("repo"))
	workdir := ""
	var fleetWarnings []string

	if scope == bsq.StatsScopeProject && project == "" && s.fleet != nil {
		rep := s.fleet.Discover(r.Context(), "")
		project = autoDetectFleetProject(rep)
		fleetWarnings = collectFleetUnreachableWarnings(rep)
	}
	if scope == bsq.StatsScopeRepo && repo == "" && s.fleet != nil {
		if _, _, err := bsq.ResolveGitHubRepo("."); err != nil {
			rep := s.fleet.Discover(r.Context(), project)
			fleetWarnings = append(fleetWarnings, collectFleetUnreachableWarnings(rep)...)
			if project == "" {
				project = autoDetectFleetProject(rep)
			}
			if project != "" && strings.TrimSpace(q.Get("scope")) == "" {
				scope = bsq.StatsScopeProject
			} else {
				discoveredRepo, discoveredWD := autoDetectFleetRepoAndWorkdir(rep)
				if discoveredRepo != "" {
					repo = discoveredRepo
				}
				if discoveredWD != "" {
					workdir = discoveredWD
				}
			}
		}
	}

	if scope == bsq.StatsScopeProject && project == "" {
		scope = bsq.StatsScopeRepo
		fleetWarnings = append(fleetWarnings, "No active project detected; showing local repository telemetry.")
	}

	noCache := strings.TrimSpace(q.Get("nocache")) == "1" || strings.TrimSpace(q.Get("no_cache")) == "1"

	report, err := s.stats.Collect(r.Context(), bsq.StatsOptions{
		Scope:   scope,
		Project: project,
		Repo:    repo,
		Workdir: workdir,
		Since:   rawSince,
		NoCache: noCache,
	})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "failed to collect stats")
		return
	}
	if len(fleetWarnings) > 0 {
		seen := make(map[string]bool, len(report.Warnings))
		for _, w := range report.Warnings {
			seen[w] = true
		}
		for _, fw := range fleetWarnings {
			if !seen[fw] {
				report.Warnings = append(report.Warnings, fw)
				seen[fw] = true
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, report)
}

func autoDetectFleetProject(rep bsq.FleetReport) string {
	if p := strings.TrimSpace(rep.Project); p != "" {
		return p
	}
	var fallback string
	for _, sess := range rep.Sessions {
		p := strings.TrimSpace(sess.Project)
		if p == "" {
			continue
		}
		if sess.State != "idle" && sess.State != "" {
			return p
		}
		if fallback == "" {
			fallback = p
		}
	}
	return fallback
}

func collectFleetUnreachableWarnings(rep bsq.FleetReport) []string {
	if len(rep.UnreachableHosts) == 0 {
		return nil
	}
	out := make([]string, 0, len(rep.UnreachableHosts))
	for _, uh := range rep.UnreachableHosts {
		out = append(out, fmt.Sprintf("fleet host %s unreachable: %s", uh.Host, uh.Error))
	}
	return out
}

func autoDetectFleetRepo(rep bsq.FleetReport) string {
	repo, _ := autoDetectFleetRepoAndWorkdir(rep)
	return repo
}

func autoDetectFleetRepoAndWorkdir(rep bsq.FleetReport) (string, string) {
	var fallbackRepo, fallbackWD string
	for _, sess := range rep.Sessions {
		ws := strings.TrimSpace(sess.Workspace)
		isActive := sess.State != "idle" && sess.State != ""
		for _, r := range sess.Repos {
			trimmed := strings.TrimSpace(r)
			if trimmed == "" {
				continue
			}
			if isActive {
				return trimmed, ws
			}
			if fallbackRepo == "" {
				fallbackRepo = trimmed
				fallbackWD = ws
			}
		}
		if ws != "" {
			if owner, name, err := bsq.ResolveGitHubRepo(ws); err == nil {
				repo := owner + "/" + name
				if isActive {
					return repo, ws
				}
				if fallbackRepo == "" {
					fallbackRepo = repo
					fallbackWD = ws
				}
			} else if isActive && fallbackWD == "" {
				fallbackWD = ws
			} else if fallbackWD == "" {
				fallbackWD = ws
			}
		}
	}
	return fallbackRepo, fallbackWD
}
