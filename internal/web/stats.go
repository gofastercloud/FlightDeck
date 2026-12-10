package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

// StatsProvider supplies aggregated delivery, quality, and token metrics for
// GET /api/stats and GET /api/v1/stats.
type StatsProvider interface {
	Collect(ctx context.Context, opts flightdeck.StatsOptions) (flightdeck.StatsReport, error)
}

// DefaultStatsProvider delegates to flightdeck.CollectStats.
type DefaultStatsProvider struct{}

// Collect implements StatsProvider.
func (DefaultStatsProvider) Collect(ctx context.Context, opts flightdeck.StatsOptions) (flightdeck.StatsReport, error) {
	return flightdeck.CollectStats(ctx, opts, nil)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	rawScope := strings.TrimSpace(q.Get("scope"))
	if rawScope == "" {
		rawScope = string(flightdeck.StatsScopeRepo)
	}
	scope, err := flightdeck.ParseStatsScope(rawScope)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid scope: %v", err))
		return
	}

	rawSince := strings.TrimSpace(q.Get("since"))
	if rawSince == "" {
		rawSince = "7d"
	}
	if _, _, err := flightdeck.ParseStatsSince(rawSince, time.Now().UTC()); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid since: %v", err))
		return
	}

	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		project = s.cfg.Project
	}
	repo := strings.TrimSpace(q.Get("repo"))

	report, err := s.stats.Collect(r.Context(), flightdeck.StatsOptions{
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
