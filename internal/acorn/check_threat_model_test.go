package acorn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadBuiltinThreatModelCartridge(t *testing.T) {
	a, err := Load("threat-model", LoadOptions{})
	if err != nil {
		t.Fatalf("Load(threat-model) error = %v", err)
	}
	if a == nil {
		t.Fatal("Load(threat-model) returned nil")
	}
	if a.Source != SourceBuiltin {
		t.Errorf("Source = %q, want %q", a.Source, SourceBuiltin)
	}
	if a.Manifest.Name != "security" {
		t.Errorf("Manifest.Name = %q, want security", a.Manifest.Name)
	}
	if a.LoadedViaAlias != "threat-model" {
		t.Errorf("LoadedViaAlias = %q, want threat-model", a.LoadedViaAlias)
	}
	if a.Manifest.Version != "0.9.0" {
		t.Errorf("Manifest.Version = %q, want 0.9.0", a.Manifest.Version)
	}
	if a.Manifest.ArtifactMode != ArtifactModeDocument {
		t.Errorf("Manifest.ArtifactMode = %q, want document", a.Manifest.ArtifactMode)
	}
	if !a.Manifest.GrantDefaults.ReadOnlyRepo {
		t.Error("GrantDefaults.ReadOnlyRepo = false, want true")
	}
	if a.Manifest.GrantDefaults.AllowWebResearch {
		t.Error("GrantDefaults.AllowWebResearch = true, want false")
	}
	wantGlobs := []string{"security/**", "docs/decisions/sdr/**", "docs/requirements/non-functional/**"}
	if len(a.Manifest.GrantDefaults.AllowedWriteGlobs) != len(wantGlobs) {
		t.Errorf("GrantDefaults.AllowedWriteGlobs = %v, want %v", a.Manifest.GrantDefaults.AllowedWriteGlobs, wantGlobs)
	} else {
		for i := range wantGlobs {
			if a.Manifest.GrantDefaults.AllowedWriteGlobs[i] != wantGlobs[i] {
				t.Errorf("GrantDefaults.AllowedWriteGlobs[%d] = %q, want %q", i, a.Manifest.GrantDefaults.AllowedWriteGlobs[i], wantGlobs[i])
			}
		}
	}
	if a.Manifest.Backfill == nil || strings.TrimSpace(a.Manifest.Backfill.Prompt) == "" {
		t.Error("expected non-nil BackfillSpec with non-empty Prompt on threat-model")
	}
	if a.Manifest.Verify.EffectiveRevertCheck(a.Manifest.ArtifactMode) {
		t.Error("EffectiveRevertCheck = true, want false")
	}
	if len(a.Manifest.Verify.Layer1Commands) != 2 {
		t.Fatalf("len(Layer1Commands) = %d, want 2", len(a.Manifest.Verify.Layer1Commands))
	}
	if a.Manifest.Verify.Layer1Commands[0].Name != "security-check" || a.Manifest.Verify.Layer1Commands[0].Severity != "blocking" {
		t.Errorf("Layer1Commands[0] = %+v", a.Manifest.Verify.Layer1Commands[0])
	}
	if a.Manifest.Verify.Layer1Commands[1].Name != "oscal-cli" || !a.Manifest.Verify.Layer1Commands[1].Optional || !a.Manifest.Verify.Layer1Commands[1].SkipIfMissing {
		t.Errorf("Layer1Commands[1] = %+v", a.Manifest.Verify.Layer1Commands[1])
	}

	for _, role := range ValidPersonaRoles {
		if strings.TrimSpace(a.Personas[role]) == "" {
			t.Errorf("missing or empty persona %q", role)
		}
	}
	if strings.TrimSpace(a.CriticRubric) == "" {
		t.Error("missing or empty CriticRubric")
	}
	if len(a.Skills) != 2 {
		t.Fatalf("len(Skills) = %d, want 2", len(a.Skills))
	}
	skillNames := map[string]bool{}
	for _, s := range a.Skills {
		skillNames[s.Name] = true
		if len(s.Files["SKILL.md"]) == 0 {
			t.Errorf("skill %q missing SKILL.md", s.Name)
		}
	}
	if !skillNames["mermaid-dfd"] || !skillNames["agentic-threat-model"] {
		t.Errorf("unexpected skill names: %v", skillNames)
	}
}

func TestCheckThreatModel_NoSecurityDir(t *testing.T) {
	dir := t.TempDir()
	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected nil/empty diagnostics, got %v", diags)
	}
}

func TestCheckThreatModel_ValidArtefacts(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "internal/auth/jwt.go"), "package auth\n\nfunc Verify() bool {\n\treturn true\n}\n")
	writeTestFile(t, filepath.Join(dir, "security/threats/api.md"), `# API Threats
- Anchor 1: `+"`internal/auth/jwt.go:3`"+`
- Anchor 2: `+"`internal/auth/jwt.go:3-5`"+`
- Anchor 3: [jwt.go](internal/auth/jwt.go#L1)
- Anchor 4: [jwt.go](internal/auth/jwt.go#L2-L4)
- MITRE ATT&CK: T1059
- ATT&CK: T1059.001
- MITRE ATLAS: AML.T0051
- ATLAS: AML.T0051.000
- Non-anchors ignored: https://example.com:8443/docs and meeting at 12:30 and `+"`localhost:8080`"+`
`)
	writeTestFile(t, filepath.Join(dir, "security/sarif/findings.sarif.json"), `{
  "version": "2.1.0",
  "runs": [
    {
      "tool": { "driver": { "name": "threat-model" } },
      "results": [
        { "ruleId": "ASI01", "message": { "text": "Prompt injection via untrusted input" } }
      ]
    }
  ]
}`)

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected zero diagnostics, got: %v", diags)
	}
}

func TestCheckThreatModel_SARIFViolations(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "security/sarif/bad_json.sarif"), `{not valid json`)
	writeTestFile(t, filepath.Join(dir, "security/sarif/bad_schema.sarif.json"), `{
  "version": "2.0.0",
  "runs": [
    {
      "tool": { "driver": { "name": "" } },
      "results": [
        { "ruleId": "", "message": { "text": "" } }
      ]
    }
  ]
}`)

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		"security/sarif/bad_json.sarif:1:1: blocking: invalid SARIF 2.1.0 JSON",
		`security/sarif/bad_schema.sarif.json:1:1: blocking: SARIF version must be "2.1.0"`,
		"security/sarif/bad_schema.sarif.json:1:1: blocking: SARIF runs[0].tool.driver.name must be a non-empty string",
		"security/sarif/bad_schema.sarif.json:1:1: blocking: SARIF runs[0].results[0].ruleId must be a non-empty string",
		"security/sarif/bad_schema.sarif.json:1:1: blocking: SARIF runs[0].results[0].message.text must be a non-empty string",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckThreatModel_MitreAndAnchorViolations(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "cmd/app/main.go"), "package main\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(dir, "security/threats/broken.md"), `# Broken
Line 2: MITRE ATT&CK: T105
Line 3: ATLAS: AML.T005
Line 4: standalone AML.T99 token
Line 5: missing file `+"`cmd/app/missing.go:10`"+`
Line 6: out of bounds `+"`cmd/app/main.go:99`"+`
Line 7: inverted range `+"`cmd/app/main.go:2-1`"+`
Line 8: traversal `+"`../outside.go:1`"+`
Line 9: link oob [main.go](cmd/app/main.go#L50)
`)

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`security/threats/broken.md:2:1: blocking: malformed MITRE ATT&CK technique ID "T105"`,
		`security/threats/broken.md:3:1: blocking: malformed MITRE ATLAS technique ID "AML.T005"`,
		`security/threats/broken.md:4:1: blocking: malformed MITRE ATLAS technique ID "AML.T99"`,
		`security/threats/broken.md:5:1: blocking: code anchor "cmd/app/missing.go" references missing file`,
		`security/threats/broken.md:6:1: blocking: code anchor cmd/app/main.go:99 out of bounds`,
		`security/threats/broken.md:7:1: blocking: code anchor cmd/app/main.go:2-1 has inverted line range`,
		`security/threats/broken.md:8:1: blocking: code anchor "../outside.go" escapes repository root`,
		`security/threats/broken.md:9:1: blocking: code anchor cmd/app/main.go:50 out of bounds`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckThreatModel_RejectsSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.md")
	writeTestFile(t, outsideFile, "secret")

	dir := t.TempDir()
	secDir := filepath.Join(dir, "security")
	if err := os.MkdirAll(secDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(secDir, "escape.md")); err != nil {
		t.Skipf("symlink not supported (#281): %v", err)
	}

	_, err := CheckThreatModel(dir)
	if err == nil {
		t.Fatal("expected error for symlink escaping workdir, got nil")
	}
	if !strings.Contains(err.Error(), "escapes workdir") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCheckThreatModel_YAMLAnchors(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "internal/auth/jwt.go"), "package auth\n\nfunc Verify() bool {\n\treturn true\n}\n")

	// Valid YAML anchors (plain, quoted, backticked, parenthesised) and ignored non-repo tokens.
	writeTestFile(t, filepath.Join(dir, "security/threats/valid.yaml"), `zone: auth
threats:
  - id: TM-AUTH-001
    anchors:
      - internal/auth/jwt.go:3
      - "internal/auth/jwt.go:3-5"
      - 'internal/auth/jwt.go:1-2'
      - `+"`internal/auth/jwt.go:4`"+`
    description: >
      See (internal/auth/jwt.go:3-5) for token validation.
      Ignore https://example.com:8443/docs, http://localhost:8080/health,
      meeting at 12:34, and ISO timestamp 2026-12-10T20:34:53Z.
`)

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error for valid YAML: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for valid YAML, got: %v", diags)
	}

	// Broken YAML anchors: missing file, out-of-bounds line, inverted range, path traversal.
	writeTestFile(t, filepath.Join(dir, "security/threats/broken.yml"), `zone: auth
threats:
  - id: TM-AUTH-002
    anchors:
      - internal/auth/missing.go:10
      - "internal/auth/jwt.go:99"
      - internal/auth/jwt.go:4-2
      - ../outside.go:1
`)

	diags, err = CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error for broken YAML: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`security/threats/broken.yml:5:1: blocking: code anchor "internal/auth/missing.go" references missing file`,
		`security/threats/broken.yml:6:1: blocking: code anchor internal/auth/jwt.go:99 out of bounds`,
		`security/threats/broken.yml:7:1: blocking: code anchor internal/auth/jwt.go:4-2 has inverted line range`,
		`security/threats/broken.yml:8:1: blocking: code anchor "../outside.go" escapes repository root`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckThreatModel_SARIFPhysicalLocations(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "internal/auth/jwt.go"), "package auth\n\nfunc Verify() bool {\n\treturn true\n}\n")

	// Valid SARIF locations: with region, with range, and without region.
	writeTestFile(t, filepath.Join(dir, "security/sarif/valid.sarif.json"), `{
  "version": "2.1.0",
  "runs": [
    {
      "tool": { "driver": { "name": "threat-model" } },
      "results": [
        {
          "ruleId": "TM-001",
          "message": { "text": "Valid single line" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" }, "region": { "startLine": 3 } } }]
        },
        {
          "ruleId": "TM-002",
          "message": { "text": "Valid line range" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" }, "region": { "startLine": 3, "endLine": 5 } } }]
        },
        {
          "ruleId": "TM-003",
          "message": { "text": "Valid file-only location" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" } } }]
        }
      ]
    }
  ]
}`)

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error for valid SARIF locations: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for valid SARIF locations, got: %v", diags)
	}

	// Broken SARIF locations: missing URI, out-of-bounds startLine/endLine, inverted range, path traversal.
	writeTestFile(t, filepath.Join(dir, "security/sarif/broken.sarif.json"), `{
  "version": "2.1.0",
  "runs": [
    {
      "tool": { "driver": { "name": "threat-model" } },
      "results": [
        {
          "ruleId": "TM-001",
          "message": { "text": "Missing file" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/missing.go" }, "region": { "startLine": 1 } } }]
        },
        {
          "ruleId": "TM-002",
          "message": { "text": "Out of bounds startLine" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" }, "region": { "startLine": 99 } } }]
        },
        {
          "ruleId": "TM-003",
          "message": { "text": "Out of bounds endLine" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" }, "region": { "startLine": 2, "endLine": 99 } } }]
        },
        {
          "ruleId": "TM-004",
          "message": { "text": "Inverted range" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "internal/auth/jwt.go" }, "region": { "startLine": 4, "endLine": 2 } } }]
        },
        {
          "ruleId": "TM-005",
          "message": { "text": "Path traversal" },
          "locations": [{ "physicalLocation": { "artifactLocation": { "uri": "../outside.go" } } }]
        }
      ]
    }
  ]
}`)

	diags, err = CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error for broken SARIF locations: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`security/sarif/broken.sarif.json:1:1: blocking: code anchor "internal/auth/missing.go" references missing file`,
		`security/sarif/broken.sarif.json:1:1: blocking: code anchor internal/auth/jwt.go:99 out of bounds`,
		`security/sarif/broken.sarif.json:1:1: blocking: code anchor internal/auth/jwt.go:2-99 out of bounds`,
		`security/sarif/broken.sarif.json:1:1: blocking: code anchor internal/auth/jwt.go:4-2 has inverted line range`,
		`security/sarif/broken.sarif.json:1:1: blocking: code anchor "../outside.go" escapes repository root`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckThreatModel_ValidatesSDRDocs(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "auth.go"), "package auth\nfunc Verify() {}\n")

	writeTestFile(t, filepath.Join(dir, "docs/decisions/sdr/SDR-0001-jwt.md"),
		"---\nid: SDR-0001\ntitle: JWT Signing\nstatus: accepted\ndate: 2026-12-11\nowners: [sec]\nrisk_level: high\nthreats: [STRIDE:S, T1078]\ncontrols: [ed25519-verify]\nlinks: [NFR-001]\n---\nVerified in `auth.go:2`.\n")

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for valid SDR, got:\n%s", strings.Join(diags, "\n"))
	}

	// Add invalid SDR missing threats/controls
	writeTestFile(t, filepath.Join(dir, "docs/decisions/sdr/SDR-0002-bad.md"),
		"---\nid: SDR-0002\ntitle: Bad SDR\nstatus: proposed\ndate: 2026-12-11\nowners: [sec]\n---\nMissing threats.\n")

	diags, err = CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{
		`docs/decisions/sdr/SDR-0002-bad.md:1:1: blocking: SDR missing required frontmatter field "threats"`,
		`docs/decisions/sdr/SDR-0002-bad.md:1:1: blocking: SDR missing required frontmatter field "controls"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing diagnostic %q in:\n%s", want, joined)
		}
	}
}

func TestCheckThreatModel_DeduplicatesDuplicateAnchorDiags(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "auth.go"), "package auth\nfunc Verify() {}\n")
	writeTestFile(t, filepath.Join(dir, "docs/decisions/sdr/SDR-0003-dup.md"),
		"---\nid: SDR-0003\ntitle: Dup\nstatus: proposed\ndate: 2026-12-11\nowners: [sec]\nrisk_level: high\nthreats: [T1078]\ncontrols: [gate]\nsource: backfill\ninferred: true\nconfidence: high\nevidence:\n  - \"auth.go:1-99\"\n---\nRefers to `auth.go:1-99`.\n")

	diags, err := CheckThreatModel(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(diags) != 1 {
		t.Fatalf("expected 1 deduplicated diagnostic, got %d:\n%s", len(diags), strings.Join(diags, "\n"))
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
