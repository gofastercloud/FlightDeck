package acorn

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// SyncSkills materialises any embedded cartridge skills into cacheRoot (when
// skill.Dir is empty) and idempotently symlinks all cartridge skills into
// <workdir>/.agents/skills/<name> and <workdir>/.claude/skills/<name>.
// When a is nil or has no skills, it returns (nil, nil) with zero side effects.
func SyncSkills(a *Acorn, workdir, cacheRoot string) ([]string, error) {
	if a == nil || len(a.Skills) == 0 {
		return nil, nil
	}

	absWorkdir, err := filepath.Abs(strings.TrimSpace(workdir))
	if err != nil {
		return nil, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}

	resolvedCacheRoot := strings.TrimSpace(cacheRoot)
	if resolvedCacheRoot == "" {
		resolvedCacheRoot = filepath.Join(os.TempDir(), "bsq-acorns-cache")
	}

	targetRoots := []string{
		filepath.Join(absWorkdir, ".agents", "skills"),
		filepath.Join(absWorkdir, ".claude", "skills"),
	}

	synced := make([]string, 0, len(a.Skills))
	for _, skill := range a.Skills {
		if err := ValidateName(skill.Name); err != nil {
			return synced, fmt.Errorf("invalid skill name %q: %w", skill.Name, err)
		}

		srcDir := strings.TrimSpace(skill.Dir)
		if srcDir == "" {
			if err := ValidateName(a.Manifest.Name); err != nil {
				return synced, fmt.Errorf("invalid acorn name %q: %w", a.Manifest.Name, err)
			}
			cacheDir := filepath.Join(resolvedCacheRoot, a.Manifest.Name, "skills", skill.Name)
			if err := materialiseSkillFiles(cacheDir, skill.Files); err != nil {
				return synced, fmt.Errorf("materialise builtin skill %q: %w", skill.Name, err)
			}
			srcDir = cacheDir
		}

		for _, root := range targetRoots {
			if err := os.MkdirAll(root, 0o755); err != nil {
				return synced, fmt.Errorf("create skills dir %s: %w", root, err)
			}
			dst := filepath.Join(root, skill.Name)
			if err := ensureSkillSymlink(srcDir, dst, skill.Name); err != nil {
				return synced, err
			}
		}
		synced = append(synced, skill.Name)
	}

	sort.Strings(synced)
	return synced, nil
}

func materialiseSkillFiles(destDir string, files map[string][]byte) error {
	if len(files) == 0 {
		return fmt.Errorf("no files to materialise")
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return fmt.Errorf("resolve cache dir %q: %w", destDir, err)
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return fmt.Errorf("create cache dir %s: %w", absDest, err)
	}

	relPaths := make([]string, 0, len(files))
	for rel := range files {
		relPaths = append(relPaths, rel)
	}
	sort.Strings(relPaths)

	for _, rel := range relPaths {
		cleanRel, err := validateSkillRelPath(rel)
		if err != nil {
			return err
		}
		target := filepath.Join(absDest, filepath.FromSlash(cleanRel))
		if !pathWithinRoot(target, absDest) {
			return fmt.Errorf("skill file path %q escapes cache dir %q", rel, absDest)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create parent dir for %s: %w", target, err)
		}

		content := files[rel]
		if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, content) {
			continue
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return fmt.Errorf("write cached skill file %s: %w", target, err)
		}
	}
	return nil
}

func validateSkillRelPath(rel string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid relative skill file path %q", rel)
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid relative skill file path %q", rel)
	}
	return cleaned, nil
}

func ensureSkillSymlink(src, dst, name string) error {
	info, err := os.Lstat(dst)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("cannot sync acorn skill %q: %s already exists and is not a symlink", name, dst)
		}
		existing, readErr := os.Readlink(dst)
		if readErr == nil && existing == src {
			return nil
		}
		if rmErr := os.Remove(dst); rmErr != nil {
			return fmt.Errorf("replace stale acorn skill symlink %s: %w", dst, rmErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat skill target %s: %w", dst, err)
	}
	if err := os.Symlink(src, dst); err != nil {
		return fmt.Errorf("symlink acorn skill %q (%s -> %s): %w", name, dst, src, err)
	}
	return nil
}
