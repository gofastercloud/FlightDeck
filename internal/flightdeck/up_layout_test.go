package flightdeck

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestBuildSessionCreateRequestAgy(t *testing.T) {
	opts := UpOptions{
		Repos:      []string{"owner/repo1", "owner/repo2"},
		TestCmd:    "go test -race ./...",
		BlinktAddr: "http://127.0.0.1:8080",
	}

	req := BuildSessionCreateRequest(
		opts,
		"FD-FlightDeck",
		"/tmp/work/FlightDeck",
		"/usr/local/bin/flightdeck",
		"Gemini 4 Neon (Medium)",
		"gemini-4-neon-high",
		"gemini-4-hydrogen-medium",
		"",
		BackendAgy,
		MergePolicyCIGreen,
	)

	if req.Label != "FD-FlightDeck" {
		t.Fatalf("expected session label FD-FlightDeck, got %q", req.Label)
	}
	if len(req.InitialWindows) != 1 {
		t.Fatalf("expected 1 initial window, got %d", len(req.InitialWindows))
	}
	win := req.InitialWindows[0]
	if win.WindowLabel != "FD-FlightDeck" {
		t.Fatalf("expected window_label FD-FlightDeck, got %q", win.WindowLabel)
	}

	// Outer split: 45/55 horizontal (orchestrator | right column).
	outer := win.Layout.Split
	if outer == nil || outer.Direction != "horizontal" || outer.Ratio != 0.45 {
		t.Fatalf("unexpected outer split: %+v", outer)
	}
	orch := outer.Before.Block
	if orch == nil || orch.Label != "orchestrator" || orch.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected orchestrator block: %+v", orch)
	}
	if orch.Options.Cwd != "/tmp/work/FlightDeck" {
		t.Fatalf("unexpected orchestrator cwd: %q", orch.Options.Cwd)
	}
	wantOrchCmd := []string{"agy", "--model", "Gemini 4 Neon (Medium)"}
	if !reflect.DeepEqual(orch.Options.Command, wantOrchCmd) {
		t.Fatalf("unexpected orchestrator command: got %v, want %v", orch.Options.Command, wantOrchCmd)
	}
	wantOrchEnv := map[string]string{
		"FLIGHTDECK_BACKEND":      "agy",
		"FLIGHTDECK_SESSION":      "FD-FlightDeck",
		"FLIGHTDECK_ROLE":         "orchestrator",
		"FLIGHTDECK_MERGE_POLICY": "ci-green",
		"FLIGHTDECK_COS_MODEL":    "Gemini 4 Neon (Medium)",
		"FLIGHTDECK_CTO_MODEL":    "gemini-4-neon-high",
		"FLIGHTDECK_WORKER_MODEL": "gemini-4-hydrogen-medium",
		"BLINKT_ADDR":             "http://127.0.0.1:8080",
	}
	if !reflect.DeepEqual(orch.Options.Env, wantOrchEnv) {
		t.Fatalf("unexpected orchestrator env:\ngot:  %v\nwant: %v", orch.Options.Env, wantOrchEnv)
	}

	// Right split: 50/50 vertical (agents | lower-right).
	right := outer.After.Split
	if right == nil || right.Direction != "vertical" || right.Ratio != 0.5 {
		t.Fatalf("unexpected right split: %+v", right)
	}
	agents := right.Before.Block
	if agents == nil || agents.Label != "agents" || agents.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected agents block: %+v", agents)
	}
	wantAgentsCmd := []string{
		"/usr/local/bin/flightdeck", "dash",
		"--session", "FD-FlightDeck",
		"--backend", "agy",
		"--since-now",
		"--blinkt",
		"--blinkt-addr", "http://127.0.0.1:8080",
	}
	if !reflect.DeepEqual(agents.Options.Command, wantAgentsCmd) {
		t.Fatalf("unexpected agents command: got %v, want %v", agents.Options.Command, wantAgentsCmd)
	}

	// Lower-right split: 50/50 vertical (prs | tests).
	lower := right.After.Split
	if lower == nil || lower.Direction != "vertical" || lower.Ratio != 0.5 {
		t.Fatalf("unexpected lower-right split: %+v", lower)
	}
	prs := lower.Before.Block
	if prs == nil || prs.Label != "prs" || prs.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected prs block: %+v", prs)
	}
	wantPRsCmd := []string{"/usr/local/bin/flightdeck", "prs", "--repo", "owner/repo1", "--repo", "owner/repo2"}
	if !reflect.DeepEqual(prs.Options.Command, wantPRsCmd) {
		t.Fatalf("unexpected prs command: got %v, want %v", prs.Options.Command, wantPRsCmd)
	}

	tests := lower.After.Block
	if tests == nil || tests.Label != "tests" || tests.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected tests block: %+v", tests)
	}
	wantTestsCmd := []string{"/usr/local/bin/flightdeck", "tests", "--workdir", "/tmp/work/FlightDeck", "--cmd", "go test -race ./..."}
	if !reflect.DeepEqual(tests.Options.Command, wantTestsCmd) {
		t.Fatalf("unexpected tests command: got %v, want %v", tests.Options.Command, wantTestsCmd)
	}
	wantTestsEnv := map[string]string{"FLIGHTDECK_TEST_CMD": "go test -race ./..."}
	if !reflect.DeepEqual(tests.Options.Env, wantTestsEnv) {
		t.Fatalf("unexpected tests env: got %v, want %v", tests.Options.Env, wantTestsEnv)
	}

	// Verify JSON round-trip produces valid JSON with expected keys.
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded["label"] != "FD-FlightDeck" {
		t.Fatalf("expected JSON label FD-FlightDeck, got %v", decoded["label"])
	}
}

func TestBuildSessionCreateRequestClaudeDefaults(t *testing.T) {
	req := BuildSessionCreateRequest(
		UpOptions{},
		"FD-Demo",
		"/tmp/work/Demo",
		"flightdeck",
		"sonnet",
		"opus",
		"sonnet",
		"/home/dave/.claude/flightdeck-cos.md",
		BackendClaude,
		"",
	)

	outer := req.InitialWindows[0].Layout.Split
	orch := outer.Before.Block
	if orch.Options.Env["FLIGHTDECK_BACKEND"] != "claude" {
		t.Fatalf("expected claude backend env, got %q", orch.Options.Env["FLIGHTDECK_BACKEND"])
	}
	if orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] != "1" {
		t.Fatalf("expected CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1, got %q", orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"])
	}
	if orch.Options.Env["FLIGHTDECK_MERGE_POLICY"] != "auto" {
		t.Fatalf("expected default merge policy auto, got %q", orch.Options.Env["FLIGHTDECK_MERGE_POLICY"])
	}
	if _, hasBlinkt := orch.Options.Env["BLINKT_ADDR"]; hasBlinkt {
		t.Fatalf("did not expect BLINKT_ADDR when BlinktAddr is empty")
	}
	wantCmd := BuildClaudeLaunchArgs("sonnet", "/home/dave/.claude/flightdeck-cos.md")
	if !reflect.DeepEqual(orch.Options.Command, wantCmd) {
		t.Fatalf("unexpected claude command: got %v, want %v", orch.Options.Command, wantCmd)
	}

	agents := outer.After.Split.Before.Block
	wantAgents := []string{"flightdeck", "dash", "--session", "FD-Demo", "--backend", "claude", "--since-now", "--blinkt"}
	if !reflect.DeepEqual(agents.Options.Command, wantAgents) {
		t.Fatalf("unexpected agents command: got %v, want %v", agents.Options.Command, wantAgents)
	}

	tests := outer.After.Split.After.Split.After.Block
	if len(tests.Options.Env) != 0 {
		t.Fatalf("expected empty tests env when TestCmd is unset, got %v", tests.Options.Env)
	}
}
