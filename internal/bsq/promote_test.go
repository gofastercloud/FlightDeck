package bsq

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeUpAPICall struct {
	Session string
	Method  string
	Payload map[string]any
}

type fakeUpRunner struct {
	sessions     []RexSessionInfo
	views        map[string]rexViewResponse
	calls        []fakeUpAPICall
	killed       []string
	nextWindowID string
	nextSessID   string
}

func (f *fakeUpRunner) ListSessions() ([]RexSessionInfo, error) {
	return append([]RexSessionInfo(nil), f.sessions...), nil
}

func (f *fakeUpRunner) SessionView(session string) (rexViewResponse, error) {
	if v, ok := f.views[session]; ok {
		return v, nil
	}
	return rexViewResponse{}, errors.New("session not found")
}

func (f *fakeUpRunner) APICall(session, method string, payload []byte) ([]byte, error) {
	var parsed map[string]any
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &parsed)
	}
	f.calls = append(f.calls, fakeUpAPICall{
		Session: session,
		Method:  method,
		Payload: parsed,
	})
	switch method {
	case "session.create":
		sid := f.nextSessID
		if sid == "" {
			sid = "session:created-1"
		}
		label, _ := parsed["label"].(string)
		f.sessions = append(f.sessions, RexSessionInfo{SessionID: sid, Label: label})
		if f.views == nil {
			f.views = make(map[string]rexViewResponse)
		}
		f.views[label] = rexViewResponse{
			SessionID:      sid,
			ActiveWindowID: "window:pm-main",
			Windows: []struct {
				WindowID       string `json:"window_id"`
				Label          string `json:"label"`
				FocusedBlockID string `json:"focused_block_id"`
				Layers         []struct {
					LayerID string     `json:"layer_id"`
					Kind    string     `json:"kind"`
					State   string     `json:"state"`
					Bounds  [4]float64 `json:"bounds"`
					Blocks  []struct {
						BlockID string `json:"block_id"`
						Label   string `json:"label"`
					} `json:"blocks"`
				} `json:"layers"`
			}{
				{WindowID: "window:pm-main", Label: label},
			},
		}
		return json.Marshal(map[string]any{"session_id": sid})
	case "session.new_window":
		wid := f.nextWindowID
		if wid == "" {
			wid = "window:new-tab-1"
		}
		return json.Marshal(map[string]any{
			"window_id": wid,
			"block_ids": []string{"b1", "b2", "b3", "b4"},
			"revision":  2,
		})
	default:
		return []byte(`{"revision":3,"to_revision":4}`), nil
	}
}

func (f *fakeUpRunner) KillSession(session string) error {
	f.killed = append(f.killed, session)
	return nil
}

func TestUpsertFlightdeckEnvKey_PreservesExistingAndUpdatesInPlace(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".flightdeck.env")
	initial := "# Project settings\nexport FLIGHTDECK_TEST_CMD='go test ./...'\nFLIGHTDECK_PROJECT=oldproj\nFLIGHTDECK_MAX_PARALLEL_BUILDERS=3\n"
	if err := os.WriteFile(envPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := UpsertFlightdeckEnvKey(dir, "FLIGHTDECK_PROJECT", "newproj"); err != nil {
		t.Fatalf("UpsertFlightdeckEnvKey update: %v", err)
	}
	got, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Project settings\nexport FLIGHTDECK_TEST_CMD='go test ./...'\nFLIGHTDECK_PROJECT=newproj\nFLIGHTDECK_MAX_PARALLEL_BUILDERS=3\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", string(got), want)
	}

	// Appending a new key preserves all existing lines.
	if err := UpsertFlightdeckEnvKey(dir, "FLIGHTDECK_STANDALONE", "1"); err != nil {
		t.Fatalf("UpsertFlightdeckEnvKey append: %v", err)
	}
	got2, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got2), "FLIGHTDECK_PROJECT=newproj\nFLIGHTDECK_MAX_PARALLEL_BUILDERS=3\nFLIGHTDECK_STANDALONE=1\n") {
		t.Fatalf("unexpected appended content:\n%s", string(got2))
	}
}

func TestUpsertFlightdeckEnvKey_CreatesBsqEnvAndRespectsExistingFiles(t *testing.T) {
	t.Run("fresh repo creates bsq.env", func(t *testing.T) {
		dir := t.TempDir()
		if err := UpsertFlightdeckEnvKey(dir, "BSQ_PROJECT", "alpha"); err != nil {
			t.Fatalf("UpsertFlightdeckEnvKey: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "bsq.env"))
		if err != nil {
			t.Fatalf("expected bsq.env to be created: %v", err)
		}
		if string(got) != "BSQ_PROJECT=alpha\n" {
			t.Fatalf("bsq.env = %q, want BSQ_PROJECT=alpha\\n", string(got))
		}
		if _, err := os.Stat(filepath.Join(dir, ".flightdeck.env")); !os.IsNotExist(err) {
			t.Fatalf("expected .flightdeck.env not to be created on fresh repo")
		}
	})

	t.Run("existing .bsq.env is updated in-place without creating bsq.env", func(t *testing.T) {
		dir := t.TempDir()
		dotBsq := filepath.Join(dir, ".bsq.env")
		if err := os.WriteFile(dotBsq, []byte("BSQ_PROJECT=old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := UpsertFlightdeckEnvKey(dir, "BSQ_PROJECT", "new"); err != nil {
			t.Fatalf("UpsertFlightdeckEnvKey: %v", err)
		}
		got, err := os.ReadFile(dotBsq)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "BSQ_PROJECT=new\n" {
			t.Fatalf(".bsq.env = %q, want BSQ_PROJECT=new\\n", string(got))
		}
		if _, err := os.Stat(filepath.Join(dir, "bsq.env")); !os.IsNotExist(err) {
			t.Fatalf("expected bsq.env not to be created when .bsq.env exists")
		}
	})
}

func TestRunUp_MultiTabVsStandaloneVsFallback(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "myrepo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("adds_tab_when_pm_live", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		runner := &fakeUpRunner{
			sessions: []RexSessionInfo{
				{SessionID: "session:pm-1", Label: "FD-PM-alpha"},
			},
			views: map[string]rexViewResponse{
				"FD-PM-alpha": {
					SessionID:      "session:pm-1",
					ActiveWindowID: "window:pm",
					Windows: []struct {
						WindowID       string `json:"window_id"`
						Label          string `json:"label"`
						FocusedBlockID string `json:"focused_block_id"`
						Layers         []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						} `json:"layers"`
					}{
						{WindowID: "window:pm", Label: "FD-PM-alpha"},
					},
				},
			},
			nextWindowID: "window:myrepo-tab",
		}

		err := RunUp(UpOptions{
			Project:  "alpha",
			Workdir:  repoDir,
			Backend:  BackendAgy,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Runner:   runner,
			SelfBin:  "flightdeck",
			Getenv:   func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp failed: %v", err)
		}
		if len(runner.calls) != 1 || runner.calls[0].Method != "session.new_window" {
			t.Fatalf("expected 1 session.new_window call, got %+v", runner.calls)
		}
		if runner.calls[0].Payload["window_label"] != "myrepo" {
			t.Fatalf("window_label = %v, want myrepo", runner.calls[0].Payload["window_label"])
		}
		metaMap := ReadSessionMetaDir(stateDir)
		meta, ok := metaMap["BS-myrepo"]
		if !ok {
			t.Fatalf("expected BS-myrepo metadata")
		}
		if meta.ParentSession != "FD-PM-alpha" || meta.WindowID != "window:myrepo-tab" || meta.WindowName != "myrepo" {
			t.Fatalf("unexpected meta: %+v", meta)
		}
	})

	t.Run("idempotent_when_tab_already_exists", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		runner := &fakeUpRunner{
			sessions: []RexSessionInfo{
				{SessionID: "session:pm-1", Label: "FD-PM-alpha"},
			},
			views: map[string]rexViewResponse{
				"FD-PM-alpha": {
					SessionID:      "session:pm-1",
					ActiveWindowID: "window:pm",
					Windows: []struct {
						WindowID       string `json:"window_id"`
						Label          string `json:"label"`
						FocusedBlockID string `json:"focused_block_id"`
						Layers         []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						} `json:"layers"`
					}{
						{WindowID: "window:pm", Label: "FD-PM-alpha"},
						{WindowID: "window:existing-myrepo", Label: "myrepo"},
					},
				},
			},
		}

		err := RunUp(UpOptions{
			Project:  "alpha",
			Workdir:  repoDir,
			Backend:  BackendAgy,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Runner:   runner,
			SelfBin:  "flightdeck",
			Getenv:   func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp failed: %v", err)
		}
		if len(runner.calls) != 1 || runner.calls[0].Method != "session.focus_window" {
			t.Fatalf("expected 1 session.focus_window call, got %+v", runner.calls)
		}
		if runner.calls[0].Payload["window_id"] != "window:existing-myrepo" {
			t.Fatalf("focused window_id = %v, want window:existing-myrepo", runner.calls[0].Payload["window_id"])
		}
	})

	t.Run("standalone_flag_creates_separate_session", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		runner := &fakeUpRunner{
			sessions: []RexSessionInfo{
				{SessionID: "session:pm-1", Label: "FD-PM-alpha"},
			},
			nextSessID: "session:standalone-1",
		}
		err := RunUp(UpOptions{
			Project:    "alpha",
			Standalone: true,
			Workdir:    repoDir,
			Backend:    BackendAgy,
			StateDir:   stateDir,
			HomeDir:    homeDir,
			Runner:     runner,
			SelfBin:    "flightdeck",
			Getenv:     func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp failed: %v", err)
		}
		if len(runner.calls) != 1 || runner.calls[0].Method != "session.create" {
			t.Fatalf("expected session.create, got %+v", runner.calls)
		}
		meta := ReadSessionMetaDir(stateDir)["FD-myrepo"]
		if meta.ParentSession != "" {
			t.Fatalf("expected empty ParentSession for standalone, got %q", meta.ParentSession)
		}
	})

	t.Run("fallback_to_standalone_when_pm_not_live", func(t *testing.T) {
		stateDir := t.TempDir()
		homeDir := t.TempDir()
		runner := &fakeUpRunner{
			nextSessID: "session:standalone-2",
		}
		err := RunUp(UpOptions{
			Project:  "alpha",
			Workdir:  repoDir,
			Backend:  BackendAgy,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Runner:   runner,
			SelfBin:  "flightdeck",
			Getenv:   func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp failed: %v", err)
		}
		if len(runner.calls) != 1 || runner.calls[0].Method != "session.create" {
			t.Fatalf("expected session.create fallback, got %+v", runner.calls)
		}
	})
}

func TestRunPromote_HappyPathAndYOLOInheritance(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "phasorlock")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".flightdeck.env"), []byte("# keep me\nFLIGHTDECK_TEST_CMD='go test ./...'\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	homeDir := t.TempDir()
	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:   "FD-phasorlock",
		Role:      "orchestrator",
		Workspace: repoDir,
		Backend:   "agy",
		Yolo:      true,
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeUpRunner{
		sessions: []RexSessionInfo{
			{SessionID: "session:src-1", Label: "FD-phasorlock"},
		},
		views: map[string]rexViewResponse{
			"FD-phasorlock": {
				SessionID:      "session:src-1",
				ActiveWindowID: "window:src-1",
				Windows: []struct {
					WindowID       string `json:"window_id"`
					Label          string `json:"label"`
					FocusedBlockID string `json:"focused_block_id"`
					Layers         []struct {
						LayerID string     `json:"layer_id"`
						Kind    string     `json:"kind"`
						State   string     `json:"state"`
						Bounds  [4]float64 `json:"bounds"`
						Blocks  []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						} `json:"blocks"`
					} `json:"layers"`
				}{
					{WindowID: "window:src-1", Label: "FD-phasorlock"},
				},
			},
		},
		nextSessID: "session:pm-new",
	}

	msg, err := RunPromote(PromoteOptions{
		Project:  "alpha",
		Session:  "FD-phasorlock",
		StateDir: stateDir,
		HomeDir:  homeDir,
		SelfBin:  "flightdeck",
		Runner:   runner,
		Getenv:   func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunPromote failed: %v", err)
	}
	if !strings.Contains(msg, "BS-PM-alpha") || !strings.Contains(msg, "phasorlock") {
		t.Fatalf("unexpected promote message: %q", msg)
	}

	// Verify .flightdeck.env updated and preserved comment/test cmd.
	envData, err := os.ReadFile(filepath.Join(repoDir, ".flightdeck.env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envData), "# keep me\nFLIGHTDECK_TEST_CMD='go test ./...'\nFLIGHTDECK_PROJECT=alpha\n") {
		t.Fatalf("unexpected .flightdeck.env:\n%s", string(envData))
	}

	// Verify RPC sequence: session.create (FD-PM-alpha with YOLO), session.transfer_window, session.set_window_label, KillSession.
	if len(runner.calls) != 3 {
		t.Fatalf("expected 3 RPC calls, got %d: %+v", len(runner.calls), runner.calls)
	}
	if runner.calls[0].Method != "session.create" {
		t.Fatalf("call[0] = %s, want session.create", runner.calls[0].Method)
	}
	rawCreate, _ := json.Marshal(runner.calls[0].Payload)
	if !strings.Contains(string(rawCreate), "FLIGHTDECK_YOLO") || !strings.Contains(string(rawCreate), "--dangerously-skip-permissions") {
		t.Fatalf("expected YOLO inheritance in FD-PM-alpha launch, got %s", string(rawCreate))
	}
	if runner.calls[1].Method != "session.transfer_window" {
		t.Fatalf("call[1] = %s, want session.transfer_window", runner.calls[1].Method)
	}
	if runner.calls[1].Payload["to_session_id"] != "session:pm-new" || runner.calls[1].Payload["window_id"] != "window:src-1" {
		t.Fatalf("unexpected transfer payload: %+v", runner.calls[1].Payload)
	}
	if runner.calls[2].Method != "session.set_window_label" || runner.calls[2].Payload["label"] != "phasorlock" {
		t.Fatalf("unexpected set_window_label call: %+v", runner.calls[2])
	}
	if len(runner.killed) != 1 || runner.killed[0] != "FD-phasorlock" {
		t.Fatalf("expected KillSession(FD-phasorlock), got %v", runner.killed)
	}

	meta := ReadSessionMetaDir(stateDir)["FD-phasorlock"]
	if meta.Project != "alpha" || meta.ParentSession != "BS-PM-alpha" || meta.WindowID != "window:src-1" || meta.WindowName != "phasorlock" {
		t.Fatalf("unexpected updated meta: %+v", meta)
	}
}

func TestRunPromote_ErrorCases(t *testing.T) {
	stateDir := t.TempDir()
	runner := &fakeUpRunner{}

	if _, err := RunPromote(PromoteOptions{Project: "", Session: "FD-foo", StateDir: stateDir, Runner: runner}); err == nil {
		t.Fatal("expected error for empty project")
	}
	if _, err := RunPromote(PromoteOptions{Project: "bad/proj", Session: "FD-foo", StateDir: stateDir, Runner: runner}); err == nil {
		t.Fatal("expected error for invalid project")
	}
	if _, err := RunPromote(PromoteOptions{Project: "alpha", Session: "FD-PM-alpha", StateDir: stateDir, Runner: runner}); err == nil {
		t.Fatal("expected error for FD-PM-* source session")
	}
	if _, err := RunPromote(PromoteOptions{Project: "alpha", Session: "FD-missing", Workdir: t.TempDir(), StateDir: stateDir, Runner: runner}); err == nil {
		t.Fatal("expected error for non-live source session")
	}
}

func TestMultiWindowFleetDiscoveryResetAndClip(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "phasorlock")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:   "FD-PM-alpha",
		Project:   "alpha",
		Role:      "pm",
		Workspace: repoDir,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeSessionMetaToDir(stateDir, SessionMeta{
		Session:       "FD-phasorlock",
		ParentSession: "FD-PM-alpha",
		WindowID:      "window:repo-1",
		WindowName:    "phasorlock",
		Project:       "alpha",
		Role:          "orchestrator",
		Workspace:     repoDir,
		Yolo:          true,
	}); err != nil {
		t.Fatal(err)
	}

	// Build a multi-window view for FD-PM-alpha.
	type blockJSON struct {
		BlockID string `json:"block_id"`
		Label   string `json:"label"`
	}
	type layerJSON struct {
		LayerID string      `json:"layer_id"`
		Kind    string      `json:"kind"`
		State   string      `json:"state"`
		Bounds  [4]float64  `json:"bounds"`
		Blocks  []blockJSON `json:"blocks"`
	}
	type winJSON struct {
		WindowID string      `json:"window_id"`
		Label    string      `json:"label"`
		Layers   []layerJSON `json:"layers"`
	}
	rawView, _ := json.Marshal(map[string]any{
		"session_id":       "session:pm-1",
		"active_window_id": "window:pm",
		"windows": []winJSON{
			{
				WindowID: "window:pm",
				Label:    "FD-PM-alpha",
				Layers: []layerJSON{{
					LayerID: "l-pm",
					Kind:    "tiled",
					Blocks: []blockJSON{
						{BlockID: "blk-pm-orch", Label: "orchestrator"},
						{BlockID: "blk-pm-fleet", Label: "fleet"},
						{BlockID: "blk-pm-prs", Label: "prs"},
					},
				}},
			},
			{
				WindowID: "window:repo-1",
				Label:    "phasorlock",
				Layers: []layerJSON{{
					LayerID: "l-repo",
					Kind:    "tiled",
					Blocks: []blockJSON{
						{BlockID: "blk-repo-orch", Label: "orchestrator"},
						{BlockID: "blk-repo-agents", Label: "agents"},
						{BlockID: "blk-repo-prs", Label: "prs"},
						{BlockID: "blk-repo-tests", Label: "tests"},
					},
				}},
			},
		},
	})
	var multiView rexViewResponse
	if err := json.Unmarshal(rawView, &multiView); err != nil {
		t.Fatal(err)
	}

	fr := &fakeFleetRunner{
		sessions: map[string][]RexSessionInfo{
			"local": {{SessionID: "session:pm-1", Label: "FD-PM-alpha"}},
		},
		views: map[string]rexViewResponse{
			"local/FD-PM-alpha": multiView,
		},
		captures: map[string]string{
			"local/FD-PM-alpha/blk-pm-prs":   "OPEN PULL REQUESTS (2)\n",
			"local/FD-PM-alpha/blk-repo-prs": "OPEN PULL REQUESTS (1)\n",
		},
	}

	report := DiscoverFleet(FleetOptions{
		Project:   "alpha",
		LocalOnly: true,
		Runner:    fr,
		StateDir:  stateDir,
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	})
	if len(report.Sessions) != 2 {
		t.Fatalf("expected 2 discovered fleet members (PM + repo tab), got %d: %+v", len(report.Sessions), report.Sessions)
	}

	var sawPM, sawRepo bool
	for _, s := range report.Sessions {
		if s.Session == "FD-PM-alpha" && s.Role == "pm" && s.OpenPRs == 2 {
			sawPM = true
		}
		if s.Session == "FD-phasorlock" && s.ParentSession == "FD-PM-alpha" && s.WindowID == "window:repo-1" && s.OpenPRs == 1 {
			sawRepo = true
		}
	}
	if !sawPM || !sawRepo {
		t.Fatalf("unexpected discovered sessions: %+v", report.Sessions)
	}

	// FleetSend --direct should route to ParentSession and OrchestratorBlockID.
	if err := FleetSend(FleetSendOptions{
		Project:  "alpha",
		Host:     "local",
		Session:  "FD-phasorlock",
		Message:  "wake up",
		Direct:   true,
		Runner:   fr,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend --direct failed: %v", err)
	}
	if len(fr.sent) != 1 || fr.sent[0].session != "FD-PM-alpha" || fr.sent[0].block != "blk-repo-orch" {
		t.Fatalf("unexpected direct send target: %+v", fr.sent)
	}

	// RunReset on FD-phasorlock must target FD-PM-alpha and only window:repo-1's block, preserving YOLO.
	var spawnedArgs []string
	var closedSession, closedBlock string
	resetRunner := &fakeMultiResetRunner{
		blocks: []RexBlockInfo{
			{BlockID: "blk-pm-orch", Label: "orchestrator", WindowID: "window:pm"},
			{BlockID: "blk-repo-orch", Label: "orchestrator", WindowID: "window:repo-1"},
		},
		onSpawn: func(args []string) { spawnedArgs = args },
		onClose: func(sess, bid string) { closedSession, closedBlock = sess, bid },
	}
	if err := RunReset(ResetOptions{
		Session:      "FD-phasorlock",
		Block:        "orchestrator",
		StateDir:     stateDir,
		HomeDir:      t.TempDir(),
		Runner:       resetRunner,
		SkipBriefing: true,
		SkipReap:     true,
		Getenv:       func(string) string { return "" },
	}); err != nil {
		t.Fatalf("RunReset failed: %v", err)
	}
	if closedSession != "FD-PM-alpha" || closedBlock != "blk-repo-orch" {
		t.Fatalf("RunReset closed (%q, %q), want (FD-PM-alpha, blk-repo-orch)", closedSession, closedBlock)
	}
	joined := strings.Join(spawnedArgs, " ")
	if !strings.Contains(joined, "-s FD-PM-alpha -b blk-repo-orch") || !strings.Contains(joined, "FLIGHTDECK_YOLO=1") {
		t.Fatalf("unexpected reset spawn args: %s", joined)
	}

	// RunClipDrawer on FD-phasorlock must target FD-PM-alpha and window:repo-1.
	var clipSess, clipMethod string
	var clipPayload map[string]any
	msg, err := RunClipDrawer(ClipOptions{
		Session:  "FD-phasorlock",
		Action:   ClipDrawer,
		Workdir:  repoDir,
		StateDir: t.TempDir(),
		MetaDir:  stateDir,
		Getenv:   func(string) string { return "" },
		Runner: func(session, method string, payload []byte) ([]byte, error) {
			clipSess = session
			clipMethod = method
			if method == "session.view" {
				return rawView, nil
			}
			_ = json.Unmarshal(payload, &clipPayload)
			return []byte(`{"layer_id":"layer:clip-1","block_ids":["b-clip"],"revision":5}`), nil
		},
	})
	if err != nil {
		t.Fatalf("RunClipDrawer failed: %v", err)
	}
	if !strings.Contains(msg, "layer:clip-1") || clipSess != "FD-PM-alpha" || clipMethod != "session.new_layer" {
		t.Fatalf("unexpected RunClipDrawer result: msg=%q sess=%q method=%q", msg, clipSess, clipMethod)
	}
	if clipPayload["window_id"] != "window:repo-1" {
		t.Fatalf("expected clip drawer on window:repo-1, got %v", clipPayload["window_id"])
	}
}

type fakeMultiResetRunner struct {
	blocks  []RexBlockInfo
	onSpawn func([]string)
	onClose func(string, string)
}

func (f *fakeMultiResetRunner) ListBlocks(session string) ([]RexBlockInfo, error) {
	return f.blocks, nil
}

func (f *fakeMultiResetRunner) SpawnBlock(args []string) error {
	if f.onSpawn != nil {
		f.onSpawn(args)
	}
	return nil
}

func (f *fakeMultiResetRunner) CloseBlock(session, blockID string) error {
	if f.onClose != nil {
		f.onClose(session, blockID)
	}
	return nil
}

func TestRunPromote_LegacyFDPMFallbackAndWorkdirFallback(t *testing.T) {
	stateDir := t.TempDir()
	homeDir := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "legacyapp")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &fakeUpRunner{
		sessions: []RexSessionInfo{
			{SessionID: "session:fd-pm", Label: "FD-PM-alpha"},
			{SessionID: "session:fd-src", Label: "FD-legacyapp"},
		},
		views: map[string]rexViewResponse{
			"FD-PM-alpha": {
				SessionID:      "session:fd-pm",
				ActiveWindowID: "window:pm",
				Windows: []struct {
					WindowID       string `json:"window_id"`
					Label          string `json:"label"`
					FocusedBlockID string `json:"focused_block_id"`
					Layers         []struct {
						LayerID string     `json:"layer_id"`
						Kind    string     `json:"kind"`
						State   string     `json:"state"`
						Bounds  [4]float64 `json:"bounds"`
						Blocks  []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						} `json:"blocks"`
					} `json:"layers"`
				}{
					{WindowID: "window:pm", Label: "FD-PM-alpha"},
				},
			},
			"FD-legacyapp": {
				SessionID:      "session:fd-src",
				ActiveWindowID: "window:src-1",
				Windows: []struct {
					WindowID       string `json:"window_id"`
					Label          string `json:"label"`
					FocusedBlockID string `json:"focused_block_id"`
					Layers         []struct {
						LayerID string     `json:"layer_id"`
						Kind    string     `json:"kind"`
						State   string     `json:"state"`
						Bounds  [4]float64 `json:"bounds"`
						Blocks  []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						} `json:"blocks"`
					} `json:"layers"`
				}{
					{
						WindowID: "window:src-1",
						Label:    "FD-legacyapp",
						Layers: []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						}{
							{
								Kind: "main",
								Blocks: []struct {
									BlockID string `json:"block_id"`
									Label   string `json:"label"`
								}{
									{BlockID: "blk:orch", Label: "orchestrator"},
								},
							},
						},
					},
				},
			},
		},
	}

	// Empty Session + empty FLIGHTDECK_SESSION should discover live FD-legacyapp from workdir,
	// and target existing live FD-PM-alpha without spawning a duplicate BS-PM-alpha.
	msg, err := RunPromote(PromoteOptions{
		Project:  "alpha",
		Workdir:  repoDir,
		StateDir: stateDir,
		HomeDir:  homeDir,
		SelfBin:  "bsq",
		Runner:   runner,
		Getenv:   func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunPromote fallback failed: %v", err)
	}
	if !strings.Contains(msg, `Promoted "FD-legacyapp" into PM session "FD-PM-alpha" as tab "legacyapp"`) {
		t.Fatalf("unexpected promote message: %q", msg)
	}
	for _, call := range runner.calls {
		if call.Method == "session.create" {
			t.Fatalf("expected no session.create when FD-PM-alpha is already live, got %+v", runner.calls)
		}
	}

	// BS-PM-* must also be rejected as a source session.
	if _, err := RunPromote(PromoteOptions{Project: "alpha", Session: "BS-PM-alpha", StateDir: stateDir, Runner: runner}); err == nil {
		t.Fatal("expected error for BS-PM-* source session")
	}
}
