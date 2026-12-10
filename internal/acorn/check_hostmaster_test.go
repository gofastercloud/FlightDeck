package acorn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckHostmasterEmptyWorkdir(t *testing.T) {
	dir := t.TempDir()
	report, err := CheckHostmaster(dir)
	if err != nil {
		t.Fatalf("CheckHostmaster error = %v", err)
	}
	if !report.Passed || report.FilesChecked != 0 || len(report.Findings) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestCheckHostmasterValidPostsAndDocs(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"content/news", "posts", "docs", "posts/.hidden"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}

	// Target file for relative link.
	if err := os.WriteFile(filepath.Join(dir, "docs", "guide.md"), []byte("# Guide\n\nAll good.\n"), 0o644); err != nil {
		t.Fatalf("write guide.md: %v", err)
	}

	yamlPost := `---
title: "Release v0.10.0"
date: 2026-12-10
---

# Release v0.10.0

Read the [guide](../../docs/guide.md#install), [site](https://example.com), or [mail](mailto:hi@example.com).

` + "```markdown\n# Not a second H1\n[ignored](does-not-exist.md)\n```" + `
`
	if err := os.WriteFile(filepath.Join(dir, "content", "news", "release.md"), []byte(yamlPost), 0o644); err != nil {
		t.Fatalf("write release.md: %v", err)
	}

	tomlPost := `+++
title = "Weekly Digest"
date = "2026-12-10T09:30:00Z"
draft = true
+++

# Weekly Digest

Everything in ` + "`[code](missing.md)`" + ` is ignored.
`
	if err := os.WriteFile(filepath.Join(dir, "posts", "digest.mdx"), []byte(tomlPost), 0o644); err != nil {
		t.Fatalf("write digest.mdx: %v", err)
	}

	// Hidden dir file should be skipped even if invalid.
	if err := os.WriteFile(filepath.Join(dir, "posts", ".hidden", "scratch.md"), []byte("no frontmatter\n"), 0o644); err != nil {
		t.Fatalf("write hidden scratch.md: %v", err)
	}

	report, err := CheckHostmaster(dir)
	if err != nil {
		t.Fatalf("CheckHostmaster error = %v", err)
	}
	if !report.Passed {
		t.Fatalf("expected Passed=true (draft is advisory only), got findings: %+v", report.Findings)
	}
	if report.FilesChecked != 3 {
		t.Fatalf("FilesChecked = %d, want 3", report.FilesChecked)
	}
	if len(report.Findings) != 1 || report.Findings[0].Severity != HostmasterSeverityAdvisory || report.Findings[0].Rule != "draft-post" {
		t.Fatalf("expected single advisory draft-post finding, got: %+v", report.Findings)
	}
}

func TestCheckHostmasterBlockingFindings(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"content", "posts", "docs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}

	// 1. Missing frontmatter in content/.
	if err := os.WriteFile(filepath.Join(dir, "content", "no-fm.md"), []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Missing title and invalid date in posts/.
	badFM := `---
date: 10/12/2026
---

# First H1

# Second H1

##   

See [broken](missing.md) and [escape](../../outside.md).
`
	if err := os.WriteFile(filepath.Join(dir, "posts", "bad.md"), []byte(badFM), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Invalid UTF-8 in docs/.
	if err := os.WriteFile(filepath.Join(dir, "docs", "bad-utf8.md"), []byte{0xff, 0xfe, 0xfd}, 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Unclosed frontmatter in docs/.
	if err := os.WriteFile(filepath.Join(dir, "docs", "unclosed.md"), []byte("---\ntitle: Open\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := CheckHostmaster(dir)
	if err != nil {
		t.Fatalf("CheckHostmaster error = %v", err)
	}
	if report.Passed {
		t.Fatalf("expected Passed=false, got true")
	}

	wantRules := map[string]bool{
		"missing-frontmatter":  false,
		"missing-title":        false,
		"invalid-date":         false,
		"multiple-h1":          false,
		"empty-heading":        false,
		"broken-link":          false,
		"link-escapes-repo":    false,
		"invalid-utf8":         false,
		"unclosed-frontmatter": false,
	}
	for _, f := range report.Findings {
		if _, ok := wantRules[f.Rule]; ok {
			wantRules[f.Rule] = true
		}
	}
	for rule, seen := range wantRules {
		if !seen {
			t.Errorf("expected finding for rule %q; got %+v", rule, report.Findings)
		}
	}
}

func TestCheckHostmasterSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("# Secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	postsDir := filepath.Join(dir, "posts")
	if err := os.MkdirAll(postsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(postsDir, "escape.md")); err != nil {
		t.Fatal(err)
	}

	_, err := CheckHostmaster(dir)
	if err == nil || !strings.Contains(err.Error(), "escapes workdir") {
		t.Fatalf("expected symlink escape error, got %v", err)
	}
}
