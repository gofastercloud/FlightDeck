package bsq

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsHighSignalFleetMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		text string
		want bool
	}{
		{"[done] PR #42 merged", true},
		{"[DONE] all checks green", true},
		{"@BS-PM-alpha [escalate] needs approval", true},
		{"@BS-PM-alpha: [done] PR #42 merged", true},
		{"[Approval] security review needed", true},
		{"[blocked] waiting on upstream", true},
		{"[dispatch] implement #240", true},
		{"[status] epic: on_track", false},
		{"[STATUS] 50% complete", false},
		{"[status] epic: auth | done: [PR #12] | next: review", false},
		{"[status]\nepic: auth\ndone: [PR #12]\nblocked: []\nescalate: none\napproval: n/a\ndispatch: none", false},
		{"@BS-PM-alpha [status] epic: auth\ndone: [PR #12]\n[done] quoted in yaml", false},
		{"[status] checking [blocked] and [escalate] and [approval] and [dispatch] in body", false},
		{"mid-sentence [done] marker without leading prefix", false},
		{"@BS-PM-alpha", false},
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
			captures: map[string]string{
				"proxmox/BS-PM-Alpha/blk:orch": "> \n",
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
	t.Parallel()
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
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:pm": "> \n",
			"proxmox/BS-Core/blk:core":   "> \n",
			"proxmox/BS-Web/blk:web":     "> \n",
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
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0000 permissions (#281)")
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
	t.Parallel()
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
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> \n",
		},
	}

	w, err := NewWatcher(WatchOptions{
		Workdir:           t.TempDir(),
		LedgerDir:         t.TempDir(),
		FleetWakeSweep:    true,
		FleetWakeProject:  "Alpha",
		FleetWakeRunner:   runner,
		FleetWakeStateDir: stateDir,
		FleetWakeBoardDir: boardDir,
		Getenv:            func(string) string { return "" },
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

func TestFleetSend_StatusYAMLWithDoneDoesNotWake(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	boardDir := filepath.Join(stateDir, "boards")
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
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> \n",
		},
	}

	statusBodies := []string{
		"[status] epic: auth | done: [PR #12] | next: review",
		"[status]\nepic: auth\ndone: [PR #12]\nblocked: []\nescalate: none\napproval: n/a\ndispatch: none",
		"@BS-PM-Alpha [status] epic: auth\ndone: [PR #12]\n[done] quoted in yaml",
	}
	for _, body := range statusBodies {
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-PM-Alpha",
			From:     "BS-Core",
			Message:  body,
			Runner:   runner,
			StateDir: stateDir,
			BoardDir: boardDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend(%q): %v", body, err)
		}
	}
	if len(runner.sent) != 0 {
		t.Fatalf("routine [status] posts with YAML done:/markers must not wake idle session, got %+v", runner.sent)
	}

	// Mechanical sweep must also skip those [status] messages.
	res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project: "Alpha",
		Report: &FleetReport{
			Project: "Alpha",
			Sessions: []FleetSession{
				{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:orch"},
			},
		},
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("SweepUnreadHighSignalWakes: %v", err)
	}
	if res.Woken != 0 || len(runner.sent) != 0 {
		t.Fatalf("sweep must not wake on [status] YAML messages, got res=%+v sent=%+v", res, runner.sent)
	}

	// Explicit --wake still overrides and wakes even on [status].
	if err := FleetSend(FleetSendOptions{
		Project:   "Alpha",
		Session:   "BS-PM-Alpha",
		From:      "BS-Core",
		Message:   statusBodies[0],
		ForceWake: true,
		Runner:    runner,
		StateDir:  stateDir,
		BoardDir:  boardDir,
		Getenv:    func(string) string { return "" },
	}); err != nil {
		t.Fatalf("FleetSend(--wake): %v", err)
	}
	if len(runner.sent) != 1 {
		t.Fatalf("expected --wake to wake on [status], got %d wakes", len(runner.sent))
	}
}

func TestFleetWake_UnreadCursorSurvivesHookDelivery(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	stateDir := filepath.Join(xdg, "bsq")
	boardDir := filepath.Join(stateDir, "boards")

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
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> \n",
		},
	}

	// 1. High-signal FleetSend persists #1 and injects wake prompt.
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-PM-Alpha",
		From:     "BS-Core",
		Message:  "[done] PR #42 merged",
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   os.Getenv,
	}); err != nil {
		t.Fatalf("FleetSend: %v", err)
	}
	if len(runner.sent) != 1 {
		t.Fatalf("expected 1 wake, got %d", len(runner.sent))
	}

	// 2. Wake prompt submission triggers UserPromptSubmit ("working") hook.
	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "BS-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var hookOut strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if !strings.Contains(hookOut.String(), "[done] PR #42 merged") {
		t.Fatalf("expected working hook to inject #1, got %q", hookOut.String())
	}

	// 3. Subsequent working hook must NOT re-inject #1.
	var hookOut2 strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut2, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if strings.TrimSpace(hookOut2.String()) != "{}" {
		t.Fatalf("expected {} on second working hook, got %q", hookOut2.String())
	}

	// 4. Woken agent runs `bsq fleet read --unread --mark-read` and MUST see #1.
	unread, err := ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages(markRead=true): %v", err)
	}
	if len(unread) != 1 || unread[0].Seq != 1 {
		t.Fatalf("expected #1 on first --unread --mark-read after wake+hook, got %+v", unread)
	}

	// 5. Subsequent `--unread` returns empty and sweep does NOT re-wake.
	unread2, err := ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages(markRead=false): %v", err)
	}
	if len(unread2) != 0 {
		t.Fatalf("expected 0 unread after --mark-read, got %+v", unread2)
	}

	res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project: "Alpha",
		Report: &FleetReport{
			Project: "Alpha",
			Sessions: []FleetSession{
				{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:orch"},
			},
		},
		Runner:         runner,
		StateDir:       stateDir,
		BoardDir:       boardDir,
		Getenv:         os.Getenv,
		Now:            func() time.Time { return time.Now().UTC().Add(10 * time.Minute) },
		DebounceWindow: DefaultFleetWakeDebounce,
		RewakeCooldown: DefaultFleetRewakeCooldown,
	})
	if err != nil {
		t.Fatalf("SweepUnreadHighSignalWakes: %v", err)
	}
	if res.Woken != 0 || len(runner.sent) != 1 {
		t.Fatalf("expected no re-wake after --mark-read, got res=%+v sent=%+v", res, runner.sent)
	}
}

func TestIsOrchestratorPaneSafeToWake(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		pane string
		want bool
	}{
		{
			name: "clean agy > prompt",
			pane: "Assistant finished.\n\n> \n",
			want: true,
		},
		{
			name: "clean agy ❯ prompt with status bar",
			pane: "Done.\n\n❯   \n  BS-Alpha · gemini-4-neon-high\n",
			want: true,
		},
		{
			name: "clean › prompt",
			pane: "Ready.\n› \n",
			want: true,
		},
		{
			name: "clean claude boxed prompt",
			pane: "All tests pass.\n\n╭────────────────────────╮\n│ >                      │\n╰────────────────────────╯\n  ? for shortcuts\n",
			want: true,
		},
		{
			name: "dirty > prompt",
			pane: "Done.\n\n> fix the bug in fleet_wake.go\n",
			want: false,
		},
		{
			name: "dirty ❯ prompt",
			pane: "Done.\n\n❯ draft message\n",
			want: false,
		},
		{
			name: "dirty › prompt",
			pane: "Done.\n› partial input\n",
			want: false,
		},
		{
			name: "dirty boxed prompt",
			pane: "╭────────────────────────╮\n│ > wip text             │\n╰────────────────────────╯\n",
			want: false,
		},
		{
			name: "dirty multiline boxed prompt",
			pane: "╭────────────────────────╮\n│ >                      │\n│   second line draft    │\n╰────────────────────────╯\n",
			want: false,
		},
		{
			name: "active turn spinner",
			pane: "⠋ Thinking...\n> \n",
			want: false,
		},
		{
			name: "active turn esc to interrupt",
			pane: "Running tests...\n  esc to interrupt\n",
			want: false,
		},
		{
			name: "active turn generating",
			pane: "Generating...\n",
			want: false,
		},
		{
			name: "empty capture",
			pane: "   \n\n",
			want: false,
		},
		{
			name: "no prompt marker",
			pane: "Some output without any prompt\n",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := isOrchestratorPaneSafeToWake(tc.pane)
			if got != tc.want {
				t.Fatalf("isOrchestratorPaneSafeToWake(%q) = (%v, %q), want %v", tc.pane, got, reason, tc.want)
			}
		})
	}
}

func TestSweepUnreadHighSignalWakes_ZeroClobberDeferral(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	t.Run("defers on non-idle states, capture error, dirty prompt, and spinner without advancing cursor or consuming claim", func(t *testing.T) {
		stateDir := t.TempDir()
		boardDir := filepath.Join(stateDir, "boards")
		if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #42"); err != nil {
			t.Fatal(err)
		}

		runner := &fakeFleetRunner{
			views: map[string]rexViewResponse{
				"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{"orchestrator": "blk:pm"}),
			},
			captures: map[string]string{
				"proxmox/BS-PM-Alpha/blk:pm": "> unsent user draft",
			},
		}

		// 1. Unknown / working / bg-cmd states must defer.
		for _, st := range []string{"working", "bg-cmd", "unknown", ""} {
			res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
				Project: "Alpha",
				Report: &FleetReport{
					Project: "Alpha",
					Sessions: []FleetSession{
						{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: st, OrchestratorBlockID: "blk:pm"},
					},
				},
				Runner:   runner,
				StateDir: stateDir,
				BoardDir: boardDir,
				Getenv:   func(string) string { return "" },
				Now:      func() time.Time { return t0 },
			})
			if err != nil || res.Woken != 0 || len(runner.sent) != 0 {
				t.Fatalf("state=%q: expected defer, got res=%+v err=%v sent=%+v", st, res, err, runner.sent)
			}
		}

		// 2. Idle state with dirty prompt must defer.
		idleReport := &FleetReport{
			Project: "Alpha",
			Sessions: []FleetSession{
				{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:pm"},
			},
		}
		res, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
			Project:  "Alpha",
			Report:   idleReport,
			Runner:   runner,
			StateDir: stateDir,
			BoardDir: boardDir,
			Getenv:   func(string) string { return "" },
			Now:      func() time.Time { return t0 },
		})
		if err != nil || res.Woken != 0 || len(runner.sent) != 0 {
			t.Fatalf("dirty prompt: expected defer, got res=%+v err=%v sent=%+v", res, err, runner.sent)
		}

		// 3. Idle state with active spinner in pane must defer.
		runner.captures["proxmox/BS-PM-Alpha/blk:pm"] = "⠙ Running tool...\n> \n"
		res, err = SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
			Project:  "Alpha",
			Report:   idleReport,
			Runner:   runner,
			StateDir: stateDir,
			BoardDir: boardDir,
			Getenv:   func(string) string { return "" },
			Now:      func() time.Time { return t0.Add(2 * time.Second) },
		})
		if err != nil || res.Woken != 0 || len(runner.sent) != 0 {
			t.Fatalf("spinner: expected defer, got res=%+v err=%v sent=%+v", res, err, runner.sent)
		}

		// 4. Idle state with failed CapturePane must fail safe and defer.
		delete(runner.captures, "proxmox/BS-PM-Alpha/blk:pm")
		res, err = SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
			Project:  "Alpha",
			Report:   idleReport,
			Runner:   runner,
			StateDir: stateDir,
			BoardDir: boardDir,
			Getenv:   func(string) string { return "" },
			Now:      func() time.Time { return t0.Add(4 * time.Second) },
		})
		if err != nil || res.Woken != 0 || len(runner.sent) != 0 {
			t.Fatalf("capture error: expected defer, got res=%+v err=%v sent=%+v", res, err, runner.sent)
		}

		// Unread cursor must still be untouched.
		unread, err := readUnreadFleetMessagesInDir(boardDir, "Alpha", "BS-PM-Alpha", false)
		if err != nil || len(unread) != 1 {
			t.Fatalf("expected unread message intact after deferrals, got len=%d err=%v", len(unread), err)
		}

		// 5. Once pane becomes clean & idle (even 6s later, proving claim was not consumed), sweep wakes cleanly!
		runner.captures["proxmox/BS-PM-Alpha/blk:pm"] = "> \n"
		res, err = SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
			Project:  "Alpha",
			Report:   idleReport,
			Runner:   runner,
			StateDir: stateDir,
			BoardDir: boardDir,
			Getenv:   func(string) string { return "" },
			Now:      func() time.Time { return t0.Add(6 * time.Second) },
		})
		if err != nil || res.Woken != 1 || len(runner.sent) != 1 {
			t.Fatalf("expected clean wake after deferral cleared, got res=%+v err=%v sent=%+v", res, err, runner.sent)
		}
	})
}

func TestFleetSend_WakeObeysZeroClobberAndDirectForces(t *testing.T) {
	t.Parallel()
	newRunner := func(state, pane string, hasCapture bool) (*fakeFleetRunner, string) {
		stateDir := t.TempDir()
		caps := map[string]string{}
		if hasCapture {
			caps["proxmox/BS-PM-Alpha/blk:orch"] = pane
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
				"proxmox/BS-PM-Alpha/blk:agents/program_status": []byte(`{"records":[{"app":"flightdeck","state":"` + state + `","msg":"status"}]}`),
			},
			captures: caps,
		}
		return runner, stateDir
	}

	t.Run("--wake defers on dirty prompt", func(t *testing.T) {
		runner, stateDir := newRunner("idle", "❯ partial user text", true)
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-PM-Alpha",
			From:      "BS-Core",
			Message:   "[done] PR #1",
			ForceWake: true,
			Runner:    runner,
			StateDir:  stateDir,
			Getenv:    func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend(--wake): %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("--wake must defer on dirty prompt, got %+v", runner.sent)
		}
	})

	t.Run("--wake defers on capture failure", func(t *testing.T) {
		runner, stateDir := newRunner("idle", "", false)
		if err := FleetSend(FleetSendOptions{
			Project:   "Alpha",
			Session:   "BS-PM-Alpha",
			From:      "BS-Core",
			Message:   "[done] PR #2",
			ForceWake: true,
			Runner:    runner,
			StateDir:  stateDir,
			Getenv:    func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend(--wake): %v", err)
		}
		if len(runner.sent) != 0 {
			t.Fatalf("--wake must defer on capture failure, got %+v", runner.sent)
		}
	})

	t.Run("--direct forces injection even on working and dirty prompt", func(t *testing.T) {
		runner, stateDir := newRunner("working", "> user typing", true)
		if err := FleetSend(FleetSendOptions{
			Project:  "Alpha",
			Session:  "BS-PM-Alpha",
			From:     "BS-Core",
			Message:  "emergency override",
			Direct:   true,
			Runner:   runner,
			StateDir: stateDir,
			Getenv:   func(string) string { return "" },
		}); err != nil {
			t.Fatalf("FleetSend(--direct): %v", err)
		}
		if len(runner.sent) != 1 || runner.sent[0].message != "emergency override" {
			t.Fatalf("expected --direct to inject, got %+v", runner.sent)
		}
	})
}

func TestTryClaimFleetWake_ConcurrentRaceAndRollback(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	t0 := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	const callers = 16
	var wg sync.WaitGroup
	var wins atomic.Int32
	errs := make(chan error, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := TryClaimFleetWake(stateDir, "Alpha", "BS-PM-Alpha", 42, t0, DefaultFleetWakeDebounce)
			if err != nil {
				errs <- err
				return
			}
			if ok {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent TryClaimFleetWake error: %v", err)
	}
	if got := wins.Load(); got != 1 {
		t.Fatalf("expected exactly 1 winner across %d concurrent callers, got %d", callers, got)
	}

	// Verify SendToBlock failure rolls back wake claim so next sweep can still wake.
	boardDir := filepath.Join(stateDir, "boards")
	if _, err := appendFleetMessageInDir(boardDir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #99"); err != nil {
		t.Fatal(err)
	}
	baseRunner := &fakeFleetRunner{
		views: map[string]rexViewResponse{
			"proxmox/BS-PM-Alpha": makeTestView("s:1", map[string]string{"orchestrator": "blk:pm"}),
		},
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:pm": "> \n",
		},
	}
	failRunner := &failingSendFleetRunner{
		fakeFleetRunner: baseRunner,
		sendErr:         errors.New("transient rex error"),
	}
	report := &FleetReport{
		Project: "Alpha",
		Sessions: []FleetSession{
			{Project: "Alpha", Session: "BS-PM-Alpha", Host: "proxmox", State: "idle", OrchestratorBlockID: "blk:pm"},
		},
	}
	resFail, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   report,
		Runner:   failRunner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return t0.Add(time.Minute) },
	})
	if err != nil || resFail.Woken != 0 || len(resFail.Errors) != 1 {
		t.Fatalf("expected send error on first sweep, got res=%+v err=%v", resFail, err)
	}

	// Immediately retry with healthy runner at same timestamp: claim was rolled back so it succeeds!
	resOK, err := SweepUnreadHighSignalWakes(FleetWakeSweepOptions{
		Project:  "Alpha",
		Report:   report,
		Runner:   baseRunner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   func(string) string { return "" },
		Now:      func() time.Time { return t0.Add(time.Minute) },
	})
	if err != nil || resOK.Woken != 1 || len(baseRunner.sent) != 1 {
		t.Fatalf("expected rolled-back claim to allow immediate retry wake, got res=%+v err=%v sent=%+v", resOK, err, baseRunner.sent)
	}
}

func TestFleetWake_DeferredWakeZeroMessageLossEndToEnd(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	stateDir := filepath.Join(xdg, "bsq")
	boardDir := filepath.Join(stateDir, "boards")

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
		captures: map[string]string{
			"proxmox/BS-PM-Alpha/blk:orch": "> user is typing a command",
		},
	}

	// 1. High-signal FleetSend persists #1, sees dirty prompt, defers wake.
	if err := FleetSend(FleetSendOptions{
		Project:  "Alpha",
		Session:  "BS-PM-Alpha",
		From:     "BS-Core",
		Message:  "[done] PR #55 merged",
		Runner:   runner,
		StateDir: stateDir,
		BoardDir: boardDir,
		Getenv:   os.Getenv,
	}); err != nil {
		t.Fatalf("FleetSend: %v", err)
	}
	if len(runner.sent) != 0 {
		t.Fatalf("expected deferred wake on dirty prompt, got %+v", runner.sent)
	}

	// 2. User finishes typing and submits their own turn -> working hook delivers #1 cleanly.
	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "BS-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var hookOut strings.Builder
	RunHook("working", strings.NewReader(`{}`), &hookOut, filepath.Join(t.TempDir(), "no-tty"), envPM)
	if !strings.Contains(hookOut.String(), "[done] PR #55 merged") {
		t.Fatalf("expected working hook to deliver #1 after deferred wake, got %q", hookOut.String())
	}

	// 3. Unread cursor was never clobbered, so --unread --mark-read still sees #1.
	unread, err := ReadUnreadFleetMessages("Alpha", "BS-PM-Alpha", true)
	if err != nil || len(unread) != 1 || unread[0].Seq != 1 {
		t.Fatalf("expected #1 unread after deferred wake + hook delivery, got %+v err=%v", unread, err)
	}
}
