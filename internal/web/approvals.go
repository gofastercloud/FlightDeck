package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

// Channel constants for PendingApproval.
const (
	ChannelIPC        = "ipc"
	ChannelRexOSC     = "rex_osc"
	ChannelEscalation = "escalation"
)

// Resolution source constants.
const (
	ResolvedViaWeb         = "web"
	ResolvedViaIPC         = "ipc"
	ResolvedViaRexTerminal = "rex_terminal"
)

// ErrConflict indicates an optimistic-locking or TOCTOU conflict when resolving
// an approval (mapped to HTTP 409 Conflict).
var ErrConflict = errors.New("approval conflict")

// ErrNotFound indicates the requested approval ID does not exist (mapped to HTTP 404).
var ErrNotFound = errors.New("approval not found")

// PushSender delivers and dismisses push notifications for pending approvals.
// It is intentionally decoupled from internal/webpush.
type PushSender interface {
	NotifyApproval(ctx context.Context, approval PendingApproval) error
	DismissApproval(ctx context.Context, approval PendingApproval) error
}

// PendingApproval represents a unified approval item from either Rex OSC 7501
// or a swarm/ledger escalation.
type PendingApproval struct {
	ID                string              `json:"id"`
	DedupKey          string              `json:"dedup_key,omitempty"`
	Channel           string              `json:"channel"` // "ipc" | "rex_osc" | "escalation"
	Host              string              `json:"host"`
	Session           string              `json:"session"`
	BlockID           string              `json:"block_id,omitempty"`
	Kind              string              `json:"kind"` // permission | question | auth | escalation
	App               string              `json:"app,omitempty"`
	StateSeq          string              `json:"state_seq"`
	Title             string              `json:"title"`
	Summary           string              `json:"summary"`
	Excerpt           string              `json:"excerpt,omitempty"`
	HeadSHA           string              `json:"head_sha,omitempty"`
	Revision          uint64              `json:"revision"`
	OpenedAt          time.Time           `json:"opened_at"`
	GraceUntil        time.Time           `json:"grace_until"`
	PushSent          bool                `json:"push_sent"`
	ResolvedAt        *time.Time          `json:"resolved_at,omitempty"`
	ResolvedVia       string              `json:"resolved_via,omitempty"` // "" | "web" | "ipc" | "rex_terminal"
	ResolvedBy        string              `json:"resolved_by,omitempty"`
	ResolvedPrincipal *Principal          `json:"resolved_principal,omitempty"`
	Resolution        string              `json:"resolution,omitempty"`
	Project           string              `json:"project,omitempty"`
	Biometric         *BiometricChallenge `json:"biometric,omitempty"`
	Action            string              `json:"action,omitempty"`
	Target            string              `json:"target,omitempty"`
	RiskClass         string              `json:"risk_class,omitempty"`
	Trigger           string              `json:"trigger,omitempty"`
	RawContext        string              `json:"raw_context,omitempty"`
}

// ApprovalID returns the deterministic 16-hex-character identifier for an approval.
func ApprovalID(host, session, blockID, kind, stateSeq string) string {
	raw := host + "\x00" + session + "\x00" + blockID + "\x00" + kind + "\x00" + stateSeq
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// RexBlockedItem describes a live Rex OSC 7501 blocked block.
type RexBlockedItem struct {
	Host       string
	Session    string
	BlockID    string
	BlockLabel string
	Kind       string // permission | question | auth
	App        string // e.g. agy | claude
	StateSeq   string
	Title      string
	Summary    string
	HeadSHA    string
}

// RexSource provides live Rex OSC 7501 blocked state, terminal captures, and
// current git HEAD SHA for TOCTOU verification.
type RexSource interface {
	ListBlocked(ctx context.Context) ([]RexBlockedItem, error)
	CaptureBlock(ctx context.Context, host, session, blockID string, lines int) (string, error)
	CurrentHeadSHA(ctx context.Context, host, session string) (string, error)
}

// EscalationItem represents an active escalation discovered from swarm board
// posts or run ledger records.
type EscalationItem struct {
	Key     string // deduplication key across board & ledger
	Host    string
	Session string
	Project string
	BlockID string
	Seq     string
	Agent   string
	Tag     string
	Reason  string
	HeadSHA string
	Time    time.Time
}

// EscalationSource provides active escalations from swarm boards and run ledgers.
type EscalationSource interface {
	ListEscalations(ctx context.Context) ([]EscalationItem, error)
}

// ResolveRequest describes a user's resolution action for a pending approval.
type ResolveRequest struct {
	Action            string             `json:"action"` // approve | deny | choice | text
	Choice            string             `json:"choice,omitempty"`
	Text              string             `json:"text,omitempty"`
	ExpectedHeadSHA   string             `json:"expected_head_sha,omitempty"`
	Actor             string             `json:"actor,omitempty"`
	WebAuthn          *WebAuthnAssertion `json:"webauthn,omitempty"`
	Approver          *Principal         `json:"-"`
	BiometricVerified bool               `json:"-"`
}

// ActionDispatcher sends the resolution response to the underlying target.
type ActionDispatcher interface {
	SendRexInput(ctx context.Context, host, session, blockID, input string) error
	SendEscalationReply(ctx context.Context, approval PendingApproval, req ResolveRequest) error
}

// ApprovalEngineConfig configures the ApprovalEngine.
type ApprovalEngineConfig struct {
	ApprovalGrace time.Duration
	CaptureLines  int
	Now           func() time.Time
	OnResolved    func(ctx context.Context, approval PendingApproval, req ResolveRequest)
	IPCStore      *policy.ApprovalIPCStore
	LedgerStore   *ledger.Store
}

// ApprovalEngine manages durable IPC/ledger approvals (primary) and legacy Rex
// OSC 7501 / Escalation sources (optional fallback), enforces the anti-flap
// grace window, redacts secrets, tracks a monotonic Revision, and performs
// optimistic-locking resolution.
type ApprovalEngine struct {
	cfg        ApprovalEngineConfig
	rex        RexSource
	esc        EscalationSource
	dispatcher ActionDispatcher
	push       PushSender
	sse        SSEBroadcaster

	mu        sync.RWMutex
	revision  uint64
	approvals map[string]*PendingApproval
	// escKeys maps EscalationItem.Key -> approval ID for deduplication.
	escKeys       map[string]string
	pushedDedup   map[string]bool
	resolvedDedup map[string]bool
}

// NewApprovalEngine constructs an ApprovalEngine with injected dependencies.
func NewApprovalEngine(
	cfg ApprovalEngineConfig, rex RexSource, esc EscalationSource, dispatcher ActionDispatcher, push PushSender, sse SSEBroadcaster,
) *ApprovalEngine {
	cfg.ApprovalGrace = orDefault(cfg.ApprovalGrace, 1500*time.Millisecond)
	cfg.CaptureLines = orDefault(cfg.CaptureLines, 25)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ApprovalEngine{
		cfg: cfg, rex: rex, esc: esc, dispatcher: dispatcher, push: push, sse: sse,
		approvals: make(map[string]*PendingApproval), escKeys: make(map[string]string),
		pushedDedup: make(map[string]bool), resolvedDedup: make(map[string]bool),
	}
}

// Revision returns the current monotonic state revision of the engine.
func (e *ApprovalEngine) Revision() uint64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.revision
}

// Snapshot returns all tracked approvals and the current monotonic revision
// captured atomically under a single read lock.
func (e *ApprovalEngine) Snapshot() ([]PendingApproval, uint64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.sortedListLocked(), e.revision
}

// List returns all tracked approvals sorted with open items first, then newest.
func (e *ApprovalEngine) List() []PendingApproval {
	out, _ := e.Snapshot()
	return out
}

func (e *ApprovalEngine) sortedListLocked() []PendingApproval {
	out := make([]PendingApproval, 0, len(e.approvals))
	for _, a := range e.approvals {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].ResolvedAt == nil) != (out[j].ResolvedAt == nil) {
			return out[i].ResolvedAt == nil
		}
		return out[i].OpenedAt.After(out[j].OpenedAt)
	})
	return out
}

// OpenDirect idempotently opens a durable approval via IPCStore (if configured)
// and immediately ingests it into the engine, incrementing Revision and
// broadcasting approval.opened.
func (e *ApprovalEngine) OpenDirect(ctx context.Context, req policy.ApprovalIPCRequest) (PendingApproval, bool, error) {
	now := e.cfg.Now()
	var ap PendingApproval
	if e.cfg.IPCStore != nil {
		rec, created, err := e.cfg.IPCStore.OpenApproval(req)
		if err != nil {
			return PendingApproval{}, false, err
		}
		ap = pendingFromIPCRecord(rec, e.cfg.CaptureLines)
		if !created && rec.ResolvedAt != nil {
			e.mu.Lock()
			e.markResolvedDedupLocked(ap)
			e.mu.Unlock()
			return ap, false, nil
		}
	} else {
		dk := policy.BuildDedupKey(req)
		id := firstNonEmpty(strings.TrimSpace(req.ID), policy.DeterministicApprovalID(dk))
		ap = PendingApproval{
			ID: id, DedupKey: dk, Channel: ChannelIPC, Host: req.Host, Session: req.Session, BlockID: req.Pane,
			Kind: normaliseApprovalKind(req.Kind, true), StateSeq: id, Title: req.Title,
			Summary: RedactSecrets(StripANSI(req.Summary)), Excerpt: SanitiseExcerpt(req.Excerpt, e.cfg.CaptureLines),
			HeadSHA: req.HeadSHA, OpenedAt: now, GraceUntil: now, Project: req.Project,
		}
	}

	var opened, pushNotify []PendingApproval
	e.mu.Lock()
	if existing, exists := e.approvals[ap.ID]; exists {
		out := *existing
		e.mu.Unlock()
		return out, false, nil
	}
	if !e.ingestOpenedLocked(&ap, &opened) {
		e.mu.Unlock()
		return ap, false, nil
	}
	if e.notifyPushIfReadyLocked(&ap, now) {
		pushNotify = append(pushNotify, ap)
	}
	e.mu.Unlock()

	e.emitEvents(ctx, opened, nil, nil, pushNotify)
	return ap, true, nil
}

// Get returns a single approval by ID.
func (e *ApprovalEngine) Get(id string) (PendingApproval, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	a, ok := e.approvals[id]
	if !ok {
		return PendingApproval{}, false
	}
	return *a, true
}

// Poll executes one dual-channel poll cycle:
//  1. Fetches live Rex OSC 7501 blocked items and opens/auto-dismisses approvals.
//  2. Fetches live Escalations and opens/auto-dismisses approvals.
//  3. Dispatches delayed push notifications for open approvals past ApprovalGrace.
func (e *ApprovalEngine) Poll(ctx context.Context) error {
	now := e.cfg.Now()
	var openedEvents, resolvedEvents, pushDismiss, pushNotify []PendingApproval

	// Channel 0 (Primary): Durable Approval IPC store.
	if e.cfg.IPCStore != nil {
		ipcItems, err := e.cfg.IPCStore.ListPending()
		if err != nil {
			return fmt.Errorf("poll approval ipc: %w", err)
		}
		liveIPCIDs := make(map[string]struct{}, len(ipcItems))
		e.mu.Lock()
		for _, rec := range ipcItems {
			liveIPCIDs[rec.ID] = struct{}{}
			ap := pendingFromIPCRecord(rec, e.cfg.CaptureLines)
			e.ingestOpenedLocked(&ap, &openedEvents)
		}
		var missingIDs []string
		for _, ap := range e.approvals {
			if ap.Channel == ChannelIPC && ap.ResolvedAt == nil {
				if _, stillLive := liveIPCIDs[ap.ID]; !stillLive {
					missingIDs = append(missingIDs, ap.ID)
				}
			}
		}
		e.mu.Unlock()
		for _, id := range missingIDs {
			rec, found, _ := e.cfg.IPCStore.GetRecord(id)
			e.mu.Lock()
			if ap, ok := e.approvals[id]; ok && ap.ResolvedAt == nil {
				t, via, by, res := now, ResolvedViaIPC, "", "cleared"
				if found && rec.ResolvedAt != nil {
					t, via, by, res = *rec.ResolvedAt, firstNonEmpty(rec.ResolvedVia, via), rec.Actor, firstNonEmpty(rec.Decision, res)
				}
				e.resolveLocked(ap, t, via, by, res, nil, &resolvedEvents, &pushDismiss)
			}
			e.mu.Unlock()
		}
	}

	// Channel 1 (Legacy fallback): Rex OSC 7501.
	if e.rex != nil {
		items, err := e.rex.ListBlocked(ctx)
		if err != nil {
			return fmt.Errorf("poll rex blocked: %w", err)
		}
		liveRexIDs := make(map[string]struct{}, len(items))
		for _, item := range items {
			if isExcludedRexOSCItem(item) {
				continue
			}
			kind := normaliseApprovalKind(item.Kind, false)
			id := ApprovalID(item.Host, item.Session, item.BlockID, kind, item.StateSeq)
			liveRexIDs[id] = struct{}{}

			e.mu.RLock()
			_, exists := e.approvals[id]
			skip := exists || e.resolvedDedup[id] || e.hasActiveIPCForBlockLocked(item.Session, item.BlockID)
			e.mu.RUnlock()
			if skip {
				continue
			}
			if e.cfg.IPCStore != nil {
				if rec, found, _ := e.cfg.IPCStore.GetRecord(id); found && rec.ResolvedAt != nil {
					e.mu.Lock()
					e.resolvedDedup[id] = true
					e.mu.Unlock()
					continue
				}
			}

			rawCapture, _ := e.rex.CaptureBlock(ctx, item.Host, item.Session, item.BlockID, e.cfg.CaptureLines)
			ap := PendingApproval{
				ID: id, Channel: ChannelRexOSC, Host: item.Host, Session: item.Session, BlockID: item.BlockID,
				Kind: kind, App: strings.TrimSpace(item.App), StateSeq: item.StateSeq,
				Title: item.Title, Summary: item.Summary, Excerpt: SanitiseExcerpt(rawCapture, e.cfg.CaptureLines),
				HeadSHA:  e.resolveRexHeadSHA(ctx, item.Host, item.Session, item.HeadSHA),
				OpenedAt: now, GraceUntil: now.Add(e.cfg.ApprovalGrace),
			}
			e.mu.Lock()
			e.ingestOpenedLocked(&ap, &openedEvents)
			e.mu.Unlock()
		}
		e.mu.Lock()
		e.dismissMissingLocked(ChannelRexOSC, liveRexIDs, now, ResolvedViaRexTerminal, "dismissed_in_terminal", &resolvedEvents, &pushDismiss)
		e.mu.Unlock()
	}

	var items []EscalationItem
	if e.esc != nil {
		var err error
		if items, err = e.esc.ListEscalations(ctx); err != nil {
			return fmt.Errorf("poll escalations: %w", err)
		}
		liveEscIDs := make(map[string]struct{}, len(items))
		e.mu.Lock()
		for _, item := range items {
			id, seq := e.escalationIDLocked(item)
			liveEscIDs[id] = struct{}{}
			if _, exists := e.approvals[id]; exists {
				continue
			}
			openedAt := now
			if !item.Time.IsZero() && item.Time.Before(now) {
				openedAt = item.Time
			}
			title := "Escalation"
			if strings.TrimSpace(item.Agent) != "" {
				title = "Escalation from " + item.Agent
			}
			ap := PendingApproval{
				ID: id, Channel: ChannelEscalation, Host: item.Host, Session: item.Session, BlockID: item.BlockID,
				Kind: "escalation", StateSeq: seq, Title: title,
				Summary: RedactSecrets(StripANSI(item.Reason)), HeadSHA: item.HeadSHA,
				OpenedAt: openedAt, GraceUntil: openedAt.Add(e.cfg.ApprovalGrace), Project: item.Project,
			}
			if e.ingestOpenedLocked(&ap, &openedEvents) && item.Key != "" {
				e.escKeys[item.Key] = id
			}
		}
		e.dismissMissingLocked(ChannelEscalation, liveEscIDs, now, ResolvedViaRexTerminal, "cleared", &resolvedEvents, &pushDismiss)
		e.mu.Unlock()
	}

	// Idempotent anti-flap grace check: send push at most once per DedupKey / ID.
	e.mu.Lock()
	for _, ap := range e.approvals {
		if ap.ResolvedAt == nil && e.notifyPushIfReadyLocked(ap, now) {
			pushNotify = append(pushNotify, *ap)
		}
	}
	e.mu.Unlock()

	e.emitEvents(ctx, openedEvents, resolvedEvents, pushDismiss, pushNotify)
	return nil
}

func (e *ApprovalEngine) dismissMissingLocked(channel string, liveIDs map[string]struct{}, now time.Time, via, resolution string, resolvedEvents, pushDismiss *[]PendingApproval) {
	for _, ap := range e.approvals {
		if ap.Channel != channel || ap.ResolvedAt != nil {
			continue
		}
		if _, stillLive := liveIDs[ap.ID]; !stillLive {
			e.resolveLocked(ap, now, via, "", resolution, nil, resolvedEvents, pushDismiss)
		}
	}
}

// Resolve applies an optimistic-locking resolution to the specified approval.
func (e *ApprovalEngine) Resolve(ctx context.Context, id string, req ResolveRequest) (PendingApproval, error) {
	e.mu.RLock()
	existing, ok := e.approvals[id]
	if !ok {
		e.mu.RUnlock()
		return PendingApproval{}, ErrNotFound
	}
	snapshot := *existing
	e.mu.RUnlock()

	if snapshot.ResolvedAt != nil {
		return PendingApproval{}, fmt.Errorf("%w: approval %s already resolved via %s", ErrConflict, id, snapshot.ResolvedVia)
	}

	actor := firstNonEmpty(strings.TrimSpace(req.Actor), "web")
	if err := e.verifyResolveLive(ctx, id, snapshot, req, actor); err != nil {
		return PendingApproval{}, err
	}
	if err := e.dispatchResolveAction(ctx, snapshot, req); err != nil {
		return PendingApproval{}, err
	}

	now := e.cfg.Now()
	var resolvedEvents, pushDismiss []PendingApproval
	e.mu.Lock()
	ap, ok := e.approvals[id]
	if !ok {
		e.mu.Unlock()
		return PendingApproval{}, ErrNotFound
	}
	if ap.ResolvedAt != nil {
		e.mu.Unlock()
		return PendingApproval{}, fmt.Errorf("%w: approval %s concurrently resolved", ErrConflict, id)
	}
	e.resolveLocked(ap, now, ResolvedViaWeb, actor, summariseResolution(req), req.Approver, &resolvedEvents, &pushDismiss)
	out := *ap
	e.mu.Unlock()

	e.emitEvents(ctx, nil, resolvedEvents, pushDismiss, nil)
	if e.cfg.OnResolved != nil {
		e.cfg.OnResolved(ctx, out, req)
	}
	return out, nil
}

func (e *ApprovalEngine) verifyResolveLive(ctx context.Context, id string, snapshot PendingApproval, req ResolveRequest, actor string) error {
	if snapshot.Channel != ChannelRexOSC && req.ExpectedHeadSHA != "" && snapshot.HeadSHA != "" && req.ExpectedHeadSHA != snapshot.HeadSHA {
		return fmt.Errorf("%w: expected_head_sha %s does not match pinned %s", ErrConflict, req.ExpectedHeadSHA, snapshot.HeadSHA)
	}
	switch {
	case snapshot.Channel == ChannelIPC:
		if e.cfg.IPCStore != nil {
			ipcRes, err := e.cfg.IPCStore.ResolveApprovalWithDetails(id, req.Action, actor, req.Text, policy.ResolveDetails{
				Choice: req.Choice, Text: req.Text, ResolvedVia: ResolvedViaWeb, BiometricVerified: req.BiometricVerified,
			})
			if err != nil {
				if errors.Is(err, policy.ErrApprovalIPCNotFound) {
					e.dismissStaleApproval(ctx, id, "cleared")
					return fmt.Errorf("%w: approval %s is no longer pending", ErrConflict, id)
				}
				return err
			}
			if ipcRes.AlreadyResolved || ipcRes.Stale {
				e.dismissStaleApproval(ctx, id, "already_resolved")
				return fmt.Errorf("%w: approval %s already resolved via %s", ErrConflict, id, ipcRes.ResolvedVia)
			}
		}
		return nil
	case snapshot.Channel == ChannelRexOSC && e.rex != nil:
		liveItems, err := e.rex.ListBlocked(ctx)
		if err != nil {
			return fmt.Errorf("verify live rex state: %w", err)
		}
		var matched *RexBlockedItem
		for i := range liveItems {
			if it := &liveItems[i]; it.Host == snapshot.Host && it.Session == snapshot.Session && it.BlockID == snapshot.BlockID {
				matched = it
				break
			}
		}
		if matched == nil {
			e.dismissStaleApproval(ctx, id, "dismissed_in_terminal")
			return fmt.Errorf("%w: rex block %s is no longer blocked", ErrConflict, snapshot.BlockID)
		}
		if matched.StateSeq != snapshot.StateSeq {
			return fmt.Errorf("%w: state_seq moved from %q to %q", ErrConflict, snapshot.StateSeq, matched.StateSeq)
		}
		liveSHA := e.resolveRexHeadSHA(ctx, snapshot.Host, snapshot.Session, matched.HeadSHA)
		if snapshot.HeadSHA != "" && liveSHA != "" && liveSHA != snapshot.HeadSHA {
			return fmt.Errorf("%w: head_sha changed from %s to %s", ErrConflict, snapshot.HeadSHA, liveSHA)
		}
		if req.ExpectedHeadSHA != "" && liveSHA != "" && req.ExpectedHeadSHA != liveSHA {
			return fmt.Errorf("%w: expected_head_sha %s does not match live %s", ErrConflict, req.ExpectedHeadSHA, liveSHA)
		}
		return nil
	case snapshot.Channel == ChannelEscalation && e.esc != nil:
		liveEscs, err := e.esc.ListEscalations(ctx)
		if err != nil {
			return fmt.Errorf("verify live escalation state: %w", err)
		}
		stillLive := false
		e.mu.RLock()
		for _, item := range liveEscs {
			if candID, _ := e.escalationIDLocked(item); candID == id {
				stillLive = true
				break
			}
		}
		e.mu.RUnlock()
		if !stillLive {
			e.dismissStaleApproval(ctx, id, "cleared")
			return fmt.Errorf("%w: escalation %s is already cleared", ErrConflict, id)
		}
	}
	return nil
}

func (e *ApprovalEngine) dispatchResolveAction(ctx context.Context, snapshot PendingApproval, req ResolveRequest) error {
	if e.dispatcher == nil {
		return nil
	}
	switch snapshot.Channel {
	case ChannelRexOSC:
		input, err := formatRexResolutionInput(snapshot, req)
		if err != nil {
			return err
		}
		return e.dispatcher.SendRexInput(ctx, snapshot.Host, snapshot.Session, snapshot.BlockID, input)
	case ChannelEscalation:
		return e.dispatcher.SendEscalationReply(ctx, snapshot, req)
	default:
		return nil
	}
}

func (e *ApprovalEngine) dismissStaleApproval(ctx context.Context, id, resolution string) {
	now := e.cfg.Now()
	var resolvedEvents, pushDismiss []PendingApproval
	e.mu.Lock()
	if ap, ok := e.approvals[id]; ok && ap.ResolvedAt == nil {
		e.resolveLocked(ap, now, ResolvedViaRexTerminal, "", resolution, nil, &resolvedEvents, &pushDismiss)
	}
	e.mu.Unlock()
	e.emitEvents(ctx, nil, resolvedEvents, pushDismiss, nil)
}

func formatRexResolutionInput(ap PendingApproval, req ResolveRequest) (string, error) {
	interactive := ap.Kind == "permission" && !yesNoPromptRe.MatchString(ap.Excerpt)
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "approve", "yes", "y":
		if interactive {
			if isAgyApproval(ap) {
				// agy interactive permission menus confirm via Ctrl-K rather than y+Enter.
				return "\x0b", nil
			}
			if isClaudeApproval(ap) {
				// Claude Code interactive permission menus highlight option 1 by default; Enter confirms.
				return "\r", nil
			}
		}
		return "y\r", nil
	case "deny", "no", "n":
		if interactive && (isAgyApproval(ap) || isClaudeApproval(ap)) {
			// Esc cancels interactive permission menus without risking accidental option-1 confirmation.
			return "\x1b", nil
		}
		return "n\r", nil
	case "choice":
		if strings.TrimSpace(req.Choice) == "" {
			return "", errors.New("choice action requires non-empty choice")
		}
		return strings.TrimSpace(req.Choice) + "\r", nil
	case "text":
		if req.Text == "" {
			return "", errors.New("text action requires non-empty text")
		}
		return req.Text + "\r", nil
	default:
		return "", fmt.Errorf("unsupported resolve action %q", req.Action)
	}
}

var yesNoPromptRe = regexp.MustCompile(`(?i)[\[(]y/n[\])]`)

func isAgyApproval(ap PendingApproval) bool {
	app := strings.ToLower(strings.TrimSpace(ap.App))
	lower := strings.ToLower(ap.Excerpt)
	return app == "agy" || app == "antigravity" ||
		strings.Contains(lower, "ctrl+k") || strings.Contains(lower, "ctrl-k") || strings.Contains(lower, "^k")
}

func isClaudeApproval(ap PendingApproval) bool {
	return strings.EqualFold(strings.TrimSpace(ap.App), "claude") ||
		strings.Contains(ap.Excerpt, "❯ 1.") ||
		strings.Contains(ap.Excerpt, "Do you want to proceed?") ||
		strings.Contains(ap.Excerpt, "Yes, and don't ask again")
}

func summariseResolution(req ResolveRequest) string {
	switch act := strings.ToLower(strings.TrimSpace(req.Action)); act {
	case "choice":
		return "choice:" + strings.TrimSpace(req.Choice)
	case "text":
		return "text"
	default:
		return act
	}
}

// MergeEscalationSources combines swarm board escalations (via dash.DetectActiveEscalation)
// and run ledger ESCALATION_OPENED records, deduplicating cleanly.
func MergeEscalationSources(
	host, session, project string,
	posts []dash.BoardPost,
	ledgerEnvelopes []ledger.Envelope,
	headSHA string,
) []EscalationItem {
	var items []EscalationItem
	seenReasons := make(map[string]struct{})

	if alert := dash.DetectActiveEscalation(posts); alert != nil {
		seenReasons[strings.ToLower(strings.TrimSpace(alert.Reason))] = struct{}{}
		items = append(items, EscalationItem{
			Key:  fmt.Sprintf("board:%s:%s:%d", host, session, alert.Seq),
			Host: host, Session: session, Project: project, Seq: fmt.Sprintf("board-%d", alert.Seq),
			Agent: alert.Agent, Tag: alert.Tag, Reason: alert.Reason, HeadSHA: headSHA, Time: alert.Time,
		})
	}

	for _, env := range ledgerEnvelopes {
		if env.Type != ledger.EventEscalationOpened {
			continue
		}
		var info ledger.EscalationInfo
		if len(env.Payload) > 0 {
			_ = json.Unmarshal(env.Payload, &info)
		}
		if reasonKey := strings.ToLower(strings.TrimSpace(info.Reason)); reasonKey != "" {
			if _, dup := seenReasons[reasonKey]; dup {
				continue
			}
			seenReasons[reasonKey] = struct{}{}
		}
		items = append(items, EscalationItem{
			Key:  fmt.Sprintf("ledger:%s:%s:%s", host, session, firstNonEmpty(info.ID, fmt.Sprintf("%d", env.Seq))),
			Host: host, Session: session, Project: project, BlockID: info.Pane,
			Seq: fmt.Sprintf("ledger-%d", env.Seq), Agent: info.Pane, Tag: "escalate",
			Reason: info.Reason, HeadSHA: headSHA, Time: env.TS,
		})
	}

	return items
}

func (e *ApprovalEngine) isResolvedDedupLocked(id, dedupKey string) bool {
	return e.resolvedDedup[id] || (dedupKey != "" && e.resolvedDedup[dedupKey])
}

func (e *ApprovalEngine) ingestOpenedLocked(ap *PendingApproval, openedEvents *[]PendingApproval) bool {
	if _, exists := e.approvals[ap.ID]; exists || e.isResolvedDedupLocked(ap.ID, ap.DedupKey) {
		return false
	}
	PopulateApprovalIntent(ap)
	e.revision++
	ap.Revision = e.revision
	e.approvals[ap.ID] = ap
	*openedEvents = append(*openedEvents, *ap)
	return true
}

func (e *ApprovalEngine) resolveLocked(ap *PendingApproval, at time.Time, via, by, resolution string, principal *Principal, resolvedEvents, pushDismiss *[]PendingApproval) {
	ap.ResolvedAt = &at
	ap.ResolvedVia = via
	ap.ResolvedBy = by
	if principal != nil {
		pCopy := *principal
		ap.ResolvedPrincipal = &pCopy
	}
	ap.Resolution = resolution
	e.revision++
	ap.Revision = e.revision
	e.markResolvedDedupLocked(*ap)
	*resolvedEvents = append(*resolvedEvents, *ap)
	if ap.PushSent {
		*pushDismiss = append(*pushDismiss, *ap)
	}
}

func (e *ApprovalEngine) notifyPushIfReadyLocked(ap *PendingApproval, now time.Time) bool {
	dk := approvalDedupKey(*ap)
	if e.pushedDedup[dk] || now.Before(ap.GraceUntil) {
		return false
	}
	ap.PushSent = true
	e.pushedDedup[dk] = true
	return true
}

func (e *ApprovalEngine) escalationIDLocked(item EscalationItem) (string, string) {
	seq := firstNonEmpty(item.Seq, item.Key)
	id := ApprovalID(item.Host, item.Session, item.BlockID, "escalation", seq)
	if mappedID, ok := e.escKeys[item.Key]; ok && item.Key != "" {
		id = mappedID
	}
	return id, seq
}

func (e *ApprovalEngine) resolveRexHeadSHA(ctx context.Context, host, session, candidate string) string {
	if candidate != "" || e.rex == nil {
		return candidate
	}
	sha, _ := e.rex.CurrentHeadSHA(ctx, host, session)
	return sha
}

func (e *ApprovalEngine) emitEvents(ctx context.Context, opened, resolved, pushDismiss, pushNotify []PendingApproval) {
	if e.sse != nil {
		for _, ap := range opened {
			e.sse.Broadcast(SSEEvent{Type: EventApprovalOpened, Data: ap})
		}
		for _, ap := range resolved {
			e.sse.Broadcast(SSEEvent{Type: EventApprovalResolved, Data: ap})
		}
	}
	if e.push != nil {
		for _, ap := range pushDismiss {
			_ = e.push.DismissApproval(ctx, ap)
		}
		for _, ap := range pushNotify {
			_ = e.push.NotifyApproval(ctx, ap)
		}
	}
}

// ANSI CSI and OSC stripping regexes.
var (
	ansiCSIRegex = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCRegex = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiEscRegex = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// StripANSI removes ANSI CSI, OSC, and single-character escape sequences.
func StripANSI(s string) string {
	s = ansiOSCRegex.ReplaceAllString(s, "")
	s = ansiCSIRegex.ReplaceAllString(s, "")
	s = ansiEscRegex.ReplaceAllString(s, "")
	return s
}

// Secret redaction patterns.
// ANSI CSI and OSC stripping regexes.
var (
	pemBlockRegex     = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	bearerRegex       = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9\-._~+/]+=*`)
	tokenPrefixRegex  = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{12,}|\bsk-[A-Za-z0-9\-_]{12,}|\bAIza[0-9A-Za-z\-_]{20,}|\bAKIA[0-9A-Z]{16}\b`)
	secretAssignRegex = regexp.MustCompile(`(?i)\b(password|token|secret|api_key|apikey|access_key)\s*([:=])\s*("[^"]*"|'[^']*'|[^\s,;]+)`)
)

// RedactSecrets masks Bearer tokens, well-known API/GitHub/AWS keys,
// password/token/secret/api_key assignments, and PEM private key blocks.
func RedactSecrets(s string) string {
	s = pemBlockRegex.ReplaceAllString(s, "[REDACTED_PEM_KEY]")
	s = bearerRegex.ReplaceAllString(s, "Bearer [REDACTED]")
	s = tokenPrefixRegex.ReplaceAllString(s, "[REDACTED_TOKEN]")
	s = secretAssignRegex.ReplaceAllString(s, "$1$2[REDACTED]")
	return s
}

// SanitiseExcerpt strips ANSI sequences, redacts secrets, and keeps at most
// maxLines trailing lines.
func SanitiseExcerpt(raw string, maxLines int) string {
	maxLines = orDefault(maxLines, 25)
	cleaned := strings.TrimRight(strings.ReplaceAll(RedactSecrets(StripANSI(raw)), "\r\n", "\n"), "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func (e *ApprovalEngine) markResolvedDedupLocked(ap PendingApproval) {
	e.resolvedDedup[ap.ID] = true
	if ap.DedupKey != "" {
		e.resolvedDedup[ap.DedupKey] = true
	}
}

func (e *ApprovalEngine) hasActiveIPCForBlockLocked(session, blockID string) bool {
	if strings.TrimSpace(session) == "" || strings.TrimSpace(blockID) == "" {
		return false
	}
	for _, ap := range e.approvals {
		if ap.Channel == ChannelIPC && ap.ResolvedAt == nil && ap.Session == session && ap.BlockID == blockID {
			return true
		}
	}
	return false
}

func approvalDedupKey(ap PendingApproval) string {
	return firstNonEmpty(strings.TrimSpace(ap.DedupKey), ap.ID)
}

func normaliseApprovalKind(kind string, allowEscalation bool) string {
	switch k := strings.ToLower(strings.TrimSpace(kind)); k {
	case "permission", "question", "auth":
		return k
	case "escalation":
		if allowEscalation {
			return k
		}
	}
	return "permission"
}

func isExcludedRexOSCApp(app string) bool {
	switch strings.ToLower(strings.TrimSpace(app)) {
	case "flightdeck-tests", "bsq-tests", "dash", "prs", "issues", "fleet":
		return true
	default:
		return false
	}
}

func isExcludedRexOSCBlock(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "tests", "dash", "agents", "prs", "issues", "fleet":
		return true
	default:
		return false
	}
}

func isTestAlertRexOSC(title, summary string) bool {
	upSummary := strings.ToUpper(strings.TrimSpace(summary))
	upTitle := strings.ToUpper(strings.TrimSpace(title))
	if strings.HasPrefix(upSummary, "TIMEOUT") || strings.HasPrefix(upSummary, "FAIL") || strings.Contains(upSummary, "--- FAIL:") {
		return true
	}
	if strings.HasPrefix(upTitle, "AT=") && (strings.Contains(upSummary, "TIMEOUT") || strings.Contains(upSummary, "FAIL")) {
		return true
	}
	return false
}

func isExcludedRexOSCItem(item RexBlockedItem) bool {
	return isExcludedRexOSCApp(item.App) ||
		isExcludedRexOSCBlock(item.BlockLabel) ||
		isExcludedRexOSCBlock(item.BlockID) ||
		isTestAlertRexOSC(item.Title, item.Summary)
}

func pendingFromIPCRecord(rec policy.ApprovalIPCRecord, captureLines int) PendingApproval {
	ap := PendingApproval{
		ID: rec.ID, DedupKey: rec.DedupKey, Channel: ChannelIPC, Host: rec.Host, Session: rec.Session,
		BlockID: rec.Pane, Kind: normaliseApprovalKind(rec.Kind, true), StateSeq: rec.ID, Title: rec.Title,
		Summary: RedactSecrets(StripANSI(rec.Summary)), Excerpt: SanitiseExcerpt(rec.Excerpt, captureLines),
		HeadSHA: rec.HeadSHA, OpenedAt: rec.OpenedAt, GraceUntil: rec.OpenedAt,
		ResolvedAt: rec.ResolvedAt, ResolvedVia: rec.ResolvedVia, ResolvedBy: rec.Actor,
		Resolution: rec.Decision, Project: rec.Project,
	}
	PopulateApprovalIntent(&ap)
	return ap
}

// handleListApprovals serves GET /api/v1/approvals.
func (s *Server) handleListApprovals(w http.ResponseWriter, _ *http.Request) {
	items, rev := s.approvals.Snapshot()
	s.enrichApprovalsForClient(items)
	writeJSON(w, http.StatusOK, map[string]any{"approvals": items, "count": len(items), "revision": rev})
}

func (s *Server) enrichApprovalsForClient(items []PendingApproval) {
	if s.webauthn == nil {
		return
	}
	for i := range items {
		if items[i].ResolvedAt == nil && s.webauthn.RequiresBiometric(items[i].Kind, "approve") {
			if ch, err := s.webauthn.IssueStepUpChallenge(items[i].ID, "approve", items[i].HeadSHA); err == nil {
				items[i].Biometric = &ch
			}
		}
	}
}

// handleResolveApproval serves POST /api/v1/approvals/{id}/resolve.
func (s *Server) handleResolveApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "missing approval id")
		return
	}
	var req ResolveRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if p, ok := PrincipalFromContext(r.Context()); ok {
		req.Approver = &p
		req.Actor = firstNonEmpty(req.Actor, p.UserID)
	} else if req.Actor == "" {
		if ident, ok := IdentityFromContext(r.Context()); ok {
			req.Actor = ident.Login
		}
	}
	req.BiometricVerified = false
	if s.webauthn != nil {
		if ap, ok := s.approvals.Get(id); ok && ap.ResolvedAt == nil && s.webauthn.RequiresBiometric(ap.Kind, req.Action) {
			if err := s.webauthn.VerifyAssertion(ap.ID, req.Action, ap.HeadSHA, req.WebAuthn); err != nil {
				writeErrorJSON(w, http.StatusUnauthorized, err.Error())
				return
			}
			req.BiometricVerified = true
		}
	}

	resolved, err := s.approvals.Resolve(r.Context(), id, req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, ErrConflict) {
			status = http.StatusConflict
		}
		writeErrorJSON(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resolved)
}
