package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

type stubWatchSource struct {
	prs         []gh.PRItem
	failedRuns  []gh.GHCheckRun
	suitesBySHA map[string][]gh.GHCheckSuite
	comments    map[int][]gh.GHReviewComment
	issues      []gh.IssueItem
	timelines   map[int][]gh.TimelineEvent
	timelineErr map[int]error
	prDetails   map[int]gh.GHPullRequest
}

func (s *stubWatchSource) ListOpenPRs(_ context.Context, _, _ string) ([]gh.PRItem, error) {
	return s.prs, nil
}

func (s *stubWatchSource) ListRecentFailedCheckRuns(_ context.Context, _, _ string) ([]gh.GHCheckRun, error) {
	return s.failedRuns, nil
}

func (s *stubWatchSource) ListCheckSuites(_ context.Context, _, _, ref string) ([]gh.GHCheckSuite, error) {
	return s.suitesBySHA[ref], nil
}

func (s *stubWatchSource) ListPRReviewComments(_ context.Context, _, _ string, number int) ([]gh.GHReviewComment, error) {
	return s.comments[number], nil
}

func (s *stubWatchSource) ListIssues(_ context.Context, _, _ string, _ gh.GHIssueListOpts) ([]gh.IssueItem, error) {
	return s.issues, nil
}

func (s *stubWatchSource) ListIssueTimeline(_ context.Context, owner, _ string, number int) ([]gh.TimelineEvent, error) {
	if s.timelineErr != nil {
		if err, ok := s.timelineErr[number]; ok {
			return nil, err
		}
	}
	if s.timelines != nil {
		if tl, ok := s.timelines[number]; ok {
			return tl, nil
		}
	}
	// Default fixture for existing tests: repo owner applied bsq:ready.
	return []gh.TimelineEvent{
		{
			Event: "labeled",
			Actor: gh.TimelineActor{Login: owner, Type: "User"},
			Label: &gh.TimelineLabel{Name: bsq.DefaultWatchLabel},
		},
	}, nil
}

func (s *stubWatchSource) GetPullRequest(_ context.Context, owner, repo string, number int) (gh.GHPullRequest, error) {
	if s.prDetails != nil {
		if pr, ok := s.prDetails[number]; ok {
			return pr, nil
		}
	}
	// Default fixture for existing tests: same-repo PR authored by repo owner.
	full := owner + "/" + repo
	for _, p := range s.prs {
		if p.Number == number {
			return gh.GHPullRequest{
				Number:            p.Number,
				Title:             p.Title,
				HTMLURL:           p.URL,
				HeadRef:           p.HeadRefName,
				HeadSHA:           p.HeadRefOid,
				BaseRef:           p.BaseRefName,
				HeadRepoFullName:  full,
				BaseRepoFullName:  full,
				IsFork:            false,
				AuthorLogin:       owner,
				AuthorType:        "User",
				AuthorAssociation: "OWNER",
				UpdatedAt:         p.UpdatedAt,
			}, nil
		}
	}
	return gh.GHPullRequest{
		Number:            number,
		HeadRepoFullName:  full,
		BaseRepoFullName:  full,
		AuthorLogin:       owner,
		AuthorType:        "User",
		AuthorAssociation: "OWNER",
	}, nil
}

type stubWatchDispatcher struct {
	mu       sync.Mutex
	requests []WatchDispatchRequest
	inFlight atomic.Int32
	maxSeen  atomic.Int32
	delay    time.Duration
	prNum    int
}

func (d *stubWatchDispatcher) Dispatch(_ context.Context, req WatchDispatchRequest) (WatchDispatchResult, error) {
	cur := d.inFlight.Add(1)
	for {
		prev := d.maxSeen.Load()
		if cur <= prev || d.maxSeen.CompareAndSwap(prev, cur) {
			break
		}
	}
	if d.delay > 0 {
		time.Sleep(d.delay)
	}
	d.inFlight.Add(-1)

	d.mu.Lock()
	d.requests = append(d.requests, req)
	d.mu.Unlock()

	pr := d.prNum
	if pr == 0 && (req.Event.Kind == WatchKindCheckSuiteFailed || req.Event.Kind == WatchKindPRReviewComment) {
		pr = req.Event.Number
	}
	return WatchDispatchResult{PRNumber: pr, HeadSHA: req.Event.HeadSHA, Summary: "ok"}, nil
}

type stubWatchVerifier struct {
	receipt WatchVerifyReceipt
	err     error
}

func (v stubWatchVerifier) VerifyPR(_ context.Context, opts WatchVerifyRequest) (WatchVerifyReceipt, error) {
	r := v.receipt
	if r.PR == 0 {
		r.PR = opts.PRNumber
	}
	return r, v.err
}

type stubWatchNotifier struct {
	mu    sync.Mutex
	notes []WatchNotification
}

func (n *stubWatchNotifier) Notify(_ context.Context, note WatchNotification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notes = append(n.notes, note)
	return nil
}

func TestWatchAllEventClassesAndLedgerDeduplication(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	src := &stubWatchSource{
		prs: []gh.PRItem{
			{Number: 12, Title: "Fix bug", HeadRefOid: "sha-12", URL: "https://github.com/o/r/pull/12"},
		},
		failedRuns: []gh.GHCheckRun{
			{ID: 101, Name: "go-test", Conclusion: "failure", HeadSHA: "sha-12", HTMLURL: "https://github.com/o/r/runs/101"},
		},
		suitesBySHA: map[string][]gh.GHCheckSuite{
			"sha-12": {{ID: 202, Conclusion: "timed_out", HeadSHA: "sha-12"}},
		},
		comments: map[int][]gh.GHReviewComment{
			12: {{ID: 303, Path: "main.go", Line: 10, UserLogin: "alice", Body: "nit"}},
		},
		issues: []gh.IssueItem{
			{Number: 77, Title: "Add feature", UpdatedAt: now},
		},
	}

	disp := &stubWatchDispatcher{prNum: 12}
	verifier := stubWatchVerifier{
		receipt: WatchVerifyReceipt{
			PR:            12,
			HeadSHA:       "sha-12",
			CriticVerdict: "PASS",
			CIStatus:      "green",
			Status:        "escalated_for_approval",
			Merged:        false,
		},
	}

	w, err := NewWatcher(WatchOptions{
		Workdir:       dir,
		Repos:         []string{"o/r"},
		MaxConcurrent: 2,
		Source:        src,
		Dispatcher:    disp,
		Verifier:      verifier,
		Now:           func() time.Time { return now },
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	sum, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce: %v", err)
	}
	if sum.Observed != 4 || sum.Dispatched != 4 || sum.Buzzed != 4 || sum.Errors != 0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if sum.Buzzed != 4 {
		t.Fatalf("expected 4 selective buzzes, got %d", sum.Buzzed)
	}

	// Verify ledger contains EventWatchEvent, EventWatchDispatched, and EventEscalationOpened.
	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(dir, ".bsq"), DisableAutoCompact: true})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	envs, _, err := store.ReadAll()
	_ = store.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var watchEvents, watchDispatched, escalations int
	for _, env := range envs {
		switch env.Type {
		case ledger.EventWatchEvent:
			watchEvents++
		case ledger.EventWatchDispatched:
			watchDispatched++
		case ledger.EventEscalationOpened:
			escalations++
			var info ledger.EscalationInfo
			if err := json.Unmarshal(env.Payload, &info); err != nil {
				t.Fatalf("unmarshal escalation: %v", err)
			}
			if info.Kind != "face_id_signoff" || info.PRNumber != 12 || info.HeadSHA != "sha-12" {
				t.Fatalf("unexpected escalation payload: %+v", info)
			}
		}
	}
	if watchEvents != 4 || watchDispatched != 4 || escalations != 4 {
		t.Fatalf("unexpected ledger counts: watch=%d dispatched=%d esc=%d", watchEvents, watchDispatched, escalations)
	}

	// Restart a fresh Watcher on the same directory: must replay ledger and skip all 4 duplicates.
	disp2 := &stubWatchDispatcher{}
	w2, err := NewWatcher(WatchOptions{
		Workdir:    dir,
		Repos:      []string{"o/r"},
		Source:     src,
		Dispatcher: disp2,
		Verifier:   verifier,
		Now:        func() time.Time { return now },
		Getenv:     func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher restart: %v", err)
	}
	sum2, err := w2.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce after restart: %v", err)
	}
	if sum2.Observed != 4 || sum2.SkippedDup != 4 || len(disp2.requests) != 0 {
		t.Fatalf("expected 4 skipped duplicates after restart, got %+v (dispatched=%d)", sum2, len(disp2.requests))
	}
}

func TestWatchConcurrencySemaphoreAndDryRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	issues := make([]gh.IssueItem, 0, 5)
	for i := 1; i <= 5; i++ {
		issues = append(issues, gh.IssueItem{Number: i, Title: "Task", UpdatedAt: now})
	}
	src := &stubWatchSource{issues: issues}

	// Dry-run must not dispatch or write EventWatchDispatched.
	dispDry := &stubWatchDispatcher{}
	notifDry := &stubWatchNotifier{}
	wDry, err := NewWatcher(WatchOptions{
		Workdir:       dir,
		Repos:         []string{"o/r"},
		MaxConcurrent: 2,
		DryRun:        true,
		Source:        src,
		Dispatcher:    dispDry,
		Notifier:      notifDry,
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher dry-run: %v", err)
	}
	sumDry, err := wDry.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce dry-run: %v", err)
	}
	if sumDry.Observed != 5 || len(dispDry.requests) != 0 || len(notifDry.notes) != 0 {
		t.Fatalf("dry-run should not dispatch or notify: %+v", sumDry)
	}

	// Live run with MaxConcurrent=2 must cap concurrent dispatches at <= 2.
	dispLive := &stubWatchDispatcher{delay: 15 * time.Millisecond}
	wLive, err := NewWatcher(WatchOptions{
		Workdir:       t.TempDir(),
		Repos:         []string{"o/r"},
		MaxConcurrent: 2,
		Source:        src,
		Dispatcher:    dispLive,
		Verifier:      stubWatchVerifier{receipt: WatchVerifyReceipt{Merged: true}},
		Notifier:      notifDry,
		Getenv:        func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher live: %v", err)
	}
	if _, err := wLive.RunWatchOnce(context.Background()); err != nil {
		t.Fatalf("RunWatchOnce live: %v", err)
	}
	if dispLive.maxSeen.Load() > 2 {
		t.Fatalf("semaphore exceeded MaxConcurrent=2: maxSeen=%d", dispLive.maxSeen.Load())
	}
	// Merged PRs must NOT buzz the PWA.
	if len(notifDry.notes) != 0 {
		t.Fatalf("expected zero buzzes for merged PRs, got %+v", notifDry.notes)
	}
}

func TestWatchSelectiveBuzzRuleK3AndLoopCancellation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		receipt  WatchVerifyReceipt
		wantKind string
		wantBuzz bool
	}{
		{
			name:     "verified green awaiting Face ID",
			receipt:  WatchVerifyReceipt{CriticVerdict: "PASS", CIStatus: "green", Status: "escalated_for_approval", Merged: false},
			wantKind: "face_id_signoff",
			wantBuzz: true,
		},
		{
			name:     "K=3 escalation",
			receipt:  WatchVerifyReceipt{CriticVerdict: "FAIL", Bounces: 3, Status: "bounced_max"},
			wantKind: "k3_escalation",
			wantBuzz: true,
		},
		{
			name:     "merged silently under auto",
			receipt:  WatchVerifyReceipt{CriticVerdict: "PASS", CIStatus: "green", Status: "merged", Merged: true},
			wantKind: "",
			wantBuzz: false,
		},
		{
			name:     "in progress bounce 1",
			receipt:  WatchVerifyReceipt{CriticVerdict: "FAIL", Bounces: 1, Status: "in_progress"},
			wantKind: "",
			wantBuzz: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, buzz := shouldBuzzForReceipt(tc.receipt)
			if buzz != tc.wantBuzz || kind != tc.wantKind {
				t.Fatalf("shouldBuzzForReceipt(%+v) = (%q, %v), want (%q, %v)", tc.receipt, kind, buzz, tc.wantKind, tc.wantBuzz)
			}
		})
	}

	// Verify RunWatchLoop exits cleanly on context cancellation.
	w, err := NewWatcher(WatchOptions{
		Workdir:    t.TempDir(),
		Repos:      []string{"o/r"},
		Interval:   10 * time.Millisecond,
		Source:     &stubWatchSource{},
		Dispatcher: &stubWatchDispatcher{},
		Getenv:     func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel()
	if err := w.RunWatchLoop(ctx); err == nil {
		t.Fatal("expected context deadline error from RunWatchLoop")
	}
}

func TestWatchTrustedActorGate_RejectsUntrustedAndForkAndRoutesToTriage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	src := &stubWatchSource{
		prs: []gh.PRItem{
			{Number: 51, Title: "External fork PR", HeadRefOid: "sha-fork", URL: "https://github.com/o/r/pull/51", UpdatedAt: now},
			{Number: 52, Title: "Bump stdlib", HeadRefOid: "sha-dep", URL: "https://github.com/o/r/pull/52", UpdatedAt: now},
		},
		failedRuns: []gh.GHCheckRun{
			{ID: 1, Name: "test", Conclusion: "failure", HeadSHA: "sha-fork"},
			{ID: 2, Name: "test", Conclusion: "failure", HeadSHA: "sha-dep"},
		},
		issues: []gh.IssueItem{
			{Number: 61, Title: "Spoofed issue", UpdatedAt: now},
			{Number: 62, Title: "Bot labelled issue", UpdatedAt: now},
			{Number: 63, Title: "Timeline error issue", UpdatedAt: now},
		},
		prDetails: map[int]gh.GHPullRequest{
			51: {
				Number:           51,
				Title:            "External fork PR",
				HeadSHA:          "sha-fork",
				HeadRepoFullName: "attacker/r",
				BaseRepoFullName: "o/r",
				IsFork:           true,
				AuthorLogin:      "attacker",
				AuthorType:       "User",
				UpdatedAt:        now,
			},
			52: {
				Number:           52,
				Title:            "Bump stdlib",
				HeadSHA:          "sha-dep",
				HeadRepoFullName: "o/r",
				BaseRepoFullName: "o/r",
				IsFork:           false,
				AuthorLogin:      "dependabot[bot]",
				AuthorType:       "Bot",
				UpdatedAt:        now,
			},
		},
		timelines: map[int][]gh.TimelineEvent{
			51: {}, // no maintainer label
			52: {}, // no maintainer label
			61: {{Event: "labeled", Actor: gh.TimelineActor{Login: "external-user", Type: "User"}, Label: &gh.TimelineLabel{Name: bsq.DefaultWatchLabel}}},
			62: {{Event: "labeled", Actor: gh.TimelineActor{Login: "github-actions[bot]", Type: "Bot"}, Label: &gh.TimelineLabel{Name: bsq.DefaultWatchLabel}}},
		},
		timelineErr: map[int]error{
			63: os.ErrNotExist,
		},
	}

	disp := &stubWatchDispatcher{}
	w, err := NewWatcher(WatchOptions{
		Workdir:    dir,
		Repos:      []string{"o/r"},
		Source:     src,
		Dispatcher: disp,
		Now:        func() time.Time { return now },
		Getenv:     func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	sum, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce: %v", err)
	}
	if sum.Observed != 0 || sum.Dispatched != 0 || len(disp.requests) != 0 {
		t.Fatalf("expected 0 dispatches for untrusted items, got sum=%+v requests=%d", sum, len(disp.requests))
	}

	// Verify read-only triage opened pending approval cards in ApprovalIPCStore.
	store, err := policy.NewApprovalIPCStore(filepath.Join(dir, ".bsq", "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	store.SetNow(func() time.Time { return now })
	pending, err := store.ListPending()
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 5 {
		t.Fatalf("expected 5 durable triage approval cards, got %d", len(pending))
	}
}

type stubTimelineLister struct {
	events []gh.TimelineEvent
	err    error
}

func (s stubTimelineLister) ListIssueTimeline(_ context.Context, _, _ string, _ int) ([]gh.TimelineEvent, error) {
	return s.events, s.err
}

func TestVerifyLabelActorGate_FailClosedCases(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		client  TimelineLister
		trusted []string
		wantOK  bool
	}{
		{name: "nil client fails closed", client: nil, trusted: []string{"alice"}, wantOK: false},
		{name: "timeline api error fails closed", client: stubTimelineLister{err: errors.New("api 500")}, trusted: []string{"alice"}, wantOK: false},
		{name: "empty timeline fails closed", client: stubTimelineLister{events: nil}, trusted: []string{"alice"}, wantOK: false},
		{
			name:    "untrusted user label rejected",
			client:  stubTimelineLister{events: []gh.TimelineEvent{{Event: "labeled", Actor: gh.TimelineActor{Login: "random-contributor", Type: "User"}, Label: &gh.TimelineLabel{Name: "bsq:ready"}, CreatedAt: now}}},
			trusted: []string{"alice"},
			wantOK:  false,
		},
		{
			name:    "bot label rejected even if listed",
			client:  stubTimelineLister{events: []gh.TimelineEvent{{Event: "labeled", Actor: gh.TimelineActor{Login: "github-actions[bot]", Type: "Bot"}, Label: &gh.TimelineLabel{Name: "bsq:ready"}, CreatedAt: now}}},
			trusted: []string{"github-actions[bot]"},
			wantOK:  false,
		},
		{
			name: "most recent unlabeled fails closed",
			client: stubTimelineLister{events: []gh.TimelineEvent{
				{Event: "labeled", Actor: gh.TimelineActor{Login: "alice", Type: "User"}, Label: &gh.TimelineLabel{Name: "bsq:ready"}, CreatedAt: now},
				{Event: "unlabeled", Actor: gh.TimelineActor{Login: "alice", Type: "User"}, Label: &gh.TimelineLabel{Name: "bsq:ready"}, CreatedAt: now.Add(time.Minute)},
			}},
			trusted: []string{"alice"},
			wantOK:  false,
		},
		{
			name:    "trusted human label allowed",
			client:  stubTimelineLister{events: []gh.TimelineEvent{{Event: "labeled", Actor: gh.TimelineActor{Login: "alice", Type: "User"}, Label: &gh.TimelineLabel{Name: "bsq:ready"}, CreatedAt: now}}},
			trusted: []string{"alice"},
			wantOK:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := VerifyLabelActorGate(context.Background(), tc.client, "org/repo", 42, "bsq:ready", tc.trusted)
			if res.Allowed != tc.wantOK {
				t.Fatalf("VerifyLabelActorGate() Allowed=%v, want %v (reason=%q)", res.Allowed, tc.wantOK, res.Reason)
			}
		})
	}
}

func TestEvaluatePRTrustGate_ForkBotAndTrustedCases(t *testing.T) {
	t.Parallel()

	// Fork PR must be blocked even if author is in trustedActors.
	forkTrusted := gh.GHPullRequest{
		Number:           10,
		AuthorLogin:      "trusted",
		AuthorType:       "User",
		HeadRepoFullName: "trusted/repo",
		BaseRepoFullName: "org/repo",
		IsFork:           true,
	}
	if d := EvaluatePRTrustGate(forkTrusted, []string{"trusted"}); d.Allowed || !d.Blocked || d.Kind != TriageKindExternalForkPR {
		t.Fatalf("expected fork PR from trusted actor to be blocked, got %+v", d)
	}

	// Fork PR from untrusted actor.
	forkUntrusted := gh.GHPullRequest{
		Number:           11,
		AuthorLogin:      "attacker",
		AuthorType:       "User",
		HeadRepoFullName: "attacker/repo",
		BaseRepoFullName: "org/repo",
		IsFork:           true,
	}
	if d := EvaluatePRTrustGate(forkUntrusted, []string{"trusted"}); d.Allowed || !d.Blocked || d.Kind != TriageKindExternalForkPR {
		t.Fatalf("expected fork PR from untrusted actor to be blocked, got %+v", d)
	}

	// Missing head repo fails closed.
	nilHead := gh.GHPullRequest{Number: 12, AuthorLogin: "org", AuthorType: "User", BaseRepoFullName: "org/repo"}
	if d := EvaluatePRTrustGate(nilHead, nil); d.Allowed || !d.Blocked || d.Kind != TriageKindExternalForkPR {
		t.Fatalf("expected missing head repo PR to be blocked, got %+v", d)
	}

	// Bot PR blocked even if allowlisted.
	botPR := gh.GHPullRequest{
		Number:           13,
		AuthorLogin:      "dependabot[bot]",
		AuthorType:       "Bot",
		HeadRepoFullName: "org/repo",
		BaseRepoFullName: "org/repo",
	}
	if d := EvaluatePRTrustGate(botPR, []string{"dependabot[bot]"}); d.Allowed || !d.Blocked || d.Kind != TriageKindDependabotPR {
		t.Fatalf("expected bot PR to be blocked, got %+v", d)
	}

	// Untrusted same-repo PR author blocked.
	untrustedAuthor := gh.GHPullRequest{
		Number:           14,
		AuthorLogin:      "random-user",
		AuthorType:       "User",
		HeadRepoFullName: "org/repo",
		BaseRepoFullName: "org/repo",
	}
	if d := EvaluatePRTrustGate(untrustedAuthor, []string{"trusted-dev"}); d.Allowed || !d.Blocked {
		t.Fatalf("expected untrusted PR author to be blocked, got %+v", d)
	}

	// Trusted human maintainer on same-repo PR allowed.
	trustedPR := gh.GHPullRequest{
		Number:           15,
		AuthorLogin:      "trusted-dev",
		AuthorType:       "User",
		HeadRepoFullName: "org/repo",
		BaseRepoFullName: "org/repo",
	}
	if d := EvaluatePRTrustGate(trustedPR, []string{"trusted-dev"}); !d.Allowed || d.Blocked {
		t.Fatalf("expected trusted PR to be allowed, got %+v", d)
	}
}

func TestWatcherRunWatchOnce_DeadmanCIGreenWake(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox"},
		sessions: map[string][]bsq.RexSessionInfo{
			"proxmox": {{SessionID: "s:1", Label: "BS-Core"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"proxmox": {
				"BS-Core": {Session: "BS-Core", Project: "Alpha", Repos: []string{"org/core"}},
			},
		},
		views: map[string]bsq.RexViewResponse{
			"proxmox/BS-Core": makeTestView("s:1", map[string]string{
				"orchestrator": "blk:orch",
				"agents":       "blk:agents",
				"prs":          "blk:prs",
			}),
		},
		blockMethod: map[string][]byte{
			"proxmox/BS-Core/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"waiting","msg":"waiting"}]}`),
		},
		captures: map[string]string{
			"proxmox/BS-Core/blk:orch": "> \n",
			"proxmox/BS-Core/prs":      "OPEN PULL REQUESTS (1)\n",
		},
	}

	src := &stubWatchSource{
		prs: []gh.PRItem{{Number: 77, Title: "Fix", HeadRefOid: "sha77", UpdatedAt: now}},
		suitesBySHA: map[string][]gh.GHCheckSuite{
			"sha77": {{ID: 1, Status: "completed", Conclusion: "success", UpdatedAt: now}},
		},
	}

	w, err := NewWatcher(WatchOptions{
		Workdir:           t.TempDir(),
		LedgerDir:         t.TempDir(),
		Repos:             []string{"org/core"},
		Source:            src,
		Dispatcher:        &stubWatchDispatcher{},
		FleetWakeSweep:    true,
		FleetWakeProject:  "Alpha",
		FleetWakeRunner:   runner,
		FleetWakeStateDir: stateDir,
		FleetWakeBoardDir: boardDir,
		Getenv:            func(string) string { return "" },
		Now:               func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	// T=0: PR #77 is green, 0 active workers, 0s elapsed -> no wake yet.
	sum, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce T=0: %v", err)
	}
	if sum.DeadmanWoken != 0 || len(runner.sent) != 0 {
		t.Fatalf("expected 0 deadman wakes at T=0, got sum=%+v sent=%+v", sum, runner.sent)
	}

	// T=+3m05s: PR #77 has been green with 0 active workers > 3m -> wake CoS once.
	now = now.Add(3*time.Minute + 5*time.Second)
	sum, err = w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce T=+3m05s: %v", err)
	}
	if sum.DeadmanWoken != 1 || len(runner.sent) != 1 {
		t.Fatalf("expected 1 deadman wake at T=+3m05s, got sum=%+v sent=%+v", sum, runner.sent)
	}
	if got := runner.sent[0].message; got != "PR #77 is CI-green with 0 active workers — review/merge or report blocked" {
		t.Fatalf("unexpected wake message: %q", got)
	}

	// T=+4m05s: deduplicated per PR+headSHA -> 0 additional wakes.
	now = now.Add(1 * time.Minute)
	sum, err = w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce T=+4m05s: %v", err)
	}
	if sum.DeadmanWoken != 0 || len(runner.sent) != 1 {
		t.Fatalf("expected deduped 0 wakes at T=+4m05s, got sum=%+v sent=%+v", sum, runner.sent)
	}
}
