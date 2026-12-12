package hook

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
)

func TestCoSHandoverHook_ThresholdCooldownAndCapsule(t *testing.T) {
	t.Parallel()
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	workdir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Seed MQ state in .bsq/mq/queue.json to verify capsule reads it.
	mqDir := filepath.Join(workdir, ".bsq", "mq")
	if err := os.MkdirAll(mqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := gate.MQStore{
		Items: []gate.MQItem{
			{PRNumber: 105, Branch: "feat/105", State: gate.MQStateQueued},
			{PRNumber: 104, Branch: "feat/104", State: gate.MQStateQueued, NeedsHumanAppr: true},
		},
	}
	if err := gate.SaveMQStore(workdir, store); err != nil {
		t.Fatal(err)
	}

	var cosCtx int64 = 120_000
	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   workdir,
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "coordinator", Role: "chief", State: dash.StateWorking, LastContextTokens: cosCtx},
					{Name: "cto-2", Role: "cto", State: dash.StateWaiting, LastContextTokens: 45_000},
					{Name: "builder-106", Role: "worker", State: dash.StateBlocked, LastContextTokens: 30_000},
				},
			}
		},
	}

	env := map[string]string{
		"BSQ_ROLE":    "orchestrator",
		"BSQ_SESSION": "FD-FlightDeck",
	}

	// 1. Below default 180k threshold -> silent.
	resp := runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	if resp["systemMessage"] != "" {
		t.Fatalf("expected silent below threshold, got %q", resp["systemMessage"])
	}

	// 2. Non-CoS role above threshold -> unaffected.
	cosCtx = 195_000
	pmEnv := map[string]string{
		"BSQ_ROLE":    "pm",
		"BSQ_SESSION": "FD-PM-Test",
	}
	resp = runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, pmEnv, deps)
	if resp["systemMessage"] != "" {
		t.Fatalf("expected non-CoS role silent, got %q", resp["systemMessage"])
	}

	// 3. CoS above threshold -> emits bounded handover capsule.
	resp = runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	msg := resp["systemMessage"]
	if msg == "" {
		t.Fatal("expected CoS handover capsule above threshold")
	}
	if len(msg) > cosHandoverMaxChars {
		t.Fatalf("handover capsule length %d exceeds cap %d", len(msg), cosHandoverMaxChars)
	}
	for _, want := range []string{
		"COS CONTEXT HANDOVER BOUNDARY",
		"FD-FlightDeck",
		"195k",
		"180k",
		"cto-2",
		"builder-106",
		"Merge Queue:",
		"#105(QUEUED)",
		"#104(QUEUED)",
		"/compact",
		"bsq reset orchestrator",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("handover capsule missing %q:\n%s", want, msg)
		}
	}

	// 4. Cooldown honoured within 15m -> silent.
	now = now.Add(5 * time.Minute)
	resp = runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	if resp["systemMessage"] != "" {
		t.Fatalf("expected cooldown suppression, got %q", resp["systemMessage"])
	}

	// 5. After cooldown -> fires again.
	now = now.Add(11 * time.Minute)
	resp = runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	if !strings.Contains(resp["systemMessage"], "COS CONTEXT HANDOVER BOUNDARY") {
		t.Fatalf("expected handover capsule after cooldown, got %q", resp["systemMessage"])
	}
}

func TestCoSHandoverHook_DualReadPrecedenceAndTruncation(t *testing.T) {
	t.Parallel()
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, ".flightdeck.env"), []byte("BSQ_COS_WARN_CTX=100000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, ".bsq.env"), []byte("BSQ_COS_WARN_CTX=110000\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build a large snapshot to verify the 6000-char hard cap.
	agents := []dash.AgentSummary{
		{Name: "coordinator", Role: "chief", State: dash.StateWorking, LastContextTokens: 130_000},
	}
	for i := 0; i < 250; i++ {
		agents = append(agents, dash.AgentSummary{
			Name:              fmt.Sprintf("builder-very-long-worker-name-%03d", i),
			Role:              "worker",
			State:             dash.StateWorking,
			LastContextTokens: 25_000,
		})
	}

	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   workdir,
		now:       func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
		scanBrain: func(dash.ScanOptions) dash.Snapshot { return dash.Snapshot{Agents: agents} },
	}

	// BSQ_COS_WARN_CTX=140000 overrides .bsq.env=110000 -> 130k is below 140k -> silent.
	env := map[string]string{
		"BSQ_ROLE":         "orchestrator",
		"BSQ_SESSION":      "FD-Precedence",
		"BSQ_COS_WARN_CTX": "140000",
	}
	resp := runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	if resp["systemMessage"] != "" {
		t.Fatalf("expected BSQ_COS_WARN_CTX=140000 to suppress 130k, got %q", resp["systemMessage"])
	}

	// BSQ_COS_WARN_CTX=120000 -> 130k >= 120k -> fires and truncates cleanly <= 6000 chars.
	env["BSQ_COS_WARN_CTX"] = "120000"
	resp = runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, env, deps)
	msg := resp["systemMessage"]
	if msg == "" {
		t.Fatal("expected handover capsule when BSQ_COS_WARN_CTX=120000")
	}
	if len(msg) > cosHandoverMaxChars {
		t.Fatalf("expected truncated capsule <= %d chars, got %d", cosHandoverMaxChars, len(msg))
	}
	if !strings.HasSuffix(msg, "... [truncated]") {
		t.Fatalf("expected clean truncation suffix, got tail %q", msg[len(msg)-40:])
	}
}
