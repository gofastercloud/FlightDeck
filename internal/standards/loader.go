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
				filepath.Join(".flightdeck", "publishing-standards.md"),
				filepath.Join("bible", "style-sheet.md"),
			}
		} else {
			candidates = []string{
				filepath.Join(".bsq", "standards.md"),
				filepath.Join(".flightdeck", "standards.md"),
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
	if v := strings.TrimSpace(getenv("BSQ_ORG_PACK_DIR")); v != "" {
		return v
	}
	return strings.TrimSpace(getenv("FLIGHTDECK_ORG_PACK_DIR"))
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
		candidate := filepath.Join(absRoot, rel)
		if _, err := os.Lstat(candidate); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Layer{}, false, fmt.Errorf("stat %s standards %q: %w", tier, candidate, err)
		}

		canonCandidate, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return Layer{}, false, fmt.Errorf("resolve %s standards symlink %q: %w", tier, candidate, err)
		}
		if !isPathWithinRoot(canonRoot, canonCandidate) {
			return Layer{}, false, fmt.Errorf("%s standards path %q escapes root %q via symlink", tier, candidate, canonRoot)
		}

		info, err := os.Stat(canonCandidate)
		if err != nil {
			return Layer{}, false, fmt.Errorf("stat %s standards %q: %w", tier, canonCandidate, err)
		}
		if info.IsDir() {
			return Layer{}, false, fmt.Errorf("%s standards path %q is a directory", tier, canonCandidate)
		}

		content, err := readBoundedUTF8(canonCandidate)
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

func isPathWithinRoot(canonRoot, canonTarget string) bool {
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

func readBoundedUTF8(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, MaxLayerBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > MaxLayerBytes {
		return "", fmt.Errorf("exceeds maximum layer size of %d bytes", MaxLayerBytes)
	}
	s := string(raw)
	if err := validateLayerContent(path, s); err != nil {
		return "", err
	}
	return s, nil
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
