package report

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollectSummary_SingleRepo_SortingAndLimits(t *testing.T) {
	t.Setenv("FLIGHTDECK_PROJECT", "")
	t.Setenv("BSQ_PROJECT", "")
	t.Setenv("FLIGHTDECK_REPOS", "")
	t.Setenv("BSQ_REPOS", "")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	deps := SummaryDeps{
		Now: func() time.Time { return now },
		ResolveRepo: func(string) (string, error) {
			return "gofastercloud/bordersquirrel", nil
		},
		DiscoverFleet: func(opts fleet.FleetOptions) fleet.FleetReport {
			if !opts.LocalOnly {
				t.Fatalf("expected LocalOnly=true in single-repo mode")
			}
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{
						Host:         "local",
						Session:      "FD-bordersquirrel",
						Role:         "orchestrator",
						State:        "working",
						TotalWorkers: 2,
						Repos:        []string{"gofastercloud/bordersquirrel"},
					},
					{
						Host:         "local",
						Session:      "FD-other",
						Role:         "orchestrator",
						State:        "idle",
						TotalWorkers: 0,
						Repos:        []string{"gofastercloud/other"},
					},
				},
			}
		},
		FetchOpenPRs: func(context.Context, string) ([]gh.PRItem, error) {
			return []gh.PRItem{
				{Number: 150, Title: "WIP feature", URL: "https://example/pr/150", HeadRefName: "feat/wip", IsDraft: true, State: "OPEN"},
				{Number: 149, Title: "Ready PR", URL: "https://example/pr/149", HeadRefName: "feat/ready", State: "OPEN"},
			}, nil
		},
		FetchMergedPRs: func(context.Context, string, int) ([]gh.PRItem, error) {
			return []gh.PRItem{
				{Number: 145, Title: "Cut over URLs", State: "MERGED", MergedAt: now.Add(-1 * time.Hour)},
				{Number: 140, Title: "Older PR", State: "MERGED", MergedAt: now.Add(-10 * time.Hour)},
			}, nil
		},
		FetchOpenIssues: func(context.Context, string) ([]SummaryIssue, error) {
			return []SummaryIssue{
				{Number: 20, Title: "Dispatched task", Labels: []gh.IssueLabel{{Name: "dispatched"}, {Name: "P0"}}, Milestone: &gh.IssueMilestone{Title: "v0.10", Number: 2}},
				{Number: 30, Title: "Blocked task", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "blocked"}}},
				{Number: 31, Title: "Parked task", Labels: []gh.IssueLabel{{Name: "P1"}, {Name: "parked"}}},
				{Number: 32, Title: "On hold task", Labels: []gh.IssueLabel{{Name: "on-hold"}}},
				{Number: 33, Title: "Wontfix task", Labels: []gh.IssueLabel{{Name: "wontfix"}}},
				{Number: 10, Title: "P1 M2 unready", Labels: []gh.IssueLabel{{Name: "P1"}}, Milestone: &gh.IssueMilestone{Title: "v0.10", Number: 2}},
				{Number: 11, Title: "P1 M1 ready", Labels: []gh.IssueLabel{{Name: "P1"}, {Name: "ready"}}, Milestone: &gh.IssueMilestone{Title: "v0.9.2", Number: 1}},
				{Number: 12, Title: "P0 no milestone", Labels: []gh.IssueLabel{{Name: "P0"}}},
				{Number: 13, Title: "P0 M1 not ready", Labels: []gh.IssueLabel{{Name: "P0"}}, Milestone: &gh.IssueMilestone{Title: "v0.9.2", Number: 1}},
				{Number: 14, Title: "P0 M1 ready", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "ready"}}, Milestone: &gh.IssueMilestone{Title: "v0.9.2", Number: 1}},
			}, nil
		},
		FetchClosedIssues: func(context.Context, string, int) ([]SummaryIssue, error) {
			return []SummaryIssue{
				{Number: 100, Title: "Closed roadmap issue", State: "CLOSED", ClosedAt: now.Add(-2 * time.Hour)},
				{Number: 99, Title: "Closed wontfix", State: "CLOSED", Labels: []gh.IssueLabel{{Name: "wontfix"}}, ClosedAt: now.Add(-30 * time.Minute)},
			}, nil
		},
		FetchReleases: func(context.Context, string, int) ([]SummaryRelease, error) {
			return []SummaryRelease{
				{TagName: "v0.9.1", Name: "v0.9.1", PublishedAt: now.Add(-30 * time.Minute)},
				{TagName: "v0.9.2-draft", Name: "Draft", IsDraft: true, CreatedAt: now},
			}, nil
		},
	}

	report, err := CollectSummary(context.Background(), SummaryOptions{Limit: 3}, deps)
	if err != nil {
		t.Fatalf("CollectSummary: %v", err)
	}

	if report.Mode != "single-repo" {
		t.Fatalf("mode = %q, want single-repo", report.Mode)
	}
	if len(report.Repos) != 1 || report.Repos[0] != "gofastercloud/bordersquirrel" {
		t.Fatalf("repos = %v, want [gofastercloud/bordersquirrel]", report.Repos)
	}

	// Shipped: v0.9.1 (-30m), PR #145 (-1h), Issue #100 (-2h). Draft release & wontfix excluded, #140 trimmed by Limit=3.
	if len(report.Shipped) != 3 {
		t.Fatalf("shipped len = %d, want 3: %+v", len(report.Shipped), report.Shipped)
	}
	if report.Shipped[0].Kind != "release" || report.Shipped[0].Tag != "v0.9.1" {
		t.Fatalf("shipped[0] = %+v, want release v0.9.1", report.Shipped[0])
	}
	if report.Shipped[1].Kind != "pr" || report.Shipped[1].Number != 145 {
		t.Fatalf("shipped[1] = %+v, want pr #145", report.Shipped[1])
	}
	if report.Shipped[2].Kind != "issue" || report.Shipped[2].Number != 100 {
		t.Fatalf("shipped[2] = %+v, want issue #100", report.Shipped[2])
	}

	// InFlight: 1 dispatched issue (#20), 2 open PRs (#149, #150), 1 matching session (FD-bordersquirrel).
	if len(report.InFlight.Issues) != 1 || report.InFlight.Issues[0].Number != 20 {
		t.Fatalf("in_flight.issues = %+v, want [#20]", report.InFlight.Issues)
	}
	if len(report.InFlight.PRs) != 2 || report.InFlight.PRs[0].Number != 149 || report.InFlight.PRs[1].Number != 150 {
		t.Fatalf("in_flight.prs = %+v, want [#149 #150]", report.InFlight.PRs)
	}
	if len(report.InFlight.Sessions) != 1 || report.InFlight.Sessions[0].Session != "FD-bordersquirrel" {
		t.Fatalf("in_flight.sessions = %+v, want [FD-bordersquirrel]", report.InFlight.Sessions)
	}

	// UpNext (limit 3): #14 (P0, M1, ready), #13 (P0, M1, not ready), #12 (P0, no milestone).
	if len(report.UpNext) != 3 {
		t.Fatalf("up_next len = %d, want 3: %+v", len(report.UpNext), report.UpNext)
	}
	gotOrder := []int{report.UpNext[0].Number, report.UpNext[1].Number, report.UpNext[2].Number}
	wantOrder := []int{14, 13, 12}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("up_next order = %v, want %v", gotOrder, wantOrder)
		}
	}

	// Blocked: #30 (P0 blocked), #31 (P1 parked), #32 (on-hold), #33 (wontfix).
	if len(report.Blocked) != 4 {
		t.Fatalf("blocked len = %d, want 4: %+v", len(report.Blocked), report.Blocked)
	}
	if report.Blocked[0].Number != 30 || report.Blocked[1].Number != 31 {
		t.Fatalf("blocked order = %+v, want #30 then #31 first", report.Blocked)
	}

	text := FormatSummaryText(report)
	for _, want := range []string{
		"Summary: gofastercloud/bordersquirrel (single-repo)",
		"Shipped (last 3)",
		"[release] v0.9.1",
		"In Flight",
		"[issue] #20 Dispatched task",
		"[pr] #150 WIP feature (feat/wip, draft)",
		"[session] FD-bordersquirrel",
		"Up Next (next 3)",
		"[P0] #14 P0 M1 ready (v0.9.2, ready)",
		"Blocked (4)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("FormatSummaryText missing %q\n---\n%s", want, text)
		}
	}
}

func TestCollectSummary_ProjectMode_EnvAndPartialWarnings(t *testing.T) {
	t.Setenv("FLIGHTDECK_PROJECT", "")
	t.Setenv("BSQ_PROJECT", "")
	t.Setenv("FLIGHTDECK_REPOS", "")
	t.Setenv("BSQ_REPOS", "")
	dir := t.TempDir()
	envContent := "BSQ_PROJECT=alpha\nBSQ_REPOS=org/master\n"
	if err := os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte(envContent), 0o600); err != nil {
		t.Fatalf("write .bsq.env: %v", err)
	}

	var fetchedRepos []string
	deps := SummaryDeps{
		ResolveRepo: func(string) (string, error) {
			return "", errors.New("not a git repo")
		},
		DiscoverFleet: func(opts fleet.FleetOptions) fleet.FleetReport {
			if opts.Project != "alpha" {
				t.Fatalf("expected Project=alpha, got %q", opts.Project)
			}
			return fleet.FleetReport{
				Project: "alpha",
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "FD-PM-alpha", Role: "pm", State: "waiting", Project: "alpha", Repos: []string{"org/master"}},
					{Host: "pi-1", Session: "FD-worker", Role: "orchestrator", State: "working", TotalWorkers: 3, Project: "alpha", Repos: []string{"org/service-a"}},
				},
				UnreachableHosts: []fleet.UnreachableHost{
					{Host: "pi-2", Error: "ssh timeout"},
				},
			}
		},
		FetchOpenPRs: func(_ context.Context, repo string) ([]gh.PRItem, error) {
			fetchedRepos = append(fetchedRepos, repo)
			if repo == "org/service-a" {
				return nil, errors.New("rate limited")
			}
			return []gh.PRItem{{Number: 7, Title: "Master PR", State: "OPEN"}}, nil
		},
		FetchMergedPRs: func(context.Context, string, int) ([]gh.PRItem, error) { return nil, nil },
		FetchOpenIssues: func(_ context.Context, repo string) ([]SummaryIssue, error) {
			if repo == "org/service-a" {
				return []SummaryIssue{{Number: 5, Title: "Service A P0", Labels: []gh.IssueLabel{{Name: "P0"}}}}, nil
			}
			return []SummaryIssue{{Number: 2, Title: "Master P1", Labels: []gh.IssueLabel{{Name: "P1"}}}}, nil
		},
		FetchClosedIssues: func(context.Context, string, int) ([]SummaryIssue, error) { return nil, nil },
		FetchReleases:     func(context.Context, string, int) ([]SummaryRelease, error) { return nil, nil },
		Getenv:            func(string) string { return "" },
	}

	report, err := CollectSummary(context.Background(), SummaryOptions{Workdir: dir, Limit: 2}, deps)
	if err != nil {
		t.Fatalf("CollectSummary project mode: %v", err)
	}
	if report.Mode != "project" || report.Project != "alpha" {
		t.Fatalf("mode/project = %q/%q, want project/alpha", report.Mode, report.Project)
	}
	if len(report.Repos) != 2 || report.Repos[0] != "org/master" || report.Repos[1] != "org/service-a" {
		t.Fatalf("repos = %v, want [org/master org/service-a]", report.Repos)
	}
	if len(fetchedRepos) != 2 {
		t.Fatalf("fetchedRepos = %v, want 2 repos", fetchedRepos)
	}
	if len(report.Warnings) != 2 {
		t.Fatalf("warnings = %v, want 2 (unreachable host + partial PR fetch)", report.Warnings)
	}
	if len(report.InFlight.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want 2", report.InFlight.Sessions)
	}
	if len(report.UpNext) != 2 || report.UpNext[0].Repo != "org/service-a" {
		t.Fatalf("up_next = %+v, want org/service-a P0 first", report.UpNext)
	}
}

func TestCollectSummary_GHAppBackend(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeyPair(t)
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyPath, pkcs1, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_test_token",
				"expires_at": now.Add(time.Hour).Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "open":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     12,
					"title":      "Open GHApp PR",
					"html_url":   "https://github.com/acme/app/pull/12",
					"draft":      false,
					"state":      "open",
					"updated_at": now.Format(time.RFC3339),
					"head":       map[string]any{"ref": "feat/ghapp"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "closed":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     11,
					"title":      "Merged GHApp PR",
					"html_url":   "https://github.com/acme/app/pull/11",
					"state":      "closed",
					"merged_at":  now.Add(-15 * time.Minute).Format(time.RFC3339),
					"updated_at": now.Add(-15 * time.Minute).Format(time.RFC3339),
					"head":       map[string]any{"ref": "feat/merged"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues" && r.URL.Query().Get("state") == "open":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     5,
					"title":      "Next P0",
					"html_url":   "https://github.com/acme/app/issues/5",
					"state":      "open",
					"labels":     []map[string]any{{"name": "P0"}, {"name": "ready"}},
					"updated_at": now.Format(time.RFC3339),
				},
				{
					"number":       12,
					"title":        "PR filtered from issues",
					"pull_request": map[string]any{"url": "https://api.github.com/repos/acme/app/pulls/12"},
					"updated_at":   now.Format(time.RFC3339),
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues" && r.URL.Query().Get("state") == "closed":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"tag_name":     "v1.0.0",
					"name":         "v1.0.0",
					"html_url":     "https://github.com/acme/app/releases/tag/v1.0.0",
					"published_at": now.Add(-5 * time.Minute).Format(time.RFC3339),
					"created_at":   now.Add(-5 * time.Minute).Format(time.RFC3339),
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpHome := t.TempDir()
	envMap := map[string]string{
		"HOME":                        tmpHome,
		"XDG_CONFIG_HOME":             tmpHome,
		"BSQ_GH_APP_ID":               "12345",
		"BSQ_GH_APP_INSTALLATION_ID":  "42",
		"BSQ_GH_APP_PRIVATE_KEY_PATH": keyPath,
		"BSQ_GH_APP_API_BASE_URL":     srv.URL,
	}

	report, err := CollectSummary(context.Background(), SummaryOptions{
		Repo:  "acme/app",
		Limit: 3,
	}, SummaryDeps{
		Getenv:        func(k string) string { return envMap[k] },
		DiscoverFleet: func(fleet.FleetOptions) fleet.FleetReport { return fleet.FleetReport{} },
	})
	if err != nil {
		t.Fatalf("CollectSummary GHApp: %v", err)
	}
	if len(report.Warnings) > 0 {
		t.Fatalf("unexpected warnings: %v", report.Warnings)
	}
	if len(report.Shipped) != 2 || report.Shipped[0].Tag != "v1.0.0" || report.Shipped[1].Number != 11 {
		t.Fatalf("shipped = %+v, want [v1.0.0, PR #11]", report.Shipped)
	}
	if len(report.InFlight.PRs) != 1 || report.InFlight.PRs[0].Number != 12 {
		t.Fatalf("in_flight.prs = %+v, want [#12]", report.InFlight.PRs)
	}
	if len(report.UpNext) != 1 || report.UpNext[0].Number != 5 {
		t.Fatalf("up_next = %+v, want [#5]", report.UpNext)
	}
}

func TestCollectSummary_GHCLIFallback(t *testing.T) {
	binDir := t.TempDir()
	ghScript := `#!/bin/sh
set -eu
cmd="$1"
sub="$2"
shift 2
if [ "$cmd" = "pr" ] && [ "$sub" = "list" ]; then
  case "$*" in
    *"--state open"*)
      echo '[{"number":9,"title":"CLI Open PR","url":"https://github.com/acme/cli/pull/9","headRefName":"feat/cli","isDraft":false,"state":"OPEN","updatedAt":"2026-12-10T10:00:00Z"}]'
      ;;
    *"--state merged"*)
      echo '[{"number":8,"title":"CLI Merged PR","url":"https://github.com/acme/cli/pull/8","headRefName":"feat/done","isDraft":false,"state":"MERGED","updatedAt":"2026-12-10T09:00:00Z","mergedAt":"2026-12-10T09:00:00Z"}]'
      ;;
  esac
elif [ "$cmd" = "issue" ] && [ "$sub" = "list" ]; then
  case "$*" in
    *"--state open"*)
      echo '[{"number":3,"title":"CLI Backlog","url":"https://github.com/acme/cli/issues/3","labels":[{"name":"P1"}],"state":"OPEN","updatedAt":"2026-12-10T08:00:00Z"}]'
      ;;
    *"--state closed"*)
      echo '[]'
      ;;
  esac
elif [ "$cmd" = "release" ] && [ "$sub" = "list" ]; then
  echo '[{"tagName":"v0.1.0","name":"v0.1.0","publishedAt":"2026-12-10T07:00:00Z","createdAt":"2026-12-10T07:00:00Z","isDraft":false,"isPrerelease":false}]'
fi
`
	ghPath := filepath.Join(binDir, "gh")
	if err := os.WriteFile(ghPath, []byte(ghScript), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("XDG_CONFIG_HOME", tmpHome)
	t.Setenv("BSQ_GH_APP_ID", "")
	t.Setenv("FLIGHTDECK_GH_APP_ID", "")
	report, err := CollectSummary(context.Background(), SummaryOptions{
		Repo:  "acme/cli",
		Limit: 3,
	}, SummaryDeps{
		Getenv: func(k string) string {
			if k == "HOME" || k == "XDG_CONFIG_HOME" {
				return tmpHome
			}
			return ""
		},
		DiscoverFleet: func(fleet.FleetOptions) fleet.FleetReport { return fleet.FleetReport{} },
	})
	if err != nil {
		t.Fatalf("CollectSummary gh CLI fallback: %v", err)
	}
	if len(report.Warnings) > 0 {
		t.Fatalf("unexpected warnings: %v", report.Warnings)
	}
	if len(report.Shipped) != 2 || report.Shipped[0].Number != 8 || report.Shipped[1].Tag != "v0.1.0" {
		t.Fatalf("shipped = %+v, want [PR #8, v0.1.0]", report.Shipped)
	}
	if len(report.InFlight.PRs) != 1 || report.InFlight.PRs[0].Number != 9 {
		t.Fatalf("in_flight.prs = %+v, want [#9]", report.InFlight.PRs)
	}
	if len(report.UpNext) != 1 || report.UpNext[0].Number != 3 {
		t.Fatalf("up_next = %+v, want [#3]", report.UpNext)
	}
}

func TestCollectSummary_MultiRepoIssueSovereigntyFormatting(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	deps := SummaryDeps{
		Now: func() time.Time { return now },
		ResolveRepo: func(string) (string, error) {
			return "", errors.New("no single master repo")
		},
		DiscoverFleet: func(opts fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Project: "alpha",
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "FD-api", Role: "orchestrator", State: "working", Project: "alpha", Repos: []string{"org/api"}},
					{Host: "local", Session: "FD-web", Role: "orchestrator", State: "waiting", Project: "alpha", Repos: []string{"org/web"}},
				},
			}
		},
		FetchOpenPRs: func(_ context.Context, repo string) ([]gh.PRItem, error) {
			if repo == "org/api" {
				return []gh.PRItem{{Number: 15, Title: "API auth PR", State: "OPEN", HeadRefName: "feat/auth"}}, nil
			}
			return nil, nil
		},
		FetchMergedPRs: func(_ context.Context, repo string, _ int) ([]gh.PRItem, error) {
			if repo == "org/web" {
				return []gh.PRItem{{Number: 21, Title: "Web UI PR", State: "MERGED", MergedAt: now.Add(-1 * time.Hour)}}, nil
			}
			return nil, nil
		},
		FetchOpenIssues: func(_ context.Context, repo string) ([]SummaryIssue, error) {
			if repo == "org/api" {
				return []SummaryIssue{
					{Number: 11, Title: "API dispatched", Labels: []gh.IssueLabel{{Name: "dispatched"}}},
					{Number: 12, Title: "API next", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "ready"}}},
				}, nil
			}
			return []SummaryIssue{
				{Number: 22, Title: "Web blocked", Labels: []gh.IssueLabel{{Name: "P1"}, {Name: "blocked"}}},
			}, nil
		},
		FetchClosedIssues: func(_ context.Context, repo string, _ int) ([]SummaryIssue, error) {
			if repo == "org/api" {
				return []SummaryIssue{{Number: 10, Title: "API shipped issue", State: "CLOSED", ClosedAt: now.Add(-2 * time.Hour)}}, nil
			}
			return nil, nil
		},
		FetchReleases: func(context.Context, string, int) ([]SummaryRelease, error) { return nil, nil },
		Getenv:        func(string) string { return "" },
	}

	report, err := CollectSummary(context.Background(), SummaryOptions{Project: "alpha", Workdir: dir, Limit: 5}, deps)
	if err != nil {
		t.Fatalf("CollectSummary: %v", err)
	}
	if len(report.Repos) != 2 || report.Repos[0] != "org/api" || report.Repos[1] != "org/web" {
		t.Fatalf("Repos = %v, want [org/api org/web]", report.Repos)
	}

	text := FormatSummaryText(report)
	for _, want := range []string{
		"Summary: project alpha (2 repos)",
		"[pr] web#21 Web UI PR",
		"[issue] api#10 API shipped issue",
		"[issue] api#11 API dispatched",
		"[pr] api#15 API auth PR",
		"[P0] api#12 API next",
		"[P1] web#22 Web blocked",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("FormatSummaryText missing %q in:\n%s", want, text)
		}
	}
}

func TestCollectSummary_ProjectEmptyReposNonNilJSON(t *testing.T) {
	dir := t.TempDir()
	report, err := CollectSummary(context.Background(), SummaryOptions{Project: "emptyproj", Workdir: dir}, SummaryDeps{
		ResolveRepo:   func(string) (string, error) { return "", errors.New("no repo") },
		DiscoverFleet: func(fleet.FleetOptions) fleet.FleetReport { return fleet.FleetReport{Project: "emptyproj"} },
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("CollectSummary: %v", err)
	}
	if report.Repos == nil || len(report.Repos) != 0 {
		t.Fatalf("Repos = %#v, want non-nil empty slice", report.Repos)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"repos":[]`) {
		t.Fatalf("expected \"repos\":[] in JSON, got %s", raw)
	}
}
