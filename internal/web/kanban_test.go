package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

type stubKanbanFleet struct {
	report fleet.FleetReport
}

func (s stubKanbanFleet) Discover(_ context.Context, _ string) fleet.FleetReport {
	return s.report
}

type stubKanbanAgents struct {
	bySession map[string][]FleetAgentNode
}

func (s stubKanbanAgents) ScanAgents(_ context.Context, sess fleet.FleetSession) []FleetAgentNode {
	return s.bySession[sess.Session]
}

type stubKanbanLocal struct {
	versions map[string]string
}

func (s stubKanbanLocal) InstalledVersion(_ context.Context, workspace string) string {
	return s.versions[workspace]
}

type stubKanbanGH struct {
	issues   map[string][]gh.IssueItem
	openPRs  map[string][]gh.PRItem
	merged   map[string][]gh.PRItem
	releases map[string][]KanbanRelease
	err      error
}

func (s stubKanbanGH) ListOpenIssues(_ context.Context, owner, repo string) ([]gh.IssueItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.issues[owner+"/"+repo], nil
}

func (s stubKanbanGH) ListOpenPRs(_ context.Context, owner, repo string) ([]gh.PRItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.openPRs[owner+"/"+repo], nil
}

func (s stubKanbanGH) ListRecentMergedPRs(_ context.Context, owner, repo string, _ *time.Time) ([]gh.PRItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.merged[owner+"/"+repo], nil
}

func (s stubKanbanGH) ListReleases(_ context.Context, owner, repo string, _ int) ([]KanbanRelease, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.releases[owner+"/"+repo], nil
}

func TestKanbanBuildBoard_SixColumnsAndSessionFilter(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	relTime := now.Add(-2 * time.Hour)
	prov := &DefaultKanbanProvider{
		Now: func() time.Time { return now },
		Fleet: stubKanbanFleet{
			report: fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{
						Host:        "local",
						Session:     "alpha",
						Project:     "bsq",
						Role:        "cos",
						State:       "active",
						Workspace:   "/tmp/ws-alpha",
						Repos:       []string{"org/repo-a"},
						TestsStatus: "PASS",
					},
					{
						Host:        "local",
						Session:     "beta",
						Project:     "bsq",
						Role:        "cos",
						State:       "idle",
						Workspace:   "/tmp/ws-beta",
						Repos:       []string{"org/repo-b"},
						TestsStatus: "FAIL",
					},
				},
			},
		},
		Agents: stubKanbanAgents{
			bySession: map[string][]FleetAgentNode{
				"alpha": {
					{Name: "cto-1", Role: "cto", State: "working", Task: "Reviewing #296"},
					{Name: "b-296", Role: "builder", State: "working", Task: "Building Kanban"},
				},
				"beta": {
					{Name: "b-300", Role: "builder", State: "stalled", Stalled: true, Task: "Stalled task"},
				},
			},
		},
		Local: stubKanbanLocal{
			versions: map[string]string{
				"/tmp/ws-alpha": "v1.3.0",
				"/tmp/ws-beta":  "v2.0.0",
			},
		},
		GitHub: stubKanbanGH{
			releases: map[string][]KanbanRelease{
				"org/repo-a": {{TagName: "v1.4.0", Name: "v1.4.0", PublishedAt: relTime, HTMLURL: "https://github.com/org/repo-a/releases/tag/v1.4.0"}},
				"org/repo-b": {{TagName: "v2.0.0", Name: "v2.0.0", PublishedAt: relTime, HTMLURL: "https://github.com/org/repo-b/releases/tag/v2.0.0"}},
			},
			issues: map[string][]gh.IssueItem{
				"org/repo-a": {
					{Number: 101, Title: "Ready issue", Labels: []gh.IssueLabel{{Name: "ready"}}, URL: "https://github.com/org/repo-a/issues/101"},
					{Number: 102, Title: "Dispatched issue", Labels: []gh.IssueLabel{{Name: "dispatched"}}, URL: "https://github.com/org/repo-a/issues/102"},
				},
				"org/repo-b": {
					{Number: 201, Title: "Beta queued", Labels: []gh.IssueLabel{{Name: "ready"}}},
				},
			},
			openPRs: map[string][]gh.PRItem{
				"org/repo-a": {
					{
						Number:      360,
						Title:       "feat: kanban",
						HeadRefName: "feat/pwa-kanban-296",
						HeadRefOid:  "abcdef1234567",
						URL:         "https://github.com/org/repo-a/pull/360",
						Files:       []gh.PRFile{{Path: "kanban.go", Additions: 100, Deletions: 10}},
						StatusCheckRollup: []gh.PRStatusCheck{
							{Name: "go test", Status: "COMPLETED", Conclusion: "SUCCESS"},
						},
					},
				},
			},
			merged: map[string][]gh.PRItem{
				"org/repo-a": {
					{Number: 355, Title: "fix: earlier merge", MergedAt: now.Add(-30 * time.Minute), HeadRefName: "fix/earlier"},
				},
			},
		},
	}

	// All sessions aggregated.
	all := prov.BuildBoard(context.Background(), "bsq", "")
	if len(all.Sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(all.Sessions))
	}
	if all.Sessions[0].Parity != "behind" {
		t.Errorf("alpha parity = %q, want behind", all.Sessions[0].Parity)
	}
	if all.Sessions[1].Parity != "up_to_date" {
		t.Errorf("beta parity = %q, want up_to_date", all.Sessions[1].Parity)
	}
	if len(all.Columns) != 6 {
		t.Fatalf("columns len = %d, want 6", len(all.Columns))
	}
	wantOrder := []string{
		KanbanColCurrentVersion,
		KanbanColQueued,
		KanbanColInFlight,
		KanbanColInQA,
		KanbanColMerged,
		KanbanColReleased,
	}
	for i, id := range wantOrder {
		if all.Columns[i].ID != id {
			t.Errorf("col[%d].ID = %q, want %q", i, all.Columns[i].ID, id)
		}
	}
	// Check counts: current_version=2, queued=2, in_flight=4 (3 workers + 1 dispatched issue), in_qa=1, merged=1, released=2.
	wantCounts := []int{2, 2, 4, 1, 1, 2}
	for i, want := range wantCounts {
		if all.Columns[i].Count != want || len(all.Columns[i].Cards) != want {
			t.Errorf("col[%s] count=%d len=%d, want %d", all.Columns[i].ID, all.Columns[i].Count, len(all.Columns[i].Cards), want)
		}
	}
	qaCard := all.Columns[3].Cards[0]
	if qaCard.Status != "ci_passing" || qaCard.Ref != "PR #360" {
		t.Errorf("in_qa card = %+v, want ci_passing / PR #360", qaCard)
	}
	if qaCard.Details == nil || qaCard.Details.Additions != 100 || qaCard.Details.ChangedFiles != 1 {
		t.Errorf("in_qa details = %+v, want additions=100 changed_files=1", qaCard.Details)
	}

	// Filtered to session=alpha: sessions still has 2, columns only have alpha items.
	filtered := prov.BuildBoard(context.Background(), "bsq", "alpha")
	if len(filtered.Sessions) != 2 {
		t.Fatalf("filtered.Sessions len = %d, want 2", len(filtered.Sessions))
	}
	if filtered.SessionFilter != "alpha" {
		t.Errorf("SessionFilter = %q, want alpha", filtered.SessionFilter)
	}
	wantFiltered := []int{1, 1, 3, 1, 1, 1}
	for i, want := range wantFiltered {
		if filtered.Columns[i].Count != want {
			t.Errorf("filtered col[%s] count=%d, want %d", filtered.Columns[i].ID, filtered.Columns[i].Count, want)
		}
	}
}

func TestKanbanSemVerParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		installed string
		latest    string
		want      string
	}{
		{"v1.4.0", "v1.4.0", "up_to_date"},
		{"v1.3.9", "v1.4.0", "behind"},
		{"v1.5.0-rc1", "v1.4.0", "ahead"},
		{"", "v1.4.0", "unknown"},
		{"abc1234", "v1.4.0", "unknown"},
	}
	for _, tc := range cases {
		if got := compareSemVerParity(tc.installed, tc.latest); got != tc.want {
			t.Errorf("compareSemVerParity(%q, %q) = %q, want %q", tc.installed, tc.latest, got, tc.want)
		}
	}
}

func TestKanbanGracefulOfflineFallback(t *testing.T) {
	t.Parallel()
	prov := &DefaultKanbanProvider{
		Fleet: stubKanbanFleet{
			report: fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "offline-s", Repos: []string{"org/repo"}, Workspace: "/tmp/ws"},
				},
			},
		},
		Agents: stubKanbanAgents{},
		Local:  stubKanbanLocal{versions: map[string]string{"/tmp/ws": "v1.4.0"}},
		GitHub: stubKanbanGH{err: errors.New("network unreachable")},
	}
	resp := prov.BuildBoard(context.Background(), "", "")
	if len(resp.Columns) != 6 {
		t.Fatalf("columns len = %d, want 6", len(resp.Columns))
	}
	if resp.Columns[0].Count != 1 {
		t.Errorf("current_version count = %d, want 1", resp.Columns[0].Count)
	}
	if len(resp.Warnings) == 0 {
		t.Errorf("expected offline warnings, got none")
	}
}

func TestKanbanGitHubETagCacheReuse(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"rel-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"rel-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"v1.4.0","name":"v1.4.0"}]`))
	}))
	defer srv.Close()

	src := &DefaultGitHubKanbanSource{
		baseURL:       srv.URL,
		cache:         gh.NewGHCache(gh.GHCacheOptions{Dir: t.TempDir(), TTL: 60 * time.Second}),
		clients:       make(map[string]*gh.GHClient),
		tokenProvider: gh.StaticTokenProvider{Bearer: "test-token"},
	}

	rels1, err := src.ListReleases(context.Background(), "org", "repo", 5)
	if err != nil || len(rels1) != 1 || rels1[0].TagName != "v1.4.0" {
		t.Fatalf("first ListReleases = %+v, err=%v", rels1, err)
	}
	// Second call within TTL hits local cache with zero HTTP calls.
	rels2, err := src.ListReleases(context.Background(), "org", "repo", 5)
	if err != nil || len(rels2) != 1 {
		t.Fatalf("cached ListReleases = %+v, err=%v", rels2, err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("HTTP hits within TTL = %d, want 1", got)
	}

	// Force refresh sends If-None-Match and reuses cached body on 304 Not Modified.
	rels3, err := src.ListReleases(gh.WithGHForceRefresh(context.Background()), "org", "repo", 5)
	if err != nil || len(rels3) != 1 || rels3[0].TagName != "v1.4.0" {
		t.Fatalf("304 ListReleases = %+v, err=%v", rels3, err)
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("HTTP hits after force refresh = %d, want 2", got)
	}
}

func TestServerKanbanEndpoint(t *testing.T) {
	t.Parallel()

	prov := &DefaultKanbanProvider{
		Fleet: stubKanbanFleet{
			report: fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "s1", Repos: []string{"org/r1"}, State: "active"},
				},
			},
		},
		Agents: stubKanbanAgents{},
		Local:  stubKanbanLocal{},
		GitHub: stubKanbanGH{},
	}
	srv := NewServer(Config{}, ServerDependencies{Kanban: prov})

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/kanban?session=s1", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/kanban status = %d, want 200", rec.Code)
	}
	var body KanbanResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.SessionFilter != "s1" || len(body.Columns) != 6 || len(body.Sessions) != 1 {
		t.Errorf("unexpected response: %+v", body)
	}
}

func TestTruncateSummary_UTF8(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		body   string
		maxLen int
		want   string
	}{
		{
			name:   "within rune limit despite multi-byte runes",
			body:   "  héllo   🚀🎉  ",
			maxLen: 8,
			want:   "héllo 🚀🎉",
		},
		{
			name:   "truncates on rune boundary without splitting multi-byte UTF-8",
			body:   "🚀🎉🔥✨🌟🎯",
			maxLen: 4,
			want:   "🚀🎉🔥…",
		},
		{
			name:   "trims trailing space before ellipsis",
			body:   "alpha beta gamma",
			maxLen: 7,
			want:   "alpha…",
		},
		{
			name:   "non-positive maxLen returns normalised string",
			body:   "  one\n\ttwo  ",
			maxLen: 0,
			want:   "one two",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := truncateSummary(tc.body, tc.maxLen)
			if !utf8.ValidString(got) {
				t.Fatalf("truncateSummary(%q, %d) produced invalid UTF-8: %q", tc.body, tc.maxLen, got)
			}
			if got != tc.want {
				t.Errorf("truncateSummary(%q, %d) = %q, want %q", tc.body, tc.maxLen, got, tc.want)
			}
		})
	}
}
