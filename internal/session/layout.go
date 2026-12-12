package session

import (
	"encoding/json"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultLayoutFile is the repository-relative path for declarative workspace layout overrides.
	DefaultLayoutFile = ".bsq/layout.json"

	minSplitPercent = 10.0
	maxSplitPercent = 90.0
)

// RequiredCoSPanes lists the pane names required in a CoS workspace layout.
var RequiredCoSPanes = []string{"orchestrator", "agents", "prs", "tests"}

// RequiredPMPanes lists the pane names required in a PM workspace layout.
var RequiredPMPanes = []string{"orchestrator", "fleet", "prs", "issues"}

// LayoutNode represents either a leaf pane or a binary split in a declarative
// BorderSquirrel workspace layout.
type LayoutNode struct {
	Pane      string      `json:"pane,omitempty"`
	Direction string      `json:"direction,omitempty"`
	Percent   float64     `json:"percent,omitempty"`
	Before    *LayoutNode `json:"before,omitempty"`
	After     *LayoutNode `json:"after,omitempty"`
}

// LayoutConfig defines optional workspace layout overrides for CoS and PM modes.
type LayoutConfig struct {
	CoS *LayoutNode `json:"cos,omitempty"`
	PM  *LayoutNode `json:"pm,omitempty"`
}

// ResolvedLayoutConfig holds the effective CoS and PM layout trees after
// applying repository and user overrides over built-in defaults.
type ResolvedLayoutConfig struct {
	CoS LayoutNode
	PM  LayoutNode
}

// DefaultCoSLayout returns the built-in 30/70 CoS workspace layout:
//
//	Left  (30%): orchestrator
//	Right (70%): agents (68% height) / bottom (32% height: prs | tests 50/50)
func DefaultCoSLayout() LayoutNode {
	return LayoutNode{
		Direction: "horizontal",
		Percent:   30,
		Before:    &LayoutNode{Pane: "orchestrator"},
		After: &LayoutNode{
			Direction: "vertical",
			Percent:   68,
			Before:    &LayoutNode{Pane: "agents"},
			After: &LayoutNode{
				Direction: "horizontal",
				Percent:   50,
				Before:    &LayoutNode{Pane: "prs"},
				After:     &LayoutNode{Pane: "tests"},
			},
		},
	}
}

// DefaultPMLayout returns the built-in Pure PM workspace layout:
//
//	Left  (45%): orchestrator
//	Right (55%): fleet (55% height) / bottom (45% height: prs | issues 50/50)
func DefaultPMLayout() LayoutNode {
	return LayoutNode{
		Direction: "horizontal",
		Percent:   45,
		Before:    &LayoutNode{Pane: "orchestrator"},
		After: &LayoutNode{
			Direction: "vertical",
			Percent:   55,
			Before:    &LayoutNode{Pane: "fleet"},
			After: &LayoutNode{
				Direction: "horizontal",
				Percent:   50,
				Before:    &LayoutNode{Pane: "prs"},
				After:     &LayoutNode{Pane: "issues"},
			},
		},
	}
}

// NormalizeDirection canonicalises split directions ("h"/"horizontal" and "v"/"vertical").
func NormalizeDirection(dir string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "h", "horizontal":
		return "horizontal", nil
	case "v", "vertical":
		return "vertical", nil
	default:
		return "", fmt.Errorf("invalid split direction %q (must be horizontal/h or vertical/v)", dir)
	}
}

// ValidateLayout verifies that node is a well-formed binary split tree
// containing each required pane exactly once and all split percentages within [10, 90].
func ValidateLayout(node LayoutNode, requiredPanes []string) error {
	allowed := make(map[string]bool, len(requiredPanes))
	for _, p := range requiredPanes {
		allowed[p] = true
	}
	seen := make(map[string]bool, len(requiredPanes))

	if err := validateLayoutNode(node, allowed, seen); err != nil {
		return err
	}

	var missing []string
	for _, p := range requiredPanes {
		if !seen[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required pane(s): %s", strings.Join(missing, ", "))
	}
	return nil
}

func validateLayoutNode(node LayoutNode, allowed, seen map[string]bool) error {
	pane := strings.TrimSpace(node.Pane)
	isSplit := strings.TrimSpace(node.Direction) != "" || node.Percent != 0 || node.Before != nil || node.After != nil

	if pane != "" && isSplit {
		return fmt.Errorf("pane %q cannot also define split fields", pane)
	}
	if pane != "" {
		if len(allowed) > 0 && !allowed[pane] {
			return fmt.Errorf("unknown pane %q", pane)
		}
		if seen[pane] {
			return fmt.Errorf("duplicate pane %q", pane)
		}
		seen[pane] = true
		return nil
	}

	if !isSplit {
		return fmt.Errorf("empty layout node: must specify either pane or split")
	}
	if _, err := NormalizeDirection(node.Direction); err != nil {
		return err
	}
	if node.Percent < minSplitPercent || node.Percent > maxSplitPercent {
		return fmt.Errorf("split percent %.2f out of bounds (must be %.0f-%.0f)", node.Percent, minSplitPercent, maxSplitPercent)
	}
	if node.Before == nil || node.After == nil {
		return fmt.Errorf("split node must define both before and after children")
	}
	if err := validateLayoutNode(*node.Before, allowed, seen); err != nil {
		return err
	}
	return validateLayoutNode(*node.After, allowed, seen)
}

// ResolveLayoutPaths returns the repository (.bsq/layout.json) and user
// ($XDG_CONFIG_HOME/bsq/layout.json or ~/.config/bsq/layout.json) config paths.
func ResolveLayoutPaths(workdir, homeDir string, getenv func(string) string) (repoPath, userPath string) {
	get := bsq.ResolveGetenv(getenv)
	if strings.TrimSpace(workdir) != "" {
		repoPath = bsq.ResolveRepoStatePath(workdir, "layout.json")
	}
	if xdg := strings.TrimSpace(get("XDG_CONFIG_HOME")); xdg != "" {
		userPath = filepath.Join(xdg, "bsq", "layout.json")
		return repoPath, userPath
	}
	home := strings.TrimSpace(homeDir)
	if home == "" {
		home = strings.TrimSpace(get("HOME"))
	}
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home != "" {
		userPath = filepath.Join(home, ".config", "bsq", "layout.json")
	}
	return repoPath, userPath
}

// LoadLayoutConfig resolves workspace layouts using precedence:
// repo (.bsq/layout.json) -> user (~/.config/bsq/layout.json) -> built-in default.
// Missing layout files are ignored; partial overrides (e.g. only cos or only pm) are supported.
func LoadLayoutConfig(workdir, homeDir string, getenv func(string) string) (ResolvedLayoutConfig, error) {
	resolved := ResolvedLayoutConfig{
		CoS: DefaultCoSLayout(),
		PM:  DefaultPMLayout(),
	}

	repoPath, userPath := ResolveLayoutPaths(workdir, homeDir, getenv)
	for _, path := range []string{userPath, repoPath} {
		if path == "" {
			continue
		}
		cfg, ok, err := readLayoutConfigFile(path)
		if err != nil {
			return ResolvedLayoutConfig{}, err
		}
		if !ok {
			continue
		}
		if cfg.CoS != nil {
			if err := ValidateLayout(*cfg.CoS, RequiredCoSPanes); err != nil {
				return ResolvedLayoutConfig{}, fmt.Errorf("invalid cos layout in %s: %w", path, err)
			}
			resolved.CoS = *cfg.CoS
		}
		if cfg.PM != nil {
			if err := ValidateLayout(*cfg.PM, RequiredPMPanes); err != nil {
				return ResolvedLayoutConfig{}, fmt.Errorf("invalid pm layout in %s: %w", path, err)
			}
			resolved.PM = *cfg.PM
		}
	}
	return resolved, nil
}

func readLayoutConfigFile(path string) (LayoutConfig, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return LayoutConfig{}, false, nil
		}
		return LayoutConfig{}, false, fmt.Errorf("read layout config %s: %w", path, err)
	}
	var cfg LayoutConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return LayoutConfig{}, false, fmt.Errorf("parse layout config %s: %w", path, err)
	}
	return cfg, true, nil
}

// BuildRexLayout converts a validated LayoutNode into a RexLayoutNode using the
// provided map of pane name -> RexBlockSpec.
func BuildRexLayout(node LayoutNode, blocks map[string]bsq.RexBlockSpec) (bsq.RexLayoutNode, error) {
	pane := strings.TrimSpace(node.Pane)
	if pane != "" {
		blk, ok := blocks[pane]
		if !ok {
			return bsq.RexLayoutNode{}, fmt.Errorf("missing block definition for pane %q", pane)
		}
		blkCopy := blk
		return bsq.RexLayoutNode{Block: &blkCopy}, nil
	}

	dir, err := NormalizeDirection(node.Direction)
	if err != nil {
		return bsq.RexLayoutNode{}, err
	}
	if node.Before == nil || node.After == nil {
		return bsq.RexLayoutNode{}, fmt.Errorf("split node missing child")
	}
	before, err := BuildRexLayout(*node.Before, blocks)
	if err != nil {
		return bsq.RexLayoutNode{}, err
	}
	after, err := BuildRexLayout(*node.After, blocks)
	if err != nil {
		return bsq.RexLayoutNode{}, err
	}
	return bsq.RexLayoutNode{
		Split: &bsq.RexSplitSpec{
			Direction: dir,
			Ratio:     node.Percent / 100.0,
			Before:    &before,
			After:     &after,
		},
	}, nil
}
