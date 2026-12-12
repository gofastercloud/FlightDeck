package web

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/webpush"
)

type recordedCmd struct {
	name  string
	args  []string
	stdin string
}

type fakeWebRunner struct {
	calls []recordedCmd
	fn    func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

func (f *fakeWebRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, recordedCmd{
		name:  name,
		args:  append([]string(nil), args...),
		stdin: string(stdin),
	})
	if f.fn != nil {
		return f.fn(ctx, stdin, name, args...)
	}
	return nil, nil
}

func validTestSubKeys(t *testing.T) webpush.SubscriptionKeys {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return webpush.SubscriptionKeys{
		P256dh: base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(auth),
	}
}

func TestPushRoutes(t *testing.T) {
	dir := t.TempDir()
	vapid, err := webpush.LoadOrCreateVAPIDKeys(filepath.Join(dir, "vapid.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := webpush.NewStore(filepath.Join(dir, "subs.json"))

	srv := NewServer(Config{}, ServerDependencies{
		ExtraRoutes: func(mux *http.ServeMux) {
			RegisterPushRoutes(mux, vapid, store, nil, "", "/")
		},
	})

	t.Run("get vapid public key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/push/vapid-public-key", nil)
		req.Host = "127.0.0.1:19501"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["public_key"] != vapid.PublicKey {
			t.Fatalf("got %q, want %q", body["public_key"], vapid.PublicKey)
		}
	})

	keys := validTestSubKeys(t)
	endpoint := "https://fcm.googleapis.com/fcm/send/test-sub-1"

	t.Run("subscribe valid", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{
			"endpoint": endpoint,
			"keys":     keys,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/push/subscribe", bytes.NewReader(payload))
		req.Host = "127.0.0.1:19501"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		subs, err := store.List()
		if err != nil || len(subs) != 1 || subs[0].Endpoint != endpoint {
			t.Fatalf("unexpected subs: %+v err=%v", subs, err)
		}
	})

	t.Run("subscribe invalid endpoint returns 400", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{
			"endpoint": "https://evil.example.com/push",
			"keys":     keys,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/push/subscribe", bytes.NewReader(payload))
		req.Host = "127.0.0.1:19501"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("unsubscribe", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]string{"endpoint": endpoint})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/push/unsubscribe", bytes.NewReader(payload))
		req.Host = "127.0.0.1:19501"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		subs, err := store.List()
		if err != nil || len(subs) != 0 {
			t.Fatalf("expected empty store after unsubscribe, got %+v err=%v", subs, err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestWebPushAdapter(t *testing.T) {
	dir := t.TempDir()
	vapid, err := webpush.LoadOrCreateVAPIDKeys(filepath.Join(dir, "vapid.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := webpush.NewStore(filepath.Join(dir, "subs.json"))
	if err := store.Upsert(webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/sub-1",
		Keys:     validTestSubKeys(t),
	}); err != nil {
		t.Fatal(err)
	}

	var gotTopic, gotTTL string
	sender := webpush.NewSender(vapid, store, "mailto:test@localhost")
	sender.Client = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotTopic = r.Header.Get("Topic")
			gotTTL = r.Header.Get("TTL")
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		}),
	}

	adapter := &WebPushAdapter{
		Sender: sender,
		TTL:    45 * time.Minute,
		Origin: "https://pi.tailnet.ts.net",
	}
	ap := PendingApproval{
		ID:      "abcdef0123456789",
		Host:    "local",
		Session: "FD-Test",
		Kind:    "permission",
		Title:   "Approve tool call",
		Summary: "Allow bash?",
	}
	if err := adapter.NotifyApproval(context.Background(), ap); err != nil {
		t.Fatalf("NotifyApproval: %v", err)
	}
	if gotTopic != webpush.TopicForApproval(ap.ID) {
		t.Fatalf("topic=%q, want %q", gotTopic, webpush.TopicForApproval(ap.ID))
	}
	if gotTTL != "2700" {
		t.Fatalf("TTL=%q, want 2700", gotTTL)
	}
	if err := adapter.DismissApproval(context.Background(), ap); err != nil {
		t.Fatalf("DismissApproval: %v", err)
	}
}

func TestRexSourceAndActionDispatcherAdapters(t *testing.T) {
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case name == "rex" && strings.Contains(joined, "session.view"):
				return []byte(`{"windows":[{"layers":[{"blocks":[{"block_id":"blk-1","label":"orchestrator"}]}]}]}`), nil
			case name == "rex" && strings.Contains(joined, "block.method"):
				return []byte(`{"records":[{"id":"perm-1","state":"blocked","kind":"permission","app":"agy","title":"Run tests","msg":"Allow go test?","updated_at":"seq-42"}]}`), nil
			case name == "rex" && strings.Contains(joined, "capture"):
				return []byte("Allow go test? [y/n]"), nil
			case name == "git" && strings.Contains(joined, "rev-parse HEAD"):
				return []byte("deadbeef1234\n"), nil
			default:
				return nil, nil
			}
		},
	}

	rexSrc := &RexSourceAdapter{
		Discover: func(fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "FD-App", Workspace: "/tmp/app"},
				},
			}
		},
		Runner: runner,
	}

	items, err := rexSrc.ListBlocked(context.Background())
	if err != nil {
		t.Fatalf("ListBlocked: %v", err)
	}
	if len(items) != 1 || items[0].BlockID != "blk-1" || items[0].StateSeq != "seq-42" || items[0].App != "agy" {
		t.Fatalf("unexpected blocked items: %+v", items)
	}

	capOut, err := rexSrc.CaptureBlock(context.Background(), "local", "FD-App", "blk-1", 25)
	if err != nil || capOut != "Allow go test? [y/n]" {
		t.Fatalf("CaptureBlock: %q err=%v", capOut, err)
	}

	sha, err := rexSrc.CurrentHeadSHA(context.Background(), "local", "FD-App")
	if err != nil || sha != "deadbeef1234" {
		t.Fatalf("CurrentHeadSHA: %q err=%v", sha, err)
	}

	dispRunner := &fakeWebRunner{}
	var fleetSent fleet.FleetSendOptions
	disp := &ActionDispatcherAdapter{
		Runner: dispRunner,
		SendFn: func(opts fleet.FleetSendOptions) error {
			fleetSent = opts
			return nil
		},
	}
	if err := disp.SendRexInput(context.Background(), "local", "FD-App", "blk-1", "y\r"); err != nil {
		t.Fatalf("SendRexInput: %v", err)
	}
	if len(dispRunner.calls) != 2 || dispRunner.calls[0].args[3] != "send" || dispRunner.calls[1].args[3] != "send-key" {
		t.Fatalf("unexpected rex calls: %+v", dispRunner.calls)
	}

	// Ctrl-K (\x0b) sends `rex send-key ... ctrl+k` without trailing enter.
	dispRunner.calls = nil
	if err := disp.SendRexInput(context.Background(), "local", "FD-App", "blk-1", "\x0b"); err != nil {
		t.Fatalf("SendRexInput Ctrl-K: %v", err)
	}
	if len(dispRunner.calls) != 1 || dispRunner.calls[0].args[3] != "send-key" || dispRunner.calls[0].args[len(dispRunner.calls[0].args)-1] != "ctrl+k" {
		t.Fatalf("unexpected Ctrl-K rex calls: %+v", dispRunner.calls)
	}

	// Esc (\x1b) sends `rex send-key ... esc` without trailing enter.
	dispRunner.calls = nil
	if err := disp.SendRexInput(context.Background(), "local", "FD-App", "blk-1", "\x1b"); err != nil {
		t.Fatalf("SendRexInput Esc: %v", err)
	}
	if len(dispRunner.calls) != 1 || dispRunner.calls[0].args[3] != "send-key" || dispRunner.calls[0].args[len(dispRunner.calls[0].args)-1] != "esc" {
		t.Fatalf("unexpected Esc rex calls: %+v", dispRunner.calls)
	}

	// Bare CR (\r) sends `rex send-key ... enter` without `rex send`.
	dispRunner.calls = nil
	if err := disp.SendRexInput(context.Background(), "local", "FD-App", "blk-1", "\r"); err != nil {
		t.Fatalf("SendRexInput CR: %v", err)
	}
	if len(dispRunner.calls) != 1 || dispRunner.calls[0].args[3] != "send-key" || dispRunner.calls[0].args[len(dispRunner.calls[0].args)-1] != "enter" {
		t.Fatalf("unexpected CR rex calls: %+v", dispRunner.calls)
	}

	// Missing session or block_id fails fast before invoking rex.
	dispRunner.calls = nil
	if err := disp.SendRexInput(context.Background(), "local", "", "blk-1", "\x0b"); err == nil {
		t.Fatal("expected error for missing session")
	}
	if err := disp.SendRexInput(context.Background(), "local", "FD-App", "", "\x0b"); err == nil {
		t.Fatal("expected error for missing block_id")
	}
	if len(dispRunner.calls) != 0 {
		t.Fatalf("expected 0 rex calls on validation failure, got %+v", dispRunner.calls)
	}

	if err := disp.SendEscalationReply(context.Background(), PendingApproval{
		Host:    "local",
		Session: "FD-App",
		Project: "ProjX",
	}, ResolveRequest{Action: "approve", Actor: "alice@example.com"}); err != nil {
		t.Fatalf("SendEscalationReply: %v", err)
	}
	if fleetSent.Project != "ProjX" || !strings.Contains(fleetSent.Message, "[approved]") {
		t.Fatalf("unexpected FleetSendOptions: %+v", fleetSent)
	}
}

func TestEscalationSourceAdapter(t *testing.T) {
	ws := t.TempDir()
	ledgerDir := filepath.Join(ws, ".bsq")
	st, _, err := ledger.Open(ledger.Options{Dir: ledgerDir, DisableAutoCompact: true})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(ledger.EscalationInfo{ID: "esc-1", Pane: "cto-1", Reason: "Need approval"})
	if _, err := st.Append(ledger.Envelope{
		Type:    ledger.EventEscalationOpened,
		Session: "FD-App",
		Pane:    "cto-1",
		Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			if name == "git" {
				return []byte("abc1234\n"), nil
			}
			return nil, os.ErrNotExist
		},
	}

	escSrc := &EscalationSourceAdapter{
		Discover: func(fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "FD-App", Workspace: ws},
				},
			}
		},
		Runner: runner,
	}

	items, err := escSrc.ListEscalations(context.Background())
	if err != nil {
		t.Fatalf("ListEscalations: %v", err)
	}
	if len(items) != 1 || items[0].Reason != "Need approval" || items[0].HeadSHA != "abc1234" {
		t.Fatalf("unexpected escalations: %+v", items)
	}
}

func TestBuildApprovalNavigateURL(t *testing.T) {
	cases := []struct {
		origin   string
		basePath string
		id       string
		wantDeep string
		wantNav  string
	}{
		{
			origin:   "https://daves-macbook-pro.tail58a04f.ts.net",
			basePath: "/flightdeck",
			id:       "ap-123",
			wantDeep: "/flightdeck/?tab=inbox&approval=ap-123",
			wantNav:  "https://daves-macbook-pro.tail58a04f.ts.net/flightdeck/?tab=inbox&approval=ap-123",
		},
		{
			origin:   "https://daves-macbook-pro.tail58a04f.ts.net/",
			basePath: "/",
			id:       "ap-123",
			wantDeep: "/?tab=inbox&approval=ap-123",
			wantNav:  "https://daves-macbook-pro.tail58a04f.ts.net/?tab=inbox&approval=ap-123",
		},
		{
			origin:   "",
			basePath: "/flightdeck/",
			id:       "ap 1",
			wantDeep: "/flightdeck/?tab=inbox&approval=ap+1",
			wantNav:  "/flightdeck/?tab=inbox&approval=ap+1",
		},
	}
	for _, tc := range cases {
		deep, nav := BuildApprovalNavigateURL(tc.origin, tc.basePath, tc.id)
		if deep != tc.wantDeep || nav != tc.wantNav {
			t.Fatalf("BuildApprovalNavigateURL(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.origin, tc.basePath, tc.id, deep, nav, tc.wantDeep, tc.wantNav)
		}
	}
}

func TestFleetWorkspaceResolverAndDocsWiring(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# FlightDeck\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "docs", "guide.md"), []byte("# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	resolver := &FleetWorkspaceResolver{
		Discover: func(fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "FD-FlightDeck", Workspace: ws},
				},
			}
		},
	}

	docsBackend := &RemoteDocBackend{
		Local:    &LocalDocBackend{Resolver: resolver},
		Resolver: resolver,
	}
	srv := NewServer(Config{}, ServerDependencies{
		Docs:     docsBackend,
		Identity: TailscaleHeaderIdentity{},
	})

	// 1. Known local session lists docs with 200 OK (never 501).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/FD-FlightDeck/docs", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET docs: status %d, body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Docs []DocEntry `json:"docs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal docs: %v", err)
	}
	if len(listResp.Docs) != 2 {
		t.Fatalf("got %d docs, want 2: %+v", len(listResp.Docs), listResp.Docs)
	}

	// 2. Whitelisted doc read returns 200 OK with content.
	readRec := httptest.NewRecorder()
	readReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/FD-FlightDeck/docs/README.md", nil)
	srv.Handler().ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("GET README.md: status %d, body=%s", readRec.Code, readRec.Body.String())
	}
	var doc DocContent
	if err := json.Unmarshal(readRec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal doc: %v", err)
	}
	if doc.Content != "# FlightDeck\n" {
		t.Errorf("doc content = %q, want %q", doc.Content, "# FlightDeck\n")
	}

	// 3. Unknown session returns clean 404 Not Found (never 501).
	missingRec := httptest.NewRecorder()
	missingReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/unknown-session/docs", nil)
	srv.Handler().ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("GET unknown session docs: status %d, want 404, body=%s", missingRec.Code, missingRec.Body.String())
	}
}

func TestNewApprovalLedgerSinkAppendsApprovalResolvedEvent(t *testing.T) {
	ws := t.TempDir()
	sink := NewApprovalLedgerSink(nil, ws)
	ap := PendingApproval{
		ID:          "ap-99",
		Channel:     ChannelEscalation,
		Host:        "local",
		Session:     "FD-App",
		BlockID:     "orchestrator",
		ResolvedVia: ResolvedViaWeb,
		Resolution:  "approved",
		HeadSHA:     "deadbeef",
		ResolvedPrincipal: &Principal{
			OrgID:  "acme",
			UserID: "alice",
			Email:  "alice@acme.io",
			Roles:  []string{"owner"},
			Groups: []string{"platform"},
		},
	}
	sink(context.Background(), ap, ResolveRequest{
		Action:            "approve",
		BiometricVerified: true,
	})

	store, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(ws)})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	envs, _, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(envs) != 1 || envs[0].Type != ledger.EventApprovalResolved {
		t.Fatalf("expected 1 EventApprovalResolved, got %+v", envs)
	}
	var payload ledger.ApprovalResolvedPayload
	if err := json.Unmarshal(envs[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.OrgID != "acme" || payload.UserID != "alice" || !payload.BiometricVerified {
		t.Fatalf("unexpected ApprovalResolvedPayload: %+v", payload)
	}
}

func TestNewApprovalEngineWithIPC(t *testing.T) {
	ws := t.TempDir()
	sse := NewSSEHub(0, 16)
	defer sse.Close()

	eng, cleanup, err := NewApprovalEngineWithIPC(
		ApprovalEngineConfig{},
		ws,
		func(string) string { return "" },
		nil, nil, nil, nil, sse,
	)
	if err != nil {
		t.Fatalf("NewApprovalEngineWithIPC: %v", err)
	}
	defer cleanup()

	ap, created, err := eng.OpenDirect(context.Background(), policy.ApprovalIPCRequest{
		Source:    "hook",
		Session:   "FD-wire",
		RequestID: "req-wire-1",
		Title:     "Approve edit",
	})
	if err != nil || !created {
		t.Fatalf("OpenDirect: created=%v err=%v", created, err)
	}
	if _, err := eng.Resolve(context.Background(), ap.ID, ResolveRequest{Action: "approve", Actor: "dave"}); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if eng.Revision() != 2 {
		t.Fatalf("Revision = %d, want 2", eng.Revision())
	}
}

func TestResolveRexEventHosts(t *testing.T) {
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			if name == "rex" && len(args) >= 3 && args[len(args)-3] == "hosts" {
				return []byte(`{
					"hosts": [
						{"host": {"label": "remote-b", "endpoints": ["ssh://remote-b"]}, "held": false},
						{"host": {"label": "held-node", "endpoints": ["ssh://held-node"]}, "held": true},
						{"host": {"label": "empty-ep", "endpoints": []}, "held": false},
						{"host": {"label": "remote-a", "endpoints": ["tcp://10.0.0.2:7777"]}, "held": false}
					]
				}`), nil
			}
			return nil, nil
		},
	}

	got := ResolveRexEventHosts(context.Background(), RexEventHubOptions{
		Runner: runner,
		Discover: func(fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{
					{Host: "local", Session: "BS-1"},
					{Host: "remote-c", Session: "BS-2"},
				},
			}
		},
	})

	want := []string{"local", "remote-a", "remote-b", "remote-c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveRexEventHosts = %v, want %v", got, want)
	}
}

func TestStartRexEventHubMultiHostAndCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	writers := make(map[string]*io.PipeWriter)

	events, stopHub, hub := StartRexEventHub(ctx, RexEventHubOptions{
		Hosts: []string{"local", "remote-pi"},
		ClientOpts: fleet.RexEventClientOptions{
			ReconcileInterval: 30 * time.Second,
		},
		Opener: func(_ context.Context, host, _ string, _ bool) (io.ReadCloser, error) {
			pr, pw := io.Pipe()
			mu.Lock()
			writers[host] = pw
			mu.Unlock()
			return pr, nil
		},
	})
	defer stopHub()

	if hosts := hub.Hosts(); !reflect.DeepEqual(hosts, []string{"local", "remote-pi"}) {
		t.Fatalf("hub.Hosts() = %v, want [local remote-pi]", hosts)
	}

	// Wait for both host openers to connect.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(writers)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	localPW := writers["local"]
	remotePW := writers["remote-pi"]
	mu.Unlock()
	if localPW == nil || remotePW == nil {
		t.Fatalf("expected both local and remote-pi openers, got %d", len(writers))
	}

	_, _ = io.WriteString(localPW, `{"type":"status_changed","session":"BS-Local","status":"working"}`+"\n")
	_, _ = io.WriteString(remotePW, `{"type":"block_created","session":"BS-Remote","block_id":"b-9"}`+"\n")

	seen := make(map[string]fleet.RexEvent)
	waitDeadline := time.After(1 * time.Second)
	for len(seen) < 2 {
		select {
		case ev := <-events:
			if ev.Kind == fleet.RexEventStatusChanged || ev.Kind == fleet.RexEventBlockCreated {
				seen[ev.Host] = ev
			}
		case <-waitDeadline:
			t.Fatalf("timed out waiting for multi-host events, seen=%v", seen)
		}
	}

	if seen["local"].Status != "working" {
		t.Fatalf("local event = %+v, want status=working", seen["local"])
	}
	if seen["remote-pi"].BlockID != "b-9" {
		t.Fatalf("remote-pi event = %+v, want block_id=b-9", seen["remote-pi"])
	}

	stopHub()
	// Calling stopHub twice must be idempotent and leave events channel closed.
	stopHub()
	if _, ok := <-events; ok {
		t.Fatal("expected events channel to be closed after stopHub")
	}
}

func TestRexSourceAdapter_ExcludesNonAgentPanesAndTestTimeouts(t *testing.T) {
	runner := &fakeWebRunner{
		fn: func(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case name == "rex" && strings.Contains(joined, "session.view"):
				return []byte(`{"windows":[{"layers":[{"blocks":[` +
					`{"block_id":"blk-tests","label":"tests"},` +
					`{"block_id":"blk-dash","label":"dash"},` +
					`{"block_id":"blk-agents","label":"agents"},` +
					`{"block_id":"blk-prs","label":"prs"},` +
					`{"block_id":"blk-issues","label":"issues"},` +
					`{"block_id":"blk-fleet","label":"fleet"},` +
					`{"block_id":"blk-worker","label":"worker-1"},` +
					`{"block_id":"blk-orch","label":"orchestrator"}` +
					`]}]}]}`), nil
			case name == "rex" && strings.Contains(joined, "block.method"):
				body := string(stdin)
				if strings.Contains(body, "blk-tests") || strings.Contains(body, "blk-dash") ||
					strings.Contains(body, "blk-agents") || strings.Contains(body, "blk-prs") ||
					strings.Contains(body, "blk-issues") || strings.Contains(body, "blk-fleet") {
					t.Fatalf("unexpected block.method RPC for excluded pane: %s", body)
				}
				if strings.Contains(body, "blk-worker") {
					// Smoking-gun payload + excluded app even on a worker pane.
					return []byte(`{"records":[` +
						`{"id":"t1","state":"blocked","kind":"permission","app":"flightdeck-tests","title":"at=2026-12-12T05:46:07Z","msg":"TIMEOUT (3m0s)"},` +
						`{"id":"t2","state":"blocked","kind":"permission","app":"bsq-tests","title":"at=2026-12-12T05:46:07Z","msg":"FAIL pkg/foo"}` +
						`]}`), nil
				}
				return []byte(`{"records":[{"id":"p1","state":"blocked","kind":"permission","app":"agy","title":"PreToolUse run_command","msg":"Allow go test?"}]}`), nil
			default:
				return nil, nil
			}
		},
	}

	rexSrc := &RexSourceAdapter{
		Discover: func(fleet.FleetOptions) fleet.FleetReport {
			return fleet.FleetReport{
				Sessions: []fleet.FleetSession{{Host: "local", Session: "BS-App"}},
			}
		},
		Runner: runner,
	}

	items, err := rexSrc.ListBlocked(context.Background())
	if err != nil {
		t.Fatalf("ListBlocked: %v", err)
	}
	if len(items) != 1 || items[0].BlockID != "blk-orch" || items[0].App != "agy" {
		t.Fatalf("got items=%+v, want single blk-orch item", items)
	}
}

func TestWebPushAdapter_NotifyApprovalIntentFirst(t *testing.T) {
	dir := t.TempDir()
	vapid, err := webpush.LoadOrCreateVAPIDKeys(filepath.Join(dir, "vapid.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := webpush.NewStore(filepath.Join(dir, "subs.json"))
	if err := store.Upsert(webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/sub-intent",
		Keys:     validTestSubKeys(t),
	}); err != nil {
		t.Fatal(err)
	}
	var sent int
	sender := webpush.NewSender(vapid, store, "mailto:test@localhost")
	sender.Client = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			sent++
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}
	adapter := &WebPushAdapter{Sender: sender, Origin: "https://bsq.local"}

	ap := PendingApproval{
		ID:      "ap-push-1",
		Channel: ChannelIPC,
		Host:    "local",
		Session: "BS-app",
		Kind:    "permission",
		Title:   "PreToolUse run_command",
		Summary: "git push origin feat/xyz requires approval",
		Excerpt: "RAW_TERMINAL_DUMP_SHOULD_NOT_APPEAR",
	}
	title, body := FormatPushNotification(ap)
	if !strings.Contains(title, "Run git push on branch feat/xyz") {
		t.Fatalf("push title missing intent-first action: %q", title)
	}
	if strings.Contains(title, "RAW_TERMINAL_DUMP") || strings.Contains(body, "RAW_TERMINAL_DUMP") {
		t.Fatalf("push notification leaked raw terminal dump: title=%q body=%q", title, body)
	}
	if err := adapter.NotifyApproval(context.Background(), ap); err != nil {
		t.Fatalf("NotifyApproval: %v", err)
	}
	if sent != 1 {
		t.Fatalf("sent=%d, want 1", sent)
	}
}
