package bsq

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsHighSignalFleetMessage(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{"[done] PR #42 merged", true},
		{"[DONE] all checks green", true},
		{"@BS-PM-alpha [escalate] needs approval", true},
		{"[Approval] security review needed", true},
		{"[blocked] waiting on upstream", true},
		{"[dispatch] implement #240", true},
		{"[status] epic: on_track", false},
		{"[STATUS] 50% complete", false},
		{"plain unmarked note", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := IsHighSignalFleetMessage(tc.text); got != tc.want {
			t.Errorf("IsHighSignalFleetMessage(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestFormatFleetWakePrompt(t *testing.T) {
	dispatchPrompt := FormatFleetWakePrompt(FleetBoardMessage{
		Seq:  1,
		From: "BS-PM-Alpha",
		Text: "[dispatch] build X",
	})
	if dispatchPrompt != "New Fleet Board dispatch (#1) from BS-PM-Alpha — read and action it now." {
		t.Fatalf("unexpected dispatch prompt: %q", dispatchPrompt)
	}

	donePrompt := FormatFleetWakePrompt(FleetBoardMessage{
		Seq:  7,
		From: "BS-Core",
		Text: "[done] PR #99 merged",
	})
	if donePrompt != "New Fleet Board message (#7) from BS-Core — read and action it now." {
		t.Fatalf("unexpected done prompt: %q", donePrompt)
	}

	unknownPrompt := FormatFleetWakePrompt(FleetBoardMessage{
		Seq:  9,
		Text: "[escalate] check",
	})
	if !strings.Contains(unknownPrompt, "from unknown —") {
		t.Fatalf("expected unknown sender fallback, got %q", unknownPrompt)
	}
}

func TestTryClaimFleetWake_DebounceAndSanitisation(t *testing.T) {
	stateDir := t.TempDir()
	t0 := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	ok, err := TryClaimFleetWake(stateDir, "Alpha", "BS-PM-Alpha", 1, t0, DefaultFleetWakeDebounce)
	if err != nil || !ok {
		t.Fatalf("first claim = (%v, %v), want (true, nil)", ok, err)
	}

	// Second claim within 30s debounce window is suppressed.
	ok, err = TryClaimFleetWake(stateDir, "Alpha", "BS-PM-Alpha", 2, t0.Add(15*time.Second), DefaultFleetWakeDebounce)
	if err != nil || ok {
		t.Fatalf("burst claim = (%v, %v), want (false, nil)", ok, err)
	}

	// Claim for a different session in the same project succeeds independently.
	ok, err = TryClaimFleetWake(stateDir, "Alpha", "BS-Core", 2, t0.Add(15*time.Second), DefaultFleetWakeDebounce)
	if err != nil || !ok {
		t.Fatalf("other session claim = (%v, %v), want (true, nil)", ok, err)
	}

	// Claim after 30s debounce window succeeds.
	ok, err = TryClaimFleetWake(stateDir, "Alpha", "BS-PM-Alpha", 3, t0.Add(31*time.Second), DefaultFleetWakeDebounce)
	if err != nil || !ok {
		t.Fatalf("post-window claim = (%v, %v), want (true, nil)", ok, err)
	}

	// Path traversal / invalid names are rejected.
	for _, tc := range []struct {
		project string
		session string
	}{
		{"../evil", "BS-Alpha"},
		{"Alpha", "../evil"},
		{"Alpha", "bad/session"},
		{"Alpha", `bad\session`},
		{"", "BS-Alpha"},
		{"Alpha", ""},
	} {
		if _, err := TryClaimFleetWake(stateDir, tc.project, tc.session, 1, t0, DefaultFleetWakeDebounce); err == nil {
			t.Errorf("TryClaimFleetWake(%q, %q) expected error", tc.project, tc.session)
		}
	}
}

func TestFleetSend_HighSignalAndBurstDebounce(t *testing.T) {
	newLocalRunner := func(state string) (*fakeFleetRunner, string) {
		stateDir := t.TempDir()
		runner := &fakeFleetRunner{
			hosts: []string{"proxmox"},
			sessions: map[string][]RexSessionInfo{
				"proxmox": {{SessionID: "s:1", Label: "BS-PM-Alpha"}},
			},
			remoteMeta: map[string]map[string]SessionMeta{
				"proxmox": {
					"BS-PM-Alpha": {Session: "BS-PM-Alpha", Project: "Alpha"},
				},
			},
			views: map[string]rexViewResponse{
				"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{
					"orchestrator": "blk:orch",
					"agents":       "blk:agents",
				}),
			},
			blockMethod: map[string][]byte{
				"proxmox/BS-PM-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"` + state + `","msg":"status"}]}`),
			},
		}
		return runner, stateDir
	}

	for _, marker := range []string{"[done]", "[escalate]", "[approval]", "[blocked]", "[dispatch]"} {
		t.Run("idle PM auto-wakes on "+marker, func(t *testing.T) {
			runner, stateDir := newLocalRunner("idle")
			if err := FleetSend(FleetSendOptions{
				Project:  "Alpha",
				Session:  "BS-PM-Alpha",
				From:     "BS-Core",
				Message:  marker + " milestone update",
				Runner:   runner,
				StateDir: stateDir,
				Getenv:   func(string) string { return "" },
			}); err != nil {
				t.Fatalf("FleetSend(%s): %v", marker, err)
			}
			if len(runner.sent) != 1 {
				t.Fatalf("expected 1 wake for %s, got %d (%+v)", marker, len(runner.sent), runner.sent)
			}
		})
	}

	t.Run("working PM zero-clobber on [done]", func(t *testing.T) {
		runner, stateDir := newLocalRunner("working")
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-PM-Alpha",
			From:     "BS-Core",
			Message:  "[done] PR #12 merged",
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend: %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("working session must not be woken, got %+v", runner.sent)
		}
	})

	t.Run("rapid burst produces at most one wake while persisting all messages", func(t *testing.T) {
		runner, stateDir := newLocalRunner("idle")
		for _, msg := range []string{"[done] repo#1", "[escalate] repo#2", "[blocked] repo#3"} {
			if err := FleetSend(FleetSendOptions{
				Project:  "Alpha",
				Session:  "BS-PM-Alpha",
				From:     "BS-Core",
				Message:  msg,
				Runner:   runner,
				StateDir: stateDir,
				Getenv:   func(string) string { return "" },
			}); err != nil {
				t.Fatalf("FleetSend(%q): %v", msg, err)
			}
		}
		if len(runner.sent) != 1 {
			t.Fatalf("expected 1 debounced wake for 3-message burst, got %d (%+v)", len(runner.sent), runner.sent)
		}
		unread, err := readUnreadFleetMessagesInDir(filepath.Join(stateDir, "boards"), "Alpha", "BS-PM-Alpha", false)
		if err != nil || len(unread) != 3 {
			t.Fatalf("expected all 3 board messages persisted, got len=%d err=%v", len(unread), err)
		}

		// --wake overrides burst debounce explicitly.
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-PM-Alpha",
			From:      "BS-Core",
			Message:   "[status] urgent override",
			ForceWake: true,
			Runner:    runner,
			StateDir:  stateDir,
			Getenv:    func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend(--wake): %v", err)
		}
		if len(runner.sent) != 2 {
			t.Fatalf("expected --wake to bypass debounce, got %d wakes", len(runner.sent))
		}
	})
}

func TestSweepUnreadHighSignalWakes(t *testing.T) {
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	t0 := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	now := t0

	runner := &fakeFleetRunner{
		views: map[string]rexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{"orchestrator": "blk:pm"}),
			"proxmox/BS-Core":     makeTestView("s:2", map[string]string{"orchestrator": "blk:core"}),
			"proxmox/BS-Web":      makeTestView("s:3", map[string]string{"orchestrator": "blk:web"}),
		},
	}

	report := FleetReport{
		Project: "Alpha",
		Sessions: []FleetSession{
			{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:pm"},
			{Project: "Alpha", Session: "BS-Core", Host: "proxmox", State: "working", OrchestratorBlockID: "blk:core"},
			{Project: "Alpha", Session: "BS-Web", Host: "proxmox", State: "waiting", OrchestratorBlockID: "blk:web"},
		},
	}

	// Post:
	// - [done] to idle PM (should wake)
	// - [done] to working Core (must NOT wake — zero-clobber)
	// - [status] to waiting Web (must NOT wake — low signal)
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #10"); err != nil {
		t.Fatal(err)
	}
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-PM-Alpha", "BS-Core", "[done] ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-PM-Alpha", "BS-Web", "[status] FYI"); err != nil {
		t.Fatal(err)
	}

	res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   &report,
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("SweepUnreadHighSignalWakes: %v", err)
	}
	if res.Woken != 1 || len(runner.sent) != 1 {
		t.Fatalf("expected 1 wake (BS-PM-Alpha only), got res=%+v sent=%+v", res, runner.sent)
	}
	if runner.sent[0].session != "BS-PM-Alpha" || runner.sent[0].block != "blk:pm" {
		t.Fatalf("unexpected wake target: %+v", runner.sent[0])
	}

	// Sweep must NOT mark messages read (cursor remains unread until session reads).
	unread, err := readUnreadFleetMessagesInDir(boardDir, "Alpha", "BS-PM-Alpha", false)
	if err != nil || len(unread) != 1 {
		t.Fatalf("expected unread message to remain unread, got len=%d err=%v", len(unread), err)
	}

	// At t0 + 45s (> 30s debounce, < 5m rewake cooldown), same unread seq must NOT re-wake.
	now = t0.Add(45 * time.Second)
	res2, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   &report,
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if res2.Woken != 0 || len(runner.sent) != 1 {
		t.Fatalf("expected same-seq cooldown to suppress re-wake, got res=%+v sent=%+v", res2, runner.sent)
	}

	// If a newer high-signal message arrives at t0 + 45s, it DOES wake because seq changed and >30s elapsed.
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-Web", "BS-PM-Alpha", "[escalate] PR #11"); err != nil {
		t.Fatal(err)
	}
	res3, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   &report,
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("third sweep: %v", err)
	}
	if res3.Woken != 1 || len(runner.sent) != 2 {
		t.Fatalf("expected newer seq to wake after debounce window, got res=%+v sent=%+v", res3, runner.sent)
	}

	// After 5m rewake cooldown with still-unread message, sweep self-heals and re-wakes.
	now = now.Add(DefaultFleetRewakeCooldown + time.Second)
	res4, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   &report,
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("fourth sweep: %v", err)
	}
	if res4.Woken != 1 || len(runner.sent) != 3 {
		t.Fatalf("expected self-heal re-wake after cooldown, got res=%+v sent=%+v", res4, runner.sent)
	}
}

func TestSweepUnreadHighSignalWakes_PropagatesPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0000 permissions")
	}
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	cursorsDir := filepath.Join(boardDir, "Alpha.cursors")
	if err := os.MkdirAll(cursorsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cursorPath := FleetBoardCursorPath(boardDir, "Alpha", "BS-PM-Alpha")
	if err := os.WriteFile(cursorPath, []byte("0\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cursorPath, 0o644) })

	report := FleetReport{
		Project: "Alpha",
		Sessions: []FleetSession{
			{Project: "Alpha", Session: "BS-PM-Alpha", Host: "local", State: "idle", Workspace: t.TempDir()},
		},
	}
	_, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   &report,
		Runner:   &fakeFleetRunner{},
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
	})
	if err == nil || !IsPermissionError(err) {
		t.Fatalf("expected permission error, got %v", err)
	}
}

func TestWatcherRunWatchOnce_FleetWakeSweep(t *testing.T) {
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #77"); err != nil {
		t.Fatal(err)
	}

	runner := &fakeFleetRunner{
		hosts: []string{"proxmox"},
		sessions: map[string][]RexSessionInfo{
			"proxmox": {{SessionID: "s:1", Label: "BS-PM-Alpha"}},
		},
		remoteMeta: map[string]map[string]SessionMeta{
			"proxmox": {
				"BS-PM-Alpha": {Session: "BS-PM-Alpha", Project: "Alpha"},
			},
		},
		views: map[string]rexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{
				"orchestrator": "blk:orch",
				"agents":       "blk:agents",
			}),
		},
		blockMethod: map[string][]byte{
			"proxmox/BS-PM-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"idle","msg":"idle"}]}`),
		},
	}

	w, err := NewWatcher(WatchOptions{
		Workdir:            t.TempDir(),
		LedgerDir:          t.TempDir(),
		FleetWakeSweep:     true,
		FleetWakeProject:   "Alpha",
		FleetWakeRunner:    runner,
		FleetWakeStateDir:  stateDir,
		FleetWakeBoardDir:  boardDir,
		Getenv:             func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	sum, err := w.RunWatchOnce(context.Background())
	if err != nil {
		t.Fatalf("RunWatchOnce: %v", err)
	}
	if sum.FleetWoken != 1 || len(runner.sent) != 1 {
		t.Fatalf("expected FleetWoken=1 and 1 sent wake, got sum=%+v sent=%+v", sum, runner.sent)
	}
}
