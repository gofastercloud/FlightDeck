package web

import (
	"context"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/report"
)

// StatsProvider supplies aggregated delivery, quality, and token metrics for
// GET /api/stats and GET /api/v1/stats.
type StatsProvider interface {
	Collect(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error)
}

type cachedWebStatsEntry struct {
	fetchedAt time.Time
	report    report.StatsReport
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

func webStatsCacheKey(opts report.StatsOptions) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s",
		strings.ToLower(strings.TrimSpace(string(opts.Scope))),
		strings.TrimSpace(opts.Project),
		strings.ToLower(strings.TrimSpace(opts.Repo)),
		strings.TrimSpace(opts.Workdir),
		strings.ToLower(strings.TrimSpace(opts.Since)),
	)
}

func cloneStatsReport(r report.StatsReport) report.StatsReport {
	out := r
	if r.Repos != nil {
		out.Repos = append([]string(nil), r.Repos...)
	}
	if r.Warnings != nil {
		out.Warnings = append([]string(nil), r.Warnings...)
	}
	if r.Rollups != nil {
		out.Rollups = make([]report.StatsRollupRow, len(r.Rollups))
		copy(out.Rollups, r.Rollups)
		for i := range out.Rollups {
			if r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics != nil {
				m := make(map[string]report.ToolDiagCount, len(r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics))
				for k, v := range r.Rollups[i].Metrics.CodeQuality.ToolDiagnostics {
					m[k] = v
				}
				out.Rollups[i].Metrics.CodeQuality.ToolDiagnostics = m
			}
		}
	}
	if r.Totals.CodeQuality.ToolDiagnostics != nil {
		m := make(map[string]report.ToolDiagCount, len(r.Totals.CodeQuality.ToolDiagnostics))
		for k, v := range r.Totals.CodeQuality.ToolDiagnostics {
			m[k] = v
		}
		out.Totals.CodeQuality.ToolDiagnostics = m
	}
	return out
}

// DefaultStatsProvider delegates to report.CollectStats with a short-TTL
// in-memory response cache so warm /api/stats requests return in <1ms.
type DefaultStatsProvider struct {
	cache   *statsReportCache
	ttl     time.Duration
	now     func() time.Time
	collect func(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error)
}

// Collect implements StatsProvider.
func (p DefaultStatsProvider) Collect(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error) {
	cache := p.cache
	if cache == nil {
		cache = defaultWebStatsCache
	}
	ttl := p.ttl
	if ttl <= 0 {
		ttl = report.DefaultStatsRollupTTL
	}
	nowFn := p.now
	if nowFn == nil {
		nowFn = time.Now
	}
	collectFn := p.collect
	if collectFn == nil {
		collectFn = func(c context.Context, o report.StatsOptions) (report.StatsReport, error) {
			return report.CollectStats(c, o, nil)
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

	rep, err := collectFn(ctx, opts)
	if err != nil {
		return report.StatsReport{}, err
	}

	cache.mu.Lock()
	cache.entries[key] = cachedWebStatsEntry{
		fetchedAt: nowFn(),
		report:    cloneStatsReport(rep),
	}
	cache.mu.Unlock()

	return rep, nil
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	rawScope := strings.TrimSpace(q.Get("scope"))
	if rawScope == "" {
		rawScope = string(report.StatsScopeRepo)
	}
	scope, err := report.ParseStatsScope(rawScope)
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
	if _, _, err := report.ParseStatsSince(rawSince, time.Now().UTC()); err != nil {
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

	if scope == report.StatsScopeProject && project == "" && s.fleet != nil {
		rep := s.fleet.Discover(r.Context(), "")
		project = autoDetectFleetProject(rep)
		fleetWarnings = collectFleetUnreachableWarnings(rep)
	}
	if scope == report.StatsScopeRepo && repo == "" && s.fleet != nil {
		if _, _, err := bsq.ResolveGitHubRepo("."); err != nil {
			rep := s.fleet.Discover(r.Context(), project)
			fleetWarnings = append(fleetWarnings, collectFleetUnreachableWarnings(rep)...)
			if project == "" {
				project = autoDetectFleetProject(rep)
			}
			if project != "" && strings.TrimSpace(q.Get("scope")) == "" {
				scope = report.StatsScopeProject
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

	if scope == report.StatsScopeProject && project == "" {
		scope = report.StatsScopeRepo
		fleetWarnings = append(fleetWarnings, "No active project detected; showing local repository telemetry.")
	}

	noCache := strings.TrimSpace(q.Get("nocache")) == "1" || strings.TrimSpace(q.Get("no_cache")) == "1"

	report, err := s.stats.Collect(r.Context(), report.StatsOptions{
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

func autoDetectFleetProject(rep fleet.FleetReport) string {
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

func collectFleetUnreachableWarnings(rep fleet.FleetReport) []string {
	if len(rep.UnreachableHosts) == 0 {
		return nil
	}
	out := make([]string, 0, len(rep.UnreachableHosts))
	for _, uh := range rep.UnreachableHosts {
		out = append(out, fmt.Sprintf("fleet host %s unreachable: %s", uh.Host, uh.Error))
	}
	return out
}

func autoDetectFleetRepo(rep fleet.FleetReport) string {
	repo, _ := autoDetectFleetRepoAndWorkdir(rep)
	return repo
}

func autoDetectFleetRepoAndWorkdir(rep fleet.FleetReport) (string, string) {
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
