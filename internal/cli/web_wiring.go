package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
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
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/web"
	"github.com/gofastercloud/bordersquirrel/internal/webpush"
)

const (
	defaultWebCommandTimeout = 5 * time.Second
	maxLedgerEscalationAge   = 24 * time.Hour
	defaultGitHost           = "local"
)

// WebCommandRunner abstracts subprocess execution for web adapters and CLI helpers.
type WebCommandRunner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

type execWebCommandRunner struct{}

func (execWebCommandRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.CombinedOutput()
}

// WebPushAdapter bridges web.PushSender to internal/webpush.Sender.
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
func (a *WebPushAdapter) NotifyApproval(ctx context.Context, ap web.PendingApproval) error {
	if a == nil || a.Sender == nil {
		return nil
	}
	title := ap.Title
	if strings.TrimSpace(ap.Session) != "" {
		title = fmt.Sprintf("[%s] %s", ap.Session, ap.Title)
	}
	body := strings.TrimSpace(ap.Summary)
	if body == "" {
		body = strings.TrimSpace(ap.Excerpt)
	}
	deepLink, navigate := BuildApprovalNavigateURL(a.Origin, a.BasePath, ap.ID)

	payload, err := webpush.BuildDeclarativePayload(title, body, navigate, webpush.FlightDeckMeta{
		ApprovalID: ap.ID,
		Session:    ap.Session,
		Host:       ap.Host,
		Kind:       ap.Kind,
		DeepLink:   deepLink,
	})
	if err != nil {
		return err
	}
	_, err = a.Sender.Broadcast(ctx, payload, webpush.SendOptions{
		TTL:   a.TTL,
		Topic: webpush.TopicForApproval(ap.ID),
	})
	return err
}

// DismissApproval is a silent collapse no-op for resolved approvals.
func (a *WebPushAdapter) DismissApproval(_ context.Context, _ web.PendingApproval) error {
	return nil
}

// RegisterPushRoutes registers the Web Push VAPID, subscription, and test
// endpoints on mux.
func RegisterPushRoutes(mux *http.ServeMux, vapid *webpush.VAPIDKeys, store *webpush.Store, sender *webpush.Sender, origin, basePath string) {
	mux.HandleFunc("GET /api/v1/push/vapid-public-key", func(w http.ResponseWriter, r *http.Request) {
		if vapid == nil || strings.TrimSpace(vapid.PublicKey) == "" {
			writeWebErrorJSON(w, http.StatusServiceUnavailable, "VAPID public key unavailable")
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]string{
			"public_key": vapid.PublicKey,
		})
	})

	mux.HandleFunc("POST /api/v1/push/subscribe", func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeWebErrorJSON(w, http.StatusServiceUnavailable, "push subscription store unavailable")
			return
		}
		var sub webpush.Subscription
		if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
			writeWebErrorJSON(w, http.StatusBadRequest, "invalid json body")
			return
		}
		if sub.UserAgent == "" {
			sub.UserAgent = strings.TrimSpace(r.UserAgent())
		}
		if err := store.Upsert(sub); err != nil {
			writeWebErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{
			"status":   "subscribed",
			"endpoint": sub.Endpoint,
		})
	})

	mux.HandleFunc("POST /api/v1/push/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeWebErrorJSON(w, http.StatusServiceUnavailable, "push subscription store unavailable")
			return
		}
		var req struct {
			Endpoint string `json:"endpoint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeWebErrorJSON(w, http.StatusBadRequest, "invalid json body")
			return
		}
		if strings.TrimSpace(req.Endpoint) == "" {
			writeWebErrorJSON(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		if err := store.Delete(req.Endpoint); err != nil {
			writeWebErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{
			"status":   "unsubscribed",
			"endpoint": req.Endpoint,
		})
	})

	mux.HandleFunc("/api/v1/push/test", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeWebErrorJSON(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if store == nil || sender == nil {
			writeWebErrorJSON(w, http.StatusServiceUnavailable, "push sender unavailable")
			return
		}
		subs, err := store.List()
		if err != nil {
			writeWebErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(subs) == 0 {
			writeWebErrorJSON(w, http.StatusBadRequest, "no push subscriptions registered")
			return
		}

		navigate := formatPublicWebURL(origin, basePath)
		if navigate == "" {
			if basePath != "" && basePath != "/" {
				navigate = basePath + "/"
			} else {
				navigate = "/"
			}
		}
		payload, err := webpush.BuildDeclarativePayload(
			"BorderSquirrel Push Test",
			"Lock-screen notifications are working!",
			navigate,
			webpush.FlightDeckMeta{Kind: "test"},
		)
		if err != nil {
			writeWebErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}

		results, err := sender.Broadcast(r.Context(), payload, webpush.SendOptions{
			Urgency: "high",
		})
		if err != nil && len(results) == 0 {
			writeWebErrorJSON(w, http.StatusInternalServerError, err.Error())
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
		writeWebJSON(w, http.StatusOK, map[string]int{
			"sent":   sent,
			"failed": failed,
			"pruned": pruned,
		})
	})
}

func writeWebJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeWebErrorJSON(w http.ResponseWriter, status int, msg string) {
	writeWebJSON(w, status, map[string]string{"error": msg})
}

// FleetDiscoverFunc abstracts fleet.DiscoverFleet for testing.
type FleetDiscoverFunc func(opts fleet.FleetOptions) fleet.FleetReport

// RexSourceAdapter implements web.RexSource using DiscoverFleet and rex CLI calls.
type RexSourceAdapter struct {
	Project  string
	Discover FleetDiscoverFunc
	Runner   WebCommandRunner
	Timeout  time.Duration

	mu         sync.RWMutex
	workspaces map[string]string // host\x00session -> workspace
}

func (a *RexSourceAdapter) discover() fleet.FleetReport {
	fn := a.Discover
	if fn == nil {
		fn = fleet.DiscoverFleet
	}
	return fn(fleet.FleetOptions{Project: a.Project})
}

func (a *RexSourceAdapter) runner() WebCommandRunner {
	if a.Runner != nil {
		return a.Runner
	}
	return execWebCommandRunner{}
}

func (a *RexSourceAdapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return defaultWebCommandTimeout
}

func (a *RexSourceAdapter) rexBaseArgs(host string) []string {
	var args []string
	if host != "" && host != defaultGitHost {
		args = append(args, "--server", host)
	}
	args = append(args, "--timeout", a.timeout().String(), "--autostart=false")
	return args
}

// ListBlocked discovers live Rex OSC 7501 state=blocked blocks across the fleet.
func (a *RexSourceAdapter) ListBlocked(ctx context.Context) ([]web.RexBlockedItem, error) {
	report := a.discover()
	type hostSess struct {
		host       string
		rexSession string
		session    string
	}
	seen := make(map[string]struct{})
	var targets []hostSess

	a.mu.Lock()
	if a.workspaces == nil {
		a.workspaces = make(map[string]string)
	}
	for _, s := range report.Sessions {
		host := s.Host
		if host == "" {
			host = defaultGitHost
		}
		rexSess := s.RexSession()
		if s.Workspace != "" {
			a.workspaces[host+"\x00"+rexSess] = s.Workspace
			a.workspaces[host+"\x00"+s.Session] = s.Workspace
		}
		key := host + "\x00" + rexSess
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, hostSess{host: host, rexSession: rexSess, session: s.Session})
	}
	a.mu.Unlock()

	var items []web.RexBlockedItem
	r := a.runner()
	for _, t := range targets {
		viewArgs := append(a.rexBaseArgs(t.host), "-s", t.rexSession, "api", "call", "session.view", "{}")
		out, err := r.Run(ctx, nil, "rex", viewArgs...)
		if err != nil {
			continue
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
		if err := json.Unmarshal(out, &view); err != nil {
			continue
		}
		for _, w := range view.Windows {
			for _, l := range w.Layers {
				for _, blk := range l.Blocks {
					if blk.BlockID == "" {
						continue
					}
					payload, _ := json.Marshal(map[string]any{
						"block_id": blk.BlockID,
						"method":   "program_status",
						"args":     map[string]any{},
					})
					bmArgs := append(a.rexBaseArgs(t.host), "-s", t.rexSession, "api", "call", "block.method", "-")
					raw, err := r.Run(ctx, payload, "rex", bmArgs...)
					if err != nil {
						continue
					}
					var resp struct {
						Records []struct {
							ID        string `json:"id"`
							State     string `json:"state"`
							Kind      string `json:"kind"`
							App       string `json:"app"`
							Title     string `json:"title"`
							Msg       string `json:"msg"`
							UpdatedAt string `json:"updated_at"`
							Timestamp string `json:"timestamp"`
						} `json:"records"`
					}
					if err := json.Unmarshal(raw, &resp); err != nil {
						continue
					}
					for _, rec := range resp.Records {
						if !strings.EqualFold(strings.TrimSpace(rec.State), "blocked") {
							continue
						}
						seq := strings.TrimSpace(rec.UpdatedAt)
						if seq == "" {
							seq = strings.TrimSpace(rec.Timestamp)
						}
						if seq == "" {
							seq = rec.ID + ":" + rec.Msg
						}
						title := strings.TrimSpace(rec.Title)
						if title == "" {
							title = fmt.Sprintf("Blocked in %s", t.rexSession)
						}
						items = append(items, web.RexBlockedItem{
							Host:     t.host,
							Session:  t.rexSession,
							BlockID:  blk.BlockID,
							Kind:     rec.Kind,
							App:      strings.TrimSpace(rec.App),
							StateSeq: seq,
							Title:    title,
							Summary:  strings.TrimSpace(rec.Msg),
						})
					}
				}
			}
		}
	}
	return items, nil
}

// CaptureBlock captures the terminal output of a Rex block using `rex capture --trim`.
func (a *RexSourceAdapter) CaptureBlock(ctx context.Context, host, session, blockID string, _ int) (string, error) {
	args := append(a.rexBaseArgs(host), "capture", "-s", session, "-b", blockID, "--trim")
	out, err := a.runner().Run(ctx, nil, "rex", args...)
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
	out, err := a.runner().Run(ctx, nil, "git", "-C", workdir, "rev-parse", "HEAD")
	if err != nil {
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// EscalationSourceAdapter implements web.EscalationSource using DiscoverFleet,
// dash.ScanBrain, and run ledger ESCALATION_OPENED records.
type EscalationSourceAdapter struct {
	Project  string
	Discover FleetDiscoverFunc
	Runner   WebCommandRunner
	Now      func() time.Time
}

// ListEscalations aggregates active escalations from swarm boards and run ledgers.
func (a *EscalationSourceAdapter) ListEscalations(ctx context.Context) ([]web.EscalationItem, error) {
	discover := a.Discover
	if discover == nil {
		discover = fleet.DiscoverFleet
	}
	runner := a.Runner
	if runner == nil {
		runner = execWebCommandRunner{}
	}
	nowFn := a.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	report := discover(fleet.FleetOptions{Project: a.Project})
	var out []web.EscalationItem
	for _, fs := range report.Sessions {
		host := fs.Host
		if host == "" {
			host = defaultGitHost
		}
		var posts []dash.BoardPost
		var envelopes []ledger.Envelope
		var headSHA string

		if host == defaultGitHost && strings.TrimSpace(fs.Workspace) != "" {
			snap := dash.ScanBrain(dash.ScanOptions{
				Session: fs.Session,
				Workdir: fs.Workspace,
				Role:    fs.Role,
				Now:     now,
			})
			posts = snap.BoardPosts

			ledgerDir := bsq.ResolveLedgerDir(fs.Workspace)
			if _, statErr := os.Stat(filepath.Join(ledgerDir, "ledger.jsonl")); statErr == nil {
				if st, _, openErr := ledger.Open(ledger.Options{
					Dir:                ledgerDir,
					DisableAutoCompact: true,
				}); openErr == nil {
					all, _, _ := st.ReadAll()
					_ = st.Close()
					for _, env := range all {
						if env.Type == ledger.EventEscalationOpened && now.Sub(env.TS) <= maxLedgerEscalationAge {
							envelopes = append(envelopes, env)
						}
					}
				}
			}

			if shaOut, shaErr := runner.Run(ctx, nil, "git", "-C", fs.Workspace, "rev-parse", "HEAD"); shaErr == nil {
				headSHA = strings.TrimSpace(string(shaOut))
			}
		}

		merged := web.MergeEscalationSources(host, fs.Session, fs.Project, posts, envelopes, headSHA)
		if len(merged) == 0 && strings.TrimSpace(fs.Escalation) != "" {
			merged = append(merged, web.EscalationItem{
				Key:     fmt.Sprintf("fleet:%s:%s", host, fs.Session),
				Host:    host,
				Session: fs.Session,
				Project: fs.Project,
				Agent:   fs.Session,
				Tag:     "escalate",
				Reason:  strings.TrimSpace(fs.Escalation),
				HeadSHA: headSHA,
				Time:    now,
			})
		}
		out = append(out, merged...)
	}
	return out, nil
}

// ActionDispatcherAdapter implements web.ActionDispatcher using `rex send` /
// `rex send-key` and `fleet.FleetSend`.
type ActionDispatcherAdapter struct {
	Runner  WebCommandRunner
	Timeout time.Duration
	SendFn  func(opts fleet.FleetSendOptions) error
}

func (a *ActionDispatcherAdapter) runner() WebCommandRunner {
	if a.Runner != nil {
		return a.Runner
	}
	return execWebCommandRunner{}
}

func (a *ActionDispatcherAdapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return defaultWebCommandTimeout
}

func (a *ActionDispatcherAdapter) rexBaseArgs(host string) []string {
	var args []string
	if host != "" && host != defaultGitHost {
		args = append(args, "--server", host)
	}
	args = append(args, "--timeout", a.timeout().String(), "--autostart=false")
	return args
}

// SendRexInput injects terminal input or a special control key into a Rex block.
// Special single-byte control inputs (\x0b = Ctrl-K, \x1b = Esc) and bare \r
// are dispatched directly via `rex send-key` without appending an extra Enter.
func (a *ActionDispatcherAdapter) SendRexInput(ctx context.Context, host, session, blockID, input string) error {
	if strings.TrimSpace(session) == "" {
		return errors.New("cannot dispatch rex input: missing session")
	}
	if strings.TrimSpace(blockID) == "" {
		return errors.New("cannot dispatch rex input: missing block_id")
	}
	r := a.runner()
	switch input {
	case "\x0b":
		keyArgs := append(a.rexBaseArgs(host), "send-key", "-s", session, "-b", blockID, "ctrl+k")
		if out, err := r.Run(ctx, nil, "rex", keyArgs...); err != nil {
			return fmt.Errorf("rex send-key: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	case "\x1b":
		keyArgs := append(a.rexBaseArgs(host), "send-key", "-s", session, "-b", blockID, "esc")
		if out, err := r.Run(ctx, nil, "rex", keyArgs...); err != nil {
			return fmt.Errorf("rex send-key: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	text := strings.TrimRight(input, "\r\n")
	if text != "" {
		sendArgs := append(a.rexBaseArgs(host), "send", "-s", session, "-b", blockID, "--", text)
		if out, err := r.Run(ctx, nil, "rex", sendArgs...); err != nil {
			return fmt.Errorf("rex send: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	keyArgs := append(a.rexBaseArgs(host), "send-key", "-s", session, "-b", blockID, "enter")
	if out, err := r.Run(ctx, nil, "rex", keyArgs...); err != nil {
		return fmt.Errorf("rex send-key: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SendEscalationReply resolves an escalation by posting to the orchestrator
// block (and Fleet Board when Project is set).
func (a *ActionDispatcherAdapter) SendEscalationReply(ctx context.Context, approval web.PendingApproval, req web.ResolveRequest) error {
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
		if err := sendFn(fleet.FleetSendOptions{
			Project: approval.Project,
			Host:    approval.Host,
			Session: approval.Session,
			From:    req.Actor,
			Message: msg,
			Direct:  true,
		}); err == nil {
			return nil
		}
	}

	block := strings.TrimSpace(approval.BlockID)
	if block == "" {
		block = "orchestrator"
	}
	if strings.TrimSpace(approval.Session) == "" {
		return errors.New("cannot dispatch escalation reply: missing session")
	}
	return a.SendRexInput(ctx, approval.Host, approval.Session, block, msg+"\r")
}

// FleetWorkspaceResolver implements web.SessionWorkspaceResolver using live
// fleet discovery snapshots.
type FleetWorkspaceResolver struct {
	Project  string
	Discover FleetDiscoverFunc
}

// ResolveWorkspace returns the workspace directory for (host, session), or an
// error wrapping web.ErrDocNotFound and os.ErrNotExist when not found.
func (r *FleetWorkspaceResolver) ResolveWorkspace(_ context.Context, host, session string) (string, error) {
	targetHost := strings.TrimSpace(host)
	if targetHost == "" {
		targetHost = defaultGitHost
	}
	targetSession := strings.TrimSpace(session)
	if targetSession == "" {
		return "", fmt.Errorf("%w: %w: empty session", web.ErrDocNotFound, os.ErrNotExist)
	}

	discover := r.Discover
	if discover == nil {
		discover = fleet.DiscoverFleet
	}
	report := discover(fleet.FleetOptions{Project: r.Project})
	for _, s := range report.Sessions {
		sHost := strings.TrimSpace(s.Host)
		if sHost == "" {
			sHost = defaultGitHost
		}
		if sHost != targetHost {
			continue
		}
		if s.Session == targetSession || s.RexSession() == targetSession {
			if strings.TrimSpace(s.Workspace) != "" {
				return s.Workspace, nil
			}
			break
		}
	}
	return "", fmt.Errorf("%w: %w: workspace not found for %s/%s", web.ErrDocNotFound, os.ErrNotExist, targetHost, targetSession)
}

// NewApprovalLedgerSink returns an ApprovalEngineConfig.OnResolved callback
// that appends an EventApprovalResolved record to the resolved workspace's run
// ledger when available.
func NewApprovalLedgerSink(resolver web.SessionWorkspaceResolver, fallbackWorkdir string) func(context.Context, web.PendingApproval, web.ResolveRequest) {
	return func(ctx context.Context, ap web.PendingApproval, req web.ResolveRequest) {
		workdir := strings.TrimSpace(fallbackWorkdir)
		if resolver != nil {
			if resolved, err := resolver.ResolveWorkspace(ctx, ap.Host, ap.Session); err == nil && strings.TrimSpace(resolved) != "" {
				workdir = strings.TrimSpace(resolved)
			}
		}
		if workdir == "" {
			return
		}
		ledgerDir := bsq.ResolveLedgerDir(workdir)
		if strings.TrimSpace(ledgerDir) == "" {
			return
		}
		if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
			return
		}
		store, _, err := ledger.Open(ledger.Options{
			Dir:   ledgerDir,
			Fsync: ledger.FsyncCritical,
		})
		if err != nil {
			return
		}
		defer func() { _ = store.Close() }()

		payload := ledger.ApprovalResolvedPayload{
			ApprovalID:        ap.ID,
			Channel:           ap.Channel,
			Action:            req.Action,
			Resolution:        ap.Resolution,
			ResolvedVia:       ap.ResolvedVia,
			HeadSHA:           ap.HeadSHA,
			BiometricVerified: req.BiometricVerified,
		}
		if p := ap.ResolvedPrincipal; p != nil {
			payload.OrgID = p.EffectiveOrgID()
			payload.UserID = p.UserID
			payload.Email = p.Email
			payload.Roles = append([]string(nil), p.Roles...)
			payload.Groups = append([]string(nil), p.Groups...)
		}
		rawPayload, err := json.Marshal(payload)
		if err != nil {
			return
		}
		_, _ = store.Append(ledger.Envelope{
			Type:    ledger.EventApprovalResolved,
			Session: ap.Session,
			Pane:    ap.BlockID,
			Payload: rawPayload,
		})
	}
}

// NewApprovalIPCStoreForWorkspace opens the durable ApprovalIPCStore and
// optional workspace run ledger for ApprovalEngine wiring.
func NewApprovalIPCStoreForWorkspace(workdir string, getenv func(string) string) (*policy.ApprovalIPCStore, *ledger.Store, error) {
	var ledgerStore *ledger.Store
	if strings.TrimSpace(workdir) != "" {
		ledgerDir := bsq.ResolveLedgerDir(workdir)
		if err := os.MkdirAll(ledgerDir, 0o755); err == nil {
			if ls, _, openErr := ledger.Open(ledger.Options{
				Dir:   ledgerDir,
				Fsync: ledger.FsyncCritical,
			}); openErr == nil {
				ledgerStore = ls
			}
		}
	}
	approvalsDir := policy.ResolveApprovalsDir(workdir, getenv)
	ipcStore, err := policy.NewApprovalIPCStore(approvalsDir, ledgerStore)
	if err != nil {
		if ledgerStore != nil {
			_ = ledgerStore.Close()
		}
		return nil, nil, err
	}
	return ipcStore, ledgerStore, nil
}

// NewApprovalEngineWithIPC constructs a web.ApprovalEngine wired to the
// durable ApprovalIPCStore and run ledger alongside legacy Rex/Escalation adapters.
func NewApprovalEngineWithIPC(
	cfg web.ApprovalEngineConfig,
	workdir string,
	getenv func(string) string,
	rex web.RexSource,
	esc web.EscalationSource,
	dispatcher web.ActionDispatcher,
	push web.PushSender,
	sse web.SSEBroadcaster,
) (*web.ApprovalEngine, func(), error) {
	bsq.EnsureRuntimePATH()
	ipcStore, ledgerStore, err := NewApprovalIPCStoreForWorkspace(workdir, getenv)
	if err != nil {
		return nil, nil, err
	}
	cfg.IPCStore = ipcStore
	cfg.LedgerStore = ledgerStore
	eng := web.NewApprovalEngine(cfg, rex, esc, dispatcher, push, sse)
	cleanup := func() {
		_ = ipcStore.Close()
		if ledgerStore != nil {
			_ = ledgerStore.Close()
		}
	}
	return eng, cleanup, nil
}

// WebRexEventHubOptions configures StartWebRexEventHub.
type WebRexEventHubOptions struct {
	Project    string
	Hosts      []string // optional explicit hosts; when empty, discovers local + configured remote hosts
	Runner     WebCommandRunner
	Discover   FleetDiscoverFunc
	Opener     fleet.RexEventStreamOpener
	RexBin     string
	ClientOpts fleet.RexEventClientOptions
}

// ResolveWebRexEventHosts returns "local" plus any configured or discovered
// remote Rex hosts, deduplicated with "local" first.
func ResolveWebRexEventHosts(ctx context.Context, opts WebRexEventHubOptions) []string {
	seen := map[string]struct{}{"local": {}}
	var remotes []string
	addRemote := func(raw string) {
		h := strings.TrimSpace(raw)
		if h == "" || h == "local" {
			return
		}
		if _, ok := seen[h]; ok {
			return
		}
		seen[h] = struct{}{}
		remotes = append(remotes, h)
	}

	if len(opts.Hosts) > 0 {
		for _, h := range opts.Hosts {
			addRemote(h)
		}
	} else {
		runner := opts.Runner
		if runner == nil {
			runner = execWebCommandRunner{}
		}
		probeCtx, cancel := context.WithTimeout(ctx, defaultWebCommandTimeout)
		out, err := runner.Run(probeCtx, nil, "rex", "--timeout", defaultWebCommandTimeout.String(), "--autostart=false", "hosts", "list", "--json")
		cancel()
		if err == nil {
			for _, h := range parseWebRexHostsList(out) {
				addRemote(h)
			}
		}
		if opts.Discover != nil {
			report := opts.Discover(fleet.FleetOptions{Project: opts.Project})
			for _, s := range report.Sessions {
				addRemote(s.Host)
			}
		}
	}

	sort.Strings(remotes)
	return append([]string{"local"}, remotes...)
}

func parseWebRexHostsList(data []byte) []string {
	var resp struct {
		Hosts []struct {
			Host struct {
				Label     string   `json:"label"`
				Endpoints []string `json:"endpoints"`
			} `json:"host"`
			Held bool `json:"held"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil
	}
	var out []string
	for _, entry := range resp.Hosts {
		if entry.Held {
			continue
		}
		label := strings.TrimSpace(entry.Host.Label)
		if label == "" {
			continue
		}
		hasEndpoint := false
		for _, ep := range entry.Host.Endpoints {
			if strings.TrimSpace(ep) != "" {
				hasEndpoint = true
				break
			}
		}
		if hasEndpoint {
			out = append(out, label)
		}
	}
	return out
}

// StartWebRexEventHub creates and runs a multi-host fleet.RexEventHub covering
// local and configured remote Rex hosts. The returned stop function cancels the
// hub, waits for all host goroutines and child processes to exit, and
// unsubscribes the returned event channel.
func StartWebRexEventHub(parentCtx context.Context, opts WebRexEventHubOptions) (<-chan fleet.RexEvent, func(), *fleet.RexEventHub) {
	bsq.EnsureRuntimePATH()
	hosts := ResolveWebRexEventHosts(parentCtx, opts)

	baseOpts := opts.ClientOpts
	baseOpts.All = true
	if opts.Opener != nil {
		baseOpts.Opener = opts.Opener
	}
	if strings.TrimSpace(opts.RexBin) != "" {
		baseOpts.RexBin = opts.RexBin
	}

	hub := fleet.NewRexEventHub(baseOpts)
	for _, h := range hosts {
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
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			<-done
			unsub()
		})
	}
	return ch, stop, hub
}
