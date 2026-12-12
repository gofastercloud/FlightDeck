package acorn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxVerifierFileBytes  = 2 * 1024 * 1024
	defaultCmdTimeoutSecs = 30
)

var verifierSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, ".bsq": true,
	".agents": true, ".claude": true, ".lake": true, ".terraform": true,
	".venv": true, "dist": true, "build": true,
}

type verifierContext struct {
	canonWorkdir string
	files        []string
	fileCache    map[string]string
	lineCounts   map[string]int
	checkedFiles map[string]bool
	opts         VerifierOptions
}

// RunVerifier executes declarative 6-primitive verification rules and Layer-1
// commands from cfg against workdir, enforcing canonical symlink containment
// and bounded UTF-8 file reads.
func RunVerifier(workdir string, cfg VerifyConfig, opts VerifierOptions) (VerifierReport, error) {
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absWorkdir, err := filepath.Abs(trimmed)
	if err != nil {
		return VerifierReport{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	canonWorkdir, err := filepath.EvalSymlinks(absWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return VerifierReport{Passed: true}, nil
		}
		return VerifierReport{}, fmt.Errorf("canonicalise workdir %q: %w", absWorkdir, err)
	}
	info, err := os.Stat(canonWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return VerifierReport{Passed: true}, nil
		}
		return VerifierReport{}, err
	}
	if !info.IsDir() {
		return VerifierReport{Passed: true}, nil
	}

	skipSite := filepath.Base(canonWorkdir) != "_site" && !opts.IncludeRootDir && !rulesTargetSite(cfg.Rules)
	files, err := collectVerifierFiles(canonWorkdir, skipSite)
	if err != nil {
		return VerifierReport{}, err
	}

	vc := &verifierContext{
		canonWorkdir: canonWorkdir,
		files:        files,
		fileCache:    make(map[string]string),
		lineCounts:   make(map[string]int),
		checkedFiles: make(map[string]bool),
		opts:         opts,
	}

	var findings []VerifierFinding
	var skippedCmds []string

	for _, rule := range cfg.Rules {
		sev := normaliseSeverity(rule.Severity)
		switch rule.Type {
		case "file_exists":
			findings = append(findings, evalFileExists(vc, rule, sev)...)
		case "regex_rule":
			f, err := evalRegexRule(vc, rule, sev)
			if err != nil {
				return VerifierReport{}, fmt.Errorf("rule %q: %w", rule.Name, err)
			}
			findings = append(findings, f...)
		case "frontmatter_schema":
			f, err := evalFrontmatterSchema(vc, rule, sev)
			if err != nil {
				return VerifierReport{}, fmt.Errorf("rule %q: %w", rule.Name, err)
			}
			findings = append(findings, f...)
		case "markdown_hygiene":
			findings = append(findings, evalMarkdownHygiene(vc, rule, sev)...)
		case "json_schema":
			findings = append(findings, evalJSONSchema(vc, rule, sev)...)
		case "command_check":
			f, skipped := evalCommandCheck(vc, rule, sev)
			findings = append(findings, f...)
			if skipped != "" {
				skippedCmds = append(skippedCmds, skipped)
			}
		default:
			return VerifierReport{}, fmt.Errorf("unknown verifier rule type %q in rule %q", rule.Type, rule.Name)
		}
	}

	for _, cmd := range cfg.Layer1Commands {
		if isSelfAcornCheck(cmd) {
			continue
		}
		sev := normaliseSeverity(cmd.Severity)
		rule := VerifierRule{
			Name:           cmd.Name,
			Type:           "command_check",
			Severity:       sev,
			Command:        cmd.Command,
			Args:           cmd.Args,
			Optional:       cmd.Optional,
			SkipIfMissing:  cmd.SkipIfMissing,
			TimeoutSeconds: cmd.TimeoutSeconds,
			Globs:          cmd.Patterns,
		}
		f, skipped := evalCommandCheck(vc, rule, sev)
		findings = append(findings, f...)
		if skipped != "" {
			skippedCmds = append(skippedCmds, skipped)
		}
	}

	findings = dedupeSortFindings(findings)
	passed := true
	for _, f := range findings {
		if f.Severity == SeverityBlocking {
			passed = false
			break
		}
	}

	return VerifierReport{
		Passed:          passed,
		FilesChecked:    len(vc.checkedFiles),
		Findings:        findings,
		SkippedCommands: skippedCmds,
	}, nil
}

func collectVerifierFiles(canonWorkdir string, skipSite bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(canonWorkdir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			if verifierSkipDirs[d.Name()] {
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
			if p != canonWorkdir {
				if verifierSkipDirs[d.Name()] || (skipSite && d.Name() == "_site") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		rel, rErr := filepath.Rel(canonWorkdir, p)
		if rErr != nil {
			return rErr
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func rulesTargetSite(rules []VerifierRule) bool {
	for _, r := range rules {
		for _, g := range r.Globs {
			if strings.HasPrefix(g, "_site/") || g == "_site" {
				return true
			}
		}
		for _, p := range r.Paths {
			if strings.HasPrefix(p, "_site/") || p == "_site" {
				return true
			}
		}
		if strings.HasPrefix(r.WhenDirExists, "_site") {
			return true
		}
	}
	return false
}

func (vc *verifierContext) matchingFiles(globs, excludes []string) []string {
	var out []string
	for _, f := range vc.files {
		if len(globs) > 0 && !matchAnyGlob(f, globs) {
			continue
		}
		if len(excludes) > 0 && matchAnyGlob(f, excludes) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func (vc *verifierContext) readUTF8(relSlash string) (string, *VerifierFinding) {
	vc.checkedFiles[relSlash] = true
	if cached, ok := vc.fileCache[relSlash]; ok {
		return cached, nil
	}
	abs := filepath.Join(vc.canonWorkdir, filepath.FromSlash(relSlash))
	raw, err := readBoundedVerifierFile(abs, maxVerifierFileBytes)
	if err != nil {
		return "", &VerifierFinding{Severity: SeverityBlocking, File: relSlash, Line: 1, Rule: "read-file", Message: err.Error()}
	}
	if !utf8.Valid(raw) {
		return "", &VerifierFinding{Severity: SeverityBlocking, File: relSlash, Line: 1, Rule: "utf8", Message: "file is not valid UTF-8"}
	}
	norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
	vc.fileCache[relSlash] = norm
	return norm, nil
}

func readBoundedVerifierFile(filePath string, maxBytes int) ([]byte, error) {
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

// --- Primitive 1: file_exists ---

func evalFileExists(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) []VerifierFinding {
	if rule.WhenDirExists != "" {
		dirPath := filepath.Join(vc.canonWorkdir, filepath.FromSlash(rule.WhenDirExists))
		resolved, err := filepath.EvalSymlinks(dirPath)
		if err != nil || !pathWithinRoot(resolved, vc.canonWorkdir) {
			return nil
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil
		}
	}

	var findings []VerifierFinding
	msg := rule.Message
	for _, p := range rule.Paths {
		abs := filepath.Join(vc.canonWorkdir, filepath.FromSlash(p))
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil || !pathWithinRoot(resolved, vc.canonWorkdir) {
			m := msg
			if m == "" {
				m = fmt.Sprintf("required file %q is missing", p)
			}
			findings = append(findings, VerifierFinding{Severity: sev, File: p, Line: 1, Rule: rule.Name, Message: m})
			continue
		}
		if rule.NonEmpty {
			content, f := vc.readUTF8(p)
			if f != nil {
				findings = append(findings, *f)
				continue
			}
			if strings.TrimSpace(content) == "" {
				m := msg
				if m == "" {
					m = fmt.Sprintf("required file %q is empty", p)
				}
				findings = append(findings, VerifierFinding{Severity: sev, File: p, Line: 1, Rule: rule.Name, Message: m})
			}
		}
	}

	if len(rule.Globs) > 0 && rule.MinCount > 0 {
		matched := vc.matchingFiles(rule.Globs, rule.ExcludeGlobs)
		count := 0
		for _, f := range matched {
			if rule.NonEmpty {
				content, ff := vc.readUTF8(f)
				if ff != nil || strings.TrimSpace(content) == "" {
					continue
				}
			}
			count++
		}
		if count < rule.MinCount {
			target := strings.TrimSuffix(strings.Split(rule.Globs[0], "*")[0], "/")
			if target == "" {
				target = "."
			}
			m := msg
			if m == "" {
				m = fmt.Sprintf("expected at least %d file(s) matching %v, found %d", rule.MinCount, rule.Globs, count)
			}
			findings = append(findings, VerifierFinding{Severity: sev, File: target, Line: 1, Rule: rule.Name, Message: m})
		}
	}
	return findings
}

// --- Primitive 2: regex_rule ---

func evalRegexRule(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) ([]VerifierFinding, error) {
	patRe, err := regexp.Compile(rule.Pattern)
	if err != nil {
		return nil, fmt.Errorf("compile pattern %q: %w", rule.Pattern, err)
	}
	var matchPatRe, forbidPatRe, whenRe, unlessRe, reqPrevRe *regexp.Regexp
	if rule.MatchPattern != "" {
		if matchPatRe, err = regexp.Compile(rule.MatchPattern); err != nil {
			return nil, fmt.Errorf("compile match_pattern: %w", err)
		}
	}
	if rule.ForbidMatchPattern != "" {
		if forbidPatRe, err = regexp.Compile(rule.ForbidMatchPattern); err != nil {
			return nil, fmt.Errorf("compile forbid_match_pattern: %w", err)
		}
	}
	if rule.WhenContentMatches != "" {
		if whenRe, err = regexp.Compile(rule.WhenContentMatches); err != nil {
			return nil, fmt.Errorf("compile when_content_matches: %w", err)
		}
	}
	if rule.UnlessContentMatches != "" {
		if unlessRe, err = regexp.Compile(rule.UnlessContentMatches); err != nil {
			return nil, fmt.Errorf("compile unless_content_matches: %w", err)
		}
	}
	if rule.RequireOnSameOrPrevLine != "" {
		if reqPrevRe, err = regexp.Compile(rule.RequireOnSameOrPrevLine); err != nil {
			return nil, fmt.Errorf("compile require_on_same_or_prev_line: %w", err)
		}
	}
	var lastForbid []*regexp.Regexp
	for _, p := range rule.LastMatchForbid {
		r, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("compile last_match_forbid %q: %w", p, err)
		}
		lastForbid = append(lastForbid, r)
	}

	var findings []VerifierFinding
	for _, f := range vc.matchingFiles(rule.Globs, rule.ExcludeGlobs) {
		content, ff := vc.readUTF8(f)
		if ff != nil {
			findings = append(findings, *ff)
			continue
		}
		scan := content
		if rule.StripHTMLComments {
			scan = stripHTMLCommentsKeepLines(scan)
		}
		if whenRe != nil && !whenRe.MatchString(scan) {
			continue
		}
		if unlessRe != nil && unlessRe.MatchString(scan) {
			continue
		}

		if rule.WholeFile {
			findings = append(findings, evalWholeFileRegex(f, scan, rule, sev, patRe, matchPatRe)...)
			continue
		}

		lines := strings.Split(scan, "\n")
		foundAny := false
		lastVal := ""
		lastLine := 1
		matchCount := 0

		for idx, line := range lines {
			lineNo := idx + 1
			trimmed := strings.TrimSpace(line)
			if hasAnyPrefix(trimmed, rule.IgnoreCommentPrefixes) {
				continue
			}

			if matchPatRe != nil || forbidPatRe != nil {
				for _, m := range patRe.FindAllStringSubmatch(line, -1) {
					tok := m[0]
					if len(m) > 1 {
						tok = lastNonEmptySubmatch(m[1:])
					}
					tok = strings.TrimRight(strings.TrimSpace(tok), ".,;:)]}\"'")
					if tok == "" || (rule.AllowPlaceholders && isPlaceholderVal(tok)) {
						continue
					}
					if (matchPatRe != nil && !matchPatRe.MatchString(tok)) || (forbidPatRe != nil && forbidPatRe.MatchString(tok)) {
						findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, fmt.Sprintf("disallowed match %q", tok))})
					}
				}
				continue
			}

			if len(lastForbid) > 0 {
				if m := patRe.FindStringSubmatch(line); len(m) > 0 {
					foundAny = true
					lastVal = m[0]
					if len(m) > 1 {
						lastVal = strings.TrimSpace(lastNonEmptySubmatch(m[1:]))
					}
					lastLine = lineNo
				}
				continue
			}

			if rule.MaxMatches > 0 {
				if patRe.MatchString(line) {
					matchCount++
					if matchCount > rule.MaxMatches {
						findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, "exceeds maximum allowed matches")})
					}
				}
				continue
			}

			if rule.Mode == "require" {
				if patRe.MatchString(line) {
					foundAny = true
				}
				continue
			}

			// Default: mode == "forbid"
			if m := patRe.FindStringSubmatch(line); len(m) > 0 {
				if rule.AllowPlaceholders {
					val := m[0]
					if len(m) > 1 {
						val = lastNonEmptySubmatch(m[1:])
					}
					val = strings.Trim(strings.TrimSuffix(strings.TrimSpace(val), ","), `"'`)
					if val == "" || isPlaceholderVal(val) {
						continue
					}
				}
				if reqPrevRe != nil {
					ok := reqPrevRe.MatchString(line) || (idx > 0 && reqPrevRe.MatchString(lines[idx-1]))
					if ok {
						continue
					}
				}
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, "forbidden pattern matched")})
			}
		}

		if rule.Mode == "require" && !foundAny {
			findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: ruleMessage(rule, "required pattern not found")})
		}
		if len(lastForbid) > 0 && lastVal != "" {
			for _, fr := range lastForbid {
				if fr.MatchString(lastVal) {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lastLine, Rule: rule.Name, Message: ruleMessage(rule, fmt.Sprintf("final match %q is forbidden", lastVal))})
					break
				}
			}
		}
	}
	return findings, nil
}

func evalWholeFileRegex(file, content string, rule VerifierRule, sev VerifierSeverity, patRe, matchPatRe *regexp.Regexp) []VerifierFinding {
	var findings []VerifierFinding
	if matchPatRe != nil {
		for _, loc := range patRe.FindAllStringIndex(content, -1) {
			snippet := content[loc[0]:loc[1]]
			if !matchPatRe.MatchString(snippet) {
				lineNo := 1 + strings.Count(content[:loc[0]], "\n")
				findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, "matched element missing required pattern")})
			}
		}
		return findings
	}
	if rule.MaxMatches > 0 {
		locs := patRe.FindAllStringIndex(content, -1)
		for i := rule.MaxMatches; i < len(locs); i++ {
			lineNo := 1 + strings.Count(content[:locs[i][0]], "\n")
			findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, "exceeds maximum allowed matches")})
		}
		return findings
	}
	if rule.Mode == "require" && !patRe.MatchString(content) {
		findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: rule.Name, Message: ruleMessage(rule, "required pattern not found")})
	} else if rule.Mode == "forbid" {
		if loc := patRe.FindStringIndex(content); loc != nil {
			lineNo := 1 + strings.Count(content[:loc[0]], "\n")
			findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: lineNo, Rule: rule.Name, Message: ruleMessage(rule, "forbidden pattern matched")})
		}
	}
	return findings
}

// --- Primitive 3: frontmatter_schema ---

func evalFrontmatterSchema(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) ([]VerifierFinding, error) {
	var fnRe *regexp.Regexp
	if rule.FilenameRegex != "" {
		var err error
		if fnRe, err = regexp.Compile(rule.FilenameRegex); err != nil {
			return nil, fmt.Errorf("compile filename_regex: %w", err)
		}
	}
	ignored := make(map[string]bool, len(rule.IgnoreFilenames))
	for _, n := range rule.IgnoreFilenames {
		ignored[strings.ToLower(n)] = true
	}

	var findings []VerifierFinding
	for _, f := range vc.matchingFiles(rule.Globs, rule.ExcludeGlobs) {
		base := filepath.Base(f)
		if ignored[strings.ToLower(base)] {
			continue
		}
		content, ff := vc.readUTF8(f)
		if ff != nil {
			findings = append(findings, *ff)
			continue
		}
		if fnRe != nil && !fnRe.MatchString(base) {
			findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("filename %q does not match %s", base, rule.FilenameRegex)})
		}

		scalars, lists, fieldLines, body, hasFM, fmErr := parseGenericFrontmatter(content)
		if fmErr != nil {
			findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmErr.Error()})
			continue
		}
		if !hasFM {
			if rule.Required {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: "missing YAML (---) or TOML (+++) frontmatter"})
			}
			continue
		}

		if rule.IDPrefixFromFilename && rule.IDField != "" {
			if exp := expectedIDPrefix(base); exp != "" {
				if got := scalars[strings.ToLower(rule.IDField)]; got != "" && got != exp {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("frontmatter %s %q does not match filename prefix %q", rule.IDField, got, exp)})
				}
			}
		}

		for _, req := range rule.RequiredFields {
			k := strings.ToLower(req)
			if strings.TrimSpace(scalars[k]) == "" && len(lists[k]) == 0 {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("missing required frontmatter field %q", req)})
			}
		}
		for _, reqList := range rule.NonEmptyListFields {
			k := strings.ToLower(reqList)
			if !hasNonEmptyStr(lists[k]) && strings.TrimSpace(scalars[k]) == "" {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("missing required non-empty list field %q", reqList)})
			}
		}
		for field, allowed := range rule.Enums {
			k := strings.ToLower(field)
			val := strings.ToLower(strings.TrimSpace(scalars[k]))
			if val == "" {
				continue
			}
			if !containsFold(allowed, val) {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: maxInt(fieldLines[k], 1), Rule: rule.Name, Message: fmt.Sprintf("invalid %s %q (allowed: %s)", field, scalars[k], strings.Join(allowed, ", "))})
			}
		}
		for _, df := range rule.DateFields {
			k := strings.ToLower(df)
			val := strings.TrimSpace(scalars[k])
			if val != "" && !isValidFlexDate(val) {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: maxInt(fieldLines[k], 1), Rule: rule.Name, Message: fmt.Sprintf("invalid %s %q (expected YYYY-MM-DD or RFC3339)", df, val)})
			}
		}
		for _, af := range rule.AdvisoryTrueFields {
			k := strings.ToLower(af)
			if strings.EqualFold(strings.TrimSpace(scalars[k]), "true") {
				findings = append(findings, VerifierFinding{Severity: SeverityAdvisory, File: f, Line: maxInt(fieldLines[k], 1), Rule: rule.Name, Message: fmt.Sprintf("document is marked %s: true", af)})
			}
		}

		if rule.CheckBackfill {
			src := strings.ToLower(scalars["source"])
			inf := strings.ToLower(scalars["inferred"])
			if inf == "true" || src == "backfill" {
				if src != "backfill" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: `backfill document must set "source: backfill"`})
				}
				if inf != "true" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: `backfill document must set "inferred: true"`})
				}
				conf := strings.ToLower(scalars["confidence"])
				if conf != "high" && conf != "medium" && conf != "low" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("backfill document has invalid or missing confidence %q", scalars["confidence"])})
				}
				if !hasNonEmptyStr(lists["evidence"]) && strings.TrimSpace(scalars["evidence"]) == "" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: `backfill document must include non-empty "evidence" anchors`})
				}
				if strings.ToLower(scalars["status"]) != "proposed" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf(`backfill document must have status "proposed" (got %q)`, scalars["status"])})
				}
			}
		}

		if rule.CheckEvidenceAnchors {
			evItems := lists["evidence"]
			if len(evItems) == 0 && scalars["evidence"] != "" {
				evItems = []string{scalars["evidence"]}
			}
			for _, ev := range evItems {
				for _, a := range extractCodeAnchors(ev, true) {
					if msg := vc.verifyCodeAnchor(a); msg != "" {
						findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: msg})
					}
				}
			}
			if rule.CheckCodeAnchors && body != "" {
				for _, line := range strings.Split(body, "\n") {
					for _, a := range extractCodeAnchors(line, false) {
						if msg := vc.verifyCodeAnchor(a); msg != "" {
							findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: msg})
						}
					}
				}
			}
		}
	}
	return findings, nil
}

// --- Primitive 4: markdown_hygiene ---

func evalMarkdownHygiene(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) []VerifierFinding {
	var findings []VerifierFinding
	for _, f := range vc.matchingFiles(rule.Globs, rule.ExcludeGlobs) {
		content, ff := vc.readUTF8(f)
		if ff != nil {
			findings = append(findings, *ff)
			continue
		}
		ext := strings.ToLower(filepath.Ext(f))
		if ext == ".mmd" && rule.CheckMermaid {
			findings = append(findings, checkMermaidContent(f, 1, content, rule.Name, sev)...)
			continue
		}
		if (ext == ".html" || ext == ".htm") && (rule.CheckHTMLLinks || rule.CheckHeadingOrder) {
			findings = append(findings, checkHTMLHygiene(vc, f, content, rule, sev)...)
			continue
		}

		lines := strings.Split(content, "\n")
		startIdx := 0
		if rule.SkipFrontmatter {
			startIdx = skipFrontmatterOffset(lines)
		}

		inFence := false
		fenceChar := byte(0)
		fenceTicks := 0
		fenceLine := 0
		isMermaid := false
		var mermaidLines []string
		h1Count := 0
		fileDir := filepath.Dir(filepath.Join(vc.canonWorkdir, filepath.FromSlash(f)))

		secLine := make(map[string]int)
		secBody := make(map[string]bool)
		curSec := ""

		for i := startIdx; i < len(lines); i++ {
			lineNo := i + 1
			rawLine := lines[i]
			trimmed := strings.TrimSpace(rawLine)

			if len(trimmed) >= 3 && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
				ch := trimmed[0]
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceTicks = countLeadingByte(trimmed, ch)
					fenceLine = lineNo
					lang := strings.ToLower(strings.TrimSpace(trimmed[fenceTicks:]))
					isMermaid = ch == '`' && lang == "mermaid"
					mermaidLines = mermaidLines[:0]
					continue
				}
				if ch == fenceChar && isClosingCharFence(trimmed, ch, fenceTicks) {
					if isMermaid && rule.CheckMermaid {
						findings = append(findings, checkMermaidContent(f, fenceLine+1, strings.Join(mermaidLines, "\n"), rule.Name, sev)...)
					}
					inFence = false
					isMermaid = false
					fenceLine = 0
					continue
				}
			}
			if inFence {
				if isMermaid {
					mermaidLines = append(mermaidLines, rawLine)
				}
				continue
			}

			if lvl, hText, ok := parseMarkdownATXHeading(trimmed); ok {
				if rule.CheckEmptyHeadings && hText == "" {
					findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: "empty markdown heading"})
				} else if rule.SingleH1 && lvl == 1 {
					h1Count++
					if h1Count > 1 {
						findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: "multiple H1 headings in a single document"})
					}
				}
				if len(rule.RequiredSections) > 0 && hText != "" {
					curSec = normaliseSectionKey(hText)
					if _, exists := secLine[curSec]; !exists {
						secLine[curSec] = lineNo
					}
				}
			} else if curSec != "" && trimmed != "" && !strings.HasPrefix(trimmed, "<!--") {
				secBody[curSec] = true
			}

			if rule.CheckRelativeLinks {
				cleaned := mdInlineCodeRe.ReplaceAllString(rawLine, "")
				for _, m := range mdLinkRe.FindAllStringSubmatch(cleaned, -1) {
					if len(m) >= 2 {
						if msg := checkRelLink(vc.canonWorkdir, fileDir, m[1]); msg != "" {
							findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: msg})
						}
					}
				}
			}
			if rule.CheckCodeAnchors {
				for _, a := range extractCodeAnchors(rawLine, rule.IncludePlainAnchors) {
					if msg := vc.verifyCodeAnchor(a); msg != "" {
						findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: lineNo, Rule: rule.Name, Message: msg})
					}
				}
			}
		}

		if inFence && rule.CheckFences {
			findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: fenceLine, Rule: rule.Name, Message: "unclosed fenced code block"})
		}
		for _, req := range rule.RequiredSections {
			k := normaliseSectionKey(req)
			ln, ok := secLine[k]
			if !ok {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("missing required section %q", req)})
			} else if !secBody[k] {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: ln, Rule: rule.Name, Message: fmt.Sprintf("section %q must have a non-empty body", req)})
			}
		}
	}
	return findings
}

// --- Primitive 5: json_schema ---

func evalJSONSchema(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) []VerifierFinding {
	var findings []VerifierFinding
	for _, f := range vc.matchingFiles(rule.Globs, rule.ExcludeGlobs) {
		content, ff := vc.readUTF8(f)
		if ff != nil {
			findings = append(findings, *ff)
			continue
		}
		data := []byte(content)
		if rule.AllowJSONC {
			data = stripJSONC(data)
		}
		var raw any
		if err := json.Unmarshal(data, &raw); err != nil {
			findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("invalid JSON: %v", err)})
			continue
		}
		for _, dotPath := range rule.RequiredPaths {
			if !hasJSONDotPath(raw, dotPath) {
				findings = append(findings, VerifierFinding{Severity: sev, File: f, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("missing required JSON path %q", dotPath)})
			}
		}
		if rule.CheckSARIF {
			findings = append(findings, validateSARIFDoc(vc, f, raw, rule.Name, sev)...)
		}
	}
	return findings
}

// --- Primitive 6: command_check ---

func evalCommandCheck(vc *verifierContext, rule VerifierRule, sev VerifierSeverity) ([]VerifierFinding, string) {
	if vc.opts.SkipCommands {
		return nil, rule.Name
	}
	if rule.WhenPathExists != "" {
		p := filepath.Join(vc.canonWorkdir, filepath.FromSlash(rule.WhenPathExists))
		if _, err := os.Stat(p); err != nil {
			return nil, ""
		}
	}
	if rule.RequiresPreview {
		siteIdx := filepath.Join(vc.canonWorkdir, "site", "index.html")
		_, err := os.Stat(siteIdx)
		if strings.TrimSpace(vc.opts.PreviewURL) == "" && strings.TrimSpace(vc.opts.PreviewCmd) == "" && err != nil {
			return nil, ""
		}
	}

	var matchedArgs []string
	if len(rule.ArgGlobs) > 0 {
		matchedArgs = vc.matchingFiles(rule.ArgGlobs, rule.ExcludeGlobs)
		if len(matchedArgs) == 0 {
			return nil, ""
		}
	} else if len(rule.Globs) > 0 && len(vc.matchingFiles(rule.Globs, rule.ExcludeGlobs)) == 0 {
		return nil, ""
	}

	lookPath := vc.opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	bin, err := lookPath(rule.Command)
	if err != nil || bin == "" {
		if rule.Optional || rule.SkipIfMissing {
			return nil, rule.Name
		}
		return []VerifierFinding{{Severity: sev, File: ".", Line: 1, Rule: rule.Name, Message: fmt.Sprintf("required command %q not found in PATH", rule.Command)}}, ""
	}

	args := append([]string(nil), rule.Args...)
	var cleanupFiles []string
	defer func() {
		for _, p := range cleanupFiles {
			_ = os.Remove(p)
		}
	}()
	for i, a := range args {
		if strings.HasPrefix(a, "scripts/") {
			resolved, tmp, ok := resolveCartridgeScript(vc.canonWorkdir, vc.opts.CartridgeDir, a)
			if ok {
				args[i] = resolved
				if tmp {
					cleanupFiles = append(cleanupFiles, resolved)
				}
			}
		}
	}
	args = append(args, matchedArgs...)

	timeout := vc.opts.CommandTimeout
	if rule.TimeoutSeconds > 0 {
		timeout = time.Duration(rule.TimeoutSeconds) * time.Second
	}
	if timeout <= 0 {
		timeout = defaultCmdTimeoutSecs * time.Second
	}

	runCmd := vc.opts.CommandRunner
	if runCmd == nil {
		runCmd = func(ctx context.Context, dir, b string, a ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, b, a...)
			cmd.Dir = dir
			return cmd.CombinedOutput()
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, runErr := runCmd(ctx, vc.canonWorkdir, bin, args...)
	if parsed, ok := parseJSONCommandFindings(out); ok {
		return parsed, ""
	}
	if runErr != nil {
		if (rule.Optional || rule.SkipIfMissing) && isMissingNodeModuleErr(out) {
			return nil, rule.Name
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = runErr.Error()
		}
		if first, _, cut := strings.Cut(msg, "\n"); cut {
			msg = strings.TrimSpace(first)
		}
		file := "."
		if len(matchedArgs) > 0 {
			file = matchedArgs[0]
		}
		return []VerifierFinding{{Severity: sev, File: file, Line: 1, Rule: rule.Name, Message: fmt.Sprintf("%s failed: %s", rule.Command, msg)}}, ""
	}
	return nil, ""
}

func resolveCartridgeScript(canonWorkdir, cartridgeDir, relScript string) (string, bool, bool) {
	local := filepath.Join(canonWorkdir, filepath.FromSlash(relScript))
	if _, err := os.Stat(local); err == nil {
		return local, false, true
	}
	if cartridgeDir != "" {
		cand := filepath.Join(cartridgeDir, filepath.FromSlash(relScript))
		if _, err := os.Stat(cand); err == nil {
			return cand, false, true
		}
	}
	data, err := fs.ReadFile(DefaultBuiltinFS(), filepath.ToSlash(filepath.Join("visual-reviewer", relScript)))
	if err != nil {
		return "", false, false
	}
	tmp, err := os.CreateTemp("", "bsq-script-*.mjs")
	if err != nil {
		return "", false, false
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", false, false
	}
	_ = tmp.Close()
	return tmp.Name(), true, true
}

func parseJSONCommandFindings(out []byte) ([]VerifierFinding, bool) {
	trimmed := bytes.TrimSpace(out)
	if !bytes.HasPrefix(trimmed, []byte("{")) {
		return nil, false
	}
	var payload struct {
		Findings []struct {
			Severity string `json:"severity"`
			File     string `json:"file"`
			Line     int    `json:"line"`
			Rule     string `json:"rule"`
			Message  string `json:"message"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, false
	}
	outFindings := make([]VerifierFinding, 0, len(payload.Findings))
	for _, f := range payload.Findings {
		sev := SeverityBlocking
		if strings.EqualFold(f.Severity, "advisory") {
			sev = SeverityAdvisory
		}
		ln := f.Line
		if ln < 1 {
			ln = 1
		}
		outFindings = append(outFindings, VerifierFinding{Severity: sev, File: f.File, Line: ln, Rule: f.Rule, Message: f.Message})
	}
	return outFindings, true
}

func isMissingNodeModuleErr(out []byte) bool {
	s := string(out)
	return strings.Contains(s, "ERR_MODULE_NOT_FOUND") || strings.Contains(s, "Cannot find package") || strings.Contains(s, "Cannot find module")
}

func isSelfAcornCheck(cmd Layer1Command) bool {
	return cmd.Command == "bsq" && len(cmd.Args) >= 2 && cmd.Args[0] == "acorn" && cmd.Args[1] == "check"
}

// --- Shared Helpers ---

func matchAnyGlob(path string, globs []string) bool {
	for _, g := range globs {
		if globMatch(g, path) {
			return true
		}
	}
	return false
}

func globMatch(pattern, path string) bool {
	patSegs := strings.Split(filepath.ToSlash(pattern), "/")
	pathSegs := strings.Split(filepath.ToSlash(path), "/")
	return matchSegments(patSegs, pathSegs)
}

func matchSegments(pat, path []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(path); i++ {
				if matchSegments(pat[1:], path[i:]) {
					return true
				}
			}
			return false
		}
		if len(path) == 0 {
			return false
		}
		ok, err := filepath.Match(pat[0], path[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		path = path[1:]
	}
	return len(path) == 0
}

func ruleMessage(rule VerifierRule, fallback string) string {
	if rule.Message != "" {
		return rule.Message
	}
	return fallback
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func lastNonEmptySubmatch(groups []string) string {
	for i := len(groups) - 1; i >= 0; i-- {
		if strings.TrimSpace(groups[i]) != "" {
			return groups[i]
		}
	}
	return ""
}

func isPlaceholderVal(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	lower := strings.ToLower(v)
	switch lower {
	case "null", "true", "false", "none", "redacted", "example", "changeme", "todo":
		return true
	}
	if strings.Contains(v, "${{") || strings.Contains(v, "${") || strings.HasPrefix(v, "$") {
		return true
	}
	if strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") {
		return true
	}
	for _, p := range []string{"var.", "local.", "data.", "secrets.", "arn:", "ssm:", "secretsmanager:"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func stripHTMLCommentsKeepLines(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end == -1 {
				for j := i; j < len(s); j++ {
					if s[j] == '\n' {
						out.WriteByte('\n')
					}
				}
				break
			}
			chunk := s[i : i+4+end+3]
			for j := 0; j < len(chunk); j++ {
				if chunk[j] == '\n' {
					out.WriteByte('\n')
				}
			}
			i += 4 + end + 3
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// --- Frontmatter Helpers ---

func parseGenericFrontmatter(content string) (map[string]string, map[string][]string, map[string]int, string, bool, error) {
	lines := strings.Split(strings.TrimPrefix(content, "\xef\xbb\xbf"), "\n")
	startIdx := 0
	for startIdx < len(lines) && strings.TrimSpace(lines[startIdx]) == "" {
		startIdx++
	}
	if startIdx >= len(lines) {
		return nil, nil, nil, content, false, nil
	}
	first := strings.TrimSpace(lines[startIdx])
	if first != "---" && first != "+++" {
		return nil, nil, nil, content, false, nil
	}
	isYAML := first == "---"
	endIdx := -1
	for i := startIdx + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if (isYAML && (t == "---" || t == "...")) || (!isYAML && t == "+++") {
			endIdx = i
			break
		}
	}
	if endIdx == -1 {
		return nil, nil, nil, "", true, fmt.Errorf("unclosed frontmatter")
	}

	scalars := make(map[string]string)
	lists := make(map[string][]string)
	fieldLines := make(map[string]int)
	delim := ":"
	if !isYAML {
		delim = "="
	}
	curListKey := ""
	for i := startIdx + 1; i < endIdx; i++ {
		rawLine := lines[i]
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if isYAML && strings.HasPrefix(trimmed, "-") && (len(trimmed) == 1 || trimmed[1] == ' ' || trimmed[1] == '\t') {
			if curListKey != "" {
				item := unquoteScalar(strings.TrimSpace(trimmed[1:]))
				if item != "" {
					lists[curListKey] = append(lists[curListKey], item)
				}
			}
			continue
		}
		if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
			continue
		}
		idx := strings.Index(trimmed, delim)
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		valRaw := strings.TrimSpace(trimmed[idx+1:])
		fieldLines[key] = i + 1
		if valRaw == "" && isYAML {
			curListKey = key
			continue
		}
		curListKey = ""
		if strings.HasPrefix(valRaw, "[") && strings.HasSuffix(valRaw, "]") {
			lists[key] = parseInlineList(valRaw)
			continue
		}
		scalars[key] = stripInlineComment(valRaw)
	}
	body := ""
	if endIdx+1 < len(lines) {
		body = strings.Join(lines[endIdx+1:], "\n")
	}
	return scalars, lists, fieldLines, body, true, nil
}

func skipFrontmatterOffset(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	first := strings.TrimSpace(lines[0])
	if first != "---" && first != "+++" {
		return 0
	}
	isYAML := first == "---"
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if (isYAML && (t == "---" || t == "...")) || (!isYAML && t == "+++") {
			return i + 1
		}
	}
	return 0
}

func unquoteScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func stripInlineComment(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return val[1 : len(val)-1]
	}
	if idx := strings.Index(val, " #"); idx >= 0 {
		val = strings.TrimSpace(val[:idx])
	}
	return unquoteScalar(val)
}

func parseInlineList(raw string) []string {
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
			if t := strings.TrimSpace(cur.String()); t != "" {
				items = append(items, t)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		items = append(items, t)
	}
	return items
}

func expectedIDPrefix(baseName string) string {
	parts := strings.SplitN(baseName, "-", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "-" + parts[1]
}

var flexDateLayouts = []string{
	"2006-01-02", time.RFC3339, time.RFC3339Nano,
	"2006-01-02T15:04:05", "2006-01-02 15:04:05",
	"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 MST",
}

func isValidFlexDate(s string) bool {
	for _, l := range flexDateLayouts {
		if _, err := time.Parse(l, s); err == nil {
			return true
		}
	}
	return false
}

// --- Markdown, Mermaid, HTML, Anchor & Link Helpers ---

var (
	mdInlineCodeRe   = regexp.MustCompile("`[^`]*`")
	mdLinkRe         = regexp.MustCompile(`!?\[[^\]]*\]\(([^)]+)\)`)
	vBacktickAncRe   = regexp.MustCompile("`([^`\\s]+?):(\\d+)(?:-(\\d+))?`")
	vMarkdownAncRe   = regexp.MustCompile(`\[[^\]]*\]\(([^()\s]+?)#L(\d+)(?:-L?(\d+))?\)`)
	vPlainAncRe      = regexp.MustCompile(`([^\s` + "`" + `"'\(\)\[\],;<>]+?):(\d+)(?:-(\d+))?`)
	vMermaidSeqRe    = regexp.MustCompile(`^(?:loop|alt|opt|par|critical|break|rect|box)\b`)
	vMermaidEmptyRe  = regexp.MustCompile(`(?:-->|---|-.->|-.-|==>|===|-->>|->>)\|\s*\|`)
	vSecHeadingRe    = regexp.MustCompile(`^(?:\d+[.)]\s*)?(.+?)\s*:?\s*$`)
	vHTMLTagRe       = regexp.MustCompile(`(?is)<(/?)([a-z][a-z0-9]*)([^>]*)>`)
	vHTMLAttrRe      = regexp.MustCompile(`(?is)\b(href|src)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	vValidMermaidHdr = map[string]bool{
		"flowchart": true, "graph": true, "sequencediagram": true,
		"statediagram-v2": true, "statediagram": true, "classdiagram": true,
		"erdiagram": true, "c4context": true, "c4container": true,
		"c4component": true, "c4deployment": true,
	}
	vKnownExts = map[string]bool{
		".go": true, ".py": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true,
		".rs": true, ".java": true, ".rb": true, ".sh": true, ".md": true, ".json": true,
		".yaml": true, ".yml": true, ".toml": true, ".sql": true, ".tf": true, ".mmd": true,
		".sarif": true, ".css": true, ".html": true, ".txt": true, ".mod": true,
	}
)

type vAnchor struct {
	path  string
	start int
	end   int
}

func extractCodeAnchors(line string, includePlain bool) []vAnchor {
	var out []vAnchor
	seen := make(map[vAnchor]bool)
	add := func(p, sStr, eStr string) {
		if p == "" || strings.Contains(p, "://") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "#") {
			return
		}
		if !strings.Contains(p, "/") && !vKnownExts[strings.ToLower(filepath.Ext(p))] {
			return
		}
		st, err := strconv.Atoi(sStr)
		if err != nil {
			return
		}
		en := 0
		if eStr != "" {
			if en, err = strconv.Atoi(eStr); err != nil {
				return
			}
		}
		a := vAnchor{path: p, start: st, end: en}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for _, m := range vBacktickAncRe.FindAllStringSubmatch(line, -1) {
		add(m[1], m[2], m[3])
	}
	for _, m := range vMarkdownAncRe.FindAllStringSubmatch(line, -1) {
		add(m[1], m[2], m[3])
	}
	if includePlain {
		for _, m := range vPlainAncRe.FindAllStringSubmatch(line, -1) {
			add(m[1], m[2], m[3])
		}
	}
	return out
}

func (vc *verifierContext) verifyCodeAnchor(a vAnchor) string {
	resolved, msg := verifyRepoFile(a.path, vc.canonWorkdir)
	if msg != "" {
		return msg
	}
	lc, ok := vc.lineCounts[resolved]
	if !ok {
		raw, err := readBoundedVerifierFile(resolved, maxVerifierFileBytes)
		if err != nil {
			return fmt.Sprintf("code anchor %q cannot be read: %v", a.path, err)
		}
		lc = bytes.Count(raw, []byte{'\n'})
		if len(raw) > 0 && !bytes.HasSuffix(raw, []byte{'\n'}) {
			lc++
		}
		vc.lineCounts[resolved] = lc
	}
	if a.start < 1 || a.start > lc {
		return fmt.Sprintf("code anchor %s:%d out of bounds (file has %d lines)", a.path, a.start, lc)
	}
	if a.end > 0 {
		if a.end < a.start {
			return fmt.Sprintf("code anchor %s:%d-%d has inverted line range", a.path, a.start, a.end)
		}
		if a.end > lc {
			return fmt.Sprintf("code anchor %s:%d-%d out of bounds (file has %d lines)", a.path, a.start, a.end, lc)
		}
	}
	return ""
}

func verifyRepoFile(rawPath, canonWorkdir string) (string, string) {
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
		return "", fmt.Sprintf("code anchor %q references missing file", rawPath)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || !pathWithinRoot(resolved, canonWorkdir) {
		return "", fmt.Sprintf("code anchor %q escapes repository root via symlink", rawPath)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if info, err = os.Stat(resolved); err != nil {
			return "", fmt.Sprintf("code anchor %q cannot be stated", rawPath)
		}
	}
	if info.IsDir() {
		return "", fmt.Sprintf("code anchor %q references a directory, not a file", rawPath)
	}
	return resolved, ""
}

func checkRelLink(canonWorkdir, fileDir, rawTarget string) string {
	t := strings.TrimSpace(rawTarget)
	if strings.HasPrefix(t, "<") {
		if end := strings.Index(t, ">"); end > 1 {
			t = strings.TrimSpace(t[1:end])
		}
	} else if idx := strings.IndexAny(t, " \t"); idx > 0 {
		t = t[:idx]
	}
	t = strings.Trim(t, "<>")
	if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
		return ""
	}
	lower := strings.ToLower(t)
	for _, s := range []string{"http://", "https://", "mailto:", "tel:", "data:", "blob:", "javascript:"} {
		if strings.HasPrefix(lower, s) {
			return ""
		}
	}
	if idx := strings.IndexAny(t, "?#"); idx >= 0 {
		t = t[:idx]
	}
	if t = strings.TrimSpace(t); t == "" {
		return ""
	}
	cand := filepath.Join(fileDir, filepath.FromSlash(t))
	if strings.HasPrefix(t, "/") {
		cand = filepath.Join(canonWorkdir, filepath.FromSlash(strings.TrimPrefix(t, "/")))
	}
	cand = filepath.Clean(cand)
	if !pathWithinRoot(cand, canonWorkdir) {
		return fmt.Sprintf("relative link %q escapes repository root", rawTarget)
	}
	resolved, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return fmt.Sprintf("broken relative link %q", rawTarget)
	}
	if !pathWithinRoot(resolved, canonWorkdir) {
		return fmt.Sprintf("relative link %q escapes repository root via symlink", rawTarget)
	}
	return ""
}

func checkHTMLHygiene(vc *verifierContext, file, content string, rule VerifierRule, sev VerifierSeverity) []VerifierFinding {
	stripped := stripHTMLCommentsKeepLines(content)
	var findings []VerifierFinding
	fileDir := filepath.Dir(filepath.Join(vc.canonWorkdir, filepath.FromSlash(file)))
	prevLvl := 0

	for _, loc := range vHTMLTagRe.FindAllStringSubmatchIndex(stripped, -1) {
		lineNo := 1 + strings.Count(stripped[:loc[0]], "\n")
		isEnd := loc[2] != loc[3]
		tag := strings.ToLower(stripped[loc[4]:loc[5]])
		attrs := stripped[loc[6]:loc[7]]
		if isEnd {
			continue
		}
		if rule.CheckHeadingOrder && len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6' {
			lvl := int(tag[1] - '0')
			if prevLvl > 0 && lvl > prevLvl+1 {
				findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: lineNo, Rule: rule.Name, Message: fmt.Sprintf("heading level skipped from <h%d> to <h%d>", prevLvl, lvl)})
			}
			prevLvl = lvl
		}
		if rule.CheckHTMLLinks && (tag == "a" || tag == "img" || tag == "link" || tag == "script" || tag == "source") {
			for _, am := range vHTMLAttrRe.FindAllStringSubmatch(attrs, -1) {
				val := lastNonEmptySubmatch(am[2:])
				if msg := checkRelLink(vc.canonWorkdir, fileDir, val); msg != "" {
					findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: lineNo, Rule: rule.Name, Message: msg})
				}
			}
		}
	}
	return findings
}

func checkMermaidContent(relFile string, baseLine int, content, ruleName string, sev VerifierSeverity) []VerifierFinding {
	lines := strings.Split(content, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start < len(lines) && strings.TrimSpace(lines[start]) == "---" {
		endFM := -1
		for i := start + 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				endFM = i
				break
			}
		}
		if endFM == -1 {
			return []VerifierFinding{{Severity: sev, File: relFile, Line: baseLine + start, Rule: ruleName, Message: "unclosed Mermaid YAML frontmatter"}}
		}
		start = endFM + 1
	}
	hdrIdx, hdrKind := -1, ""
	for i := start; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		hdrKind = strings.ToLower(strings.Fields(t)[0])
		hdrIdx = i
		break
	}
	if hdrIdx == -1 {
		return []VerifierFinding{{Severity: sev, File: relFile, Line: baseLine, Rule: ruleName, Message: "Mermaid diagram is empty"}}
	}
	if !vValidMermaidHdr[hdrKind] {
		return []VerifierFinding{{Severity: sev, File: relFile, Line: baseLine + hdrIdx, Rule: ruleName, Message: fmt.Sprintf("invalid Mermaid diagram header %q", hdrKind)}}
	}
	var findings []VerifierFinding
	var blockStack []int
	bodyLines := 0
	isFlow := hdrKind == "flowchart" || hdrKind == "graph"
	isSeq := hdrKind == "sequencediagram"

	for i := hdrIdx + 1; i < len(lines); i++ {
		ln := baseLine + i
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		bodyLines++
		s := stripMermaidCmt(t)
		if s == "" {
			continue
		}
		if hasOddQuotes(s) {
			findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: "unclosed double quote in Mermaid statement"})
		}
		lower := strings.ToLower(s)
		if isFlow {
			if msg := checkMermaidBrackets(s); msg != "" {
				findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: msg})
			}
			if lower == "subgraph" || strings.HasPrefix(lower, "subgraph ") {
				blockStack = append(blockStack, ln)
			} else if lower == "end" {
				if len(blockStack) == 0 {
					findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: `unmatched "end" without opening "subgraph"`})
				} else {
					blockStack = blockStack[:len(blockStack)-1]
				}
			}
		} else if isSeq {
			if vMermaidSeqRe.MatchString(lower) {
				blockStack = append(blockStack, ln)
			} else if lower == "end" {
				if len(blockStack) == 0 {
					findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: `unmatched "end" without opening sequence block`})
				} else {
					blockStack = blockStack[:len(blockStack)-1]
				}
			}
		}
		if vMermaidEmptyRe.MatchString(s) {
			findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: "empty edge label in Mermaid arrow"})
		} else {
			cleaned := strings.TrimSpace(strings.TrimSuffix(s, ";"))
			for _, arr := range []string{"-.->", "->>", "-->>", "-->", "==>", "--x", "-x", "-.-", "==="} {
				if strings.HasPrefix(cleaned, arr) || strings.HasSuffix(cleaned, arr) {
					findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: ln, Rule: ruleName, Message: fmt.Sprintf("dangling Mermaid arrow %q", arr)})
					break
				}
			}
		}
	}
	if bodyLines == 0 {
		findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: baseLine + hdrIdx, Rule: ruleName, Message: "Mermaid diagram has no body statements"})
	}
	for _, openLn := range blockStack {
		findings = append(findings, VerifierFinding{Severity: sev, File: relFile, Line: openLn, Rule: ruleName, Message: `unclosed Mermaid block (missing "end")`})
	}
	return findings
}

func stripMermaidCmt(line string) string {
	inQ := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
			inQ = !inQ
		}
		if !inQ && i+1 < len(line) && line[i] == '%' && line[i+1] == '%' {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func hasOddQuotes(line string) bool {
	inQ := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
			inQ = !inQ
		}
	}
	return inQ
}

func checkMermaidBrackets(line string) string {
	var stack []rune
	inQ := false
	for i, r := range line {
		if r == '"' && (i == 0 || line[i-1] != '\\') {
			inQ = !inQ
			continue
		}
		if inQ {
			continue
		}
		switch r {
		case '(', '[', '{':
			stack = append(stack, r)
		case ')', ']', '}':
			if len(stack) == 0 {
				return fmt.Sprintf("unmatched closing %q in Mermaid node", string(r))
			}
			top := stack[len(stack)-1]
			if (r == ')' && top != '(') || (r == ']' && top != '[') || (r == '}' && top != '{') {
				return fmt.Sprintf("mismatched bracket %q for %q in Mermaid node", string(r), string(top))
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		return fmt.Sprintf("unclosed %q in Mermaid node", string(stack[len(stack)-1]))
	}
	return ""
}

// --- JSON & SARIF Helpers ---

func stripJSONC(src []byte) []byte {
	var out bytes.Buffer
	inStr, esc, inLine, inBlock := false, false, false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inLine {
			if c == '\n' {
				inLine = false
				out.WriteByte(c)
			}
			continue
		}
		if inBlock {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlock = false
				i++
			}
			continue
		}
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				inLine = true
				i++
				continue
			}
			if src[i+1] == '*' {
				inBlock = true
				i++
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.Bytes()
}

func hasJSONDotPath(raw any, dotPath string) bool {
	cur := raw
	for _, seg := range strings.Split(dotPath, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		val, exists := m[seg]
		if !exists || val == nil {
			return false
		}
		cur = val
	}
	if s, ok := cur.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return true
}

func validateSARIFDoc(vc *verifierContext, file string, raw any, ruleName string, sev VerifierSeverity) []VerifierFinding {
	doc, ok := raw.(map[string]any)
	if !ok {
		return []VerifierFinding{{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: "SARIF root must be a JSON object"}}
	}
	var findings []VerifierFinding
	if ver, _ := doc["version"].(string); ver != "2.1.0" {
		findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: fmt.Sprintf("SARIF version must be \"2.1.0\", got %q", ver)})
	}
	runs, ok := doc["runs"].([]any)
	if !ok {
		return append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: `SARIF must contain a non-nil "runs" array`})
	}
	for i, ri := range runs {
		runObj, ok := ri.(map[string]any)
		if !ok {
			findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: fmt.Sprintf("SARIF runs[%d] must be an object", i)})
			continue
		}
		toolObj, _ := runObj["tool"].(map[string]any)
		drvObj, _ := toolObj["driver"].(map[string]any)
		if name, _ := drvObj["name"].(string); strings.TrimSpace(name) == "" {
			findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: fmt.Sprintf("SARIF runs[%d].tool.driver.name must be non-empty", i)})
		}
		results, _ := runObj["results"].([]any)
		for j, resItem := range results {
			resObj, ok := resItem.(map[string]any)
			if !ok {
				continue
			}
			if rID, _ := resObj["ruleId"].(string); strings.TrimSpace(rID) == "" {
				findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: fmt.Sprintf("SARIF runs[%d].results[%d].ruleId must be non-empty", i, j)})
			}
			msgObj, _ := resObj["message"].(map[string]any)
			if txt, _ := msgObj["text"].(string); strings.TrimSpace(txt) == "" {
				findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: fmt.Sprintf("SARIF runs[%d].results[%d].message.text must be non-empty", i, j)})
			}
			locs, _ := resObj["locations"].([]any)
			for _, li := range locs {
				locObj, _ := li.(map[string]any)
				phys, _ := locObj["physicalLocation"].(map[string]any)
				art, _ := phys["artifactLocation"].(map[string]any)
				uri, _ := art["uri"].(string)
				if strings.TrimSpace(uri) == "" {
					continue
				}
				reg, hasReg := phys["region"].(map[string]any)
				if !hasReg {
					if _, msg := verifyRepoFile(uri, vc.canonWorkdir); msg != "" {
						findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: msg})
					}
					continue
				}
				sF, hasS := reg["startLine"].(float64)
				eF, hasE := reg["endLine"].(float64)
				if !hasS && !hasE {
					if _, msg := verifyRepoFile(uri, vc.canonWorkdir); msg != "" {
						findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: msg})
					}
					continue
				}
				if !hasS {
					findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: "SARIF region.endLine requires startLine"})
					continue
				}
				if msg := vc.verifyCodeAnchor(vAnchor{path: uri, start: int(sF), end: int(eF)}); msg != "" {
					findings = append(findings, VerifierFinding{Severity: sev, File: file, Line: 1, Rule: ruleName, Message: msg})
				}
			}
		}
	}
	return findings
}

// --- Misc Small Helpers ---

func parseMarkdownATXHeading(trimmed string) (int, string, bool) {
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	lvl := 0
	for lvl < len(trimmed) && lvl < 7 && trimmed[lvl] == '#' {
		lvl++
	}
	if lvl == 0 || lvl > 6 {
		return 0, "", false
	}
	rest := trimmed[lvl:]
	if rest != "" && !unicode.IsSpace(rune(rest[0])) {
		return 0, "", false
	}
	text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest), "#"))
	return lvl, text, true
}

func normaliseSectionKey(h string) string {
	t := strings.TrimSpace(h)
	if m := vSecHeadingRe.FindStringSubmatch(t); len(m) == 2 {
		t = m[1]
	}
	return strings.Join(strings.Fields(strings.ToLower(t)), " ")
}

func countLeadingByte(s string, b byte) int {
	n := 0
	for n < len(s) && s[n] == b {
		n++
	}
	return n
}

func isClosingCharFence(trimmed string, ch byte, min int) bool {
	if len(trimmed) < min {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func hasNonEmptyStr(items []string) bool {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func containsFold(list []string, val string) bool {
	for _, item := range list {
		if strings.EqualFold(item, val) {
			return true
		}
	}
	return false
}

func normaliseSeverity(s string) VerifierSeverity {
	if strings.EqualFold(strings.TrimSpace(s), SeverityAdvisory) {
		return SeverityAdvisory
	}
	return SeverityBlocking
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func dedupeSortFindings(in []VerifierFinding) []VerifierFinding {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool {
		a, b := in[i], in[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Message < b.Message
	})
	out := in[:0]
	for _, f := range in {
		if len(out) == 0 || out[len(out)-1] != f {
			out = append(out, f)
		}
	}
	return out
}
