package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// StatsProvider supplies aggregated delivery, quality, and token metrics for
// GET /api/stats and GET /api/v1/stats.
type StatsProvider interface {
	Collect(ctx context.Context, opts bsq.StatsOptions) (bsq.StatsReport, error)
}

// DefaultStatsProvider delegates to bsq.CollectStats.
type DefaultStatsProvider struct{}

// Collect implements StatsProvider.
func (DefaultStatsProvider) Collect(ctx context.Context, opts bsq.StatsOptions) (bsq.StatsReport, error) {
	return bsq.CollectStats(ctx, opts, nil)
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

	report, err := s.stats.Collect(r.Context(), bsq.StatsOptions{
		Scope:   scope,
		Project: project,
		Repo:    repo,
		Workdir: workdir,
		Since:   rawSince,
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
