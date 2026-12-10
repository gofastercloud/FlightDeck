package dash

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScanBrain_SessionScoping_NoCrossSessionBleed(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	writeConv := func(convID string, lines []string) {
		t.Helper()
		dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSwarm := func(coordID, title string, members map[string]SwarmMember) {
		t.Helper()
		dir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(SwarmMembersFile{Title: title, Members: members})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "members.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Unrelated swarm in FD-Other with newer activity and touching another repo.
	writeConv("coord-other", []string{
		`{"type":"SYSTEM_MESSAGE","created_at":"2026-12-09T14:58:00Z","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-Other, CTO model: gemini-4-neon-high)"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:30Z","status":"DONE","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"/other/repo/README.md"}}]}`,
	})
	writeSwarm("coord-other", "Other Session Swarm", map[string]SwarmMember{
		"coordinator": {ConversationID: "coord-other", Role: "coordinator", Phase: "WAITING"},
		"cto":         {ConversationID: "cto-other", Role: "worker", Phase: "RUNNING", Workspace: "/other/repo"},
	})

	// Querying for FD-Mine / /repo/mine must NOT fall back to FD-Other's swarm.
	snap := ScanBrain(ScanOptions{
		BrainDir: brainDir,
		Session:  "FD-Mine",
		Workdir:  "/repo/mine",
		Now:      now,
		Since:    now.Add(-1 * time.Hour),
	})
	if snap.SwarmTitle != "" {
		t.Fatalf("expected no swarm for FD-Mine, got %q", snap.SwarmTitle)
	}
	if len(snap.Agents) != 0 {
		t.Fatalf("expected 0 agents for FD-Mine, got %d", len(snap.Agents))
	}
	if snap.ExternalSessions != 1 {
		t.Fatalf("expected ExternalSessions=1, got %d", snap.ExternalSessions)
	}
}

func TestScanBrain_SessionScoping_PrefersSessionAndAllowsWorkdir(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	writeConv := func(convID string, lines []string) {
		t.Helper()
		dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSwarm := func(coordID, title string, members map[string]SwarmMember) {
		t.Helper()
		dir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(SwarmMembersFile{Title: title, Members: members})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "members.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Swarm A: no session label, but member workspace matches /repo/mine and is newer.
	writeConv("coord-workdir", []string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:50Z","status":"DONE","tool_calls":[]}`,
	})
	writeSwarm("coord-workdir", "Workdir Only Swarm", map[string]SwarmMember{
		"coordinator": {ConversationID: "coord-workdir", Role: "coordinator", Phase: "WAITING"},
		"builder":     {ConversationID: "b-workdir", Role: "worker", Phase: "RUNNING", Workspace: "/repo/mine/worktree"},
	})

	// Swarm B: PM session label matches FD-Mine exactly (slightly older).
	writeConv("coord-session", []string{
		`{"type":"SYSTEM_MESSAGE","created_at":"2026-12-09T14:50:00Z","content":"FLIGHTDECK_ROLE=pm is ACTIVE (session: FD-Mine, CTO model: gemini-4-neon-high)"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:55:00Z","status":"DONE","tool_calls":[]}`,
	})
	writeSwarm("coord-session", "Session Match Swarm", map[string]SwarmMember{
		"coordinator": {ConversationID: "coord-session", Role: "coordinator", Phase: "WAITING"},
	})

	snap := ScanBrain(ScanOptions{
		BrainDir: brainDir,
		Session:  "FD-Mine",
		Workdir:  "/repo/mine",
		Now:      now,
		Since:    now.Add(-1 * time.Hour),
	})
	if snap.SwarmTitle != "Session Match Swarm" {
		t.Fatalf("expected Session Match Swarm to be preferred over workdir-only swarm, got %q", snap.SwarmTitle)
	}
}

func TestScanBrain_SessionScoping_SharedWorkdirPMIsolation(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	writeConv := func(convID string, lines []string, modTime time.Time) {
		t.Helper()
		dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		trPath := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !modTime.IsZero() {
			if err := os.Chtimes(trPath, modTime, modTime); err != nil {
				t.Fatal(err)
			}
		}
	}

	writeSwarm := func(coordID, title string, members map[string]SwarmMember) {
		t.Helper()
		dir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(SwarmMembersFile{Title: title, Members: members})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "members.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// FD-phasorlock (orchestrator) shares /repo/phasorlock with FD-PM-phasorlock (pm).
	// Its coordinator transcript is older than Since (simulating an idle orchestrator),
	// while its cto worker is recent and has no SessionStart header in its transcript.
	oldTime := now.Add(-2 * time.Hour)
	writeConv("coord-orch", []string{
		`{"type":"SYSTEM_MESSAGE","created_at":"2026-12-09T12:55:00Z","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-phasorlock, project: phasorlock, CTO model: gemini-4-neon-high)"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:59:00Z","status":"DONE","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"/repo/phasorlock/README.md"}}]}`,
	}, oldTime)
	writeConv("cto-orch", []string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:58:00Z","status":"DONE","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"/repo/phasorlock/go.mod"}}]}`,
	}, now.Add(-2*time.Minute))
	writeSwarm("coord-orch", "Phasorlock Orchestrator Swarm", map[string]SwarmMember{
		"coordinator": {ConversationID: "coord-orch", Role: "coordinator", Phase: "WAITING"},
		"cto":         {ConversationID: "cto-orch", Role: "worker", Phase: "WAITING", Workspace: "/repo/phasorlock"},
	})

	// 1. FD-PM-phasorlock just restarted with no active conversation yet:
	// must see ZERO agents/workers from FD-phasorlock.
	snapEmpty := ScanBrain(ScanOptions{
		BrainDir:      brainDir,
		Session:       "FD-PM-phasorlock",
		Workdir:       "/repo/phasorlock",
		Role:          "pm",
		StrictSession: true,
		Now:           now,
		Since:         now.Add(-1 * time.Hour),
	})
	if snapEmpty.SwarmTitle != "" {
		t.Fatalf("expected no swarm for FD-PM-phasorlock, got %q", snapEmpty.SwarmTitle)
	}
	if len(snapEmpty.Agents) != 0 || snapEmpty.TotalWorkers != 0 || snapEmpty.WaitingWorkers != 0 {
		t.Fatalf("expected 0 agents/workers for FD-PM-phasorlock, got agents=%d total=%d waiting=%d",
			len(snapEmpty.Agents), snapEmpty.TotalWorkers, snapEmpty.WaitingWorkers)
	}

	// Even without StrictSession, explicit foreign swarm members must never leak via workdir fallback.
	snapNonStrict := ScanBrain(ScanOptions{
		BrainDir: brainDir,
		Session:  "FD-PM-phasorlock",
		Workdir:  "/repo/phasorlock",
		Now:      now,
		Since:    now.Add(-1 * time.Hour),
	})
	if len(snapNonStrict.Agents) != 0 || snapNonStrict.TotalWorkers != 0 {
		t.Fatalf("expected 0 leaked agents without StrictSession, got agents=%d total=%d",
			len(snapNonStrict.Agents), snapNonStrict.TotalWorkers)
	}

	// 2. When FD-PM-phasorlock has its own PM conversation, it sees only itself and 0 workers.
	writeConv("coord-pm", []string{
		`{"type":"SYSTEM_MESSAGE","created_at":"2026-12-09T14:57:00Z","content":"FLIGHTDECK_ROLE=pm is ACTIVE (session: FD-PM-phasorlock, project: phasorlock)"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:00Z","status":"DONE","model":"gemini-4-neon-high","tool_calls":[]}`,
	}, now.Add(-1*time.Minute))

	snapPM := ScanBrain(ScanOptions{
		BrainDir:      brainDir,
		Session:       "FD-PM-phasorlock",
		Workdir:       "/repo/phasorlock",
		Role:          "pm",
		StrictSession: true,
		Now:           now,
		Since:         now.Add(-1 * time.Hour),
	})
	if len(snapPM.Agents) != 1 || snapPM.Agents[0].Role != "chief" {
		t.Fatalf("expected only PM chief agent, got %+v", snapPM.Agents)
	}
	if snapPM.TotalWorkers != 0 || snapPM.WaitingWorkers != 0 || snapPM.ActiveWorkers != 0 {
		t.Fatalf("expected 0 workers for PM session, got total=%d active=%d waiting=%d",
			snapPM.TotalWorkers, snapPM.ActiveWorkers, snapPM.WaitingWorkers)
	}
}

func TestParseTranscript_BgCmdLifecycleAndTimers(t *testing.T) {
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		lines     []string
		wantState AgentState
		wantDesc  string
	}{
		{
			name: "open bg-cmd transitions waiting to bg-cmd",
			lines: []string{
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:58:00Z","status":"DONE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
				`{"type":"GENERIC","created_at":"2026-12-09T14:58:01Z","content":"Tool is running as a background task with task id: cmd-123\nTask Description: Unit test execution\n"}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:58:05Z","status":"DONE","tool_calls":[]}`,
			},
			wantState: StateBgCmd,
			wantDesc:  "Unit test execution",
		},
		{
			name: "open bg-cmd transitions stale working (>=90s) to bg-cmd",
			lines: []string{
				`{"type":"GENERIC","created_at":"2026-12-09T14:57:00Z","content":"Tool is running as a background task with task id: cmd-456\nTask Description: Long integration run\n"}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:57:05Z","status":"RUNNING","tool_calls":[{"name":"run_command","args":{"CommandLine":"make test"}}]}`,
			},
			wantState: StateBgCmd,
			wantDesc:  "Long integration run",
		},
		{
			name: "completed bg-cmd cleared by SYSTEM_MESSAGE",
			lines: []string{
				`{"type":"GENERIC","created_at":"2026-12-09T14:58:00Z","content":"Tool is running as a background task with task id: cmd-789\nTask Description: Build project\n"}`,
				`{"type":"SYSTEM_MESSAGE","created_at":"2026-12-09T14:58:30Z","content":"[Background Task] sender=cmd-789 exited with code 0"}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:00Z","status":"DONE","tool_calls":[]}`,
			},
			wantState: StateWaiting,
			wantDesc:  "",
		},
		{
			name: "killed bg-cmd cleared by manage_task kill",
			lines: []string{
				`{"type":"GENERIC","created_at":"2026-12-09T14:58:00Z","content":"Tool is running as a background task with task id: cmd-kill\nTask Description: Dev server\n"}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:00Z","status":"DONE","tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"cmd-kill"}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:59:05Z","status":"DONE","tool_calls":[]}`,
			},
			wantState: StateWaiting,
			wantDesc:  "",
		},
		{
			name: "schedule Timer and Cron tasks are ignored",
			lines: []string{
				`{"type":"GENERIC","created_at":"2026-12-09T14:58:00Z","content":"Tool is running as a background task with task id: timer-1\nTask Description: Timer: 300s status check\n"}`,
				`{"type":"GENERIC","created_at":"2026-12-09T14:58:01Z","content":"Tool is running as a background task with task id: cron-1\nTask Description: Cron: */15 * * * *\n"}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T14:58:05Z","status":"DONE","tool_calls":[]}`,
			},
			wantState: StateWaiting,
			wantDesc:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			trPath := filepath.Join(dir, "transcript.jsonl")
			if err := os.WriteFile(trPath, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			res, _, _, _, _, ok := parseTranscript(trPath, dir, "conv-1", "", now, time.Time{}, make([]int, 10), 30*time.Second)
			if !ok {
				t.Fatalf("parseTranscript returned !ok")
			}
			if res.summary.State != tc.wantState {
				t.Fatalf("state = %q, want %q", res.summary.State, tc.wantState)
			}
			if res.summary.BgCmdDesc != tc.wantDesc {
				t.Fatalf("BgCmdDesc = %q, want %q", res.summary.BgCmdDesc, tc.wantDesc)
			}
		})
	}
}

func TestBgCmd_SwarmRenderAndStatusEmitter(t *testing.T) {
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	if got := deriveSwarmWorkerState(SwarmMember{Phase: "WAITING"}, StateBgCmd, true); got != StateBgCmd {
		t.Fatalf("deriveSwarmWorkerState = %q, want %q", got, StateBgCmd)
	}
	if got := deriveSwarmWorkerState(SwarmMember{Phase: "KILLED", Killed: true}, StateBgCmd, true); got != StateKilled {
		t.Fatalf("killed member should stay StateKilled, got %q", got)
	}

	snap := Snapshot{
		GeneratedAt: now,
		SwarmTitle:  "BgCmd Test",
	}
	recordAgent(&snap, AgentSummary{
		ID:         "w1",
		Name:       "builder-1",
		Role:       "worker",
		State:      StateBgCmd,
		BgCmdDesc:  "go test -race ./...",
		BgCmdSince: now.Add(-2 * time.Minute),
	})
	if snap.ActiveWorkers != 1 {
		t.Fatalf("ActiveWorkers = %d, want 1", snap.ActiveWorkers)
	}

	badge := stripANSI(renderStateBadge(StateBgCmd))
	if !strings.Contains(badge, "BG-CMD") {
		t.Fatalf("renderStateBadge(StateBgCmd) = %q, want BG-CMD", badge)
	}
	action := agentActionTextAt(snap.Agents[0], now)
	if action != "[2m] go test -race ./..." {
		t.Fatalf("agentActionTextAt = %q, want %q", action, "[2m] go test -race ./...")
	}

	var buf bytes.Buffer
	em := NewStatusEmitter(&buf)
	em.Emit(snap)
	out := buf.String()
	if !strings.Contains(out, "state=working") {
		t.Fatalf("expected StatusEmitter to map StateBgCmd to working, got %q", out)
	}
	wantB64 := base64.StdEncoding.EncodeToString([]byte("go test -race ./..."))
	if !strings.Contains(out, wantB64) {
		t.Fatalf("expected StatusEmitter msg to include base64(%q), got %q", "go test -race ./...", out)
	}
}

func TestFormatJSON_AndLatestStatus(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "board.jsonl")
	lines := []string{
		`{"seq":1,"agent":"cto-3","text":"@coordinator [status]\nepic: dash-scoping\nstatus: on_track\nnext: open PR","time":"2026-12-09 14:50:00"}`,
		`{"seq":2,"agent":"b1","text":"Working","time":"2026-12-09 14:51:00"}`,
		`{"seq":3,"agent":"b2","text":"Tests passing","time":"2026-12-09 14:52:00"}`,
		`{"seq":4,"agent":"b3","text":"Docs updated","time":"2026-12-09 14:53:00"}`,
		`{"seq":5,"agent":"b4","text":"Ready","time":"2026-12-09 14:54:00"}`,
	}
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, posts, _, _, latestStatus := loadSwarmBoard(boardPath, 3)
	if !strings.Contains(latestStatus, "epic: dash-scoping") || !strings.Contains(latestStatus, "next: open PR") {
		t.Fatalf("latestStatus did not preserve multi-line YAML body: %q", latestStatus)
	}

	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt:   now,
		BoardPosts:    posts,
		LatestStatus:  latestStatus,
		ActiveWorkers: 1,
		TotalWorkers:  1,
		Agents: []AgentSummary{
			{
				ID:         "b1",
				Name:       "dash-scoping-builder",
				Role:       "worker",
				State:      StateBgCmd,
				BgCmdDesc:  "go test ./...",
				BgCmdSince: now.Add(-45 * time.Second),
			},
		},
	}

	raw, err := FormatJSON(snap, JSONOptions{
		Session:   "FD-FlightDeck",
		Project:   "FlightDeck",
		Role:      "orchestrator",
		Workspace: "/repo/flightdeck",
	})
	if err != nil {
		t.Fatalf("FormatJSON failed: %v", err)
	}

	var decoded JSONSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded.Session != "FD-FlightDeck" || decoded.Project != "FlightDeck" || decoded.Role != "orchestrator" || decoded.Workspace != "/repo/flightdeck" {
		t.Fatalf("unexpected metadata in JSONSnapshot: %+v", decoded)
	}
	if decoded.State != "bg-cmd" {
		t.Fatalf("decoded.State = %q, want bg-cmd", decoded.State)
	}
	if decoded.ActiveWorkers != 1 || decoded.TotalWorkers != 1 || len(decoded.Agents) != 1 {
		t.Fatalf("unexpected worker counts: %+v", decoded)
	}
	if !strings.Contains(decoded.LatestStatus, "epic: dash-scoping") {
		t.Fatalf("decoded.LatestStatus = %q, want epic: dash-scoping", decoded.LatestStatus)
	}

	// Escalation takes precedence for overall state.
	snap.ActiveEscalation = &EscalationAlert{
		Seq:    6,
		Agent:  "cto-3",
		Tag:    "escalate",
		Reason: "Breaking API change",
	}
	rawEsc, err := FormatJSON(snap, JSONOptions{Session: "FD-FlightDeck"})
	if err != nil {
		t.Fatalf("FormatJSON with escalation failed: %v", err)
	}
	var decodedEsc JSONSnapshot
	if err := json.Unmarshal(rawEsc, &decodedEsc); err != nil {
		t.Fatal(err)
	}
	if decodedEsc.State != "approval_needed" {
		t.Fatalf("decodedEsc.State = %q, want approval_needed", decodedEsc.State)
	}
	if decodedEsc.Escalation == nil || decodedEsc.Escalation.Reason != "Breaking API change" {
		t.Fatalf("unexpected escalation in JSON: %+v", decodedEsc.Escalation)
	}
}

func TestExtractLatestStatusFromPosts_FencesAndDone(t *testing.T) {
	if got := extractLatestStatusFromPosts([]BoardPost{
		{Seq: 1, Summary: "@coordinator [status] ```yaml epic: alpha status: on_track ```"},
	}); got != "epic: alpha status: on_track" {
		t.Fatalf("got %q, want %q", got, "epic: alpha status: on_track")
	}

	if got := extractLatestStatusFromPosts([]BoardPost{
		{Seq: 1, Summary: "@coordinator [status] epic: alpha"},
		{Seq: 2, Summary: "@coordinator [done] PR #10 merged"},
	}); got != "" {
		t.Fatalf("expected [done] to supersede [status], got %q", got)
	}

	if got := extractLatestStatusFromPosts([]BoardPost{
		{Seq: 1, Summary: "@coordinator [done] PR #10 merged"},
		{Seq: 2, Summary: "@coordinator [status] ```\nepic: beta\n```"},
	}); got != "epic: beta" {
		t.Fatalf("expected newer [status] after [done] to display, got %q", got)
	}
}
