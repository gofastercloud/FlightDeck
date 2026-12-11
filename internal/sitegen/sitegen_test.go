package sitegen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFrontmatter(t *testing.T) {
	src := `---
id: ADR-0001
title: "Pure Go Stdlib"
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags: [architecture, stdlib]
---

# Heading
Body text.`

	fm, body := ParseFrontmatter(src)
	if fm.ID != "ADR-0001" {
		t.Fatalf("expected ID ADR-0001, got %q", fm.ID)
	}
	if fm.Title != "Pure Go Stdlib" {
		t.Fatalf("expected Title Pure Go Stdlib, got %q", fm.Title)
	}
	if fm.Status != "proposed" {
		t.Fatalf("expected Status proposed, got %q", fm.Status)
	}
	if len(fm.Owners) != 2 || fm.Owners[0] != "cto" || fm.Owners[1] != "software-architect" {
		t.Fatalf("unexpected owners: %#v", fm.Owners)
	}
	if len(fm.Tags) != 2 || fm.Tags[0] != "architecture" || fm.Tags[1] != "stdlib" {
		t.Fatalf("unexpected tags: %#v", fm.Tags)
	}
	if !strings.HasPrefix(body, "# Heading") {
		t.Fatalf("expected body to start with # Heading, got %q", body)
	}
}

func TestRenderMarkdownFeaturesAndXSS(t *testing.T) {
	src := `# Main Title

### Skipped Level Heading

# Second H1 Demoted

> [!NOTE]
> Important **detail** with ` + "`code`" + `.

| Col A | Col B |
| :--- | ---: |
| <script>alert(1)</script> | [bad](javascript:alert(1)) |

` + "```go\nfmt.Println(\"hi\")\n```"

	res := RenderMarkdown(src, "docs/guide.md", "Guide", DefaultLinkResolver(map[string]string{}))

	if strings.Count(res.BodyHTML, "<h1 ") != 1 {
		t.Fatalf("expected exactly one <h1>, got HTML:\n%s", res.BodyHTML)
	}
	if strings.Contains(res.BodyHTML, "<h3 ") {
		t.Fatalf("expected skipped <h3> after <h1> to be clamped to <h2>, got:\n%s", res.BodyHTML)
	}
	if strings.Contains(res.BodyHTML, "<script>") {
		t.Fatalf("expected raw <script> to be escaped, got:\n%s", res.BodyHTML)
	}
	if strings.Contains(res.BodyHTML, "javascript:") {
		t.Fatalf("expected javascript: URI to be neutralised, got:\n%s", res.BodyHTML)
	}
	if !strings.Contains(res.BodyHTML, `class="callout callout-note"`) {
		t.Fatalf("expected callout-note block, got:\n%s", res.BodyHTML)
	}
	if !strings.Contains(res.BodyHTML, `class="code-copy"`) {
		t.Fatalf("expected code-copy button, got:\n%s", res.BodyHTML)
	}
}

func TestRelativeLinkRewriting(t *testing.T) {
	docSet := map[string]string{
		"README.md":                           "/docs/",
		"CONSTITUTION.md":                     "/docs/constitution/",
		"docs/acorns-authoring.md":            "/docs/acorns-authoring/",
		"docs/decisions/adr/ADR-0001-test.md": "/docs/decisions/adr/ADR-0001-test/",
	}
	resolver := DefaultLinkResolver(docSet)

	tests := []struct {
		src     string
		target  string
		wantURL string
		wantExt bool
	}{
		{"docs/acorns-authoring.md", "../CONSTITUTION.md#article-1", "/docs/constitution/#article-1", false},
		{"docs/decisions/adr/ADR-0001-test.md", "../../acorns-authoring.md", "/docs/acorns-authoring/", false},
		{"README.md", "site/media/bordersquirrel-header.jpg", "/media/bordersquirrel-header.jpg", false},
		{"README.md", "LICENSE", "https://github.com/gofastercloud/bordersquirrel/blob/main/LICENSE", true},
	}

	for _, tc := range tests {
		got, ext := resolver(tc.src, tc.target)
		if got != tc.wantURL || ext != tc.wantExt {
			t.Errorf("resolver(%q, %q) = (%q, %v), want (%q, %v)", tc.src, tc.target, got, ext, tc.wantURL, tc.wantExt)
		}
	}
}

func TestBuildEndToEnd(t *testing.T) {
	root := t.TempDir()
	siteDir := filepath.Join(root, "site")
	outDir := filepath.Join(root, "_site")

	// Static site fixtures
	mustWrite(t, filepath.Join(siteDir, "index.html"), "<!DOCTYPE html><html lang=\"en\"><head><title>Test</title></head><body><main>Hi</main></body></html>")
	mustWrite(t, filepath.Join(siteDir, "cloud", "index.html"), "<!DOCTYPE html><html lang=\"en\"><head><title>Cloud</title></head><body><main>Private Beta Coming Soon</main></body></html>")
	mustWrite(t, filepath.Join(siteDir, "CNAME"), "bordersquirrel.io\n")
	mustWrite(t, filepath.Join(siteDir, "media", "logo.txt"), "ok")

	// Markdown docs fixtures
	mustWrite(t, filepath.Join(root, "README.md"), "# BorderSquirrel\n\nSee [Constitution](CONSTITUTION.md) and [Guide](docs/guide.md).\n")
	mustWrite(t, filepath.Join(root, "CONSTITUTION.md"), "# Constitution\n\n## Article 1\n\nOpen source.\n")
	mustWrite(t, filepath.Join(root, "CHANGELOG.md"), "# Changelog\n\n## [1.3.0]\n\nAdded sitegen.\n")
	mustWrite(t, filepath.Join(root, "docs", "guide.md"), "---\nid: GUIDE-1\ntitle: Authoring Guide\nstatus: accepted\n---\n\n# Authoring Guide\n\nHello world.\n")

	// Acorn cartridge fixtures
	mustWrite(t, filepath.Join(root, "internal", "acorn", "cartridges", "visual-reviewer", "acorn.json"), `{
  "name": "visual-reviewer",
  "version": "1.0.0",
  "tier": 1,
  "aliases": ["ui-reviewer"],
  "description": "Playwright UI gate.",
  "artifact_mode": "code",
  "models": {"critic": "gemini-4-neon-high"},
  "verify": {"layer1_commands": [{"name": "visual-check", "severity": "blocking"}]}
}`)

	if err := Build(Config{RootDir: root, SiteDir: siteDir, OutDir: outDir}); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	expectedFiles := []string{
		"index.html",
		"cloud/index.html",
		"CNAME",
		"media/logo.txt",
		"docs/index.html",
		"docs/constitution/index.html",
		"docs/changelog/index.html",
		"docs/guide/index.html",
		"docs/acorns/index.html",
		"docs/docs.css",
		"docs/docs.js",
		"docs/search-index.json",
	}
	for _, rel := range expectedFiles {
		p := filepath.Join(outDir, filepath.FromSlash(rel))
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected output file %s: %v", rel, err)
		}
	}

	acornsHTML, err := os.ReadFile(filepath.Join(outDir, "docs", "acorns", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(acornsHTML), "visual-reviewer") || !strings.Contains(string(acornsHTML), "ui-reviewer") {
		t.Fatalf("expected acorns page to include dynamically discovered visual-reviewer cartridge")
	}

	idxBytes, err := os.ReadFile(filepath.Join(outDir, "docs", "search-index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []SearchEntry
	if err := json.Unmarshal(idxBytes, &entries); err != nil {
		t.Fatalf("unmarshal search-index.json: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("expected 5 search entries, got %d", len(entries))
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
