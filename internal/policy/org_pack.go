package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

const rubricTruncatedSuffix = "\n\n[truncated: custom critic rubric exceeded 16 KB limit]"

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
	if pack.CriticRubric, err = loadOrgPackRubric(canonRoot); err != nil {
		return nil, err
	}
	if pack.Linters, err = loadOrgPackLinters(canonRoot); err != nil {
		return nil, err
	}
	if pack.SkillDirs, err = discoverOrgPackSkills(canonRoot); err != nil {
		return nil, err
	}
	return pack, nil
}

func resolveSafePackSubpath(packRoot, rel string) (string, error) {
	resolved, err := standards.ResolveSafeSubpath(packRoot, rel)
	if errors.Is(err, standards.ErrPathEscape) {
		return "", fmt.Errorf("org-pack path %q escapes pack root %q via symlink", rel, packRoot)
	}
	return resolved, err
}

func readSafePackFile(packRoot, rel string) ([]byte, bool, error) {
	resolved, err := resolveSafePackSubpath(packRoot, rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, false, fmt.Errorf("read org-pack %s: %w", rel, err)
	}
	return raw, true, nil
}

func loadOrgPackPolicy(packRoot string, out *OrgPackPolicy) error {
	mergePolicy := func(p OrgPackPolicy) {
		out.ForbiddenGlobs = MergeForbiddenGlobs(out.ForbiddenGlobs, p.ForbiddenGlobs)
		out.RequiredChecks = MergeRequiredChecks(out.RequiredChecks, p.RequiredChecks)
	}
	for _, name := range []string{"policy.json", "forbidden-globs.json"} {
		raw, ok, err := readSafePackFile(packRoot, name)
		if err != nil {
			return err
		}
		if !ok || len(strings.TrimSpace(string(raw))) == 0 {
			continue
		}
		if name == "forbidden-globs.json" {
			var globs []string
			if err := json.Unmarshal(raw, &globs); err == nil {
				out.ForbiddenGlobs = MergeForbiddenGlobs(out.ForbiddenGlobs, globs)
				continue
			}
		}
		var p OrgPackPolicy
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("parse org-pack %s: %w", name, err)
		}
		mergePolicy(p)
	}
	return nil
}

// ReadBoundedRubricFile reads a custom critic rubric file up to MaxCriticRubricBytes.
func ReadBoundedRubricFile(f *os.File, path string) (string, error) {
	text, err := standards.ReadTruncatedReader(f, bsq.MaxCriticRubricBytes, rubricTruncatedSuffix)
	if err != nil {
		return "", fmt.Errorf("read critic rubric %s: %w", path, err)
	}
	return text, nil
}

func loadOrgPackRubric(packRoot string) (string, error) {
	resolved, err := resolveSafePackSubpath(packRoot, "critic-rubric.md")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	text, err := standards.ReadTruncatedUTF8(resolved, bsq.MaxCriticRubricBytes, rubricTruncatedSuffix)
	if err != nil {
		return "", fmt.Errorf("read critic rubric %s: %w", resolved, err)
	}
	return text, nil
}

func loadOrgPackLinters(packRoot string) ([]OrgPackLinter, error) {
	raw, ok, err := readSafePackFile(packRoot, "linters.json")
	if err != nil || !ok {
		return nil, err
	}
	linters, err := ParseLintersJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse org-pack linters.json: %w", err)
	}
	return linters, nil
}

// ParseLintersJSON parses an org-pack linters.json payload.
func ParseLintersJSON(raw []byte) ([]OrgPackLinter, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var list []OrgPackLinter
	if err := json.Unmarshal(raw, &list); err != nil {
		var wrapper struct {
			Linters []OrgPackLinter `json:"linters"`
		}
		if err2 := json.Unmarshal(raw, &wrapper); err2 != nil {
			return nil, err2
		}
		list = wrapper.Linters
	}
	out := make([]OrgPackLinter, 0, len(list))
	for _, l := range list {
		if norm, ok := normaliseLinterEntry(l); ok {
			out = append(out, norm)
		}
	}
	return out, nil
}

func normaliseLinterEntry(l OrgPackLinter) (OrgPackLinter, bool) {
	l.Name, l.Command = strings.TrimSpace(l.Name), strings.TrimSpace(l.Command)
	if strings.EqualFold(strings.TrimSpace(l.Severity), "blocking") {
		l.Severity = "blocking"
	} else {
		l.Severity = "advisory"
	}
	return l, l.Name != "" || l.Command != ""
}

func isValidSkillName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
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
		if st, err := os.Stat(skillDir); err != nil || !st.IsDir() {
			continue
		}
		skillMD, err := resolveSafePackSubpath(packRoot, filepath.Join("skills", name, "SKILL.md"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if mdInfo, err := os.Stat(skillMD); err != nil || mdInfo.IsDir() {
			continue
		}
		if err := validateSkillTree(packRoot, skillDir, make(map[string]bool)); err != nil {
			return nil, err
		}
		skills = append(skills, name)
	}
	return skills, nil
}

func validateSkillTree(packRoot, dir string, visited map[string]bool) error {
	canonDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !standards.IsPathWithinRoot(packRoot, canonDir) {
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
		rel, err := filepath.Rel(packRoot, filepath.Join(canonDir, entry.Name()))
		if err != nil {
			return err
		}
		resolved, err := resolveSafePackSubpath(packRoot, rel)
		if err != nil {
			return err
		}
		if info, err := os.Stat(resolved); err != nil {
			return err
		} else if info.IsDir() {
			if err := validateSkillTree(packRoot, resolved, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

// MergeForbiddenGlobs returns the monotonic union of orgGlobs and repoGlobs.
func MergeForbiddenGlobs(orgGlobs, repoGlobs []string) []string {
	return standards.MergeMonotonicStrings(orgGlobs, repoGlobs)
}

// MergeRequiredChecks returns the monotonic union of orgChecks and repoChecks.
func MergeRequiredChecks(orgChecks, repoChecks []string) []string {
	return standards.MergeMonotonicStrings(orgChecks, repoChecks)
}

// MergeCriticRubric prepends the mandatory organisation rubric ahead of any repository-level rubric.
func MergeCriticRubric(orgRubric, repoRubric string) string {
	return standards.MergeRubricSections(OrgRubricHeading, orgRubric, RepoRubricHeading, repoRubric)
}

// MergeOrgAndRepoLinters performs a monotonic merge of org-pack linters and repo linters.
func MergeOrgAndRepoLinters(orgLinters, repoLinters []OrgPackLinter) []OrgPackLinter {
	return standards.MergeLinters(
		orgLinters, repoLinters, normaliseLinterEntry,
		func(l OrgPackLinter) string { return l.Name },
		func(l OrgPackLinter) bool { return l.Severity == "advisory" },
		func(l OrgPackLinter) bool { return l.Severity == "blocking" },
		func(l OrgPackLinter) OrgPackLinter { l.Severity = "blocking"; return l },
	)
}

// SyncOrgPackSkills symlinks each valid skills/<name> directory from packDir into
// <workdir>/.agents/skills/<name> and <workdir>/.claude/skills/<name>.
func SyncOrgPackSkills(packDir, workdir string) ([]string, error) {
	if strings.TrimSpace(packDir) == "" {
		return nil, nil
	}
	pack, err := LoadOrgPack(packDir)
	if err != nil || pack == nil || len(pack.SkillDirs) == 0 {
		return nil, err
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
			if err := ensureSkillSymlink(src, filepath.Join(root, name), name); err != nil {
				return synced, err
			}
		}
		synced = append(synced, name)
	}
	return synced, nil
}

func ensureSkillSymlink(src, dst, name string) error {
	if info, err := os.Lstat(dst); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("cannot sync org-pack skill %q: %s already exists and is not a symlink", name, dst)
		}
		if existing, readErr := os.Readlink(dst); readErr == nil && existing == src {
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
