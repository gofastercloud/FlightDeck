// Package web implements the BorderSquirrel loopback-hardened HTTP API,
// dual-channel approval engine, read-only document browser, chat bridge,
// and real-time Server-Sent Events (SSE) hub.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// SSE event type constants emitted on GET /api/v1/events.
const (
	EventFleetTick         = "fleet.tick"
	EventApprovalOpened    = "approval.opened"
	EventApprovalResolved  = "approval.resolved"
	EventApprovalsSnapshot = "approvals.snapshot"
	EventChatMessage       = "chat.message"
	EventMQUpdated         = "mq.updated"
	EventRexEvent          = "rex_event"
)

// SSEEvent represents a single Server-Sent Event broadcast to connected clients.
type SSEEvent struct {
	ID   string `json:"id,omitempty"`
	Type string `json:"type"`
	Data any    `json:"data"`
}

// SSEBroadcaster publishes real-time events to subscribed clients.
type SSEBroadcaster interface {
	Broadcast(ev SSEEvent)
}

// SSEHub manages connected SSE clients, broadcasts events without blocking on
// slow consumers, and emits periodic keepalive comments.
type SSEHub struct {
	keepalive time.Duration
	bufSize   int

	mu      sync.RWMutex
	clients map[uint64]chan []byte
	closed  bool
	nextID  atomic.Uint64
	seq     atomic.Uint64

	tickHook  atomic.Pointer[func()]
	onConnect atomic.Pointer[func(send func(SSEEvent))]
}

// SetTickHook registers fn to run (synchronously, so it must return quickly
// or spawn its own work) after every fleet.tick broadcast. Passing nil clears
// the hook.
func (h *SSEHub) SetTickHook(fn func()) {
	if fn == nil {
		h.tickHook.Store(nil)
		return
	}
	h.tickHook.Store(&fn)
}

// SetOnConnectHook registers fn to run immediately whenever a client connects
// to GET /api/v1/events, allowing an authoritative initial snapshot to be sent
// to that client without broadcasting to other clients.
func (h *SSEHub) SetOnConnectHook(fn func(send func(SSEEvent))) {
	if fn == nil {
		h.onConnect.Store(nil)
		return
	}
	h.onConnect.Store(&fn)
}

// NewSSEHub constructs an SSEHub with the given keepalive interval and per-client
// channel buffer size. Defaults are applied when arguments are <= 0.
func NewSSEHub(keepalive time.Duration, bufSize int) *SSEHub {
	if keepalive <= 0 {
		keepalive = 15 * time.Second
	}
	if bufSize <= 0 {
		bufSize = 64
	}
	return &SSEHub{
		keepalive: keepalive,
		bufSize:   bufSize,
		clients:   make(map[uint64]chan []byte),
	}
}

// ClientCount returns the number of currently connected SSE clients.
func (h *SSEHub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// Close closes all client channels and marks the hub as closed.
func (h *SSEHub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for id, ch := range h.clients {
		close(ch)
		delete(h.clients, id)
	}
}

// Subscribe registers a new client channel and returns its ID and a cleanup
// function. If the hub is closed, ok is false.
func (h *SSEHub) Subscribe() (id uint64, ch <-chan []byte, unsubscribe func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, nil, func() {}, false
	}
	id = h.nextID.Add(1)
	c := make(chan []byte, h.bufSize)
	h.clients[id] = c
	unsub := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if existing, exists := h.clients[id]; exists {
			delete(h.clients, id)
			close(existing)
		}
	}
	return id, c, unsub, true
}

// Broadcast serialises ev into SSE wire format and enqueues it to every
// connected client non-blockingly. Slow clients drop the event rather than
// stalling publishers.
func (h *SSEHub) Broadcast(ev SSEEvent) {
	if ev.Type == "" {
		return
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("%d", h.seq.Add(1))
	}
	payload, err := json.Marshal(ev.Data)
	if err != nil {
		return
	}
	frame := []byte(fmt.Sprintf("id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, payload))

	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return
	}
	for _, ch := range h.clients {
		select {
		case ch <- frame:
		default:
			// Drop for slow consumer so publishers never block.
		}
	}
	h.mu.RUnlock()

	if ev.Type == EventFleetTick {
		if fn := h.tickHook.Load(); fn != nil {
			(*fn)()
		}
	}
}

// ServeHTTP handles GET /api/v1/events SSE streams.
func (h *SSEHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	_, ch, unsub, subscribed := h.Subscribe()
	if !subscribed {
		http.Error(w, "event hub closed", http.StatusServiceUnavailable)
		return
	}
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Send an initial comment so proxies/browsers establish the stream immediately.
	if _, err := w.Write([]byte(": connected\n\n")); err != nil {
		return
	}
	flusher.Flush()

	if fn := h.onConnect.Load(); fn != nil {
		writeErr := false
		(*fn)(func(ev SSEEvent) {
			if writeErr || ev.Type == "" {
				return
			}
			id := ev.ID
			if id == "" {
				id = fmt.Sprintf("%d", h.seq.Add(1))
			}
			payload, err := json.Marshal(ev.Data)
			if err != nil {
				return
			}
			frame := []byte(fmt.Sprintf("id: %s\nevent: %s\ndata: %s\n\n", id, ev.Type, payload))
			if _, err := w.Write(frame); err != nil {
				writeErr = true
				return
			}
			flusher.Flush()
		})
		if writeErr {
			return
		}
	}

	ticker := time.NewTicker(h.keepalive)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case frame, open := <-ch:
			if !open {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// RunKeepaliveContext is a convenience helper that closes the hub when ctx is cancelled.
func (h *SSEHub) RunKeepaliveContext(ctx context.Context) {
	<-ctx.Done()
	h.Close()
}
