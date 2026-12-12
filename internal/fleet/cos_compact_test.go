package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

type fakeCoSCompactRunner struct {
	captureOut string
	captureErr error
	sendErr    error
	sent       []struct {
		host, session, block, msg string
	}
}

func (f *fakeCoSCompactRunner) ListHosts() ([]string, error) { return []string{"local"}, nil }
func (f *fakeCoSCompactRunner) ListSessions(string) ([]bsq.RexSessionInfo, error) {
	return nil, nil
}
func (f *fakeCoSCompactRunner) SessionView(string, string) (bsq.RexViewResponse, error) {
	return bsq.RexViewResponse{}, nil
}
func (f *fakeCoSCompactRunner) BlockMethod(string, string, string, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeCoSCompactRunner) CapturePane(string, string, string) (string, error) {
	return f.captureOut, f.captureErr
}
func (f *fakeCoSCompactRunner) FetchRemoteMeta(string) (map[string]bsq.SessionMeta, error) {
	return nil, nil
}
func (f *fakeCoSCompactRunner) SendToBlock(host, session, blockLabel, message string) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, struct {
		host, session, block, msg string
	}{host, session, blockLabel, message})
	return nil
}

func TestFleetSessionJSON_CoSContextFields(t *testing.T) {
	t.Parallel()
	s := FleetSession{
		Host:             "local",
		Session:          "BS-app",
		Role:             "chief",
		State:            "idle",
		CoSContextTokens: 195_000,
		CoSWarnCtx:       180_000,
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if decoded["cos_context_tokens"] != float64(195_000) {
		t.Fatalf("cos_context_tokens = %v, want 195000", decoded["cos_context_tokens"])
	}
	if decoded["cos_warn_ctx"] != float64(180_000) {
		t.Fatalf("cos_warn_ctx = %v, want 180000", decoded["cos_warn_ctx"])
	}
}

func TestRenderFleetDash_CoSContextFill(t *testing.T) {
	t.Parallel()
	report := FleetReport{
		Project: "proj",
		Sessions: []FleetSession{
			{
				Host:             "local",
				Session:          "BS-alpha",
				Role:             "chief",
				State:            "idle",
				CoSContextTokens: 195_000,
				CoSWarnCtx:       180_000,
			},
			{
				Host:             "local",
				Session:          "BS-beta",
				Role:             "chief",
				State:            "working",
				CoSContextTokens: 120_000,
				CoSWarnCtx:       180_000,
			},
		},
	}
	out := RenderFleetDash(report, 140)
	if !strings.Contains(out, "ctx:195k/180k") {
		t.Fatalf("expected ctx:195k/180k in fleet dash output:\n%s", out)
	}
	if !strings.Contains(out, "ctx:120k/180k") {
		t.Fatalf("expected ctx:120k/180k in fleet dash output:\n%s", out)
	}
}

func TestSweepCoSCompaction_CompactResetGuardsAndCooldown(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	runner := &fakeCoSCompactRunner{captureOut: "ready\n> \n"}
	var resets []string
	resetFn := func(_ context.Context, s FleetSession) error {
		resets = append(resets, s.Session)
		return nil
	}

	report := FleetReport{
		Sessions: []FleetSession{
			// PM is always skipped.
			{Host: "local", Session: "BS-PM-proj", Project: "proj", Role: "pm", State: "idle", CoSContextTokens: 300_000, CoSWarnCtx: 180_000},
			// Below warn threshold -> skipped.
			{Host: "local", Session: "BS-low", Project: "proj", Role: "chief", State: "idle", CoSContextTokens: 150_000, CoSWarnCtx: 180_000},
			// Active workers > 0 -> not at straight edge -> skipped.
			{Host: "local", Session: "BS-busy", Project: "proj", Role: "chief", State: "waiting", ActiveWorkers: 1, CoSContextTokens: 210_000, CoSWarnCtx: 180_000},
			// Above warn, below hard (360k), straight edge -> /compact.
			{Host: "local", Session: "BS-warn", Project: "proj", Role: "chief", State: "idle", ActiveWorkers: 0, CoSContextTokens: 210_000, CoSWarnCtx: 180_000},
			// Above hard (360k), straight edge -> reset.
			{Host: "local", Session: "BS-hard", Project: "proj", Role: "chief", State: "waiting", ActiveWorkers: 0, CoSContextTokens: 380_000, CoSWarnCtx: 180_000},
		},
	}

	res, err := SweepCoSCompaction(context.Background(), CoSCompactOptions{
		Project:           "proj",
		StateDir:          stateDir,
		Report:            &report,
		Runner:            runner,
		Now:               func() time.Time { return now },
		Cooldown:          10 * time.Minute,
		ResetOrchestrator: resetFn,
	})
	if err != nil {
		t.Fatalf("SweepCoSCompaction: %v", err)
	}
	if res.Compacted != 1 || res.Reset != 1 || res.Skipped != 3 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if len(runner.sent) != 1 || runner.sent[0].session != "BS-warn" || runner.sent[0].msg != "/compact" {
		t.Fatalf("unexpected sent messages: %+v", runner.sent)
	}
	if len(resets) != 1 || resets[0] != "BS-hard" {
		t.Fatalf("unexpected resets: %+v", resets)
	}

	// Second sweep within cooldown must not loop.
	res2, err := SweepCoSCompaction(context.Background(), CoSCompactOptions{
		Project:           "proj",
		StateDir:          stateDir,
		Report:            &report,
		Runner:            runner,
		Now:               func() time.Time { return now.Add(3 * time.Minute) },
		Cooldown:          10 * time.Minute,
		ResetOrchestrator: resetFn,
	})
	if err != nil {
		t.Fatalf("SweepCoSCompaction cooldown: %v", err)
	}
	if res2.Compacted != 0 || res2.Reset != 0 {
		t.Fatalf("expected cooldown to suppress repeat actions, got %+v", res2)
	}

	// Dirty prompt must be skipped (zero-clobber).
	dirtyRunner := &fakeCoSCompactRunner{captureOut: "⠋ thinking...\n> partial input\n"}
	res3, err := SweepCoSCompaction(context.Background(), CoSCompactOptions{
		Project:           "proj",
		StateDir:          stateDir,
		Report:            &report,
		Runner:            dirtyRunner,
		Now:               func() time.Time { return now.Add(15 * time.Minute) },
		Cooldown:          10 * time.Minute,
		ResetOrchestrator: resetFn,
	})
	if err != nil {
		t.Fatalf("SweepCoSCompaction dirty prompt: %v", err)
	}
	if res3.Compacted != 0 || res3.Reset != 0 || len(dirtyRunner.sent) != 0 {
		t.Fatalf("expected dirty prompt to skip injection, got %+v", res3)
	}

	// Failed injection must roll back claim so retry succeeds.
	failRunner := &fakeCoSCompactRunner{captureOut: "> \n", sendErr: errors.New("pane busy")}
	res4, err := SweepCoSCompaction(context.Background(), CoSCompactOptions{
		Project:  "proj",
		StateDir: stateDir,
		Report: &FleetReport{Sessions: []FleetSession{
			{Host: "local", Session: "BS-retry", Project: "proj", Role: "chief", State: "idle", CoSContextTokens: 200_000, CoSWarnCtx: 180_000},
		}},
		Runner:   failRunner,
		Now:      func() time.Time { return now.Add(15 * time.Minute) },
		Cooldown: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SweepCoSCompaction failRunner: %v", err)
	}
	if len(res4.Errors) != 1 {
		t.Fatalf("expected 1 error on failed send, got %+v", res4)
	}
	failRunner.sendErr = nil
	res5, err := SweepCoSCompaction(context.Background(), CoSCompactOptions{
		Project:  "proj",
		StateDir: stateDir,
		Report: &FleetReport{Sessions: []FleetSession{
			{Host: "local", Session: "BS-retry", Project: "proj", Role: "chief", State: "idle", CoSContextTokens: 200_000, CoSWarnCtx: 180_000},
		}},
		Runner:   failRunner,
		Now:      func() time.Time { return now.Add(16 * time.Minute) },
		Cooldown: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("SweepCoSCompaction retry: %v", err)
	}
	if res5.Compacted != 1 {
		t.Fatalf("expected retry after rollback to compact, got %+v", res5)
	}
}
