package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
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

// DefaultChatSource merges bsq.ReadFleetMessages and the recent
// transcript turns from dash.ExtractRecentChatTurns.
type DefaultChatSource struct {
	Resolver SessionWorkspaceResolver
	// BrainDir and ClaudeDir override the transcript roots (tests); empty
	// means the dash package defaults.
	BrainDir  string
	ClaudeDir string
}

// chatTurnWindow is the number of recent transcript turns surfaced per session.
const chatTurnWindow = 20

// Message sources for transcript-derived turns.
const (
	sourceAssistant = "assistant_response"
	sourceUserTurn  = "transcript_user"
)

// ListMessages implements ChatSource.
func (s *DefaultChatSource) ListMessages(ctx context.Context, host, session, project string) ([]ChatMessage, error) {
	var out []ChatMessage

	if strings.TrimSpace(project) != "" {
		boardMsgs, err := bsq.ReadFleetMessages(project, 0, "")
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
	turns, err := dash.ExtractRecentChatTurns(dash.LastResponseOptions{
		Session: session,
		Workdir: workdir,
		Backend: "auto",

		BrainDir:  s.BrainDir,
		ClaudeDir: s.ClaudeDir,
	}, chatTurnWindow)
	if err == nil {
		for _, t := range turns {
			if strings.TrimSpace(t.Text) == "" {
				continue
			}
			m := ChatMessage{
				ID:        fmt.Sprintf("%s-%s-%d", t.Role, t.ConversationID, t.Index),
				Host:      host,
				Session:   session,
				Project:   project,
				Text:      t.Text,
				Timestamp: t.Timestamp,
			}
			if t.Role == "assistant" {
				m.Source, m.From, m.To = sourceAssistant, session, "operator"
			} else {
				m.Source, m.From, m.To = sourceUserTurn, "operator", session
			}
			out = append(out, m)
		}
	}

	sortChatMessages(out)
	return out, nil
}

func sortChatMessages(msgs []ChatMessage) {
	sort.SliceStable(msgs, func(i, j int) bool {
		if !msgs[i].Timestamp.Equal(msgs[j].Timestamp) {
			return msgs[i].Timestamp.Before(msgs[j].Timestamp)
		}
		if msgs[i].Seq != msgs[j].Seq {
			return msgs[i].Seq < msgs[j].Seq
		}
		return msgs[i].ID < msgs[j].ID
	})
}

// DefaultChatSender routes outbound messages to fleet.FleetSend when a
// project is specified, or directly to a Rex block via `rex send` + `rex send-key`.
type DefaultChatSender struct{}

// Send implements ChatSender.
func (DefaultChatSender) Send(ctx context.Context, host, session string, req ChatSendRequest) error {
	if strings.TrimSpace(req.Project) != "" && strings.TrimSpace(req.TargetBlock) == "" {
		return fleet.FleetSend(fleet.FleetSendOptions{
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
	watched map[string]*chatWatch
	polling atomic.Bool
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

	merged = dropTranscriptEchoes(merged)
	sortChatMessages(merged)
	b.noteAssistant(host, session, project, merged)
	return merged, nil
}

const (
	// transcriptEchoWindow bounds how far apart an outbound operator message and
	// its echoed transcript user turn may be when deduplicating.
	transcriptEchoWindow = 10 * time.Minute

	// Watched sessions stop being polled for new assistant replies once nobody
	// has fetched their chat for watchTTL; at most maxWatched are tracked.
	watchTTL   = 15 * time.Minute
	maxWatched = 32
)

func normaliseChatText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// dropTranscriptEchoes removes transcript user turns that merely echo an
// outbound operator ("web") message. Each web message consumes at most one
// transcript turn (the closest in time), so the web message (stable ID,
// available before the transcript flushes) is kept and no bubble is duplicated.
func dropTranscriptEchoes(msgs []ChatMessage) []ChatMessage {
	drop := make(map[int]struct{})
	for _, w := range msgs {
		if w.Source != "web" {
			continue
		}
		want := normaliseChatText(w.Text)
		best, bestDiff := -1, transcriptEchoWindow+1
		for ti, t := range msgs {
			if t.Source != sourceUserTurn {
				continue
			}
			if _, gone := drop[ti]; gone {
				continue
			}
			if normaliseChatText(t.Text) != want {
				continue
			}
			diff := t.Timestamp.Sub(w.Timestamp)
			if diff < 0 {
				diff = -diff
			}
			if diff <= transcriptEchoWindow && diff < bestDiff {
				best, bestDiff = ti, diff
			}
		}
		if best >= 0 {
			drop[best] = struct{}{}
		}
	}
	if len(drop) == 0 {
		return msgs
	}
	kept := make([]ChatMessage, 0, len(msgs)-len(drop))
	for i, m := range msgs {
		if _, gone := drop[i]; !gone {
			kept = append(kept, m)
		}
	}
	return kept
}

// latestAssistant returns the newest assistant_response message, if any.
func latestAssistant(msgs []ChatMessage) (ChatMessage, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Source == sourceAssistant {
			return msgs[i], true
		}
	}
	return ChatMessage{}, false
}

type chatWatch struct {
	host, session, project string
	lastAssistantID        string
	touched                time.Time
}

// noteAssistant records (host, session) as watched and remembers its latest
// assistant reply so PollAssistantUpdates only announces genuinely new ones.
func (b *ChatBridge) noteAssistant(host, session, project string, msgs []ChatMessage) {
	last, _ := latestAssistant(msgs)
	key := host + "\x00" + session
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watched == nil {
		b.watched = make(map[string]*chatWatch)
	}
	w, ok := b.watched[key]
	if !ok {
		if len(b.watched) >= maxWatched {
			var oldestKey string
			var oldest time.Time
			for k, v := range b.watched {
				if oldestKey == "" || v.touched.Before(oldest) {
					oldestKey, oldest = k, v.touched
				}
			}
			delete(b.watched, oldestKey)
		}
		w = &chatWatch{host: host, session: session}
		b.watched[key] = w
	}
	w.project = project
	w.touched = now
	w.lastAssistantID = last.ID
}

// PollAssistantUpdates re-reads each recently watched session and broadcasts a
// chat.message SSE event for every new assistant reply. It is safe to call
// concurrently and does nothing when no session is watched.
func (b *ChatBridge) PollAssistantUpdates(ctx context.Context) {
	if b.source == nil || b.sse == nil {
		return
	}
	now := b.now()
	b.mu.Lock()
	var targets []chatWatch
	for k, w := range b.watched {
		if now.Sub(w.touched) > watchTTL {
			delete(b.watched, k)
			continue
		}
		targets = append(targets, *w)
	}
	b.mu.Unlock()

	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		msgs, err := b.source.ListMessages(ctx, t.host, t.session, t.project)
		if err != nil {
			continue
		}
		last, ok := latestAssistant(msgs)
		if !ok || last.ID == t.lastAssistantID {
			continue
		}
		b.mu.Lock()
		w := b.watched[t.host+"\x00"+t.session]
		changed := w != nil && w.lastAssistantID != last.ID
		if changed {
			w.lastAssistantID = last.ID
		}
		b.mu.Unlock()
		if !changed {
			continue
		}
		b.sse.Broadcast(SSEEvent{
			Type: EventChatMessage,
			Data: map[string]any{
				"host":      t.host,
				"session":   t.session,
				"id":        last.ID,
				"source":    last.Source,
				"timestamp": last.Timestamp,
			},
		})
	}
}

// TriggerAssistantPoll runs PollAssistantUpdates in the background unless a
// poll is already in flight (single-flight, bounded by a timeout).
func (b *ChatBridge) TriggerAssistantPoll() {
	if !b.polling.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer b.polling.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		b.PollAssistantUpdates(ctx)
	}()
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
