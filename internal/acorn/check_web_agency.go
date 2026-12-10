package acorn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxWebAgencyFileBytes is the maximum permitted size of a single HTML file
	// checked by CheckWebAgency (2 MiB).
	MaxWebAgencyFileBytes = 2 * 1024 * 1024

	// WebAgencySeverityBlocking marks a finding that fails the Layer-1 check.
	WebAgencySeverityBlocking = "BLOCKING"
	// WebAgencySeverityAdvisory marks an informational finding that does not fail the check.
	WebAgencySeverityAdvisory = "ADVISORY"

	lighthouseTimeout = 60 * time.Second
)

// WebAgencyCheckOptions configures CheckWebAgency execution and test injection.
type WebAgencyCheckOptions struct {
	PreviewURL string
	LookPath   func(string) (string, error)
	CmdRunner  func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// WebAgencyFinding represents a single deterministic web-agency check finding.
type WebAgencyFinding struct {
	Severity string `json:"severity"` // "BLOCKING" | "ADVISORY"
	File     string `json:"file"`
	Line     int    `json:"line"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
}

// LighthouseScores holds normalised 0-100 Lighthouse category scores.
type LighthouseScores struct {
	Performance   float64 `json:"performance"`
	Accessibility float64 `json:"accessibility"`
	BestPractices float64 `json:"best_practices"`
	SEO           float64 `json:"seo"`
}

// WebAgencyCheckReport summarises the outcome of CheckWebAgency.
type WebAgencyCheckReport struct {
	Passed            bool               `json:"passed"`
	FilesChecked      int                `json:"files_checked"`
	Findings          []WebAgencyFinding `json:"findings,omitempty"`
	LighthouseSkipped bool               `json:"lighthouse_skipped,omitempty"`
	SkipReason        string             `json:"skip_reason,omitempty"`
	LighthouseScores  *LighthouseScores  `json:"lighthouse_scores,omitempty"`
}

// CheckWebAgency runs deterministic static HTML/a11y/CWV/link checks across
// .html/.htm files under workdir, plus an optional loopback-only Lighthouse audit.
func CheckWebAgency(workdir string, opts WebAgencyCheckOptions) (WebAgencyCheckReport, error) {
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absWorkdir, err := filepath.Abs(trimmed)
	if err != nil {
		return WebAgencyCheckReport{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	canonWorkdir, err := filepath.EvalSymlinks(absWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WebAgencyCheckReport{Passed: true}, nil
		}
		return WebAgencyCheckReport{}, fmt.Errorf("canonicalise workdir %q: %w", absWorkdir, err)
	}

	report := WebAgencyCheckReport{Passed: true}

	walkErr := filepath.WalkDir(absWorkdir, func(path string, d fs.DirEntry, err error) error {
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
			name := d.Name()
			if path != absWorkdir && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".html" && ext != ".htm" {
			return nil
		}

		report.FilesChecked++
		rel, relErr := filepath.Rel(absWorkdir, path)
		if relErr != nil {
			rel = path
		}
		relSlash := filepath.ToSlash(rel)

		findings, checkErr := checkWebAgencyHTMLFile(absWorkdir, canonWorkdir, path, relSlash)
		if checkErr != nil {
			return checkErr
		}
		report.Findings = append(report.Findings, findings...)
		return nil
	})
	if walkErr != nil {
		return WebAgencyCheckReport{}, walkErr
	}

	if strings.TrimSpace(opts.PreviewURL) != "" {
		lhFindings, scores, skipped, skipReason, lhErr := runLoopbackLighthouse(opts)
		if lhErr != nil {
			return WebAgencyCheckReport{}, lhErr
		}
		report.LighthouseSkipped = skipped
		report.SkipReason = skipReason
		report.LighthouseScores = scores
		report.Findings = append(report.Findings, lhFindings...)
	}

	sort.Slice(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		return a.Rule < b.Rule
	})

	for _, f := range report.Findings {
		if f.Severity == WebAgencySeverityBlocking {
			report.Passed = false
			break
		}
	}

	return report, nil
}

func checkWebAgencyHTMLFile(absWorkdir, canonWorkdir, path, relSlash string) ([]WebAgencyFinding, error) {
	raw, err := readWebAgencyBounded(path, MaxWebAgencyFileBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relSlash, err)
	}
	if !utf8.Valid(raw) {
		return []WebAgencyFinding{{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "utf8",
			Message:  "HTML file is not valid UTF-8",
		}}, nil
	}

	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	stripped := stripHTMLCommentsPreservingLines(content)
	tokens := scanHTMLTokens(stripped)

	var findings []WebAgencyFinding
	var (
		hasHTMLLang     bool
		hasViewportMeta bool
		hasBody         bool
		hasMain         bool
		hasNonEmptyTit  bool
		h1Count         int
		prevHeadingLvl  int
	)

	fileDir := filepath.Dir(path)

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.isEnd {
			continue
		}

		switch tok.name {
		case "html":
			if lang, ok := tok.attr("lang"); ok && strings.TrimSpace(lang) != "" {
				hasHTMLLang = true
			}
		case "meta":
			if nameVal, ok := tok.attr("name"); ok && strings.EqualFold(strings.TrimSpace(nameVal), "viewport") {
				if contentVal, ok := tok.attr("content"); ok && strings.TrimSpace(contentVal) != "" {
					hasViewportMeta = true
				}
			}
		case "title":
			inner := collectInnerText(tokens, i, "title")
			if strings.TrimSpace(inner) != "" {
				hasNonEmptyTit = true
			}
		case "body":
			hasBody = true
		case "main":
			hasMain = true
		case "img":
			if _, ok := tok.attr("alt"); !ok {
				findings = append(findings, WebAgencyFinding{
					Severity: WebAgencySeverityBlocking,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "img-alt",
					Message:  "<img> element is missing an alt attribute",
				})
			}
			_, hasW := tok.attr("width")
			_, hasH := tok.attr("height")
			if !hasW || !hasH {
				findings = append(findings, WebAgencyFinding{
					Severity: WebAgencySeverityAdvisory,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "img-dimensions",
					Message:  "<img> missing explicit width and height attributes (CLS risk)",
				})
			}
		case "h1", "h2", "h3", "h4", "h5", "h6":
			lvl := int(tok.name[1] - '0')
			if lvl == 1 {
				h1Count++
				if h1Count > 1 {
					findings = append(findings, WebAgencyFinding{
						Severity: WebAgencySeverityBlocking,
						File:     relSlash,
						Line:     tok.line,
						Rule:     "heading-multiple-h1",
						Message:  "multiple <h1> elements found; use a single primary <h1> per page",
					})
				}
			}
			if prevHeadingLvl > 0 && lvl > prevHeadingLvl+1 {
				findings = append(findings, WebAgencyFinding{
					Severity: WebAgencySeverityBlocking,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "heading-order",
					Message:  fmt.Sprintf("heading level skipped from <h%d> to <h%d>", prevHeadingLvl, lvl),
				})
			}
			prevHeadingLvl = lvl
		case "button":
			if !hasAccessibleLabel(tokens, i, "button") {
				findings = append(findings, WebAgencyFinding{
					Severity: WebAgencySeverityAdvisory,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "interactive-label",
					Message:  "<button> lacks visible text, aria-label, or title",
				})
			}
		case "a":
			if _, hasHref := tok.attr("href"); hasHref && !hasAccessibleLabel(tokens, i, "a") {
				findings = append(findings, WebAgencyFinding{
					Severity: WebAgencySeverityAdvisory,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "interactive-label",
					Message:  "<a href> lacks visible text, aria-label, or title",
				})
			}
		}

		for _, attrName := range []string{"href", "src"} {
			if rawTarget, ok := tok.attr(attrName); ok {
				if f, broken := checkRelativeWebAsset(absWorkdir, canonWorkdir, fileDir, relSlash, tok.line, attrName, rawTarget); broken {
					findings = append(findings, f)
				}
			}
		}
	}

	if !hasHTMLLang {
		findings = append(findings, WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "html-lang",
			Message:  "missing <html lang=\"...\"> attribute",
		})
	}
	if !hasNonEmptyTit {
		findings = append(findings, WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "title",
			Message:  "missing or empty <title> element",
		})
	}
	if !hasViewportMeta {
		findings = append(findings, WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "viewport-meta",
			Message:  "missing <meta name=\"viewport\" content=\"...\"> element",
		})
	}
	if hasBody && !hasMain {
		findings = append(findings, WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "main-landmark",
			Message:  "full HTML document with <body> is missing a <main> semantic landmark",
		})
	}

	return findings, nil
}

func checkRelativeWebAsset(absWorkdir, canonWorkdir, fileDir, relSlash string, lineNum int, attrName, rawTarget string) (WebAgencyFinding, bool) {
	target := strings.TrimSpace(rawTarget)
	if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "//") {
		return WebAgencyFinding{}, false
	}
	lower := strings.ToLower(target)
	for _, prefix := range []string{"http://", "https://", "mailto:", "tel:", "data:", "blob:", "javascript:"} {
		if strings.HasPrefix(lower, prefix) {
			return WebAgencyFinding{}, false
		}
	}

	if idx := strings.IndexAny(target, "?#"); idx != -1 {
		target = target[:idx]
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return WebAgencyFinding{}, false
	}

	var candidate string
	if strings.HasPrefix(target, "/") {
		candidate = filepath.Join(absWorkdir, filepath.FromSlash(strings.TrimPrefix(target, "/")))
	} else {
		candidate = filepath.Join(fileDir, filepath.FromSlash(target))
	}
	clean := filepath.Clean(candidate)

	if _, err := os.Lstat(clean); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WebAgencyFinding{
				Severity: WebAgencySeverityBlocking,
				File:     relSlash,
				Line:     lineNum,
				Rule:     "broken-link",
				Message:  fmt.Sprintf("broken relative %s target %q", attrName, rawTarget),
			}, true
		}
		return WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     lineNum,
			Rule:     "broken-link",
			Message:  fmt.Sprintf("unreadable %s target %q: %v", attrName, rawTarget, err),
		}, true
	}

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || !pathWithinRoot(resolved, canonWorkdir) {
		return WebAgencyFinding{
			Severity: WebAgencySeverityBlocking,
			File:     relSlash,
			Line:     lineNum,
			Rule:     "link-escape",
			Message:  fmt.Sprintf("%s target %q escapes repository root via symlink", attrName, rawTarget),
		}, true
	}
	return WebAgencyFinding{}, false
}

func runLoopbackLighthouse(opts WebAgencyCheckOptions) ([]WebAgencyFinding, *LighthouseScores, bool, string, error) {
	trimmedURL := strings.TrimSpace(opts.PreviewURL)
	parsed, err := url.Parse(trimmedURL)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("invalid preview URL %q: %w", opts.PreviewURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, nil, false, "", fmt.Errorf("preview URL %q must use http or https scheme", opts.PreviewURL)
	}
	if !isLoopbackHost(parsed.Hostname()) {
		return nil, nil, false, "", fmt.Errorf("preview URL %q must target a loopback host (127.0.0.1, ::1, or localhost)", opts.PreviewURL)
	}

	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	lhBin, lookErr := lookPath("lighthouse")
	if lookErr != nil || strings.TrimSpace(lhBin) == "" {
		return nil, nil, true, "lighthouse not installed locally", nil
	}

	runner := opts.CmdRunner
	if runner == nil {
		runner = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), lighthouseTimeout)
	defer cancel()

	out, runErr := runner(ctx, lhBin,
		trimmedURL,
		"--output=json",
		"--output-path=stdout",
		"--quiet",
		"--only-categories=performance,accessibility,best-practices,seo",
		"--chrome-flags=--headless --no-sandbox",
	)
	if runErr != nil {
		return nil, nil, false, "", fmt.Errorf("lighthouse audit failed: %w", runErr)
	}

	var payload struct {
		Categories map[string]struct {
			Score *float64 `json:"score"`
		} `json:"categories"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		return nil, nil, false, "", fmt.Errorf("parse lighthouse JSON output: %w", err)
	}

	scoreOf := func(key string) float64 {
		cat, ok := payload.Categories[key]
		if !ok || cat.Score == nil {
			return 0
		}
		return *cat.Score * 100
	}

	scores := &LighthouseScores{
		Performance:   scoreOf("performance"),
		Accessibility: scoreOf("accessibility"),
		BestPractices: scoreOf("best-practices"),
		SEO:           scoreOf("seo"),
	}

	var findings []WebAgencyFinding
	checks := []struct {
		name  string
		score float64
	}{
		{"performance", scores.Performance},
		{"accessibility", scores.Accessibility},
		{"best-practices", scores.BestPractices},
		{"seo", scores.SEO},
	}
	for _, c := range checks {
		if c.score < 100 {
			findings = append(findings, WebAgencyFinding{
				Severity: WebAgencySeverityBlocking,
				File:     trimmedURL,
				Line:     1,
				Rule:     "lighthouse-" + c.name,
				Message:  fmt.Sprintf("Lighthouse %s score is %s/100 (target 100/100)", c.name, strconv.FormatFloat(c.score, 'f', -1, 64)),
			})
		}
	}

	return findings, scores, false, "", nil
}

type htmlAttr struct {
	name  string
	value string
}

type htmlToken struct {
	name      string
	isEnd     bool
	selfClose bool
	line      int
	attrs     []htmlAttr
	textAfter string
}

func (t htmlToken) attr(key string) (string, bool) {
	for _, a := range t.attrs {
		if strings.EqualFold(a.name, key) {
			return a.value, true
		}
	}
	return "", false
}

// scanHTMLTokens performs a lightweight pure-Go HTML tag and text scan with
// 1-based line tracking while skipping <script> and <style> element bodies.
func scanHTMLTokens(src string) []htmlToken {
	var tokens []htmlToken
	line := 1
	i := 0
	n := len(src)

	var inRawElem string

	for i < n {
		if inRawElem != "" {
			closeTag := "</" + inRawElem
			idx := indexCaseInsensitive(src[i:], closeTag)
			if idx == -1 {
				break
			}
			line += strings.Count(src[i:i+idx], "\n")
			i += idx
			inRawElem = ""
			continue
		}

		lt := strings.IndexByte(src[i:], '<')
		if lt == -1 {
			if len(tokens) > 0 {
				tokens[len(tokens)-1].textAfter += src[i:]
			}
			break
		}
		if lt > 0 {
			chunk := src[i : i+lt]
			if len(tokens) > 0 {
				tokens[len(tokens)-1].textAfter += chunk
			}
			line += strings.Count(chunk, "\n")
			i += lt
		}

		// Not a tag start (e.g. "<!DOCTYPE", "<?", or stray '<').
		if i+1 >= n {
			break
		}
		next := src[i+1]
		if next == '!' || next == '?' {
			gt := strings.IndexByte(src[i:], '>')
			if gt == -1 {
				break
			}
			line += strings.Count(src[i:i+gt+1], "\n")
			i += gt + 1
			continue
		}

		tagLine := line
		endIdx := findTagEnd(src, i+1)
		if endIdx == -1 {
			break
		}
		rawTag := src[i+1 : endIdx]
		line += strings.Count(src[i:endIdx+1], "\n")
		i = endIdx + 1

		tok, ok := parseTagContent(rawTag, tagLine)
		if !ok {
			continue
		}
		tokens = append(tokens, tok)
		if !tok.isEnd && !tok.selfClose && (tok.name == "script" || tok.name == "style") {
			inRawElem = tok.name
		}
	}

	return tokens
}

func findTagEnd(src string, start int) int {
	var quote byte
	for i := start; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func parseTagContent(raw string, line int) (htmlToken, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return htmlToken{}, false
	}
	isEnd := false
	if strings.HasPrefix(s, "/") {
		isEnd = true
		s = strings.TrimSpace(s[1:])
	}
	selfClose := false
	if !isEnd && strings.HasSuffix(s, "/") {
		selfClose = true
		s = strings.TrimSpace(s[:len(s)-1])
	}
	if s == "" {
		return htmlToken{}, false
	}

	nameEnd := 0
	for nameEnd < len(s) && !isHTMLSpace(s[nameEnd]) {
		nameEnd++
	}
	name := strings.ToLower(s[:nameEnd])
	if name == "" || !isASCIILetter(name[0]) {
		return htmlToken{}, false
	}

	tok := htmlToken{
		name:      name,
		isEnd:     isEnd,
		selfClose: selfClose,
		line:      line,
	}
	if !isEnd && nameEnd < len(s) {
		tok.attrs = parseHTMLAttrs(s[nameEnd:])
	}
	return tok, true
}

func parseHTMLAttrs(s string) []htmlAttr {
	var attrs []htmlAttr
	i := 0
	n := len(s)
	for i < n {
		for i < n && isHTMLSpace(s[i]) {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && !isHTMLSpace(s[i]) && s[i] != '=' {
			i++
		}
		name := s[nameStart:i]
		for i < n && isHTMLSpace(s[i]) {
			i++
		}
		val := ""
		if i < n && s[i] == '=' {
			i++
			for i < n && isHTMLSpace(s[i]) {
				i++
			}
			if i < n && (s[i] == '"' || s[i] == '\'') {
				q := s[i]
				i++
				valStart := i
				for i < n && s[i] != q {
					i++
				}
				val = s[valStart:i]
				if i < n && s[i] == q {
					i++
				}
			} else {
				valStart := i
				for i < n && !isHTMLSpace(s[i]) {
					i++
				}
				val = s[valStart:i]
			}
		}
		if name != "" {
			attrs = append(attrs, htmlAttr{name: name, value: val})
		}
	}
	return attrs
}

func collectInnerText(tokens []htmlToken, startIdx int, tagName string) string {
	var b strings.Builder
	b.WriteString(tokens[startIdx].textAfter)
	for i := startIdx + 1; i < len(tokens); i++ {
		if tokens[i].isEnd && tokens[i].name == tagName {
			break
		}
		if !tokens[i].isEnd && tokens[i].name == "img" {
			if alt, ok := tokens[i].attr("alt"); ok && strings.TrimSpace(alt) != "" {
				b.WriteString(" ")
				b.WriteString(alt)
			}
		}
		b.WriteString(tokens[i].textAfter)
	}
	return b.String()
}

func hasAccessibleLabel(tokens []htmlToken, idx int, tagName string) bool {
	tok := tokens[idx]
	for _, key := range []string{"aria-label", "aria-labelledby", "title"} {
		if v, ok := tok.attr(key); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return strings.TrimSpace(collectInnerText(tokens, idx, tagName)) != ""
}

func indexCaseInsensitive(haystack, needle string) int {
	if len(needle) == 0 {
		return 0
	}
	if len(needle) > len(haystack) {
		return -1
	}
	lowerNeedle := strings.ToLower(needle)
	for i := 0; i <= len(haystack)-len(needle); i++ {
		if strings.EqualFold(haystack[i:i+len(needle)], lowerNeedle) {
			return i
		}
	}
	return -1
}

func readWebAgencyBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds max size (%d > %d bytes)", info.Size(), maxBytes)
	}
	data, err := readBoundedReader(f, int(maxBytes))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
