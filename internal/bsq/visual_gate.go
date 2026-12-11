package bsq

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

var uiFileExtensions = map[string]bool{
	".html":   true,
	".htm":    true,
	".css":    true,
	".scss":   true,
	".js":     true,
	".jsx":    true,
	".ts":     true,
	".tsx":    true,
	".astro":  true,
	".vue":    true,
	".svelte": true,
	".tmpl":   true,
}

var uiDirPrefixes = []string{
	"site/",
	"internal/web/",
	"templates/",
}

// VisualGateOptions configures the UI-PR visual-reviewer gate in verify-and-land.
type VisualGateOptions struct {
	Workdir       string
	PRNumber      int
	ChangedFiles  []string
	VisualMode    string
	VisualCommand string
	VisualURL     string
	VisualOutDir  string
	Getenv        func(string) string
	LookPath      func(string) (string, error)
}

// VisualGateResult summarises the outcome of the visual-reviewer gate.
type VisualGateResult struct {
	Status     string                        `json:"status" yaml:"status"`
	Passed     bool                          `json:"passed" yaml:"passed"`
	Blocking   []acorn.VisualReviewerFinding `json:"blocking,omitempty" yaml:"blocking,omitempty"`
	Advisories []acorn.VisualReviewerFinding `json:"advisories,omitempty" yaml:"advisories,omitempty"`
	Artifacts  []string                      `json:"artifacts,omitempty" yaml:"artifacts,omitempty"`
	Skipped    bool                          `json:"skipped,omitempty" yaml:"skipped,omitempty"`
	SkipReason string                        `json:"skip_reason,omitempty" yaml:"skip_reason,omitempty"`
}

// ResolveVisualMode normalises and validates --visual mode values ("", "auto", "on", "off").
func ResolveVisualMode(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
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
	norm := filepath.ToSlash(strings.TrimSpace(p))
	norm = strings.TrimPrefix(norm, "./")
	norm = strings.TrimPrefix(norm, "/")
	if norm == "" {
		return false
	}
	lower := strings.ToLower(norm)
	for _, prefix := range uiDirPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	ext := strings.ToLower(path.Ext(lower))
	return uiFileExtensions[ext]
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

// DefaultRunVisualGate executes CheckVisualReviewer and classifies findings into
// blocking vs advisory tiers for `bsq verify-and-land`.
func DefaultRunVisualGate(_ context.Context, opts VisualGateOptions) (VisualGateResult, error) {
	outDir := strings.TrimSpace(opts.VisualOutDir)
	if outDir == "" && strings.TrimSpace(opts.Workdir) != "" && opts.PRNumber > 0 {
		outDir = filepath.Join(opts.Workdir, ".bsq", "visual-review", fmt.Sprintf("pr-%d", opts.PRNumber))
	}

	report, err := acorn.CheckVisualReviewer(opts.Workdir, acorn.VisualReviewerCheckOptions{
		PreviewURL:     strings.TrimSpace(opts.VisualURL),
		PreviewCommand: strings.TrimSpace(opts.VisualCommand),
		OutDir:         outDir,
		Getenv:         opts.Getenv,
		LookPath:       opts.LookPath,
	})
	if err != nil {
		return VisualGateResult{}, err
	}

	res := VisualGateResult{
		Status:     "passed",
		Passed:     true,
		Artifacts:  report.Artifacts,
		Skipped:    report.PlaywrightSkipped,
		SkipReason: report.SkipReason,
	}
	for _, f := range report.Findings {
		if strings.EqualFold(f.Severity, acorn.VisualSeverityBlocking) {
			res.Blocking = append(res.Blocking, f)
		} else {
			res.Advisories = append(res.Advisories, f)
		}
	}
	if len(res.Blocking) > 0 || !report.Passed {
		res.Status = "failed"
		res.Passed = false
	}
	return res, nil
}
