package bsq

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupRepomapFixtureRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	alphaSrc := `package alpha

// Greeter formats greetings for callers.
type Greeter struct {
	Name string
}

func Greet(name string) string {
	return "hello " + name
}
`
	betaSrc := `package beta

func Sum(a, b int) int {
	return a + b
}
`
	if err := os.WriteFile(filepath.Join(dir, "pkg", "alpha", "alpha.go"), []byte(alphaSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "beta", "beta.go"), []byte(betaSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func extractSessionStartSystemMessage(t *testing.T, raw string) string {
	t.Helper()
	var parsed struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal session-start output %q: %v", raw, err)
	}
	if len(parsed.InjectSteps) == 0 {
		t.Fatalf("expected injectSteps in session-start output, got %q", raw)
	}
	return parsed.InjectSteps[0].SystemMessage.SystemMessage
}

func TestSessionStartRepomapPrefix_DeterminismAndRelativePaths(t *testing.T) {
	repo := setupRepomapFixtureRepo(t)
	env := testEnvLookup(map[string]string{
		"BSQ_ROLE": "builder",
	})

	var out1, out2 bytes.Buffer
	RunHook("session-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &out1, "/dev/null", env)
	RunHook("session-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &out2, "/dev/null", env)

	msg1 := extractSessionStartSystemMessage(t, out1.String())
	msg2 := extractSessionStartSystemMessage(t, out2.String())
	if msg1 != msg2 {
		t.Fatalf("expected byte-identical deterministic output across runs:\n--- run1 ---\n%s\n--- run2 ---\n%s", msg1, msg2)
	}
	if !strings.HasPrefix(msg1, "# Repository Symbol Map (Immutable Prefix)\n") {
		t.Fatalf("expected repo map header at leading prefix, got:\n%s", msg1)
	}
	for _, want := range []string{
		"# Prefix-SHA256:",
		"pkg/alpha/alpha.go",
		"pkg/beta/beta.go",
		"Navigation (bsq lsp-first):",
		"bsq lsp def",
		"bsq lsp refs",
		"bsq lsp hover",
		"bsq lsp syms",
	} {
		if !strings.Contains(msg1, want) {
			t.Fatalf("expected %q in repomap prefix, got:\n%s", want, msg1)
		}
	}
	if strings.Contains(msg1, repo) {
		t.Fatalf("expected relative paths only (no absolute workdir %q), got:\n%s", repo, msg1)
	}
}

func TestSessionStartRepomapPrefix_LeadingPrefixBeforeVolatileContext(t *testing.T) {
	repo := setupRepomapFixtureRepo(t)

	// Two workers on the same repo snapshot with different volatile port/scratch values
	// must share an identical leading repomap + lsp-first prefix.
	runWorker := func(role, portBase, scratchDir string) string {
		var out bytes.Buffer
		env := testEnvLookup(map[string]string{
			"BSQ_ROLE":        role,
			"BSQ_SESSION":     "BS-test",
			"BSQ_PORT_BASE":   portBase,
			"BSQ_SCRATCH_DIR": scratchDir,
		})
		RunHook("session-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &out, "/dev/null", env)
		return extractSessionStartSystemMessage(t, out.String())
	}

	msg1 := runWorker("builder", "20100", filepath.Join(t.TempDir(), "s1"))
	msg2 := runWorker("builder", "20200", filepath.Join(t.TempDir(), "s2"))

	const volatileMarker = "Worktree runtime isolation:"
	idx1 := strings.Index(msg1, volatileMarker)
	idx2 := strings.Index(msg2, volatileMarker)
	if idx1 <= 0 || idx2 <= 0 {
		t.Fatalf("expected %q after repomap prefix; idx1=%d idx2=%d", volatileMarker, idx1, idx2)
	}
	navIdx := strings.Index(msg1, "Navigation (bsq lsp-first):")
	if navIdx < 0 || navIdx > idx1 {
		t.Fatalf("expected lsp-first guidance before %q (navIdx=%d, volatileIdx=%d)", volatileMarker, navIdx, idx1)
	}
	if msg1[:idx1] != msg2[:idx2] {
		t.Fatalf("expected identical leading prefix across workers before volatile context:\n--- w1 ---\n%s\n--- w2 ---\n%s", msg1[:idx1], msg2[:idx2])
	}

	// Orchestrator/CTO sessions also place repomap prefix before volatile session header and ports.
	orchMsg := runWorker("orchestrator", "20300", filepath.Join(t.TempDir(), "s3"))
	orchIdx := strings.Index(orchMsg, "BSQ_ROLE=orchestrator is ACTIVE")
	if orchIdx <= 0 {
		t.Fatalf("expected repomap prefix before orchestrator header, got:\n%s", orchMsg)
	}
	if orchMsg[:orchIdx] != msg1[:idx1] {
		t.Fatalf("expected orchestrator leading prefix to match builder leading prefix")
	}
}

func TestSessionStartRepomapPrefix_OptOutCustomBudgetAndPMExclusion(t *testing.T) {
	repo := setupRepomapFixtureRepo(t)

	// Opt-out via BSQ_REPOMAP_PREFIX=0 disables injection cleanly.
	for _, offVal := range []string{"0", "false", "off"} {
		var out bytes.Buffer
		env := testEnvLookup(map[string]string{
			"BSQ_ROLE":       "builder",
			EnvRepomapPrefix: offVal,
		})
		RunHook("session-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &out, "/dev/null", env)
		if out.String() != "{}\n" {
			t.Fatalf("expected \"{}\" when %s=%s, got %q", EnvRepomapPrefix, offVal, out.String())
		}
	}

	// PM role does not receive repo map injection.
	var outPM bytes.Buffer
	RunHook("session-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &outPM, "/dev/null", testEnvLookup(map[string]string{
		"BSQ_ROLE":    "pm",
		"BSQ_SESSION": "BS-PM-test",
	}))
	pmMsg := extractSessionStartSystemMessage(t, outPM.String())
	if strings.Contains(pmMsg, "# Repository Symbol Map") {
		t.Fatalf("did not expect repomap prefix for pm role, got:\n%s", pmMsg)
	}

	// Custom budget via BSQ_REPOMAP_BUDGET constrains output.
	full := buildSessionStartRepomapPrefix(repo, testEnvLookup(nil))
	small := buildSessionStartRepomapPrefix(repo, testEnvLookup(map[string]string{
		EnvRepomapBudget: "25",
	}))
	if small == "" {
		t.Fatalf("expected non-empty output even with small budget")
	}
	if len(small) >= len(full) {
		t.Fatalf("expected small budget (%d bytes) < full budget (%d bytes)", len(small), len(full))
	}
}

func TestSessionStartRepomapPrefix_GracefulDegradation(t *testing.T) {
	// Empty directory.
	emptyDir := t.TempDir()
	var outEmpty bytes.Buffer
	RunHook("session-start", strings.NewReader(`{"cwd":"`+emptyDir+`"}`), &outEmpty, "/dev/null", testEnvLookup(map[string]string{
		"BSQ_ROLE": "builder",
	}))
	if outEmpty.String() != "{}\n" {
		t.Fatalf("expected \"{}\" on empty dir, got %q", outEmpty.String())
	}

	// Non-code directory (.txt only).
	nonRepoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonRepoDir, "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	var outNonRepo bytes.Buffer
	RunHook("session-start", strings.NewReader(`{"cwd":"`+nonRepoDir+`"}`), &outNonRepo, "/dev/null", testEnvLookup(map[string]string{
		"BSQ_ROLE": "builder",
	}))
	if outNonRepo.String() != "{}\n" {
		t.Fatalf("expected \"{}\" on non-code dir, got %q", outNonRepo.String())
	}

	// Non-existent directory must not panic or fail.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if got := buildSessionStartRepomapPrefix(missingDir, testEnvLookup(nil)); got != "" {
		t.Fatalf("expected empty string on missing dir, got %q", got)
	}
}

func TestSubagentStartRepomapPrefix_PrecedesVolatileContext(t *testing.T) {
	repo := setupRepomapFixtureRepo(t)
	var out bytes.Buffer
	RunHook("subagent-start", strings.NewReader(`{"cwd":"`+repo+`"}`), &out, "/dev/null", testEnvLookup(map[string]string{
		"BSQ_ROLE":      "builder",
		"BSQ_PORT_BASE": "20400",
	}))
	var parsed struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal subagent-start output %q: %v", out.String(), err)
	}
	ctx := parsed.HookSpecificOutput.AdditionalContext
	if !strings.HasPrefix(ctx, "# Repository Symbol Map (Immutable Prefix)\n") {
		t.Fatalf("expected repomap prefix at start of SubagentStart additionalContext, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "Navigation (bsq lsp-first):") {
		t.Fatalf("expected lsp-first guidance in SubagentStart additionalContext, got:\n%s", ctx)
	}
}
