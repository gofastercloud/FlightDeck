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
	if project == "" && scope == bsq.StatsScopeProject && s.fleet != nil {
		project = autoDetectFleetProject(s.fleet.Discover(r.Context(), ""))
	}
	if scope == bsq.StatsScopeRepo && repo == "" && s.fleet != nil {
		if _, _, err := bsq.ResolveGitHubRepo("."); err != nil {
			rep := s.fleet.Discover(r.Context(), project)
			if project == "" {
				project = autoDetectFleetProject(rep)
			}
			if project != "" && strings.TrimSpace(q.Get("scope")) == "" {
				scope = bsq.StatsScopeProject
			} else if discoveredRepo := autoDetectFleetRepo(rep); discoveredRepo != "" {
				repo = discoveredRepo
			}
		}
	}

	report, err := s.stats.Collect(r.Context(), bsq.StatsOptions{
		Scope:   scope,
		Project: project,
		Repo:    repo,
		Since:   rawSince,
	})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "failed to collect stats")
		return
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

func autoDetectFleetRepo(rep bsq.FleetReport) string {
	var fallback string
	for _, sess := range rep.Sessions {
		for _, r := range sess.Repos {
			trimmed := strings.TrimSpace(r)
			if trimmed == "" {
				continue
			}
			if sess.State != "idle" && sess.State != "" {
				return trimmed
			}
			if fallback == "" {
				fallback = trimmed
			}
		}
		if ws := strings.TrimSpace(sess.Workspace); ws != "" {
			if owner, name, err := bsq.ResolveGitHubRepo(ws); err == nil {
				repo := owner + "/" + name
				if sess.State != "idle" && sess.State != "" {
					return repo
				}
				if fallback == "" {
					fallback = repo
				}
			}
		}
	}
	return fallback
}
