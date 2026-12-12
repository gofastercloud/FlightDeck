package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

// WatchVerifyRequest carries the PR verification inputs passed from Watch to a
// WatchVerifier (typically backed by gate.RunVerifyAndLand) without creating a
// fleet -> gate import cycle.
type WatchVerifyRequest struct {
	Workdir     string
	PRNumber    int
	TaskID      string
	MergePolicy bsq.MergePolicy
	DryRun      bool
	Session     string
	Getenv      func(string) string
	Now         func() time.Time
}

// WatchVerifyReceipt carries the PR verification outcome back to Watch.
type WatchVerifyReceipt struct {
	PR, Bounces                                              int
	HeadSHA, Status, CriticVerdict, CIStatus, EscalationCard string
	Merged                                                   bool
}

// WatchEventKind identifies the three proactive GitHub event classes watched by `bsq watch`.
type WatchEventKind string

const (
	WatchKindCheckSuiteFailed WatchEventKind = "check_suite_failed"
	WatchKindPRReviewComment  WatchEventKind = "pr_review_comment"
	WatchKindIssueReady       WatchEventKind = "issue_ready"
)

// WatchEvent represents a single actionable event observed on a watched repository.
type WatchEvent struct {
	EventKey  string         `json:"event_key"`
	Kind      WatchEventKind `json:"kind"`
	Repo      string         `json:"repo"`
	Owner     string         `json:"owner"`
	RepoName  string         `json:"repo_name"`
	Number    int            `json:"number"`
	HeadSHA   string         `json:"head_sha,omitempty"`
	Title     string         `json:"title,omitempty"`
	Summary   string         `json:"summary,omitempty"`
	URL       string         `json:"url,omitempty"`
	CommentID int64          `json:"comment_id,omitempty"`
	SuiteID   int64          `json:"suite_id,omitempty"`
	RunID     int64          `json:"run_id,omitempty"`
	UpdatedAt time.Time      `json:"updated_at,omitempty"`
}

// WatchGitHubSource abstracts GitHub reads for `bsq watch`.
type WatchGitHubSource interface {
	ListOpenPRs(ctx context.Context, owner, repo string) ([]gh.PRItem, error)
	ListRecentFailedCheckRuns(ctx context.Context, owner, repo string) ([]gh.GHCheckRun, error)
	ListCheckSuites(ctx context.Context, owner, repo, ref string) ([]gh.GHCheckSuite, error)
	ListPRReviewComments(ctx context.Context, owner, repo string, number int) ([]gh.GHReviewComment, error)
	ListIssues(ctx context.Context, owner, repo string, opts gh.GHIssueListOpts) ([]gh.IssueItem, error)
}

// WatchProvenanceSource is an optional extension of WatchGitHubSource that
// provides issue/PR timeline and PR fork/author provenance for fail-closed
// trusted-actor gating.
type WatchProvenanceSource interface {
	TimelineLister
	GetPullRequest(ctx context.Context, owner, repo string, number int) (gh.GHPullRequest, error)
}

// WatchDispatchRequest describes an isolated worker invocation for a WatchEvent.
type WatchDispatchRequest struct {
	Repo, Workdir, Prompt, WorktreeDir string
	Event                              WatchEvent
	DryRun                             bool
}

// WatchDispatchResult captures the outcome of an isolated worker dispatch.
type WatchDispatchResult struct {
	PRNumber     int    `json:"pr_number,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	Summary      string `json:"summary,omitempty"`
}

// WatchWorkerDispatcher launches an isolated worker for a WatchEvent.
type WatchWorkerDispatcher interface {
	Dispatch(ctx context.Context, req WatchDispatchRequest) (WatchDispatchResult, error)
}

// WatchVerifier runs autonomous verification (e.g. gate.RunVerifyAndLand) on a PR.
type WatchVerifier interface {
	VerifyPR(ctx context.Context, req WatchVerifyRequest) (WatchVerifyReceipt, error)
}

// WatchNotification describes a selective PWA Face ID / escalation buzz.
type WatchNotification struct {
	EventKey string `json:"event_key"`
	Repo     string `json:"repo"`
	PRNumber int    `json:"pr_number"`
	HeadSHA  string `json:"head_sha,omitempty"`
	Kind     string `json:"kind"` // "face_id_signoff" | "k3_escalation"
	Summary  string `json:"summary"`
}

// WatchNotifier delivers selective notifications.
type WatchNotifier interface {
	Notify(ctx context.Context, note WatchNotification) error
}

// WatchOptions configures a Watcher instance.
type WatchOptions struct {
	Workdir, Label, Session, LedgerDir, ApprovalsDir string
	Repos, TrustedActors                             []string
	Interval                                         time.Duration
	MaxConcurrent                                    int
	DryRun, FleetWakeSweep, FleetWakeLocalOnly       bool
	MergePolicy                                      bsq.MergePolicy
	Getenv                                           func(string) string
	Now                                              func() time.Time
	Source                                           WatchGitHubSource
	Dispatcher                                       WatchWorkerDispatcher
	Verifier                                         WatchVerifier
	Notifier                                         WatchNotifier
	FleetWakeProject                                 string
	FleetWakeRunner                                  FleetRunner
	FleetWakeStateDir, FleetWakeBoardDir             string
	Deadman                                          *DeadmanReconciler
}

// WatchOutcome records the result of handling a single WatchEvent.
type WatchOutcome struct {
	EventKey string         `json:"event_key"`
	Kind     WatchEventKind `json:"kind"`
	Repo     string         `json:"repo"`
	Number   int            `json:"number"`
	Status   string         `json:"status"`
	PRNumber int            `json:"pr_number,omitempty"`
	HeadSHA  string         `json:"head_sha,omitempty"`
	Buzzed   bool           `json:"buzzed,omitempty"`
	BuzzKind string         `json:"buzz_kind,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// WatchPassSummary summarises one RunWatchOnce poll cycle.
type WatchPassSummary struct {
	StartedAt        time.Time      `json:"started_at"`
	FinishedAt       time.Time      `json:"finished_at"`
	Repos            []string       `json:"repos"`
	Observed         int            `json:"observed"`
	SkippedDup       int            `json:"skipped_dup"`
	Dispatched       int            `json:"dispatched"`
	Buzzed           int            `json:"buzzed"`
	Errors           int            `json:"errors"`
	DryRun           bool           `json:"dry_run,omitempty"`
	Outcomes         []WatchOutcome `json:"outcomes,omitempty"`
	FleetWoken       int            `json:"fleet_woken,omitempty"`
	FleetErrors      []string       `json:"fleet_errors,omitempty"`
	DeadmanWoken     int            `json:"deadman_woken,omitempty"`
	DeadmanEscalated int            `json:"deadman_escalated,omitempty"`
}

// Watcher runs the proactive always-on GitHub monitoring and dispatch loop.
type Watcher struct {
	opts                    WatchOptions
	cfg                     bsq.WatchConfig
	source                  WatchGitHubSource
	dispatcher              WatchWorkerDispatcher
	verifier                WatchVerifier
	notifier                WatchNotifier
	ledgerDir, approvalsDir string
	now                     func() time.Time
	getenv                  func(string) string
	mu                      sync.Mutex
	seen                    map[string]bool
}

// NewWatcher constructs a Watcher, resolving config, selecting the GitHub source,
// and replaying existing ledger events for crash-durable deduplication.
func NewWatcher(opts WatchOptions) (*Watcher, error) {
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	workdir := cmp.Or(strings.TrimSpace(opts.Workdir), ".")
	cfg := bsq.ResolveWatchConfig(workdir, bsq.WatchConfig{
		Repos: opts.Repos, Interval: opts.Interval, Label: opts.Label,
		MaxConcurrent: opts.MaxConcurrent, TrustedActors: opts.TrustedActors,
	}, getenv)
	ledgerDir := cmp.Or(strings.TrimSpace(opts.LedgerDir), bsq.ResolveLedgerDir(workdir))
	approvalsDir := strings.TrimSpace(opts.ApprovalsDir)
	if approvalsDir == "" {
		if strings.TrimSpace(opts.LedgerDir) != "" {
			approvalsDir = filepath.Join(ledgerDir, "approvals")
		} else {
			approvalsDir = policy.ResolveApprovalsDir(workdir, getenv)
		}
	}
	source := opts.Source
	if source == nil {
		source = defaultWatchGitHubSource(workdir, getenv, cfg.Repos)
	}
	dispatcher := opts.Dispatcher
	if dispatcher == nil {
		dispatcher = &defaultWatchDispatcher{workdir: workdir, getenv: getenv}
	}
	notifier := opts.Notifier
	if notifier == nil {
		notifier = &ledgerWatchNotifier{ledgerDir: ledgerDir, session: opts.Session, now: now}
	}
	w := &Watcher{
		opts: opts, cfg: cfg, source: source, dispatcher: dispatcher, verifier: opts.Verifier,
		notifier: notifier, ledgerDir: ledgerDir, approvalsDir: approvalsDir,
		now: now, getenv: getenv, seen: make(map[string]bool),
	}
	if err := w.replaySeenFromLedger(); err != nil {
		return nil, fmt.Errorf("replay watch ledger: %w", err)
	}
	return w, nil
}

// Config returns the resolved WatchConfig for this Watcher.
func (w *Watcher) Config() bsq.WatchConfig { return w.cfg }

func (w *Watcher) replaySeenFromLedger() error {
	if _, err := os.Stat(filepath.Join(w.ledgerDir, "ledger.jsonl")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	store, _, err := ledger.Open(ledger.Options{Dir: w.ledgerDir, DisableAutoCompact: true, Now: w.now})
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	envs, _, err := store.ReadAll()
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, env := range envs {
		if env.Type == ledger.EventWatchEvent || env.Type == ledger.EventWatchDispatched {
			var p ledger.WatchEventPayload
			if json.Unmarshal(env.Payload, &p) == nil && strings.TrimSpace(p.EventKey) != "" {
				w.seen[strings.TrimSpace(p.EventKey)] = true
			}
		}
	}
	return nil
}

func (w *Watcher) markSeenIfNew(key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[key] {
		return false
	}
	w.seen[key] = true
	return true
}

func appendWatchLedger(ledgerDir, session string, now func() time.Time, fsync ledger.FsyncPolicy, typ ledger.EventType, taskID string, payload any) error {
	store, _, err := ledger.Open(ledger.Options{Dir: ledgerDir, Fsync: fsync, DisableAutoCompact: true, Now: now})
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = store.Append(ledger.Envelope{Type: typ, Session: session, Pane: "watch", TaskID: taskID, Payload: raw})
	return err
}

func (w *Watcher) recordLedgerEvent(typ ledger.EventType, payload ledger.WatchEventPayload) {
	if !(w.opts.DryRun && typ == ledger.EventWatchDispatched) {
		_ = appendWatchLedger(w.ledgerDir, w.opts.Session, w.now, ledger.FsyncCritical, typ, payload.EventKey, payload)
	}
}

// RunWatchOnce polls all configured repositories once, deduplicates against the
// ledger, dispatches new events up to MaxConcurrent, runs verification, and
// selectively buzzes the PWA only for Face ID sign-off or K=3 escalation.
func (w *Watcher) RunWatchOnce(ctx context.Context) (WatchPassSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	summary := WatchPassSummary{StartedAt: w.now(), Repos: append([]string(nil), w.cfg.Repos...), DryRun: w.opts.DryRun}
	if len(w.cfg.Repos) == 0 && !w.opts.FleetWakeSweep {
		summary.FinishedAt = w.now()
		return summary, errors.New("no repositories configured (set BSQ_WATCH_REPOS, --repos, or run inside a GitHub repo)")
	}

	var allEvents []WatchEvent
	var collectErrs []string
	for _, fullRepo := range w.cfg.Repos {
		owner, repoName, err := bsq.SplitOwnerRepo(fullRepo)
		if err != nil {
			collectErrs = append(collectErrs, err.Error())
			continue
		}
		evs, err := w.pollRepo(ctx, owner, repoName)
		if err != nil {
			collectErrs = append(collectErrs, fmt.Sprintf("%s: %v", fullRepo, err))
			continue
		}
		allEvents = append(allEvents, evs...)
	}

	summary.Observed = len(allEvents)
	var pending []WatchEvent
	for _, ev := range allEvents {
		if !w.markSeenIfNew(ev.EventKey) {
			summary.SkippedDup++
		} else {
			pending = append(pending, ev)
		}
	}

	sem := make(chan struct{}, max(1, w.cfg.MaxConcurrent))
	var wg sync.WaitGroup
	var outMu sync.Mutex
	for _, ev := range pending {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(ev WatchEvent) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			outcome := w.handleEvent(ctx, ev)
			outMu.Lock()
			summary.Outcomes = append(summary.Outcomes, outcome)
			if outcome.Error != "" {
				summary.Errors++
			} else if outcome.Status != "dry_run" {
				summary.Dispatched++
			}
			if outcome.Buzzed {
				summary.Buzzed++
			}
			outMu.Unlock()
		}(ev)
	}
	wg.Wait()

	if w.opts.FleetWakeSweep && !w.opts.DryRun {
		runner := cmp.Or[FleetRunner](w.opts.FleetWakeRunner, &rexFleetRunner{})
		report := DiscoverFleet(FleetOptions{
			Project:   w.opts.FleetWakeProject,
			LocalOnly: w.opts.FleetWakeLocalOnly,
			Runner:    runner,
			StateDir:  w.opts.FleetWakeStateDir,
		})
		res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
			Project: w.opts.FleetWakeProject, LocalOnly: w.opts.FleetWakeLocalOnly,
			Report: &report, Runner: runner, StateDir: w.opts.FleetWakeStateDir,
			BoardDir: w.opts.FleetWakeBoardDir, Getenv: w.getenv, Now: w.now,
		})
		summary.FleetWoken += res.Woken
		if err != nil {
			summary.Errors++
			summary.FleetErrors = append(summary.FleetErrors, err.Error())
		} else if len(res.Errors) > 0 {
			summary.Errors += len(res.Errors)
			summary.FleetErrors = append(summary.FleetErrors, res.Errors...)
		}

		dm := w.opts.Deadman
		if dm == nil {
			dm = NewDeadmanReconciler(DeadmanOptions{
				StateDir: w.opts.FleetWakeStateDir,
				BoardDir: w.opts.FleetWakeBoardDir,
				Workdir:  w.opts.Workdir,
				Runner:   runner,
				Getenv:   w.getenv,
				Now:      w.now,
			})
		}
		dmInputs := BuildDeadmanInputsFromReport(ctx, report, w.source, w.cfg.Repos, dm.boardDir)
		dmRes := dm.ReconcileOnce(dmInputs)
		summary.DeadmanWoken += dmRes.CIGreenWoken + dmRes.StrikesFired
		summary.DeadmanEscalated += dmRes.Escalated
		if len(dmRes.Errors) > 0 {
			summary.Errors += len(dmRes.Errors)
			summary.FleetErrors = append(summary.FleetErrors, dmRes.Errors...)
		}
	}
	summary.FinishedAt = w.now()
	if len(collectErrs) > 0 && len(allEvents) == 0 && summary.FleetWoken == 0 {
		return summary, errors.New(strings.Join(collectErrs, "; "))
	}
	return summary, nil
}

// RunWatchLoop runs RunWatchOnce immediately and then on every Interval tick until ctx is cancelled.
func (w *Watcher) RunWatchLoop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := w.RunWatchOnce(ctx); err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	ticker := time.NewTicker(w.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			_, _ = w.RunWatchOnce(ctx)
		}
	}
}

func (w *Watcher) pollRepo(ctx context.Context, owner, repo string) ([]WatchEvent, error) {
	fullRepo := owner + "/" + repo
	var events []WatchEvent
	newEv := func(key string, kind WatchEventKind, number int, sha, title, summary, rawURL string) WatchEvent {
		return WatchEvent{EventKey: key, Kind: kind, Repo: fullRepo, Owner: owner, RepoName: repo, Number: number, HeadSHA: sha, Title: title, Summary: summary, URL: rawURL}
	}

	prs, err := w.source.ListOpenPRs(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("list open PRs: %w", err)
	}
	trustedPRs := make([]gh.PRItem, 0, len(prs))
	prBySHA := make(map[string]gh.PRItem, len(prs))
	for _, pr := range prs {
		if !w.allowPR(ctx, owner, repo, pr) {
			continue
		}
		trustedPRs = append(trustedPRs, pr)
		if sha := strings.TrimSpace(pr.HeadRefOid); sha != "" {
			prBySHA[sha] = pr
		}
	}

	failedRuns, _ := w.source.ListRecentFailedCheckRuns(ctx, owner, repo)
	for _, run := range failedRuns {
		if pr, ok := prBySHA[strings.TrimSpace(run.HeadSHA)]; ok {
			ev := newEv(fmt.Sprintf("check_failed:%s:%d:%s:%d", fullRepo, pr.Number, pr.HeadRefOid, run.ID), WatchKindCheckSuiteFailed,
				pr.Number, pr.HeadRefOid, pr.Title, fmt.Sprintf("check run %q concluded %s on PR #%d", run.Name, run.Conclusion, pr.Number), run.HTMLURL)
			ev.RunID = run.ID
			events = append(events, ev)
		}
	}

	for _, pr := range trustedPRs {
		if sha := strings.TrimSpace(pr.HeadRefOid); sha != "" {
			if suites, err := w.source.ListCheckSuites(ctx, owner, repo, sha); err == nil {
				for _, s := range suites {
					if isFailedCheckConclusion(s.Conclusion) {
						ev := newEv(fmt.Sprintf("check_failed:%s:%d:%s:suite-%d", fullRepo, pr.Number, sha, s.ID), WatchKindCheckSuiteFailed,
							pr.Number, sha, pr.Title, fmt.Sprintf("check suite %d concluded %s on PR #%d", s.ID, s.Conclusion, pr.Number), pr.URL)
						ev.SuiteID = s.ID
						events = append(events, ev)
					}
				}
			}
		}
		if comments, err := w.source.ListPRReviewComments(ctx, owner, repo, pr.Number); err == nil {
			for _, c := range comments {
				ev := newEv(fmt.Sprintf("review_comment:%s:%d:%d", fullRepo, pr.Number, c.ID), WatchKindPRReviewComment,
					pr.Number, pr.HeadRefOid, pr.Title, fmt.Sprintf("review comment by %s on %s:%d", c.UserLogin, c.Path, c.Line), c.HTMLURL)
				ev.CommentID = c.ID
				events = append(events, ev)
			}
		}
	}

	issues, err := w.source.ListIssues(ctx, owner, repo, gh.GHIssueListOpts{State: "open", Labels: []string{w.cfg.Label}, Limit: 50})
	if err != nil {
		return nil, fmt.Errorf("list ready issues: %w", err)
	}
	for _, iss := range issues {
		if !w.allowIssue(ctx, owner, repo, iss) {
			continue
		}
		stamp := strconv.Itoa(iss.Number)
		if !iss.UpdatedAt.IsZero() {
			stamp = iss.UpdatedAt.UTC().Format(time.RFC3339)
		}
		ev := newEv(fmt.Sprintf("issue_ready:%s:%d:%s", fullRepo, iss.Number, stamp), WatchKindIssueReady,
			iss.Number, "", iss.Title, fmt.Sprintf("issue #%d %q labelled %s", iss.Number, iss.Title, w.cfg.Label), iss.URL)
		ev.UpdatedAt = iss.UpdatedAt
		events = append(events, ev)
	}
	return events, nil
}

// TriageKind classifies untrusted external GitHub items for read-only triage.
type TriageKind string

const (
	TriageKindExternalIssue  TriageKind = "external_issue"
	TriageKindExternalForkPR TriageKind = "external_fork_pr"
	TriageKindDependabotPR   TriageKind = "dependabot_pr"
)

// TimelineLister retrieves issue or PR timeline events for label-actor verification.
type TimelineLister interface {
	ListIssueTimeline(ctx context.Context, owner, repo string, number int) ([]gh.TimelineEvent, error)
}

// LabelGateResult captures the fail-closed outcome of VerifyLabelActorGate.
type LabelGateResult struct {
	Allowed   bool      `json:"allowed"`
	Actor     string    `json:"actor,omitempty"`
	ActorType string    `json:"actor_type,omitempty"`
	LabeledAt time.Time `json:"labeled_at,omitempty"`
	Reason    string    `json:"reason"`
}

// VerifyLabelActorGate verifies via the GitHub Issue/PR Timeline API that the
// most recent label event for labelName was applied by a trusted human actor.
// Fails closed on nil clients, API errors, empty timelines, missing events,
// unlabelled state, bots, or untrusted users.
func VerifyLabelActorGate(ctx context.Context, client TimelineLister, repo string, number int, labelName string, trustedActors []string) LabelGateResult {
	owner, repoName, err := bsq.SplitOwnerRepo(repo)
	if err != nil {
		return LabelGateResult{Reason: fmt.Sprintf("invalid repo %q: %v", repo, err)}
	}
	if number <= 0 {
		return LabelGateResult{Reason: fmt.Sprintf("invalid issue/PR number %d", number)}
	}
	wantLabel := strings.TrimSpace(labelName)
	if wantLabel == "" {
		return LabelGateResult{Reason: "trigger label name is empty"}
	}
	if client == nil {
		return LabelGateResult{Reason: "timeline client is nil (fail closed)"}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	events, err := client.ListIssueTimeline(ctx, owner, repoName, number)
	if err != nil {
		return LabelGateResult{Reason: fmt.Sprintf("timeline fetch failed: %v", err)}
	}
	if len(events) == 0 {
		return LabelGateResult{Reason: fmt.Sprintf("empty timeline for %s#%d (fail closed)", repo, number)}
	}

	var found bool
	var latest gh.TimelineEvent
	for _, ev := range events {
		evKind := strings.ToLower(strings.TrimSpace(ev.Event))
		if (evKind != "labeled" && evKind != "unlabeled") || ev.Label == nil || !strings.EqualFold(strings.TrimSpace(ev.Label.Name), wantLabel) {
			continue
		}
		if !found || ev.CreatedAt.IsZero() || latest.CreatedAt.IsZero() || !ev.CreatedAt.Before(latest.CreatedAt) {
			latest, found = ev, true
		}
	}
	if !found {
		return LabelGateResult{Reason: fmt.Sprintf("no timeline label event found for %q on %s#%d", wantLabel, repo, number)}
	}
	if strings.EqualFold(strings.TrimSpace(latest.Event), "unlabeled") {
		return LabelGateResult{Actor: latest.Actor.Login, ActorType: latest.Actor.Type, LabeledAt: latest.CreatedAt, Reason: fmt.Sprintf("most recent timeline event for %q is unlabeled", wantLabel)}
	}
	if !bsq.IsTrustedActor(latest.Actor.Login, latest.Actor.Type, "", owner, trustedActors) {
		return LabelGateResult{Actor: latest.Actor.Login, ActorType: latest.Actor.Type, LabeledAt: latest.CreatedAt, Reason: fmt.Sprintf("label %q applied by untrusted actor %q (type=%q)", wantLabel, latest.Actor.Login, latest.Actor.Type)}
	}
	return LabelGateResult{Allowed: true, Actor: latest.Actor.Login, ActorType: latest.Actor.Type, LabeledAt: latest.CreatedAt, Reason: fmt.Sprintf("label %q verified for trusted actor %q", wantLabel, latest.Actor.Login)}
}

// PRTrustDecision captures the provenance gate verdict for a pull request.
type PRTrustDecision struct {
	Allowed        bool       `json:"allowed"`
	Blocked        bool       `json:"blocked"`
	RequiresTriage bool       `json:"requires_triage"`
	Kind           TriageKind `json:"kind,omitempty"`
	Reason         string     `json:"reason"`
}

// EvaluatePRTrustGate blocks autonomous builder or test execution on untrusted
// fork PRs and Dependabot/bot PRs until explicitly approved by a trusted maintainer.
func EvaluatePRTrustGate(pr gh.GHPullRequest, trustedActors []string) PRTrustDecision {
	if bsq.IsBotActor(pr.AuthorLogin, pr.AuthorType) {
		return PRTrustDecision{Blocked: true, RequiresTriage: true, Kind: TriageKindDependabotPR, Reason: fmt.Sprintf("bot PR author %q (type=%q) requires explicit owner approval", pr.AuthorLogin, pr.AuthorType)}
	}
	headRepo, baseRepo := strings.TrimSpace(pr.HeadRepoFullName), strings.TrimSpace(pr.BaseRepoFullName)
	if pr.IsFork || headRepo == "" || (baseRepo != "" && !strings.EqualFold(headRepo, baseRepo)) {
		return PRTrustDecision{Blocked: true, RequiresTriage: true, Kind: TriageKindExternalForkPR, Reason: fmt.Sprintf("untrusted fork PR (%q -> %q) requires explicit owner approval", headRepo, baseRepo)}
	}
	baseOwner, _, _ := bsq.SplitOwnerRepo(baseRepo)
	if !bsq.IsTrustedActor(pr.AuthorLogin, pr.AuthorType, pr.AuthorAssociation, baseOwner, trustedActors) {
		return PRTrustDecision{Blocked: true, RequiresTriage: true, Kind: TriageKindExternalForkPR, Reason: fmt.Sprintf("untrusted PR author %q requires explicit owner approval", pr.AuthorLogin)}
	}
	return PRTrustDecision{Allowed: true, Reason: "trusted PR provenance verified"}
}

func triageDedupKey(repo string, number int, headSHA string, updatedAt time.Time) string {
	stamp := strings.TrimSpace(headSHA)
	if stamp == "" && !updatedAt.IsZero() {
		stamp = updatedAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("triage:%s#%d:%s", strings.TrimSpace(repo), number, cmp.Or(stamp, "unknown"))
}

func (w *Watcher) checkOrEmitTriage(kind TriageKind, repo string, number int, dedupKey, headSHA, summary string) bool {
	if strings.TrimSpace(w.approvalsDir) == "" || strings.TrimSpace(dedupKey) == "" {
		return false
	}
	store, err := policy.NewApprovalIPCStore(w.approvalsDir, nil)
	if err != nil {
		return false
	}
	defer func() { _ = store.Close() }()
	if rec, ok, err := store.GetRecord(policy.DeterministicApprovalID(dedupKey)); err == nil && ok && rec.ResolvedAt != nil && rec.Approved && policy.IsApprovedDecision(rec.Decision) {
		return true
	}
	if w.opts.DryRun {
		return false
	}
	if w.now != nil {
		store.SetNow(w.now)
	}
	_, _, _ = store.OpenApproval(policy.ApprovalIPCRequest{
		DedupKey: dedupKey, RequestID: fmt.Sprintf("%s#%d", repo, number), Source: "triage",
		Session: w.opts.Session, Pane: "triage", Kind: "escalation",
		Title: fmt.Sprintf("[Triage] Approve %s #%d (%s)?", repo, number, kind), Summary: summary, HeadSHA: headSHA,
	})
	return false
}

func (w *Watcher) allowPR(ctx context.Context, owner, repo string, pr gh.PRItem) bool {
	fullRepo := owner + "/" + repo
	prov, ok := w.source.(WatchProvenanceSource)
	if !ok {
		return false
	}
	ghPR, err := prov.GetPullRequest(ctx, owner, repo, pr.Number)
	if err != nil {
		return false
	}
	decision := EvaluatePRTrustGate(ghPR, w.cfg.TrustedActors)
	if decision.Allowed || VerifyLabelActorGate(ctx, prov, fullRepo, pr.Number, w.cfg.Label, w.cfg.TrustedActors).Allowed {
		return true
	}
	headSHA := cmp.Or(strings.TrimSpace(ghPR.HeadSHA), strings.TrimSpace(pr.HeadRefOid))
	updatedAt := ghPR.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = pr.UpdatedAt
	}
	return w.checkOrEmitTriage(decision.Kind, fullRepo, pr.Number, triageDedupKey(fullRepo, pr.Number, headSHA, updatedAt), headSHA, decision.Reason)
}

func (w *Watcher) allowIssue(ctx context.Context, owner, repo string, iss gh.IssueItem) bool {
	fullRepo := owner + "/" + repo
	tl, _ := w.source.(TimelineLister)
	gate := VerifyLabelActorGate(ctx, tl, fullRepo, iss.Number, w.cfg.Label, w.cfg.TrustedActors)
	if gate.Allowed {
		return true
	}
	return w.checkOrEmitTriage(TriageKindExternalIssue, fullRepo, iss.Number, triageDedupKey(fullRepo, iss.Number, "", iss.UpdatedAt), "", gate.Reason)
}

func (w *Watcher) handleEvent(ctx context.Context, ev WatchEvent) WatchOutcome {
	outcome := WatchOutcome{EventKey: ev.EventKey, Kind: ev.Kind, Repo: ev.Repo, Number: ev.Number, HeadSHA: ev.HeadSHA}
	if w.opts.DryRun {
		outcome.Status = "dry_run"
		return outcome
	}
	// Defence-in-depth trust gate before any autonomous worker dispatch.
	if (ev.Kind == WatchKindIssueReady && !w.allowIssue(ctx, ev.Owner, ev.RepoName, gh.IssueItem{Number: ev.Number, Title: ev.Title, URL: ev.URL, UpdatedAt: ev.UpdatedAt})) ||
		((ev.Kind == WatchKindCheckSuiteFailed || ev.Kind == WatchKindPRReviewComment) && !w.allowPR(ctx, ev.Owner, ev.RepoName, gh.PRItem{Number: ev.Number, Title: ev.Title, HeadRefOid: ev.HeadSHA, URL: ev.URL, UpdatedAt: ev.UpdatedAt})) {
		outcome.Status = "blocked_untrusted"
		return outcome
	}

	w.recordLedgerEvent(ledger.EventWatchEvent, ledger.WatchEventPayload{
		EventKey: ev.EventKey, Kind: string(ev.Kind), Repo: ev.Repo, Number: ev.Number, HeadSHA: ev.HeadSHA, Outcome: "observed",
	})
	wtDir := filepath.Join(bsq.StateWorktreesDir(w.getenv), "watch-"+sanitiseWatchSlug(ev.EventKey))
	dispRes, err := w.dispatcher.Dispatch(ctx, WatchDispatchRequest{
		Repo: ev.Repo, Workdir: w.opts.Workdir, Event: ev, Prompt: buildWatchPrompt(ev), WorktreeDir: wtDir, DryRun: w.opts.DryRun,
	})
	if err != nil {
		outcome.Status, outcome.Error = "error", err.Error()
		w.recordLedgerEvent(ledger.EventWatchDispatched, ledger.WatchEventPayload{
			EventKey: ev.EventKey, Kind: string(ev.Kind), Repo: ev.Repo, Number: ev.Number, HeadSHA: ev.HeadSHA, Outcome: "error", Error: err.Error(),
		})
		return outcome
	}

	prNumber := dispRes.PRNumber
	if prNumber <= 0 && (ev.Kind == WatchKindCheckSuiteFailed || ev.Kind == WatchKindPRReviewComment) {
		prNumber = ev.Number
	}
	headSHA := cmp.Or(strings.TrimSpace(dispRes.HeadSHA), ev.HeadSHA)
	outcome.PRNumber, outcome.HeadSHA, outcome.Status = prNumber, headSHA, "dispatched"
	w.recordLedgerEvent(ledger.EventWatchDispatched, ledger.WatchEventPayload{
		EventKey: ev.EventKey, Kind: string(ev.Kind), Repo: ev.Repo, Number: ev.Number, HeadSHA: headSHA, Outcome: "dispatched", PRNumber: prNumber,
	})

	if prNumber > 0 && w.verifier != nil {
		receipt, verifyErr := w.verifier.VerifyPR(ctx, WatchVerifyRequest{
			Workdir: w.opts.Workdir, PRNumber: prNumber, TaskID: ev.EventKey,
			MergePolicy: w.opts.MergePolicy, DryRun: w.opts.DryRun, Session: w.opts.Session,
			Getenv: w.getenv, Now: w.now,
		})
		headSHA = cmp.Or(receipt.HeadSHA, headSHA)
		outcome.HeadSHA = headSHA
		if buzzKind, shouldBuzz := shouldBuzzForReceipt(receipt); shouldBuzz && w.notifier != nil {
			summary := cmp.Or(receipt.EscalationCard, fmt.Sprintf("PR #%d (%s): %s", prNumber, ev.Repo, buzzKind))
			if w.notifier.Notify(ctx, WatchNotification{
				EventKey: ev.EventKey, Repo: ev.Repo, PRNumber: prNumber, HeadSHA: headSHA, Kind: buzzKind, Summary: summary,
			}) == nil {
				outcome.Buzzed, outcome.BuzzKind, outcome.Status = true, buzzKind, "buzzed"
			}
		} else if verifyErr == nil && receipt.Merged {
			outcome.Status = "verified"
		}
	}
	return outcome
}

func shouldBuzzForReceipt(r WatchVerifyReceipt) (kind string, buzz bool) {
	status, verdict, ci := strings.ToLower(strings.TrimSpace(r.Status)), strings.ToUpper(strings.TrimSpace(r.CriticVerdict)), strings.ToLower(strings.TrimSpace(r.CIStatus))
	if r.Bounces >= int(bsq.DefaultVerifyLandMaxBounces) || (strings.Contains(status, "escalated") && verdict != "PASS") || status == "bounced_max" {
		return "k3_escalation", true
	}
	if !r.Merged && verdict == "PASS" && (ci == "green" || ci == "pass" || status == "escalated_for_approval" || status == "awaiting_approval") {
		return "face_id_signoff", true
	}
	return "", false
}

func isFailedCheckConclusion(conclusion string) bool {
	switch strings.ToLower(strings.TrimSpace(conclusion)) {
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure":
		return true
	}
	return false
}

func sanitiseWatchSlug(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
		if b.Len() >= 64 {
			break
		}
	}
	return cmp.Or(b.String(), "event")
}

func buildWatchPrompt(ev WatchEvent) string {
	switch ev.Kind {
	case WatchKindCheckSuiteFailed:
		return fmt.Sprintf("Fix failing CI check on %s PR #%d (%s): %s. Push a fix and update the PR.", ev.Repo, ev.Number, ev.HeadSHA, ev.Summary)
	case WatchKindPRReviewComment:
		return fmt.Sprintf("Address PR review comment on %s PR #%d: %s (%s). Push a fix and reply.", ev.Repo, ev.Number, ev.Summary, ev.URL)
	case WatchKindIssueReady:
		return fmt.Sprintf("Implement GitHub issue #%d on %s (%s): %s. Open a PR referencing #%d.", ev.Number, ev.Repo, ev.Title, ev.URL, ev.Number)
	default:
		return fmt.Sprintf("Handle watch event %s on %s: %s", ev.EventKey, ev.Repo, ev.Summary)
	}
}

func defaultWatchGitHubSource(workdir string, getenv func(string) string, repos []string) WatchGitHubSource {
	if cfg, ok, err := gh.ResolveGHAppConfig(workdir, getenv); ok && err == nil {
		return &ghClientWatchSource{GHClient: gh.NewGHClient(cfg.APIBaseURL, gh.NewGHAppTokenSource(cfg).For("watch", repos...), nil)}
	}
	return &ghCLIWatchSource{workdir: workdir}
}

type ghClientWatchSource struct{ *gh.GHClient }

func (s *ghClientWatchSource) ListOpenPRs(ctx context.Context, owner, repo string) ([]gh.PRItem, error) {
	return s.GHClient.ListPullRequests(ctx, owner, repo, "open", 50)
}

type ghCLIWatchSource struct{ workdir string }

func (s *ghCLIWatchSource) runGHJSON(ctx context.Context, dst any, args ...string) error {
	out, err := gh.RunGHOutput(ctx, gh.GHExecOptions{Workdir: s.workdir}, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, dst)
}

func (s *ghCLIWatchSource) ListOpenPRs(ctx context.Context, owner, repo string) ([]gh.PRItem, error) {
	var prs []gh.PRItem
	return prs, s.runGHJSON(ctx, &prs, "pr", "list", "--repo", owner+"/"+repo, "--state", "open", "--limit", "50", "--json", "number,title,url,headRefName,headRefOid,baseRefName,state,updatedAt")
}

func (s *ghCLIWatchSource) ListRecentFailedCheckRuns(ctx context.Context, owner, repo string) ([]gh.GHCheckRun, error) {
	var payload struct {
		CheckRuns []gh.GHCheckRun `json:"check_runs"`
	}
	if err := s.runGHJSON(ctx, &payload, "api", fmt.Sprintf("repos/%s/%s/commits/HEAD/check-runs?per_page=100", owner, repo)); err != nil {
		return nil, err
	}
	var failed []gh.GHCheckRun
	for _, r := range payload.CheckRuns {
		if isFailedCheckConclusion(r.Conclusion) {
			failed = append(failed, r)
		}
	}
	return failed, nil
}

func (s *ghCLIWatchSource) ListCheckSuites(ctx context.Context, owner, repo, ref string) ([]gh.GHCheckSuite, error) {
	var payload struct {
		CheckSuites []gh.GHCheckSuite `json:"check_suites"`
	}
	return payload.CheckSuites, s.runGHJSON(ctx, &payload, "api", fmt.Sprintf("repos/%s/%s/commits/%s/check-suites?per_page=100", owner, repo, ref))
}

func (s *ghCLIWatchSource) ListPRReviewComments(ctx context.Context, owner, repo string, number int) ([]gh.GHReviewComment, error) {
	var raw []struct {
		ID        int64     `json:"id"`
		Path      string    `json:"path"`
		Line      int       `json:"line"`
		Body      string    `json:"body"`
		HTMLURL   string    `json:"html_url"`
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := s.runGHJSON(ctx, &raw, "api", fmt.Sprintf("repos/%s/%s/pulls/%d/comments?per_page=100", owner, repo, number)); err != nil {
		return nil, err
	}
	out := make([]gh.GHReviewComment, len(raw))
	for i, r := range raw {
		out[i] = gh.GHReviewComment{ID: r.ID, Path: r.Path, Line: r.Line, Body: r.Body, HTMLURL: r.HTMLURL, UserLogin: r.User.Login, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	}
	return out, nil
}

func (s *ghCLIWatchSource) ListIssues(ctx context.Context, owner, repo string, opts gh.GHIssueListOpts) ([]gh.IssueItem, error) {
	args := []string{"issue", "list", "--repo", owner + "/" + repo, "--state", "open", "--limit", "50", "--json", "number,title,url,labels,state,updatedAt"}
	for _, lbl := range opts.Labels {
		if t := strings.TrimSpace(lbl); t != "" {
			args = append(args, "--label", t)
		}
	}
	var issues []gh.IssueItem
	return issues, s.runGHJSON(ctx, &issues, args...)
}

func (s *ghCLIWatchSource) ListIssueTimeline(ctx context.Context, owner, repo string, number int) ([]gh.TimelineEvent, error) {
	return gh.ListIssueTimelineViaGHCLI(ctx, s.workdir, owner, repo, number)
}

func (s *ghCLIWatchSource) GetPullRequest(ctx context.Context, owner, repo string, number int) (gh.GHPullRequest, error) {
	if err := gh.ValidateOwnerRepo(owner, repo); err != nil {
		return gh.GHPullRequest{}, err
	}
	if number <= 0 {
		return gh.GHPullRequest{}, fmt.Errorf("invalid pull request number %d", number)
	}
	var raw gh.RawGHPullRequest
	if err := s.runGHJSON(ctx, &raw, "api", "-H", "Accept: "+gh.GHClientAcceptHeader, fmt.Sprintf("repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)); err != nil {
		return gh.GHPullRequest{}, err
	}
	return raw.ToGHPullRequest(), nil
}

type defaultWatchDispatcher struct {
	workdir string
	getenv  func(string) string
}

func (d *defaultWatchDispatcher) Dispatch(ctx context.Context, req WatchDispatchRequest) (WatchDispatchResult, error) {
	if req.DryRun {
		return WatchDispatchResult{Summary: "dry-run"}, nil
	}
	wtDir := cmp.Or(req.WorktreeDir, filepath.Join(bsq.StateWorktreesDir(d.getenv), "watch-"+sanitiseWatchSlug(req.Event.EventKey)))
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		return WatchDispatchResult{}, fmt.Errorf("create worktrees dir: %w", err)
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", d.workdir, "worktree", "add", "--detach", wtDir, "HEAD").CombinedOutput(); err != nil {
		return WatchDispatchResult{}, fmt.Errorf("create detached worktree: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	defer func() {
		_ = exec.Command("git", "-C", d.workdir, "worktree", "remove", "--force", wtDir).Run()
		_ = os.RemoveAll(wtDir)
	}()

	cmd := exec.CommandContext(ctx, bsq.ResolveSelfBin(""), "up", "--runtime", "headless", "--backend", "acp", "--prompt", req.Prompt, wtDir)
	cmd.Dir = wtDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return WatchDispatchResult{}, fmt.Errorf("headless acp dispatch: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return WatchDispatchResult{WorktreePath: wtDir, Summary: strings.TrimSpace(string(out))}, nil
}

type ledgerWatchNotifier struct {
	ledgerDir, session string
	now                func() time.Time
}

func (n *ledgerWatchNotifier) Notify(_ context.Context, note WatchNotification) error {
	return appendWatchLedger(n.ledgerDir, n.session, n.now, ledger.FsyncAlways, ledger.EventEscalationOpened, note.EventKey, ledger.EscalationInfo{
		ID: note.EventKey, Pane: "watch", Reason: note.Summary, Kind: note.Kind, HeadSHA: note.HeadSHA, PRNumber: note.PRNumber, Summary: note.Summary,
	})
}
