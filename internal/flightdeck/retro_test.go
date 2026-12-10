package flightdeck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSwarmFixture(t *testing.T, brainDir, coordID, membersJSON, boardJSONL string, modTime time.Time) {
	t.Helper()
	swarmDir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mPath := filepath.Join(swarmDir, "members.json")
	if err := os.WriteFile(mPath, []byte(membersJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(mPath, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	if boardJSONL != "" {
		bPath := filepath.Join(swarmDir, "board.jsonl")
		if err := os.WriteFile(bPath, []byte(boardJSONL), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(bPath, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
}

func writeTranscriptFixture(t *testing.T, brainDir, convID, lines string, modTime time.Time) {
	t.Helper()
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(tPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tPath, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func TestCollectRetroOrderingAndTelemetry(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	older := now.Add(-2 * time.Hour)
	newer := now.Add(-10 * time.Minute)

	// Older swarm.
	writeSwarmFixture(t, brainDir, "coord-old", `{
  "title": "Old Epic",
  "members": {
    "coordinator": {"conversation_id": "coord-old", "role": "coordinator"}
  }
}`, "", older)
	writeTranscriptFixture(t, brainDir, "coord-old", `{"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":0,"output_tokens":50}`, older)

	// Newer swarm with coordinator, cto-2 (inherit excluded), and two workers.
	writeSwarmFixture(t, brainDir, "coord-new-1234", `{
  "title": "Doctor & Retro",
  "members": {
    "coordinator": {"conversation_id": "coord-new-1234", "role": "coordinator", "applied_model": "gemini-4-neon-high", "workspace_mode": "inherit"},
    "cto-2": {"conversation_id": "cto-conv", "role": "cto", "applied_model": "gemini-4-neon-high", "workspace_mode": "inherit"},
    "worker-inherit": {"conversation_id": "w1-conv", "role": "worker", "model": "gemini-4-hydrogen-medium", "workspace_mode": "inherit"},
    "worker-share": {"conversation_id": "w2-conv", "role": "worker", "applied_model": "gemini-4-hydrogen-medium", "workspace_mode": "share"}
  }
}`, strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@cto-2 go"}`,
		`{"seq":2,"agent":"cto-2","text":"@worker-share build"}`,
		`{"seq":3,"agent":"worker-share","text":"@cto-2 [done]"}`,
		`{"seq":4,"agent":"worker-share","text":"@cto-2 updated"}`,
	}, "\n"), older) // members.json older, but transcript newer!

	// Coordinator edited a repo file + an artefact in brainDir (artefact must NOT count).
	writeTranscriptFixture(t, brainDir, "coord-new-1234", strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":10000,"cache_read_tokens":90000,"output_tokens":500,"tool_calls":[{"name":"write_file","args":{"Path":"\"` + filepath.Join(brainDir, "coord-new-1234", "plan.md") + `\""}},{"name":"edit_file","args":{"Path":"\"/repo/main.go\""}}]}`,
	}, "\n"), newer)

	// CTO had 160k peak context (ctx>=150k), inherit mode (must NOT flag inherit).
	writeTranscriptFixture(t, brainDir, "cto-conv", strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":40000,"cache_read_tokens":120000,"output_tokens":300,"tool_calls":[{"name":"swarm","args":{"action":"\"add\""}}]}`,
	}, "\n"), older)

	// worker-share: 1 explicit COMPACT followed by drop (1 compaction, not 2), then 260k -> 60k implicit drop (2nd compaction), 1 error, 2 tools.
	writeTranscriptFixture(t, brainDir, "w2-conv", strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":20000,"cache_read_tokens":80000,"output_tokens":200,"tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/a.go\""}}]}`,
		`{"type":"COMPACT","status":"DONE"}`,
		`{"type":"PLANNER_RESPONSE","status":"ERROR","input_tokens":10000,"cache_read_tokens":20000,"output_tokens":100}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":60000,"cache_read_tokens":200000,"output_tokens":400,"tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/b.go\""}}]}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":10000,"cache_read_tokens":50000,"output_tokens":100}`,
	}, "\n"), newer)

	// Collect last=1 -> only newer swarm.
	swarms, err := CollectRetro(brainDir, 1)
	if err != nil {
		t.Fatalf("CollectRetro error: %v", err)
	}
	if len(swarms) != 1 {
		t.Fatalf("expected 1 swarm, got %d", len(swarms))
	}
	s := swarms[0]
	if s.CoordConvID != "coord-new-1234" || s.BoardHead != 4 {
		t.Fatalf("unexpected swarm header: %+v", s)
	}
	if len(s.Agents) != 4 {
		t.Fatalf("expected 4 agents, got %d", len(s.Agents))
	}

	// Verify sort order: chief, cto, worker-inherit, worker-share.
	if s.Agents[0].Role != "chief" || s.Agents[0].Name != "Chief of Staff" {
		t.Errorf("expected Chief of Staff first, got %+v", s.Agents[0])
	}
	if s.Agents[1].Role != "cto" || s.Agents[1].Name != "cto-2" {
		t.Errorf("expected cto-2 second, got %+v", s.Agents[1])
	}
	if s.Agents[2].Name != "worker-inherit" || s.Agents[3].Name != "worker-share" {
		t.Errorf("unexpected worker order: %s, %s", s.Agents[2].Name, s.Agents[3].Name)
	}

	// Verify flags and metrics.
	chief := s.Agents[0]
	if chief.RepoEdits != 1 || chief.CachePct != 90 || chief.BoardPosts != 1 {
		t.Errorf("unexpected chief metrics: %+v", chief)
	}
	if strings.Join(chief.Flags, ",") != "!edit(1)" {
		t.Errorf("expected chief flags [!edit(1)], got %v", chief.Flags)
	}

	cto := s.Agents[1]
	if strings.Join(cto.Flags, ",") != "ctx>=150k" {
		t.Errorf("expected CTO flags [ctx>=150k] without inherit, got %v", cto.Flags)
	}

	wInherit := s.Agents[2]
	if strings.Join(wInherit.Flags, ",") != "inherit" {
		t.Errorf("expected worker-inherit flags [inherit], got %v", wInherit.Flags)
	}

	wShare := s.Agents[3]
	if wShare.Turns != 4 || wShare.Tools != 2 || wShare.PeakContext != 260_000 || wShare.Errors != 1 || wShare.Compactions != 2 || wShare.BoardPosts != 2 {
		t.Errorf("unexpected worker-share metrics: %+v", wShare)
	}
	if strings.Join(wShare.Flags, ",") != "ctx>=250k" {
		t.Errorf("expected worker-share flags [ctx>=250k], got %v", wShare.Flags)
	}

	// Verify Markdown rendering.
	md := RenderRetro(swarms)
	for _, want := range []string{
		"## Doctor & Retro (coord-ne)",
		"| Agent | Role | Model | Turns | Tools | Peak Ctx | Cache | Errors | Compactions | Posts | Flags |",
		"| Chief of Staff | chief | gemini-4-neon-high | 1 | 2 | 100k | 90% | 0 | 0 | 1 | !edit(1) |",
		"| worker-share | worker | gemini-4-hydrogen-medium | 4 | 2 | 260k | 77% | 1 | 2 | 2 | ctx>=250k |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered Markdown missing %q:\n%s", want, md)
		}
	}

	// Verify last=2 returns both swarms newest-first.
	all, err := CollectRetro(brainDir, 2)
	if err != nil {
		t.Fatalf("CollectRetro(2) error: %v", err)
	}
	if len(all) != 2 || all[0].CoordConvID != "coord-new-1234" || all[1].CoordConvID != "coord-old" {
		t.Errorf("unexpected ordering for last=2: %+v", all)
	}
}

func TestRenderRetroEmpty(t *testing.T) {
	swarms, err := CollectRetro(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := RenderRetro(swarms); got != "No swarm runs found.\n" {
		t.Fatalf("unexpected empty render: %q", got)
	}
}

func writeClaudeTeamFixture(t *testing.T, claudeDir, teamID, configJSON string, inboxes map[string]string, modTime time.Time) {
	t.Helper()
	teamDir := filepath.Join(claudeDir, "teams", teamID)
	inboxesDir := filepath.Join(teamDir, "inboxes")
	if err := os.MkdirAll(inboxesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(teamDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(configJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cfgPath, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	for name, body := range inboxes {
		p := filepath.Join(inboxesDir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
}

func writeClaudeTranscriptFixture(t *testing.T, claudeDir, cwd, sessionID, lines string, modTime time.Time) {
	t.Helper()
	projDir := filepath.Join(claudeDir, "projects", "-encoded-"+filepath.Base(cwd))
	if cwd != "" {
		// Use exact dash encoding when cwd is provided.
		projDir = filepath.Join(claudeDir, "projects", encodeTestClaudePath(cwd))
	}
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tPath := filepath.Join(projDir, sessionID+".jsonl")
	if err := os.WriteFile(tPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tPath, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func encodeTestClaudePath(cwd string) string {
	clean := filepath.Clean(cwd)
	var b strings.Builder
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func TestCollectRetroClaudeOrderingAndTelemetry(t *testing.T) {
	claudeDir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	older := now.Add(-2 * time.Hour)
	newer := now.Add(-10 * time.Minute)

	leadCwd := "/repo/flightdeck"
	worktreeCwd := "/repo/flightdeck-wt"

	// Older team.
	writeClaudeTeamFixture(t, claudeDir, "team-old", `{
  "name": "Old Claude Epic",
  "leadAgentId": "team-lead@team-old",
  "leadSessionId": "sess-old-lead",
  "members": [
    {"agentId": "team-lead@team-old", "name": "team-lead", "agentType": "team-lead", "model": "sonnet", "cwd": "/repo/old"}
  ]
}`, nil, older)
	writeClaudeTranscriptFixture(t, claudeDir, "/repo/old", "sess-old-lead",
		`{"type":"assistant","sessionId":"sess-old-lead","cwd":"/repo/old","message":{"id":"m-old","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":50}}}`,
		older)

	// Newer team with lead, cto, worker-inherit (same cwd as lead), and worker-wt (different cwd).
	writeClaudeTeamFixture(t, claudeDir, "team-new", `{
  "name": "Claude Agent Teams",
  "leadAgentId": "team-lead@team-new",
  "leadSessionId": "sess-new-lead-1234",
  "members": [
    {"agentId": "team-lead@team-new", "name": "team-lead", "agentType": "team-lead", "model": "sonnet", "cwd": "`+leadCwd+`"},
    {"agentId": "cto@team-new", "name": "cto", "agentType": "cto", "model": "opus", "cwd": "`+leadCwd+`", "sessionId": "sess-new-cto"},
    {"agentId": "worker-inherit@team-new", "name": "worker-inherit", "agentType": "general-purpose", "model": "sonnet", "cwd": "`+leadCwd+`", "sessionId": "sess-new-winh"},
    {"agentId": "worker-wt@team-new", "name": "worker-wt", "agentType": "general-purpose", "model": "sonnet", "cwd": "`+worktreeCwd+`", "sessionId": "sess-new-wwt"}
  ]
}`, map[string]string{
		"team-lead": `[
  {"from": "cto", "text": "@team-lead plan ready", "timestamp": "2026-12-09T01:00:00Z"},
  {"from": "worker-wt", "text": "{\"type\":\"idle_notification\"}", "timestamp": "2026-12-09T01:05:00Z"},
  {"from": "worker-wt", "text": "PR opened", "timestamp": "2026-12-09T01:10:00Z"}
]`,
		"cto": `[
  {"from": "team-lead", "text": "Build PR 4", "timestamp": "2026-12-09T00:50:00Z"},
  {"from": "worker-wt", "text": "PR opened", "timestamp": "2026-12-09T01:10:00Z"}
]`,
		"worker-wt": `[
  {"from": "cto", "text": "@worker-wt go", "timestamp": "2026-12-09T01:01:00Z"}
]`,
	}, older) // config/inboxes older, transcript newer -> UpdatedAt uses newer.

	// Lead edited a repo file + a .claude/ file (only repo file counts -> !edit(1)).
	writeClaudeTranscriptFixture(t, claudeDir, leadCwd, "sess-new-lead-1234", strings.Join([]string{
		`{"type":"assistant","sessionId":"sess-new-lead-1234","cwd":"` + leadCwd + `","message":{"id":"ml-1","model":"claude-sonnet-4-6","usage":{"input_tokens":5000,"cache_creation_input_tokens":5000,"cache_read_input_tokens":90000,"output_tokens":400},"content":[{"type":"tool_use","id":"tl-1","name":"Write","input":{"file_path":"` + filepath.Join(claudeDir, "plans", "plan.md") + `"}},{"type":"tool_use","id":"tl-2","name":"Edit","input":{"file_path":"/repo/flightdeck/main.go"}}]}}`,
	}, "\n"), newer)

	// CTO had 160k peak context (ctx>=150k), same cwd as lead (must NOT flag inherit).
	writeClaudeTranscriptFixture(t, claudeDir, leadCwd, "sess-new-cto", strings.Join([]string{
		`{"type":"assistant","sessionId":"sess-new-cto","cwd":"` + leadCwd + `","message":{"id":"mc-1","model":"claude-opus-4-6","usage":{"input_tokens":20000,"cache_creation_input_tokens":20000,"cache_read_input_tokens":120000,"output_tokens":300},"content":[{"type":"tool_use","id":"tc-1","name":"Read","input":{"file_path":"/repo/flightdeck/README.md"}}]}}`,
	}, "\n"), older)

	// worker-wt: streaming duplicate message.id + duplicate tool_use.id, 1 explicit compact_boundary followed by drop (1 compaction, not 2),
	// 1 API error, then 260k -> 60k implicit drop (2nd compaction).
	writeClaudeTranscriptFixture(t, claudeDir, worktreeCwd, "sess-new-wwt", strings.Join([]string{
		`{"type":"assistant","sessionId":"sess-new-wwt","cwd":"` + worktreeCwd + `","message":{"id":"mw-1","model":"claude-sonnet-4-6","usage":{"input_tokens":10000,"cache_creation_input_tokens":10000,"cache_read_input_tokens":80000,"output_tokens":50},"content":[{"type":"tool_use","id":"tw-1","name":"Read","input":{"file_path":"/repo/flightdeck-wt/a.go"}}]}}`,
		`{"type":"assistant","sessionId":"sess-new-wwt","cwd":"` + worktreeCwd + `","message":{"id":"mw-1","model":"claude-sonnet-4-6","usage":{"input_tokens":10000,"cache_creation_input_tokens":10000,"cache_read_input_tokens":80000,"output_tokens":200},"content":[{"type":"tool_use","id":"tw-1","name":"Read","input":{"file_path":"/repo/flightdeck-wt/a.go"}}]}}`,
		`{"type":"system","subtype":"compact_boundary","sessionId":"sess-new-wwt"}`,
		`{"type":"assistant","sessionId":"sess-new-wwt","isApiErrorMessage":true,"message":{"id":"mw-2","usage":{"input_tokens":5000,"cache_creation_input_tokens":5000,"cache_read_input_tokens":20000,"output_tokens":100},"content":[]}}`,
		`{"type":"assistant","sessionId":"sess-new-wwt","message":{"id":"mw-3","usage":{"input_tokens":30000,"cache_creation_input_tokens":30000,"cache_read_input_tokens":200000,"output_tokens":400},"content":[{"type":"tool_use","id":"tw-2","name":"Edit","input":{"file_path":"/repo/flightdeck-wt/b.go"}}]}}`,
		`{"type":"assistant","sessionId":"sess-new-wwt","message":{"id":"mw-4","usage":{"input_tokens":5000,"cache_creation_input_tokens":5000,"cache_read_input_tokens":50000,"output_tokens":100},"content":[]}}`,
	}, "\n"), newer)

	// last=1 -> only newer team.
	swarms, err := CollectRetroClaude(claudeDir, 1)
	if err != nil {
		t.Fatalf("CollectRetroClaude error: %v", err)
	}
	if len(swarms) != 1 {
		t.Fatalf("expected 1 swarm, got %d", len(swarms))
	}
	s := swarms[0]
	if s.Title != "Claude Agent Teams" || s.CoordConvID != "sess-new-lead-1234" || s.BoardHead != 4 {
		t.Fatalf("unexpected swarm header: %+v", s)
	}
	if len(s.Agents) != 4 {
		t.Fatalf("expected 4 agents, got %d", len(s.Agents))
	}

	// Verify sort order: chief, cto, worker-inherit, worker-wt.
	if s.Agents[0].Role != "chief" || s.Agents[0].Name != "Chief of Staff" {
		t.Errorf("expected Chief of Staff first, got %+v", s.Agents[0])
	}
	if s.Agents[1].Role != "cto" || s.Agents[1].Name != "cto" {
		t.Errorf("expected cto second, got %+v", s.Agents[1])
	}
	if s.Agents[2].Name != "worker-inherit" || s.Agents[3].Name != "worker-wt" {
		t.Errorf("unexpected worker order: %s, %s", s.Agents[2].Name, s.Agents[3].Name)
	}

	chief := s.Agents[0]
	if chief.RepoEdits != 1 || chief.CachePct != 90 || chief.BoardPosts != 1 || chief.Tools != 2 {
		t.Errorf("unexpected chief metrics: %+v", chief)
	}
	if strings.Join(chief.Flags, ",") != "!edit(1)" {
		t.Errorf("expected chief flags [!edit(1)], got %v", chief.Flags)
	}

	cto := s.Agents[1]
	if cto.BoardPosts != 2 || strings.Join(cto.Flags, ",") != "ctx>=150k" {
		t.Errorf("unexpected cto metrics/flags: %+v", cto)
	}

	wInh := s.Agents[2]
	if wInh.WorkspaceMode != "inherit" || strings.Join(wInh.Flags, ",") != "inherit" {
		t.Errorf("expected worker-inherit to flag inherit, got %+v", wInh)
	}

	wWt := s.Agents[3]
	if wWt.Turns != 4 || wWt.Tools != 2 || wWt.PeakContext != 260_000 || wWt.CachePct != 77 || wWt.Errors != 1 || wWt.Compactions != 2 || wWt.BoardPosts != 1 || wWt.RepoEdits != 1 {
		t.Errorf("unexpected worker-wt metrics: %+v", wWt)
	}
	if strings.Join(wWt.Flags, ",") != "ctx>=250k" {
		t.Errorf("expected worker-wt flags [ctx>=250k], got %v", wWt.Flags)
	}

	md := RenderRetro(swarms)
	for _, want := range []string{
		"## Claude Agent Teams (sess-new)",
		"| Chief of Staff | chief | sonnet | 1 | 2 | 100k | 90% | 0 | 0 | 1 | !edit(1) |",
		"| worker-wt | worker | sonnet | 4 | 2 | 260k | 77% | 1 | 2 | 1 | ctx>=250k |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered Markdown missing %q:\n%s", want, md)
		}
	}

	// last=2 returns both teams newest-first.
	all, err := CollectRetroClaude(claudeDir, 2)
	if err != nil {
		t.Fatalf("CollectRetroClaude(2) error: %v", err)
	}
	if len(all) != 2 || all[0].CoordConvID != "sess-new-lead-1234" || all[1].CoordConvID != "sess-old-lead" {
		t.Errorf("unexpected ordering for last=2: %+v", all)
	}
}

func TestCollectRetroClaudeEmpty(t *testing.T) {
	swarms, err := CollectRetroClaude(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if swarms != nil {
		t.Fatalf("expected nil swarms, got %+v", swarms)
	}
	if got := RenderRetro(swarms); got != "No swarm runs found.\n" {
		t.Fatalf("unexpected empty render: %q", got)
	}
}

func TestCollectRetroWithOptionsWorkspaceScoping(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	repoA := filepath.Join(t.TempDir(), "repo-a")
	repoB := filepath.Join(t.TempDir(), "repo-b")

	// Swarm A: matches repoA via members.json "workspace".
	writeSwarmFixture(t, brainDir, "coord-a", `{
  "title": "Epic A",
  "members": {
    "coordinator": {"conversation_id": "coord-a", "role": "coordinator", "workspace": "`+repoA+`"}
  }
}`, "", now.Add(-2*time.Minute))

	// Swarm B: matches repoB via transcript tool-call Path.
	writeSwarmFixture(t, brainDir, "coord-b", `{
  "title": "Epic B",
  "members": {
    "coordinator": {"conversation_id": "coord-b", "role": "coordinator"}
  }
}`, "", now.Add(-1*time.Minute))
	writeTranscriptFixture(t, brainDir, "coord-b", `{"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"read_file","args":{"Path":"\"`+filepath.Join(repoB, "main.go")+`\""}}]}`, now.Add(-1*time.Minute))

	// Scoped to repoA -> only Epic A.
	gotA, err := CollectRetroWithOptions(brainDir, RetroOptions{Workdir: repoA, Last: 5})
	if err != nil {
		t.Fatalf("CollectRetroWithOptions(repoA) error: %v", err)
	}
	if len(gotA) != 1 || gotA[0].CoordConvID != "coord-a" {
		t.Fatalf("expected only coord-a, got %+v", gotA)
	}

	// Scoped to repoB -> only Epic B.
	gotB, err := CollectRetroWithOptions(brainDir, RetroOptions{Workdir: repoB, Last: 5})
	if err != nil {
		t.Fatalf("CollectRetroWithOptions(repoB) error: %v", err)
	}
	if len(gotB) != 1 || gotB[0].CoordConvID != "coord-b" {
		t.Fatalf("expected only coord-b, got %+v", gotB)
	}

	// All: true disables workspace scoping -> both swarms.
	gotAll, err := CollectRetroWithOptions(brainDir, RetroOptions{Workdir: repoA, Last: 5, All: true})
	if err != nil {
		t.Fatalf("CollectRetroWithOptions(All) error: %v", err)
	}
	if len(gotAll) != 2 {
		t.Fatalf("expected 2 swarms with All:true, got %d", len(gotAll))
	}
}

func TestCollectRetroClaudeWithOptionsWorkspaceScoping(t *testing.T) {
	claudeDir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	repoA := filepath.Join(t.TempDir(), "repo-a")
	repoB := filepath.Join(t.TempDir(), "repo-b")

	writeClaudeTeamFixture(t, claudeDir, "team-a", `{
  "name": "Team A",
  "leadAgentId": "lead-a",
  "leadSessionId": "sess-a",
  "members": [
    {"agentId": "lead-a", "name": "team-lead", "model": "opus", "cwd": "`+repoA+`", "sessionId": "sess-a"}
  ]
}`, nil, now.Add(-2*time.Minute))

	writeClaudeTeamFixture(t, claudeDir, "team-b", `{
  "name": "Team B",
  "leadAgentId": "lead-b",
  "leadSessionId": "sess-b",
  "members": [
    {"agentId": "lead-b", "name": "team-lead", "model": "opus", "cwd": "`+repoB+`", "sessionId": "sess-b"}
  ]
}`, nil, now.Add(-1*time.Minute))

	gotA, err := CollectRetroClaudeWithOptions(claudeDir, RetroOptions{Workdir: repoA, Last: 5})
	if err != nil {
		t.Fatalf("CollectRetroClaudeWithOptions(repoA) error: %v", err)
	}
	if len(gotA) != 1 || gotA[0].Title != "Team A" {
		t.Fatalf("expected only Team A, got %+v", gotA)
	}

	gotAll, err := CollectRetroClaudeWithOptions(claudeDir, RetroOptions{Workdir: repoA, Last: 5, All: true})
	if err != nil {
		t.Fatalf("CollectRetroClaudeWithOptions(All) error: %v", err)
	}
	if len(gotAll) != 2 {
		t.Fatalf("expected 2 teams with All:true, got %d", len(gotAll))
	}
}

func TestCollectRetroPerCTOBreakdown(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Now().Truncate(time.Second)

	writeSwarmFixture(t, brainDir, "coord-multi", `{
  "title": "Multi-Epic Swarm",
  "members": {
    "coordinator": {"conversation_id": "coord-multi", "role": "coordinator", "workspace_mode": "inherit"},
    "cto": {"conversation_id": "cto-1-conv", "role": "worker", "applied_model": "gemini-4-neon-high", "added_by": "coordinator"},
    "cto-2": {"conversation_id": "cto-2-conv", "role": "worker", "applied_model": "gemini-4-neon-high", "added_by": "coordinator"},
    "builder-a": {"conversation_id": "b-a-conv", "role": "worker", "applied_model": "gemini-4-hydrogen-medium", "added_by": "cto"},
    "builder-b": {"conversation_id": "b-b-conv", "role": "worker", "applied_model": "gemini-4-hydrogen-medium", "added_by": "cto"},
    "builder-c": {"conversation_id": "b-c-conv", "role": "worker", "applied_model": "gemini-4-hydrogen-medium", "added_by": "cto-2"}
  }
}`, "", now)

	writeTranscriptFixture(t, brainDir, "cto-1-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":500,"tool_calls":[{"name":"swarm","args":{}}]}`, now)
	writeTranscriptFixture(t, brainDir, "b-a-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":2000,"cache_read_tokens":18000,"output_tokens":1000,"tool_calls":[{"name":"edit_file","args":{}},{"name":"read_file","args":{}}]}`, now)
	writeTranscriptFixture(t, brainDir, "b-b-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":3000,"cache_read_tokens":17000,"output_tokens":500}`, now)
	writeTranscriptFixture(t, brainDir, "cto-2-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":500,"cache_read_tokens":4500,"output_tokens":200}`, now)
	writeTranscriptFixture(t, brainDir, "b-c-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":4000,"cache_read_tokens":36000,"output_tokens":800,"tool_calls":[{"name":"read_file","args":{}}]}`, now)

	swarms, err := CollectRetro(brainDir, 1)
	if err != nil {
		t.Fatalf("CollectRetro error: %v", err)
	}
	if len(swarms) != 1 {
		t.Fatalf("expected 1 swarm, got %d", len(swarms))
	}

	// Verify AddedBy recorded on RetroAgent.
	byName := map[string]RetroAgent{}
	for _, a := range swarms[0].Agents {
		byName[a.Name] = a
	}
	if byName["builder-a"].AddedBy != "cto" || byName["builder-c"].AddedBy != "cto-2" {
		t.Fatalf("unexpected AddedBy: builder-a=%q builder-c=%q", byName["builder-a"].AddedBy, byName["builder-c"].AddedBy)
	}

	md := RenderRetro(swarms)
	for _, want := range []string{
		"### Per-CTO Breakdown",
		"| cto | 2 | 3 | 3 | 52k | 20k |",
		"| cto-2 | 1 | 2 | 1 | 46k | 40k |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered Markdown missing %q:\n%s", want, md)
		}
	}
}

func TestRetroReportJSONRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	want := RetroReport{
		GeneratedAt: now,
		Backend:     "agy",
		Workdir:     "/tmp/repo-a",
		Swarms: []RetroSwarm{
			{
				CoordConvID: "coord-123",
				Title:       "Test Swarm",
				UpdatedAt:   now,
				BoardHead:   42,
				Agents: []RetroAgent{
					{
						Name:            "cto",
						Role:            "worker",
						Model:           "gemini-4-neon-high",
						WorkspaceMode:   "inherit",
						AddedBy:         "coordinator",
						Turns:           5,
						Tools:           12,
						InputTokens:     1000,
						CacheReadTokens: 9000,
						OutputTokens:    500,
						PeakContext:     10000,
						LastContext:     8000,
						CachePct:        90,
						Errors:          1,
						Compactions:     0,
						BoardPosts:      3,
						RepoEdits:       0,
						Flags:           []string{"high-errors"},
					},
				},
			},
		},
	}

	data, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("json.Marshal(RetroReport): %v", err)
	}
	var got RetroReport
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal(RetroReport): %v", err)
	}
	if !got.GeneratedAt.Equal(want.GeneratedAt) || got.Backend != want.Backend || got.Workdir != want.Workdir {
		t.Fatalf("top-level mismatch: got=%+v want=%+v", got, want)
	}
	if len(got.Swarms) != 1 || got.Swarms[0].CoordConvID != "coord-123" || len(got.Swarms[0].Agents) != 1 {
		t.Fatalf("swarms mismatch: got=%+v", got.Swarms)
	}
	gotAgent := got.Swarms[0].Agents[0]
	wantAgent := want.Swarms[0].Agents[0]
	if gotAgent.Name != wantAgent.Name || gotAgent.CachePct != wantAgent.CachePct || len(gotAgent.Flags) != 1 || gotAgent.Flags[0] != "high-errors" {
		t.Fatalf("agent mismatch: got=%+v want=%+v", gotAgent, wantAgent)
	}
}
