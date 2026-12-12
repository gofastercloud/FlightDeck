package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/report"
)

type stubSummaryProvider struct {
	lastOpts report.SummaryOptions
	calls    int
	report   report.SummaryReport
	err      error
}

func (s *stubSummaryProvider) Collect(_ context.Context, opts report.SummaryOptions) (report.SummaryReport, error) {
	s.calls++
	s.lastOpts = opts
	if s.err != nil {
		return report.SummaryReport{}, s.err
	}
	return s.report, nil
}

func sampleSummaryReport() report.SummaryReport {
	return report.SummaryReport{
		Mode:        "project",
		Project:     "acorns",
		Repos:       []string{"gofastercloud/bordersquirrel"},
		Limit:       10,
		GeneratedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Shipped: []report.SummaryShippedItem{
			{
				Kind:      "pr",
				Repo:      "gofastercloud/bordersquirrel",
				Number:    190,
				Title:     "docs(architecture): self-dogfood",
				URL:       "https://github.com/gofastercloud/bordersquirrel/pull/190",
				Timestamp: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
			},
		},
		InFlight: report.SummaryInFlight{
			Issues: []report.SummaryInFlightIssue{
				{
					Repo:      "gofastercloud/bordersquirrel",
					Number:    181,
					Title:     "PWA Experience",
					Milestone: "M12",
				},
			},
			PRs: []report.SummaryInFlightPR{
				{
					Repo:    "gofastercloud/bordersquirrel",
					Number:  191,
					Title:   "feat(web): pwa",
					HeadRef: "feat/m12-pwa-experience",
				},
			},
			Sessions: []report.SummarySession{
				{
					Session: "BS-App",
					Host:    "local",
					Role:    "orchestrator",
					State:   "working",
					Workers: 2,
					Project: "acorns",
				},
			},
		},
		UpNext: []report.SummaryUpNextItem{
			{
				Repo:      "gofastercloud/bordersquirrel",
				Number:    182,
				Title:     "Next milestone item",
				Priority:  "P1",
				Milestone: "M13",
				Ready:     true,
			},
		},
	}
}

func TestSummaryEndpointsDefaultsAndBothRoutes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/api/summary", "/api/v1/summary"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			stub := &stubSummaryProvider{report: sampleSummaryReport()}
			srv := NewServer(Config{Project: "acorns"}, ServerDependencies{Summary: stub})

			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status = %d, want 200 (%s)", path, rec.Code, rec.Body.String())
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("GET %s: Cache-Control = %q, want no-store", path, cc)
			}
			if stub.calls != 1 {
				t.Fatalf("GET %s: Collect calls = %d, want 1", path, stub.calls)
			}
			if stub.lastOpts.Limit != 10 {
				t.Errorf("GET %s: Limit = %d, want 10", path, stub.lastOpts.Limit)
			}
			if stub.lastOpts.Project != "acorns" {
				t.Errorf("GET %s: Project = %q, want acorns", path, stub.lastOpts.Project)
			}

			var got SummaryResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("GET %s: invalid JSON: %v", path, err)
			}
			if len(got.Shipped) != 1 || got.Shipped[0].Number != 190 {
				t.Errorf("GET %s: unexpected Shipped = %+v", path, got.Shipped)
			}
			if !strings.Contains(got.Markdown, "### Shipped") || !strings.Contains(got.Markdown, "### In Flight") || !strings.Contains(got.Markdown, "### Up Next") {
				t.Errorf("GET %s: Markdown missing expected sections:\n%s", path, got.Markdown)
			}
			if !strings.Contains(got.Text, "Shipped") || !strings.Contains(got.Text, "In Flight") {
				t.Errorf("GET %s: Text missing expected sections:\n%s", path, got.Text)
			}
		})
	}
}

func TestSummaryEndpointsExplicitAndInvalidParams(t *testing.T) {
	t.Parallel()

	t.Run("explicit_params", func(t *testing.T) {
		t.Parallel()
		stub := &stubSummaryProvider{report: sampleSummaryReport()}
		srv := NewServer(Config{Project: "default-proj"}, ServerDependencies{Summary: stub})

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/summary?limit=25&project=override&repo=gofastercloud/bordersquirrel", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		if stub.lastOpts.Limit != 25 || stub.lastOpts.Project != "override" || stub.lastOpts.Repo != "gofastercloud/bordersquirrel" {
			t.Errorf("unexpected opts: %+v", stub.lastOpts)
		}
	})

	t.Run("invalid_limit", func(t *testing.T) {
		t.Parallel()
		stub := &stubSummaryProvider{report: sampleSummaryReport()}
		srv := NewServer(Config{}, ServerDependencies{Summary: stub})

		for _, q := range []string{"?limit=0", "?limit=-3", "?limit=51", "?limit=abc"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/summary"+q, nil))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("GET /api/summary%s: status = %d, want 400", q, rec.Code)
			}
		}
		if stub.calls != 0 {
			t.Errorf("Collect called %d times on invalid input, want 0", stub.calls)
		}
	})

	t.Run("auth_and_error_non_leak", func(t *testing.T) {
		t.Parallel()
		stub := &stubSummaryProvider{err: errors.New("secret-token-xyz")}
		srv := NewServer(Config{}, ServerDependencies{Summary: stub})

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/summary", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret-token-xyz") {
			t.Errorf("leaked internal error in body: %q", rec.Body.String())
		}

		srvAuth := NewServer(Config{}, ServerDependencies{
			Summary:       stub,
			Authenticator: rejectAuthenticator{},
		})
		recAuth := httptest.NewRecorder()
		srvAuth.Handler().ServeHTTP(recAuth, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/summary", nil))
		if recAuth.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated status = %d, want 401", recAuth.Code)
		}
	})
}
