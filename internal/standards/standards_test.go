package standards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzeCodeRepos(t *testing.T) {
	t.Run("go repo", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
		writeTestFile(t, filepath.Join(dir, ".golangci.yml"), "linters:\n  enable:\n    - govet\n")
		writeTestFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml"), "name: ci\n")

		rep, err := Analyze(dir, ModeAuto)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		if len(rep.EffectiveModes) != 1 || rep.EffectiveModes[0] != ModeCode {
			t.Fatalf("expected [code], got %v", rep.EffectiveModes)
		}
		assertContains(t, rep.Languages, "go")
		assertContains(t, rep.LinterConfigs, ".golangci.yml")
		assertContains(t, rep.TestRunners, "go test")
		assertContains(t, rep.CIWorkflows, ".github/workflows/ci.yml")
		assertContains(t, rep.RecommendedSkills, "go-standards")
		if rep.Publishing != nil {
			t.Fatalf("expected nil publishing report for pure code repo, got %+v", rep.Publishing)
		}
	})

	t.Run("python fastapi repo", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "pyproject.toml"), "[project]\ndependencies = [\"fastapi\", \"pytest\"]\n[tool.ruff]\nline-length = 100\n")
		writeTestFile(t, filepath.Join(dir, "ruff.toml"), "line-length = 100\n")

		rep, err := Analyze(dir, ModeCode)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		assertContains(t, rep.Languages, "python")
		assertContains(t, rep.Frameworks, "fastapi")
		assertContains(t, rep.LinterConfigs, "ruff.toml")
		assertContains(t, rep.LinterConfigs, "pyproject.toml")
		assertContains(t, rep.TestRunners, "pytest")
	})

	t.Run("typescript nextjs vitest repo", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "tsconfig.json"), "{}\n")
		writeTestFile(t, filepath.Join(dir, "package.json"), `{"dependencies":{"next":"15.0.0","react":"19.0.0","tailwindcss":"4.0.0"},"devDependencies":{"typescript":"5.7.0","vitest":"3.0.0"}}`)
		writeTestFile(t, filepath.Join(dir, "eslint.config.mjs"), "export default [];\n")

		rep, err := Analyze(dir, ModeCode)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		assertContains(t, rep.Languages, "typescript")
		assertContains(t, rep.Frameworks, "react-nextjs")
		assertContains(t, rep.Frameworks, "tailwind-modern-css")
		assertContains(t, rep.TestRunners, "vitest")
		assertContains(t, rep.LinterConfigs, "eslint.config.mjs")
	})

	t.Run("rust axum repo", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "Cargo.toml"), "[package]\nname = \"svc\"\n[dependencies]\naxum = \"0.8\"\n")
		writeTestFile(t, filepath.Join(dir, "rustfmt.toml"), "edition = \"2024\"\n")

		rep, err := Analyze(dir, ModeCode)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		assertContains(t, rep.Languages, "rust")
		assertContains(t, rep.Frameworks, "axum")
		assertContains(t, rep.LinterConfigs, "rustfmt.toml")
		assertContains(t, rep.TestRunners, "cargo test")
	})

	t.Run("java spring-boot repo", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "pom.xml"), "<project><dependencies><dependency><artifactId>spring-boot-starter-web</artifactId></dependency></dependencies></project>\n")
		writeTestFile(t, filepath.Join(dir, "checkstyle.xml"), "<module name=\"Checker\"/>\n")

		rep, err := Analyze(dir, ModeCode)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		assertContains(t, rep.Languages, "java")
		assertContains(t, rep.Frameworks, "spring-boot")
		assertContains(t, rep.LinterConfigs, "checkstyle.xml")
		assertContains(t, rep.TestRunners, "mvn test")
	})
}

func TestAnalyzePublishingAndHybridRepos(t *testing.T) {
	t.Run("hugo publishing repo with Australian spelling", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "hugo.toml"), "title = 'Editorial Site'\n")
		writeTestFile(t, filepath.Join(dir, ".vale.ini"), "StylesPath = styles\n")
		writeTestFile(t, filepath.Join(dir, "content", "posts", "first.md"), "---\ntitle: First Post\ntags:\n  - engineering\ncategories:\n  - notes\n---\n\n# Overview\n\nWe analyse organisation behaviour and standardise colour palettes. See [our guide](https://example.com).\n")

		rep, err := Analyze(dir, ModeAuto)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		if len(rep.EffectiveModes) != 1 || rep.EffectiveModes[0] != ModePublishing {
			t.Fatalf("expected [publishing], got %v", rep.EffectiveModes)
		}
		if rep.Publishing == nil {
			t.Fatal("expected non-nil publishing report")
		}
		assertContains(t, rep.Publishing.SiteGenerators, "hugo")
		assertContains(t, rep.Publishing.ContentDirs, "content")
		if rep.Publishing.FrontmatterFormat != "yaml" {
			t.Fatalf("expected yaml frontmatter, got %q", rep.Publishing.FrontmatterFormat)
		}
		assertContains(t, rep.Publishing.FrontmatterFields, "title")
		assertContains(t, rep.Publishing.TaxonomyKeys, "tags")
		assertContains(t, rep.Publishing.TaxonomyKeys, "categories")
		if rep.Publishing.SpellingLocale != "en-AU" {
			t.Fatalf("expected en-AU spelling locale, got %q", rep.Publishing.SpellingLocale)
		}
		if rep.Publishing.HeadingStyle != "atx" {
			t.Fatalf("expected atx heading style, got %q", rep.Publishing.HeadingStyle)
		}
		if rep.Publishing.CitationStyle != "inline-markdown" {
			t.Fatalf("expected inline-markdown citation style, got %q", rep.Publishing.CitationStyle)
		}
		if !rep.Publishing.HasValeConfig {
			t.Fatal("expected HasValeConfig true")
		}
	})

	t.Run("hybrid astro + go repo in auto mode", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/hybrid\n\ngo 1.24\n")
		writeTestFile(t, filepath.Join(dir, "astro.config.mjs"), "export default {};\n")
		writeTestFile(t, filepath.Join(dir, "src", "content", "guide.md"), "+++\ntitle = \"Guide\"\nseries = \"intro\"\n+++\n\n# Guide\n\nWe organize color schemes.\n")

		rep, err := Analyze(dir, ModeAuto)
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		if len(rep.EffectiveModes) != 2 || rep.EffectiveModes[0] != ModeCode || rep.EffectiveModes[1] != ModePublishing {
			t.Fatalf("expected [code publishing], got %v", rep.EffectiveModes)
		}
		assertContains(t, rep.Languages, "go")
		if rep.Publishing == nil {
			t.Fatal("expected publishing report")
		}
		assertContains(t, rep.Publishing.SiteGenerators, "astro")
		if rep.Publishing.FrontmatterFormat != "toml" {
			t.Fatalf("expected toml frontmatter, got %q", rep.Publishing.FrontmatterFormat)
		}
		if rep.Publishing.SpellingLocale != "en-US" {
			t.Fatalf("expected en-US spelling locale, got %q", rep.Publishing.SpellingLocale)
		}
	})
}

func TestInitSafetyAndOutputs(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/init\n\ngo 1.24\n")
	writeTestFile(t, filepath.Join(dir, "hugo.toml"), "title = 'Site'\n")
	writeTestFile(t, filepath.Join(dir, "content", "intro.md"), "---\ntitle: Intro\n---\n\n# Intro\n\nWe analyse behaviour.\n")

	// DryRun writes nothing.
	dryRes, err := Init(InitOptions{
		Workdir:     dir,
		Mode:        ModeAuto,
		DryRun:      true,
		WithLinters: true,
		WithVale:    true,
	})
	if err != nil {
		t.Fatalf("DryRun Init failed: %v", err)
	}
	if len(dryRes.Files) != 4 {
		t.Fatalf("expected 4 planned files, got %d", len(dryRes.Files))
	}
	for _, f := range dryRes.Files {
		if f.Action != "dry-run" {
			t.Fatalf("expected dry-run action, got %q", f.Action)
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f.Path))); !os.IsNotExist(err) {
			t.Fatalf("dry-run should not write %s", f.Path)
		}
	}

	// Stdout writes nothing.
	stdoutRes, err := Init(InitOptions{
		Workdir: dir,
		Mode:    ModeCode,
		Stdout:  true,
	})
	if err != nil {
		t.Fatalf("Stdout Init failed: %v", err)
	}
	if len(stdoutRes.Files) != 1 || stdoutRes.Files[0].Action != "stdout" {
		t.Fatalf("unexpected stdout result: %+v", stdoutRes.Files)
	}

	// Real write creates files and valid linters.json schema.
	res, err := Init(InitOptions{
		Workdir:     dir,
		Mode:        ModeAuto,
		WithLinters: true,
		WithVale:    true,
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	for _, f := range res.Files {
		if f.Action != "create" {
			t.Fatalf("expected create action, got %q for %s", f.Action, f.Path)
		}
	}

	rawLinters, err := os.ReadFile(filepath.Join(dir, ".bsq", "linters.json"))
	if err != nil {
		t.Fatalf("read linters.json: %v", err)
	}
	var parsedLinters []struct {
		Name          string   `json:"name"`
		Command       string   `json:"command"`
		Args          []string `json:"args"`
		Severity      string   `json:"severity"`
		SkipIfMissing bool     `json:"skip_if_missing"`
	}
	if err := json.Unmarshal(rawLinters, &parsedLinters); err != nil {
		t.Fatalf("invalid linters.json: %v", err)
	}
	if len(parsedLinters) == 0 || parsedLinters[0].Name != "go-vet" || !parsedLinters[0].SkipIfMissing {
		t.Fatalf("unexpected parsed linters: %+v", parsedLinters)
	}

	// AGENTS.md must never be created.
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatal("Init must never create AGENTS.md")
	}

	// Second Init without Force must fail (no-clobber).
	if _, err := Init(InitOptions{Workdir: dir, Mode: ModeAuto}); err == nil {
		t.Fatal("expected no-clobber error when target files exist without Force")
	}

	// With Force, Init overwrites cleanly.
	forceRes, err := Init(InitOptions{Workdir: dir, Mode: ModeCode, Force: true})
	if err != nil {
		t.Fatalf("Force Init failed: %v", err)
	}
	if len(forceRes.Files) != 1 || forceRes.Files[0].Action != "overwrite" {
		t.Fatalf("expected overwrite action, got %+v", forceRes.Files)
	}
}

func TestLoaderMonotonicPrecedenceAndContainment(t *testing.T) {
	orgDir := t.TempDir()
	repoDir := t.TempDir()
	xdgDir := t.TempDir()

	writeTestFile(t, filepath.Join(orgDir, "standards.md"), "Org rule 1")
	writeTestFile(t, filepath.Join(repoDir, ".bsq", "standards.md"), "Repo rule 1")
	writeTestFile(t, filepath.Join(xdgDir, "bsq", "standards.md"), "User rule 1")

	res, err := LoadCodingStandards(LoadOptions{
		Workdir:       repoDir,
		OrgPackDir:    orgDir,
		XDGConfigHome: xdgDir,
		Builtin:       "Builtin rule 1",
	})
	if err != nil {
		t.Fatalf("LoadCodingStandards failed: %v", err)
	}
	if res.Kind != "coding" {
		t.Fatalf("expected kind coding, got %q", res.Kind)
	}
	if len(res.Layers) != 4 {
		t.Fatalf("expected 4 layers, got %d", len(res.Layers))
	}
	wantOrder := []Tier{TierOrg, TierRepo, TierUser, TierBuiltin}
	for i, want := range wantOrder {
		if res.Layers[i].Tier != want {
			t.Fatalf("layer %d: expected %s, got %s", i, want, res.Layers[i].Tier)
		}
	}

	orgIdx := strings.Index(res.Merged, "## Tier 1: Organisation Standards (Mandatory — Cannot Be Overridden)")
	repoIdx := strings.Index(res.Merged, "## Tier 2: Repository Standards")
	userIdx := strings.Index(res.Merged, "## Tier 3: User Standards")
	builtinIdx := strings.Index(res.Merged, "## Tier 4: Built-in Defaults (Additive Only)")
	if !(orgIdx >= 0 && orgIdx < repoIdx && repoIdx < userIdx && userIdx < builtinIdx) {
		t.Fatalf("unexpected merged precedence order:\n%s", res.Merged)
	}

	// Publishing fallback to bible/style-sheet.md when .bsq/publishing-standards.md is absent.
	writeTestFile(t, filepath.Join(repoDir, "bible", "style-sheet.md"), "Bible style sheet")
	pubRes, err := LoadPublishingStandards(LoadOptions{Workdir: repoDir})
	if err != nil {
		t.Fatalf("LoadPublishingStandards failed: %v", err)
	}
	if len(pubRes.Layers) != 1 || pubRes.Layers[0].Content != "Bible style sheet" {
		t.Fatalf("expected bible/style-sheet.md fallback, got %+v", pubRes.Layers)
	}

	// Symlink escape rejection.
	outsideFile := filepath.Join(t.TempDir(), "secret.md")
	writeTestFile(t, outsideFile, "escaped")
	escapeOrg := t.TempDir()
	if err := os.Symlink(outsideFile, filepath.Join(escapeOrg, "standards.md")); err != nil {
		t.Skipf("symlink not supported (#281): %v", err)
	}
	if _, err := LoadCodingStandards(LoadOptions{OrgPackDir: escapeOrg}); err == nil {
		t.Fatal("expected symlink escape error for org tier")
	}

	// Oversize layer (>64 KiB) rejection.
	bigRepo := t.TempDir()
	writeTestFile(t, filepath.Join(bigRepo, ".bsq", "standards.md"), strings.Repeat("a", MaxLayerBytes+1))
	if _, err := LoadCodingStandards(LoadOptions{Workdir: bigRepo}); err == nil {
		t.Fatal("expected max size error")
	}

	// Invalid UTF-8 rejection.
	badUTF8Repo := t.TempDir()
	writeTestFile(t, filepath.Join(badUTF8Repo, ".bsq", "standards.md"), string([]byte{0xff, 0xfe, 0xfd}))
	if _, err := LoadCodingStandards(LoadOptions{Workdir: badUTF8Repo}); err == nil {
		t.Fatal("expected invalid UTF-8 error")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestAnalyzeAndInitInfraPatternsAndNoClobber(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "infra", "main.tf"), "terraform {}\n")
	writeTestFile(t, filepath.Join(dir, "tofu", "main.tofu"), "terraform {}\n")
	writeTestFile(t, filepath.Join(dir, "cdk.json"), `{"app":"npx ts-node bin/app.ts"}`+"\n")
	writeTestFile(t, filepath.Join(dir, "template.yaml"), "AWSTemplateFormatVersion: '2010-09-09'\n")
	writeTestFile(t, filepath.Join(dir, "Dockerfile"), "FROM golang:1.24-alpine\nUSER 65532:65532\n")
	writeTestFile(t, filepath.Join(dir, "docker-compose.yml"), "services: {}\n")
	writeTestFile(t, filepath.Join(dir, "wrangler.toml"), "name = \"edge-worker\"\n")
	writeTestFile(t, filepath.Join(dir, "fly.toml"), "app = \"my-app\"\n")
	writeTestFile(t, filepath.Join(dir, "vercel.json"), "{}\n")
	writeTestFile(t, filepath.Join(dir, "railway.json"), "{}\n")
	writeTestFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml"), "name: ci\n")
	writeTestFile(t, filepath.Join(dir, ".githooks", "pre-push"), "#!/bin/sh\ngo test ./...\n")

	rep, err := Analyze(dir, ModeAuto)
	if err != nil {
		t.Fatalf("Analyze failed: %v", err)
	}
	if len(rep.EffectiveModes) != 1 || rep.EffectiveModes[0] != ModeCode {
		t.Fatalf("expected [code], got %v", rep.EffectiveModes)
	}
	if rep.Infra == nil {
		t.Fatal("expected non-nil Infra report")
	}
	for _, wantIaC := range []string{"aws-cdk", "aws-sam", "opentofu", "terraform"} {
		assertContains(t, rep.Infra.IaCTools, wantIaC)
	}
	for _, wantContainer := range []string{"dockerfile", "docker-compose"} {
		assertContains(t, rep.Infra.Containers, wantContainer)
	}
	for _, wantPlatform := range []string{"cloudflare-wrangler", "fly-io", "railway", "vercel"} {
		assertContains(t, rep.Infra.Platforms, wantPlatform)
	}
	for _, wantDir := range []string{"infra", "tofu"} {
		assertContains(t, rep.Infra.InfraDirs, wantDir)
	}
	assertContains(t, rep.Infra.LocalHooks, ".githooks/pre-push")
	assertContains(t, rep.CIWorkflows, ".github/workflows/ci.yml")
	assertContains(t, rep.RecommendedSkills, "devops")

	// Hand-edited standards file must never be clobbered without Force.
	handEdited := "# Custom Hand-Edited Standards\n\nDo not overwrite me.\n"
	stdPath := filepath.Join(dir, ".bsq", "standards.md")
	writeTestFile(t, stdPath, handEdited)

	if _, err := Init(InitOptions{Workdir: dir, Mode: ModeAuto}); err == nil {
		t.Fatal("expected no-clobber error when .bsq/standards.md already exists")
	}
	gotAfterNoClobber, err := os.ReadFile(stdPath)
	if err != nil {
		t.Fatalf("read .bsq/standards.md: %v", err)
	}
	if string(gotAfterNoClobber) != handEdited {
		t.Fatalf("hand-edited standards.md was clobbered: got %q", string(gotAfterNoClobber))
	}

	// Stdout mode emits the infra section without touching disk.
	stdoutRes, err := Init(InitOptions{Workdir: dir, Mode: ModeAuto, Stdout: true})
	if err != nil {
		t.Fatalf("Stdout Init failed: %v", err)
	}
	if len(stdoutRes.Files) != 1 || !strings.Contains(stdoutRes.Files[0].Content, "## Infrastructure & CI/CD") {
		t.Fatalf("expected Infrastructure & CI/CD section in generated standards, got %+v", stdoutRes.Files)
	}
	for _, expected := range []string{"terraform", "cloudflare-wrangler", "fly-io", ".githooks/pre-push"} {
		if !strings.Contains(stdoutRes.Files[0].Content, expected) {
			t.Fatalf("expected %q in generated standards:\n%s", expected, stdoutRes.Files[0].Content)
		}
	}
}

func assertContains(t *testing.T, items []string, want string) {
	t.Helper()
	for _, item := range items {
		if item == want {
			return
		}
	}
	t.Fatalf("expected %v to contain %q", items, want)
}
