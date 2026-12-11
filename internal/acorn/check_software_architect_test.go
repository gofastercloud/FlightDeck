package acorn

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSoftwareArchitectCartridgeLoads(t *testing.T) {
	a, err := Load("software-architect", LoadOptions{XDGConfigHome: t.TempDir()})
	if err != nil {
		t.Fatalf("Load(software-architect) error = %v", err)
	}
	if a == nil {
		t.Fatal("Load(software-architect) returned nil")
	}
	if a.Manifest.Name != "architect" {
		t.Errorf("Manifest.Name = %q, want architect", a.Manifest.Name)
	}
	if a.LoadedViaAlias != "software-architect" {
		t.Errorf("LoadedViaAlias = %q, want software-architect", a.LoadedViaAlias)
	}
	if a.Manifest.ArtifactMode != ArtifactModeDocument {
		t.Errorf("ArtifactMode = %q, want %q", a.Manifest.ArtifactMode, ArtifactModeDocument)
	}
	if !a.Manifest.GrantDefaults.ReadOnlyRepo {
		t.Error("GrantDefaults.ReadOnlyRepo = false, want true")
	}
	if a.Manifest.GrantDefaults.AllowWebResearch {
		t.Error("GrantDefaults.AllowWebResearch = true, want false")
	}
	wantGlobs := []string{
		"architecture/**",
		"docs/requirements/functional/**",
		"docs/requirements/non-functional/**",
		"docs/decisions/adr/**",
	}
	if !slices.Equal(a.Manifest.GrantDefaults.AllowedWriteGlobs, wantGlobs) {
		t.Errorf("AllowedWriteGlobs = %v, want %v", a.Manifest.GrantDefaults.AllowedWriteGlobs, wantGlobs)
	}
	if a.Manifest.Backfill == nil || strings.TrimSpace(a.Manifest.Backfill.Prompt) == "" {
		t.Error("expected non-nil BackfillSpec with non-empty Prompt on software-architect")
	}
	if !slices.Equal(a.Manifest.GrantDefaults.LockedGlobs, []string{"architecture/principles.md", "architecture/tech-radar.md"}) {
		t.Errorf("LockedGlobs = %v, want [architecture/principles.md architecture/tech-radar.md]", a.Manifest.GrantDefaults.LockedGlobs)
	}
	if a.Manifest.Verify.EffectiveRevertCheck(ArtifactModeDocument) {
		t.Error("EffectiveRevertCheck = true, want false")
	}
	if len(a.Manifest.Verify.Layer1Commands) == 0 || a.Manifest.Verify.Layer1Commands[0].Name != "architect-check" {
		t.Errorf("unexpected Layer1Commands: %+v", a.Manifest.Verify.Layer1Commands)
	}

	skillNames := make(map[string]bool)
	for _, sk := range a.Skills {
		skillNames[sk.Name] = true
	}
	for _, want := range []string{
		"c4-architecture-diagrams",
		"togaf-viewpoints-nfrs",
		"sabsa-trust-boundaries",
		"madr-decision-records",
	} {
		if !skillNames[want] {
			t.Errorf("missing expected skill %q (got %v)", want, skillNames)
		}
	}

	rep, err := VerifyInstalled("software-architect", LoadOptions{XDGConfigHome: t.TempDir()})
	if err != nil {
		t.Fatalf("VerifyInstalled(software-architect) error = %v", err)
	}
	if !rep.Passed {
		t.Fatalf("VerifyInstalled(software-architect) failed: %+v", rep.Issues)
	}
}

func TestCheckSoftwareArchitect_NoArchitectureDir(t *testing.T) {
	dir := t.TempDir()
	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected nil/empty diagnostics, got %v", diags)
	}
}

func TestCheckSoftwareArchitect_EmptyArchitectureDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "architecture"), 0o755); err != nil {
		t.Fatalf("mkdir architecture: %v", err)
	}

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		"architecture/README.md:1:1: blocking: missing or empty architecture/README.md",
		"architecture/diagrams:1:1: blocking: at least one Mermaid diagram (*.mmd) is required under architecture/diagrams/",
		"architecture/adrs:1:1: blocking: at least one ADR (ADR-*.md) is required under architecture/adrs/",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckSoftwareArchitect_ValidTree(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "internal/daemon/server.go"), "package daemon\n\nfunc Start() error {\n\treturn nil\n}\n")
	writeTestFile(t, filepath.Join(dir, "architecture/README.md"), `# System Architecture

Grounded at `+"`internal/daemon/server.go:3-5`"+`.

`+"```mermaid"+`
sequenceDiagram
  autonumber
  CLI->>Daemon: Start()
  alt ready
    Daemon-->>CLI: OK
  end
`+"```"+`
`)
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/01-c4-context.mmd"), `flowchart LR
  subgraph tb_local["Local Workstation"]
    cli["bsq CLI (Go)"]
    daemon["bsq Daemon"]
  end
  cli -->|"Unix socket"| daemon
`)
	writeTestFile(t, filepath.Join(dir, "architecture/adrs/ADR-001-local-ipc.md"), `# ADR-001: Local Unix Socket IPC

## Context
The CLI communicates with the daemon (`+"`internal/daemon/server.go:3`"+`).

## Decision
Use a local Unix domain socket with peer-UID checks.

## Consequences
Low latency and zero external port exposure; requires socket cleanup on crash.

## Alternatives Considered
Loopback TCP was rejected to avoid local port conflicts and CSRF exposure.
`)

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics, got:\n%s", strings.Join(diags, "\n"))
	}
}

func TestCheckSoftwareArchitect_MermaidViolations(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "architecture/README.md"), "# Arch\n\n```mermaid\nflowchart TD\n  A[\"unclosed]\n  A -->\n```\n")
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/01-bad-header.mmd"), "notADiagram\n  A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/02-unbalanced.mmd"), "flowchart LR\n  subgraph sg1[\"Zone\"]\n    A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/adrs/ADR-001-ok.md"), "## Context\nC\n## Decision\nD\n## Consequences\nCo\n## Alternatives Considered\nA\n")

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		"architecture/diagrams/01-bad-header.mmd:1:1: blocking: invalid or unsupported Mermaid diagram header",
		"architecture/diagrams/02-unbalanced.mmd:2:1: blocking: unclosed \"subgraph\" block",
		"architecture/README.md:5:1: blocking: unclosed double quote in Mermaid statement",
		"architecture/README.md:6:1: blocking: dangling Mermaid arrow \"-->\" missing target node",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected diagnostic containing %q in:\n%s", want, joined)
		}
	}
}

func TestCheckSoftwareArchitect_UnclosedFence(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "architecture/README.md"), "# Arch\n\n```mermaid\nflowchart LR\n  A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/01-ok.mmd"), "flowchart LR\n  A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/adrs/ADR-001-ok.md"), "## Context\nC\n## Decision\nD\n## Consequences\nCo\n## Alternatives Considered\nA\n")

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "unclosed fenced code block") {
		t.Fatalf("expected unclosed fenced code block diagnostic, got %v", diags)
	}
}

func TestCheckSoftwareArchitect_ADRMisingAndEmptySections(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "architecture/README.md"), "# Arch\n")
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/01-ok.mmd"), "flowchart LR\n  A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/adrs/ADR-001-incomplete.md"), `# ADR-001: Incomplete

## Context
Real context.

## Decision

## Consequences
Some consequences.
`)

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`architecture/adrs/ADR-001-incomplete.md:6:1: blocking: ADR section "Decision" must have a non-empty body`,
		`architecture/adrs/ADR-001-incomplete.md:1:1: blocking: ADR missing required section "Alternatives Considered"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckSoftwareArchitect_AnchorsAndSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	writeTestFile(t, outsideFile, "package secret\n")

	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
	if err := os.Symlink(outside, filepath.Join(dir, "linked-dir")); err != nil {
		t.Fatalf("symlink linked-dir: %v", err)
	}
	writeTestFile(t, filepath.Join(dir, "architecture/README.md"), `# Arch
- Missing: `+"`missing.go:1`"+`
- Out of range: `+"`main.go:99`"+`
- Escaped: `+"`linked-dir/secret.go:1`"+`
- Traversal: `+"`../outside.go:1`"+`
`)
	writeTestFile(t, filepath.Join(dir, "architecture/diagrams/01-ok.mmd"), "flowchart LR\n  A --> B\n")
	writeTestFile(t, filepath.Join(dir, "architecture/adrs/ADR-001-ok.md"), "## Context\nC\n## Decision\nD\n## Consequences\nCo\n## Alternatives Considered\nA\n")

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`code anchor "missing.go" references missing file`,
		`code anchor main.go:99 out of bounds`,
		`escapes repository root via symlink`,
		`escapes repository root`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected diagnostic containing %q in:\n%s", want, joined)
		}
	}
}

func TestCheckSoftwareArchitect_RejectsArchDirSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "README.md"), "# Outside\n")

	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "architecture")); err != nil {
		t.Fatalf("symlink architecture: %v", err)
	}

	if _, err := CheckSoftwareArchitect(dir); err == nil {
		t.Fatal("expected error for architecture symlink escaping workdir, got nil")
	}
}

func TestCheckSoftwareArchitect_ValidatesGovernanceDocs(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")

	// Valid FR, NFR, and ADR under docs/
	writeTestFile(t, filepath.Join(dir, "docs/requirements/functional/FR-001-cli.md"),
		"---\nid: FR-001\ntitle: CLI\nstatus: accepted\ndate: 2026-12-11\nowners: [eng]\n---\nImplemented in `main.go:2`.\n")
	writeTestFile(t, filepath.Join(dir, "docs/requirements/non-functional/NFR-001-speed.md"),
		"---\nid: NFR-001\ntitle: Speed\nstatus: proposed\ndate: 2026-12-11\nowners: [eng]\nsource: backfill\ninferred: true\nconfidence: high\nevidence: [main.go:1]\n---\nFast.\n")
	writeTestFile(t, filepath.Join(dir, "docs/decisions/adr/ADR-0001-stdlib.md"),
		"---\nid: ADR-0001\ntitle: Stdlib\nstatus: accepted\ndate: 2026-12-11\nowners: [arch]\n---\nPure Go.\n")

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for valid governance docs, got:\n%s", strings.Join(diags, "\n"))
	}

	// Add an invalid backfill FR claiming accepted + broken anchor
	writeTestFile(t, filepath.Join(dir, "docs/requirements/functional/FR-002-bad.md"),
		"---\nid: FR-002\ntitle: Bad Backfill\nstatus: accepted\ndate: 2026-12-11\nowners: [eng]\nsource: backfill\ninferred: true\nconfidence: high\nevidence: [missing.go:1]\n---\n")

	diags, err = CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`docs/requirements/functional/FR-002-bad.md:1:1: blocking: backfill document must have status "proposed" until reviewed`,
		`docs/requirements/functional/FR-002-bad.md:1:1: blocking: code anchor "missing.go" references missing file`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected diagnostic containing %q in:\n%s", want, joined)
		}
	}
}

func TestCheckSoftwareArchitect_DeduplicatesDuplicateAnchorDiags(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(dir, "docs/requirements/non-functional/NFR-103-dup.md"),
		"---\nid: NFR-103\ntitle: Dup\nstatus: proposed\ndate: 2026-12-11\nowners: [eng]\nsource: backfill\ninferred: true\nconfidence: high\nevidence:\n  - \"main.go:1-99\"\n---\nRefers to `main.go:1-99`.\n")

	diags, err := CheckSoftwareArchitect(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 1 {
		t.Fatalf("expected 1 deduplicated diagnostic, got %d:\n%s", len(diags), strings.Join(diags, "\n"))
	}
}
