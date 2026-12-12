package web

import (
	"context"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

type stubAcornAgentScanner struct {
	agents []FleetAgentNode
}

func (s stubAcornAgentScanner) ScanAgents(_ context.Context, _ fleet.FleetSession) []FleetAgentNode {
	out := make([]FleetAgentNode, len(s.agents))
	copy(out, s.agents)
	return out
}

func TestBuildFleetAPIResponse_AcornAndQACriticPropagation(t *testing.T) {
	t.Parallel()

	report := fleet.FleetReport{
		Project: "bordersquirrel",
		Sessions: []fleet.FleetSession{
			{
				Host:           "local",
				Session:        "BS-security",
				Project:        "bordersquirrel",
				Role:           "orchestrator",
				Acorn:          "security",
				State:          "working",
				StalledWorkers: []string{"qa-stats"},
			},
		},
	}

	scanner := stubAcornAgentScanner{
		agents: []FleetAgentNode{
			{Name: "sec-helper", Role: "worker", Acorn: "devops", State: "working"},
			{Name: "qa-pwa", Role: "worker", State: "working"},
		},
	}

	resp := buildFleetAPIResponse(context.Background(), report, scanner)
	if len(resp.Projects) != 1 || len(resp.Projects[0].Sessions) != 1 {
		t.Fatalf("unexpected project/session structure: %+v", resp.Projects)
	}

	sessNode := resp.Projects[0].Sessions[0]
	if sessNode.RoleBadge == nil || sessNode.RoleBadge.Kind != roles.KindAcornSME || sessNode.RoleBadge.ShortBadge != "[SME:security]" {
		t.Fatalf("session RoleBadge = %+v, want [SME:security]", sessNode.RoleBadge)
	}

	if len(sessNode.Agents) != 2 {
		t.Fatalf("expected 2 agents from scanner, got %d", len(sessNode.Agents))
	}
	if sessNode.Agents[0].RoleBadge == nil || sessNode.Agents[0].RoleBadge.ShortBadge != "[SME:devops]" {
		t.Errorf("agent[0] RoleBadge = %+v, want [SME:devops]", sessNode.Agents[0].RoleBadge)
	}
	if sessNode.Agents[1].RoleBadge == nil || sessNode.Agents[1].RoleBadge.ShortBadge != "[CRITIC]" {
		t.Errorf("agent[1] RoleBadge = %+v, want [CRITIC]", sessNode.Agents[1].RoleBadge)
	}

	// Verify stalledFallbackAgents also classifies qa-* as [CRITIC] and inherits sess.Acorn for generic workers.
	fallback := stalledFallbackAgents(fleet.FleetSession{
		Session:        "BS-security",
		Acorn:          "security",
		StalledWorkers: []string{"qa-stats", "worker-1"},
	}, nil)
	if len(fallback) != 2 {
		t.Fatalf("expected 2 stalled fallback agents, got %d", len(fallback))
	}
	if fallback[0].RoleBadge == nil || fallback[0].RoleBadge.ShortBadge != "[CRITIC]" {
		t.Errorf("stalled qa-stats RoleBadge = %+v, want [CRITIC]", fallback[0].RoleBadge)
	}
	if fallback[1].RoleBadge == nil || fallback[1].RoleBadge.ShortBadge != "[SME:security]" {
		t.Errorf("stalled worker-1 in acorn session RoleBadge = %+v, want [SME:security]", fallback[1].RoleBadge)
	}
}
