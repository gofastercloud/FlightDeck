package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func setupGitRepomapFixtureRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed (#289)")
	}
	repo := setupRepomapFixtureRepo(t)
	runGitCmd(t, repo, "init")
	runGitCmd(t, repo, "config", "user.email", "test@example.com")
	runGitCmd(t, repo, "config", "user.name", "Test User")
	runGitCmd(t, repo, "config", "commit.gpgsign", "false")
	runGitCmd(t, repo, "add", ".")
	runGitCmd(t, repo, "commit", "-m", "initial commit")
	return repo
}

func TestRepomapDiskCache_WarmHitSpeedAndInvalidation(t *testing.T) {
	repo := setupGitRepomapFixtureRepo(t)
	env := testEnvLookup(nil)

	// Cold call populates .bsq/repomap-prefix-1500.json.
	first := buildSessionStartRepomapPrefix(repo, env)
	if !strings.Contains(first, "Greeter") {
		t.Fatalf("expected Greeter in initial prefix:\n%s", first)
	}
	cacheFile := filepath.Join(repo, ".bsq", "repomap-prefix-1500.json")
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("expected cache file %s to exist: %v", cacheFile, err)
	}

	// Warm cache hit must be <2ms and byte-identical.
	start := time.Now()
	warm := buildSessionStartRepomapPrefix(repo, env)
	elapsed := time.Since(start)
	if warm != first {
		t.Fatalf("warm cache mismatch:\n--- first ---\n%s\n--- warm ---\n%s", first, warm)
	}
	if elapsed >= 2*time.Millisecond {
		t.Fatalf("warm cache hit took %v, expected <2ms", elapsed)
	}

	// 1. Untracked .go file added -> cache invalidates.
	untrackedPath := filepath.Join(repo, "pkg", "gamma", "gamma.go")
	if err := os.MkdirAll(filepath.Dir(untrackedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untrackedPath, []byte("package gamma\n\nfunc GammaInit() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterUntracked := buildSessionStartRepomapPrefix(repo, env)
	if !strings.Contains(afterUntracked, "GammaInit") {
		t.Fatalf("expected untracked GammaInit after cache invalidation:\n%s", afterUntracked)
	}

	// 2. Untracked .go file modified -> cache invalidates again.
	time.Sleep(2 * time.Millisecond)
	if err := os.WriteFile(untrackedPath, []byte("package gamma\n\nfunc GammaUpdated() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterUntrackedEdit := buildSessionStartRepomapPrefix(repo, env)
	if !strings.Contains(afterUntrackedEdit, "GammaUpdated") || strings.Contains(afterUntrackedEdit, "GammaInit") {
		t.Fatalf("expected GammaUpdated after untracked file modification:\n%s", afterUntrackedEdit)
	}

	// 3. Commit changes HEAD -> cache invalidates cleanly.
	runGitCmd(t, repo, "add", ".")
	runGitCmd(t, repo, "commit", "-m", "add gamma")
	afterCommit := buildSessionStartRepomapPrefix(repo, env)
	if afterCommit != afterUntrackedEdit {
		t.Fatalf("expected identical rendered content after committing gamma")
	}

	// 4. Modify tracked file in working tree -> cache invalidates.
	time.Sleep(2 * time.Millisecond)
	betaPath := filepath.Join(repo, "pkg", "beta", "beta.go")
	if err := os.WriteFile(betaPath, []byte("package beta\n\nfunc Sum(a, b int) int { return a + b }\nfunc Multiply(a, b int) int { return a * b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterTrackedEdit := buildSessionStartRepomapPrefix(repo, env)
	if !strings.Contains(afterTrackedEdit, "Multiply") {
		t.Fatalf("expected Multiply after tracked file modification:\n%s", afterTrackedEdit)
	}
}

func TestRepomapDiskCache_CorruptAndReadOnlyDegradation(t *testing.T) {
	t.Parallel()
	repo := setupGitRepomapFixtureRepo(t)
	env := testEnvLookup(nil)

	// Corrupt cache JSON must degrade gracefully and self-heal.
	bsqDir := filepath.Join(repo, ".bsq")
	if err := os.MkdirAll(bsqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheFile := filepath.Join(bsqDir, "repomap-prefix-1500.json")
	if err := os.WriteFile(cacheFile, []byte("{corrupt json"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := buildSessionStartRepomapPrefix(repo, env)
	if !strings.Contains(got, "Greeter") {
		t.Fatalf("expected valid repomap despite corrupt cache:\n%s", got)
	}
	var healed repomapPrefixCache
	raw, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatalf("read healed cache: %v", err)
	}
	if err := json.Unmarshal(raw, &healed); err != nil {
		t.Fatalf("expected healed valid JSON cache, got %v", err)
	}

	// Unwritable .bsq path (file blocking directory creation) must still return fresh prefix.
	repo2 := setupGitRepomapFixtureRepo(t)
	if err := os.WriteFile(filepath.Join(repo2, ".bsq"), []byte("blocker"), 0o644); err != nil {
		t.Fatal(err)
	}
	got2 := buildSessionStartRepomapPrefix(repo2, env)
	if !strings.Contains(got2, "Greeter") {
		t.Fatalf("expected fresh repomap when .bsq is unwritable:\n%s", got2)
	}
}

func TestRepomapDiskCache_ConcurrentBuilderSpawns(t *testing.T) {
	t.Parallel()
	repo := setupGitRepomapFixtureRepo(t)
	env := testEnvLookup(nil)

	const workers = 12
	results := make([]string, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx] = buildSessionStartRepomapPrefix(repo, env)
		}(i)
	}
	wg.Wait()

	for i := 1; i < workers; i++ {
		if results[i] == "" || results[i] != results[0] {
			t.Fatalf("worker %d mismatch:\n--- 0 ---\n%s\n--- %d ---\n%s", i, results[0], i, results[i])
		}
	}
	raw, err := os.ReadFile(filepath.Join(repo, ".bsq", "repomap-prefix-1500.json"))
	if err != nil {
		t.Fatalf("read concurrent cache: %v", err)
	}
	var cached repomapPrefixCache
	if err := json.Unmarshal(raw, &cached); err != nil {
		t.Fatalf("expected atomic valid JSON after concurrent spawns: %v", err)
	}
}
