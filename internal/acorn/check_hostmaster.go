package acorn

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxHostmasterFileBytes is the maximum permitted size of a single markdown file
	// checked by CheckHostmaster (2 MiB).
	MaxHostmasterFileBytes = 2 * 1024 * 1024

	// HostmasterSeverityBlocking marks a finding that fails the Layer-1 check.
	HostmasterSeverityBlocking = "BLOCKING"
	// HostmasterSeverityAdvisory marks an informational finding that does not fail the check.
	HostmasterSeverityAdvisory = "ADVISORY"
)

var hostmasterContentRoots = []string{"content", "posts", "docs"}

var hostmasterDateLayouts = []string{
	"2006-01-02",
	time.RFC3339,
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04:05 -0700",
	"2006-01-02 15:04:05 MST",
}

var (
	inlineCodeSpanRe = regexp.MustCompile("`[^`]*`")
	mdLinkTargetRe   = regexp.MustCompile(`!?\[[^\]]*\]\(([^)]+)\)`)
)

// HostmasterFinding represents a single deterministic editorial/publishing check finding.
type HostmasterFinding struct {
	Severity string `json:"severity"` // "BLOCKING" | "ADVISORY"
	File     string `json:"file"`
	Line     int    `json:"line"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
}

// HostmasterCheckReport summarises the outcome of CheckHostmaster.
type HostmasterCheckReport struct {
	Passed       bool                `json:"passed"`
	FilesChecked int                 `json:"files_checked"`
	Findings     []HostmasterFinding `json:"findings,omitempty"`
}

// CheckHostmaster walks content/, posts/, and docs/ under workdir (when present)
// and runs deterministic Layer-1 checks on .md and .mdx files.
func CheckHostmaster(workdir string) (HostmasterCheckReport, error) {
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absWorkdir, err := filepath.Abs(trimmed)
	if err != nil {
		return HostmasterCheckReport{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	canonWorkdir, err := filepath.EvalSymlinks(absWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return HostmasterCheckReport{Passed: true}, nil
		}
		return HostmasterCheckReport{}, fmt.Errorf("canonicalise workdir %q: %w", absWorkdir, err)
	}

	report := HostmasterCheckReport{Passed: true}

	for _, rootName := range hostmasterContentRoots {
		rootDir := filepath.Join(absWorkdir, rootName)
		info, err := os.Lstat(rootDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return HostmasterCheckReport{}, fmt.Errorf("stat %s dir %q: %w", rootName, rootDir, err)
		}
		canonRoot, err := filepath.EvalSymlinks(rootDir)
		if err != nil {
			return HostmasterCheckReport{}, fmt.Errorf("canonicalise %s dir %q: %w", rootName, rootDir, err)
		}
		if !pathWithinRoot(canonRoot, canonWorkdir) {
			return HostmasterCheckReport{}, fmt.Errorf("%s dir %q escapes workdir %q via symlink", rootName, rootDir, absWorkdir)
		}
		if !info.IsDir() {
			statInfo, statErr := os.Stat(canonRoot)
			if statErr != nil || !statInfo.IsDir() {
				continue
			}
		}

		walkErr := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				resolved, resErr := filepath.EvalSymlinks(path)
				if resErr != nil {
					return fmt.Errorf("resolve symlink %q: %w", path, resErr)
				}
				if !pathWithinRoot(resolved, canonWorkdir) {
					return fmt.Errorf("symlink %q escapes workdir %q", path, absWorkdir)
				}
				return nil
			}
			if d.IsDir() {
				if path != rootDir && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext != ".md" && ext != ".mdx" {
				return nil
			}

			report.FilesChecked++
			rel, relErr := filepath.Rel(absWorkdir, path)
			if relErr != nil {
				rel = path
			}
			relSlash := filepath.ToSlash(rel)

			findings, checkErr := checkHostmasterFile(absWorkdir, canonWorkdir, path, relSlash, rootName)
			if checkErr != nil {
				return checkErr
			}
			report.Findings = append(report.Findings, findings...)
			return nil
		})
		if walkErr != nil {
			return HostmasterCheckReport{}, walkErr
		}
	}

	sort.Slice(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Message < b.Message
	})

	for _, f := range report.Findings {
		if f.Severity == HostmasterSeverityBlocking {
			report.Passed = false
			break
		}
	}

	return report, nil
}

func checkHostmasterFile(absWorkdir, canonWorkdir, path, relSlash, rootName string) ([]HostmasterFinding, error) {
	raw, tooLarge, err := readHostmasterBounded(path)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", relSlash, err)
	}
	if tooLarge {
		return []HostmasterFinding{{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "file-too-large",
			Message:  fmt.Sprintf("file exceeds maximum size of %d bytes", MaxHostmasterFileBytes),
		}}, nil
	}
	if !utf8.Valid(raw) {
		return []HostmasterFinding{{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "invalid-utf8",
			Message:  "file is not valid UTF-8",
		}}, nil
	}

	normalised := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(normalised, "\n")

	requiresFrontmatter := rootName == "content" || rootName == "posts"
	bodyStart, fmFindings := validateHostmasterFrontmatter(relSlash, lines, requiresFrontmatter)

	var findings []HostmasterFinding
	findings = append(findings, fmFindings...)

	bodyFindings := validateHostmasterBody(absWorkdir, canonWorkdir, path, relSlash, lines, bodyStart)
	findings = append(findings, bodyFindings...)
	return findings, nil
}

func readHostmasterBounded(path string) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, MaxHostmasterFileBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(raw) > MaxHostmasterFileBytes {
		return nil, true, nil
	}
	return raw, false, nil
}

type frontmatterField struct {
	value string
	line  int
	set   bool
}

func validateHostmasterFrontmatter(relSlash string, lines []string, required bool) (int, []HostmasterFinding) {
	if len(lines) == 0 {
		if required {
			return 0, []HostmasterFinding{{
				Severity: HostmasterSeverityBlocking,
				File:     relSlash,
				Line:     1,
				Rule:     "missing-frontmatter",
				Message:  "article is missing YAML (---) or TOML (+++) frontmatter",
			}}
		}
		return 0, nil
	}

	first := strings.TrimSpace(lines[0])
	var sep string
	switch first {
	case "---":
		sep = "=" // Wait: YAML uses ':'
	case "+++":
		sep = "toml"
	default:
		if required {
			return 0, []HostmasterFinding{{
				Severity: HostmasterSeverityBlocking,
				File:     relSlash,
				Line:     1,
				Rule:     "missing-frontmatter",
				Message:  "article is missing YAML (---) or TOML (+++) frontmatter",
			}}
		}
		return 0, nil
	}

	isYAML := sep != "toml"
	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if isYAML && (trimmed == "---" || trimmed == "...") {
			closeIdx = i
			break
		}
		if !isYAML && trimmed == "+++" {
			closeIdx = i
			break
		}
	}
	if closeIdx == -1 {
		return len(lines), []HostmasterFinding{{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "unclosed-frontmatter",
			Message:  "frontmatter block is not closed",
		}}
	}

	fields := parseFrontmatterFields(lines[1:closeIdx], isYAML)
	var findings []HostmasterFinding

	titleField := fields["title"]
	if required && (!titleField.set || strings.TrimSpace(titleField.value) == "") {
		findings = append(findings, HostmasterFinding{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "missing-title",
			Message:  "frontmatter must include a non-empty title",
		})
	}

	dateField := fields["date"]
	if required && (!dateField.set || strings.TrimSpace(dateField.value) == "") {
		findings = append(findings, HostmasterFinding{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "missing-date",
			Message:  "frontmatter must include a non-empty date",
		})
	} else if dateField.set && strings.TrimSpace(dateField.value) != "" {
		if !isValidHostmasterDate(dateField.value) {
			findings = append(findings, HostmasterFinding{
				Severity: HostmasterSeverityBlocking,
				File:     relSlash,
				Line:     dateField.line,
				Rule:     "invalid-date",
				Message:  fmt.Sprintf("invalid frontmatter date %q (expected YYYY-MM-DD or RFC3339)", dateField.value),
			})
		}
	}

	draftField := fields["draft"]
	if draftField.set && strings.EqualFold(strings.TrimSpace(draftField.value), "true") {
		findings = append(findings, HostmasterFinding{
			Severity: HostmasterSeverityAdvisory,
			File:     relSlash,
			Line:     draftField.line,
			Rule:     "draft-post",
			Message:  "article is marked draft: true",
		})
	}

	return closeIdx + 1, findings
}

func parseFrontmatterFields(fmLines []string, isYAML bool) map[string]frontmatterField {
	fields := make(map[string]frontmatterField)
	delim := ":"
	if !isYAML {
		delim = "="
	}
	for i, rawLine := range fmLines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Ignore indented nested YAML keys.
		if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
			continue
		}
		idx := strings.Index(trimmed, delim)
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		val := strings.TrimSpace(trimmed[idx+1:])
		val = stripInlineCommentAndQuotes(val)
		fields[key] = frontmatterField{
			value: val,
			line:  i + 2, // 1-indexed, +1 for opening delimiter line
			set:   true,
		}
	}
	return fields
}

func stripInlineCommentAndQuotes(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	if idx := strings.Index(val, " #"); idx >= 0 {
		val = strings.TrimSpace(val[:idx])
	}
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	return val
}

func isValidHostmasterDate(raw string) bool {
	s := strings.TrimSpace(raw)
	for _, layout := range hostmasterDateLayouts {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

func validateHostmasterBody(absWorkdir, canonWorkdir, filePath, relSlash string, lines []string, bodyStart int) []HostmasterFinding {
	var findings []HostmasterFinding
	inFence := false
	fenceChar := byte(0)
	h1Count := 0
	fileDir := filepath.Dir(filePath)

	for i := bodyStart; i < len(lines); i++ {
		lineNum := i + 1
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if len(trimmed) >= 3 && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
				continue
			}
			if ch == fenceChar {
				inFence = false
				fenceChar = 0
				continue
			}
		}
		if inFence {
			continue
		}

		if level, headingText, ok := parseATXHeading(trimmed); ok {
			if strings.TrimSpace(headingText) == "" {
				findings = append(findings, HostmasterFinding{
					Severity: HostmasterSeverityBlocking,
					File:     relSlash,
					Line:     lineNum,
					Rule:     "empty-heading",
					Message:  "heading has no text",
				})
			} else if level == 1 {
				h1Count++
				if h1Count > 1 {
					findings = append(findings, HostmasterFinding{
						Severity: HostmasterSeverityBlocking,
						File:     relSlash,
						Line:     lineNum,
						Rule:     "multiple-h1",
						Message:  "multiple H1 headings in a single document",
					})
				}
			}
		}

		cleaned := inlineCodeSpanRe.ReplaceAllString(line, "")
		matches := mdLinkTargetRe.FindAllStringSubmatch(cleaned, -1)
		for _, m := range matches {
			if len(m) < 2 {
				continue
			}
			if f, bad := checkRelativeMarkdownLink(absWorkdir, canonWorkdir, fileDir, relSlash, lineNum, m[1]); bad {
				findings = append(findings, f)
			}
		}
	}

	return findings
}

func parseATXHeading(trimmed string) (int, string, bool) {
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && level < 7 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, "", false
	}
	rest := trimmed[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "", false
	}
	text := strings.TrimSpace(rest)
	text = strings.TrimRight(text, "#")
	text = strings.TrimSpace(text)
	return level, text, true
}

func checkRelativeMarkdownLink(absWorkdir, canonWorkdir, fileDir, relSlash string, lineNum int, rawTarget string) (HostmasterFinding, bool) {
	target := sanitiseLinkTarget(rawTarget)
	if target == "" || strings.HasPrefix(target, "#") {
		return HostmasterFinding{}, false
	}
	lower := strings.ToLower(target)
	for _, scheme := range []string{"http://", "https://", "mailto:", "tel:", "data:"} {
		if strings.HasPrefix(lower, scheme) {
			return HostmasterFinding{}, false
		}
	}
	if idx := strings.Index(target, "#"); idx >= 0 {
		target = target[:idx]
	}
	if idx := strings.Index(target, "?"); idx >= 0 {
		target = target[:idx]
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return HostmasterFinding{}, false
	}

	var candidate string
	if strings.HasPrefix(target, "/") {
		candidate = filepath.Join(absWorkdir, filepath.FromSlash(strings.TrimPrefix(target, "/")))
	} else {
		candidate = filepath.Join(fileDir, filepath.FromSlash(target))
	}
	candidate = filepath.Clean(candidate)

	if !pathWithinRoot(candidate, absWorkdir) {
		return HostmasterFinding{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     lineNum,
			Rule:     "link-escapes-repo",
			Message:  fmt.Sprintf("relative link %q escapes repository root", target),
		}, true
	}

	if _, err := os.Stat(candidate); err != nil {
		return HostmasterFinding{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     lineNum,
			Rule:     "broken-link",
			Message:  fmt.Sprintf("relative link target %q does not exist", target),
		}, true
	}

	canonTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil || !pathWithinRoot(canonTarget, canonWorkdir) {
		return HostmasterFinding{
			Severity: HostmasterSeverityBlocking,
			File:     relSlash,
			Line:     lineNum,
			Rule:     "link-escapes-repo",
			Message:  fmt.Sprintf("relative link %q escapes repository root via symlink", target),
		}, true
	}

	return HostmasterFinding{}, false
}

func sanitiseLinkTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "<") {
		if end := strings.Index(s, ">"); end > 1 {
			return strings.TrimSpace(s[1:end])
		}
	}
	if idx := strings.IndexAny(s, " \t"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}
