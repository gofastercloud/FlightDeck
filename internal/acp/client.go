// Package acp implements a pure-stdlib ACP v1 (Agent Client Protocol)
// JSON-RPC 2.0 client over newline-delimited stdio, plus a policy bridge
// connecting ACP permission requests to BorderSquirrel's in-process WorktreeGrant
// policy engine.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// ProtocolVersion is the ACP v1 protocol version advertised on initialize.
	ProtocolVersion = 1

	defaultClientName     = "bsq"
	defaultClientVersion  = "0.7.5"
	defaultStderrMaxBytes = 32 * 1024
	defaultCloseGrace     = 2 * time.Second
	readBufferSize        = 64 * 1024

	// AuthMethodGeminiAPIKey is the ACP authenticate methodId for Gemini API-key auth.
	AuthMethodGeminiAPIKey = "gemini-api-key"
)

// ClientInfo identifies the ACP client during initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// ClientCapabilities advertises client-side capabilities during initialize.
type ClientCapabilities struct {
	FS       map[string]any `json:"fs,omitempty"`
	Terminal bool           `json:"terminal,omitempty"`
}

// InitializeParams holds parameters for the ACP `initialize` request.
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientInfo         ClientInfo         `json:"clientInfo"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

// AuthMethod describes an authentication method advertised by an ACP agent.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// InitializeResult holds the agent response to `initialize`.
type InitializeResult struct {
	ProtocolVersion   int            `json:"protocolVersion"`
	AgentInfo         map[string]any `json:"agentInfo,omitempty"`
	AgentCapabilities map[string]any `json:"agentCapabilities,omitempty"`
	AuthMethods       []AuthMethod   `json:"authMethods,omitempty"`
}

// AuthenticateParams holds parameters for the ACP `authenticate` request.
type AuthenticateParams struct {
	MethodID string `json:"methodId,omitempty"`
}

// AuthenticateResult holds the response to `authenticate`.
type AuthenticateResult struct {
	Authenticated bool `json:"authenticated,omitempty"`
}

// SetModelParams holds parameters for the ACP `session/set_model` request.
type SetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// MCPServer configures an MCP server passed to `session/new`.
type MCPServer struct {
	Name    string            `json:"name"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// NewSessionParams holds parameters for the ACP `session/new` request.
type NewSessionParams struct {
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
	Model      string      `json:"model,omitempty"`
}

// ConfigOptionChoice describes an allowed value for an ACP session config option.
type ConfigOptionChoice struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ConfigOption describes a configurable session option returned by `session/new`
// or `session/set_config_option`.
type ConfigOption struct {
	ID           string               `json:"id"`
	Name         string               `json:"name,omitempty"`
	Category     string               `json:"category,omitempty"`
	Type         string               `json:"type,omitempty"`
	CurrentValue string               `json:"currentValue,omitempty"`
	Options      []ConfigOptionChoice `json:"options,omitempty"`
}

// SetConfigOptionParams holds parameters for the ACP `session/set_config_option` request.
type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// SetConfigOptionResult holds the response to `session/set_config_option`.
type SetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

// NewSessionResult holds the response to `session/new`.
type NewSessionResult struct {
	SessionID     string         `json:"sessionId"`
	Modes         map[string]any `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

// ContentBlock represents an ACP prompt or message content block.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// PromptParams holds parameters for the ACP `session/prompt` request.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// UsageStats captures optional token usage metadata reported by an ACP agent.
type UsageStats struct {
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
	CachedTokens int64 `json:"cachedTokens,omitempty"`
	TotalTokens  int64 `json:"totalTokens,omitempty"`
}

// PromptMeta captures optional `_meta` usage metadata returned by `session/prompt`.
type PromptMeta struct {
	Usage        *UsageStats `json:"usage,omitempty"`
	InputTokens  int64       `json:"inputTokens,omitempty"`
	OutputTokens int64       `json:"outputTokens,omitempty"`
	CachedTokens int64       `json:"cachedTokens,omitempty"`
	TotalTokens  int64       `json:"totalTokens,omitempty"`
}

// PromptResult holds the response to `session/prompt`.
type PromptResult struct {
	StopReason string      `json:"stopReason,omitempty"`
	Usage      *UsageStats `json:"usage,omitempty"`
	Meta       *PromptMeta `json:"_meta,omitempty"`
	Text       string      `json:"-"`
}

// ToolCallLocation identifies a file path affected by an ACP tool call.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// SessionUpdate represents a parsed `session/update` notification payload.
type SessionUpdate struct {
	SessionID     string             `json:"sessionId"`
	SessionUpdate string             `json:"sessionUpdate"`
	Content       *ContentBlock      `json:"content,omitempty"`
	ToolCallID    string             `json:"toolCallId,omitempty"`
	Title         string             `json:"title,omitempty"`
	Kind          string             `json:"kind,omitempty"`
	Status        string             `json:"status,omitempty"`
	RawInput      map[string]any     `json:"rawInput,omitempty"`
	Locations     []ToolCallLocation `json:"locations,omitempty"`
	Usage         *UsageStats        `json:"usage,omitempty"`
}

// PermissionOption describes a selectable permission outcome in ACP.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"` // allow_once | allow_always | reject_once | reject_always
}

// ToolCallInfo describes the tool call requesting permission.
type ToolCallInfo struct {
	ToolCallID string             `json:"toolCallId,omitempty"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	RawInput   map[string]any     `json:"rawInput,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
}

// PermissionRequest is the payload of an inbound `session/request_permission`.
type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallInfo       `json:"toolCall"`
	Options   []PermissionOption `json:"options,omitempty"`
}

// PermissionOutcome is the outcome object returned for `session/request_permission`.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`            // "selected" | "cancelled"
	OptionID string `json:"optionId,omitempty"` // required when Outcome == "selected"
}

// PermissionResponse is the result returned for `session/request_permission`.
type PermissionResponse struct {
	Outcome PermissionOutcome `json:"outcome"`
}

// PermissionHandler handles inbound `session/request_permission` requests.
type PermissionHandler func(ctx context.Context, req PermissionRequest) (PermissionResponse, error)

// ApprovalRequest mirrors web.PendingApproval fields so in-scope ACP
// permissions can be forwarded to an approval UI without importing internal/web.
type ApprovalRequest struct {
	Session   string
	RequestID string
	Kind      string
	Title     string
	Summary   string
	Excerpt   string
}

// ApprovalDecision is the operator's decision for a forwarded approval request.
type ApprovalDecision struct {
	Approved bool
	Reason   string
}

// ApprovalForwarder forwards in-scope permission prompts to an interactive
// approval channel (such as the web console or terminal prompt).
type ApprovalForwarder interface {
	RequestApproval(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)
}

// PolicyBridgeConfig configures NewGrantPolicyPermissionHandler.
type PolicyBridgeConfig struct {
	Role               string
	Grant              *bsq.WorktreeGrant
	FailClosed         bool
	DenyReason         string
	Cwd                string
	Session            string
	MergePolicy        bsq.MergePolicy
	AllowWildcardBind  bool
	ScratchDir         string
	ArtifactDir        string
	GrantKeyPath       string
	HomeDir            string
	XDGStateHome       string
	AutoApproveInScope bool
	Forwarder          ApprovalForwarder
	ApprovalIPC        *bsq.ApprovalIPCStore
	ApprovalTimeout    time.Duration
}

// IPCApprovalForwarder forwards ACP permission requests onto a durable
// bsq.ApprovalIPCStore and awaits direct IPC resolution without Rex PTY I/O.
type IPCApprovalForwarder struct {
	Store   *bsq.ApprovalIPCStore
	Host    string
	Pane    string
	Timeout time.Duration
}

// NewIPCApprovalForwarder constructs an ApprovalForwarder backed by store.
func NewIPCApprovalForwarder(store *bsq.ApprovalIPCStore, host, pane string, timeout time.Duration) *IPCApprovalForwarder {
	return &IPCApprovalForwarder{
		Store:   store,
		Host:    host,
		Pane:    pane,
		Timeout: timeout,
	}
}

// RequestApproval opens a durable IPC approval and blocks until resolved.
func (f *IPCApprovalForwarder) RequestApproval(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error) {
	if f == nil || f.Store == nil {
		return ApprovalDecision{Approved: false, Reason: "approval ipc store not configured"}, nil
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "permission"
	}
	rec, _, err := f.Store.OpenApproval(bsq.ApprovalIPCRequest{
		Source:    "acp",
		Host:      f.Host,
		Session:   req.Session,
		Pane:      f.Pane,
		Kind:      kind,
		RequestID: req.RequestID,
		Title:     req.Title,
		Summary:   req.Summary,
		Excerpt:   req.Excerpt,
	})
	if err != nil {
		return ApprovalDecision{}, err
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	res, err := f.Store.WaitResolution(ctx, rec.ID, timeout)
	if err != nil {
		return ApprovalDecision{Approved: false, Reason: err.Error()}, err
	}
	reason := res.Note
	if reason == "" {
		reason = res.Decision
	}
	return ApprovalDecision{Approved: res.Approved, Reason: reason}, nil
}

// Config configures NewClient when launching an ACP subprocess.
type Config struct {
	Workdir      string
	Command      string   // optional override (e.g. from BSQ_ACP_COMMAND)
	Argv         []string // explicit argv override; takes precedence over Command
	Env          []string // injected ONLY into cmd.Env at execve time; never logged
	OnUpdate        func(SessionUpdate)
	OnPermission    PermissionHandler
	ApprovalIPC     *bsq.ApprovalIPCStore
	ApprovalTimeout time.Duration
}

// ClientOptions configures NewClientFromStreams for custom transports or tests.
type ClientOptions struct {
	OnUpdate        func(SessionUpdate)
	OnPermission    PermissionHandler
	ApprovalIPC     *bsq.ApprovalIPCStore
	ApprovalTimeout time.Duration
	WaitExit     func() error
	KillProc     func() error
}

// Client is a bidirectional, newline-delimited JSON-RPC 2.0 client for ACP v1.
type Client struct {
	writer       io.WriteCloser
	writeMu      sync.Mutex
	onUpdate     func(SessionUpdate)
	onPermission PermissionHandler

	ctx    context.Context
	cancel context.CancelFunc

	nextID    atomic.Int64
	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse

	authMu      sync.Mutex
	authMethods []AuthMethod

	promptMu      sync.Mutex
	promptActive  bool
	promptSession string
	promptBuf     strings.Builder

	stderrBuf *boundedBuffer
	waitExit  func() error
	killProc  func() error

	readerDone chan struct{}
	handlerWG  sync.WaitGroup
	closeOnce  sync.Once
	closeErr   error
}

// NewClient spawns an ACP v1 subprocess (defaulting to `opencode acp --cwd <workdir>`)
// and starts the concurrent JSON-RPC 2.0 reader loop.
func NewClient(ctx context.Context, cfg Config) (*Client, error) {
	argv := cfg.Argv
	if len(argv) == 0 {
		argv = bsq.BuildACPLaunchArgs(cfg.Workdir, cfg.Command)
	} else if bsq.HasAgentFlag(argv) {
		return nil, errors.New("acp: --agent flag is forbidden (triggers custom-agent quota multiplier)")
	}
	if len(argv) == 0 {
		return nil, errors.New("acp: empty command argv")
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	if strings.TrimSpace(cfg.Workdir) != "" {
		cmd.Dir = cfg.Workdir
	}
	if len(cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), cfg.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp: stdout pipe: %w", err)
	}
	stderrBuf := newBoundedBuffer(defaultStderrMaxBytes)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("acp: start %s: %w", argv[0], err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	c := newClient(stdout, stdin, stderrBuf, ClientOptions{
		OnUpdate:        cfg.OnUpdate,
		OnPermission:    cfg.OnPermission,
		ApprovalIPC:     cfg.ApprovalIPC,
		ApprovalTimeout: cfg.ApprovalTimeout,
		WaitExit: func() error {
			return <-waitCh
		},
		KillProc: func() error {
			if cmd.Process == nil {
				return nil
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case err := <-waitCh:
				return err
			case <-time.After(defaultCloseGrace):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				return <-waitCh
			}
		},
	})
	// If the caller's context is already done, Close immediately.
	if ctx != nil && ctx.Err() != nil {
		_ = c.Close()
		return nil, ctx.Err()
	}
	return c, nil
}

// NewClientFromStreams constructs an ACP Client over arbitrary read/write streams.
func NewClientFromStreams(r io.Reader, w io.WriteCloser, opts ClientOptions) *Client {
	return newClient(r, w, newBoundedBuffer(defaultStderrMaxBytes), opts)
}

func newClient(r io.Reader, w io.WriteCloser, stderrBuf *boundedBuffer, opts ClientOptions) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	onPerm := opts.OnPermission
	if onPerm == nil && opts.ApprovalIPC != nil {
		fwd := NewIPCApprovalForwarder(opts.ApprovalIPC, "", "", opts.ApprovalTimeout)
		onPerm = func(ctx context.Context, req PermissionRequest) (PermissionResponse, error) {
			title := strings.TrimSpace(req.ToolCall.Title)
			if title == "" {
				title = strings.TrimSpace(req.ToolCall.Kind)
			}
			ap, err := fwd.RequestApproval(ctx, ApprovalRequest{
				Session:   req.SessionID,
				RequestID: req.ToolCall.ToolCallID,
				Kind:      "permission",
				Title:     title,
				Summary:   fmt.Sprintf("ACP %s", strings.TrimSpace(req.ToolCall.Kind)),
				Excerpt:   formatToolExcerpt(req.ToolCall),
			})
			if err != nil || !ap.Approved {
				return rejectPermissionResponse(req.Options), nil
			}
			return allowPermissionResponse(req.Options), nil
		}
	}
	c := &Client{
		writer:       w,
		onUpdate:     opts.OnUpdate,
		onPermission: onPerm,
		ctx:          ctx,
		cancel:       cancel,
		pending:      make(map[string]chan rpcResponse),
		stderrBuf:    stderrBuf,
		waitExit:     opts.WaitExit,
		killProc:     opts.KillProc,
		readerDone:   make(chan struct{}),
	}
	go c.readLoop(r)
	return c
}

// StderrTail returns the bounded diagnostic stderr output captured from the subprocess.
func (c *Client) StderrTail() string {
	if c == nil || c.stderrBuf == nil {
		return ""
	}
	return c.stderrBuf.String()
}

// Initialize performs the ACP v1 `initialize` handshake.
// ClientCapabilities is always sent as `{}` so the ACP server executes its
// native tools, sandbox, and PreToolUse hooks in-process.
func (c *Client) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	if params.ProtocolVersion == 0 {
		params.ProtocolVersion = ProtocolVersion
	}
	if strings.TrimSpace(params.ClientInfo.Name) == "" {
		params.ClientInfo.Name = defaultClientName
	}
	if strings.TrimSpace(params.ClientInfo.Version) == "" {
		params.ClientInfo.Version = defaultClientVersion
	}
	params.ClientCapabilities = ClientCapabilities{}
	var res InitializeResult
	if err := c.call(ctx, "initialize", params, &res); err != nil {
		return InitializeResult{}, err
	}
	c.authMu.Lock()
	c.authMethods = append([]AuthMethod(nil), res.AuthMethods...)
	c.authMu.Unlock()
	return res, nil
}

// HasAuthMethod reports whether the ACP agent advertised the given authMethod
// ID during `initialize`.
func (c *Client) HasAuthMethod(id string) bool {
	id = strings.TrimSpace(id)
	if c == nil || id == "" {
		return false
	}
	c.authMu.Lock()
	defer c.authMu.Unlock()
	for _, m := range c.authMethods {
		if m.ID == id {
			return true
		}
	}
	return false
}

// Authenticate performs the ACP `authenticate` step when an explicit methodId
// is requested. When methodId is empty (e.g. env-var auth such as
// GEMINI_API_KEY, GOOGLE_GENERATIVE_AI_API_KEY, or ANTHROPIC_API_KEY), no
// interactive `authenticate` RPC is sent and Authenticate succeeds immediately.
func (c *Client) Authenticate(ctx context.Context, params AuthenticateParams) (AuthenticateResult, error) {
	if strings.TrimSpace(params.MethodID) == "" {
		return AuthenticateResult{Authenticated: true}, nil
	}
	var res AuthenticateResult
	if err := c.call(ctx, "authenticate", params, &res); err != nil {
		return AuthenticateResult{}, err
	}
	return res, nil
}

// SetModel requests a model override on an active ACP session via
// `session/set_model`. If the agent does not implement `session/set_model`
// (JSON-RPC -32601), SetModel returns nil.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) error {
	sessionID = strings.TrimSpace(sessionID)
	modelID = strings.TrimSpace(modelID)
	if sessionID == "" || modelID == "" {
		return nil
	}
	err := c.call(ctx, "session/set_model", SetModelParams{
		SessionID: sessionID,
		ModelID:   modelID,
	}, nil)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			return nil
		}
		return err
	}
	return nil
}

// SetConfigOption calls `session/set_config_option` for an active ACP session
// and returns the refreshed configOptions slice.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) (SetConfigOptionResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	configID = strings.TrimSpace(configID)
	value = strings.TrimSpace(value)
	if sessionID == "" || configID == "" || value == "" {
		return SetConfigOptionResult{}, errors.New("acp: sessionId, configId, and value are required")
	}
	var res SetConfigOptionResult
	if err := c.call(ctx, "session/set_config_option", SetConfigOptionParams{
		SessionID: sessionID,
		ConfigID:  configID,
		Value:     value,
	}, &res); err != nil {
		return SetConfigOptionResult{}, err
	}
	return res, nil
}

// SplitModelAndThoughtLevel splits a combined model specification such as
// "gemini-4-hydrogen-medium" or "gemini-4-neon-xhigh" into the base model ID
// and thought level ("low", "medium", "high", or "xhigh").
func SplitModelAndThoughtLevel(raw string) (model, thoughtLevel string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	lower := strings.ToLower(trimmed)
	for _, level := range []string{"xhigh", "medium", "high", "low"} {
		suffix := "-" + level
		if strings.HasSuffix(lower, suffix) && len(trimmed) > len(suffix) {
			return trimmed[:len(trimmed)-len(suffix)], level
		}
	}
	return trimmed, ""
}

func findConfigOption(options []ConfigOption, id string) (ConfigOption, bool) {
	for _, opt := range options {
		if opt.ID == id {
			return opt, true
		}
	}
	return ConfigOption{}, false
}

func validateConfigOptionChoice(opt ConfigOption, value string) error {
	if len(opt.Options) == 0 {
		return nil
	}
	allowed := make([]string, 0, len(opt.Options))
	for _, choice := range opt.Options {
		if choice.Value == value {
			return nil
		}
		allowed = append(allowed, choice.Value)
	}
	return fmt.Errorf("acp: invalid %s %q (allowed: %s)", opt.ID, value, strings.Join(allowed, ", "))
}

// ConfigureModelAndThoughtLevel configures the session model and thought level
// using two-step `session/set_config_option` when `session/new` returned a
// `model` configOption (falling back to `session/set_model` for agents such as
// `opencode acp` that do not expose `configOptions`).
func (c *Client) ConfigureModelAndThoughtLevel(ctx context.Context, sessionID, modelSpec, explicitThoughtLevel string, initialOptions []ConfigOption) ([]ConfigOption, error) {
	model, parsedThought := SplitModelAndThoughtLevel(modelSpec)
	thought := strings.ToLower(strings.TrimSpace(explicitThoughtLevel))
	if thought == "" {
		thought = parsedThought
	}

	if _, hasModelOption := findConfigOption(initialOptions, "model"); !hasModelOption {
		if strings.TrimSpace(modelSpec) != "" {
			if err := c.SetModel(ctx, sessionID, modelSpec); err != nil {
				return initialOptions, err
			}
		}
		return initialOptions, nil
	}

	opts := initialOptions
	if model != "" {
		res, err := c.SetConfigOption(ctx, sessionID, "model", model)
		if err != nil {
			return opts, err
		}
		if len(res.ConfigOptions) > 0 {
			opts = res.ConfigOptions
		}
	}

	if thought != "" {
		if thoughtOpt, ok := findConfigOption(opts, "thought_level"); ok {
			if err := validateConfigOptionChoice(thoughtOpt, thought); err != nil {
				return opts, err
			}
			res, err := c.SetConfigOption(ctx, sessionID, "thought_level", thought)
			if err != nil {
				return opts, err
			}
			if len(res.ConfigOptions) > 0 {
				opts = res.ConfigOptions
			}
		}
	}
	return opts, nil
}

// NewSession creates a new ACP session via `session/new`, ensuring mcpServers
// always marshals as `[]` rather than `null`.
func (c *Client) NewSession(ctx context.Context, params NewSessionParams) (NewSessionResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []MCPServer{}
	}
	var res NewSessionResult
	if err := c.call(ctx, "session/new", params, &res); err != nil {
		return NewSessionResult{}, err
	}
	if strings.TrimSpace(res.SessionID) == "" {
		return NewSessionResult{}, errors.New("acp: session/new returned empty sessionId")
	}
	return res, nil
}

// Prompt sends a `session/prompt` request and awaits the final PromptResult
// while streaming `session/update` notifications to OnUpdate.
func (c *Client) Prompt(ctx context.Context, params PromptParams) (PromptResult, error) {
	if params.Prompt == nil {
		params.Prompt = []ContentBlock{}
	}
	c.promptMu.Lock()
	c.promptBuf.Reset()
	c.promptSession = params.SessionID
	c.promptActive = true
	c.promptMu.Unlock()
	defer func() {
		c.promptMu.Lock()
		c.promptActive = false
		c.promptSession = ""
		c.promptMu.Unlock()
	}()

	var res PromptResult
	if err := c.call(ctx, "session/prompt", params, &res); err != nil {
		return PromptResult{}, err
	}
	if res.Usage == nil {
		res.Usage = extractUsageFromMeta(res.Meta)
	}
	if strings.TrimSpace(res.Text) == "" {
		c.promptMu.Lock()
		res.Text = c.promptBuf.String()
		c.promptMu.Unlock()
	}
	return res, nil
}

// Close shuts down the ACP client, cancels pending calls, closes stdin, waits
// briefly for clean process exit, and terminates any lingering subprocess.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.cancel()
		c.failAllPending(errors.New("acp: client closed"))
		if c.writer != nil {
			_ = c.writer.Close()
		}

		if c.killProc != nil {
			c.closeErr = c.killProc()
		} else if c.waitExit != nil {
			c.closeErr = c.waitExit()
		}

		select {
		case <-c.readerDone:
		case <-time.After(defaultCloseGrace):
		}
		c.handlerWG.Wait()
	})
	return c.closeErr
}

// NewGrantPolicyPermissionHandler builds a PermissionHandler wired directly
// through bsq.EvaluatePolicy. Out-of-scope actions are auto-denied
// in-process without ever invoking ApprovalForwarder.
func NewGrantPolicyPermissionHandler(cfg PolicyBridgeConfig) PermissionHandler {
	return func(ctx context.Context, req PermissionRequest) (PermissionResponse, error) {
		toolName, args := mapACPRequestToTool(req.ToolCall)
		decision := evaluateACPPolicy(cfg, toolName, args)
		if !decision.Allowed {
			return rejectPermissionResponse(req.Options), nil
		}
		if len(req.ToolCall.Locations) > 1 {
			for _, loc := range req.ToolCall.Locations {
				locPath := strings.TrimSpace(loc.Path)
				if locPath == "" {
					continue
				}
				locArgs := cloneArgsWithFilePath(args, locPath)
				if !evaluateACPPolicy(cfg, toolName, locArgs).Allowed {
					return rejectPermissionResponse(req.Options), nil
				}
			}
		}

		if cfg.AutoApproveInScope {
			return allowPermissionResponse(req.Options), nil
		}

		fwd := cfg.Forwarder
		if fwd == nil && cfg.ApprovalIPC != nil {
			fwd = NewIPCApprovalForwarder(cfg.ApprovalIPC, "", "", cfg.ApprovalTimeout)
		}
		if fwd == nil {
			return rejectPermissionResponse(req.Options), nil
		}

		session := strings.TrimSpace(cfg.Session)
		if session == "" {
			session = req.SessionID
		}
		title := strings.TrimSpace(req.ToolCall.Title)
		if title == "" {
			title = toolName
		}
		approval, err := fwd.RequestApproval(ctx, ApprovalRequest{
			Session:   session,
			RequestID: req.ToolCall.ToolCallID,
			Kind:      "permission",
			Title:     title,
			Summary:   fmt.Sprintf("ACP %s (%s)", toolName, strings.TrimSpace(req.ToolCall.Kind)),
			Excerpt:   formatToolExcerpt(req.ToolCall),
		})
		if err != nil || !approval.Approved {
			return rejectPermissionResponse(req.Options), nil
		}
		return allowPermissionResponse(req.Options), nil
	}
}

func mapACPRequestToTool(tc ToolCallInfo) (string, map[string]any) {
	args := make(map[string]any, len(tc.RawInput)+2)
	for k, v := range tc.RawInput {
		args[k] = v
	}
	if len(tc.Locations) > 0 && strings.TrimSpace(tc.Locations[0].Path) != "" {
		if _, exists := args["file_path"]; !exists {
			args["file_path"] = tc.Locations[0].Path
		}
	}

	kind := strings.ToLower(strings.TrimSpace(tc.Kind))
	title := strings.ToLower(strings.TrimSpace(tc.Title))

	switch {
	case kind == "edit" || kind == "write" || strings.Contains(title, "write") || strings.Contains(title, "edit"):
		return "Write", args
	case kind == "read" || strings.Contains(title, "read"):
		return "Read", args
	case kind == "execute" || kind == "bash" || kind == "shell" || strings.Contains(title, "bash") || strings.Contains(title, "exec"):
		if _, ok := args["command"]; !ok && strings.TrimSpace(tc.Title) != "" {
			args["command"] = tc.Title
		}
		return "Bash", args
	default:
		if strings.TrimSpace(tc.Title) != "" {
			return tc.Title, args
		}
		return tc.Kind, args
	}
}

func evaluateACPPolicy(cfg PolicyBridgeConfig, toolName string, args map[string]any) bsq.PolicyDecision {
	return bsq.EvaluatePolicy(bsq.PolicyRequest{
		Role:              cfg.Role,
		Grant:             cfg.Grant,
		FailClosed:        cfg.FailClosed,
		DenyReason:        cfg.DenyReason,
		Cwd:               cfg.Cwd,
		ToolName:          toolName,
		Args:              args,
		MergePolicy:       cfg.MergePolicy,
		AllowWildcardBind: cfg.AllowWildcardBind,
		ScratchDir:        cfg.ScratchDir,
		ArtifactDir:       cfg.ArtifactDir,
		GrantKeyPath:      cfg.GrantKeyPath,
		HomeDir:           cfg.HomeDir,
		XDGStateHome:      cfg.XDGStateHome,
	})
}

func cloneArgsWithFilePath(args map[string]any, filePath string) map[string]any {
	cloned := make(map[string]any, len(args)+1)
	for k, v := range args {
		switch k {
		case "Path", "file_path", "path", "target_file", "notebook_path":
			continue
		default:
			cloned[k] = v
		}
	}
	cloned["file_path"] = filePath
	return cloned
}

func formatToolExcerpt(tc ToolCallInfo) string {
	var parts []string
	for _, loc := range tc.Locations {
		if strings.TrimSpace(loc.Path) != "" {
			parts = append(parts, loc.Path)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, ", ")
	}
	if cmd, ok := tc.RawInput["command"].(string); ok && strings.TrimSpace(cmd) != "" {
		return cmd
	}
	return tc.Title
}

func allowPermissionResponse(options []PermissionOption) PermissionResponse {
	for _, wantKind := range []string{"allow_once", "allow_always"} {
		for _, opt := range options {
			if strings.EqualFold(opt.Kind, wantKind) && opt.OptionID != "" {
				return PermissionResponse{
					Outcome: PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID},
				}
			}
		}
	}
	for _, opt := range options {
		if strings.Contains(strings.ToLower(opt.OptionID), "allow") && opt.OptionID != "" {
			return PermissionResponse{
				Outcome: PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID},
			}
		}
	}
	return PermissionResponse{Outcome: PermissionOutcome{Outcome: "selected"}}
}

func rejectPermissionResponse(options []PermissionOption) PermissionResponse {
	for _, wantKind := range []string{"reject_once", "reject_always"} {
		for _, opt := range options {
			if strings.EqualFold(opt.Kind, wantKind) && opt.OptionID != "" {
				return PermissionResponse{
					Outcome: PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID},
				}
			}
		}
	}
	return PermissionResponse{Outcome: PermissionOutcome{Outcome: "cancelled"}}
}

// RPCError represents a JSON-RPC 2.0 error object returned by an ACP peer.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp rpc error (%d): %s", e.Code, e.Message)
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage
	Err    error
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.ctx.Err(); err != nil {
		return errors.New("acp: client closed")
	}

	idNum := c.nextID.Add(1)
	idRaw, _ := json.Marshal(idNum)
	idKey := string(idRaw)

	var paramsRaw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("acp: marshal %s params: %w", method, err)
		}
		paramsRaw = b
	}

	respCh := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	if c.ctx.Err() != nil {
		c.pendingMu.Unlock()
		return errors.New("acp: client closed")
	}
	c.pending[idKey] = respCh
	c.pendingMu.Unlock()

	msg := rpcMessage{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  paramsRaw,
	}
	if err := c.writeMessage(msg); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
		return err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return errors.New("acp: connection closed")
		}
		if resp.Err != nil {
			return resp.Err
		}
		if out != nil && len(resp.Result) > 0 && !bytes.Equal(bytes.TrimSpace(resp.Result), []byte("null")) {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("acp: decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
		return ctx.Err()
	case <-c.ctx.Done():
		return errors.New("acp: client closed")
	}
}

func (c *Client) writeMessage(msg rpcMessage) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("acp: marshal message: %w", err)
	}
	payload = append(payload, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writer == nil {
		return errors.New("acp: nil writer")
	}
	_, err = c.writer.Write(payload)
	return err
}

func (c *Client) readLoop(r io.Reader) {
	defer close(c.readerDone)
	reader := bufio.NewReaderSize(r, readBufferSize)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			c.dispatchLine(trimmed)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.failAllPending(fmt.Errorf("acp: read stdout: %w", err))
			} else {
				c.failAllPending(errors.New("acp: stdout closed (EOF)"))
			}
			return
		}
	}
}

func (c *Client) dispatchLine(line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}

	// Response to an outbound request.
	if msg.Method == "" && len(msg.ID) > 0 {
		key := string(bytes.TrimSpace(msg.ID))
		c.pendingMu.Lock()
		ch, ok := c.pending[key]
		if ok {
			delete(c.pending, key)
		}
		c.pendingMu.Unlock()
		if ok {
			if msg.Error != nil {
				ch <- rpcResponse{Err: msg.Error}
			} else {
				ch <- rpcResponse{Result: msg.Result}
			}
		}
		return
	}

	// Inbound notification.
	if msg.Method == "session/update" {
		if upd, ok := parseSessionUpdate(msg.Params); ok {
			if upd.SessionUpdate == "agent_message_chunk" && upd.Content != nil && upd.Content.Text != "" {
				c.appendPromptChunk(upd.SessionID, upd.Content.Text)
			}
			if c.onUpdate != nil {
				c.onUpdate(upd)
			}
		}
		return
	}

	// Inbound server-to-client request.
	if len(msg.ID) > 0 && msg.Method != "" {
		c.handlerWG.Add(1)
		go func(id json.RawMessage, method string, params json.RawMessage) {
			defer c.handlerWG.Done()
			c.handleServerRequest(id, method, params)
		}(append([]byte(nil), msg.ID...), msg.Method, append([]byte(nil), msg.Params...))
	}
}

func (c *Client) handleServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case "session/request_permission":
		var req PermissionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			_ = c.writeMessage(rpcMessage{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &RPCError{Code: -32602, Message: "invalid session/request_permission params"},
			})
			return
		}
		var resp PermissionResponse
		if c.onPermission != nil {
			var err error
			resp, err = c.onPermission(c.ctx, req)
			if err != nil {
				resp = rejectPermissionResponse(req.Options)
			}
		} else {
			resp = rejectPermissionResponse(req.Options)
		}
		resRaw, _ := json.Marshal(resp)
		_ = c.writeMessage(rpcMessage{
			JSONRPC: "2.0",
			ID:      id,
			Result:  resRaw,
		})
	default:
		_ = c.writeMessage(rpcMessage{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &RPCError{Code: -32601, Message: fmt.Sprintf("method %q not implemented", method)},
		})
	}
}

func extractUsageFromMeta(meta *PromptMeta) *UsageStats {
	if meta == nil {
		return nil
	}
	if meta.Usage != nil {
		return meta.Usage
	}
	if meta.InputTokens > 0 || meta.OutputTokens > 0 || meta.CachedTokens > 0 || meta.TotalTokens > 0 {
		return &UsageStats{
			InputTokens:  meta.InputTokens,
			OutputTokens: meta.OutputTokens,
			CachedTokens: meta.CachedTokens,
			TotalTokens:  meta.TotalTokens,
		}
	}
	return nil
}

func parseSessionUpdate(raw json.RawMessage) (SessionUpdate, bool) {
	if len(raw) == 0 {
		return SessionUpdate{}, false
	}
	var envelope struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string             `json:"sessionUpdate"`
			Content       *ContentBlock      `json:"content,omitempty"`
			ToolCallID    string             `json:"toolCallId,omitempty"`
			Title         string             `json:"title,omitempty"`
			Kind          string             `json:"kind,omitempty"`
			Status        string             `json:"status,omitempty"`
			RawInput      map[string]any     `json:"rawInput,omitempty"`
			Locations     []ToolCallLocation `json:"locations,omitempty"`
			Usage         *UsageStats        `json:"usage,omitempty"`
			Meta          *PromptMeta        `json:"_meta,omitempty"`
		} `json:"update"`
		Usage *UsageStats `json:"usage,omitempty"`
		Meta  *PromptMeta `json:"_meta,omitempty"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return SessionUpdate{}, false
	}
	usage := envelope.Update.Usage
	if usage == nil {
		usage = extractUsageFromMeta(envelope.Update.Meta)
	}
	if usage == nil {
		usage = envelope.Usage
	}
	if usage == nil {
		usage = extractUsageFromMeta(envelope.Meta)
	}
	return SessionUpdate{
		SessionID:     envelope.SessionID,
		SessionUpdate: envelope.Update.SessionUpdate,
		Content:       envelope.Update.Content,
		ToolCallID:    envelope.Update.ToolCallID,
		Title:         envelope.Update.Title,
		Kind:          envelope.Update.Kind,
		Status:        envelope.Update.Status,
		RawInput:      envelope.Update.RawInput,
		Locations:     envelope.Update.Locations,
		Usage:         usage,
	}, true
}

func (c *Client) appendPromptChunk(sessionID, text string) {
	c.promptMu.Lock()
	defer c.promptMu.Unlock()
	if !c.promptActive {
		return
	}
	if c.promptSession != "" && sessionID != "" && sessionID != c.promptSession {
		return
	}
	c.promptBuf.WriteString(text)
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for k, ch := range c.pending {
		delete(c.pending, k)
		ch <- rpcResponse{Err: err}
	}
}

type boundedBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
