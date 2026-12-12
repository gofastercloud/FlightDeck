// Package ledger provides a thin, stable, zero-external-dependency public API
// for the crash-durable, Flock-coordinated JSONL run ledger.
package ledger

import "github.com/gofastercloud/bordersquirrel/internal/ledger"

// Store manages an append-only, crash-durable JSONL run ledger and snapshot.
type Store = ledger.Store

// Options configures a ledger Store.
type Options = ledger.Options

// Envelope is the canonical JSONL record persisted in ledger.jsonl.
type Envelope = ledger.Envelope

// EventType identifies the kind of event recorded in the run ledger.
type EventType = ledger.EventType

// FsyncPolicy controls when Append calls f.Sync().
type FsyncPolicy = ledger.FsyncPolicy

// RepairReport summarises torn-tail or sequence repairs performed on Open.
type RepairReport = ledger.RepairReport

// SnapshotState is the materialised state persisted in ledger.snapshot.json.
type SnapshotState = ledger.SnapshotState

// UsageAttribution records token usage and estimated cost for a ledger event.
type UsageAttribution = ledger.UsageAttribution

const (
	FsyncAlways   = ledger.FsyncAlways
	FsyncCritical = ledger.FsyncCritical
	FsyncNever    = ledger.FsyncNever

	EventSessionStarted  = ledger.EventSessionStarted
	EventWorktreeCreated = ledger.EventWorktreeCreated
	EventCriticVerdict   = ledger.EventCriticVerdict
	EventPRMerged        = ledger.EventPRMerged
)

// Open initialises or opens a ledger Store in opts.Dir.
func Open(opts Options) (*Store, RepairReport, error) {
	return ledger.Open(opts)
}

// ParseFsyncPolicy parses a string into an FsyncPolicy.
func ParseFsyncPolicy(raw string) FsyncPolicy {
	return ledger.ParseFsyncPolicy(raw)
}

// IsCriticalEvent reports whether an event type requires immediate fsync under FsyncCritical.
func IsCriticalEvent(t EventType) bool {
	return ledger.IsCriticalEvent(t)
}
