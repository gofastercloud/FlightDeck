package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// Default tuneable values for Config.
const (
	DefaultListenAddr            = "127.0.0.1:19501"
	DefaultPollInterval          = 2 * time.Second
	DefaultReconcilePollInterval = 45 * time.Second
	DefaultEventDebounce         = 25 * time.Millisecond
	DefaultApprovalGrace         = 1500 * time.Millisecond
	DefaultPushTTL               = 3600 * time.Second
	DefaultSSEKeepalive          = 15 * time.Second
	DefaultMaxDocBytes           = 512 * 1024
	DefaultCaptureLines          = 25
	DefaultChatIdempotencyTTL    = 10 * time.Minute
	DefaultChatIdempotencyMax    = 1024
	DefaultReadHeaderTimeout     = 10 * time.Second
)

// ErrNonLoopbackBind is returned when ListenAndServe is called with a
// non-loopback ListenAddr while AllowNonLoopback is false.
var ErrNonLoopbackBind = errors.New("refusing to bind non-loopback address without AllowNonLoopback")

// Config holds all tuneable parameters for the FlightDeck web server.
type Config struct {
	ListenAddr            string
	AllowNonLoopback      bool
	PollInterval          time.Duration
	ReconcilePollInterval time.Duration
	EventDebounce         time.Duration
	ApprovalGrace         time.Duration
	PushTTL               time.Duration
	SSEKeepalive          time.Duration
	MaxDocBytes           int64
	CaptureLines          int
	ChatIdempotencyTTL    time.Duration
	ChatIdempotencyMax    int
	ReadHeaderTimeout     time.Duration
	Project               string
	BasePath              string
}

// WithDefaults returns a copy of Config with zero-valued fields populated
// using documented defaults.
func (c Config) WithDefaults() Config {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.PollInterval <= 0 {
		c.PollInterval = DefaultPollInterval
	}
	if c.ReconcilePollInterval <= 0 {
		c.ReconcilePollInterval = DefaultReconcilePollInterval
	}
	if c.ApprovalGrace <= 0 {
		c.ApprovalGrace = DefaultApprovalGrace
	}
	if c.PushTTL <= 0 {
		c.PushTTL = DefaultPushTTL
	}
	if c.SSEKeepalive <= 0 {
		c.SSEKeepalive = DefaultSSEKeepalive
	}
	if c.MaxDocBytes <= 0 {
		c.MaxDocBytes = DefaultMaxDocBytes
	}
	if c.CaptureLines <= 0 {
		c.CaptureLines = DefaultCaptureLines
	}
	if c.ChatIdempotencyTTL <= 0 {
		c.ChatIdempotencyTTL = DefaultChatIdempotencyTTL
	}
	if c.ChatIdempotencyMax <= 0 {
		c.ChatIdempotencyMax = DefaultChatIdempotencyMax
	}
	if c.ReadHeaderTimeout <= 0 {
		c.ReadHeaderTimeout = DefaultReadHeaderTimeout
	}
	c.BasePath = normalizeBasePath(c.BasePath)
	return c
}

func normalizeBasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed
}

// FleetProvider supplies live fleet discovery snapshots for GET /api/v1/fleet.
type FleetProvider interface {
	Discover(ctx context.Context, project string) bsq.FleetReport
}

// DefaultFleetProvider delegates to bsq.DiscoverFleet.
type DefaultFleetProvider struct{}

// Discover implements FleetProvider.
func (DefaultFleetProvider) Discover(_ context.Context, project string) bsq.FleetReport {
	return bsq.DiscoverFleet(bsq.FleetOptions{
		Project: project,
	})
}

// ServerDependencies groups injectable subsystems for Server.
type ServerDependencies struct {
	Fleet         FleetProvider
	Stats         StatsProvider
	Summary       SummaryProvider
	Governance    GovernanceProvider
	Approvals     *ApprovalEngine
	Docs          DocBackend
	Chat          *ChatBridge
	SSE           *SSEHub
	RexEvents     <-chan bsq.RexEvent
	ErrorLog      io.Writer
	Identity      IdentityResolver
	Authenticator Authenticator
	WebAuthn      *WebAuthnGate
	ExtraRoutes   func(mux *http.ServeMux)
	StaticHandler http.Handler
}

// Server exposes the hardened HTTP API, SSE hub, and extension hooks.
type Server struct {
	cfg        Config
	fleet      FleetProvider
	stats      StatsProvider
	summary    SummaryProvider
	governance GovernanceProvider
	approvals  *ApprovalEngine
	docs       DocBackend
	chat       *ChatBridge
	sse        *SSEHub
	mu         sync.RWMutex
	rexEvents  <-chan bsq.RexEvent
	errorLog   io.Writer
	identity   IdentityResolver
	auth       Authenticator
	webauthn   *WebAuthnGate
	handler    http.Handler
}

// NewServer constructs a configured Server with all API routes wired behind
// HardeningMiddleware.
func NewServer(cfg Config, deps ServerDependencies) *Server {
	cfg = cfg.WithDefaults()

	sse := deps.SSE
	if sse == nil {
		sse = NewSSEHub(cfg.SSEKeepalive, 64)
	}
	fleet := deps.Fleet
	if fleet == nil {
		fleet = DefaultFleetProvider{}
	}
	stats := deps.Stats
	if stats == nil {
		stats = DefaultStatsProvider{}
	}
	summary := deps.Summary
	if summary == nil {
		summary = DefaultSummaryProvider{}
	}
	governance := deps.Governance
	if governance == nil {
		governance = DefaultGovernanceProvider{Fleet: fleet}
	}
	approvals := deps.Approvals
	if approvals == nil {
		approvals = NewApprovalEngine(ApprovalEngineConfig{
			ApprovalGrace: cfg.ApprovalGrace,
			CaptureLines:  cfg.CaptureLines,
		}, nil, nil, nil, nil, sse)
	}
	chat := deps.Chat
	if chat == nil {
		chat = NewChatBridge(&DefaultChatSource{}, DefaultChatSender{}, sse, cfg.ChatIdempotencyTTL, cfg.ChatIdempotencyMax, nil)
	}
	// Detect new assistant replies on every fleet tick and push chat.message.
	sse.SetTickHook(chat.TriggerAssistantPoll)
	identity := deps.Identity
	if identity == nil {
		identity = TailscaleHeaderIdentity{}
	}
	auth := deps.Authenticator
	if auth == nil {
		auth = NoopAuthenticator{}
	}

	s := &Server{
		cfg:        cfg,
		fleet:      fleet,
		stats:      stats,
		summary:    summary,
		governance: governance,
		approvals:  approvals,
		docs:       deps.Docs,
		chat:       chat,
		sse:        sse,
		rexEvents:  deps.RexEvents,
		errorLog:   deps.ErrorLog,
		identity:   identity,
		auth:       auth,
		webauthn:   deps.WebAuthn,
	}
	// Emit an authoritative approvals.snapshot immediately on SSE connect/reconnect.
	sse.SetOnConnectHook(func(send func(SSEEvent)) {
		items, rev := s.approvals.Snapshot()
		s.enrichApprovalsForClient(items)
		send(SSEEvent{
			Type: EventApprovalsSnapshot,
			Data: map[string]any{
				"approvals": items,
				"count":     len(items),
				"revision":  rev,
			},
		})
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/fleet", s.handleFleet)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/v1/stats", s.handleStats)
	mux.HandleFunc("GET /api/summary", s.handleSummary)
	mux.HandleFunc("GET /api/v1/summary", s.handleSummary)
	mux.HandleFunc("GET /api/governance", s.handleGovernanceList)
	mux.HandleFunc("GET /api/v1/governance", s.handleGovernanceList)
	mux.HandleFunc("GET /api/governance/doc", s.handleGovernanceDoc)
	mux.HandleFunc("GET /api/v1/governance/doc", s.handleGovernanceDoc)
	mux.HandleFunc("GET /api/v1/approvals", s.handleListApprovals)
	mux.HandleFunc("POST /api/v1/approvals/{id}/resolve", s.handleResolveApproval)
	mux.HandleFunc("GET /api/v1/sessions/{host}/{session}/docs", s.handleListDocs)
	mux.HandleFunc("GET /api/v1/sessions/{host}/{session}/docs/{path...}", s.handleReadDoc)
	mux.HandleFunc("GET /api/v1/sessions/{host}/{session}/chat", s.handleGetChat)
	mux.HandleFunc("POST /api/v1/sessions/{host}/{session}/chat", s.handlePostChat)
	mux.HandleFunc("GET /api/v1/webauthn/status", s.handleWebAuthnStatus)
	mux.HandleFunc("POST /api/v1/webauthn/register/begin", s.handleWebAuthnRegisterBegin)
	mux.HandleFunc("POST /api/v1/webauthn/register/finish", s.handleWebAuthnRegisterFinish)
	mux.HandleFunc("POST /api/v1/webauthn/challenge", s.handleWebAuthnChallenge)
	mux.Handle("GET /api/v1/events", s.sse)

	if deps.ExtraRoutes != nil {
		deps.ExtraRoutes(mux)
	}
	if deps.StaticHandler != nil {
		mux.Handle("/", deps.StaticHandler)
	}

	var rootHandler http.Handler = AuthMiddleware(auth, mux)
	if cfg.BasePath != "/" {
		rootHandler = basePathHandler(cfg.BasePath, rootHandler)
	}

	s.handler = HardeningMiddleware(identity, rootHandler)
	return s
}

func stripURLPrefix(r *http.Request, prefix string) *http.Request {
	r2 := r.Clone(r.Context())
	urlCopy := *r.URL
	urlCopy.Path = strings.TrimPrefix(r.URL.Path, prefix)
	if urlCopy.Path == "" {
		urlCopy.Path = "/"
	}
	if r.URL.RawPath != "" && strings.HasPrefix(r.URL.RawPath, prefix) {
		urlCopy.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
		if urlCopy.RawPath == "" {
			urlCopy.RawPath = "/"
		}
	}
	r2.URL = &urlCopy
	return r2
}

func isLegacyStaticAssetPath(sub string) bool {
	if strings.HasPrefix(sub, "/icons/") {
		return true
	}
	switch sub {
	case "/sw.js", "/manifest.webmanifest", "/app.js", "/mermaid.js", "/styles.css", "/apple-touch-icon.png", "/favicon.png", "/favicon.ico":
		return true
	default:
		return false
	}
}

func basePathHandler(basePath string, next http.Handler) http.Handler {
	prefix := basePath + "/"
	legacy := bsq.LegacyWebBasePath
	legacyPrefix := legacy + "/"
	enableLegacyAlias := basePath == bsq.DefaultWebBasePath

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == basePath {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			target := prefix
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		if strings.HasPrefix(p, prefix) {
			next.ServeHTTP(w, stripURLPrefix(r, basePath))
			return
		}
		if enableLegacyAlias {
			if p == legacy || p == legacyPrefix {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					w.Header().Set("Allow", "GET, HEAD")
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				target := prefix
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			if strings.HasPrefix(p, legacyPrefix) {
				sub := strings.TrimPrefix(p, legacy)
				if sub == "/api" || strings.HasPrefix(sub, "/api/") || isLegacyStaticAssetPath(sub) {
					next.ServeHTTP(w, stripURLPrefix(r, legacy))
					return
				}
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					w.Header().Set("Allow", "GET, HEAD")
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				target := basePath + sub
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Handler returns the hardened HTTP handler for testing or custom listeners.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// SSE returns the server's SSEHub.
func (s *Server) SSE() *SSEHub {
	return s.sse
}

// Approvals returns the server's ApprovalEngine.
func (s *Server) Approvals() *ApprovalEngine {
	return s.approvals
}

// ValidateBindAddress checks that ListenAddr is loopback unless AllowNonLoopback is true.
func (s *Server) ValidateBindAddress() error {
	if !s.cfg.AllowNonLoopback && !IsLoopbackAddr(s.cfg.ListenAddr) {
		return fmt.Errorf("%w: %q", ErrNonLoopbackBind, s.cfg.ListenAddr)
	}
	return nil
}

// ListenAndServe validates the bind address, starts the HTTP server, and
// blocks until ctx is cancelled or the server fails.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := s.ValidateBindAddress(); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.ListenAddr, err)
	}

	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.sse.Close()
		_ = httpSrv.Shutdown(shutdownCtx)
		return <-errCh
	case err := <-errCh:
		s.sse.Close()
		return err
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ident, _ := IdentityFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"identity": ident,
	})
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if project == "" {
		project = s.cfg.Project
	}
	report := s.fleet.Discover(r.Context(), project)
	writeJSON(w, http.StatusOK, report)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErrorJSON(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// SetRexEvents sets the incoming Rex event stream channel used by RunEventLoop.
// Must be called before RunEventLoop starts.
func (s *Server) SetRexEvents(ch <-chan bsq.RexEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rexEvents = ch
}

// SetErrorLog configures an optional writer for background poll error messages.
func (s *Server) SetErrorLog(w io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errorLog = w
}

// RunEventLoop drives approval polling and SSE fleet/event broadcasts until ctx
// is cancelled. When RexEvents is configured, live Rex events broadcast
// EventRexEvent immediately and schedule a debounced approval/fleet refresh while
// slowing the background poll timer to ReconcilePollInterval (45s default). On
// RexEventStreamError or channel close, it gracefully falls back to PollInterval.
func (s *Server) RunEventLoop(ctx context.Context) {
	s.mu.RLock()
	rexEvents := s.rexEvents
	errLog := s.errorLog
	s.mu.RUnlock()

	pollInterval := s.cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	reconcileInterval := s.cfg.ReconcilePollInterval
	if reconcileInterval <= 0 {
		reconcileInterval = DefaultReconcilePollInterval
	}
	debounce := s.cfg.EventDebounce
	if debounce == 0 {
		debounce = DefaultEventDebounce
	} else if debounce < 0 {
		debounce = 0
	}

	pollOnce := func() {
		if s.approvals != nil {
			if err := s.approvals.Poll(ctx); err != nil && errLog != nil && ctx.Err() == nil {
				fmt.Fprintf(errLog, "flightdeck web poll: %v\n", err)
			}
		}
		if s.sse != nil {
			s.sse.Broadcast(SSEEvent{
				Type: EventFleetTick,
				Data: map[string]any{
					"ts": time.Now().UTC(),
				},
			})
		}
	}

	pollOnce()

	streamHealthy := rexEvents != nil
	initialInterval := pollInterval
	if streamHealthy {
		initialInterval = reconcileInterval
	}
	ticker := time.NewTicker(initialInterval)
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceCh <-chan time.Time
	defer stopEventTimer(&debounceTimer, &debounceCh)

	scheduleRefresh := func() {
		if debounce == 0 {
			pollOnce()
			return
		}
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(debounce)
			debounceCh = debounceTimer.C
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stopEventTimer(&debounceTimer, &debounceCh)
			pollOnce()
		case <-debounceCh:
			debounceTimer = nil
			debounceCh = nil
			pollOnce()
		case ev, ok := <-rexEvents:
			if !ok {
				rexEvents = nil
				if streamHealthy {
					streamHealthy = false
					ticker.Reset(pollInterval)
				}
				continue
			}
			switch ev.Kind {
			case bsq.RexEventStreamError:
				if streamHealthy {
					streamHealthy = false
					ticker.Reset(pollInterval)
				}
			case bsq.RexEventReconcile:
				scheduleRefresh()
			default:
				if !streamHealthy {
					streamHealthy = true
					ticker.Reset(reconcileInterval)
				}
				if s.sse != nil {
					s.sse.Broadcast(SSEEvent{
						Type: EventRexEvent,
						Data: ev,
					})
				}
				scheduleRefresh()
			}
		}
	}
}

func stopEventTimer(timer **time.Timer, ch *<-chan time.Time) {
	if *timer != nil {
		if !(*timer).Stop() {
			select {
			case <-(*timer).C:
			default:
			}
		}
		*timer = nil
	}
	*ch = nil
}
