package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadCompleteLinesIncrementalAndPartialLine(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")

	// Write one complete line and one partial trailing line (no '\n').
	part1 := "{\"seq\":1}\n{\"seq\":2"
	if err := os.WriteFile(path, []byte(part1), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	lines, offset, err := ReadCompleteLines(f, 0)
	_ = f.Close()
	if err != nil {
		t.Fatalf("ReadCompleteLines: %v", err)
	}
	if len(lines) != 1 || string(lines[0]) != `{"seq":1}` {
		t.Fatalf("lines = %q, want [{\"seq\":1}]", lines)
	}
	if offset != int64(len("{\"seq\":1}\n")) {
		t.Fatalf("offset = %d, want %d", offset, len("{\"seq\":1}\n"))
	}

	// Finish the partial line and add a third line.
	fAppend, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := fAppend.WriteString("}\n{\"seq\":3}\n"); err != nil {
		t.Fatalf("append: %v", err)
	}
	_ = fAppend.Close()

	f2, err := os.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	lines2, offset2, err := ReadCompleteLines(f2, offset)
	_ = f2.Close()
	if err != nil {
		t.Fatalf("ReadCompleteLines 2: %v", err)
	}
	if len(lines2) != 2 || string(lines2[0]) != `{"seq":2}` || string(lines2[1]) != `{"seq":3}` {
		t.Fatalf("lines2 = %q", lines2)
	}
	if offset2 <= offset {
		t.Fatalf("expected offset2 (%d) > offset (%d)", offset2, offset)
	}
}

func TestReadTailChunk(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "large.jsonl")

	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("{\"index\":")
		b.WriteString(strings.Repeat("x", 60))
		b.WriteString("}\n")
	}
	b.WriteString("{\"final\":true}\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	chunk, err := ReadTailChunk(path, 4096)
	if err != nil {
		t.Fatalf("ReadTailChunk: %v", err)
	}
	if len(chunk) == 0 || len(chunk) > 4096 {
		t.Fatalf("unexpected chunk len %d", len(chunk))
	}
	if !strings.HasSuffix(strings.TrimSpace(string(chunk)), `{"final":true}`) {
		t.Fatalf("expected chunk to end with final line, got %q", string(chunk[len(chunk)-30:]))
	}
	// First line in chunk must start with '{' (partial leading line dropped).
	if chunk[0] != '{' {
		t.Fatalf("expected leading partial line to be dropped, starts with %q", chunk[:10])
	}
}

func TestDiskTranscriptCachePersistenceAndIncremental(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	trPath := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(trPath, []byte(`{"type":"PLANNER_RESPONSE"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(trPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	c := LoadDiskTranscriptCache(cacheDir, nil)
	entry := CachedTranscriptEntry{
		Kind:       KindAgy,
		MtimeNano:  info.ModTime().UnixNano(),
		Size:       info.Size(),
		Inode:      FileInode(info),
		ByteOffset: info.Size(),
		Paths:      []string{"/repo/pkg"},
		Turns: []CachedTranscriptTurn{
			{TSUnixNano: 1000, Model: "gemini-3", InputTokens: 100, CachedTokens: 900, OutputTokens: 50},
		},
	}
	c.Put(trPath, entry)
	c.PruneMissingAndSave()

	// Reload from disk and verify exact hit.
	c2 := LoadDiskTranscriptCache(cacheDir, nil)
	got, ok := c2.Get(trPath, KindAgy, info.ModTime().UnixNano(), info.Size())
	if !ok || len(got.Turns) != 1 || got.Paths[0] != "/repo/pkg" {
		t.Fatalf("expected exact cache hit, got ok=%v entry=%+v", ok, got)
	}

	// Simulate file growth and verify incremental hit when inode is non-zero.
	if FileInode(info) != 0 {
		inc, off, incOK := c2.GetIncremental(trPath, KindAgy, FileInode(info), info.Size()+50)
		if !incOK || off != info.Size() || len(inc.Turns) != 1 {
			t.Fatalf("expected incremental hit, got ok=%v off=%d", incOK, off)
		}
		// Inode rotation must miss incremental lookup.
		if _, _, rotOK := c2.GetIncremental(trPath, KindAgy, FileInode(info)+999, info.Size()+50); rotOK {
			t.Fatal("expected inode mismatch to miss incremental lookup")
		}
	}

	// Corrupt cache file degrades gracefully.
	if err := os.WriteFile(filepath.Join(cacheDir, diskTranscriptCacheFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	c3 := LoadDiskTranscriptCache(cacheDir, nil)
	if _, ok := c3.Get(trPath, KindAgy, info.ModTime().UnixNano(), info.Size()); ok {
		t.Fatal("expected corrupt cache to degrade to empty")
	}

	// TailCache cursor lifecycle.
	tc := NewTailCache()
	tc.SetCursor(trPath, TailCursor{Inode: 42, ByteOffset: 10, Mtime: time.Now()})
	if snap := tc.SnapshotCursors(); len(snap) != 1 {
		t.Fatalf("SnapshotCursors len = %d, want 1", len(snap))
	}
	tc.Reset()
	if _, ok := tc.Cursor(trPath); ok {
		t.Fatal("expected Reset to clear cursors")
	}
}

func TestPricingAndCacheRegression(t *testing.T) {
	t.Parallel()

	cost := EstimateCostMicrosUSD("claude-sonnet-4-6", 1_000_000, 1_000_000, 100_000)
	if cost != 4_800_000 {
		t.Fatalf("EstimateCostMicrosUSD = %d, want 4800000", cost)
	}
	if EstimateCostMicrosUSD("unknown-model", 1000, 0, 1000) != 0 {
		t.Fatal("expected 0 cost for unknown model")
	}
	if FormatMicrosUSD(0) != "$0.00" || FormatMicrosUSD(5000) != "<$0.01" || FormatMicrosUSD(4_800_000) != "$4.80" {
		t.Fatal("unexpected FormatMicrosUSD output")
	}
	if CacheHitPct(100, 900) != 90.0 || CacheHitPct(0, 0) != 0 {
		t.Fatal("unexpected CacheHitPct output")
	}

	if got := ResolveCacheHitMinPct(func(string) string { return "75" }); got != 75 {
		t.Fatalf("ResolveCacheHitMinPct = %v, want 75", got)
	}
	if got := ResolveCacheHitMinPct(func(string) string { return "invalid" }); got != DefaultCacheHitMinPct {
		t.Fatalf("ResolveCacheHitMinPct fallback = %v, want %v", got, DefaultCacheHitMinPct)
	}

	// Fewer than 3 valid turns -> nil
	samples := []TurnCacheSample{
		{InputTokens: 100, CacheReadTokens: 900},
		{InputTokens: 900, CacheReadTokens: 100},
	}
	if alert := DetectCacheRegression(samples, "b1", DefaultCacheHitMinPct); alert != nil {
		t.Fatalf("expected nil alert with <3 turns, got %+v", alert)
	}

	// Tiny turns (<500) ignored, 3 valid turns with drop from 90% -> 40% triggers.
	samples = []TurnCacheSample{
		{InputTokens: 10, CacheReadTokens: 10}, // ignored (<500)
		{InputTokens: 100, CacheReadTokens: 900},
		{InputTokens: 100, CacheReadTokens: 900},
		{InputTokens: 600, CacheReadTokens: 400},
	}
	alert := DetectCacheRegression(samples, "b1", DefaultCacheHitMinPct)
	if alert == nil || alert.Agent != "b1" || alert.TurnsEvaluated != 3 {
		t.Fatalf("expected regression alert for b1, got %+v", alert)
	}

	// Baseline <70% -> nil
	coldStart := []TurnCacheSample{
		{InputTokens: 500, CacheReadTokens: 500},
		{InputTokens: 500, CacheReadTokens: 500},
		{InputTokens: 900, CacheReadTokens: 100},
	}
	if alert := DetectCacheRegression(coldStart, "b2", DefaultCacheHitMinPct); alert != nil {
		t.Fatalf("expected nil alert for <70%% baseline, got %+v", alert)
	}

	a1 := &CacheRegressionAlert{Agent: "a1", DropPct: 22}
	a2 := &CacheRegressionAlert{Agent: "a2", DropPct: 45}
	if got := PickWorstCacheAlert(a1, a2); got.Agent != "a2" {
		t.Fatalf("PickWorstCacheAlert = %+v, want a2", got)
	}
}
