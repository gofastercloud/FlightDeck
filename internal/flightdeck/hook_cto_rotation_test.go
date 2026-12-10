package flightdeck

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
)

func runWorkingHookForTest(t *testing.T, payload string, env map[string]string, deps hookDeps) map[string]string {
	t.Helper()
	if _, ok := env["FLIGHTDECK_NATIVE_OSC7501"]; !ok {
		env["FLIGHTDECK_NATIVE_OSC7501"] = "1"
	}
	if deps.brainDir == "" {
		deps.brainDir = t.TempDir()
	}
	if deps.claudeDir == "" {
		deps.claudeDir = t.TempDir()
	}
	var out bytes.Buffer
	runHookWithDeps("working", strings.NewReader(payload), &out, "/dev/null", testEnvMap(env), deps)
	var resp map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("unmarshal working hook output %q: %v", out.String(), err)
	}
	return resp
}

func runSessionStartHookForTest(t *testing.T, payload string, env map[string]string, deps hookDeps) string {
	t.Helper()
	if _, ok := env["FLIGHTDECK_NATIVE_OSC7501"]; !ok {
		env["FLIGHTDECK_NATIVE_OSC7501"] = "1"
	}
	if deps.brainDir == "" {
		deps.brainDir = t.TempDir()
	}
	if deps.claudeDir == "" {
		deps.claudeDir = t.TempDir()
	}
	var out bytes.Buffer
	runHookWithDeps("session-start", strings.NewReader(payload), &out, "/dev/null", testEnvMap(env), deps)
	var resp struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("unmarshal session-start output %q: %v", out.String(), err)
	}
	if len(resp.InjectSteps) == 0 {
		t.Fatalf("expected injectSteps in session-start output, got %q", out.String())
	}
	return resp.InjectSteps[0].SystemMessage.SystemMessage
}

func TestNextCTORosterName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "cto", want: "cto-2"},
		{in: "CTO", want: "cto-2"},
		{in: "cto-2", want: "cto-3"},
		{in: "cto-10", want: "cto-11"},
		{in: "", want: "cto-2"},
		{in: "builder", want: "cto-2"},
		{in: "cto-abc", want: "cto-2"},
	}
	for _, tc := range cases {
		if got := NextCTORosterName(tc.in); got != tc.want {
			t.Errorf("NextCTORosterName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCTORotationWorkingHook_ThresholdsAndDedupe(t *testing.T) {
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	var ctoCtx int64 = 90_000

	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   t.TempDir(),
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: ctoCtx},
				},
			}
		},
	}
	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_SESSION": "FD-Test",
	}

	// Below warn threshold -> {}
	resp := runWorkingHookForTest(t, `{}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected empty response below warn threshold, got %+v", resp)
	}

	// At warn threshold (150k) -> CTO CONTEXT WARNING once, deduped on repeat
	ctoCtx = 150_000
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	if !strings.Contains(resp["systemMessage"], "CTO CONTEXT WARNING") || !strings.Contains(resp["systemMessage"], "cto-2") {
		t.Fatalf("expected CTO CONTEXT WARNING for cto-2, got %q", resp["systemMessage"])
	}
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected deduped empty response on repeat warn, got %+v", resp)
	}

	// At rotate threshold (200k) -> MANDATORY CTO ROTATION fires even after warn already fired
	ctoCtx = 200_000
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	if !strings.Contains(resp["systemMessage"], "MANDATORY CTO ROTATION") || !strings.Contains(resp["systemMessage"], "swarm kill cto") || !strings.Contains(resp["systemMessage"], "swarm add cto-2") {
		t.Fatalf("expected MANDATORY CTO ROTATION, got %q", resp["systemMessage"])
	}
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected deduped empty response on repeat mandatory, got %+v", resp)
	}
}

func TestCTORotationWorkingHook_EpicBoundaryDispatch(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	var ctoCtx int64 = 160_000

	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: ctoCtx},
				},
			}
		},
	}
	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_SESSION": "FD-Test",
		"FLIGHTDECK_PROJECT": "Proj",
	}

	// Fire normal cto:warn first during previous epic.
	resp := runWorkingHookForTest(t, `{}`, env, deps)
	if !strings.Contains(resp["systemMessage"], "CTO CONTEXT WARNING") {
		t.Fatalf("expected initial CTO CONTEXT WARNING, got %q", resp["systemMessage"])
	}

	// Non-dispatch [status] message must NOT re-trigger already-fired cto:warn.
	appendBoardMsgAt(t, boardsDir, "Proj", "FD-PM-Proj", "FD-Test", "[status] checking in", now)
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	if !strings.Contains(resp["systemMessage"], "[status] checking in") {
		t.Fatalf("expected unread status message, got %q", resp["systemMessage"])
	}
	if strings.Contains(resp["systemMessage"], "ROTATION") || strings.Contains(resp["systemMessage"], "WARNING") {
		t.Fatalf("non-dispatch message should not re-trigger CTO warning, got %q", resp["systemMessage"])
	}

	// Incoming PM [dispatch] at 160k (>= warnThreshold) MUST trigger EPIC BOUNDARY proactive rotation
	// alongside the unread Fleet Board message, even though cto:warn already fired!
	appendBoardMsgAt(t, boardsDir, "Proj", "FD-PM-Proj", "FD-Test", "[dispatch] Issue #42: next epic", now.Add(time.Minute))
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	msg := resp["systemMessage"]
	if !strings.Contains(msg, "[dispatch] Issue #42") {
		t.Fatalf("expected Fleet Board dispatch in systemMessage, got %q", msg)
	}
	if !strings.Contains(msg, "EPIC BOUNDARY — PROACTIVE CTO ROTATION RECOMMENDED") ||
		!strings.Contains(msg, "swarm kill cto") ||
		!strings.Contains(msg, "swarm add cto-2") {
		t.Fatalf("expected EPIC BOUNDARY proactive rotation prompt, got %q", msg)
	}

	// Incoming PM [dispatch] at 210k (>= rotateThreshold) triggers EPIC BOUNDARY mandatory rotation.
	ctoCtx = 210_000
	appendBoardMsgAt(t, boardsDir, "Proj", "FD-PM-Proj", "FD-Test", "[dispatch] Issue #43: urgent epic", now.Add(2*time.Minute))
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	msg = resp["systemMessage"]
	if !strings.Contains(msg, "[dispatch] Issue #43") || !strings.Contains(msg, "EPIC BOUNDARY — MANDATORY CTO ROTATION") {
		t.Fatalf("expected EPIC BOUNDARY mandatory rotation prompt, got %q", msg)
	}

	// Incoming PM [dispatch] below warnThreshold (90k) emits ONLY the Fleet Board message.
	ctoCtx = 90_000
	appendBoardMsgAt(t, boardsDir, "Proj", "FD-PM-Proj", "FD-Test", "[dispatch] Issue #44: small epic", now.Add(3*time.Minute))
	resp = runWorkingHookForTest(t, `{}`, env, deps)
	msg = resp["systemMessage"]
	if !strings.Contains(msg, "[dispatch] Issue #44") {
		t.Fatalf("expected Fleet Board dispatch in systemMessage, got %q", msg)
	}
	if strings.Contains(msg, "ROTATION") || strings.Contains(msg, "WARNING") {
		t.Fatalf("below warnThreshold should not emit rotation prompt, got %q", msg)
	}
}

func TestCTORotation_FlightdeckEnvAndEnvPrecedence(t *testing.T) {
	repoDir := t.TempDir()
	envFile := filepath.Join(repoDir, ".flightdeck.env")
	if err := os.WriteFile(envFile, []byte("FLIGHTDECK_CTO_WARN_CTX=100000\nFLIGHTDECK_CTO_ROTATE_CTX=140000\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}

	payloadBytes, _ := json.Marshal(map[string]string{"cwd": repoDir})
	payload := string(payloadBytes)

	var ctoCtx int64 = 110_000
	deps := hookDeps{
		hooksDir:  t.TempDir(),
		boardsDir: t.TempDir(),
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "cto-2", Role: "cto", State: dash.StateWorking, LastContextTokens: ctoCtx},
				},
			}
		},
	}
	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_SESSION": "FD-Test",
	}

	// .flightdeck.env lowers warn threshold to 100k -> 110k triggers warning for cto-2 -> cto-3.
	resp := runWorkingHookForTest(t, payload, env, deps)
	if !strings.Contains(resp["systemMessage"], "CTO CONTEXT WARNING") || !strings.Contains(resp["systemMessage"], "cto-3") {
		t.Fatalf("expected .flightdeck.env warn threshold to trigger at 110k, got %q", resp["systemMessage"])
	}

	// .flightdeck.env lowers rotate threshold to 140k -> 145k triggers mandatory rotation.
	ctoCtx = 145_000
	resp = runWorkingHookForTest(t, payload, env, deps)
	if !strings.Contains(resp["systemMessage"], "MANDATORY CTO ROTATION") {
		t.Fatalf("expected .flightdeck.env rotate threshold to trigger at 145k, got %q", resp["systemMessage"])
	}

	// Env vars override .flightdeck.env (raise thresholds back above 145k -> no prompt).
	deps.hooksDir = t.TempDir()
	env["FLIGHTDECK_CTO_WARN_CTX"] = "160000"
	env["FLIGHTDECK_CTO_ROTATE_CTX"] = "220000"
	resp = runWorkingHookForTest(t, payload, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected env var override to suppress prompt at 145k, got %+v", resp)
	}
}

func TestCTORotation_SessionStartHook(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	appendBoardMsgAt(t, boardsDir, "Proj", "FD-PM-Proj", "FD-Test", "[dispatch] Issue #99: start epic", now)

	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "cto", Role: "cto", State: dash.StateWaiting, MaxContextTokens: 165_000},
				},
			}
		},
	}
	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_SESSION": "FD-Test",
		"FLIGHTDECK_PROJECT": "Proj",
	}

	msg := runSessionStartHookForTest(t, `{}`, env, deps)
	if !strings.Contains(msg, "[dispatch] Issue #99") {
		t.Fatalf("expected unread dispatch in session-start injectSteps, got %q", msg)
	}
	if !strings.Contains(msg, "EPIC BOUNDARY — PROACTIVE CTO ROTATION RECOMMENDED") {
		t.Fatalf("expected epic-boundary rotation notice in session-start injectSteps, got %q", msg)
	}
}

func TestCTORotation_IgnoresKilledAndChiefAndSupportsClaudeBackend(t *testing.T) {
	claudeCalled := false
	deps := hookDeps{
		hooksDir:  t.TempDir(),
		boardsDir: t.TempDir(),
		workdir:   t.TempDir(),
		scanClaude: func(dash.ClaudeScanOptions) dash.Snapshot {
			claudeCalled = true
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "Chief of Staff", Role: "chief", State: dash.StateWorking, LastContextTokens: 300_000},
					{Name: "FD-PM-Proj", Role: "pm", State: dash.StateWorking, LastContextTokens: 300_000},
					{Name: "cto", Role: "cto", State: dash.StateKilled, LastContextTokens: 300_000},
					{Name: "cto-2", Role: "cto", State: dash.StateWaiting, LastContextTokens: 175_000},
				},
			}
		},
	}
	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_SESSION": "FD-Test",
		"FLIGHTDECK_BACKEND": "claude",
	}

	resp := runWorkingHookForTest(t, `{}`, env, deps)
	if !claudeCalled {
		t.Fatal("expected scanClaude to be called when FLIGHTDECK_BACKEND=claude")
	}
	if !strings.Contains(resp["systemMessage"], "cto-2") || !strings.Contains(resp["systemMessage"], "cto-3") {
		t.Fatalf("expected warning for live cto-2 -> cto-3 (ignoring killed/chief/pm), got %q", resp["systemMessage"])
	}
}
