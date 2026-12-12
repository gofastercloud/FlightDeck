package policy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestApprovalIPCStore_LifecycleIdempotencyAndLedger(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ledgerStore, _, err := ledger.Open(ledger.Options{
		Dir:   filepath.Join(tmp, "ledger"),
		Fsync: ledger.FsyncNever,
	})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = ledgerStore.Close() }()

	ipcDir := filepath.Join(tmp, "approvals")
	store, err := NewApprovalIPCStore(ipcDir, ledgerStore)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	req := ApprovalIPCRequest{
		Source:    "hook",
		Host:      "mac",
		Session:   "FD-test",
		Pane:      "builder-1",
		Kind:      "permission",
		RequestID: "req-1",
		Title:     "Write main.go",
		Summary:   "Allow write to main.go",
		HeadSHA:   "abc123",
	}

	rec1, created1, err := store.OpenApproval(req)
	if err != nil {
		t.Fatalf("OpenApproval 1: %v", err)
	}
	if !created1 {
		t.Fatal("expected first OpenApproval to create record")
	}

	// Verify 0600 permissions on pending record.
	info, err := os.Stat(filepath.Join(ipcDir, "pending", rec1.ID+".json"))
	if err != nil {
		t.Fatalf("stat pending: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("pending file perm = %o, want 0600", perm)
	}

	// Duplicate open with same DedupKey must be idempotent.
	rec2, created2, err := store.OpenApproval(req)
	if err != nil {
		t.Fatalf("OpenApproval 2: %v", err)
	}
	if created2 {
		t.Fatal("expected duplicate OpenApproval to return created=false")
	}
	if rec2.ID != rec1.ID {
		t.Fatalf("duplicate ID = %s, want %s", rec2.ID, rec1.ID)
	}

	pending, err := store.ListPending()
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != rec1.ID {
		t.Fatalf("ListPending = %+v, want [%s]", pending, rec1.ID)
	}

	// Concurrent WaitResolution + ResolveApproval.
	var wg sync.WaitGroup
	var waited ApprovalIPCResolution
	var waitErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		waited, waitErr = store.WaitResolution(context.Background(), rec1.ID, 3*time.Second)
	}()

	time.Sleep(30 * time.Millisecond)
	res1, err := store.ResolveApproval(rec1.ID, "approve", "dave", "lgtm")
	if err != nil {
		t.Fatalf("ResolveApproval 1: %v", err)
	}
	if !res1.Approved || res1.AlreadyResolved || res1.Stale {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	wg.Wait()
	if waitErr != nil {
		t.Fatalf("WaitResolution: %v", waitErr)
	}
	if !waited.Approved || waited.Actor != "dave" || waited.Decision != "approve" {
		t.Fatalf("unexpected waited resolution: %+v", waited)
	}

	// Duplicate resolution must return AlreadyResolved=true, Stale=true.
	res2, err := store.ResolveApproval(rec1.ID, "deny", "other", "late")
	if err != nil {
		t.Fatalf("ResolveApproval 2: %v", err)
	}
	if !res2.AlreadyResolved || !res2.Stale || !res2.Approved || res2.Actor != "dave" {
		t.Fatalf("expected stale idempotent resolution preserving original decision, got %+v", res2)
	}

	// Re-opening an already-resolved DedupKey must NOT re-open it.
	_, created3, err := store.OpenApproval(req)
	if err != nil {
		t.Fatalf("OpenApproval after resolve: %v", err)
	}
	if created3 {
		t.Fatal("expected OpenApproval on already-resolved ID not to re-open")
	}

	pendingAfter, err := store.ListPending()
	if err != nil {
		t.Fatalf("ListPending after resolve: %v", err)
	}
	if len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending after resolve, got %d", len(pendingAfter))
	}

	// Verify ledger recorded APPROVAL_OPENED and APPROVAL_RESOLVED.
	state, _, _, err := ledgerStore.Replay()
	if err != nil {
		t.Fatalf("ledger Replay: %v", err)
	}
	if len(state.OpenApprovals) != 0 {
		t.Fatalf("expected 0 open approvals in ledger, got %d", len(state.OpenApprovals))
	}
	if _, ok := state.ResolvedApprovals[rec1.ID]; !ok {
		t.Fatalf("expected %s in ledger ResolvedApprovals", rec1.ID)
	}
}

func TestApprovalIPCStore_ExpiryAndTimeout(t *testing.T) {
	t.Parallel()
	store, err := NewApprovalIPCStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store.SetNow(func() time.Time { return now })

	rec, created, err := store.OpenApproval(ApprovalIPCRequest{
		Source:    "acp",
		Session:   "FD-exp",
		RequestID: "r-exp",
		Title:     "Run command",
		TTL:       50 * time.Millisecond,
	})
	if err != nil || !created {
		t.Fatalf("OpenApproval: created=%v err=%v", created, err)
	}

	// WaitResolution should return ErrApprovalIPCTimeout when ctx/timeout expires.
	_, waitErr := store.WaitResolution(context.Background(), rec.ID, 40*time.Millisecond)
	if !errors.Is(waitErr, ErrApprovalIPCTimeout) {
		t.Fatalf("WaitResolution err = %v, want ErrApprovalIPCTimeout", waitErr)
	}

	// Advance clock past TTL and verify ListPending prunes it.
	now = now.Add(100 * time.Millisecond)
	pending, err := store.ListPending()
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("expected expired record to be pruned, got %d", len(pending))
	}
}
