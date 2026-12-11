package acorn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxEmbeddedSkillBytes = 512 * 1024

var nameRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var modelIdentifierRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/ ()-]{0,127}$`)

// ValidateName validates that an Acorn or skill name is a safe lowercase identifier.
func ValidateName(name string) error {
	if !nameRegexp.MatchString(name) {
		return fmt.Errorf("invalid acorn name %q: must match ^[a-z0-9][a-z0-9_-]{0,63}$", name)
	}
	return nil
}

// ValidateModelIdentifier validates that a model identifier is non-blank and free
// of control characters, path traversal, or shell metacharacters.
func ValidateModelIdentifier(model string) error {
	if strings.TrimSpace(model) == "" {
		return errors.New("model identifier cannot be blank")
	}
	if model != strings.TrimSpace(model) {
		return fmt.Errorf("invalid model identifier %q: must not have leading or trailing whitespace", model)
	}
	if strings.Contains(model, "..") {
		return fmt.Errorf("invalid model identifier %q: must not contain '..'", model)
	}
	if !modelIdentifierRegexp.MatchString(model) {
		return fmt.Errorf("invalid model identifier %q: must match ^[A-Za-z0-9][A-Za-z0-9._:/ ()-]{0,127}$", model)
	}
	return nil
}

// UnmarshalJSON decodes ModelDefaults strictly, rejecting unknown fields and
// distinguishing omitted keys from explicit blank or malformed model identifiers.
func (m *ModelDefaults) UnmarshalJSON(data []byte) error {
	var raw struct {
		CoS    *string `json:"cos"`
		CTO    *string `json:"cto"`
		Worker *string `json:"worker"`
		Critic *string `json:"critic"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing data in models")
	}
	for _, entry := range []struct {
		role string
		val  *string
		dst  *string
	}{
		{role: "cos", val: raw.CoS, dst: &m.CoS},
		{role: "cto", val: raw.CTO, dst: &m.CTO},
		{role: "worker", val: raw.Worker, dst: &m.Worker},
		{role: "critic", val: raw.Critic, dst: &m.Critic},
	} {
		if entry.val == nil {
			continue
		}
		if err := ValidateModelIdentifier(*entry.val); err != nil {
			return fmt.Errorf("models.%s: %w", entry.role, err)
		}
		*entry.dst = *entry.val
	}
	return nil
}

var deprecatedAliases = map[string]string{
	"threat-model":       "security",
	"software-architect": "architect",
	"web-agency":         "web-designer",
	"hostmaster":         "web-designer",
}

// ResolveAlias maps deprecated Acorn cartridge names to their canonical name.
func ResolveAlias(name string) (canonical string, deprecated bool) {
	trimmed := strings.TrimSpace(name)
	if target, ok := deprecatedAliases[trimmed]; ok {
		return target, true
	}
	return name, false
}

// FormatTierLabel formats a numeric Acorn tier (1..4) as a CLI label (e.g. "tier-1").
func FormatTierLabel(tier int) string {
	if tier < TierCore || tier > TierCustom {
		return "tier-?"
	}
	return fmt.Sprintf("tier-%d", tier)
}

// Load discovers and loads an Acorn cartridge by name using 3-tier precedence:
// org -> user -> builtin. When name is empty or whitespace, it returns (nil, nil)
// with zero side effects. Exact org/user overrides take precedence over aliases;
// otherwise deprecated aliases resolve to canonical org, user, or built-in
// cartridges with LoadedViaAlias populated.
func Load(name string, opts LoadOptions) (*Acorn, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	if err := ValidateName(name); err != nil {
		return nil, err
	}

	orgBase, hasOrg, err := resolveOrgTierBase(opts)
	if err != nil {
		return nil, err
	}
	if hasOrg {
		a, found, err := loadFromFSDir(orgBase, name, SourceOrg)
		if err != nil || found {
			return a, err
		}
	}

	userBase := resolveUserTierBase(opts)
	if userBase != "" {
		a, found, err := loadFromFSDir(userBase, name, SourceUser)
		if err != nil || found {
			return a, err
		}
	}

	builtinFS := opts.BuiltinFS
	if builtinFS == nil {
		builtinFS = DefaultBuiltinFS()
	}

	canon, deprecated := ResolveAlias(name)
	if deprecated {
		if hasOrg {
			a, found, err := loadFromFSDir(orgBase, canon, SourceOrg)
			if err != nil {
				return nil, err
			}
			if found {
				a.LoadedViaAlias = name
				return a, nil
			}
		}
		if userBase != "" {
			a, found, err := loadFromFSDir(userBase, canon, SourceUser)
			if err != nil {
				return nil, err
			}
			if found {
				a.LoadedViaAlias = name
				return a, nil
			}
		}
		a, found, err := loadFromBuiltinFS(builtinFS, canon)
		if err != nil {
			return nil, err
		}
		if found {
			a.LoadedViaAlias = name
			return a, nil
		}
	} else {
		a, found, err := loadFromBuiltinFS(builtinFS, name)
		if err != nil {
			return nil, err
		}
		if found {
			return a, nil
		}
	}

	return nil, fmt.Errorf("acorn %q not found", name)
}

// List enumerates valid Acorn cartridges across org, user, and builtin tiers,
// deduplicated by name with higher-precedence tiers winning, sorted by Name.
func List(opts LoadOptions) ([]Summary, error) {
	seen := make(map[string]Summary)

	if orgBase, ok, err := resolveOrgTierBase(opts); err != nil {
		return nil, err
	} else if ok {
		if err := collectFSSummaries(orgBase, SourceOrg, seen); err != nil {
			return nil, err
		}
	}

	if userBase := resolveUserTierBase(opts); userBase != "" {
		if err := collectFSSummaries(userBase, SourceUser, seen); err != nil {
			return nil, err
		}
	}

	builtinFS := opts.BuiltinFS
	if builtinFS == nil {
		builtinFS = DefaultBuiltinFS()
	}
	if err := collectBuiltinSummaries(builtinFS, seen); err != nil {
		return nil, err
	}

	out := make([]Summary, 0, len(seen))
	for _, s := range seen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func resolveGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

func resolveOrgTierBase(opts LoadOptions) (string, bool, error) {
	trimmed := strings.TrimSpace(opts.OrgPackDir)
	if trimmed == "" {
		return "", false, nil
	}
	absOrg, err := filepath.Abs(trimmed)
	if err != nil {
		return "", false, fmt.Errorf("resolve org-pack dir %q: %w", trimmed, err)
	}
	if _, err := os.Lstat(absOrg); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat org-pack dir %q: %w", absOrg, err)
	}
	canonOrg, err := filepath.EvalSymlinks(absOrg)
	if err != nil {
		return "", false, fmt.Errorf("canonicalise org-pack dir %q: %w", absOrg, err)
	}
	acornsDir := filepath.Join(canonOrg, "acorns")
	if _, err := os.Lstat(acornsDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat org-pack acorns dir %q: %w", acornsDir, err)
	}
	canonAcorns, err := filepath.EvalSymlinks(acornsDir)
	if err != nil {
		return "", false, fmt.Errorf("canonicalise org-pack acorns dir %q: %w", acornsDir, err)
	}
	if !pathWithinRoot(canonAcorns, canonOrg) {
		return "", false, fmt.Errorf("org-pack acorns dir %q escapes org-pack root %q via symlink", acornsDir, canonOrg)
	}
	return canonAcorns, true, nil
}

func resolveUserTierBase(opts LoadOptions) string {
	get := resolveGetenv(opts.Getenv)
	cfgDir := strings.TrimSpace(opts.XDGConfigHome)
	if cfgDir == "" {
		cfgDir = strings.TrimSpace(get("XDG_CONFIG_HOME"))
	}
	if cfgDir == "" {
		home := strings.TrimSpace(opts.HomeDir)
		if home == "" {
			home = strings.TrimSpace(get("HOME"))
		}
		if home == "" {
			if h, err := os.UserHomeDir(); err == nil {
				home = h
			}
		}
		if home == "" {
			return ""
		}
		cfgDir = filepath.Join(home, ".config")
	}
	joined := filepath.Join(cfgDir, "bsq", "acorns")
	if abs, err := filepath.Abs(joined); err == nil {
		return abs
	}
	return joined
}

func loadFromFSDir(tierBase, name string, source SourceKind) (*Acorn, bool, error) {
	if _, err := os.Lstat(tierBase); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat %s acorns dir %q: %w", source, tierBase, err)
	}
	canonBase, err := filepath.EvalSymlinks(tierBase)
	if err != nil {
		return nil, false, fmt.Errorf("canonicalise %s acorns dir %q: %w", source, tierBase, err)
	}
	expectedRoot := filepath.Join(canonBase, name)
	if _, err := os.Lstat(expectedRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat acorn %q: %w", name, err)
	}
	canonRoot, err := filepath.EvalSymlinks(expectedRoot)
	if err != nil {
		return nil, false, fmt.Errorf("resolve acorn %q: %w", name, err)
	}
	if !pathWithinRoot(canonRoot, expectedRoot) {
		return nil, false, fmt.Errorf("acorn %q escapes tier root %q via symlink", name, expectedRoot)
	}
	info, err := os.Stat(canonRoot)
	if err != nil {
		return nil, false, fmt.Errorf("stat acorn %q: %w", name, err)
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("acorn %q path %q is not a directory", name, canonRoot)
	}

	manifestPath, err := resolveSafeSubpath(canonRoot, "acorn.json")
	if err != nil {
		return nil, false, fmt.Errorf("acorn %q manifest: %w", name, err)
	}
	rawManifest, err := readBoundedOSFile(manifestPath, MaxManifestBytes)
	if err != nil {
		return nil, false, fmt.Errorf("read acorn %q manifest: %w", name, err)
	}
	manifest, err := parseManifest(name, rawManifest)
	if err != nil {
		return nil, false, err
	}
	if manifest.Tier == 0 {
		manifest.Tier = TierCustom
	}

	personas, err := loadFSPersonas(canonRoot)
	if err != nil {
		return nil, false, fmt.Errorf("acorn %q: %w", name, err)
	}
	rubric, err := loadFSRubric(canonRoot)
	if err != nil {
		return nil, false, fmt.Errorf("acorn %q: %w", name, err)
	}
	skills, err := loadFSSkills(canonRoot)
	if err != nil {
		return nil, false, fmt.Errorf("acorn %q: %w", name, err)
	}

	return &Acorn{
		Manifest:     manifest,
		Source:       source,
		RootDir:      canonRoot,
		Personas:     personas,
		CriticRubric: rubric,
		Skills:       skills,
	}, true, nil
}

func loadFSPersonas(root string) (map[string]string, error) {
	personas := make(map[string]string)
	for _, role := range ValidPersonaRoles {
		rel := filepath.Join("personas", role+".md")
		resolved, err := resolveSafeSubpath(root, rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("persona %q: %w", role, err)
		}
		raw, err := readBoundedOSFile(resolved, MaxPersonaBytes)
		if err != nil {
			return nil, fmt.Errorf("read persona %q: %w", role, err)
		}
		personas[role] = string(raw)
	}
	return personas, nil
}

func loadFSRubric(root string) (string, error) {
	resolved, err := resolveSafeSubpath(root, "critic-rubric.md")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("critic-rubric.md: %w", err)
	}
	raw, err := readBoundedOSFile(resolved, MaxRubricBytes)
	if err != nil {
		return "", fmt.Errorf("read critic-rubric.md: %w", err)
	}
	return string(raw), nil
}

func loadFSSkills(root string) ([]Skill, error) {
	skillsRoot, err := resolveSafeSubpath(root, "skills")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("skills dir: %w", err)
	}
	info, err := os.Stat(skillsRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("skills path %q is not a directory", skillsRoot)
	}

	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil, fmt.Errorf("read skills dir: %w", err)
	}

	var skills []Skill
	for _, entry := range entries {
		skillName := entry.Name()
		if skillName == ".gitkeep" {
			continue
		}
		skillDir, err := resolveSafeSubpath(root, filepath.Join("skills", skillName))
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", skillName, err)
		}
		st, err := os.Stat(skillDir)
		if err != nil || !st.IsDir() {
			continue
		}
		if err := ValidateName(skillName); err != nil {
			return nil, fmt.Errorf("invalid skill name %q: %w", skillName, err)
		}
		skillMD, err := resolveSafeSubpath(root, filepath.Join("skills", skillName, "SKILL.md"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("skill %q SKILL.md: %w", skillName, err)
		}
		mdInfo, err := os.Stat(skillMD)
		if err != nil || mdInfo.IsDir() {
			continue
		}
		skills = append(skills, Skill{
			Name: skillName,
			Dir:  skillDir,
		})
	}
	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

func loadFromBuiltinFS(fsys fs.FS, name string) (*Acorn, bool, error) {
	manifestPath := path.Join(name, "acorn.json")
	if _, err := fs.Stat(fsys, manifestPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat builtin acorn %q manifest: %w", name, err)
	}

	rawManifest, err := readBoundedFSFile(fsys, manifestPath, MaxManifestBytes)
	if err != nil {
		return nil, false, fmt.Errorf("read builtin acorn %q manifest: %w", name, err)
	}
	manifest, err := parseManifest(name, rawManifest)
	if err != nil {
		return nil, false, err
	}
	if manifest.Tier == 0 {
		manifest.Tier = TierCore
	}

	personas := make(map[string]string)
	for _, role := range ValidPersonaRoles {
		p := path.Join(name, "personas", role+".md")
		raw, err := readBoundedFSFile(fsys, p, MaxPersonaBytes)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, false, fmt.Errorf("builtin acorn %q persona %q: %w", name, role, err)
		}
		personas[role] = string(raw)
	}

	var rubric string
	if raw, err := readBoundedFSFile(fsys, path.Join(name, "critic-rubric.md"), MaxRubricBytes); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, false, fmt.Errorf("builtin acorn %q critic-rubric.md: %w", name, err)
		}
	} else {
		rubric = string(raw)
	}

	skills, err := loadBuiltinSkills(fsys, name)
	if err != nil {
		return nil, false, fmt.Errorf("builtin acorn %q: %w", name, err)
	}

	return &Acorn{
		Manifest:     manifest,
		Source:       SourceBuiltin,
		Personas:     personas,
		CriticRubric: rubric,
		Skills:       skills,
	}, true, nil
}

func loadBuiltinSkills(fsys fs.FS, acornName string) ([]Skill, error) {
	skillsRoot := path.Join(acornName, "skills")
	entries, err := fs.ReadDir(fsys, skillsRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read builtin skills dir: %w", err)
	}

	var skills []Skill
	for _, entry := range entries {
		skillName := entry.Name()
		if !entry.IsDir() || skillName == ".gitkeep" {
			continue
		}
		if err := ValidateName(skillName); err != nil {
			return nil, fmt.Errorf("invalid skill name %q: %w", skillName, err)
		}
		skillDir := path.Join(skillsRoot, skillName)
		skillMD := path.Join(skillDir, "SKILL.md")
		mdInfo, err := fs.Stat(fsys, skillMD)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if mdInfo.IsDir() {
			continue
		}

		files := make(map[string][]byte)
		var totalBytes int
		walkErr := fs.WalkDir(fsys, skillDir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.IsDir() {
				return nil
			}
			rel := strings.TrimPrefix(p, skillDir+"/")
			if rel == "" || rel == p {
				return nil
			}
			data, err := readBoundedFSFileRaw(fsys, p, maxEmbeddedSkillBytes-totalBytes)
			if err != nil {
				return fmt.Errorf("skill %q file %q: %w", skillName, rel, err)
			}
			totalBytes += len(data)
			files[rel] = data
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
		skills = append(skills, Skill{
			Name:  skillName,
			Files: files,
		})
	}
	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

func collectFSSummaries(tierBase string, source SourceKind, seen map[string]Summary) error {
	entries, err := os.ReadDir(tierBase)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s acorns dir %q: %w", source, tierBase, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".gitkeep" {
			continue
		}
		// Only inspect directory entries (including symlinks to directories).
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		if err := ValidateName(name); err != nil {
			return err
		}
		a, found, err := loadFromFSDir(tierBase, name, source)
		if err != nil {
			return err
		}
		if found {
			seen[name] = summaryFromAcorn(a)
		}
	}
	return nil
}

func collectBuiltinSummaries(fsys fs.FS, seen map[string]Summary) error {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read builtin cartridges dir: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || name == ".gitkeep" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		if err := ValidateName(name); err != nil {
			return err
		}
		a, found, err := loadFromBuiltinFS(fsys, name)
		if err != nil {
			return err
		}
		if found {
			seen[name] = summaryFromAcorn(a)
		}
	}
	return nil
}

func summaryFromAcorn(a *Acorn) Summary {
	return Summary{
		Name:         a.Manifest.Name,
		Version:      a.Manifest.Version,
		Tier:         a.Manifest.Tier,
		Aliases:      a.Manifest.Aliases,
		Description:  a.Manifest.Description,
		ArtifactMode: a.Manifest.ArtifactMode,
		Source:       a.Source,
	}
}

func parseManifest(expectedName string, raw []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("parse acorn %q manifest: %w", expectedName, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Manifest{}, fmt.Errorf("parse acorn %q manifest: unexpected trailing data", expectedName)
	}

	if m.Name == "" {
		m.Name = expectedName
	} else if m.Name != expectedName {
		return Manifest{}, fmt.Errorf("acorn %q manifest name %q does not match directory name", expectedName, m.Name)
	}

	if m.Tier != 0 && (m.Tier < TierCore || m.Tier > TierCustom) {
		return Manifest{}, fmt.Errorf("acorn %q invalid tier %d: must be between %d and %d", expectedName, m.Tier, TierCore, TierCustom)
	}
	for _, alias := range m.Aliases {
		if err := ValidateName(alias); err != nil {
			return Manifest{}, fmt.Errorf("acorn %q invalid alias %q: %w", expectedName, alias, err)
		}
	}

	if m.ArtifactMode == "" {
		m.ArtifactMode = ArtifactModeCode
	}
	switch m.ArtifactMode {
	case ArtifactModeCode, ArtifactModeProof, ArtifactModeDocument:
	default:
		return Manifest{}, fmt.Errorf("acorn %q invalid artifact_mode %q", expectedName, m.ArtifactMode)
	}

	for i := range m.Verify.Layer1Commands {
		cmd := &m.Verify.Layer1Commands[i]
		if strings.TrimSpace(cmd.Name) == "" {
			return Manifest{}, fmt.Errorf("acorn %q layer1_commands[%d] missing name", expectedName, i)
		}
		if strings.TrimSpace(cmd.Command) == "" {
			return Manifest{}, fmt.Errorf("acorn %q layer1_commands[%d] (%s) missing command", expectedName, i, cmd.Name)
		}
		if cmd.Severity == "" {
			cmd.Severity = "blocking"
		}
		switch cmd.Severity {
		case "blocking", "advisory":
		default:
			return Manifest{}, fmt.Errorf("acorn %q layer1_commands[%d] (%s) invalid severity %q", expectedName, i, cmd.Name, cmd.Severity)
		}
	}

	if m.Backfill != nil && strings.TrimSpace(m.Backfill.Prompt) == "" {
		return Manifest{}, fmt.Errorf("acorn %q backfill.prompt must be non-empty when backfill is configured", expectedName)
	}

	return m, nil
}

func resolveSafeSubpath(root, rel string) (string, error) {
	joined := filepath.Join(root, rel)
	if _, err := os.Lstat(joined); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(resolved, root) {
		return "", fmt.Errorf("path %q escapes cartridge root %q via symlink", rel, root)
	}
	return resolved, nil
}

func pathWithinRoot(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	t := filepath.Clean(target)
	r := filepath.Clean(root)
	if !filepath.IsAbs(t) || !filepath.IsAbs(r) {
		return false
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func readBoundedOSFile(filePath string, maxBytes int) ([]byte, error) {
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

	data, err := readBoundedReader(f, maxBytes)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("file %q is not valid UTF-8", filePath)
	}
	return data, nil
}

func readBoundedFSFile(fsys fs.FS, filePath string, maxBytes int) ([]byte, error) {
	data, err := readBoundedFSFileRaw(fsys, filePath, maxBytes)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("file %q is not valid UTF-8", filePath)
	}
	return data, nil
}

func readBoundedFSFileRaw(fsys fs.FS, filePath string, maxBytes int) ([]byte, error) {
	f, err := fsys.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", filePath)
	}
	if info.Size() > int64(maxBytes) {
		return nil, fmt.Errorf("file %q exceeds max size of %d bytes", filePath, maxBytes)
	}
	return readBoundedReader(f, maxBytes)
}

func readBoundedReader(r io.Reader, maxBytes int) ([]byte, error) {
	if maxBytes < 0 {
		return nil, fmt.Errorf("exceeds max size")
	}
	data, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("exceeds max size of %d bytes", maxBytes)
	}
	return data, nil
}
