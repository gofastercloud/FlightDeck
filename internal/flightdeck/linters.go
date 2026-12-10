package flightdeck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

const (
	defaultLinterTimeout = 60 * time.Second
	maxLinterOutputBytes = 64 * 1024
)

// LinterDiagnostic represents a single structured diagnostic emitted by a linter.
type LinterDiagnostic struct {
	Linter   string          `json:"linter"`
	Severity FindingSeverity `json:"severity"` // "BLOCKING" | "ADVISORY"
	File     string          `json:"file"`
	Line     int             `json:"line"`
	Column   int             `json:"column,omitempty"`
	Code     string          `json:"code,omitempty"`
	Message  string          `json:"message"`
}

// LinterResult captures the execution outcome of a single linter adapter.
type LinterResult struct {
	Name        string             `json:"name"`
	Command     string             `json:"command,omitempty"`
	Severity    FindingSeverity    `json:"severity"` // "BLOCKING" | "ADVISORY"
	Passed      bool               `json:"passed"`
	Skipped     bool               `json:"skipped,omitempty"`
	SkipReason  string             `json:"skip_reason,omitempty"`
	ExitCode    int                `json:"exit_code,omitempty"`
	DurationMs  int64              `json:"duration_ms,omitempty"`
	Output      string             `json:"output,omitempty"`
	Summary     string             `json:"summary,omitempty"`
	Diagnostics []LinterDiagnostic `json:"diagnostics,omitempty"`
}

// LinterSuiteResult aggregates all linter results into Critic Layer 1 findings
// and evidence commands.
type LinterSuiteResult struct {
	Results          []LinterResult    `json:"results"`
	BlockingFindings []BlockingFinding `json:"blocking_findings"`
	AdvisoryFindings []AdvisoryFinding `json:"advisory_findings"`
	Evidence         []EvidenceCommand `json:"evidence"`
	Passed           bool              `json:"passed"`
}

// LinterAdapter defines the pluggable interface implemented by built-in
// language adapters and custom declarative linters.
type LinterAdapter interface {
	Name() string
	Detect(workdir string) bool
	Available(lookPath func(string) (string, error)) bool
	Run(ctx context.Context, workdir string, files []string) (LinterResult, error)
}

// LinterCommandRunner executes an external linter command without a shell.
type LinterCommandRunner func(ctx context.Context, workdir, bin string, args []string) (output []byte, exitCode int, err error)

// LinterRunOptions configures RunLinters.
type LinterRunOptions struct {
	Workdir     string
	OrgPackDir  string
	Acorn       string
	Files       []string
	ChangedOnly bool
	SkipBuiltin bool
	Timeout     time.Duration
	Getenv      func(string) string
	LookPath    func(string) (string, error)
	CmdRunner   LinterCommandRunner
	Extra       []LinterAdapter
}

// LoadRepoLinters loads declarative linters from .bsq/linters.json (or legacy
// .flightdeck/linters.json via ResolveRepoStatePath). Returns nil, nil when absent.
func LoadRepoLinters(workdir string) ([]OrgPackLinter, error) {
	if strings.TrimSpace(workdir) == "" {
		return nil, nil
	}
	path := ResolveRepoStatePath(workdir, "linters.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read repo linters.json (%s): %w", path, err)
	}
	linters, err := parseLintersJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse repo linters.json (%s): %w", path, err)
	}
	return linters, nil
}

// LoadMergedLinters loads org-pack linters and repo linters and merges them
// monotonically (repo can add linters or upgrade advisory -> blocking, never
// remove or downgrade org linters).
func LoadMergedLinters(workdir, orgPackDir string, getenv func(string) string) ([]OrgPackLinter, error) {
	var orgLinters []OrgPackLinter
	if resolvedOrg := ResolveOrgPackDir(orgPackDir, workdir, getenv); resolvedOrg != "" {
		pack, err := LoadOrgPack(resolvedOrg)
		if err != nil {
			return nil, err
		}
		if pack != nil {
			orgLinters = pack.Linters
		}
	}
	repoLinters, err := LoadRepoLinters(workdir)
	if err != nil {
		return nil, err
	}
	return MergeOrgAndRepoLinters(orgLinters, repoLinters), nil
}

// RunLinters executes auto-detected built-in adapters (unless SkipBuiltin) and
// monotonically merged declarative linters from org-pack + .bsq/linters.json.
func RunLinters(ctx context.Context, opts LinterRunOptions) (LinterSuiteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		return LinterSuiteResult{}, errors.New("linter workdir must not be empty")
	}
	absWorkdir, err := filepath.Abs(workdir)
	if err != nil {
		return LinterSuiteResult{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	workdir = absWorkdir

	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	cmdRunner := opts.CmdRunner
	if cmdRunner == nil {
		cmdRunner = defaultLinterCommandRunner
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultLinterTimeout
	}

	activeAcorn, err := LoadActiveAcorn(opts.Acorn, workdir, opts.OrgPackDir, opts.Getenv)
	if err != nil {
		return LinterSuiteResult{}, err
	}

	var mergedCustom []OrgPackLinter
	if activeAcorn == nil {
		mergedCustom, err = LoadMergedLinters(workdir, opts.OrgPackDir, opts.Getenv)
		if err != nil {
			return LinterSuiteResult{}, err
		}
	} else {
		var orgLinters []OrgPackLinter
		if resolvedOrg := ResolveOrgPackDir(opts.OrgPackDir, workdir, opts.Getenv); resolvedOrg != "" {
			pack, packErr := LoadOrgPack(resolvedOrg)
			if packErr != nil {
				return LinterSuiteResult{}, packErr
			}
			if pack != nil {
				orgLinters = pack.Linters
			}
		}
		repoLinters, repoErr := LoadRepoLinters(workdir)
		if repoErr != nil {
			return LinterSuiteResult{}, repoErr
		}
		acornLinters := AcornLayer1Linters(activeAcorn)
		combined := make([]OrgPackLinter, 0, len(acornLinters)+len(repoLinters))
		combined = append(combined, acornLinters...)
		combined = append(combined, repoLinters...)
		mergedCustom = MergeOrgAndRepoLinters(orgLinters, combined)
	}

	skipBuiltin := opts.SkipBuiltin || (activeAcorn != nil && activeAcorn.Manifest.ArtifactMode != "" && activeAcorn.Manifest.ArtifactMode != acorn.ArtifactModeCode)

	var adapters []LinterAdapter
	severityOverrides := make(map[string]FindingSeverity)
	for _, cfg := range mergedCustom {
		if strings.TrimSpace(cfg.Command) == "" {
			if strings.EqualFold(strings.TrimSpace(cfg.Severity), "blocking") {
				severityOverrides[strings.ToLower(strings.TrimSpace(cfg.Name))] = SeverityBlocking
			}
			continue
		}
		adapters = append(adapters, NewCustomLinterAdapter(cfg, lookPath, cmdRunner, timeout))
	}
	if !skipBuiltin {
		builtins := builtinLinterAdapters(workdir, lookPath, cmdRunner, timeout)
		for _, b := range builtins {
			if override, ok := severityOverrides[strings.ToLower(strings.TrimSpace(b.Name()))]; ok && override == SeverityBlocking {
				if up, canUpgrade := b.(interface{ SetSeverity(FindingSeverity) }); canUpgrade {
					up.SetSeverity(SeverityBlocking)
				}
			}
			adapters = append(adapters, b)
		}
	}
	adapters = append(adapters, opts.Extra...)

	// Deduplicate by adapter name; mergedCustom entries precede built-ins so
	// org-pack/repo configs take monotonic precedence over weaker built-in defaults.
	seen := make(map[string]struct{}, len(adapters))
	var deduped []LinterAdapter
	for _, a := range adapters {
		if a == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(a.Name()))
		if key != "" {
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
		}
		deduped = append(deduped, a)
	}

	var files []string
	if len(opts.Files) > 0 {
		for _, f := range normaliseFileList(workdir, opts.Files) {
			if fileExists(filepath.Join(workdir, f)) {
				files = append(files, f)
			}
		}
	} else if opts.ChangedOnly {
		changed, chErr := gitChangedFiles(ctx, workdir)
		if chErr == nil {
			files = normaliseFileList(workdir, changed)
		}
	}

	suite := LinterSuiteResult{
		Results:          make([]LinterResult, 0, len(deduped)),
		BlockingFindings: []BlockingFinding{},
		AdvisoryFindings: []AdvisoryFinding{},
		Evidence:         []EvidenceCommand{},
		Passed:           true,
	}

	for _, adapter := range deduped {
		if !adapter.Detect(workdir) {
			suite.Results = append(suite.Results, LinterResult{
				Name:       adapter.Name(),
				Severity:   adapterSeverity(adapter),
				Passed:     true,
				Skipped:    true,
				SkipReason: "language/project not detected",
			})
			continue
		}
		if !adapter.Available(lookPath) {
			// Built-in adapters always skip gracefully when the tool is absent.
			// Custom adapters skip when optional/skip_if_missing, otherwise fail.
			if custom, ok := adapter.(*CustomLinterAdapter); ok && !custom.cfg.Optional && !custom.cfg.SkipIfMissing {
				res := LinterResult{
					Name:     adapter.Name(),
					Command:  custom.commandDisplay(),
					Severity: custom.severity(),
					Passed:   false,
					ExitCode: 127,
					Summary:  fmt.Sprintf("required linter binary %q not found on PATH", custom.binName()),
				}
				suite.Results = append(suite.Results, res)
				appendLinterFindings(&suite, res)
				continue
			}
			suite.Results = append(suite.Results, LinterResult{
				Name:       adapter.Name(),
				Severity:   adapterSeverity(adapter),
				Passed:     true,
				Skipped:    true,
				SkipReason: "tool not installed locally",
			})
			continue
		}

		res, runErr := adapter.Run(ctx, workdir, files)
		if runErr != nil && res.Name == "" {
			res.Name = adapter.Name()
		}
		if res.Severity == "" {
			res.Severity = adapterSeverity(adapter)
		}
		if runErr != nil && res.Passed {
			res.Passed = false
			if res.Summary == "" {
				res.Summary = runErr.Error()
			}
		}
		suite.Results = append(suite.Results, res)
		if !res.Skipped {
			cmdLabel := res.Command
			if cmdLabel == "" {
				cmdLabel = res.Name
			}
			summary := res.Summary
			if summary == "" {
				if res.Passed {
					summary = "ok"
				} else {
					summary = fmt.Sprintf("exit %d", res.ExitCode)
				}
			}
			suite.Evidence = append(suite.Evidence, EvidenceCommand{
				Command:    cmdLabel,
				ExitCode:   res.ExitCode,
				DurationMs: res.DurationMs,
				Summary:    truncateLinterSummary(summary, 240),
			})
			if !res.Passed {
				appendLinterFindings(&suite, res)
			}
		}
	}

	suite.Passed = len(suite.BlockingFindings) == 0
	return suite, nil
}

func appendLinterFindings(suite *LinterSuiteResult, res LinterResult) {
	sev := res.Severity
	if sev == "" {
		sev = SeverityAdvisory
	}
	remediation := fmt.Sprintf("fix diagnostics reported by %s", res.Name)
	if len(res.Diagnostics) == 0 {
		msg := res.Summary
		if msg == "" {
			msg = fmt.Sprintf("linter %s failed (exit %d)", res.Name, res.ExitCode)
		}
		f := BlockingFinding{
			Code:        FindingLinterFailed,
			Severity:    sev,
			File:        "",
			Line:        0,
			Message:     fmt.Sprintf("[%s] %s", res.Name, msg),
			Remediation: remediation,
		}
		if sev == SeverityBlocking {
			suite.BlockingFindings = append(suite.BlockingFindings, f)
		} else {
			suite.AdvisoryFindings = append(suite.AdvisoryFindings, f)
		}
		return
	}

	for _, d := range res.Diagnostics {
		dSev := d.Severity
		if dSev == "" {
			dSev = sev
		}
		msg := d.Message
		if d.Code != "" {
			msg = fmt.Sprintf("[%s:%s] %s", res.Name, d.Code, d.Message)
		} else {
			msg = fmt.Sprintf("[%s] %s", res.Name, d.Message)
		}
		f := BlockingFinding{
			Code:        FindingLinterFailed,
			Severity:    dSev,
			File:        d.File,
			Line:        d.Line,
			Message:     msg,
			Remediation: remediation,
		}
		if dSev == SeverityBlocking {
			suite.BlockingFindings = append(suite.BlockingFindings, f)
		} else {
			suite.AdvisoryFindings = append(suite.AdvisoryFindings, f)
		}
	}
}

func adapterSeverity(a LinterAdapter) FindingSeverity {
	if s, ok := a.(interface{ Severity() FindingSeverity }); ok {
		return s.Severity()
	}
	return SeverityAdvisory
}

func defaultLinterCommandRunner(ctx context.Context, workdir, bin string, args []string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = workdir
	var buf limitedBuffer
	buf.limit = maxLinterOutputBytes
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}
	return buf.Bytes(), exitCode, err
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.limit <= 0 {
		return l.buf.Write(p)
	}
	rem := l.limit - l.buf.Len()
	if rem <= 0 {
		l.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		l.truncated = true
		_, _ = l.buf.Write(p[:rem])
		return len(p), nil
	}
	return l.buf.Write(p)
}

func (l *limitedBuffer) Bytes() []byte {
	if !l.truncated {
		return l.buf.Bytes()
	}
	out := make([]byte, l.buf.Len())
	copy(out, l.buf.Bytes())
	return append(out, []byte("\n...[output truncated]")...)
}

var _ io.Writer = (*limitedBuffer)(nil)

// --- Built-in Adapters ---

func builtinLinterAdapters(workdir string, lookPath func(string) (string, error), runner LinterCommandRunner, timeout time.Duration) []LinterAdapter {
	return []LinterAdapter{
		&builtinCommandAdapter{
			name:     "go-vet",
			severity: SeverityBlocking,
			bin:      "go",
			args:     []string{"vet", "./..."},
			detect:   detectGoRepo,
			runner:   runner,
			timeout:  timeout,
		},
		&gofmtAdapter{
			runner:  runner,
			timeout: timeout,
		},
		&builtinCommandAdapter{
			name:     "golangci-lint",
			severity: SeverityAdvisory,
			bin:      "golangci-lint",
			args:     []string{"run"},
			detect:   detectGoRepo,
			runner:   runner,
			timeout:  timeout,
		},
		&builtinCommandAdapter{
			name:     "staticcheck",
			severity: SeverityAdvisory,
			bin:      "staticcheck",
			args:     []string{"./..."},
			detect:   detectGoRepo,
			runner:   runner,
			timeout:  timeout,
		},
		&pythonRuffAdapter{
			runner:  runner,
			timeout: timeout,
		},
		&pythonTypecheckAdapter{
			runner:  runner,
			timeout: timeout,
		},
		&jsLintAdapter{
			workdir:  workdir,
			lookPath: lookPath,
			runner:   runner,
			timeout:  timeout,
		},
		&tscAdapter{
			workdir:  workdir,
			lookPath: lookPath,
			runner:   runner,
			timeout:  timeout,
		},
		&pythonPytestAdapter{
			runner:  runner,
			timeout: timeout,
		},
		&builtinCommandAdapter{
			name:     "cargo-check",
			severity: SeverityBlocking,
			bin:      "cargo",
			args:     []string{"check", "--message-format=short"},
			detect:   detectCargoManifest,
			runner:   runner,
			timeout:  timeout,
		},
		&builtinCommandAdapter{
			name:     "cargo-clippy",
			severity: SeverityAdvisory,
			bin:      "cargo",
			args:     []string{"clippy", "--message-format=short"},
			detect:   detectCargoManifest,
			runner:   runner,
			timeout:  timeout,
		},
		&rustfmtAdapter{
			workdir: workdir,
			runner:  runner,
			timeout: timeout,
		},
		&javaBuildAdapter{
			name:         "maven-compile",
			workdir:      workdir,
			manifestFile: "pom.xml",
			wrapperBin:   "mvnw",
			fallbackBin:  "mvn",
			args:         []string{"-B", "-q", "test-compile"},
			runner:       runner,
			timeout:      timeout,
		},
		&javaBuildAdapter{
			name:         "gradle-check",
			workdir:      workdir,
			manifestFile: "build.gradle",
			altManifest:  "build.gradle.kts",
			wrapperBin:   "gradlew",
			fallbackBin:  "gradle",
			args:         []string{"compileJava", "--quiet"},
			runner:       runner,
			timeout:      timeout,
		},
		&javaCheckstyleAdapter{
			runner:  runner,
			timeout: timeout,
		},
		&javaSpotbugsAdapter{
			runner:  runner,
			timeout: timeout,
		},
	}
}

type builtinCommandAdapter struct {
	name     string
	severity FindingSeverity
	bin      string
	args     []string
	detect   func(workdir string) bool
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *builtinCommandAdapter) Name() string               { return a.name }
func (a *builtinCommandAdapter) Severity() FindingSeverity  { return a.severity }
func (a *builtinCommandAdapter) SetSeverity(s FindingSeverity) { a.severity = s }
func (a *builtinCommandAdapter) Detect(workdir string) bool {
	return a.detect(workdir)
}
func (a *builtinCommandAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath(a.bin)
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *builtinCommandAdapter) Run(ctx context.Context, workdir string, _ []string) (LinterResult, error) {
	bin := a.resolved
	if bin == "" {
		bin = a.bin
	}
	return runCommandAdapter(ctx, a.name, a.severity, workdir, bin, a.args, "auto", a.runner, a.timeout)
}

type gofmtAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *gofmtAdapter) Name() string               { return "gofmt" }
func (a *gofmtAdapter) Severity() FindingSeverity  { return SeverityAdvisory }
func (a *gofmtAdapter) Detect(workdir string) bool { return detectGoRepo(workdir) }
func (a *gofmtAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath("gofmt")
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *gofmtAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	goFiles := filterFilesByExt(files, ".go")
	if len(files) == 0 {
		goFiles = discoverFilesByExt(workdir, []string{".go"})
	}
	filtered := make([]string, 0, len(goFiles))
	for _, f := range goFiles {
		if isGeneratedOrVendorGoFile(f) {
			continue
		}
		filtered = append(filtered, f)
	}
	if len(filtered) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .go files",
		}, nil
	}
	bin := a.resolved
	if bin == "" {
		bin = "gofmt"
	}
	args := append([]string{"-l"}, filtered...)
	runCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	start := time.Now()
	out, exitCode, err := a.runner(runCtx, workdir, bin, args)
	dur := time.Since(start).Milliseconds()
	outStr := strings.TrimSpace(string(out))

	res := LinterResult{
		Name:       a.Name(),
		Command:    "gofmt -l",
		Severity:   a.Severity(),
		ExitCode:   exitCode,
		DurationMs: dur,
		Output:     outStr,
		Passed:     err == nil && exitCode == 0 && outStr == "",
	}
	if outStr != "" {
		for _, line := range strings.Split(outStr, "\n") {
			f := normaliseDiagFile(workdir, strings.TrimSpace(line))
			if f == "" {
				continue
			}
			res.Diagnostics = append(res.Diagnostics, LinterDiagnostic{
				Linter:   a.Name(),
				Severity: a.Severity(),
				File:     f,
				Line:     1,
				Message:  "file is not gofmt-formatted",
			})
		}
		if len(res.Diagnostics) > 0 {
			res.Passed = false
			res.Summary = fmt.Sprintf("%d unformatted Go file(s)", len(res.Diagnostics))
		}
	}
	if res.Passed && res.Summary == "" {
		res.Summary = "ok"
	} else if !res.Passed && res.Summary == "" {
		res.Summary = firstNonEmptyLine(outStr)
	}
	return res, nil
}

type pythonRuffAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *pythonRuffAdapter) Name() string               { return "ruff" }
func (a *pythonRuffAdapter) Severity() FindingSeverity  { return SeverityBlocking }
func (a *pythonRuffAdapter) Detect(workdir string) bool { return detectPythonRepo(workdir) }
func (a *pythonRuffAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath("ruff")
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *pythonRuffAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	targets := []string{"."}
	if len(files) > 0 {
		pyFiles := filterFilesByExt(files, ".py")
		if len(pyFiles) == 0 {
			return LinterResult{
				Name:       a.Name(),
				Severity:   a.Severity(),
				Passed:     true,
				Skipped:    true,
				SkipReason: "no matching .py files",
			}, nil
		}
		targets = pyFiles
	}
	bin := a.resolved
	if bin == "" {
		bin = "ruff"
	}
	args := append([]string{"check"}, targets...)
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, "line", a.runner, a.timeout)
}

type pythonTypecheckAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	tool     string
	resolved string
}

func (a *pythonTypecheckAdapter) Name() string {
	if a.tool != "" {
		return a.tool
	}
	return "py-typecheck"
}
func (a *pythonTypecheckAdapter) Severity() FindingSeverity  { return SeverityAdvisory }
func (a *pythonTypecheckAdapter) Detect(workdir string) bool { return detectPythonRepo(workdir) }
func (a *pythonTypecheckAdapter) Available(lookPath func(string) (string, error)) bool {
	for _, candidate := range []string{"ty", "pyright"} {
		if p, err := lookPath(candidate); err == nil && strings.TrimSpace(p) != "" {
			a.tool = candidate
			a.resolved = p
			return true
		}
	}
	return false
}
func (a *pythonTypecheckAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	if len(files) > 0 && len(filterFilesByExt(files, ".py")) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .py files",
		}, nil
	}
	var args []string
	if a.tool == "ty" {
		args = []string{"check"}
	}
	if len(files) > 0 {
		args = append(args, filterFilesByExt(files, ".py")...)
	}
	bin := a.resolved
	if bin == "" {
		bin = a.tool
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, "auto", a.runner, a.timeout)
}

type jsLintAdapter struct {
	workdir  string
	lookPath func(string) (string, error)
	runner   LinterCommandRunner
	timeout  time.Duration
	tool     string
	resolved string
}

func (a *jsLintAdapter) Name() string {
	if a.tool != "" {
		return a.tool
	}
	return "js-lint"
}
func (a *jsLintAdapter) Severity() FindingSeverity  { return SeverityAdvisory }
func (a *jsLintAdapter) Detect(workdir string) bool { return detectJSTSRepo(workdir) }
func (a *jsLintAdapter) Available(lookPath func(string) (string, error)) bool {
	if lookPath == nil {
		lookPath = a.lookPath
	}
	for _, candidate := range []string{"biome", "eslint"} {
		if p, ok := resolveNodeOrPathTool(a.workdir, candidate, lookPath); ok {
			a.tool = candidate
			a.resolved = p
			return true
		}
	}
	return false
}
func (a *jsLintAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	targets := []string{"."}
	if len(files) > 0 {
		jsFiles := filterFilesByExt(files, ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs")
		if len(jsFiles) == 0 {
			return LinterResult{
				Name:       a.Name(),
				Severity:   a.Severity(),
				Passed:     true,
				Skipped:    true,
				SkipReason: "no matching JS/TS files",
			}, nil
		}
		targets = jsFiles
	}
	var args []string
	if a.tool == "biome" {
		args = append([]string{"check"}, targets...)
	} else {
		args = targets
	}
	bin := a.resolved
	if bin == "" {
		bin = a.tool
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, "auto", a.runner, a.timeout)
}

type tscAdapter struct {
	workdir  string
	lookPath func(string) (string, error)
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *tscAdapter) Name() string              { return "tsc" }
func (a *tscAdapter) Severity() FindingSeverity { return SeverityAdvisory }
func (a *tscAdapter) Detect(workdir string) bool {
	return fileExists(filepath.Join(workdir, "tsconfig.json"))
}
func (a *tscAdapter) Available(lookPath func(string) (string, error)) bool {
	if lookPath == nil {
		lookPath = a.lookPath
	}
	if p, ok := resolveNodeOrPathTool(a.workdir, "tsc", lookPath); ok {
		a.resolved = p
		return true
	}
	return false
}
func (a *tscAdapter) Run(ctx context.Context, workdir string, _ []string) (LinterResult, error) {
	bin := a.resolved
	if bin == "" {
		bin = "tsc"
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, []string{"--noEmit"}, "line", a.runner, a.timeout)
}

type pythonPytestAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *pythonPytestAdapter) Name() string              { return "pytest" }
func (a *pythonPytestAdapter) Severity() FindingSeverity { return SeverityAdvisory }
func (a *pythonPytestAdapter) Detect(workdir string) bool {
	return detectPythonRepo(workdir) && hasPythonTests(workdir)
}
func (a *pythonPytestAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath("pytest")
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *pythonPytestAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	if len(files) > 0 && len(filterFilesByExt(files, ".py")) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .py files",
		}, nil
	}
	bin := a.resolved
	if bin == "" {
		bin = "pytest"
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, []string{"-q"}, "line", a.runner, a.timeout)
}

type rustfmtAdapter struct {
	workdir  string
	runner   LinterCommandRunner
	timeout  time.Duration
	useCargo bool
	resolved string
}

func (a *rustfmtAdapter) Name() string               { return "rustfmt-check" }
func (a *rustfmtAdapter) Severity() FindingSeverity  { return SeverityAdvisory }
func (a *rustfmtAdapter) Detect(workdir string) bool { return detectRustRepo(workdir) }
func (a *rustfmtAdapter) Available(lookPath func(string) (string, error)) bool {
	if detectCargoManifest(a.workdir) {
		if p, err := lookPath("cargo"); err == nil && strings.TrimSpace(p) != "" {
			a.useCargo = true
			a.resolved = p
			return true
		}
	}
	if p, err := lookPath("rustfmt"); err == nil && strings.TrimSpace(p) != "" {
		a.useCargo = false
		a.resolved = p
		return true
	}
	return false
}
func (a *rustfmtAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	rsFiles := filterFilesByExt(files, ".rs")
	if len(files) > 0 && len(rsFiles) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .rs files",
		}, nil
	}
	if a.useCargo {
		bin := a.resolved
		if bin == "" {
			bin = "cargo"
		}
		return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, []string{"fmt", "--", "--check"}, "line", a.runner, a.timeout)
	}
	if len(rsFiles) == 0 {
		rsFiles = discoverFilesByExt(workdir, []string{".rs"})
	}
	if len(rsFiles) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .rs files",
		}, nil
	}
	bin := a.resolved
	if bin == "" {
		bin = "rustfmt"
	}
	args := append([]string{"--check"}, rsFiles...)
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, "line", a.runner, a.timeout)
}

type javaBuildAdapter struct {
	name         string
	workdir      string
	manifestFile string
	altManifest  string
	wrapperBin   string
	fallbackBin  string
	args         []string
	runner       LinterCommandRunner
	timeout      time.Duration
	resolved     string
}

func (a *javaBuildAdapter) Name() string              { return a.name }
func (a *javaBuildAdapter) Severity() FindingSeverity { return SeverityBlocking }
func (a *javaBuildAdapter) Detect(workdir string) bool {
	if fileExists(filepath.Join(workdir, a.manifestFile)) {
		return true
	}
	return a.altManifest != "" && fileExists(filepath.Join(workdir, a.altManifest))
}
func (a *javaBuildAdapter) Available(lookPath func(string) (string, error)) bool {
	if a.wrapperBin != "" && a.workdir != "" {
		wrapperPath := filepath.Join(a.workdir, a.wrapperBin)
		if info, err := os.Stat(wrapperPath); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			a.resolved = wrapperPath
			return true
		}
	}
	if lookPath != nil {
		if p, err := lookPath(a.fallbackBin); err == nil && strings.TrimSpace(p) != "" {
			a.resolved = p
			return true
		}
	}
	return false
}
func (a *javaBuildAdapter) Run(ctx context.Context, workdir string, _ []string) (LinterResult, error) {
	bin := a.resolved
	if bin == "" {
		bin = a.fallbackBin
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, a.args, "line", a.runner, a.timeout)
}

type javaCheckstyleAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *javaCheckstyleAdapter) Name() string              { return "checkstyle" }
func (a *javaCheckstyleAdapter) Severity() FindingSeverity { return SeverityAdvisory }
func (a *javaCheckstyleAdapter) Detect(workdir string) bool {
	return detectJavaRepo(workdir) && checkstyleConfigPath(workdir) != ""
}
func (a *javaCheckstyleAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath("checkstyle")
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *javaCheckstyleAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	javaFiles := filterFilesByExt(files, ".java")
	if len(files) > 0 && len(javaFiles) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .java files",
		}, nil
	}
	if len(javaFiles) == 0 {
		javaFiles = discoverFilesByExt(workdir, []string{".java"})
	}
	if len(javaFiles) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .java files",
		}, nil
	}
	cfg := checkstyleConfigPath(workdir)
	if cfg == "" {
		cfg = "checkstyle.xml"
	}
	bin := a.resolved
	if bin == "" {
		bin = "checkstyle"
	}
	args := append([]string{"-c", cfg}, javaFiles...)
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, "line", a.runner, a.timeout)
}

type javaSpotbugsAdapter struct {
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

func (a *javaSpotbugsAdapter) Name() string               { return "spotbugs" }
func (a *javaSpotbugsAdapter) Severity() FindingSeverity  { return SeverityAdvisory }
func (a *javaSpotbugsAdapter) Detect(workdir string) bool { return detectJavaRepo(workdir) }
func (a *javaSpotbugsAdapter) Available(lookPath func(string) (string, error)) bool {
	p, err := lookPath("spotbugs")
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}
func (a *javaSpotbugsAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	if len(files) > 0 && len(filterFilesByExt(files, ".java")) == 0 {
		return LinterResult{
			Name:       a.Name(),
			Severity:   a.Severity(),
			Passed:     true,
			Skipped:    true,
			SkipReason: "no matching .java files",
		}, nil
	}
	bin := a.resolved
	if bin == "" {
		bin = "spotbugs"
	}
	return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, []string{"-textui", "."}, "line", a.runner, a.timeout)
}

// --- Custom Declarative Adapter ---

// CustomLinterAdapter wraps a declarative OrgPackLinter entry from
// .bsq/linters.json or an org-pack linters.json.
type CustomLinterAdapter struct {
	cfg      OrgPackLinter
	lookPath func(string) (string, error)
	runner   LinterCommandRunner
	timeout  time.Duration
	resolved string
}

// NewCustomLinterAdapter constructs a LinterAdapter from an OrgPackLinter config.
func NewCustomLinterAdapter(cfg OrgPackLinter, lookPath func(string) (string, error), runner LinterCommandRunner, timeout time.Duration) *CustomLinterAdapter {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if runner == nil {
		runner = defaultLinterCommandRunner
	}
	if cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
	} else if timeout <= 0 {
		timeout = defaultLinterTimeout
	}
	return &CustomLinterAdapter{
		cfg:      cfg,
		lookPath: lookPath,
		runner:   runner,
		timeout:  timeout,
	}
}

func (a *CustomLinterAdapter) Name() string {
	if strings.TrimSpace(a.cfg.Name) != "" {
		return strings.TrimSpace(a.cfg.Name)
	}
	return a.binName()
}

func (a *CustomLinterAdapter) Severity() FindingSeverity {
	return a.severity()
}

func (a *CustomLinterAdapter) severity() FindingSeverity {
	if strings.EqualFold(strings.TrimSpace(a.cfg.Severity), "blocking") {
		return SeverityBlocking
	}
	return SeverityAdvisory
}

func (a *CustomLinterAdapter) binAndArgs() (string, []string) {
	if len(a.cfg.Args) > 0 {
		return strings.TrimSpace(a.cfg.Command), append([]string(nil), a.cfg.Args...)
	}
	parts := splitCommandArgs(a.cfg.Command)
	if len(parts) == 0 {
		return "", nil
	}
	return parts[0], parts[1:]
}

func (a *CustomLinterAdapter) binName() string {
	bin, _ := a.binAndArgs()
	return bin
}

func (a *CustomLinterAdapter) commandDisplay() string {
	bin, args := a.binAndArgs()
	if len(args) == 0 {
		return bin
	}
	return bin + " " + strings.Join(args, " ")
}

func (a *CustomLinterAdapter) Detect(workdir string) bool {
	if len(a.cfg.Languages) == 0 {
		return true
	}
	for _, lang := range a.cfg.Languages {
		if detectLanguage(workdir, lang) {
			return true
		}
	}
	return false
}

func (a *CustomLinterAdapter) Available(lookPath func(string) (string, error)) bool {
	bin := a.binName()
	if bin == "" {
		return false
	}
	if lookPath == nil {
		lookPath = a.lookPath
	}
	p, err := lookPath(bin)
	if err != nil || strings.TrimSpace(p) == "" {
		return false
	}
	a.resolved = p
	return true
}

func (a *CustomLinterAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	if len(a.cfg.Patterns) > 0 && len(files) > 0 {
		matched := filterFilesByPatterns(files, a.cfg.Patterns)
		if len(matched) == 0 {
			return LinterResult{
				Name:       a.Name(),
				Severity:   a.severity(),
				Passed:     true,
				Skipped:    true,
				SkipReason: "no matching files",
			}, nil
		}
	}
	bin, args := a.binAndArgs()
	if bin == "" {
		return LinterResult{
			Name:     a.Name(),
			Severity: a.severity(),
			Passed:   false,
			ExitCode: 2,
			Summary:  "empty linter command",
		}, errors.New("empty linter command")
	}
	execBin := a.resolved
	if execBin == "" {
		execBin = bin
	}
	return runCommandAdapter(ctx, a.Name(), a.severity(), workdir, execBin, args, a.cfg.Format, a.runner, a.timeout)
}

func runCommandAdapter(
	ctx context.Context,
	name string,
	sev FindingSeverity,
	workdir string,
	bin string,
	args []string,
	format string,
	runner LinterCommandRunner,
	timeout time.Duration,
) (LinterResult, error) {
	if timeout <= 0 {
		timeout = defaultLinterTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	out, exitCode, err := runner(runCtx, workdir, bin, args)
	dur := time.Since(start).Milliseconds()

	outStr := strings.TrimSpace(string(out))
	passed := err == nil && exitCode == 0
	cmdDisplay := filepath.Base(bin)
	if len(args) > 0 {
		cmdDisplay += " " + strings.Join(args, " ")
	}

	var diags []LinterDiagnostic
	if !passed || outStr != "" {
		diags = ParseLinterDiagnostics(name, sev, workdir, outStr, format)
	}
	summary := "ok"
	if !passed {
		if len(diags) > 0 {
			summary = fmt.Sprintf("%d diagnostic(s): %s", len(diags), diags[0].Message)
		} else if outStr != "" {
			summary = firstNonEmptyLine(outStr)
		} else if err != nil {
			summary = err.Error()
		} else {
			summary = fmt.Sprintf("exit %d", exitCode)
		}
	}

	return LinterResult{
		Name:        name,
		Command:     cmdDisplay,
		Severity:    sev,
		Passed:      passed,
		ExitCode:    exitCode,
		DurationMs:  dur,
		Output:      outStr,
		Summary:     truncateLinterSummary(summary, 240),
		Diagnostics: diags,
	}, nil
}

// --- Structured Diagnostic Parsing ---

var (
	lineDiagRe = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?:\s*(.+)$`)
	diagCodeRe = regexp.MustCompile(`^\[([A-Za-z0-9_.-]+)\]\s*(.+)$`)
)

// ParseLinterDiagnostics parses common line-based (`file:line(:col)?: message`)
// or JSON diagnostic output into structured LinterDiagnostic entries.
func ParseLinterDiagnostics(linter string, sev FindingSeverity, workdir, output, format string) []LinterDiagnostic {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil
	}
	fmtMode := strings.ToLower(strings.TrimSpace(format))
	if fmtMode == "" {
		fmtMode = "auto"
	}
	if fmtMode == "json" || (fmtMode == "auto" && (strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{"))) {
		if diags, ok := parseJSONDiagnostics(linter, sev, workdir, trimmed); ok {
			return diags
		}
		if fmtMode == "json" {
			return nil
		}
	}
	return parseLineDiagnostics(linter, sev, workdir, trimmed)
}

type rawJSONDiagnostic struct {
	File     string `json:"file"`
	Path     string `json:"path"`
	Filename string `json:"filename"`
	Line     int    `json:"line"`
	Row      int    `json:"row"`
	Column   int    `json:"column"`
	Col      int    `json:"col"`
	Code     string `json:"code"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
	Text     string `json:"text"`
	Severity string `json:"severity"`
}

func parseJSONDiagnostics(linter string, defaultSev FindingSeverity, workdir, raw string) ([]LinterDiagnostic, bool) {
	var items []rawJSONDiagnostic
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		var wrapper struct {
			Diagnostics []rawJSONDiagnostic `json:"diagnostics"`
			Issues      []rawJSONDiagnostic `json:"issues"`
			Results     []rawJSONDiagnostic `json:"results"`
		}
		if wErr := json.Unmarshal([]byte(raw), &wrapper); wErr != nil {
			return nil, false
		}
		switch {
		case len(wrapper.Diagnostics) > 0:
			items = wrapper.Diagnostics
		case len(wrapper.Issues) > 0:
			items = wrapper.Issues
		case len(wrapper.Results) > 0:
			items = wrapper.Results
		default:
			return nil, true
		}
	}

	out := make([]LinterDiagnostic, 0, len(items))
	for _, it := range items {
		file := firstNonEmptyTrimmed(it.File, it.Path, it.Filename)
		msg := firstNonEmptyTrimmed(it.Message, it.Text)
		if file == "" && msg == "" {
			continue
		}
		line := it.Line
		if line <= 0 {
			line = it.Row
		}
		col := it.Column
		if col <= 0 {
			col = it.Col
		}
		sev := defaultSev
		if strings.EqualFold(it.Severity, "blocking") || strings.EqualFold(it.Severity, "error") {
			sev = SeverityBlocking
		} else if strings.EqualFold(it.Severity, "advisory") || strings.EqualFold(it.Severity, "warning") {
			sev = SeverityAdvisory
		}
		out = append(out, LinterDiagnostic{
			Linter:   linter,
			Severity: sev,
			File:     normaliseDiagFile(workdir, file),
			Line:     line,
			Column:   col,
			Code:     firstNonEmptyTrimmed(it.Code, it.Rule),
			Message:  strings.TrimSpace(msg),
		})
	}
	return out, true
}

func parseLineDiagnostics(linter string, sev FindingSeverity, workdir, output string) []LinterDiagnostic {
	var out []LinterDiagnostic
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "# ") {
			continue
		}
		m := lineDiagRe.FindStringSubmatch(line)
		if len(m) != 5 {
			continue
		}
		lineNum, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		colNum := 0
		if m[3] != "" {
			if c, cErr := strconv.Atoi(m[3]); cErr == nil {
				colNum = c
			}
		}
		msg := strings.TrimSpace(m[4])
		code := ""
		if cm := diagCodeRe.FindStringSubmatch(msg); len(cm) == 3 {
			code = cm[1]
			msg = strings.TrimSpace(cm[2])
		}
		out = append(out, LinterDiagnostic{
			Linter:   linter,
			Severity: sev,
			File:     normaliseDiagFile(workdir, m[1]),
			Line:     lineNum,
			Column:   colNum,
			Code:     code,
			Message:  msg,
		})
	}
	return out
}

// --- Language Detection & Path Helpers ---

func detectGoRepo(workdir string) bool {
	return fileExists(filepath.Join(workdir, "go.mod"))
}

func detectPythonRepo(workdir string) bool {
	for _, marker := range []string{"pyproject.toml", "setup.py", "requirements.txt"} {
		if fileExists(filepath.Join(workdir, marker)) {
			return true
		}
	}
	return len(discoverFilesByExt(workdir, []string{".py"})) > 0
}

func detectJSTSRepo(workdir string) bool {
	return detectJSRepo(workdir) || detectTSRepo(workdir)
}

func detectJSRepo(workdir string) bool {
	if fileExists(filepath.Join(workdir, "package.json")) {
		return true
	}
	return len(discoverFilesByExt(workdir, []string{".js", ".jsx", ".mjs", ".cjs"})) > 0
}

func detectTSRepo(workdir string) bool {
	if fileExists(filepath.Join(workdir, "tsconfig.json")) {
		return true
	}
	return len(discoverFilesByExt(workdir, []string{".ts", ".tsx"})) > 0
}

func detectCargoManifest(workdir string) bool {
	return fileExists(filepath.Join(workdir, "Cargo.toml"))
}

func detectRustRepo(workdir string) bool {
	return detectCargoManifest(workdir) || len(discoverFilesByExt(workdir, []string{".rs"})) > 0
}

func detectJavaRepo(workdir string) bool {
	for _, marker := range []string{"pom.xml", "build.gradle", "build.gradle.kts"} {
		if fileExists(filepath.Join(workdir, marker)) {
			return true
		}
	}
	return len(discoverFilesByExt(workdir, []string{".java"})) > 0
}

func checkstyleConfigPath(workdir string) string {
	for _, rel := range []string{"checkstyle.xml", filepath.Join("config", "checkstyle", "checkstyle.xml")} {
		if fileExists(filepath.Join(workdir, rel)) {
			return rel
		}
	}
	return ""
}

func hasPythonTests(workdir string) bool {
	for _, marker := range []string{"pytest.ini", "conftest.py"} {
		if fileExists(filepath.Join(workdir, marker)) {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(workdir, "tests")); err == nil && info.IsDir() {
		return true
	}
	for _, f := range discoverFilesByExt(workdir, []string{".py"}) {
		base := filepath.Base(f)
		if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") {
			return true
		}
	}
	return false
}

// LanguageLSPStatus describes the detection and local availability of a
// language server for a supported programming language.
type LanguageLSPStatus struct {
	Language   string `json:"language"`
	Detected   bool   `json:"detected"`
	LSPBinary  string `json:"lsp_binary"`
	Available  bool   `json:"available"`
	BinaryPath string `json:"binary_path,omitempty"`
}

// DetectLanguageLSPs probes project language detection and LSP binary
// availability across Go, Python, JavaScript, TypeScript, Rust, and Java.
func DetectLanguageLSPs(workdir string, lookPath func(string) (string, error)) []LanguageLSPStatus {
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	probe := func(lang string, detected bool, candidates []string, checkNodeLocal bool) LanguageLSPStatus {
		status := LanguageLSPStatus{
			Language:  lang,
			Detected:  detected,
			LSPBinary: candidates[0],
		}
		for _, bin := range candidates {
			if checkNodeLocal {
				if p, ok := resolveNodeOrPathTool(workdir, bin, lookPath); ok {
					status.LSPBinary = bin
					status.Available = true
					status.BinaryPath = p
					return status
				}
				continue
			}
			if p, err := lookPath(bin); err == nil && strings.TrimSpace(p) != "" {
				status.LSPBinary = bin
				status.Available = true
				status.BinaryPath = p
				return status
			}
		}
		return status
	}

	return []LanguageLSPStatus{
		probe("go", detectGoRepo(workdir), []string{"gopls"}, false),
		probe("python", detectPythonRepo(workdir), []string{"ty", "pyright-langserver"}, false),
		probe("javascript", detectJSRepo(workdir), []string{"typescript-language-server"}, true),
		probe("typescript", detectTSRepo(workdir), []string{"typescript-language-server"}, true),
		probe("rust", detectRustRepo(workdir), []string{"rust-analyzer"}, false),
		probe("java", detectJavaRepo(workdir), []string{"jdtls"}, false),
	}
}

func detectLanguage(workdir, lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "go", "golang":
		return detectGoRepo(workdir)
	case "python", "py":
		return detectPythonRepo(workdir)
	case "js", "javascript":
		return detectJSRepo(workdir)
	case "ts", "typescript":
		return detectTSRepo(workdir)
	case "js/ts":
		return detectJSTSRepo(workdir)
	case "rust", "rs":
		return detectRustRepo(workdir)
	case "swift":
		return fileExists(filepath.Join(workdir, "Package.swift")) || len(discoverFilesByExt(workdir, []string{".swift"})) > 0
	case "java":
		return detectJavaRepo(workdir)
	case "ruby", "rb":
		return fileExists(filepath.Join(workdir, "Gemfile")) || len(discoverFilesByExt(workdir, []string{".rb"})) > 0
	default:
		ext := "." + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(lang)), ".")
		return len(discoverFilesByExt(workdir, []string{ext})) > 0
	}
}

func resolveNodeOrPathTool(workdir, bin string, lookPath func(string) (string, error)) (string, bool) {
	if workdir != "" {
		localBin := filepath.Join(workdir, "node_modules", ".bin", bin)
		if info, err := os.Stat(localBin); err == nil && !info.IsDir() {
			return localBin, true
		}
	}
	if lookPath != nil {
		if p, err := lookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			return p, true
		}
	}
	return "", false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func discoverFilesByExt(workdir string, exts []string) []string {
	extSet := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		extSet[strings.ToLower(e)] = struct{}{}
	}
	var out []string
	_ = filepath.WalkDir(workdir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", "vendor", ".venv", "venv", "__pycache__", "dist", "build", "target", ".gradle", ".bsq", ".flightdeck":
				return filepath.SkipDir
			}
			return nil
		}
		if _, ok := extSet[strings.ToLower(filepath.Ext(name))]; ok {
			if rel, relErr := filepath.Rel(workdir, path); relErr == nil {
				out = append(out, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func filterFilesByExt(files []string, exts ...string) []string {
	extSet := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		extSet[strings.ToLower(e)] = struct{}{}
	}
	var out []string
	for _, f := range files {
		if _, ok := extSet[strings.ToLower(filepath.Ext(f))]; ok {
			out = append(out, f)
		}
	}
	return out
}

func isGeneratedOrVendorGoFile(path string) bool {
	slash := filepath.ToSlash(path)
	if strings.HasPrefix(slash, "vendor/") || strings.Contains(slash, "/vendor/") {
		return true
	}
	base := filepath.Base(slash)
	return strings.HasSuffix(base, ".pb.go") || strings.HasSuffix(base, "_gen.go") || strings.HasSuffix(base, "_generated.go")
}

func filterFilesByPatterns(files, patterns []string) []string {
	var out []string
	for _, f := range files {
		slash := filepath.ToSlash(f)
		for _, pat := range patterns {
			if matchLinterGlob(pat, slash) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func matchLinterGlob(pattern, file string) bool {
	pat := filepath.ToSlash(strings.TrimSpace(pattern))
	if pat == "" {
		return false
	}
	if strings.HasSuffix(pat, "/**") {
		prefix := strings.TrimSuffix(pat, "/**")
		return file == prefix || strings.HasPrefix(file, prefix+"/")
	}
	if ok, _ := filepath.Match(pat, file); ok {
		return true
	}
	if !strings.Contains(pat, "/") {
		if ok, _ := filepath.Match(pat, filepath.Base(file)); ok {
			return true
		}
	}
	return false
}

func normaliseFileList(workdir string, files []string) []string {
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		n := normaliseDiagFile(workdir, f)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

func normaliseDiagFile(workdir, file string) string {
	f := strings.TrimSpace(file)
	if f == "" {
		return ""
	}
	f = filepath.ToSlash(f)
	w := filepath.ToSlash(strings.TrimSuffix(workdir, string(filepath.Separator)))
	if w != "" && strings.HasPrefix(f, w+"/") {
		f = strings.TrimPrefix(f, w+"/")
	}
	f = strings.TrimPrefix(f, "./")
	return f
}

func splitCommandArgs(cmd string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false

	for _, r := range cmd {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
		case ' ', '\t', '\n':
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}

func gitChangedFiles(ctx context.Context, workdir string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "--name-only", "--diff-filter=ACMR", "HEAD")
	cmd.Dir = workdir
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && fileExists(filepath.Join(workdir, line)) {
			files = append(files, line)
		}
	}
	if len(files) > 0 {
		return files, nil
	}
	// If working tree is clean, compare against origin/main...HEAD if available.
	cmd2 := exec.CommandContext(ctx, "git", "diff", "--name-only", "--diff-filter=ACMR", "origin/main...HEAD")
	cmd2.Dir = workdir
	if out2, err2 := cmd2.Output(); err2 == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out2)), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && fileExists(filepath.Join(workdir, line)) {
				files = append(files, line)
			}
		}
	}
	return files, nil
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}

func truncateLinterSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}
