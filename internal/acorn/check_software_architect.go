package acorn

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var validMermaidHeaders = map[string]bool{
	"flowchart":       true,
	"graph":           true,
	"sequencediagram": true,
	"statediagram-v2": true,
	"statediagram":    true,
	"classdiagram":    true,
	"erdiagram":       true,
	"c4context":       true,
	"c4container":     true,
	"c4component":     true,
	"c4deployment":    true,
}

var (
	mermaidSeqBlockOpenRe = regexp.MustCompile(`^(?:loop|alt|opt|par|critical|break|rect|box)\b`)
	mermaidEmptyLabelRe   = regexp.MustCompile(`(?:-->|---|-.->|-.-|==>|===|-->>|->>)\|\s*\|`)
	mermaidArrows         = []string{"-.->", "->>", "-->>", "-->", "==>", "--x", "-x", "-.-", "==="}
	adrHeadingPrefixRe    = regexp.MustCompile(`^(?:\d+[.)]\s*)?(.+?)\s*:?\s*$`)
)

// CheckArchitect runs deterministic Layer-1 verification on architecture
// artefacts under <workdir>/architecture and canonical governance documents
// under <workdir>/docs/{requirements/functional,requirements/non-functional,decisions/adr}.
func CheckArchitect(workdir string) ([]string, error) {
	return CheckSoftwareArchitect(workdir)
}

// CheckSoftwareArchitect runs deterministic Layer-1 verification on
// architecture artefacts under <workdir>/architecture and canonical governance
// documents under <workdir>/docs/{requirements/functional,requirements/non-functional,decisions/adr}.
// It returns deterministically sorted blocking diagnostics in
// `<rel-file>:<line>:1: blocking: <message>` format, or (nil, nil) when
// neither directory exists or there are zero violations.
func CheckSoftwareArchitect(workdir string) ([]string, error) {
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
	archDiags, err := checkArchitectureDir(canonWorkdir)
	if err != nil {
		return nil, err
	}
	diags = append(diags, archDiags...)
	diags = append(diags, checkGovernanceDocTypes(canonWorkdir, []GovernanceDocType{
		GovDocFR,
		GovDocNFR,
		GovDocADR,
	})...)

	if len(diags) == 0 {
		return nil, nil
	}
	return dedupeSortedDiags(diags), nil
}

func checkArchitectureDir(canonWorkdir string) ([]string, error) {
	archDir := filepath.Join(canonWorkdir, "architecture")
	archInfo, err := os.Lstat(archDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat architecture dir %q: %w", archDir, err)
	}
	resolvedArchDir := archDir
	if archInfo.Mode()&os.ModeSymlink != 0 {
		resolvedArchDir, err = filepath.EvalSymlinks(archDir)
		if err != nil {
			return nil, fmt.Errorf("resolve architecture dir symlink %q: %w", archDir, err)
		}
		if !pathWithinRoot(resolvedArchDir, canonWorkdir) {
			return nil, fmt.Errorf("architecture dir %q escapes workdir %q via symlink", archDir, canonWorkdir)
		}
		archInfo, err = os.Stat(resolvedArchDir)
		if err != nil {
			return nil, fmt.Errorf("stat resolved architecture dir %q: %w", resolvedArchDir, err)
		}
	}
	if !archInfo.IsDir() {
		return nil, nil
	}

	var (
		diags          []string
		hasReadme      bool
		hasDiagram     bool
		hasADR         bool
		lineCountCache = make(map[string]int)
	)

	walkErr := filepath.WalkDir(resolvedArchDir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return fmt.Errorf("resolve symlink %q: %w", p, err)
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				return fmt.Errorf("path %q escapes workdir %q via symlink", p, canonWorkdir)
			}
		}
		if d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(canonWorkdir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		name := d.Name()
		lowerName := strings.ToLower(name)

		isMD := strings.HasSuffix(lowerName, ".md")
		isMMD := strings.HasSuffix(lowerName, ".mmd")
		if !isMD && !isMMD {
			return nil
		}

		data, err := readBoundedCheckFile(p, maxCheckFileBytes)
		if err != nil {
			return fmt.Errorf("read %s: %w", relSlash, err)
		}

		if relSlash == "architecture/README.md" && strings.TrimSpace(string(data)) != "" {
			hasReadme = true
		}
		if isMMD && strings.HasPrefix(relSlash, "architecture/diagrams/") {
			hasDiagram = true
			diags = append(diags, validateMermaidDiagram(relSlash, 1, string(data))...)
		}
		if isMD {
			if strings.HasPrefix(relSlash, "architecture/adrs/") && strings.HasPrefix(name, "ADR-") {
				hasADR = true
				diags = append(diags, validateADRCompleteness(relSlash, string(data))...)
			}
			diags = append(diags, validateMarkdownMermaidBlocks(relSlash, string(data))...)
			diags = append(diags, validateCodeAnchors(relSlash, data, canonWorkdir, lineCountCache, false)...)
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	if !hasReadme {
		diags = append(diags, formatBlockingDiag("architecture/README.md", 1, "missing or empty architecture/README.md"))
	}
	if !hasDiagram {
		diags = append(diags, formatBlockingDiag("architecture/diagrams", 1, "at least one Mermaid diagram (*.mmd) is required under architecture/diagrams/"))
	}
	if !hasADR {
		diags = append(diags, formatBlockingDiag("architecture/adrs", 1, "at least one ADR (ADR-*.md) is required under architecture/adrs/"))
	}

	if len(diags) == 0 {
		return nil, nil
	}
	return diags, nil
}

func validateMarkdownMermaidBlocks(relFile, content string) []string {
	var diags []string
	lines := strings.Split(content, "\n")

	inFence := false
	fenceTicks := 0
	isMermaid := false
	blockStartLine := 0
	var blockLines []string

	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)

		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				ticks := countLeadingBackticks(trimmed)
				lang := strings.ToLower(strings.TrimSpace(trimmed[ticks:]))
				inFence = true
				fenceTicks = ticks
				isMermaid = lang == "mermaid"
				blockStartLine = lineNum + 1
				blockLines = blockLines[:0]
			}
			continue
		}

		if isClosingFence(trimmed, fenceTicks) {
			if isMermaid {
				diags = append(diags, validateMermaidDiagram(relFile, blockStartLine, strings.Join(blockLines, "\n"))...)
			}
			inFence = false
			fenceTicks = 0
			isMermaid = false
			blockLines = blockLines[:0]
			continue
		}

		if isMermaid {
			blockLines = append(blockLines, rawLine)
		}
	}

	if inFence {
		diags = append(diags, formatBlockingDiag(relFile, blockStartLine-1, "unclosed fenced code block"))
	}
	return diags
}

func countLeadingBackticks(s string) int {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return n
}

func isClosingFence(trimmed string, minTicks int) bool {
	if len(trimmed) < minTicks {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '`' {
			return false
		}
	}
	return true
}

func validateMermaidDiagram(relFile string, baseLine int, content string) []string {
	lines := strings.Split(content, "\n")
	startIdx := 0

	// Skip optional leading YAML frontmatter (`--- ... ---`).
	for startIdx < len(lines) && strings.TrimSpace(lines[startIdx]) == "" {
		startIdx++
	}
	if startIdx < len(lines) && strings.TrimSpace(lines[startIdx]) == "---" {
		endFM := -1
		for i := startIdx + 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				endFM = i
				break
			}
		}
		if endFM == -1 {
			return []string{formatBlockingDiag(relFile, baseLine+startIdx, "unclosed Mermaid YAML frontmatter")}
		}
		startIdx = endFM + 1
	}

	headerIdx := -1
	headerKind := ""
	for i := startIdx; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "%%") {
			continue
		}
		fields := strings.Fields(trimmed)
		headerKind = strings.ToLower(fields[0])
		headerIdx = i
		break
	}

	if headerIdx == -1 {
		return []string{formatBlockingDiag(relFile, baseLine, "Mermaid diagram is empty")}
	}
	if !validMermaidHeaders[headerKind] {
		return []string{formatBlockingDiag(relFile, baseLine+headerIdx, fmt.Sprintf("invalid or unsupported Mermaid diagram header %q", strings.TrimSpace(lines[headerIdx])))}
	}

	var diags []string
	bodyLines := 0
	var blockStack []int

	isFlow := headerKind == "flowchart" || headerKind == "graph"
	isSeq := headerKind == "sequencediagram"

	for i := headerIdx + 1; i < len(lines); i++ {
		lineNum := baseLine + i
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "%%") {
			continue
		}
		bodyLines++

		stripped := stripMermaidComment(trimmed)
		if stripped == "" {
			continue
		}

		if hasUnbalancedQuotes(stripped) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "unclosed double quote in Mermaid statement"))
		}

		if isFlow {
			if msg := checkBalancedBrackets(stripped); msg != "" {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, msg))
			}
			lower := strings.ToLower(stripped)
			if lower == "subgraph" || strings.HasPrefix(lower, "subgraph ") {
				blockStack = append(blockStack, lineNum)
			} else if lower == "end" {
				if len(blockStack) == 0 {
					diags = append(diags, formatBlockingDiag(relFile, lineNum, `unmatched "end" without opening "subgraph"`))
				} else {
					blockStack = blockStack[:len(blockStack)-1]
				}
			}
		} else if isSeq {
			lower := strings.ToLower(stripped)
			if mermaidSeqBlockOpenRe.MatchString(lower) {
				blockStack = append(blockStack, lineNum)
			} else if lower == "end" {
				if len(blockStack) == 0 {
					diags = append(diags, formatBlockingDiag(relFile, lineNum, `unmatched "end" without opening sequence block`))
				} else {
					blockStack = blockStack[:len(blockStack)-1]
				}
			}
		}

		if msg := checkDanglingMermaidArrow(stripped); msg != "" {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, msg))
		}
	}

	if bodyLines == 0 {
		diags = append(diags, formatBlockingDiag(relFile, baseLine+headerIdx, "Mermaid diagram has no body statements after header"))
	}
	for _, openLine := range blockStack {
		if isSeq {
			diags = append(diags, formatBlockingDiag(relFile, openLine, `unclosed Mermaid sequence block (missing "end")`))
		} else {
			diags = append(diags, formatBlockingDiag(relFile, openLine, `unclosed "subgraph" block (missing "end")`))
		}
	}
	return diags
}

func stripMermaidComment(line string) string {
	inQuote := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
			inQuote = !inQuote
		}
		if !inQuote && i+1 < len(line) && line[i] == '%' && line[i+1] == '%' {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func hasUnbalancedQuotes(line string) bool {
	inQuote := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
			inQuote = !inQuote
		}
	}
	return inQuote
}

func checkBalancedBrackets(line string) string {
	var stack []rune
	inQuote := false
	for i, r := range line {
		if r == '"' && (i == 0 || line[i-1] != '\\') {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		switch r {
		case '(', '[', '{':
			stack = append(stack, r)
		case ')', ']', '}':
			if len(stack) == 0 {
				return fmt.Sprintf("unmatched closing %q in Mermaid node definition", string(r))
			}
			top := stack[len(stack)-1]
			if (r == ')' && top != '(') || (r == ']' && top != '[') || (r == '}' && top != '{') {
				return fmt.Sprintf("mismatched bracket %q for %q in Mermaid node definition", string(r), string(top))
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		return fmt.Sprintf("unclosed %q in Mermaid node definition", string(stack[len(stack)-1]))
	}
	return ""
}

func checkDanglingMermaidArrow(line string) string {
	if mermaidEmptyLabelRe.MatchString(line) {
		return "empty edge label in Mermaid arrow"
	}
	cleaned := strings.TrimSpace(strings.TrimSuffix(line, ";"))
	for _, arrow := range mermaidArrows {
		if strings.HasPrefix(cleaned, arrow) {
			return fmt.Sprintf("dangling Mermaid arrow %q missing source node", arrow)
		}
		if strings.HasSuffix(cleaned, arrow) {
			return fmt.Sprintf("dangling Mermaid arrow %q missing target node", arrow)
		}
	}
	return ""
}

func validateADRCompleteness(relFile, content string) []string {
	required := []struct {
		key   string
		label string
	}{
		{key: "context", label: "Context"},
		{key: "decision", label: "Decision"},
		{key: "consequences", label: "Consequences"},
		{key: "alternatives considered", label: "Alternatives Considered"},
	}

	sectionLine := make(map[string]int)
	sectionHasBody := make(map[string]bool)
	currentKey := ""

	lines := strings.Split(content, "\n")
	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)

		if heading, ok := parseMarkdownHeading(trimmed); ok {
			norm := normaliseADRHeading(heading)
			currentKey = norm
			if _, exists := sectionLine[norm]; !exists {
				sectionLine[norm] = lineNum
			}
			continue
		}

		if currentKey != "" && trimmed != "" && !strings.HasPrefix(trimmed, "<!--") {
			sectionHasBody[currentKey] = true
		}
	}

	var diags []string
	for _, req := range required {
		lineNum, found := sectionLine[req.key]
		if !found {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("ADR missing required section %q", req.label)))
			continue
		}
		if !sectionHasBody[req.key] {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("ADR section %q must have a non-empty body", req.label)))
		}
	}
	return diags
}

func parseMarkdownHeading(trimmed string) (string, bool) {
	if !strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	hashes := 0
	for hashes < len(trimmed) && trimmed[hashes] == '#' {
		hashes++
	}
	if hashes == 0 || hashes > 6 || hashes == len(trimmed) {
		return "", false
	}
	if !unicode.IsSpace(rune(trimmed[hashes])) {
		return "", false
	}
	return strings.TrimSpace(trimmed[hashes:]), true
}

func normaliseADRHeading(heading string) string {
	trimmed := strings.TrimSpace(heading)
	if m := adrHeadingPrefixRe.FindStringSubmatch(trimmed); len(m) == 2 {
		trimmed = m[1]
	}
	fields := strings.Fields(strings.ToLower(trimmed))
	return strings.Join(fields, " ")
}
