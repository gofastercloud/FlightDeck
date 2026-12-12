package gate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	runGitTestCmd(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "README.md")
	runGitTestCmd(t, dir, "commit", "-m", "initial commit")
	return dir
}

type fakeGHCall struct {
	Kind string
	PR   int
	Args []string
	Body string
}

type fakeGHRunner struct {
	mu       sync.Mutex
	calls    []fakeGHCall
	checkSeq map[int][]MQGHChecksStatus
	checkIdx map[int]int
	mergeErr error
	onMerge  func(opts MQGHMergeOptions)
}

func (f *fakeGHRunner) CommentPR(_ context.Context, _ string, prNumber int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeGHCall{Kind: "comment", PR: prNumber, Body: body})
	return nil
}

func (f *fakeGHRunner) CheckPR(_ context.Context, _ string, prNumber int) (MQGHChecksStatus, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeGHCall{Kind: "check", PR: prNumber})
	seq := f.checkSeq[prNumber]
	if len(seq) == 0 {
		return MQGHChecksPassed, "all checks passed", nil
	}
	idx := f.checkIdx[prNumber]
	if idx >= len(seq) {
		idx = len(seq) - 1
	}
	f.checkIdx[prNumber] = idx + 1
	st := seq[idx]
	if st == MQGHChecksFailed {
		return st, "unit tests failed", nil
	}
	if st == MQGHChecksPending {
		return st, "pending", nil
	}
	return MQGHChecksPassed, "ok", nil
}

func (f *fakeGHRunner) MergePR(_ context.Context, _ string, opts MQGHMergeOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	args := BuildGHMergeArgs(opts)
	f.calls = append(f.calls, fakeGHCall{Kind: "merge", PR: opts.PRNumber, Args: args, Body: opts.Body})
	if f.onMerge != nil {
		f.onMerge(opts)
	}
	return f.mergeErr
}

func TestMQResolveConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envFile := strings.Join([]string{
		"BSQ_MQ_BATCH_SIZE=6",
		"BSQ_MQ_VERIFY_TIMEOUT=3m",
		"BSQ_MQ_FLAKY_RETRIES=2",
		"BSQ_MQ_MERGE_METHOD=rebase",
		"BSQ_MQ_CHECK_INTERVAL=25s",
		"BSQ_MERGE_POLICY=ci-green",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte(envFile), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tier 4: compiled defaults when workdir has no .bsq.env and no env.
	defCfg := ResolveMQConfig("", MQConfig{}, func(string) string { return "" })
	if defCfg.BatchSize != int(bsq.DefaultMQBatchSize) ||
		defCfg.VerifyTimeout != bsq.DefaultMQVerifyTimeout ||
		defCfg.FlakyRetries != int(bsq.DefaultMQFlakyRetries) ||
		defCfg.MergeMethod != bsq.DefaultMQMergeMethod ||
		defCfg.CheckInterval != bsq.DefaultMQCheckInterval ||
		defCfg.MergePolicy != bsq.MergePolicyAuto ||
		defCfg.BaseBranch != "main" {
		t.Fatalf("unexpected default config: %+v", defCfg)
	}

	// Tier 3: .bsq.env
	fileCfg := ResolveMQConfig(dir, MQConfig{}, func(string) string { return "" })
	if fileCfg.BatchSize != 6 || fileCfg.VerifyTimeout != 3*time.Minute ||
		fileCfg.FlakyRetries != 2 || fileCfg.MergeMethod != "rebase" ||
		fileCfg.CheckInterval != 25*time.Second || fileCfg.MergePolicy != bsq.MergePolicyCIGreen {
		t.Fatalf("unexpected .bsq.env config: %+v", fileCfg)
	}

	// Tier 2: getenv overrides .bsq.env (including 0 flaky retries and invalid method fallback).
	envMap := map[string]string{
		bsq.EnvMQBatchSize:    "8",
		bsq.EnvMQFlakyRetries: "0",
		bsq.EnvMQMergeMethod:  "merge",
		"BSQ_MERGE_POLICY":    "human-approval",
	}
	envCfg := ResolveMQConfig(dir, MQConfig{}, func(k string) string { return envMap[k] })
	if envCfg.BatchSize != 8 || envCfg.FlakyRetries != 0 || envCfg.MergeMethod != "merge" || envCfg.MergePolicy != bsq.MergePolicyHumanApproval {
		t.Fatalf("unexpected env config: %+v", envCfg)
	}

	// Tier 1: explicit overrides env; invalid explicit merge method falls back to default.
	expCfg := ResolveMQConfig(dir, MQConfig{
		BatchSize:   2,
		MergeMethod: "invalid-method",
		MergePolicy: bsq.MergePolicyAuto,
		BaseBranch:  "develop",
	}, func(k string) string { return envMap[k] })
	if expCfg.BatchSize != 2 || expCfg.MergeMethod != bsq.DefaultMQMergeMethod || expCfg.MergePolicy != bsq.MergePolicyAuto || expCfg.BaseBranch != "develop" {
		t.Fatalf("unexpected explicit config: %+v", expCfg)
	}
}

func TestMQStoreLifecycleAndFlock(t *testing.T) {
	dir := initTempGitRepo(t)
	store, err := LoadMQStore(dir)
	if err != nil {
		t.Fatalf("LoadMQStore missing: %v", err)
	}
	if store.SchemaVersion != MQSchemaVersion || store.BaseBranch != "main" || len(store.Items) != 0 {
		t.Fatalf("unexpected initial store: %+v", store)
	}

	now := time.Now().UTC().Truncate(time.Second)
	store.Items = []MQItem{
		{PRNumber: 10, TaskID: "t-10", Branch: "feat/10", HeadSHA: "aaa", State: MQStateQueued, EnqueuedAt: now, UpdatedAt: now},
		{PRNumber: 11, TaskID: "t-11", Branch: "feat/11", HeadSHA: "bbb", State: MQStateMerged, EnqueuedAt: now, UpdatedAt: now},
	}
	if err := SaveMQStore(dir, store); err != nil {
		t.Fatalf("SaveMQStore: %v", err)
	}

	// Verify .git/info/exclude contains .bsq/.
	excludeData, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(excludeData), ".bsq/") {
		t.Fatalf("expected .bsq/ in .git/info/exclude, got %q (err=%v)", string(excludeData), err)
	}

	paused, err := PauseMQ(dir)
	if err != nil || !paused.Paused {
		t.Fatalf("PauseMQ = (%+v, %v)", paused, err)
	}
	resumed, err := ResumeMQ(dir)
	if err != nil || resumed.Paused {
		t.Fatalf("ResumeMQ = (%+v, %v)", resumed, err)
	}

	ejected, err := EjectMQ(dir, 10, "conflict", []string{"a.go"})
	if err != nil || ejected.State != MQStateEjected || len(ejected.ConflictFiles) != 1 {
		t.Fatalf("EjectMQ = (%+v, %v)", ejected, err)
	}

	loaded, err := LoadMQStore(dir)
	if err != nil {
		t.Fatalf("LoadMQStore: %v", err)
	}
	sum := SummariseMQStore(loaded)
	if sum.Total != 2 || sum.Ejected != 1 || sum.Merged != 1 {
		t.Fatalf("SummariseMQStore = %+v", sum)
	}

	txt, err := FormatMQStatus(loaded, false)
	if err != nil || !strings.Contains(txt, "PR #10 [EJECTED]") {
		t.Fatalf("FormatMQStatus text = %q (err=%v)", txt, err)
	}
	js, err := FormatMQStatus(loaded, true)
	if err != nil || !strings.Contains(js, `"schema_version": "1.0"`) {
		t.Fatalf("FormatMQStatus json = %q (err=%v)", js, err)
	}

	// Concurrent Flock writes must not corrupt queue.json.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				_, _ = PauseMQ(dir)
			} else {
				_, _ = ResumeMQ(dir)
			}
		}(i)
	}
	wg.Wait()
	if _, err := LoadMQStore(dir); err != nil {
		t.Fatalf("LoadMQStore after concurrent Flock: %v", err)
	}
}

func TestMQParseMergeTreeOutputAndRealGit(t *testing.T) {
	// Pure parser: clean exit 0.
	res, err := ParseMergeTreeOutput([]byte("deadbeef1234\x00"), 0)
	if err != nil || !res.Clean || res.TreeOID != "deadbeef1234" || len(res.ConflictFiles) != 0 {
		t.Fatalf("ParseMergeTreeOutput clean = (%+v, %v)", res, err)
	}

	// Pure parser: exit 1 with spaces, quotes, UTF-8, and duplicates.
	raw := []byte("cafebabe5678\x00dir/file with spaces.go\x00dir/\"quoted\" file.txt\x00café résumé.md\x00dir/file with spaces.go\x00")
	res, err = ParseMergeTreeOutput(raw, 1)
	if err != nil || res.Clean || res.TreeOID != "cafebabe5678" {
		t.Fatalf("ParseMergeTreeOutput conflict = (%+v, %v)", res, err)
	}
	wantFiles := []string{`dir/file with spaces.go`, `dir/"quoted" file.txt`, `café résumé.md`}
	if !slices.Equal(res.ConflictFiles, wantFiles) {
		t.Fatalf("ConflictFiles = %#v, want %#v", res.ConflictFiles, wantFiles)
	}

	// Pure parser: exit > 1 returns error.
	if _, err := ParseMergeTreeOutput([]byte("err\x00"), 2); err == nil {
		t.Fatal("expected error for exit code 2")
	}

	// Real git merge-tree test with spaces, quotes, and UTF-8 filenames.
	dir := initTempGitRepo(t)
	specialPath := `dir/café "quoted" file.txt`
	if err := os.MkdirAll(filepath.Join(dir, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, specialPath), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", specialPath)
	runGitTestCmd(t, dir, "commit", "-m", "add special path")
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// Branch A modifies specialPath.
	runGitTestCmd(t, dir, "checkout", "-b", "feat/a", baseOID)
	if err := os.WriteFile(filepath.Join(dir, specialPath), []byte("branch A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "commit", "-am", "modify A")
	aOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// Branch B modifies a disjoint file (clean against A and base).
	runGitTestCmd(t, dir, "checkout", "-b", "feat/b", baseOID)
	if err := os.WriteFile(filepath.Join(dir, "other.txt"), []byte("branch B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "other.txt")
	runGitTestCmd(t, dir, "commit", "-m", "add other")
	bOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// Branch C modifies specialPath differently (conflicts with A).
	runGitTestCmd(t, dir, "checkout", "-b", "feat/c", baseOID)
	if err := os.WriteFile(filepath.Join(dir, specialPath), []byte("branch C\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "commit", "-am", "modify C")
	cOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "main")

	cleanRes, err := MergeTreeCheck(context.Background(), dir, aOID, bOID)
	if err != nil || !cleanRes.Clean || cleanRes.TreeOID == "" {
		t.Fatalf("expected clean merge-tree, got (%+v, %v)", cleanRes, err)
	}

	conflictRes, err := MergeTreeCheck(context.Background(), dir, aOID, cOID)
	if err != nil || conflictRes.Clean {
		t.Fatalf("expected conflict merge-tree, got (%+v, %v)", conflictRes, err)
	}
	if !slices.Equal(conflictRes.ConflictFiles, []string{specialPath}) {
		t.Fatalf("real git ConflictFiles = %#v, want [%q] (no quotePath escaping)", conflictRes.ConflictFiles, specialPath)
	}
}

func TestMQHumanApprovalPartitioning(t *testing.T) {
	t.Setenv("BSQ_YOLO", "")
	t.Setenv("BSQ_YOLO", "")
	t.Setenv("BSQ_MERGE_POLICY", "")
	t.Setenv("BSQ_MERGE_POLICY", "")
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// Create 3 branches:
	// PR 1 (gated human-approval, owns pkg/auth/**)
	// PR 2 (overlaps pkg/auth/login.go -> must be parked, NOT ejected)
	// PR 3 (disjoint docs/readme.md -> must bypass and land)
	runGitTestCmd(t, dir, "checkout", "-b", "feat/pr1", baseOID)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "auth"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "auth", "token.go"), []byte("package auth\n"), 0o644)
	runGitTestCmd(t, dir, "add", ".")
	runGitTestCmd(t, dir, "commit", "-m", "pr1")
	pr1SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "-b", "feat/pr2", baseOID)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "auth"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "auth", "login.go"), []byte("package auth\n"), 0o644)
	runGitTestCmd(t, dir, "add", ".")
	runGitTestCmd(t, dir, "commit", "-m", "pr2")
	pr2SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "-b", "feat/pr3", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "docs.md"), []byte("docs\n"), 0o644)
	runGitTestCmd(t, dir, "add", ".")
	runGitTestCmd(t, dir, "commit", "-m", "pr3")
	pr3SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "main")

	now := time.Now().UTC()
	err := SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 1, TaskID: "t1", Branch: "feat/pr1", HeadSHA: pr1SHA, OwnedPaths: []string{"pkg/auth/**"}, NeedsHumanAppr: true, Priority: 0, State: MQStateQueued, EnqueuedAt: now},
			{PRNumber: 2, TaskID: "t2", Branch: "feat/pr2", HeadSHA: pr2SHA, ChangedFiles: []string{"pkg/auth/login.go"}, Priority: 1, State: MQStateQueued, EnqueuedAt: now.Add(time.Second)},
			{PRNumber: 3, TaskID: "t3", Branch: "feat/pr3", HeadSHA: pr3SHA, ChangedFiles: []string{"docs.md"}, Priority: 2, State: MQStateQueued, EnqueuedAt: now.Add(2 * time.Second)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Under MergePolicyHumanApproval: zero merges, all items stay QUEUED.
	gh := &fakeGHRunner{}
	resHuman, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{MergePolicy: bsq.MergePolicyHumanApproval},
		Once:            true,
		SkipCriticCheck: true,
		GH:              gh,
		CheckRunner:     func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err != nil {
		t.Fatalf("RunMQ human-approval: %v", err)
	}
	if len(resHuman.Merged) != 0 || len(gh.calls) != 0 || len(resHuman.Gated) != 3 {
		t.Fatalf("expected zero merges and 3 gated items, got res=%+v calls=%v", resHuman, gh.calls)
	}

	// Under MergePolicyAuto: PR 1 stays QUEUED (gated), PR 2 is parked (escalation logged), PR 3 bypasses & lands.
	var notices []string
	resAuto, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{MergePolicy: bsq.MergePolicyAuto},
		Once:            true,
		SkipCriticCheck: true,
		Session:         "FD-Test",
		GH:              gh,
		Notify:          func(msg string) { notices = append(notices, msg) },
		CheckRunner:     func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err != nil {
		t.Fatalf("RunMQ auto: %v", err)
	}
	if len(resAuto.Merged) != 1 || resAuto.Merged[0].PRNumber != 3 {
		t.Fatalf("expected PR #3 to bypass and merge, got %+v", resAuto.Merged)
	}
	if len(resAuto.Parked) != 1 || resAuto.Parked[0].Item.PRNumber != 2 {
		t.Fatalf("expected PR #2 parked, got %+v", resAuto.Parked)
	}
	if len(notices) == 0 || !strings.Contains(notices[0], "mq_conflict_gated_pr") {
		t.Fatalf("expected mq_conflict_gated_pr notification, got %v", notices)
	}

	// Verify ESCALATION_OPENED and PR_MERGED in ledger.
	lStore, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(dir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = lStore.Close() }()
	snap, _, _, err := lStore.Replay()
	if err != nil {
		t.Fatalf("ledger.Replay: %v", err)
	}
	if _, ok := snap.OpenEscalations["mq-gated-2"]; !ok {
		t.Fatalf("expected mq-gated-2 escalation in ledger, got %+v", snap.OpenEscalations)
	}
	if _, ok := snap.MergedPRs[3]; !ok {
		t.Fatalf("expected PR #3 in ledger MergedPRs, got %+v", snap.MergedPRs)
	}

	// Simulate gated PR #1 landing (mark it MERGED in store) -> PR #2 resumes automatically and lands!
	store, _ := LoadMQStore(dir)
	for i := range store.Items {
		if store.Items[i].PRNumber == 1 {
			store.Items[i].State = MQStateMerged
		}
	}
	_ = SaveMQStore(dir, store)

	resResume, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{MergePolicy: bsq.MergePolicyAuto},
		Once:            true,
		SkipCriticCheck: true,
		GH:              gh,
		CheckRunner:     func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err != nil {
		t.Fatalf("RunMQ resume: %v", err)
	}
	if len(resResume.Merged) != 1 || resResume.Merged[0].PRNumber != 2 {
		t.Fatalf("expected parked PR #2 to resume and merge, got %+v", resResume.Merged)
	}
}

func TestMQRealGitSpeculativeBatchAndCleanup(t *testing.T) {
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// PR 1: adds a.txt
	runGitTestCmd(t, dir, "checkout", "-b", "feat/1", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	runGitTestCmd(t, dir, "add", "a.txt")
	runGitTestCmd(t, dir, "commit", "-m", "add a")
	pr1SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// PR 2: adds b.txt (disjoint)
	runGitTestCmd(t, dir, "checkout", "-b", "feat/2", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	runGitTestCmd(t, dir, "add", "b.txt")
	runGitTestCmd(t, dir, "commit", "-m", "add b")
	pr2SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// PR 3: also adds a.txt with different content -> clean against baseOID, conflicts with PR 1 in batch!
	runGitTestCmd(t, dir, "checkout", "-b", "feat/3", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("conflict with pr1\n"), 0o644)
	runGitTestCmd(t, dir, "add", "a.txt")
	runGitTestCmd(t, dir, "commit", "-m", "add conflicting a")
	pr3SHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "main")

	now := time.Now().UTC()
	_ = SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 1, TaskID: "t1", Branch: "feat/1", HeadSHA: pr1SHA, Priority: 0, State: MQStateQueued, EnqueuedAt: now},
			{PRNumber: 2, TaskID: "t2", Branch: "feat/2", HeadSHA: pr2SHA, Priority: 1, State: MQStateQueued, EnqueuedAt: now.Add(time.Second)},
			{PRNumber: 3, TaskID: "t3", Branch: "feat/3", HeadSHA: pr3SHA, Priority: 2, State: MQStateQueued, EnqueuedAt: now.Add(2 * time.Second)},
		},
	})

	var checkedWorkdir string
	var sawA, sawB bool
	gh := &fakeGHRunner{}
	res, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{BatchSize: 4, MergePolicy: bsq.MergePolicyAuto},
		Once:            true,
		SkipCriticCheck: true,
		GH:              gh,
		CheckRunner: func(_ context.Context, _ []string, opts CheckRunOptions) ([]CheckRunResult, bool) {
			checkedWorkdir = opts.Workdir
			_, errA := os.Stat(filepath.Join(opts.Workdir, "a.txt"))
			_, errB := os.Stat(filepath.Join(opts.Workdir, "b.txt"))
			sawA = errA == nil
			sawB = errB == nil
			return []CheckRunResult{{Command: "test", Passed: true}}, true
		},
	})
	if err != nil {
		t.Fatalf("RunMQ: %v", err)
	}
	if !sawA || !sawB {
		t.Fatalf("expected detached worktree %s to contain both a.txt and b.txt (sawA=%t sawB=%t)", checkedWorkdir, sawA, sawB)
	}
	if _, err := os.Stat(checkedWorkdir); !os.IsNotExist(err) {
		t.Fatalf("expected detached worktree %s to be cleaned up", checkedWorkdir)
	}
	refs := runGitTestCmd(t, dir, "for-each-ref", "refs/flightdeck/mq/")
	if refs != "" {
		t.Fatalf("expected refs/flightdeck/mq/* to be cleaned up, got %q", refs)
	}
	if len(res.Merged) != 2 {
		t.Fatalf("expected PR 1 and PR 2 merged, got %+v", res.Merged)
	}

	// PR 3 must still be QUEUED (held for next batch, NOT ejected).
	store, _ := LoadMQStore(dir)
	for _, it := range store.Items {
		if it.PRNumber == 3 && it.State != MQStateQueued {
			t.Fatalf("expected PR #3 to remain QUEUED, got %s", it.State)
		}
	}
}

func TestMQBisectBatch(t *testing.T) {
	t.Parallel()
	mkItems := func(nums ...int) []MQItem {
		out := make([]MQItem, len(nums))
		for i, n := range nums {
			out[i] = MQItem{PRNumber: n, Branch: "b"}
		}
		return out
	}
	hasPR := func(items []MQItem, pr int) bool {
		for _, it := range items {
			if it.PRNumber == pr {
				return true
			}
		}
		return false
	}

	t.Run("flaky_retry_passes", func(t *testing.T) {
		calls := 0
		res, err := BisectBatch(context.Background(), "base-0", mkItems(1, 2), BisectOptions{
			FlakyRetries: 1,
			Verify: func(context.Context, string, []MQItem) (bool, string, error) {
				calls++
				if calls == 1 {
					return false, "FAIL flaky", nil
				}
				return true, "", nil
			},
			Land:    func(_ context.Context, base string, _ []MQItem) (string, error) { return base + "+land", nil },
			Eject:   func(context.Context, MQItem, string) error { return nil },
			Requeue: func(context.Context, []MQItem) error { return nil },
		})
		if err != nil || res.FlakyPasses != 1 || len(res.Merged) != 2 {
			t.Fatalf("unexpected flaky result: %+v (err=%v)", res, err)
		}
	})

	t.Run("single_bad_pr", func(t *testing.T) {
		res, err := BisectBatch(context.Background(), "base-0", mkItems(7), BisectOptions{
			FlakyRetries: 0,
			Verify:       func(context.Context, string, []MQItem) (bool, string, error) { return false, "--- FAIL: TestBad", nil },
			Land:         func(_ context.Context, base string, _ []MQItem) (string, error) { return base, nil },
			Eject:        func(context.Context, MQItem, string) error { return nil },
			Requeue:      func(context.Context, []MQItem) error { return nil },
		})
		if err != nil || len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 7 {
			t.Fatalf("unexpected single bad PR result: %+v (err=%v)", res, err)
		}
	})

	t.Run("left_pass_right_fail", func(t *testing.T) {
		res, err := BisectBatch(context.Background(), "base-0", mkItems(1, 2, 3, 4), BisectOptions{
			Verify: func(_ context.Context, _ string, b []MQItem) (bool, string, error) {
				return !hasPR(b, 3), "FAIL PR3", nil
			},
			Land:    func(_ context.Context, base string, _ []MQItem) (string, error) { return base + "+L", nil },
			Eject:   func(context.Context, MQItem, string) error { return nil },
			Requeue: func(context.Context, []MQItem) error { return nil },
		})
		if err != nil || len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 3 || len(res.Merged) != 2 || len(res.Requeued) != 1 {
			t.Fatalf("unexpected left-pass/right-fail result: %+v (err=%v)", res, err)
		}
	})

	t.Run("left_fail_right_pass", func(t *testing.T) {
		res, err := BisectBatch(context.Background(), "base-0", mkItems(1, 2, 3, 4), BisectOptions{
			Verify: func(_ context.Context, _ string, b []MQItem) (bool, string, error) {
				return !hasPR(b, 2), "FAIL PR2", nil
			},
			Land:    func(_ context.Context, base string, _ []MQItem) (string, error) { return base + "+L", nil },
			Eject:   func(context.Context, MQItem, string) error { return nil },
			Requeue: func(context.Context, []MQItem) error { return nil },
		})
		if err != nil || len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 2 || len(res.Requeued) != 2 || len(res.Merged) != 1 {
			t.Fatalf("unexpected left-fail/right-pass result: %+v (err=%v)", res, err)
		}
	})

	t.Run("both_fail", func(t *testing.T) {
		res, err := BisectBatch(context.Background(), "base-0", mkItems(1, 2, 3, 4), BisectOptions{
			Verify: func(_ context.Context, _ string, b []MQItem) (bool, string, error) {
				return !hasPR(b, 1) && !hasPR(b, 4), "FAIL", nil
			},
			Land:    func(_ context.Context, base string, _ []MQItem) (string, error) { return base + "+L", nil },
			Eject:   func(context.Context, MQItem, string) error { return nil },
			Requeue: func(context.Context, []MQItem) error { return nil },
		})
		if err != nil || len(res.Ejected) != 2 || len(res.Merged) != 1 || len(res.Requeued) != 1 {
			t.Fatalf("unexpected both-fail result: %+v (err=%v)", res, err)
		}
	})

	t.Run("pairwise_semantic_conflict", func(t *testing.T) {
		// PR 1 and PR 3 pass independently against base-0, but fail when combined (or when PR 3 runs on base-0+1).
		res, err := BisectBatch(context.Background(), "base-0", mkItems(1, 2, 3, 4), BisectOptions{
			Verify: func(_ context.Context, base string, b []MQItem) (bool, string, error) {
				if base == "base-0" && hasPR(b, 1) && hasPR(b, 3) {
					return false, "FAIL semantic conflict 1+3", nil
				}
				if base == "base-0+1" && hasPR(b, 3) {
					return false, "FAIL semantic conflict 3 on 1", nil
				}
				return true, "", nil
			},
			Land:    func(_ context.Context, base string, _ []MQItem) (string, error) { return base + "+1", nil },
			Eject:   func(context.Context, MQItem, string) error { return nil },
			Requeue: func(context.Context, []MQItem) error { return nil },
		})
		if err != nil {
			t.Fatalf("pairwise bisect err: %v", err)
		}
		if len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 3 {
			t.Fatalf("expected PR #3 ejected on pairwise conflict, got %+v", res.Ejected)
		}
		if len(res.Merged) != 2 || len(res.Requeued) != 1 || res.Requeued[0].PRNumber != 4 {
			t.Fatalf("expected [1,2] merged and [4] requeued, got merged=%+v requeued=%+v", res.Merged, res.Requeued)
		}
	})
}

func TestMQLandingTrailersCIGreenAndStaleVerdict(t *testing.T) {
	t.Setenv("BSQ_YOLO", "")
	t.Setenv("BSQ_YOLO", "")
	t.Setenv("BSQ_MERGE_POLICY", "")
	t.Setenv("BSQ_MERGE_POLICY", "")
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	// Create PR branch with FlightDeck trailers in commit message.
	runGitTestCmd(t, dir, "checkout", "-b", "feat/trailers", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("hello\n"), 0o644)
	runGitTestCmd(t, dir, "add", "feature.txt")
	commitMsg := "implement feature\n\nFlightDeck-Run: run-42\nFlightDeck-Role: builder\nFlightDeck-Task: task-42\nFlightDeck-Critic: critic-7\n"
	runGitTestCmd(t, dir, "commit", "-m", commitMsg)
	headSHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")
	runGitTestCmd(t, dir, "checkout", "main")

	diffSHA, err := ComputeDiffSHA(context.Background(), dir, baseOID, headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteCriticVerdict(dir, CriticVerdict{
		SchemaVersion: VerdictSchemaVersion,
		TaskID:        "task-42",
		Attempt:       1,
		HeadSHA:       headSHA,
		DiffSHA:       diffSHA,
		Verdict:       VerdictPass,
		CriticModel:   "test-critic",
		CreatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Enqueue with Critic PASS verified.
	item, err := EnqueueMQ(context.Background(), MQEnqueueOptions{
		Workdir:     dir,
		PRNumber:    42,
		TaskID:      "task-42",
		Branch:      "feat/trailers",
		BuilderName: "builder-42",
		HeadSHA:     headSHA,
		BaseRef:     baseOID,
		Session:     "FD-Test",
	})
	if err != nil {
		t.Fatalf("EnqueueMQ: %v", err)
	}
	if item.DiffSHA != diffSHA {
		t.Fatalf("item.DiffSHA = %s, want %s", item.DiffSHA, diffSHA)
	}

	// Verify STALE_VERDICT rejection if diff changes.
	if err := WriteCriticVerdict(dir, CriticVerdict{
		SchemaVersion: VerdictSchemaVersion,
		TaskID:        "task-42",
		Attempt:       2,
		HeadSHA:       headSHA,
		DiffSHA:       "0000000000000000000000000000000000000000000000000000000000000000",
		Verdict:       VerdictPass,
		CriticModel:   "test-critic",
		CreatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnqueueMQ(context.Background(), MQEnqueueOptions{
		Workdir:  dir,
		PRNumber: 99,
		TaskID:   "task-42",
		Branch:   "feat/trailers",
		HeadSHA:  headSHA,
		BaseRef:  baseOID,
	}); err == nil || !strings.Contains(err.Error(), FindingStaleVerdict) {
		t.Fatalf("expected STALE_VERDICT error, got %v", err)
	}

	// Restore matching verdict for landing.
	_ = WriteCriticVerdict(dir, CriticVerdict{
		SchemaVersion: VerdictSchemaVersion,
		TaskID:        "task-42",
		Attempt:       3,
		HeadSHA:       headSHA,
		DiffSHA:       diffSHA,
		Verdict:       VerdictPass,
		CriticModel:   "test-critic",
		CreatedAt:     time.Now().UTC(),
	})

	gh := &fakeGHRunner{
		checkSeq: map[int][]MQGHChecksStatus{
			42: {MQGHChecksPending, MQGHChecksPending, MQGHChecksPassed},
		},
		checkIdx: make(map[int]int),
	}
	res, err := RunMQ(context.Background(), MQRunOptions{
		Workdir: dir,
		Config: MQConfig{
			MergePolicy:   bsq.MergePolicyCIGreen,
			CheckInterval: time.Millisecond,
			MergeMethod:   "squash",
		},
		Once:        true,
		Session:     "FD-Test",
		GH:          gh,
		CheckRunner: func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err != nil || len(res.Merged) != 1 {
		t.Fatalf("RunMQ ci-green: res=%+v err=%v", res, err)
	}

	// Assert call sequence: checks (x3) -> comment ("Approved by CTO") -> merge.
	var mergeCall *fakeGHCall
	var commentIdx, mergeIdx int
	for i := range gh.calls {
		if gh.calls[i].Kind == "comment" && gh.calls[i].Body == "Approved by CTO" {
			commentIdx = i
		}
		if gh.calls[i].Kind == "merge" {
			c := gh.calls[i]
			mergeCall = &c
			mergeIdx = i
		}
	}
	if mergeCall == nil || commentIdx == 0 || commentIdx > mergeIdx {
		t.Fatalf("expected Approved by CTO comment before merge, calls=%+v", gh.calls)
	}
	if !slices.Contains(mergeCall.Args, "--match-head-commit") || !slices.Contains(mergeCall.Args, headSHA) {
		t.Fatalf("expected --match-head-commit %s in %v", headSHA, mergeCall.Args)
	}
	if !slices.Contains(mergeCall.Args, "--squash") {
		t.Fatalf("expected --squash in %v", mergeCall.Args)
	}
	if slices.Contains(mergeCall.Args, "--delete-branch") {
		t.Fatalf("MUST NOT contain --delete-branch in %v", mergeCall.Args)
	}
	for _, tr := range []string{"BSQ-Run: run-42", "BSQ-Role: builder", "BSQ-Task: task-42", "BSQ-Critic: critic-7"} {
		if !strings.Contains(mergeCall.Body, tr) {
			t.Fatalf("expected trailer %q in merge body %q", tr, mergeCall.Body)
		}
	}

	// Verify MQ_ENQUEUED and PR_MERGED in ledger.
	lStore, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(dir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	snap, events, _, err := lStore.Replay()
	_ = lStore.Close()
	if err != nil {
		t.Fatalf("ledger.Replay: %v", err)
	}
	var sawEnqueued, sawMerged bool
	for _, ev := range events {
		if ev.Type == ledger.EventMQEnqueued {
			sawEnqueued = true
		}
		if ev.Type == ledger.EventPRMerged {
			sawMerged = true
		}
	}
	if !sawEnqueued || !sawMerged {
		t.Fatalf("expected MQ_ENQUEUED and PR_MERGED events, got enqueued=%t merged=%t", sawEnqueued, sawMerged)
	}
	if _, ok := snap.MergedPRs[42]; !ok {
		t.Fatalf("expected PR #42 in ledger MergedPRs, got %+v", snap.MergedPRs)
	}

	// Verify ci-green failure ejects PR.
	_ = SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 43, TaskID: "t43", Branch: "feat/trailers", HeadSHA: headSHA, State: MQStateQueued, EnqueuedAt: time.Now().UTC()},
		},
	})
	ghFail := &fakeGHRunner{
		checkSeq: map[int][]MQGHChecksStatus{43: {MQGHChecksFailed}},
		checkIdx: make(map[int]int),
	}
	_, err = RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{MergePolicy: bsq.MergePolicyCIGreen, CheckInterval: time.Millisecond},
		Once:            true,
		SkipCriticCheck: true,
		GH:              ghFail,
		CheckRunner:     func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err == nil {
		t.Fatal("expected error when ci-green fails")
	}
	stAfter, _ := LoadMQStore(dir)
	if stAfter.Items[0].State != MQStateEjected {
		t.Fatalf("expected PR #43 EJECTED on ci-green failure, got %s", stAfter.Items[0].State)
	}
}

func TestMQFormatEjectionMessage(t *testing.T) {
	t.Parallel()
	item := MQItem{
		PRNumber:      55,
		TaskID:        "task-55",
		Branch:        "feat/55",
		BuilderName:   "wave4-builder",
		EjectReason:   "test failure",
		ConflictFiles: []string{"a.go", "b.go"},
	}

	aliveMsg := FormatMQEjectionMessage(item, true, "ok\n--- FAIL: TestBroken (0.01s)\n")
	if !strings.HasPrefix(aliveMsg, "@wave4-builder [mq:ejected]") ||
		!strings.Contains(aliveMsg, "a.go, b.go") ||
		!strings.Contains(aliveMsg, "--- FAIL: TestBroken") {
		t.Fatalf("unexpected alive ejection message:\n%s", aliveMsg)
	}

	deadMsg := FormatMQEjectionMessage(item, false, "FAIL pkg/foo")
	if !strings.HasPrefix(deadMsg, "@cto [escalate]") ||
		!strings.Contains(deadMsg, "1. ") ||
		!strings.Contains(deadMsg, "2. ") ||
		!strings.Contains(deadMsg, "3. ") ||
		!strings.Contains(deadMsg, "4. ") {
		t.Fatalf("unexpected dead-builder escalation card:\n%s", deadMsg)
	}
}

func TestMQJSONTagsMatchRFC001(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Paused:        true,
		ActiveBatchID: "b-1",
		Items: []MQItem{{
			PRNumber:       1,
			TaskID:         "t1",
			Branch:         "feat/1",
			BuilderName:    "b1",
			HeadSHA:        "abc",
			DiffSHA:        "def",
			OwnedPaths:     []string{"a.go"},
			ChangedFiles:   []string{"a.go"},
			NeedsHumanAppr: true,
			Priority:       0,
			State:          MQStateQueued,
			BatchID:        "b-1",
			EjectReason:    "none",
			ConflictFiles:  []string{"c.go"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	for _, key := range []string{
		`"schema_version"`, `"base_branch"`, `"paused"`, `"active_batch_id"`, `"items"`, `"updated_at"`,
		`"pr_number"`, `"task_id"`, `"branch"`, `"builder_name"`, `"head_sha"`, `"diff_sha"`,
		`"owned_paths"`, `"changed_files"`, `"needs_human_approval"`, `"priority"`, `"state"`,
		`"batch_id"`, `"eject_reason"`, `"conflict_files"`, `"enqueued_at"`,
	} {
		if !strings.Contains(raw, key) {
			t.Fatalf("missing JSON tag %s in %s", key, raw)
		}
	}
}

func TestMQCommitTreeWithoutGitAuthorIdentity(t *testing.T) {
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "-b", "feat/no-author", baseOID)
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "x.txt")
	runGitTestCmd(t, dir, "commit", "-m", "add x")
	branchOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")
	runGitTestCmd(t, dir, "checkout", "main")

	mt, err := MergeTreeCheck(context.Background(), dir, baseOID, branchOID)
	if err != nil || !mt.Clean {
		t.Fatalf("MergeTreeCheck = (%+v, %v)", mt, err)
	}

	commitOID, err := (DefaultMQGitRunner{}).CommitTree(context.Background(), dir, mt.TreeOID, []string{baseOID, branchOID}, "ephemeral mq fold")
	if err != nil || commitOID == "" {
		t.Fatalf("CommitTree without git user.name/email failed: (%q, %v)", commitOID, err)
	}
}

func TestMQLandBatchRaceLostEjectionAndClearsActiveBatchID(t *testing.T) {
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	runGitTestCmd(t, dir, "checkout", "-b", "feat/race", baseOID)
	_ = os.WriteFile(filepath.Join(dir, "race.txt"), []byte("race\n"), 0o644)
	runGitTestCmd(t, dir, "add", "race.txt")
	runGitTestCmd(t, dir, "commit", "-m", "race commit")
	headSHA := runGitTestCmd(t, dir, "rev-parse", "HEAD")
	runGitTestCmd(t, dir, "checkout", "main")

	_ = SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 88, TaskID: "t88", Branch: "feat/race", BuilderName: "b-88", HeadSHA: headSHA, Priority: 0, State: MQStateQueued, EnqueuedAt: time.Now().UTC()},
		},
	})

	gh := &fakeGHRunner{
		mergeErr: os.ErrPermission,
	}
	var notices []string
	res, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Once:            true,
		SkipCriticCheck: true,
		GH:              gh,
		IsBuilderAlive:  func(string) bool { return true },
		Notify:          func(msg string) { notices = append(notices, msg) },
		CheckRunner:     func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool) { return nil, true },
	})
	if err == nil {
		t.Fatal("expected error when MergePR fails")
	}
	if len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 88 {
		t.Fatalf("expected PR #88 in res.Ejected, got %+v", res.Ejected)
	}
	if len(notices) == 0 || !strings.Contains(notices[0], "@b-88 [mq:ejected]") {
		t.Fatalf("expected ejection notification, got %v", notices)
	}

	st, loadErr := LoadMQStore(dir)
	if loadErr != nil {
		t.Fatalf("LoadMQStore: %v", loadErr)
	}
	if st.ActiveBatchID != "" {
		t.Fatalf("expected ActiveBatchID cleared on error, got %q", st.ActiveBatchID)
	}
	if st.Items[0].State != MQStateEjected {
		t.Fatalf("expected PR #88 state EJECTED, got %s", st.Items[0].State)
	}
}

func TestMQBisectCountAndOnBisect(t *testing.T) {
	dir := initTempGitRepo(t)
	baseOID := runGitTestCmd(t, dir, "rev-parse", "HEAD")

	makeBranch := func(name, file string) string {
		runGitTestCmd(t, dir, "checkout", "-b", name, baseOID)
		_ = os.WriteFile(filepath.Join(dir, file), []byte(name+"\n"), 0o644)
		runGitTestCmd(t, dir, "add", file)
		runGitTestCmd(t, dir, "commit", "-m", name)
		sha := runGitTestCmd(t, dir, "rev-parse", "HEAD")
		runGitTestCmd(t, dir, "checkout", "main")
		return sha
	}

	sha1 := makeBranch("feat/ok", "ok.txt")
	sha2 := makeBranch("feat/bad", "bad.txt")

	_ = SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 1, TaskID: "t1", Branch: "feat/ok", HeadSHA: sha1, Priority: 0, State: MQStateQueued, EnqueuedAt: time.Now().UTC()},
			{PRNumber: 2, TaskID: "t2", Branch: "feat/bad", HeadSHA: sha2, Priority: 1, State: MQStateQueued, EnqueuedAt: time.Now().UTC().Add(time.Second)},
		},
	})

	gh := &fakeGHRunner{}
	res, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{FlakyRetries: 0},
		Once:            true,
		SkipCriticCheck: true,
		GH:              gh,
		CheckRunner: func(_ context.Context, _ []string, opts CheckRunOptions) ([]CheckRunResult, bool) {
			if _, statErr := os.Stat(filepath.Join(opts.Workdir, "bad.txt")); statErr == nil {
				return []CheckRunResult{{Command: "test", Passed: false, Output: "--- FAIL: TestBad"}}, false
			}
			return []CheckRunResult{{Command: "test", Passed: true}}, true
		},
	})
	if err != nil {
		t.Fatalf("RunMQ bisect: %v", err)
	}
	if res.BisectCount != 1 {
		t.Fatalf("expected BisectCount=1, got %d", res.BisectCount)
	}
	if len(res.Merged) != 1 || res.Merged[0].PRNumber != 1 {
		t.Fatalf("expected PR #1 merged, got %+v", res.Merged)
	}
	if len(res.Ejected) != 1 || res.Ejected[0].PRNumber != 2 {
		t.Fatalf("expected PR #2 ejected, got %+v", res.Ejected)
	}
}

func TestRunMQ_YOLOSuppressesHumanApprovalAndEscalation(t *testing.T) {
	dir := initTempGitRepo(t)
	runGitTestCmd(t, dir, "checkout", "-b", "feat/gated")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "a.go")
	runGitTestCmd(t, dir, "commit", "-m", "gated")
	sha1 := runGitTestCmd(t, dir, "rev-parse", "HEAD")
	runGitTestCmd(t, dir, "checkout", "main")

	runGitTestCmd(t, dir, "checkout", "-b", "feat/parked")
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "b.go")
	runGitTestCmd(t, dir, "commit", "-m", "parked")
	sha2 := runGitTestCmd(t, dir, "rev-parse", "HEAD")
	runGitTestCmd(t, dir, "checkout", "main")

	_ = SaveMQStore(dir, MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items: []MQItem{
			{PRNumber: 1, TaskID: "t1", Branch: "feat/gated", HeadSHA: sha1, State: MQStateQueued, NeedsHumanAppr: true, ConflictFiles: []string{"a.go"}, EnqueuedAt: time.Now().UTC()},
			{PRNumber: 2, TaskID: "t2", Branch: "feat/parked", HeadSHA: sha2, State: MQStateQueued, ConflictFiles: []string{"a.go"}, EnqueuedAt: time.Now().UTC().Add(time.Second)},
		},
	})

	var notes []string
	res, err := RunMQ(context.Background(), MQRunOptions{
		Workdir:         dir,
		Config:          MQConfig{MergePolicy: bsq.MergePolicyHumanApproval},
		Once:            true,
		SkipCriticCheck: true,
		YOLO:            true,
		GH:              &fakeGHRunner{},
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return []CheckRunResult{{Command: "test", Passed: true}}, true
		},
		Notify: func(msg string) {
			notes = append(notes, msg)
		},
	})
	if err != nil {
		t.Fatalf("RunMQ YOLO: %v", err)
	}
	if len(res.Gated) != 0 {
		t.Fatalf("expected YOLO to suppress human-approval gating, got %+v", res.Gated)
	}
	for _, n := range notes {
		if strings.Contains(n, "[escalate]") {
			t.Fatalf("expected no [escalate] notification in YOLO mode, got %q", n)
		}
	}
}

func TestBuildGHMergeArgs_ApprovedByTrailer(t *testing.T) {
	t.Parallel()
	// Empty ApprovedBy preserves exact existing behaviour.
	baseArgs := BuildGHMergeArgs(MQGHMergeOptions{
		PRNumber: 12,
		Method:   "squash",
		HeadSHA:  "abc123",
	})
	for _, a := range baseArgs {
		if a == "--body" {
			t.Fatalf("expected no --body when Body and ApprovedBy are empty, got %v", baseArgs)
		}
	}

	// Non-empty ApprovedBy sanitises CR/LF and appends BSQ-Approved-By trailer.
	withAppr := BuildGHMergeArgs(MQGHMergeOptions{
		PRNumber:   12,
		Method:     "squash",
		HeadSHA:    "abc123",
		Body:       "Merged PR #12 (feat/x)\n\nBSQ-Role: builder",
		ApprovedBy: "Alice <alice@acme.io>\r\nEvil: injected",
	})
	joined := strings.Join(withAppr, " ")
	if !strings.Contains(joined, "--body Merged PR #12 (feat/x)\n\nBSQ-Role: builder\nBSQ-Approved-By: Alice <alice@acme.io>Evil: injected") {
		t.Fatalf("unexpected args with ApprovedBy: %v", withAppr)
	}
}

func TestResolveMQGHRunner_AndGHAppMQRunner(t *testing.T) {
	home := t.TempDir()
	runner, err := ResolveMQGHRunner("", func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	})
	if err != nil {
		t.Fatalf("ResolveMQGHRunner unconfigured error: %v", err)
	}
	if _, ok := runner.(DefaultMQGHRunner); !ok {
		t.Fatalf("expected DefaultMQGHRunner fallback, got %T", runner)
	}

	// Set up a git repo with an origin remote and a mock GitHub REST server.
	repoDir := t.TempDir()
	runGitTestCmd(t, repoDir, "init")
	runGitTestCmd(t, repoDir, "remote", "add", "origin", "git@github.com:org/repo.git")

	var gotComment string
	var gotMerge gh.GHMergeRequest
	checkConclusion := "success"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/15/comments":
			b, _ := io.ReadAll(r.Body)
			var payload map[string]string
			_ = json.Unmarshal(b, &payload)
			gotComment = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/15":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 15,
				"head":   map[string]string{"ref": "feat/15", "sha": "head15"},
				"base":   map[string]string{"ref": "main"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/commits/head15/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"check_runs": []map[string]any{
					{"id": 1, "name": "ci", "status": "completed", "conclusion": checkConclusion},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/org/repo/pulls/15/merge":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &gotMerge)
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": true})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	mqRunner := &GHAppMQRunner{
		Client: gh.NewGHClient(srv.URL, gh.StaticTokenProvider{Bearer: "tok"}, srv.Client()),
	}
	ctx := context.Background()
	if err := mqRunner.CommentPR(ctx, repoDir, 15, "Approved by CTO"); err != nil {
		t.Fatalf("CommentPR failed: %v", err)
	}
	if gotComment != "Approved by CTO" {
		t.Fatalf("gotComment = %q", gotComment)
	}

	status, _, err := mqRunner.CheckPR(ctx, repoDir, 15)
	if err != nil || status != MQGHChecksPassed {
		t.Fatalf("CheckPR = (%s, %v), want PASSED", status, err)
	}

	checkConclusion = "failure"
	status, _, err = mqRunner.CheckPR(ctx, repoDir, 15)
	if err != nil || status != MQGHChecksFailed {
		t.Fatalf("CheckPR = (%s, %v), want FAILED", status, err)
	}

	if err := mqRunner.MergePR(ctx, repoDir, MQGHMergeOptions{
		PRNumber:   15,
		Method:     "squash",
		HeadSHA:    "head15",
		Body:       "Merged PR #15\n\nBSQ-Task: t15",
		ApprovedBy: "dave",
	}); err != nil {
		t.Fatalf("MergePR failed: %v", err)
	}
	if gotMerge.SHA != "head15" || gotMerge.MergeMethod != "squash" || !strings.Contains(gotMerge.CommitMessage, "BSQ-Approved-By: dave") {
		t.Fatalf("unexpected merge payload: %+v", gotMerge)
	}
}
