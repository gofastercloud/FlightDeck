package dash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncodeClaudeProjectPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "/Users/dave/Code/utilities/BorderSquirrel", want: "-Users-dave-Code-utilities-BorderSquirrel"},
		{in: "/Users/dave/Code/my.repo_v2/", want: "-Users-dave-Code-my-repo-v2"},
		{in: "/tmp/a.b_c/d", want: "-tmp-a-b-c-d"},
		{in: "", want: ""},
		{in: "   ", want: ""},
	}
	for _, tc := range tests {
		got := EncodeClaudeProjectPath(tc.in)
		if got != tc.want {
			t.Errorf("EncodeClaudeProjectPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestScanClaude_MultiTurnStreamingDedupAndTokens(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/Users/dave/Code/utilities/BorderSquirrel"
	projDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ts1 := now.Add(-40 * time.Second).Format(time.RFC3339Nano)
	ts2 := now.Add(-35 * time.Second).Format(time.RFC3339Nano)
	ts3 := now.Add(-20 * time.Second).Format(time.RFC3339Nano)
	ts4 := now.Add(-10 * time.Second).Format(time.RFC3339Nano)

	claudeWriteTarget := filepath.Join(claudeDir, "plans", "plan.md")
	repoEditTarget := filepath.Join(workdir, "internal", "dash", "claude_scanner.go")
	dotClaudeTarget := filepath.Join(workdir, ".claude", "settings.json")

	lines := []string{
		// User prompt as plain string content.
		`{"type":"user","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts1 + `","agentName":"team-lead","message":{"role":"user","content":"Implement Claude scanner"}}`,
		// Streaming chunk 1 for msg_1.
		`{"type":"assistant","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts2 + `","agentName":"team-lead","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"Reading file"}],"usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":850,"output_tokens":10}}}`,
		// Streaming chunk 2 for msg_1 with tool_use + larger output_tokens.
		`{"type":"assistant","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts2 + `","agentName":"team-lead","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-6","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_1","name":"Edit","input":{"file_path":"` + repoEditTarget + `"}}],"usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":850,"output_tokens":40}}}`,
		// Streaming chunk 3 for msg_1 repeating tu_1 (must be deduplicated).
		`{"type":"assistant","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts2 + `","agentName":"team-lead","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-6","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_1","name":"Edit","input":{"file_path":"` + repoEditTarget + `"}}],"usage":{"input_tokens":100,"cache_creation_input_tokens":50,"cache_read_input_tokens":850,"output_tokens":40}}}`,
		// Tool result as array content.
		`{"type":"user","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts3 + `","agentName":"team-lead","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"ok"}]}}`,
		// Turn 2 (msg_2): writes to claudeDir and /.claude/ (must NOT increment RepoEdits) and runs Bash.
		`{"type":"assistant","sessionId":"sess-lead-001","cwd":"` + workdir + `","timestamp":"` + ts4 + `","agentName":"team-lead","message":{"id":"msg_2","role":"assistant","model":"claude-opus-4-6","stop_reason":"end_turn","content":[{"type":"Write","id":"tu_ignored","name":"Write"},{"type":"tool_use","id":"tu_2","name":"Write","input":{"file_path":"` + claudeWriteTarget + `"}},{"type":"tool_use","id":"tu_3","name":"Edit","input":{"file_path":"` + dotClaudeTarget + `"}},{"type":"tool_use","id":"tu_4","name":"Bash","input":{"description":"Run dash tests","command":"go test ./internal/dash/..."}}],"usage":{"input_tokens":200,"cache_creation_input_tokens":100,"cache_read_input_tokens":1700,"output_tokens":60}}}`,
	}

	trPath := filepath.Join(projDir, "sess-lead-001.jsonl")
	if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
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
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}

	a := snap.Agents[0]
	if a.Role != "chief" || a.Name != "Chief of Staff" {
		t.Errorf("got role=%q name=%q, want chief / Chief of Staff", a.Role, a.Name)
	}
	if a.Turns != 2 {
		t.Errorf("Turns = %d, want 2 (streaming chunks must deduplicate by message.id)", a.Turns)
	}
	if a.ToolCalls != 4 {
		t.Errorf("ToolCalls = %d, want 4", a.ToolCalls)
	}
	if a.RepoEdits != 1 {
		t.Errorf("RepoEdits = %d, want 1 (ignoring claudeDir and /.claude/ writes)", a.RepoEdits)
	}
	// Turn 1 ctx: 100 + 50 + 850 = 1000. Turn 2 ctx: 200 + 100 + 1700 = 2000.
	if a.LastContextTokens != 2000 {
		t.Errorf("LastContextTokens = %d, want 2000", a.LastContextTokens)
	}
	if a.MaxContextTokens != 2000 {
		t.Errorf("MaxContextTokens = %d, want 2000", a.MaxContextTokens)
	}
	// Uncached input: (100+50) + (200+100) = 450. CacheRead: 850 + 1700 = 2550. Output: 40 + 60 = 100.
	if a.InputTokens != 450 || a.CacheReadTokens != 2550 || a.OutputTokens != 100 {
		t.Errorf("tokens = (%d, %d, %d), want (450, 2550, 100)", a.InputTokens, a.CacheReadTokens, a.OutputTokens)
	}
	if got := TotalTokens(a.InputTokens, a.CacheReadTokens, a.OutputTokens); got != 3100 {
		t.Errorf("TotalTokens = %d, want 3100", got)
	}
	if got := CacheHitPct(a.InputTokens, a.CacheReadTokens); got != 85 {
		t.Errorf("CacheHitPct = %d, want 85", got)
	}
	if a.LastAction != "cmd: Run dash tests" {
		t.Errorf("LastAction = %q, want %q", a.LastAction, "cmd: Run dash tests")
	}

	// ActivityBuckets: 20 buckets of 30s. ts2 is -35s (bucket 18: 1 turn + 1 tool = 2),
	// ts4 is -10s (bucket 19: 1 turn + 3 tools = 4).
	if len(snap.ActivityBuckets) != 20 {
		t.Fatalf("len(ActivityBuckets) = %d, want 20", len(snap.ActivityBuckets))
	}
	if snap.ActivityBuckets[18] != 2 || snap.ActivityBuckets[19] != 4 {
		t.Errorf("ActivityBuckets[18..19] = %v, want [2 4]", snap.ActivityBuckets[18:20])
	}
	if len(snap.RecentEvents) != 4 {
		t.Fatalf("len(RecentEvents) = %d, want 4", len(snap.RecentEvents))
	}
	if snap.RecentEvents[0].Agent != "Chief of Staff" {
		t.Errorf("RecentEvents[0].Agent = %q, want Chief of Staff", snap.RecentEvents[0].Agent)
	}
}

func TestScanClaude_StateDerivation(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		line string
		want AgentState
	}{
		{
			name: "working_recent_user",
			line: `{"type":"user","sessionId":"s1","timestamp":"` + now.Add(-30*time.Second).Format(time.RFC3339) + `","message":{"role":"user","content":"go"}}`,
			want: StateWorking,
		},
		{
			name: "working_pending_tool_use",
			line: `{"type":"assistant","sessionId":"s2","timestamp":"` + now.Add(-45*time.Second).Format(time.RFC3339) + `","message":{"id":"m1","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"a.go"}}]}}`,
			want: StateWorking,
		},
		{
			name: "waiting_end_turn",
			line: `{"type":"assistant","sessionId":"s3","timestamp":"` + now.Add(-5*time.Minute).Format(time.RFC3339) + `","message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
			want: StateWaiting,
		},
		{
			name: "idle_stale",
			line: `{"type":"assistant","sessionId":"s4","timestamp":"` + now.Add(-20*time.Minute).Format(time.RFC3339) + `","message":{"id":"m3","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"old"}]}}`,
			want: StateIdle,
		},
		{
			name: "error_api_flag",
			line: `{"type":"assistant","sessionId":"s5","timestamp":"` + now.Add(-10*time.Second).Format(time.RFC3339) + `","isApiErrorMessage":true,"message":{"id":"m4","role":"assistant","content":[{"type":"text","text":"rate limit"}]}}`,
			want: StateError,
		},
		{
			name: "error_field",
			line: `{"type":"system","sessionId":"s6","timestamp":"` + now.Add(-10*time.Second).Format(time.RFC3339) + `","error":"overloaded"}`,
			want: StateError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claudeDir := t.TempDir()
			projDir := filepath.Join(claudeDir, "projects", "-tmp-test")
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(projDir, tc.name+".jsonl")
			if err := os.WriteFile(p, []byte(tc.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			snap := ScanClaude(ClaudeScanOptions{
				ClaudeDir: claudeDir,
				Now:       now,
			})
			if len(snap.Agents) != 1 {
				t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
			}
			if snap.Agents[0].State != tc.want {
				t.Errorf("State = %q, want %q", snap.Agents[0].State, tc.want)
			}
		})
	}
}

func TestScanClaude_SinceFilteringMalformedAndFallbackRoles(t *testing.T) {
	claudeDir := t.TempDir()
	projA := filepath.Join(claudeDir, "projects", "-tmp-proj-a")
	projB := filepath.Join(claudeDir, "projects", "-tmp-proj-b")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	oldTS := now.Add(-2 * time.Hour).Format(time.RFC3339)
	leadTS := now.Add(-5 * time.Minute).Format(time.RFC3339)
	ctoTS := now.Add(-2 * time.Minute).Format(time.RFC3339)

	// Stale session excluded by Since.
	if err := os.WriteFile(filepath.Join(projA, "stale.jsonl"), []byte(
		`{"type":"user","sessionId":"stale-1","timestamp":"`+oldTS+`","message":{"role":"user","content":"old"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// Primary session without agentName + malformed line.
	if err := os.WriteFile(filepath.Join(projA, "lead.jsonl"), []byte(strings.Join([]string{
		`{not valid json`,
		`{"type":"user","sessionId":"lead-1","timestamp":"` + leadTS + `","message":{"role":"user","content":"Coordinate work"}}`,
		`{"type":"assistant","sessionId":"lead-1","timestamp":"` + leadTS + `","message":{"id":"m1","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// CTO session in another project dir.
	if err := os.WriteFile(filepath.Join(projB, "cto.jsonl"), []byte(strings.Join([]string{
		`{"type":"user","sessionId":"cto-1","timestamp":"` + ctoTS + `","agentName":"cto-3","message":{"role":"user","content":"Build scanner"}}`,
		`{"type":"assistant","sessionId":"cto-1","timestamp":"` + ctoTS + `","agentName":"cto-3","message":{"id":"m2","role":"assistant","model":"claude-opus-4-6","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Grep","input":{"pattern":"ScanBrain"}}],"usage":{"input_tokens":20,"output_tokens":15}}}`,
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing Workdir returns empty Snapshot gracefully.
	emptySnap := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   "/nonexistent/path",
		Now:       now,
	})
	if len(emptySnap.Agents) != 0 || emptySnap.Quota != nil {
		t.Fatalf("expected empty snapshot with nil Quota, got %+v", emptySnap)
	}

	// Empty Workdir scans all project dirs and respects Since.
	snap := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Now:       now,
		Since:     now.Add(-30 * time.Minute),
	})
	if snap.Quota != nil {
		t.Fatalf("expected Quota == nil")
	}
	if len(snap.Agents) != 2 {
		t.Fatalf("expected 2 agents (stale excluded), got %d", len(snap.Agents))
	}
	if snap.Agents[0].Role != "chief" || snap.Agents[0].Name != "Chief of Staff" {
		t.Errorf("Agents[0] = (%q, %q), want (chief, Chief of Staff)", snap.Agents[0].Role, snap.Agents[0].Name)
	}
	if snap.Agents[1].Role != "cto" || snap.Agents[1].Name != "cto-3" {
		t.Errorf("Agents[1] = (%q, %q), want (cto, cto-3)", snap.Agents[1].Role, snap.Agents[1].Name)
	}
	if snap.TotalWorkers != 1 {
		t.Errorf("TotalWorkers = %d, want 1", snap.TotalWorkers)
	}

	// Render at 80 columns must succeed cleanly within 80 cols.
	rendered := Render(snap, RenderOptions{Width: 80})
	if rendered == "" {
		t.Fatal("Render returned empty output")
	}
	for i, line := range strings.Split(strings.TrimSuffix(rendered, "\n"), "\n") {
		if w := visibleWidth(line); w > 80 {
			t.Errorf("line %d exceeds 80 cols (%d): %q", i+1, w, line)
		}
	}
}

func TestScanClaude_RepoEditsScopedToWorkdir(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := t.TempDir()
	projDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ts := now.Add(-10 * time.Second).Format(time.RFC3339Nano)
	repoFile := filepath.Join(workdir, "foo.go")

	lines := []string{
		`{"type":"user","sessionId":"sess-scope-1","cwd":"` + workdir + `","timestamp":"` + ts + `","message":{"role":"user","content":"Check setup"}}`,
		`{"type":"assistant","sessionId":"sess-scope-1","cwd":"` + workdir + `","timestamp":"` + ts + `","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-6","stop_reason":"end_turn","content":[{"type":"tool_use","id":"tu_tmp","name":"Write","input":{"file_path":"/tmp/setup.nu"}},{"type":"tool_use","id":"tu_other","name":"Edit","input":{"file_path":"/Users/dave/other-repo/bar.go"}},{"type":"tool_use","id":"tu_repo","name":"Edit","input":{"file_path":"` + repoFile + `"}}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
	}
	trPath := filepath.Join(projDir, "sess-scope-1.jsonl")
	if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   workdir,
		Now:       now,
		Since:     now.Add(-1 * time.Hour),
	})
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}
	if snap.Agents[0].RepoEdits != 1 {
		t.Fatalf("RepoEdits = %d, want 1 (only <workdir>/foo.go, ignoring /tmp/setup.nu and other-repo)", snap.Agents[0].RepoEdits)
	}
}
