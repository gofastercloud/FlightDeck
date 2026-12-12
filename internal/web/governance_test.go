package web

import (
	"context"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubFleetProvider struct {
	report fleet.FleetReport
}

func (s stubFleetProvider) Discover(_ context.Context, _ string) fleet.FleetReport {
	return s.report
}

func writeGovFixture(t *testing.T, root, relPath, content string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func TestGovernanceAPI_MultiRepoAndFilters(t *testing.T) {
	t.Parallel()

	repoA := t.TempDir()
	repoB := t.TempDir()

	writeGovFixture(t, repoA, "docs/decisions/adr/ADR-0001-std-lib.md", `---
id: ADR-0001
title: Pure Go stdlib server
status: accepted
date: 2026-11-01
owners: [platform]
tags: [go, web]
---

# Decision
Use net/http without external dependencies.
`)

	writeGovFixture(t, repoA, "docs/requirements/functional/FR-001-backfill.md", `---
id: FR-001
title: Inferred backfill requirement
status: proposed
date: 2026-11-02
source: backfill
inferred: true
confidence: high
evidence:
  - internal/cli/backfill_cmd.go
---

# Requirement
Wire bsq backfill into the CLI.
`)

	writeGovFixture(t, repoB, "docs/decisions/sdr/SDR-0002-confinement.md", `---
id: SDR-0002
title: Symlink path confinement
status: accepted
date: 2026-11-03
risk_level: high
threats: [path-traversal]
controls: [eval-symlinks]
---

# Security Decision
Resolve symlinks before reading governance docs.
`)

	writeGovFixture(t, repoB, "docs/requirements/non-functional/NFR-003-latency.md", `---
id: NFR-003
title: Fast inventory response
status: deprecated
date: 2026-11-04
---

# NFR
Keep response under 100ms.
`)

	fleet := stubFleetProvider{
		report: fleet.FleetReport{
			Project: "test-proj",
			Sessions: []fleet.FleetSession{
				{Host: "local", Session: "BS-alpha", Workspace: repoA, Repos: []string{"alpha"}},
				{Host: "local", Session: "BS-beta", Workspace: repoB, Repos: []string{"beta"}},
				{Host: "remote-pi", Session: "BS-remote", Workspace: "/srv/remote", Repos: []string{"remote"}},
			},
		},
	}

	srv := NewServer(Config{Project: "test-proj"}, ServerDependencies{
		Fleet: fleet,
	})

	// 1. Unfiltered inventory across both local repos.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/governance status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var inv GovernanceInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("unmarshal inventory: %v", err)
	}
	if len(inv.Docs) != 4 {
		t.Fatalf("got %d docs, want 4", len(inv.Docs))
	}
	if len(inv.Repos) != 2 || inv.Repos[0] != "alpha" || inv.Repos[1] != "beta" {
		t.Errorf("repos = %v, want [alpha beta]", inv.Repos)
	}
	if !inv.Facets.HasInferred {
		t.Errorf("expected HasInferred = true")
	}

	// 2. Filter by inferred=true and verify backfill metadata + confidence.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance?inferred=true", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/governance?inferred=true status = %d", rec.Code)
	}
	var infInv GovernanceInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &infInv); err != nil {
		t.Fatalf("unmarshal inferred inventory: %v", err)
	}
	if len(infInv.Docs) != 1 {
		t.Fatalf("got %d inferred docs, want 1", len(infInv.Docs))
	}
	if infInv.Docs[0].ID != "FR-001" || infInv.Docs[0].Repo != "alpha" || !infInv.Docs[0].Inferred || infInv.Docs[0].Confidence != "high" {
		t.Errorf("unexpected inferred doc: %+v", infInv.Docs[0])
	}
	// Facets should still expose all repos/types across the project.
	if len(infInv.Facets.Repos) != 2 || len(infInv.Facets.Types) != 4 {
		t.Errorf("facets collapsed under filter: %+v", infInv.Facets)
	}

	// 3. Filter by repo + type + status.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance?repo=beta&type=SDR&status=accepted", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered status = %d", rec.Code)
	}
	var filtInv GovernanceInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &filtInv); err != nil {
		t.Fatalf("unmarshal filtered inventory: %v", err)
	}
	if len(filtInv.Docs) != 1 || filtInv.Docs[0].ID != "SDR-0002" {
		t.Errorf("unexpected filtered docs: %+v", filtInv.Docs)
	}

	// 4. Invalid query parameters return 400.
	for _, badURL := range []string{"http://127.0.0.1/api/v1/governance?type=BOGUS", "http://127.0.0.1/api/v1/governance?inferred=maybe"} {
		req = httptest.NewRequest(http.MethodGet, badURL, nil)
		rec = httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s status = %d, want 400", badURL, rec.Code)
		}
	}
}

func TestGovernanceDocAPI_SecurityAndLimits(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("# Secret\nDo not leak.\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	writeGovFixture(t, repo, "docs/decisions/adr/ADR-0001-valid.md", `---
id: ADR-0001
title: Valid ADR
status: accepted
date: 2026-11-05
---

# Context
Valid markdown body.
`)
	writeGovFixture(t, repo, "docs/decisions/adr/template.md", "# Template\n")
	writeGovFixture(t, repo, "README.md", "# Repo README\n")
	writeGovFixture(t, repo, "docs/decisions/adr/ADR-0002-huge.md", "---\nid: ADR-0002\ntitle: Huge\nstatus: proposed\ndate: 2026-11-05\n---\n\n"+strings.Repeat("x", 1024))

	symlinkPath := filepath.Join(repo, "docs", "decisions", "adr", "ADR-0009-escape.md")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Skipf("symlinks unsupported in this environment (#281): %v", err)
	}

	srv := NewServer(Config{
		MaxDocBytes: 512,
	}, ServerDependencies{
		Governance: DefaultGovernanceProvider{
			StaticRepos: []GovernanceRepo{{Name: "alpha", RootDir: repo}},
		},
	})

	// 1. Valid doc read.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=alpha&path=docs/decisions/adr/ADR-0001-valid.md", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid doc status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var detail GovernanceDocDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal doc detail: %v", err)
	}
	if detail.ID != "ADR-0001" || detail.Repo != "alpha" || !strings.Contains(detail.Body, "Valid markdown body.") {
		t.Errorf("unexpected doc detail: %+v", detail)
	}
	if !strings.Contains(detail.Content, "title: Valid ADR") {
		t.Errorf("expected raw markdown content with frontmatter, got: %q", detail.Content)
	}

	// 2. Path traversal, absolute paths, non-governance files, and symlink escapes return 403.
	forbiddenPaths := []string{
		"../secret.md",
		"docs/decisions/adr/../../secret.md",
		"/etc/passwd",
		"/docs/decisions/adr/ADR-0001-valid.md",
		"docs\\decisions\\adr\\ADR-0001-valid.md",
		"README.md",
		"docs/decisions/adr/template.md",
		"docs/other/note.md",
		"docs/decisions/adr/ADR-0009-escape.md",
	}
	for _, p := range forbiddenPaths {
		req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=alpha&path="+url.QueryEscape(p), nil)
		rec = httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET doc path=%q: status = %d, want 403 (%s)", p, rec.Code, rec.Body.String())
		}
	}

	// 3. Missing file returns 404.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=alpha&path=docs/decisions/adr/ADR-9999-missing.md", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing doc status = %d, want 404", rec.Code)
	}

	// 4. Unknown repo returns 404.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=unknown&path=docs/decisions/adr/ADR-0001-valid.md", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown repo status = %d, want 404", rec.Code)
	}

	// 5. Missing query params return 400.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=alpha", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing path status = %d, want 400", rec.Code)
	}

	// 6. Oversized file returns 413.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance/doc?repo=alpha&path=docs/decisions/adr/ADR-0002-huge.md", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized doc status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
}

func TestGovernanceAPI_WorkdirFallbackWhenFleetHasOtherWorkspace(t *testing.T) {
	t.Parallel()

	fleetWS := t.TempDir()
	govRepo := t.TempDir()
	writeGovFixture(t, govRepo, "docs/requirements/functional/FR-001-local.md", `---
id: FR-001
title: Local repo requirement
status: accepted
date: 2026-12-01
---
# FR-001
`)

	fleet := stubFleetProvider{
		report: fleet.FleetReport{
			Project: "test-proj",
			Sessions: []fleet.FleetSession{
				{Host: "local", Session: "BS-PM-test", Workspace: fleetWS, Repos: []string{"pm-parent"}},
			},
		},
	}

	srv := NewServer(Config{Project: "test-proj"}, ServerDependencies{
		Governance: DefaultGovernanceProvider{
			Fleet:   fleet,
			Workdir: govRepo,
		},
	})

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/governance", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/governance: status = %d, want 200", rec.Code)
	}
	var inv GovernanceInventory
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(inv.Docs) != 1 || inv.Docs[0].ID != "FR-001" {
		t.Fatalf("expected FR-001 from Workdir with governance dirs, got %+v", inv.Docs)
	}
}
