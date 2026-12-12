package acorn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseGovernanceDoc_ScalarInlineAndMultilineLists(t *testing.T) {
	raw := []byte(`---
id: FR-001
title: "Single-Command Governance Check"
status: accepted
date: 2026-12-11
owners:
  - alice
  - bob
tags: [governance, cli]
links:
  - ADR-0001
  - "PR #205"
---

# Summary
Implements ` + "`internal/acorn/governance_check.go:1`" + `.
`)

	doc, err := ParseGovernanceDoc("/repo/docs/requirements/functional/FR-001-gov.md", "docs/requirements/functional/FR-001-gov.md", GovDocFR, raw)
	if err != nil {
		t.Fatalf("ParseGovernanceDoc error = %v", err)
	}
	if doc.ID != "FR-001" {
		t.Errorf("ID = %q, want FR-001", doc.ID)
	}
	if doc.Title != "Single-Command Governance Check" {
		t.Errorf("Title = %q", doc.Title)
	}
	if doc.Status != "accepted" {
		t.Errorf("Status = %q, want accepted", doc.Status)
	}
	if doc.Date != "2026-12-11" {
		t.Errorf("Date = %q, want 2026-12-11", doc.Date)
	}
	if len(doc.Owners) != 2 || doc.Owners[0] != "alice" || doc.Owners[1] != "bob" {
		t.Errorf("Owners = %v, want [alice bob]", doc.Owners)
	}
	if len(doc.Tags) != 2 || doc.Tags[0] != "governance" || doc.Tags[1] != "cli" {
		t.Errorf("Tags = %v, want [governance cli]", doc.Tags)
	}
	if len(doc.Links) != 2 || doc.Links[0] != "ADR-0001" || doc.Links[1] != "PR #205" {
		t.Errorf("Links = %v, want [ADR-0001 PR #205]", doc.Links)
	}
	if !strings.Contains(doc.Body, "# Summary") {
		t.Errorf("Body = %q, want # Summary", doc.Body)
	}
}

func TestParseGovernanceDoc_MissingOrUnclosedFrontmatter(t *testing.T) {
	if _, err := ParseGovernanceDoc("a.md", "a.md", GovDocFR, []byte("# No frontmatter\n")); err == nil {
		t.Fatal("expected error for missing frontmatter")
	}
	if _, err := ParseGovernanceDoc("a.md", "a.md", GovDocFR, []byte("---\nid: FR-001\n# Unclosed\n")); err == nil {
		t.Fatal("expected error for unclosed frontmatter")
	}
}

func TestDiscoverGovernanceDocs_WalksCanonicalDirsAndIgnoresTemplates(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"docs/requirements/functional",
		"docs/requirements/non-functional",
		"docs/decisions/adr",
		"docs/decisions/sdr",
	} {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeGov := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeGov("docs/requirements/functional/README.md", "# Functional Requirements Index\n")
	writeGov("docs/requirements/functional/FR-001-login.md", "---\nid: FR-001\ntitle: Login\nstatus: accepted\ndate: 2026-12-11\nowners: [eng]\n---\nBody\n")
	writeGov("docs/decisions/sdr/SDR-0001-tls.md", "---\nid: SDR-0001\ntitle: TLS\nstatus: accepted\ndate: 2026-12-11\nowners: [sec]\nthreats: [STRIDE:I]\ncontrols: [tls-1.3]\n---\nBody\n")

	docs, errs := DiscoverGovernanceDocs(root)
	if len(errs) != 0 {
		t.Fatalf("DiscoverGovernanceDocs unexpected errors: %v", errs)
	}
	if len(docs) != 2 {
		t.Fatalf("len(docs) = %d, want 2 (%+v)", len(docs), docs)
	}
	if docs[0].RelPath != "docs/decisions/sdr/SDR-0001-tls.md" || docs[1].RelPath != "docs/requirements/functional/FR-001-login.md" {
		t.Errorf("unexpected discovered docs order: %v, %v", docs[0].RelPath, docs[1].RelPath)
	}
}
