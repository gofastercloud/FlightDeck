// Package ledger implements a pure-stdlib, crash-durable append-only run ledger
// with sibling-lock Flock coordination, IEEE CRC32 integrity verification,
// torn-tail repair, atomic snapshot compaction, and deterministic reconciliation.
package ledger

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	// CurrentSchemaVersion is the snapshot schema version written by this package.
	CurrentSchemaVersion = 1

	// DefaultCompactEvery is the default number of appended events between
	// automatic snapshot compactions.
	DefaultCompactEvery = 500

	// DefaultRecentEventsLimit is the maximum number of recent events retained
	// in SnapshotState.RecentEvents.
	DefaultRecentEventsLimit = 50

	ledgerFileName   = "ledger.jsonl"
	lockFileName     = "ledger.jsonl.lock"
	snapshotFileName = "ledger.snapshot.json"
	rotatedFileName  = "ledger.jsonl.1"
)

// EventType identifies the kind of event recorded in the run ledger.
type EventType string

const (
	EventSessionStarted           EventType = "SESSION_STARTED"
	EventWaveDispatched           EventType = "WAVE_DISPATCHED"
	EventWorktreeCreated          EventType = "WORKTREE_CREATED"
	EventBuilderHeartbeat         EventType = "BUILDER_HEARTBEAT"
	EventCriticVerdict            EventType = "CRITIC_VERDICT"
	EventMQEnqueued               EventType = "MQ_ENQUEUED"
	EventPRMerged                 EventType = "PR_MERGED"
	EventPaneReset                EventType = "PANE_RESET"
	EventEscalationOpened         EventType = "ESCALATION_OPENED"
	EventApprovalOpened           EventType = "APPROVAL_OPENED"
	EventApprovalResolved         EventType = "APPROVAL_RESOLVED"
	EventSnapshotCompacted        EventType = "SNAPSHOT_COMPACTED"
	EventTurnCompleted            EventType = "TURN_COMPLETED"
	EventWatchEvent               EventType = "WATCH_EVENT"
	EventWatchDispatched          EventType = "WATCH_DISPATCHED"
	EventOrderTriggered           EventType = "ORDER_TRIGGERED"
	EventOrderCompleted           EventType = "ORDER_COMPLETED"
	EventBranchDeleted            EventType = "BRANCH_DELETED"
	EventWorktreeCleaned          EventType = "WORKTREE_CLEANED"
	EventCleanupDeferred          EventType = "CLEANUP_DEFERRED"
	EventCleanupThresholdExceeded EventType = "CLEANUP_THRESHOLD_EXCEEDED"
	EventWorkerStalled            EventType = "WORKER_STALLED"
	EventSwarmStalled             EventType = "SWARM_STALLED"
	EventOrchestratorReset        EventType = "ORCHESTRATOR_RESET"
)

// UsageAttribution records token usage and estimated API-equivalent cost for
// a ledger event across backends, providers, and credential modes.
type UsageAttribution struct {
	Backend          string `json:"backend"`            // "agy" | "claude" | "acp"
	Provider         string `json:"provider,omitempty"` // "anthropic" | "vertex" | "google-ai" | "openrouter"
	Model            string `json:"model"`
	CredentialMode   string `json:"credential_mode,omitempty"` // "local_sub" | "byok" | "managed_router"
	InputTokens      int64  `json:"input_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	EstCostMicrosUSD int64  `json:"est_cost_micros_usd,omitempty"`
}

// Envelope is the canonical JSONL record persisted in ledger.jsonl.
type Envelope struct {
	Seq     uint64            `json:"seq"`
	TS      time.Time         `json:"ts"`
	Type    EventType         `json:"type"`
	Session string            `json:"session"`
	Pane    string            `json:"pane,omitempty"`
	TaskID  string            `json:"task_id,omitempty"`
	CRC32   string            `json:"crc32"`
	Payload json.RawMessage   `json:"payload"`
	Usage   *UsageAttribution `json:"usage,omitempty"`
}

// FsyncPolicy controls when Append calls f.Sync() on ledger.jsonl.
type FsyncPolicy string

const (
	FsyncAlways   FsyncPolicy = "always"
	FsyncCritical FsyncPolicy = "critical"
	FsyncNever    FsyncPolicy = "never"
)

// ParseFsyncPolicy parses a string into an FsyncPolicy, defaulting to FsyncAlways
// for empty or unrecognised values.
func ParseFsyncPolicy(raw string) FsyncPolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(FsyncAlways):
		return FsyncAlways
	case string(FsyncCritical):
		return FsyncCritical
	case string(FsyncNever):
		return FsyncNever
	default:
		return FsyncAlways
	}
}

// IsCriticalEvent reports whether an event type requires an immediate fsync
// under FsyncCritical. All events except heartbeats and worktree creation
// are treated as critical.
func IsCriticalEvent(t EventType) bool {
	switch t {
	case EventBuilderHeartbeat, EventWorktreeCreated:
		return false
	default:
		return true
	}
}

// Options configures a ledger Store.
type Options struct {
	Dir                string
	Fsync              FsyncPolicy
	CompactEvery       int
	DisableAutoCompact bool
	Now                func() time.Time
}

// Diagnostic describes a non-fatal mid-file corruption skipped during scanning.
type Diagnostic struct {
	Line   int    `json:"line"`
	Offset int64  `json:"offset"`
	Reason string `json:"reason"`
}

// RepairReport summarises any torn-tail repair or mid-file diagnostics observed
// while opening a Store.
type RepairReport struct {
	Repaired       bool         `json:"repaired"`
	BackupPath     string       `json:"backup_path,omitempty"`
	TruncatedBytes int64        `json:"truncated_bytes,omitempty"`
	Diagnostics    []Diagnostic `json:"diagnostics,omitempty"`
}

// WorktreeState records a worktree tracked by the ledger.
type WorktreeState struct {
	Path   string `json:"path"`
	Branch string `json:"branch,omitempty"`
	Pane   string `json:"pane,omitempty"`
	TaskID string `json:"task_id,omitempty"`
}

// MQEntry records a pull request enqueued in the merge queue.
type MQEntry struct {
	PR     int    `json:"pr"`
	Branch string `json:"branch,omitempty"`
	TaskID string `json:"task_id,omitempty"`
}

// MergedPRInfo records a pull request that has been merged.
type MergedPRInfo struct {
	PR       int       `json:"pr"`
	SHA      string    `json:"sha,omitempty"`
	MergedAt time.Time `json:"merged_at,omitempty"`
}

// EscalationInfo records an escalation opened during execution.
type EscalationInfo struct {
	ID       string `json:"id"`
	Pane     string `json:"pane,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Kind     string `json:"kind,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// WatchEventPayload records a proactive watcher observation or dispatch.
type WatchEventPayload struct {
	EventKey string `json:"event_key"`
	Kind     string `json:"kind"`
	Repo     string `json:"repo"`
	Number   int    `json:"number,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
	Error    string `json:"error,omitempty"`
}

// OrderRunPayload records a declarative maintenance order trigger or completion.
type OrderRunPayload struct {
	OrderName  string `json:"order_name"`
	Kind       string `json:"kind"`
	Repo       string `json:"repo,omitempty"`
	Status     string `json:"status,omitempty"`
	Summary    string `json:"summary,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ApprovalInfo records a durable approval request opened via IPC, hook, ACP,
// or escalation.
type ApprovalInfo struct {
	ID       string    `json:"id"`
	DedupKey string    `json:"dedup_key,omitempty"`
	Channel  string    `json:"channel,omitempty"`
	Host     string    `json:"host,omitempty"`
	Session  string    `json:"session,omitempty"`
	Pane     string    `json:"pane,omitempty"`
	Kind     string    `json:"kind,omitempty"`
	Title    string    `json:"title,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	HeadSHA  string    `json:"head_sha,omitempty"`
	OpenedAt time.Time `json:"opened_at,omitempty"`
	Revision uint64    `json:"revision,omitempty"`
}

// ApprovalResolvedPayload records an approval resolution stamped with the
// approving human's Principal and biometric verification state.
type ApprovalResolvedPayload struct {
	ApprovalID        string   `json:"approval_id"`
	Channel           string   `json:"channel,omitempty"`
	Action            string   `json:"action"`
	Resolution        string   `json:"resolution,omitempty"`
	ResolvedVia       string   `json:"resolved_via,omitempty"`
	HeadSHA           string   `json:"head_sha,omitempty"`
	PRNumber          int      `json:"pr_number,omitempty"`
	OrgID             string   `json:"org_id,omitempty"`
	UserID            string   `json:"user_id,omitempty"`
	Email             string   `json:"email,omitempty"`
	Roles             []string `json:"roles,omitempty"`
	Groups            []string `json:"groups,omitempty"`
	BiometricVerified bool     `json:"biometric_verified"`
}

// SnapshotState is the materialised state folded from ledger events.
type SnapshotState struct {
	SchemaVersion     int                                `json:"schema_version"`
	LastSeq           uint64                             `json:"last_seq"`
	CompactedAt       time.Time                          `json:"compacted_at,omitempty"`
	Session           string                             `json:"session,omitempty"`
	ActiveWave        string                             `json:"active_wave,omitempty"`
	Worktrees         map[string]WorktreeState           `json:"worktrees,omitempty"`
	LastVerdicts      map[string]json.RawMessage         `json:"last_verdicts,omitempty"`
	MQEnqueued        map[int]MQEntry                    `json:"mq_enqueued,omitempty"`
	MergedPRs         map[int]MergedPRInfo               `json:"merged_prs,omitempty"`
	OpenEscalations   map[string]EscalationInfo          `json:"open_escalations,omitempty"`
	OpenApprovals     map[string]ApprovalInfo            `json:"open_approvals,omitempty"`
	ResolvedApprovals map[string]ApprovalResolvedPayload `json:"resolved_approvals,omitempty"`
	ApprovalRevision  uint64                             `json:"approval_revision,omitempty"`
	PaneResets        map[string]int                     `json:"pane_resets,omitempty"`
	ExpectedPanes     map[string]bool                    `json:"expected_panes,omitempty"`
	RecentEvents      []Envelope                         `json:"recent_events,omitempty"`
}

// TailResult is returned by Store.Tail for incremental FD-PM synchronisation.
type TailResult struct {
	Events        []Envelope `json:"events"`
	LastSeq       uint64     `json:"last_seq"`
	NeedsSnapshot bool       `json:"needs_snapshot"`
}
