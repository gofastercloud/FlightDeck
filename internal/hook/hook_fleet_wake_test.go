package hook

import (
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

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
	host, session, block, message string
}

func (f *fakeFleetRunner) ListHosts() ([]string, error) { return f.hosts, f.hostsErr }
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
	if data, ok := f.blockMethod[host+"/"+session+"/"+blockID+"/"+method]; ok {
		return data, nil
	}
	return nil, errors.New("not found")
}
func (f *fakeFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if out, ok := f.captures[host+"/"+session+"/"+blockLabel]; ok {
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
	f.sent = append(f.sent, fakeSentMessage{host: host, session: session, block: blockLabel, message: message})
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
	return bsq.FleetBoardAck{AckedSeq: msg.Seq}, nil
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
					{LayerID: "lay:1", Kind: "tiled", State: "open", Blocks: blocks},
				},
			},
		},
	}
}

func TestFleetWake_UnreadCursorSurvivesHookDelivery(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	stateDir := filepath.Join(xdg, "bsq")
	boardDir := filepath.Join(stateDir, "boards")

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox"},
		sessions: map[string][]bsq.RexSessionInfo{
			"proxmox": {{SessionID: "s:1", Label: "BS-PM-Alpha"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"proxmox": {
				"BS-PM-Alpha": {Session: "BS-PM-Alpha", Project: "Alpha"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{
				"orchestrator": "blk:orch",
				"agents":       "blk:agents",
			}),
		},
		blockMethod: map[string][]byte{
			"proxmox/BS-PM-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"idle","msg":"idle"}]}`),
		},
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> \n",
		},
	}

	// 1. High-signal fleet.FleetSend persists #1 and injects wake prompt.
	if err := fleet.FleetSend(fleet.FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-PM-Alpha",
		From:     "BS-Core",
		Message:  "[done] PR #42 merged",
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   os.Getenv,
	}); err != nil {
		t.Fatalf("FleetSend: %v", err)
	}
	if len(runner.sent) != 1 {
		t.Fatalf("expected 1 wake, got %d", len(runner.sent))
	}

	// 2. Wake prompt submission triggers UserPromptSubmit ("working") hook.
	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "BS-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var hookOut strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if !strings.Contains(hookOut.String(), "[done] PR #42 merged") {
		t.Fatalf("expected working hook to inject #1, got %q", hookOut.String())
	}

	// 3. Subsequent working hook must NOT re-inject #1.
	var hookOut2 strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut2, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if strings.TrimSpace(hookOut2.String()) != "{}" {
		t.Fatalf("expected {} on second working hook, got %q", hookOut2.String())
	}

	// 4. Woken agent runs `bsq fleet read --unread --mark-read` and MUST see #1.
	unread, err := bsq.ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages(markRead=true): %v", err)
	}
	if len(unread) != 1 || unread[0].Seq != 1 {
		t.Fatalf("expected #1 on first --unread --mark-read after wake+hook, got %+v", unread)
	}

	// 5. Subsequent `--unread` returns empty and sweep does NOT re-wake.
	unread2, err := bsq.ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages(markRead=false): %v", err)
	}
	if len(unread2) != 0 {
		t.Fatalf("expected 0 unread after --mark-read, got %+v", unread2)
	}

	res, err := fleet.SweepUnreadHighSignalWakes(fleet.FleetWakeSweepOptions{
		Project: "Alpha",
		Report: &fleet.FleetReport{
			Project: "Alpha",
			Sessions: []fleet.FleetSession{
				{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:orch"},
			},
		},
		Runner:         runner,
		StateDir:       stateDir,
		BoardDir:       boardDir,
		Getenv:         os.Getenv,
		Now:            func() time.Time { return time.Now().UTC().Add(10 * time.Minute) },
		DebounceWindow: fleet.DefaultFleetWakeDebounce,
		RewakeCooldown: fleet.DefaultFleetRewakeCooldown,
	})
	if err != nil {
		t.Fatalf("SweepUnreadHighSignalWakes: %v", err)
	}
	if res.Woken != 0 || len(runner.sent) != 1 {
		t.Fatalf("expected no re-wake after --mark-read, got res=%+v sent=%+v", res, runner.sent)
	}
}

func TestFleetWake_DeferredWakeZeroMessageLossEndToEnd(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	stateDir := filepath.Join(xdg, "bsq")
	boardDir := filepath.Join(stateDir, "boards")

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox"},
		sessions: map[string][]bsq.RexSessionInfo{
			"proxmox": {{SessionID: "s:1", Label: "BS-PM-Alpha"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"proxmox": {
				"BS-PM-Alpha": {Session: "BS-PM-Alpha", Project: "Alpha"},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{
				"orchestrator": "blk:orch",
				"agents":       "blk:agents",
			}),
		},
		blockMethod: map[string][]byte{
			"proxmox/BS-PM-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"idle","msg":"idle"}]}`),
		},
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> user is typing a command",
		},
	}

	// 1. High-signal fleet.FleetSend persists #1, sees dirty prompt, defers wake.
	if err := fleet.FleetSend(fleet.FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-PM-Alpha",
		From:     "BS-Core",
		Message:  "[done] PR #55 merged",
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   os.Getenv,
	}); err != nil {
		t.Fatalf("FleetSend: %v", err)
	}
	if len(runner.sent) != 0 {
		t.Fatalf("expected deferred wake on dirty prompt, got %+v", runner.sent)
	}

	// 2. User finishes typing and submits their own turn -> working hook delivers #1 cleanly.
	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "BS-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var hookOut strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if !strings.Contains(hookOut.String(), "[done] PR #55 merged") {
		t.Fatalf("expected working hook to deliver #1 after deferred wake, got %q", hookOut.String())
	}

	// 3. Unread cursor was never clobbered, so --unread --mark-read still sees #1.
	unread, err := bsq.ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", true)
	if err != nil || len(unread) != 1 || unread[0].Seq != 1 {
		t.Fatalf("expected #1 unread after deferred wake + hook delivery, got %+v err=%v", unread, err)
	}
}

func TestFleetWake_WrappedAgyBoxDefersAndDeliversOnNextHook(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	stateDir := filepath.Join(xdg, "bsq")
	boardDir := filepath.Join(stateDir, "boards")

	if _, err := bsq.AppendFleetMessageInDir(boardDir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #372"); err != nil {
		t.Fatal(err)
	}
	runner := &fakeFleetRunner{
		views: map[string]bsq.RexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{"orchestrator": "blk:orch"}),
		},
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "╭────────────────────────╮\n│ >                      │\n│   work on bs           │\n╰────────────────────────╯\n",
		},
	}

	res, err := fleet.SweepUnreadHighSignalWakes(fleet.FleetWakeSweepOptions{
		Project: "Alpha",
		Report: &fleet.FleetReport{
			Project: "Alpha",
			Sessions: []fleet.FleetSession{
				{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:orch"},
			},
		},
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   os.Getenv,
		Sleep:    func(time.Duration) {},
	})
	if err != nil {
		t.Fatalf("SweepUnreadHighSignalWakes: %v", err)
	}
	if res.Woken != 0 || len(runner.sent) != 0 {
		t.Fatalf("expected wrapped agy box to defer wake, got res=%+v sent=%+v", res, runner.sent)
	}

	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "BS-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var hookOut strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if !strings.Contains(hookOut.String(), "[done] PR #372") {
		t.Fatalf("expected working hook to deliver #1 after wrapped box deferral, got %q", hookOut.String())
	}
}
