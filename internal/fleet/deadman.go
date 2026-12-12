package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

const (
	// DefaultDeadmanStallTimeout is the default inactivity threshold before Strike 1 fires.
	DefaultDeadmanStallTimeout = 15 * time.Minute
	// DefaultCIGreenIdleThreshold is how long a PR must be CI-green with 0 active workers before auto-waking CoS.
	DefaultCIGreenIdleThreshold = 3 * time.Minute
	// DeadmanMaxStrikes is the hard upper bound on dead-man nudges before stopping.
	DeadmanMaxStrikes = 3
)

// Progress-kind constants for mechanical last_progress_at tracking.
const (
	ProgressCommitPushed  = "commit_pushed"
	ProgressPROpened      = "pr_opened"
	ProgressPRMerged      = "pr_merged"
	ProgressCITransition  = "ci_transition"
	ProgressCriticVerdict = "critic_verdict"
	ProgressBoardPost     = "board_post"
)

// DeadmanActionKind identifies an action emitted by the Dead Man's Handle reconciler.
type DeadmanActionKind string

const (
	DeadmanActionCIGreenWake     DeadmanActionKind = "ci_green_wake"
	DeadmanActionStrike1Wake     DeadmanActionKind = "strike_1_wake"
	DeadmanActionStrike2Nudge    DeadmanActionKind = "strike_2_nudge"
	DeadmanActionStrike3Escalate DeadmanActionKind = "strike_3_escalate"
)

var (
	deadmanStateMu    sync.Mutex
	errWakeNotReady   = errors.New("orchestrator pane not safe to wake")
	ciGreenStatuses   = map[string]bool{"green": true, "success": true, "pass": true, "passed": true}
	ciRedStatuses     = map[string]bool{"red": true, "fail": true, "failed": true, "failure": true, "error": true, "timed_out": true, "cancelled": true}
	ciPendingStatuses = map[string]bool{"pending": true, "queued": true, "in_progress": true, "running": true}
)

// DeadmanPRState describes the observed CI state of an open PR for a session.
type DeadmanPRState struct {
	Number      int       `json:"number"`
	Repo        string    `json:"repo,omitempty"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	CIStatus    string    `json:"ci_status,omitempty"`
	CIUpdatedAt time.Time `json:"ci_updated_at,omitempty"`
	URL         string    `json:"url,omitempty"`
}

// DeadmanSessionInput carries deterministic mechanical observations for one session.
type DeadmanSessionInput struct {
	FleetSession         FleetSession     `json:"fleet_session"`
	Dispatched           bool             `json:"dispatched"`
	PRs                  []DeadmanPRState `json:"prs,omitempty"`
	PRsFetched           bool             `json:"prs_fetched,omitempty"`
	LatestCommitSHA      string           `json:"latest_commit_sha,omitempty"`
	LatestBoardSeq       int64            `json:"latest_board_seq,omitempty"`
	MergedPRs            []int            `json:"merged_prs,omitempty"`
	LatestCriticVerdict  string           `json:"latest_critic_verdict,omitempty"`
	ExplicitProgressAt   time.Time        `json:"explicit_progress_at,omitempty"`
	ExplicitProgressKind string           `json:"explicit_progress_kind,omitempty"`
}

// DeadmanPRTracker stores per-PR CI transition timing across reconciler ticks.
type DeadmanPRTracker struct {
	HeadSHA    string    `json:"head_sha,omitempty"`
	CIStatus   string    `json:"ci_status,omitempty"`
	GreenSince time.Time `json:"green_since,omitempty"`
}

// DeadmanSessionState is the crash-durable persisted state for one dispatched session.
type DeadmanSessionState struct {
	Host              string                   `json:"host"`
	Session           string                   `json:"session"`
	Project           string                   `json:"project,omitempty"`
	Dispatched        bool                     `json:"dispatched"`
	LastProgressAt    time.Time                `json:"last_progress_at"`
	LastProgressKind  string                   `json:"last_progress_kind,omitempty"`
	Strikes           int                      `json:"strikes"`
	LastStrikeAt      time.Time                `json:"last_strike_at,omitempty"`
	EscalatedAt       time.Time                `json:"escalated_at,omitempty"`
	EscalationSummary string                   `json:"escalation_summary,omitempty"`
	Stalled           bool                     `json:"stalled,omitempty"`
	CIGreenWoken      map[string]bool          `json:"ci_green_woken,omitempty"`
	PRTrackers        map[int]DeadmanPRTracker `json:"pr_trackers,omitempty"`
	LastBoardSeq      int64                    `json:"last_board_seq,omitempty"`
	LastCommitSHA     string                   `json:"last_commit_sha,omitempty"`
	LastCriticVerdict string                   `json:"last_critic_verdict,omitempty"`
	KnownOpenPRs      []int                    `json:"known_open_prs,omitempty"`
	KnownMergedPRs    []int                    `json:"known_merged_prs,omitempty"`
	UpdatedAt         time.Time                `json:"updated_at"`
}

// DeadmanStatus is a lightweight read-only summary attached via sidecar overlay
// to fleet dashboards and web API responses without modifying FleetSession.
type DeadmanStatus struct {
	Host              string    `json:"host"`
	Session           string    `json:"session"`
	Project           string    `json:"project,omitempty"`
	LastProgressAt    time.Time `json:"last_progress_at"`
	LastProgressKind  string    `json:"last_progress_kind,omitempty"`
	Strikes           int       `json:"strikes"`
	Stalled           bool      `json:"stalled,omitempty"`
	EscalatedAt       time.Time `json:"escalated_at,omitempty"`
	EscalationSummary string    `json:"escalation_summary,omitempty"`
}

// DeadmanNotifier delivers zero-clobber CoS wakes and Strike-3 PM/PWA escalations.
type DeadmanNotifier interface {
	WakeSession(sess FleetSession, prompt string) error
	EscalateToPM(sess FleetSession, card string) error
}

// DeadmanOptions configures a DeadmanReconciler.
type DeadmanOptions struct {
	StateDir         string
	BoardDir         string
	Workdir          string
	StallTimeout     time.Duration
	CIGreenThreshold time.Duration
	Runner           FleetRunner
	Notifier         DeadmanNotifier
	Getenv           func(string) string
	Now              func() time.Time
}

// DeadmanAction records a single action taken during a reconcile pass.
type DeadmanAction struct {
	Session  string            `json:"session"`
	Kind     DeadmanActionKind `json:"kind"`
	PRNumber int               `json:"pr_number,omitempty"`
	HeadSHA  string            `json:"head_sha,omitempty"`
	Message  string            `json:"message"`
}

// DeadmanReconcileResult summarises one DeadmanReconciler.ReconcileOnce pass.
type DeadmanReconcileResult struct {
	Checked          int             `json:"checked"`
	ProgressAdvanced int             `json:"progress_advanced"`
	CIGreenWoken     int             `json:"ci_green_woken"`
	StrikesFired     int             `json:"strikes_fired"`
	Escalated        int             `json:"escalated"`
	Skipped          int             `json:"skipped"`
	Actions          []DeadmanAction `json:"actions,omitempty"`
	Errors           []string        `json:"errors,omitempty"`
}

// DeadmanReconciler implements deterministic zero-token stall detection and
// CI-green auto-wake for dispatched sessions.
type DeadmanReconciler struct {
	stateDir         string
	boardDir         string
	stallTimeout     time.Duration
	ciGreenThreshold time.Duration
	notifier         DeadmanNotifier
	now              func() time.Time
}

// ResolveDeadmanStallTimeout resolves the Dead Man's Handle stall threshold:
// explicit (> 0) -> BSQ_STALL_TIMEOUT -> DefaultDeadmanStallTimeout (15m).
func ResolveDeadmanStallTimeout(explicit time.Duration, workdir string, getenv func(string) string) time.Duration {
	if explicit > 0 {
		return explicit
	}
	get := bsq.ResolveGetenv(getenv)
	if d := bsq.ResolveDurationConfig(nil, workdir, "BSQ_STALL_TIMEOUT", 0, false, get); d > 0 {
		return d
	}
	return DefaultDeadmanStallTimeout
}

// NewDeadmanReconciler constructs a DeadmanReconciler with deterministic defaults.
func NewDeadmanReconciler(opts DeadmanOptions) *DeadmanReconciler {
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	stateDir := cmp.Or(strings.TrimSpace(opts.StateDir), bsq.StateRootDir(getenv))
	boardDir, _ := resolveFleetBoardDirWithState(opts.BoardDir, stateDir, getenv)
	stallTimeout := ResolveDeadmanStallTimeout(opts.StallTimeout, opts.Workdir, getenv)
	ciGreenThreshold := cmp.Or(opts.CIGreenThreshold, DefaultCIGreenIdleThreshold)
	notifier := opts.Notifier
	if notifier == nil {
		runner := cmp.Or[FleetRunner](opts.Runner, &rexFleetRunner{})
		notifier = &defaultDeadmanNotifier{runner: runner, boardDir: boardDir}
	}
	return &DeadmanReconciler{
		stateDir:         stateDir,
		boardDir:         boardDir,
		stallTimeout:     stallTimeout,
		ciGreenThreshold: ciGreenThreshold,
		notifier:         notifier,
		now:              now,
	}
}

type defaultDeadmanNotifier struct {
	runner   FleetRunner
	boardDir string
}

func (n *defaultDeadmanNotifier) WakeSession(sess FleetSession, prompt string) error {
	if !isSessionStateSafeToWake(sess.State) || n.runner == nil {
		return errWakeNotReady
	}
	rexSession := sess.RexSession()
	blockTarget := resolveOrchestratorBlockTarget(n.runner, sess, rexSession)
	if !isOrchestratorPromptReady(n.runner, sess, rexSession, blockTarget) {
		return errWakeNotReady
	}
	return n.runner.SendToBlock(sess.Host, rexSession, blockTarget, prompt)
}

func (n *defaultDeadmanNotifier) EscalateToPM(sess FleetSession, card string) error {
	project := strings.TrimSpace(sess.Project)
	if project == "" || strings.TrimSpace(n.boardDir) == "" {
		return nil
	}
	pmTarget := "BS-PM-" + project
	text := fmt.Sprintf("@%s %s", pmTarget, card)
	_, err := bsq.AppendFleetMessageInDir(n.boardDir, project, sess.Session, pmTarget, text)
	return err
}

func deadmanStatePath(stateDir, project, host, session string) (string, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return "", errors.New("deadman state requires non-empty session")
	}
	if strings.Contains(session, "..") || strings.ContainsAny(session, "/\\") {
		return "", fmt.Errorf("invalid session name %q for deadman state", session)
	}
	projSlug := "_standalone"
	if p := strings.TrimSpace(project); p != "" {
		if err := bsq.ValidateProjectName(p); err != nil {
			return "", err
		}
		projSlug = bsq.SanitiseSessionName(p)
	}
	hostSlug := cmp.Or(bsq.SanitiseSessionName(strings.TrimSpace(host)), "local")
	fileName := hostSlug + "--" + bsq.SanitiseSessionName(session) + ".json"
	return filepath.Join(stateDir, "deadman", projSlug, fileName), nil
}

func loadDeadmanState(path string) (DeadmanSessionState, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DeadmanSessionState{}, false, nil
		}
		return DeadmanSessionState{}, false, err
	}
	var st DeadmanSessionState
	if err := json.Unmarshal(raw, &st); err != nil {
		return DeadmanSessionState{}, false, err
	}
	return st, true, nil
}

func saveDeadmanState(path string, st DeadmanSessionState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create deadman state directory: %w", err)
	}
	return bsq.WriteJSONAtomic(path, st, 0o644)
}

// ReconcileOnce evaluates all provided session observations deterministically,
// advancing last_progress_at, triggering deduplicated CI-green wakes, and
// advancing the bounded 3-strike Dead Man's Handle.
func (r *DeadmanReconciler) ReconcileOnce(inputs []DeadmanSessionInput) DeadmanReconcileResult {
	var res DeadmanReconcileResult
	now := r.now().UTC()

	deadmanStateMu.Lock()
	defer deadmanStateMu.Unlock()

	for _, in := range inputs {
		sess := in.FleetSession
		host := cmp.Or(strings.TrimSpace(sess.Host), "local")
		path, err := deadmanStatePath(r.stateDir, sess.Project, host, sess.Session)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", sess.Session, err))
			continue
		}
		st, exists, err := loadDeadmanState(path)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: load state: %v", sess.Session, err))
			continue
		}

		// Zero wakes on idle/undispatched sessions; clear stale strike state if previously dispatched.
		if !in.Dispatched {
			res.Skipped++
			if exists && (st.Dispatched || st.Strikes > 0 || st.Stalled || !st.EscalatedAt.IsZero()) {
				st.Dispatched = false
				st.Strikes = 0
				st.Stalled = false
				st.LastStrikeAt = time.Time{}
				st.EscalatedAt = time.Time{}
				st.EscalationSummary = ""
				st.UpdatedAt = now
				if saveErr := saveDeadmanState(path, st); saveErr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: save state: %v", sess.Session, saveErr))
				}
			}
			continue
		}

		res.Checked++
		if !exists {
			st = DeadmanSessionState{
				Host:           host,
				Session:        sess.Session,
				Project:        strings.TrimSpace(sess.Project),
				Dispatched:     true,
				LastProgressAt: now,
				CIGreenWoken:   make(map[string]bool),
				PRTrackers:     make(map[int]DeadmanPRTracker),
			}
		} else {
			st.Host = host
			st.Session = sess.Session
			st.Project = strings.TrimSpace(sess.Project)
			st.Dispatched = true
			if st.CIGreenWoken == nil {
				st.CIGreenWoken = make(map[string]bool)
			}
			if st.PRTrackers == nil {
				st.PRTrackers = make(map[int]DeadmanPRTracker)
			}
			if st.LastProgressAt.IsZero() {
				st.LastProgressAt = now
			}
		}

		// Step 1: Mechanical last_progress_at tracking.
		if progKind, progAt, progressed := detectMechanicalProgress(st, in, now, exists); progressed {
			st.LastProgressAt = progAt
			st.LastProgressKind = progKind
			st.Strikes = 0
			st.LastStrikeAt = time.Time{}
			st.EscalatedAt = time.Time{}
			st.EscalationSummary = ""
			st.Stalled = false
			res.ProgressAdvanced++
		}
		updateTrackedProgressSnapshot(&st, in)

		// Step 2: CI-Green Auto-Wake (>3m green with 0 active workers, deduped per PR+headSHA).
		for _, pr := range in.PRs {
			if pr.Number <= 0 {
				continue
			}
			ci := normaliseCIStatus(pr.CIStatus)
			tr := st.PRTrackers[pr.Number]
			if ci == "green" && sess.ActiveWorkers == 0 {
				if tr.GreenSince.IsZero() || tr.HeadSHA != pr.HeadSHA || tr.CIStatus != "green" {
					greenAt := now
					if !pr.CIUpdatedAt.IsZero() && !pr.CIUpdatedAt.After(now) {
						greenAt = pr.CIUpdatedAt.UTC()
					}
					tr.GreenSince = greenAt
				}
				if now.Sub(tr.GreenSince) > r.ciGreenThreshold {
					dedupKey := fmt.Sprintf("%d:%s", pr.Number, strings.TrimSpace(pr.HeadSHA))
					if !st.CIGreenWoken[dedupKey] {
						prompt := fmt.Sprintf("PR #%d is CI-green with 0 active workers — review/merge or report blocked", pr.Number)
						if wakeErr := r.notifier.WakeSession(sess, prompt); wakeErr == nil {
							st.CIGreenWoken[dedupKey] = true
							res.CIGreenWoken++
							res.Actions = append(res.Actions, DeadmanAction{
								Session:  sess.Session,
								Kind:     DeadmanActionCIGreenWake,
								PRNumber: pr.Number,
								HeadSHA:  pr.HeadSHA,
								Message:  prompt,
							})
						} else if !errors.Is(wakeErr, errWakeNotReady) {
							res.Errors = append(res.Errors, fmt.Sprintf("%s: ci-green wake PR #%d: %v", sess.Session, pr.Number, wakeErr))
						}
					}
				}
			} else {
				tr.GreenSince = time.Time{}
			}
			tr.HeadSHA = pr.HeadSHA
			tr.CIStatus = ci
			st.PRTrackers[pr.Number] = tr
		}

		// Step 3: 3-Strike Bounded Dead Man's Handle.
		idleFor := now.Sub(st.LastProgressAt)
		switch {
		case st.Strikes >= DeadmanMaxStrikes:
			// Strictly bounded: stop nudging after Strike 3.
		case st.Strikes == 0 && idleFor >= r.stallTimeout:
			msg := formatDeadmanStrike1Prompt(sess, in, idleFor)
			if wakeErr := r.notifier.WakeSession(sess, msg); wakeErr == nil {
				st.Strikes = 1
				st.LastStrikeAt = now
				res.StrikesFired++
				res.Actions = append(res.Actions, DeadmanAction{
					Session: sess.Session, Kind: DeadmanActionStrike1Wake, Message: msg,
				})
			} else if !errors.Is(wakeErr, errWakeNotReady) {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: strike 1 wake: %v", sess.Session, wakeErr))
			}
		case st.Strikes == 1 && idleFor >= 2*r.stallTimeout:
			st.Stalled = true
			msg := formatDeadmanStrike2Prompt(sess, in, idleFor)
			if wakeErr := r.notifier.WakeSession(sess, msg); wakeErr == nil {
				st.Strikes = 2
				st.LastStrikeAt = now
				res.StrikesFired++
				res.Actions = append(res.Actions, DeadmanAction{
					Session: sess.Session, Kind: DeadmanActionStrike2Nudge, Message: msg,
				})
			} else if !errors.Is(wakeErr, errWakeNotReady) {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: strike 2 nudge: %v", sess.Session, wakeErr))
			}
		case st.Strikes == 2 && idleFor >= 3*r.stallTimeout:
			st.Stalled = true
			card := formatDeadmanStrike3Card(sess, in, st, idleFor)
			if escErr := r.notifier.EscalateToPM(sess, card); escErr == nil {
				st.Strikes = 3
				st.LastStrikeAt = now
				st.EscalatedAt = now
				st.EscalationSummary = card
				res.StrikesFired++
				res.Escalated++
				res.Actions = append(res.Actions, DeadmanAction{
					Session: sess.Session, Kind: DeadmanActionStrike3Escalate, Message: card,
				})
			} else {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: strike 3 escalate: %v", sess.Session, escErr))
			}
		}

		st.UpdatedAt = now
		if saveErr := saveDeadmanState(path, st); saveErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: save state: %v", sess.Session, saveErr))
		}
	}
	return res
}

func detectMechanicalProgress(st DeadmanSessionState, in DeadmanSessionInput, now time.Time, hadPrior bool) (string, time.Time, bool) {
	if !in.ExplicitProgressAt.IsZero() && in.ExplicitProgressAt.UTC().After(st.LastProgressAt) {
		return cmp.Or(strings.TrimSpace(in.ExplicitProgressKind), ProgressBoardPost), in.ExplicitProgressAt.UTC(), true
	}
	if !hadPrior {
		return "", time.Time{}, false
	}
	if sha := strings.TrimSpace(in.LatestCommitSHA); sha != "" && sha != st.LastCommitSHA {
		return ProgressCommitPushed, now, true
	}
	if in.PRsFetched || len(in.PRs) > 0 {
		for _, pr := range in.PRs {
			if pr.Number > 0 && !slices.Contains(st.KnownOpenPRs, pr.Number) {
				return ProgressPROpened, now, true
			}
		}
		for _, pr := range in.PRs {
			if prev, ok := st.PRTrackers[pr.Number]; ok {
				ci := normaliseCIStatus(pr.CIStatus)
				if (ci != "" && ci != prev.CIStatus) || (strings.TrimSpace(pr.HeadSHA) != "" && pr.HeadSHA != prev.HeadSHA) {
					return ProgressCITransition, now, true
				}
			}
		}
	}
	for _, merged := range in.MergedPRs {
		if merged > 0 && !slices.Contains(st.KnownMergedPRs, merged) {
			return ProgressPRMerged, now, true
		}
	}
	if v := strings.TrimSpace(in.LatestCriticVerdict); v != "" && v != st.LastCriticVerdict {
		return ProgressCriticVerdict, now, true
	}
	if in.LatestBoardSeq > st.LastBoardSeq {
		return ProgressBoardPost, now, true
	}
	return "", time.Time{}, false
}

func updateTrackedProgressSnapshot(st *DeadmanSessionState, in DeadmanSessionInput) {
	if sha := strings.TrimSpace(in.LatestCommitSHA); sha != "" {
		st.LastCommitSHA = sha
	}
	if in.LatestBoardSeq > st.LastBoardSeq {
		st.LastBoardSeq = in.LatestBoardSeq
	}
	if v := strings.TrimSpace(in.LatestCriticVerdict); v != "" {
		st.LastCriticVerdict = v
	}
	if in.PRsFetched || len(in.PRs) > 0 {
		openPRs := make([]int, 0, len(in.PRs))
		for _, pr := range in.PRs {
			if pr.Number > 0 {
				openPRs = append(openPRs, pr.Number)
			}
		}
		st.KnownOpenPRs = openPRs
	}
	if len(in.MergedPRs) > 0 {
		merged := slices.Clone(st.KnownMergedPRs)
		for _, m := range in.MergedPRs {
			if m > 0 && !slices.Contains(merged, m) {
				merged = append(merged, m)
			}
		}
		st.KnownMergedPRs = merged
	}
}

func normaliseCIStatus(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case ciGreenStatuses[s]:
		return "green"
	case ciRedStatuses[s]:
		return "red"
	case ciPendingStatuses[s]:
		return "pending"
	default:
		return s
	}
}

func formatDeadmanStrike1Prompt(sess FleetSession, in DeadmanSessionInput, idleFor time.Duration) string {
	return fmt.Sprintf(
		"[deadman strike 1/3] Session %s has recorded no progress for %s (open PRs: %d, active workers: %d, waiting workers: %d) — check worker/PR status or report progress.",
		sess.Session, idleFor.Round(time.Minute), len(in.PRs), sess.ActiveWorkers, sess.WaitingWorkers,
	)
}

func formatDeadmanStrike2Prompt(sess FleetSession, in DeadmanSessionInput, idleFor time.Duration) string {
	return fmt.Sprintf(
		"[deadman strike 2/3] Session %s STALLED with no progress for %s (open PRs: %d, active workers: %d) — check @cto or rotate cto.",
		sess.Session, idleFor.Round(time.Minute), len(in.PRs), sess.ActiveWorkers,
	)
}

func formatDeadmanStrike3Card(sess FleetSession, in DeadmanSessionInput, st DeadmanSessionState, idleFor time.Duration) string {
	lastKind := cmp.Or(st.LastProgressKind, "dispatch")
	return fmt.Sprintf(
		"[escalate] Dead Man's Handle Strike 3/3: %s stalled for %s\n1. Trigger: deadman_stall_45m (zero progress for %s)\n2. Blast radius: session %s (%s), %d open PR(s), %d active / %d waiting workers\n3. Verification status: last_progress_at=%s (%s)\n4. Decision needed: inspect session, rotate cto, or unblock PRs.",
		sess.Session, idleFor.Round(time.Minute), idleFor.Round(time.Minute),
		sess.Session, cmp.Or(sess.Project, "standalone"), len(in.PRs), sess.ActiveWorkers, sess.WaitingWorkers,
		st.LastProgressAt.UTC().Format(time.RFC3339), lastKind,
	)
}

// LoadDeadmanStatuses reads all persisted DeadmanSessionState files under stateDir/deadman.
func LoadDeadmanStatuses(stateDir string) ([]DeadmanStatus, error) {
	root := filepath.Join(cmp.Or(strings.TrimSpace(stateDir), bsq.StateRootDir(os.Getenv)), "deadman")
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []DeadmanStatus
	for _, projDir := range entries {
		if !projDir.IsDir() {
			continue
		}
		subPath := filepath.Join(root, projDir.Name())
		files, readErr := os.ReadDir(subPath)
		if readErr != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			st, ok, loadErr := loadDeadmanState(filepath.Join(subPath, f.Name()))
			if loadErr != nil || !ok {
				continue
			}
			out = append(out, DeadmanStatus{
				Host:              st.Host,
				Session:           st.Session,
				Project:           st.Project,
				LastProgressAt:    st.LastProgressAt,
				LastProgressKind:  st.LastProgressKind,
				Strikes:           st.Strikes,
				Stalled:           st.Stalled,
				EscalatedAt:       st.EscalatedAt,
				EscalationSummary: st.EscalationSummary,
			})
		}
	}
	return out, nil
}

// ApplyDeadmanOverlay enriches a FleetReport in place with persisted DeadmanStatus
// (surfacing STALLED badges on bsq fleet dash without modifying FleetSession discovery).
func ApplyDeadmanOverlay(stateDir string, report *FleetReport) map[string]DeadmanStatus {
	if report == nil {
		return nil
	}
	statuses, err := LoadDeadmanStatuses(stateDir)
	if err != nil || len(statuses) == 0 {
		return nil
	}
	byKey := make(map[string]DeadmanStatus, len(statuses))
	for _, st := range statuses {
		key := cmp.Or(strings.TrimSpace(st.Host), "local") + "\x00" + strings.TrimSpace(st.Session)
		byKey[key] = st
	}
	for i := range report.Sessions {
		s := &report.Sessions[i]
		key := cmp.Or(strings.TrimSpace(s.Host), "local") + "\x00" + strings.TrimSpace(s.Session)
		st, ok := byKey[key]
		if !ok {
			continue
		}
		if st.Stalled {
			s.Stalled = true
			if s.State != "approval_needed" && s.State != "error" {
				s.State = "stalled"
			}
		}
		if !st.EscalatedAt.IsZero() && strings.TrimSpace(s.Escalation) == "" {
			s.Escalation = st.EscalationSummary
		}
	}
	return byKey
}

type deadmanRepoPRCacheEntry struct {
	prs     []DeadmanPRState
	fetched bool
}

// BuildDeadmanInputsFromReport builds deterministic DeadmanSessionInput entries
// from a FleetReport, optional WatchGitHubSource, and Fleet Board directory.
func BuildDeadmanInputsFromReport(ctx context.Context, report FleetReport, source WatchGitHubSource, defaultRepos []string, boardDir string) []DeadmanSessionInput {
	if ctx == nil {
		ctx = context.Background()
	}
	repoPRCache := make(map[string]deadmanRepoPRCacheEntry)
	boardMaxSeqByProj := make(map[string]int64)
	boardLoaded := make(map[string]bool)

	inputs := make([]DeadmanSessionInput, 0, len(report.Sessions))
	for _, s := range report.Sessions {
		if strings.EqualFold(strings.TrimSpace(s.Role), "pm") || strings.HasPrefix(s.Session, "BS-PM-") {
			continue
		}
		dispatched := s.ActiveWorkers > 0 || s.WaitingWorkers > 0 || s.TotalWorkers > 0 || s.OpenPRs > 0 || s.State == "working" || s.State == "bg-cmd"

		var prs []DeadmanPRState
		var prsFetched bool
		if dispatched && source != nil {
			repos := s.Repos
			if len(repos) == 0 {
				repos = defaultRepos
			}
			for _, fullRepo := range repos {
				fullRepo = strings.TrimSpace(fullRepo)
				if fullRepo == "" {
					continue
				}
				cached, ok := repoPRCache[fullRepo]
				if !ok {
					fetchedPRs, fetchOK := fetchDeadmanPRsForRepo(ctx, source, fullRepo)
					cached = deadmanRepoPRCacheEntry{prs: fetchedPRs, fetched: fetchOK}
					repoPRCache[fullRepo] = cached
				}
				if cached.fetched {
					prsFetched = true
					prs = append(prs, cached.prs...)
				}
			}
		}

		var boardSeq int64
		if proj := strings.TrimSpace(s.Project); proj != "" && strings.TrimSpace(boardDir) != "" {
			if !boardLoaded[proj] {
				boardLoaded[proj] = true
				if msgs, err := bsq.ReadFleetMessagesInDir(boardDir, proj, 0, ""); err == nil && len(msgs) > 0 {
					boardMaxSeqByProj[proj] = msgs[len(msgs)-1].Seq
				}
			}
			boardSeq = boardMaxSeqByProj[proj]
		}

		inputs = append(inputs, DeadmanSessionInput{
			FleetSession:   s,
			Dispatched:     dispatched,
			PRs:            prs,
			PRsFetched:     prsFetched,
			LatestBoardSeq: boardSeq,
		})
	}
	return inputs
}

func fetchDeadmanPRsForRepo(ctx context.Context, source WatchGitHubSource, fullRepo string) ([]DeadmanPRState, bool) {
	owner, repo, err := bsq.SplitOwnerRepo(fullRepo)
	if err != nil {
		return nil, false
	}
	openPRs, err := source.ListOpenPRs(ctx, owner, repo)
	if err != nil {
		return nil, false
	}
	out := make([]DeadmanPRState, 0, len(openPRs))
	for _, pr := range openPRs {
		ciStatus := "pending"
		var ciUpdatedAt time.Time
		if sha := strings.TrimSpace(pr.HeadRefOid); sha != "" {
			if suites, sErr := source.ListCheckSuites(ctx, owner, repo, sha); sErr == nil && len(suites) > 0 {
				ciStatus, ciUpdatedAt = summariseCheckSuitesCI(suites)
			}
		}
		out = append(out, DeadmanPRState{
			Number:      pr.Number,
			Repo:        fullRepo,
			HeadSHA:     strings.TrimSpace(pr.HeadRefOid),
			CIStatus:    ciStatus,
			CIUpdatedAt: ciUpdatedAt,
			URL:         pr.URL,
		})
	}
	return out, true
}

func summariseCheckSuitesCI(suites []gh.GHCheckSuite) (string, time.Time) {
	if len(suites) == 0 {
		return "pending", time.Time{}
	}
	allGreen := true
	var latest time.Time
	for _, s := range suites {
		if s.UpdatedAt.After(latest) {
			latest = s.UpdatedAt
		}
		concl := strings.ToLower(strings.TrimSpace(s.Conclusion))
		if isFailedCheckConclusion(concl) {
			return "red", latest
		}
		if strings.ToLower(strings.TrimSpace(s.Status)) != "completed" || !ciGreenStatuses[concl] {
			allGreen = false
		}
	}
	if allGreen {
		return "green", latest
	}
	return "pending", latest
}
