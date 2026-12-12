package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/session"
)

const (
	defaultLinterTimeout = 60 * time.Second
	maxLinterOutputBytes = 64 * 1024
)

type LinterDiagnostic struct {
	Linter   string          `json:"linter"`
	Severity FindingSeverity `json:"severity"`
	File     string          `json:"file"`
	Line     int             `json:"line"`
	Column   int             `json:"column,omitempty"`
	Code     string          `json:"code,omitempty"`
	Message  string          `json:"message"`
}

type LinterResult struct {
	Name        string             `json:"name"`
	Command     string             `json:"command,omitempty"`
	Severity    FindingSeverity    `json:"severity"`
	Passed      bool               `json:"passed"`
	Skipped     bool               `json:"skipped,omitempty"`
	SkipReason  string             `json:"skip_reason,omitempty"`
	ExitCode    int                `json:"exit_code,omitempty"`
	DurationMs  int64              `json:"duration_ms,omitempty"`
	Output      string             `json:"output,omitempty"`
	Summary     string             `json:"summary,omitempty"`
	Diagnostics []LinterDiagnostic `json:"diagnostics,omitempty"`
}

type LinterSuiteResult struct {
	Results          []LinterResult    `json:"results"`
	BlockingFindings []BlockingFinding `json:"blocking_findings"`
	AdvisoryFindings []AdvisoryFinding `json:"advisory_findings"`
	Evidence         []EvidenceCommand `json:"evidence"`
	Passed           bool              `json:"passed"`
}

type LinterAdapter interface {
	Name() string
	Detect(workdir string) bool
	Available(lookPath func(string) (string, error)) bool
	Run(ctx context.Context, workdir string, files []string) (LinterResult, error)
}

type LinterCommandRunner func(ctx context.Context, workdir, bin string, args []string) (output []byte, exitCode int, err error)

type LinterRunOptions struct {
	Workdir, OrgPackDir, Acorn string
	Files                      []string
	ChangedOnly, SkipBuiltin   bool
	Timeout                    time.Duration
	Getenv                     func(string) string
	LookPath                   func(string) (string, error)
	CmdRunner                  LinterCommandRunner
	Extra                      []LinterAdapter
}

type LanguageLSPStatus struct {
	Language   string `json:"language"`
	Detected   bool   `json:"detected"`
	LSPBinary  string `json:"lsp_binary"`
	Available  bool   `json:"available"`
	BinaryPath string `json:"binary_path,omitempty"`
}

// LoadRepoLinters loads declarative linters from .bsq/linters.json. Returns nil, nil when absent.
func LoadRepoLinters(workdir string) ([]policy.OrgPackLinter, error) {
	if strings.TrimSpace(workdir) == "" {
		return nil, nil
	}
	path := bsq.ResolveRepoStatePath(workdir, "linters.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read repo linters.json (%s): %w", path, err)
	}
	linters, err := policy.ParseLintersJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse repo linters.json (%s): %w", path, err)
	}
	return linters, nil
}

// LoadMergedLinters loads org-pack and repo linters and merges them monotonically.
func LoadMergedLinters(workdir, orgPackDir string, getenv func(string) string) ([]policy.OrgPackLinter, error) {
	return loadMergedLinters(workdir, orgPackDir, getenv, nil)
}

func loadMergedLinters(workdir, orgPackDir string, getenv func(string) string, extra []policy.OrgPackLinter) ([]policy.OrgPackLinter, error) {
	var orgLinters []policy.OrgPackLinter
	if resolved := bsq.ResolveOrgPackDir(orgPackDir, workdir, getenv); resolved != "" {
		pack, err := policy.LoadOrgPack(resolved)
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
	return policy.MergeOrgAndRepoLinters(orgLinters, append(append([]policy.OrgPackLinter(nil), extra...), repoLinters...)), nil
}

// RunLinters executes auto-detected built-in adapters (unless SkipBuiltin) and merged declarative linters.
func RunLinters(ctx context.Context, opts LinterRunOptions) (LinterSuiteResult, error) {
	ctx = ctxOrBg(ctx)
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		return LinterSuiteResult{}, errors.New("linter workdir must not be empty")
	}
	absWorkdir, err := filepath.Abs(workdir)
	if err != nil {
		return LinterSuiteResult{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	workdir = absWorkdir
	lookPath, cmdRunner, timeout := opts.LookPath, opts.CmdRunner, opts.Timeout
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if cmdRunner == nil {
		cmdRunner = defaultLinterCommandRunner
	}
	if timeout <= 0 {
		timeout = defaultLinterTimeout
	}
	activeAcorn, err := session.LoadActiveAcorn(opts.Acorn, workdir, opts.OrgPackDir, opts.Getenv)
	if err != nil {
		return LinterSuiteResult{}, err
	}
	var acornLinters []policy.OrgPackLinter
	if activeAcorn != nil {
		acornLinters = session.AcornLayer1Linters(activeAcorn)
	}
	mergedCustom, err := loadMergedLinters(workdir, opts.OrgPackDir, opts.Getenv, acornLinters)
	if err != nil {
		return LinterSuiteResult{}, err
	}
	skipBuiltin := opts.SkipBuiltin || (activeAcorn != nil && activeAcorn.Manifest.ArtifactMode != "" && activeAcorn.Manifest.ArtifactMode != acorn.ArtifactModeCode)

	var adapters []LinterAdapter
	overrides := map[string]FindingSeverity{}
	for _, cfg := range mergedCustom {
		if strings.TrimSpace(cfg.Command) == "" {
			if strings.EqualFold(strings.TrimSpace(cfg.Severity), "blocking") {
				overrides[strings.ToLower(strings.TrimSpace(cfg.Name))] = SeverityBlocking
			}
			continue
		}
		adapters = append(adapters, NewCustomLinterAdapter(cfg, lookPath, cmdRunner, timeout))
	}
	if !skipBuiltin {
		for i := range builtinLinterSpecs {
			s := &builtinLinterSpecs[i]
			sev := s.severity
			if overrides[strings.ToLower(s.name)] == SeverityBlocking {
				sev = SeverityBlocking
			}
			adapters = append(adapters, &CustomLinterAdapter{cfg: policy.OrgPackLinter{Name: s.name, Severity: string(sev), Format: s.format}, spec: s, workdir: workdir, lookPath: lookPath, runner: cmdRunner, timeout: timeout})
		}
	}
	deduped := dedupeAdapters(append(adapters, opts.Extra...))
	files := collectLinterFiles(ctx, workdir, opts.Files, opts.ChangedOnly)
	suite := LinterSuiteResult{Results: make([]LinterResult, 0, len(deduped)), BlockingFindings: []BlockingFinding{}, AdvisoryFindings: []AdvisoryFinding{}, Evidence: []EvidenceCommand{}}
	for _, a := range deduped {
		runSingleLinterAdapter(ctx, a, workdir, files, lookPath, &suite)
	}
	suite.Passed = len(suite.BlockingFindings) == 0
	return suite, nil
}

func runSingleLinterAdapter(ctx context.Context, a LinterAdapter, workdir string, files []string, lookPath func(string) (string, error), suite *LinterSuiteResult) {
	sev := SeverityAdvisory
	if s, ok := a.(interface{ Severity() FindingSeverity }); ok {
		sev = s.Severity()
	}
	if !a.Detect(workdir) {
		suite.Results = append(suite.Results, LinterResult{Name: a.Name(), Severity: sev, Passed: true, Skipped: true, SkipReason: "language/project not detected"})
		return
	}
	if !a.Available(lookPath) {
		if c, ok := a.(*CustomLinterAdapter); ok && c.spec == nil && !c.cfg.Optional && !c.cfg.SkipIfMissing {
			res := LinterResult{Name: a.Name(), Command: c.commandDisplay(), Severity: sev, ExitCode: 127, Summary: fmt.Sprintf("required linter binary %q not found on PATH", c.binName())}
			suite.Results = append(suite.Results, res)
			appendLinterFindings(suite, res)
			return
		}
		suite.Results = append(suite.Results, LinterResult{Name: a.Name(), Severity: sev, Passed: true, Skipped: true, SkipReason: "tool not installed locally"})
		return
	}
	res, runErr := a.Run(ctx, workdir, files)
	res.Name = bsq.FirstNonEmpty(res.Name, a.Name())
	if res.Severity == "" {
		res.Severity = sev
	}
	if runErr != nil && res.Passed {
		res.Passed, res.Summary = false, bsq.FirstNonEmpty(res.Summary, runErr.Error())
	}
	suite.Results = append(suite.Results, res)
	if !res.Skipped {
		summary := bsq.FirstNonEmpty(res.Summary, map[bool]string{true: "ok", false: fmt.Sprintf("exit %d", res.ExitCode)}[res.Passed])
		suite.Evidence = append(suite.Evidence, EvidenceCommand{Command: bsq.FirstNonEmpty(res.Command, res.Name), ExitCode: res.ExitCode, DurationMs: res.DurationMs, Summary: truncateLinterSummary(summary, 240)})
		if !res.Passed {
			appendLinterFindings(suite, res)
		}
	}
}

func dedupeAdapters(all []LinterAdapter) []LinterAdapter {
	seen, out := map[string]struct{}{}, make([]LinterAdapter, 0, len(all))
	for _, a := range all {
		if a == nil {
			continue
		}
		if k := strings.ToLower(strings.TrimSpace(a.Name())); k != "" {
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
		}
		out = append(out, a)
	}
	return out
}

func collectLinterFiles(ctx context.Context, workdir string, explicit []string, changedOnly bool) []string {
	raw := explicit
	if len(raw) == 0 && changedOnly {
		raw, _ = gitChangedFiles(ctx, workdir)
	}
	var files []string
	seen := map[string]struct{}{}
	for _, r := range raw {
		if n := normaliseDiagFile(workdir, r); n != "" && fileExists(filepath.Join(workdir, n)) {
			if _, ok := seen[n]; !ok {
				seen[n], files = struct{}{}, append(files, n)
			}
		}
	}
	return files
}

func appendLinterFindings(suite *LinterSuiteResult, res LinterResult) {
	sev := res.Severity
	if sev == "" {
		sev = SeverityAdvisory
	}
	rem := fmt.Sprintf("fix diagnostics reported by %s", res.Name)
	add := func(s FindingSeverity, file string, line int, msg string) {
		f := BlockingFinding{Code: FindingLinterFailed, Severity: s, File: file, Line: line, Message: msg, Remediation: rem}
		if s == SeverityBlocking {
			suite.BlockingFindings = append(suite.BlockingFindings, f)
		} else {
			suite.AdvisoryFindings = append(suite.AdvisoryFindings, f)
		}
	}
	if len(res.Diagnostics) == 0 {
		add(sev, "", 0, fmt.Sprintf("[%s] %s", res.Name, bsq.FirstNonEmpty(res.Summary, fmt.Sprintf("linter %s failed (exit %d)", res.Name, res.ExitCode))))
		return
	}
	for _, d := range res.Diagnostics {
		dSev := d.Severity
		if dSev == "" {
			dSev = sev
		}
		prefix := res.Name
		if d.Code != "" {
			prefix += ":" + d.Code
		}
		add(dSev, d.File, d.Line, fmt.Sprintf("[%s] %s", prefix, d.Message))
	}
}

type limitedOutputBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedOutputBuffer) Write(p []byte) (int, error) {
	if rem := l.limit - l.buf.Len(); rem > 0 {
		n := min(len(p), rem)
		l.buf.Write(p[:n])
		l.truncated = l.truncated || n < len(p)
	} else if len(p) > 0 {
		l.truncated = true
	}
	return len(p), nil
}

func defaultLinterCommandRunner(ctx context.Context, workdir, bin string, args []string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = workdir
	lb := limitedOutputBuffer{limit: maxLinterOutputBytes}
	cmd.Stdout, cmd.Stderr = &lb, &lb
	err := cmd.Run()
	out := lb.buf.Bytes()
	if lb.truncated {
		out = append(out, []byte("\n...[output truncated]")...)
	}
	if err == nil {
		return out, 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out, exitErr.ExitCode(), err
	}
	return out, 1, err
}

type builtinLinterSpec struct {
	name, detectKey, format, mode, skipReason string
	severity                                  FindingSeverity
	candidates, exts, args                    []string
	nodeLocal, hasWrapper, requireCargo       bool
}

var builtinLinterSpecs = []builtinLinterSpec{
	{name: "go-vet", detectKey: "go", severity: SeverityBlocking, candidates: []string{"go"}, args: []string{"vet", "./..."}},
	{name: "gofmt", detectKey: "go", severity: SeverityAdvisory, candidates: []string{"gofmt"}, exts: []string{".go"}, skipReason: "no matching .go files", mode: "gofmt"},
	{name: "golangci-lint", detectKey: "go", severity: SeverityAdvisory, candidates: []string{"golangci-lint"}, args: []string{"run"}},
	{name: "staticcheck", detectKey: "go", severity: SeverityAdvisory, candidates: []string{"staticcheck"}, args: []string{"./..."}},
	{name: "ruff", detectKey: "python", severity: SeverityBlocking, candidates: []string{"ruff"}, exts: []string{".py"}, skipReason: "no matching .py files", format: "line", mode: "ruff"},
	{name: "py-typecheck", detectKey: "python", severity: SeverityAdvisory, candidates: []string{"ty", "pyright"}, exts: []string{".py"}, skipReason: "no matching .py files", mode: "py-typecheck"},
	{name: "js-lint", detectKey: "js/ts", severity: SeverityAdvisory, candidates: []string{"biome", "eslint"}, exts: []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"}, skipReason: "no matching JS/TS files", nodeLocal: true, mode: "js-lint"},
	{name: "tsc", detectKey: "tsconfig.json", severity: SeverityAdvisory, candidates: []string{"tsc"}, format: "line", args: []string{"--noEmit"}, nodeLocal: true},
	{name: "cargo-check", detectKey: "Cargo.toml", severity: SeverityBlocking, candidates: []string{"cargo"}, args: []string{"check", "--message-format=short"}},
	{name: "cargo-clippy", detectKey: "Cargo.toml", severity: SeverityAdvisory, candidates: []string{"cargo"}, args: []string{"clippy", "--message-format=short"}},
	{name: "rustfmt-check", detectKey: "rust", severity: SeverityAdvisory, candidates: []string{"cargo", "rustfmt"}, exts: []string{".rs"}, skipReason: "no matching .rs files", format: "line", requireCargo: true, mode: "rustfmt"},
	{name: "maven-compile", detectKey: "pom.xml", severity: SeverityBlocking, candidates: []string{"mvnw", "mvn"}, format: "line", args: []string{"-B", "-q", "test-compile"}, hasWrapper: true},
	{name: "gradle-check", detectKey: "gradle", severity: SeverityBlocking, candidates: []string{"gradlew", "gradle"}, format: "line", args: []string{"compileJava", "--quiet"}, hasWrapper: true},
	{name: "checkstyle", detectKey: "checkstyle", severity: SeverityAdvisory, candidates: []string{"checkstyle"}, exts: []string{".java"}, skipReason: "no matching .java files", format: "line", mode: "checkstyle"},
	{name: "spotbugs", detectKey: "java", severity: SeverityAdvisory, candidates: []string{"spotbugs"}, exts: []string{".java"}, skipReason: "no matching .java files", format: "line", args: []string{"-textui", "."}},
}

// CustomLinterAdapter wraps a declarative OrgPackLinter or built-in linter spec.
type CustomLinterAdapter struct {
	cfg            policy.OrgPackLinter
	spec           *builtinLinterSpec
	workdir        string
	lookPath       func(string) (string, error)
	runner         LinterCommandRunner
	timeout        time.Duration
	tool, resolved string
}

// NewCustomLinterAdapter constructs a LinterAdapter from an OrgPackLinter config.
func NewCustomLinterAdapter(cfg policy.OrgPackLinter, lookPath func(string) (string, error), runner LinterCommandRunner, timeout time.Duration) *CustomLinterAdapter {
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
	return &CustomLinterAdapter{cfg: cfg, lookPath: lookPath, runner: runner, timeout: timeout}
}

func (a *CustomLinterAdapter) Name() string {
	if a.spec != nil && a.tool != "" && (a.spec.name == "py-typecheck" || a.spec.name == "js-lint") {
		return a.tool
	}
	return bsq.FirstNonEmpty(strings.TrimSpace(a.cfg.Name), a.binName())
}

func (a *CustomLinterAdapter) Severity() FindingSeverity {
	if strings.EqualFold(strings.TrimSpace(a.cfg.Severity), "blocking") {
		return SeverityBlocking
	}
	return SeverityAdvisory
}

func (a *CustomLinterAdapter) binAndArgs() (string, []string) {
	if len(a.cfg.Args) > 0 {
		return strings.TrimSpace(a.cfg.Command), append([]string(nil), a.cfg.Args...)
	}
	if prog, err := policy.LexShell(a.cfg.Command); err == nil {
		if cmds := prog.AllCommands(); len(cmds) > 0 && len(cmds[0].Args) > 0 {
			return cmds[0].Args[0], cmds[0].Args[1:]
		}
	}
	if parts := strings.Fields(a.cfg.Command); len(parts) > 0 {
		return parts[0], parts[1:]
	}
	return "", nil
}

func (a *CustomLinterAdapter) binName() string { b, _ := a.binAndArgs(); return b }
func (a *CustomLinterAdapter) commandDisplay() string {
	b, args := a.binAndArgs()
	return strings.TrimSpace(b + " " + strings.Join(args, " "))
}

func (a *CustomLinterAdapter) Detect(workdir string) bool {
	if a.spec != nil {
		if a.spec.detectKey == "checkstyle" {
			return detectLanguage(workdir, "java") && checkstyleConfigPath(workdir) != ""
		}
		return detectLanguage(workdir, a.spec.detectKey)
	}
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
	if lookPath == nil {
		lookPath = a.lookPath
	}
	if a.spec == nil {
		p, ok := resolveTool(a.workdir, a.binName(), false, lookPath)
		a.resolved = p
		return ok
	}
	for i, c := range a.spec.candidates {
		if a.spec.requireCargo && i == 0 && !fileExists(filepath.Join(a.workdir, "Cargo.toml")) {
			continue
		}
		if a.spec.hasWrapper && i == 0 && a.workdir != "" {
			if wp := filepath.Join(a.workdir, c); isExecutableFile(wp) {
				a.tool, a.resolved = c, wp
				return true
			}
			continue
		}
		if p, ok := resolveTool(a.workdir, c, a.spec.nodeLocal, lookPath); ok {
			a.tool, a.resolved = c, p
			return true
		}
	}
	return false
}

func (a *CustomLinterAdapter) Run(ctx context.Context, workdir string, files []string) (LinterResult, error) {
	skip := func(reason string) LinterResult {
		return LinterResult{Name: a.Name(), Severity: a.Severity(), Passed: true, Skipped: true, SkipReason: reason}
	}
	if a.spec == nil {
		if len(a.cfg.Patterns) > 0 && len(files) > 0 && !anyPatternMatch(files, a.cfg.Patterns) {
			return skip("no matching files"), nil
		}
		bin, args := a.binAndArgs()
		if bin == "" {
			return LinterResult{Name: a.Name(), Severity: a.Severity(), ExitCode: 2, Summary: "empty linter command"}, errors.New("empty linter command")
		}
		return runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bsq.FirstNonEmpty(a.resolved, bin), args, a.cfg.Format, a.runner, a.timeout)
	}
	var matched []string
	if len(a.spec.exts) > 0 && len(files) > 0 {
		if matched = filterFilesByExt(files, a.spec.exts...); len(matched) == 0 {
			return skip(a.spec.skipReason), nil
		}
	}
	args, orDot := a.spec.args, func(f []string) []string {
		if len(f) == 0 {
			return []string{"."}
		}
		return f
	}
	switch a.spec.mode {
	case "gofmt":
		if len(files) == 0 {
			matched = discoverFilesByExt(workdir, a.spec.exts)
		}
		var filtered []string
		for _, f := range matched {
			s, base := filepath.ToSlash(f), filepath.Base(f)
			if !strings.HasPrefix(s, "vendor/") && !strings.Contains(s, "/vendor/") && !strings.HasSuffix(base, ".pb.go") && !strings.HasSuffix(base, "_gen.go") && !strings.HasSuffix(base, "_generated.go") {
				filtered = append(filtered, f)
			}
		}
		if len(filtered) == 0 {
			return skip(a.spec.skipReason), nil
		}
		args = append([]string{"-l"}, filtered...)
	case "ruff":
		args = append([]string{"check"}, orDot(matched)...)
	case "py-typecheck":
		args = matched
		if a.tool == "ty" {
			args = append([]string{"check"}, matched...)
		}
	case "js-lint":
		args = orDot(matched)
		if a.tool == "biome" {
			args = append([]string{"check"}, args...)
		}
	case "rustfmt", "checkstyle":
		if a.spec.mode == "rustfmt" && a.tool == "cargo" {
			args = []string{"fmt", "--", "--check"}
			break
		}
		if len(matched) == 0 {
			matched = discoverFilesByExt(workdir, a.spec.exts)
		}
		if len(matched) == 0 {
			return skip(a.spec.skipReason), nil
		}
		if a.spec.mode == "rustfmt" {
			args = append([]string{"--check"}, matched...)
		} else {
			args = append([]string{"-c", bsq.FirstNonEmpty(checkstyleConfigPath(workdir), "checkstyle.xml")}, matched...)
		}
	}
	bin := bsq.FirstNonEmpty(a.resolved, a.tool)
	if bin == "" && len(a.spec.candidates) > 0 {
		bin = a.spec.candidates[0]
	}
	res, err := runCommandAdapter(ctx, a.Name(), a.Severity(), workdir, bin, args, a.spec.format, a.runner, a.timeout)
	if a.spec.mode == "gofmt" && err == nil {
		res.Command, res.Diagnostics = "gofmt -l", nil
		if res.Output == "" {
			res.Passed = res.ExitCode == 0
		} else {
			for _, line := range strings.Split(res.Output, "\n") {
				if f := normaliseDiagFile(workdir, line); f != "" {
					res.Diagnostics = append(res.Diagnostics, LinterDiagnostic{Linter: res.Name, Severity: res.Severity, File: f, Line: 1, Message: "file is not gofmt-formatted"})
				}
			}
			if len(res.Diagnostics) > 0 {
				res.Passed, res.Summary = false, fmt.Sprintf("%d unformatted Go file(s)", len(res.Diagnostics))
			}
		}
	}
	return res, err
}

func runCommandAdapter(ctx context.Context, name string, sev FindingSeverity, workdir, bin string, args []string, format string, runner LinterCommandRunner, timeout time.Duration) (LinterResult, error) {
	if timeout <= 0 {
		timeout = defaultLinterTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	out, exitCode, err := runner(runCtx, workdir, bin, args)
	outStr, passed := strings.TrimSpace(string(out)), err == nil && exitCode == 0
	var diags []LinterDiagnostic
	if !passed || outStr != "" {
		diags = ParseLinterDiagnostics(name, sev, workdir, outStr, format)
	}
	summary := "ok"
	if !passed {
		switch {
		case len(diags) > 0:
			summary = fmt.Sprintf("%d diagnostic(s): %s", len(diags), diags[0].Message)
		case outStr != "":
			summary = strings.TrimSpace(strings.SplitN(outStr, "\n", 2)[0])
		case err != nil:
			summary = err.Error()
		default:
			summary = fmt.Sprintf("exit %d", exitCode)
		}
	}
	return LinterResult{Name: name, Command: strings.TrimSpace(filepath.Base(bin) + " " + strings.Join(args, " ")), Severity: sev, Passed: passed, ExitCode: exitCode, DurationMs: time.Since(start).Milliseconds(), Output: outStr, Summary: truncateLinterSummary(summary, 240), Diagnostics: diags}, nil
}

var (
	lineDiagRe = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?:\s*(.+)$`)
	diagCodeRe = regexp.MustCompile(`^\[([A-Za-z0-9_.-]+)\]\s*(.+)$`)
)

// ParseLinterDiagnostics parses line-based (`file:line(:col)?: message`) or JSON output into LinterDiagnostics.
func ParseLinterDiagnostics(linter string, sev FindingSeverity, workdir, output, format string) []LinterDiagnostic {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil
	}
	fmtMode := bsq.FirstNonEmpty(strings.ToLower(strings.TrimSpace(format)), "auto")
	if fmtMode == "json" || (fmtMode == "auto" && (strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{"))) {
		if diags, ok := parseJSONDiagnostics(linter, sev, workdir, trimmed); ok {
			return diags
		}
		if fmtMode == "json" {
			return nil
		}
	}
	var out []LinterDiagnostic
	for _, rawLine := range strings.Split(trimmed, "\n") {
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
		colNum, _ := strconv.Atoi(m[3])
		msg, code := strings.TrimSpace(m[4]), ""
		if cm := diagCodeRe.FindStringSubmatch(msg); len(cm) == 3 {
			code, msg = cm[1], strings.TrimSpace(cm[2])
		}
		out = append(out, LinterDiagnostic{Linter: linter, Severity: sev, File: normaliseDiagFile(workdir, m[1]), Line: lineNum, Column: colNum, Code: code, Message: msg})
	}
	return out
}

func parseJSONDiagnostics(linter string, defaultSev FindingSeverity, workdir, raw string) ([]LinterDiagnostic, bool) {
	type rawDiag struct {
		File, Path, Filename, Code, Rule, Message, Text, Severity string
		Line, Row, Column, Col                                    int
	}
	var items []rawDiag
	if json.Unmarshal([]byte(raw), &items) != nil {
		var w struct{ Diagnostics, Issues, Results []rawDiag }
		if json.Unmarshal([]byte(raw), &w) != nil {
			return nil, false
		}
		if items = append(append(w.Diagnostics, w.Issues...), w.Results...); len(items) == 0 {
			return nil, true
		}
	}
	out := make([]LinterDiagnostic, 0, len(items))
	for _, it := range items {
		file, msg := bsq.FirstNonEmpty(it.File, it.Path, it.Filename), bsq.FirstNonEmpty(it.Message, it.Text)
		if file == "" && msg == "" {
			continue
		}
		sev := defaultSev
		if strings.EqualFold(it.Severity, "blocking") || strings.EqualFold(it.Severity, "error") {
			sev = SeverityBlocking
		} else if strings.EqualFold(it.Severity, "advisory") || strings.EqualFold(it.Severity, "warning") {
			sev = SeverityAdvisory
		}
		out = append(out, LinterDiagnostic{Linter: linter, Severity: sev, File: normaliseDiagFile(workdir, file), Line: max(it.Line, it.Row), Column: max(it.Column, it.Col), Code: bsq.FirstNonEmpty(it.Code, it.Rule), Message: msg})
	}
	return out, true
}

var langMarkers = map[string][2][]string{
	"go": {{"go.mod"}, nil}, "python": {{"pyproject.toml", "setup.py", "requirements.txt"}, {".py"}},
	"javascript": {{"package.json"}, {".js", ".jsx", ".mjs", ".cjs"}}, "typescript": {{"tsconfig.json"}, {".ts", ".tsx"}},
	"tsconfig.json": {{"tsconfig.json"}, nil}, "rust": {{"Cargo.toml"}, {".rs"}}, "cargo.toml": {{"Cargo.toml"}, nil},
	"java": {{"pom.xml", "build.gradle", "build.gradle.kts"}, {".java"}}, "pom.xml": {{"pom.xml"}, nil},
	"gradle": {{"build.gradle", "build.gradle.kts"}, nil}, "swift": {{"Package.swift"}, {".swift"}}, "ruby": {{"Gemfile"}, {".rb"}},
}
var langAliases = map[string]string{"golang": "go", "py": "python", "js": "javascript", "ts": "typescript", "rs": "rust", "rb": "ruby"}

func detectLanguage(workdir, lang string) bool {
	l := strings.ToLower(strings.TrimSpace(lang))
	if l == "js/ts" {
		return detectLanguage(workdir, "javascript") || detectLanguage(workdir, "typescript")
	}
	if c, ok := langAliases[l]; ok {
		l = c
	}
	if spec, ok := langMarkers[l]; ok {
		for _, m := range spec[0] {
			if fileExists(filepath.Join(workdir, m)) {
				return true
			}
		}
		return len(spec[1]) > 0 && len(discoverFilesByExt(workdir, spec[1])) > 0
	}
	return len(discoverFilesByExt(workdir, []string{"." + strings.TrimPrefix(l, ".")})) > 0
}

func checkstyleConfigPath(workdir string) string {
	for _, rel := range []string{"checkstyle.xml", filepath.Join("config", "checkstyle", "checkstyle.xml")} {
		if fileExists(filepath.Join(workdir, rel)) {
			return rel
		}
	}
	return ""
}

// DetectLanguageLSPs probes project language detection and LSP binary availability.
func DetectLanguageLSPs(workdir string, lookPath func(string) (string, error)) []LanguageLSPStatus {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	specs := []struct {
		lang       string
		candidates []string
		nodeLocal  bool
	}{
		{"go", []string{"gopls"}, false}, {"python", []string{"ty", "pyright-langserver"}, false},
		{"javascript", []string{"typescript-language-server"}, true}, {"typescript", []string{"typescript-language-server"}, true},
		{"rust", []string{"rust-analyzer"}, false}, {"java", []string{"jdtls"}, false},
	}
	out := make([]LanguageLSPStatus, 0, len(specs))
	for _, s := range specs {
		st := LanguageLSPStatus{Language: s.lang, Detected: detectLanguage(workdir, s.lang), LSPBinary: s.candidates[0]}
		for _, bin := range s.candidates {
			if p, ok := resolveTool(workdir, bin, s.nodeLocal, lookPath); ok {
				st.LSPBinary, st.Available, st.BinaryPath = bin, true, p
				break
			}
		}
		out = append(out, st)
	}
	return out
}

func resolveTool(workdir, bin string, nodeLocal bool, lookPath func(string) (string, error)) (string, bool) {
	if bin == "" {
		return "", false
	}
	if nodeLocal && workdir != "" && fileExists(filepath.Join(workdir, "node_modules", ".bin", bin)) {
		return filepath.Join(workdir, "node_modules", ".bin", bin), true
	}
	if lookPath != nil {
		if p, err := lookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			return p, true
		}
	}
	return "", false
}

func fileExists(path string) bool { info, err := os.Stat(path); return err == nil && !info.IsDir() }
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func extLookupSet(exts []string) map[string]struct{} {
	extSet := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		extSet[strings.ToLower(e)] = struct{}{}
	}
	return extSet
}

func discoverFilesByExt(workdir string, exts []string) []string {
	extSet := extLookupSet(exts)
	var out []string
	_ = filepath.WalkDir(workdir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", ".venv", "venv", "__pycache__", "dist", "build", "target", ".gradle", ".bsq":
				return filepath.SkipDir
			}
			return nil
		}
		if _, ok := extSet[strings.ToLower(filepath.Ext(d.Name()))]; ok {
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
	extSet, out := extLookupSet(exts), []string(nil)
	for _, f := range files {
		if _, ok := extSet[strings.ToLower(filepath.Ext(f))]; ok {
			out = append(out, f)
		}
	}
	return out
}

func anyPatternMatch(files, patterns []string) bool {
	for _, f := range files {
		s := filepath.ToSlash(f)
		for _, p := range patterns {
			if pat := filepath.ToSlash(strings.TrimSpace(p)); pat != "" && (policy.MatchGlob(pat, s) || (!strings.Contains(pat, "/") && policy.MatchGlob(pat, filepath.Base(s)))) {
				return true
			}
		}
	}
	return false
}

func normaliseDiagFile(workdir, file string) string {
	f := filepath.ToSlash(strings.TrimSpace(file))
	if f == "" {
		return ""
	}
	if w := filepath.ToSlash(strings.TrimSuffix(workdir, string(filepath.Separator))); w != "" {
		f = strings.TrimPrefix(f, w+"/")
	}
	return strings.TrimPrefix(f, "./")
}

func gitChangedFiles(ctx context.Context, workdir string) ([]string, error) {
	for _, ref := range []string{"HEAD", "origin/main...HEAD"} {
		out, err := bsq.RunGitOutput(ctx, workdir, "diff", "--name-only", "--diff-filter=ACMR", ref)
		if err != nil {
			if ref == "HEAD" {
				return nil, err
			}
			continue
		}
		var files []string
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line = strings.TrimSpace(line); line != "" && fileExists(filepath.Join(workdir, line)) {
				files = append(files, line)
			}
		}
		if len(files) > 0 {
			return files, nil
		}
	}
	return nil, nil
}

func truncateLinterSummary(s string, maxLen int) string {
	if s = strings.TrimSpace(s); maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}
