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

const maxProofFileBytes = 2 * 1024 * 1024

var (
	proofPlaceholderRe = regexp.MustCompile(`\b(?:sorry|admit|Admitted)\b`)
	proofSkipDirNames  = map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".lake":        true,
		".agents":      true,
		".claude":      true,
	}
	proofCodeExts = map[string]bool{
		".lean": true,
		".v":    true,
		".tla":  true,
		".thy":  true,
		".als":  true,
	}
)

func isProofDocFile(relSlash string) bool {
	lower := strings.ToLower(relSlash)
	if !strings.HasSuffix(lower, ".md") {
		return false
	}
	return strings.HasPrefix(lower, "proofs/") || strings.HasPrefix(lower, "specs/")
}

// CheckProof runs deterministic Layer-1 formal-verification hygiene checks across
// Lean/Coq/TLA+/Isabelle/Alloy files and proofs/ or specs/ markdown files under
// workdir, flagging invalid UTF-8, symlink escapes, incomplete proof
// placeholders (sorry, admit, Admitted), and unclosed markdown code fences.
func CheckProof(workdir string) ([]string, error) {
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
		if d.IsDir() && proofSkipDirNames[d.Name()] {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			if proofSkipDirNames[d.Name()] {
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
		if d.IsDir() {
			return nil
		}

		rel, relErr := filepath.Rel(canonWorkdir, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		ext := strings.ToLower(filepath.Ext(d.Name()))
		isFormal := proofCodeExts[ext]
		isDoc := isProofDocFile(relSlash)
		if !isFormal && !isDoc {
			return nil
		}

		raw, readErr := readBoundedCheckFile(p, maxProofFileBytes)
		if readErr != nil {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: %v", relSlash, readErr))
			return nil
		}
		if !utf8.Valid(raw) {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: file is not valid UTF-8", relSlash))
			return nil
		}

		content := string(raw)
		if isFormal {
			lines := strings.Split(content, "\n")
			for idx, line := range lines {
				trimmedLine := strings.TrimSpace(line)
				if strings.HasPrefix(trimmedLine, "--") || strings.HasPrefix(trimmedLine, "//") || strings.HasPrefix(trimmedLine, `\*`) {
					continue
				}
				if m := proofPlaceholderRe.FindString(line); m != "" {
					diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: incomplete proof placeholder %q", relSlash, idx+1, m))
				}
			}
		}
		if isDoc {
			lines := strings.Split(content, "\n")
			inFence := false
			fenceLine := 0
			for idx, rawLine := range lines {
				trimmedLine := strings.TrimSpace(rawLine)
				if strings.HasPrefix(trimmedLine, "```") || strings.HasPrefix(trimmedLine, "~~~") {
					if !inFence {
						inFence = true
						fenceLine = idx + 1
					} else {
						inFence = false
						fenceLine = 0
					}
				}
			}
			if inFence {
				diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: unclosed fenced code block", relSlash, fenceLine))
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
