package web

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/fleet"
)

// ApplyDeadmanToFleetReport overlays persisted Dead Man's Handle status onto
// report so STALLED badges and Strike-3 escalation summaries surface in /api/v1/fleet.
func ApplyDeadmanToFleetReport(stateDir string, report *fleet.FleetReport) map[string]fleet.DeadmanStatus {
	return fleet.ApplyDeadmanOverlay(stateDir, report)
}

// DeadmanEscalationSource surfaces Strike-3 Dead Man's Handle escalations into
// the PWA ApprovalEngine inbox alongside an optional inner EscalationSource.
type DeadmanEscalationSource struct {
	Inner    EscalationSource
	StateDir string
}

// WithDeadmanEscalations wraps inner with Strike-3 Dead Man's Handle escalations.
func WithDeadmanEscalations(inner EscalationSource, stateDir string) EscalationSource {
	return &DeadmanEscalationSource{Inner: inner, StateDir: stateDir}
}

// ListEscalations implements EscalationSource.
func (s *DeadmanEscalationSource) ListEscalations(ctx context.Context) ([]EscalationItem, error) {
	var out []EscalationItem
	seenKeys := make(map[string]bool)
	if s.Inner != nil {
		items, err := s.Inner.ListEscalations(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.Key != "" {
				seenKeys[item.Key] = true
			}
			out = append(out, item)
		}
	}

	statuses, err := fleet.LoadDeadmanStatuses(s.StateDir)
	if err != nil {
		return out, nil
	}
	for _, st := range statuses {
		if st.EscalatedAt.IsZero() || st.Strikes < fleet.DeadmanMaxStrikes {
			continue
		}
		host := cmp.Or(strings.TrimSpace(st.Host), "local")
		key := fmt.Sprintf("deadman:%s:%s:%s", host, st.Session, st.EscalatedAt.UTC().Format(time.RFC3339))
		if seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		reason := cmp.Or(strings.TrimSpace(st.EscalationSummary), fmt.Sprintf("Dead Man's Handle Strike 3/3: %s stalled", st.Session))
		out = append(out, EscalationItem{
			Key:     key,
			Host:    host,
			Session: st.Session,
			Project: st.Project,
			BlockID: "orchestrator",
			Seq:     fmt.Sprintf("deadman-s3-%d", st.EscalatedAt.Unix()),
			Agent:   st.Session,
			Tag:     "escalate",
			Reason:  reason,
			Time:    st.EscalatedAt.UTC(),
		})
	}
	return out, nil
}
