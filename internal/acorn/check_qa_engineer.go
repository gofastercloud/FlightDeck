package acorn

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxQAEngineerFileBytes = 2 * 1024 * 1024

var (
	qaSkipCallRe   = regexp.MustCompile(`\b(?:t\.Skip(?:Now|f)?|it\.skip|test\.skip|describe\.skip|pytest\.mark\.skip)\s*\(`)
	qaIssueRefRe   = regexp.MustCompile(`(?:#\d+|https?://\S+)`)
	qaSkipDirNames = map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".agents":      true,
		".claude":      true,
	}
)

func isQATestFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, "_test.go") || strings.HasSuffix(lower, "_test.py") {
		return true
	}
	if strings.HasPrefix(lower, "test_") && strings.HasSuffix(lower, ".py") {
		return true
	}
	for _, ext := range []string{".test.js", ".test.ts", ".test.jsx", ".test.tsx", ".spec.js", ".spec.ts", ".spec.jsx", ".spec.tsx"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// CheckQAEngineer runs deterministic Layer-1 test-hygiene verification across
// test files under workdir, flagging invalid UTF-8, symlink escapes, and
// unreferenced test skips.
func CheckQAEngineer(workdir string) ([]string, error) {
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absWorkdir, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	canonWorkdir, err := filepath.EvalSymlinks(absWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("canonicalise workdir %q: %w", absWorkdir, err)
	}

	var diags []string
	walkErr := filepath.WalkDir(canonWorkdir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() && qaSkipDirNames[d.Name()] {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			if qaSkipDirNames[d.Name()] {
				return nil
			}
			resolved, sErr := filepath.EvalSymlinks(p)
			if sErr != nil {
				return fmt.Errorf("resolve symlink %q: %w", p, sErr)
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				return fmt.Errorf("symlink %q escapes workdir %q", p, canonWorkdir)
			}
			return nil
		}
		if d.IsDir() || !isQATestFile(d.Name()) {
			return nil
		}

		rel, relErr := filepath.Rel(canonWorkdir, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)

		raw, readErr := readBoundedCheckFile(p, maxQAEngineerFileBytes)
		if readErr != nil {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: %v", relSlash, readErr))
			return nil
		}
		if !utf8.Valid(raw) {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: file is not valid UTF-8", relSlash))
			return nil
		}

		lines := strings.Split(string(raw), "\n")
		for idx, line := range lines {
			if !qaSkipCallRe.MatchString(line) {
				continue
			}
			hasRef := qaIssueRefRe.MatchString(line)
			if !hasRef && idx > 0 {
				hasRef = qaIssueRefRe.MatchString(lines[idx-1])
			}
			if !hasRef {
				diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: skipped test must reference a tracking issue (#N or URL)", relSlash, idx+1))
			}
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	sort.Strings(diags)
	return diags, nil
}
