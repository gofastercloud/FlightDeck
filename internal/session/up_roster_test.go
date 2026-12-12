package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type rosterFakeUpRunner struct {
	sessions       []bsq.RexSessionInfo
	views          map[string]bsq.RexViewResponse
	viewErr        error
	apiCalls       []rosterAPICall
	createdWindows []RexNewWindowRequest
}

type rosterAPICall struct {
	Session string
	Method  string
	Payload string
}

func (f *rosterFakeUpRunner) ListSessions() ([]bsq.RexSessionInfo, error) {
	return f.sessions, nil
}

func (f *rosterFakeUpRunner) SessionView(session string) (bsq.RexViewResponse, error) {
	if f.viewErr != nil {
		return bsq.RexViewResponse{}, f.viewErr
	}
	if v, ok := f.views[session]; ok {
		return v, nil
	}
	return bsq.RexViewResponse{}, fmt.Errorf("session %q not found", session)
}

func (f *rosterFakeUpRunner) APICall(session, method string, payload []byte) ([]byte, error) {
	f.apiCalls = append(f.apiCalls, rosterAPICall{
		Session: session,
		Method:  method,
		Payload: string(payload),
	})
	switch method {
	case "session.create":
		return json.Marshal(map[string]string{"session_id": "sess-pm-1"})
	case "session.new_window":
		var req RexNewWindowRequest
		if err := json.Unmarshal(payload, &req); err == nil {
			f.createdWindows = append(f.createdWindows, req)
		}
		return json.Marshal(map[string]string{"window_id": fmt.Sprintf("win-%d", len(f.createdWindows)+1)})
	case "session.focus_window":
		return []byte(`{"ok":true}`), nil
	default:
		return []byte(`{}`), nil
	}
}

func (f *rosterFakeUpRunner) KillSession(session string) error {
	return nil
}

type rosterFakeResetRunner struct {
	blocksByWindow map[string][]RexBlockInfo
	closed         []string
	spawned        []string
}

func (f *rosterFakeResetRunner) ListBlocks(session string) ([]RexBlockInfo, error) {
	var all []RexBlockInfo
	for _, blks := range f.blocksByWindow {
		all = append(all, blks...)
	}
	return all, nil
}

func (f *rosterFakeResetRunner) ListWindowBlocks(session, window string) ([]RexBlockInfo, error) {
	return f.blocksByWindow[window], nil
}

func (f *rosterFakeResetRunner) SpawnBlock(args []string) error {
	f.spawned = append(f.spawned, strings.Join(args, " "))
	return nil
}

func (f *rosterFakeResetRunner) CloseBlock(session, blockID string) error {
	f.closed = append(f.closed, blockID)
	return nil
}

func writeTestProjectEnv(t *testing.T, homeDir, project, content string) string {
	t.Helper()
	path := ProjectTeamEnvPath(project, homeDir, func(string) string { return "" })
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir project env dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write project env %s: %v", path, err)
	}
	return path
}

func TestRunUp_FreshPMWithMultiRoleRoster(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	stateDir := t.TempDir()
	appDir := filepath.Join(t.TempDir(), "app")
	apiDir := filepath.Join(t.TempDir(), "api")
	for _, d := range []string{appDir, apiDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	writeTestProjectEnv(t, homeDir, "alpha", strings.Join([]string{
		"BSQ_TEAM_1='name=app dir=" + appDir + " mode=always_on cto_model=custom-cto'",
		"BSQ_TEAM_2='name=api dir=" + apiDir + " mode=always_on'",
		"BSQ_TEAM_3='name=architect dir=" + appDir + " acorn=software-architect mode=on_demand'",
		"BSQ_TEAM_4='name=security dir=" + appDir + " acorn=threat-model mode=on_demand'",
	}, "\n")+"\n")

	runner := &rosterFakeUpRunner{}
	var out bytes.Buffer
	err := RunUp(UpOptions{
		PM:            true,
		Force:         true,
		Project:       "alpha",
		Workdir:       appDir,
		StateDir:      stateDir,
		HomeDir:       homeDir,
		Backend:       bsq.BackendAgy,
		BinaryVersion: "v1.2.3",
		Runner:        runner,
		LookPath:      lookPathFor("rex", "agy"),
		Stdout:        &out,
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunUp fresh PM: %v", err)
	}

	// Only always_on members should be auto-created in roster order; on_demand specialists are excluded.
	var gotWindows []string
	for _, w := range runner.createdWindows {
		gotWindows = append(gotWindows, w.WindowLabel)
	}
	wantWindows := []string{"app", "api"}
	if !slices.Equal(gotWindows, wantWindows) {
		t.Fatalf("created windows = %v, want %v", gotWindows, wantWindows)
	}

	// Verify SessionMeta recorded BinaryVersion and per-tab overrides.
	metaMap := bsq.ReadSessionMetaDir(stateDir)
	pmMeta, ok := metaMap["BS-PM-alpha"]
	if !ok || pmMeta.BinaryVersion != "v1.2.3" || pmMeta.Role != "pm" {
		t.Fatalf("unexpected PM SessionMeta: %+v (ok=%v)", pmMeta, ok)
	}
	appMeta, ok := metaMap["BS-app"]
	if !ok || appMeta.ParentSession != "BS-PM-alpha" || appMeta.CtoModel != "custom-cto" || appMeta.BinaryVersion != "v1.2.3" {
		t.Fatalf("unexpected app tab SessionMeta: %+v (ok=%v)", appMeta, ok)
	}
}

func TestRunUp_IdempotentLivePMReconcileAndRefresh(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	stateDir := t.TempDir()
	appDir := filepath.Join(t.TempDir(), "app")
	apiDir := filepath.Join(t.TempDir(), "api")
	for _, d := range []string{appDir, apiDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	writeTestProjectEnv(t, homeDir, "alpha", strings.Join([]string{
		"BSQ_TEAM_1='name=app dir=" + appDir + " mode=always_on'",
		"BSQ_TEAM_2='name=api dir=" + apiDir + " mode=always_on'",
		"BSQ_TEAM_3='name=docs dir=" + appDir + " acorn=press mode=on_demand'",
	}, "\n")+"\n")

	// Seed SessionMeta with an older BinaryVersion so version mismatch triggers safe refresh.
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:       "BS-PM-alpha",
		Project:       "alpha",
		Role:          "pm",
		Workspace:     appDir,
		Backend:       "agy",
		BinaryVersion: "v1.0.0",
	}); err != nil {
		t.Fatalf("write PM meta: %v", err)
	}
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:       "BS-app",
		ParentSession: "BS-PM-alpha",
		WindowID:      "win-app",
		WindowName:    "app",
		Project:       "alpha",
		Role:          "orchestrator",
		Workspace:     appDir,
		Backend:       "agy",
	}); err != nil {
		t.Fatalf("write app meta: %v", err)
	}

	runner := &rosterFakeUpRunner{
		sessions: []bsq.RexSessionInfo{{SessionID: "sess-pm-1", Label: "BS-PM-alpha"}},
		views: map[string]bsq.RexViewResponse{
			"BS-PM-alpha": mustMarshalRosterView(t, "sess-pm-1", []rosterTestWindow{
				{
					WindowID: "win-pm",
					Label:    "BS-PM-alpha",
					Blocks: map[string]string{
						"blk-pm-orch":   "orchestrator",
						"blk-pm-fleet":  "fleet",
						"blk-pm-prs":    "prs",
						"blk-pm-issues": "issues",
					},
				},
				{
					WindowID: "win-app",
					Label:    "app",
					Blocks: map[string]string{
						"blk-app-orch":   "orchestrator",
						"blk-app-agents": "agents",
						"blk-app-prs":    "prs",
						"blk-app-tests":  "tests",
					},
				},
			}),
		},
	}

	resetRunner := &rosterFakeResetRunner{
		blocksByWindow: map[string][]RexBlockInfo{
			"win-pm": {
				{BlockID: "blk-pm-orch", Label: "orchestrator", WindowID: "win-pm"},
				{BlockID: "blk-pm-fleet", Label: "fleet", WindowID: "win-pm"},
				{BlockID: "blk-pm-prs", Label: "prs", WindowID: "win-pm"},
				{BlockID: "blk-pm-issues", Label: "issues", WindowID: "win-pm"},
			},
			"win-app": {
				{BlockID: "blk-app-orch", Label: "orchestrator", WindowID: "win-app"},
				{BlockID: "blk-app-agents", Label: "agents", WindowID: "win-app"},
				{BlockID: "blk-app-prs", Label: "prs", WindowID: "win-app"},
				{BlockID: "blk-app-tests", Label: "tests", WindowID: "win-app"},
			},
		},
	}

	var out bytes.Buffer
	err := RunUp(UpOptions{
		PM:            true,
		Force:         true,
		Project:       "alpha",
		Workdir:       appDir,
		StateDir:      stateDir,
		HomeDir:       homeDir,
		Backend:       bsq.BackendAgy,
		BinaryVersion: "v1.1.0",
		Runner:        runner,
		ResetRunner:   resetRunner,
		LookPath:      lookPathFor("rex", "agy"),
		Stdout:        &out,
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunUp live PM reconcile: %v", err)
	}

	// Only missing always_on tab ("api") should be created; "app" is kept, "docs" (on_demand) is skipped.
	if len(runner.createdWindows) != 1 || runner.createdWindows[0].WindowLabel != "api" {
		t.Fatalf("created windows = %+v, want only api", runner.createdWindows)
	}
	if !strings.Contains(out.String(), "1 tab(s) kept, 1 tab(s) restored") {
		t.Fatalf("expected reconciliation summary in stdout, got %q", out.String())
	}

	// Version mismatch must bounce ONLY non-agent TUI panes, NEVER orchestrator!
	for _, closedID := range resetRunner.closed {
		if strings.Contains(closedID, "orch") {
			t.Fatalf("HARD SAFETY VIOLATION: orchestrator pane %q was closed during refresh", closedID)
		}
	}
	wantClosed := []string{"blk-pm-fleet", "blk-pm-issues", "blk-pm-prs", "blk-app-agents", "blk-app-prs", "blk-app-tests"}
	if !slices.Equal(resetRunner.closed, wantClosed) {
		t.Fatalf("closed panes = %v, want %v", resetRunner.closed, wantClosed)
	}

	// BinaryVersion must be updated to v1.1.0 after refresh.
	updatedMeta := bsq.ReadSessionMetaDir(stateDir)["BS-PM-alpha"]
	if updatedMeta.BinaryVersion != "v1.1.0" {
		t.Fatalf("BinaryVersion = %q, want v1.1.0", updatedMeta.BinaryVersion)
	}
}

func TestRunUp_MemberSummon(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	stateDir := t.TempDir()
	appDir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("mkdir appDir: %v", err)
	}

	writeTestProjectEnv(t, homeDir, "alpha", strings.Join([]string{
		"BSQ_TEAM_1='name=app dir=" + appDir + " mode=always_on'",
		"BSQ_TEAM_2='name=architect dir=" + appDir + " acorn=software-architect mode=on_demand'",
	}, "\n")+"\n")

	t.Run("unknown member fails fast without mutating Rex", func(t *testing.T) {
		runner := &rosterFakeUpRunner{}
		err := RunUp(UpOptions{
			PM:       true,
			Force:    true,
			Project:  "alpha",
			Member:   "nonexistent",
			Workdir:  appDir,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Backend:  bsq.BackendAgy,
			Runner:   runner,
			LookPath: lookPathFor("rex", "agy"),
			Getenv:   func(string) string { return "" },
		})
		if err == nil || !strings.Contains(err.Error(), "unknown team member") {
			t.Fatalf("got err=%v, want unknown team member error", err)
		}
		if len(runner.apiCalls) != 0 {
			t.Fatalf("expected 0 Rex API calls on invalid member, got %+v", runner.apiCalls)
		}
	})

	t.Run("fresh PM with --member creates Tab 1 PM and requested member tab", func(t *testing.T) {
		runner := &rosterFakeUpRunner{}
		var out bytes.Buffer
		err := RunUp(UpOptions{
			PM:       true,
			Force:    true,
			Project:  "alpha",
			Member:   "architect",
			Workdir:  appDir,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Backend:  bsq.BackendAgy,
			Runner:   runner,
			LookPath: lookPathFor("rex", "agy"),
			Stdout:   &out,
			Getenv:   func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp fresh --member: %v", err)
		}
		if len(runner.createdWindows) != 1 || runner.createdWindows[0].WindowLabel != "architect" {
			t.Fatalf("created windows = %+v, want only architect", runner.createdWindows)
		}
	})

	t.Run("live PM with already-live --member focuses without duplicating", func(t *testing.T) {
		runner := &rosterFakeUpRunner{
			sessions: []bsq.RexSessionInfo{{SessionID: "sess-pm-1", Label: "BS-PM-alpha"}},
			views: map[string]bsq.RexViewResponse{
				"BS-PM-alpha": mustMarshalRosterView(t, "sess-pm-1", []rosterTestWindow{
					{WindowID: "win-pm", Label: "BS-PM-alpha"},
					{WindowID: "win-arch", Label: "architect"},
				}),
			},
		}
		var out bytes.Buffer
		err := RunUp(UpOptions{
			PM:       true,
			Force:    true,
			Project:  "alpha",
			Member:   "architect",
			Workdir:  appDir,
			StateDir: stateDir,
			HomeDir:  homeDir,
			Backend:  bsq.BackendAgy,
			Runner:   runner,
			LookPath: lookPathFor("rex", "agy"),
			Stdout:   &out,
			Getenv:   func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("RunUp live already-live --member: %v", err)
		}
		if len(runner.createdWindows) != 0 {
			t.Fatalf("expected 0 new windows when member already live, got %+v", runner.createdWindows)
		}
		foundFocus := false
		for _, c := range runner.apiCalls {
			if c.Method == "session.focus_window" && strings.Contains(c.Payload, "win-arch") {
				foundFocus = true
			}
		}
		if !foundFocus {
			t.Fatalf("expected session.focus_window on win-arch, got %+v", runner.apiCalls)
		}
	})
}

func TestRunUp_StandaloneRefreshAndProjectEnvFallback(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	stateDir := t.TempDir()
	workDir := filepath.Join(t.TempDir(), "solo-repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	writeTestProjectEnv(t, homeDir, "alpha", strings.Join([]string{
		"BSQ_COS_MODEL=proj-cos",
		"BSQ_CTO_MODEL=proj-cto",
		"BSQ_WORKER_MODEL=proj-worker",
		"BSQ_MERGE_POLICY=ci-green",
		"BSQ_BACKEND=claude",
	}, "\n")+"\n")

	// Verify project env defaults apply beneath explicit flags and repo-local bsq.env.
	if err := os.WriteFile(filepath.Join(workDir, "bsq.env"), []byte("BSQ_COS_MODEL=repo-cos\n"), 0o600); err != nil {
		t.Fatalf("write bsq.env: %v", err)
	}
	applied := applyProjectEnvDefaults(UpOptions{
		Project: "alpha",
		HomeDir: homeDir,
	}, workDir, func(string) string { return "" })
	if applied.CosModel != "repo-cos" || applied.CtoModel != "proj-cto" || applied.WorkerModel != "proj-worker" {
		t.Fatalf("unexpected model precedence: %+v", applied)
	}
	if applied.MergePolicy != bsq.MergePolicyCIGreen || applied.Backend != bsq.BackendClaude {
		t.Fatalf("unexpected policy/backend fallback: %+v", applied)
	}

	// Standalone --refresh bounces only agents/prs/tests, never orchestrator.
	runner := &rosterFakeUpRunner{
		sessions: []bsq.RexSessionInfo{{SessionID: "sess-solo", Label: "BS-solo-repo"}},
		views: map[string]bsq.RexViewResponse{
			"BS-solo-repo": mustMarshalRosterView(t, "sess-solo", []rosterTestWindow{{
				WindowID: "win-1",
				Label:    "BS-solo-repo",
				Blocks: map[string]string{
					"blk-orch":   "orchestrator",
					"blk-agents": "agents",
					"blk-prs":    "prs",
					"blk-tests":  "tests",
				},
			}}),
		},
	}
	resetRunner := &rosterFakeResetRunner{
		blocksByWindow: map[string][]RexBlockInfo{
			"win-1": {
				{BlockID: "blk-orch", Label: "orchestrator", WindowID: "win-1"},
				{BlockID: "blk-agents", Label: "agents", WindowID: "win-1"},
				{BlockID: "blk-prs", Label: "prs", WindowID: "win-1"},
				{BlockID: "blk-tests", Label: "tests", WindowID: "win-1"},
			},
		},
	}
	var out bytes.Buffer
	err := RunUp(UpOptions{
		PM:            false,
		Standalone:    true,
		Refresh:       true,
		Workdir:       workDir,
		StateDir:      stateDir,
		HomeDir:       homeDir,
		Backend:       bsq.BackendAgy,
		BinaryVersion: "v1.2.0",
		Runner:        runner,
		ResetRunner:   resetRunner,
		LookPath:      lookPathFor("rex", "agy"),
		Stdout:        &out,
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("RunUp standalone --refresh: %v", err)
	}
	wantClosed := []string{"blk-agents", "blk-prs", "blk-tests"}
	if !slices.Equal(resetRunner.closed, wantClosed) {
		t.Fatalf("closed panes = %v, want %v", resetRunner.closed, wantClosed)
	}
	meta := bsq.ReadSessionMetaDir(stateDir)["BS-solo-repo"]
	if meta.BinaryVersion != "v1.2.0" {
		t.Fatalf("BinaryVersion = %q, want v1.2.0", meta.BinaryVersion)
	}
}

type rosterTestWindow struct {
	WindowID string
	Label    string
	Blocks   map[string]string
}

func mustMarshalRosterView(t *testing.T, sessionID string, windows []rosterTestWindow) bsq.RexViewResponse {
	t.Helper()
	type wireBlock struct {
		BlockID string `json:"block_id"`
		Label   string `json:"label"`
	}
	type wireLayer struct {
		Blocks []wireBlock `json:"blocks"`
	}
	type wireWindow struct {
		WindowID string      `json:"window_id"`
		Label    string      `json:"label"`
		Layers   []wireLayer `json:"layers"`
	}
	type wireView struct {
		SessionID string       `json:"session_id"`
		Windows   []wireWindow `json:"windows"`
	}
	w := wireView{SessionID: sessionID}
	for _, win := range windows {
		var blocks []wireBlock
		for id, lbl := range win.Blocks {
			blocks = append(blocks, wireBlock{BlockID: id, Label: lbl})
		}
		slices.SortFunc(blocks, func(a, b wireBlock) int {
			return strings.Compare(a.BlockID, b.BlockID)
		})
		w.Windows = append(w.Windows, wireWindow{
			WindowID: win.WindowID,
			Label:    win.Label,
			Layers:   []wireLayer{{Blocks: blocks}},
		})
	}
	data, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	var out bsq.RexViewResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal view: %v", err)
	}
	return out
}

func TestRunUp_MemberAcornModelPrecedence(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	stateDir := t.TempDir()
	pmDir := filepath.Join(t.TempDir(), "pm-root")
	secDir := filepath.Join(t.TempDir(), "sec-repo")
	archDir := filepath.Join(t.TempDir(), "arch-repo")
	for _, d := range []string{pmDir, secDir, archDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// sec has acorn=threat-model (no worker_model override) -> should get Neon worker, NOT global hydrogen!
	// arch has acorn=software-architect AND worker_model=roster-worker -> roster beats acorn!
	writeTestProjectEnv(t, homeDir, "alpha", strings.Join([]string{
		"BSQ_TEAM_1='name=sec dir=" + secDir + " mode=on_demand acorn=threat-model'",
		"BSQ_TEAM_2='name=arch dir=" + archDir + " mode=on_demand acorn=software-architect worker_model=roster-worker'",
	}, "\n")+"\n")

	globalEnv := func(k string) string {
		if k == "BSQ_WORKER_MODEL" {
			return "gemini-4-hydrogen-medium"
		}
		return ""
	}

	runner := &rosterFakeUpRunner{
		sessions: []bsq.RexSessionInfo{{SessionID: "sess-pm-1", Label: "BS-PM-alpha"}},
		views: map[string]bsq.RexViewResponse{
			"BS-PM-alpha": mustMarshalRosterView(t, "sess-pm-1", []rosterTestWindow{{
				WindowID: "win-pm",
				Label:    "pm",
				Blocks:   map[string]string{"blk-pm": "orchestrator"},
			}}),
		},
	}

	// 1. Summon sec: Acorn models.worker beats global BSQ_WORKER_MODEL.
	if err := RunUp(UpOptions{
		PM:       true,
		Project:  "alpha",
		Member:   "sec",
		Workdir:  pmDir,
		Backend:  bsq.BackendAgy,
		HomeDir:  homeDir,
		StateDir: stateDir,
		Runner:   runner,
		LookPath: func(string) (string, error) { return "/usr/bin/true", nil },
		Getenv:   globalEnv,
		Stdout:   &strings.Builder{},
		Stderr:   &strings.Builder{},
		InstallBackend: func(string, bsq.Backend) error {
			return nil
		},
	}); err != nil {
		t.Fatalf("RunUp(--member sec): %v", err)
	}
	secMeta, ok := bsq.ReadSessionMetaDir(stateDir)["BS-sec"]
	if !ok || secMeta.WorkerModel != "gemini-4-neon-medium" {
		t.Fatalf("sec meta WorkerModel = %q (ok=%v), want gemini-4-neon-medium", secMeta.WorkerModel, ok)
	}

	// 2. Summon arch: roster worker_model beats Acorn models.worker.
	if err := RunUp(UpOptions{
		PM:       true,
		Project:  "alpha",
		Member:   "arch",
		Workdir:  pmDir,
		Backend:  bsq.BackendAgy,
		HomeDir:  homeDir,
		StateDir: stateDir,
		Runner:   runner,
		LookPath: func(string) (string, error) { return "/usr/bin/true", nil },
		Getenv:   globalEnv,
		Stdout:   &strings.Builder{},
		Stderr:   &strings.Builder{},
		InstallBackend: func(string, bsq.Backend) error {
			return nil
		},
	}); err != nil {
		t.Fatalf("RunUp(--member arch): %v", err)
	}
	archMeta, ok := bsq.ReadSessionMetaDir(stateDir)["BS-arch"]
	if !ok || archMeta.WorkerModel != "roster-worker" {
		t.Fatalf("arch meta WorkerModel = %q (ok=%v), want roster-worker", archMeta.WorkerModel, ok)
	}

	// 3. Explicit CLI WorkerModel beats roster and Acorn.
	if err := RunUp(UpOptions{
		PM:          true,
		Project:     "alpha",
		Member:      "arch",
		Workdir:     pmDir,
		WorkerModel: "cli-worker",
		Backend:     bsq.BackendAgy,
		HomeDir:     homeDir,
		StateDir:    stateDir,
		Runner:      runner,
		LookPath:    func(string) (string, error) { return "/usr/bin/true", nil },
		Getenv:      globalEnv,
		Stdout:      &strings.Builder{},
		Stderr:      &strings.Builder{},
		InstallBackend: func(string, bsq.Backend) error {
			return nil
		},
	}); err != nil {
		t.Fatalf("RunUp(--member arch --worker-model cli-worker): %v", err)
	}
	cliMeta, ok := bsq.ReadSessionMetaDir(stateDir)["BS-arch"]
	if !ok || cliMeta.WorkerModel != "cli-worker" {
		t.Fatalf("arch cli meta WorkerModel = %q (ok=%v), want cli-worker", cliMeta.WorkerModel, ok)
	}
}
