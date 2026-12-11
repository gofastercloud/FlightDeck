package sitegen

import (
	"fmt"
	"html"
	"path"
	"regexp"
	"strings"
	"unicode"
)

const githubBlobBase = "https://github.com/gofastercloud/bordersquirrel/blob/main/"

var (
	inlineLinkRe  = regexp.MustCompile(`(!?)\[([^\]]*)\]\(([^)\s]+)(?:\s+"([^"]*)")?\)`)
	inlineCodeRe  = regexp.MustCompile("`([^`]+)`")
	boldAsterRe   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	boldUnderRe   = regexp.MustCompile(`__([^_]+)__`)
	italicAsterRe = regexp.MustCompile(`\*([^*]+)\*`)
	italicUnderRe = regexp.MustCompile(`(?:^|[^a-zA-Z0-9])_([^_]+)_`)
	strikeRe      = regexp.MustCompile(`~~([^~]+)~~`)
	htmlTagRe     = regexp.MustCompile(`<[^>]+>`)
)

// RenderResult holds the HTML output and extracted metadata from rendering Markdown.
type RenderResult struct {
	Title       string
	Description string
	Frontmatter Frontmatter
	BodyHTML    string
	Headings    []Heading
	PlainText   string
}

// LinkResolver maps a Markdown link target to a site URL.
type LinkResolver func(sourceRel, target string) (resolved string, external bool)

// ParseFrontmatter extracts optional YAML frontmatter from the start of a Markdown document.
func ParseFrontmatter(src string) (Frontmatter, string) {
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return Frontmatter{}, norm
	}
	rest := norm[4:]
	endIdx := strings.Index(rest, "\n---\n")
	endLen := 5
	if endIdx == -1 {
		if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
			endLen = 4
		} else {
			return Frontmatter{}, norm
		}
	}

	rawFM := rest[:endIdx]
	body := strings.TrimLeft(rest[endIdx+endLen:], "\n")

	var fm Frontmatter
	var currentListKey string
	for _, line := range strings.Split(rawFM, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && currentListKey != "" {
			val := cleanYAMLValue(strings.TrimPrefix(trimmed, "- "))
			switch currentListKey {
			case "owners":
				fm.Owners = append(fm.Owners, val)
			case "tags":
				fm.Tags = append(fm.Tags, val)
			case "links":
				fm.Links = append(fm.Links, val)
			}
			continue
		}
		colon := strings.Index(trimmed, ":")
		if colon <= 0 {
			currentListKey = ""
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		if val == "" {
			currentListKey = key
			continue
		}
		currentListKey = ""
		cleaned := cleanYAMLValue(val)
		switch key {
		case "id":
			fm.ID = cleaned
		case "title":
			fm.Title = cleaned
		case "status":
			fm.Status = cleaned
		case "date":
			fm.Date = cleaned
		case "risk_level":
			fm.RiskLevel = cleaned
		case "confidence":
			fm.Confidence = cleaned
		case "source":
			fm.Source = cleaned
		case "owners":
			fm.Owners = parseInlineYAMLList(cleaned)
		case "tags":
			fm.Tags = parseInlineYAMLList(cleaned)
		case "links":
			fm.Links = parseInlineYAMLList(cleaned)
		}
	}
	return fm, body
}

func cleanYAMLValue(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func parseInlineYAMLList(s string) []string {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return nil
		}
		parts := strings.Split(inner, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if c := cleanYAMLValue(p); c != "" {
				out = append(out, c)
			}
		}
		return out
	}
	if s == "" {
		return nil
	}
	return []string{s}
}

// Slugify produces a deterministic URL-safe heading anchor ID.
func Slugify(text string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			prevDash = false
		case r == ' ' || r == '-' || r == '_' || r == '/':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "section"
	}
	return res
}

// DefaultLinkResolver rewrites relative .md links to /docs/... URLs and
// non-doc repo files to GitHub blob URLs.
func DefaultLinkResolver(docSet map[string]string) LinkResolver {
	return func(sourceRel, target string) (string, bool) {
		trimmed := strings.TrimSpace(target)
		if trimmed == "" {
			return "#", false
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:") || strings.HasPrefix(lower, "data:") {
			return "#", false
		}
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "tel:") {
			return trimmed, true
		}
		if strings.HasPrefix(trimmed, "#") {
			return "#" + Slugify(strings.TrimPrefix(trimmed, "#")), false
		}

		pathPart := trimmed
		frag := ""
		if idx := strings.IndexByte(trimmed, '#'); idx >= 0 {
			pathPart = trimmed[:idx]
			frag = "#" + Slugify(trimmed[idx+1:])
		}
		if pathPart == "" {
			return frag, false
		}

		// Handle repo-root relative media links from README.md
		if strings.HasPrefix(pathPart, "site/media/") {
			return "/" + strings.TrimPrefix(pathPart, "site/") + frag, false
		}

		baseDir := path.Dir(sourceRel)
		if baseDir == "." {
			baseDir = ""
		}
		var repoRel string
		if strings.HasPrefix(pathPart, "/") {
			repoRel = path.Clean(strings.TrimPrefix(pathPart, "/"))
		} else {
			repoRel = path.Clean(path.Join(baseDir, pathPart))
		}
		if strings.HasPrefix(repoRel, "..") {
			return githubBlobBase + strings.TrimPrefix(pathPart, "./") + frag, true
		}

		if docURL, ok := docSet[repoRel]; ok {
			return docURL + frag, false
		}
		if strings.HasPrefix(repoRel, "site/media/") {
			return "/" + strings.TrimPrefix(repoRel, "site/") + frag, false
		}
		// Fallback to GitHub blob for repo files outside docs/ (e.g. LICENSE, AGENTS.md, internal/...)
		return githubBlobBase + repoRel + frag, true
	}
}

// RenderMarkdown converts Markdown source into HTML, extracting headings, title,
// frontmatter, and plain-text excerpt.
func RenderMarkdown(src, sourceRel, fallbackTitle string, resolver LinkResolver) RenderResult {
	fm, body := ParseFrontmatter(src)
	lines := strings.Split(body, "\n")

	var out strings.Builder
	var plain strings.Builder
	var headings []Heading
	usedSlugs := make(map[string]int)
	seenH1 := false
	lastHeadingLevel := 1
	pageTitle := fm.Title
	var firstPara string

	nextSlug := func(text string) string {
		base := Slugify(text)
		count := usedSlugs[base]
		usedSlugs[base] = count + 1
		if count == 0 {
			return base
		}
		return fmt.Sprintf("%s-%d", base, count+1)
	}

	i := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if trimmed == "" {
			i++
			continue
		}

		// Fenced code block
		if fence, lang, ok := parseFenceStart(trimmed); ok {
			i++
			var codeLines []string
			for i < len(lines) {
				if strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
					i++
					break
				}
				codeLines = append(codeLines, lines[i])
				i++
			}
			codeText := strings.Join(codeLines, "\n")
			langLabel := html.EscapeString(lang)
			if langLabel == "" {
				langLabel = "text"
			}
			out.WriteString(`<div class="code-block"><div class="code-header"><span class="code-lang">`)
			out.WriteString(langLabel)
			out.WriteString(`</span><button class="code-copy" type="button" aria-label="Copy code block">Copy</button></div><pre><code`)
			if lang != "" {
				out.WriteString(` class="language-` + html.EscapeString(lang) + `"`)
			}
			out.WriteString(`>`)
			out.WriteString(html.EscapeString(codeText))
			out.WriteString("</code></pre></div>\n")
			plain.WriteString(" " + codeText + " ")
			continue
		}

		// Horizontal rule
		if isHorizontalRule(trimmed) {
			out.WriteString("<hr>\n")
			i++
			continue
		}

		// ATX Heading (# .. ######)
		if level, rawText, ok := parseATXHeading(trimmed); ok {
			plainText := stripMarkdownInline(rawText)
			if plainText == "" {
				i++
				continue
			}
			// Enforce single <h1> and monotonic heading order (no skipped levels).
			if level == 1 {
				if !seenH1 {
					seenH1 = true
					if pageTitle == "" {
						pageTitle = plainText
					}
					lastHeadingLevel = 1
				} else {
					level = 2
					lastHeadingLevel = 2
				}
			} else {
				if !seenH1 {
					// Emit an implicit <h1> before any <h2>+ if the doc had none.
					h1Title := pageTitle
					if h1Title == "" {
						h1Title = fallbackTitle
					}
					if h1Title == "" {
						h1Title = "Documentation"
					}
					pageTitle = h1Title
					slug := nextSlug(h1Title)
					out.WriteString(fmt.Sprintf("<h1 id=\"%s\">%s</h1>\n", slug, html.EscapeString(h1Title)))
					seenH1 = true
					lastHeadingLevel = 1
				}
				if level > lastHeadingLevel+1 {
					level = lastHeadingLevel + 1
				}
				lastHeadingLevel = level
			}

			slug := nextSlug(plainText)
			inlineHTML := renderInline(rawText, sourceRel, resolver)
			if level >= 2 {
				headings = append(headings, Heading{Level: level, ID: slug, Text: plainText})
			}
			out.WriteString(fmt.Sprintf("<h%d id=\"%s\">%s <a class=\"heading-anchor\" href=\"#%s\" aria-label=\"Link to %s\">#</a></h%d>\n",
				level, slug, inlineHTML, slug, html.EscapeString(plainText), level))
			plain.WriteString(" " + plainText + " ")
			i++
			continue
		}

		// Blockquote / GitHub Alert
		if strings.HasPrefix(trimmed, ">") {
			var quoteLines []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				q := strings.TrimSpace(lines[i])
				q = strings.TrimPrefix(q, ">")
				q = strings.TrimPrefix(q, " ")
				quoteLines = append(quoteLines, q)
				i++
			}
			alertKind, alertBody := detectAlert(quoteLines)
			if alertKind != "" {
				out.WriteString(fmt.Sprintf("<div class=\"callout callout-%s\" role=\"note\"><p class=\"callout-title\">%s</p><p>%s</p></div>\n",
					strings.ToLower(alertKind), html.EscapeString(alertKind), renderInline(strings.Join(alertBody, " "), sourceRel, resolver)))
			} else {
				out.WriteString("<blockquote><p>")
				out.WriteString(renderInline(strings.Join(quoteLines, " "), sourceRel, resolver))
				out.WriteString("</p></blockquote>\n")
			}
			plain.WriteString(" " + stripMarkdownInline(strings.Join(quoteLines, " ")) + " ")
			continue
		}

		// GFM Table
		if i+1 < len(lines) && isTableRow(trimmed) && isTableSeparator(strings.TrimSpace(lines[i+1])) {
			headers := splitTableRow(trimmed)
			aligns := parseTableAligns(strings.TrimSpace(lines[i+1]), len(headers))
			i += 2
			var rows [][]string
			for i < len(lines) && isTableRow(strings.TrimSpace(lines[i])) {
				rows = append(rows, splitTableRow(strings.TrimSpace(lines[i])))
				i++
			}
			out.WriteString("<div class=\"table-wrap\"><table><thead><tr>")
			for idx, h := range headers {
				out.WriteString("<th" + alignAttr(aligns[idx]) + ">" + renderInline(h, sourceRel, resolver) + "</th>")
				plain.WriteString(" " + stripMarkdownInline(h) + " ")
			}
			out.WriteString("</tr></thead><tbody>")
			for _, row := range rows {
				out.WriteString("<tr>")
				for idx := range headers {
					cell := ""
					if idx < len(row) {
						cell = row[idx]
					}
					out.WriteString("<td" + alignAttr(aligns[idx]) + ">" + renderInline(cell, sourceRel, resolver) + "</td>")
					plain.WriteString(" " + stripMarkdownInline(cell) + " ")
				}
				out.WriteString("</tr>")
			}
			out.WriteString("</tbody></table></div>\n")
			continue
		}

		// Unordered or Ordered List
		if ordered, indent, itemText, ok := parseListItem(line); ok {
			listHTML, consumed, listPlain := renderList(lines[i:], ordered, indent, sourceRel, resolver)
			out.WriteString(listHTML)
			plain.WriteString(" " + listPlain + " ")
			_ = itemText
			i += consumed
			continue
		}

		// Paragraph
		var paraLines []string
		for i < len(lines) {
			cur := strings.TrimSpace(lines[i])
			if cur == "" || isHorizontalRule(cur) || strings.HasPrefix(cur, ">") {
				break
			}
			if _, _, ok := parseFenceStart(cur); ok {
				break
			}
			if _, _, ok := parseATXHeading(cur); ok {
				break
			}
			if _, _, _, ok := parseListItem(lines[i]); ok {
				break
			}
			if i+1 < len(lines) && isTableRow(cur) && isTableSeparator(strings.TrimSpace(lines[i+1])) {
				break
			}
			paraLines = append(paraLines, cur)
			i++
		}
		if len(paraLines) > 0 {
			joined := strings.Join(paraLines, " ")
			plainPara := stripMarkdownInline(joined)
			if firstPara == "" && plainPara != "" && !strings.HasPrefix(joined, "![") {
				firstPara = plainPara
			}
			out.WriteString("<p>" + renderInline(joined, sourceRel, resolver) + "</p>\n")
			plain.WriteString(" " + plainPara + " ")
		}
	}

	if pageTitle == "" {
		pageTitle = fallbackTitle
	}
	if pageTitle == "" {
		pageTitle = "Documentation"
	}

	bodyHTML := out.String()
	if !seenH1 {
		slug := nextSlug(pageTitle)
		bodyHTML = fmt.Sprintf("<h1 id=\"%s\">%s</h1>\n", slug, html.EscapeString(pageTitle)) + bodyHTML
	}

	desc := firstPara
	if len(desc) > 160 {
		desc = strings.TrimSpace(desc[:157]) + "..."
	}
	if desc == "" {
		desc = pageTitle + " — BorderSquirrel Documentation"
	}

	return RenderResult{
		Title:       pageTitle,
		Description: desc,
		Frontmatter: fm,
		BodyHTML:    bodyHTML,
		Headings:    headings,
		PlainText:   collapseSpaces(plain.String()),
	}
}

func parseFenceStart(trimmed string) (string, string, bool) {
	for _, ch := range []string{"```", "~~~"} {
		if strings.HasPrefix(trimmed, ch) {
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, ch))
			if idx := strings.IndexAny(lang, " \t"); idx >= 0 {
				lang = lang[:idx]
			}
			return ch, lang, true
		}
	}
	return "", "", false
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	noSpace := strings.ReplaceAll(trimmed, " ", "")
	if len(noSpace) < 3 {
		return false
	}
	ch := noSpace[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 1; i < len(noSpace); i++ {
		if noSpace[i] != ch {
			return false
		}
	}
	return true
}

func parseATXHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(trimmed[level+1:])
	text = strings.TrimRight(text, "# ")
	return level, strings.TrimSpace(text), true
}

func detectAlert(lines []string) (string, []string) {
	if len(lines) == 0 {
		return "", nil
	}
	first := strings.TrimSpace(lines[0])
	for _, kind := range []string{"NOTE", "TIP", "IMPORTANT", "WARNING", "CAUTION"} {
		marker := "[!" + kind + "]"
		if strings.HasPrefix(first, marker) {
			rest := strings.TrimSpace(strings.TrimPrefix(first, marker))
			var body []string
			if rest != "" {
				body = append(body, rest)
			}
			body = append(body, lines[1:]...)
			return kind, body
		}
	}
	return "", nil
}

func isTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.Contains(trimmed[1:], "|")
}

func isTableSeparator(trimmed string) bool {
	if !isTableRow(trimmed) {
		return false
	}
	cells := splitTableRow(trimmed)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.Trim(c, ":- ")
		if c != "" {
			return false
		}
	}
	return true
}

func splitTableRow(trimmed string) []string {
	s := strings.TrimSpace(trimmed)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func parseTableAligns(sep string, cols int) []string {
	cells := splitTableRow(sep)
	aligns := make([]string, cols)
	for i := 0; i < cols && i < len(cells); i++ {
		c := strings.TrimSpace(cells[i])
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[i] = "center"
		case right:
			aligns[i] = "right"
		default:
			aligns[i] = ""
		}
	}
	return aligns
}

func alignAttr(align string) string {
	if align == "" {
		return ""
	}
	return ` style="text-align:` + align + `"`
}

func parseListItem(line string) (ordered bool, indent int, text string, ok bool) {
	for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
		indent++
	}
	rest := line[indent:]
	if strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "* ") || strings.HasPrefix(rest, "+ ") {
		return false, indent, strings.TrimSpace(rest[2:]), true
	}
	dotIdx := strings.Index(rest, ". ")
	if dotIdx > 0 && dotIdx <= 4 {
		allDigits := true
		for i := 0; i < dotIdx; i++ {
			if rest[i] < '0' || rest[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true, indent, strings.TrimSpace(rest[dotIdx+2:]), true
		}
	}
	return false, 0, "", false
}

func renderList(lines []string, ordered bool, baseIndent int, sourceRel string, resolver LinkResolver) (string, int, string) {
	tag := "ul"
	if ordered {
		tag = "ol"
	}
	var out strings.Builder
	var plain strings.Builder
	out.WriteString("<" + tag + ">\n")

	i := 0
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			// Stop list on blank line unless next non-blank line continues same list
			if i+1 < len(lines) {
				if nextOrd, nextInd, _, ok := parseListItem(lines[i+1]); ok && nextOrd == ordered && nextInd == baseIndent {
					i++
					continue
				}
			}
			break
		}
		itemOrd, itemInd, itemText, ok := parseListItem(line)
		if !ok || itemInd < baseIndent || (itemInd == baseIndent && itemOrd != ordered) {
			break
		}
		if itemInd > baseIndent {
			subHTML, consumed, subPlain := renderList(lines[i:], itemOrd, itemInd, sourceRel, resolver)
			// Attach nested list cleanly inside the last <li> if possible
			s := out.String()
			if strings.HasSuffix(s, "</li>\n") {
				out.Reset()
				out.WriteString(strings.TrimSuffix(s, "</li>\n"))
				out.WriteString("\n" + subHTML + "</li>\n")
			} else {
				out.WriteString("<li>" + subHTML + "</li>\n")
			}
			plain.WriteString(" " + subPlain)
			i += consumed
			continue
		}
		out.WriteString("<li>" + renderInline(itemText, sourceRel, resolver) + "</li>\n")
		plain.WriteString(" " + stripMarkdownInline(itemText))
		i++
	}
	out.WriteString("</" + tag + ">\n")
	return out.String(), i, plain.String()
}

func renderInline(src, sourceRel string, resolver LinkResolver) string {
	// Tokenise code spans first so markdown syntax inside `...` is never formatted.
	var placeholders []string
	masked := inlineCodeRe.ReplaceAllStringFunc(src, func(m string) string {
		inner := m[1 : len(m)-1]
		idx := len(placeholders)
		placeholders = append(placeholders, "<code>"+html.EscapeString(inner)+"</code>")
		return fmt.Sprintf("\x00CODE%d\x00", idx)
	})

	// Tokenise links and images before escaping HTML.
	masked = inlineLinkRe.ReplaceAllStringFunc(masked, func(m string) string {
		parts := inlineLinkRe.FindStringSubmatch(m)
		if len(parts) < 4 {
			return m
		}
		isImg := parts[1] == "!"
		label := parts[2]
		target := parts[3]
		resolved, external := target, false
		if resolver != nil {
			resolved, external = resolver(sourceRel, target)
		}
		idx := len(placeholders)
		if isImg {
			alt := html.EscapeString(label)
			if alt == "" {
				alt = "BorderSquirrel documentation image"
			}
			placeholders = append(placeholders, fmt.Sprintf(`<img src="%s" alt="%s" loading="lazy" decoding="async">`,
				html.EscapeString(resolved), alt))
		} else {
			attrs := ""
			if external {
				attrs = ` rel="noopener"`
			}
			placeholders = append(placeholders, fmt.Sprintf(`<a href="%s"%s>%s</a>`,
				html.EscapeString(resolved), attrs, formatEmphasis(html.EscapeString(label))))
		}
		return fmt.Sprintf("\x00CODE%d\x00", idx)
	})

	escaped := html.EscapeString(masked)
	escaped = formatEmphasis(escaped)

	for idx, rep := range placeholders {
		escaped = strings.ReplaceAll(escaped, fmt.Sprintf("\x00CODE%d\x00", idx), rep)
	}
	return escaped
}

func formatEmphasis(s string) string {
	s = boldAsterRe.ReplaceAllString(s, "<strong>$1</strong>")
	s = boldUnderRe.ReplaceAllString(s, "<strong>$1</strong>")
	s = strikeRe.ReplaceAllString(s, "<del>$1</del>")
	s = italicAsterRe.ReplaceAllString(s, "<em>$1</em>")
	s = italicUnderRe.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "_") {
			return "<em>" + strings.Trim(m, "_") + "</em>"
		}
		prefix := m[:1]
		inner := strings.Trim(m[1:], "_")
		return prefix + "<em>" + inner + "</em>"
	})
	return s
}

func stripMarkdownInline(s string) string {
	s = inlineLinkRe.ReplaceAllString(s, "$2")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "~~", "")
	s = htmlTagRe.ReplaceAllString(s, "")
	return collapseSpaces(s)
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
