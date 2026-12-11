package bsq

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	statsTranscriptCacheVersion = 2
	statsTranscriptCacheFile    = "stats-transcripts-v2.json"
	statsRollupCacheDir         = "pr-rollups"

	// DefaultStatsRollupTTL is the short freshness window for cached GitHub PR
	// rollup queries and git worktree discovery.
	DefaultStatsRollupTTL = 60 * time.Second
)

// DefaultStatsCacheDir returns the default on-disk cache directory for `bsq stats`
// ($BSQ_STATS_CACHE_DIR, $XDG_CACHE_HOME/bsq, or os.UserCacheDir()/bsq).
func DefaultStatsCacheDir(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("BSQ_STATS_CACHE_DIR")); dir != "" {
		return dir
	}
	if xdg := strings.TrimSpace(getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq")
	}
	if ucd, err := os.UserCacheDir(); err == nil && strings.TrimSpace(ucd) != "" {
		return filepath.Join(ucd, "bsq")
	}
	return ResolveStateFile(getenv, "stats-cache")
}

func resolveStatsCacheDir(opts StatsOptions, deps *StatsDeps, getenv func(string) string) string {
	if opts.NoCache || (deps != nil && deps.NoCache) {
		return ""
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv("BSQ_STATS_NO_CACHE")) == "1" {
		return ""
	}
	if deps != nil && strings.TrimSpace(deps.StatsCacheDir) != "" {
		return strings.TrimSpace(deps.StatsCacheDir)
	}
	if dir := strings.TrimSpace(getenv("BSQ_STATS_CACHE_DIR")); dir != "" {
		return dir
	}
	// When unit tests inject BrainDir/ClaudeDir/FetchPRs without an explicit
	// cache directory, keep them isolated from the host's user cache.
	if deps != nil && (strings.TrimSpace(deps.BrainDir) != "" || strings.TrimSpace(deps.ClaudeDir) != "" || deps.FetchPRs != nil) {
		if xdg := strings.TrimSpace(getenv("XDG_CACHE_HOME")); xdg != "" {
			return filepath.Join(xdg, "bsq")
		}
		return ""
	}
	return DefaultStatsCacheDir(getenv)
}

type transcriptKind string

const (
	transcriptKindAgy    transcriptKind = "agy"
	transcriptKindClaude transcriptKind = "claude"
)

type cachedTranscriptTurn struct {
	TSUnixNano   int64  `json:"ts_ns,omitempty"`
	Model        string `json:"m,omitempty"`
	InputTokens  int64  `json:"in,omitempty"`
	CachedTokens int64  `json:"ca,omitempty"`
	OutputTokens int64  `json:"out,omitempty"`
}

type cachedTranscriptEntry struct {
	Path      string                 `json:"path"`
	Kind      transcriptKind         `json:"kind"`
	MtimeNano int64                  `json:"mtime_ns"`
	Size      int64                  `json:"size"`
	Paths     []string               `json:"paths,omitempty"`
	Turns     []cachedTranscriptTurn `json:"turns,omitempty"`
}

type statsTranscriptCacheFileData struct {
	Version int                              `json:"version"`
	Entries map[string]cachedTranscriptEntry `json:"entries"`
}

type statsTranscriptCache struct {
	mu      sync.Mutex
	path    string
	entries map[string]cachedTranscriptEntry
	seen    map[string]bool
	dirty   bool
	onParse func(path string)
}

func loadStatsTranscriptCache(cacheDir string, onParse func(string)) *statsTranscriptCache {
	c := &statsTranscriptCache{
		entries: make(map[string]cachedTranscriptEntry),
		seen:    make(map[string]bool),
		onParse: onParse,
	}
	if strings.TrimSpace(cacheDir) == "" {
		return c
	}
	c.path = filepath.Join(cacheDir, statsTranscriptCacheFile)
	data, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	var decoded statsTranscriptCacheFileData
	if err := json.Unmarshal(data, &decoded); err != nil {
		return c
	}
	if decoded.Version != statsTranscriptCacheVersion || decoded.Entries == nil {
		return c
	}
	c.entries = decoded.Entries
	return c
}

func (c *statsTranscriptCache) get(canonPath string, kind transcriptKind, mtimeNano, size int64) (cachedTranscriptEntry, bool) {
	if c == nil {
		return cachedTranscriptEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.seen[canonPath] = true
	e, ok := c.entries[canonPath]
	if !ok {
		return cachedTranscriptEntry{}, false
	}
	if e.Kind != kind || e.MtimeNano != mtimeNano || e.Size != size {
		return cachedTranscriptEntry{}, false
	}
	return e, true
}

func (c *statsTranscriptCache) put(canonPath string, entry cachedTranscriptEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	entry.Path = canonPath
	c.seen[canonPath] = true
	c.entries[canonPath] = entry
	c.dirty = true
}

func (c *statsTranscriptCache) notifyParse(canonPath string) {
	if c != nil && c.onParse != nil {
		c.onParse(canonPath)
	}
}

func (c *statsTranscriptCache) pruneMissingAndSave() {
	if c == nil || c.path == "" {
		return
	}
	c.mu.Lock()
	for p := range c.entries {
		if c.seen[p] {
			continue
		}
		if _, err := os.Stat(p); os.IsNotExist(err) {
			delete(c.entries, p)
			c.dirty = true
		}
	}
	if !c.dirty {
		c.mu.Unlock()
		return
	}
	snapshot := statsTranscriptCacheFileData{
		Version: statsTranscriptCacheVersion,
		Entries: make(map[string]cachedTranscriptEntry, len(c.entries)),
	}
	for k, v := range c.entries {
		snapshot.Entries[k] = v
	}
	c.dirty = false
	path := c.path
	c.mu.Unlock()

	_ = writeCompactJSONAtomic(path, snapshot, 0o600)
}

func writeCompactJSONAtomic(path string, v any, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// statsPRRollupEntry stores a short-TTL cached GitHub PR rollup for a repo+window.
type statsPRRollupEntry struct {
	Key       string    `json:"key"`
	Repo      string    `json:"repo"`
	Window    string    `json:"window"`
	FetchedAt time.Time `json:"fetched_at"`
	PRs       []StatsPR `json:"prs,omitempty"`
}

var (
	prRollupMemMu sync.RWMutex
	prRollupMem   = make(map[string]statsPRRollupEntry)

	worktreeMemMu sync.RWMutex
	worktreeMem   = make(map[string]cachedWorktreeEntry)
)

type cachedWorktreeEntry struct {
	fetchedAt time.Time
	paths     []string
}

func statsPRRollupKey(repo, window string) string {
	r := strings.ToLower(strings.TrimSpace(repo))
	w := strings.ToLower(strings.TrimSpace(window))
	if w == "" {
		w = "all"
	}
	return fmt.Sprintf("%s|%s", r, w)
}

func statsPRRollupMemKey(cacheDir, key string) string {
	return cacheDir + "::" + key
}

func statsPRRollupDiskPath(cacheDir, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(cacheDir, statsRollupCacheDir, hex.EncodeToString(sum[:])+".json")
}

func cloneStatsPRs(prs []StatsPR) []StatsPR {
	if prs == nil {
		return nil
	}
	out := make([]StatsPR, len(prs))
	copy(out, prs)
	for i := range out {
		if len(prs[i].CriticComments) > 0 {
			cc := make([]string, len(prs[i].CriticComments))
			copy(cc, prs[i].CriticComments)
			out[i].CriticComments = cc
		}
	}
	return out
}

func getCachedPRRollup(cacheDir, repo, window string, now time.Time, ttl time.Duration) ([]StatsPR, bool) {
	if strings.TrimSpace(cacheDir) == "" || ttl <= 0 {
		return nil, false
	}
	key := statsPRRollupKey(repo, window)
	memKey := statsPRRollupMemKey(cacheDir, key)

	prRollupMemMu.RLock()
	if entry, ok := prRollupMem[memKey]; ok {
		age := now.Sub(entry.FetchedAt)
		if age >= 0 && age < ttl {
			prRollupMemMu.RUnlock()
			return cloneStatsPRs(entry.PRs), true
		}
	}
	prRollupMemMu.RUnlock()

	if strings.TrimSpace(cacheDir) == "" {
		return nil, false
	}
	data, err := os.ReadFile(statsPRRollupDiskPath(cacheDir, key))
	if err != nil {
		return nil, false
	}
	var entry statsPRRollupEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}
	if entry.Key != key || entry.FetchedAt.IsZero() {
		return nil, false
	}
	age := now.Sub(entry.FetchedAt)
	if age < 0 || age >= ttl {
		return nil, false
	}

	prRollupMemMu.Lock()
	prRollupMem[memKey] = entry
	prRollupMemMu.Unlock()

	return cloneStatsPRs(entry.PRs), true
}

func putCachedPRRollup(cacheDir, repo, window string, fetchedAt time.Time, prs []StatsPR) {
	if strings.TrimSpace(cacheDir) == "" {
		return
	}
	key := statsPRRollupKey(repo, window)
	memKey := statsPRRollupMemKey(cacheDir, key)
	entry := statsPRRollupEntry{
		Key:       key,
		Repo:      repo,
		Window:    window,
		FetchedAt: fetchedAt,
		PRs:       cloneStatsPRs(prs),
	}

	prRollupMemMu.Lock()
	prRollupMem[memKey] = entry
	prRollupMemMu.Unlock()

	_ = writeCompactJSONAtomic(statsPRRollupDiskPath(cacheDir, key), entry, 0o600)
}

type statsWorktreeCacheEntry struct {
	Key       string    `json:"key"`
	FetchedAt time.Time `json:"fetched_at"`
	Paths     []string  `json:"paths,omitempty"`
}

func statsWorktreeDiskPath(cacheDir, normWorkdir string) string {
	sum := sha256.Sum256([]byte("wt|" + normWorkdir))
	return filepath.Join(cacheDir, statsRollupCacheDir, "wt-"+hex.EncodeToString(sum[:])+".json")
}

func collectGitWorktreePathsCached(cacheDir, workdir string, now time.Time, ttl time.Duration, noCache bool) []string {
	if noCache || ttl <= 0 {
		return collectGitWorktreePaths(workdir)
	}
	norm := normaliseScopePath(workdir)
	if norm == "" {
		return nil
	}

	worktreeMemMu.RLock()
	if entry, ok := worktreeMem[norm]; ok {
		age := now.Sub(entry.fetchedAt)
		if age >= 0 && age < ttl {
			out := make([]string, len(entry.paths))
			copy(out, entry.paths)
			worktreeMemMu.RUnlock()
			return out
		}
	}
	worktreeMemMu.RUnlock()

	if strings.TrimSpace(cacheDir) != "" {
		if data, err := os.ReadFile(statsWorktreeDiskPath(cacheDir, norm)); err == nil {
			var diskEntry statsWorktreeCacheEntry
			if err := json.Unmarshal(data, &diskEntry); err == nil && diskEntry.Key == norm && !diskEntry.FetchedAt.IsZero() {
				age := now.Sub(diskEntry.FetchedAt)
				if age >= 0 && age < ttl {
					stored := make([]string, len(diskEntry.Paths))
					copy(stored, diskEntry.Paths)
					worktreeMemMu.Lock()
					worktreeMem[norm] = cachedWorktreeEntry{
						fetchedAt: diskEntry.FetchedAt,
						paths:     stored,
					}
					worktreeMemMu.Unlock()
					out := make([]string, len(diskEntry.Paths))
					copy(out, diskEntry.Paths)
					return out
				}
			}
		}
	}

	paths := collectGitWorktreePaths(workdir)
	stored := make([]string, len(paths))
	copy(stored, paths)

	worktreeMemMu.Lock()
	worktreeMem[norm] = cachedWorktreeEntry{
		fetchedAt: now,
		paths:     stored,
	}
	worktreeMemMu.Unlock()

	if strings.TrimSpace(cacheDir) != "" {
		_ = writeCompactJSONAtomic(statsWorktreeDiskPath(cacheDir, norm), statsWorktreeCacheEntry{
			Key:       norm,
			FetchedAt: now,
			Paths:     stored,
		}, 0o600)
	}

	return paths
}
