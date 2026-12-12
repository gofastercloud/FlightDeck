package fleet

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

type fakeDeadmanNotifier struct {
	wakes       []string
	wakeTargets []string
	escalations []string
}

func (f *fakeDeadmanNotifier) WakeSession(sess FleetSession, prompt string) error {
	f.wakeTargets = append(f.wakeTargets, sess.Session)
	f.wakes = append(f.wakes, prompt)
	return nil
}

func (f *fakeDeadmanNotifier) EscalateToPM(_ FleetSession, card string) error {
	f.escalations = append(f.escalations, card)
	return nil
}

func TestDeadman_CIGreenWake_DeduplicatedPerPRAndHeadSHA(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &fakeDeadmanNotifier{}
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir: stateDir,
		Notifier: notifier,
		Now:      func() time.Time { return now },
	})

	sess := FleetSession{Host: "local", Session: "BS-App", Project: "Alpha", State: "waiting", ActiveWorkers: 0, OpenPRs: 1}
	// T=0: PR #42 is pending.
	res := r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha1", CIStatus: "pending"}},
	}})
	if res.CIGreenWoken != 0 || len(notifier.wakes) != 0 {
		t.Fatalf("expected 0 wakes while pending, got %+v", res)
	}

	// T=+1m: PR #42 transitions to green with 0 active workers.
	now = now.Add(1 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha1", CIStatus: "green"}},
	}})
	if res.CIGreenWoken != 0 || len(notifier.wakes) != 0 {
		t.Fatalf("expected 0 wakes at 0s green, got %+v", res)
	}

	// T=+4m (exactly 3m00s green): must NOT wake yet (> 3m required).
	now = now.Add(3 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha1", CIStatus: "green"}},
	}})
	if res.CIGreenWoken != 0 || len(notifier.wakes) != 0 {
		t.Fatalf("expected 0 wakes at exactly 3m00s, got %+v", res)
	}

	// T=+4m01s (3m01s green, > 3m): wakes CoS with exact PR message.
	now = now.Add(1 * time.Second)
	res = r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha1", CIStatus: "green"}},
	}})
	if res.CIGreenWoken != 1 || len(notifier.wakes) != 1 {
		t.Fatalf("expected 1 wake at 3m01s, got res=%+v wakes=%v", res, notifier.wakes)
	}
	wantPrompt := "PR #42 is CI-green with 0 active workers — review/merge or report blocked"
	if notifier.wakes[0] != wantPrompt {
		t.Fatalf("unexpected wake prompt: got %q, want %q", notifier.wakes[0], wantPrompt)
	}

	// T=+5m: same PR+headSHA must NOT spam repeated wakes.
	now = now.Add(1 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha1", CIStatus: "green"}},
	}})
	if res.CIGreenWoken != 0 || len(notifier.wakes) != 1 {
		t.Fatalf("expected deduped 0 wakes for same PR+SHA, got res=%+v wakes=%v", res, notifier.wakes)
	}

	// Active workers > 0 resets green idle timer; new headSHA wakes once after >3m.
	now = now.Add(1 * time.Minute)
	busySess := sess
	busySess.ActiveWorkers = 1
	r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: busySess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha2", CIStatus: "green"}},
	}})
	now = now.Add(5 * time.Minute)
	r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha2", CIStatus: "green"}},
	}})
	if len(notifier.wakes) != 1 {
		t.Fatalf("expected no wake immediately after worker became 0, got %d wakes", len(notifier.wakes))
	}
	now = now.Add(3*time.Minute + time.Second)
	res = r.ReconcileOnce([]DeadmanSessionInput{{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/app", HeadSHA: "sha2", CIStatus: "green"}},
	}})
	if res.CIGreenWoken != 1 || len(notifier.wakes) != 2 {
		t.Fatalf("expected wake for new headSHA sha2 after >3m, got res=%+v wakes=%v", res, notifier.wakes)
	}
}

func TestDeadman_ThreeStrikeProgression_AndStop(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &fakeDeadmanNotifier{}
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir: stateDir,
		Notifier: notifier,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	if r.stallTimeout != 15*time.Minute {
		t.Fatalf("expected default stall timeout 15m, got %s", r.stallTimeout)
	}

	sess := FleetSession{Host: "local", Session: "BS-Core", Project: "Alpha", State: "waiting", ActiveWorkers: 1, OpenPRs: 2}
	in := DeadmanSessionInput{
		FleetSession: sess,
		Dispatched:   true,
		PRs:          []DeadmanPRState{{Number: 10, HeadSHA: "abc", CIStatus: "pending"}},
	}

	// T=0: initial observation.
	r.ReconcileOnce([]DeadmanSessionInput{in})

	// T=+14m59s: no strikes yet.
	now = now.Add(14*time.Minute + 59*time.Second)
	res := r.ReconcileOnce([]DeadmanSessionInput{in})
	if res.StrikesFired != 0 || len(notifier.wakes) != 0 {
		t.Fatalf("expected 0 strikes before 15m, got %+v", res)
	}

	// T=+15m00s: Strike 1 wake with live PR/worker snapshot.
	now = now.Add(1 * time.Second)
	res = r.ReconcileOnce([]DeadmanSessionInput{in})
	if res.StrikesFired != 1 || len(notifier.wakes) != 1 || !strings.Contains(notifier.wakes[0], "strike 1/3") {
		t.Fatalf("expected Strike 1 wake at 15m, got res=%+v wakes=%v", res, notifier.wakes)
	}

	// T=+30m00s: Strike 2 nudge suggesting cto check/rotation + STALLED badge surfaced.
	now = now.Add(15 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{in})
	if res.StrikesFired != 1 || len(notifier.wakes) != 2 || !strings.Contains(notifier.wakes[1], "cto") {
		t.Fatalf("expected Strike 2 nudge at 30m, got res=%+v wakes=%v", res, notifier.wakes)
	}
	report := FleetReport{Sessions: []FleetSession{sess}}
	ApplyDeadmanOverlay(stateDir, &report)
	if !report.Sessions[0].Stalled || report.Sessions[0].State != "stalled" {
		t.Fatalf("expected STALLED overlay at Strike 2, got %+v", report.Sessions[0])
	}
	dashOut := stripTerminalEscapesForTest(RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: 120}))
	if !strings.Contains(dashOut, "STALLED") {
		t.Fatalf("expected RenderFleetDashWithOptions to show STALLED badge:\n%s", dashOut)
	}

	// T=+45m00s: Strike 3 single intent-first escalation card to PM/PWA, then stop.
	now = now.Add(15 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{in})
	if res.Escalated != 1 || len(notifier.escalations) != 1 || !strings.Contains(notifier.escalations[0], "[escalate]") {
		t.Fatalf("expected Strike 3 escalation at 45m, got res=%+v esc=%v", res, notifier.escalations)
	}

	// T=+60m, +90m: strictly bounded, zero further wakes or escalations.
	for _, step := range []time.Duration{15 * time.Minute, 30 * time.Minute} {
		now = now.Add(step)
		res = r.ReconcileOnce([]DeadmanSessionInput{in})
		if res.StrikesFired != 0 || res.Escalated != 0 || len(notifier.wakes) != 2 || len(notifier.escalations) != 1 {
			t.Fatalf("expected zero nudges after Strike 3, got res=%+v wakes=%d esc=%d", res, len(notifier.wakes), len(notifier.escalations))
		}
	}
}

func TestDeadman_ProgressResetsStrikes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &fakeDeadmanNotifier{}
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir:     stateDir,
		StallTimeout: 10 * time.Minute,
		Notifier:     notifier,
		Now:          func() time.Time { return now },
	})

	sess := FleetSession{Host: "local", Session: "BS-Web", Project: "Alpha", State: "waiting", ActiveWorkers: 1}
	base := DeadmanSessionInput{
		FleetSession:    sess,
		Dispatched:      true,
		LatestCommitSHA: "c1",
		LatestBoardSeq:  10,
	}
	r.ReconcileOnce([]DeadmanSessionInput{base})

	// Advance to Strike 2 (20m).
	now = now.Add(10 * time.Minute)
	r.ReconcileOnce([]DeadmanSessionInput{base})
	now = now.Add(10 * time.Minute)
	r.ReconcileOnce([]DeadmanSessionInput{base})

	statuses, err := LoadDeadmanStatuses(stateDir)
	if err != nil || len(statuses) != 1 || statuses[0].Strikes != 2 || !statuses[0].Stalled {
		t.Fatalf("expected Strike 2 & Stalled=true, got %+v err=%v", statuses, err)
	}

	// Real progress: new commit pushed.
	now = now.Add(2 * time.Minute)
	prog := base
	prog.LatestCommitSHA = "c2"
	res := r.ReconcileOnce([]DeadmanSessionInput{prog})
	if res.ProgressAdvanced != 1 {
		t.Fatalf("expected ProgressAdvanced=1, got %+v", res)
	}
	statuses, _ = LoadDeadmanStatuses(stateDir)
	if statuses[0].Strikes != 0 || statuses[0].Stalled || statuses[0].LastProgressKind != ProgressCommitPushed {
		t.Fatalf("expected strikes reset on commit progress, got %+v", statuses[0])
	}

	// Also verify board post resets strikes.
	now = now.Add(10 * time.Minute)
	r.ReconcileOnce([]DeadmanSessionInput{prog}) // Strike 1
	now = now.Add(1 * time.Minute)
	prog2 := prog
	prog2.LatestBoardSeq = 11
	r.ReconcileOnce([]DeadmanSessionInput{prog2})
	statuses, _ = LoadDeadmanStatuses(stateDir)
	if statuses[0].Strikes != 0 || statuses[0].LastProgressKind != ProgressBoardPost {
		t.Fatalf("expected strikes reset on board post, got %+v", statuses[0])
	}
}

func TestDeadman_ZeroWakesOnIdleAndUndispatched(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &fakeDeadmanNotifier{}
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir: stateDir,
		Notifier: notifier,
		Now:      func() time.Time { return now },
	})

	idleSess := FleetSession{Host: "local", Session: "BS-Idle", Project: "Alpha", State: "idle"}
	for i := 0; i < 5; i++ {
		res := r.ReconcileOnce([]DeadmanSessionInput{{
			FleetSession: idleSess,
			Dispatched:   false,
			PRs:          []DeadmanPRState{{Number: 99, HeadSHA: "dead", CIStatus: "green"}},
		}})
		if res.Checked != 0 || res.Skipped != 1 || res.CIGreenWoken != 0 || res.StrikesFired != 0 || res.Escalated != 0 {
			t.Fatalf("expected zero activity on undispatched session, got %+v", res)
		}
		now = now.Add(15 * time.Minute)
	}
	if len(notifier.wakes) != 0 || len(notifier.escalations) != 0 {
		t.Fatalf("expected zero wakes/escalations, got wakes=%v esc=%v", notifier.wakes, notifier.escalations)
	}
}

func TestDeadman_DefaultNotifier_ZeroClobberAndEnvTimeout(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv: func(k string) string {
			if k == "BSQ_STALL_TIMEOUT" {
				return "20m"
			}
			return ""
		},
	})
	if r.stallTimeout != 20*time.Minute {
		t.Fatalf("expected BSQ_STALL_TIMEOUT=20m, got %s", r.stallTimeout)
	}

	runner := &fakeFleetRunner{
		views: map[string]bsq.RexViewResponse{
			"local/BS-App": makeTestView("s:1", map[string]string{"orchestrator": "blk:orch"}),
		},
		captures: map[string]string{
			"local/BS-App/blk:orch": "⠋ thinking...\n> ",
		},
	}
	dn := &defaultDeadmanNotifier{runner: runner, boardDir: boardDir}
	sess := FleetSession{Host: "local", Session: "BS-App", Project: "Alpha", State: "waiting"}
	if err := dn.WakeSession(sess, "hello"); err == nil {
		t.Fatalf("expected zero-clobber guard to refuse wake during active spinner")
	}
	if len(runner.sent) != 0 {
		t.Fatalf("expected 0 sent messages when pane busy, got %+v", runner.sent)
	}

	runner.captures["local/BS-App/blk:orch"] = "> \n"
	if err := dn.WakeSession(sess, "hello"); err != nil {
		t.Fatalf("expected wake to succeed on empty prompt, got %v", err)
	}
	if len(runner.sent) != 1 || runner.sent[0].message != "hello" {
		t.Fatalf("unexpected sent messages: %+v", runner.sent)
	}
}

func TestDeadman_UnfetchedPRsPreserveKnownOpenPRsAndStrikes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	notifier := &fakeDeadmanNotifier{}
	r := NewDeadmanReconciler(DeadmanOptions{
		StateDir:     stateDir,
		StallTimeout: 15 * time.Minute,
		Notifier:     notifier,
		Now:          func() time.Time { return now },
	})

	sess := FleetSession{Host: "local", Session: "BS-Core", Project: "Alpha", State: "waiting", OpenPRs: 1}
	withPR := DeadmanSessionInput{
		FleetSession: sess,
		Dispatched:   true,
		PRsFetched:   true,
		PRs:          []DeadmanPRState{{Number: 42, Repo: "org/core", HeadSHA: "sha1", CIStatus: "pending"}},
	}
	r.ReconcileOnce([]DeadmanSessionInput{withPR})

	// Advance to Strike 1 at +15m.
	now = now.Add(15 * time.Minute)
	res := r.ReconcileOnce([]DeadmanSessionInput{withPR})
	if res.StrikesFired != 1 {
		t.Fatalf("expected Strike 1 at +15m, got %+v", res)
	}

	// Simulate an observation where PRs were NOT fetched (source == nil or API error).
	now = now.Add(1 * time.Minute)
	unfetched := DeadmanSessionInput{
		FleetSession: sess,
		Dispatched:   true,
		PRsFetched:   false,
		PRs:          nil,
	}
	res = r.ReconcileOnce([]DeadmanSessionInput{unfetched})
	if res.ProgressAdvanced != 0 {
		t.Fatalf("expected 0 progress when PRsFetched=false, got %+v", res)
	}

	// Subsequent authoritative fetch of the same PR #42 must NOT falsely trigger ProgressPROpened or reset Strikes!
	now = now.Add(1 * time.Minute)
	res = r.ReconcileOnce([]DeadmanSessionInput{withPR})
	if res.ProgressAdvanced != 0 {
		t.Fatalf("expected 0 progress on re-observing known PR #42, got %+v", res)
	}
	statuses, err := LoadDeadmanStatuses(stateDir)
	if err != nil || len(statuses) != 1 || statuses[0].Strikes != 1 {
		t.Fatalf("expected Strikes=1 preserved across unfetched PR tick, got %+v err=%v", statuses, err)
	}
}
