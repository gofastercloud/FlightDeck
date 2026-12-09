package dash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScanClaude_AgentTeamsFullFixtureAndRender(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/tmp/flightdeck-repo"
	worktreeDir := filepath.Join(workdir, ".claude", "worktrees", "builder-1")
	teamID := "flightdeck-team"

	now := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	tsRecent := now.Add(-30 * time.Second).Format(time.RFC3339Nano)
	tsOlder := now.Add(-2 * time.Minute).Format(time.RFC3339Nano)

	// 1. Team config with unix ms createdAt and RFC3339 joinedAt.
	teamDir := filepath.Join(claudeDir, "teams", teamID)
	if err := os.MkdirAll(filepath.Join(teamDir, "inboxes"), 0o755); err != nil {
		t.Fatal(err)
	}
	configJSON := `{
		"name": "FlightDeck Claude Swarm",
		"description": "Deliver Agent Teams dashboard enrichment",
		"createdAt": 1796824800000,
		"leadAgentId": "lead-001",
		"leadSessionId": "sess-lead",
		"members": [
			{
				"agentId": "shared-001",
				"name": "builder-shared",
				"agentType": "general-purpose",
				"model": "claude-sonnet-4-6",
				"joinedAt": "` + tsOlder + `",
				"cwd": "` + workdir + `",
				"sessionId": "sess-shared",
				"isActive": true
			},
			{
				"agentId": "wt-001",
				"name": "builder-worktree",
				"agentType": "general-purpose",
				"model": "claude-sonnet-4-6",
				"joinedAt": 1796824810000,
				"cwd": "` + worktreeDir + `",
				"sessionId": "sess-wt",
				"isActive": true
			},
			{
				"agentId": "cto-001",
				"name": "cto",
				"agentType": "general-purpose",
				"model": "claude-opus-4-6",
				"joinedAt": 1796824805000,
				"cwd": "` + workdir + `",
				"sessionId": "sess-cto",
				"isActive": true
			},
			{
				"agentId": "lead-001",
				"name": "team-lead",
				"agentType": "team-lead",
				"model": "claude-opus-4-6",
				"joinedAt": 1796824800000,
				"cwd": "` + workdir + `"
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(teamDir, "config.json"), []byte(configJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Transcripts in BOTH main workdir project dir AND worktree project dir, plus an external session.
	mainProjDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir))
	wtProjDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(worktreeDir))
	if err := os.MkdirAll(mainProjDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtProjDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(dir, file, sessID, agentName, cwd, model, stopReason, toolName string) {
		lines := []string{
			`{"type":"user","sessionId":"` + sessID + `","cwd":"` + cwd + `","timestamp":"` + tsOlder + `","agentName":"` + agentName + `","teamName":"` + teamID + `","message":{"role":"user","content":"Execute assigned slice"}}`,
			`{"type":"assistant","sessionId":"` + sessID + `","cwd":"` + cwd + `","timestamp":"` + tsRecent + `","agentName":"` + agentName + `","teamName":"` + teamID + `","message":{"id":"msg_` + sessID + `","role":"assistant","model":"` + model + `","stop_reason":"` + stopReason + `","content":[{"type":"tool_use","id":"tu_` + sessID + `","name":"` + toolName + `","input":{"file_path":"` + filepath.Join(cwd, "main.go") + `"}}],"usage":{"input_tokens":120,"cache_creation_input_tokens":30,"cache_read_input_tokens":500,"output_tokens":45}}}`,
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeTranscript(mainProjDir, "sess-lead.jsonl", "sess-lead", "team-lead", workdir, "claude-opus-4-6", "end_turn", "Read")
	writeTranscript(mainProjDir, "sess-cto.jsonl", "sess-cto", "cto", workdir, "claude-opus-4-6", "tool_use", "Read")
	writeTranscript(mainProjDir, "sess-shared.jsonl", "sess-shared", "builder-shared", workdir, "claude-sonnet-4-6", "tool_use", "Edit")
	writeTranscript(mainProjDir, "sess-ext.jsonl", "sess-ext", "other-cli", workdir, "claude-haiku-4-5", "tool_use", "Read")
	writeTranscript(wtProjDir, "sess-wt.jsonl", "sess-wt", "builder-worktree", worktreeDir, "claude-sonnet-4-6", "tool_use", "Edit")

	// 3. Tasks under tasks/<team-id>/*.json.
	tasksDir := filepath.Join(claudeDir, "tasks", teamID)
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	task1 := `{"id":"1","subject":"Implement team parser","description":"Parse config and tasks","activeForm":"Implementing team parser","status":"in_progress","owner":"builder-worktree"}`
	task2 := `{"id":"2","subject":"Write unit tests","description":"Add fixture tests","status":"pending","owner":"builder-shared"}`
	if err := os.WriteFile(filepath.Join(tasksDir, "1.json"), []byte(task1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "2.json"), []byte(task2), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Inboxes with read/unread, broadcast duplicate, and idle_notification noise.
	t1 := now.Add(-120 * time.Second).Format(time.RFC3339)
	t2 := now.Add(-60 * time.Second).Format(time.RFC3339)
	t3 := now.Add(-20 * time.Second).Format(time.RFC3339)

	broadcast := `{"from":"team-lead","text":"All builders use stdlib only","summary":"Stdlib only rule","timestamp":"` + t1 + `","read":true}`
	idleNoise := `{"from":"builder-shared","text":"{\"type\":\"idle_notification\",\"from\":\"builder-shared\",\"timestamp\":\"` + t2 + `\"}","timestamp":"` + t2 + `","read":false}`
	ctoMsg1 := `{"from":"builder-worktree","text":"PR branch ready for review","summary":"PR ready","timestamp":"` + t2 + `","read":false}`
	ctoMsg2 := `{"from":"builder-shared","text":"Shared worker tests started","timestamp":"` + t3 + `","read":false}`
	wtMsg := `{"from":"cto","text":"Rebase onto main and re-run tests","timestamp":"` + t3 + `","read":false}`

	if err := os.WriteFile(filepath.Join(teamDir, "inboxes", "team-lead.json"), []byte("["+broadcast+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(teamDir, "inboxes", "cto.json"), []byte("["+broadcast+","+idleNoise+","+ctoMsg1+","+ctoMsg2+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(teamDir, "inboxes", "builder-worktree.json"), []byte("["+broadcast+","+wtMsg+"]"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   workdir,
		Now:       now,
		Since:     now.Add(-1 * time.Hour),
	})

	if snap.Quota != nil {
		t.Fatalf("expected snap.Quota == nil, got %+v", snap.Quota)
	}
	if snap.SwarmTitle != "FlightDeck Claude Swarm" {
		t.Fatalf("SwarmTitle = %q, want %q", snap.SwarmTitle, "FlightDeck Claude Swarm")
	}
	if snap.SwarmGoal != "Deliver Agent Teams dashboard enrichment" {
		t.Fatalf("SwarmGoal = %q, want %q", snap.SwarmGoal, "Deliver Agent Teams dashboard enrichment")
	}
	if snap.BoardHead != 4 {
		t.Fatalf("BoardHead = %d, want 4 (deduplicated broadcast + 3 unique posts, idle filtered)", snap.BoardHead)
	}
	if len(snap.BoardPosts) != 3 {
		t.Fatalf("len(BoardPosts) = %d, want 3", len(snap.BoardPosts))
	}
	if snap.BoardPosts[0].Seq != 4 || snap.BoardPosts[2].Seq != 2 {
		t.Fatalf("expected newest-first BoardPosts seq 4..2, got %+v", snap.BoardPosts)
	}
	for _, p := range snap.BoardPosts {
		if strings.Contains(p.Summary, "idle_notification") {
			t.Fatalf("idle_notification leaked into BoardPosts: %+v", p)
		}
	}

	if snap.ExternalSessions != 1 || snap.ExternalActive != 1 {
		t.Fatalf("ExternalSessions=%d ExternalActive=%d, want 1/1", snap.ExternalSessions, snap.ExternalActive)
	}

	if len(snap.Agents) != 4 {
		t.Fatalf("len(Agents) = %d, want 4", len(snap.Agents))
	}
	if snap.Agents[0].Role != "chief" || snap.Agents[0].Name != "Chief of Staff" {
		t.Fatalf("Agents[0] = %+v, want chief / Chief of Staff", snap.Agents[0])
	}
	if snap.Agents[1].Role != "cto" || snap.Agents[1].Name != "cto" {
		t.Fatalf("Agents[1] = %+v, want cto / cto", snap.Agents[1])
	}

	byName := make(map[string]AgentSummary, len(snap.Agents))
	for _, a := range snap.Agents {
		byName[a.Name] = a
	}

	if byName["cto"].UnreadBoard != 2 {
		t.Fatalf("cto UnreadBoard = %d, want 2 (idle_notification excluded)", byName["cto"].UnreadBoard)
	}
	if byName["builder-worktree"].UnreadBoard != 1 {
		t.Fatalf("builder-worktree UnreadBoard = %d, want 1", byName["builder-worktree"].UnreadBoard)
	}
	if byName["builder-worktree"].Task != "Implementing team parser" {
		t.Fatalf("builder-worktree Task = %q, want %q", byName["builder-worktree"].Task, "Implementing team parser")
	}
	if byName["builder-worktree"].WorkspaceMode != "worktree" {
		t.Fatalf("builder-worktree WorkspaceMode = %q, want worktree", byName["builder-worktree"].WorkspaceMode)
	}
	if byName["builder-shared"].Task != "Write unit tests" {
		t.Fatalf("builder-shared Task = %q, want %q", byName["builder-shared"].Task, "Write unit tests")
	}
	if byName["builder-shared"].WorkspaceMode != "inherit" {
		t.Fatalf("builder-shared WorkspaceMode = %q, want inherit", byName["builder-shared"].WorkspaceMode)
	}

	// Render parity across all 3 responsive tiers.
	for _, width := range []int{120, 80, 50} {
		out := Render(snap, RenderOptions{Session: "FD", Width: width})
		plain := stripANSI(out)

		if !strings.Contains(plain, "Goal:") {
			t.Errorf("width %d: rendered output missing Goal:\n%s", width, plain)
		}
		if strings.Contains(plain, "Quota") {
			t.Errorf("width %d: rendered output unexpectedly contains Quota section", width)
		}

		if width >= 80 {
			for _, want := range []string{"SWARM BOARD", "[*2]", "[*1]", "[inherit]", "  builder-sh", "  builder-wo"} {
				if !strings.Contains(plain, want) {
					t.Errorf("width %d: rendered output missing %q\n%s", width, want, plain)
				}
			}
		} else {
			if !strings.Contains(plain, "(narrow:") {
				t.Errorf("width %d: expected narrow hint in output:\n%s", width, plain)
			}
		}

		for _, line := range strings.Split(plain, "\n") {
			if strings.Contains(line, "builder-wo") && strings.Contains(line, "[inherit]") {
				t.Errorf("width %d: builder-worktree should not have [inherit]: %q", width, line)
			}
			if strings.Contains(line, "cto") && strings.Contains(line, "[inherit]") {
				t.Errorf("width %d: cto should not have [inherit]: %q", width, line)
			}
			if vw := visibleWidth(line); vw > width {
				t.Errorf("width %d: line visibleWidth %d exceeds width: %q", width, vw, line)
			}
		}
	}
}

func TestScanClaude_TeamsMissingOrMalformedFallback(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/tmp/fallback-repo"
	projDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	ts := now.Add(-30 * time.Second).Format(time.RFC3339Nano)
	trLine := `{"type":"assistant","sessionId":"sess-solo","cwd":"` + workdir + `","timestamp":"` + ts + `","message":{"id":"m1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":5}}}`
	if err := os.WriteFile(filepath.Join(projDir, "sess-solo.jsonl"), []byte(trLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: teams/ directory missing.
	snap1 := ScanClaude(ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: workdir, Now: now})
	if len(snap1.Agents) != 1 || snap1.Agents[0].Role != "chief" {
		t.Fatalf("expected fallback chief agent when teams/ missing, got %+v", snap1.Agents)
	}
	if snap1.SwarmTitle != "" || snap1.Quota != nil {
		t.Fatalf("unexpected SwarmTitle=%q or Quota=%v", snap1.SwarmTitle, snap1.Quota)
	}

	// Case 2: malformed config.json under teams/bad-team/.
	badTeamDir := filepath.Join(claudeDir, "teams", "bad-team")
	if err := os.MkdirAll(badTeamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badTeamDir, "config.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap2 := ScanClaude(ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: workdir, Now: now})
	if len(snap2.Agents) != 1 || snap2.Agents[0].Role != "chief" {
		t.Fatalf("expected fallback chief agent when config.json malformed, got %+v", snap2.Agents)
	}
}

func TestScanClaude_TeamSelectionTieBreakAndKilledState(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/tmp/target-repo"
	otherDir := "/tmp/other-repo"

	// Unrelated team should be ignored when Workdir is set.
	otherTeam := filepath.Join(claudeDir, "teams", "other-team")
	if err := os.MkdirAll(otherTeam, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherTeam, "config.json"), []byte(`{
		"name":"Other Team",
		"members":[{"agentId":"1","name":"team-lead","cwd":"`+otherDir+`"}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Two matching teams; alpha-team vs beta-team, beta-team has newer modTime.
	for _, id := range []string{"alpha-team", "beta-team"} {
		dir := filepath.Join(claudeDir, "teams", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := `{
			"name":"` + id + `",
			"members":[
				{"agentId":"lead","name":"team-lead","agentType":"team-lead","cwd":"` + workdir + `"},
				{"agentId":"w1","name":"worker-1","cwd":"` + workdir + `","status":"shutdown"}
			]
		}`
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	older := time.Now().Add(-5 * time.Minute)
	newer := time.Now().Add(-1 * time.Minute)
	_ = os.Chtimes(filepath.Join(claudeDir, "teams", "alpha-team", "config.json"), older, older)
	_ = os.Chtimes(filepath.Join(claudeDir, "teams", "beta-team", "config.json"), newer, newer)

	snap := ScanClaude(ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: workdir})
	if snap.SwarmTitle != "beta-team" {
		t.Fatalf("SwarmTitle = %q, want beta-team (newest activity)", snap.SwarmTitle)
	}
	if len(snap.Agents) != 2 {
		t.Fatalf("len(Agents) = %d, want 2", len(snap.Agents))
	}
	if snap.Agents[1].State != StateKilled {
		t.Fatalf("worker-1 State = %v, want StateKilled", snap.Agents[1].State)
	}
}

func TestScanClaude_EscalationDetectionAndClear(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/tmp/claude-esc-repo"
	teamDir := filepath.Join(claudeDir, "teams", "esc-team")
	inboxesDir := filepath.Join(teamDir, "inboxes")
	if err := os.MkdirAll(inboxesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := `{
		"name":"esc-team",
		"members":[
			{"agentId":"lead","name":"team-lead","agentType":"team-lead","cwd":"` + workdir + `"},
			{"agentId":"cto","name":"cto","cwd":"` + workdir + `"}
		]
	}`
	if err := os.WriteFile(filepath.Join(teamDir, "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	inboxEsc := `[
		{"from":"cto","text":"@coordinator [escalate] infra/CI workflow change in PR #22","timestamp":"2026-12-09T12:00:00Z"},
		{"from":"builder-1","text":"Added unit tests","timestamp":"2026-12-09T12:01:00Z"},
		{"from":"builder-2","text":"Updated changelog","timestamp":"2026-12-09T12:02:00Z"},
		{"from":"builder-3","text":"Verified go vet","timestamp":"2026-12-09T12:03:00Z"}
	]`
	inboxPath := filepath.Join(inboxesDir, "team-lead.json")
	if err := os.WriteFile(inboxPath, []byte(inboxEsc), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := ScanClaude(ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: workdir, MaxBoardPosts: 3})
	if snap.ActiveEscalation == nil {
		t.Fatal("expected ActiveEscalation on Claude snapshot")
	}
	if snap.ActiveEscalation.Tag != "escalate" || snap.ActiveEscalation.Agent != "cto" {
		t.Fatalf("unexpected ActiveEscalation: %+v", snap.ActiveEscalation)
	}

	// Clearing with a later [approved] message removes ActiveEscalation.
	inboxCleared := `[
		{"from":"cto","text":"@coordinator [escalate] infra/CI workflow change in PR #22","timestamp":"2026-12-09T12:00:00Z"},
		{"from":"team-lead","text":"@cto [approved] Proceed with PR #22","timestamp":"2026-12-09T12:04:00Z"}
	]`
	if err := os.WriteFile(inboxPath, []byte(inboxCleared), 0o644); err != nil {
		t.Fatal(err)
	}

	snapCleared := ScanClaude(ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: workdir, MaxBoardPosts: 3})
	if snapCleared.ActiveEscalation != nil {
		t.Fatalf("expected ActiveEscalation to be cleared after [approved], got %+v", snapCleared.ActiveEscalation)
	}
}
