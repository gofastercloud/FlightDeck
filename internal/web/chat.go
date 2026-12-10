package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/dash"
	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
)

// ChatMessage represents a unified chronological message in the CoS/PM chat bridge.
type ChatMessage struct {
	ID         string    `json:"id"`
	Source     string    `json:"source"` // "fleet_board" | "assistant_response" | "web"
	Host       string    `json:"host"`
	Session    string    `json:"session"`
	Project    string    `json:"project,omitempty"`
	From       string    `json:"from"`
	To         string    `json:"to,omitempty"`
	Text       string    `json:"text"`
	Timestamp  time.Time `json:"timestamp"`
	Seq        int64     `json:"seq,omitempty"`
	OriginHost string    `json:"origin_host,omitempty"`
}

// ChatSource fetches FleetBoard messages and the latest assistant response for
// a target (host, session).
type ChatSource interface {
	ListMessages(ctx context.Context, host, session, project string) ([]ChatMessage, error)
}

// ChatSendRequest describes a message posted to the CoS/PM chat bridge.
type ChatSendRequest struct {
	MsgID       string `json:"msg_id"`
	Text        string `json:"text"`
	Project     string `json:"project,omitempty"`
	TargetBlock string `json:"target_block,omitempty"`
	Direct      bool   `json:"direct,omitempty"`
	From        string `json:"from,omitempty"`
}

// ChatSendResult is returned by POST /api/v1/sessions/{host}/{session}/chat.
type ChatSendResult struct {
	MsgID        string    `json:"msg_id"`
	Host         string    `json:"host"`
	Session      string    `json:"session"`
	Project      string    `json:"project,omitempty"`
	TargetBlock  string    `json:"target_block,omitempty"`
	Direct       bool      `json:"direct"`
	Deduplicated bool      `json:"deduplicated"`
	SentAt       time.Time `json:"sent_at"`
}

// ChatSender dispatches outbound chat messages via FleetSend or SendToBlock.
type ChatSender interface {
	Send(ctx context.Context, host, session string, req ChatSendRequest) error
}

// DefaultChatSource merges flightdeck.ReadFleetMessages and
// dash.ExtractLastAssistantResponse.
type DefaultChatSource struct {
	Resolver SessionWorkspaceResolver
	Now      func() time.Time
}

// ListMessages implements ChatSource.
func (s *DefaultChatSource) ListMessages(ctx context.Context, host, session, project string) ([]ChatMessage, error) {
	var out []ChatMessage

	if strings.TrimSpace(project) != "" {
		boardMsgs, err := flightdeck.ReadFleetMessages(project, 0, "")
		if err == nil {
			for _, m := range boardMsgs {
				if m.To != session && m.From != session && m.To != "@all" {
					continue
				}
				ts, _ := time.Parse(time.RFC3339, m.TS)
				id := m.MsgID
				if id == "" {
					id = fmt.Sprintf("board-%d", m.Seq)
				}
				out = append(out, ChatMessage{
					ID:         id,
					Source:     "fleet_board",
					Host:       host,
					Session:    session,
					Project:    m.Project,
					From:       m.From,
					To:         m.To,
					Text:       m.Text,
					Timestamp:  ts,
					Seq:        m.Seq,
					OriginHost: m.OriginHost,
				})
			}
		}
	}

	var workdir string
	if s.Resolver != nil {
		workdir, _ = s.Resolver.ResolveWorkspace(ctx, host, session)
	}
	if resp, err := dash.ExtractLastAssistantResponse(dash.LastResponseOptions{
		Session: session,
		Workdir: workdir,
		Backend: "auto",
	}); err == nil && strings.TrimSpace(resp.Text) != "" {
		nowFn := s.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		out = append(out, ChatMessage{
			ID:        "assistant-" + resp.ConversationID,
			Source:    "assistant_response",
			Host:      host,
			Session:   session,
			Project:   project,
			From:      session,
			To:        "operator",
			Text:      resp.Text,
			Timestamp: nowFn().UTC(),
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Timestamp.Equal(out[j].Timestamp) {
			return out[i].Timestamp.Before(out[j].Timestamp)
		}
		return out[i].Seq < out[j].Seq
	})
	return out, nil
}

// DefaultChatSender routes outbound messages to flightdeck.FleetSend when a
// project is specified, or directly to a Rex block via `rex send` + `rex send-key`.
type DefaultChatSender struct{}

// Send implements ChatSender.
func (DefaultChatSender) Send(ctx context.Context, host, session string, req ChatSendRequest) error {
	if strings.TrimSpace(req.Project) != "" && strings.TrimSpace(req.TargetBlock) == "" {
		return flightdeck.FleetSend(flightdeck.FleetSendOptions{
			Project: req.Project,
			Host:    host,
			Session: session,
			From:    req.From,
			Message: req.Text,
			Direct:  req.Direct,
		})
	}

	block := strings.TrimSpace(req.TargetBlock)
	if block == "" {
		block = "orchestrator"
	}
	var baseArgs []string
	if host != "" && host != "local" {
		baseArgs = append(baseArgs, "-S", host)
	}
	sendArgs := append(append([]string{}, baseArgs...), "send", "-s", session, "-b", block, "--", req.Text)
	if out, err := exec.CommandContext(ctx, "rex", sendArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("rex send: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	keyArgs := append(append([]string{}, baseArgs...), "send-key", "-s", session, "-b", block, "enter")
	if out, err := exec.CommandContext(ctx, "rex", keyArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("rex send-key: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// idempotencyEntry stores a cached ChatSendResult with an expiry timestamp.
type idempotencyEntry struct {
	result    ChatSendResult
	expiresAt time.Time
}

const (
	// DefaultChatHistoryMax bounds the number of outbound operator messages
	// retained in memory per (host, session) pair.
	DefaultChatHistoryMax = 200

	fleetBoardDedupWindow = 5 * time.Second
)

// ChatBridge coordinates chat history retrieval, outbound message dispatch,
// bounded MsgID idempotency deduplication, per-session outbound history, and
// SSE broadcasting.
type ChatBridge struct {
	source     ChatSource
	sender     ChatSender
	sse        SSEBroadcaster
	ttl        time.Duration
	max        int
	maxHistory int
	now        func() time.Time

	mu      sync.Mutex
	cache   map[string]idempotencyEntry
	order   []string
	history map[string][]ChatMessage
}

// NewChatBridge constructs a ChatBridge with bounded idempotency cache.
func NewChatBridge(
	source ChatSource,
	sender ChatSender,
	sse SSEBroadcaster,
	ttl time.Duration,
	maxEntries int,
	now func() time.Time,
) *ChatBridge {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if maxEntries <= 0 {
		maxEntries = 1024
	}
	if now == nil {
		now = time.Now
	}
	return &ChatBridge{
		source:     source,
		sender:     sender,
		sse:        sse,
		ttl:        ttl,
		max:        maxEntries,
		maxHistory: DefaultChatHistoryMax,
		now:        now,
		cache:      make(map[string]idempotencyEntry),
		history:    make(map[string][]ChatMessage),
	}
}

// ListMessages retrieves the merged chronological message list, combining
// ChatSource messages with recorded outbound web messages and deduplicating.
func (b *ChatBridge) ListMessages(ctx context.Context, host, session, project string) ([]ChatMessage, error) {
	if b.source == nil {
		return nil, errors.New("chat source not configured")
	}
	sourceMsgs, err := b.source.ListMessages(ctx, host, session, project)
	if err != nil {
		return nil, err
	}

	sessionKey := host + "\x00" + session
	b.mu.Lock()
	recorded := append([]ChatMessage(nil), b.history[sessionKey]...)
	b.mu.Unlock()

	merged := make([]ChatMessage, 0, len(sourceMsgs)+len(recorded))
	seenIDs := make(map[string]struct{}, len(sourceMsgs)+len(recorded))

	for _, m := range sourceMsgs {
		if m.ID != "" {
			if _, ok := seenIDs[m.ID]; ok {
				continue
			}
			seenIDs[m.ID] = struct{}{}
		}
		merged = append(merged, m)
	}

	for _, m := range recorded {
		if m.ID != "" {
			if _, ok := seenIDs[m.ID]; ok {
				continue
			}
		}
		if matchesFleetBoardMessage(m, sourceMsgs) {
			continue
		}
		if m.ID != "" {
			seenIDs[m.ID] = struct{}{}
		}
		merged = append(merged, m)
	}

	sort.SliceStable(merged, func(i, j int) bool {
		if !merged[i].Timestamp.Equal(merged[j].Timestamp) {
			return merged[i].Timestamp.Before(merged[j].Timestamp)
		}
		return merged[i].Seq < merged[j].Seq
	})
	return merged, nil
}

func matchesFleetBoardMessage(outbound ChatMessage, sourceMsgs []ChatMessage) bool {
	for _, sm := range sourceMsgs {
		if sm.Source != "fleet_board" {
			continue
		}
		if sm.Text != outbound.Text || sm.To != outbound.To {
			continue
		}
		if outbound.From != "" && sm.From != "" && sm.From != outbound.From {
			continue
		}
		diff := sm.Timestamp.Sub(outbound.Timestamp)
		if diff < 0 {
			diff = -diff
		}
		if diff <= fleetBoardDedupWindow {
			return true
		}
	}
	return false
}

// Send dispatches a chat message, enforcing MsgID idempotency within the
// configured TTL and bounded cache capacity.
func (b *ChatBridge) Send(ctx context.Context, host, session string, req ChatSendRequest) (ChatSendResult, error) {
	if strings.TrimSpace(req.Text) == "" {
		return ChatSendResult{}, errors.New("chat message text must not be empty")
	}
	if b.sender == nil {
		return ChatSendResult{}, errors.New("chat sender not configured")
	}

	msgID := strings.TrimSpace(req.MsgID)
	cacheKey := host + "\x00" + session + "\x00" + msgID
	now := b.now()

	if msgID != "" {
		b.mu.Lock()
		b.evictExpiredLocked(now)
		if entry, ok := b.cache[cacheKey]; ok {
			b.mu.Unlock()
			dup := entry.result
			dup.Deduplicated = true
			return dup, nil
		}
		b.mu.Unlock()
	}

	if err := b.sender.Send(ctx, host, session, req); err != nil {
		return ChatSendResult{}, err
	}

	res := ChatSendResult{
		MsgID:        msgID,
		Host:         host,
		Session:      session,
		Project:      req.Project,
		TargetBlock:  req.TargetBlock,
		Direct:       req.Direct,
		Deduplicated: false,
		SentAt:       now.UTC(),
	}

	if msgID != "" {
		b.mu.Lock()
		b.evictExpiredLocked(now)
		// Double-check in case of concurrent identical MsgID.
		if entry, ok := b.cache[cacheKey]; ok {
			b.mu.Unlock()
			dup := entry.result
			dup.Deduplicated = true
			return dup, nil
		}
		for len(b.order) >= b.max {
			oldest := b.order[0]
			b.order = b.order[1:]
			delete(b.cache, oldest)
		}
		b.cache[cacheKey] = idempotencyEntry{
			result:    res,
			expiresAt: now.Add(b.ttl),
		}
		b.order = append(b.order, cacheKey)
		b.mu.Unlock()
	}

	if msgID == "" {
		msgID = fmt.Sprintf("web-%d", now.UnixNano())
	}
	from := strings.TrimSpace(req.From)
	if from == "" {
		from = "operator"
	}
	outbound := ChatMessage{
		ID:        msgID,
		Source:    "web",
		Host:      host,
		Session:   session,
		Project:   req.Project,
		From:      from,
		To:        session,
		Text:      req.Text,
		Timestamp: res.SentAt,
	}

	sessionKey := host + "\x00" + session
	b.mu.Lock()
	if b.history == nil {
		b.history = make(map[string][]ChatMessage)
	}
	hist := append(b.history[sessionKey], outbound)
	maxHist := b.maxHistory
	if maxHist <= 0 {
		maxHist = DefaultChatHistoryMax
	}
	if len(hist) > maxHist {
		hist = hist[len(hist)-maxHist:]
	}
	b.history[sessionKey] = hist
	b.mu.Unlock()

	if b.sse != nil {
		b.sse.Broadcast(SSEEvent{
			Type: EventChatMessage,
			Data: outbound,
		})
	}

	return res, nil
}

func (b *ChatBridge) evictExpiredLocked(now time.Time) {
	if len(b.order) == 0 {
		return
	}
	kept := b.order[:0]
	for _, k := range b.order {
		entry, ok := b.cache[k]
		if !ok || !now.Before(entry.expiresAt) {
			delete(b.cache, k)
			continue
		}
		kept = append(kept, k)
	}
	b.order = kept
}

// handleGetChat serves GET /api/v1/sessions/{host}/{session}/chat.
func (s *Server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSpace(r.PathValue("host"))
	session := strings.TrimSpace(r.PathValue("session"))
	if host == "" || session == "" {
		writeErrorJSON(w, http.StatusBadRequest, "host and session are required")
		return
	}
	if s.chat == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "chat bridge not configured")
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	msgs, err := s.chat.ListMessages(r.Context(), host, session, project)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host":     host,
		"session":  session,
		"messages": msgs,
	})
}

// handlePostChat serves POST /api/v1/sessions/{host}/{session}/chat.
func (s *Server) handlePostChat(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSpace(r.PathValue("host"))
	session := strings.TrimSpace(r.PathValue("session"))
	if host == "" || session == "" {
		writeErrorJSON(w, http.StatusBadRequest, "host and session are required")
		return
	}
	if s.chat == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "chat bridge not configured")
		return
	}
	var req ChatSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.From == "" {
		if ident, ok := IdentityFromContext(r.Context()); ok {
			req.From = ident.Login
		}
	}
	res, err := s.chat.Send(r.Context(), host, session, req)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
