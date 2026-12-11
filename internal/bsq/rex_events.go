package bsq

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultRexInitialBackoff    = 250 * time.Millisecond
	defaultRexMaxBackoff        = 15 * time.Second
	defaultRexReconcileInterval = 45 * time.Second
	defaultRexEventBufferSize   = 64
	defaultRexStreamReadBufSize = 64 * 1024
)

// RexEventKind classifies normalised events emitted by RexEventClient and RexEventHub.
type RexEventKind string

const (
	RexEventSessionCreated RexEventKind = "session_created"
	RexEventSessionRemoved RexEventKind = "session_removed"
	RexEventSessionChanged RexEventKind = "session_changed"
	RexEventWindowCreated  RexEventKind = "window_created"
	RexEventWindowClosed   RexEventKind = "window_closed"
	RexEventBlockCreated   RexEventKind = "block_created"
	RexEventBlockClosed    RexEventKind = "block_closed"
	RexEventStatusChanged  RexEventKind = "status_changed" // OSC 7501 working/waiting/idle transitions
	RexEventClientAttached RexEventKind = "client_attached"
	RexEventClientDetached RexEventKind = "client_detached"
	RexEventReconcile      RexEventKind = "reconcile"    // periodic 30-60s safety-net tick
	RexEventStreamError    RexEventKind = "stream_error" // disconnect/fallback signal
	RexEventCustom         RexEventKind = "custom"
)

// RexEvent represents a single normalised event from `rex events --json`,
// a safety-net reconcile tick, or a stream error notification.
type RexEvent struct {
	Kind      RexEventKind    `json:"kind"`
	RawType   string          `json:"raw_type,omitempty"`
	Host      string          `json:"host,omitempty"`
	Session   string          `json:"session,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	WindowID  string          `json:"window_id,omitempty"`
	BlockID   string          `json:"block_id,omitempty"`
	Status    string          `json:"status,omitempty"` // normalised OSC 7501: working | waiting | idle
	Timestamp time.Time       `json:"timestamp"`
	Raw       json.RawMessage `json:"raw,omitempty"`
	Err       error           `json:"-"`
}

// RexEventStreamOpener opens a newline-delimited JSON stream for a host/session.
// Injectable for pure-Go unit tests without a live Rex daemon.
type RexEventStreamOpener func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error)

// RexEventClientOptions configures a RexEventClient instance.
type RexEventClientOptions struct {
	Host              string        // optional remote Rex server label/address (empty = local)
	Session           string        // optional session filter (-s <session>)
	All               bool          // pass --all when Session == ""
	RexBin            string        // defaults to "rex"
	InitialBackoff    time.Duration // default 250ms
	MaxBackoff        time.Duration // default 15s
	ReconcileInterval time.Duration // safety-net reconcile tick; 0 defaults to 45s, <0 clamps to 0 (disables)
	BufferSize        int           // subscriber channel buffer, default 64
	Opener            RexEventStreamOpener
	OnStatus          func(connected bool, err error) // optional observability hook
}

// BuildRexEventsArgs builds the CLI argument slice for `rex events --json`.
func BuildRexEventsArgs(host, session string, all bool) []string {
	args := []string{"--autostart=false"}
	if h := strings.TrimSpace(host); h != "" && h != "local" {
		args = append(args, "--server", h)
	}
	args = append(args, "events")
	if s := strings.TrimSpace(session); s != "" {
		args = append(args, "-s", s)
	} else if all {
		args = append(args, "--all")
	}
	args = append(args, "--json")
	return args
}

// DefaultRexEventStreamOpener spawns `rex --autostart=false [--server <host>] events [-s <session> | --all] --json`
// and returns stdout as an io.ReadCloser whose Close() terminates and reaps the child process.
func DefaultRexEventStreamOpener(rexBin string) RexEventStreamOpener {
	bin := strings.TrimSpace(rexBin)
	if bin == "" {
		bin = "rex"
	}
	return func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
		args := BuildRexEventsArgs(host, session, all)
		cmd := exec.CommandContext(ctx, bin, args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, fmt.Errorf("rex events stdout pipe: %w", err)
		}
		if err := cmd.Start(); err != nil {
			_ = stdout.Close()
			return nil, fmt.Errorf("start %s events: %w", bin, err)
		}
		return &rexProcessStream{
			rc:  stdout,
			cmd: cmd,
		}, nil
	}
}

type rexProcessStream struct {
	rc        io.ReadCloser
	cmd       *exec.Cmd
	closeOnce sync.Once
	closeErr  error
}

func (s *rexProcessStream) Read(p []byte) (int, error) {
	return s.rc.Read(p)
}

func (s *rexProcessStream) Close() error {
	s.closeOnce.Do(func() {
		readCloseErr := s.rc.Close()
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		waitErr := s.cmd.Wait()
		if readCloseErr != nil {
			s.closeErr = readCloseErr
			return
		}
		// Ignore wait error after forced kill during shutdown.
		_ = waitErr
	})
	return s.closeErr
}

// ParseRexEventLine parses a single NDJSON line from `rex events --json`.
// Empty or whitespace-only lines return ok=false, err=nil.
// Malformed JSON lines return ok=false, err!=nil so callers can skip them without crashing.
func ParseRexEventLine(host string, line []byte, now time.Time) (RexEvent, bool, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return RexEvent{}, false, nil
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return RexEvent{}, false, fmt.Errorf("parse rex event JSON: %w", err)
	}

	if now.IsZero() {
		now = time.Now()
	}

	rawCopy := make([]byte, len(trimmed))
	copy(rawCopy, trimmed)

	rawType := firstJSONString(rawMap, "type", "event", "kind")
	resolvedHost := strings.TrimSpace(host)
	if resolvedHost == "" {
		resolvedHost = firstJSONString(rawMap, "host", "server")
	}

	session := firstJSONString(rawMap, "session", "session_name", "label")
	sessionID := firstJSONString(rawMap, "session_id")
	windowID := firstJSONString(rawMap, "window_id")
	blockID := firstJSONString(rawMap, "block_id")
	rawStatus := firstJSONString(rawMap, "status", "state")

	// Also inspect nested payload objects commonly used by custom/OSC events.
	for _, nestedKey := range []string{"data", "payload", "osc", "params"} {
		if nestedRaw, ok := rawMap[nestedKey]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(nestedRaw, &nested); err == nil {
				if session == "" {
					session = firstJSONString(nested, "session", "session_name", "label")
				}
				if sessionID == "" {
					sessionID = firstJSONString(nested, "session_id")
				}
				if windowID == "" {
					windowID = firstJSONString(nested, "window_id")
				}
				if blockID == "" {
					blockID = firstJSONString(nested, "block_id")
				}
				if rawStatus == "" {
					rawStatus = firstJSONString(nested, "status", "state")
				}
			}
		}
	}

	ts := now
	if tsStr := firstJSONString(rawMap, "timestamp", "ts", "time"); tsStr != "" {
		if parsedTS, err := parseRexTimestamp(tsStr); err == nil {
			ts = parsedTS
		}
	}

	normStatus := normaliseOSCStatus(rawStatus)
	kind := mapRexEventKind(rawType, normStatus)

	return RexEvent{
		Kind:      kind,
		RawType:   rawType,
		Host:      resolvedHost,
		Session:   session,
		SessionID: sessionID,
		WindowID:  windowID,
		BlockID:   blockID,
		Status:    normStatus,
		Timestamp: ts,
		Raw:       json.RawMessage(rawCopy),
	}, true, nil
}

func firstJSONString(m map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func parseRexTimestamp(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func normaliseOSCStatus(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	switch s {
	case "working", "busy", "running", "active":
		return "working"
	case "waiting", "blocked", "permission", "question", "auth", "needs_input", "attention":
		return "waiting"
	case "idle", "done", "clear", "ready", "stopped", "completed":
		return "idle"
	default:
		return s
	}
}

func mapRexEventKind(rawType, normStatus string) RexEventKind {
	norm := strings.ToLower(strings.TrimSpace(rawType))
	norm = strings.ReplaceAll(norm, ".", "_")
	norm = strings.ReplaceAll(norm, "-", "_")

	switch norm {
	case "session_created":
		return RexEventSessionCreated
	case "session_removed", "session_closed", "session_deleted":
		return RexEventSessionRemoved
	case "session_changed", "session_updated", "session_renamed":
		return RexEventSessionChanged
	case "window_created", "window_opened":
		return RexEventWindowCreated
	case "window_closed", "window_removed":
		return RexEventWindowClosed
	case "block_created", "block_opened", "pane_created":
		return RexEventBlockCreated
	case "block_closed", "block_removed", "pane_closed":
		return RexEventBlockClosed
	case "status_changed", "osc_7501", "osc7501", "program_status", "block_status":
		return RexEventStatusChanged
	case "client_attached", "attach", "client_joined", "client_connected":
		return RexEventClientAttached
	case "client_detached", "detach", "client_left", "client_disconnected":
		return RexEventClientDetached
	case "reconcile":
		return RexEventReconcile
	case "stream_error":
		return RexEventStreamError
	default:
		if normStatus != "" && (norm == "" || norm == "custom" || norm == "block_custom" || norm == "osc" || norm == "status") {
			return RexEventStatusChanged
		}
		return RexEventCustom
	}
}

// RexEventClient streams events from `rex events --json`, automatically reconnects
// with exponential backoff, and emits periodic safety-net reconcile ticks.
type RexEventClient struct {
	host              string
	session           string
	all               bool
	initialBackoff    time.Duration
	maxBackoff        time.Duration
	reconcileInterval time.Duration
	bufferSize        int
	opener            RexEventStreamOpener
	onStatus          func(connected bool, err error)

	connected atomic.Bool

	mu     sync.RWMutex
	subs   map[uint64]chan RexEvent
	nextID uint64
}

// NewRexEventClient constructs a RexEventClient with sensible defaults.
func NewRexEventClient(opts RexEventClientOptions) *RexEventClient {
	initialBackoff := opts.InitialBackoff
	if initialBackoff <= 0 {
		initialBackoff = defaultRexInitialBackoff
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultRexMaxBackoff
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}

	reconcileInterval := opts.ReconcileInterval
	if reconcileInterval < 0 {
		reconcileInterval = 0
	} else if reconcileInterval == 0 {
		reconcileInterval = defaultRexReconcileInterval
	}

	bufSize := opts.BufferSize
	if bufSize <= 0 {
		bufSize = defaultRexEventBufferSize
	}

	opener := opts.Opener
	if opener == nil {
		opener = DefaultRexEventStreamOpener(opts.RexBin)
	}

	return &RexEventClient{
		host:              strings.TrimSpace(opts.Host),
		session:           strings.TrimSpace(opts.Session),
		all:               opts.All,
		initialBackoff:    initialBackoff,
		maxBackoff:        maxBackoff,
		reconcileInterval: reconcileInterval,
		bufferSize:        bufSize,
		opener:            opener,
		onStatus:          opts.OnStatus,
		subs:              make(map[uint64]chan RexEvent),
	}
}

// Connected reports whether the underlying Rex event stream is currently connected.
func (c *RexEventClient) Connected() bool {
	return c.connected.Load()
}

// Subscribe registers a non-blocking event subscriber and returns its channel
// alongside an idempotent unsubscribe function.
func (c *RexEventClient) Subscribe() (<-chan RexEvent, func()) {
	ch := make(chan RexEvent, c.bufferSize)

	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.subs[id] = ch
	c.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			c.mu.Lock()
			if existing, ok := c.subs[id]; ok {
				delete(c.subs, id)
				close(existing)
			}
			c.mu.Unlock()
		})
	}
	return ch, unsub
}

// Run streams events until ctx is cancelled, reconnecting with capped exponential
// backoff and emitting safety-net reconcile ticks while connected or disconnected.
func (c *RexEventClient) Run(ctx context.Context) error {
	var reconcileCh <-chan time.Time
	if c.reconcileInterval > 0 {
		ticker := time.NewTicker(c.reconcileInterval)
		defer ticker.Stop()
		reconcileCh = ticker.C
	}

	backoff := c.initialBackoff

	for {
		if err := ctx.Err(); err != nil {
			c.setConnected(false, err)
			return err
		}

		stream, err := c.opener(ctx, c.host, c.session, c.all)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				c.setConnected(false, ctxErr)
				return ctxErr
			}
			c.setConnected(false, err)
			c.publish(RexEvent{
				Kind:      RexEventStreamError,
				Host:      c.host,
				Session:   c.session,
				Timestamp: time.Now(),
				Err:       err,
			})
			if waitErr := c.waitBackoff(ctx, backoff, reconcileCh); waitErr != nil {
				return waitErr
			}
			backoff = nextBackoff(backoff, c.maxBackoff)
			continue
		}

		c.setConnected(true, nil)
		streamErr, healthyEvent := c.consumeStream(ctx, stream, reconcileCh, func() {
			backoff = c.initialBackoff
		})
		_ = stream.Close()

		if ctxErr := ctx.Err(); ctxErr != nil {
			c.setConnected(false, ctxErr)
			return ctxErr
		}

		if healthyEvent {
			backoff = c.initialBackoff
		}

		if streamErr == nil {
			streamErr = io.EOF
		}
		c.setConnected(false, streamErr)
		c.publish(RexEvent{
			Kind:      RexEventStreamError,
			Host:      c.host,
			Session:   c.session,
			Timestamp: time.Now(),
			Err:       streamErr,
		})

		if waitErr := c.waitBackoff(ctx, backoff, reconcileCh); waitErr != nil {
			return waitErr
		}
		backoff = nextBackoff(backoff, c.maxBackoff)
	}
}

type streamLineResult struct {
	line []byte
	err  error
}

func (c *RexEventClient) consumeStream(
	ctx context.Context,
	stream io.ReadCloser,
	reconcileCh <-chan time.Time,
	onHealthy func(),
) (error, bool) {
	lines := make(chan streamLineResult, 16)
	readerDone := make(chan struct{})

	go func() {
		defer close(readerDone)
		defer close(lines)
		reader := bufio.NewReaderSize(stream, defaultRexStreamReadBufSize)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				lineCopy := make([]byte, len(line))
				copy(lineCopy, line)
				select {
				case lines <- streamLineResult{line: lineCopy}:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				select {
				case lines <- streamLineResult{err: err}:
				case <-ctx.Done():
				}
				return
			}
		}
	}()

	defer func() {
		_ = stream.Close()
		<-readerDone
	}()

	healthy := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err(), healthy
		case <-reconcileCh:
			c.emitReconcile()
		case res, ok := <-lines:
			if !ok {
				return io.EOF, healthy
			}
			if len(res.line) > 0 {
				ev, parsed, parseErr := ParseRexEventLine(c.host, res.line, time.Now())
				if parseErr == nil && parsed {
					healthy = true
					if onHealthy != nil {
						onHealthy()
					}
					c.publish(ev)
				}
			}
			if res.err != nil {
				return res.err, healthy
			}
		}
	}
}

func (c *RexEventClient) waitBackoff(ctx context.Context, d time.Duration, reconcileCh <-chan time.Time) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-reconcileCh:
			c.emitReconcile()
		case <-timer.C:
			return nil
		}
	}
}

func (c *RexEventClient) emitReconcile() {
	c.publish(RexEvent{
		Kind:      RexEventReconcile,
		Host:      c.host,
		Session:   c.session,
		Timestamp: time.Now(),
	})
}

func (c *RexEventClient) setConnected(connected bool, err error) {
	prev := c.connected.Swap(connected)
	if c.onStatus != nil && (prev != connected || err != nil) {
		c.onStatus(connected, err)
	}
}

func (c *RexEventClient) publish(ev RexEvent) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	for _, ch := range c.subs {
		publishNonBlocking(ch, ev)
	}
}

func publishNonBlocking(ch chan RexEvent, ev RexEvent) {
	select {
	case ch <- ev:
		return
	default:
	}

	// Coalesce redundant reconcile ticks when a consumer is already backed up.
	if ev.Kind == RexEventReconcile {
		return
	}

	// Drop the oldest buffered event so the stream loop never blocks on a slow consumer.
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- ev:
	default:
	}
}

func nextBackoff(current, max time.Duration) time.Duration {
	if current <= 0 {
		return defaultRexInitialBackoff
	}
	next := current * 2
	if next > max || next < current {
		return max
	}
	return next
}

// RexEventHub fans in RexEventClient streams from multiple hosts (local and remote)
// into a single unified subscriber feed.
type RexEventHub struct {
	baseOpts RexEventClientOptions

	mu      sync.RWMutex
	hosts   map[string]*hubHostEntry
	subs    map[uint64]chan RexEvent
	nextID  uint64
	runCtx  context.Context
	running bool
	wg      sync.WaitGroup
}

type hubHostEntry struct {
	host   string
	client *RexEventClient
	cancel context.CancelFunc
}

// NewRexEventHub creates a multi-host RexEventHub using baseOpts as the template
// for per-host RexEventClient instances.
func NewRexEventHub(baseOpts RexEventClientOptions) *RexEventHub {
	return &RexEventHub{
		baseOpts: baseOpts,
		hosts:    make(map[string]*hubHostEntry),
		subs:     make(map[uint64]chan RexEvent),
	}
}

// AddHost registers host with the hub. If Run is already active, streaming for
// host starts immediately. Adding an already-registered host is a no-op.
func (h *RexEventHub) AddHost(host string) {
	key := normaliseHubHost(host)

	h.mu.Lock()
	defer h.mu.Unlock()

	if _, exists := h.hosts[key]; exists {
		return
	}

	opts := h.baseOpts
	opts.Host = key
	entry := &hubHostEntry{
		host:   key,
		client: NewRexEventClient(opts),
	}
	h.hosts[key] = entry

	if h.running && h.runCtx != nil {
		h.startHostLocked(h.runCtx, entry)
	}
}

// RemoveHost stops streaming for host (if running) and removes it from the hub.
func (h *RexEventHub) RemoveHost(host string) {
	key := normaliseHubHost(host)

	h.mu.Lock()
	entry, exists := h.hosts[key]
	if exists {
		delete(h.hosts, key)
	}
	h.mu.Unlock()

	if exists && entry.cancel != nil {
		entry.cancel()
	}
}

// Hosts returns the sorted list of currently registered host names.
func (h *RexEventHub) Hosts() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()

	out := make([]string, 0, len(h.hosts))
	for k := range h.hosts {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Subscribe registers a non-blocking subscriber for unified events across all hosts.
func (h *RexEventHub) Subscribe() (<-chan RexEvent, func()) {
	bufSize := h.baseOpts.BufferSize
	if bufSize <= 0 {
		bufSize = defaultRexEventBufferSize
	}
	ch := make(chan RexEvent, bufSize)

	h.mu.Lock()
	id := h.nextID
	h.nextID++
	h.subs[id] = ch
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			if existing, ok := h.subs[id]; ok {
				delete(h.subs, id)
				close(existing)
			}
			h.mu.Unlock()
		})
	}
	return ch, unsub
}

// Run starts all registered host clients and forwards their events until ctx is
// cancelled, waiting for all host goroutines to exit cleanly before returning.
func (h *RexEventHub) Run(ctx context.Context) error {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return errors.New("rex event hub already running")
	}
	h.running = true
	h.runCtx = ctx
	for _, entry := range h.hosts {
		h.startHostLocked(ctx, entry)
	}
	h.mu.Unlock()

	<-ctx.Done()

	h.mu.Lock()
	h.running = false
	h.runCtx = nil
	for _, entry := range h.hosts {
		if entry.cancel != nil {
			entry.cancel()
			entry.cancel = nil
		}
	}
	h.mu.Unlock()

	h.wg.Wait()
	return ctx.Err()
}

func (h *RexEventHub) startHostLocked(parentCtx context.Context, entry *hubHostEntry) {
	if entry.cancel != nil {
		return
	}
	hostCtx, cancel := context.WithCancel(parentCtx)
	entry.cancel = cancel

	ch, unsub := entry.client.Subscribe()
	h.wg.Add(2)

	go func() {
		defer h.wg.Done()
		_ = entry.client.Run(hostCtx)
	}()

	go func() {
		defer h.wg.Done()
		defer unsub()
		for {
			select {
			case <-hostCtx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				if ev.Host == "" {
					ev.Host = entry.host
				}
				h.publish(ev)
			}
		}
	}()
}

func (h *RexEventHub) publish(ev RexEvent) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for _, ch := range h.subs {
		publishNonBlocking(ch, ev)
	}
}

func normaliseHubHost(host string) string {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return "local"
	}
	return trimmed
}
