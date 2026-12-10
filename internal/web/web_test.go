package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// --- Fakes for ApprovalEngine tests ---

type fakeRexSource struct {
	mu      sync.Mutex
	items   []RexBlockedItem
	capture map[string]string
	headSHA string
}

func (f *fakeRexSource) ListBlocked(_ context.Context) ([]RexBlockedItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]RexBlockedItem, len(f.items))
	copy(out, f.items)
	return out, nil
}

func (f *fakeRexSource) CaptureBlock(_ context.Context, host, session, blockID string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.capture == nil {
		return "", nil
	}
	return f.capture[host+":"+session+":"+blockID], nil
}

func (f *fakeRexSource) CurrentHeadSHA(_ context.Context, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headSHA, nil
}

type fakeEscalationSource struct {
	mu    sync.Mutex
	items []EscalationItem
}

func (f *fakeEscalationSource) ListEscalations(_ context.Context) ([]EscalationItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]EscalationItem, len(f.items))
	copy(out, f.items)
	return out, nil
}

type fakeDispatcher struct {
	mu        sync.Mutex
	rexInputs []string
	escReplies []ResolveRequest
}

func (d *fakeDispatcher) SendRexInput(_ context.Context, _, _, _, input string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rexInputs = append(d.rexInputs, input)
	return nil
}

func (d *fakeDispatcher) SendEscalationReply(_ context.Context, _ PendingApproval, req ResolveRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.escReplies = append(d.escReplies, req)
	return nil
}

type fakePushSender struct {
	mu        sync.Mutex
	notified  []PendingApproval
	dismissed []PendingApproval
}

func (p *fakePushSender) NotifyApproval(_ context.Context, a PendingApproval) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notified = append(p.notified, a)
	return nil
}

func (p *fakePushSender) DismissApproval(_ context.Context, a PendingApproval) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dismissed = append(p.dismissed, a)
	return nil
}

func TestApprovalIDDeterministic(t *testing.T) {
	id1 := ApprovalID("local", "FD-Test", "blk-1", "permission", "42")
	id2 := ApprovalID("local", "FD-Test", "blk-1", "permission", "42")
	id3 := ApprovalID("local", "FD-Test", "blk-1", "permission", "43")

	if len(id1) != 16 {
		t.Fatalf("expected 16-char hex ID, got %d (%q)", len(id1), id1)
	}
	if id1 != id2 {
		t.Fatalf("expected deterministic ID, got %q != %q", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("expected different state_seq to produce different ID")
	}
}

func TestSanitiseExcerptStripsANSIAndRedactsSecrets(t *testing.T) {
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, fmt.Sprintf("line-%02d", i))
	}
	lines[25] = "\x1b[31mAuthorization: Bearer super_secret_token_12345\x1b[0m"
	lines[26] = "\x1b]0;WindowTitle\x07ghp_1234567890abcdef123456 sk-proj1234567890abcdef AIzaSyD1234567890abcdefghij AKIAIOSFODNN7EXAMPLE"
	lines[27] = "password=hunter2 token='abc123' secret=\"xyz789\" api_key=mykey123"
	lines[28] = "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----"

	out := SanitiseExcerpt(strings.Join(lines, "\n"), 25)
	gotLines := strings.Split(out, "\n")
	if len(gotLines) > 25 {
		t.Fatalf("expected at most 25 lines, got %d", len(gotLines))
	}
	if strings.Contains(out, "\x1b") {
		t.Fatalf("expected ANSI escape sequences stripped, got: %q", out)
	}
	for _, secret := range []string{
		"super_secret_token_12345",
		"ghp_1234567890abcdef123456",
		"sk-proj1234567890abcdef",
		"AIzaSyD1234567890abcdefghij",
		"AKIAIOSFODNN7EXAMPLE",
		"hunter2",
		"abc123",
		"xyz789",
		"mykey123",
		"MIIEpAIBAAKCAQEA",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("expected secret %q to be redacted in %q", secret, out)
		}
	}
	if !strings.Contains(out, "Bearer [REDACTED]") || !strings.Contains(out, "[REDACTED_PEM_KEY]") {
		t.Fatalf("expected redaction markers in %q", out)
	}
}

func TestApprovalEngineGraceWindowAndAutoDismiss(t *testing.T) {
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	rex := &fakeRexSource{
		items: []RexBlockedItem{{
			Host:     "local",
			Session:  "FD-App",
			BlockID:  "blk-1",
			Kind:     "permission",
			StateSeq: "10",
			Title:    "Approve bash?",
			HeadSHA:  "abc1234",
		}},
		capture: map[string]string{
			"local:FD-App:blk-1": "Run rm -rf build/? [y/n]",
		},
	}
	push := &fakePushSender{}
	sse := NewSSEHub(time.Second, 16)
	defer sse.Close()

	eng := NewApprovalEngine(ApprovalEngineConfig{
		ApprovalGrace: 1500 * time.Millisecond,
		CaptureLines:  25,
		Now:           func() time.Time { return now },
	}, rex, nil, &fakeDispatcher{}, push, sse)

	// Poll at t=0: opened, push suppressed during grace window.
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(push.notified) != 0 {
		t.Fatalf("expected 0 pushes during grace window, got %d", len(push.notified))
	}

	// Disappear before grace expires (t = +1000ms) -> auto-dismissed via rex_terminal, push never sent.
	now = now.Add(1000 * time.Millisecond)
	rex.mu.Lock()
	rex.items = nil
	rex.mu.Unlock()
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(push.notified) != 0 || len(push.dismissed) != 0 {
		t.Fatalf("expected suppressed push and no dismiss when never notified; got notified=%d dismissed=%d", len(push.notified), len(push.dismissed))
	}
	list := eng.List()
	if len(list) != 1 || list[0].ResolvedVia != ResolvedViaRexTerminal {
		t.Fatalf("expected ResolvedVia=%q, got %+v", ResolvedViaRexTerminal, list)
	}

	// Second item stays open past grace window -> push fires, then disappears -> push dismissed.
	now = now.Add(time.Second)
	rex.mu.Lock()
	rex.items = []RexBlockedItem{{
		Host:     "local",
		Session:  "FD-App",
		BlockID:  "blk-2",
		Kind:     "question",
		StateSeq: "11",
		Title:    "Choose option",
		HeadSHA:  "def5678",
	}}
	rex.mu.Unlock()
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(push.notified) != 0 {
		t.Fatalf("expected push suppressed at t=0")
	}

	now = now.Add(1600 * time.Millisecond)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(push.notified) != 1 {
		t.Fatalf("expected 1 push after grace window, got %d", len(push.notified))
	}

	rex.mu.Lock()
	rex.items = nil
	rex.mu.Unlock()
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(push.dismissed) != 1 {
		t.Fatalf("expected 1 dismiss after terminal resolution, got %d", len(push.dismissed))
	}
}

func TestApprovalEngineOptimisticLockingConflicts(t *testing.T) {
	now := time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)
	rex := &fakeRexSource{
		items: []RexBlockedItem{{
			Host:     "local",
			Session:  "FD-App",
			BlockID:  "blk-1",
			Kind:     "permission",
			StateSeq: "10",
			HeadSHA:  "sha-111",
		}},
		headSHA: "sha-111",
	}
	disp := &fakeDispatcher{}
	eng := NewApprovalEngine(ApprovalEngineConfig{
		Now: func() time.Time { return now },
	}, rex, nil, disp, nil, nil)

	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	id := ApprovalID("local", "FD-App", "blk-1", "permission", "10")

	// 1. Mismatched ExpectedHeadSHA -> ErrConflict.
	_, err := eng.Resolve(context.Background(), id, ResolveRequest{
		Action:          "approve",
		ExpectedHeadSHA: "sha-stale",
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for ExpectedHeadSHA mismatch, got %v", err)
	}

	// 2. Live head_sha moved -> ErrConflict.
	rex.mu.Lock()
	rex.items[0].HeadSHA = "sha-222"
	rex.headSHA = "sha-222"
	rex.mu.Unlock()
	_, err = eng.Resolve(context.Background(), id, ResolveRequest{Action: "approve"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for live HeadSHA drift, got %v", err)
	}

	// Restore matching HeadSHA, but move state_seq -> ErrConflict.
	rex.mu.Lock()
	rex.items[0].HeadSHA = "sha-111"
	rex.headSHA = "sha-111"
	rex.items[0].StateSeq = "11"
	rex.mu.Unlock()
	_, err = eng.Resolve(context.Background(), id, ResolveRequest{Action: "approve"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for state_seq drift, got %v", err)
	}

	// Restore matching state_seq -> succeeds, then second Resolve -> ErrConflict (already resolved).
	rex.mu.Lock()
	rex.items[0].StateSeq = "10"
	rex.mu.Unlock()
	ap, err := eng.Resolve(context.Background(), id, ResolveRequest{
		Action:          "approve",
		ExpectedHeadSHA: "sha-111",
		Actor:           "dave",
	})
	if err != nil {
		t.Fatalf("expected Resolve to succeed, got %v", err)
	}
	if ap.ResolvedVia != ResolvedViaWeb || ap.ResolvedBy != "dave" {
		t.Fatalf("unexpected resolved metadata: %+v", ap)
	}
	if len(disp.rexInputs) != 1 || disp.rexInputs[0] != "y\r" {
		t.Fatalf("expected y\\r dispatched, got %+v", disp.rexInputs)
	}

	_, err = eng.Resolve(context.Background(), id, ResolveRequest{Action: "approve"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on already resolved approval, got %v", err)
	}
}

func TestMergeEscalationSourcesDeduplication(t *testing.T) {
	ts := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	posts := []dash.BoardPost{
		{
			Seq:     5,
			Time:    ts,
			Agent:   "cto",
			Summary: "@coordinator [escalate] Breaking API change in internal/web",
		},
	}
	payloadDup, _ := json.Marshal(ledger.EscalationInfo{
		ID:     "esc-1",
		Pane:   "cto",
		Reason: "Breaking API change in internal/web",
	})
	payloadUnique, _ := json.Marshal(ledger.EscalationInfo{
		ID:     "esc-2",
		Pane:   "watchdog",
		Reason: "Build timeout on linux/arm64",
	})
	envelopes := []ledger.Envelope{
		{Seq: 10, TS: ts, Type: ledger.EventEscalationOpened, Payload: payloadDup},
		{Seq: 11, TS: ts, Type: ledger.EventEscalationOpened, Payload: payloadUnique},
	}

	items := MergeEscalationSources("local", "FD-App", "FlightDeck", posts, envelopes, "deadbeef")
	if len(items) != 2 {
		t.Fatalf("expected 2 deduplicated escalations, got %d: %+v", len(items), items)
	}
}

// --- Browse API tests ---

type staticWorkspaceResolver struct {
	roots map[string]string
}

func (r staticWorkspaceResolver) ResolveWorkspace(_ context.Context, host, session string) (string, error) {
	if p, ok := r.roots[host+":"+session]; ok {
		return p, nil
	}
	return "", ErrDocNotFound
}

type fakeRemoteCopier struct {
	files map[string][]byte
	list  string
}

func (f *fakeRemoteCopier) CopyFrom(_ context.Context, _, remotePath, localPath string) error {
	data, ok := f.files[remotePath]
	if !ok {
		return ErrDocNotFound
	}
	return os.WriteFile(localPath, data, 0o600)
}

func (f *fakeRemoteCopier) RunRemote(_ context.Context, _, _, _ string) ([]byte, error) {
	return []byte(f.list), nil
}

func TestBrowseLocalWhitelistSymlinkSizeAndCredentials(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	// Create whitelisted files.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "sub", "spec.md"), []byte("spec"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".flightdeck", "contracts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".flightdeck", "contracts", "api.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".flightdeck", "verdicts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".flightdeck", "verdicts", "v1.json"), []byte(`{"pass":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Non-whitelisted & credential files.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "secret.md"), []byte("shh"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Oversized file (> 512 KB).
	big := bytes.Repeat([]byte("a"), 512*1024+10)
	if err := os.WriteFile(filepath.Join(root, "docs", "big.md"), big, 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink escape.
	if err := os.WriteFile(filepath.Join(outside, "escape.md"), []byte("escaped"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "escape.md"), filepath.Join(root, "docs", "escape.md")); err != nil {
		t.Fatal(err)
	}

	backend := &LocalDocBackend{
		Resolver: staticWorkspaceResolver{roots: map[string]string{"local:FD-App": root}},
	}
	srv := NewServer(Config{}, ServerDependencies{Docs: backend})
	defer srv.SSE().Close()

	doReq := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = "127.0.0.1:19501"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// List docs.
	rec := doReq("/api/v1/sessions/local/FD-App/docs")
	if rec.Code != http.StatusOK {
		t.Fatalf("list docs expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Read whitelisted docs.
	for _, p := range []string{"README.md", "docs/sub/spec.md", ".flightdeck/contracts/api.json", ".flightdeck/verdicts/v1.json"} {
		r := doReq("/api/v1/sessions/local/FD-App/docs/" + p)
		if r.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d: %s", p, r.Code, r.Body.String())
		}
	}

	// Forbidden: traversal, non-whitelist, credential denylist, symlink escape.
	if _, err := ValidateDocPath("../etc/passwd"); !errors.Is(err, ErrDocForbidden) {
		t.Fatalf("expected ErrDocForbidden for ../etc/passwd, got %v", err)
	}
	for _, p := range []string{
		"..%2Fetc%2Fpasswd",
		"docs%2F..%2FREADME.md",
		"main.go",
		".env",
		"docs/secret.md",
		"docs/escape.md",
	} {
		r := doReq("/api/v1/sessions/local/FD-App/docs/" + p)
		if r.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %q, got %d: %s", p, r.Code, r.Body.String())
		}
	}

	// Oversized -> 413.
	rBig := doReq("/api/v1/sessions/local/FD-App/docs/docs/big.md")
	if rBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized doc, got %d: %s", rBig.Code, rBig.Body.String())
	}
}

func TestBrowseRemoteRexCPBackend(t *testing.T) {
	remote := &fakeRemoteCopier{
		list: "./README.md\n./docs/arch.md\n./.env\n",
		files: map[string][]byte{
			"/srv/repo/README.md": []byte("# Remote"),
		},
	}
	backend := &RemoteDocBackend{
		Resolver: staticWorkspaceResolver{roots: map[string]string{"mac-mini:FD-App": "/srv/repo"}},
		Remote:   remote,
	}

	docs, err := backend.ListDocs(context.Background(), "mac-mini", "FD-App", DefaultMaxDocBytes)
	if err != nil {
		t.Fatalf("ListDocs remote: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("expected 2 whitelisted remote docs (credential .env excluded), got %+v", docs)
	}

	doc, err := backend.ReadDoc(context.Background(), "mac-mini", "FD-App", "README.md", DefaultMaxDocBytes)
	if err != nil {
		t.Fatalf("ReadDoc remote: %v", err)
	}
	if doc.Content != "# Remote" {
		t.Fatalf("unexpected remote content: %q", doc.Content)
	}
}

// --- Chat API tests ---

type fakeChatSource struct {
	msgs []ChatMessage
}

func (f *fakeChatSource) ListMessages(_ context.Context, _, _, _ string) ([]ChatMessage, error) {
	return f.msgs, nil
}

type fakeChatSender struct {
	mu    sync.Mutex
	calls []ChatSendRequest
}

func (f *fakeChatSender) Send(_ context.Context, _, _ string, req ChatSendRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	return nil
}

func TestChatBridgeListAndIdempotentPost(t *testing.T) {
	src := &fakeChatSource{
		msgs: []ChatMessage{
			{ID: "m1", Source: "fleet_board", Text: "dispatch task"},
			{ID: "m2", Source: "assistant_response", Text: "on it"},
		},
	}
	sender := &fakeChatSender{}
	sse := NewSSEHub(time.Second, 16)
	defer sse.Close()

	bridge := NewChatBridge(src, sender, sse, 10*time.Minute, 100, nil)
	srv := NewServer(Config{}, ServerDependencies{Chat: bridge, SSE: sse})

	// GET chat
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/local/FD-App/chat", nil)
	getReq.Host = "127.0.0.1:19501"
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET chat expected 200, got %d", getRec.Code)
	}

	// POST chat twice with same msg_id -> sender invoked once, second response has deduplicated=true.
	body := `{"msg_id":"req-123","text":"status please","project":"FlightDeck"}`
	for i := 0; i < 2; i++ {
		postReq := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/local/FD-App/chat", strings.NewReader(body))
		postReq.Host = "127.0.0.1:19501"
		postReq.Header.Set("Content-Type", "application/json")
		postRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusOK {
			t.Fatalf("POST chat #%d expected 200, got %d: %s", i, postRec.Code, postRec.Body.String())
		}
		var res ChatSendResult
		if err := json.Unmarshal(postRec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		if i == 0 && res.Deduplicated {
			t.Fatalf("first call should not be deduplicated")
		}
		if i == 1 && !res.Deduplicated {
			t.Fatalf("second call should be deduplicated")
		}
	}

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.calls) != 1 {
		t.Fatalf("expected sender called exactly once, got %d", len(sender.calls))
	}
}

// --- SSE Hub tests ---

type pipeSSEWriter struct {
	header http.Header
	code   int
	pw     *io.PipeWriter
}

func (w *pipeSSEWriter) Header() http.Header         { return w.header }
func (w *pipeSSEWriter) WriteHeader(statusCode int)  { w.code = statusCode }
func (w *pipeSSEWriter) Write(p []byte) (int, error) { return w.pw.Write(p) }
func (w *pipeSSEWriter) Flush()                      {}

func TestSSEHubStreamsAllEventsKeepaliveAndDisconnect(t *testing.T) {
	hub := NewSSEHub(20*time.Millisecond, 8)
	defer hub.Close()

	pr, pw := io.Pipe()
	defer pr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil).WithContext(ctx)
	w := &pipeSSEWriter{header: make(http.Header), pw: pw}

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pw.Close()
		hub.ServeHTTP(w, req)
	}()

	// Wait briefly for subscription to register.
	deadline := time.Now().Add(time.Second)
	for hub.ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if hub.ClientCount() != 1 {
		t.Fatalf("expected 1 connected SSE client, got %d", hub.ClientCount())
	}

	events := []string{
		EventFleetTick,
		EventApprovalOpened,
		EventApprovalResolved,
		EventChatMessage,
		EventMQUpdated,
	}
	for _, ev := range events {
		hub.Broadcast(SSEEvent{Type: ev, Data: map[string]string{"kind": ev}})
	}

	reader := bufio.NewReader(pr)
	var collected strings.Builder
	seenKeepalive := false
	seenEvents := make(map[string]bool)

	readDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(readDeadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("read sse: %v", err)
		}
		collected.WriteString(line)
		if strings.HasPrefix(line, ": keepalive") {
			seenKeepalive = true
		}
		if strings.HasPrefix(line, "event: ") {
			evName := strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			seenEvents[evName] = true
		}
		if seenKeepalive && len(seenEvents) == len(events) {
			break
		}
	}

	if !seenKeepalive {
		t.Fatalf("expected keepalive comment in SSE stream, got:\n%s", collected.String())
	}
	for _, ev := range events {
		if !seenEvents[ev] {
			t.Fatalf("missing SSE event %q in stream:\n%s", ev, collected.String())
		}
	}

	// Disconnect client and verify cleanup.
	cancel()
	_ = pr.Close()
	<-done
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if hub.ClientCount() != 0 {
		t.Fatalf("expected 0 SSE clients after disconnect, got %d", hub.ClientCount())
	}
}

// --- Middleware & Server tests ---

func TestHardeningMiddlewareAndNonLoopbackBindRefusal(t *testing.T) {
	srv := NewServer(Config{
		ListenAddr:       "0.0.0.0:19501",
		AllowNonLoopback: false,
	}, ServerDependencies{
		ExtraRoutes: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/ping", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]string{"pong": "ok"})
			})
		},
	})
	defer srv.SSE().Close()

	if err := srv.ListenAndServe(context.Background()); !errors.Is(err, ErrNonLoopbackBind) {
		t.Fatalf("expected ErrNonLoopbackBind, got %v", err)
	}

	// Host validation (DNS rebinding guard).
	for _, badHost := range []string{"evil.com", "127.0.0.1.", "localhost:99999", ""} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.Host = badHost
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for bad host %q, got %d", badHost, rec.Code)
		}
	}

	// Origin CSRF validation.
	for _, badOrigin := range []string{"https://evil.com", "http://mybox.ts.net"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.Host = "127.0.0.1:19501"
		req.Header.Set("Origin", badOrigin)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for bad origin %q, got %d", badOrigin, rec.Code)
		}
	}

	// Content-Type 415 enforcement on mutating methods.
	mutReq := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/abc/resolve", strings.NewReader(`{"action":"approve"}`))
	mutReq.Host = "localhost:19501"
	mutReq.Header.Set("Content-Type", "text/plain")
	mutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(mutRec, mutReq)
	if mutRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain Content-Type, got %d", mutRec.Code)
	}

	// Tailscale identity + security headers + ExtraRoutes hook.
	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	okReq.Host = "myhost.tail123.ts.net"
	okReq.Header.Set("Origin", "https://myhost.tail123.ts.net")
	okReq.Header.Set("Tailscale-User-Login", "dave@example.com")
	okReq.Header.Set("Tailscale-User-Name", "Dave")
	okRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid Tailscale request, got %d: %s", okRec.Code, okRec.Body.String())
	}
	if okRec.Header().Get("Content-Security-Policy") != "default-src 'self'" ||
		okRec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		okRec.Header().Get("X-Frame-Options") != "DENY" ||
		okRec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing security headers: %v", okRec.Header())
	}
	if !strings.Contains(okRec.Body.String(), "dave@example.com") {
		t.Fatalf("expected tailscale identity in health response, got %s", okRec.Body.String())
	}

	// ExtraRoutes check.
	pingReq := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
	pingReq.Host = "[::1]:19501"
	pingRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for ExtraRoutes /api/v1/ping, got %d", pingRec.Code)
	}
}

func TestApprovalHTTPResolveConflictStatus409(t *testing.T) {
	var seq atomic.Int32
	seq.Store(1)
	rex := &fakeRexSource{
		items: []RexBlockedItem{{
			Host:     "local",
			Session:  "FD-App",
			BlockID:  "blk-1",
			Kind:     "permission",
			StateSeq: "1",
			HeadSHA:  "sha-1",
		}},
		headSHA: "sha-1",
	}
	eng := NewApprovalEngine(ApprovalEngineConfig{}, rex, nil, &fakeDispatcher{}, nil, nil)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := ApprovalID("local", "FD-App", "blk-1", "permission", "1")
	srv := NewServer(Config{}, ServerDependencies{Approvals: eng})
	defer srv.SSE().Close()

	// Stale expected_head_sha -> HTTP 409 Conflict.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+id+"/resolve", strings.NewReader(`{"action":"approve","expected_head_sha":"wrong"}`))
	req.Host = "127.0.0.1:19501"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestServerBasePathRouting(t *testing.T) {
	rex := &fakeRexSource{
		items: []RexBlockedItem{{
			Host:     "local",
			Session:  "FD-App",
			BlockID:  "blk-1",
			Kind:     "permission",
			StateSeq: "1",
		}},
	}
	disp := &fakeDispatcher{}
	eng := NewApprovalEngine(ApprovalEngineConfig{}, rex, nil, disp, nil, nil)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := ApprovalID("local", "FD-App", "blk-1", "permission", "1")

	srv := NewServer(Config{BasePath: "/bsq"}, ServerDependencies{
		Approvals:     eng,
		StaticHandler: NewStaticHandlerWithBasePath("/bsq"),
	})
	defer srv.SSE().Close()

	// 1. Direct /bsq redirects to /bsq/ preserving query.
	redirReq := httptest.NewRequest(http.MethodGet, "/bsq?tab=inbox&approval=1", nil)
	redirReq.Host = "127.0.0.1:19501"
	redirRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(redirRec, redirReq)
	if redirRec.Code != http.StatusMovedPermanently {
		t.Fatalf("GET /bsq: status = %d, want 301", redirRec.Code)
	}
	if loc := redirRec.Header().Get("Location"); loc != "/bsq/?tab=inbox&approval=1" {
		t.Fatalf("GET /bsq: Location = %q, want /bsq/?tab=inbox&approval=1", loc)
	}

	// 2. Direct /bsq/ serves index.html, /bsq/sw.js serves SW with Service-Worker-Allowed.
	idxReq := httptest.NewRequest(http.MethodGet, "/bsq/", nil)
	idxReq.Host = "127.0.0.1:19501"
	idxRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(idxRec, idxReq)
	if idxRec.Code != http.StatusOK || !strings.Contains(idxRec.Body.String(), `src="./app.js"`) {
		t.Fatalf("GET /bsq/: status=%d body_has_app=%v", idxRec.Code, strings.Contains(idxRec.Body.String(), `src="./app.js"`))
	}

	swReq := httptest.NewRequest(http.MethodGet, "/bsq/sw.js", nil)
	swReq.Host = "127.0.0.1:19501"
	swRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(swRec, swReq)
	if swRec.Code != http.StatusOK {
		t.Fatalf("GET /bsq/sw.js: status=%d", swRec.Code)
	}
	if swa := swRec.Header().Get("Service-Worker-Allowed"); swa != "/bsq/" {
		t.Fatalf("GET /bsq/sw.js: Service-Worker-Allowed = %q, want /bsq/", swa)
	}

	// 3. Legacy /flightdeck dual-prefix: navigation redirects cleanly to /bsq/, while API & SW alias directly.
	for _, tc := range []struct {
		path     string
		wantCode int
		wantLoc  string
	}{
		{"/flightdeck?tab=inbox&approval=1", http.StatusFound, "/bsq/?tab=inbox&approval=1"},
		{"/flightdeck/?tab=inbox", http.StatusFound, "/bsq/?tab=inbox"},
		{"/flightdeck/inbox?foo=bar", http.StatusFound, "/bsq/inbox?foo=bar"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Host = "127.0.0.1:19501"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != tc.wantCode || rec.Header().Get("Location") != tc.wantLoc {
			t.Fatalf("GET %s: status=%d loc=%q, want %d %q", tc.path, rec.Code, rec.Header().Get("Location"), tc.wantCode, tc.wantLoc)
		}
	}

	legacySWReq := httptest.NewRequest(http.MethodGet, "/flightdeck/sw.js", nil)
	legacySWReq.Host = "127.0.0.1:19501"
	legacySWRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(legacySWRec, legacySWReq)
	if legacySWRec.Code != http.StatusOK || !strings.Contains(legacySWRec.Body.String(), "bsq-shell-v8") {
		t.Fatalf("GET /flightdeck/sw.js: status=%d", legacySWRec.Code)
	}

	// 4. Direct /bsq/api/v1/health and legacy /flightdeck/api/v1/* work directly.
	for _, hp := range []string{"/bsq/api/v1/health", "/flightdeck/api/v1/health"} {
		hReq := httptest.NewRequest(http.MethodGet, hp, nil)
		hReq.Host = "127.0.0.1:19501"
		hRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(hRec, hReq)
		if hRec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d", hp, hRec.Code)
		}
	}

	postReq := httptest.NewRequest(http.MethodPost, "/flightdeck/api/v1/approvals/"+id+"/resolve", strings.NewReader(`{"action":"approve"}`))
	postReq.Host = "box.tail123.ts.net"
	postReq.Header.Set("Origin", "https://box.tail123.ts.net")
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("Tailscale-User-Login", "dave@example.com")
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /flightdeck/api/v1/approvals/%s/resolve: status=%d body=%s", id, postRec.Code, postRec.Body.String())
	}

	// 5. Stripped requests (as forwarded by `tailscale serve --set-path /bsq`) also work.
	for _, tc := range []struct {
		path    string
		wantSWA string
	}{
		{"/", ""},
		{"/sw.js", "/bsq/"},
		{"/api/v1/health", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Host = "box.tail123.ts.net"
		req.Header.Set("Tailscale-User-Login", "dave@example.com")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("stripped GET %s: status=%d", tc.path, rec.Code)
		}
		if tc.wantSWA != "" && rec.Header().Get("Service-Worker-Allowed") != tc.wantSWA {
			t.Fatalf("stripped GET %s: Service-Worker-Allowed=%q, want %q", tc.path, rec.Header().Get("Service-Worker-Allowed"), tc.wantSWA)
		}
	}

	// 5. Root mount ("/") serves at / with Service-Worker-Allowed: /.
	rootSrv := NewServer(Config{BasePath: "/"}, ServerDependencies{
		StaticHandler: NewStaticHandlerWithBasePath("/"),
	})
	defer rootSrv.SSE().Close()

	rootSW := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rootSW.Host = "127.0.0.1:19501"
	rootSWRec := httptest.NewRecorder()
	rootSrv.Handler().ServeHTTP(rootSWRec, rootSW)
	if rootSWRec.Code != http.StatusOK || rootSWRec.Header().Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("root GET /sw.js: status=%d swa=%q", rootSWRec.Code, rootSWRec.Header().Get("Service-Worker-Allowed"))
	}
}

func TestApprovalInteractiveMenuResolutionInputs(t *testing.T) {
	cases := []struct {
		name    string
		item    RexBlockedItem
		excerpt string
		action  string
		choice  string
		text    string
		want    string
	}{
		{
			name: "agy permission approve uses Ctrl-K",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "agy", StateSeq: "1",
			},
			excerpt: "Allow bash tool call?\nPress Ctrl+K to approve",
			action:  "approve",
			want:    "\x0b",
		},
		{
			name: "agy permission deny uses Esc",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "agy", StateSeq: "2",
			},
			excerpt: "Allow bash tool call?",
			action:  "deny",
			want:    "\x1b",
		},
		{
			name: "agy excerpt fallback without app uses Ctrl-K",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", StateSeq: "3",
			},
			excerpt: "Run command? (Ctrl+K to allow)",
			action:  "approve",
			want:    "\x0b",
		},
		{
			name: "claude permission approve uses Enter",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "claude", StateSeq: "4",
			},
			excerpt: "Do you want to proceed?\n❯ 1. Yes\n  2. No",
			action:  "approve",
			want:    "\r",
		},
		{
			name: "claude permission deny uses Esc",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "claude", StateSeq: "5",
			},
			excerpt: "Do you want to proceed?\n❯ 1. Yes\n  2. No",
			action:  "deny",
			want:    "\x1b",
		},
		{
			name: "claude excerpt fallback without app uses Enter",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", StateSeq: "6",
			},
			excerpt: "❯ 1. Yes\n  2. Yes, and don't ask again",
			action:  "approve",
			want:    "\r",
		},
		{
			name: "explicit y/n prompt keeps y+CR even for agy",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "agy", StateSeq: "7",
			},
			excerpt: "Continue? [y/n]",
			action:  "approve",
			want:    "y\r",
		},
		{
			name: "choice and text actions pass through with CR",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "agy", StateSeq: "8",
			},
			action: "choice",
			choice: "2",
			want:   "2\r",
		},
		{
			name: "question approve keeps y+CR",
			item: RexBlockedItem{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "question", App: "agy", StateSeq: "9",
			},
			action: "approve",
			want:   "y\r",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rex := &fakeRexSource{
				items: []RexBlockedItem{tc.item},
				capture: map[string]string{
					tc.item.Host + ":" + tc.item.Session + ":" + tc.item.BlockID: tc.excerpt,
				},
			}
			disp := &fakeDispatcher{}
			eng := NewApprovalEngine(ApprovalEngineConfig{}, rex, nil, disp, nil, nil)
			if err := eng.Poll(context.Background()); err != nil {
				t.Fatalf("Poll: %v", err)
			}
			id := ApprovalID(tc.item.Host, tc.item.Session, tc.item.BlockID, tc.item.Kind, tc.item.StateSeq)
			if _, err := eng.Resolve(context.Background(), id, ResolveRequest{
				Action: tc.action,
				Choice: tc.choice,
				Text:   tc.text,
			}); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if len(disp.rexInputs) != 1 || disp.rexInputs[0] != tc.want {
				t.Fatalf("dispatched rexInputs=%q, want %q", disp.rexInputs, []string{tc.want})
			}
		})
	}
}

func TestApprovalEngineResolveStaleAutoDismisses(t *testing.T) {
	t.Parallel()

	t.Run("rex block no longer blocked auto-dismisses and returns ErrConflict", func(t *testing.T) {
		rex := &fakeRexSource{
			items: []RexBlockedItem{{
				Host: "local", Session: "FD-App", BlockID: "blk-1",
				Kind: "permission", App: "agy", StateSeq: "seq-1",
			}},
		}
		disp := &fakeDispatcher{}
		sse := NewSSEHub(time.Second, 16)
		defer sse.Close()
		eng := NewApprovalEngine(ApprovalEngineConfig{}, rex, nil, disp, nil, sse)
		if err := eng.Poll(context.Background()); err != nil {
			t.Fatalf("Poll: %v", err)
		}
		id := ApprovalID("local", "FD-App", "blk-1", "permission", "seq-1")

		// Block unblocked in terminal before mobile tap arrives.
		rex.items = nil
		_, err := eng.Resolve(context.Background(), id, ResolveRequest{Action: "approve"})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("expected ErrConflict, got %v", err)
		}
		if len(disp.rexInputs) != 0 {
			t.Fatalf("expected no rex input dispatched for stale block, got %v", disp.rexInputs)
		}
		got, ok := eng.Get(id)
		if !ok || got.ResolvedAt == nil || got.Resolution != "dismissed_in_terminal" {
			t.Fatalf("expected stale rex approval to be auto-dismissed, got %+v (ok=%v)", got, ok)
		}
	})

	t.Run("escalation already cleared auto-dismisses and returns ErrConflict", func(t *testing.T) {
		esc := &fakeEscalationSource{
			items: []EscalationItem{{
				Key: "esc-1", Host: "local", Session: "FD-App", Seq: "42",
				Agent: "cto", Tag: "escalate", Reason: "Need sign-off",
			}},
		}
		disp := &fakeDispatcher{}
		sse := NewSSEHub(time.Second, 16)
		defer sse.Close()
		eng := NewApprovalEngine(ApprovalEngineConfig{}, nil, esc, disp, nil, sse)
		if err := eng.Poll(context.Background()); err != nil {
			t.Fatalf("Poll: %v", err)
		}
		id := ApprovalID("local", "FD-App", "", "escalation", "42")

		// Escalation cleared on board before mobile tap arrives.
		esc.items = nil
		_, err := eng.Resolve(context.Background(), id, ResolveRequest{Action: "approve"})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("expected ErrConflict, got %v", err)
		}
		got, ok := eng.Get(id)
		if !ok || got.ResolvedAt == nil || got.Resolution != "cleared" {
			t.Fatalf("expected stale escalation to be auto-dismissed, got %+v (ok=%v)", got, ok)
		}
	})
}

func TestServerResolveApprovalStampsPrincipalAndTriggersOnResolved(t *testing.T) {
	esc := &fakeEscalationSource{items: []EscalationItem{{
		Key:     "esc:42",
		Host:    "local",
		Session: "FD-App",
		Seq:     "42",
		Agent:   "cto",
		Tag:     "[approval]",
		Reason:  "Merge PR #7",
		HeadSHA: "abc1234",
	}}}
	disp := &fakeDispatcher{}
	var callbackAP PendingApproval
	var callbackReq ResolveRequest
	eng := NewApprovalEngine(ApprovalEngineConfig{
		OnResolved: func(_ context.Context, ap PendingApproval, req ResolveRequest) {
			callbackAP = ap
			callbackReq = req
		},
	}, nil, esc, disp, nil, nil)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	id := ApprovalID("local", "FD-App", "", "escalation", "42")

	srv := NewServer(Config{}, ServerDependencies{
		Approvals: eng,
		Authenticator: TailscaleWhoIsAuth{
			TenantID: "acme",
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+id+"/resolve", strings.NewReader(`{"action":"approve","actor":"spoofed-actor"}`))
	req.Host = "127.0.0.1:19501"
	req.Header.Set("Origin", "http://127.0.0.1:19501")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Tailscale-User-Login", "alice@acme.io")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if callbackAP.ResolvedPrincipal == nil || callbackAP.ResolvedPrincipal.OrgID != "acme" || callbackAP.ResolvedPrincipal.UserID != "alice@acme.io" {
		t.Fatalf("expected authenticated Principal stamped on ResolvedPrincipal, got %+v", callbackAP.ResolvedPrincipal)
	}
	if callbackReq.Approver == nil || callbackReq.Approver.Email != "alice@acme.io" {
		t.Fatalf("expected Approver in OnResolved callback, got %+v", callbackReq.Approver)
	}
}
