package gate

import (
	"context"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunLinters_AcornLayer1AndMonotonicOrgAndSkipBuiltin(t *testing.T) {
	tmp := t.TempDir()
	work := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// Put a go.mod + main.go in work so built-in Go linters would normally trigger.
	if err := os.WriteFile(filepath.Join(work, "go.mod"), []byte("module example.com/test\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# Doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orgDir := filepath.Join(tmp, "org-pack")
	if err := os.MkdirAll(orgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgDir, "linters.json"), []byte(`[
		{"name": "org-sec-scan", "command": "orgsec", "severity": "blocking"}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Document-mode acorn: tries to downgrade org-sec-scan to advisory (must stay blocking!),
	// adds a blocking doccheck, and adds an optional missing tool (skip_if_missing: true).
	writeTestAcornCartridge(t, orgDir, "doc-audit", `{
		"name": "doc-audit",
		"artifact_mode": "document",
		"verify": {
			"revert_check": false,
			"layer1_commands": [
				{"name": "org-sec-scan", "command": "fake-downgrade", "severity": "advisory"},
				{"name": "doccheck", "command": "doccheck", "args": ["README.md"], "severity": "blocking", "format": "line"},
				{"name": "missing-opt", "command": "no-such-bin", "severity": "blocking", "skip_if_missing": true}
			]
		}
	}`, nil, "")

	var ranCommands []string
	res, err := RunLinters(context.Background(), LinterRunOptions{
		Workdir:    work,
		OrgPackDir: orgDir,
		Acorn:      "doc-audit",
		Files:      []string{"main.go", "README.md"},
		LookPath: func(bin string) (string, error) {
			if bin == "no-such-bin" {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + bin, nil
		},
		CmdRunner: func(_ context.Context, _ string, bin string, _ []string) ([]byte, int, error) {
			ranCommands = append(ranCommands, bin)
			if filepath.Base(bin) == "doccheck" {
				return []byte("README.md:1: missing section\n"), 1, errors.New("exit 1")
			}
			return []byte("ok\n"), 0, nil
		},
	})
	if err != nil {
		t.Fatalf("RunLinters error: %v", err)
	}

	// Built-in Go linters (go_vet / staticcheck / golangci-lint) must be skipped in document mode.
	for _, cmd := range ranCommands {
		if strings.Contains(cmd, "go") || cmd == "staticcheck" || cmd == "golangci-lint" {
			t.Fatalf("expected built-in code linters to be skipped in document mode, but ran %q", cmd)
		}
		if cmd == "fake-downgrade" {
			t.Fatalf("acorn must not replace org-pack linter command")
		}
	}

	// orgsec must have run; doccheck must have produced a blocking finding; missing-opt must have skipped gracefully.
	foundOrg := false
	for _, cmd := range ranCommands {
		if filepath.Base(cmd) == "orgsec" {
			foundOrg = true
		}
	}
	if !foundOrg {
		t.Fatalf("expected org-pack linter orgsec to run monotonically, ran=%v", ranCommands)
	}
	if len(res.BlockingFindings) != 1 || res.BlockingFindings[0].File != "README.md" {
		t.Fatalf("expected 1 blocking finding from doccheck on README.md, got %+v", res.BlockingFindings)
	}
}

func TestRunCritic_AcornDocumentModeRevertSkipRubricAndPersona(t *testing.T) {
	dir, baseSHA := initTestGitRepo(t, map[string]string{
		"security/audit.md": "# Audit\nInitial\n",
	})
	headSHA := commitFiles(t, dir, "update audit doc", map[string]string{
		"security/audit.md": "# Audit\nUpdated findings\n",
	})

	contract := sampleAcceptanceContract()
	contract.BaseRef = baseSHA
	contract.OwnedPaths = []string{"security/**"}
	contract.ForbiddenPaths = nil
	contract.RequiredChecks = []string{"echo ok"}
	if err := WriteAcceptanceContract(dir, contract); err != nil {
		t.Fatal(err)
	}

	// Repo rubric.
	if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".bsq", "critic-rubric.md"), []byte("Repo rubric rule."), 0o644); err != nil {
		t.Fatal(err)
	}

	// Org pack with org rubric.
	orgDir := filepath.Join(t.TempDir(), "org-pack")
	if err := os.MkdirAll(orgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgDir, "critic-rubric.md"), []byte("Org rubric rule."), 0o644); err != nil {
		t.Fatal(err)
	}

	// Document-mode acorn with revert_check: false, critic persona, and acorn rubric.
	writeTestAcornCartridge(t, orgDir, "sec-audit", `{
		"name": "sec-audit",
		"artifact_mode": "document",
		"verify": {
			"revert_check": false
		}
	}`, map[string]string{
		"critic": "Audit all threat vectors carefully.",
	}, "Acorn rubric rule.")

	var capturedPrompt string
	res, err := RunCritic(context.Background(), CriticRunOptions{
		Workdir:     dir,
		TaskID:      contract.TaskID,
		BaseRef:     baseSHA,
		HeadRef:     headSHA,
		OrgPackDir:  orgDir,
		Acorn:       "sec-audit",
		SkipLinters: true,
		StateDir:    t.TempDir(),
		CheckRunner: func(_ context.Context, _ string, _ string, _ []string) ([]byte, int, error) {
			return []byte("ok\n"), 0, nil
		},
		LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
			capturedPrompt = req.Prompt
			return CriticVerdict{
				Verdict:     VerdictPass,
				CriticModel: "gemini-4-neon-high",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunCritic error: %v", err)
	}
	if res.Verdict.Verdict != VerdictPass {
		t.Fatalf("expected VerdictPass, got %s (%+v)", res.Verdict.Verdict, res.Verdict.BlockingFindings)
	}
	if res.Verdict.AntiFalsification == nil || res.Verdict.AntiFalsification.RevertCheckOutcome != RevertOutcomeSkipped {
		t.Fatalf("expected RevertOutcomeSkipped, got %+v", res.Verdict.AntiFalsification)
	}
	if !strings.Contains(capturedPrompt, `Acorn cartridge "sec-audit" (document) persona overlay:`) ||
		!strings.Contains(capturedPrompt, "Audit all threat vectors carefully.") {
		t.Fatalf("expected critic persona overlay in prompt, got:\n%s", capturedPrompt)
	}
	orgIdx := strings.Index(capturedPrompt, "Org rubric rule.")
	acornIdx := strings.Index(capturedPrompt, "Acorn rubric rule.")
	repoIdx := strings.Index(capturedPrompt, "Repo rubric rule.")
	if orgIdx == -1 || acornIdx == -1 || repoIdx == -1 || !(orgIdx < acornIdx && acornIdx < repoIdx) {
		t.Fatalf("expected strict org > acorn > repo rubric order in prompt, got:\n%s", capturedPrompt)
	}

	// Zero-pollution check: without Acorn, no Acorn headings or persona overlay appear.
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	var zeroPrompt string
	_, err = RunCritic(context.Background(), CriticRunOptions{
		Workdir:     dir,
		TaskID:      contract.TaskID,
		BaseRef:     baseSHA,
		HeadRef:     headSHA,
		OrgPackDir:  orgDir,
		SkipLinters: true,
		StateDir:    t.TempDir(),
		CheckRunner: func(_ context.Context, _ string, _ string, _ []string) ([]byte, int, error) {
			return []byte("ok\n"), 0, nil
		},
		LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
			zeroPrompt = req.Prompt
			return CriticVerdict{
				Verdict:     VerdictPass,
				CriticModel: "gemini-4-neon-high",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunCritic zero-pollution error: %v", err)
	}
	if strings.Contains(zeroPrompt, session.AcornRubricHeading) || strings.Contains(zeroPrompt, "persona overlay:") {
		t.Fatalf("zero-pollution violated when Acorn unset:\n%s", zeroPrompt)
	}
}
