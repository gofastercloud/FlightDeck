package dash

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// JSONOptions supplies session-level metadata for JSON dashboard output.
type JSONOptions struct {
	Session   string
	Project   string
	Role      string
	Workspace string
}

// JSONSnapshot is the machine-readable representation of a dashboard Snapshot.
type JSONSnapshot struct {
	Session              string                `json:"session"`
	Project              string                `json:"project"`
	Role                 string                `json:"role"`
	Workspace            string                `json:"workspace"`
	State                string                `json:"state"`
	GeneratedAt          time.Time             `json:"generated_at"`
	ActiveWorkers        int                   `json:"active_workers"`
	WaitingWorkers       int                   `json:"waiting_workers"`
	StalledCount         int                   `json:"stalled_count"`
	Stalled              bool                  `json:"stalled,omitempty"`
	TotalWorkers         int                   `json:"total_workers"`
	WorktreeCount        int                   `json:"worktree_count"`
	LocalBranchCount     int                   `json:"local_branch_count"`
	Agents               []JSONAgent           `json:"agents"`
	Escalation           *JSONEscalation       `json:"escalation,omitempty"`
	LatestStatus         string                `json:"latest_status,omitempty"`
	MergeQueue           *MergeQueueSummary    `json:"merge_queue,omitempty"`
	CriticStats          *CriticStats          `json:"critic_stats,omitempty"`
	CacheRegressionAlert *CacheRegressionAlert `json:"cache_regression_alert,omitempty"`
}

// JSONAgent is the machine-readable summary of a single agent in JSONSnapshot.
type JSONAgent struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Role            string                `json:"role"`
	Acorn           string                `json:"acorn,omitempty"`
	Model           string                `json:"model,omitempty"`
	WorkspaceMode   string                `json:"workspace_mode,omitempty"`
	State           string                `json:"state"`
	Stalled         bool                  `json:"stalled,omitempty"`
	WatchdogState   string                `json:"watchdog_state,omitempty"`
	Task            string                `json:"task,omitempty"`
	LastAction      string                `json:"last_action,omitempty"`
	BgCmdDesc       string                `json:"bg_cmd_desc,omitempty"`
	BgCmdSince      *time.Time            `json:"bg_cmd_since,omitempty"`
	LastActivity    *time.Time            `json:"last_activity,omitempty"`
	Turns           int                   `json:"turns"`
	ToolCalls       int                   `json:"tool_calls"`
	UnreadBoard     int                   `json:"unread_board,omitempty"`
	CacheRegression *CacheRegressionAlert `json:"cache_regression,omitempty"`
}

// JSONEscalation describes an active approval or escalation alert.
type JSONEscalation struct {
	Seq    int        `json:"seq,omitempty"`
	Time   *time.Time `json:"time,omitempty"`
	Agent  string     `json:"agent,omitempty"`
	Tag    string     `json:"tag,omitempty"`
	Reason string     `json:"reason"`
}

func nonZeroTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// FormatJSON serialises snap and opts into a compact, single-object JSON payload.
func FormatJSON(snap Snapshot, opts JSONOptions) ([]byte, error) {
	agents := make([]JSONAgent, 0, len(snap.Agents))
	stalledCount := 0
	for _, a := range snap.Agents {
		isStalled := a.State == StateStalled
		if isStalled {
			stalledCount++
		}
		agents = append(agents, JSONAgent{
			ID:              a.ID,
			Name:            a.Name,
			Role:            a.Role,
			Acorn:           a.Acorn,
			Model:           a.Model,
			WorkspaceMode:   a.WorkspaceMode,
			State:           string(a.State),
			Stalled:         isStalled,
			WatchdogState:   string(a.WatchdogState),
			Task:            a.Task,
			LastAction:      a.LastAction,
			BgCmdDesc:       a.BgCmdDesc,
			BgCmdSince:      nonZeroTimePtr(a.BgCmdSince),
			LastActivity:    nonZeroTimePtr(a.LastActivity),
			Turns:           a.Turns,
			ToolCalls:       a.ToolCalls,
			UnreadBoard:     a.UnreadBoard,
			CacheRegression: a.CacheRegression,
		})
	}

	var esc *JSONEscalation
	if snap.ActiveEscalation != nil {
		esc = &JSONEscalation{
			Seq:    snap.ActiveEscalation.Seq,
			Time:   nonZeroTimePtr(snap.ActiveEscalation.Time),
			Agent:  snap.ActiveEscalation.Agent,
			Tag:    snap.ActiveEscalation.Tag,
			Reason: snap.ActiveEscalation.Reason,
		}
	}

	latestStatus := strings.TrimSpace(snap.LatestStatus)
	if latestStatus == "" {
		latestStatus = extractLatestStatusFromPosts(snap.BoardPosts)
	}
	stalledCount = max(stalledCount, snap.StalledWorkers)

	return json.Marshal(JSONSnapshot{
		Session:              opts.Session,
		Project:              opts.Project,
		Role:                 opts.Role,
		Workspace:            opts.Workspace,
		State:                deriveOverallState(snap),
		GeneratedAt:          snap.GeneratedAt,
		ActiveWorkers:        snap.ActiveWorkers,
		WaitingWorkers:       snap.WaitingWorkers,
		StalledCount:         stalledCount,
		Stalled:              stalledCount > 0,
		TotalWorkers:         snap.TotalWorkers,
		WorktreeCount:        snap.WorktreeCount,
		LocalBranchCount:     snap.LocalBranchCount,
		Agents:               agents,
		Escalation:           esc,
		LatestStatus:         latestStatus,
		MergeQueue:           snap.MergeQueue,
		CriticStats:          snap.CriticStats,
		CacheRegressionAlert: snap.CacheRegressionAlert,
	})
}

func deriveOverallState(snap Snapshot) string {
	if snap.ActiveEscalation != nil {
		return "approval_needed"
	}
	seen := map[AgentState]bool{
		StateStalled: snap.StalledWorkers > 0,
		StateWaiting: snap.WaitingWorkers > 0,
	}
	for _, a := range snap.Agents {
		if a.State != StateKilled {
			seen[a.State] = true
		}
	}
	for _, st := range []AgentState{StateBlocked, StateError, StateStalled, StateWorking, StateBgCmd, StateWaiting} {
		if seen[st] {
			return string(st)
		}
	}
	return "idle"
}

func extractLatestStatusFromPosts(posts []BoardPost) string {
	if len(posts) == 0 {
		return ""
	}
	ordered := append([]BoardPost(nil), posts...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq > ordered[j].Seq })
	for _, p := range ordered {
		if tag, _, ok := parseEscalationTag(p.Summary); ok && tag == "done" {
			return ""
		}
		if body, ok := parseStatusPost(p.Summary); ok {
			return body
		}
	}
	return ""
}
