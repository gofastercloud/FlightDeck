package acorn

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadEmptyNameZeroSideEffects(t *testing.T) {
	work := t.TempDir()
	got, err := Load("   ", LoadOptions{
		OrgPackDir:    work,
		XDGConfigHome: work,
	})
	if err != nil {
		t.Fatalf("Load empty returned error: %v", err)
	}
	if got != nil {
		t.Fatalf("Load empty = %+v, want nil", got)
	}

	synced, err := SyncSkills(nil, work, filepath.Join(work, "cache"))
	if err != nil {
		t.Fatalf("SyncSkills(nil) error: %v", err)
	}
	if len(synced) != 0 {
		t.Fatalf("SyncSkills(nil) = %v, want empty", synced)
	}
	if _, err := os.Stat(filepath.Join(work, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("expected no .agents dir created, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("expected no .claude dir created, stat err = %v", err)
	}
}

func TestValidateNameRejectsInvalidAndTraversal(t *testing.T) {
	valid := []string{"a", "press", "threat-model", "studio_v1", "a0-b_1"}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) unexpected error: %v", name, err)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"../etc",
		"a/b",
		`a\b`,
		"UPPER",
		"Threat-Model",
		"-leading-dash",
		"_leading_under",
		"foo\x00bar",
		"foo\nbar",
		strings.Repeat("a", 65),
	}
	for _, name := range invalid {
		if err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) expected error, got nil", name)
		}
		if _, err := Load(name, LoadOptions{}); name != "" && err == nil {
			t.Errorf("Load(%q) expected error, got nil", name)
		}
	}
}

func TestThreeTierResolutionAndXDG(t *testing.T) {
	tmp := t.TempDir()
	orgDir := filepath.Join(tmp, "org")
	xdgDir := filepath.Join(tmp, "xdg")
	homeDir := filepath.Join(tmp, "home")

	writeCartridge(t, filepath.Join(orgDir, "acorns", "alpha"), `{"name":"alpha","version":"org-1","artifact_mode":"document"}`)
	writeCartridge(t, filepath.Join(xdgDir, "bsq", "acorns", "alpha"), `{"name":"alpha","version":"user-xdg"}`)
	writeCartridge(t, filepath.Join(xdgDir, "bsq", "acorns", "beta"), `{"name":"beta","version":"user-xdg"}`)
	writeCartridge(t, filepath.Join(homeDir, ".config", "bsq", "acorns", "gamma"), `{"name":"gamma","version":"user-home"}`)

	builtin := fstest.MapFS{
		"alpha/acorn.json": {Data: []byte(`{"name":"alpha","version":"builtin"}`)},
		"beta/acorn.json":  {Data: []byte(`{"name":"beta","version":"builtin"}`)},
		"delta/acorn.json": {Data: []byte(`{"name":"delta","version":"builtin","artifact_mode":"proof"}`)},
		"delta/skills/check/SKILL.md": {
			Data: []byte("# Check skill\n"),
		},
	}

	// Org overrides user & builtin.
	got, err := Load("alpha", LoadOptions{
		OrgPackDir:    orgDir,
		XDGConfigHome: xdgDir,
		HomeDir:       homeDir,
		BuiltinFS:     builtin,
	})
	if err != nil {
		t.Fatalf("Load(alpha) error: %v", err)
	}
	if got.Source != SourceOrg || got.Manifest.Version != "org-1" {
		t.Fatalf("alpha = (%s, %s), want (org, org-1)", got.Source, got.Manifest.Version)
	}

	// User overrides builtin via XDG_CONFIG_HOME env fallback.
	got, err = Load("beta", LoadOptions{
		OrgPackDir: orgDir,
		HomeDir:    homeDir,
		BuiltinFS:  builtin,
		Getenv: func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return xdgDir
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("Load(beta) error: %v", err)
	}
	if got.Source != SourceUser || got.Manifest.Version != "user-xdg" {
		t.Fatalf("beta = (%s, %s), want (user, user-xdg)", got.Source, got.Manifest.Version)
	}

	// HOME/.config fallback when XDG_CONFIG_HOME is unset.
	got, err = Load("gamma", LoadOptions{
		HomeDir:   homeDir,
		BuiltinFS: builtin,
		Getenv:    func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("Load(gamma) error: %v", err)
	}
	if got.Source != SourceUser || got.Manifest.Version != "user-home" {
		t.Fatalf("gamma = (%s, %s), want (user, user-home)", got.Source, got.Manifest.Version)
	}

	// Builtin fallback.
	got, err = Load("delta", LoadOptions{
		OrgPackDir:    orgDir,
		XDGConfigHome: xdgDir,
		HomeDir:       homeDir,
		BuiltinFS:     builtin,
	})
	if err != nil {
		t.Fatalf("Load(delta) error: %v", err)
	}
	if got.Source != SourceBuiltin || got.Manifest.ArtifactMode != ArtifactModeProof {
		t.Fatalf("delta = (%s, %s), want (builtin, proof)", got.Source, got.Manifest.ArtifactMode)
	}
	if len(got.Skills) != 1 || got.Skills[0].Name != "check" || len(got.Skills[0].Files["SKILL.md"]) == 0 {
		t.Fatalf("unexpected builtin skills: %+v", got.Skills)
	}
}

func TestSymlinkEscapeFailClosed(t *testing.T) {
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "acorn.json"), []byte(`{"name":"escape"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "skill", "SKILL.md"), []byte("# escape"), 0o644); err != nil {
		t.Fatal(err)
	}

	builtin := fstest.MapFS{
		"escape/acorn.json": {Data: []byte(`{"name":"escape"}`)},
	}

	// 1. Symlinked cartridge root escapes tier -> fail closed (do NOT fall through to builtin).
	orgDir := filepath.Join(tmp, "org-root-escape")
	if err := os.MkdirAll(filepath.Join(orgDir, "acorns"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(orgDir, "acorns", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("escape", LoadOptions{OrgPackDir: orgDir, BuiltinFS: builtin}); err == nil {
		t.Fatal("expected symlinked cartridge root to fail closed, got nil")
	}

	// 2. Symlinked acorn.json escapes cartridge -> fail closed.
	xdg1 := filepath.Join(tmp, "xdg-manifest-escape")
	c1 := filepath.Join(xdg1, "bsq", "acorns", "escape")
	if err := os.MkdirAll(c1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "acorn.json"), filepath.Join(c1, "acorn.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("escape", LoadOptions{XDGConfigHome: xdg1, BuiltinFS: builtin}); err == nil {
		t.Fatal("expected symlinked acorn.json to fail closed, got nil")
	}

	// 3. Symlinked persona escapes cartridge -> fail closed.
	xdg2 := filepath.Join(tmp, "xdg-persona-escape")
	c2 := filepath.Join(xdg2, "bsq", "acorns", "escape")
	writeCartridge(t, c2, `{"name":"escape"}`)
	if err := os.MkdirAll(filepath.Join(c2, "personas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(c2, "personas", "cto.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("escape", LoadOptions{XDGConfigHome: xdg2, BuiltinFS: builtin}); err == nil {
		t.Fatal("expected symlinked persona to fail closed, got nil")
	}

	// 4. Symlinked critic-rubric.md escapes cartridge -> fail closed.
	xdg3 := filepath.Join(tmp, "xdg-rubric-escape")
	c3 := filepath.Join(xdg3, "bsq", "acorns", "escape")
	writeCartridge(t, c3, `{"name":"escape"}`)
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(c3, "critic-rubric.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("escape", LoadOptions{XDGConfigHome: xdg3, BuiltinFS: builtin}); err == nil {
		t.Fatal("expected symlinked critic-rubric.md to fail closed, got nil")
	}

	// 5. Symlinked skills/<name>/SKILL.md escapes cartridge -> fail closed.
	xdg4 := filepath.Join(tmp, "xdg-skill-escape")
	c4 := filepath.Join(xdg4, "bsq", "acorns", "escape")
	writeCartridge(t, c4, `{"name":"escape"}`)
	if err := os.MkdirAll(filepath.Join(c4, "skills", "bad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "skill", "SKILL.md"), filepath.Join(c4, "skills", "bad", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("escape", LoadOptions{XDGConfigHome: xdg4, BuiltinFS: builtin}); err == nil {
		t.Fatal("expected symlinked SKILL.md to fail closed, got nil")
	}
}

func TestSizeCapsAndUTF8Rejection(t *testing.T) {
	tmp := t.TempDir()

	// Oversized manifest.
	xdg1 := filepath.Join(tmp, "xdg1")
	c1 := filepath.Join(xdg1, "bsq", "acorns", "big")
	if err := os.MkdirAll(c1, 0o755); err != nil {
		t.Fatal(err)
	}
	hugeManifest := `{"name":"big","description":"` + strings.Repeat("a", MaxManifestBytes) + `"}`
	if err := os.WriteFile(filepath.Join(c1, "acorn.json"), []byte(hugeManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("big", LoadOptions{XDGConfigHome: xdg1}); err == nil {
		t.Fatal("expected oversized manifest error")
	}

	// Oversized persona.
	xdg2 := filepath.Join(tmp, "xdg2")
	c2 := filepath.Join(xdg2, "bsq", "acorns", "bigp")
	writeCartridge(t, c2, `{"name":"bigp"}`)
	if err := os.MkdirAll(filepath.Join(c2, "personas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c2, "personas", "cos.md"), []byte(strings.Repeat("x", MaxPersonaBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("bigp", LoadOptions{XDGConfigHome: xdg2}); err == nil {
		t.Fatal("expected oversized persona error")
	}

	// Oversized critic-rubric.md.
	xdg3 := filepath.Join(tmp, "xdg3")
	c3 := filepath.Join(xdg3, "bsq", "acorns", "bigr")
	writeCartridge(t, c3, `{"name":"bigr"}`)
	if err := os.WriteFile(filepath.Join(c3, "critic-rubric.md"), []byte(strings.Repeat("r", MaxRubricBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("bigr", LoadOptions{XDGConfigHome: xdg3}); err == nil {
		t.Fatal("expected oversized rubric error")
	}

	// Invalid UTF-8 in persona.
	xdg4 := filepath.Join(tmp, "xdg4")
	c4 := filepath.Join(xdg4, "bsq", "acorns", "badutf8")
	writeCartridge(t, c4, `{"name":"badutf8"}`)
	if err := os.MkdirAll(filepath.Join(c4, "personas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c4, "personas", "builder.md"), []byte{0xff, 0xfe, 0xfd}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("badutf8", LoadOptions{XDGConfigHome: xdg4}); err == nil {
		t.Fatal("expected invalid UTF-8 persona error")
	}
}

func TestEffectiveRevertCheck(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }

	var def VerifyConfig
	if !def.EffectiveRevertCheck(ArtifactModeCode) {
		t.Fatal("expected ArtifactModeCode default revert check = true")
	}
	if !def.EffectiveRevertCheck("") {
		t.Fatal("expected empty ArtifactMode default revert check = true")
	}
	if def.EffectiveRevertCheck(ArtifactModeDocument) {
		t.Fatal("expected ArtifactModeDocument default revert check = false")
	}
	if def.EffectiveRevertCheck(ArtifactModeProof) {
		t.Fatal("expected ArtifactModeProof default revert check = false")
	}

	explicitFalse := VerifyConfig{RevertCheck: boolPtr(false)}
	if explicitFalse.EffectiveRevertCheck(ArtifactModeCode) {
		t.Fatal("expected explicit false override on code mode")
	}
	explicitTrue := VerifyConfig{RevertCheck: boolPtr(true)}
	if !explicitTrue.EffectiveRevertCheck(ArtifactModeDocument) {
		t.Fatal("expected explicit true override on document mode")
	}
}

func TestListDeduplicationAndOrdering(t *testing.T) {
	tmp := t.TempDir()
	orgDir := filepath.Join(tmp, "org")
	xdgDir := filepath.Join(tmp, "xdg")

	writeCartridge(t, filepath.Join(orgDir, "acorns", "zeta"), `{"name":"zeta","version":"org"}`)
	if err := os.WriteFile(filepath.Join(orgDir, "acorns", ".gitkeep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	writeCartridge(t, filepath.Join(xdgDir, "bsq", "acorns", "zeta"), `{"name":"zeta","version":"user"}`)
	writeCartridge(t, filepath.Join(xdgDir, "bsq", "acorns", "alpha"), `{"name":"alpha","version":"user"}`)

	builtin := fstest.MapFS{
		".gitkeep":         {Data: []byte("")},
		"alpha/acorn.json": {Data: []byte(`{"name":"alpha","version":"builtin"}`)},
		"beta/acorn.json":  {Data: []byte(`{"name":"beta","version":"builtin"}`)},
	}

	got, err := List(LoadOptions{
		OrgPackDir:    orgDir,
		XDGConfigHome: xdgDir,
		BuiltinFS:     builtin,
	})
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}

	want := []Summary{
		{Name: "alpha", Version: "user", Tier: TierCustom, ArtifactMode: ArtifactModeCode, Source: SourceUser},
		{Name: "beta", Version: "builtin", Tier: TierCore, ArtifactMode: ArtifactModeCode, Source: SourceBuiltin},
		{Name: "zeta", Version: "org", Tier: TierCustom, ArtifactMode: ArtifactModeCode, Source: SourceOrg},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %+v, want %+v", got, want)
	}

	// A builtin FS containing only .gitkeep should yield 0 summaries.
	emptyBuiltin, err := List(LoadOptions{
		XDGConfigHome: filepath.Join(tmp, "empty-xdg"),
		BuiltinFS:     fstest.MapFS{".gitkeep": {Data: []byte("")}},
	})
	if err != nil {
		t.Fatalf("List(empty builtin) error: %v", err)
	}
	if len(emptyBuiltin) != 0 {
		t.Fatalf("List(empty builtin) = %+v, want empty", emptyBuiltin)
	}
}

func TestSyncSkillsFSAndBuiltin(t *testing.T) {
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	cache := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Builtin MapFS materialisation + idempotency.
	builtin := fstest.MapFS{
		"demo/acorn.json": {Data: []byte(`{"name":"demo"}`)},
		"demo/skills/z-skill/SKILL.md": {
			Data: []byte("# Z Skill\n"),
		},
		"demo/skills/a-skill/SKILL.md": {
			Data: []byte("# A Skill\n"),
		},
		"demo/skills/a-skill/refs/notes.md": {
			Data: []byte("notes"),
		},
	}
	a, err := Load("demo", LoadOptions{BuiltinFS: builtin})
	if err != nil {
		t.Fatalf("Load(demo) error: %v", err)
	}

	synced, err := SyncSkills(a, work, cache)
	if err != nil {
		t.Fatalf("SyncSkills(builtin) error: %v", err)
	}
	if !reflect.DeepEqual(synced, []string{"a-skill", "z-skill"}) {
		t.Fatalf("synced = %v, want [a-skill z-skill]", synced)
	}

	cachedNote := filepath.Join(cache, "demo", "skills", "a-skill", "refs", "notes.md")
	if b, err := os.ReadFile(cachedNote); err != nil || string(b) != "notes" {
		t.Fatalf("cached file = %q, err=%v", string(b), err)
	}

	// Idempotent second run.
	if synced2, err := SyncSkills(a, work, cache); err != nil || !reflect.DeepEqual(synced2, synced) {
		t.Fatalf("second SyncSkills = (%v, %v), want (%v, nil)", synced2, err, synced)
	}

	// 2. Stale symlink replacement + FS source.
	staleTarget := filepath.Join(tmp, "stale")
	agentsLink := filepath.Join(work, ".agents", "skills", "fs-skill")
	if err := os.Symlink(staleTarget, agentsLink); err != nil {
		t.Fatal(err)
	}

	xdgDir := filepath.Join(tmp, "xdg")
	cDir := filepath.Join(xdgDir, "bsq", "acorns", "fsacorn")
	writeCartridge(t, cDir, `{"name":"fsacorn"}`)
	skillDir := filepath.Join(cDir, "skills", "fs-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# FS"), 0o644); err != nil {
		t.Fatal(err)
	}
	fsAcorn, err := Load("fsacorn", LoadOptions{XDGConfigHome: xdgDir})
	if err != nil {
		t.Fatalf("Load(fsacorn) error: %v", err)
	}
	if _, err := SyncSkills(fsAcorn, work, cache); err != nil {
		t.Fatalf("SyncSkills(fs) error: %v", err)
	}
	gotTarget, err := os.Readlink(agentsLink)
	if err != nil {
		t.Fatalf("Readlink error: %v", err)
	}
	if gotTarget != fsAcorn.Skills[0].Dir {
		t.Fatalf("symlink target = %q, want %q", gotTarget, fsAcorn.Skills[0].Dir)
	}

	// 3. Refusal to clobber non-symlink user directory.
	clobberWork := filepath.Join(tmp, "clobber-work")
	realDir := filepath.Join(clobberWork, ".claude", "skills", "fs-skill")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "custom.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkills(fsAcorn, clobberWork, cache); err == nil {
		t.Fatal("expected SyncSkills to refuse clobbering real directory")
	}
	if b, err := os.ReadFile(filepath.Join(realDir, "custom.txt")); err != nil || string(b) != "keep" {
		t.Fatalf("expected user file preserved, got %q, err=%v", string(b), err)
	}
}

func TestManifestValidation(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		wantErr  bool
	}{
		{
			name:     "valid-defaults",
			manifest: `{"verify":{"layer1_commands":[{"name":"lint","command":"echo"}]}}`,
			wantErr:  false,
		},
		{
			name:     "name-mismatch",
			manifest: `{"name":"other"}`,
			wantErr:  true,
		},
		{
			name:     "invalid-mode",
			manifest: `{"name":"invalid-mode","artifact_mode":"video"}`,
			wantErr:  true,
		},
		{
			name:     "unknown-field",
			manifest: `{"name":"unknown-field","unexpected":1}`,
			wantErr:  true,
		},
		{
			name:     "missing-cmd",
			manifest: `{"name":"missing-cmd","verify":{"layer1_commands":[{"name":"lint"}]}}`,
			wantErr:  true,
		},
		{
			name:     "invalid-severity",
			manifest: `{"name":"invalid-severity","verify":{"layer1_commands":[{"name":"lint","command":"echo","severity":"warn"}]}}`,
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				tc.name + "/acorn.json": {Data: []byte(tc.manifest)},
			}
			a, err := Load(tc.name, LoadOptions{BuiltinFS: fsys})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
			if a.Manifest.Name != tc.name {
				t.Fatalf("Manifest.Name = %q, want %q", a.Manifest.Name, tc.name)
			}
			if a.Manifest.ArtifactMode != ArtifactModeCode {
				t.Fatalf("ArtifactMode = %q, want %q", a.Manifest.ArtifactMode, ArtifactModeCode)
			}
			if a.Manifest.Verify.Layer1Commands[0].Severity != "blocking" {
				t.Fatalf("Severity = %q, want blocking", a.Manifest.Verify.Layer1Commands[0].Severity)
			}
		})
	}
}

func TestLoadBackfillSpecValidation(t *testing.T) {
	t.Run("valid backfill spec", func(t *testing.T) {
		fsys := fstest.MapFS{
			"gov/acorn.json": {
				Data: []byte(`{
					"name": "gov",
					"backfill": {
						"description": "Infer docs",
						"artifacts": ["docs/requirements/functional/FR-*.md"],
						"inputs": ["git log"],
						"provenance": ["source: backfill", "inferred: true"],
						"guardrails": ["never clobber existing docs"],
						"prompt": "Infer FR docs with provenance."
					}
				}`),
			},
		}
		a, err := Load("gov", LoadOptions{BuiltinFS: fsys})
		if err != nil {
			t.Fatalf("Load error = %v", err)
		}
		if a.Manifest.Backfill == nil {
			t.Fatal("expected non-nil Manifest.Backfill")
		}
		if a.Manifest.Backfill.Prompt != "Infer FR docs with provenance." {
			t.Errorf("Backfill.Prompt = %q", a.Manifest.Backfill.Prompt)
		}
		if len(a.Manifest.Backfill.Artifacts) != 1 || a.Manifest.Backfill.Artifacts[0] != "docs/requirements/functional/FR-*.md" {
			t.Errorf("Backfill.Artifacts = %v", a.Manifest.Backfill.Artifacts)
		}
	})

	t.Run("empty backfill prompt rejected", func(t *testing.T) {
		fsys := fstest.MapFS{
			"gov-bad/acorn.json": {
				Data: []byte(`{
					"name": "gov-bad",
					"backfill": {
						"description": "Missing prompt",
						"prompt": "   "
					}
				}`),
			},
		}
		if _, err := Load("gov-bad", LoadOptions{BuiltinFS: fsys}); err == nil {
			t.Fatal("expected error for empty backfill.prompt, got nil")
		}
	})
}

func TestManifestModelsParsingAndBuiltinDefaults(t *testing.T) {
	t.Run("omitted models preserves backwards compatibility", func(t *testing.T) {
		fsys := fstest.MapFS{
			"legacy/acorn.json": {Data: []byte(`{"name":"legacy","version":"1.0.0"}`)},
		}
		a, err := Load("legacy", LoadOptions{BuiltinFS: fsys})
		if err != nil {
			t.Fatalf("Load(legacy) error = %v", err)
		}
		if a.Manifest.Models != nil {
			t.Fatalf("expected nil Manifest.Models when omitted, got %+v", a.Manifest.Models)
		}
	})

	t.Run("valid models fields parsed", func(t *testing.T) {
		fsys := fstest.MapFS{
			"custom/acorn.json": {Data: []byte(`{
				"name": "custom",
				"models": {
					"cos": "Gemini 4 Neon (Medium)",
					"cto": "gemini-4-neon-high",
					"worker": "gemini-4-neon-medium",
					"critic": "anthropic/claude-sonnet-4"
				}
			}`)},
		}
		a, err := Load("custom", LoadOptions{BuiltinFS: fsys})
		if err != nil {
			t.Fatalf("Load(custom) error = %v", err)
		}
		if a.Manifest.Models == nil {
			t.Fatal("expected non-nil Manifest.Models")
		}
		if a.Manifest.Models.CoS != "Gemini 4 Neon (Medium)" ||
			a.Manifest.Models.CTO != "gemini-4-neon-high" ||
			a.Manifest.Models.Worker != "gemini-4-neon-medium" ||
			a.Manifest.Models.Critic != "anthropic/claude-sonnet-4" {
			t.Fatalf("unexpected Manifest.Models: %+v", a.Manifest.Models)
		}
	})

	t.Run("unknown field inside models rejected", func(t *testing.T) {
		fsys := fstest.MapFS{
			"bad-field/acorn.json": {Data: []byte(`{
				"name": "bad-field",
				"models": {"pm": "gemini-4-neon-medium"}
			}`)},
		}
		if _, err := Load("bad-field", LoadOptions{BuiltinFS: fsys}); err == nil {
			t.Fatal("expected error for unknown field in models, got nil")
		}
	})

	t.Run("built-in judgement-heavy acorns default to Neon and coding roles inherit", func(t *testing.T) {
		opts := LoadOptions{XDGConfigHome: t.TempDir(), HomeDir: t.TempDir()}

		for _, name := range []string{"architect", "security", "software-architect", "threat-model", "press", "studio", "proof"} {
			a, err := Load(name, opts)
			if err != nil {
				t.Fatalf("Load(%q) error = %v", name, err)
			}
			if a.Manifest.Models == nil {
				t.Fatalf("%s: expected non-nil Manifest.Models", name)
			}
			if !strings.Contains(a.Manifest.Models.Worker, "neon") {
				t.Errorf("%s: worker model = %q, want neon default", name, a.Manifest.Models.Worker)
			}
			if !strings.Contains(a.Manifest.Models.Critic, "neon") {
				t.Errorf("%s: critic model = %q, want neon default", name, a.Manifest.Models.Critic)
			}
		}

		devops, err := Load("devops", opts)
		if err != nil {
			t.Fatalf("Load(devops) error = %v", err)
		}
		if devops.Manifest.Models == nil || devops.Manifest.Models.Worker != "" || devops.Manifest.Models.Critic == "" {
			t.Fatalf("devops: expected empty worker (inherit) and non-empty critic, got %+v", devops.Manifest.Models)
		}

		for _, name := range []string{"web-designer", "web-agency", "hostmaster"} {
			webDesigner, err := Load(name, opts)
			if err != nil {
				t.Fatalf("Load(%q) error = %v", name, err)
			}
			if webDesigner.Manifest.Models != nil {
				t.Fatalf("%s: expected nil models (inherit global defaults), got %+v", name, webDesigner.Manifest.Models)
			}
		}
	})
}

func writeCartridge(t *testing.T, dir, manifest string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}
