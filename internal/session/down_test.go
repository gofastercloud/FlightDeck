package session

import (
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func mustView(t *testing.T, raw string) bsq.RexViewResponse {
	t.Helper()
	var v bsq.RexViewResponse
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("unmarshal bsq.RexViewResponse: %v", err)
	}
	return v
}

func TestRunDown_MutuallyExclusiveProjectAndSession(t *testing.T) {
	t.Parallel()
	_, err := RunDown(DownOptions{
		Project: "alpha",
		Session: "BS-alpha",
	})
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutually exclusive error, got %v", err)
	}
}

func TestRunDown_ProjectTargetsPMAndStandaloneOnly(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")
	brainDir := filepath.Join(base, "brain")
	claudeDir := filepath.Join(base, "claude")

	for _, meta := range []bsq.SessionMeta{
		{Session: "BS-PM-alpha", Project: "alpha", Role: "pm"},
		{Session: "BS-api", ParentSession: "BS-PM-alpha", WindowID: "win-api", WindowName: "api", Project: "alpha", Role: "orchestrator"},
		{Session: "BS-standalone", Project: "alpha", Role: "orchestrator"},
		{Session: "BS-beta", Project: "beta", Role: "orchestrator"},
	} {
		if err := bsq.WriteSessionMetaToDir(stateDir, meta); err != nil {
			t.Fatalf("bsq.WriteSessionMetaToDir(%s): %v", meta.Session, err)
		}
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{Label: "BS-PM-alpha", SessionID: "s-pm"},
				{Label: "BS-standalone", SessionID: "s-st"},
				{Label: "BS-beta", SessionID: "s-beta"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": mustView(t, `{"windows":[
				{"window_id":"win-pm","label":"BS-PM-alpha","layers":[{"blocks":[{"block_id":"blk-fleet","label":"fleet"}]}]},
				{"window_id":"win-api","label":"api","layers":[{"blocks":[{"block_id":"blk-orch","label":"orchestrator"}]}]}
			]}`),
			"local/BS-standalone": mustView(t, `{"windows":[{"window_id":"win-1","label":"BS-standalone"}]}`),
			"local/BS-beta":       mustView(t, `{"windows":[{"window_id":"win-1","label":"BS-beta"}]}`),
		},
	}

	var killed []string
	var closed []string
	res, err := RunDown(DownOptions{
		Project:      "alpha",
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     brainDir,
		ClaudeDir:    claudeDir,
		Runner:       runner,
		RexKill: func(session string) error {
			killed = append(killed, session)
			return nil
		},
		RexCloseWindow: func(hostSession, windowID string) error {
			closed = append(closed, hostSession+"/"+windowID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunDown(project=alpha) error = %v", err)
	}

	if len(closed) != 0 {
		t.Fatalf("expected 0 window closes when killing whole PM session, got %v", closed)
	}
	if len(killed) != 2 || killed[0] != "BS-PM-alpha" || killed[1] != "BS-standalone" {
		t.Fatalf("killed = %v, want [BS-PM-alpha BS-standalone]", killed)
	}
	if len(res.StoppedSessions) != 2 {
		t.Fatalf("StoppedSessions = %v, want 2", res.StoppedSessions)
	}

	// Unrelated project beta metadata must remain intact.
	remaining := bsq.ReadSessionMetaDir(stateDir)
	if _, ok := remaining["BS-beta"]; !ok {
		t.Fatalf("expected BS-beta metadata to remain, got %+v", remaining)
	}
	if _, ok := remaining["BS-PM-alpha"]; ok {
		t.Fatalf("expected BS-PM-alpha metadata to be removed")
	}
	if _, ok := remaining["BS-api"]; ok {
		t.Fatalf("expected member tab BS-api metadata to be removed")
	}
}

func TestRunDown_SessionTargetsMemberTabWithoutKillingPM(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")
	brainDir := filepath.Join(base, "brain")
	claudeDir := filepath.Join(base, "claude")

	for _, meta := range []bsq.SessionMeta{
		{Session: "BS-PM-alpha", Project: "alpha", Role: "pm"},
		{Session: "BS-api", ParentSession: "BS-PM-alpha", WindowID: "win-api", WindowName: "api", Project: "alpha", Role: "orchestrator"},
	} {
		if err := bsq.WriteSessionMetaToDir(stateDir, meta); err != nil {
			t.Fatalf("bsq.WriteSessionMetaToDir: %v", err)
		}
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {{Label: "BS-PM-alpha", SessionID: "s-pm"}},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": mustView(t, `{"windows":[
				{"window_id":"win-pm","label":"BS-PM-alpha","layers":[{"blocks":[{"block_id":"blk-fleet","label":"fleet"}]}]},
				{"window_id":"win-api","label":"api","layers":[{"blocks":[{"block_id":"blk-orch","label":"orchestrator"}]}]}
			]}`),
		},
	}

	var killed []string
	var closed []string
	res, err := RunDown(DownOptions{
		Session:      "BS-api",
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     brainDir,
		ClaudeDir:    claudeDir,
		Runner:       runner,
		RexKill: func(session string) error {
			killed = append(killed, session)
			return nil
		},
		RexCloseWindow: func(hostSession, windowID string) error {
			closed = append(closed, hostSession+"/"+windowID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunDown(session=BS-api) error = %v", err)
	}
	if len(killed) != 0 {
		t.Fatalf("expected 0 session kills when closing a member tab, got %v", killed)
	}
	if len(closed) != 1 || closed[0] != "BS-PM-alpha/win-api" {
		t.Fatalf("closed = %v, want [BS-PM-alpha/win-api]", closed)
	}
	if len(res.Targets) != 1 || res.Targets[0].Kind != DownTargetCloseWindow {
		t.Fatalf("unexpected targets: %+v", res.Targets)
	}
	remaining := bsq.ReadSessionMetaDir(stateDir)
	if _, ok := remaining["BS-PM-alpha"]; !ok {
		t.Fatalf("expected parent BS-PM-alpha metadata to remain")
	}
	if _, ok := remaining["BS-api"]; ok {
		t.Fatalf("expected BS-api metadata to be removed")
	}
}

func TestRunDown_DefaultSessionResolution(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")

	// 1. BSQ_SESSION env var takes precedence.
	resEnv, err := RunDown(DownOptions{
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Workdir:      "/tmp/my-repo",
		Getenv: func(k string) string {
			if k == "BSQ_SESSION" {
				return "BS-from-env"
			}
			return ""
		},
		Runner: &fakeFleetRunner{},
	})
	if err != nil {
		t.Fatalf("RunDown(env) error = %v", err)
	}
	if resEnv.Session != "BS-from-env" {
		t.Fatalf("Session = %q, want BS-from-env", resEnv.Session)
	}

	// 2. Fallback to DeriveSessionName("", workdir, nil).
	resDir, err := RunDown(DownOptions{
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Workdir:      "/tmp/my-repo",
		Getenv:       func(string) string { return "" },
		Runner:       &fakeFleetRunner{},
	})
	if err != nil {
		t.Fatalf("RunDown(workdir) error = %v", err)
	}
	if resDir.Session != "BS-my-repo" {
		t.Fatalf("Session = %q, want BS-my-repo", resDir.Session)
	}
}

func TestRunDown_ActiveWorkerGuardAndForce(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")
	brainDir := filepath.Join(base, "brain")
	claudeDir := filepath.Join(base, "claude")
	ws := filepath.Join(base, "repo-alpha")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-alpha",
		Project:   "alpha",
		Role:      "orchestrator",
		Workspace: ws,
		Backend:   "agy",
	}); err != nil {
		t.Fatalf("bsq.WriteSessionMetaToDir: %v", err)
	}

	// Seed an active worker transcript in brainDir scoped to ws.
	convDir := filepath.Join(brainDir, "conv-active")
	logsDir := filepath.Join(convDir, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	nowTS := time.Now().UTC().Format(time.RFC3339)
	transcript := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + nowTS + `","content":"Work in ` + ws + `"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + nowTS + `","model":"gemini-4-hydrogen-medium","tool_calls":[{"name":"edit_file","args":{"Path":"\"` + filepath.Join(ws, "main.go") + `\""}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {{Label: "BS-alpha", SessionID: "s-1"}},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-alpha": mustView(t, `{"windows":[{"window_id":"win-1","label":"BS-alpha"}]}`),
		},
	}

	killed := 0
	// Without --force: must refuse.
	_, err := RunDown(DownOptions{
		Session:      "BS-alpha",
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     brainDir,
		ClaudeDir:    claudeDir,
		Runner:       runner,
		RexKill: func(string) error {
			killed++
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected active-worker refusal mentioning --force, got %v", err)
	}
	if killed != 0 {
		t.Fatalf("expected 0 kills when refused, got %d", killed)
	}

	// With --dry-run: succeeds and warns about active workers without killing.
	dryRes, err := RunDown(DownOptions{
		Session:      "BS-alpha",
		DryRun:       true,
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     brainDir,
		ClaudeDir:    claudeDir,
		Runner:       runner,
		RexKill: func(string) error {
			killed++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunDown(dry-run) error = %v", err)
	}
	if killed != 0 {
		t.Fatalf("expected 0 kills during dry-run, got %d", killed)
	}
	if len(dryRes.ActiveWarnings) == 0 {
		t.Fatalf("expected ActiveWarnings in dry-run")
	}
	if summary := RenderDownSummary(dryRes); !strings.Contains(summary, "[dry-run]") || !strings.Contains(summary, "--force") {
		t.Fatalf("unexpected dry-run summary:\n%s", summary)
	}

	// With --force: proceeds and kills.
	forceRes, err := RunDown(DownOptions{
		Session:      "BS-alpha",
		Force:        true,
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     brainDir,
		ClaudeDir:    claudeDir,
		Runner:       runner,
		RexKill: func(string) error {
			killed++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunDown(force) error = %v", err)
	}
	if killed != 1 || len(forceRes.StoppedSessions) != 1 {
		t.Fatalf("expected 1 kill with --force, got killed=%d stopped=%v", killed, forceRes.StoppedSessions)
	}
}

func TestRunDown_LeaseReapAndTransientStateCleanupPreservesPersistentFiles(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")
	snippetsDir := filepath.Join(base, "snippets")
	hooksDir := filepath.Join(base, "hooks")
	boardsDir := filepath.Join(base, "boards")
	scratchRoot := filepath.Join(base, "scratch")
	repoDir := filepath.Join(base, "repo")

	for _, dir := range []string{stateDir, snippetsDir, hooksDir, boardsDir, filepath.Join(repoDir, ".bsq")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// Persistent files that MUST NOT be deleted.
	ledgerPath := filepath.Join(repoDir, ".bsq", "ledger.jsonl")
	boardPath := filepath.Join(boardsDir, "alpha.jsonl")
	repoFile := filepath.Join(repoDir, "main.go")
	for _, p := range []string{ledgerPath, boardPath, repoFile} {
		if err := os.WriteFile(p, []byte("keep\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	// Acquire port leases for target session BS-target and unrelated BS-other.
	leaseOpts := PortLeaseOptions{
		StateDir:    base,
		ScratchRoot: scratchRoot,
		RangeStart:  20100,
		Stride:      20,
		MaxSlots:    10,
		PGIDAlive:   func(int) bool { return true },
		ProbePort:   func(int) error { return nil },
	}
	targetOpts := leaseOpts
	targetOpts.Session = "BS-target"
	targetOpts.WorktreePath = repoDir
	targetOpts.PID = 999991
	targetOpts.PGID = 999991
	targetLease, err := AcquirePortLease(targetOpts)
	if err != nil {
		t.Fatalf("AcquirePortLease(BS-target): %v", err)
	}
	otherOpts := leaseOpts
	otherOpts.Session = "BS-other"
	otherOpts.WorktreePath = filepath.Join(base, "other-repo")
	otherOpts.PID = 999992
	otherOpts.PGID = 999992
	otherLease, err := AcquirePortLease(otherOpts)
	if err != nil {
		t.Fatalf("AcquirePortLease(BS-other): %v", err)
	}

	// Seed transient state files for BS-target and BS-other.
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-target", Project: "alpha"}); err != nil {
		t.Fatalf("bsq.WriteSessionMetaToDir(BS-target): %v", err)
	}
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-other", Project: "beta"}); err != nil {
		t.Fatalf("bsq.WriteSessionMetaToDir(BS-other): %v", err)
	}
	targetTransient := []string{
		ClipSnippetPath(snippetsDir, "BS-target"),
		filepath.Join(hooksDir, bsq.SanitiseSessionName("BS-target")+"-pm-report.json"),
		filepath.Join(hooksDir, bsq.SanitiseSessionName("BS-target")+"-cto-ctx.json"),
		filepath.Join(hooksDir, bsq.SanitiseSessionName("BS-target")+"-cos-ctx.json"),
	}
	for _, p := range targetTransient {
		if err := os.WriteFile(p, []byte("transient\n"), 0o644); err != nil {
			t.Fatalf("write transient %s: %v", p, err)
		}
	}
	otherSnippet := ClipSnippetPath(snippetsDir, "BS-other")
	if err := os.WriteFile(otherSnippet, []byte("keep-other\n"), 0o644); err != nil {
		t.Fatalf("write other snippet: %v", err)
	}

	// Dry-run first: must NOT reap or delete anything.
	dryRes, err := RunDown(DownOptions{
		Session:      "BS-target",
		DryRun:       true,
		StateDir:     stateDir,
		PortStateDir: base,
		ScratchRoot:  scratchRoot,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Runner:       &fakeFleetRunner{},
	})
	if err != nil {
		t.Fatalf("RunDown(dry-run) error = %v", err)
	}
	if len(dryRes.Leases) != 1 || dryRes.Leases[0].Slot != targetLease.Slot {
		t.Fatalf("dry-run leases = %+v, want slot %d", dryRes.Leases, targetLease.Slot)
	}
	if _, err := os.Stat(targetTransient[0]); err != nil {
		t.Fatalf("dry-run should not remove transient files: %v", err)
	}

	// Execute real cleanup (reaping via ReapAndReleaseLease or injected reaper).
	reapCalled := 0
	res, err := RunDown(DownOptions{
		Session:      "BS-target",
		StateDir:     stateDir,
		PortStateDir: base,
		ScratchRoot:  scratchRoot,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Runner:       &fakeFleetRunner{},
		ReapLease: func(lo PortLeaseOptions, l PortLease, protected []int) (ReapResult, error) {
			reapCalled++
			if err := ReleasePortLease(lo, l.Slot); err != nil {
				return ReapResult{}, err
			}
			_ = os.RemoveAll(ScratchDirForLease(l, scratchRoot))
			return ReapResult{ScratchRemoved: true}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunDown error = %v", err)
	}
	if reapCalled != 1 || len(res.ReapedLeases) != 1 {
		t.Fatalf("expected 1 reaped lease, got reapCalled=%d res=%+v", reapCalled, res.ReapedLeases)
	}

	remainingLeases, err := ListPortLeases(leaseOpts)
	if err != nil {
		t.Fatalf("ListPortLeases: %v", err)
	}
	if len(remainingLeases) != 1 || remainingLeases[0].Slot != otherLease.Slot {
		t.Fatalf("remainingLeases = %+v, want only BS-other slot %d", remainingLeases, otherLease.Slot)
	}

	if _, err := os.Stat(ScratchDirForLease(targetLease, scratchRoot)); !os.IsNotExist(err) {
		t.Fatalf("expected target scratch dir to be removed")
	}
	for _, p := range targetTransient {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected transient file %s to be removed", p)
		}
	}
	if _, err := os.Stat(otherSnippet); err != nil {
		t.Fatalf("expected BS-other snippet to remain: %v", err)
	}
	for _, p := range []string{ledgerPath, boardPath, repoFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected persistent file %s to remain untouched: %v", p, err)
		}
	}
}

func TestRunDown_PermissionErrorPropagates(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")

	// 1. Local Rex ListSessions EPERM/EACCES must fail rather than returning "nothing running".
	_, err := RunDown(DownOptions{
		Session:      "BS-alpha",
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Runner: &fakeFleetRunner{
			sessionErr: map[string]error{
				"local": errors.New("rex ls: operation not permitted"),
			},
		},
	})
	if err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("expected permission error from ListSessions, got %v", err)
	}

	// 2. RexKill returning syscall.EACCES must propagate.
	_, err = RunDown(DownOptions{
		Session:      "BS-alpha",
		StateDir:     stateDir,
		PortStateDir: base,
		BrainDir:     filepath.Join(base, "brain"),
		ClaudeDir:    filepath.Join(base, "claude"),
		Runner: &fakeFleetRunner{
			sessions: map[string][]bsq.RexSessionInfo{
				"local": {{Label: "BS-alpha", SessionID: "s-1"}},
			},
			views: map[string]bsq.RexViewResponse{
				"local/BS-alpha": mustView(t, `{"windows":[{"window_id":"win-1","label":"BS-alpha"}]}`),
			},
		},
		RexKill: func(string) error {
			return syscall.EACCES
		},
	})
	if err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("expected EACCES error from RexKill, got %v", err)
	}
}

func TestRunDown_RejectsPathTraversalSession(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	stateDir := filepath.Join(base, "sessions")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	outsideFile := filepath.Join(base, "keep.json")
	if err := os.WriteFile(outsideFile, []byte("keep\n"), 0o644); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}

	for _, bad := range []string{"../keep", "../../foo", ".", "..", "a/b", `a\b`} {
		_, err := RunDown(DownOptions{
			Session:      bad,
			StateDir:     stateDir,
			PortStateDir: base,
			BrainDir:     filepath.Join(base, "brain"),
			ClaudeDir:    filepath.Join(base, "claude"),
			Runner:       &fakeFleetRunner{},
		})
		if err == nil {
			t.Fatalf("expected error for invalid session %q, got nil", bad)
		}
		if paths := transientSessionStatePaths(stateDir, base, bad); len(paths) != 0 {
			t.Fatalf("transientSessionStatePaths(%q) = %v, want nil/empty", bad, paths)
		}
	}

	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outsideFile was unexpectedly affected: %v", err)
	}
}
