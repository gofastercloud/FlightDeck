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
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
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
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, ".bsq": true, ".next": true, "target": true, "__pycache__": true,
}

func repomapPrefixEnabled(env func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(LookupEnv(env, EnvRepomapPrefix))) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

func resolveSessionRepomapBudget(env func(string) string) int {
	if n, err := strconv.Atoi(LookupEnv(env, EnvRepomapBudget)); err == nil && n > 0 {
		return n
	}
	return defaultSessionRepomapBudget
}

func buildSessionStartRepomapPrefix(workdir string, env func(string) string) string {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || !repomapPrefixEnabled(env) {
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

	cached, hasCache := readRepomapPrefixCache(cachePath)
	if hasCache && (cached.Version != cacheVer || cached.Budget != budget || cached.Prefix == "") {
		hasCache = false
	}

	var treeHash string
	var treeHashed bool
	if hasCache && fastHead != "" && cached.HeadSHA == fastHead &&
		cached.IndexSize == idxSize && cached.IndexMtimeNs == idxMtimeNs {
		treeHash, treeHashed = computeWorktreeStatHash(workdir), true
		if treeHash != "" && cached.TreeStatHash == treeHash {
			return cached.Prefix
		}
	}

	// Cache miss: verify authoritative git HEAD + working tree status.
	headSHA := fastHead
	if headSHA == "" {
		if out, ok := runGitRepomapCmd(workdir, "rev-parse", "--verify", "HEAD"); ok && len(strings.TrimSpace(string(out))) > 0 {
			headSHA = strings.TrimSpace(string(out))
		} else {
			headSHA = "UNBORN"
		}
	}

	statusOut, statusOK := runGitRepomapCmd(workdir, "status", "--porcelain")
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
	if hasCache && fastHead == "" && cached.HeadSHA == headSHA &&
		cached.StatusHash == statusHash && cached.TreeStatHash == treeHash {
		return cached.Prefix
	}

	prefix := generateSessionStartRepomapPrefix(workdir, budget)
	if prefix == "" {
		return ""
	}
	_ = telemetry.WriteCompactJSONAtomic(cachePath, repomapPrefixCache{
		Version:      cacheVer,
		Budget:       budget,
		HeadSHA:      headSHA,
		StatusHash:   statusHash,
		IndexSize:    idxSize,
		IndexMtimeNs: idxMtimeNs,
		TreeStatHash: treeHash,
		Prefix:       prefix,
	}, 0o600)
	return prefix
}

func generateSessionStartRepomapPrefix(workdir string, budget int) string {
	res, err := repomap.Generate(workdir, repomap.Options{BudgetTokens: budget})
	if err != nil || res.FileCount == 0 || strings.TrimSpace(res.Rendered) == "" {
		return ""
	}
	if prefix := strings.TrimRight(repomap.RenderPrefix(res), "\n"); prefix != "" {
		return prefix + "\n" + lspFirstNavigationGuidance
	}
	return ""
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
	gd, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if gd = strings.TrimSpace(gd); !ok || gd == "" {
		return "", ""
	}
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(workdir, gd)
	}
	gd = filepath.Clean(gd)
	cd := gd
	if cdBytes, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(cdBytes)); rel != "" {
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
	ref, isRef := strings.CutPrefix(head, "ref: ")
	if !isRef {
		if len(head) >= 40 {
			return head
		}
		return ""
	}
	ref = strings.TrimSpace(ref)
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
			if parts := strings.Fields(line); len(parts) == 2 && parts[1] == ref {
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

func runGitRepomapCmd(workdir string, args ...string) ([]byte, bool) {
	fullArgs := append([]string{"-C", workdir}, args...)
	out, err := exec.Command("git", fullArgs...).Output()
	return out, err == nil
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
	var entry repomapPrefixCache
	if data, err := os.ReadFile(cachePath); err == nil && json.Unmarshal(data, &entry) == nil {
		return entry, true
	}
	return repomapPrefixCache{}, false
}
