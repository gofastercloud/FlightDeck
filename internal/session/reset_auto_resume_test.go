package session

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestRunReset_AutoResumeAndPMNotifyWhenInFlightWorkExists(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	portStateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	// Record in-flight wave in .bsq/ledger.jsonl.
	st, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if _, err := st.Append(ledger.Envelope{
		Type:    ledger.EventWaveDispatched,
		Session: "BS-demo",
		Pane:    "cto",
		TaskID:  "wave-222",
		Payload: json.RawMessage(`{"wave_id":"wave-222","panes":["orchestrator","cto"]}`),
	}); err != nil {
		_ = st.Close()
		t.Fatalf("ledger.Append(WAVE_DISPATCHED): %v", err)
	}
	_ = st.Close()

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:     "BS-demo",
		Project:     "bordersquirrel",
		Role:        "orchestrator",
		Workspace:   workdir,
		Backend:     "agy",
		MergePolicy: "auto",
		Yolo:        true,
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{{BlockID: "block:orch-1", Label: "orchestrator"}},
	}

	var mu sync.Mutex
	var resetEvents []OrchestratorResetEvent
	var pmNotices []string
	var woken []string
	var reaped bool

	opts := ResetOptions{
		Session:      "BS-demo",
		Block:        "orchestrator",
		StateDir:     stateDir,
		PortStateDir: portStateDir,
		HomeDir:      homeDir,
		SelfBin:      "bsq",
		Runner:       runner,
		Reason:       "stall_recovery",
		OnResetEvent: func(ev OrchestratorResetEvent) {
			mu.Lock()
			resetEvents = append(resetEvents, ev)
			mu.Unlock()
		},
		NotifyPMFn: func(project, from, to, text string) error {
			mu.Lock()
			pmNotices = append(pmNotices, project+"|"+from+"->"+to+"|"+text)
			mu.Unlock()
			return nil
		},
		WakePaneFn: func(rexSession, window, block, briefingPath string) error {
			mu.Lock()
			woken = append(woken, rexSession+"|"+window+"|"+block+"|"+briefingPath)
			mu.Unlock()
			return nil
		},
		ReapOrphansFn: func(_ context.Context, wd string, snap ledger.SnapshotState) error {
			mu.Lock()
			reaped = wd == workdir && snap.ActiveWave == "wave-222"
			mu.Unlock()
			return nil
		},
	}

	if err := RunReset(opts); err != nil {
		t.Fatalf("RunReset: %v", err)
	}

	if len(resetEvents) != 1 {
		t.Fatalf("expected 1 OnResetEvent, got %d", len(resetEvents))
	}
	if resetEvents[0].WaveID != "wave-222" || resetEvents[0].Project != "bordersquirrel" || resetEvents[0].Attempt != 1 {
		t.Fatalf("unexpected OnResetEvent payload: %+v", resetEvents[0])
	}
	if len(pmNotices) != 1 || !strings.Contains(pmNotices[0], "BS-PM-bordersquirrel|[status] orchestrator reset") {
		t.Fatalf("expected PM [status] notice, got %+v", pmNotices)
	}
	if len(woken) != 1 || !strings.HasPrefix(woken[0], "BS-demo||orchestrator|") {
		t.Fatalf("expected orchestrator pane auto-wake, got %+v", woken)
	}
	if !reaped {
		t.Fatalf("expected ReapOrphansFn to run with ActiveWave=wave-222")
	}

	// Verify ORCHESTRATOR_RESET was persisted in .bsq/ledger.jsonl.
	st2, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open(2): %v", err)
	}
	defer func() { _ = st2.Close() }()
	evs, _, err := st2.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var orchResetCount int
	for _, ev := range evs {
		if ev.Type == ledger.EventOrchestratorReset {
			orchResetCount++
		}
	}
	if orchResetCount != 1 {
		t.Fatalf("expected 1 ORCHESTRATOR_RESET event in ledger, got %d", orchResetCount)
	}
}

func TestRunReset_SkipsAutoResumeForNonOrchestratorOrIdle(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	portStateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	// Record in-flight wave in .bsq/ledger.jsonl.
	st, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if _, err := st.Append(ledger.Envelope{
		Type:    ledger.EventWaveDispatched,
		Session: "BS-util",
		Pane:    "cto",
		TaskID:  "wave-99",
		Payload: json.RawMessage(`{"wave_id":"wave-99"}`),
	}); err != nil {
		_ = st.Close()
		t.Fatalf("Append: %v", err)
	}
	_ = st.Close()

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-util",
		Project:   "bordersquirrel",
		Workspace: workdir,
		Backend:   "agy",
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{{BlockID: "block:tests-1", Label: "tests"}},
	}

	called := false
	if err := RunReset(ResetOptions{
		Session:      "BS-util",
		Block:        "tests",
		StateDir:     stateDir,
		PortStateDir: portStateDir,
		HomeDir:      homeDir,
		SelfBin:      "bsq",
		Runner:       runner,
		OnResetEvent: func(_ OrchestratorResetEvent) { called = true },
		NotifyPMFn:   func(_, _, _, _ string) error { called = true; return nil },
		WakePaneFn:   func(_, _, _, _ string) error { called = true; return nil },
		ReapOrphansFn: func(_ context.Context, _ string, _ ledger.SnapshotState) error {
			called = true
			return nil
		},
	}); err != nil {
		t.Fatalf("RunReset(tests): %v", err)
	}
	if called {
		t.Fatalf("expected non-orchestrator reset not to trigger auto-resume hooks")
	}
}

func TestDefaultResetReapOrphans_PreservesDirtyWorktree(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, string(out))
		}
	}

	runGit(repoDir, "init")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "--no-gpg-sign", "-m", "init")

	cleanWT := filepath.Join(t.TempDir(), "wt-clean")
	dirtyWT := filepath.Join(t.TempDir(), "wt-dirty")
	runGit(repoDir, "worktree", "add", "-b", "feat/clean-orphan", cleanWT)
	runGit(repoDir, "worktree", "add", "-b", "feat/dirty-orphan", dirtyWT)

	// Make dirtyWT have uncommitted changes.
	dirtyFile := filepath.Join(dirtyWT, "uncommitted.txt")
	if err := os.WriteFile(dirtyFile, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	grantKey := filepath.Join(t.TempDir(), "grant.key")
	leaseOpts := WorktreeLeaseOptions{
		Workdir:      repoDir,
		GrantKeyPath: grantKey,
	}
	if _, err := IssueWorktreeLease(leaseOpts, WorktreeLeaseRequest{
		WorktreePath: cleanWT,
		Branch:       "feat/clean-orphan",
		Holder:       "builder-1",
		Session:      "BS-test",
		TTL:          time.Hour,
	}); err != nil {
		t.Fatalf("IssueWorktreeLease(clean): %v", err)
	}
	if _, err := IssueWorktreeLease(leaseOpts, WorktreeLeaseRequest{
		WorktreePath: dirtyWT,
		Branch:       "feat/dirty-orphan",
		Holder:       "builder-2",
		Session:      "BS-test",
		TTL:          time.Hour,
	}); err != nil {
		t.Fatalf("IssueWorktreeLease(dirty): %v", err)
	}

	getenv := func(k string) string {
		if k == bsq.EnvGrantKeyPath {
			return grantKey
		}
		return ""
	}

	if err := defaultResetReapOrphans(context.Background(), repoDir, ledger.SnapshotState{}, getenv); err != nil {
		t.Fatalf("defaultResetReapOrphans: %v", err)
	}

	// Clean worktree lease should be released.
	if _, ok, err := readSignedWorktreeLease(cleanWT); err != nil {
		t.Fatalf("readSignedWorktreeLease(clean): %v", err)
	} else if ok {
		t.Fatalf("expected clean orphaned worktree lease to be released")
	}

	// Dirty worktree and its lease & uncommitted file must be preserved.
	if _, ok, err := readSignedWorktreeLease(dirtyWT); err != nil {
		t.Fatalf("readSignedWorktreeLease(dirty): %v", err)
	} else if !ok {
		t.Fatalf("expected dirty worktree lease to be preserved")
	}
	if data, err := os.ReadFile(dirtyFile); err != nil || string(data) != "keep me\n" {
		t.Fatalf("expected dirty worktree uncommitted file to be preserved, err=%v data=%q", err, string(data))
	}
}

func TestRunReset_PostSwapHooksNonFatalAndIndependent(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	portStateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	st, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if _, err := st.Append(ledger.Envelope{
		Type:    ledger.EventWaveDispatched,
		Session: "BS-nonfatal",
		Pane:    "cto",
		TaskID:  "wave-222",
		Payload: json.RawMessage(`{"wave_id":"wave-222"}`),
	}); err != nil {
		_ = st.Close()
		t.Fatalf("ledger.Append: %v", err)
	}
	_ = st.Close()

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-nonfatal",
		Project:   "bordersquirrel",
		Role:      "orchestrator",
		Workspace: workdir,
		Backend:   "agy",
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{{BlockID: "block:orch-1", Label: "orchestrator"}},
	}

	var wakeCalled bool
	err = RunReset(ResetOptions{
		Session:      "BS-nonfatal",
		Block:        "orchestrator",
		StateDir:     stateDir,
		PortStateDir: portStateDir,
		HomeDir:      homeDir,
		SelfBin:      "bsq",
		Runner:       runner,
		ReapOrphansFn: func(_ context.Context, _ string, _ ledger.SnapshotState) error {
			return errors.New("reap failed")
		},
		NotifyPMFn: func(_, _, _, _ string) error {
			return errors.New("pm notify failed")
		},
		WakePaneFn: func(_, _, _, _ string) error {
			wakeCalled = true
			return errors.New("wake failed")
		},
	})
	if err != nil {
		t.Fatalf("expected RunReset to succeed when post-swap hooks fail, got: %v", err)
	}
	if !wakeCalled {
		t.Fatalf("expected WakePaneFn to still execute when ReapOrphansFn and NotifyPMFn fail")
	}
}
