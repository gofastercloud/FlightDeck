package acorn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const maxCheckFileBytes = 2 * 1024 * 1024

var (
	mitreAttackRefRe = regexp.MustCompile(`(?i)\b(?:MITRE\s+)?ATT&CK["']?\s*:\s*["']?([^\s,;\)\]` + "`" + `"']+)`)
	mitreAtlasRefRe  = regexp.MustCompile(`(?i)\b(?:MITRE\s+)?ATLAS["']?\s*:\s*["']?([^\s,;\)\]` + "`" + `"']+)`)
	mitreAtlasTokRe  = regexp.MustCompile(`\bAML\.T[A-Za-z0-9._-]*`)

	validAttackIDRe = regexp.MustCompile(`^T[0-9]{4}(\.[0-9]{3})?$`)
	validAtlasIDRe  = regexp.MustCompile(`^AML\.T[0-9]{4}(\.[0-9]{3})?$`)

	backtickAnchorRe = regexp.MustCompile("`([^`\\s]+?):(\\d+)(?:-(\\d+))?`")
	markdownAnchorRe = regexp.MustCompile(`\[[^\]]*\]\(([^()\s]+?)#L(\d+)(?:-L?(\d+))?\)`)
	plainAnchorRe    = regexp.MustCompile(`([^\s` + "`" + `"'\(\)\[\],;<>]+?):(\d+)(?:-(\d+))?`)
)

var knownSourceExts = map[string]bool{
	".go": true, ".py": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true,
	".rs": true, ".java": true, ".rb": true, ".sh": true, ".bash": true, ".zsh": true,
	".nu": true, ".md": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true,
	".sql": true, ".tf": true, ".hcl": true, ".mmd": true, ".sarif": true, ".proto": true,
	".c": true, ".h": true, ".cpp": true, ".hpp": true, ".css": true, ".html": true,
	".xml": true, ".env": true, ".mod": true, ".sum": true, ".txt": true, ".conf": true,
	".ini": true,
}

// CheckSecurity runs deterministic Layer-1 verification on security threat-model
// artefacts under <workdir>/security and Security Decision Records under
// <workdir>/docs/decisions/sdr.
func CheckSecurity(workdir string) ([]string, error) {
	return CheckThreatModel(workdir)
}

// CheckThreatModel runs deterministic Layer-1 verification on threat-model
// artefacts under <workdir>/security and Security Decision Records under
// <workdir>/docs/decisions/sdr. It returns deterministically sorted
// blocking diagnostics in `<rel-file>:<line>:1: blocking: <message>` format,
// or (nil, nil) when neither directory exists or there are zero violations.
func CheckThreatModel(workdir string) ([]string, error) {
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
	secDiags, err := checkSecurityDir(canonWorkdir)
	if err != nil {
		return nil, err
	}
	diags = append(diags, secDiags...)
	diags = append(diags, checkGovernanceDocTypes(canonWorkdir, []GovernanceDocType{GovDocSDR})...)

	if len(diags) == 0 {
		return nil, nil
	}
	return dedupeSortedDiags(diags), nil
}

func dedupeSortedDiags(diags []string) []string {
	sort.Strings(diags)
	out := diags[:0]
	for _, d := range diags {
		if len(out) == 0 || out[len(out)-1] != d {
			out = append(out, d)
		}
	}
	return out
}

func checkSecurityDir(canonWorkdir string) ([]string, error) {
	securityDir := filepath.Join(canonWorkdir, "security")
	secInfo, err := os.Lstat(securityDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat security dir %q: %w", securityDir, err)
	}
	resolvedSecurityDir := securityDir
	if secInfo.Mode()&os.ModeSymlink != 0 {
		resolvedSecurityDir, err = filepath.EvalSymlinks(securityDir)
		if err != nil {
			return nil, fmt.Errorf("resolve security dir symlink %q: %w", securityDir, err)
		}
		if !pathWithinRoot(resolvedSecurityDir, canonWorkdir) {
			return nil, fmt.Errorf("security dir %q escapes workdir %q via symlink", securityDir, canonWorkdir)
		}
		secInfo, err = os.Stat(resolvedSecurityDir)
		if err != nil {
			return nil, fmt.Errorf("stat resolved security dir %q: %w", resolvedSecurityDir, err)
		}
	}
	if !secInfo.IsDir() {
		return nil, nil
	}

	var diags []string
	lineCountCache := make(map[string]int)

	walkErr := filepath.WalkDir(resolvedSecurityDir, func(p string, d fs.DirEntry, wErr error) error {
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
		lowerName := strings.ToLower(d.Name())

		isSARIF := strings.HasSuffix(lowerName, ".sarif") || strings.HasSuffix(lowerName, ".sarif.json")
		isMD := strings.HasSuffix(lowerName, ".md")
		isYAML := strings.HasSuffix(lowerName, ".yaml") || strings.HasSuffix(lowerName, ".yml")
		isMitreTarget := isMD || isSARIF ||
			strings.HasSuffix(lowerName, ".json") ||
			isYAML

		if !isSARIF && !isMD && !isMitreTarget {
			return nil
		}

		data, err := readBoundedCheckFile(p, maxCheckFileBytes)
		if err != nil {
			return fmt.Errorf("read %s: %w", relSlash, err)
		}

		if isSARIF {
			diags = append(diags, validateSARIF(relSlash, data, canonWorkdir, lineCountCache)...)
		}
		if isMitreTarget {
			diags = append(diags, validateMitreIDs(relSlash, data)...)
		}
		if isMD || isYAML {
			diags = append(diags, validateCodeAnchors(relSlash, data, canonWorkdir, lineCountCache, isYAML)...)
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	if len(diags) == 0 {
		return nil, nil
	}
	return diags, nil
}

func formatBlockingDiag(relFile string, line int, msg string) string {
	if line < 1 {
		line = 1
	}
	return fmt.Sprintf("%s:%d:1: blocking: %s", relFile, line, msg)
}

func validateSARIF(relFile string, data []byte, canonWorkdir string, lineCountCache map[string]int) []string {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return []string{formatBlockingDiag(relFile, 1, fmt.Sprintf("invalid SARIF 2.1.0 JSON: %v", err))}
	}
	doc, ok := raw.(map[string]any)
	if !ok {
		return []string{formatBlockingDiag(relFile, 1, "SARIF root must be a JSON object")}
	}

	var diags []string
	ver, _ := doc["version"].(string)
	if ver != "2.1.0" {
		diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF version must be %q, got %q", "2.1.0", ver)))
	}

	runsRaw, hasRuns := doc["runs"]
	runs, ok := runsRaw.([]any)
	if !hasRuns || runsRaw == nil || !ok {
		diags = append(diags, formatBlockingDiag(relFile, 1, `SARIF must contain a non-nil "runs" array`))
		return diags
	}

	for i, runItem := range runs {
		runObj, ok := runItem.(map[string]any)
		if !ok {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d] must be a JSON object", i)))
			continue
		}
		driverName := extractDriverName(runObj)
		if strings.TrimSpace(driverName) == "" {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].tool.driver.name must be a non-empty string", i)))
		}

		resultsRaw, hasResults := runObj["results"]
		if !hasResults || resultsRaw == nil {
			continue
		}
		results, ok := resultsRaw.([]any)
		if !ok {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results must be an array", i)))
			continue
		}
		for j, resItem := range results {
			resObj, ok := resItem.(map[string]any)
			if !ok {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d] must be a JSON object", i, j)))
				continue
			}
			ruleID, _ := resObj["ruleId"].(string)
			if strings.TrimSpace(ruleID) == "" {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].ruleId must be a non-empty string", i, j)))
			}
			msgObj, _ := resObj["message"].(map[string]any)
			msgText, _ := msgObj["text"].(string)
			if strings.TrimSpace(msgText) == "" {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].message.text must be a non-empty string", i, j)))
			}
			diags = append(diags, validateSARIFLocations(relFile, i, j, resObj, canonWorkdir, lineCountCache)...)
		}
	}
	return diags
}

func validateSARIFLocations(relFile string, runIdx, resIdx int, resObj map[string]any, canonWorkdir string, lineCountCache map[string]int) []string {
	locsRaw, hasLocs := resObj["locations"]
	if !hasLocs || locsRaw == nil {
		return nil
	}
	locs, ok := locsRaw.([]any)
	if !ok {
		return []string{formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].locations must be an array", runIdx, resIdx))}
	}

	var diags []string
	for k, locItem := range locs {
		locObj, ok := locItem.(map[string]any)
		if !ok {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].locations[%d] must be a JSON object", runIdx, resIdx, k)))
			continue
		}
		physObj, ok := locObj["physicalLocation"].(map[string]any)
		if !ok {
			continue
		}
		artObj, ok := physObj["artifactLocation"].(map[string]any)
		if !ok {
			continue
		}
		uriRaw, _ := artObj["uri"].(string)
		uri := strings.TrimSpace(uriRaw)
		if uri == "" {
			continue
		}

		regionObj, hasRegion := physObj["region"].(map[string]any)
		if !hasRegion {
			if _, msg := verifyAnchorFile(uri, canonWorkdir); msg != "" {
				diags = append(diags, formatBlockingDiag(relFile, 1, msg))
			}
			continue
		}

		startVal, hasStart := regionObj["startLine"]
		endVal, hasEnd := regionObj["endLine"]
		if !hasStart && !hasEnd {
			if _, msg := verifyAnchorFile(uri, canonWorkdir); msg != "" {
				diags = append(diags, formatBlockingDiag(relFile, 1, msg))
			}
			continue
		}

		var start int
		if hasStart {
			var okInt bool
			start, okInt = parseSARIFInt(startVal)
			if !okInt {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].locations[%d].physicalLocation.region.startLine must be an integer", runIdx, resIdx, k)))
				continue
			}
		} else {
			diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].locations[%d].physicalLocation.region.endLine requires startLine", runIdx, resIdx, k)))
			continue
		}

		var end int
		if hasEnd {
			var okInt bool
			end, okInt = parseSARIFInt(endVal)
			if !okInt {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("SARIF runs[%d].results[%d].locations[%d].physicalLocation.region.endLine must be an integer", runIdx, resIdx, k)))
				continue
			}
			if end < 1 {
				diags = append(diags, formatBlockingDiag(relFile, 1, fmt.Sprintf("code anchor %s:%d-%d has inverted line range", uri, start, end)))
				continue
			}
		}

		if msg := verifyAnchor(codeAnchor{path: uri, start: start, end: end}, canonWorkdir, lineCountCache); msg != "" {
			diags = append(diags, formatBlockingDiag(relFile, 1, msg))
		}
	}
	return diags
}

func parseSARIFInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

func extractDriverName(runObj map[string]any) string {
	toolObj, ok := runObj["tool"].(map[string]any)
	if !ok {
		return ""
	}
	driverObj, ok := toolObj["driver"].(map[string]any)
	if !ok {
		return ""
	}
	name, _ := driverObj["name"].(string)
	return name
}

func validateMitreIDs(relFile string, data []byte) []string {
	var diags []string
	lines := strings.Split(string(data), "\n")
	for idx, line := range lines {
		lineNum := idx + 1
		seenAtlasTokens := make(map[string]bool)

		for _, m := range mitreAttackRefRe.FindAllStringSubmatch(line, -1) {
			tok := trimMitreToken(m[1])
			if tok != "" && !validAttackIDRe.MatchString(tok) {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("malformed MITRE ATT&CK technique ID %q (expected T#### or T####.###)", tok)))
			}
		}

		for _, m := range mitreAtlasRefRe.FindAllStringSubmatch(line, -1) {
			tok := trimMitreToken(m[1])
			if tok == "" {
				continue
			}
			seenAtlasTokens[tok] = true
			if !validAtlasIDRe.MatchString(tok) {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("malformed MITRE ATLAS technique ID %q (expected AML.T#### or AML.T####.###)", tok)))
			}
		}

		for _, tok := range mitreAtlasTokRe.FindAllString(line, -1) {
			tok = trimMitreToken(tok)
			if tok == "" || seenAtlasTokens[tok] {
				continue
			}
			seenAtlasTokens[tok] = true
			if !validAtlasIDRe.MatchString(tok) {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("malformed MITRE ATLAS technique ID %q (expected AML.T#### or AML.T####.###)", tok)))
			}
		}
	}
	return diags
}

func trimMitreToken(tok string) string {
	return strings.TrimRight(strings.TrimSpace(tok), ".,;:)]}\"'")
}

type codeAnchor struct {
	path  string
	start int
	end   int
}

func validateCodeAnchors(relFile string, data []byte, canonWorkdir string, lineCountCache map[string]int, includePlain bool) []string {
	var diags []string
	lines := strings.Split(string(data), "\n")
	for idx, line := range lines {
		lineNum := idx + 1
		anchors := extractLineAnchors(line, includePlain)
		for _, a := range anchors {
			if msg := verifyAnchor(a, canonWorkdir, lineCountCache); msg != "" {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, msg))
			}
		}
	}
	return diags
}

func extractLineAnchors(line string, includePlain bool) []codeAnchor {
	var anchors []codeAnchor
	seen := make(map[codeAnchor]bool)
	addAnchor := func(rawPath, startStr, endStr string) {
		a, ok := parseAnchorMatch(rawPath, startStr, endStr)
		if !ok || seen[a] {
			return
		}
		seen[a] = true
		anchors = append(anchors, a)
	}

	for _, m := range backtickAnchorRe.FindAllStringSubmatch(line, -1) {
		addAnchor(m[1], m[2], m[3])
	}
	for _, m := range markdownAnchorRe.FindAllStringSubmatch(line, -1) {
		addAnchor(m[1], m[2], m[3])
	}
	if includePlain {
		for _, m := range plainAnchorRe.FindAllStringSubmatch(line, -1) {
			addAnchor(m[1], m[2], m[3])
		}
	}
	return anchors
}

func parseAnchorMatch(rawPath, startStr, endStr string) (codeAnchor, bool) {
	if !isPlausibleRepoPath(rawPath) {
		return codeAnchor{}, false
	}
	start, err := strconv.Atoi(startStr)
	if err != nil {
		return codeAnchor{}, false
	}
	end := 0
	if endStr != "" {
		end, err = strconv.Atoi(endStr)
		if err != nil {
			return codeAnchor{}, false
		}
	}
	return codeAnchor{
		path:  rawPath,
		start: start,
		end:   end,
	}, true
}

func isPlausibleRepoPath(p string) bool {
	if p == "" || strings.Contains(p, "://") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "#") {
		return false
	}
	if strings.Contains(p, "/") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(p))
	return knownSourceExts[ext]
}

// verifyAnchorFile checks that rawPath is a repo-relative path that resolves
// to an existing regular file within canonWorkdir, returning its canonical path.
func verifyAnchorFile(rawPath, canonWorkdir string) (string, string) {
	if strings.HasPrefix(rawPath, "/") || filepath.IsAbs(rawPath) {
		return "", fmt.Sprintf("code anchor %q must be a repo-relative path", rawPath)
	}
	cleanRel := filepath.Clean(filepath.FromSlash(rawPath))
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Sprintf("code anchor %q escapes repository root", rawPath)
	}

	target := filepath.Join(canonWorkdir, cleanRel)
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Sprintf("code anchor %q references missing file", rawPath)
		}
		return "", fmt.Sprintf("code anchor %q cannot be accessed: %v", rawPath, err)
	}

	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Sprintf("code anchor %q symlink cannot be resolved: %v", rawPath, err)
	}
	if !pathWithinRoot(resolved, canonWorkdir) {
		return "", fmt.Sprintf("code anchor %q escapes repository root via symlink", rawPath)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(resolved)
		if err != nil {
			return "", fmt.Sprintf("code anchor %q cannot be stated: %v", rawPath, err)
		}
	}
	if info.IsDir() {
		return "", fmt.Sprintf("code anchor %q references a directory, not a file", rawPath)
	}
	return resolved, ""
}

func verifyAnchor(a codeAnchor, canonWorkdir string, lineCountCache map[string]int) string {
	resolved, msg := verifyAnchorFile(a.path, canonWorkdir)
	if msg != "" {
		return msg
	}

	lineCount, cached := lineCountCache[resolved]
	if !cached {
		raw, err := readBoundedCheckFile(resolved, maxCheckFileBytes)
		if err != nil {
			return fmt.Sprintf("code anchor %q cannot be read: %v", a.path, err)
		}
		lineCount = countFileLines(raw)
		lineCountCache[resolved] = lineCount
	}

	if a.start < 1 || a.start > lineCount {
		return fmt.Sprintf("code anchor %s:%d out of bounds (file has %d lines)", a.path, a.start, lineCount)
	}
	if a.end > 0 {
		if a.end < a.start {
			return fmt.Sprintf("code anchor %s:%d-%d has inverted line range", a.path, a.start, a.end)
		}
		if a.end > lineCount {
			return fmt.Sprintf("code anchor %s:%d-%d out of bounds (file has %d lines)", a.path, a.start, a.end, lineCount)
		}
	}
	return ""
}

func countFileLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	count := bytes.Count(data, []byte{'\n'})
	if !bytes.HasSuffix(data, []byte{'\n'}) {
		count++
	}
	return count
}

func readBoundedCheckFile(filePath string, maxBytes int) ([]byte, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", filePath)
	}
	if info.Size() > int64(maxBytes) {
		return nil, fmt.Errorf("file %q exceeds max size of %d bytes", filePath, maxBytes)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max size of %d bytes", filePath, maxBytes)
	}
	return data, nil
}
