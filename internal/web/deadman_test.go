package web

import (
	"context"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/fleet"
)

type stubWebDeadmanNotifier struct {
	wakes       []string
	escalations []string
}

func (s *stubWebDeadmanNotifier) WakeSession(_ fleet.FleetSession, prompt string) error {
	s.wakes = append(s.wakes, prompt)
	return nil
}

func (s *stubWebDeadmanNotifier) EscalateToPM(_ fleet.FleetSession, card string) error {
	s.escalations = append(s.escalations, card)
	return nil
}

func TestApplyDeadmanToFleetReport_SurfacesStalled(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	r := fleet.NewDeadmanReconciler(fleet.DeadmanOptions{
		StateDir:     stateDir,
		StallTimeout: 15 * time.Minute,
		Notifier:     &stubWebDeadmanNotifier{},
		Now:          func() time.Time { return now },
	})

	sess := fleet.FleetSession{Host: "local", Session: "BS-App", Project: "Alpha", State: "waiting", ActiveWorkers: 1}
	in := fleet.DeadmanSessionInput{FleetSession: sess, Dispatched: true}
	r.ReconcileOnce([]fleet.DeadmanSessionInput{in})
	now = now.Add(15 * time.Minute)
	r.ReconcileOnce([]fleet.DeadmanSessionInput{in})
	now = now.Add(15 * time.Minute)
	r.ReconcileOnce([]fleet.DeadmanSessionInput{in})

	report := fleet.FleetReport{Project: "Alpha", Sessions: []fleet.FleetSession{sess}}
	byKey := ApplyDeadmanToFleetReport(stateDir, &report)
	if len(byKey) != 1 {
		t.Fatalf("expected 1 deadman status, got %d", len(byKey))
	}
	if !report.Sessions[0].Stalled || report.Sessions[0].State != "stalled" {
		t.Fatalf("expected STALLED session in FleetReport, got %+v", report.Sessions[0])
	}
}

func TestDeadmanEscalationSource_SurfacesStrike3InApprovalEngine(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &stubWebDeadmanNotifier{}
	r := fleet.NewDeadmanReconciler(fleet.DeadmanOptions{
		StateDir:     stateDir,
		StallTimeout: 15 * time.Minute,
		Notifier:     notifier,
		Now:          func() time.Time { return now },
	})

	sess := fleet.FleetSession{Host: "local", Session: "BS-App", Project: "Alpha", State: "waiting", ActiveWorkers: 1}
	in := fleet.DeadmanSessionInput{FleetSession: sess, Dispatched: true, LatestCommitSHA: "c1"}
	r.ReconcileOnce([]fleet.DeadmanSessionInput{in})
	for i := 0; i < 3; i++ {
		now = now.Add(15 * time.Minute)
		r.ReconcileOnce([]fleet.DeadmanSessionInput{in})
	}

	eng := NewApprovalEngine(ApprovalEngineConfig{
		Now: func() time.Time { return now },
	}, nil, WithDeadmanEscalations(nil, stateDir), nil, nil, nil)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	items := eng.List()
	if len(items) != 1 {
		t.Fatalf("expected 1 Strike-3 escalation in PWA inbox, got %+v", items)
	}
	if items[0].Channel != ChannelEscalation || items[0].Kind != "escalation" || items[0].Session != "BS-App" {
		t.Fatalf("unexpected escalation item: %+v", items[0])
	}

	// Real progress resets Strike 3 and auto-dismisses the escalation from PWA inbox.
	now = now.Add(1 * time.Minute)
	in.LatestCommitSHA = "c2"
	r.ReconcileOnce([]fleet.DeadmanSessionInput{in})
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll after progress: %v", err)
	}
	got := eng.List()
	if len(got) != 1 || got[0].ResolvedAt == nil || got[0].Resolution != "cleared" {
		t.Fatalf("expected escalation auto-dismissed (ResolvedAt!=nil, Resolution=cleared) after progress, got %+v", got)
	}
}
