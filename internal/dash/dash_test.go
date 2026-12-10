package dash

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTranscript(t *testing.T, brainDir, convID string, mtime time.Time, lines []string) {
	t.Helper()
	dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestScanBrainAndRender(t *testing.T) {
	brain := t.TempDir()
	now := time.Date(2026, 12, 8, 14, 20, 0, 0, time.UTC)

	// Coordinator (Chief of Staff) calling swarm title + add
	writeTranscript(t, brain, "coord-111111", now.Add(-20*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T14:18:00Z","content":"Build the feature"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T14:18:10Z","model":"gemini-pro-orchestrator-neon","input_tokens":10000,"cache_read_tokens":7500,"output_tokens":300,"tool_calls":[{"name":"swarm","args":{"action":"\"title\"","title":"\"PR Board Refresh\""}},{"name":"swarm","args":{"action":"\"add\"","name":"\"worker-pr\"","brief":"\"Update scripts/pr-board.sh\""}}]}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T14:19:40Z","model":"gemini-pro-orchestrator-neon","input_tokens":12000,"cache_read_tokens":9000,"output_tokens":150,"tool_calls":[]}`,
	})

	// Active Hydrogen worker
	writeTranscript(t, brain, "work-222222", now.Add(-10*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T14:18:15Z","content":"@worker-pr Update scripts/pr-board.sh"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T14:19:50Z","model":"gemini-4-hydrogen-medium","input_tokens":8000,"cache_read_tokens":4000,"output_tokens":500,"tool_calls":[{"name":"edit_file","args":{"Path":"\"/repo/scripts/pr-board.sh\""}}]}`,
	})

	snap := ScanBrain(ScanOptions{
		BrainDir: brain,
		Since:    now.Add(-10 * time.Minute),
		Now:      now,
	})

	if snap.SwarmTitle != "PR Board Refresh" {
		t.Fatalf("expected swarm title 'PR Board Refresh', got %q", snap.SwarmTitle)
	}
	if len(snap.Agents) != 2 {
		t.Fatalf("expected 2 agents, got %d", len(snap.Agents))
	}
	if snap.Agents[0].Role != "chief" || snap.Agents[0].Name != "Chief of Staff" {
		t.Fatalf("expected Chief of Staff first, got %+v", snap.Agents[0])
	}
	if snap.Agents[0].State != StateWaiting {
		t.Fatalf("expected Chief of Staff waiting, got %s", snap.Agents[0].State)
	}
	if snap.Agents[1].Role != "worker" || snap.Agents[1].Name != "worker-pr" {
		t.Fatalf("expected worker-pr second, got %+v", snap.Agents[1])
	}
	if snap.Agents[1].State != StateWorking {
		t.Fatalf("expected worker-pr working, got %s", snap.Agents[1].State)
	}
	if snap.ActiveWorkers != 1 || snap.TotalWorkers != 1 {
		t.Fatalf("expected 1/1 workers, got %d/%d", snap.ActiveWorkers, snap.TotalWorkers)
	}
	if snap.TotalToolCalls != 3 {
		t.Fatalf("expected 3 tool calls, got %d", snap.TotalToolCalls)
	}

	out := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: 90, BlinktActive: true})
	for _, want := range []string{"FD-FlightDeck", "PR Board Refresh", "Chief of Staff", "worker-pr", "Hydrogen M", "edit_file: pr-board.sh", "● blinkt", "1 working"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output missing %q:\n%s", want, out)
		}
	}
}

func TestCTOHierarchyRender(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt:    now,
		ActiveWorkers:  1,
		WaitingWorkers: 1,
		TotalWorkers:   2,
		Agents: []AgentSummary{
			{Name: "Chief of Staff", Role: "chief", State: StateIdle, Model: "gemini-4-neon-medium", LastActivity: now},
			{Name: "cto", Role: "cto", State: StateWaiting, Model: "gemini-4-neon-high", LastActivity: now},
			{Name: "cli-builder", Role: "worker", State: StateWorking, Model: "gemini-4-hydrogen-medium", LastActivity: now},
		},
	}
	out := Render(snap, RenderOptions{Session: "FD-Test", Width: 90})
	for _, want := range []string{"1 working", "1 waiting", "2 total", "Chief of Staff", "cto", "  cli-builder"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered CTO hierarchy missing %q:\n%s", want, out)
		}
	}
}

func TestBlinktClient(t *testing.T) {
	type call struct {
		method string
		path   string
		body   map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		calls = append(calls, call{method: r.Method, path: r.URL.Path, body: body})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"active_source":"blocky","leases":[]}`))
	}))
	defer srv.Close()

	c := NewBlinktClient(srv.URL, "FD-FlightDeck")
	if !c.Probe() {
		t.Fatal("expected Probe() to return true")
	}
	c.RenewBase(0)
	c.RenewBase(2)
	c.TriggerEffect("wipe-right", "green", "worker-started")
	c.Clear()

	if len(calls) != 6 {
		t.Fatalf("expected 6 HTTP calls, got %d: %+v", len(calls), calls)
	}
	if calls[1].body["mode"] != "solid" || calls[1].body["source"] != "flightdeck-FD-FlightDeck" {
		t.Errorf("unexpected idle lease: %+v", calls[1])
	}
	if calls[2].body["mode"] != "bar" || calls[2].body["count"] != float64(2) {
		t.Errorf("unexpected active bar lease: %+v", calls[2])
	}
	if calls[3].path != "/v1/effect" || calls[3].body["mode"] != "wipe-right" {
		t.Errorf("unexpected effect call: %+v", calls[3])
	}
	if calls[4].method != http.MethodDelete || calls[4].path != "/v1/lease/flightdeck-FD-FlightDeck-orchestrator" {
		t.Errorf("unexpected orchestrator clear: %+v", calls[4])
	}
	if calls[5].method != http.MethodDelete || calls[5].path != "/v1/lease/flightdeck-FD-FlightDeck" {
		t.Errorf("unexpected base clear: %+v", calls[5])
	}
}

func TestDefaultBrainDir(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, ".gemini", "antigravity", "brain")
	cli := filepath.Join(home, ".gemini", "antigravity-cli", "brain")

	if got := defaultBrainDir(home); got != legacy {
		t.Fatalf("expected fallback %q, got %q", legacy, got)
	}

	if err := os.MkdirAll(cli, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := defaultBrainDir(home); got != cli {
		t.Fatalf("expected cli dir %q when present, got %q", cli, got)
	}
}

func TestTrueTokenAndContextTelemetry(t *testing.T) {
	brain := t.TempDir()
	now := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

	// Turn 1: 10k uncached + 90k cached = 100k context
	// Turn 2 (peak): 30k uncached + 170k cached = 200k context
	// Turn 3 (shrinks): 20k uncached + 140k cached = 160k context
	// Turn 4 (trailing zero-token turn): must not wipe LastContextTokens or MaxContextTokens
	writeTranscript(t, brain, "telemetry-111111", now.Add(-15*time.Second), []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-09T13:58:00Z","content":"Run telemetry check"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T13:58:10Z","model":"gemini-4-neon-high","input_tokens":10000,"cache_read_tokens":90000,"output_tokens":500,"tool_calls":[]}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T13:58:30Z","model":"gemini-4-neon-high","input_tokens":30000,"cache_read_tokens":170000,"output_tokens":700,"tool_calls":[]}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T13:59:00Z","model":"gemini-4-neon-high","input_tokens":20000,"cache_read_tokens":140000,"output_tokens":800,"tool_calls":[]}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-09T13:59:45Z","model":"gemini-4-neon-high","input_tokens":0,"cache_read_tokens":0,"output_tokens":0,"tool_calls":[]}`,
	})

	snap := ScanBrain(ScanOptions{
		BrainDir: brain,
		Since:    now.Add(-10 * time.Minute),
		Now:      now,
	})
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}
	a := snap.Agents[0]
	if a.LastContextTokens != 160_000 {
		t.Fatalf("LastContextTokens = %d, want 160000", a.LastContextTokens)
	}
	if a.MaxContextTokens != 200_000 {
		t.Fatalf("MaxContextTokens = %d, want 200000", a.MaxContextTokens)
	}
	if a.LastInputTokens != 20_000 {
		t.Fatalf("LastInputTokens = %d, want 20000", a.LastInputTokens)
	}

	// Totals: input=60k, cache=400k, output=2k -> total=462k
	if got := TotalTokens(a.InputTokens, a.CacheReadTokens, a.OutputTokens); got != 462_000 {
		t.Fatalf("TotalTokens(agent) = %d, want 462000", got)
	}
	totalTok, cachePct, _ := computeStats(snap)
	if totalTok != 462_000 {
		t.Fatalf("computeStats totalTok = %d, want 462000", totalTok)
	}
	// 400_000 * 100 / (60_000 + 400_000) = 86%
	if cachePct != 86 {
		t.Fatalf("computeStats cachePct = %d, want 86", cachePct)
	}

	// Agent row renders total tokens including cache read (462.0k).
	tokCell := stripANSI(renderAgentTokens(a, 6))
	if strings.TrimSpace(tokCell) != "462.0k" {
		t.Fatalf("renderAgentTokens = %q, want 462.0k", tokCell)
	}
}

func TestTokenAndCacheHelpers(t *testing.T) {
	if got := TotalTokens(10_000, 90_000, 2_500); got != 102_500 {
		t.Fatalf("TotalTokens = %d, want 102500", got)
	}
	if got := CacheHitPct(0, 0); got != 0 {
		t.Fatalf("CacheHitPct(0, 0) = %d, want 0", got)
	}
	if got := CacheHitPct(10_000, 90_000); got != 90 {
		t.Fatalf("CacheHitPct(10k, 90k) = %d, want 90 (not 100)", got)
	}
}

func TestContextWarningThresholds(t *testing.T) {
	cases := []struct {
		name  string
		agent AgentSummary
		want  string
	}{
		{
			name:  "below warn",
			agent: AgentSummary{State: StateWorking, LastContextTokens: 149_999},
			want:  "",
		},
		{
			name:  "at warn",
			agent: AgentSummary{State: StateWorking, LastContextTokens: 150_000},
			want:  ansiYellow,
		},
		{
			name:  "below crit",
			agent: AgentSummary{State: StateWorking, LastContextTokens: 199_999},
			want:  ansiYellow,
		},
		{
			name:  "at crit 200k",
			agent: AgentSummary{State: StateWorking, LastContextTokens: 200_000},
			want:  ansiRed,
		},
		{
			name:  "at crit 250k",
			agent: AgentSummary{State: StateWorking, LastContextTokens: 250_000},
			want:  ansiRed,
		},
		{
			name:  "killed ignores crit",
			agent: AgentSummary{State: StateKilled, LastContextTokens: 300_000},
			want:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contextWarningColor(tc.agent); got != tc.want {
				t.Fatalf("contextWarningColor = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsRepoEditPathAndRepoEditsCount(t *testing.T) {
	brainDir := t.TempDir()
	convID := "chief-123"
	convBrain := filepath.Join(brainDir, convID)

	if IsRepoEditPath("", brainDir, convID) {
		t.Fatal("empty path should return false")
	}
	if IsRepoEditPath("   ", brainDir, convID) {
		t.Fatal("whitespace path should return false")
	}
	if IsRepoEditPath(filepath.Join(convBrain, "plan.md"), brainDir, convID) {
		t.Fatal("artefact inside conv brain dir should return false")
	}
	if IsRepoEditPath(convBrain, brainDir, convID) {
		t.Fatal("conv brain dir itself should return false")
	}
	if IsRepoEditPath("/Users/dave/.gemini/antigravity-cli/brain/"+convID+"/scratch/note.md", "/other/brain", convID) {
		t.Fatal("/brain/<convID>/ path should return false even with different brainDir")
	}
	if IsRepoEditPath("/Users/dave/.gemini/antigravity-cli/brain/"+convID, "/other/brain", convID) {
		t.Fatal("/brain/<convID> suffix should return false")
	}
	if !IsRepoEditPath("/Users/dave/repo/internal/dash/render.go", brainDir, convID) {
		t.Fatal("repo file should return true")
	}

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	trPath := filepath.Join(convBrain, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(trPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join([]string{
		`{"type":"USER_INPUT","content":"Coordinate work","created_at":"2026-12-09T09:58:00Z"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T09:58:10Z","status":"DONE","tool_calls":[{"name":"read_file","args":{"Path":"/repo/main.go"}},{"name":"write_file","args":{"Path":"` + filepath.Join(convBrain, "implementation_plan.md") + `"}},{"name":"edit_file","args":{"Path":"/repo/main.go"}},{"name":"write_file","args":{"path":"/repo/new.go"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(trPath, now, now)

	snap := ScanBrain(ScanOptions{BrainDir: brainDir, Now: now})
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}
	if snap.Agents[0].RepoEdits != 2 {
		t.Fatalf("RepoEdits = %d, want 2 (1 edit_file + 1 write_file outside brain dir)", snap.Agents[0].RepoEdits)
	}
}

func TestChiefRepoEditBadgeAnd80ColWidth(t *testing.T) {
	chiefEdited := AgentSummary{
		Name:              "Chief of Staff",
		Role:              "chief",
		State:             StateWorking,
		RepoEdits:         2,
		LastAction:        "edit_file: render.go",
		LastContextTokens: 260_000,
	}
	gotChief := renderAgentAction(chiefEdited, 50)
	if !strings.Contains(gotChief, ansiRed+"[!edit]"+ansiReset) {
		t.Fatalf("expected red [!edit] badge for chief with RepoEdits > 0, got %q", gotChief)
	}
	if !strings.Contains(gotChief, "[ctx 260k]") {
		t.Fatalf("expected [ctx 260k] badge alongside [!edit], got %q", gotChief)
	}

	chiefClean := AgentSummary{
		Name:       "Chief of Staff",
		Role:       "chief",
		State:      StateWaiting,
		RepoEdits:  0,
		LastAction: "waiting",
	}
	if strings.Contains(stripANSI(renderAgentAction(chiefClean, 40)), "[!edit]") {
		t.Fatal("did not expect [!edit] badge when chief RepoEdits == 0")
	}

	workerEdited := AgentSummary{
		Name:          "builder-1",
		Role:          "worker",
		WorkspaceMode: "inherit",
		State:         StateWorking,
		RepoEdits:     5,
		LastAction:    "edit_file: scanner.go",
	}
	gotWorker := renderAgentAction(workerEdited, 40)
	if strings.Contains(stripANSI(gotWorker), "[!edit]") {
		t.Fatal("did not expect [!edit] badge for worker with RepoEdits > 0")
	}
	if !strings.Contains(gotWorker, ansiDim+ansiYellow+"[inherit]"+ansiReset) {
		t.Fatalf("expected [inherit] badge for active inherit worker, got %q", gotWorker)
	}

	snap := Snapshot{
		GeneratedAt: time.Now(),
		SwarmTitle:  "Signal Check",
		Agents:      []AgentSummary{chiefEdited, workerEdited},
	}
	out := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: 80})
	assertAllLinesWithinWidth(t, out, 80)
}

func TestRepoEdits_ScopedToWorkdirAndIgnoresTmp(t *testing.T) {
	brainDir := t.TempDir()
	workdir := t.TempDir()
	convID := "chief-repo-scope"
	convBrain := filepath.Join(brainDir, convID)

	for _, ignored := range []string{
		"/tmp/setup.nu",
		"/private/tmp/setup.nu",
		"/var/folders/xx/yy/T/scratch.txt",
		"/private/var/folders/xx/yy/T/scratch.txt",
		"/Users/dave/.gemini/antigravity-cli/brain/other/plan.md",
		"/Users/dave/other-repo/.claude/settings.json",
		"/Users/dave/other-repo/foo.go",
	} {
		if IsRepoEditPathInWorkdir(ignored, brainDir, convID, workdir) {
			t.Fatalf("expected %q to be ignored for workdir %q", ignored, workdir)
		}
	}
	if IsRepoEditPath("/tmp/setup.nu", brainDir, convID) {
		t.Fatal("expected /tmp/setup.nu to be ignored even when workdir is empty")
	}

	repoFile := filepath.Join(workdir, "foo.go")
	if !IsRepoEditPathInWorkdir(repoFile, brainDir, convID, workdir) {
		t.Fatalf("expected %q to count as repo edit for workdir %q", repoFile, workdir)
	}

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	trPath := filepath.Join(convBrain, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(trPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join([]string{
		`{"type":"USER_INPUT","content":"Set up environment","created_at":"2026-12-09T09:58:00Z"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-09T09:58:10Z","status":"DONE","tool_calls":[{"name":"write_file","args":{"Path":"/tmp/setup.nu"}},{"name":"edit_file","args":{"Path":"/private/tmp/helper.sh"}},{"name":"write_file","args":{"Path":"` + filepath.Join(workdir, "foo.go") + `"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(trPath, now, now)

	snap := ScanBrain(ScanOptions{BrainDir: brainDir, Workdir: workdir, Now: now})
	if len(snap.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap.Agents))
	}
	if snap.Agents[0].RepoEdits != 1 {
		t.Fatalf("RepoEdits = %d, want 1 (only <workdir>/foo.go, ignoring /tmp/setup.nu)", snap.Agents[0].RepoEdits)
	}
}
