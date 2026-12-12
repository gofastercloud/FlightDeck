package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestBuildRecoveryBriefing_PriorityOrderingAndDeterministicHash(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	contractsDir := filepath.Join(workdir, ".bsq", "contracts")
	if err := os.MkdirAll(contractsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contractsDir, "wave-3.md"), []byte("Own briefing.go and reset.go only."), 0o640); err != nil {
		t.Fatal(err)
	}

	baseTS := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	events := make([]ledger.Envelope, 0, 20)
	for i := 1; i <= 20; i++ {
		events = append(events, ledger.Envelope{
			Seq:     uint64(i),
			TS:      baseTS.Add(time.Duration(i) * time.Minute),
			Type:    ledger.EventBuilderHeartbeat,
			Session: "FD-Test",
			Pane:    "builder-1",
			TaskID:  "wave-3",
			Payload: json.RawMessage(fmt.Sprintf(`{"step":%d}`, i)),
		})
	}
	// Reverse input order to verify deterministic chronological sorting and last-15 slicing.
	reversed := make([]ledger.Envelope, len(events))
	for i := range events {
		reversed[i] = events[len(events)-1-i]
	}

	snap := &ledger.SnapshotState{
		Session:    "FD-Test",
		ActiveWave: "wave-3",
		LastVerdicts: map[string]json.RawMessage{
			"pr-3c": json.RawMessage(`{"verdict":"NEEDS_FIX","summary":"missing test"}`),
		},
		OpenEscalations: map[string]ledger.EscalationInfo{
			"esc-1": {ID: "esc-1", Pane: "orchestrator", Reason: "watchdog threshold"},
		},
		Worktrees: map[string]ledger.WorktreeState{
			"/tmp/wt-a": {Path: "/tmp/wt-a", Branch: "feat/a", Pane: "builder-1", TaskID: "t1"},
			"/tmp/wt-b": {Path: "/tmp/wt-b", Branch: "feat/b", Pane: "builder-2", TaskID: "t2"},
		},
		MQEnqueued: map[int]ledger.MQEntry{
			42: {PR: 42, Branch: "feat/a", TaskID: "t1"},
		},
		RecentEvents: reversed,
	}

	opts := RecoveryBriefingOptions{
		Session:      "FD-Test",
		Role:         "orchestrator",
		Pane:         "orchestrator",
		ResetAttempt: 2,
		MergePolicy:  "auto",
		YOLO:         true,
		Goal:         "Ship PR-3C recovery briefing and PGID reap",
		Reason:       "watchdog_stall",
		Workdir:      workdir,
		Snapshot:     snap,
		PortLeases: []PortLease{
			{Slot: 1, BasePort: 20010, Stride: 10, PGID: 9999, Session: "FD-Test", WorktreePath: "/tmp/wt-a"},
		},
		Getenv: func(string) string { return "" },
		GitOutput: func(_ string, args ...string) (string, error) {
			if len(args) > 0 && args[0] == "status" {
				return " M internal/bsq/reset.go\n", nil
			}
			return " internal/bsq/reset.go | 12 +++++++-----\n", nil
		},
	}

	b1 := BuildRecoveryBriefing(opts)
	b2 := BuildRecoveryBriefing(opts)

	if b1.Content != b2.Content || b1.Hash != b2.Hash {
		t.Fatalf("expected deterministic output and hash; got diff\nb1.Hash=%s\nb2.Hash=%s", b1.Hash, b2.Hash)
	}
	if len(b1.Hash) != 64 {
		t.Errorf("expected 64-char SHA-256 hex, got %d chars (%q)", len(b1.Hash), b1.Hash)
	}
	if b1.ByteLen != len(b1.Content) {
		t.Errorf("ByteLen=%d != len(Content)=%d", b1.ByteLen, len(b1.Content))
	}
	if b1.MaxBytes != int(bsq.DefaultResetBriefingMaxBytes) {
		t.Errorf("MaxBytes=%d, want %d", b1.MaxBytes, bsq.DefaultResetBriefingMaxBytes)
	}
	if b1.ByteLen > b1.MaxBytes {
		t.Errorf("ByteLen=%d exceeds MaxBytes=%d", b1.ByteLen, b1.MaxBytes)
	}
	if !slices.Equal(b1.SectionsIncluded, []string{"P0", "P1", "P2", "P3", "P4"}) {
		t.Errorf("SectionsIncluded = %v, want [P0 P1 P2 P3 P4]", b1.SectionsIncluded)
	}

	// Verify strict priority ordering in output.
	idxP0 := strings.Index(b1.Content, "## P0")
	idxP1 := strings.Index(b1.Content, "## P1")
	idxP2 := strings.Index(b1.Content, "## P2")
	idxP3 := strings.Index(b1.Content, "## P3")
	idxP4 := strings.Index(b1.Content, "## P4")
	if !(idxP0 >= 0 && idxP0 < idxP1 && idxP1 < idxP2 && idxP2 < idxP3 && idxP3 < idxP4) {
		t.Errorf("sections out of order: P0=%d P1=%d P2=%d P3=%d P4=%d", idxP0, idxP1, idxP2, idxP3, idxP4)
	}

	// Verify last 15 events only (#6..#20, not #1..#5).
	if strings.Contains(b1.Content, "[#5 ") {
		t.Errorf("expected event #5 to be trimmed from last 15 events")
	}
	if !strings.Contains(b1.Content, "[#6 ") || !strings.Contains(b1.Content, "[#20 ") {
		t.Errorf("expected events #6 and #20 in P3 section")
	}
	if !strings.Contains(b1.Content, "Own briefing.go and reset.go only.") {
		t.Errorf("expected contract summary in P0")
	}
}

func TestBuildRecoveryBriefing_BudgetAndPriorityTruncation(t *testing.T) {
	t.Parallel()
	bigEvents := make([]ledger.Envelope, 0, 15)
	for i := 1; i <= 15; i++ {
		bigEvents = append(bigEvents, ledger.Envelope{
			Seq:     uint64(i),
			TS:      time.Date(2026, 12, 10, 4, i, 0, 0, time.UTC),
			Type:    ledger.EventBuilderHeartbeat,
			Pane:    "builder-1",
			TaskID:  "wave-3",
			Payload: json.RawMessage(fmt.Sprintf(`{"detail":"%s"}`, strings.Repeat("x", 300))),
		})
	}

	opts := RecoveryBriefingOptions{
		Session:      "FD-Cap",
		Role:         "orchestrator",
		Pane:         "orchestrator",
		ResetAttempt: 3,
		MergePolicy:  "ci-green",
		WaveID:       "wave-3",
		Goal:         "Preserve P0 under tight budget",
		Snapshot: &ledger.SnapshotState{
			RecentEvents: bigEvents,
			Worktrees: map[string]ledger.WorktreeState{
				"/tmp/wt-long": {Path: "/tmp/wt-long", Branch: strings.Repeat("b", 400)},
			},
		},
		GitOutput: func(_ string, args ...string) (string, error) {
			return strings.Repeat("M file.go\n", 400), nil
		},
		Getenv: func(k string) string {
			if k == bsq.EnvResetBriefingMaxBytes {
				return "1024"
			}
			return ""
		},
	}

	b := BuildRecoveryBriefing(opts)
	if b.MaxBytes != 1024 {
		t.Fatalf("MaxBytes = %d, want 1024", b.MaxBytes)
	}
	if len(b.Content) > 1024 {
		t.Fatalf("Content len %d exceeds MaxBytes 1024", len(b.Content))
	}
	if !b.Truncated {
		t.Errorf("expected Truncated=true under 1024 byte cap")
	}
	if !slices.Contains(b.SectionsIncluded, "P0") {
		t.Errorf("expected P0 to be preserved, got SectionsIncluded=%v", b.SectionsIncluded)
	}
	if !strings.Contains(b.Content, "Preserve P0 under tight budget") {
		t.Errorf("expected P0 goal text to be preserved")
	}
	if slices.Contains(b.SectionsIncluded, "P4") {
		t.Errorf("expected lower-priority P4 to be omitted under 1024 byte cap, got %v", b.SectionsIncluded)
	}
}

func TestBuildRecoveryBriefing_UTF8SafeTruncation(t *testing.T) {
	t.Parallel()
	multiByteGoal := strings.Repeat("日本語🚀—", 400)
	for _, capBytes := range []int{64, 256, 1024, 2048} {
		b := BuildRecoveryBriefing(RecoveryBriefingOptions{
			Session:      "FD-UTF8",
			Role:         "orchestrator",
			Pane:         "orchestrator",
			ResetAttempt: 1,
			MergePolicy:  "auto",
			Goal:         multiByteGoal,
			MaxBytes:     capBytes,
			GitOutput: func(_ string, _ ...string) (string, error) {
				return strings.Repeat("M 日本語.go\n", 100), nil
			},
		})
		if len(b.Content) > capBytes {
			t.Fatalf("cap=%d: len(Content)=%d exceeds cap", capBytes, len(b.Content))
		}
		if !utf8.ValidString(b.Content) {
			t.Fatalf("cap=%d: truncated content is not valid UTF-8", capBytes)
		}
	}
}

func TestBriefingPath_SanitisesTraversal(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	p := BriefingPath(workdir, "../../etc/passwd")
	rel, err := filepath.Rel(bsq.RepoStateDir(workdir), p)
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}
	if strings.Contains(rel, "..") || strings.ContainsRune(rel, filepath.Separator) {
		t.Fatalf("unsafe briefing path %q (rel=%q)", p, rel)
	}
	if !strings.HasPrefix(filepath.Base(p), "reset-briefing-") || !strings.HasSuffix(p, ".md") {
		t.Fatalf("unexpected briefing filename %q", p)
	}
}

func TestWriteAndConsumeRecoveryBriefing_GitRepo(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, string(out))
	}

	b := BuildRecoveryBriefing(RecoveryBriefingOptions{
		Session:      "FD-Git",
		Role:         "orchestrator",
		Pane:         "orchestrator",
		ResetAttempt: 1,
		MergePolicy:  "auto",
		Workdir:      repo,
	})

	path, err := WriteRecoveryBriefing(repo, "orchestrator", b)
	if err != nil {
		t.Fatalf("WriteRecoveryBriefing: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat briefing: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o640 {
		t.Errorf("briefing file mode = %o, want 0640", perm)
	}

	excludeData, err := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("read git info/exclude: %v", err)
	}
	if !strings.Contains(string(excludeData), ".bsq/") {
		t.Errorf("expected .bsq/ in git info/exclude, got:\n%s", string(excludeData))
	}

	got, err := ConsumeRecoveryBriefing(path)
	if err != nil {
		t.Fatalf("ConsumeRecoveryBriefing: %v", err)
	}
	if got != strings.TrimSpace(b.Content) {
		t.Errorf("consumed content mismatch")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected original briefing path to be renamed away, stat err=%v", err)
	}
	if _, err := os.Stat(path + ".injected"); err != nil {
		t.Errorf("expected .injected file to exist: %v", err)
	}
	if _, err := ConsumeRecoveryBriefing(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected second ConsumeRecoveryBriefing to fail with ErrNotExist, got %v", err)
	}
}

func TestBuildRecoveryBriefing_FallbackVerdictFromDisk(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	verdictDir := filepath.Join(workdir, ".bsq", "verdicts")
	if err := os.MkdirAll(verdictDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verdictDir, "001.json"), []byte(`{"verdict":"PASS"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verdictDir, "002.json"), []byte(`{"verdict":"FAIL","reason":"race"}`), 0o640); err != nil {
		t.Fatal(err)
	}

	b := BuildRecoveryBriefing(RecoveryBriefingOptions{
		Session: "FD-DiskVerdict",
		Role:    "orchestrator",
		Pane:    "orchestrator",
		Workdir: workdir,
		GitOutput: func(_ string, _ ...string) (string, error) {
			return "", nil
		},
	})
	if !strings.Contains(b.Content, "002.json") || !strings.Contains(b.Content, `"FAIL"`) {
		t.Errorf("expected latest disk verdict 002.json in P2, got:\n%s", b.Content)
	}
}

func TestBuildRecoveryBriefing_CompactsP3IndentationAndEmptyFields(t *testing.T) {
	t.Parallel()
	baseTS := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	events := make([]ledger.Envelope, 0, 15)
	for i := 1; i <= 14; i++ {
		prettyPayload := fmt.Sprintf("{\n  \"step\": %d,\n  \"passed\": false,\n  \"exit_code\": 0,\n  \"msg\": \"ok\",\n  \"empty_str\": \"\",\n  \"nil_val\": null,\n  \"empty_arr\": [],\n  \"empty_obj\": {}\n}", i)
		events = append(events, ledger.Envelope{
			Seq:     uint64(i),
			TS:      baseTS.Add(time.Duration(i) * time.Minute),
			Type:    ledger.EventBuilderHeartbeat,
			Pane:    "builder-1",
			TaskID:  "wave-2",
			Payload: json.RawMessage(prettyPayload),
		})
	}
	// Event 15 has only empty fields; payload should be omitted cleanly.
	events = append(events, ledger.Envelope{
		Seq:     15,
		TS:      baseTS.Add(15 * time.Minute),
		Type:    ledger.EventBuilderHeartbeat,
		Pane:    "builder-1",
		TaskID:  "wave-2",
		Payload: json.RawMessage("{\n  \"empty_str\": \"\",\n  \"nil_val\": null,\n  \"empty_arr\": []\n}"),
	})

	b := BuildRecoveryBriefing(RecoveryBriefingOptions{
		Session: "FD-Compact",
		Role:    "orchestrator",
		Pane:    "orchestrator",
		Snapshot: &ledger.SnapshotState{
			RecentEvents: events,
		},
		GitOutput: func(_ string, _ ...string) (string, error) {
			return "", nil
		},
	})

	if b.ByteLen > 8000 {
		t.Errorf("expected compact recovery briefing < 8000 bytes (~2k tokens), got %d", b.ByteLen)
	}
	if strings.Contains(b.Content, "  \"step\"") {
		t.Errorf("expected raw JSON indentation to be stripped in P3:\n%s", b.Content)
	}
	for _, stripped := range []string{"empty_str", "nil_val", "empty_arr", "empty_obj"} {
		if strings.Contains(b.Content, stripped) {
			t.Errorf("expected empty field %q to be stripped from P3:\n%s", stripped, b.Content)
		}
	}
	for _, kept := range []string{`"step":1`, `"step":14`, `"passed":false`, `"exit_code":0`, `"msg":"ok"`} {
		if !strings.Contains(b.Content, kept) {
			t.Errorf("expected load-bearing field %q to be preserved in P3:\n%s", kept, b.Content)
		}
	}
	if !strings.Contains(b.Content, "[#15 ") || strings.Contains(b.Content, "[#15 2026-12-10T04:15:00Z builder.heartbeat] pane=builder-1 task=wave-2 {") {
		t.Errorf("expected event #15 to omit empty-only JSON payload:\n%s", b.Content)
	}
}
