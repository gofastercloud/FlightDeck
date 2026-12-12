package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	diskTranscriptCacheVersion = 2
	diskTranscriptCacheFile    = "stats-transcripts-v2.json"
	defaultTailChunkBytes      = 64 * 1024
)

// TailCursor tracks the inode, byte offset, and mtime of an append-only JSONL file.
type TailCursor struct {
	Inode      uint64
	ByteOffset int64
	Mtime      time.Time
}

// TailCache stores thread-safe incremental file cursors keyed by cleaned path.
type TailCache struct {
	mu      sync.Mutex
	cursors map[string]TailCursor
}

// NewTailCache constructs an empty thread-safe TailCache.
func NewTailCache() *TailCache {
	return &TailCache{
		cursors: make(map[string]TailCursor),
	}
}

// Cursor returns the cached TailCursor for path if present.
func (c *TailCache) Cursor(path string) (TailCursor, bool) {
	if c == nil {
		return TailCursor{}, false
	}
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.cursors[key]
	return cur, ok
}

// SetCursor stores or updates the TailCursor for path.
func (c *TailCache) SetCursor(path string, cur TailCursor) {
	if c == nil {
		return
	}
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cursors[key] = cur
}

// SnapshotCursors returns a copy of all cached TailCursors keyed by cleaned path.
func (c *TailCache) SnapshotCursors() map[string]TailCursor {
	if c == nil {
		return map[string]TailCursor{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]TailCursor, len(c.cursors))
	for k, v := range c.cursors {
		out[k] = v
	}
	return out
}

// Reset clears all cached cursors.
func (c *TailCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cursors = make(map[string]TailCursor)
}

// FileInode extracts the OS inode number from info when available, or 0.
func FileInode(info os.FileInfo) uint64 {
	if info == nil {
		return 0
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return uint64(st.Ino)
	}
	return 0
}

// ReadCompleteLines seeks f to offset and reads newline-terminated lines,
// returning trimmed non-empty lines and the exact byte offset immediately after
// the last complete '\n' (never advancing past a partial trailing line).
func ReadCompleteLines(f *os.File, offset int64) (lines [][]byte, newOffset int64, err error) {
	if f == nil {
		return nil, offset, os.ErrInvalid
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, offset, err
		}
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	cur := offset
	for {
		lineBytes, readErr := reader.ReadBytes('\n')
		if len(lineBytes) > 0 && lineBytes[len(lineBytes)-1] == '\n' {
			cur += int64(len(lineBytes))
			trimmed := bytes.TrimSpace(lineBytes)
			if len(trimmed) > 0 {
				lines = append(lines, trimmed)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return lines, cur, readErr
		}
	}
	return lines, cur, nil
}

// ReadTailChunk reads at most maxBytes (defaulting to 64 KiB) from the end of
// path. When the file is larger than maxBytes, it drops the leading partial line
// up to the first '\n' so every returned line is complete.
func ReadTailChunk(path string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = defaultTailChunkBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size <= 0 {
		return nil, nil
	}

	truncated := false
	start := int64(0)
	if size > maxBytes {
		start = size - maxBytes
		truncated = true
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if truncated {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			buf = buf[idx+1:]
		} else {
			// Single line exceeded maxBytes; return empty so caller can fall back.
			return nil, nil
		}
	}
	return buf, nil
}

// TranscriptKind identifies the transcript format stored in DiskTranscriptCache.
type TranscriptKind string

const (
	KindAgy    TranscriptKind = "agy"
	KindClaude TranscriptKind = "claude"
)

// CachedTranscriptTurn stores per-turn token and model telemetry in compact JSON.
type CachedTranscriptTurn struct {
	TSUnixNano   int64  `json:"ts_ns,omitempty"`
	Model        string `json:"m,omitempty"`
	InputTokens  int64  `json:"in,omitempty"`
	CachedTokens int64  `json:"ca,omitempty"`
	OutputTokens int64  `json:"out,omitempty"`
}

// CachedTranscriptEntry stores parsed turns, pre-normalised compacted paths,
// and incremental tail metadata for a single transcript file.
type CachedTranscriptEntry struct {
	Path       string                 `json:"path"`
	Kind       TranscriptKind         `json:"kind"`
	MtimeNano  int64                  `json:"mtime_ns"`
	Size       int64                  `json:"size"`
	Inode      uint64                 `json:"inode,omitempty"`
	ByteOffset int64                  `json:"offset,omitempty"`
	Paths      []string               `json:"paths,omitempty"`
	Turns      []CachedTranscriptTurn `json:"turns,omitempty"`
}

type diskTranscriptCacheFileData struct {
	Version int                              `json:"version"`
	Entries map[string]CachedTranscriptEntry `json:"entries"`
}

// DiskTranscriptCache persists parsed transcript telemetry in
// stats-transcripts-v2.json with support for both exact (MtimeNano, Size) hits
// and incremental (Inode, ByteOffset) tailing of growing active files.
type DiskTranscriptCache struct {
	mu      sync.Mutex
	path    string
	entries map[string]CachedTranscriptEntry
	seen    map[string]bool
	dirty   bool
	onParse func(path string)
}

// LoadDiskTranscriptCache loads stats-transcripts-v2.json from cacheDir.
// Missing or corrupt files degrade gracefully to an empty cache.
func LoadDiskTranscriptCache(cacheDir string, onParse func(string)) *DiskTranscriptCache {
	c := &DiskTranscriptCache{
		entries: make(map[string]CachedTranscriptEntry),
		seen:    make(map[string]bool),
		onParse: onParse,
	}
	if strings.TrimSpace(cacheDir) == "" {
		return c
	}
	c.path = filepath.Join(cacheDir, diskTranscriptCacheFile)
	data, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	var decoded diskTranscriptCacheFileData
	if err := json.Unmarshal(data, &decoded); err != nil {
		return c
	}
	if decoded.Version != diskTranscriptCacheVersion || decoded.Entries == nil {
		return c
	}
	c.entries = decoded.Entries
	return c
}

// Get returns a cached entry when kind, mtimeNano, and size all match.
func (c *DiskTranscriptCache) Get(canonPath string, kind TranscriptKind, mtimeNano, size int64) (CachedTranscriptEntry, bool) {
	if c == nil {
		return CachedTranscriptEntry{}, false
	}
	key := filepath.Clean(canonPath)
	c.mu.Lock()
	defer c.mu.Unlock()

	c.seen[key] = true
	e, ok := c.entries[key]
	if !ok {
		return CachedTranscriptEntry{}, false
	}
	if e.Kind != kind || e.MtimeNano != mtimeNano || e.Size != size {
		return CachedTranscriptEntry{}, false
	}
	return e, true
}

// GetIncremental returns a prior cached entry and its ByteOffset when the file
// has the same Kind and Inode and has grown (size > ByteOffset > 0), allowing
// callers to tail only newly appended lines.
func (c *DiskTranscriptCache) GetIncremental(canonPath string, kind TranscriptKind, inode uint64, size int64) (CachedTranscriptEntry, int64, bool) {
	if c == nil || inode == 0 {
		return CachedTranscriptEntry{}, 0, false
	}
	key := filepath.Clean(canonPath)
	c.mu.Lock()
	defer c.mu.Unlock()

	c.seen[key] = true
	e, ok := c.entries[key]
	if !ok {
		return CachedTranscriptEntry{}, 0, false
	}
	if e.Kind != kind || e.Inode != inode || e.ByteOffset <= 0 || size <= e.ByteOffset {
		return CachedTranscriptEntry{}, 0, false
	}
	return e, e.ByteOffset, true
}

// Put stores or updates the cached entry for canonPath and marks the cache dirty.
func (c *DiskTranscriptCache) Put(canonPath string, entry CachedTranscriptEntry) {
	if c == nil {
		return
	}
	key := filepath.Clean(canonPath)
	c.mu.Lock()
	defer c.mu.Unlock()

	entry.Path = key
	c.seen[key] = true
	c.entries[key] = entry
	c.dirty = true
}

// NotifyParse invokes the optional onParse callback when a transcript is parsed.
func (c *DiskTranscriptCache) NotifyParse(canonPath string) {
	if c != nil && c.onParse != nil {
		c.onParse(canonPath)
	}
}

// PruneMissingAndSave removes entries whose underlying files no longer exist
// and atomically writes the cache to disk when dirty.
func (c *DiskTranscriptCache) PruneMissingAndSave() {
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
	snapshot := diskTranscriptCacheFileData{
		Version: diskTranscriptCacheVersion,
		Entries: make(map[string]CachedTranscriptEntry, len(c.entries)),
	}
	for k, v := range c.entries {
		snapshot.Entries[k] = v
	}
	c.dirty = false
	path := c.path
	c.mu.Unlock()

	_ = WriteCompactJSONAtomic(path, snapshot, 0o600)
}

// WriteCompactJSONAtomic marshals v as compact JSON and atomically writes it to
// path with mode via a temporary file in the same directory.
func WriteCompactJSONAtomic(path string, v any, mode os.FileMode) error {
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
