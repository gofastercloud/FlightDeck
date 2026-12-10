package ledger

import (
	"sort"
	"syscall"
)

// ObservedRuntime represents externally observed runtime state passed into the
// pure Reconcile function without performing any I/O.
type ObservedRuntime struct {
	LivePanes []string `json:"live_panes"`
	Worktrees []string `json:"worktrees"`
	OpenPRs   []int    `json:"open_prs"`
	MergedPRs []int    `json:"merged_prs"`
}

// ReconcileReport describes divergences between the ledger's materialised state
// and the observed runtime state.
type ReconcileReport struct {
	MissingPanes       []string `json:"missing_panes,omitempty"`
	MissingWorktrees   []string `json:"missing_worktrees,omitempty"`
	OrphanWorktrees    []string `json:"orphan_worktrees,omitempty"`
	OutOfBandMergedPRs []int    `json:"out_of_band_merged_prs,omitempty"`
	PendingApprovals   []string `json:"pending_approvals,omitempty"`
	HasActiveWave      bool     `json:"has_active_wave"`
}

// Replay loads ledger.snapshot.json (if present) and replays all valid events in
// ledger.jsonl with Seq > snapshot.LastSeq, returning the folded SnapshotState,
// the replayed events, and any mid-file corruption diagnostics.
func (s *Store) Replay() (SnapshotState, []Envelope, []Diagnostic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_SH); err != nil {
		return SnapshotState{}, nil, nil, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	state, err := s.readSnapshotLocked()
	if err != nil {
		return SnapshotState{}, nil, nil, err
	}

	events, diags, err := s.readAllLocked()
	if err != nil {
		return SnapshotState{}, nil, nil, err
	}

	var replayed []Envelope
	for _, ev := range events {
		if ev.Seq > state.LastSeq {
			ApplyEvent(&state, ev)
			replayed = append(replayed, ev)
		}
	}

	return state, replayed, diags, nil
}

// Reconcile compares the folded ledger SnapshotState against ObservedRuntime in
// a pure, deterministic manner.
func Reconcile(state SnapshotState, obs ObservedRuntime) ReconcileReport {
	var report ReconcileReport
	report.HasActiveWave = state.ActiveWave != ""

	livePaneSet := make(map[string]struct{}, len(obs.LivePanes))
	for _, p := range obs.LivePanes {
		livePaneSet[p] = struct{}{}
	}
	for pane, expected := range state.ExpectedPanes {
		if !expected {
			continue
		}
		if _, ok := livePaneSet[pane]; !ok {
			report.MissingPanes = append(report.MissingPanes, pane)
		}
	}
	sort.Strings(report.MissingPanes)

	obsWTSet := make(map[string]struct{}, len(obs.Worktrees))
	for _, wt := range obs.Worktrees {
		obsWTSet[wt] = struct{}{}
		if _, known := state.Worktrees[wt]; !known {
			report.OrphanWorktrees = append(report.OrphanWorktrees, wt)
		}
	}
	for wt := range state.Worktrees {
		if _, present := obsWTSet[wt]; !present {
			report.MissingWorktrees = append(report.MissingWorktrees, wt)
		}
	}
	sort.Strings(report.MissingWorktrees)
	sort.Strings(report.OrphanWorktrees)

	mergedSet := make(map[int]struct{}, len(obs.MergedPRs))
	for _, pr := range obs.MergedPRs {
		mergedSet[pr] = struct{}{}
	}
	openObserved := obs.OpenPRs != nil
	openSet := make(map[int]struct{}, len(obs.OpenPRs))
	for _, pr := range obs.OpenPRs {
		openSet[pr] = struct{}{}
	}

	for pr := range state.MQEnqueued {
		if _, merged := mergedSet[pr]; merged {
			report.OutOfBandMergedPRs = append(report.OutOfBandMergedPRs, pr)
			continue
		}
		if openObserved {
			if _, stillOpen := openSet[pr]; !stillOpen {
				report.OutOfBandMergedPRs = append(report.OutOfBandMergedPRs, pr)
			}
		}
	}
	sort.Ints(report.OutOfBandMergedPRs)

	for id := range state.OpenApprovals {
		report.PendingApprovals = append(report.PendingApprovals, id)
	}
	sort.Strings(report.PendingApprovals)

	return report
}
