package gate

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

var uiFileExtensions = map[string]bool{
	".html": true, ".htm": true, ".css": true, ".scss": true,
	".js": true, ".jsx": true, ".ts": true, ".tsx": true,
	".astro": true, ".vue": true, ".svelte": true, ".tmpl": true,
}

var uiDirPrefixes = []string{"site/", "internal/web/", "templates/"}

// VisualGateOptions configures the UI-PR visual-reviewer gate in verify-and-land.
type VisualGateOptions struct {
	Workdir, VisualMode, VisualCommand, VisualURL, VisualOutDir string
	PRNumber                                                    int
	ChangedFiles                                                []string
	Getenv                                                      func(string) string
	LookPath                                                    func(string) (string, error)
}

// VisualGateResult summarises the outcome of the visual-reviewer gate.
type VisualGateResult struct {
	Status     string                  `json:"status" yaml:"status"`
	Passed     bool                    `json:"passed" yaml:"passed"`
	Blocking   []acorn.VerifierFinding `json:"blocking,omitempty" yaml:"blocking,omitempty"`
	Advisories []acorn.VerifierFinding `json:"advisories,omitempty" yaml:"advisories,omitempty"`
	Artifacts  []string                `json:"artifacts,omitempty" yaml:"artifacts,omitempty"`
	Skipped    bool                    `json:"skipped,omitempty" yaml:"skipped,omitempty"`
	SkipReason string                  `json:"skip_reason,omitempty" yaml:"skip_reason,omitempty"`
}

// ResolveVisualMode normalises and validates --visual mode values ("", "auto", "on", "off").
func ResolveVisualMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto", nil
	case "on", "true":
		return "on", nil
	case "off", "false":
		return "off", nil
	default:
		return "", fmt.Errorf("invalid visual mode %q (must be auto, on, or off)", raw)
	}
}

// IsUIPath reports whether a repository-relative path touches UI/frontend assets.
func IsUIPath(p string) bool {
	norm := strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "./"), "/")
	if norm == "" {
		return false
	}
	lower := strings.ToLower(norm)
	for _, prefix := range uiDirPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return uiFileExtensions[strings.ToLower(path.Ext(lower))]
}

// DetectUIFiles returns the subset of paths that match UI/frontend globs.
func DetectUIFiles(paths []string) []string {
	var matched []string
	for _, p := range paths {
		if IsUIPath(p) {
			matched = append(matched, p)
		}
	}
	return matched
}

// DefaultRunVisualGate executes the declarative visual-reviewer verifier and
// classifies findings into blocking vs advisory tiers for `bsq verify-and-land`.
func DefaultRunVisualGate(_ context.Context, opts VisualGateOptions) (VisualGateResult, error) {
	outDir := strings.TrimSpace(opts.VisualOutDir)
	if outDir == "" && strings.TrimSpace(opts.Workdir) != "" && opts.PRNumber > 0 {
		outDir = filepath.Join(opts.Workdir, ".bsq", "visual-review", fmt.Sprintf("pr-%d", opts.PRNumber))
	}
	ac, err := acorn.Load("visual-reviewer", acorn.LoadOptions{Getenv: opts.Getenv})
	if err != nil {
		return VisualGateResult{}, fmt.Errorf("load visual-reviewer acorn: %w", err)
	}
	report, err := acorn.RunVerifier(opts.Workdir, ac.Manifest.Verify, acorn.VerifierOptions{
		AcornName: ac.Manifest.Name, PreviewURL: strings.TrimSpace(opts.VisualURL),
		PreviewCmd: strings.TrimSpace(opts.VisualCommand), OutDir: outDir,
		CartridgeDir: ac.RootDir, LookPath: opts.LookPath,
	})
	if err != nil {
		return VisualGateResult{}, err
	}
	res := VisualGateResult{Status: "passed", Passed: true}
	if len(report.SkippedCommands) > 0 {
		res.Skipped, res.SkipReason = true, "skipped commands: "+strings.Join(report.SkippedCommands, ", ")
	}
	for _, f := range report.Findings {
		if strings.EqualFold(f.Severity, acorn.SeverityBlocking) {
			res.Blocking = append(res.Blocking, f)
		} else {
			res.Advisories = append(res.Advisories, f)
		}
	}
	if len(res.Blocking) > 0 || !report.Passed {
		res.Status, res.Passed = "failed", false
	}
	return res, nil
}
