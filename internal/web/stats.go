package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/report"
)

// StatsProvider supplies aggregated delivery, quality, and token metrics for
// GET /api/v1/stats.
type StatsProvider interface {
	Collect(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error)
}

// DefaultStatsProvider delegates directly to report.CollectStats (which owns
// the canonical rollup cache).
type DefaultStatsProvider struct {
	collect func(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error)
}

// Collect implements StatsProvider.
func (p DefaultStatsProvider) Collect(ctx context.Context, opts report.StatsOptions) (report.StatsReport, error) {
	if p.collect != nil {
		return p.collect(ctx, opts)
	}
	return report.CollectStats(ctx, opts, nil)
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

	rep, err := s.stats.Collect(r.Context(), report.StatsOptions{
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
		seen := make(map[string]bool, len(rep.Warnings))
		for _, w := range rep.Warnings {
			seen[w] = true
		}
		for _, fw := range fleetWarnings {
			if !seen[fw] {
				rep.Warnings = append(rep.Warnings, fw)
				seen[fw] = true
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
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
			} else if fallbackWD == "" {
				fallbackWD = ws
			}
		}
	}
	return fallbackRepo, fallbackWD
}
