package hook

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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
	return !slices.Contains([]string{"0", "false", "off", "no"}, strings.ToLower(strings.TrimSpace(bsq.LookupEnv(env, EnvRepomapPrefix))))
}

func buildSessionStartRepomapPrefix(workdir string, env func(string) string) string {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || !repomapPrefixEnabled(env) {
		return ""
	}
	budget := int(bsq.ResolveInt64Config(0, "", EnvRepomapBudget, defaultSessionRepomapBudget, env))
	cacheVer := fmt.Sprintf("v%d-repomap%d", repomapCacheFormatVersion, repomap.SchemaVersion)

	gitDir, commonDir := resolveGitDirs(workdir)
	if gitDir == "" {
		return generateSessionStartRepomapPrefix(workdir, budget)
	}

	cachePath := filepath.Join(workdir, ".bsq", fmt.Sprintf("repomap-prefix-%d.json", budget))
	fastHead := readHeadSHAFromGitDir(gitDir, commonDir)
	idxSize, idxMtimeNs := statGitIndex(gitDir)

	cached, hasCache := readHookJSON[repomapPrefixCache](cachePath)
	if hasCache && (cached.Version != cacheVer || cached.Budget != budget || cached.Prefix == "") {
		hasCache = false
	}

	var treeHash string
	if hasCache && fastHead != "" && cached.HeadSHA == fastHead &&
		cached.IndexSize == idxSize && cached.IndexMtimeNs == idxMtimeNs {
		if treeHash = computeWorktreeStatHash(workdir); treeHash != "" && cached.TreeStatHash == treeHash {
			return cached.Prefix
		}
	}

	headSHA := fastHead
	if headSHA == "" {
		if out, err := exec.Command("git", "-C", workdir, "rev-parse", "--verify", "HEAD").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
			headSHA = strings.TrimSpace(string(out))
		} else {
			headSHA = "UNBORN"
		}
	}

	statusOut, err := exec.Command("git", "-C", workdir, "status", "--porcelain").Output()
	if err != nil {
		return generateSessionStartRepomapPrefix(workdir, budget)
	}
	statusSum := sha256.Sum256(statusOut)
	statusHash := hex.EncodeToString(statusSum[:])

	idxSize, idxMtimeNs = statGitIndex(gitDir)
	if treeHash == "" {
		treeHash = computeWorktreeStatHash(workdir)
	}
	if hasCache && fastHead == "" && cached.HeadSHA == headSHA &&
		cached.StatusHash == statusHash && cached.TreeStatHash == treeHash {
		return cached.Prefix
	}

	prefix := generateSessionStartRepomapPrefix(workdir, budget)
	if prefix == "" {
		return ""
	}
	_ = telemetry.WriteCompactJSONAtomic(cachePath, repomapPrefixCache{
		Version: cacheVer, Budget: budget, HeadSHA: headSHA, StatusHash: statusHash,
		IndexSize: idxSize, IndexMtimeNs: idxMtimeNs, TreeStatHash: treeHash, Prefix: prefix,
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

func resolveGitPath(base, raw string) string {
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(base, raw)
	}
	return filepath.Clean(raw)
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
	gd = resolveGitPath(workdir, gd)
	cd := gd
	if cdBytes, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(cdBytes)); rel != "" {
			cd = resolveGitPath(gd, rel)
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
	if ref = strings.TrimSpace(ref); ref == "" {
		return ""
	}
	for _, base := range []string{gitDir, commonDir} {
		if base == "" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b))
		}
	}
	if packed, err := os.ReadFile(filepath.Join(commonDir, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(packed), "\n") {
			if line = strings.TrimSpace(line); line == "" || line[0] == '#' || line[0] == '^' {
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
	if info, err := os.Stat(filepath.Join(gitDir, "index")); err == nil {
		return info.Size(), info.ModTime().UnixNano()
	}
	return 0, 0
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
			if path != workdir && (repomapCacheSkippedDirs[name] || strings.HasPrefix(name, ".")) {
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
