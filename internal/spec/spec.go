// Package spec provides a pre-build specification contract schema, deterministic
// validation/contradiction/ambiguity checks, brief parsing, diff scope checking,
// and Critic prompt formatting.
package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	// Version is the supported Spec schema version.
	Version = 1

	// DefaultRelPath is the default repository-relative path for a spec file.
	DefaultRelPath = ".bsq/spec.json"
)

// Severity classifies whether a validation or diff-check finding blocks execution.
type Severity string

const (
	// SeverityBlocking fails the spec gate or diff check.
	SeverityBlocking Severity = "blocking"
	// SeverityAdvisory warns by default and is promoted to blocking under --strict.
	SeverityAdvisory Severity = "advisory"
)

var taskIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// InterfaceContract describes an explicit symbol or boundary contract.
type InterfaceContract struct {
	Name      string `json:"name"`
	Target    string `json:"target,omitempty"`
	Signature string `json:"signature"`
	Notes     string `json:"notes,omitempty"`
}

// Finding represents a deterministic validation, ambiguity, or diff-scope finding.
type Finding struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	Field    string   `json:"field,omitempty"`
	Message  string   `json:"message"`
}

// Spec is the machine-checkable pre-build contract for a builder task.
type Spec struct {
	Version        int                 `json:"version"`
	TaskID         string              `json:"task_id"`
	Goal           string              `json:"goal"`
	OwnedGlobs     []string            `json:"owned_globs"`
	DeniedGlobs    []string            `json:"denied_globs,omitempty"`
	Interfaces     []InterfaceContract `json:"interfaces,omitempty"`
	NonGoals       []string            `json:"non_goals"`
	VerifyCommands []string            `json:"verify_commands"`
	Ambiguities    []Finding           `json:"ambiguities,omitempty"`
	Digest         string              `json:"digest,omitempty"`
}

// ValidateOptions controls validation strictness.
type ValidateOptions struct {
	Strict bool
}

// ValidationReport summarises the outcome of Validate.
type ValidationReport struct {
	Valid    bool      `json:"valid"`
	Strict   bool      `json:"strict,omitempty"`
	Digest   string    `json:"digest,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
	Blocking []Finding `json:"blocking,omitempty"`
	Advisory []Finding `json:"advisory,omitempty"`
}

// InitOptions supplies inputs for constructing a Spec from flags and/or a brief.
type InitOptions struct {
	TaskID         string
	Goal           string
	OwnedGlobs     []string
	DeniedGlobs    []string
	Interfaces     []InterfaceContract
	NonGoals       []string
	VerifyCommands []string
	BriefMarkdown  string
}

// ComputeDigest returns the deterministic SHA-256 hex digest of the canonical
// Spec payload, excluding Digest and Ambiguities.
func ComputeDigest(s *Spec) (string, error) {
	if s == nil {
		return "", errors.New("spec is nil")
	}
	canonical := canonicalSpecForDigest(*s)
	data, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal canonical spec: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalSpecForDigest(s Spec) Spec {
	s.Digest = ""
	s.Ambiguities = nil
	s.TaskID = strings.TrimSpace(s.TaskID)
	s.Goal = strings.TrimSpace(s.Goal)
	s.OwnedGlobs = normaliseAndSortStrings(s.OwnedGlobs)
	s.DeniedGlobs = normaliseAndSortStrings(s.DeniedGlobs)
	s.NonGoals = normaliseAndSortStrings(s.NonGoals)
	s.VerifyCommands = normaliseTrimmedList(s.VerifyCommands)
	if len(s.Interfaces) > 0 {
		ifaces := make([]InterfaceContract, len(s.Interfaces))
		for i, ic := range s.Interfaces {
			ifaces[i] = InterfaceContract{
				Name:      strings.TrimSpace(ic.Name),
				Target:    strings.TrimSpace(ic.Target),
				Signature: strings.TrimSpace(ic.Signature),
				Notes:     strings.TrimSpace(ic.Notes),
			}
		}
		sort.Slice(ifaces, func(i, j int) bool {
			if ifaces[i].Name != ifaces[j].Name {
				return ifaces[i].Name < ifaces[j].Name
			}
			if ifaces[i].Target != ifaces[j].Target {
				return ifaces[i].Target < ifaces[j].Target
			}
			return ifaces[i].Signature < ifaces[j].Signature
		})
		s.Interfaces = ifaces
	} else {
		s.Interfaces = nil
	}
	return s
}

func normaliseAndSortStrings(in []string) []string {
	out := normaliseTrimmedList(in)
	if len(out) > 1 {
		sort.Strings(out)
	}
	return out
}

func normaliseTrimmedList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Load reads and parses a Spec JSON file from path.
func Load(path string) (*Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read spec %s: %w", path, err)
	}
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse spec %s: %w", path, err)
	}
	return &s, nil
}

// Write marshals s as indented JSON and writes it atomically to path.
func Write(path string, s *Spec) error {
	if s == nil {
		return errors.New("spec is nil")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create spec dir: %w", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal spec: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".spec.json.*")
	if err != nil {
		return fmt.Errorf("create temp spec: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp spec: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp spec: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install spec %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// Init constructs a canonical Spec from InitOptions, populates Digest and Ambiguities,
// and returns both the Spec and its ValidationReport.
func Init(opts InitOptions) (*Spec, ValidationReport) {
	var parsed Spec
	if strings.TrimSpace(opts.BriefMarkdown) != "" {
		parsed = parseBriefMarkdown(opts.BriefMarkdown)
	}

	s := &Spec{
		Version:        Version,
		TaskID:         firstNonEmpty(strings.TrimSpace(opts.TaskID), parsed.TaskID),
		Goal:           firstNonEmpty(strings.TrimSpace(opts.Goal), parsed.Goal),
		OwnedGlobs:     mergeLists(parsed.OwnedGlobs, opts.OwnedGlobs),
		DeniedGlobs:    mergeLists(parsed.DeniedGlobs, opts.DeniedGlobs),
		Interfaces:     mergeInterfaces(parsed.Interfaces, opts.Interfaces),
		NonGoals:       mergeLists(parsed.NonGoals, opts.NonGoals),
		VerifyCommands: mergeLists(parsed.VerifyCommands, opts.VerifyCommands),
	}

	report := Validate(s, ValidateOptions{})
	s.Ambiguities = append([]Finding(nil), report.Findings...)
	if digest, err := ComputeDigest(s); err == nil {
		s.Digest = digest
		report.Digest = digest
	}
	return s, report
}

// BuildFromBrief parses a Markdown brief file content and constructs a validated Spec.
func BuildFromBrief(markdown string, overrides InitOptions) (*Spec, ValidationReport) {
	overrides.BriefMarkdown = markdown
	return Init(overrides)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func mergeLists(base, extra []string) []string {
	combined := make([]string, 0, len(base)+len(extra))
	combined = append(combined, base...)
	combined = append(combined, extra...)
	return normaliseTrimmedList(combined)
}

func mergeInterfaces(base, extra []InterfaceContract) []InterfaceContract {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make([]InterfaceContract, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

// Validate runs deterministic schema, safety, contradiction, and ambiguity checks on s.
func Validate(s *Spec, opts ValidateOptions) ValidationReport {
	report := ValidationReport{
		Strict: opts.Strict,
	}
	if s == nil {
		report.Findings = []Finding{{
			Code:     "NIL_SPEC",
			Severity: SeverityBlocking,
			Message:  "spec must not be nil",
		}}
		report.Blocking = append([]Finding(nil), report.Findings...)
		return report
	}

	var findings []Finding
	add := func(code string, sev Severity, field, msg string) {
		findings = append(findings, Finding{
			Code:     code,
			Severity: sev,
			Field:    field,
			Message:  msg,
		})
	}

	if s.Version != Version {
		add("UNSUPPORTED_VERSION", SeverityBlocking, "version", fmt.Sprintf("unsupported spec version %d (want %d)", s.Version, Version))
	}

	taskID := strings.TrimSpace(s.TaskID)
	if taskID == "" {
		add("MISSING_TASK_ID", SeverityBlocking, "task_id", "task_id is required")
	} else if !taskIDRe.MatchString(taskID) {
		add("INVALID_TASK_ID", SeverityBlocking, "task_id", fmt.Sprintf("task_id %q must match ^[a-z0-9][a-z0-9_-]*$", taskID))
	}

	goal := strings.TrimSpace(s.Goal)
	if goal == "" {
		add("BLANK_GOAL", SeverityBlocking, "goal", "goal must not be blank")
	} else {
		if tok := findBlockingPlaceholder(goal); tok != "" {
			add("PLACEHOLDER_GOAL", SeverityBlocking, "goal", fmt.Sprintf("goal contains unresolved placeholder %q", tok))
		}
		if term := findWeaselTerm(goal); term != "" {
			add("AMBIGUOUS_GOAL", SeverityAdvisory, "goal", fmt.Sprintf("goal contains ambiguous phrasing %q", term))
		}
	}

	owned := normaliseTrimmedList(s.OwnedGlobs)
	if len(owned) == 0 {
		add("EMPTY_OWNED_GLOBS", SeverityBlocking, "owned_globs", "owned_globs must contain at least one glob")
	}
	for _, g := range owned {
		if reason := validateOwnedGlob(g); reason != "" {
			add("UNSAFE_OWNED_GLOB", SeverityBlocking, "owned_globs", fmt.Sprintf("owned glob %q is invalid: %s", g, reason))
		}
	}

	denied := normaliseTrimmedList(s.DeniedGlobs)
	for _, g := range denied {
		if reason := validateDeniedGlob(g); reason != "" {
			add("INVALID_DENIED_GLOB", SeverityBlocking, "denied_globs", fmt.Sprintf("denied glob %q is invalid: %s", g, reason))
		}
	}

	// Check contradictions between owned_globs and denied_globs.
	for _, og := range owned {
		for _, dg := range denied {
			if globsOverlap(og, dg) {
				add("OWNED_DENIED_OVERLAP", SeverityBlocking, "denied_globs", fmt.Sprintf("owned glob %q overlaps denied glob %q", og, dg))
			}
		}
	}

	nonGoals := normaliseTrimmedList(s.NonGoals)
	if len(nonGoals) == 0 {
		add("EMPTY_NON_GOALS", SeverityBlocking, "non_goals", "non_goals must contain at least one explicit exclusion")
	}
	for _, ng := range nonGoals {
		if goal != "" && strings.EqualFold(goal, ng) {
			add("GOAL_NON_GOAL_CONTRADICTION", SeverityBlocking, "non_goals", fmt.Sprintf("non-goal %q directly contradicts goal", ng))
		}
		if reason := checkNonGoalNegatesOwned(ng, owned); reason != "" {
			add("NON_GOAL_OWNED_CONTRADICTION", SeverityBlocking, "non_goals", reason)
		}
	}

	// Check duplicate/conflicting interface names.
	ifaceNames := make(map[string]InterfaceContract, len(s.Interfaces))
	for _, ic := range s.Interfaces {
		name := strings.TrimSpace(ic.Name)
		if name == "" {
			add("BLANK_INTERFACE_NAME", SeverityBlocking, "interfaces", "interface contract name must not be empty")
			continue
		}
		if strings.TrimSpace(ic.Signature) == "" {
			add("BLANK_INTERFACE_SIGNATURE", SeverityBlocking, "interfaces", fmt.Sprintf("interface %q signature must not be empty", name))
		}
		key := strings.ToLower(name)
		if prev, exists := ifaceNames[key]; exists {
			if strings.TrimSpace(prev.Signature) != strings.TrimSpace(ic.Signature) || strings.TrimSpace(prev.Target) != strings.TrimSpace(ic.Target) {
				add("CONFLICTING_INTERFACE", SeverityBlocking, "interfaces", fmt.Sprintf("duplicate conflicting interface contract %q", name))
			} else {
				add("DUPLICATE_INTERFACE", SeverityBlocking, "interfaces", fmt.Sprintf("duplicate interface contract %q", name))
			}
		} else {
			ifaceNames[key] = ic
		}
	}

	// Advisory: multi-package owned_globs with no interfaces declared.
	if len(s.Interfaces) == 0 && countDistinctPackages(owned) > 1 {
		add("MISSING_INTERFACES", SeverityAdvisory, "interfaces", "multiple packages in owned_globs without any declared interface contracts")
	}

	verifyCmds := normaliseTrimmedList(s.VerifyCommands)
	if len(verifyCmds) == 0 {
		add("EMPTY_VERIFY_COMMANDS", SeverityBlocking, "verify_commands", "verify_commands must contain at least one verification command")
	} else {
		hasCheckLike := false
		for _, cmd := range verifyCmds {
			if unsafeReason := detectUnsafeCommand(cmd); unsafeReason != "" {
				add("UNSAFE_VERIFY_COMMAND", SeverityBlocking, "verify_commands", fmt.Sprintf("verify command %q is unsafe: %s", cmd, unsafeReason))
			}
			if isCheckLikeCommand(cmd) {
				hasCheckLike = true
			}
		}
		if !hasCheckLike {
			add("WEAK_VERIFY_COMMANDS", SeverityAdvisory, "verify_commands", "verify_commands lacks any test, check, vet, or lint command")
		}
	}

	if digest, err := ComputeDigest(s); err == nil {
		report.Digest = digest
	}

	for _, f := range findings {
		eff := f
		if opts.Strict && eff.Severity == SeverityAdvisory {
			eff.Severity = SeverityBlocking
		}
		report.Findings = append(report.Findings, eff)
		if eff.Severity == SeverityBlocking {
			report.Blocking = append(report.Blocking, eff)
		} else {
			report.Advisory = append(report.Advisory, eff)
		}
	}
	report.Valid = len(report.Blocking) == 0
	return report
}

var blockingPlaceholders = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bTBD\b`),
	regexp.MustCompile(`(?i)\bTODO\b`),
	regexp.MustCompile(`(?i)\bFIXME\b`),
	regexp.MustCompile(`\?\?\?`),
}

func findBlockingPlaceholder(text string) string {
	for _, re := range blockingPlaceholders {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

var weaselTerms = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\betc\.?`),
	regexp.MustCompile(`(?i)\bvarious\b`),
	regexp.MustCompile(`(?i)\bclean\s+up\b`),
	regexp.MustCompile(`(?i)\bhandle\s+appropriately\b`),
	regexp.MustCompile(`(?i)\bmisc\b`),
	regexp.MustCompile(`(?i)\bsome\s+stuff\b`),
}

func findWeaselTerm(text string) string {
	for _, re := range weaselTerms {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

func validateOwnedGlob(glob string) string {
	if reason := validateCommonGlobSafety(glob); reason != "" {
		return reason
	}
	norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(glob)), "./")
	switch norm {
	case "*", "**", ".", "./", "*/*":
		return "overly broad wildcard"
	}
	if isSensitiveCredentialGlob(norm) {
		return "targets sensitive credential or key path"
	}
	return ""
}

func validateDeniedGlob(glob string) string {
	return validateCommonGlobSafety(glob)
}

func validateCommonGlobSafety(glob string) string {
	raw := strings.TrimSpace(glob)
	if raw == "" {
		return "glob must not be empty"
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "~") || filepath.IsAbs(raw) {
		return "absolute or home-relative paths are not allowed"
	}
	slashed := filepath.ToSlash(raw)
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return "path traversal (..) is not allowed"
		}
	}
	return ""
}

func isSensitiveCredentialGlob(norm string) bool {
	lower := strings.ToLower(norm)
	base := path.Base(lower)
	if strings.HasPrefix(base, ".env") {
		return true
	}
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	sensitiveTokens := []string{".ssh", "id_rsa", "id_ed25519", ".aws"}
	for _, tok := range sensitiveTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func globsOverlap(a, b string) bool {
	na := normaliseGlob(a)
	nb := normaliseGlob(b)
	if na == "" || nb == "" {
		return false
	}
	return na == nb || MatchGlob(na, nb) || MatchGlob(nb, na)
}

func checkNonGoalNegatesOwned(nonGoal string, owned []string) string {
	lower := strings.ToLower(nonGoal)
	negPrefixes := []string{"do not touch ", "don't touch ", "do not modify ", "don't modify ", "no changes to ", "never edit "}
	hasNeg := false
	for _, p := range negPrefixes {
		if strings.Contains(lower, p) {
			hasNeg = true
			break
		}
	}
	if !hasNeg {
		return ""
	}
	for _, og := range owned {
		cleanOG := strings.TrimSuffix(strings.TrimSuffix(normaliseGlob(og), "/**"), "/*")
		if cleanOG == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(cleanOG)) || strings.Contains(lower, strings.ToLower(normaliseGlob(og))) {
			return fmt.Sprintf("non-goal %q negates owned target %q", nonGoal, og)
		}
	}
	return ""
}

func countDistinctPackages(owned []string) int {
	pkgs := make(map[string]struct{}, len(owned))
	for _, g := range owned {
		norm := normaliseGlob(g)
		if norm == "" {
			continue
		}
		dir := path.Dir(norm)
		// Strip trailing wildcard directory segments so internal/spec/** -> internal/spec.
		dir = strings.TrimSuffix(dir, "/**")
		if strings.Contains(dir, "*") {
			dir = strings.Split(dir, "*")[0]
			dir = strings.TrimSuffix(dir, "/")
		}
		if dir == "" || dir == "." {
			dir = norm
		}
		pkgs[dir] = struct{}{}
	}
	return len(pkgs)
}

var unsafeCommandPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bgit\s+push\b[^\n]*--force`),
	regexp.MustCompile(`(?i)\bgit\s+push\s+-f\b`),
	regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`),
	regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+/(\s|$)`),
	regexp.MustCompile(`(?i)\brm\s+-[a-z]*f[a-z]*r[a-z]*\s+/(\s|$)`),
}

func detectUnsafeCommand(cmd string) string {
	for _, re := range unsafeCommandPatterns {
		if re.MatchString(cmd) {
			return "contains destructive git or filesystem operation"
		}
	}
	return ""
}

var checkLikeCommandRe = regexp.MustCompile(`(?i)\b(go\s+(test|vet)|pytest|npm\s+test|cargo\s+test|ruff|golangci-lint|eslint|lint|check|vet|test)\b`)

func isCheckLikeCommand(cmd string) bool {
	return checkLikeCommandRe.MatchString(cmd)
}

// CheckFiles checks changed repository-relative file paths against OwnedGlobs and DeniedGlobs.
func CheckFiles(s *Spec, changedFiles []string) []Finding {
	if s == nil {
		return []Finding{{
			Code:     "NIL_SPEC",
			Severity: SeverityBlocking,
			Message:  "spec must not be nil",
		}}
	}
	var findings []Finding
	for _, raw := range changedFiles {
		rel := normaliseGlob(raw)
		if rel == "" {
			continue
		}
		if matchesAnyGlob(s.DeniedGlobs, rel) {
			findings = append(findings, Finding{
				Code:     "DENIED_FILE_MODIFIED",
				Severity: SeverityBlocking,
				Field:    "denied_globs",
				Message:  fmt.Sprintf("changed file %q matches denied_globs", rel),
			})
			continue
		}
		if !matchesAnyGlob(s.OwnedGlobs, rel) {
			findings = append(findings, Finding{
				Code:     "OUT_OF_SCOPE_FILE",
				Severity: SeverityBlocking,
				Field:    "owned_globs",
				Message:  fmt.Sprintf("changed file %q is outside owned_globs", rel),
			})
		}
	}
	return findings
}

// FormatCriticContract renders a concise, deterministic Markdown contract section
// for injection into Critic review prompts.
func FormatCriticContract(s *Spec) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Pre-Build Spec Contract\n")
	if strings.TrimSpace(s.TaskID) != "" {
		fmt.Fprintf(&b, "- **Task ID:** `%s`\n", strings.TrimSpace(s.TaskID))
	}
	if strings.TrimSpace(s.Digest) != "" {
		fmt.Fprintf(&b, "- **Digest:** `%s`\n", strings.TrimSpace(s.Digest))
	}
	fmt.Fprintf(&b, "- **Goal:** %s\n", strings.TrimSpace(s.Goal))

	writeBulletList := func(heading string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n### %s\n", heading)
		for _, item := range items {
			fmt.Fprintf(&b, "- `%s`\n", strings.TrimSpace(item))
		}
	}

	writeBulletList("Owned Globs", normaliseAndSortStrings(s.OwnedGlobs))
	writeBulletList("Denied Globs", normaliseAndSortStrings(s.DeniedGlobs))

	if len(s.Interfaces) > 0 {
		b.WriteString("\n### Interfaces\n")
		for _, ic := range s.Interfaces {
			if strings.TrimSpace(ic.Target) != "" {
				fmt.Fprintf(&b, "- **%s** (`%s`): `%s`", strings.TrimSpace(ic.Name), strings.TrimSpace(ic.Target), strings.TrimSpace(ic.Signature))
			} else {
				fmt.Fprintf(&b, "- **%s**: `%s`", strings.TrimSpace(ic.Name), strings.TrimSpace(ic.Signature))
			}
			if strings.TrimSpace(ic.Notes) != "" {
				fmt.Fprintf(&b, " — %s", strings.TrimSpace(ic.Notes))
			}
			b.WriteByte('\n')
		}
	}

	if len(s.NonGoals) > 0 {
		b.WriteString("\n### Non-Goals\n")
		for _, ng := range normaliseAndSortStrings(s.NonGoals) {
			fmt.Fprintf(&b, "- %s\n", ng)
		}
	}

	writeBulletList("Verify Commands", normaliseTrimmedList(s.VerifyCommands))
	return b.String()
}

// MatchGlob matches a slash-separated repository-relative path against a glob
// pattern supporting `**` and `*`.
func MatchGlob(pattern, relPath string) bool {
	p := normaliseGlob(pattern)
	s := normaliseGlob(relPath)
	if p == "" {
		return false
	}
	return matchSegments(strings.Split(p, "/"), strings.Split(s, "/"))
}

func normaliseGlob(raw string) string {
	s := filepath.ToSlash(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimSuffix(s, "/")
	return s
}

func matchesAnyGlob(patterns []string, relPath string) bool {
	for _, p := range patterns {
		if MatchGlob(p, relPath) {
			return true
		}
	}
	return false
}

func matchSegments(pSegs, sSegs []string) bool {
	if len(pSegs) == 0 {
		return len(sSegs) == 0
	}
	if pSegs[0] == "**" {
		for len(pSegs) > 1 && pSegs[1] == "**" {
			pSegs = pSegs[1:]
		}
		if len(pSegs) == 1 {
			return true
		}
		for i := 0; i <= len(sSegs); i++ {
			if matchSegments(pSegs[1:], sSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(sSegs) == 0 {
		return false
	}
	matched, err := path.Match(pSegs[0], sSegs[0])
	if err != nil || !matched {
		return false
	}
	return matchSegments(pSegs[1:], sSegs[1:])
}

func parseBriefMarkdown(md string) Spec {
	var s Spec
	var section string
	var goalLines []string

	lines := strings.Split(md, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "#") {
			heading := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "#")))
			switch {
			case strings.Contains(heading, "non-goal") || strings.Contains(heading, "nongoal") || strings.Contains(heading, "exclusion"):
				section = "nongoals"
			case strings.Contains(heading, "goal"):
				section = "goal"
			case strings.Contains(heading, "owned") || strings.Contains(heading, "scope") || strings.Contains(heading, "files"):
				section = "owned"
			case strings.Contains(heading, "denied") || strings.Contains(heading, "forbidden"):
				section = "denied"
			case strings.Contains(heading, "interface"):
				section = "interfaces"
			case strings.Contains(heading, "verify") || strings.Contains(heading, "verification") || strings.Contains(heading, "check"):
				section = "verify"
			default:
				section = ""
			}
			continue
		}

		if line == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "task:") || strings.HasPrefix(strings.ToLower(line), "task_id:") {
			if idx := strings.IndexByte(line, ':'); idx >= 0 {
				s.TaskID = strings.Trim(strings.TrimSpace(line[idx+1:]), "`")
			}
			continue
		}

		item := strings.TrimSpace(strings.TrimLeft(line, "-*"))
		item = strings.Trim(item, "`")
		switch section {
		case "goal":
			goalLines = append(goalLines, item)
		case "owned":
			s.OwnedGlobs = append(s.OwnedGlobs, item)
		case "denied":
			s.DeniedGlobs = append(s.DeniedGlobs, item)
		case "nongoals":
			s.NonGoals = append(s.NonGoals, item)
		case "verify":
			s.VerifyCommands = append(s.VerifyCommands, item)
		case "interfaces":
			if ic, ok := ParseInterfaceFlag(item); ok {
				s.Interfaces = append(s.Interfaces, ic)
			}
		}
	}
	s.Goal = strings.Join(goalLines, " ")
	return s
}

// ParseInterfaceFlag parses `<name>:<signature>` (or `<name>|<target>|<signature>`) into an InterfaceContract.
func ParseInterfaceFlag(raw string) (InterfaceContract, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return InterfaceContract{}, false
	}
	if strings.Contains(trimmed, "|") {
		parts := strings.SplitN(trimmed, "|", 3)
		if len(parts) == 3 {
			return InterfaceContract{
				Name:      strings.TrimSpace(parts[0]),
				Target:    strings.TrimSpace(parts[1]),
				Signature: strings.TrimSpace(parts[2]),
			}, true
		}
	}
	idx := strings.IndexByte(trimmed, ':')
	if idx <= 0 {
		return InterfaceContract{}, false
	}
	return InterfaceContract{
		Name:      strings.TrimSpace(trimmed[:idx]),
		Signature: strings.TrimSpace(trimmed[idx+1:]),
	}, true
}
