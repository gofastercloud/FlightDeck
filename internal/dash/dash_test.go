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
