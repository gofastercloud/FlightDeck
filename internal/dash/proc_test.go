package dash

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTailCacheScanBrainIncrementalAndEdgeCases(t *testing.T) {
	brainDir := t.TempDir()
	convID := "conv-tail-1"
	logDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trPath := filepath.Join(logDir, "transcript.jsonl")

	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	line1 := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"build feature"}`+"\n", t0.Format(time.RFC3339))
	line2 := fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4","input_tokens":100,"cache_read_tokens":50,"output_tokens":20,"tool_calls":[{"name":"run_command","args":{"toolSummary":"Run tests"}}]}`+"\n", t0.Add(10*time.Second).Format(time.RFC3339))
	if err := os.WriteFile(trPath, []byte(line1+line2), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(trPath, t0.Add(10*time.Second), t0.Add(10*time.Second))

	cache := NewTailCache()
	now1 := t0.Add(20 * time.Second)
	snap1 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now1,
		TailCache: cache,
	})
	if len(snap1.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(snap1.Agents))
	}
	a1 := snap1.Agents[0]
	if a1.TranscriptPath != trPath {
		t.Errorf("TranscriptPath = %q, want %q", a1.TranscriptPath, trPath)
	}
	wantOffset1 := int64(len(line1) + len(line2))
	if a1.ByteOffset != wantOffset1 {
		t.Errorf("ByteOffset = %d, want %d", a1.ByteOffset, wantOffset1)
	}
	if a1.Turns != 1 || a1.ToolCalls != 1 || a1.InputTokens != 100 {
		t.Errorf("unexpected metrics after initial scan: %+v", a1)
	}
	if a1.State != StateWorking {
		t.Errorf("State = %q, want %q", a1.State, StateWorking)
	}

	cur1, ok := cache.Cursor(trPath)
	if !ok || cur1.ByteOffset != wantOffset1 || cur1.Inode == 0 {
		t.Fatalf("unexpected cached cursor: ok=%v cur=%+v", ok, cur1)
	}

	// Zero-read cache hit: advance Now past WorkingToolTTL (90s) without touching file.
	now2 := t0.Add(3 * time.Minute)
	snap2 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now2,
		TailCache: cache,
	})
	if len(snap2.Agents) != 1 {
		t.Fatalf("expected 1 agent on cache hit, got %d", len(snap2.Agents))
	}
	a2 := snap2.Agents[0]
	if a2.State != StateIdle {
		t.Errorf("expected StateIdle after advancing Now on cache hit, got %q", a2.State)
	}
	if a2.ByteOffset != wantOffset1 || !a2.LastGrowthAt.Equal(a1.LastGrowthAt) {
		t.Errorf("cache hit should preserve ByteOffset/LastGrowthAt: got (%d, %v), want (%d, %v)",
			a2.ByteOffset, a2.LastGrowthAt, wantOffset1, a1.LastGrowthAt)
	}

	// Partial trailing line without '\n': must NOT advance ByteOffset or parse partial line.
	f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	partial := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4","input_tokens":50`, now2.Format(time.RFC3339))
	if _, err := f.WriteString(partial); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	now3 := now2.Add(5 * time.Second)
	snap3 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now3,
		TailCache: cache,
	})
	if snap3.Agents[0].ByteOffset != wantOffset1 || snap3.Agents[0].Turns != 1 {
		t.Fatalf("partial line should not advance offset or turns: offset=%d turns=%d",
			snap3.Agents[0].ByteOffset, snap3.Agents[0].Turns)
	}

	// Complete the partial line with '\n': must parse and advance ByteOffset & LastGrowthAt.
	f, err = os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	rest := fmt.Sprintf(`,"output_tokens":10,"tool_calls":[]}` + "\n")
	if _, err := f.WriteString(rest); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	now4 := now3.Add(5 * time.Second)
	snap4 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now4,
		TailCache: cache,
	})
	a4 := snap4.Agents[0]
	wantOffset4 := wantOffset1 + int64(len(partial)+len(rest))
	if a4.ByteOffset != wantOffset4 || a4.Turns != 2 || a4.InputTokens != 150 {
		t.Fatalf("completed append failed: offset=%d (want %d), turns=%d, in=%d",
			a4.ByteOffset, wantOffset4, a4.Turns, a4.InputTokens)
	}
	if !a4.LastGrowthAt.Equal(now4) {
		t.Errorf("LastGrowthAt = %v, want %v", a4.LastGrowthAt, now4)
	}

	// File truncation reset (size < ByteOffset): must reset to 0 and re-parse cleanly.
	truncLine := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"input_tokens":77,"output_tokens":5}`+"\n", now4.Add(10*time.Second).Format(time.RFC3339))
	if err := os.WriteFile(trPath, []byte(truncLine), 0o644); err != nil {
		t.Fatal(err)
	}
	now5 := now4.Add(15 * time.Second)
	snap5 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now5,
		TailCache: cache,
	})
	a5 := snap5.Agents[0]
	if a5.ByteOffset != int64(len(truncLine)) || a5.Turns != 1 || a5.InputTokens != 77 {
		t.Fatalf("truncation reset failed: offset=%d turns=%d in=%d", a5.ByteOffset, a5.Turns, a5.InputTokens)
	}

	// Inode replacement reset: write to temp file and rename over trPath.
	replPath := trPath + ".tmp"
	replLine := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"input_tokens":88,"output_tokens":9}`+"\n", now5.Add(10*time.Second).Format(time.RFC3339))
	if err := os.WriteFile(replPath, []byte(replLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replPath, trPath); err != nil {
		t.Fatal(err)
	}
	now6 := now5.Add(15 * time.Second)
	snap6 := ScanBrain(ScanOptions{
		BrainDir:  brainDir,
		Now:       now6,
		TailCache: cache,
	})
	a6 := snap6.Agents[0]
	if a6.ByteOffset != int64(len(replLine)) || a6.Turns != 1 || a6.InputTokens != 88 {
		t.Fatalf("inode replacement reset failed: offset=%d turns=%d in=%d", a6.ByteOffset, a6.Turns, a6.InputTokens)
	}

	// SnapshotCursors & Reset.
	snapped := cache.SnapshotCursors()
	if len(snapped) != 1 {
		t.Fatalf("SnapshotCursors len = %d, want 1", len(snapped))
	}
	cache.Reset()
	if len(cache.SnapshotCursors()) != 0 {
		t.Fatalf("expected empty cursors after Reset()")
	}

	// Nil TailCache preserves full scan and populates TranscriptPath/ByteOffset/LastGrowthAt.
	snapNil := ScanBrain(ScanOptions{
		BrainDir: brainDir,
		Now:      now6,
	})
	if len(snapNil.Agents) != 1 || snapNil.Agents[0].ByteOffset != int64(len(replLine)) || snapNil.Agents[0].TranscriptPath != trPath {
		t.Fatalf("nil TailCache scan unexpected: %+v", snapNil.Agents)
	}
}

func TestTailCacheScanClaudeIncrementalAndEdgeCases(t *testing.T) {
	claudeDir := t.TempDir()
	workdir := "/tmp/test-claude-proj"
	projDir := filepath.Join(claudeDir, "projects", EncodeClaudeProjectPath(workdir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trPath := filepath.Join(projDir, "sess-1.jsonl")

	t0 := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
	line1 := fmt.Sprintf(`{"type":"user","sessionId":"sess-1","cwd":%q,"timestamp":%q,"message":{"role":"user","content":"fix bug"}}`+"\n", workdir, t0.Format(time.RFC3339Nano))
	line2 := fmt.Sprintf(`{"type":"assistant","sessionId":"sess-1","cwd":%q,"timestamp":%q,"message":{"id":"msg-1","role":"assistant","model":"claude-sonnet-4","stop_reason":"tool_use","usage":{"input_tokens":200,"cache_read_input_tokens":50,"output_tokens":30},"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{"command":"go test ./..."}}]}}`+"\n", workdir, t0.Add(5*time.Second).Format(time.RFC3339Nano))
	if err := os.WriteFile(trPath, []byte(line1+line2), 0o644); err != nil {
		t.Fatal(err)
	}

	cache := NewTailCache()
	now1 := t0.Add(10 * time.Second)
	snap1 := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   workdir,
		Now:       now1,
		TailCache: cache,
	})
	if len(snap1.Agents) != 1 {
		t.Fatalf("expected 1 claude agent, got %d", len(snap1.Agents))
	}
	a1 := snap1.Agents[0]
	wantOffset1 := int64(len(line1) + len(line2))
	if a1.TranscriptPath != trPath || a1.ByteOffset != wantOffset1 || a1.Turns != 1 || a1.ToolCalls != 1 {
		t.Fatalf("unexpected initial claude summary: %+v", a1)
	}
	if a1.State != StateWorking {
		t.Errorf("State = %q, want %q", a1.State, StateWorking)
	}

	// Zero-read cache hit with custom WorkingToolTTL=5s (age is 10s -> Idle).
	snapCustom := ScanClaude(ClaudeScanOptions{
		ClaudeDir:      claudeDir,
		Workdir:        workdir,
		Now:            now1,
		TailCache:      cache,
		WorkingToolTTL: 5 * time.Second,
	})
	if snapCustom.Agents[0].State != StateIdle {
		t.Errorf("expected StateIdle with WorkingToolTTL=5s, got %q", snapCustom.Agents[0].State)
	}

	// Append partial line without '\n', then complete it.
	partial := fmt.Sprintf(`{"type":"assistant","sessionId":"sess-1","cwd":%q,"timestamp":%q`, workdir, now1.Add(5*time.Second).Format(time.RFC3339Nano))
	f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(partial); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	snap2 := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   workdir,
		Now:       now1.Add(6 * time.Second),
		TailCache: cache,
	})
	if snap2.Agents[0].ByteOffset != wantOffset1 || snap2.Agents[0].Turns != 1 {
		t.Fatalf("partial claude line should not advance offset/turns: %+v", snap2.Agents[0])
	}

	rest := `,"message":{"id":"msg-2","role":"assistant","model":"claude-sonnet-4","stop_reason":"end_turn","usage":{"input_tokens":120,"output_tokens":40},"content":[{"type":"text","text":"done"}]}}` + "\n"
	f, err = os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(rest); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	now3 := now1.Add(10 * time.Second)
	snap3 := ScanClaude(ClaudeScanOptions{
		ClaudeDir: claudeDir,
		Workdir:   workdir,
		Now:       now3,
		TailCache: cache,
	})
	a3 := snap3.Agents[0]
	if a3.Turns != 2 || a3.InputTokens != 320 || a3.State != StateWaiting || !a3.LastGrowthAt.Equal(now3) {
		t.Fatalf("unexpected claude summary after append: %+v", a3)
	}
}

func TestResolveWatchdogThresholds(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".flightdeck.env")
	content := strings.Join([]string{
		"# comment",
		`export FLIGHTDECK_WATCHDOG_STALL_AFTER="8m"`,
		`FLIGHTDECK_WATCHDOG_ACTIVE_PROCS='go,pytest,ninja'`,
	}, "\n")
	if err := os.WriteFile(envFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	emptyGetenv := func(string) string { return "" }

	// 1. Default when nothing set.
	if got := ResolveWatchdogStallAfter(0, t.TempDir(), emptyGetenv); got != DefaultWatchdogStallAfter {
		t.Errorf("default StallAfter = %v, want %v", got, DefaultWatchdogStallAfter)
	}
	if got := ResolveWatchdogActiveProcs(nil, t.TempDir(), emptyGetenv); len(got) == 0 || got[0] != "go" {
		t.Errorf("default ActiveProcs unexpected: %v", got)
	}

	// 2. .flightdeck.env fallback.
	if got := ResolveWatchdogStallAfter(0, dir, emptyGetenv); got != 8*time.Minute {
		t.Errorf(".flightdeck.env StallAfter = %v, want 8m", got)
	}
	if got := ResolveWatchdogActiveProcs(nil, dir, emptyGetenv); strings.Join(got, ",") != "go,pytest,ninja" {
		t.Errorf(".flightdeck.env ActiveProcs = %v, want [go pytest ninja]", got)
	}

	// 3. getenv overrides .flightdeck.env.
	mockGetenv := func(k string) string {
		switch k {
		case EnvWatchdogStallAfter:
			return "3m"
		case EnvWatchdogActiveProcs:
			return "cargo, rustc, CARGO"
		default:
			return ""
		}
	}
	if got := ResolveWatchdogStallAfter(0, dir, mockGetenv); got != 3*time.Minute {
		t.Errorf("getenv StallAfter = %v, want 3m", got)
	}
	if got := ResolveWatchdogActiveProcs(nil, dir, mockGetenv); strings.Join(got, ",") != "cargo,rustc" {
		t.Errorf("getenv ActiveProcs = %v, want [cargo rustc]", got)
	}

	// 4. Explicit overrides getenv and .flightdeck.env.
	if got := ResolveWatchdogStallAfter(90*time.Second, dir, mockGetenv); got != 90*time.Second {
		t.Errorf("explicit StallAfter = %v, want 90s", got)
	}
	if got := ResolveWatchdogActiveProcs([]string{"make", "tsc"}, dir, mockGetenv); strings.Join(got, ",") != "make,tsc" {
		t.Errorf("explicit ActiveProcs = %v, want [make tsc]", got)
	}

	// 5. bsq.env beats .bsq.env which beats .flightdeck.env.
	if err := os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte("BSQ_WATCHDOG_STALL_AFTER=11m\nBSQ_WATCHDOG_ACTIVE_PROCS=rustc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWatchdogStallAfter(0, dir, emptyGetenv); got != 11*time.Minute {
		t.Errorf(".bsq.env StallAfter = %v, want 11m", got)
	}
	if got := ResolveWatchdogActiveProcs(nil, dir, emptyGetenv); strings.Join(got, ",") != "rustc" {
		t.Errorf(".bsq.env ActiveProcs = %v, want [rustc]", got)
	}

	if err := os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_WATCHDOG_STALL_AFTER=14m\nBSQ_WATCHDOG_ACTIVE_PROCS=go,make\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWatchdogStallAfter(0, dir, emptyGetenv); got != 14*time.Minute {
		t.Errorf("bsq.env StallAfter = %v, want 14m", got)
	}
	if got := ResolveWatchdogActiveProcs(nil, dir, emptyGetenv); strings.Join(got, ",") != "go,make" {
		t.Errorf("bsq.env ActiveProcs = %v, want [go make]", got)
	}
}

func TestParseLinuxProcStat(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantPID  int
		wantPPID int
		wantSt   string
		wantComm string
		wantErr  bool
	}{
		{
			name:     "standard",
			raw:      "1234 (go) S 100 1234 1234 0 -1 4194304 10 0 0 0",
			wantPID:  1234,
			wantPPID: 100,
			wantSt:   "S",
			wantComm: "go",
		},
		{
			name:     "spaces and parens in comm",
			raw:      "5678 (my (build) tool) R 1234 5678 1234 0 -1",
			wantPID:  5678,
			wantPPID: 1234,
			wantSt:   "R",
			wantComm: "my (build) tool",
		},
		{
			name:     "zombie process",
			raw:      "9999 (pytest) Z 1234 9999 1234",
			wantPID:  9999,
			wantPPID: 1234,
			wantSt:   "Z",
			wantComm: "pytest",
		},
		{
			name:    "malformed",
			raw:     "not-a-stat-line",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseLinuxProcStat(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.PID != tc.wantPID || got.PPID != tc.wantPPID || got.State != tc.wantSt || got.Comm != tc.wantComm {
				t.Errorf("got %+v, want PID=%d PPID=%d State=%q Comm=%q",
					got, tc.wantPID, tc.wantPPID, tc.wantSt, tc.wantComm)
			}
		})
	}
}

func TestParseDarwinPSOutput(t *testing.T) {
	raw := `
  100     1 S    /sbin/launchd
 2000   100 R+   /usr/local/go/bin/go
 2001  2000 S    /Applications/Visual Studio Code.app/Contents/MacOS/Electron
 2002  2000 Z    (pytest)
`
	procs := parseDarwinPSOutput(raw)
	if len(procs) != 4 {
		t.Fatalf("expected 4 processes, got %d: %+v", len(procs), procs)
	}
	if procs[1].PID != 2000 || procs[1].PPID != 100 || procs[1].State != "R+" || procs[1].Comm != "/usr/local/go/bin/go" {
		t.Errorf("unexpected proc[1]: %+v", procs[1])
	}
	if procs[2].Comm != "/Applications/Visual Studio Code.app/Contents/MacOS/Electron" {
		t.Errorf("comm with spaces truncated: %q", procs[2].Comm)
	}
}

func TestFindDescendantsFromListAndAllowlistMatching(t *testing.T) {
	all := []ProcessInfo{
		{PID: 10, PPID: 1, State: "S", Comm: "zsh"},
		{PID: 20, PPID: 10, State: "S", Comm: "sh"},
		{PID: 30, PPID: 20, State: "R", Comm: "/usr/local/go/bin/go"},
		{PID: 40, PPID: 20, State: "Z", Comm: "pytest"},
		{PID: 50, PPID: 20, State: "T", Comm: "cargo"},
		{PID: 99, PPID: 1, State: "R", Comm: "unrelated"},
	}

	desc := findDescendantsFromList(10, all)
	if len(desc) != 4 {
		t.Fatalf("expected 4 descendants of 10, got %d: %+v", len(desc), desc)
	}

	allow := map[string]bool{"go": true, "pytest": true, "cargo": true}
	for _, p := range desc {
		if p.PID == 40 || p.PID == 50 {
			if !isZombieOrStoppedState(p.State) {
				t.Errorf("expected PID %d (%s) to be treated as zombie/stopped", p.PID, p.State)
			}
		}
		if p.PID == 30 {
			if isZombieOrStoppedState(p.State) || !processMatchesAllowlist(p, allow) {
				t.Errorf("expected PID 30 to be active and match allowlist")
			}
		}
	}

	// Cycle guard: 100 -> 101 -> 100 must terminate cleanly.
	cyclic := []ProcessInfo{
		{PID: 100, PPID: 101, State: "S", Comm: "a"},
		{PID: 101, PPID: 100, State: "S", Comm: "b"},
	}
	if got := findDescendantsFromList(100, cyclic); len(got) != 1 || got[0].PID != 101 {
		t.Errorf("cyclic tree returned %+v", got)
	}
}

func TestLiveListDescendantsAndHasActiveBuildDescendant(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start sleep child: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	selfPID := os.Getpid()
	desc, err := ListDescendants(selfPID)
	if err != nil {
		t.Fatalf("ListDescendants(%d) failed: %v", selfPID, err)
	}
	found := false
	for _, p := range desc {
		if p.PID == cmd.Process.Pid {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected child PID %d in ListDescendants(%d), got %+v", cmd.Process.Pid, selfPID, desc)
	}

	matched, info, err := HasActiveBuildDescendant(selfPID, []string{"sleep"})
	if err != nil {
		t.Fatalf("HasActiveBuildDescendant failed: %v", err)
	}
	if !matched || info.PID != cmd.Process.Pid {
		t.Fatalf("expected HasActiveBuildDescendant to match PID %d, got matched=%v info=%+v",
			cmd.Process.Pid, matched, info)
	}
}
