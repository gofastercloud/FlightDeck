package standards

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	maxSampledFiles     = 50
	maxSampledFileBytes = 32 * 1024
	maxManifestBytes    = 256 * 1024
)

// Report summarises detected coding and publishing conventions in a workspace.
type Report struct {
	Workdir           string            `json:"workdir"`
	RequestedMode     Mode              `json:"requested_mode"`
	EffectiveModes    []Mode            `json:"effective_modes"`
	Languages         []string          `json:"languages,omitempty"`
	Frameworks        []string          `json:"frameworks,omitempty"`
	RecommendedSkills []string          `json:"recommended_skills,omitempty"`
	LinterConfigs     []string          `json:"linter_configs,omitempty"`
	TestRunners       []string          `json:"test_runners,omitempty"`
	CIWorkflows       []string          `json:"ci_workflows,omitempty"`
	Infra             *InfraReport      `json:"infra,omitempty"`
	Publishing        *PublishingReport `json:"publishing,omitempty"`
}

// InfraReport summarises detected infrastructure-as-code, container, platform, and hook signals.
type InfraReport struct {
	IaCTools    []string `json:"iac_tools,omitempty"`
	Containers  []string `json:"containers,omitempty"`
	Platforms   []string `json:"platforms,omitempty"`
	InfraDirs   []string `json:"infra_dirs,omitempty"`
	LocalHooks  []string `json:"local_hooks,omitempty"`
	ConfigFiles []string `json:"config_files,omitempty"`
}

// PublishingReport summarises detected editorial, site-generator, and styleguide signals.
type PublishingReport struct {
	SiteGenerators    []string `json:"site_generators,omitempty"`
	ContentDirs       []string `json:"content_dirs,omitempty"`
	FrontmatterFormat string   `json:"frontmatter_format,omitempty"` // "yaml" | "toml" | "none"
	FrontmatterFields []string `json:"frontmatter_fields,omitempty"`
	SpellingLocale    string   `json:"spelling_locale,omitempty"` // "en-AU" | "en-US" | "mixed" | "unknown"
	TaxonomyKeys      []string `json:"taxonomy_keys,omitempty"`
	HeadingStyle      string   `json:"heading_style,omitempty"`
	CitationStyle     string   `json:"citation_style,omitempty"`
	HasValeConfig     bool     `json:"has_vale_config"`
	HasBibleDir       bool     `json:"has_bible_dir"`
	SampledFiles      int      `json:"sampled_files"`
}

// NormaliseMode validates and normalises a standards Mode string.
func NormaliseMode(mode Mode) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case "", ModeAuto:
		return ModeAuto, nil
	case ModeCode:
		return ModeCode, nil
	case ModePublishing:
		return ModePublishing, nil
	default:
		return "", fmt.Errorf("invalid standards mode %q (expected auto, code, or publishing)", mode)
	}
}

// Analyze deterministically inspects workdir for coding and/or publishing signals.
func Analyze(workdir string, mode Mode) (Report, error) {
	normMode, err := NormaliseMode(mode)
	if err != nil {
		return Report{}, err
	}
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		return Report{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return Report{}, fmt.Errorf("stat workdir %q: %w", absDir, err)
	}
	if !info.IsDir() {
		return Report{}, fmt.Errorf("workdir %q is not a directory", absDir)
	}

	report := Report{
		Workdir:       absDir,
		RequestedMode: normMode,
	}

	codeSignals := detectCodeSignals(absDir)
	infraSignals := detectInfraSignals(absDir)
	pubSignals := detectPublishingSignals(absDir)

	hasCode := len(codeSignals.languages) > 0 || len(codeSignals.linterConfigs) > 0 || len(codeSignals.testRunners) > 0 || len(codeSignals.ciWorkflows) > 0 || infraSignals != nil
	hasPublishing := len(pubSignals.SiteGenerators) > 0 || len(pubSignals.ContentDirs) > 0 || pubSignals.HasValeConfig || pubSignals.HasBibleDir || pubSignals.SampledFiles > 0

	switch normMode {
	case ModeCode:
		report.EffectiveModes = []Mode{ModeCode}
	case ModePublishing:
		report.EffectiveModes = []Mode{ModePublishing}
	case ModeAuto:
		if hasCode {
			report.EffectiveModes = append(report.EffectiveModes, ModeCode)
		}
		if hasPublishing {
			report.EffectiveModes = append(report.EffectiveModes, ModePublishing)
		}
		if len(report.EffectiveModes) == 0 {
			report.EffectiveModes = []Mode{ModeCode}
		}
	}

	includeCode := containsMode(report.EffectiveModes, ModeCode)
	includePublishing := containsMode(report.EffectiveModes, ModePublishing)

	if includeCode {
		report.Languages = codeSignals.languages
		report.Frameworks = codeSignals.frameworks
		report.LinterConfigs = codeSignals.linterConfigs
		report.TestRunners = codeSignals.testRunners
		report.CIWorkflows = codeSignals.ciWorkflows
		report.Infra = infraSignals
	}
	if includePublishing {
		report.Publishing = &pubSignals
	}

	report.RecommendedSkills = buildRecommendedSkills(report)
	return report, nil
}

func containsMode(modes []Mode, target Mode) bool {
	for _, m := range modes {
		if m == target {
			return true
		}
	}
	return false
}

type codeSignalsResult struct {
	languages     []string
	frameworks    []string
	linterConfigs []string
	testRunners   []string
	ciWorkflows   []string
}

func detectCodeSignals(workdir string) codeSignalsResult {
	langSet := map[string]bool{}
	fwSet := map[string]bool{}
	linterSet := map[string]bool{}
	runnerSet := map[string]bool{}

	// Go
	if fileExists(filepath.Join(workdir, "go.mod")) {
		langSet["go"] = true
		runnerSet["go test"] = true
	}

	// Python
	pyprojectRaw, hasPyproject := readBoundedText(filepath.Join(workdir, "pyproject.toml"), maxManifestBytes)
	reqRaw, hasReq := readBoundedText(filepath.Join(workdir, "requirements.txt"), maxManifestBytes)
	if hasPyproject || hasReq {
		langSet["python"] = true
		if hasPyproject && strings.Contains(pyprojectRaw, "[tool.ruff]") {
			linterSet["pyproject.toml"] = true
		}
		if fileExists(filepath.Join(workdir, "pytest.ini")) ||
			fileExists(filepath.Join(workdir, "conftest.py")) ||
			strings.Contains(pyprojectRaw, "pytest") ||
			strings.Contains(reqRaw, "pytest") {
			runnerSet["pytest"] = true
		}
		if strings.Contains(strings.ToLower(pyprojectRaw), "fastapi") || strings.Contains(strings.ToLower(reqRaw), "fastapi") {
			fwSet["fastapi"] = true
		}
	}

	// JavaScript / TypeScript
	pkgRaw, hasPkg := readBoundedText(filepath.Join(workdir, "package.json"), maxManifestBytes)
	hasTSConfig := fileExists(filepath.Join(workdir, "tsconfig.json"))
	if hasTSConfig {
		langSet["typescript"] = true
	}
	if hasPkg {
		deps := parsePackageJSONDeps(pkgRaw)
		if _, ok := deps["typescript"]; ok {
			langSet["typescript"] = true
		} else if !hasTSConfig {
			langSet["javascript"] = true
		}
		if hasAnyKey(deps, "next", "react", "react-dom") {
			fwSet["react-nextjs"] = true
		}
		if hasAnyKey(deps, "vue", "nuxt") {
			fwSet["vue-nuxt"] = true
		}
		if hasAnyKey(deps, "svelte", "@sveltejs/kit") {
			fwSet["svelte-sveltekit"] = true
		}
		if _, ok := deps["astro"]; ok {
			fwSet["astro"] = true
		}
		if _, ok := deps["tailwindcss"]; ok {
			fwSet["tailwind-modern-css"] = true
		}
		if hasAnyKey(deps, "hono", "express") {
			fwSet["hono-express"] = true
		}
		if _, ok := deps["vitest"]; ok {
			runnerSet["vitest"] = true
		}
		if _, ok := deps["jest"]; ok {
			runnerSet["jest"] = true
		}
	}
	if globExists(workdir, "astro.config.*") {
		fwSet["astro"] = true
	}
	if globExists(workdir, "tailwind.config.*") {
		fwSet["tailwind-modern-css"] = true
	}
	if globExists(workdir, "vitest.config.*") {
		runnerSet["vitest"] = true
	}
	if globExists(workdir, "jest.config.*") {
		runnerSet["jest"] = true
	}

	// Rust
	if cargoRaw, ok := readBoundedText(filepath.Join(workdir, "Cargo.toml"), maxManifestBytes); ok {
		langSet["rust"] = true
		runnerSet["cargo test"] = true
		if strings.Contains(cargoRaw, "axum") {
			fwSet["axum"] = true
		}
	}

	// Java
	if pomRaw, ok := readBoundedText(filepath.Join(workdir, "pom.xml"), maxManifestBytes); ok {
		langSet["java"] = true
		runnerSet["mvn test"] = true
		if strings.Contains(pomRaw, "spring-boot") {
			fwSet["spring-boot"] = true
		}
	}
	for _, gradleName := range []string{"build.gradle", "build.gradle.kts"} {
		if gradleRaw, ok := readBoundedText(filepath.Join(workdir, gradleName), maxManifestBytes); ok {
			langSet["java"] = true
			runnerSet["gradle test"] = true
			if strings.Contains(gradleRaw, "spring-boot") {
				fwSet["spring-boot"] = true
			}
		}
	}

	// Linter / formatter configs
	linterCandidates := []string{
		".editorconfig",
		"ruff.toml",
		".ruff.toml",
		"eslint.config.js",
		"eslint.config.mjs",
		"eslint.config.cjs",
		"eslint.config.ts",
		".eslintrc",
		".eslintrc.js",
		".eslintrc.json",
		".eslintrc.yml",
		".eslintrc.yaml",
		"biome.json",
		"biome.jsonc",
		"rustfmt.toml",
		".rustfmt.toml",
		"checkstyle.xml",
		".golangci.yml",
		".golangci.yaml",
	}
	for _, name := range linterCandidates {
		if fileExists(filepath.Join(workdir, name)) {
			linterSet[name] = true
		}
	}

	// CI workflows
	var workflows []string
	wfDir := filepath.Join(workdir, ".github", "workflows")
	if entries, err := os.ReadDir(wfDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext == ".yml" || ext == ".yaml" {
				workflows = append(workflows, filepath.ToSlash(filepath.Join(".github", "workflows", entry.Name())))
			}
		}
	}
	sort.Strings(workflows)

	return codeSignalsResult{
		languages:     sortedKeys(langSet),
		frameworks:    sortedKeys(fwSet),
		linterConfigs: sortedKeys(linterSet),
		testRunners:   sortedKeys(runnerSet),
		ciWorkflows:   workflows,
	}
}

func parsePackageJSONDeps(raw string) map[string]bool {
	out := map[string]bool{}
	var parsed struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return out
	}
	for k := range parsed.Dependencies {
		out[strings.ToLower(k)] = true
	}
	for k := range parsed.DevDependencies {
		out[strings.ToLower(k)] = true
	}
	return out
}

func hasAnyKey(m map[string]bool, keys ...string) bool {
	for _, k := range keys {
		if m[k] {
			return true
		}
	}
	return false
}

func detectPublishingSignals(workdir string) PublishingReport {
	genSet := map[string]bool{}
	if fileExists(filepath.Join(workdir, "hugo.toml")) ||
		fileExists(filepath.Join(workdir, "hugo.yaml")) ||
		fileExists(filepath.Join(workdir, "hugo.json")) ||
		fileExists(filepath.Join(workdir, "config.toml")) {
		genSet["hugo"] = true
	}
	if globExists(workdir, "astro.config.*") {
		genSet["astro"] = true
	}
	if fileExists(filepath.Join(workdir, "_config.yml")) {
		genSet["jekyll"] = true
	}
	if fileExists(filepath.Join(workdir, "_quarto.yml")) || fileExists(filepath.Join(workdir, "_quarto.yaml")) {
		genSet["quarto"] = true
	}
	if globExists(workdir, "*.typ") {
		genSet["typst"] = true
	}

	contentDirCandidates := []string{
		"content",
		"posts",
		"docs",
		"chapters",
		filepath.Join("src", "content"),
		"_posts",
		"bible",
	}
	var contentDirs []string
	for _, rel := range contentDirCandidates {
		if dirExists(filepath.Join(workdir, rel)) {
			contentDirs = append(contentDirs, filepath.ToSlash(rel))
		}
	}
	sort.Strings(contentDirs)

	hasVale := fileExists(filepath.Join(workdir, ".vale.ini")) || fileExists(filepath.Join(workdir, "_vale.ini"))
	hasBible := dirExists(filepath.Join(workdir, "bible"))

	sampleFiles := collectContentSampleFiles(workdir, maxSampledFiles)
	fmFormat, fmFields, taxKeys, locale, heading, citation := analyseSampledContent(sampleFiles, genSet)

	return PublishingReport{
		SiteGenerators:    sortedKeys(genSet),
		ContentDirs:       contentDirs,
		FrontmatterFormat: fmFormat,
		FrontmatterFields: fmFields,
		SpellingLocale:    locale,
		TaxonomyKeys:      taxKeys,
		HeadingStyle:      heading,
		CitationStyle:     citation,
		HasValeConfig:     hasVale,
		HasBibleDir:       hasBible,
		SampledFiles:      len(sampleFiles),
	}
}

func collectContentSampleFiles(workdir string, limit int) []string {
	var files []string
	_ = filepath.WalkDir(workdir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != workdir {
				if name == "node_modules" || name == ".git" || name == "vendor" || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if len(files) >= limit {
			return fs.SkipAll
		}
		ext := strings.ToLower(filepath.Ext(name))
		switch ext {
		case ".md", ".mdx", ".markdown", ".qmd", ".typ":
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	if len(files) > limit {
		files = files[:limit]
	}
	return files
}

var (
	reFencedCodeBlock = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~")
	reWordToken       = regexp.MustCompile(`[a-z]+`)
	reInlineLink      = regexp.MustCompile(`\[[^\]]+\]\([^)]+\)`)
	reRefLink         = regexp.MustCompile(`(?m)^\[[^\]]+\]:\s+\S+`)
	reFootnote        = regexp.MustCompile(`\[\^[^\]]+\]`)
	rePandocCite      = regexp.MustCompile(`\[@[a-zA-Z0-9_:-]+`)
	reATXHeading      = regexp.MustCompile(`(?m)^#{1,6}\s+\S`)
	reSetextHeading   = regexp.MustCompile(`(?m)^[^\n]+\n(?:=+|-+)\s*$`)
)

var auWords = map[string]bool{
	"analyse": true, "analysed": true, "analyses": true, "analysing": true,
	"organisation": true, "organisations": true, "organise": true, "organised": true,
	"behaviour": true, "behaviours": true, "behavioural": true,
	"colour": true, "colours": true, "coloured": true,
	"minimise": true, "minimised": true, "minimising": true,
	"standardise": true, "standardised": true, "standardising": true,
	"centre": true, "centres": true, "centred": true,
	"optimise": true, "optimised": true, "optimising": true,
	"customise": true, "customised": true, "customising": true,
	"favour": true, "favours": true, "favourable": true,
	"licence": true, "practise": true,
}

var usWords = map[string]bool{
	"analyze": true, "analyzed": true, "analyzes": true, "analyzing": true,
	"organization": true, "organizations": true, "organize": true, "organized": true,
	"behavior": true, "behaviors": true, "behavioral": true,
	"color": true, "colors": true, "colored": true,
	"minimize": true, "minimized": true, "minimizing": true,
	"standardize": true, "standardized": true, "standardizing": true,
	"center": true, "centers": true, "centered": true,
	"optimize": true, "optimized": true, "optimizing": true,
	"customize": true, "customized": true, "customizing": true,
	"favor": true, "favors": true, "favorable": true,
}

func analyseSampledContent(files []string, genSet map[string]bool) (fmFormat string, fmFields []string, taxKeys []string, locale string, heading string, citation string) {
	if len(files) == 0 {
		return "", nil, nil, "unknown", "", ""
	}

	fieldSet := map[string]bool{}
	taxSet := map[string]bool{}
	yamlCount, tomlCount, noneCount := 0, 0, 0
	auCount, usCount := 0, 0
	atxCount, setextCount := 0, 0
	citeCounts := map[string]int{}

	for _, path := range files {
		if strings.EqualFold(filepath.Ext(path), ".typ") {
			genSet["typst"] = true
		}
		raw, ok := readBoundedText(path, maxSampledFileBytes)
		if !ok {
			continue
		}

		fmtKind, keys, body := splitFrontmatter(raw)
		switch fmtKind {
		case "yaml":
			yamlCount++
		case "toml":
			tomlCount++
		default:
			noneCount++
		}
		for _, k := range keys {
			fieldSet[k] = true
			if k == "tags" || k == "categories" || k == "series" {
				taxSet[k] = true
			}
		}

		prose := reFencedCodeBlock.ReplaceAllString(body, " ")
		for _, word := range reWordToken.FindAllString(strings.ToLower(prose), -1) {
			if auWords[word] {
				auCount++
			}
			if usWords[word] {
				usCount++
			}
		}

		if reATXHeading.MatchString(prose) {
			atxCount++
		}
		if reSetextHeading.MatchString(prose) {
			setextCount++
		}

		if rePandocCite.MatchString(prose) {
			citeCounts["pandoc"]++
		}
		if reFootnote.MatchString(prose) {
			citeCounts["footnote"]++
		}
		if reRefLink.MatchString(prose) {
			citeCounts["reference-links"]++
		}
		if reInlineLink.MatchString(prose) {
			citeCounts["inline-markdown"]++
		}
	}

	switch {
	case yamlCount > 0 && yamlCount >= tomlCount:
		fmFormat = "yaml"
	case tomlCount > 0:
		fmFormat = "toml"
	case noneCount > 0:
		fmFormat = "none"
	}

	switch {
	case auCount > 0 && usCount == 0:
		locale = "en-AU"
	case usCount > 0 && auCount == 0:
		locale = "en-US"
	case auCount > 0 && usCount > 0:
		if auCount >= usCount*3 {
			locale = "en-AU"
		} else if usCount >= auCount*3 {
			locale = "en-US"
		} else {
			locale = "mixed"
		}
	default:
		locale = "unknown"
	}

	switch {
	case atxCount > 0 && setextCount > 0:
		heading = "mixed"
	case atxCount > 0:
		heading = "atx"
	case setextCount > 0:
		heading = "setext"
	}

	if len(citeCounts) == 1 {
		for k := range citeCounts {
			citation = k
		}
	} else if len(citeCounts) > 1 {
		if citeCounts["footnote"] > 0 || citeCounts["pandoc"] > 0 || citeCounts["reference-links"] > 0 {
			citation = "mixed"
		} else {
			citation = "inline-markdown"
		}
	}

	return fmFormat, sortedKeys(fieldSet), sortedKeys(taxSet), locale, heading, citation
}

func splitFrontmatter(raw string) (kind string, keys []string, body string) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(norm, "---\n") {
		rest := norm[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			fm := rest[:idx]
			return "yaml", extractFrontmatterKeys(fm, ':'), rest[idx+4:]
		}
	}
	if strings.HasPrefix(norm, "+++\n") {
		rest := norm[4:]
		if idx := strings.Index(rest, "\n+++"); idx >= 0 {
			fm := rest[:idx]
			return "toml", extractFrontmatterKeys(fm, '='), rest[idx+4:]
		}
	}
	return "none", nil, norm
}

func extractFrontmatterKeys(fm string, sep byte) []string {
	keySet := map[string]bool{}
	for _, line := range strings.Split(fm, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		idx := strings.IndexByte(line, sep)
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		if key != "" && !strings.ContainsAny(key, " \t\"'") {
			keySet[key] = true
		}
	}
	return sortedKeys(keySet)
}

func buildRecommendedSkills(r Report) []string {
	skills := map[string]bool{}
	for _, lang := range r.Languages {
		switch lang {
		case "go":
			skills["go-standards"] = true
		case "python":
			skills["python-standards"] = true
		case "typescript", "javascript":
			skills["typescript-standards"] = true
		case "rust":
			skills["rust-standards"] = true
		case "java":
			skills["java-standards"] = true
		}
	}
	for _, fw := range r.Frameworks {
		skills[fw] = true
	}
	if r.Infra != nil {
		skills["devops"] = true
	}
	if r.Publishing != nil {
		skills["publishing-standards"] = true
		for _, gen := range r.Publishing.SiteGenerators {
			skills[gen] = true
		}
	}
	return sortedKeys(skills)
}

func readBoundedText(path string, maxBytes int64) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func detectInfraSignals(workdir string) *InfraReport {
	iacSet := map[string]bool{}
	containerSet := map[string]bool{}
	platformSet := map[string]bool{}
	dirSet := map[string]bool{}
	hookSet := map[string]bool{}
	configSet := map[string]bool{}

	// Terraform / OpenTofu in root or dedicated infra directories.
	if globExists(workdir, "*.tf") {
		iacSet["terraform"] = true
	}
	if globExists(workdir, "*.tofu") {
		iacSet["opentofu"] = true
	}
	for _, dirName := range []string{"infra", "terraform", "tofu", "cdk"} {
		dirPath := filepath.Join(workdir, dirName)
		if !dirExists(dirPath) {
			continue
		}
		dirSet[dirName] = true
		switch dirName {
		case "terraform":
			iacSet["terraform"] = true
		case "tofu":
			iacSet["opentofu"] = true
		case "cdk":
			iacSet["aws-cdk"] = true
		case "infra":
			if dirHasExtension(dirPath, ".tf") {
				iacSet["terraform"] = true
			}
			if dirHasExtension(dirPath, ".tofu") {
				iacSet["opentofu"] = true
			}
		}
	}

	// AWS CDK / SAM manifests.
	if fileExists(filepath.Join(workdir, "cdk.json")) {
		iacSet["aws-cdk"] = true
		configSet["cdk.json"] = true
	}
	for _, samFile := range []string{"template.yaml", "samconfig.toml"} {
		if fileExists(filepath.Join(workdir, samFile)) {
			iacSet["aws-sam"] = true
			configSet[samFile] = true
		}
	}

	// Containers (Dockerfile* and Compose files).
	for _, match := range globMatches(workdir, "Dockerfile*") {
		containerSet["dockerfile"] = true
		configSet[filepath.Base(match)] = true
	}
	for _, pattern := range []string{"docker-compose*.yml", "docker-compose*.yaml", "compose*.yml", "compose*.yaml"} {
		for _, match := range globMatches(workdir, pattern) {
			containerSet["docker-compose"] = true
			configSet[filepath.Base(match)] = true
		}
	}

	// Developer platforms.
	for _, wranglerFile := range []string{"wrangler.toml", "wrangler.json", "wrangler.jsonc"} {
		if fileExists(filepath.Join(workdir, wranglerFile)) {
			platformSet["cloudflare-wrangler"] = true
			configSet[wranglerFile] = true
		}
	}
	if fileExists(filepath.Join(workdir, "fly.toml")) {
		platformSet["fly-io"] = true
		configSet["fly.toml"] = true
	}
	if fileExists(filepath.Join(workdir, "vercel.json")) {
		platformSet["vercel"] = true
		configSet["vercel.json"] = true
	}
	for _, railwayFile := range []string{"railway.json", "railway.toml"} {
		if fileExists(filepath.Join(workdir, railwayFile)) {
			platformSet["railway"] = true
			configSet[railwayFile] = true
		}
	}

	// Local git hooks.
	if fileExists(filepath.Join(workdir, ".githooks", "pre-push")) {
		hookSet[".githooks/pre-push"] = true
	}

	if len(iacSet) == 0 && len(containerSet) == 0 && len(platformSet) == 0 && len(dirSet) == 0 && len(hookSet) == 0 && len(configSet) == 0 {
		return nil
	}

	return &InfraReport{
		IaCTools:    sortedKeys(iacSet),
		Containers:  sortedKeys(containerSet),
		Platforms:   sortedKeys(platformSet),
		InfraDirs:   sortedKeys(dirSet),
		LocalHooks:  sortedKeys(hookSet),
		ConfigFiles: sortedKeys(configSet),
	}
}

func dirHasExtension(dirPath, ext string) bool {
	found := false
	_ = filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".terraform" || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ext) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func globMatches(workdir, pattern string) []string {
	matches, err := filepath.Glob(filepath.Join(workdir, pattern))
	if err != nil {
		return nil
	}
	var files []string
	for _, m := range matches {
		if fileExists(m) {
			files = append(files, m)
		}
	}
	sort.Strings(files)
	return files
}

func globExists(workdir, pattern string) bool {
	matches, err := filepath.Glob(filepath.Join(workdir, pattern))
	return err == nil && len(matches) > 0
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
