package bsq

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

type stubWatchSource struct {
	prs         []PRItem
	failedRuns  []GHCheckRun
	suitesBySHA map[string][]GHCheckSuite
	comments    map[int][]GHReviewComment
	issues      []IssueItem
	timelines   map[int][]TimelineEvent
	timelineErr map[int]error
	prDetails   map[int]GHPullRequest
}

func (s *stubWatchSource) ListOpenPRs(_ context.Context, _, _ string) ([]PRItem, error) {
	return s.prs, nil
}

func (s *stubWatchSource) ListRecentFailedCheckRuns(_ context.Context, _, _ string) ([]GHCheckRun, error) {
	return s.failedRuns, nil
}

func (s *stubWatchSource) ListCheckSuites(_ context.Context, _, _, ref string) ([]GHCheckSuite, error) {
	return s.suitesBySHA[ref], nil
}

func (s *stubWatchSource) ListPRReviewComments(_ context.Context, _, _ string, number int) ([]GHReviewComment, error) {
	return s.comments[number], nil
}

func (s *stubWatchSource) ListIssues(_ context.Context, _, _ string, _ GHIssueListOpts) ([]IssueItem, error) {
	return s.issues, nil
}

func (s *stubWatchSource) ListIssueTimeline(_ context.Context, owner, _ string, number int) ([]TimelineEvent, error) {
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
	return []TimelineEvent{
		{
			Event: "labeled",
			Actor: TimelineActor{Login: owner, Type: "User"},
			Label: &TimelineLabel{Name: DefaultWatchLabel},
		},
	}, nil
}

func (s *stubWatchSource) GetPullRequest(_ context.Context, owner, repo string, number int) (GHPullRequest, error) {
	if s.prDetails != nil {
		if pr, ok := s.prDetails[number]; ok {
			return pr, nil
		}
	}
	// Default fixture for existing tests: same-repo PR authored by repo owner.
	full := owner + "/" + repo
	for _, p := range s.prs {
		if p.Number == number {
			return GHPullRequest{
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
	return GHPullRequest{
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
	receipt VerifyAndLandReceipt
	err     error
}

func (v stubWatchVerifier) VerifyPR(_ context.Context, opts VerifyAndLandOptions) (VerifyAndLandReceipt, error) {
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
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	src := &stubWatchSource{
		prs: []PRItem{
			{Number: 12, Title: "Fix bug", HeadRefOid: "sha-12", URL: "https://github.com/o/r/pull/12"},
		},
		failedRuns: []GHCheckRun{
			{ID: 101, Name: "go-test", Conclusion: "failure", HeadSHA: "sha-12", HTMLURL: "https://github.com/o/r/runs/101"},
		},
		suitesBySHA: map[string][]GHCheckSuite{
			"sha-12": {{ID: 202, Conclusion: "timed_out", HeadSHA: "sha-12"}},
		},
		comments: map[int][]GHReviewComment{
			12: {{ID: 303, Path: "main.go", Line: 10, UserLogin: "alice", Body: "nit"}},
		},
		issues: []IssueItem{
			{Number: 77, Title: "Add feature", UpdatedAt: now},
		},
	}

	disp := &stubWatchDispatcher{prNum: 12}
	verifier := stubWatchVerifier{
		receipt: VerifyAndLandReceipt{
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
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	issues := make([]IssueItem, 0, 5)
	for i := 1; i <= 5; i++ {
		issues = append(issues, IssueItem{Number: i, Title: "Task", UpdatedAt: now})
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
		Verifier:      stubWatchVerifier{receipt: VerifyAndLandReceipt{Merged: true}},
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
	cases := []struct {
		name     string
		receipt  VerifyAndLandReceipt
		wantKind string
		wantBuzz bool
	}{
		{
			name:     "verified green awaiting Face ID",
			receipt:  VerifyAndLandReceipt{CriticVerdict: "PASS", CIStatus: "green", Status: "escalated_for_approval", Merged: false},
			wantKind: "face_id_signoff",
			wantBuzz: true,
		},
		{
			name:     "K=3 escalation",
			receipt:  VerifyAndLandReceipt{CriticVerdict: "FAIL", Bounces: 3, Status: "bounced_max"},
			wantKind: "k3_escalation",
			wantBuzz: true,
		},
		{
			name:     "merged silently under auto",
			receipt:  VerifyAndLandReceipt{CriticVerdict: "PASS", CIStatus: "green", Status: "merged", Merged: true},
			wantKind: "",
			wantBuzz: false,
		},
		{
			name:     "in progress bounce 1",
			receipt:  VerifyAndLandReceipt{CriticVerdict: "FAIL", Bounces: 1, Status: "in_progress"},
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

func TestRunWatchOnceScheduledOrdersTickAndDedup(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	acornDir := filepath.Join(home, ".config", "bsq", "acorns", "watch-brief")
	if err := os.MkdirAll(acornDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(`{"name":"watch-brief","version":"0.1.0","artifact_mode":"document"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	ordersJSON := `{"orders":[{"name":"hourly-brief","acorn":"watch-brief","cron":"0 * * * *","dedup_window_seconds":1800}]}`
	if err := os.WriteFile(filepath.Join(dir, ".bsq", "orders.json"), []byte(ordersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	getenv := func(k string) string {
		switch k {
		case "HOME":
			return home
		case "XDG_CONFIG_HOME":
			return filepath.Join(home, ".config")
		default:
			return ""
		}
	}

	acornCalls := 0
	w, err := NewWatcher(WatchOptions{
		Workdir:            dir,
		Repos:              []string{"o/r"},
		Source:             &stubWatchSource{},
		Dispatcher:         &stubWatchDispatcher{},
		Getenv:             getenv,
		Now:                func() time.Time { return now },
		RunScheduledOrders: true,
		OrdersRunAcorn: func(_ context.Context, req AcornOrderRunRequest) (string, string, error) {
			acornCalls++
			return "ok", "watch-brief ran", nil
		},
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	sum1, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce 1: %v", err)
	}
	if sum1.OrdersRan != 1 || acornCalls != 1 {
		t.Fatalf("expected 1 order run on first tick, got ordersRan=%d calls=%d", sum1.OrdersRan, acornCalls)
	}

	// Second tick 10 minutes later must deduplicate and not re-run.
	now = now.Add(10 * time.Minute)
	sum2, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce 2: %v", err)
	}
	if sum2.OrdersRan != 0 || acornCalls != 1 {
		t.Fatalf("expected 0 order runs on dedup tick, got ordersRan=%d calls=%d", sum2.OrdersRan, acornCalls)
	}
}

func TestWatchTrustedActorGate_RejectsUntrustedAndForkAndRoutesToTriage(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	src := &stubWatchSource{
		prs: []PRItem{
			{Number: 51, Title: "External fork PR", HeadRefOid: "sha-fork", URL: "https://github.com/o/r/pull/51", UpdatedAt: now},
			{Number: 52, Title: "Bump stdlib", HeadRefOid: "sha-dep", URL: "https://github.com/o/r/pull/52", UpdatedAt: now},
		},
		failedRuns: []GHCheckRun{
			{ID: 1, Name: "test", Conclusion: "failure", HeadSHA: "sha-fork"},
			{ID: 2, Name: "test", Conclusion: "failure", HeadSHA: "sha-dep"},
		},
		issues: []IssueItem{
			{Number: 61, Title: "Spoofed issue", UpdatedAt: now},
			{Number: 62, Title: "Bot labelled issue", UpdatedAt: now},
			{Number: 63, Title: "Timeline error issue", UpdatedAt: now},
		},
		prDetails: map[int]GHPullRequest{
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
		timelines: map[int][]TimelineEvent{
			51: {}, // no maintainer label
			52: {}, // no maintainer label
			61: {{Event: "labeled", Actor: TimelineActor{Login: "external-user", Type: "User"}, Label: &TimelineLabel{Name: DefaultWatchLabel}}},
			62: {{Event: "labeled", Actor: TimelineActor{Login: "github-actions[bot]", Type: "Bot"}, Label: &TimelineLabel{Name: DefaultWatchLabel}}},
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
	store, err := NewApprovalIPCStore(filepath.Join(dir, ".bsq", "approvals"), nil)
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
