package standards

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MaxLayerBytes is the maximum permitted size of a single standards layer (64 KiB).
const MaxLayerBytes = 64 * 1024

// Mode selects whether coding standards, publishing standards, or both are analysed or generated.
type Mode string

const (
	ModeAuto       Mode = "auto"
	ModeCode       Mode = "code"
	ModePublishing Mode = "publishing"
)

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

// ErrPathEscape indicates that a symlink or relative path resolved outside its canonical root.
var ErrPathEscape = errors.New("path escapes root via symlink")

// Tier identifies a monotonic precedence tier in the standards loader.
type Tier string

const (
	TierOrg     Tier = "org"
	TierRepo    Tier = "repo"
	TierUser    Tier = "user"
	TierBuiltin Tier = "builtin"
)

// Layer represents a single resolved standards layer.
type Layer struct {
	Tier    Tier   `json:"tier"`
	Source  string `json:"source"`
	Content string `json:"content"`
}

// Resolved holds the monotonically merged standards across all active tiers.
type Resolved struct {
	Kind   string  `json:"kind"` // "coding" | "publishing"
	Layers []Layer `json:"layers"`
	Merged string  `json:"merged"`
}

// LoadOptions configures LoadCodingStandards and LoadPublishingStandards.
type LoadOptions struct {
	Workdir       string
	OrgPackDir    string
	XDGConfigHome string
	HomeDir       string
	Builtin       string // lowest-precedence built-in skill/Acorn defaults
	Getenv        func(string) string
}

// LoadCodingStandards loads and monotonically merges coding standards across
// org, repo, user, and built-in tiers.
func LoadCodingStandards(opts LoadOptions) (Resolved, error) {
	return loadStandards("coding", opts)
}

// LoadPublishingStandards loads and monotonically merges publishing standards across
// org, repo, user, and built-in tiers.
func LoadPublishingStandards(opts LoadOptions) (Resolved, error) {
	return loadStandards("publishing", opts)
}

func loadStandards(kind string, opts LoadOptions) (Resolved, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	var layers []Layer

	// Tier 1: Organisation standards.
	if orgDir := resolveOrgPackDir(opts.OrgPackDir, getenv); orgDir != "" {
		filename := "standards.md"
		if kind == "publishing" {
			filename = "publishing-standards.md"
		}
		layer, ok, err := readContainedLayer(TierOrg, orgDir, []string{filename})
		if err != nil {
			return Resolved{}, err
		}
		if ok {
			layers = append(layers, layer)
		}
	}

	// Tier 2: Repository standards.
	if workdir := strings.TrimSpace(opts.Workdir); workdir != "" {
		var candidates []string
		if kind == "publishing" {
			candidates = []string{
				filepath.Join(".bsq", "publishing-standards.md"),
				filepath.Join("bible", "style-sheet.md"),
			}
		} else {
			candidates = []string{
				filepath.Join(".bsq", "standards.md"),
			}
		}
		layer, ok, err := readContainedLayer(TierRepo, workdir, candidates)
		if err != nil {
			return Resolved{}, err
		}
		if ok {
			layers = append(layers, layer)
		}
	}

	// Tier 3: User standards.
	if userConfigDir := resolveUserConfigDir(opts.XDGConfigHome, opts.HomeDir, getenv); userConfigDir != "" {
		filename := "standards.md"
		if kind == "publishing" {
			filename = "publishing-standards.md"
		}
		bsqConfigDir := filepath.Join(userConfigDir, "bsq")
		if info, err := os.Stat(bsqConfigDir); err == nil && info.IsDir() {
			layer, ok, err := readContainedLayer(TierUser, bsqConfigDir, []string{filename})
			if err != nil {
				return Resolved{}, err
			}
			if ok {
				layers = append(layers, layer)
			}
		}
	}

	// Tier 4: Built-in defaults.
	if builtin := strings.TrimSpace(opts.Builtin); builtin != "" {
		if err := validateLayerContent("builtin", opts.Builtin); err != nil {
			return Resolved{}, err
		}
		layers = append(layers, Layer{
			Tier:    TierBuiltin,
			Source:  "builtin",
			Content: builtin,
		})
	}

	return Resolved{
		Kind:   kind,
		Layers: layers,
		Merged: renderMergedLayers(layers),
	}, nil
}

func resolveOrgPackDir(explicit string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return strings.TrimSpace(getenv("BSQ_ORG_PACK_DIR"))
}

func resolveUserConfigDir(xdgExplicit, homeExplicit string, getenv func(string) string) string {
	if v := strings.TrimSpace(xdgExplicit); v != "" {
		return v
	}
	if v := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); v != "" {
		return v
	}
	home := strings.TrimSpace(homeExplicit)
	if home == "" {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config")
}

func readContainedLayer(tier Tier, rootDir string, relCandidates []string) (Layer, bool, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return Layer{}, false, fmt.Errorf("resolve %s root %q: %w", tier, rootDir, err)
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Layer{}, false, nil
		}
		return Layer{}, false, fmt.Errorf("canonicalise %s root %q: %w", tier, absRoot, err)
	}

	for _, rel := range relCandidates {
		canonCandidate, err := ResolveSafeSubpath(canonRoot, rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if errors.Is(err, ErrPathEscape) {
				return Layer{}, false, fmt.Errorf("%s standards path %q escapes root %q via symlink", tier, filepath.Join(absRoot, rel), canonRoot)
			}
			return Layer{}, false, fmt.Errorf("resolve %s standards %q: %w", tier, filepath.Join(absRoot, rel), err)
		}

		info, err := os.Stat(canonCandidate)
		if err != nil {
			return Layer{}, false, fmt.Errorf("stat %s standards %q: %w", tier, canonCandidate, err)
		}
		if info.IsDir() {
			return Layer{}, false, fmt.Errorf("%s standards path %q is a directory", tier, canonCandidate)
		}

		content, err := ReadBoundedUTF8(canonCandidate, MaxLayerBytes)
		if err != nil {
			return Layer{}, false, fmt.Errorf("%s standards %q: %w", tier, canonCandidate, err)
		}

		return Layer{
			Tier:    tier,
			Source:  canonCandidate,
			Content: strings.TrimSpace(content),
		}, true, nil
	}

	return Layer{}, false, nil
}

// IsPathWithinRoot reports whether canonTarget is equal to or nested inside canonRoot.
func IsPathWithinRoot(canonRoot, canonTarget string) bool {
	rel, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// ResolveSafeSubpath resolves rel under canonRoot and rejects symlinks escaping canonRoot.
func ResolveSafeSubpath(canonRoot, rel string) (string, error) {
	joined := filepath.Join(canonRoot, rel)
	if _, err := os.Lstat(joined); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", err
	}
	if !IsPathWithinRoot(canonRoot, resolved) {
		return "", fmt.Errorf("%w: %q escapes %q", ErrPathEscape, rel, canonRoot)
	}
	return resolved, nil
}

// ReadBoundedUTF8 reads a file up to maxBytes and validates UTF-8 encoding.
func ReadBoundedUTF8(path string, maxBytes int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxBytes {
		return "", fmt.Errorf("exceeds maximum layer size of %d bytes", maxBytes)
	}
	s := string(raw)
	if err := validateLayerContent(path, s); err != nil {
		return "", err
	}
	return s, nil
}

// ReadTruncatedUTF8 reads up to maxBytes of a file, truncating on a valid UTF-8
// boundary and appending suffix when the file exceeds maxBytes.
func ReadTruncatedUTF8(path string, maxBytes int, suffix string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return ReadTruncatedReader(f, maxBytes, suffix)
}

// ReadTruncatedReader reads up to maxBytes from r, truncating on a valid UTF-8
// boundary and appending suffix when input exceeds maxBytes.
func ReadTruncatedReader(r io.Reader, maxBytes int, suffix string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxBytes {
		limit := maxBytes - len(suffix)
		if limit < 0 {
			limit = 0
		}
		for limit > 0 && !utf8.Valid(data[:limit]) {
			limit--
		}
		return strings.TrimSpace(string(data[:limit])) + suffix, nil
	}
	return strings.TrimSpace(string(data)), nil
}

func validateLayerContent(source, content string) error {
	if len(content) > MaxLayerBytes {
		return fmt.Errorf("%s exceeds maximum layer size of %d bytes", source, MaxLayerBytes)
	}
	if !utf8.ValidString(content) {
		return fmt.Errorf("%s is not valid UTF-8", source)
	}
	return nil
}

func tierHeading(tier Tier) string {
	switch tier {
	case TierOrg:
		return "## Tier 1: Organisation Standards (Mandatory — Cannot Be Overridden)"
	case TierRepo:
		return "## Tier 2: Repository Standards"
	case TierUser:
		return "## Tier 3: User Standards"
	case TierBuiltin:
		return "## Tier 4: Built-in Defaults (Additive Only)"
	default:
		return fmt.Sprintf("## Tier: %s", tier)
	}
}

func renderMergedLayers(layers []Layer) string {
	if len(layers) == 0 {
		return ""
	}
	var b strings.Builder
	for i, layer := range layers {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(tierHeading(layer.Tier))
		b.WriteString("\n\n")
		b.WriteString(strings.TrimSpace(layer.Content))
	}
	return b.String()
}

// MergeMonotonicStrings returns the deduplicated union of primary and secondary
// strings, preserving primary order so lower tiers cannot remove higher-tier items.
func MergeMonotonicStrings(primary, secondary []string) []string {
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

// MergeRubricSections prepends primaryBody under primaryHeading ahead of
// secondaryBody under secondaryHeading so lower tiers add rules without erasing higher tiers.
func MergeRubricSections(primaryHeading, primaryBody, secondaryHeading, secondaryBody string) string {
	p := strings.TrimSpace(primaryBody)
	s := strings.TrimSpace(secondaryBody)
	switch {
	case p == "" && s == "":
		return ""
	case p == "":
		return s
	case s == "":
		return primaryHeading + "\n" + p
	default:
		return primaryHeading + "\n" + p + "\n\n" + secondaryHeading + "\n" + s
	}
}

// MergeLinters monotonically merges primary (org) and secondary (repo) linters.
// Primary linters cannot be removed or downgraded from blocking to advisory;
// secondary entries may add new linters or upgrade an advisory primary linter to blocking.
func MergeLinters[T any](
	primary, secondary []T,
	normalise func(T) (T, bool),
	keyFn func(T) string,
	isAdvisory func(T) bool,
	isBlocking func(T) bool,
	upgradeToBlocking func(T) T,
) []T {
	out := make([]T, 0, len(primary)+len(secondary))
	idxByKey := make(map[string]int, len(primary)+len(secondary))

	for _, raw := range primary {
		item, ok := normalise(raw)
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(keyFn(item)))
		if key != "" {
			if _, exists := idxByKey[key]; exists {
				continue
			}
			idxByKey[key] = len(out)
		}
		out = append(out, item)
	}

	for _, raw := range secondary {
		item, ok := normalise(raw)
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(keyFn(item)))
		if key != "" {
			if idx, exists := idxByKey[key]; exists {
				if isAdvisory(out[idx]) && isBlocking(item) {
					out[idx] = upgradeToBlocking(out[idx])
				}
				continue
			}
			idxByKey[key] = len(out)
		}
		out = append(out, item)
	}
	return out
}
