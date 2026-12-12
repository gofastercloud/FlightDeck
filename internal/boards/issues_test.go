package boards

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSortIssues_DeterministicPriorityLifecycleNumber(t *testing.T) {
	items := []gh.IssueItem{
		{Number: 90, Title: "Unlabelled other", Labels: []gh.IssueLabel{{Name: "roadmap"}}},
		{Number: 50, Title: "P2 ready", Labels: []gh.IssueLabel{{Name: "p2"}, {Name: "ready"}}},
		{Number: 40, Title: "P1 dispatched", Labels: []gh.IssueLabel{{Name: "P1"}, {Name: "DISPATCHED"}}},
		{Number: 30, Title: "P1 blocked", Labels: []gh.IssueLabel{{Name: "p1"}, {Name: "Blocked"}}},
		{Number: 20, Title: "P0 ready", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "ready"}}},
		{Number: 15, Title: "P0 blocked high", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "blocked"}}},
		{Number: 10, Title: "P0 blocked low", Labels: []gh.IssueLabel{{Name: "p0"}, {Name: "blocked"}}},
		{Number: 60, Title: "Unlabelled blocked", Labels: []gh.IssueLabel{{Name: "blocked"}}},
		{Number: 45, Title: "P1 other", Labels: []gh.IssueLabel{{Name: "P1"}}},
		{Number: 25, Title: "P0 dispatched", Labels: []gh.IssueLabel{{Name: "P0"}, {Name: "dispatched"}}},
	}

	SortIssues(items)

	gotNumbers := make([]int, len(items))
	for i, it := range items {
		gotNumbers[i] = it.Number
	}
	wantNumbers := []int{10, 15, 25, 20, 30, 40, 45, 50, 60, 90}
	if !slices.Equal(gotNumbers, wantNumbers) {
		t.Fatalf("SortIssues order = %v, want %v", gotNumbers, wantNumbers)
	}
}

func TestIssueLabelParsingAndJSON(t *testing.T) {
	raw := `[
		{
			"number": 12,
			"title": "Build issues pane",
			"url": "https://github.com/gofastercloud/bordersquirrel/issues/12",
			"labels": [{"name": "p0"}, {"name": "Dispatched"}, {"name": "mod:FlightDeck"}],
			"milestone": {"title": "v0.5.0"},
			"state": "OPEN",
			"updatedAt": "2026-12-10T05:00:00Z"
		},
		{
			"number": 13,
			"title": "No milestone or labels",
			"url": "https://github.com/gofastercloud/bordersquirrel/issues/13",
			"labels": [],
			"milestone": null,
			"state": "OPEN",
			"updatedAt": "2026-12-10T04:00:00Z"
		}
	]`
	var items []gh.IssueItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if got := IssuePriorityLabel(items[0]); got != "P0" {
		t.Errorf("IssuePriorityLabel(items[0]) = %q, want P0", got)
	}
	if got := IssueLifecycleLabel(items[0]); got != "dispatched" {
		t.Errorf("IssueLifecycleLabel(items[0]) = %q, want dispatched", got)
	}
	if items[0].Milestone == nil || items[0].Milestone.Title != "v0.5.0" {
		t.Errorf("unexpected milestone: %+v", items[0].Milestone)
	}
	if got := IssuePriorityLabel(items[1]); got != "" {
		t.Errorf("IssuePriorityLabel(items[1]) = %q, want empty", got)
	}
	if got := IssueLifecycleLabel(items[1]); got != "" {
		t.Errorf("IssueLifecycleLabel(items[1]) = %q, want empty", got)
	}
}

func TestRenderIssuesBoardWithWidth_ANSIClippingAndOSC8(t *testing.T) {
	now := time.Date(2026, 12, 10, 5, 30, 0, 0, time.UTC)
	results := []RepoIssues{
		{
			Repo: "gofastercloud/bordersquirrel-VeryLongRepositoryName-ForTestingWidthConstraints",
			Issues: []gh.IssueItem{
				{
					Number:    101,
					Title:     "Very long P0 blocked issue title that must truncate cleanly without wrapping across terminal columns",
					URL:       "https://github.com/gofastercloud/bordersquirrel/issues/101",
					Labels:    []gh.IssueLabel{{Name: "P0"}, {Name: "blocked"}},
					UpdatedAt: now.Add(-5 * time.Minute),
				},
				{
					Number:    102,
					Title:     "P1 dispatched issue with moderate title",
					URL:       "https://github.com/gofastercloud/bordersquirrel/issues/102",
					Labels:    []gh.IssueLabel{{Name: "P1"}, {Name: "dispatched"}},
					UpdatedAt: now.Add(-2 * time.Hour),
				},
				{
					Number:    103,
					Title:     "P2 ready issue",
					URL:       "https://github.com/gofastercloud/bordersquirrel/issues/103",
					Labels:    []gh.IssueLabel{{Name: "P2"}, {Name: "ready"}},
					UpdatedAt: now.Add(-48 * time.Hour),
				},
				{
					Number:    104,
					Title:     "Unlabelled backlog item",
					URL:       "https://github.com/gofastercloud/bordersquirrel/issues/104",
					UpdatedAt: now.Add(-10 * time.Second),
				},
			},
		},
	}

	for _, width := range []int{100, 80, 60, 45} {
		out := RenderIssuesBoardWithWidth(results, now, width)
		for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			plain := stripTerminalEscapesForTest(rawLine)
			if w := utf8.RuneCountInString(plain); w > width {
				t.Errorf("width=%d line %d exceeds width (got %d): %q", width, i+1, w, plain)
			}
		}
		if !strings.Contains(out, "\033]8;;https://github.com/gofastercloud/bordersquirrel/issues/101\033\\#101\033]8;;\033\\") {
			t.Errorf("width=%d missing OSC 8 hyperlink for #101", width)
		}
		if !strings.Contains(out, "OPEN ISSUES (4)") {
			t.Errorf("width=%d missing issue count header", width)
		}
	}

	_ = RenderIssuesBoard(results, now)
}

func TestRenderIssuesBoardWithWidth_GreenfieldAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 10, 5, 30, 0, 0, time.UTC)

	emptyOut := RenderIssuesBoardWithWidth(nil, now, 80)
	if !strings.Contains(emptyOut, "No repo configured") {
		t.Fatalf("expected greenfield no-repo message, got:\n%s", emptyOut)
	}

	errOut := RenderIssuesBoardWithWidth([]RepoIssues{
		{Repo: "org/a", Err: "gh: not a git repository"},
		{Repo: "org/b", Issues: nil},
	}, now, 80)
	if !strings.Contains(errOut, "Error:") || !strings.Contains(errOut, "No open issues.") {
		t.Fatalf("expected error and empty repo state, got:\n%s", errOut)
	}
}

func TestRunIssuesBoard_OnceAndGreenfieldReprobe(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	now := time.Now().UTC()

	t.Run("once renders single pass without alt screen", func(t *testing.T) {
		var buf bytes.Buffer
		RunIssuesBoard(
			[]string{"gofastercloud/bordersquirrel"},
			nil,
			time.Second,
			true,
			&buf,
			func(repo string) ([]gh.IssueItem, error) {
				return []gh.IssueItem{
					{
						Number:    7,
						Title:     "Single pass issue",
						URL:       "https://github.com/gofastercloud/bordersquirrel/issues/7",
						Labels:    []gh.IssueLabel{{Name: "P0"}, {Name: "ready"}},
						UpdatedAt: now,
					},
				}, nil
			},
		)
		out := buf.String()
		if strings.Contains(out, "\033[?1049h") {
			t.Fatal("--once must not enter alternate screen")
		}
		if !strings.Contains(out, "#7") || !strings.Contains(out, "P0") {
			t.Fatalf("unexpected --once output:\n%s", out)
		}
	})

	t.Run("greenfield re-probes when repos is empty", func(t *testing.T) {
		var buf bytes.Buffer
		probed := false
		RunIssuesBoard(
			nil,
			func() []string {
				probed = true
				return nil
			},
			time.Second,
			true,
			&buf,
			func(repo string) ([]gh.IssueItem, error) {
				return nil, errors.New("should not be called when no repo detected")
			},
		)
		if !probed {
			t.Fatal("expected detectRepos to be called when repos is empty")
		}
		if !strings.Contains(buf.String(), "No repo configured") {
			t.Fatalf("expected greenfield message, got:\n%s", buf.String())
		}
	})
}

func TestResolveIssuesRepos(t *testing.T) {
	detectCurrent := func(args []string) []string {
		if len(args) > 0 {
			return args
		}
		return []string{"org/master"}
	}
	detectProject := func(project string, explicit []string, _ fleet.FleetOptions) []string {
		out := append([]string{"org/api", "org/master", "org/web"}, explicit...)
		return out
	}

	t.Run("explicit repo overrides project", func(t *testing.T) {
		got := resolveIssuesReposWith("alpha", []string{"org/explicit"}, false, fleet.FleetOptions{}, detectCurrent, detectProject)
		if !slices.Equal(got, []string{"org/explicit"}) {
			t.Fatalf("got %v, want [org/explicit]", got)
		}
	})

	t.Run("PM project mode defaults to Master repo", func(t *testing.T) {
		got := resolveIssuesReposWith("alpha", nil, false, fleet.FleetOptions{}, detectCurrent, detectProject)
		if !slices.Equal(got, []string{"org/master"}) {
			t.Fatalf("got %v, want [org/master]", got)
		}
	})

	t.Run("PM project mode falls back to project repos when no current repo", func(t *testing.T) {
		noCurrent := func(args []string) []string { return args }
		got := resolveIssuesReposWith("alpha", nil, false, fleet.FleetOptions{}, noCurrent, detectProject)
		if !slices.Equal(got, []string{"org/api", "org/master", "org/web"}) {
			t.Fatalf("got %v, want project repos", got)
		}
	})

	t.Run("all-repos aggregates across project", func(t *testing.T) {
		got := resolveIssuesReposWith("alpha", nil, true, fleet.FleetOptions{}, detectCurrent, detectProject)
		if !slices.Equal(got, []string{"org/api", "org/master", "org/web"}) {
			t.Fatalf("got %v, want all project repos", got)
		}
	})

	t.Run("all-repos uses BSQ_PROJECT env when flag omitted", func(t *testing.T) {
		t.Setenv("BSQ_PROJECT", "alpha")
		got := resolveIssuesReposWith("", nil, true, fleet.FleetOptions{}, detectCurrent, detectProject)
		if !slices.Equal(got, []string{"org/api", "org/master", "org/web"}) {
			t.Fatalf("got %v, want all project repos from env", got)
		}
	})
}

func TestDefaultIssueFetcher_GHAppIntegration(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeyPair(t)
	cfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "github-app.pem"), pkcs1, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/88/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_issues_test",
				"expires_at": now.Add(time.Hour),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     92,
					"title":      "Issue via App",
					"html_url":   "https://github.com/org/repo/issues/92",
					"state":      "open",
					"updated_at": now,
				},
				{
					"number":       93,
					"title":        "PR filtered out",
					"html_url":     "https://github.com/org/repo/pull/93",
					"state":        "open",
					"pull_request": map[string]string{"url": "https://api.github.com/repos/org/repo/pulls/93"},
				},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	envContent := "BSQ_GH_APP_ID=77\nBSQ_GH_APP_INSTALLATION_ID=88\nBSQ_GH_APP_API_BASE_URL=" + srv.URL + "\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "github-app.env"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(bsq.EnvGHAppConfigDir, cfgDir)

	items, err := DefaultIssueFetcher("org/repo")
	if err != nil {
		t.Fatalf("DefaultIssueFetcher failed: %v", err)
	}
	if len(items) != 1 || items[0].Number != 92 || items[0].Title != "Issue via App" {
		t.Fatalf("unexpected issues: %+v", items)
	}
}

func TestRenderIssuesBoardWithWidth_MultiRepoAndDeduplication(t *testing.T) {
	now := time.Date(2026, 12, 10, 5, 30, 0, 0, time.UTC)

	t.Run("multi-repo formats repo#N and degrades gracefully on unreachable repo", func(t *testing.T) {
		results := []RepoIssues{
			{
				Repo: "gofastercloud/bordersquirrel",
				Issues: []gh.IssueItem{
					{
						Number:    187,
						Title:     "Per-repo issue sovereignty",
						URL:       "https://github.com/gofastercloud/bordersquirrel/issues/187",
						Labels:    []gh.IssueLabel{{Name: "P0"}, {Name: "ready"}},
						UpdatedAt: now.Add(-5 * time.Minute),
					},
					{
						Number:    187,
						Title:     "Duplicate should be deduplicated",
						URL:       "https://github.com/gofastercloud/bordersquirrel/issues/187",
						Labels:    []gh.IssueLabel{{Name: "P0"}},
						UpdatedAt: now.Add(-5 * time.Minute),
					},
				},
			},
			{
				Repo: "org/api",
				Issues: []gh.IssueItem{
					{
						Number:    42,
						Title:     "Private API task",
						URL:       "https://github.com/org/api/issues/42",
						Labels:    []gh.IssueLabel{{Name: "P1"}, {Name: "dispatched"}},
						UpdatedAt: now.Add(-1 * time.Hour),
					},
				},
			},
			{
				Repo: "org/offline",
				Err:  "gh: network unreachable",
			},
		}

		out := RenderIssuesBoardWithWidth(results, now, 100)
		plain := stripTerminalEscapesForTest(out)
		for _, want := range []string{
			"OPEN ISSUES (2)",
			"bordersquirrel#187",
			"api#42",
			"[org/offline]",
			"Error: gh: network unreachable",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("multi-repo issues board missing %q in:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "Duplicate should be deduplicated") {
			t.Errorf("expected duplicate issue #187 to be deduplicated:\n%s", plain)
		}
	})

	t.Run("RunIssuesBoard deduplicates duplicate repos", func(t *testing.T) {
		var buf bytes.Buffer
		var fetched []string
		RunIssuesBoard(
			[]string{"org/api", "org/api", "org/web"},
			nil,
			time.Second,
			true,
			&buf,
			func(repo string) ([]gh.IssueItem, error) {
				fetched = append(fetched, repo)
				return []gh.IssueItem{{Number: 1, Title: "Task in " + repo, UpdatedAt: now}}, nil
			},
		)
		if !slices.Equal(fetched, []string{"org/api", "org/web"}) {
			t.Fatalf("fetched = %v, want deduplicated [org/api org/web]", fetched)
		}
		plain := stripTerminalEscapesForTest(buf.String())
		if !strings.Contains(plain, "api#1") || !strings.Contains(plain, "web#1") {
			t.Fatalf("expected repo#N labels in output:\n%s", plain)
		}
	})

	t.Run("RenderIssuesBoardWithWidth surfaces rate-limit banner with cached issues", func(t *testing.T) {
		resetAt := time.Date(2026, 12, 11, 11, 15, 0, 0, time.Local)
		out := RenderIssuesBoardWithWidth([]RepoIssues{
			{
				Repo:             "gofastercloud/bordersquirrel",
				RateLimitResetAt: resetAt,
				Issues: []gh.IssueItem{
					{
						Number:    239,
						Title:     "Reduce GitHub REST polling pressure",
						URL:       "https://github.com/gofastercloud/bordersquirrel/issues/239",
						Labels:    []gh.IssueLabel{{Name: "P0"}, {Name: "dispatched"}},
						UpdatedAt: now.Add(-5 * time.Minute),
					},
				},
			},
		}, now, 100)
		plain := stripTerminalEscapesForTest(out)
		if !strings.Contains(plain, "rate-limited — resets 11:15") {
			t.Fatalf("expected rate-limit banner in issues board:\n%s", plain)
		}
		if !strings.Contains(plain, "#239") || !strings.Contains(plain, "OPEN ISSUES (1)") {
			t.Fatalf("expected cached issue #239 to remain visible:\n%s", plain)
		}
	})
}
