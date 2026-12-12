package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

type countingPushSender struct {
	mu        sync.Mutex
	notified  []PendingApproval
	dismissed []PendingApproval
}

func (p *countingPushSender) NotifyApproval(_ context.Context, ap PendingApproval) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notified = append(p.notified, ap)
	return nil
}

func (p *countingPushSender) DismissApproval(_ context.Context, ap PendingApproval) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dismissed = append(p.dismissed, ap)
	return nil
}

func (p *countingPushSender) NotifyCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.notified)
}

func (p *countingPushSender) DismissCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.dismissed)
}

type noopActionDispatcher struct {
	mu       sync.Mutex
	rexCalls int
	escCalls int
}

func (d *noopActionDispatcher) SendRexInput(context.Context, string, string, string, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rexCalls++
	return nil
}

func (d *noopActionDispatcher) SendEscalationReply(context.Context, PendingApproval, ResolveRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.escCalls++
	return nil
}

func (d *noopActionDispatcher) RexCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.rexCalls
}

type ipcTestRexSource struct {
	mu    sync.Mutex
	items []RexBlockedItem
}

func (r *ipcTestRexSource) ListBlocked(context.Context) ([]RexBlockedItem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RexBlockedItem, len(r.items))
	copy(out, r.items)
	return out, nil
}

func (r *ipcTestRexSource) CaptureBlock(context.Context, string, string, string, int) (string, error) {
	return "Allow tool?", nil
}

func (r *ipcTestRexSource) CurrentHeadSHA(context.Context, string, string) (string, error) {
	return "deadbeef", nil
}

func TestApprovalEngine_IPC_ConcurrentMultiSession_IdempotentPush(t *testing.T) {
	tmp := t.TempDir()
	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	push := &countingPushSender{}
	sse := NewSSEHub(0, 64)
	defer sse.Close()

	eng := NewApprovalEngine(ApprovalEngineConfig{
		IPCStore: ipcStore,
	}, nil, nil, nil, push, sse)

	const total = 12
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := policy.ApprovalIPCRequest{
				Source:    "hook",
				Host:      "mac",
				Session:   fmt.Sprintf("BS-sess-%d", idx%4),
				Pane:      fmt.Sprintf("pane-%d", idx),
				Kind:      "permission",
				RequestID: fmt.Sprintf("req-%d", idx),
				Title:     fmt.Sprintf("Tool %d", idx),
			}
			// Open twice with identical DedupKey to verify idempotency.
			if _, _, openErr := ipcStore.OpenApproval(req); openErr != nil {
				t.Errorf("OpenApproval 1: %v", openErr)
			}
			if _, _, openErr := ipcStore.OpenApproval(req); openErr != nil {
				t.Errorf("OpenApproval 2: %v", openErr)
			}
		}(i)
	}
	wg.Wait()

	// Repeated Poll ticks must push each approval exactly once.
	for tick := 0; tick < 3; tick++ {
		if err := eng.Poll(context.Background()); err != nil {
			t.Fatalf("Poll %d: %v", tick, err)
		}
	}

	items, rev := eng.Snapshot()
	if len(items) != total {
		t.Fatalf("expected %d approvals, got %d", total, len(items))
	}
	if rev != total {
		t.Fatalf("expected revision %d, got %d", total, rev)
	}
	if push.NotifyCount() != total {
		t.Fatalf("expected exactly %d push notifications, got %d", total, push.NotifyCount())
	}
}

func TestApprovalEngine_IPC_FullLifecycle_NoRexPTY_And_StaleIdempotency(t *testing.T) {
	tmp := t.TempDir()
	ledgerStore, _, err := ledger.Open(ledger.Options{
		Dir:   filepath.Join(tmp, "ledger"),
		Fsync: ledger.FsyncNever,
	})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = ledgerStore.Close() }()

	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), ledgerStore)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	push := &countingPushSender{}
	disp := &noopActionDispatcher{}
	rex := &ipcTestRexSource{}
	sse := NewSSEHub(0, 32)
	defer sse.Close()

	eng := NewApprovalEngine(ApprovalEngineConfig{
		IPCStore:    ipcStore,
		LedgerStore: ledgerStore,
	}, rex, nil, disp, push, sse)

	srv := NewServer(Config{}, ServerDependencies{
		Approvals: eng,
		SSE:       sse,
	})

	// Simulate hook/ACP opening a durable IPC request and waiting on resolution.
	rec, created, err := ipcStore.OpenApproval(policy.ApprovalIPCRequest{
		Source:    "acp",
		Host:      "local",
		Session:   "BS-ipc",
		Pane:      "builder-1",
		Kind:      "permission",
		RequestID: "tc-99",
		Title:     "Edit server.go",
		HeadSHA:   "deadbeef",
	})
	if err != nil || !created {
		t.Fatalf("OpenApproval: created=%v err=%v", created, err)
	}

	// Poll ingests the IPC approval and sends exactly 1 push.
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if push.NotifyCount() != 1 {
		t.Fatalf("NotifyCount = %d, want 1", push.NotifyCount())
	}

	var waitWG sync.WaitGroup
	var ipcRes policy.ApprovalIPCResolution
	var waitErr error
	waitWG.Add(1)
	go func() {
		defer waitWG.Done()
		ipcRes, waitErr = ipcStore.WaitResolution(context.Background(), rec.ID, 3*time.Second)
	}()

	// Resolve via PWA HTTP API.
	resolveRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+rec.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{
		Action: "approve",
		Actor:  "dave",
	})
	if resolveRec.Code != http.StatusOK {
		t.Fatalf("POST resolve status = %d: %s", resolveRec.Code, resolveRec.Body.String())
	}

	waitWG.Wait()
	if waitErr != nil {
		t.Fatalf("WaitResolution: %v", waitErr)
	}
	if !ipcRes.Approved || ipcRes.Actor != "dave" {
		t.Fatalf("unexpected IPC resolution: %+v", ipcRes)
	}
	if disp.RexCalls() != 0 {
		t.Fatalf("expected 0 Rex PTY calls for IPC approval, got %d", disp.RexCalls())
	}

	// Duplicate/stale resolve via HTTP API must return 409 Conflict without double-execution.
	dupRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+rec.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{
		Action: "deny",
		Actor:  "other",
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate resolve status = %d, want 409", dupRec.Code)
	}

	// Stale Rex scrape with the same ID must never re-open an already-resolved approval.
	rex.mu.Lock()
	rex.items = []RexBlockedItem{{
		Host:     "local",
		Session:  "BS-ipc",
		BlockID:  "builder-1",
		Kind:     "permission",
		StateSeq: rec.ID,
	}}
	rex.mu.Unlock()
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll after resolve: %v", err)
	}
	got, ok := eng.Get(rec.ID)
	if !ok || got.ResolvedAt == nil {
		t.Fatalf("expected approval %s to remain resolved, got %+v", rec.ID, got)
	}
}

func TestApprovalEngine_IPC_OutOfBandCLIResolve_And_Timeout_ClearsInbox(t *testing.T) {
	tmp := t.TempDir()
	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ipcStore.SetNow(func() time.Time { return now })

	push := &countingPushSender{}
	sse := NewSSEHub(0, 32)
	defer sse.Close()

	_, ch, unsub, ok := sse.Subscribe()
	if !ok {
		t.Fatal("SSE subscribe failed")
	}
	defer unsub()

	eng := NewApprovalEngine(ApprovalEngineConfig{
		IPCStore: ipcStore,
		Now:      func() time.Time { return now },
	}, nil, nil, nil, push, sse)

	rec1, _, err := ipcStore.OpenApproval(policy.ApprovalIPCRequest{
		Source:    "hook",
		Session:   "BS-cli",
		RequestID: "r1",
		Title:     "CLI resolve me",
	})
	if err != nil {
		t.Fatalf("OpenApproval 1: %v", err)
	}
	rec2, _, err := ipcStore.OpenApproval(policy.ApprovalIPCRequest{
		Source:    "hook",
		Session:   "BS-ttl",
		RequestID: "r2",
		Title:     "Expire me",
		TTL:       50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("OpenApproval 2: %v", err)
	}

	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll 1: %v", err)
	}

	// Resolve rec1 via CLI/IPC and expire rec2 via clock advance.
	if _, err := ipcStore.ResolveApproval(rec1.ID, "approve", "cli-user", "cli"); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	now = now.Add(100 * time.Millisecond)

	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll 2: %v", err)
	}

	items, _ := eng.Snapshot()
	for _, it := range items {
		if it.ResolvedAt == nil {
			t.Fatalf("expected all approvals resolved, found open: %+v", it)
		}
	}
	if push.DismissCount() != 2 {
		t.Fatalf("expected 2 push dismissals, got %d", push.DismissCount())
	}

	// Verify approval.resolved SSE events were broadcast for both rec1 and rec2.
	resolvedSeen := map[string]bool{}
	for len(ch) > 0 {
		frame := string(<-ch)
		if strings.Contains(frame, "event: approval.resolved") {
			if strings.Contains(frame, rec1.ID) {
				resolvedSeen[rec1.ID] = true
			}
			if strings.Contains(frame, rec2.ID) {
				resolvedSeen[rec2.ID] = true
			}
		}
	}
	if !resolvedSeen[rec1.ID] || !resolvedSeen[rec2.ID] {
		t.Fatalf("expected approval.resolved SSE for both %s and %s, got %+v", rec1.ID, rec2.ID, resolvedSeen)
	}
}

func TestSSE_OnConnect_ApprovalsSnapshot_And_Revision(t *testing.T) {
	tmp := t.TempDir()
	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	sse := NewSSEHub(5*time.Second, 16)
	defer sse.Close()
	eng := NewApprovalEngine(ApprovalEngineConfig{
		IPCStore: ipcStore,
	}, nil, nil, nil, nil, sse)

	srv := NewServer(Config{}, ServerDependencies{
		Approvals: eng,
		SSE:       sse,
	})

	if _, _, err := eng.OpenDirect(context.Background(), policy.ApprovalIPCRequest{
		Source:    "hook",
		Session:   "BS-snap",
		RequestID: "snap-1",
		Title:     "Snapshot check",
	}); err != nil {
		t.Fatalf("OpenDirect: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil).WithContext(ctx)
	req.Host = "localhost:19501"
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Handler().ServeHTTP(rec, req)
	}()

	// Wait briefly for initial : connected + approvals.snapshot frame to be written.
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done

	scanner := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	var sawSnapshot bool
	var snapshotData string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: approvals.snapshot" {
			sawSnapshot = true
		} else if sawSnapshot && strings.HasPrefix(line, "data: ") {
			snapshotData = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if !sawSnapshot || snapshotData == "" {
		t.Fatalf("expected approvals.snapshot event on SSE connect, body=%q", rec.Body.String())
	}
	var payload struct {
		Revision  uint64            `json:"revision"`
		Count     int               `json:"count"`
		Approvals []PendingApproval `json:"approvals"`
	}
	if err := json.Unmarshal([]byte(snapshotData), &payload); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if payload.Revision != 1 || payload.Count != 1 || len(payload.Approvals) != 1 {
		t.Fatalf("unexpected snapshot payload: %+v", payload)
	}
}

func TestApprovalEngine_IPC_WebAuthnStepUp_Enforced(t *testing.T) {
	tmp := t.TempDir()
	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	srv, eng, _, gate, credID := newTestApprovalServer(t, "approvals", nil)
	eng.cfg.IPCStore = ipcStore

	ap, created, err := eng.OpenDirect(context.Background(), policy.ApprovalIPCRequest{
		Source:    "hook",
		Host:      "localhost",
		Session:   "BS-bio",
		RequestID: "bio-1",
		Kind:      "permission",
		Title:     "Approve gated IPC action",
		HeadSHA:   "cafebabe",
	})
	if err != nil || !created {
		t.Fatalf("OpenDirect: created=%v err=%v", created, err)
	}

	// Missing WebAuthn assertion must be rejected with 401.
	unauthRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+ap.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{
		Action: "approve",
	})
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without WebAuthn assertion, got %d", unauthRec.Code)
	}

	// Fetch challenge from GET /api/v1/approvals (and check revision field).
	listRec := doJSONReq(t, srv.Handler(), http.MethodGet, "/api/v1/approvals", "localhost:19501", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET approvals status = %d", listRec.Code)
	}
	var listBody struct {
		Revision  uint64            `json:"revision"`
		Approvals []PendingApproval `json:"approvals"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("unmarshal approvals: %v", err)
	}
	if listBody.Revision == 0 || len(listBody.Approvals) == 0 || listBody.Approvals[0].Biometric == nil {
		t.Fatalf("expected revision>0 and Biometric challenge, got %+v", listBody)
	}

	// Note: newTestApprovalServer uses stub keypair helper in webauthn_test.go;
	// verify gate.RequiresBiometric is active for IPC-backed permission approval.
	if !gate.RequiresBiometric(ap.Kind, "approve") || credID == "" {
		t.Fatalf("expected biometric step-up required for IPC permission approval")
	}

	// Resolve with invalid/mismatched IPC state check: ensure errors.Is works on ErrApprovalIPCNotFound.
	if _, err := ipcStore.ResolveApproval("missing-id", "approve", "op", ""); !errors.Is(err, policy.ErrApprovalIPCNotFound) {
		t.Fatalf("expected ErrApprovalIPCNotFound, got %v", err)
	}
}
