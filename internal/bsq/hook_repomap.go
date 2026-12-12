package bsq

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/repomap"
)

const (
	// EnvRepomapPrefix controls whether SessionStart and SubagentStart hooks inject
	// the immutable repository symbol map prefix (set to "0", "false", "off", or "no" to opt out).
	EnvRepomapPrefix = "BSQ_REPOMAP_PREFIX"

	// EnvRepomapBudget overrides the token budget for the auto-injected repo map prefix.
	EnvRepomapBudget = "BSQ_REPOMAP_BUDGET"

	defaultSessionRepomapBudget = 1500
	repomapCacheFormatVersion   = 1
)

const lspFirstNavigationGuidance = "Navigation (bsq lsp-first): Locate files/symbols in the repo map above, then use `bsq lsp def <file>:<line>:<col>`, `bsq lsp refs <file>:<line>:<col>`, `bsq lsp hover <file>:<line>:<col>`, and `bsq lsp syms <query>` instead of broad grep loops or full-file reads."

type repomapPrefixCache struct {
	Version      string `json:"version"`
	Budget       int    `json:"budget"`
	HeadSHA      string `json:"head_sha"`
	StatusHash   string `json:"status_hash"`
	IndexSize    int64  `json:"index_size"`
	IndexMtimeNs int64  `json:"index_mtime_ns"`
	TreeStatHash string `json:"tree_stat_hash"`
	Prefix       string `json:"prefix"`
}

var repomapCacheSkippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".bsq":         true,
	".next":        true,
	"target":       true,
	"__pycache__":  true,
}

func repomapPrefixEnabled(env func(string) string) bool {
	raw := strings.ToLower(strings.TrimSpace(LookupEnv(env, EnvRepomapPrefix)))
	switch raw {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

func resolveSessionRepomapBudget(env func(string) string) int {
	raw := LookupEnv(env, EnvRepomapBudget)
	if raw == "" {
		return defaultSessionRepomapBudget
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultSessionRepomapBudget
	}
	return n
}

func buildSessionStartRepomapPrefix(workdir string, env func(string) string) string {
	if !repomapPrefixEnabled(env) {
		return ""
	}
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return ""
	}
	budget := resolveSessionRepomapBudget(env)
	cacheVer := fmt.Sprintf("v%d-repomap%d", repomapCacheFormatVersion, repomap.SchemaVersion)

	gitDir, commonDir := resolveGitDirs(workdir)
	if gitDir == "" {
		// Non-git directory: degrade gracefully to fresh generation.
		return generateSessionStartRepomapPrefix(workdir, budget)
	}

	cachePath := filepath.Join(workdir, ".bsq", fmt.Sprintf("repomap-prefix-%d.json", budget))
	fastHead := readHeadSHAFromGitDir(gitDir, commonDir)
	idxSize, idxMtimeNs := statGitIndex(gitDir)

	var treeHash string
	var treeHashed bool

	if fastHead != "" {
		if cached, ok := readRepomapPrefixCache(cachePath); ok {
			if cached.Version == cacheVer &&
				cached.Budget == budget &&
				cached.HeadSHA == fastHead &&
				cached.IndexSize == idxSize &&
				cached.IndexMtimeNs == idxMtimeNs &&
				cached.Prefix != "" {
				treeHash, treeHashed = computeWorktreeStatHash(workdir), true
				if treeHash != "" && cached.TreeStatHash == treeHash {
					return cached.Prefix
				}
			}
		}
	}

	// Cache miss: verify authoritative git HEAD + working tree status.
	headSHA := fastHead
	if headSHA == "" {
		var ok bool
		headSHA, ok = runGitHeadSHA(workdir)
		if !ok {
			// Unborn repo or git unavailable: check if git status works, else degrade.
			if _, statusOK := runGitStatusPorcelain(workdir); !statusOK {
				return generateSessionStartRepomapPrefix(workdir, budget)
			}
			headSHA = "UNBORN"
		}
	}

	statusOut, statusOK := runGitStatusPorcelain(workdir)
	if !statusOK {
		return generateSessionStartRepomapPrefix(workdir, budget)
	}
	statusSum := sha256.Sum256(statusOut)
	statusHash := hex.EncodeToString(statusSum[:])

	// Re-stat .git/index after git status, as git status may refresh index stat metadata.
	idxSize, idxMtimeNs = statGitIndex(gitDir)

	if !treeHashed {
		treeHash = computeWorktreeStatHash(workdir)
	}

	// If fastHead was empty (e.g. packed-refs edge case or unborn), re-check cache by authoritative key.
	if fastHead == "" {
		if cached, ok := readRepomapPrefixCache(cachePath); ok {
			if cached.Version == cacheVer &&
				cached.Budget == budget &&
				cached.HeadSHA == headSHA &&
				cached.StatusHash == statusHash &&
				cached.TreeStatHash == treeHash &&
				cached.Prefix != "" {
				return cached.Prefix
			}
		}
	}

	prefix := generateSessionStartRepomapPrefix(workdir, budget)
	if prefix == "" {
		return ""
	}

	entry := repomapPrefixCache{
		Version:      cacheVer,
		Budget:       budget,
		HeadSHA:      headSHA,
		StatusHash:   statusHash,
		IndexSize:    idxSize,
		IndexMtimeNs: idxMtimeNs,
		TreeStatHash: treeHash,
		Prefix:       prefix,
	}
	writeRepomapPrefixCache(cachePath, entry)
	return prefix
}

func generateSessionStartRepomapPrefix(workdir string, budget int) string {
	res, err := repomap.Generate(workdir, repomap.Options{
		BudgetTokens: budget,
	})
	if err != nil || res.FileCount == 0 || strings.TrimSpace(res.Rendered) == "" {
		return ""
	}
	prefix := strings.TrimRight(repomap.RenderPrefix(res), "\n")
	if prefix == "" {
		return ""
	}
	return prefix + "\n" + lspFirstNavigationGuidance
}

func resolveGitDirs(workdir string) (gitDir, commonDir string) {
	dotGit := filepath.Join(workdir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", ""
	}
	if info.IsDir() {
		return dotGit, dotGit
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", ""
	}
	line := strings.TrimSpace(string(data))
	const prefix = "gitdir:"
	if !strings.HasPrefix(line, prefix) {
		return "", ""
	}
	gd := strings.TrimSpace(line[len(prefix):])
	if gd == "" {
		return "", ""
	}
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(workdir, gd)
	}
	gd = filepath.Clean(gd)
	cd := gd
	if cdBytes, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
		rel := strings.TrimSpace(string(cdBytes))
		if rel != "" {
			if !filepath.IsAbs(rel) {
				rel = filepath.Join(gd, rel)
			}
			cd = filepath.Clean(rel)
		}
	}
	return gd, cd
}

func readHeadSHAFromGitDir(gitDir, commonDir string) string {
	raw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(raw))
	if head == "" {
		return ""
	}
	const refPrefix = "ref: "
	if !strings.HasPrefix(head, refPrefix) {
		if len(head) >= 40 {
			return head
		}
		return ""
	}
	ref := strings.TrimSpace(head[len(refPrefix):])
	if ref == "" {
		return ""
	}
	for _, base := range []string{gitDir, commonDir} {
		if base == "" {
			continue
		}
		if refBytes, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil {
			if sha := strings.TrimSpace(string(refBytes)); sha != "" {
				return sha
			}
		}
	}
	if packed, err := os.ReadFile(filepath.Join(commonDir, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(packed), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
				continue
			}
			parts := strings.Fields(line)
			if len(parts) == 2 && parts[1] == ref {
				return parts[0]
			}
		}
	}
	return ""
}

func statGitIndex(gitDir string) (int64, int64) {
	info, err := os.Stat(filepath.Join(gitDir, "index"))
	if err != nil {
		return 0, 0
	}
	return info.Size(), info.ModTime().UnixNano()
}

func runGitHeadSHA(workdir string) (string, bool) {
	out, err := exec.Command("git", "-C", workdir, "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		return "", false
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", false
	}
	return sha, true
}

func runGitStatusPorcelain(workdir string) ([]byte, bool) {
	out, err := exec.Command("git", "-C", workdir, "status", "--porcelain").Output()
	if err != nil {
		return nil, false
	}
	return out, true
}

func computeWorktreeStatHash(workdir string) string {
	h := sha256.New()
	var buf [16]byte
	err := filepath.WalkDir(workdir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if path == workdir {
				return nil
			}
			if repomapCacheSkippedDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(workdir, path)
		if err != nil {
			return nil
		}
		h.Write([]byte(filepath.ToSlash(rel)))
		h.Write([]byte{0})
		binary.LittleEndian.PutUint64(buf[:8], uint64(info.Size()))
		binary.LittleEndian.PutUint64(buf[8:], uint64(info.ModTime().UnixNano()))
		h.Write(buf[:])
		return nil
	})
	if err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readRepomapPrefixCache(cachePath string) (repomapPrefixCache, bool) {
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return repomapPrefixCache{}, false
	}
	var entry repomapPrefixCache
	if err := json.Unmarshal(data, &entry); err != nil {
		return repomapPrefixCache{}, false
	}
	return entry, true
}

func writeRepomapPrefixCache(cachePath string, entry repomapPrefixCache) {
	cacheDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	tmpFile, err := os.CreateTemp(cacheDir, "repomap-prefix-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return
	}
	if err := tmpFile.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		return
	}
	cleanup = false
}
