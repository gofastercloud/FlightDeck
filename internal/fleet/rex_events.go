package fleet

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
type RexEventStreamOpener func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error)

// RexEventClientOptions configures a RexEventClient instance.
type RexEventClientOptions struct {
	Host              string
	Session           string
	All               bool
	RexBin            string
	InitialBackoff    time.Duration
	MaxBackoff        time.Duration
	ReconcileInterval time.Duration
	BufferSize        int
	Opener            RexEventStreamOpener
	OnStatus          func(connected bool, err error)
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
	return append(args, "--json")
}

// DefaultRexEventStreamOpener spawns `rex --autostart=false [--server <host>] events [-s <session> | --all] --json`.
func DefaultRexEventStreamOpener(rexBin string) RexEventStreamOpener {
	bin := strings.TrimSpace(rexBin)
	if bin == "" {
		bin = "rex"
	}
	return func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
		cmd := exec.CommandContext(ctx, bin, BuildRexEventsArgs(host, session, all)...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, fmt.Errorf("rex events stdout pipe: %w", err)
		}
		if err := cmd.Start(); err != nil {
			_ = stdout.Close()
			return nil, fmt.Errorf("start %s events: %w", bin, err)
		}
		return &rexProcessStream{rc: stdout, cmd: cmd}, nil
	}
}

type rexProcessStream struct {
	rc        io.ReadCloser
	cmd       *exec.Cmd
	closeOnce sync.Once
	closeErr  error
}

func (s *rexProcessStream) Read(p []byte) (int, error) { return s.rc.Read(p) }

func (s *rexProcessStream) Close() error {
	s.closeOnce.Do(func() {
		readCloseErr := s.rc.Close()
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		_ = s.cmd.Wait()
		s.closeErr = readCloseErr
	})
	return s.closeErr
}

var (
	oscStatusAliases = map[string]string{
		"working": "working", "busy": "working", "running": "working", "active": "working",
		"waiting": "waiting", "blocked": "waiting", "permission": "waiting", "question": "waiting",
		"auth": "waiting", "needs_input": "waiting", "attention": "waiting",
		"idle": "idle", "done": "idle", "clear": "idle", "ready": "idle", "stopped": "idle", "completed": "idle",
	}
	rexEventKindAliases = map[string]RexEventKind{
		"session_created": RexEventSessionCreated,
		"session_removed": RexEventSessionRemoved, "session_closed": RexEventSessionRemoved, "session_deleted": RexEventSessionRemoved,
		"session_changed": RexEventSessionChanged, "session_updated": RexEventSessionChanged, "session_renamed": RexEventSessionChanged,
		"window_created": RexEventWindowCreated, "window_opened": RexEventWindowCreated,
		"window_closed": RexEventWindowClosed, "window_removed": RexEventWindowClosed,
		"block_created": RexEventBlockCreated, "block_opened": RexEventBlockCreated, "pane_created": RexEventBlockCreated,
		"block_closed": RexEventBlockClosed, "block_removed": RexEventBlockClosed, "pane_closed": RexEventBlockClosed,
		"status_changed": RexEventStatusChanged, "osc_7501": RexEventStatusChanged, "osc7501": RexEventStatusChanged,
		"program_status": RexEventStatusChanged, "block_status": RexEventStatusChanged,
		"client_attached": RexEventClientAttached, "attach": RexEventClientAttached, "client_joined": RexEventClientAttached, "client_connected": RexEventClientAttached,
		"client_detached": RexEventClientDetached, "detach": RexEventClientDetached, "client_left": RexEventClientDetached, "client_disconnected": RexEventClientDetached,
		"reconcile":    RexEventReconcile,
		"stream_error": RexEventStreamError,
	}
)

// ParseRexEventLine parses a single NDJSON line from `rex events --json`.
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

	maps := []map[string]json.RawMessage{rawMap}
	for _, nestedKey := range []string{"data", "payload", "osc", "params"} {
		if nestedRaw, ok := rawMap[nestedKey]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(nestedRaw, &nested) == nil {
				maps = append(maps, nested)
			}
		}
	}

	pick := func(keys ...string) string {
		for _, m := range maps {
			if v := firstJSONString(m, keys...); v != "" {
				return v
			}
		}
		return ""
	}

	rawType := firstJSONString(rawMap, "type", "event", "kind")
	resolvedHost := strings.TrimSpace(host)
	if resolvedHost == "" {
		resolvedHost = firstJSONString(rawMap, "host", "server")
	}
	ts := now
	if tsStr := firstJSONString(rawMap, "timestamp", "ts", "time"); tsStr != "" {
		if parsedTS, err := parseRexTimestamp(tsStr); err == nil {
			ts = parsedTS
		}
	}
	normStatus := normaliseOSCStatus(pick("status", "state"))
	rawCopy := append([]byte(nil), trimmed...)

	return RexEvent{
		Kind:      mapRexEventKind(rawType, normStatus),
		RawType:   rawType,
		Host:      resolvedHost,
		Session:   pick("session", "session_name", "label"),
		SessionID: pick("session_id"),
		WindowID:  pick("window_id"),
		BlockID:   pick("block_id"),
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
		if json.Unmarshal(raw, &s) == nil {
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
	if norm, ok := oscStatusAliases[s]; ok {
		return norm
	}
	return s
}

func mapRexEventKind(rawType, normStatus string) RexEventKind {
	norm := strings.ToLower(strings.TrimSpace(rawType))
	norm = strings.ReplaceAll(strings.ReplaceAll(norm, ".", "_"), "-", "_")
	if kind, ok := rexEventKindAliases[norm]; ok {
		return kind
	}
	if normStatus != "" && (norm == "" || norm == "custom" || norm == "block_custom" || norm == "osc" || norm == "status") {
		return RexEventStatusChanged
	}
	return RexEventCustom
}

type rexEventBroker struct {
	mu     sync.RWMutex
	subs   map[uint64]chan RexEvent
	nextID uint64
}

func newRexEventBroker() rexEventBroker {
	return rexEventBroker{subs: make(map[uint64]chan RexEvent)}
}

func (b *rexEventBroker) subscribe(bufSize int) (<-chan RexEvent, func()) {
	if bufSize <= 0 {
		bufSize = defaultRexEventBufferSize
	}
	ch := make(chan RexEvent, bufSize)
	b.mu.Lock()
	id := b.nextID
	b.nextID++
	b.subs[id] = ch
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if existing, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(existing)
			}
			b.mu.Unlock()
		})
	}
}

func (b *rexEventBroker) publish(ev RexEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		publishNonBlocking(ch, ev)
	}
}

func publishNonBlocking(ch chan RexEvent, ev RexEvent) {
	select {
	case ch <- ev:
		return
	default:
	}
	if ev.Kind == RexEventReconcile {
		return
	}
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- ev:
	default:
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
	connected         atomic.Bool
	broker            rexEventBroker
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
	maxBackoff = max(maxBackoff, initialBackoff)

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
		broker:            newRexEventBroker(),
	}
}

// Connected reports whether the underlying Rex event stream is currently connected.
func (c *RexEventClient) Connected() bool { return c.connected.Load() }

// Subscribe registers a non-blocking event subscriber and returns its channel
// alongside an idempotent unsubscribe function.
func (c *RexEventClient) Subscribe() (<-chan RexEvent, func()) {
	return c.broker.subscribe(c.bufferSize)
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
		if err == nil {
			c.setConnected(true, nil)
			streamErr, healthy := c.consumeStream(ctx, stream, reconcileCh, func() { backoff = c.initialBackoff })
			_ = stream.Close()
			if ctxErr := ctx.Err(); ctxErr != nil {
				c.setConnected(false, ctxErr)
				return ctxErr
			}
			if healthy {
				backoff = c.initialBackoff
			}
			if streamErr == nil {
				streamErr = io.EOF
			}
			err = streamErr
		} else if ctxErr := ctx.Err(); ctxErr != nil {
			c.setConnected(false, ctxErr)
			return ctxErr
		}

		c.setConnected(false, err)
		c.broker.publish(RexEvent{Kind: RexEventStreamError, Host: c.host, Session: c.session, Timestamp: time.Now(), Err: err})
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

func (c *RexEventClient) consumeStream(ctx context.Context, stream io.ReadCloser, reconcileCh <-chan time.Time, onHealthy func()) (error, bool) {
	lines := make(chan streamLineResult, 16)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lines)
		reader := bufio.NewReaderSize(stream, defaultRexStreamReadBufSize)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- streamLineResult{line: append([]byte(nil), line...)}:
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
				if ev, parsed, parseErr := ParseRexEventLine(c.host, res.line, time.Now()); parseErr == nil && parsed {
					healthy = true
					if onHealthy != nil {
						onHealthy()
					}
					c.broker.publish(ev)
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
	c.broker.publish(RexEvent{Kind: RexEventReconcile, Host: c.host, Session: c.session, Timestamp: time.Now()})
}

func (c *RexEventClient) setConnected(connected bool, err error) {
	prev := c.connected.Swap(connected)
	if c.onStatus != nil && (prev != connected || err != nil) {
		c.onStatus(connected, err)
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

// RexEventHub fans in RexEventClient streams from multiple hosts into a single subscriber feed.
type RexEventHub struct {
	baseOpts RexEventClientOptions
	mu       sync.RWMutex
	hosts    map[string]*hubHostEntry
	broker   rexEventBroker
	runCtx   context.Context
	running  bool
	wg       sync.WaitGroup
}

type hubHostEntry struct {
	host   string
	client *RexEventClient
	cancel context.CancelFunc
}

// NewRexEventHub creates a multi-host RexEventHub using baseOpts as the template.
func NewRexEventHub(baseOpts RexEventClientOptions) *RexEventHub {
	return &RexEventHub{
		baseOpts: baseOpts,
		hosts:    make(map[string]*hubHostEntry),
		broker:   newRexEventBroker(),
	}
}

// AddHost registers host with the hub. Adding an already-registered host is a no-op.
func (h *RexEventHub) AddHost(host string) {
	key := normaliseHubHost(host)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.hosts[key]; exists {
		return
	}
	opts := h.baseOpts
	opts.Host = key
	entry := &hubHostEntry{host: key, client: NewRexEventClient(opts)}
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
	return h.broker.subscribe(h.baseOpts.BufferSize)
}

// Run starts all registered host clients and forwards their events until ctx is cancelled.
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
				h.broker.publish(ev)
			}
		}
	}()
}

func normaliseHubHost(host string) string {
	if trimmed := strings.TrimSpace(host); trimmed != "" {
		return trimmed
	}
	return "local"
}
