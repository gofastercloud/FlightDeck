package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/report"
)

const (
	defaultWebSummaryLimit = 10
	maxWebSummaryLimit     = 50
)

// SummaryProvider supplies executive status summaries for GET /api/summary and
// GET /api/v1/summary.
type SummaryProvider interface {
	Collect(ctx context.Context, opts report.SummaryOptions) (report.SummaryReport, error)
}

// DefaultSummaryProvider delegates to report.CollectSummary.
type DefaultSummaryProvider struct{}

// Collect implements SummaryProvider.
func (DefaultSummaryProvider) Collect(ctx context.Context, opts report.SummaryOptions) (report.SummaryReport, error) {
	return report.CollectSummary(ctx, opts, report.SummaryDeps{})
}

// SummaryResponse extends report.SummaryReport with ready-to-paste plain text and
// Markdown renderings for the PWA one-tap status update generator.
type SummaryResponse struct {
	report.SummaryReport
	Text     string `json:"text"`
	Markdown string `json:"markdown"`
}

func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	limit := defaultWebSummaryLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > maxWebSummaryLimit {
			writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid limit %q: must be between 1 and %d", rawLimit, maxWebSummaryLimit))
			return
		}
		limit = parsed
	}

	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		project = s.cfg.Project
	}
	repo := strings.TrimSpace(q.Get("repo"))
	if project == "" && repo == "" && s.fleet != nil {
		if _, _, err := bsq.ResolveGitHubRepo("."); err != nil {
			rep := s.fleet.Discover(r.Context(), "")
			if p := autoDetectFleetProject(rep); p != "" {
				project = p
			} else if discoveredRepo := autoDetectFleetRepo(rep); discoveredRepo != "" {
				repo = discoveredRepo
			}
		}
	}

	rep, err := s.summary.Collect(r.Context(), report.SummaryOptions{
		Limit:   limit,
		Project: project,
		Repo:    repo,
	})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "failed to collect summary")
		return
	}

	resp := SummaryResponse{
		SummaryReport: rep,
		Text:          report.FormatSummaryText(rep),
		Markdown:      formatSummaryMarkdown(rep),
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func formatSummaryMarkdown(report report.SummaryReport) string {
	var b strings.Builder

	multiRepo := report.Mode == "project" || len(report.Repos) > 1
	if report.Mode == "project" && report.Project != "" {
		fmt.Fprintf(&b, "## Status Update — %s (%d repos)\n", report.Project, len(report.Repos))
	} else if len(report.Repos) == 1 {
		fmt.Fprintf(&b, "## Status Update — %s\n", report.Repos[0])
	} else {
		b.WriteString("## Status Update\n")
	}

	fmt.Fprintf(&b, "\n### Shipped (last %d)\n", report.Limit)
	if len(report.Shipped) == 0 {
		b.WriteString("- _(none)_\n")
	} else {
		for _, item := range report.Shipped {
			ref := item.Tag
			if item.Kind != "release" {
				ref = fmt.Sprintf("#%d", item.Number)
			}
			var meta []string
			if multiRepo && item.Repo != "" {
				meta = append(meta, item.Repo)
			}
			if !item.Timestamp.IsZero() {
				meta = append(meta, item.Timestamp.UTC().Format("2006-01-02"))
			}
			label := fmt.Sprintf("**%s** %s", ref, item.Title)
			if item.URL != "" {
				label = fmt.Sprintf("[%s](%s) %s", ref, item.URL, item.Title)
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "- `[%s]` %s _(%s)_\n", item.Kind, label, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "- `[%s]` %s\n", item.Kind, label)
			}
		}
	}

	b.WriteString("\n### In Flight\n")
	if len(report.InFlight.Issues) == 0 && len(report.InFlight.PRs) == 0 && len(report.InFlight.Sessions) == 0 {
		b.WriteString("- _(none)_\n")
	} else {
		for _, issue := range report.InFlight.Issues {
			ref := fmt.Sprintf("#%d", issue.Number)
			if issue.URL != "" {
				ref = fmt.Sprintf("[#%d](%s)", issue.Number, issue.URL)
			}
			var meta []string
			if multiRepo && issue.Repo != "" {
				meta = append(meta, issue.Repo)
			}
			if issue.Milestone != "" {
				meta = append(meta, issue.Milestone)
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "- Issue %s %s _(%s)_\n", ref, issue.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "- Issue %s %s\n", ref, issue.Title)
			}
		}
		for _, pr := range report.InFlight.PRs {
			ref := fmt.Sprintf("#%d", pr.Number)
			if pr.URL != "" {
				ref = fmt.Sprintf("[#%d](%s)", pr.Number, pr.URL)
			}
			var meta []string
			if multiRepo && pr.Repo != "" {
				meta = append(meta, pr.Repo)
			}
			if pr.Draft {
				meta = append(meta, "draft")
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "- PR %s %s _(%s)_\n", ref, pr.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "- PR %s %s\n", ref, pr.Title)
			}
		}
		for _, sess := range report.InFlight.Sessions {
			fmt.Fprintf(&b, "- Session `%s` (%s, %s, %d workers)\n", sess.Session, sess.Host, sess.State, sess.Workers)
		}
	}

	b.WriteString("\n### Up Next\n")
	if len(report.UpNext) == 0 {
		b.WriteString("- _(none)_\n")
	} else {
		for _, item := range report.UpNext {
			ref := fmt.Sprintf("#%d", item.Number)
			if item.URL != "" {
				ref = fmt.Sprintf("[#%d](%s)", item.Number, item.URL)
			}
			var meta []string
			if item.Priority != "" {
				meta = append(meta, item.Priority)
			}
			if multiRepo && item.Repo != "" {
				meta = append(meta, item.Repo)
			}
			if item.Milestone != "" {
				meta = append(meta, item.Milestone)
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "- %s %s _(%s)_\n", ref, item.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "- %s %s\n", ref, item.Title)
			}
		}
	}

	return b.String()
}
