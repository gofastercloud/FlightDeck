package web

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
)

// AgentScanner discovers active/waiting/stalled agents (CTO and /swarm builders)
// for a fleet session.
type AgentScanner interface {
	ScanAgents(ctx context.Context, sess bsq.FleetSession) []FleetAgentNode
}

// DefaultAgentScanner uses dash.ScanBrain to inspect local session workspaces.
type DefaultAgentScanner struct{}

// ScanAgents implements AgentScanner.
func (DefaultAgentScanner) ScanAgents(_ context.Context, sess bsq.FleetSession) []FleetAgentNode {
	host := strings.TrimSpace(sess.Host)
	if host != "" && !strings.EqualFold(host, "local") {
		return stalledFallbackAgents(sess, nil)
	}
	ws := strings.TrimSpace(sess.Workspace)
	if ws == "" {
		return stalledFallbackAgents(sess, nil)
	}
	snap := dash.ScanBrain(dash.ScanOptions{
		Session: sess.Session,
		Workdir: ws,
		Role:    sess.Role,
		Now:     time.Now().UTC(),
	})
	if len(snap.Agents) == 0 {
		return stalledFallbackAgents(sess, nil)
	}

	stalledSet := make(map[string]bool, len(sess.StalledWorkers))
	for _, w := range sess.StalledWorkers {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			stalledSet[strings.ToLower(trimmed)] = true
		}
	}

	agents := make([]FleetAgentNode, 0, len(snap.Agents))
	seenNames := make(map[string]bool, len(snap.Agents))
	for _, a := range snap.Agents {
		stateStr := string(a.State)
		if stateStr == "killed" {
			continue
		}
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = strings.TrimSpace(a.ID)
		}
		if name == "" {
			continue
		}
		role := normaliseAgentRole(a.Role, name)
		isStalled := a.State == dash.StateStalled || stalledSet[strings.ToLower(name)]
		if isStalled {
			stateStr = "stalled"
		}
		var ctxPct float64
		if a.MaxContextTokens > 0 && a.LastContextTokens > 0 {
			ctxPct = float64(a.LastContextTokens) * 100 / float64(a.MaxContextTokens)
			if ctxPct > 100 {
				ctxPct = 100
			}
		}
		seenNames[strings.ToLower(name)] = true
		agents = append(agents, FleetAgentNode{
			ID:         a.ID,
			Name:       name,
			Role:       role,
			State:      stateStr,
			Model:      strings.TrimSpace(a.Model),
			Task:       strings.TrimSpace(a.Task),
			LastAction: strings.TrimSpace(a.LastAction),
			ContextPct: ctxPct,
			Stalled:    isStalled,
		})
	}
	agents = append(agents, stalledFallbackAgents(sess, seenNames)...)
	sortFleetAgents(agents)
	return agents
}

func stalledFallbackAgents(sess bsq.FleetSession, seen map[string]bool) []FleetAgentNode {
	if len(sess.StalledWorkers) == 0 {
		return nil
	}
	var out []FleetAgentNode
	for _, w := range sess.StalledWorkers {
		name := strings.TrimSpace(w)
		if name == "" {
			continue
		}
		if seen != nil && seen[strings.ToLower(name)] {
			continue
		}
		out = append(out, FleetAgentNode{
			ID:      name,
			Name:    name,
			Role:    normaliseAgentRole("worker", name),
			State:   "stalled",
			Stalled: true,
		})
	}
	return out
}

func normaliseAgentRole(rawRole, name string) string {
	lowerName := strings.ToLower(strings.TrimSpace(name))
	if lowerName == "cto" || strings.HasPrefix(lowerName, "cto-") {
		return "cto"
	}
	switch strings.ToLower(strings.TrimSpace(rawRole)) {
	case "chief", "cos", "pm":
		return strings.ToLower(strings.TrimSpace(rawRole))
	default:
		return "worker"
	}
}

func sortFleetAgents(agents []FleetAgentNode) {
	roleRank := func(role string) int {
		switch role {
		case "chief", "cos", "pm":
			return 0
		case "cto":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(agents, func(i, j int) bool {
		ri, rj := roleRank(agents[i].Role), roleRank(agents[j].Role)
		if ri != rj {
			return ri < rj
		}
		return agents[i].Name < agents[j].Name
	})
}

// FleetAgentNode represents a CTO or /swarm worker inside a session.
type FleetAgentNode struct {
	ID         string  `json:"id,omitempty"`
	Name       string  `json:"name"`
	Role       string  `json:"role"`
	State      string  `json:"state"`
	Model      string  `json:"model,omitempty"`
	Task       string  `json:"task,omitempty"`
	LastAction string  `json:"last_action,omitempty"`
	ContextPct float64 `json:"context_pct,omitempty"`
	Stalled    bool    `json:"stalled,omitempty"`
}

// FleetSessionNode represents a BorderSquirrel session with nested agents.
type FleetSessionNode struct {
	bsq.FleetSession
	Agents []FleetAgentNode `json:"agents,omitempty"`
}

// FleetProjectNode groups sessions under a top-level project (PM-level).
type FleetProjectNode struct {
	Project        string             `json:"project"`
	PMSession      string             `json:"pm_session,omitempty"`
	State          string             `json:"state"`
	SessionCount   int                `json:"session_count"`
	ActiveWorkers  int                `json:"active_workers"`
	WaitingWorkers int                `json:"waiting_workers"`
	TotalWorkers   int                `json:"total_workers"`
	Sessions       []FleetSessionNode `json:"sessions"`
}

// FleetAPIResponse extends bsq.FleetReport with a top-down Project -> Session -> Agent
// hierarchy while preserving all top-level FleetReport fields.
type FleetAPIResponse struct {
	bsq.FleetReport
	Projects []FleetProjectNode `json:"projects"`
}

func buildFleetAPIResponse(ctx context.Context, report bsq.FleetReport, scanner AgentScanner) FleetAPIResponse {
	if scanner == nil {
		scanner = DefaultAgentScanner{}
	}

	const standaloneProject = "Standalone"
	grouped := make(map[string][]FleetSessionNode)
	var projectOrder []string

	for _, sess := range report.Sessions {
		proj := strings.TrimSpace(sess.Project)
		if proj == "" {
			proj = standaloneProject
		}
		if _, exists := grouped[proj]; !exists {
			projectOrder = append(projectOrder, proj)
		}
		agents := scanner.ScanAgents(ctx, sess)
		grouped[proj] = append(grouped[proj], FleetSessionNode{
			FleetSession: sess,
			Agents:       agents,
		})
	}

	primaryProj := strings.TrimSpace(report.Project)
	sort.Slice(projectOrder, func(i, j int) bool {
		pi, pj := projectOrder[i], projectOrder[j]
		if primaryProj != "" {
			if pi == primaryProj && pj != primaryProj {
				return true
			}
			if pj == primaryProj && pi != primaryProj {
				return false
			}
		}
		if pi == standaloneProject && pj != standaloneProject {
			return false
		}
		if pj == standaloneProject && pi != standaloneProject {
			return true
		}
		return pi < pj
	})

	projects := make([]FleetProjectNode, 0, len(projectOrder))
	for _, proj := range projectOrder {
		sessions := grouped[proj]
		sort.Slice(sessions, func(i, j int) bool {
			iPM := isPMSession(sessions[i].FleetSession)
			jPM := isPMSession(sessions[j].FleetSession)
			if iPM != jPM {
				return iPM
			}
			if sessions[i].Session != sessions[j].Session {
				return sessions[i].Session < sessions[j].Session
			}
			return sessions[i].Host < sessions[j].Host
		})

		node := FleetProjectNode{
			Project:      proj,
			State:        "idle",
			SessionCount: len(sessions),
			Sessions:     sessions,
		}
		for _, s := range sessions {
			if node.PMSession == "" && isPMSession(s.FleetSession) {
				node.PMSession = s.Session
			}
			node.ActiveWorkers += s.ActiveWorkers
			node.WaitingWorkers += s.WaitingWorkers
			node.TotalWorkers += s.TotalWorkers
			sessState := s.State
			if s.Stalled && sessState != "stalled" && sessState != "approval_needed" && sessState != "error" {
				sessState = "stalled"
			}
			if fleetStateRank(sessState) > fleetStateRank(node.State) {
				node.State = sessState
			}
		}
		projects = append(projects, node)
	}

	return FleetAPIResponse{
		FleetReport: report,
		Projects:    projects,
	}
}

func isPMSession(s bsq.FleetSession) bool {
	return strings.EqualFold(strings.TrimSpace(s.Role), "pm") || strings.HasPrefix(s.Session, "BS-PM-")
}

func fleetStateRank(state string) int {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "approval_needed":
		return 6
	case "error", "blocked":
		return 5
	case "stalled":
		return 4
	case "working", "bg-cmd":
		return 3
	case "waiting":
		return 2
	default:
		return 1
	}
}
