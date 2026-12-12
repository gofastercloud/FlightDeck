package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRexEventLine(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)

	t.Run("empty and whitespace lines", func(t *testing.T) {
		for _, line := range []string{"", "   ", "\t\n"} {
			ev, ok, err := ParseRexEventLine("local", []byte(line), fixedNow)
			if err != nil {
				t.Fatalf("expected nil err for %q, got %v", line, err)
			}
			if ok {
				t.Fatalf("expected ok=false for %q, got %+v", line, ev)
			}
		}
	})

	t.Run("malformed JSON returns error", func(t *testing.T) {
		_, ok, err := ParseRexEventLine("local", []byte(`{"type": "session_created"`), fixedNow)
		if err == nil {
			t.Fatal("expected parse error for malformed JSON")
		}
		if ok {
			t.Fatal("expected ok=false on malformed JSON")
		}
	})

	t.Run("snake_case and dot notation kinds", func(t *testing.T) {
		cases := []struct {
			rawLine  string
			wantKind RexEventKind
		}{
			{`{"type":"session_created","session":"alpha"}`, RexEventSessionCreated},
			{`{"event":"session.removed","session":"alpha"}`, RexEventSessionRemoved},
			{`{"type":"session.changed","session_id":"s-1"}`, RexEventSessionChanged},
			{`{"type":"window_created","window_id":"w-1"}`, RexEventWindowCreated},
			{`{"type":"window.closed","window_id":"w-1"}`, RexEventWindowClosed},
			{`{"type":"block_created","block_id":"b-1"}`, RexEventBlockCreated},
			{`{"type":"block.closed","block_id":"b-1"}`, RexEventBlockClosed},
			{`{"type":"client_attached","session":"alpha"}`, RexEventClientAttached},
			{`{"type":"attach","session":"alpha"}`, RexEventClientAttached},
			{`{"type":"client_detached","session":"alpha"}`, RexEventClientDetached},
			{`{"type":"detach","session":"alpha"}`, RexEventClientDetached},
		}

		for _, tc := range cases {
			ev, ok, err := ParseRexEventLine("remote-a", []byte(tc.rawLine), fixedNow)
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.rawLine, err)
			}
			if !ok {
				t.Fatalf("expected ok=true for %s", tc.rawLine)
			}
			if ev.Kind != tc.wantKind {
				t.Fatalf("for %s: got kind %q, want %q", tc.rawLine, ev.Kind, tc.wantKind)
			}
			if ev.Host != "remote-a" {
				t.Fatalf("got host %q, want remote-a", ev.Host)
			}
			if !ev.Timestamp.Equal(fixedNow) {
				t.Fatalf("got timestamp %v, want %v", ev.Timestamp, fixedNow)
			}
		}
	})

	t.Run("OSC 7501 status normalisation", func(t *testing.T) {
		cases := []struct {
			rawLine    string
			wantStatus string
		}{
			{`{"type":"status_changed","status":"working","block_id":"b-1"}`, "working"},
			{`{"type":"custom","data":{"state":"blocked","block_id":"b-2"}}`, "waiting"},
			{`{"type":"osc_7501","state":"waiting"}`, "waiting"},
			{`{"type":"custom","status":"idle"}`, "idle"},
			{`{"type":"custom","osc":{"state":"done"}}`, "idle"},
			{`{"type":"custom","osc":{"state":"clear"}}`, "idle"},
		}

		for _, tc := range cases {
			ev, ok, err := ParseRexEventLine("", []byte(tc.rawLine), fixedNow)
			if err != nil || !ok {
				t.Fatalf("parse failed for %s: ok=%v err=%v", tc.rawLine, ok, err)
			}
			if ev.Kind != RexEventStatusChanged {
				t.Fatalf("for %s: got kind %q, want %q", tc.rawLine, ev.Kind, RexEventStatusChanged)
			}
			if ev.Status != tc.wantStatus {
				t.Fatalf("for %s: got status %q, want %q", tc.rawLine, ev.Status, tc.wantStatus)
			}
		}
	})
}

func TestRexEventClientInstantDeliveryAndMalformedSkip(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	opened := make(chan struct{}, 1)

	client := NewRexEventClient(RexEventClientOptions{
		Host:              "local",
		ReconcileInterval: -1, // disabled for deterministic stream assertions
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			select {
			case opened <- struct{}{}:
			default:
			}
			return pr, nil
		},
	})

	sub, unsub := client.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- client.Run(ctx)
	}()

	<-opened

	// Include a malformed line and an oversized (>1MB) valid JSON line.
	hugePadding := strings.Repeat("x", 1200*1024)
	lines := []string{
		`{"type":"session_created","session":"alpha","session_id":"s-1"}`,
		`{"type":"window_created","session":"alpha","window_id":"w-1"}`,
		`{not-valid-json`,
		`{"type":"block_closed","session":"alpha","block_id":"b-1"}`,
		`{"type":"client_attached","session":"alpha"}`,
		`{"type":"custom","status":"working","block_id":"b-2"}`,
		`{"type":"custom","state":"blocked","block_id":"b-2"}`,
		fmt.Sprintf(`{"type":"custom","status":"idle","block_id":"b-2","payload":{"pad":%q}}`, hugePadding),
	}

	go func() {
		for _, l := range lines {
			_, _ = io.WriteString(pw, l+"\n")
		}
	}()

	want := []struct {
		kind   RexEventKind
		status string
	}{
		{RexEventSessionCreated, ""},
		{RexEventWindowCreated, ""},
		{RexEventBlockClosed, ""},
		{RexEventClientAttached, ""},
		{RexEventStatusChanged, "working"},
		{RexEventStatusChanged, "waiting"},
		{RexEventStatusChanged, "idle"},
	}

	for i, w := range want {
		select {
		case ev := <-sub:
			if ev.Kind != w.kind {
				t.Fatalf("event %d: got kind %q, want %q", i, ev.Kind, w.kind)
			}
			if ev.Status != w.status {
				t.Fatalf("event %d: got status %q, want %q", i, ev.Status, w.status)
			}
			if ev.Host != "local" {
				t.Fatalf("event %d: got host %q, want local", i, ev.Host)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for event %d (%q)", i, w.kind)
		}
	}

	if !client.Connected() {
		t.Fatal("expected client.Connected() to be true while stream is active")
	}

	cancel()
	_ = pw.Close()

	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Run to exit")
	}
}

func TestRexEventClientExponentialBackoffAndReconnect(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	var attemptTimes []time.Time
	var mu sync.Mutex

	pr, pw := io.Pipe()

	client := NewRexEventClient(RexEventClientOptions{
		Host:              "remote-a",
		InitialBackoff:    25 * time.Millisecond,
		MaxBackoff:        100 * time.Millisecond,
		ReconcileInterval: -1,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			mu.Lock()
			attemptTimes = append(attemptTimes, time.Now())
			mu.Unlock()

			n := attempts.Add(1)
			if n <= 2 {
				return nil, fmt.Errorf("dial failed attempt %d", n)
			}
			return pr, nil
		},
	})

	sub, unsub := client.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- client.Run(ctx)
	}()

	// Expect two stream_error events before the 3rd attempt connects.
	for i := 0; i < 2; i++ {
		select {
		case ev := <-sub:
			if ev.Kind != RexEventStreamError {
				t.Fatalf("expected stream_error on attempt %d, got %q", i+1, ev.Kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for stream_error %d", i+1)
		}
	}

	// Send an event on the recovered stream.
	_, _ = io.WriteString(pw, `{"type":"session_created","session":"recovered"}`+"\n")

	select {
	case ev := <-sub:
		if ev.Kind != RexEventSessionCreated || ev.Session != "recovered" {
			t.Fatalf("unexpected recovered event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for recovered event")
	}

	mu.Lock()
	if len(attemptTimes) < 3 {
		mu.Unlock()
		t.Fatalf("expected at least 3 attempts, got %d", len(attemptTimes))
	}
	firstGap := attemptTimes[1].Sub(attemptTimes[0])
	secondGap := attemptTimes[2].Sub(attemptTimes[1])
	mu.Unlock()

	if firstGap < 20*time.Millisecond {
		t.Fatalf("first backoff gap too short: %v", firstGap)
	}
	if secondGap < 40*time.Millisecond {
		t.Fatalf("second exponential backoff gap too short: %v", secondGap)
	}

	cancel()
	_ = pw.Close()
	<-runDone
}

func TestRexEventClientUnavailableFallbackToReconcile(t *testing.T) {
	t.Parallel()

	var statusCalls atomic.Int32
	client := NewRexEventClient(RexEventClientOptions{
		Host:              "local",
		InitialBackoff:    60 * time.Millisecond,
		MaxBackoff:        120 * time.Millisecond,
		ReconcileInterval: 35 * time.Millisecond,
		OnStatus: func(connected bool, err error) {
			statusCalls.Add(1)
		},
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			return nil, errors.New("rex binary not found")
		},
	})

	sub, unsub := client.Subscribe()
	defer unsub()

	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- client.Run(ctx)
	}()

	var gotErr, gotReconcile int
	for {
		select {
		case ev := <-sub:
			switch ev.Kind {
			case RexEventStreamError:
				gotErr++
			case RexEventReconcile:
				gotReconcile++
			}
		case err := <-runDone:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected DeadlineExceeded, got %v", err)
			}
			if gotErr == 0 {
				t.Fatal("expected at least one RexEventStreamError")
			}
			if gotReconcile < 2 {
				t.Fatalf("expected at least 2 RexEventReconcile fallback ticks, got %d", gotReconcile)
			}
			if statusCalls.Load() == 0 {
				t.Fatal("expected OnStatus callback to be invoked")
			}
			return
		}
	}
}

func TestRexEventClientMultiSubscriberAndSlowConsumerNonBlocking(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	client := NewRexEventClient(RexEventClientOptions{
		Host:              "local",
		BufferSize:        2,
		ReconcileInterval: -1,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			return pr, nil
		},
	})

	fastSub, unsubFast := client.Subscribe()
	slowSub, unsubSlow := client.Subscribe()
	defer unsubSlow()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- client.Run(ctx)
	}()

	// Write 5 events one at a time, draining fastSub after each while never draining
	// slowSub. slowSub must not block fastSub or the stream loop.
	for i := 0; i < 5; i++ {
		if _, err := fmt.Fprintf(pw, `{"type":"session_changed","session":"s-%d"}`+"\n", i); err != nil {
			t.Fatalf("write event %d: %v", i, err)
		}
		select {
		case ev := <-fastSub:
			wantSession := fmt.Sprintf("s-%d", i)
			if ev.Session != wantSession {
				t.Fatalf("fastSub[%d]: got %q, want %q", i, ev.Session, wantSession)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("fastSub blocked at index %d because of slowSub", i)
		}
	}

	// Slow subscriber keeps the newest buffered events (size 2: s-3, s-4).
	for _, wantSession := range []string{"s-3", "s-4"} {
		select {
		case ev := <-slowSub:
			if ev.Session != wantSession {
				t.Fatalf("slowSub: got %q, want %q", ev.Session, wantSession)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out reading slowSub for %s", wantSession)
		}
	}

	// Unsubscribing closes the channel cleanly and is idempotent.
	unsubFast()
	unsubFast()
	if _, ok := <-fastSub; ok {
		t.Fatal("expected fastSub channel to be closed after unsubscribe")
	}

	cancel()
	_ = pw.Close()
	<-runDone
}

func TestRexEventHubMultiHostFanIn(t *testing.T) {
	t.Parallel()

	localPR, localPW := io.Pipe()
	remotePR, remotePW := io.Pipe()

	hub := NewRexEventHub(RexEventClientOptions{
		ReconcileInterval: -1,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			switch host {
			case "local":
				return localPR, nil
			case "host-1":
				return remotePR, nil
			default:
				return nil, fmt.Errorf("unknown host %q", host)
			}
		},
	})

	hub.AddHost("")
	hub.AddHost("host-1")
	hub.AddHost("host-1") // idempotent

	if got := hub.Hosts(); !reflect.DeepEqual(got, []string{"host-1", "local"}) {
		t.Fatalf("Hosts() = %v, want [host-1 local]", got)
	}

	sub, unsub := hub.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- hub.Run(ctx)
	}()

	go func() {
		_, _ = io.WriteString(localPW, `{"type":"session_created","session":"local-sess"}`+"\n")
		_, _ = io.WriteString(remotePW, `{"type":"block_created","session":"remote-sess","block_id":"b-9"}`+"\n")
	}()

	seenHosts := make(map[string]RexEvent)
	for len(seenHosts) < 2 {
		select {
		case ev := <-sub:
			if ev.Kind == RexEventSessionCreated || ev.Kind == RexEventBlockCreated {
				seenHosts[ev.Host] = ev
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for multi-host events, got %v", seenHosts)
		}
	}

	if seenHosts["local"].Session != "local-sess" {
		t.Fatalf("unexpected local event: %+v", seenHosts["local"])
	}
	if seenHosts["host-1"].BlockID != "b-9" {
		t.Fatalf("unexpected remote event: %+v", seenHosts["host-1"])
	}

	hub.RemoveHost("host-1")
	if got := hub.Hosts(); !reflect.DeepEqual(got, []string{"local"}) {
		t.Fatalf("Hosts() after RemoveHost = %v, want [local]", got)
	}

	cancel()
	_ = localPW.Close()
	_ = remotePW.Close()

	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Hub.Run to exit")
	}
}

func TestBuildRexEventsArgs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		host    string
		session string
		all     bool
		want    []string
	}{
		{
			name: "local default",
			want: []string{"--autostart=false", "events", "--json"},
		},
		{
			name: "local explicit label omitted",
			host: "local",
			all:  true,
			want: []string{"--autostart=false", "events", "--all", "--json"},
		},
		{
			name:    "remote with session",
			host:    "host-1",
			session: "dev",
			all:     true, // session takes precedence over --all
			want:    []string{"--autostart=false", "--server", "host-1", "events", "-s", "dev", "--json"},
		},
		{
			name: "remote with all",
			host: "host-2",
			all:  true,
			want: []string{"--autostart=false", "--server", "host-2", "events", "--all", "--json"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildRexEventsArgs(tc.host, tc.session, tc.all)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BuildRexEventsArgs(%q, %q, %v) = %v, want %v", tc.host, tc.session, tc.all, got, tc.want)
			}
		})
	}
}

func TestDefaultRexEventStreamOpenerSubprocessLifecycle(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	fakeRex := filepath.Join(tmpDir, "fake-rex")
	script := "#!/bin/sh\nprintf '{\"type\":\"session_created\",\"session\":\"demo\",\"args\":\"%s\"}\\n' \"$*\"\nsleep 30\n"
	if err := os.WriteFile(fakeRex, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake rex script: %v", err)
	}

	opener := DefaultRexEventStreamOpener(fakeRex)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rc, err := opener(ctx, "host-1", "dev", false)
	if err != nil {
		t.Fatalf("opener failed: %v", err)
	}

	lineBuf := make([]byte, 1024)
	n, err := rc.Read(lineBuf)
	if err != nil && n == 0 {
		_ = rc.Close()
		t.Fatalf("read from fake rex stream failed: %v", err)
	}

	var got struct {
		Type    string `json:"type"`
		Session string `json:"session"`
		Args    string `json:"args"`
	}
	if err := json.Unmarshal(lineBuf[:n], &got); err != nil {
		_ = rc.Close()
		t.Fatalf("unmarshal fake rex line %q: %v", string(lineBuf[:n]), err)
	}

	wantArgs := "--autostart=false --server host-1 events -s dev --json"
	if got.Args != wantArgs {
		_ = rc.Close()
		t.Fatalf("got args %q, want %q", got.Args, wantArgs)
	}

	if err := rc.Close(); err != nil {
		t.Fatalf("unexpected Close() error: %v", err)
	}
}
