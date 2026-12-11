package bsq

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestStallDetector_WorkingAndBgCmdThresholds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var emitted []StallEvent
	ledgerDir := filepath.Join(t.TempDir(), ".bsq")
	det := NewStallDetector(StallDetectorOptions{
		Session:   "BS-test",
		LedgerDir: ledgerDir,
		Now:       clock,
		OnEvent: func(ev StallEvent) {
			emitted = append(emitted, ev)
		},
	})

	det.HandleRexEvent(RexEvent{
		Kind:      RexEventStatusChanged,
		Session:   "BS-test",
		BlockID:   "builder-1",
		Status:    "working",
		Timestamp: clock(),
	})
	det.HandleRexEvent(RexEvent{
		Kind:      RexEventStatusChanged,
		Session:   "BS-test",
		BlockID:   "builder-2",
		Status:    "bg-cmd",
		Timestamp: clock(),
	})

	// At +4m59s neither worker should be stalled.
	advance(4*time.Minute + 59*time.Second)
	res, err := det.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate(4m59s): %v", err)
	}
	if len(res.StalledWorkers) != 0 || res.SwarmStalled {
		t.Fatalf("expected no stalls at 4m59s, got %+v", res)
	}

	// At +5m00s working builder-1 stalls, bg-cmd builder-2 is still within 8m.
	advance(1 * time.Second)
	res, err = det.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate(5m00s): %v", err)
	}
	if len(res.StalledWorkers) != 1 || res.StalledWorkers[0] != "BS-test/builder-1" {
		t.Fatalf("expected only builder-1 stalled at 5m, got %+v", res.StalledWorkers)
	}
	if res.SwarmStalled {
		t.Fatalf("expected SwarmStalled=false while builder-2 is active")
	}

	// At +8m00s bg-cmd builder-2 also stalls -> SWARM_STALLED emitted.
	advance(3 * time.Minute)
	res, err = det.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate(8m00s): %v", err)
	}
	if len(res.StalledWorkers) != 2 {
		t.Fatalf("expected 2 stalled workers at 8m, got %+v", res.StalledWorkers)
	}
	if !res.SwarmStalled {
		t.Fatalf("expected SwarmStalled=true when all active workers are stalled")
	}

	// Verify WORKER_STALLED (x2) and SWARM_STALLED (x1) were written to .bsq/ledger.jsonl.
	st, _, err := ledger.Open(ledger.Options{Dir: ledgerDir})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = st.Close() }()
	evs, _, err := st.ReadAll()
	if err != nil {
		t.Fatalf("ledger.ReadAll: %v", err)
	}
	var workerStalls, swarmStalls int
	for _, ev := range evs {
		switch ev.Type {
		case ledger.EventWorkerStalled:
			workerStalls++
		case ledger.EventSwarmStalled:
			swarmStalls++
		}
	}
	if workerStalls != 2 || swarmStalls != 1 {
		t.Fatalf("expected 2 WORKER_STALLED and 1 SWARM_STALLED in ledger, got worker=%d swarm=%d", workerStalls, swarmStalls)
	}
	if len(emitted) != 3 {
		t.Fatalf("expected 3 OnEvent callbacks, got %d", len(emitted))
	}
}

func TestStallDetector_BoundedAutoNudgeCooldownAndEscalation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 3, 10, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	var nudges []StallNudge
	var escalations []StallEscalation

	env := map[string]string{
		EnvStallTimeout:       "4m",
		EnvStallMaxNudges:     "2",
		EnvStallNudgeCooldown: "2m",
		"BSQ_PROJECT":         "bordersquirrel",
	}
	det := NewStallDetector(StallDetectorOptions{
		Session: "BS-nudge",
		Getenv:  func(k string) string { return env[k] },
		Now:     clock,
		NudgeFn: func(_ context.Context, n StallNudge) error {
			nudges = append(nudges, n)
			return nil
		},
		EscalateFn: func(_ context.Context, esc StallEscalation) error {
			escalations = append(escalations, esc)
			return nil
		},
	})

	det.HandleRexEvent(RexEvent{
		Kind:      RexEventStatusChanged,
		Session:   "BS-nudge",
		BlockID:   "b1",
		Status:    "working",
		Timestamp: now,
	})

	// T+4m: stall detected, nudge #1 sent.
	now = now.Add(4 * time.Minute)
	if _, err := det.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate T+4m: %v", err)
	}
	if len(nudges) != 1 || nudges[0].Attempt != 1 {
		t.Fatalf("expected nudge #1 at T+4m, got %+v", nudges)
	}

	// T+5m: within 2m cooldown -> no nudge, no escalation.
	now = now.Add(1 * time.Minute)
	if _, err := det.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate T+5m: %v", err)
	}
	if len(nudges) != 1 || len(escalations) != 0 {
		t.Fatalf("expected cooldown to suppress nudge at T+5m, nudges=%d esc=%d", len(nudges), len(escalations))
	}

	// T+6m: cooldown elapsed -> nudge #2 sent.
	now = now.Add(1 * time.Minute)
	if _, err := det.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate T+6m: %v", err)
	}
	if len(nudges) != 2 || nudges[1].Attempt != 2 {
		t.Fatalf("expected nudge #2 at T+6m, got %+v", nudges)
	}
	if len(escalations) != 0 {
		t.Fatalf("expected no escalation before retries exhausted, got %+v", escalations)
	}

	// T+8m: max nudges (2) exhausted -> one-shot escalation.
	now = now.Add(2 * time.Minute)
	if _, err := det.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate T+8m: %v", err)
	}
	if len(escalations) != 1 || escalations[0].NudgesSent != 2 {
		t.Fatalf("expected 1 escalation with NudgesSent=2, got %+v", escalations)
	}

	// T+10m: escalation must not repeat while still stalled.
	now = now.Add(2 * time.Minute)
	if _, err := det.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate T+10m: %v", err)
	}
	if len(nudges) != 2 || len(escalations) != 1 {
		t.Fatalf("expected bounded nudges=2 and one-shot escalation=1, got nudges=%d esc=%d", len(nudges), len(escalations))
	}
}

func TestStallDetector_ActivityRecoveryResetsStallAndNudges(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 3, 20, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	var nudgeCount int
	det := NewStallDetector(StallDetectorOptions{
		Session: "BS-recover",
		Now:     clock,
		NudgeFn: func(_ context.Context, _ StallNudge) error {
			nudgeCount++
			return nil
		},
	})

	det.HandleRexEvent(RexEvent{
		Kind:      RexEventStatusChanged,
		Session:   "BS-recover",
		BlockID:   "b1",
		Status:    "working",
		Timestamp: now,
	})

	// Stall at +5m -> nudge #1.
	now = now.Add(5 * time.Minute)
	res, err := det.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate(+5m): %v", err)
	}
	if len(res.StalledWorkers) != 1 || nudgeCount != 1 {
		t.Fatalf("expected 1 stalled worker and 1 nudge, got stalled=%v nudges=%d", res.StalledWorkers, nudgeCount)
	}

	// Reconcile/stream error events must NOT clear stall.
	det.HandleRexEvent(RexEvent{Kind: RexEventReconcile, Session: "BS-recover", BlockID: "b1", Timestamp: now})
	snap := det.Snapshot()
	if len(snap) != 1 || !snap[0].Stalled {
		t.Fatalf("expected reconcile event not to clear stall, got %+v", snap)
	}

	// Real activity resumes at +5m30s -> clears stall & resets nudge counter.
	now = now.Add(30 * time.Second)
	det.HandleRexEvent(RexEvent{
		Kind:      RexEventStatusChanged,
		Session:   "BS-recover",
		BlockID:   "b1",
		Status:    "working",
		Timestamp: now,
	})

	snap = det.Snapshot()
	if len(snap) != 1 || snap[0].Stalled || snap[0].NudgeCount != 0 || snap[0].Escalated {
		t.Fatalf("expected activity recovery to clear stall and nudge counter, got %+v", snap)
	}

	// Stall again after another 5m -> nudge counter starts fresh at Attempt=1.
	now = now.Add(5 * time.Minute)
	res, err = det.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate(second stall): %v", err)
	}
	if len(res.NudgesSent) != 1 || res.NudgesSent[0].Attempt != 1 {
		t.Fatalf("expected fresh Attempt=1 after recovery, got %+v", res.NudgesSent)
	}
}

func TestStallDetector_ConcurrentRaceSafety(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 11, 3, 30, 0, 0, time.UTC)
	var mu sync.Mutex
	cur := base
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	det := NewStallDetector(StallDetectorOptions{
		Session:   "BS-race",
		LedgerDir: filepath.Join(t.TempDir(), ".bsq"),
		Now:       clock,
		NudgeFn:   func(_ context.Context, _ StallNudge) error { return nil },
		EscalateFn: func(_ context.Context, _ StallEscalation) error {
			return nil
		},
	})

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				mu.Lock()
				cur = cur.Add(10 * time.Second)
				ts := cur
				mu.Unlock()
				det.HandleRexEvent(RexEvent{
					Kind:      RexEventStatusChanged,
					Session:   "BS-race",
					BlockID:   "worker-" + string(rune('a'+id)),
					Status:    "working",
					Timestamp: ts,
				})
				if _, err := det.Evaluate(context.Background()); err != nil {
					t.Errorf("Evaluate: %v", err)
				}
				_ = det.Snapshot()
			}
		}(g)
	}
	wg.Wait()
}
