package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFormatJSON_MergeQueueCriticAndWatchdog(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt: now,
		Agents: []AgentSummary{
			{
				ID:            "b1",
				Name:          "b1",
				Role:          "worker",
				State:         StateBlocked,
				WatchdogState: WatchdogBlockedEscalated,
			},
		},
		CriticStats: &CriticStats{
			Total:        2,
			Passed:       2,
			Failed:       0,
			LatestTaskID: "task-2",
			LatestResult: "PASS",
		},
		MergeQueue: &MergeQueueSummary{
			BaseBranch: "main",
			Total:      1,
			Queued:     1,
			Items:      []MergeQueueItem{{PRNumber: 55, State: "QUEUED"}},
		},
		WorktreeCount:    5,
		LocalBranchCount: 9,
	}

	raw, err := FormatJSON(snap, JSONOptions{Session: "FD-Test", Role: "orchestrator"})
	if err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}
	var decoded JSONSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if decoded.WorktreeCount != 5 || decoded.LocalBranchCount != 9 {
		t.Fatalf("decoded counts = (%d, %d), want (5, 9)", decoded.WorktreeCount, decoded.LocalBranchCount)
	}
	if decoded.State != "blocked" {
		t.Fatalf("decoded.State = %q, want blocked", decoded.State)
	}
	if len(decoded.Agents) != 1 || decoded.Agents[0].WatchdogState != string(WatchdogBlockedEscalated) {
		t.Fatalf("decoded.Agents = %+v", decoded.Agents)
	}
	if decoded.CriticStats == nil || decoded.CriticStats.Passed != 2 {
		t.Fatalf("decoded.CriticStats = %+v", decoded.CriticStats)
	}
	if decoded.MergeQueue == nil || decoded.MergeQueue.Total != 1 || decoded.MergeQueue.Items[0].PRNumber != 55 {
		t.Fatalf("decoded.MergeQueue = %+v", decoded.MergeQueue)
	}
}

func TestScanBrain_RepoLocalCriticAndMQTelemetry(t *testing.T) {
	workdir := t.TempDir()

	// Gracefully absent when files do not exist
	emptySnap := ScanBrain(ScanOptions{Workdir: workdir})
	if emptySnap.CriticStats != nil || emptySnap.MergeQueue != nil {
		t.Fatalf("expected nil telemetry when .flightdeck files absent, got critic=%+v mq=%+v", emptySnap.CriticStats, emptySnap.MergeQueue)
	}

	verdictsDir := filepath.Join(workdir, ".flightdeck", "verdicts")
	mqDir := filepath.Join(workdir, ".flightdeck", "mq")
	if err := os.MkdirAll(verdictsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mqDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(verdictsDir, "t1-attempt-1.json"), []byte(`{"task_id":"t1","verdict":"FAIL","attempt":1,"created_at":"2026-12-10T10:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verdictsDir, "t1-attempt-2.json"), []byte(`{"task_id":"t1","verdict":"PASS","attempt":2,"created_at":"2026-12-10T10:05:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mqDir, "queue.json"), []byte(`{"schema_version":"1.0","base_branch":"main","paused":false,"items":[{"pr_number":71,"task_id":"t1","state":"BATCH_VERIFY"},{"pr_number":72,"task_id":"t2","state":"QUEUED"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := ScanBrain(ScanOptions{Workdir: workdir})
	if snap.CriticStats == nil || snap.CriticStats.Total != 2 || snap.CriticStats.Passed != 1 || snap.CriticStats.Failed != 1 || snap.CriticStats.LatestResult != "PASS" {
		t.Fatalf("unexpected CriticStats: %+v", snap.CriticStats)
	}
	if snap.MergeQueue == nil || snap.MergeQueue.Total != 2 || snap.MergeQueue.Verifying != 1 || snap.MergeQueue.Queued != 1 {
		t.Fatalf("unexpected MergeQueue: %+v", snap.MergeQueue)
	}
}
