// Package semver implements strict Semantic Versioning (vX.Y.Z[-rc.N]),
// Conventional Commit bump calculation, PR title validation, and CHANGELOG.md
// heading verification using only the Go standard library.
package semver

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Version represents a strict SemVer tag of the form vMAJOR.MINOR.PATCH[-rc.N].
type Version struct {
	Major int
	Minor int
	Patch int
	IsRC  bool
	RC    int
}

// BumpLevel represents the semantic version bump required by commits.
type BumpLevel string

const (
	BumpNone  BumpLevel = "none"
	BumpPatch BumpLevel = "patch"
	BumpMinor BumpLevel = "minor"
	BumpMajor BumpLevel = "major"
)

// Commit represents a git commit inspected for Conventional Commit bump calculation.
type Commit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	Body    string `json:"body,omitempty"`
}

// ConventionalTitle represents a parsed Conventional Commit subject or PR title.
type ConventionalTitle struct {
	Type        string
	Scope       string
	Breaking    bool
	Description string
}

var allowedTypes = []string{
	"feat",
	"fix",
	"perf",
	"refactor",
	"docs",
	"chore",
	"test",
	"build",
	"ci",
	"style",
	"revert",
}

// Parse parses a strict SemVer string matching vMAJOR.MINOR.PATCH(-rc.N)?.
func Parse(raw string) (Version, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "v") {
		return Version{}, fmt.Errorf("invalid semver %q: must start with 'v' (expected vMAJOR.MINOR.PATCH[-rc.N])", raw)
	}
	rest := s[1:]
	if strings.Contains(rest, "+") {
		return Version{}, fmt.Errorf("invalid semver %q: build metadata is not allowed", raw)
	}

	core := rest
	var isRC bool
	var rcNum int
	if idx := strings.IndexByte(rest, '-'); idx >= 0 {
		core = rest[:idx]
		pre := rest[idx+1:]
		if !strings.HasPrefix(pre, "rc.") {
			return Version{}, fmt.Errorf("invalid semver %q: only -rc.N pre-release is allowed", raw)
		}
		n, err := parseStrictUint(pre[len("rc."):])
		if err != nil {
			return Version{}, fmt.Errorf("invalid semver %q: invalid -rc.N number: %w", raw, err)
		}
		isRC = true
		rcNum = n
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("invalid semver %q: expected vMAJOR.MINOR.PATCH", raw)
	}
	maj, err := parseStrictUint(parts[0])
	if err != nil {
		return Version{}, fmt.Errorf("invalid semver %q: invalid major version: %w", raw, err)
	}
	minVer, err := parseStrictUint(parts[1])
	if err != nil {
		return Version{}, fmt.Errorf("invalid semver %q: invalid minor version: %w", raw, err)
	}
	pat, err := parseStrictUint(parts[2])
	if err != nil {
		return Version{}, fmt.Errorf("invalid semver %q: invalid patch version: %w", raw, err)
	}

	return Version{
		Major: maj,
		Minor: minVer,
		Patch: pat,
		IsRC:  isRC,
		RC:    rcNum,
	}, nil
}

func parseStrictUint(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty number")
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("leading zero in %q", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit in %q", s)
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// String formats the Version as vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-rc.N.
func (v Version) String() string {
	base := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.IsRC {
		return fmt.Sprintf("%s-rc.%d", base, v.RC)
	}
	return base
}

// Compare returns -1 if v < other, 0 if v == other, and +1 if v > other.
// A final release is strictly greater than its -rc.N pre-releases.
func (v Version) Compare(other Version) int {
	if v.Major != other.Major {
		return cmpInt(v.Major, other.Major)
	}
	if v.Minor != other.Minor {
		return cmpInt(v.Minor, other.Minor)
	}
	if v.Patch != other.Patch {
		return cmpInt(v.Patch, other.Patch)
	}
	if v.IsRC != other.IsRC {
		if v.IsRC {
			return -1
		}
		return 1
	}
	if v.IsRC && other.IsRC {
		return cmpInt(v.RC, other.RC)
	}
	return 0
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// ParseConventionalTitle parses a Conventional Commit title / subject line.
func ParseConventionalTitle(title string) (ConventionalTitle, error) {
	if strings.ContainsAny(title, "\r\n") {
		return ConventionalTitle{}, errors.New("title must be a single line")
	}
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ConventionalTitle{}, errors.New("title must not be empty")
	}

	colonIdx := strings.Index(trimmed, ": ")
	if colonIdx <= 0 {
		return ConventionalTitle{}, fmt.Errorf("title %q must follow '<type>[scope][!]: <description>'", trimmed)
	}
	header := trimmed[:colonIdx]
	desc := strings.TrimSpace(trimmed[colonIdx+2:])
	if desc == "" {
		return ConventionalTitle{}, fmt.Errorf("title %q must have a non-empty description after ': '", trimmed)
	}

	breaking := false
	if strings.HasSuffix(header, "!") {
		breaking = true
		header = strings.TrimSuffix(header, "!")
	}

	typ := header
	scope := ""
	if openIdx := strings.IndexByte(header, '('); openIdx >= 0 {
		if !strings.HasSuffix(header, ")") {
			return ConventionalTitle{}, fmt.Errorf("title %q has malformed scope", trimmed)
		}
		typ = header[:openIdx]
		scope = header[openIdx+1 : len(header)-1]
		if scope == "" || !isValidScope(scope) {
			return ConventionalTitle{}, fmt.Errorf("title %q has invalid scope %q", trimmed, scope)
		}
	} else if strings.ContainsRune(header, ')') {
		return ConventionalTitle{}, fmt.Errorf("title %q has malformed scope", trimmed)
	}

	if !slices.Contains(allowedTypes, typ) {
		return ConventionalTitle{}, fmt.Errorf("title %q has unknown commit type %q (allowed: %s)", trimmed, typ, strings.Join(allowedTypes, ", "))
	}

	return ConventionalTitle{
		Type:        typ,
		Scope:       scope,
		Breaking:    breaking,
		Description: desc,
	}, nil
}

func isValidScope(scope string) bool {
	for i := 0; i < len(scope); i++ {
		c := scope[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '/' || c == ',' {
			continue
		}
		return false
	}
	return true
}

// ValidateConventionalTitle verifies that title conforms to Conventional Commits.
func ValidateConventionalTitle(title string) error {
	_, err := ParseConventionalTitle(title)
	return err
}

// BumpRank returns a monotonic integer rank for comparing BumpLevels.
func BumpRank(b BumpLevel) int {
	switch b {
	case BumpPatch:
		return 1
	case BumpMinor:
		return 2
	case BumpMajor:
		return 3
	default:
		return 0
	}
}

// CommitBump returns the BumpLevel implied by a single Commit.
func CommitBump(c Commit) BumpLevel {
	if hasBreakingFooter(c.Body) {
		return BumpMajor
	}
	ct, err := ParseConventionalTitle(c.Subject)
	if err != nil {
		return BumpNone
	}
	if ct.Breaking {
		return BumpMajor
	}
	if ct.Type == "feat" {
		return BumpMinor
	}
	return BumpPatch
}

func hasBreakingFooter(body string) bool {
	if body == "" {
		return false
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "BREAKING CHANGE:") || strings.HasPrefix(trimmed, "BREAKING-CHANGE:") {
			return true
		}
	}
	return false
}

// ComputeMinimumBump computes the minimum legal BumpLevel from commits since the last tag,
// returning the bump level and the subset of commits that qualified.
func ComputeMinimumBump(commits []Commit) (BumpLevel, []Commit) {
	maxBump := BumpNone
	var qualifying []Commit
	for _, c := range commits {
		b := CommitBump(c)
		if b == BumpNone {
			continue
		}
		qualifying = append(qualifying, c)
		if BumpRank(b) > BumpRank(maxBump) {
			maxBump = b
		}
	}
	return maxBump, qualifying
}

// NextVersion computes the minimum legal next Version from latest given bump.
// If latest is a pre-release (e.g. v1.4.0-rc.1) and bump is Patch or Minor (not exceeding
// the pre-release's already-bumped target), graduating to v1.4.0 is returned unless
// bump is BumpMajor when Major hasn't changed.
func NextVersion(latest Version, bump BumpLevel) Version {
	if bump == BumpNone {
		if latest.IsRC {
			return Version{Major: latest.Major, Minor: latest.Minor, Patch: latest.Patch}
		}
		return Version{Major: latest.Major, Minor: latest.Minor, Patch: latest.Patch + 1}
	}
	if latest.IsRC {
		switch bump {
		case BumpMajor:
			if latest.Minor == 0 && latest.Patch == 0 {
				return Version{Major: latest.Major, Minor: 0, Patch: 0}
			}
			return Version{Major: latest.Major + 1, Minor: 0, Patch: 0}
		case BumpMinor:
			if latest.Patch == 0 {
				return Version{Major: latest.Major, Minor: latest.Minor, Patch: 0}
			}
			return Version{Major: latest.Major, Minor: latest.Minor + 1, Patch: 0}
		case BumpPatch:
			return Version{Major: latest.Major, Minor: latest.Minor, Patch: latest.Patch}
		}
	}
	switch bump {
	case BumpMajor:
		return Version{Major: latest.Major + 1, Minor: 0, Patch: 0}
	case BumpMinor:
		return Version{Major: latest.Major, Minor: latest.Minor + 1, Patch: 0}
	case BumpPatch:
		return Version{Major: latest.Major, Minor: latest.Minor, Patch: latest.Patch + 1}
	default:
		return latest
	}
}

// ClassifyBump returns the effective BumpLevel of moving from 'from' to 'to'.
// Returns BumpNone if 'to' is not monotonically greater than 'from'.
func ClassifyBump(from, to Version) BumpLevel {
	if to.Compare(from) <= 0 {
		return BumpNone
	}
	if to.Major > from.Major {
		return BumpMajor
	}
	if to.Minor > from.Minor {
		return BumpMinor
	}
	if to.Patch > from.Patch {
		return BumpPatch
	}
	// Same Major.Minor.Patch: pre-release progression (e.g. v1.4.0-rc.1 -> v1.4.0-rc.2 or v1.4.0).
	if from.IsRC {
		if to.Minor == 0 && to.Patch == 0 {
			return BumpMajor
		}
		if to.Patch == 0 {
			return BumpMinor
		}
		return BumpPatch
	}
	return BumpNone
}

// SatisfiesBump checks whether proposing target after latest (when latest is non-zero/present)
// satisfies minBump. Returns nil if valid or an actionable error if under-bumped.
func SatisfiesBump(hasLatest bool, latest, target Version, minBump BumpLevel) error {
	if !hasLatest {
		return nil
	}
	if target.Compare(latest) <= 0 {
		return fmt.Errorf("target %s is not monotonically greater than latest tag %s", target, latest)
	}
	if minBump == BumpNone {
		return nil
	}
	actual := ClassifyBump(latest, target)
	if BumpRank(actual) < BumpRank(minBump) {
		suggested := NextVersion(latest, minBump)
		return fmt.Errorf("proposed bump %s -> %s (%s) under-bumps required %s bump from commits (minimum legal next version: %s)",
			latest, target, actual, minBump, suggested)
	}
	return nil
}

// ValidateChangelogHeader checks that CHANGELOG.md content contains a heading matching version
// (e.g. "## [v1.4.0]" or "## v1.4.0").
func ValidateChangelogHeader(content, version string) error {
	v, err := Parse(version)
	if err != nil {
		return err
	}
	verStr := v.String()
	bareStr := strings.TrimPrefix(verStr, "v")

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}
		heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		if heading == "" {
			continue
		}
		if matchesVersionHeading(heading, verStr) || matchesVersionHeading(heading, bareStr) {
			return nil
		}
	}
	return fmt.Errorf("CHANGELOG.md does not contain a heading matching %s (expected e.g. '## [%s]' or '## %s')", verStr, verStr, verStr)
}

func matchesVersionHeading(heading, token string) bool {
	if strings.HasPrefix(heading, "["+token+"]") {
		rest := heading[len(token)+2:]
		return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '-' || rest[0] == '('
	}
	if strings.HasPrefix(heading, token) {
		rest := heading[len(token):]
		return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '-' || rest[0] == '('
	}
	return false
}
