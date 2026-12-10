package flightdeck

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

func TestNextCTORosterName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "cto", want: "cto-2"},
		{in: "CTO", want: "cto-2"},
		{in: "cto-2", want: "cto-3"},
		{in: "cto-9", want: "cto-10"},
		{in: "cto-10", want: "cto-11"},
		{in: "", want: "cto-2"},
		{in: "unknown", want: "cto-2"},
		{in: "cto-abc", want: "cto-2"},
		{in: "cto-0", want: "cto-2"},
	}
	for _, tc := range cases {
		if got := NextCTORosterName(tc.in); got != tc.want {
			t.Errorf("NextCTORosterName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCTORotationHook_WarnAndMandatoryAndDedupe(t *testing.T) {
	hooksDir := t.TempDir()
	brainDir := t.TempDir()

	var currentAgents []dash.AgentSummary
	deps := ctoRotationDeps{
		brainDir: brainDir,
		workdir:  "/repo/demo",
		hooksDir: hooksDir,
		scanBrain: func(opts dash.ScanOptions) dash.Snapshot {
			if opts.Session != "FD-Demo" || !opts.StrictSession || opts.Role != "orchestrator" {
				t.Fatalf("unexpected ScanOptions: %+v", opts)
			}
			return dash.Snapshot{Agents: currentAgents}
		},
	}

	env := func(k string) string {
		switch k {
		case "FLIGHTDECK_ROLE":
			return "orchestrator"
		case "FLIGHTDECK_SESSION":
			return "FD-Demo"
		}
		return ""
	}

	// 1. Below warning threshold -> no message.
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateWorking, LastContextTokens: 149_000},
	}
	if msg := checkCTORotationHookMessageWithDeps(env, deps); msg != "" {
		t.Fatalf("expected empty below warn threshold, got %q", msg)
	}

	// 2. At 150k warn threshold -> fires warning once.
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateWorking, LastContextTokens: 150_000},
	}
	warnMsg := checkCTORotationHookMessageWithDeps(env, deps)
	wantWarn := "CTO CONTEXT WARNING: cto is at 150k tokens — plan rotation to cto-2 at the next milestone/epic boundary."
	if warnMsg != wantWarn {
		t.Fatalf("warnMsg = %q, want %q", warnMsg, wantWarn)
	}

	// 3. Repeated check at 160k -> deduped (still warn level).
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateWorking, LastContextTokens: 160_000},
	}
	if msg := checkCTORotationHookMessageWithDeps(env, deps); msg != "" {
		t.Fatalf("expected deduped warn, got %q", msg)
	}

	// 4. Escalates to mandatory at >=200k -> fires mandatory once.
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: 205_000},
	}
	mandMsg := checkCTORotationHookMessageWithDeps(env, deps)
	wantMand := "MANDATORY CTO ROTATION: cto has reached 205k context tokens (>=200k limit). Do NOT assign new work to cto. Once any in-flight builder/PR completes (or immediately if waiting), run swarm kill cto and swarm add cto-2 with a concise handover brief."
	if mandMsg != wantMand {
		t.Fatalf("mandMsg = %q, want %q", mandMsg, wantMand)
	}

	// 5. Repeated check at 210k -> deduped.
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: 210_000},
	}
	if msg := checkCTORotationHookMessageWithDeps(env, deps); msg != "" {
		t.Fatalf("expected deduped mandatory, got %q", msg)
	}

	// 6. Once cto is killed and cto-2 crosses threshold, fires fresh for cto-2 -> cto-3.
	currentAgents = []dash.AgentSummary{
		{Name: "cto", Role: "cto", State: dash.StateKilled, LastContextTokens: 210_000},
		{Name: "cto-2", Role: "cto", State: dash.StateWorking, LastContextTokens: 155_000},
	}
	warnMsg2 := checkCTORotationHookMessageWithDeps(env, deps)
	wantWarn2 := "CTO CONTEXT WARNING: cto-2 is at 155k tokens — plan rotation to cto-3 at the next milestone/epic boundary."
	if warnMsg2 != wantWarn2 {
		t.Fatalf("warnMsg2 = %q, want %q", warnMsg2, wantWarn2)
	}
}

func TestCTORotationHook_CombinedWithFleetUnreadAndPMExclusion(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if _, err := AppendFleetMessage("Alpha", "FD-PM-Alpha", "FD-Alpha", "Dispatch issue #7"); err != nil {
		t.Fatalf("AppendFleetMessage: %v", err)
	}

	deps := ctoRotationDeps{
		brainDir: t.TempDir(),
		workdir:  "/repo/alpha",
		hooksDir: t.TempDir(),
		scanBrain: func(opts dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "cto", Role: "cto", State: dash.StateWorking, LastContextTokens: 200_000},
				},
			}
		},
	}

	orchEnv := func(k string) string {
		switch k {
		case "FLIGHTDECK_ROLE":
			return "orchestrator"
		case "FLIGHTDECK_SESSION":
			return "FD-Alpha"
		case "FLIGHTDECK_PROJECT":
			return "Alpha"
		case "FLIGHTDECK_NATIVE_OSC7501":
			return "1"
		case "XDG_STATE_HOME":
			return ""
		}
		return ""
	}
	// Use os.Getenv for XDG_STATE_HOME so AppendFleetMessage and Hook share the same dir.
	t.Setenv("FLIGHTDECK_ROLE", "orchestrator")
	t.Setenv("FLIGHTDECK_SESSION", "FD-Alpha")
	t.Setenv("FLIGHTDECK_PROJECT", "Alpha")
	t.Setenv("FLIGHTDECK_NATIVE_OSC7501", "1")
	_ = orchEnv

	var out bytes.Buffer
	runHookWithDeps("working", strings.NewReader("{}"), &out, "/dev/null", nil, deps)
	var resp struct {
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal working hook output %q: %v", out.String(), err)
	}
	if !strings.Contains(resp.SystemMessage, "Dispatch issue #7") {
		t.Errorf("expected fleet unread message in systemMessage, got %q", resp.SystemMessage)
	}
	if !strings.Contains(resp.SystemMessage, "MANDATORY CTO ROTATION: cto has reached 200k context tokens") {
		t.Errorf("expected mandatory CTO rotation in systemMessage, got %q", resp.SystemMessage)
	}

	// PM role must NOT trigger CTO rotation hook even if a CTO exists.
	pmEnv := func(k string) string {
		switch k {
		case "FLIGHTDECK_ROLE":
			return "pm"
		case "FLIGHTDECK_SESSION":
			return "FD-PM-Alpha"
		}
		return ""
	}
	if msg := checkCTORotationHookMessageWithDeps(pmEnv, deps); msg != "" {
		t.Fatalf("PM role must not emit CTO rotation notice, got %q", msg)
	}
}

func TestCTORotationHook_FailOpenWhenNoSwarm(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLIGHTDECK_ROLE", "orchestrator")
	t.Setenv("FLIGHTDECK_SESSION", "FD-NoSwarm")
	t.Setenv("FLIGHTDECK_NATIVE_OSC7501", "1")

	var out bytes.Buffer
	runHookWithDeps("working", strings.NewReader("{}"), &out, "/dev/null", nil, ctoRotationDeps{
		brainDir: t.TempDir(),
		workdir:  t.TempDir(),
		hooksDir: t.TempDir(),
	})
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {} when no swarm exists, got %q", out.String())
	}
}
