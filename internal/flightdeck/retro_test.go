package flightdeck

import (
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
