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
	"time"
)

// GovernanceDocType identifies a canonical per-repo governance document kind.
type GovernanceDocType string

const (
	GovDocFR  GovernanceDocType = "FR"
	GovDocNFR GovernanceDocType = "NFR"
	GovDocADR GovernanceDocType = "ADR"
	GovDocSDR GovernanceDocType = "SDR"
)

// GovernanceDoc represents a parsed FR, NFR, ADR, or SDR markdown document
// with its YAML frontmatter metadata and markdown body.
type GovernanceDoc struct {
	Path       string            `json:"path"`
	RelPath    string            `json:"rel_path"`
	Type       GovernanceDocType `json:"type"`
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Status     string            `json:"status"`
	Date       string            `json:"date"`
	Owners     []string          `json:"owners,omitempty"`
	Tags       []string          `json:"tags,omitempty"`
	Links      []string          `json:"links,omitempty"`
	RiskLevel  string            `json:"risk_level,omitempty"`
	Threats    []string          `json:"threats,omitempty"`
	Controls   []string          `json:"controls,omitempty"`
	ReviewBy   string            `json:"review_by,omitempty"`
	Source     string            `json:"source,omitempty"`
	Inferred   bool              `json:"inferred,omitempty"`
	Confidence string            `json:"confidence,omitempty"`
	Evidence   []string          `json:"evidence,omitempty"`
	Body       string            `json:"body"`
}

var (
	govFRNameRe  = regexp.MustCompile(`^FR-[0-9]{3,}-[a-z0-9][a-z0-9-]*\.md$`)
	govNFRNameRe = regexp.MustCompile(`^NFR-[0-9]{3,}-[a-z0-9][a-z0-9-]*\.md$`)
	govADRNameRe = regexp.MustCompile(`^ADR-[0-9]{4,}-[a-z0-9][a-z0-9-]*\.md$`)
	govSDRNameRe = regexp.MustCompile(`^SDR-[0-9]{4,}-[a-z0-9][a-z0-9-]*\.md$`)
	govDateRe    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

var validGovStatuses = map[string]bool{
	"proposed":   true,
	"accepted":   true,
	"superseded": true,
	"deprecated": true,
}

var validGovRiskLevels = map[string]bool{
	"low":      true,
	"medium":   true,
	"high":     true,
	"critical": true,
}

var validGovConfidences = map[string]bool{
	"high":   true,
	"medium": true,
	"low":    true,
}

var govDocTypeDirs = map[GovernanceDocType]string{
	GovDocFR:  "docs/requirements/functional",
	GovDocNFR: "docs/requirements/non-functional",
	GovDocADR: "docs/decisions/adr",
	GovDocSDR: "docs/decisions/sdr",
}

var govDocNamePatterns = map[GovernanceDocType]*regexp.Regexp{
	GovDocFR:  govFRNameRe,
	GovDocNFR: govNFRNameRe,
	GovDocADR: govADRNameRe,
	GovDocSDR: govSDRNameRe,
}

var ignoredGovFilenames = map[string]bool{
	"readme.md":   true,
	"index.md":    true,
	"template.md": true,
}

// ParseGovernanceDoc parses YAML frontmatter and markdown body from a governance
// document using pure Go stdlib string parsing.
func ParseGovernanceDoc(path, relPath string, docType GovernanceDocType, raw []byte) (GovernanceDoc, error) {
	content := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")

	startIdx := 0
	for startIdx < len(lines) && strings.TrimSpace(lines[startIdx]) == "" {
		startIdx++
	}
	if startIdx >= len(lines) || strings.TrimSpace(lines[startIdx]) != "---" {
		return GovernanceDoc{}, fmt.Errorf("missing YAML frontmatter (expected leading ---)")
	}

	endIdx := -1
	for i := startIdx + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "---" || trimmed == "..." {
			endIdx = i
			break
		}
	}
	if endIdx == -1 {
		return GovernanceDoc{}, fmt.Errorf("unclosed YAML frontmatter (missing closing ---)")
	}

	doc := GovernanceDoc{
		Path:    path,
		RelPath: relPath,
		Type:    docType,
	}

	fmLines := lines[startIdx+1 : endIdx]
	if err := parseFrontmatterLines(fmLines, &doc); err != nil {
		return GovernanceDoc{}, err
	}

	if endIdx+1 < len(lines) {
		body := strings.Join(lines[endIdx+1:], "\n")
		doc.Body = strings.TrimPrefix(body, "\n")
	}

	return doc, nil
}

func parseFrontmatterLines(lines []string, doc *GovernanceDoc) error {
	currentListKey := ""

	for i := 0; i < len(lines); i++ {
		rawLine := lines[i]
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Multi-line YAML list item (`- value`).
		if strings.HasPrefix(trimmed, "-") && (len(trimmed) == 1 || trimmed[1] == ' ' || trimmed[1] == '\t') {
			if currentListKey == "" {
				return fmt.Errorf("frontmatter list item %q has no preceding key", trimmed)
			}
			item := unquoteYAMLValue(strings.TrimSpace(trimmed[1:]))
			if item != "" {
				assignFrontmatterListAppend(doc, currentListKey, item)
			}
			continue
		}

		colonIdx := strings.IndexByte(trimmed, ':')
		if colonIdx <= 0 {
			return fmt.Errorf("invalid frontmatter line %q", trimmed)
		}

		key := strings.ToLower(strings.TrimSpace(trimmed[:colonIdx]))
		valRaw := strings.TrimSpace(trimmed[colonIdx+1:])

		if valRaw == "" {
			// Expect multi-line list items on subsequent lines.
			currentListKey = key
			continue
		}

		currentListKey = ""
		if strings.HasPrefix(valRaw, "[") && strings.HasSuffix(valRaw, "]") {
			items := parseInlineYAMLList(valRaw)
			assignFrontmatterList(doc, key, items)
			continue
		}

		val := unquoteYAMLValue(valRaw)
		if err := assignFrontmatterScalar(doc, key, val); err != nil {
			return err
		}
	}

	return nil
}

func parseInlineYAMLList(raw string) []string {
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil
	}
	var items []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == ',' {
			item := strings.TrimSpace(cur.String())
			if item != "" {
				items = append(items, item)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		items = append(items, tail)
	}
	return items
}

func unquoteYAMLValue(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

func assignFrontmatterScalar(doc *GovernanceDoc, key, val string) error {
	switch key {
	case "id":
		doc.ID = val
	case "title":
		doc.Title = val
	case "status":
		doc.Status = strings.ToLower(val)
	case "date":
		doc.Date = val
	case "owners":
		if val != "" {
			doc.Owners = []string{val}
		}
	case "tags":
		if val != "" {
			doc.Tags = []string{val}
		}
	case "links":
		if val != "" {
			doc.Links = []string{val}
		}
	case "risk_level":
		doc.RiskLevel = strings.ToLower(val)
	case "threats":
		if val != "" {
			doc.Threats = []string{val}
		}
	case "controls":
		if val != "" {
			doc.Controls = []string{val}
		}
	case "review_by":
		doc.ReviewBy = val
	case "source":
		doc.Source = strings.ToLower(val)
	case "inferred":
		switch strings.ToLower(val) {
		case "true":
			doc.Inferred = true
		case "false":
			doc.Inferred = false
		default:
			return fmt.Errorf("invalid boolean for inferred: %q", val)
		}
	case "confidence":
		doc.Confidence = strings.ToLower(val)
	case "evidence":
		if val != "" {
			doc.Evidence = []string{val}
		}
	}
	return nil
}

func assignFrontmatterList(doc *GovernanceDoc, key string, items []string) {
	switch key {
	case "owners":
		doc.Owners = items
	case "tags":
		doc.Tags = items
	case "links":
		doc.Links = items
	case "threats":
		doc.Threats = items
	case "controls":
		doc.Controls = items
	case "evidence":
		doc.Evidence = items
	}
}

func assignFrontmatterListAppend(doc *GovernanceDoc, key, item string) {
	switch key {
	case "owners":
		doc.Owners = append(doc.Owners, item)
	case "tags":
		doc.Tags = append(doc.Tags, item)
	case "links":
		doc.Links = append(doc.Links, item)
	case "threats":
		doc.Threats = append(doc.Threats, item)
	case "controls":
		doc.Controls = append(doc.Controls, item)
	case "evidence":
		doc.Evidence = append(doc.Evidence, item)
	}
}

type govDocError struct {
	relPath string
	err     error
}

func (e govDocError) Error() string {
	if e.relPath == "" {
		return e.err.Error()
	}
	return fmt.Sprintf("%s: %v", e.relPath, e.err)
}

func (e govDocError) Unwrap() error {
	return e.err
}

// DiscoverGovernanceDocs walks the canonical per-repo governance directories
// under rootDir and returns parsed GovernanceDoc entries plus any parse or
// traversal errors.
func DiscoverGovernanceDocs(rootDir string) ([]GovernanceDoc, []error) {
	return discoverGovernanceDocsForTypes(rootDir, []GovernanceDocType{
		GovDocFR,
		GovDocNFR,
		GovDocADR,
		GovDocSDR,
	})
}

func discoverGovernanceDocsForTypes(rootDir string, types []GovernanceDocType) ([]GovernanceDoc, []error) {
	trimmed := strings.TrimSpace(rootDir)
	if trimmed == "" {
		trimmed = "."
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, []error{fmt.Errorf("resolve root dir %q: %w", rootDir, err)}
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []error{fmt.Errorf("canonicalise root dir %q: %w", absRoot, err)}
	}

	var (
		docs []GovernanceDoc
		errs []error
	)

	for _, docType := range types {
		relDir, ok := govDocTypeDirs[docType]
		if !ok {
			continue
		}
		dirPath := filepath.Join(canonRoot, filepath.FromSlash(relDir))
		info, err := os.Lstat(dirPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("stat: %w", err)})
			continue
		}
		resolvedDir := dirPath
		if info.Mode()&os.ModeSymlink != 0 {
			resolvedDir, err = filepath.EvalSymlinks(dirPath)
			if err != nil {
				errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("resolve symlink: %w", err)})
				continue
			}
			if !pathWithinRoot(resolvedDir, canonRoot) {
				errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("escapes root %q via symlink", canonRoot)})
				continue
			}
			info, err = os.Stat(resolvedDir)
			if err != nil {
				errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("stat resolved: %w", err)})
				continue
			}
		}
		if !info.IsDir() {
			continue
		}

		walkErr := filepath.WalkDir(resolvedDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				errs = append(errs, govDocError{relPath: relDir, err: wErr})
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				resolved, err := filepath.EvalSymlinks(p)
				if err != nil {
					errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("resolve symlink %q: %w", p, err)})
					return nil
				}
				if !pathWithinRoot(resolved, canonRoot) {
					errs = append(errs, govDocError{relPath: relDir, err: fmt.Errorf("path %q escapes root %q via symlink", p, canonRoot)})
					return nil
				}
			}
			if d.IsDir() {
				return nil
			}

			name := d.Name()
			lowerName := strings.ToLower(name)
			if !strings.HasSuffix(lowerName, ".md") || ignoredGovFilenames[lowerName] {
				return nil
			}

			rel, err := filepath.Rel(canonRoot, p)
			if err != nil {
				errs = append(errs, govDocError{relPath: relDir, err: err})
				return nil
			}
			relSlash := filepath.ToSlash(rel)

			data, err := readBoundedCheckFile(p, maxCheckFileBytes)
			if err != nil {
				errs = append(errs, govDocError{relPath: relSlash, err: err})
				return nil
			}

			doc, err := ParseGovernanceDoc(p, relSlash, docType, data)
			if err != nil {
				errs = append(errs, govDocError{relPath: relSlash, err: err})
				return nil
			}
			docs = append(docs, doc)
			return nil
		})
		if walkErr != nil {
			errs = append(errs, walkErr)
		}
	}

	sort.Slice(docs, func(i, j int) bool {
		return docs[i].RelPath < docs[j].RelPath
	})
	return docs, errs
}

// ValidateGovernanceDoc validates filename conventions, required YAML frontmatter,
// backfill provenance rules, SDR security metadata, and codebase file:line anchors.
func ValidateGovernanceDoc(doc GovernanceDoc, rootDir string) []string {
	var issues []string

	fileRef := doc.RelPath
	if fileRef == "" {
		fileRef = doc.Path
	}
	baseName := filepath.Base(fileRef)

	if pat, ok := govDocNamePatterns[doc.Type]; ok && baseName != "" && baseName != "." {
		if !pat.MatchString(baseName) {
			issues = append(issues, fmt.Sprintf("filename %q does not match required %s pattern %s", baseName, doc.Type, pat.String()))
		} else if expectedID := expectedGovernanceIDPrefix(baseName); expectedID != "" && doc.ID != "" && doc.ID != expectedID {
			issues = append(issues, fmt.Sprintf("frontmatter id %q does not match filename prefix %q", doc.ID, expectedID))
		}
	}

	if strings.TrimSpace(doc.ID) == "" {
		issues = append(issues, "missing required frontmatter field \"id\"")
	}
	if strings.TrimSpace(doc.Title) == "" {
		issues = append(issues, "missing required frontmatter field \"title\"")
	}
	if strings.TrimSpace(doc.Status) == "" {
		issues = append(issues, "missing required frontmatter field \"status\"")
	} else if !validGovStatuses[doc.Status] {
		issues = append(issues, fmt.Sprintf("invalid status %q (must be proposed, accepted, superseded, or deprecated)", doc.Status))
	}

	if strings.TrimSpace(doc.Date) == "" {
		issues = append(issues, "missing required frontmatter field \"date\"")
	} else if !govDateRe.MatchString(doc.Date) {
		issues = append(issues, fmt.Sprintf("invalid date %q (must be YYYY-MM-DD)", doc.Date))
	} else if _, err := time.Parse("2006-01-02", doc.Date); err != nil {
		issues = append(issues, fmt.Sprintf("invalid calendar date %q: %v", doc.Date, err))
	}

	if !hasNonEmptyItem(doc.Owners) {
		issues = append(issues, "missing required frontmatter field \"owners\" (must be non-empty)")
	}

	if doc.RiskLevel != "" && !validGovRiskLevels[doc.RiskLevel] {
		issues = append(issues, fmt.Sprintf("invalid risk_level %q (must be low, medium, high, or critical)", doc.RiskLevel))
	}

	if doc.Type == GovDocSDR {
		if !hasNonEmptyItem(doc.Threats) {
			issues = append(issues, "SDR missing required frontmatter field \"threats\" (STRIDE / OWASP ASI / MITRE refs)")
		}
		if !hasNonEmptyItem(doc.Controls) {
			issues = append(issues, "SDR missing required frontmatter field \"controls\"")
		}
	}

	if doc.Inferred || doc.Source == "backfill" {
		if doc.Source != "backfill" {
			issues = append(issues, "backfill document must set \"source: backfill\"")
		}
		if !doc.Inferred {
			issues = append(issues, "backfill document must set \"inferred: true\"")
		}
		if !validGovConfidences[doc.Confidence] {
			issues = append(issues, fmt.Sprintf("backfill document has invalid or missing confidence %q (must be high, medium, or low)", doc.Confidence))
		}
		if !hasNonEmptyItem(doc.Evidence) {
			issues = append(issues, "backfill document must include non-empty \"evidence\" anchors")
		}
		if doc.Status != "proposed" {
			issues = append(issues, fmt.Sprintf("backfill document must have status \"proposed\" until reviewed (got %q)", doc.Status))
		}
	}

	if strings.TrimSpace(rootDir) != "" {
		absRoot, err := filepath.Abs(rootDir)
		if err == nil {
			if canonRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
				lineCountCache := make(map[string]int)
				for _, ev := range doc.Evidence {
					for _, anchor := range extractLineAnchors(ev, true) {
						if msg := verifyAnchor(anchor, canonRoot, lineCountCache); msg != "" {
							issues = append(issues, msg)
						}
					}
				}
				if doc.Body != "" {
					for _, line := range strings.Split(doc.Body, "\n") {
						for _, anchor := range extractLineAnchors(line, false) {
							if msg := verifyAnchor(anchor, canonRoot, lineCountCache); msg != "" {
								issues = append(issues, msg)
							}
						}
					}
				}
			}
		}
	}

	return issues
}

func expectedGovernanceIDPrefix(baseName string) string {
	parts := strings.SplitN(baseName, "-", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "-" + parts[1]
}

func hasNonEmptyItem(items []string) bool {
	for _, item := range items {
		if strings.TrimSpace(item) != "" {
			return true
		}
	}
	return false
}

func checkGovernanceDocTypes(canonWorkdir string, types []GovernanceDocType) []string {
	docs, errs := discoverGovernanceDocsForTypes(canonWorkdir, types)
	var diags []string
	for _, err := range errs {
		var gdErr govDocError
		if errors.As(err, &gdErr) && gdErr.relPath != "" {
			diags = append(diags, formatBlockingDiag(gdErr.relPath, 1, gdErr.err.Error()))
		} else {
			diags = append(diags, formatBlockingDiag("docs", 1, err.Error()))
		}
	}
	for _, doc := range docs {
		for _, issue := range ValidateGovernanceDoc(doc, canonWorkdir) {
			diags = append(diags, formatBlockingDiag(doc.RelPath, 1, issue))
		}
	}
	return diags
}
