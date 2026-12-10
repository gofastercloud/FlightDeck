package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ApplyEvent folds a single Envelope deterministically into state.
func ApplyEvent(state *SnapshotState, ev Envelope) {
	if state == nil {
		return
	}
	if state.SchemaVersion == 0 {
		state.SchemaVersion = CurrentSchemaVersion
	}
	if ev.Seq > state.LastSeq {
		state.LastSeq = ev.Seq
	}
	if state.Session == "" && ev.Session != "" {
		state.Session = ev.Session
	}
	if state.Worktrees == nil {
		state.Worktrees = make(map[string]WorktreeState)
	}
	if state.LastVerdicts == nil {
		state.LastVerdicts = make(map[string]json.RawMessage)
	}
	if state.MQEnqueued == nil {
		state.MQEnqueued = make(map[int]MQEntry)
	}
	if state.MergedPRs == nil {
		state.MergedPRs = make(map[int]MergedPRInfo)
	}
	if state.OpenEscalations == nil {
		state.OpenEscalations = make(map[string]EscalationInfo)
	}
	if state.OpenApprovals == nil {
		state.OpenApprovals = make(map[string]ApprovalInfo)
	}
	if state.ResolvedApprovals == nil {
		state.ResolvedApprovals = make(map[string]ApprovalResolvedPayload)
	}
	if state.PaneResets == nil {
		state.PaneResets = make(map[string]int)
	}
	if state.ExpectedPanes == nil {
		state.ExpectedPanes = make(map[string]bool)
	}

	if ev.Pane != "" {
		state.ExpectedPanes[ev.Pane] = true
	}

	switch ev.Type {
	case EventSessionStarted:
		var p struct {
			Session string   `json:"session"`
			Pane    string   `json:"pane"`
			Panes   []string `json:"panes"`
		}
		if unmarshalPayload(ev.Payload, &p) {
			if p.Session != "" {
				state.Session = p.Session
			}
			if p.Pane != "" {
				state.ExpectedPanes[p.Pane] = true
			}
			for _, pane := range p.Panes {
				if pane != "" {
					state.ExpectedPanes[pane] = true
				}
			}
		}

	case EventWaveDispatched:
		var p struct {
			WaveID string   `json:"wave_id"`
			Wave   string   `json:"wave"`
			Panes  []string `json:"panes"`
		}
		if unmarshalPayload(ev.Payload, &p) {
			if p.WaveID != "" {
				state.ActiveWave = p.WaveID
			} else if p.Wave != "" {
				state.ActiveWave = p.Wave
			} else if ev.TaskID != "" {
				state.ActiveWave = ev.TaskID
			}
			for _, pane := range p.Panes {
				if pane != "" {
					state.ExpectedPanes[pane] = true
				}
			}
		} else if ev.TaskID != "" {
			state.ActiveWave = ev.TaskID
		}

	case EventWorktreeCreated:
		var p struct {
			Path     string `json:"path"`
			Worktree string `json:"worktree"`
			Branch   string `json:"branch"`
			Pane     string `json:"pane"`
			TaskID   string `json:"task_id"`
		}
		if unmarshalPayload(ev.Payload, &p) {
			wtPath := p.Path
			if wtPath == "" {
				wtPath = p.Worktree
			}
			if wtPath != "" {
				pane := p.Pane
				if pane == "" {
					pane = ev.Pane
				}
				taskID := p.TaskID
				if taskID == "" {
					taskID = ev.TaskID
				}
				state.Worktrees[wtPath] = WorktreeState{
					Path:   wtPath,
					Branch: p.Branch,
					Pane:   pane,
					TaskID: taskID,
				}
			}
		}

	case EventCriticVerdict:
		key := ev.TaskID
		if key == "" {
			key = ev.Pane
		}
		if key == "" {
			key = "default"
		}
		if len(ev.Payload) > 0 {
			cp := make([]byte, len(ev.Payload))
			copy(cp, ev.Payload)
			state.LastVerdicts[key] = cp
		}

	case EventMQEnqueued:
		var p struct {
			PR       int    `json:"pr"`
			PRNumber int    `json:"pr_number"`
			Branch   string `json:"branch"`
			TaskID   string `json:"task_id"`
		}
		if unmarshalPayload(ev.Payload, &p) {
			pr := p.PR
			if pr == 0 {
				pr = p.PRNumber
			}
			if pr > 0 {
				taskID := p.TaskID
				if taskID == "" {
					taskID = ev.TaskID
				}
				state.MQEnqueued[pr] = MQEntry{
					PR:     pr,
					Branch: p.Branch,
					TaskID: taskID,
				}
			}
		}

	case EventPRMerged:
		var p struct {
			PR       int       `json:"pr"`
			PRNumber int       `json:"pr_number"`
			SHA      string    `json:"sha"`
			MergedAt time.Time `json:"merged_at"`
		}
		if unmarshalPayload(ev.Payload, &p) {
			pr := p.PR
			if pr == 0 {
				pr = p.PRNumber
			}
			if pr > 0 {
				delete(state.MQEnqueued, pr)
				mergedAt := p.MergedAt
				if mergedAt.IsZero() {
					mergedAt = ev.TS
				}
				state.MergedPRs[pr] = MergedPRInfo{
					PR:       pr,
					SHA:      p.SHA,
					MergedAt: mergedAt,
				}
			}
		}

	case EventPaneReset:
		pane := ev.Pane
		if pane == "" {
			var p struct {
				Pane string `json:"pane"`
			}
			if unmarshalPayload(ev.Payload, &p) {
				pane = p.Pane
			}
		}
		if pane != "" {
			state.PaneResets[pane]++
		}

	case EventEscalationOpened:
		var p struct {
			ID     string `json:"id"`
			Pane   string `json:"pane"`
			Reason string `json:"reason"`
		}
		_ = unmarshalPayload(ev.Payload, &p)
		id := p.ID
		if id == "" {
			id = ev.TaskID
		}
		if id == "" {
			id = ev.Pane
		}
		if id == "" {
			id = fmt.Sprintf("seq-%d", ev.Seq)
		}
		pane := p.Pane
		if pane == "" {
			pane = ev.Pane
		}
		state.OpenEscalations[id] = EscalationInfo{
			ID:     id,
			Pane:   pane,
			Reason: p.Reason,
		}

	case EventApprovalOpened:
		var info ApprovalInfo
		_ = unmarshalPayload(ev.Payload, &info)
		if info.ID == "" {
			info.ID = ev.TaskID
		}
		if info.ID == "" {
			info.ID = ev.Pane
		}
		if info.ID == "" {
			info.ID = fmt.Sprintf("seq-%d", ev.Seq)
		}
		if info.Session == "" {
			info.Session = ev.Session
		}
		if info.Pane == "" {
			info.Pane = ev.Pane
		}
		if info.OpenedAt.IsZero() {
			info.OpenedAt = ev.TS
		}
		if _, alreadyResolved := state.ResolvedApprovals[info.ID]; !alreadyResolved {
			state.ApprovalRevision++
			info.Revision = state.ApprovalRevision
			state.OpenApprovals[info.ID] = info
		}

	case EventApprovalResolved:
		var p ApprovalResolvedPayload
		_ = unmarshalPayload(ev.Payload, &p)
		id := p.ApprovalID
		if id == "" {
			id = ev.TaskID
		}
		if id == "" {
			id = ev.Pane
		}
		if id != "" {
			p.ApprovalID = id
			state.ApprovalRevision++
			delete(state.OpenApprovals, id)
			delete(state.OpenEscalations, id)
			state.ResolvedApprovals[id] = p
		}

	case EventSnapshotCompacted:
		if !ev.TS.IsZero() {
			state.CompactedAt = ev.TS
		}
	}

	state.RecentEvents = append(state.RecentEvents, ev)
	if len(state.RecentEvents) > DefaultRecentEventsLimit {
		excess := len(state.RecentEvents) - DefaultRecentEventsLimit
		state.RecentEvents = append([]Envelope(nil), state.RecentEvents[excess:]...)
	}
}

// Compact folds ledger.jsonl into ledger.snapshot.json atomically, rotates
// ledger.jsonl to ledger.jsonl.1, and records a SNAPSHOT_COMPACTED marker.
func (s *Store) Compact() (SnapshotState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_EX); err != nil {
		return SnapshotState{}, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	return s.compactLocked()
}

func (s *Store) compactLocked() (SnapshotState, error) {
	state, err := s.readSnapshotLocked()
	if err != nil {
		return SnapshotState{}, err
	}

	events, _, err := s.readAllLocked()
	if err != nil {
		return SnapshotState{}, err
	}

	for _, ev := range events {
		if ev.Seq > state.LastSeq {
			ApplyEvent(&state, ev)
		}
	}

	now := s.now().UTC()
	state.CompactedAt = now
	compactedUpTo := state.LastSeq

	snapBytes, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: marshal snapshot: %w", err)
	}
	snapBytes = append(snapBytes, '\n')

	tmpFile, err := os.CreateTemp(s.opts.Dir, "ledger.snapshot.*.tmp")
	if err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: create snapshot temp: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	if err := tmpFile.Chmod(0o640); err != nil {
		cleanupTmp()
		return SnapshotState{}, fmt.Errorf("ledger: chmod snapshot temp: %w", err)
	}
	if _, err := tmpFile.Write(snapBytes); err != nil {
		cleanupTmp()
		return SnapshotState{}, fmt.Errorf("ledger: write snapshot temp: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		cleanupTmp()
		return SnapshotState{}, fmt.Errorf("ledger: sync snapshot temp: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return SnapshotState{}, fmt.Errorf("ledger: close snapshot temp: %w", err)
	}
	if err := os.Rename(tmpPath, s.snapshotPath); err != nil {
		_ = os.Remove(tmpPath)
		return SnapshotState{}, fmt.Errorf("ledger: rename snapshot: %w", err)
	}
	if err := syncDir(s.opts.Dir); err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: sync dir after snapshot: %w", err)
	}

	rotatedPath := filepath.Join(s.opts.Dir, rotatedFileName)
	if err := os.Rename(s.ledgerPath, rotatedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return SnapshotState{}, fmt.Errorf("ledger: rotate ledger: %w", err)
	}

	payload, err := json.Marshal(struct {
		CompactedUpToSeq uint64 `json:"compacted_up_to_seq"`
		RotatedFile      string `json:"rotated_file"`
	}{
		CompactedUpToSeq: compactedUpTo,
		RotatedFile:      rotatedFileName,
	})
	if err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: marshal compact payload: %w", err)
	}

	marker := Envelope{
		Seq:     compactedUpTo + 1,
		TS:      now,
		Type:    EventSnapshotCompacted,
		Session: state.Session,
		Payload: payload,
	}
	crc, err := computeEnvelopeCRC(marker)
	if err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: crc compact marker: %w", err)
	}
	marker.CRC32 = crc

	markerLine, err := json.Marshal(marker)
	if err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: marshal compact marker: %w", err)
	}
	markerLine = append(markerLine, '\n')

	if err := writeFileSync(s.ledgerPath, markerLine, 0o640); err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: write fresh ledger: %w", err)
	}
	if err := syncDir(s.opts.Dir); err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: sync dir after rotate: %w", err)
	}

	s.lastSeq = marker.Seq
	s.eventsSinceCompact = 0

	return state, nil
}

func unmarshalPayload(raw json.RawMessage, dst any) bool {
	if len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}
