package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func sampleAcceptanceContract() AcceptanceContract {
	return AcceptanceContract{
		SchemaVersion:  ContractSchemaVersion,
		TaskID:         "task-123",
		RunID:          "run-1",
		BaseRef:        "main",
		Goal:           "Add widget validator with error handling",
		OwnedPaths:     []string{"internal/widget/**"},
		ForbiddenPaths: []string{"cmd/**", "internal/secret/**"},
		RequiredChecks: []string{"go test ./..."},
		BehavioralAssertions: []BehavioralAssertion{
			{
				ID:               "BA-1",
				Description:      "Rejects empty widget name",
				VerificationHint: "Unit test passes empty name and checks error",
			},
		},
		CreatedAt: time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC),
		CreatedBy: "cto",
	}
}

func sampleCriticVerdict(taskID string, attempt int, status CriticVerdictStatus, diffSHA string) CriticVerdict {
	return CriticVerdict{
		SchemaVersion: VerdictSchemaVersion,
		TaskID:        taskID,
		Verdict:       status,
		Attempt:       attempt,
		DiffSHA:       diffSHA,
		BaseSHA:       strings.Repeat("a", 40),
		HeadSHA:       strings.Repeat("b", 40),
		CriticModel:   "gemini-4-neon-high",
		DurationMs:    42,
		EvidenceCommands: []EvidenceCommand{
			{Command: "go test ./...", ExitCode: 0, DurationMs: 40, Summary: "PASS (0.0s)"},
		},
		BlockingFindings: []BlockingFinding{},
		AntiFalsification: &AntiFalsificationSummary{
			StaticViolations:    0,
			OwnershipViolations: 0,
			RevertCheckRan:      true,
			RevertCheckPassed:   true,
			RevertCheckOutcome:  RevertOutcomePass,
		},
		CreatedAt: time.Date(2026, 12, 10, 1, 5, 0, 0, time.UTC),
	}
}

func TestCriticContractAndVerdictValidationAndRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := sampleAcceptanceContract()

	if err := ValidateAcceptanceContract(c); err != nil {
		t.Fatalf("ValidateAcceptanceContract(valid) error = %v", err)
	}

	badContract := c
	badContract.TaskID = "bad/task"
	if err := ValidateAcceptanceContract(badContract); err == nil {
		t.Fatal("expected ValidateAcceptanceContract to reject invalid task_id")
	}

	badContract2 := c
	badContract2.BehavioralAssertions = nil
	if err := ValidateAcceptanceContract(badContract2); err == nil {
		t.Fatal("expected ValidateAcceptanceContract to reject empty behavioral_assertions")
	}

	if err := WriteAcceptanceContract(dir, c); err != nil {
		t.Fatalf("WriteAcceptanceContract: %v", err)
	}
	loadedC, err := LoadAcceptanceContract(dir, c.TaskID)
	if err != nil {
		t.Fatalf("LoadAcceptanceContract: %v", err)
	}
	if loadedC.Goal != c.Goal || len(loadedC.BehavioralAssertions) != 1 {
		t.Fatalf("loaded contract mismatch: %+v", loadedC)
	}

	// Verify exact RFC JSON key `behavioral_assertions`.
	rawContract, err := os.ReadFile(ContractPath(dir, c.TaskID))
	if err != nil {
		t.Fatalf("ReadFile(ContractPath): %v", err)
	}
	if !strings.Contains(string(rawContract), `"behavioral_assertions"`) {
		t.Fatalf("expected behavioral_assertions JSON key in %s", string(rawContract))
	}

	// Verify JSON schema is valid JSON with Draft 2020-12 and expected fields.
	var schemaObj map[string]any
	if err := json.Unmarshal([]byte(CriticVerdictJSONSchema()), &schemaObj); err != nil {
		t.Fatalf("CriticVerdictJSONSchema invalid JSON: %v", err)
	}
	if schemaObj["title"] != "FlightDeckCriticVerdict" {
		t.Fatalf("unexpected schema title: %v", schemaObj["title"])
	}

	diffSHA := strings.Repeat("0123456789abcdef", 4)
	v1 := sampleCriticVerdict(c.TaskID, 1, VerdictFail, diffSHA)
	v1.BlockingFindings = []BlockingFinding{{
		Code:        FindingAssertionUnmet,
		File:        "internal/widget/widget.go",
		Line:        12,
		Message:     "missing error check",
		Remediation: "return error on empty name",
	}}
	v2 := sampleCriticVerdict(c.TaskID, 2, VerdictPass, diffSHA)

	if err := WriteCriticVerdict(dir, v1); err != nil {
		t.Fatalf("WriteCriticVerdict(v1): %v", err)
	}
	if err := WriteCriticVerdict(dir, v2); err != nil {
		t.Fatalf("WriteCriticVerdict(v2): %v", err)
	}

	gotV1, err := LoadCriticVerdict(dir, c.TaskID, 1)
	if err != nil {
		t.Fatalf("LoadCriticVerdict(1): %v", err)
	}
	if gotV1.Verdict != VerdictFail || len(gotV1.BlockingFindings) != 1 {
		t.Fatalf("unexpected v1: %+v", gotV1)
	}

	all, err := ListCriticVerdicts(dir, c.TaskID)
	if err != nil {
		t.Fatalf("ListCriticVerdicts: %v", err)
	}
	if len(all) != 2 || all[0].Attempt != 1 || all[1].Attempt != 2 {
		t.Fatalf("unexpected ListCriticVerdicts: %+v", all)
	}

	latest, err := LoadLatestCriticVerdict(dir, c.TaskID)
	if err != nil {
		t.Fatalf("LoadLatestCriticVerdict: %v", err)
	}
	if latest.Attempt != 2 || latest.Verdict != VerdictPass {
		t.Fatalf("unexpected latest verdict: %+v", latest)
	}

	badVerdict := v2
	badVerdict.DiffSHA = "not-a-sha"
	if err := ValidateCriticVerdict(badVerdict); err == nil {
		t.Fatal("expected ValidateCriticVerdict to reject invalid diff_sha")
	}
}

func TestResolveCriticConfigPrecedence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".bsq.env")
	err := os.WriteFile(envFile, []byte(strings.Join([]string{
		"BSQ_CRITIC_ENABLED=false",
		"BSQ_CRITIC_MAX_ATTEMPTS=5",
		"BSQ_CRITIC_BACKEND=claude",
		"BSQ_CRITIC_MODEL=file-model",
		"BSQ_CRITIC_EFFORT=medium",
		"BSQ_CRITIC_TIMEOUT=90s",
		"BSQ_CRITIC_REVERT_CHECK=false",
	}, "\n")+"\n"), 0o600)
	if err != nil {
		t.Fatalf("write .bsq.env: %v", err)
	}

	// 1. Defaults when no explicit, no env, no file.
	defCfg := ResolveCriticConfig(t.TempDir(), CriticConfig{}, func(string) string { return "" })
	if !defCfg.IsEnabled() || defCfg.MaxAttempts != bsq.DefaultCriticMaxAttempts ||
		defCfg.Backend != bsq.DefaultCriticBackend || defCfg.Effort != bsq.DefaultCriticEffort ||
		defCfg.Timeout != bsq.DefaultCriticTimeout || !defCfg.IsRevertCheck() {
		t.Fatalf("unexpected defaults: %+v", defCfg)
	}

	// 2. .bsq.env tier.
	fileCfg := ResolveCriticConfig(dir, CriticConfig{}, func(string) string { return "" })
	if fileCfg.IsEnabled() || fileCfg.MaxAttempts != 5 || fileCfg.Backend != "claude" ||
		fileCfg.Model != "file-model" || fileCfg.Effort != "medium" ||
		fileCfg.Timeout != 90*time.Second || fileCfg.IsRevertCheck() {
		t.Fatalf("unexpected file config: %+v", fileCfg)
	}

	// 3. Env overrides .bsq.env.
	envMap := map[string]string{
		bsq.EnvCriticEnabled:     "true",
		bsq.EnvCriticMaxAttempts: "4",
		bsq.EnvCriticBackend:     "agy",
		bsq.EnvCriticModel:       "env-model",
		bsq.EnvCriticEffort:      "low",
		bsq.EnvCriticTimeout:     "2m",
		bsq.EnvCriticRevertCheck: "true",
	}
	envCfg := ResolveCriticConfig(dir, CriticConfig{}, func(k string) string { return envMap[k] })
	if !envCfg.IsEnabled() || envCfg.MaxAttempts != 4 || envCfg.Backend != "agy" ||
		envCfg.Model != "env-model" || envCfg.Effort != "low" ||
		envCfg.Timeout != 2*time.Minute || !envCfg.IsRevertCheck() {
		t.Fatalf("unexpected env config: %+v", envCfg)
	}

	// 4. Explicit overrides env.
	falseVal := false
	explicitCfg := ResolveCriticConfig(dir, CriticConfig{
		Enabled:     &falseVal,
		MaxAttempts: 2,
		Backend:     "claude",
		Model:       "explicit-model",
		Effort:      "high",
		Timeout:     45 * time.Second,
		RevertCheck: &falseVal,
	}, func(k string) string { return envMap[k] })
	if explicitCfg.IsEnabled() || explicitCfg.MaxAttempts != 2 || explicitCfg.Backend != "claude" ||
		explicitCfg.Model != "explicit-model" || explicitCfg.Effort != "high" ||
		explicitCfg.Timeout != 45*time.Second || explicitCfg.IsRevertCheck() {
		t.Fatalf("unexpected explicit config: %+v", explicitCfg)
	}
}

func TestBuildCriticCommands(t *testing.T) {
	t.Setenv("BSQ_ROLE", "builder")
	cfg := CriticConfig{
		Model:   "claude-sonnet-4-6",
		Effort:  "high",
		Timeout: 3 * time.Minute,
	}

	agyCmd := BuildAgyCriticCommand(context.Background(), "/tmp/wt", "/tmp/schema.json", "review prompt", cfg)
	wantAgyArgs := []string{
		"agy", "-p",
		"--output-format", "json",
		"--json-schema", "/tmp/schema.json",
		"--model", "claude-sonnet-4-6",
		"--effort", "high",
		"--mode", "plan",
		"--disable-slash-commands",
		"--new-project",
		"--sandbox",
		"--print-timeout", "3m0s",
		"review prompt",
	}
	if !slices.Equal(agyCmd.Args, wantAgyArgs) {
		t.Fatalf("BuildAgyCriticCommand Args =\n  %v\nwant\n  %v", agyCmd.Args, wantAgyArgs)
	}
	if !slices.Contains(agyCmd.Env, "BSQ_ROLE=critic") || slices.Contains(agyCmd.Env, "BSQ_ROLE=builder") {
		t.Fatalf("agyCmd.Env did not override BSQ_ROLE=critic: %v", agyCmd.Env)
	}

	// Amendment 1.4 strict Claude invocation + context timeout enforcement.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	claudeCmd := BuildClaudeCriticCommand(ctx, "/tmp/wt", `{"type":"object"}`, "review prompt", cfg)
	wantClaudeArgs := []string{
		"claude", "-p",
		"--output-format", "json",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--json-schema", `{"type":"object"}`,
		"--model", "claude-sonnet-4-6",
		"--tools", "Read,Grep,Glob,Bash",
		"--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Agent",
		"--max-turns", "12",
		"review prompt",
	}
	if !slices.Equal(claudeCmd.Args, wantClaudeArgs) {
		t.Fatalf("BuildClaudeCriticCommand Args =\n  %v\nwant\n  %v", claudeCmd.Args, wantClaudeArgs)
	}
	if !slices.Contains(claudeCmd.Env, "BSQ_ROLE=critic") || slices.Contains(claudeCmd.Env, "BSQ_ROLE=builder") {
		t.Fatalf("claudeCmd.Env did not override BSQ_ROLE=critic: %v", claudeCmd.Env)
	}

	// Verify exec.CommandContext actually cancels a sleeping process on timeout.
	sleepCmd := exec.CommandContext(ctx, "sleep", "5")
	err := sleepCmd.Run()
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("expected CommandContext timeout, got err=%v ctxErr=%v", err, ctx.Err())
	}
}

func TestCheckPathOwnership(t *testing.T) {
	t.Parallel()
	contract := sampleAcceptanceContract()
	changed := []string{
		"internal/widget/validator.go",
		"internal/widget/validator_test.go",
		"cmd/flightdeck/main.go",
		"internal/other/file.go",
		".bsq/contracts/task-123.json",
		".bsq/verdicts/task-123-attempt-1.json",
	}
	findings := CheckPathOwnership(changed, contract)
	if len(findings) != 4 {
		t.Fatalf("expected 4 ownership findings, got %d: %+v", len(findings), findings)
	}
	for _, f := range findings {
		if f.Code != FindingOwnershipViolation {
			t.Fatalf("expected OWNERSHIP_VIOLATION, got %+v", f)
		}
	}
}

func TestScanDiffAntiFalsification(t *testing.T) {
	t.Parallel()
	t.Run("detects skipped tests, tautologies, net-negative assertions, and stubbed handlers", func(t *testing.T) {
		diff := strings.Join([]string{
			"diff --git a/internal/widget/widget_test.go b/internal/widget/widget_test.go",
			"--- a/internal/widget/widget_test.go",
			"+++ b/internal/widget/widget_test.go",
			"@@ -10,4 +10,5 @@ func TestWidget(t *testing.T) {",
			"-\tassert.Equal(t, got, want)",
			"-\tassert.True(t, ok)",
			"-\tt.Fatalf(\"failed: %v\", err)",
			"+\tt.Skip(\"flaky\")",
			"+\tassert.True(t, true)",
			"+\tassert.Equal(t, x, x)",
			"+\tif false { t.Fatal(\"unreachable\") }",
			"diff --git a/internal/widget/handler.go b/internal/widget/handler.go",
			"--- a/internal/widget/handler.go",
			"+++ b/internal/widget/handler.go",
			"@@ -1,0 +1,3 @@",
			"+func HandleWidget() error {",
			"+\treturn nil",
			"+}",
		}, "\n")

		findings := ScanDiffAntiFalsification(diff)
		if len(findings) < 6 {
			t.Fatalf("expected >= 6 findings (skip, 3 tautologies, net-negative, stub), got %d: %+v", len(findings), findings)
		}
		var msgs []string
		for _, f := range findings {
			if f.Code != FindingTautologyTest {
				t.Fatalf("unexpected code %q in %+v", f.Code, f)
			}
			msgs = append(msgs, f.Message)
		}
		joined := strings.Join(msgs, "\n")
		for _, want := range []string{"skipped test", "tautological assertion", "net-negative assertion", "stubbed exported function"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in findings:\n%s", want, joined)
			}
		}
	})

	t.Run("clean diff passes with zero findings", func(t *testing.T) {
		diff := strings.Join([]string{
			"diff --git a/internal/widget/widget_test.go b/internal/widget/widget_test.go",
			"--- a/internal/widget/widget_test.go",
			"+++ b/internal/widget/widget_test.go",
			"@@ -5,1 +5,2 @@ func TestWidget(t *testing.T) {",
			"-\tassert.Equal(t, got, oldWant)",
			"+\tassert.Equal(t, got, newWant)",
			"+\trequire.NoError(t, err)",
			"diff --git a/internal/widget/handler.go b/internal/widget/handler.go",
			"--- a/internal/widget/handler.go",
			"+++ b/internal/widget/handler.go",
			"@@ -1,0 +1,5 @@",
			"+func HandleWidget(name string) error {",
			"+\tif name == \"\" {",
			"+\t\treturn errors.New(\"empty\")",
			"+\t}",
			"+\treturn nil",
			"+}",
		}, "\n")

		findings := ScanDiffAntiFalsification(diff)
		if len(findings) != 0 {
			t.Fatalf("expected 0 findings on clean diff, got %+v", findings)
		}
	})
}

// initTestGitRepo creates an isolated temporary git repository with an initial commit.
func initTestGitRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "FlightDeck Test")
	runGit(t, dir, "config", "user.email", "test@flightdeck.local")

	for rel, content := range files {
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	baseSHA := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	return dir, baseSHA
}

func commitFiles(t *testing.T, dir, msg string, files map[string]string) string {
	t.Helper()
	for rel, content := range files {
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", msg)
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestDiffSHAAndVerdictFreshness(t *testing.T) {
	dir, baseSHA := initTestGitRepo(t, map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
	})
	headSHA := commitFiles(t, dir, "implement widget", map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
	})

	diffSHA, err := ComputeDiffSHA(context.Background(), dir, baseSHA, headSHA)
	if err != nil {
		t.Fatalf("ComputeDiffSHA: %v", err)
	}
	if !diffSHARe.MatchString(diffSHA) {
		t.Fatalf("unexpected diffSHA %q", diffSHA)
	}

	verdict := sampleCriticVerdict("task-123", 1, VerdictPass, diffSHA)
	if err := VerifyVerdictFreshness(context.Background(), dir, verdict, baseSHA, headSHA); err != nil {
		t.Fatalf("VerifyVerdictFreshness(fresh): %v", err)
	}

	newHead := commitFiles(t, dir, "extra commit", map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return len(s) > 1 }\n",
	})
	err = VerifyVerdictFreshness(context.Background(), dir, verdict, baseSHA, newHead)
	if err == nil || !strings.Contains(err.Error(), FindingStaleVerdict) {
		t.Fatalf("expected STALE_VERDICT error, got %v", err)
	}
}

func TestRunRevertCheckAllOutcomes(t *testing.T) {
	ctx := context.Background()

	t.Run("pass when reverted prod code causes test assertion failure", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "fix widget", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
			"internal/widget/widget_test.go": "package widget\n// test Valid\n",
		})
		contract := sampleAcceptanceContract()
		summary, findings, _, err := RunRevertCheck(
			ctx, dir, baseSHA, headSHA,
			[]string{"internal/widget/widget.go", "internal/widget/widget_test.go"},
			contract, true, 10*time.Second,
			func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				// Confirm prod file was reverted to baseSHA during the check.
				b, _ := os.ReadFile(filepath.Join(workdir, "internal/widget/widget.go"))
				if !strings.Contains(string(b), "return false") {
					t.Fatalf("expected reverted prod file, got %s", string(b))
				}
				return []byte("--- FAIL: TestValid\nFAIL\n"), 1, errors.New("exit 1")
			},
		)
		if err != nil {
			t.Fatalf("RunRevertCheck: %v", err)
		}
		if !summary.RevertCheckRan || !summary.RevertCheckPassed || summary.RevertCheckOutcome != RevertOutcomePass || len(findings) != 0 {
			t.Fatalf("unexpected pass summary: %+v findings=%+v", summary, findings)
		}
		// Confirm defer restored prod file back to headSHA.
		restored, _ := os.ReadFile(filepath.Join(dir, "internal/widget/widget.go"))
		if !strings.Contains(string(restored), `s != ""`) {
			t.Fatalf("expected prod file restored to headSHA, got %s", string(restored))
		}
	})

	t.Run("fail when all checks still pass on reverted prod code", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "tautology test", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return true }\n",
			"internal/widget/widget_test.go": "package widget\n// no-op test\n",
		})
		contract := sampleAcceptanceContract()
		summary, findings, _, err := RunRevertCheck(
			ctx, dir, baseSHA, headSHA,
			[]string{"internal/widget/widget.go", "internal/widget/widget_test.go"},
			contract, true, 10*time.Second,
			func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("PASS\n"), 0, nil
			},
		)
		if err != nil {
			t.Fatalf("RunRevertCheck: %v", err)
		}
		if !summary.RevertCheckRan || summary.RevertCheckPassed || summary.RevertCheckOutcome != RevertOutcomeFail {
			t.Fatalf("unexpected fail summary: %+v", summary)
		}
		if len(findings) != 1 || findings[0].Code != FindingRevertCheckFailed {
			t.Fatalf("expected REVERT_CHECK_FAILED finding, got %+v", findings)
		}
	})

	t.Run("inconclusive_api_addition on build failure per Amendment 1.5", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "new API symbol", map[string]string{
			"internal/widget/new_api.go":      "package widget\nfunc NewAPI() int { return 1 }\n",
			"internal/widget/new_api_test.go": "package widget\n// calls NewAPI()\n",
		})
		contract := sampleAcceptanceContract()
		summary, findings, _, err := RunRevertCheck(
			ctx, dir, baseSHA, headSHA,
			[]string{"internal/widget/new_api.go", "internal/widget/new_api_test.go"},
			contract, true, 10*time.Second,
			func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("FAIL\tpkg [build failed]\nundefined: NewAPI\n"), 1, errors.New("exit 1")
			},
		)
		if err != nil {
			t.Fatalf("RunRevertCheck: %v", err)
		}
		if !summary.RevertCheckRan || summary.RevertCheckPassed || summary.RevertCheckOutcome != RevertOutcomeInconclusiveAPIAddition || len(findings) != 0 {
			t.Fatalf("unexpected inconclusive_api_addition summary: %+v findings=%+v", summary, findings)
		}
		// Newly added prod file must be restored back at headSHA.
		if _, statErr := os.Stat(filepath.Join(dir, "internal/widget/new_api.go")); statErr != nil {
			t.Fatalf("expected new_api.go restored after defer: %v", statErr)
		}
	})

	t.Run("skipped when disabled or only prod files changed", func(t *testing.T) {
		contract := sampleAcceptanceContract()
		s1, f1, _, err := RunRevertCheck(ctx, t.TempDir(), "a", "b", []string{"internal/widget/widget.go"}, contract, true, time.Second, nil)
		if err != nil || s1.RevertCheckRan || s1.RevertCheckOutcome != RevertOutcomeSkipped || len(f1) != 0 {
			t.Fatalf("unexpected prod-only skipped result: %+v %+v %v", s1, f1, err)
		}
		s2, f2, _, err := RunRevertCheck(ctx, t.TempDir(), "a", "b", []string{"internal/widget/widget.go", "internal/widget/widget_test.go"}, contract, false, time.Second, nil)
		if err != nil || s2.RevertCheckRan || s2.RevertCheckOutcome != RevertOutcomeSkipped || len(f2) != 0 {
			t.Fatalf("unexpected disabled skipped result: %+v %+v %v", s2, f2, err)
		}
	})
}

func TestRunCriticEndToEnd(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	ctx := context.Background()

	t.Run("Layer 2 PASS with detached worktree cleanup, zero-context prompt, and ledger event", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "implement widget", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
			"internal/widget/widget_test.go": "package widget\nfunc testHelper() {}\n",
		})
		// Create decoy transcript/board files that must never be included in prompt.
		if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, ".bsq", "board.jsonl"), []byte("SECRET_BOARD_TRANSCRIPT\n"), 0o600)

		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatalf("WriteAcceptanceContract: %v", err)
		}

		llmCalled := false
		var capturedWorkdir string
		res, err := RunCritic(ctx, CriticRunOptions{
			Workdir:  dir,
			TaskID:   contract.TaskID,
			BaseRef:  baseSHA,
			HeadRef:  headSHA,
			Session:  "FD-Test",
			PRNumber: 42,
			CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				b, _ := os.ReadFile(filepath.Join(workdir, "internal/widget/widget.go"))
				if strings.Contains(string(b), "return false") {
					return []byte("--- FAIL: TestValid\nFAIL\n"), 1, errors.New("exit 1")
				}
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
				llmCalled = true
				capturedWorkdir = req.Workdir
				if req.Workdir == dir {
					t.Fatal("expected detached worktree, not main workdir")
				}
				if strings.Contains(req.Prompt, "SECRET_BOARD_TRANSCRIPT") || strings.Contains(req.Prompt, "board.jsonl") {
					t.Fatalf("zero-context prompt leaked board/transcript")
				}
				return CriticVerdict{
					Verdict:     VerdictPass,
					CriticModel: "gemini-4-neon-high",
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if !llmCalled {
			t.Fatal("expected Layer 2 LLMRunner to be called")
		}
		if res.Verdict.Verdict != VerdictPass || res.Verdict.Attempt != 1 || res.Escalated {
			t.Fatalf("unexpected RunCritic PASS result: %+v", res)
		}
		if _, statErr := os.Stat(capturedWorkdir); !os.IsNotExist(statErr) {
			t.Fatalf("expected detached worktree %s to be cleaned up, statErr=%v", capturedWorkdir, statErr)
		}
		if _, statErr := os.Stat(res.VerdictPath); statErr != nil {
			t.Fatalf("expected persisted verdict at %s: %v", res.VerdictPath, statErr)
		}

		// Verify ledger EventCriticVerdict recorded.
		store, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(dir)})
		if err != nil {
			t.Fatalf("ledger.Open: %v", err)
		}
		defer func() { _ = store.Close() }()
		envs, _, err := store.ReadAll()
		if err != nil || len(envs) != 1 || envs[0].Type != ledger.EventCriticVerdict {
			t.Fatalf("expected 1 EventCriticVerdict in ledger, got %+v (err=%v)", envs, err)
		}
	})

	t.Run("Layer 1 fast-fail skips LLM on ownership violation", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"cmd/main.go": "package main\n",
		})
		headSHA := commitFiles(t, dir, "out of scope edit", map[string]string{
			"cmd/main.go": "package main\nfunc main() {}\n",
		})
		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatal(err)
		}

		res, err := RunCritic(ctx, CriticRunOptions{
			Workdir: dir,
			TaskID:  contract.TaskID,
			BaseRef: baseSHA,
			HeadRef: headSHA,
			CheckRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				t.Fatal("Layer 2 LLMRunner must NOT be called on Layer 1 fast-fail")
				return CriticVerdict{}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic fast-fail: %v", err)
		}
		if res.Verdict.Verdict != VerdictFail || res.Verdict.AntiFalsification.OwnershipViolations != 1 {
			t.Fatalf("unexpected fast-fail verdict: %+v", res.Verdict)
		}
	})

	t.Run("Amendment 1.5 inconclusive_api_addition escalates audit focus to Layer 2 LLM", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "new symbol", map[string]string{
			"internal/widget/new_api.go":      "package widget\nfunc NewAPI() int { return 42 }\n",
			"internal/widget/new_api_test.go": "package widget\n",
		})
		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatal(err)
		}

		llmCalled := false
		res, err := RunCritic(ctx, CriticRunOptions{
			Workdir: dir,
			TaskID:  contract.TaskID,
			BaseRef: baseSHA,
			HeadRef: headSHA,
			CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				if _, statErr := os.Stat(filepath.Join(workdir, "internal/widget/new_api.go")); os.IsNotExist(statErr) {
					return []byte("FAIL\tpkg [build failed]\nundefined: NewAPI\n"), 1, errors.New("exit 1")
				}
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
				llmCalled = true
				if req.AntiFalsification.RevertCheckOutcome != RevertOutcomeInconclusiveAPIAddition {
					t.Fatalf("expected inconclusive_api_addition, got %q", req.AntiFalsification.RevertCheckOutcome)
				}
				if !strings.Contains(req.Prompt, "inconclusive_api_addition") {
					t.Fatal("expected prompt to instruct Layer 2 to audit newly added symbols")
				}
				return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic Amendment 1.5: %v", err)
		}
		if !llmCalled || res.Verdict.Verdict != VerdictPass {
			t.Fatalf("expected Layer 2 LLM PASS on inconclusive_api_addition, got llmCalled=%v verdict=%+v", llmCalled, res.Verdict)
		}
	})

	t.Run("K=3 exhaustion formats 4-line Escalation Card and emits EventEscalationOpened", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "attempt 3", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
			"internal/widget/widget_test.go": "package widget\n// test\n",
		})
		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatal(err)
		}

		res, err := RunCritic(ctx, CriticRunOptions{
			Workdir:  dir,
			TaskID:   contract.TaskID,
			BaseRef:  baseSHA,
			HeadRef:  headSHA,
			Attempt:  3,
			PRNumber: 99,
			Session:  "FD-Test",
			CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				b, _ := os.ReadFile(filepath.Join(workdir, "internal/widget/widget.go"))
				if strings.Contains(string(b), "return false") {
					return []byte("--- FAIL: TestValid\nFAIL\n"), 1, errors.New("exit 1")
				}
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				return CriticVerdict{
					Verdict:     VerdictFail,
					CriticModel: "gemini-4-neon-high",
					BlockingFindings: []BlockingFinding{{
						Code:        FindingAssertionUnmet,
						File:        "internal/widget/widget.go",
						Line:        2,
						Message:     "negative path untested",
						Remediation: "add negative test case",
					}},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic K=3: %v", err)
		}
		if !res.Escalated {
			t.Fatal("expected Escalated=true at attempt 3")
		}
		for _, needle := range []string{
			"[escalate] critic-exhausted",
			"1. **Why this needs your approval:**",
			"2. **Blast radius:** PR #99",
			"3. **Verification status:**",
			"4. **Decision needed & CTO recommendation:**",
		} {
			if !strings.Contains(res.EscalationCard, needle) {
				t.Fatalf("expected %q in EscalationCard:\n%s", needle, res.EscalationCard)
			}
		}

		store, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(dir)})
		if err != nil {
			t.Fatalf("ledger.Open: %v", err)
		}
		defer func() { _ = store.Close() }()
		envs, _, err := store.ReadAll()
		if err != nil || len(envs) != 2 {
			t.Fatalf("expected 2 ledger events (CRITIC_VERDICT + ESCALATION_OPENED), got %+v (err=%v)", envs, err)
		}
		if envs[0].Type != ledger.EventCriticVerdict || envs[1].Type != ledger.EventEscalationOpened {
			t.Fatalf("unexpected ledger event types: %s, %s", envs[0].Type, envs[1].Type)
		}
	})
}

func TestBuildCriticPromptIncludes6AxisRubricAndTiers(t *testing.T) {
	t.Parallel()
	prompt := BuildCriticPrompt(
		sampleAcceptanceContract(),
		"diff --git a/a.go b/a.go\n",
		AntiFalsificationSummary{RevertCheckOutcome: RevertOutcomePass},
		nil,
		[]EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "PASS"}},
	)
	for _, want := range []string{
		"6-Axis Critic Review Rubric",
		"Contract & Correctness",
		"Security & Trust Boundaries",
		"Failure Boundaries, Concurrency & Resource Cleanup",
		"DRY & Minimum Surface",
		"Maintainability & Readability",
		"Repo Standards",
		"BLOCKING",
		"ADVISORY",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected %q in critic prompt:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Repository Coding Standards (Custom Rubric)") {
		t.Fatal("did not expect custom rubric header when no custom rubric provided")
	}
}

func TestCriticSeverityTiersBlockingVsAdvisory(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	diffSHA := strings.Repeat("0123456789abcdef", 4)

	t.Run("parseCriticLLMOutput allows PASS with advisory_findings and normalises severity", func(t *testing.T) {
		raw := fmt.Sprintf(`{
			"schema_version": "1.0",
			"task_id": "t1",
			"verdict": "PASS",
			"attempt": 1,
			"diff_sha": %q,
			"critic_model": "gemini-4-neon-high",
			"duration_ms": 120,
			"evidence_commands": [],
			"blocking_findings": [],
			"advisory_findings": [
				{
					"code": "DRY_NOTE",
					"file": "internal/widget/widget.go",
					"line": 10,
					"message": "helper could be reused",
					"remediation": "consider extracting shared helper"
				}
			]
		}`, diffSHA)
		v, err := parseCriticLLMOutput([]byte(raw))
		if err != nil {
			t.Fatalf("parseCriticLLMOutput: %v", err)
		}
		if v.Verdict != VerdictPass || len(v.BlockingFindings) != 0 || len(v.AdvisoryFindings) != 1 {
			t.Fatalf("unexpected parsed verdict: %+v", v)
		}
		if v.AdvisoryFindings[0].Severity != SeverityAdvisory {
			t.Fatalf("expected ADVISORY severity, got %q", v.AdvisoryFindings[0].Severity)
		}
		if err := ValidateCriticVerdict(v); err != nil {
			t.Fatalf("ValidateCriticVerdict: %v", err)
		}
	})

	t.Run("advisory-only findings in blocking_findings normalise to PASS", func(t *testing.T) {
		raw := fmt.Sprintf(`{
			"schema_version": "1.0",
			"task_id": "t1",
			"verdict": "FAIL",
			"attempt": 1,
			"diff_sha": %q,
			"critic_model": "gemini-4-neon-high",
			"duration_ms": 120,
			"evidence_commands": [],
			"blocking_findings": [
				{
					"code": "STYLE_NOTE",
					"severity": "ADVISORY",
					"file": "internal/widget/widget.go",
					"line": 4,
					"message": "minor naming nit",
					"remediation": "optional rename"
				}
			]
		}`, diffSHA)
		v, err := parseCriticLLMOutput([]byte(raw))
		if err != nil {
			t.Fatalf("parseCriticLLMOutput: %v", err)
		}
		if v.Verdict != VerdictPass || len(v.BlockingFindings) != 0 || len(v.AdvisoryFindings) != 1 {
			t.Fatalf("expected advisory-only finding to normalise to PASS, got %+v", v)
		}
	})

	t.Run("blocking finding forces FAIL even if LLM returned PASS", func(t *testing.T) {
		raw := fmt.Sprintf(`{
			"schema_version": "1.0",
			"task_id": "t1",
			"verdict": "PASS",
			"attempt": 1,
			"diff_sha": %q,
			"critic_model": "gemini-4-neon-high",
			"duration_ms": 120,
			"evidence_commands": [],
			"blocking_findings": [
				{
					"code": "ASSERTION_UNMET",
					"severity": "BLOCKING",
					"file": "internal/widget/widget.go",
					"line": 8,
					"message": "missing nil check",
					"remediation": "return error on nil input"
				}
			]
		}`, diffSHA)
		v, err := parseCriticLLMOutput([]byte(raw))
		if err != nil {
			t.Fatalf("parseCriticLLMOutput: %v", err)
		}
		if v.Verdict != VerdictFail || len(v.BlockingFindings) != 1 {
			t.Fatalf("expected blocking finding to force FAIL, got %+v", v)
		}
	})

	t.Run("RunCritic preserves advisory notes in persisted receipt on PASS", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "implement widget", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
			"internal/widget/widget_test.go": "package widget\nfunc testHelper() {}\n",
		})
		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatal(err)
		}

		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir: dir,
			TaskID:  contract.TaskID,
			BaseRef: baseSHA,
			HeadRef: headSHA,
			CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				b, _ := os.ReadFile(filepath.Join(workdir, "internal/widget/widget.go"))
				if strings.Contains(string(b), "return false") {
					return []byte("FAIL\n"), 1, errors.New("exit 1")
				}
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				return CriticVerdict{
					Verdict:     VerdictPass,
					CriticModel: "gemini-4-neon-high",
					AdvisoryFindings: []AdvisoryFinding{{
						Code:        "READABILITY_NIT",
						Severity:    SeverityAdvisory,
						File:        "internal/widget/widget.go",
						Line:        2,
						Message:     "add doc comment on exported Valid",
						Remediation: "document Valid behaviour",
					}},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if res.Verdict.Verdict != VerdictPass || len(res.Verdict.AdvisoryFindings) != 1 {
			t.Fatalf("expected PASS with 1 advisory finding, got %+v", res.Verdict)
		}
		persisted, err := LoadCriticVerdict(dir, contract.TaskID, 1)
		if err != nil {
			t.Fatalf("LoadCriticVerdict: %v", err)
		}
		if persisted.Verdict != VerdictPass || len(persisted.AdvisoryFindings) != 1 || persisted.AdvisoryFindings[0].Code != "READABILITY_NIT" {
			t.Fatalf("persisted receipt lost advisory findings: %+v", persisted)
		}
	})
}

func TestLoadCriticRubricAndPromptInjection(t *testing.T) {
	t.Run("missing rubric file gracefully returns empty without error", func(t *testing.T) {
		got, err := LoadCriticRubric(t.TempDir(), "")
		if err != nil || got != "" {
			t.Fatalf("LoadCriticRubric(missing) = (%q, %v), want (\"\", nil)", got, err)
		}
	})

	t.Run("loads default .bsq/critic-rubric.md", func(t *testing.T) {
		dir := t.TempDir()
		rubricPath := filepath.Join(dir, bsq.DefaultCriticRubric)
		if err := os.MkdirAll(filepath.Dir(rubricPath), 0o755); err != nil {
			t.Fatal(err)
		}
		want := "- Always wrap errors with %w\n- Use Australian spelling in docs"
		if err := os.WriteFile(rubricPath, []byte(want+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := LoadCriticRubric(dir, "")
		if err != nil || got != want {
			t.Fatalf("LoadCriticRubric(default) = (%q, %v), want (%q, nil)", got, err, want)
		}
	})

	t.Run("caps rubric cleanly at 16 KB", func(t *testing.T) {
		dir := t.TempDir()
		rubricPath := filepath.Join(dir, bsq.DefaultCriticRubric)
		if err := os.MkdirAll(filepath.Dir(rubricPath), 0o755); err != nil {
			t.Fatal(err)
		}
		oversized := strings.Repeat("a", bsq.MaxCriticRubricBytes+2048)
		if err := os.WriteFile(rubricPath, []byte(oversized), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := LoadCriticRubric(dir, "")
		if err != nil {
			t.Fatalf("LoadCriticRubric(oversized) error = %v", err)
		}
		if len(got) > bsq.MaxCriticRubricBytes {
			t.Fatalf("expected rubric length <= %d, got %d", bsq.MaxCriticRubricBytes, len(got))
		}
		if !strings.Contains(got, "truncated: custom critic rubric exceeded 16 KB limit") {
			t.Fatalf("expected truncation note in capped rubric, got tail %q", got[len(got)-80:])
		}
	})

	t.Run("BSQ_CRITIC_RUBRIC overrides default in RunCritic prompt", func(t *testing.T) {
		dir, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return false }\n",
			"internal/widget/widget_test.go": "package widget\n",
		})
		headSHA := commitFiles(t, dir, "implement widget", map[string]string{
			"internal/widget/widget.go":      "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
			"internal/widget/widget_test.go": "package widget\nfunc testHelper() {}\n",
		})
		contract := sampleAcceptanceContract()
		contract.BaseRef = baseSHA
		if err := WriteAcceptanceContract(dir, contract); err != nil {
			t.Fatal(err)
		}

		// Write both default and custom override files.
		if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, bsq.DefaultCriticRubric), []byte("DEFAULT_RUBRIC_RULE"), 0o644); err != nil {
			t.Fatal(err)
		}
		customFile := filepath.Join(t.TempDir(), "team-rubric.md")
		if err := os.WriteFile(customFile, []byte("TEAM_OVERRIDE_RULE: zero global mutable state"), 0o644); err != nil {
			t.Fatal(err)
		}

		var capturedPrompt string
		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir: dir,
			TaskID:  contract.TaskID,
			BaseRef: baseSHA,
			HeadRef: headSHA,
			Getenv: func(k string) string {
				if k == bsq.EnvCriticRubric {
					return customFile
				}
				return ""
			},
			CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
				b, _ := os.ReadFile(filepath.Join(workdir, "internal/widget/widget.go"))
				if strings.Contains(string(b), "return false") {
					return []byte("FAIL\n"), 1, errors.New("exit 1")
				}
				return []byte("PASS\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
				capturedPrompt = req.Prompt
				return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if res.Verdict.Verdict != VerdictPass {
			t.Fatalf("expected PASS, got %+v", res.Verdict)
		}
		if !strings.Contains(capturedPrompt, "TEAM_OVERRIDE_RULE: zero global mutable state") {
			t.Fatalf("expected custom rubric in prompt:\n%s", capturedPrompt)
		}
		if strings.Contains(capturedPrompt, "DEFAULT_RUBRIC_RULE") {
			t.Fatalf("did not expect default rubric when BSQ_CRITIC_RUBRIC overrides it")
		}
	})
}

func TestRunCriticDetachedWorktreeUnderStateDir(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	repo, baseSHA := initTestGitRepo(t, map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
	})
	headSHA := commitFiles(t, repo, "implement widget", map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
	})
	stateRoot := t.TempDir()
	contract := sampleAcceptanceContract()
	contract.TaskID = "t-state-wt"
	contract.BaseRef = baseSHA
	revertOff := false

	var seenWorktree string
	res, err := RunCritic(context.Background(), CriticRunOptions{
		Workdir:  repo,
		TaskID:   contract.TaskID,
		BaseRef:  baseSHA,
		HeadRef:  headSHA,
		StateDir: stateRoot,
		Contract: &contract,
		Config:   CriticConfig{RevertCheck: &revertOff},
		CheckRunner: func(_ context.Context, workdir, _ string, _ []string) ([]byte, int, error) {
			seenWorktree = workdir
			return []byte("ok\n"), 0, nil
		},
		LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
			return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunCritic: %v", err)
	}
	if res.Verdict.Verdict != VerdictPass {
		t.Fatalf("expected PASS, got %+v", res.Verdict)
	}
	wantPrefix := filepath.Join(stateRoot, "worktrees") + string(filepath.Separator)
	if !strings.HasPrefix(seenWorktree, wantPrefix) {
		t.Fatalf("detached critic worktree = %q, want prefix %q (must NOT use os.TempDir)", seenWorktree, wantPrefix)
	}
}

func TestBuildAgyCriticCommand_IsolatedGeminiSettings(t *testing.T) {
	xdg := t.TempDir()
	personalHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	t.Setenv("HOME", personalHome)
	t.Setenv("GEMINI_API_KEY", "sk-test-critic-key")

	cmd := BuildAgyCriticCommand(context.Background(), t.TempDir(), "/tmp/schema.json", "review diff", CriticConfig{Model: "gemini-4-neon-high"})
	var gotGeminiHome string
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, "GEMINI_CLI_HOME=") {
			gotGeminiHome = strings.TrimPrefix(entry, "GEMINI_CLI_HOME=")
			break
		}
	}
	wantHome := filepath.Join(xdg, "bsq", "agy-critic-home")
	if gotGeminiHome != wantHome {
		t.Fatalf("GEMINI_CLI_HOME = %q, want %q", gotGeminiHome, wantHome)
	}
	settingsData, err := os.ReadFile(filepath.Join(wantHome, ".gemini", "settings.json"))
	if err != nil {
		t.Fatalf("read isolated critic settings.json: %v", err)
	}
	if !strings.Contains(string(settingsData), `"modelProvider": "gemini"`) {
		t.Fatalf("expected modelProvider=gemini in isolated settings, got:\n%s", string(settingsData))
	}
	if _, err := os.Stat(filepath.Join(personalHome, ".gemini", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("personal HOME/.gemini/settings.json must not be created or mutated")
	}
}

func TestRunCritic_OrgPackMonotonicMerge(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	repo, baseSHA := initTestGitRepo(t, map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
	})
	headSHA := commitFiles(t, repo, "implement widget", map[string]string{
		"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
	})
	contract := sampleAcceptanceContract()
	contract.TaskID = "t-org-pack"
	contract.BaseRef = baseSHA
	revertOff := false

	orgPack := t.TempDir()
	if err := os.WriteFile(filepath.Join(orgPack, "policy.json"), []byte(`{
		"forbidden_globs": ["infra/**"],
		"required_checks": ["org-check"]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgPack, "critic-rubric.md"), []byte("Org mandatory rule"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoStateDir := bsq.ResolveRepoStatePath(repo, "")
	if err := os.MkdirAll(repoStateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoStateDir, "critic-rubric.md"), []byte("Repo extra rule"), 0o644); err != nil {
		t.Fatal(err)
	}

	var seenChecks []string
	var seenContract AcceptanceContract
	var seenPrompt string
	res, err := RunCritic(context.Background(), CriticRunOptions{
		Workdir:    repo,
		TaskID:     contract.TaskID,
		BaseRef:    baseSHA,
		HeadRef:    headSHA,
		StateDir:   t.TempDir(),
		OrgPackDir: orgPack,
		Contract:   &contract,
		Config:     CriticConfig{RevertCheck: &revertOff},
		CheckRunner: func(_ context.Context, _ string, cmdStr string, _ []string) ([]byte, int, error) {
			seenChecks = append(seenChecks, cmdStr)
			return []byte("ok\n"), 0, nil
		},
		LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
			seenContract = req.Contract
			seenPrompt = req.Prompt
			return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunCritic error: %v", err)
	}
	if res.Verdict.Verdict != VerdictPass {
		t.Fatalf("expected PASS, got %+v", res.Verdict)
	}
	if len(seenChecks) == 0 || seenChecks[0] != "org-check" {
		t.Fatalf("expected org-check to run first, got %v", seenChecks)
	}
	if len(seenContract.ForbiddenPaths) == 0 || seenContract.ForbiddenPaths[0] != "infra/**" {
		t.Fatalf("expected org forbidden glob merged into contract, got %v", seenContract.ForbiddenPaths)
	}
	orgIdx := strings.Index(seenPrompt, policy.OrgRubricHeading)
	repoIdx := strings.Index(seenPrompt, policy.RepoRubricHeading)
	if orgIdx < 0 || repoIdx < 0 || orgIdx >= repoIdx {
		t.Fatalf("expected policy.OrgRubricHeading before policy.RepoRubricHeading in prompt (org=%d, repo=%d)", orgIdx, repoIdx)
	}
}

func TestRunCritic_Layer1LinterIntegration(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("BSQ_ACORN", "")
	t.Run("blocking linter failure fast-fails Layer 1 with LINTER_FAILED", func(t *testing.T) {
		repo, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
		})
		headSHA := commitFiles(t, repo, "implement widget", map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
		})
		contract := sampleAcceptanceContract()
		contract.TaskID = "t-lint-block"
		contract.BaseRef = baseSHA
		revertOff := false

		llmCalled := false
		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir:  repo,
			TaskID:   contract.TaskID,
			BaseRef:  baseSHA,
			HeadRef:  headSHA,
			StateDir: t.TempDir(),
			Contract: &contract,
			Config:   CriticConfig{RevertCheck: &revertOff},
			CheckRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("ok\n"), 0, nil
			},
			LinterRunner: func(_ context.Context, _ LinterRunOptions) (LinterSuiteResult, error) {
				return LinterSuiteResult{
					Passed: false,
					BlockingFindings: []BlockingFinding{{
						Code:        FindingLinterFailed,
						Severity:    SeverityBlocking,
						File:        "internal/widget/widget.go",
						Line:        2,
						Message:     "[go-vet] unreachable code",
						Remediation: "fix diagnostics reported by go-vet",
					}},
					Evidence: []EvidenceCommand{{
						Command:  "go vet ./...",
						ExitCode: 1,
						Summary:  "1 diagnostic(s): unreachable code",
					}},
				}, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				llmCalled = true
				return CriticVerdict{Verdict: VerdictPass}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if llmCalled {
			t.Fatal("expected Layer 1 blocking linter to skip Layer 2 LLM")
		}
		if res.Verdict.Verdict != VerdictFail || len(res.Verdict.BlockingFindings) != 1 {
			t.Fatalf("expected FAIL with 1 blocking finding, got %+v", res.Verdict)
		}
		if res.Verdict.BlockingFindings[0].Code != FindingLinterFailed {
			t.Fatalf("expected code %s, got %+v", FindingLinterFailed, res.Verdict.BlockingFindings[0])
		}
	})

	t.Run("advisory linter finding passes Layer 1 and persists in AdvisoryFindings", func(t *testing.T) {
		repo, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
		})
		headSHA := commitFiles(t, repo, "implement widget", map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
		})
		contract := sampleAcceptanceContract()
		contract.TaskID = "t-lint-adv"
		contract.BaseRef = baseSHA
		revertOff := false

		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir:  repo,
			TaskID:   contract.TaskID,
			BaseRef:  baseSHA,
			HeadRef:  headSHA,
			StateDir: t.TempDir(),
			Contract: &contract,
			Config:   CriticConfig{RevertCheck: &revertOff},
			CheckRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("ok\n"), 0, nil
			},
			LinterRunner: func(_ context.Context, _ LinterRunOptions) (LinterSuiteResult, error) {
				return LinterSuiteResult{
					Passed: true,
					AdvisoryFindings: []AdvisoryFinding{{
						Code:        FindingLinterFailed,
						Severity:    SeverityAdvisory,
						File:        "internal/widget/widget.go",
						Line:        1,
						Message:     "[gofmt] file is not gofmt-formatted",
						Remediation: "fix diagnostics reported by gofmt",
					}},
					Evidence: []EvidenceCommand{{
						Command:  "gofmt -l",
						ExitCode: 0,
						Summary:  "1 unformatted Go file(s)",
					}},
				}, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if res.Verdict.Verdict != VerdictPass {
			t.Fatalf("expected PASS with advisory linter, got %+v", res.Verdict)
		}
		if len(res.Verdict.AdvisoryFindings) != 1 || res.Verdict.AdvisoryFindings[0].Code != FindingLinterFailed {
			t.Fatalf("expected 1 advisory linter finding, got %+v", res.Verdict.AdvisoryFindings)
		}
	})
}

func TestRunCriticSpecContractInjectionAndOutOfScopeCheck(t *testing.T) {
	t.Run("injects spec contract into prompt when valid spec exists", func(t *testing.T) {
		repo, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return false }\n",
		})
		headSHA := commitFiles(t, repo, "implement widget", map[string]string{
			"internal/widget/widget.go": "package widget\nfunc Valid(s string) bool { return s != \"\" }\n",
		})
		specJSON := `{
  "version": 1,
  "task_id": "widget-spec-1",
  "goal": "Validate widget inputs",
  "owned_globs": ["internal/widget/**"],
  "denied_globs": ["internal/secret/**"],
  "interfaces": [{"name": "Valid", "signature": "func Valid(s string) bool"}],
  "non_goals": ["Do not modify CLI"],
  "verify_commands": ["go test ./internal/widget/..."],
  "digest": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}`
		specPath := filepath.Join(repo, ".bsq", "spec.json")
		if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(specPath, []byte(specJSON), 0o644); err != nil {
			t.Fatal(err)
		}

		contract := sampleAcceptanceContract()
		contract.TaskID = "t-spec-inject"
		contract.BaseRef = baseSHA
		revertOff := false
		var capturedPrompt string

		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir:     repo,
			TaskID:      contract.TaskID,
			BaseRef:     baseSHA,
			HeadRef:     headSHA,
			StateDir:    t.TempDir(),
			Contract:    &contract,
			SkipLinters: true,
			Config:      CriticConfig{RevertCheck: &revertOff},
			CheckRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("ok\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, req CriticLLMRequest) (CriticVerdict, error) {
				capturedPrompt = req.Prompt
				return CriticVerdict{Verdict: VerdictPass, CriticModel: "gemini-4-neon-high"}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if res.Verdict.Verdict != VerdictPass {
			t.Fatalf("expected PASS, got %+v", res.Verdict)
		}
		if !strings.Contains(capturedPrompt, "## Pre-Build Spec Contract") || !strings.Contains(capturedPrompt, "widget-spec-1") {
			t.Fatalf("expected Pre-Build Spec Contract in Critic prompt, got:\n%s", capturedPrompt)
		}
	})

	t.Run("flags out-of-scope file against spec.json", func(t *testing.T) {
		repo, baseSHA := initTestGitRepo(t, map[string]string{
			"internal/widget/widget.go": "package widget\n",
			"internal/other/other.go":   "package other\n",
		})
		headSHA := commitFiles(t, repo, "touch other", map[string]string{
			"internal/other/other.go": "package other\nfunc X() {}\n",
		})
		specPath := filepath.Join(t.TempDir(), "spec.json")
		specJSON := `{
  "version": 1,
  "task_id": "widget-spec-2",
  "goal": "Only touch widget",
  "owned_globs": ["internal/widget/**"],
  "non_goals": ["Do not touch other"],
  "verify_commands": ["go test ./internal/widget/..."]
}`
		if err := os.WriteFile(specPath, []byte(specJSON), 0o644); err != nil {
			t.Fatal(err)
		}

		contract := sampleAcceptanceContract()
		contract.TaskID = "t-spec-scope"
		contract.BaseRef = baseSHA
		contract.OwnedPaths = []string{"internal/**"}
		revertOff := false

		res, err := RunCritic(context.Background(), CriticRunOptions{
			Workdir:     repo,
			TaskID:      contract.TaskID,
			BaseRef:     baseSHA,
			HeadRef:     headSHA,
			SpecPath:    specPath,
			StateDir:    t.TempDir(),
			Contract:    &contract,
			SkipLinters: true,
			Config:      CriticConfig{RevertCheck: &revertOff},
			CheckRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				return []byte("ok\n"), 0, nil
			},
			LLMRunner: func(_ context.Context, _ CriticLLMRequest) (CriticVerdict, error) {
				t.Fatal("LLMRunner should not be called when spec file-scope check fails")
				return CriticVerdict{}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunCritic: %v", err)
		}
		if res.Verdict.Verdict != VerdictFail {
			t.Fatalf("expected FAIL for out-of-scope spec file, got %+v", res.Verdict)
		}
		if res.Verdict.AntiFalsification == nil || res.Verdict.AntiFalsification.OwnershipViolations == 0 {
			t.Fatalf("expected ownership violation in anti_falsification, got %+v", res.Verdict.AntiFalsification)
		}
	})
}
