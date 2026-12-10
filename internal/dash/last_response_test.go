package dash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTranscriptFile(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestExtractLastAssistantResponse_AgyPrefersFullAndSkipsToolTurns(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Now().UTC()
	ts := func(offset time.Duration) string {
		return now.Add(offset).Format(time.RFC3339)
	}

	convID := "conv-chief-1"
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")

	// Compact transcript.jsonl has a truncated response.
	writeTranscriptFile(t, filepath.Join(logsDir, "transcript.jsonl"), []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + ts(-5*time.Minute) + `","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-Alpha)"}`,
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + ts(-4*time.Minute) + `","content":"Check /Users/dave/Code/alpha"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-3*time.Minute) + `","model":"gemini-4-neon-high","content":"Short truncated..."}`,
	})

	// Full transcript_full.jsonl has the complete unwrapped Markdown + trailing tool/thinking turns.
	wantMarkdown := "## Summary\n\nHere is a very long unwrapped command:\n\n```bash\ngo test -race -count=1 ./internal/dash/... ./internal/flightdeck/...\n```\n\nAll checks passed."
	escapedWant := strings.ReplaceAll(wantMarkdown, "\n", "\\n")

	writeTranscriptFile(t, filepath.Join(logsDir, "transcript_full.jsonl"), []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + ts(-5*time.Minute) + `","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-Alpha)"}`,
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + ts(-4*time.Minute) + `","content":"Check /Users/dave/Code/alpha"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-3*time.Minute) + `","model":"gemini-4-neon-high","content":"Earlier response"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-2*time.Minute) + `","model":"gemini-4-neon-high","content":"` + escapedWant + `"}`,
		// Trailing tool-call-only turn (no content)
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-1*time.Minute) + `","model":"gemini-4-neon-high","thinking":"Thinking only...","content":"","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}}]}`,
		// Trailing GENERIC tool output turn (must be ignored)
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"` + ts(-30*time.Second) + `","content":"Command exited with code 0."}`,
		// Trailing whitespace-only PLANNER_RESPONSE (must be ignored)
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-10*time.Second) + `","model":"gemini-4-neon-high","content":"   \n\t  "}`,
	})

	// Second conversation for a different session (should not be selected).
	otherDir := filepath.Join(brainDir, "conv-other", ".system_generated", "logs")
	writeTranscriptFile(t, filepath.Join(otherDir, "transcript.jsonl"), []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + ts(-2*time.Minute) + `","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-Beta)"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(-1*time.Minute) + `","model":"gemini-4-neon-high","content":"Wrong session response"}`,
	})

	res, err := ExtractLastAssistantResponse(LastResponseOptions{
		Session:   "FD-Alpha",
		Workdir:   "/Users/dave/Code/alpha",
		Backend:   "agy",
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ExtractLastAssistantResponse: %v", err)
	}
	if res.Backend != "agy" {
		t.Errorf("Backend = %q, want agy", res.Backend)
	}
	if res.ConversationID != convID {
		t.Errorf("ConversationID = %q, want %q", res.ConversationID, convID)
	}
	if !strings.HasSuffix(res.TranscriptPath, "transcript_full.jsonl") {
		t.Errorf("TranscriptPath = %q, expected transcript_full.jsonl", res.TranscriptPath)
	}
	if res.Text != wantMarkdown {
		t.Errorf("Text mismatch:\ngot:  %q\nwant: %q", res.Text, wantMarkdown)
	}
}

func TestExtractLastAssistantResponse_AgyFallbackToCompactAndWorkdir(t *testing.T) {
	brainDir := t.TempDir()
	now := time.Now().UTC()
	ts := now.Add(-1 * time.Minute).Format(time.RFC3339)

	convID := "conv-workdir-only"
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	writeTranscriptFile(t, filepath.Join(logsDir, "transcript.jsonl"), []string{
		`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + ts + `","content":"Work in /Users/dave/Code/myrepo"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"/Users/dave/Code/myrepo/README.md"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-4-neon-high","content":"Compact fallback response"}`,
	})

	res, err := ExtractLastAssistantResponse(LastResponseOptions{
		Session:   "FD-MissingSession",
		Workdir:   "/Users/dave/Code/myrepo",
		Backend:   "auto",
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ExtractLastAssistantResponse: %v", err)
	}
	if res.Text != "Compact fallback response" {
		t.Errorf("Text = %q, want %q", res.Text, "Compact fallback response")
	}
	if !strings.HasSuffix(res.TranscriptPath, "transcript.jsonl") {
		t.Errorf("TranscriptPath = %q, expected transcript.jsonl", res.TranscriptPath)
	}
}

func TestExtractLastAssistantResponse_Claude(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/Users/dave/Code/claude-proj"
	encoded := EncodeClaudeProjectPath(workdir)
	sessID := "11111111-2222-3333-4444-555555555555"
	trPath := filepath.Join(claudeDir, "projects", encoded, sessID+".jsonl")

	now := time.Now().UTC()
	ts := func(offset time.Duration) string {
		return now.Add(offset).Format(time.RFC3339Nano)
	}

	writeTranscriptFile(t, trPath, []string{
		`{"type":"user","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + ts(-5*time.Minute) + `","message":{"role":"user","content":"Review the PR"}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + ts(-4*time.Minute) + `","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"First response"}]}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + ts(-3*time.Minute) + `","message":{"id":"msg_2","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"thinking","thinking":"deep thought"},{"type":"text","text":"Paragraph one."},{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + ts(-2*time.Minute) + `","message":{"id":"msg_2","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"Paragraph two."}]}}`,
		// Trailing thinking + tool_use only turn (must be ignored)
		`{"type":"assistant","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + ts(-1*time.Minute) + `","message":{"id":"msg_3","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"thinking","thinking":"more thinking"},{"type":"tool_use","id":"tu_2","name":"Read","input":{"file_path":"README.md"}}]}}`,
	})

	res, err := ExtractLastAssistantResponse(LastResponseOptions{
		Workdir:   workdir,
		Backend:   "claude",
		BrainDir:  t.TempDir(),
		ClaudeDir: claudeDir,
	})
	if err != nil {
		t.Fatalf("ExtractLastAssistantResponse(claude): %v", err)
	}
	if res.Backend != "claude" {
		t.Errorf("Backend = %q, want claude", res.Backend)
	}
	if res.ConversationID != sessID {
		t.Errorf("ConversationID = %q, want %q", res.ConversationID, sessID)
	}
	if res.TranscriptPath != trPath {
		t.Errorf("TranscriptPath = %q, want %q", res.TranscriptPath, trPath)
	}
	want := "Paragraph one.\n\nParagraph two."
	if res.Text != want {
		t.Errorf("Text = %q, want %q", res.Text, want)
	}
}

func TestExtractLastAssistantResponse_Errors(t *testing.T) {
	if _, err := ExtractLastAssistantResponse(LastResponseOptions{Backend: "unknown"}); err == nil {
		t.Fatal("expected error for unsupported backend")
	}
	if _, err := ExtractLastAssistantResponse(LastResponseOptions{
		Backend:   "auto",
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	}); err == nil {
		t.Fatal("expected error when no transcripts exist")
	}
}

var chatBase = time.Now().UTC().Add(-time.Minute).Truncate(time.Second)

func tsAt(sec int) string { return chatBase.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }

// writeAgyTranscripts writes identical compact and full transcripts, as the
// scanner discovers conversations via transcript.jsonl.
func writeAgyTranscripts(t *testing.T, logsDir string, lines []string) {
	t.Helper()
	writeTranscriptFile(t, filepath.Join(logsDir, "transcript.jsonl"), lines)
	writeTranscriptFile(t, filepath.Join(logsDir, "transcript_full.jsonl"), lines)
}

func TestExtractLastAssistantResponse_TimestampFromEntry(t *testing.T) {
	brainDir := t.TempDir()
	convID := "conv-ts"
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	writeAgyTranscripts(t, logsDir, []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","created_at":"` + tsAt(0) + `","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-TS)"}`,
		`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + tsAt(1) + `","content":"Check /Users/dave/Code/tsrepo"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high","created_at":"` + tsAt(5) + `","content":"hello"}`,
	})
	res, err := ExtractLastAssistantResponse(LastResponseOptions{Session: "FD-TS", Workdir: "/Users/dave/Code/tsrepo", Backend: "agy", BrainDir: brainDir, ClaudeDir: t.TempDir()})
	if err != nil {
		t.Fatalf("ExtractLastAssistantResponse: %v", err)
	}
	want := chatBase.Add(5 * time.Second)
	if !res.Timestamp.Equal(want) {
		t.Errorf("Timestamp = %v, want %v", res.Timestamp, want)
	}
}

func TestExtractLastAssistantResponse_TimestampFallsBackToModTime(t *testing.T) {
	brainDir := t.TempDir()
	logsDir := filepath.Join(brainDir, "conv-mt", ".system_generated", "logs")
	path := filepath.Join(logsDir, "transcript_full.jsonl")
	writeAgyTranscripts(t, logsDir, []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-MT)"}`,
		`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","content":"Check /Users/dave/Code/mtrepo"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high","content":"no ts"}`,
	})
	mod := time.Date(2025, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	res, err := ExtractLastAssistantResponse(LastResponseOptions{Session: "FD-MT", Workdir: "/Users/dave/Code/mtrepo", Backend: "agy", BrainDir: brainDir, ClaudeDir: t.TempDir()})
	if err != nil {
		t.Fatalf("ExtractLastAssistantResponse: %v", err)
	}
	if !res.Timestamp.Equal(mod) {
		t.Errorf("Timestamp = %v, want mod time %v", res.Timestamp, mod)
	}
}

func TestExtractRecentChatTurns_Agy(t *testing.T) {
	brainDir := t.TempDir()
	logsDir := filepath.Join(brainDir, "conv-turns", ".system_generated", "logs")
	writeAgyTranscripts(t, logsDir, []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","created_at":"` + tsAt(0) + `","content":"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: FD-T)"}`,
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + tsAt(1) + `","content":"first question /Users/dave/Code/trepo"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high","created_at":"` + tsAt(2) + `","content":"first answer"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high","created_at":"` + tsAt(3) + `","content":"","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}}]}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","created_at":"` + tsAt(4) + `","content":"tool output"}`,
		`{"step_index":5,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + tsAt(5) + `","content":"<SYSTEM_MESSAGE>hook</SYSTEM_MESSAGE>"}`,
		`{"step_index":6,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + tsAt(6) + `","content":"second question"}`,
		`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high","created_at":"` + tsAt(7) + `","content":"second answer"}`,
	})
	opts := LastResponseOptions{Session: "FD-T", Workdir: "/Users/dave/Code/trepo", Backend: "agy", BrainDir: brainDir, ClaudeDir: t.TempDir()}
	turns, err := ExtractRecentChatTurns(opts, 20)
	if err != nil {
		t.Fatalf("ExtractRecentChatTurns: %v", err)
	}
	wantTexts := []string{"first question /Users/dave/Code/trepo", "first answer", "second question", "second answer"}
	wantRoles := []string{"user", "assistant", "user", "assistant"}
	if len(turns) != len(wantTexts) {
		t.Fatalf("got %d turns, want %d: %+v", len(turns), len(wantTexts), turns)
	}
	for i, tr := range turns {
		if tr.Text != wantTexts[i] || tr.Role != wantRoles[i] {
			t.Errorf("turn %d = %s %q, want %s %q", i, tr.Role, tr.Text, wantRoles[i], wantTexts[i])
		}
		if tr.Backend != "agy" || tr.ConversationID != "conv-turns" || tr.Timestamp.IsZero() {
			t.Errorf("turn %d metadata wrong: %+v", i, tr)
		}
		if i > 0 && !tr.Timestamp.After(turns[i-1].Timestamp) {
			t.Errorf("turn %d not chronological", i)
		}
	}
	if turns[3].Index != 7 {
		t.Errorf("Index = %d, want 7", turns[3].Index)
	}

	limited, err := ExtractRecentChatTurns(opts, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 2 || limited[0].Text != "second question" || limited[1].Text != "second answer" {
		t.Errorf("limit not applied: %+v", limited)
	}
}

func TestExtractRecentChatTurns_Claude(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/Users/dave/Code/claude-turns"
	sessID := "99999999-2222-3333-4444-555555555555"
	trPath := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir), sessID+".jsonl")
	writeTranscriptFile(t, trPath, []string{
		`{"type":"user","sessionId":"` + sessID + `","cwd":"` + workdir + `","timestamp":"` + tsAt(0) + `","message":{"role":"user","content":"Review the PR"}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","timestamp":"` + tsAt(1) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Part one."},{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`,
		`{"type":"user","sessionId":"` + sessID + `","timestamp":"` + tsAt(2) + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","timestamp":"` + tsAt(3) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Part two."}]}}`,
		`{"type":"user","sessionId":"` + sessID + `","timestamp":"` + tsAt(4) + `","message":{"role":"user","content":[{"type":"text","text":"thanks"}]}}`,
		`{"type":"assistant","sessionId":"` + sessID + `","timestamp":"` + tsAt(5) + `","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"Final."}]}}`,
	})
	turns, err := ExtractRecentChatTurns(LastResponseOptions{Workdir: workdir, Backend: "claude", BrainDir: t.TempDir(), ClaudeDir: claudeDir}, 20)
	if err != nil {
		t.Fatalf("ExtractRecentChatTurns(claude): %v", err)
	}
	want := []struct{ role, text string }{
		{"user", "Review the PR"},
		{"assistant", "Part one.\n\nPart two."},
		{"user", "thanks"},
		{"assistant", "Final."},
	}
	if len(turns) != len(want) {
		t.Fatalf("got %d turns, want %d: %+v", len(turns), len(want), turns)
	}
	for i, w := range want {
		if turns[i].Role != w.role || turns[i].Text != w.text || turns[i].Backend != "claude" {
			t.Errorf("turn %d = %+v, want %s %q", i, turns[i], w.role, w.text)
		}
	}
	if !turns[1].Timestamp.Equal(chatBase.Add(3 * time.Second)) {
		t.Errorf("merged assistant timestamp = %v", turns[1].Timestamp)
	}
}
