package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/webpush"
)

const (
	defaultWebCommandTimeout = 5 * time.Second
	maxLedgerEscalationAge   = 24 * time.Hour
	defaultGitHost           = "local"
)

// CommandRunner abstracts subprocess execution for web adapters and CLI helpers.
type CommandRunner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// ExecCommandRunner executes commands via os/exec.
type ExecCommandRunner struct{}

// Run implements CommandRunner.
func (ExecCommandRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.CombinedOutput()
}

func resolveRunner(r CommandRunner) CommandRunner {
	if r != nil {
		return r
	}
	return ExecCommandRunner{}
}

func resolveTimeout(d time.Duration) time.Duration {
	return orDefault(d, defaultWebCommandTimeout)
}

func rexBaseArgs(host string, timeout time.Duration) []string {
	var args []string
	if host != "" && host != defaultGitHost {
		args = append(args, "--server", host)
	}
	return append(args, "--timeout", resolveTimeout(timeout).String(), "--autostart=false")
}

// FormatPublicURL constructs the public URL for origin and basePath.
func FormatPublicURL(origin, basePath string) string {
	o := strings.TrimRight(strings.TrimSpace(origin), "/")
	if o == "" {
		return ""
	}
	if basePath == "" || basePath == "/" {
		return o + "/"
	}
	return o + basePath + "/"
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid json body")
		return false
	}
	return true
}

func openWorkspaceLedger(workdir string, fsync ledger.FsyncPolicy, requireExisting bool) *ledger.Store {
	if strings.TrimSpace(workdir) == "" {
		return nil
	}
	ledgerDir := bsq.ResolveLedgerDir(workdir)
	if strings.TrimSpace(ledgerDir) == "" {
		return nil
	}
	if requireExisting {
		if _, err := os.Stat(filepath.Join(ledgerDir, "ledger.jsonl")); err != nil {
			return nil
		}
	} else if os.MkdirAll(ledgerDir, 0o755) != nil {
		return nil
	}
	st, _, _ := ledger.Open(ledger.Options{Dir: ledgerDir, Fsync: fsync, DisableAutoCompact: requireExisting})
	return st
}

// WebPushAdapter bridges PushSender to internal/webpush.Sender.
type WebPushAdapter struct {
	Sender   *webpush.Sender
	TTL      time.Duration
	Origin   string
	BasePath string
}

// BuildApprovalNavigateURL constructs the relative deepLink and full navigate URL
// for an approval notification without double slashes.
func BuildApprovalNavigateURL(origin, basePath, approvalID string) (deepLink, navigate string) {
	prefix := ""
	if trimmed := strings.TrimSpace(basePath); trimmed != "" && trimmed != "/" {
		if norm, err := bsq.NormalizeWebBasePath(trimmed); err == nil && norm != "/" {
			prefix = norm
		}
	}
	deepLink = prefix + "/?tab=inbox&approval=" + url.QueryEscape(approvalID)
	o := strings.TrimRight(strings.TrimSpace(origin), "/")
	if o == "" {
		return deepLink, deepLink
	}
	return deepLink, o + deepLink
}

// NotifyApproval formats a Declarative Web Push notification for ap and
// broadcasts it to all stored subscriptions.
func (a *WebPushAdapter) NotifyApproval(ctx context.Context, ap PendingApproval) error {
	if a == nil || a.Sender == nil {
		return nil
	}
	title, body := FormatPushNotification(ap)
	deepLink, navigate := BuildApprovalNavigateURL(a.Origin, a.BasePath, ap.ID)

	payload, err := webpush.BuildDeclarativePayload(title, body, navigate, webpush.BSQMeta{
		ApprovalID: ap.ID, Session: ap.Session, Host: ap.Host, Kind: ap.Kind, DeepLink: deepLink,
	})
	if err != nil {
		return err
	}
	_, err = a.Sender.Broadcast(ctx, payload, webpush.SendOptions{TTL: a.TTL, Topic: webpush.TopicForApproval(ap.ID)})
	return err
}

// DismissApproval is a silent collapse no-op for resolved approvals.
func (a *WebPushAdapter) DismissApproval(_ context.Context, _ PendingApproval) error { return nil }

// RegisterPushRoutes registers the Web Push VAPID, subscription, and test endpoints on mux.
func RegisterPushRoutes(mux *http.ServeMux, vapid *webpush.VAPIDKeys, store *webpush.Store, sender *webpush.Sender, origin, basePath string) {
	mux.HandleFunc("GET /api/v1/push/vapid-public-key", func(w http.ResponseWriter, _ *http.Request) {
		if vapid == nil || strings.TrimSpace(vapid.PublicKey) == "" {
			writeErrorJSON(w, http.StatusServiceUnavailable, "VAPID public key unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"public_key": vapid.PublicKey})
	})

	requireStore := func(w http.ResponseWriter) bool {
		if store == nil {
			writeErrorJSON(w, http.StatusServiceUnavailable, "push subscription store unavailable")
		}
		return store != nil
	}

	mux.HandleFunc("POST /api/v1/push/subscribe", func(w http.ResponseWriter, r *http.Request) {
		var sub webpush.Subscription
		if !requireStore(w) || !decodeJSONBody(w, r, &sub) {
			return
		}
		sub.UserAgent = firstNonEmpty(sub.UserAgent, strings.TrimSpace(r.UserAgent()))
		if err := store.Upsert(sub); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "subscribed", "endpoint": sub.Endpoint})
	})

	mux.HandleFunc("POST /api/v1/push/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Endpoint string `json:"endpoint"`
		}
		if !requireStore(w) || !decodeJSONBody(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Endpoint) == "" {
			writeErrorJSON(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		if err := store.Delete(req.Endpoint); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "unsubscribed", "endpoint": req.Endpoint})
	})

	mux.HandleFunc("/api/v1/push/test", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeErrorJSON(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if store == nil || sender == nil {
			writeErrorJSON(w, http.StatusServiceUnavailable, "push sender unavailable")
			return
		}
		subs, err := store.List()
		if err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(subs) == 0 {
			writeErrorJSON(w, http.StatusBadRequest, "no push subscriptions registered")
			return
		}
		navigate := FormatPublicURL(origin, basePath)
		if navigate == "" {
			navigate = "/"
			if norm := normalizeBasePath(basePath); norm != "/" {
				navigate = norm + "/"
			}
		}
		payload, err := webpush.BuildDeclarativePayload("BorderSquirrel Push Test", "Lock-screen notifications are working!", navigate, webpush.BSQMeta{Kind: "test"})
		if err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		results, err := sender.Broadcast(r.Context(), payload, webpush.SendOptions{Urgency: "high"})
		if err != nil && len(results) == 0 {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		var sent, failed, pruned int
		for _, res := range results {
			if res.Err == nil {
				sent++
			} else {
				failed++
			}
			if res.Expired {
				pruned++
			}
		}
		writeJSON(w, http.StatusOK, map[string]int{"sent": sent, "failed": failed, "pruned": pruned})
	})
}

// FleetDiscoverFunc abstracts fleet.DiscoverFleet for testing.
type FleetDiscoverFunc func(opts fleet.FleetOptions) fleet.FleetReport

func discoverFleet(fn FleetDiscoverFunc, project string) fleet.FleetReport {
	if fn == nil {
		fn = fleet.DiscoverFleet
	}
	return fn(fleet.FleetOptions{Project: project})
}

// RexSourceAdapter implements RexSource using DiscoverFleet and rex CLI calls.
type RexSourceAdapter struct {
	Project  string
	Discover FleetDiscoverFunc
	Runner   CommandRunner
	Timeout  time.Duration

	mu         sync.RWMutex
	workspaces map[string]string
}

// ListBlocked discovers live Rex OSC 7501 state=blocked blocks across the fleet.
func (a *RexSourceAdapter) ListBlocked(ctx context.Context) ([]RexBlockedItem, error) {
	report := discoverFleet(a.Discover, a.Project)
	type hostSess struct{ host, rexSession string }
	seen := make(map[string]struct{})
	var targets []hostSess

	a.mu.Lock()
	if a.workspaces == nil {
		a.workspaces = make(map[string]string)
	}
	for _, s := range report.Sessions {
		host := firstNonEmpty(s.Host, defaultGitHost)
		rexSess := s.RexSession()
		if s.Workspace != "" {
			a.workspaces[host+"\x00"+rexSess] = s.Workspace
			a.workspaces[host+"\x00"+s.Session] = s.Workspace
		}
		key := host + "\x00" + rexSess
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			targets = append(targets, hostSess{host: host, rexSession: rexSess})
		}
	}
	a.mu.Unlock()

	r := resolveRunner(a.Runner)
	var items []RexBlockedItem
	for _, t := range targets {
		items = append(items, a.listBlockedForSession(ctx, r, t.host, t.rexSession)...)
	}
	return items, nil
}

func (a *RexSourceAdapter) listBlockedForSession(ctx context.Context, r CommandRunner, host, rexSess string) []RexBlockedItem {
	base := rexBaseArgs(host, a.Timeout)
	out, err := r.Run(ctx, nil, "rex", append(append([]string{}, base...), "-s", rexSess, "api", "call", "session.view", "{}")...)
	if err != nil {
		return nil
	}
	var view struct {
		Windows []struct {
			Layers []struct {
				Blocks []struct {
					BlockID string `json:"block_id"`
					Label   string `json:"label"`
				} `json:"blocks"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if json.Unmarshal(out, &view) != nil {
		return nil
	}
	var items []RexBlockedItem
	for _, w := range view.Windows {
		for _, l := range w.Layers {
			for _, blk := range l.Blocks {
				if blk.BlockID == "" || isExcludedRexOSCBlock(blk.Label) || isExcludedRexOSCBlock(blk.BlockID) {
					continue
				}
				payload, _ := json.Marshal(map[string]any{"block_id": blk.BlockID, "method": "program_status", "args": map[string]any{}})
				raw, err := r.Run(ctx, payload, "rex", append(append([]string{}, base...), "-s", rexSess, "api", "call", "block.method", "-")...)
				if err != nil {
					continue
				}
				var resp struct {
					Records []struct {
						ID, State, Kind, App, Title, Msg string
						UpdatedAt                        string `json:"updated_at"`
						Timestamp                        string `json:"timestamp"`
					} `json:"records"`
				}
				if json.Unmarshal(raw, &resp) != nil {
					continue
				}
				for _, rec := range resp.Records {
					if strings.EqualFold(strings.TrimSpace(rec.State), "blocked") {
						item := RexBlockedItem{
							Host: host, Session: rexSess, BlockID: blk.BlockID, BlockLabel: strings.TrimSpace(blk.Label),
							Kind:     rec.Kind,
							App:      strings.TrimSpace(rec.App),
							StateSeq: firstNonEmpty(strings.TrimSpace(rec.UpdatedAt), strings.TrimSpace(rec.Timestamp), rec.ID+":"+rec.Msg),
							Title:    firstNonEmpty(strings.TrimSpace(rec.Title), fmt.Sprintf("Blocked in %s", rexSess)),
							Summary:  strings.TrimSpace(rec.Msg),
						}
						if isExcludedRexOSCItem(item) {
							continue
						}
						items = append(items, item)
					}
				}
			}
		}
	}
	return items
}

// CaptureBlock captures the terminal output of a Rex block using `rex capture --trim`.
func (a *RexSourceAdapter) CaptureBlock(ctx context.Context, host, session, blockID string, _ int) (string, error) {
	args := append(rexBaseArgs(host, a.Timeout), "capture", "-s", session, "-b", blockID, "--trim")
	out, err := resolveRunner(a.Runner).Run(ctx, nil, "rex", args...)
	if err != nil {
		return "", fmt.Errorf("rex capture: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// CurrentHeadSHA returns the current git HEAD SHA for a local session workspace.
func (a *RexSourceAdapter) CurrentHeadSHA(ctx context.Context, host, session string) (string, error) {
	if host != "" && host != defaultGitHost {
		return "", nil
	}
	a.mu.RLock()
	workdir := a.workspaces[defaultGitHost+"\x00"+session]
	a.mu.RUnlock()
	if strings.TrimSpace(workdir) == "" {
		return "", nil
	}
	out, err := resolveRunner(a.Runner).Run(ctx, nil, "git", "-C", workdir, "rev-parse", "HEAD")
	if err != nil {
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// EscalationSourceAdapter implements EscalationSource using DiscoverFleet,
// dash.ScanBrain, and run ledger ESCALATION_OPENED records.
type EscalationSourceAdapter struct {
	Project  string
	Discover FleetDiscoverFunc
	Runner   CommandRunner
	Now      func() time.Time
}

// ListEscalations aggregates active escalations from swarm boards and run ledgers.
func (a *EscalationSourceAdapter) ListEscalations(ctx context.Context) ([]EscalationItem, error) {
	runner := resolveRunner(a.Runner)
	nowFn := a.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	var out []EscalationItem
	for _, fs := range discoverFleet(a.Discover, a.Project).Sessions {
		host := firstNonEmpty(fs.Host, defaultGitHost)
		var posts []dash.BoardPost
		var envelopes []ledger.Envelope
		var headSHA string

		if host == defaultGitHost && strings.TrimSpace(fs.Workspace) != "" {
			posts = dash.ScanBrain(dash.ScanOptions{Session: fs.Session, Workdir: fs.Workspace, Role: fs.Role, Now: now}).BoardPosts
			if st := openWorkspaceLedger(fs.Workspace, "", true); st != nil {
				all, _, _ := st.ReadAll()
				_ = st.Close()
				for _, env := range all {
					if env.Type == ledger.EventEscalationOpened && now.Sub(env.TS) <= maxLedgerEscalationAge {
						envelopes = append(envelopes, env)
					}
				}
			}
			if shaOut, err := runner.Run(ctx, nil, "git", "-C", fs.Workspace, "rev-parse", "HEAD"); err == nil {
				headSHA = strings.TrimSpace(string(shaOut))
			}
		}

		merged := MergeEscalationSources(host, fs.Session, fs.Project, posts, envelopes, headSHA)
		if len(merged) == 0 && strings.TrimSpace(fs.Escalation) != "" {
			merged = append(merged, EscalationItem{
				Key: fmt.Sprintf("fleet:%s:%s", host, fs.Session), Host: host, Session: fs.Session,
				Project: fs.Project, Agent: fs.Session, Tag: "escalate",
				Reason: strings.TrimSpace(fs.Escalation), HeadSHA: headSHA, Time: now,
			})
		}
		out = append(out, merged...)
	}
	return out, nil
}

// ActionDispatcherAdapter implements ActionDispatcher using `rex send` /
// `rex send-key` and `fleet.FleetSend`.
type ActionDispatcherAdapter struct {
	Runner  CommandRunner
	Timeout time.Duration
	SendFn  func(opts fleet.FleetSendOptions) error
}

func runRexSendKey(ctx context.Context, r CommandRunner, baseArgs []string, session, block, key string) error {
	args := append(append([]string{}, baseArgs...), "send-key", "-s", session, "-b", block, key)
	if out, err := r.Run(ctx, nil, "rex", args...); err != nil {
		return fmt.Errorf("rex send-key: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runRexSendText(ctx context.Context, r CommandRunner, baseArgs []string, session, block, text string) error {
	if text != "" {
		args := append(append([]string{}, baseArgs...), "send", "-s", session, "-b", block, "--", text)
		if out, err := r.Run(ctx, nil, "rex", args...); err != nil {
			return fmt.Errorf("rex send: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	return runRexSendKey(ctx, r, baseArgs, session, block, "enter")
}

// SendRexInput injects terminal input or a special control key into a Rex block.
func (a *ActionDispatcherAdapter) SendRexInput(ctx context.Context, host, session, blockID, input string) error {
	if strings.TrimSpace(session) == "" {
		return errors.New("cannot dispatch rex input: missing session")
	}
	if strings.TrimSpace(blockID) == "" {
		return errors.New("cannot dispatch rex input: missing block_id")
	}
	r := resolveRunner(a.Runner)
	base := rexBaseArgs(host, a.Timeout)
	switch input {
	case "\x0b":
		return runRexSendKey(ctx, r, base, session, blockID, "ctrl+k")
	case "\x1b":
		return runRexSendKey(ctx, r, base, session, blockID, "esc")
	}
	return runRexSendText(ctx, r, base, session, blockID, strings.TrimRight(input, "\r\n"))
}

// SendEscalationReply resolves an escalation by posting to the orchestrator
// block (and Fleet Board when Project is set).
func (a *ActionDispatcherAdapter) SendEscalationReply(ctx context.Context, approval PendingApproval, req ResolveRequest) error {
	var msg string
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "approve", "yes", "y":
		msg = "[approved]"
	case "deny", "no", "n":
		msg = "[resolved] denied"
	case "choice":
		msg = "[resolved] " + strings.TrimSpace(req.Choice)
	case "text":
		msg = "[resolved] " + strings.TrimSpace(req.Text)
	default:
		return fmt.Errorf("unsupported escalation action %q", req.Action)
	}
	if actor := strings.TrimSpace(req.Actor); actor != "" {
		msg = fmt.Sprintf("%s (by %s)", msg, actor)
	}
	if req.Approver != nil && strings.HasPrefix(msg, "[approved]") {
		if trailer := req.Approver.ApprovedByTrailer(); trailer != "" {
			msg = fmt.Sprintf("%s | %s", msg, gate.FormatApprovedByTrailer(trailer))
		}
	}
	if strings.TrimSpace(approval.Project) != "" {
		sendFn := a.SendFn
		if sendFn == nil {
			sendFn = fleet.FleetSend
		}
		if sendFn(fleet.FleetSendOptions{
			Project: approval.Project, Host: approval.Host, Session: approval.Session,
			From: req.Actor, Message: msg, Direct: true,
		}) == nil {
			return nil
		}
	}
	if strings.TrimSpace(approval.Session) == "" {
		return errors.New("cannot dispatch escalation reply: missing session")
	}
	return a.SendRexInput(ctx, approval.Host, approval.Session, firstNonEmpty(strings.TrimSpace(approval.BlockID), "orchestrator"), msg+"\r")
}

// FleetWorkspaceResolver implements SessionWorkspaceResolver using live fleet discovery.
type FleetWorkspaceResolver struct {
	Project  string
	Discover FleetDiscoverFunc
}

// ResolveWorkspace returns the workspace directory for (host, session).
func (r *FleetWorkspaceResolver) ResolveWorkspace(_ context.Context, host, session string) (string, error) {
	targetHost := firstNonEmpty(strings.TrimSpace(host), defaultGitHost)
	targetSession := strings.TrimSpace(session)
	if targetSession == "" {
		return "", fmt.Errorf("%w: %w: empty session", ErrDocNotFound, os.ErrNotExist)
	}
	for _, s := range discoverFleet(r.Discover, r.Project).Sessions {
		if firstNonEmpty(strings.TrimSpace(s.Host), defaultGitHost) != targetHost {
			continue
		}
		if s.Session == targetSession || s.RexSession() == targetSession {
			if strings.TrimSpace(s.Workspace) != "" {
				return s.Workspace, nil
			}
			break
		}
	}
	return "", fmt.Errorf("%w: %w: workspace not found for %s/%s", ErrDocNotFound, os.ErrNotExist, targetHost, targetSession)
}

// NewApprovalLedgerSink returns an ApprovalEngineConfig.OnResolved callback
// that appends an EventApprovalResolved record to the resolved workspace's run ledger.
func NewApprovalLedgerSink(resolver SessionWorkspaceResolver, fallbackWorkdir string) func(context.Context, PendingApproval, ResolveRequest) {
	return func(ctx context.Context, ap PendingApproval, req ResolveRequest) {
		workdir := strings.TrimSpace(fallbackWorkdir)
		if resolver != nil {
			if resolved, err := resolver.ResolveWorkspace(ctx, ap.Host, ap.Session); err == nil && strings.TrimSpace(resolved) != "" {
				workdir = strings.TrimSpace(resolved)
			}
		}
		store := openWorkspaceLedger(workdir, ledger.FsyncCritical, false)
		if store == nil {
			return
		}
		defer func() { _ = store.Close() }()

		payload := ledger.ApprovalResolvedPayload{
			ApprovalID: ap.ID, Channel: ap.Channel, Action: req.Action,
			Resolution: ap.Resolution, ResolvedVia: ap.ResolvedVia,
			HeadSHA: ap.HeadSHA, BiometricVerified: req.BiometricVerified,
		}
		if p := ap.ResolvedPrincipal; p != nil {
			payload.OrgID, payload.UserID, payload.Email = p.EffectiveOrgID(), p.UserID, p.Email
			payload.Roles = append([]string(nil), p.Roles...)
			payload.Groups = append([]string(nil), p.Groups...)
		}
		if raw, err := json.Marshal(payload); err == nil {
			_, _ = store.Append(ledger.Envelope{Type: ledger.EventApprovalResolved, Session: ap.Session, Pane: ap.BlockID, Payload: raw})
		}
	}
}

// NewApprovalIPCStoreForWorkspace opens the durable ApprovalIPCStore and
// optional workspace run ledger for ApprovalEngine wiring.
func NewApprovalIPCStoreForWorkspace(workdir string, getenv func(string) string) (*policy.ApprovalIPCStore, *ledger.Store, error) {
	ledgerStore := openWorkspaceLedger(workdir, ledger.FsyncCritical, false)
	ipcStore, err := policy.NewApprovalIPCStore(policy.ResolveApprovalsDir(workdir, getenv), ledgerStore)
	if err != nil {
		if ledgerStore != nil {
			_ = ledgerStore.Close()
		}
		return nil, nil, err
	}
	return ipcStore, ledgerStore, nil
}

// NewApprovalEngineWithIPC constructs an ApprovalEngine wired to the
// durable ApprovalIPCStore and run ledger alongside legacy Rex/Escalation adapters.
func NewApprovalEngineWithIPC(
	cfg ApprovalEngineConfig, workdir string, getenv func(string) string,
	rex RexSource, esc EscalationSource, dispatcher ActionDispatcher, push PushSender, sse SSEBroadcaster,
) (*ApprovalEngine, func(), error) {
	bsq.EnsureRuntimePATH()
	ipcStore, ledgerStore, err := NewApprovalIPCStoreForWorkspace(workdir, getenv)
	if err != nil {
		return nil, nil, err
	}
	cfg.IPCStore, cfg.LedgerStore = ipcStore, ledgerStore
	return NewApprovalEngine(cfg, rex, esc, dispatcher, push, sse), func() {
		_ = ipcStore.Close()
		if ledgerStore != nil {
			_ = ledgerStore.Close()
		}
	}, nil
}

// RexEventHubOptions configures StartRexEventHub.
type RexEventHubOptions struct {
	Project    string
	Hosts      []string
	Runner     CommandRunner
	Discover   FleetDiscoverFunc
	Opener     fleet.RexEventStreamOpener
	RexBin     string
	ClientOpts fleet.RexEventClientOptions
}

// ResolveRexEventHosts returns "local" plus any configured or discovered
// remote Rex hosts, deduplicated with "local" first.
func ResolveRexEventHosts(ctx context.Context, opts RexEventHubOptions) []string {
	seen := map[string]struct{}{"local": {}}
	var remotes []string
	addRemote := func(raw string) {
		h := strings.TrimSpace(raw)
		if h == "" || h == "local" {
			return
		}
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			remotes = append(remotes, h)
		}
	}

	if len(opts.Hosts) > 0 {
		for _, h := range opts.Hosts {
			addRemote(h)
		}
	} else {
		probeCtx, cancel := context.WithTimeout(ctx, defaultWebCommandTimeout)
		out, err := resolveRunner(opts.Runner).Run(probeCtx, nil, "rex", "--timeout", defaultWebCommandTimeout.String(), "--autostart=false", "hosts", "list", "--json")
		cancel()
		if err == nil {
			for _, h := range parseRexHostsList(out) {
				addRemote(h)
			}
		}
		if opts.Discover != nil {
			for _, s := range opts.Discover(fleet.FleetOptions{Project: opts.Project}).Sessions {
				addRemote(s.Host)
			}
		}
	}
	sort.Strings(remotes)
	return append([]string{"local"}, remotes...)
}

func parseRexHostsList(data []byte) []string {
	var resp struct {
		Hosts []struct {
			Host struct {
				Label     string   `json:"label"`
				Endpoints []string `json:"endpoints"`
			} `json:"host"`
			Held bool `json:"held"`
		} `json:"hosts"`
	}
	if json.Unmarshal(data, &resp) != nil {
		return nil
	}
	var out []string
	for _, entry := range resp.Hosts {
		if label := strings.TrimSpace(entry.Host.Label); !entry.Held && label != "" {
			for _, ep := range entry.Host.Endpoints {
				if strings.TrimSpace(ep) != "" {
					out = append(out, label)
					break
				}
			}
		}
	}
	return out
}

// StartRexEventHub creates and runs a multi-host fleet.RexEventHub covering
// local and configured remote Rex hosts.
func StartRexEventHub(parentCtx context.Context, opts RexEventHubOptions) (<-chan fleet.RexEvent, func(), *fleet.RexEventHub) {
	bsq.EnsureRuntimePATH()
	baseOpts := opts.ClientOpts
	baseOpts.All = true
	if opts.Opener != nil {
		baseOpts.Opener = opts.Opener
	}
	if strings.TrimSpace(opts.RexBin) != "" {
		baseOpts.RexBin = opts.RexBin
	}
	hub := fleet.NewRexEventHub(baseOpts)
	for _, h := range ResolveRexEventHosts(parentCtx, opts) {
		hub.AddHost(h)
	}
	ch, unsub := hub.Subscribe()
	hubCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = hub.Run(hubCtx)
	}()
	var stopOnce sync.Once
	return ch, func() {
		stopOnce.Do(func() {
			cancel()
			<-done
			unsub()
		})
	}, hub
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
