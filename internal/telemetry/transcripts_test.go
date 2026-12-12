package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgyTranscriptIncrementalAndLastAssistant(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	trPath := filepath.Join(dir, "transcript.jsonl")
	workdir := filepath.Join(dir, "repo")
	repoFile := filepath.Join(workdir, "main.go")

	var lines []string
	// Pad with >70 KiB of early entries so ReadLastAgyAssistant exercises ReadTailChunk.
	filler := strings.Repeat("a", 200)
	for i := 0; i < 350; i++ {
		lines = append(lines, `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:00:00Z","model":"gemini-3","input_tokens":10,"cache_read_tokens":90,"output_tokens":5,"content":"`+filler+`"}`)
	}
	lines = append(lines, `{"step_index":351,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:05:00Z","model":"gemini-3","input_tokens":100,"cache_read_tokens":900,"output_tokens":50,"content":"final answer","tool_calls":[{"name":"edit_file","args":{"Path":"`+filepath.ToSlash(repoFile)+`"}}]}`)
	if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	text, ts, err := ReadLastAgyAssistant(trPath)
	if err != nil {
		t.Fatalf("ReadLastAgyAssistant: %v", err)
	}
	if text != "final answer" || ts.IsZero() {
		t.Fatalf("ReadLastAgyAssistant = (%q, %v), want final answer", text, ts)
	}

	sess, off, err := ParseAgyTranscriptIncremental(trPath, 0, nil)
	if err != nil {
		t.Fatalf("ParseAgyTranscriptIncremental: %v", err)
	}
	if len(sess.Turns) != 351 || off == 0 {
		t.Fatalf("got %d turns, offset %d", len(sess.Turns), off)
	}

	// Append one more turn and tail incrementally.
	f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.WriteString(`{"step_index":352,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-10T10:06:00Z","model":"gemini-3","input_tokens":50,"cache_read_tokens":950,"output_tokens":20,"content":"appended"}` + "\n"); err != nil {
		t.Fatalf("append: %v", err)
	}
	_ = f.Close()

	sess2, off2, err := ParseAgyTranscriptIncremental(trPath, off, &sess)
	if err != nil {
		t.Fatalf("incremental: %v", err)
	}
	if len(sess2.Turns) != 352 || off2 <= off {
		t.Fatalf("got %d turns, off2=%d (prev %d)", len(sess2.Turns), off2, off)
	}

	edits := ExtractRepoEdits(sess.Turns[350].ToolCalls, filepath.Join(dir, "brain"), "conv1", workdir)
	if len(edits) != 1 || edits[0] != filepath.ToSlash(repoFile) {
		t.Fatalf("ExtractRepoEdits = %v, want [%s]", edits, repoFile)
	}
}

func TestSwarmBoardAndEscalationDetection(t *testing.T) {
	t.Parallel()

	brainDir := t.TempDir()
	coordID := "coord-1"
	swarmDir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	membersJSON := `{"title":"Telemetry Epic","members":{"cto":{"conversation_id":"cto-1","role":"cto","model":"gemini-4-neon-high"}}}`
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o644); err != nil {
		t.Fatalf("write members: %v", err)
	}
	boardLines := strings.Join([]string{
		`{"seq":1,"agent":"cto","text":"@coordinator [escalate] Need schema approval","time":"2026-12-10 10:00:00"}`,
		`{"seq":2,"agent":"cto","text":"@coordinator [status] epic: core\nstatus: on_track","time":"2026-12-10 10:01:00"}`,
	}, "\n") + "\n"
	boardPath := filepath.Join(swarmDir, "board.jsonl")
	if err := os.WriteFile(boardPath, []byte(boardLines), 0o644); err != nil {
		t.Fatalf("write board: %v", err)
	}

	tc := NewTailCache()
	meta, ok := LoadSwarmMeta(brainDir, coordID, 5, tc)
	if !ok || meta.Title != "Telemetry Epic" || meta.BoardHead != 2 {
		t.Fatalf("LoadSwarmMeta = (ok=%v, %+v)", ok, meta)
	}
	if meta.ActiveEscalation == nil || meta.ActiveEscalation.Tag != "escalate" {
		t.Fatalf("expected active escalate alert, got %+v", meta.ActiveEscalation)
	}
	if meta.LatestStatus == "" {
		t.Fatal("expected non-empty LatestStatus")
	}

	// Post [resolved] and verify escalation clears.
	f, err := os.OpenFile(boardPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.WriteString(`{"seq":3,"agent":"coordinator","text":"@cto [resolved] Approved","time":"2026-12-10 10:02:00"}` + "\n"); err != nil {
		t.Fatalf("append: %v", err)
	}
	_ = f.Close()

	head, _, _, esc, _ := LoadSwarmBoard(boardPath, 5, tc)
	if head != 3 || esc != nil {
		t.Fatalf("expected head=3 and cleared escalation, got head=%d esc=%+v", head, esc)
	}
}

func TestClaudeTranscriptDedupeAndDiscovery(t *testing.T) {
	t.Parallel()

	claudeDir := t.TempDir()
	workdir := filepath.Join(claudeDir, "work", "my-repo")
	encoded := EncodeClaudeProjectPath(workdir)
	projDir := filepath.Join(claudeDir, "projects", encoded)
	subDir := filepath.Join(projDir, "sess-1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	trPath := filepath.Join(projDir, "sess-1.jsonl")
	// Streaming chunks sharing msg_1 must deduplicate and use input + cache_creation_input.
	lines := strings.Join([]string{
		`{"type":"assistant","sessionId":"sess-1","cwd":"` + filepath.ToSlash(workdir) + `","timestamp":"2026-12-10T10:00:00Z","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_creation_input_tokens":200,"cache_read_input_tokens":500,"output_tokens":20},"content":[{"type":"text","text":"Part 1"}]}}`,
		`{"type":"assistant","sessionId":"sess-1","cwd":"` + filepath.ToSlash(workdir) + `","timestamp":"2026-12-10T10:00:01Z","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_creation_input_tokens":200,"cache_read_input_tokens":500,"output_tokens":80},"content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"file_path":"` + filepath.ToSlash(filepath.Join(workdir, "a.go")) + `"}}]}}`,
		`{"type":"assistant","sessionId":"sess-1","cwd":"` + filepath.ToSlash(workdir) + `","timestamp":"2026-12-10T10:01:00Z","message":{"id":"msg_2","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":50,"cache_creation_input_tokens":0,"cache_read_input_tokens":950,"output_tokens":30},"content":[{"type":"text","text":"Done!"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(lines), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	subPath := filepath.Join(subDir, "agent-1.jsonl")
	if err := os.WriteFile(subPath, []byte(`{"type":"assistant","sessionId":"agent-1","cwd":"`+filepath.ToSlash(workdir)+`","timestamp":"2026-12-10T10:02:00Z","message":{"id":"m1","role":"assistant","model":"claude-haiku-4-5","usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":5},"content":"ok"}}`+"\n"), 0o644); err != nil {
		t.Fatalf("write sub: %v", err)
	}

	discovered := DiscoverClaudeTranscripts(claudeDir, workdir, nil)
	if len(discovered) != 2 {
		t.Fatalf("DiscoverClaudeTranscripts len = %d, want 2 (%v)", len(discovered), discovered)
	}

	future := time.Now().Add(24 * time.Hour)
	if empty := DiscoverClaudeTranscripts(claudeDir, workdir, &future); len(empty) != 0 {
		t.Fatalf("expected 0 transcripts after future since, got %v", empty)
	}

	sess, err := ParseClaudeTranscript(trPath)
	if err != nil {
		t.Fatalf("ParseClaudeTranscript: %v", err)
	}
	if len(sess.Turns) != 2 {
		t.Fatalf("Turns = %d, want 2 (deduped msg_1 + msg_2)", len(sess.Turns))
	}
	if got := sess.Turns[0].Usage.UncachedInput(); got != 300 {
		t.Fatalf("msg_1 UncachedInput = %d, want 300 (100+200)", got)
	}
	if got := sess.Turns[0].Usage.OutputTokens; got != 80 {
		t.Fatalf("msg_1 OutputTokens = %d, want 80", got)
	}

	lastText, _, err := ReadLastClaudeAssistant(trPath)
	if err != nil || lastText != "Done!" {
		t.Fatalf("ReadLastClaudeAssistant = (%q, %v), want Done!", lastText, err)
	}

	// Team config parsing.
	teamDir := filepath.Join(claudeDir, "teams", "alpha")
	if err := os.MkdirAll(teamDir, 0o755); err != nil {
		t.Fatalf("mkdir team: %v", err)
	}
	if err := os.WriteFile(filepath.Join(teamDir, "config.json"), []byte(`{"name":"alpha","createdAt":1700000000000,"members":[{"name":"lead","sessionId":"sess-1"}]}`), 0o644); err != nil {
		t.Fatalf("write team: %v", err)
	}
	teams := LoadClaudeTeams(claudeDir)
	if len(teams) != 1 || teams[0].Name != "alpha" || len(teams[0].Members) != 1 {
		t.Fatalf("LoadClaudeTeams = %+v", teams)
	}
}
