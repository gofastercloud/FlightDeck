package dash

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

// StatusEmitter emits diff-based Rex OSC 7501 hierarchical status records
// for a FlightDeck dashboard Snapshot.
type StatusEmitter struct {
	w           io.Writer
	now         func() time.Time
	prev        map[string]string
	prevStates  map[string]string
	transitions map[string]time.Time
}

// NewStatusEmitter creates a StatusEmitter writing OSC 7501 sequences to w.
func NewStatusEmitter(w io.Writer) *StatusEmitter {
	return NewStatusEmitterWithClock(w, time.Now)
}

// NewStatusEmitterWithClock creates a StatusEmitter using the supplied clock
// for recording state transition timestamps.
func NewStatusEmitterWithClock(w io.Writer, now func() time.Time) *StatusEmitter {
	if now == nil {
		now = time.Now
	}
	return &StatusEmitter{
		w:           w,
		now:         now,
		prev:        make(map[string]string),
		prevStates:  make(map[string]string),
		transitions: make(map[string]time.Time),
	}
}

// TransitionTime returns the timestamp when record id last entered its current OSC state.
func (e *StatusEmitter) TransitionTime(id string) (time.Time, bool) {
	if e == nil {
		return time.Time{}, false
	}
	ts, ok := e.transitions[id]
	return ts, ok
}

// Emit diffs the current Snapshot against previously emitted records and writes
// only added, changed, or cleared OSC 7501 sequences.
func (e *StatusEmitter) Emit(snap Snapshot) {
	if e == nil || e.w == nil {
		return
	}

	next, nextStates := buildStatusRecordsWithStates(snap)

	nowFn := e.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	if e.prevStates == nil {
		e.prevStates = make(map[string]string)
	}
	if e.transitions == nil {
		e.transitions = make(map[string]time.Time)
	}

	var out strings.Builder

	// 1. Clear records that disappeared or were killed (sorted for determinism).
	var removed []string
	for id := range e.prev {
		if id == "" {
			continue
		}
		if _, ok := next[id]; !ok {
			removed = append(removed, id)
		}
	}
	sort.Strings(removed)
	ctoCleared := false
	for _, id := range removed {
		delete(e.prevStates, id)
		delete(e.transitions, id)
		if id == "cto" {
			ctoCleared = true
		} else if ctoCleared && strings.HasPrefix(id, "cto/") {
			// Clearing id=cto removes all records beneath it.
			continue
		}
		out.WriteString(rexosc.FormatClear(id))
	}

	for id, st := range nextStates {
		if prevSt, ok := e.prevStates[id]; !ok || prevSt != st {
			e.transitions[id] = now
		}
	}

	// 2. Emit added or changed records in hierarchical order: root, cto, workers, approval.
	orderedKeys := make([]string, 0, len(next))
	if _, ok := next[""]; ok {
		orderedKeys = append(orderedKeys, "")
	}
	if _, ok := next["cto"]; ok {
		orderedKeys = append(orderedKeys, "cto")
	}
	var workerKeys []string
	for k := range next {
		if strings.HasPrefix(k, "cto/") {
			workerKeys = append(workerKeys, k)
		}
	}
	sort.Strings(workerKeys)
	orderedKeys = append(orderedKeys, workerKeys...)
	if _, ok := next["approval"]; ok {
		orderedKeys = append(orderedKeys, "approval")
	}

	for _, k := range orderedKeys {
		seq := next[k]
		if e.prev[k] != seq {
			out.WriteString(seq)
		}
	}

	if out.Len() > 0 {
		_, _ = io.WriteString(e.w, out.String())
	}
	e.prev = next
	e.prevStates = nextStates
}

// ClearAll emits a root clear sequence and resets tracked state.
func (e *StatusEmitter) ClearAll() {
	if e == nil || e.w == nil {
		return
	}
	_, _ = io.WriteString(e.w, rexosc.FormatClear(""))
	e.prev = make(map[string]string)
	e.prevStates = make(map[string]string)
	e.transitions = make(map[string]time.Time)
}

func buildStatusRecords(snap Snapshot) map[string]string {
	records, _ := buildStatusRecordsWithStates(snap)
	return records
}

func buildStatusRecordsWithStates(snap Snapshot) (map[string]string, map[string]string) {
	records := make(map[string]string)
	states := make(map[string]string)

	activeCount := 0
	waitingCount := 0
	for _, a := range snap.Agents {
		if a.Role != "cto" && a.Role != "worker" {
			continue
		}
		switch a.State {
		case StateWorking, StateBgCmd:
			activeCount++
		case StateWaiting, StateIdle:
			waitingCount++
		}
	}
	if snap.ActiveWorkers > activeCount {
		activeCount = snap.ActiveWorkers
	}
	if snap.WaitingWorkers > waitingCount {
		waitingCount = snap.WaitingWorkers
	}

	rootState := "idle"
	rootMsg := "idle"
	if activeCount > 0 {
		rootState = "working"
		if waitingCount > 0 {
			rootMsg = fmt.Sprintf("%d active, %d waiting", activeCount, waitingCount)
		} else {
			rootMsg = fmt.Sprintf("%d active", activeCount)
		}
	} else if waitingCount > 0 {
		rootMsg = fmt.Sprintf("idle (%d waiting)", waitingCount)
	}

	rootTitle := strings.TrimSpace(snap.SwarmTitle)
	if rootTitle == "" {
		rootTitle = "FlightDeck"
	}
	records[""] = rexosc.FormatStatus(rexosc.StatusRecord{
		State: rootState,
		App:   "flightdeck",
		Title: rootTitle,
		Msg:   rootMsg,
	})
	states[""] = rootState

	blockedByWatchdog := make(map[string]bool)
	if snap.Watchdog != nil {
		for _, pane := range snap.Watchdog.BlockedPanes {
			blockedByWatchdog[pane] = true
		}
		for id, st := range snap.Watchdog.Panes {
			if st.State == WatchdogBlockedEscalated {
				blockedByWatchdog[id] = true
			}
		}
	}

	for _, a := range snap.Agents {
		if a.State == StateKilled {
			continue
		}
		var id string
		switch a.Role {
		case "cto":
			id = "cto"
		case "worker":
			id = "cto/" + rexosc.SanitiseIDSegment(a.Name)
		default:
			continue
		}
		title := strings.TrimSpace(a.Name)
		if title == "" {
			title = id
		}
		oscState := mapAgentOSCState(a.State)
		oscKind := ""
		if a.State == StateBlocked || a.WatchdogState == WatchdogBlockedEscalated || blockedByWatchdog[id] || blockedByWatchdog[a.ID] || blockedByWatchdog[a.Name] {
			oscState = "blocked"
			oscKind = "permission"
		}
		records[id] = rexosc.FormatStatus(rexosc.StatusRecord{
			State: oscState,
			Kind:  oscKind,
			ID:    id,
			App:   "flightdeck",
			Title: title,
			Msg:   agentStatusMsg(a),
		})
		states[id] = oscState
	}

	if snap.ActiveEscalation != nil {
		msg := strings.TrimSpace(snap.ActiveEscalation.Reason)
		if agent := strings.TrimSpace(snap.ActiveEscalation.Agent); agent != "" {
			if msg != "" {
				msg = agent + ": " + msg
			} else {
				msg = agent
			}
		}
		if msg == "" {
			msg = "Escalation active"
		}
		records["approval"] = rexosc.FormatStatus(rexosc.StatusRecord{
			State: "blocked",
			Kind:  "permission",
			ID:    "approval",
			App:   "flightdeck",
			Title: "Approval needed",
			Msg:   msg,
		})
		states["approval"] = "blocked"
	}

	return records, states
}

func mapAgentOSCState(s AgentState) string {
	switch s {
	case StateWorking, StateBgCmd:
		return "working"
	case StateBlocked:
		return "blocked"
	case StateError:
		return "error"
	default:
		return "idle"
	}
}

func agentStatusMsg(a AgentSummary) string {
	if a.State == StateBgCmd {
		if s := strings.TrimSpace(a.BgCmdDesc); s != "" {
			return s
		}
	}
	for _, candidate := range []string{a.LastAction, a.Task, a.LastBoardPost} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s
		}
	}
	return ""
}
