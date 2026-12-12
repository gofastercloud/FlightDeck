// Package spec provides a pre-build specification contract schema,
// structural validation, diff scope checking, and Critic prompt formatting.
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
	SeverityBlocking Severity = "blocking"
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

// Finding represents a deterministic validation or diff-scope finding.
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

// InitOptions supplies inputs for constructing a Spec.
type InitOptions struct {
	TaskID         string
	Goal           string
	OwnedGlobs     []string
	DeniedGlobs    []string
	Interfaces     []InterfaceContract
	NonGoals       []string
	VerifyCommands []string
}

// ComputeDigest returns the deterministic SHA-256 hex digest of the canonical
// Spec payload, excluding Digest and Ambiguities.
func ComputeDigest(s *Spec) (string, error) {
	if s == nil {
		return "", errors.New("spec is nil")
	}
	c := *s
	c.Digest = ""
	c.Ambiguities = nil
	c.TaskID = strings.TrimSpace(c.TaskID)
	c.Goal = strings.TrimSpace(c.Goal)
	c.OwnedGlobs = normaliseList(c.OwnedGlobs, true)
	c.DeniedGlobs = normaliseList(c.DeniedGlobs, true)
	c.NonGoals = normaliseList(c.NonGoals, true)
	c.VerifyCommands = normaliseList(c.VerifyCommands, false)
	if len(c.Interfaces) > 0 {
		ifaces := make([]InterfaceContract, len(c.Interfaces))
		for i, ic := range c.Interfaces {
			ifaces[i] = InterfaceContract{
				Name: strings.TrimSpace(ic.Name), Target: strings.TrimSpace(ic.Target),
				Signature: strings.TrimSpace(ic.Signature), Notes: strings.TrimSpace(ic.Notes),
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
		c.Interfaces = ifaces
	} else {
		c.Interfaces = nil
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("marshal canonical spec: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func normaliseList(in []string, sortItems bool) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		if t := strings.TrimSpace(item); t != "" {
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	if sortItems && len(out) > 1 {
		sort.Strings(out)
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
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create spec dir: %w", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal spec: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".spec.json.*")
	if err != nil {
		return fmt.Errorf("create temp spec: %w", err)
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(append(data, '\n'))
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp spec: %w", errors.Join(wErr, cErr))
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("install spec %s: %w", path, err)
	}
	return nil
}

// Init constructs a canonical Spec from InitOptions, populates Digest and Ambiguities,
// and returns both the Spec and its ValidationReport.
func Init(opts InitOptions) (*Spec, ValidationReport) {
	s := &Spec{
		Version:        Version,
		TaskID:         strings.TrimSpace(opts.TaskID),
		Goal:           strings.TrimSpace(opts.Goal),
		OwnedGlobs:     normaliseList(opts.OwnedGlobs, false),
		DeniedGlobs:    normaliseList(opts.DeniedGlobs, false),
		Interfaces:     opts.Interfaces,
		NonGoals:       normaliseList(opts.NonGoals, false),
		VerifyCommands: normaliseList(opts.VerifyCommands, false),
	}
	report := Validate(s, ValidateOptions{})
	s.Ambiguities = append([]Finding(nil), report.Findings...)
	if digest, err := ComputeDigest(s); err == nil {
		s.Digest = digest
		report.Digest = digest
	}
	return s, report
}

// Validate runs deterministic structural and safety checks on s.
func Validate(s *Spec, opts ValidateOptions) ValidationReport {
	report := ValidationReport{Strict: opts.Strict}
	if s == nil {
		f := Finding{Code: "NIL_SPEC", Severity: SeverityBlocking, Message: "spec must not be nil"}
		report.Findings, report.Blocking = []Finding{f}, []Finding{f}
		return report
	}

	var findings []Finding
	add := func(code string, sev Severity, field, msg string) {
		findings = append(findings, Finding{Code: code, Severity: sev, Field: field, Message: msg})
	}

	if s.Version != Version {
		add("UNSUPPORTED_VERSION", SeverityBlocking, "version", fmt.Sprintf("unsupported spec version %d (want %d)", s.Version, Version))
	}
	if taskID := strings.TrimSpace(s.TaskID); taskID == "" {
		add("MISSING_TASK_ID", SeverityBlocking, "task_id", "task_id is required")
	} else if !taskIDRe.MatchString(taskID) {
		add("INVALID_TASK_ID", SeverityBlocking, "task_id", fmt.Sprintf("task_id %q must match ^[a-z0-9][a-z0-9_-]*$", taskID))
	}
	goal := strings.TrimSpace(s.Goal)
	if goal == "" {
		add("BLANK_GOAL", SeverityBlocking, "goal", "goal must not be blank")
	}

	owned := normaliseList(s.OwnedGlobs, false)
	if len(owned) == 0 {
		add("EMPTY_OWNED_GLOBS", SeverityBlocking, "owned_globs", "owned_globs must contain at least one glob")
	}
	for _, g := range owned {
		if reason := validateGlob(g, true); reason != "" {
			add("UNSAFE_OWNED_GLOB", SeverityBlocking, "owned_globs", fmt.Sprintf("owned glob %q is invalid: %s", g, reason))
		}
	}
	denied := normaliseList(s.DeniedGlobs, false)
	for _, g := range denied {
		if reason := validateGlob(g, false); reason != "" {
			add("INVALID_DENIED_GLOB", SeverityBlocking, "denied_globs", fmt.Sprintf("denied glob %q is invalid: %s", g, reason))
		}
		for _, og := range owned {
			if globsOverlap(og, g) {
				add("OWNED_DENIED_OVERLAP", SeverityBlocking, "denied_globs", fmt.Sprintf("owned glob %q overlaps denied glob %q", og, g))
			}
		}
	}

	nonGoals := normaliseList(s.NonGoals, false)
	if len(nonGoals) == 0 {
		add("EMPTY_NON_GOALS", SeverityBlocking, "non_goals", "non_goals must contain at least one explicit exclusion")
	}
	for _, ng := range nonGoals {
		if goal != "" && strings.EqualFold(goal, ng) {
			add("GOAL_NON_GOAL_CONTRADICTION", SeverityBlocking, "non_goals", fmt.Sprintf("non-goal %q directly contradicts goal", ng))
		}
	}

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
			code := "DUPLICATE_INTERFACE"
			if strings.TrimSpace(prev.Signature) != strings.TrimSpace(ic.Signature) || strings.TrimSpace(prev.Target) != strings.TrimSpace(ic.Target) {
				code = "CONFLICTING_INTERFACE"
			}
			add(code, SeverityBlocking, "interfaces", fmt.Sprintf("duplicate interface contract %q", name))
		} else {
			ifaceNames[key] = ic
		}
	}

	if len(normaliseList(s.VerifyCommands, false)) == 0 {
		add("EMPTY_VERIFY_COMMANDS", SeverityBlocking, "verify_commands", "verify_commands must contain at least one verification command")
	}
	if digest, err := ComputeDigest(s); err == nil {
		report.Digest = digest
	}
	for _, f := range findings {
		if opts.Strict && f.Severity == SeverityAdvisory {
			f.Severity = SeverityBlocking
		}
		report.Findings = append(report.Findings, f)
		if f.Severity == SeverityBlocking {
			report.Blocking = append(report.Blocking, f)
		} else {
			report.Advisory = append(report.Advisory, f)
		}
	}
	report.Valid = len(report.Blocking) == 0
	return report
}

func validateGlob(glob string, owned bool) string {
	raw := strings.TrimSpace(glob)
	if raw == "" {
		return "glob must not be empty"
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "~") || filepath.IsAbs(raw) {
		return "absolute or home-relative paths are not allowed"
	}
	norm := normaliseGlob(raw)
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "path traversal (..) is not allowed"
		}
	}
	if !owned {
		return ""
	}
	switch norm {
	case "*", "**", ".", "./", "*/*":
		return "overly broad wildcard"
	}
	lower := strings.ToLower(norm)
	base := path.Base(lower)
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.Contains(lower, ".ssh") || strings.Contains(lower, "id_rsa") || strings.Contains(lower, "id_ed25519") || strings.Contains(lower, ".aws") {
		return "targets sensitive credential or key path"
	}
	return ""
}

func globsOverlap(a, b string) bool {
	na, nb := normaliseGlob(a), normaliseGlob(b)
	return na != "" && nb != "" && (na == nb || MatchGlob(na, nb) || MatchGlob(nb, na))
}

// CheckFiles checks changed repository-relative file paths against OwnedGlobs and DeniedGlobs.
func CheckFiles(s *Spec, changedFiles []string) []Finding {
	if s == nil {
		return []Finding{{Code: "NIL_SPEC", Severity: SeverityBlocking, Message: "spec must not be nil"}}
	}
	var findings []Finding
	for _, raw := range changedFiles {
		rel := normaliseGlob(raw)
		if rel == "" {
			continue
		}
		if matchesAnyGlob(s.DeniedGlobs, rel) {
			findings = append(findings, Finding{Code: "DENIED_FILE_MODIFIED", Severity: SeverityBlocking, Field: "denied_globs", Message: fmt.Sprintf("changed file %q matches denied_globs", rel)})
		} else if !matchesAnyGlob(s.OwnedGlobs, rel) {
			findings = append(findings, Finding{Code: "OUT_OF_SCOPE_FILE", Severity: SeverityBlocking, Field: "owned_globs", Message: fmt.Sprintf("changed file %q is outside owned_globs", rel)})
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
	if tid := strings.TrimSpace(s.TaskID); tid != "" {
		fmt.Fprintf(&b, "- **Task ID:** `%s`\n", tid)
	}
	if dig := strings.TrimSpace(s.Digest); dig != "" {
		fmt.Fprintf(&b, "- **Digest:** `%s`\n", dig)
	}
	fmt.Fprintf(&b, "- **Goal:** %s\n", strings.TrimSpace(s.Goal))

	writeList := func(heading string, items []string, code bool) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n### %s\n", heading)
		for _, item := range items {
			if code {
				fmt.Fprintf(&b, "- `%s`\n", item)
			} else {
				fmt.Fprintf(&b, "- %s\n", item)
			}
		}
	}
	writeList("Owned Globs", normaliseList(s.OwnedGlobs, true), true)
	writeList("Denied Globs", normaliseList(s.DeniedGlobs, true), true)
	if len(s.Interfaces) > 0 {
		b.WriteString("\n### Interfaces\n")
		for _, ic := range s.Interfaces {
			if t := strings.TrimSpace(ic.Target); t != "" {
				fmt.Fprintf(&b, "- **%s** (`%s`): `%s`", strings.TrimSpace(ic.Name), t, strings.TrimSpace(ic.Signature))
			} else {
				fmt.Fprintf(&b, "- **%s**: `%s`", strings.TrimSpace(ic.Name), strings.TrimSpace(ic.Signature))
			}
			if n := strings.TrimSpace(ic.Notes); n != "" {
				fmt.Fprintf(&b, " — %s", n)
			}
			b.WriteByte('\n')
		}
	}
	writeList("Non-Goals", normaliseList(s.NonGoals, true), false)
	writeList("Verify Commands", normaliseList(s.VerifyCommands, false), true)
	return b.String()
}

// MatchGlob matches a slash-separated repository-relative path against a glob
// pattern supporting `**` and `*`.
func MatchGlob(pattern, relPath string) bool {
	p, s := normaliseGlob(pattern), normaliseGlob(relPath)
	if p == "" {
		return false
	}
	return matchSegments(strings.Split(p, "/"), strings.Split(s, "/"))
}

func normaliseGlob(raw string) string {
	s := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(raw)), "./")
	return strings.TrimSuffix(s, "/")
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
	return err == nil && matched && matchSegments(pSegs[1:], sSegs[1:])
}

// ParseInterfaceFlag parses `<name>:<signature>` (or `<name>|<target>|<signature>`) into an InterfaceContract.
func ParseInterfaceFlag(raw string) (InterfaceContract, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return InterfaceContract{}, false
	}
	if parts := strings.SplitN(trimmed, "|", 3); len(parts) == 3 {
		return InterfaceContract{
			Name:      strings.TrimSpace(parts[0]),
			Target:    strings.TrimSpace(parts[1]),
			Signature: strings.TrimSpace(parts[2]),
		}, true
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
