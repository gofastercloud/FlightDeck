package bsq

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

type fakeResetRunner struct {
	blocks      []RexBlockInfo
	listErr     error
	spawnErr    error
	closeErr    error
	listedSess  string
	spawnArgs   []string
	closedSess  string
	closedBlock string
}

func (f *fakeResetRunner) ListBlocks(session string) ([]RexBlockInfo, error) {
	f.listedSess = session
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.blocks, nil
}

func (f *fakeResetRunner) SpawnBlock(args []string) error {
	f.spawnArgs = append([]string(nil), args...)
	return f.spawnErr
}

func (f *fakeResetRunner) CloseBlock(session, blockID string) error {
	f.closedSess = session
	f.closedBlock = blockID
	return f.closeErr
}

func splitCmdFromArgs(args []string) (flags []string, cmd []string) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func TestRunReset_DefaultsToOrchestrator_AgyCoSYOLO(t *testing.T) {
	stateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:     "FD-Demo",
		Project:     "DemoProj",
		Role:        "orchestrator",
		Workspace:   workdir,
		Repos:       []string{"org/demo"},
		Backend:     "agy",
		Yolo:        true,
		CosModel:    "custom-cos",
		CtoModel:    "custom-cto",
		WorkerModel: "custom-worker",
		MergePolicy: "auto",
	}); err != nil {
		t.Fatalf("writeSessionMetaToDir: %v", err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{
			{BlockID: "block:orch-1", Label: "orchestrator"},
			{BlockID: "block:agents-1", Label: "agents"},
		},
	}

	err := RunReset(ResetOptions{
		Session:  "FD-Demo",
		StateDir: stateDir,
		HomeDir:  homeDir,
		SelfBin:  "/usr/local/bin/bsq",
		Runner:   runner,
	})
	if err != nil {
		t.Fatalf("RunReset: %v", err)
	}

	if runner.listedSess != "FD-Demo" {
		t.Errorf("listed session = %q, want FD-Demo", runner.listedSess)
	}
	if runner.closedSess != "FD-Demo" || runner.closedBlock != "block:orch-1" {
		t.Errorf("closed = (%q, %q), want (FD-Demo, block:orch-1)", runner.closedSess, runner.closedBlock)
	}

	flags, cmd := splitCmdFromArgs(runner.spawnArgs)
	for _, wantFlag := range []string{"run", "-s", "FD-Demo", "-b", "block:orch-1", "--split=left", "--ratio", "50", "--focus=true", "--shell=none", "--label", "orchestrator", "-c", workdir} {
		if !slices.Contains(flags, wantFlag) {
			t.Errorf("spawn flags missing %q: %v", wantFlag, flags)
		}
	}
	for _, wantEnv := range []string{
		"FLIGHTDECK_BACKEND=agy",
		"FLIGHTDECK_COS_MODEL=custom-cos",
		"FLIGHTDECK_CTO_MODEL=custom-cto",
		"FLIGHTDECK_MERGE_POLICY=auto",
		"FLIGHTDECK_PROJECT=DemoProj",
		"FLIGHTDECK_ROLE=orchestrator",
		"FLIGHTDECK_SESSION=FD-Demo",
		"FLIGHTDECK_WORKER_MODEL=custom-worker",
		"FLIGHTDECK_YOLO=1",
	} {
		if !slices.Contains(flags, wantEnv) {
			t.Errorf("spawn flags missing env %q: %v", wantEnv, flags)
		}
	}
	wantCmd := []string{"agy", "--model", "custom-cos", "--dangerously-skip-permissions"}
	if !slices.Equal(cmd, wantCmd) {
		t.Errorf("cmd = %v, want %v", cmd, wantCmd)
	}
}

func TestRunReset_ClaudeCoSAndPM(t *testing.T) {
	t.Run("claude cos", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		workdir := t.TempDir()

		if err := writeSessionMetaToDir(stateDir, SessionMeta{
			Session:     "FD-Claude",
			Role:        "orchestrator",
			Workspace:   workdir,
			Backend:     "claude",
			Yolo:        false,
			MergePolicy: "ci-green",
		}); err != nil {
			t.Fatal(err)
		}

		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{{BlockID: "block:orch-claude", Label: "orchestrator"}},
		}
		if err := RunReset(ResetOptions{
			Session:  "FD-Claude",
			Block:    "orchestrator",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "bsq",
			Runner:   runner,
		}); err != nil {
			t.Fatalf("RunReset: %v", err)
		}

		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1") {
			t.Errorf("expected CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1 in flags: %v", flags)
		}
		if len(cmd) == 0 || cmd[0] != "claude" {
			t.Errorf("expected claude command, got %v", cmd)
		}
		defCos, _, _ := DefaultModelsForBackend(BackendClaude)
		if !slices.Contains(cmd, defCos) {
			t.Errorf("expected default claude CoS model %q in cmd %v", defCos, cmd)
		}
	})

	t.Run("claude pm", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		workdir := t.TempDir()

		if err := writeSessionMetaToDir(stateDir, SessionMeta{
			Session:   "FD-PM-Alpha",
			Project:   "Alpha",
			Role:      "pm",
			Workspace: workdir,
			Backend:   "claude",
			Yolo:      true,
		}); err != nil {
			t.Fatal(err)
		}

		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{
				{BlockID: "block:pm-orch", Label: "orchestrator"},
				{BlockID: "block:pm-fleet", Label: "fleet"},
			},
		}
		if err := RunReset(ResetOptions{
			Session:  "FD-PM-Alpha",
			Block:    "orchestrator",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "bsq",
			Runner:   runner,
		}); err != nil {
			t.Fatalf("RunReset pm orchestrator: %v", err)
		}

		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "FLIGHTDECK_ROLE=pm") {
			t.Errorf("expected FLIGHTDECK_ROLE=pm in flags: %v", flags)
		}
		if !slices.Contains(cmd, "--dangerously-skip-permissions") {
			t.Errorf("expected --dangerously-skip-permissions in claude PM cmd: %v", cmd)
		}
	})
}

func TestRunReset_UtilityBlocks_NoFocus(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		block     string
		wantFirst []string
	}{
		{name: "agents", role: "orchestrator", block: "agents", wantFirst: []string{"/bin/fd", "dash", "--session", "FD-Util"}},
		{name: "prs", role: "orchestrator", block: "prs", wantFirst: []string{"/bin/fd", "prs", "--repo", "org/a"}},
		{name: "issues", role: "pm", block: "issues", wantFirst: []string{"/bin/fd", "issues", "--project", "Proj", "--repo", "org/a"}},
		{name: "tests", role: "orchestrator", block: "tests", wantFirst: []string{"/bin/fd", "tests"}},
		{name: "fleet", role: "pm", block: "fleet", wantFirst: []string{"/bin/fd", "fleet", "dash", "--project", "Proj"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			homeDir := t.TempDir()
			workdir := t.TempDir()

			if err := writeSessionMetaToDir(stateDir, SessionMeta{
				Session:   "FD-Util",
				Project:   "Proj",
				Role:      tc.role,
				Workspace: workdir,
				Repos:     []string{"org/a"},
				Backend:   "agy",
			}); err != nil {
				t.Fatal(err)
			}

			runner := &fakeResetRunner{
				blocks: []RexBlockInfo{{BlockID: "block:old-" + tc.block, Label: tc.block}},
			}
			if err := RunReset(ResetOptions{
				Session:  "FD-Util",
				Block:    tc.block,
				StateDir: stateDir,
				HomeDir:  homeDir,
				SelfBin:  "/bin/fd",
				Runner:   runner,
			}); err != nil {
				t.Fatalf("RunReset(%s): %v", tc.block, err)
			}

			flags, cmd := splitCmdFromArgs(runner.spawnArgs)
			if !slices.Contains(flags, "--focus=false") {
				t.Errorf("utility block %s must spawn with --focus=false: %v", tc.block, flags)
			}
			for _, f := range flags {
				if strings.HasPrefix(f, "BSQ_RESET_BRIEFING=") || strings.HasPrefix(f, "FLIGHTDECK_RESET_BRIEFING=") {
					t.Errorf("utility block %s must not inject BSQ_RESET_BRIEFING: %v", tc.block, flags)
				}
			}
			if !slices.Contains(flags, "--label") || !slices.Contains(flags, tc.block) {
				t.Errorf("missing --label %s: %v", tc.block, flags)
			}
			for _, part := range tc.wantFirst {
				if !slices.Contains(cmd, part) {
					t.Errorf("cmd %v missing %q", cmd, part)
				}
			}
		})
	}
}

func TestRunReset_LegacySessionMetaBackwardsCompat(t *testing.T) {
	for _, k := range []string{
		"FLIGHTDECK_YOLO", "BSQ_YOLO",
		"FLIGHTDECK_ACORN", "BSQ_ACORN",
		"FLIGHTDECK_BACKEND", "BSQ_BACKEND",
		"FLIGHTDECK_MERGE_POLICY", "BSQ_MERGE_POLICY",
		"FLIGHTDECK_COS_MODEL", "BSQ_COS_MODEL",
		"FLIGHTDECK_CTO_MODEL", "BSQ_CTO_MODEL",
		"FLIGHTDECK_WORKER_MODEL", "BSQ_WORKER_MODEL",
	} {
		t.Setenv(k, "")
	}
	t.Chdir(t.TempDir())
	stateDir := t.TempDir()
	homeDir := t.TempDir()
	legacyJSON := `{"session":"FD-Legacy","updated_at":"2026-10-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(stateDir, "FD-Legacy.json"), []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{{BlockID: "block:legacy-orch", Label: "orchestrator"}},
	}
	if err := RunReset(ResetOptions{
		Session:  "FD-Legacy",
		StateDir: stateDir,
		HomeDir:  homeDir,
		SelfBin:  "flightdeck",
		Runner:   runner,
	}); err != nil {
		t.Fatalf("RunReset legacy: %v", err)
	}

	flags, cmd := splitCmdFromArgs(runner.spawnArgs)
	if !slices.Contains(flags, "FLIGHTDECK_BACKEND=agy") {
		t.Errorf("expected default agy backend in flags: %v", flags)
	}
	defCos, _, _ := DefaultModelsForBackend(BackendAgy)
	if !slices.Contains(flags, "FLIGHTDECK_COS_MODEL="+defCos) {
		t.Errorf("expected default CoS model %q in flags: %v", defCos, flags)
	}
	if !slices.Contains(flags, "FLIGHTDECK_MERGE_POLICY=auto") {
		t.Errorf("expected default merge policy auto in flags: %v", flags)
	}
	wantCmd := []string{"agy", "--model", defCos}
	if !slices.Equal(cmd, wantCmd) {
		t.Errorf("cmd = %v, want %v", cmd, wantCmd)
	}
	if slices.Contains(flags, "FLIGHTDECK_YOLO=1") {
		t.Errorf("legacy metadata without yolo should not set FLIGHTDECK_YOLO=1: %v", flags)
	}
}

func TestRunReset_YoloPreservationAgyPMAndEnvOverride(t *testing.T) {
	t.Run("agy pm with persisted yolo", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		workdir := t.TempDir()

		if err := writeSessionMetaToDir(stateDir, SessionMeta{
			Session:   "FD-PM-Beta",
			Project:   "Beta",
			Role:      "pm",
			Workspace: workdir,
			Backend:   "agy",
			Yolo:      true,
		}); err != nil {
			t.Fatal(err)
		}

		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{
				{BlockID: "block:pm-orch", Label: "orchestrator"},
				{BlockID: "block:pm-fleet", Label: "fleet"},
			},
		}
		if err := RunReset(ResetOptions{
			Session:  "FD-PM-Beta",
			Block:    "orchestrator",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "bsq",
			Runner:   runner,
		}); err != nil {
			t.Fatalf("RunReset agy pm: %v", err)
		}

		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "FLIGHTDECK_ROLE=pm") {
			t.Errorf("expected FLIGHTDECK_ROLE=pm in flags: %v", flags)
		}
		if !slices.Contains(flags, "FLIGHTDECK_YOLO=1") {
			t.Errorf("expected FLIGHTDECK_YOLO=1 in flags: %v", flags)
		}
		if !slices.Contains(cmd, "--dangerously-skip-permissions") {
			t.Errorf("expected --dangerously-skip-permissions in agy PM cmd: %v", cmd)
		}
	})

	t.Run("legacy metadata combined with FLIGHTDECK_YOLO env", func(t *testing.T) {
		t.Chdir(t.TempDir())
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		legacyJSON := `{"session":"FD-Legacy","updated_at":"2026-10-01T00:00:00Z"}`
		if err := os.WriteFile(filepath.Join(stateDir, "FD-Legacy.json"), []byte(legacyJSON), 0o644); err != nil {
			t.Fatal(err)
		}

		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{{BlockID: "block:legacy-orch", Label: "orchestrator"}},
		}
		if err := RunReset(ResetOptions{
			Session:  "FD-Legacy",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "bsq",
			Runner:   runner,
			Getenv: func(k string) string {
				if k == "FLIGHTDECK_YOLO" {
					return "1"
				}
				return ""
			},
		}); err != nil {
			t.Fatalf("RunReset legacy with env YOLO: %v", err)
		}

		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "FLIGHTDECK_YOLO=1") {
			t.Errorf("expected FLIGHTDECK_YOLO=1 in flags: %v", flags)
		}
		if !slices.Contains(cmd, "--dangerously-skip-permissions") {
			t.Errorf("expected --dangerously-skip-permissions in cmd: %v", cmd)
		}
	})
}

func TestRunReset_Errors(t *testing.T) {
	t.Run("invalid block", func(t *testing.T) {
		err := RunReset(ResetOptions{Session: "FD-Demo", Block: "bogus"})
		if err == nil || !strings.Contains(err.Error(), "invalid block") {
			t.Fatalf("expected invalid block error, got %v", err)
		}
	})

	t.Run("missing session", func(t *testing.T) {
		t.Setenv("BSQ_SESSION", "")
		t.Setenv("FLIGHTDECK_SESSION", "")
		err := RunReset(ResetOptions{})
		if err == nil || !strings.Contains(err.Error(), "session name is required") {
			t.Fatalf("expected missing session error, got %v", err)
		}
	})

	t.Run("block not in role layout", func(t *testing.T) {
		stateDir := t.TempDir()
		_ = writeSessionMetaToDir(stateDir, SessionMeta{Session: "FD-Demo", Role: "orchestrator"})
		err := RunReset(ResetOptions{
			Session:  "FD-Demo",
			Block:    "fleet",
			StateDir: stateDir,
			HomeDir:  t.TempDir(),
			Runner:   &fakeResetRunner{},
		})
		if err == nil || !strings.Contains(err.Error(), "not part of orchestrator session") {
			t.Fatalf("expected layout mismatch error, got %v", err)
		}
	})

	t.Run("block not found in rex", func(t *testing.T) {
		stateDir := t.TempDir()
		err := RunReset(ResetOptions{
			Session:  "FD-Missing",
			Block:    "orchestrator",
			StateDir: stateDir,
			HomeDir:  t.TempDir(),
			Runner:   &fakeResetRunner{blocks: []RexBlockInfo{{BlockID: "b1", Label: "prs"}}},
		})
		if err == nil || !strings.Contains(err.Error(), "not found in Rex session") {
			t.Fatalf("expected block not found error, got %v", err)
		}
	})

	t.Run("list blocks error", func(t *testing.T) {
		err := RunReset(ResetOptions{
			Session:  "FD-Err",
			StateDir: t.TempDir(),
			HomeDir:  t.TempDir(),
			Runner:   &fakeResetRunner{listErr: errors.New("no such session")},
		})
		if err == nil || !strings.Contains(err.Error(), "no such session") {
			t.Fatalf("expected list error, got %v", err)
		}
	})
}

func TestRunReset_OrchestratorBriefingAndLedgerEvent(t *testing.T) {
	stateDir := t.TempDir()
	portStateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:     "FD-Brief",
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

	opts := ResetOptions{
		Session:      "FD-Brief",
		Block:        "orchestrator",
		StateDir:     stateDir,
		PortStateDir: portStateDir,
		HomeDir:      homeDir,
		SelfBin:      "bsq",
		Runner:       runner,
		Reason:       "manual_reset",
		WaveID:       "wave-3",
		Goal:         "Recover cleanly with deterministic briefing",
		GitOutput: func(_ string, args ...string) (string, error) {
			if len(args) > 0 && args[0] == "status" {
				return " M reset.go\n", nil
			}
			return " reset.go | 10 +++++-----\n", nil
		},
	}

	if err := RunReset(opts); err != nil {
		t.Fatalf("first RunReset: %v", err)
	}

	wantPath := BriefingPath(workdir, "orchestrator")
	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("expected briefing file at %s: %v", wantPath, err)
	}
	if !strings.Contains(string(data), "Reset Attempt: #1") {
		t.Errorf("expected Reset Attempt: #1 in briefing, got:\n%s", string(data))
	}
	if !strings.Contains(string(data), "Recover cleanly with deterministic briefing") {
		t.Errorf("expected Goal in briefing, got:\n%s", string(data))
	}

	flags, _ := splitCmdFromArgs(runner.spawnArgs)
	if !slices.Contains(flags, "BSQ_RESET_BRIEFING="+wantPath) {
		t.Errorf("expected BSQ_RESET_BRIEFING=%s in spawn flags: %v", wantPath, flags)
	}

	// Second reset should increment attempt to #2 via ledger replay.
	if err := RunReset(opts); err != nil {
		t.Fatalf("second RunReset: %v", err)
	}
	data2, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read second briefing: %v", err)
	}
	if !strings.Contains(string(data2), "Reset Attempt: #2") {
		t.Errorf("expected Reset Attempt: #2 in second briefing, got:\n%s", string(data2))
	}

	store, _, err := ledger.Open(ledger.Options{Dir: ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer store.Close()

	events, _, err := store.ReadAll()
	if err != nil {
		t.Fatalf("store.ReadAll: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 PANE_RESET events, got %d", len(events))
	}
	for idx, ev := range events {
		if ev.Type != ledger.EventPaneReset {
			t.Errorf("event %d type = %s, want PANE_RESET", idx, ev.Type)
		}
		var payload struct {
			Pane         string `json:"pane"`
			OldBlockID   string `json:"old_block_id"`
			Attempt      int    `json:"attempt"`
			Reason       string `json:"reason"`
			BriefingPath string `json:"briefing_path"`
			BriefingHash string `json:"briefing_hash"`
		}
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			t.Fatalf("unmarshal payload %d: %v", idx, err)
		}
		if payload.Attempt != idx+1 {
			t.Errorf("event %d attempt = %d, want %d", idx, payload.Attempt, idx+1)
		}
		if payload.BriefingPath != wantPath {
			t.Errorf("event %d briefing_path = %q, want %q", idx, payload.BriefingPath, wantPath)
		}
		if len(payload.BriefingHash) != 64 {
			t.Errorf("event %d briefing_hash len = %d, want 64", idx, len(payload.BriefingHash))
		}
	}
}

func TestRunReset_PGIDOrphanReap_ProtectsRexBlocks(t *testing.T) {
	stateDir := t.TempDir()
	portStateDir := t.TempDir()
	homeDir := t.TempDir()
	workdir := t.TempDir()

	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:   "FD-Reap",
		Role:      "orchestrator",
		Workspace: workdir,
		Backend:   "agy",
	}); err != nil {
		t.Fatal(err)
	}

	// Seed port-leases.json with:
	// - slot 1: target session worktree lease (PGID 44444) -> should be reaped
	// - slot 2: lease sharing protected orchestrator Rex block PGID 55555 -> must NOT be signalled
	// - slot 3: lease sharing protected agents Rex block PGID 66666 -> must NOT be signalled
	// - slot 4: another session's lease (PGID 77777) -> must NOT be touched
	leasesPath := filepath.Join(portStateDir, portLeasesFileName)
	now := time.Now().UTC()
	seedLeases := []PortLease{
		{Slot: 1, BasePort: 20010, Stride: 10, Session: "FD-Reap", WorktreePath: filepath.Join(workdir, "wt1"), PGID: 44444, AcquiredAt: now},
		{Slot: 2, BasePort: 20020, Stride: 10, Session: "FD-Reap", WorktreePath: filepath.Join(workdir, "wt2"), PGID: 55555, AcquiredAt: now},
		{Slot: 3, BasePort: 20030, Stride: 10, Session: "FD-Reap", WorktreePath: filepath.Join(workdir, "wt3"), PGID: 66666, AcquiredAt: now},
		{Slot: 4, BasePort: 20040, Stride: 10, Session: "FD-Other", WorktreePath: "/tmp/other-wt", PGID: 77777, AcquiredAt: now},
	}
	if err := writePortLeasesFileAtomic(leasesPath, seedLeases); err != nil {
		t.Fatal(err)
	}

	runner := &fakeResetRunner{
		blocks: []RexBlockInfo{
			{BlockID: "b-orch", Label: "orchestrator", PGID: 55555},
			{BlockID: "b-agents", Label: "agents", PGID: 66666},
			{BlockID: "b-prs", Label: "prs", PGID: 88888},
		},
	}

	var reaped []PortLease
	var seenProtected []int
	if err := RunReset(ResetOptions{
		Session:      "FD-Reap",
		Block:        "orchestrator",
		StateDir:     stateDir,
		PortStateDir: portStateDir,
		HomeDir:      homeDir,
		SelfBin:      "bsq",
		Runner:       runner,
		SkipBriefing: true,
		Reaper: func(leaseOpts PortLeaseOptions, lease PortLease, protectedPGIDs []int) (ReapResult, error) {
			reaped = append(reaped, lease)
			seenProtected = append([]int(nil), protectedPGIDs...)
			if err := ReleasePortLease(leaseOpts, lease.Slot); err != nil {
				return ReapResult{}, err
			}
			return ReapResult{PGID: lease.PGID, Reaped: true}, nil
		},
	}); err != nil {
		t.Fatalf("RunReset: %v", err)
	}

	if len(reaped) != 1 || reaped[0].Slot != 1 || reaped[0].PGID != 44444 {
		t.Fatalf("expected only slot 1 (PGID 44444) to be reaped, got %+v", reaped)
	}
	for _, wantProtected := range []int{55555, 66666, 88888} {
		if !slices.Contains(seenProtected, wantProtected) {
			t.Errorf("expected protected PGID %d in %v", wantProtected, seenProtected)
		}
	}

	remaining, err := ListPortLeases(PortLeaseOptions{StateDir: portStateDir})
	if err != nil {
		t.Fatalf("ListPortLeases: %v", err)
	}
	var remainingSlots []int
	for _, l := range remaining {
		remainingSlots = append(remainingSlots, l.Slot)
	}
	if !slices.Equal(remainingSlots, []int{2, 3, 4}) {
		t.Errorf("remaining lease slots = %v, want [2 3 4]", remainingSlots)
	}

	store, _, err := ledger.Open(ledger.Options{Dir: ResolveLedgerDir(workdir)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer store.Close()
	events, _, err := store.ReadAll()
	if err != nil {
		t.Fatalf("store.ReadAll: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 PANE_RESET event, got %d", len(events))
	}
	var payload struct {
		ReapedSlots []int `json:"reaped_slots"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if !slices.Equal(payload.ReapedSlots, []int{1}) {
		t.Errorf("reaped_slots = %v, want [1]", payload.ReapedSlots)
	}
}

func TestRunReset_PMInferenceWithoutMetadata(t *testing.T) {
	for _, tc := range []struct {
		name        string
		session     string
		wantProject string
	}{
		{name: "canonical_bs_pm", session: "BS-PM-Gamma", wantProject: "Gamma"},
		{name: "legacy_fd_pm", session: "FD-PM-Delta", wantProject: "Delta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			runner := &fakeResetRunner{
				blocks: []RexBlockInfo{{BlockID: "block:pm-orch", Label: "orchestrator"}},
			}
			if err := RunReset(ResetOptions{
				Session:  tc.session,
				StateDir: t.TempDir(),
				HomeDir:  t.TempDir(),
				SelfBin:  "bsq",
				Runner:   runner,
				Getenv:   func(string) string { return "" },
			}); err != nil {
				t.Fatalf("RunReset(%s): %v", tc.session, err)
			}
			flags, _ := splitCmdFromArgs(runner.spawnArgs)
			if !slices.Contains(flags, "FLIGHTDECK_ROLE=pm") {
				t.Errorf("expected FLIGHTDECK_ROLE=pm in flags: %v", flags)
			}
			if !slices.Contains(flags, "FLIGHTDECK_PROJECT="+tc.wantProject) {
				t.Errorf("expected FLIGHTDECK_PROJECT=%s in flags: %v", tc.wantProject, flags)
			}
		})
	}
}
