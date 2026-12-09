package flightdeck

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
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

func TestResolveYOLOEnv(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{" yes ", true},
		{"On", true},
		{"0", false},
		{"false", false},
		{"off", false},
		{"", false},
	}
	for _, tc := range cases {
		got := ResolveYOLOEnv(func(k string) string {
			if k == "FLIGHTDECK_YOLO" {
				return tc.val
			}
			return ""
		})
		if got != tc.want {
			t.Errorf("ResolveYOLOEnv(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestValidateMergePolicyYOLO(t *testing.T) {
	if err := ValidateMergePolicyYOLO(MergePolicyCIGreen, false); err != nil {
		t.Fatalf("expected nil when yolo=false, got %v", err)
	}
	if err := ValidateMergePolicyYOLO(MergePolicyAuto, true); err != nil {
		t.Fatalf("expected nil for auto with yolo=true, got %v", err)
	}
	if err := ValidateMergePolicyYOLO("", true); err != nil {
		t.Fatalf("expected nil for empty policy with yolo=true, got %v", err)
	}
	for _, policy := range []MergePolicy{MergePolicyCIGreen, MergePolicyHumanApproval} {
		if err := ValidateMergePolicyYOLO(policy, true); err == nil {
			t.Fatalf("expected error for policy %q with yolo=true", policy)
		}
	}
}

func TestRunUpYOLOMergePolicyConflictFailsFast(t *testing.T) {
	for _, policy := range []MergePolicy{MergePolicyCIGreen, MergePolicyHumanApproval} {
		err := RunUp(UpOptions{
			Backend:     BackendAgy,
			MergePolicy: policy,
			YOLO:        true,
			Workdir:     t.TempDir(),
		})
		if err == nil {
			t.Fatalf("expected RunUp to fail fast for YOLO + %q", policy)
		}
		if !strings.Contains(err.Error(), "cannot combine --yolo") {
			t.Fatalf("unexpected error for YOLO + %q: %v", policy, err)
		}
	}
}

func TestBuildSessionCreateRequestYOLO(t *testing.T) {
	for _, backend := range []Backend{BackendAgy, BackendClaude} {
		req := BuildSessionCreateRequest(
			UpOptions{YOLO: true},
			"FD-Demo",
			"/tmp/work/Demo",
			"flightdeck",
			"cos-model",
			"cto-model",
			"worker-model",
			"/home/dave/.claude/flightdeck-cos.md",
			backend,
			MergePolicyAuto,
		)
		outer := req.InitialWindows[0].Layout.Split
		orch := outer.Before.Block
		if orch.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 in orchEnv, got %v", backend, orch.Options.Env)
		}
		if !containsArg(orch.Options.Command, "--dangerously-skip-permissions") {
			t.Fatalf("%s: expected --dangerously-skip-permissions in orchCmd %v", backend, orch.Options.Command)
		}
		if backend == BackendClaude && !containsArgPair(orch.Options.Command, "--disallowedTools", "Edit,Write,NotebookEdit") {
			t.Fatalf("claude: expected --disallowedTools Edit,Write,NotebookEdit preserved in %v", orch.Options.Command)
		}

		agents := outer.After.Split.Before.Block
		if !containsArg(agents.Options.Command, "--yolo") {
			t.Fatalf("%s: expected --yolo in agentsCmd %v", backend, agents.Options.Command)
		}
		if agents.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 in agents Env, got %v", backend, agents.Options.Env)
		}

		prs := outer.After.Split.After.Split.Before.Block
		if prs.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 in prs Env, got %v", backend, prs.Options.Env)
		}

		tests := outer.After.Split.After.Split.After.Block
		if tests.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 in tests Env, got %v", backend, tests.Options.Env)
		}
	}
}

func TestEnsureCosRulesYOLO(t *testing.T) {
	home := t.TempDir()
	p, err := EnsureCosRules(home)
	if err != nil {
		t.Fatalf("EnsureCosRules: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read cos rules: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"## YOLO Mode (`FLIGHTDECK_YOLO=1`)",
		"Zero escalations",
		"Approved by CTO",
		"git push --force",
		"git reset --hard",
		"Pass verbatim",
		"flightdeck clip --set",
		"flightdeck fleet read --unread --mark-read",
		"flightdeck fleet board",
		"leader `b`",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("cos rules missing %q", want)
		}
	}
}

func TestBuildSessionCreateRequestProjectAndRole(t *testing.T) {
	opts := UpOptions{
		Project: "FlightDeck",
		Role:    "pm",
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
		MergePolicyAuto,
	)

	outer := req.InitialWindows[0].Layout.Split
	orch := outer.Before.Block
	if got := orch.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("orchestrator FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	if got := orch.Options.Env["FLIGHTDECK_ROLE"]; got != "pm" {
		t.Fatalf("orchestrator FLIGHTDECK_ROLE = %q, want pm", got)
	}

	right := outer.After.Split
	agents := right.Before.Block
	if got := agents.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("agents FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	if !containsArgPair(agents.Options.Command, "--project", "FlightDeck") {
		t.Fatalf("agents command missing --project FlightDeck: %v", agents.Options.Command)
	}

	lower := right.After.Split
	prs := lower.Before.Block
	if got := prs.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("prs FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	tests := lower.After.Block
	if got := tests.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("tests FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func containsArgPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

func TestResolveUpSessionEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "orchestrator ignores FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_ROLE":    "orchestrator",
				"FLIGHTDECK_SESSION": "FD-FlightDeck",
			},
			want: "",
		},
		{
			name: "pm ignores FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_ROLE":    "pm",
				"FLIGHTDECK_SESSION": "FD-PM-FlightDeck",
			},
			want: "",
		},
		{
			name: "unset role inherits FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_SESSION": "FD-Custom",
			},
			want: "FD-Custom",
		},
		{
			name: "unset role falls back to BUILDER_SESSION",
			env: map[string]string{
				"BUILDER_SESSION": "FD-Legacy",
			},
			want: "FD-Legacy",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveUpSessionEnv(func(k string) string {
				return tc.env[k]
			})
			if got != tc.want {
				t.Fatalf("ResolveUpSessionEnv() = %q, want %q", got, tc.want)
			}
		})
	}
}
