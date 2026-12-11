package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubChatSource struct {
	messages []ChatMessage
}

func (s *stubChatSource) ListMessages(_ context.Context, _, _, _ string) ([]ChatMessage, error) {
	return append([]ChatMessage(nil), s.messages...), nil
}

type stubChatSender struct {
	calls atomic.Int32
}

func (s *stubChatSender) Send(_ context.Context, _, _ string, _ ChatSendRequest) error {
	s.calls.Add(1)
	return nil
}

func TestChatBridgePostGetRoundTripAndChronologicalMerge(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	now := base.Add(10 * time.Second)
	src := &stubChatSource{
		messages: []ChatMessage{
			{
				ID:        "board-1",
				Source:    "fleet_board",
				Host:      "local",
				Session:   "BS-BorderSquirrel",
				From:      "BS-PM",
				To:        "BS-BorderSquirrel",
				Text:      "Initial dispatch",
				Timestamp: base,
				Seq:       1,
			},
			{
				ID:        "assistant-1",
				Source:    "assistant_response",
				Host:      "local",
				Session:   "BS-BorderSquirrel",
				From:      "BS-BorderSquirrel",
				To:        "operator",
				Text:      "Working on it now",
				Timestamp: base.Add(20 * time.Second),
			},
		},
	}
	sender := &stubChatSender{}
	bridge := NewChatBridge(src, sender, nil, time.Minute, 64, func() time.Time { return now })

	srv := NewServer(Config{}, ServerDependencies{
		Chat:     bridge,
		Identity: TailscaleHeaderIdentity{},
	})

	// POST outbound message.
	body := `{"msg_id":"m-100","text":"Status check please"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19501/api/v1/sessions/local/BS-BorderSquirrel/chat", bytes.NewBufferString(body))
	req.Header.Set("Origin", "http://127.0.0.1:19501")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Tailscale-User-Login", "dave")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /chat: status %d, body=%s", rec.Code, rec.Body.String())
	}

	// Simulate page reload by calling GET twice.
	for attempt := 1; attempt <= 2; attempt++ {
		getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/BS-BorderSquirrel/chat", nil)
		getRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(getRec, getReq)
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET /chat (attempt %d): status %d", attempt, getRec.Code)
		}
		var payload struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.Unmarshal(getRec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal GET /chat: %v", err)
		}
		if len(payload.Messages) != 3 {
			t.Fatalf("attempt %d: got %d messages, want 3: %+v", attempt, len(payload.Messages), payload.Messages)
		}
		if payload.Messages[0].ID != "board-1" || payload.Messages[1].ID != "m-100" || payload.Messages[2].ID != "assistant-1" {
			t.Fatalf("attempt %d: unexpected chronological order: %+v", attempt, payload.Messages)
		}
		if payload.Messages[1].Source != "web" || payload.Messages[1].From != "dave" {
			t.Errorf("attempt %d: outbound message metadata = %+v", attempt, payload.Messages[1])
		}
	}
}

func TestChatBridgeDeduplication(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 8, 5, 0, 0, time.UTC)
	src := &stubChatSource{}
	sender := &stubChatSender{}
	bridge := NewChatBridge(src, sender, nil, time.Minute, 64, func() time.Time { return now })

	// Duplicate POST with same msg_id should only record once and send once.
	for i := 0; i < 2; i++ {
		res, err := bridge.Send(context.Background(), "local", "BS-BorderSquirrel", ChatSendRequest{
			MsgID: "dup-1",
			Text:  "Hello CoS",
			From:  "dave",
		})
		if err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
		if i == 1 && !res.Deduplicated {
			t.Errorf("second Send expected Deduplicated=true")
		}
	}
	if sender.calls.Load() != 1 {
		t.Errorf("sender calls = %d, want 1", sender.calls.Load())
	}

	// If ChatSource also returns the same ID or matching fleet_board entry, ListMessages deduplicates.
	src.messages = []ChatMessage{
		{
			ID:        "board-99",
			Source:    "fleet_board",
			Host:      "local",
			Session:   "BS-BorderSquirrel",
			From:      "dave",
			To:        "BS-BorderSquirrel",
			Text:      "Hello CoS",
			Timestamp: now.Add(1 * time.Second),
			Seq:       99,
		},
	}
	msgs, err := bridge.ListMessages(context.Background(), "local", "BS-BorderSquirrel", "BorderSquirrel")
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != "board-99" {
		t.Fatalf("expected 1 deduplicated fleet_board message, got %+v", msgs)
	}
}

func TestChatBridgeRingBufferBounds(t *testing.T) {
	t.Parallel()

	tick := time.Date(2026, 12, 10, 8, 10, 0, 0, time.UTC)
	bridge := NewChatBridge(&stubChatSource{}, &stubChatSender{}, nil, time.Minute, 64, func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	})

	total := DefaultChatHistoryMax + 15
	for i := 0; i < total; i++ {
		if _, err := bridge.Send(context.Background(), "local", "BS-BorderSquirrel", ChatSendRequest{
			MsgID: fmt.Sprintf("m-%d", i),
			Text:  fmt.Sprintf("msg %d", i),
		}); err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
	}

	msgs, err := bridge.ListMessages(context.Background(), "local", "BS-BorderSquirrel", "")
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != DefaultChatHistoryMax {
		t.Fatalf("got %d messages, want %d", len(msgs), DefaultChatHistoryMax)
	}
	if msgs[0].ID != "m-15" {
		t.Errorf("oldest retained ID = %q, want m-15", msgs[0].ID)
	}
}

func TestChatBridgeOperatorMessageSurvivesRefetchWithEmptySource(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	bridge := NewChatBridge(&stubChatSource{}, &stubChatSender{}, nil, time.Minute, 64, func() time.Time { return now })
	srv := NewServer(Config{}, ServerDependencies{Chat: bridge, Identity: TailscaleHeaderIdentity{}})

	post := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19501/api/v1/sessions/local/S1/chat", bytes.NewBufferString(`{"msg_id":"m-1","text":"**hello** world"}`))
	post.Header.Set("Origin", "http://127.0.0.1:19501")
	post.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, post)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body.String())
	}

	for i := 0; i < 3; i++ {
		get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/S1/chat", nil)
		grec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(grec, get)
		var payload struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.Unmarshal(grec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Messages) != 1 || payload.Messages[0].ID != "m-1" || payload.Messages[0].Source != "web" || payload.Messages[0].Text != "**hello** world" {
			t.Fatalf("refetch %d: %+v", i, payload.Messages)
		}
	}

	// A different session must not see it.
	other := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/S2/chat", nil)
	orec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(orec, other)
	if strings.Contains(orec.Body.String(), "m-1") {
		t.Fatalf("message leaked across sessions: %s", orec.Body.String())
	}
}

type captureBroadcaster struct {
	mu     sync.Mutex
	events []SSEEvent
}

func (c *captureBroadcaster) Broadcast(ev SSEEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *captureBroadcaster) snapshot() []SSEEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]SSEEvent(nil), c.events...)
}

func writeChatTranscript(t *testing.T, brainDir, conv string, lines []string) {
	t.Helper()
	dir := filepath.Join(brainDir, conv, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte(strings.Join(lines, "\n") + "\n")
	for _, name := range []string{"transcript.jsonl", "transcript_full.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func chatTranscriptLines(base time.Time, assistantTexts ...string) []string {
	ts := func(d time.Duration) string { return base.Add(d).UTC().Format(time.RFC3339) }
	lines := []string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","created_at":"` + ts(0) + `","content":"BSQ_ROLE=orchestrator is ACTIVE (session: BS-Chat)"}`,
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"` + ts(time.Second) + `","content":"Work in /Users/dave/Code/chatrepo"}`,
	}
	for i, txt := range assistantTexts {
		lines = append(lines, fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","model":"gemini-4-neon-high","content":%q}`,
			i+2, ts(time.Duration(i+2)*time.Second), txt))
	}
	return lines
}

func TestDefaultChatSourceKeepsRealTranscriptTimestamps(t *testing.T) {
	t.Parallel()
	brainDir := t.TempDir()
	// Assistant reply written well in the past; it must never be stamped "now".
	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	writeChatTranscript(t, brainDir, "conv-a", chatTranscriptLines(base, "older reply"))

	src := &DefaultChatSource{BrainDir: brainDir, ClaudeDir: t.TempDir()}
	msgs, err := src.ListMessages(context.Background(), "local", "BS-Chat", "")
	if err != nil {
		t.Fatal(err)
	}
	var assistant *ChatMessage
	for i := range msgs {
		if msgs[i].Source == "assistant_response" {
			assistant = &msgs[i]
		}
	}
	if assistant == nil {
		t.Fatalf("no assistant message in %+v", msgs)
	}
	want := base.Add(2 * time.Second)
	if !assistant.Timestamp.Equal(want) {
		t.Errorf("assistant timestamp = %v, want transcript time %v", assistant.Timestamp, want)
	}
	if assistant.ID != "assistant-conv-a-2" {
		t.Errorf("assistant ID = %q, want stable transcript-derived ID", assistant.ID)
	}

	// Operator message posted now must sort after the older assistant reply, and
	// a newer assistant reply must sort last.
	bridge := NewChatBridge(src, &stubChatSender{}, nil, time.Minute, 16, nil)
	if _, err := bridge.Send(context.Background(), "local", "BS-Chat", ChatSendRequest{MsgID: "op-1", Text: "any update?"}); err != nil {
		t.Fatal(err)
	}
	// The newest reply lands after the operator message was sent.
	lines := chatTranscriptLines(base, "older reply")
	lines = append(lines, `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"`+
		time.Now().UTC().Add(time.Second).Format(time.RFC3339)+`","model":"gemini-4-neon-high","content":"newest reply"}`)
	writeChatTranscript(t, brainDir, "conv-a", lines)

	got, err := bridge.ListMessages(context.Background(), "local", "BS-Chat", "")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range got {
		if m.Source == "assistant_response" || m.Source == "web" {
			texts = append(texts, m.Text)
		}
	}
	wantOrder := []string{"older reply", "any update?", "newest reply"}
	if strings.Join(texts, "|") != strings.Join(wantOrder, "|") {
		t.Errorf("order = %v, want %v", texts, wantOrder)
	}
}

func TestChatBridgeDedupesTranscriptEchoOfOutbound(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	src := &stubChatSource{messages: []ChatMessage{
		{ID: "assistant-c-2", Source: "assistant_response", From: "S", To: "operator", Text: "old", Timestamp: now.Add(-time.Minute)},
		{ID: "user-c-3", Source: "transcript_user", From: "operator", To: "S", Text: "  status   please ", Timestamp: now.Add(2 * time.Second)},
		{ID: "assistant-c-4", Source: "assistant_response", From: "S", To: "operator", Text: "new", Timestamp: now.Add(5 * time.Second)},
	}}
	bridge := NewChatBridge(src, &stubChatSender{}, nil, time.Minute, 16, func() time.Time { return now })
	if _, err := bridge.Send(context.Background(), "local", "S", ChatSendRequest{MsgID: "op-1", Text: "status please"}); err != nil {
		t.Fatal(err)
	}
	got, err := bridge.ListMessages(context.Background(), "local", "S", "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	want := "assistant-c-2|op-1|assistant-c-4"
	if strings.Join(ids, "|") != want {
		t.Errorf("ids = %v, want %s", ids, want)
	}

	// Before the transcript flushes the outbound message must still be present.
	src.messages = src.messages[:1]
	got, _ = bridge.ListMessages(context.Background(), "local", "S", "")
	if len(got) != 2 || got[1].ID != "op-1" {
		t.Errorf("outbound vanished before transcript flush: %+v", got)
	}
}

func TestChatBridgeBroadcastsNewAssistantReply(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	src := &stubChatSource{messages: []ChatMessage{
		{ID: "assistant-c-2", Source: "assistant_response", Text: "old", Timestamp: base},
	}}
	sse := &captureBroadcaster{}
	bridge := NewChatBridge(src, &stubChatSender{}, sse, time.Minute, 16, func() time.Time { return base })

	// Nothing watched yet: no events.
	bridge.PollAssistantUpdates(context.Background())
	if n := len(sse.snapshot()); n != 0 {
		t.Fatalf("unexpected events before any GET: %d", n)
	}
	if _, err := bridge.ListMessages(context.Background(), "local", "S", ""); err != nil {
		t.Fatal(err)
	}
	bridge.PollAssistantUpdates(context.Background())
	if n := len(sse.snapshot()); n != 0 {
		t.Fatalf("unchanged reply must not broadcast, got %d events", n)
	}

	src.messages = append(src.messages, ChatMessage{ID: "assistant-c-5", Source: "assistant_response", Text: "fresh", Timestamp: base.Add(time.Minute)})
	bridge.PollAssistantUpdates(context.Background())
	bridge.PollAssistantUpdates(context.Background()) // idempotent
	evs := sse.snapshot()
	if len(evs) != 1 || evs[0].Type != EventChatMessage {
		t.Fatalf("events = %+v, want one chat.message", evs)
	}
	data, _ := evs[0].Data.(map[string]any)
	if data["host"] != "local" || data["session"] != "S" || data["id"] != "assistant-c-5" {
		t.Errorf("event payload = %+v", data)
	}
}

func TestSSEHubTickHookRunsOnFleetTick(t *testing.T) {
	t.Parallel()
	hub := NewSSEHub(time.Second, 4)
	var n atomic.Int32
	hub.SetTickHook(func() { n.Add(1) })
	hub.Broadcast(SSEEvent{Type: EventChatMessage, Data: map[string]any{}})
	hub.Broadcast(SSEEvent{Type: EventFleetTick, Data: map[string]any{}})
	if n.Load() != 1 {
		t.Errorf("tick hook calls = %d, want 1", n.Load())
	}
}
