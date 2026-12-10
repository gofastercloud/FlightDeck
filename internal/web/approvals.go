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
)

// Channel constants for PendingApproval.
const (
	ChannelRexOSC     = "rex_osc"
	ChannelEscalation = "escalation"
)

// Resolution source constants.
const (
	ResolvedViaWeb         = "web"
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
	ID          string     `json:"id"`
	Channel     string     `json:"channel"` // "rex_osc" | "escalation"
	Host        string     `json:"host"`
	Session     string     `json:"session"`
	BlockID     string     `json:"block_id,omitempty"`
	Kind        string     `json:"kind"` // permission | question | auth | escalation
	App         string     `json:"app,omitempty"`
	StateSeq    string     `json:"state_seq"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Excerpt     string     `json:"excerpt,omitempty"`
	HeadSHA     string     `json:"head_sha,omitempty"`
	OpenedAt    time.Time  `json:"opened_at"`
	GraceUntil  time.Time  `json:"grace_until"`
	PushSent    bool       `json:"push_sent"`
	ResolvedAt        *time.Time          `json:"resolved_at,omitempty"`
	ResolvedVia       string              `json:"resolved_via,omitempty"` // "" | "web" | "rex_terminal"
	ResolvedBy        string              `json:"resolved_by,omitempty"`
	ResolvedPrincipal *Principal          `json:"resolved_principal,omitempty"`
	Resolution        string              `json:"resolution,omitempty"`
	Project     string              `json:"project,omitempty"`
	Biometric   *BiometricChallenge `json:"biometric,omitempty"`
}

// ApprovalID returns the deterministic 16-hex-character identifier for an approval.
func ApprovalID(host, session, blockID, kind, stateSeq string) string {
	raw := host + "\x00" + session + "\x00" + blockID + "\x00" + kind + "\x00" + stateSeq
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// RexBlockedItem describes a live Rex OSC 7501 blocked block.
type RexBlockedItem struct {
	Host     string
	Session  string
	BlockID  string
	Kind     string // permission | question | auth
	App      string // e.g. agy | claude
	StateSeq string
	Title    string
	Summary  string
	HeadSHA  string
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
	Action          string `json:"action"` // approve | deny | choice | text
	Choice          string `json:"choice,omitempty"`
	Text            string `json:"text,omitempty"`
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
}

// ApprovalEngine polls Rex OSC 7501 and Escalation sources, enforces the
// anti-flap grace window, redacts secrets, and performs optimistic-locking
// resolution.
type ApprovalEngine struct {
	cfg        ApprovalEngineConfig
	rex        RexSource
	esc        EscalationSource
	dispatcher ActionDispatcher
	push       PushSender
	sse        SSEBroadcaster

	mu        sync.RWMutex
	approvals map[string]*PendingApproval
	// escKeys maps EscalationItem.Key -> approval ID for deduplication.
	escKeys map[string]string
}

// NewApprovalEngine constructs an ApprovalEngine with injected dependencies.
func NewApprovalEngine(
	cfg ApprovalEngineConfig,
	rex RexSource,
	esc EscalationSource,
	dispatcher ActionDispatcher,
	push PushSender,
	sse SSEBroadcaster,
) *ApprovalEngine {
	if cfg.ApprovalGrace <= 0 {
		cfg.ApprovalGrace = 1500 * time.Millisecond
	}
	if cfg.CaptureLines <= 0 {
		cfg.CaptureLines = 25
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ApprovalEngine{
		cfg:        cfg,
		rex:        rex,
		esc:        esc,
		dispatcher: dispatcher,
		push:       push,
		sse:        sse,
		approvals:  make(map[string]*PendingApproval),
		escKeys:    make(map[string]string),
	}
}

// List returns all tracked approvals sorted with open items first, then newest.
func (e *ApprovalEngine) List() []PendingApproval {
	e.mu.RLock()
	defer e.mu.RUnlock()

	out := make([]PendingApproval, 0, len(e.approvals))
	for _, a := range e.approvals {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		iOpen := out[i].ResolvedAt == nil
		jOpen := out[j].ResolvedAt == nil
		if iOpen != jOpen {
			return iOpen
		}
		return out[i].OpenedAt.After(out[j].OpenedAt)
	})
	return out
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

	var openedEvents []PendingApproval
	var resolvedEvents []PendingApproval
	var pushDismiss []PendingApproval
	var pushNotify []PendingApproval

	// Channel 1: Rex OSC 7501.
	if e.rex != nil {
		items, err := e.rex.ListBlocked(ctx)
		if err != nil {
			return fmt.Errorf("poll rex blocked: %w", err)
		}
		liveRexIDs := make(map[string]struct{}, len(items))
		for _, item := range items {
			kind := normaliseRexKind(item.Kind)
			id := ApprovalID(item.Host, item.Session, item.BlockID, kind, item.StateSeq)
			liveRexIDs[id] = struct{}{}

			e.mu.RLock()
			_, exists := e.approvals[id]
			e.mu.RUnlock()
			if exists {
				continue
			}

			rawCapture, _ := e.rex.CaptureBlock(ctx, item.Host, item.Session, item.BlockID, e.cfg.CaptureLines)
			excerpt := SanitiseExcerpt(rawCapture, e.cfg.CaptureLines)
			headSHA := item.HeadSHA
			if headSHA == "" {
				headSHA, _ = e.rex.CurrentHeadSHA(ctx, item.Host, item.Session)
			}

			ap := &PendingApproval{
				ID:         id,
				Channel:    ChannelRexOSC,
				Host:       item.Host,
				Session:    item.Session,
				BlockID:    item.BlockID,
				Kind:       kind,
				App:        strings.TrimSpace(item.App),
				StateSeq:   item.StateSeq,
				Title:      item.Title,
				Summary:    item.Summary,
				Excerpt:    excerpt,
				HeadSHA:    headSHA,
				OpenedAt:   now,
				GraceUntil: now.Add(e.cfg.ApprovalGrace),
			}
			e.mu.Lock()
			if _, dup := e.approvals[id]; !dup {
				e.approvals[id] = ap
				openedEvents = append(openedEvents, *ap)
			}
			e.mu.Unlock()
		}

		// Auto-dismiss any open Rex approvals that disappeared from live blocked state.
		e.mu.Lock()
		for _, ap := range e.approvals {
			if ap.Channel != ChannelRexOSC || ap.ResolvedAt != nil {
				continue
			}
			if _, stillLive := liveRexIDs[ap.ID]; !stillLive {
				t := now
				ap.ResolvedAt = &t
				ap.ResolvedVia = ResolvedViaRexTerminal
				ap.Resolution = "dismissed_in_terminal"
				resolvedEvents = append(resolvedEvents, *ap)
				if ap.PushSent {
					pushDismiss = append(pushDismiss, *ap)
				}
			}
		}
		e.mu.Unlock()
	}

	// Channel 2: Escalations (swarm board + ledger).
	if e.esc != nil {
		items, err := e.esc.ListEscalations(ctx)
		if err != nil {
			return fmt.Errorf("poll escalations: %w", err)
		}
		liveEscIDs := make(map[string]struct{}, len(items))
		for _, item := range items {
			seq := item.Seq
			if seq == "" && item.Key != "" {
				seq = item.Key
			}
			id := ApprovalID(item.Host, item.Session, item.BlockID, "escalation", seq)

			e.mu.RLock()
			if mappedID, ok := e.escKeys[item.Key]; ok && item.Key != "" {
				id = mappedID
			}
			_, exists := e.approvals[id]
			e.mu.RUnlock()

			liveEscIDs[id] = struct{}{}
			if exists {
				continue
			}

			openedAt := now
			if !item.Time.IsZero() && item.Time.Before(now) {
				openedAt = item.Time
			}
			title := fmt.Sprintf("Escalation from %s", item.Agent)
			if strings.TrimSpace(item.Agent) == "" {
				title = "Escalation"
			}
			ap := &PendingApproval{
				ID:         id,
				Channel:    ChannelEscalation,
				Host:       item.Host,
				Session:    item.Session,
				BlockID:    item.BlockID,
				Kind:       "escalation",
				StateSeq:   seq,
				Title:      title,
				Summary:    RedactSecrets(StripANSI(item.Reason)),
				HeadSHA:    item.HeadSHA,
				OpenedAt:   openedAt,
				GraceUntil: openedAt.Add(e.cfg.ApprovalGrace),
				Project:    item.Project,
			}
			e.mu.Lock()
			if _, dup := e.approvals[id]; !dup {
				e.approvals[id] = ap
				if item.Key != "" {
					e.escKeys[item.Key] = id
				}
				openedEvents = append(openedEvents, *ap)
			}
			e.mu.Unlock()
		}

		// Auto-dismiss open escalation approvals that are no longer active.
		e.mu.Lock()
		for _, ap := range e.approvals {
			if ap.Channel != ChannelEscalation || ap.ResolvedAt != nil {
				continue
			}
			if _, stillLive := liveEscIDs[ap.ID]; !stillLive {
				t := now
				ap.ResolvedAt = &t
				ap.ResolvedVia = ResolvedViaRexTerminal
				ap.Resolution = "cleared"
				resolvedEvents = append(resolvedEvents, *ap)
				if ap.PushSent {
					pushDismiss = append(pushDismiss, *ap)
				}
			}
		}
		e.mu.Unlock()
	}

	// Anti-flap grace check: send push only for open approvals where now >= GraceUntil.
	e.mu.Lock()
	for _, ap := range e.approvals {
		if ap.ResolvedAt == nil && !ap.PushSent && !now.Before(ap.GraceUntil) {
			ap.PushSent = true
			pushNotify = append(pushNotify, *ap)
		}
	}
	e.mu.Unlock()

	if e.sse != nil {
		for _, ap := range openedEvents {
			e.sse.Broadcast(SSEEvent{Type: EventApprovalOpened, Data: ap})
		}
		for _, ap := range resolvedEvents {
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

	return nil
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

	// Live TOCTOU checks for Rex OSC approvals.
	if snapshot.Channel == ChannelRexOSC && e.rex != nil {
		liveItems, err := e.rex.ListBlocked(ctx)
		if err != nil {
			return PendingApproval{}, fmt.Errorf("verify live rex state: %w", err)
		}
		var matched *RexBlockedItem
		for i := range liveItems {
			it := &liveItems[i]
			if it.Host == snapshot.Host && it.Session == snapshot.Session && it.BlockID == snapshot.BlockID {
				matched = it
				break
			}
		}
		if matched == nil {
			e.dismissStaleApproval(ctx, id, "dismissed_in_terminal")
			return PendingApproval{}, fmt.Errorf("%w: rex block %s is no longer blocked", ErrConflict, snapshot.BlockID)
		}
		if matched.StateSeq != snapshot.StateSeq {
			return PendingApproval{}, fmt.Errorf("%w: state_seq moved from %q to %q", ErrConflict, snapshot.StateSeq, matched.StateSeq)
		}

		liveSHA := matched.HeadSHA
		if liveSHA == "" {
			liveSHA, _ = e.rex.CurrentHeadSHA(ctx, snapshot.Host, snapshot.Session)
		}
		if snapshot.HeadSHA != "" && liveSHA != "" && liveSHA != snapshot.HeadSHA {
			return PendingApproval{}, fmt.Errorf("%w: head_sha changed from %s to %s", ErrConflict, snapshot.HeadSHA, liveSHA)
		}
		if req.ExpectedHeadSHA != "" && liveSHA != "" && req.ExpectedHeadSHA != liveSHA {
			return PendingApproval{}, fmt.Errorf("%w: expected_head_sha %s does not match live %s", ErrConflict, req.ExpectedHeadSHA, liveSHA)
		}
	} else {
		if snapshot.Channel == ChannelEscalation && e.esc != nil {
			liveEscs, err := e.esc.ListEscalations(ctx)
			if err != nil {
				return PendingApproval{}, fmt.Errorf("verify live escalation state: %w", err)
			}
			stillLive := false
			for _, item := range liveEscs {
				seq := item.Seq
				if seq == "" && item.Key != "" {
					seq = item.Key
				}
				candID := ApprovalID(item.Host, item.Session, item.BlockID, "escalation", seq)
				e.mu.RLock()
				if mappedID, ok := e.escKeys[item.Key]; ok && item.Key != "" {
					candID = mappedID
				}
				e.mu.RUnlock()
				if candID == id {
					stillLive = true
					break
				}
			}
			if !stillLive {
				e.dismissStaleApproval(ctx, id, "cleared")
				return PendingApproval{}, fmt.Errorf("%w: escalation %s is already cleared", ErrConflict, id)
			}
		}
		if req.ExpectedHeadSHA != "" && snapshot.HeadSHA != "" && req.ExpectedHeadSHA != snapshot.HeadSHA {
			return PendingApproval{}, fmt.Errorf("%w: expected_head_sha %s does not match pinned %s", ErrConflict, req.ExpectedHeadSHA, snapshot.HeadSHA)
		}
	}

	// Build and dispatch action.
	if e.dispatcher != nil {
		switch snapshot.Channel {
		case ChannelRexOSC:
			input, err := formatRexResolutionInput(snapshot, req)
			if err != nil {
				return PendingApproval{}, err
			}
			if err := e.dispatcher.SendRexInput(ctx, snapshot.Host, snapshot.Session, snapshot.BlockID, input); err != nil {
				return PendingApproval{}, err
			}
		case ChannelEscalation:
			if err := e.dispatcher.SendEscalationReply(ctx, snapshot, req); err != nil {
				return PendingApproval{}, err
			}
		}
	}

	now := e.cfg.Now()
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "web"
	}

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
	ap.ResolvedAt = &now
	ap.ResolvedVia = ResolvedViaWeb
	ap.ResolvedBy = actor
	if req.Approver != nil {
		pCopy := *req.Approver
		ap.ResolvedPrincipal = &pCopy
	}
	ap.Resolution = summariseResolution(req)
	out := *ap
	e.mu.Unlock()

	if e.push != nil && out.PushSent {
		_ = e.push.DismissApproval(ctx, out)
	}
	if e.sse != nil {
		e.sse.Broadcast(SSEEvent{Type: EventApprovalResolved, Data: out})
	}
	if e.cfg.OnResolved != nil {
		e.cfg.OnResolved(ctx, out, req)
	}
	return out, nil
}

func (e *ApprovalEngine) dismissStaleApproval(ctx context.Context, id, resolution string) {
	now := e.cfg.Now()
	e.mu.Lock()
	ap, ok := e.approvals[id]
	if !ok || ap.ResolvedAt != nil {
		e.mu.Unlock()
		return
	}
	ap.ResolvedAt = &now
	ap.ResolvedVia = ResolvedViaRexTerminal
	ap.Resolution = resolution
	out := *ap
	e.mu.Unlock()

	if e.push != nil && out.PushSent {
		_ = e.push.DismissApproval(ctx, out)
	}
	if e.sse != nil {
		e.sse.Broadcast(SSEEvent{Type: EventApprovalResolved, Data: out})
	}
}

func formatRexResolutionInput(ap PendingApproval, req ResolveRequest) (string, error) {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	switch act {
	case "approve", "yes", "y":
		if ap.Kind == "permission" && !hasYesNoPrompt(ap.Excerpt) {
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
		if ap.Kind == "permission" && !hasYesNoPrompt(ap.Excerpt) {
			if isAgyApproval(ap) || isClaudeApproval(ap) {
				// Esc cancels interactive permission menus without risking accidental option-1 confirmation.
				return "\x1b", nil
			}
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

func hasYesNoPrompt(excerpt string) bool {
	return yesNoPromptRe.MatchString(excerpt)
}

func isAgyApproval(ap PendingApproval) bool {
	app := strings.ToLower(strings.TrimSpace(ap.App))
	if app == "agy" || app == "antigravity" {
		return true
	}
	lower := strings.ToLower(ap.Excerpt)
	return strings.Contains(lower, "ctrl+k") || strings.Contains(lower, "ctrl-k") || strings.Contains(lower, "^k")
}

func isClaudeApproval(ap PendingApproval) bool {
	if strings.EqualFold(strings.TrimSpace(ap.App), "claude") {
		return true
	}
	return strings.Contains(ap.Excerpt, "❯ 1.") ||
		strings.Contains(ap.Excerpt, "Do you want to proceed?") ||
		strings.Contains(ap.Excerpt, "Yes, and don't ask again")
}

func summariseResolution(req ResolveRequest) string {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	switch act {
	case "choice":
		return "choice:" + strings.TrimSpace(req.Choice)
	case "text":
		return "text"
	default:
		return act
	}
}

func normaliseRexKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "permission", "question", "auth":
		return strings.ToLower(strings.TrimSpace(kind))
	default:
		return "permission"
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
		reasonKey := strings.ToLower(strings.TrimSpace(alert.Reason))
		seenReasons[reasonKey] = struct{}{}
		items = append(items, EscalationItem{
			Key:     fmt.Sprintf("board:%s:%s:%d", host, session, alert.Seq),
			Host:    host,
			Session: session,
			Project: project,
			Seq:     fmt.Sprintf("board-%d", alert.Seq),
			Agent:   alert.Agent,
			Tag:     alert.Tag,
			Reason:  alert.Reason,
			HeadSHA: headSHA,
			Time:    alert.Time,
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
		reasonKey := strings.ToLower(strings.TrimSpace(info.Reason))
		if reasonKey != "" {
			if _, dup := seenReasons[reasonKey]; dup {
				continue
			}
			seenReasons[reasonKey] = struct{}{}
		}
		seq := fmt.Sprintf("ledger-%d", env.Seq)
		key := fmt.Sprintf("ledger:%s:%s:%s", host, session, info.ID)
		if info.ID == "" {
			key = fmt.Sprintf("ledger:%s:%s:%d", host, session, env.Seq)
		}
		items = append(items, EscalationItem{
			Key:     key,
			Host:    host,
			Session: session,
			Project: project,
			BlockID: info.Pane,
			Seq:     seq,
			Agent:   info.Pane,
			Tag:     "escalate",
			Reason:  info.Reason,
			HeadSHA: headSHA,
			Time:    env.TS,
		})
	}

	return items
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
	if maxLines <= 0 {
		maxLines = 25
	}
	cleaned := RedactSecrets(StripANSI(raw))
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = strings.TrimRight(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// handleListApprovals serves GET /api/v1/approvals.
func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	items := s.approvals.List()
	if s.webauthn != nil {
		for i := range items {
			if items[i].ResolvedAt == nil && s.webauthn.RequiresBiometric(items[i].Kind, "approve") {
				if ch, err := s.webauthn.IssueStepUpChallenge(items[i].ID, "approve", items[i].HeadSHA); err == nil {
					items[i].Biometric = &ch
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"approvals": items,
		"count":     len(items),
	})
}

// handleResolveApproval serves POST /api/v1/approvals/{id}/resolve.
func (s *Server) handleResolveApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "missing approval id")
		return
	}
	var req ResolveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if p, ok := PrincipalFromContext(r.Context()); ok {
		pCopy := p
		req.Approver = &pCopy
		if req.Actor == "" {
			req.Actor = p.UserID
		}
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
		switch {
		case errors.Is(err, ErrNotFound):
			writeErrorJSON(w, http.StatusNotFound, err.Error())
		case errors.Is(err, ErrConflict):
			writeErrorJSON(w, http.StatusConflict, err.Error())
		default:
			writeErrorJSON(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, resolved)
}
