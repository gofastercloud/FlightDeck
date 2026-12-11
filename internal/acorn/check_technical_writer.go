package acorn

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxTechnicalWriterFileBytes = 2 * 1024 * 1024

var (
	technicalWriterRootFiles = []string{"README.md", "CHANGELOG.md", "CONTRIBUTING.md"}
	technicalWriterRootDirs  = []string{"docs", "tutorials", "examples"}
)

// CheckTechnicalWriter runs deterministic Layer-1 documentation checks across
// README.md, CHANGELOG.md, CONTRIBUTING.md, docs/, tutorials/, and examples/
// under workdir (when present), verifying valid UTF-8, symlink containment,
// closed fenced code blocks, non-empty headings, and resolvable relative links.
func CheckTechnicalWriter(workdir string) ([]string, error) {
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

	var files []string
	seen := make(map[string]struct{})
	addFile := func(p string) {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			files = append(files, p)
		}
	}

	for _, name := range technicalWriterRootFiles {
		candidate := filepath.Join(canonWorkdir, name)
		linfo, lErr := os.Lstat(candidate)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				continue
			}
			return nil, lErr
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			resolved, sErr := filepath.EvalSymlinks(candidate)
			if sErr != nil {
				return nil, fmt.Errorf("resolve symlink %q: %w", candidate, sErr)
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				return nil, fmt.Errorf("symlink %q escapes workdir %q", candidate, canonWorkdir)
			}
			continue
		}
		if !linfo.IsDir() {
			addFile(candidate)
		}
	}

	for _, dirName := range technicalWriterRootDirs {
		rootDir := filepath.Join(canonWorkdir, dirName)
		linfo, lErr := os.Lstat(rootDir)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				continue
			}
			return nil, lErr
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			resolved, sErr := filepath.EvalSymlinks(rootDir)
			if sErr != nil {
				return nil, fmt.Errorf("resolve symlink %q: %w", rootDir, sErr)
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				return nil, fmt.Errorf("symlink %q escapes workdir %q", rootDir, canonWorkdir)
			}
			continue
		}
		if !linfo.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.Type()&os.ModeSymlink != 0 {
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
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext == ".md" || ext == ".mdx" {
				addFile(p)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}

	var diags []string
	for _, p := range files {
		rel, relErr := filepath.Rel(canonWorkdir, p)
		if relErr != nil {
			return nil, relErr
		}
		relSlash := filepath.ToSlash(rel)

		raw, readErr := readBoundedCheckFile(p, maxTechnicalWriterFileBytes)
		if readErr != nil {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: %v", relSlash, readErr))
			continue
		}
		if !utf8.Valid(raw) {
			diags = append(diags, fmt.Sprintf("%s:1:1: blocking: file is not valid UTF-8", relSlash))
			continue
		}

		diags = append(diags, checkMarkdownDoc(canonWorkdir, p, relSlash, string(raw))...)
	}

	sort.Strings(diags)
	return diags, nil
}

func checkMarkdownDoc(canonWorkdir, filePath, relSlash, content string) []string {
	var diags []string
	lines := strings.Split(content, "\n")
	inFence := false
	fenceLine := 0
	fileDir := filepath.Dir(filePath)

	for idx, rawLine := range lines {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			if !inFence {
				inFence = true
				fenceLine = lineNo
			} else {
				inFence = false
				fenceLine = 0
			}
			continue
		}
		if inFence {
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			headingText := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if headingText == "" {
				diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: empty markdown heading", relSlash, lineNo))
			}
		}

		cleaned := inlineCodeSpanRe.ReplaceAllString(rawLine, "")
		for _, m := range mdLinkTargetRe.FindAllStringSubmatch(cleaned, -1) {
			if len(m) < 2 {
				continue
			}
			target := strings.TrimSpace(m[1])
			if target == "" || strings.HasPrefix(target, "#") {
				continue
			}
			if idxSpace := strings.IndexAny(target, " \t"); idxSpace > 0 {
				target = target[:idxSpace]
			}
			target = strings.Trim(target, "<>")
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			if hashIdx := strings.IndexByte(target, '#'); hashIdx >= 0 {
				target = target[:hashIdx]
			}
			if qIdx := strings.IndexByte(target, '?'); qIdx >= 0 {
				target = target[:qIdx]
			}
			if target == "" {
				continue
			}
			var candidate string
			if strings.HasPrefix(target, "/") {
				candidate = filepath.Join(canonWorkdir, strings.TrimPrefix(target, "/"))
			} else {
				candidate = filepath.Join(fileDir, target)
			}
			resolved, rErr := filepath.EvalSymlinks(candidate)
			if rErr != nil {
				diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: broken relative link %q", relSlash, lineNo, m[1]))
				continue
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: relative link %q escapes repository root", relSlash, lineNo, m[1]))
			}
		}
	}

	if inFence {
		diags = append(diags, fmt.Sprintf("%s:%d:1: blocking: unclosed fenced code block", relSlash, fenceLine))
	}
	return diags
}
