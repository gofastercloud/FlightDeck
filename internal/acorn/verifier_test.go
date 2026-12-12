package acorn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunVerifierAllTier1AcornsOnRepoRoot(t *testing.T) {
	t.Parallel()
	tier1 := []string{
		"architect",
		"security",
		"devops",
		"web-designer",
		"technical-writer",
		"proof",
		"visual-reviewer",
		"qa-engineer",
	}

	repoRoot := filepath.Join("..", "..")
	for _, name := range tier1 {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, err := Load(name, LoadOptions{BuiltinFS: DefaultBuiltinFS()})
			if err != nil {
				t.Fatalf("Load(%q) failed: %v", name, err)
			}
			if len(a.Manifest.Verify.Rules) == 0 {
				t.Fatalf("acorn %q has no declarative verify.rules", name)
			}

			rep, err := RunVerifier(repoRoot, a.Manifest.Verify, VerifierOptions{SkipCommands: true})
			if err != nil {
				t.Fatalf("RunVerifier(%q) error: %v", name, err)
			}
			if !rep.Passed {
				t.Errorf("RunVerifier(%q) on repo root failed (findings=%+v)", name, rep.Findings)
			}
		})
	}
}

func TestRunVerifierPrimitivesPositiveAndNegative(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	// 1. file_exists
	cfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "req-readme", Type: "file_exists", WhenDirExists: "arch", Paths: []string{"arch/README.md"}, NonEmpty: true},
			{Name: "req-diag", Type: "file_exists", WhenDirExists: "arch", Globs: []string{"arch/diagrams/*.mmd"}, MinCount: 1},
		},
	}
	if err := os.MkdirAll(filepath.Join(tmp, "arch", "diagrams"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := RunVerifier(tmp, cfg, VerifierOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Findings) != 2 {
		t.Fatalf("expected 2 findings for missing arch files, got %+v", rep)
	}

	if err := os.WriteFile(filepath.Join(tmp, "arch", "README.md"), []byte("# Arch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "arch", "diagrams", "ctx.mmd"), []byte("flowchart TD\n  A --> B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = RunVerifier(tmp, cfg, VerifierOptions{})
	if err != nil || !rep.Passed {
		t.Fatalf("expected pass after creating arch files, got rep=%+v err=%v", rep, err)
	}

	// 2. regex_rule (forbid with allow_placeholders, require_on_same_or_prev_line, last_match_forbid)
	if err := os.WriteFile(filepath.Join(tmp, "Dockerfile"), []byte("FROM alpine:latest\nUSER root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "foo_test.go"), []byte("package foo\nfunc TestX(t *testing.T) {\n\tt.Skip(\"flaky\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	regexCfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "no-latest", Type: "regex_rule", Globs: []string{"Dockerfile"}, Pattern: `(?i)^\s*FROM\s+(\S+:latest)\b`, Mode: "forbid"},
			{Name: "nonroot", Type: "regex_rule", Globs: []string{"Dockerfile"}, WhenContentMatches: `(?im)^\s*FROM\s+`, Pattern: `(?i)^\s*USER\s+(\S+)`, Mode: "require", LastMatchForbid: []string{`(?i)^root$`}},
			{Name: "skip-ref", Type: "regex_rule", Globs: []string{"**/*_test.go"}, Pattern: `\bt\.Skip\s*\(`, Mode: "forbid", RequireOnSameOrPrevLine: `(?:#\d+|https?://\S+)`},
		},
	}
	rep, err = RunVerifier(tmp, regexCfg, VerifierOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Findings) != 3 {
		t.Fatalf("expected 3 regex findings, got %+v", rep.Findings)
	}

	// 3. frontmatter_schema (YAML & TOML, backfill provenance, advisory draft)
	if err := os.MkdirAll(filepath.Join(tmp, "posts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "posts", "hello.md"), []byte("+++\ntitle = \"Hello\"\ndate = \"2026-01-02\"\ndraft = true\n+++\n# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fmCfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "posts-fm", Type: "frontmatter_schema", Globs: []string{"posts/*.md"}, Required: true, RequiredFields: []string{"title", "date"}, DateFields: []string{"date"}, AdvisoryTrueFields: []string{"draft"}},
		},
	}
	rep, err = RunVerifier(tmp, fmCfg, VerifierOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed || len(rep.Findings) != 1 || rep.Findings[0].Severity != SeverityAdvisory {
		t.Fatalf("expected pass with 1 advisory draft finding, got %+v", rep)
	}

	// 4. markdown_hygiene (unclosed fence + broken link + bad mermaid)
	if err := os.WriteFile(filepath.Join(tmp, "bad.md"), []byte("# Title\n\n[missing](nope.md)\n\n```mermaid\nflowchart TD\n  A -->\n```\n\n```go\nunclosed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mdCfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "md-hyg", Type: "markdown_hygiene", Globs: []string{"bad.md"}, CheckFences: true, CheckMermaid: true, CheckRelativeLinks: true},
		},
	}
	rep, err = RunVerifier(tmp, mdCfg, VerifierOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Findings) < 3 {
		t.Fatalf("expected >=3 markdown/mermaid findings, got %+v", rep.Findings)
	}

	// 5. json_schema (JSONC + SARIF)
	if err := os.WriteFile(filepath.Join(tmp, "wrangler.jsonc"), []byte("{\n  // comment\n  \"name\": \"app\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "out.sarif"), []byte(`{"version":"2.0.0","runs":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonCfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "jsonc", Type: "json_schema", Globs: []string{"wrangler.jsonc"}, AllowJSONC: true, RequiredPaths: []string{"name"}},
			{Name: "sarif", Type: "json_schema", Globs: []string{"*.sarif"}, CheckSARIF: true},
		},
	}
	rep, err = RunVerifier(tmp, jsonCfg, VerifierOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Findings) != 1 || rep.Findings[0].File != "out.sarif" {
		t.Fatalf("expected 1 SARIF version finding, got %+v", rep.Findings)
	}
}

func TestRunVerifierCommandCheckAndAuditScript(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "site", "index.html"), []byte("<!doctype html><html lang=\"en\"><head><meta name=\"viewport\" content=\"width=device-width\"><title>T</title></head><body><main><h1>Hi</h1></main></body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing binary with skip_if_missing -> graceful skip.
	cfg := VerifyConfig{
		Rules: []VerifierRule{
			{Name: "pw", Type: "command_check", Command: "node", Args: []string{"scripts/audit.mjs"}, WhenAnyPathExists: []string{"site/index.html"}, RequiresPreview: true, Optional: true, SkipIfMissing: true},
		},
	}
	rep, err := RunVerifier(tmp, cfg, VerifierOptions{
		AcornName: "visual-reviewer",
		LookPath:  func(string) (string, error) { return "", errors.New("not found") },
	})
	if err != nil || !rep.Passed || len(rep.SkippedCommands) != 1 {
		t.Fatalf("expected graceful skip when node missing, got rep=%+v err=%v", rep, err)
	}

	// JSON findings returned by audit.mjs via mocked CommandRunner.
	rep, err = RunVerifier(tmp, cfg, VerifierOptions{
		AcornName: "visual-reviewer",
		LookPath:  func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		CommandRunner: func(ctx context.Context, dir, bin string, args ...string) ([]byte, error) {
			if len(args) == 0 || !strings.HasSuffix(args[0], ".mjs") {
				t.Errorf("expected materialized .mjs script arg, got %v", args)
			}
			return []byte(`{"findings":[{"severity":"BLOCKING","file":"mobile-390x844","line":1,"rule":"horizontal-overflow","message":"overflow"}]}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Findings) != 1 || rep.Findings[0].Rule != "horizontal-overflow" {
		t.Fatalf("expected 1 blocking finding from audit.mjs, got %+v", rep)
	}
}

func TestRunVerifierSiteSkippingAndSymlinkContainment(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "_site"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Broken HTML inside _site should be skipped when workdir is "." unless targeted.
	if err := os.WriteFile(filepath.Join(tmp, "_site", "bad.html"), []byte("<html><body>no title</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := Load("web-designer", LoadOptions{BuiltinFS: DefaultBuiltinFS()})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := RunVerifier(tmp, wd.Manifest.Verify, VerifierOptions{SkipCommands: true})
	if err != nil || !rep.Passed {
		t.Fatalf("expected _site to be skipped when workdir is ., got rep=%+v err=%v", rep, err)
	}
	// Running directly on _site should catch the missing title/lang/viewport/main.
	repSite, err := RunVerifier(filepath.Join(tmp, "_site"), wd.Manifest.Verify, VerifierOptions{SkipCommands: true})
	if err != nil {
		t.Fatal(err)
	}
	if repSite.Passed || len(repSite.Findings) == 0 {
		t.Fatalf("expected _site check to fail on bad.html, got %+v", repSite)
	}

	// Symlink escaping workdir must error.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(tmp, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := RunVerifier(tmp, VerifyConfig{}, VerifierOptions{}); err == nil {
		t.Fatal("expected symlink escape error, got nil")
	}
}
