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
func NewTailCache() *TailCache { return &TailCache{cursors: make(map[string]TailCursor)} }

// Cursor returns the cached TailCursor for path if present.
func (c *TailCache) Cursor(path string) (TailCursor, bool) {
	if c == nil {
		return TailCursor{}, false
	}
	c.mu.Lock()
	cur, ok := c.cursors[filepath.Clean(path)]
	c.mu.Unlock()
	return cur, ok
}

// SetCursor stores or updates the TailCursor for path.
func (c *TailCache) SetCursor(path string, cur TailCursor) {
	if c != nil {
		c.mu.Lock()
		c.cursors[filepath.Clean(path)] = cur
		c.mu.Unlock()
	}
}

// SnapshotCursors returns a copy of all cached TailCursors keyed by cleaned path.
func (c *TailCache) SnapshotCursors() map[string]TailCursor {
	out := make(map[string]TailCursor)
	if c != nil {
		c.mu.Lock()
		for k, v := range c.cursors {
			out[k] = v
		}
		c.mu.Unlock()
	}
	return out
}

// Reset clears all cached cursors.
func (c *TailCache) Reset() {
	if c != nil {
		c.mu.Lock()
		c.cursors = make(map[string]TailCursor)
		c.mu.Unlock()
	}
}

// FileInode extracts the OS inode number from info when available, or 0.
func FileInode(info os.FileInfo) uint64 {
	if info != nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
			return uint64(st.Ino)
		}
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
			if trimmed := bytes.TrimSpace(lineBytes); len(trimmed) > 0 {
				lines = append(lines, trimmed)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return lines, cur, nil
			}
			return lines, cur, readErr
		}
	}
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
	if err != nil || info.Size() <= 0 {
		return nil, err
	}
	truncated := info.Size() > maxBytes
	if truncated {
		if _, err := f.Seek(info.Size()-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	buf, err := io.ReadAll(f)
	if err != nil || !truncated {
		return buf, err
	}
	if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
		return buf[idx+1:], nil
	}
	return nil, nil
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
	c := &DiskTranscriptCache{entries: make(map[string]CachedTranscriptEntry), seen: make(map[string]bool), onParse: onParse}
	if strings.TrimSpace(cacheDir) == "" {
		return c
	}
	c.path = filepath.Join(cacheDir, diskTranscriptCacheFile)
	if data, err := os.ReadFile(c.path); err == nil {
		var decoded diskTranscriptCacheFileData
		if json.Unmarshal(data, &decoded) == nil && decoded.Version == diskTranscriptCacheVersion && decoded.Entries != nil {
			c.entries = decoded.Entries
		}
	}
	return c
}

func (c *DiskTranscriptCache) lookup(canonPath string, kind TranscriptKind) (CachedTranscriptEntry, bool) {
	if c == nil {
		return CachedTranscriptEntry{}, false
	}
	key := filepath.Clean(canonPath)
	c.mu.Lock()
	c.seen[key] = true
	e, ok := c.entries[key]
	c.mu.Unlock()
	return e, ok && e.Kind == kind
}

// Get returns a cached entry when kind, mtimeNano, and size all match.
func (c *DiskTranscriptCache) Get(canonPath string, kind TranscriptKind, mtimeNano, size int64) (CachedTranscriptEntry, bool) {
	e, ok := c.lookup(canonPath, kind)
	return e, ok && e.MtimeNano == mtimeNano && e.Size == size
}

// GetIncremental returns a prior cached entry and its ByteOffset when the file
// has the same Kind and Inode and has grown (size > ByteOffset > 0).
func (c *DiskTranscriptCache) GetIncremental(canonPath string, kind TranscriptKind, inode uint64, size int64) (CachedTranscriptEntry, int64, bool) {
	if inode == 0 {
		return CachedTranscriptEntry{}, 0, false
	}
	e, ok := c.lookup(canonPath, kind)
	if !ok || e.Inode != inode || e.ByteOffset <= 0 || size <= e.ByteOffset {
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
	entry.Path = key
	c.mu.Lock()
	c.seen[key], c.entries[key], c.dirty = true, entry, true
	c.mu.Unlock()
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
		if !c.seen[p] {
			if _, err := os.Stat(p); os.IsNotExist(err) {
				delete(c.entries, p)
				c.dirty = true
			}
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
	if _, err = tmp.Write(data); err == nil {
		if err = tmp.Chmod(mode); err == nil {
			err = tmp.Close()
		} else {
			_ = tmp.Close()
		}
	} else {
		_ = tmp.Close()
	}
	if err == nil {
		err = os.Rename(tmpPath, path)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}
