package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

const (
	// EnvStallTimeout configures how long a working worker may go without
	// tool or turn activity before being marked stalled.
	EnvStallTimeout = "BSQ_STALL_TIMEOUT"

	// EnvStallBgTimeout configures how long a bg-cmd worker may go without
	// activity before being marked stalled.
	EnvStallBgTimeout = "BSQ_STALL_BG_TIMEOUT"

	// EnvStallMaxNudges configures the maximum number of automatic nudges
	// sent before escalating a stalled worker.
	EnvStallMaxNudges = "BSQ_STALL_MAX_NUDGES"

	// EnvStallNudgeCooldown configures the minimum interval between consecutive
	// automatic nudges for the same stalled worker.
	EnvStallNudgeCooldown = "BSQ_STALL_NUDGE_COOLDOWN"

	DefaultStallTimeout       = 5 * time.Minute
	DefaultStallBgTimeout     = 8 * time.Minute
	DefaultStallMaxNudges     = 2
	DefaultStallNudgeCooldown = 2 * time.Minute
)

// StallEvent describes a WORKER_STALLED or SWARM_STALLED emission.
type StallEvent struct {
	Type       ledger.EventType `json:"type"`
	Session    string           `json:"session,omitempty"`
	Worker     string           `json:"worker,omitempty"`
	Pane       string           `json:"pane,omitempty"`
	BlockID    string           `json:"block_id,omitempty"`
	Status     string           `json:"status,omitempty"`
	StalledFor time.Duration    `json:"stalled_for,omitempty"`
	Threshold  time.Duration    `json:"threshold,omitempty"`
	Workers    []string         `json:"workers,omitempty"`
	At         time.Time        `json:"at"`
	Reason     string           `json:"reason,omitempty"`
}

// StallNudge describes a bounded auto-nudge sent to the owning CoS/CTO.
type StallNudge struct {
	Session    string        `json:"session"`
	Project    string        `json:"project,omitempty"`
	Worker     string        `json:"worker"`
	Pane       string        `json:"pane,omitempty"`
	BlockID    string        `json:"block_id,omitempty"`
	Status     string        `json:"status"`
	StalledFor time.Duration `json:"stalled_for"`
	Attempt    int           `json:"attempt"`
	MaxNudges  int           `json:"max_nudges"`
	Message    string        `json:"message"`
	At         time.Time     `json:"at"`
}

// StallEscalation describes a one-shot escalation emitted after nudges are exhausted.
type StallEscalation struct {
	Session    string        `json:"session"`
	Project    string        `json:"project,omitempty"`
	Worker     string        `json:"worker,omitempty"`
	Pane       string        `json:"pane,omitempty"`
	BlockID    string        `json:"block_id,omitempty"`
	Status     string        `json:"status,omitempty"`
	StalledFor time.Duration `json:"stalled_for"`
	NudgesSent int           `json:"nudges_sent"`
	SwarmWide  bool          `json:"swarm_wide,omitempty"`
	Workers    []string      `json:"workers,omitempty"`
	Message    string        `json:"message"`
	At         time.Time     `json:"at"`
}

// WorkerActivity tracks the last observed activity and stall state for a worker.
type WorkerActivity struct {
	WorkerID     string    `json:"worker_id"`
	Session      string    `json:"session,omitempty"`
	Host         string    `json:"host,omitempty"`
	WindowID     string    `json:"window_id,omitempty"`
	BlockID      string    `json:"block_id,omitempty"`
	Pane         string    `json:"pane,omitempty"`
	Status       string    `json:"status"`
	LastActivity time.Time `json:"last_activity"`
	Stalled      bool      `json:"stalled"`
	StalledAt    time.Time `json:"stalled_at,omitempty"`
	NudgeCount   int       `json:"nudge_count"`
	LastNudgeAt  time.Time `json:"last_nudge_at,omitempty"`
	Escalated    bool      `json:"escalated"`
}

// StallEvalResult summarises one StallDetector.Evaluate pass.
type StallEvalResult struct {
	EvaluatedAt    time.Time         `json:"evaluated_at"`
	ActiveWorkers  int               `json:"active_workers"`
	StalledWorkers []string          `json:"stalled_workers,omitempty"`
	SwarmStalled   bool              `json:"swarm_stalled"`
	NudgesSent     []StallNudge      `json:"nudges_sent,omitempty"`
	Escalations    []StallEscalation `json:"escalations,omitempty"`
	Events         []StallEvent      `json:"events,omitempty"`
}

// StallDetectorOptions configures a StallDetector instance.
type StallDetectorOptions struct {
	Session        string
	Project        string
	Workdir        string
	LedgerDir      string
	WorkingTimeout time.Duration
	BgTimeout      time.Duration
	MaxNudges      *int
	NudgeCooldown  *time.Duration
	Getenv         func(string) string
	Now            func() time.Time
	OnEvent        func(StallEvent)
	NudgeFn        func(ctx context.Context, nudge StallNudge) error
	EscalateFn     func(ctx context.Context, esc StallEscalation) error
}

// StallDetector tracks per-worker activity from Rex events and .bsq/ledger.jsonl,
// detects stalled workers and swarms, sends bounded auto-nudges, and escalates
// once retries are exhausted.
type StallDetector struct {
	session        string
	project        string
	workdir        string
	ledgerDir      string
	workingTimeout time.Duration
	bgTimeout      time.Duration
	maxNudges      int
	nudgeCooldown  time.Duration
	getenv         func(string) string
	now            func() time.Time
	onEvent        func(StallEvent)
	nudgeFn        func(ctx context.Context, nudge StallNudge) error
	escalateFn     func(ctx context.Context, esc StallEscalation) error

	mu             sync.Mutex
	workers        map[string]*WorkerActivity
	swarmStalled   bool
	swarmStalledAt time.Time

	ledgerMu      sync.Mutex
	lastLedgerSeq uint64
}

// NewStallDetector constructs a StallDetector with resolved configuration defaults.
func NewStallDetector(opts StallDetectorOptions) *StallDetector {
	getenv := resolveGetenv(opts.Getenv)
	workdir := strings.TrimSpace(opts.Workdir)
	ledgerDir := strings.TrimSpace(opts.LedgerDir)
	if ledgerDir == "" && workdir != "" {
		ledgerDir = ResolveLedgerDir(workdir)
	}

	var explicitWorking *time.Duration
	if opts.WorkingTimeout > 0 {
		d := opts.WorkingTimeout
		explicitWorking = &d
	}
	workingTimeout := ResolveDurationConfig(explicitWorking, workdir, EnvStallTimeout, DefaultStallTimeout, false, getenv)

	var explicitBg *time.Duration
	if opts.BgTimeout > 0 {
		d := opts.BgTimeout
		explicitBg = &d
	}
	bgTimeout := ResolveDurationConfig(explicitBg, workdir, EnvStallBgTimeout, DefaultStallBgTimeout, false, getenv)

	var explicitMaxNudges *int64
	if opts.MaxNudges != nil {
		v := int64(*opts.MaxNudges)
		explicitMaxNudges = &v
	}
	maxNudges := int(ResolveNonNegativeInt64Config(explicitMaxNudges, workdir, EnvStallMaxNudges, DefaultStallMaxNudges, getenv))

	nudgeCooldown := ResolveDurationConfig(opts.NudgeCooldown, workdir, EnvStallNudgeCooldown, DefaultStallNudgeCooldown, true, getenv)

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = strings.TrimSpace(getenv("BSQ_SESSION"))
	}

	project := strings.TrimSpace(opts.Project)
	if project == "" {
		project = strings.TrimSpace(getenv("BSQ_PROJECT"))
	}

	escalateFn := opts.EscalateFn
	if escalateFn == nil && project != "" {
		escalateFn = defaultFleetStallEscalateFn(project, session)
	}

	return &StallDetector{
		session:        session,
		project:        project,
		workdir:        workdir,
		ledgerDir:      ledgerDir,
		workingTimeout: workingTimeout,
		bgTimeout:      bgTimeout,
		maxNudges:      maxNudges,
		nudgeCooldown:  nudgeCooldown,
		getenv:         getenv,
		now:            nowFn,
		onEvent:        opts.OnEvent,
		nudgeFn:        opts.NudgeFn,
		escalateFn:     escalateFn,
		workers:        make(map[string]*WorkerActivity),
	}
}

func defaultFleetStallEscalateFn(project, session string) func(ctx context.Context, esc StallEscalation) error {
	return func(_ context.Context, esc StallEscalation) error {
		from := strings.TrimSpace(session)
		if from == "" {
			from = strings.TrimSpace(esc.Session)
		}
		if from == "" {
			from = "bsq-stall-detector"
		}
		to := "BS-PM-" + project
		_, err := AppendFleetMessage(project, from, to, esc.Message)
		return err
	}
}

// HandleRexEvent updates per-worker activity state from a normalised RexEvent.
func (d *StallDetector) HandleRexEvent(ev RexEvent) {
	switch ev.Kind {
	case RexEventReconcile, RexEventStreamError:
		return
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = d.now()
	}

	workerID := rexEventWorkerKey(ev)
	if workerID == "" {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if ev.Kind == RexEventBlockClosed || ev.Kind == RexEventSessionRemoved {
		if ev.Kind == RexEventSessionRemoved && ev.BlockID == "" {
			for k, w := range d.workers {
				if w.Session == ev.Session {
					delete(d.workers, k)
				}
			}
			return
		}
		delete(d.workers, workerID)
		return
	}

	status := strings.ToLower(strings.TrimSpace(ev.Status))
	w, exists := d.workers[workerID]
	if !exists {
		if status == "" && ev.Kind != RexEventBlockCreated {
			return
		}
		if status == "" {
			status = "idle"
		}
		d.workers[workerID] = &WorkerActivity{
			WorkerID:     workerID,
			Session:      strings.TrimSpace(ev.Session),
			Host:         strings.TrimSpace(ev.Host),
			WindowID:     strings.TrimSpace(ev.WindowID),
			BlockID:      strings.TrimSpace(ev.BlockID),
			Pane:         strings.TrimSpace(ev.BlockID),
			Status:       status,
			LastActivity: ts,
		}
		return
	}

	if ev.Session != "" {
		w.Session = strings.TrimSpace(ev.Session)
	}
	if ev.Host != "" {
		w.Host = strings.TrimSpace(ev.Host)
	}
	if ev.WindowID != "" {
		w.WindowID = strings.TrimSpace(ev.WindowID)
	}
	if ev.BlockID != "" {
		w.BlockID = strings.TrimSpace(ev.BlockID)
		if w.Pane == "" {
			w.Pane = w.BlockID
		}
	}
	if status != "" {
		w.Status = status
	}

	if ts.After(w.LastActivity) {
		w.LastActivity = ts
	}
	clearWorkerStallState(w)
}

// RecordActivity records direct tool or turn activity for a worker.
func (d *StallDetector) RecordActivity(workerID, session, pane, status string, at time.Time) {
	key := strings.TrimSpace(workerID)
	if key == "" {
		return
	}
	if at.IsZero() {
		at = d.now()
	}
	normStatus := strings.ToLower(strings.TrimSpace(status))

	d.mu.Lock()
	defer d.mu.Unlock()

	w, exists := d.workers[key]
	if !exists {
		if normStatus == "" {
			normStatus = "working"
		}
		d.workers[key] = &WorkerActivity{
			WorkerID:     key,
			Session:      strings.TrimSpace(session),
			Pane:         strings.TrimSpace(pane),
			Status:       normStatus,
			LastActivity: at,
		}
		return
	}
	if session != "" {
		w.Session = strings.TrimSpace(session)
	}
	if pane != "" {
		w.Pane = strings.TrimSpace(pane)
	}
	if normStatus != "" {
		w.Status = normStatus
	}
	if at.After(w.LastActivity) {
		w.LastActivity = at
	}
	clearWorkerStallState(w)
}

// IngestLedgerEvents updates worker activity timestamps from ledger events.
func (d *StallDetector) IngestLedgerEvents(events []ledger.Envelope) {
	if len(events) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, ev := range events {
		if !isLedgerActivityEvent(ev.Type) {
			continue
		}
		ts := ev.TS
		if ts.IsZero() {
			ts = d.now()
		}
		workerID := ledgerEventWorkerKey(ev)
		if workerID == "" {
			continue
		}
		if w, ok := d.workers[workerID]; ok {
			if ts.After(w.LastActivity) {
				w.LastActivity = ts
				clearWorkerStallState(w)
			}
			continue
		}
		for _, w := range d.workers {
			if (ev.Pane != "" && (w.Pane == ev.Pane || w.BlockID == ev.Pane)) ||
				(ev.Pane == "" && ev.Session != "" && w.Session == ev.Session) {
				if ts.After(w.LastActivity) {
					w.LastActivity = ts
					clearWorkerStallState(w)
				}
			}
		}
	}
}

// Snapshot returns a sorted copy of all tracked worker states.
func (d *StallDetector) Snapshot() []WorkerActivity {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := make([]WorkerActivity, 0, len(d.workers))
	for _, w := range d.workers {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].WorkerID < out[j].WorkerID
	})
	return out
}

// Evaluate checks all active working and bg-cmd workers against configured stall
// thresholds, emits WORKER_STALLED and SWARM_STALLED events, sends bounded nudges,
// and escalates once retries are exhausted.
func (d *StallDetector) Evaluate(ctx context.Context) (StallEvalResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if err := d.syncLedgerActivity(); err != nil {
		return StallEvalResult{}, err
	}

	now := d.now()
	res := StallEvalResult{EvaluatedAt: now}

	var events []StallEvent
	var nudges []StallNudge
	var escalations []StallEscalation

	d.mu.Lock()
	keys := make([]string, 0, len(d.workers))
	for k := range d.workers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		w := d.workers[k]
		threshold, active := d.thresholdForStatus(w.Status)
		if !active {
			clearWorkerStallState(w)
			continue
		}
		res.ActiveWorkers++

		elapsed := now.Sub(w.LastActivity)
		if elapsed < threshold {
			continue
		}

		res.StalledWorkers = append(res.StalledWorkers, w.WorkerID)
		if !w.Stalled {
			w.Stalled = true
			w.StalledAt = now
			events = append(events, StallEvent{
				Type:       ledger.EventWorkerStalled,
				Session:    d.resolveWorkerSession(w),
				Worker:     w.WorkerID,
				Pane:       w.Pane,
				BlockID:    w.BlockID,
				Status:     w.Status,
				StalledFor: elapsed,
				Threshold:  threshold,
				At:         now,
				Reason:     fmt.Sprintf("worker %s in %s state inactive for %s (threshold %s)", w.WorkerID, w.Status, elapsed.Round(time.Second), threshold),
			})
		}

		if w.NudgeCount < d.maxNudges {
			if w.LastNudgeAt.IsZero() || now.Sub(w.LastNudgeAt) >= d.nudgeCooldown {
				w.NudgeCount++
				w.LastNudgeAt = now
				nudges = append(nudges, StallNudge{
					Session:    d.resolveWorkerSession(w),
					Project:    d.project,
					Worker:     w.WorkerID,
					Pane:       w.Pane,
					BlockID:    w.BlockID,
					Status:     w.Status,
					StalledFor: elapsed,
					Attempt:    w.NudgeCount,
					MaxNudges:  d.maxNudges,
					Message:    fmt.Sprintf("[nudge %d/%d] worker %s (%s) stalled for %s", w.NudgeCount, d.maxNudges, w.WorkerID, w.Status, elapsed.Round(time.Second)),
					At:         now,
				})
			}
		} else if !w.Escalated {
			w.Escalated = true
			escalations = append(escalations, StallEscalation{
				Session:    d.resolveWorkerSession(w),
				Project:    d.project,
				Worker:     w.WorkerID,
				Pane:       w.Pane,
				BlockID:    w.BlockID,
				Status:     w.Status,
				StalledFor: elapsed,
				NudgesSent: w.NudgeCount,
				Message:    fmt.Sprintf("[escalate] worker %s (%s) stalled for %s after %d nudges", w.WorkerID, w.Status, elapsed.Round(time.Second), w.NudgeCount),
				At:         now,
			})
		}
	}

	if res.ActiveWorkers > 0 && len(res.StalledWorkers) == res.ActiveWorkers {
		res.SwarmStalled = true
		if !d.swarmStalled {
			d.swarmStalled = true
			d.swarmStalledAt = now
			workersCopy := append([]string(nil), res.StalledWorkers...)
			events = append(events, StallEvent{
				Type:    ledger.EventSwarmStalled,
				Session: d.session,
				Workers: workersCopy,
				At:      now,
				Reason:  fmt.Sprintf("all %d active workers stalled: %s", res.ActiveWorkers, strings.Join(workersCopy, ", ")),
			})
		}
	} else {
		d.swarmStalled = false
		d.swarmStalledAt = time.Time{}
	}
	d.mu.Unlock()

	res.Events = events
	res.NudgesSent = nudges
	res.Escalations = escalations

	if len(events) > 0 {
		if err := d.appendStallEventsToLedger(events); err != nil {
			return res, err
		}
		if d.onEvent != nil {
			for _, ev := range events {
				d.onEvent(ev)
			}
		}
	}

	var actionErrs []error
	if d.nudgeFn != nil {
		for _, n := range nudges {
			if err := d.nudgeFn(ctx, n); err != nil {
				actionErrs = append(actionErrs, err)
			}
		}
	}

	if d.escalateFn != nil {
		for _, esc := range escalations {
			if err := d.escalateFn(ctx, esc); err != nil {
				actionErrs = append(actionErrs, err)
			}
		}
	}

	return res, errors.Join(actionErrs...)
}

func (d *StallDetector) thresholdForStatus(status string) (time.Duration, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "working":
		return d.workingTimeout, true
	case "bg-cmd":
		return d.bgTimeout, true
	default:
		return 0, false
	}
}

func (d *StallDetector) resolveWorkerSession(w *WorkerActivity) string {
	if w.Session != "" {
		return w.Session
	}
	return d.session
}

func (d *StallDetector) syncLedgerActivity() error {
	if d.ledgerDir == "" {
		return nil
	}
	ledgerFile := filepath.Join(d.ledgerDir, "ledger.jsonl")
	if _, err := os.Stat(ledgerFile); os.IsNotExist(err) {
		return nil
	}

	d.ledgerMu.Lock()
	defer d.ledgerMu.Unlock()

	store, _, err := d.openLedgerLocked()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	tail, err := store.Tail(d.lastLedgerSeq, 0)
	if err != nil {
		return err
	}
	if tail.LastSeq > d.lastLedgerSeq {
		d.lastLedgerSeq = tail.LastSeq
	}
	d.IngestLedgerEvents(tail.Events)
	return nil
}

func (d *StallDetector) appendStallEventsToLedger(events []StallEvent) error {
	if d.ledgerDir == "" || len(events) == 0 {
		return nil
	}

	d.ledgerMu.Lock()
	defer d.ledgerMu.Unlock()

	store, _, err := d.openLedgerLocked()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	for _, ev := range events {
		raw, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("marshal %s payload: %w", ev.Type, err)
		}
		appended, err := store.Append(ledger.Envelope{
			TS:      ev.At,
			Type:    ev.Type,
			Session: ev.Session,
			Pane:    ev.Pane,
			TaskID:  ev.Worker,
			Payload: raw,
		})
		if err != nil {
			return fmt.Errorf("append %s to ledger: %w", ev.Type, err)
		}
		if appended.Seq > d.lastLedgerSeq {
			d.lastLedgerSeq = appended.Seq
		}
	}
	return nil
}

func (d *StallDetector) openLedgerLocked() (*ledger.Store, ledger.RepairReport, error) {
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", d.workdir, EnvLedgerFsync, DefaultLedgerFsync, d.getenv))
	compactEvery := int(ResolveInt64Config(0, d.workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, d.getenv))
	return ledger.Open(ledger.Options{
		Dir:          d.ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
		Now:          d.now,
	})
}

func clearWorkerStallState(w *WorkerActivity) {
	w.Stalled = false
	w.StalledAt = time.Time{}
	w.NudgeCount = 0
	w.LastNudgeAt = time.Time{}
	w.Escalated = false
}

func rexEventWorkerKey(ev RexEvent) string {
	sess := strings.TrimSpace(ev.Session)
	blk := strings.TrimSpace(ev.BlockID)
	if sess != "" && blk != "" {
		return sess + "/" + blk
	}
	if blk != "" {
		return blk
	}
	return sess
}

func ledgerEventWorkerKey(ev ledger.Envelope) string {
	sess := strings.TrimSpace(ev.Session)
	pane := strings.TrimSpace(ev.Pane)
	if sess != "" && pane != "" {
		return sess + "/" + pane
	}
	if pane != "" {
		return pane
	}
	return sess
}

func isLedgerActivityEvent(t ledger.EventType) bool {
	switch t {
	case ledger.EventBuilderHeartbeat,
		ledger.EventTurnCompleted,
		ledger.EventWorktreeCreated,
		ledger.EventWaveDispatched,
		ledger.EventCriticVerdict,
		ledger.EventMQEnqueued,
		ledger.EventPRMerged:
		return true
	default:
		return false
	}
}
