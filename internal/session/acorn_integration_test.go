package session

import (
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

func writeTestAcornCartridge(t *testing.T, baseDir, name, manifestJSON string, personas map[string]string, rubric string) string {
	t.Helper()
	dir := filepath.Join(baseDir, "acorns", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(personas) > 0 {
		pDir := filepath.Join(dir, "personas")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for role, content := range personas {
			if err := os.WriteFile(filepath.Join(pDir, role+".md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rubric != "" {
		if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte(rubric), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadActiveAcorn_UnsetAndOrgTierAndMissing(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	envEmpty := testEnvLookup(nil)

	got, err := LoadActiveAcorn("", tmp, "", envEmpty)
	if err != nil || got != nil {
		t.Fatalf("expected (nil, nil) when unset, got (%v, %v)", got, err)
	}

	orgDir := filepath.Join(tmp, "org-pack")
	writeTestAcornCartridge(t, orgDir, "sec-audit", `{
		"name": "sec-audit",
		"version": "1.0.0",
		"artifact_mode": "document",
		"grant_defaults": {
			"read_only_repo": true,
			"allowed_write_globs": ["security/**"],
			"locked_globs": ["security/POLICY.md"]
		}
	}`, map[string]string{
		"critic": "Verify threat model completeness.",
	}, "Check OWASP Top 10.")

	envSet := testEnvLookup(map[string]string{
		bsq.EnvAcorn:      "sec-audit",
		bsq.EnvOrgPackDir: orgDir,
	})
	loaded, err := LoadActiveAcorn("", tmp, "", envSet)
	if err != nil {
		t.Fatalf("LoadActiveAcorn error: %v", err)
	}
	if loaded == nil || loaded.Manifest.Name != "sec-audit" || loaded.Source != acorn.SourceOrg {
		t.Fatalf("unexpected loaded acorn: %+v", loaded)
	}

	if _, err := LoadActiveAcorn("does-not-exist", tmp, orgDir, envEmpty); err == nil {
		t.Fatal("expected error for missing acorn cartridge")
	}
}

func TestApplyAcornGrantDefaults_PreservesOrgAndGrant(t *testing.T) {
	t.Parallel()
	req := policy.PolicyRequest{
		OrgForbiddenGlobs: []string{".github/**"},
		Grant: &policy.WorktreeGrant{
			DeniedGlobs: []string{"secrets/**"},
		},
	}
	a := &acorn.Acorn{
		Manifest: acorn.Manifest{
			Name: "test-acorn",
			GrantDefaults: acorn.GrantDefaults{
				ReadOnlyRepo:      true,
				AllowedWriteGlobs: []string{"**"},
				LockedGlobs:       []string{"go.mod"},
				AllowWebResearch:  true,
			},
		},
	}
	ApplyAcornGrantDefaults(&req, a)
	if !req.AcornReadOnlyRepo || !req.AcornAllowWebResearch {
		t.Fatalf("expected AcornReadOnlyRepo and AcornAllowWebResearch true, got %+v", req)
	}
	if len(req.AcornAllowedWriteGlobs) != 1 || req.AcornAllowedWriteGlobs[0] != "**" {
		t.Fatalf("unexpected AcornAllowedWriteGlobs: %v", req.AcornAllowedWriteGlobs)
	}
	if len(req.AcornLockedGlobs) != 1 || req.AcornLockedGlobs[0] != "go.mod" {
		t.Fatalf("unexpected AcornLockedGlobs: %v", req.AcornLockedGlobs)
	}
	if len(req.OrgForbiddenGlobs) != 1 || req.OrgForbiddenGlobs[0] != ".github/**" {
		t.Fatalf("OrgForbiddenGlobs was weakened: %v", req.OrgForbiddenGlobs)
	}
	if len(req.Grant.DeniedGlobs) != 1 || req.Grant.DeniedGlobs[0] != "secrets/**" {
		t.Fatalf("Grant.DeniedGlobs was weakened: %v", req.Grant.DeniedGlobs)
	}

	// Nil safety.
	ApplyAcornGrantDefaults(nil, a)
	ApplyAcornGrantDefaults(&req, nil)
}

func TestMapRoleToAcornPersonaAndFormatOverlay(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		policy.RoleCoS:     "cos",
		"orchestrator":     "cos",
		"ORCHESTRATOR":     "cos",
		policy.RoleCTO:     "cto",
		policy.RoleBuilder: "builder",
		policy.RoleCritic:  "critic",
		policy.RolePM:      "",
		"unknown":          "",
	}
	for role, want := range cases {
		if got := MapRoleToAcornPersona(role); got != want {
			t.Errorf("MapRoleToAcornPersona(%q) = %q, want %q", role, got, want)
		}
	}

	a := &acorn.Acorn{
		Manifest: acorn.Manifest{
			Name:         "audit-docs",
			ArtifactMode: acorn.ArtifactModeDocument,
		},
		Personas: map[string]string{
			"cos": "Act as lead auditor.",
		},
	}
	if got := FormatAcornPersonaOverlay(nil, policy.RoleCoS); got != "" {
		t.Fatalf("expected empty overlay for nil acorn, got %q", got)
	}
	if got := FormatAcornPersonaOverlay(a, policy.RolePM); got != "" {
		t.Fatalf("expected empty overlay for unmapped policy.RolePM, got %q", got)
	}
	if got := FormatAcornPersonaOverlay(a, policy.RoleBuilder); got != "" {
		t.Fatalf("expected empty overlay for missing builder persona, got %q", got)
	}
	got := FormatAcornPersonaOverlay(a, "orchestrator")
	if !strings.Contains(got, `Acorn cartridge "audit-docs" (document) persona overlay:`) ||
		!strings.Contains(got, "Act as lead auditor.") {
		t.Fatalf("unexpected formatted overlay: %q", got)
	}
}

func TestAcornLayer1LintersAndMergeRubric(t *testing.T) {
	t.Parallel()
	if got := AcornLayer1Linters(nil); got != nil {
		t.Fatalf("expected nil for nil acorn, got %v", got)
	}
	a := &acorn.Acorn{
		Manifest: acorn.Manifest{
			Name: "doc-check",
			Verify: acorn.VerifyConfig{
				Layer1Commands: []acorn.Layer1Command{
					{
						Name:           "markdownlint",
						Command:        "markdownlint",
						Args:           []string{"--config", ".mdlrc"},
						Severity:       "blocking",
						Patterns:       []string{"*.md"},
						Optional:       false,
						SkipIfMissing:  true,
						TimeoutSeconds: 15,
						Format:         "line",
					},
				},
			},
		},
	}
	linters := AcornLayer1Linters(a)
	if len(linters) != 1 || linters[0].Name != "markdownlint" || !linters[0].SkipIfMissing || linters[0].TimeoutSeconds != 15 {
		t.Fatalf("unexpected converted linters: %+v", linters)
	}

	// Empty acorn rubric must match MergeCriticRubric identically.
	if got, want := MergeAcornCriticRubric("Org rule", "", "Repo rule"), policy.MergeCriticRubric("Org rule", "Repo rule"); got != want {
		t.Fatalf("empty acorn rubric mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	merged := MergeAcornCriticRubric("Org rule", "Acorn rule", "Repo rule")
	orgIdx := strings.Index(merged, policy.OrgRubricHeading)
	acornIdx := strings.Index(merged, AcornRubricHeading)
	repoIdx := strings.Index(merged, policy.RepoRubricHeading)
	if orgIdx == -1 || acornIdx == -1 || repoIdx == -1 || !(orgIdx < acornIdx && acornIdx < repoIdx) {
		t.Fatalf("expected strict org > acorn > repo order, got:\n%s", merged)
	}
}

func TestLoadAcornPublishingAndCodingStandards(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	orgDir := filepath.Join(tmp, "org-pack")
	repoDir := filepath.Join(tmp, "repo")
	xdgDir := filepath.Join(tmp, "xdg")
	for _, d := range []string{
		orgDir,
		filepath.Join(repoDir, ".bsq"),
		filepath.Join(xdgDir, "bsq"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(orgDir, "publishing-standards.md"), []byte("Org publishing rule."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".bsq", "publishing-standards.md"), []byte("Repo publishing rule."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdgDir, "bsq", "publishing-standards.md"), []byte("User publishing rule."), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(orgDir, "standards.md"), []byte("Org coding rule."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".bsq", "standards.md"), []byte("Repo coding rule."), 0o644); err != nil {
		t.Fatal(err)
	}

	env := testEnvLookup(map[string]string{
		"XDG_CONFIG_HOME": xdgDir,
		"HOME":            tmp,
	})

	hostmasterAcorn, err := acorn.Load("hostmaster", acorn.LoadOptions{XDGConfigHome: xdgDir})
	if err != nil {
		t.Fatalf("Load(hostmaster) error = %v", err)
	}

	pub, err := LoadAcornPublishingStandards(hostmasterAcorn, repoDir, orgDir, env)
	if err != nil {
		t.Fatalf("LoadAcornPublishingStandards error = %v", err)
	}
	if pub.Kind != "publishing" || len(pub.Layers) != 4 {
		t.Fatalf("unexpected publishing layers: kind=%q len=%d", pub.Kind, len(pub.Layers))
	}
	wantTiers := []standards.Tier{standards.TierOrg, standards.TierRepo, standards.TierUser, standards.TierBuiltin}
	for i, wantTier := range wantTiers {
		if pub.Layers[i].Tier != wantTier {
			t.Errorf("layer[%d].Tier = %q, want %q", i, pub.Layers[i].Tier, wantTier)
		}
	}
	if !strings.Contains(pub.Merged, "Org publishing rule.") ||
		!strings.Contains(pub.Merged, "Repo publishing rule.") ||
		!strings.Contains(pub.Merged, "User publishing rule.") ||
		!strings.Contains(pub.Merged, "Design, Accessibility, Performance, Publishing & Copy Critic Rubric") {
		t.Fatalf("merged publishing standards missing expected tier content:\n%s", pub.Merged)
	}

	coding, err := LoadAcornCodingStandards(nil, repoDir, orgDir, env)
	if err != nil {
		t.Fatalf("LoadAcornCodingStandards(nil) error = %v", err)
	}
	if coding.Kind != "coding" || len(coding.Layers) != 2 {
		t.Fatalf("unexpected coding layers: kind=%q len=%d", coding.Kind, len(coding.Layers))
	}
	if coding.Layers[0].Tier != standards.TierOrg || coding.Layers[1].Tier != standards.TierRepo {
		t.Fatalf("unexpected coding tier order: %+v", coding.Layers)
	}
}

func TestWebAgencyAcornStandardsAndCredentialDenylist(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	orgDir := filepath.Join(tmp, "org-pack")
	repoDir := filepath.Join(tmp, "repo")
	xdgDir := filepath.Join(tmp, "xdg")
	homeDir := filepath.Join(tmp, "home")
	for _, d := range []string{
		orgDir,
		filepath.Join(repoDir, ".bsq"),
		filepath.Join(xdgDir, "bsq"),
		filepath.Join(homeDir, ".ssh"),
		filepath.Join(homeDir, ".aws"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(orgDir, "standards.md"), []byte("Org coding standard."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".bsq", "standards.md"), []byte("Repo coding standard."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgDir, "publishing-standards.md"), []byte("Org publishing standard."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".bsq", "publishing-standards.md"), []byte("Repo publishing standard."), 0o644); err != nil {
		t.Fatal(err)
	}

	env := testEnvLookup(map[string]string{
		"XDG_CONFIG_HOME": xdgDir,
		"HOME":            homeDir,
	})

	webAcorn, err := acorn.Load("web-agency", acorn.LoadOptions{XDGConfigHome: xdgDir})
	if err != nil {
		t.Fatalf("Load(web-agency) error = %v", err)
	}
	if !webAcorn.Manifest.GrantDefaults.AllowWebResearch {
		t.Fatalf("expected web-agency allow_web_research=true")
	}

	coding, err := LoadAcornCodingStandards(webAcorn, repoDir, orgDir, env)
	if err != nil {
		t.Fatalf("LoadAcornCodingStandards(web-agency) error = %v", err)
	}
	if coding.Kind != "coding" || len(coding.Layers) != 3 {
		t.Fatalf("unexpected coding layers: kind=%q len=%d", coding.Kind, len(coding.Layers))
	}
	if coding.Layers[0].Tier != standards.TierOrg || coding.Layers[1].Tier != standards.TierRepo || coding.Layers[2].Tier != standards.TierBuiltin {
		t.Fatalf("unexpected coding tier order: %+v", coding.Layers)
	}

	pub, err := LoadAcornPublishingStandards(webAcorn, repoDir, orgDir, env)
	if err != nil {
		t.Fatalf("LoadAcornPublishingStandards(web-agency) error = %v", err)
	}
	if pub.Kind != "publishing" || len(pub.Layers) != 3 {
		t.Fatalf("unexpected publishing layers: kind=%q len=%d", pub.Kind, len(pub.Layers))
	}
	if pub.Layers[0].Tier != standards.TierOrg || pub.Layers[1].Tier != standards.TierRepo || pub.Layers[2].Tier != standards.TierBuiltin {
		t.Fatalf("unexpected publishing tier order: %+v", pub.Layers)
	}

	// Unconditional credential denylist must remain enforced even when allow_web_research=true.
	for _, credPath := range []string{
		filepath.Join(homeDir, ".ssh", "id_rsa"),
		filepath.Join(homeDir, ".aws", "credentials"),
		filepath.Join(repoDir, ".env"),
	} {
		req := policy.PolicyRequest{
			Role:     policy.RoleBuilder,
			Cwd:      repoDir,
			HomeDir:  homeDir,
			ToolName: "read_file",
			Args:     map[string]any{"Path": credPath},
		}
		ApplyAcornGrantDefaults(&req, webAcorn)
		if !req.AcornAllowWebResearch {
			t.Fatalf("expected AcornAllowWebResearch=true")
		}
		dec := policy.EvaluatePolicy(req)
		if dec.Allowed {
			t.Fatalf("expected credential path %q to be denied even with allow_web_research=true", credPath)
		}
	}
}

func TestResolveAcornRoleModels_FourTierPrecedence(t *testing.T) {
	t.Parallel()

	ac := &acorn.Acorn{
		Manifest: acorn.Manifest{
			Name: "threat-model",
			Models: &acorn.ModelDefaults{
				CoS:    "acorn-cos",
				CTO:    "acorn-cto",
				Worker: "acorn-worker",
				Critic: "acorn-critic",
			},
		},
	}

	globalEnv := testEnvLookup(map[string]string{
		"BSQ_COS_MODEL":    "global-cos",
		"BSQ_CTO_MODEL":    "global-cto",
		"BSQ_WORKER_MODEL": "global-worker",
		"BSQ_CRITIC_MODEL": "global-critic",
	})

	t.Run("tier 4 global env when acorn/bsq.env/cli unset", func(t *testing.T) {
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Backend: bsq.BackendAgy,
			Getenv:  globalEnv,
		})
		if got.Cos != "global-cos" || got.Cto != "global-cto" || got.Worker != "global-worker" || got.Critic != "global-critic" {
			t.Fatalf("tier 4 global env = %+v", got)
		}
	})

	t.Run("tier 3 acorn beats tier 4 global env", func(t *testing.T) {
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Acorn:   ac,
			Backend: bsq.BackendAgy,
			Getenv:  globalEnv,
		})
		if got.Cos != "acorn-cos" || got.Cto != "acorn-cto" || got.Worker != "acorn-worker" || got.Critic != "acorn-critic" {
			t.Fatalf("tier 3 acorn = %+v", got)
		}
	})

	t.Run("tier 2 bsq.env and roster beat tier 3 acorn", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_WORKER_MODEL=repo-worker\nBSQ_CRITIC_MODEL=repo-critic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			RosterCos: "roster-cos",
			Workdir:   workdir,
			HomeDir:   t.TempDir(),
			Acorn:     ac,
			Backend:   bsq.BackendAgy,
			Getenv:    globalEnv,
		})
		if got.Cos != "roster-cos" || got.Cto != "acorn-cto" || got.Worker != "repo-worker" || got.Critic != "repo-critic" {
			t.Fatalf("tier 2 bsq.env/roster = %+v", got)
		}
	})

	t.Run("tier 1 explicit CLI beats tier 2 bsq.env/roster and tier 3 acorn", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_WORKER_MODEL=repo-worker\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			ExplicitCos:    "cli-cos",
			ExplicitCto:    "cli-cto",
			ExplicitWorker: "cli-worker",
			ExplicitCritic: "cli-critic",
			RosterCos:      "roster-cos",
			RosterWorker:   "roster-worker",
			Workdir:        workdir,
			HomeDir:        t.TempDir(),
			Acorn:          ac,
			Backend:        bsq.BackendAgy,
			Getenv:         globalEnv,
		})
		if got.Cos != "cli-cos" || got.Cto != "cli-cto" || got.Worker != "cli-worker" || got.Critic != "cli-critic" {
			t.Fatalf("tier 1 cli = %+v", got)
		}
	})
}

func TestResolveAcornRoleModels_BackendGating(t *testing.T) {
	t.Parallel()

	ac := &acorn.Acorn{
		Manifest: acorn.Manifest{
			Name: "threat-model",
			Models: &acorn.ModelDefaults{
				CoS:    "Gemini 4 Neon (Medium)",
				CTO:    "gemini-4-neon-high",
				Worker: "gemini-4-neon-medium",
				Critic: "gemini-4-neon-high",
			},
		},
	}

	emptyEnv := testEnvLookup(nil)

	t.Run("BackendAgy applies Tier 3 Agy Gemini Acorn defaults", func(t *testing.T) {
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Acorn:   ac,
			Backend: bsq.BackendAgy,
			Getenv:  emptyEnv,
		})
		if got.Cos != "Gemini 4 Neon (Medium)" || got.Cto != "gemini-4-neon-high" || got.Worker != "gemini-4-neon-medium" || got.Critic != "gemini-4-neon-high" {
			t.Fatalf("BackendAgy = %+v", got)
		}
	})

	t.Run("BackendClaude skips Tier 3 Agy Gemini defaults and uses Claude Tier 4 defaults", func(t *testing.T) {
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Acorn:   ac,
			Backend: bsq.BackendClaude,
			Getenv:  emptyEnv,
		})
		defCos, defCto, defWorker := bsq.DefaultModelsForBackend(bsq.BackendClaude)
		if got.Cos != defCos || got.Cto != defCto || got.Worker != defWorker || got.Critic != "" {
			t.Fatalf("BackendClaude = %+v, want (%q, %q, %q, %q)", got, defCos, defCto, defWorker, "")
		}
	})

	t.Run("BackendACP skips Tier 3 Agy Gemini defaults and uses ACP Tier 4 defaults", func(t *testing.T) {
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Acorn:   ac,
			Backend: bsq.BackendACP,
			Getenv:  emptyEnv,
		})
		defCos, defCto, defWorker := bsq.DefaultModelsForBackend(bsq.BackendACP)
		if got.Cos != defCos || got.Cto != defCto || got.Worker != defWorker || got.Critic != "" {
			t.Fatalf("BackendACP = %+v, want (%q, %q, %q, %q)", got, defCos, defCto, defWorker, "")
		}
	})

	t.Run("BackendClaude still honours Tier 1 CLI and Tier 2 bsq.env overrides", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_WORKER_MODEL=haiku\nBSQ_CRITIC_MODEL=opus\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveAcornRoleModels(AcornModelResolutionInput{
			ExplicitCto: "claude-opus-custom",
			Workdir:     workdir,
			HomeDir:     t.TempDir(),
			Acorn:       ac,
			Backend:     bsq.BackendClaude,
			Getenv:      emptyEnv,
		})
		if got.Cos != "sonnet" || got.Cto != "claude-opus-custom" || got.Worker != "haiku" || got.Critic != "opus" {
			t.Fatalf("BackendClaude overrides = %+v", got)
		}
	})
}
