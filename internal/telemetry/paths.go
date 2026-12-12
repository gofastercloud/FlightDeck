// Package telemetry provides unified Layer-1 transcript parsing, incremental
// tail caching, pricing, cache-regression detection, and `.bsq/` artefact
// readers for BorderSquirrel.
package telemetry

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultBrainDir returns ~/.gemini/antigravity-cli/brain when present,
// falling back to ~/.gemini/antigravity/brain.
func DefaultBrainDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return DefaultBrainDirFromHome(home)
}

// DefaultBrainDirFromHome resolves the Antigravity brain directory relative to home.
func DefaultBrainDirFromHome(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	if info, err := os.Stat(cliDir); err == nil && info.IsDir() {
		return cliDir
	}
	return filepath.Join(home, ".gemini", "antigravity", "brain")
}

// DefaultClaudeDir returns ~/.claude when the user's home directory is available.
func DefaultClaudeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// DefaultCacheDir returns the default on-disk cache directory for transcript
// and rollup caches ($BSQ_STATS_CACHE_DIR, $XDG_CACHE_HOME/bsq, or
// os.UserCacheDir()/bsq).
func DefaultCacheDir(getenv func(string) string) string {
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
	if state := strings.TrimSpace(getenv("XDG_STATE_HOME")); state != "" {
		return filepath.Join(state, "bsq", "stats-cache")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".local", "state", "bsq", "stats-cache")
	}
	return filepath.Join(os.TempDir(), "bsq-stats-cache")
}

// NormaliseScopePath converts p to an absolute, cleaned path with symlinks
// resolved on the longest existing ancestor so deleted files and macOS
// /var -> /private/var paths match consistently.
func NormaliseScopePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	cur := filepath.Clean(p)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, real)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return filepath.Clean(p)
}

// PathNormaliser provides thread-safe, per-scan memoised path normalisation.
type PathNormaliser struct {
	mu    sync.Mutex
	cache map[string]string
}

// NewPathNormaliser constructs an empty PathNormaliser.
func NewPathNormaliser() *PathNormaliser {
	return &PathNormaliser{cache: make(map[string]string)}
}

// Normalise returns NormaliseScopePath(p), memoising results for the lifetime
// of the PathNormaliser. Safe to call on a nil receiver.
func (n *PathNormaliser) Normalise(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if n != nil {
		n.mu.Lock()
		if v, ok := n.cache[p]; ok {
			n.mu.Unlock()
			return v
		}
		n.mu.Unlock()
	}
	v := NormaliseScopePath(p)
	if n != nil {
		n.mu.Lock()
		n.cache[p] = v
		n.mu.Unlock()
	}
	return v
}

// NormaliseAndCompactPath resolves symlinks via norm and collapses existing
// regular files to their parent directory so cached path lists stay compact.
func NormaliseAndCompactPath(raw string, norm *PathNormaliser) string {
	np := norm.Normalise(raw)
	if np == "" {
		return ""
	}
	if st, err := os.Stat(np); err == nil && !st.IsDir() {
		return filepath.Dir(np)
	}
	return np
}

// CompactedNormPaths normalises rawPaths, collapses regular files to their
// parent directory, deduplicates, and returns a sorted slice.
func CompactedNormPaths(rawPaths []string, norm *PathNormaliser) []string {
	if len(rawPaths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawPaths))
	out := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		np := NormaliseAndCompactPath(raw, norm)
		if np == "" {
			continue
		}
		if _, ok := seen[np]; ok {
			continue
		}
		seen[np] = struct{}{}
		out = append(out, np)
	}
	sort.Strings(out)
	return out
}

// NormaliseWorkdirList normalises and deduplicates a slice of workspace paths.
func NormaliseWorkdirList(workdirs []string) []string {
	seen := make(map[string]struct{}, len(workdirs))
	out := make([]string, 0, len(workdirs))
	for _, wd := range workdirs {
		norm := NormaliseScopePath(wd)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

// NormPathTouchesAny reports whether norm equals or lies beneath any directory
// in normWorkdirs (which must already be normalised via NormaliseScopePath).
func NormPathTouchesAny(norm string, normWorkdirs []string) bool {
	if norm == "" {
		return false
	}
	for _, nw := range normWorkdirs {
		if norm == nw || strings.HasPrefix(norm, nw+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// PathTouchesAnyWorkdir normalises candidate and reports whether it touches any
// normalised workdir in normWorkdirs.
func PathTouchesAnyWorkdir(candidate string, normWorkdirs []string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}
	return NormPathTouchesAny(NormaliseScopePath(candidate), normWorkdirs)
}

// IsMetadataEditPath reports whether p points inside Antigravity brain or
// Claude metadata directories rather than a repository file.
func IsMetadataEditPath(p string) bool {
	slashed := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
	if strings.Contains(slashed, "/.gemini/antigravity-cli/brain/") || strings.HasSuffix(slashed, "/.gemini/antigravity-cli/brain") {
		return true
	}
	if strings.Contains(slashed, "/.gemini/antigravity/brain/") || strings.HasSuffix(slashed, "/.gemini/antigravity/brain") {
		return true
	}
	if strings.HasSuffix(slashed, "/.claude") || strings.Contains(slashed, "/.claude/") {
		return true
	}
	return false
}

// IsScratchTempPath reports whether p points inside OS temporary/scratch dirs.
func IsScratchTempPath(p string) bool {
	slashed := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
	for _, prefix := range []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if slashed == prefix || strings.HasPrefix(slashed, prefix+"/") {
			return true
		}
	}
	return false
}

// IsRepoEditPath reports whether targetPath refers to a repository/workspace
// file rather than a brain/claude metadata or temp/scratch path.
func IsRepoEditPath(targetPath, brainDir, convID string) bool {
	return IsRepoEditPathInWorkdir(targetPath, brainDir, convID, "")
}

// IsRepoEditPathInWorkdir reports whether targetPath is a repository edit for
// workdir (when non-empty) and outside brain, claude, and temp/scratch dirs.
func IsRepoEditPathInWorkdir(targetPath, brainDir, convID, workdir string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	clean := filepath.Clean(targetPath)
	if brainDir != "" && convID != "" {
		convBrainDir := filepath.Clean(filepath.Join(brainDir, convID))
		if clean == convBrainDir || strings.HasPrefix(clean, convBrainDir+string(filepath.Separator)) {
			return false
		}
	}
	if convID != "" {
		slashed := filepath.ToSlash(clean)
		needle := "/brain/" + convID
		if strings.HasSuffix(slashed, needle) || strings.Contains(slashed, needle+"/") {
			return false
		}
	}
	if IsMetadataEditPath(clean) {
		return false
	}
	if strings.TrimSpace(workdir) != "" {
		normTarget := NormaliseScopePath(clean)
		normWorkdir := NormaliseScopePath(workdir)
		return NormPathTouchesAny(normTarget, []string{normWorkdir})
	}
	return !IsScratchTempPath(clean)
}

// InWindow reports whether ts falls within the [since, +inf) time window.
// A nil or zero since accepts all timestamps; a zero ts is excluded when since is set.
func InWindow(ts time.Time, since *time.Time) bool {
	if since == nil || since.IsZero() {
		return true
	}
	if ts.IsZero() {
		return false
	}
	return !ts.Before(*since)
}
