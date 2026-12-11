package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixedClock(start time.Time) func() time.Time {
	var mu sync.Mutex
	cur := start
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		cur = cur.Add(time.Second)
		return cur
	}
}

func TestAppendCRC32AndAllEventTypes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".bsq")
	clk := fixedClock(time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC))

	store, report, err := Open(Options{
		Dir:                dir,
		DisableAutoCompact: true,
		Now:                clk,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if report.Repaired || len(report.Diagnostics) != 0 {
		t.Fatalf("unexpected repair report on fresh store: %+v", report)
	}

	allTypes := []struct {
		typ     EventType
		pane    string
		taskID  string
		payload string
	}{
		{EventSessionStarted, "orchestrator", "", `{"panes":["orchestrator","cto"]}`},
		{EventWaveDispatched, "cto", "wave-1", `{"wave_id":"wave-1"}`},
		{EventWorktreeCreated, "builder-1", "task-1", `{"path":"/tmp/wt-1","branch":"feat/1"}`},
		{EventBuilderHeartbeat, "builder-1", "task-1", `{"status":"working"}`},
		{EventCriticVerdict, "critic", "task-1", `{"verdict":"PASS"}`},
		{EventMQEnqueued, "cto", "task-1", `{"pr":42,"branch":"feat/1"}`},
		{EventPRMerged, "cto", "task-1", `{"pr":42,"sha":"abc123"}`},
		{EventPaneReset, "builder-1", "", `{"attempt":1}`},
		{EventEscalationOpened, "cto", "esc-1", `{"id":"esc-1","reason":"test"}`},
		{EventSnapshotCompacted, "", "", `{"compacted_up_to_seq":9}`},
		{EventWatchEvent, "watch", "ev-1", `{"event_key":"issue_ready:o/r:1:2026","kind":"issue_ready","repo":"o/r","number":1,"outcome":"seen"}`},
		{EventWatchDispatched, "watch", "ev-1", `{"event_key":"issue_ready:o/r:1:2026","kind":"issue_ready","repo":"o/r","number":1,"outcome":"dispatched","pr_number":42}`},
		{EventOrderTriggered, "orders", "ord-1", `{"order_name":"dep-vuln-sweep","kind":"dep-vuln-sweep","repo":"o/r","status":"running"}`},
		{EventOrderCompleted, "orders", "ord-1", `{"order_name":"dep-vuln-sweep","kind":"dep-vuln-sweep","repo":"o/r","status":"ok","summary":"clean","duration_ms":125}`},
		{EventWorkerStalled, "builder-1", "task-1", `{"worker":"builder-1","status":"working","stalled_for":"5m0s"}`},
		{EventSwarmStalled, "cto", "wave-1", `{"active_workers":1,"stalled_workers":["builder-1"]}`},
		{EventOrchestratorReset, "orchestrator", "wave-1", `{"session":"BS-Test","attempt":1}`},
	}

	for i, tc := range allTypes {
		ev, err := store.Append(Envelope{
			Type:    tc.typ,
			Session: "FD-Test",
			Pane:    tc.pane,
			TaskID:  tc.taskID,
			Payload: json.RawMessage(tc.payload),
		})
		if err != nil {
			t.Fatalf("Append(%s): %v", tc.typ, err)
		}
		if ev.Seq != uint64(i+1) {
			t.Fatalf("got Seq=%d, want %d", ev.Seq, i+1)
		}
		if len(ev.CRC32) != 8 {
			t.Fatalf("unexpected CRC32 %q", ev.CRC32)
		}
		expectedCRC, err := computeEnvelopeCRC(ev)
		if err != nil {
			t.Fatalf("computeEnvelopeCRC: %v", err)
		}
		if ev.CRC32 != expectedCRC {
			t.Fatalf("CRC32 mismatch: got %s, want %s", ev.CRC32, expectedCRC)
		}
	}

	// Verify single-line JSONL formatting and empty payload defaulting.
	evDefault, err := store.Append(Envelope{
		Type:    EventBuilderHeartbeat,
		Session: "FD-Test",
	})
	if err != nil {
		t.Fatalf("Append default payload: %v", err)
	}
	if string(evDefault.Payload) != "{}" {
		t.Fatalf("expected default payload {}, got %s", evDefault.Payload)
	}

	raw, err := os.ReadFile(filepath.Join(dir, ledgerFileName))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != len(allTypes)+1 {
		t.Fatalf("expected %d JSONL lines, got %d", len(allTypes)+1, len(lines))
	}

	events, diags, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(events) != len(allTypes)+1 {
		t.Fatalf("ReadAll returned %d events, want %d", len(events), len(allTypes)+1)
	}
}

func TestFsyncPolicies(t *testing.T) {
	if got := ParseFsyncPolicy("CRITICAL"); got != FsyncCritical {
		t.Fatalf("ParseFsyncPolicy(CRITICAL) = %q, want %q", got, FsyncCritical)
	}
	if got := ParseFsyncPolicy("never"); got != FsyncNever {
		t.Fatalf("ParseFsyncPolicy(never) = %q, want %q", got, FsyncNever)
	}
	if got := ParseFsyncPolicy("unknown"); got != FsyncAlways {
		t.Fatalf("ParseFsyncPolicy(unknown) = %q, want %q", got, FsyncAlways)
	}

	if IsCriticalEvent(EventBuilderHeartbeat) {
		t.Fatalf("EventBuilderHeartbeat should not be critical")
	}
	if IsCriticalEvent(EventWorktreeCreated) {
		t.Fatalf("EventWorktreeCreated should not be critical")
	}
	if !IsCriticalEvent(EventPRMerged) {
		t.Fatalf("EventPRMerged should be critical")
	}
	if !IsCriticalEvent(EventApprovalResolved) {
		t.Fatalf("EventApprovalResolved should be critical")
	}

	for _, policy := range []FsyncPolicy{FsyncAlways, FsyncCritical, FsyncNever} {
		dir := filepath.Join(t.TempDir(), string(policy))
		store, _, err := Open(Options{
			Dir:                dir,
			Fsync:              policy,
			DisableAutoCompact: true,
		})
		if err != nil {
			t.Fatalf("Open(%s): %v", policy, err)
		}
		if _, err := store.Append(Envelope{Type: EventBuilderHeartbeat, Session: "s"}); err != nil {
			t.Fatalf("Append heartbeat(%s): %v", policy, err)
		}
		if _, err := store.Append(Envelope{Type: EventPRMerged, Session: "s", Payload: json.RawMessage(`{"pr":1}`)}); err != nil {
			t.Fatalf("Append PRMerged(%s): %v", policy, err)
		}
		_ = store.Close()
	}
}

func TestTornTailRepairTruncatedJSONAndBadCRC(t *testing.T) {
	cases := []struct {
		name     string
		tornTail []byte
	}{
		{
			name:     "truncated_json_no_newline",
			tornTail: []byte(`{"seq":3,"ts":"2026-12-10T01:00:00Z","type":"BUILDER_HEARTBEAT"`),
		},
		{
			name:     "corrupted_crc32_with_newline",
			tornTail: []byte(`{"seq":3,"ts":"2026-12-10T01:00:00Z","type":"BUILDER_HEARTBEAT","session":"FD-Test","crc32":"deadbeef","payload":{}}` + "\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), ".bsq")
			store, _, err := Open(Options{Dir: dir, DisableAutoCompact: true})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			for i := 0; i < 2; i++ {
				if _, err := store.Append(Envelope{Type: EventBuilderHeartbeat, Session: "FD-Test"}); err != nil {
					t.Fatalf("Append %d: %v", i, err)
				}
			}
			_ = store.Close()

			ledgerPath := filepath.Join(dir, ledgerFileName)
			validBytes, err := os.ReadFile(ledgerPath)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			corruptData := append(append([]byte(nil), validBytes...), tc.tornTail...)
			if err := os.WriteFile(ledgerPath, corruptData, 0o640); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			reopened, report, err := Open(Options{Dir: dir, DisableAutoCompact: true})
			if err != nil {
				t.Fatalf("Reopen: %v", err)
			}
			defer func() { _ = reopened.Close() }()

			if !report.Repaired {
				t.Fatalf("expected Repaired=true")
			}
			if report.TruncatedBytes != int64(len(tc.tornTail)) {
				t.Fatalf("TruncatedBytes = %d, want %d", report.TruncatedBytes, len(tc.tornTail))
			}
			bakBytes, err := os.ReadFile(report.BackupPath)
			if err != nil {
				t.Fatalf("ReadFile backup: %v", err)
			}
			if !bytes.Equal(bakBytes, tc.tornTail) {
				t.Fatalf("backup bytes mismatch: got %q, want %q", bakBytes, tc.tornTail)
			}

			afterBytes, err := os.ReadFile(ledgerPath)
			if err != nil {
				t.Fatalf("ReadFile repaired ledger: %v", err)
			}
			if !bytes.Equal(afterBytes, validBytes) {
				t.Fatalf("repaired ledger does not match original valid prefix")
			}

			nextEv, err := reopened.Append(Envelope{Type: EventWaveDispatched, Session: "FD-Test", Payload: json.RawMessage(`{"wave_id":"w1"}`)})
			if err != nil {
				t.Fatalf("Append after repair: %v", err)
			}
			if nextEv.Seq != 3 {
				t.Fatalf("expected next Seq=3 after repair, got %d", nextEv.Seq)
			}
		})
	}
}

func TestMidFileCorruptLineEmitsDiagnostic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".bsq")
	store, _, err := Open(Options{Dir: dir, DisableAutoCompact: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := store.Append(Envelope{Type: EventSessionStarted, Session: "FD-Test"}); err != nil {
		t.Fatalf("Append 1: %v", err)
	}
	_ = store.Close()

	ledgerPath := filepath.Join(dir, ledgerFileName)
	first, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// Inject a mid-file corrupt line, then reopen and append a valid line after it.
	midCorrupt := []byte("{corrupt-mid-line\n")
	if err := os.WriteFile(ledgerPath, append(first, midCorrupt...), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Append a valid third line manually by reopening with a temporary valid tail?
	// Wait: if midCorrupt is the final line on Open, Open would repair it as torn tail.
	// Instead, write a valid line AFTER midCorrupt before reopening so midCorrupt is mid-file.
	store2, _, err := Open(Options{Dir: t.TempDir(), DisableAutoCompact: true})
	if err != nil {
		t.Fatalf("Open temp: %v", err)
	}
	ev2, err := store2.Append(Envelope{Type: EventWaveDispatched, Session: "FD-Test", Payload: json.RawMessage(`{"wave_id":"w2"}`)})
	if err != nil {
		t.Fatalf("Append temp: %v", err)
	}
	// Re-sign ev2 with Seq=2 so CRC matches.
	ev2.Seq = 2
	ev2.CRC32, _ = computeEnvelopeCRC(ev2)
	ev2Bytes, _ := json.Marshal(ev2)
	ev2Bytes = append(ev2Bytes, '\n')
	_ = store2.Close()

	combined := append(append(first, midCorrupt...), ev2Bytes...)
	if err := os.WriteFile(ledgerPath, combined, 0o640); err != nil {
		t.Fatalf("WriteFile combined: %v", err)
	}

	reopened, report, err := Open(Options{Dir: dir, DisableAutoCompact: true})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	if report.Repaired {
		t.Fatalf("mid-file corruption should not trigger torn-tail truncation")
	}
	if len(report.Diagnostics) != 1 {
		t.Fatalf("expected 1 diagnostic, got %+v", report.Diagnostics)
	}
	if report.Diagnostics[0].Line != 2 {
		t.Fatalf("expected diagnostic on line 2, got line %d", report.Diagnostics[0].Line)
	}

	events, diags, err := reopened.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(diags) != 1 {
		t.Fatalf("expected 1 ReadAll diagnostic, got %d", len(diags))
	}
	if len(events) != 2 || events[0].Seq != 1 || events[1].Seq != 2 {
		t.Fatalf("expected valid events Seq 1 and 2 preserved, got %+v", events)
	}
}

func TestCompactionAndReplayMatchesUncompactedFold(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".bsq")
	clk := fixedClock(time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC))

	store, _, err := Open(Options{
		Dir:          dir,
		CompactEvery: 5,
		Now:          clk,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	inputs := []Envelope{
		{Type: EventSessionStarted, Session: "FD-Test", Pane: "orchestrator", Payload: json.RawMessage(`{"panes":["orchestrator","cto"]}`)},
		{Type: EventWaveDispatched, Session: "FD-Test", Pane: "cto", Payload: json.RawMessage(`{"wave_id":"wave-0"}`)},
		{Type: EventWorktreeCreated, Session: "FD-Test", Pane: "builder-1", TaskID: "t1", Payload: json.RawMessage(`{"path":"/wt/1","branch":"feat/a"}`)},
		{Type: EventMQEnqueued, Session: "FD-Test", Pane: "cto", TaskID: "t1", Payload: json.RawMessage(`{"pr":101,"branch":"feat/a"}`)},
		{Type: EventCriticVerdict, Session: "FD-Test", Pane: "critic", TaskID: "t1", Payload: json.RawMessage(`{"verdict":"PASS"}`)},
	}

	var uncompacted SnapshotState
	for _, in := range inputs {
		ev, err := store.Append(in)
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
		ApplyEvent(&uncompacted, ev)
	}

	// Auto-compaction should have fired on the 5th event.
	if _, err := os.Stat(filepath.Join(dir, snapshotFileName)); err != nil {
		t.Fatalf("expected snapshot file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, rotatedFileName)); err != nil {
		t.Fatalf("expected rotated ledger.jsonl.1: %v", err)
	}

	// Append one more event after compaction.
	ev6, err := store.Append(Envelope{
		Type:    EventPRMerged,
		Session: "FD-Test",
		Pane:    "cto",
		TaskID:  "t1",
		Payload: json.RawMessage(`{"pr":101,"sha":"deadc0de"}`),
	})
	if err != nil {
		t.Fatalf("Append 6: %v", err)
	}
	if ev6.Seq != 7 { // 1..5 + marker(6) + ev6(7)
		t.Fatalf("expected Seq=7 after compaction marker, got %d", ev6.Seq)
	}

	replayedState, replayedEvents, diags, err := store.Replay()
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(replayedEvents) != 2 {
		t.Fatalf("expected 2 replayed events (SNAPSHOT_COMPACTED + PR_MERGED), got %d", len(replayedEvents))
	}
	if replayedEvents[0].Type != EventSnapshotCompacted {
		t.Fatalf("expected first replayed event SNAPSHOT_COMPACTED, got %s", replayedEvents[0].Type)
	}

	// Fold marker + ev6 onto uncompacted for an exact domain state comparison.
	ApplyEvent(&uncompacted, replayedEvents[0])
	ApplyEvent(&uncompacted, ev6)

	if replayedState.LastSeq != uncompacted.LastSeq {
		t.Fatalf("LastSeq mismatch: got %d, want %d", replayedState.LastSeq, uncompacted.LastSeq)
	}
	if replayedState.ActiveWave != uncompacted.ActiveWave {
		t.Fatalf("ActiveWave mismatch: got %q, want %q", replayedState.ActiveWave, uncompacted.ActiveWave)
	}
	if len(replayedState.MQEnqueued) != 0 {
		t.Fatalf("expected MQEnqueued empty after PR_MERGED, got %+v", replayedState.MQEnqueued)
	}
	if _, ok := replayedState.MergedPRs[101]; !ok {
		t.Fatalf("expected PR 101 in MergedPRs")
	}
}

func TestTailIdempotencyLimitAndNeedsSnapshot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".bsq")
	store, _, err := Open(Options{Dir: dir, CompactEvery: 4})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	for i := 0; i < 3; i++ {
		if _, err := store.Append(Envelope{Type: EventBuilderHeartbeat, Session: "FD-Test"}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	res, err := store.Tail(1, 1)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if res.NeedsSnapshot {
		t.Fatalf("did not expect NeedsSnapshot before compaction")
	}
	if len(res.Events) != 1 || res.Events[0].Seq != 2 {
		t.Fatalf("expected [Seq 2], got %+v", res.Events)
	}
	if res.LastSeq != 3 {
		t.Fatalf("expected LastSeq=3, got %d", res.LastSeq)
	}

	// Trigger compaction on 4th event.
	if _, err := store.Append(Envelope{Type: EventBuilderHeartbeat, Session: "FD-Test"}); err != nil {
		t.Fatalf("Append 4: %v", err)
	}

	// Cursor at seq 2 is now behind compacted range (earliest retained is SNAPSHOT_COMPACTED at seq 5).
	gapped, err := store.Tail(2, 0)
	if err != nil {
		t.Fatalf("Tail gapped: %v", err)
	}
	if !gapped.NeedsSnapshot {
		t.Fatalf("expected NeedsSnapshot=true when compaction gap exists")
	}

	// Cursor at seq 4 (snapshot LastSeq) is contiguous with marker at seq 5.
	contiguous, err := store.Tail(4, 0)
	if err != nil {
		t.Fatalf("Tail contiguous: %v", err)
	}
	if contiguous.NeedsSnapshot {
		t.Fatalf("expected NeedsSnapshot=false when cursor == snapshot LastSeq")
	}
	if len(contiguous.Events) != 1 || contiguous.Events[0].Seq != 5 {
		t.Fatalf("expected [Seq 5], got %+v", contiguous.Events)
	}
}

func TestConcurrentAppendTailReplayCompactRace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".bsq")
	store, _, err := Open(Options{
		Dir:          dir,
		Fsync:        FsyncNever,
		CompactEvery: 25,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	const writers = 4
	const perWriter = 15

	var wg sync.WaitGroup
	errs := make(chan error, 64)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if _, err := store.Append(Envelope{
					Type:    EventBuilderHeartbeat,
					Session: "FD-Race",
					Pane:    fmt.Sprintf("builder-%d", id),
				}); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}

	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := store.Tail(0, 10); err != nil {
					errs <- err
					return
				}
				if _, _, _, err := store.Replay(); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 3; i++ {
			if _, err := store.Compact(); err != nil {
				errs <- err
				return
			}
		}
	}()

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent error: %v", err)
	}

	state, _, diags, err := store.Replay()
	if err != nil {
		t.Fatalf("final Replay: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if state.LastSeq < writers*perWriter {
		t.Fatalf("expected LastSeq >= %d, got %d", writers*perWriter, state.LastSeq)
	}
}

func TestReconcile(t *testing.T) {
	state := SnapshotState{
		ActiveWave: "wave-1",
		ExpectedPanes: map[string]bool{
			"orchestrator": true,
			"cto":          true,
			"builder-1":    true,
		},
		Worktrees: map[string]WorktreeState{
			"/wt/builder-1": {Path: "/wt/builder-1"},
			"/wt/builder-2": {Path: "/wt/builder-2"},
		},
		MQEnqueued: map[int]MQEntry{
			10: {PR: 10},
			11: {PR: 11},
			12: {PR: 12},
		},
	}

	obs := ObservedRuntime{
		LivePanes: []string{"orchestrator", "cto"},
		Worktrees: []string{"/wt/builder-1", "/wt/orphan"},
		OpenPRs:   []int{10},
		MergedPRs: []int{11},
	}

	report := Reconcile(state, obs)
	if !report.HasActiveWave {
		t.Fatalf("expected HasActiveWave=true")
	}
	if len(report.MissingPanes) != 1 || report.MissingPanes[0] != "builder-1" {
		t.Fatalf("MissingPanes = %v, want [builder-1]", report.MissingPanes)
	}
	if len(report.MissingWorktrees) != 1 || report.MissingWorktrees[0] != "/wt/builder-2" {
		t.Fatalf("MissingWorktrees = %v, want [/wt/builder-2]", report.MissingWorktrees)
	}
	if len(report.OrphanWorktrees) != 1 || report.OrphanWorktrees[0] != "/wt/orphan" {
		t.Fatalf("OrphanWorktrees = %v, want [/wt/orphan]", report.OrphanWorktrees)
	}
	// PR 11 is in MergedPRs, PR 12 is absent from observed OpenPRs; PR 10 is still open.
	if len(report.OutOfBandMergedPRs) != 2 || report.OutOfBandMergedPRs[0] != 11 || report.OutOfBandMergedPRs[1] != 12 {
		t.Fatalf("OutOfBandMergedPRs = %v, want [11 12]", report.OutOfBandMergedPRs)
	}

	// When OpenPRs is nil (e.g. offline), only explicit MergedPRs are flagged.
	offlineReport := Reconcile(state, ObservedRuntime{
		LivePanes: []string{"orchestrator", "cto", "builder-1"},
		Worktrees: []string{"/wt/builder-1", "/wt/builder-2"},
		MergedPRs: []int{11},
	})
	if len(offlineReport.OutOfBandMergedPRs) != 1 || offlineReport.OutOfBandMergedPRs[0] != 11 {
		t.Fatalf("offline OutOfBandMergedPRs = %v, want [11]", offlineReport.OutOfBandMergedPRs)
	}
}

func TestUsageAttributionRoundTripAndCRC32(t *testing.T) {
	dir := t.TempDir()
	store, _, err := Open(Options{Dir: dir, Fsync: FsyncNever})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	wantUsage := &UsageAttribution{
		Backend:          "claude",
		Provider:         "anthropic",
		Model:            "claude-sonnet-4-6",
		CredentialMode:   "local_sub",
		InputTokens:      12_500,
		CachedTokens:     40_000,
		OutputTokens:     2_500,
		EstCostMicrosUSD: 87_000,
	}

	ev, err := store.Append(Envelope{
		Type:    EventTurnCompleted,
		Session: "FD-Usage",
		Pane:    "cto",
		TaskID:  "task-97",
		Usage:   wantUsage,
	})
	if err != nil {
		t.Fatalf("Append with Usage: %v", err)
	}
	if ev.Usage == nil || *ev.Usage != *wantUsage {
		t.Fatalf("appended Usage = %+v, want %+v", ev.Usage, wantUsage)
	}

	// Legacy envelope without Usage omits "usage" in JSON and preserves CRC compatibility.
	legacyEv, err := store.Append(Envelope{
		Type:    EventBuilderHeartbeat,
		Session: "FD-Usage",
	})
	if err != nil {
		t.Fatalf("Append without Usage: %v", err)
	}
	rawLegacy, err := json.Marshal(legacyEv)
	if err != nil {
		t.Fatalf("Marshal legacy: %v", err)
	}
	if bytes.Contains(rawLegacy, []byte(`"usage"`)) {
		t.Fatalf("expected omitempty to omit usage when nil, got %s", rawLegacy)
	}

	events, diags, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if events[0].Usage == nil || *events[0].Usage != *wantUsage {
		t.Fatalf("round-tripped Usage = %+v, want %+v", events[0].Usage, wantUsage)
	}
	if events[1].Usage != nil {
		t.Fatalf("expected nil Usage on legacy event, got %+v", events[1].Usage)
	}

	// Tampering with Usage on disk must trigger a CRC32 mismatch diagnostic.
	ledgerPath := filepath.Join(dir, ledgerFileName)
	content, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	tampered := bytes.Replace(content, []byte(`"output_tokens":2500`), []byte(`"output_tokens":9999`), 1)
	if bytes.Equal(content, tampered) {
		t.Fatal("failed to tamper ledger content")
	}
	if err := os.WriteFile(ledgerPath, tampered, 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	validEvents, tamperDiags, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll after tamper: %v", err)
	}
	if len(validEvents) != 1 || len(tamperDiags) != 1 {
		t.Fatalf("expected 1 valid event and 1 CRC diagnostic after Usage tamper, got %d events, %d diags", len(validEvents), len(tamperDiags))
	}
}

func TestApprovalLifecycleAndRevision(t *testing.T) {
	dir := t.TempDir()
	store, _, err := Open(Options{Dir: dir, Fsync: FsyncNever})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if !IsCriticalEvent(EventApprovalOpened) || !IsCriticalEvent(EventApprovalResolved) {
		t.Fatal("approval events must be critical")
	}

	openPayload, _ := json.Marshal(ApprovalInfo{
		ID:       "apr-1",
		DedupKey: "dedup-1",
		Channel:  "ipc",
		Session:  "FD-test",
		Kind:     "permission",
		Title:    "Write foo.go",
	})
	if _, err := store.Append(Envelope{
		Type:    EventApprovalOpened,
		Session: "FD-test",
		TaskID:  "apr-1",
		Payload: openPayload,
	}); err != nil {
		t.Fatalf("Append open: %v", err)
	}

	state, _, _, err := store.Replay()
	if err != nil {
		t.Fatalf("Replay after open: %v", err)
	}
	if state.ApprovalRevision != 1 {
		t.Fatalf("ApprovalRevision = %d, want 1", state.ApprovalRevision)
	}
	if _, ok := state.OpenApprovals["apr-1"]; !ok {
		t.Fatalf("expected apr-1 in OpenApprovals")
	}
	rep := Reconcile(state, ObservedRuntime{})
	if len(rep.PendingApprovals) != 1 || rep.PendingApprovals[0] != "apr-1" {
		t.Fatalf("PendingApprovals = %v, want [apr-1]", rep.PendingApprovals)
	}

	resPayload, _ := json.Marshal(ApprovalResolvedPayload{
		ApprovalID: "apr-1",
		Channel:    "ipc",
		Action:     "approve",
		Resolution: "approve",
	})
	if _, err := store.Append(Envelope{
		Type:    EventApprovalResolved,
		Session: "FD-test",
		TaskID:  "apr-1",
		Payload: resPayload,
	}); err != nil {
		t.Fatalf("Append resolve: %v", err)
	}

	state, _, _, err = store.Replay()
	if err != nil {
		t.Fatalf("Replay after resolve: %v", err)
	}
	if state.ApprovalRevision != 2 {
		t.Fatalf("ApprovalRevision = %d, want 2", state.ApprovalRevision)
	}
	if len(state.OpenApprovals) != 0 {
		t.Fatalf("expected 0 OpenApprovals, got %d", len(state.OpenApprovals))
	}
	if _, ok := state.ResolvedApprovals["apr-1"]; !ok {
		t.Fatalf("expected apr-1 in ResolvedApprovals")
	}

	// Replaying an identical APPROVAL_OPENED for an already-resolved ID must not re-open it.
	if _, err := store.Append(Envelope{
		Type:    EventApprovalOpened,
		Session: "FD-test",
		TaskID:  "apr-1",
		Payload: openPayload,
	}); err != nil {
		t.Fatalf("Append duplicate open: %v", err)
	}
	state, _, _, err = store.Replay()
	if err != nil {
		t.Fatalf("Replay after duplicate open: %v", err)
	}
	if len(state.OpenApprovals) != 0 {
		t.Fatalf("resolved approval apr-1 must not be re-opened, got %+v", state.OpenApprovals)
	}
}
