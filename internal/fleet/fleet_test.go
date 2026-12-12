package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
)

func TestResolveProject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envFile := filepath.Join(dir, "bsq.env")
	if err := os.WriteFile(envFile, []byte("BSQ_PROJECT=from-dotenv\n"), 0o644); err != nil {
		t.Fatalf("write bsq.env: %v", err)
	}

	// Explicit overrides env and bsq.env.
	got, err := bsq.ResolveProject("explicit-proj_1.0", dir, func(k string) string {
		if k == "BSQ_PROJECT" {
			return "from-env"
		}
		return ""
	})
	if err != nil || got != "explicit-proj_1.0" {
		t.Fatalf("ResolveProject explicit = (%q, %v), want (explicit-proj_1.0, nil)", got, err)
	}

	// Env overrides bsq.env.
	got, err = bsq.ResolveProject("", dir, func(k string) string {
		if k == "BSQ_PROJECT" {
			return "from-env"
		}
		return ""
	})
	if err != nil || got != "from-env" {
		t.Fatalf("ResolveProject env = (%q, %v), want (from-env, nil)", got, err)
	}

	// Falls back to bsq.env.
	got, err = bsq.ResolveProject("", dir, func(string) string { return "" })
	if err != nil || got != "from-dotenv" {
		t.Fatalf("ResolveProject dotenv = (%q, %v), want (from-dotenv, nil)", got, err)
	}

	// Empty everywhere returns ("", nil).
	got, err = bsq.ResolveProject("", t.TempDir(), func(string) string { return "" })
	if err != nil || got != "" {
		t.Fatalf("ResolveProject empty = (%q, %v), want (\"\", nil)", got, err)
	}

	// Invalid characters rejected.
	for _, bad := range []string{"my project", "org/repo", "bad;name", "../escape"} {
		if _, err := bsq.ResolveProject(bad, dir, func(string) string { return "" }); err == nil {
			t.Errorf("ResolveProject(%q) expected error, got nil", bad)
		}
	}
}

func TestSessionMetaRoundTrip(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)

	wantDir := filepath.Join(stateHome, "bsq", "sessions")
	if got := bsq.SessionMetaDir(); got != wantDir {
		t.Fatalf("SessionMetaDir() = %q, want %q", got, wantDir)
	}

	meta := bsq.SessionMeta{
		Session:     "BS-FlightDeck",
		Project:     "FlightDeck",
		Role:        "orchestrator",
		Workspace:   "/tmp/FlightDeck",
		Repos:       []string{"gofastercloud/bordersquirrel"},
		Backend:     "agy",
		Yolo:        true,
		CosModel:    "gemini-4-neon-high",
		CtoModel:    "gemini-4-neon-high",
		WorkerModel: "gemini-4-hydrogen-medium",
		MergePolicy: "auto",
		UpdatedAt:   time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC),
	}
	if err := bsq.WriteSessionMeta(meta); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}

	// Malformed file should be ignored gracefully.
	if err := os.WriteFile(filepath.Join(wantDir, "broken.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write broken.json: %v", err)
	}

	loaded := bsq.ReadSessionMetaDir(wantDir)
	if len(loaded) != 1 {
		t.Fatalf("ReadSessionMetaDir len = %d, want 1", len(loaded))
	}
	got, ok := loaded["BS-FlightDeck"]
	if !ok {
		t.Fatalf("BS-FlightDeck missing from bsq.ReadSessionMetaDir")
	}
	if got.Project != "FlightDeck" || got.Role != "orchestrator" || got.Workspace != "/tmp/FlightDeck" || got.Backend != "agy" ||
		!got.Yolo || got.CosModel != "gemini-4-neon-high" || got.CtoModel != "gemini-4-neon-high" ||
		got.WorkerModel != "gemini-4-hydrogen-medium" || got.MergePolicy != "auto" {
		t.Fatalf("unexpected loaded SessionMeta: %+v", got)
	}

	// Reject path traversal in session name.
	if err := bsq.WriteSessionMeta(bsq.SessionMeta{Session: "../bad"}); err == nil {
		t.Fatal("expected error for invalid session name with slash")
	}
}

type fakeFleetRunner struct {
	mu          sync.Mutex
	hosts       []string
	hostsErr    error
	sessions    map[string][]bsq.RexSessionInfo
	sessionErr  map[string]error
	views       map[string]bsq.RexViewResponse
	blockMethod map[string][]byte
	captures    map[string]string
	remoteMeta  map[string]map[string]bsq.SessionMeta
	sent        []fakeSentMessage
	ingested    []bsq.FleetBoardMessage
	ingestErr   error
	ingestFn    func(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error)
}

type fakeSentMessage struct {
	host    string
	session string
	block   string
	message string
}

func (f *fakeFleetRunner) ListHosts() ([]string, error) {
	return f.hosts, f.hostsErr
}

func (f *fakeFleetRunner) ListSessions(host string) ([]bsq.RexSessionInfo, error) {
	if err := f.sessionErr[host]; err != nil {
		return nil, err
	}
	return f.sessions[host], nil
}

func (f *fakeFleetRunner) SessionView(host, session string) (bsq.RexViewResponse, error) {
	if v, ok := f.views[host+"/"+session]; ok {
		return v, nil
	}
	return bsq.RexViewResponse{}, errors.New("not found")
}

func (f *fakeFleetRunner) BlockMethod(host, session, blockID, method string) ([]byte, error) {
	key := host + "/" + session + "/" + blockID + "/" + method
	if data, ok := f.blockMethod[key]; ok {
		return data, nil
	}
	return nil, errors.New("not found")
}

func (f *fakeFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := host + "/" + session + "/" + blockLabel
	if out, ok := f.captures[key]; ok {
		return out, nil
	}
	return "", errors.New("not found")
}

func (f *fakeFleetRunner) FetchRemoteMeta(host string) (map[string]bsq.SessionMeta, error) {
	if m, ok := f.remoteMeta[host]; ok {
		return m, nil
	}
	return nil, errors.New("no remote meta")
}

func (f *fakeFleetRunner) SendToBlock(host, session, blockLabel, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, fakeSentMessage{
		host:    host,
		session: session,
		block:   blockLabel,
		message: message,
	})
	return nil
}

func (f *fakeFleetRunner) IngestRemoteBoardMessage(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error) {
	f.ingested = append(f.ingested, msg)
	if f.ingestFn != nil {
		return f.ingestFn(host, session, msg)
	}
	if f.ingestErr != nil {
		return bsq.FleetBoardAck{}, f.ingestErr
	}
	return bsq.FleetBoardAck{
		AckedSeq: msg.Seq,
		MsgID:    msg.MsgID,
		AckedAt:  "2026-12-10T00:00:00Z",
	}, nil
}

func makeTestView(sessionID string, labels map[string]string) bsq.RexViewResponse {
	var blocks []struct {
		BlockID string `json:"block_id"`
		Label   string `json:"label"`
	}
	for lbl, id := range labels {
		blocks = append(blocks, struct {
			BlockID string `json:"block_id"`
			Label   string `json:"label"`
		}{BlockID: id, Label: lbl})
	}
	return bsq.RexViewResponse{
		SessionID: sessionID,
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
				WindowID: "win:1",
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
					{LayerID: "layer:1", Kind: "tiled", Blocks: blocks},
				},
			},
		},
	}
}

func TestDiscoverFleet_LocalRemoteUnreachableAndProjectFilter(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	wsLocal := t.TempDir()

	// Local session metadata for BS-LocalApp (project: Alpha).
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-LocalApp",
		Project:   "Alpha",
		Role:      "orchestrator",
		Workspace: wsLocal,
		Backend:   "agy",
	}); err != nil {
		t.Fatalf("bsq.WriteSessionMetaToDir: %v", err)
	}

	// Create a brain conversation with an active escalation and [status] post for BS-LocalApp.
	convDir := filepath.Join(brainDir, "conv-local-1")
	swarmDir := filepath.Join(convDir, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatalf("mkdir swarm: %v", err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "task.md"), []byte("# Task"), 0o644); err != nil {
		t.Fatalf("write task.md: %v", err)
	}
	boardLines := strings.Join([]string{
		`{"seq":1,"agent":"cto","time":"2026-12-10T08:00:00Z","text":"@coordinator [status]\nepic: alpha-core\nstatus: on_track"}`,
		`{"seq":2,"agent":"cto","time":"2026-12-10T08:01:00Z","text":"@coordinator [escalate] merge-policy: human-approval\nPR #12 ready"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(swarmDir, "board.jsonl"), []byte(boardLines), 0o644); err != nil {
		t.Fatalf("write board.jsonl: %v", err)
	}
	// Scope conversation to wsLocal via trajectory/metadata or swarm/roster? Let's write trajectory metadata with workspace.
	metaDir := filepath.Join(convDir, ".system_generated", "logs")
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "transcript.jsonl"), []byte(`{"role":"user","content":"`+wsLocal+`"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox", "offline-pi"},
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "session:local-1", Label: "BS-LocalApp"},
				{SessionID: "session:non-fd", Label: "scratch"},
			},
			"proxmox": {
				{SessionID: "session:px-1", Label: "BS-RemoteAlpha"},
				{SessionID: "session:px-2", Label: "BS-OtherProj"},
			},
		},
		sessionErr: map[string]error{
			"offline-pi": errors.New("connection timed out"),
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"proxmox": {
				"BS-OtherProj": {Session: "BS-OtherProj", Project: "Beta", Role: "pm"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-LocalApp": makeTestView("session:local-1", map[string]string{
				"orchestrator": "blk:l-orch",
				"agents":       "blk:l-agents",
				"prs":          "blk:l-prs",
				"tests":        "blk:l-tests",
			}),
			"proxmox/BS-RemoteAlpha": makeTestView("session:px-1", map[string]string{
				"orchestrator": "blk:p-orch",
				"agents":       "blk:p-agents",
				"prs":          "blk:p-prs",
				"tests":        "blk:p-tests",
			}),
		},
		blockMethod: map[string][]byte{
			"local/BS-LocalApp/blk:l-tests/program_status": []byte(`{"records":[{"app":"bsq-tests","state":"done","msg":"PASS (1.2s)"}]}`),
			// BS-RemoteAlpha has no SessionMeta, so it falls back to program_resume_records for --project Alpha!
			"proxmox/BS-RemoteAlpha/blk:p-agents/program_resume_records": []byte(`{"records":[{"chosen":true,"cwd":"/srv/alpha","command":["flightdeck","dash","--project","Alpha"]}]}`),
			"proxmox/BS-RemoteAlpha/blk:p-agents/program_status":         []byte(`{"records":[{"app":"flightdeck","state":"working","msg":"2 active, 1 waiting"}]}`),
			"proxmox/BS-RemoteAlpha/blk:p-tests/program_status":          []byte(`{"records":[{"app":"bsq-tests","state":"error","msg":"FAIL pkg/foo"}]}`),
		},
		captures: map[string]string{
			"local/BS-LocalApp/prs":      "OPEN PULL REQUESTS (3)  (Cmd+Click #ID)\n",
			"proxmox/BS-RemoteAlpha/prs": "PRs (1 open)\n",
		},
	}

	// Unfiltered report should include BS-LocalApp, BS-RemoteAlpha, BS-OtherProj, and offline-pi unreachable.
	allReport := DiscoverFleet(FleetOptions{
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	if len(allReport.Sessions) != 3 {
		t.Fatalf("unfiltered sessions = %d, want 3: %+v", len(allReport.Sessions), allReport.Sessions)
	}
	if len(allReport.UnreachableHosts) != 1 || allReport.UnreachableHosts[0].Host != "offline-pi" {
		t.Fatalf("unexpected UnreachableHosts: %+v", allReport.UnreachableHosts)
	}

	// Project-filtered report for Alpha should include only BS-LocalApp and BS-RemoteAlpha.
	alphaReport := DiscoverFleet(FleetOptions{
		Project:   "Alpha",
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	if len(alphaReport.Sessions) != 2 {
		t.Fatalf("Alpha sessions = %d, want 2: %+v", len(alphaReport.Sessions), alphaReport.Sessions)
	}
	localSess := alphaReport.Sessions[0]
	if localSess.Host != "local" || localSess.Session != "BS-LocalApp" {
		t.Fatalf("expected local/BS-LocalApp first, got %+v", localSess)
	}
	if localSess.OpenPRs != 3 || localSess.TestsStatus != "PASS" {
		t.Fatalf("local PRs/Tests = (%d, %q), want (3, PASS)", localSess.OpenPRs, localSess.TestsStatus)
	}

	remoteSess := alphaReport.Sessions[1]
	if remoteSess.Host != "proxmox" || remoteSess.Session != "BS-RemoteAlpha" || remoteSess.Project != "Alpha" {
		t.Fatalf("unexpected remote session: %+v", remoteSess)
	}
	if remoteSess.State != "working" || remoteSess.ActiveWorkers != 2 || remoteSess.WaitingWorkers != 1 || remoteSess.TotalWorkers != 3 {
		t.Fatalf("unexpected remote worker state: %+v", remoteSess)
	}
	if remoteSess.OpenPRs != 1 || remoteSess.TestsStatus != "FAIL" {
		t.Fatalf("remote PRs/Tests = (%d, %q), want (1, FAIL)", remoteSess.OpenPRs, remoteSess.TestsStatus)
	}

	// Verify JSON marshalling works cleanly.
	if _, err := json.Marshal(alphaReport); err != nil {
		t.Fatalf("json.Marshal(FleetReport): %v", err)
	}
}

func TestRenderFleetStatusAndDash(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project:     "FlightDeck",
		GeneratedAt: time.Now().UTC(),
		Sessions: []FleetSession{
			{
				Host:           "local",
				Session:        "BS-FlightDeck",
				Project:        "FlightDeck",
				Role:           "orchestrator",
				State:          "approval_needed",
				ActiveWorkers:  1,
				WaitingWorkers: 2,
				TotalWorkers:   3,
				OpenPRs:        2,
				TestsStatus:    "PASS",
				Escalation:     "cto: PR #30 needs approval",
			},
			{
				Host:         "proxmox",
				Session:      "BS-Worker",
				Project:      "FlightDeck",
				Role:         "pm",
				State:        "working",
				OpenPRs:      -1,
				TestsStatus:  "RUNNING",
				LatestStatus: "epic: fleet\nstatus: on_track",
			},
		},
		UnreachableHosts: []UnreachableHost{
			{Host: "proxmox", Error: `Error: host "proxmox" could not be reached: dial tcp`},
			{Host: "hobby-pi", Error: `Error: host "hobby-pi" could not be reached: timeout`},
			{Host: "companion", Error: `Error: host "companion" could not be reached: ssh failed`},
		},
	}

	plain := RenderFleetStatus(report)
	for _, want := range []string{"HOST", "BS-FlightDeck", "BS-Worker", "▲ APPROVAL NEEDED", "\nOffline (3): companion, hobby-pi, proxmox\n"} {
		if !strings.Contains(plain, want) {
			t.Errorf("RenderFleetStatus missing %q:\n%s", want, plain)
		}
	}
	for _, unwanted := range []string{"Error: host", "Unreachable hosts:"} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("RenderFleetStatus should not contain %q:\n%s", unwanted, plain)
		}
	}

	dashOut := RenderFleetDash(report, 120)
	for _, want := range []string{"FLEET", "FlightDeck", "▲ APPROVAL NEEDED", "proxmox", "\n\033[2mOffline (3): companion, hobby-pi, proxmox\033[0m\n"} {
		if !strings.Contains(dashOut, want) {
			t.Errorf("RenderFleetDash missing %q:\n%s", want, dashOut)
		}
	}
	for _, unwanted := range []string{"Error: host", "Unreachable hosts:"} {
		if strings.Contains(dashOut, unwanted) {
			t.Errorf("RenderFleetDash should not contain %q:\n%s", unwanted, dashOut)
		}
	}
}

func TestParseRexHostsList(t *testing.T) {
	t.Parallel()
	payload := []byte(`{
		"hosts": [
			{"host": {"id": "h1", "label": "proxmox", "endpoints": ["ssh://proxmox"]}, "from": "home", "held": false},
			{"host": {"id": "h2", "label": "hobby-pi", "endpoints": ["wss://pi.local:8090"]}, "from": "home", "held": false},
			{"host": {"id": "h3", "label": "companion", "endpoints": ["https://companion.local"]}, "from": "home", "held": false},
			{"host": {"id": "h4", "label": "hobby-pi", "endpoints": ["ssh://pi-dup"]}, "from": "work", "held": false},
			{"host": {"id": "h5", "label": "held-host", "endpoints": ["ssh://held"]}, "from": "home", "held": true},
			{"host": {"id": "h6", "label": "no-endpoints", "endpoints": []}, "from": "home", "held": false},
			{"host": {"id": "h7", "label": "blank-endpoints", "endpoints": ["  "]}, "from": "home", "held": false},
			{"host": {"id": "h8", "label": "  ", "endpoints": ["ssh://unnamed"]}, "from": "home", "held": false}
		]
	}`)

	got, err := parseRexHostsList(payload)
	if err != nil {
		t.Fatalf("parseRexHostsList: %v", err)
	}
	want := []string{"companion", "hobby-pi", "proxmox"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseRexHostsList = %v, want %v", got, want)
	}

	if _, err := parseRexHostsList([]byte("{not-json")); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestFleetSend(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-Alpha", Project: "Alpha"})
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-Beta", Project: "Beta"})

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox"},
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s:1", Label: "BS-Alpha"},
				{SessionID: "s:2", Label: "BS-Beta"},
				{SessionID: "s:3", Label: "BS-Shared"},
			},
			"proxmox": {
				{SessionID: "s:4", Label: "BS-Shared"},
			},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"proxmox": {
				"BS-Shared": {Session: "BS-Shared", Project: "Alpha"},
			},
		},
	}
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-Shared", Project: "Alpha"})

	// Happy path (default: zero-clobber board-backed delivery).
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-Alpha",
		From:     "BS-PM-Alpha",
		Message:  "status check",
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend happy path (board): %v", err)
	}
	if len(runner.sent) != 0 {
		t.Fatalf("expected zero terminal injections in default board mode, got %+v", runner.sent)
	}
	boardMsgs, err := bsq.ReadFleetMessagesInDir(filepath.Join(stateDir, "boards"), "Alpha", 0, "")
	if err != nil {
		t.Fatalf("bsq.ReadFleetMessagesInDir: %v", err)
	}
	if len(boardMsgs) != 1 || boardMsgs[0].From != "BS-PM-Alpha" || boardMsgs[0].To != "BS-Alpha" || boardMsgs[0].Text != "status check" {
		t.Fatalf("unexpected board messages: %+v", boardMsgs)
	}

	// Explicit Direct: true injects into terminal block.
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-Alpha",
		Message:  "direct ping",
		Direct:   true,
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend direct path: %v", err)
	}
	if len(runner.sent) != 1 || runner.sent[0].host != "local" || runner.sent[0].session != "BS-Alpha" || runner.sent[0].block != "orchestrator" || runner.sent[0].message != "direct ping" {
		t.Fatalf("unexpected sent messages: %+v", runner.sent)
	}

	// Refusal: session belongs to Beta, not Alpha.
	err = FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-Beta",
		Message:  "hi",
		Runner:   runner,
		StateDir: stateDir,
	})
	if err == nil || !strings.Contains(err.Error(), `not a live session in project "Alpha"`) {
		t.Fatalf("expected project boundary refusal, got %v", err)
	}

	// Refusal: missing project.
	err = FleetSend(FleetSendOptions{
		Project:  "",
		Session:  "BS-Alpha",
		Message:  "hi",
		Runner:   runner,
		StateDir: stateDir,
	})
	if err == nil {
		t.Fatal("expected error when project is empty")
	}

	// Ambiguity: BS-Shared exists on both local and proxmox in Alpha.
	err = FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-Shared",
		Message:  "hi",
		Runner:   runner,
		StateDir: stateDir,
	})
	if err == nil || !strings.Contains(err.Error(), "multiple hosts") {
		t.Fatalf("expected ambiguity error, got %v", err)
	}

	// Disambiguated with --host (Direct: true).
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Host:     "proxmox",
		Session:  "BS-Shared",
		Message:  "hi remote",
		Direct:   true,
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend disambiguated: %v", err)
	}
	if len(runner.sent) != 2 || runner.sent[1].host != "proxmox" || runner.sent[1].message != "hi remote" {
		t.Fatalf("unexpected sent[1]: %+v", runner.sent)
	}
}

func TestFleetSend_CoSToPM(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-Alpha", Project: "Alpha", Role: "orchestrator"})
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{Session: "BS-PM-Alpha", Project: "Alpha", Role: "pm"})

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s:1", Label: "BS-Alpha"},
				{SessionID: "s:2", Label: "BS-PM-Alpha"},
			},
		},
		captures: map[string]string{
			"local/BS-PM-Alpha/orchestrator": "> \n",
		},
	}

	msg := "[done] BS-Alpha issue #12 PR #34 merged; go vet & go test -race passed"
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-PM-Alpha",
		From:     "BS-Alpha",
		Message:  msg,
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend CoS->PM failed: %v", err)
	}
	if len(runner.sent) != 1 {
		t.Fatalf("expected 1 auto-wake injection for idle PM on [done], got %+v", runner.sent)
	}
	wantPrompt := "New Fleet Board message (#1) from BS-Alpha — read and action it now."
	if runner.sent[0].message != wantPrompt {
		t.Fatalf("unexpected wake prompt: %q, want %q", runner.sent[0].message, wantPrompt)
	}
	boardMsgs, err := bsq.ReadFleetMessagesInDir(filepath.Join(stateDir, "boards"), "Alpha", 0, "BS-PM-Alpha")
	if err != nil {
		t.Fatalf("bsq.ReadFleetMessagesInDir: %v", err)
	}
	if len(boardMsgs) != 1 || boardMsgs[0].From != "BS-Alpha" || boardMsgs[0].To != "BS-PM-Alpha" || boardMsgs[0].Text != msg {
		t.Fatalf("unexpected board messages: %+v", boardMsgs)
	}
}

func stripTerminalEscapesForTest(s string) string {
	oscRe := regexp.MustCompile(`\x1b\]8;;[^\x1b]*\x1b\\|\x1b\]8;;\x1b\\`)
	csiRe := regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	s = oscRe.ReplaceAllString(s, "")
	return csiRe.ReplaceAllString(s, "")
}

func TestRenderFleetDash_Width80(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project: "VeryLongProjectNameForWidthTest",
		Sessions: []FleetSession{
			{
				Host:           "proxmox-node-01",
				Session:        "BS-VeryLongSessionName",
				Role:           "orchestrator",
				State:          "approval_needed",
				ActiveWorkers:  3,
				WaitingWorkers: 4,
				TotalWorkers:   7,
				OpenPRs:        12,
				TestsStatus:    "TIMEOUT",
				Escalation:     "cto-4: PR #999 needs approval for a very long breaking API change across multiple packages",
			},
			{
				Host:         "local",
				Session:      "BS-FlightDeck",
				Role:         "builder",
				State:        "working",
				OpenPRs:      1,
				TestsStatus:  "PASS",
				LatestStatus: "epic: v0.3.0-dash-ui-fixes status: on_track next: open PR with long status description",
			},
		},
		UnreachableHosts: []UnreachableHost{
			{Host: "alpha-host"},
			{Host: "beta-host"},
			{Host: "gamma-host"},
			{Host: "delta-host"},
			{Host: "epsilon-host"},
			{Host: "zeta-host"},
		},
	}

	out := RenderFleetDash(report, 80)
	for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		plain := stripTerminalEscapesForTest(rawLine)
		if w := utf8.RuneCountInString(plain); w > 80 {
			t.Errorf("line %d exceeds width 80 (got %d): %q", i+1, w, plain)
		}
	}

	// Narrow widths must not panic.
	_ = RenderFleetDash(report, 40)
	_ = RenderFleetDash(report, 20)
}

func TestDiscoverFleet_UnreadMessagesNonDestructive(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	stateDir := bsq.SessionMetaDir()

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-Alpha",
		Project:   "Alpha",
		Role:      "orchestrator",
		Workspace: "/tmp/alpha",
	}); err != nil {
		t.Fatalf("bsq.WriteSessionMetaToDir: %v", err)
	}

	if _, err := bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "BS-Alpha", "task 1"); err != nil {
		t.Fatalf("AppendFleetMessage 1: %v", err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "@all", "sync"); err != nil {
		t.Fatalf("AppendFleetMessage 2: %v", err)
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "sess-1", Label: "BS-Alpha"},
			},
		},
	}

	report := DiscoverFleet(FleetOptions{
		Project:   "Alpha",
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	})
	if len(report.Sessions) != 1 {
		t.Fatalf("Sessions len = %d, want 1", len(report.Sessions))
	}
	if got := report.Sessions[0].UnreadMessages; got != 2 {
		t.Fatalf("UnreadMessages = %d, want 2", got)
	}

	// Polling must not advance the cursor.
	stillUnread, err := bsq.ReadUnreadFleetMessages("Alpha", "BS-Alpha", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages: %v", err)
	}
	if len(stillUnread) != 2 {
		t.Fatalf("cursor advanced unexpectedly: got %d unread, want 2", len(stillUnread))
	}
}

func TestRenderFleetDash_UnreadBadgeWidth80(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project: "Alpha",
		Sessions: []FleetSession{
			{
				Host:           "local",
				Session:        "BS-Alpha",
				Role:           "orchestrator",
				State:          "idle",
				OpenPRs:        0,
				TestsStatus:    "PASS",
				UnreadMessages: 2,
			},
			{
				Host:           "local",
				Session:        "BS-Beta",
				Role:           "orchestrator",
				State:          "working",
				OpenPRs:        1,
				TestsStatus:    "PASS",
				LatestStatus:   "implementing reset command",
				UnreadMessages: 3,
			},
		},
	}

	out := RenderFleetDash(report, 80)
	plain := stripTerminalEscapesForTest(out)
	if !strings.Contains(plain, "inbox: 2 unread") {
		t.Errorf("RenderFleetDash missing 'inbox: 2 unread' badge:\n%s", plain)
	}
	if !strings.Contains(plain, "inbox: 3 unread") {
		t.Errorf("RenderFleetDash missing 'inbox: 3 unread' badge:\n%s", plain)
	}
	for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		linePlain := stripTerminalEscapesForTest(rawLine)
		if w := utf8.RuneCountInString(linePlain); w > 80 {
			t.Errorf("line %d exceeds width 80 (got %d): %q", i+1, w, linePlain)
		}
	}
}

func TestCollectFleetStatus_PMSharedWorkdirIsolation(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	sharedWorkdir := "/repo/phasorlock"
	now := time.Now().UTC()

	for _, meta := range []bsq.SessionMeta{
		{
			Session:   "BS-PM-phasorlock",
			Project:   "phasorlock",
			Role:      "pm",
			Workspace: sharedWorkdir,
			UpdatedAt: now,
		},
		{
			Session:   "BS-phasorlock",
			Project:   "phasorlock",
			Role:      "orchestrator",
			Workspace: sharedWorkdir,
			UpdatedAt: now,
		},
	} {
		if err := bsq.WriteSessionMetaToDir(stateDir, meta); err != nil {
			t.Fatalf("bsq.WriteSessionMetaToDir(%s): %v", meta.Session, err)
		}
	}

	// Orchestrator BS-phasorlock has a waiting cto swarm worker in the shared workspace;
	// BS-PM-phasorlock has no active conversation yet.
	coordLogsDir := filepath.Join(brainDir, "coord-orch", ".system_generated", "logs")
	if err := os.MkdirAll(coordLogsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	coordLines := strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","created_at":"` + now.Add(-10*time.Minute).Format(time.RFC3339) + `","content":"BSQ_ROLE=orchestrator is ACTIVE (session: BS-phasorlock, project: phasorlock, CTO model: gemini-4-neon-high)"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"` + now.Add(-5*time.Minute).Format(time.RFC3339) + `","status":"DONE","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"` + sharedWorkdir + `/README.md"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(coordLogsDir, "transcript.jsonl"), []byte(coordLines), 0o644); err != nil {
		t.Fatal(err)
	}

	ctoLogsDir := filepath.Join(brainDir, "cto-orch", ".system_generated", "logs")
	if err := os.MkdirAll(ctoLogsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctoLines := `{"type":"PLANNER_RESPONSE","created_at":"` + now.Add(-2*time.Minute).Format(time.RFC3339) + `","status":"DONE","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"` + sharedWorkdir + `/go.mod"}}]}` + "\n"
	if err := os.WriteFile(filepath.Join(ctoLogsDir, "transcript.jsonl"), []byte(ctoLines), 0o644); err != nil {
		t.Fatal(err)
	}

	swarmDir := filepath.Join(brainDir, "coord-orch", ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	membersJSON := `{"title":"Phasorlock Swarm","members":{"coordinator":{"conversation_id":"coord-orch","role":"coordinator","phase":"WAITING"},"cto":{"conversation_id":"cto-orch","role":"worker","phase":"WAITING","workspace":"` + sharedWorkdir + `"}}}`
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "session:pm-1", Label: "BS-PM-phasorlock"},
				{SessionID: "session:orch-1", Label: "BS-phasorlock"},
			},
		},
	}

	report := DiscoverFleet(FleetOptions{
		Project:   "phasorlock",
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
	})
	if len(report.Sessions) != 2 {
		t.Fatalf("Sessions len = %d, want 2", len(report.Sessions))
	}

	bySession := make(map[string]FleetSession, len(report.Sessions))
	for _, s := range report.Sessions {
		bySession[s.Session] = s
	}

	pmSess := bySession["BS-PM-phasorlock"]
	if pmSess.Role != "pm" {
		t.Fatalf("PM Role = %q, want pm", pmSess.Role)
	}
	if pmSess.ActiveWorkers != 0 || pmSess.WaitingWorkers != 0 || pmSess.TotalWorkers != 0 {
		t.Fatalf("PM session leaked orchestrator workers: active=%d waiting=%d total=%d",
			pmSess.ActiveWorkers, pmSess.WaitingWorkers, pmSess.TotalWorkers)
	}
	if pmSess.State != "idle" {
		t.Fatalf("PM State = %q, want idle", pmSess.State)
	}

	orchSess := bySession["BS-phasorlock"]
	if orchSess.WaitingWorkers != 1 || orchSess.TotalWorkers != 1 {
		t.Fatalf("Orchestrator workers = waiting=%d total=%d, want 1/1",
			orchSess.WaitingWorkers, orchSess.TotalWorkers)
	}
}

func TestAggregateFleetWorkers(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Sessions: []FleetSession{
			{Session: "BS-a", ActiveWorkers: 2, WaitingWorkers: 1, TotalWorkers: 4},
			{Session: "BS-b", ActiveWorkers: 1, WaitingWorkers: 2, TotalWorkers: 1}, // TotalWorkers < Active+Waiting -> clamped to 3
			{Session: "BS-PM-x", ActiveWorkers: 0, WaitingWorkers: 0, TotalWorkers: 0},
		},
	}

	got := AggregateFleetWorkers(report)
	want := FleetWorkerSummary{
		Working: 3,
		Waiting: 3,
		Active:  6,
		Total:   7,
	}
	if got != want {
		t.Fatalf("AggregateFleetWorkers = %+v, want %+v", got, want)
	}
}

func TestRenderFleetDashWithOptions_ResponsiveWidthsAndQuota(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project: "FlightDeck",
		Sessions: []FleetSession{
			{
				Host:           "local",
				Session:        "BS-FlightDeck",
				Role:           "orchestrator",
				State:          "working",
				ActiveWorkers:  3,
				WaitingWorkers: 2,
				TotalWorkers:   5,
				OpenPRs:        2,
				TestsStatus:    "PASS",
				LatestStatus:   "shipping PR 1",
			},
		},
	}
	sampleQuota := &dash.QuotaSnapshot{
		FetchedAt: time.Now(),
		Groups: []dash.QuotaGroup{
			{
				Name: "Gemini Models",
				Buckets: []dash.QuotaBucket{
					{
						Window:            dash.Window5h,
						RemainingFraction: 0.75,
						UsedPct:           25,
						BurnRatePerHour:   5.0,
						ResetTime:         time.Now().Add(3 * time.Hour),
						TimeUntilReset:    3 * time.Hour,
						ProjectedEndPct:   40,
					},
					{
						Window:            dash.WindowWeekly,
						RemainingFraction: 0.80,
						UsedPct:           20,
						BurnRatePerHour:   0.5,
						ResetTime:         time.Now().Add(72 * time.Hour),
						TimeUntilReset:    72 * time.Hour,
						ProjectedEndPct:   56,
					},
				},
			},
		},
	}

	assertMaxWidth := func(t *testing.T, out string, maxW int) {
		t.Helper()
		for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			plain := stripTerminalEscapesForTest(rawLine)
			if w := utf8.RuneCountInString(plain); w > maxW {
				t.Errorf("width %d: line %d exceeds %d (got %d): %q", maxW, i+1, maxW, w, plain)
			}
		}
	}

	t.Run("wide side-by-side with quota", func(t *testing.T) {
		out := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   110,
			Backend: bsq.BackendAgy,
			Quota:   sampleQuota,
		})
		assertMaxWidth(t, out, 110)
		plain := stripTerminalEscapesForTest(out)
		if !strings.Contains(plain, "Workers: 3 working · 2 waiting · 5 active") {
			t.Fatalf("missing workers summary:\n%s", plain)
		}
		if !strings.Contains(plain, " │ Quota (Gemini)") {
			t.Fatalf("expected side-by-side ' │ Quota (Gemini)' on wide terminal:\n%s", plain)
		}
		if !strings.Contains(plain, "5h:") || !strings.Contains(plain, "Wk:") {
			t.Fatalf("missing 5h/Wk quota lines:\n%s", plain)
		}
		// Ensure no per-agent / swarm board / recent events clutter.
		for _, forbidden := range []string{"SWARM BOARD", "RECENT EVENTS"} {
			if strings.Contains(plain, forbidden) {
				t.Fatalf("unexpected %q clutter in fleet dash:\n%s", forbidden, plain)
			}
		}
	})

	t.Run("medium stacked with quota", func(t *testing.T) {
		out := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   80,
			Backend: bsq.BackendAgy,
			Quota:   sampleQuota,
		})
		assertMaxWidth(t, out, 80)
		plain := stripTerminalEscapesForTest(out)
		if !strings.Contains(plain, "Workers: 3 working · 2 waiting · 5 active") {
			t.Fatalf("missing medium workers summary:\n%s", plain)
		}
		if strings.Contains(plain, " │ Quota") {
			t.Fatalf("medium width should stack rather than side-by-side:\n%s", plain)
		}
		if !strings.Contains(plain, "Quota (Gemini)") || !strings.Contains(plain, "5h:") {
			t.Fatalf("missing stacked quota lines:\n%s", plain)
		}
	})

	t.Run("narrow shortened form and safe clipping", func(t *testing.T) {
		for _, w := range []int{55, 40, 20} {
			out := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
				Width:   w,
				Backend: bsq.BackendAgy,
				Quota:   sampleQuota,
			})
			assertMaxWidth(t, out, w)
			plain := stripTerminalEscapesForTest(out)
			if w >= 40 && !strings.Contains(plain, "Workers: 3w · 2 wait · 5 act") {
				t.Fatalf("width %d: missing shortened workers summary:\n%s", w, plain)
			}
		}
	})

	t.Run("stale and error quota", func(t *testing.T) {
		errOut := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   100,
			Backend: bsq.BackendAgy,
			Quota:   &dash.QuotaSnapshot{Err: "agy timed out"},
		})
		assertMaxWidth(t, errOut, 100)
		if !strings.Contains(stripTerminalEscapesForTest(errOut), "Quota: unavailable") {
			t.Fatalf("expected unavailable quota line:\n%s", stripTerminalEscapesForTest(errOut))
		}

		staleSnap := *sampleQuota
		staleSnap.Stale = true
		staleOut := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   100,
			Backend: bsq.BackendAgy,
			Quota:   &staleSnap,
		})
		assertMaxWidth(t, staleOut, 100)
		if !strings.Contains(stripTerminalEscapesForTest(staleOut), "(stale)") {
			t.Fatalf("expected stale tag:\n%s", stripTerminalEscapesForTest(staleOut))
		}
	})

	t.Run("without quota renders 1-line workers summary", func(t *testing.T) {
		out := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   100,
			Backend: bsq.BackendAgy,
			Quota:   nil,
		})
		assertMaxWidth(t, out, 100)
		plain := stripTerminalEscapesForTest(out)
		if !strings.Contains(plain, "Workers: 3 working · 2 waiting · 5 active") {
			t.Fatalf("missing workers summary:\n%s", plain)
		}
		if strings.Contains(plain, "Quota") {
			t.Fatalf("unexpected quota output when Quota is nil:\n%s", plain)
		}
	})

	t.Run("claude backend strictly suppresses quota", func(t *testing.T) {
		out := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
			Width:   110,
			Backend: bsq.BackendClaude,
			Quota:   sampleQuota,
		})
		assertMaxWidth(t, out, 110)
		plain := stripTerminalEscapesForTest(out)
		if !strings.Contains(plain, "Workers: 3 working · 2 waiting · 5 active") {
			t.Fatalf("missing workers summary:\n%s", plain)
		}
		if strings.Contains(plain, "Quota") || strings.Contains(plain, "5h:") || strings.Contains(plain, "Wk:") {
			t.Fatalf("claude backend must strictly omit quota even if snapshot is provided:\n%s", plain)
		}
	})
}

func TestIsDispatchMessage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		text string
		want bool
	}{
		{"[dispatch] implement PR 1", true},
		{"[DISPATCH] urgent task", true},
		{"hello [DiSpAtCh] world", true},
		{"[status] on track", false},
		{"plain message", false},
	}
	for _, tc := range cases {
		if got := IsDispatchMessage(tc.text); got != tc.want {
			t.Errorf("IsDispatchMessage(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

type failingSendFleetRunner struct {
	*fakeFleetRunner
	sendErr error
}

func (f *failingSendFleetRunner) SendToBlock(host, session, blockLabel, message string) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	return f.fakeFleetRunner.SendToBlock(host, session, blockLabel, message)
}

func TestFleetSend_AutoWake(t *testing.T) {
	t.Parallel()
	newRunnerWithState := func(state string) (*fakeFleetRunner, string) {
		stateDir := t.TempDir()
		runner := &fakeFleetRunner{
			hosts: []string{"proxmox"},
			sessions: map[string][]bsq.RexSessionInfo{
				"proxmox": {{SessionID: "s:1", Label: "BS-Alpha"}},
			},
			remoteMeta: map[string]map[string]bsq.SessionMeta{
				"proxmox": {
					"BS-Alpha": {Session: "BS-Alpha", Project: "Alpha"},
				},
			},
			views: map[string]bsq.RexViewResponse{
				"proxmox/BS-Alpha": makeTestView("s:1", map[string]string{
					"orchestrator": "blk:orch",
					"agents":       "blk:agents",
				}),
			},
			blockMethod: map[string][]byte{
				"proxmox/BS-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"` + state + `","msg":"status"}]}`),
			},
			captures: map[string]string{
				"proxmox/BS-Alpha/blk:orch": "> \n",
			},
		}
		return runner, stateDir
	}

	t.Run("idle session auto-wakes on [dispatch] with lightweight prompt", func(t *testing.T) {
		runner, stateDir := newRunnerWithState("idle")
		body := "[dispatch] build feature X with lots of details that should not be duplicated"
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  body,
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner.sent) != 1 {
			t.Fatalf("expected 1 wake injection, got %d (%+v)", len(runner.sent), runner.sent)
		}
		got := runner.sent[0]
		wantPrompt := "New Fleet Board dispatch (#1) from BS-PM-Alpha — read and action it now."
		if got.block != "blk:orch" || got.message != wantPrompt {
			t.Fatalf("unexpected wake prompt: %+v, want block %q and message %q", got, "blk:orch", wantPrompt)
		}
		if strings.Contains(got.message, "lots of details") {
			t.Fatalf("wake prompt must not duplicate full body: %q", got.message)
		}
	})

	t.Run("waiting session auto-wakes on case-insensitive [DISPATCH]", func(t *testing.T) {
		runner, stateDir := newRunnerWithState("waiting")
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  "[DISPATCH] next wave",
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner.sent) != 1 {
			t.Fatalf("expected 1 wake injection for waiting session, got %d", len(runner.sent))
		}
	})

	t.Run("non-dispatch message does not auto-wake idle session", func(t *testing.T) {
		runner, stateDir := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  "[status] FYI update",
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("expected zero wake injections for non-dispatch, got %+v", runner.sent)
		}
	})

	for _, tc := range []struct {
		label      string
		progStatus string
	}{
		{"working", "working"},
		{"bg-cmd", "bg-cmd"},
		{"approval_needed", "blocked"},
		{"error", "error"},
	} {
		t.Run("active session ("+tc.label+") zero-clobber on [dispatch]", func(t *testing.T) {
			runner, stateDir := newRunnerWithState(tc.progStatus)
			if err := FleetSend(FleetSendOptions{
				Project:  "Alpha",
				Session:  "BS-Alpha",
				From:     "BS-PM-Alpha",
				Message:  "[dispatch] queued work",
				Runner:   runner,
				StateDir: stateDir,
				Getenv:   func(string) string { return "" },
			}); err != nil {
				t.Fatalf("FleetSend: %v", err)
			}
			if len(runner.sent) != 0 {
				t.Fatalf("active %s session must not be woken, got %+v", tc.label, runner.sent)
			}
			msgs, err := bsq.ReadFleetMessagesInDir(filepath.Join(stateDir, "boards"), "Alpha", 0, "BS-Alpha")
			if err != nil || len(msgs) != 1 {
				t.Fatalf("expected persisted board message, got msgs=%+v err=%v", msgs, err)
			}
		})
	}

	t.Run("--wake defers on working session (zero-clobber) and wakes idle non-dispatch", func(t *testing.T) {
		workingRunner, workingStateDir := newRunnerWithState("working")
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-Alpha",
			From:      "BS-PM-Alpha",
			Message:   "urgent ping without dispatch tag",
			ForceWake: true,
			Runner:    workingRunner,
			StateDir:  workingStateDir,
			Getenv:    func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend --wake (working): %v", err)
		}
		if len(workingRunner.sent) != 0 {
			t.Fatalf("--wake must not clobber working session, got %+v", workingRunner.sent)
		}

		idleRunner, idleStateDir := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-Alpha",
			From:      "BS-PM-Alpha",
			Message:   "urgent ping without dispatch tag",
			ForceWake: true,
			Runner:    idleRunner,
			StateDir:  idleStateDir,
			Getenv:    func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend --wake (idle): %v", err)
		}
		if len(idleRunner.sent) != 1 {
			t.Fatalf("expected --wake to wake idle empty-prompt session on non-dispatch, got %d", len(idleRunner.sent))
		}
	})

	t.Run("--no-wake suppresses auto-wake on idle [dispatch]", func(t *testing.T) {
		runner, stateDir := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:     "Alpha",
			Session:     "BS-Alpha",
			From:        "BS-PM-Alpha",
			Message:     "[dispatch] silent post",
			DisableWake: true,
			Runner:      runner,
			StateDir:    stateDir,
			Getenv:      func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend --no-wake: %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("expected zero wake injections with --no-wake, got %+v", runner.sent)
		}
	})

	t.Run("BSQ_FLEET_AUTO_WAKE env and bsq.env precedence", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_FLEET_AUTO_WAKE=false\n"), 0o644); err != nil {
			t.Fatalf("write bsq.env: %v", err)
		}

		// bsq.env disables auto-wake.
		runner, stateDir := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  "[dispatch] from file",
			Workdir:  workdir,
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("expected bsq.env=false to suppress wake, got %+v", runner.sent)
		}

		// Env var overrides bsq.env back to true.
		runner2, stateDir2 := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  "[dispatch] from env",
			Workdir:  workdir,
			Runner:   runner2,
			StateDir: stateDir2,
			Getenv: func(k string) string {
				if k == bsq.EnvFleetAutoWake {
					return "true"
				}
				return ""
			},
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner2.sent) != 1 {
			t.Fatalf("expected env=true to override bsq.env=false, got %d", len(runner2.sent))
		}
	})

	t.Run("mutual exclusion and wake failure error wrapping", func(t *testing.T) {
		runner, stateDir := newRunnerWithState("idle")
		if err := FleetSend(FleetSendOptions{
			Project:     "Alpha",
			Session:     "BS-Alpha",
			Message:     "[dispatch] conflict",
			ForceWake:   true,
			DisableWake: true,
			Runner:      runner,
			StateDir:    stateDir,
		}); err == nil {
			t.Fatal("expected error for --wake with --no-wake")
		}
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-Alpha",
			Message:   "[dispatch] conflict",
			Direct:    true,
			ForceWake: true,
			Runner:    runner,
			StateDir:  stateDir,
		}); err == nil {
			t.Fatal("expected error for --direct with --wake")
		}
		if err := FleetSend(FleetSendOptions{
			Project:     "Alpha",
			Session:     "BS-Alpha",
			Message:     "[dispatch] conflict",
			Direct:      true,
			DisableWake: true,
			Runner:      runner,
			StateDir:    stateDir,
		}); err == nil {
			t.Fatal("expected error for --direct with --no-wake")
		}

		failRunner := &failingSendFleetRunner{
			fakeFleetRunner: runner,
			sendErr:         errors.New("rex unreachable"),
		}
		err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Alpha",
			From:     "BS-PM-Alpha",
			Message:  "[dispatch] wake fail",
			Runner:   failRunner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		})
		if err == nil || !strings.Contains(err.Error(), "posted #1 to Fleet Board, but wake failed") {
			t.Fatalf("expected wrapped wake failure error, got %v", err)
		}
		msgs, readErr := bsq.ReadFleetMessagesInDir(filepath.Join(stateDir, "boards"), "Alpha", 0, "BS-Alpha")
		if readErr != nil || len(msgs) != 1 {
			t.Fatalf("board message should remain persisted on wake failure, got msgs=%+v err=%v", msgs, readErr)
		}
	})
}

func TestParseTestsProgramStatusInfo(t *testing.T) {
	t.Parallel()
	t.Run("structured_title", func(t *testing.T) {
		raw := []byte(`{"records":[{"app":"bsq-tests","state":"error","title":"at=2026-12-10T01:35:00Z;fail=pkg/foo (+1)","msg":"--- FAIL: TestBar (0.01s)"}]}`)
		status, detail, lastRun := parseTestsProgramStatusInfo(raw)
		if status != "FAIL" || detail != "pkg/foo (+1)" {
			t.Fatalf("got status=%q detail=%q, want FAIL, pkg/foo (+1)", status, detail)
		}
		if lastRun == nil || lastRun.UTC().Format(time.RFC3339) != "2026-12-10T01:35:00Z" {
			t.Fatalf("got lastRun=%v, want 2026-12-10T01:35:00Z", lastRun)
		}
	})

	t.Run("legacy_msg_fail_pkg_and_updated_at", func(t *testing.T) {
		raw := []byte(`{"records":[{"app":"bsq-tests","state":"error","msg":"FAIL pkg/foo","updated_at":"2026-12-10T01:20:00Z"}]}`)
		status, detail, lastRun := parseTestsProgramStatusInfo(raw)
		if status != "FAIL" || detail != "pkg/foo" {
			t.Fatalf("got status=%q detail=%q, want FAIL, pkg/foo", status, detail)
		}
		if lastRun == nil || lastRun.UTC().Format(time.RFC3339) != "2026-12-10T01:20:00Z" {
			t.Fatalf("got lastRun=%v, want 2026-12-10T01:20:00Z", lastRun)
		}
	})

	t.Run("legacy_flightdeck_tests_compat_and_timestamp", func(t *testing.T) {
		raw := []byte(`{"records":[{"app":"flightdeck-tests","state":"error","msg":"--- FAIL: TestFoo (0.01s)","timestamp":"2026-12-10T01:10:00Z"}]}`)
		status, detail, lastRun := parseTestsProgramStatusInfo(raw)
		if status != "FAIL" || detail != "TestFoo" {
			t.Fatalf("got status=%q detail=%q, want FAIL, TestFoo", status, detail)
		}
		if lastRun == nil || lastRun.UTC().Format(time.RFC3339) != "2026-12-10T01:10:00Z" {
			t.Fatalf("got lastRun=%v, want 2026-12-10T01:10:00Z", lastRun)
		}
	})
}

func TestProgramStatus_ExcludesNonAgentAppsFromApprovalNeeded(t *testing.T) {
	t.Parallel()
	for _, app := range []string{"bsq-tests", "flightdeck-tests", "dash", "prs", "issues", "fleet"} {
		raw := []byte(`{"records":[{"app":"` + app + `","state":"blocked","title":"at=2026-12-12T05:46:07Z","msg":"TIMEOUT (3m0s)"}]}`)
		var fs1, fs2 FleetSession
		applyAgentsProgramStatus(&fs1, raw)
		if fs1.State == "approval_needed" {
			t.Fatalf("applyAgentsProgramStatus(%s) unexpectedly set approval_needed", app)
		}
		applyOrchProgramStatus(&fs2, raw)
		if fs2.State == "approval_needed" {
			t.Fatalf("applyOrchProgramStatus(%s) unexpectedly set approval_needed", app)
		}
	}
}

func TestRenderFleetStatusWithOptions_VerboseAndStaleness(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	freshRun := now.Add(-12 * time.Minute)
	staleRun := now.Add(-45 * time.Minute)
	passRun := now.Add(-2 * time.Minute)

	report := FleetReport{
		Project:     "Alpha",
		GeneratedAt: now,
		Sessions: []FleetSession{
			{
				Host:           "local",
				Session:        "BS-Fresh",
				Project:        "Alpha",
				Role:           "orchestrator",
				State:          "working",
				OpenPRs:        1,
				TestsStatus:    "FAIL",
				TestsDetail:    "pkg/foo",
				TestsLastRun:   &freshRun,
				UnreadMessages: 1,
			},
			{
				Host:         "local",
				Session:      "BS-Stale",
				Project:      "Alpha",
				Role:         "orchestrator",
				State:        "idle",
				OpenPRs:      0,
				TestsStatus:  "FAIL",
				TestsDetail:  "pkg/bar",
				TestsLastRun: &staleRun,
			},
			{
				Host:         "local",
				Session:      "BS-Pass",
				Project:      "Alpha",
				Role:         "orchestrator",
				State:        "waiting",
				OpenPRs:      0,
				TestsStatus:  "PASS",
				TestsLastRun: &passRun,
			},
		},
	}

	compact := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{Verbose: false, Now: now})
	if !strings.Contains(compact, "inbox: 1 unread") {
		t.Errorf("compact output missing 'inbox: 1 unread':\n%s", compact)
	}
	if strings.Contains(compact, "pkg/foo") || strings.Contains(compact, "45m ago") {
		t.Errorf("compact output should not include verbose test context:\n%s", compact)
	}

	verbose := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{Verbose: true, Now: now})
	for _, want := range []string{
		"FAIL (pkg/foo, 12m ago)",
		"FAIL (pkg/bar, 45m ago, stale)",
		"PASS (2m ago)",
		"inbox: 1 unread",
	} {
		if !strings.Contains(verbose, want) {
			t.Errorf("verbose output missing %q:\n%s", want, verbose)
		}
	}

	// Precedence: bsq.env overrides default (10m marks 12m failure stale),
	// and env var overrides bsq.env (1h keeps 45m failure fresh).
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_TESTS_STALE_AFTER=10m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fromFile := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{
		Verbose: true,
		Now:     now,
		Workdir: dir,
		Getenv:  func(string) string { return "" },
	})
	if !strings.Contains(fromFile, "FAIL (pkg/foo, 12m ago, stale)") {
		t.Errorf("bsq.env 10m threshold should mark 12m failure stale:\n%s", fromFile)
	}

	fromEnv := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{
		Verbose: true,
		Now:     now,
		Workdir: dir,
		Getenv: func(k string) string {
			if k == bsq.EnvTestsStaleAfter {
				return "1h"
			}
			return ""
		},
	})
	if strings.Contains(fromEnv, "stale") {
		t.Errorf("env 1h threshold should override bsq.env and keep 45m failure fresh:\n%s", fromEnv)
	}
}

func TestRenderFleetDashWithOptions_TestsContextWideAndNarrow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	freshRun := now.Add(-12 * time.Minute)
	staleRun := now.Add(-45 * time.Minute)

	report := FleetReport{
		Project:     "Alpha",
		GeneratedAt: now,
		Sessions: []FleetSession{
			{
				Host:         "local",
				Session:      "BS-Fresh",
				Role:         "orchestrator",
				State:        "working",
				OpenPRs:      1,
				TestsStatus:  "FAIL",
				TestsDetail:  "pkg/foo",
				TestsLastRun: &freshRun,
			},
			{
				Host:         "local",
				Session:      "BS-Stale",
				Role:         "orchestrator",
				State:        "idle",
				OpenPRs:      0,
				TestsStatus:  "FAIL",
				TestsDetail:  "pkg/bar",
				TestsLastRun: &staleRun,
			},
		},
	}

	wide := RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: 130, Now: now})
	widePlain := stripTerminalEscapesForTest(wide)
	if !strings.Contains(widePlain, "FAIL (pkg/foo, 12m ago)") {
		t.Errorf("wide dash missing inline fresh FAIL context:\n%s", widePlain)
	}
	if !strings.Contains(widePlain, "FAIL (pkg/bar, 45m ago, stale)") && !strings.Contains(widePlain, "FAIL (pkg/bar, 45m ago, s…") {
		t.Errorf("wide dash missing inline stale FAIL context:\n%s", widePlain)
	}
	if !strings.Contains(wide, "\033[31mFAIL (pkg/foo, 12m ago)") {
		t.Errorf("wide dash missing red colour for fresh FAIL:\n%q", wide)
	}
	if !strings.Contains(wide, "\033[2;31mFAIL (pkg/bar,") {
		t.Errorf("wide dash missing dim-red colour for stale FAIL:\n%q", wide)
	}

	narrow := RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: 80, Now: now})
	narrowPlain := stripTerminalEscapesForTest(narrow)
	if !strings.Contains(narrowPlain, "FAIL*") {
		t.Errorf("narrow dash should mark stale FAIL with FAIL*:\n%s", narrowPlain)
	}
	if !strings.Contains(narrowPlain, "FAIL (pkg/foo") {
		t.Errorf("narrow dash should preserve FAIL detail in STATUS / ALERT:\n%s", narrowPlain)
	}
	for i, rawLine := range strings.Split(strings.TrimRight(narrow, "\n"), "\n") {
		linePlain := stripTerminalEscapesForTest(rawLine)
		if w := utf8.RuneCountInString(linePlain); w > 80 {
			t.Errorf("narrow line %d exceeds width 80 (got %d): %q", i+1, w, linePlain)
		}
	}
}

type fakeRexCommandRunner struct {
	fn func(ctx context.Context, args []string) ([]byte, error)
}

func (f *fakeRexCommandRunner) RunRex(ctx context.Context, args []string) ([]byte, error) {
	return f.fn(ctx, args)
}

func TestRexFleetRunner_ProbeRemoteHost_SingleRPC(t *testing.T) {
	t.Parallel()
	probePayload := strings.Join([]string{
		"===FD_META:BS-Api.json===",
		`{"session":"BS-Api","project":"Alpha","role":"orchestrator","max_parallel_builders":2,"workspace":"/home/pi/api"}`,
		"===FD_BOARD:Alpha.jsonl===",
		`{"seq":1,"msg_id":"m1","project":"Alpha","from":"BS-PM-Alpha","to":"BS-Api","text":"old"}`,
		`{"seq":2,"msg_id":"m2","project":"Alpha","from":"BS-PM-Alpha","to":"BS-Api","text":"new1"}`,
		`{"seq":3,"msg_id":"m3","project":"Alpha","from":"BS-PM-Alpha","to":"@all","text":"new2"}`,
		`{"seq":4,"msg_id":"m4","project":"Alpha","from":"BS-PM-Alpha","to":"BS-Other","text":"other"}`,
		"===FD_CURSOR:Alpha.cursors:BS-Api.seq===",
		"1",
	}, "\n")

	var rpcCalls int
	hasArg := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	cmdRunner := &fakeRexCommandRunner{
		fn: func(ctx context.Context, args []string) ([]byte, error) {
			if hasArg(args, "run") && !hasArg(args, "rm -f /tmp/bsq-rpc-probe1.out /tmp/bsq-rpc-probe1.out.tmp /tmp/bsq-rpc-probe1.err /tmp/bsq-rpc-probe1.in") {
				rpcCalls++
				// Verify single-RPC probe resolves XDG_STATE_HOME dynamically.
				script := args[len(args)-1]
				if !strings.Contains(script, "XDG_STATE_HOME") {
					t.Fatalf("probe script must resolve XDG_STATE_HOME, got:\n%s", script)
				}
				return []byte("blk:probe\n"), nil
			}
			if hasArg(args, "cp") {
				// CopyFrom(":/tmp/bsq-rpc-...out", localPath)
				localPath := args[len(args)-1]
				if err := os.WriteFile(localPath, []byte(probePayload), 0o644); err != nil {
					return nil, err
				}
				return nil, nil
			}
			return nil, nil
		},
	}

	r := &rexFleetRunner{
		remoteClient: NewRexRemoteClient(RexRemoteOptions{
			Runner: cmdRunner,
			Sleep:  func(context.Context, time.Duration) error { return nil },
			IDGen:  func() string { return "probe1" },
		}),
	}

	disc, err := r.ProbeRemoteHost("hobby-pi", []bsq.RexSessionInfo{{SessionID: "s1", Label: "BS-Api"}})
	if err != nil {
		t.Fatalf("ProbeRemoteHost: %v", err)
	}
	if rpcCalls < 1 {
		t.Fatalf("expected RPC run call, got %d", rpcCalls)
	}
	meta, ok := disc.Meta["BS-Api"]
	if !ok {
		t.Fatalf("missing BS-Api in Meta: %+v", disc.Meta)
	}
	if meta.MaxParallelBuilders != 2 || meta.Project != "Alpha" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if disc.Unread["BS-Api"] != 2 {
		t.Fatalf("expected 2 unread messages (seq 2 + seq 3), got %d", disc.Unread["BS-Api"])
	}
}

func TestDiscoverFleet_SurfacesProbeErrorAndMaxParallelBuilders(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	runner := &fakeFleetRunner{
		hosts: []string{"hobby-pi", "mac-studio"},
		sessions: map[string][]bsq.RexSessionInfo{
			"local":      {},
			"hobby-pi":   {{SessionID: "r1", Label: "BS-Pi"}},
			"mac-studio": {{SessionID: "r2", Label: "BS-Mac"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"mac-studio": {
				"BS-Mac": {
					Session:             "BS-Mac",
					Project:             "Alpha",
					Role:                "orchestrator",
					MaxParallelBuilders: 4,
				},
			},
			// hobby-pi omitted -> FetchRemoteMeta returns error
		},
		views: map[string]bsq.RexViewResponse{
			"hobby-pi/BS-Pi": makeTestView("r1", map[string]string{"agents": "blk:agents"}),
		},
		blockMethod: map[string][]byte{
			"hobby-pi/BS-Pi/blk:agents/program_resume_records": []byte(`{"records":[{"chosen":true,"command":["flightdeck","dash","--project","Alpha"]}]}`),
		},
	}

	report := DiscoverFleet(FleetOptions{
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})

	if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "hobby-pi") {
		t.Fatalf("expected probe error surfaced in report.Warnings, got %+v", report.Warnings)
	}
	if len(report.Sessions) != 2 {
		t.Fatalf("expected fallback discovery to still return both sessions, got %+v", report.Sessions)
	}
	for _, s := range report.Sessions {
		if s.Session == "BS-Mac" && s.MaxParallelBuilders != 4 {
			t.Fatalf("expected MaxParallelBuilders=4 on BS-Mac, got %d", s.MaxParallelBuilders)
		}
		if s.Session == "BS-Pi" && s.Project != "Alpha" {
			t.Fatalf("expected fallback project Alpha on BS-Pi, got %q", s.Project)
		}
	}
}

func TestRexFleetRunner_SendToBlock_TimeoutAndReconnect(t *testing.T) {
	t.Setenv(bsq.EnvRexTimeout, "7s")
	t.Setenv(bsq.EnvRexReconnectInterval, "1ms")
	t.Setenv(bsq.EnvRexReconnectTimeout, "50ms")

	var attempts int
	var seenArgs [][]string
	cmdRunner := &fakeRexCommandRunner{
		fn: func(ctx context.Context, args []string) ([]byte, error) {
			attempts++
			seenArgs = append(seenArgs, append([]string(nil), args...))
			if attempts == 1 {
				return []byte("connection refused"), errors.New("exit status 1")
			}
			return nil, nil
		},
	}

	r := &rexFleetRunner{
		remoteClient: NewRexRemoteClient(RexRemoteOptions{
			Config: ResolveRexRemoteConfig("", RexRemoteConfig{}, os.Getenv),
			Runner: cmdRunner,
			Sleep:  func(context.Context, time.Duration) error { return nil },
		}),
	}

	if err := r.SendToBlock("hobby-pi", "BS-Api", "orchestrator", "hello"); err != nil {
		t.Fatalf("SendToBlock: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts (1 transient failure + retry send + send-key), got %d", attempts)
	}
	for i, args := range seenArgs {
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--timeout 7s") {
			t.Fatalf("call %d missing --timeout 7s: %v", i, args)
		}
	}
}

func TestApplyResumeRecords_RoleEnvAndFleetDash(t *testing.T) {
	t.Parallel()
	t.Run("parses --role flag", func(t *testing.T) {
		fs := FleetSession{Role: "orchestrator"}
		backend := ""
		applyResumeRecords(&fs, &backend, []byte(`{"records":[{"chosen":true,"command":["flightdeck","dash","--role","pm","--project","Alpha"]}]}`))
		if fs.Role != "pm" || fs.Project != "Alpha" {
			t.Fatalf("unexpected session: %+v", fs)
		}
	})

	t.Run("parses Env fields", func(t *testing.T) {
		fs := FleetSession{Role: "orchestrator"}
		backend := ""
		applyResumeRecords(&fs, &backend, []byte(`{"records":[{"chosen":true,"command":["zsh"],"env":{"BSQ_ROLE":"pm","BSQ_PROJECT":"Beta","BSQ_BACKEND":"claude"}}]}`))
		if fs.Role != "pm" || fs.Project != "Beta" || backend != "claude" {
			t.Fatalf("unexpected session=%+v backend=%q", fs, backend)
		}
	})

	t.Run("recognises flightdeck fleet dash as pm", func(t *testing.T) {
		fs := FleetSession{Role: "orchestrator"}
		backend := ""
		applyResumeRecords(&fs, &backend, []byte(`{"records":[{"chosen":true,"command":["/usr/local/bin/flightdeck","fleet","dash","--project","Gamma"]}]}`))
		if fs.Role != "pm" || fs.Project != "Gamma" {
			t.Fatalf("unexpected session: %+v", fs)
		}
	})
}

func TestFormatTestsContext_ClockSkewTolerance(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)

	// Ahead by 3s (<= 5s default tolerance): clamped to <1m ago.
	aheadWithin := now.Add(3 * time.Second)
	txt, stale := formatTestsContext(FleetSession{
		TestsStatus:  "FAIL",
		TestsDetail:  "pkg/foo",
		TestsLastRun: &aheadWithin,
	}, now, 30*time.Minute, bsq.DefaultClockSkewTolerance)
	if stale || txt != "FAIL (pkg/foo, <1m ago)" {
		t.Fatalf("within tolerance: got (%q, %v), want (%q, false)", txt, stale, "FAIL (pkg/foo, <1m ago)")
	}

	// Ahead by 10s (> 5s tolerance): timestamp discarded.
	aheadBeyond := now.Add(10 * time.Second)
	txt2, stale2 := formatTestsContext(FleetSession{
		TestsStatus:  "FAIL",
		TestsDetail:  "pkg/foo",
		TestsLastRun: &aheadBeyond,
	}, now, 30*time.Minute, bsq.DefaultClockSkewTolerance)
	if stale2 || txt2 != "FAIL (pkg/foo)" {
		t.Fatalf("beyond tolerance: got (%q, %v), want (%q, false)", txt2, stale2, "FAIL (pkg/foo)")
	}
}

func TestFleetSend_RemoteReplicationAckRetryAndNoRemoteEnvRead(t *testing.T) {
	t.Parallel()
	t.Run("retries replication up to bsq.EnvBoardMaxRetries, records AckedAt, then wakes", func(t *testing.T) {
		stateDir := t.TempDir()
		attempts := 0
		runner := &fakeFleetRunner{
			hosts: []string{"hobby-pi"},
			sessions: map[string][]bsq.RexSessionInfo{
				"hobby-pi": {{SessionID: "s1", Label: "BS-Pi"}},
			},
			remoteMeta: map[string]map[string]bsq.SessionMeta{
				"hobby-pi": {
					"BS-Pi": {
						Session:   "BS-Pi",
						Project:   "Alpha",
						Workspace: "/remote/only/nonexistent/path",
					},
				},
			},
			captures: map[string]string{
				"hobby-pi/BS-Pi/orchestrator": "> \n",
			},
			ingestFn: func(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error) {
				attempts++
				if attempts < 3 {
					return bsq.FleetBoardAck{}, fmt.Errorf("transient rpc error %d", attempts)
				}
				return bsq.FleetBoardAck{
					AckedSeq: 9,
					MsgID:    msg.MsgID,
					AckedAt:  "2026-12-10T03:30:00Z",
				}, nil
			},
		}

		err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Pi",
			From:     "BS-PM-Alpha",
			Message:  "[dispatch] build remote",
			Runner:   runner,
			StateDir: stateDir,
			Getenv: func(k string) string {
				if k == bsq.EnvBoardMaxRetries {
					return "3"
				}
				return ""
			},
		})
		if err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if attempts != 3 {
			t.Fatalf("expected 3 replication attempts, got %d", attempts)
		}
		if len(runner.sent) != 1 {
			t.Fatalf("expected wake after ACK, got %+v", runner.sent)
		}

		boardDir := filepath.Join(stateDir, "boards")
		msgs, err := bsq.ReadFleetMessagesInDir(boardDir, "Alpha", 0, "")
		if err != nil {
			t.Fatalf("bsq.ReadFleetMessagesInDir: %v", err)
		}
		if len(msgs) != 1 || msgs[0].AckedAt != "2026-12-10T03:30:00Z" || msgs[0].OriginHost != "local" || len(msgs[0].MsgID) != 32 {
			t.Fatalf("unexpected local persisted message: %+v", msgs)
		}
	})

	t.Run("does not wake target if replication fails after retries", func(t *testing.T) {
		stateDir := t.TempDir()
		attempts := 0
		runner := &fakeFleetRunner{
			hosts: []string{"hobby-pi"},
			sessions: map[string][]bsq.RexSessionInfo{
				"hobby-pi": {{SessionID: "s1", Label: "BS-Pi"}},
			},
			remoteMeta: map[string]map[string]bsq.SessionMeta{
				"hobby-pi": {
					"BS-Pi": {Session: "BS-Pi", Project: "Alpha"},
				},
			},
			ingestFn: func(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error) {
				attempts++
				return bsq.FleetBoardAck{}, errors.New("remote unreachable")
			},
		}

		err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-Pi",
			From:     "BS-PM-Alpha",
			Message:  "[dispatch] should not wake",
			Runner:   runner,
			StateDir: stateDir,
			Getenv: func(k string) string {
				if k == bsq.EnvBoardMaxRetries {
					return "2"
				}
				return ""
			},
		})
		if err == nil || !strings.Contains(err.Error(), "replicate #1 to hobby-pi") {
			t.Fatalf("expected replication error, got %v", err)
		}
		if attempts != 3 {
			t.Fatalf("expected 1 initial + 2 retries = 3 attempts, got %d", attempts)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("must NOT wake target pane when replication fails, got %+v", runner.sent)
		}
	})
}

func makeMultiTabPMView() bsq.RexViewResponse {
	var view bsq.RexViewResponse
	raw := `{
		"session_id": "s:pm",
		"active_window_id": "win:pm",
		"windows": [
			{
				"window_id": "win:pm",
				"label": "BS-PM-alpha",
				"layers": [{
					"layer_id": "l:pm",
					"kind": "tiled",
					"blocks": [
						{"block_id": "blk:pm-orch", "label": "orchestrator"},
						{"block_id": "blk:pm-fleet", "label": "fleet"},
						{"block_id": "blk:pm-prs", "label": "prs"}
					]
				}]
			},
			{
				"window_id": "win:repo",
				"label": "myrepo",
				"layers": [{
					"layer_id": "l:repo",
					"kind": "tiled",
					"blocks": [
						{"block_id": "blk:repo-orch", "label": "orchestrator"},
						{"block_id": "blk:repo-agents", "label": "agents"},
						{"block_id": "blk:repo-prs", "label": "prs"}
					]
				}]
			}
		]
	}`
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		panic(err)
	}
	return view
}

func TestFleetSend_MultiTabPMAndMemberOrchestratorBlockID(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session: "BS-PM-alpha",
		Project: "alpha",
		Role:    "pm",
	})
	_ = bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:       "BS-myrepo",
		ParentSession: "BS-PM-alpha",
		WindowID:      "win:repo",
		WindowName:    "myrepo",
		Project:       "alpha",
		Role:          "orchestrator",
	})

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {{SessionID: "s:pm", Label: "BS-PM-alpha"}},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": makeMultiTabPMView(),
		},
		captures: map[string]string{
			"local/BS-PM-alpha/blk:pm-orch":   "> \n",
			"local/BS-PM-alpha/blk:repo-orch": "> \n",
		},
	}

	// 1. Multi-tab PM session (ParentSession == "") with --wake targets exact PM orchestrator block ID.
	if err := FleetSend(FleetSendOptions{
		Project:   "alpha",
		Host:      "local",
		Session:   "BS-PM-alpha",
		From:      "BS-myrepo",
		Message:   "[done] PR #42 merged",
		ForceWake: true,
		Runner:    runner,
		StateDir:  stateDir,
		Getenv:    func(string) string { return "" },
	}); err != nil {
		t.Fatalf("FleetSend --wake to PM failed: %v", err)
	}
	if len(runner.sent) != 1 || runner.sent[0].session != "BS-PM-alpha" || runner.sent[0].block != "blk:pm-orch" {
		t.Fatalf("PM --wake sent = %+v, want session BS-PM-alpha block blk:pm-orch", runner.sent)
	}

	// 2. Multi-tab PM session with --direct also targets exact PM orchestrator block ID.
	if err := FleetSend(FleetSendOptions{
		Project:  "alpha",
		Host:     "local",
		Session:  "BS-PM-alpha",
		Message:  "direct ping to PM",
		Direct:   true,
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend --direct to PM failed: %v", err)
	}
	if len(runner.sent) != 2 || runner.sent[1].session != "BS-PM-alpha" || runner.sent[1].block != "blk:pm-orch" {
		t.Fatalf("PM --direct sent = %+v, want session BS-PM-alpha block blk:pm-orch", runner.sent)
	}

	// 3. Multi-tab member session (ParentSession != "") with --wake targets exact member orchestrator block ID.
	if err := FleetSend(FleetSendOptions{
		Project:   "alpha",
		Host:      "local",
		Session:   "BS-myrepo",
		From:      "BS-PM-alpha",
		Message:   "[dispatch] start task",
		ForceWake: true,
		Runner:    runner,
		StateDir:  stateDir,
		Getenv:    func(string) string { return "" },
	}); err != nil {
		t.Fatalf("FleetSend --wake to member failed: %v", err)
	}
	if len(runner.sent) != 3 || runner.sent[2].session != "BS-PM-alpha" || runner.sent[2].block != "blk:repo-orch" {
		t.Fatalf("member --wake sent = %+v, want session BS-PM-alpha block blk:repo-orch", runner.sent)
	}

	// 4. Multi-tab member session with --direct targets exact member orchestrator block ID.
	if err := FleetSend(FleetSendOptions{
		Project:  "alpha",
		Host:     "local",
		Session:  "BS-myrepo",
		Message:  "direct ping to member",
		Direct:   true,
		Runner:   runner,
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("FleetSend --direct to member failed: %v", err)
	}
	if len(runner.sent) != 4 || runner.sent[3].session != "BS-PM-alpha" || runner.sent[3].block != "blk:repo-orch" {
		t.Fatalf("member --direct sent = %+v, want session BS-PM-alpha block blk:repo-orch", runner.sent)
	}

	// 5. Verify SessionMeta.OrchestratorBlockID was persisted for both PM and member sessions.
	persisted := bsq.ReadSessionMetaDir(stateDir)
	if got := persisted["BS-PM-alpha"].OrchestratorBlockID; got != "blk:pm-orch" {
		t.Fatalf("persisted BS-PM-alpha OrchestratorBlockID = %q, want %q", got, "blk:pm-orch")
	}
	if got := persisted["BS-myrepo"].OrchestratorBlockID; got != "blk:repo-orch" {
		t.Fatalf("persisted BS-myrepo OrchestratorBlockID = %q, want %q", got, "blk:repo-orch")
	}
}

func TestResolveOrchestratorBlockTarget_MultiTabFallback(t *testing.T) {
	t.Parallel()
	runner := &fakeFleetRunner{
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": makeMultiTabPMView(),
			"local/BS-Single": makeTestView("s:single", map[string]string{
				"orchestrator": "blk:single-orch",
			}),
		},
	}

	tests := []struct {
		name       string
		target     FleetSession
		rexSession string
		want       string
	}{
		{
			name: "PM target without OrchestratorBlockID resolves by PM session/blocks",
			target: FleetSession{
				Host:    "local",
				Session: "BS-PM-alpha",
				Role:    "pm",
			},
			rexSession: "BS-PM-alpha",
			want:       "blk:pm-orch",
		},
		{
			name: "PM target with custom label resolves via hasPMBlocks",
			target: FleetSession{
				Host:    "local",
				Session: "BS-PM-custom",
				Role:    "pm",
			},
			rexSession: "BS-PM-alpha",
			want:       "blk:pm-orch",
		},
		{
			name: "member target without OrchestratorBlockID resolves by WindowID",
			target: FleetSession{
				Host:          "local",
				Session:       "BS-other",
				ParentSession: "BS-PM-alpha",
				WindowID:      "win:repo",
			},
			rexSession: "BS-PM-alpha",
			want:       "blk:repo-orch",
		},
		{
			name: "member target without OrchestratorBlockID resolves by WindowName",
			target: FleetSession{
				Host:          "local",
				Session:       "BS-other",
				ParentSession: "BS-PM-alpha",
				WindowName:    "myrepo",
			},
			rexSession: "BS-PM-alpha",
			want:       "blk:repo-orch",
		},
		{
			name: "member target without OrchestratorBlockID resolves by BS-trimmed session name",
			target: FleetSession{
				Host:          "local",
				Session:       "BS-myrepo",
				ParentSession: "BS-PM-alpha",
			},
			rexSession: "BS-PM-alpha",
			want:       "blk:repo-orch",
		},
		{
			name: "single orchestrator block session resolves exact block ID",
			target: FleetSession{
				Host:    "local",
				Session: "BS-Single",
			},
			rexSession: "BS-Single",
			want:       "blk:single-orch",
		},
		{
			name: "unavailable SessionView falls back to orchestrator",
			target: FleetSession{
				Host:    "local",
				Session: "BS-Missing",
			},
			rexSession: "BS-Missing",
			want:       "orchestrator",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveOrchestratorBlockTarget(runner, tc.target, tc.rexSession)
			if got != tc.want {
				t.Fatalf("resolveOrchestratorBlockTarget() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDiscoverFleet_MixedBSAndFDSessions(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s:bs-pm", Label: "BS-PM-alpha"},
				{SessionID: "s:fd-web", Label: "BS-web"},
				{SessionID: "s:bs-api", Label: "BS-api"},
				{SessionID: "s:fd-pm", Label: "BS-PM-beta"},
				{SessionID: "s:ignored", Label: "plain-shell"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": {
				SessionID: "s:bs-pm",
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
						WindowID: "w:pm-a",
						Label:    "BS-PM-alpha",
						Layers: []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						}{{Blocks: []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						}{{BlockID: "blk:pm-a-orch", Label: "orchestrator"}, {BlockID: "blk:pm-a-fleet", Label: "fleet"}}}},
					},
					{
						WindowID: "w:tab-core",
						Label:    "core",
						Layers: []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						}{{Blocks: []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						}{{BlockID: "blk:core-orch", Label: "orchestrator"}}}},
					},
				},
			},
			"local/BS-web": makeTestView("s:fd-web", map[string]string{"orchestrator": "blk:web-orch"}),
			"local/BS-api": makeTestView("s:bs-api", map[string]string{"orchestrator": "blk:api-orch"}),
			"local/BS-PM-beta": {
				SessionID: "s:fd-pm",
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
						WindowID: "w:pm-b",
						Label:    "BS-PM-beta",
						Layers: []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						}{{Blocks: []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						}{{BlockID: "blk:pm-b-orch", Label: "orchestrator"}, {BlockID: "blk:pm-b-fleet", Label: "fleet"}}}},
					},
					{
						WindowID: "w:tab-ui",
						Label:    "ui",
						Layers: []struct {
							LayerID string     `json:"layer_id"`
							Kind    string     `json:"kind"`
							State   string     `json:"state"`
							Bounds  [4]float64 `json:"bounds"`
							Blocks  []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							} `json:"blocks"`
						}{{Blocks: []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						}{{BlockID: "blk:ui-orch", Label: "orchestrator"}}}},
					},
				},
			},
		},
	}

	report := DiscoverFleet(FleetOptions{
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})

	bySession := make(map[string]FleetSession, len(report.Sessions))
	for _, s := range report.Sessions {
		bySession[s.Session] = s
	}

	for _, want := range []string{"BS-PM-alpha", "BS-core", "BS-web", "BS-api", "BS-PM-beta", "BS-ui"} {
		if _, ok := bySession[want]; !ok {
			t.Fatalf("missing discovered session %q in %+v", want, bySession)
		}
	}
	if _, ok := bySession["plain-shell"]; ok {
		t.Fatal("non-managed session plain-shell should not be discovered")
	}
	if bySession["BS-PM-alpha"].Role != "pm" || bySession["BS-PM-beta"].Role != "pm" {
		t.Fatalf("expected role=pm for both BS-PM and BS-PM: alpha=%+v beta=%+v", bySession["BS-PM-alpha"], bySession["BS-PM-beta"])
	}
	if bySession["BS-core"].Project != "alpha" || bySession["BS-core"].ParentSession != "BS-PM-alpha" {
		t.Fatalf("unexpected BS-core session: %+v", bySession["BS-core"])
	}
	if bySession["BS-ui"].Project != "beta" || bySession["BS-ui"].ParentSession != "BS-PM-beta" {
		t.Fatalf("unexpected BS-ui session: %+v", bySession["BS-ui"])
	}
}

func TestFleetSend_MixedBSAndFDPMFallback(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session: "BS-PM-alpha",
		Project: "alpha",
		Role:    "pm",
	}); err != nil {
		t.Fatal(err)
	}
	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s:pm", Label: "BS-PM-alpha"},
				{SessionID: "s:bs", Label: "BS-core"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"local/BS-PM-alpha": makeTestView("s:pm", map[string]string{
				"orchestrator": "blk:pm-orch",
				"fleet":        "blk:pm-fleet",
			}),
			"local/BS-core": makeTestView("s:bs", map[string]string{
				"orchestrator": "blk:bs-orch",
			}),
		},
	}

	// BS-core sends to BS-PM-alpha when BS-PM-alpha is live: should fall back cleanly to BS-PM-alpha.
	if err := FleetSend(FleetSendOptions{
		Project:  "alpha",
		Session:  "BS-PM-alpha",
		From:     "BS-core",
		Message:  "[done] shipped PR #198",
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
	}); err != nil {
		t.Fatalf("FleetSend mixed BS->FD PM fallback failed: %v", err)
	}

	unread, err := bsq.ReadUnreadFleetMessagesInDir(boardDir, "alpha", "BS-PM-alpha", false)
	if err != nil {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir: %v", err)
	}
	if len(unread) != 1 || unread[0].To != "BS-PM-alpha" || unread[0].From != "BS-core" {
		t.Fatalf("unexpected board messages: %+v", unread)
	}
}

func TestRenderFleetStatusAndDash_WorktreeAndBranchCounts(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project: "demo",
		Sessions: []FleetSession{
			{
				Host:             "local",
				Session:          "BS-app",
				Project:          "demo",
				Role:             "orchestrator",
				State:            "working",
				OpenPRs:          1,
				TestsStatus:      "PASS",
				WorktreeCount:    3,
				LocalBranchCount: 6,
			},
			{
				Host:             "local",
				Session:          "BS-PM-demo",
				Project:          "demo",
				Role:             "pm",
				State:            "waiting",
				OpenPRs:          0,
				WorktreeCount:    1,
				LocalBranchCount: 2,
			},
		},
	}

	statusOut := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{})
	for _, want := range []string{"GIT", "3wt/6br", "1wt/2br"} {
		if !strings.Contains(statusOut, want) {
			t.Errorf("RenderFleetStatusWithOptions missing %q:\n%s", want, statusOut)
		}
	}

	dashOut := stripTerminalEscapesForTest(RenderFleetDash(report, 120))
	if !strings.Contains(dashOut, "wt:4 br:8") {
		t.Errorf("RenderFleetDash missing aggregated wt:4 br:8:\n%s", dashOut)
	}
}

func TestEnrichLocalSession_WorktreeAndBranchCounts(t *testing.T) {
	t.Parallel()
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt-fleet")
	runGit("worktree", "add", "-b", "feat/fleet-wt", wt, "main")

	fs := FleetSession{
		Host:      "local",
		Session:   "BS-test",
		Role:      "orchestrator",
		Workspace: repoDir,
	}
	enrichLocalSession(&fs, "antigravity", t.TempDir(), t.TempDir())
	if fs.WorktreeCount != 2 || fs.LocalBranchCount != 2 {
		t.Fatalf("expected WorktreeCount=2 LocalBranchCount=2, got (%d, %d)", fs.WorktreeCount, fs.LocalBranchCount)
	}
}

func TestFleetStalledBadge_StatusAndDash(t *testing.T) {
	t.Parallel()
	var fs FleetSession
	raw := []byte(`{"records":[{"id":"","app":"bsq","state":"working","msg":"1 active, 0 waiting"},{"id":"cto/builder-1","app":"bsq","state":"stalled","msg":"no activity 5m"}]}`)
	applyAgentsProgramStatus(&fs, raw)
	if !fs.Stalled {
		t.Fatalf("expected Stalled=true from worker stalled record")
	}
	if len(fs.StalledWorkers) != 1 || fs.StalledWorkers[0] != "builder-1" {
		t.Fatalf("expected StalledWorkers=[builder-1], got %v", fs.StalledWorkers)
	}
	if fs.State != "stalled" {
		t.Fatalf("expected State=stalled, got %q", fs.State)
	}

	report := FleetReport{
		Project: "demo",
		Sessions: []FleetSession{
			{
				Host:           "local",
				Session:        "BS-app",
				Project:        "demo",
				Role:           "orchestrator",
				State:          "stalled",
				Stalled:        true,
				StalledWorkers: []string{"builder-1"},
				OpenPRs:        1,
				TestsStatus:    "PASS",
			},
		},
	}

	statusOut := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{})
	if !strings.Contains(statusOut, "STALLED") || !strings.Contains(statusOut, "builder-1") {
		t.Fatalf("RenderFleetStatusWithOptions missing STALLED badge or worker:\n%s", statusOut)
	}

	dashOut := stripTerminalEscapesForTest(RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: 120}))
	if !strings.Contains(dashOut, "STALLED") {
		t.Fatalf("RenderFleetDashWithOptions missing STALLED badge:\n%s", dashOut)
	}
}

func TestDiscoverFleet_LocalPermissionErrorNotOffline(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		hostsErr  error
		localErr  error
		remoteErr error
	}{
		{
			name:     "local syscall EPERM on ListSessions",
			localErr: fmt.Errorf("dial unix /tmp/rex.sock: %w", os.ErrPermission),
		},
		{
			name:     "local wrapped subprocess operation not permitted",
			localErr: errors.New("rex: dial unix /tmp/rex.sock: operation not permitted"),
		},
		{
			name:     "local permission denied on ListHosts",
			hostsErr: errors.New("rex: hosts list: permission denied"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeFleetRunner{
				hostsErr: tc.hostsErr,
				sessionErr: map[string]error{
					"local": tc.localErr,
				},
			}
			report := DiscoverFleet(FleetOptions{
				LocalOnly: tc.hostsErr == nil,
				Runner:    runner,
				StateDir:  t.TempDir(),
				BrainDir:  t.TempDir(),
				ClaudeDir: t.TempDir(),
			})
			if report.LocalError() == nil {
				t.Fatalf("expected non-nil LocalError(), got nil")
			}
			if !bsq.IsPermissionError(report.LocalError()) {
				t.Fatalf("expected bsq.IsPermissionError(LocalError()) == true, got %v", report.LocalError())
			}
			if len(report.UnreachableHosts) != 0 {
				t.Fatalf("expected 0 UnreachableHosts for local permission error, got %+v", report.UnreachableHosts)
			}
		})
	}
}

func TestDiscoverFleet_RemotePermissionDeniedStaysOffline(t *testing.T) {
	t.Parallel()
	runner := &fakeFleetRunner{
		hosts: []string{"hobby-pi"},
		sessionErr: map[string]error{
			"hobby-pi": errors.New("ssh: Permission denied (publickey)."),
		},
	}
	report := DiscoverFleet(FleetOptions{
		Runner:    runner,
		StateDir:  t.TempDir(),
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	})
	if report.LocalError() != nil {
		t.Fatalf("expected nil LocalError() for remote SSH error, got %v", report.LocalError())
	}
	if len(report.UnreachableHosts) != 1 || report.UnreachableHosts[0].Host != "hobby-pi" {
		t.Fatalf("expected hobby-pi in UnreachableHosts, got %+v", report.UnreachableHosts)
	}
}

func TestReadSessionMetaDirErr_ENOENTvsEACCES(t *testing.T) {
	t.Parallel()
	// ENOENT returns empty map and nil error.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	m, err := bsq.ReadSessionMetaDirErr(missing)
	if err != nil {
		t.Fatalf("ReadSessionMetaDirErr(missing) error = %v, want nil", err)
	}
	if len(m) != 0 {
		t.Fatalf("ReadSessionMetaDirErr(missing) len = %d, want 0", len(m))
	}

	if os.Geteuid() == 0 {
		t.Skip("skipping chmod 000 test as root (#281)")
	}
	locked := t.TempDir()
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod 000: %v", err)
	}
	defer os.Chmod(locked, 0o755)

	if _, err := bsq.ReadSessionMetaDirErr(locked); err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("ReadSessionMetaDirErr(locked) = %v, want permission error", err)
	}
}

func TestFleetSend_PropagatesLocalPermissionError(t *testing.T) {
	t.Parallel()
	runner := &fakeFleetRunner{
		sessionErr: map[string]error{
			"local": errors.New("rex: dial unix /tmp/rex.sock: operation not permitted"),
		},
	}
	err := FleetSend(FleetSendOptions{
		Project:  "demo",
		Host:     "local",
		Session:  "BS-PM-demo",
		Message:  "hello",
		Runner:   runner,
		StateDir: t.TempDir(),
		BoardDir: t.TempDir(),
		Getenv:   func(string) string { return "" },
	})
	if err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("FleetSend error = %v, want permission error", err)
	}
	if strings.Contains(err.Error(), "not a live session") {
		t.Fatalf("FleetSend misreported permission error as session-not-found: %v", err)
	}
}

func TestRenderFleetDash_RoleBadgesAndColors(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Sessions: []FleetSession{
			{Host: "local", Session: "BS-PM-demo", Project: "demo", Role: "pm", State: "waiting"},
			{Host: "local", Session: "BS-demo", Project: "demo", Role: "orchestrator", State: "working", ActiveWorkers: 2, TotalWorkers: 2},
			{Host: "local", Session: "cto-3", Project: "demo", Role: "cto", State: "working"},
			{Host: "local", Session: "builder-acorn-devops", Project: "demo", Role: "worker", State: "working"},
			{Host: "local", Session: "critic-244", Project: "demo", Role: "critic", State: "waiting"},
			{Host: "local", Session: "builder-244", Project: "demo", Role: "worker", State: "working"},
		},
	}

	out := RenderFleetDash(report, 120)
	plain := stripTerminalEscapesForTest(out)
	for _, want := range []string{"[PM]", "[CoS]", "[CTO]", "[SME:devops]", "[CRITIC]", "[BLDR]"} {
		if !strings.Contains(plain, want) {
			t.Errorf("RenderFleetDash missing role badge %q in:\n%s", want, plain)
		}
	}
	if !strings.Contains(out, "\033[1m") {
		t.Errorf("RenderFleetDash expected bold ANSI styling for leadership/specialists")
	}
}

func TestRenderFleetDash_Width80_CriticAndSMEBadgesNotTruncated(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Sessions: []FleetSession{
			{Host: "local", Session: "BS-devops", Project: "sec", Role: "orchestrator", Acorn: "devops", State: "working"},
			{Host: "local", Session: "qa-acorns", Project: "sec", Role: "worker", State: "waiting"},
		},
	}

	out := RenderFleetDash(report, 80)
	plain := stripTerminalEscapesForTest(out)
	if !strings.Contains(plain, "[CRITIC]") {
		t.Errorf("expected unclipped [CRITIC] at width 80:\n%s", plain)
	}
	if strings.Contains(plain, "[CRITI…") {
		t.Errorf("unexpected truncated [CRITI… at width 80:\n%s", plain)
	}
	if !strings.Contains(plain, "[SME:devops]") {
		t.Errorf("expected [SME:devops] at width 80:\n%s", plain)
	}
}

func TestTruncateFleetCol_NonPositiveMax(t *testing.T) {
	t.Parallel()
	if got := truncateFleetCol("hello", 0); got != "" {
		t.Errorf("truncateFleetCol(hello, 0) = %q, want empty", got)
	}
	if got := truncateFleetCol("hello", -5); got != "" {
		t.Errorf("truncateFleetCol(hello, -5) = %q, want empty", got)
	}
}

func TestApplyResumeRecords_Acorn(t *testing.T) {
	t.Parallel()
	rawEnv := []byte(`{"records":[{"chosen":true,"env":{"BSQ_ACORN":"security"}}]}`)
	var fsEnv FleetSession
	var be string
	applyResumeRecords(&fsEnv, &be, rawEnv)
	if fsEnv.Acorn != "security" {
		t.Errorf("env BSQ_ACORN: Acorn = %q, want security", fsEnv.Acorn)
	}

	rawFlag := []byte(`{"records":[{"chosen":true,"command":["bsq","up","--acorn=devops"]}]}`)
	var fsFlag FleetSession
	applyResumeRecords(&fsFlag, &be, rawFlag)
	if fsFlag.Acorn != "devops" {
		t.Errorf("--acorn= flag: Acorn = %q, want devops", fsFlag.Acorn)
	}
}

func TestIngestRemoteBoardMessage_UsesBsqBinary(t *testing.T) {
	t.Parallel()
	hasArg := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	var seenScripts []string
	cmdRunner := &fakeRexCommandRunner{
		fn: func(ctx context.Context, args []string) ([]byte, error) {
			if hasArg(args, "run") {
				script := args[len(args)-1]
				seenScripts = append(seenScripts, script)
				if !strings.HasPrefix(script, "rm -f ") {
					return []byte("blk:ingest\n"), nil
				}
				return nil, nil
			}
			if hasArg(args, "cp") && len(args) >= 2 {
				src := args[len(args)-2]
				dst := args[len(args)-1]
				if strings.HasSuffix(src, ".out") {
					if err := os.WriteFile(dst, []byte(`{"acked_seq":7,"msg_id":"m-1"}`), 0o600); err != nil {
						return nil, err
					}
				}
				return nil, nil
			}
			return nil, nil
		},
	}

	runner := &rexFleetRunner{
		remoteClient: NewRexRemoteClient(RexRemoteOptions{
			Config: RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: cmdRunner,
			Sleep:  func(context.Context, time.Duration) error { return nil },
			IDGen:  func() string { return "ingest1" },
		}),
	}

	ack, err := runner.IngestRemoteBoardMessage("remote-host", "BS-Alpha", bsq.FleetBoardMessage{
		Seq:   7,
		MsgID: "m-1",
		From:  "BS-PM",
		To:    "BS-Alpha",
		Text:  "hello",
	})
	if err != nil {
		t.Fatalf("IngestRemoteBoardMessage: %v", err)
	}
	if ack.AckedSeq != 7 {
		t.Fatalf("AckedSeq = %d, want 7", ack.AckedSeq)
	}
	joined := strings.Join(seenScripts, "\n")
	if !strings.Contains(joined, "bsq fleet board --ingest-json -") {
		t.Fatalf("expected bsq fleet board command, got %q", joined)
	}
	if strings.Contains(joined, "flightdeck") {
		t.Fatalf("must not invoke legacy flightdeck binary, got %q", joined)
	}
}

func TestFleetRenderRateLimitBanner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	reset := time.Date(2026, 12, 11, 15, 30, 0, 0, time.Local)
	report := FleetReport{
		Project:     "bordersquirrel",
		GeneratedAt: now,
		Sessions: []FleetSession{
			{
				Host:    "local",
				Session: "BS-bordersquirrel",
				Project: "bordersquirrel",
				Role:    "cos",
				State:   "idle",
				OpenPRs: 2,
			},
		},
	}

	dashOut := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
		Width:            100,
		Now:              now,
		RateLimitResetAt: reset,
	})
	if !strings.Contains(dashOut, "rate-limited — resets 15:30") {
		t.Fatalf("expected rate-limit banner in fleet dash:\n%s", dashOut)
	}

	statusOut := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{
		Now:              now,
		RateLimitResetAt: reset,
	})
	if !strings.Contains(statusOut, "rate-limited — resets 15:30") {
		t.Fatalf("expected rate-limit banner in fleet status:\n%s", statusOut)
	}
}
