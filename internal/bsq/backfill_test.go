package bsq

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildBackfillPlan_BuiltinAcorns(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		wantContains []string
	}{
		{
			name: "software-architect",
			wantContains: []string{
				"software-architect",
				"source: backfill",
				"inferred: true",
				"confidence",
				"evidence",
				"status: proposed",
				"Per-Repo Sovereignty",
				"Never overwrite or clobber",
				"bsq acorn check software-architect .",
			},
		},
		{
			name: "threat-model",
			wantContains: []string{
				"threat-model",
				"source: backfill",
				"inferred: true",
				"confidence",
				"evidence",
				"status: proposed",
				"Per-Repo Sovereignty",
				"Never overwrite or clobber",
				"bsq acorn check threat-model .",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workdir := t.TempDir()
			plan, err := BuildBackfillPlan(BackfillOptions{
				Acorn:   tc.name,
				Workdir: workdir,
				HomeDir: t.TempDir(),
				Getenv:  func(string) string { return "" },
			})
			if err != nil {
				t.Fatalf("BuildBackfillPlan(%q) unexpected error: %v", tc.name, err)
			}
			if plan.Acorn != tc.name {
				t.Errorf("plan.Acorn = %q, want %q", plan.Acorn, tc.name)
			}
			if plan.Workdir != workdir {
				t.Errorf("plan.Workdir = %q, want %q", plan.Workdir, workdir)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(plan.Instruction, want) {
					t.Errorf("rendered instruction missing %q\n--- instruction ---\n%s", want, plan.Instruction)
				}
			}
		})
	}
}

func TestBuildBackfillPlan_CustomOrgAcorn(t *testing.T) {
	t.Parallel()

	orgPack := t.TempDir()
	acornDir := filepath.Join(orgPack, "acorns", "custom-audit")
	if err := os.MkdirAll(acornDir, 0o755); err != nil {
		t.Fatalf("mkdir custom acorn: %v", err)
	}
	manifest := `{
  "name": "custom-audit",
  "version": "1.2.0",
  "description": "Custom declarative audit cartridge.",
  "artifact_mode": "document",
  "backfill": {
    "description": "Infer custom audit records from repository configs.",
    "artifacts": ["docs/audit/AUD-*.md"],
    "inputs": ["config/*.yaml", "git log"],
    "provenance": ["source: backfill", "inferred: true", "confidence: medium", "evidence: [commit SHA]", "status: proposed"],
    "guardrails": ["Never overwrite existing AUD-* files.", "Enforce Per-Repo Sovereignty."],
    "prompt": "Generate AUD-NNN drafts with full provenance."
  }
}`
	if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write acorn.json: %v", err)
	}

	workdir := t.TempDir()
	plan, err := BuildBackfillPlan(BackfillOptions{
		Acorn:      "custom-audit",
		Workdir:    workdir,
		OrgPackDir: orgPack,
		HomeDir:    t.TempDir(),
		Getenv:     func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("BuildBackfillPlan(custom-audit) error: %v", err)
	}
	for _, want := range []string{
		"# Acorn Backfill: custom-audit",
		"Infer custom audit records from repository configs.",
		"docs/audit/AUD-*.md",
		"config/*.yaml",
		"Never overwrite existing AUD-* files.",
		"Generate AUD-NNN drafts with full provenance.",
		"bsq acorn check custom-audit .",
	} {
		if !strings.Contains(plan.Instruction, want) {
			t.Errorf("instruction missing %q", want)
		}
	}
}

func TestBuildBackfillPlan_ResolvesFromEnvAndBsqEnv(t *testing.T) {
	t.Parallel()

	t.Run("from BSQ_ACORN env", func(t *testing.T) {
		t.Parallel()
		plan, err := BuildBackfillPlan(BackfillOptions{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Getenv: func(key string) string {
				if key == "BSQ_ACORN" {
					return "threat-model"
				}
				return ""
			},
		})
		if err != nil {
			t.Fatalf("BuildBackfillPlan via BSQ_ACORN error: %v", err)
		}
		if plan.Acorn != "threat-model" {
			t.Errorf("plan.Acorn = %q, want threat-model", plan.Acorn)
		}
	})

	t.Run("from .bsq.env in workdir", func(t *testing.T) {
		t.Parallel()
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, ".bsq.env"), []byte("BSQ_ACORN=software-architect\n"), 0o644); err != nil {
			t.Fatalf("write .bsq.env: %v", err)
		}
		plan, err := BuildBackfillPlan(BackfillOptions{
			Workdir: workdir,
			HomeDir: t.TempDir(),
			Getenv:  func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("BuildBackfillPlan via .bsq.env error: %v", err)
		}
		if plan.Acorn != "software-architect" {
			t.Errorf("plan.Acorn = %q, want software-architect", plan.Acorn)
		}
	})
}

func TestBuildBackfillPlan_Errors(t *testing.T) {
	t.Parallel()

	t.Run("missing active acorn", func(t *testing.T) {
		t.Parallel()
		_, err := BuildBackfillPlan(BackfillOptions{
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Getenv:  func(string) string { return "" },
		})
		if err == nil || !strings.Contains(err.Error(), "requires an active acorn") {
			t.Fatalf("expected missing active acorn error, got: %v", err)
		}
	})

	t.Run("builtin acorn without backfill spec", func(t *testing.T) {
		t.Parallel()
		_, err := BuildBackfillPlan(BackfillOptions{
			Acorn:   "press",
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Getenv:  func(string) string { return "" },
		})
		if err == nil {
			t.Fatal("expected error for acorn without backfill spec")
		}
		msg := err.Error()
		if !strings.Contains(msg, `acorn "press" does not define a declarative backfill spec`) {
			t.Errorf("unexpected error message: %s", msg)
		}
		if !strings.Contains(msg, "software-architect") || !strings.Contains(msg, "threat-model") {
			t.Errorf("expected supported acorns hint in error, got: %s", msg)
		}
	})

	t.Run("custom acorn without backfill spec", func(t *testing.T) {
		t.Parallel()
		orgPack := t.TempDir()
		acornDir := filepath.Join(orgPack, "acorns", "no-backfill")
		if err := os.MkdirAll(acornDir, 0o755); err != nil {
			t.Fatalf("mkdir custom acorn: %v", err)
		}
		manifest := `{"name":"no-backfill","version":"0.1.0","artifact_mode":"code"}`
		if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(manifest), 0o644); err != nil {
			t.Fatalf("write acorn.json: %v", err)
		}

		_, err := BuildBackfillPlan(BackfillOptions{
			Acorn:      "no-backfill",
			Workdir:    t.TempDir(),
			OrgPackDir: orgPack,
			HomeDir:    t.TempDir(),
			Getenv:     func(string) string { return "" },
		})
		if err == nil || !strings.Contains(err.Error(), `acorn "no-backfill" does not define a declarative backfill spec`) {
			t.Fatalf("expected no-backfill spec error, got: %v", err)
		}
	})
}

func TestRunBackfill_DispatchDryRunAndJSON(t *testing.T) {
	t.Parallel()

	t.Run("dispatches to session when not dry-run", func(t *testing.T) {
		t.Parallel()
		var gotSession, gotWorkdir, gotInstr string
		var calls int
		var out bytes.Buffer

		workdir := t.TempDir()
		plan, err := RunBackfill(BackfillOptions{
			Acorn:   "software-architect",
			Workdir: workdir,
			HomeDir: t.TempDir(),
			Session: "BS-test-session",
			JSON:    true,
			Getenv:  func(string) string { return "" },
			DispatchFn: func(session, dir, instruction string) error {
				calls++
				gotSession = session
				gotWorkdir = dir
				gotInstr = instruction
				return nil
			},
		}, &out)
		if err != nil {
			t.Fatalf("RunBackfill unexpected error: %v", err)
		}
		if calls != 1 {
			t.Fatalf("DispatchFn calls = %d, want 1", calls)
		}
		if gotSession != "BS-test-session" || gotWorkdir != workdir {
			t.Errorf("dispatch args = (%q, %q), want (%q, %q)", gotSession, gotWorkdir, "BS-test-session", workdir)
		}
		if gotInstr == "" || gotInstr != plan.Instruction {
			t.Errorf("dispatched instruction mismatch")
		}
		if plan.DispatchedTo != "BS-test-session" {
			t.Errorf("plan.DispatchedTo = %q, want BS-test-session", plan.DispatchedTo)
		}

		var decoded BackfillPlan
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatalf("unmarshal JSON output: %v", err)
		}
		if decoded.Acorn != "software-architect" || decoded.DispatchedTo != "BS-test-session" {
			t.Errorf("decoded JSON = %+v", decoded)
		}
	})

	t.Run("dry-run skips dispatch and prints markdown", func(t *testing.T) {
		t.Parallel()
		var calls int
		var out bytes.Buffer

		plan, err := RunBackfill(BackfillOptions{
			Acorn:   "threat-model",
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Session: "BS-test-session",
			DryRun:  true,
			Getenv:  func(string) string { return "" },
			DispatchFn: func(session, dir, instruction string) error {
				calls++
				return nil
			},
		}, &out)
		if err != nil {
			t.Fatalf("RunBackfill dry-run error: %v", err)
		}
		if calls != 0 {
			t.Fatalf("expected 0 dispatch calls in dry-run, got %d", calls)
		}
		if plan.DispatchedTo != "" {
			t.Errorf("plan.DispatchedTo = %q, want empty", plan.DispatchedTo)
		}
		if !strings.Contains(out.String(), "# Acorn Backfill: threat-model") {
			t.Errorf("expected markdown output, got: %s", out.String())
		}
	})

	t.Run("dispatch error is propagated", func(t *testing.T) {
		t.Parallel()
		_, err := RunBackfill(BackfillOptions{
			Acorn:   "threat-model",
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Session: "BS-broken",
			Getenv:  func(string) string { return "" },
			DispatchFn: func(session, dir, instruction string) error {
				return errors.New("rex offline")
			},
		}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "rex offline") {
			t.Fatalf("expected wrapped dispatch error, got: %v", err)
		}
	})
}

func TestBuildBackfillPlan_ModelPrecedence(t *testing.T) {
	t.Parallel()

	globalEnv := func(k string) string {
		switch k {
		case "BSQ_WORKER_MODEL":
			return "global-worker"
		case "BSQ_CRITIC_MODEL":
			return "global-critic"
		}
		return ""
	}

	t.Run("acorn manifest models render in brief above global env", func(t *testing.T) {
		t.Parallel()
		plan, err := BuildBackfillPlan(BackfillOptions{
			Acorn:   "threat-model",
			Workdir: t.TempDir(),
			HomeDir: t.TempDir(),
			Getenv:  globalEnv,
		})
		if err != nil {
			t.Fatalf("BuildBackfillPlan: %v", err)
		}
		if plan.WorkerModel != "gemini-4-neon-medium" || plan.CriticModel != "gemini-4-neon-high" {
			t.Fatalf("unexpected resolved models: worker=%q critic=%q", plan.WorkerModel, plan.CriticModel)
		}
		if !strings.Contains(plan.Instruction, "## Target Models") ||
			!strings.Contains(plan.Instruction, "`gemini-4-neon-medium`") ||
			!strings.Contains(plan.Instruction, "`gemini-4-neon-high`") {
			t.Fatalf("instruction missing target models:\n%s", plan.Instruction)
		}
	})

	t.Run("bsq.env beats acorn and explicit CLI beats bsq.env", func(t *testing.T) {
		t.Parallel()
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_WORKER_MODEL=env-worker\nBSQ_CRITIC_MODEL=env-critic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		plan, err := BuildBackfillPlan(BackfillOptions{
			Acorn:       "software-architect",
			Workdir:     workdir,
			HomeDir:     t.TempDir(),
			WorkerModel: "cli-worker",
			Getenv:      globalEnv,
		})
		if err != nil {
			t.Fatalf("BuildBackfillPlan: %v", err)
		}
		if plan.WorkerModel != "cli-worker" || plan.CriticModel != "env-critic" {
			t.Fatalf("unexpected precedence: worker=%q critic=%q", plan.WorkerModel, plan.CriticModel)
		}
	})
}
