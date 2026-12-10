package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	// OrgRubricHeading is the mandatory section heading prepended by MergeCriticRubric.
	OrgRubricHeading = "## Organisation Standards (Org Pack — Mandatory)"
	// RepoRubricHeading is the standard section heading for per-repo critic rubrics.
	RepoRubricHeading = "## Repository Coding Standards (Custom Rubric)"
)

// OrgPackPolicy defines organisation-wide monotonic policy constraints loaded
// from policy.json (or forbidden-globs.json) inside an org-pack directory.
type OrgPackPolicy struct {
	ForbiddenGlobs []string `json:"forbidden_globs,omitempty"`
	RequiredChecks []string `json:"required_checks,omitempty"`
}

// OrgPackLinter defines a linter check entry loaded from linters.json.
type OrgPackLinter struct {
	Name           string   `json:"name"`
	Command        string   `json:"command"`
	Args           []string `json:"args,omitempty"`
	Severity       string   `json:"severity,omitempty"` // "blocking" | "advisory"
	Languages      []string `json:"languages,omitempty"`
	Patterns       []string `json:"patterns,omitempty"`
	Optional       bool     `json:"optional,omitempty"`
	SkipIfMissing  bool     `json:"skip_if_missing,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	Format         string   `json:"format,omitempty"` // "line" | "json" | "auto"
}

// OrgPack holds the validated, read-only organisation pack contents.
type OrgPack struct {
	Dir          string
	Policy       OrgPackPolicy
	CriticRubric string
	Linters      []OrgPackLinter
	SkillDirs    []string
}

// LoadOrgPack loads an optional read-only organisation pack directory.
// When dir is empty, it returns (nil, nil) with zero side effects.
func LoadOrgPack(dir string) (*OrgPack, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil, nil
	}

	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("resolve org-pack dir %q: %w", trimmed, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("stat org-pack dir %q: %w", absDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("org-pack path %q is not a directory", absDir)
	}
	canonRoot, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return nil, fmt.Errorf("canonicalise org-pack dir %q: %w", absDir, err)
	}

	pack := &OrgPack{Dir: canonRoot}

	if err := loadOrgPackPolicy(canonRoot, &pack.Policy); err != nil {
		return nil, err
	}
	if rubric, err := loadOrgPackRubric(canonRoot); err != nil {
		return nil, err
	} else {
		pack.CriticRubric = rubric
	}
	if linters, err := loadOrgPackLinters(canonRoot); err != nil {
		return nil, err
	} else {
		pack.Linters = linters
	}
	if skills, err := discoverOrgPackSkills(canonRoot); err != nil {
		return nil, err
	} else {
		pack.SkillDirs = skills
	}

	return pack, nil
}

func resolveSafePackSubpath(packRoot, rel string) (string, error) {
	joined := filepath.Join(packRoot, rel)
	if _, err := os.Lstat(joined); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(resolved, packRoot) {
		return "", fmt.Errorf("org-pack path %q escapes pack root %q via symlink", rel, packRoot)
	}
	return resolved, nil
}

func loadOrgPackPolicy(packRoot string, out *OrgPackPolicy) error {
	if resolved, err := resolveSafePackSubpath(packRoot, "policy.json"); err == nil {
		raw, readErr := os.ReadFile(resolved)
		if readErr != nil {
			return fmt.Errorf("read org-pack policy.json: %w", readErr)
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var p OrgPackPolicy
			if unmarshalErr := json.Unmarshal(raw, &p); unmarshalErr != nil {
				return fmt.Errorf("parse org-pack policy.json: %w", unmarshalErr)
			}
			out.ForbiddenGlobs = MergeForbiddenGlobs(out.ForbiddenGlobs, p.ForbiddenGlobs)
			out.RequiredChecks = MergeRequiredChecks(out.RequiredChecks, p.RequiredChecks)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if resolved, err := resolveSafePackSubpath(packRoot, "forbidden-globs.json"); err == nil {
		raw, readErr := os.ReadFile(resolved)
		if readErr != nil {
			return fmt.Errorf("read org-pack forbidden-globs.json: %w", readErr)
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var globs []string
			if unmarshalErr := json.Unmarshal(raw, &globs); unmarshalErr == nil {
				out.ForbiddenGlobs = MergeForbiddenGlobs(out.ForbiddenGlobs, globs)
			} else {
				var p OrgPackPolicy
				if objErr := json.Unmarshal(raw, &p); objErr != nil {
					return fmt.Errorf("parse org-pack forbidden-globs.json: %w", unmarshalErr)
				}
				out.ForbiddenGlobs = MergeForbiddenGlobs(out.ForbiddenGlobs, p.ForbiddenGlobs)
				out.RequiredChecks = MergeRequiredChecks(out.RequiredChecks, p.RequiredChecks)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readBoundedRubricFile(f *os.File, path string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(f, MaxCriticRubricBytes+1))
	if err != nil {
		return "", fmt.Errorf("read critic rubric %s: %w", path, err)
	}
	if len(data) > MaxCriticRubricBytes {
		limit := MaxCriticRubricBytes - len(rubricTruncatedSuffix)
		if limit < 0 {
			limit = 0
		}
		for limit > 0 && !utf8.Valid(data[:limit]) {
			limit--
		}
		return strings.TrimSpace(string(data[:limit])) + rubricTruncatedSuffix, nil
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return "", nil
	}
	return trimmed, nil
}

func loadOrgPackRubric(packRoot string) (string, error) {
	resolved, err := resolveSafePackSubpath(packRoot, "critic-rubric.md")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", fmt.Errorf("open org-pack critic-rubric.md: %w", err)
	}
	defer func() { _ = f.Close() }()
	return readBoundedRubricFile(f, resolved)
}

func loadOrgPackLinters(packRoot string) ([]OrgPackLinter, error) {
	resolved, err := resolveSafePackSubpath(packRoot, "linters.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("read org-pack linters.json: %w", err)
	}
	linters, err := parseLintersJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse org-pack linters.json: %w", err)
	}
	return linters, nil
}

// parseLintersJSON parses linters.json supporting both JSON array [...] and
// object {"linters": [...]} shapes, normalising each entry.
func parseLintersJSON(raw []byte) ([]OrgPackLinter, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}

	var list []OrgPackLinter
	if err := json.Unmarshal(raw, &list); err == nil {
		return normaliseLinters(list), nil
	}
	var wrapper struct {
		Linters []OrgPackLinter `json:"linters"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return nil, err
	}
	return normaliseLinters(wrapper.Linters), nil
}

func normaliseLinters(in []OrgPackLinter) []OrgPackLinter {
	out := make([]OrgPackLinter, 0, len(in))
	for _, l := range in {
		l.Name = strings.TrimSpace(l.Name)
		l.Command = strings.TrimSpace(l.Command)
		l.Severity = normaliseLinterSeverity(l.Severity)
		if l.Name == "" && l.Command == "" {
			continue
		}
		out = append(out, l)
	}
	return out
}

func normaliseLinterSeverity(sev string) string {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "blocking":
		return "blocking"
	case "advisory":
		return "advisory"
	default:
		return "advisory"
	}
}

func isValidSkillName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

func discoverOrgPackSkills(packRoot string) ([]string, error) {
	skillsRoot, err := resolveSafePackSubpath(packRoot, "skills")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	info, err := os.Stat(skillsRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("org-pack skills path %q is not a directory", skillsRoot)
	}

	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil, fmt.Errorf("read org-pack skills dir: %w", err)
	}

	var skills []string
	for _, entry := range entries {
		name := entry.Name()
		if !isValidSkillName(name) {
			return nil, fmt.Errorf("invalid org-pack skill name %q", name)
		}
		skillDir, err := resolveSafePackSubpath(packRoot, filepath.Join("skills", name))
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(skillDir)
		if err != nil || !st.IsDir() {
			continue
		}
		skillMD, err := resolveSafePackSubpath(packRoot, filepath.Join("skills", name, "SKILL.md"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		mdInfo, err := os.Stat(skillMD)
		if err != nil || mdInfo.IsDir() {
			continue
		}
		if err := validateSkillTree(packRoot, skillDir, make(map[string]bool)); err != nil {
			return nil, err
		}
		skills = append(skills, name)
	}
	return skills, nil
}

// validateSkillTree recursively verifies that every file, subdirectory, and
// symlink inside a discovered skill directory stays within packRoot.
func validateSkillTree(packRoot, dir string, visited map[string]bool) error {
	canonDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !pathWithinRoot(canonDir, packRoot) {
		return fmt.Errorf("org-pack path %q escapes pack root %q via symlink", dir, packRoot)
	}
	if visited[canonDir] {
		return nil
	}
	visited[canonDir] = true

	entries, err := os.ReadDir(canonDir)
	if err != nil {
		return fmt.Errorf("read org-pack skill dir %q: %w", canonDir, err)
	}
	for _, entry := range entries {
		childPath := filepath.Join(canonDir, entry.Name())
		rel, err := filepath.Rel(packRoot, childPath)
		if err != nil {
			return err
		}
		resolved, err := resolveSafePackSubpath(packRoot, rel)
		if err != nil {
			return err
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := validateSkillTree(packRoot, resolved, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

// MergeForbiddenGlobs returns the monotonic union of orgGlobs and repoGlobs.
// Organisation-level globs are always preserved and cannot be removed or
// weakened by repository configuration.
func MergeForbiddenGlobs(orgGlobs, repoGlobs []string) []string {
	return mergeUniqueStrings(orgGlobs, repoGlobs)
}

// MergeRequiredChecks returns the monotonic union of orgChecks and repoChecks.
func MergeRequiredChecks(orgChecks, repoChecks []string) []string {
	return mergeUniqueStrings(orgChecks, repoChecks)
}

func mergeUniqueStrings(primary, secondary []string) []string {
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	out := make([]string, 0, len(primary)+len(secondary))
	appendUnique := func(items []string) {
		for _, item := range items {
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
	}
	appendUnique(primary)
	appendUnique(secondary)
	return out
}

// MergeCriticRubric prepends the mandatory organisation rubric ahead of any
// repository-level rubric so repo rules can add standards without overriding or
// erasing org rules.
func MergeCriticRubric(orgRubric, repoRubric string) string {
	orgTrim := strings.TrimSpace(orgRubric)
	repoTrim := strings.TrimSpace(repoRubric)
	switch {
	case orgTrim == "" && repoTrim == "":
		return ""
	case orgTrim == "":
		return repoTrim
	case repoTrim == "":
		return OrgRubricHeading + "\n" + orgTrim
	default:
		return OrgRubricHeading + "\n" + orgTrim + "\n\n" + RepoRubricHeading + "\n" + repoTrim
	}
}

// MergeOrgAndRepoLinters performs a monotonic merge of org-pack linters and
// repo linters. Org linters can never be removed or downgraded from blocking to
// advisory by repo configuration; repos may add extra linters or upgrade an
// advisory org linter to blocking.
func MergeOrgAndRepoLinters(orgLinters, repoLinters []OrgPackLinter) []OrgPackLinter {
	normOrg := normaliseLinters(orgLinters)
	normRepo := normaliseLinters(repoLinters)

	out := make([]OrgPackLinter, 0, len(normOrg)+len(normRepo))
	idxByName := make(map[string]int, len(normOrg)+len(normRepo))

	for _, l := range normOrg {
		key := strings.ToLower(l.Name)
		if key != "" {
			if _, exists := idxByName[key]; exists {
				continue
			}
			idxByName[key] = len(out)
		}
		out = append(out, l)
	}

	for _, r := range normRepo {
		key := strings.ToLower(r.Name)
		if key != "" {
			if idx, exists := idxByName[key]; exists {
				// Org linter exists: never remove or downgrade blocking -> advisory,
				// and never weaken org command; only allow advisory -> blocking upgrade.
				if out[idx].Severity == "advisory" && r.Severity == "blocking" {
					out[idx].Severity = "blocking"
				}
				continue
			}
			idxByName[key] = len(out)
		}
		out = append(out, r)
	}
	return out
}

// SyncOrgPackSkills symlinks each valid skills/<name> directory (containing
// SKILL.md) from packDir into <workdir>/.agents/skills/<name> and
// <workdir>/.claude/skills/<name>. It is idempotent, never clobbers non-symlink
// user directories, and does nothing when packDir is empty.
func SyncOrgPackSkills(packDir, workdir string) ([]string, error) {
	if strings.TrimSpace(packDir) == "" {
		return nil, nil
	}
	pack, err := LoadOrgPack(packDir)
	if err != nil {
		return nil, err
	}
	if pack == nil || len(pack.SkillDirs) == 0 {
		return nil, nil
	}
	absWorkdir, err := filepath.Abs(strings.TrimSpace(workdir))
	if err != nil {
		return nil, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}

	targetRoots := []string{
		filepath.Join(absWorkdir, ".agents", "skills"),
		filepath.Join(absWorkdir, ".claude", "skills"),
	}

	synced := make([]string, 0, len(pack.SkillDirs))
	for _, name := range pack.SkillDirs {
		if !isValidSkillName(name) {
			return synced, fmt.Errorf("invalid org-pack skill name %q", name)
		}
		src := filepath.Join(pack.Dir, "skills", name)
		for _, root := range targetRoots {
			if err := os.MkdirAll(root, 0o755); err != nil {
				return synced, fmt.Errorf("create skills dir %s: %w", root, err)
			}
			dst := filepath.Join(root, name)
			if err := ensureSkillSymlink(src, dst, name); err != nil {
				return synced, err
			}
		}
		synced = append(synced, name)
	}
	return synced, nil
}

func ensureSkillSymlink(src, dst, name string) error {
	info, err := os.Lstat(dst)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("cannot sync org-pack skill %q: %s already exists and is not a symlink", name, dst)
		}
		existing, readErr := os.Readlink(dst)
		if readErr == nil && existing == src {
			return nil
		}
		if rmErr := os.Remove(dst); rmErr != nil {
			return fmt.Errorf("replace stale org-pack skill symlink %s: %w", dst, rmErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat skill target %s: %w", dst, err)
	}
	if err := os.Symlink(src, dst); err != nil {
		return fmt.Errorf("symlink org-pack skill %q (%s -> %s): %w", name, dst, src, err)
	}
	return nil
}
