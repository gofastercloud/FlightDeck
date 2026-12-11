package dash

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// EnvWatchdogInterval configures the watchdog evaluation tick interval.
	EnvWatchdogInterval = "BSQ_WATCHDOG_INTERVAL"
	// DefaultWatchdogInterval is the default watchdog evaluation interval.
	DefaultWatchdogInterval = 15 * time.Second

	// EnvWatchdogMaxResets configures the maximum auto-resets before tripping the circuit breaker.
	EnvWatchdogMaxResets = "BSQ_WATCHDOG_MAX_RESETS"
	// DefaultWatchdogMaxResets is the default circuit-breaker threshold.
	DefaultWatchdogMaxResets = 3

	// EnvWatchdogBackoffBase configures the base exponential backoff after an auto-reset.
	EnvWatchdogBackoffBase = "BSQ_WATCHDOG_BACKOFF_BASE"
	// DefaultWatchdogBackoffBase is the default base exponential backoff duration.
	DefaultWatchdogBackoffBase = 30 * time.Second

	// EnvStallTimeout configures the stall threshold for working agents.
	EnvStallTimeout = "BSQ_STALL_TIMEOUT"
	// DefaultStallTimeout is the default stall threshold for working agents.
	DefaultStallTimeout = 5 * time.Minute

	// EnvStallBgTimeout configures the stall threshold for bg-cmd agents.
	EnvStallBgTimeout = "BSQ_STALL_BG_TIMEOUT"
	// DefaultStallBgTimeout is the default stall threshold for bg-cmd agents.
	DefaultStallBgTimeout = 8 * time.Minute

	watchdogBackoffMaxMultiplier = 4
	watchdogProbeGraceDivisor    = 3
)

// WatchdogState represents the lifecycle state of a monitored pane in the RFC 3.5 state machine.
type WatchdogState string

const (
	WatchdogHealthy          WatchdogState = "HEALTHY"
	WatchdogSuspect          WatchdogState = "SUSPECT"
	WatchdogProbe            WatchdogState = "PROBE"
	WatchdogAutoReset        WatchdogState = "AUTO_RESET"
	WatchdogBackoff          WatchdogState = "BACKOFF"
	WatchdogBlockedEscalated WatchdogState = "BLOCKED_ESCALATED"
)

// WatchdogConfig holds resolved thresholds and intervals for the multi-signal watchdog.
type WatchdogConfig struct {
	Interval     time.Duration
	StallAfter   time.Duration
	BgStallAfter time.Duration
	ProbeGrace   time.Duration
	ProbeTimeout time.Duration
	MaxResets    int
	BackoffBase  time.Duration
	ActiveProcs  []string
}

// ResolveStallTimeout resolves the working-agent stall threshold:
// explicit (> 0) -> BSQ_STALL_TIMEOUT -> BSQ_WATCHDOG_STALL_AFTER -> DefaultStallTimeout (5m).
func ResolveStallTimeout(explicit time.Duration, workdir string, getenv func(string) string) time.Duration {
	if explicit > 0 {
		return explicit
	}
	get := resolveDashGetenv(getenv)
	if d := resolveWatchdogDuration(EnvStallTimeout, 0, workdir, get); d > 0 {
		return d
	}
	return ResolveWatchdogStallAfter(0, workdir, get)
}

// ResolveStallBgTimeout resolves the bg-cmd stall threshold:
// explicit (> 0) -> BSQ_STALL_BG_TIMEOUT -> DefaultStallBgTimeout (8m).
func ResolveStallBgTimeout(explicit time.Duration, workdir string, getenv func(string) string) time.Duration {
	if explicit > 0 {
		return explicit
	}
	get := resolveDashGetenv(getenv)
	return resolveWatchdogDuration(EnvStallBgTimeout, DefaultStallBgTimeout, workdir, get)
}

// ResolveWatchdogConfig resolves all BSQ_WATCHDOG_* and BSQ_STALL_* settings using 3-tier precedence:
// getenv -> bsq.env / .bsq.env in workdir -> documented defaults.
func ResolveWatchdogConfig(workdir string, getenv func(string) string) WatchdogConfig {
	get := resolveDashGetenv(getenv)
	stallAfter := ResolveStallTimeout(0, workdir, get)
	bgStallAfter := ResolveStallBgTimeout(0, workdir, get)
	activeProcs := ResolveWatchdogActiveProcs(nil, workdir, get)

	interval := resolveWatchdogDuration(EnvWatchdogInterval, DefaultWatchdogInterval, workdir, get)
	backoffBase := resolveWatchdogDuration(EnvWatchdogBackoffBase, DefaultWatchdogBackoffBase, workdir, get)
	maxResets := resolveWatchdogInt(EnvWatchdogMaxResets, DefaultWatchdogMaxResets, workdir, get)

	probeGrace := stallAfter / watchdogProbeGraceDivisor
	if probeGrace <= 0 {
		probeGrace = stallAfter
	}

	return WatchdogConfig{
		Interval:     interval,
		StallAfter:   stallAfter,
		BgStallAfter: bgStallAfter,
		ProbeGrace:   probeGrace,
		ProbeTimeout: interval,
		MaxResets:    maxResets,
		BackoffBase:  backoffBase,
		ActiveProcs:  activeProcs,
	}
}

func resolveWatchdogDuration(key string, fallback time.Duration, workdir string, get func(string) string) time.Duration {
	out := fallback
	resolveDashDualCandidates(workdir, key, get, func(raw string) bool {
		if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
			out = d
			return true
		}
		return false
	})
	return out
}

func resolveWatchdogInt(key string, fallback int, workdir string, get func(string) string) int {
	out := fallback
	resolveDashDualCandidates(workdir, key, get, func(raw string) bool {
		if v, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && v > 0 {
			out = v
			return true
		}
		return false
	})
	return out
}

// BackoffDuration computes exponential backoff BackoffBase * 2^(attempt-1), capped at 4 * BackoffBase.
func BackoffDuration(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		base = DefaultWatchdogBackoffBase
	}
	if attempt <= 1 {
		return base
	}
	mult := 1 << (attempt - 1)
	if mult > watchdogBackoffMaxMultiplier {
		mult = watchdogBackoffMaxMultiplier
	}
	return base * time.Duration(mult)
}

// WatchdogSignal carries the 4 combined signals for evaluating a single pane.
type WatchdogSignal struct {
	PaneID         string
	AgentName      string
	Role           string
	Session        string
	AgentState     AgentState
	OSCState       string
	OSCTransition  time.Time
	Cursor         TailCursor
	RootPID        int
	ActiveBuild    *bool // optional test override; nil probes RootPID via HasActiveBuildDescendant
	StopFailure    bool  // Claude StopFailure hook: transitions straight to SUSPECT
	TeammateIdle   bool  // Claude TeammateIdle hook: parked idle, exempt from stall escalation
	ProbeResponded bool  // pane responded to a probe since the previous tick
}

// WatchdogPaneStatus captures the current watchdog state and metadata for one pane.
type WatchdogPaneStatus struct {
	PaneID         string        `json:"pane_id"`
	AgentName      string        `json:"agent_name,omitempty"`
	State          WatchdogState `json:"state"`
	LastTransition WatchdogState `json:"last_transition,omitempty"`
	StateSince     time.Time     `json:"state_since"`
	LastByteOffset int64         `json:"last_byte_offset"`
	LastGrowthAt   time.Time     `json:"last_growth_at,omitempty"`
	ResetCount     int           `json:"reset_count"`
	BackoffUntil   time.Time     `json:"backoff_until,omitempty"`
	EscalationCard string        `json:"escalation_card,omitempty"`
	ExemptReason   string        `json:"exempt_reason,omitempty"`
}

// WatchdogSummary aggregates watchdog state across monitored panes for Snapshot/JSON output.
type WatchdogSummary struct {
	Panes        map[string]WatchdogPaneStatus `json:"panes,omitempty"`
	BlockedPanes []string                      `json:"blocked_panes,omitempty"`
}

// WatchdogOptions configures a Watchdog instance with callbacks and an injectable clock.
type WatchdogOptions struct {
	Config     WatchdogConfig
	Now        func() time.Time
	OnProbe    func(paneID string, sig WatchdogSignal) bool
	OnReset    func(paneID string, attempt int, sig WatchdogSignal) error
	OnEscalate func(paneID string, card string, sig WatchdogSignal)
}

// Watchdog evaluates pane health using the RFC 3.5 multi-signal state machine.
type Watchdog struct {
	mu         sync.Mutex
	cfg        WatchdogConfig
	now        func() time.Time
	onProbe    func(paneID string, sig WatchdogSignal) bool
	onReset    func(paneID string, attempt int, sig WatchdogSignal) error
	onEscalate func(paneID string, card string, sig WatchdogSignal)
	panes      map[string]*WatchdogPaneStatus
}

// NewWatchdog constructs a Watchdog with defaults applied for omitted options.
func NewWatchdog(opts WatchdogOptions) *Watchdog {
	cfg := opts.Config
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultWatchdogInterval
	}
	if cfg.StallAfter <= 0 {
		cfg.StallAfter = DefaultStallTimeout
	}
	if cfg.BgStallAfter <= 0 {
		cfg.BgStallAfter = DefaultStallBgTimeout
	}
	if cfg.ProbeGrace <= 0 {
		cfg.ProbeGrace = cfg.StallAfter / watchdogProbeGraceDivisor
		if cfg.ProbeGrace <= 0 {
			cfg.ProbeGrace = cfg.StallAfter
		}
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = cfg.Interval
	}
	if cfg.MaxResets <= 0 {
		cfg.MaxResets = DefaultWatchdogMaxResets
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = DefaultWatchdogBackoffBase
	}
	if len(cfg.ActiveProcs) == 0 {
		cfg.ActiveProcs = ParseActiveProcNames(DefaultWatchdogActiveProcs)
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Watchdog{
		cfg:        cfg,
		now:        nowFn,
		onProbe:    opts.OnProbe,
		onReset:    opts.OnReset,
		onEscalate: opts.OnEscalate,
		panes:      make(map[string]*WatchdogPaneStatus),
	}
}

// Status returns a copy of the tracked WatchdogPaneStatus for paneID, if present.
func (w *Watchdog) Status(paneID string) (WatchdogPaneStatus, bool) {
	if w == nil {
		return WatchdogPaneStatus{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	st, ok := w.panes[paneID]
	if !ok {
		return WatchdogPaneStatus{}, false
	}
	return *st, true
}

// IsBlocked reports whether paneID has tripped the watchdog circuit breaker.
func (w *Watchdog) IsBlocked(paneID string) bool {
	st, ok := w.Status(paneID)
	return ok && st.State == WatchdogBlockedEscalated
}

// Clear resets the tracked watchdog state for paneID (for example after human resolution).
func (w *Watchdog) Clear(paneID string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.panes, paneID)
}

// Summary returns an immutable WatchdogSummary across all tracked panes.
func (w *Watchdog) Summary() WatchdogSummary {
	if w == nil {
		return WatchdogSummary{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := WatchdogSummary{
		Panes: make(map[string]WatchdogPaneStatus, len(w.panes)),
	}
	for id, st := range w.panes {
		out.Panes[id] = *st
		if st.State == WatchdogBlockedEscalated {
			out.BlockedPanes = append(out.BlockedPanes, id)
		}
	}
	return out
}

// Evaluate advances the state machine for a single pane using the 4 combined signals.
func (w *Watchdog) Evaluate(sig WatchdogSignal) WatchdogPaneStatus {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()
	paneID := strings.TrimSpace(sig.PaneID)
	if paneID == "" {
		paneID = strings.TrimSpace(sig.AgentName)
	}

	rec, exists := w.panes[paneID]
	if !exists {
		initialGrowth := sig.Cursor.LastGrowthAt
		if initialGrowth.IsZero() && !sig.OSCTransition.IsZero() {
			initialGrowth = sig.OSCTransition
		}
		if initialGrowth.IsZero() {
			initialGrowth = now
		}
		rec = &WatchdogPaneStatus{
			PaneID:         paneID,
			AgentName:      sig.AgentName,
			State:          WatchdogHealthy,
			StateSince:     now,
			LastByteOffset: sig.Cursor.ByteOffset,
			LastGrowthAt:   initialGrowth,
		}
		w.panes[paneID] = rec
	} else if sig.AgentName != "" {
		rec.AgentName = sig.AgentName
	}

	byteAdvanced := sig.Cursor.ByteOffset > rec.LastByteOffset ||
		(!sig.Cursor.LastGrowthAt.IsZero() && sig.Cursor.LastGrowthAt.After(rec.LastGrowthAt))
	if byteAdvanced {
		if sig.Cursor.ByteOffset > rec.LastByteOffset {
			rec.LastByteOffset = sig.Cursor.ByteOffset
		}
		if !sig.Cursor.LastGrowthAt.IsZero() {
			rec.LastGrowthAt = sig.Cursor.LastGrowthAt
		} else {
			rec.LastGrowthAt = now
		}
	}

	hasBuildProc, buildProcName := w.checkActiveBuildProc(sig)
	rec.ExemptReason = ""
	if sig.TeammateIdle {
		rec.ExemptReason = "teammate_idle"
	} else if hasBuildProc {
		if buildProcName != "" {
			rec.ExemptReason = "proc:" + buildProcName
		} else {
			rec.ExemptReason = "proc:build"
		}
	}

	stallThreshold := w.stallThresholdFor(sig.AgentState)

	switch rec.State {
	case WatchdogHealthy:
		if sig.StopFailure {
			w.transition(rec, WatchdogSuspect, now)
		} else if !sig.TeammateIdle && !hasBuildProc {
			flatSince := rec.LastGrowthAt
			if !sig.OSCTransition.IsZero() && sig.OSCTransition.After(flatSince) {
				flatSince = sig.OSCTransition
			}
			if now.Sub(flatSince) > stallThreshold {
				w.transition(rec, WatchdogSuspect, now)
			}
		}

	case WatchdogSuspect:
		if byteAdvanced || hasBuildProc || sig.TeammateIdle {
			w.transition(rec, WatchdogHealthy, now)
		} else if now.Sub(rec.StateSince) >= w.cfg.ProbeGrace {
			w.transition(rec, WatchdogProbe, now)
			responded := sig.ProbeResponded
			if !responded && w.onProbe != nil {
				responded = w.onProbe(paneID, sig)
			}
			if responded {
				w.transition(rec, WatchdogHealthy, now)
			}
		}

	case WatchdogProbe:
		if byteAdvanced || sig.ProbeResponded || hasBuildProc || sig.TeammateIdle {
			w.transition(rec, WatchdogHealthy, now)
		} else if now.Sub(rec.StateSince) >= w.cfg.ProbeTimeout {
			if rec.ResetCount >= w.cfg.MaxResets {
				card := formatWatchdogEscalationCard(paneID, sig.AgentName, rec.ResetCount, stallThreshold)
				rec.EscalationCard = card
				w.transition(rec, WatchdogBlockedEscalated, now)
				if w.onEscalate != nil {
					w.onEscalate(paneID, card, sig)
				}
			} else {
				w.transition(rec, WatchdogAutoReset, now)
				rec.ResetCount++
				if w.onReset != nil {
					_ = w.onReset(paneID, rec.ResetCount, sig)
				}
				backoff := BackoffDuration(w.cfg.BackoffBase, rec.ResetCount)
				rec.BackoffUntil = now.Add(backoff)
				w.transition(rec, WatchdogBackoff, now)
			}
		}

	case WatchdogBackoff:
		if !now.Before(rec.BackoffUntil) {
			if byteAdvanced {
				w.transition(rec, WatchdogHealthy, now)
			} else {
				w.transition(rec, WatchdogSuspect, now)
			}
		}

	case WatchdogBlockedEscalated:
		// Circuit breaker remains tripped until cleared explicitly.
	}

	return *rec
}

func (w *Watchdog) transition(rec *WatchdogPaneStatus, next WatchdogState, now time.Time) {
	rec.LastTransition = next
	rec.State = next
	rec.StateSince = now
}

func (w *Watchdog) checkActiveBuildProc(sig WatchdogSignal) (bool, string) {
	if sig.ActiveBuild != nil {
		return *sig.ActiveBuild, ""
	}
	if sig.RootPID <= 0 {
		return false, ""
	}
	matched, info, err := HasActiveBuildDescendant(sig.RootPID, w.cfg.ActiveProcs)
	if err != nil || !matched {
		return false, ""
	}
	return true, info.Comm
}

func formatWatchdogEscalationCard(paneID, agentName string, resets int, stallAfter time.Duration) string {
	target := paneID
	if agentName != "" && agentName != paneID {
		target = fmt.Sprintf("%s (%s)", paneID, agentName)
	}
	return strings.Join([]string{
		fmt.Sprintf("[escalate] watchdog circuit breaker tripped for %s after %d resets", target, resets),
		"1. Why this needs your approval: infra/scope — watchdog circuit breaker tripped (resets >= MaxResets)",
		fmt.Sprintf("2. Blast radius: pane %s, %d failed auto-resets", target, resets),
		fmt.Sprintf("3. Verification status: transcript flat > %s, probe timed out, no active build descendant", stallAfter),
		fmt.Sprintf("4. Decision needed & CTO recommendation: inspect pane %s and resolve or kill worker", paneID),
	}, "\n")
}

// AgentStateForWatchdog maps a WatchdogState to a dashboard AgentState.
func AgentStateForWatchdog(ws WatchdogState) (AgentState, bool) {
	switch ws {
	case WatchdogSuspect, WatchdogProbe:
		return StateSuspect, true
	case WatchdogAutoReset:
		return StateStalled, true
	case WatchdogBackoff:
		return StateBackoff, true
	case WatchdogBlockedEscalated:
		return StateBlocked, true
	default:
		return "", false
	}
}

func (w *Watchdog) stallThresholdFor(state AgentState) time.Duration {
	if state == StateBgCmd {
		if w.cfg.BgStallAfter > 0 {
			return w.cfg.BgStallAfter
		}
		return DefaultStallBgTimeout
	}
	if w.cfg.StallAfter > 0 {
		return w.cfg.StallAfter
	}
	return DefaultStallTimeout
}

// ApplyStallTimeouts transitions working agents flat longer than cfg.StallAfter (default 5m)
// and bg-cmd agents flat longer than cfg.BgStallAfter (default 8m) to StateStalled,
// recomputing ActiveWorkers and StalledWorkers on snap.
func ApplyStallTimeouts(snap *Snapshot, cfg WatchdogConfig, now time.Time) {
	if snap == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	stallAfter := cfg.StallAfter
	if stallAfter <= 0 {
		stallAfter = DefaultStallTimeout
	}
	bgStallAfter := cfg.BgStallAfter
	if bgStallAfter <= 0 {
		bgStallAfter = DefaultStallBgTimeout
	}

	activeWorkers := 0
	stalledWorkers := 0
	for i := range snap.Agents {
		a := &snap.Agents[i]
		switch a.State {
		case StateWorking:
			since := agentFlatSince(*a)
			if !since.IsZero() && now.Sub(since) > stallAfter {
				a.State = StateStalled
			}
		case StateBgCmd:
			since := a.BgCmdSince
			if since.IsZero() {
				since = agentFlatSince(*a)
			}
			if !since.IsZero() && now.Sub(since) > bgStallAfter {
				a.State = StateStalled
			}
		}
		if a.Role == "worker" || a.Role == "cto" {
			switch a.State {
			case StateWorking, StateBgCmd:
				activeWorkers++
			case StateStalled:
				stalledWorkers++
			}
		}
	}
	snap.ActiveWorkers = activeWorkers
	snap.StalledWorkers = stalledWorkers
}

// ApplySnapshot evaluates stall timeouts against snap using the Watchdog's config and injectable clock.
func (w *Watchdog) ApplySnapshot(snap *Snapshot) {
	if w == nil {
		ApplyStallTimeouts(snap, WatchdogConfig{}, time.Now())
		return
	}
	ApplyStallTimeouts(snap, w.cfg, w.now())
}

func agentFlatSince(a AgentSummary) time.Time {
	if !a.LastGrowthAt.IsZero() {
		return a.LastGrowthAt
	}
	return a.LastActivity
}
