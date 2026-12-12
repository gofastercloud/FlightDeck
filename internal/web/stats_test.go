package web

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/report"
)

type stubStatsProvider struct {
	lastOpts report.StatsOptions
	calls    int
	report   report.StatsReport
	err      error
}

func (s *stubStatsProvider) Collect(_ context.Context, opts report.StatsOptions) (report.StatsReport, error) {
	s.calls++
	s.lastOpts = opts
	if s.err != nil {
		return report.StatsReport{}, s.err
	}
	return s.report, nil
}

type rejectAuthenticator struct{}

func (rejectAuthenticator) Authenticate(_ *http.Request) (Principal, error) {
	return Principal{}, errors.New("denied")
}

func sampleStatsReport() report.StatsReport {
	return report.StatsReport{
		SchemaVersion: report.StatsSchemaVersion,
		Scope:         report.StatsScopeRepo,
		Window:        "7d",
		Project:       "acorns",
		Repos:         []string{"gofastercloud/bordersquirrel"},
		GeneratedAt:   time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Totals: report.StatsMetrics{
			Delivery: report.StatsDelivery{
				PRsOpened: 4,
				PRsMerged: 3,
				PRsClosed: 1,
				Additions: 420,
				Deletions: 120,
				NetLoC:    300,
				GrossLoC:  540,
			},
			Quality: report.StatsQuality{
				PRsEvaluated:          3,
				PRsRejected:           1,
				CriticRounds:          4,
				FirstPassApproved:     2,
				FirstPassApprovalRate: 66.7,
			},
			CodeQuality: report.StatsCodeQuality{
				ToolDiagnostics: map[string]report.ToolDiagCount{
					"go_vet": {Errors: 0, Warnings: 2},
				},
				TotalErrors:   0,
				TotalWarnings: 2,
				LintRuns:      4,
				LintPasses:    4,
				LintPassRate:  100,
				TestRuns:      4,
				TestPasses:    3,
				TestPassRate:  75,
			},
			Tokens: report.StatsTokens{
				InputTokens:       120000,
				CachedTokens:      90000,
				OutputTokens:      15000,
				CacheHitRate:      75,
				EstCostUSD:        1.25,
				TokensPerMergedPR: 45000,
				TokensPerKLoC:     250000,
			},
		},
		Rollups: []report.StatsRollupRow{
			{
				Key:   "gofastercloud/bordersquirrel",
				Label: "gofastercloud/bordersquirrel",
			},
		},
	}
}

func TestStatsEndpointsDefaultsAndBothRoutes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/api/v1/stats"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			stub := &stubStatsProvider{report: sampleStatsReport()}
			srv := NewServer(Config{Project: "acorns"}, ServerDependencies{Stats: stub})

			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status = %d, want %d (%s)", path, rec.Code, http.StatusOK, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("GET %s: Content-Type = %q, want application/json", path, ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("GET %s: Cache-Control = %q, want no-store", path, cc)
			}
			if stub.calls != 1 {
				t.Fatalf("GET %s: Collect calls = %d, want 1", path, stub.calls)
			}
			if stub.lastOpts.Scope != report.StatsScopeRepo {
				t.Errorf("GET %s: Scope = %q, want %q", path, stub.lastOpts.Scope, report.StatsScopeRepo)
			}
			if stub.lastOpts.Since != "7d" {
				t.Errorf("GET %s: Since = %q, want 7d", path, stub.lastOpts.Since)
			}
			if stub.lastOpts.Project != "acorns" {
				t.Errorf("GET %s: Project = %q, want acorns", path, stub.lastOpts.Project)
			}

			var got report.StatsReport
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("GET %s: invalid JSON: %v", path, err)
			}
			if got.Totals.Delivery.PRsMerged != 3 {
				t.Errorf("GET %s: PRsMerged = %d, want 3", path, got.Totals.Delivery.PRsMerged)
			}
		})
	}
}

func TestStatsEndpointsExplicitParams(t *testing.T) {
	t.Parallel()

	cases := []struct {
		query       string
		wantScope   report.StatsScope
		wantProject string
		wantRepo    string
		wantSince   string
	}{
		{
			query:       "?scope=project&project=override&since=24h",
			wantScope:   report.StatsScopeProject,
			wantProject: "override",
			wantSince:   "24h",
		},
		{
			query:       "?scope=user&since=30d",
			wantScope:   report.StatsScopeUser,
			wantProject: "default-proj",
			wantSince:   "30d",
		},
		{
			query:       "?scope=team&repo=gofastercloud/bordersquirrel&since=all",
			wantScope:   report.StatsScopeTeam,
			wantProject: "default-proj",
			wantRepo:    "gofastercloud/bordersquirrel",
			wantSince:   "all",
		},
	}

	for _, tc := range cases {
		stub := &stubStatsProvider{report: sampleStatsReport()}
		srv := NewServer(Config{Project: "default-proj"}, ServerDependencies{Stats: stub})

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/stats"+tc.query, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/stats%s: status = %d, want 200 (%s)", tc.query, rec.Code, rec.Body.String())
		}
		if stub.lastOpts.Scope != tc.wantScope {
			t.Errorf("%s: Scope = %q, want %q", tc.query, stub.lastOpts.Scope, tc.wantScope)
		}
		if stub.lastOpts.Project != tc.wantProject {
			t.Errorf("%s: Project = %q, want %q", tc.query, stub.lastOpts.Project, tc.wantProject)
		}
		if stub.lastOpts.Repo != tc.wantRepo {
			t.Errorf("%s: Repo = %q, want %q", tc.query, stub.lastOpts.Repo, tc.wantRepo)
		}
		if stub.lastOpts.Since != tc.wantSince {
			t.Errorf("%s: Since = %q, want %q", tc.query, stub.lastOpts.Since, tc.wantSince)
		}
	}
}

func TestStatsEndpointsInvalidParams(t *testing.T) {
	t.Parallel()

	stub := &stubStatsProvider{report: sampleStatsReport()}
	srv := NewServer(Config{}, ServerDependencies{Stats: stub})

	for _, path := range []string{
		"/api/v1/stats?scope=invalid",
		"/api/v1/stats?scope=org",
		"/api/v1/stats?since=notaduration",
		"/api/v1/stats?since=-5h",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s: status = %d, want 400", path, rec.Code)
		}
		if stub.calls != 0 {
			t.Errorf("GET %s: Collect called %d times on invalid input, want 0", path, stub.calls)
		}
		var payload map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["error"] == "" {
			t.Errorf("GET %s: expected JSON error payload, got %q", path, rec.Body.String())
		}
	}
}

func TestStatsEndpointsBasePathAuthMethodAndError(t *testing.T) {
	t.Parallel()

	t.Run("base_path", func(t *testing.T) {
		t.Parallel()
		stub := &stubStatsProvider{report: sampleStatsReport()}
		srv := NewServer(Config{BasePath: "/bsq"}, ServerDependencies{Stats: stub})

		for _, path := range []string{"/bsq/api/v1/stats"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
			if rec.Code != http.StatusOK {
				t.Errorf("GET %s: status = %d, want 200", path, rec.Code)
			}
		}
	})

	t.Run("auth_rejected", func(t *testing.T) {
		t.Parallel()
		stub := &stubStatsProvider{report: sampleStatsReport()}
		srv := NewServer(Config{}, ServerDependencies{
			Stats:         stub,
			Authenticator: rejectAuthenticator{},
		})

		for _, path := range []string{"/api/v1/stats"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("GET %s: status = %d, want 401", path, rec.Code)
			}
		}
		if stub.calls != 0 {
			t.Errorf("Collect called %d times when unauthenticated, want 0", stub.calls)
		}
	})

	t.Run("method_not_allowed", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(Config{}, ServerDependencies{Stats: &stubStatsProvider{}})

		for _, path := range []string{"/api/v1/stats"} {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, nil)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("POST %s: status = %d, want 405", path, rec.Code)
			}
		}
	})

	t.Run("provider_error_no_leak", func(t *testing.T) {
		t.Parallel()
		stub := &stubStatsProvider{err: errors.New("secret-token-123 internal failure")}
		srv := NewServer(Config{}, ServerDependencies{Stats: stub})

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/stats", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET /api/v1/stats: status = %d, want 500", rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "secret-token-123") {
			t.Errorf("GET /api/v1/stats: leaked internal error in body: %q", body)
		}
	})
}

type stubFleetForStats struct {
	report fleet.FleetReport
}

func (f stubFleetForStats) Discover(_ context.Context, _ string) fleet.FleetReport {
	return f.report
}

func TestStatsWindowAliasAndFleetProjectAutoDetect(t *testing.T) {
	t.Parallel()

	stub := &stubStatsProvider{report: sampleStatsReport()}
	fleet := stubFleetForStats{
		report: fleet.FleetReport{
			Sessions: []fleet.FleetSession{
				{Host: "local", Session: "BS-Idle", Project: "idle-proj", State: "idle"},
				{Host: "local", Session: "BS-Active", Project: "bordersquirrel", State: "working"},
			},
		},
	}
	srv := NewServer(Config{}, ServerDependencies{
		Stats: stub,
		Fleet: fleet,
	})

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/stats?scope=project&window=30d", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/stats: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if stub.lastOpts.Since != "30d" {
		t.Errorf("Since = %q, want 30d", stub.lastOpts.Since)
	}
	if stub.lastOpts.Project != "bordersquirrel" {
		t.Errorf("Project = %q, want bordersquirrel", stub.lastOpts.Project)
	}
}

func TestStatsDegraded403MissingAuthOfflineAndEmptyProject(t *testing.T) {
	t.Parallel()

	t.Run("project_scope_without_project_degrades_cleanly", func(t *testing.T) {
		t.Parallel()
		stub := &stubStatsProvider{report: sampleStatsReport()}
		fleet := stubFleetForStats{
			report: fleet.FleetReport{
				UnreachableHosts: []fleet.UnreachableHost{
					{Host: "hobby-pi", Error: "dial tcp: connection refused"},
				},
			},
		}
		srv := NewServer(Config{}, ServerDependencies{
			Stats: stub,
			Fleet: fleet,
		})

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/stats?scope=project&since=7d", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/stats?scope=project without project: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		if stub.lastOpts.Scope != report.StatsScopeRepo {
			t.Errorf("fallback Scope = %q, want repo", stub.lastOpts.Scope)
		}
		var got report.StatsReport
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		joined := strings.Join(got.Warnings, "\n")
		if !strings.Contains(joined, "hobby-pi") || !strings.Contains(joined, "No active project detected") {
			t.Errorf("expected offline host + project fallback warnings, got %v", got.Warnings)
		}
	})

	t.Run("github_403_and_missing_auth_preserve_local_telemetry", func(t *testing.T) {
		t.Parallel()
		ws := t.TempDir()
		// Use CollectStats directly with a 403 rate-limit FetchPRs error and an
		// unreachable host to verify the StatsProvider contract used by /api/v1/stats.
		for _, tc := range []struct {
			name string
			err  error
			want string
		}{
			{
				name: "rate_limit_403",
				err:  errors.New("github API /repos/gofastercloud/bordersquirrel/pulls failed (403): API rate limit exceeded"),
				want: "403",
			},
			{
				name: "missing_gh_auth",
				err:  errors.New("gh auth status: not logged into any GitHub hosts"),
				want: "not logged into any GitHub hosts",
			},
		} {
			rep, err := report.CollectStats(context.Background(), report.StatsOptions{
				Scope:   report.StatsScopeProject,
				Project: "bordersquirrel",
				Workdir: ws,
				Since:   "7d",
			}, &report.StatsDeps{
				ResolveRepo: func(string) (string, string, error) {
					return "gofastercloud", "bordersquirrel", nil
				},
				DiscoverFleet: func(fleet.FleetOptions) fleet.FleetReport {
					return fleet.FleetReport{
						Project: "bordersquirrel",
						Sessions: []fleet.FleetSession{
							{Host: "local", Session: "BS-bordersquirrel", Workspace: ws, Repos: []string{"gofastercloud/bordersquirrel"}},
						},
						UnreachableHosts: []fleet.UnreachableHost{
							{Host: "remote-pi", Error: "offline"},
						},
					}
				},
				FetchPRs: func(context.Context, string, *time.Time) ([]report.StatsPR, error) {
					return nil, tc.err
				},
			})
			if err != nil {
				t.Fatalf("%s: CollectStats returned error: %v", tc.name, err)
			}

			srv := NewServer(Config{Project: "bordersquirrel"}, ServerDependencies{
				Stats: &stubStatsProvider{report: rep},
			})
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/stats?scope=project&since=7d", nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want 200", tc.name, rec.Code)
			}
			var got report.StatsReport
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("%s: unmarshal: %v", tc.name, err)
			}
			joined := strings.Join(got.Warnings, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("%s: warnings %v missing %q", tc.name, got.Warnings, tc.want)
			}
			if !strings.Contains(joined, "remote-pi") {
				t.Errorf("%s: warnings %v missing offline host remote-pi", tc.name, got.Warnings)
			}
		}
	})
}

func TestStatsEndpointsDelegateNoCache(t *testing.T) {
	t.Parallel()

	var gotNoCache bool
	provider := DefaultStatsProvider{
		collect: func(_ context.Context, opts report.StatsOptions) (report.StatsReport, error) {
			gotNoCache = opts.NoCache
			rep := sampleStatsReport()
			rep.Window = opts.Since
			return rep, nil
		},
	}

	srv := NewServer(Config{BasePath: "/bsq", Project: "demo"}, ServerDependencies{Stats: provider})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/bsq/api/v1/stats?since=7d", nil))
	if rec.Code != http.StatusOK || gotNoCache {
		t.Fatalf("default request: status=%d gotNoCache=%v", rec.Code, gotNoCache)
	}

	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/bsq/api/v1/stats?since=7d&nocache=1", nil))
	if rec2.Code != http.StatusOK || !gotNoCache {
		t.Fatalf("nocache request: status=%d gotNoCache=%v", rec2.Code, gotNoCache)
	}
}
