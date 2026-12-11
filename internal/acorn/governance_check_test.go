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

func TestValidateGovernanceDoc_ValidAllTypes(t *testing.T) {
	root := t.TempDir()
	srcFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(srcFile, []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		relPath string
		docType GovernanceDocType
		content string
	}{
		{
			name:    "valid FR",
			relPath: "docs/requirements/functional/FR-001-auth-flow.md",
			docType: GovDocFR,
			content: "---\nid: FR-001\ntitle: Auth Flow\nstatus: accepted\ndate: 2026-12-11\nowners: alice\ntags: [auth]\nlinks: [ADR-0001]\n---\nUses `main.go:2`.\n",
		},
		{
			name:    "valid NFR",
			relPath: "docs/requirements/non-functional/NFR-012-latency.md",
			docType: GovDocNFR,
			content: "---\nid: NFR-012\ntitle: P99 Latency\nstatus: proposed\ndate: 2026-12-11\nowners: [sre]\n---\nTarget < 50ms.\n",
		},
		{
			name:    "valid ADR",
			relPath: "docs/decisions/adr/ADR-0001-pure-go.md",
			docType: GovDocADR,
			content: "---\nid: ADR-0001\ntitle: Pure Go Stdlib\nstatus: accepted\ndate: 2026-12-11\nowners: [arch]\n---\n## Context\nZero deps.\n",
		},
		{
			name:    "valid SDR",
			relPath: "docs/decisions/sdr/SDR-0007-sandbox-exec.md",
			docType: GovDocSDR,
			content: "---\nid: SDR-0007\ntitle: Sandbox Execution\nstatus: accepted\ndate: 2026-12-11\nowners: [sec]\nrisk_level: high\nthreats: [STRIDE:EoP, ASI02, T1059]\ncontrols: [seatbelt-profile]\nreview_by: 2027-06-01\n---\nEnforced in `main.go:1-2`.\n",
		},
		{
			name:    "valid backfill draft",
			relPath: "docs/requirements/functional/FR-099-backfilled.md",
			docType: GovDocFR,
			content: "---\nid: FR-099\ntitle: Backfilled Requirement\nstatus: proposed\ndate: 2026-12-11\nowners: [cto]\nsource: backfill\ninferred: true\nconfidence: medium\nevidence:\n  - main.go:2\n  - PR #205\n---\nDrafted from history.\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseGovernanceDoc(filepath.Join(root, tc.relPath), tc.relPath, tc.docType, []byte(tc.content))
			if err != nil {
				t.Fatalf("ParseGovernanceDoc error = %v", err)
			}
			issues := ValidateGovernanceDoc(doc, root)
			if len(issues) != 0 {
				t.Fatalf("ValidateGovernanceDoc unexpected issues: %v", issues)
			}
		})
	}
}

func TestValidateGovernanceDoc_RejectsViolations(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("invalid filename pattern and id mismatch", func(t *testing.T) {
		doc := GovernanceDoc{
			RelPath: "docs/requirements/functional/bad-name.md",
			Type:    GovDocFR,
			ID:      "FR-001",
			Title:   "Bad",
			Status:  "proposed",
			Date:    "2026-12-11",
			Owners:  []string{"alice"},
		}
		issues := ValidateGovernanceDoc(doc, root)
		if !containsSubstring(issues, "does not match required FR pattern") {
			t.Fatalf("expected filename pattern error, got %v", issues)
		}

		doc2 := doc
		doc2.RelPath = "docs/requirements/functional/FR-002-good-name.md"
		issues2 := ValidateGovernanceDoc(doc2, root)
		if !containsSubstring(issues2, "does not match filename prefix") {
			t.Fatalf("expected id mismatch error, got %v", issues2)
		}
	})

	t.Run("missing required fields and invalid status", func(t *testing.T) {
		doc := GovernanceDoc{
			RelPath: "docs/requirements/non-functional/NFR-001-perf.md",
			Type:    GovDocNFR,
			ID:      "NFR-001",
			Status:  "approved",
			Date:    "11-12-2026",
		}
		issues := ValidateGovernanceDoc(doc, root)
		for _, want := range []string{
			`missing required frontmatter field "title"`,
			`invalid status "approved"`,
			`invalid date "11-12-2026"`,
			`missing required frontmatter field "owners"`,
		} {
			if !containsSubstring(issues, want) {
				t.Errorf("expected %q in %v", want, issues)
			}
		}
	})

	t.Run("SDR requires threats and controls and valid risk_level", func(t *testing.T) {
		doc := GovernanceDoc{
			RelPath:   "docs/decisions/sdr/SDR-0001-auth.md",
			Type:      GovDocSDR,
			ID:        "SDR-0001",
			Title:     "Auth SDR",
			Status:    "accepted",
			Date:      "2026-12-11",
			Owners:    []string{"sec"},
			RiskLevel: "extreme",
		}
		issues := ValidateGovernanceDoc(doc, root)
		for _, want := range []string{
			`invalid risk_level "extreme"`,
			`SDR missing required frontmatter field "threats"`,
			`SDR missing required frontmatter field "controls"`,
		} {
			if !containsSubstring(issues, want) {
				t.Errorf("expected %q in %v", want, issues)
			}
		}
	})

	t.Run("backfill provenance rejects accepted status and missing confidence or evidence", func(t *testing.T) {
		doc := GovernanceDoc{
			RelPath:  "docs/decisions/adr/ADR-0002-backfill.md",
			Type:     GovDocADR,
			ID:       "ADR-0002",
			Title:    "Backfill ADR",
			Status:   "accepted",
			Date:     "2026-12-11",
			Owners:   []string{"cto"},
			Inferred: true,
		}
		issues := ValidateGovernanceDoc(doc, root)
		for _, want := range []string{
			`must set "source: backfill"`,
			`invalid or missing confidence`,
			`must include non-empty "evidence"`,
			`must have status "proposed" until reviewed`,
		} {
			if !containsSubstring(issues, want) {
				t.Errorf("expected %q in %v", want, issues)
			}
		}
	})

	t.Run("broken anchors and path traversal blocked", func(t *testing.T) {
		doc := GovernanceDoc{
			RelPath:    "docs/requirements/functional/FR-003-anchors.md",
			Type:       GovDocFR,
			ID:         "FR-003",
			Title:      "Anchors",
			Status:     "proposed",
			Date:       "2026-12-11",
			Owners:     []string{"cto"},
			Source:     "backfill",
			Inferred:   true,
			Confidence: "low",
			Evidence:   []string{"../../etc/passwd:1", "app.go:99"},
			Body:       "See `missing.go:10`.",
		}
		issues := ValidateGovernanceDoc(doc, root)
		for _, want := range []string{
			"escapes repository root",
			"out of bounds",
			"references missing file",
		} {
			if !containsSubstring(issues, want) {
				t.Errorf("expected %q in %v", want, issues)
			}
		}
	})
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

	writeGov := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o600); err != nil {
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

func containsSubstring(items []string, sub string) bool {
	for _, item := range items {
		if strings.Contains(item, sub) {
			return true
		}
	}
	return false
}
