package bsq

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func writeAgyTestTranscript(t *testing.T, brainDir, convID string, lines []string) string {
	t.Helper()
	dir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var content string
	for _, l := range lines {
		content += l + "\n"
	}
	p := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeClaudeTestTranscript(t *testing.T, claudeDir, proj, sessionID string, lines []string) string {
	t.Helper()
	dir := filepath.Join(claudeDir, "projects", proj)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var content string
	for _, l := range lines {
		content += l + "\n"
	}
	p := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStatsCache_ExactParityAndWindowFiltering(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	workdir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	cacheDir := t.TempDir()

	// Agy transcript with 1 old turn (-48h) and 1 recent turn (-2h).
	oldAgy, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-48 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      500,
		"cache_read_tokens": 250,
		"output_tokens":     50,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "a.go")}},
		},
	})
	newAgy, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-2 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      100,
		"cache_read_tokens": 400,
		"output_tokens":     25,
	})
	writeAgyTestTranscript(t, brainDir, "agy-1", []string{string(oldAgy), string(newAgy)})

	// Claude transcript with 1 old turn (-10d) and 1 recent turn (-3h).
	oldClaude, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now.Add(-10 * 24 * time.Hour).Format(time.RFC3339),
		"cwd":       workdir,
		"message": map[string]any{
			"id":    "msg_old",
			"model": "claude-sonnet-4-6",
			"usage": map[string]any{"input_tokens": 700, "cache_read_input_tokens": 100, "output_tokens": 70},
		},
	})
	newClaude, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now.Add(-3 * time.Hour).Format(time.RFC3339),
		"cwd":       workdir,
		"message": map[string]any{
			"id":    "msg_new",
			"model": "claude-sonnet-4-6",
			"usage": map[string]any{"input_tokens": 200, "cache_read_input_tokens": 800, "output_tokens": 60},
		},
	})
	writeClaudeTestTranscript(t, claudeDir, "proj-a", "sess-1", []string{string(oldClaude), string(newClaude)})

	samplePRs := []StatsPR{
		{
			Repo:      "example/demo",
			Number:    42,
			Author:    "alice",
			State:     "MERGED",
			Additions: 120,
			Deletions: 30,
			CreatedAt: now.Add(-4 * time.Hour),
			MergedAt:  ptrTime(now.Add(-1 * time.Hour)),
		},
	}

	for _, window := range []string{"24h", "7d", "all"} {
		uncached, err := CollectStats(context.Background(), StatsOptions{
			Scope:   StatsScopeRepo,
			Workdir: workdir,
			Since:   window,
			NoCache: true,
		}, &StatsDeps{
			Now:         func() time.Time { return now },
			ResolveRepo: func(string) (string, string, error) { return "example", "demo", nil },
			FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return samplePRs, nil },
			BrainDir:    brainDir,
			ClaudeDir:   claudeDir,
		})
		if err != nil {
			t.Fatalf("uncached CollectStats(%s): %v", window, err)
		}

		// Warm-up run populates cacheDir, second run reads from cacheDir.
		for pass := 0; pass < 2; pass++ {
			cached, err := CollectStats(context.Background(), StatsOptions{
				Scope:   StatsScopeRepo,
				Workdir: workdir,
				Since:   window,
			}, &StatsDeps{
				Now:           func() time.Time { return now },
				ResolveRepo:   func(string) (string, string, error) { return "example", "demo", nil },
				FetchPRs:      func(context.Context, string, *time.Time) ([]StatsPR, error) { return samplePRs, nil },
				BrainDir:      brainDir,
				ClaudeDir:     claudeDir,
				StatsCacheDir: cacheDir,
			})
			if err != nil {
				t.Fatalf("cached CollectStats(%s, pass=%d): %v", window, pass, err)
			}
			if !reflect.DeepEqual(uncached, cached) {
				t.Fatalf("parity mismatch for window=%s pass=%d:\nuncached=%+v\ncached=%+v", window, pass, uncached, cached)
			}
		}
	}
}

func TestStatsCache_IncrementalInvalidation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	workdir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	cacheDir := t.TempDir()

	turn1, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-2 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      100,
		"cache_read_tokens": 50,
		"output_tokens":     10,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "f1.go")}},
		},
	})
	turn2, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-1 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      200,
		"cache_read_tokens": 100,
		"output_tokens":     20,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "f2.go")}},
		},
	})

	p1 := writeAgyTestTranscript(t, brainDir, "conv-1", []string{string(turn1)})
	p2 := writeAgyTestTranscript(t, brainDir, "conv-2", []string{string(turn2)})

	var parsedPaths []string
	deps := &StatsDeps{
		Now:           func() time.Time { return now },
		ResolveRepo:   func(string) (string, string, error) { return "example", "demo", nil },
		FetchPRs:      func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
		BrainDir:      brainDir,
		ClaudeDir:     claudeDir,
		StatsCacheDir: cacheDir,
		OnTranscriptParse: func(path string) {
			parsedPaths = append(parsedPaths, path)
		},
	}

	// Run 1: cold — parses both conv-1 and conv-2.
	rep1, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedPaths) != 2 {
		t.Fatalf("run 1 parsed %d files (%v), want 2", len(parsedPaths), parsedPaths)
	}
	if rep1.Totals.Tokens.InputTokens != 300 {
		t.Fatalf("run 1 InputTokens = %d, want 300", rep1.Totals.Tokens.InputTokens)
	}

	// Run 2: warm — parses 0 files!
	parsedPaths = nil
	rep2, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedPaths) != 0 {
		t.Fatalf("run 2 parsed %d files (%v), want 0", len(parsedPaths), parsedPaths)
	}
	if rep2.Totals.Tokens.InputTokens != 300 {
		t.Fatalf("run 2 InputTokens = %d, want 300", rep2.Totals.Tokens.InputTokens)
	}

	// Modify conv-2 only (append another turn -> changes size + mtime).
	turn2Extra, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-30 * time.Minute).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      50,
		"cache_read_tokens": 25,
		"output_tokens":     5,
	})
	f, err := os.OpenFile(p2, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(string(turn2Extra) + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// Run 3: only conv-2 is reparsed; conv-1 is NOT reopened/reparsed.
	parsedPaths = nil
	rep3, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedPaths) != 1 || parsedPaths[0] != filepath.Clean(p2) {
		t.Fatalf("run 3 parsed = %v, want only [%s]", parsedPaths, filepath.Clean(p2))
	}
	if rep3.Totals.Tokens.InputTokens != 350 {
		t.Fatalf("run 3 InputTokens = %d, want 350", rep3.Totals.Tokens.InputTokens)
	}

	// Delete conv-1 and verify it is pruned from cache and totals update.
	if err := os.Remove(p1); err != nil {
		t.Fatal(err)
	}
	parsedPaths = nil
	rep4, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsedPaths) != 0 {
		t.Fatalf("run 4 parsed = %v, want 0", parsedPaths)
	}
	if rep4.Totals.Tokens.InputTokens != 250 {
		t.Fatalf("run 4 InputTokens = %d, want 250", rep4.Totals.Tokens.InputTokens)
	}
}

func TestStatsCache_CorruptRecovery(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	workdir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	cacheDir := t.TempDir()

	turn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-1 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      123,
		"cache_read_tokens": 456,
		"output_tokens":     78,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(workdir, "main.go")}},
		},
	})
	writeAgyTestTranscript(t, brainDir, "conv-corrupt", []string{string(turn)})

	// Write corrupt transcript cache and corrupt PR rollup cache.
	if err := os.WriteFile(filepath.Join(cacheDir, statsTranscriptCacheFile), []byte("{corrupt json!!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	rollupFile := statsPRRollupDiskPath(cacheDir, statsPRRollupKey("example/demo", "7d"))
	if err := os.MkdirAll(filepath.Dir(rollupFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollupFile, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Workdir: workdir,
		Since:   "7d",
	}, &StatsDeps{
		Now:         func() time.Time { return now },
		ResolveRepo: func(string) (string, string, error) { return "example", "demo", nil },
		FetchPRs: func(context.Context, string, *time.Time) ([]StatsPR, error) {
			return []StatsPR{{Repo: "example/demo", Number: 1, State: "MERGED", CreatedAt: now.Add(-2 * time.Hour)}}, nil
		},
		BrainDir:      brainDir,
		ClaudeDir:     claudeDir,
		StatsCacheDir: cacheDir,
	})
	if err != nil {
		t.Fatalf("CollectStats failed on corrupt cache: %v", err)
	}
	if rep.Totals.Tokens.InputTokens != 123 || rep.Totals.Delivery.PRsOpened != 1 {
		t.Fatalf("unexpected report after corrupt cache recovery: %+v", rep.Totals)
	}
}

func TestStatsCache_PRRollupTTLAndKeyIsolation(t *testing.T) {
	t.Parallel()

	baseNow := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	currentNow := baseNow
	workdir := t.TempDir()
	cacheDir := t.TempDir()

	var fetchCalls atomic.Int32
	deps := &StatsDeps{
		Now:           func() time.Time { return currentNow },
		ResolveRepo:   func(string) (string, string, error) { return "example", "demo", nil },
		BrainDir:      t.TempDir(),
		ClaudeDir:     t.TempDir(),
		StatsCacheDir: cacheDir,
		CacheTTL:      60 * time.Second,
		FetchPRs: func(_ context.Context, repo string, _ *time.Time) ([]StatsPR, error) {
			fetchCalls.Add(1)
			return []StatsPR{{
				Repo:      repo,
				Number:    int(fetchCalls.Load()),
				State:     "MERGED",
				CreatedAt: currentNow.Add(-1 * time.Hour),
				MergedAt:  ptrTime(currentNow.Add(-30 * time.Minute)),
			}}, nil
		},
	}

	// 1. Cold 7d -> miss (calls=1)
	if _, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps); err != nil {
		t.Fatal(err)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", fetchCalls.Load())
	}

	// 2. Warm 7d at +30s -> hit (calls=1)
	currentNow = baseNow.Add(30 * time.Second)
	if _, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps); err != nil {
		t.Fatal(err)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("warm hit calls = %d, want 1", fetchCalls.Load())
	}

	// 3. Different window (24h) -> distinct key, miss (calls=2)
	if _, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "24h"}, deps); err != nil {
		t.Fatal(err)
	}
	if fetchCalls.Load() != 2 {
		t.Fatalf("distinct window calls = %d, want 2", fetchCalls.Load())
	}

	// 4. --no-cache bypasses cache -> miss (calls=3)
	if _, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d", NoCache: true}, deps); err != nil {
		t.Fatal(err)
	}
	if fetchCalls.Load() != 3 {
		t.Fatalf("no-cache calls = %d, want 3", fetchCalls.Load())
	}

	// 5. Advance past TTL (+61s from baseNow) -> expired, miss (calls=4)
	currentNow = baseNow.Add(61 * time.Second)
	if _, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: workdir, Since: "7d"}, deps); err != nil {
		t.Fatal(err)
	}
	if fetchCalls.Load() != 4 {
		t.Fatalf("expired TTL calls = %d, want 4", fetchCalls.Load())
	}
}

func TestStatsCache_SymlinkedWorkdirAndNestedPathsParity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	realWorkdir := filepath.Join(root, "real-repo")
	nestedDir := filepath.Join(realWorkdir, "internal", "sub")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	deepFileA := filepath.Join(nestedDir, "a.go")
	deepFileB := filepath.Join(nestedDir, "b.go")
	if err := os.WriteFile(deepFileA, []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deepFileB, []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	linkWorkdir := filepath.Join(root, "link-repo")
	if err := os.Symlink(realWorkdir, linkWorkdir); err != nil {
		t.Fatal(err)
	}

	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	cacheDir := t.TempDir()

	// Agy transcript touching multiple nested files (via symlink + real path + deleted path).
	agyTurn, _ := json.Marshal(map[string]any{
		"type":              "PLANNER_RESPONSE",
		"created_at":        now.Add(-2 * time.Hour).Format(time.RFC3339),
		"model":             "gemini-3-flash",
		"input_tokens":      300,
		"cache_read_tokens": 600,
		"output_tokens":     40,
		"tool_calls": []map[string]any{
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(linkWorkdir, "internal", "sub", "a.go")}},
			{"name": "read_file", "args": map[string]string{"Path": deepFileB}},
			{"name": "read_file", "args": map[string]string{"Path": filepath.Join(linkWorkdir, "internal", "sub", "deleted.go")}},
		},
	})
	agyPath := writeAgyTestTranscript(t, brainDir, "agy-sym-1", []string{string(agyTurn)})

	// Claude transcript with symlinked cwd.
	claudeTurn, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now.Add(-1 * time.Hour).Format(time.RFC3339),
		"cwd":       linkWorkdir,
		"message": map[string]any{
			"id":    "msg_sym_1",
			"model": "claude-sonnet-4-6",
			"usage": map[string]any{"input_tokens": 150, "cache_read_input_tokens": 300, "output_tokens": 30},
		},
	})
	writeClaudeTestTranscript(t, claudeDir, "proj-sym", "sess-sym-1", []string{string(claudeTurn)})

	for _, wd := range []string{linkWorkdir, realWorkdir} {
		uncached, err := CollectStats(context.Background(), StatsOptions{
			Scope:   StatsScopeRepo,
			Workdir: wd,
			Since:   "7d",
			NoCache: true,
		}, &StatsDeps{
			Now:         func() time.Time { return now },
			ResolveRepo: func(string) (string, string, error) { return "example", "sym", nil },
			FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
			BrainDir:    brainDir,
			ClaudeDir:   claudeDir,
		})
		if err != nil {
			t.Fatalf("uncached(%s): %v", wd, err)
		}
		if uncached.Totals.Tokens.InputTokens != 450 {
			t.Fatalf("uncached(%s) InputTokens = %d, want 450", wd, uncached.Totals.Tokens.InputTokens)
		}

		var parseCount atomic.Int32
		deps := &StatsDeps{
			Now:           func() time.Time { return now },
			ResolveRepo:   func(string) (string, string, error) { return "example", "sym", nil },
			FetchPRs:      func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
			BrainDir:      brainDir,
			ClaudeDir:     claudeDir,
			StatsCacheDir: cacheDir,
			OnTranscriptParse: func(string) {
				parseCount.Add(1)
			},
		}

		// Cold run (populates v2 cache) + warm run (0 parses, pure-string path match).
		cold, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: wd, Since: "7d"}, deps)
		if err != nil {
			t.Fatalf("cold(%s): %v", wd, err)
		}
		if !reflect.DeepEqual(uncached, cold) {
			t.Fatalf("cold parity mismatch(%s):\nuncached=%+v\ncold=%+v", wd, uncached, cold)
		}

		parseCount.Store(0)
		warm, err := CollectStats(context.Background(), StatsOptions{Scope: StatsScopeRepo, Workdir: wd, Since: "7d"}, deps)
		if err != nil {
			t.Fatalf("warm(%s): %v", wd, err)
		}
		if parseCount.Load() != 0 {
			t.Fatalf("warm(%s) parsed %d transcripts, want 0", wd, parseCount.Load())
		}
		if !reflect.DeepEqual(uncached, warm) {
			t.Fatalf("warm parity mismatch(%s):\nuncached=%+v\nwarm=%+v", wd, uncached, warm)
		}
	}

	// Verify v2 cache stores pre-normalised, compacted paths (a.go and b.go collapsed to one dir).
	loaded := loadStatsTranscriptCache(cacheDir, nil)
	entry, ok := loaded.entries[filepath.Clean(agyPath)]
	if !ok {
		t.Fatalf("expected %s in v2 cache", agyPath)
	}
	normNested := normaliseScopePath(nestedDir)
	foundCompactedDir := false
	for _, p := range entry.Paths {
		if p == normNested {
			foundCompactedDir = true
		}
		if filepath.Base(p) == "a.go" || filepath.Base(p) == "b.go" {
			t.Fatalf("expected regular files a.go/b.go to be compacted to parent dir, got %q", p)
		}
	}
	if !foundCompactedDir {
		t.Fatalf("expected compacted canonical dir %q in entry.Paths=%v", normNested, entry.Paths)
	}
}

func TestStatsCache_WorktreeDiskCache(t *testing.T) {
	baseNow := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cacheDir := t.TempDir()
	workdir := t.TempDir()
	norm := normaliseScopePath(workdir)

	// Seed disk cache directly and clear in-memory cache to simulate a fresh CLI process.
	worktreeMemMu.Lock()
	delete(worktreeMem, norm)
	worktreeMemMu.Unlock()

	expected := []string{filepath.Join(workdir, "wt-1")}
	if err := writeCompactJSONAtomic(statsWorktreeDiskPath(cacheDir, norm), statsWorktreeCacheEntry{
		Key:       norm,
		FetchedAt: baseNow,
		Paths:     expected,
	}, 0o600); err != nil {
		t.Fatal(err)
	}

	got := collectGitWorktreePathsCached(cacheDir, workdir, baseNow.Add(10*time.Second), 60*time.Second, false)
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("disk cache hit = %v, want %v", got, expected)
	}

	// Expired TTL bypasses disk cache and falls back to git (nil for non-git TempDir).
	worktreeMemMu.Lock()
	delete(worktreeMem, norm)
	worktreeMemMu.Unlock()
	expired := collectGitWorktreePathsCached(cacheDir, workdir, baseNow.Add(61*time.Second), 60*time.Second, false)
	if len(expired) != 0 {
		t.Fatalf("expected empty worktrees on expired non-git dir, got %v", expired)
	}
}

func ptrTime(t time.Time) *time.Time {
	return &t
}
