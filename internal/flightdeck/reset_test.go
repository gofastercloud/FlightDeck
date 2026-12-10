package flightdeck

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeResetRunner struct {
	blocks      []RexBlockInfo
	inspectJSON map[string]string
	listErr     error
	inspectErr  error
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

func (f *fakeResetRunner) InspectBlock(session, blockID string) (string, error) {
	if f.inspectErr != nil {
		return "", f.inspectErr
	}
	if f.inspectJSON != nil {
		return f.inspectJSON[blockID], nil
	}
	return "", nil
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
		SelfBin:  "/usr/local/bin/flightdeck",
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
			SelfBin:  "flightdeck",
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
			SelfBin:  "flightdeck",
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
			if !slices.Contains(flags, "--label") || !slices.Contains(flags, tc.block) {
				t.Errorf("missing --label %s: %v", tc.block, flags)
			}
			for _, part := range tc.wantFirst {
				if !slices.Contains(cmd, part) {
					t.Errorf("cmd %v missing %q", cmd, part)
				}
			}
			if tc.block == "agents" {
				if slices.Contains(cmd, "--since-now") {
					t.Errorf("agents reset must not use --since-now: %v", cmd)
				}
				if !slices.Contains(cmd, "--lookback") || !slices.Contains(cmd, "2h") {
					t.Errorf("agents reset must pass --lookback 2h: %v", cmd)
				}
			}
		})
	}
}

func TestRunReset_LegacySessionMetaBackwardsCompat(t *testing.T) {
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
		Env:      func(string) string { return "" },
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
}

func TestRunReset_LegacySessionPreservesYOLOFromEnvOrInspect(t *testing.T) {
	t.Run("from caller env", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		if err := writeSessionMetaToDir(stateDir, SessionMeta{
			Session: "FD-LegacyEnv",
			Role:    "orchestrator",
			Backend: "agy",
			Yolo:    false,
		}); err != nil {
			t.Fatal(err)
		}
		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{{BlockID: "block:orch", Label: "orchestrator"}},
		}
		err := RunReset(ResetOptions{
			Session:  "FD-LegacyEnv",
			Block:    "orchestrator",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "flightdeck",
			Env: func(k string) string {
				if k == "FLIGHTDECK_YOLO" {
					return "1"
				}
				return ""
			},
			Runner: runner,
		})
		if err != nil {
			t.Fatalf("RunReset: %v", err)
		}
		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "FLIGHTDECK_YOLO=1") {
			t.Errorf("expected FLIGHTDECK_YOLO=1 in flags: %v", flags)
		}
		if !slices.Contains(cmd, "--dangerously-skip-permissions") {
			t.Errorf("expected --dangerously-skip-permissions in cmd: %v", cmd)
		}
	})

	t.Run("from block inspect metadata", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		if err := writeSessionMetaToDir(stateDir, SessionMeta{
			Session: "FD-LegacyInspect",
			Role:    "orchestrator",
			Backend: "agy",
			Yolo:    false,
		}); err != nil {
			t.Fatal(err)
		}
		runner := &fakeResetRunner{
			blocks: []RexBlockInfo{{BlockID: "block:agents", Label: "agents"}},
			inspectJSON: map[string]string{
				"block:agents": `{"command":["flightdeck","dash","--session","FD-LegacyInspect","--yolo"]}`,
			},
		}
		err := RunReset(ResetOptions{
			Session:  "FD-LegacyInspect",
			Block:    "agents",
			StateDir: stateDir,
			HomeDir:  homeDir,
			SelfBin:  "flightdeck",
			Env:      func(string) string { return "" },
			Runner:   runner,
		})
		if err != nil {
			t.Fatalf("RunReset: %v", err)
		}
		flags, cmd := splitCmdFromArgs(runner.spawnArgs)
		if !slices.Contains(flags, "FLIGHTDECK_YOLO=1") {
			t.Errorf("expected FLIGHTDECK_YOLO=1 in flags: %v", flags)
		}
		if !slices.Contains(cmd, "--yolo") {
			t.Errorf("expected --yolo in agents cmd: %v", cmd)
		}
		if !slices.Contains(cmd, "--lookback") || !slices.Contains(cmd, "2h") {
			t.Errorf("expected --lookback 2h in agents cmd: %v", cmd)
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
