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

func testEnvMap(vals map[string]string) func(string) string {
	return func(k string) string {
		return vals[k]
	}
}

func appendBoardMsgAt(t *testing.T, boardsDir, project, from, to, text string, ts time.Time) FleetBoardMessage {
	t.Helper()
	msg, err := appendFleetMessageInDir(boardsDir, project, from, to, text)
	if err != nil {
		t.Fatalf("appendFleetMessageInDir: %v", err)
	}
	if ts.IsZero() {
		return msg
	}
	// Rewrite the last line's timestamp so tests can control progress timing deterministically.
	boardPath := FleetBoardPath(boardsDir, project)
	raw, err := os.ReadFile(boardPath)
	if err != nil {
		t.Fatalf("read board: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	var last FleetBoardMessage
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatalf("unmarshal last board msg: %v", err)
	}
	last.TS = ts.UTC().Format(time.RFC3339)
	updated, err := json.Marshal(last)
	if err != nil {
		t.Fatalf("marshal updated board msg: %v", err)
	}
	lines[len(lines)-1] = string(updated)
	if err := os.WriteFile(boardPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("rewrite board: %v", err)
	}
	return last
}

func setTestCursor(t *testing.T, boardsDir, project, session string, seq int64) {
	t.Helper()
	if err := writeFleetCursor(FleetBoardCursorPath(boardsDir, project, session), seq); err != nil {
		t.Fatalf("writeFleetCursor: %v", err)
	}
}

func runStopHookForTest(t *testing.T, payload string, env map[string]string, deps hookDeps) map[string]string {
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
	runHookWithDeps("stop", strings.NewReader(payload), &out, "/dev/null", testEnvMap(env), deps)
	var resp map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("unmarshal stop hook output %q: %v", out.String(), err)
	}
	return resp
}

func TestPMReportReminder_AgyAndClaudeBackends(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name     string
		backend  string
		expected string
	}{
		{name: "agy", backend: "agy", expected: "continue"},
		{name: "claude", backend: "claude", expected: "block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boardsDir := t.TempDir()
			hooksDir := t.TempDir()
			msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] Implement PR 2", now.Add(-20*time.Minute))
			setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

			resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, map[string]string{
				"FLIGHTDECK_ROLE":    "orchestrator",
				"FLIGHTDECK_PROJECT": "alpha",
				"FLIGHTDECK_SESSION": "FD-Repo",
				"FLIGHTDECK_BACKEND": tc.backend,
			}, hookDeps{
				boardsDir: boardsDir,
				hooksDir:  hooksDir,
				workdir:   t.TempDir(),
				now:       func() time.Time { return now },
			})

			if resp["decision"] != tc.expected {
				t.Fatalf("decision = %q, want %q (resp=%v)", resp["decision"], tc.expected, resp)
			}
			if !strings.Contains(resp["reason"], "dispatch #1") || !strings.Contains(resp["reason"], "FD-PM-alpha") {
				t.Fatalf("unexpected reason: %q", resp["reason"])
			}
		})
	}
}

func TestPMReportReminder_UnreadDispatchDoesNotTrigger(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()

	msg1 := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[status] hello", now.Add(-30*time.Minute))
	_ = appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] unread task", now.Add(-5*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg1.Seq)

	resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_PROJECT": "alpha",
		"FLIGHTDECK_SESSION": "FD-Repo",
	}, hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
	})

	if len(resp) != 0 {
		t.Fatalf("expected empty {} response for unread dispatch, got %v", resp)
	}
}

func TestPMReportReminder_DoneOrBlockedClearsAndNewDispatchTriggers(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, replyTag := range []string{"[done]", "[blocked]"} {
		t.Run(replyTag, func(t *testing.T) {
			boardsDir := t.TempDir()
			hooksDir := t.TempDir()
			d1 := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] first task", now.Add(-30*time.Minute))
			_ = appendBoardMsgAt(t, boardsDir, "alpha", "FD-Repo", "FD-PM-alpha", replyTag+" handled", now.Add(-20*time.Minute))
			setTestCursor(t, boardsDir, "alpha", "FD-Repo", d1.Seq)

			env := map[string]string{
				"FLIGHTDECK_ROLE":    "orchestrator",
				"FLIGHTDECK_PROJECT": "alpha",
				"FLIGHTDECK_SESSION": "FD-Repo",
			}
			deps := hookDeps{
				boardsDir: boardsDir,
				hooksDir:  hooksDir,
				workdir:   t.TempDir(),
				now:       func() time.Time { return now },
			}

			resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
			if len(resp) != 0 {
				t.Fatalf("expected {} after %s reply, got %v", replyTag, resp)
			}

			// New dispatch after the closed one should trigger a reminder for the new seq.
			d2 := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "@all", "[dispatch] second task", now.Add(-5*time.Minute))
			setTestCursor(t, boardsDir, "alpha", "FD-Repo", d2.Seq)

			resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
			if resp["decision"] != "continue" || !strings.Contains(resp["reason"], "dispatch #3") {
				t.Fatalf("expected reminder for new dispatch #3, got %v", resp)
			}
		})
	}
}

func TestPMReportReminder_LoopGuardsAndNonDoneStops(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()
	msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] work", now.Add(-20*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_PROJECT": "alpha",
		"FLIGHTDECK_SESSION": "FD-Repo",
	}
	deps := hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
	}

	payloads := []string{
		`{"terminationReason":"NO_TOOL_CALL","continuationActive":true}`,
		`{"terminationReason":"NO_TOOL_CALL","stop_hook_active":true}`,
		`{"terminationReason":"USER_CANCELED"}`,
		`{"terminationReason":"NO_TOOL_CALL","error":"boom"}`,
	}
	for _, p := range payloads {
		resp := runStopHookForTest(t, p, env, deps)
		if len(resp) != 0 {
			t.Fatalf("payload %s: expected {}, got %v", p, resp)
		}
	}
}

func TestPMReportReminder_ActiveWorkersAndStatusReset(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := base
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()

	msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] build feature", base.Add(-10*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_PROJECT": "alpha",
		"FLIGHTDECK_SESSION": "FD-Repo",
	}
	deps := hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{ActiveWorkers: 1}
		},
	}

	// Within 15m cooldown while workers are active -> suppressed.
	resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected {} while active workers within cooldown, got %v", resp)
	}

	// Outbound [status] at base-2m resets progress clock; advancing now to base+10m (12m since status) still suppresses.
	_ = appendBoardMsgAt(t, boardsDir, "alpha", "FD-Repo", "FD-PM-alpha", "[status] building", base.Add(-2*time.Minute))
	now = base.Add(10 * time.Minute)
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected {} after recent [status] reset, got %v", resp)
	}

	// Advance past 15m since [status] without another status -> reminds even with active workers.
	now = base.Add(14 * time.Minute)
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if resp["decision"] != "continue" {
		t.Fatalf("expected reminder once cooldown elapsed since last [status], got %v", resp)
	}
}

func TestPMReportReminder_CooldownAndZeroOverride(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := base
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()

	msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] task", base.Add(-20*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

	env := map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_PROJECT": "alpha",
		"FLIGHTDECK_SESSION": "FD-Repo",
	}
	deps := hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
	}

	// First reminder fires.
	resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if resp["decision"] != "continue" {
		t.Fatalf("expected initial reminder, got %v", resp)
	}

	// Immediate repeat within 15m cooldown is suppressed.
	now = base.Add(5 * time.Minute)
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if len(resp) != 0 {
		t.Fatalf("expected repeat reminder to be suppressed during cooldown, got %v", resp)
	}

	// After 15m cooldown elapses, reminder fires again.
	now = base.Add(16 * time.Minute)
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if resp["decision"] != "continue" {
		t.Fatalf("expected reminder after cooldown elapsed, got %v", resp)
	}

	// Setting FLIGHTDECK_PM_REPORT_COOLDOWN=0s disables cooldown for immediate repeat.
	env["FLIGHTDECK_PM_REPORT_COOLDOWN"] = "0s"
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
	if resp["decision"] != "continue" {
		t.Fatalf("expected immediate repeat with 0s cooldown, got %v", resp)
	}
}

func TestPMReportReminder_ConfigEnvAndDotEnvPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()
	workdir := t.TempDir()

	msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] task", now.Add(-20*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

	// .flightdeck.env disables reminder via cwd in stdin payload.
	if err := os.WriteFile(filepath.Join(workdir, ".flightdeck.env"), []byte("FLIGHTDECK_PM_REPORT_REMINDER=false\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}
	payloadBytes, _ := json.Marshal(map[string]any{
		"terminationReason": "NO_TOOL_CALL",
		"cwd":               workdir,
	})
	deps := hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		now:       func() time.Time { return now },
	}

	resp := runStopHookForTest(t, string(payloadBytes), map[string]string{
		"FLIGHTDECK_ROLE":    "orchestrator",
		"FLIGHTDECK_PROJECT": "alpha",
		"FLIGHTDECK_SESSION": "FD-Repo",
	}, deps)
	if len(resp) != 0 {
		t.Fatalf("expected {} when .flightdeck.env disables reminder, got %v", resp)
	}

	// Env var overrides .flightdeck.env.
	resp = runStopHookForTest(t, string(payloadBytes), map[string]string{
		"FLIGHTDECK_ROLE":               "orchestrator",
		"FLIGHTDECK_PROJECT":            "alpha",
		"FLIGHTDECK_SESSION":            "FD-Repo",
		"FLIGHTDECK_PM_REPORT_REMINDER": "true",
	}, deps)
	if resp["decision"] != "continue" {
		t.Fatalf("expected env var true to override .flightdeck.env false, got %v", resp)
	}

	// Env var false disables reminder even without .flightdeck.env.
	resp = runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, map[string]string{
		"FLIGHTDECK_ROLE":               "orchestrator",
		"FLIGHTDECK_PROJECT":            "alpha",
		"FLIGHTDECK_SESSION":            "FD-Repo",
		"FLIGHTDECK_PM_REPORT_REMINDER": "false",
	}, hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
	})
	if len(resp) != 0 {
		t.Fatalf("expected {} when env var disables reminder, got %v", resp)
	}
}

func TestPMReportReminder_SkipsPMAndMissingProject(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()
	msg := appendBoardMsgAt(t, boardsDir, "alpha", "FD-PM-alpha", "FD-Repo", "[dispatch] task", now.Add(-20*time.Minute))
	setTestCursor(t, boardsDir, "alpha", "FD-Repo", msg.Seq)

	deps := hookDeps{
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		workdir:   t.TempDir(),
		now:       func() time.Time { return now },
	}

	for _, env := range []map[string]string{
		{
			"FLIGHTDECK_ROLE":    "pm",
			"FLIGHTDECK_PROJECT": "alpha",
			"FLIGHTDECK_SESSION": "FD-PM-alpha",
		},
		{
			"FLIGHTDECK_ROLE":    "orchestrator",
			"FLIGHTDECK_SESSION": "FD-Repo",
		},
	} {
		resp := runStopHookForTest(t, `{"terminationReason":"NO_TOOL_CALL"}`, env, deps)
		if len(resp) != 0 {
			t.Fatalf("expected {} for env %v, got %v", env, resp)
		}
	}
}
