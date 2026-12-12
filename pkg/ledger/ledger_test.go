package ledger_test

import (
	"encoding/json"
	"testing"

	"github.com/gofastercloud/bordersquirrel/pkg/ledger"
)

func TestLedgerFacadeOpenAppendAndSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, _, err := ledger.Open(ledger.Options{
		Dir:   dir,
		Fsync: ledger.FsyncNever,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	ev, err := store.Append(ledger.Envelope{
		Type:    ledger.EventSessionStarted,
		Session: "sess-pkg",
		Payload: json.RawMessage(`{"ok":true}`),
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if ev.Seq != 1 {
		t.Fatalf("Seq = %d, want 1", ev.Seq)
	}
	if _, err := store.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	snap, err := store.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.LastSeq != 1 {
		t.Fatalf("Snapshot.LastSeq = %d, want 1", snap.LastSeq)
	}
}
