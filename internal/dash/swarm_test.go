package dash

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSwarmFile(t *testing.T, brainDir, coordID, relPath, content string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(brainDir, coordID, ".system_generated", relPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSwarmEnrichmentAndScoping(t *testing.T) {
	brain := t.TempDir()
	now := time.Date(2026, 12, 8, 15, 5, 0, 0, time.UTC)

	// Coordinator transcript: last step is PLANNER_RESPONSE with no tool calls -> StateWaiting.
	// Even though members.json says phase:"RUNNING", coordinator must keep transcript-derived StateWaiting.
	writeTranscript(t, brain, "coord-aaa", now.Add(-30*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:00:00Z","content":"Build quota dash"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T15:04:30Z","model":"gemini-pro-orchestrator-neon","input_tokens":5000,"cache_read_tokens":3000,"output_tokens":200,"tool_calls":[]}`,
	})

	// Worker 1: quota-dash (KILLED in members.json, even though transcript was recent)
	writeTranscript(t, brain, "work-qdash", now.Add(-40*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:00:10Z","content":"Implement quota parser"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T15:04:20Z","model":"gemini-4-hydrogen-medium","input_tokens":4000,"cache_read_tokens":2000,"output_tokens":150,"tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/internal/dash/quota.go\""}}]}`,
	})

	// Worker 2: quota-wire (RUNNING in members.json, working on live tool)
	writeTranscript(t, brain, "work-qwire", now.Add(-10*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:01:00Z","content":"Wire quota poller"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T15:04:50Z","model":"gemini-4-hydrogen-medium","input_tokens":3000,"cache_read_tokens":1000,"output_tokens":100,"tool_calls":[{"name":"run_command","args":{"toolSummary":"\"Unit test execution\""}}]}`,
	})

	// Worker 3: quota-ui (WAITING in members.json, no transcript written yet)
	// Should still appear with model fallback, WAITING state, task, and unread board count.

	// External unrelated conversation (active working) — must be excluded from Agents/Workers/RecentEvents.
	writeTranscript(t, brain, "ext-999", now.Add(-5*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:04:55Z","content":"Unrelated task"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-08T15:04:55Z","model":"gemini-4-hydrogen-high","input_tokens":99000,"cache_read_tokens":0,"output_tokens":9000,"tool_calls":[{"name":"read_file","args":{"Path":"\"/secret/external.txt\""}}]}`,
	})

	membersJSON := `{
  "title": "Quota Burn Rate",
  "members": {
    "coordinator": {
      "conversation_id": "coord-aaa",
      "role": "coordinator",
      "desired_state": "RUNNING",
      "applied_model": "gemini-pro-orchestrator-neon",
      "workspace_mode": "inherit",
      "phase": "RUNNING",
      "wake_mode": "working",
      "wait_since": 4,
      "last_read_seq": 4,
      "killed": false
    },
    "quota-dash": {
      "conversation_id": "work-qdash",
      "role": "worker",
      "desired_state": "KILLED",
      "applied_model": "gemini-4-hydrogen-medium",
      "workspace_mode": "share",
      "phase": "KILLED",
      "wake_mode": "working",
      "wait_since": 2,
      "last_read_seq": 2,
      "killed": true
    },
    "quota-wire": {
      "conversation_id": "work-qwire",
      "role": "worker",
      "desired_state": "RUNNING",
      "applied_model": "gemini-4-hydrogen-medium",
      "workspace_mode": "share",
      "phase": "RUNNING",
      "wake_mode": "working",
      "wait_since": 3,
      "last_read_seq": 3,
      "killed": false
    },
    "quota-ui": {
      "conversation_id": "work-qui",
      "role": "worker",
      "desired_state": "RUNNING",
      "model": "gemini-4-hydrogen-low",
      "workspace_mode": "share",
      "phase": "WAITING",
      "wake_mode": "waiting",
      "wait_since": 1,
      "last_read_seq": 1,
      "killed": false
    }
  }
}`
	writeSwarmFile(t, brain, "coord-aaa", "swarm/members.json", membersJSON, now)

	planJSON := `{
  "goal": {"title": "Quota Title", "line": "Track 5h/weekly quota burn rate and depletion ETA"},
  "tasks": {
    "quota-dash": "Implement quota parser",
    "quota-wire": "Wire poller into main",
    "quota-ui": "Render quota bar"
  },
  "threads": [{"id": "t1", "title": "Core", "goal": "Core quota", "tasks": ["quota-dash", "quota-wire"]}]
}`
	writeSwarmFile(t, brain, "coord-aaa", "swarm/plan.json", planJSON, now)

	boardJSONL := strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@all Start quota work","time":"2026-12-08 15:00:05","kind":"brief"}`,
		`{"seq":2,"agent":"quota-dash","text":"@coordinator   [done]   parser ready\nsecond line ignored","time":"2026-12-08 15:02:10"}`,
		`{"seq":3,"agent":"quota-wire","text":"@coordinator Wiring poller now","time":"2026-12-08T15:03:20Z"}`,
		`{"seq":4,"agent":"quota-dash","text":"@coordinator [done] all quota tests passing with high coverage and clean output","time":"2026-12-08 15:04:22","kind":"report"}`,
	}, "\n") + "\n"
	writeSwarmFile(t, brain, "coord-aaa", "swarm/board.jsonl", boardJSONL, now)

	snap := ScanBrain(ScanOptions{
		BrainDir: brain,
		Since:    now.Add(-10 * time.Minute),
		Now:      now,
	})

	if snap.SwarmTitle != "Quota Burn Rate" {
		t.Fatalf("expected SwarmTitle 'Quota Burn Rate', got %q", snap.SwarmTitle)
	}
	if snap.SwarmGoal != "Track 5h/weekly quota burn rate and depletion ETA" {
		t.Fatalf("unexpected SwarmGoal: %q", snap.SwarmGoal)
	}
	if snap.BoardHead != 4 {
		t.Fatalf("expected BoardHead 4, got %d", snap.BoardHead)
	}
	if len(snap.BoardPosts) != 3 {
		t.Fatalf("expected 3 capped BoardPosts, got %d", len(snap.BoardPosts))
	}
	// Newest-first ordering by Seq desc
	if snap.BoardPosts[0].Seq != 4 || snap.BoardPosts[1].Seq != 3 || snap.BoardPosts[2].Seq != 2 {
		t.Fatalf("unexpected BoardPosts order: %+v", snap.BoardPosts)
	}
	if snap.BoardPosts[2].Summary != "@coordinator [done] parser ready" {
		t.Fatalf("expected collapsed first-line summary, got %q", snap.BoardPosts[2].Summary)
	}

	// Cross-session scoping: external session excluded from Agents and totals, counted in ExternalSessions/ExternalActive.
	if snap.ExternalSessions != 1 || snap.ExternalActive != 1 {
		t.Fatalf("expected 1 external session (1 active), got %d (%d active)", snap.ExternalSessions, snap.ExternalActive)
	}
	if snap.TotalWorkers != 3 || snap.ActiveWorkers != 1 || snap.WaitingWorkers != 1 {
		t.Fatalf("expected 1 working, 1 waiting / 3 total workers, got %d working, %d waiting / %d total", snap.ActiveWorkers, snap.WaitingWorkers, snap.TotalWorkers)
	}
	for _, ev := range snap.RecentEvents {
		if strings.Contains(ev.Summary, "external.txt") {
			t.Fatalf("external event leaked into RecentEvents: %+v", ev)
		}
	}
	// Tokens must exclude external session's 99000 input tokens.
	if snap.TotalInput != 12000 {
		t.Fatalf("expected TotalInput 12000 (excluding external), got %d", snap.TotalInput)
	}

	byName := map[string]AgentSummary{}
	for _, a := range snap.Agents {
		byName[a.Name] = a
	}
	if len(byName) != 4 {
		t.Fatalf("expected 4 agents (Chief + 3 workers), got %d: %+v", len(byName), snap.Agents)
	}

	// Coordinator keeps transcript-derived StateWaiting despite phase:"RUNNING"
	if chief := byName["Chief of Staff"]; chief.State != StateWaiting || chief.Role != "chief" {
		t.Fatalf("expected Chief of Staff waiting, got %+v", chief)
	}
	// quota-wire is RUNNING -> StateWorking, unread = 4 - 3 = 1
	if w := byName["quota-wire"]; w.State != StateWorking || w.UnreadBoard != 1 || w.WorkspaceMode != "share" {
		t.Fatalf("unexpected quota-wire: %+v", w)
	}
	// quota-ui is WAITING without transcript -> StateWaiting, model fallback, unread = 4 - 1 = 3
	if w := byName["quota-ui"]; w.State != StateWaiting || w.Model != "gemini-4-hydrogen-low" || w.UnreadBoard != 3 {
		t.Fatalf("unexpected quota-ui: %+v", w)
	}
	// quota-dash is KILLED -> StateKilled, unread = 0
	if w := byName["quota-dash"]; w.State != StateKilled || w.UnreadBoard != 0 || w.Task != "Implement quota parser" {
		t.Fatalf("unexpected quota-dash: %+v", w)
	}

	out := Render(snap, RenderOptions{Session: "BS-App", Width: 80, BlinktActive: true})
	plain := stripANSI(out)

	for _, want := range []string{
		"Goal: Track 5h/weekly quota burn rate",
		"(+1 ext, 1 act)",
		"quota-wire",
		"quota-ui",
		"quota-dash",
		"✕ KILLED  ",
		"[*1] cmd: Unit test",    // working worker shows live tool action + unread badge
		"[*3] Render quota bar",  // waiting worker shows task + unread badge
		"Implement quota parser", // killed worker shows task
		"SWARM BOARD (#4)",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered output missing %q:\n%s", want, plain)
		}
	}

	// Verify every Goal / SWARM BOARD / RECENT EVENTS line is <= 80 visible chars when Width == 80.
	inBoardOrEvents := false
	for _, line := range strings.Split(strings.TrimSuffix(plain, "\n"), "\n") {
		if strings.HasPrefix(line, "SWARM BOARD") || strings.HasPrefix(line, "RECENT EVENTS") {
			inBoardOrEvents = true
		}
		if strings.HasPrefix(line, "Goal:") || inBoardOrEvents {
			if n := len([]rune(line)); n > 80 {
				t.Errorf("line exceeds 80 visible chars (%d): %q", n, line)
			}
		}
	}
}

func TestSubagentsFallbackAndMalformedFiles(t *testing.T) {
	brain := t.TempDir()
	now := time.Date(2026, 12, 8, 15, 10, 0, 0, time.UTC)

	// Coordinator with malformed swarm files (must be ignored gracefully)
	writeTranscript(t, brain, "coord-bad", now.Add(-20*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:09:00Z","content":"Run subagent"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T15:09:40Z","model":"gemini-pro-orchestrator-neon","tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"verifier\""}}]}`,
	})
	writeSwarmFile(t, brain, "coord-bad", "swarm/members.json", `{not valid json`, now)
	writeSwarmFile(t, brain, "coord-bad", "subagents/sub-1.json", `{"conversationId":"sub-111","subagentDescriptor":{"typeName":"worker","role":"Swarm Worker (quota-dash)"},"state":"SUBAGENT_STATE_KILLED"}`, now)
	writeSwarmFile(t, brain, "coord-bad", "subagents/broken.json", `{broken`, now)

	writeTranscript(t, brain, "sub-111", now.Add(-15*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T15:09:10Z","content":"Verify output"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T15:09:45Z","model":"gemini-4-hydrogen-medium","tool_calls":[]}`,
	})

	snap := ScanBrain(ScanOptions{
		BrainDir: brain,
		Since:    now.Add(-10 * time.Minute),
		Now:      now,
	})

	if len(snap.Agents) != 2 {
		t.Fatalf("expected 2 agents in fallback mode, got %d", len(snap.Agents))
	}
	if snap.Agents[1].Name != "quota-dash" || snap.Agents[1].State != StateKilled {
		t.Fatalf("expected subagent enrichment (quota-dash, killed), got %+v", snap.Agents[1])
	}
}

func TestSwarmWaitPreservesLastActionAndLastInputTokens(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 10, 0, 0, time.UTC)
	convID := "conv-worker-wait"

	writeTranscript(t, brainDir, convID, now, []string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-09T12:08:00Z","content":"implement polish"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:09:00Z","model":"gemini-4-hydrogen-medium","input_tokens":150000,"output_tokens":400,"tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/internal/dash/render.go\""}}]}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:09:30Z","model":"gemini-4-hydrogen-medium","input_tokens":165000,"output_tokens":100,"tool_calls":[{"name":"swarm_wait","args":{"since":"3"}}]}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:09:45Z","model":"gemini-4-hydrogen-medium","input_tokens":0,"output_tokens":0,"tool_calls":[]}`,
	})

	snap := ScanBrain(ScanOptions{BrainDir: brainDir, Now: now})
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}
	a := snap.Agents[0]
	if a.LastAction != "edit_file: render.go" {
		t.Fatalf("LastAction = %q, want %q (swarm_wait must not overwrite)", a.LastAction, "edit_file: render.go")
	}
	if a.ToolCalls != 2 {
		t.Fatalf("ToolCalls = %d, want 2", a.ToolCalls)
	}
	if a.LastInputTokens != 165000 {
		t.Fatalf("LastInputTokens = %d, want 165000 (trailing 0 must not wipe)", a.LastInputTokens)
	}
	if a.InputTokens != 315000 {
		t.Fatalf("InputTokens = %d, want 315000 (cumulative)", a.InputTokens)
	}
}

func TestWorkerLastActionBoardFallback(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 15, 0, 0, time.UTC)

	coordID := "coord-fallback"
	wDoneID := "worker-done"
	wTaskID := "worker-task"
	wWorkID := "worker-work"

	writeTranscript(t, brainDir, coordID, now, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:14:00Z","model":"gemini-4-neon-high","tool_calls":[]}`,
	})
	writeTranscript(t, brainDir, wDoneID, now.Add(-1*time.Minute), []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:13:00Z","model":"gemini-4-hydrogen-medium","tool_calls":[{"name":"run_command","args":{"toolSummary":"\"go test\""}},{"name":"swarm_wait","args":{"since":"1"}}]}`,
	})
	writeTranscript(t, brainDir, wTaskID, now.Add(-1*time.Minute), []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T12:13:10Z","model":"gemini-4-hydrogen-medium","tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/README.md\""}}]}`,
	})
	writeTranscript(t, brainDir, wWorkID, now, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-09T12:14:55Z","model":"gemini-4-hydrogen-medium","tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/internal/dash/swarm.go\""}}]}`,
	})

	membersJSON := `{
  "title": "Board Fallback",
  "members": {
    "coordinator": {"conversation_id": "` + coordID + `", "role": "coordinator", "phase": "WAITING"},
    "w-done": {"conversation_id": "` + wDoneID + `", "role": "worker", "phase": "WAITING", "last_read_seq": 5},
    "w-task": {"conversation_id": "` + wTaskID + `", "role": "worker", "phase": "WAITING", "last_read_seq": 5},
    "w-work": {"conversation_id": "` + wWorkID + `", "role": "worker", "phase": "WORKING", "last_read_seq": 5}
  }
}`
	writeSwarmFile(t, brainDir, coordID, "swarm/members.json", membersJSON, now)

	planJSON := `{"goal": {"title": "Test fallback"}, "tasks": {"w-task": "Assigned plan task"}}`
	writeSwarmFile(t, brainDir, coordID, "swarm/plan.json", planJSON, now)

	// Put w-done's [done] post at seq 2, pushed past top-3 BoardPosts by seqs 3, 4, 5.
	boardJSONL := strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@w-done start","time":"2026-12-09 12:10:00","kind":"brief"}`,
		`{"seq":2,"agent":"w-done","text":"@cto [done] PR #42 ready\nDetails here","time":"2026-12-09 12:11:00"}`,
		`{"seq":3,"agent":"coordinator","text":"msg 3","time":"2026-12-09 12:12:00"}`,
		`{"seq":4,"agent":"coordinator","text":"msg 4","time":"2026-12-09 12:13:00"}`,
		`{"seq":5,"agent":"coordinator","text":"msg 5","time":"2026-12-09 12:14:00"}`,
	}, "\n") + "\n"
	writeSwarmFile(t, brainDir, coordID, "swarm/board.jsonl", boardJSONL, now)

	snap := ScanBrain(ScanOptions{BrainDir: brainDir, Now: now})
	if len(snap.BoardPosts) != 3 {
		t.Fatalf("expected 3 truncated BoardPosts, got %d", len(snap.BoardPosts))
	}

	byName := map[string]AgentSummary{}
	for _, a := range snap.Agents {
		byName[a.Name] = a
	}

	if got := agentActionText(byName["w-done"]); got != "@cto [done] PR #42 ready" {
		t.Fatalf("w-done action = %q, want %q", got, "@cto [done] PR #42 ready")
	}
	if got := agentActionText(byName["w-task"]); got != "Assigned plan task" {
		t.Fatalf("w-task action = %q, want %q", got, "Assigned plan task")
	}
	if got := agentActionText(byName["w-work"]); got != "edit_file: swarm.go" {
		t.Fatalf("w-work action = %q, want %q", got, "edit_file: swarm.go")
	}
}

func TestInheritBuilderBadge(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 15, 0, 0, time.UTC)
	brainDir := t.TempDir()
	coordID := "coord-inherit"

	writeTranscript := func(convID, body string) {
		p := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, now, now)
	}

	writeTranscript(coordID, `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:00Z","status":"WAITING","tool_calls":[{"name":"swarm","args":{"action":"title","title":"Inherit Signals"}}]}`+"\n")
	writeTranscript("cto-conv", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:10Z","status":"RUNNING","tool_calls":[{"name":"read_file","args":{"Path":"/repo/README.md"}}]}`+"\n")
	writeTranscript("cto2-conv", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:12Z","status":"WAITING","tool_calls":[{"name":"swarm_wait","args":{}}]}`+"\n")
	writeTranscript("w-inherit-work", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:20Z","status":"RUNNING","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/a.go"}}]}`+"\n")
	writeTranscript("w-inherit-wait", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:25Z","status":"WAITING","tool_calls":[{"name":"swarm_wait","args":{}}]}`+"\n")
	writeTranscript("w-share-work", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:30Z","status":"RUNNING","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/b.go"}}]}`+"\n")
	writeTranscript("w-inherit-killed", `{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T12:14:35Z","status":"DONE","tool_calls":[{"name":"post_message","args":{"text":"done"}}]}`+"\n")

	membersJSON := `{
  "title": "Inherit Signals",
  "members": {
    "coordinator": {"conversation_id":"coord-inherit","role":"coordinator","desired_state":"RUNNING","workspace_mode":"inherit","phase":"WAITING","killed":false},
    "cto": {"conversation_id":"cto-conv","role":"worker","desired_state":"RUNNING","workspace_mode":"inherit","phase":"RUNNING","killed":false},
    "cto-2": {"conversation_id":"cto2-conv","role":"worker","desired_state":"RUNNING","workspace_mode":"inherit","phase":"WAITING","killed":false},
    "w-inherit-work": {"conversation_id":"w-inherit-work","role":"worker","desired_state":"RUNNING","workspace_mode":"inherit","phase":"RUNNING","killed":false},
    "w-inherit-wait": {"conversation_id":"w-inherit-wait","role":"worker","desired_state":"RUNNING","workspace_mode":"inherit","phase":"WAITING","killed":false},
    "w-share-work": {"conversation_id":"w-share-work","role":"worker","desired_state":"RUNNING","workspace_mode":"share","phase":"RUNNING","killed":false},
    "w-inherit-killed": {"conversation_id":"w-inherit-killed","role":"worker","desired_state":"KILLED","workspace_mode":"inherit","phase":"KILLED","killed":true}
  }
}`
	writeSwarmFile(t, brainDir, coordID, "swarm/members.json", membersJSON, now)

	snap := ScanBrain(ScanOptions{BrainDir: brainDir, Now: now})
	byName := map[string]AgentSummary{}
	for _, a := range snap.Agents {
		byName[a.Name] = a
	}

	if isInheritBuilder(byName["cto"]) {
		t.Fatalf("expected cto not to be flagged as inherit builder: %+v", byName["cto"])
	}
	if isInheritBuilder(byName["cto-2"]) {
		t.Fatalf("expected cto-2 not to be flagged as inherit builder: %+v", byName["cto-2"])
	}
	if !isInheritBuilder(byName["w-inherit-work"]) {
		t.Fatalf("expected working inherit builder to be flagged: %+v", byName["w-inherit-work"])
	}
	if !isInheritBuilder(byName["w-inherit-wait"]) {
		t.Fatalf("expected waiting inherit builder to be flagged: %+v", byName["w-inherit-wait"])
	}
	if isInheritBuilder(byName["w-share-work"]) {
		t.Fatalf("expected share builder not to be flagged: %+v", byName["w-share-work"])
	}
	if isInheritBuilder(byName["w-inherit-killed"]) {
		t.Fatalf("expected killed inherit builder not to be flagged: %+v", byName["w-inherit-killed"])
	}
	if isInheritBuilder(AgentSummary{Role: "worker", State: StateIdle, WorkspaceMode: "inherit"}) {
		t.Fatal("expected idle inherit builder not to be flagged")
	}

	gotWork := renderAgentAction(byName["w-inherit-work"], 40)
	if !strings.Contains(gotWork, ansiDim+ansiYellow+"[inherit]"+ansiReset) {
		t.Fatalf("expected dim yellow [inherit] badge in %q", gotWork)
	}
	gotCTO := stripANSI(renderAgentAction(byName["cto"], 40))
	if strings.Contains(gotCTO, "[inherit]") {
		t.Fatalf("did not expect [inherit] badge for cto in %q", gotCTO)
	}

	out := Render(snap, RenderOptions{Session: "BS-App", Width: 80})
	assertAllLinesWithinWidth(t, out, 80)
}

func TestDetectActiveEscalation(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	t.Run("escalate and approval with leading mentions and case insensitivity", func(t *testing.T) {
		esc := DetectActiveEscalation([]BoardPost{
			{Seq: 1, Time: t0, Agent: "cto-4", Summary: "@coordinator: [ESCALATE] security/secrets rotation needed"},
		})
		if esc == nil {
			t.Fatal("expected active escalation")
		}
		if esc.Tag != "escalate" || esc.Seq != 1 || esc.Agent != "cto-4" || esc.Reason != "security/secrets rotation needed" {
			t.Fatalf("unexpected escalation: %+v", esc)
		}

		app := DetectActiveEscalation([]BoardPost{
			{Seq: 2, Time: t0, Agent: "cto", Summary: "@coordinator, @all **[Approval]** — Breaking API change"},
		})
		if app == nil {
			t.Fatal("expected active approval escalation")
		}
		if app.Tag != "approval" || app.Reason != "Breaking API change" {
			t.Fatalf("unexpected approval alert: %+v", app)
		}

		emptyReason := DetectActiveEscalation([]BoardPost{
			{Seq: 3, Time: t0, Agent: "cto", Summary: "[escalate]   "},
		})
		if emptyReason == nil || emptyReason.Reason != "Approval required" {
			t.Fatalf("expected fallback reason, got %+v", emptyReason)
		}
	})

	t.Run("cleared by resolved approved or done and re-escalated", func(t *testing.T) {
		for _, clearTag := range []string{"[resolved]", "@cto-4 [APPROVED] go ahead", "[Done] merged"} {
			posts := []BoardPost{
				{Seq: 2, Time: t0.Add(time.Minute), Agent: "coordinator", Summary: clearTag},
				{Seq: 1, Time: t0, Agent: "cto-4", Summary: "@coordinator [escalate] infra/CI change"},
			}
			if got := DetectActiveEscalation(posts); got != nil {
				t.Fatalf("expected %q to clear escalation, got %+v", clearTag, got)
			}
		}

		reEsc := DetectActiveEscalation([]BoardPost{
			{Seq: 3, Time: t0.Add(2 * time.Minute), Agent: "cto-4", Summary: "@coordinator [approval] Scope trade-off on PR #19"},
			{Seq: 2, Time: t0.Add(time.Minute), Agent: "coordinator", Summary: "[approved] PR #18"},
			{Seq: 1, Time: t0, Agent: "cto-4", Summary: "@coordinator [escalate] PR #18"},
		})
		if reEsc == nil || reEsc.Seq != 3 || reEsc.Tag != "approval" {
			t.Fatalf("expected re-escalation at seq 3, got %+v", reEsc)
		}
	})

	t.Run("does not false-trigger mid-sentence", func(t *testing.T) {
		got := DetectActiveEscalation([]BoardPost{
			{Seq: 1, Time: t0, Agent: "builder", Summary: "Implemented [escalate] banner rendering"},
			{Seq: 2, Time: t0.Add(time.Second), Agent: "cto", Summary: "@builder nice work on [approval] tests"},
		})
		if got != nil {
			t.Fatalf("expected no escalation for mid-sentence tags, got %+v", got)
		}
	})
}

func TestLoadSwarmBoard_UnresolvedEscalationSurvivesTruncation(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "board.jsonl")
	lines := []string{
		`{"seq":1,"agent":"cto-4","text":"@coordinator [escalate] PR #16 touches auth middleware","time":"2026-12-09 10:00:00"}`,
		`{"seq":2,"agent":"b1","text":"Working on tests","time":"2026-12-09 10:01:00"}`,
		`{"seq":3,"agent":"b2","text":"Updated docs","time":"2026-12-09 10:02:00"}`,
		`{"seq":4,"agent":"b3","text":"Lint clean","time":"2026-12-09 10:03:00"}`,
		`{"seq":5,"agent":"b4","text":"Ready for review","time":"2026-12-09 10:04:00"}`,
	}
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	head, posts, _, activeEsc, _ := loadSwarmBoard(boardPath, 3)
	if head != 5 {
		t.Fatalf("head = %d, want 5", head)
	}
	if len(posts) != 3 {
		t.Fatalf("len(posts) = %d, want 3", len(posts))
	}
	if activeEsc == nil || activeEsc.Seq != 1 || activeEsc.Agent != "cto-4" {
		t.Fatalf("expected unresolved escalation from seq 1 to survive truncation, got %+v", activeEsc)
	}
}

func TestLoadSwarmBoard_StatusFenceStrippingAndDoneSuperseding(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "board.jsonl")

	// 1. Markdown yaml fences are stripped and whitespace normalised.
	lines := []string{
		`{"seq":1,"agent":"cto-4","text":"@coordinator [status]\n` + "```yaml\\n" + `epic: v0.3.0\nstatus: on_track\nnext: open PR\n` + "```" + `","time":"2026-12-09 10:00:00"}`,
	}
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, got := loadSwarmBoard(boardPath, 10)
	if strings.Contains(got, "```") || strings.Contains(got, "yaml") {
		t.Fatalf("expected fences stripped from LatestStatus, got %q", got)
	}
	if got != "epic: v0.3.0 status: on_track next: open PR" {
		t.Fatalf("LatestStatus = %q, want %q", got, "epic: v0.3.0 status: on_track next: open PR")
	}

	// 2. Newer [done] supersedes earlier [status], clearing LatestStatus.
	lines = append(lines, `{"seq":2,"agent":"cto-4","text":"@coordinator [done] PR #40 merged","time":"2026-12-09 10:10:00"}`)
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, got = loadSwarmBoard(boardPath, 10)
	if got != "" {
		t.Fatalf("expected [done] to clear LatestStatus, got %q", got)
	}

	// 3. Newer [status] after an older [done] still displays (with ```yml stripped).
	lines = append(lines, `{"seq":3,"agent":"cto-5","text":"@coordinator [status]\n`+"```yml\\n"+`epic: next-epic\nstatus: on_track\n`+"```"+`","time":"2026-12-09 10:20:00"}`)
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, got = loadSwarmBoard(boardPath, 10)
	if got != "epic: next-epic status: on_track" {
		t.Fatalf("LatestStatus after new epic = %q, want %q", got, "epic: next-epic status: on_track")
	}
}

func TestLoadSwarmBoardWithCache_IncrementalAndTruncation(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "board.jsonl")
	cache := NewBoardTailCache()

	line1 := `{"seq":1,"agent":"b1","text":"[critic:pass] task-1 ok","time":"2026-12-10 10:00:00"}`
	if err := os.WriteFile(boardPath, []byte(line1+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head, posts, _, _, _ := loadSwarmBoardWithCache(boardPath, 10, cache)
	if head != 1 || len(posts) != 1 || posts[0].EventTag != "critic:pass" {
		t.Fatalf("initial read: head=%d posts=%+v", head, posts)
	}

	// Append a second line; incremental read should pick up seq 2.
	f, err := os.OpenFile(boardPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line2 := `{"seq":2,"agent":"cto","text":"@b1 [mq:batch] queued PR #42","time":"2026-12-10 10:01:00"}`
	if _, err := f.WriteString(line2 + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	head, posts, _, _, _ = loadSwarmBoardWithCache(boardPath, 10, cache)
	if head != 2 || len(posts) != 2 || posts[0].EventTag != "mq:batch" {
		t.Fatalf("incremental read: head=%d posts=%+v", head, posts)
	}

	// Truncate file to smaller size; cache must reset safely.
	lineNew := `{"seq":1,"agent":"b2","text":"[mq:ejected] PR #99 conflict","time":"2026-12-10 10:02:00"}`
	if err := os.WriteFile(boardPath, []byte(lineNew+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head, posts, _, _, _ = loadSwarmBoardWithCache(boardPath, 10, cache)
	if head != 1 || len(posts) != 1 || posts[0].EventTag != "mq:ejected" || posts[0].Agent != "b2" {
		t.Fatalf("after truncation: head=%d posts=%+v", head, posts)
	}
}

func TestParseBoardEventTag_CriticAndMQ(t *testing.T) {
	cases := []struct {
		summary string
		wantTag string
	}{
		{"@cto [critic:pass] all checks green", "critic:pass"},
		{"@b1 [critic:fail] assertion failed", "critic:fail"},
		{"[mq:batch] batch-1 running", "mq:batch"},
		{"@b2 [mq:ejected] merge conflict in foo.go", "mq:ejected"},
		{"@coordinator [escalate] breaking change", ""},
		{"@coordinator [done] finished", ""},
	}
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "board.jsonl")
	var lines []string
	for i, tc := range cases {
		lines = append(lines, fmt.Sprintf(`{"seq":%d,"agent":"b1","text":%q,"time":"2026-12-10 10:00:00"}`, i+1, tc.summary))
	}
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, gotPosts, _, _, _ := loadSwarmBoard(boardPath, 10)
	if len(gotPosts) != len(cases) {
		t.Fatalf("got %d posts, want %d", len(gotPosts), len(cases))
	}
	for _, p := range gotPosts {
		want := cases[p.Seq-1].wantTag
		if p.EventTag != want {
			t.Errorf("seq %d (%q): EventTag = %q, want %q", p.Seq, cases[p.Seq-1].summary, p.EventTag, want)
		}
	}

	// Ensure Critic/MQ tags do not disrupt DetectActiveEscalation.
	posts := []BoardPost{
		{Seq: 1, Agent: "cto", Summary: "@coordinator [escalate] needs review"},
		{Seq: 2, Agent: "critic", Summary: "@cto [critic:pass] task-1"},
		{Seq: 3, Agent: "mq", Summary: "@cto [mq:batch] batch-1"},
	}
	esc := DetectActiveEscalation(posts)
	if esc == nil || esc.Seq != 1 {
		t.Fatalf("expected active escalation seq 1 preserved, got %+v", esc)
	}
}

func TestIsCTOName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"cto", true},
		{"CTO", true},
		{" cto-2 ", true},
		{"cto-15", true},
		{"cto-rotation-builder", false},
		{"cto-helper", false},
		{"cto-", false},
		{"cto-2-fix", false},
		{"cto_1", false},
		{"builder-1", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isCTOName(tc.name); got != tc.want {
			t.Errorf("isCTOName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
