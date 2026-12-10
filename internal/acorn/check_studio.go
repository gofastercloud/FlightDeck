package acorn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// MaxSlideBullets is the maximum permitted bullet items on a single studio slide.
	MaxSlideBullets = 5
	// MaxSlideWords is the maximum permitted visible words on a single studio slide.
	MaxSlideWords = 45
)

const overflowProbeTimeout = 15 * time.Second

var (
	orderedListPrefixRe = regexp.MustCompile(`^[0-9]+[.)][ \t]+`)
	markdownLinkRe      = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
)

// CheckStudioDensity walks <workdir>/slides for Markdown files and enforces the
// deterministic studio slide density budget (MaxSlideBullets and MaxSlideWords).
// It returns (nil, nil) when slides/ does not exist or has zero violations.
func CheckStudioDensity(workdir string) ([]string, error) {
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

	slidesDir := filepath.Join(absWorkdir, "slides")
	info, err := os.Lstat(slidesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat slides dir %q: %w", slidesDir, err)
	}
	canonSlides, err := filepath.EvalSymlinks(slidesDir)
	if err != nil {
		return nil, fmt.Errorf("canonicalise slides dir %q: %w", slidesDir, err)
	}
	if !pathWithinRoot(canonSlides, canonWorkdir) {
		return nil, fmt.Errorf("slides dir %q escapes workdir %q via symlink", slidesDir, absWorkdir)
	}
	if !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		return nil, fmt.Errorf("slides path %q is not a directory", slidesDir)
	}

	var diagnostics []string
	walkErr := filepath.WalkDir(slidesDir, func(path string, d fs.DirEntry, err error) error {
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
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("read slide file %q: %w", path, readErr)
		}
		rel, relErr := filepath.Rel(absWorkdir, path)
		if relErr != nil {
			rel = path
		}
		relSlash := filepath.ToSlash(rel)
		diagnostics = append(diagnostics, checkSlideFileDensity(relSlash, string(raw))...)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	sort.Strings(diagnostics)
	return diagnostics, nil
}

// CheckStudioOverflow runs a headless Chromium DOM dump against a loopback
// previewURL (e.g. BSQ_PORT_HTTP) to detect empty renders or overflow markers.
// It gracefully skips and returns (nil, nil) when previewURL is empty or no
// Chromium binary is available.
func CheckStudioOverflow(workdir, previewURL string, lookPath func(string) (string, error)) ([]string, error) {
	trimmedURL := strings.TrimSpace(previewURL)
	if trimmedURL == "" {
		return nil, nil
	}

	parsed, err := url.Parse(trimmedURL)
	if err != nil {
		return nil, fmt.Errorf("invalid preview URL %q: %w", previewURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("preview URL %q must use http or https scheme", previewURL)
	}
	if !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("preview URL %q must target a loopback host", previewURL)
	}

	if lookPath == nil {
		lookPath = exec.LookPath
	}
	browserBin := ""
	for _, candidate := range []string{"chromium", "google-chrome", "chrome"} {
		if found, lookErr := lookPath(candidate); lookErr == nil && strings.TrimSpace(found) != "" {
			browserBin = found
			break
		}
	}
	if browserBin == "" {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), overflowProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, browserBin, "--headless", "--disable-gpu", "--dump-dom", trimmedURL)
	if strings.TrimSpace(workdir) != "" {
		cmd.Dir = workdir
	}
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		return nil, fmt.Errorf("headless browser overflow probe failed: %w", runErr)
	}

	trimmedOut := bytes.TrimSpace(out)
	if len(trimmedOut) == 0 {
		return []string{"slides:1:1: advisory: headless preview produced empty DOM"}, nil
	}

	lowerOut := strings.ToLower(string(trimmedOut))
	if strings.Contains(lowerOut, `data-overflow="true"`) ||
		strings.Contains(lowerOut, `data-overflow='true'`) ||
		strings.Contains(lowerOut, "studio-overflow") {
		return []string{"slides:1:1: advisory: slide preview reported overflow markers"}, nil
	}

	return nil, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type slideChunk struct {
	index     int
	startLine int
	lines     []string
}

func checkSlideFileDensity(relFile, content string) []string {
	normalised := strings.ReplaceAll(content, "\r\n", "\n")
	normalised = stripHTMLCommentsPreservingLines(normalised)
	lines := strings.Split(normalised, "\n")

	startIdx := skipLeadingFrontmatter(lines)
	slides := splitSlides(lines, startIdx)

	var diags []string
	for _, s := range slides {
		bullets, words := measureSlide(s.lines)
		if bullets > MaxSlideBullets {
			diags = append(diags, fmt.Sprintf(
				"%s:%d:1: blocking: slide %d has %d bullets (max %d)",
				relFile, s.startLine, s.index, bullets, MaxSlideBullets,
			))
		}
		if words > MaxSlideWords {
			diags = append(diags, fmt.Sprintf(
				"%s:%d:1: blocking: slide %d has %d words (max %d)",
				relFile, s.startLine, s.index, words, MaxSlideWords,
			))
		}
	}
	return diags
}

// stripHTMLCommentsPreservingLines removes <!-- ... --> blocks outside fenced
// code blocks while preserving newline characters so 1-based line numbers stay exact.
func stripHTMLCommentsPreservingLines(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, len(lines))

	var fenceChar byte
	var fenceLen int
	inComment := false

	for i, line := range lines {
		if fc, fl, ok := parseFenceOpen(line); fenceChar == 0 && ok && !inComment {
			fenceChar = fc
			fenceLen = fl
			out[i] = line
			continue
		} else if fenceChar != 0 {
			if isFenceClose(line, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			out[i] = line
			continue
		}

		var b strings.Builder
		rest := line
		for len(rest) > 0 {
			if inComment {
				end := strings.Index(rest, "-->")
				if end == -1 {
					rest = ""
				} else {
					inComment = false
					rest = rest[end+3:]
				}
				continue
			}
			start := strings.Index(rest, "<!--")
			if start == -1 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:start])
			inComment = true
			rest = rest[start+4:]
		}
		out[i] = b.String()
	}

	return strings.Join(out, "\n")
}

func skipLeadingFrontmatter(lines []string) int {
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "---" || trimmed == "..." {
			return i + 1
		}
	}
	return 0
}

func splitSlides(lines []string, startIdx int) []slideChunk {
	var slides []slideChunk
	var current []string
	currentStart := -1
	slideNum := 1

	var fenceChar byte
	var fenceLen int

	flush := func(fallbackLine int) {
		if currentStart == -1 {
			currentStart = fallbackLine
		}
		if len(current) > 0 {
			slides = append(slides, slideChunk{
				index:     slideNum,
				startLine: currentStart,
				lines:     current,
			})
			slideNum++
		}
		current = nil
		currentStart = -1
	}

	for i := startIdx; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if fenceChar == 0 {
			if fc, fl, ok := parseFenceOpen(line); ok {
				fenceChar = fc
				fenceLen = fl
				if currentStart == -1 {
					currentStart = i + 1
				}
				current = append(current, line)
				continue
			}
			if trimmed == "---" {
				flush(i + 1)
				continue
			}
		} else {
			if isFenceClose(line, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
		}

		if currentStart == -1 && trimmed != "" {
			currentStart = i + 1
		}
		if currentStart != -1 || trimmed != "" {
			current = append(current, line)
		}
	}
	flush(startIdx + 1)
	return slides
}

func measureSlide(lines []string) (bullets, words int) {
	var fenceChar byte
	var fenceLen int

	for _, line := range lines {
		if fenceChar == 0 {
			if fc, fl, ok := parseFenceOpen(line); ok {
				fenceChar = fc
				fenceLen = fl
				continue
			}
		} else {
			if isFenceClose(line, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		if isBullet, body := stripBulletPrefix(trimmed); isBullet {
			bullets++
			trimmed = body
		}

		cleaned := cleanInlineMarkdown(trimmed)
		words += len(strings.Fields(cleaned))
	}
	return bullets, words
}

func stripBulletPrefix(trimmed string) (bool, string) {
	for _, prefix := range []string{"- ", "* ", "+ ", "-\t", "*\t", "+\t"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true, strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	if loc := orderedListPrefixRe.FindStringIndex(trimmed); loc != nil {
		return true, strings.TrimSpace(trimmed[loc[1]:])
	}
	return false, trimmed
}

func cleanInlineMarkdown(s string) string {
	s = markdownLinkRe.ReplaceAllString(s, "$1")
	s = strings.TrimLeft(s, "#> ")
	replacer := strings.NewReplacer(
		"#", " ",
		"*", " ",
		"_", " ",
		"`", " ",
		"~", " ",
	)
	return replacer.Replace(s)
}

func parseFenceOpen(line string) (byte, int, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, false
	}
	return ch, count, true
}

func isFenceClose(line string, fenceChar byte, fenceLen int) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < fenceLen {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != fenceChar {
			return false
		}
	}
	return true
}
