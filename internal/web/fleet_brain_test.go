package web

import (
	"context"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultAgentScannerUsesDefaultBrainDir(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	ws := t.TempDir()
	brainDir := filepath.Join(tmpHome, ".gemini", "antigravity-cli", "brain")
	now := time.Now().UTC()
	ts := now.Add(-15 * time.Second).Format(time.RFC3339)

	writeConv := func(convID string, lines []string) {
		t.Helper()
		dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript.jsonl")
		data := ""
		for _, l := range lines {
			data += l + "\n"
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	wsJSON, err := json.Marshal(ws + "/main.go")
	if err != nil {
		t.Fatal(err)
	}
	argPath, err := json.Marshal(string(wsJSON))
	if err != nil {
		t.Fatal(err)
	}

	writeConv("coord-111111", []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + ts + `","content":"Coordinate"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-pro-orchestrator-neon","tool_calls":[{"name":"swarm","args":{"action":"\"add\"","name":"\"cto\"","brief":"\"Lead\""}},{"name":"read_file","args":{"Path":` + string(argPath) + `}}]}`,
	})
	writeConv("cto-222222", []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + ts + `","content":"@cto Lead"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":` + string(argPath) + `}}]}`,
	})

	agents := DefaultAgentScanner{}.ScanAgents(context.Background(), fleet.FleetSession{
		Host:      "local",
		Session:   "BS-test",
		Workspace: ws,
		Role:      "orchestrator",
	})
	if len(agents) == 0 {
		t.Fatal("DefaultAgentScanner.ScanAgents returned 0 agents; expected BrainDir transcripts to be scanned")
	}

	foundCTO := false
	for _, a := range agents {
		if a.Name == "cto" {
			foundCTO = true
			if a.RoleBadge.ShortBadge != "[CTO]" {
				t.Errorf("cto RoleBadge.ShortBadge = %q, want [CTO]", a.RoleBadge.ShortBadge)
			}
		}
	}
	if !foundCTO {
		t.Errorf("expected cto agent in %+v", agents)
	}
}
