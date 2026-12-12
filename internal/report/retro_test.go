package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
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
		if !strings.HasSuffix(boardJSONL, "\n") {
			boardJSONL += "\n"
		}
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
	if lines != "" && !strings.HasSuffix(lines, "\n") {
		lines += "\n"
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
	t.Parallel()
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
	if len(wInherit.Flags) != 0 {
		t.Errorf("expected read-only worker-inherit to have no anomaly flags, got %v", wInherit.Flags)
	}
	if strings.Join(wInherit.InfoFlags, ",") != "inherit(ro)" {
		t.Errorf("expected worker-inherit info_flags [inherit(ro)], got %v", wInherit.InfoFlags)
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
		"| worker-inherit | worker | gemini-4-hydrogen-medium | 0 | 0 | 0 | 0% | 0 | 0 | 0 | - |",
		"| worker-share | worker | gemini-4-hydrogen-medium | 4 | 2 | 260k | 77% | 1 | 2 | 2 | ctx>=250k |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered Markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "inherit(ro)") {
		t.Errorf("default Markdown should not contain inherit(ro):\n%s", md)
	}
	verboseMD := RenderRetroWithOptions(swarms, RetroRenderOptions{Verbose: true})
	if !strings.Contains(verboseMD, "| worker-inherit | worker | gemini-4-hydrogen-medium | 0 | 0 | 0 | 0% | 0 | 0 | 0 | inherit(ro) |") {
		t.Errorf("verbose Markdown missing inherit(ro) for worker-inherit:\n%s", verboseMD)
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
	t.Parallel()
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
	t.Parallel()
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
	if wInh.WorkspaceMode != "inherit" || len(wInh.Flags) != 0 || strings.Join(wInh.InfoFlags, ",") != "inherit(ro)" {
		t.Errorf("expected read-only worker-inherit to have no anomaly flags and info_flags=[inherit(ro)], got %+v", wInh)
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
						InfoFlags:       []string{"inherit(ro)"},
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
	if gotAgent.Name != wantAgent.Name || gotAgent.CachePct != wantAgent.CachePct || len(gotAgent.Flags) != 1 || gotAgent.Flags[0] != "high-errors" || len(gotAgent.InfoFlags) != 1 || gotAgent.InfoFlags[0] != "inherit(ro)" {
		t.Fatalf("agent mismatch: got=%+v want=%+v", gotAgent, wantAgent)
	}
}

func TestRetroInheritReadOnlyVsReadWriteAgy(t *testing.T) {
	t.Parallel()
	brainDir := t.TempDir()
	now := time.Now()

	writeSwarmFixture(t, brainDir, "coord-rw", `{
  "title": "Inherit Differentiation",
  "members": {
    "coordinator": {"conversation_id": "coord-rw", "role": "coordinator", "workspace_mode": "inherit"},
    "qa-ro": {"conversation_id": "qa-ro-conv", "role": "worker", "workspace_mode": "inherit"},
    "brain-only": {"conversation_id": "brain-only-conv", "role": "worker", "workspace_mode": "inherit"},
    "builder-rw": {"conversation_id": "builder-rw-conv", "role": "worker", "workspace_mode": "inherit"},
    "builder-rfc": {"conversation_id": "builder-rfc-conv", "role": "worker", "workspace_mode": "inherit"}
  }
}`, "", now)

	writeTranscriptFixture(t, brainDir, "coord-rw", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now)
	// qa-ro: read_file + run_command only -> inherit(ro), zero anomaly flags.
	writeTranscriptFixture(t, brainDir, "qa-ro-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/main.go\""}},{"name":"run_command","args":{}}]}`, now)
	// brain-only: writes only to brainDir / tmp -> still inherit(ro), zero repo edits.
	writeTranscriptFixture(t, brainDir, "brain-only-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"write_file","args":{"Path":"\"`+filepath.Join(brainDir, "brain-only-conv", "notes.md")+`\""}},{"name":"edit_file","args":{"Path":"\"/tmp/scratch.txt\""}}]}`, now)
	// builder-rw: edit_file on repo file -> inherit(rw) anomaly.
	writeTranscriptFixture(t, brainDir, "builder-rw-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/main.go\""}}]}`, now)
	// builder-rfc: replace_file_content via TargetFile on repo file -> inherit(rw) anomaly.
	writeTranscriptFixture(t, brainDir, "builder-rfc-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"replace_file_content","args":{"TargetFile":"\"/repo/util.go\""}}]}`, now)

	swarms, err := CollectRetro(brainDir, 1)
	if err != nil {
		t.Fatalf("CollectRetro error: %v", err)
	}
	if len(swarms) != 1 {
		t.Fatalf("expected 1 swarm, got %d", len(swarms))
	}

	byName := map[string]RetroAgent{}
	for _, a := range swarms[0].Agents {
		byName[a.Name] = a
	}

	for _, roName := range []string{"qa-ro", "brain-only"} {
		a := byName[roName]
		if a.RepoEdits != 0 || len(a.Flags) != 0 || strings.Join(a.InfoFlags, ",") != "inherit(ro)" {
			t.Errorf("%s: expected repo_edits=0, flags=[], info_flags=[inherit(ro)], got %+v", roName, a)
		}
	}
	for _, rwName := range []string{"builder-rw", "builder-rfc"} {
		a := byName[rwName]
		if a.RepoEdits != 1 || strings.Join(a.Flags, ",") != "inherit(rw)" || len(a.InfoFlags) != 0 {
			t.Errorf("%s: expected repo_edits=1, flags=[inherit(rw)], info_flags=[], got %+v", rwName, a)
		}
	}

	defaultMD := RenderRetro(swarms)
	if strings.Contains(defaultMD, "inherit(ro)") {
		t.Errorf("default Markdown must omit inherit(ro):\n%s", defaultMD)
	}
	if !strings.Contains(defaultMD, "inherit(rw)") {
		t.Errorf("default Markdown must include inherit(rw):\n%s", defaultMD)
	}

	verboseMD := RenderRetroWithOptions(swarms, RetroRenderOptions{Verbose: true})
	if !strings.Contains(verboseMD, "inherit(ro)") || !strings.Contains(verboseMD, "inherit(rw)") {
		t.Errorf("verbose Markdown must include both inherit(ro) and inherit(rw):\n%s", verboseMD)
	}
}

func TestRetroInheritReadOnlyVsReadWriteClaude(t *testing.T) {
	t.Parallel()
	claudeDir := t.TempDir()
	now := time.Now()
	leadCwd := "/repo/flightdeck"

	writeClaudeTeamFixture(t, claudeDir, "team-rw", `{
  "name": "Claude Inherit RW",
  "leadAgentId": "team-lead@team-rw",
  "leadSessionId": "sess-lead-rw",
  "members": [
    {"agentId": "team-lead@team-rw", "name": "team-lead", "agentType": "team-lead", "model": "sonnet", "cwd": "`+leadCwd+`"},
    {"agentId": "qa-ro@team-rw", "name": "qa-ro", "agentType": "general-purpose", "model": "sonnet", "cwd": "`+leadCwd+`", "sessionId": "sess-qa-ro"},
    {"agentId": "builder-rw@team-rw", "name": "builder-rw", "agentType": "general-purpose", "model": "sonnet", "cwd": "`+leadCwd+`", "sessionId": "sess-builder-rw"}
  ]
}`, nil, now)

	writeClaudeTranscriptFixture(t, claudeDir, leadCwd, "sess-lead-rw",
		`{"type":"assistant","sessionId":"sess-lead-rw","cwd":"`+leadCwd+`","message":{"id":"ml","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}}}`, now)
	// qa-ro: Read + Write to .claude/ dir only -> inherit(ro).
	writeClaudeTranscriptFixture(t, claudeDir, leadCwd, "sess-qa-ro",
		`{"type":"assistant","sessionId":"sess-qa-ro","cwd":"`+leadCwd+`","message":{"id":"mq","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100},"content":[{"type":"tool_use","id":"tq-1","name":"Read","input":{"file_path":"/repo/flightdeck/main.go"}},{"type":"tool_use","id":"tq-2","name":"Write","input":{"file_path":"`+filepath.Join(claudeDir, "notes.md")+`"}}]}}`, now)
	// builder-rw: Edit on repo file -> inherit(rw).
	writeClaudeTranscriptFixture(t, claudeDir, leadCwd, "sess-builder-rw",
		`{"type":"assistant","sessionId":"sess-builder-rw","cwd":"`+leadCwd+`","message":{"id":"mb","model":"claude-sonnet-4-6","usage":{"input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100},"content":[{"type":"tool_use","id":"tb-1","name":"Edit","input":{"file_path":"/repo/flightdeck/main.go"}}]}}`, now)

	swarms, err := CollectRetroClaude(claudeDir, 1)
	if err != nil {
		t.Fatalf("CollectRetroClaude error: %v", err)
	}
	if len(swarms) != 1 {
		t.Fatalf("expected 1 swarm, got %d", len(swarms))
	}

	byName := map[string]RetroAgent{}
	for _, a := range swarms[0].Agents {
		byName[a.Name] = a
	}

	ro := byName["qa-ro"]
	if ro.RepoEdits != 0 || len(ro.Flags) != 0 || strings.Join(ro.InfoFlags, ",") != "inherit(ro)" {
		t.Errorf("qa-ro: expected repo_edits=0, flags=[], info_flags=[inherit(ro)], got %+v", ro)
	}
	rw := byName["builder-rw"]
	if rw.RepoEdits != 1 || strings.Join(rw.Flags, ",") != "inherit(rw)" || len(rw.InfoFlags) != 0 {
		t.Errorf("builder-rw: expected repo_edits=1, flags=[inherit(rw)], info_flags=[], got %+v", rw)
	}
}

func TestCollectCriticAndMQSummary_EmptyAndPopulated(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	if cs := CollectCriticSummary(workdir); cs != nil {
		t.Fatalf("expected nil CriticSummary when no verdicts exist, got %+v", cs)
	}
	if mq := CollectMQSummary(workdir); mq != nil {
		t.Fatalf("expected nil MQSummary when no MQ artefacts exist, got %+v", mq)
	}

	now := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	verdicts := []gate.CriticVerdict{
		// Task 1: passes on attempt 1
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "t1",
			Verdict:          gate.VerdictPass,
			Attempt:          1,
			DiffSHA:          strings.Repeat("a", 40),
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       1000,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "ok"}},
			BlockingFindings: []gate.BlockingFinding{},
			CreatedAt:        now,
		},
		// Task 2: fails attempt 1 with anti-falsification catches, passes attempt 2
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "t2",
			Verdict:          gate.VerdictFail,
			Attempt:          1,
			DiffSHA:          strings.Repeat("b", 40),
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       1500,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 1, Summary: "fail"}},
			BlockingFindings: []gate.BlockingFinding{{Code: gate.FindingOwnershipViolation, File: "a.go", Line: 1, Message: "o", Remediation: "r"}},
			AntiFalsification: &gate.AntiFalsificationSummary{
				StaticViolations:    2,
				OwnershipViolations: 1,
				RevertCheckRan:      true,
				RevertCheckPassed:   false,
				RevertCheckOutcome:  gate.RevertOutcomeFail,
			},
			CreatedAt: now,
		},
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "t2",
			Verdict:          gate.VerdictPass,
			Attempt:          2,
			DiffSHA:          strings.Repeat("c", 40),
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       2000,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "ok"}},
			BlockingFindings: []gate.BlockingFinding{},
			CreatedAt:        now.Add(time.Minute),
		},
	}
	for _, v := range verdicts {
		if err := gate.WriteCriticVerdict(workdir, v); err != nil {
			t.Fatalf("WriteCriticVerdict(%s): %v", v.TaskID, err)
		}
	}

	cs := CollectCriticSummary(workdir)
	if cs == nil {
		t.Fatal("expected non-nil CriticSummary")
	}
	if cs.Runs != 3 || cs.PassCount != 2 || cs.FailCount != 1 {
		t.Errorf("unexpected counts: %+v", cs)
	}
	if cs.FirstPassRatePct != 50.0 {
		t.Errorf("FirstPassRatePct = %.1f, want 50.0", cs.FirstPassRatePct)
	}
	if cs.StaticViolations != 2 || cs.OwnershipViolations != 1 || cs.RevertCheckFailures != 1 {
		t.Errorf("unexpected anti-falsification catches: %+v", cs)
	}
	if cs.TotalDurationMs != 4500 {
		t.Errorf("TotalDurationMs = %d, want 4500", cs.TotalDurationMs)
	}

	store := gate.MQStore{
		SchemaVersion: gate.MQSchemaVersion,
		BaseBranch:    "main",
		ActiveBatchID: "batch-2",
		UpdatedAt:     now,
		Items: []gate.MQItem{
			{PRNumber: 1, TaskID: "t1", Branch: "b1", State: gate.MQStateMerged, BatchID: "batch-1", UpdatedAt: now},
			{PRNumber: 2, TaskID: "t2", Branch: "b2", State: gate.MQStateMerged, BatchID: "batch-1", UpdatedAt: now},
			{PRNumber: 3, TaskID: "t3", Branch: "b3", State: gate.MQStateEjected, BatchID: "batch-1", EjectReason: "bisect isolated failure", UpdatedAt: now},
			{PRNumber: 4, TaskID: "t4", Branch: "b4", State: gate.MQStateBatchVerify, BatchID: "batch-2", UpdatedAt: now},
			{PRNumber: 5, TaskID: "t5", Branch: "b5", State: gate.MQStateQueued, UpdatedAt: now},
		},
	}
	if err := gate.SaveMQStore(workdir, store); err != nil {
		t.Fatalf("SaveMQStore: %v", err)
	}
	storeLedger, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(workdir), Fsync: ledger.FsyncNever})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	for _, ev := range []ledger.Envelope{
		{Type: "MQ_ENQUEUED", Payload: json.RawMessage(`{"pr":1}`)},
		{Type: "MQ_FLAKY_RETRY", Payload: json.RawMessage(`{"pr":2,"flaky_retry":1}`)},
		{Type: "PR_MERGED", Payload: json.RawMessage(`{"pr":1}`)},
	} {
		if _, err := storeLedger.Append(ev); err != nil {
			t.Fatalf("ledger.Append: %v", err)
		}
	}
	_ = storeLedger.Close()

	mq := CollectMQSummary(workdir)
	if mq == nil {
		t.Fatal("expected non-nil MQSummary")
	}
	if mq.TotalItems != 5 || mq.MergedCount != 2 || mq.EjectedCount != 1 || mq.QueuedCount != 1 {
		t.Errorf("unexpected MQ counts: %+v", mq)
	}
	if mq.ActiveBatch != 1 || mq.MaxBatchSize != 3 || mq.BisectCount != 1 || mq.FlakyRetries != 1 {
		t.Errorf("unexpected MQ batch/bisect/flaky metrics: %+v", mq)
	}

	// RenderRetroWithOptions: unchanged when nil, renders sections when populated.
	baseSwarm := RetroSwarm{
		CoordConvID: "12345678-abcd",
		Title:       "Wave 5",
		Agents: []RetroAgent{
			{Name: "cto", Role: "cto", Model: "gemini-4-neon-high", Turns: 3, Tools: 5, PeakContext: 12000, CachePct: 80},
		},
	}
	plainOut := RenderRetroWithOptions([]RetroSwarm{baseSwarm}, RetroRenderOptions{})
	if strings.Contains(plainOut, "Critic Summary") || strings.Contains(plainOut, "Merge Queue Summary") {
		t.Errorf("expected no Critic/MQ sections when nil:\n%s", plainOut)
	}

	withTelemetry := baseSwarm
	withTelemetry.CriticSummary = cs
	withTelemetry.MQSummary = mq
	richOut := RenderRetroWithOptions([]RetroSwarm{withTelemetry}, RetroRenderOptions{})
	for _, want := range []string{"### Critic Summary", "50.0%", "### Merge Queue Summary", "| 5 | 2 | 1 | 1 | 1 | 3 | 1 | 1 |"} {
		if !strings.Contains(richOut, want) {
			t.Errorf("expected %q in rendered retro:\n%s", want, richOut)
		}
	}
}

func TestIsCTONameAndNormaliseRetroRole(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		wantCTO  bool
		wantRole string
	}{
		{"cto", true, "cto"},
		{"CTO", true, "cto"},
		{"cto-2", true, "cto"},
		{"cto-15", true, "cto"},
		{"cto-rotation-builder", false, "worker"},
		{"cto-helper", false, "worker"},
		{"cto-", false, "worker"},
		{"cto-2-fix", false, "worker"},
		{"cto_1", false, "worker"},
		{"builder-1", false, "worker"},
	}
	for _, tc := range cases {
		if got := bsq.IsCTOName(tc.name); got != tc.wantCTO {
			t.Errorf("isCTOName(%q) = %v, want %v", tc.name, got, tc.wantCTO)
		}
		if role, _ := normaliseRetroRole(tc.name, "worker"); role != tc.wantRole {
			t.Errorf("normaliseRetroRole(%q, worker) = %q, want %q", tc.name, role, tc.wantRole)
		}
		if role, _ := normaliseClaudeRole(telemetry.ClaudeTeamMember{Name: tc.name, AgentType: "general-purpose"}, false); role != tc.wantRole {
			t.Errorf("normaliseClaudeRole(%q) = %q, want %q", tc.name, role, tc.wantRole)
		}
	}
}

func TestEstimateCostMicrosUSDAndRender(t *testing.T) {
	t.Parallel()
	// Claude Sonnet: $3/1M input, $0.30/1M cached, $15/1M output.
	got := EstimateCostMicrosUSD("claude-sonnet-4-6", 1_000_000, 1_000_000, 100_000)
	want := int64(3_000_000 + 300_000 + 1_500_000) // $4.80
	if got != want {
		t.Fatalf("EstimateCostMicrosUSD = %d, want %d", got, want)
	}

	if unknown := EstimateCostMicrosUSD("unknown-model", 1000, 0, 1000); unknown != 0 {
		t.Fatalf("expected 0 for unknown model, got %d", unknown)
	}

	// RenderRetro includes estimated API-equivalent cost only when positive.
	rendered := RenderRetro([]RetroSwarm{
		{
			CoordConvID:      "conv-cost-1",
			Title:            "Cost Test",
			EstCostMicrosUSD: want,
			Agents: []RetroAgent{
				{Name: "cto", Role: "cto", Model: "claude-sonnet-4-6", Turns: 1},
			},
		},
	})
	if !strings.Contains(rendered, "Estimated API-equivalent cost: $4.80") {
		t.Fatalf("expected estimated cost line in rendered retro:\n%s", rendered)
	}

	renderedZero := RenderRetro([]RetroSwarm{
		{
			CoordConvID: "conv-cost-0",
			Title:       "No Cost",
			Agents: []RetroAgent{
				{Name: "cto", Role: "cto", Turns: 1},
			},
		},
	})
	if strings.Contains(renderedZero, "Estimated API-equivalent cost") {
		t.Fatalf("did not expect cost line when zero:\n%s", renderedZero)
	}
}

func TestCollectLedgerUsageCostMicros(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	stateDir := filepath.Join(workdir, ".bsq")
	store, _, err := ledger.Open(ledger.Options{Dir: stateDir, Fsync: ledger.FsyncNever})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	// Explicit EstCostMicrosUSD event ($0.25 = 250_000 micros).
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventTurnCompleted,
		Session: "FD-Cost",
		Usage: &ledger.UsageAttribution{
			Backend:          "claude",
			Model:            "claude-sonnet-4-6",
			InputTokens:      10_000,
			OutputTokens:     1_000,
			EstCostMicrosUSD: 250_000,
		},
	}); err != nil {
		t.Fatalf("Append 1: %v", err)
	}
	// Token-only event: 1_000_000 input tokens on gemini-4-neon = $1.25 (1_250_000 micros).
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventTurnCompleted,
		Session: "FD-Cost",
		Usage: &ledger.UsageAttribution{
			Backend:     "agy",
			Model:       "gemini-4-neon-high",
			InputTokens: 1_000_000,
		},
	}); err != nil {
		t.Fatalf("Append 2: %v", err)
	}
	_ = store.Close()

	got := CollectLedgerUsageCostMicros(workdir)
	want := int64(250_000 + 1_250_000)
	if got != want {
		t.Fatalf("CollectLedgerUsageCostMicros = %d, want %d", got, want)
	}
}
