package telemetry

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

func TestTTLCacheAndArtifacts(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cachePath := filepath.Join(dir, "rollup.json")
	if err := SaveTTLJSON(cachePath, []string{"a", "b"}); err != nil {
		t.Fatalf("SaveTTLJSON: %v", err)
	}
	got, ok := LoadTTLJSON[[]string](cachePath, time.Now(), DefaultRollupTTL)
	if !ok || len(got) != 2 || got[0] != "a" {
		t.Fatalf("LoadTTLJSON = (%v, %v)", got, ok)
	}
	if _, expiredOK := LoadTTLJSON[[]string](cachePath, time.Now().Add(2*DefaultRollupTTL), DefaultRollupTTL); expiredOK {
		t.Fatal("expected expired TTL entry to miss")
	}

	// Verdict receipts, MQ queue, and LSP telemetry.
	workdir := filepath.Join(dir, "repo")
	verdictsDir := filepath.Join(workdir, ".bsq", "verdicts")
	mqDir := filepath.Join(workdir, ".bsq", "mq")
	if err := os.MkdirAll(verdictsDir, 0o755); err != nil {
		t.Fatalf("mkdir verdicts: %v", err)
	}
	if err := os.MkdirAll(mqDir, 0o755); err != nil {
		t.Fatalf("mkdir mq: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verdictsDir, "t1.json"), []byte(`{"task_id":"t1","verdict":"PASS","attempt":1,"duration_ms":120}`), 0o644); err != nil {
		t.Fatalf("write verdict: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mqDir, "queue.json"), []byte(`{"base_branch":"main","items":[{"pr_number":12,"state":"QUEUED"}]}`), 0o644); err != nil {
		t.Fatalf("write mq: %v", err)
	}
	lspLines := `{"ts":"2026-12-10T10:00:00Z","command":"def","server":"gopls","duration_ms":10,"hits":1,"daemon_used":true,"est_tool_calls_saved":2,"est_tokens_saved":1200}` + "\n"
	if err := os.WriteFile(filepath.Join(workdir, ".bsq", "lsp-telemetry.jsonl"), []byte(lspLines), 0o644); err != nil {
		t.Fatalf("write lsp: %v", err)
	}

	receipts, err := LoadVerdictReceipts(workdir)
	if err != nil || len(receipts) != 1 || receipts[0].Verdict != "PASS" {
		t.Fatalf("LoadVerdictReceipts = (%+v, %v)", receipts, err)
	}
	mq, err := LoadMQQueue(workdir)
	if err != nil || mq == nil || len(mq.Items) != 1 || mq.Items[0].PRNumber != 12 {
		t.Fatalf("LoadMQQueue = (%+v, %v)", mq, err)
	}
	lspSum, err := LoadLSPTelemetry(workdir, nil)
	if err != nil || lspSum.TotalCalls != 1 || lspSum.DaemonCalls != 1 || lspSum.EstTokensSaved != 1200 {
		t.Fatalf("LoadLSPTelemetry = (%+v, %v)", lspSum, err)
	}
}

func TestWorktreePathsCached(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available (#289)")
	}
	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wtRepo := filepath.Join(root, "wt-1")
	cacheDir := filepath.Join(root, "cache")

	runGit := func(cwd string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	runGit(mainRepo, "init", "-b", "main")
	runGit(mainRepo, "config", "user.email", "test@example.com")
	runGit(mainRepo, "config", "user.name", "Test")
	runGit(mainRepo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "init")
	runGit(mainRepo, "worktree", "add", "-b", "feat/wt", wtRepo)

	paths, err := WorktreePathsCached(mainRepo, cacheDir, DefaultRollupTTL)
	if err != nil {
		t.Fatalf("WorktreePathsCached: %v", err)
	}
	if len(paths) != 1 || NormaliseScopePath(paths[0]) != NormaliseScopePath(wtRepo) {
		t.Fatalf("WorktreePathsCached = %v, want [%s]", paths, wtRepo)
	}

	// Second call hits cache even if we check cache file exists.
	paths2, err := WorktreePathsCached(mainRepo, cacheDir, DefaultRollupTTL)
	if err != nil || len(paths2) != 1 {
		t.Fatalf("cached WorktreePathsCached = (%v, %v)", paths2, err)
	}
}

func TestCollectTranscriptUsageTwoPassSwarmAndLedgerSkip(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	brainDir := filepath.Join(root, "brain")
	claudeDir := filepath.Join(root, "claude")
	cacheDir := filepath.Join(root, "cache")
	workdir := filepath.Join(root, "repo")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}

	// Swarm run: coord-1 has no repo tool calls, worker-1 touches workdir.
	coordID := "coord-1"
	workerID := "worker-1"
	skippedID := "ledger-done"
	for _, id := range []string{coordID, workerID, skippedID} {
		if err := os.MkdirAll(filepath.Join(brainDir, id, ".system_generated", "logs"), 0o755); err != nil {
			t.Fatalf("mkdir logs: %v", err)
		}
	}
	if err := os.MkdirAll(filepath.Join(brainDir, coordID, ".system_generated", "swarm"), 0o755); err != nil {
		t.Fatalf("mkdir swarm: %v", err)
	}
	members := `{"title":"Swarm","members":{"cto":{"conversation_id":"` + coordID + `","role":"cto","model":"gemini-3"},"w1":{"conversation_id":"` + workerID + `","role":"worker","model":"gemini-2.5-flash","workspace":"` + filepath.ToSlash(workdir) + `"},"skip":{"conversation_id":"` + skippedID + `","role":"worker"}}}`
	if err := os.WriteFile(filepath.Join(brainDir, coordID, ".system_generated", "swarm", "members.json"), []byte(members), 0o644); err != nil {
		t.Fatalf("write members: %v", err)
	}

	coordLine := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:00:00Z","model":"gemini-3","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":500}` + "\n"
	workerLine := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:01:00Z","model":"gemini-2.5-flash","input_tokens":2000,"cache_read_tokens":8000,"output_tokens":1000,"tool_calls":[{"name":"edit_file","args":{"Path":"` + filepath.ToSlash(filepath.Join(workdir, "a.go")) + `"}}]}` + "\n"
	skippedLine := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:01:00Z","model":"gemini-3","input_tokens":99999,"cache_read_tokens":0,"output_tokens":999}` + "\n"

	if err := os.WriteFile(filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl"), []byte(coordLine), 0o644); err != nil {
		t.Fatalf("write coord: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, workerID, ".system_generated", "logs", "transcript.jsonl"), []byte(workerLine), 0o644); err != nil {
		t.Fatalf("write worker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, skippedID, ".system_generated", "logs", "transcript.jsonl"), []byte(skippedLine), 0o644); err != nil {
		t.Fatalf("write skipped: %v", err)
	}

	// Also add one Claude session touching workdir.
	encoded := EncodeClaudeProjectPath(workdir)
	cProj := filepath.Join(claudeDir, "projects", encoded)
	if err := os.MkdirAll(cProj, 0o755); err != nil {
		t.Fatalf("mkdir claude proj: %v", err)
	}
	cLine := `{"type":"assistant","sessionId":"cl-1","cwd":"` + filepath.ToSlash(workdir) + `","timestamp":"2026-12-10T10:02:00Z","message":{"id":"m1","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":500,"cache_creation_input_tokens":500,"cache_read_input_tokens":4000,"output_tokens":200},"content":"ok"}}` + "\n"
	if err := os.WriteFile(filepath.Join(cProj, "cl-1.jsonl"), []byte(cLine), 0o644); err != nil {
		t.Fatalf("write claude: %v", err)
	}

	var parses int
	res := CollectTranscriptUsage(UsageRollupOptions{
		BrainDir:                brainDir,
		ClaudeDir:               claudeDir,
		Workdirs:                []string{workdir},
		LedgerSessionsWithUsage: map[string]bool{skippedID: true},
		CacheDir:                cacheDir,
		OnParse:                 func(string) { parses++ },
	})

	if parses != 3 {
		t.Fatalf("expected 3 cold parses, got %d", parses)
	}
	// Total input: 1000 + 2000 + (500+500) = 4000; cached: 9000 + 8000 + 4000 = 21000; output: 500 + 1000 + 200 = 1700.
	if res.InputTokens != 4000 || res.CachedTokens != 21000 || res.OutputTokens != 1700 {
		t.Fatalf("unexpected totals: in=%d cached=%d out=%d", res.InputTokens, res.CachedTokens, res.OutputTokens)
	}
	if len(res.Sessions) != 3 {
		t.Fatalf("Sessions = %d, want 3", len(res.Sessions))
	}
	if res.ByRole[roles.KindCTO] == nil || res.ByRole[roles.KindBuilder] == nil {
		t.Fatalf("expected CTO and Builder role breakdowns, got %+v", res.ByRole)
	}
	if res.ByModel["gemini-3"] == nil || res.ByModel["claude-sonnet-4-6"] == nil {
		t.Fatalf("expected model breakdowns, got %+v", res.ByModel)
	}

	// Second run should hit DiskTranscriptCache with 0 parses!
	var warmParses int
	res2 := CollectTranscriptUsage(UsageRollupOptions{
		BrainDir:                brainDir,
		ClaudeDir:               claudeDir,
		Workdirs:                []string{workdir},
		LedgerSessionsWithUsage: map[string]bool{skippedID: true},
		CacheDir:                cacheDir,
		OnParse:                 func(string) { warmParses++ },
	})
	if warmParses != 0 || res2.InputTokens != res.InputTokens || res2.CachedTokens != res.CachedTokens {
		t.Fatalf("expected 0 warm parses and identical totals, got parses=%d in=%d", warmParses, res2.InputTokens)
	}

	// Append a line to worker-1 and verify incremental tailing works.
	f, err := os.OpenFile(filepath.Join(brainDir, workerID, ".system_generated", "logs", "transcript.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	extra := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:03:00Z","model":"gemini-2.5-flash","input_tokens":300,"cache_read_tokens":700,"output_tokens":50}` + "\n"
	if _, err := f.WriteString(extra); err != nil {
		t.Fatalf("append: %v", err)
	}
	_ = f.Close()

	var incParses int
	res3 := CollectTranscriptUsage(UsageRollupOptions{
		BrainDir:                brainDir,
		ClaudeDir:               claudeDir,
		Workdirs:                []string{workdir},
		LedgerSessionsWithUsage: map[string]bool{skippedID: true},
		CacheDir:                cacheDir,
		OnParse:                 func(string) { incParses++ },
	})
	if incParses != 1 || res3.InputTokens != 4300 || res3.CachedTokens != 21700 {
		t.Fatalf("expected 1 incremental parse and updated totals (in=4300, cached=21700), got parses=%d in=%d cached=%d", incParses, res3.InputTokens, res3.CachedTokens)
	}
}

func TestDedupeSortedStringsAndLSPZeroTimestampWindow(t *testing.T) {
	t.Parallel()

	got := dedupeSortedStrings([]string{"z", "a", "", "m", "a", "b"})
	want := []string{"a", "b", "m", "z"}
	if !slices.Equal(got, want) {
		t.Fatalf("dedupeSortedStrings = %v, want %v", got, want)
	}

	workdir := t.TempDir()
	bsqDir := filepath.Join(workdir, ".bsq")
	if err := os.MkdirAll(bsqDir, 0o755); err != nil {
		t.Fatalf("mkdir .bsq: %v", err)
	}
	lines := `{"command":"def","server":"gopls","duration_ms":5,"hits":1}` + "\n" +
		`{"ts":"2026-12-10T10:00:00Z","command":"refs","server":"gopls","duration_ms":8,"hits":1}` + "\n"
	if err := os.WriteFile(filepath.Join(bsqDir, "lsp-telemetry.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatalf("write lsp-telemetry.jsonl: %v", err)
	}

	// Nil since includes both zero and non-zero timestamps.
	all, err := LoadLSPTelemetry(workdir, nil)
	if err != nil || all.TotalCalls != 2 {
		t.Fatalf("LoadLSPTelemetry(nil) = (%+v, %v), want TotalCalls=2", all, err)
	}

	// Non-zero since excludes zero-timestamp events, matching InWindow.
	since := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	windowed, err := LoadLSPTelemetry(workdir, &since)
	if err != nil || windowed.TotalCalls != 1 || windowed.ByCommand["refs"] != 1 {
		t.Fatalf("LoadLSPTelemetry(&since) = (%+v, %v), want TotalCalls=1 refs=1", windowed, err)
	}
}
