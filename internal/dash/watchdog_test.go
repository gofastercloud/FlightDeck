package dash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveWatchdogConfig_Precedence(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".bsq.env")
	if err := os.WriteFile(envFile, []byte(strings.Join([]string{
		"BSQ_WATCHDOG_INTERVAL=20s",
		"BSQ_WATCHDOG_STALL_AFTER=6m",
		"BSQ_WATCHDOG_MAX_RESETS=5",
		"BSQ_WATCHDOG_BACKOFF_BASE=45s",
		"BSQ_WATCHDOG_ACTIVE_PROCS=go,cargo",
		"BSQ_STALL_BG_TIMEOUT=10m",
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Defaults when no env and no workdir
	def := ResolveWatchdogConfig("", func(string) string { return "" })
	if def.Interval != 15*time.Second || def.StallAfter != 5*time.Minute || def.BgStallAfter != 8*time.Minute || def.MaxResets != 3 || def.BackoffBase != 30*time.Second {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	if def.ProbeGrace != 5*time.Minute/3 {
		t.Fatalf("ProbeGrace = %v, want %v", def.ProbeGrace, 5*time.Minute/3)
	}

	// 2. .bsq.env overrides defaults
	fromFile := ResolveWatchdogConfig(dir, func(string) string { return "" })
	if fromFile.Interval != 20*time.Second || fromFile.StallAfter != 6*time.Minute || fromFile.BgStallAfter != 10*time.Minute || fromFile.MaxResets != 5 || fromFile.BackoffBase != 45*time.Second {
		t.Fatalf("unexpected .bsq.env config: %+v", fromFile)
	}
	if len(fromFile.ActiveProcs) != 2 || fromFile.ActiveProcs[0] != "go" || fromFile.ActiveProcs[1] != "cargo" {
		t.Fatalf("ActiveProcs = %v, want [go cargo]", fromFile.ActiveProcs)
	}

	// 3. Process env overrides .bsq.env
	fromEnv := ResolveWatchdogConfig(dir, func(k string) string {
		switch k {
		case EnvWatchdogInterval:
			return "10s"
		case EnvWatchdogMaxResets:
			return "2"
		case EnvStallTimeout:
			return "4m"
		case EnvStallBgTimeout:
			return "12m"
		default:
			return ""
		}
	})
	if fromEnv.Interval != 10*time.Second || fromEnv.MaxResets != 2 || fromEnv.StallAfter != 4*time.Minute || fromEnv.BgStallAfter != 12*time.Minute {
		t.Fatalf("unexpected env override config: %+v", fromEnv)
	}

	// 4. bsq.env beats .bsq.env
	if err := os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_WATCHDOG_INTERVAL=35s\nBSQ_WATCHDOG_STALL_AFTER=9m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fromBsq := ResolveWatchdogConfig(dir, func(string) string { return "" })
	if fromBsq.Interval != 35*time.Second || fromBsq.StallAfter != 9*time.Minute {
		t.Fatalf("unexpected bsq.env override config: %+v", fromBsq)
	}
}

func TestBackoffDuration_ExponentialCap(t *testing.T) {
	base := 30 * time.Second
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 30 * time.Second},
		{2, 60 * time.Second},
		{3, 120 * time.Second},
		{4, 120 * time.Second},
		{10, 120 * time.Second},
	}
	for _, tc := range cases {
		if got := BackoffDuration(base, tc.attempt); got != tc.want {
			t.Errorf("BackoffDuration(%v, %d) = %v, want %v", base, tc.attempt, got, tc.want)
		}
	}
}

func TestWatchdog_StateMachine_ProbeAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	wd := NewWatchdog(WatchdogOptions{
		Config: WatchdogConfig{
			Interval:     15 * time.Second,
			StallAfter:   3 * time.Minute,
			ProbeGrace:   1 * time.Minute,
			ProbeTimeout: 15 * time.Second,
			MaxResets:    3,
			BackoffBase:  30 * time.Second,
		},
		Now: func() time.Time { return now },
	})

	// Initial healthy evaluation
	st := wd.Evaluate(WatchdogSignal{
		PaneID:    "cto/b1",
		AgentName: "b1",
		Cursor:    TailCursor{ByteOffset: 100, LastGrowthAt: now},
	})
	if st.State != WatchdogHealthy {
		t.Fatalf("initial state = %s, want HEALTHY", st.State)
	}

	// Advance past StallAfter -> SUSPECT
	now = now.Add(3*time.Minute + time.Second)
	st = wd.Evaluate(WatchdogSignal{
		PaneID: "cto/b1",
		Cursor: TailCursor{ByteOffset: 100, LastGrowthAt: st.LastGrowthAt},
	})
	if st.State != WatchdogSuspect {
		t.Fatalf("state after StallAfter = %s, want SUSPECT", st.State)
	}

	// Advance ProbeGrace -> PROBE
	now = now.Add(1 * time.Minute)
	st = wd.Evaluate(WatchdogSignal{
		PaneID: "cto/b1",
		Cursor: TailCursor{ByteOffset: 100, LastGrowthAt: st.LastGrowthAt},
	})
	if st.State != WatchdogProbe {
		t.Fatalf("state after ProbeGrace = %s, want PROBE", st.State)
	}

	// ByteOffset advances during PROBE -> HEALTHY
	now = now.Add(5 * time.Second)
	st = wd.Evaluate(WatchdogSignal{
		PaneID: "cto/b1",
		Cursor: TailCursor{ByteOffset: 256, LastGrowthAt: now},
	})
	if st.State != WatchdogHealthy {
		t.Fatalf("state after byte advance = %s, want HEALTHY", st.State)
	}
}

func TestWatchdog_StateMachine_AutoResetAndCircuitBreaker(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	var resets []int
	var escalatedCard string
	wd := NewWatchdog(WatchdogOptions{
		Config: WatchdogConfig{
			Interval:     15 * time.Second,
			StallAfter:   3 * time.Minute,
			ProbeGrace:   1 * time.Minute,
			ProbeTimeout: 15 * time.Second,
			MaxResets:    2,
			BackoffBase:  30 * time.Second,
		},
		Now: func() time.Time { return now },
		OnReset: func(paneID string, attempt int, sig WatchdogSignal) error {
			resets = append(resets, attempt)
			return nil
		},
		OnEscalate: func(paneID string, card string, sig WatchdogSignal) {
			escalatedCard = card
		},
	})

	// Seed pane
	wd.Evaluate(WatchdogSignal{
		PaneID:    "cto/b2",
		AgentName: "b2",
		Cursor:    TailCursor{ByteOffset: 50, LastGrowthAt: now},
	})

	// Attempt 1: Stall -> Suspect -> Probe -> AutoReset -> Backoff (30s)
	now = now.Add(4 * time.Minute)
	st := wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogSuspect {
		t.Fatalf("want SUSPECT, got %s", st.State)
	}
	now = now.Add(1 * time.Minute)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogProbe {
		t.Fatalf("want PROBE, got %s", st.State)
	}
	now = now.Add(15 * time.Second)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogBackoff || st.ResetCount != 1 {
		t.Fatalf("want BACKOFF with ResetCount=1, got state=%s resets=%d", st.State, st.ResetCount)
	}
	if !st.BackoffUntil.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("BackoffUntil = %v, want %v", st.BackoffUntil, now.Add(30*time.Second))
	}

	// Still in backoff before 30s elapses
	now = now.Add(15 * time.Second)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogBackoff {
		t.Fatalf("want BACKOFF while within backoff window, got %s", st.State)
	}

	// Backoff elapsed and still flat -> SUSPECT
	now = now.Add(15 * time.Second)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogSuspect {
		t.Fatalf("want SUSPECT after backoff elapsed flat, got %s", st.State)
	}

	// Attempt 2: Probe -> AutoReset -> Backoff (60s)
	now = now.Add(1 * time.Minute)
	wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	now = now.Add(15 * time.Second)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogBackoff || st.ResetCount != 2 {
		t.Fatalf("want BACKOFF with ResetCount=2, got state=%s resets=%d", st.State, st.ResetCount)
	}
	if !st.BackoffUntil.Equal(now.Add(60 * time.Second)) {
		t.Fatalf("second BackoffUntil = %v, want %v", st.BackoffUntil, now.Add(60*time.Second))
	}

	// Attempt 3: MaxResets (2) reached -> Probe -> BLOCKED_ESCALATED
	now = now.Add(60 * time.Second)
	wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}}) // -> SUSPECT
	now = now.Add(1 * time.Minute)
	wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}}) // -> PROBE
	now = now.Add(15 * time.Second)
	st = wd.Evaluate(WatchdogSignal{PaneID: "cto/b2", Cursor: TailCursor{ByteOffset: 50}})
	if st.State != WatchdogBlockedEscalated {
		t.Fatalf("want BLOCKED_ESCALATED, got %s", st.State)
	}
	if !wd.IsBlocked("cto/b2") {
		t.Fatalf("expected IsBlocked(cto/b2) == true")
	}
	if !strings.HasPrefix(escalatedCard, "[escalate] ") || strings.Count(escalatedCard, "\n") != 4 {
		t.Fatalf("expected 4-line [escalate] card, got:\n%s", escalatedCard)
	}
	if len(resets) != 2 {
		t.Fatalf("expected 2 reset callbacks, got %v", resets)
	}
}

func TestWatchdog_Signals_StopFailure_TeammateIdle_ActiveBuild(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	wd := NewWatchdog(WatchdogOptions{
		Config: WatchdogConfig{
			StallAfter: 3 * time.Minute,
		},
		Now: func() time.Time { return now },
	})

	// 1. StopFailure jumps straight from HEALTHY to SUSPECT
	st := wd.Evaluate(WatchdogSignal{
		PaneID:      "cto/b3",
		StopFailure: true,
		Cursor:      TailCursor{ByteOffset: 10, LastGrowthAt: now},
	})
	if st.State != WatchdogSuspect {
		t.Fatalf("StopFailure state = %s, want SUSPECT", st.State)
	}

	// 2. TeammateIdle is parked idle and recovers/stays HEALTHY
	now = now.Add(10 * time.Minute)
	st = wd.Evaluate(WatchdogSignal{
		PaneID:       "cto/b4",
		TeammateIdle: true,
		Cursor:       TailCursor{ByteOffset: 10, LastGrowthAt: now.Add(-10 * time.Minute)},
	})
	if st.State != WatchdogHealthy || st.ExemptReason != "teammate_idle" {
		t.Fatalf("TeammateIdle state=%s reason=%q, want HEALTHY/teammate_idle", st.State, st.ExemptReason)
	}

	// 3. ActiveBuild exempts pane from stall escalation
	active := true
	st = wd.Evaluate(WatchdogSignal{
		PaneID:      "cto/b5",
		ActiveBuild: &active,
		Cursor:      TailCursor{ByteOffset: 10, LastGrowthAt: now.Add(-10 * time.Minute)},
	})
	if st.State != WatchdogHealthy {
		t.Fatalf("ActiveBuild state = %s, want HEALTHY", st.State)
	}
}

func TestWatchdog_StallTimeouts_WorkingAndBgCmd_InjectableClock(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	wd := NewWatchdog(WatchdogOptions{
		Config: ResolveWatchdogConfig("", func(string) string { return "" }),
		Now:    func() time.Time { return now },
	})

	snap := &Snapshot{
		GeneratedAt: now,
		Agents: []AgentSummary{
			{ID: "w-work", Name: "w-work", Role: "worker", State: StateWorking, LastActivity: now, LastGrowthAt: now},
			{ID: "w-bg", Name: "w-bg", Role: "worker", State: StateBgCmd, LastActivity: now, BgCmdSince: now},
			{ID: "w-wait", Name: "w-wait", Role: "worker", State: StateWaiting, LastActivity: now},
		},
	}

	// At +4m: neither working (5m) nor bg-cmd (8m) is stalled.
	now = now.Add(4 * time.Minute)
	wd.ApplySnapshot(snap)
	if snap.StalledWorkers != 0 || snap.ActiveWorkers != 2 {
		t.Fatalf("at +4m: StalledWorkers=%d ActiveWorkers=%d, want 0/2", snap.StalledWorkers, snap.ActiveWorkers)
	}

	// At +5m1s: working transitions to StateStalled, bg-cmd remains StateBgCmd.
	now = now.Add(1*time.Minute + time.Second)
	wd.ApplySnapshot(snap)
	if snap.Agents[0].State != StateStalled {
		t.Fatalf("at +5m1s: working agent state = %s, want %s", snap.Agents[0].State, StateStalled)
	}
	if snap.Agents[1].State != StateBgCmd {
		t.Fatalf("at +5m1s: bg-cmd agent state = %s, want %s", snap.Agents[1].State, StateBgCmd)
	}
	if snap.Agents[2].State != StateWaiting {
		t.Fatalf("at +5m1s: waiting agent state = %s, want %s", snap.Agents[2].State, StateWaiting)
	}
	if snap.StalledWorkers != 1 || snap.ActiveWorkers != 1 {
		t.Fatalf("at +5m1s: StalledWorkers=%d ActiveWorkers=%d, want 1/1", snap.StalledWorkers, snap.ActiveWorkers)
	}

	// At +8m1s: bg-cmd transitions to StateStalled as well.
	now = now.Add(3 * time.Minute)
	wd.ApplySnapshot(snap)
	if snap.Agents[1].State != StateStalled {
		t.Fatalf("at +8m1s: bg-cmd agent state = %s, want %s", snap.Agents[1].State, StateStalled)
	}
	if snap.StalledWorkers != 2 || snap.ActiveWorkers != 0 {
		t.Fatalf("at +8m1s: StalledWorkers=%d ActiveWorkers=%d, want 2/0", snap.StalledWorkers, snap.ActiveWorkers)
	}

	// Watchdog.Evaluate also distinguishes StateWorking (5m) vs StateBgCmd (8m).
	evalNow := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	wd2 := NewWatchdog(WatchdogOptions{
		Config: ResolveWatchdogConfig("", func(string) string { return "" }),
		Now:    func() time.Time { return evalNow },
	})
	wd2.Evaluate(WatchdogSignal{PaneID: "p-bg", AgentState: StateBgCmd, Cursor: TailCursor{ByteOffset: 10, LastGrowthAt: evalNow}})
	evalNow = evalNow.Add(6 * time.Minute)
	stBg := wd2.Evaluate(WatchdogSignal{PaneID: "p-bg", AgentState: StateBgCmd, Cursor: TailCursor{ByteOffset: 10}})
	if stBg.State != WatchdogHealthy {
		t.Fatalf("bg-cmd at 6m (<8m): Watchdog state = %s, want HEALTHY", stBg.State)
	}
	evalNow = evalNow.Add(3 * time.Minute)
	stBg = wd2.Evaluate(WatchdogSignal{PaneID: "p-bg", AgentState: StateBgCmd, Cursor: TailCursor{ByteOffset: 10}})
	if stBg.State != WatchdogSuspect {
		t.Fatalf("bg-cmd at 9m (>8m): Watchdog state = %s, want SUSPECT", stBg.State)
	}
}
