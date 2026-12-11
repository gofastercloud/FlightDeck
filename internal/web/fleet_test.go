package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

type stubAgentScanner struct {
	bySession map[string][]FleetAgentNode
}

func (s stubAgentScanner) ScanAgents(_ context.Context, sess bsq.FleetSession) []FleetAgentNode {
	return s.bySession[sess.Session]
}

func TestFleetAPI_NestedProjectSessionAgentHierarchy(t *testing.T) {
	t.Parallel()

	fleet := stubFleetProvider{
		report: bsq.FleetReport{
			Project: "bordersquirrel",
			Sessions: []bsq.FleetSession{
				{
					Host:           "local",
					Session:        "BS-bordersquirrel",
					Project:        "bordersquirrel",
					Role:           "orchestrator",
					State:          "working",
					ActiveWorkers:  2,
					WaitingWorkers: 1,
					TotalWorkers:   3,
				},
				{
					Host:           "local",
					Session:        "BS-PM-bordersquirrel",
					Project:        "bordersquirrel",
					Role:           "pm",
					State:          "waiting",
					ActiveWorkers:  0,
					WaitingWorkers: 0,
					TotalWorkers:   0,
				},
				{
					Host:           "hobby-pi",
					Session:        "BS-acorns",
					Project:        "acorns",
					Role:           "orchestrator",
					State:          "stalled",
					Stalled:        true,
					StalledWorkers: []string{"worker-a"},
					TotalWorkers:   1,
				},
			},
			UnreachableHosts: []bsq.UnreachableHost{
				{Host: "offline-box", Error: "ssh timeout"},
			},
		},
	}

	scanner := stubAgentScanner{
		bySession: map[string][]FleetAgentNode{
			"BS-bordersquirrel": {
				{Name: "cto-2", Role: "cto", State: "working", Model: "gemini-4-neon-high", Task: "Orchestrating Wave 1"},
				{Name: "pwa-polish", Role: "worker", State: "working", Model: "gemini-4-hydrogen-medium", ContextPct: 42},
			},
		},
	}

	srv := NewServer(Config{Project: "bordersquirrel"}, ServerDependencies{
		Fleet:        fleet,
		AgentScanner: scanner,
	})

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/fleet", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/fleet: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	var got FleetAPIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal fleet response: %v", err)
	}

	if len(got.Sessions) != 3 {
		t.Fatalf("top-level sessions len = %d, want 3 (backwards compatibility)", len(got.Sessions))
	}
	if len(got.UnreachableHosts) != 1 || got.UnreachableHosts[0].Host != "offline-box" {
		t.Fatalf("unreachable_hosts = %+v, want offline-box", got.UnreachableHosts)
	}
	if len(got.Projects) != 2 {
		t.Fatalf("projects len = %d, want 2", len(got.Projects))
	}

	// Primary project "bordersquirrel" must be first, with PM session ordered before orchestrator.
	p0 := got.Projects[0]
	if p0.Project != "bordersquirrel" {
		t.Errorf("projects[0].Project = %q, want bordersquirrel", p0.Project)
	}
	if p0.PMSession != "BS-PM-bordersquirrel" {
		t.Errorf("projects[0].PMSession = %q, want BS-PM-bordersquirrel", p0.PMSession)
	}
	if p0.State != "working" {
		t.Errorf("projects[0].State = %q, want working", p0.State)
	}
	if p0.ActiveWorkers != 2 || p0.WaitingWorkers != 1 || p0.TotalWorkers != 3 {
		t.Errorf("projects[0] workers = %d/%d/%d, want 2/1/3", p0.ActiveWorkers, p0.WaitingWorkers, p0.TotalWorkers)
	}
	if len(p0.Sessions) != 2 || p0.Sessions[0].Session != "BS-PM-bordersquirrel" || p0.Sessions[1].Session != "BS-bordersquirrel" {
		t.Fatalf("projects[0].Sessions order = %+v, want PM first", p0.Sessions)
	}
	if len(p0.Sessions[1].Agents) != 2 || p0.Sessions[1].Agents[0].Name != "cto-2" {
		t.Errorf("projects[0].Sessions[1].Agents = %+v, want cto-2 and pwa-polish", p0.Sessions[1].Agents)
	}

	p1 := got.Projects[1]
	if p1.Project != "acorns" || p1.State != "stalled" {
		t.Errorf("projects[1] = %+v, want acorns/stalled", p1)
	}
}
