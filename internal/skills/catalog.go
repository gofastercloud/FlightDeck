package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Category classifies an embedded progressive-disclosure skill pack.
type Category string

const (
	CategoryLanguage  Category = "language"
	CategoryFramework Category = "framework"
	CategoryMeta      Category = "meta"
)

// Pack represents an embedded progressive-disclosure SKILL.md pack.
type Pack struct {
	Name        string   `json:"name"`
	Category    Category `json:"category"`
	Description string   `json:"description"`
	Content     string   `json:"-"`
}

var (
	validPackNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	catalogList     []Pack
	catalogByName   map[string]Pack
)

func init() {
	packs, byName, err := loadEmbeddedCatalog()
	if err != nil {
		panic(fmt.Sprintf("skills: load embedded catalog: %v", err))
	}
	catalogList = packs
	catalogByName = byName
}

func loadEmbeddedCatalog() ([]Pack, map[string]Pack, error) {
	entries, err := fs.ReadDir(embeddedPacks, "packs")
	if err != nil {
		return nil, nil, err
	}
	packs := make([]Pack, 0, len(entries))
	byName := make(map[string]Pack, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirName := entry.Name()
		if !validPackNameRe.MatchString(dirName) {
			return nil, nil, fmt.Errorf("invalid embedded pack directory %q", dirName)
		}
		raw, readErr := fs.ReadFile(embeddedPacks, "packs/"+dirName+"/SKILL.md")
		if readErr != nil {
			return nil, nil, fmt.Errorf("read %s/SKILL.md: %w", dirName, readErr)
		}
		pack, parseErr := parseSkillPack(dirName, string(raw))
		if parseErr != nil {
			return nil, nil, fmt.Errorf("parse %s/SKILL.md: %w", dirName, parseErr)
		}
		packs = append(packs, pack)
		byName[pack.Name] = pack
	}
	sort.Slice(packs, func(i, j int) bool {
		return packs[i].Name < packs[j].Name
	})
	return packs, byName, nil
}

func parseSkillPack(dirName, content string) (Pack, error) {
	name, cat, desc := parseFrontmatter(content)
	if name == "" {
		name = dirName
	}
	if name != dirName {
		return Pack{}, fmt.Errorf("frontmatter name %q does not match directory %q", name, dirName)
	}
	category := Category(strings.ToLower(strings.TrimSpace(cat)))
	switch category {
	case CategoryLanguage, CategoryFramework, CategoryMeta:
	default:
		return Pack{}, fmt.Errorf("invalid category %q", cat)
	}
	if strings.TrimSpace(desc) == "" {
		return Pack{}, errors.New("missing frontmatter description")
	}
	return Pack{
		Name:        name,
		Category:    category,
		Description: desc,
		Content:     content,
	}, nil
}

func parseFrontmatter(content string) (name, category, description string) {
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", ""
	}
	for _, raw := range lines[1:] {
		line := strings.TrimSpace(raw)
		if line == "---" {
			break
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(key))
		v := strings.TrimSpace(val)
		v = strings.Trim(v, `"'`)
		switch k {
		case "name":
			name = v
		case "category":
			category = v
		case "description":
			description = v
		}
	}
	return name, category, description
}

// List returns all embedded skill packs sorted deterministically by name.
func List() []Pack {
	out := make([]Pack, len(catalogList))
	copy(out, catalogList)
	return out
}

// Get returns an embedded skill pack by name.
func Get(name string) (Pack, bool) {
	p, ok := catalogByName[strings.TrimSpace(name)]
	return p, ok
}

// Detect deterministically inspects project manifests in workdir and returns
// sorted matching embedded skill pack names.
func Detect(workdir string) []string {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}
	info, err := os.Stat(workdir)
	if err != nil || !info.IsDir() {
		return nil
	}

	detected := make(map[string]struct{})
	add := func(name string) {
		if _, ok := catalogByName[name]; ok {
			detected[name] = struct{}{}
		}
	}

	if regularFileExists(filepath.Join(workdir, "go.mod")) {
		add("go")
	}

	if regularFileExists(filepath.Join(workdir, "acorn.json")) {
		add("acorn-builder")
	}

	for _, pyManifest := range []string{"pyproject.toml", "requirements.txt"} {
		path := filepath.Join(workdir, pyManifest)
		if raw, readErr := os.ReadFile(path); readErr == nil {
			add("python")
			if containsLowerToken(string(raw), "fastapi") {
				add("fastapi")
			}
		}
	}

	if raw, readErr := os.ReadFile(filepath.Join(workdir, "Cargo.toml")); readErr == nil {
		add("rust")
		if containsLowerToken(string(raw), "axum") {
			add("axum")
		}
	}

	for _, javaManifest := range []string{"pom.xml", "build.gradle", "build.gradle.kts"} {
		path := filepath.Join(workdir, javaManifest)
		if raw, readErr := os.ReadFile(path); readErr == nil {
			add("java")
			lower := strings.ToLower(string(raw))
			if strings.Contains(lower, "spring-boot") || strings.Contains(lower, "org.springframework.boot") {
				add("spring-boot")
			}
		}
	}

	hasTSConfig := regularFileExists(filepath.Join(workdir, "tsconfig.json"))
	if hasTSConfig {
		add("typescript")
	}

	if raw, readErr := os.ReadFile(filepath.Join(workdir, "package.json")); readErr == nil {
		deps := parsePackageJSONDeps(raw)
		if _, hasTS := deps["typescript"]; hasTS || hasTSConfig {
			add("typescript")
		} else {
			add("javascript")
		}
		if hasAnyDep(deps, "react", "next") {
			add("react-nextjs")
		}
		if hasAnyDep(deps, "vue", "nuxt") {
			add("vue-nuxt")
		}
		if hasAnyDep(deps, "svelte", "@sveltejs/kit") {
			add("svelte-sveltekit")
		}
		if hasAnyDep(deps, "astro") {
			add("astro")
		}
		if hasTailwindDep(deps) {
			add("tailwind-modern-css")
		}
		if hasAnyDep(deps, "hono", "express") {
			add("hono-express")
		}
	}

	configGlobs := []struct {
		pattern string
		pack    string
	}{
		{"next.config.*", "react-nextjs"},
		{"nuxt.config.*", "vue-nuxt"},
		{"svelte.config.*", "svelte-sveltekit"},
		{"astro.config.*", "astro"},
		{"tailwind.config.*", "tailwind-modern-css"},
	}
	for _, cg := range configGlobs {
		if matches, globErr := filepath.Glob(filepath.Join(workdir, cg.pattern)); globErr == nil && len(matches) > 0 {
			add(cg.pack)
		}
	}

	out := make([]string, 0, len(detected))
	for name := range detected {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Sync materialises only the requested embedded SKILL.md packs into cacheRoot
// and idempotently symlinks them into <workdir>/.agents/skills/<name> and
// <workdir>/.claude/skills/<name>. Existing non-symlink overrides in the repo
// are preserved untouched (monotonic precedence).
func Sync(names []string, workdir, cacheRoot string) ([]string, error) {
	if strings.TrimSpace(workdir) == "" {
		return nil, errors.New("workdir must not be empty")
	}
	if strings.TrimSpace(cacheRoot) == "" {
		return nil, errors.New("cacheRoot must not be empty")
	}
	absWorkdir, err := filepath.Abs(workdir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir: %w", err)
	}
	absCacheRoot, err := filepath.Abs(cacheRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve cacheRoot: %w", err)
	}

	unique := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if !validPackNameRe.MatchString(name) {
			return nil, fmt.Errorf("invalid skill pack name %q", rawName)
		}
		if _, ok := catalogByName[name]; !ok {
			return nil, fmt.Errorf("unknown skill pack %q", name)
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		unique = append(unique, name)
	}
	sort.Strings(unique)

	targetRoots := []string{
		filepath.Join(absWorkdir, ".agents", "skills"),
		filepath.Join(absWorkdir, ".claude", "skills"),
	}
	for _, root := range targetRoots {
		if !isContainedPath(absWorkdir, root) {
			return nil, fmt.Errorf("target root escapes workdir: %s", root)
		}
		if mkErr := os.MkdirAll(root, 0o755); mkErr != nil {
			return nil, fmt.Errorf("create skills dir %s: %w", root, mkErr)
		}
	}

	for _, name := range unique {
		pack := catalogByName[name]
		packDir := filepath.Join(absCacheRoot, name)
		if !isContainedPath(absCacheRoot, packDir) {
			return nil, fmt.Errorf("cache path escapes cacheRoot: %s", packDir)
		}
		if mkErr := os.MkdirAll(packDir, 0o755); mkErr != nil {
			return nil, fmt.Errorf("create cache dir %s: %w", packDir, mkErr)
		}
		skillFile := filepath.Join(packDir, "SKILL.md")
		if !isContainedPath(packDir, skillFile) {
			return nil, fmt.Errorf("skill file escapes packDir: %s", skillFile)
		}
		if writeErr := writeFileIfChanged(skillFile, []byte(pack.Content)); writeErr != nil {
			return nil, fmt.Errorf("write %s: %w", skillFile, writeErr)
		}

		for _, root := range targetRoots {
			linkPath := filepath.Join(root, name)
			if !isContainedPath(root, linkPath) {
				return nil, fmt.Errorf("link path escapes skills root: %s", linkPath)
			}
			if linkErr := ensureSymlink(packDir, linkPath); linkErr != nil {
				return nil, fmt.Errorf("symlink %s: %w", linkPath, linkErr)
			}
		}
	}

	return unique, nil
}

func writeFileIfChanged(path string, content []byte) error {
	existing, err := os.ReadFile(path)
	if err == nil && bytes.Equal(existing, content) {
		return nil
	}
	return os.WriteFile(path, content, 0o644)
}

func ensureSymlink(target, linkPath string) error {
	info, err := os.Lstat(linkPath)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			// Preserve existing repo-level directory/file override.
			return nil
		}
		curTarget, readErr := os.Readlink(linkPath)
		if readErr == nil && curTarget == target {
			return nil
		}
		if rmErr := os.Remove(linkPath); rmErr != nil {
			return rmErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Symlink(target, linkPath)
}

func isContainedPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func containsLowerToken(text, token string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(token))
}

func parsePackageJSONDeps(raw []byte) map[string]struct{} {
	var pkg struct {
		Dependencies     map[string]string `json:"dependencies"`
		DevDependencies  map[string]string `json:"devDependencies"`
		PeerDependencies map[string]string `json:"peerDependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return nil
	}
	deps := make(map[string]struct{}, len(pkg.Dependencies)+len(pkg.DevDependencies)+len(pkg.PeerDependencies))
	for k := range pkg.Dependencies {
		deps[strings.ToLower(k)] = struct{}{}
	}
	for k := range pkg.DevDependencies {
		deps[strings.ToLower(k)] = struct{}{}
	}
	for k := range pkg.PeerDependencies {
		deps[strings.ToLower(k)] = struct{}{}
	}
	return deps
}

func hasAnyDep(deps map[string]struct{}, names ...string) bool {
	for _, n := range names {
		if _, ok := deps[strings.ToLower(n)]; ok {
			return true
		}
	}
	return false
}

func hasTailwindDep(deps map[string]struct{}) bool {
	for k := range deps {
		if k == "tailwindcss" || strings.HasPrefix(k, "@tailwindcss/") {
			return true
		}
	}
	return false
}
